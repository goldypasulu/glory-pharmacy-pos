// Package inventory adalah engine FIFO Glory POS: alokasi stok per batch,
// pelunasan defisit, rencana retur, dan ekspansi racikan. Kode murni tanpa
// database; server membungkusnya dengan transaksi dan penguncian.
package inventory

import (
	"bytes"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"glorypos/shared/money"
)

// Batch adalah input alokasi: satu partai stok untuk satu (outlet, item).
// Urutan FIFO ditentukan server lewat query; engine tetap mengurutkan
// ReceivedAt lalu ID agar hasil deterministik.
type Batch struct {
	ID         uuid.UUID
	ReceivedAt time.Time
	UnitCost   decimal.Decimal // per satuan dasar, 4 desimal
	Remaining  decimal.Decimal // qty_base tersisa, 3 desimal, >= 0
}

// Deficit adalah mutasi keluar yang belum punya batch (stok habis), ditata
// ulang saat batch baru masuk.
type Deficit struct {
	ID         uuid.UUID // id mutasi (stock_movements.id)
	OccurredAt time.Time
	Qty        decimal.Decimal
}

// Demand adalah kebutuhan bahan untuk satu komponen racikan, dalam satuan dasar.
type Demand struct {
	ItemID uuid.UUID
	Qty    decimal.Decimal
}

// Allocation adalah potongan qty yang diambil dari satu batch.
type Allocation struct {
	BatchID  uuid.UUID
	Qty      decimal.Decimal
	UnitCost decimal.Decimal
}

// Settlement adalah bagian batch masuk yang dipakai melunasi defisit.
type Settlement struct {
	DeficitID uuid.UUID
	BatchID   uuid.UUID
	Qty       decimal.Decimal
	UnitCost  decimal.Decimal
}

// ReturnPlan adalah hasil rencana retur: kurangi defisit dulu, sisanya
// dikembalikan ke batch asal mulai dari alokasi terakhir.
type ReturnPlan struct {
	DeficitReduction decimal.Decimal
	Batches          []Allocation
}

// Component adalah komposisi satu bahan racikan (per 1 satuan dasar racikan).
type Component struct {
	ID  uuid.UUID
	Qty decimal.Decimal
}

var (
	ErrNonPositiveQty    = errors.New("qty harus positif")
	ErrNegativeBatch     = errors.New("batch tidak boleh memiliki sisa negatif")
	ErrNoAllocation      = errors.New("tidak ada batch untuk dialokasi")
	ErrReturnExceedsLine = errors.New("retur melebihi sisa baris")
	ErrNoCompoundBatches = errors.New("racikan harus punya minimal satu komposisi")
)

// AllocateOut mengalokasikan qty dari batch-batch secara FIFO
// (ReceivedAt, lalu ID); hanya batch Remaining > 0. Sisa yang tidak
// teralokasi = defisit. Input tidak diubah.
func AllocateOut(batches []Batch, qty decimal.Decimal) (allocs []Allocation, deficit decimal.Decimal, err error) {
	if qty.LessThanOrEqual(decimal.Zero) {
		return nil, decimal.Zero, fmt.Errorf("%w: %s", ErrNonPositiveQty, qty)
	}
	sorted := make([]Batch, 0, len(batches))
	for _, b := range batches {
		if b.Remaining.LessThan(decimal.Zero) {
			return nil, decimal.Zero, fmt.Errorf("%w: batch %s sisa %s", ErrNegativeBatch, b.ID, b.Remaining)
		}
		if b.Remaining.IsPositive() {
			sorted = append(sorted, b)
		}
	}
	sort.Slice(sorted, func(i, j int) bool {
		if !sorted[i].ReceivedAt.Equal(sorted[j].ReceivedAt) {
			return sorted[i].ReceivedAt.Before(sorted[j].ReceivedAt)
		}
		return uuidLess(sorted[i].ID, sorted[j].ID) // UUIDv7: byte-wise = kronologis
	})
	remaining := qty
	for _, b := range sorted {
		if remaining.IsZero() {
			break
		}
		take := remaining
		if b.Remaining.LessThan(remaining) {
			take = b.Remaining
		}
		allocs = append(allocs, Allocation{BatchID: b.ID, Qty: take, UnitCost: b.UnitCost})
		remaining = remaining.Sub(take)
	}
	return allocs, remaining, nil
}

