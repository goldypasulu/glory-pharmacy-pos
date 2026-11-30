package sales

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"

	"glorypos/server/internal/apperr"
	"glorypos/server/internal/stock"
	"glorypos/server/internal/store"
	"glorypos/shared/api"
	"glorypos/shared/inventory"
	"glorypos/shared/money"
)

// Retur:
//   - satu baris retur merujuk satu baris nota asal (ref_line_id), barang yang sama;
//   - jumlah retur kumulatif tidak boleh melebihi qty asal, dan uang kembali tidak boleh melebihi harga jual baris;
//   - stok kembali ke batch asal mulai dari alokasi terakhir; bagian yang dulu defisit mengurangi mutasi
//     defisitnya (tidak membuat sale_return tanpa batch);
//   - racikan tidak bisa diretur (koreksi lewat void).

// returnLine adalah rencana stok untuk satu baris retur.
type returnLine struct {
	line    int
	item    uuid.UUID
	cuts    []deficitCut
	batches []inventory.Allocation
}

type deficitCut struct {
	id   uuid.UUID
	now  decimal.Decimal // qty_base mutasi defisit saat ini (negatif)
	take decimal.Decimal
}

func (s *Service) loadOriginal(ctx context.Context, q *store.Queries, req api.SaleCreateRequest, v *vd) (store.Sale, map[uuid.UUID]store.SaleLine, error) {
	orig, err := q.GetSaleForUpdate(ctx, *req.RefSaleID) // mengunci: retur atas nota yang sama berjalan satu per satu
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && orig.OutletID != req.OutletID) {
		v.add("ref_sale_id", "not_found", "")
		return store.Sale{}, nil, nil
	}
	if err != nil {
		return store.Sale{}, nil, fmt.Errorf("ambil nota asal: %w", err)
	}
	if orig.Type == store.SaleTypeReturn || orig.Status != store.DocStatusPosted {
		return store.Sale{}, nil, apperr.BusinessRule("ref_sale_not_returnable", "Nota asal harus penjualan (bukan retur) dan belum di-void")
	}
	lines, err := q.ListSaleLines(ctx, orig.ID)
	if err != nil {
		return store.Sale{}, nil, fmt.Errorf("baris nota asal: %w", err)
	}
	m := make(map[uuid.UUID]store.SaleLine, len(lines))
	for _, l := range lines {
		m[l.ID] = l
	}
	return orig, m, nil
}

func checkReturnLines(d *doc, items map[uuid.UUID]*itemInfo, origLines map[uuid.UUID]store.SaleLine, v *vd) {
	if origLines == nil { // nota asal tidak ditemukan; sudah dilaporkan
		return
	}
	for i, l := range d.lines {
		if l.RefLineID == nil {
			continue
		}
		ol, ok := origLines[*l.RefLineID]
		switch {
		case !ok:
			v.add(fmt.Sprintf("lines[%d].ref_line_id", i), "not_in_ref_sale", "")
		case ol.ItemID != l.ItemID:
			v.add(fmt.Sprintf("lines[%d].item_id", i), "item_mismatch", ol.ItemID.String())
		}
	}
}

// planReturns menegakkan aturan bisnis retur, mengunci stok, dan menyusun rencana per baris.
// lineCogs/lineProv diisi dengan HPP yang dikembalikan (positif).
func (s *Service) planReturns(ctx context.Context, q *store.Queries, d *doc, items map[uuid.UUID]*itemInfo,
	origLines map[uuid.UUID]store.SaleLine, lineCogs []decimal.Decimal, lineProv []bool) ([]returnLine, error) {

	var stockIDs []uuid.UUID
	for _, l := range d.lines {
		it := items[l.ItemID]
		ol := origLines[*l.RefLineID]
		if it.item.Kind == store.ItemKindCompound {
			return nil, apperr.BusinessRule("compound_not_returnable", "Racikan tidak bisa diretur; batalkan nota dengan void")
		}
		done, err := q.LineReturnedTotals(ctx, nn(ol.ID))
		if err != nil {
			return nil, fmt.Errorf("total retur sebelumnya: %w", err)
		}
		if done.QtyBase.Add(l.QtyBase.Decimal).GreaterThan(ol.QtyBase) {
			return nil, apperr.BusinessRule("return_exceeds_sold", fmt.Sprintf("Retur melebihi yang terjual (terjual %s, sudah diretur %s)", ol.QtyBase.StringFixed(3), done.QtyBase.StringFixed(3)))
		}
		if done.Total.Add(l.Total.Decimal).GreaterThan(ol.Total) {
			return nil, apperr.BusinessRule("refund_exceeds_sold", fmt.Sprintf("Uang kembali melebihi harga jual baris (%s)", ol.Total.StringFixed(2)))
		}
		if it.item.Kind == store.ItemKindStock {
			stockIDs = append(stockIDs, it.item.ID)
		}
	}
	if err := stock.LockItems(ctx, q, d.req.OutletID, stockIDs); err != nil {
		return nil, err
	}

	var plans []returnLine
	var batchIDs []uuid.UUID
	for i, l := range d.lines {
		it := items[l.ItemID]
		if it.item.Kind != store.ItemKindStock {
			continue // jasa / non-stok: hanya uang
		}
		ol := origLines[*l.RefLineID]
		rl, err := s.planLine(ctx, q, ol, l.QtyBase.Decimal)
		if err != nil {
			return nil, err
		}
		rl.line, rl.item = i, it.item.ID
		total := decimal.Zero
		for _, b := range rl.batches {
			total = total.Add(b.Qty.Mul(b.UnitCost))
			batchIDs = append(batchIDs, b.BatchID)
		}
		prov := false
		for _, c := range rl.cuts {
			dm, err := deficitCost(ctx, q, ol.ID, c.id)
			if err != nil {
				return nil, err
			}
			total = total.Add(c.take.Mul(dm))
			prov = true
		}
		lineCogs[i], lineProv[i] = money.Money(total), prov
		plans = append(plans, rl)
	}
	if len(batchIDs) > 0 {
		if _, err := q.LockBatchesByIDs(ctx, stock.SortedUnique(batchIDs)); err != nil {
			return nil, fmt.Errorf("kunci batch retur: %w", err)
		}
	}
	return plans, nil
}

