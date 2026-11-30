package money

import (
	"testing"

	"github.com/shopspring/decimal"
)

func d(s string) decimal.Decimal { return decimal.RequireFromString(s) }

func TestMoneyHalfUp(t *testing.T) {
	cases := []struct{ in, want string }{
		{"12500.125", "12500.13"}, // 0,5 ke atas, bukan ke genap
		{"12500.124999", "12500.12"},
		{"9.995", "10.00"},
		{"0.005", "0.01"},
		{"7", "7.00"},
	}
	for _, c := range cases {
		if got := Money(d(c.in)); !got.Equal(d(c.want)) {
			t.Errorf("Money(%s) = %s, ingin %s", c.in, got, c.want)
		}
	}
}

func TestLineDibulatkanPerBaris(t *testing.T) {
	// Harga 1001.5 x qty 3 = 3004.5 -> 3004.50 (half-up, 2 desimal).
	got := Line(d("1001.5"), d("3"))
	if !got.Equal(d("3004.50")) {
		t.Errorf("Line = %s, ingin 3004.50", got)
	}
	// Pembulatan per baris: total dari baris yang dibulatkan, bukan
	// pembulatan jumlah mentah.
	barisan := Line(d("10.015"), d("1"))
	if !barisan.Equal(d("10.02")) {
		t.Errorf("baris = %s, ingin 10.02", barisan)
	}
}

func TestQtyDanCost(t *testing.T) {
	if got := Qty(d("1.2345")); !got.Equal(d("1.235")) {
		t.Errorf("Qty = %s, ingin 1.235 (3 desimal)", got)
	}
	if got := Cost(d("1234.56789")); !got.Equal(d("1234.5679")) {
		t.Errorf("Cost = %s, ingin 1234.5679 (4 desimal)", got)
	}
}
