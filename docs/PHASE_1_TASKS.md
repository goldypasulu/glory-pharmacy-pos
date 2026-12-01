# Fase 1 - Server inti

Tujuan Fase 1: API Go yang menerima penjualan, menghitung stok dan HPP FIFO dengan benar, berjalan di PC apotek
(primary), dan tersalin otomatis ke VPS (replica baca-saja untuk owner). Halaman kasir (Fase 2) dan dashboard (Fase 3)
belum.

Arsitektur (keputusan 2026-11-21, menggantikan rencana kasir Wails + sync dua arah):

```
PC AIO apotek (Windows, satu-satunya komputer)        VPS
glorypos.exe (service) + PostgreSQL 16  --replikasi-->  PostgreSQL 16 (subscriber) + glorypos mode replica
kasir & admin lewat browser ke localhost  (Tailscale)   dashboard owner baca-saja, backup harian
```

- Semua tulis terjadi di PC apotek. Internet putus tidak menghentikan penjualan; replikasi menyusul sendiri.
- Sinkronisasi = logical replication bawaan PostgreSQL (hanya perubahan yang dikirim), bukan kode sync buatan sendiri.
- Akses developer ke PC apotek lewat Tailscale (remote dan update).

Cara pakai:
- Kerjakan **satu task per sesi**, berurutan. Task boleh dimulai bila task di kolom "Butuh" sudah selesai.
- Setiap task selesai bila **semua kotak kriteria tercentang** dan `make check` hijau, lalu commit
  `task 1.N: <ringkasan>`. Centang kotaknya di file ini dalam commit yang sama.
- Tes untuk logika sensitif ditulis lebih dulu (lihat CLAUDE.md, "Cara kerja").
- Perubahan skema = file baru di `db/migrations/`, bukan edit `db/schema.sql`.

| Task | Judul | Butuh |
| --- | --- | --- |
| 1.1 | Kerangka server, tooling, harness DB tes | - |
| 1.2 | Auth, user, CLI | 1.1 |
| 1.3 | API data master | 1.2 |
| 1.4 | Engine FIFO dan defisit (`shared/inventory`) | 1.1 |
| 1.5 | Posting penjualan, retur, void, baca stok | 1.3, 1.4 |
| 1.6 | Pembelian dan pelunasan defisit | 1.5 |
| 1.7 | Stok opname | 1.6 |
| 1.8 | Replikasi ke VPS + mode replica | 1.2 |
| 1.9 | Instalasi PC apotek + VPS, backup, uji asap dengan data Glory | 1.7, 1.8 |

---

## Task 1.1 - Kerangka server, tooling, harness DB tes

**Lingkup**
- `server/cmd/glorypos/main.go`: subperintah dengan paket `flag` standar (tanpa library CLI). Untuk task ini cukup `serve`.
- `server/internal/config`: env `GLORYPOS_DATABASE_URL`, `GLORYPOS_HTTP_ADDR` (default `:8080`),
  `GLORYPOS_JWT_SECRET`, `GLORYPOS_ENV` (`dev`|`prod`), `GLORYPOS_LOG_LEVEL`. Gagal start bila wajib kosong.
- `server/internal/store`: `pgxpool` dengan registrasi `pgx-shopspring-decimal` di `AfterConnect`, helper
  `WithTx(ctx, pool, func(*Queries) error)`.
- `server/sqlc.yaml`: schema `../db/schema.sql` + `../db/migrations`, query `internal/store/queries`, `sql_package: pgx/v5`,
  override `numeric` -> `decimal.Decimal`, `uuid` -> `github.com/google/uuid.UUID`, `timestamptz` -> `time.Time`.
  Kolom `xid8` selalu di-cast `::text` di query.
- **Cek pertama:** jalankan `sqlc generate` terhadap skema. Bila parser sqlc menolak `db/schema.sql` (mis. blok `DO $$`),
  tambahkan target `make sqlc-schema` yang membuat `db/sqlc/schema.sql` lewat `pg_dump --schema-only --no-owner`
  dari database template, arahkan `sqlc.yaml` ke file itu, dan commit hasilnya. Catat keputusan ini di `db/README.md`.
