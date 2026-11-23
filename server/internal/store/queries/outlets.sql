-- name: ListOutlets :many
SELECT * FROM outlets
WHERE (sqlc.arg(include_deleted)::boolean OR deleted_at IS NULL)
ORDER BY code;

-- name: GetOutlet :one
SELECT * FROM outlets WHERE id = $1 AND deleted_at IS NULL;

-- name: InsertOutlet :one
INSERT INTO outlets (id, code, name, address, phone, npwp, sia_number, apoteker_name, sipa_number, receipt_footer, timezone)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
RETURNING *;

-- name: UpdateOutlet :one
UPDATE outlets
SET name = $2, address = $3, phone = $4, npwp = $5, sia_number = $6, apoteker_name = $7,
    sipa_number = $8, receipt_footer = $9, timezone = $10, is_active = $11
WHERE id = $1 AND updated_at = $12 AND deleted_at IS NULL
RETURNING *;

-- name: ListSettingsForScope :many
-- Nilai global (outlet_id NULL) dan, bila outlet_id diisi, override outlet itu.
SELECT * FROM settings
WHERE deleted_at IS NULL
  AND (outlet_id IS NULL OR outlet_id = sqlc.narg(outlet_id)::uuid)
ORDER BY key, outlet_id NULLS FIRST;

-- name: UpsertSetting :one
-- Satu baris per (outlet_id, key): indeks unik settings_scope_key memakai NULLS NOT DISTINCT.
INSERT INTO settings (id, outlet_id, key, value)
VALUES ($1, sqlc.narg(outlet_id), $2, $3)
ON CONFLICT (outlet_id, key) WHERE deleted_at IS NULL
DO UPDATE SET value = EXCLUDED.value
RETURNING *;

-- name: GetSettingForUpdate :one
SELECT * FROM settings
WHERE key = $1 AND outlet_id IS NOT DISTINCT FROM sqlc.narg(outlet_id)::uuid AND deleted_at IS NULL
FOR UPDATE;