// SettleDeficits mengalokasikan batch masuk ke defisit tertua dulu
// (OccurredAt, lalu ID). Mengembalikan bagian batch yang terpakai dan
// sisa batch untuk stok reguler.
func SettleDeficits(incoming Batch, deficits []Deficit) (settled []Settlement, leftover decimal.Decimal) {
	if incoming.Remaining.LessThan(decimal.Zero) {
		return nil, decimal.Zero
	}
	sorted := append([]Deficit{}, deficits...)
	sort.Slice(sorted, func(i, j int) bool {
		if !sorted[i].OccurredAt.Equal(sorted[j].OccurredAt) {
			return sorted[i].OccurredAt.Before(sorted[j].OccurredAt)
		}
		return uuidLess(sorted[i].ID, sorted[j].ID)
	})
	remaining := incoming.Remaining
	for _, def := range sorted {
		if remaining.IsZero() {
			break
		}
		take := def.Qty
		if remaining.LessThan(def.Qty) {
			take = remaining
		}
		settled = append(settled, Settlement{DeficitID: def.ID, BatchID: incoming.ID, Qty: take, UnitCost: incoming.UnitCost})
		remaining = remaining.Sub(take)
	}
	return settled, remaining
}

// PlanReturn merencanakan retur qty untuk sebuah baris yang terdiri dari
// alokasi batch + defisit: kurangi defisit dulu, sisanya kembali ke batch
// asal mulai dari alokasi terakhir (kebalikan FIFO).
func PlanReturn(lineAllocs []Allocation, lineDeficit, qty decimal.Decimal) (ReturnPlan, error) {
	if qty.LessThanOrEqual(decimal.Zero) {
		return ReturnPlan{}, fmt.Errorf("%w: %s", ErrNonPositiveQty, qty)
	}
	cap := lineDeficit
	for _, a := range lineAllocs {
		cap = cap.Add(a.Qty)
	}
	if qty.GreaterThan(cap) {
		return ReturnPlan{}, fmt.Errorf("%w: retur %s melebihi sisa baris %s", ErrReturnExceedsLine, qty, cap)
	}
	plan := ReturnPlan{}
	rest := qty
	if lineDeficit.IsPositive() {
		take := lineDeficit
		if rest.LessThan(lineDeficit) {
			take = rest
		}
		plan.DeficitReduction = take
		rest = rest.Sub(take)
	}
	if rest.IsPositive() {
		// Alokasi terakhir = batch paling baru = pertama-tama yang kembali.
		for i := len(lineAllocs) - 1; i >= 0 && rest.IsPositive(); i-- {
			a := lineAllocs[i]
			take := rest
			if a.Qty.LessThan(rest) {
				take = a.Qty
			}
			plan.Batches = append(plan.Batches, Allocation{BatchID: a.BatchID, Qty: take, UnitCost: a.UnitCost})
			rest = rest.Sub(take)
		}
	}
	return plan, nil
}

// ExpandCompound menghitung kebutuhan tiap bahan racikan: qtyBase x komposisi.
// Qty komposisi adalah per 1 satuan dasar racikan (db: item_components).
func ExpandCompound(qtyBase decimal.Decimal, components []Component) ([]Demand, error) {
	if qtyBase.LessThanOrEqual(decimal.Zero) {
		return nil, fmt.Errorf("%w: qtyBase %s", ErrNonPositiveQty, qtyBase)
	}
	if len(components) == 0 {
		return nil, ErrNoCompoundBatches
	}
	demands := make([]Demand, 0, len(components))
	for _, c := range components {
		if c.Qty.LessThanOrEqual(decimal.Zero) {
			return nil, fmt.Errorf("%w: komposisi %s", ErrNonPositiveQty, c.ID)
		}
		demands = append(demands, Demand{ItemID: c.ID, Qty: money.Qty(qtyBase.Mul(c.Qty))})
	}
	return demands, nil
}

// LineCOGS menghitung HPP satu baris: jumlah qty x unit_cost dari tiap
// alokasi, ditambah defisit x biaya sementara (last_cost, bukan 0). Hasil
// dibulatkan 2 desimal half-up (sales.cogs / sale_lines.cogs).
func LineCOGS(allocs []Allocation, deficit, provisionalCost decimal.Decimal) (decimal.Decimal, bool) {
	total := decimal.Zero
	for _, a := range allocs {
		total = total.Add(a.Qty.Mul(a.UnitCost))
	}
	provisional := !deficit.IsZero()
	if provisional {
		total = total.Add(deficit.Mul(provisionalCost))
	}
	return money.Money(total), provisional
}

// uuidLess membandingkan dua UUID byte-wise (naik). Untuk UUIDv7 ini juga
// urutan kronologis; dipakai sebagai kunci pengurutan deterministik.
func uuidLess(a, b uuid.UUID) bool {
	return bytes.Compare(a[:], b[:]) < 0
}