- `server/internal/httpapi`: router chi, middleware request id, recoverer, logger slog, timeout; `GET /healthz`,
  `GET /readyz` (ping DB); penulis error sesuai `docs/API_CONTRACT.md` bagian 3.
- `db/apply-migrations.sh`: membuat `schema_migrations(version text primary key, applied_at timestamptz)`, menerapkan
  `db/migrations/*.sql` yang belum tercatat, berurutan, masing-masing dalam satu transaksi. `db/migrate.sh` memanggilnya
  setelah `schema.sql` dan sebelum `migrate.sql`; `db/reimport.sh` memanggilnya sebelum `reimport.sql` (database lama
  mungkin belum punya migrasi terbaru).
- `deploy/docker-compose.dev.yml`: PostgreSQL 16 untuk tes di port `55432`, data di `tmpfs`, `TZ=Asia/Jakarta`.
- `server/internal/testdb`: `testdb.New(t)` membuat database baru `TEMPLATE glorypos_template` dan menghapusnya saat
  `t.Cleanup`. Bila `TEST_DATABASE_URL` kosong, tes **gagal** dengan pesan jelas (bukan skip).
- `Makefile`: `fmt`, `vet`, `sqlc`, `test`, `test-db` (naikkan compose dev + buat template dari schema.sql + migrations),
  `check` (= gofmt -l kosong + vet + `sqlc diff` + test), `run`, `migrate-legacy LEGACY_DUMP=...`,
  `reimport-legacy LEGACY_DUMP=...`.

**Di luar lingkup:** endpoint bisnis, auth, Dockerfile produksi.

**Kriteria**
- [x] `make test-db && make check` hijau dari repo bersih.
- [x] `sqlc generate` berhasil (langsung atau lewat `make sqlc-schema`), dan `sqlc diff` bersih.
- [x] Tes: `/healthz` 200; `/readyz` 200 saat DB hidup dan 503 `unavailable` saat pool ditutup.
- [x] Tes: handler yang panic menghasilkan 500 berformat error kontrak dengan `request_id`, server tetap hidup.
- [x] Tes: `testdb.New` menghasilkan database berisi semua tabel `schema.sql` + migrations, terisolasi antar tes paralel.
- [x] `make migrate-legacy LEGACY_DUMP=<backup>` tetap lolos 23/23 cek dan mencatat versi di `schema_migrations`.
- [x] `make reimport-legacy LEGACY_DUMP=<backup yang sama>` lolos 23/23 dan ringkasannya menunjukkan selisih 0.

---

## Task 1.2 - Auth, user, CLI

**Lingkup**
- Migrasi `00002_auth_refresh_tokens.sql`: `auth_refresh_tokens(id, user_id, token_hash, expires_at, revoked_at,
  replaced_by, created_at, user_agent)`.
- Login bcrypt, access token JWT 15 menit (`sub`, `role`, `outlet_ids`), refresh token acak 32 byte (disimpan SHA-256),
  rotasi tiap refresh, deteksi pemakaian ulang (token lama dipakai lagi -> cabut semua token user itu).
- `must_reset_password = true`: login berhasil tapi token hanya boleh dipakai untuk `/auth/me` dan ganti password sendiri.
- Middleware: `RequireUser`, `RequireRole(...)`.
- Config: di `GLORYPOS_ENV=prod`, `GLORYPOS_JWT_SECRET` minimal 32 byte (gagal start bila kurang).
- Endpoint bagian Auth dan Users di kontrak.
- CLI: `glorypos user:set-password --username <u>` (baca password dari prompt tanpa echo atau `--password-stdin`,
  set `must_reset_password=false`), `glorypos user:create --username --full-name --role --outlet <code>`,
  `glorypos device:create --outlet <code> --code <K1> --name <...>` (stasiun kasir untuk nomor nota; tanpa token).
- Audit log: set/reset password, perubahan peran.

