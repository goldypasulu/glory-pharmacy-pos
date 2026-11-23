package api

import (
	"slices"
	"time"

	"github.com/google/uuid"
)

// Peran user (enum user_role di db/schema.sql).
const (
	RoleOwner      = "owner"
	RoleAdmin      = "admin"
	RoleSupervisor = "supervisor"
	RolePharmacist = "pharmacist"
	RoleCashier    = "cashier"
)

// Roles berisi semua peran yang sah, urut dari yang paling berwenang.
var Roles = []string{RoleOwner, RoleAdmin, RoleSupervisor, RolePharmacist, RoleCashier}

// ValidRole: true bila r salah satu peran di Roles.
func ValidRole(r string) bool {
	return slices.Contains(Roles, r)
}

// LoginRequest adalah badan POST /auth/login.
type LoginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// RefreshRequest adalah badan POST /auth/refresh dan POST /auth/logout.
type RefreshRequest struct {
	RefreshToken string `json:"refresh_token"`
}

// TokenResponse adalah respons login dan refresh.
type TokenResponse struct {
	AccessToken      string    `json:"access_token"`
	AccessExpiresAt  time.Time `json:"access_expires_at"`
	RefreshToken     string    `json:"refresh_token"`
	RefreshExpiresAt time.Time `json:"refresh_expires_at"`
	User             User      `json:"user"`
}

// User = kolom users tanpa password_hash dan pin_hash (juga tanpa kolom sync lama), + outlet_ids.
type User struct {
	ID                uuid.UUID   `json:"id"`
	Username          string      `json:"username"`
	FullName          string      `json:"full_name"`
	Role              string      `json:"role"`
	MustResetPassword bool        `json:"must_reset_password"`
	IsActive          bool        `json:"is_active"`
	HasPin            bool        `json:"has_pin"`
	LegacyRef         *string     `json:"legacy_ref"`
	CreatedAt         time.Time   `json:"created_at"`
	UpdatedAt         time.Time   `json:"updated_at"`
	DeletedAt         *time.Time  `json:"deleted_at"`
	OutletIDs         []uuid.UUID `json:"outlet_ids"`
}

// OutletRef adalah ringkasan outlet di GET /auth/me.
type OutletRef struct {
	ID       uuid.UUID `json:"id"`
	Code     string    `json:"code"`
	Name     string    `json:"name"`
	Timezone string    `json:"timezone"`
}

// MeResponse adalah respons GET /auth/me.
type MeResponse struct {
	User    User        `json:"user"`
	Outlets []OutletRef `json:"outlets"`
}

// UserCreateRequest adalah badan POST /users. Password opsional: bila diisi, user wajib
// menggantinya saat login pertama; bila kosong, user belum bisa login.
type UserCreateRequest struct {
	ID        *uuid.UUID  `json:"id"`
	Username  string      `json:"username"`
	FullName  string      `json:"full_name"`
	Role      string      `json:"role"`
	OutletIDs []uuid.UUID `json:"outlet_ids"`
	Password  *string     `json:"password"`
}

// UserPatchRequest adalah badan PATCH /users/{id}. Field nil = tidak diubah.
type UserPatchRequest struct {
	UpdatedAt *time.Time   `json:"updated_at"`
	FullName  *string      `json:"full_name"`
	Role      *string      `json:"role"`
	IsActive  *bool        `json:"is_active"`
	OutletIDs *[]uuid.UUID `json:"outlet_ids"`
}

// PasswordRequest adalah badan PUT /users/{id}/password. current_password wajib bila
// mengganti password sendiri.
type PasswordRequest struct {
	Password        string  `json:"password"`
	CurrentPassword *string `json:"current_password"`
}

// PinRequest adalah badan PUT /users/{id}/pin.
type PinRequest struct {
	Pin string `json:"pin"`
}

// List adalah bentuk respons daftar: {"data": [...], "next_cursor": "..." | null}.
type List[T any] struct {
	Data       []T     `json:"data"`
	NextCursor *string `json:"next_cursor"`
}
