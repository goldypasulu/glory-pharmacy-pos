package httpapi

import (
	"fmt"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"glorypos/shared/api"
	shmoney "glorypos/shared/money"
)

// ---- fixture ----

type pl struct {
	item, unit                    uuid.UUID
	qty, price, pct, conv, expiry string
}

// purchaseReq membangun faktur PBF yang sah: total baris = round2(qty x harga x (1 - diskon%)), tanpa pajak.
func (e *authEnv) purchaseReq(supplier uuid.UUID, lines ...pl) api.PurchaseCreateRequest {
	r := api.PurchaseCreateRequest{ID: uuid.Must(uuid.NewV7()), OutletID: e.outlet, SupplierID: supplier,
		OccurredAt: time.Now().UTC().Truncate(time.Microsecond)}
	sum := decimal.Zero
	for i, l := range lines {
		conv, pct, exp := dec("1"), dec("0"), "2030-12-31"
		if l.conv != "" {
			conv = dec(l.conv)
		}
		if l.pct != "" {
			pct = dec(l.pct)
		}
		if l.expiry != "" {
			exp = l.expiry
		}
		q, p := dec(l.qty), dec(l.price)
		total := shmoney.Money(q.Mul(p).Mul(dec("1").Sub(pct.Div(dec("100")))))
		batch := fmt.Sprintf("B%d", i+1)
		r.Lines = append(r.Lines, api.PurchaseLineInput{ItemID: l.item, UnitID: l.unit, Qty: api.Qty{Decimal: q},
			Conversion: api.Qty{Decimal: conv}, QtyBase: api.Qty{Decimal: q.Mul(conv)}, Price: api.Cost{Decimal: p},
			DiscountPct: api.Pct{Decimal: pct}, Total: api.Money{Decimal: total}, BatchNo: &batch, ExpiryDate: &exp})
		sum = sum.Add(total)
	}
	r.Subtotal, r.Total = api.Money{Decimal: sum}, api.Money{Decimal: sum}
	return r
}

func (e *authEnv) mkSupplier(tok, code string, termDays int32) uuid.UUID {
	e.t.Helper()
	return decode[api.Partner](e.t, e.expect("POST", "/partners", tok, api.PartnerCreateRequest{
		Code: code, Type: "supplier", Name: "PBF " + code, PaymentTermDays: &termDays}, 201)).ID
}

func (e *authEnv) postPurchase(tok string, r api.PurchaseCreateRequest) api.Purchase {
	e.t.Helper()
	return decode[api.Purchase](e.t, e.expect("POST", "/purchases", tok, r, 201))
}

func (e *authEnv) tryPostPurchase(tok string, body any) (int, error) {
	st, _, err := e.tryJSON("POST", "/purchases", tok, body)
	return st, err
}

func (e *authEnv) setExpiryRequired(v bool) {
	e.t.Helper()
	e.exec(`INSERT INTO settings (id, key, value) VALUES ($1, 'require_expiry_on_purchase', $2::jsonb)`, uuid.Must(uuid.NewV7()), fmt.Sprint(v))
}

func (e *authEnv) saleCogs(id uuid.UUID) (cogsTotal, lineCogs string, provisional bool) {
	e.t.Helper()
	e.scalar(&cogsTotal, `SELECT cogs_total::text FROM sales WHERE id = $1`, id)
	e.scalar(&lineCogs, `SELECT string_agg(cogs::text, ',' ORDER BY line_no) FROM sale_lines WHERE sale_id = $1`, id)
	e.scalar(&provisional, `SELECT bool_or(cogs_provisional) FROM sale_lines WHERE sale_id = $1`, id)
	return
}

// checkNoStrandedDeficit: tidak boleh ada barang dengan defisit sekaligus batch yang masih berisi
// (pembelian harus sudah melunasi defisitnya).
func (e *authEnv) checkNoStrandedDeficit() {
	e.t.Helper()
	if n := e.count(`SELECT count(*) FROM (
	      SELECT outlet_id, item_id FROM stock_movements WHERE batch_id IS NULL AND qty_base < 0 AND deleted_at IS NULL GROUP BY 1, 2) d
	    JOIN stock_batches b ON b.outlet_id = d.outlet_id AND b.item_id = d.item_id AND b.qty_remaining > 0 AND b.deleted_at IS NULL`); n != 0 {
		e.t.Errorf("%d barang punya defisit padahal ada batch yang masih berisi", n)
	}
}

// ---- posting dan HPP ----

