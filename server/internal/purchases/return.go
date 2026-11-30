package purchases

import (
	"context"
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
)

// postReturnTx memposting retur pembelian (barang dikembalikan ke PBF): stok keluar dari batch faktur asal sebesar qty
// retur pada biaya batch itu. Urutan kunci sama dengan dokumen lain: nomor (sudah diambil pemanggil) -> kunci barang ->
// baris faktur asal -> batch.
//
// Retur tidak menyentuh defisit, last_cost, maupun hutang faktur asal (pengurangan hutang diurus modul hutang, Fase 3).
func (s *Service) postReturnTx(ctx context.Context, q *store.Queries, actor auth.Principal, d *doc, number string) (api.Purchase, error) {
	req := d.req
	var v vd
	itemIDs := make([]uuid.UUID, 0, len(d.lines))
	for _, l := range d.lines {
		itemIDs = append(itemIDs, l.in.ItemID)
	}
	itemIDs = stock.SortedUnique(itemIDs)
	if err := stock.LockItems(ctx, q, req.OutletID, itemIDs); err != nil {
		return api.Purchase{}, err
	}

	orig, err := q.GetPurchaseForUpdate(ctx, *req.RefPurchaseID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && orig.OutletID != req.OutletID) {
		return api.Purchase{}, apperr.Validation("Faktur asal tidak ditemukan", api.ErrorDetail{Field: "ref_purchase_id", Issue: "not_found"})
	}
	if err != nil {
		return api.Purchase{}, fmt.Errorf("ambil faktur asal: %w", err)
	}
	if orig.Type != store.PurchaseTypePurchase || orig.Status != store.DocStatusPosted {
		return api.Purchase{}, apperr.BusinessRule("ref_purchase_not_returnable", "Hanya faktur pembelian yang masih berlaku yang bisa diretur")
	}
	if !orig.SupplierID.Valid || orig.SupplierID.UUID != req.SupplierID {
		return api.Purchase{}, apperr.Validation("Pemasok tidak sama dengan faktur asal",
			api.ErrorDetail{Field: "supplier_id", Issue: "supplier_mismatch", Expected: uuidStr(orig.SupplierID), Actual: req.SupplierID.String()})
	}

	origLines, err := q.ListPurchaseLines(ctx, orig.ID)
	if err != nil {
		return api.Purchase{}, fmt.Errorf("baris faktur asal: %w", err)
	}
	byID := make(map[uuid.UUID]store.PurchaseLine, len(origLines))
	for _, l := range origLines {
		byID[l.ID] = l
	}
	batches, err := q.ListPurchaseBatches(ctx, orig.ID)
	if err != nil {
		return api.Purchase{}, fmt.Errorf("batch faktur asal: %w", err)
	}
	batchOf := make(map[uuid.UUID]store.StockBatch, len(batches))
	batchIDs := make([]uuid.UUID, 0, len(batches))
	for _, b := range batches {
		if b.PurchaseLineID.Valid {
			batchOf[b.PurchaseLineID.UUID] = b
		}
		batchIDs = append(batchIDs, b.ID)
	}
	locked, err := q.LockBatchesByIDs(ctx, stock.SortedUnique(batchIDs))
	if err != nil {
		return api.Purchase{}, fmt.Errorf("kunci batch: %w", err)
	}
	remaining := make(map[uuid.UUID]decimal.Decimal, len(locked))
	for _, b := range locked {
		remaining[b.ID] = b.QtyRemaining
	}
	prior, err := q.SumReturnedByLine(ctx, nn(orig.ID))
	if err != nil {
		return api.Purchase{}, fmt.Errorf("retur sebelumnya: %w", err)
	}
	returned := make(map[uuid.UUID]store.SumReturnedByLineRow, len(prior))
	for _, r := range prior {
		returned[r.RefLineID.UUID] = r
	}

	// ---- validasi terhadap faktur asal ----
	for i, l := range d.lines {
		f := func(n string) string { return fmt.Sprintf("lines[%d].%s", i, n) }
		o, ok := byID[*l.in.RefLineID]
		if !ok {
			v.add(f("ref_line_id"), "not_found", "baris faktur asal")
			continue
		}
		if o.ItemID != l.in.ItemID {
			v.add(f("item_id"), "item_mismatch", o.ItemID.String())
		}
		if o.UnitID != l.in.UnitID {
			v.add(f("unit_id"), "unit_mismatch", o.UnitID.String())
		}
		if !o.Conversion.Equal(l.in.Conversion.Decimal) {
			v.mismatch(f("conversion"), "conversion_mismatch", o.Conversion, l.in.Conversion.Decimal, 3)
		}
		if !o.Price.Equal(l.in.Price.Decimal) {
			v.mismatch(f("price"), "price_mismatch", o.Price, l.in.Price.Decimal, 4)
		}
		if !o.DiscountPct.Equal(l.in.DiscountPct.Decimal) {
			v.mismatch(f("discount_pct"), "discount_mismatch", o.DiscountPct, l.in.DiscountPct.Decimal, 4)
		}
	}
	if err := v.err(); err != nil {
		return api.Purchase{}, err
	}
	var rules []api.ErrorDetail
	for i, l := range d.lines {
		f := func(n string) string { return fmt.Sprintf("lines[%d].%s", i, n) }
		o := byID[*l.in.RefLineID]
		before := returned[o.ID]
		if total := before.QtyBase.Add(l.in.QtyBase.Decimal); total.GreaterThan(o.QtyBase) {
			rules = append(rules, api.ErrorDetail{Field: f("qty"), Issue: "return_exceeds_purchased",
				Expected: "<= " + o.QtyBase.Sub(before.QtyBase).StringFixed(3) + " (satuan dasar)", Actual: l.in.QtyBase.StringFixed(3)})
		}
		if total := before.Total.Add(l.in.Total.Decimal); total.GreaterThan(o.Total) {
			rules = append(rules, api.ErrorDetail{Field: f("total"), Issue: "credit_exceeds_purchased",
				Expected: "<= " + o.Total.Sub(before.Total).StringFixed(2), Actual: l.in.Total.StringFixed(2)})
		}
		b, ok := batchOf[o.ID]
		if !ok {
			return api.Purchase{}, fmt.Errorf("baris faktur %s tidak punya batch", o.ID)
		}
		if rem := remaining[b.ID]; rem.LessThan(l.in.QtyBase.Decimal) {
			rules = append(rules, api.ErrorDetail{Field: f("qty"), Issue: "batch_insufficient",
				Expected: "<= " + rem.StringFixed(3) + " (sisa batch, satuan dasar)", Actual: l.in.QtyBase.StringFixed(3)})
		}
	}
	if len(rules) > 0 {
		msg := "Retur melebihi yang dibeli atau stok batch asal sudah tidak cukup"
		return api.Purchase{}, &apperr.Error{Code: api.CodeBusinessRule, Message: msg, Details: rules}
	}

	// ---- tulis retur ----
	row, err := q.InsertPurchaseReturn(ctx, store.InsertPurchaseReturnParams{
		ID: req.ID, OutletID: req.OutletID, Number: number, SupplierInvoiceNo: txt(req.SupplierInvoiceNo), SupplierID: nn(req.SupplierID),
		RefPurchaseID: nn(orig.ID), OccurredAt: req.OccurredAt.UTC(), Subtotal: req.Total.Decimal, Notes: txt(req.Notes), CreatedBy: nn(actor.UserID),
	})
	if err != nil {
		return api.Purchase{}, fmt.Errorf("simpan retur: %w", err)
	}
	for i, l := range d.lines {
		o := byID[*l.in.RefLineID]
		b := batchOf[o.ID]
		lineID, movID := uuid.Nil, uuid.Nil
		for _, dst := range []*uuid.UUID{&lineID, &movID} {
			if *dst, err = uuid.NewV7(); err != nil {
				return api.Purchase{}, fmt.Errorf("uuid: %w", err)
			}
		}
		if l.in.ID != nil && *l.in.ID != uuid.Nil {
			lineID = *l.in.ID
		}
		if err := q.InsertPurchaseLine(ctx, store.InsertPurchaseLineParams{
			ID: lineID, PurchaseID: row.ID, LineNo: int32(i + 1), ItemID: l.in.ItemID, UnitID: l.in.UnitID, Qty: l.in.Qty.Decimal,
			Conversion: l.in.Conversion.Decimal, QtyBase: l.in.QtyBase.Decimal, Price: l.in.Price.Decimal, DiscountPct: l.in.DiscountPct.Decimal,
			Tax: l.in.Tax.Decimal, Total: l.in.Total.Decimal, BatchNo: o.BatchNo, ExpiryDate: o.ExpiryDate, RefLineID: nn(o.ID),
		}); err != nil {
			return api.Purchase{}, fmt.Errorf("simpan baris retur: %w", err)
		}
		if err := q.InsertStockMovement(ctx, store.InsertStockMovementParams{
			ID: movID, OutletID: req.OutletID, ItemID: l.in.ItemID, BatchID: nn(b.ID), Type: store.MovementTypePurchaseReturn,
			QtyBase: l.in.QtyBase.Decimal.Neg(), UnitCost: b.UnitCost, RefTable: pgtype.Text{String: "purchases", Valid: true},
			RefID: nn(row.ID), RefLineID: nn(lineID), OccurredAt: req.OccurredAt.UTC(), CreatedBy: nn(actor.UserID),
		}); err != nil {
			return api.Purchase{}, fmt.Errorf("simpan mutasi retur: %w", err)
		}
		if err := stock.AddRemaining(ctx, q, b.ID, l.in.QtyBase.Decimal.Neg()); err != nil {
			return api.Purchase{}, err
		}
	}
	s.log.InfoContext(ctx, "retur pembelian diposting", "purchase_id", row.ID, "number", number, "ref_purchase_id", orig.ID,
		"lines", len(d.lines), "user_id", actor.UserID)
	return loadPurchase(ctx, q, row)
}

func uuidStr(n uuid.NullUUID) string {
	if !n.Valid {
		return ""
	}
	return n.UUID.String()
}
