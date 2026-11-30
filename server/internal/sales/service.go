package sales

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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

// Service menjalankan operasi penjualan.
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

// nn membungkus uuid non-null untuk parameter query yang bertipe NullUUID (kolom ref_* boleh NULL).
func nn(id uuid.UUID) uuid.NullUUID { return uuid.NullUUID{UUID: id, Valid: true} }

func nullUUID(u *uuid.UUID) uuid.NullUUID {
	if u == nil {
		return uuid.NullUUID{}
	}
	return uuid.NullUUID{UUID: *u, Valid: true}
}

func uuidPtr(n uuid.NullUUID) *uuid.UUID {
	if !n.Valid {
		return nil
	}
	u := n.UUID
	return &u
}

func txtOf(s *string) pgtype.Text {
	if s == nil {
		return pgtype.Text{}
	}
	return pgtype.Text{String: *s, Valid: true}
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

func toAPISale(s store.Sale, lines []store.SaleLine, pays []store.SalePayment) api.Sale {
	out := api.Sale{
		ID: s.ID, OutletID: s.OutletID, DeviceID: uuidPtr(s.DeviceID), ShiftID: uuidPtr(s.ShiftID), Type: string(s.Type),
		Number: s.Number, OccurredAt: s.OccurredAt.UTC(), CustomerID: uuidPtr(s.CustomerID), DoctorID: uuidPtr(s.DoctorID),
		PrescriptionNo: strPtr(s.PrescriptionNo), PatientName: strPtr(s.PatientName), PatientAddress: strPtr(s.PatientAddress),
		PatientPhone: strPtr(s.PatientPhone), RefSaleID: uuidPtr(s.RefSaleID), CashierID: uuidPtr(s.CashierID),
		Subtotal: api.Money{Decimal: s.Subtotal}, Discount: api.Money{Decimal: s.Discount}, Tax: api.Money{Decimal: s.Tax},
		OtherCost: api.Money{Decimal: s.OtherCost}, Rounding: api.Money{Decimal: s.Rounding}, Total: api.Money{Decimal: s.Total},
		CogsTotal: api.Money{Decimal: s.CogsTotal}, CashTendered: api.Money{Decimal: s.CashTendered},
		ChangeAmount: api.Money{Decimal: s.ChangeAmount}, CreditAmount: api.Money{Decimal: s.CreditAmount},
		CreditPaid: api.Money{Decimal: s.CreditPaid}, DueDate: datePtr(s.DueDate), PaymentStatus: string(s.PaymentStatus),
		Status: string(s.Status), Notes: strPtr(s.Notes), CreatedAt: s.CreatedAt.UTC(), UpdatedAt: s.UpdatedAt.UTC(),
		Lines: make([]api.SaleLine, len(lines)), Payments: make([]api.SalePayment, len(pays)),
	}
	for i, l := range lines {
		out.Lines[i] = api.SaleLine{ID: l.ID, LineNo: l.LineNo, ItemID: l.ItemID, UnitID: l.UnitID, Qty: api.Qty{Decimal: l.Qty},
			Conversion: api.Qty{Decimal: l.Conversion}, QtyBase: api.Qty{Decimal: l.QtyBase}, Price: api.Money{Decimal: l.Price},
			DiscountPct: api.Pct{Decimal: l.DiscountPct}, DiscountAmount: api.Money{Decimal: l.DiscountAmount},
			Tax: api.Money{Decimal: l.Tax}, Total: api.Money{Decimal: l.Total}, Cogs: api.Money{Decimal: l.Cogs},
			CogsProvisional: l.CogsProvisional, RefLineID: uuidPtr(l.RefLineID)}
	}
	for i, p := range pays {
		out.Payments[i] = api.SalePayment{ID: p.ID, Method: string(p.Method), Amount: api.Money{Decimal: p.Amount}, Reference: strPtr(p.Reference)}
	}
	return out
}

func loadSale(ctx context.Context, q *store.Queries, s store.Sale) (api.Sale, error) {
	lines, err := q.ListSaleLines(ctx, s.ID)
	if err != nil {
		return api.Sale{}, fmt.Errorf("baris nota: %w", err)
	}
	pays, err := q.ListSalePayments(ctx, s.ID)
	if err != nil {
		return api.Sale{}, fmt.Errorf("pembayaran nota: %w", err)
	}
	return toAPISale(s, lines, pays), nil
}

// Get mengembalikan satu nota lengkap. Outlet nota harus milik pemanggil.
func (s *Service) Get(ctx context.Context, actor auth.Principal, id uuid.UUID) (api.Sale, error) {
	q := store.New(s.pool)
	row, err := q.GetSale(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return api.Sale{}, notFound("Nota")
	}
	if err != nil {
		return api.Sale{}, fmt.Errorf("ambil nota: %w", err)
	}
	if err := actor.CheckOutlet(row.OutletID); err != nil {
		return api.Sale{}, notFound("Nota") // jangan membocorkan keberadaan nota outlet lain
	}
	return loadSale(ctx, q, row)
}

// ListParams adalah parameter GET /sales.
type ListParams struct {
	OutletID  uuid.UUID
	From, To  string // YYYY-MM-DD menurut zona waktu outlet, keduanya inklusif; kosong = 30 hari terakhir
	Type      string
	Status    string
	CashierID *uuid.UUID
	Q         string
	Cursor    string
	Limit     *int
}

type saleCursor struct {
	At time.Time `json:"t"`
	ID uuid.UUID `json:"i"`
}

// List: nota terbaru dulu, paging keyset (occurred_at, id).
func (s *Service) List(ctx context.Context, actor auth.Principal, p ListParams) (api.List[api.SaleSummary], error) {
	var v vd
	if p.OutletID == uuid.Nil {
		v.add("outlet_id", "required", "")
	}
	if p.Type != "" && !oneOf(p.Type, api.SaleTypes) {
		v.add("type", "invalid_value", strings.Join(api.SaleTypes, "|"))
	}
	if p.Status != "" && !oneOf(p.Status, []string{"draft", "posted", "void"}) {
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
		return api.List[api.SaleSummary]{}, err
	}
	if err := actor.CheckOutlet(p.OutletID); err != nil {
		return api.List[api.SaleSummary]{}, err
	}
	q := store.New(s.pool)
	outlet, err := q.GetOutlet(ctx, p.OutletID)
	if errors.Is(err, pgx.ErrNoRows) {
		return api.List[api.SaleSummary]{}, apperr.Validation("Outlet tidak ditemukan", api.ErrorDetail{Field: "outlet_id", Issue: "not_found"})
	}
	if err != nil {
		return api.List[api.SaleSummary]{}, fmt.Errorf("ambil outlet: %w", err)
	}
	loc, err := time.LoadLocation(outlet.Timezone)
	if err != nil {
		return api.List[api.SaleSummary]{}, fmt.Errorf("zona waktu outlet %q: %w", outlet.Timezone, err)
	}
	from, to, err := dateRange(s.now().In(loc), loc, p.From, p.To)
	if err != nil {
		return api.List[api.SaleSummary]{}, err
	}
	arg := store.ListSalesParams{OutletID: p.OutletID, FromAt: from, ToAt: to, CashierID: nullUUID(p.CashierID), RowLimit: int32(limit + 1)}
	if p.Type != "" {
		arg.Type = store.NullSaleType{SaleType: store.SaleType(p.Type), Valid: true}
	}
	if p.Status != "" {
		arg.Status = store.NullDocStatus{DocStatus: store.DocStatus(p.Status), Valid: true}
	}
	arg.Q = page.Like(p.Q)
	if p.Cursor != "" {
		var c saleCursor
		b, err := base64.RawURLEncoding.DecodeString(p.Cursor)
		if err == nil {
			err = json.Unmarshal(b, &c)
		}
		if err != nil || c.ID == uuid.Nil {
			return api.List[api.SaleSummary]{}, apperr.Validation("cursor tidak valid", api.ErrorDetail{Field: "cursor", Issue: "invalid_value"})
		}
		arg.AfterAt, arg.AfterID = &c.At, uuid.NullUUID{UUID: c.ID, Valid: true}
	}
	rows, err := q.ListSales(ctx, arg)
	if err != nil {
		return api.List[api.SaleSummary]{}, fmt.Errorf("daftar nota: %w", err)
	}
	var next *string
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[len(rows)-1]
		b, _ := json.Marshal(saleCursor{At: last.OccurredAt.UTC(), ID: last.ID})
		c := base64.RawURLEncoding.EncodeToString(b)
		next = &c
	}
	out := make([]api.SaleSummary, len(rows))
	for i, r := range rows {
		out[i] = api.SaleSummary{ID: r.ID, OutletID: r.OutletID, Type: string(r.Type), Number: r.Number, OccurredAt: r.OccurredAt.UTC(),
			CustomerID: uuidPtr(r.CustomerID), CashierID: uuidPtr(r.CashierID), RefSaleID: uuidPtr(r.RefSaleID),
			Total: api.Money{Decimal: r.Total}, CogsTotal: api.Money{Decimal: r.CogsTotal}, PaymentStatus: string(r.PaymentStatus), Status: string(r.Status)}
	}
	return api.List[api.SaleSummary]{Data: out, NextCursor: next}, nil
}

// dateRange mengubah from/to (tanggal bisnis, inklusif) menjadi [from, to) dalam waktu absolut.
// Kosong = 30 hari terakhir sampai hari ini.
func dateRange(nowLocal time.Time, loc *time.Location, from, to string) (time.Time, time.Time, error) {
	parse := func(field, s string, def time.Time) (time.Time, error) {
		if s == "" {
			return def, nil
		}
		t, err := time.ParseInLocation("2006-01-02", s, loc)
		if err != nil {
			return time.Time{}, apperr.Validation(field+" harus tanggal YYYY-MM-DD", api.ErrorDetail{Field: field, Issue: "invalid_value", Expected: "YYYY-MM-DD"})
		}
		return t, nil
	}
	midnight := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, loc)
	f, err := parse("from", from, midnight.AddDate(0, 0, -30))
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	t, err := parse("to", to, midnight)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	if t.Before(f) {
		return time.Time{}, time.Time{}, apperr.Validation("to tidak boleh sebelum from", api.ErrorDetail{Field: "to", Issue: "before_from"})
	}
	return f.UTC(), t.AddDate(0, 0, 1).UTC(), nil
}
