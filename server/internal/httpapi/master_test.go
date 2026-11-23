package httpapi

import (
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"glorypos/shared/api"
)

func money(s string) api.Money { return api.Money{Decimal: decimal.RequireFromString(s)} }
func qty(s string) api.Qty     { return api.Qty{Decimal: decimal.RequireFromString(s)} }
func sp(s string) *string      { return &s }

func (e *authEnv) mkUnit(tok, name string) uuid.UUID {
	e.t.Helper()
	return decode[api.Ref](e.t, e.expect("POST", "/units", tok, api.RefCreateRequest{Name: name}, 201)).ID
}

func (e *authEnv) mkItem(tok, code, name string, base uuid.UUID, mod func(*api.ItemCreateRequest)) api.ItemDetail {
	e.t.Helper()
	req := api.ItemCreateRequest{Code: code, Name: name, BaseUnitID: base}
	if mod != nil {
		mod(&req)
	}
	return decode[api.ItemDetail](e.t, e.expect("POST", "/items", tok, req, 201))
}

func (e *authEnv) putUnits(tok string, item uuid.UUID, units ...api.ItemUnitInput) []byte {
	return e.expect("PUT", "/items/"+item.String()+"/units", tok, api.ItemUnitsPutRequest{Units: units}, 200)
}

func detailOf(t *testing.T, b []byte) api.ItemDetail { t.Helper(); return decode[api.ItemDetail](t, b) }

func TestMasterRequiresAuthAndRoles(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	unit := e.mkUnit(e.token("admin"), "PCS")
	itemPath := "/items/" + uuid.NewString()

	for _, p := range []string{"/units", "/item-groups", "/item-categories", "/brands", "/expense-categories",
		"/partners", "/items", "/settings", "/outlets"} {
		e.expectError("GET", p, "", nil, 401, api.CodeUnauthenticated)
	}

	// Baca: semua peran (kecuali /outlets yang hanya owner). Tulis: hanya O, A, P.
	for _, role := range api.Roles {
		tok := e.token(role)
		for _, p := range []string{"/units", "/partners", "/items", "/settings", "/brands"} {
			e.expect("GET", p, tok, nil, 200)
		}
		writer := role == api.RoleOwner || role == api.RoleAdmin || role == api.RolePharmacist
		try := func(method, path string, body any, ok int) {
			t.Helper()
			status, out := e.do(method, path, tok, body)
			want := 403
			if writer {
				want = ok
			}
			if status != want && !(writer && status == 404 || writer && status == 400) {
				t.Errorf("%s %s sebagai %s: status %d, harap %d: %s", method, path, role, status, want, out)
			}
		}
		try("POST", "/units", api.RefCreateRequest{Name: "U-" + role}, 201)
		try("POST", "/partners", api.PartnerCreateRequest{Code: "P-" + role, Type: "supplier", Name: "PBF " + role}, 201)
		try("POST", "/items", api.ItemCreateRequest{Code: "I-" + role, Name: "Barang", BaseUnitID: unit}, 201)
		try("DELETE", itemPath, nil, 204)
		try("PUT", itemPath+"/prices", api.ItemPricesPutRequest{}, 200)

		outlets := 403
		if role == api.RoleOwner {
			outlets = 200
		}
		e.expect("GET", "/outlets", tok, nil, outlets)
		// Pengaturan global: hanya O dan A.
		put := 403
		if role == api.RoleOwner || role == api.RoleAdmin {
			put = 200
		}
		e.expect("PUT", "/settings/tes.role", tok, api.SettingPutRequest{Value: []byte(`1`)}, put)
	}
}

func TestReferenceDataCRUD(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	tok := e.token("pharmacist")
	admin := e.token("admin")

	for _, res := range []string{"units", "item-groups", "item-categories", "brands", "expense-categories"} {
		res := res
		t.Run(res, func(t *testing.T) {
			base := "/" + res
			hasDesc := res != "units" && res != "expense-categories"

			a := decode[api.Ref](t, e.expect("POST", base, tok, api.RefCreateRequest{Name: " Alpha "}, 201))
			if a.Name != "Alpha" || a.Description != nil || a.DeletedAt != nil {
				t.Fatalf("hasil POST salah: %+v", a)
			}
			e.expect("POST", base, tok, api.RefCreateRequest{Name: "Beta"}, 201)

			// conflict: nama sama; id sama.
			ae := e.expectError("POST", base, tok, api.RefCreateRequest{Name: "Alpha"}, 409, api.CodeConflict)
			if ae.Details[0].Field != "name" {
				t.Fatalf("field = %q", ae.Details[0].Field)
			}
			ae = e.expectError("POST", base, tok, api.RefCreateRequest{ID: &a.ID, Name: "Gamma"}, 409, api.CodeConflict)
			if ae.Details[0].Field != "id" {
				t.Fatalf("field = %q", ae.Details[0].Field)
			}
			// validasi
			e.expectError("POST", base, tok, api.RefCreateRequest{Name: "  "}, 400, api.CodeValidationFailed)
			e.expectError("POST", base, tok, api.RefCreateRequest{Name: strings.Repeat("x", 101)}, 400, api.CodeValidationFailed)
			if !hasDesc {
				e.expectError("POST", base, tok, api.RefCreateRequest{Name: "Delta", Description: sp("x")}, 400, api.CodeValidationFailed)
			}

			// PATCH + stale_write
			n := "Alpha 2"
			p := api.RefPatchRequest{UpdatedAt: &a.UpdatedAt, Name: &n}
			if hasDesc {
				p.Description = api.Opt[string]{Set: true, Value: sp("keterangan")}
			}
			upd := decode[api.Ref](t, e.expect("PATCH", base+"/"+a.ID.String(), tok, p, 200))
			if upd.Name != n || !upd.UpdatedAt.After(a.UpdatedAt) || (hasDesc && (upd.Description == nil || *upd.Description != "keterangan")) {
				t.Fatalf("hasil PATCH salah: %+v", upd)
			}
			e.expectError("PATCH", base+"/"+a.ID.String(), tok, p, 409, api.CodeStaleWrite) // updated_at lama
			e.expectError("PATCH", base+"/"+a.ID.String(), tok, api.RefPatchRequest{Name: &n}, 400, api.CodeValidationFailed)
			e.expectError("PATCH", base+"/"+uuid.NewString(), tok, api.RefPatchRequest{UpdatedAt: &a.UpdatedAt, Name: &n}, 404, api.CodeNotFound)
			dup := "Beta"
			e.expectError("PATCH", base+"/"+a.ID.String(), tok, api.RefPatchRequest{UpdatedAt: &upd.UpdatedAt, Name: &dup}, 409, api.CodeConflict)
			if hasDesc { // description:null mengosongkan
				cleared := decode[api.Ref](t, e.expect("PATCH", base+"/"+a.ID.String(), tok,
					api.RefPatchRequest{UpdatedAt: &upd.UpdatedAt, Description: api.Opt[string]{Set: true}}, 200))
				if cleared.Description != nil {
					t.Fatalf("description harus null: %+v", cleared)
				}
				upd = cleared
			}

			// list + get
			list := decode[api.List[api.Ref]](t, e.expect("GET", base, tok, nil, 200))
			if len(list.Data) != 2 || list.Data[0].Name != "Alpha 2" || list.NextCursor != nil {
				t.Fatalf("daftar salah: %+v", list)
			}
			e.expect("GET", base+"/"+a.ID.String(), tok, nil, 200)

			// soft delete, lalu nama yang sama bisa dipakai lagi.
			e.expect("DELETE", base+"/"+a.ID.String(), tok, nil, 204)
			e.expectError("GET", base+"/"+a.ID.String(), tok, nil, 404, api.CodeNotFound)
			e.expectError("DELETE", base+"/"+a.ID.String(), tok, nil, 404, api.CodeNotFound)
			again := decode[api.Ref](t, e.expect("POST", base, tok, api.RefCreateRequest{Name: "Alpha 2"}, 201))
			if again.ID == a.ID {
				t.Fatal("harus baris baru")
			}
			// include_deleted: hanya owner/admin.
			all := decode[api.List[api.Ref]](t, e.expect("GET", base+"?include_deleted=true", admin, nil, 200))
			if len(all.Data) != 3 {
				t.Fatalf("include_deleted = %d baris, harap 3", len(all.Data))
			}
			e.expectError("GET", base+"?include_deleted=true", tok, nil, 403, api.CodeForbidden)
			e.expectError("GET", base+"?limit=0", tok, nil, 400, api.CodeValidationFailed)
			e.expectError("GET", base+"?cursor=@@", tok, nil, 400, api.CodeValidationFailed)
		})
	}
}

