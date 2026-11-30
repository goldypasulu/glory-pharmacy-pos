package httpapi

import (
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"glorypos/server/internal/apperr"
	"glorypos/server/internal/auth"
	"glorypos/server/internal/master"
	"glorypos/shared/api"
)

// mountMaster memasang rute data master. Baca: semua peran. Tulis: O,A,P (outlet: O; pengaturan: O,A,
// dengan cek outlet di service).
func mountMaster(r chi.Router, svc *master.Service, tokens *auth.Tokens) {
	h := masterHandlers{svc: svc}
	writers := requireRole(api.RoleOwner, api.RoleAdmin, api.RolePharmacist)

	r.Group(func(r chi.Router) {
		r.Use(requireUser(tokens, false))

		r.Method(http.MethodGet, "/settings", HandlerFunc(h.listSettings))
		r.With(requireRole(api.RoleOwner, api.RoleAdmin)).Method(http.MethodPut, "/settings/{key}", HandlerFunc(h.putSetting))

		r.Group(func(r chi.Router) {
			r.Use(requireRole(api.RoleOwner))
			r.Method(http.MethodGet, "/outlets", HandlerFunc(h.listOutlets))
			r.Method(http.MethodPost, "/outlets", HandlerFunc(h.createOutlet))
			r.Method(http.MethodGet, "/outlets/{id}", HandlerFunc(h.getOutlet))
			r.Method(http.MethodPatch, "/outlets/{id}", HandlerFunc(h.patchOutlet))
		})

		for _, res := range master.RefResources {
			res := res
			r.Method(http.MethodGet, "/"+res, HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
				lp, err := listParams(r)
				if err != nil {
					return err
				}
				out, err := svc.ListRefs(r.Context(), principal(r), res, lp)
				if err != nil {
					return err
				}
				WriteJSON(w, r, http.StatusOK, out)
				return nil
			}))
			r.Method(http.MethodGet, "/"+res+"/{id}", HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
				id, err := pathUUID(r, "id")
				if err != nil {
					return err
				}
				out, err := svc.GetRef(r.Context(), res, id)
				if err != nil {
					return err
				}
				WriteJSON(w, r, http.StatusOK, out)
				return nil
			}))
			r.With(writers).Method(http.MethodPost, "/"+res, HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
				var req api.RefCreateRequest
				if err := DecodeJSON(w, r, &req); err != nil {
					return err
				}
				out, err := svc.CreateRef(r.Context(), res, req)
				if err != nil {
					return err
				}
				WriteJSON(w, r, http.StatusCreated, out)
				return nil
			}))
			r.With(writers).Method(http.MethodPatch, "/"+res+"/{id}", HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
				id, err := pathUUID(r, "id")
				if err != nil {
					return err
				}
				var req api.RefPatchRequest
				if err := DecodeJSON(w, r, &req); err != nil {
					return err
				}
				out, err := svc.UpdateRef(r.Context(), res, id, req)
				if err != nil {
					return err
				}
				WriteJSON(w, r, http.StatusOK, out)
				return nil
			}))
			r.With(writers).Method(http.MethodDelete, "/"+res+"/{id}", HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
				id, err := pathUUID(r, "id")
				if err != nil {
					return err
				}
				if err := svc.DeleteRef(r.Context(), res, id); err != nil {
					return err
				}
				w.WriteHeader(http.StatusNoContent)
				return nil
			}))
		}

		r.Method(http.MethodGet, "/partners", HandlerFunc(h.listPartners))
		r.Method(http.MethodGet, "/partners/{id}", HandlerFunc(h.getPartner))
		r.With(writers).Method(http.MethodPost, "/partners", HandlerFunc(h.createPartner))
		r.With(writers).Method(http.MethodPatch, "/partners/{id}", HandlerFunc(h.patchPartner))
		r.With(writers).Method(http.MethodDelete, "/partners/{id}", HandlerFunc(h.deletePartner))

		r.Method(http.MethodGet, "/items", HandlerFunc(h.listItems))
		r.Method(http.MethodGet, "/items/by-barcode/{barcode}", HandlerFunc(h.itemByBarcode))
		r.Method(http.MethodGet, "/items/{id}", HandlerFunc(h.getItem))
		r.With(writers).Method(http.MethodPost, "/items", HandlerFunc(h.createItem))
		r.With(writers).Method(http.MethodPatch, "/items/{id}", HandlerFunc(h.patchItem))
		r.With(writers).Method(http.MethodDelete, "/items/{id}", HandlerFunc(h.deleteItem))
		r.With(writers).Method(http.MethodPut, "/items/{id}/units", HandlerFunc(h.putItemUnits))
		r.With(writers).Method(http.MethodPut, "/items/{id}/prices", HandlerFunc(h.putItemPrices))
		r.With(writers).Method(http.MethodPut, "/items/{id}/components", HandlerFunc(h.putItemComponents))
	})
}

