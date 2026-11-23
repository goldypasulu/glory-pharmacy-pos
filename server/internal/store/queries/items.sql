-- name: ListItems :many
SELECT * FROM items i
WHERE (sqlc.arg(include_deleted)::boolean OR i.deleted_at IS NULL)
  AND (sqlc.narg(is_active)::boolean IS NULL OR i.is_active = sqlc.narg(is_active)::boolean)
  AND (sqlc.narg(group_id)::uuid IS NULL OR i.group_id = sqlc.narg(group_id)::uuid)
  AND (sqlc.narg(category_id)::uuid IS NULL OR i.category_id = sqlc.narg(category_id)::uuid)
  AND (sqlc.narg(q)::text IS NULL
       OR i.code ILIKE sqlc.narg(q)::text OR i.name ILIKE sqlc.narg(q)::text
       OR i.generic_name ILIKE sqlc.narg(q)::text
       OR EXISTS (SELECT 1 FROM item_units u
                  WHERE u.item_id = i.id AND u.deleted_at IS NULL AND u.barcode ILIKE sqlc.narg(q)::text))
  AND (sqlc.narg(after_name)::text IS NULL OR (i.name, i.id) > (sqlc.narg(after_name)::text, sqlc.narg(after_id)::uuid))
ORDER BY i.name, i.id
LIMIT sqlc.arg(row_limit);

-- name: GetItem :one
SELECT * FROM items WHERE id = $1 AND deleted_at IS NULL;

-- name: GetItemForUpdate :one
SELECT * FROM items WHERE id = $1 AND deleted_at IS NULL FOR UPDATE;

-- name: GetItemByBarcode :one
SELECT i.* FROM items i
JOIN item_units u ON u.item_id = i.id AND u.deleted_at IS NULL
WHERE u.barcode = $1 AND i.deleted_at IS NULL;

-- name: InsertItem :one
INSERT INTO items (id, code, name, generic_name, kind, drug_class, requires_prescription, group_id, category_id,
                   brand_id, base_unit_id, default_supplier_id, min_stock, rack, is_consignment, is_sellable,
                   tax_included, notes)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18)
RETURNING *;

-- name: UpdateItem :one
UPDATE items
SET code = $2, name = $3, generic_name = $4, drug_class = $5, requires_prescription = $6, group_id = $7,
    category_id = $8, brand_id = $9, default_supplier_id = $10, min_stock = $11, rack = $12,
    is_consignment = $13, is_sellable = $14, tax_included = $15, notes = $16, is_active = $17
WHERE id = $1 AND updated_at = $18 AND deleted_at IS NULL
RETURNING *;

-- name: SoftDeleteItem :execrows
UPDATE items SET deleted_at = now() WHERE id = $1 AND deleted_at IS NULL;

-- name: ItemHasStock :one
SELECT EXISTS (SELECT 1 FROM stock_batches WHERE item_id = $1 AND qty_remaining > 0) AS has_stock;

-- name: ItemIsComponent :one
SELECT EXISTS (SELECT 1 FROM item_components c JOIN items p ON p.id = c.item_id AND p.deleted_at IS NULL
               WHERE c.component_id = $1 AND c.deleted_at IS NULL) AS used;

-- name: CountItemsByIDs :one
SELECT count(*) FROM items WHERE id = ANY(sqlc.arg(ids)::uuid[]) AND deleted_at IS NULL;

-- name: ListComponentItems :many
SELECT id, kind FROM items WHERE id = ANY(sqlc.arg(ids)::uuid[]) AND deleted_at IS NULL;

-- Satuan ---------------------------------------------------------------------

-- name: ListItemUnits :many
SELECT * FROM item_units WHERE item_id = $1 AND deleted_at IS NULL ORDER BY is_base DESC, conversion, id;

-- name: ListItemUnitsForItems :many
SELECT * FROM item_units WHERE item_id = ANY(sqlc.arg(item_ids)::uuid[]) AND deleted_at IS NULL
ORDER BY item_id, is_base DESC, conversion, id;

-- name: InsertItemUnit :exec
INSERT INTO item_units (id, item_id, unit_id, conversion, is_base, barcode)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: UpdateItemUnit :exec
UPDATE item_units SET conversion = $2, is_base = $3, barcode = $4 WHERE id = $1;

-- name: SoftDeleteItemUnit :exec
UPDATE item_units SET deleted_at = now() WHERE id = $1 AND deleted_at IS NULL;

-- name: SoftDeleteItemUnitsByItem :exec
UPDATE item_units SET deleted_at = now() WHERE item_id = $1 AND deleted_at IS NULL;

-- Harga ----------------------------------------------------------------------

-- name: ListItemPrices :many
SELECT * FROM item_prices WHERE item_id = $1 AND deleted_at IS NULL
ORDER BY unit_id, outlet_id NULLS FIRST, price_level, min_qty, id;

-- name: InsertItemPrice :exec
INSERT INTO item_prices (id, item_id, unit_id, outlet_id, price_level, min_qty, price)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: UpdateItemPrice :exec
UPDATE item_prices SET price = $2 WHERE id = $1;

-- name: SoftDeleteItemPrice :exec
UPDATE item_prices SET deleted_at = now() WHERE id = $1 AND deleted_at IS NULL;

-- name: SoftDeleteItemPricesByItem :exec
UPDATE item_prices SET deleted_at = now() WHERE item_id = $1 AND deleted_at IS NULL;

-- Komposisi racikan ----------------------------------------------------------

-- name: ListItemComponents :many
SELECT * FROM item_components WHERE item_id = $1 AND deleted_at IS NULL ORDER BY component_id, id;

-- name: InsertItemComponent :exec
INSERT INTO item_components (id, item_id, component_id, qty_base) VALUES ($1, $2, $3, $4);

-- name: UpdateItemComponent :exec
UPDATE item_components SET qty_base = $2 WHERE id = $1;

-- name: SoftDeleteItemComponent :exec
UPDATE item_components SET deleted_at = now() WHERE id = $1 AND deleted_at IS NULL;

-- name: SoftDeleteItemComponentsByItem :exec
UPDATE item_components SET deleted_at = now() WHERE item_id = $1 AND deleted_at IS NULL;
