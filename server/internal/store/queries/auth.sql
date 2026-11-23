-- name: GetUserByUsername :one
SELECT * FROM users
WHERE lower(username) = lower(sqlc.arg(username)) AND deleted_at IS NULL;

-- name: GetUser :one
SELECT * FROM users
WHERE id = $1 AND deleted_at IS NULL;

-- name: GetUserForUpdate :one
SELECT * FROM users
WHERE id = $1 AND deleted_at IS NULL
FOR UPDATE;

-- name: ListUserOutletIDs :many
SELECT outlet_id FROM user_outlets
WHERE user_id = $1 AND deleted_at IS NULL
ORDER BY outlet_id;

-- name: ListUserOutlets :many
SELECT o.id, o.code, o.name, o.timezone
FROM user_outlets uo
JOIN outlets o ON o.id = uo.outlet_id
WHERE uo.user_id = $1 AND uo.deleted_at IS NULL AND o.deleted_at IS NULL
ORDER BY o.code;

-- name: InsertRefreshToken :exec
INSERT INTO auth_refresh_tokens (id, user_id, token_hash, expires_at, user_agent)
VALUES ($1, $2, $3, $4, $5);

-- name: GetRefreshTokenForUpdate :one
SELECT * FROM auth_refresh_tokens
WHERE token_hash = $1
FOR UPDATE;

-- name: RevokeRefreshToken :exec
UPDATE auth_refresh_tokens
SET revoked_at = sqlc.arg(revoked_at), replaced_by = sqlc.narg(replaced_by)
WHERE id = sqlc.arg(id) AND revoked_at IS NULL;

-- name: RevokeUserRefreshTokens :execrows
UPDATE auth_refresh_tokens
SET revoked_at = sqlc.arg(revoked_at)
WHERE user_id = sqlc.arg(user_id) AND revoked_at IS NULL;

-- name: InsertAuditLog :exec
INSERT INTO audit_logs (user_id, outlet_id, action, entity, entity_id, before, after)
VALUES (sqlc.narg(user_id), sqlc.narg(outlet_id), sqlc.arg(action), sqlc.arg(entity), sqlc.narg(entity_id),
        sqlc.narg(before), sqlc.narg(after));
