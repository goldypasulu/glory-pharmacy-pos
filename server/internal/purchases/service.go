package purchases

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"glorypos/server/internal/apperr"
	"glorypos/server/internal/auth"
	"glorypos/server/internal/page"
	"glorypos/server/internal/store"
	"glorypos/shared/api"
)

// Service menjalankan operasi pembelian.
type Service struct {
	pool *pgxpool.Pool
	log  *slog.Logger
	now  func() time.Time
}

// NewService membuat Service. log = nil berarti slog.Default(); now = nil berarti time.Now.
func NewService(pool *pgxpool.Pool, log *slog.Logger, now func() time.Time) *Service {
	if log == nil {
		log = slog.Default()
	}
	if now == nil {
		now = time.Now
	}
	return &Service{pool: pool, log: log, now: now}
}

func notFound(what string) error { return apperr.New(api.CodeNotFound, what+" tidak ditemukan") }

func nn(id uuid.UUID) uuid.NullUUID { return uuid.NullUUID{UUID: id, Valid: true} }

func uuidPtr(n uuid.NullUUID) *uuid.UUID {
	if !n.Valid {
		return nil
	}
	u := n.UUID
	return &u
}

func strPtr(t pgtype.Text) *string {
	if !t.Valid {
		return nil
	}
	s := t.String
	return &s
}

func datePtr(d pgtype.Date) *string {
	if !d.Valid {
		return nil
	}
	s := d.Time.Format("2006-01-02")
	return &s
}

func txt(s *string) pgtype.Text {
	if s == nil {
		return pgtype.Text{}
	}
	return pgtype.Text{String: *s, Valid: true}
}

func date(t *time.Time) pgtype.Date {
	if t == nil {
		return pgtype.Date{}
	}
	return pgtype.Date{Time: *t, Valid: true}
}

func loadPurchase(ctx context.Context, q *store.Queries, p store.Purchase) (api.Purchase, error) {
	lines, err := q.ListPurchaseLines(ctx, p.ID)
	if err != nil {
		return api.Purchase{}, fmt.Errorf("baris faktur: %w", err)
	}
	links, err := q.ListPurchaseLineBatches(ctx, p.ID)
	if err != nil {
		return api.Purchase{}, fmt.Errorf("batch faktur: %w", err)
	}
	batchOf := make(map[uuid.UUID]uuid.UUID, len(links))
	for _, l := range links {
		batchOf[l.LineID] = l.BatchID
	}
	out := api.Purchase{
		ID: p.ID, OutletID: p.OutletID, Type: string(p.Type), Number: p.Number, SupplierInvoiceNo: strPtr(p.SupplierInvoiceNo),
		SupplierID: uuidPtr(p.SupplierID), RefPurchaseID: uuidPtr(p.RefPurchaseID), OccurredAt: p.OccurredAt.UTC(), DueDate: datePtr(p.DueDate),
		Subtotal: api.Money{Decimal: p.Subtotal}, Discount: api.Money{Decimal: p.Discount}, Tax: api.Money{Decimal: p.Tax},
		OtherCost: api.Money{Decimal: p.OtherCost}, Total: api.Money{Decimal: p.Total}, PaidAmount: api.Money{Decimal: p.PaidAmount},
		PaymentStatus: string(p.PaymentStatus), Status: string(p.Status), Notes: strPtr(p.Notes), CreatedBy: uuidPtr(p.CreatedBy),
		CreatedAt: p.CreatedAt.UTC(), UpdatedAt: p.UpdatedAt.UTC(), Lines: make([]api.PurchaseLine, len(lines)),
	}
	for i, l := range lines {
		pl := api.PurchaseLine{ID: l.ID, RefLineID: uuidPtr(l.RefLineID), LineNo: l.LineNo, ItemID: l.ItemID, UnitID: l.UnitID, Qty: api.Qty{Decimal: l.Qty},
			Conversion: api.Qty{Decimal: l.Conversion}, QtyBase: api.Qty{Decimal: l.QtyBase}, Price: api.Cost{Decimal: l.Price},
			DiscountPct: api.Pct{Decimal: l.DiscountPct}, Tax: api.Money{Decimal: l.Tax}, Total: api.Money{Decimal: l.Total},
			BatchNo: strPtr(l.BatchNo), ExpiryDate: datePtr(l.ExpiryDate)}
		if b, ok := batchOf[l.ID]; ok {
			pl.BatchID = &b
		}
		out.Lines[i] = pl
	}
	return out, nil
}

