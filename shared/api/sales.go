package api

import (
	"time"

	"github.com/google/uuid"
)

// Enum penjualan (sama dengan enum di db/schema.sql).
var (
	SaleTypes      = []string{"pos", "invoice", "return"}
	PaymentMethods = []string{"cash", "debit", "credit_card", "qris", "emoney", "transfer", "credit", "insurance"}
	StockExpiry    = []string{"expired", "lt_1_month", "lt_3_months", "lt_6_months", "ok", "unknown"}
)

// SaleLineInput adalah satu baris di POST /sales. line_no = urutan di array (1, 2, ...).
// Kolom hitungan server (cogs, cogs_provisional) diabaikan bila dikirim.
type SaleLineInput struct {
	ID             *uuid.UUID `json:"id"`
	ItemID         uuid.UUID  `json:"item_id"`
	UnitID         uuid.UUID  `json:"unit_id"`
	Qty            Qty        `json:"qty"`
	Conversion     Qty        `json:"conversion"`
	QtyBase        Qty        `json:"qty_base"`
	Price          Money      `json:"price"`
	DiscountPct    Pct        `json:"discount_pct"`
	DiscountAmount Money      `json:"discount_amount"`
	Tax            Money      `json:"tax"`
	Total          Money      `json:"total"`
	RefLineID      *uuid.UUID `json:"ref_line_id"`
}

// SalePaymentInput adalah satu pembayaran di POST /sales.
type SalePaymentInput struct {
	ID        *uuid.UUID `json:"id"`
	Method    string     `json:"method"`
	Amount    Money      `json:"amount"`
	Reference *string    `json:"reference"`
}

// SaleCreateRequest adalah badan POST /sales. number, cashier_id, dan kolom hitungan server
// diabaikan bila dikirim: nomor dibuat server, kasir = pemilik token.
type SaleCreateRequest struct {
	ID             uuid.UUID          `json:"id"`
	OutletID       uuid.UUID          `json:"outlet_id"`
	DeviceID       *uuid.UUID         `json:"device_id"`
	ShiftID        *uuid.UUID         `json:"shift_id"`
	Type           string             `json:"type"`
	OccurredAt     time.Time          `json:"occurred_at"`
	CustomerID     *uuid.UUID         `json:"customer_id"`
	DoctorID       *uuid.UUID         `json:"doctor_id"`
	PrescriptionNo *string            `json:"prescription_no"`
	PatientName    *string            `json:"patient_name"`
	PatientAddress *string            `json:"patient_address"`
	PatientPhone   *string            `json:"patient_phone"`
	RefSaleID      *uuid.UUID         `json:"ref_sale_id"`
	Subtotal       Money              `json:"subtotal"`
	Discount       Money              `json:"discount"`
	Tax            Money              `json:"tax"`
	OtherCost      Money              `json:"other_cost"`
	Rounding       Money              `json:"rounding"`
	Total          Money              `json:"total"`
	CashTendered   Money              `json:"cash_tendered"`
	ChangeAmount   Money              `json:"change_amount"`
	CreditAmount   Money              `json:"credit_amount"`
	DueDate        *string            `json:"due_date"`
	Notes          *string            `json:"notes"`
	Lines          []SaleLineInput    `json:"lines"`
	Payments       []SalePaymentInput `json:"payments"`
}

// SaleLine adalah baris nota di respons.
type SaleLine struct {
	ID              uuid.UUID  `json:"id"`
	LineNo          int32      `json:"line_no"`
	ItemID          uuid.UUID  `json:"item_id"`
	UnitID          uuid.UUID  `json:"unit_id"`
	Qty             Qty        `json:"qty"`
	Conversion      Qty        `json:"conversion"`
	QtyBase         Qty        `json:"qty_base"`
	Price           Money      `json:"price"`
	DiscountPct     Pct        `json:"discount_pct"`
	DiscountAmount  Money      `json:"discount_amount"`
	Tax             Money      `json:"tax"`
	Total           Money      `json:"total"`
	Cogs            Money      `json:"cogs"`
	CogsProvisional bool       `json:"cogs_provisional"`
	RefLineID       *uuid.UUID `json:"ref_line_id"`
}

// SalePayment adalah pembayaran di respons.
type SalePayment struct {
	ID        uuid.UUID `json:"id"`
	Method    string    `json:"method"`
	Amount    Money     `json:"amount"`
	Reference *string   `json:"reference"`
}

