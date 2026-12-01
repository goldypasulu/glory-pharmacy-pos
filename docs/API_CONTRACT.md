# API Contract - Glory POS v1

Kontrak ini mengikat server (`server/`) dan halaman web (`web/`: kasir dan dashboard). Tipe Go untuk payload tinggal
di `shared/api`. Mengubah kontrak = ubah file ini dulu, baru kode.

Server yang sama berjalan dalam dua mode (`GLORYPOS_MODE`): `primary` di PC apotek (semua endpoint) dan `replica` di
VPS (baca-saja; selain `GET`/`HEAD` ditolak 403 `forbidden` dengan `details[0].issue = read_only_replica`, kecuali
`/auth/login`, `/auth/refresh`, `/auth/logout`).

## 1. Konvensi

- Base URL: `/api/v1`. JSON UTF-8. Nama field = nama kolom di `db/schema.sql` (snake_case).
- **Tipe nilai**

  | Data | Format JSON | Contoh |
  | --- | --- | --- |
  | id | string UUID (v7 untuk id baru) | `"01936f3a-8c2e-7b41-9a0e-2f1d4c5b6a70"` |
  | uang | string desimal 2 angka | `"12500.00"` |
  | qty, conversion | string desimal 3 angka | `"1.000"` |
  | unit_cost | string desimal 4 angka | `"2828.0000"` |
  | persen diskon | string desimal | `"2.5000"` |
  | timestamp | RFC 3339 dengan offset | `"2026-11-19T14:16:00+07:00"` |
  | tanggal | `YYYY-MM-DD` | `"2027-03-31"` |
  | enum | string sesuai tipe enum di schema | `"pos"`, `"cash"` |
  | null | `null` (bukan string kosong) | |

- **Kolom yang tidak pernah dikirim:** `users.password_hash`, `users.pin_hash`, `devices.token_hash`.
- **Kolom hitungan server** diabaikan bila dikirim klien: `cogs`, `cogs_total`, `cogs_provisional`, `credit_paid`,
  `payment_status`, `status` (kecuali lewat aksi void), `number` penjualan, `synced_at`, `sync_txid`, `rev`, `created_at`,
  `updated_at`.
- **Daftar (list):** `?limit=50&cursor=<opaque>`; respons `{"data": [...], "next_cursor": "..." | null}`.
  Pencarian `?q=`. Baris soft-delete tidak ikut kecuali `?include_deleted=true` (peran admin/owner).
- **Membuat dokumen:** klien mengirim `id` (UUIDv7). POST ulang dengan id dan isi sama = `200` dengan data yang ada;
  id sama tapi isi berbeda = `409 conflict`.
- **Mengubah master:** body PATCH wajib membawa `updated_at` versi yang diedit; bila sudah berubah = `409 stale_write`.

## 2. Autentikasi

Semua klien (halaman kasir dan dashboard) memakai `Authorization: Bearer <access_token>` dari `POST /auth/login`
(JWT 15 menit, diperbarui lewat `/auth/refresh`). `cashier_id` penjualan = user dari token, bukan dari body.

**Login dan refresh** mengembalikan:

```json
{
  "access_token": "<jwt>", "access_expires_at": "2026-11-21T01:15:00Z",
  "refresh_token": "<acak base64url>", "refresh_expires_at": "2026-12-21T01:00:00Z",
  "user": { "...objek user (bagian 6)..." }
}
```

- Login gagal karena username tidak ada, password salah, atau user belum punya password = `401 unauthenticated` dengan
  pesan yang sama. User nonaktif dengan password benar = `403 forbidden` (`details[0].issue = user_inactive`).
- Refresh token berumur 30 hari dan **dirotasi**: setiap refresh menerbitkan pasangan baru dan mencabut yang lama.
  Token lama yang dipakai lagi dianggap bocor: semua sesi user itu dicabut (`401`). Klien wajib menjalankan refresh
  satu per satu (jangan dua tab refresh bersamaan dengan token yang sama). Peran, outlet, dan status aktif dibaca
  ulang dari database saat refresh.