// Get mengembalikan satu faktur lengkap. Outlet faktur harus milik pemanggil.
func (s *Service) Get(ctx context.Context, actor auth.Principal, id uuid.UUID) (api.Purchase, error) {
	q := store.New(s.pool)
	row, err := q.GetPurchase(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return api.Purchase{}, notFound("Faktur")
	}
	if err != nil {
		return api.Purchase{}, fmt.Errorf("ambil faktur: %w", err)
	}
	if err := actor.CheckOutlet(row.OutletID); err != nil {
		return api.Purchase{}, notFound("Faktur")
	}
	return loadPurchase(ctx, q, row)
}

// ListParams adalah parameter GET /purchases.
type ListParams struct {
	OutletID   uuid.UUID
	From, To   string // YYYY-MM-DD menurut zona waktu outlet, inklusif; kosong = 30 hari terakhir
	SupplierID *uuid.UUID
	Status     string
	Q          string
	Cursor     string
	Limit      *int
}

// List: faktur terbaru dulu, paging keyset (occurred_at, id). q mencari nomor internal dan nomor faktur PBF.
func (s *Service) List(ctx context.Context, actor auth.Principal, p ListParams) (api.List[api.PurchaseSummary], error) {
	var v vd
	if p.OutletID == uuid.Nil {
		v.add("outlet_id", "required", "")
	}
	if p.Status != "" && p.Status != "posted" && p.Status != "void" && p.Status != "draft" {
		v.add("status", "invalid_value", "draft|posted|void")
	}
	limit := 50
	if p.Limit != nil {
		limit = *p.Limit
	}
	if limit < 1 || limit > 200 {
		v.add("limit", "out_of_range", "1-200")
	}
	if err := v.err(); err != nil {
		return api.List[api.PurchaseSummary]{}, err
	}
	if err := actor.CheckOutlet(p.OutletID); err != nil {
		return api.List[api.PurchaseSummary]{}, err
	}
	q := store.New(s.pool)
	outlet, err := q.GetOutlet(ctx, p.OutletID)
	if errors.Is(err, pgx.ErrNoRows) {
		return api.List[api.PurchaseSummary]{}, apperr.Validation("Outlet tidak ditemukan", api.ErrorDetail{Field: "outlet_id", Issue: "not_found"})
	}
	if err != nil {
		return api.List[api.PurchaseSummary]{}, fmt.Errorf("ambil outlet: %w", err)
	}
	loc, err := time.LoadLocation(outlet.Timezone)
	if err != nil {
		return api.List[api.PurchaseSummary]{}, fmt.Errorf("zona waktu outlet %q: %w", outlet.Timezone, err)
	}
	from, to, err := page.DateRange(s.now().In(loc), loc, p.From, p.To)
	if err != nil {
		return api.List[api.PurchaseSummary]{}, err
	}
	arg := store.ListPurchasesParams{OutletID: p.OutletID, FromAt: from, ToAt: to, Q: page.Like(p.Q), RowLimit: int32(limit + 1)}
	if p.SupplierID != nil {
		arg.SupplierID = nn(*p.SupplierID)
	}
	if p.Status != "" {
		arg.Status = store.NullDocStatus{DocStatus: store.DocStatus(p.Status), Valid: true}
	}
	if p.Cursor != "" {
		at, id, ok := page.DecodeTime(p.Cursor)
		if !ok {
			return api.List[api.PurchaseSummary]{}, apperr.Validation("cursor tidak valid", api.ErrorDetail{Field: "cursor", Issue: "invalid_value"})
		}
		arg.AfterAt, arg.AfterID = &at, nn(id)
	}
	rows, err := q.ListPurchases(ctx, arg)
	if err != nil {
		return api.List[api.PurchaseSummary]{}, fmt.Errorf("daftar faktur: %w", err)
	}
	var next *string
	if len(rows) > limit {
		rows = rows[:limit]
		c := page.EncodeTime(rows[limit-1].OccurredAt, rows[limit-1].ID)
		next = &c
	}
	out := make([]api.PurchaseSummary, len(rows))
	for i, r := range rows {
		out[i] = api.PurchaseSummary{ID: r.ID, OutletID: r.OutletID, Type: string(r.Type), Number: r.Number, SupplierInvoiceNo: strPtr(r.SupplierInvoiceNo),
			SupplierID: uuidPtr(r.SupplierID), OccurredAt: r.OccurredAt.UTC(), DueDate: datePtr(r.DueDate), Total: api.Money{Decimal: r.Total},
			PaidAmount: api.Money{Decimal: r.PaidAmount}, PaymentStatus: string(r.PaymentStatus), Status: string(r.Status)}
	}
	return api.List[api.PurchaseSummary]{Data: out, NextCursor: next}, nil
}
