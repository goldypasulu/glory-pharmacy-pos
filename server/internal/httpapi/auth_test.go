package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"glorypos/server/internal/auth"
	"glorypos/server/internal/master"
	"glorypos/server/internal/opnames"
	"glorypos/server/internal/purchases"
	"glorypos/server/internal/replication"
	"glorypos/server/internal/sales"
	"glorypos/server/internal/stock"
	"glorypos/server/internal/testdb"
	"glorypos/shared/api"
)

func TestMain(m *testing.M) {
	// bcrypt cost 12 x ratusan login di bawah -race terlalu lambat; aturannya sama.
	auth.BcryptCost = bcrypt.MinCost
	os.Exit(m.Run())
}

const testPassword = "rahasia-123"

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type authEnv struct {
	t      *testing.T
	db     *testdb.DB
	srv    *httptest.Server
	clock  *fakeClock
	outlet uuid.UUID
	ids    map[string]uuid.UUID // username -> id
	logs   *syncBuffer
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// newAuthEnv: database baru + satu outlet + satu user aktif per peran (username = nama peran).
func newAuthEnv(t *testing.T) *authEnv { return newAuthEnvMode(t, false) }

// newAuthEnvMode: readOnly = true menjalankan server dalam mode replica.
func newAuthEnvMode(t *testing.T, readOnly bool) *authEnv {
	t.Helper()
	db := testdb.New(t)
	clock := &fakeClock{t: time.Now().UTC()}
	logs := &syncBuffer{}
	log := slog.New(NewLogHandler(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	svc := auth.NewService(db.Pool, auth.NewTokens("secret-tes-httpapi-minimal-32-byte", clock.Now), log, clock.Now)
	srv := httptest.NewServer(NewRouter(Deps{Log: log, DB: db.Pool, Auth: svc, Master: master.NewService(db.Pool),
		Sales: sales.NewService(db.Pool, log, nil), Stock: stock.NewReader(db.Pool),
		Purchases: purchases.NewService(db.Pool, log, nil), Opnames: opnames.NewService(db.Pool, log, nil),
		ReadOnly: readOnly, Replication: replication.NewService(db.Pool, nil)}))
	t.Cleanup(srv.Close)

	e := &authEnv{t: t, db: db, srv: srv, clock: clock, outlet: uuid.Must(uuid.NewV7()), ids: map[string]uuid.UUID{}, logs: logs}
	e.exec(`INSERT INTO outlets (id, code, name) VALUES ($1, 'UTM', 'Glory Farma')`, e.outlet)
	for _, r := range api.Roles {
		e.addUser(r, r, testPassword, false, true)
	}
	return e
}

func (e *authEnv) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.db.Pool.Exec(context.Background(), sql, args...); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
}

func (e *authEnv) scalar(dst any, sql string, args ...any) {
	e.t.Helper()
	if err := e.db.Pool.QueryRow(context.Background(), sql, args...).Scan(dst); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
}

// addUser menyisipkan user langsung lewat SQL. password "" = belum punya password.
func (e *authEnv) addUser(username, role, password string, mustReset, active bool) uuid.UUID {
	e.t.Helper()
	id := uuid.Must(uuid.NewV7())
	var hash *string
	if password != "" {
		h, err := auth.Hash(password)
		if err != nil {
			e.t.Fatal(err)
		}
		hash = &h
	}
	e.exec(`INSERT INTO users (id, username, full_name, password_hash, role, must_reset_password, is_active)
	        VALUES ($1, $2, $3, $4, $5, $6, $7)`, id, username, "User "+username, hash, role, mustReset, active)
	e.exec(`INSERT INTO user_outlets (user_id, outlet_id) VALUES ($1, $2)`, id, e.outlet)
	e.ids[username] = id
	return id
}

var secretMarkers = []string{"password_hash", "pin_hash", "token_hash", "$2a$", "$2b$"}

// do mengirim permintaan JSON. Setiap respons diperiksa: tidak boleh memuat hash.
func (e *authEnv) do(method, path, token string, body any) (int, []byte) {
	e.t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			e.t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, e.srv.URL+"/api/v1"+path, rd)
	if err != nil {
		e.t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("User-Agent", "tes-glorypos")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, m := range secretMarkers {
		if strings.Contains(string(out), m) {
			e.t.Fatalf("%s %s: respons memuat %q: %s", method, path, m, out)
		}
	}
	return resp.StatusCode, out
}

func (e *authEnv) expect(method, path, token string, body any, status int) []byte {
	e.t.Helper()
	got, out := e.do(method, path, token, body)
	if got != status {
		e.t.Fatalf("%s %s: status %d, harap %d: %s", method, path, got, status, out)
	}
	return out
}

func (e *authEnv) expectError(method, path, token string, body any, status int, code string) api.Error {
	e.t.Helper()
	out := e.expect(method, path, token, body, status)
	ae := parseErrorBody(e.t, out)
	if ae.Code != code {
		e.t.Fatalf("%s %s: code %q, harap %q: %s", method, path, ae.Code, code, out)
	}
	return ae
}

func decode[T any](t *testing.T, b []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("decode %T: %v: %s", v, err, b)
	}
	return v
}

func (e *authEnv) login(username, password string) api.TokenResponse {
	e.t.Helper()
	out := e.expect("POST", "/auth/login", "", api.LoginRequest{Username: username, Password: password}, 200)
	return decode[api.TokenResponse](e.t, out)
}

func (e *authEnv) token(username string) string {
	e.t.Helper()
	return e.login(username, testPassword).AccessToken
}

func (e *authEnv) updatedAt(id uuid.UUID) time.Time {
	e.t.Helper()
	var ts time.Time
	e.scalar(&ts, `SELECT updated_at FROM users WHERE id = $1`, id)
	return ts
}

func (e *authEnv) count(sql string, args ...any) int {
	e.t.Helper()
	var n int
	e.scalar(&n, sql, args...)
	return n
}

func TestLogin(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	e.addUser("tanpa-password", api.RoleCashier, "", true, true)
	e.addUser("nonaktif", api.RoleCashier, testPassword, false, false)

	tok := e.login("CASHIER", testPassword) // username tidak peka huruf besar
	if tok.AccessToken == "" || tok.RefreshToken == "" || tok.User.Username != "cashier" || tok.User.Role != api.RoleCashier {
		t.Fatalf("respons login salah: %+v", tok)
	}
	if len(tok.User.OutletIDs) != 1 || tok.User.OutletIDs[0] != e.outlet {
		t.Fatalf("outlet_ids salah: %+v", tok.User.OutletIDs)
	}
	if d := tok.AccessExpiresAt.Sub(e.clock.Now()); d < 14*time.Minute || d > 15*time.Minute {
		t.Fatalf("access token %v, harap 15 menit", d)
	}

	// Semua kegagalan kredensial identik: status, kode, dan pesan.
	var first api.Error
	for i, c := range []api.LoginRequest{
		{Username: "cashier", Password: "salah-sekali"},
		{Username: "tidak-ada", Password: testPassword},
		{Username: "tanpa-password", Password: testPassword},
		{Username: "nonaktif", Password: "salah-sekali"}, // nonaktif + password salah tidak membocorkan status
		{Username: "", Password: ""},
	} {
		ae := e.expectError("POST", "/auth/login", "", c, 401, api.CodeUnauthenticated)
		if i == 0 {
			first = ae
		} else if ae.Message != first.Message {
			t.Errorf("%q: pesan %q berbeda dari %q", c.Username, ae.Message, first.Message)
		}
	}

	ae := e.expectError("POST", "/auth/login", "", api.LoginRequest{Username: "nonaktif", Password: testPassword}, 403, api.CodeForbidden)
	if len(ae.Details) == 0 || ae.Details[0].Issue != "user_inactive" {
		t.Fatalf("detail nonaktif salah: %+v", ae)
	}
	e.expectError("POST", "/auth/login", "", "bukan objek", 400, api.CodeValidationFailed)
}

func TestProtectedEndpointsNeedToken(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	id := e.ids["cashier"].String()
	for _, ep := range []struct{ method, path string }{
		{"GET", "/auth/me"}, {"POST", "/auth/logout"}, {"GET", "/users"}, {"POST", "/users"},
		{"PATCH", "/users/" + id}, {"PUT", "/users/" + id + "/password"}, {"PUT", "/users/" + id + "/pin"},
	} {
		e.expectError(ep.method, ep.path, "", map[string]any{}, 401, api.CodeUnauthenticated)
		e.expectError(ep.method, ep.path, "bukan-jwt", map[string]any{}, 401, api.CodeUnauthenticated)
	}

	// Access token kedaluwarsa = token_expired.
	tok := e.token("cashier")
	e.clock.Add(auth.AccessTTL + time.Second)
	e.expectError("GET", "/auth/me", tok, nil, 401, api.CodeTokenExpired)
}

func TestMustResetPassword(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	id := e.addUser("baru", api.RoleAdmin, "sementara-1", true, true)

	tok := e.login("baru", "sementara-1")
	if !tok.User.MustResetPassword {
		t.Fatal("must_reset_password harus true")
	}
	// Boleh: /auth/me.
	e.expect("GET", "/auth/me", tok.AccessToken, nil, 200)
	// Tidak boleh: endpoint lain, walau perannya admin.
	ae := e.expectError("GET", "/users", tok.AccessToken, nil, 403, api.CodeForbidden)
	if len(ae.Details) == 0 || ae.Details[0].Issue != "password_reset_required" {
		t.Fatalf("detail salah: %+v", ae)
	}
	e.expectError("PUT", "/users/"+e.ids["cashier"].String()+"/pin", tok.AccessToken, api.PinRequest{Pin: "123456"}, 403, api.CodeForbidden)
	e.expectError("PUT", "/users/"+e.ids["cashier"].String()+"/password", tok.AccessToken,
		api.PasswordRequest{Password: "password-baru-1"}, 403, api.CodeForbidden)

	// Ganti password sendiri.
	self := "/users/" + id.String() + "/password"
	e.expectError("PUT", self, tok.AccessToken, api.PasswordRequest{Password: "password-baru-1"}, 400, api.CodeValidationFailed)
	wrong := "salah-sekali"
	ae = e.expectError("PUT", self, tok.AccessToken, api.PasswordRequest{Password: "password-baru-1", CurrentPassword: &wrong}, 400, api.CodeValidationFailed)
	if ae.Details[0].Field != "current_password" || ae.Details[0].Issue != "mismatch" {
		t.Fatalf("detail salah: %+v", ae.Details)
	}
	cur := "sementara-1"
	e.expectError("PUT", self, tok.AccessToken, api.PasswordRequest{Password: "sementara-1", CurrentPassword: &cur}, 400, api.CodeValidationFailed)
	e.expectError("PUT", self, tok.AccessToken, api.PasswordRequest{Password: "pendek", CurrentPassword: &cur}, 400, api.CodeValidationFailed)
	e.expect("PUT", self, tok.AccessToken, api.PasswordRequest{Password: "password-baru-1", CurrentPassword: &cur}, 204)

	// Refresh memberi token tanpa batasan; password lama tidak berlaku.
	out := e.expect("POST", "/auth/refresh", "", api.RefreshRequest{RefreshToken: tok.RefreshToken}, 200)
	fresh := decode[api.TokenResponse](t, out)
	if fresh.User.MustResetPassword {
		t.Fatal("must_reset_password masih true setelah ganti password")
	}
	e.expect("GET", "/users", fresh.AccessToken, nil, 200)
	e.expectError("POST", "/auth/login", "", api.LoginRequest{Username: "baru", Password: "sementara-1"}, 401, api.CodeUnauthenticated)
	e.login("baru", "password-baru-1")
	if n := e.count(`SELECT count(*) FROM audit_logs WHERE action = 'password_change' AND entity_id = $1 AND user_id = $1`, id); n != 1 {
		t.Fatalf("audit password_change = %d", n)
	}
}

func TestRefreshRotationAndReuse(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	refresh := func(tok string, status int) api.TokenResponse {
		t.Helper()
		out := e.expect("POST", "/auth/refresh", "", api.RefreshRequest{RefreshToken: tok}, status)
		if status != 200 {
			parseErrorBody(t, out)
			return api.TokenResponse{}
		}
		return decode[api.TokenResponse](t, out)
	}

	r1 := e.login("cashier", testPassword)
	r2 := refresh(r1.RefreshToken, 200)
	if r2.RefreshToken == r1.RefreshToken || r2.AccessToken == "" {
		t.Fatal("refresh token harus berganti")
	}
	r3 := refresh(r2.RefreshToken, 200)
	e.expect("GET", "/auth/me", r3.AccessToken, nil, 200)

	// Sesi lain milik user yang sama.
	other := e.login("cashier", testPassword)

	// r1 dipakai ulang: ditolak, dan SEMUA sesi user dicabut (termasuk r3 dan sesi lain).
	refresh(r1.RefreshToken, 401)
	refresh(r3.RefreshToken, 401)
	refresh(other.RefreshToken, 401)
	if n := e.count(`SELECT count(*) FROM auth_refresh_tokens WHERE user_id = $1 AND revoked_at IS NULL`, e.ids["cashier"]); n != 0 {
		t.Fatalf("masih ada %d sesi aktif", n)
	}
	// Tercatat sebagai WARN, dengan request_id permintaan refresh itu.
	var reuseLogged bool
	for _, line := range strings.Split(e.logs.String(), "\n") {
		if strings.Contains(line, "refresh token lama dipakai ulang") && strings.Contains(line, `"level":"WARN"`) &&
			strings.Contains(line, `"request_id":"`) {
			reuseLogged = true
		}
	}
	if !reuseLogged {
		t.Fatalf("pemakaian ulang harus tercatat WARN dengan request_id:\n%s", e.logs.String())
	}
	// Sesi user lain tidak terpengaruh.
	refresh(e.login("pharmacist", testPassword).RefreshToken, 200)

	// Login ulang tetap bisa.
	e.login("cashier", testPassword)

	// Token tidak dikenal dan kosong.
	refresh("bukan-token", 401)
	refresh("", 401)

	// Kedaluwarsa.
	old := e.login("supervisor", testPassword)
	e.clock.Add(auth.RefreshTTL + time.Minute)
	refresh(old.RefreshToken, 401)
}

func TestLogoutAndDeactivationEndSessions(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)

	s := e.login("cashier", testPassword)
	// Logout dengan refresh token milik user lain tidak berpengaruh apa-apa.
	victim := e.login("pharmacist", testPassword)
	e.expect("POST", "/auth/logout", s.AccessToken, api.RefreshRequest{RefreshToken: victim.RefreshToken}, 204)
	e.expect("POST", "/auth/refresh", "", api.RefreshRequest{RefreshToken: victim.RefreshToken}, 200)

	e.expect("POST", "/auth/logout", s.AccessToken, api.RefreshRequest{RefreshToken: s.RefreshToken}, 204)
	e.expect("POST", "/auth/refresh", "", api.RefreshRequest{RefreshToken: s.RefreshToken}, 401)
	e.expectError("POST", "/auth/logout", s.AccessToken, api.RefreshRequest{}, 400, api.CodeValidationFailed)

	// Admin menonaktifkan kasir: sesi kasir mati, login berikutnya 403.
	k := e.login("cashier", testPassword)
	id := e.ids["cashier"]
	off := false
	ua := e.updatedAt(id)
	e.expect("PATCH", "/users/"+id.String(), e.token("admin"), api.UserPatchRequest{UpdatedAt: &ua, IsActive: &off}, 200)
	e.expect("POST", "/auth/refresh", "", api.RefreshRequest{RefreshToken: k.RefreshToken}, 401)
	e.expectError("POST", "/auth/login", "", api.LoginRequest{Username: "cashier", Password: testPassword}, 403, api.CodeForbidden)

	// Reset password oleh admin: sesi target dicabut, target wajib ganti password.
	p := e.login("pharmacist", testPassword)
	e.expect("PUT", "/users/"+e.ids["pharmacist"].String()+"/password", e.token("admin"),
		api.PasswordRequest{Password: "sementara-9"}, 204)
	e.expect("POST", "/auth/refresh", "", api.RefreshRequest{RefreshToken: p.RefreshToken}, 401)
	if !e.login("pharmacist", "sementara-9").User.MustResetPassword {
		t.Fatal("password dari admin harus wajib diganti")
	}
	if n := e.count(`SELECT count(*) FROM audit_logs WHERE action = 'password_reset' AND entity_id = $1 AND user_id = $2`,
		e.ids["pharmacist"], e.ids["admin"]); n != 1 {
		t.Fatalf("audit password_reset = %d", n)
	}
}