- Access token kedaluwarsa = `401 token_expired` (cukup refresh); token rusak = `401 unauthenticated` (login ulang).
- `must_reset_password = true`: token hanya diterima di `GET /auth/me`, `POST /auth/logout`, dan
  `PUT /users/{id-sendiri}/password`; endpoint lain = `403 forbidden` (`details[0].issue = password_reset_required`).
  Setelah ganti password, panggil `/auth/refresh` untuk token tanpa batasan.
- Perlindungan akun: admin tidak bisa membuat, mengubah, atau mengganti password/PIN akun owner, dan tidak bisa
  memberi peran owner. Tidak ada yang bisa mengubah peran atau menonaktifkan akunnya sendiri
  (`422`, `details[0].issue = self_lockout`). Menonaktifkan user atau mereset passwordnya mencabut semua sesinya.
- Password 8-72 byte; PIN tepat 6 digit.

## 3. Format error

```json
{
  "error": {
    "code": "validation_failed",
    "message": "Total pembayaran tidak sama dengan total nota",
    "details": [{"field": "payments", "issue": "sum_mismatch", "expected": "32000.00", "actual": "30000.00"}],
    "retryable": false,
    "request_id": "01936f3b-0f1a-7c22-8d4e-5a6b7c8d9e0f"
  }
}
```

| HTTP | code | Arti |
| --- | --- | --- |
| 400 | `bad_request`, `validation_failed` | JSON rusak / isi tidak valid (`details` per field, path gaya `lines[0].qty`) |
| 401 | `unauthenticated`, `token_expired` | token tidak ada, salah, atau kedaluwarsa |
| 403 | `forbidden`, `outlet_forbidden` | peran atau outlet tidak berhak, tulis ke server replica |
| 404 | `not_found` | |
| 409 | `conflict`, `stale_write`, `duplicate_number` | id/nomor bentrok, versi master usang |
| 413 | `payload_too_large` | badan permintaan melebihi batas (default 1 MB) |
| 422 | `business_rule` | aturan bisnis, mis. `opname_already_finalized`, `sale_already_void` (di `details[0].issue`) |
| 429 | `rate_limited` | |
| 500 | `internal` | `retryable: true` |
| 503 | `unavailable` | maintenance / DB tidak siap, `retryable: true` |

## 4. Daftar endpoint

Peran: O=owner, A=admin, S=supervisor, P=pharmacist, C=cashier. Kolom Task = task pertama yang wajib
menyediakannya (lihat `docs/PHASE_1_TASKS.md`); task 3.x = Fase 3.

