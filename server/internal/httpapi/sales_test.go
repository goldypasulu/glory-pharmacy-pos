package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"glorypos/shared/api"
	shmoney "glorypos/shared/money"
)

func ctxBG() context.Context { return context.Background() }

func dec(s string) decimal.Decimal { return decimal.RequireFromString(s) }

// ---- fixture ----

type lineSpec struct {
	item, unit uuid.UUID
	qty, price string
	conv       string // default "1"
}

func ln(item, unit uuid.UUID, qty, price string) lineSpec {
	return lineSpec{item: item, unit: unit, qty: qty, price: price}
}

// saleReq membangun permintaan POST /sales yang sah: hitungan benar, dibayar tunai pas.
func (e *authEnv) saleReq(device *uuid.UUID, lines ...lineSpec) api.SaleCreateRequest {
	r := api.SaleCreateRequest{ID: uuid.Must(uuid.NewV7()), OutletID: e.outlet, DeviceID: device, Type: "pos",
		OccurredAt: time.Now().UTC().Truncate(time.Microsecond)}
	sum := decimal.Zero
	for _, l := range lines {
		conv := dec("1")
		if l.conv != "" {
			conv = dec(l.conv)
		}
		q, p := dec(l.qty), dec(l.price)
		total := shmoney.Line(p, q)
		r.Lines = append(r.Lines, api.SaleLineInput{ItemID: l.item, UnitID: l.unit, Qty: api.Qty{Decimal: q},
			Conversion: api.Qty{Decimal: conv}, QtyBase: api.Qty{Decimal: q.Mul(conv)}, Price: api.Money{Decimal: p},
			Total: api.Money{Decimal: total}})
		sum = sum.Add(total)
	}
	e.settle(&r, sum)
	return r
}

// settle mengisi total dan satu pembayaran tunai pas.
func (e *authEnv) settle(r *api.SaleCreateRequest, sum decimal.Decimal) {
	r.Subtotal, r.Total, r.CashTendered = api.Money{Decimal: sum}, api.Money{Decimal: sum}, api.Money{Decimal: sum}
	r.ChangeAmount, r.CreditAmount = api.Money{}, api.Money{}
	r.Payments = []api.SalePaymentInput{{Method: "cash", Amount: api.Money{Decimal: sum}}}
}

func (e *authEnv) mkDevice(code string) uuid.UUID {
	e.t.Helper()
	id := uuid.Must(uuid.NewV7())
	e.exec(`INSERT INTO devices (id, outlet_id, code, name) VALUES ($1, $2, $3, $4)`, id, e.outlet, code, "Kasir "+code)
	return id
}

// stockItem membuat barang stock lewat API dengan last_cost tertentu (biaya sementara defisit).
func (e *authEnv) stockItem(tok, code string, base uuid.UUID, lastCost string) uuid.UUID {
	e.t.Helper()
	it := e.mkItem(tok, code, "Barang "+code, base, nil)
	e.exec(`UPDATE items SET last_cost = $2 WHERE id = $1`, it.ID, lastCost)
	return it.ID
}

// addBatch menyisipkan batch beserta mutasi 'opening' yang sepadan (invarian: qty_remaining = jumlah mutasi).
func (e *authEnv) addBatch(item uuid.UUID, qty, cost string, receivedAt time.Time) uuid.UUID {
	e.t.Helper()
	id := uuid.Must(uuid.NewV7())
	e.exec(`INSERT INTO stock_batches (id, outlet_id, item_id, source, received_at, unit_cost, qty_in, qty_remaining)
	        VALUES ($1, $2, $3, 'opening', $4, $5, $6, $6)`, id, e.outlet, item, receivedAt, cost, qty)
	e.exec(`INSERT INTO stock_movements (id, outlet_id, item_id, batch_id, type, qty_base, unit_cost, occurred_at)
	        VALUES ($1, $2, $3, $4, 'opening', $5, $6, $7)`, uuid.Must(uuid.NewV7()), e.outlet, item, id, qty, cost, receivedAt)
	return id
}

func (e *authEnv) remaining(batch uuid.UUID) string {
	e.t.Helper()
	var s string
	e.scalar(&s, `SELECT qty_remaining::text FROM stock_batches WHERE id = $1`, batch)
	return s
}