// Tabel peran x endpoint untuk semua endpoint Task 1.2. Target = kasir lain.
func TestRoleMatrix(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	target := e.addUser("target", api.RoleCashier, testPassword, false, true)
	ts := target.String()

	type ep struct {
		name    string
		allowed []string // peran yang boleh; sisanya harus 403
		okCode  int
		call    func(role, tok string) (int, []byte)
	}
	endpoints := []ep{
		{"GET /users", []string{"owner", "admin"}, 200, func(_, tok string) (int, []byte) {
			return e.do("GET", "/users", tok, nil)
		}},
		{"POST /users", []string{"owner", "admin"}, 201, func(role, tok string) (int, []byte) {
			return e.do("POST", "/users", tok, api.UserCreateRequest{Username: "baru-" + role, FullName: "Baru", Role: api.RoleCashier,
				OutletIDs: []uuid.UUID{e.outlet}})
		}},
		{"PATCH /users/{id}", []string{"owner", "admin"}, 200, func(role, tok string) (int, []byte) {
			ua := e.updatedAt(target)
			name := "Target " + role
			return e.do("PATCH", "/users/"+ts, tok, api.UserPatchRequest{UpdatedAt: &ua, FullName: &name})
		}},
		{"PUT /users/{id}/password", []string{"owner", "admin"}, 204, func(_, tok string) (int, []byte) {
			return e.do("PUT", "/users/"+ts+"/password", tok, api.PasswordRequest{Password: "sementara-1"})
		}},
		{"PUT /users/{id}/pin", []string{"owner", "admin", "supervisor"}, 204, func(_, tok string) (int, []byte) {
			return e.do("PUT", "/users/"+ts+"/pin", tok, api.PinRequest{Pin: "123456"})
		}},
		{"GET /auth/me", api.Roles, 200, func(_, tok string) (int, []byte) {
			return e.do("GET", "/auth/me", tok, nil)
		}},
		{"PUT /users/{diri}/pin", api.Roles, 204, func(role, tok string) (int, []byte) {
			return e.do("PUT", "/users/"+e.ids[role].String()+"/pin", tok, api.PinRequest{Pin: "654321"})
		}},
		{"POST /auth/logout", api.Roles, 204, func(role, _ string) (int, []byte) {
			s := e.login(role, testPassword)
			return e.do("POST", "/auth/logout", s.AccessToken, api.RefreshRequest{RefreshToken: s.RefreshToken})
		}},
	}
	for _, ep := range endpoints {
		for _, role := range api.Roles {
			want := 403
			for _, a := range ep.allowed {
				if a == role {
					want = ep.okCode
				}
			}
			got, out := ep.call(role, e.token(role))
			if got != want {
				t.Errorf("%s sebagai %s: status %d, harap %d: %s", ep.name, role, got, want, out)
			}
		}
	}
}

