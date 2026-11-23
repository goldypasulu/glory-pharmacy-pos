// Package master: service data master (outlet, pengaturan, data referensi, partner, barang).
//
// Aturan bersama: PATCH wajib membawa updated_at (409 stale_write bila usang), pelanggaran
// unique index = 409 conflict dengan details[0].field, panjang teks divalidasi di sini
// (bukan dibiarkan jadi 500 dari PostgreSQL), dan DELETE = soft delete.
package master

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"glorypos/server/internal/apperr"
	"glorypos/server/internal/auth"
	"glorypos/server/internal/store"
	"glorypos/shared/api"
)

// Service menjalankan operasi data master.
type Service struct{ pool *pgxpool.Pool }

// NewService membuat Service.
func NewService(pool *pgxpool.Pool) *Service { return &Service{pool: pool} }

// ListParams adalah parameter umum GET daftar.
type ListParams struct {
	Q              string
	Cursor         string
	Limit          *int
	IncludeDeleted bool
}

const (
	defaultLimit = 50
	maxLimit     = 200
)

// ---- validasi ----

type validator struct{ details []api.ErrorDetail }

func (v *validator) add(field, issue, expected string) {
	v.details = append(v.details, api.ErrorDetail{Field: field, Issue: issue, Expected: expected})
}

func (v *validator) err() error {
	if len(v.details) == 0 {
		return nil
	}
	return apperr.Validation("Data tidak valid", v.details...)
}

// req: teks wajib, dipangkas, 1..max karakter.
func (v *validator) req(field, s string, max int) string {
	s = strings.TrimSpace(s)
	if s == "" {
		v.add(field, "required", "")
	} else if utf8.RuneCountInString(s) > max {
		v.add(field, "too_long", fmt.Sprintf("<= %d karakter", max))
	}
	return s
}

// opt: teks opsional; kosong = NULL. max <= 0 berarti tanpa batas (kolom text).
func (v *validator) opt(field string, s *string, max int) pgtype.Text {
	if s == nil {
		return pgtype.Text{}
	}
	t := strings.TrimSpace(*s)
	if t == "" {
		return pgtype.Text{}
	}
	if max > 0 && utf8.RuneCountInString(t) > max {
		v.add(field, "too_long", fmt.Sprintf("<= %d karakter", max))
	}
	return pgtype.Text{String: t, Valid: true}
}

// patchText menerapkan field PATCH nullable: tidak dikirim = nilai lama.
func (v *validator) patchText(field string, o api.Opt[string], cur pgtype.Text, max int) pgtype.Text {
	if !o.Set {
		return cur
	}
	return v.opt(field, o.Value, max)
}

func (v *validator) oneOf(field, s string, allowed []string) {
	for _, a := range allowed {
		if a == s {
			return
		}
	}
	v.add(field, "invalid_value", strings.Join(allowed, "|"))
}

// ---- paging keyset (name, id) ----

type cursor struct {
	Name string    `json:"n"`
	ID   uuid.UUID `json:"i"`
}

func encodeCursor(name string, id uuid.UUID) string {
	b, _ := json.Marshal(cursor{name, id})
	return base64.RawURLEncoding.EncodeToString(b)
}

type page struct {
	limit     int
	q         pgtype.Text
	afterName pgtype.Text
	afterID   uuid.NullUUID
}

// newPage memvalidasi limit dan cursor. q dipakai sebagai pola ILIKE "contains" (karakter
// khusus LIKE di-escape agar "50%" mencari teks harfiah).
func newPage(p ListParams) (page, error) {
	pg := page{limit: defaultLimit}
	if p.Limit != nil {
		pg.limit = *p.Limit
	}
	if pg.limit < 1 || pg.limit > maxLimit {
		return pg, apperr.Validation(fmt.Sprintf("limit harus 1-%d", maxLimit),
			api.ErrorDetail{Field: "limit", Issue: "out_of_range", Expected: fmt.Sprintf("1-%d", maxLimit)})
	}
	if q := strings.TrimSpace(p.Q); q != "" {
		esc := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q)
		pg.q = pgtype.Text{String: "%" + esc + "%", Valid: true}
	}
	if p.Cursor != "" {
		var c cursor
		b, err := base64.RawURLEncoding.DecodeString(p.Cursor)
		if err == nil {
			err = json.Unmarshal(b, &c)
		}
		if err != nil || c.ID == uuid.Nil {
			return pg, apperr.Validation("cursor tidak valid", api.ErrorDetail{Field: "cursor", Issue: "invalid_value"})
		}
		pg.afterName = pgtype.Text{String: c.Name, Valid: true}
		pg.afterID = uuid.NullUUID{UUID: c.ID, Valid: true}
	}
	return pg, nil
}

// trim memotong baris kelebihan (kueri meminta limit+1) dan membuat next_cursor.
func trim[T any](rows []T, limit int, key func(T) (string, uuid.UUID)) ([]T, *string) {
	if len(rows) <= limit {
		return rows, nil
	}
	rows = rows[:limit]
	c := encodeCursor(key(rows[len(rows)-1]))
	return rows, &c
}

