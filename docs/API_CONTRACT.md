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
| GET | `/items?q=&group_id=&category_id=&is_active=` | semua | 1.3 | `q` cocok ke `code`, `name`, `generic_name`, barcode; `?include=stock` menyusul di Task 1.5 |
| GET | `/items/{id}` | semua | 1.3 | termasuk `units`, `prices`, `components` |
| GET | `/items/by-barcode/{barcode}` | semua | 1.3 | respons sama dengan `GET /items/{id}`; 404 bila tidak ada |
| POST/PATCH/DELETE | `/items`, `/items/{id}` | O,A,P | 1.3 | POST membuat satuan dasar otomatis; `kind` dan `base_unit_id` tidak bisa diubah; DELETE ditolak bila masih ada stok |
| PUT | `/items/{id}/units` | O,A,P | 1.3 | `{units:[{unit_id, conversion, is_base, barcode}]}` ganti seluruh daftar (yang hilang di-soft-delete); respons = item lengkap |
| PUT | `/items/{id}/prices` | O,A,P | 1.3 | `{prices:[{unit_id, outlet_id, price_level, min_qty, price}]}` ganti seluruh daftar; perubahan dicatat di audit log (`price_change`) |
| PUT | `/items/{id}/components` | O,A,P | 1.3 | `{components:[{component_id, qty_base}]}` komposisi racikan (hanya `kind=compound`) |
| GET/POST | `/purchases` | O,A,P | 1.6 | POST = faktur PBF; batch + ED wajib per baris |
| GET | `/purchases/{id}` | O,A,P,S | 1.6 | |
| POST | `/purchases/{id}/void` | O,A | 1.6 | ditolak bila batch-nya sudah terpakai |
| GET | `/sales?outlet_id=&from=&to=&type=&cashier_id=` | O,A,S,P | 1.5 | |
| GET | `/sales/{id}` | O,A,S,P | 1.5 | termasuk `lines`, `payments` |
| POST | `/sales` | O,A,S,P,C | 1.5 | penjualan kasir (`pos`), faktur jual (`invoice`), retur (`return`); lihat bagian 5 |
| POST | `/sales/{id}/void` | O,A,S | 1.5 | `{reason}`; audit log |
| GET | `/stock/balances?outlet_id=&q=` | semua | 1.5 | dari `v_stock_balance` |
| GET | `/stock/batches?outlet_id=&item_id=` | semua | 1.5 | |
| GET | `/stock/card?outlet_id=&item_id=&from=&to=` | O,A,S,P | 1.5 | kartu stok dari `stock_movements` |
| GET | `/stock/deficits?outlet_id=` | O,A,S,P | 1.5 | `v_stock_deficits` |
| GET | `/stock/expiry?outlet_id=&status=` | semua | 1.5 | `v_stock_expiry` |
| POST | `/opnames` | O,A,S,P | 1.7 | `{id, outlet_id, number, scope_note}` -> draft |
| GET | `/opnames/{id}` | O,A,S,P | 1.7 | |
| PUT | `/opnames/{id}/lines` | O,A,S,P,C | 1.7 | upsert baris hitung (id baris dari klien) |
| POST | `/opnames/{id}/finalize` | O,A,S | 1.7 | buat mutasi opname, lunasi defisit bila ada; audit log |
| GET | `/replication/status` | O,A | 1.8 | hanya mode replica: waktu data terakhir diterima + jeda |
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

**Respons `201`**: objek `sale` lengkap (bagian 6) termasuk `number`, `cogs_total`, dan `lines[].cogs_provisional`.
POST ulang dengan `id` dan isi sama = `200` dengan nota yang sudah ada; `id` sama isi berbeda = `409 conflict`.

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
