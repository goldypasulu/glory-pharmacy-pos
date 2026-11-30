package sales

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/shopspring/decimal"

	"glorypos/server/internal/apperr"
	"glorypos/server/internal/auth"
	"glorypos/server/internal/stock"
	"glorypos/server/internal/store"
	"glorypos/shared/api"
	"glorypos/shared/inventory"
	"glorypos/shared/numbering"
)

// errReplay membatalkan transaksi (nomor yang sudah diambil ikut batal) dan membawa nota yang sudah ada.
type errReplay struct{ existing api.Sale }

func (errReplay) Error() string { return "nota dengan id itu sudah ada" }

func idConflict() error {
	return apperr.New(api.CodeConflict, "Nota dengan id itu sudah ada dengan isi berbeda",
		api.ErrorDetail{Field: "id", Issue: "already_exists"})
}

// replayResult: id yang sama dengan isi sama = nota yang ada (200); isi berbeda = 409.
func replayResult(d *doc, existing api.Sale) (api.Sale, bool, error) {
	if canonOfSale(existing) == canonOfRequest(d) {
		return existing, false, nil
	}
	return api.Sale{}, false, idConflict()
}

// Post memposting satu nota (pos, invoice, atau return) dalam satu transaksi. created = false bila
// permintaan ini pengulangan dari nota yang sama persis (tidak ada yang ditulis).
func (s *Service) Post(ctx context.Context, actor auth.Principal, req api.SaleCreateRequest) (sale api.Sale, created bool, err error) {
	if req.OutletID != uuid.Nil {
		if err := actor.CheckOutlet(req.OutletID); err != nil {
			return api.Sale{}, false, err
		}
	}
	if actor.Role == api.RoleCashier && req.Type != "pos" && oneOf(req.Type, api.SaleTypes) {
		return api.Sale{}, false, apperr.New(api.CodeForbidden, "Kasir hanya boleh membuat penjualan kasir (pos)")
	}
	d, err := validateStatic(req, s.now())
	if err != nil {
		return api.Sale{}, false, err
	}

	// Jalur cepat: permintaan ulang tidak perlu mengambil nomor atau kunci apa pun.
	q := store.New(s.pool)
	if row, err := q.GetSale(ctx, req.ID); err == nil {
		ex, err := loadSale(ctx, q, row)
		if err != nil {
			return api.Sale{}, false, err
		}
		return replayResult(d, ex)
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return api.Sale{}, false, fmt.Errorf("cek nota: %w", err)
	}

	err = store.WithTx(ctx, s.pool, func(q *store.Queries) error {
		var err error
		sale, err = s.postTx(ctx, q, actor, d)
		return err
	})
	var rp errReplay
	if errors.As(err, &rp) {
		return replayResult(d, rp.existing)
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		switch pg.ConstraintName {
		case "sales_pkey": // dua permintaan sama persis serentak: yang kalah membaca hasil yang menang
			row, gerr := q.GetSale(ctx, req.ID)
			if gerr != nil {
				return api.Sale{}, false, fmt.Errorf("baca nota pemenang: %w", gerr)
			}
			ex, gerr := loadSale(ctx, q, row)
			if gerr != nil {
				return api.Sale{}, false, gerr
			}
			return replayResult(d, ex)
		case "sales_outlet_id_number_key":
			return api.Sale{}, false, &apperr.Error{Code: api.CodeDuplicateNumber, Message: "Nomor nota bentrok dengan nota lain", Cause: err}
		}
	}
	if err != nil {
		return api.Sale{}, false, err
	}
	return sale, true, nil
}

// itemInfo adalah barang beserta satuan dan komposisinya.
type itemInfo struct {
	item  store.Item
	units map[uuid.UUID]store.ItemUnit
	comps []inventory.Component
}

// stockPlan: satu mutasi stok yang akan ditulis untuk sebuah baris jual.
type stockMove struct {
	line  int
	item  uuid.UUID
	batch uuid.NullUUID
	qty   decimal.Decimal // negatif = keluar
	cost  decimal.Decimal
}

