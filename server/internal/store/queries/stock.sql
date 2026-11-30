-- Protokol penguncian stok (CLAUDE.md "Aturan stok"): semua yang mengubah stok sebuah barang mengambil
-- kunci per (outlet, barang) dulu, urut item_id, baru mengunci baris batch. Kunci per barang diperlukan karena
-- FOR UPDATE pada batch tidak menjaga saat belum ada batch sama sekali (keputusan "defisit" vs pelunasan).

-- name: LockStockKey :exec
SELECT pg_advisory_xact_lock(hashtextextended(sqlc.arg(key)::text, 0));

-- name: LockBatchesForItem :many
-- Batch yang masih ada isinya, urutan FIFO (received_at, id), terkunci sampai transaksi selesai.
SELECT id, received_at, unit_cost, qty_remaining FROM stock_batches
WHERE outlet_id = $1 AND item_id = $2 AND qty_remaining > 0 AND deleted_at IS NULL
ORDER BY received_at, id
FOR UPDATE;

-- name: LockBatchesByIDs :many
SELECT id, item_id, qty_remaining FROM stock_batches
WHERE id = ANY(sqlc.arg(ids)::uuid[])
ORDER BY id
FOR UPDATE;

-- name: AddBatchRemaining :execrows
-- Satu-satunya jalan mengubah qty_remaining (bersama baris stock_movements yang sepadan).
UPDATE stock_batches SET qty_remaining = qty_remaining + sqlc.arg(delta)::numeric WHERE id = sqlc.arg(id);

-- name: InsertStockMovement :exec
INSERT INTO stock_movements (id, outlet_id, item_id, batch_id, type, qty_base, unit_cost, ref_table, ref_id, ref_line_id,
                             occurred_at, device_id, created_by)
VALUES ($1, $2, $3, sqlc.narg(batch_id), $4, $5, $6, $7, $8, $9, $10, sqlc.narg(device_id), $11);

-- name: NextDocNumber :one
-- Nomor berikutnya per (outlet, prefix, periode). Baris terkunci sampai commit: berurutan, tanpa lompat.
INSERT INTO doc_sequences (outlet_id, prefix, period, last_value)
VALUES ($1, $2, $3, 1)
ON CONFLICT (outlet_id, prefix, period) DO UPDATE SET last_value = doc_sequences.last_value + 1
RETURNING last_value;

-- Baca stok -------------------------------------------------------------------

-- name: StockBalancesForItems :many
SELECT item_id, qty::numeric(18,3) AS qty, value::numeric(18,2) AS value
FROM v_stock_balance
WHERE outlet_id = $1 AND item_id = ANY(sqlc.arg(item_ids)::uuid[]);

-- name: ListStockBalances :many
-- Semua barang kind=stock (termasuk yang stoknya 0), urut nama. low = stok <= min_stock.
SELECT i.id AS item_id, i.code, i.name, i.base_unit_id, i.min_stock,
       coalesce(sb.qty, 0)::numeric(18,3) AS qty, coalesce(sb.value, 0)::numeric(18,2) AS value
FROM items i
LEFT JOIN v_stock_balance sb ON sb.item_id = i.id AND sb.outlet_id = sqlc.arg(outlet_id)::uuid
WHERE i.deleted_at IS NULL AND i.kind = 'stock' AND i.is_active
  AND (sqlc.narg(q)::text IS NULL OR i.code ILIKE sqlc.narg(q)::text OR i.name ILIKE sqlc.narg(q)::text
       OR i.generic_name ILIKE sqlc.narg(q)::text)
  AND (NOT sqlc.arg(only_low)::boolean OR coalesce(sb.qty, 0) <= i.min_stock)
  AND (sqlc.narg(after_name)::text IS NULL OR (i.name, i.id) > (sqlc.narg(after_name)::text, sqlc.narg(after_id)::uuid))
ORDER BY i.name, i.id
LIMIT sqlc.arg(row_limit);

-- name: ListStockBatches :many
SELECT * FROM stock_batches
WHERE outlet_id = $1 AND item_id = $2 AND deleted_at IS NULL
  AND (qty_remaining > 0 OR sqlc.arg(include_empty)::boolean)
ORDER BY received_at, id;

-- name: StockOpeningQty :one
SELECT coalesce(sum(qty_base), 0)::numeric(18,3) AS qty FROM stock_movements
WHERE outlet_id = $1 AND item_id = $2 AND deleted_at IS NULL AND occurred_at < $3;

-- name: ListStockCard :many
SELECT * FROM stock_movements
WHERE outlet_id = $1 AND item_id = $2 AND deleted_at IS NULL AND occurred_at >= $3 AND occurred_at < $4
ORDER BY occurred_at, created_at, id
LIMIT $5;

-- name: ListStockDeficits :many
SELECT item_id, code, name, occurred_at, qty::numeric(18,3) AS qty, provisional_cost::numeric(18,4) AS provisional_cost,
       sale_id, sale_line_id
FROM v_stock_deficits
WHERE outlet_id = $1
ORDER BY occurred_at, item_id;

-- name: ListStockExpiry :many
SELECT item_id, code, name, batch_no, expiry_date, qty_remaining::numeric(18,3) AS qty_remaining,
       unit_cost::numeric(18,4) AS unit_cost, value::numeric(18,2) AS value, expiry_status::text AS expiry_status
FROM v_stock_expiry
WHERE outlet_id = $1 AND (sqlc.narg(status)::text IS NULL OR expiry_status = sqlc.narg(status)::text)
ORDER BY expiry_date NULLS LAST, name, item_id;
