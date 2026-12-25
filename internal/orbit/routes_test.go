package orbit_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/Faton6/home-lab/internal/orbit"
)

const testUUID = "123e4567-e89b-12d3-a456-426614174000"

// canonicalJSON нормализует значение через JSON (ключи отсортированы, числа
// как в json.Number), чтобы сравнивать Go-результат с Python-фикстурой
// семантически, а не побайтово.
func canonicalJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	var x any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&x); err != nil {
		t.Fatalf("json.Decode: %v", err)
	}
	out, err := json.Marshal(x)
	if err != nil {
		t.Fatalf("json.Marshal(canon): %v", err)
	}
	return string(out)
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func toStrings(v any) []string {
	switch s := v.(type) {
	case []string:
		return s
	case []any:
		out := make([]string, 0, len(s))
		for _, item := range s {
			str, _ := item.(string)
			out = append(out, str)
		}
		return out
	}
	return nil
}

// --------------------------------------------------------------------------
// Порт orbit/test_routes.py

func TestPaste(t *testing.T) {
	got, err := orbit.NormalizeRoutes([]string{
		"https://Example.org/path, *.example.org;192.0.2.0/24\n2001:db8::1",
		"пример.рф",
	}, false, "")
	if err != nil {
		t.Fatalf("NormalizeRoutes: %v", err)
	}
	want := []string{"example.org", "192.0.2.0/24", "2001:db8::1", "xn--e1afmkfd.xn--p1ai"}
	if !equalStrings(got, want) {
		t.Fatalf("NormalizeRoutes = %v, ожидалось %v", got, want)
	}
}