// checkInvariants memeriksa invarian stok (dipanggil setelah setiap skenario):
// batch tidak minus, qty_remaining = jumlah mutasinya, v_stock_balance = jumlah semua mutasi,
// dan sales.cogs_total = jumlah cogs barisnya.
func (e *authEnv) checkInvariants() {
	e.t.Helper()
	if n := e.count(`SELECT count(*) FROM stock_batches WHERE qty_remaining < 0`); n != 0 {
		e.t.Errorf("%d batch minus", n)
	}
	if n := e.count(`SELECT count(*) FROM stock_batches b WHERE b.qty_remaining <>
	    coalesce((SELECT sum(m.qty_base) FROM stock_movements m WHERE m.batch_id = b.id AND m.deleted_at IS NULL), 0)`); n != 0 {
		e.t.Errorf("%d batch dengan qty_remaining <> jumlah mutasinya", n)
	}
	if n := e.count(`SELECT count(*) FROM (
	      SELECT outlet_id, item_id, sum(qty_base) AS q FROM stock_movements WHERE deleted_at IS NULL GROUP BY 1, 2) m
	    FULL JOIN v_stock_balance sb USING (outlet_id, item_id)
	    WHERE coalesce(m.q, 0) <> coalesce(sb.qty, 0)`); n != 0 {
		e.t.Errorf("%d barang v_stock_balance <> jumlah mutasi", n)
	}
	if n := e.count(`SELECT count(*) FROM sales s WHERE s.cogs_total <>
	    coalesce((SELECT sum(l.cogs) FROM sale_lines l WHERE l.sale_id = s.id), 0)`); n != 0 {
		e.t.Errorf("%d nota dengan cogs_total <> jumlah cogs baris", n)
	}
	if n := e.count(`SELECT count(*) FROM stock_movements WHERE batch_id IS NULL AND qty_base > 0 AND deleted_at IS NULL`); n != 0 {
		e.t.Errorf("%d mutasi masuk tanpa batch (retur tanpa batch tidak boleh ada)", n)
	}
}

// tryJSON aman dipanggil dari goroutine (tidak memanggil t.Fatal).
func (e *authEnv) tryJSON(method, path, tok string, body any) (int, []byte, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequest(method, e.srv.URL+"/api/v1"+path, bytes.NewReader(b))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	return resp.StatusCode, out, err
}

func (e *authEnv) tryPost(tok string, body any) (int, []byte, error) {
	return e.tryJSON("POST", "/sales", tok, body)
}

func (e *authEnv) postSale(tok string, r api.SaleCreateRequest) api.Sale {
	e.t.Helper()
	return decode[api.Sale](e.t, e.expect("POST", "/sales", tok, r, 201))
}

func today(tz string) time.Time {
	loc, _ := time.LoadLocation(tz)
	return time.Now().In(loc)
}

// ---- posting dan HPP ----

