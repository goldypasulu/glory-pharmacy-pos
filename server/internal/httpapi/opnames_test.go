package httpapi

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"glorypos/shared/api"
)

type cnt struct {
	item   uuid.UUID
	batch  *uuid.UUID
	qty    string
	expiry string
}

func (e *authEnv) newOpname(tok string) api.Opname {
	e.t.Helper()
	return decode[api.Opname](e.t, e.expect("POST", "/opnames", tok,
		api.OpnameCreateRequest{ID: uuid.Must(uuid.NewV7()), OutletID: e.outlet, ScopeNote: ptr("Rak A")}, 201))
}

func (e *authEnv) sameNumber(a, b string) bool {
	e.t.Helper()
	var eq bool
	e.scalar(&eq, `SELECT $1::numeric = $2::numeric`, a, b)
	return eq
}

func ptr[T any](v T) *T { return &v }

func (e *authEnv) countBody(cs ...cnt) api.OpnameLinesRequest {
	var r api.OpnameLinesRequest
	for _, c := range cs {
		l := api.OpnameLineInput{ID: uuid.Must(uuid.NewV7()), ItemID: c.item, BatchID: c.batch, PhysicalQty: api.Qty{Decimal: dec(c.qty)}}
		if c.expiry != "" {
			l.ExpiryDate = ptr(c.expiry)
		}
		r.Lines = append(r.Lines, l)
	}
	return r
}

func (e *authEnv) putCounts(tok string, o api.Opname, cs ...cnt) api.Opname {
	e.t.Helper()
	return decode[api.Opname](e.t, e.expect("PUT", "/opnames/"+o.ID.String()+"/lines", tok, e.countBody(cs...), 200))
}

func (e *authEnv) finalize(tok string, o api.Opname) api.Opname {
	e.t.Helper()
	return decode[api.Opname](e.t, e.expect("POST", "/opnames/"+o.ID.String()+"/finalize", tok, nil, 200))
}

func lineOf(o api.Opname, item uuid.UUID) api.OpnameLine {
	for _, l := range o.Lines {
		if l.ItemID == item {
			return l
		}
	}
	panic("baris tidak ada")
}