**Kriteria**
- [x] Tes: login benar, password salah, user tidak ada (pesan dan status sama: 401 `unauthenticated`), user nonaktif 403.
- [x] Tes: `must_reset_password` membatasi akses sesuai aturan di atas.
- [x] Tes: refresh berotasi; refresh token lama dipakai ulang mencabut semua sesi user.
- [x] Tes tabel peran x endpoint (O/A/S/P/C) untuk semua endpoint task ini.
- [x] Tes: JWT secret pendek di `prod` ditolak saat start.
- [x] Tes: serialisasi JSON user tidak pernah memuat `password_hash` atau `pin_hash`.
- [x] Uji manual pada DB hasil `migrate-legacy`: `user:set-password --username admin` lalu login berhasil.

---

## Task 1.3 - API data master

**Lingkup:** endpoint Outlets, Settings, data referensi, Partners, Items (termasuk `units`, `prices`, `components`,
`by-barcode`) sesuai kontrak; pencarian `q` (ILIKE pada `code`, `name`, `generic_name`, dan barcode); paging keyset;
`PUT` mengganti seluruh daftar (baris yang hilang di-soft-delete); `PATCH` wajib `updated_at` (409 `stale_write`);
pelanggaran unique index aktif = 409 `conflict` dengan `details[0].field`. Perubahan harga ditulis ke `audit_logs`.

**Kriteria**
- [x] Tes CRUD tiap resource termasuk soft delete lalu membuat ulang kode yang sama (harus berhasil).
- [x] Tes `stale_write` dan `conflict`.
- [x] Tes `PUT /items/{id}/prices` dengan harga global + override outlet + harga bertingkat (`min_qty`).
- [x] Tes `PUT /settings/{key}` untuk `outlet_id = null` dua kali menghasilkan satu baris (upsert `NULLS NOT DISTINCT`).
- [x] Tes `GET /items?q=` menemukan barang dari barcode dan dari zat aktif.
- [x] Tes: semua PUT/PATCH/DELETE dan semua peran (baca: semua; tulis: O,A,P; outlet: O; pengaturan global: O,A).
- [x] Uji manual pada DB hasil `migrate-legacy`: 1857 barang dikirim balik apa adanya lewat `PUT units` dan `PUT prices`
      (dan 1 racikan lewat `PUT components`) = 200, tanpa baris yang berubah dan tanpa audit palsu.

Catatan hasil: `GET /items?include=stock` dikerjakan di Task 1.5 (butuh `v_stock_balance`). 8 barang hasil migrasi iAbu
punya harga di satuan yang tidak terdaftar di barang itu (mis. NATUR E WHITE 32: harga di PCS, satuan hanya PAK);
API membiarkan baris lama itu agar barangnya tetap bisa diedit, tetapi baris baru wajib memakai satuan yang sah.

---

## Task 1.4 - Engine FIFO dan defisit (`shared/inventory`)

Kode murni tanpa DB, dipakai server di 1.5, 1.6, dan 1.7.
Juga buat `shared/money` (pembulatan) dan `shared/numbering` (format dan parse nomor nota).

**Fungsi minimal**
- `AllocateOut(batches []Batch, qty decimal.Decimal) (allocs []Allocation, deficit decimal.Decimal, err error)`:
  urut `ReceivedAt`, lalu `ID`; hanya batch `Remaining > 0`.
- `SettleDeficits(incoming Batch, deficits []Deficit) (settled []Settlement, leftover decimal.Decimal)`:
  defisit tertua (`OccurredAt`, lalu `ID`) dilunasi dulu.
- `PlanReturn(lineAllocs []Allocation, lineDeficit decimal.Decimal, qty decimal.Decimal) ReturnPlan`:
  kurangi defisit dulu, sisanya dikembalikan ke batch asal mulai dari alokasi terakhir.
- `ExpandCompound(qtyBase decimal.Decimal, components []Component) []Demand`.
- `LineCOGS(allocs, deficit, provisionalCost) (cogs decimal.Decimal, provisional bool)`.

