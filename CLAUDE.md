# CLAUDE.md - Glory POS

Sistem apotek untuk Apotek Glory Farma (Jember), pengganti program iAbu.
Server Go + PostgreSQL berjalan di PC AIO apotek (Windows, satu-satunya komputer) sebagai **primary**: kasir dan admin
memakai browser ke localhost, jadi penjualan jalan walau internet putus. Database tersalin ke VPS lewat logical
replication PostgreSQL; VPS menjalankan server yang sama dalam mode **replica** (baca-saja) untuk dashboard owner dan
backup. Developer mengakses PC apotek lewat Tailscale. Skema siap multi-cabang, fiturnya belum.

Baca file ini sebelum menulis kode. Detail lain ada di file berikut; buka hanya bila task membutuhkannya:
- `db/schema.sql` - skema baseline (sumber kebenaran tabel, kolom, view). Jangan menebak nama kolom.
- `db/README.md` - pemetaan tabel iAbu -> Glory POS dan aturan migrasi.
- `docs/API_CONTRACT.md` - endpoint dan bentuk JSON. Semua nama field mengikuti file ini.
- `docs/PHASE_1_TASKS.md` - daftar task + kriteria selesai.

## Struktur repo (monorepo, go.work)

```
go.work            use ./shared ./server
db/                schema.sql (baseline), migrate.sh (migrasi pertama), reimport.sh (impor ulang iAbu masa uji),
                   legacy/*.sql (logika migrasi bersama), validate.sql, migrations/ (perubahan skema berikutnya)
shared/            module glorypos/shared  - kode tanpa I/O: tipe kontrak API, uang/qty, engine FIFO, format nomor nota
server/            module glorypos/server  - API chi + pgx + sqlc, CLI, laporan PDF/XLSX, menyajikan web/dist
web/               Vue 3 + Vite + Tailwind: halaman kasir (Fase 2) dan dashboard owner (Fase 3)
deploy/            VPS (Dockerfile, docker-compose.yml, Caddyfile), PC apotek (windows/), replikasi (replication/)
docs/              kontrak API, checklist task
```

- `shared` tidak boleh mengimpor `server`, dan tidak boleh menyentuh database, HTTP, atau file.
- `server` punya `replace glorypos/shared => ../shared` agar build tetap jalan dengan `GOWORK=off` (Dockerfile).
  Jangan hapus baris replace itu.
- `go:embed` tidak bisa membaca di luar folder modul. Build dashboard menyalin `web/dist` ke
  `server/internal/webui/dist` lewat Makefile sebelum `go build`.
- Nama modul `glorypos/...` sengaja tanpa domain. Bila repo dipublikasi, ganti serentak di go.mod, go.work, dan import.

## Stack yang dikunci

Jangan menambah atau mengganti dependensi di luar daftar ini tanpa bertanya dulu.

| Kebutuhan | Pilihan |
| --- | --- |
| Go | 1.24 (`go` directive di semua go.mod) |
| Router | `github.com/go-chi/chi/v5` (+ `chi/middleware`) |
| PostgreSQL | 16 di produksi; minimal 15 (skema memakai `NULLS NOT DISTINCT`) |
| Driver + pool | `github.com/jackc/pgx/v5`, `pgxpool` |
| Query | `sqlc` (engine postgresql, `sql_package: pgx/v5`), query di `server/internal/store/queries/*.sql` |
| Desimal | `github.com/shopspring/decimal` + `github.com/jackc/pgx-shopspring-decimal` (override sqlc `numeric`) |
| UUID | `github.com/google/uuid`, selalu `uuid.NewV7()` untuk id baru |
| Password/PIN | `golang.org/x/crypto/bcrypt` (cost 12); prompt CLI tanpa echo `golang.org/x/term` |
| Token | `github.com/golang-jwt/jwt/v5` (access token); refresh token = string acak, disimpan sebagai hash |
| Log | `log/slog` (JSON di produksi) |
| Excel / PDF | `github.com/xuri/excelize/v2` (pakai `StreamWriter` untuk laporan besar), `github.com/johnfercher/maroto/v2` |
| Migrasi skema | file SQL berurutan di `db/migrations/` + runner psql di `deploy/` (tanpa tool tambahan) |
| Web | Vue 3 + Vite + TypeScript + Tailwind |

## Aturan data (wajib)

1. **Uang dan qty tidak pernah `float64`.** Pakai `decimal.Decimal` di Go, `numeric` di DB, dan string di JSON
   (`"12500.00"`, `"1.000"`). Uang dibulatkan 2 desimal half-up per baris; `unit_cost` 4 desimal; qty 3 desimal.
2. **Waktu:** DB `timestamptz`, Go `time.Time` dalam UTC, JSON RFC 3339 dengan offset. "Tanggal bisnis"
   (hari ini, bulan laporan, YYMM nomor nota) dihitung dengan `outlets.timezone`, bukan zona waktu server.
   Database zona IANA ditanam di binary (`time/tzdata`) karena PC apotek Windows tidak punya.
   Di JSON, uang/qty/biaya memakai `api.Money`/`api.Qty`/`api.Cost` (string skala tetap, menolak angka JSON dan presisi berlebih).