func TestReferenceDataInUseAndPaging(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	tok := e.token("admin")
	unit := e.mkUnit(tok, "PCS")
	group := decode[api.Ref](t, e.expect("POST", "/item-groups", tok, api.RefCreateRequest{Name: "TABLET"}, 201))
	e.mkItem(tok, "PCT", "Paracetamol", unit, func(r *api.ItemCreateRequest) { r.GroupID = &group.ID })

	ae := e.expectError("DELETE", "/units/"+unit.String(), tok, nil, 422, api.CodeBusinessRule)
	if ae.Details[0].Issue != "in_use" {
		t.Fatalf("issue = %q", ae.Details[0].Issue)
	}
	e.expectError("DELETE", "/item-groups/"+group.ID.String(), tok, nil, 422, api.CodeBusinessRule)
	// satuan yang tidak terpakai bisa dihapus
	spare := e.mkUnit(tok, "SPARE")
	e.expect("DELETE", "/units/"+spare.String(), tok, nil, 204)

	// paging keyset dan pencarian (karakter LIKE di-escape)
	for i := 0; i < 5; i++ {
		e.expect("POST", "/brands", tok, api.RefCreateRequest{Name: fmt.Sprintf("Merek %d", i)}, 201)
	}
	e.expect("POST", "/brands", tok, api.RefCreateRequest{Name: "Diskon 50%"}, 201)
	seen := map[uuid.UUID]bool{}
	cursor := ""
	for page := 0; page < 10; page++ {
		l := decode[api.List[api.Ref]](t, e.expect("GET", "/brands?limit=2&cursor="+cursor, tok, nil, 200))
		for _, b := range l.Data {
			if seen[b.ID] {
				t.Fatalf("%s muncul dua kali", b.Name)
			}
			seen[b.ID] = true
		}
		if l.NextCursor == nil {
			break
		}
		cursor = *l.NextCursor
	}
	if len(seen) != 6 {
		t.Fatalf("paging melihat %d baris, harap 6", len(seen))
	}
	found := decode[api.List[api.Ref]](t, e.expect("GET", "/brands?q="+url.QueryEscape("50%"), tok, nil, 200))
	if len(found.Data) != 1 || found.Data[0].Name != "Diskon 50%" {
		t.Fatalf("q=50%% harus literal: %+v", found.Data)
	}
	found = decode[api.List[api.Ref]](t, e.expect("GET", "/brands?q="+url.QueryEscape("%"), tok, nil, 200))
	if len(found.Data) != 1 {
		t.Fatalf("q=%% harus mencari karakter %%, bukan semua baris: %d", len(found.Data))
	}
}

func TestOutlets(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	owner := e.token("owner")

	o := decode[api.Outlet](t, e.expect("POST", "/outlets", owner, api.OutletCreateRequest{Code: "cb2", Name: "Cabang 2", Phone: sp("0331")}, 201))
	if o.Code != "CB2" || o.Timezone != "Asia/Jakarta" || !o.IsActive || o.Phone == nil {
		t.Fatalf("outlet salah: %+v", o)
	}
	for _, bad := range []string{"A-B", "", "cb 2", strings.Repeat("A", 21)} {
		e.expectError("POST", "/outlets", owner, api.OutletCreateRequest{Code: bad, Name: "X"}, 400, api.CodeValidationFailed)
	}
	e.expectError("POST", "/outlets", owner, api.OutletCreateRequest{Code: "ZZ", Name: "X", Timezone: sp("Bukan/Zona")}, 400, api.CodeValidationFailed)
	ae := e.expectError("POST", "/outlets", owner, api.OutletCreateRequest{Code: "CB2", Name: "Lagi"}, 409, api.CodeConflict)
	if ae.Details[0].Field != "code" {
		t.Fatalf("field = %q", ae.Details[0].Field)
	}

	tz := "Asia/Makassar"
	upd := decode[api.Outlet](t, e.expect("PATCH", "/outlets/"+o.ID.String(), owner,
		api.OutletPatchRequest{UpdatedAt: &o.UpdatedAt, Timezone: &tz, Phone: api.Opt[string]{Set: true}}, 200))
	if upd.Timezone != tz || upd.Phone != nil {
		t.Fatalf("PATCH salah: %+v", upd)
	}
	e.expectError("PATCH", "/outlets/"+o.ID.String(), owner, api.OutletPatchRequest{UpdatedAt: &o.UpdatedAt, Timezone: &tz}, 409, api.CodeStaleWrite)
	bad := "Mars/Olympus"
	e.expectError("PATCH", "/outlets/"+o.ID.String(), owner, api.OutletPatchRequest{UpdatedAt: &upd.UpdatedAt, Timezone: &bad}, 400, api.CodeValidationFailed)
	if n := e.count(`SELECT count(*) FROM audit_logs WHERE action = 'outlet_update' AND entity_id = $1`, o.ID); n != 1 {
		t.Fatalf("audit outlet_update = %d", n)
	}

	list := decode[api.List[api.Outlet]](t, e.expect("GET", "/outlets", owner, nil, 200))
	if len(list.Data) != 2 || list.Data[0].Code != "CB2" || list.Data[1].Code != "UTM" {
		t.Fatalf("daftar outlet: %+v", list.Data)
	}
	e.expect("GET", "/outlets/"+o.ID.String(), owner, nil, 200)
	e.expectError("GET", "/outlets/"+uuid.NewString(), owner, nil, 404, api.CodeNotFound)
}

