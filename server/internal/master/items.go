package master

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/shopspring/decimal"

	"glorypos/server/internal/apperr"
	"glorypos/server/internal/auth"
	"glorypos/server/internal/store"
	"glorypos/shared/api"
)

func toItem(i store.Item) api.Item {
	var dc *string
	if i.DrugClass.Valid {
		s := string(i.DrugClass.DrugClass)
		dc = &s
	}
	return api.Item{
		ID: i.ID, Code: i.Code, Name: i.Name, GenericName: strPtr(i.GenericName), Kind: string(i.Kind), DrugClass: dc,
		RequiresPrescription: i.RequiresPrescription, GroupID: uuidPtr(i.GroupID), CategoryID: uuidPtr(i.CategoryID),
		BrandID: uuidPtr(i.BrandID), BaseUnitID: i.BaseUnitID, DefaultSupplierID: uuidPtr(i.DefaultSupplierID),
		MinStock: api.Qty{Decimal: i.MinStock}, Rack: strPtr(i.Rack), IsConsignment: i.IsConsignment,
		IsSellable: i.IsSellable, TaxIncluded: i.TaxIncluded, LastCost: api.Cost{Decimal: i.LastCost},
		Notes: strPtr(i.Notes), IsActive: i.IsActive, LegacyRef: strPtr(i.LegacyRef),
		CreatedAt: i.CreatedAt.UTC(), UpdatedAt: i.UpdatedAt.UTC(), DeletedAt: utc(i.DeletedAt),
	}
}

func toItemUnit(u store.ItemUnit) api.ItemUnit {
	return api.ItemUnit{ID: u.ID, UnitID: u.UnitID, Conversion: api.Qty{Decimal: u.Conversion}, IsBase: u.IsBase, Barcode: strPtr(u.Barcode)}
}

func toItemPrice(p store.ItemPrice) api.ItemPrice {
	return api.ItemPrice{ID: p.ID, UnitID: p.UnitID, OutletID: uuidPtr(p.OutletID), PriceLevel: p.PriceLevel,
		MinQty: api.Qty{Decimal: p.MinQty}, Price: api.Money{Decimal: p.Price}}
}

func toItemComponent(c store.ItemComponent) api.ItemComponent {
	return api.ItemComponent{ID: c.ID, ComponentID: c.ComponentID, QtyBase: api.Qty{Decimal: c.QtyBase}}
}

// loadDetail melengkapi item dengan satuan, harga, dan komposisi.
func loadDetail(ctx context.Context, q *store.Queries, it store.Item) (api.ItemDetail, error) {
	units, err := q.ListItemUnits(ctx, it.ID)
	if err != nil {
		return api.ItemDetail{}, fmt.Errorf("satuan barang: %w", err)
	}
	prices, err := q.ListItemPrices(ctx, it.ID)
	if err != nil {
		return api.ItemDetail{}, fmt.Errorf("harga barang: %w", err)
	}
	comps, err := q.ListItemComponents(ctx, it.ID)
	if err != nil {
		return api.ItemDetail{}, fmt.Errorf("komposisi barang: %w", err)
	}
	d := api.ItemDetail{Item: toItem(it), Units: make([]api.ItemUnit, len(units)),
		Prices: make([]api.ItemPrice, len(prices)), Components: make([]api.ItemComponent, len(comps))}
	for i, u := range units {
		d.Units[i] = toItemUnit(u)
	}
	for i, p := range prices {
		d.Prices[i] = toItemPrice(p)
	}
	for i, c := range comps {
		d.Components[i] = toItemComponent(c)
	}
	return d, nil
}

// ItemListParams adalah parameter GET /items.
type ItemListParams struct {
	ListParams
	GroupID    *uuid.UUID
	CategoryID *uuid.UUID
	IsActive   *bool
}

