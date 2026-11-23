// Package auth: login, sesi (access + refresh token), dan pengelolaan user.
//
// Aturan yang dijaga di sini (bukan di HTTP): pesan login gagal selalu sama,
// rotasi refresh token dengan deteksi pemakaian ulang, perlindungan akun owner,
// dan audit log untuk password/peran.
package auth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"glorypos/server/internal/apperr"
	"glorypos/server/internal/store"
	"glorypos/shared/api"
)

// Service menjalankan login, sesi, dan pengelolaan user.
type Service struct {
	pool   *pgxpool.Pool
	tokens *Tokens
	log    *slog.Logger
	now    func() time.Time
}

// NewService membuat Service. log = nil berarti slog.Default(); now = nil berarti time.Now.
// Log memakai konteks permintaan, jadi request_id ikut bila log dibungkus httpapi.NewLogHandler.
func NewService(pool *pgxpool.Pool, tokens *Tokens, log *slog.Logger, now func() time.Time) *Service {
	if log == nil {
		log = slog.Default()
	}
	if now == nil {
		now = time.Now
	}
	return &Service{pool: pool, tokens: tokens, log: log, now: now}
}

// Tokens mengembalikan penerbit/pemeriksa access token (dipakai middleware).
func (s *Service) Tokens() *Tokens { return s.tokens }

func badCredentials() error {
	return apperr.New(api.CodeUnauthenticated, "Username atau password salah")
}

func invalidSession(cause error) error {
	return &apperr.Error{Code: api.CodeUnauthenticated, Message: "Sesi tidak berlaku, silakan login ulang", Cause: cause}
}

// Login memeriksa username + password. User tidak ada, password salah, dan user
// yang belum punya password memberi respons yang sama (401). User nonaktif baru
// diberi tahu (403) setelah passwordnya terbukti benar.
func (s *Service) Login(ctx context.Context, req api.LoginRequest, userAgent string) (api.TokenResponse, error) {
	q := store.New(s.pool)
	u, err := q.GetUserByUsername(ctx, strings.TrimSpace(req.Username))
	if errors.Is(err, pgx.ErrNoRows) {
		CheckHash("", req.Password) // samakan waktu respons
		return api.TokenResponse{}, badCredentials()
	}
	if err != nil {
		return api.TokenResponse{}, fmt.Errorf("cari user: %w", err)
	}
	if !CheckHash(u.PasswordHash.String, req.Password) {
		return api.TokenResponse{}, badCredentials()
	}
	if !u.IsActive {
		return api.TokenResponse{}, apperr.New(api.CodeForbidden, "Akun nonaktif, hubungi admin",
			api.ErrorDetail{Issue: "user_inactive"})
	}
	resp, _, err := s.issue(ctx, q, u, userAgent)
	return resp, err
}

// issue menerbitkan access token + refresh token baru untuk u.
func (s *Service) issue(ctx context.Context, q *store.Queries, u store.User, userAgent string) (api.TokenResponse, uuid.UUID, error) {
	outlets, err := q.ListUserOutletIDs(ctx, u.ID)
	if err != nil {
		return api.TokenResponse{}, uuid.Nil, fmt.Errorf("outlet user: %w", err)
	}
	access, accessExp, err := s.tokens.Issue(Principal{
		UserID: u.ID, Role: string(u.Role), OutletIDs: outlets, MustResetPassword: u.MustResetPassword,
	})
	if err != nil {
		return api.TokenResponse{}, uuid.Nil, err
	}
	plain, hash, err := newRefreshToken()
	if err != nil {
		return api.TokenResponse{}, uuid.Nil, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return api.TokenResponse{}, uuid.Nil, fmt.Errorf("uuid: %w", err)
	}
	refreshExp := s.now().Add(RefreshTTL).UTC()
	err = q.InsertRefreshToken(ctx, store.InsertRefreshTokenParams{
		ID: id, UserID: u.ID, TokenHash: hash, ExpiresAt: refreshExp, UserAgent: optText(truncate(userAgent, 300)),
	})
	if err != nil {
		return api.TokenResponse{}, uuid.Nil, fmt.Errorf("simpan refresh token: %w", err)
	}
	return api.TokenResponse{
		AccessToken:      access,
		AccessExpiresAt:  accessExp.UTC(),
		RefreshToken:     plain,
		RefreshExpiresAt: refreshExp,
		User:             toAPIUser(u, outlets),
	}, id, nil
}