func TestOwnerProtectionAndSelfLockout(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	admin, owner := e.token("admin"), e.token("owner")
	ownerID := e.ids["owner"]

	e.expectError("POST", "/users", admin, api.UserCreateRequest{Username: "bos2", FullName: "Bos", Role: api.RoleOwner}, 403, api.CodeForbidden)
	ua := e.updatedAt(ownerID)
	name := "Diubah admin"
	e.expectError("PATCH", "/users/"+ownerID.String(), admin, api.UserPatchRequest{UpdatedAt: &ua, FullName: &name}, 403, api.CodeForbidden)
	e.expectError("PUT", "/users/"+ownerID.String()+"/password", admin, api.PasswordRequest{Password: "diambil-alih"}, 403, api.CodeForbidden)
	e.expectError("PUT", "/users/"+ownerID.String()+"/pin", admin, api.PinRequest{Pin: "111111"}, 403, api.CodeForbidden)
	// Supervisor hanya untuk kasir dan apoteker.
	e.expectError("PUT", "/users/"+e.ids["admin"].String()+"/pin", e.token("supervisor"), api.PinRequest{Pin: "111111"}, 403, api.CodeForbidden)
	e.expect("PUT", "/users/"+e.ids["pharmacist"].String()+"/pin", e.token("supervisor"), api.PinRequest{Pin: "111111"}, 204)

	// Admin tidak bisa menaikkan siapa pun jadi owner.
	cashier := e.ids["cashier"]
	ua = e.updatedAt(cashier)
	r := api.RoleOwner
	e.expectError("PATCH", "/users/"+cashier.String(), admin, api.UserPatchRequest{UpdatedAt: &ua, Role: &r}, 403, api.CodeForbidden)

	// Tidak ada yang bisa mengubah peran atau menonaktifkan diri sendiri.
	adminID := e.ids["admin"]
	ua = e.updatedAt(adminID)
	r = api.RoleCashier
	ae := e.expectError("PATCH", "/users/"+adminID.String(), admin, api.UserPatchRequest{UpdatedAt: &ua, Role: &r}, 422, api.CodeBusinessRule)
	if ae.Details[0].Issue != "self_lockout" {
		t.Fatalf("issue = %q", ae.Details[0].Issue)
	}
	off := false
	ua = e.updatedAt(ownerID)
	e.expectError("PATCH", "/users/"+ownerID.String(), owner, api.UserPatchRequest{UpdatedAt: &ua, IsActive: &off}, 422, api.CodeBusinessRule)

	// Owner boleh mengangkat admin lain; perubahan peran tercatat di audit.
	ua = e.updatedAt(cashier)
	r = api.RoleSupervisor
	out := e.expect("PATCH", "/users/"+cashier.String(), owner, api.UserPatchRequest{UpdatedAt: &ua, Role: &r}, 200)
	if u := decode[api.User](t, out); u.Role != api.RoleSupervisor {
		t.Fatalf("peran = %q", u.Role)
	}
	var before, after string
	e.scalar(&before, `SELECT before->>'role' FROM audit_logs WHERE action = 'role_change' AND entity_id = $1`, cashier)
	e.scalar(&after, `SELECT after->>'role' FROM audit_logs WHERE action = 'role_change' AND entity_id = $1`, cashier)
	if before != "cashier" || after != "supervisor" {
		t.Fatalf("audit role_change %q -> %q", before, after)
	}
	// Peran baru berlaku setelah refresh (token lama masih membawa peran lama sampai kedaluwarsa).
	s := e.login("cashier", testPassword)
	if s.User.Role != api.RoleSupervisor {
		t.Fatalf("login setelah ganti peran: %q", s.User.Role)
	}
}