// ListItems: daftar barang urut nama. q mencari kode, nama, zat aktif, dan barcode.
func (s *Service) ListItems(ctx context.Context, actor auth.Principal, lp ItemListParams) (api.List[api.Item], error) {
	del, err := canSeeDeleted(actor, lp.IncludeDeleted)
	if err != nil {
		return api.List[api.Item]{}, err
	}
	pg, err := newPage(lp.ListParams)
	if err != nil {
		return api.List[api.Item]{}, err
	}
	arg := store.ListItemsParams{
		IncludeDeleted: del, GroupID: nullUUID(lp.GroupID), CategoryID: nullUUID(lp.CategoryID),
		Q: pg.q, AfterName: pg.afterName, AfterID: pg.afterID, RowLimit: int32(pg.limit + 1),
	}
	if lp.IsActive != nil {
		arg.IsActive = pgtype.Bool{Bool: *lp.IsActive, Valid: true}
	}
	rows, err := store.New(s.pool).ListItems(ctx, arg)
	if err != nil {
		return api.List[api.Item]{}, fmt.Errorf("daftar barang: %w", err)
	}
	out := make([]api.Item, len(rows))
	for i, r := range rows {
		out[i] = toItem(r)
	}
	out, next := trim(out, pg.limit, func(i api.Item) (string, uuid.UUID) { return i.Name, i.ID })
	return api.List[api.Item]{Data: out, NextCursor: next}, nil
}

// GetItem mengembalikan barang lengkap dengan satuan, harga, dan komposisi.
func (s *Service) GetItem(ctx context.Context, id uuid.UUID) (api.ItemDetail, error) {
	q := store.New(s.pool)
	it, err := q.GetItem(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return api.ItemDetail{}, notFound("Barang")
	}
	if err != nil {
		return api.ItemDetail{}, fmt.Errorf("ambil barang: %w", err)
	}
	return loadDetail(ctx, q, it)
}

// GetItemByBarcode mencari barang dari barcode satuan mana pun.
func (s *Service) GetItemByBarcode(ctx context.Context, barcode string) (api.ItemDetail, error) {
	q := store.New(s.pool)
	it, err := q.GetItemByBarcode(ctx, pgtype.Text{String: strings.TrimSpace(barcode), Valid: true})
	if errors.Is(err, pgx.ErrNoRows) {
		return api.ItemDetail{}, notFound("Barcode")
	}
	if err != nil {
		return api.ItemDetail{}, fmt.Errorf("cari barcode: %w", err)
	}
	return loadDetail(ctx, q, it)
}

func (v *validator) drugClass(field string, s *string) store.NullDrugClass {
	if s == nil {
		return store.NullDrugClass{}
	}
	v.oneOf(field, *s, api.DrugClasses)
	return store.NullDrugClass{DrugClass: store.DrugClass(*s), Valid: true}
}

func (v *validator) qty(field string, q api.Qty) {
	if q.IsNegative() {
		v.add(field, "negative", ">= 0")
	}
}

func orBool(p *bool, def bool) bool {
	if p == nil {
		return def
	}
	return *p
}

// CreateItem membuat barang beserta satuan dasarnya (conversion 1). Satuan lain, harga, dan
// komposisi diisi lewat PUT terpisah.
func (s *Service) CreateItem(ctx context.Context, actor auth.Principal, req api.ItemCreateRequest) (api.ItemDetail, error) {
	var v validator
	kind := "stock"
	if req.Kind != nil {
		kind = *req.Kind
	}
	v.oneOf("kind", kind, api.ItemKinds)
	if req.BaseUnitID == uuid.Nil {
		v.add("base_unit_id", "required", "")
	}
	p := store.InsertItemParams{
		Code: v.req("code", req.Code, 100), Name: v.req("name", req.Name, 1<<20), Kind: store.ItemKind(kind),
		GenericName: v.opt("generic_name", req.GenericName, 0), DrugClass: v.drugClass("drug_class", req.DrugClass),
		RequiresPrescription: orBool(req.RequiresPrescription, false),
		GroupID:              nullUUID(req.GroupID), CategoryID: nullUUID(req.CategoryID), BrandID: nullUUID(req.BrandID),
		BaseUnitID: req.BaseUnitID, DefaultSupplierID: nullUUID(req.DefaultSupplierID), MinStock: decimal.Zero,
		Rack: v.opt("rack", req.Rack, 100), IsConsignment: orBool(req.IsConsignment, false),
		IsSellable: orBool(req.IsSellable, true), TaxIncluded: orBool(req.TaxIncluded, true),
		Notes: v.opt("notes", req.Notes, 0),
	}
	if req.MinStock != nil {
		v.qty("min_stock", *req.MinStock)
		p.MinStock = req.MinStock.Decimal
	}
	if err := v.err(); err != nil {
		return api.ItemDetail{}, err
	}
	id, err := newID(req.ID)
	if err != nil {
		return api.ItemDetail{}, err
	}
	p.ID = id
	unitRowID, err := newID(nil)
	if err != nil {
		return api.ItemDetail{}, err
	}
	var out api.ItemDetail
	err = store.WithTx(ctx, s.pool, func(q *store.Queries) error {
		it, err := q.InsertItem(ctx, p)
		if err != nil {
			return writeErr(err, "Barang")
		}
		if err := q.InsertItemUnit(ctx, store.InsertItemUnitParams{
			ID: unitRowID, ItemID: it.ID, UnitID: it.BaseUnitID, Conversion: decimal.NewFromInt(1), IsBase: true,
		}); err != nil {
			return writeErr(err, "Satuan barang")
		}
		out, err = loadDetail(ctx, q, it)
		return err
	})
	return out, err
}

