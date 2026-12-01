// Package httpapi berisi router HTTP, middleware, dan penulis respons sesuai
// docs/API_CONTRACT.md.
package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"glorypos/server/internal/apperr"
	"glorypos/server/internal/auth"
	"glorypos/server/internal/master"
	"glorypos/server/internal/opnames"
	"glorypos/server/internal/purchases"
	"glorypos/server/internal/replication"
	"glorypos/server/internal/sales"
	"glorypos/server/internal/stock"
	"glorypos/shared/api"
)

// Pinger memeriksa kesiapan database (*pgxpool.Pool memenuhinya).
type Pinger interface {
	Ping(ctx context.Context) error
}

// Deps adalah dependensi router.
type Deps struct {
	Log            *slog.Logger
	DB             Pinger
	Auth           *auth.Service        // nil = hanya endpoint health (tes middleware)
	Master         *master.Service      // nil = tanpa rute data master; butuh Auth untuk token
	Sales          *sales.Service       // nil = tanpa rute nota
	Stock          *stock.Reader        // nil = tanpa rute stok
	Purchases      *purchases.Service   // nil = tanpa rute pembelian
	Opnames        *opnames.Service     // nil = tanpa rute opname
	ReadOnly       bool                 // mode replica: tulis ditolak (kecuali login/refresh/logout)
	Replication    *replication.Service // GET /replication/status; hanya dipasang bila ReadOnly
	RequestTimeout time.Duration        // 0 = 30 detik
}

// NewRouter membangun router chi lengkap dengan middleware standar.
// Endpoint publik /healthz dan /readyz tersedia di root (healthcheck container)
// dan di /api/v1 (kontrak).
func NewRouter(d Deps) *chi.Mux {
	if d.RequestTimeout == 0 {
		d.RequestTimeout = 30 * time.Second
	}
	// Pastikan setiap log berkonteks permintaan membawa request_id.
	d.Log = slog.New(NewLogHandler(d.Log.Handler()))
	r := chi.NewRouter()
	r.Use(requestID, requestLogger(d.Log), recoverer(d.Log), timeout(d.RequestTimeout))
	r.NotFound(notFound)
	r.MethodNotAllowed(methodNotAllowed)

	health := func(r chi.Router) {
		r.Get("/healthz", handleHealthz)
		r.Method(http.MethodGet, "/readyz", handleReadyz(d.DB))
	}
	health(r)
	r.Route("/api/v1", func(r chi.Router) {
		if d.ReadOnly { // middleware harus dipasang sebelum rute mana pun
			r.Use(readOnlyReplica)
		}
		health(r)
		if d.Auth != nil {
			mountAuth(r, d.Auth)
			if d.Master != nil {
				mountMaster(r, d.Master, d.Auth.Tokens())
			}
			if d.Purchases != nil {
				mountPurchases(r, d.Purchases, d.Auth.Tokens())
			}
			if d.ReadOnly && d.Replication != nil {
				mountReplication(r, d.Replication, d.Auth.Tokens())
			}
			if d.Opnames != nil {
				mountOpnames(r, d.Opnames, d.Auth.Tokens())
			}
			if d.Sales != nil && d.Stock != nil {
				mountSales(r, d.Sales, d.Stock, d.Auth.Tokens())
			}
		}
	})
	return r
}

type statusResponse struct {
	Status string `json:"status"`
}

func handleHealthz(w http.ResponseWriter, r *http.Request) {
	WriteJSON(w, r, http.StatusOK, statusResponse{Status: "ok"})
}

func handleReadyz(db Pinger) HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		if err := db.Ping(ctx); err != nil {
			// Selalu unavailable (bukan internal) apa pun penyebabnya; Fail mencatatnya di level Warn.
			return &apperr.Error{Code: api.CodeUnavailable, Message: "Database belum siap", Cause: err}
		}
		WriteJSON(w, r, http.StatusOK, statusResponse{Status: "ready"})
		return nil
	}
}
