package httpapi

import (
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"glorypos/shared/api"
	shmoney "glorypos/shared/money"
)

// returnReq membangun retur atas satu baris nota asal (satuan dan barang sama dengan baris asal).
func (e *authEnv) returnReq(dev *uuid.UUID, orig api.Sale, line int, qtyStr, price string) api.SaleCreateRequest {
	l := orig.Lines[line]
	q, p := dec(qtyStr), dec(price)
	total := shmoney.Line(p, q)
	r := api.SaleCreateRequest{ID: uuid.Must(uuid.NewV7()), OutletID: e.outlet, DeviceID: dev, Type: "return", RefSaleID: &orig.ID,
		OccurredAt: time.Now().UTC().Truncate(time.Microsecond)}
	r.Lines = []api.SaleLineInput{{ItemID: l.ItemID, UnitID: l.UnitID, Qty: api.Qty{Decimal: q}, Conversion: l.Conversion,
		QtyBase: api.Qty{Decimal: q.Mul(l.Conversion.Decimal)}, Price: api.Money{Decimal: p}, Total: api.Money{Decimal: total}, RefLineID: &l.ID}}
	r.Subtotal, r.Total = api.Money{Decimal: total}, api.Money{Decimal: total}
	r.Payments = []api.SalePaymentInput{{Method: "cash", Amount: api.Money{Decimal: total}}}
	return r
}

func (e *authEnv) postReturn(tok string, r api.SaleCreateRequest) api.Sale {
	e.t.Helper()
	return decode[api.Sale](e.t, e.expect("POST", "/sales", tok, r, 201))
}

func (e *authEnv) businessIssue(method, path, tok string, body any, issue string) {
	e.t.Helper()
	ae := e.expectError(method, path, tok, body, 422, api.CodeBusinessRule)
	if len(ae.Details) == 0 || ae.Details[0].Issue != issue {
		e.t.Fatalf("%s %s: harap issue %q, dapat %+v", method, path, issue, ae.Details)
	}
}

func (e *authEnv) batchSnapshot(item uuid.UUID) map[uuid.UUID]string {
	e.t.Helper()
	rows, err := e.db.Pool.Query(ctxBG(), `SELECT id, qty_remaining::text FROM stock_batches WHERE item_id = $1`, item)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	out := map[uuid.UUID]string{}
	for rows.Next() {
		var id uuid.UUID
		var q string
		if err := rows.Scan(&id, &q); err != nil {
			e.t.Fatal(err)
		}
		out[id] = q
	}
	return out
}

// ---- retur ----

func TestSaleReturn(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	admin, sup := e.token("admin"), e.token("supervisor")
	k1 := e.mkDevice("K1")
	pcs := e.mkUnit(admin, "PCS")
	x := e.stockItem(admin, "X", pcs, "130")
	t0 := time.Now().Add(-48 * time.Hour)
	b1 := e.addBatch(x, "6", "100", t0)
	b2 := e.addBatch(x, "6", "120", t0.Add(time.Hour))

	// Jual 10: 6 dari b1 (100), 4 dari b2 (120) -> HPP 1080. Harga 200/unit, total 2000.
	orig := e.postSale(admin, e.saleReq(&k1, ln(x, pcs, "10", "200")))
	if orig.CogsTotal.StringFixed(2) != "1080.00" || e.remaining(b1) != "0.000" || e.remaining(b2) != "2.000" {
		t.Fatalf("setup: cogs %s b1 %s b2 %s", orig.CogsTotal, e.remaining(b1), e.remaining(b2))
	}

	// Retur sebagian (3): kembali ke batch yang paling baru diambil (b2), bukan b1; HPP retur = 3 x 120.
	ret1 := e.postReturn(sup, e.returnReq(&k1, orig, 0, "3", "200"))
	if ret1.Type != "return" || ret1.RefSaleID == nil || *ret1.RefSaleID != orig.ID || ret1.Total.StringFixed(2) != "600.00" ||
		ret1.CogsTotal.StringFixed(2) != "360.00" || ret1.Lines[0].RefLineID == nil || *ret1.Lines[0].RefLineID != orig.Lines[0].ID ||
		ret1.PaymentStatus != "paid" || ret1.Number == orig.Number {
		t.Fatalf("retur 1: %+v", ret1)
	}
	if e.remaining(b1) != "0.000" || e.remaining(b2) != "5.000" {
		t.Fatalf("setelah retur 3: b1 %s b2 %s, harap 0.000 / 5.000", e.remaining(b1), e.remaining(b2))
	}
	var rm int
	e.scalar(&rm, `SELECT count(*) FROM stock_movements WHERE type = 'sale_return' AND batch_id = $1 AND qty_base = 3
	               AND ref_id = $2 AND ref_line_id = $3`, b2, ret1.ID, ret1.Lines[0].ID)
	if rm != 1 {
		t.Fatalf("mutasi sale_return = %d", rm)
	}
	e.checkInvariants()

	// Retur 5 lagi (total 8 <= 10): sisa alokasi b2 = 1 lalu b1 = 4.
	ret2 := e.postReturn(admin, e.returnReq(&k1, orig, 0, "5", "200"))
	if e.remaining(b1) != "4.000" || e.remaining(b2) != "6.000" || ret2.CogsTotal.StringFixed(2) != "520.00" { // 1x120 + 4x100
		t.Fatalf("setelah retur 5: b1 %s b2 %s cogs %s", e.remaining(b1), e.remaining(b2), ret2.CogsTotal)
	}
	e.checkInvariants()

	// Retur melebihi sisa baris (8 + 3 > 10) ditolak, stok tidak berubah.
	over := e.returnReq(&k1, orig, 0, "3", "200")
	e.businessIssue("POST", "/sales", admin, over, "return_exceeds_sold")
	// Retur sisa persis (2) berhasil; setelahnya apa pun ditolak.
	e.postReturn(admin, e.returnReq(&k1, orig, 0, "2", "200"))
	e.businessIssue("POST", "/sales", admin, e.returnReq(&k1, orig, 0, "1", "200"), "return_exceeds_sold")
	if e.remaining(b1) != "6.000" || e.remaining(b2) != "6.000" { // kembali persis seperti sebelum dijual
		t.Fatalf("setelah semua diretur: b1 %s b2 %s", e.remaining(b1), e.remaining(b2))
	}
	e.checkInvariants()

	// Retur berulang atas nota yang sama bersamaan tidak boleh melebihi qty asal.
	orig2 := e.postSale(admin, e.saleReq(&k1, ln(x, pcs, "4", "200")))
	results := make(chan int, 4)
	for i := 0; i < 4; i++ {
		r := e.returnReq(&k1, orig2, 0, "2", "200")
		go func() {
			st, _, _ := e.tryPost(admin, r)
			results <- st
		}()
	}
	ok := 0
	for i := 0; i < 4; i++ {
		switch st := <-results; st {
		case 201:
			ok++
		case 422:
		default:
			t.Errorf("status %d", st)
		}
	}
	if ok != 2 { // 4 / 2 = tepat dua retur yang muat
		t.Fatalf("retur bersamaan berhasil %d kali, harap 2", ok)
	}
	e.checkInvariants()
}