| Method | Path | Peran | Task | Keterangan |
| --- | --- | --- | --- | --- |
| GET | `/healthz`, `/readyz` | publik | 1.1 | hidup / DB siap |
| POST | `/auth/login` | publik | 1.2 | `{username, password}` -> token + user |
| POST | `/auth/refresh` | publik | 1.2 | `{refresh_token}` -> token baru (refresh token dirotasi) |
| POST | `/auth/logout` | semua | 1.2 | `{refresh_token}` -> `204`; cabut refresh token milik sendiri |
| GET | `/auth/me` | semua | 1.2 | user + daftar outlet |
| GET/POST | `/users` | O,A | 1.2 | GET `?q=&include_deleted=`; POST `{id?, username, full_name, role, outlet_ids, password?}` -> `201`; password awal wajib diganti saat login |
| PATCH | `/users/{id}` | O,A | 1.2 | `{updated_at, full_name?, role?, is_active?, outlet_ids?}`; perubahan peran dicatat di audit log |
| PUT | `/users/{id}/password` | O,A (atau diri sendiri) | 1.2 | `{password, current_password}` -> `204`; `current_password` wajib untuk diri sendiri; dari O,A = password sementara (wajib ganti); audit log |
| PUT | `/users/{id}/pin` | O,A,S (atau diri sendiri) | 1.2 | `{pin}` 6 digit -> `204`; supervisor hanya untuk kasir dan apoteker |
| GET/POST/PATCH | `/outlets`, `/outlets/{id}` | O | 1.3 | tanpa DELETE: nonaktifkan lewat `is_active`; kode outlet tidak bisa diubah |
| GET | `/settings?outlet_id=` | semua | 1.3 | `{data:[{outlet_id, key, value, updated_at}]}`; gabungan global + override outlet (`outlet_id` null = nilai global) |
| PUT | `/settings/{key}` | O,A | 1.3 | `{outlet_id \| null, value}` -> upsert, satu baris per (outlet, key); audit log |
| GET/POST/PATCH/DELETE | `/units`, `/item-groups`, `/item-categories`, `/brands`, `/expense-categories` | baca semua; tulis O,A,P | 1.3 | data referensi; DELETE = soft delete |
| GET/POST/PATCH/DELETE | `/partners?type=` | baca semua; tulis O,A,P | 1.3 | supplier, customer, doctor, sales |
| GET | `/items?q=&group_id=&category_id=&is_active=` | semua | 1.3 | `q` cocok ke `code`, `name`, `generic_name`, barcode; `?include=stock&outlet_id=` menambah `stock: {qty, value}` (juga di `GET /items/{id}`) |
| GET | `/items/{id}` | semua | 1.3 | termasuk `units`, `prices`, `components` |
| GET | `/items/by-barcode/{barcode}` | semua | 1.3 | respons sama dengan `GET /items/{id}`; 404 bila tidak ada |
| POST/PATCH/DELETE | `/items`, `/items/{id}` | O,A,P | 1.3 | POST membuat satuan dasar otomatis; `kind` dan `base_unit_id` tidak bisa diubah; DELETE ditolak bila masih ada stok |
| PUT | `/items/{id}/units` | O,A,P | 1.3 | `{units:[{unit_id, conversion, is_base, barcode}]}` ganti seluruh daftar (yang hilang di-soft-delete); respons = item lengkap |
| PUT | `/items/{id}/prices` | O,A,P | 1.3 | `{prices:[{unit_id, outlet_id, price_level, min_qty, price}]}` ganti seluruh daftar; perubahan dicatat di audit log (`price_change`) |
| PUT | `/items/{id}/components` | O,A,P | 1.3 | `{components:[{component_id, qty_base}]}` komposisi racikan (hanya `kind=compound`) |
| GET/POST | `/purchases` | O,A,P | 1.6 | GET `?outlet_id=&from=&to=&supplier_id=&status=&q=&limit=&cursor=` (`outlet_id` wajib, terbaru dulu); POST = faktur PBF (`201` dibuat, `200` pengulangan persis); lihat bagian 9 |
| GET | `/purchases/{id}` | O,A,P,S | 1.6 | faktur + `lines[].batch_id` |
| POST | `/purchases/{id}/void` | O,A | 1.6 | `{reason}` -> faktur (status `void`); ditolak bila batch-nya sudah terpakai; audit log |
| GET | `/sales?outlet_id=&from=&to=&type=&status=&cashier_id=&q=` | O,A,S,P | 1.5 | `outlet_id` wajib; nota terbaru dulu; `from`/`to` tanggal bisnis (YYYY-MM-DD, inklusif, zona waktu outlet), default 30 hari terakhir; `q` = potongan nomor |
| GET | `/sales/{id}` | O,A,S,P | 1.5 | termasuk `lines`, `payments` |
| POST | `/sales` | O,A,S,P,C | 1.5 | `201` nota dibuat, `200` pengulangan persis dari nota yang sama; kasir hanya `pos`; lihat bagian 5 |
| POST | `/sales/{id}/void` | O,A,S | 1.5 | `{reason}` -> nota (status `void`); audit log; lihat bagian 8 |
| GET | `/stock/balances?outlet_id=&q=&low=&limit=&cursor=` | semua | 1.5 | semua barang `stock` (stok 0 ikut tampil), urut nama; `low=true` = stok <= `min_stock`; qty dan nilai dari `v_stock_balance` (defisit mengurangi) |
| GET | `/stock/batches?outlet_id=&item_id=&include_empty=` | semua | 1.5 | `item_id` wajib; batch yang masih berisi, urutan FIFO |
| GET | `/stock/card?outlet_id=&item_id=&from=&to=` | O,A,S,P | 1.5 | `from`/`to` wajib (maks 366 hari); `{opening_qty, closing_qty, entries[]}` dengan `balance_after` berjalan; `deficit: true` = mutasi keluar tanpa batch |
| GET | `/stock/deficits?outlet_id=` | O,A,S,P | 1.5 | barang terjual saat stok sistem habis (HPP sementara = `last_cost`) |
| GET | `/stock/expiry?outlet_id=&status=` | semua | 1.5 | batch berisi, terdekat kedaluwarsa dulu; `status` = `expired\|lt_1_month\|lt_3_months\|lt_6_months\|ok\|unknown` |
| GET | `/opnames?outlet_id=&status=` | O,A,S,P | 1.7 | 100 terbaru, tanpa baris hitung |
| POST | `/opnames` | O,A,S,P | 1.7 | `{id, outlet_id, scope_note}` -> draft; nomor dari server |
| GET | `/opnames/{id}` | O,A,S,P | 1.7 | |
| PUT | `/opnames/{id}/lines` | O,A,S,P,C | 1.7 | upsert baris hitung (id baris dari klien) |
| POST | `/opnames/{id}/finalize` | O,A,S | 1.7 | buat mutasi opname, lunasi defisit bila ada; audit log |
| GET | `/replication/status` | O,A | 1.8 | hanya mode replica (di primary 404): `{active, data_as_of, lag_seconds}` |
| GET/POST/PATCH/DELETE | `/expenses` | O,A | 3.x | biaya operasional |
| POST | `/debt-payments` | O,A | 3.x | `{kind, partner_id, paid_at, method, amount, allocations[]}` |
| GET | `/reports/{name}?outlet_id=&from=&to=&format=json\|pdf\|xlsx` | O,A | 3.x | `sales-daily`, `profit-monthly`, `stock-expiry`, `low-stock`, `stock-card`, `opname`, `receivables` |
| GET | `/exports/{id}` | O,A | 3.x | laporan besar: 202 + polling, lalu tautan unduh |