func TestSettings(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	owner, admin := e.token("owner"), e.token("admin")
	put := func(tok, key string, outlet *uuid.UUID, val string, status int) []byte {
		t.Helper()
		return e.expect("PUT", "/settings/"+key, tok, api.SettingPutRequest{OutletID: outlet, Value: []byte(val)}, status)
	}

	// Dua kali PUT global untuk key yang sama = satu baris (upsert NULLS NOT DISTINCT).
	first := decode[api.Setting](t, put(admin, "low_stock.days", nil, `7`, 200))
	second := decode[api.Setting](t, put(admin, "low_stock.days", nil, `14`, 200))
	if n := e.count(`SELECT count(*) FROM settings WHERE key = 'low_stock.days' AND outlet_id IS NULL AND deleted_at IS NULL`); n != 1 {
		t.Fatalf("baris global = %d, harap 1", n)
	}
	if string(second.Value) != "14" || !second.UpdatedAt.After(first.UpdatedAt) {
		t.Fatalf("nilai tidak diperbarui: %+v", second)
	}

	// Override outlet menimpa global untuk outlet itu saja.
	put(owner, "company", &e.outlet, `{"name":"Glory Utama"}`, 200)
	put(owner, "company", &e.outlet, `{"name":"Glory UTM"}`, 200)
	if n := e.count(`SELECT count(*) FROM settings WHERE key = 'company' AND outlet_id = $1`, e.outlet); n != 1 {
		t.Fatalf("baris override = %d, harap 1", n)
	}
	put(owner, "company", nil, `{"name":"Glory Global"}`, 200)

	byKey := func(l api.List[api.Setting]) map[string]api.Setting {
		m := map[string]api.Setting{}
		for _, s := range l.Data {
			m[s.Key] = s
		}
		return m
	}
	global := byKey(decode[api.List[api.Setting]](t, e.expect("GET", "/settings", admin, nil, 200)))
	if string(global["company"].Value) != `{"name":"Glory Global"}` || global["company"].OutletID != nil {
		t.Fatalf("global: %+v", global["company"])
	}
	merged := byKey(decode[api.List[api.Setting]](t, e.expect("GET", "/settings?outlet_id="+e.outlet.String(), admin, nil, 200)))
	if c := merged["company"]; string(c.Value) != `{"name":"Glory UTM"}` || c.OutletID == nil || *c.OutletID != e.outlet {
		t.Fatalf("override tidak berlaku: %+v", c)
	}
	if string(merged["low_stock.days"].Value) != "14" || len(merged) != 2 {
		t.Fatalf("hasil gabungan: %+v", merged)
	}

	// Kontrol akses dan validasi.
	other := uuid.Must(uuid.NewV7())
	e.exec(`INSERT INTO outlets (id, code, name) VALUES ($1, 'CB2', 'Cabang 2')`, other)
	e.expectError("PUT", "/settings/x", admin, api.SettingPutRequest{OutletID: &other, Value: []byte(`1`)}, 403, api.CodeOutletForbidden)
	e.expectError("GET", "/settings?outlet_id="+other.String(), admin, nil, 403, api.CodeOutletForbidden)
	put(owner, "x", &other, `1`, 200) // owner boleh semua outlet
	missing := uuid.Must(uuid.NewV7())
	ae := e.expectError("PUT", "/settings/x", owner, api.SettingPutRequest{OutletID: &missing, Value: []byte(`1`)}, 400, api.CodeValidationFailed)
	if ae.Details[0].Field != "outlet_id" {
		t.Fatalf("field = %q", ae.Details[0].Field)
	}
	for _, c := range []struct{ key, val string }{{"Bad Key", `1`}, {"ok", `null`}} {
		e.expectError("PUT", "/settings/"+url.PathEscape(c.key), owner, api.SettingPutRequest{Value: []byte(c.val)}, 400, api.CodeValidationFailed)
	}
	e.expectError("PUT", "/settings/ok", owner, map[string]any{}, 400, api.CodeValidationFailed) // value tidak ada
	if n := e.count(`SELECT count(*) FROM audit_logs WHERE action = 'setting_change'`); n < 5 {
		t.Fatalf("audit setting_change = %d", n)
	}
}

func TestPartners(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	tok := e.token("pharmacist")

	pbf := decode[api.Partner](t, e.expect("POST", "/partners", tok, api.PartnerCreateRequest{
		Code: "PBF01", Type: "supplier", Name: "PT Kimia Farma", Phone: sp("0331 111"), PaymentTermDays: func() *int32 { v := int32(30); return &v }(),
		CreditLimit: func() *api.Money { m := money("5000000"); return &m }()}, 201))
	if pbf.CreditLimit.StringFixed(2) != "5000000.00" || pbf.PaymentTermDays != 30 || pbf.IsActive != true {
		t.Fatalf("partner salah: %+v", pbf)
	}
	// Uang di JSON selalu string dengan 2 desimal.
	raw := e.expect("GET", "/partners/"+pbf.ID.String(), tok, nil, 200)
	if !strings.Contains(string(raw), `"credit_limit":"5000000.00"`) {
		t.Fatalf("credit_limit harus string 2 desimal: %s", raw)
	}
	cust := decode[api.Partner](t, e.expect("POST", "/partners", tok, api.PartnerCreateRequest{Code: "C001", Type: "customer", Name: "Bu Rina"}, 201))
	e.expect("POST", "/partners", tok, api.PartnerCreateRequest{Code: "D001", Type: "doctor", Name: "dr. Andi"}, 201)

	// angka JSON untuk uang ditolak; presisi berlebih ditolak
	e.expectError("POST", "/partners", tok, map[string]any{"code": "X", "type": "customer", "name": "X", "credit_limit": 1000}, 400, api.CodeValidationFailed)
	e.expectError("POST", "/partners", tok, map[string]any{"code": "X", "type": "customer", "name": "X", "credit_limit": "10.005"}, 400, api.CodeValidationFailed)
	e.expectError("POST", "/partners", tok, map[string]any{"code": "X", "type": "customer", "name": "X", "credit_limit": "-1.00"}, 400, api.CodeValidationFailed)
	e.expectError("POST", "/partners", tok, api.PartnerCreateRequest{Code: "X", Type: "alien", Name: "X"}, 400, api.CodeValidationFailed)
	ae := e.expectError("POST", "/partners", tok, api.PartnerCreateRequest{Code: "PBF01", Type: "supplier", Name: "Lain"}, 409, api.CodeConflict)
	if ae.Details[0].Field != "code" {
		t.Fatalf("field = %q", ae.Details[0].Field)
	}

	// filter tipe dan pencarian
	sup := decode[api.List[api.Partner]](t, e.expect("GET", "/partners?type=supplier", tok, nil, 200))
	if len(sup.Data) != 1 || sup.Data[0].ID != pbf.ID {
		t.Fatalf("filter tipe: %+v", sup.Data)
	}
	if l := decode[api.List[api.Partner]](t, e.expect("GET", "/partners?q=kimia", tok, nil, 200)); len(l.Data) != 1 {
		t.Fatalf("q=kimia: %d baris", len(l.Data))
	}
	if l := decode[api.List[api.Partner]](t, e.expect("GET", "/partners?q=0331", tok, nil, 200)); len(l.Data) != 1 {
		t.Fatalf("q=telepon: %d baris", len(l.Data))
	}
	e.expectError("GET", "/partners?type=alien", tok, nil, 400, api.CodeValidationFailed)

	// PATCH, stale_write, kosongkan kolom
	name := "PT Kimia Farma Tbk"
	limit := money("7500000")
	upd := decode[api.Partner](t, e.expect("PATCH", "/partners/"+pbf.ID.String(), tok, api.PartnerPatchRequest{
		UpdatedAt: &pbf.UpdatedAt, Name: &name, CreditLimit: &limit, Phone: api.Opt[string]{Set: true}}, 200))
	if upd.Name != name || upd.Phone != nil || upd.CreditLimit.StringFixed(2) != "7500000.00" {
		t.Fatalf("PATCH salah: %+v", upd)
	}
	e.expectError("PATCH", "/partners/"+pbf.ID.String(), tok, api.PartnerPatchRequest{UpdatedAt: &pbf.UpdatedAt, Name: &name}, 409, api.CodeStaleWrite)
	code := "C001"
	e.expectError("PATCH", "/partners/"+pbf.ID.String(), tok, api.PartnerPatchRequest{UpdatedAt: &upd.UpdatedAt, Code: &code}, 409, api.CodeConflict)

	// soft delete lalu kode yang sama dipakai lagi
	e.expect("DELETE", "/partners/"+cust.ID.String(), tok, nil, 204)
	e.expectError("GET", "/partners/"+cust.ID.String(), tok, nil, 404, api.CodeNotFound)
	e.expect("POST", "/partners", tok, api.PartnerCreateRequest{Code: "C001", Type: "customer", Name: "Bu Rina (baru)"}, 201)

	// Pelanggan UMUM tidak boleh dinonaktifkan/dihapus; supplier utama barang aktif tidak boleh dihapus.
	walkin := uuid.Must(uuid.NewV7())
	e.exec(`INSERT INTO partners (id, code, type, name, is_default_walkin) VALUES ($1, 'UMUM', 'customer', 'UMUM', true)`, walkin)
	e.expectError("DELETE", "/partners/"+walkin.String(), tok, nil, 422, api.CodeBusinessRule)
	w := decode[api.Partner](t, e.expect("GET", "/partners/"+walkin.String(), tok, nil, 200))
	off := false
	e.expectError("PATCH", "/partners/"+walkin.String(), tok, api.PartnerPatchRequest{UpdatedAt: &w.UpdatedAt, IsActive: &off}, 422, api.CodeBusinessRule)

	unit := e.mkUnit(tok, "PCS")
	e.mkItem(tok, "OBT1", "Obat", unit, func(r *api.ItemCreateRequest) { r.DefaultSupplierID = &pbf.ID })
	ae = e.expectError("DELETE", "/partners/"+pbf.ID.String(), tok, nil, 422, api.CodeBusinessRule)
	if ae.Details[0].Issue != "in_use" {
		t.Fatalf("issue = %q", ae.Details[0].Issue)
	}
}