func TestUserCRUD(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	admin := e.token("admin")

	pw := "awal-12345"
	id := uuid.Must(uuid.NewV7())
	out := e.expect("POST", "/users", admin, api.UserCreateRequest{ID: &id, Username: "rina", FullName: " Rina ",
		Role: api.RolePharmacist, OutletIDs: []uuid.UUID{e.outlet, e.outlet}, Password: &pw}, 201)
	u := decode[api.User](t, out)
	if u.ID != id || u.FullName != "Rina" || !u.MustResetPassword || len(u.OutletIDs) != 1 {
		t.Fatalf("user dibuat salah: %+v", u)
	}
	if !e.login("rina", pw).User.MustResetPassword {
		t.Fatal("password awal harus wajib diganti")
	}

	// Konflik: username sama (beda huruf) dan id sama.
	ae := e.expectError("POST", "/users", admin, api.UserCreateRequest{Username: "RINA", FullName: "X", Role: api.RoleCashier}, 409, api.CodeConflict)
	if ae.Details[0].Field != "username" {
		t.Fatalf("field = %q", ae.Details[0].Field)
	}
	ae = e.expectError("POST", "/users", admin, api.UserCreateRequest{ID: &id, Username: "lain", FullName: "X", Role: api.RoleCashier}, 409, api.CodeConflict)
	if ae.Details[0].Field != "id" {
		t.Fatalf("field = %q", ae.Details[0].Field)
	}

	// Validasi.
	ae = e.expectError("POST", "/users", admin, api.UserCreateRequest{Username: "a b", FullName: "", Role: "dewa"}, 400, api.CodeValidationFailed)
	if len(ae.Details) != 3 {
		t.Fatalf("harap 3 detail: %+v", ae.Details)
	}
	e.expectError("POST", "/users", admin, api.UserCreateRequest{Username: "x1", FullName: "X", Role: api.RoleCashier,
		OutletIDs: []uuid.UUID{uuid.Must(uuid.NewV7())}}, 400, api.CodeValidationFailed)

	// PATCH: stale_write, wajib updated_at, ganti outlet.
	name := "Rina Apt"
	e.expectError("PATCH", "/users/"+id.String(), admin, api.UserPatchRequest{FullName: &name}, 400, api.CodeValidationFailed)
	stale := u.UpdatedAt.Add(-time.Second)
	e.expectError("PATCH", "/users/"+id.String(), admin, api.UserPatchRequest{UpdatedAt: &stale, FullName: &name}, 409, api.CodeStaleWrite)
	none := []uuid.UUID{}
	out = e.expect("PATCH", "/users/"+id.String(), admin, api.UserPatchRequest{UpdatedAt: &u.UpdatedAt, FullName: &name, OutletIDs: &none}, 200)
	u2 := decode[api.User](t, out)
	if u2.FullName != name || len(u2.OutletIDs) != 0 || !u2.UpdatedAt.After(u.UpdatedAt) {
		t.Fatalf("PATCH salah: %+v", u2)
	}
	// updated_at dari respons PATCH bisa langsung dipakai untuk PATCH berikutnya.
	outs := []uuid.UUID{e.outlet}
	e.expect("PATCH", "/users/"+id.String(), admin, api.UserPatchRequest{UpdatedAt: &u2.UpdatedAt, OutletIDs: &outs}, 200)
	if n := e.count(`SELECT count(*) FROM user_outlets WHERE user_id = $1 AND deleted_at IS NULL`, id); n != 1 {
		t.Fatalf("outlet aktif = %d", n)
	}
	e.expectError("PATCH", "/users/"+uuid.NewString(), admin, api.UserPatchRequest{UpdatedAt: &u2.UpdatedAt}, 404, api.CodeNotFound)
	e.expectError("PATCH", "/users/bukan-uuid", admin, api.UserPatchRequest{UpdatedAt: &u2.UpdatedAt}, 404, api.CodeNotFound)

	// PIN.
	e.expectError("PUT", "/users/"+id.String()+"/pin", admin, api.PinRequest{Pin: "12ab56"}, 400, api.CodeValidationFailed)
	e.expect("PUT", "/users/"+id.String()+"/pin", admin, api.PinRequest{Pin: "246810"}, 204)

	// Daftar + paging + pencarian.
	list := decode[api.List[api.User]](t, e.expect("GET", "/users?limit=2", admin, nil, 200))
	if len(list.Data) != 2 || list.NextCursor == nil {
		t.Fatalf("halaman 1: %+v", list)
	}
	seen := map[uuid.UUID]bool{}
	cursor := ""
	for page := 0; page < 10; page++ {
		l := decode[api.List[api.User]](t, e.expect("GET", "/users?limit=2&cursor="+cursor, admin, nil, 200))
		for _, x := range l.Data {
			if seen[x.ID] {
				t.Fatalf("user %s muncul dua kali", x.Username)
			}
			seen[x.ID] = true
		}
		if l.NextCursor == nil {
			break
		}
		cursor = *l.NextCursor
	}
	if len(seen) != len(api.Roles)+1 {
		t.Fatalf("paging melihat %d user, harap %d", len(seen), len(api.Roles)+1)
	}
	found := decode[api.List[api.User]](t, e.expect("GET", "/users?q=apt", admin, nil, 200))
	if len(found.Data) != 1 || found.Data[0].ID != id || !found.Data[0].HasPin {
		t.Fatalf("pencarian: %+v", found.Data)
	}
	e.expectError("GET", "/users?limit=0", admin, nil, 400, api.CodeValidationFailed)
	e.expectError("GET", "/users?limit=abc", admin, nil, 400, api.CodeValidationFailed)
	e.expectError("GET", "/users?cursor=bukan!cursor", admin, nil, 400, api.CodeValidationFailed)
	e.expectError("GET", "/users?include_deleted=mungkin", admin, nil, 400, api.CodeValidationFailed)

	if n := e.count(`SELECT count(*) FROM audit_logs WHERE entity_id = $1 AND action IN ('user_create','user_update','pin_set')`, id); n != 4 {
		t.Fatalf("audit user = %d, harap 4 (create, 2x update, pin)", n)
	}
}

func TestAccessLogCarriesUserID(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	e.expect("GET", "/auth/me", e.token("owner"), nil, 200)
	want := fmt.Sprintf(`"user_id":"%s"`, e.ids["owner"])
	for _, line := range strings.Split(e.logs.String(), "\n") {
		if strings.Contains(line, `"path":"/api/v1/auth/me"`) && strings.Contains(line, want) {
			return
		}
	}
	t.Fatalf("log akses /auth/me tidak membawa user_id:\n%s", e.logs.String())
}
