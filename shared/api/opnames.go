package api

import (
	"time"

	"github.com/google/uuid"
)

// OpnameCreateRequest adalah badan POST /opnames. number dibuat server ({OUTLET}-OP-{YYMM}-{urut}).
type OpnameCreateRequest struct {
	ID        uuid.UUID `json:"id"`
	OutletID  uuid.UUID `json:"outlet_id"`
	ScopeNote *string   `json:"scope_note"`
}

// OpnameLineInput adalah satu hasil hitung di PUT /opnames/{id}/lines. counted_at kosong = sekarang.
// batch_id kosong = hitung per barang; terisi = hitung satu batch.
type OpnameLineInput struct {
	ID          uuid.UUID  `json:"id"`
	ItemID      uuid.UUID  `json:"item_id"`
	BatchID     *uuid.UUID `json:"batch_id"`
	CountedAt   *time.Time `json:"counted_at"`
	PhysicalQty Qty        `json:"physical_qty"`
	ExpiryDate  *string    `json:"expiry_date"`
	Notes       *string    `json:"notes"`
}

// OpnameLinesRequest adalah badan PUT /opnames/{id}/lines.
type OpnameLinesRequest struct {
	Lines []OpnameLineInput `json:"lines"`
}

// OpnameLine: system_qty = stok pada counted_at; diff_qty = physical_qty - system_qty. unit_cost dan diff_value
// berupa perkiraan selama draft (biaya batch atau last_cost) dan menjadi nilai sebenarnya saat finalisasi.
type OpnameLine struct {
	ID          uuid.UUID  `json:"id"`
	ItemID      uuid.UUID  `json:"item_id"`
	BatchID     *uuid.UUID `json:"batch_id"`
	CountedAt   time.Time  `json:"counted_at"`
	SystemQty   Qty        `json:"system_qty"`
	PhysicalQty Qty        `json:"physical_qty"`
	DiffQty     Qty        `json:"diff_qty"`
	UnitCost    Cost       `json:"unit_cost"`
	DiffValue   Money      `json:"diff_value"`
	ExpiryDate  *string    `json:"expiry_date"`
	CountedBy   *uuid.UUID `json:"counted_by"`
	Notes       *string    `json:"notes"`
}

// Opname = kolom stock_opnames + lines.
type Opname struct {
	ID          uuid.UUID    `json:"id"`
	OutletID    uuid.UUID    `json:"outlet_id"`
	Number      string       `json:"number"`
	StartedAt   time.Time    `json:"started_at"`
	FinalizedAt *time.Time   `json:"finalized_at"`
	Status      string       `json:"status"`
	ScopeNote   *string      `json:"scope_note"`
	CreatedBy   *uuid.UUID   `json:"created_by"`
	CreatedAt   time.Time    `json:"created_at"`
	UpdatedAt   time.Time    `json:"updated_at"`
	Lines       []OpnameLine `json:"lines"`
}

// OpnameSummary adalah baris di GET /opnames (tanpa baris hitung).
type OpnameSummary struct {
	ID          uuid.UUID  `json:"id"`
	OutletID    uuid.UUID  `json:"outlet_id"`
	Number      string     `json:"number"`
	StartedAt   time.Time  `json:"started_at"`
	FinalizedAt *time.Time `json:"finalized_at"`
	Status      string     `json:"status"`
	ScopeNote   *string    `json:"scope_note"`
}