func (s *Service) postTx(ctx context.Context, q *store.Queries, actor auth.Principal, d *doc) (api.Sale, error) {
	req := d.req
	var v vd

	outlet, err := q.GetOutlet(ctx, req.OutletID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !outlet.IsActive) {
		return api.Sale{}, apperr.Validation("Outlet tidak ditemukan atau nonaktif", api.ErrorDetail{Field: "outlet_id", Issue: "not_found"})
	}
	if err != nil {
		return api.Sale{}, fmt.Errorf("ambil outlet: %w", err)
	}
	loc, err := time.LoadLocation(outlet.Timezone)
	if err != nil {
		return api.Sale{}, fmt.Errorf("zona waktu outlet %q: %w", outlet.Timezone, err)
	}
	devCode := "W"
	if req.DeviceID != nil {
		dev, err := q.GetDevice(ctx, *req.DeviceID)
		switch {
		case errors.Is(err, pgx.ErrNoRows) || (err == nil && dev.OutletID != req.OutletID):
			return api.Sale{}, apperr.Validation("Stasiun kasir tidak ditemukan", api.ErrorDetail{Field: "device_id", Issue: "not_found"})
		case err != nil:
			return api.Sale{}, fmt.Errorf("ambil stasiun: %w", err)
		case !dev.IsActive:
			return api.Sale{}, apperr.Validation("Stasiun kasir nonaktif", api.ErrorDetail{Field: "device_id", Issue: "inactive"})
		}
		devCode = dev.Code
	}

	// Nomor dokumen: baris doc_sequences terkunci sampai commit (berurutan, tanpa lompat; rollback mengembalikannya).
	// Selalu diambil lebih dulu dari kunci stok, supaya urutan penguncian sama di semua jalur.
	local := req.OccurredAt.In(loc)
	seq, err := q.NextDocNumber(ctx, store.NextDocNumberParams{OutletID: req.OutletID, Prefix: devCode, Period: local.Format("0601")})
	if err != nil {
		return api.Sale{}, fmt.Errorf("nomor dokumen: %w", err)
	}
	number, err := numbering.Format(outlet.Code, devCode, local.Year()%100, int(local.Month()), int(seq))
	if err != nil {
		return api.Sale{}, fmt.Errorf("nomor dokumen: %w", err)
	}
	// Permintaan ulang yang menunggu di kunci nomor tadi baru melihat nota pemenang setelah ini.
	if row, err := q.GetSale(ctx, req.ID); err == nil {
		ex, err := loadSale(ctx, q, row)
		if err != nil {
			return api.Sale{}, err
		}
		return api.Sale{}, errReplay{existing: ex}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return api.Sale{}, fmt.Errorf("cek nota: %w", err)
	}

	if err := s.checkParties(ctx, q, req, &v); err != nil {
		return api.Sale{}, err
	}
	isReturn := req.Type == "return"
	items, err := s.loadItems(ctx, q, d, isReturn)
	if err != nil {
		return api.Sale{}, err
	}
	checkLines(d, items, isReturn, &v)

	var origLines map[uuid.UUID]store.SaleLine
	if isReturn {
		// Urutan kunci: barang dulu, baru baris nota asal. Pembelian yang melunasi defisit mengubah baris nota
		// setelah memegang kunci barang; urutan sebaliknya di sini akan membuat deadlock.
		var stockIDs []uuid.UUID
		for _, l := range d.lines {
			if it, ok := items[l.ItemID]; ok && it.item.Kind == store.ItemKindStock {
				stockIDs = append(stockIDs, it.item.ID)
			}
		}
		if err := stock.LockItems(ctx, q, req.OutletID, stockIDs); err != nil {
			return api.Sale{}, err
		}
		if _, origLines, err = s.loadOriginal(ctx, q, req, &v); err != nil {
			return api.Sale{}, err
		}
		checkReturnLines(d, items, origLines, &v)
	}
	if err := v.err(); err != nil {
		return api.Sale{}, err
	}

	// ---- stok ----
	n := len(d.lines)
	lineCogs := make([]decimal.Decimal, n)
	lineProv := make([]bool, n)
	var moves []stockMove
	var plans []returnLine
	if isReturn {
		if plans, err = s.planReturns(ctx, q, d, items, origLines, lineCogs, lineProv); err != nil {
			return api.Sale{}, err
		}
	} else if moves, err = s.allocateSale(ctx, q, d, items, lineCogs, lineProv); err != nil {
		return api.Sale{}, err
	}

	// ---- tulis dokumen ----
	cogsTotal := decimal.Zero
	for _, c := range lineCogs {
		cogsTotal = cogsTotal.Add(c)
	}
	saleID := req.ID
	params := store.InsertSaleParams{
		ID: saleID, OutletID: req.OutletID, DeviceID: nullUUID(req.DeviceID), ShiftID: nullUUID(req.ShiftID),
		Type: store.SaleType(req.Type), Number: number, OccurredAt: req.OccurredAt.UTC(), CustomerID: nullUUID(req.CustomerID),
		DoctorID: nullUUID(req.DoctorID), PrescriptionNo: txtOf(req.PrescriptionNo), PatientName: txtOf(req.PatientName),
		PatientAddress: txtOf(req.PatientAddress), PatientPhone: txtOf(req.PatientPhone), RefSaleID: nullUUID(req.RefSaleID),
		CashierID: uuid.NullUUID{UUID: actor.UserID, Valid: true}, Subtotal: req.Subtotal.Decimal, Discount: req.Discount.Decimal,
		Tax: req.Tax.Decimal, OtherCost: req.OtherCost.Decimal, Rounding: req.Rounding.Decimal, Total: req.Total.Decimal,
		CogsTotal: cogsTotal, CashTendered: req.CashTendered.Decimal, ChangeAmount: req.ChangeAmount.Decimal,
		CreditAmount: req.CreditAmount.Decimal, PaymentStatus: paymentStatus(req), Notes: txtOf(req.Notes),
	}
	if d.dueDate != nil {
		params.DueDate = pgtype.Date{Time: *d.dueDate, Valid: true}
	}
	row, err := q.InsertSale(ctx, params)
	if err != nil {
		return api.Sale{}, fmt.Errorf("simpan nota: %w", err)
	}
	lineIDs := make([]uuid.UUID, n)
	for i, l := range d.lines {
		id := uuid.Nil
		if l.ID != nil {
			id = *l.ID
		}
		if id == uuid.Nil {
			if id, err = uuid.NewV7(); err != nil {
				return api.Sale{}, fmt.Errorf("uuid: %w", err)
			}
		}
		lineIDs[i] = id
		if err := q.InsertSaleLine(ctx, store.InsertSaleLineParams{
			ID: id, SaleID: saleID, LineNo: int32(i + 1), ItemID: l.ItemID, UnitID: l.UnitID, Qty: l.Qty.Decimal,
			Conversion: l.Conversion.Decimal, QtyBase: l.QtyBase.Decimal, Price: l.Price.Decimal, DiscountPct: l.DiscountPct.Decimal,
			DiscountAmount: l.DiscountAmount.Decimal, Tax: l.Tax.Decimal, Total: l.Total.Decimal, Cogs: lineCogs[i],
			CogsProvisional: lineProv[i], RefLineID: nullUUID(l.RefLineID),
		}); err != nil {
			return api.Sale{}, fmt.Errorf("simpan baris nota: %w", err)
		}
	}
	for _, p := range d.payments {
		id := uuid.Nil
		if p.ID != nil {
			id = *p.ID
		}
		if id == uuid.Nil {
			if id, err = uuid.NewV7(); err != nil {
				return api.Sale{}, fmt.Errorf("uuid: %w", err)
			}
		}
		if err := q.InsertSalePayment(ctx, store.InsertSalePaymentParams{
			ID: id, SaleID: saleID, Method: store.PaymentMethod(p.Method), Amount: p.Amount.Decimal, Reference: txtOf(p.Reference),
		}); err != nil {
			return api.Sale{}, fmt.Errorf("simpan pembayaran: %w", err)
		}
	}

	// ---- mutasi stok ----
	mv := movementWriter{q: q, sale: row, user: actor.UserID}
	for _, m := range moves {
		if err := mv.write(ctx, store.MovementTypeSale, m.item, m.batch, m.qty, m.cost, lineIDs[m.line]); err != nil {
			return api.Sale{}, err
		}
	}
	if err := applyReturns(ctx, q, mv, plans, lineIDs); err != nil {
		return api.Sale{}, err
	}
	return loadSale(ctx, q, row)
}

