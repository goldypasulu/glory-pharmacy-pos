package api

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// Enum yang divalidasi server (sama dengan enum di db/schema.sql).
var (
	ItemKinds    = []string{"stock", "compound", "service", "non_stock"}
	PartnerTypes = []string{"supplier", "customer", "doctor", "sales"}
	DrugClasses  = []string{"bebas", "bebas_terbatas", "keras", "narkotika", "psikotropika",
		"prekursor", "oot", "obat_tradisional", "alkes", "kosmetik", "umum"}
)

// ---- Outlet ----

// Outlet = kolom outlets tanpa kolom sync lama.
type Outlet struct {
	ID            uuid.UUID  `json:"id"`
	Code          string     `json:"code"`
	Name          string     `json:"name"`
	Address       *string    `json:"address"`
	Phone         *string    `json:"phone"`
	Npwp          *string    `json:"npwp"`
	SiaNumber     *string    `json:"sia_number"`
	ApotekerName  *string    `json:"apoteker_name"`
	SipaNumber    *string    `json:"sipa_number"`
	ReceiptFooter *string    `json:"receipt_footer"`
	Timezone      string     `json:"timezone"`
	IsActive      bool       `json:"is_active"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	DeletedAt     *time.Time `json:"deleted_at"`
}

// OutletCreateRequest adalah badan POST /outlets. Timezone default Asia/Jakarta.
type OutletCreateRequest struct {
	ID            *uuid.UUID `json:"id"`
	Code          string     `json:"code"`
	Name          string     `json:"name"`
	Address       *string    `json:"address"`
	Phone         *string    `json:"phone"`
	Npwp          *string    `json:"npwp"`
	SiaNumber     *string    `json:"sia_number"`
	ApotekerName  *string    `json:"apoteker_name"`
	SipaNumber    *string    `json:"sipa_number"`
	ReceiptFooter *string    `json:"receipt_footer"`
	Timezone      *string    `json:"timezone"`
}

// OutletPatchRequest adalah badan PATCH /outlets/{id}. Kode outlet tidak bisa diubah
// (dipakai di nomor nota). Outlet tidak dihapus: nonaktifkan lewat is_active.
type OutletPatchRequest struct {
	UpdatedAt     *time.Time  `json:"updated_at"`
	Name          *string     `json:"name"`
	Address       Opt[string] `json:"address,omitzero"`
	Phone         Opt[string] `json:"phone,omitzero"`
	Npwp          Opt[string] `json:"npwp,omitzero"`
	SiaNumber     Opt[string] `json:"sia_number,omitzero"`
	ApotekerName  Opt[string] `json:"apoteker_name,omitzero"`
	SipaNumber    Opt[string] `json:"sipa_number,omitzero"`
	ReceiptFooter Opt[string] `json:"receipt_footer,omitzero"`
	Timezone      *string     `json:"timezone"`
	IsActive      *bool       `json:"is_active"`
}

// ---- Settings ----

// Setting adalah satu pengaturan. OutletID null = nilai global.
type Setting struct {
	OutletID  *uuid.UUID      `json:"outlet_id"`
	Key       string          `json:"key"`
	Value     json.RawMessage `json:"value"`
	UpdatedAt time.Time       `json:"updated_at"`
}

// SettingPutRequest adalah badan PUT /settings/{key}.
type SettingPutRequest struct {
	OutletID *uuid.UUID      `json:"outlet_id"`
	Value    json.RawMessage `json:"value"`
}

// ---- Data referensi (units, item-groups, item-categories, brands, expense-categories) ----

// Ref adalah baris data referensi. Description selalu null untuk units dan expense-categories.
type Ref struct {
	ID          uuid.UUID  `json:"id"`
	Name        string     `json:"name"`
	Description *string    `json:"description"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	DeletedAt   *time.Time `json:"deleted_at"`
}

// RefCreateRequest adalah badan POST data referensi.
type RefCreateRequest struct {
	ID          *uuid.UUID `json:"id"`
	Name        string     `json:"name"`
	Description *string    `json:"description"`
}

// RefPatchRequest adalah badan PATCH data referensi.
type RefPatchRequest struct {
	UpdatedAt   *time.Time  `json:"updated_at"`
	Name        *string     `json:"name"`
	Description Opt[string] `json:"description,omitzero"`
}

// ---- Partner ----

