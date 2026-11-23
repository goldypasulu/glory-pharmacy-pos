-- name: ListPartners :many
SELECT * FROM partners
WHERE (sqlc.arg(include_deleted)::boolean OR deleted_at IS NULL)
  AND (sqlc.narg(type)::partner_type IS NULL OR type = sqlc.narg(type)::partner_type)
  AND (sqlc.narg(is_active)::boolean IS NULL OR is_active = sqlc.narg(is_active)::boolean)
  AND (sqlc.narg(q)::text IS NULL OR code ILIKE sqlc.narg(q)::text OR name ILIKE sqlc.narg(q)::text
       OR phone ILIKE sqlc.narg(q)::text)
  AND (sqlc.narg(after_name)::text IS NULL OR (name, id) > (sqlc.narg(after_name)::text, sqlc.narg(after_id)::uuid))
ORDER BY name, id
LIMIT sqlc.arg(row_limit);

-- name: GetPartner :one
SELECT * FROM partners WHERE id = $1 AND deleted_at IS NULL;

-- name: InsertPartner :one
INSERT INTO partners (id, code, type, name, address, city, province, phone, email, contact_person, npwp,
                      bank_name, bank_account_name, payment_term_days, credit_limit, notes)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)
RETURNING *;

-- name: UpdatePartner :one
UPDATE partners
SET code = $2, name = $3, address = $4, city = $5, province = $6, phone = $7, email = $8,
    contact_person = $9, npwp = $10, bank_name = $11, bank_account_name = $12,
    payment_term_days = $13, credit_limit = $14, notes = $15, is_active = $16
WHERE id = $1 AND updated_at = $17 AND deleted_at IS NULL
RETURNING *;

-- name: SoftDeletePartner :execrows
UPDATE partners SET deleted_at = now() WHERE id = $1 AND deleted_at IS NULL;

-- name: PartnerInUse :one
SELECT EXISTS (SELECT 1 FROM items WHERE default_supplier_id = $1 AND deleted_at IS NULL) AS in_use;
