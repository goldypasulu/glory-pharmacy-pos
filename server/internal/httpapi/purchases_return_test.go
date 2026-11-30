package httpapi

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"glorypos/shared/api"
	shmoney "glorypos/shared/money"
)

// returnReq membangun retur atas faktur p: qtys[i] = qty retur untuk baris ke-i faktur ("" = baris tidak diretur).
func (e *authEnv) purchaseReturnReq(p api.Purchase, qtys ...string) api.PurchaseCreateRequest {
	e.t.Helper()
	r := api.PurchaseCreateRequest{ID: uuid.Must(uuid.NewV7()), Type: "return", OutletID: e.outlet, SupplierID: *p.SupplierID,
		RefPurchaseID: &p.ID, OccurredAt: time.Now().UTC().Truncate(time.Microsecond)}
	sum := dec("0")
	for i, q := range qtys {
		if q == "" {
			continue
		}
		o := p.Lines[i]
		qty := dec(q)
		total := shmoney.Money(qty.Mul(o.Price.Decimal).Mul(dec("1").Sub(o.DiscountPct.Decimal.Div(dec("100")))))
		ref := o.ID
		r.Lines = append(r.Lines, api.PurchaseLineInput{RefLineID: &ref, ItemID: o.ItemID, UnitID: o.UnitID, Qty: api.Qty{Decimal: qty},
			Conversion: o.Conversion, QtyBase: api.Qty{Decimal: qty.Mul(o.Conversion.Decimal)}, Price: o.Price, DiscountPct: o.DiscountPct,
			Total: api.Money{Decimal: total}})
		sum = sum.Add(total)
	}
	r.Subtotal, r.Total = api.Money{Decimal: sum}, api.Money{Decimal: sum}
	return r
}

func (e *authEnv) postPurchaseReturn(tok string, r api.PurchaseCreateRequest) api.Purchase {
	e.t.Helper()
	return e.postPurchase(tok, r)
}

func TestPurchaseReturn(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	tok, admin := e.token("pharmacist"), e.token("admin")
	k1 := e.mkDevice("K1")
	pbf := e.mkSupplier(tok, "PBF1", 30)
	pcs := e.mkUnit(tok, "PCS")
	a := e.stockItem(tok, "A", pcs, "99")

	p := e.postPurchase(tok, e.purchaseReq(pbf, pl{item: a, unit: pcs, qty: "10", price: "50", pct: "10"})) // HPP 45
	b := *p.Lines[0].BatchID

	ret := e.postPurchaseReturn(tok, e.purchaseReturnReq(p, "4"))
	if ret.Type != "return" || ret.Status != "posted" || ret.PaymentStatus != "paid" || ret.PaidAmount.StringFixed(2) != "0.00" ||
		ret.Total.StringFixed(2) != "180.00" || ret.RefPurchaseID == nil || *ret.RefPurchaseID != p.ID || !strings.Contains(ret.Number, "-BR-") ||
		ret.Lines[0].RefLineID == nil || *ret.Lines[0].RefLineID != p.Lines[0].ID {
		t.Fatalf("retur: %+v", ret)
	}
	if got := e.remaining(b); got != "6.000" {
		t.Fatalf("sisa batch = %s, harap 6.000", got)
	}
	var mv string
	e.scalar(&mv, `SELECT type::text || '/' || qty_base::text || '/' || unit_cost::text || '/' || (batch_id = $2)::text
	               FROM stock_movements WHERE ref_id = $1 AND deleted_at IS NULL`, ret.ID, b)
	if mv != "purchase_return/-4.000/45.0000/true" {
		t.Fatalf("mutasi retur = %s", mv)
	}
	var lastCost string
	e.scalar(&lastCost, `SELECT last_cost::text FROM items WHERE id = $1`, a)
	if lastCost != "45.0000" { // dari faktur; retur tidak mengubahnya
		t.Fatalf("last_cost = %s", lastCost)
	}
	// faktur asal tidak berubah (hutang dan status), dan GET retur mengembalikan dokumen yang sama
	if o := decode[api.Purchase](t, e.expect("GET", "/purchases/"+p.ID.String(), tok, nil, 200)); o.Total.StringFixed(2) != "450.00" || o.Status != "posted" {
		t.Fatalf("faktur asal berubah: %+v", o)
	}
	if g := decode[api.Purchase](t, e.expect("GET", "/purchases/"+ret.ID.String(), tok, nil, 200)); g.Number != ret.Number {
		t.Fatalf("GET retur: %+v", g)
	}
	// penomoran retur terpisah dari faktur
	if r2 := e.postPurchaseReturn(tok, e.purchaseReturnReq(p, "1")); !strings.HasSuffix(r2.Number, "-00002") || !strings.Contains(r2.Number, "-BR-") {
		t.Fatalf("nomor retur kedua = %s", r2.Number)
	}
	e.checkInvariants()

	// POST ulang dengan isi sama = 200 dengan dokumen yang sama; isi berbeda = 409
	again := e.purchaseReturnReq(p, "1")
	first := e.postPurchaseReturn(tok, again)
	rep := decode[api.Purchase](t, e.expect("POST", "/purchases", tok, again, 200))
	if rep.ID != first.ID || rep.Number != first.Number {
		t.Fatalf("replay: %s vs %s", rep.Number, first.Number)
	}
	if got := e.remaining(b); got != "4.000" { // 10 - 4 - 1 - 1
		t.Fatalf("sisa batch setelah replay = %s, harap 4.000", got)
	}
	changed := again
	changed.Lines = []api.PurchaseLineInput{again.Lines[0]}
	changed.Lines[0].Qty, changed.Lines[0].QtyBase = api.Qty{Decimal: dec("2")}, api.Qty{Decimal: dec("2")}
	changed.Lines[0].Total = money2("90")
	changed.Subtotal, changed.Total = money2("90"), money2("90")
	e.expectError("POST", "/purchases", tok, changed, 409, api.CodeConflict)

	// stok berikutnya dijual dari sisa batch (FIFO tetap benar setelah retur)
	e.postSale(admin, e.saleReq(&k1, ln(a, pcs, "4", "100")))
	if got := e.remaining(b); got != "0.000" {
		t.Fatalf("sisa batch setelah jual = %s", got)
	}
	e.checkInvariants()
}