func deficitCost(ctx context.Context, q *store.Queries, lineID, movID uuid.UUID) (decimal.Decimal, error) {
	defs, err := q.ListLineDeficitMovements(ctx, nn(lineID))
	if err != nil {
		return decimal.Zero, fmt.Errorf("mutasi defisit: %w", err)
	}
	for _, m := range defs {
		if m.ID == movID {
			return m.UnitCost, nil
		}
	}
	return decimal.Zero, fmt.Errorf("mutasi defisit %s tidak ditemukan", movID)
}

// planLine menyusun retur qty untuk satu baris nota asal dari mutasinya (sisa per batch dan sisa defisit).
func (s *Service) planLine(ctx context.Context, q *store.Queries, ol store.SaleLine, qty decimal.Decimal) (returnLine, error) {
	movs, err := q.ListLineSaleMovements(ctx, nn(ol.ID))
	if err != nil {
		return returnLine{}, fmt.Errorf("mutasi baris nota: %w", err)
	}
	back, err := q.ListLineReturnedByBatch(ctx, nn(ol.ID))
	if err != nil {
		return returnLine{}, fmt.Errorf("retur sebelumnya per batch: %w", err)
	}
	returned := map[uuid.UUID]decimal.Decimal{}
	for _, r := range back {
		returned[r.BatchID.UUID] = r.QtyBase
	}
	sold := map[uuid.UUID]decimal.Decimal{}
	cost := map[uuid.UUID]decimal.Decimal{}
	var order []uuid.UUID
	deficit := decimal.Zero
	for _, m := range movs {
		if !m.BatchID.Valid {
			deficit = deficit.Add(m.QtyBase.Neg())
			continue
		}
		b := m.BatchID.UUID
		if _, ok := sold[b]; !ok {
			order = append(order, b) // urutan FIFO dari query
			cost[b] = m.UnitCost
		}
		sold[b] = sold[b].Add(m.QtyBase.Neg())
	}
	var allocs []inventory.Allocation
	for _, b := range order {
		if rem := sold[b].Sub(returned[b]); rem.IsPositive() {
			allocs = append(allocs, inventory.Allocation{BatchID: b, Qty: rem, UnitCost: cost[b]})
		}
	}
	plan, err := inventory.PlanReturn(allocs, deficit, qty)
	if errors.Is(err, inventory.ErrReturnExceedsLine) {
		return returnLine{}, apperr.BusinessRule("return_exceeds_sold", "Retur melebihi sisa yang bisa diretur untuk baris ini")
	}
	if err != nil {
		return returnLine{}, fmt.Errorf("rencana retur: %w", err)
	}
	rl := returnLine{batches: plan.Batches}
	if plan.DeficitReduction.IsPositive() {
		defs, err := q.ListLineDeficitMovements(ctx, nn(ol.ID))
		if err != nil {
			return returnLine{}, fmt.Errorf("mutasi defisit: %w", err)
		}
		rest := plan.DeficitReduction
		for _, m := range defs {
			if rest.IsZero() {
				break
			}
			take := decimal.Min(m.QtyBase.Neg(), rest)
			rl.cuts = append(rl.cuts, deficitCut{id: m.ID, now: m.QtyBase, take: take})
			rest = rest.Sub(take)
		}
		if rest.IsPositive() {
			return returnLine{}, fmt.Errorf("defisit baris %s tidak cukup untuk dikurangi %s", ol.ID, rest)
		}
	}
	return rl, nil
}

// applyReturns menulis rencana retur: kurangi/hapus mutasi defisit, kembalikan qty ke batch, catat sale_return.
func applyReturns(ctx context.Context, q *store.Queries, mv movementWriter, plans []returnLine, lineIDs []uuid.UUID) error {
	for _, p := range plans {
		for _, c := range p.cuts {
			left := c.now.Add(c.take) // qty_base negatif + bagian yang dibatalkan
			var err error
			if left.IsZero() {
				err = q.SoftDeleteMovement(ctx, c.id)
			} else {
				err = q.SetMovementQty(ctx, store.SetMovementQtyParams{ID: c.id, QtyBase: left})
			}
			if err != nil {
				return fmt.Errorf("kurangi defisit: %w", err)
			}
		}
		for _, b := range p.batches {
			if err := stock.AddRemaining(ctx, q, b.BatchID, b.Qty); err != nil {
				return err
			}
			if err := mv.write(ctx, store.MovementTypeSaleReturn, p.item, uuid.NullUUID{UUID: b.BatchID, Valid: true}, b.Qty, b.UnitCost, lineIDs[p.line]); err != nil {
				return err
			}
		}
	}
	return nil
}
