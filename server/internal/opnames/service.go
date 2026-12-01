// Package opnames: stok opname. Draft menampung hasil hitung per barang (atau per batch); finalisasi mengubah selisih
// menjadi mutasi stok. Selisih dihitung saat barang dihitung (system_qty pada counted_at) dan diterapkan sebagai
// selisih saat finalisasi, jadi penjualan yang terjadi di antara keduanya tidak merusak hasil akhir.
package opnames

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"

	"glorypos/server/internal/apperr"
	"glorypos/server/internal/auth"
	"glorypos/server/internal/stock"
	"glorypos/server/internal/store"
	"glorypos/shared/api"
	"glorypos/shared/money"
	"glorypos/shared/numbering"
)

const (
	docPrefix     = "OP"
	maxLines      = 300
	maxFutureSkew = 24 * time.Hour
)

var maxQty = decimal.RequireFromString("999999999999.999")

// Service menjalankan operasi stok opname.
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

func notFound() error { return apperr.New(api.CodeNotFound, "Opname tidak ditemukan") }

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

func txt(s *string) pgtype.Text {
	if s == nil {
		return pgtype.Text{}
	}
	return pgtype.Text{String: *s, Valid: true}
}

func datePtr(d pgtype.Date) *string {
	if !d.Valid {
		return nil
	}
	s := d.Time.Format("2006-01-02")
	return &s
}

type vd struct{ details []api.ErrorDetail }

func (v *vd) add(field, issue, expected string) {
	v.details = append(v.details, api.ErrorDetail{Field: field, Issue: issue, Expected: expected})
}

func (v *vd) err() error {
	if len(v.details) == 0 {
		return nil
	}
	return apperr.Validation("Data opname tidak valid", v.details...)
}

func trimText(v *vd, field string, s *string, max int) *string {
	if s == nil {
		return nil
	}
	t := strings.TrimSpace(*s)
	if t == "" {
		return nil
	}
	if utf8.RuneCountInString(t) > max {
		v.add(field, "too_long", fmt.Sprintf("<= %d karakter", max))
	}
	return &t
}

func toAPI(o store.StockOpname, lines []store.StockOpnameLine) api.Opname {
	out := api.Opname{ID: o.ID, OutletID: o.OutletID, Number: o.Number, StartedAt: o.StartedAt.UTC(), Status: string(o.Status),
		ScopeNote: strPtr(o.ScopeNote), CreatedBy: uuidPtr(o.CreatedBy), CreatedAt: o.CreatedAt.UTC(), UpdatedAt: o.UpdatedAt.UTC(),
		Lines: make([]api.OpnameLine, len(lines))}
	if o.FinalizedAt != nil {
		t := o.FinalizedAt.UTC()
		out.FinalizedAt = &t
	}
	for i, l := range lines {
		out.Lines[i] = api.OpnameLine{ID: l.ID, ItemID: l.ItemID, BatchID: uuidPtr(l.BatchID), CountedAt: l.CountedAt.UTC(),
			SystemQty: api.Qty{Decimal: l.SystemQty}, PhysicalQty: api.Qty{Decimal: l.PhysicalQty}, DiffQty: api.Qty{Decimal: l.DiffQty},
			UnitCost: api.Cost{Decimal: l.UnitCost}, DiffValue: api.Money{Decimal: l.DiffValue}, ExpiryDate: datePtr(l.ExpiryDate),
			CountedBy: uuidPtr(l.CountedBy), Notes: strPtr(l.Notes)}
	}
	return out
}

func load(ctx context.Context, q *store.Queries, o store.StockOpname) (api.Opname, error) {
	lines, err := q.ListOpnameLines(ctx, o.ID)
	if err != nil {
		return api.Opname{}, fmt.Errorf("baris opname: %w", err)
	}
	return toAPI(o, lines), nil
}

// Get mengembalikan satu opname lengkap. Outlet opname harus milik pemanggil.
func (s *Service) Get(ctx context.Context, actor auth.Principal, id uuid.UUID) (api.Opname, error) {
	q := store.New(s.pool)
	row, err := q.GetOpname(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return api.Opname{}, notFound()
	}
	if err != nil {
		return api.Opname{}, fmt.Errorf("ambil opname: %w", err)
	}
	if err := actor.CheckOutlet(row.OutletID); err != nil {
		return api.Opname{}, notFound()
	}
	return load(ctx, q, row)
}

