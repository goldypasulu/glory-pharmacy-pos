// Package sales: posting penjualan, retur, dan void; baca nota.
//
// Server memvalidasi aritmatika nota (kontrak bagian 5) dan menghitung sendiri HPP, nomor, dan kasir.
// Harga jual tidak dicocokkan dengan daftar harga: kasir/apoteker boleh menetapkan harga dan diskon.
package sales

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"glorypos/server/internal/apperr"
	"glorypos/shared/api"
	"glorypos/shared/money"
)

const (
	maxLines      = 300
	maxFutureSkew = 24 * time.Hour
)

var (
	hundred  = decimal.NewFromInt(100)
	maxMoney = decimal.RequireFromString("9999999999999.99") // numeric(18,2) punya 16 digit; sisakan ruang
	maxQty   = decimal.RequireFromString("999999999999.999")
)

type vd struct{ details []api.ErrorDetail }

func (v *vd) add(field, issue, expected string) {
	v.details = append(v.details, api.ErrorDetail{Field: field, Issue: issue, Expected: expected})
}

func (v *vd) addMismatch(field, issue string, expected, actual decimal.Decimal, scale int32) {
	v.details = append(v.details, api.ErrorDetail{Field: field, Issue: issue,
		Expected: expected.StringFixed(scale), Actual: actual.StringFixed(scale)})
}

func (v *vd) err() error {
	if len(v.details) == 0 {
		return nil
	}
	return apperr.Validation("Data nota tidak valid", v.details...)
}

func (v *vd) money(field string, m api.Money, allowNegative bool) {
	switch {
	case m.Abs().GreaterThan(maxMoney):
		v.add(field, "out_of_range", "")
	case !allowNegative && m.IsNegative():
		v.add(field, "negative", ">= 0")
	}
}

func (v *vd) text(field string, s *string, max int) *string {
	if s == nil {
		return nil
	}
	t := strings.TrimSpace(*s)
	if t == "" {
		return nil
	}
	if max > 0 && utf8.RuneCountInString(t) > max {
		v.add(field, "too_long", fmt.Sprintf("<= %d karakter", max))
	}
	return &t
}

func oneOf(s string, list []string) bool { return slices.Contains(list, s) }

// doc adalah permintaan yang sudah divalidasi dan dinormalkan (teks dipangkas, baris diberi nomor).
type doc struct {
	req      api.SaleCreateRequest
	dueDate  *time.Time // tanggal saja (UTC 00:00)
	lines    []api.SaleLineInput
	payments []api.SalePaymentInput
}

