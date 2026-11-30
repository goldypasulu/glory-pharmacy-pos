// Package page: pembantu paging keyset dan pencarian untuk daftar API.
package page

import (
	"encoding/base64"
	"encoding/json"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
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
