package master

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/shopspring/decimal"

	"glorypos/server/internal/apperr"
	"glorypos/server/internal/auth"
	"glorypos/server/internal/store"
	"glorypos/shared/api"
)

func toPartner(p store.Partner) api.Partner {
	return api.Partner{
		ID: p.ID, Code: p.Code, Type: string(p.Type), Name: p.Name, Address: strPtr(p.Address), City: strPtr(p.City),
		Province: strPtr(p.Province), Phone: strPtr(p.Phone), Email: strPtr(p.Email), ContactPerson: strPtr(p.ContactPerson),
		Npwp: strPtr(p.Npwp), BankName: strPtr(p.BankName), BankAccountName: strPtr(p.BankAccountName),
		PaymentTermDays: p.PaymentTermDays, CreditLimit: api.Money{Decimal: p.CreditLimit}, Notes: strPtr(p.Notes),
		IsDefaultWalkin: p.IsDefaultWalkin, IsActive: p.IsActive, LegacyRef: strPtr(p.LegacyRef),
		CreatedAt: p.CreatedAt.UTC(), UpdatedAt: p.UpdatedAt.UTC(), DeletedAt: utc(p.DeletedAt),
	}
}

// PartnerListParams adalah parameter GET /partners.
type PartnerListParams struct {
	ListParams
	Type     string // "" = semua
	IsActive *bool
}

// ListPartners: daftar partner urut nama. q mencari kode, nama, dan telepon.
func (s *Service) ListPartners(ctx context.Context, actor auth.Principal, lp PartnerListParams) (api.List[api.Partner], error) {
	var v validator
	if lp.Type != "" {
		v.oneOf("type", lp.Type, api.PartnerTypes)
	}
	if err := v.err(); err != nil {
		return api.List[api.Partner]{}, err
	}
	del, err := canSeeDeleted(actor, lp.IncludeDeleted)
	if err != nil {
		return api.List[api.Partner]{}, err
	}
	pg, err := newPage(lp.ListParams)
	if err != nil {
		return api.List[api.Partner]{}, err
	}
	arg := store.ListPartnersParams{
		IncludeDeleted: del, Q: pg.q, AfterName: pg.afterName, AfterID: pg.afterID, RowLimit: int32(pg.limit + 1),
	}
	if lp.Type != "" {
		arg.Type = store.NullPartnerType{PartnerType: store.PartnerType(lp.Type), Valid: true}
	}
	if lp.IsActive != nil {
		arg.IsActive = pgtype.Bool{Bool: *lp.IsActive, Valid: true}
	}
	rows, err := store.New(s.pool).ListPartners(ctx, arg)
	if err != nil {
		return api.List[api.Partner]{}, fmt.Errorf("daftar partner: %w", err)
	}
	out := make([]api.Partner, len(rows))
	for i, r := range rows {
		out[i] = toPartner(r)
	}
	out, next := trim(out, pg.limit, func(p api.Partner) (string, uuid.UUID) { return p.Name, p.ID })
	return api.List[api.Partner]{Data: out, NextCursor: next}, nil
}

// GetPartner mengembalikan satu partner.
func (s *Service) GetPartner(ctx context.Context, id uuid.UUID) (api.Partner, error) {
	p, err := store.New(s.pool).GetPartner(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return api.Partner{}, notFound("Partner")
	}
	if err != nil {
		return api.Partner{}, fmt.Errorf("ambil partner: %w", err)
	}
	return toPartner(p), nil
}

func (v *validator) money(field string, m api.Money) {
	if m.IsNegative() {
		v.add(field, "negative", ">= 0")
	}
}

// CreatePartner membuat partner baru.
func (s *Service) CreatePartner(ctx context.Context, actor auth.Principal, req api.PartnerCreateRequest) (api.Partner, error) {
	var v validator
	p := store.InsertPartnerParams{
		Code: v.req("code", req.Code, 50), Name: v.req("name", req.Name, 200),
		Type:    store.PartnerType(req.Type),
		Address: v.opt("address", req.Address, 0), City: v.opt("city", req.City, 100), Province: v.opt("province", req.Province, 100),
		Phone: v.opt("phone", req.Phone, 50), Email: v.opt("email", req.Email, 150),
		ContactPerson: v.opt("contact_person", req.ContactPerson, 150), Npwp: v.opt("npwp", req.Npwp, 50),
		BankName: v.opt("bank_name", req.BankName, 100), BankAccountName: v.opt("bank_account_name", req.BankAccountName, 150),
		Notes: v.opt("notes", req.Notes, 0), CreditLimit: decimal.Zero,
	}
	v.oneOf("type", req.Type, api.PartnerTypes)
	if req.PaymentTermDays != nil {
		if *req.PaymentTermDays < 0 {
			v.add("payment_term_days", "negative", ">= 0")
		}
		p.PaymentTermDays = *req.PaymentTermDays
	}
	if req.CreditLimit != nil {
		v.money("credit_limit", *req.CreditLimit)
		p.CreditLimit = req.CreditLimit.Decimal
	}
	if err := v.err(); err != nil {
		return api.Partner{}, err
	}
	id, err := newID(req.ID)
	if err != nil {
		return api.Partner{}, err
	}
	p.ID = id
	row, err := store.New(s.pool).InsertPartner(ctx, p)
	if err != nil {
		return api.Partner{}, writeErr(err, "Partner")
	}
	return toPartner(row), nil
}