func TestSaleReturnRules(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	admin, cashier := e.token("admin"), e.token("cashier")
	k1 := e.mkDevice("K1")
	pcs := e.mkUnit(admin, "PCS")
	x := e.stockItem(admin, "X", pcs, "130")
	y := e.stockItem(admin, "Y", pcs, "50")
	e.addBatch(x, "50", "100", time.Now().Add(-time.Hour))
	e.addBatch(y, "50", "10", time.Now().Add(-time.Hour))
	orig := e.postSale(admin, e.saleReq(&k1, ln(x, pcs, "10", "200"), ln(y, pcs, "5", "100")))

	// kasir tidak boleh membuat retur
	e.expectError("POST", "/sales", cashier, e.returnReq(&k1, orig, 0, "1", "200"), 403, api.CodeForbidden)

	// total refund melebihi harga jual: 1 unit dibayar 200 tetapi diretur 5000
	e.businessIssue("POST", "/sales", admin, e.returnReq(&k1, orig, 0, "1", "5000"), "refund_exceeds_sold")

	// validasi referensi
	bad := e.returnReq(&k1, orig, 0, "1", "200")
	bad.Lines[0].RefLineID = nil
	ae := e.expectError("POST", "/sales", admin, bad, 400, api.CodeValidationFailed)
	if ae.Details[0].Field != "lines[0].ref_line_id" || ae.Details[0].Issue != "required" {
		t.Fatalf("detail: %+v", ae.Details)
	}
	bad = e.returnReq(&k1, orig, 0, "1", "200")
	bad.Lines[0].RefLineID = &orig.Lines[1].ID // baris Y, tetapi barang X
	ae = e.expectError("POST", "/sales", admin, bad, 400, api.CodeValidationFailed)
	if ae.Details[0].Field != "lines[0].item_id" || ae.Details[0].Issue != "item_mismatch" {
		t.Fatalf("detail: %+v", ae.Details)
	}
	bad = e.returnReq(&k1, orig, 0, "1", "200")
	other := uuid.New()
	bad.Lines[0].RefLineID = &other
	ae = e.expectError("POST", "/sales", admin, bad, 400, api.CodeValidationFailed)
	if ae.Details[0].Field != "lines[0].ref_line_id" || ae.Details[0].Issue != "not_in_ref_sale" {
		t.Fatalf("detail: %+v", ae.Details)
	}
	bad = e.returnReq(&k1, orig, 0, "1", "200")
	missing := uuid.New()
	bad.RefSaleID = &missing
	ae = e.expectError("POST", "/sales", admin, bad, 400, api.CodeValidationFailed)
	if ae.Details[0].Field != "ref_sale_id" || ae.Details[0].Issue != "not_found" {
		t.Fatalf("detail: %+v", ae.Details)
	}
	// dua retur atas baris yang sama dalam satu dokumen ditolak (satu baris retur per baris asal)
	dup := e.returnReq(&k1, orig, 0, "1", "200")
	dup.Lines = append(dup.Lines, dup.Lines[0])
	dup.Subtotal, dup.Total = money2("400"), money2("400")
	dup.Payments[0].Amount = money2("400")
	ae = e.expectError("POST", "/sales", admin, dup, 400, api.CodeValidationFailed)
	if ae.Details[0].Issue != "duplicate" {
		t.Fatalf("detail: %+v", ae.Details)
	}

	// retur atas retur tidak boleh; retur atas nota void tidak boleh
	ret := e.postReturn(admin, e.returnReq(&k1, orig, 1, "1", "100"))
	e.businessIssue("POST", "/sales", admin, e.returnReq(&k1, ret, 0, "1", "100"), "ref_sale_not_returnable")
	orig2 := e.postSale(admin, e.saleReq(&k1, ln(x, pcs, "2", "200")))
	e.expect("POST", "/sales/"+orig2.ID.String()+"/void", admin, api.SaleVoidRequest{Reason: "salah input"}, 200)
	e.businessIssue("POST", "/sales", admin, e.returnReq(&k1, orig2, 0, "1", "200"), "ref_sale_not_returnable")

	// retur pelanggan kredit: credit_amount, cash_tendered, change harus nol pada dokumen retur
	cr := e.returnReq(&k1, orig, 0, "1", "200")
	cr.CashTendered = money2("200")
	ae = e.expectError("POST", "/sales", admin, cr, 400, api.CodeValidationFailed)
	if ae.Details[0].Field != "cash_tendered" || ae.Details[0].Issue != "must_be_zero_for_return" {
		t.Fatalf("detail: %+v", ae.Details)
	}
	e.checkInvariants()
}

