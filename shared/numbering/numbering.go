// Package numbering membentuk dan memverifikasi nomor dokumen Glory POS:
// {OUTLET}-{DEVICE}-{YYMM}-{urut 5 digit}, mis. UTM-K1-2611-00042.
// DEVICE = kode stasiun kasir (devices.code) atau "W" untuk dokumen tanpa
// stasiun. Urut dibatasi 1..99999 per stasiun per periode YYMM.
package numbering

import (
	"errors"
	"fmt"
	"strconv"
)

var ErrInvalid = errors.New("format nomor dokumen tidak valid")

// Format merakit nomor dari bagiannya. yy: tahun (0-99), mm: bulan (1-12),
// seq: urutan per stasiun per bulan (1-99999).
func Format(outlet, device string, yy, mm, seq int) (string, error) {
	if err := validCode(outlet, "outlet"); err != nil {
		return "", err
	}
	if err := validCode(device, "device"); err != nil {
		return "", err
	}
	if yy < 0 || yy > 99 {
		return "", fmt.Errorf("%w: yy %d di luar 0-99", ErrInvalid, yy)
	}
	if mm < 1 || mm > 12 {
		return "", fmt.Errorf("%w: bulan %d di luar 1-12", ErrInvalid, mm)
	}
	if seq < 1 || seq > 99999 {
		return "", fmt.Errorf("%w: urutan %d di luar 1-99999", ErrInvalid, seq)
	}
	return fmt.Sprintf("%s-%s-%02d%02d-%05d", outlet, device, yy, mm, seq), nil
}

// ParseParts memecah nomor menjadi bagian-bagiannya dan memverifikasi
// bentuknya. Parse = validasi saja.
func ParseParts(s string) (outlet, device string, yy, mm, seq int, err error) {
	parts := splitDash(s)
	if len(parts) != 4 {
		return "", "", 0, 0, 0, fmt.Errorf("%w: harus 4 segmen (outlet-device-yyMM-urut), dapat %d", ErrInvalid, len(parts))
	}
	outlet, device = parts[0], parts[1]
	if err := validCode(outlet, "outlet"); err != nil {
		return "", "", 0, 0, 0, err
	}
	if err := validCode(device, "device"); err != nil {
		return "", "", 0, 0, 0, err
	}
	period := parts[2]
	if len(period) != 4 || !isDigits(period) {
		return "", "", 0, 0, 0, fmt.Errorf("%w: periode harus 4 digit YYMM, dapat %q", ErrInvalid, period)
	}
	yy, _ = strconv.Atoi(period[:2])
	mm, _ = strconv.Atoi(period[2:])
	if mm < 1 || mm > 12 {
		return "", "", 0, 0, 0, fmt.Errorf("%w: bulan %d di luar 1-12", ErrInvalid, mm)
	}
	seqStr := parts[3]
	if len(seqStr) != 5 || !isDigits(seqStr) {
		return "", "", 0, 0, 0, fmt.Errorf("%w: urutan harus 5 digit, dapat %q", ErrInvalid, seqStr)
	}
	seq, _ = strconv.Atoi(seqStr)
	if seq < 1 || seq > 99999 {
		return "", "", 0, 0, 0, fmt.Errorf("%w: urutan 0 tidak dipakai (mulai 1)", ErrInvalid)
	}
	return outlet, device, yy, mm, seq, nil
}

// Parse memverifikasi bahwa s merupakan nomor dokumen yang valid.
func Parse(s string) error {
	_, _, _, _, _, err := ParseParts(s)
	return err
}

// validCode: kode outlet/device mengikuti skema (varchar(20)): tidak kosong
// dan tanpa tanda hubung agar nomor tetap dapat dipecah kembali.
func validCode(s, what string) error {
	if s == "" {
		return fmt.Errorf("%w: %s kosong", ErrInvalid, what)
	}
	if len(s) > 20 {
		return fmt.Errorf("%w: %s maksimal 20 karakter", ErrInvalid, what)
	}
	for _, r := range s {
		if r == '-' {
			return fmt.Errorf("%w: %s tidak boleh mengandung '-'", ErrInvalid, what)
		}
	}
	return nil
}

func splitDash(s string) []string {
	out := make([]string, 0, 4)
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '-' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	out = append(out, s[start:])
	return out
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
