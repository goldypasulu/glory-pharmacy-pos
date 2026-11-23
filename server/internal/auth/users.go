package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"glorypos/server/internal/apperr"
	"glorypos/server/internal/store"
	"glorypos/shared/api"
)

var usernameRe = regexp.MustCompile(`^[A-Za-z0-9._-]{2,50}$`)

func forbidden(msg string) error { return apperr.New(api.CodeForbidden, msg) }

func userNotFound() error { return apperr.New(api.CodeNotFound, "User tidak ditemukan") }

// canManage: owner boleh mengelola siapa saja; admin semua kecuali owner.
func canManage(actor Principal, targetRole string) bool {
	switch actor.Role {
	case api.RoleOwner:
		return true
	case api.RoleAdmin:
		return targetRole != api.RoleOwner
	}
	return false
}

// ListParams adalah parameter GET /users.
type ListParams struct {
	Q              string
	IncludeDeleted bool
	Cursor         string
	Limit          *int // nil = default
}

const (
	defaultLimit = 50
	maxLimit     = 200
)

// ListUsers mengembalikan user berurutan id dengan paging keyset.
func (s *Service) ListUsers(ctx context.Context, p ListParams) (api.List[api.User], error) {
	limit := defaultLimit
	if p.Limit != nil {
		limit = *p.Limit
	}
	if limit < 1 || limit > maxLimit {
		return api.List[api.User]{}, apperr.Validation(fmt.Sprintf("limit harus 1-%d", maxLimit),
			api.ErrorDetail{Field: "limit", Issue: "out_of_range", Expected: fmt.Sprintf("1-%d", maxLimit)})
	}
	var after uuid.NullUUID
	if p.Cursor != "" {
		id, err := decodeCursor(p.Cursor)
		if err != nil {
			return api.List[api.User]{}, apperr.Validation("cursor tidak valid",
				api.ErrorDetail{Field: "cursor", Issue: "invalid_value"})
		}
		after = uuid.NullUUID{UUID: id, Valid: true}
	}
	q := store.New(s.pool)
	rows, err := q.ListUsers(ctx, store.ListUsersParams{
		IncludeDeleted: p.IncludeDeleted,
		Q:              optText(strings.TrimSpace(p.Q)),
		AfterID:        after,
		RowLimit:       int32(limit + 1),
	})
	if err != nil {
		return api.List[api.User]{}, fmt.Errorf("daftar user: %w", err)
	}
	var next *string
	if len(rows) > limit {
		rows = rows[:limit]
		c := encodeCursor(rows[len(rows)-1].ID)
		next = &c
	}
	ids := make([]uuid.UUID, len(rows))
	for i, u := range rows {
		ids[i] = u.ID
	}
	links, err := q.ListOutletIDsForUsers(ctx, ids)
	if err != nil {
		return api.List[api.User]{}, fmt.Errorf("outlet user: %w", err)
	}
	byUser := map[uuid.UUID][]uuid.UUID{}
	for _, l := range links {
		byUser[l.UserID] = append(byUser[l.UserID], l.OutletID)
	}
	out := make([]api.User, len(rows))
	for i, u := range rows {
		out[i] = toAPIUser(u, byUser[u.ID])
	}
	return api.List[api.User]{Data: out, NextCursor: next}, nil
}

func encodeCursor(id uuid.UUID) string { return base64.RawURLEncoding.EncodeToString(id[:]) }

func decodeCursor(c string) (uuid.UUID, error) {
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return uuid.Nil, err
	}
	return uuid.FromBytes(b)
}

