package purchases

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"glorypos/server/internal/apperr"
	"glorypos/server/internal/auth"
	"glorypos/server/internal/stock"
	"glorypos/server/internal/store"
	"glorypos/shared/api"
	"glorypos/shared/numbering"
)

// Bagian "stasiun" pada nomor dokumen pembelian: faktur UTM-BL-2611-00001, retur UTM-BR-2611-00001.
const (
	docPrefix       = "BL"
	returnDocPrefix = "BR"
)

type errReplay struct{ existing api.Purchase }

func (errReplay) Error() string { return "faktur dengan id itu sudah ada" }

func idConflict() error {
	return apperr.New(api.CodeConflict, "Faktur dengan id itu sudah ada dengan isi berbeda",
		api.ErrorDetail{Field: "id", Issue: "already_exists"})
}

func replayResult(d *doc, existing api.Purchase) (api.Purchase, bool, error) {
	if canonOfPurchase(existing, d.req.DueDate != nil) == canonOfRequest(d) {
		return existing, false, nil
	}
	return api.Purchase{}, false, idConflict()
}

// Post memposting satu faktur PBF: batch dan mutasi masuk per baris, last_cost, lalu melunasi defisit barang itu
// (tertua dulu) dan memperbarui HPP nota yang tadinya sementara. created = false bila ini pengulangan persis.
func (s *Service) Post(ctx context.Context, actor auth.Principal, req api.PurchaseCreateRequest) (p api.Purchase, created bool, err error) {
	if req.OutletID != uuid.Nil {
		if err := actor.CheckOutlet(req.OutletID); err != nil {
			return api.Purchase{}, false, err
		}
	}
	d, err := validateStatic(req, s.now())
	if err != nil {
		return api.Purchase{}, false, err
	}
	q := store.New(s.pool)
	if row, err := q.GetPurchase(ctx, req.ID); err == nil {
		ex, err := loadPurchase(ctx, q, row)
		if err != nil {
			return api.Purchase{}, false, err
		}
		return replayResult(d, ex)
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return api.Purchase{}, false, fmt.Errorf("cek faktur: %w", err)
	}

	err = store.WithTx(ctx, s.pool, func(q *store.Queries) error {
		var err error
		p, err = s.postTx(ctx, q, actor, d)
		return err
	})
	var rp errReplay
	if errors.As(err, &rp) {
		return replayResult(d, rp.existing)
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		switch pg.ConstraintName {
		case "purchases_pkey": // dua permintaan sama persis serentak
			row, gerr := q.GetPurchase(ctx, req.ID)
			if gerr != nil {
				return api.Purchase{}, false, fmt.Errorf("baca faktur pemenang: %w", gerr)
			}
			ex, gerr := loadPurchase(ctx, q, row)
			if gerr != nil {
				return api.Purchase{}, false, gerr
			}
			return replayResult(d, ex)
		case "purchases_outlet_id_number_key":
			return api.Purchase{}, false, &apperr.Error{Code: api.CodeDuplicateNumber, Message: "Nomor faktur bentrok dengan faktur lain", Cause: err}
		}
	}
	if err != nil {
		return api.Purchase{}, false, err
	}
	return p, true, nil
}

// requireExpiry membaca setting require_expiry_on_purchase (override outlet menang atas global); bila belum ada: true.
func requireExpiry(ctx context.Context, q *store.Queries, outlet uuid.UUID) (bool, error) {
	rows, err := q.ListSettingsForScope(ctx, nn(outlet))
	if err != nil {
		return false, fmt.Errorf("baca pengaturan: %w", err)
	}
	required := true
	for _, r := range rows { // urut (key, outlet NULL dulu): baris terakhir per key = yang berlaku
		if r.Key != "require_expiry_on_purchase" {
			continue
		}
		var b bool
		if err := json.Unmarshal(r.Value, &b); err != nil {
			return false, fmt.Errorf("pengaturan require_expiry_on_purchase bukan true/false: %w", err)
		}
		required = b
	}
	return required, nil
}

