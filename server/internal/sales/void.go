package sales

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"

	"glorypos/server/internal/apperr"
	"glorypos/server/internal/auth"
	"glorypos/server/internal/stock"
	"glorypos/server/internal/store"
	"glorypos/shared/api"
)

// Void membatalkan nota penjualan: mutasi keluarnya dihapus (soft delete), qty kembali persis ke batch
// asalnya, defisitnya hilang, status menjadi void, dan alasan serta pelaku dicatat di audit_logs.
//
// Tidak bisa di-void: dokumen retur (koreksi dengan dokumen baru), nota yang sudah punya retur (retur sisanya),
// dan nota yang piutangnya sudah dibayar sebagian (credit_paid > 0).
func (s *Service) Void(ctx context.Context, actor auth.Principal, id uuid.UUID, reason string) (api.Sale, error) {
	reason = strings.TrimSpace(reason)
	switch {
	case reason == "":
		return api.Sale{}, apperr.Validation("Alasan void wajib diisi", api.ErrorDetail{Field: "reason", Issue: "required"})
	case utf8.RuneCountInString(reason) > 500:
		return api.Sale{}, apperr.Validation("Alasan void terlalu panjang", api.ErrorDetail{Field: "reason", Issue: "too_long", Expected: "<= 500 karakter"})
	}
	var out api.Sale
	err := store.WithTx(ctx, s.pool, func(q *store.Queries) error {
		// Urutan kunci: barang dulu, baru baris nota (lihat paket stock). Barang yang terlibat dibaca tanpa kunci
		// lebih dulu; setelah semua kunci terpegang, status dan mutasi dibaca ulang.
		probe, err := q.GetSale(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return notFound("Nota")
		}
		if err != nil {
			return fmt.Errorf("ambil nota: %w", err)
		}
		if err := actor.CheckOutlet(probe.OutletID); err != nil {
			return notFound("Nota") // jangan membocorkan keberadaan nota outlet lain
		}
		pre, err := q.ListSaleMovements(ctx, nn(id))
		if err != nil {
			return fmt.Errorf("mutasi nota: %w", err)
		}
		preItems := make([]uuid.UUID, len(pre))
		for i, m := range pre {
			preItems[i] = m.ItemID
		}
		if err := stock.LockItems(ctx, q, probe.OutletID, preItems); err != nil {
			return err
		}
		sale, err := q.GetSaleForUpdate(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return notFound("Nota")
		}
		if err != nil {
			return fmt.Errorf("ambil nota: %w", err)
		}
		switch {
		case sale.Status == store.DocStatusVoid:
			return apperr.BusinessRule("sale_already_void", "Nota sudah di-void")
		case sale.Status != store.DocStatusPosted:
			return apperr.BusinessRule("sale_not_posted", "Hanya nota yang sudah diposting yang bisa di-void")
		case sale.Type == store.SaleTypeReturn:
			return apperr.BusinessRule("return_not_voidable", "Dokumen retur tidak bisa di-void")
		case sale.CreditPaid.IsPositive():
			return apperr.BusinessRule("sale_has_payments", "Piutang nota ini sudah dibayar sebagian, tidak bisa di-void")
		}
		if n, err := q.CountPostedReturns(ctx, uuid.NullUUID{UUID: id, Valid: true}); err != nil {
			return fmt.Errorf("cek retur: %w", err)
		} else if n > 0 {
			return apperr.BusinessRule("sale_has_returns", "Nota ini sudah punya retur; retur sisanya, bukan void")
		}

		movs, err := q.ListSaleMovements(ctx, nn(id))
		if err != nil {
			return fmt.Errorf("mutasi nota: %w", err)
		}
		itemIDs := make([]uuid.UUID, 0, len(movs))
		perBatch := map[uuid.UUID]decimal.Decimal{}
		var batchIDs []uuid.UUID
		for _, m := range movs {
			itemIDs = append(itemIDs, m.ItemID)
			if m.BatchID.Valid {
				if _, ok := perBatch[m.BatchID.UUID]; !ok {
					batchIDs = append(batchIDs, m.BatchID.UUID)
				}
				perBatch[m.BatchID.UUID] = perBatch[m.BatchID.UUID].Add(m.QtyBase.Neg())
			}
		}
		if !sameItems(preItems, itemIDs) { // mutasi berubah di antara dua pembacaan: ulangi dari awal oleh klien
			return &apperr.Error{Code: api.CodeConflict, Message: "Nota baru saja berubah, coba lagi"}
		}
		if len(batchIDs) > 0 {
			if _, err := q.LockBatchesByIDs(ctx, stock.SortedUnique(batchIDs)); err != nil {
				return fmt.Errorf("kunci batch: %w", err)
			}
		}
		for _, b := range stock.SortedUnique(batchIDs) {
			if err := stock.AddRemaining(ctx, q, b, perBatch[b]); err != nil {
				return err
			}
		}
		for _, m := range movs { // termasuk mutasi defisit: hilang begitu saja
			if err := q.SoftDeleteMovement(ctx, m.ID); err != nil {
				return fmt.Errorf("hapus mutasi: %w", err)
			}
		}
		voided, err := q.SetSaleVoid(ctx, id)
		if err != nil {
			return fmt.Errorf("tandai void: %w", err)
		}
		before, _ := json.Marshal(map[string]any{"status": sale.Status, "number": sale.Number, "total": sale.Total.StringFixed(2)})
		after, _ := json.Marshal(map[string]any{"status": voided.Status, "reason": reason})
		if err := q.InsertAuditLog(ctx, store.InsertAuditLogParams{
			UserID: uuid.NullUUID{UUID: actor.UserID, Valid: true}, OutletID: uuid.NullUUID{UUID: sale.OutletID, Valid: true},
			Action: "void_sale", Entity: "sales", EntityID: uuid.NullUUID{UUID: id, Valid: true}, Before: before, After: after,
		}); err != nil {
			return fmt.Errorf("audit void: %w", err)
		}
		out, err = loadSale(ctx, q, voided)
		return err
	})
	if err != nil {
		return api.Sale{}, err
	}
	s.log.InfoContext(ctx, "nota di-void", "sale_id", id, "user_id", actor.UserID)
	return out, nil
}

// sameItems: himpunan barang sama (urutan dan duplikat tidak dihitung).
func sameItems(a, b []uuid.UUID) bool {
	x, y := stock.SortedUnique(a), stock.SortedUnique(b)
	if len(x) != len(y) {
		return false
	}
	for i := range x {
		if x[i] != y[i] {
			return false
		}
	}
	return true
}
