package stock

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"glorypos/server/internal/store"
	"glorypos/shared/inventory"
	"glorypos/shared/money"
)

// CogsDeltas mengumpulkan perubahan HPP baris jual akibat pelunasan defisit selama satu faktur.
type CogsDeltas map[uuid.UUID]*lineDelta // per sale_line

type lineDelta struct {
	saleID uuid.UUID
	delta  decimal.Decimal // selisih tepat (biaya batch - biaya sementara) x qty, belum dibulatkan
}

func (c CogsDeltas) add(lineID, saleID uuid.UUID, d decimal.Decimal) {
	if ld, ok := c[lineID]; ok {
		ld.delta = ld.delta.Add(d)
		return
	}
	c[lineID] = &lineDelta{saleID: saleID, delta: d}
}

// SettleDeficits mengalokasikan batch baru ke defisit tertua barang itu (inventory.SettleDeficits). Mutasi defisit yang
// tertutup penuh diberi batch_id dan biaya batch; yang tertutup sebagian dipecah (sisanya tetap defisit). qty_remaining
// batch berkurang sebesar yang dilunasi. Pengaruhnya ke HPP baris jual dicatat di cogs untuk diterapkan sekali di akhir.
func SettleDeficits(ctx context.Context, q *store.Queries, outlet, item, batch uuid.UUID, cost, qtyIn decimal.Decimal, at time.Time, cogs CogsDeltas) error {
	defs, err := q.ListItemDeficits(ctx, store.ListItemDeficitsParams{OutletID: outlet, ItemID: item})
	if err != nil {
		return fmt.Errorf("daftar defisit: %w", err)
	}
	if len(defs) == 0 {
		return nil
	}
	byID := make(map[uuid.UUID]store.ListItemDeficitsRow, len(defs))
	in := make([]inventory.Deficit, len(defs))
	for i, d := range defs {
		byID[d.ID] = d
		in[i] = inventory.Deficit{ID: d.ID, OccurredAt: d.OccurredAt, Qty: d.QtyBase.Neg()}
	}
	settled, _ := inventory.SettleDeficits(inventory.Batch{ID: batch, ReceivedAt: at, UnitCost: cost, Remaining: qtyIn}, in)
	total := decimal.Zero
	for _, st := range settled {
		d := byID[st.DeficitID]
		if st.Qty.Equal(d.QtyBase.Neg()) { // tertutup penuh: mutasi yang sama sekarang menunjuk batch
			if err := q.SettleDeficitMovement(ctx, store.SettleDeficitMovementParams{ID: d.ID, BatchID: nnUUID(batch), UnitCost: cost}); err != nil {
				return fmt.Errorf("lunasi defisit: %w", err)
			}
		} else { // sebagian: kurangi defisitnya, dan catat bagian yang lunas sebagai mutasi baru pada batch
			if err := q.SetMovementQty(ctx, store.SetMovementQtyParams{ID: d.ID, QtyBase: d.QtyBase.Add(st.Qty)}); err != nil {
				return fmt.Errorf("kurangi defisit: %w", err)
			}
			id, err := uuid.NewV7()
			if err != nil {
				return fmt.Errorf("uuid: %w", err)
			}
			if err := q.InsertStockMovement(ctx, store.InsertStockMovementParams{
				ID: id, OutletID: outlet, ItemID: item, BatchID: nnUUID(batch), Type: d.Type, QtyBase: st.Qty.Neg(), UnitCost: cost,
				RefTable: d.RefTable, RefID: d.RefID, RefLineID: d.RefLineID, OccurredAt: d.OccurredAt, DeviceID: d.DeviceID, CreatedBy: d.CreatedBy,
			}); err != nil {
				return fmt.Errorf("pecah mutasi defisit: %w", err)
			}
		}
		total = total.Add(st.Qty)
		if d.Type == store.MovementTypeSale && d.RefTable.String == "sales" && d.RefLineID.Valid && d.RefID.Valid {
			cogs.add(d.RefLineID.UUID, d.RefID.UUID, st.Qty.Mul(cost.Sub(d.UnitCost)))
		}
	}
	if total.IsPositive() {
		return AddRemaining(ctx, q, batch, total.Neg())
	}
	return nil
}

// Apply menerapkan selisih HPP ke baris jual (cogs, cogs_provisional) dan sales.cogs_total. Urutan baris dan nota
// tetap (id naik) agar dua faktur yang menyentuh nota yang sama tidak saling mengunci.
func (c CogsDeltas) Apply(ctx context.Context, q *store.Queries) error {
	lineIDs := make([]uuid.UUID, 0, len(c))
	for id := range c {
		lineIDs = append(lineIDs, id)
	}
	slices.SortFunc(lineIDs, func(a, b uuid.UUID) int { return cmp.Compare(a.String(), b.String()) })
	perSale := map[uuid.UUID]decimal.Decimal{}
	for _, id := range lineIDs {
		ld := c[id]
		line, err := q.GetSaleLine(ctx, id)
		if err != nil {
			return fmt.Errorf("ambil baris jual %s: %w", id, err)
		}
		newCogs := money.Money(line.Cogs.Add(ld.delta))
		still, err := q.LineHasDeficit(ctx, nnUUID(id))
		if err != nil {
			return fmt.Errorf("cek defisit baris %s: %w", id, err)
		}
		if err := q.UpdateSaleLineCogs(ctx, store.UpdateSaleLineCogsParams{ID: id, Cogs: newCogs, CogsProvisional: still}); err != nil {
			return fmt.Errorf("ubah HPP baris %s: %w", id, err)
		}
		perSale[ld.saleID] = perSale[ld.saleID].Add(newCogs.Sub(line.Cogs))
	}
	saleIDs := make([]uuid.UUID, 0, len(perSale))
	for id := range perSale {
		saleIDs = append(saleIDs, id)
	}
	slices.SortFunc(saleIDs, func(a, b uuid.UUID) int { return cmp.Compare(a.String(), b.String()) })
	for _, id := range saleIDs {
		if perSale[id].IsZero() {
			continue
		}
		if err := q.AddSaleCogsTotal(ctx, store.AddSaleCogsTotalParams{ID: id, Delta: perSale[id]}); err != nil {
			return fmt.Errorf("ubah HPP nota %s: %w", id, err)
		}
	}
	return nil
}

func nnUUID(id uuid.UUID) uuid.NullUUID { return uuid.NullUUID{UUID: id, Valid: true} }
