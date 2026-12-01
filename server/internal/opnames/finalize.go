package opnames

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/shopspring/decimal"

	"glorypos/server/internal/apperr"
	"glorypos/server/internal/auth"
	"glorypos/server/internal/stock"
	"glorypos/server/internal/store"
	"glorypos/shared/api"
	"glorypos/shared/money"
)

// Finalize menerapkan selisih tiap baris sebagai mutasi stok pada saat ini:
//   - selisih plus: batch baru (source opname_in) pada items.last_cost dengan expiry_date baris, lalu defisit barang itu
//     dilunasi (tertua dulu);
//   - selisih minus: opname_out FIFO (atau dari batch yang disebut baris). Stok yang sudah tidak cukup (terjual setelah
//     dihitung) ditolak 422 opname_exceeds_stock: hitung ulang barisnya, opname tidak pernah menciptakan defisit;
//   - nol: tidak ada mutasi.
//
// Yang diterapkan adalah selisih (diff_qty), bukan "stok = hasil hitung", jadi penjualan setelah counted_at tetap benar.
// unit_cost dan diff_value baris menjadi nilai sebenarnya; opname menjadi posted dan tidak bisa diubah. Audit log ditulis.
func (s *Service) Finalize(ctx context.Context, actor auth.Principal, id uuid.UUID) (api.Opname, error) {
	var out api.Opname
	err := store.WithTx(ctx, s.pool, func(q *store.Queries) error {
		// Urutan kunci sama dengan dokumen lain: barang dulu, baru baris dokumen (lihat paket stock).
		probe, err := q.GetOpname(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return notFound()
		}
		if err != nil {
			return fmt.Errorf("ambil opname: %w", err)
		}
		if err := actor.CheckOutlet(probe.OutletID); err != nil {
			return notFound()
		}
		probeLines, err := q.ListOpnameLines(ctx, id)
		if err != nil {
			return fmt.Errorf("baris opname: %w", err)
		}
		locked := make([]uuid.UUID, len(probeLines))
		for i, l := range probeLines {
			locked[i] = l.ItemID
		}
		if err := stock.LockItems(ctx, q, probe.OutletID, locked); err != nil {
			return err
		}
		o, err := q.GetOpnameForUpdate(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return notFound()
		}
		if err != nil {
			return fmt.Errorf("ambil opname: %w", err)
		}
		if o.Status != store.DocStatusDraft {
			return apperr.BusinessRule("opname_already_finalized", "Opname sudah difinalisasi")
		}
		lines, err := q.ListOpnameLines(ctx, id)
		if err != nil {
			return fmt.Errorf("baris opname: %w", err)
		}
		if len(lines) == 0 {
			return apperr.BusinessRule("opname_empty", "Opname belum punya baris hitung")
		}
		lockedSet := map[uuid.UUID]bool{}
		for _, id := range locked {
			lockedSet[id] = true
		}
		itemIDs := make([]uuid.UUID, 0, len(lines))
		for _, l := range lines {
			if !lockedSet[l.ItemID] { // baris ditambah di antara pembacaan dan penguncian: ulangi
				return apperr.New(api.CodeConflict, "Opname berubah saat difinalisasi; coba lagi", api.ErrorDetail{Field: "lines", Issue: "changed"})
			}
			itemIDs = append(itemIDs, l.ItemID)
		}
		itemIDs = stock.SortedUnique(itemIDs)
		itemRows, err := q.ListItemsByIDs(ctx, itemIDs)
		if err != nil {
			return fmt.Errorf("ambil barang: %w", err)
		}
		items := make(map[uuid.UUID]store.Item, len(itemRows))
		for _, r := range itemRows {
			items[r.ID] = r
		}
		book := stock.NewBook(q, o.OutletID)
		if err := book.Load(ctx, itemIDs); err != nil {
			return err
		}

		now := s.now().UTC()
		cogs := stock.CogsDeltas{}
		var problems []api.ErrorDetail
		var totalDiff decimal.Decimal
		var plus, minus int
		write := func(line store.StockOpnameLine, typ store.MovementType, batch uuid.NullUUID, qty, cost decimal.Decimal) error {
			mid, err := uuid.NewV7()
			if err != nil {
				return fmt.Errorf("uuid: %w", err)
			}
			if err := q.InsertStockMovement(ctx, store.InsertStockMovementParams{
				ID: mid, OutletID: o.OutletID, ItemID: line.ItemID, BatchID: batch, Type: typ, QtyBase: qty, UnitCost: cost,
				RefTable: pgtype.Text{String: "stock_opnames", Valid: true}, RefID: nn(o.ID), RefLineID: nn(line.ID),
				OccurredAt: now, CreatedBy: nn(actor.UserID),
			}); err != nil {
				return fmt.Errorf("simpan mutasi opname: %w", err)
			}
			return nil
		}
		for i, l := range lines {
			field := fmt.Sprintf("lines[%d]", i)
			diff := l.DiffQty
			switch {
			case diff.IsZero():
				if err := q.SetOpnameLineResult(ctx, store.SetOpnameLineResultParams{ID: l.ID, UnitCost: l.UnitCost, DiffValue: decimal.Zero}); err != nil {
					return fmt.Errorf("simpan hasil baris: %w", err)
				}
			case diff.IsPositive():
				cost := items[l.ItemID].LastCost
				bid, err := uuid.NewV7()
				if err != nil {
					return fmt.Errorf("uuid: %w", err)
				}
				if err := q.InsertOpnameBatch(ctx, store.InsertOpnameBatchParams{ID: bid, OutletID: o.OutletID, ItemID: l.ItemID,
					ExpiryDate: l.ExpiryDate, ReceivedAt: now, UnitCost: cost, QtyIn: diff}); err != nil {
					return fmt.Errorf("simpan batch opname: %w", err)
				}
				if err := write(l, store.MovementTypeOpnameIn, nn(bid), diff, cost); err != nil {
					return err
				}
				if err := stock.SettleDeficits(ctx, q, o.OutletID, l.ItemID, bid, cost, diff, now, cogs); err != nil {
					return err
				}
				val := money.Money(diff.Mul(cost))
				if err := q.SetOpnameLineResult(ctx, store.SetOpnameLineResultParams{ID: l.ID, UnitCost: cost, DiffValue: val}); err != nil {
					return fmt.Errorf("simpan hasil baris: %w", err)
				}
				totalDiff = totalDiff.Add(val)
				plus++
			default: // minus
				want := diff.Neg()
				var pieces []piece
				if l.BatchID.Valid {
					b, err := q.GetStockBatch(ctx, l.BatchID.UUID)
					if err != nil {
						return fmt.Errorf("ambil batch %s: %w", l.BatchID.UUID, err)
					}
					rem, err := q.GetBatchRemaining(ctx, b.ID) // batch terkunci lewat kunci barang + Book.Load
					if err != nil {
						return fmt.Errorf("baca sisa batch: %w", err)
					}
					if rem.LessThan(want) {
						problems = append(problems, api.ErrorDetail{Field: field + ".physical_qty", Issue: "opname_exceeds_stock",
							Expected: "selisih " + want.StringFixed(3) + " <= sisa batch " + rem.StringFixed(3), Actual: l.PhysicalQty.StringFixed(3)})
						continue
					}
					if err := stock.AddRemaining(ctx, q, b.ID, want.Neg()); err != nil {
						return err
					}
					pieces = []piece{{batch: b.ID, qty: want, cost: b.UnitCost}}
				} else {
					allocs, deficit, err := book.Allocate(l.ItemID, want)
					if err != nil {
						return err
					}
					if deficit.IsPositive() {
						problems = append(problems, api.ErrorDetail{Field: field + ".physical_qty", Issue: "opname_exceeds_stock",
							Expected: "selisih " + want.StringFixed(3) + " <= stok tersedia " + want.Sub(deficit).StringFixed(3), Actual: l.PhysicalQty.StringFixed(3)})
						continue
					}
					for _, a := range allocs {
						pieces = append(pieces, piece{batch: a.BatchID, qty: a.Qty, cost: a.UnitCost})
					}
				}
				value := decimal.Zero
				for _, p := range pieces {
					if err := write(l, store.MovementTypeOpnameOut, nn(p.batch), p.qty.Neg(), p.cost); err != nil {
						return err
					}
					value = value.Add(p.qty.Mul(p.cost))
				}
				val := money.Money(value.Neg())
				if err := q.SetOpnameLineResult(ctx, store.SetOpnameLineResultParams{ID: l.ID, UnitCost: money.Cost(value.Div(want)), DiffValue: val}); err != nil {
					return fmt.Errorf("simpan hasil baris: %w", err)
				}
				totalDiff = totalDiff.Add(val)
				minus++
			}
		}
		if len(problems) > 0 {
			return &apperr.Error{Code: api.CodeBusinessRule, Message: "Stok sudah berkurang sejak dihitung; hitung ulang baris yang ditandai", Details: problems}
		}
		if err := book.Flush(ctx); err != nil {
			return err
		}
		if err := cogs.Apply(ctx, q); err != nil {
			return err
		}
		done, err := q.FinalizeOpname(ctx, store.FinalizeOpnameParams{ID: o.ID, FinalizedAt: &now})
		if err != nil {
			return fmt.Errorf("tandai opname final: %w", err)
		}
		before, _ := json.Marshal(map[string]any{"status": o.Status, "number": o.Number})
		after, _ := json.Marshal(map[string]any{"status": done.Status, "lines": len(lines), "plus_lines": plus, "minus_lines": minus,
			"diff_value": totalDiff.StringFixed(2)})
		if err := q.InsertAuditLog(ctx, store.InsertAuditLogParams{
			UserID: nn(actor.UserID), OutletID: nn(o.OutletID), Action: "finalize_opname", Entity: "stock_opnames", EntityID: nn(o.ID), Before: before, After: after,
		}); err != nil {
			return fmt.Errorf("audit opname: %w", err)
		}
		out, err = load(ctx, q, done)
		return err
	})
	if err != nil {
		return api.Opname{}, err
	}
	s.log.InfoContext(ctx, "opname difinalisasi", "opname_id", id, "user_id", actor.UserID)
	return out, nil
}

type piece struct {
	batch     uuid.UUID
	qty, cost decimal.Decimal
}