func TestSalePostCOGS(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	tok := e.token("cashier")
	admin := e.token("admin")
	k1 := e.mkDevice("K1")
	pcs, box := e.mkUnit(admin, "PCS"), e.mkUnit(admin, "BOX")
	a := e.stockItem(admin, "A", pcs, "90")
	e.putUnits(admin, a, api.ItemUnitInput{UnitID: pcs, Conversion: qty("1"), IsBase: true}, api.ItemUnitInput{UnitID: box, Conversion: qty("10")})
	t0 := time.Now().Add(-48 * time.Hour)
	b1 := e.addBatch(a, "10", "100", t0)
	b2 := e.addBatch(a, "10", "120", t0.Add(time.Hour))

	// 15 PCS lintas dua batch: HPP = 10 x 100 + 5 x 120 = 1600.00 (hitungan manual dari fixture).
	s := e.postSale(tok, e.saleReq(&k1, ln(a, pcs, "15", "200")))
	yymm := today("Asia/Jakarta").Format("0601")
	if s.Number != "UTM-K1-"+yymm+"-00001" {
		t.Fatalf("nomor = %q, harap UTM-K1-%s-00001", s.Number, yymm)
	}
	if s.CogsTotal.StringFixed(2) != "1600.00" || s.Lines[0].Cogs.StringFixed(2) != "1600.00" || s.Lines[0].CogsProvisional {
		t.Fatalf("HPP salah: %+v", s)
	}
	if s.Status != "posted" || s.PaymentStatus != "paid" || s.Type != "pos" || s.CashierID == nil || *s.CashierID != e.ids["cashier"] ||
		s.Total.StringFixed(2) != "3000.00" || len(s.Payments) != 1 || s.Lines[0].LineNo != 1 {
		t.Fatalf("nota salah: %+v", s)
	}
	if e.remaining(b1) != "0.000" || e.remaining(b2) != "5.000" {
		t.Fatalf("sisa batch %s / %s, harap 0.000 / 5.000", e.remaining(b1), e.remaining(b2))
	}
	var movs int
	e.scalar(&movs, `SELECT count(*) FROM stock_movements WHERE type = 'sale' AND ref_table = 'sales' AND ref_id = $1 AND ref_line_id = $2
	                 AND batch_id IS NOT NULL AND qty_base < 0 AND device_id = $3 AND created_by = $4`, s.ID, s.Lines[0].ID, k1, e.ids["cashier"])
	if movs != 2 {
		t.Fatalf("mutasi jual = %d, harap 2 (satu per batch)", movs)
	}
	e.checkInvariants()

	// Satuan BOX (conversion 10): 5 BOX = 50 qty_base tetapi stok hanya 5 -> 5 dari batch, 45 defisit pada last_cost 90.
	s2 := e.postSale(tok, e.saleReq(&k1, lineSpec{item: a, unit: box, qty: "5", price: "1800", conv: "10"}))
	if s2.Number != "UTM-K1-"+yymm+"-00002" {
		t.Fatalf("nomor kedua = %q", s2.Number)
	}
	if s2.Lines[0].QtyBase.StringFixed(3) != "50.000" || !s2.Lines[0].CogsProvisional ||
		s2.Lines[0].Cogs.StringFixed(2) != "4650.00" { // 5 x 120 + 45 x 90
		t.Fatalf("defisit: %+v", s2.Lines[0])
	}
	var defQty, defCost string
	e.scalar(&defQty, `SELECT (-qty_base)::text FROM stock_movements WHERE ref_line_id = $1 AND batch_id IS NULL AND type = 'sale'`, s2.Lines[0].ID)
	e.scalar(&defCost, `SELECT unit_cost::text FROM stock_movements WHERE ref_line_id = $1 AND batch_id IS NULL AND type = 'sale'`, s2.Lines[0].ID)
	if defQty != "45.000" || defCost != "90.0000" { // biaya sementara = last_cost, bukan 0
		t.Fatalf("mutasi defisit: qty %s cost %s", defQty, defCost)
	}
	e.checkInvariants()
}

func TestSaleNonStockItemsHaveNoMovements(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	admin := e.token("admin")
	pcs := e.mkUnit(admin, "PCS")
	jasa := e.mkItem(admin, "JASA", "Jasa racik", pcs, func(r *api.ItemCreateRequest) { r.Kind = sp("service") })
	s := e.postSale(admin, e.saleReq(nil, ln(jasa.ID, pcs, "1", "5000")))
	if s.CogsTotal.StringFixed(2) != "0.00" || s.Lines[0].CogsProvisional {
		t.Fatalf("jasa: %+v", s)
	}
	if n := e.count(`SELECT count(*) FROM stock_movements WHERE ref_id = $1`, s.ID); n != 0 {
		t.Fatalf("jasa tidak boleh membuat mutasi stok: %d", n)
	}
	if !strings.HasPrefix(s.Number, "UTM-W-") { // tanpa stasiun = W
		t.Fatalf("nomor tanpa stasiun = %q", s.Number)
	}
	e.checkInvariants()
}