func paymentStatus(r api.SaleCreateRequest) store.PaymentStatus {
	switch {
	case r.Type == "return" || !r.CreditAmount.IsPositive():
		return store.PaymentStatusPaid
	case r.CreditAmount.GreaterThanOrEqual(r.Total.Decimal):
		return store.PaymentStatusUnpaid
	}
	return store.PaymentStatusPartial
}

// movementWriter menulis baris stock_movements untuk satu dokumen penjualan.
type movementWriter struct {
	q    *store.Queries
	sale store.Sale
	user uuid.UUID
}

func (w movementWriter) write(ctx context.Context, typ store.MovementType, item uuid.UUID, batch uuid.NullUUID, qty, cost decimal.Decimal, lineID uuid.UUID) error {
	id, err := uuid.NewV7()
	if err != nil {
		return fmt.Errorf("uuid: %w", err)
	}
	if err := w.q.InsertStockMovement(ctx, store.InsertStockMovementParams{
		ID: id, OutletID: w.sale.OutletID, ItemID: item, BatchID: batch, Type: typ, QtyBase: qty, UnitCost: cost,
		RefTable: pgtype.Text{String: "sales", Valid: true}, RefID: uuid.NullUUID{UUID: w.sale.ID, Valid: true},
		RefLineID: uuid.NullUUID{UUID: lineID, Valid: true}, OccurredAt: w.sale.OccurredAt, CreatedBy: uuid.NullUUID{UUID: w.user, Valid: true},
		DeviceID: w.sale.DeviceID,
	}); err != nil {
		return fmt.Errorf("simpan mutasi stok: %w", err)
	}
	return nil
}