// CreateUser membuat user. actor nil = CLI (tanpa batasan peran).
func (s *Service) CreateUser(ctx context.Context, actor *Principal, req api.UserCreateRequest) (api.User, error) {
	req.Username = strings.TrimSpace(req.Username)
	req.FullName = strings.TrimSpace(req.FullName)
	var details []api.ErrorDetail
	if !usernameRe.MatchString(req.Username) {
		details = append(details, api.ErrorDetail{Field: "username", Issue: "invalid_format",
			Expected: "2-50 karakter: huruf, angka, titik, minus, garis bawah"})
	}
	if req.FullName == "" || utf8.RuneCountInString(req.FullName) > 150 {
		details = append(details, api.ErrorDetail{Field: "full_name", Issue: "invalid_length", Expected: "1-150 karakter"})
	}
	if !api.ValidRole(req.Role) {
		details = append(details, api.ErrorDetail{Field: "role", Issue: "invalid_value", Expected: strings.Join(api.Roles, "|")})
	}
	if len(details) > 0 {
		return api.User{}, apperr.Validation("Data user tidak valid", details...)
	}
	var hash pgtype.Text
	if req.Password != nil {
		if err := ValidatePassword("password", *req.Password); err != nil {
			return api.User{}, err
		}
		h, err := Hash(*req.Password)
		if err != nil {
			return api.User{}, err
		}
		hash = pgtype.Text{String: h, Valid: true}
	}
	if actor != nil && !canManage(*actor, req.Role) {
		return api.User{}, forbidden("Hanya owner yang boleh membuat akun owner")
	}
	id := uuid.Nil
	if req.ID != nil {
		id = *req.ID
	}
	if id == uuid.Nil {
		var err error
		if id, err = uuid.NewV7(); err != nil {
			return api.User{}, fmt.Errorf("uuid: %w", err)
		}
	}

	var out api.User
	err := store.WithTx(ctx, s.pool, func(q *store.Queries) error {
		outlets, err := checkOutlets(ctx, q, req.OutletIDs)
		if err != nil {
			return err
		}
		u, err := q.InsertUser(ctx, store.InsertUserParams{
			ID: id, Username: req.Username, FullName: req.FullName, PasswordHash: hash,
			Role: store.UserRole(req.Role), MustResetPassword: true,
		})
		if err != nil {
			return userConflict(err)
		}
		if err := setOutlets(ctx, q, u.ID, outlets); err != nil {
			return err
		}
		if err := audit(ctx, q, actorID(actor), "user_create", u.ID, nil, map[string]any{
			"username": u.Username, "role": u.Role, "outlet_ids": outlets, "password_set": hash.Valid,
		}); err != nil {
			return err
		}
		out = toAPIUser(u, outlets)
		return nil
	})
	return out, err
}

// UpdateUser menerapkan PATCH /users/{id}. updated_at wajib (409 stale_write bila usang).
func (s *Service) UpdateUser(ctx context.Context, actor Principal, id uuid.UUID, req api.UserPatchRequest) (api.User, error) {
	if req.UpdatedAt == nil {
		return api.User{}, apperr.Validation("updated_at wajib diisi",
			api.ErrorDetail{Field: "updated_at", Issue: "required"})
	}
	if req.FullName != nil {
		n := strings.TrimSpace(*req.FullName)
		if n == "" || utf8.RuneCountInString(n) > 150 {
			return api.User{}, apperr.Validation("Nama tidak valid",
				api.ErrorDetail{Field: "full_name", Issue: "invalid_length", Expected: "1-150 karakter"})
		}
		req.FullName = &n
	}
	if req.Role != nil && !api.ValidRole(*req.Role) {
		return api.User{}, apperr.Validation("Peran tidak dikenal",
			api.ErrorDetail{Field: "role", Issue: "invalid_value", Expected: strings.Join(api.Roles, "|")})
	}

	var out api.User
	err := store.WithTx(ctx, s.pool, func(q *store.Queries) error {
		u, err := q.GetUserForUpdate(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return userNotFound()
		}
		if err != nil {
			return fmt.Errorf("cari user: %w", err)
		}
		if !canManage(actor, string(u.Role)) {
			return forbidden("Tidak boleh mengubah akun ini")
		}
		if !u.UpdatedAt.Equal(*req.UpdatedAt) {
			return apperr.New(api.CodeStaleWrite, "Data user sudah diubah orang lain, muat ulang dulu",
				api.ErrorDetail{Field: "updated_at", Issue: "stale",
					Expected: u.UpdatedAt.UTC().Format(time.RFC3339Nano), Actual: req.UpdatedAt.UTC().Format(time.RFC3339Nano)})
		}

		next := store.UpdateUserParams{ID: u.ID, FullName: u.FullName, Role: u.Role, IsActive: u.IsActive}
		if req.FullName != nil {
			next.FullName = *req.FullName
		}
		if req.Role != nil {
			next.Role = store.UserRole(*req.Role)
			if !canManage(actor, *req.Role) {
				return forbidden("Hanya owner yang boleh memberi peran owner")
			}
		}
		if req.IsActive != nil {
			next.IsActive = *req.IsActive
		}
		if actor.UserID == u.ID && (next.Role != u.Role || !next.IsActive) {
			return apperr.BusinessRule("self_lockout", "Tidak boleh mengubah peran atau menonaktifkan akun sendiri")
		}

		before, err := q.ListUserOutletIDs(ctx, u.ID)
		if err != nil {
			return fmt.Errorf("outlet user: %w", err)
		}
		outlets := before
		if req.OutletIDs != nil {
			if outlets, err = checkOutlets(ctx, q, *req.OutletIDs); err != nil {
				return err
			}
		}

		updated, err := q.UpdateUser(ctx, next)
		if err != nil {
			return fmt.Errorf("ubah user: %w", err)
		}
		if req.OutletIDs != nil {
			if err := setOutlets(ctx, q, u.ID, outlets); err != nil {
				return err
			}
		}

		if next.Role != u.Role {
			if err := audit(ctx, q, &actor.UserID, "role_change", u.ID,
				map[string]any{"role": u.Role}, map[string]any{"role": next.Role}); err != nil {
				return err
			}
		}
		b, a := map[string]any{}, map[string]any{}
		if next.FullName != u.FullName {
			b["full_name"], a["full_name"] = u.FullName, next.FullName
		}
		if next.IsActive != u.IsActive {
			b["is_active"], a["is_active"] = u.IsActive, next.IsActive
		}
		if !slices.Equal(before, outlets) {
			b["outlet_ids"], a["outlet_ids"] = before, outlets
		}
		if len(a) > 0 {
			if err := audit(ctx, q, &actor.UserID, "user_update", u.ID, b, a); err != nil {
				return err
			}
		}
		if !next.IsActive && u.IsActive {
			if err := s.revokeAll(ctx, q, u.ID); err != nil {
				return err
			}
		}
		out = toAPIUser(updated, outlets)
		return nil
	})
	return out, err
}

