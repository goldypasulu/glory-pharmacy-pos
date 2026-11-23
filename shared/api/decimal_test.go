package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

func TestFixedScaleOutput(t *testing.T) {
	v := struct {
		P Money `json:"p"`
		Q Qty   `json:"q"`
		C Cost  `json:"c"`
	}{Money{decimal.RequireFromString("12500")}, Qty{decimal.RequireFromString("1")}, Cost{decimal.RequireFromString("2828.5")}}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"p":"12500.00","q":"1.000","c":"2828.5000"}` {
		t.Fatalf("keluaran salah: %s", b)
	}
}

func TestFixedScaleInput(t *testing.T) {
	type in struct {
		P Money `json:"p"`
	}
	for _, tc := range []struct {
		json string
		ok   bool
		want string
	}{
		{`{"p":"12500.00"}`, true, "12500.00"},
		{`{"p":"12500"}`, true, "12500.00"},
		{`{"p":"12500.000"}`, true, "12500.00"}, // nol berlebih tidak mengubah nilai
		{`{"p":"12500.005"}`, false, ""},        // presisi berlebih ditolak, bukan dibulatkan
		{`{"p":12500}`, false, ""},              // angka JSON ditolak: harus string
		{`{"p":"abc"}`, false, ""},
		{`{"p":"1e2"}`, true, "100.00"},
	} {
		var v in
		err := json.Unmarshal([]byte(tc.json), &v)
		if (err == nil) != tc.ok {
			t.Errorf("%s: err = %v, ok harap %v", tc.json, err, tc.ok)
			continue
		}
		if tc.ok && v.P.StringFixed(2) != tc.want {
			t.Errorf("%s: nilai %s, harap %s", tc.json, v.P.StringFixed(2), tc.want)
		}
	}
}

func TestOpt(t *testing.T) {
	var v struct {
		A Opt[string]    `json:"a"`
		B Opt[uuid.UUID] `json:"b"`
		C Opt[string]    `json:"c"`
	}
	id := uuid.Must(uuid.NewV7())
	if err := json.Unmarshal([]byte(`{"a":null,"b":"`+id.String()+`"}`), &v); err != nil {
		t.Fatal(err)
	}
	if !v.A.Set || v.A.Value != nil {
		t.Errorf("null harus Set tanpa nilai: %+v", v.A)
	}
	if !v.B.Set || v.B.Value == nil || *v.B.Value != id {
		t.Errorf("uuid salah: %+v", v.B)
	}
	if v.C.Set {
		t.Errorf("field yang tidak dikirim tidak boleh Set: %+v", v.C)
	}
	if err := json.Unmarshal([]byte(`{"b":"bukan-uuid"}`), &v); err == nil || !strings.Contains(err.Error(), "UUID") {
		t.Errorf("uuid rusak harus error, err = %v", err)
	}
}

func TestOptMarshalRoundTrip(t *testing.T) {
	type patch struct {
		A Opt[string] `json:"a,omitzero"`
		B Opt[string] `json:"b,omitzero"`
		C Opt[string] `json:"c,omitzero"`
	}
	v := "x"
	b, err := json.Marshal(patch{A: Opt[string]{Set: true, Value: &v}, B: Opt[string]{Set: true}})
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"a":"x","b":null}` { // c tidak di-set: tidak ikut terkirim
		t.Fatalf("keluaran = %s", b)
	}
	var back patch
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if !back.A.Set || !back.B.Set || back.B.Value != nil || back.C.Set {
		t.Fatalf("round trip salah: %+v", back)
	}
}
