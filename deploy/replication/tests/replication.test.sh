#!/usr/bin/env bash
# -----------------------------------------------------------------------------
# Tes otomatis deploy/replication/replication.sh. Dijalankan di container PostgreSQL dev (wal_level=logical):
#   make test-replication      (bagian dari make check)
#
# Publisher dan subscriber = dua database di satu cluster dev, jadi slot dibuat manual (CREATE_SLOT=false).
# "Replica dimatikan" disimulasikan dengan DISABLE langganan: slot tetap menahan WAL seperti VPS yang mati.
# -----------------------------------------------------------------------------
set -euo pipefail

DBDIR=/glorypos/db
REPL=/glorypos/replication/replication.sh
WORK="$(mktemp -d)"
P="glorypos_rt_p_$$"
S="glorypos_rt_s_$$"
export SUBSCRIPTION="glorypos_rt_sub_$$"
export PUBLICATION="glorypos_rt_pub_$$"
export MAX_SLOT_WAL_KEEP_SIZE=1GB
CONN="host=127.0.0.1 port=5432 dbname=$P user=postgres password=postgres"

cleanup() {
  psql -X -q -d "$S" -c "ALTER SUBSCRIPTION $SUBSCRIPTION DISABLE" >/dev/null 2>&1 || true
  psql -X -q -d "$S" -c "ALTER SUBSCRIPTION $SUBSCRIPTION SET (slot_name = NONE)" >/dev/null 2>&1 || true
  psql -X -q -d "$S" -c "DROP SUBSCRIPTION IF EXISTS $SUBSCRIPTION" >/dev/null 2>&1 || true
  psql -X -q -d postgres -c "SELECT pg_drop_replication_slot('$SUBSCRIPTION')" >/dev/null 2>&1 || true
  dropdb --if-exists --force "$P" >/dev/null 2>&1 || true
  dropdb --if-exists --force "$S" >/dev/null 2>&1 || true
}
trap cleanup EXIT

PASSED=0
fail() { echo "GAGAL: $*" >&2; exit 1; }
ok()   { PASSED=$((PASSED + 1)); echo "ok  $*"; }
q()    { psql -X -q -d "$1" -Atc "$2"; }
# counts <db>: jumlah baris tiap tabel yang dipublikasikan (semua tabel public kecuali schema_migrations).
counts() {
  q "$1" "SELECT string_agg(tablename || '=' || (xpath('/row/c/text()', query_to_xml(format('SELECT count(*) AS c FROM public.%I', tablename), false, true, '')))[1]::text, ',' ORDER BY tablename)
          FROM pg_tables WHERE schemaname = 'public' AND tablename <> 'schema_migrations'"
}
# wait_for <deskripsi> <perintah...>: ulangi sampai berhasil (maks 30 detik).
wait_for() {
  local what="$1"; shift
  for _ in $(seq 1 60); do
    if "$@" >/dev/null 2>&1; then return 0; fi
    sleep 0.5
  done
  fail "menunggu: $what"
}
# eq <db> <sql> <harapan>: hasil query sama dengan harapan (dievaluasi ulang tiap putaran wait_for).
eq() { [ "$(q "$1" "$2")" = "$3" ]; }
same_counts() { [ "$(counts "$P")" = "$(counts "$S")" ]; }

# salinan db/ supaya migrasi uji tidak menyentuh db/migrations asli
cp -R "$DBDIR/apply-migrations.sh" "$DBDIR/schema.sql" "$DBDIR/migrations" "$WORK/"
rm -f "$WORK"/migrations/README.md

createdb "$P"; createdb "$S"
"$WORK/apply-migrations.sh" "$P" >/dev/null
"$WORK/apply-migrations.sh" "$S" >/dev/null

# Data uji di primary (cukup beragam: banyak baris, FK, serial, jsonb).
q "$P" "INSERT INTO outlets (id, code, name) VALUES (gen_random_uuid(), 'UTM', 'Glory Farma')" >/dev/null
q "$P" "INSERT INTO units (name) SELECT 'U' || g FROM generate_series(1, 1500) g" >/dev/null
q "$P" "INSERT INTO items (code, name, base_unit_id) SELECT 'I' || row_number() OVER (), 'Barang ' || u.name, u.id FROM units u" >/dev/null
q "$P" "INSERT INTO audit_logs (action, entity, after) SELECT 'tes', 'units', jsonb_build_object('n', g) FROM generate_series(1, 300) g" >/dev/null

# ---- publisher-init ----
DB="$P" REPL_PASSWORD=rahasia "$REPL" publisher-init >/dev/null
DB="$P" REPL_PASSWORD=rahasia "$REPL" publisher-init >/dev/null   # idempotent
want="$(q "$P" "SELECT count(*) FROM pg_tables WHERE schemaname = 'public' AND tablename <> 'schema_migrations'")"
got="$(q "$P" "SELECT count(*) FROM pg_publication_tables WHERE pubname = '$PUBLICATION'")"
[ "$want" = "$got" ] || fail "publikasi memuat $got tabel, harap $want"
[ "$(q "$P" "SELECT count(*) FROM pg_publication_tables WHERE pubname = '$PUBLICATION' AND tablename = 'schema_migrations'")" = "0" ] || fail "schema_migrations ikut dipublikasikan"
[ "$(q "$P" "SELECT rolreplication FROM pg_roles WHERE rolname = 'glorypos_repl'")" = "t" ] || fail "user replikasi tidak punya REPLICATION"
ok "publisher-init: publikasi semua tabel public kecuali schema_migrations, user replikasi, idempotent"