func TestItemCRUD(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	tok := e.token("pharmacist")
	pcs := e.mkUnit(tok, "PCS")

	it := e.mkItem(tok, "PCT500", "Paracetamol 500mg", pcs, func(r *api.ItemCreateRequest) {
		r.GenericName = sp("paracetamol")
		r.MinStock = func() *api.Qty { q := qty("10"); return &q }()
		r.DrugClass = sp("bebas")
	})
	if it.Kind != "stock" || !it.IsSellable || !it.TaxIncluded || it.LastCost.StringFixed(4) != "0.0000" || it.DrugClass == nil {
		t.Fatalf("default item salah: %+v", it.Item)
	}
	// satuan dasar dibuat otomatis
	if len(it.Units) != 1 || !it.Units[0].IsBase || it.Units[0].UnitID != pcs || it.Units[0].Conversion.StringFixed(3) != "1.000" {
		t.Fatalf("satuan dasar: %+v", it.Units)
	}
	raw := e.expect("GET", "/items/"+it.ID.String(), tok, nil, 200)
	for _, want := range []string{`"min_stock":"10.000"`, `"last_cost":"0.0000"`, `"conversion":"1.000"`, `"prices":[]`, `"components":[]`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("GET /items/{id} tidak memuat %s: %s", want, raw)
		}
	}

	// validasi dan conflict
	e.expectError("POST", "/items", tok, api.ItemCreateRequest{Code: "X1", Name: "X", BaseUnitID: pcs, Kind: sp("ajaib")}, 400, api.CodeValidationFailed)
	e.expectError("POST", "/items", tok, api.ItemCreateRequest{Code: "X1", Name: "X", BaseUnitID: pcs, DrugClass: sp("sakti")}, 400, api.CodeValidationFailed)
	e.expectError("POST", "/items", tok, api.ItemCreateRequest{Code: "", Name: ""}, 400, api.CodeValidationFailed)
	ae := e.expectError("POST", "/items", tok, api.ItemCreateRequest{Code: "X1", Name: "X", BaseUnitID: uuid.New()}, 400, api.CodeValidationFailed)
	if ae.Details[0].Field != "base_unit_id" || ae.Details[0].Issue != "not_found" {
		t.Fatalf("detail FK: %+v", ae.Details)
	}
	ae = e.expectError("POST", "/items", tok, api.ItemCreateRequest{Code: "PCT500", Name: "Lain", BaseUnitID: pcs}, 409, api.CodeConflict)
	if ae.Details[0].Field != "code" {
		t.Fatalf("field = %q", ae.Details[0].Field)
	}

	// PATCH: ubah, kosongkan, stale
	name := "Paracetamol 500 mg Tab"
	grp := decode[api.Ref](t, e.expect("POST", "/item-groups", tok, api.RefCreateRequest{Name: "TABLET"}, 201))
	upd := detailOf(t, e.expect("PATCH", "/items/"+it.ID.String(), tok, api.ItemPatchRequest{
		UpdatedAt: &it.UpdatedAt, Name: &name, GroupID: api.Opt[uuid.UUID]{Set: true, Value: &grp.ID},
		GenericName: api.Opt[string]{Set: true}}, 200))
	if upd.Name != name || upd.GroupID == nil || *upd.GroupID != grp.ID || upd.GenericName != nil || upd.Code != "PCT500" || len(upd.Units) != 1 {
		t.Fatalf("PATCH salah: %+v", upd.Item)
	}
	e.expectError("PATCH", "/items/"+it.ID.String(), tok, api.ItemPatchRequest{UpdatedAt: &it.UpdatedAt, Name: &name}, 409, api.CodeStaleWrite)
	bogus := uuid.New()
	e.expectError("PATCH", "/items/"+it.ID.String(), tok, api.ItemPatchRequest{UpdatedAt: &upd.UpdatedAt,
		BrandID: api.Opt[uuid.UUID]{Set: true, Value: &bogus}}, 400, api.CodeValidationFailed)
	// kind dan base_unit_id tidak bisa diubah lewat PATCH (field diabaikan)
	got := e.expect("PATCH", "/items/"+it.ID.String(), tok, map[string]any{"updated_at": upd.UpdatedAt, "kind": "compound", "base_unit_id": uuid.New()}, 200)
	if d := detailOf(t, got); d.Kind != "stock" || d.BaseUnitID != pcs {
		t.Fatalf("kind/base_unit_id berubah: %+v", d.Item)
	}

	// last_cost tidak bisa diubah klien
	e.exec(`UPDATE items SET last_cost = 1234.5 WHERE id = $1`, it.ID)
	cur := detailOf(t, e.expect("GET", "/items/"+it.ID.String(), tok, nil, 200))
	e.expect("PATCH", "/items/"+it.ID.String(), tok, map[string]any{"updated_at": cur.UpdatedAt, "last_cost": "1.0000", "min_stock": "3"}, 200)
	if cost := fmt.Sprint(e.count(`SELECT last_cost::int FROM items WHERE id = $1`, it.ID)); cost != "1235" && cost != "1234" {
		t.Fatalf("last_cost berubah: %s", cost)
	}

	// soft delete: ditolak bila masih ada stok; setelah stok habis berhasil; kode bisa dipakai lagi.
	batch := uuid.Must(uuid.NewV7())
	e.exec(`INSERT INTO stock_batches (id, outlet_id, item_id, source, received_at, unit_cost, qty_in, qty_remaining)
	        VALUES ($1, $2, $3, 'opening', now(), 100, 5, 5)`, batch, e.outlet, it.ID)
	ae = e.expectError("DELETE", "/items/"+it.ID.String(), tok, nil, 422, api.CodeBusinessRule)
	if ae.Details[0].Issue != "item_has_stock" {
		t.Fatalf("issue = %q", ae.Details[0].Issue)
	}
	e.exec(`UPDATE stock_batches SET qty_remaining = 0 WHERE id = $1`, batch)
	e.expect("DELETE", "/items/"+it.ID.String(), tok, nil, 204)
	e.expectError("GET", "/items/"+it.ID.String(), tok, nil, 404, api.CodeNotFound)
	re := e.mkItem(tok, "PCT500", "Paracetamol (baru)", pcs, nil)
	if re.ID == it.ID || len(re.Units) != 1 {
		t.Fatalf("item baru salah: %+v", re.Item)
	}
	if n := e.count(`SELECT count(*) FROM item_units WHERE item_id = $1 AND deleted_at IS NULL`, it.ID); n != 0 {
		t.Fatalf("satuan item terhapus harus ikut soft delete, tersisa %d", n)
	}
	e.expectError("DELETE", "/items/"+uuid.NewString(), tok, nil, 404, api.CodeNotFound)
}

