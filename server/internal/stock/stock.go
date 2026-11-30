// Package stock: protokol penguncian dan pembukuan alokasi batch FIFO yang dipakai semua dokumen yang
// mengubah stok (penjualan, retur, void; nanti pembelian dan opname).
//
// Protokol (urutan tidak boleh diubah, supaya dua dokumen yang menyentuh barang yang sama tidak deadlock):
//  1. LockItems: kunci per (outlet, barang), urut item_id. Ini yang menyerialkan keputusan "batch atau defisit"
//     dan "defisit atau pelunasan"; FOR UPDATE pada batch saja tidak menjaga saat belum ada batch sama sekali.
//  2. Book.Load: baris batch dikunci FOR UPDATE per barang (urut item_id), urutan FIFO.
//  3. Mutasi dan UPDATE qty_remaining dalam transaksi yang sama (Book.Flush).
package stock

import (
	"bytes"
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"glorypos/server/internal/store"
	"glorypos/shared/inventory"
)

// SortedUnique mengurutkan id (urutan byte UUID) dan membuang duplikat.
func SortedUnique(ids []uuid.UUID) []uuid.UUID {
	out := slices.Clone(ids)
	slices.SortFunc(out, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	return slices.Compact(out)
}

// LockItems mengambil kunci transaksi per (outlet, barang), urut item_id.
func LockItems(ctx context.Context, q *store.Queries, outletID uuid.UUID, itemIDs []uuid.UUID) error {
	for _, id := range SortedUnique(itemIDs) {
		if err := q.LockStockKey(ctx, "stock:"+outletID.String()+":"+id.String()); err != nil {
			return fmt.Errorf("kunci stok barang %s: %w", id, err)
		}
	}
	return nil
}

// Book memegang keadaan batch (di memori) selama satu transaksi: alokasi berurutan dalam satu dokumen
// melihat hasil alokasi sebelumnya, dan Flush menulis pengurangannya sekali per batch.
type Book struct {
	q        *store.Queries
	outlet   uuid.UUID
	batches  map[uuid.UUID][]inventory.Batch // per barang, urutan FIFO
	consumed map[uuid.UUID]decimal.Decimal   // per batch
}

// NewBook membuat Book kosong untuk satu outlet.
func NewBook(q *store.Queries, outletID uuid.UUID) *Book {
	return &Book{q: q, outlet: outletID, batches: map[uuid.UUID][]inventory.Batch{}, consumed: map[uuid.UUID]decimal.Decimal{}}
}

// Load mengunci dan memuat batch (qty_remaining > 0) tiap barang. Panggil setelah LockItems.
func (b *Book) Load(ctx context.Context, itemIDs []uuid.UUID) error {
	for _, id := range SortedUnique(itemIDs) {
		rows, err := b.q.LockBatchesForItem(ctx, store.LockBatchesForItemParams{OutletID: b.outlet, ItemID: id})
		if err != nil {
			return fmt.Errorf("kunci batch barang %s: %w", id, err)
		}
		list := make([]inventory.Batch, len(rows))
		for i, r := range rows {
			list[i] = inventory.Batch{ID: r.ID, ReceivedAt: r.ReceivedAt, UnitCost: r.UnitCost, Remaining: r.QtyRemaining}
		}
		b.batches[id] = list
	}
	return nil
}

// Allocate mengambil qty (satuan dasar) dari barang secara FIFO. Sisa yang tidak tertutup = defisit.
func (b *Book) Allocate(item uuid.UUID, qty decimal.Decimal) ([]inventory.Allocation, decimal.Decimal, error) {
	list, ok := b.batches[item]
	if !ok {
		return nil, decimal.Zero, fmt.Errorf("barang %s belum dimuat di Book", item)
	}
	allocs, deficit, err := inventory.AllocateOut(list, qty)
	if err != nil {
		return nil, decimal.Zero, fmt.Errorf("alokasi barang %s: %w", item, err)
	}
	for _, a := range allocs {
		for i := range list {
			if list[i].ID == a.BatchID {
				list[i].Remaining = list[i].Remaining.Sub(a.Qty)
			}
		}
		b.consumed[a.BatchID] = b.consumed[a.BatchID].Add(a.Qty)
	}
	return allocs, deficit, nil
}

// Flush menulis pengurangan qty_remaining tiap batch yang terpakai.
func (b *Book) Flush(ctx context.Context) error {
	ids := make([]uuid.UUID, 0, len(b.consumed))
	for id := range b.consumed {
		ids = append(ids, id)
	}
	for _, id := range SortedUnique(ids) {
		if err := AddRemaining(ctx, b.q, id, b.consumed[id].Neg()); err != nil {
			return err
		}
	}
	return nil
}

// AddRemaining mengubah qty_remaining satu batch (delta negatif = keluar). CHECK qty_remaining >= 0 di database
// adalah pagar terakhir; engine tidak pernah meminta lebih dari yang ada.
func AddRemaining(ctx context.Context, q *store.Queries, batch uuid.UUID, delta decimal.Decimal) error {
	n, err := q.AddBatchRemaining(ctx, store.AddBatchRemainingParams{ID: batch, Delta: delta})
	if err != nil {
		return fmt.Errorf("ubah sisa batch %s: %w", batch, err)
	}
	if n != 1 {
		return fmt.Errorf("batch %s tidak ditemukan", batch)
	}
	return nil
}