## 5. `POST /sales`

Satu nota per permintaan, diposting dalam satu transaksi DB. Server membuat `number` dari `device_id` (stasiun kasir;
`null` = kode `W`), mengisi `cashier_id` dari token, dan menghitung HPP.

**Contoh body**

```json
{
  "id": "<uuid>",
  "outlet_id": "<uuid>",
  "device_id": "<uuid>",
  "type": "pos",
  "occurred_at": "2026-11-19T14:16:00+07:00",
  "shift_id": null,
  "customer_id": null,
  "doctor_id": null,
  "prescription_no": null,
  "patient_name": null, "patient_address": null, "patient_phone": null,
  "ref_sale_id": null,
  "subtotal": "32000.00", "discount": "0.00", "tax": "0.00", "other_cost": "0.00", "rounding": "0.00",
  "total": "32000.00",
  "cash_tendered": "50000.00", "change_amount": "18000.00",
  "credit_amount": "0.00", "due_date": null,
  "notes": null,
  "lines": [
    {"id": "<uuid>", "line_no": 1, "item_id": "<uuid>", "unit_id": "<uuid>",
     "qty": "2.000", "conversion": "1.000", "qty_base": "2.000",
     "price": "3000.00", "discount_pct": "0.0000", "discount_amount": "0.00", "tax": "0.00",
     "total": "6000.00", "ref_line_id": null}
  ],
  "payments": [
    {"id": "<uuid>", "method": "cash", "amount": "32000.00", "reference": null}
  ]
}
```

**Validasi server (gagal = 400 `validation_failed`)**
- `qty_base = qty x conversion`; `line.total = round2(qty x price - discount_amount + tax)`.
- `subtotal = sum(lines.total)`; `total = subtotal - discount + tax + other_cost + rounding`.
- `sum(payments.amount) = total`; pembayaran `cash` = `cash_tendered - change_amount`; `credit_amount` = jumlah payment `credit`.
- `type = return` wajib `ref_sale_id`, tiap baris wajib `ref_line_id`, qty retur tidak melebihi qty asal dikurangi retur sebelumnya.
- Barang `drug_class` `psikotropika` / `narkotika` / `oot` dengan `requires_prescription` wajib `prescription_no` dan `patient_name`.
- Stok kurang **tidak** membuat record ditolak (menjadi defisit).