// UpdateItem menerapkan PATCH /items/{id}. kind dan base_unit_id tidak bisa diubah (semua qty stok
// bergantung padanya); last_cost hanya dihitung server.
func (s *Service) UpdateItem(ctx context.Context, actor auth.Principal, id uuid.UUID, req api.ItemPatchRequest) (api.ItemDetail, error) {
	if err := needUpdatedAt(req.UpdatedAt); err != nil {
		return api.ItemDetail{}, err
	}
	var out api.ItemDetail
	err := store.WithTx(ctx, s.pool, func(q *store.Queries) error {
		cur, err := q.GetItem(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return notFound("Barang")
		}
		if err != nil {
			return fmt.Errorf("ambil barang: %w", err)
		}
		var v validator
		p := store.UpdateItemParams{
			ID: id, Code: cur.Code, Name: cur.Name, DrugClass: cur.DrugClass,
			RequiresPrescription: orBool(req.RequiresPrescription, cur.RequiresPrescription),
			MinStock:             cur.MinStock, IsConsignment: orBool(req.IsConsignment, cur.IsConsignment),
			IsSellable: orBool(req.IsSellable, cur.IsSellable), TaxIncluded: orBool(req.TaxIncluded, cur.TaxIncluded),
			IsActive: orBool(req.IsActive, cur.IsActive), UpdatedAt: *req.UpdatedAt,
			GenericName:       v.patchText("generic_name", req.GenericName, cur.GenericName, 0),
			Rack:              v.patchText("rack", req.Rack, cur.Rack, 100),
			Notes:             v.patchText("notes", req.Notes, cur.Notes, 0),
			GroupID:           patchUUID(req.GroupID, cur.GroupID),
			CategoryID:        patchUUID(req.CategoryID, cur.CategoryID),
			BrandID:           patchUUID(req.BrandID, cur.BrandID),
			DefaultSupplierID: patchUUID(req.DefaultSupplierID, cur.DefaultSupplierID),
		}
		if req.Code != nil {
			p.Code = v.req("code", *req.Code, 100)
		}
		if req.Name != nil {
			p.Name = v.req("name", *req.Name, 1<<20)
		}
		if req.DrugClass.Set {
			p.DrugClass = v.drugClass("drug_class", req.DrugClass.Value)
		}
		if req.MinStock != nil {
			v.qty("min_stock", *req.MinStock)
			p.MinStock = req.MinStock.Decimal
		}
		if err := v.err(); err != nil {
			return err
		}
		row, err := q.UpdateItem(ctx, p)
		if errors.Is(err, pgx.ErrNoRows) {
			return staleOrMissing(func() error { _, e := q.GetItem(ctx, id); return e }, "Barang", *req.UpdatedAt, cur.UpdatedAt)
		}
		if err != nil {
			return writeErr(err, "Barang")
		}
		out, err = loadDetail(ctx, q, row)
		return err
	})
	return out, err
}