// Refresh menukar refresh token dengan pasangan token baru (rotasi). Token yang
// sudah pernah dirotasi lalu dipakai lagi dianggap bocor: semua sesi user dicabut.
// Peran, outlet, dan status aktif dibaca ulang dari database.
func (s *Service) Refresh(ctx context.Context, plain, userAgent string) (api.TokenResponse, error) {
	if plain == "" {
		return api.TokenResponse{}, invalidSession(errors.New("refresh token kosong"))
	}
	var (
		resp      api.TokenResponse
		rejectErr error // ditolak setelah transaksi commit (pencabutan sesi harus tersimpan)
	)
	err := store.WithTx(ctx, s.pool, func(q *store.Queries) error {
		tok, err := q.GetRefreshTokenForUpdate(ctx, hashRefreshToken(plain))
		if errors.Is(err, pgx.ErrNoRows) {
			rejectErr = invalidSession(errors.New("refresh token tidak dikenal"))
			return nil
		}
		if err != nil {
			return fmt.Errorf("cari refresh token: %w", err)
		}
		now := s.now().UTC()
		switch {
		case tok.RevokedAt != nil && tok.ReplacedBy.Valid:
			n, err := q.RevokeUserRefreshTokens(ctx, store.RevokeUserRefreshTokensParams{RevokedAt: &now, UserID: tok.UserID})
			if err != nil {
				return fmt.Errorf("cabut sesi user: %w", err)
			}
			s.log.WarnContext(ctx, "refresh token lama dipakai ulang; semua sesi user dicabut",
				"user_id", tok.UserID, "token_id", tok.ID, "sesi_dicabut", n)
			rejectErr = invalidSession(errors.New("refresh token sudah dirotasi dipakai ulang"))
			return nil
		case tok.RevokedAt != nil:
			rejectErr = invalidSession(errors.New("refresh token sudah dicabut"))
			return nil
		case !now.Before(tok.ExpiresAt):
			rejectErr = invalidSession(errors.New("refresh token kedaluwarsa"))
			return nil
		}

		u, err := q.GetUser(ctx, tok.UserID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("cari user: %w", err)
		}
		if errors.Is(err, pgx.ErrNoRows) || !u.IsActive || !u.PasswordHash.Valid {
			if _, err := q.RevokeUserRefreshTokens(ctx, store.RevokeUserRefreshTokensParams{RevokedAt: &now, UserID: tok.UserID}); err != nil {
				return fmt.Errorf("cabut sesi user: %w", err)
			}
			rejectErr = invalidSession(errors.New("user dihapus, nonaktif, atau password dicabut"))
			return nil
		}

		var newID uuid.UUID
		resp, newID, err = s.issue(ctx, q, u, userAgent)
		if err != nil {
			return err
		}
		if err := q.RevokeRefreshToken(ctx, store.RevokeRefreshTokenParams{
			RevokedAt: &now, ReplacedBy: uuid.NullUUID{UUID: newID, Valid: true}, ID: tok.ID,
		}); err != nil {
			return fmt.Errorf("rotasi refresh token: %w", err)
		}
		return nil
	})
	if err != nil {
		return api.TokenResponse{}, err
	}
	if rejectErr != nil {
		return api.TokenResponse{}, rejectErr
	}
	return resp, nil
}

// Logout mencabut refresh token milik p. Token yang tidak dikenal atau milik user
// lain diabaikan (respons tetap sukses, tidak membocorkan apa pun).
func (s *Service) Logout(ctx context.Context, p Principal, plain string) error {
	if plain == "" {
		return apperr.Validation("refresh_token wajib diisi",
			api.ErrorDetail{Field: "refresh_token", Issue: "required"})
	}
	return store.WithTx(ctx, s.pool, func(q *store.Queries) error {
		tok, err := q.GetRefreshTokenForUpdate(ctx, hashRefreshToken(plain))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("cari refresh token: %w", err)
		}
		if tok.UserID != p.UserID {
			return nil
		}
		now := s.now().UTC()
		if err := q.RevokeRefreshToken(ctx, store.RevokeRefreshTokenParams{RevokedAt: &now, ID: tok.ID}); err != nil {
			return fmt.Errorf("cabut refresh token: %w", err)
		}
		return nil
	})
}

// Me mengembalikan user pemanggil beserta outletnya.
func (s *Service) Me(ctx context.Context, p Principal) (api.MeResponse, error) {
	q := store.New(s.pool)
	u, err := q.GetUser(ctx, p.UserID)
	if errors.Is(err, pgx.ErrNoRows) {
		return api.MeResponse{}, invalidSession(errors.New("user dari token sudah dihapus"))
	}
	if err != nil {
		return api.MeResponse{}, fmt.Errorf("cari user: %w", err)
	}
	rows, err := q.ListUserOutlets(ctx, u.ID)
	if err != nil {
		return api.MeResponse{}, fmt.Errorf("outlet user: %w", err)
	}
	outlets := make([]api.OutletRef, 0, len(rows))
	ids := make([]uuid.UUID, 0, len(rows))
	for _, o := range rows {
		outlets = append(outlets, api.OutletRef{ID: o.ID, Code: o.Code, Name: o.Name, Timezone: o.Timezone})
		ids = append(ids, o.ID)
	}
	return api.MeResponse{User: toAPIUser(u, ids), Outlets: outlets}, nil
}

// toAPIUser memetakan baris users ke bentuk kontrak. Hash password/PIN tidak pernah ikut.
func toAPIUser(u store.User, outletIDs []uuid.UUID) api.User {
	if outletIDs == nil {
		outletIDs = []uuid.UUID{}
	}
	var legacy *string
	if u.LegacyRef.Valid {
		legacy = &u.LegacyRef.String
	}
	var deleted *time.Time
	if u.DeletedAt != nil {
		d := u.DeletedAt.UTC()
		deleted = &d
	}
	return api.User{
		ID:                u.ID,
		Username:          u.Username,
		FullName:          u.FullName,
		Role:              string(u.Role),
		MustResetPassword: u.MustResetPassword,
		IsActive:          u.IsActive,
		HasPin:            u.PinHash.Valid,
		LegacyRef:         legacy,
		CreatedAt:         u.CreatedAt.UTC(),
		UpdatedAt:         u.UpdatedAt.UTC(),
		DeletedAt:         deleted,
		OutletIDs:         outletIDs,
	}
}

func optText(s string) pgtype.Text {
	return pgtype.Text{String: s, Valid: s != ""}
}

// truncate memotong s menjadi paling banyak n byte UTF-8 valid (header bisa berisi
// byte sembarang, dan PostgreSQL menolak teks yang bukan UTF-8).
func truncate(s string, n int) string {
	if len(s) > n {
		s = s[:n]
	}
	return strings.ToValidUTF8(s, "")
}