**Respons:** objek `sale` lengkap (bagian 6) termasuk `number`, `cogs_total`, dan `lines[].cogs` / `cogs_provisional`.
`201` bila nota dibuat. POST ulang dengan `id` dan isi sama persis (klik ganda, jaringan putus di tengah) = `200` dengan nota
yang sudah ada, tanpa memotong stok lagi dan tanpa menghabiskan nomor; `id` sama tetapi isi berbeda = `409 conflict`
(`details[0].field = "id"`). Yang dibandingkan adalah isi nota (header, baris, pembayaran), bukan `id` baris atau `number`.

## 6. Objek master di endpoint web

Bentuk objek = kolom tabel di `db/schema.sql` tanpa kolom rahasia, ditambah relasi tertanam:

- `item` = kolom `items` + `units: [item_units]` + `prices: [item_prices]` + `components: [item_components]`
  + `stock: {qty, value}` bila diminta dengan `?include=stock&outlet_id=`.
- `sale` = kolom `sales` + `lines: [sale_lines]` + `payments: [sale_payments]`.
- `purchase` = kolom `purchases` + `lines: [purchase_lines]`.
- `opname` = kolom `stock_opnames` + `lines: [stock_opname_lines]`.
- `user` = `id, username, full_name, role, must_reset_password, is_active, legacy_ref, created_at, updated_at,
  deleted_at` + `has_pin: bool` + `outlet_ids: [uuid]`. Tidak pernah memuat `password_hash` atau `pin_hash`.
- `device` (stasiun kasir) = kolom `devices` tanpa `token_hash`.

## 7. Aturan data master (Task 1.3)

- **Tipe nilai:** uang selalu string 2 desimal, qty dan konversi 3 desimal, biaya 4 desimal. Angka JSON (`1000`) ditolak
  (`400 validation_failed`), begitu juga presisi berlebih (`"10.005"` untuk uang): server tidak membulatkan diam-diam.
- **Daftar:** urut `name` lalu `id`, paging keyset (`next_cursor` buram), `limit` 1-200 (default 50). `q` = mencari
  teks sebagian tanpa peka huruf besar; `%` dan `_` dicari harfiah. `include_deleted=true` hanya untuk owner/admin (403).
  `/outlets` mengembalikan semua outlet tanpa paging.
- **PATCH:** wajib `updated_at` dari data yang diedit (`409 stale_write` bila usang). Field yang tidak dikirim tidak
  berubah; untuk kolom yang boleh kosong, `null` berarti kosongkan.
- **POST:** `id` opsional (UUIDv7 dibuat server bila kosong). `id` yang sudah ada = `409 conflict` (`details[0].field = "id"`).
  Pelanggaran unik = `409 conflict` dengan `details[0].field` (`code`, `name`, `barcode`, ...); data rujukan yang tidak
  ada (grup, satuan, outlet, ...) = `400 validation_failed` dengan field-nya dan `issue = not_found`.
- **DELETE** = soft delete; nama atau kode yang sama boleh dipakai lagi sesudahnya. Ditolak `422 business_rule`:
  `in_use` (data referensi masih dipakai barang aktif; partner masih jadi supplier utama), `default_walkin`
  (pelanggan UMUM), `item_has_stock`, `item_is_component`. Menghapus barang ikut menghapus satuan, harga, dan
  komposisinya (barcode-nya bebas dipakai lagi).
- **Satuan barang:** tepat satu satuan dasar (`is_base`, `unit_id = base_unit_id`, `conversion = 1`); barcode unik antar
  barang. Satuan yang masih punya harga tidak bisa dibuang (`422 unit_has_prices`): ubah harga dulu.
- **Harga:** kunci = (`unit_id`, `outlet_id`, `price_level`, `min_qty`); `outlet_id` null = semua outlet; `price_level`
  disimpan huruf kecil. Pemilihan harga saat menjual (override outlet, bertingkat) adalah urusan Task 1.5.