// DeleteItem: soft delete barang beserta satuan, harga, dan komposisinya (membebaskan barcode).
// Ditolak selagi masih ada stok atau barang itu bahan racikan aktif.
func (s *Service) DeleteItem(ctx context.Context, actor auth.Principal, id uuid.UUID) error {
	return store.WithTx(ctx, s.pool, func(q *store.Queries) error {
		if _, err := q.GetItemForUpdate(ctx, id); errors.Is(err, pgx.ErrNoRows) {
			return notFound("Barang")
		} else if err != nil {
			return fmt.Errorf("ambil barang: %w", err)
		}
		if has, err := q.ItemHasStock(ctx, id); err != nil {
			return fmt.Errorf("cek stok: %w", err)
		} else if has {
			return apperr.BusinessRule("item_has_stock", "Barang masih punya stok, tidak bisa dihapus")
		}
		if used, err := q.ItemIsComponent(ctx, id); err != nil {
			return fmt.Errorf("cek racikan: %w", err)
		} else if used {
			return apperr.BusinessRule("item_is_component", "Barang masih jadi bahan racikan, tidak bisa dihapus")
		}
		for _, f := range []func(context.Context, uuid.UUID) error{
			q.SoftDeleteItemUnitsByItem, q.SoftDeleteItemPricesByItem, q.SoftDeleteItemComponentsByItem,
		} {
			if err := f(ctx, id); err != nil {
				return fmt.Errorf("hapus data barang: %w", err)
			}
		}
		if _, err := q.SoftDeleteItem(ctx, id); err != nil {
			return fmt.Errorf("hapus barang: %w", err)
		}
		return audit(ctx, q, actor, "item_delete", "item", id, nil, nil)
	})
}

// indexed menambahkan indeks baris ke field error tulis ("units[2].barcode") agar klien tahu baris mana.
func indexed(err error, list string, i int) error {
	var ae *apperr.Error
	if errors.As(err, &ae) && len(ae.Details) > 0 && ae.Details[0].Field != "" {
		ae.Details[0].Field = fmt.Sprintf("%s[%d].%s", list, i, ae.Details[0].Field)
	}
	return err
}

// ---- PUT /items/{id}/units ----