// Partner = kolom partners tanpa kolom sync lama.
type Partner struct {
	ID              uuid.UUID  `json:"id"`
	Code            string     `json:"code"`
	Type            string     `json:"type"`
	Name            string     `json:"name"`
	Address         *string    `json:"address"`
	City            *string    `json:"city"`
	Province        *string    `json:"province"`
	Phone           *string    `json:"phone"`
	Email           *string    `json:"email"`
	ContactPerson   *string    `json:"contact_person"`
	Npwp            *string    `json:"npwp"`
	BankName        *string    `json:"bank_name"`
	BankAccountName *string    `json:"bank_account_name"`
	PaymentTermDays int32      `json:"payment_term_days"`
	CreditLimit     Money      `json:"credit_limit"`
	Notes           *string    `json:"notes"`
	IsDefaultWalkin bool       `json:"is_default_walkin"`
	IsActive        bool       `json:"is_active"`
	LegacyRef       *string    `json:"legacy_ref"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
	DeletedAt       *time.Time `json:"deleted_at"`
}

// PartnerCreateRequest adalah badan POST /partners.
type PartnerCreateRequest struct {
	ID              *uuid.UUID `json:"id"`
	Code            string     `json:"code"`
	Type            string     `json:"type"`
	Name            string     `json:"name"`
	Address         *string    `json:"address"`
	City            *string    `json:"city"`
	Province        *string    `json:"province"`
	Phone           *string    `json:"phone"`
	Email           *string    `json:"email"`
	ContactPerson   *string    `json:"contact_person"`
	Npwp            *string    `json:"npwp"`
	BankName        *string    `json:"bank_name"`
	BankAccountName *string    `json:"bank_account_name"`
	PaymentTermDays *int32     `json:"payment_term_days"`
	CreditLimit     *Money     `json:"credit_limit"`
	Notes           *string    `json:"notes"`
}

// PartnerPatchRequest adalah badan PATCH /partners/{id}. Tipe partner tidak bisa diubah.
type PartnerPatchRequest struct {
	UpdatedAt       *time.Time  `json:"updated_at"`
	Code            *string     `json:"code"`
	Name            *string     `json:"name"`
	Address         Opt[string] `json:"address,omitzero"`
	City            Opt[string] `json:"city,omitzero"`
	Province        Opt[string] `json:"province,omitzero"`
	Phone           Opt[string] `json:"phone,omitzero"`
	Email           Opt[string] `json:"email,omitzero"`
	ContactPerson   Opt[string] `json:"contact_person,omitzero"`
	Npwp            Opt[string] `json:"npwp,omitzero"`
	BankName        Opt[string] `json:"bank_name,omitzero"`
	BankAccountName Opt[string] `json:"bank_account_name,omitzero"`
	PaymentTermDays *int32      `json:"payment_term_days"`
	CreditLimit     *Money      `json:"credit_limit"`
	Notes           Opt[string] `json:"notes,omitzero"`
	IsActive        *bool       `json:"is_active"`
}

// ---- Item ----

// Item = kolom items tanpa kolom sync lama. last_cost hanya dihitung server (pembelian).
type Item struct {
	ID                   uuid.UUID  `json:"id"`
	Code                 string     `json:"code"`
	Name                 string     `json:"name"`
	GenericName          *string    `json:"generic_name"`
	Kind                 string     `json:"kind"`
	DrugClass            *string    `json:"drug_class"`
	RequiresPrescription bool       `json:"requires_prescription"`
	GroupID              *uuid.UUID `json:"group_id"`
	CategoryID           *uuid.UUID `json:"category_id"`
	BrandID              *uuid.UUID `json:"brand_id"`
	BaseUnitID           uuid.UUID  `json:"base_unit_id"`
	DefaultSupplierID    *uuid.UUID `json:"default_supplier_id"`
	MinStock             Qty        `json:"min_stock"`
	Rack                 *string    `json:"rack"`
	IsConsignment        bool       `json:"is_consignment"`
	IsSellable           bool       `json:"is_sellable"`
	TaxIncluded          bool       `json:"tax_included"`
	LastCost             Cost       `json:"last_cost"`
	Notes                *string    `json:"notes"`
	IsActive             bool       `json:"is_active"`
	LegacyRef            *string    `json:"legacy_ref"`
	CreatedAt            time.Time  `json:"created_at"`
	UpdatedAt            time.Time  `json:"updated_at"`
	DeletedAt            *time.Time `json:"deleted_at"`
	Stock                *ItemStock `json:"stock,omitempty"` // hanya bila diminta ?include=stock&outlet_id=
}

// ItemUnit adalah satuan barang. Conversion = isi dalam satuan dasar.
type ItemUnit struct {
	ID         uuid.UUID `json:"id"`
	UnitID     uuid.UUID `json:"unit_id"`
	Conversion Qty       `json:"conversion"`
	IsBase     bool      `json:"is_base"`
	Barcode    *string   `json:"barcode"`
}

// ItemPrice adalah satu harga jual. OutletID null = semua outlet.
type ItemPrice struct {
	ID         uuid.UUID  `json:"id"`
	UnitID     uuid.UUID  `json:"unit_id"`
	OutletID   *uuid.UUID `json:"outlet_id"`
	PriceLevel string     `json:"price_level"`
	MinQty     Qty        `json:"min_qty"`
	Price      Money      `json:"price"`
}

// ItemComponent adalah bahan racikan (qty_base per 1 satuan dasar racikan).
type ItemComponent struct {
	ID          uuid.UUID `json:"id"`
	ComponentID uuid.UUID `json:"component_id"`
	QtyBase     Qty       `json:"qty_base"`
}

// ItemDetail = Item + relasi tertanam (GET /items/{id}, by-barcode, dan respons PUT).
type ItemDetail struct {
	Item
	Units      []ItemUnit      `json:"units"`
	Prices     []ItemPrice     `json:"prices"`
	Components []ItemComponent `json:"components"`
}

// ItemCreateRequest adalah badan POST /items. Satuan dasar (conversion 1) dibuat otomatis;
// satuan lain lewat PUT /items/{id}/units. kind dan base_unit_id tidak bisa diubah lagi.
type ItemCreateRequest struct {
	ID                   *uuid.UUID `json:"id"`
	Code                 string     `json:"code"`
	Name                 string     `json:"name"`
	GenericName          *string    `json:"generic_name"`
	Kind                 *string    `json:"kind"`
	DrugClass            *string    `json:"drug_class"`
	RequiresPrescription *bool      `json:"requires_prescription"`
	GroupID              *uuid.UUID `json:"group_id"`
	CategoryID           *uuid.UUID `json:"category_id"`
	BrandID              *uuid.UUID `json:"brand_id"`
	BaseUnitID           uuid.UUID  `json:"base_unit_id"`
	DefaultSupplierID    *uuid.UUID `json:"default_supplier_id"`
	MinStock             *Qty       `json:"min_stock"`
	Rack                 *string    `json:"rack"`
	IsConsignment        *bool      `json:"is_consignment"`
	IsSellable           *bool      `json:"is_sellable"`
	TaxIncluded          *bool      `json:"tax_included"`
	Notes                *string    `json:"notes"`
}

// ItemPatchRequest adalah badan PATCH /items/{id}.
type ItemPatchRequest struct {
	UpdatedAt            *time.Time     `json:"updated_at"`
	Code                 *string        `json:"code"`
	Name                 *string        `json:"name"`
	GenericName          Opt[string]    `json:"generic_name,omitzero"`
	DrugClass            Opt[string]    `json:"drug_class,omitzero"`
	RequiresPrescription *bool          `json:"requires_prescription"`
	GroupID              Opt[uuid.UUID] `json:"group_id,omitzero"`
	CategoryID           Opt[uuid.UUID] `json:"category_id,omitzero"`
	BrandID              Opt[uuid.UUID] `json:"brand_id,omitzero"`
	DefaultSupplierID    Opt[uuid.UUID] `json:"default_supplier_id,omitzero"`
	MinStock             *Qty           `json:"min_stock"`
	Rack                 Opt[string]    `json:"rack,omitzero"`
	IsConsignment        *bool          `json:"is_consignment"`
	IsSellable           *bool          `json:"is_sellable"`
	TaxIncluded          *bool          `json:"tax_included"`
	Notes                Opt[string]    `json:"notes,omitzero"`
	IsActive             *bool          `json:"is_active"`
}

// ItemUnitInput adalah satu baris di PUT /items/{id}/units.
type ItemUnitInput struct {
	ID         *uuid.UUID `json:"id"`
	UnitID     uuid.UUID  `json:"unit_id"`
	Conversion Qty        `json:"conversion"`
	IsBase     bool       `json:"is_base"`
	Barcode    *string    `json:"barcode"`
}

// ItemUnitsPutRequest adalah badan PUT /items/{id}/units: daftar lengkap pengganti.
type ItemUnitsPutRequest struct {
	Units []ItemUnitInput `json:"units"`
}

// ItemPriceInput adalah satu baris di PUT /items/{id}/prices.
type ItemPriceInput struct {
	ID         *uuid.UUID `json:"id"`
	UnitID     uuid.UUID  `json:"unit_id"`
	OutletID   *uuid.UUID `json:"outlet_id"`
	PriceLevel string     `json:"price_level"`
	MinQty     Qty        `json:"min_qty"`
	Price      Money      `json:"price"`
}

// ItemPricesPutRequest adalah badan PUT /items/{id}/prices: daftar lengkap pengganti.
type ItemPricesPutRequest struct {
	Prices []ItemPriceInput `json:"prices"`
}

// ItemComponentInput adalah satu baris di PUT /items/{id}/components.
type ItemComponentInput struct {
	ID          *uuid.UUID `json:"id"`
	ComponentID uuid.UUID  `json:"component_id"`
	QtyBase     Qty        `json:"qty_base"`
}

// ItemComponentsPutRequest adalah badan PUT /items/{id}/components: daftar lengkap pengganti.
type ItemComponentsPutRequest struct {
	Components []ItemComponentInput `json:"components"`
}
