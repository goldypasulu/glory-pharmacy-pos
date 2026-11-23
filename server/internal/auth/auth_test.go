package auth

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"glorypos/server/internal/apperr"
	"glorypos/server/internal/store"
	"glorypos/shared/api"
)

const testSecret = "rahasia-tes-yang-panjangnya-cukup-32"

func code(err error) string {
	var ae *apperr.Error
	if errors.As(err, &ae) {
		return ae.Code
	}
	return ""
}

func TestTokenRoundTrip(t *testing.T) {
	now := time.Date(2026, 11, 21, 8, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	tk := NewTokens(testSecret, clock)
	in := Principal{UserID: uuid.Must(uuid.NewV7()), Role: api.RoleCashier,
		OutletIDs: []uuid.UUID{uuid.Must(uuid.NewV7())}, MustResetPassword: true}

	s, exp, err := tk.Issue(in)
	if err != nil {
		t.Fatal(err)
	}
	if !exp.Equal(now.Add(AccessTTL)) {
		t.Fatalf("exp = %v", exp)
	}
	out, err := tk.Verify(s)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if out.UserID != in.UserID || out.Role != in.Role || !out.MustResetPassword || len(out.OutletIDs) != 1 || out.OutletIDs[0] != in.OutletIDs[0] {
		t.Fatalf("principal berubah: %+v", out)
	}

	// Kedaluwarsa = token_expired (klien cukup refresh).
	now = now.Add(AccessTTL + time.Second)
	if _, err := tk.Verify(s); code(err) != api.CodeTokenExpired {
		t.Fatalf("token kedaluwarsa: err = %v", err)
	}
}

func TestVerifyRejects(t *testing.T) {
	tk := NewTokens(testSecret, nil)
	good, _, err := tk.Issue(Principal{UserID: uuid.Must(uuid.NewV7()), Role: api.RoleAdmin})
	if err != nil {
		t.Fatal(err)
	}
	other, _, _ := NewTokens("secret-lain-yang-juga-cukup-panjang!", nil).Issue(Principal{UserID: uuid.Must(uuid.NewV7()), Role: api.RoleOwner})

	// alg=none dan HS512 harus ditolak walau isinya sah.
	none, _ := jwt.NewWithClaims(jwt.SigningMethodNone, jwt.MapClaims{
		"iss": issuer, "sub": uuid.NewString(), "role": "owner", "exp": time.Now().Add(time.Hour).Unix(),
	}).SignedString(jwt.UnsafeAllowNoneSignatureType)
	hs512, _ := jwt.NewWithClaims(jwt.SigningMethodHS512, jwt.MapClaims{
		"iss": issuer, "sub": uuid.NewString(), "role": "owner", "exp": time.Now().Add(time.Hour).Unix(),
	}).SignedString([]byte(testSecret))
	noExp, _ := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"iss": issuer, "sub": uuid.NewString(), "role": "owner",
	}).SignedString([]byte(testSecret))
	badRole, _ := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"iss": issuer, "sub": uuid.NewString(), "role": "superuser", "exp": time.Now().Add(time.Hour).Unix(),
	}).SignedString([]byte(testSecret))

	for name, tok := range map[string]string{
		"kosong": "", "sampah": "abc.def.ghi", "secret lain": other, "alg none": none,
		"HS512": hs512, "tanpa exp": noExp, "peran asing": badRole, "terpotong": good[:len(good)-3],
	} {
		if _, err := tk.Verify(tok); code(err) != api.CodeUnauthenticated {
			t.Errorf("%s: harus unauthenticated, err = %v", name, err)
		}
	}
	if _, err := tk.Verify(good); err != nil {
		t.Fatalf("token sah ditolak: %v", err)
	}
}

func TestPasswordAndPINRules(t *testing.T) {
	for _, tc := range []struct {
		pw string
		ok bool
	}{{"1234567", false}, {"12345678", true}, {strings.Repeat("a", 72), true}, {strings.Repeat("a", 73), false}, {"pässwört", true}} {
		if err := ValidatePassword("password", tc.pw); (err == nil) != tc.ok {
			t.Errorf("ValidatePassword(%q) = %v, ok harap %v", tc.pw, err, tc.ok)
		}
	}
	for _, tc := range []struct {
		pin string
		ok  bool
	}{{"123456", true}, {"12345", false}, {"1234567", false}, {"12345a", false}, {"１２３４５６", false}} {
		if err := ValidatePIN(tc.pin); (err == nil) != tc.ok {
			t.Errorf("ValidatePIN(%q) = %v, ok harap %v", tc.pin, err, tc.ok)
		}
	}

	BcryptCost = 4
	h, err := Hash("rahasia-123")
	if err != nil {
		t.Fatal(err)
	}
	if !CheckHash(h, "rahasia-123") || CheckHash(h, "rahasia-124") || CheckHash("", "rahasia-123") {
		t.Fatal("CheckHash salah")
	}
}

// Hash password/PIN tidak boleh ikut ke JSON apa pun yang dibangun dari baris users.
func TestUserJSONHasNoSecrets(t *testing.T) {
	u := store.User{
		ID: uuid.Must(uuid.NewV7()), Username: "kasir", FullName: "Kasir", Role: store.UserRoleCashier,
		PasswordHash: pgtype.Text{String: "$2a$12$PASSWORDHASH", Valid: true},
		PinHash:      pgtype.Text{String: "$2a$12$PINHASH", Valid: true},
		IsActive:     true,
	}
	au := toAPIUser(u, nil)
	for name, v := range map[string]any{
		"user":  au,
		"me":    api.MeResponse{User: au},
		"token": api.TokenResponse{User: au},
		"list":  api.List[api.User]{Data: []api.User{au}},
	} {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		for _, bad := range []string{"password_hash", "pin_hash", "PASSWORDHASH", "PINHASH", "$2a$"} {
			if strings.Contains(string(b), bad) {
				t.Errorf("%s: JSON memuat %q: %s", name, bad, b)
			}
		}
	}
	if !au.HasPin || au.OutletIDs == nil {
		t.Fatalf("has_pin/outlet_ids salah: %+v", au)
	}
}