func TestItemUnits(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	tok := e.token("pharmacist")
	pcs, strip, box := e.mkUnit(tok, "PCS"), e.mkUnit(tok, "STRIP"), e.mkUnit(tok, "BOX")
	a := e.mkItem(tok, "A", "Barang A", pcs, nil)
	b := e.mkItem(tok, "B", "Barang B", pcs, nil)

	base := api.ItemUnitInput{UnitID: pcs, Conversion: qty("1"), IsBase: true, Barcode: sp(" 899001 ")}
	d := detailOf(t, e.putUnits(tok, a.ID, base,
		api.ItemUnitInput{UnitID: strip, Conversion: qty("10"), Barcode: sp("899002")},
		api.ItemUnitInput{UnitID: box, Conversion: qty("100")}))
	if len(d.Units) != 3 || !d.Units[0].IsBase || d.Units[0].Barcode == nil || *d.Units[0].Barcode != "899001" {
		t.Fatalf("satuan: %+v", d.Units)
	}
	baseRow := d.Units[0].ID

	// Mengganti daftar: baris dasar dipertahankan (id sama), BOX diubah, STRIP dibuang.
	d = detailOf(t, e.putUnits(tok, a.ID, base, api.ItemUnitInput{UnitID: box, Conversion: qty("50"), Barcode: sp("899003")}))
	if len(d.Units) != 2 || d.Units[0].ID != baseRow || d.Units[1].Conversion.StringFixed(3) != "50.000" {
		t.Fatalf("setelah ganti: %+v", d.Units)
	}
	if n := e.count(`SELECT count(*) FROM item_units WHERE item_id = $1 AND deleted_at IS NOT NULL`, a.ID); n != 1 {
		t.Fatalf("STRIP harus soft delete: %d", n)
	}
	// barcode milik satuan yang dibuang bisa dipakai barang lain
	e.putUnits(tok, b.ID, api.ItemUnitInput{UnitID: pcs, Conversion: qty("1"), IsBase: true, Barcode: sp("899002")})

	// barcode bentrok antar barang -> 409 dengan indeks baris
	ae := e.expectError("PUT", "/items/"+b.ID.String()+"/units", tok, api.ItemUnitsPutRequest{Units: []api.ItemUnitInput{
		{UnitID: pcs, Conversion: qty("1"), IsBase: true},
		{UnitID: box, Conversion: qty("20"), Barcode: sp("899003")}}}, 409, api.CodeConflict)
	if ae.Details[0].Field != "units[1].barcode" {
		t.Fatalf("field = %q", ae.Details[0].Field)
	}
	// gagal di tengah = tidak ada yang berubah (satu transaksi)
	if d := detailOf(t, e.expect("GET", "/items/"+b.ID.String(), tok, nil, 200)); len(d.Units) != 1 {
		t.Fatalf("PUT gagal harus rollback: %+v", d.Units)
	}

	// validasi
	bad := func(want string, units ...api.ItemUnitInput) {
		t.Helper()
		ae := e.expectError("PUT", "/items/"+a.ID.String()+"/units", tok, api.ItemUnitsPutRequest{Units: units}, 400, api.CodeValidationFailed)
		var issues []string
		for _, dd := range ae.Details {
			issues = append(issues, dd.Issue)
		}
		if !strings.Contains(strings.Join(issues, ","), want) {
			t.Errorf("harap issue %q, dapat %v", want, issues)
		}
	}
	bad("required")
	bad("need_exactly_one_base", api.ItemUnitInput{UnitID: pcs, Conversion: qty("1")})
	bad("need_exactly_one_base", base, api.ItemUnitInput{UnitID: strip, Conversion: qty("2"), IsBase: true})
	bad("base_must_be_1", api.ItemUnitInput{UnitID: pcs, Conversion: qty("2"), IsBase: true})
	bad("not_base_unit", api.ItemUnitInput{UnitID: strip, Conversion: qty("1"), IsBase: true})
	bad("not_positive", base, api.ItemUnitInput{UnitID: strip, Conversion: qty("0")})
	bad("duplicate", base, api.ItemUnitInput{UnitID: strip, Conversion: qty("2")}, api.ItemUnitInput{UnitID: strip, Conversion: qty("3")})
	bad("duplicate", base, api.ItemUnitInput{UnitID: strip, Conversion: qty("2"), Barcode: sp("1")}, api.ItemUnitInput{UnitID: box, Conversion: qty("3"), Barcode: sp("1")})
	bad("base_unit_not_flagged", api.ItemUnitInput{UnitID: pcs, Conversion: qty("1")}, api.ItemUnitInput{UnitID: strip, Conversion: qty("1"), IsBase: true})
	e.expectError("PUT", "/items/"+uuid.NewString()+"/units", tok, api.ItemUnitsPutRequest{Units: []api.ItemUnitInput{base}}, 404, api.CodeNotFound)
	// qty lebih dari 3 desimal ditolak
	e.expectError("PUT", "/items/"+a.ID.String()+"/units", tok, map[string]any{"units": []map[string]any{
		{"unit_id": pcs, "conversion": "1.0005", "is_base": true}}}, 400, api.CodeValidationFailed)

	// satuan yang masih punya harga tidak boleh dibuang
	e.expect("PUT", "/items/"+a.ID.String()+"/prices", tok, api.ItemPricesPutRequest{Prices: []api.ItemPriceInput{
		{UnitID: box, PriceLevel: "retail", Price: money("90000")}}}, 200)
	ae = e.expectError("PUT", "/items/"+a.ID.String()+"/units", tok, api.ItemUnitsPutRequest{Units: []api.ItemUnitInput{base}}, 422, api.CodeBusinessRule)
	if ae.Details[0].Issue != "unit_has_prices" {
		t.Fatalf("issue = %q", ae.Details[0].Issue)
	}
}