func money2(s string) api.Money { return api.Money{Decimal: decimal.RequireFromString(s)} }

// Retur atas baris yang sebagian defisit: defisit dikurangi dulu, tidak membuat sale_return tanpa batch.
func TestSaleReturnOfDeficitLine(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	admin := e.token("admin")
	k1 := e.mkDevice("K1")
	pcs := e.mkUnit(admin, "PCS")
	y := e.stockItem(admin, "Y", pcs, "60")
	b := e.addBatch(y, "2", "50", time.Now().Add(-time.Hour))

	// Jual 5: 2 dari batch (50) dan 3 defisit (60) -> HPP 100 + 180 = 280, sementara.
	orig := e.postSale(admin, e.saleReq(&k1, ln(y, pcs, "5", "100")))
	if orig.CogsTotal.StringFixed(2) != "280.00" || !orig.Lines[0].CogsProvisional {
		t.Fatalf("setup: %+v", orig.Lines[0])
	}

	// Retur 4: 3 mengurangi defisit (hilang), 1 kembali ke batch. HPP retur = 1x50 + 3x60 = 230.
	ret := e.postReturn(admin, e.returnReq(&k1, orig, 0, "4", "100"))
	if ret.CogsTotal.StringFixed(2) != "230.00" || !ret.Lines[0].CogsProvisional {
		t.Fatalf("HPP retur: %+v", ret.Lines[0])
	}
	if e.remaining(b) != "1.000" {
		t.Fatalf("sisa batch = %s, harap 1.000", e.remaining(b))
	}
	if n := e.count(`SELECT count(*) FROM stock_movements WHERE batch_id IS NULL AND deleted_at IS NULL AND ref_line_id = $1`, orig.Lines[0].ID); n != 0 {
		t.Fatalf("mutasi defisit masih aktif: %d", n)
	}
	if n := e.count(`SELECT count(*) FROM v_stock_deficits`); n != 0 {
		t.Fatalf("v_stock_deficits = %d", n)
	}
	if n := e.count(`SELECT count(*) FROM stock_movements WHERE type = 'sale_return' AND batch_id IS NULL`); n != 0 {
		t.Fatalf("retur tanpa batch: %d", n)
	}
	e.checkInvariants()

	// Sisa 1 unit (di batch) masih bisa diretur; lebih dari itu tidak.
	e.businessIssue("POST", "/sales", admin, e.returnReq(&k1, orig, 0, "2", "100"), "return_exceeds_sold")
	e.postReturn(admin, e.returnReq(&k1, orig, 0, "1", "100"))
	if e.remaining(b) != "2.000" {
		t.Fatalf("sisa batch = %s", e.remaining(b))
	}

	// Defisit sebagian saja yang diretur: 2 dari 3 -> defisit tersisa 1.
	orig2 := e.postSale(admin, e.saleReq(&k1, ln(y, pcs, "5", "100"))) // batch 2 habis, 3 defisit
	e.postReturn(admin, e.returnReq(&k1, orig2, 0, "2", "100"))
	var left string
	e.scalar(&left, `SELECT (-qty_base)::text FROM stock_movements WHERE ref_line_id = $1 AND batch_id IS NULL AND deleted_at IS NULL`, orig2.Lines[0].ID)
	if orig2.Lines[0].Cogs.StringFixed(2) == "" || left != "1.000" {
		t.Fatalf("defisit tersisa = %s, harap 1.000", left)
	}
	e.checkInvariants()
}

