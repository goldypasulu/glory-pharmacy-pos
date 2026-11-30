package httpapi

import (
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"glorypos/server/internal/apperr"
	"glorypos/server/internal/auth"
	"glorypos/server/internal/sales"
	"glorypos/server/internal/stock"
	"glorypos/shared/api"
)

// mountSales memasang rute nota dan stok.
//   - POST /sales: semua peran (kasir hanya type pos; dicek di service).
//   - GET /sales*, /stock/card, /stock/deficits: O,A,S,P. Void: O,A,S.
//   - /stock/balances, /stock/batches, /stock/expiry: semua peran.
func mountSales(r chi.Router, svc *sales.Service, rd *stock.Reader, tokens *auth.Tokens) {
	h := salesHandlers{svc: svc, stock: rd}
	reader := requireRole(api.RoleOwner, api.RoleAdmin, api.RoleSupervisor, api.RolePharmacist)
	r.Group(func(r chi.Router) {
		r.Use(requireUser(tokens, false))
		r.Method(http.MethodPost, "/sales", HandlerFunc(h.post))
		r.With(reader).Method(http.MethodGet, "/sales", HandlerFunc(h.list))
		r.With(reader).Method(http.MethodGet, "/sales/{id}", HandlerFunc(h.get))
		r.With(requireRole(api.RoleOwner, api.RoleAdmin, api.RoleSupervisor)).Method(http.MethodPost, "/sales/{id}/void", HandlerFunc(h.void))

		r.Method(http.MethodGet, "/stock/balances", HandlerFunc(h.balances))
		r.Method(http.MethodGet, "/stock/batches", HandlerFunc(h.batches))
		r.Method(http.MethodGet, "/stock/expiry", HandlerFunc(h.expiry))
		r.With(reader).Method(http.MethodGet, "/stock/card", HandlerFunc(h.card))
		r.With(reader).Method(http.MethodGet, "/stock/deficits", HandlerFunc(h.deficits))
	})
}

type salesHandlers struct {
	svc   *sales.Service
	stock *stock.Reader
}

// post: 201 bila nota dibuat, 200 bila ini pengulangan permintaan yang sama persis.
func (h salesHandlers) post(w http.ResponseWriter, r *http.Request) error {
	var req api.SaleCreateRequest
	if err := DecodeJSON(w, r, &req); err != nil {
		return err
	}
	sale, created, err := h.svc.Post(r.Context(), principal(r), req)
	if err != nil {
		return err
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	WriteJSON(w, r, status, sale)
	return nil
}

func (h salesHandlers) get(w http.ResponseWriter, r *http.Request) error {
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

func (h salesHandlers) void(w http.ResponseWriter, r *http.Request) error {
	id, err := pathUUID(r, "id")
	if err != nil {
		return err
	}
	var req api.SaleVoidRequest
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

func queryLimit(r *http.Request) (*int, error) {
	s := r.URL.Query().Get("limit")
	if s == "" {
		return nil, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return nil, apperr.Validation("limit harus angka", api.ErrorDetail{Field: "limit", Issue: "invalid_type"})
	}
	return &n, nil
}

func (h salesHandlers) list(w http.ResponseWriter, r *http.Request) error {
	qs := r.URL.Query()
	outlet, err := queryUUID(r, "outlet_id")
	if err != nil {
		return err
	}
	cashier, err := queryUUID(r, "cashier_id")
	if err != nil {
		return err
	}
	limit, err := queryLimit(r)
	if err != nil {
		return err
	}
	p := sales.ListParams{From: qs.Get("from"), To: qs.Get("to"), Type: qs.Get("type"), Status: qs.Get("status"),
		CashierID: cashier, Q: qs.Get("q"), Cursor: qs.Get("cursor"), Limit: limit}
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

// ---- stok ----

func outletParam(r *http.Request) (uuid.UUID, error) {
	id, err := queryUUID(r, "outlet_id")
	if err != nil {
		return uuid.Nil, err
	}
	if id == nil {
		return uuid.Nil, apperr.Validation("outlet_id wajib diisi", api.ErrorDetail{Field: "outlet_id", Issue: "required"})
	}
	return *id, nil
}

func (h salesHandlers) balances(w http.ResponseWriter, r *http.Request) error {
	outlet, err := outletParam(r)
	if err != nil {
		return err
	}
	low, err := queryBool(r, "low")
	if err != nil {
		return err
	}
	limit, err := queryLimit(r)
	if err != nil {
		return err
	}
	out, err := h.stock.Balances(r.Context(), principal(r), stock.BalancesParams{OutletID: outlet, Q: r.URL.Query().Get("q"),
		OnlyLow: low != nil && *low, Cursor: r.URL.Query().Get("cursor"), Limit: limit})
	if err != nil {
		return err
	}
	WriteJSON(w, r, http.StatusOK, out)
	return nil
}

func (h salesHandlers) batches(w http.ResponseWriter, r *http.Request) error {
	outlet, err := outletParam(r)
	if err != nil {
		return err
	}
	item, err := queryUUID(r, "item_id")
	if err != nil {
		return err
	}
	empty, err := queryBool(r, "include_empty")
	if err != nil {
		return err
	}
	var itemID uuid.UUID
	if item != nil {
		itemID = *item
	}
	out, err := h.stock.Batches(r.Context(), principal(r), outlet, itemID, empty != nil && *empty)
	if err != nil {
		return err
	}
	WriteJSON(w, r, http.StatusOK, out)
	return nil
}

func (h salesHandlers) card(w http.ResponseWriter, r *http.Request) error {
	outlet, err := outletParam(r)
	if err != nil {
		return err
	}
	item, err := queryUUID(r, "item_id")
	if err != nil {
		return err
	}
	var itemID uuid.UUID
	if item != nil {
		itemID = *item
	}
	out, err := h.stock.Card(r.Context(), principal(r), outlet, itemID, r.URL.Query().Get("from"), r.URL.Query().Get("to"))
	if err != nil {
		return err
	}
	WriteJSON(w, r, http.StatusOK, out)
	return nil
}

func (h salesHandlers) deficits(w http.ResponseWriter, r *http.Request) error {
	outlet, err := outletParam(r)
	if err != nil {
		return err
	}
	out, err := h.stock.Deficits(r.Context(), principal(r), outlet)
	if err != nil {
		return err
	}
	WriteJSON(w, r, http.StatusOK, out)
	return nil
}

func (h salesHandlers) expiry(w http.ResponseWriter, r *http.Request) error {
	outlet, err := outletParam(r)
	if err != nil {
		return err
	}
	out, err := h.stock.Expiry(r.Context(), principal(r), outlet, r.URL.Query().Get("status"))
	if err != nil {
		return err
	}
	WriteJSON(w, r, http.StatusOK, out)
	return nil
}