// PutItemUnits mengganti seluruh daftar satuan. Baris dicocokkan lewat unit_id; yang tidak ada di
// daftar baru di-soft-delete. Wajib tepat satu satuan dasar (unit_id = base_unit_id, conversion 1).
func (s *Service) PutItemUnits(ctx context.Context, actor auth.Principal, id uuid.UUID, req api.ItemUnitsPutRequest) (api.ItemDetail, error) {
	var out api.ItemDetail
	err := store.WithTx(ctx, s.pool, func(q *store.Queries) error {
		it, err := q.GetItemForUpdate(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return notFound("Barang")
		}
		if err != nil {
			return fmt.Errorf("ambil barang: %w", err)
		}
		var v validator
		if len(req.Units) == 0 {
			v.add("units", "required", "minimal satu satuan (satuan dasar)")
		}
		seenUnit := map[uuid.UUID]bool{}
		seenCode := map[string]bool{}
		barcodes := make([]pgtype.Text, len(req.Units))
		bases := 0
		for i, u := range req.Units {
			f := func(n string) string { return fmt.Sprintf("units[%d].%s", i, n) }
			if seenUnit[u.UnitID] {
				v.add(f("unit_id"), "duplicate", "")
			}
			seenUnit[u.UnitID] = true
			if !u.Conversion.IsPositive() {
				v.add(f("conversion"), "not_positive", "> 0")
			}
			barcodes[i] = v.opt(f("barcode"), u.Barcode, 100)
			if barcodes[i].Valid {
				if seenCode[barcodes[i].String] {
					v.add(f("barcode"), "duplicate", "")
				}
				seenCode[barcodes[i].String] = true
			}
			if u.IsBase {
				bases++
				if u.UnitID != it.BaseUnitID {
					v.add(f("unit_id"), "not_base_unit", "satuan dasar barang ini ("+it.BaseUnitID.String()+")")
				}
				if !u.Conversion.Equal(decimal.NewFromInt(1)) {
					v.add(f("conversion"), "base_must_be_1", "1.000")
				}
			} else if u.UnitID == it.BaseUnitID {
				v.add(f("unit_id"), "base_unit_not_flagged", "is_base true untuk satuan dasar")
			}
		}
		if bases != 1 && len(req.Units) > 0 {
			v.add("units", "need_exactly_one_base", "tepat satu is_base true")
		}
		if err := v.err(); err != nil {
			return err
		}

		existing, err := q.ListItemUnits(ctx, id)
		if err != nil {
			return fmt.Errorf("satuan barang: %w", err)
		}
		byUnit := map[uuid.UUID]store.ItemUnit{}
		for _, e := range existing {
			byUnit[e.UnitID] = e
		}
		// Satuan yang dibuang tidak boleh masih punya harga (harga harus dibereskan dulu lewat PUT prices).
		// Harga di satuan yang memang tidak terdaftar (sisa data iAbu) bukan urusan PUT ini.
		prices, err := q.ListItemPrices(ctx, id)
		if err != nil {
			return fmt.Errorf("harga barang: %w", err)
		}
		for _, pr := range prices {
			if _, registered := byUnit[pr.UnitID]; registered && !seenUnit[pr.UnitID] {
				return apperr.BusinessRule("unit_has_prices", "Satuan yang dibuang masih punya harga; ubah harga dulu")
			}
		}
		for _, e := range existing { // buang dulu agar barcode-nya bebas dipakai baris lain
			if !seenUnit[e.UnitID] {
				if err := q.SoftDeleteItemUnit(ctx, e.ID); err != nil {
					return fmt.Errorf("hapus satuan: %w", err)
				}
			}
		}
		for i, u := range req.Units {
			if e, ok := byUnit[u.UnitID]; ok {
				if !e.Conversion.Equal(u.Conversion.Decimal) || e.IsBase != u.IsBase || e.Barcode != barcodes[i] {
					if err := q.UpdateItemUnit(ctx, store.UpdateItemUnitParams{
						ID: e.ID, Conversion: u.Conversion.Decimal, IsBase: u.IsBase, Barcode: barcodes[i]}); err != nil {
						return indexed(writeErr(err, "Satuan barang"), "units", i)
					}
				}
				continue
			}
			rowID, err := newID(u.ID)
			if err != nil {
				return err
			}
			if err := q.InsertItemUnit(ctx, store.InsertItemUnitParams{
				ID: rowID, ItemID: id, UnitID: u.UnitID, Conversion: u.Conversion.Decimal, IsBase: u.IsBase, Barcode: barcodes[i]}); err != nil {
				return indexed(writeErr(err, "Satuan barang"), "units", i)
			}
		}
		out, err = loadDetail(ctx, q, it)
		return err
	})
	return out, err
}

// ---- PUT /items/{id}/prices ----

type priceKey struct {
	unit   uuid.UUID
	outlet uuid.UUID // uuid.Nil = semua outlet
	level  string
	minQty string
}

func keyOf(unit uuid.UUID, outlet *uuid.UUID, level string, minQty decimal.Decimal) priceKey {
	k := priceKey{unit: unit, level: level, minQty: minQty.StringFixed(3)}
	if outlet != nil {
		k.outlet = *outlet
	}
	return k
}

