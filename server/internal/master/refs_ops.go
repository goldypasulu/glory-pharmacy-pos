package master

// Operasi data referensi per tabel. Lima tabel ini bentuknya sama (id, name, [description],
// timestamp), jadi kode di bawah satu templat yang diulang; logikanya ada di refs.go.

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"glorypos/server/internal/store"
	"glorypos/shared/api"
)

type refListArgs struct {
	includeDeleted bool
	q, afterName   pgtype.Text
	afterID        uuid.NullUUID
	limit          int32
}

type refOps struct {
	label   string
	desc    bool // tabel punya kolom description
	maxName int
	list    func(ctx context.Context, q *store.Queries, a refListArgs) ([]api.Ref, error)
	get     func(ctx context.Context, q *store.Queries, id uuid.UUID) (api.Ref, error)
	insert  func(ctx context.Context, q *store.Queries, id uuid.UUID, name string, desc pgtype.Text) (api.Ref, error)
	update  func(ctx context.Context, q *store.Queries, id uuid.UUID, name string, desc pgtype.Text, at time.Time) (api.Ref, error)
	del     func(ctx context.Context, q *store.Queries, id uuid.UUID) (int64, error)
	inUse   func(ctx context.Context, q *store.Queries, id uuid.UUID) (bool, error)
}

func refOf(id uuid.UUID, name string, desc pgtype.Text, created, updated time.Time, deleted *time.Time) api.Ref {
	return api.Ref{ID: id, Name: name, Description: strPtr(desc), CreatedAt: created.UTC(), UpdatedAt: updated.UTC(), DeletedAt: utc(deleted)}
}