- **Racikan:** bahan harus barang `kind=stock`; racikan tidak bersarang; `qty_base` = jumlah satuan dasar bahan per 1
  satuan dasar racikan.
- **Pengaturan:** `outlet_id` hanya untuk outlet milik pemanggil (owner: semua); selain itu `403 outlet_forbidden`.
  Nilai global hanya O,A.

## 8. Aturan nota dan stok (Task 1.5)

- **Server yang menentukan:** `number` (`{OUTLET}-{DEVICE}-{YYMM}-{urut}`, YYMM menurut zona waktu outlet dari `occurred_at`),
  `cashier_id` (= pemilik token), HPP, `payment_status`, `status`. Nilai dari klien untuk kolom itu diabaikan.
  Server tidak mencocokkan `price` dengan daftar harga; yang diperiksa adalah aritmatika nota.
- **Validasi (`400 validation_failed`, `details[].field` bergaya `lines[0].qty`):**
  - hitungan: `subtotal`, `total`, `lines[i].total`, `lines[i].qty_base` (`sum_mismatch`, `total_mismatch`, `qty_base_mismatch`),
    jumlah `payments` = `total`, tunai = `cash_tendered - change_amount` (`cash_mismatch`), `credit_amount` = jumlah pembayaran `credit`;
  - barang: ada, aktif, boleh dijual (`not_sellable`), satuan milik barang dengan `conversion` yang sama dengan data barang
    (`not_item_unit`, `conversion_mismatch`), racikan harus punya komposisi (`compound_without_components`);
  - `credit_amount > 0` butuh `customer_id` dan `due_date` (`required_for_credit`);
  - barang psikotropika/narkotika/OOT yang `requires_prescription` butuh `prescription_no` dan `patient_name`
    (`required_for_controlled_drug`);
  - `device_id` harus stasiun aktif milik outlet itu; `outlet_id` harus outlet milik pemanggil (`403 outlet_forbidden`);
    `occurred_at` tidak lebih dari 24 jam ke depan.
- **Stok:** FIFO per (outlet, barang). Stok kurang tidak menolak nota: sisanya jadi mutasi defisit (`batch_id` null) pada
  `items.last_cost`, dan `lines[].cogs_provisional = true`. Racikan memotong stok bahan; HPP baris = jumlah HPP bahan.
  Barang `service` / `non_stock` tidak membuat mutasi.
- **Retur** (`type = return`, `ref_sale_id` = nota `pos`/`invoice` yang masih `posted`; tiap baris `ref_line_id`, barang sama,
  satu baris retur per baris asal): stok kembali ke batch asal mulai dari alokasi terakhir; bagian yang dulu defisit mengurangi
  mutasi defisitnya. `cash_tendered`, `change_amount`, `credit_amount` wajib 0; `payments` = uang yang dikembalikan.
  Aturan bisnis (`422`): `return_exceeds_sold` (qty kumulatif melebihi qty asal), `refund_exceeds_sold` (uang kembali kumulatif
  melebihi `total` baris asal), `ref_sale_not_returnable` (nota asal retur atau void), `compound_not_returnable` (racikan tidak
  bisa diretur; gunakan void). Kasir tidak boleh membuat retur atau faktur (`403`). Retur tidak mengurangi piutang nota kredit.
- **Void** (`POST /sales/{id}/void`): mutasi nota dihapus (soft delete), qty kembali persis ke batch asalnya, defisitnya
  hilang, status `void`, dan `audit_logs` memuat alasan dan pelaku. `422`: `sale_already_void`, `return_not_voidable`
  (dokumen retur tidak bisa di-void), `sale_has_returns` (retur sisanya), `sale_has_payments` (`credit_paid > 0`).
  Nota yang sudah void tetap bisa dibaca (`GET /sales/{id}`) dan tampil di daftar dengan `status = void`.

## 9. Aturan pembelian (Task 1.6)

