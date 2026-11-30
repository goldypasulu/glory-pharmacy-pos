-- name: GetPurchase :one
SELECT * FROM purchases WHERE id = $1 AND deleted_at IS NULL;

-- name: GetPurchaseForUpdate :one
SELECT * FROM purchases WHERE id = $1 AND deleted_at IS NULL FOR UPDATE;

-- name: ListPurchaseLines :many
SELECT * FROM purchase_lines WHERE purchase_id = $1 AND deleted_at IS NULL ORDER BY line_no, id;

-- name: ListPurchaseLineBatches :many
-- Batch yang dibuat tiap baris faktur (termasuk batch yang sudah di-void).
SELECT l.id AS line_id, b.id AS batch_id
FROM purchase_lines l JOIN stock_batches b ON b.purchase_line_id = l.id
WHERE l.purchase_id = $1;

-- name: InsertPurchase :one
INSERT INTO purchases (id, outlet_id, type, number, supplier_invoice_no, supplier_id, occurred_at, due_date, subtotal,
                       discount, tax, other_cost, total, paid_amount, payment_status, notes, created_by)
VALUES ($1, $2, 'purchase', $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)
RETURNING *;

-- name: InsertPurchaseReturn :one
-- Retur tidak punya hutang sendiri: paid_amount 0 dan payment_status 'paid' (tidak masuk daftar hutang).
INSERT INTO purchases (id, outlet_id, type, number, supplier_invoice_no, supplier_id, ref_purchase_id, occurred_at, subtotal,
                       total, paid_amount, payment_status, notes, created_by)
VALUES ($1, $2, 'return', $3, $4, $5, $6, $7, $8, $8, 0, 'paid', $9, $10)
RETURNING *;

-- name: InsertPurchaseLine :exec
INSERT INTO purchase_lines (id, purchase_id, line_no, item_id, unit_id, qty, conversion, qty_base, price, discount_pct,
                            tax, total, batch_no, expiry_date, ref_line_id)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15);

-- name: SumReturnedByLine :many
-- Qty dan nilai yang sudah diretur per baris faktur asal (hanya retur yang masih berlaku).
SELECT l.ref_line_id, sum(l.qty_base)::numeric AS qty_base, sum(l.total)::numeric AS total
FROM purchase_lines l JOIN purchases p ON p.id = l.purchase_id
WHERE p.ref_purchase_id = $1 AND p.type = 'return' AND p.status = 'posted' AND p.deleted_at IS NULL
  AND l.deleted_at IS NULL AND l.ref_line_id IS NOT NULL
GROUP BY l.ref_line_id;

-- name: SetPurchaseVoid :one
UPDATE purchases SET status = 'void' WHERE id = $1 RETURNING *;

-- name: FindSupplierInvoice :one
-- Faktur PBF yang sama (pemasok + nomor, tanpa peka huruf besar) yang masih berlaku.
SELECT id FROM purchases
WHERE outlet_id = $1 AND supplier_id = $2 AND lower(supplier_invoice_no) = lower($3)
  AND type = 'purchase' AND status = 'posted' AND deleted_at IS NULL
LIMIT 1;

-- name: ListPurchases :many
SELECT id, outlet_id, type, number, supplier_invoice_no, supplier_id, occurred_at, due_date, total, paid_amount,
       payment_status, status
FROM purchases
WHERE outlet_id = sqlc.arg(outlet_id) AND deleted_at IS NULL
  AND occurred_at >= sqlc.arg(from_at) AND occurred_at < sqlc.arg(to_at)
  AND (sqlc.narg(supplier_id)::uuid IS NULL OR supplier_id = sqlc.narg(supplier_id)::uuid)
  AND (sqlc.narg(status)::doc_status IS NULL OR status = sqlc.narg(status)::doc_status)
  AND (sqlc.narg(q)::text IS NULL OR number ILIKE sqlc.narg(q)::text OR supplier_invoice_no ILIKE sqlc.narg(q)::text)
  AND (sqlc.narg(after_at)::timestamptz IS NULL
       OR (occurred_at, id) < (sqlc.narg(after_at)::timestamptz, sqlc.narg(after_id)::uuid))
