package numbering

import "testing"

// Format nomor nota: {OUTLET}-{DEVICE}-{YYMM}-{urut 5 digit}, mis. UTM-K1-2611-00042.

func TestFormat(t *testing.T) {
	got, err := Format("UTM", "K1", 26, 11, 42)
	if err != nil {
		t.Fatal(err)
	}
	if got != "UTM-K1-2611-00042" {
		t.Errorf("format salah: %q", got)
	}
	// Urut 5 digit, dibelakang-nol.
	got, _ = Format("UTM", "W", 26, 11, 5)
	if got != "UTM-W-2611-00005" {
		t.Errorf("format salah: %q", got)
	}
}

func TestFormatValidasi(t *testing.T) {
	if _, err := Format("UTM", "K1", 26, 11, 0); err == nil {
		t.Error("urut 0 harus error")
	}
	if _, err := Format("UTM", "K1", 26, 11, 100000); err == nil {
		t.Error("urut > 99999 harus error")
	}
	if _, err := Format("UTM", "K1", 26, 0, 1); err == nil {
		t.Error("bulan 0 harus error")
	}
	if _, err := Format("UTM", "K1", 26, 13, 1); err == nil {
		t.Error("bulan 13 harus error")
	}
	if _, err := Format("UTM", "K1", 26, 11, -1); err == nil {
		t.Error("urut negatif harus error")
	}
	if _, err := Format("", "K1", 26, 11, 1); err == nil {
		t.Error("outlet kosong harus error")
	}
}

func TestParse(t *testing.T) {
	// Parse kebalikan dari Format.
	if err := RoundTrip("UTM-K1-2611-00042"); err != nil {
		t.Fatal(err)
	}
	if err := RoundTrip("UTM-W-2611-00001"); err != nil {
		t.Fatal(err)
	}
}

func TestParseFormatSalah(t *testing.T) {
	cases := []string{
		"",
		"UTM-K1-2611",         // kurang urut
		"UTM-K1-2611-00042-X", // lebih banyak segmen
		"UTM-K1-26-11-00042",  // periode bukan YYMM
		"UTM-K1-2611-0042",    // urut 4 digit
		"UTM-K1-2611-000421",  // urut 6 digit
		"UTM--2611-00042",     // device kosong
		"UTM-K1-261-00042",    // periode 3 digit
	}
	for _, s := range cases {
		if err := Parse(s); err == nil {
			t.Errorf("Parse(%q) seharusnya error", s)
		}
	}
}

// RoundTrip: parse lalu format lagi harus menghasilkan string yang sama.
func RoundTrip(s string) error {
	// Parse mengembalikan bagian; Format merakitnya.
	outlet, device, yy, mm, seq, err := ParseParts(s)
	if err != nil {
		return err
	}
	got, err := Format(outlet, device, yy, mm, seq)
	if err != nil {
		return err
	}
	if got != s {
		return &roundTripError{got, s}
	}
	return nil
}

type roundTripError struct{ got, want string }

func (e *roundTripError) Error() string { return "round-trip gagal: got " + e.got + " want " + e.want }