func TestPurchaseReturnRules(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	tok, admin := e.token("pharmacist"), e.token("admin")
	k1 := e.mkDevice("K1")
	pbf, other := e.mkSupplier(tok, "PBF1", 0), e.mkSupplier(tok, "PBF2", 0)
	pcs, box := e.mkUnit(tok, "PCS"), e.mkUnit(tok, "BOX")
	a := e.stockItem(tok, "A", pcs, "10")
	c := e.mkItem(tok, "C", "Barang C", pcs, nil).ID
	e.putUnits(tok, c, api.ItemUnitInput{UnitID: pcs, Conversion: api.Qty{Decimal: dec("1")}, IsBase: true},
		api.ItemUnitInput{UnitID: box, Conversion: api.Qty{Decimal: dec("10")}})

	p := e.postPurchase(tok, e.purchaseReq(pbf, pl{item: a, unit: pcs, qty: "10", price: "50"}, pl{item: c, unit: box, qty: "2", price: "100", conv: "10"}))
	path := "/purchases"
	issueOf := func(r api.PurchaseCreateRequest, field, issue string) {
		t.Helper()
		ae := e.expectError("POST", path, tok, r, 400, api.CodeValidationFailed)
		for _, d := range ae.Details {
			if d.Field == field && d.Issue == issue {
				return
			}
		}
		t.Fatalf("harap %s/%s, dapat %+v", field, issue, ae.Details)
	}

	// validasi bentuk
	r := e.purchaseReturnReq(p, "1")
	r.RefPurchaseID = nil
	issueOf(r, "ref_purchase_id", "required")
	r = e.purchaseReturnReq(p, "1")
	r.Lines[0].RefLineID = nil
	issueOf(r, "lines[0].ref_line_id", "required")
	r = e.purchaseReturnReq(p, "1")
	r.Lines = append(r.Lines, r.Lines[0])
	issueOf(r, "lines[1].ref_line_id", "duplicate")
	r = e.purchaseReturnReq(p, "1")
	r.PaidAmount = money2("10")
	issueOf(r, "paid_amount", "must_be_zero")
	r = e.purchaseReturnReq(p, "1")
	d := "2030-01-01"
	r.DueDate = &d
	issueOf(r, "due_date", "not_allowed")
	r = e.purchaseReturnReq(p, "1")
	bn := "XX"
	r.Lines[0].BatchNo = &bn
	issueOf(r, "lines[0].batch_no", "not_allowed")
	r = e.purchaseReturnReq(p, "1")
	r.Type = "bogus"
	issueOf(r, "type", "invalid_value")
	pr := e.purchaseReq(pbf, pl{item: a, unit: pcs, qty: "1", price: "5"}) // faktur biasa tidak boleh membawa penunjuk retur
	pr.RefPurchaseID = &p.ID
	issueOf(pr, "ref_purchase_id", "not_allowed")

	// cocokkan dengan faktur asal
	r = e.purchaseReturnReq(p, "1")
	r.SupplierID = other
	issueOf(r, "supplier_id", "supplier_mismatch")
	r = e.purchaseReturnReq(p, "1")
	r.Lines[0].ItemID = c
	issueOf(r, "lines[0].item_id", "item_mismatch")
	r = e.purchaseReturnReq(p, "", "1") // baris ke-2 (satuan BOX, konversi 10)
	r.Lines[0].UnitID = pcs
	issueOf(r, "lines[0].unit_id", "unit_mismatch")
	r = e.purchaseReturnReq(p, "", "1")
	r.Lines[0].Conversion = api.Qty{Decimal: dec("1")}
	r.Lines[0].QtyBase = api.Qty{Decimal: dec("1")}
	issueOf(r, "lines[0].conversion", "conversion_mismatch")
	r = e.purchaseReturnReq(p, "1")
	r.Lines[0].Price = api.Cost{Decimal: dec("40")}
	r.Lines[0].Total = money2("40")
	r.Subtotal, r.Total = money2("40"), money2("40")
	issueOf(r, "lines[0].price", "price_mismatch")
	r = e.purchaseReturnReq(p, "1")
	ghost := uuid.Must(uuid.NewV7())
	r.Lines[0].RefLineID = &ghost
	issueOf(r, "lines[0].ref_line_id", "not_found")
	r = e.purchaseReturnReq(p, "1")
	missing := uuid.Must(uuid.NewV7())
	r.RefPurchaseID = &missing
	issueOf(r, "ref_purchase_id", "not_found")

	// aturan bisnis: melebihi yang dibeli
	e.businessIssue("POST", path, tok, e.purchaseReturnReq(p, "11"), "return_exceeds_purchased")
	e.postPurchaseReturn(tok, e.purchaseReturnReq(p, "7"))
	e.businessIssue("POST", path, tok, e.purchaseReturnReq(p, "4"), "return_exceeds_purchased") // 7 + 4 > 10
	e.postPurchaseReturn(tok, e.purchaseReturnReq(p, "3"))                                      // tepat habis
	e.businessIssue("POST", path, tok, e.purchaseReturnReq(p, "1"), "return_exceeds_purchased")
	// nilai kumulatif tidak boleh melebihi total baris asal (di sini lewat pajak baris yang tidak ada di faktur)
	p2 := e.postPurchase(tok, e.purchaseReq(pbf, pl{item: a, unit: pcs, qty: "10", price: "50"}))
	over := e.purchaseReturnReq(p2, "10")
	over.Lines[0].Tax = money2("5")
	over.Lines[0].Total, over.Subtotal, over.Total = money2("505"), money2("505"), money2("505")
	e.businessIssue("POST", path, tok, over, "credit_exceeds_purchased")

	// faktur asal harus berlaku dan bertipe pembelian
	ret := e.postPurchaseReturn(tok, e.purchaseReturnReq(p2, "1"))
	onRet := e.purchaseReturnReq(p2, "1")
	onRet.RefPurchaseID = &ret.ID // retur atas dokumen retur
	e.businessIssue("POST", path, tok, onRet, "ref_purchase_not_returnable")
	p4 := e.postPurchase(tok, e.purchaseReq(pbf, pl{item: c, unit: box, qty: "1", price: "100", conv: "10"}))
	e.expect("POST", "/purchases/"+p4.ID.String()+"/void", admin, api.PurchaseVoidRequest{Reason: "salah"}, 200)
	e.businessIssue("POST", path, tok, e.purchaseReturnReq(p4, "1"), "ref_purchase_not_returnable")

	// retur tidak bisa di-void; faktur yang sudah diretur tidak bisa di-void
	e.businessIssue("POST", "/purchases/"+ret.ID.String()+"/void", admin, api.PurchaseVoidRequest{Reason: "x"}, "return_not_voidable")
	ae := e.expectError("POST", "/purchases/"+p2.ID.String()+"/void", admin, api.PurchaseVoidRequest{Reason: "x"}, 422, api.CodeBusinessRule)
	if len(ae.Details) == 0 || ae.Details[0].Issue != "batch_in_use" {
		t.Fatalf("void faktur yang sudah diretur: %+v", ae.Details)
	}

	// stok batch asal sudah terjual: A punya p2 (sisa 9) dan p3 (5); jual 20 menghabiskan keduanya
	p3 := e.postPurchase(tok, e.purchaseReq(pbf, pl{item: a, unit: pcs, qty: "5", price: "50"}))
	e.postSale(admin, e.saleReq(&k1, ln(a, pcs, "20", "100")))
	ae = e.expectError("POST", path, tok, e.purchaseReturnReq(p3, "1"), 422, api.CodeBusinessRule)
	if len(ae.Details) == 0 || ae.Details[0].Issue != "batch_insufficient" {
		t.Fatalf("harap batch_insufficient, dapat %+v", ae.Details)
	}

	// peran: kasir dan supervisor tidak boleh
	for _, role := range []string{"cashier", "supervisor"} {
		e.expectError("POST", path, e.token(role), e.purchaseReturnReq(p, "1"), 403, api.CodeForbidden)
	}
	e.checkInvariants()
}