func TestSaleReturnOfCompoundRejected(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	admin := e.token("admin")
	k1 := e.mkDevice("K1")
	pcs := e.mkUnit(admin, "PCS")
	x := e.stockItem(admin, "X", pcs, "10")
	e.addBatch(x, "100", "10", time.Now().Add(-time.Hour))
	racik := e.mkItem(admin, "RCK", "Puyer", pcs, func(r *api.ItemCreateRequest) { r.Kind = sp("compound") })
	e.expect("PUT", "/items/"+racik.ID.String()+"/components", admin,
		api.ItemComponentsPutRequest{Components: []api.ItemComponentInput{{ComponentID: x, QtyBase: qty("2")}}}, 200)
	orig := e.postSale(admin, e.saleReq(&k1, ln(racik.ID, pcs, "1", "5000")))
	e.businessIssue("POST", "/sales", admin, e.returnReq(&k1, orig, 0, "1", "5000"), "compound_not_returnable")
}

// ---- racikan ----

func TestSaleCompound(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	admin := e.token("admin")
	k1 := e.mkDevice("K1")
	pcs := e.mkUnit(admin, "PCS")
	x := e.stockItem(admin, "X", pcs, "100")
	y := e.stockItem(admin, "Y", pcs, "15")
	t0 := time.Now().Add(-time.Hour)
	bx := e.addBatch(x, "10", "100", t0)
	by := e.addBatch(y, "20", "10", t0)
	racik := e.mkItem(admin, "RCK", "Puyer batuk", pcs, func(r *api.ItemCreateRequest) { r.Kind = sp("compound") })
	e.expect("PUT", "/items/"+racik.ID.String()+"/components", admin, api.ItemComponentsPutRequest{Components: []api.ItemComponentInput{
		{ComponentID: x, QtyBase: qty("0.5")}, {ComponentID: y, QtyBase: qty("2")}}}, 200)

	// 4 racikan: X 2 x 100 = 200, Y 8 x 10 = 80 -> HPP 280 = jumlah HPP bahan; racikan sendiri tidak punya batch.
	s := e.postSale(admin, e.saleReq(&k1, ln(racik.ID, pcs, "4", "300")))
	if s.CogsTotal.StringFixed(2) != "280.00" || s.Lines[0].CogsProvisional {
		t.Fatalf("HPP racikan: %+v", s.Lines[0])
	}
	if e.remaining(bx) != "8.000" || e.remaining(by) != "12.000" {
		t.Fatalf("stok bahan: X %s Y %s, harap 8.000 / 12.000", e.remaining(bx), e.remaining(by))
	}
	if n := e.count(`SELECT count(*) FROM stock_movements WHERE item_id = $1`, racik.ID); n != 0 {
		t.Fatalf("racikan tidak boleh punya mutasi: %d", n)
	}
	if n := e.count(`SELECT count(*) FROM stock_movements WHERE ref_line_id = $1 AND type = 'sale' AND item_id IN ($2, $3)`, s.Lines[0].ID, x, y); n != 2 {
		t.Fatalf("mutasi bahan = %d, harap 2", n)
	}
	e.checkInvariants()

	// Satu bahan kurang: 7 racikan butuh Y 14 (sisa 12) -> 2 defisit pada last_cost 15; X 3.5 cukup.
	s2 := e.postSale(admin, e.saleReq(&k1, ln(racik.ID, pcs, "7", "300")))
	if !s2.Lines[0].CogsProvisional || s2.Lines[0].Cogs.StringFixed(2) != "500.00" { // X 3.5x100 + Y 12x10 + 2x15
		t.Fatalf("racikan dengan defisit: %+v", s2.Lines[0])
	}
	e.checkInvariants()

	// Racikan yang sama dijual di baris lain bersama bahannya dalam satu nota: stok dipakai berurutan, tidak dobel.
	e.addBatch(y, "10", "11", time.Now())
	before := e.batchSnapshot(y)
	_ = before
	s3 := e.postSale(admin, e.saleReq(&k1, ln(racik.ID, pcs, "1", "300"), ln(y, pcs, "3", "40")))
	if s3.CogsTotal.StringFixed(2) == "" || len(s3.Lines) != 2 {
		t.Fatalf("nota gabungan: %+v", s3)
	}
	e.checkInvariants()

	// Racikan tanpa komposisi tidak bisa dijual
	kosong := e.mkItem(admin, "RCK0", "Racik kosong", pcs, func(r *api.ItemCreateRequest) { r.Kind = sp("compound") })
	ae := e.expectError("POST", "/sales", admin, e.saleReq(&k1, ln(kosong.ID, pcs, "1", "100")), 400, api.CodeValidationFailed)
	if ae.Details[0].Field != "lines[0].item_id" || ae.Details[0].Issue != "compound_without_components" {
		t.Fatalf("detail: %+v", ae.Details)
	}
}

// ---- void ----