// List: opname terbaru dulu (maksimum 100), boleh disaring status.
func (s *Service) List(ctx context.Context, actor auth.Principal, outlet uuid.UUID, status string) ([]api.OpnameSummary, error) {
	var v vd
	if outlet == uuid.Nil {
		v.add("outlet_id", "required", "")
	}
	if status != "" && status != "draft" && status != "posted" && status != "void" {
		v.add("status", "invalid_value", "draft|posted|void")
	}
	if err := v.err(); err != nil {
		return nil, err
	}
	if err := actor.CheckOutlet(outlet); err != nil {
		return nil, err
	}
	arg := store.ListOpnamesParams{OutletID: outlet, RowLimit: 100}
	if status != "" {
		arg.Status = store.NullDocStatus{DocStatus: store.DocStatus(status), Valid: true}
	}
	rows, err := store.New(s.pool).ListOpnames(ctx, arg)
	if err != nil {
		return nil, fmt.Errorf("daftar opname: %w", err)
	}
	out := make([]api.OpnameSummary, len(rows))
	for i, r := range rows {
		out[i] = api.OpnameSummary{ID: r.ID, OutletID: r.OutletID, Number: r.Number, StartedAt: r.StartedAt.UTC(), Status: string(r.Status), ScopeNote: strPtr(r.ScopeNote)}
		if r.FinalizedAt != nil {
			t := r.FinalizedAt.UTC()
			out[i].FinalizedAt = &t
		}
	}
	return out, nil
}

// Create membuat opname draft. POST ulang dengan id yang sama dan isi sama mengembalikan opname itu (created = false).
func (s *Service) Create(ctx context.Context, actor auth.Principal, req api.OpnameCreateRequest) (o api.Opname, created bool, err error) {
	var v vd
	if req.ID == uuid.Nil {
		v.add("id", "required", "UUIDv7 dari klien")
	}
	if req.OutletID == uuid.Nil {
		v.add("outlet_id", "required", "")
	}
	scope := trimText(&v, "scope_note", req.ScopeNote, 500)
	if err := v.err(); err != nil {
		return api.Opname{}, false, err
	}
	if err := actor.CheckOutlet(req.OutletID); err != nil {
		return api.Opname{}, false, err
	}
	q := store.New(s.pool)
	replay := func() (api.Opname, bool, error) {
		row, err := q.GetOpname(ctx, req.ID)
		if err != nil {
			return api.Opname{}, false, fmt.Errorf("baca opname pemenang: %w", err)
		}
		if row.OutletID != req.OutletID || strings.TrimSpace(row.ScopeNote.String) != strings.TrimSpace(sv(scope)) {
			return api.Opname{}, false, apperr.New(api.CodeConflict, "Opname dengan id itu sudah ada dengan isi berbeda",
				api.ErrorDetail{Field: "id", Issue: "already_exists"})
		}
		out, err := load(ctx, q, row)
		return out, false, err
	}
	if _, err := q.GetOpname(ctx, req.ID); err == nil {
		return replay()
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return api.Opname{}, false, fmt.Errorf("cek opname: %w", err)
	}
	err = store.WithTx(ctx, s.pool, func(q *store.Queries) error {
		outlet, err := q.GetOutlet(ctx, req.OutletID)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !outlet.IsActive) {
			return apperr.Validation("Outlet tidak ditemukan atau nonaktif", api.ErrorDetail{Field: "outlet_id", Issue: "not_found"})
		}
		if err != nil {
			return fmt.Errorf("ambil outlet: %w", err)
		}
		loc, err := time.LoadLocation(outlet.Timezone)
		if err != nil {
			return fmt.Errorf("zona waktu outlet %q: %w", outlet.Timezone, err)
		}
		now := s.now().UTC()
		local := now.In(loc)
		seq, err := q.NextDocNumber(ctx, store.NextDocNumberParams{OutletID: req.OutletID, Prefix: docPrefix, Period: local.Format("0601")})
		if err != nil {
			return fmt.Errorf("nomor dokumen: %w", err)
		}
		number, err := numbering.Format(outlet.Code, docPrefix, local.Year()%100, int(local.Month()), int(seq))
		if err != nil {
			return fmt.Errorf("nomor dokumen: %w", err)
		}
		row, err := q.InsertOpname(ctx, store.InsertOpnameParams{ID: req.ID, OutletID: req.OutletID, Number: number, StartedAt: now,
			ScopeNote: txt(scope), CreatedBy: nn(actor.UserID)})
		if err != nil {
			return fmt.Errorf("simpan opname: %w", err)
		}
		o, err = load(ctx, q, row)
		return err
	})
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" && pg.ConstraintName == "stock_opnames_pkey" { // dua permintaan sama serentak
		return replay()
	}
	if err != nil {
		return api.Opname{}, false, err
	}
	s.log.InfoContext(ctx, "opname dibuat", "opname_id", o.ID, "number", o.Number, "user_id", actor.UserID)
	return o, true, nil
}