**Kriteria (tes tabel, ditulis sebelum implementasi)**
- [x] Penjualan dalam satu batch, lintas tiga batch, tepat menghabiskan batch.
- [x] Defisit sebagian dan defisit penuh; HPP sementara memakai `provisionalCost`, bukan 0.
- [x] Urutan stabil bila `ReceivedAt` sama (berdasarkan `ID`).
- [x] Qty 0 atau negatif = error; batch dengan `Remaining` negatif di input = error.
- [x] `SettleDeficits` melunasi beberapa defisit dari nota berbeda, berurutan, dengan sisa batch benar.
- [x] `PlanReturn` untuk baris defisit penuh, campuran, dan tanpa defisit.
- [x] Racikan dengan dua bahan, salah satunya defisit.
- [x] Fuzz `FuzzAllocateOut`: jumlah alokasi + defisit = qty, tidak ada batch minus, total HPP = jumlah alokasi x cost.
- [x] `numbering`: format `UTM-K1-2611-00042`, parse kembali, tolak format salah.

---

## Task 1.5 - Posting penjualan, retur, void, baca stok

**Lingkup**
- Migrasi `00003_doc_sequences.sql`: `doc_sequences(outlet_id, prefix, period, last_value)`. Semua nomor dokumen
  dibuat server saat posting, dalam transaksi yang sama: penjualan dari stasiun kasir memakai `devices.code`
  (mis. `UTM-K1-2611-00042`), dokumen tanpa stasiun memakai `W`. `number` dari klien diabaikan.
- Service `sales.Post`: validasi (kontrak bagian 5), ekspansi racikan, kunci batch `FOR UPDATE` urut `item_id`,
  alokasi dengan `shared/inventory`, tulis `sales`, `sale_lines`, `sale_payments`, `stock_movements`, update
  `stock_batches`, isi `cogs`, `cogs_provisional`, `cogs_total`, `payment_status`.
- Idempotensi: `id` dari klien; POST ulang dengan id dan isi sama mengembalikan nota yang sudah ada (klik ganda atau
  jaringan putus di tengah tidak menggandakan nota).
- Retur (`type = return`) dan `sales.Void` (status `void`, mutasi balik ke batch asal, defisit di-soft-delete, audit log
  berisi alasan dan pelaku).
- Endpoint Sales dan Stock di kontrak, termasuk `GET /items?include=stock`.
- Keputusan lingkup: racikan tidak bisa diretur (koreksi lewat void); dokumen retur tidak bisa di-void; nota yang sudah
  punya retur atau pembayaran piutang tidak bisa di-void; retur tidak mengurangi piutang; harga jual tidak dicocokkan
  dengan daftar harga. Aturan lengkap di `docs/API_CONTRACT.md` bagian 8.
- Protokol penguncian stok ada di paket `server/internal/stock` (dipakai ulang Task 1.6 dan 1.7).

**Kriteria (tes integrasi PostgreSQL)**
- [x] HPP nota normal sama dengan hitungan manual dari fixture.
- [x] POST ulang id yang sama: satu nota, stok terpotong sekali; id sama isi berbeda = 409 `conflict`.
- [x] Nomor nota berurutan per stasiun per bulan (zona `outlets.timezone`), tanpa lompat atau ganda saat 20 posting
      bersamaan.
- [x] 50 kali dua goroutine menjual unit terakhir barang yang sama bersamaan: tidak ada batch minus, tepat satu defisit
      per putaran, tidak ada deadlock.
- [x] Dua nota berisi barang A,B dan B,A diposting bersamaan berulang kali tanpa deadlock.
- [x] Void mengembalikan `qty_remaining` persis seperti sebelum penjualan; void kedua = 422 `sale_already_void`.
- [x] Retur sebagian, retur melebihi sisa (ditolak), retur atas baris defisit (defisit berkurang, tidak ada `sale_return`
      tanpa batch).
- [x] Racikan memotong stok bahan dan HPP = jumlah HPP bahan.
- [x] Setelah setiap skenario: `stock_batches.qty_remaining` = jumlah `stock_movements` per batch, dan `v_stock_balance`
      konsisten (query invarian dijadikan helper tes).
- [x] Validasi: total tidak cocok, pembayaran tidak cocok, resep wajib untuk psikotropika/narkotika/OOT.
- [x] Tes: tabel peran x endpoint (`TestSalesStockRoleMatrix`) untuk semua endpoint nota dan stok; stok kosong tampil, kartu
      stok punya saldo berjalan, `include=stock`.