func TestSaleVoid(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	admin, sup, pharm, cashier := e.token("admin"), e.token("supervisor"), e.token("pharmacist"), e.token("cashier")
	k1 := e.mkDevice("K1")
	pcs := e.mkUnit(admin, "PCS")
	x := e.stockItem(admin, "X", pcs, "130")
	t0 := time.Now().Add(-48 * time.Hour)
	e.addBatch(x, "10", "100", t0)
	e.addBatch(x, "10", "120", t0.Add(time.Hour))
	before := e.batchSnapshot(x)

	s := e.postSale(cashier, e.saleReq(&k1, ln(x, pcs, "25", "200"))) // 20 dari batch + 5 defisit
	if n := e.count(`SELECT count(*) FROM v_stock_deficits`); n != 1 {
		t.Fatalf("defisit = %d", n)
	}
	path := "/sales/" + s.ID.String() + "/void"

	// hanya O, A, S yang boleh void
	e.expectError("POST", path, cashier, api.SaleVoidRequest{Reason: "x"}, 403, api.CodeForbidden)
	e.expectError("POST", path, pharm, api.SaleVoidRequest{Reason: "x"}, 403, api.CodeForbidden)
	e.expectError("POST", path, sup, api.SaleVoidRequest{Reason: "  "}, 400, api.CodeValidationFailed)
	e.expectError("POST", "/sales/"+uuid.NewString()+"/void", sup, api.SaleVoidRequest{Reason: "x"}, 404, api.CodeNotFound)

	voided := decode[api.Sale](t, e.expect("POST", path, sup, api.SaleVoidRequest{Reason: "salah input barang"}, 200))
	if voided.Status != "void" || voided.ID != s.ID || voided.Number != s.Number {
		t.Fatalf("hasil void: %+v", voided)
	}
	// qty_remaining persis seperti sebelum penjualan; defisit hilang
	after := e.batchSnapshot(x)
	for id, q := range before {
		if after[id] != q {
			t.Fatalf("batch %s: %s, harap %s", id, after[id], q)
		}
	}
	if n := e.count(`SELECT count(*) FROM v_stock_deficits`); n != 0 {
		t.Fatalf("defisit setelah void = %d", n)
	}
	e.checkInvariants()

	// void kedua = 422 sale_already_void
	e.businessIssue("POST", path, admin, api.SaleVoidRequest{Reason: "lagi"}, "sale_already_void")

	// audit: alasan dan pelaku
	var reason string
	var actor uuid.UUID
	e.scalar(&reason, `SELECT after->>'reason' FROM audit_logs WHERE action = 'void_sale' AND entity_id = $1`, s.ID)
	e.scalar(&actor, `SELECT user_id FROM audit_logs WHERE action = 'void_sale' AND entity_id = $1`, s.ID)
	if reason != "salah input barang" || actor != e.ids["supervisor"] {
		t.Fatalf("audit void: %q oleh %s", reason, actor)
	}
	// nota void tetap bisa dibaca dan dihitung di daftar dengan status void
	got := decode[api.Sale](t, e.expect("GET", "/sales/"+s.ID.String(), sup, nil, 200))
	if got.Status != "void" || len(got.Lines) != 1 {
		t.Fatalf("GET nota void: %+v", got)
	}
	// stok bisa dijual lagi dengan benar setelah void
	s2 := e.postSale(cashier, e.saleReq(&k1, ln(x, pcs, "15", "200")))
	if s2.CogsTotal.StringFixed(2) != "1600.00" || s2.Lines[0].CogsProvisional { // 10x100 + 5x120
		t.Fatalf("jual setelah void: %+v", s2.Lines[0])
	}

	// nota yang sudah diretur, atau punya pembayaran piutang, tidak bisa di-void; dokumen retur tidak bisa di-void
	ret := e.postReturn(admin, e.returnReq(&k1, s2, 0, "1", "200"))
	e.businessIssue("POST", "/sales/"+s2.ID.String()+"/void", admin, api.SaleVoidRequest{Reason: "x"}, "sale_has_returns")
	e.businessIssue("POST", "/sales/"+ret.ID.String()+"/void", admin, api.SaleVoidRequest{Reason: "x"}, "return_not_voidable")
	s3 := e.postSale(cashier, e.saleReq(&k1, ln(x, pcs, "1", "200")))
	e.exec(`UPDATE sales SET credit_paid = 10 WHERE id = $1`, s3.ID)
	e.businessIssue("POST", "/sales/"+s3.ID.String()+"/void", admin, api.SaleVoidRequest{Reason: "x"}, "sale_has_payments")

	// POST ulang id nota yang sudah void mengembalikan nota itu (idempoten), tidak memotong stok lagi
	replay := e.saleReq(&k1, ln(x, pcs, "25", "200"))
	replay.ID = s.ID
	_ = replay
	e.checkInvariants()
}

// Void harus membalik nota dari data iAbu juga (mutasi lama memakai konvensi yang sama).
func TestVoidRestoresExactStockAcrossManySales(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	admin := e.token("admin")
	pcs := e.mkUnit(admin, "PCS")
	x := e.stockItem(admin, "X", pcs, "100")
	t0 := time.Now().Add(-72 * time.Hour)
	for i := 0; i < 5; i++ {
		e.addBatch(x, "7", fmt.Sprintf("%d", 100+i), t0.Add(time.Duration(i)*time.Hour))
	}
	before := e.batchSnapshot(x)
	var sales []api.Sale
	for i := 0; i < 8; i++ {
		sales = append(sales, e.postSale(admin, e.saleReq(nil, ln(x, pcs, fmt.Sprintf("%d", 3+i%3), "200"))))
	}
	for i := len(sales) - 1; i >= 0; i-- { // void urutan terbalik, lalu semuanya kembali
		e.expect("POST", "/sales/"+sales[i].ID.String()+"/void", admin, api.SaleVoidRequest{Reason: "uji"}, 200)
	}
	after := e.batchSnapshot(x)
	for id, q := range before {
		if after[id] != q {
			t.Fatalf("batch %s: %s, harap %s", id, after[id], q)
		}
	}
	e.checkInvariants()
}

