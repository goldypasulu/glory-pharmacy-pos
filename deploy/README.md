# Deploy Glory POS

Folder ini diisi bertahap. Task 1.8 menyiapkan replikasi; Dockerfile/Caddy VPS dan installer PC apotek menyusul di Task 1.9.

## Replikasi PC apotek -> VPS (`deploy/replication/`)

PC apotek = **primary** (satu-satunya tempat menulis), VPS = **replica** (baca-saja, untuk dashboard owner dan backup).
Semua lewat `replication.sh` (pemakaian lengkap di kepala file). Tes: `make test-replication`.

Server: `GLORYPOS_MODE=primary` (default) atau `replica`. Di replica semua tulis ditolak `403 read_only_replica` kecuali
login/refresh/logout; `GET /replication/status` (O,A) menampilkan `data_as_of` dan `lag_seconds`.
Perintah CLI yang menulis (`glorypos user:set-password`, dst.) hanya dijalankan di PC apotek: di VPS hasilnya ditimpa replikasi.

### Pasang pertama kali

1. **PC apotek:** `DB=glory_pos REPL_PASSWORD=... replication.sh publisher-init`. Menyetel `wal_level=logical` dan
   `max_slot_wal_keep_size` (batas WAL yang ditahan bila VPS lama mati; default 10GB, sesuaikan dengan disk), membuat user
   `glorypos_repl` (hanya baca) dan publikasi. Restart PostgreSQL satu kali bila script melapor wal_level berubah.
   Tambahkan baris `pg_hba.conf` yang dicetak script, **hanya untuk IP Tailscale VPS**, lalu reload.
2. **VPS:** terapkan skema (`db/apply-migrations.sh`), lalu
   `DB=glory_pos PUBLISHER_CONNINFO='host=<ip-tailscale-pc> dbname=glory_pos user=glorypos_repl password=...' replication.sh subscriber-init`.
   Data awal disalin otomatis; setelah itu perubahan mengalir terus.
3. Cek: `replication.sh status` di kedua sisi, atau `GET /replication/status` di server VPS.

### Aturan migrasi skema dengan replikasi

1. **VPS dulu**, lalu PC apotek: `db/apply-migrations.sh` di masing-masing. Kolom baru aman: primary mengirim kolom yang
   sudah ada di replica.
2. **`schema_migrations` tidak direplikasi** (tiap sisi mencatat migrasinya sendiri). Itu sebabnya publikasi berupa daftar
   tabel, bukan `FOR ALL TABLES`: kalau ikut, catatan versi yang sama bentrok di VPS dan replikasi berhenti (terbukti di tes).
3. **Migrasi yang menambah tabel:** setelah kedua sisi dimigrasi, jalankan `replication.sh publication-sync` di PC apotek
   lalu `replication.sh subscriber-refresh` di VPS. Tanpa itu tabel baru tidak tersalin (kolom baru tidak butuh langkah ini).
4. Setiap tabel `public` wajib punya primary key (dijaga tes `TestEveryPublicTableHasPrimaryKey`).
5. Migrasi tidak boleh bergantung pada data yang hanya ada di salah satu sisi.

### Bila VPS mati lama

Slot replikasi menahan WAL di PC apotek sampai VPS kembali, dibatasi `max_slot_wal_keep_size`. Bila VPS mati lebih lama dari
batas itu, slot dibatalkan: buat ulang langganan dengan data awal baru (`DROP SUBSCRIPTION`, kosongkan tabel di VPS, `subscriber-init`).
Selama VPS mati, PC apotek tetap menerima transaksi seperti biasa.