// SetPassword menerapkan PUT /users/{id}/password.
//   - Diri sendiri: wajib current_password; must_reset_password dimatikan; sesi lain tetap.
//   - Owner/admin untuk user lain: password sementara, user wajib menggantinya saat login,
//     semua sesinya dicabut.
func (s *Service) SetPassword(ctx context.Context, actor Principal, id uuid.UUID, req api.PasswordRequest) error {
	self := actor.UserID == id
	if !self && (actor.MustResetPassword || !actor.HasRole(api.RoleOwner, api.RoleAdmin)) {
		return forbidden("Tidak boleh mengganti password user lain")
	}
	if err := ValidatePassword("password", req.Password); err != nil {
		return err
	}
	if self && req.CurrentPassword == nil {
		return apperr.Validation("Password lama wajib diisi",
			api.ErrorDetail{Field: "current_password", Issue: "required"})
	}
	return store.WithTx(ctx, s.pool, func(q *store.Queries) error {
		u, err := q.GetUserForUpdate(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return userNotFound()
		}
		if err != nil {
			return fmt.Errorf("cari user: %w", err)
		}
		if !self && !canManage(actor, string(u.Role)) {
			return forbidden("Tidak boleh mengganti password akun ini")
		}
		if self {
			if !CheckHash(u.PasswordHash.String, *req.CurrentPassword) {
				return apperr.Validation("Password lama salah",
					api.ErrorDetail{Field: "current_password", Issue: "mismatch"})
			}
			if CheckHash(u.PasswordHash.String, req.Password) {
				return apperr.Validation("Password baru harus berbeda dari password lama",
					api.ErrorDetail{Field: "password", Issue: "same_as_current"})
			}
		}
		h, err := Hash(req.Password)
		if err != nil {
			return err
		}
		if _, err := q.SetUserPassword(ctx, store.SetUserPasswordParams{
			ID: u.ID, PasswordHash: pgtype.Text{String: h, Valid: true}, MustResetPassword: !self,
		}); err != nil {
			return fmt.Errorf("simpan password: %w", err)
		}
		action := "password_change"
		if !self {
			action = "password_reset"
			if err := s.revokeAll(ctx, q, u.ID); err != nil {
				return err
			}
		}
		return audit(ctx, q, &actor.UserID, action, u.ID, nil, map[string]any{"must_reset_password": !self})
	})
}

// SetPin menerapkan PUT /users/{id}/pin: diri sendiri, owner/admin (kecuali admin ke
// owner), atau supervisor untuk kasir dan apoteker.
func (s *Service) SetPin(ctx context.Context, actor Principal, id uuid.UUID, req api.PinRequest) error {
	if err := ValidatePIN(req.Pin); err != nil {
		return err
	}
	return store.WithTx(ctx, s.pool, func(q *store.Queries) error {
		u, err := q.GetUserForUpdate(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return userNotFound()
		}
		if err != nil {
			return fmt.Errorf("cari user: %w", err)
		}
		allowed := actor.UserID == id || canManage(actor, string(u.Role)) ||
			(actor.Role == api.RoleSupervisor && (u.Role == store.UserRoleCashier || u.Role == store.UserRolePharmacist))
		if !allowed {
			return forbidden("Tidak boleh mengganti PIN user ini")
		}
		h, err := Hash(req.Pin)
		if err != nil {
			return err
		}
		if _, err := q.SetUserPin(ctx, store.SetUserPinParams{ID: u.ID, PinHash: pgtype.Text{String: h, Valid: true}}); err != nil {
			return fmt.Errorf("simpan PIN: %w", err)
		}
		return audit(ctx, q, &actor.UserID, "pin_set", u.ID, nil, nil)
	})
}