func TestItemPrices(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	tok := e.token("pharmacist")
	pcs, box := e.mkUnit(tok, "PCS"), e.mkUnit(tok, "BOX")
	it := e.mkItem(tok, "A", "Barang A", pcs, nil)
	e.putUnits(tok, it.ID, api.ItemUnitInput{UnitID: pcs, Conversion: qty("1"), IsBase: true},
		api.ItemUnitInput{UnitID: box, Conversion: qty("10")})
	cb2 := uuid.Must(uuid.NewV7())
	e.exec(`INSERT INTO outlets (id, code, name) VALUES ($1, 'CB2', 'Cabang 2')`, cb2)

	put := func(status int, prices ...api.ItemPriceInput) []byte {
		t.Helper()
		return e.expect("PUT", "/items/"+it.ID.String()+"/prices", tok, api.ItemPricesPutRequest{Prices: prices}, status)
	}
	audits := func() int {
		return e.count(`SELECT count(*) FROM audit_logs WHERE action = 'price_change' AND entity_id = $1`, it.ID)
	}

	// harga global + override outlet + bertingkat (min_qty)
	d := detailOf(t, put(200,
		api.ItemPriceInput{UnitID: pcs, PriceLevel: "retail", Price: money("3000")},
		api.ItemPriceInput{UnitID: pcs, OutletID: &cb2, PriceLevel: "retail", Price: money("3500")},
		api.ItemPriceInput{UnitID: pcs, PriceLevel: "retail", MinQty: qty("10"), Price: money("2800")},
		api.ItemPriceInput{UnitID: pcs, PriceLevel: "RESEP", Price: money("3300.50")},
		api.ItemPriceInput{UnitID: box, PriceLevel: "retail", Price: money("27000")}))
	if len(d.Prices) != 5 {
		t.Fatalf("harga = %d, harap 5: %+v", len(d.Prices), d.Prices)
	}
	find := func(unit uuid.UUID, outlet *uuid.UUID, level, min string) *api.ItemPrice {
		for i, p := range d.Prices {
			if p.UnitID == unit && p.PriceLevel == level && p.MinQty.StringFixed(3) == min &&
				((outlet == nil && p.OutletID == nil) || (outlet != nil && p.OutletID != nil && *p.OutletID == *outlet)) {
				return &d.Prices[i]
			}
		}
		return nil
	}
	if p := find(pcs, nil, "retail", "0.000"); p == nil || p.Price.StringFixed(2) != "3000.00" {
		t.Fatalf("harga global: %+v", p)
	}
	if p := find(pcs, &cb2, "retail", "0.000"); p == nil || p.Price.StringFixed(2) != "3500.00" {
		t.Fatalf("override outlet: %+v", p)
	}
	if p := find(pcs, nil, "retail", "10.000"); p == nil || p.Price.StringFixed(2) != "2800.00" {
		t.Fatalf("harga bertingkat: %+v", p)
	}
	if p := find(pcs, nil, "resep", "0.000"); p == nil || p.Price.StringFixed(2) != "3300.50" { // level dinormalkan ke huruf kecil
		t.Fatalf("level resep: %+v", p)
	}
	if audits() != 1 {
		t.Fatalf("audit price_change = %d, harap 1", audits())
	}
	var beforeNull bool
	e.scalar(&beforeNull, `SELECT before IS NULL OR before = '[]'::jsonb FROM audit_logs WHERE action = 'price_change' AND entity_id = $1`, it.ID)
	if !beforeNull {
		t.Fatal("audit pertama: before harus kosong")
	}

	// PUT identik: tidak ada perubahan, tidak ada audit baru, id baris tetap.
	idBefore := find(pcs, nil, "retail", "0.000").ID
	same := put(200,
		api.ItemPriceInput{UnitID: pcs, PriceLevel: "retail", Price: money("3000")},
		api.ItemPriceInput{UnitID: pcs, OutletID: &cb2, PriceLevel: "retail", Price: money("3500")},
		api.ItemPriceInput{UnitID: pcs, PriceLevel: "retail", MinQty: qty("10"), Price: money("2800")},
		api.ItemPriceInput{UnitID: pcs, PriceLevel: "resep", Price: money("3300.50")},
		api.ItemPriceInput{UnitID: box, PriceLevel: "retail", Price: money("27000")})
	d = detailOf(t, same)
	if audits() != 1 || find(pcs, nil, "retail", "0.000").ID != idBefore {
		t.Fatalf("PUT identik: audit %d, id berubah", audits())
	}

	// Ubah harga satu baris, hapus dua baris (yang tidak disebut), tambah satu: audit berisi sebelum dan sesudah.
	d = detailOf(t, put(200,
		api.ItemPriceInput{UnitID: pcs, PriceLevel: "retail", Price: money("3200")},
		api.ItemPriceInput{UnitID: pcs, OutletID: &cb2, PriceLevel: "retail", Price: money("3500")},
		api.ItemPriceInput{UnitID: box, PriceLevel: "grosir", MinQty: qty("5"), Price: money("26000")}))
	if len(d.Prices) != 3 || audits() != 2 {
		t.Fatalf("setelah ganti: %d harga, audit %d", len(d.Prices), audits())
	}
	var oldPrice, newPrice string
	e.scalar(&oldPrice, `SELECT before->0->>'price' FROM audit_logs WHERE action = 'price_change' AND entity_id = $1 ORDER BY id DESC LIMIT 1`, it.ID)
	e.scalar(&newPrice, `SELECT after->0->>'price' FROM audit_logs WHERE action = 'price_change' AND entity_id = $1 ORDER BY id DESC LIMIT 1`, it.ID)
	if oldPrice == newPrice || oldPrice == "" {
		t.Fatalf("audit harus memuat sebelum dan sesudah: %q -> %q", oldPrice, newPrice)
	}
	var actor uuid.UUID
	e.scalar(&actor, `SELECT user_id FROM audit_logs WHERE action = 'price_change' AND entity_id = $1 ORDER BY id DESC LIMIT 1`, it.ID)
	if actor != e.ids["pharmacist"] {
		t.Fatalf("audit harus mencatat pelaku")
	}
	// baris yang dihapus lalu ditambahkan lagi dengan kunci sama berhasil (unique parsial)
	put(200,
		api.ItemPriceInput{UnitID: pcs, PriceLevel: "retail", Price: money("3200")},
		api.ItemPriceInput{UnitID: pcs, PriceLevel: "retail", MinQty: qty("10"), Price: money("2900")})

	// validasi
	bad := func(want string, prices ...api.ItemPriceInput) {
		t.Helper()
		ae := e.expectError("PUT", "/items/"+it.ID.String()+"/prices", tok, api.ItemPricesPutRequest{Prices: prices}, 400, api.CodeValidationFailed)
		if ae.Details[0].Issue != want {
			t.Errorf("harap issue %q, dapat %+v", want, ae.Details)
		}
	}
	bad("duplicate", api.ItemPriceInput{UnitID: pcs, PriceLevel: "retail", Price: money("1")}, api.ItemPriceInput{UnitID: pcs, PriceLevel: "Retail", Price: money("2")})
	bad("negative", api.ItemPriceInput{UnitID: pcs, PriceLevel: "retail", Price: money("-1")})
	bad("negative", api.ItemPriceInput{UnitID: pcs, PriceLevel: "retail", MinQty: qty("-1"), Price: money("1")})
	bad("required", api.ItemPriceInput{UnitID: pcs, PriceLevel: " ", Price: money("1")})
	bad("not_item_unit", api.ItemPriceInput{UnitID: uuid.New(), PriceLevel: "retail", Price: money("1")})
	missing := uuid.New()
	ae := e.expectError("PUT", "/items/"+it.ID.String()+"/prices", tok, api.ItemPricesPutRequest{Prices: []api.ItemPriceInput{
		{UnitID: pcs, OutletID: &missing, PriceLevel: "retail", Price: money("1")}}}, 400, api.CodeValidationFailed)
	if ae.Details[0].Field != "prices[0].outlet_id" {
		t.Fatalf("field = %q", ae.Details[0].Field)
	}
	// uang tanpa tanda kutip ditolak
	e.expectError("PUT", "/items/"+it.ID.String()+"/prices", tok, map[string]any{"prices": []map[string]any{
		{"unit_id": pcs, "price_level": "retail", "price": 1000}}}, 400, api.CodeValidationFailed)
	// daftar kosong menghapus semua harga (dan tercatat)
	n := audits()
	if d := detailOf(t, put(200)); len(d.Prices) != 0 || audits() != n+1 {
		t.Fatalf("kosongkan harga: %d harga, audit %d", len(d.Prices), audits())
	}
}