type masterHandlers struct{ svc *master.Service }

// ---- parameter query ----

func queryBool(r *http.Request, name string) (*bool, error) {
	s := r.URL.Query().Get(name)
	if s == "" {
		return nil, nil
	}
	b, err := strconv.ParseBool(s)
	if err != nil {
		return nil, apperr.Validation(name+" harus true atau false", api.ErrorDetail{Field: name, Issue: "invalid_type"})
	}
	return &b, nil
}

func queryUUID(r *http.Request, name string) (*uuid.UUID, error) {
	s := r.URL.Query().Get(name)
	if s == "" {
		return nil, nil
	}
	id, err := uuid.Parse(s)
	if err != nil {
		return nil, apperr.Validation(name+" bukan UUID", api.ErrorDetail{Field: name, Issue: "invalid_type"})
	}
	return &id, nil
}

// listParams membaca ?q=&cursor=&limit=&include_deleted=.
func listParams(r *http.Request) (master.ListParams, error) {
	qs := r.URL.Query()
	lp := master.ListParams{Q: qs.Get("q"), Cursor: qs.Get("cursor")}
	if v := qs.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return lp, apperr.Validation("limit harus angka", api.ErrorDetail{Field: "limit", Issue: "invalid_type"})
		}
		lp.Limit = &n
	}
	del, err := queryBool(r, "include_deleted")
	if err != nil {
		return lp, err
	}
	lp.IncludeDeleted = del != nil && *del
	return lp, nil
}

// ---- outlet & pengaturan ----

func (h masterHandlers) listOutlets(w http.ResponseWriter, r *http.Request) error {
	del, err := queryBool(r, "include_deleted")
	if err != nil {
		return err
	}
	out, err := h.svc.ListOutlets(r.Context(), principal(r), del != nil && *del)
	if err != nil {
		return err
	}
	WriteJSON(w, r, http.StatusOK, out)
	return nil
}

func (h masterHandlers) getOutlet(w http.ResponseWriter, r *http.Request) error {
	id, err := pathUUID(r, "id")
	if err != nil {
		return err
	}
	out, err := h.svc.GetOutlet(r.Context(), id)
	if err != nil {
		return err
	}
	WriteJSON(w, r, http.StatusOK, out)
	return nil
}

func (h masterHandlers) createOutlet(w http.ResponseWriter, r *http.Request) error {
	var req api.OutletCreateRequest
	if err := DecodeJSON(w, r, &req); err != nil {
		return err
	}
	out, err := h.svc.CreateOutlet(r.Context(), principal(r), req)
	if err != nil {
		return err
	}
	WriteJSON(w, r, http.StatusCreated, out)
	return nil
}

func (h masterHandlers) patchOutlet(w http.ResponseWriter, r *http.Request) error {
	id, err := pathUUID(r, "id")
	if err != nil {
		return err
	}
	var req api.OutletPatchRequest
	if err := DecodeJSON(w, r, &req); err != nil {
		return err
	}
	out, err := h.svc.UpdateOutlet(r.Context(), principal(r), id, req)
	if err != nil {
		return err
	}
	WriteJSON(w, r, http.StatusOK, out)
	return nil
}

func (h masterHandlers) listSettings(w http.ResponseWriter, r *http.Request) error {
	outlet, err := queryUUID(r, "outlet_id")
	if err != nil {
		return err
	}
	out, err := h.svc.ListSettings(r.Context(), principal(r), outlet)
	if err != nil {
		return err
	}
	WriteJSON(w, r, http.StatusOK, out)
	return nil
}