func TestPurchasePost(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	tok := e.token("pharmacist")
	pbf := e.mkSupplier(tok, "PBF1", 30)
	pcs, box := e.mkUnit(tok, "PCS"), e.mkUnit(tok, "BOX")
	a := e.stockItem(tok, "A", pcs, "1")
	e.putUnits(tok, a, api.ItemUnitInput{UnitID: pcs, Conversion: qty("1"), IsBase: true}, api.ItemUnitInput{UnitID: box, Conversion: qty("10")})

	// 3 BOX isi 10 @ 50.000 diskon 5%: total 142.500; HPP = 50.000 x 0,95 / 10 = 4.750,0000 per satuan dasar.
	req := e.purchaseReq(pbf, pl{item: a, unit: box, qty: "3", price: "50000", pct: "5", conv: "10"})
	inv := "FKT-001"
	req.SupplierInvoiceNo = &inv
	p := e.postPurchase(tok, req)
	yymm := today("Asia/Jakarta").Format("0601")
	if p.Number != "UTM-BL-"+yymm+"-00001" || p.Type != "purchase" || p.Status != "posted" || p.PaymentStatus != "unpaid" ||
		p.Total.StringFixed(2) != "142500.00" || p.Lines[0].QtyBase.StringFixed(3) != "30.000" || p.Lines[0].BatchID == nil ||
		p.SupplierID == nil || *p.SupplierID != pbf || p.CreatedBy == nil || *p.CreatedBy != e.ids["pharmacist"] {
		t.Fatalf("faktur: %+v", p)
	}
	wantDue := today("Asia/Jakarta").AddDate(0, 0, 30).Format("2006-01-02") // jatuh tempo dari termin pemasok
	if p.DueDate == nil || *p.DueDate != wantDue {
		t.Fatalf("jatuh tempo = %v, harap %s", p.DueDate, wantDue)
	}
	var cost, in, rem, src, exp, lastCost, batchNo string
	e.scalar(&cost, `SELECT unit_cost::text FROM stock_batches WHERE id = $1`, *p.Lines[0].BatchID)
	e.scalar(&in, `SELECT qty_in::text FROM stock_batches WHERE id = $1`, *p.Lines[0].BatchID)
	e.scalar(&rem, `SELECT qty_remaining::text FROM stock_batches WHERE id = $1`, *p.Lines[0].BatchID)
	e.scalar(&src, `SELECT source::text FROM stock_batches WHERE id = $1 AND purchase_line_id = $2`, *p.Lines[0].BatchID, p.Lines[0].ID)
	e.scalar(&exp, `SELECT expiry_date::text FROM stock_batches WHERE id = $1`, *p.Lines[0].BatchID)
	e.scalar(&batchNo, `SELECT batch_no FROM stock_batches WHERE id = $1`, *p.Lines[0].BatchID)
	e.scalar(&lastCost, `SELECT last_cost::text FROM items WHERE id = $1`, a)
	if cost != "4750.0000" || in != "30.000" || rem != "30.000" || src != "purchase" || exp != "2030-12-31" || batchNo != "B1" || lastCost != "4750.0000" {
		t.Fatalf("batch: cost %s in %s rem %s src %s exp %s no %s last_cost %s", cost, in, rem, src, exp, batchNo, lastCost)
	}
	var mv int
	e.scalar(&mv, `SELECT count(*) FROM stock_movements WHERE type = 'purchase' AND batch_id = $1 AND qty_base = 30 AND unit_cost = 4750
	               AND ref_table = 'purchases' AND ref_id = $2 AND ref_line_id = $3 AND created_by = $4`, *p.Lines[0].BatchID, p.ID, p.Lines[0].ID, e.ids["pharmacist"])
	if mv != 1 {
		t.Fatalf("mutasi purchase = %d", mv)
	}
	e.checkInvariants()

	// last_cost mengikuti pembelian terbaru; pembelian bertanggal lebih lama tidak menimpanya.
	e.postPurchase(tok, e.purchaseReq(pbf, pl{item: a, unit: pcs, qty: "20", price: "5000"}))
	e.scalar(&lastCost, `SELECT last_cost::text FROM items WHERE id = $1`, a)
	if lastCost != "5000.0000" {
		t.Fatalf("last_cost = %s", lastCost)
	}
	old := e.purchaseReq(pbf, pl{item: a, unit: pcs, qty: "5", price: "4000"})
	old.OccurredAt = time.Now().Add(-240 * time.Hour).UTC().Truncate(time.Microsecond)
	e.postPurchase(tok, old)
	e.scalar(&lastCost, `SELECT last_cost::text FROM items WHERE id = $1`, a)
	if lastCost != "5000.0000" {
		t.Fatalf("pembelian lama menimpa last_cost: %s", lastCost)
	}

	// status pembayaran dari paid_amount
	for _, c := range []struct{ paid, want string }{{"0", "unpaid"}, {"1000", "partial"}, {"10000", "paid"}} {
		r := e.purchaseReq(pbf, pl{item: a, unit: pcs, qty: "2", price: "5000"}) // total 10.000
		r.PaidAmount = money2(c.paid)
		if got := e.postPurchase(tok, r); got.PaymentStatus != c.want || got.PaidAmount.StringFixed(2) != money2(c.paid).StringFixed(2) {
			t.Fatalf("paid %s: status %s, harap %s", c.paid, got.PaymentStatus, c.want)
		}
	}
	// diskon, pajak, dan biaya tingkat nota masuk ke total (tidak ke HPP batch)
	r := e.purchaseReq(pbf, pl{item: a, unit: pcs, qty: "2", price: "5000"})
	r.Discount, r.Tax, r.OtherCost = money2("500"), money2("1000"), money2("200")
	r.Total = money2("10700")
	got := e.postPurchase(tok, r)
	var c2 string
	e.scalar(&c2, `SELECT unit_cost::text FROM stock_batches WHERE id = $1`, *got.Lines[0].BatchID)
	if got.Total.StringFixed(2) != "10700.00" || c2 != "5000.0000" {
		t.Fatalf("header: total %s cost %s", got.Total, c2)
	}
	e.checkInvariants()
}

