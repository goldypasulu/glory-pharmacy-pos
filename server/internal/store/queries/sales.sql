-- name: GetSale :one
SELECT * FROM sales WHERE id = $1 AND deleted_at IS NULL;

-- name: GetSaleForUpdate :one
SELECT * FROM sales WHERE id = $1 AND deleted_at IS NULL FOR UPDATE;

-- name: ListSaleLines :many
SELECT * FROM sale_lines WHERE sale_id = $1 AND deleted_at IS NULL ORDER BY line_no, id;

-- name: ListSalePayments :many
SELECT * FROM sale_payments WHERE sale_id = $1 AND deleted_at IS NULL ORDER BY created_at, id;

-- name: InsertSale :one
INSERT INTO sales (id, outlet_id, device_id, shift_id, type, number, occurred_at, customer_id, doctor_id, prescription_no,
                   patient_name, patient_address, patient_phone, ref_sale_id, cashier_id, subtotal, discount, tax,
                   other_cost, rounding, total, cogs_total, cash_tendered, change_amount, credit_amount, due_date,
                   payment_status, notes, synced_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25,
        $26, $27, $28, now())
RETURNING *;

-- name: InsertSaleLine :exec
INSERT INTO sale_lines (id, sale_id, line_no, item_id, unit_id, qty, conversion, qty_base, price, discount_pct,
                        discount_amount, tax, total, cogs, cogs_provisional, ref_line_id)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16);

-- name: InsertSalePayment :exec
INSERT INTO sale_payments (id, sale_id, method, amount, reference) VALUES ($1, $2, $3, $4, $5);

-- name: SetSaleVoid :one
UPDATE sales SET status = 'void' WHERE id = $1 RETURNING *;

-- name: ListSales :many
SELECT id, outlet_id, type, number, occurred_at, customer_id, cashier_id, ref_sale_id, total, cogs_total,
       payment_status, status
FROM sales
WHERE outlet_id = sqlc.arg(outlet_id) AND deleted_at IS NULL
  AND occurred_at >= sqlc.arg(from_at) AND occurred_at < sqlc.arg(to_at)
  AND (sqlc.narg(type)::sale_type IS NULL OR type = sqlc.narg(type)::sale_type)
  AND (sqlc.narg(status)::doc_status IS NULL OR status = sqlc.narg(status)::doc_status)
  AND (sqlc.narg(cashier_id)::uuid IS NULL OR cashier_id = sqlc.narg(cashier_id)::uuid)
  AND (sqlc.narg(q)::text IS NULL OR number ILIKE sqlc.narg(q)::text)
  AND (sqlc.narg(after_at)::timestamptz IS NULL
       OR (occurred_at, id) < (sqlc.narg(after_at)::timestamptz, sqlc.narg(after_id)::uuid))
ORDER BY occurred_at DESC, id DESC
LIMIT sqlc.arg(row_limit);

-- Retur & void --------------------------------------------------------------------

-- name: CountPostedReturns :one
SELECT count(*) FROM sales WHERE ref_sale_id = $1 AND type = 'return' AND status = 'posted' AND deleted_at IS NULL;

-- name: LineReturnedTotals :one
-- Yang sudah diretur dari satu baris nota asal (dokumen retur yang masih posted).
SELECT coalesce(sum(rl.qty_base), 0)::numeric(18,3) AS qty_base, coalesce(sum(rl.total), 0)::numeric(18,2) AS total
FROM sale_lines rl JOIN sales rs ON rs.id = rl.sale_id
WHERE rl.ref_line_id = $1 AND rs.type = 'return' AND rs.status = 'posted' AND rs.deleted_at IS NULL AND rl.deleted_at IS NULL;

-- name: ListLineSaleMovements :many
-- Mutasi keluar sebuah baris jual, urutan FIFO (batch tertua dulu, defisit di akhir).
SELECT m.id, m.item_id, m.batch_id, m.qty_base, m.unit_cost, b.received_at AS batch_received_at
FROM stock_movements m LEFT JOIN stock_batches b ON b.id = m.batch_id
WHERE m.ref_line_id = $1 AND m.type = 'sale' AND m.deleted_at IS NULL
ORDER BY b.received_at NULLS LAST, m.batch_id, m.id;

-- name: ListLineReturnedByBatch :many
-- Qty yang sudah dikembalikan ke tiap batch dari satu baris nota asal.
SELECT m.batch_id, sum(m.qty_base)::numeric(18,3) AS qty_base
FROM stock_movements m JOIN sale_lines rl ON rl.id = m.ref_line_id
WHERE rl.ref_line_id = $1 AND m.type = 'sale_return' AND m.deleted_at IS NULL AND m.batch_id IS NOT NULL
GROUP BY m.batch_id;

-- name: ListLineDeficitMovements :many
SELECT id, qty_base, unit_cost FROM stock_movements
WHERE ref_line_id = $1 AND type = 'sale' AND batch_id IS NULL AND deleted_at IS NULL
ORDER BY occurred_at, id;

-- name: SetMovementQty :exec
UPDATE stock_movements SET qty_base = $2 WHERE id = $1;

-- name: SoftDeleteMovement :exec
UPDATE stock_movements SET deleted_at = now() WHERE id = $1 AND deleted_at IS NULL;

-- name: ListSaleMovements :many
SELECT id, item_id, batch_id, qty_base FROM stock_movements
WHERE ref_table = 'sales' AND ref_id = $1 AND type = 'sale' AND deleted_at IS NULL;

-- Data pendukung --------------------------------------------------------------------

-- name: ListItemsByIDs :many
SELECT * FROM items WHERE id = ANY(sqlc.arg(ids)::uuid[]) AND deleted_at IS NULL;

-- name: ListComponentsForItems :many
SELECT * FROM item_components WHERE item_id = ANY(sqlc.arg(item_ids)::uuid[]) AND deleted_at IS NULL
ORDER BY item_id, component_id;

-- name: GetDevice :one
SELECT id, outlet_id, code, is_active FROM devices WHERE id = $1 AND deleted_at IS NULL;

-- name: GetShift :one
SELECT id, outlet_id, closed_at FROM cash_shifts WHERE id = $1 AND deleted_at IS NULL;

-- name: ListItemsByIDsAny :many
-- Termasuk barang yang sudah dihapus: retur atas nota lama tetap harus bisa memuat barangnya.
SELECT * FROM items WHERE id = ANY(sqlc.arg(ids)::uuid[]);
