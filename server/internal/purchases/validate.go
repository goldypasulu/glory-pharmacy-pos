// Package purchases: faktur pembelian PBF (batch stok + HPP), pelunasan defisit, dan void.
//
// Rumus (sama dengan data iAbu): total baris = round2(qty x harga x (1 - diskon%) + pajak); HPP batch per satuan dasar =
// harga x (1 - diskon%) / konversi (tanpa pajak); diskon, pajak, dan biaya tingkat faktur tidak dibebankan ke batch.
package purchases

import (
	"encoding/json"
	"fmt"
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
	maxMoney = decimal.RequireFromString("9999999999999.99")
	maxQty   = decimal.RequireFromString("999999999999.999")
)

type vd struct{ details []api.ErrorDetail }

func (v *vd) add(field, issue, expected string) {
	v.details = append(v.details, api.ErrorDetail{Field: field, Issue: issue, Expected: expected})
}

func (v *vd) mismatch(field, issue string, want, got decimal.Decimal, scale int32) {
	v.details = append(v.details, api.ErrorDetail{Field: field, Issue: issue, Expected: want.StringFixed(scale), Actual: got.StringFixed(scale)})
}

func (v *vd) err() error {
	if len(v.details) == 0 {
		return nil
	}
	return apperr.Validation("Data faktur tidak valid", v.details...)
}