func TestPurchaseValidation(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	tok := e.token("pharmacist")
	pbf := e.mkSupplier(tok, "PBF1", 0)
	cust := decode[api.Partner](t, e.expect("POST", "/partners", tok, api.PartnerCreateRequest{Code: "C1", Type: "customer", Name: "Bu Rina"}, 201)).ID
	pcs, box := e.mkUnit(tok, "PCS"), e.mkUnit(tok, "BOX")
	a := e.stockItem(tok, "A", pcs, "1")
	e.putUnits(tok, a, api.ItemUnitInput{UnitID: pcs, Conversion: qty("1"), IsBase: true}, api.ItemUnitInput{UnitID: box, Conversion: qty("10")})
	jasa := e.mkItem(tok, "JASA", "Jasa", pcs, func(r *api.ItemCreateRequest) { r.Kind = sp("service") }).ID
	racik := e.mkItem(tok, "RCK", "Racik", pcs, func(r *api.ItemCreateRequest) { r.Kind = sp("compound") }).ID
	off := e.mkItem(tok, "OFF", "Nonaktif", pcs, nil)
	f := false
	e.expect("PATCH", "/items/"+off.ID.String(), tok, api.ItemPatchRequest{UpdatedAt: &off.UpdatedAt, IsActive: &f}, 200)
	cb2 := uuid.Must(uuid.NewV7())
	e.exec(`INSERT INTO outlets (id, code, name) VALUES ($1, 'CB2', 'Cabang 2')`, cb2)

	good := func() api.PurchaseCreateRequest {
		return e.purchaseReq(pbf, pl{item: a, unit: pcs, qty: "2", price: "5000"})
	}
	type tc struct {
		name         string
		mod          func(*api.PurchaseCreateRequest)
		field, issue string
	}
	cases := []tc{
		{"subtotal salah", func(r *api.PurchaseCreateRequest) { r.Subtotal = money2("1") }, "subtotal", "sum_mismatch"},
		{"total salah", func(r *api.PurchaseCreateRequest) { r.Total = money2("1") }, "total", "sum_mismatch"},
		{"total baris salah", func(r *api.PurchaseCreateRequest) { r.Lines[0].Total = money2("1") }, "lines[0].total", "total_mismatch"},
		{"qty_base salah", func(r *api.PurchaseCreateRequest) { r.Lines[0].QtyBase = qty("5") }, "lines[0].qty_base", "qty_base_mismatch"},
		{"konversi tidak sama", func(r *api.PurchaseCreateRequest) {
			r.Lines[0].UnitID = box
			r.Lines[0].Conversion = qty("5")
			r.Lines[0].QtyBase = qty("10")
		}, "lines[0].conversion", "conversion_mismatch"},
		{"satuan bukan milik barang", func(r *api.PurchaseCreateRequest) { r.Lines[0].UnitID = uuid.New() }, "lines[0].unit_id", "not_item_unit"},
		{"qty nol", func(r *api.PurchaseCreateRequest) { r.Lines[0].Qty = qty("0"); r.Lines[0].QtyBase = qty("0") }, "lines[0].qty", "not_positive"},
		{"barang tidak ada", func(r *api.PurchaseCreateRequest) { r.Lines[0].ItemID = uuid.New() }, "lines[0].item_id", "not_found"},
		{"barang jasa", func(r *api.PurchaseCreateRequest) { r.Lines[0].ItemID = jasa }, "lines[0].item_id", "not_purchasable"},
		{"barang racikan", func(r *api.PurchaseCreateRequest) { r.Lines[0].ItemID = racik }, "lines[0].item_id", "not_purchasable"},
		{"barang nonaktif", func(r *api.PurchaseCreateRequest) { r.Lines[0].ItemID = off.ID }, "lines[0].item_id", "not_active"},
		{"tanpa baris", func(r *api.PurchaseCreateRequest) { r.Lines = nil }, "lines", "required"},
		{"ED kosong saat wajib", func(r *api.PurchaseCreateRequest) { r.Lines[0].ExpiryDate = nil }, "lines[0].expiry_date", "required"},
		{"ED format salah", func(r *api.PurchaseCreateRequest) { x := "31/12/2030"; r.Lines[0].ExpiryDate = &x }, "lines[0].expiry_date", "invalid_value"},
		{"ED sebelum tanggal faktur", func(r *api.PurchaseCreateRequest) { x := "2020-01-01"; r.Lines[0].ExpiryDate = &x }, "lines[0].expiry_date", "before_purchase_date"},
		{"pemasok kosong", func(r *api.PurchaseCreateRequest) { r.SupplierID = uuid.Nil }, "supplier_id", "required"},
		{"pemasok bukan supplier", func(r *api.PurchaseCreateRequest) { r.SupplierID = cust }, "supplier_id", "not_found"},
		{"dibayar melebihi total", func(r *api.PurchaseCreateRequest) { r.PaidAmount = money2("99999") }, "paid_amount", "exceeds_total"},
		{"jatuh tempo salah format", func(r *api.PurchaseCreateRequest) { x := "besok"; r.DueDate = &x }, "due_date", "invalid_value"},
		{"waktu di masa depan", func(r *api.PurchaseCreateRequest) { r.OccurredAt = time.Now().Add(72 * time.Hour) }, "occurred_at", "too_far_future"},
		{"id kosong", func(r *api.PurchaseCreateRequest) { r.ID = uuid.Nil }, "id", "required"},
		{"diskon persen di luar rentang", func(r *api.PurchaseCreateRequest) { r.Lines[0].DiscountPct = api.Pct{Decimal: dec("101")} }, "lines[0].discount_pct", "out_of_range"},
	}
	for _, c := range cases {
		r := good()
		c.mod(&r)
		ae := e.expectError("POST", "/purchases", tok, r, 400, api.CodeValidationFailed)
		found := false
		for _, d := range ae.Details {
			found = found || (d.Field == c.field && d.Issue == c.issue)
		}
		if !found {
			t.Errorf("%s: harap detail {%s %s}, dapat %+v", c.name, c.field, c.issue, ae.Details)
		}
	}
	if n := e.count(`SELECT count(*) FROM purchases`) + e.count(`SELECT count(*) FROM stock_batches`); n != 0 {
		t.Fatalf("validasi gagal tidak boleh menyimpan apa pun: %d baris", n)
	}

	// setting require_expiry_on_purchase = false: ED boleh kosong; = true: wajib (juga bila setting belum ada)
	e.setExpiryRequired(false)
	r := good()
	r.Lines[0].ExpiryDate = nil
	if p := e.postPurchase(tok, r); p.Lines[0].ExpiryDate != nil {
		t.Fatalf("ED seharusnya kosong: %+v", p.Lines[0])
	}
	e.exec(`UPDATE settings SET value = 'true'::jsonb WHERE key = 'require_expiry_on_purchase'`)
	r = good()
	r.Lines[0].ExpiryDate = nil
	e.expectError("POST", "/purchases", tok, r, 400, api.CodeValidationFailed)
	// override per outlet menang atas nilai global
	e.exec(`INSERT INTO settings (id, outlet_id, key, value) VALUES ($1, $2, 'require_expiry_on_purchase', 'false'::jsonb)`, uuid.Must(uuid.NewV7()), e.outlet)
	r = good()
	r.Lines[0].ExpiryDate = nil
	e.postPurchase(tok, r)

	// nomor faktur PBF yang sama dari pemasok yang sama ditolak (mencegah stok dobel); pemasok lain boleh
	inv := "FKT-9"
	r1 := good()
	r1.SupplierInvoiceNo = &inv
	first := e.postPurchase(tok, r1)
	r2 := good()
	r2.SupplierInvoiceNo = &inv
	ae := e.expectError("POST", "/purchases", tok, r2, 409, api.CodeConflict)
	if ae.Details[0].Field != "supplier_invoice_no" {
		t.Fatalf("detail: %+v", ae.Details)
	}
	other := e.mkSupplier(tok, "PBF2", 0)
	r3 := e.purchaseReq(other, pl{item: a, unit: pcs, qty: "2", price: "5000"})
	r3.SupplierInvoiceNo = &inv
	e.postPurchase(tok, r3)
	// setelah di-void, nomor itu boleh dimasukkan lagi
	e.expect("POST", "/purchases/"+first.ID.String()+"/void", e.token("admin"), api.PurchaseVoidRequest{Reason: "salah input"}, 200)
	r4 := good()
	r4.SupplierInvoiceNo = &inv
	e.postPurchase(tok, r4)

	// outlet harus milik pemanggil; angka JSON ditolak
	foreign := good()
	foreign.OutletID = cb2
	e.expectError("POST", "/purchases", tok, foreign, 403, api.CodeOutletForbidden)
	e.expectError("POST", "/purchases", tok, map[string]any{"id": uuid.NewString(), "total": 1000}, 400, api.CodeValidationFailed)
	e.checkInvariants()
}