func TestScopeAndRuleOrder(t *testing.T) {
	groups := map[string][]string{"youtube": {"2001:db8::/32"}, "discord": {"192.0.2.0/24"}}
	profile := orbit.Build(orbit.Node{StreamSettings: map[string]any{}}, nil,
		[]string{"youtube", "telegram"}, []string{"example.org", "8.8.8.8"}, true, groups, nil)

	routing, ok := profile["routing"].(map[string]any)
	if !ok {
		t.Fatalf("profile[routing] не map: %T", profile["routing"])
	}
	rules, ok := routing["rules"].([]any)
	if !ok || len(rules) != 3 {
		t.Fatalf("ожидалось 3 правила (site, network, default), получено %d: %v", len(rules), routing["rules"])
	}
	site := rules[0].(map[string]any)
	network := rules[1].(map[string]any)
	def := rules[2].(map[string]any)

	wantSites := []string{"geosite:youtube", "geosite:telegram", "domain:example.org"}
	if gotSites := toStrings(site["domain"]); !equalStrings(gotSites, wantSites) {
		t.Fatalf("site.domain = %v, ожидалось %v", gotSites, wantSites)
	}
	gotIPs := toStrings(network["ip"])
	wantIPs := append([]string{}, orbit.ServiceCIDRs["telegram"]...)
	wantIPs = append(wantIPs, "2001:db8::/32", "8.8.8.8")
	sortedGot := append([]string{}, gotIPs...)
	sortedWant := append([]string{}, wantIPs...)
	sort.Strings(sortedGot)
	sort.Strings(sortedWant)
	if !equalStrings(sortedGot, sortedWant) {
		t.Fatalf("network.ip = %v, ожидалось (без порядка) %v", gotIPs, wantIPs)
	}
	for _, needle := range []string{"149.154.160.0/20", "2001:b28:f23d::/48"} {
		found := false
		for _, ip := range gotIPs {
			if ip == needle {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("в network.ip нет %q: %v", needle, gotIPs)
		}
	}
	if def["outboundTag"] != "direct" {
		t.Fatalf("default.outboundTag = %v, ожидалось direct", def["outboundTag"])
	}
	sites, ips := orbit.RouteTargets(nil, nil, groups)
	if len(sites) != 0 || len(ips) != 0 {
		t.Fatalf("RouteTargets(nil, nil, groups) = %v, %v, ожидалось пусто", sites, ips)
	}
}

func TestInvalidRanges(t *testing.T) {
	for _, value := range []string{"192.0.2.1/24", "300.1.1.1", "bad host", "geoip:unknown", "2001:db8::/130"} {
		t.Run(value, func(t *testing.T) {
			if _, err := orbit.NormalizeRoutes([]string{value}, false, ""); err == nil {
				t.Fatalf("NormalizeRoutes(%q): ожидалась ошибка", value)
			}
		})
	}
	if _, err := orbit.NormalizeRoutes([]string{"example.org"}, true, "discord"); err == nil {
		t.Fatal("NormalizeRoutes(networksOnly): ожидалась ошибка на домен")
	}
	if _, err := orbit.NormalizeRoutes([]string{"geoip:google"}, false, "youtube"); err == nil {
		t.Fatal("NormalizeRoutes: geoip-цель для youtube должна отклоняться (SHARED пуст)")
	}
}

func TestNoCompanyGeoIPAndFlatVLESS(t *testing.T) {
	profile := orbit.Build(orbit.Node{StreamSettings: map[string]any{}}, nil,
		[]string{"twitter", "netflix", "telegram"}, nil, false, nil, nil)
	raw, err := json.Marshal(profile["routing"])
	if err != nil {
		t.Fatalf("json.Marshal(routing): %v", err)
	}
	if strings.Contains(string(raw), "geoip:") {
		t.Fatalf("в routing не должно быть geoip:-правил: %s", raw)
	}
	node, err := orbit.ParseVLESS("vless://123e4567-e89b-12d3-a456-426614174000@example.org:443?security=tls&type=tcp")
	if err != nil {
		t.Fatalf("ParseVLESS: %v", err)
	}
	want := map[string]any{
		"address": "example.org", "port": 443, "id": testUUID, "encryption": "none", "flow": "",
	}
	if got, wantJSON := canonicalJSON(t, node.Settings), canonicalJSON(t, want); got != wantJSON {
		t.Fatalf("vless settings = %s, ожидалось %s", got, wantJSON)
	}
}

func TestLegacyVnextNodesAreFlattened(t *testing.T) {
	legacy := orbit.Node{
		Protocol: "vless",
		Settings: map[string]any{"vnext": []any{map[string]any{
			"address": "example.org", "port": 443,
			"users": []any{map[string]any{"id": testUUID, "encryption": "none", "flow": ""}},
		}}},
		StreamSettings: map[string]any{"network": "tcp", "security": "tls",
			"tlsSettings": map[string]any{"serverName": "example.org"}},
	}
	profile := orbit.Build(legacy, []orbit.Pool{{ProviderID: 1, Nodes: []orbit.Node{legacy}}},
		[]string{"telegram"}, nil, false, map[string][]string{}, nil)
	outbounds, ok := profile["outbounds"].([]any)
	if !ok {
		t.Fatalf("profile[outbounds] не []any: %T", profile["outbounds"])
	}
	found := 0
	for _, rawOut := range outbounds {
		out := rawOut.(map[string]any)
		if out["protocol"] != "vless" {
			continue
		}
		settings, ok := out["settings"].(map[string]any)
		if !ok {
			t.Fatalf("settings не map: %T", out["settings"])
		}
		if _, has := settings["vnext"]; has {
			t.Fatalf("vnext не должен оставаться после flat(): %v", settings)
		}
		canon := canonicalJSON(t, settings)
		if !strings.Contains(canon, `"address":"example.org"`) || !strings.Contains(canon, `"port":443`) {
			t.Fatalf("плоские settings потеряли address/port: %s", canon)
		}
		found++
	}
	if found == 0 {
		t.Fatal("в profile нет ни одного vless-исходящего")
	}
}

// --------------------------------------------------------------------------
// Новые тесты (Review Focus 3: IPv6/punycode/CIDR host bits)

func TestIPv6Canonicalization(t *testing.T) {
	got, err := orbit.NormalizeRoutes([]string{
		"2001:0db8:0000:0000:0000:0000:0000:0001",
		"2001:0db8::/32",
	}, false, "")
	if err != nil {
		t.Fatalf("NormalizeRoutes: %v", err)
	}
	want := []string{"2001:db8::1", "2001:db8::/32"}
	if !equalStrings(got, want) {
		t.Fatalf("NormalizeRoutes = %v, ожидалось %v", got, want)
	}
	host, err := orbit.Hostname("2001:4860:4860:0000:0000:0000:0000:8888")
	if err != nil {
		t.Fatalf("Hostname: %v", err)
	}
	if host != "2001:4860:4860::8888" {
		t.Fatalf("Hostname = %q, ожидалось %q", host, "2001:4860:4860::8888")
	}
}

func TestPunycode(t *testing.T) {
	got, err := orbit.NormalizeRoutes([]string{"пример.рф", "ПРИМЕР.РФ", "münchen.de"}, false, "")
	if err != nil {
		t.Fatalf("NormalizeRoutes: %v", err)
	}
	want := []string{"xn--e1afmkfd.xn--p1ai", "xn--mnchen-3ya.de"}
	if !equalStrings(got, want) {
		t.Fatalf("NormalizeRoutes = %v, ожидалось %v", got, want)
	}
}

func TestCIDRHostBits(t *testing.T) {
	_, err := orbit.NormalizeRoutes([]string{"192.0.2.1/24"}, false, "")
	if err == nil {
		t.Fatal("NormalizeRoutes(192.0.2.1/24): ожидалась ошибка хостовых битов")
	}
	const want = "Проверьте адрес «192.0.2.1/24». Для CIDR укажите начало сети, например 192.0.2.0/24."
	if err.Error() != want {
		t.Fatalf("ошибка = %q, ожидалось %q", err.Error(), want)
	}
}

func TestNormalizeRoutesLimit(t *testing.T) {
	values := make([]string, 0, 2049)
	for i := 0; i < 2048; i++ {
		values = append(values, fmt.Sprintf("d%d.example.org", i))
	}
	if _, err := orbit.NormalizeRoutes(values, false, ""); err != nil {
		t.Fatalf("2048 адресов должны приниматься: %v", err)
	}
	values = append(values, "extra.example.org")
	_, err := orbit.NormalizeRoutes(values, false, "")
	if err == nil || err.Error() != "Допустимо до 2048 адресов в списке" {
		t.Fatalf("2049-й адрес: err = %v, ожидалось «Допустимо до 2048 адресов в списке»", err)
	}
}

// --------------------------------------------------------------------------
// Таблица кейсов, сгенерированная из Python-эталона (testdata/orbit_cases.json)

type casesFixture struct {
	Vless []struct {
		Name  string      `json:"name"`
		Link  string      `json:"link"`
		OK    *orbit.Node `json:"ok"`
		Error *string     `json:"error"`
	} `json:"vless"`
	Feed []struct {
		Name    string                  `json:"name"`
		Text    string                  `json:"text"`
		Group   string                  `json:"group"`
		OK      map[string][]orbit.Node `json:"ok"`
		Skipped int                     `json:"skipped"`
		Error   *string                 `json:"error"`
	} `json:"feed"`
	NormalizeRoutes []struct {
		Name         string   `json:"name"`
		Values       []string `json:"values"`
		NetworksOnly bool     `json:"networks_only"`
		Service      *string  `json:"service"`
		OK           []string `json:"ok"`
		Error        *string  `json:"error"`
	} `json:"normalize_routes"`
	Hostname []struct {
		Name  string  `json:"name"`
		Input string  `json:"input"`
		OK    *string `json:"ok"`
		Error *string `json:"error"`
	} `json:"hostname"`
	RouteTargets []struct {
		Name     string              `json:"name"`
		Services []string            `json:"services"`
		Domains  []string            `json:"domains"`
		Networks map[string][]string `json:"networks"`
		Sites    []string            `json:"sites"`
		IPs      []string            `json:"ips"`
	} `json:"route_targets"`
	Eligible []struct {
		Name      string           `json:"name"`
		Providers []orbit.Provider `json:"providers"`
		Usage     [][]float64      `json:"usage"`
		Count     int              `json:"count"`
		User      int              `json:"user"`
		Mode      string           `json:"mode"`
		Pools     []orbit.Pool     `json:"pools"`
	} `json:"eligible"`
	Build []struct {
		Name     string              `json:"name"`
		Exit     orbit.Node          `json:"exit"`
		Pools    []orbit.Pool        `json:"pools"`
		Services []string            `json:"services"`
		Domains  []string            `json:"domains"`
		Mobile   bool                `json:"mobile"`
		Networks map[string][]string `json:"networks"`
		WSExit   *orbit.Node         `json:"ws_exit"`
		Profile  json.RawMessage     `json:"profile"`
	} `json:"build"`
}

func TestCasesFixture(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "orbit_cases.json"))
	if err != nil {
		t.Fatalf("чтение testdata/orbit_cases.json: %v", err)
	}
	var fx casesFixture
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatalf("разбор testdata/orbit_cases.json: %v", err)
	}
	if len(fx.Vless) == 0 || len(fx.Feed) == 0 || len(fx.NormalizeRoutes) == 0 ||
		len(fx.Hostname) == 0 || len(fx.RouteTargets) == 0 || len(fx.Eligible) == 0 || len(fx.Build) == 0 {
		t.Fatalf("фикстура неполная: vless=%d feed=%d normalize=%d hostname=%d targets=%d eligible=%d build=%d",
			len(fx.Vless), len(fx.Feed), len(fx.NormalizeRoutes), len(fx.Hostname),
			len(fx.RouteTargets), len(fx.Eligible), len(fx.Build))
	}

	t.Run("vless", func(t *testing.T) {
		for _, tc := range fx.Vless {
			t.Run(tc.Name, func(t *testing.T) {
				got, err := orbit.ParseVLESS(tc.Link)
				if tc.Error != nil {
					if err == nil {
						t.Fatalf("ожидалась ошибка %q, получено %v", *tc.Error, got)
					}
					if err.Error() != *tc.Error {
						t.Fatalf("ошибка = %q, ожидалось %q", err.Error(), *tc.Error)
					}
					return
				}
				if err != nil {
					t.Fatalf("неожиданная ошибка: %v", err)
				}
				if gotJSON, wantJSON := canonicalJSON(t, got), canonicalJSON(t, *tc.OK); gotJSON != wantJSON {
					t.Fatalf("node = %s, ожидалось %s", gotJSON, wantJSON)
				}
			})
		}
	})

	t.Run("feed", func(t *testing.T) {
		for _, tc := range fx.Feed {
			t.Run(tc.Name, func(t *testing.T) {
				nodes, skipped, err := orbit.Feed(tc.Text, tc.Group)
				if tc.Error != nil {
					// Для feed сравниваем только факт ошибки: часть ошибок приходит
					// из Python-кодеков base64/UTF-8 с платформенным текстом.
					if err == nil {
						t.Fatalf("ожидалась ошибка %q, получено nodes=%v skipped=%d", *tc.Error, nodes, skipped)
					}
					return
				}
				if err != nil {
					t.Fatalf("неожиданная ошибка: %v", err)
				}
				if skipped != tc.Skipped {
					t.Fatalf("skipped = %d, ожидалось %d", skipped, tc.Skipped)
				}
				if gotJSON, wantJSON := canonicalJSON(t, nodes), canonicalJSON(t, tc.OK); gotJSON != wantJSON {
					t.Fatalf("nodes = %s, ожидалось %s", gotJSON, wantJSON)
				}
			})
		}
	})

	t.Run("normalize_routes", func(t *testing.T) {
		for _, tc := range fx.NormalizeRoutes {
			t.Run(tc.Name, func(t *testing.T) {
				service := ""
				if tc.Service != nil {
					service = *tc.Service
				}
				got, err := orbit.NormalizeRoutes(tc.Values, tc.NetworksOnly, service)
				if tc.Error != nil {
					if err == nil {
						t.Fatalf("ожидалась ошибка %q, получено %v", *tc.Error, got)
					}
					if err.Error() != *tc.Error {
						t.Fatalf("ошибка = %q, ожидалось %q", err.Error(), *tc.Error)
					}
					return
				}
				if err != nil {
					t.Fatalf("неожиданная ошибка: %v", err)
				}
				if !equalStrings(got, tc.OK) {
					t.Fatalf("NormalizeRoutes = %v, ожидалось %v", got, tc.OK)
				}
			})
		}
	})

	t.Run("hostname", func(t *testing.T) {
		for _, tc := range fx.Hostname {
			t.Run(tc.Name, func(t *testing.T) {
				got, err := orbit.Hostname(tc.Input)
				if tc.Error != nil {
					if err == nil {
						t.Fatalf("ожидалась ошибка %q, получено %q", *tc.Error, got)
					}
					if err.Error() != *tc.Error {
						t.Fatalf("ошибка = %q, ожидалось %q", err.Error(), *tc.Error)
					}
					return
				}
				if err != nil {
					t.Fatalf("неожиданная ошибка: %v", err)
				}
				if got != *tc.OK {
					t.Fatalf("Hostname(%q) = %q, ожидалось %q", tc.Input, got, *tc.OK)
				}
			})
		}
	})

	t.Run("route_targets", func(t *testing.T) {
		for _, tc := range fx.RouteTargets {
			t.Run(tc.Name, func(t *testing.T) {
				sites, ips := orbit.RouteTargets(tc.Services, tc.Domains, tc.Networks)
				if !equalStrings(sites, tc.Sites) {
					t.Fatalf("sites = %v, ожидалось %v", sites, tc.Sites)
				}
				if !equalStrings(ips, tc.IPs) {
					t.Fatalf("ips = %v, ожидалось %v", ips, tc.IPs)
				}
			})
		}
	})

	t.Run("eligible", func(t *testing.T) {
		for _, tc := range fx.Eligible {
			t.Run(tc.Name, func(t *testing.T) {
				usage := make(map[[2]int]float64, len(tc.Usage))
				for _, entry := range tc.Usage {
					usage[[2]int{int(entry[0]), int(entry[1])}] = entry[2]
				}
				got := orbit.Eligible(tc.Providers, usage, tc.Count, tc.User, tc.Mode)
				if got == nil {
					got = []orbit.Pool{}
				}
				if gotJSON, wantJSON := canonicalJSON(t, got), canonicalJSON(t, tc.Pools); gotJSON != wantJSON {
					t.Fatalf("pools = %s, ожидалось %s", gotJSON, wantJSON)
				}
			})
		}
	})

	t.Run("build", func(t *testing.T) {
		for _, tc := range fx.Build {
			t.Run(tc.Name, func(t *testing.T) {
				got := orbit.Build(tc.Exit, tc.Pools, tc.Services, tc.Domains, tc.Mobile, tc.Networks, tc.WSExit)
				if gotJSON, wantJSON := canonicalJSON(t, got), canonicalJSON(t, tc.Profile); gotJSON != wantJSON {
					t.Fatalf("profile = %s, ожидалось %s", gotJSON, wantJSON)
				}
			})
		}
	})
}