func sv(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// PutLines menyimpan (upsert) hasil hitung ke opname draft. Tiap baris memotret system_qty pada counted_at.
// Aturan: satu baris per barang (hitung per barang) atau satu baris per batch (hitung per batch), tidak dicampur.
func (s *Service) PutLines(ctx context.Context, actor auth.Principal, id uuid.UUID, in []api.OpnameLineInput) (api.Opname, error) {
	var v vd
	if len(in) == 0 {
		v.add("lines", "required", "minimal satu baris")
	}
	if len(in) > maxLines {
		v.add("lines", "too_many", fmt.Sprintf("<= %d baris", maxLines))
	}
	now := s.now().UTC()
	type parsed struct {
		in     api.OpnameLineInput
		at     time.Time
		expiry pgtype.Date
		notes  *string
	}
	ps := make([]parsed, len(in))
	seenID := map[uuid.UUID]bool{}
	for i, l := range in {
		f := func(n string) string { return fmt.Sprintf("lines[%d].%s", i, n) }
		p := parsed{in: l, at: now}
		switch {
		case l.ID == uuid.Nil:
			v.add(f("id"), "required", "UUIDv7 dari klien")
		case seenID[l.ID]:
			v.add(f("id"), "duplicate", "")
		}
		seenID[l.ID] = true
		if l.ItemID == uuid.Nil {
			v.add(f("item_id"), "required", "")
		}
		if l.PhysicalQty.IsNegative() || l.PhysicalQty.GreaterThan(maxQty) {
			v.add(f("physical_qty"), "out_of_range", ">= 0")
		}
		if l.CountedAt != nil {
			p.at = l.CountedAt.UTC()
			if p.at.After(now.Add(maxFutureSkew)) {
				v.add(f("counted_at"), "too_far_future", "tidak lebih dari 24 jam ke depan")
			}
		}
		if l.ExpiryDate != nil && strings.TrimSpace(*l.ExpiryDate) != "" {
			t, err := time.Parse("2006-01-02", strings.TrimSpace(*l.ExpiryDate))
			if err != nil {
				v.add(f("expiry_date"), "invalid_value", "YYYY-MM-DD")
			} else {
				p.expiry = pgtype.Date{Time: t, Valid: true}
			}
		}
		p.notes = trimText(&v, f("notes"), l.Notes, 500)
		ps[i] = p
	}
	if err := v.err(); err != nil {
		return api.Opname{}, err
	}

	var out api.Opname
	err := store.WithTx(ctx, s.pool, func(q *store.Queries) error {
		o, err := q.GetOpnameForUpdate(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return notFound()
		}
		if err != nil {
			return fmt.Errorf("ambil opname: %w", err)
		}
		if err := actor.CheckOutlet(o.OutletID); err != nil {
			return notFound()
		}
		if o.Status != store.DocStatusDraft {
			return apperr.BusinessRule("opname_already_finalized", "Opname sudah difinalisasi dan tidak bisa diubah")
		}
		ids := make([]uuid.UUID, 0, len(ps))
		for _, p := range ps {
			ids = append(ids, p.in.ItemID)
		}
		itemRows, err := q.ListItemsByIDs(ctx, stock.SortedUnique(ids))
		if err != nil {
			return fmt.Errorf("ambil barang: %w", err)
		}
		items := make(map[uuid.UUID]store.Item, len(itemRows))
		for _, r := range itemRows {
			items[r.ID] = r
		}
		for i, p := range ps {
			f := func(n string) string { return fmt.Sprintf("lines[%d].%s", i, n) }
			it, ok := items[p.in.ItemID]
			switch {
			case !ok:
				v.add(f("item_id"), "not_found", "")
			case it.Kind != store.ItemKindStock:
				v.add(f("item_id"), "not_countable", "hanya barang kind stock yang di-opname")
			}
		}
		// batch harus milik barang dan outlet itu
		batches := map[uuid.UUID]store.StockBatch{}
		for i, p := range ps {
			if p.in.BatchID == nil {
				continue
			}
			b, err := q.GetStockBatch(ctx, *p.in.BatchID)
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && (b.OutletID != o.OutletID || b.ItemID != p.in.ItemID)) {
				v.add(fmt.Sprintf("lines[%d].batch_id", i), "not_found", "batch milik barang dan outlet ini")
				continue
			}
			if err != nil {
				return fmt.Errorf("ambil batch: %w", err)
			}
			batches[b.ID] = b
		}
		// satu baris per (barang) atau per (barang, batch); tidak dicampur dengan baris yang sudah ada
		existing, err := q.ListOpnameLines(ctx, id)
		if err != nil {
			return fmt.Errorf("baris opname: %w", err)
		}
		type key struct{ item, batch uuid.UUID }
		final := map[uuid.UUID]key{}
		for _, l := range existing {
			final[l.ID] = key{l.ItemID, l.BatchID.UUID}
		}
		for _, p := range ps {
			final[p.in.ID] = key{p.in.ItemID, uuidOrNil(p.in.BatchID)}
		}
		perItem := map[uuid.UUID]map[uuid.UUID]int{}
		for _, k := range final {
			if perItem[k.item] == nil {
				perItem[k.item] = map[uuid.UUID]int{}
			}
			perItem[k.item][k.batch]++
		}
		for i, p := range ps {
			set := perItem[p.in.ItemID]
			k := key{p.in.ItemID, uuidOrNil(p.in.BatchID)}
			switch {
			case set[k.batch] > 1:
				v.add(fmt.Sprintf("lines[%d].item_id", i), "duplicate", "satu baris per barang (atau per batch)")
			case set[uuid.Nil] > 0 && len(set) > 1:
				v.add(fmt.Sprintf("lines[%d].batch_id", i), "mixed_scope", "hitung per barang atau per batch, tidak dicampur")
			}
		}
		if err := v.err(); err != nil {
			return err
		}
		for _, p := range ps {
			var system decimal.Decimal
			cost := items[p.in.ItemID].LastCost
			if p.in.BatchID != nil {
				system, err = q.BatchQtyAt(ctx, store.BatchQtyAtParams{BatchID: nn(*p.in.BatchID), OccurredAt: p.at})
				cost = batches[*p.in.BatchID].UnitCost
			} else {
				system, err = q.ItemQtyAt(ctx, store.ItemQtyAtParams{OutletID: o.OutletID, ItemID: p.in.ItemID, OccurredAt: p.at})
			}
			if err != nil {
				return fmt.Errorf("stok saat dihitung: %w", err)
			}
			diff := money.Qty(p.in.PhysicalQty.Sub(system))
			if _, err := q.UpsertOpnameLine(ctx, store.UpsertOpnameLineParams{
				ID: p.in.ID, OpnameID: id, ItemID: p.in.ItemID, BatchID: uuid.NullUUID{UUID: uuidOrNil(p.in.BatchID), Valid: p.in.BatchID != nil},
				CountedAt: p.at, SystemQty: system, PhysicalQty: p.in.PhysicalQty.Decimal, DiffQty: diff, UnitCost: cost,
				DiffValue: money.Money(diff.Mul(cost)), ExpiryDate: p.expiry, CountedBy: nn(actor.UserID), Notes: txt(p.notes),
			}); errors.Is(err, pgx.ErrNoRows) {
				return apperr.New(api.CodeConflict, "Id baris sudah dipakai opname lain", api.ErrorDetail{Field: "lines", Issue: "id_taken"})
			} else if err != nil {
				return fmt.Errorf("simpan baris hitung: %w", err)
			}
		}
		out, err = load(ctx, q, o)
		return err
	})
	if err != nil {
		return api.Opname{}, err
	}
	return out, nil
}

func uuidOrNil(u *uuid.UUID) uuid.UUID {
	if u == nil {
		return uuid.Nil
	}
	return *u
}