func TestPurchaseIdempotency(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	tok := e.token("pharmacist")
	pbf := e.mkSupplier(tok, "PBF1", 0)
	pcs := e.mkUnit(tok, "PCS")
	a := e.stockItem(tok, "A", pcs, "1")

	req := e.purchaseReq(pbf, pl{item: a, unit: pcs, qty: "5", price: "1000"})
	first := e.postPurchase(tok, req)
	for i := 0; i < 3; i++ {
		again := decode[api.Purchase](t, e.expect("POST", "/purchases", tok, req, 200))
		if again.ID != first.ID || again.Number != first.Number {
			t.Fatalf("ulang #%d: %+v", i, again)
		}
	}
	if n := e.count(`SELECT count(*) FROM stock_batches WHERE item_id = $1`, a); n != 1 {
		t.Fatalf("batch = %d, harap 1 (stok masuk sekali)", n)
	}
	var rem string
	e.scalar(&rem, `SELECT sum(qty_remaining)::text FROM stock_batches WHERE item_id = $1`, a)
	if rem != "5.000" {
		t.Fatalf("stok = %s", rem)
	}
	next := e.postPurchase(tok, e.purchaseReq(pbf, pl{item: a, unit: pcs, qty: "1", price: "1000"}))
	if !strings.HasSuffix(next.Number, "-00002") {
		t.Fatalf("nomor berikutnya = %q", next.Number)
	}
	other := e.purchaseReq(pbf, pl{item: a, unit: pcs, qty: "5", price: "1100"})
	other.ID = req.ID
	ae := e.expectError("POST", "/purchases", tok, other, 409, api.CodeConflict)
	if ae.Details[0].Field != "id" {
		t.Fatalf("detail: %+v", ae.Details)
	}

	req2 := e.purchaseReq(pbf, pl{item: a, unit: pcs, qty: "2", price: "1000"})
	var wg sync.WaitGroup
	statuses := make([]int, 6)
	for i := range statuses {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, err := e.tryPostPurchase(tok, req2)
			if err != nil {
				t.Errorf("post: %v", err)
			}
			statuses[i] = st
		}()
	}
	wg.Wait()
	created := 0
	for _, st := range statuses {
		switch st {
		case 201:
			created++
		case 200:
		default:
			t.Errorf("status %d", st)
		}
	}
	if created != 1 || e.count(`SELECT count(*) FROM purchases WHERE id = $1`, req2.ID) != 1 {
		t.Fatalf("dibuat %d kali: %v", created, statuses)
	}
	e.scalar(&rem, `SELECT sum(qty_remaining)::text FROM stock_batches WHERE item_id = $1`, a)
	if rem != "8.000" { // 5 + 1 + 2
		t.Fatalf("stok = %s, harap 8.000", rem)
	}
	e.checkInvariants()
}

// ---- pelunasan defisit ----

