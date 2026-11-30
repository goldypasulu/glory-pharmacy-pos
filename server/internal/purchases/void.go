package purchases

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"glorypos/server/internal/apperr"
	"glorypos/server/internal/auth"
	"glorypos/server/internal/stock"
	"glorypos/server/internal/store"
	"glorypos/shared/api"
)

// Void membatalkan faktur yang batch-nya belum tersentuh: batch dan mutasi masuknya dihapus (soft delete), status void,
// last_cost dikembalikan ke biaya batch terbaru yang tersisa (hanya bila last_cost saat ini = biaya faktur ini), dan alasan
// serta pelaku dicatat di audit_logs.
//
// Ditolak (422): return_not_voidable (dokumen retur), purchase_already_void, purchase_has_payments (paid_amount > 0), batch_in_use (ada mutasi lain pada batch:
// terjual, diretur, dihitung opname, atau dipakai melunasi defisit).
func (s *Service) Void(ctx context.Context, actor auth.Principal, id uuid.UUID, reason string) (api.Purchase, error) {
	reason = strings.TrimSpace(reason)
	switch {
	case reason == "":
		return api.Purchase{}, apperr.Validation("Alasan void wajib diisi", api.ErrorDetail{Field: "reason", Issue: "required"})
	case utf8.RuneCountInString(reason) > 500:
		return api.Purchase{}, apperr.Validation("Alasan void terlalu panjang", api.ErrorDetail{Field: "reason", Issue: "too_long", Expected: "<= 500 karakter"})
	}
	var out api.Purchase
	err := store.WithTx(ctx, s.pool, func(q *store.Queries) error {
		// Urutan kunci: barang dulu, baru baris faktur (lihat paket stock).
		probe, err := q.GetPurchase(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return notFound("Faktur")
		}
		if err != nil {
			return fmt.Errorf("ambil faktur: %w", err)
		}
		if err := actor.CheckOutlet(probe.OutletID); err != nil {
			return notFound("Faktur")
		}
		lines, err := q.ListPurchaseLines(ctx, id)
		if err != nil {
			return fmt.Errorf("baris faktur: %w", err)
		}
		itemIDs := make([]uuid.UUID, len(lines))
		for i, l := range lines {
			itemIDs[i] = l.ItemID
		}
		if err := stock.LockItems(ctx, q, probe.OutletID, itemIDs); err != nil {
			return err
		}
		p, err := q.GetPurchaseForUpdate(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return notFound("Faktur")
		}
		if err != nil {
			return fmt.Errorf("ambil faktur: %w", err)
		}
		switch {
		case p.Status == store.DocStatusVoid:
			return apperr.BusinessRule("purchase_already_void", "Faktur sudah di-void")
		case p.Status != store.DocStatusPosted:
			return apperr.BusinessRule("purchase_not_posted", "Hanya faktur yang sudah diposting yang bisa di-void")
		case p.Type == store.PurchaseTypeReturn:
			return apperr.BusinessRule("return_not_voidable", "Dokumen retur tidak bisa di-void")
		case p.PaidAmount.IsPositive():
			return apperr.BusinessRule("purchase_has_payments", "Faktur ini sudah dibayar sebagian, tidak bisa di-void")
		}
		batches, err := q.ListPurchaseBatches(ctx, id)
		if err != nil {
			return fmt.Errorf("batch faktur: %w", err)
		}
		ids := make([]uuid.UUID, len(batches))
		for i, b := range batches {
			ids[i] = b.ID
		}
		if len(ids) > 0 {
			if _, err := q.LockBatchesByIDs(ctx, stock.SortedUnique(ids)); err != nil {
				return fmt.Errorf("kunci batch: %w", err)
			}
		}
		for _, b := range batches { // dibaca ulang setelah terkunci: nilai di atas bisa usang
			cur, err := q.GetBatchRemaining(ctx, b.ID)
			if err != nil {
				return fmt.Errorf("baca sisa batch: %w", err)
			}
			other, err := q.CountOtherBatchMovements(ctx, store.CountOtherBatchMovementsParams{BatchID: nn(b.ID), RefID: nn(id)})
			if err != nil {
				return fmt.Errorf("cek pemakaian batch: %w", err)
			}
			if other > 0 || !cur.Equal(b.QtyIn) {
				return &apperr.Error{Code: api.CodeBusinessRule, Message: "Batch dari faktur ini sudah terpakai (terjual, diretur, atau melunasi defisit); tidak bisa di-void",
					Details: []api.ErrorDetail{{Field: "lines", Issue: "batch_in_use", Actual: b.ID.String()}}}
			}
		}
		for _, b := range batches {
			if err := stock.AddRemaining(ctx, q, b.ID, b.QtyIn.Neg()); err != nil { // sisa 0 = jumlah mutasi aktif (0)
				return err
			}
			if err := q.SoftDeleteBatchPurchaseMovements(ctx, store.SoftDeleteBatchPurchaseMovementsParams{BatchID: nn(b.ID), RefID: nn(id)}); err != nil {
				return fmt.Errorf("hapus mutasi masuk: %w", err)
			}
			if err := q.SoftDeleteBatch(ctx, b.ID); err != nil {
				return fmt.Errorf("hapus batch: %w", err)
			}
		}
		for _, b := range batches { // last_cost: kembali ke batch terbaru yang tersisa bila nilainya masih dari faktur ini
			cur, err := q.GetItemLastCost(ctx, b.ItemID)
			if err != nil {
				return fmt.Errorf("baca last_cost: %w", err)
			}
			if !cur.Equal(b.UnitCost) {
				continue
			}
			prev, err := q.LatestBatchCost(ctx, store.LatestBatchCostParams{OutletID: p.OutletID, ItemID: b.ItemID})
			if errors.Is(err, pgx.ErrNoRows) {
				continue // tidak ada pembanding: biarkan
			}
			if err != nil {
				return fmt.Errorf("baca biaya batch terakhir: %w", err)
			}
			if err := q.SetItemLastCost(ctx, store.SetItemLastCostParams{ID: b.ItemID, LastCost: prev}); err != nil {
				return fmt.Errorf("pulihkan last_cost: %w", err)
			}
		}
		voided, err := q.SetPurchaseVoid(ctx, id)
		if err != nil {
			return fmt.Errorf("tandai void: %w", err)
		}
		before, _ := json.Marshal(map[string]any{"status": p.Status, "number": p.Number, "total": p.Total.StringFixed(2)})
		after, _ := json.Marshal(map[string]any{"status": voided.Status, "reason": reason})
		if err := q.InsertAuditLog(ctx, store.InsertAuditLogParams{
			UserID: nn(actor.UserID), OutletID: nn(p.OutletID), Action: "void_purchase", Entity: "purchases", EntityID: nn(id), Before: before, After: after,
		}); err != nil {
			return fmt.Errorf("audit void: %w", err)
		}
		out, err = loadPurchase(ctx, q, voided)
		return err
	})
	if err != nil {
		return api.Purchase{}, err
	}
	s.log.InfoContext(ctx, "faktur pembelian di-void", "purchase_id", id, "user_id", actor.UserID)
	return out, nil
}
