-- Refresh token sesi login (Task 1.2). Token asli hanya dipegang klien; yang
-- disimpan hanya SHA-256-nya (hex). Rotasi: token lama diberi revoked_at dan
-- replaced_by = token penggantinya. Token yang sudah dirotasi lalu dipakai lagi
-- berarti bocor: semua token user itu dicabut.
--
-- Di VPS (mode replica) tabel ini juga ditulis lokal untuk sesi login owner;
-- id UUIDv7 tidak bentrok dengan baris yang datang dari PC apotek.
CREATE TABLE auth_refresh_tokens (
  id          uuid PRIMARY KEY,
  user_id     uuid NOT NULL REFERENCES users(id),
  token_hash  text NOT NULL UNIQUE,
  expires_at  timestamptz NOT NULL,
  revoked_at  timestamptz,
  replaced_by uuid REFERENCES auth_refresh_tokens(id),
  created_at  timestamptz NOT NULL DEFAULT now(),
  user_agent  text
);

CREATE INDEX auth_refresh_tokens_user_active ON auth_refresh_tokens (user_id) WHERE revoked_at IS NULL;