func TestSaleIdempotency(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	tok := e.token("cashier")
	admin := e.token("admin")
	k1 := e.mkDevice("K1")
	pcs := e.mkUnit(admin, "PCS")
	a := e.stockItem(admin, "A", pcs, "90")
	b := e.addBatch(a, "10", "100", time.Now().Add(-time.Hour))

	req := e.saleReq(&k1, ln(a, pcs, "3", "200"))
	first := e.postSale(tok, req)

	// POST ulang yang sama persis (klik ganda / jaringan putus): 200, nota yang sama, stok terpotong sekali.
	var again api.Sale
	for i := 0; i < 3; i++ {
		again = decode[api.Sale](t, e.expect("POST", "/sales", tok, req, 200))
		if again.ID != first.ID || again.Number != first.Number || again.CogsTotal.String() != first.CogsTotal.String() {
			t.Fatalf("ulang #%d: %+v", i, again)
		}
	}
	if n := e.count(`SELECT count(*) FROM sales WHERE id = $1`, req.ID); n != 1 {
		t.Fatalf("nota = %d", n)
	}
	if e.remaining(b) != "7.000" {
		t.Fatalf("stok terpotong lebih dari sekali: %s", e.remaining(b))
	}
	// nomor tidak terpakai oleh percobaan ulang: nota berikutnya = 00002
	next := e.postSale(tok, e.saleReq(&k1, ln(a, pcs, "1", "200")))
	if !strings.HasSuffix(next.Number, "-00002") {
		t.Fatalf("nomor berikutnya = %q", next.Number)
	}

	// id sama tetapi isi berbeda (harga lain, hitungan tetap sah) = 409 conflict.
	other := e.saleReq(&k1, ln(a, pcs, "3", "250"))
	other.ID = req.ID
	ae := e.expectError("POST", "/sales", tok, other, 409, api.CodeConflict)
	if ae.Details[0].Field != "id" {
		t.Fatalf("detail = %+v", ae.Details)
	}
	if e.remaining(b) != "6.000" { // 10 - 3 - 1
		t.Fatalf("stok = %s", e.remaining(b))
	}

	// permintaan ulang bersamaan (dua klik hampir serentak) juga hanya membuat satu nota
	req2 := e.saleReq(&k1, ln(a, pcs, "1", "200"))
	var wg sync.WaitGroup
	statuses := make([]int, 6)
	for i := range statuses {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, _, err := e.tryPost(tok, req2)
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
			t.Errorf("status %d, harap 201 atau 200", st)
		}
	}
	if created != 1 || e.count(`SELECT count(*) FROM sales WHERE id = $1`, req2.ID) != 1 {
		t.Fatalf("dibuat %d kali: %v", created, statuses)
	}
	if e.remaining(b) != "5.000" {
		t.Fatalf("stok = %s, harap 5.000", e.remaining(b))
	}
	e.checkInvariants()
}

func TestSaleNumbering(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	admin := e.token("admin")
	k1, k2 := e.mkDevice("K1"), e.mkDevice("K2")
	pcs := e.mkUnit(admin, "PCS")
	svc := e.mkItem(admin, "JASA", "Jasa", pcs, func(r *api.ItemCreateRequest) { r.Kind = sp("service") }).ID

	// 20 posting bersamaan di satu stasiun: nomor 1..20, tanpa lompat dan tanpa ganda.
	const n = 20
	var wg sync.WaitGroup
	numbers := make([]string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, out, err := e.tryPost(admin, e.saleReq(&k1, ln(svc, pcs, "1", "1000")))
			if err != nil || st != 201 {
				t.Errorf("post #%d: status %d err %v: %s", i, st, err, out)
				return
			}
			var s api.Sale
			if err := json.Unmarshal(out, &s); err != nil {
				t.Errorf("decode: %v", err)
				return
			}
			numbers[i] = s.Number
		}()
	}
	wg.Wait()
	yymm := today("Asia/Jakarta").Format("0601")
	sort.Strings(numbers)
	for i, num := range numbers {
		if want := fmt.Sprintf("UTM-K1-%s-%05d", yymm, i+1); num != want {
			t.Fatalf("nomor[%d] = %q, harap %q (semua: %v)", i, num, want, numbers)
		}
	}
	// stasiun lain dan tanpa stasiun punya urutan sendiri
	if s := e.postSale(admin, e.saleReq(&k2, ln(svc, pcs, "1", "1000"))); s.Number != "UTM-K2-"+yymm+"-00001" {
		t.Fatalf("K2 = %q", s.Number)
	}
	if s := e.postSale(admin, e.saleReq(nil, ln(svc, pcs, "1", "1000"))); s.Number != "UTM-W-"+yymm+"-00001" {
		t.Fatalf("W = %q", s.Number)
	}

	// Periode YYMM dihitung dengan zona waktu outlet, bukan UTC: 30 Nov 20:00 UTC = 1 Des 03:00 WIB.
	// Memakai stasiun K3 dan tahun 2025 agar tidak bergantung pada tanggal hari ini.
	k3 := e.mkDevice("K3")
	r := e.saleReq(&k3, ln(svc, pcs, "1", "1000"))
	r.OccurredAt = time.Date(2025, 11, 30, 20, 0, 0, 0, time.UTC)
	if s := e.postSale(admin, r); s.Number != "UTM-K3-2512-00001" {
		t.Fatalf("batas bulan WIB = %q, harap UTM-K3-2512-00001", s.Number)
	}
	r2 := e.saleReq(&k3, ln(svc, pcs, "1", "1000"))
	r2.OccurredAt = time.Date(2025, 11, 30, 16, 59, 0, 0, time.UTC) // 30 Nov 23:59 WIB
	if s := e.postSale(admin, r2); s.Number != "UTM-K3-2511-00001" {
		t.Fatalf("akhir bulan WIB = %q, harap UTM-K3-2511-00001", s.Number)
	}
	// gagal validasi tidak menghabiskan nomor
	bad := e.saleReq(&k2, ln(svc, pcs, "1", "1000"))
	bad.Total = api.Money{Decimal: dec("1")}
	e.expectError("POST", "/sales", admin, bad, 400, api.CodeValidationFailed)
	if s := e.postSale(admin, e.saleReq(&k2, ln(svc, pcs, "1", "1000"))); !strings.HasSuffix(s.Number, "-00002") {
		t.Fatalf("nomor setelah gagal = %q", s.Number)
	}
	// nomor dari klien diabaikan
	raw := e.saleReq(&k2, ln(svc, pcs, "1", "1000"))
	body, _ := json.Marshal(raw)
	var m map[string]any
	_ = json.Unmarshal(body, &m)
	m["number"] = "AKAL-AKALAN-1"
	if s := decode[api.Sale](t, e.expect("POST", "/sales", admin, m, 201)); strings.Contains(s.Number, "AKAL") {
		t.Fatalf("nomor dari klien dipakai: %q", s.Number)
	}
}