// canSeeDeleted: include_deleted hanya untuk owner/admin (kontrak bagian 1).
func canSeeDeleted(p auth.Principal, want bool) (bool, error) {
	if want && !p.HasRole(api.RoleOwner, api.RoleAdmin) {
		return false, apperr.New(api.CodeForbidden, "include_deleted hanya untuk owner atau admin")
	}
	return want, nil
}

// ---- error database -> error kontrak ----

// uniqueFields memetakan nama unique index ke nama field di JSON.
var uniqueFields = map[string]string{
	"outlets_code_active":         "code",
	"item_groups_name_active":     "name",
	"item_categories_name_active": "name",
	"brands_name_active":          "name",
	"units_name_active":           "name",
	"expense_categories_active":   "name",
	"partners_code_active":        "code",
	"items_code_active":           "code",
	"item_units_barcode":          "barcode",
	"item_units_active":           "unit_id",
	"item_prices_key":             "price_level",
	"settings_scope_key":          "key",
}

// writeErr memetakan pelanggaran constraint saat menulis:
//   - 23505 (unique) -> 409 conflict, details[0].field dari uniqueFields (atau "id" untuk primary key)
//   - 23503 (foreign key) -> 400 validation_failed pada kolom yang merujuk data yang tidak ada
//   - 23514 (check) -> 400 validation_failed
//
// Error lain dikembalikan apa adanya (jadi 500 / 503 lewat Classify).
func writeErr(err error, what string) error {
	var pg *pgconn.PgError
	if !errors.As(err, &pg) {
		return fmt.Errorf("%s: %w", what, err)
	}
	switch pg.Code {
	case "23505":
		field := uniqueFields[pg.ConstraintName]
		if strings.HasSuffix(pg.ConstraintName, "_pkey") {
			field = "id"
		}
		if field == "" {
			field = "(unik)"
		}
		return &apperr.Error{Code: api.CodeConflict, Message: what + ": nilai sudah dipakai",
			Details: []api.ErrorDetail{{Field: field, Issue: "already_exists"}}, Cause: err}
	case "23503":
		col := strings.TrimSuffix(strings.TrimPrefix(pg.ConstraintName, pg.TableName+"_"), "_fkey")
		return &apperr.Error{Code: api.CodeValidationFailed, Message: what + ": data rujukan tidak ditemukan",
			Details: []api.ErrorDetail{{Field: col, Issue: "not_found"}}, Cause: err}
	case "23514":
		return &apperr.Error{Code: api.CodeValidationFailed, Message: what + ": nilai melanggar aturan data",
			Details: []api.ErrorDetail{{Issue: "check_violation"}}, Cause: err}
	}
	return fmt.Errorf("%s: %w", what, err)
}

func notFound(what string) error { return apperr.New(api.CodeNotFound, what+" tidak ditemukan") }

// staleOrMissing dipanggil saat UPDATE ... WHERE updated_at = $x tidak mengubah baris:
// baris tidak ada (404) atau sudah diubah orang lain (409 stale_write).
func staleOrMissing(exists func() error, what string, expected, actual time.Time) error {
	if err := exists(); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return notFound(what)
		}
		return fmt.Errorf("cek %s: %w", what, err)
	}
	return apperr.New(api.CodeStaleWrite, what+" sudah diubah orang lain, muat ulang dulu",
		api.ErrorDetail{Field: "updated_at", Issue: "stale",
			Expected: actual.UTC().Format(time.RFC3339Nano), Actual: expected.UTC().Format(time.RFC3339Nano)})
}

func needUpdatedAt(at *time.Time) error {
	if at == nil {
		return apperr.Validation("updated_at wajib diisi", api.ErrorDetail{Field: "updated_at", Issue: "required"})
	}
	return nil
}

// ---- util ----

func newID(given *uuid.UUID) (uuid.UUID, error) {
	if given != nil && *given != uuid.Nil {
		return *given, nil
	}
	id, err := uuid.NewV7()
	if err != nil {
		return uuid.Nil, fmt.Errorf("uuid: %w", err)
	}
	return id, nil
}

func strPtr(t pgtype.Text) *string {
	if !t.Valid {
		return nil
	}
	s := t.String
	return &s
}

func uuidPtr(n uuid.NullUUID) *uuid.UUID {
	if !n.Valid {
		return nil
	}
	u := n.UUID
	return &u
}

func nullUUID(u *uuid.UUID) uuid.NullUUID {
	if u == nil {
		return uuid.NullUUID{}
	}
	return uuid.NullUUID{UUID: *u, Valid: true}
}

func patchUUID(o api.Opt[uuid.UUID], cur uuid.NullUUID) uuid.NullUUID {
	if !o.Set {
		return cur
	}
	return nullUUID(o.Value)
}

func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

// audit menulis audit_logs. before/after tidak boleh memuat rahasia.
func audit(ctx context.Context, q *store.Queries, actor auth.Principal, action, entity string, entityID uuid.UUID, before, after any) error {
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
	if err := q.InsertAuditLog(ctx, store.InsertAuditLogParams{
		UserID: uuid.NullUUID{UUID: actor.UserID, Valid: true}, Action: action, Entity: entity,
		EntityID: uuid.NullUUID{UUID: entityID, Valid: true}, Before: b, After: a,
	}); err != nil {
		return fmt.Errorf("audit %s: %w", action, err)
	}
	return nil
}