// Retur dan penjualan barang yang sama berjalan serentak: tanpa deadlock, batch tidak pernah minus, dan saldo akhir
// sesuai urutan yang menang. Catatan: tes ini tidak membuktikan kunci barang (LockItems) di retur; kebenaran jumlahnya
// dijaga kunci batch dan cek sisa (mutasi pada cek sisa gagal di TestPurchaseReturnRules).
func TestPurchaseReturnRacingSaleNoDeadlock(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	admin := e.token("admin")
	k1 := e.mkDevice("K1")
	pbf := e.mkSupplier(admin, "PBF1", 0)
	pcs := e.mkUnit(admin, "PCS")

	const nItems = 6
	for round := 0; round < 25; round++ {
		items := make([]uuid.UUID, nItems)
		lines := make([]pl, nItems)
		for i := range items {
			items[i] = e.stockItem(admin, fmt.Sprintf("R%02d%d", round, i), pcs, "10")
			lines[nItems-1-i] = pl{item: items[i], unit: pcs, qty: "5", price: "20"} // id batch berurutan terbalik dari id barang
		}
		p := e.postPurchase(admin, e.purchaseReq(pbf, lines...))
		qtys := make([]string, nItems)
		for i := range qtys {
			qtys[i] = "3"
		}
		ret := e.purchaseReturnReq(p, qtys...)
		// penjualan menyebut barang dengan urutan terbalik, supaya urutan kunci yang diacak ketahuan
		sl := make([]lineSpec, nItems)
		for i := range sl {
			sl[i] = ln(items[nItems-1-i], pcs, "4", "100")
		}
		sale := e.saleReq(&k1, sl...)
		gate := make(chan struct{})
		var wg sync.WaitGroup
		var retStatus int
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-gate
			st, _, err := e.tryJSON("POST", "/purchases", admin, ret)
			if err != nil || (st != 201 && st != 422) {
				t.Errorf("putaran %d retur: %d %v", round, st, err)
			}
			retStatus = st
		}()
		go func() {
			defer wg.Done()
			<-gate
			if st, _, err := e.tryPost(admin, sale); err != nil || st != 201 {
				t.Errorf("putaran %d jual: %d %v", round, st, err)
			}
		}()
		close(gate)
		wg.Wait()
		if t.Failed() {
			return
		}
		// 5 dibeli, 4 dijual, 3 diretur: keduanya hanya muat bila penjualan lebih dulu tidak (5-4=1 < 3) atau retur lebih dulu
		// (5-3=2, jual 4 -> defisit 2). Apa pun urutannya saldo = 5 - 4 - (3 bila retur berhasil).
		want := "1.000"
		if retStatus == 201 {
			want = "-2.000"
		}
		for _, it := range items {
			var bal string
			e.scalar(&bal, `SELECT coalesce(sum(qty), 0)::text FROM v_stock_balance WHERE item_id = $1`, it)
			if bal != want {
				t.Fatalf("putaran %d: saldo %s, harap %s (retur %d)", round, bal, want, retStatus)
			}
		}
	}
	e.checkInvariants()
}
