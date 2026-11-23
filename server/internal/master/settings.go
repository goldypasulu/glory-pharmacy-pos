package master

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"glorypos/server/internal/apperr"
	"glorypos/server/internal/auth"
	"glorypos/server/internal/store"
	"glorypos/shared/api"
)

var settingKeyRe = regexp.MustCompile(`^[a-z0-9_.]{1,100}$`)

func toSetting(s store.Setting) api.Setting {
	return api.Setting{OutletID: uuidPtr(s.OutletID), Key: s.Key, Value: json.RawMessage(s.Value), UpdatedAt: s.UpdatedAt.UTC()}
}

// ListSettings mengembalikan nilai berlaku per key: global, ditimpa override outlet bila outletID diisi.
// Tiap baris memuat outlet_id sumbernya (null = global).
func (s *Service) ListSettings(ctx context.Context, p auth.Principal, outletID *uuid.UUID) (api.List[api.Setting], error) {
	if outletID != nil {
		if err := checkOutletAccess(p, *outletID); err != nil {
			return api.List[api.Setting]{}, err
		}
	}
	rows, err := store.New(s.pool).ListSettingsForScope(ctx, nullUUID(outletID))
	if err != nil {
		return api.List[api.Setting]{}, fmt.Errorf("daftar pengaturan: %w", err)
	}
	// Urutan (key, outlet NULL dulu): baris terakhir per key = yang berlaku.
	out := make([]api.Setting, 0, len(rows))
	for _, r := range rows {
		if n := len(out); n > 0 && out[n-1].Key == r.Key {
			out[n-1] = toSetting(r)
			continue
		}
		out = append(out, toSetting(r))
	}
	return api.List[api.Setting]{Data: out}, nil
}

// PutSetting menyimpan nilai (upsert per outlet_id + key). Satu baris per scope, walau outlet_id null.
func (s *Service) PutSetting(ctx context.Context, actor auth.Principal, key string, req api.SettingPutRequest) (api.Setting, error) {
	var v validator
	if !settingKeyRe.MatchString(key) {
		v.add("key", "invalid_format", "1-100 karakter: a-z, 0-9, titik, garis bawah")
	}
	val := bytes.TrimSpace(req.Value)
	if len(val) == 0 || bytes.Equal(val, []byte("null")) {
		v.add("value", "required", "nilai JSON selain null")
	}
	if err := v.err(); err != nil {
		return api.Setting{}, err
	}
	if req.OutletID != nil {
		if err := checkOutletAccess(actor, *req.OutletID); err != nil {
			return api.Setting{}, err
		}
	} else if !actor.HasRole(api.RoleOwner, api.RoleAdmin) {
		return api.Setting{}, apperr.New(api.CodeForbidden, "Hanya owner atau admin yang boleh mengubah pengaturan global")
	}
	id, err := newID(nil)
	if err != nil {
		return api.Setting{}, err
	}
	var out api.Setting
	err = store.WithTx(ctx, s.pool, func(q *store.Queries) error {
		var before any
		if cur, err := q.GetSettingForUpdate(ctx, store.GetSettingForUpdateParams{Key: key, OutletID: nullUUID(req.OutletID)}); err == nil {
			before = map[string]any{"value": json.RawMessage(cur.Value)}
		} else if err != pgx.ErrNoRows {
			return fmt.Errorf("ambil pengaturan: %w", err)
		}
		row, err := q.UpsertSetting(ctx, store.UpsertSettingParams{ID: id, Key: key, Value: val, OutletID: nullUUID(req.OutletID)})
		if err != nil {
			return writeErr(err, "Pengaturan")
		}
		out = toSetting(row)
		return audit(ctx, q, actor, "setting_change", "setting", row.ID, before,
			map[string]any{"key": key, "outlet_id": req.OutletID, "value": json.RawMessage(val)})
	})
	return out, err
}