// PutItemPrices mengganti seluruh daftar harga (global + override outlet + bertingkat min_qty).
// Baris dicocokkan lewat (unit, outlet, level, min_qty). Perubahan dicatat di audit log (price_change).
func (s *Service) PutItemPrices(ctx context.Context, actor auth.Principal, id uuid.UUID, req api.ItemPricesPutRequest) (api.ItemDetail, error) {
	var out api.ItemDetail
	err := store.WithTx(ctx, s.pool, func(q *store.Queries) error {
		it, err := q.GetItemForUpdate(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return notFound("Barang")
		}
		if err != nil {
			return fmt.Errorf("ambil barang: %w", err)
		}
		units, err := q.ListItemUnits(ctx, id)
		if err != nil {
			return fmt.Errorf("satuan barang: %w", err)
		}
		hasUnit := map[uuid.UUID]bool{}
		for _, u := range units {
			hasUnit[u.UnitID] = true
		}
		existing, err := q.ListItemPrices(ctx, id)
		if err != nil {
			return fmt.Errorf("harga barang: %w", err)
		}
		byKey := map[priceKey]store.ItemPrice{}
		for _, e := range existing {
			byKey[keyOf(e.UnitID, uuidPtr(e.OutletID), e.PriceLevel, e.MinQty)] = e
		}
		var v validator
		seen := map[priceKey]bool{}
		levels := make([]string, len(req.Prices))
		for i, p := range req.Prices {
			f := func(n string) string { return fmt.Sprintf("prices[%d].%s", i, n) }
			levels[i] = strings.ToLower(v.req(f("price_level"), p.PriceLevel, 30))
			if p.Price.IsNegative() {
				v.add(f("price"), "negative", ">= 0")
			}
			if p.MinQty.IsNegative() {
				v.add(f("min_qty"), "negative", ">= 0")
			}
			k := keyOf(p.UnitID, p.OutletID, levels[i], p.MinQty.Decimal)
			// Baris baru wajib memakai satuan barang ini. Baris yang sudah ada dibiarkan (data iAbu punya
			// harga di satuan yang tidak terdaftar; barang itu tetap harus bisa diedit).
			if _, known := byKey[k]; !hasUnit[p.UnitID] && !known {
				v.add(f("unit_id"), "not_item_unit", "salah satu satuan barang ini")
			}
			if seen[k] {
				v.add(f("price_level"), "duplicate", "kombinasi satuan, outlet, level, dan min_qty harus unik")
			}
			seen[k] = true
		}
		if err := v.err(); err != nil {
			return err
		}

		for _, e := range existing {
			if !seen[keyOf(e.UnitID, uuidPtr(e.OutletID), e.PriceLevel, e.MinQty)] {
				if err := q.SoftDeleteItemPrice(ctx, e.ID); err != nil {
					return fmt.Errorf("hapus harga: %w", err)
				}
			}
		}
		for i, p := range req.Prices {
			if e, ok := byKey[keyOf(p.UnitID, p.OutletID, levels[i], p.MinQty.Decimal)]; ok {
				if !e.Price.Equal(p.Price.Decimal) {
					if err := q.UpdateItemPrice(ctx, store.UpdateItemPriceParams{ID: e.ID, Price: p.Price.Decimal}); err != nil {
						return fmt.Errorf("ubah harga: %w", err)
					}
				}
				continue
			}
			rowID, err := newID(p.ID)
			if err != nil {
				return err
			}
			if err := q.InsertItemPrice(ctx, store.InsertItemPriceParams{ID: rowID, ItemID: id, UnitID: p.UnitID,
				OutletID: nullUUID(p.OutletID), PriceLevel: levels[i], MinQty: p.MinQty.Decimal, Price: p.Price.Decimal}); err != nil {
				return indexed(writeErr(err, "Harga"), "prices", i)
			}
		}

		after, err := q.ListItemPrices(ctx, id)
		if err != nil {
			return fmt.Errorf("harga barang: %w", err)
		}
		if !samePrices(existing, after) {
			if err := audit(ctx, q, actor, "price_change", "item", id, pricesJSON(existing), pricesJSON(after)); err != nil {
				return err
			}
		}
		out, err = loadDetail(ctx, q, it)
		return err
	})
	return out, err
}

func pricesJSON(rows []store.ItemPrice) []api.ItemPrice {
	out := make([]api.ItemPrice, len(rows))
	for i, r := range rows {
		out[i] = toItemPrice(r)
	}
	return out
}

// samePrices membandingkan dua daftar harga menurut isi (kunci + harga), bukan id baris.
func samePrices(a, b []store.ItemPrice) bool {
	if len(a) != len(b) {
		return false
	}
	m := map[priceKey]string{}
	for _, r := range a {
		m[keyOf(r.UnitID, uuidPtr(r.OutletID), r.PriceLevel, r.MinQty)] = r.Price.StringFixed(2)
	}
	for _, r := range b {
		if p, ok := m[keyOf(r.UnitID, uuidPtr(r.OutletID), r.PriceLevel, r.MinQty)]; !ok || p != r.Price.StringFixed(2) {
			return false
		}
	}
	return true
}

// ---- PUT /items/{id}/components ----