// 50 putaran: dua goroutine menjual unit terakhir barang yang sama. Tepat satu mendapat batch, satunya
// menjadi defisit; tidak ada batch minus, tidak ada deadlock atau error.
func TestConcurrentSellLastUnit(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	admin := e.token("admin")
	k1, k2 := e.mkDevice("K1"), e.mkDevice("K2")
	pcs := e.mkUnit(admin, "PCS")

	for round := 0; round < 50; round++ {
		item := e.stockItem(admin, fmt.Sprintf("LAST%02d", round), pcs, "70")
		batch := e.addBatch(item, "1", "50", time.Now().Add(-time.Hour))
		var wg sync.WaitGroup
		results := make([]api.Sale, 2)
		for i, dev := range []uuid.UUID{k1, k2} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				st, out, err := e.tryPost(admin, e.saleReq(&dev, ln(item, pcs, "1", "100")))
				if err != nil || st != 201 {
					t.Errorf("putaran %d: status %d err %v: %s", round, st, err, out)
					return
				}
				_ = json.Unmarshal(out, &results[i])
			}()
		}
		wg.Wait()
		if t.Failed() {
			return
		}
		if e.remaining(batch) != "0.000" {
			t.Fatalf("putaran %d: sisa batch %s", round, e.remaining(batch))
		}
		if n := e.count(`SELECT count(*) FROM stock_movements WHERE item_id = $1 AND batch_id IS NULL AND type = 'sale' AND qty_base = -1`, item); n != 1 {
			t.Fatalf("putaran %d: defisit = %d, harap tepat 1", round, n)
		}
		prov := 0
		costs := []string{results[0].CogsTotal.StringFixed(2), results[1].CogsTotal.StringFixed(2)}
		sort.Strings(costs)
		for _, r := range results {
			if r.Lines[0].CogsProvisional {
				prov++
			}
		}
		if prov != 1 || costs[0] != "50.00" || costs[1] != "70.00" { // satu pakai batch (50), satu biaya sementara (last_cost 70)
			t.Fatalf("putaran %d: HPP %v, sementara %d", round, costs, prov)
		}
	}
	e.checkInvariants()
}

