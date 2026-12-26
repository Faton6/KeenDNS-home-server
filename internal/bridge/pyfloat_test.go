package bridge

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
)

func TestPyFloatMarshalJSON(t *testing.T) {
	cases := []struct {
		value pyFloat
		want  string
	}{
		{0, "0.0"},
		{pyFloat(math.Copysign(0, -1)), "-0.0"},
		{12.3, "12.3"},
		{12, "12.0"},
		{0.25, "0.25"},
		{1.25, "1.25"},
		{4102444800, "4102444800.0"},
		{1e16, "1e+16"},
		{1.5e16, "1.5e+16"},
		{1e-5, "1e-05"},
		{0.0001, "0.0001"},
		{-3.5, "-3.5"},
	}
	for _, tc := range cases {
		raw, err := json.Marshal(tc.value)
		if err != nil {
			t.Errorf("json.Marshal(%v): %v", float64(tc.value), err)
			continue
		}
		if string(raw) != tc.want {
			t.Errorf("json.Marshal(%v) = %s, ожидалось %s", float64(tc.value), raw, tc.want)
		}
	}
}

func TestPyFloatRejectsNonFinite(t *testing.T) {
	for _, value := range []pyFloat{pyFloat(math.NaN()), pyFloat(math.Inf(1)), pyFloat(math.Inf(-1))} {
		if _, err := json.Marshal(value); err == nil {
			t.Errorf("json.Marshal(%v) без ошибки", float64(value))
		}
	}
}

func TestPyFloatInStructAndPointer(t *testing.T) {
	type sample struct {
		Zero  pyFloat  `json:"zero"`
		Whole pyFloat  `json:"whole"`
		Ptr   *pyFloat `json:"ptr"`
	}
	ptr := pyFloat(7)
	raw, err := json.Marshal(sample{Zero: 0, Whole: 4102444800, Ptr: &ptr})
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	want := `{"zero":0.0,"whole":4102444800.0,"ptr":7.0}`
	if string(raw) != want {
		t.Errorf("json = %s, ожидалось %s", raw, want)
	}
}

// TestPyFloatResponseStructs — регрессия видов чисел в ответах lab-bridge:
// Python всегда сериализует эти поля как float (0.0, 100.0, 4102444800.0),
// даже когда значение целое; parity harness различает int и float.
func TestPyFloatResponseStructs(t *testing.T) {
	expires := pyFloat(4102444800)
	row := moduleRow{Name: "hub", Expires: &expires}
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatalf("moduleRow: %v", err)
	}
	if !strings.Contains(string(raw), `"expires":4102444800.0`) {
		t.Errorf("moduleRow JSON = %s, ожидалось expires:4102444800.0", raw)
	}
	usage := omniUsageInfo{Requests: 1, Tokens: 2, Cost: pyFloat(100), OkPct: pyFloat(100)}
	raw, err = json.Marshal(usage)
	if err != nil {
		t.Fatalf("omniUsageInfo: %v", err)
	}
	if !strings.Contains(string(raw), `"cost":100.0,"ok_pct":100.0`) {
		t.Errorf("omniUsageInfo JSON = %s, ожидались cost/ok_pct как float", raw)
	}
	iface := networkIface{Name: "eth0", RxMbps: pyFloat(0), TxMbps: pyFloat(2)}
	raw, err = json.Marshal(iface)
	if err != nil {
		t.Fatalf("networkIface: %v", err)
	}
	if !strings.Contains(string(raw), `"rx_mbps":0.0,"tx_mbps":2.0`) {
		t.Errorf("networkIface JSON = %s, ожидались rx/tx как float", raw)
	}
	jobDoc := job{ID: "a", Action: "x", State: "running", Started: pyFloat(1766700000)}
	raw, err = json.Marshal(jobDoc)
	if err != nil {
		t.Fatalf("job: %v", err)
	}
	if !strings.Contains(string(raw), `"started":1766700000.0`) {
		t.Errorf("job JSON = %s, ожидалось started как float", raw)
	}
}