3. **ID** dibuat oleh pembuat data (halaman web atau server) dengan UUIDv7. Server tidak mengganti id dari klien;
   POST ulang dengan id yang sama tidak menggandakan data.
4. **Kuantitas stok selalu satuan dasar** (`qty_base`). Baris transaksi menyimpan `qty`, `unit_id`,
   `conversion`, dan `qty_base = qty * conversion`.
5. **Soft delete** (`deleted_at`) hanya untuk data master. Transaksi yang sudah diposting tidak diedit dan tidak
   dihapus: koreksi lewat void (status `void` + mutasi balik + `audit_logs`) atau dokumen retur.
6. **Nomor nota** `{OUTLET}-{DEVICE}-{YYMM}-{urut 5 digit}`, mis. `UTM-K1-2611-00042`; `DEVICE` = kode stasiun kasir
   (`devices.code`) atau `W`. Urutan per stasiun per bulan, dibuat server saat posting dalam transaksi yang sama.
   Nomor tidak pernah dipakai ulang (unique penuh, termasuk dokumen void).
7. **Skema:** `db/schema.sql` adalah baseline dan tidak diedit lagi. Perubahan skema = file baru
   `db/migrations/NNNNN_deskripsi.sql` (mulai 00002), SQL murni, satu transaksi. `sqlc.yaml` membaca
   baseline + folder migrations. Jangan menyentuh `db/migrate.sql`, `db/reimport.sql`, atau `db/legacy/*.sql`
   kecuali task-nya tentang migrasi iAbu. Migrasi skema yang mengubah tabel yang diisi `db/legacy/*.sql`
   (mis. kolom NOT NULL baru) wajib ikut menyesuaikan file itu, lalu `make migrate-legacy` dan
   `make reimport-legacy` keduanya tetap lolos 23/23 cek.
8. **Data apotek tidak masuk repo.** Jangan commit file `.iAbu`, hasil `pg_dump`, atau CSV data nyata.
   Tes memakai fixture sintetis.

## Aturan stok dan HPP (wajib)

- **FIFO** per `(outlet_id, item_id)`, urut `received_at`, lalu `id`. HPP baris jual = jumlah `qty x unit_cost`
  dari batch yang terambil. Jangan ganti ke FEFO tanpa keputusan owner.
- **Engine FIFO** murni ada di `shared/inventory`; server membungkusnya dengan transaksi DB.
- **Penguncian** (paket `server/internal/stock`, jangan menulis ulang di tempat lain): urutan selalu nomor dokumen
  (`doc_sequences`) -> `stock.LockItems` (kunci transaksi per outlet+barang, urut `item_id`) -> baris dokumen asal bila
  ada (retur/void: `FOR UPDATE`; nota yang diubah pelunasan defisit) -> `Book.Load` (batch `FOR UPDATE`, urut FIFO).
  Kunci barang **harus mendahului** kunci baris dokumen: pembelian yang melunasi defisit mengubah baris nota lama setelah
  memegang kunci barang, jadi retur/void yang mengunci baris nota dulu akan deadlock dengannya. Kunci per barang juga
  diperlukan selain `FOR UPDATE` karena yang terakhir tidak menjaga saat belum ada batch sama sekali (defisit vs pelunasan).
  Tes yang menjaga urutan ini harus tetap gagal bila urutan dibalik atau kunci dibuang: `TestConcurrentLockOrdering`,
  `TestConcurrentSellLastUnit`, `TestPurchaseRacingSaleLeavesNoStrandedDeficit`, `TestPurchaseSettlementVsReturnNoDeadlock`.
- **Batch tidak pernah minus** (`CHECK qty_remaining >= 0`). Qty yang tidak tertutup batch = **defisit**: mutasi keluar
  dengan `batch_id NULL`, `unit_cost = items.last_cost` (bukan 0), dan `sale_lines.cogs_provisional = true`.
  Penjualan tidak pernah ditolak karena stok kurang.
- **HPP pembelian:** `unit_cost` batch = harga x (1 - diskon%) / konversi per satuan dasar (4 desimal, tanpa pajak);
  `items.last_cost` mengikuti pembelian terbaru menurut tanggal.
  Retur pembelian mengeluarkan stok dari batch faktur asal pada biaya batch itu (mutasi `purchase_return`); tidak menyentuh
  defisit maupun `last_cost`.
- **Pelunasan defisit:** saat batch baru masuk (pembelian, opname plus, transfer masuk), alokasikan defisit tertua
  dulu ke batch itu. Isi `batch_id`, perbarui `unit_cost`, `sale_lines.cogs`, `sales.cogs_total`, dan matikan
  `cogs_provisional` bila barisnya sudah tertutup penuh.