func (v *vd) money(field string, m decimal.Decimal) {
	switch {
	case m.Abs().GreaterThan(maxMoney):
		v.add(field, "out_of_range", "")
	case m.IsNegative():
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

func parseDate(v *vd, field string, s *string) *time.Time {
	if s == nil || strings.TrimSpace(*s) == "" {
		return nil
	}
	t, err := time.Parse("2006-01-02", strings.TrimSpace(*s))
	if err != nil {
		v.add(field, "invalid_value", "YYYY-MM-DD")
		return nil
	}
	return &t
}

// doc adalah permintaan yang sudah divalidasi dan dinormalkan.
type doc struct {
	req      api.PurchaseCreateRequest
	dueDate  *time.Time
	lines    []line
	isReturn bool
}

type line struct {
	in       api.PurchaseLineInput
	batchNo  *string
	expiry   *time.Time
	unitCost decimal.Decimal // per satuan dasar, 4 desimal
}

// netPrice = harga x (1 - diskon%): harga bersih per satuan baris.
func netPrice(price, pct decimal.Decimal) decimal.Decimal {
	return price.Mul(decimal.NewFromInt(1).Sub(pct.Div(hundred)))
}

// validateStatic memeriksa semua aturan yang tidak butuh database.
func validateStatic(req api.PurchaseCreateRequest, now time.Time) (*doc, error) {
	var v vd
	d := &doc{req: req}
	switch req.Type {
	case "", "purchase":
		d.req.Type = "purchase"
	case "return":
		d.isReturn = true
	default:
		v.add("type", "invalid_value", "purchase|return")
	}
	if d.isReturn {
		if req.RefPurchaseID == nil || *req.RefPurchaseID == uuid.Nil {
			v.add("ref_purchase_id", "required", "faktur yang diretur")
		}
	} else if req.RefPurchaseID != nil {
		v.add("ref_purchase_id", "not_allowed", "hanya untuk type return")
	}
	if req.ID == uuid.Nil {
		v.add("id", "required", "UUIDv7 dari klien")
	}
	if req.OutletID == uuid.Nil {
		v.add("outlet_id", "required", "")
	}
	if req.SupplierID == uuid.Nil {
		v.add("supplier_id", "required", "")
	}
	switch {
	case req.OccurredAt.IsZero():
		v.add("occurred_at", "required", "")
	case req.OccurredAt.After(now.Add(maxFutureSkew)):
		v.add("occurred_at", "too_far_future", "tidak lebih dari 24 jam ke depan")
	}
	d.req.SupplierInvoiceNo = v.text("supplier_invoice_no", req.SupplierInvoiceNo, 100)
	d.req.Notes = v.text("notes", req.Notes, 0)
	d.dueDate = parseDate(&v, "due_date", req.DueDate)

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
		ln := line{in: l}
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
				v.mismatch(f("qty_base"), "qty_base_mismatch", want, l.QtyBase.Decimal, 3)
			}
			ln.unitCost = money.Cost(netPrice(l.Price.Decimal, l.DiscountPct.Decimal).Div(l.Conversion.Decimal))
		}
		v.money(f("price"), l.Price.Decimal)
		v.money(f("tax"), l.Tax.Decimal)
		if l.DiscountPct.IsNegative() || l.DiscountPct.GreaterThan(hundred) {
			v.add(f("discount_pct"), "out_of_range", "0..100")
		}
		want := money.Money(l.Qty.Mul(netPrice(l.Price.Decimal, l.DiscountPct.Decimal)).Add(l.Tax.Decimal))
		switch {
		case want.IsNegative():
			v.add(f("total"), "negative", "")
		case !l.Total.Equal(want):
			v.mismatch(f("total"), "total_mismatch", want, l.Total.Decimal, 2)
		}
		sum = sum.Add(l.Total.Decimal)
		ln.batchNo = v.text(f("batch_no"), l.BatchNo, 100)
		ln.expiry = parseDate(&v, f("expiry_date"), l.ExpiryDate)
		if d.isReturn {
			switch {
			case l.RefLineID == nil || *l.RefLineID == uuid.Nil:
				v.add(f("ref_line_id"), "required", "baris faktur asal")
			case seenRef[*l.RefLineID]:
				v.add(f("ref_line_id"), "duplicate", "satu baris retur per baris asal")
			default:
				seenRef[*l.RefLineID] = true
			}
			if ln.batchNo != nil {
				v.add(f("batch_no"), "not_allowed", "diambil dari faktur asal")
			}
			if ln.expiry != nil {
				v.add(f("expiry_date"), "not_allowed", "diambil dari faktur asal")
			}
		} else if l.RefLineID != nil {
			v.add(f("ref_line_id"), "not_allowed", "hanya untuk type return")
		}
		d.lines = append(d.lines, ln)
	}
	if d.isReturn {
		// Retur tidak punya hutang sendiri dan tidak membawa biaya tingkat faktur; pengurangan hutang faktur asal
		// diurus modul hutang (Fase 3).
		for _, f := range []struct {
			name string
			v    decimal.Decimal
		}{{"discount", req.Discount.Decimal}, {"tax", req.Tax.Decimal}, {"other_cost", req.OtherCost.Decimal}, {"paid_amount", req.PaidAmount.Decimal}} {
			if !f.v.IsZero() {
				v.add(f.name, "must_be_zero", "0 untuk retur")
			}
		}
		if req.DueDate != nil {
			v.add("due_date", "not_allowed", "retur tidak punya jatuh tempo")
		}
	}

	v.money("discount", req.Discount.Decimal)
	v.money("tax", req.Tax.Decimal)
	v.money("other_cost", req.OtherCost.Decimal)
	v.money("paid_amount", req.PaidAmount.Decimal)
	v.money("subtotal", req.Subtotal.Decimal)
	v.money("total", req.Total.Decimal)
	if !req.Subtotal.Equal(sum) {
		v.mismatch("subtotal", "sum_mismatch", sum, req.Subtotal.Decimal, 2)
	}
	want := req.Subtotal.Sub(req.Discount.Decimal).Add(req.Tax.Decimal).Add(req.OtherCost.Decimal)
	if !req.Total.Equal(want) {
		v.mismatch("total", "sum_mismatch", want, req.Total.Decimal, 2)
	}
	if req.PaidAmount.GreaterThan(req.Total.Decimal) {
		v.mismatch("paid_amount", "exceeds_total", req.Total.Decimal, req.PaidAmount.Decimal, 2)
	}
	if err := v.err(); err != nil {
		return nil, err
	}
	return d, nil
}

// ---- bentuk kanonik untuk membandingkan POST ulang (idempotensi) ----

type canonLine struct {
	LineNo                    int32
	ItemID, UnitID, RefLine   uuid.UUID
	Qty, Conv, QB, Price, Pct string
	Tax, Total, Batch, Expiry string
}

