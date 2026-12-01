-- name: GetOpname :one
SELECT * FROM stock_opnames WHERE id = $1 AND deleted_at IS NULL;

-- name: GetOpnameForUpdate :one
SELECT * FROM stock_opnames WHERE id = $1 AND deleted_at IS NULL FOR UPDATE;

-- name: InsertOpname :one
INSERT INTO stock_opnames (id, outlet_id, number, started_at, status, scope_note, created_by)
VALUES ($1, $2, $3, $4, 'draft', $5, $6)
RETURNING *;

-- name: ListOpnames :many
SELECT * FROM stock_opnames
WHERE outlet_id = sqlc.arg(outlet_id) AND deleted_at IS NULL
  AND (sqlc.narg(status)::doc_status IS NULL OR status = sqlc.narg(status)::doc_status)
ORDER BY started_at DESC, id DESC
LIMIT sqlc.arg(row_limit);

-- name: ListOpnameLines :many
SELECT * FROM stock_opname_lines WHERE opname_id = $1 AND deleted_at IS NULL ORDER BY created_at, id;

-- name: UpsertOpnameLine :one
-- Baris milik opname lain tidak ditimpa: hasilnya kosong (pgx.ErrNoRows) dan pemanggil melapor konflik id.
INSERT INTO stock_opname_lines (id, opname_id, item_id, batch_id, counted_at, system_qty, physical_qty, diff_qty,
                                unit_cost, diff_value, expiry_date, counted_by, notes)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
ON CONFLICT (id) DO UPDATE SET
  item_id = EXCLUDED.item_id, batch_id = EXCLUDED.batch_id, counted_at = EXCLUDED.counted_at,
  system_qty = EXCLUDED.system_qty, physical_qty = EXCLUDED.physical_qty, diff_qty = EXCLUDED.diff_qty,
  unit_cost = EXCLUDED.unit_cost, diff_value = EXCLUDED.diff_value, expiry_date = EXCLUDED.expiry_date,
  counted_by = EXCLUDED.counted_by, notes = EXCLUDED.notes, updated_at = now()
WHERE stock_opname_lines.opname_id = EXCLUDED.opname_id
RETURNING id;

-- name: SetOpnameLineResult :exec
UPDATE stock_opname_lines SET unit_cost = $2, diff_value = $3 WHERE id = $1;

-- name: FinalizeOpname :one
UPDATE stock_opnames SET status = 'posted', finalized_at = $2 WHERE id = $1 RETURNING *;

-- name: ItemQtyAt :one
-- Stok barang (termasuk defisit) pada suatu waktu: jumlah mutasi sampai saat itu.
SELECT coalesce(sum(qty_base), 0)::numeric AS qty FROM stock_movements
WHERE outlet_id = $1 AND item_id = $2 AND occurred_at <= $3 AND deleted_at IS NULL;

-- name: BatchQtyAt :one
SELECT coalesce(sum(qty_base), 0)::numeric AS qty FROM stock_movements
WHERE batch_id = $1 AND occurred_at <= $2 AND deleted_at IS NULL;

-- name: GetStockBatch :one
SELECT * FROM stock_batches WHERE id = $1 AND deleted_at IS NULL;

-- name: InsertOpnameBatch :exec
INSERT INTO stock_batches (id, outlet_id, item_id, source, expiry_date, received_at, unit_cost, qty_in, qty_remaining)
VALUES ($1, $2, $3, 'opname_in', $4, $5, $6, $7, $7);