// Dua nota yang menjual saat stok habis (defisit pada last_cost) berubah HPP-nya ke biaya batch pembelian.
func TestPurchaseSettlesDeficits(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	tok, admin := e.token("pharmacist"), e.token("admin")
	k1 := e.mkDevice("K1")
	pbf := e.mkSupplier(tok, "PBF1", 0)
	pcs := e.mkUnit(tok, "PCS")
	x := e.stockItem(tok, "X", pcs, "60") // biaya sementara 60

	s1r := e.saleReq(&k1, ln(x, pcs, "3", "100"))
	s1r.OccurredAt = time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Microsecond)
	s1 := e.postSale(admin, s1r)
	s2r := e.saleReq(&k1, ln(x, pcs, "4", "100"))
	s2r.OccurredAt = time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	s2 := e.postSale(admin, s2r)
	if s1.CogsTotal.StringFixed(2) != "180.00" || !s1.Lines[0].CogsProvisional || s2.CogsTotal.StringFixed(2) != "240.00" {
		t.Fatalf("setup defisit: %s / %s", s1.CogsTotal, s2.CogsTotal)
	}
	if n := e.count(`SELECT count(*) FROM v_stock_deficits`); n != 2 {
		t.Fatalf("defisit = %d", n)
	}

	// Pembelian 10 @ 50: melunasi kedua defisit (tertua dulu); sisa batch 3.
	p := e.postPurchase(tok, e.purchaseReq(pbf, pl{item: x, unit: pcs, qty: "10", price: "50"}))
	batch := *p.Lines[0].BatchID
	for i, c := range []struct {
		id        uuid.UUID
		line, tot string
	}{{s1.ID, "150.00", "150.00"}, {s2.ID, "200.00", "200.00"}} {
		total, lines, prov := e.saleCogs(c.id)
		if total != c.tot || lines != c.line || prov {
			t.Fatalf("nota %d: cogs_total %s baris %s sementara %v, harap %s/%s/false", i+1, total, lines, prov, c.tot, c.line)
		}
	}
	if n := e.count(`SELECT count(*) FROM stock_movements WHERE ref_id IN ($1, $2) AND type = 'sale' AND batch_id = $3 AND unit_cost = 50`, s1.ID, s2.ID, batch); n != 2 {
		t.Fatalf("mutasi jual yang menunjuk batch baru = %d, harap 2", n)
	}
	if n := e.count(`SELECT count(*) FROM v_stock_deficits`); n != 0 {
		t.Fatalf("defisit tersisa = %d", n)
	}
	if got := e.remaining(batch); got != "3.000" {
		t.Fatalf("sisa batch = %s, harap 3.000", got)
	}
	// nota lama kini tampil dengan HPP final lewat API
	got := decode[api.Sale](t, e.expect("GET", "/sales/"+s1.ID.String(), admin, nil, 200))
	if got.CogsTotal.StringFixed(2) != "150.00" || got.Lines[0].CogsProvisional {
		t.Fatalf("GET nota: %+v", got.Lines[0])
	}
	e.checkInvariants()
	e.checkNoStrandedDeficit()
}

// Pembelian yang hanya melunasi sebagian: sisa defisit tetap dan flag tetap menyala pada baris yang belum lunas.
func TestPurchasePartialSettlement(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	tok, admin := e.token("pharmacist"), e.token("admin")
	k1 := e.mkDevice("K1")
	pbf := e.mkSupplier(tok, "PBF1", 0)
	pcs := e.mkUnit(tok, "PCS")
	x := e.stockItem(tok, "X", pcs, "60")

	s1r := e.saleReq(&k1, ln(x, pcs, "3", "100"))
	s1r.OccurredAt = time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Microsecond)
	s1 := e.postSale(admin, s1r)
	s2r := e.saleReq(&k1, ln(x, pcs, "4", "100"))
	s2r.OccurredAt = time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	s2 := e.postSale(admin, s2r)

	// 5 @ 50: nota 1 lunas penuh (3), nota 2 hanya 2 dari 4.
	p1 := e.postPurchase(tok, e.purchaseReq(pbf, pl{item: x, unit: pcs, qty: "5", price: "50"}))
	b1 := *p1.Lines[0].BatchID
	t1, l1, prov1 := e.saleCogs(s1.ID)
	t2, l2, prov2 := e.saleCogs(s2.ID)
	if t1 != "150.00" || l1 != "150.00" || prov1 {
		t.Fatalf("nota 1: %s %s %v", t1, l1, prov1)
	}
	if t2 != "220.00" || l2 != "220.00" || !prov2 { // 2x50 + 2x60
		t.Fatalf("nota 2: %s %s %v, harap 220.00 dan masih sementara", t2, l2, prov2)
	}
	var def string
	e.scalar(&def, `SELECT sum(-qty_base)::text FROM stock_movements WHERE ref_id = $1 AND batch_id IS NULL AND deleted_at IS NULL`, s2.ID)
	if def != "2.000" || e.remaining(b1) != "0.000" {
		t.Fatalf("sisa defisit %s, sisa batch %s", def, e.remaining(b1))
	}
	if n := e.count(`SELECT count(*) FROM stock_movements WHERE ref_id = $1 AND type = 'sale' AND deleted_at IS NULL`, s2.ID); n != 2 {
		t.Fatalf("mutasi nota 2 = %d, harap 2 (dipecah: 2 di batch, 2 defisit)", n)
	}
	e.checkInvariants()

	// Pembelian kedua 5 @ 55 melunasi sisa 2 dan menyisakan 3.
	p2 := e.postPurchase(tok, e.purchaseReq(pbf, pl{item: x, unit: pcs, qty: "5", price: "55"}))
	b2 := *p2.Lines[0].BatchID
	t2, l2, prov2 = e.saleCogs(s2.ID)
	if t2 != "210.00" || l2 != "210.00" || prov2 { // 2x50 + 2x55
		t.Fatalf("nota 2 akhir: %s %s %v", t2, l2, prov2)
	}
	if e.remaining(b2) != "3.000" || e.count(`SELECT count(*) FROM v_stock_deficits`) != 0 {
		t.Fatalf("sisa batch 2 = %s", e.remaining(b2))
	}
	e.checkInvariants()
	e.checkNoStrandedDeficit()

	// Void nota yang dilunasi dua batch mengembalikan qty ke batch masing-masing.
	e.expect("POST", "/sales/"+s2.ID.String()+"/void", admin, api.SaleVoidRequest{Reason: "uji"}, 200)
	if e.remaining(b1) != "2.000" || e.remaining(b2) != "5.000" {
		t.Fatalf("setelah void: b1 %s b2 %s, harap 2.000 / 5.000", e.remaining(b1), e.remaining(b2))
	}
	e.checkInvariants()
}

