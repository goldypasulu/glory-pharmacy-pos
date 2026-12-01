package httpapi

import (
	"testing"

	"github.com/google/uuid"

	"glorypos/shared/api"
)

// Mode replica: semua tulis ditolak 403 read_only_replica; baca, login, refresh, dan logout tetap jalan.
func TestReplicaModeIsReadOnly(t *testing.T) {
	t.Parallel()
	e := newAuthEnvMode(t, true)
	admin := e.token("admin") // login berhasil

	pcs := api.RefCreateRequest{Name: "PCS"}
	for _, c := range []struct{ method, path string }{
		{"POST", "/units"}, {"PUT", "/units/" + uuid.NewString()}, {"PATCH", "/users/" + uuid.NewString()}, {"DELETE", "/units/" + uuid.NewString()},
		{"POST", "/sales"}, {"POST", "/purchases"}, {"POST", "/opnames"}, {"PUT", "/users/" + uuid.NewString() + "/password"},
		{"POST", "/auth/me"}, {"POST", "/sales/" + uuid.NewString() + "/void"},
	} {
		ae := e.expectError(c.method, c.path, admin, pcs, 403, api.CodeForbidden)
		if len(ae.Details) == 0 || ae.Details[0].Issue != "read_only_replica" {
			t.Fatalf("%s %s: details %+v", c.method, c.path, ae.Details)
		}
	}
	if n := e.count(`SELECT count(*) FROM units`); n != 0 {
		t.Fatalf("tulis lolos ke database: %d", n)
	}
	// ditolak walau tanpa token: replica tidak membocorkan apa pun tentang rute tulis
	e.expectError("POST", "/units", "", pcs, 403, api.CodeForbidden)

	// baca berjalan
	e.expect("GET", "/units", admin, nil, 200)
	e.expect("GET", "/auth/me", admin, nil, 200)

	// refresh dan logout (menulis token lokal) berjalan
	res := decode[api.TokenResponse](t, e.expect("POST", "/auth/login", "", api.LoginRequest{Username: "admin", Password: testPassword}, 200))
	ref := decode[api.TokenResponse](t, e.expect("POST", "/auth/refresh", "", api.RefreshRequest{RefreshToken: res.RefreshToken}, 200))
	e.expect("POST", "/auth/logout", ref.AccessToken, api.RefreshRequest{RefreshToken: ref.RefreshToken}, 204)

	// status replikasi: hanya O dan A; tanpa langganan = tidak aktif
	for _, role := range []string{"supervisor", "pharmacist", "cashier"} {
		e.expectError("GET", "/replication/status", e.token(role), nil, 403, api.CodeForbidden)
	}
	st := decode[api.ReplicationStatus](t, e.expect("GET", "/replication/status", admin, nil, 200))
	if st.Active || st.DataAsOf != nil || st.LagSeconds != nil {
		t.Fatalf("status tanpa langganan: %+v", st)
	}
}

// Mode primary: rute status replikasi tidak ada.
func TestPrimaryModeHasNoReplicationStatus(t *testing.T) {
	t.Parallel()
	e := newAuthEnv(t)
	e.expect("GET", "/replication/status", e.token("admin"), nil, 404)
	e.expect("POST", "/units", e.token("admin"), api.RefCreateRequest{Name: "PCS"}, 201)
}