// SetPasswordByUsername dipakai CLI `user:set-password`: password final (tanpa wajib
// ganti), semua sesi lama dicabut.
func (s *Service) SetPasswordByUsername(ctx context.Context, username, password string) error {
	if err := ValidatePassword("password", password); err != nil {
		return err
	}
	h, err := Hash(password)
	if err != nil {
		return err
	}
	return store.WithTx(ctx, s.pool, func(q *store.Queries) error {
		u, err := q.GetUserByUsername(ctx, strings.TrimSpace(username))
		if errors.Is(err, pgx.ErrNoRows) {
			return userNotFound()
		}
		if err != nil {
			return fmt.Errorf("cari user: %w", err)
		}
		if _, err := q.SetUserPassword(ctx, store.SetUserPasswordParams{
			ID: u.ID, PasswordHash: pgtype.Text{String: h, Valid: true}, MustResetPassword: false,
		}); err != nil {
			return fmt.Errorf("simpan password: %w", err)
		}
		if err := s.revokeAll(ctx, q, u.ID); err != nil {
			return err
		}
		return audit(ctx, q, nil, "password_set", u.ID, nil, map[string]any{"via": "cli"})
	})
}

func (s *Service) revokeAll(ctx context.Context, q *store.Queries, userID uuid.UUID) error {
	now := s.now().UTC()
	if _, err := q.RevokeUserRefreshTokens(ctx, store.RevokeUserRefreshTokensParams{RevokedAt: &now, UserID: userID}); err != nil {
		return fmt.Errorf("cabut sesi user: %w", err)
	}
	return nil
}

// checkOutlets membuang duplikat, mengurutkan, dan memastikan semua outlet ada.
func checkOutlets(ctx context.Context, q *store.Queries, ids []uuid.UUID) ([]uuid.UUID, error) {
	out := slices.Clone(ids)
	slices.SortFunc(out, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	out = slices.Compact(out)
	if out == nil {
		out = []uuid.UUID{}
	}
	if len(out) == 0 {
		return out, nil
	}
	n, err := q.CountActiveOutlets(ctx, out)
	if err != nil {
		return nil, fmt.Errorf("cek outlet: %w", err)
	}
	if int(n) != len(out) {
		return nil, apperr.Validation("Outlet tidak ditemukan",
			api.ErrorDetail{Field: "outlet_ids", Issue: "not_found"})
	}
	return out, nil
}

// setOutlets menyamakan user_outlets dengan ids (yang hilang di-soft-delete).
func setOutlets(ctx context.Context, q *store.Queries, userID uuid.UUID, ids []uuid.UUID) error {
	if err := q.SoftDeleteUserOutletsExcept(ctx, store.SoftDeleteUserOutletsExceptParams{UserID: userID, Keep: ids}); err != nil {
		return fmt.Errorf("lepas outlet user: %w", err)
	}
	for _, o := range ids {
		if err := q.UpsertUserOutlet(ctx, store.UpsertUserOutletParams{UserID: userID, OutletID: o}); err != nil {
			return fmt.Errorf("pasang outlet user: %w", err)
		}
	}
	return nil
}

// userConflict mengubah pelanggaran unique pada users menjadi 409 dengan field yang jelas.
func userConflict(err error) error {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		field := "username"
		if pg.ConstraintName == "users_pkey" {
			field = "id"
		}
		return &apperr.Error{Code: api.CodeConflict, Message: "User sudah ada",
			Details: []api.ErrorDetail{{Field: field, Issue: "already_exists"}}, Cause: err}
	}
	return fmt.Errorf("simpan user: %w", err)
}

func actorID(p *Principal) *uuid.UUID {
	if p == nil {
		return nil
	}
	return &p.UserID
}

// audit menulis audit_logs untuk entity user. actor nil = CLI/sistem. Jangan pernah
// memasukkan hash password/PIN ke before/after.
func audit(ctx context.Context, q *store.Queries, actor *uuid.UUID, action string, userID uuid.UUID, before, after any) error {
	enc := func(v any) ([]byte, error) {
		if v == nil {
			return nil, nil
		}
		return json.Marshal(v)
	}
	b, err := enc(before)
	if err != nil {
		return fmt.Errorf("audit before: %w", err)
	}
	a, err := enc(after)
	if err != nil {
		return fmt.Errorf("audit after: %w", err)
	}
	var uid uuid.NullUUID
	if actor != nil {
		uid = uuid.NullUUID{UUID: *actor, Valid: true}
	}
	if err := q.InsertAuditLog(ctx, store.InsertAuditLogParams{
		UserID: uid, Action: action, Entity: "user",
		EntityID: uuid.NullUUID{UUID: userID, Valid: true}, Before: b, After: a,
	}); err != nil {
		return fmt.Errorf("audit %s: %w", action, err)
	}
	return nil
}