- [x] Mutasi pada tes konkurensi membuktikan tesnya bisa gagal: tanpa pengurutan kunci tes A..F/F..A gagal dengan `503`
      (deadlock PostgreSQL); tanpa kunci dan `FOR UPDATE` tes unit terakhir gagal dengan `500` (`CHECK qty_remaining >= 0`).
- [x] Uji manual pada DB hasil `migrate-legacy` (data iAbu): HPP nota baru (3 barang asli) sama dengan hitungan FIFO manual dari
      SQL; void mengembalikan stok persis; 60 retur atas baris nota iAbu = 201 semua; 25 void nota iAbu mengembalikan stok tepat;
      kelima invarian stok sama seperti sebelum uji.

Catatan hasil: stasiun `K1` hasil migrasi iAbu berstatus nonaktif (komputer lama), jadi tidak bisa dipakai menjual. Sebelum
go-live buat stasiun baru (`glorypos device:create --outlet UTM --code K2 --name "Kasir 1"`) atau aktifkan K1 (Task 1.9 mencatatnya
di checklist instalasi). Nomor nota baru dimulai dari 00001 per stasiun per bulan dan tidak bentrok dengan nomor lama iAbu.

---

## Task 1.6 - Pembelian dan pelunasan defisit

**Lingkup:** `purchases.Post`: batch per baris (`batch_no`, `expiry_date` wajib bila setting
`require_expiry_on_purchase`), mutasi `purchase`, `items.last_cost` = harga bersih per satuan dasar, lalu
`SettleDeficits` untuk outlet dan barang itu (update mutasi defisit, `sale_lines.cogs`, `sales.cogs_total`,
`cogs_provisional`). `payment_status` dari `paid_amount`. Void pembelian hanya bila semua batch-nya belum terpakai.
Endpoint Purchases di kontrak.
Keputusan lingkup: retur pembelian ikut dibangun (`type = return`, migrasi 00004), meski data iAbu tidak punya satu pun; diskon/pajak/biaya tingkat faktur tidak dialokasikan ke batch (seperti iAbu); faktur PBF
yang sama (pemasok + nomor) ditolak; urutan kunci diubah menjadi nomor -> kunci barang -> baris dokumen asal -> batch (lihat
CLAUDE.md), karena pelunasan defisit mengubah baris nota lama setelah memegang kunci barang.

**Kriteria**
- [x] Pembelian melunasi defisit dari dua nota berbeda; HPP kedua nota berubah dari biaya sementara ke biaya batch baru
      dan `cogs_provisional` mati.
- [x] Pembelian yang hanya melunasi sebagian defisit: sisa defisit tetap, flag tetap menyala pada baris yang belum lunas.
- [x] `last_cost` terhitung benar untuk satuan BOX isi 10 dengan diskon persen.
- [x] ED kosong ditolak saat setting aktif.
- [x] Void ditolak bila batch sudah terpakai, berhasil bila belum.
- [x] Retur pembelian: stok keluar dari batch asal pada biayanya, retur parsial berulang, batas qty/nilai kumulatif, ditolak bila batch
      sudah terjual (`batch_insufficient`), tidak bisa di-void, menahan void faktur asal; tes validasi, peran, replay, dan balapan vs penjualan.
- [x] Invarian stok tetap benar setelah semua skenario.
- [x] Tes: faktur ganda (id sama isi sama = 200, isi berbeda = 409, serentak = satu faktur), validasi lengkap, setting ED per outlet,
      pelunasan defisit bahan racikan, retur atas baris yang sudah dilunasi, peran (O,A,P / detail + S / void O,A).
- [x] Tes konkurensi terbukti bisa gagal lewat mutasi: pembelian tanpa kunci barang meninggalkan defisit padahal batch berisi
      (putaran pertama); retur dengan urutan kunci lama deadlock (503) melawan pembelian (putaran pertama).
- [x] Uji manual pada DB hasil `migrate-legacy`: barang nyata dijual melebihi stok (defisit 10), faktur 3 kemasan isi 10 diskon 5%
      menghasilkan HPP 1.900 per satuan dasar; HPP kedua nota berubah tepat, defisit 0, void faktur ditolak lalu berhasil setelah
      nota di-void, stok dan `last_cost` kembali persis, invarian stok bersih.

