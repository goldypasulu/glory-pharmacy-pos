// Package money memusatkan aturan pembulatan uang Glory POS: uang selalu 2
// desimal, pembulatan half-up (0,5 ke atas), dibulatkan per baris.
// Qty memakai 3 desimal, unit_cost 4 desimal (lihat shared/inventory).
package money

import "github.com/shopspring/decimal"

// Money bulatkan nilai uang ke 2 desimal. Nilai uang di sistem selalu
// non-negatif, jadi "half away from zero" (Round) identik dengan half-up.
func Money(v decimal.Decimal) decimal.Decimal {
	return v.Round(2)
}

// HalfUp umum: bulatkan ke scale desimal, 0,5 selalu ke atas untuk nilai
// non-negatif (bukan ke genap / banker's).
func HalfUp(v decimal.Decimal, scale int32) decimal.Decimal {
	return v.Round(scale)
}

// Line: total satu baris = harga x qty, dibulatkan half-up per baris, bukan
// di akhir total, sesuai aturan data CLAUDE.md.
func Line(linePrice, qty decimal.Decimal) decimal.Decimal {
	return Money(linePrice.Mul(qty))
}

// Qty bulatkan kuantitas (satuan dasar) ke 3 desimal.
func Qty(v decimal.Decimal) decimal.Decimal {
	return v.Round(3)
}

// Cost bulatkan harga pokok per satuan dasar ke 4 desimal.
func Cost(v decimal.Decimal) decimal.Decimal {
	return v.Round(4)
}
