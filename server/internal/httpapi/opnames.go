package httpapi

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"glorypos/server/internal/auth"
	"glorypos/server/internal/opnames"
	"glorypos/shared/api"
)

// mountOpnames memasang rute stok opname. Buat dan baca: O,A,S,P. Hasil hitung: O,A,S,P,C. Finalisasi: O,A,S.
func mountOpnames(r chi.Router, svc *opnames.Service, tokens *auth.Tokens) {
	h := opnameHandlers{svc: svc}
	r.Group(func(r chi.Router) {
		r.Use(requireUser(tokens, false))
		reader := requireRole(api.RoleOwner, api.RoleAdmin, api.RoleSupervisor, api.RolePharmacist)
		r.With(reader).Method(http.MethodGet, "/opnames", HandlerFunc(h.list))
		r.With(reader).Method(http.MethodPost, "/opnames", HandlerFunc(h.create))
		r.With(reader).Method(http.MethodGet, "/opnames/{id}", HandlerFunc(h.get))
		r.With(requireRole(api.RoleOwner, api.RoleAdmin, api.RoleSupervisor, api.RolePharmacist, api.RoleCashier)).
			Method(http.MethodPut, "/opnames/{id}/lines", HandlerFunc(h.putLines))
		r.With(requireRole(api.RoleOwner, api.RoleAdmin, api.RoleSupervisor)).Method(http.MethodPost, "/opnames/{id}/finalize", HandlerFunc(h.finalize))
	})
}

type opnameHandlers struct{ svc *opnames.Service }

func (h opnameHandlers) create(w http.ResponseWriter, r *http.Request) error {
	var req api.OpnameCreateRequest
	if err := DecodeJSON(w, r, &req); err != nil {
		return err
	}
	o, created, err := h.svc.Create(r.Context(), principal(r), req)
	if err != nil {
		return err
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	WriteJSON(w, r, status, o)
	return nil
}

func (h opnameHandlers) get(w http.ResponseWriter, r *http.Request) error {
	id, err := pathUUID(r, "id")
	if err != nil {
		return err
	}
	out, err := h.svc.Get(r.Context(), principal(r), id)
	if err != nil {
		return err
	}
	WriteJSON(w, r, http.StatusOK, out)
	return nil
}

func (h opnameHandlers) list(w http.ResponseWriter, r *http.Request) error {
	outlet, err := queryUUID(r, "outlet_id")
	if err != nil {
		return err
	}
	var o [16]byte
	if outlet != nil {
		o = *outlet
	}
	out, err := h.svc.List(r.Context(), principal(r), o, r.URL.Query().Get("status"))
	if err != nil {
		return err
	}
	WriteJSON(w, r, http.StatusOK, api.List[api.OpnameSummary]{Data: out})
	return nil
}

func (h opnameHandlers) putLines(w http.ResponseWriter, r *http.Request) error {
	id, err := pathUUID(r, "id")
	if err != nil {
		return err
	}
	var req api.OpnameLinesRequest
	if err := DecodeJSON(w, r, &req); err != nil {
		return err
	}
	out, err := h.svc.PutLines(r.Context(), principal(r), id, req.Lines)
	if err != nil {
		return err
	}
	WriteJSON(w, r, http.StatusOK, out)
	return nil
}

func (h opnameHandlers) finalize(w http.ResponseWriter, r *http.Request) error {
	id, err := pathUUID(r, "id")
	if err != nil {
		return err
	}
	out, err := h.svc.Finalize(r.Context(), principal(r), id)
	if err != nil {
		return err
	}
	WriteJSON(w, r, http.StatusOK, out)
	return nil
}