Catatan hasil: rumus HPP batch sama persis di 8.500 dari 8.537 batch iAbu; 21 sisanya beda < Rp0,001 (iAbu membulatkan harga
bersih ke 2-3 desimal), 16 lainnya anomali data lama (HPP diedit manual, satu batch berbiaya 0). 4.772 batch lama tidak punya ED,
jadi aturan ED wajib hanya berlaku untuk pembelian baru.

---

## Task 1.7 - Stok opname

**Lingkup:** endpoint Opname di kontrak. Saat baris dihitung, simpan `system_qty`
(stok saat `counted_at`). Finalisasi: selisih = `physical_qty - system_qty`; plus -> batch baru `opname_in`
(`unit_cost = last_cost`, `expiry_date` dari baris) lalu `SettleDeficits`; minus -> `AllocateOut` tipe `opname_out`
(kalau baris menyebut `batch_id`, potong batch itu). Opname final tidak bisa diubah. Audit log.

Catatan: minus yang tidak tertutup stok ditolak (`opname_exceeds_stock`), tidak menjadi defisit; ditambah `GET /opnames`
(daftar) agar penghitung bisa menemukan draft. Kontrak lengkap di API_CONTRACT bagian 10.

**Kriteria**
- [x] Opname plus, minus, dan nol; nilai `diff_value` = selisih x biaya.
- [x] Penjualan terjadi setelah `counted_at` tapi sebelum finalisasi: hasil akhir tetap benar.
- [x] Opname plus melunasi defisit yang ada.
- [x] Finalisasi kedua = 422 `opname_already_finalized`; edit baris setelah final ditolak.
- [x] `v_profit_monthly.stock_adjustment` bulan itu sama dengan total `diff_value`.
- [x] Tes balapan finalisasi vs penjualan. Mutasi: tanpa `SettleDeficits` dan tanpa cek stok kurang, tes gagal; tanpa
      `LockItems` tes tetap lolos (kebenaran jumlah dijaga kunci batch dan CHECK).

---

## Task 1.8 - Replikasi ke VPS + mode replica

**Lingkup**
- Logical replication PostgreSQL: PC apotek = publisher (`CREATE PUBLICATION glorypos_pub FOR ALL TABLES`),
  VPS = subscriber. Script di `deploy/replication/`: siapkan publisher (`wal_level=logical`,
  `max_slot_wal_keep_size` agar WAL tidak menumpuk tanpa batas bila VPS lama mati, user replikasi, `pg_hba` hanya
  dari IP Tailscale VPS), siapkan subscriber, dan cek status.
- Mode server `GLORYPOS_MODE=primary|replica` (default `primary`). Di `replica`, semua permintaan selain `GET`/`HEAD`
  ditolak 403 `forbidden` (`details[0].issue = read_only_replica`), kecuali `/auth/login`, `/auth/refresh`,
  `/auth/logout` (token sesi VPS ditulis lokal di VPS; id UUIDv7 tidak bentrok dengan baris dari PC apotek).
- `GET /replication/status` (O,A; hanya mode replica): waktu data terakhir diterima dan jeda, dari
  `pg_stat_subscription`. Dashboard memakainya untuk menampilkan "data per jam ...".
- Aturan migrasi skema dengan replikasi (tulis di `deploy/README.md`): terapkan ke VPS dulu, lalu PC apotek; bila ada
  tabel baru, `ALTER SUBSCRIPTION ... REFRESH PUBLICATION`. `db/apply-migrations.sh` tidak berubah.
- `deploy/docker-compose.dev.yml`: `wal_level=logical` agar replikasi bisa dites di mesin dev dan CI.

Keputusan: publikasi = daftar tabel `public` kecuali `schema_migrations` (bukan `FOR ALL TABLES`): catatan versi migrasi yang
sama bentrok di VPS apa pun urutannya (replikasi macet; dicoba di PostgreSQL dev), dan `publication-sync` ditambah untuk tabel baru.
Script satu file `replication.sh`; baris `pg_hba.conf` dicetak, tidak diedit otomatis (instalasi Windows di Task 1.9).
Tes "replica dimatikan" memakai `DISABLE` langganan (publisher dan subscriber satu cluster dev).

