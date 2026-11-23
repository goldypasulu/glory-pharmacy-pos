package auth

import (
	"crypto/rand"
	"fmt"
	"sync"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"

	"glorypos/server/internal/apperr"
	"glorypos/shared/api"
)

// BcryptCost dipakai untuk password dan PIN (CLAUDE.md: cost 12). Tes boleh
// menurunkannya lewat TestMain agar cepat; kode produksi tidak mengubahnya.
var BcryptCost = 12

const (
	minPasswordLen = 8  // karakter
	maxPasswordLen = 72 // byte; batas bcrypt, sisanya diabaikan diam-diam bila tidak ditolak
	pinLen         = 6
)

// ValidatePassword memeriksa aturan password baru. field = nama field untuk details.
func ValidatePassword(field, pw string) error {
	switch {
	case utf8.RuneCountInString(pw) < minPasswordLen:
		return apperr.Validation(fmt.Sprintf("Password minimal %d karakter", minPasswordLen),
			api.ErrorDetail{Field: field, Issue: "too_short", Expected: fmt.Sprintf(">= %d", minPasswordLen)})
	case len(pw) > maxPasswordLen:
		return apperr.Validation(fmt.Sprintf("Password maksimal %d byte", maxPasswordLen),
			api.ErrorDetail{Field: field, Issue: "too_long", Expected: fmt.Sprintf("<= %d", maxPasswordLen)})
	}
	return nil
}

// ValidatePIN: PIN tepat 6 digit angka.
func ValidatePIN(pin string) error {
	ok := len(pin) == pinLen
	for i := 0; ok && i < len(pin); i++ {
		ok = pin[i] >= '0' && pin[i] <= '9'
	}
	if !ok {
		return apperr.Validation("PIN harus 6 digit angka",
			api.ErrorDetail{Field: "pin", Issue: "invalid_format", Expected: "6 digit"})
	}
	return nil
}

// Hash membuat hash bcrypt untuk password atau PIN yang sudah divalidasi.
func Hash(secret string) (string, error) {
	h, err := bcrypt.GenerateFromPassword([]byte(secret), BcryptCost)
	if err != nil {
		return "", fmt.Errorf("bcrypt: %w", err)
	}
	return string(h), nil
}

// CheckHash: true bila secret cocok dengan hash. Hash kosong selalu gagal, tetapi
// tetap menjalankan bcrypt agar waktu responsnya sama (tidak membocorkan apakah
// username ada).
func CheckHash(hash, secret string) bool {
	if hash == "" {
		hash = dummyHash()
		_ = bcrypt.CompareHashAndPassword([]byte(hash), []byte(secret))
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(secret)) == nil
}

var (
	dummyOnce sync.Once
	dummy     string
)

func dummyHash() string {
	dummyOnce.Do(func() {
		b := make([]byte, 16)
		_, _ = rand.Read(b)
		h, err := bcrypt.GenerateFromPassword(b, BcryptCost)
		if err != nil {
			panic(fmt.Sprintf("bcrypt dummy: %v", err))
		}
		dummy = string(h)
	})
	return dummy
}
