package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"glorypos/server/internal/apperr"
	"glorypos/shared/api"
)

const (
	// AccessTTL: umur access token JWT.
	AccessTTL = 15 * time.Minute
	// RefreshTTL: umur refresh token sejak diterbitkan (setiap refresh menerbitkan token baru).
	RefreshTTL = 30 * 24 * time.Hour

	issuer = "glorypos"
)

// Principal adalah identitas pemanggil yang sudah terverifikasi dari access token.
type Principal struct {
	UserID            uuid.UUID
	Role              string
	OutletIDs         []uuid.UUID
	MustResetPassword bool
}

// CheckOutlet: owner boleh semua outlet; peran lain hanya outlet miliknya (403 outlet_forbidden).
// Cek outlet dilakukan di service, bukan middleware (CLAUDE.md "Keamanan dan peran").
func (p Principal) CheckOutlet(outletID uuid.UUID) error {
	if p.Role == api.RoleOwner || slices.Contains(p.OutletIDs, outletID) {
		return nil
	}
	return apperr.New(api.CodeOutletForbidden, "Anda tidak terdaftar di outlet itu")
}

// HasRole: true bila peran principal salah satu dari roles.
func (p Principal) HasRole(roles ...string) bool {
	return slices.Contains(roles, p.Role)
}

type principalKey struct{}

// WithPrincipal menyimpan principal di konteks (dipakai middleware HTTP).
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// PrincipalFrom mengambil principal dari konteks.
func PrincipalFrom(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok
}

type claims struct {
	Role      string      `json:"role"`
	OutletIDs []uuid.UUID `json:"outlet_ids"`
	MustReset bool        `json:"must_reset_password,omitempty"`
	jwt.RegisteredClaims
}

// Tokens menerbitkan dan memverifikasi access token (JWT HS256).
type Tokens struct {
	secret []byte
	now    func() time.Time
}

// NewTokens membuat Tokens. now = nil berarti time.Now.
func NewTokens(secret string, now func() time.Time) *Tokens {
	if now == nil {
		now = time.Now
	}
	return &Tokens{secret: []byte(secret), now: now}
}

// Issue menerbitkan access token untuk p.
func (t *Tokens) Issue(p Principal) (string, time.Time, error) {
	now := t.now()
	exp := now.Add(AccessTTL)
	outlets := p.OutletIDs
	if outlets == nil {
		outlets = []uuid.UUID{}
	}
	c := claims{
		Role:      p.Role,
		OutletIDs: outlets,
		MustReset: p.MustResetPassword,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    issuer,
			Subject:   p.UserID.String(),
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(exp),
		},
	}
	s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, c).SignedString(t.secret)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("tanda tangan jwt: %w", err)
	}
	return s, exp, nil
}

// Verify memeriksa access token. Token kedaluwarsa = token_expired (klien cukup
// refresh); token rusak/palsu = unauthenticated.
func (t *Tokens) Verify(token string) (Principal, error) {
	if token == "" {
		return Principal{}, apperr.New(api.CodeUnauthenticated, "Perlu login")
	}
	var c claims
	_, err := jwt.ParseWithClaims(token, &c, func(*jwt.Token) (any, error) { return t.secret, nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithIssuer(issuer),
		jwt.WithExpirationRequired(),
		jwt.WithTimeFunc(t.now),
	)
	if err != nil {
		if errors.Is(err, jwt.ErrTokenExpired) {
			return Principal{}, &apperr.Error{Code: api.CodeTokenExpired, Message: "Sesi kedaluwarsa, perbarui token", Cause: err}
		}
		return Principal{}, &apperr.Error{Code: api.CodeUnauthenticated, Message: "Perlu login", Cause: err}
	}
	id, err := uuid.Parse(c.Subject)
	if err != nil || !api.ValidRole(c.Role) {
		return Principal{}, &apperr.Error{Code: api.CodeUnauthenticated, Message: "Perlu login",
			Cause: fmt.Errorf("klaim token tidak valid (sub %q, role %q)", c.Subject, c.Role)}
	}
	return Principal{UserID: id, Role: c.Role, OutletIDs: c.OutletIDs, MustResetPassword: c.MustReset}, nil
}

// newRefreshToken membuat refresh token acak 32 byte (base64url) beserta hash simpannya.
func newRefreshToken() (plain, hash string, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", "", fmt.Errorf("acak refresh token: %w", err)
	}
	plain = base64.RawURLEncoding.EncodeToString(b)
	return plain, hashRefreshToken(plain), nil
}

// hashRefreshToken: SHA-256 hex. Cukup (bukan bcrypt) karena token acak 256 bit.
func hashRefreshToken(plain string) string {
	sum := sha256.Sum256([]byte(plain))
	return hex.EncodeToString(sum[:])
}
