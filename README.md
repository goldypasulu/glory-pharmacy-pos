# Glory POS

Sistem apotek untuk Apotek Glory Farma (Jember), pengganti program iAbu. Server berjalan di PC apotek (tetap jualan
saat internet putus) dan tersalin ke VPS untuk dashboard owner.

| Folder | Isi | Fase |
| --- | --- | --- |
| `db/` | Skema PostgreSQL, migrasi pertama + impor ulang data iAbu, validasi 23 cek | selesai |
| `shared/` | Kode murni tanpa I/O (kontrak API, uang, FIFO, nomor nota) | 1 |
| `server/` | API Go (chi, pgx, sqlc), CLI, laporan | 1 |
| `web/` | Vue 3: halaman kasir (Fase 2) dan dashboard owner (Fase 3) | 2, 3 |
| `deploy/` | PC apotek (Windows), VPS (Docker Compose, Caddy, backup), replikasi | 1 |
| `docs/` | `API_CONTRACT.md`, `PHASE_1_TASKS.md` | - |

Aturan kerja dan stack ada di `CLAUDE.md`. Mulai dari `docs/PHASE_1_TASKS.md`, Task 1.1.

Monorepo memakai `go.work` (Go 1.24): `shared/` dan `server/` masing-masing punya `go.mod` sendiri.

## Mulai di mesin dev

Butuh Go 1.24+, Docker, dan [sqlc](https://sqlc.dev) **v1.31.1** (`brew install sqlc`; versi lain membuat `sqlc diff`
gagal karena header file hasil generate berbeda). PostgreSQL lokal tidak diperlukan.

```bash
make test-db     # PostgreSQL 16 di docker (localhost:55432) + database template tes
make check       # gofmt + go vet + sqlc diff + go test -race (shared, server) + tes script db/
make sqlc        # generate ulang server/internal/store setelah mengubah query atau migrasi

make migrate-legacy LEGACY_DUMP="/path/GLORY 161126.iAbu"   # data iAbu ke DB glory_pos (dev)
make run                                                   # API di :8080 memakai DB glory_pos
curl localhost:8080/api/v1/readyz
```

CI (`.github/workflows/ci.yml`) menjalankan `make test-db && make check` yang sama di setiap push dan pull request.

Tes integrasi memakai `TEST_DATABASE_URL` (diisi otomatis oleh Makefile). Menjalankan `go test` langsung tanpa
variabel itu membuat tes gagal dengan petunjuk, bukan dilewati.