- **Server yang menentukan:** `number` (`{OUTLET}-BL-{YYMM}-{urut}`, mis. `UTM-BL-2611-00001`, urutan sendiri per bulan),
  `created_by` (= pemilik token), `status`, `payment_status` (`paid_amount` >= `total` = `paid`; > 0 = `partial`; selain itu `unpaid`).
  `due_date` kosong dan belum lunas: diturunkan dari `payment_term_days` pemasok (bila > 0).
- **Rumus** (sama dengan data iAbu): `lines[].total = round2(qty x price x (1 - discount_pct/100) + tax)`;
  `subtotal = jumlah total baris`; `total = subtotal - discount + tax + other_cost`; `paid_amount <= total`. HPP batch per satuan
  dasar = `price x (1 - discount_pct/100) / conversion`, dibulatkan 4 desimal, tanpa pajak. Diskon, pajak, dan biaya tingkat
  faktur tidak dibebankan ke batch. `price` per satuan baris (`unit_id`) dalam string 4 desimal.
- **Validasi (`400`):** pemasok harus `supplier` (`not_found`); barang `kind = stock`, aktif (`not_purchasable`, `not_active`);
  satuan dan `conversion` sama dengan data barang; `expiry_date` (YYYY-MM-DD) wajib selama setting `require_expiry_on_purchase`
  bukan `false` (override outlet menang; bila setting belum ada = wajib) dan tidak boleh sebelum tanggal faktur
  (`before_purchase_date`); `occurred_at` tidak lebih dari 24 jam ke depan.
- **Faktur ganda:** pemasok + `supplier_invoice_no` yang sama dengan faktur yang masih berlaku = `409 conflict`
  (`details[0].field = "supplier_invoice_no"`). Setelah faktur itu di-void, nomornya boleh dimasukkan lagi.
- **Efek stok:** satu batch per baris (`received_at` = `occurred_at`, `qty_in` = `qty_base`) dan satu mutasi `purchase`.
  `items.last_cost` = HPP batch, kecuali sudah ada batch pembelian yang lebih baru menurut tanggal (faktur susulan tidak
  menimpa biaya terbaru).
- **Pelunasan defisit:** setelah batch dibuat, defisit barang itu (`GET /stock/deficits`) dilunasi tertua dulu. Mutasi yang
  tertutup penuh menunjuk batch baru dengan biayanya; yang tertutup sebagian dipecah (sisanya tetap defisit pada biaya
  sementara). `sale_lines.cogs` berubah sebesar `qty x (biaya batch - biaya sementara)`, `sales.cogs_total` mengikuti, dan
  `cogs_provisional` mati bila baris itu tidak punya defisit lagi. Batch yang melunasi defisit dihitung terpakai.
- **Void** (`POST /purchases/{id}/void`): batch dan mutasi masuknya dihapus (soft delete), status `void`, `last_cost` kembali
  ke biaya batch terbaru yang tersisa (hanya bila nilainya masih dari faktur ini), alasan dan pelaku masuk `audit_logs`.
  `422`: `purchase_already_void`, `purchase_has_payments` (`paid_amount > 0`), `batch_in_use` (ada mutasi lain pada batch:
  terjual, diretur, melunasi defisit; penjualan yang sudah di-void tidak dihitung).
- **Retur pembelian** (`POST /purchases` dengan `type = return`; barang dikembalikan ke PBF): `ref_purchase_id` = faktur
  `purchase` yang masih `posted` di outlet yang sama dengan pemasok yang sama; tiap baris wajib `ref_line_id` (satu baris retur
  per baris asal), dan `item_id`, `unit_id`, `conversion`, `price`, `discount_pct` harus sama dengan baris asal
  (`item_mismatch`, `unit_mismatch`, `conversion_mismatch`, `price_mismatch`, `discount_mismatch`; `400`). `batch_no` dan
  `expiry_date` tidak dikirim (diambil dari faktur asal). `discount`, `tax`, `other_cost`, `paid_amount` header wajib 0
  (`must_be_zero`) dan `due_date` tidak boleh ada. `supplier_invoice_no` boleh diisi (nomor nota retur dari PBF) dan tidak
  dicek ganda. Nomor `{OUTLET}-BR-{YYMM}-{urut}`, urutan terpisah dari faktur.
  - **Efek stok:** satu mutasi `purchase_return` per baris (qty negatif, `unit_cost` = biaya batch asal) dan `qty_remaining`
    batch asal berkurang. Defisit dan `items.last_cost` tidak berubah.
  - **Aturan bisnis (`422`):** `return_exceeds_purchased` (qty kumulatif melebihi qty asal), `credit_exceeds_purchased` (nilai
    kumulatif melebihi `total` baris asal), `batch_insufficient` (sisa batch asal kurang karena sudah terjual: hanya sisa yang
    ada yang bisa diretur), `ref_purchase_not_returnable` (faktur asal void atau berupa dokumen retur).
  - **Hutang:** retur tidak punya hutang sendiri (`paid_amount = 0`, `payment_status = paid`) dan tidak mengubah hutang faktur
    asal; pengurangan hutang diurus modul hutang (Fase 3). Dokumen retur tidak bisa di-void (`return_not_voidable`); faktur
    yang sudah punya retur tidak bisa di-void (`batch_in_use`).