type canon struct {
	OutletID, SupplierID, RefPurchase           uuid.UUID
	Type                                        string
	Invoice, Notes, Due                         string
	At                                          int64
	Subtotal, Discount, Tax, Other, Total, Paid string
	Lines                                       []canonLine
}

func sv(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func (c canon) json() string {
	b, _ := json.Marshal(c)
	return string(b)
}

func canonOfRequest(d *doc) string {
	r := d.req
	c := canon{OutletID: r.OutletID, SupplierID: r.SupplierID, Type: d.req.Type, Invoice: sv(r.SupplierInvoiceNo), Notes: sv(r.Notes), At: r.OccurredAt.UnixMicro(),
		Subtotal: r.Subtotal.StringFixed(2), Discount: r.Discount.StringFixed(2), Tax: r.Tax.StringFixed(2), Other: r.OtherCost.StringFixed(2),
		Total: r.Total.StringFixed(2), Paid: r.PaidAmount.StringFixed(2)}
	if d.dueDate != nil {
		c.Due = d.dueDate.Format("2006-01-02")
	}
	if r.RefPurchaseID != nil {
		c.RefPurchase = *r.RefPurchaseID
	}
	for i, l := range d.lines {
		exp := ""
		if l.expiry != nil {
			exp = l.expiry.Format("2006-01-02")
		}
		var ref uuid.UUID
		if l.in.RefLineID != nil {
			ref = *l.in.RefLineID
		}
		c.Lines = append(c.Lines, canonLine{LineNo: int32(i + 1), ItemID: l.in.ItemID, UnitID: l.in.UnitID, RefLine: ref, Qty: l.in.Qty.StringFixed(3),
			Conv: l.in.Conversion.StringFixed(3), QB: l.in.QtyBase.StringFixed(3), Price: l.in.Price.StringFixed(4), Pct: l.in.DiscountPct.StringFixed(4),
			Tax: l.in.Tax.StringFixed(2), Total: l.in.Total.StringFixed(2), Batch: sv(l.batchNo), Expiry: exp})
	}
	return c.json()
}

// canonOfPurchase membentuk kanonik nota tersimpan. Jatuh tempo hanya dibandingkan bila permintaan menyebutnya
// (bila kosong, server menurunkannya dari termin pemasok).
func canonOfPurchase(p api.Purchase, withDue bool) string {
	c := canon{OutletID: p.OutletID, Type: p.Type, Invoice: sv(p.SupplierInvoiceNo), Notes: sv(p.Notes), At: p.OccurredAt.UnixMicro(),
		Subtotal: p.Subtotal.StringFixed(2), Discount: p.Discount.StringFixed(2), Tax: p.Tax.StringFixed(2), Other: p.OtherCost.StringFixed(2),
		Total: p.Total.StringFixed(2), Paid: p.PaidAmount.StringFixed(2)}
	if p.SupplierID != nil {
		c.SupplierID = *p.SupplierID
	}
	if withDue {
		c.Due = sv(p.DueDate)
	}
	if p.RefPurchaseID != nil {
		c.RefPurchase = *p.RefPurchaseID
	}
	for _, l := range p.Lines {
		var ref uuid.UUID
		if l.RefLineID != nil {
			ref = *l.RefLineID
		}
		batch, exp := sv(l.BatchNo), sv(l.ExpiryDate)
		if p.Type == "return" { // diisi server dari faktur asal; bukan bagian permintaan
			batch, exp = "", ""
		}
		c.Lines = append(c.Lines, canonLine{LineNo: l.LineNo, ItemID: l.ItemID, UnitID: l.UnitID, RefLine: ref, Qty: l.Qty.StringFixed(3), Conv: l.Conversion.StringFixed(3),
			QB: l.QtyBase.StringFixed(3), Price: l.Price.StringFixed(4), Pct: l.DiscountPct.StringFixed(4), Tax: l.Tax.StringFixed(2),
			Total: l.Total.StringFixed(2), Batch: batch, Expiry: exp})
	}
	return c.json()
}
