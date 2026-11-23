package master

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"glorypos/server/internal/apperr"
	"glorypos/server/internal/auth"
	"glorypos/server/internal/store"
	"glorypos/shared/api"
)

// RefResources adalah path data referensi yang dilayani (untuk pemasangan rute).
var RefResources = []string{"units", "item-groups", "item-categories", "brands", "expense-categories"}

func (s *Service) refOps(res string) (refOps, error) {
	ops, ok := refTables[res]
	if !ok {
		return refOps{}, fmt.Errorf("resource referensi tidak dikenal: %q", res)
	}
	return ops, nil
}

// ListRefs: daftar data referensi, urut nama, paging keyset.
func (s *Service) ListRefs(ctx context.Context, p auth.Principal, res string, lp ListParams) (api.List[api.Ref], error) {
	ops, err := s.refOps(res)
	if err != nil {
		return api.List[api.Ref]{}, err
	}
	del, err := canSeeDeleted(p, lp.IncludeDeleted)
	if err != nil {
		return api.List[api.Ref]{}, err
	}
	pg, err := newPage(lp)
	if err != nil {
		return api.List[api.Ref]{}, err
	}
	rows, err := ops.list(ctx, store.New(s.pool), refListArgs{
		includeDeleted: del, q: pg.q, afterName: pg.afterName, afterID: pg.afterID, limit: int32(pg.limit + 1),
	})
	if err != nil {
		return api.List[api.Ref]{}, fmt.Errorf("daftar %s: %w", ops.label, err)
	}
	rows, next := trim(rows, pg.limit, func(r api.Ref) (string, uuid.UUID) { return r.Name, r.ID })
	return api.List[api.Ref]{Data: rows, NextCursor: next}, nil
}

// GetRef: satu baris data referensi.
func (s *Service) GetRef(ctx context.Context, res string, id uuid.UUID) (api.Ref, error) {
	ops, err := s.refOps(res)
	if err != nil {
		return api.Ref{}, err
	}
	r, err := ops.get(ctx, store.New(s.pool), id)
	if errors.Is(err, pgx.ErrNoRows) {
		return api.Ref{}, notFound(ops.label)
	}
	if err != nil {
		return api.Ref{}, fmt.Errorf("ambil %s: %w", ops.label, err)
	}
	return r, nil
}

// CreateRef membuat baris baru. Id yang sudah dipakai = 409 conflict (field id).
func (s *Service) CreateRef(ctx context.Context, res string, req api.RefCreateRequest) (api.Ref, error) {
	ops, err := s.refOps(res)
	if err != nil {
		return api.Ref{}, err
	}
	var v validator
	name := v.req("name", req.Name, ops.maxName)
	desc := v.opt("description", req.Description, 0)
	if !ops.desc && req.Description != nil {
		v.add("description", "not_supported", "")
	}
	if err := v.err(); err != nil {
		return api.Ref{}, err
	}
	id, err := newID(req.ID)
	if err != nil {
		return api.Ref{}, err
	}
	r, err := ops.insert(ctx, store.New(s.pool), id, name, desc)
	if err != nil {
		return api.Ref{}, writeErr(err, ops.label)
	}
	return r, nil
}

// UpdateRef menerapkan PATCH.
func (s *Service) UpdateRef(ctx context.Context, res string, id uuid.UUID, req api.RefPatchRequest) (api.Ref, error) {
	ops, err := s.refOps(res)
	if err != nil {
		return api.Ref{}, err
	}
	if err := needUpdatedAt(req.UpdatedAt); err != nil {
		return api.Ref{}, err
	}
	q := store.New(s.pool)
	cur, err := ops.get(ctx, q, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return api.Ref{}, notFound(ops.label)
	}
	if err != nil {
		return api.Ref{}, fmt.Errorf("ambil %s: %w", ops.label, err)
	}
	var v validator
	name := cur.Name
	if req.Name != nil {
		name = v.req("name", *req.Name, ops.maxName)
	}
	desc := pgtype.Text{}
	if cur.Description != nil {
		desc = pgtype.Text{String: *cur.Description, Valid: true}
	}
	desc = v.patchText("description", req.Description, desc, 0)
	if !ops.desc && req.Description.Set {
		v.add("description", "not_supported", "")
	}
	if err := v.err(); err != nil {
		return api.Ref{}, err
	}
	r, err := ops.update(ctx, q, id, name, desc, *req.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return api.Ref{}, staleOrMissing(func() error { _, e := ops.get(ctx, q, id); return e }, ops.label, *req.UpdatedAt, cur.UpdatedAt)
	}
	if err != nil {
		return api.Ref{}, writeErr(err, ops.label)
	}
	return r, nil
}

// DeleteRef: soft delete. Ditolak (422 in_use) selagi masih dipakai barang aktif.
func (s *Service) DeleteRef(ctx context.Context, res string, id uuid.UUID) error {
	ops, err := s.refOps(res)
	if err != nil {
		return err
	}
	return store.WithTx(ctx, s.pool, func(q *store.Queries) error {
		if _, err := ops.get(ctx, q, id); errors.Is(err, pgx.ErrNoRows) {
			return notFound(ops.label)
		} else if err != nil {
			return fmt.Errorf("ambil %s: %w", ops.label, err)
		}
		used, err := ops.inUse(ctx, q, id)
		if err != nil {
			return fmt.Errorf("cek pemakaian %s: %w", ops.label, err)
		}
		if used {
			return apperr.BusinessRule("in_use", ops.label+" masih dipakai, tidak bisa dihapus")
		}
		if _, err := ops.del(ctx, q, id); err != nil {
			return fmt.Errorf("hapus %s: %w", ops.label, err)
		}
		return nil
	})
}