// Defisit bahan racikan: HPP baris racikan berubah saat bahannya dibeli; flag mati setelah semua bahan lunas.
func TestPurchaseSettlesCompoundDeficit(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	tok, admin := e.token("pharmacist"), e.token("admin")
	k1 := e.mkDevice("K1")
	pbf := e.mkSupplier(tok, "PBF1", 0)
	pcs := e.mkUnit(tok, "PCS")
	x := e.stockItem(tok, "X", pcs, "90")
	y := e.stockItem(tok, "Y", pcs, "12")
	racik := e.mkItem(tok, "RCK", "Puyer", pcs, func(r *api.ItemCreateRequest) { r.Kind = sp("compound") })
	e.expect("PUT", "/items/"+racik.ID.String()+"/components", admin, api.ItemComponentsPutRequest{Components: []api.ItemComponentInput{
		{ComponentID: x, QtyBase: qty("0.5")}, {ComponentID: y, QtyBase: qty("2")}}}, 200)

	s := e.postSale(admin, e.saleReq(&k1, ln(racik.ID, pcs, "4", "300"))) // X 2 x 90 + Y 8 x 12 = 276
	if s.CogsTotal.StringFixed(2) != "276.00" || !s.Lines[0].CogsProvisional {
		t.Fatalf("setup: %+v", s.Lines[0])
	}
	e.postPurchase(tok, e.purchaseReq(pbf, pl{item: x, unit: pcs, qty: "10", price: "100"}))
	total, lines, prov := e.saleCogs(s.ID)
	if total != "296.00" || lines != "296.00" || !prov { // X lunas: 2 x 100; Y masih sementara
		t.Fatalf("setelah X: %s %s %v", total, lines, prov)
	}
	e.postPurchase(tok, e.purchaseReq(pbf, pl{item: y, unit: pcs, qty: "20", price: "10"}))
	total, lines, prov = e.saleCogs(s.ID)
	if total != "280.00" || lines != "280.00" || prov { // 2 x 100 + 8 x 10
		t.Fatalf("setelah Y: %s %s %v", total, lines, prov)
	}
	e.checkInvariants()
	e.checkNoStrandedDeficit()
}

// Retur atas baris yang defisitnya kemudian dilunasi pembelian: retur kembali ke batch baru dengan biaya barunya.
func TestPurchaseThenReturnOfSettledLine(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	tok, admin := e.token("pharmacist"), e.token("admin")
	k1 := e.mkDevice("K1")
	pbf := e.mkSupplier(tok, "PBF1", 0)
	pcs := e.mkUnit(tok, "PCS")
	x := e.stockItem(tok, "X", pcs, "60")
	s := e.postSale(admin, e.saleReq(&k1, ln(x, pcs, "4", "100")))
	p := e.postPurchase(tok, e.purchaseReq(pbf, pl{item: x, unit: pcs, qty: "10", price: "50"}))
	b := *p.Lines[0].BatchID
	ret := e.postReturn(admin, e.returnReq(&k1, s, 0, "3", "100"))
	if ret.CogsTotal.StringFixed(2) != "150.00" || ret.Lines[0].CogsProvisional { // 3 x 50 dari batch baru
		t.Fatalf("retur: %+v", ret.Lines[0])
	}
	if e.remaining(b) != "9.000" { // 10 - 4 + 3
		t.Fatalf("sisa batch = %s", e.remaining(b))
	}
	e.checkInvariants()
}

// ---- void ----