var refTables = map[string]refOps{
	"units": {
		label: "Satuan", desc: false, maxName: 50,
		list: func(ctx context.Context, q *store.Queries, a refListArgs) ([]api.Ref, error) {
			rows, err := q.ListUnits(ctx, store.ListUnitsParams{IncludeDeleted: a.includeDeleted, Q: a.q, AfterName: a.afterName, AfterID: a.afterID, RowLimit: a.limit})
			if err != nil {
				return nil, err
			}
			out := make([]api.Ref, len(rows))
			for i, r := range rows {
				out[i] = refOf(r.ID, r.Name, pgtype.Text{}, r.CreatedAt, r.UpdatedAt, r.DeletedAt)
			}
			return out, nil
		},
		get: func(ctx context.Context, q *store.Queries, id uuid.UUID) (api.Ref, error) {
			r, err := q.GetUnit(ctx, id)
			return refOf(r.ID, r.Name, pgtype.Text{}, r.CreatedAt, r.UpdatedAt, r.DeletedAt), err
		},
		insert: func(ctx context.Context, q *store.Queries, id uuid.UUID, name string, _ pgtype.Text) (api.Ref, error) {
			r, err := q.InsertUnit(ctx, store.InsertUnitParams{ID: id, Name: name})
			return refOf(r.ID, r.Name, pgtype.Text{}, r.CreatedAt, r.UpdatedAt, r.DeletedAt), err
		},
		update: func(ctx context.Context, q *store.Queries, id uuid.UUID, name string, _ pgtype.Text, at time.Time) (api.Ref, error) {
			r, err := q.UpdateUnit(ctx, store.UpdateUnitParams{ID: id, Name: name, UpdatedAt: at})
			return refOf(r.ID, r.Name, pgtype.Text{}, r.CreatedAt, r.UpdatedAt, r.DeletedAt), err
		},
		del: func(ctx context.Context, q *store.Queries, id uuid.UUID) (int64, error) {
			return q.SoftDeleteUnit(ctx, id)
		},
		inUse: func(ctx context.Context, q *store.Queries, id uuid.UUID) (bool, error) {
			v, err := q.UnitInUse(ctx, id)
			return v.Bool, err
		},
	},
	"item-groups": {
		label: "Grup barang", desc: true, maxName: 100,
		list: func(ctx context.Context, q *store.Queries, a refListArgs) ([]api.Ref, error) {
			rows, err := q.ListItemGroups(ctx, store.ListItemGroupsParams{IncludeDeleted: a.includeDeleted, Q: a.q, AfterName: a.afterName, AfterID: a.afterID, RowLimit: a.limit})
			if err != nil {
				return nil, err
			}
			out := make([]api.Ref, len(rows))
			for i, r := range rows {
				out[i] = refOf(r.ID, r.Name, r.Description, r.CreatedAt, r.UpdatedAt, r.DeletedAt)
			}
			return out, nil
		},
		get: func(ctx context.Context, q *store.Queries, id uuid.UUID) (api.Ref, error) {
			r, err := q.GetItemGroup(ctx, id)
			return refOf(r.ID, r.Name, r.Description, r.CreatedAt, r.UpdatedAt, r.DeletedAt), err
		},
		insert: func(ctx context.Context, q *store.Queries, id uuid.UUID, name string, desc pgtype.Text) (api.Ref, error) {
			r, err := q.InsertItemGroup(ctx, store.InsertItemGroupParams{ID: id, Name: name, Description: desc})
			return refOf(r.ID, r.Name, r.Description, r.CreatedAt, r.UpdatedAt, r.DeletedAt), err
		},
		update: func(ctx context.Context, q *store.Queries, id uuid.UUID, name string, desc pgtype.Text, at time.Time) (api.Ref, error) {
			r, err := q.UpdateItemGroup(ctx, store.UpdateItemGroupParams{ID: id, Name: name, Description: desc, UpdatedAt: at})
			return refOf(r.ID, r.Name, r.Description, r.CreatedAt, r.UpdatedAt, r.DeletedAt), err
		},
		del: func(ctx context.Context, q *store.Queries, id uuid.UUID) (int64, error) {
			return q.SoftDeleteItemGroup(ctx, id)
		},
		inUse: func(ctx context.Context, q *store.Queries, id uuid.UUID) (bool, error) {
			return q.ItemGroupInUse(ctx, uuid.NullUUID{UUID: id, Valid: true})
		},
	},
	"item-categories": {
		label: "Kategori barang", desc: true, maxName: 100,
		list: func(ctx context.Context, q *store.Queries, a refListArgs) ([]api.Ref, error) {
			rows, err := q.ListItemCategorys(ctx, store.ListItemCategorysParams{IncludeDeleted: a.includeDeleted, Q: a.q, AfterName: a.afterName, AfterID: a.afterID, RowLimit: a.limit})
			if err != nil {
				return nil, err
			}
			out := make([]api.Ref, len(rows))
			for i, r := range rows {
				out[i] = refOf(r.ID, r.Name, r.Description, r.CreatedAt, r.UpdatedAt, r.DeletedAt)
			}
			return out, nil
		},
		get: func(ctx context.Context, q *store.Queries, id uuid.UUID) (api.Ref, error) {
			r, err := q.GetItemCategory(ctx, id)
			return refOf(r.ID, r.Name, r.Description, r.CreatedAt, r.UpdatedAt, r.DeletedAt), err
		},
		insert: func(ctx context.Context, q *store.Queries, id uuid.UUID, name string, desc pgtype.Text) (api.Ref, error) {
			r, err := q.InsertItemCategory(ctx, store.InsertItemCategoryParams{ID: id, Name: name, Description: desc})
			return refOf(r.ID, r.Name, r.Description, r.CreatedAt, r.UpdatedAt, r.DeletedAt), err
		},
		update: func(ctx context.Context, q *store.Queries, id uuid.UUID, name string, desc pgtype.Text, at time.Time) (api.Ref, error) {
			r, err := q.UpdateItemCategory(ctx, store.UpdateItemCategoryParams{ID: id, Name: name, Description: desc, UpdatedAt: at})
			return refOf(r.ID, r.Name, r.Description, r.CreatedAt, r.UpdatedAt, r.DeletedAt), err
		},
		del: func(ctx context.Context, q *store.Queries, id uuid.UUID) (int64, error) {
			return q.SoftDeleteItemCategory(ctx, id)
		},
		inUse: func(ctx context.Context, q *store.Queries, id uuid.UUID) (bool, error) {
			return q.ItemCategoryInUse(ctx, uuid.NullUUID{UUID: id, Valid: true})
		},
	},
	"brands": {
		label: "Merek", desc: true, maxName: 100,
		list: func(ctx context.Context, q *store.Queries, a refListArgs) ([]api.Ref, error) {
			rows, err := q.ListBrands(ctx, store.ListBrandsParams{IncludeDeleted: a.includeDeleted, Q: a.q, AfterName: a.afterName, AfterID: a.afterID, RowLimit: a.limit})
			if err != nil {
				return nil, err
			}
			out := make([]api.Ref, len(rows))
			for i, r := range rows {
				out[i] = refOf(r.ID, r.Name, r.Description, r.CreatedAt, r.UpdatedAt, r.DeletedAt)
			}
			return out, nil
		},
		get: func(ctx context.Context, q *store.Queries, id uuid.UUID) (api.Ref, error) {
			r, err := q.GetBrand(ctx, id)
			return refOf(r.ID, r.Name, r.Description, r.CreatedAt, r.UpdatedAt, r.DeletedAt), err
		},
		insert: func(ctx context.Context, q *store.Queries, id uuid.UUID, name string, desc pgtype.Text) (api.Ref, error) {
			r, err := q.InsertBrand(ctx, store.InsertBrandParams{ID: id, Name: name, Description: desc})
			return refOf(r.ID, r.Name, r.Description, r.CreatedAt, r.UpdatedAt, r.DeletedAt), err
		},
		update: func(ctx context.Context, q *store.Queries, id uuid.UUID, name string, desc pgtype.Text, at time.Time) (api.Ref, error) {
			r, err := q.UpdateBrand(ctx, store.UpdateBrandParams{ID: id, Name: name, Description: desc, UpdatedAt: at})
			return refOf(r.ID, r.Name, r.Description, r.CreatedAt, r.UpdatedAt, r.DeletedAt), err
		},
		del: func(ctx context.Context, q *store.Queries, id uuid.UUID) (int64, error) {
			return q.SoftDeleteBrand(ctx, id)
		},
		inUse: func(ctx context.Context, q *store.Queries, id uuid.UUID) (bool, error) {
			return q.BrandInUse(ctx, uuid.NullUUID{UUID: id, Valid: true})
		},
	},
	"expense-categories": {
		label: "Kategori biaya", desc: false, maxName: 100,
		list: func(ctx context.Context, q *store.Queries, a refListArgs) ([]api.Ref, error) {
			rows, err := q.ListExpenseCategorys(ctx, store.ListExpenseCategorysParams{IncludeDeleted: a.includeDeleted, Q: a.q, AfterName: a.afterName, AfterID: a.afterID, RowLimit: a.limit})
			if err != nil {
				return nil, err
			}
			out := make([]api.Ref, len(rows))
			for i, r := range rows {
				out[i] = refOf(r.ID, r.Name, pgtype.Text{}, r.CreatedAt, r.UpdatedAt, r.DeletedAt)
			}
			return out, nil
		},
		get: func(ctx context.Context, q *store.Queries, id uuid.UUID) (api.Ref, error) {
			r, err := q.GetExpenseCategory(ctx, id)
			return refOf(r.ID, r.Name, pgtype.Text{}, r.CreatedAt, r.UpdatedAt, r.DeletedAt), err
		},
		insert: func(ctx context.Context, q *store.Queries, id uuid.UUID, name string, _ pgtype.Text) (api.Ref, error) {
			r, err := q.InsertExpenseCategory(ctx, store.InsertExpenseCategoryParams{ID: id, Name: name})
			return refOf(r.ID, r.Name, pgtype.Text{}, r.CreatedAt, r.UpdatedAt, r.DeletedAt), err
		},
		update: func(ctx context.Context, q *store.Queries, id uuid.UUID, name string, _ pgtype.Text, at time.Time) (api.Ref, error) {
			r, err := q.UpdateExpenseCategory(ctx, store.UpdateExpenseCategoryParams{ID: id, Name: name, UpdatedAt: at})
			return refOf(r.ID, r.Name, pgtype.Text{}, r.CreatedAt, r.UpdatedAt, r.DeletedAt), err
		},
		del: func(ctx context.Context, q *store.Queries, id uuid.UUID) (int64, error) {
			return q.SoftDeleteExpenseCategory(ctx, id)
		},
		inUse: func(ctx context.Context, q *store.Queries, id uuid.UUID) (bool, error) {
			return q.ExpenseCategoryInUse(ctx, id)
		},
	},
}