// validateStatic memeriksa semua aturan yang tidak butuh database. now = waktu server.
func validateStatic(req api.SaleCreateRequest, now time.Time) (*doc, error) {
	var v vd
	d := &doc{req: req}
	isReturn := req.Type == "return"

	if req.ID == uuid.Nil {
		v.add("id", "required", "UUIDv7 dari klien")
	}
	if req.OutletID == uuid.Nil {
		v.add("outlet_id", "required", "")
	}
	if !oneOf(req.Type, api.SaleTypes) {
		v.add("type", "invalid_value", strings.Join(api.SaleTypes, "|"))
	}
	switch {
	case req.OccurredAt.IsZero():
		v.add("occurred_at", "required", "")
	case req.OccurredAt.After(now.Add(maxFutureSkew)):
		v.add("occurred_at", "too_far_future", "tidak lebih dari 24 jam ke depan")
	}
	d.req.PrescriptionNo = v.text("prescription_no", req.PrescriptionNo, 100)
	d.req.PatientName = v.text("patient_name", req.PatientName, 150)
	d.req.PatientAddress = v.text("patient_address", req.PatientAddress, 0)
	d.req.PatientPhone = v.text("patient_phone", req.PatientPhone, 50)
	d.req.Notes = v.text("notes", req.Notes, 0)

	switch {
	case isReturn && req.RefSaleID == nil:
		v.add("ref_sale_id", "required", "nota asal yang diretur")
	case !isReturn && req.RefSaleID != nil:
		v.add("ref_sale_id", "not_allowed", "hanya untuk type return")
	}

	// ---- baris ----
	if len(req.Lines) == 0 {
		v.add("lines", "required", "minimal satu baris")
	}
	if len(req.Lines) > maxLines {
		v.add("lines", "too_many", fmt.Sprintf("<= %d baris", maxLines))
	}
	sum := decimal.Zero
	seenRef := map[uuid.UUID]bool{}
	for i, l := range req.Lines {
		f := func(n string) string { return fmt.Sprintf("lines[%d].%s", i, n) }
		if l.ItemID == uuid.Nil {
			v.add(f("item_id"), "required", "")
		}
		if l.UnitID == uuid.Nil {
			v.add(f("unit_id"), "required", "")
		}
		if !l.Qty.IsPositive() {
			v.add(f("qty"), "not_positive", "> 0")
		}
		if !l.Conversion.IsPositive() {
			v.add(f("conversion"), "not_positive", "> 0")
		}
		if l.Qty.GreaterThan(maxQty) || l.QtyBase.GreaterThan(maxQty) {
			v.add(f("qty"), "out_of_range", "")
		}
		if l.Qty.IsPositive() && l.Conversion.IsPositive() {
			if want := money.Qty(l.Qty.Mul(l.Conversion.Decimal)); !l.QtyBase.Equal(want) {
				v.addMismatch(f("qty_base"), "qty_base_mismatch", want, l.QtyBase.Decimal, 3)
			}
		}
		v.money(f("price"), l.Price, false)
		v.money(f("discount_amount"), l.DiscountAmount, false)
		v.money(f("tax"), l.Tax, false)
		if l.DiscountPct.IsNegative() || l.DiscountPct.GreaterThan(hundred) {
			v.add(f("discount_pct"), "out_of_range", "0..100")
		}
		want := money.Money(l.Qty.Mul(l.Price.Decimal).Sub(l.DiscountAmount.Decimal).Add(l.Tax.Decimal))
		switch {
		case want.IsNegative():
			v.add(f("total"), "negative", "diskon melebihi nilai baris")
		case !l.Total.Equal(want):
			v.addMismatch(f("total"), "total_mismatch", want, l.Total.Decimal, 2)
		}
		sum = sum.Add(l.Total.Decimal)

		if isReturn {
			switch {
			case l.RefLineID == nil:
				v.add(f("ref_line_id"), "required", "baris nota asal")
			case seenRef[*l.RefLineID]:
				v.add(f("ref_line_id"), "duplicate", "satu baris retur per baris nota asal")
			default:
				seenRef[*l.RefLineID] = true
			}
		} else if l.RefLineID != nil {
			v.add(f("ref_line_id"), "not_allowed", "hanya untuk type return")
		}
		d.lines = append(d.lines, l)
	}

	// ---- header ----
	for _, m := range []struct {
		f string
		v api.Money
	}{{"discount", req.Discount}, {"tax", req.Tax}, {"other_cost", req.OtherCost}, {"cash_tendered", req.CashTendered},
		{"change_amount", req.ChangeAmount}, {"credit_amount", req.CreditAmount}} {
		v.money(m.f, m.v, false)
	}
	v.money("rounding", req.Rounding, true) // pembulatan boleh negatif
	v.money("subtotal", req.Subtotal, false)
	v.money("total", req.Total, false)
	if !req.Subtotal.Equal(sum) {
		v.addMismatch("subtotal", "sum_mismatch", sum, req.Subtotal.Decimal, 2)
	}
	wantTotal := req.Subtotal.Sub(req.Discount.Decimal).Add(req.Tax.Decimal).Add(req.OtherCost.Decimal).Add(req.Rounding.Decimal)
	if !req.Total.Equal(wantTotal) {
		v.addMismatch("total", "sum_mismatch", wantTotal, req.Total.Decimal, 2)
	}

	// ---- pembayaran ----
	paySum, cashSum, creditSum := decimal.Zero, decimal.Zero, decimal.Zero
	for i, p := range req.Payments {
		f := func(n string) string { return fmt.Sprintf("payments[%d].%s", i, n) }
		if !oneOf(p.Method, api.PaymentMethods) {
			v.add(f("method"), "invalid_value", strings.Join(api.PaymentMethods, "|"))
		}
		if !p.Amount.IsPositive() {
			v.add(f("amount"), "not_positive", "> 0")
		}
		v.money(f("amount"), p.Amount, true)
		p.Reference = v.text(f("reference"), p.Reference, 150)
		paySum = paySum.Add(p.Amount.Decimal)
		switch p.Method {
		case "cash":
			cashSum = cashSum.Add(p.Amount.Decimal)
		case "credit":
			creditSum = creditSum.Add(p.Amount.Decimal)
		}
		d.payments = append(d.payments, p)
	}
	if !paySum.Equal(req.Total.Decimal) {
		v.addMismatch("payments", "sum_mismatch", req.Total.Decimal, paySum, 2)
	}
	if isReturn {
		// Retur: uang keluar dicatat sebagai pembayaran; tidak ada uang diterima/kembalian/piutang baru.
		for f, m := range map[string]api.Money{"cash_tendered": req.CashTendered, "change_amount": req.ChangeAmount, "credit_amount": req.CreditAmount} {
			if !m.IsZero() {
				v.add(f, "must_be_zero_for_return", "0.00")
			}
		}
	} else {
		if want := req.CashTendered.Sub(req.ChangeAmount.Decimal); !cashSum.Equal(want) {
			v.addMismatch("cash_tendered", "cash_mismatch", cashSum, want, 2)
		}
		if !req.CreditAmount.Equal(creditSum) {
			v.addMismatch("credit_amount", "sum_mismatch", creditSum, req.CreditAmount.Decimal, 2)
		}
		if req.CreditAmount.IsPositive() {
			if req.CustomerID == nil {
				v.add("customer_id", "required_for_credit", "piutang butuh pelanggan")
			}
			if req.DueDate == nil {
				v.add("due_date", "required_for_credit", "YYYY-MM-DD")
			}
		}
	}
	if req.DueDate != nil {
		t, err := time.Parse("2006-01-02", *req.DueDate)
		if err != nil {
			v.add("due_date", "invalid_value", "YYYY-MM-DD")
		}
		d.dueDate = &t
	}
	if err := v.err(); err != nil {
		return nil, err
	}
	return d, nil
}