// Dua nota berisi barang yang sama dengan urutan berlawanan (A..F dan F..A) diposting serentak, berulang kali
// (stasiun berbeda agar tidak antre di nomor). Kunci diambil urut item_id, jadi tidak ada deadlock.
// Enam barang dan gerbang start memperlebar jendela tabrakan; tanpa pengurutan tes ini gagal (lihat riwayat task 1.5).
func TestConcurrentLockOrdering(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	admin := e.token("admin")
	k1, k2 := e.mkDevice("K1"), e.mkDevice("K2")
	pcs := e.mkUnit(admin, "PCS")
	const nItems, rounds = 6, 40
	var forward []lineSpec
	for i := 0; i < nItems; i++ {
		it := e.stockItem(admin, fmt.Sprintf("ITEM%d", i), pcs, "10")
		e.addBatch(it, "1000", "10", time.Now().Add(-time.Hour))
		forward = append(forward, ln(it, pcs, "1", "100"))
	}
	backward := make([]lineSpec, nItems)
	for i, l := range forward {
		backward[nItems-1-i] = l
	}

	for r := 0; r < rounds; r++ {
		gate := make(chan struct{})
		var wg sync.WaitGroup
		for i, spec := range []struct {
			dev   uuid.UUID
			lines []lineSpec
		}{{k1, forward}, {k2, backward}} {
			body := e.saleReq(&spec.dev, spec.lines...)
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-gate
				st, out, err := e.tryPost(admin, body)
				if err != nil || st != 201 {
					t.Errorf("putaran %d/%d: status %d err %v: %s", r, i, st, err, out)
				}
			}()
		}
		close(gate)
		wg.Wait()
		if t.Failed() {
			return
		}
	}
	var minRemaining string
	e.scalar(&minRemaining, `SELECT min(s)::text FROM (SELECT sum(qty_remaining) s FROM stock_batches GROUP BY item_id) x`)
	if want := fmt.Sprintf("%d.000", 1000-2*rounds); minRemaining != want {
		t.Fatalf("sisa stok = %s, harap %s", minRemaining, want)
	}
	e.checkInvariants()
}

// ---- validasi ----

