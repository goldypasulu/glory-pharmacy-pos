// Package page: pembantu paging keyset dan pencarian untuk daftar API.
package page

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"glorypos/server/internal/apperr"
	"glorypos/shared/api"
)

// Like mengubah teks pencarian menjadi pola ILIKE "mengandung"; %, _, dan \ di-escape agar dicari harfiah.
// Teks kosong = tidak memfilter (Valid false).
func Like(q string) pgtype.Text {
	q = strings.TrimSpace(q)
	if q == "" {
		return pgtype.Text{}
	}
	return pgtype.Text{String: "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q) + "%", Valid: true}
}

type cursor struct {
	Name string    `json:"n"`
	ID   uuid.UUID `json:"i"`
}

// Encode membuat cursor buram dari kunci (nama, id) baris terakhir.
func Encode(name string, id uuid.UUID) string {
	b, _ := json.Marshal(cursor{name, id})
	return base64.RawURLEncoding.EncodeToString(b)
}

// Decode membaca cursor; ok = false bila rusak.
func Decode(s string) (name string, id uuid.UUID, ok bool) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return "", uuid.Nil, false
	}
	var c cursor
	if json.Unmarshal(b, &c) != nil || c.ID == uuid.Nil {
		return "", uuid.Nil, false
	}
	return c.Name, c.ID, true
}

type timeCursor struct {
	At time.Time `json:"t"`
	ID uuid.UUID `json:"i"`
}

// EncodeTime membuat cursor (waktu, id) untuk daftar yang diurut terbaru dulu.
func EncodeTime(at time.Time, id uuid.UUID) string {
	b, _ := json.Marshal(timeCursor{At: at.UTC(), ID: id})
	return base64.RawURLEncoding.EncodeToString(b)
}

// DecodeTime membaca cursor waktu; ok = false bila rusak.
func DecodeTime(s string) (time.Time, uuid.UUID, bool) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return time.Time{}, uuid.Nil, false
	}
	var c timeCursor
	if json.Unmarshal(b, &c) != nil || c.ID == uuid.Nil {
		return time.Time{}, uuid.Nil, false
	}
	return c.At, c.ID, true
}

// DateRange mengubah from/to (tanggal bisnis YYYY-MM-DD, keduanya inklusif, menurut zona waktu outlet) menjadi
// [from, to) dalam waktu absolut. Kosong = 30 hari terakhir sampai hari ini.
func DateRange(nowLocal time.Time, loc *time.Location, from, to string) (time.Time, time.Time, error) {
	parse := func(field, s string, def time.Time) (time.Time, error) {
		if s == "" {
			return def, nil
		}
		t, err := time.ParseInLocation("2006-01-02", s, loc)
		if err != nil {
			return time.Time{}, apperr.Validation(field+" harus tanggal YYYY-MM-DD", api.ErrorDetail{Field: field, Issue: "invalid_value", Expected: "YYYY-MM-DD"})
		}
		return t, nil
	}
	midnight := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, loc)
	f, err := parse("from", from, midnight.AddDate(0, 0, -30))
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	t, err := parse("to", to, midnight)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	if t.Before(f) {
		return time.Time{}, time.Time{}, apperr.Validation("to tidak boleh sebelum from", api.ErrorDetail{Field: "to", Issue: "before_from"})
	}
	return f.UTC(), t.AddDate(0, 0, 1).UTC(), nil
}