// UpdatePartner menerapkan PATCH /partners/{id}. Tipe partner dan flag pelanggan UMUM tidak bisa diubah.
func (s *Service) UpdatePartner(ctx context.Context, id uuid.UUID, req api.PartnerPatchRequest) (api.Partner, error) {
	if err := needUpdatedAt(req.UpdatedAt); err != nil {
		return api.Partner{}, err
	}
	q := store.New(s.pool)
	cur, err := q.GetPartner(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return api.Partner{}, notFound("Partner")
	}
	if err != nil {
		return api.Partner{}, fmt.Errorf("ambil partner: %w", err)
	}
	var v validator
	p := store.UpdatePartnerParams{
		ID: id, Code: cur.Code, Name: cur.Name, PaymentTermDays: cur.PaymentTermDays, CreditLimit: cur.CreditLimit,
		IsActive: cur.IsActive, UpdatedAt: *req.UpdatedAt,
		Address:         v.patchText("address", req.Address, cur.Address, 0),
		City:            v.patchText("city", req.City, cur.City, 100),
		Province:        v.patchText("province", req.Province, cur.Province, 100),
		Phone:           v.patchText("phone", req.Phone, cur.Phone, 50),
		Email:           v.patchText("email", req.Email, cur.Email, 150),
		ContactPerson:   v.patchText("contact_person", req.ContactPerson, cur.ContactPerson, 150),
		Npwp:            v.patchText("npwp", req.Npwp, cur.Npwp, 50),
		BankName:        v.patchText("bank_name", req.BankName, cur.BankName, 100),
		BankAccountName: v.patchText("bank_account_name", req.BankAccountName, cur.BankAccountName, 150),
		Notes:           v.patchText("notes", req.Notes, cur.Notes, 0),
	}
	if req.Code != nil {
		p.Code = v.req("code", *req.Code, 50)
	}
	if req.Name != nil {
		p.Name = v.req("name", *req.Name, 200)
	}
	if req.PaymentTermDays != nil {
		if *req.PaymentTermDays < 0 {
			v.add("payment_term_days", "negative", ">= 0")
		}
		p.PaymentTermDays = *req.PaymentTermDays
	}
	if req.CreditLimit != nil {
		v.money("credit_limit", *req.CreditLimit)
		p.CreditLimit = req.CreditLimit.Decimal
	}
	if req.IsActive != nil {
		p.IsActive = *req.IsActive
	}
	if err := v.err(); err != nil {
		return api.Partner{}, err
	}
	if cur.IsDefaultWalkin && !p.IsActive {
		return api.Partner{}, apperr.BusinessRule("default_walkin", "Pelanggan UMUM tidak boleh dinonaktifkan")
	}
	row, err := q.UpdatePartner(ctx, p)
	if errors.Is(err, pgx.ErrNoRows) {
		return api.Partner{}, staleOrMissing(func() error { _, e := q.GetPartner(ctx, id); return e }, "Partner", *req.UpdatedAt, cur.UpdatedAt)
	}
	if err != nil {
		return api.Partner{}, writeErr(err, "Partner")
	}
	return toPartner(row), nil
}

// DeletePartner: soft delete. Ditolak untuk pelanggan UMUM dan supplier yang masih jadi supplier utama barang aktif.
func (s *Service) DeletePartner(ctx context.Context, id uuid.UUID) error {
	return store.WithTx(ctx, s.pool, func(q *store.Queries) error {
		cur, err := q.GetPartner(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return notFound("Partner")
		}
		if err != nil {
			return fmt.Errorf("ambil partner: %w", err)
		}
		if cur.IsDefaultWalkin {
			return apperr.BusinessRule("default_walkin", "Pelanggan UMUM tidak boleh dihapus")
		}
		used, err := q.PartnerInUse(ctx, uuid.NullUUID{UUID: id, Valid: true})
		if err != nil {
			return fmt.Errorf("cek pemakaian partner: %w", err)
		}
		if used {
			return apperr.BusinessRule("in_use", "Partner masih jadi supplier utama barang, tidak bisa dihapus")
		}
		if _, err := q.SoftDeletePartner(ctx, id); err != nil {
			return fmt.Errorf("hapus partner: %w", err)
		}
		return nil
	})
}