ORDER BY occurred_at DESC, id DESC
LIMIT sqlc.arg(row_limit);

-- Batch dan mutasi -----------------------------------------------------------------

-- name: InsertStockBatch :exec
INSERT INTO stock_batches (id, outlet_id, item_id, source, purchase_line_id, batch_no, expiry_date, received_at, unit_cost,
                           qty_in, qty_remaining)
VALUES ($1, $2, $3, 'purchase', $4, $5, $6, $7, $8, $9, $9);

-- name: ListPurchaseBatches :many
SELECT b.* FROM stock_batches b JOIN purchase_lines l ON l.id = b.purchase_line_id
WHERE l.purchase_id = $1 AND b.deleted_at IS NULL
ORDER BY b.id;

-- name: CountOtherBatchMovements :one
-- Mutasi aktif pada batch selain pembeliannya sendiri (penjualan, retur, pelunasan defisit, opname, ...).
SELECT count(*) FROM stock_movements
WHERE batch_id = $1 AND deleted_at IS NULL AND NOT (type = 'purchase' AND ref_id = $2);

-- name: SoftDeleteBatch :exec
UPDATE stock_batches SET deleted_at = now() WHERE id = $1 AND deleted_at IS NULL;

-- name: SoftDeleteBatchPurchaseMovements :exec
UPDATE stock_movements SET deleted_at = now()
WHERE batch_id = $1 AND type = 'purchase' AND ref_id = $2 AND deleted_at IS NULL;

-- Pelunasan defisit ---------------------------------------------------------------

-- name: ListItemDeficits :many
-- Mutasi keluar tanpa batch untuk satu barang, tertua dulu (urutan pelunasan).
SELECT id, type, qty_base, unit_cost, ref_table, ref_id, ref_line_id, occurred_at, device_id, created_by
FROM stock_movements
WHERE outlet_id = $1 AND item_id = $2 AND batch_id IS NULL AND qty_base < 0 AND deleted_at IS NULL
ORDER BY occurred_at, id;

-- name: SettleDeficitMovement :exec
UPDATE stock_movements SET batch_id = $2, unit_cost = $3 WHERE id = $1 AND batch_id IS NULL;

-- name: GetSaleLine :one
SELECT * FROM sale_lines WHERE id = $1;

-- name: UpdateSaleLineCogs :exec
UPDATE sale_lines SET cogs = $2, cogs_provisional = $3 WHERE id = $1;

-- name: AddSaleCogsTotal :exec
UPDATE sales SET cogs_total = cogs_total + sqlc.arg(delta)::numeric WHERE id = sqlc.arg(id);

-- name: LineHasDeficit :one
SELECT EXISTS (SELECT 1 FROM stock_movements
               WHERE ref_line_id = $1 AND type = 'sale' AND batch_id IS NULL AND qty_base < 0 AND deleted_at IS NULL) AS has_deficit;

-- HPP terakhir -------------------------------------------------------------------

-- name: HasNewerPurchaseBatch :one
SELECT EXISTS (SELECT 1 FROM stock_batches
               WHERE outlet_id = $1 AND item_id = $2 AND source = 'purchase' AND deleted_at IS NULL AND received_at > $3) AS newer;

-- name: SetItemLastCost :exec
UPDATE items SET last_cost = $2 WHERE id = $1;

-- name: GetItemLastCost :one
SELECT last_cost FROM items WHERE id = $1;

-- name: LatestBatchCost :one
SELECT unit_cost FROM stock_batches
WHERE outlet_id = $1 AND item_id = $2 AND deleted_at IS NULL
ORDER BY received_at DESC, id DESC
LIMIT 1;

-- name: GetBatchRemaining :one
SELECT qty_remaining FROM stock_batches WHERE id = $1;