func TestItemComponents(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	tok := e.token("pharmacist")
	pcs := e.mkUnit(tok, "PCS")
	a := e.mkItem(tok, "A", "Bahan A", pcs, nil)
	b := e.mkItem(tok, "B", "Bahan B", pcs, nil)
	svc := e.mkItem(tok, "JASA", "Jasa", pcs, func(r *api.ItemCreateRequest) { r.Kind = sp("service") })
	racik := e.mkItem(tok, "RCK", "Puyer", pcs, func(r *api.ItemCreateRequest) { r.Kind = sp("compound") })
	other := e.mkItem(tok, "RCK2", "Puyer 2", pcs, func(r *api.ItemCreateRequest) { r.Kind = sp("compound") })

	put := func(item uuid.UUID, status int, comps ...api.ItemComponentInput) []byte {
		t.Helper()
		return e.expect("PUT", "/items/"+item.String()+"/components", tok, api.ItemComponentsPutRequest{Components: comps}, status)
	}
	ae := e.expectError("PUT", "/items/"+a.ID.String()+"/components", tok, api.ItemComponentsPutRequest{
		Components: []api.ItemComponentInput{{ComponentID: b.ID, QtyBase: qty("1")}}}, 422, api.CodeBusinessRule)
	if ae.Details[0].Issue != "not_compound" {
		t.Fatalf("issue = %q", ae.Details[0].Issue)
	}

	d := detailOf(t, put(racik.ID, 200,
		api.ItemComponentInput{ComponentID: a.ID, QtyBase: qty("0.5")},
		api.ItemComponentInput{ComponentID: b.ID, QtyBase: qty("2")}))
	if len(d.Components) != 2 || d.Components[0].QtyBase.StringFixed(3) != "0.500" {
		t.Fatalf("komposisi: %+v", d.Components)
	}
	// ganti: ubah qty A, buang B
	d = detailOf(t, put(racik.ID, 200, api.ItemComponentInput{ComponentID: a.ID, QtyBase: qty("1.250")}))
	if len(d.Components) != 1 || d.Components[0].QtyBase.StringFixed(3) != "1.250" {
		t.Fatalf("setelah ganti: %+v", d.Components)
	}

	bad := func(want string, comps ...api.ItemComponentInput) {
		t.Helper()
		ae := e.expectError("PUT", "/items/"+racik.ID.String()+"/components", tok, api.ItemComponentsPutRequest{Components: comps}, 400, api.CodeValidationFailed)
		if ae.Details[0].Issue != want {
			t.Errorf("harap %q, dapat %+v", want, ae.Details)
		}
	}
	bad("self_reference", api.ItemComponentInput{ComponentID: racik.ID, QtyBase: qty("1")})
	bad("duplicate", api.ItemComponentInput{ComponentID: a.ID, QtyBase: qty("1")}, api.ItemComponentInput{ComponentID: a.ID, QtyBase: qty("2")})
	bad("not_positive", api.ItemComponentInput{ComponentID: a.ID, QtyBase: qty("0")})
	bad("component_not_stock", api.ItemComponentInput{ComponentID: other.ID, QtyBase: qty("1")}) // racikan tidak bersarang
	bad("component_not_stock", api.ItemComponentInput{ComponentID: svc.ID, QtyBase: qty("1")})
	bad("not_found", api.ItemComponentInput{ComponentID: uuid.New(), QtyBase: qty("1")})

	// bahan yang masih dipakai racikan tidak boleh dihapus
	ae = e.expectError("DELETE", "/items/"+a.ID.String(), tok, nil, 422, api.CodeBusinessRule)
	if ae.Details[0].Issue != "item_is_component" {
		t.Fatalf("issue = %q", ae.Details[0].Issue)
	}
	// setelah racikan dihapus, bahan bisa dihapus
	e.expect("DELETE", "/items/"+racik.ID.String(), tok, nil, 204)
	e.expect("DELETE", "/items/"+a.ID.String(), tok, nil, 204)
}