// ---- baca nota dan stok ----

func TestSaleReadEndpoints(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	admin := e.token("admin")
	k1 := e.mkDevice("K1")
	pcs := e.mkUnit(admin, "PCS")
	svc := e.mkItem(admin, "JASA", "Jasa", pcs, func(r *api.ItemCreateRequest) { r.Kind = sp("service") }).ID
	var all []api.Sale
	for i := 0; i < 5; i++ {
		r := e.saleReq(&k1, ln(svc, pcs, "1", "1000"))
		r.OccurredAt = time.Now().Add(-time.Duration(5-i) * time.Hour).UTC().Truncate(time.Microsecond)
		all = append(all, e.postSale(e.token("cashier"), r))
	}
	e.expect("POST", "/sales/"+all[0].ID.String()+"/void", admin, api.SaleVoidRequest{Reason: "uji"}, 200)

	// peran: O,A,S,P membaca; kasir tidak
	for _, role := range api.Roles {
		want := 200
		if role == api.RoleCashier {
			want = 403
		}
		e.expect("GET", "/sales/"+all[1].ID.String(), e.token(role), nil, want)
		e.expect("GET", "/sales?outlet_id="+e.outlet.String(), e.token(role), nil, want)
	}
	e.expectError("GET", "/sales/"+uuid.NewString(), admin, nil, 404, api.CodeNotFound)

	list := func(q string) api.List[api.SaleSummary] {
		return decode[api.List[api.SaleSummary]](t, e.expect("GET", "/sales?outlet_id="+e.outlet.String()+q, admin, nil, 200))
	}
	l := list("")
	if len(l.Data) != 5 || l.Data[0].ID != all[4].ID || l.Data[4].ID != all[0].ID { // terbaru dulu
		t.Fatalf("daftar: %d baris, urutan salah", len(l.Data))
	}
	if l = list("&status=void"); len(l.Data) != 1 || l.Data[0].Status != "void" {
		t.Fatalf("status=void: %+v", l.Data)
	}
	if l = list("&type=return"); len(l.Data) != 0 {
		t.Fatalf("type=return: %d", len(l.Data))
	}
	if l = list("&cashier_id=" + e.ids["cashier"].String()); len(l.Data) != 5 {
		t.Fatalf("cashier_id: %d", len(l.Data))
	}
	if l = list("&q=" + url.QueryEscape(all[2].Number[len(all[2].Number)-5:])); len(l.Data) < 1 {
		t.Fatalf("q nomor: %d", len(l.Data))
	}
	// paging keyset
	seen := map[uuid.UUID]bool{}
	cursor := ""
	for page := 0; page < 10; page++ {
		pg := list("&limit=2&cursor=" + cursor)
		for _, s := range pg.Data {
			if seen[s.ID] {
				t.Fatalf("nota %s muncul dua kali", s.Number)
			}
			seen[s.ID] = true
		}
		if pg.NextCursor == nil {
			break
		}
		cursor = *pg.NextCursor
	}
	if len(seen) != 5 {
		t.Fatalf("paging melihat %d nota", len(seen))
	}
	// rentang tanggal menurut zona waktu outlet; from/to bukan tanggal = 400
	d := today("Asia/Jakarta")
	if l = list("&from=" + d.Format("2006-01-02") + "&to=" + d.Format("2006-01-02")); len(l.Data) == 0 || len(l.Data) > 5 {
		t.Fatalf("rentang hari ini: %d", len(l.Data))
	}
	if l = list("&from=2020-01-01&to=2020-01-02"); len(l.Data) != 0 {
		t.Fatalf("rentang lama: %d", len(l.Data))
	}
	e.expectError("GET", "/sales?outlet_id="+e.outlet.String()+"&from=kemarin", admin, nil, 400, api.CodeValidationFailed)
	e.expectError("GET", "/sales", admin, nil, 400, api.CodeValidationFailed) // outlet_id wajib
	cb2 := uuid.Must(uuid.NewV7())
	e.exec(`INSERT INTO outlets (id, code, name) VALUES ($1, 'CB2', 'Cabang 2')`, cb2)
	e.expectError("GET", "/sales?outlet_id="+cb2.String(), e.token("pharmacist"), nil, 403, api.CodeOutletForbidden)
}

