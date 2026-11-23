-- name: ListUsers :many
-- Keyset berdasarkan id. q mencari di username dan full_name.
SELECT * FROM users
WHERE (sqlc.arg(include_deleted)::boolean OR deleted_at IS NULL)
  AND (sqlc.narg(q)::text IS NULL
       OR username ILIKE '%' || sqlc.narg(q)::text || '%'
       OR full_name ILIKE '%' || sqlc.narg(q)::text || '%')
  AND (sqlc.narg(after_id)::uuid IS NULL OR id > sqlc.narg(after_id)::uuid)
ORDER BY id
LIMIT sqlc.arg(row_limit);

-- name: ListOutletIDsForUsers :many
SELECT user_id, outlet_id FROM user_outlets
WHERE user_id = ANY(sqlc.arg(user_ids)::uuid[]) AND deleted_at IS NULL
ORDER BY user_id, outlet_id;

-- name: InsertUser :one
INSERT INTO users (id, username, full_name, password_hash, role, must_reset_password)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING *;

-- name: UpdateUser :one
UPDATE users
SET full_name = $2, role = $3, is_active = $4
WHERE id = $1
RETURNING *;

-- name: SetUserPassword :one
UPDATE users
SET password_hash = $2, must_reset_password = $3
WHERE id = $1
RETURNING *;

-- name: SetUserPin :one
UPDATE users
SET pin_hash = $2
WHERE id = $1
RETURNING *;

-- name: SoftDeleteUserOutletsExcept :exec
UPDATE user_outlets
SET deleted_at = now()
WHERE user_id = sqlc.arg(user_id) AND deleted_at IS NULL
  AND NOT (outlet_id = ANY(sqlc.arg(keep)::uuid[]));

-- name: UpsertUserOutlet :exec
INSERT INTO user_outlets (user_id, outlet_id)
VALUES ($1, $2)
ON CONFLICT (user_id, outlet_id) DO UPDATE SET deleted_at = NULL
WHERE user_outlets.deleted_at IS NOT NULL;

-- name: CountActiveOutlets :one
SELECT count(*) FROM outlets
WHERE id = ANY(sqlc.arg(ids)::uuid[]) AND deleted_at IS NULL;

-- name: GetOutletByCode :one
SELECT * FROM outlets
WHERE code = $1 AND deleted_at IS NULL;

-- name: InsertDevice :one
INSERT INTO devices (id, outlet_id, code, name)
VALUES ($1, $2, $3, $4)
RETURNING id, outlet_id, code, name, is_active, created_at;