// checkParties memeriksa pelanggan, dokter, dan shift.
func (s *Service) checkParties(ctx context.Context, q *store.Queries, req api.SaleCreateRequest, v *vd) error {
	partner := func(field string, id *uuid.UUID, want store.PartnerType) error {
		if id == nil {
			return nil
		}
		p, err := q.GetPartner(ctx, *id)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && p.Type != want) {
			v.add(field, "not_found", string(want))
			return nil
		}
		if err != nil {
			return fmt.Errorf("ambil partner: %w", err)
		}
		return nil
	}
	if err := partner("customer_id", req.CustomerID, store.PartnerTypeCustomer); err != nil {
		return err
	}
	if err := partner("doctor_id", req.DoctorID, store.PartnerTypeDoctor); err != nil {
		return err
	}
	if req.ShiftID != nil {
		sh, err := q.GetShift(ctx, *req.ShiftID)
		switch {
		case errors.Is(err, pgx.ErrNoRows) || (err == nil && sh.OutletID != req.OutletID):
			v.add("shift_id", "not_found", "")
		case err != nil:
			return fmt.Errorf("ambil shift: %w", err)
		case sh.ClosedAt != nil:
			v.add("shift_id", "closed", "shift harus masih terbuka")
		}
	}
	return nil
}

// loadItems memuat barang baris (dan bahan racikan) beserta satuan dan komposisinya.
func (s *Service) loadItems(ctx context.Context, q *store.Queries, d *doc, includeDeleted bool) (map[uuid.UUID]*itemInfo, error) {
	ids := make([]uuid.UUID, 0, len(d.lines))
	for _, l := range d.lines {
		ids = append(ids, l.ItemID)
	}
	ids = stock.SortedUnique(ids)
	list := q.ListItemsByIDs
	if includeDeleted {
		list = q.ListItemsByIDsAny
	}
	rows, err := list(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("ambil barang: %w", err)
	}
	items := map[uuid.UUID]*itemInfo{}
	var compounds []uuid.UUID
	for _, r := range rows {
		items[r.ID] = &itemInfo{item: r, units: map[uuid.UUID]store.ItemUnit{}}
		if r.Kind == store.ItemKindCompound {
			compounds = append(compounds, r.ID)
		}
	}
	units, err := q.ListItemUnitsForItems(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("ambil satuan barang: %w", err)
	}
	for _, u := range units {
		if it, ok := items[u.ItemID]; ok {
			it.units[u.UnitID] = u
		}
	}
	if len(compounds) > 0 {
		comps, err := q.ListComponentsForItems(ctx, compounds)
		if err != nil {
			return nil, fmt.Errorf("ambil komposisi: %w", err)
		}
		var extra []uuid.UUID
		for _, c := range comps {
			items[c.ItemID].comps = append(items[c.ItemID].comps, inventory.Component{ID: c.ComponentID, Qty: c.QtyBase})
			if _, ok := items[c.ComponentID]; !ok {
				extra = append(extra, c.ComponentID)
			}
		}
		if len(extra) > 0 { // bahan: hanya butuh last_cost
			more, err := q.ListItemsByIDsAny(ctx, stock.SortedUnique(extra))
			if err != nil {
				return nil, fmt.Errorf("ambil bahan racikan: %w", err)
			}
			for _, r := range more {
				items[r.ID] = &itemInfo{item: r, units: map[uuid.UUID]store.ItemUnit{}}
			}
		}
	}
	return items, nil
}

