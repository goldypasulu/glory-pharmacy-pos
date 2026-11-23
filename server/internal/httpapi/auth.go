package httpapi

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"glorypos/server/internal/apperr"
	"glorypos/server/internal/auth"
	"glorypos/shared/api"
)

// requireUser memeriksa `Authorization: Bearer <access_token>` dan menaruh
// principal di konteks. Token user yang wajib ganti password (must_reset_password)
// hanya diterima di rute dengan allowReset = true.
func requireUser(tokens *auth.Tokens, allowReset bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
			raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			if !ok || strings.TrimSpace(raw) == "" {
				return apperr.New(api.CodeUnauthenticated, "Perlu login")
			}
			p, err := tokens.Verify(strings.TrimSpace(raw))
			if err != nil {
				return err
			}
			if st := stateFrom(r.Context()); st != nil {
				st.userID = p.UserID.String()
			}
			if p.MustResetPassword && !allowReset {
				return apperr.New(api.CodeForbidden, "Ganti password dulu sebelum memakai aplikasi",
					api.ErrorDetail{Issue: "password_reset_required"})
			}
			next.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), p)))
			return nil
		})
	}
}

// requireRole menolak (403) principal yang perannya tidak ada di roles.
// Dipasang setelah requireUser.
func requireRole(roles ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
			p, ok := auth.PrincipalFrom(r.Context())
			if !ok {
				return apperr.New(api.CodeUnauthenticated, "Perlu login")
			}
			if !p.HasRole(roles...) {
				return apperr.New(api.CodeForbidden, "Peran Anda tidak berhak untuk aksi ini")
			}
			next.ServeHTTP(w, r)
			return nil
		})
	}
}

// mountAuth memasang rute bagian Auth dan Users di kontrak.
func mountAuth(r chi.Router, svc *auth.Service) {
	h := authHandlers{svc: svc}
	tokens := svc.Tokens()

	r.Method(http.MethodPost, "/auth/login", HandlerFunc(h.login))
	r.Method(http.MethodPost, "/auth/refresh", HandlerFunc(h.refresh))

	// Boleh dipakai user yang masih wajib ganti password.
	r.Group(func(r chi.Router) {
		r.Use(requireUser(tokens, true))
		r.Method(http.MethodPost, "/auth/logout", HandlerFunc(h.logout))
		r.Method(http.MethodGet, "/auth/me", HandlerFunc(h.me))
		r.Method(http.MethodPut, "/users/{id}/password", HandlerFunc(h.setPassword)) // diri sendiri atau O,A (cek di service)
	})

	r.Group(func(r chi.Router) {
		r.Use(requireUser(tokens, false))
		r.Method(http.MethodPut, "/users/{id}/pin", HandlerFunc(h.setPin)) // diri sendiri, O,A,S (cek di service)
		r.Group(func(r chi.Router) {
			r.Use(requireRole(api.RoleOwner, api.RoleAdmin))
			r.Method(http.MethodGet, "/users", HandlerFunc(h.listUsers))
			r.Method(http.MethodPost, "/users", HandlerFunc(h.createUser))
			r.Method(http.MethodPatch, "/users/{id}", HandlerFunc(h.patchUser))
		})
	})
}

type authHandlers struct{ svc *auth.Service }

func principal(r *http.Request) auth.Principal {
	p, _ := auth.PrincipalFrom(r.Context())
	return p
}

// pathUUID membaca parameter rute berupa UUID; yang tidak valid = 404 (tidak mungkin ada).
func pathUUID(r *http.Request, name string) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, name))
	if err != nil {
		return uuid.Nil, apperr.New(api.CodeNotFound, "Data tidak ditemukan")
	}
	return id, nil
}

func (h authHandlers) login(w http.ResponseWriter, r *http.Request) error {
	var req api.LoginRequest
	if err := DecodeJSON(w, r, &req); err != nil {
		return err
	}
	resp, err := h.svc.Login(r.Context(), req, r.UserAgent())
	if err != nil {
		return err
	}
	if st := stateFrom(r.Context()); st != nil {
		st.userID = resp.User.ID.String()
	}
	WriteJSON(w, r, http.StatusOK, resp)
	return nil
}

func (h authHandlers) refresh(w http.ResponseWriter, r *http.Request) error {
	var req api.RefreshRequest
	if err := DecodeJSON(w, r, &req); err != nil {
		return err
	}
	resp, err := h.svc.Refresh(r.Context(), req.RefreshToken, r.UserAgent())
	if err != nil {
		return err
	}
	if st := stateFrom(r.Context()); st != nil {
		st.userID = resp.User.ID.String()
	}
	WriteJSON(w, r, http.StatusOK, resp)
	return nil
}

func (h authHandlers) logout(w http.ResponseWriter, r *http.Request) error {
	var req api.RefreshRequest
	if err := DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := h.svc.Logout(r.Context(), principal(r), req.RefreshToken); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (h authHandlers) me(w http.ResponseWriter, r *http.Request) error {
	resp, err := h.svc.Me(r.Context(), principal(r))
	if err != nil {
		return err
	}
	WriteJSON(w, r, http.StatusOK, resp)
	return nil
}

func (h authHandlers) listUsers(w http.ResponseWriter, r *http.Request) error {
	qs := r.URL.Query()
	p := auth.ListParams{Q: qs.Get("q"), Cursor: qs.Get("cursor")}
	if v := qs.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return apperr.Validation("limit harus angka", api.ErrorDetail{Field: "limit", Issue: "invalid_type"})
		}
		p.Limit = &n
	}
	if v := qs.Get("include_deleted"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return apperr.Validation("include_deleted harus true/false",
				api.ErrorDetail{Field: "include_deleted", Issue: "invalid_type"})
		}
		p.IncludeDeleted = b
	}
	resp, err := h.svc.ListUsers(r.Context(), p)
	if err != nil {
		return err
	}
	WriteJSON(w, r, http.StatusOK, resp)
	return nil
}

func (h authHandlers) createUser(w http.ResponseWriter, r *http.Request) error {
	var req api.UserCreateRequest
	if err := DecodeJSON(w, r, &req); err != nil {
		return err
	}
	p := principal(r)
	u, err := h.svc.CreateUser(r.Context(), &p, req)
	if err != nil {
		return err
	}
	WriteJSON(w, r, http.StatusCreated, u)
	return nil
}

func (h authHandlers) patchUser(w http.ResponseWriter, r *http.Request) error {
	id, err := pathUUID(r, "id")
	if err != nil {
		return err
	}
	var req api.UserPatchRequest
	if err := DecodeJSON(w, r, &req); err != nil {
		return err
	}
	u, err := h.svc.UpdateUser(r.Context(), principal(r), id, req)
	if err != nil {
		return err
	}
	WriteJSON(w, r, http.StatusOK, u)
	return nil
}

func (h authHandlers) setPassword(w http.ResponseWriter, r *http.Request) error {
	id, err := pathUUID(r, "id")
	if err != nil {
		return err
	}
	var req api.PasswordRequest
	if err := DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := h.svc.SetPassword(r.Context(), principal(r), id, req); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (h authHandlers) setPin(w http.ResponseWriter, r *http.Request) error {
	id, err := pathUUID(r, "id")
	if err != nil {
		return err
	}
	var req api.PinRequest
	if err := DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := h.svc.SetPin(r.Context(), principal(r), id, req); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