func TestOpnamePlusMinusZero(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	admin, cashier := e.token("admin"), e.token("cashier")
	pcs := e.mkUnit(admin, "PCS")
	a := e.stockItem(admin, "A", pcs, "5")
	b := e.stockItem(admin, "B", pcs, "7")
	c := e.stockItem(admin, "C", pcs, "9")
	ba := e.addBatch(a, "10", "5", time.Now().Add(-48*time.Hour))
	e.addBatch(b, "3", "7", time.Now().Add(-48*time.Hour))
	e.addBatch(c, "4", "9", time.Now().Add(-48*time.Hour))

	o := e.newOpname(admin)
	if o.Status != "draft" || !strings.Contains(o.Number, "-OP-") || o.ScopeNote == nil || *o.ScopeNote != "Rak A" {
		t.Fatalf("opname baru: %+v", o)
	}
	e.expectError("POST", "/opnames", cashier, api.OpnameCreateRequest{ID: uuid.Must(uuid.NewV7()), OutletID: e.outlet}, 403, api.CodeForbidden)
	// penghitung boleh kasir
	o = e.putCounts(cashier, o, cnt{item: a, qty: "8"}, cnt{item: b, qty: "5", expiry: "2030-01-01"}, cnt{item: c, qty: "4"})
	la, lb, lc := lineOf(o, a), lineOf(o, b), lineOf(o, c)
	if la.SystemQty.StringFixed(3) != "10.000" || la.DiffQty.StringFixed(3) != "-2.000" || la.DiffValue.StringFixed(2) != "-10.00" ||
		lb.DiffQty.StringFixed(3) != "2.000" || lb.DiffValue.StringFixed(2) != "14.00" || lc.DiffQty.StringFixed(3) != "0.000" {
		t.Fatalf("baris hitung: %+v", o.Lines)
	}
	if la.CountedBy == nil || *la.CountedBy != e.ids["cashier"] {
		t.Fatalf("counted_by = %v", la.CountedBy)
	}
	// upsert dengan id yang sama mengubah baris, bukan menambah
	again := api.OpnameLinesRequest{Lines: []api.OpnameLineInput{{ID: la.ID, ItemID: a, PhysicalQty: api.Qty{Decimal: dec("9")}}}}
	if o2 := decode[api.Opname](t, e.expect("PUT", "/opnames/"+o.ID.String()+"/lines", admin, again, 200)); len(o2.Lines) != 3 ||
		lineOf(o2, a).DiffQty.StringFixed(3) != "-1.000" {
		t.Fatalf("upsert: %+v", o2.Lines)
	}
	e.expect("PUT", "/opnames/"+o.ID.String()+"/lines", admin, api.OpnameLinesRequest{Lines: []api.OpnameLineInput{{ID: la.ID, ItemID: a, PhysicalQty: api.Qty{Decimal: dec("8")}}}}, 200)

	for _, role := range []string{"pharmacist", "cashier"} {
		e.expectError("POST", "/opnames/"+o.ID.String()+"/finalize", e.token(role), nil, 403, api.CodeForbidden)
	}
	fin := e.finalize(e.token("supervisor"), o)
	if fin.Status != "posted" || fin.FinalizedAt == nil {
		t.Fatalf("final: %+v", fin)
	}
	if got := e.remaining(ba); got != "8.000" {
		t.Fatalf("sisa batch A = %s, harap 8.000", got)
	}
	var in string
	e.scalar(&in, `SELECT b.source::text || '/' || b.unit_cost::text || '/' || b.qty_in::text || '/' || b.expiry_date::text
	               FROM stock_batches b WHERE b.item_id = $1 AND b.source = 'opname_in'`, b)
	if in != "opname_in/7.0000/2.000/2030-01-01" {
		t.Fatalf("batch opname plus = %s", in)
	}
	if n := e.count(`SELECT count(*) FROM stock_movements WHERE item_id = $1 AND type = 'opname_out' AND qty_base = -2 AND unit_cost = 5 AND ref_id = $2`, a, o.ID); n != 1 {
		t.Fatalf("mutasi opname_out A = %d", n)
	}
	if n := e.count(`SELECT count(*) FROM stock_movements WHERE item_id = $1 AND ref_id = $2`, c, o.ID); n != 0 {
		t.Fatalf("selisih nol membuat %d mutasi", n)
	}
	var total string
	e.scalar(&total, `SELECT sum(diff_value)::text FROM stock_opname_lines WHERE opname_id = $1`, o.ID)
	var adj string
	e.scalar(&adj, `SELECT sum(stock_adjustment)::text FROM v_profit_monthly WHERE outlet_id = $1`, e.outlet)
	if total != "4.00" || !e.sameNumber(adj, total) {
		t.Fatalf("total diff_value %s, stock_adjustment %s (harap sama, 4)", total, adj)
	}
	var who string
	var reason string
	e.scalar(&who, `SELECT user_id::text FROM audit_logs WHERE action = 'finalize_opname' AND entity_id = $1`, o.ID)
	e.scalar(&reason, `SELECT after->>'diff_value' FROM audit_logs WHERE action = 'finalize_opname' AND entity_id = $1`, o.ID)
	if who != e.ids["supervisor"].String() || reason != "4.00" {
		t.Fatalf("audit: %s %s", who, reason)
	}

	// final: tidak bisa difinalisasi lagi atau diubah
	e.businessIssue("POST", "/opnames/"+o.ID.String()+"/finalize", admin, nil, "opname_already_finalized")
	e.businessIssue("PUT", "/opnames/"+o.ID.String()+"/lines", admin, e.countBody(cnt{item: a, qty: "1"}), "opname_already_finalized")
	if g := decode[api.Opname](t, e.expect("GET", "/opnames/"+o.ID.String(), admin, nil, 200)); g.Status != "posted" || lineOf(g, a).DiffValue.StringFixed(2) != "-10.00" {
		t.Fatalf("GET: %+v", g)
	}
	if l := decode[api.List[api.OpnameSummary]](t, e.expect("GET", "/opnames?outlet_id="+e.outlet.String()+"&status=posted", admin, nil, 200)); len(l.Data) != 1 {
		t.Fatalf("daftar: %+v", l.Data)
	}
	e.checkInvariants()
}