// Sale = kolom sales + lines + payments.
type Sale struct {
	ID             uuid.UUID     `json:"id"`
	OutletID       uuid.UUID     `json:"outlet_id"`
	DeviceID       *uuid.UUID    `json:"device_id"`
	ShiftID        *uuid.UUID    `json:"shift_id"`
	Type           string        `json:"type"`
	Number         string        `json:"number"`
	OccurredAt     time.Time     `json:"occurred_at"`
	CustomerID     *uuid.UUID    `json:"customer_id"`
	DoctorID       *uuid.UUID    `json:"doctor_id"`
	PrescriptionNo *string       `json:"prescription_no"`
	PatientName    *string       `json:"patient_name"`
	PatientAddress *string       `json:"patient_address"`
	PatientPhone   *string       `json:"patient_phone"`
	RefSaleID      *uuid.UUID    `json:"ref_sale_id"`
	CashierID      *uuid.UUID    `json:"cashier_id"`
	Subtotal       Money         `json:"subtotal"`
	Discount       Money         `json:"discount"`
	Tax            Money         `json:"tax"`
	OtherCost      Money         `json:"other_cost"`
	Rounding       Money         `json:"rounding"`
	Total          Money         `json:"total"`
	CogsTotal      Money         `json:"cogs_total"`
	CashTendered   Money         `json:"cash_tendered"`
	ChangeAmount   Money         `json:"change_amount"`
	CreditAmount   Money         `json:"credit_amount"`
	CreditPaid     Money         `json:"credit_paid"`
	DueDate        *string       `json:"due_date"`
	PaymentStatus  string        `json:"payment_status"`
	Status         string        `json:"status"`
	Notes          *string       `json:"notes"`
	CreatedAt      time.Time     `json:"created_at"`
	UpdatedAt      time.Time     `json:"updated_at"`
	Lines          []SaleLine    `json:"lines"`
	Payments       []SalePayment `json:"payments"`
}

// SaleSummary adalah baris di GET /sales (tanpa lines dan payments).
type SaleSummary struct {
	ID            uuid.UUID  `json:"id"`
	OutletID      uuid.UUID  `json:"outlet_id"`
	Type          string     `json:"type"`
	Number        string     `json:"number"`
	OccurredAt    time.Time  `json:"occurred_at"`
	CustomerID    *uuid.UUID `json:"customer_id"`
	CashierID     *uuid.UUID `json:"cashier_id"`
	RefSaleID     *uuid.UUID `json:"ref_sale_id"`
	Total         Money      `json:"total"`
	CogsTotal     Money      `json:"cogs_total"`
	PaymentStatus string     `json:"payment_status"`
	Status        string     `json:"status"`
}

// SaleVoidRequest adalah badan POST /sales/{id}/void.
type SaleVoidRequest struct {
	Reason string `json:"reason"`
}

// ---- Stok ----

// ItemStock adalah ringkasan stok satu barang di satu outlet (satuan dasar).
type ItemStock struct {
	Qty   Qty   `json:"qty"`
	Value Money `json:"value"`
}

// StockBalance adalah satu baris GET /stock/balances.
type StockBalance struct {
	ItemID     uuid.UUID `json:"item_id"`
	Code       string    `json:"code"`
	Name       string    `json:"name"`
	BaseUnitID uuid.UUID `json:"base_unit_id"`
	Qty        Qty       `json:"qty"`
	Value      Money     `json:"value"`
	MinStock   Qty       `json:"min_stock"`
	IsLow      bool      `json:"is_low"`
}

// StockBatch adalah satu baris GET /stock/batches.
type StockBatch struct {
	ID           uuid.UUID `json:"id"`
	ItemID       uuid.UUID `json:"item_id"`
	Source       string    `json:"source"`
	BatchNo      *string   `json:"batch_no"`
	ExpiryDate   *string   `json:"expiry_date"`
	ReceivedAt   time.Time `json:"received_at"`
	UnitCost     Cost      `json:"unit_cost"`
	QtyIn        Qty       `json:"qty_in"`
	QtyRemaining Qty       `json:"qty_remaining"`
}

// StockCardEntry adalah satu baris kartu stok. Deficit = mutasi keluar tanpa batch.
type StockCardEntry struct {
	ID           uuid.UUID  `json:"id"`
	OccurredAt   time.Time  `json:"occurred_at"`
	Type         string     `json:"type"`
	QtyBase      Qty        `json:"qty_base"`
	UnitCost     Cost       `json:"unit_cost"`
	BatchID      *uuid.UUID `json:"batch_id"`
	Deficit      bool       `json:"deficit"`
	RefTable     *string    `json:"ref_table"`
	RefID        *uuid.UUID `json:"ref_id"`
	RefLineID    *uuid.UUID `json:"ref_line_id"`
	BalanceAfter Qty        `json:"balance_after"`
}

// StockCard adalah respons GET /stock/card.
type StockCard struct {
	ItemID     uuid.UUID        `json:"item_id"`
	OpeningQty Qty              `json:"opening_qty"`
	ClosingQty Qty              `json:"closing_qty"`
	Entries    []StockCardEntry `json:"entries"`
}

// StockDeficit adalah satu baris GET /stock/deficits (barang terjual saat stok sistem habis).
type StockDeficit struct {
	ItemID          uuid.UUID  `json:"item_id"`
	Code            string     `json:"code"`
	Name            string     `json:"name"`
	OccurredAt      time.Time  `json:"occurred_at"`
	Qty             Qty        `json:"qty"`
	ProvisionalCost Cost       `json:"provisional_cost"`
	SaleID          *uuid.UUID `json:"sale_id"`
	SaleLineID      *uuid.UUID `json:"sale_line_id"`
}

// StockExpiryRow adalah satu baris GET /stock/expiry.
type StockExpiryRow struct {
	ItemID       uuid.UUID `json:"item_id"`
	Code         string    `json:"code"`
	Name         string    `json:"name"`
	BatchNo      *string   `json:"batch_no"`
	ExpiryDate   *string   `json:"expiry_date"`
	QtyRemaining Qty       `json:"qty_remaining"`
	UnitCost     Cost      `json:"unit_cost"`
	Value        Money     `json:"value"`
	ExpiryStatus string    `json:"expiry_status"`
}