func TestPurchaseVoid(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	tok, admin := e.token("pharmacist"), e.token("admin")
	k1 := e.mkDevice("K1")
	pbf := e.mkSupplier(tok, "PBF1", 0)
	pcs := e.mkUnit(tok, "PCS")
	a := e.stockItem(tok, "A", pcs, "77")
	e.addBatch(a, "5", "40", time.Now().Add(-72*time.Hour)) // batch lama berbiaya 40

	// belum terpakai: void berhasil, stok dan last_cost kembali
	p := e.postPurchase(tok, e.purchaseReq(pbf, pl{item: a, unit: pcs, qty: "10", price: "50"}))
	b := *p.Lines[0].BatchID
	path := "/purchases/" + p.ID.String() + "/void"
	for _, role := range []string{"pharmacist", "supervisor", "cashier"} { // hanya O dan A
		e.expectError("POST", path, e.token(role), api.PurchaseVoidRequest{Reason: "x"}, 403, api.CodeForbidden)
	}
	e.expectError("POST", path, admin, api.PurchaseVoidRequest{Reason: " "}, 400, api.CodeValidationFailed)
	e.expectError("POST", "/purchases/"+uuid.NewString()+"/void", admin, api.PurchaseVoidRequest{Reason: "x"}, 404, api.CodeNotFound)
	v := decode[api.Purchase](t, e.expect("POST", path, admin, api.PurchaseVoidRequest{Reason: "salah faktur"}, 200))
	if v.Status != "void" || v.ID != p.ID {
		t.Fatalf("hasil void: %+v", v)
	}
	var del, lastCost string
	e.scalar(&del, `SELECT (deleted_at IS NOT NULL)::text || '/' || qty_remaining::text FROM stock_batches WHERE id = $1`, b)
	e.scalar(&lastCost, `SELECT last_cost::text FROM items WHERE id = $1`, a)
	if del != "true/0.000" || lastCost != "40.0000" {
		t.Fatalf("batch %s, last_cost %s (harap kembali ke 40.0000)", del, lastCost)
	}
	if n := e.count(`SELECT count(*) FROM stock_movements WHERE batch_id = $1 AND deleted_at IS NULL`, b); n != 0 {
		t.Fatalf("mutasi batch void masih aktif: %d", n)
	}
	var reason string
	var actor uuid.UUID
	e.scalar(&reason, `SELECT after->>'reason' FROM audit_logs WHERE action = 'void_purchase' AND entity_id = $1`, p.ID)
	e.scalar(&actor, `SELECT user_id FROM audit_logs WHERE action = 'void_purchase' AND entity_id = $1`, p.ID)
	if reason != "salah faktur" || actor != e.ids["admin"] {
		t.Fatalf("audit: %q oleh %s", reason, actor)
	}
	if bal := decode[api.List[api.StockBalance]](t, e.expect("GET", "/stock/balances?outlet_id="+e.outlet.String()+"&q=A", tok, nil, 200)); bal.Data[0].Qty.StringFixed(3) != "5.000" {
		t.Fatalf("saldo setelah void = %s", bal.Data[0].Qty)
	}
	e.businessIssue("POST", path, admin, api.PurchaseVoidRequest{Reason: "lagi"}, "purchase_already_void")
	e.checkInvariants()

	// sudah terpakai (sebagian terjual): ditolak
	p2 := e.postPurchase(tok, e.purchaseReq(pbf, pl{item: a, unit: pcs, qty: "10", price: "50"}))
	e.postSale(admin, e.saleReq(&k1, ln(a, pcs, "7", "100"))) // 5 dari batch lama (40), 2 dari batch p2
	e.businessIssue("POST", "/purchases/"+p2.ID.String()+"/void", admin, api.PurchaseVoidRequest{Reason: "x"}, "batch_in_use")

	// batch yang melunasi defisit juga dianggap terpakai
	y := e.stockItem(tok, "Y", pcs, "60")
	e.postSale(admin, e.saleReq(&k1, ln(y, pcs, "2", "100")))
	p3 := e.postPurchase(tok, e.purchaseReq(pbf, pl{item: y, unit: pcs, qty: "5", price: "50"}))
	e.businessIssue("POST", "/purchases/"+p3.ID.String()+"/void", admin, api.PurchaseVoidRequest{Reason: "x"}, "batch_in_use")

	// terjual lalu di-void: batch kembali utuh, jadi faktur bisa di-void
	z := e.stockItem(tok, "Z", pcs, "10")
	p4 := e.postPurchase(tok, e.purchaseReq(pbf, pl{item: z, unit: pcs, qty: "5", price: "20"}))
	s := e.postSale(admin, e.saleReq(&k1, ln(z, pcs, "2", "100")))
	e.businessIssue("POST", "/purchases/"+p4.ID.String()+"/void", admin, api.PurchaseVoidRequest{Reason: "x"}, "batch_in_use")
	e.expect("POST", "/sales/"+s.ID.String()+"/void", admin, api.SaleVoidRequest{Reason: "batal"}, 200)
	e.expect("POST", "/purchases/"+p4.ID.String()+"/void", admin, api.PurchaseVoidRequest{Reason: "x"}, 200)

	// faktur yang sudah dibayar tidak bisa di-void
	pr := e.purchaseReq(pbf, pl{item: z, unit: pcs, qty: "1", price: "20"})
	pr.PaidAmount = money2("10")
	p5 := e.postPurchase(tok, pr)
	e.businessIssue("POST", "/purchases/"+p5.ID.String()+"/void", admin, api.PurchaseVoidRequest{Reason: "x"}, "purchase_has_payments")
	e.checkInvariants()
}

// ---- konkurensi ----

// Penjualan dan pembelian barang yang sama (stok kosong) berjalan serentak: apa pun urutannya,
// tidak boleh tersisa defisit padahal ada batch yang berisi.
func TestPurchaseRacingSaleLeavesNoStrandedDeficit(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	admin := e.token("admin")
	k1 := e.mkDevice("K1")
	pbf := e.mkSupplier(admin, "PBF1", 0)
	pcs := e.mkUnit(admin, "PCS")

	for round := 0; round < 60; round++ {
		x := e.stockItem(admin, fmt.Sprintf("RACE%02d", round), pcs, "10")
		sale := e.saleReq(&k1, ln(x, pcs, "1", "100"))
		purchase := e.purchaseReq(pbf, pl{item: x, unit: pcs, qty: "1", price: "5"})
		gate := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-gate
			if st, _, err := e.tryPost(admin, sale); err != nil || st != 201 {
				t.Errorf("putaran %d jual: %d %v", round, st, err)
			}
		}()
		go func() {
			defer wg.Done()
			<-gate
			if st, err := e.tryPostPurchase(admin, purchase); err != nil || st != 201 {
				t.Errorf("putaran %d beli: %d %v", round, st, err)
			}
		}()
		close(gate)
		wg.Wait()
		if t.Failed() {
			return
		}
		var bal string
		e.scalar(&bal, `SELECT coalesce(sum(qty), 0)::text FROM v_stock_balance WHERE item_id = $1`, x)
		if bal != "0.000" {
			t.Fatalf("putaran %d: saldo %s, harap 0.000", round, bal)
		}
		if n := e.count(`SELECT count(*) FROM stock_movements WHERE item_id = $1 AND batch_id IS NULL AND qty_base < 0 AND deleted_at IS NULL`, x); n != 0 {
			var rem string
			e.scalar(&rem, `SELECT coalesce(sum(qty_remaining), 0)::text FROM stock_batches WHERE item_id = $1`, x)
			t.Fatalf("putaran %d: defisit %d tersisa, batch berisi %s", round, n, rem)
		}
	}
	e.checkInvariants()
	e.checkNoStrandedDeficit()
}

