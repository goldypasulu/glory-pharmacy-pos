package master

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	_ "time/tzdata" // zona waktu tertanam: PC apotek (Windows) tidak punya database zona IANA

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"glorypos/server/internal/apperr"
	"glorypos/server/internal/auth"
	"glorypos/server/internal/store"
	"glorypos/shared/api"
)

// Kode outlet dipakai di nomor nota ({OUTLET}-{DEVICE}-{YYMM}-{urut}) yang dipisah "-",
// jadi hanya huruf dan angka.
var outletCodeRe = regexp.MustCompile(`^[A-Z0-9]{1,20}$`)

func toOutlet(o store.Outlet) api.Outlet {
	return api.Outlet{
		ID: o.ID, Code: o.Code, Name: o.Name, Address: strPtr(o.Address), Phone: strPtr(o.Phone), Npwp: strPtr(o.Npwp),
		SiaNumber: strPtr(o.SiaNumber), ApotekerName: strPtr(o.ApotekerName), SipaNumber: strPtr(o.SipaNumber),
		ReceiptFooter: strPtr(o.ReceiptFooter), Timezone: o.Timezone, IsActive: o.IsActive,
		CreatedAt: o.CreatedAt.UTC(), UpdatedAt: o.UpdatedAt.UTC(), DeletedAt: utc(o.DeletedAt),
	}
}

func validTimezone(v *validator, tz string) {
	if _, err := time.LoadLocation(tz); err != nil || tz == "" || tz == "Local" {
		v.add("timezone", "invalid_value", "nama zona IANA, mis. Asia/Jakarta")
	}
}

// ListOutlets mengembalikan semua outlet (jumlahnya sedikit, tanpa paging).
func (s *Service) ListOutlets(ctx context.Context, p auth.Principal, includeDeleted bool) (api.List[api.Outlet], error) {
	del, err := canSeeDeleted(p, includeDeleted)
	if err != nil {
		return api.List[api.Outlet]{}, err
	}
	rows, err := store.New(s.pool).ListOutlets(ctx, del)
	if err != nil {
		return api.List[api.Outlet]{}, fmt.Errorf("daftar outlet: %w", err)
	}
	out := make([]api.Outlet, len(rows))
	for i, r := range rows {
		out[i] = toOutlet(r)
	}
	return api.List[api.Outlet]{Data: out}, nil
}

// GetOutlet mengembalikan satu outlet.
func (s *Service) GetOutlet(ctx context.Context, id uuid.UUID) (api.Outlet, error) {
	o, err := store.New(s.pool).GetOutlet(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return api.Outlet{}, notFound("Outlet")
	}
	if err != nil {
		return api.Outlet{}, fmt.Errorf("ambil outlet: %w", err)
	}
	return toOutlet(o), nil
}

// CreateOutlet membuat outlet baru.
func (s *Service) CreateOutlet(ctx context.Context, actor auth.Principal, req api.OutletCreateRequest) (api.Outlet, error) {
	var v validator
	code := strings.ToUpper(strings.TrimSpace(req.Code))
	if !outletCodeRe.MatchString(code) {
		v.add("code", "invalid_format", "1-20 huruf besar atau angka (dipakai di nomor nota)")
	}
	name := v.req("name", req.Name, 150)
	tz := "Asia/Jakarta"
	if req.Timezone != nil {
		tz = strings.TrimSpace(*req.Timezone)
	}
	validTimezone(&v, tz)
	p := store.InsertOutletParams{
		Code: code, Name: name, Timezone: tz,
		Address: v.opt("address", req.Address, 0), Phone: v.opt("phone", req.Phone, 50), Npwp: v.opt("npwp", req.Npwp, 50),
		SiaNumber: v.opt("sia_number", req.SiaNumber, 100), ApotekerName: v.opt("apoteker_name", req.ApotekerName, 150),
		SipaNumber: v.opt("sipa_number", req.SipaNumber, 100), ReceiptFooter: v.opt("receipt_footer", req.ReceiptFooter, 0),
	}
	if err := v.err(); err != nil {
		return api.Outlet{}, err
	}
	id, err := newID(req.ID)
	if err != nil {
		return api.Outlet{}, err
	}
	p.ID = id
	var out api.Outlet
	err = store.WithTx(ctx, s.pool, func(q *store.Queries) error {
		o, err := q.InsertOutlet(ctx, p)
		if err != nil {
			return writeErr(err, "Outlet")
		}
		out = toOutlet(o)
		return audit(ctx, q, actor, "outlet_create", "outlet", o.ID, nil, map[string]any{"code": o.Code, "name": o.Name})
	})
	return out, err
}

