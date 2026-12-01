package httpapi

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"glorypos/server/internal/apperr"
	"glorypos/server/internal/auth"
	"glorypos/server/internal/replication"
	"glorypos/shared/api"
)

// readOnlyReplica menolak semua permintaan tulis di server mode replica (403 forbidden, issue read_only_replica).
// Dikecualikan: login, refresh, dan logout: token sesi ditulis lokal di replica (id UUIDv7 tidak bentrok dengan
// baris dari PC apotek).
func readOnlyReplica(next http.Handler) http.Handler {
	return HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return nil
		case http.MethodPost:
			switch r.URL.Path {
			case "/api/v1/auth/login", "/api/v1/auth/refresh", "/api/v1/auth/logout":
				next.ServeHTTP(w, r)
				return nil
			}
		}
		return apperr.New(api.CodeForbidden, "Server ini salinan baca-saja; ubah data lewat PC apotek",
			api.ErrorDetail{Issue: "read_only_replica"})
	})
}

// mountReplication memasang GET /replication/status (O,A). Hanya dipasang di mode replica.
func mountReplication(r chi.Router, svc *replication.Service, tokens *auth.Tokens) {
	r.Group(func(r chi.Router) {
		r.Use(requireUser(tokens, false))
		r.With(requireRole(api.RoleOwner, api.RoleAdmin)).Method(http.MethodGet, "/replication/status", HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
			st, err := svc.Status(r.Context())
			if err != nil {
				return err
			}
			WriteJSON(w, r, http.StatusOK, st)
			return nil
		}))
	})
}