func TestItemSearchAndListing(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	tok := e.token("cashier")
	admin := e.token("admin")
	pcs := e.mkUnit(admin, "PCS")
	strip := e.mkUnit(admin, "STRIP")
	grpA := decode[api.Ref](t, e.expect("POST", "/item-groups", admin, api.RefCreateRequest{Name: "TABLET"}, 201))
	catA := decode[api.Ref](t, e.expect("POST", "/item-categories", admin, api.RefCreateRequest{Name: "ANALGESIK"}, 201))

	pct := e.mkItem(admin, "PCT500", "Panadol Biru", pcs, func(r *api.ItemCreateRequest) {
		r.GenericName = sp("Paracetamol")
		r.GroupID = &grpA.ID
		r.CategoryID = &catA.ID
	})
	e.putUnits(admin, pct.ID, api.ItemUnitInput{UnitID: pcs, Conversion: qty("1"), IsBase: true, Barcode: sp("8991234500011")},
		api.ItemUnitInput{UnitID: strip, Conversion: qty("10"), Barcode: sp("8991234500028")})
	amx := e.mkItem(admin, "AMX250", "Amoxan", pcs, func(r *api.ItemCreateRequest) { r.GenericName = sp("Amoxicillin") })
	e.mkItem(admin, "VIT-C", "Vitamin C 50%", pcs, nil)
	off := e.mkItem(admin, "OLD1", "Barang Lama", pcs, nil)
	f := false
	e.expect("PATCH", "/items/"+off.ID.String(), admin, api.ItemPatchRequest{UpdatedAt: &off.UpdatedAt, IsActive: &f}, 200)

	names := func(query string) []string {
		t.Helper()
		l := decode[api.List[api.Item]](t, e.expect("GET", "/items"+query, tok, nil, 200))
		var out []string
		for _, i := range l.Data {
			out = append(out, i.Code)
		}
		return out
	}
	eq := func(got []string, want ...string) {
		t.Helper()
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("hasil %v, harap %v", got, want)
		}
	}
	eq(names("?q=8991234500011"), "PCT500") // barcode satuan dasar
	eq(names("?q=8991234500028"), "PCT500") // barcode satuan lain
	eq(names("?q=paracetamol"), "PCT500")   // zat aktif, tidak peka huruf besar
	eq(names("?q=AMOXI"), "AMX250")         // zat aktif sebagian
	eq(names("?q=pct5"), "PCT500")          // kode
	eq(names("?q=panadol"), "PCT500")       // nama
	eq(names("?q=50%25"), "VIT-C")          // % dicari harfiah
	eq(names("?q=tidak-ada-sama-sekali"))   // kosong
	eq(names("?is_active=false"), "OLD1")
	eq(names("?is_active=true"), "AMX250", "PCT500", "VIT-C") // urut nama: Amoxan, Panadol, Vitamin
	eq(names("?group_id="+grpA.ID.String()), "PCT500")
	eq(names("?category_id="+catA.ID.String()+"&q=para"), "PCT500")
	e.expectError("GET", "/items?group_id=bukan-uuid", tok, nil, 400, api.CodeValidationFailed)
	e.expectError("GET", "/items?is_active=mungkin", tok, nil, 400, api.CodeValidationFailed)

	// by-barcode
	d := detailOf(t, e.expect("GET", "/items/by-barcode/8991234500028", tok, nil, 200))
	if d.ID != pct.ID || len(d.Units) != 2 {
		t.Fatalf("by-barcode: %+v", d)
	}
	e.expectError("GET", "/items/by-barcode/0000000000000", tok, nil, 404, api.CodeNotFound)
	// barcode barang yang dihapus tidak ditemukan lagi
	e.expect("DELETE", "/items/"+pct.ID.String(), admin, nil, 204)
	e.expectError("GET", "/items/by-barcode/8991234500011", tok, nil, 404, api.CodeNotFound)
	if l := decode[api.List[api.Item]](t, e.expect("GET", "/items?include_deleted=true&q=pct500", admin, nil, 200)); len(l.Data) != 1 || l.Data[0].DeletedAt == nil {
		t.Fatalf("include_deleted: %+v", l.Data)
	}
	_ = amx

	// paging keyset atas banyak barang: tidak ada yang hilang atau dobel
	for i := 0; i < 25; i++ {
		e.mkItem(admin, fmt.Sprintf("BULK%02d", i), fmt.Sprintf("Barang Massal %02d", i%7), pcs, nil) // nama kembar -> urutan lewat id
	}
	seen := map[uuid.UUID]bool{}
	cursor, pages := "", 0
	for {
		l := decode[api.List[api.Item]](t, e.expect("GET", "/items?q=bulk&limit=4&cursor="+cursor, tok, nil, 200))
		pages++
		for _, i := range l.Data {
			if seen[i.ID] {
				t.Fatalf("%s muncul dua kali", i.Code)
			}
			seen[i.ID] = true
		}
		if l.NextCursor == nil {
			break
		}
		cursor = *l.NextCursor
		if pages > 20 {
			t.Fatal("paging tidak berhenti")
		}
	}
	if len(seen) != 25 || pages != 7 {
		t.Fatalf("paging: %d barang dalam %d halaman, harap 25 dalam 7", len(seen), pages)
	}
}

// Data iAbu punya harga di satuan yang tidak ada di daftar satuan barangnya (8 dari 1857 barang).
// Barang seperti itu tetap harus bisa diedit: baris lama dibiarkan, baris baru wajib sah.
func TestItemWithLegacyOrphanPrice(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	tok := e.token("pharmacist")
	pak, pcs := e.mkUnit(tok, "PAK"), e.mkUnit(tok, "PCS")
	it := e.mkItem(tok, "NATUR", "Natur E", pak, nil)
	e.exec(`INSERT INTO item_prices (id, item_id, unit_id, price_level, price) VALUES ($1, $2, $3, 'retail', 3500)`,
		uuid.Must(uuid.NewV7()), it.ID, pcs) // harga di PCS, padahal barang hanya punya PAK

	d := detailOf(t, e.expect("GET", "/items/"+it.ID.String(), tok, nil, 200))
	base := api.ItemUnitInput{UnitID: pak, Conversion: qty("1"), IsBase: true}
	orphan := api.ItemPriceInput{UnitID: pcs, PriceLevel: "retail", Price: money("3500")}
	valid := api.ItemPriceInput{UnitID: pak, PriceLevel: "retail", Price: money("4000")}

	// satuan: dikirim apa adanya tetap sah (satuan PCS tidak sedang dibuang karena memang tidak terdaftar)
	e.putUnits(tok, it.ID, base)
	// harga: baris lama tetap boleh ada bersama baris baru yang sah
	d = detailOf(t, e.expect("PUT", "/items/"+it.ID.String()+"/prices", tok, api.ItemPricesPutRequest{Prices: []api.ItemPriceInput{orphan, valid}}, 200))
	if len(d.Prices) != 2 {
		t.Fatalf("harga = %+v", d.Prices)
	}
	// baris BARU di satuan yang tidak sah tetap ditolak
	bad := api.ItemPriceInput{UnitID: pcs, PriceLevel: "grosir", Price: money("3000")}
	ae := e.expectError("PUT", "/items/"+it.ID.String()+"/prices", tok, api.ItemPricesPutRequest{Prices: []api.ItemPriceInput{orphan, valid, bad}}, 400, api.CodeValidationFailed)
	if ae.Details[0].Field != "prices[2].unit_id" || ae.Details[0].Issue != "not_item_unit" {
		t.Fatalf("detail: %+v", ae.Details)
	}
	// membuang baris yatim (membereskan data) berhasil
	d = detailOf(t, e.expect("PUT", "/items/"+it.ID.String()+"/prices", tok, api.ItemPricesPutRequest{Prices: []api.ItemPriceInput{valid}}, 200))
	if len(d.Prices) != 1 || d.Prices[0].UnitID != pak {
		t.Fatalf("setelah dibereskan: %+v", d.Prices)
	}
}