func TestOpnameCreateIdempotent(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	admin := e.token("admin")
	req := api.OpnameCreateRequest{ID: uuid.Must(uuid.NewV7()), OutletID: e.outlet, ScopeNote: ptr("Semua sirup")}
	first := decode[api.Opname](t, e.expect("POST", "/opnames", admin, req, 201))
	again := decode[api.Opname](t, e.expect("POST", "/opnames", admin, req, 200))
	if again.Number != first.Number {
		t.Fatalf("nomor berubah: %s vs %s", again.Number, first.Number)
	}
	req.ScopeNote = ptr("Lain")
	e.expectError("POST", "/opnames", admin, req, 409, api.CodeConflict)
	second := e.newOpname(admin)
	if !strings.HasSuffix(second.Number, "-00002") {
		t.Fatalf("nomor kedua = %s", second.Number)
	}
	e.expectError("POST", "/opnames", admin, api.OpnameCreateRequest{ID: uuid.Must(uuid.NewV7()), OutletID: uuid.Must(uuid.NewV7())}, 403, api.CodeOutletForbidden)
	e.expectError("GET", "/opnames/"+uuid.NewString(), admin, nil, 404, api.CodeNotFound)
	e.businessIssue("POST", "/opnames/"+second.ID.String()+"/finalize", admin, nil, "opname_empty")
}

func TestOpnameValidation(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	admin := e.token("admin")
	pcs := e.mkUnit(admin, "PCS")
	a := e.stockItem(admin, "A", pcs, "5")
	z := e.stockItem(admin, "Z", pcs, "5")
	e.addBatch(a, "5", "5", time.Now().Add(-time.Hour))
	zb := e.addBatch(z, "5", "5", time.Now().Add(-time.Hour))
	svc := e.mkItem(admin, "JASA", "Jasa", pcs, func(r *api.ItemCreateRequest) { r.Kind = ptr("service") })
	o := e.newOpname(admin)
	path := "/opnames/" + o.ID.String() + "/lines"
	issue := func(body api.OpnameLinesRequest, field, want string) {
		t.Helper()
		ae := e.expectError("PUT", path, admin, body, 400, api.CodeValidationFailed)
		for _, d := range ae.Details {
			if d.Field == field && d.Issue == want {
				return
			}
		}
		t.Fatalf("harap %s/%s, dapat %+v", field, want, ae.Details)
	}
	issue(api.OpnameLinesRequest{}, "lines", "required")
	issue(e.countBody(cnt{item: a, qty: "-1"}), "lines[0].physical_qty", "out_of_range")
	issue(e.countBody(cnt{item: uuid.Must(uuid.NewV7()), qty: "1"}), "lines[0].item_id", "not_found")
	issue(e.countBody(cnt{item: svc.ID, qty: "1"}), "lines[0].item_id", "not_countable")
	issue(e.countBody(cnt{item: a, batch: &zb, qty: "1"}), "lines[0].batch_id", "not_found") // batch milik barang lain
	issue(e.countBody(cnt{item: a, qty: "1", expiry: "bukan"}), "lines[0].expiry_date", "invalid_value")
	issue(e.countBody(cnt{item: a, qty: "1"}, cnt{item: a, qty: "2"}), "lines[1].item_id", "duplicate")
	future := time.Now().Add(72 * time.Hour)
	bad := e.countBody(cnt{item: a, qty: "1"})
	bad.Lines[0].CountedAt = &future
	issue(bad, "lines[0].counted_at", "too_far_future")
	e.expectError("PUT", "/opnames/"+uuid.NewString()+"/lines", admin, e.countBody(cnt{item: a, qty: "1"}), 404, api.CodeNotFound)

	// id baris yang sudah dipakai opname lain
	other := e.newOpname(admin)
	body := e.countBody(cnt{item: a, qty: "1"})
	e.expect("PUT", path, admin, body, 200)
	e.expectError("PUT", "/opnames/"+other.ID.String()+"/lines", admin, body, 409, api.CodeConflict)
}

