package inventory

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// Invarian FIFO: jumlah alokasi + defisit = qty, tidak ada batch yang
// terambil melebihi sisanya (batch tidak pernah minus), dan HPP =
// penjumlahan qty x unit_cost tiap alokasi.
//
// remainings dikirim []byte (nilai 0-255) karena itu tipe yang diterima
// fuzzer; qty dikirim string desimal.
func FuzzAllocateOut(f *testing.F) {
	// Seed deterministik.
	f.Add([]byte{1, 5, 10}, "4")
	f.Add([]byte{0}, "1")
	f.Add([]byte{}, "0")

	f.Fuzz(func(t *testing.T, remainings []byte, qtyStr string) {
		qty, err := decimal.NewFromString(qtyStr)
		if err != nil || !qty.IsPositive() {
			return // qty <= 0 memang ditolak engine.
		}
		batches := make([]Batch, 0, len(remainings))
		for i, r := range remainings {
			batches = append(batches, Batch{
				ID:         fuzzUUID(i),
				ReceivedAt: t0.Add(time.Duration(i) * time.Hour),
				UnitCost:   d("10").Add(d("1").Mul(decimal.New(int64(i+1), 0))),
				Remaining:  decimal.New(int64(r), 0),
			})
		}
		allocs, deficit, err := AllocateOut(batches, qty)
		if err != nil {
			t.Fatalf("AllocateOut: %v", err)
		}

		// 1. Alokasi + defisit = qty.
		allocated := decimal.Zero
		for _, a := range allocs {
			allocated = allocated.Add(a.Qty)
		}
		if !allocated.Add(deficit).Equal(qty) {
			t.Fatalf("alokasi %s + defisit %s != qty %s", allocated, deficit, qty)
		}

		// 2. Tidak ada batch terambil melebihi sisa (batch tidak minus).
		perBatch := map[uuid.UUID]decimal.Decimal{}
		for _, a := range allocs {
			perBatch[a.BatchID] = perBatch[a.BatchID].Add(a.Qty)
		}
		for i, b := range batches {
			if got := perBatch[b.ID]; got.GreaterThan(b.Remaining) {
				t.Fatalf("batch %d terambil %s melebihi sisa %s", i, got, b.Remaining)
			}
		}

		// 3. HPP = jumlah qty x unit_cost tiap alokasi.
		costByID := map[uuid.UUID]decimal.Decimal{}
		for _, b := range batches {
			costByID[b.ID] = b.UnitCost
		}
		wantCOGS := decimal.Zero
		for a, q := range perBatch {
			wantCOGS = wantCOGS.Add(q.Mul(costByID[a]))
		}
		cogs, _ := LineCOGS(allocs, decimal.Zero, decimal.Zero)
		if !cogs.Equal(wantCOGS) {
			t.Fatalf("HPP %s != hitungan alokasi x cost %s", cogs, wantCOGS)
		}
	})
}

// fuzzUUID deterministik per index: dua byte pertama = index, sisanya nol.
func fuzzUUID(i int) uuid.UUID {
	var id uuid.UUID
	id[0] = byte(i % 256)
	id[1] = byte(i / 256 % 256)
	return id
}