var controlled = map[store.DrugClass]bool{store.DrugClassPsikotropika: true, store.DrugClassNarkotika: true, store.DrugClassOot: true}

// checkLines memeriksa tiap baris terhadap data barang: ada, boleh dijual, satuan dan konversi sah, resep.
func checkLines(d *doc, items map[uuid.UUID]*itemInfo, isReturn bool, v *vd) {
	needRx := false
	for i, l := range d.lines {
		f := func(n string) string { return fmt.Sprintf("lines[%d].%s", i, n) }
		it, ok := items[l.ItemID]
		if !ok {
			v.add(f("item_id"), "not_found", "")
			continue
		}
		if !isReturn && (!it.item.IsActive || !it.item.IsSellable) {
			v.add(f("item_id"), "not_sellable", "barang aktif dan boleh dijual")
		}
		if u, ok := it.units[l.UnitID]; !ok {
			v.add(f("unit_id"), "not_item_unit", "salah satu satuan barang ini")
		} else if !u.Conversion.Equal(l.Conversion.Decimal) {
			v.addMismatch(f("conversion"), "conversion_mismatch", u.Conversion, l.Conversion.Decimal, 3)
		}
		if !isReturn && it.item.Kind == store.ItemKindCompound && len(it.comps) == 0 {
			v.add(f("item_id"), "compound_without_components", "racikan harus punya komposisi")
		}
		if !isReturn && it.item.DrugClass.Valid && controlled[it.item.DrugClass.DrugClass] && it.item.RequiresPrescription {
			needRx = true
		}
	}
	if needRx {
		if d.req.PrescriptionNo == nil {
			v.add("prescription_no", "required_for_controlled_drug", "psikotropika/narkotika/OOT wajib resep")
		}
		if d.req.PatientName == nil {
			v.add("patient_name", "required_for_controlled_drug", "psikotropika/narkotika/OOT wajib resep")
		}
	}
}

// allocateSale mengalokasikan stok tiap baris (FIFO, racikan diekspansi ke bahan) dan mengisi HPP baris.
func (s *Service) allocateSale(ctx context.Context, q *store.Queries, d *doc, items map[uuid.UUID]*itemInfo,
	lineCogs []decimal.Decimal, lineProv []bool) ([]stockMove, error) {
	demands := make([][]inventory.Demand, len(d.lines))
	var stockIDs []uuid.UUID
	for i, l := range d.lines {
		it := items[l.ItemID]
		switch it.item.Kind {
		case store.ItemKindStock:
			demands[i] = []inventory.Demand{{ItemID: it.item.ID, Qty: l.QtyBase.Decimal}}
		case store.ItemKindCompound:
			dm, err := inventory.ExpandCompound(l.QtyBase.Decimal, it.comps)
			if err != nil {
				return nil, fmt.Errorf("ekspansi racikan %s: %w", it.item.Code, err)
			}
			demands[i] = dm
		}
		for _, dm := range demands[i] {
			stockIDs = append(stockIDs, dm.ItemID)
		}
	}
	if len(stockIDs) == 0 {
		return nil, nil
	}
	outlet := d.req.OutletID
	if err := stock.LockItems(ctx, q, outlet, stockIDs); err != nil {
		return nil, err
	}
	book := stock.NewBook(q, outlet)
	if err := book.Load(ctx, stockIDs); err != nil {
		return nil, err
	}
	var moves []stockMove
	for i := range d.lines {
		for _, dm := range demands[i] {
			info, ok := items[dm.ItemID]
			if !ok {
				return nil, fmt.Errorf("bahan %s tidak dimuat", dm.ItemID)
			}
			allocs, deficit, err := book.Allocate(dm.ItemID, dm.Qty)
			if err != nil {
				return nil, err
			}
			c, prov := inventory.LineCOGS(allocs, deficit, info.item.LastCost) // defisit memakai last_cost, bukan 0
			lineCogs[i] = lineCogs[i].Add(c)
			lineProv[i] = lineProv[i] || prov
			for _, a := range allocs {
				moves = append(moves, stockMove{line: i, item: dm.ItemID, batch: uuid.NullUUID{UUID: a.BatchID, Valid: true}, qty: a.Qty.Neg(), cost: a.UnitCost})
			}
			if deficit.IsPositive() {
				moves = append(moves, stockMove{line: i, item: dm.ItemID, qty: deficit.Neg(), cost: info.item.LastCost})
			}
		}
	}
	if err := book.Flush(ctx); err != nil {
		return nil, err
	}
	return moves, nil
}