- **Retur atas baris yang masih defisit:** kurangi `qty_base` mutasi defisitnya (soft delete bila nol). Jangan membuat
  `sale_return` tanpa batch karena tidak terbaca `v_stock_balance`.
- **Racikan** (`items.kind = 'compound'`): tidak punya batch; FIFO dijalankan pada tiap `item_components.component_id`
  sebanyak `qty_base x komposisi`, HPP baris = jumlah HPP bahan.
- `stock_batches.qty_remaining` hanya diubah oleh engine stok, dan selalu sama dengan jumlah mutasinya.

## Aturan replikasi (wajib)

- **Satu tempat menulis:** PC apotek (`GLORYPOS_MODE=primary`). VPS (`GLORYPOS_MODE=replica`) hanya membaca; server
  menolak tulis di sana kecuali sesi login. Jangan menulis kode sync buatan sendiri; salinan ke VPS = logical
  replication PostgreSQL. Publikasi = daftar tabel `public` kecuali `schema_migrations` (dibuat `deploy/replication/replication.sh`;
  `FOR ALL TABLES` tidak dipakai karena `schema_migrations` bentrok di VPS apa pun urutan migrasinya).
- **Setiap tabel wajib punya primary key** (syarat replikasi UPDATE/DELETE). Ada tesnya.
- **Urutan migrasi skema:** VPS dulu, lalu PC apotek; tabel baru butuh `replication.sh publication-sync` (PC apotek) lalu
  `subscriber-refresh` (VPS). Lihat `deploy/README.md`.
  Migrasi tidak boleh bergantung pada data yang hanya ada di salah satu sisi.
- Sisa rancangan sync lama di baseline (`sync_txid`, `rev`, `sync_watermark()`, `v_sync_users`, `sync_batches`,
  `devices.token_hash`/`last_pull_txid`) tidak dipakai. Jangan membangun fitur di atasnya; baseline tidak diedit.
- `password_hash` dan `pin_hash` tidak pernah keluar lewat API.

## Keamanan dan peran

Peran: `owner`, `admin`, `supervisor`, `pharmacist`, `cashier`. Cek peran di middleware, cek outlet di service.
Password lama iAbu tidak dimigrasi; login pertama memakai `glorypos user:set-password --username <u>`.
Aksi sensitif (void, ubah harga, finalisasi opname, reset password) wajib menulis `audit_logs`.

## Cara kerja

- **Satu sesi = satu task** dari `docs/PHASE_1_TASKS.md`. Baca task itu, kerjakan hanya lingkupnya, centang kriterianya.
- **Logika sensitif ditulis tes dulu** (FIFO, defisit, retur, racikan, nomor nota, idempotensi, mode replica), baru implementasinya.
- Tes integrasi memakai PostgreSQL nyata (`TEST_DATABASE_URL`, disiapkan `make test-db`); tiap tes membuat database
  dari template berisi `schema.sql` + migrations. Jangan mock database untuk logika stok atau replikasi.
- Error dibungkus `fmt.Errorf("...: %w", err)`; handler tidak boleh panic; respons error mengikuti `docs/API_CONTRACT.md`.
- **Alur error:** service mengembalikan `*apperr.Error` (`apperr.Validation`, `apperr.BusinessRule`, `apperr.New(code, ...)`)
  untuk kegagalan yang ditujukan ke klien; error lain (DB, bug) dikembalikan apa adanya. Handler bertipe
  `httpapi.HandlerFunc` dan cukup `return err`: `httpapi.Fail` memetakan kode ke status, mencatat penyebab 5xx, dan
  tidak pernah mengirim pesan internal ke klien. Jangan menulis JSON error sendiri. Badan permintaan dibaca dengan
  `httpapi.DecodeJSON`. Log memakai `log.InfoContext(ctx, ...)` agar `request_id` ikut otomatis; jangan mencatat
  password, PIN, token, atau badan permintaan.
- Komentar kode dan pesan commit boleh bahasa Indonesia. Pesan commit: `task 1.3: engine FIFO dan defisit`.

## Verifikasi (tersedia setelah Task 1.1)

Jangan anggap task selesai sebelum semua perintah yang relevan lulus tanpa error:

```bash
make check        # = gofmt -l (harus kosong) + go vet + sqlc diff + go test -race -count=1 (shared, server) + tes script db/
make test-db      # menyalakan PostgreSQL tes di docker (port 55432) dan menyiapkan database template
make migrate-legacy LEGACY_DUMP=/path/backup.iAbu   # opsional: migrasi iAbu pertama + validasi 23 cek
make reimport-legacy LEGACY_DUMP=/path/backup.iAbu  # opsional: impor ulang ke DB yang sudah ada + validasi
GOOS=windows GOARCH=amd64 go build ./server/cmd/glorypos  # binary PC apotek, mulai Task 1.9
cd web && npm ci && npm run build                         # mulai Fase 2
```

Bila sebuah perintah gagal karena hal di luar task (mis. tool belum terpasang), laporkan, jangan diakali.
