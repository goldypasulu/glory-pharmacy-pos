package api

import (
	"time"

	"github.com/google/uuid"
)

// PurchaseLineInput adalah satu baris faktur di POST /purchases. line_no = urutan di array.
// price per satuan baris (unit_id); HPP batch = price x (1 - discount_pct/100) / conversion, per satuan dasar.
type PurchaseLineInput struct {
	ID          *uuid.UUID `json:"id"`
	RefLineID   *uuid.UUID `json:"ref_line_id"` // hanya retur: baris faktur asal
	ItemID      uuid.UUID  `json:"item_id"`
	UnitID      uuid.UUID  `json:"unit_id"`
	Qty         Qty        `json:"qty"`
	Conversion  Qty        `json:"conversion"`
	QtyBase     Qty        `json:"qty_base"`
	Price       Cost       `json:"price"`
	DiscountPct Pct        `json:"discount_pct"`
	Tax         Money      `json:"tax"`
	Total       Money      `json:"total"`
	BatchNo     *string    `json:"batch_no"`
	ExpiryDate  *string    `json:"expiry_date"`
}

// PurchaseCreateRequest adalah badan POST /purchases (faktur PBF). number, status, dan payment_status
// dibuat server.
type PurchaseCreateRequest struct {
	ID                uuid.UUID           `json:"id"`
	Type              string              `json:"type"`            // "purchase" (default) atau "return"
	RefPurchaseID     *uuid.UUID          `json:"ref_purchase_id"` // wajib untuk retur
	OutletID          uuid.UUID           `json:"outlet_id"`
	SupplierID        uuid.UUID           `json:"supplier_id"`
	SupplierInvoiceNo *string             `json:"supplier_invoice_no"`
	OccurredAt        time.Time           `json:"occurred_at"`
	DueDate           *string             `json:"due_date"`
	Subtotal          Money               `json:"subtotal"`
	Discount          Money               `json:"discount"`
	Tax               Money               `json:"tax"`
	OtherCost         Money               `json:"other_cost"`
	Total             Money               `json:"total"`
	PaidAmount        Money               `json:"paid_amount"`
	Notes             *string             `json:"notes"`
	Lines             []PurchaseLineInput `json:"lines"`
}

// PurchaseLine adalah baris faktur di respons; batch_id = batch stok yang dibuatnya.
type PurchaseLine struct {
	ID          uuid.UUID  `json:"id"`
	RefLineID   *uuid.UUID `json:"ref_line_id"`
	LineNo      int32      `json:"line_no"`
	ItemID      uuid.UUID  `json:"item_id"`
	UnitID      uuid.UUID  `json:"unit_id"`
	Qty         Qty        `json:"qty"`
	Conversion  Qty        `json:"conversion"`
	QtyBase     Qty        `json:"qty_base"`
	Price       Cost       `json:"price"`
	DiscountPct Pct        `json:"discount_pct"`
	Tax         Money      `json:"tax"`
	Total       Money      `json:"total"`
	BatchNo     *string    `json:"batch_no"`
	ExpiryDate  *string    `json:"expiry_date"`
	BatchID     *uuid.UUID `json:"batch_id"`
}

// Purchase = kolom purchases + lines.
type Purchase struct {
	ID                uuid.UUID      `json:"id"`
	OutletID          uuid.UUID      `json:"outlet_id"`
	Type              string         `json:"type"`
	Number            string         `json:"number"`
	SupplierInvoiceNo *string        `json:"supplier_invoice_no"`
	SupplierID        *uuid.UUID     `json:"supplier_id"`
	RefPurchaseID     *uuid.UUID     `json:"ref_purchase_id"`
	OccurredAt        time.Time      `json:"occurred_at"`
	DueDate           *string        `json:"due_date"`
	Subtotal          Money          `json:"subtotal"`
	Discount          Money          `json:"discount"`
	Tax               Money          `json:"tax"`
	OtherCost         Money          `json:"other_cost"`
	Total             Money          `json:"total"`
	PaidAmount        Money          `json:"paid_amount"`
	PaymentStatus     string         `json:"payment_status"`
	Status            string         `json:"status"`
	Notes             *string        `json:"notes"`
	CreatedBy         *uuid.UUID     `json:"created_by"`
	CreatedAt         time.Time      `json:"created_at"`
	UpdatedAt         time.Time      `json:"updated_at"`
	Lines             []PurchaseLine `json:"lines"`
}

// PurchaseSummary adalah baris di GET /purchases.
type PurchaseSummary struct {
	ID                uuid.UUID  `json:"id"`
	OutletID          uuid.UUID  `json:"outlet_id"`
	Type              string     `json:"type"`
	Number            string     `json:"number"`
	SupplierInvoiceNo *string    `json:"supplier_invoice_no"`
	SupplierID        *uuid.UUID `json:"supplier_id"`
	OccurredAt        time.Time  `json:"occurred_at"`
	DueDate           *string    `json:"due_date"`
	Total             Money      `json:"total"`
	PaidAmount        Money      `json:"paid_amount"`
	PaymentStatus     string     `json:"payment_status"`
	Status            string     `json:"status"`
}

// PurchaseVoidRequest adalah badan POST /purchases/{id}/void.
type PurchaseVoidRequest struct {
	Reason string `json:"reason"`
}
