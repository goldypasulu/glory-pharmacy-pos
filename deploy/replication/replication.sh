#!/usr/bin/env bash
# -----------------------------------------------------------------------------
# Replikasi logis PostgreSQL: PC apotek (publisher) -> VPS (subscriber). Satu script, beberapa perintah.
# Koneksi memakai PGHOST / PGPORT / PGUSER / PGPASSWORD seperti psql biasa; DB = nama database.
#
#   Di PC apotek (publisher):
#     DB=glory_pos REPL_PASSWORD=... ./replication.sh publisher-init
#         membuat user replikasi (hanya baca), publikasi, dan mencetak baris pg_hba.conf yang perlu ditambahkan.
#         wal_level=logical dan max_slot_wal_keep_size diatur lewat ALTER SYSTEM; perlu restart PostgreSQL
#         satu kali bila wal_level sebelumnya bukan logical (script melapor).
#     DB=glory_pos ./replication.sh publication-sync
#         menyamakan isi publikasi dengan tabel public sekarang. WAJIB dijalankan setelah migrasi yang
#         menambah tabel (lalu subscriber-refresh di VPS).
#   Di VPS (subscriber), skema harus sudah diterapkan dengan db/apply-migrations.sh:
#     DB=glory_pos PUBLISHER_CONNINFO='host=100.x.y.z port=5432 dbname=glory_pos user=glorypos_repl password=...' \
#       ./replication.sh subscriber-init
#     DB=glory_pos ./replication.sh subscriber-refresh
#   Keduanya:
#     DB=glory_pos ./replication.sh status
#
# Tabel schema_migrations TIDAK ikut direplikasi: VPS dan PC apotek mencatat migrasinya sendiri-sendiri (kalau
# ikut, catatan yang sama bentrok di VPS dan replikasi berhenti, apa pun urutan migrasinya).
#
# Untuk tes di satu server PostgreSQL (publisher dan subscriber di satu cluster), CREATE_SLOT=false: slot dibuat
# manual lebih dulu, kalau tidak CREATE SUBSCRIPTION menggantung menunggu dirinya sendiri.
# -----------------------------------------------------------------------------
set -euo pipefail

CMD="${1:?Pakai: replication.sh publisher-init|publication-sync|subscriber-init|subscriber-refresh|status}"
DB="${DB:?DB=<database> wajib}"
PUB="${PUBLICATION:-glorypos_pub}"
SUB="${SUBSCRIPTION:-glorypos_sub}"
REPL_USER="${REPL_USER:-glorypos_repl}"
PSQL=(psql -X -q -v ON_ERROR_STOP=1 -d "$DB")

# Daftar tabel public yang dipublikasikan (semua kecuali schema_migrations).
sync_publication() {
  "${PSQL[@]}" <<SQL
DO \$\$
DECLARE tbls text;
BEGIN
  SELECT string_agg(format('%I.%I', schemaname, tablename), ', ' ORDER BY tablename) INTO tbls
  FROM pg_tables WHERE schemaname = 'public' AND tablename <> 'schema_migrations';
  IF NOT EXISTS (SELECT 1 FROM pg_publication WHERE pubname = '$PUB') THEN
    EXECUTE format('CREATE PUBLICATION %I FOR TABLE %s', '$PUB', tbls);
  ELSE
    EXECUTE format('ALTER PUBLICATION %I SET TABLE %s', '$PUB', tbls);
  END IF;
END \$\$;
SQL
  echo "publikasi $PUB: $("${PSQL[@]}" -Atc "SELECT count(*) FROM pg_publication_tables WHERE pubname = '$PUB'") tabel"
}

case "$CMD" in
publisher-init)
  : "${REPL_PASSWORD:?REPL_PASSWORD wajib (password user replikasi)}"
  before="$("${PSQL[@]}" -Atc "SHOW wal_level")"
  "${PSQL[@]}" -c "ALTER SYSTEM SET wal_level = 'logical'" \
               -c "ALTER SYSTEM SET max_slot_wal_keep_size = '${MAX_SLOT_WAL_KEEP_SIZE:-10GB}'"
  # CREATE ROLE tidak punya IF NOT EXISTS; ALTER ROLE menjaga password tetap yang terbaru.
  "${PSQL[@]}" -v pw="$REPL_PASSWORD" <<SQL
SELECT 'CREATE ROLE $REPL_USER LOGIN REPLICATION' WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '$REPL_USER') \gexec
ALTER ROLE $REPL_USER PASSWORD :'pw';
GRANT CONNECT ON DATABASE "$DB" TO $REPL_USER;
GRANT USAGE ON SCHEMA public TO $REPL_USER;
GRANT SELECT ON ALL TABLES IN SCHEMA public TO $REPL_USER;
ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO $REPL_USER;
SQL
  sync_publication
  echo
  echo "Tambahkan ke pg_hba.conf PC apotek (hanya IP Tailscale VPS), lalu reload PostgreSQL:"
  echo "  host  $DB  $REPL_USER  \${IP_TAILSCALE_VPS}/32  scram-sha-256"
  if [ "$before" != "logical" ]; then
    echo
    echo "PERHATIAN: wal_level tadinya '$before'. Restart PostgreSQL SEKALI agar wal_level=logical berlaku."
  fi
  ;;
publication-sync)
  sync_publication
  ;;
subscriber-init)
  : "${PUBLISHER_CONNINFO:?PUBLISHER_CONNINFO wajib (conninfo ke PC apotek, user replikasi)}"
  if [ "$("${PSQL[@]}" -Atc "SELECT count(*) FROM pg_subscription WHERE subname = '$SUB'")" != "0" ]; then
    echo "langganan $SUB sudah ada; tidak diubah"
    exit 0
  fi
  if [ "$("${PSQL[@]}" -Atc "SELECT to_regclass('public.items') IS NULL")" = "t" ]; then
    echo "Skema belum ada di $DB: jalankan db/apply-migrations.sh dulu." >&2
    exit 1
  fi
  opts="copy_data = true"
  if [ "${CREATE_SLOT:-true}" = "false" ]; then opts="$opts, create_slot = false, slot_name = '$SUB'"; fi
  # Nilai conninfo dikirim sebagai variabel psql supaya kutipannya aman.
  echo "CREATE SUBSCRIPTION $SUB CONNECTION :'conn' PUBLICATION $PUB WITH ($opts)" | "${PSQL[@]}" -v conn="$PUBLISHER_CONNINFO"
  echo "langganan $SUB dibuat; salinan awal berjalan di latar belakang"
  ;;
subscriber-refresh)
  "${PSQL[@]}" -c "ALTER SUBSCRIPTION $SUB REFRESH PUBLICATION"
  echo "langganan $SUB menyegarkan daftar tabel"
  ;;
status)
  echo "== subscriber (database ini)"
  "${PSQL[@]}" -x -c "SELECT subname, pid, received_lsn, last_msg_send_time, last_msg_receipt_time, latest_end_time
                       FROM pg_stat_subscription WHERE relid IS NULL"
  echo "== publisher (database ini)"
  "${PSQL[@]}" -x -c "SELECT slot_name, active, wal_status, pg_size_pretty(pg_wal_lsn_diff(pg_current_wal_lsn(), confirmed_flush_lsn)) AS belum_dikirim
                       FROM pg_replication_slots WHERE slot_type = 'logical'" 2>/dev/null || true
  ;;
*)
  echo "perintah tidak dikenal: $CMD" >&2
  exit 2
  ;;
esac
