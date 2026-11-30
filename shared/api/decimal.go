package api

import (
	"encoding/json"
	"fmt"

	"github.com/shopspring/decimal"
)

// Tipe desimal kontrak (docs/API_CONTRACT.md bagian 1): di JSON selalu string dengan
// skala tetap ("12500.00"), tidak pernah angka JSON. shopspring/decimal memangkas nol
// di belakang saat String(), jadi tipe ini yang menjamin bentuk keluarannya.
// Input yang lebih presisi dari skalanya ditolak, bukan dibulatkan diam-diam.

// Money: uang, 2 desimal.
type Money struct{ decimal.Decimal }

// Qty: kuantitas dan konversi satuan, 3 desimal.
type Qty struct{ decimal.Decimal }

// Cost: harga pokok per satuan dasar, 4 desimal.
type Cost struct{ decimal.Decimal }

// Pct: persen (diskon), 4 desimal.
type Pct struct{ decimal.Decimal }

func marshalFixed(d decimal.Decimal, scale int32) ([]byte, error) {
	return json.Marshal(d.StringFixed(scale))
}

func unmarshalFixed(b []byte, scale int32, name string) (decimal.Decimal, error) {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return decimal.Zero, fmt.Errorf("%s harus string desimal, mis. %q", name, decimal.Zero.StringFixed(scale))
	}
	d, err := decimal.NewFromString(s)
	if err != nil {
		return decimal.Zero, fmt.Errorf("%s bukan angka desimal: %q", name, s)
	}
	if d.Exponent() < -scale && !d.Equal(d.Round(scale)) {
		return decimal.Zero, fmt.Errorf("%s maksimal %d desimal: %q", name, scale, s)
	}
	return d.Round(scale), nil
}

func (m Money) MarshalJSON() ([]byte, error) { return marshalFixed(m.Decimal, 2) }
func (q Qty) MarshalJSON() ([]byte, error)   { return marshalFixed(q.Decimal, 3) }
func (c Cost) MarshalJSON() ([]byte, error)  { return marshalFixed(c.Decimal, 4) }
func (p Pct) MarshalJSON() ([]byte, error)   { return marshalFixed(p.Decimal, 4) }

func (m *Money) UnmarshalJSON(b []byte) (err error) {
	m.Decimal, err = unmarshalFixed(b, 2, "uang")
	return err
}

func (q *Qty) UnmarshalJSON(b []byte) (err error) {
	q.Decimal, err = unmarshalFixed(b, 3, "qty")
	return err
}

func (c *Cost) UnmarshalJSON(b []byte) (err error) {
	c.Decimal, err = unmarshalFixed(b, 4, "biaya")
	return err
}

func (p *Pct) UnmarshalJSON(b []byte) (err error) {
	p.Decimal, err = unmarshalFixed(b, 4, "persen")
	return err
}

// Opt membedakan field PATCH yang tidak dikirim (Set false) dari yang dikirim null
// (Set true, Value nil) dan yang dikirim berisi. Dipakai untuk kolom yang boleh dikosongkan.
type Opt[T any] struct {
	Set   bool
	Value *T
}

func (o *Opt[T]) UnmarshalJSON(b []byte) error {
	o.Set = true
	if string(b) == "null" {
		o.Value = nil
		return nil
	}
	var v T
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	o.Value = &v
	return nil
}

// IsZero: field yang tidak di-set dihilangkan oleh encoding/json (tag omitzero, Go 1.24+).
func (o Opt[T]) IsZero() bool { return !o.Set }

// MarshalJSON: Set tanpa nilai = null (kosongkan); Set dengan nilai = nilainya.
func (o Opt[T]) MarshalJSON() ([]byte, error) {
	if o.Value == nil {
		return []byte("null"), nil
	}
	return json.Marshal(*o.Value)
}