// PutItemComponents mengganti komposisi racikan. Hanya barang kind=compound; bahan harus barang
// stock biasa (racikan tidak bersarang) dan bukan barang itu sendiri.
func (s *Service) PutItemComponents(ctx context.Context, actor auth.Principal, id uuid.UUID, req api.ItemComponentsPutRequest) (api.ItemDetail, error) {
	var out api.ItemDetail
	err := store.WithTx(ctx, s.pool, func(q *store.Queries) error {
		it, err := q.GetItemForUpdate(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return notFound("Barang")
		}
		if err != nil {
			return fmt.Errorf("ambil barang: %w", err)
		}
		if it.Kind != store.ItemKindCompound {
			return apperr.BusinessRule("not_compound", "Komposisi hanya untuk barang racikan (kind compound)")
		}
		var v validator
		ids := make([]uuid.UUID, 0, len(req.Components))
		seen := map[uuid.UUID]bool{}
		for i, c := range req.Components {
			f := func(n string) string { return fmt.Sprintf("components[%d].%s", i, n) }
			if c.ComponentID == id {
				v.add(f("component_id"), "self_reference", "")
			}
			if seen[c.ComponentID] {
				v.add(f("component_id"), "duplicate", "")
			}
			seen[c.ComponentID] = true
			ids = append(ids, c.ComponentID)
			if !c.QtyBase.IsPositive() {
				v.add(f("qty_base"), "not_positive", "> 0")
			}
		}
		if err := v.err(); err != nil {
			return err
		}
		kinds, err := q.ListComponentItems(ctx, ids)
		if err != nil {
			return fmt.Errorf("cek bahan: %w", err)
		}
		kindOf := map[uuid.UUID]store.ItemKind{}
		for _, k := range kinds {
			kindOf[k.ID] = k.Kind
		}
		for i, c := range req.Components {
			f := fmt.Sprintf("components[%d].component_id", i)
			switch k, ok := kindOf[c.ComponentID]; {
			case !ok:
				v.add(f, "not_found", "")
			case k != store.ItemKindStock:
				v.add(f, "component_not_stock", "bahan harus barang kind stock")
			}
		}
		if err := v.err(); err != nil {
			return err
		}

		existing, err := q.ListItemComponents(ctx, id)
		if err != nil {
			return fmt.Errorf("komposisi barang: %w", err)
		}
		byComp := map[uuid.UUID]store.ItemComponent{}
		for _, e := range existing {
			byComp[e.ComponentID] = e
			if !seen[e.ComponentID] {
				if err := q.SoftDeleteItemComponent(ctx, e.ID); err != nil {
					return fmt.Errorf("hapus bahan: %w", err)
				}
			}
		}
		for i, c := range req.Components {
			if e, ok := byComp[c.ComponentID]; ok {
				if !e.QtyBase.Equal(c.QtyBase.Decimal) {
					if err := q.UpdateItemComponent(ctx, store.UpdateItemComponentParams{ID: e.ID, QtyBase: c.QtyBase.Decimal}); err != nil {
						return fmt.Errorf("ubah bahan: %w", err)
					}
				}
				continue
			}
			rowID, err := newID(c.ID)
			if err != nil {
				return err
			}
			if err := q.InsertItemComponent(ctx, store.InsertItemComponentParams{
				ID: rowID, ItemID: id, ComponentID: c.ComponentID, QtyBase: c.QtyBase.Decimal}); err != nil {
				return indexed(writeErr(err, "Bahan racikan"), "components", i)
			}
		}
		out, err = loadDetail(ctx, q, it)
		return err
	})
	return out, err
}

// StockFor mengembalikan ringkasan stok (satuan dasar) tiap barang di satu outlet; barang tanpa baris = 0.
// Dipakai untuk ?include=stock&outlet_id= pada GET /items dan GET /items/{id}.
func (s *Service) StockFor(ctx context.Context, actor auth.Principal, outletID uuid.UUID, ids []uuid.UUID) (map[uuid.UUID]api.ItemStock, error) {
	if err := actor.CheckOutlet(outletID); err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]api.ItemStock, len(ids))
	for _, id := range ids {
		out[id] = api.ItemStock{}
	}
	rows, err := store.New(s.pool).StockBalancesForItems(ctx, store.StockBalancesForItemsParams{OutletID: outletID, ItemIds: ids})
	if err != nil {
		return nil, fmt.Errorf("stok barang: %w", err)
	}
	for _, r := range rows {
		out[r.ItemID] = api.ItemStock{Qty: api.Qty{Decimal: r.Qty}, Value: api.Money{Decimal: r.Value}}
	}
	return out, nil
}