# ---- subscriber-init: salinan penuh ----
q "$P" "SELECT pg_create_logical_replication_slot('$SUBSCRIPTION', 'pgoutput')" >/dev/null
DB="$S" CREATE_SLOT=false PUBLISHER_CONNINFO="$CONN" "$REPL" subscriber-init >/dev/null
DB="$S" CREATE_SLOT=false PUBLISHER_CONNINFO="$CONN" "$REPL" subscriber-init | grep -q "sudah ada" || fail "subscriber-init kedua harus diam"
wait_for "salinan awal" same_counts
[ "$(q "$S" "SELECT count(*) FROM items")" = "1500" ] || fail "items di replica: $(q "$S" "SELECT count(*) FROM items")"
ok "data primary tersalin penuh (jumlah baris tiap tabel sama)"

# ---- perubahan baru: insert, update, delete ----
q "$P" "INSERT INTO units (name) VALUES ('BARU')" >/dev/null
q "$P" "UPDATE items SET name = 'DIUBAH' WHERE code = 'I1'" >/dev/null
q "$P" "DELETE FROM audit_logs WHERE id <= 10" >/dev/null
wait_for "insert" eq "$S" "SELECT count(*) FROM units WHERE name = 'BARU'" "1"
wait_for "update" eq "$S" "SELECT name FROM items WHERE code = 'I1'" "DIUBAH"
wait_for "delete" eq "$S" "SELECT count(*) FROM audit_logs" "290"
wait_for "jumlah sama" same_counts
ok "insert, update, delete di primary muncul di replica"

# ---- replica mati: primary jalan terus, replica menyusul sendiri ----
q "$S" "ALTER SUBSCRIPTION $SUBSCRIPTION DISABLE" >/dev/null
q "$P" "INSERT INTO units (name) SELECT 'SAAT_MATI_' || g FROM generate_series(1, 200) g" >/dev/null
[ "$(q "$P" "SELECT count(*) FROM units WHERE name LIKE 'SAAT_MATI_%'")" = "200" ] || fail "primary menolak tulis saat replica mati"
sleep 1
[ "$(q "$S" "SELECT count(*) FROM units WHERE name LIKE 'SAAT_MATI_%'")" = "0" ] || fail "replica menerima data padahal dimatikan"
[ "$(q "$P" "SELECT active FROM pg_replication_slots WHERE slot_name = '$SUBSCRIPTION'")" = "f" ] || fail "slot harus tidak aktif"
q "$S" "ALTER SUBSCRIPTION $SUBSCRIPTION ENABLE" >/dev/null
wait_for "menyusul" same_counts
[ "$(q "$S" "SELECT count(*) FROM units WHERE name LIKE 'SAAT_MATI_%'")" = "200" ] || fail "replica tidak menyusul"
ok "replica dimatikan: primary tetap menerima transaksi, replica menyusul tanpa langkah manual"

# ---- migrasi menambah kolom dan tabel: replica dulu, primary kemudian ----
cat > "$WORK/migrations/00099_uji_replikasi.sql" <<'SQL'
ALTER TABLE units ADD COLUMN catatan_uji text;
CREATE TABLE probe_replikasi (id uuid PRIMARY KEY DEFAULT gen_random_uuid(), isi text NOT NULL);
SQL
"$WORK/apply-migrations.sh" "$S" >/dev/null   # replica (VPS) dulu
"$WORK/apply-migrations.sh" "$P" >/dev/null   # lalu primary (PC apotek)
q "$P" "UPDATE units SET catatan_uji = 'ada' WHERE name = 'BARU'" >/dev/null
q "$P" "INSERT INTO probe_replikasi (isi) VALUES ('sebelum sync')" >/dev/null   # tabel belum dipublikasikan
wait_for "kolom baru" eq "$S" "SELECT catatan_uji FROM units WHERE name = 'BARU'" "ada"
[ "$(q "$S" "SELECT count(*) FROM probe_replikasi")" = "0" ] || fail "tabel baru tersalin sebelum publication-sync"
DB="$P" "$REPL" publication-sync >/dev/null
DB="$S" "$REPL" subscriber-refresh >/dev/null
wait_for "tabel baru ikut tersalin" eq "$S" "SELECT count(*) FROM probe_replikasi" "1"
q "$P" "INSERT INTO probe_replikasi (isi) VALUES ('sesudah sync')" >/dev/null
wait_for "tabel baru berjalan" eq "$S" "SELECT count(*) FROM probe_replikasi" "2"
[ "$(q "$S" "SELECT count(*) FROM pg_stat_subscription WHERE subname = '$SUBSCRIPTION' AND relid IS NULL AND pid IS NOT NULL")" = "1" ] || fail "pekerja langganan tidak berjalan"
[ "$(q "$S" "SELECT count(*) FROM schema_migrations WHERE version = '00099_uji_replikasi'")" = "1" ] || fail "catatan migrasi replica"
ok "migrasi kolom dan tabel baru (replica dulu, lalu primary): replikasi tetap jalan, tabel baru ikut setelah sync + refresh"

# ---- status ----
DB="$S" "$REPL" status >/dev/null || fail "status gagal"
ok "perintah status berjalan"

echo "replication.test.sh: $PASSED/6 tes lulus"