func (s *Service) postTx(ctx context.Context, q *store.Queries, actor auth.Principal, d *doc) (api.Purchase, error) {
	req := d.req
	var v vd

	outlet, err := q.GetOutlet(ctx, req.OutletID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !outlet.IsActive) {
		return api.Purchase{}, apperr.Validation("Outlet tidak ditemukan atau nonaktif", api.ErrorDetail{Field: "outlet_id", Issue: "not_found"})
	}
	if err != nil {
		return api.Purchase{}, fmt.Errorf("ambil outlet: %w", err)
	}
	loc, err := time.LoadLocation(outlet.Timezone)
	if err != nil {
		return api.Purchase{}, fmt.Errorf("zona waktu outlet %q: %w", outlet.Timezone, err)
	}

	// Nomor dulu (kunci baris doc_sequences), baru kunci barang: urutan yang sama di semua dokumen.
	local := req.OccurredAt.In(loc)
	prefix := docPrefix
	if d.isReturn {
		prefix = returnDocPrefix
	}
	seq, err := q.NextDocNumber(ctx, store.NextDocNumberParams{OutletID: req.OutletID, Prefix: prefix, Period: local.Format("0601")})
	if err != nil {
		return api.Purchase{}, fmt.Errorf("nomor dokumen: %w", err)
	}
	number, err := numbering.Format(outlet.Code, prefix, local.Year()%100, int(local.Month()), int(seq))
	if err != nil {
		return api.Purchase{}, fmt.Errorf("nomor dokumen: %w", err)
	}
	if row, err := q.GetPurchase(ctx, req.ID); err == nil {
		ex, err := loadPurchase(ctx, q, row)
		if err != nil {
			return api.Purchase{}, err
		}
		return api.Purchase{}, errReplay{existing: ex}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return api.Purchase{}, fmt.Errorf("cek faktur: %w", err)
	}

	if d.isReturn {
		return s.postReturnTx(ctx, q, actor, d, number)
	}

	// ---- validasi terhadap data ----
	supplier, err := q.GetPartner(ctx, req.SupplierID)
	supplierOK := err == nil && supplier.Type == store.PartnerTypeSupplier
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return api.Purchase{}, fmt.Errorf("ambil pemasok: %w", err)
	}
	if !supplierOK {
		v.add("supplier_id", "not_found", "supplier")
	}
	needExpiry, err := requireExpiry(ctx, q, req.OutletID)
	if err != nil {
		return api.Purchase{}, err
	}
	itemIDs := make([]uuid.UUID, 0, len(d.lines))
	for _, l := range d.lines {
		itemIDs = append(itemIDs, l.in.ItemID)
	}
	itemIDs = stock.SortedUnique(itemIDs)
	rows, err := q.ListItemsByIDs(ctx, itemIDs)
	if err != nil {
		return api.Purchase{}, fmt.Errorf("ambil barang: %w", err)
	}
	items := make(map[uuid.UUID]store.Item, len(rows))
	for _, r := range rows {
		items[r.ID] = r
	}
	units, err := q.ListItemUnitsForItems(ctx, itemIDs)
	if err != nil {
		return api.Purchase{}, fmt.Errorf("ambil satuan barang: %w", err)
	}
	unitOf := map[[2]uuid.UUID]store.ItemUnit{}
	for _, u := range units {
		unitOf[[2]uuid.UUID{u.ItemID, u.UnitID}] = u
	}
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
	for i, l := range d.lines {
		f := func(n string) string { return fmt.Sprintf("lines[%d].%s", i, n) }
		it, ok := items[l.in.ItemID]
		switch {
		case !ok:
			v.add(f("item_id"), "not_found", "")
		case it.Kind != store.ItemKindStock:
			v.add(f("item_id"), "not_purchasable", "hanya barang kind stock yang dibeli")
		case !it.IsActive:
			v.add(f("item_id"), "not_active", "")
		}
		if ok {
			if u, found := unitOf[[2]uuid.UUID{l.in.ItemID, l.in.UnitID}]; !found {
				v.add(f("unit_id"), "not_item_unit", "salah satu satuan barang ini")
			} else if !u.Conversion.Equal(l.in.Conversion.Decimal) {
				v.mismatch(f("conversion"), "conversion_mismatch", u.Conversion, l.in.Conversion.Decimal, 3)
			}
		}
		switch {
		case l.expiry == nil && needExpiry:
			v.add(f("expiry_date"), "required", "tanggal kedaluwarsa wajib (pengaturan require_expiry_on_purchase)")
		case l.expiry != nil && l.expiry.Before(today):
			v.add(f("expiry_date"), "before_purchase_date", "tidak boleh sebelum tanggal faktur")
		}
	}
	if err := v.err(); err != nil {
		return api.Purchase{}, err
	}
	if inv := d.req.SupplierInvoiceNo; inv != nil {
		if _, err := q.FindSupplierInvoice(ctx, store.FindSupplierInvoiceParams{OutletID: req.OutletID, SupplierID: nn(req.SupplierID), Lower: *inv}); err == nil {
			return api.Purchase{}, &apperr.Error{Code: api.CodeConflict, Message: "Faktur PBF dengan nomor itu sudah dimasukkan",
				Details: []api.ErrorDetail{{Field: "supplier_invoice_no", Issue: "already_exists"}}}
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return api.Purchase{}, fmt.Errorf("cek nomor faktur PBF: %w", err)
		}
	}

	// ---- tulis faktur ----
	if err := stock.LockItems(ctx, q, req.OutletID, itemIDs); err != nil {
		return api.Purchase{}, err
	}
	due := d.dueDate
	if due == nil && req.PaidAmount.LessThan(req.Total.Decimal) && supplier.PaymentTermDays > 0 { // dari termin pemasok
		t := today.AddDate(0, 0, int(supplier.PaymentTermDays))
		due = &t
	}
	status := store.PaymentStatusUnpaid
	switch {
	case req.PaidAmount.GreaterThanOrEqual(req.Total.Decimal):
		status = store.PaymentStatusPaid
	case req.PaidAmount.IsPositive():
		status = store.PaymentStatusPartial
	}
	row, err := q.InsertPurchase(ctx, store.InsertPurchaseParams{
		ID: req.ID, OutletID: req.OutletID, Number: number, SupplierInvoiceNo: txt(d.req.SupplierInvoiceNo), SupplierID: nn(req.SupplierID),
		OccurredAt: req.OccurredAt.UTC(), DueDate: date(due), Subtotal: req.Subtotal.Decimal, Discount: req.Discount.Decimal, Tax: req.Tax.Decimal,
		OtherCost: req.OtherCost.Decimal, Total: req.Total.Decimal, PaidAmount: req.PaidAmount.Decimal, PaymentStatus: status,
		Notes: txt(d.req.Notes), CreatedBy: nn(actor.UserID),
	})
	if err != nil {
		return api.Purchase{}, fmt.Errorf("simpan faktur: %w", err)
	}

	cogs := stock.CogsDeltas{}
	for i, l := range d.lines {
		lineID, batchID, movID := uuid.Nil, uuid.Nil, uuid.Nil
		for _, dst := range []*uuid.UUID{&lineID, &batchID, &movID} {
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
			Tax: l.in.Tax.Decimal, Total: l.in.Total.Decimal, BatchNo: txt(l.batchNo), ExpiryDate: date(l.expiry), RefLineID: uuid.NullUUID{},
		}); err != nil {
			return api.Purchase{}, fmt.Errorf("simpan baris faktur: %w", err)
		}
		if err := q.InsertStockBatch(ctx, store.InsertStockBatchParams{
			ID: batchID, OutletID: req.OutletID, ItemID: l.in.ItemID, PurchaseLineID: nn(lineID), BatchNo: txt(l.batchNo), ExpiryDate: date(l.expiry),
			ReceivedAt: req.OccurredAt.UTC(), UnitCost: l.unitCost, QtyIn: l.in.QtyBase.Decimal,
		}); err != nil {
			return api.Purchase{}, fmt.Errorf("simpan batch: %w", err)
		}
		if err := q.InsertStockMovement(ctx, store.InsertStockMovementParams{
			ID: movID, OutletID: req.OutletID, ItemID: l.in.ItemID, BatchID: nn(batchID), Type: store.MovementTypePurchase, QtyBase: l.in.QtyBase.Decimal,
			UnitCost: l.unitCost, RefTable: pgtype.Text{String: "purchases", Valid: true}, RefID: nn(row.ID), RefLineID: nn(lineID),
			OccurredAt: req.OccurredAt.UTC(), CreatedBy: nn(actor.UserID),
		}); err != nil {
			return api.Purchase{}, fmt.Errorf("simpan mutasi masuk: %w", err)
		}
		if err := stock.SettleDeficits(ctx, q, req.OutletID, l.in.ItemID, batchID, l.unitCost, l.in.QtyBase.Decimal, req.OccurredAt, cogs); err != nil {
			return api.Purchase{}, err
		}
		// last_cost mengikuti pembelian terbaru menurut tanggal; faktur bertanggal lebih lama tidak menimpanya.
		if newer, err := q.HasNewerPurchaseBatch(ctx, store.HasNewerPurchaseBatchParams{OutletID: req.OutletID, ItemID: l.in.ItemID, ReceivedAt: req.OccurredAt.UTC()}); err != nil {
			return api.Purchase{}, fmt.Errorf("cek pembelian lebih baru: %w", err)
		} else if !newer {
			if err := q.SetItemLastCost(ctx, store.SetItemLastCostParams{ID: l.in.ItemID, LastCost: l.unitCost}); err != nil {
				return api.Purchase{}, fmt.Errorf("ubah last_cost: %w", err)
			}
		}
	}
	if err := cogs.Apply(ctx, q); err != nil {
		return api.Purchase{}, err
	}
	s.log.InfoContext(ctx, "faktur pembelian diposting", "purchase_id", row.ID, "number", number, "lines", len(d.lines), "user_id", actor.UserID)
	return loadPurchase(ctx, q, row)
}