// UpdateOutlet menerapkan PATCH /outlets/{id}.
func (s *Service) UpdateOutlet(ctx context.Context, actor auth.Principal, id uuid.UUID, req api.OutletPatchRequest) (api.Outlet, error) {
	if err := needUpdatedAt(req.UpdatedAt); err != nil {
		return api.Outlet{}, err
	}
	var out api.Outlet
	err := store.WithTx(ctx, s.pool, func(q *store.Queries) error {
		cur, err := q.GetOutlet(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return notFound("Outlet")
		}
		if err != nil {
			return fmt.Errorf("ambil outlet: %w", err)
		}
		var v validator
		p := store.UpdateOutletParams{
			ID: id, Name: cur.Name, Timezone: cur.Timezone, IsActive: cur.IsActive, UpdatedAt: *req.UpdatedAt,
			Address:       v.patchText("address", req.Address, cur.Address, 0),
			Phone:         v.patchText("phone", req.Phone, cur.Phone, 50),
			Npwp:          v.patchText("npwp", req.Npwp, cur.Npwp, 50),
			SiaNumber:     v.patchText("sia_number", req.SiaNumber, cur.SiaNumber, 100),
			ApotekerName:  v.patchText("apoteker_name", req.ApotekerName, cur.ApotekerName, 150),
			SipaNumber:    v.patchText("sipa_number", req.SipaNumber, cur.SipaNumber, 100),
			ReceiptFooter: v.patchText("receipt_footer", req.ReceiptFooter, cur.ReceiptFooter, 0),
		}
		if req.Name != nil {
			p.Name = v.req("name", *req.Name, 150)
		}
		if req.Timezone != nil {
			p.Timezone = strings.TrimSpace(*req.Timezone)
			validTimezone(&v, p.Timezone)
		}
		if req.IsActive != nil {
			p.IsActive = *req.IsActive
		}
		if err := v.err(); err != nil {
			return err
		}
		o, err := q.UpdateOutlet(ctx, p)
		if errors.Is(err, pgx.ErrNoRows) {
			return staleOrMissing(func() error { _, e := q.GetOutlet(ctx, id); return e }, "Outlet", *req.UpdatedAt, cur.UpdatedAt)
		}
		if err != nil {
			return writeErr(err, "Outlet")
		}
		out = toOutlet(o)
		if o.Timezone != cur.Timezone || o.IsActive != cur.IsActive {
			return audit(ctx, q, actor, "outlet_update", "outlet", o.ID,
				map[string]any{"timezone": cur.Timezone, "is_active": cur.IsActive},
				map[string]any{"timezone": o.Timezone, "is_active": o.IsActive})
		}
		return nil
	})
	return out, err
}

// checkOutletAccess: owner boleh semua outlet; peran lain hanya outlet miliknya (cek di service,
// CLAUDE.md "Keamanan dan peran").
func checkOutletAccess(p auth.Principal, outletID uuid.UUID) error {
	if p.Role == api.RoleOwner || slices.Contains(p.OutletIDs, outletID) {
		return nil
	}
	return apperr.New(api.CodeOutletForbidden, "Anda tidak terdaftar di outlet itu")
}
