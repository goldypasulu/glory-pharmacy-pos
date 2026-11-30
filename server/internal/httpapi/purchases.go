package httpapi

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"glorypos/server/internal/auth"
	"glorypos/server/internal/purchases"
	"glorypos/shared/api"
)

// mountPurchases memasang rute pembelian. Daftar dan POST: O,A,P. Detail: O,A,P,S. Void: O,A.
func mountPurchases(r chi.Router, svc *purchases.Service, tokens *auth.Tokens) {
	h := purchaseHandlers{svc: svc}
	r.Group(func(r chi.Router) {
		r.Use(requireUser(tokens, false))
		r.With(requireRole(api.RoleOwner, api.RoleAdmin, api.RolePharmacist)).Method(http.MethodGet, "/purchases", HandlerFunc(h.list))
		r.With(requireRole(api.RoleOwner, api.RoleAdmin, api.RolePharmacist)).Method(http.MethodPost, "/purchases", HandlerFunc(h.post))
		r.With(requireRole(api.RoleOwner, api.RoleAdmin, api.RolePharmacist, api.RoleSupervisor)).Method(http.MethodGet, "/purchases/{id}", HandlerFunc(h.get))
		r.With(requireRole(api.RoleOwner, api.RoleAdmin)).Method(http.MethodPost, "/purchases/{id}/void", HandlerFunc(h.void))
	})
}

type purchaseHandlers struct{ svc *purchases.Service }

// post: 201 bila faktur dibuat, 200 bila ini pengulangan permintaan yang sama persis.
func (h purchaseHandlers) post(w http.ResponseWriter, r *http.Request) error {
	var req api.PurchaseCreateRequest
	if err := DecodeJSON(w, r, &req); err != nil {
		return err
	}
	p, created, err := h.svc.Post(r.Context(), principal(r), req)
	if err != nil {
		return err
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	WriteJSON(w, r, status, p)
	return nil
}

func (h purchaseHandlers) get(w http.ResponseWriter, r *http.Request) error {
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

func (h purchaseHandlers) void(w http.ResponseWriter, r *http.Request) error {
	id, err := pathUUID(r, "id")
	if err != nil {
		return err
	}
	var req api.PurchaseVoidRequest
	if err := DecodeJSON(w, r, &req); err != nil {
		return err
	}
	out, err := h.svc.Void(r.Context(), principal(r), id, req.Reason)
	if err != nil {
		return err
	}
	WriteJSON(w, r, http.StatusOK, out)
	return nil
}

func (h purchaseHandlers) list(w http.ResponseWriter, r *http.Request) error {
	qs := r.URL.Query()
	outlet, err := queryUUID(r, "outlet_id")
	if err != nil {
		return err
	}
	supplier, err := queryUUID(r, "supplier_id")
	if err != nil {
		return err
	}
	limit, err := queryLimit(r)
	if err != nil {
		return err
	}
	p := purchases.ListParams{From: qs.Get("from"), To: qs.Get("to"), SupplierID: supplier, Status: qs.Get("status"),
		Q: qs.Get("q"), Cursor: qs.Get("cursor"), Limit: limit}
	if outlet != nil {
		p.OutletID = *outlet
	}
	out, err := h.svc.List(r.Context(), principal(r), p)
	if err != nil {
		return err
	}
	WriteJSON(w, r, http.StatusOK, out)
	return nil
}