// ---- bentuk kanonik untuk membandingkan POST ulang (idempotensi) ----

type canonLine struct {
	LineNo         int32
	ItemID, UnitID uuid.UUID
	RefLineID      *uuid.UUID
	Qty, Conv, QB  string
	Price, Pct     string
	DiscAmt, Tax   string
	Total          string
}

type canonPay struct{ Method, Amount, Reference string }

type canon struct {
	OutletID                                 uuid.UUID
	DeviceID, ShiftID, CustomerID, DoctorID  *uuid.UUID
	RefSaleID                                *uuid.UUID
	Type                                     string
	At                                       int64
	Rx, Patient, Address, Phone, Notes       string
	Subtotal, Discount, Tax, Other, Rounding string
	Total, Tendered, Change, Credit, Due     string
	Lines                                    []canonLine
	Payments                                 []canonPay
}

func sv(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func (c canon) json() string {
	slices.SortFunc(c.Payments, func(a, b canonPay) int {
		return strings.Compare(a.Method+"|"+a.Amount+"|"+a.Reference, b.Method+"|"+b.Amount+"|"+b.Reference)
	})
	b, _ := json.Marshal(c)
	return string(b)
}

func canonOfRequest(d *doc) string {
	r := d.req
	c := canon{OutletID: r.OutletID, DeviceID: r.DeviceID, ShiftID: r.ShiftID, CustomerID: r.CustomerID, DoctorID: r.DoctorID,
		RefSaleID: r.RefSaleID, Type: r.Type, At: r.OccurredAt.UnixMicro(), Rx: sv(r.PrescriptionNo), Patient: sv(r.PatientName),
		Address: sv(r.PatientAddress), Phone: sv(r.PatientPhone), Notes: sv(r.Notes), Subtotal: r.Subtotal.StringFixed(2),
		Discount: r.Discount.StringFixed(2), Tax: r.Tax.StringFixed(2), Other: r.OtherCost.StringFixed(2), Rounding: r.Rounding.StringFixed(2),
		Total: r.Total.StringFixed(2), Tendered: r.CashTendered.StringFixed(2), Change: r.ChangeAmount.StringFixed(2),
		Credit: r.CreditAmount.StringFixed(2)}
	if d.dueDate != nil {
		c.Due = d.dueDate.Format("2006-01-02")
	}
	for i, l := range d.lines {
		c.Lines = append(c.Lines, canonLine{LineNo: int32(i + 1), ItemID: l.ItemID, UnitID: l.UnitID, RefLineID: l.RefLineID,
			Qty: l.Qty.StringFixed(3), Conv: l.Conversion.StringFixed(3), QB: l.QtyBase.StringFixed(3), Price: l.Price.StringFixed(2),
			Pct: l.DiscountPct.StringFixed(4), DiscAmt: l.DiscountAmount.StringFixed(2), Tax: l.Tax.StringFixed(2), Total: l.Total.StringFixed(2)})
	}
	for _, p := range d.payments {
		c.Payments = append(c.Payments, canonPay{Method: p.Method, Amount: p.Amount.StringFixed(2), Reference: sv(p.Reference)})
	}
	return c.json()
}

func canonOfSale(s api.Sale) string {
	c := canon{OutletID: s.OutletID, DeviceID: s.DeviceID, ShiftID: s.ShiftID, CustomerID: s.CustomerID, DoctorID: s.DoctorID,
		RefSaleID: s.RefSaleID, Type: s.Type, At: s.OccurredAt.UnixMicro(), Rx: sv(s.PrescriptionNo), Patient: sv(s.PatientName),
		Address: sv(s.PatientAddress), Phone: sv(s.PatientPhone), Notes: sv(s.Notes), Subtotal: s.Subtotal.StringFixed(2),
		Discount: s.Discount.StringFixed(2), Tax: s.Tax.StringFixed(2), Other: s.OtherCost.StringFixed(2), Rounding: s.Rounding.StringFixed(2),
		Total: s.Total.StringFixed(2), Tendered: s.CashTendered.StringFixed(2), Change: s.ChangeAmount.StringFixed(2),
		Credit: s.CreditAmount.StringFixed(2), Due: sv(s.DueDate)}
	for _, l := range s.Lines {
		c.Lines = append(c.Lines, canonLine{LineNo: l.LineNo, ItemID: l.ItemID, UnitID: l.UnitID, RefLineID: l.RefLineID,
			Qty: l.Qty.StringFixed(3), Conv: l.Conversion.StringFixed(3), QB: l.QtyBase.StringFixed(3), Price: l.Price.StringFixed(2),
			Pct: l.DiscountPct.StringFixed(4), DiscAmt: l.DiscountAmount.StringFixed(2), Tax: l.Tax.StringFixed(2), Total: l.Total.StringFixed(2)})
	}
	for _, p := range s.Payments {
		c.Payments = append(c.Payments, canonPay{Method: p.Method, Amount: p.Amount.StringFixed(2), Reference: sv(p.Reference)})
	}
	return c.json()
}