// Pembelian yang melunasi defisit sebuah nota berjalan serentak dengan retur atas nota itu. Keduanya mengubah
// baris nota yang sama; urutan kunci (barang dulu, baru baris nota) mencegah deadlock.
func TestPurchaseSettlementVsReturnNoDeadlock(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	admin := e.token("admin")
	k1, k2 := e.mkDevice("K1"), e.mkDevice("K2")
	pbf := e.mkSupplier(admin, "PBF1", 0)
	pcs := e.mkUnit(admin, "PCS")

	for round := 0; round < 40; round++ {
		x := e.stockItem(admin, fmt.Sprintf("DL%02d", round), pcs, "60")
		s := e.postSale(admin, e.saleReq(&k1, ln(x, pcs, "4", "100"))) // semuanya defisit
		purchase := e.purchaseReq(pbf, pl{item: x, unit: pcs, qty: "10", price: "50"})
		ret := e.returnReq(&k2, s, 0, "1", "100")
		gate := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-gate
			if st, err := e.tryPostPurchase(admin, purchase); err != nil || st != 201 {
				t.Errorf("putaran %d beli: %d %v", round, st, err)
			}
		}()
		go func() {
			defer wg.Done()
			<-gate
			if st, out, err := e.tryPost(admin, ret); err != nil || st != 201 {
				t.Errorf("putaran %d retur: %d %v %s", round, st, err, out)
			}
		}()
		close(gate)
		wg.Wait()
		if t.Failed() {
			return
		}
		// apa pun urutannya: stok = 10 - 4 + 1 retur = 7, tanpa defisit tersisa
		var bal string
		e.scalar(&bal, `SELECT sum(qty)::text FROM v_stock_balance WHERE item_id = $1`, x)
		if bal != "7.000" {
			t.Fatalf("putaran %d: saldo %s, harap 7.000", round, bal)
		}
	}
	e.checkInvariants()
	e.checkNoStrandedDeficit()
}

// ---- baca ----

func TestPurchaseReadEndpoints(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	tok, admin := e.token("pharmacist"), e.token("admin")
	pbf1, pbf2 := e.mkSupplier(tok, "PBF1", 0), e.mkSupplier(tok, "PBF2", 0)
	pcs := e.mkUnit(tok, "PCS")
	a := e.stockItem(tok, "A", pcs, "1")
	var all []api.Purchase
	for i := 0; i < 5; i++ {
		sup := pbf1
		if i%2 == 1 {
			sup = pbf2
		}
		r := e.purchaseReq(sup, pl{item: a, unit: pcs, qty: "1", price: "1000"})
		inv := fmt.Sprintf("INV-%d", i)
		r.SupplierInvoiceNo = &inv
		r.OccurredAt = time.Now().Add(-time.Duration(5-i) * time.Hour).UTC().Truncate(time.Microsecond)
		all = append(all, e.postPurchase(tok, r))
	}
	e.expect("POST", "/purchases/"+all[0].ID.String()+"/void", admin, api.PurchaseVoidRequest{Reason: "uji"}, 200)

	// peran: daftar O,A,P; detail O,A,P,S; kasir tidak boleh keduanya
	for _, role := range api.Roles {
		listOK := role == "owner" || role == "admin" || role == "pharmacist"
		detailOK := listOK || role == "supervisor"
		wantList, wantDetail := 403, 403
		if listOK {
			wantList = 200
		}
		if detailOK {
			wantDetail = 200
		}
		e.expect("GET", "/purchases?outlet_id="+e.outlet.String(), e.token(role), nil, wantList)
		e.expect("GET", "/purchases/"+all[1].ID.String(), e.token(role), nil, wantDetail)
	}
	e.expectError("GET", "/purchases/"+uuid.NewString(), admin, nil, 404, api.CodeNotFound)

	list := func(q string) api.List[api.PurchaseSummary] {
		return decode[api.List[api.PurchaseSummary]](t, e.expect("GET", "/purchases?outlet_id="+e.outlet.String()+q, tok, nil, 200))
	}
	if l := list(""); len(l.Data) != 5 || l.Data[0].ID != all[4].ID || l.Data[4].ID != all[0].ID {
		t.Fatalf("daftar: %d baris, urutan salah", len(l.Data))
	}
	if l := list("&status=void"); len(l.Data) != 1 || l.Data[0].Status != "void" {
		t.Fatalf("status=void: %+v", l.Data)
	}
	if l := list("&supplier_id=" + pbf2.String()); len(l.Data) != 2 {
		t.Fatalf("supplier: %d", len(l.Data))
	}
	if l := list("&q=" + url.QueryEscape("INV-3")); len(l.Data) != 1 || l.Data[0].SupplierInvoiceNo == nil || *l.Data[0].SupplierInvoiceNo != "INV-3" {
		t.Fatalf("q nomor faktur: %+v", l.Data)
	}
	if l := list("&from=2020-01-01&to=2020-01-02"); len(l.Data) != 0 {
		t.Fatalf("rentang lama: %d", len(l.Data))
	}
	seen := map[uuid.UUID]bool{}
	cursor := ""
	for page := 0; page < 10; page++ {
		pg := list("&limit=2&cursor=" + cursor)
		for _, p := range pg.Data {
			if seen[p.ID] {
				t.Fatalf("faktur %s dobel", p.Number)
			}
			seen[p.ID] = true
		}
		if pg.NextCursor == nil {
			break
		}
		cursor = *pg.NextCursor
	}
	if len(seen) != 5 {
		t.Fatalf("paging melihat %d faktur", len(seen))
	}
	got := decode[api.Purchase](t, e.expect("GET", "/purchases/"+all[2].ID.String(), tok, nil, 200))
	if len(got.Lines) != 1 || got.Lines[0].BatchID == nil || got.Lines[0].Price.StringFixed(4) != "1000.0000" {
		t.Fatalf("detail: %+v", got)
	}
	e.expectError("GET", "/purchases", tok, nil, 400, api.CodeValidationFailed) // outlet_id wajib
	e.expectError("GET", "/purchases?outlet_id="+e.outlet.String()+"&status=basi", tok, nil, 400, api.CodeValidationFailed)

	// peran untuk POST dan void
	for _, role := range api.Roles {
		st, _ := e.do("POST", "/purchases", e.token(role), map[string]any{})
		writer := role == "owner" || role == "admin" || role == "pharmacist"
		if writer == (st == 403) {
			t.Errorf("POST /purchases sebagai %s: %d", role, st)
		}
	}
}
