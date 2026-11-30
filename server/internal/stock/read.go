package stock

import (
	"context"
	"errors"
	"fmt"
	"strings"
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

// Reader menyajikan data stok (baca saja).
type Reader struct{ pool *pgxpool.Pool }

// NewReader membuat Reader.
func NewReader(pool *pgxpool.Pool) *Reader { return &Reader{pool: pool} }

const (
	maxCardDays = 366
	maxCardRows = 5000
)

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

func uuidPtr(n uuid.NullUUID) *uuid.UUID {
	if !n.Valid {
		return nil
	}
	u := n.UUID
	return &u
}

func bad(field, issue, expected string) error {
	return apperr.Validation("Parameter tidak valid", api.ErrorDetail{Field: field, Issue: issue, Expected: expected})
}

// access memeriksa outlet milik pemanggil dan mengembalikan outlet-nya.
func (r *Reader) access(ctx context.Context, q *store.Queries, actor auth.Principal, outletID uuid.UUID) (store.Outlet, error) {
	if outletID == uuid.Nil {
		return store.Outlet{}, bad("outlet_id", "required", "")
	}
	if err := actor.CheckOutlet(outletID); err != nil {
		return store.Outlet{}, err
	}
	o, err := q.GetOutlet(ctx, outletID)
	if errors.Is(err, pgx.ErrNoRows) {
		return store.Outlet{}, bad("outlet_id", "not_found", "")
	}
	if err != nil {
		return store.Outlet{}, fmt.Errorf("ambil outlet: %w", err)
	}
	return o, nil
}

// BalancesParams adalah parameter GET /stock/balances.
type BalancesParams struct {
	OutletID uuid.UUID
	Q        string
	OnlyLow  bool
	Cursor   string
	Limit    *int
}

// Balances: saldo semua barang stok (termasuk yang 0), urut nama.
func (r *Reader) Balances(ctx context.Context, actor auth.Principal, p BalancesParams) (api.List[api.StockBalance], error) {
	q := store.New(r.pool)
	if _, err := r.access(ctx, q, actor, p.OutletID); err != nil {
		return api.List[api.StockBalance]{}, err
	}
	limit := 50
	if p.Limit != nil {
		limit = *p.Limit
	}
	if limit < 1 || limit > 200 {
		return api.List[api.StockBalance]{}, bad("limit", "out_of_range", "1-200")
	}
	arg := store.ListStockBalancesParams{OutletID: p.OutletID, Q: page.Like(p.Q), OnlyLow: p.OnlyLow, RowLimit: int32(limit + 1)}
	if p.Cursor != "" {
		name, id, ok := page.Decode(p.Cursor)
		if !ok {
			return api.List[api.StockBalance]{}, bad("cursor", "invalid_value", "")
		}
		arg.AfterName, arg.AfterID = pgtype.Text{String: name, Valid: true}, uuid.NullUUID{UUID: id, Valid: true}
	}
	rows, err := q.ListStockBalances(ctx, arg)
	if err != nil {
		return api.List[api.StockBalance]{}, fmt.Errorf("saldo stok: %w", err)
	}
	var next *string
	if len(rows) > limit {
		rows = rows[:limit]
		c := page.Encode(rows[limit-1].Name, rows[limit-1].ItemID)
		next = &c
	}
	out := make([]api.StockBalance, len(rows))
	for i, b := range rows {
		out[i] = api.StockBalance{ItemID: b.ItemID, Code: b.Code, Name: b.Name, BaseUnitID: b.BaseUnitID,
			Qty: api.Qty{Decimal: b.Qty}, Value: api.Money{Decimal: b.Value}, MinStock: api.Qty{Decimal: b.MinStock},
			IsLow: b.Qty.LessThanOrEqual(b.MinStock)}
	}
	return api.List[api.StockBalance]{Data: out, NextCursor: next}, nil
}

// Batches: batch satu barang (yang masih berisi, atau semuanya bila includeEmpty), urutan FIFO.
func (r *Reader) Batches(ctx context.Context, actor auth.Principal, outletID, itemID uuid.UUID, includeEmpty bool) (api.List[api.StockBatch], error) {
	q := store.New(r.pool)
	if _, err := r.access(ctx, q, actor, outletID); err != nil {
		return api.List[api.StockBatch]{}, err
	}
	if itemID == uuid.Nil {
		return api.List[api.StockBatch]{}, bad("item_id", "required", "")
	}
	rows, err := q.ListStockBatches(ctx, store.ListStockBatchesParams{OutletID: outletID, ItemID: itemID, IncludeEmpty: includeEmpty})
	if err != nil {
		return api.List[api.StockBatch]{}, fmt.Errorf("batch stok: %w", err)
	}
	out := make([]api.StockBatch, len(rows))
	for i, b := range rows {
		out[i] = api.StockBatch{ID: b.ID, ItemID: b.ItemID, Source: string(b.Source), BatchNo: strPtr(b.BatchNo), ExpiryDate: datePtr(b.ExpiryDate),
			ReceivedAt: b.ReceivedAt.UTC(), UnitCost: api.Cost{Decimal: b.UnitCost}, QtyIn: api.Qty{Decimal: b.QtyIn}, QtyRemaining: api.Qty{Decimal: b.QtyRemaining}}
	}
	return api.List[api.StockBatch]{Data: out}, nil
}

// Card: kartu stok satu barang untuk rentang tanggal bisnis [from, to] (zona waktu outlet), dengan saldo berjalan.
func (r *Reader) Card(ctx context.Context, actor auth.Principal, outletID, itemID uuid.UUID, from, to string) (api.StockCard, error) {
	q := store.New(r.pool)
	outlet, err := r.access(ctx, q, actor, outletID)
	if err != nil {
		return api.StockCard{}, err
	}
	if itemID == uuid.Nil {
		return api.StockCard{}, bad("item_id", "required", "")
	}
	loc, err := time.LoadLocation(outlet.Timezone)
	if err != nil {
		return api.StockCard{}, fmt.Errorf("zona waktu outlet %q: %w", outlet.Timezone, err)
	}
	f, err := time.ParseInLocation("2006-01-02", from, loc)
	if err != nil {
		return api.StockCard{}, bad("from", "invalid_value", "YYYY-MM-DD")
	}
	t, err := time.ParseInLocation("2006-01-02", to, loc)
	if err != nil {
		return api.StockCard{}, bad("to", "invalid_value", "YYYY-MM-DD")
	}
	if t.Before(f) {
		return api.StockCard{}, bad("to", "before_from", "")
	}
	if t.Sub(f) > maxCardDays*24*time.Hour {
		return api.StockCard{}, bad("to", "range_too_long", fmt.Sprintf("<= %d hari", maxCardDays))
	}
	end := t.AddDate(0, 0, 1)
	opening, err := q.StockOpeningQty(ctx, store.StockOpeningQtyParams{OutletID: outletID, ItemID: itemID, OccurredAt: f.UTC()})
	if err != nil {
		return api.StockCard{}, fmt.Errorf("saldo awal: %w", err)
	}
	rows, err := q.ListStockCard(ctx, store.ListStockCardParams{OutletID: outletID, ItemID: itemID, OccurredAt: f.UTC(), OccurredAt_2: end.UTC(), Limit: maxCardRows + 1})
	if err != nil {
		return api.StockCard{}, fmt.Errorf("kartu stok: %w", err)
	}
	if len(rows) > maxCardRows {
		return api.StockCard{}, bad("to", "too_many_rows", fmt.Sprintf("persempit rentang tanggal (> %d mutasi)", maxCardRows))
	}
	card := api.StockCard{ItemID: itemID, OpeningQty: api.Qty{Decimal: opening}, Entries: make([]api.StockCardEntry, len(rows))}
	run := opening
	for i, m := range rows {
		run = run.Add(m.QtyBase)
		card.Entries[i] = api.StockCardEntry{ID: m.ID, OccurredAt: m.OccurredAt.UTC(), Type: string(m.Type), QtyBase: api.Qty{Decimal: m.QtyBase},
			UnitCost: api.Cost{Decimal: m.UnitCost}, BatchID: uuidPtr(m.BatchID), Deficit: !m.BatchID.Valid && m.QtyBase.IsNegative(),
			RefTable: strPtr(m.RefTable), RefID: uuidPtr(m.RefID), RefLineID: uuidPtr(m.RefLineID), BalanceAfter: api.Qty{Decimal: run}}
	}
	card.ClosingQty = api.Qty{Decimal: run}
	return card, nil
}

// Deficits: barang yang terjual saat stok sistem habis (menunggu pembelian yang melunasinya).
func (r *Reader) Deficits(ctx context.Context, actor auth.Principal, outletID uuid.UUID) (api.List[api.StockDeficit], error) {
	q := store.New(r.pool)
	if _, err := r.access(ctx, q, actor, outletID); err != nil {
		return api.List[api.StockDeficit]{}, err
	}
	rows, err := q.ListStockDeficits(ctx, outletID)
	if err != nil {
		return api.List[api.StockDeficit]{}, fmt.Errorf("defisit stok: %w", err)
	}
	out := make([]api.StockDeficit, len(rows))
	for i, d := range rows {
		out[i] = api.StockDeficit{ItemID: d.ItemID, Code: d.Code, Name: d.Name, OccurredAt: d.OccurredAt.UTC(), Qty: api.Qty{Decimal: d.Qty},
			ProvisionalCost: api.Cost{Decimal: d.ProvisionalCost}, SaleID: uuidPtr(d.SaleID), SaleLineID: uuidPtr(d.SaleLineID)}
	}
	return api.List[api.StockDeficit]{Data: out}, nil
}

// Expiry: batch berisi dengan status kedaluwarsa (menurut tanggal bisnis outlet), terdekat dulu.
func (r *Reader) Expiry(ctx context.Context, actor auth.Principal, outletID uuid.UUID, status string) (api.List[api.StockExpiryRow], error) {
	q := store.New(r.pool)
	if _, err := r.access(ctx, q, actor, outletID); err != nil {
		return api.List[api.StockExpiryRow]{}, err
	}
	arg := store.ListStockExpiryParams{OutletID: outletID}
	if status = strings.TrimSpace(status); status != "" {
		ok := false
		for _, s := range api.StockExpiry {
			ok = ok || s == status
		}
		if !ok {
			return api.List[api.StockExpiryRow]{}, bad("status", "invalid_value", strings.Join(api.StockExpiry, "|"))
		}
		arg.Status = pgtype.Text{String: status, Valid: true}
	}
	rows, err := q.ListStockExpiry(ctx, arg)
	if err != nil {
		return api.List[api.StockExpiryRow]{}, fmt.Errorf("kedaluwarsa: %w", err)
	}
	out := make([]api.StockExpiryRow, len(rows))
	for i, e := range rows {
		out[i] = api.StockExpiryRow{ItemID: e.ItemID, Code: e.Code, Name: e.Name, BatchNo: strPtr(e.BatchNo), ExpiryDate: datePtr(e.ExpiryDate),
			QtyRemaining: api.Qty{Decimal: e.QtyRemaining}, UnitCost: api.Cost{Decimal: e.UnitCost}, Value: api.Money{Decimal: e.Value}, ExpiryStatus: e.ExpiryStatus}
	}
	return api.List[api.StockExpiryRow]{Data: out}, nil
}