**Kriteria**
- [x] Tes script (dua database di PostgreSQL dev): data hasil migrasi legacy di primary tersalin penuh ke replica
      (jumlah baris per tabel sama), lalu penjualan baru di primary muncul di replica.
- [x] Tes script: replica dimatikan, primary tetap menerima transaksi, replica dinyalakan lagi lalu menyusul tanpa
      langkah manual.
- [x] Tes script: migrasi menambah kolom dan tabel baru dengan urutan replica dulu, primary kemudian; replikasi tetap
      jalan dan tabel baru ikut tersalin.
- [x] Tes: semua tabel `public` punya primary key (syarat replikasi UPDATE/DELETE).
- [x] Tes: di mode replica, tulis ditolak `read_only_replica`, baca dan login berhasil.
- [x] Tes: `/replication/status` menunjukkan jeda yang masuk akal saat replikasi jalan dan saat terhenti.

---

## Task 1.9 - Instalasi PC apotek + VPS, backup, uji asap

**Lingkup**
- **PC apotek (Windows 11):**
  - PostgreSQL 16 lewat installer resmi, **port 5433**: iAbu memakai PostgreSQL 8.4 di port 5432 dan tetap jalan
    sampai hari peralihan.
  - `glorypos.exe` (`GOOS=windows`) sebagai Windows service yang menyala saat boot. Pilih mekanismenya di task ini:
    `golang.org/x/sys/windows/svc` (dependensi baru, tanya dulu) atau pembungkus seperti WinSW.
  - Shortcut Chrome `--app=http://localhost:8080`. Tailscale + OpenSSH Server untuk akses developer.
  - `deploy/windows/update.ps1`: hentikan service, ganti exe, terapkan migrasi (VPS dulu), nyalakan lagi.
  - Checklist: cek RAM (minimal 8 GB) dan SSD, matikan sleep, atur active hours Windows Update, UPS.
- **VPS:** `deploy/Dockerfile` multi-stage (`GOWORK=off`, binary statis), `deploy/docker-compose.yml`: `db`
  (PostgreSQL 16 subscriber, limit 768 MB, `TZ=Asia/Jakarta`), `app` (mode replica, 512 MB), `caddy` (HTTPS otomatis,
  subdomain sendiri agar VPS bisa dipakai program lain). Tailscale di host.
- `deploy/backup.sh` di VPS: `pg_dump -Fc` harian dari replica, simpan 30 hari. Backup off-site tanpa memakai
  internet apotek.
- Stasiun kasir: stasiun `K1` hasil migrasi iAbu nonaktif; buat stasiun baru lewat `glorypos device:create` dan catat di
  checklist instalasi.
- `deploy/README.md`: instalasi dari nol (PC dan VPS), update, restore, hari peralihan dari iAbu
  (`reimport-legacy` terakhir, lalu iAbu berhenti dipakai).

**Kriteria**
- [ ] `docker compose config` valid; ketiga container sehat; limit memori terpasang.
- [ ] Restore backup ke database kosong berhasil dan `validate.sql` tetap 23/23.
- [ ] Uji asap di mesin dev (primary + replica): migrasi data Glory -> set password admin -> posting satu penjualan di
      primary -> muncul di replica -> `v_profit_monthly` dan `v_stock_balance` sama di kedua sisi. Dicatat di
      `deploy/README.md`.
- [ ] Uji di Windows (PC apotek atau VM): service menyala setelah restart, `update.ps1` berhasil, server tetap
      melayani saat internet dicabut.

---

## Catatan Fase 2 (halaman kasir), dibaca saat mulai Fase 2

- Kasir = halaman web Vue di `web/` (rute kasir), disajikan `glorypos.exe` di PC apotek. Tidak ada aplikasi desktop
  terpisah, tidak ada SQLite, tidak ada engine FIFO kedua.
- Butuh endpoint shift kasir (`cash_shifts` buka/tutup) dan login cepat dengan PIN; rancang di awal Fase 2.
- Pemindai barcode bekerja sebagai keyboard; cari barang lewat `GET /items/by-barcode/{barcode}`.