func (h masterHandlers) putSetting(w http.ResponseWriter, r *http.Request) error {
	var req api.SettingPutRequest
	if err := DecodeJSON(w, r, &req); err != nil {
		return err
	}
	out, err := h.svc.PutSetting(r.Context(), principal(r), chi.URLParam(r, "key"), req)
	if err != nil {
		return err
	}
	WriteJSON(w, r, http.StatusOK, out)
	return nil
}

// ---- partner ----

func (h masterHandlers) listPartners(w http.ResponseWriter, r *http.Request) error {
	lp, err := listParams(r)
	if err != nil {
		return err
	}
	active, err := queryBool(r, "is_active")
	if err != nil {
		return err
	}
	out, err := h.svc.ListPartners(r.Context(), principal(r), master.PartnerListParams{
		ListParams: lp, Type: r.URL.Query().Get("type"), IsActive: active})
	if err != nil {
		return err
	}
	WriteJSON(w, r, http.StatusOK, out)
	return nil
}

func (h masterHandlers) getPartner(w http.ResponseWriter, r *http.Request) error {
	id, err := pathUUID(r, "id")
	if err != nil {
		return err
	}
	out, err := h.svc.GetPartner(r.Context(), id)
	if err != nil {
		return err
	}
	WriteJSON(w, r, http.StatusOK, out)
	return nil
}

func (h masterHandlers) createPartner(w http.ResponseWriter, r *http.Request) error {
	var req api.PartnerCreateRequest
	if err := DecodeJSON(w, r, &req); err != nil {
		return err
	}
	out, err := h.svc.CreatePartner(r.Context(), principal(r), req)
	if err != nil {
		return err
	}
	WriteJSON(w, r, http.StatusCreated, out)
	return nil
}

func (h masterHandlers) patchPartner(w http.ResponseWriter, r *http.Request) error {
	id, err := pathUUID(r, "id")
	if err != nil {
		return err
	}
	var req api.PartnerPatchRequest
	if err := DecodeJSON(w, r, &req); err != nil {
		return err
	}
	out, err := h.svc.UpdatePartner(r.Context(), id, req)
	if err != nil {
		return err
	}
	WriteJSON(w, r, http.StatusOK, out)
	return nil
}