func TestSaleValidation(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	tok := e.token("cashier")
	admin := e.token("admin")
	k1 := e.mkDevice("K1")
	pcs, box := e.mkUnit(admin, "PCS"), e.mkUnit(admin, "BOX")
	a := e.stockItem(admin, "A", pcs, "90")
	e.putUnits(admin, a, api.ItemUnitInput{UnitID: pcs, Conversion: qty("1"), IsBase: true}, api.ItemUnitInput{UnitID: box, Conversion: qty("10")})
	e.addBatch(a, "100", "100", time.Now().Add(-time.Hour))
	psiko := e.mkItem(admin, "PSIKO", "Psikotropika", pcs, func(r *api.ItemCreateRequest) {
		r.DrugClass = sp("psikotropika")
		r.RequiresPrescription = func() *bool { v := true; return &v }()
	}).ID
	bebas := e.mkItem(admin, "BEBAS", "Bebas", pcs, func(r *api.ItemCreateRequest) { r.DrugClass = sp("bebas") }).ID
	off := e.mkItem(admin, "OFF", "Nonaktif", pcs, nil)
	f := false
	e.expect("PATCH", "/items/"+off.ID.String(), admin, api.ItemPatchRequest{UpdatedAt: &off.UpdatedAt, IsActive: &f}, 200)
	unsellable := e.mkItem(admin, "NOSELL", "Tidak dijual", pcs, func(r *api.ItemCreateRequest) { r.IsSellable = &f }).ID
	cust := decode[api.Partner](t, e.expect("POST", "/partners", admin, api.PartnerCreateRequest{Code: "C1", Type: "customer", Name: "Bu Rina"}, 201))
	cb2 := uuid.Must(uuid.NewV7())
	e.exec(`INSERT INTO outlets (id, code, name) VALUES ($1, 'CB2', 'Cabang 2')`, cb2)
	otherDev := uuid.Must(uuid.NewV7())
	e.exec(`INSERT INTO devices (id, outlet_id, code, name) VALUES ($1, $2, 'K9', 'Kasir CB2')`, otherDev, cb2)
	inactiveDev := e.mkDevice("K8")
	e.exec(`UPDATE devices SET is_active = false WHERE id = $1`, inactiveDev)

	good := func() api.SaleCreateRequest { return e.saleReq(&k1, ln(a, pcs, "2", "1500")) }
	type tc struct {
		name         string
		mod          func(*api.SaleCreateRequest)
		field, issue string
	}
	cases := []tc{
		{"subtotal salah", func(r *api.SaleCreateRequest) { r.Subtotal = money("1") }, "subtotal", "sum_mismatch"},
		{"total salah", func(r *api.SaleCreateRequest) { r.Total = money("1") }, "total", "sum_mismatch"},
		{"pembayaran tidak cocok", func(r *api.SaleCreateRequest) { r.Payments[0].Amount = money("100") }, "payments", "sum_mismatch"},
		{"tunai tidak cocok dengan diterima - kembali", func(r *api.SaleCreateRequest) { r.CashTendered = money("5000") }, "cash_tendered", "cash_mismatch"},
		{"total baris salah", func(r *api.SaleCreateRequest) { r.Lines[0].Total = money("1") }, "lines[0].total", "total_mismatch"},
		{"qty_base salah", func(r *api.SaleCreateRequest) { r.Lines[0].QtyBase = qty("5") }, "lines[0].qty_base", "qty_base_mismatch"},
		{"konversi tidak sama dengan satuan barang", func(r *api.SaleCreateRequest) {
			r.Lines[0].UnitID = box
			r.Lines[0].Conversion = qty("5")
			r.Lines[0].QtyBase = qty("10")
		}, "lines[0].conversion", "conversion_mismatch"},
		{"satuan bukan milik barang", func(r *api.SaleCreateRequest) { r.Lines[0].UnitID = uuid.New() }, "lines[0].unit_id", "not_item_unit"},
		{"qty nol", func(r *api.SaleCreateRequest) { r.Lines[0].Qty = qty("0"); r.Lines[0].QtyBase = qty("0") }, "lines[0].qty", "not_positive"},
		{"barang tidak ada", func(r *api.SaleCreateRequest) { r.Lines[0].ItemID = uuid.New() }, "lines[0].item_id", "not_found"},
		{"barang nonaktif", func(r *api.SaleCreateRequest) { r.Lines[0].ItemID = off.ID }, "lines[0].item_id", "not_sellable"},
		{"barang tidak dijual", func(r *api.SaleCreateRequest) { r.Lines[0].ItemID = unsellable }, "lines[0].item_id", "not_sellable"},
		{"tanpa baris", func(r *api.SaleCreateRequest) { r.Lines = nil }, "lines", "required"},
		{"tipe asing", func(r *api.SaleCreateRequest) { r.Type = "hibah" }, "type", "invalid_value"},
		{"metode bayar asing", func(r *api.SaleCreateRequest) { r.Payments[0].Method = "barter" }, "payments[0].method", "invalid_value"},
		{"id kosong", func(r *api.SaleCreateRequest) { r.ID = uuid.Nil }, "id", "required"},
		{"ref_sale_id pada bukan retur", func(r *api.SaleCreateRequest) { id := uuid.New(); r.RefSaleID = &id }, "ref_sale_id", "not_allowed"},
		{"kredit tanpa pelanggan", func(r *api.SaleCreateRequest) {
			r.Payments = []api.SalePaymentInput{{Method: "credit", Amount: r.Total}}
			r.CashTendered = money("0")
			r.CreditAmount = r.Total
			due := "2027-01-31"
			r.DueDate = &due
		}, "customer_id", "required_for_credit"},
		{"kredit tanpa jatuh tempo", func(r *api.SaleCreateRequest) {
			r.Payments = []api.SalePaymentInput{{Method: "credit", Amount: r.Total}}
			r.CashTendered = money("0")
			r.CreditAmount = r.Total
			r.CustomerID = &cust.ID
		}, "due_date", "required_for_credit"},
		{"credit_amount tidak sama dengan pembayaran kredit", func(r *api.SaleCreateRequest) { r.CreditAmount = money("100") }, "credit_amount", "sum_mismatch"},
		{"stasiun milik outlet lain", func(r *api.SaleCreateRequest) { r.DeviceID = &otherDev }, "device_id", "not_found"},
		{"stasiun nonaktif", func(r *api.SaleCreateRequest) { r.DeviceID = &inactiveDev }, "device_id", "inactive"},
		{"waktu di masa depan", func(r *api.SaleCreateRequest) { r.OccurredAt = time.Now().Add(72 * time.Hour) }, "occurred_at", "too_far_future"},
		{"retur tanpa ref_sale_id", func(r *api.SaleCreateRequest) { r.Type = "return" }, "ref_sale_id", "required"},
		{"pelanggan tidak ada", func(r *api.SaleCreateRequest) { id := uuid.New(); r.CustomerID = &id }, "customer_id", "not_found"},
		{"shift tidak ada", func(r *api.SaleCreateRequest) { id := uuid.New(); r.ShiftID = &id }, "shift_id", "not_found"},
	}
	for _, c := range cases {
		r := good()
		c.mod(&r)
		ae := e.expectError("POST", "/sales", admin, r, 400, api.CodeValidationFailed)
		found := false
		for _, d := range ae.Details {
			if d.Field == c.field && d.Issue == c.issue {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: harap detail {%s %s}, dapat %+v", c.name, c.field, c.issue, ae.Details)
		}
	}
	if n := e.count(`SELECT count(*) FROM sales`); n != 0 {
		t.Fatalf("validasi gagal tidak boleh menyimpan apa pun: %d nota", n)
	}

	// resep wajib untuk psikotropika/narkotika/OOT yang ditandai wajib resep
	r := e.saleReq(&k1, ln(psiko, pcs, "1", "5000"))
	ae := e.expectError("POST", "/sales", admin, r, 400, api.CodeValidationFailed)
	issues := map[string]string{}
	for _, d := range ae.Details {
		issues[d.Field] = d.Issue
	}
	if issues["prescription_no"] != "required_for_controlled_drug" || issues["patient_name"] != "required_for_controlled_drug" {
		t.Fatalf("resep: %+v", ae.Details)
	}
	r.PrescriptionNo, r.PatientName = sp("RS/2611/001"), sp("Budi")
	if s := e.postSale(admin, r); s.PrescriptionNo == nil || *s.PrescriptionNo != "RS/2611/001" || s.PatientName == nil {
		t.Fatalf("resep tidak tersimpan: %+v", s)
	}
	e.postSale(admin, e.saleReq(&k1, ln(bebas, pcs, "1", "5000"))) // obat bebas tanpa resep tetap boleh

	// angka JSON dan presisi berlebih ditolak
	m := map[string]any{}
	b, _ := json.Marshal(good())
	_ = json.Unmarshal(b, &m)
	m["total"] = 3000
	e.expectError("POST", "/sales", admin, m, 400, api.CodeValidationFailed)
	m["total"] = "3000.005"
	e.expectError("POST", "/sales", admin, m, 400, api.CodeValidationFailed)

	// jalur sah: pembulatan negatif, kembalian, kredit penuh/sebagian
	r = e.saleReq(&k1, ln(a, pcs, "1", "3050"))
	r.Rounding = money("-50")
	r.Total = money("3000")
	r.Payments[0].Amount = money("3000")
	r.CashTendered, r.ChangeAmount = money("5000"), money("2000")
	if s := e.postSale(tok, r); s.Total.StringFixed(2) != "3000.00" || s.Rounding.StringFixed(2) != "-50.00" || s.ChangeAmount.StringFixed(2) != "2000.00" {
		t.Fatalf("pembulatan/kembalian: %+v", s)
	}
	inv := e.saleReq(&k1, ln(a, pcs, "2", "1500"))
	inv.Type, inv.CustomerID = "invoice", &cust.ID
	due := "2027-01-31"
	inv.DueDate = &due
	inv.Payments = []api.SalePaymentInput{{Method: "credit", Amount: inv.Total}}
	inv.CashTendered, inv.CreditAmount = money("0"), inv.Total
	if s := e.postSale(admin, inv); s.PaymentStatus != "unpaid" || s.CreditAmount.StringFixed(2) != "3000.00" || s.DueDate == nil || *s.DueDate != due || s.CreditPaid.StringFixed(2) != "0.00" {
		t.Fatalf("faktur kredit: %+v", s)
	}
	mixed := e.saleReq(&k1, ln(a, pcs, "2", "1500"))
	mixed.Type, mixed.CustomerID, mixed.DueDate = "invoice", &cust.ID, &due
	mixed.Payments = []api.SalePaymentInput{{Method: "cash", Amount: money("1000")}, {Method: "credit", Amount: money("2000")}}
	mixed.CashTendered, mixed.CreditAmount = money("1000"), money("2000")
	if s := e.postSale(admin, mixed); s.PaymentStatus != "partial" {
		t.Fatalf("kredit sebagian: %+v", s)
	}

	// kasir hanya boleh penjualan kasir (pos); faktur dan retur butuh O/A/S/P; outlet harus miliknya
	inv2 := e.saleReq(&k1, ln(a, pcs, "1", "1500"))
	inv2.Type = "invoice"
	e.expectError("POST", "/sales", tok, inv2, 403, api.CodeForbidden)
	foreign := e.saleReq(nil, ln(a, pcs, "1", "1500"))
	foreign.OutletID = cb2
	e.expectError("POST", "/sales", tok, foreign, 403, api.CodeOutletForbidden)
	e.checkInvariants()
}