// Penjualan setelah counted_at dan sebelum finalisasi: selisih diterapkan sebagai selisih, bukan "stok = hasil hitung".
func TestOpnameSaleBetweenCountAndFinalize(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	admin := e.token("admin")
	k1 := e.mkDevice("K1")
	pcs := e.mkUnit(admin, "PCS")
	a := e.stockItem(admin, "A", pcs, "5")
	b := e.stockItem(admin, "B", pcs, "5")
	e.addBatch(a, "10", "5", time.Now().Add(-48*time.Hour))
	e.addBatch(b, "10", "5", time.Now().Add(-48*time.Hour))
	o := e.newOpname(admin)
	e.putCounts(admin, o, cnt{item: a, qty: "8"}, cnt{item: b, qty: "12", expiry: "2030-01-01"}) // A: -2, B: +2
	time.Sleep(5 * time.Millisecond)
	e.postSale(admin, e.saleReq(&k1, ln(a, pcs, "3", "100"), ln(b, pcs, "4", "100")))
	e.finalize(admin, o)
	bal := func(item uuid.UUID) string {
		var s string
		e.scalar(&s, `SELECT qty::text FROM v_stock_balance WHERE item_id = $1`, item)
		return s
	}
	if bal(a) != "5.000" || bal(b) != "8.000" { // 10-3-2 ; 10-4+2
		t.Fatalf("saldo A=%s B=%s, harap 5.000 dan 8.000", bal(a), bal(b))
	}
	e.checkInvariants()
}

func TestOpnamePlusSettlesDeficit(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	admin := e.token("admin")
	k1 := e.mkDevice("K1")
	pcs := e.mkUnit(admin, "PCS")
	x := e.stockItem(admin, "X", pcs, "6")
	s := e.postSale(admin, e.saleReq(&k1, ln(x, pcs, "2", "100"))) // stok kosong: defisit 2
	if _, _, prov := e.saleCogs(s.ID); !prov {
		t.Fatal("harap nota bertanda sementara")
	}
	o := e.newOpname(admin)
	l := e.putCounts(admin, o, cnt{item: x, qty: "1", expiry: "2030-01-01"})
	if ln := lineOf(l, x); ln.SystemQty.StringFixed(3) != "-2.000" || ln.DiffQty.StringFixed(3) != "3.000" {
		t.Fatalf("baris: system %s diff %s", ln.SystemQty, ln.DiffQty)
	}
	e.finalize(admin, o)
	var rem, bal string
	e.scalar(&rem, `SELECT qty_remaining::text FROM stock_batches WHERE item_id = $1 AND source = 'opname_in'`, x)
	e.scalar(&bal, `SELECT qty::text FROM v_stock_balance WHERE item_id = $1`, x)
	if rem != "1.000" || bal != "1.000" {
		t.Fatalf("sisa batch %s, saldo %s, harap 1.000 dan 1.000", rem, bal)
	}
	if _, _, prov := e.saleCogs(s.ID); prov {
		t.Fatal("defisit harus lunas dan flag sementara mati")
	}
	e.checkNoStrandedDeficit()
	e.checkInvariants()
}

// Stok sudah berkurang sejak dihitung: finalisasi ditolak (opname tidak menciptakan defisit); hitung ulang lalu berhasil.
func TestOpnameMinusExceedsStock(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	admin := e.token("admin")
	k1 := e.mkDevice("K1")
	pcs := e.mkUnit(admin, "PCS")
	a := e.stockItem(admin, "A", pcs, "5")
	ba := e.addBatch(a, "10", "5", time.Now().Add(-48*time.Hour))
	o := e.newOpname(admin)
	e.putCounts(admin, o, cnt{item: a, qty: "2"}) // diff -8
	time.Sleep(5 * time.Millisecond)
	e.postSale(admin, e.saleReq(&k1, ln(a, pcs, "5", "100"))) // sisa 5
	ae := e.expectError("POST", "/opnames/"+o.ID.String()+"/finalize", admin, nil, 422, api.CodeBusinessRule)
	if len(ae.Details) == 0 || ae.Details[0].Issue != "opname_exceeds_stock" || ae.Details[0].Field != "lines[0].physical_qty" {
		t.Fatalf("details: %+v", ae.Details)
	}
	if got := e.remaining(ba); got != "5.000" {
		t.Fatalf("finalisasi gagal mengubah stok: %s", got)
	}
	if g := decode[api.Opname](t, e.expect("GET", "/opnames/"+o.ID.String(), admin, nil, 200)); g.Status != "draft" {
		t.Fatalf("status = %s", g.Status)
	}
	// hitung ulang (id baris sama): stok sistem sekarang 5, hasil hitung 3 -> -2
	cur := decode[api.Opname](t, e.expect("GET", "/opnames/"+o.ID.String(), admin, nil, 200)).Lines[0]
	e.expect("PUT", "/opnames/"+o.ID.String()+"/lines", admin,
		api.OpnameLinesRequest{Lines: []api.OpnameLineInput{{ID: cur.ID, ItemID: a, PhysicalQty: api.Qty{Decimal: dec("3")}}}}, 200)
	e.finalize(admin, o)
	if got := e.remaining(ba); got != "3.000" {
		t.Fatalf("sisa batch = %s, harap 3.000", got)
	}
	e.checkInvariants()
}