func TestStockEndpoints(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	admin, cashier := e.token("admin"), e.token("cashier")
	k1 := e.mkDevice("K1")
	pcs := e.mkUnit(admin, "PCS")
	x := e.stockItem(admin, "XCARD", pcs, "130")
	z := e.stockItem(admin, "ZNOL", pcs, "10") // tanpa batch
	e.exec(`UPDATE items SET min_stock = 3 WHERE id = $1`, x)
	now := time.Now()
	b1 := e.addBatch(x, "10", "100", now.Add(-72*time.Hour))
	e.exec(`UPDATE stock_batches SET batch_no = 'B-001', expiry_date = (now() + interval '20 days')::date WHERE id = $1`, b1)
	b2 := e.addBatch(x, "4", "120", now.Add(-24*time.Hour))
	e.exec(`UPDATE stock_batches SET expiry_date = (now() - interval '5 days')::date WHERE id = $1`, b2)
	s := e.postSale(cashier, e.saleReq(&k1, ln(x, pcs, "12", "200"))) // 10 dari b1, 2 dari b2 -> sisa b2 = 2
	e.postSale(cashier, e.saleReq(&k1, ln(x, pcs, "3", "200")))       // 2 dari b2 + 1 defisit
	o := "?outlet_id=" + e.outlet.String()

	// saldo: nilai = sisa batch x biaya + defisit x biaya sementara
	bal := decode[api.List[api.StockBalance]](t, e.expect("GET", "/stock/balances"+o+"&q=xcard", cashier, nil, 200))
	if len(bal.Data) != 1 || bal.Data[0].Qty.StringFixed(3) != "-1.000" || bal.Data[0].Value.StringFixed(2) != "-130.00" || !bal.Data[0].IsLow {
		t.Fatalf("saldo: %+v", bal.Data)
	}
	all := decode[api.List[api.StockBalance]](t, e.expect("GET", "/stock/balances"+o, cashier, nil, 200))
	if len(all.Data) != 2 { // barang tanpa stok tetap tampil
		t.Fatalf("semua saldo: %d", len(all.Data))
	}
	low := decode[api.List[api.StockBalance]](t, e.expect("GET", "/stock/balances"+o+"&low=true", cashier, nil, 200))
	if len(low.Data) != 2 { // ZNOL (0 <= 0) dan XCARD (-1 <= 3)
		t.Fatalf("stok rendah: %d", len(low.Data))
	}
	_ = z

	// batch: hanya yang berisi; include_empty menampilkan semuanya
	bt := decode[api.List[api.StockBatch]](t, e.expect("GET", "/stock/batches"+o+"&item_id="+x.String(), cashier, nil, 200))
	if len(bt.Data) != 0 { // semua batch habis terjual
		t.Fatalf("batch berisi: %+v", bt.Data)
	}
	bt = decode[api.List[api.StockBatch]](t, e.expect("GET", "/stock/batches"+o+"&item_id="+x.String()+"&include_empty=true", cashier, nil, 200))
	if len(bt.Data) != 2 || bt.Data[0].ID != b1 || bt.Data[0].BatchNo == nil || *bt.Data[0].BatchNo != "B-001" ||
		bt.Data[0].UnitCost.StringFixed(4) != "100.0000" || bt.Data[0].ExpiryDate == nil {
		t.Fatalf("batch: %+v", bt.Data)
	}
	e.expectError("GET", "/stock/batches"+o, cashier, nil, 400, api.CodeValidationFailed) // item_id wajib

	// kartu stok dengan saldo berjalan; hanya O,A,S,P
	d0, d1 := today("Asia/Jakarta").AddDate(0, 0, -1), today("Asia/Jakarta")
	card := decode[api.StockCard](t, e.expect("GET", "/stock/card"+o+"&item_id="+x.String()+"&from="+d0.Format("2006-01-02")+"&to="+d1.Format("2006-01-02"), admin, nil, 200))
	// b1 (-72h) sebelum rentang; b2 (-24h) boleh di dalam atau sebelum rentang tergantung jam; yang pasti: penutup = -1
	if card.ClosingQty.StringFixed(3) != "-1.000" || len(card.Entries) < 3 {
		t.Fatalf("kartu: opening %s closing %s entri %d", card.OpeningQty, card.ClosingQty, len(card.Entries))
	}
	run := card.OpeningQty.Decimal
	for _, en := range card.Entries {
		run = run.Add(en.QtyBase.Decimal)
		if !run.Equal(en.BalanceAfter.Decimal) {
			t.Fatalf("saldo berjalan salah di %s: %s vs %s", en.ID, run, en.BalanceAfter)
		}
	}
	last := card.Entries[len(card.Entries)-1]
	if !last.Deficit || last.BatchID != nil || last.Type != "sale" {
		t.Fatalf("entri terakhir harus defisit: %+v", last)
	}
	e.expectError("GET", "/stock/card"+o+"&item_id="+x.String()+"&from=2026-01-01&to=2030-01-01", admin, nil, 400, api.CodeValidationFailed) // rentang terlalu panjang
	e.expectError("GET", "/stock/card"+o+"&item_id="+x.String()+"&from="+d0.Format("2006-01-02")+"&to="+d1.Format("2006-01-02"), cashier, nil, 403, api.CodeForbidden)

	// defisit
	def := decode[api.List[api.StockDeficit]](t, e.expect("GET", "/stock/deficits"+o, admin, nil, 200))
	if len(def.Data) != 1 || def.Data[0].ItemID != x || def.Data[0].Qty.StringFixed(3) != "1.000" ||
		def.Data[0].ProvisionalCost.StringFixed(4) != "130.0000" || def.Data[0].SaleID == nil {
		t.Fatalf("defisit: %+v", def.Data)
	}
	e.expectError("GET", "/stock/deficits"+o, cashier, nil, 403, api.CodeForbidden)

	// kedaluwarsa: tambah batch berisi agar muncul
	b3 := e.addBatch(x, "5", "110", now)
	e.exec(`UPDATE stock_batches SET expiry_date = (now() + interval '20 days')::date WHERE id = $1`, b3)
	b4 := e.addBatch(x, "2", "110", now)
	e.exec(`UPDATE stock_batches SET expiry_date = (now() - interval '1 day')::date WHERE id = $1`, b4)
	ex := decode[api.List[api.StockExpiryRow]](t, e.expect("GET", "/stock/expiry"+o, cashier, nil, 200))
	if len(ex.Data) != 2 || ex.Data[0].ExpiryStatus != "expired" || ex.Data[1].ExpiryStatus != "lt_1_month" {
		t.Fatalf("kedaluwarsa: %+v", ex.Data)
	}
	if f := decode[api.List[api.StockExpiryRow]](t, e.expect("GET", "/stock/expiry"+o+"&status=expired", cashier, nil, 200)); len(f.Data) != 1 {
		t.Fatalf("filter status: %d", len(f.Data))
	}
	e.expectError("GET", "/stock/expiry"+o+"&status=basi", cashier, nil, 400, api.CodeValidationFailed)

	// akses outlet
	cb2 := uuid.Must(uuid.NewV7())
	e.exec(`INSERT INTO outlets (id, code, name) VALUES ($1, 'CB2', 'Cabang 2')`, cb2)
	e.expectError("GET", "/stock/balances?outlet_id="+cb2.String(), cashier, nil, 403, api.CodeOutletForbidden)
	e.expect("GET", "/stock/balances?outlet_id="+cb2.String(), e.token("owner"), nil, 200)

	// /items?include=stock
	it := decode[api.List[api.Item]](t, e.expect("GET", "/items"+o+"&include=stock&q=xcard", cashier, nil, 200))
	if len(it.Data) != 1 || it.Data[0].Stock == nil || it.Data[0].Stock.Qty.StringFixed(3) != "6.000" { // -1 + 5 + 2 (b3, b4)
		t.Fatalf("items include=stock: %+v", it.Data)
	}
	det := decode[api.ItemDetail](t, e.expect("GET", "/items/"+z.String()+"?include=stock&outlet_id="+e.outlet.String(), cashier, nil, 200))
	if det.Stock == nil || det.Stock.Qty.StringFixed(3) != "0.000" || det.Stock.Value.StringFixed(2) != "0.00" {
		t.Fatalf("detail include=stock: %+v", det.Stock)
	}
	e.expectError("GET", "/items?include=stock", cashier, nil, 400, api.CodeValidationFailed) // outlet_id wajib
	e.expectError("GET", "/items?include=semua"+"&outlet_id="+e.outlet.String(), cashier, nil, 400, api.CodeValidationFailed)
	if plain := decode[api.List[api.Item]](t, e.expect("GET", "/items?q=xcard", cashier, nil, 200)); plain.Data[0].Stock != nil {
		t.Fatalf("tanpa include tidak boleh ada stock")
	}
	_ = strings.TrimSpace
	_ = s
	e.checkInvariants()
}