func (h masterHandlers) deletePartner(w http.ResponseWriter, r *http.Request) error {
	id, err := pathUUID(r, "id")
	if err != nil {
		return err
	}
	if err := h.svc.DeletePartner(r.Context(), id); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// ---- barang ----

func (h masterHandlers) listItems(w http.ResponseWriter, r *http.Request) error {
	lp, err := listParams(r)
	if err != nil {
		return err
	}
	group, err := queryUUID(r, "group_id")
	if err != nil {
		return err
	}
	category, err := queryUUID(r, "category_id")
	if err != nil {
		return err
	}
	active, err := queryBool(r, "is_active")
	if err != nil {
		return err
	}
	withStock, outlet, err := includeStock(r)
	if err != nil {
		return err
	}
	out, err := h.svc.ListItems(r.Context(), principal(r), master.ItemListParams{
		ListParams: lp, GroupID: group, CategoryID: category, IsActive: active})
	if err != nil {
		return err
	}
	if withStock && len(out.Data) > 0 {
		ids := make([]uuid.UUID, len(out.Data))
		for i, it := range out.Data {
			ids[i] = it.ID
		}
		st, err := h.svc.StockFor(r.Context(), principal(r), *outlet, ids)
		if err != nil {
			return err
		}
		for i := range out.Data {
			s := st[out.Data[i].ID]
			out.Data[i].Stock = &s
		}
	}
	WriteJSON(w, r, http.StatusOK, out)
	return nil
}

func (h masterHandlers) getItem(w http.ResponseWriter, r *http.Request) error {
	id, err := pathUUID(r, "id")
	if err != nil {
		return err
	}
	withStock, outlet, err := includeStock(r)
	if err != nil {
		return err
	}
	out, err := h.svc.GetItem(r.Context(), id)
	if err != nil {
		return err
	}
	if withStock {
		st, err := h.svc.StockFor(r.Context(), principal(r), *outlet, []uuid.UUID{id})
		if err != nil {
			return err
		}
		s := st[id]
		out.Stock = &s
	}
	WriteJSON(w, r, http.StatusOK, out)
	return nil
}

// includeStock membaca ?include=stock&outlet_id=. include selain "stock" = 400; stock tanpa outlet_id = 400.
func includeStock(r *http.Request) (bool, *uuid.UUID, error) {
	switch r.URL.Query().Get("include") {
	case "":
		return false, nil, nil
	case "stock":
		outlet, err := queryUUID(r, "outlet_id")
		if err != nil {
			return false, nil, err
		}
		if outlet == nil {
			return false, nil, apperr.Validation("outlet_id wajib untuk include=stock", api.ErrorDetail{Field: "outlet_id", Issue: "required"})
		}
		return true, outlet, nil
	}
	return false, nil, apperr.Validation("include hanya mendukung stock", api.ErrorDetail{Field: "include", Issue: "invalid_value", Expected: "stock"})
}

func (h masterHandlers) itemByBarcode(w http.ResponseWriter, r *http.Request) error {
	out, err := h.svc.GetItemByBarcode(r.Context(), chi.URLParam(r, "barcode"))
	if err != nil {
		return err
	}
	WriteJSON(w, r, http.StatusOK, out)
	return nil
}

func (h masterHandlers) createItem(w http.ResponseWriter, r *http.Request) error {
	var req api.ItemCreateRequest
	if err := DecodeJSON(w, r, &req); err != nil {
		return err
	}
	out, err := h.svc.CreateItem(r.Context(), principal(r), req)
	if err != nil {
		return err
	}
	WriteJSON(w, r, http.StatusCreated, out)
	return nil
}

func (h masterHandlers) patchItem(w http.ResponseWriter, r *http.Request) error {
	id, err := pathUUID(r, "id")
	if err != nil {
		return err
	}
	var req api.ItemPatchRequest
	if err := DecodeJSON(w, r, &req); err != nil {
		return err
	}
	out, err := h.svc.UpdateItem(r.Context(), principal(r), id, req)
	if err != nil {
		return err
	}
	WriteJSON(w, r, http.StatusOK, out)
	return nil
}

func (h masterHandlers) deleteItem(w http.ResponseWriter, r *http.Request) error {
	id, err := pathUUID(r, "id")
	if err != nil {
		return err
	}
	if err := h.svc.DeleteItem(r.Context(), principal(r), id); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (h masterHandlers) putItemUnits(w http.ResponseWriter, r *http.Request) error {
	id, err := pathUUID(r, "id")
	if err != nil {
		return err
	}
	var req api.ItemUnitsPutRequest
	if err := DecodeJSON(w, r, &req); err != nil {
		return err
	}
	out, err := h.svc.PutItemUnits(r.Context(), principal(r), id, req)
	if err != nil {
		return err
	}
	WriteJSON(w, r, http.StatusOK, out)
	return nil
}

func (h masterHandlers) putItemPrices(w http.ResponseWriter, r *http.Request) error {
	id, err := pathUUID(r, "id")
	if err != nil {
		return err
	}
	var req api.ItemPricesPutRequest
	if err := DecodeJSON(w, r, &req); err != nil {
		return err
	}
	out, err := h.svc.PutItemPrices(r.Context(), principal(r), id, req)
	if err != nil {
		return err
	}
	WriteJSON(w, r, http.StatusOK, out)
	return nil
}

func (h masterHandlers) putItemComponents(w http.ResponseWriter, r *http.Request) error {
	id, err := pathUUID(r, "id")
	if err != nil {
		return err
	}
	var req api.ItemComponentsPutRequest
	if err := DecodeJSON(w, r, &req); err != nil {
		return err
	}
	out, err := h.svc.PutItemComponents(r.Context(), principal(r), id, req)
	if err != nil {
		return err
	}
	WriteJSON(w, r, http.StatusOK, out)
	return nil
}