- **Belum ada:** pembayaran hutang (Fase 3).

## 10. Aturan stok opname (Task 1.7)

- **Alur:** `POST /opnames` (draft, nomor `{OUTLET}-OP-{YYMM}-{urut}`; id sama isi sama = 200, isi beda = 409) -> `PUT /opnames/{id}/lines`
  (upsert hasil hitung, boleh berkali-kali; kasir boleh menghitung) -> `POST /opnames/{id}/finalize` (O,A,S).
- **Baris hitung:** `{id, item_id, batch_id?, counted_at?, physical_qty, expiry_date?, notes?}`. `counted_at` kosong = sekarang.
  Server mengisi `system_qty` (stok barang, termasuk defisit, atau stok batch, sampai `counted_at`), `diff_qty = physical_qty - system_qty`,
  dan perkiraan `unit_cost`/`diff_value` (biaya batch atau `last_cost`). Satu baris per barang atau per batch, tidak dicampur
  (`duplicate`, `mixed_scope`; `400`). Hanya barang `kind = stock` (`not_countable`). Id baris milik opname lain = `409`.
- **Finalisasi** menerapkan selisih (bukan "stok = hasil hitung"), jadi penjualan setelah `counted_at` tetap benar:
  plus = batch baru (`opname_in`, biaya `items.last_cost`, `expiry_date` baris) lalu melunasi defisit barang itu; minus =
  `opname_out` FIFO (atau dari batch yang disebut baris) pada biaya batchnya; nol = tanpa mutasi. `unit_cost` dan `diff_value`
  baris menjadi nilai sebenarnya. `v_profit_monthly.stock_adjustment` = jumlah `diff_value` bulan finalisasi. Audit log `finalize_opname`.
- **`422`:** `opname_already_finalized` (finalisasi ulang atau ubah baris setelah final), `opname_empty`, `opname_exceeds_stock`
  (stok sudah berkurang sejak dihitung sehingga selisih minus tidak tertutup; opname tidak membuat defisit, hitung ulang barisnya;
  seluruh finalisasi dibatalkan).
- Opname draft tidak bisa dihapus dan baris tidak bisa dihapus (koreksi: hitung ulang barisnya). Tanggal kedaluwarsa baris plus opsional.

## 11. Mode replica (Task 1.8)

- `GLORYPOS_MODE=primary|replica` (default `primary`). Di `replica`, semua permintaan selain `GET`/`HEAD`/`OPTIONS` ditolak
  `403 forbidden` dengan `details[0].issue = read_only_replica`, tanpa memeriksa token; pengecualian hanya
  `POST /auth/login`, `/auth/refresh`, `/auth/logout` (token sesi ditulis lokal di VPS).
- `GET /replication/status` (O,A; hanya di replica): `{"active": bool, "data_as_of": RFC3339|null, "lag_seconds": int|null}`.
  `data_as_of` = waktu pesan terakhir dari PC apotek (keepalive ikut dihitung, jadi saat apotek sepi tetap segar);
  `active = false` bila tidak ada langganan yang berjalan (PC apotek mati atau langganan belum dibuat).