func TestOpnameBatchLevel(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	admin := e.token("admin")
	pcs := e.mkUnit(admin, "PCS")
	a := e.stockItem(admin, "A", pcs, "9")
	b1 := e.addBatch(a, "5", "4", time.Now().Add(-72*time.Hour))
	b2 := e.addBatch(a, "5", "6", time.Now().Add(-48*time.Hour))
	o := e.newOpname(admin)
	path := "/opnames/" + o.ID.String() + "/lines"
	got := e.putCounts(admin, o, cnt{item: a, batch: &b2, qty: "3"}) // batch kedua: 5 -> 3
	l := got.Lines[0]
	if l.SystemQty.StringFixed(3) != "5.000" || l.DiffQty.StringFixed(3) != "-2.000" || l.DiffValue.StringFixed(2) != "-12.00" {
		t.Fatalf("baris batch: %+v", l)
	}
	// tidak boleh dicampur dengan hitung per barang
	ae := e.expectError("PUT", path, admin, e.countBody(cnt{item: a, qty: "7"}), 400, api.CodeValidationFailed)
	if len(ae.Details) == 0 || ae.Details[0].Issue != "mixed_scope" {
		t.Fatalf("details: %+v", ae.Details)
	}
	e.putCounts(admin, o, cnt{item: a, batch: &b1, qty: "5"})
	e.finalize(admin, o)
	if e.remaining(b1) != "5.000" || e.remaining(b2) != "3.000" {
		t.Fatalf("sisa b1 %s, b2 %s", e.remaining(b1), e.remaining(b2))
	}
	var cost string
	e.scalar(&cost, `SELECT unit_cost::text FROM stock_movements WHERE batch_id = $1 AND type = 'opname_out'`, b2)
	if cost != "6.0000" {
		t.Fatalf("biaya mutasi = %s", cost)
	}
	e.checkInvariants()
}

// Finalisasi opname dan penjualan barang yang sama berjalan serentak (urutan barang berbeda): tidak ada 5xx,
// batch tidak minus, dan saldo sesuai urutan yang menang.
func TestOpnameFinalizeRacingSale(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	admin := e.token("admin")
	k1 := e.mkDevice("K1")
	pcs := e.mkUnit(admin, "PCS")
	const n = 5
	for round := 0; round < 15; round++ {
		items := make([]uuid.UUID, n)
		cs := make([]cnt, n)
		for i := range items {
			items[i] = e.stockItem(admin, fmt.Sprintf("O%02d%d", round, i), pcs, "5")
			e.addBatch(items[i], "10", "5", time.Now().Add(-48*time.Hour))
			cs[n-1-i] = cnt{item: items[i], qty: "8"} // -2 tiap barang
		}
		o := e.newOpname(admin)
		e.putCounts(admin, o, cs...)
		time.Sleep(2 * time.Millisecond)
		sl := make([]lineSpec, n)
		for i := range sl {
			sl[i] = ln(items[n-1-i], pcs, "3", "100")
		}
		sale := e.saleReq(&k1, sl...)
		gate := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-gate
			if st, _, err := e.tryJSON("POST", "/opnames/"+o.ID.String()+"/finalize", admin, nil); err != nil || st != 200 {
				t.Errorf("putaran %d finalisasi: %d %v", round, st, err)
			}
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
		for _, it := range items {
			var bal string
			e.scalar(&bal, `SELECT qty::text FROM v_stock_balance WHERE item_id = $1`, it)
			if bal != "5.000" { // 10 - 2 - 3, apa pun urutannya
				t.Fatalf("putaran %d: saldo %s, harap 5.000", round, bal)
			}
		}
	}
	e.checkInvariants()
}
