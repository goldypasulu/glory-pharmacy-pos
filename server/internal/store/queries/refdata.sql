-- DIHASILKAN dari templat (lihat riwayat commit task 1.3); edit langsung bila perlu.
-- Data referensi: units, item_groups, item_categories, brands, expense_categories.

-- name: ListUnits :many
SELECT * FROM units
WHERE (sqlc.arg(include_deleted)::boolean OR deleted_at IS NULL)
  AND (sqlc.narg(q)::text IS NULL OR name ILIKE sqlc.narg(q)::text)
  AND (sqlc.narg(after_name)::text IS NULL OR (name, id) > (sqlc.narg(after_name)::text, sqlc.narg(after_id)::uuid))
ORDER BY name, id
LIMIT sqlc.arg(row_limit);

-- name: GetUnit :one
SELECT * FROM units WHERE id = $1 AND deleted_at IS NULL;

-- name: InsertUnit :one
INSERT INTO units (id, name) VALUES ($1, $2) RETURNING *;

-- name: UpdateUnit :one
UPDATE units SET name = $2
WHERE id = $1 AND updated_at = $3 AND deleted_at IS NULL
RETURNING *;

-- name: SoftDeleteUnit :execrows
UPDATE units SET deleted_at = now() WHERE id = $1 AND deleted_at IS NULL;

-- name: UnitInUse :one
SELECT EXISTS (SELECT 1 FROM items WHERE base_unit_id = $1 AND deleted_at IS NULL)
    OR EXISTS (SELECT 1 FROM item_units WHERE unit_id = $1 AND deleted_at IS NULL)
    OR EXISTS (SELECT 1 FROM item_prices WHERE unit_id = $1 AND deleted_at IS NULL) AS in_use;

-- name: ListItemGroups :many
SELECT * FROM item_groups
WHERE (sqlc.arg(include_deleted)::boolean OR deleted_at IS NULL)
  AND (sqlc.narg(q)::text IS NULL OR name ILIKE sqlc.narg(q)::text)
  AND (sqlc.narg(after_name)::text IS NULL OR (name, id) > (sqlc.narg(after_name)::text, sqlc.narg(after_id)::uuid))
ORDER BY name, id
LIMIT sqlc.arg(row_limit);

-- name: GetItemGroup :one
SELECT * FROM item_groups WHERE id = $1 AND deleted_at IS NULL;

-- name: InsertItemGroup :one
INSERT INTO item_groups (id, name, description) VALUES ($1, $2, $3) RETURNING *;

-- name: UpdateItemGroup :one
UPDATE item_groups SET name = $2, description = $3
WHERE id = $1 AND updated_at = $4 AND deleted_at IS NULL
RETURNING *;

-- name: SoftDeleteItemGroup :execrows
UPDATE item_groups SET deleted_at = now() WHERE id = $1 AND deleted_at IS NULL;

-- name: ItemGroupInUse :one
SELECT EXISTS (SELECT 1 FROM items WHERE group_id = $1 AND deleted_at IS NULL) AS in_use;

-- name: ListItemCategorys :many
SELECT * FROM item_categories
WHERE (sqlc.arg(include_deleted)::boolean OR deleted_at IS NULL)
  AND (sqlc.narg(q)::text IS NULL OR name ILIKE sqlc.narg(q)::text)
  AND (sqlc.narg(after_name)::text IS NULL OR (name, id) > (sqlc.narg(after_name)::text, sqlc.narg(after_id)::uuid))
ORDER BY name, id
LIMIT sqlc.arg(row_limit);

-- name: GetItemCategory :one
SELECT * FROM item_categories WHERE id = $1 AND deleted_at IS NULL;

-- name: InsertItemCategory :one
INSERT INTO item_categories (id, name, description) VALUES ($1, $2, $3) RETURNING *;

-- name: UpdateItemCategory :one
UPDATE item_categories SET name = $2, description = $3
WHERE id = $1 AND updated_at = $4 AND deleted_at IS NULL
RETURNING *;

-- name: SoftDeleteItemCategory :execrows
UPDATE item_categories SET deleted_at = now() WHERE id = $1 AND deleted_at IS NULL;

-- name: ItemCategoryInUse :one
SELECT EXISTS (SELECT 1 FROM items WHERE category_id = $1 AND deleted_at IS NULL) AS in_use;

-- name: ListBrands :many
SELECT * FROM brands
WHERE (sqlc.arg(include_deleted)::boolean OR deleted_at IS NULL)
  AND (sqlc.narg(q)::text IS NULL OR name ILIKE sqlc.narg(q)::text)
  AND (sqlc.narg(after_name)::text IS NULL OR (name, id) > (sqlc.narg(after_name)::text, sqlc.narg(after_id)::uuid))
ORDER BY name, id
LIMIT sqlc.arg(row_limit);

-- name: GetBrand :one
SELECT * FROM brands WHERE id = $1 AND deleted_at IS NULL;

-- name: InsertBrand :one
INSERT INTO brands (id, name, description) VALUES ($1, $2, $3) RETURNING *;

-- name: UpdateBrand :one
UPDATE brands SET name = $2, description = $3
WHERE id = $1 AND updated_at = $4 AND deleted_at IS NULL
RETURNING *;

-- name: SoftDeleteBrand :execrows
UPDATE brands SET deleted_at = now() WHERE id = $1 AND deleted_at IS NULL;

-- name: BrandInUse :one
SELECT EXISTS (SELECT 1 FROM items WHERE brand_id = $1 AND deleted_at IS NULL) AS in_use;

-- name: ListExpenseCategorys :many
SELECT * FROM expense_categories
WHERE (sqlc.arg(include_deleted)::boolean OR deleted_at IS NULL)
  AND (sqlc.narg(q)::text IS NULL OR name ILIKE sqlc.narg(q)::text)
  AND (sqlc.narg(after_name)::text IS NULL OR (name, id) > (sqlc.narg(after_name)::text, sqlc.narg(after_id)::uuid))
ORDER BY name, id
LIMIT sqlc.arg(row_limit);

-- name: GetExpenseCategory :one
SELECT * FROM expense_categories WHERE id = $1 AND deleted_at IS NULL;

-- name: InsertExpenseCategory :one
INSERT INTO expense_categories (id, name) VALUES ($1, $2) RETURNING *;

-- name: UpdateExpenseCategory :one
UPDATE expense_categories SET name = $2
WHERE id = $1 AND updated_at = $3 AND deleted_at IS NULL
RETURNING *;

-- name: SoftDeleteExpenseCategory :execrows
UPDATE expense_categories SET deleted_at = now() WHERE id = $1 AND deleted_at IS NULL;

-- name: ExpenseCategoryInUse :one
SELECT EXISTS (SELECT 1 FROM expenses WHERE category_id = $1) AS in_use;