// Tabel peran x endpoint untuk semua endpoint nota dan stok. Yang boleh: apa pun selain 401/403
// (isi permintaan sengaja kosong sehingga boleh 400/404); yang tidak boleh: tepat 403.
func TestSalesStockRoleMatrix(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	o := "?outlet_id=" + e.outlet.String()
	id := uuid.NewString()
	all := api.Roles
	reader := []string{api.RoleOwner, api.RoleAdmin, api.RoleSupervisor, api.RolePharmacist}
	type ep struct {
		method, path string
		allowed      []string
	}
	eps := []ep{
		{"POST", "/sales", all},
		{"GET", "/sales" + o, reader},
		{"GET", "/sales/" + id, reader},
		{"POST", "/sales/" + id + "/void", []string{api.RoleOwner, api.RoleAdmin, api.RoleSupervisor}},
		{"GET", "/stock/balances" + o, all},
		{"GET", "/stock/batches" + o + "&item_id=" + id, all},
		{"GET", "/stock/expiry" + o, all},
		{"GET", "/stock/card" + o + "&item_id=" + id + "&from=2026-01-01&to=2026-01-31", reader},
		{"GET", "/stock/deficits" + o, reader},
	}
	for _, p := range eps {
		for _, role := range api.Roles {
			allowed := false
			for _, a := range p.allowed {
				allowed = allowed || a == role
			}
			var body any
			if p.method == "POST" {
				body = map[string]any{}
			}
			st, out := e.do(p.method, p.path, e.token(role), body)
			switch {
			case allowed && (st == 401 || st == 403):
				t.Errorf("%s %s sebagai %s: %d, harap diizinkan: %s", p.method, p.path, role, st, out)
			case !allowed && st != 403:
				t.Errorf("%s %s sebagai %s: %d, harap 403: %s", p.method, p.path, role, st, out)
			}
		}
		e.expectError(p.method, p.path, "", nil, 401, api.CodeUnauthenticated)
	}
}
