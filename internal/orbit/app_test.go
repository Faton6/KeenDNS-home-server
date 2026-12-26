package orbit_test

// HTTP-уровень Orbit (Task 23): middleware local(), GET /api, POST /api
// (все action'ы Change), GET /sub/{token}, GET /api/qr/{uid}, GET /.
// Эталон — orbit/app.py; используются httptest и временный ORBIT_DB из
// newTrustedEnv, без реальной сети.

import (
	"bytes"
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Faton6/home-lab/internal/orbit"
	orbitassets "github.com/Faton6/home-lab/orbit"
)

type appEnv struct {
	*trustedEnv
	app    *orbit.App
	ts     *httptest.Server
	client *http.Client
	dlRec  *dialRec
}

func newAppEnv(t *testing.T, opts ...func(*orbit.AppConfig)) *appEnv {
	t.Helper()
	env := newTrustedEnv(t)
	rec := &dialRec{}
	srvAddr := env.server.addr
	dl := &http.Client{
		Timeout: 12 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: env.server.roots},
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				rec.record(addr)
				var d net.Dialer
				return d.DialContext(ctx, network, srvAddr)
			},
		},
	}
	cfg := orbit.AppConfig{
		DBPath:           filepath.Join(env.dir, "orbit.db"),
		Trusted:          env.trusted,
		DownloadClient:   dl,
		DownloadResolver: env.resolver,
		Now:              env.clock.Now,
	}
	for _, opt := range opts {
		opt(&cfg)
	}
	app, err := orbit.NewApp(cfg)
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}
	ts := httptest.NewServer(app.Handler())
	t.Cleanup(func() {
		ts.Close()
		_ = app.Close()
	})
	return &appEnv{trustedEnv: env, app: app, ts: ts, client: ts.Client(), dlRec: rec}
}

type httpResult struct {
	status int
	header http.Header
	body   []byte
}

func (e *appEnv) request(t *testing.T, method, path, rawBody string, headers map[string]string) httpResult {
	t.Helper()
	var body io.Reader
	if rawBody != "" {
		body = strings.NewReader(rawBody)
	}
	req, err := http.NewRequest(method, e.ts.URL+path, body)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return httpResult{status: resp.StatusCode, header: resp.Header, body: data}
}

func (e *appEnv) get(t *testing.T, path string) httpResult {
	t.Helper()
	return e.request(t, http.MethodGet, path, "", nil)
}

func (e *appEnv) post(t *testing.T, payload map[string]any) (int, map[string]any) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	return e.postRaw(t, string(raw))
}

func (e *appEnv) postRaw(t *testing.T, raw string) (int, map[string]any) {
	t.Helper()
	res := e.request(t, http.MethodPost, "/api", raw, map[string]string{
		"Content-Type": "application/json",
		"X-Orbit":      "1",
	})
	return res.status, decodeObject(t, res.body)
}

func (e *appEnv) dashboard(t *testing.T) map[string]any {
	t.Helper()
	res := e.get(t, "/api")
	if res.status != http.StatusOK {
		t.Fatalf("GET /api = %d: %s", res.status, res.body)
	}
	return decodeObject(t, res.body)
}

func decodeObject(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("decode %q: %v", data, err)
	}
	return out
}

func assertStatusDetail(t *testing.T, status int, body map[string]any, wantStatus int, wantDetail string) {
	t.Helper()
	if status != wantStatus {
		t.Fatalf("status = %d, ожидалось %d (body %v)", status, wantStatus, body)
	}
	if detail, _ := body["detail"].(string); detail != wantDetail {
		t.Fatalf("detail = %v, ожидалось %q", body["detail"], wantDetail)
	}
}

func assertJSONStrings(t *testing.T, label string, got any, want []string) {
	t.Helper()
	arr, ok := got.([]any)
	if !ok {
		t.Fatalf("%s: %T (%v), ожидался массив строк", label, got, got)
	}
	if len(arr) != len(want) {
		t.Fatalf("%s = %v, ожидалось %v", label, arr, want)
	}
	for i := range want {
		if s, _ := arr[i].(string); s != want[i] {
			t.Fatalf("%s = %v, ожидалось %v", label, arr, want)
		}
	}
}

func listField(t *testing.T, m map[string]any, key string) []any {
	t.Helper()
	arr, ok := m[key].([]any)
	if !ok {
		t.Fatalf("%s: %T (%v), ожидался массив", key, m[key], m[key])
	}
	return arr
}

func objectField(t *testing.T, m map[string]any, key string) map[string]any {
	t.Helper()
	obj, ok := m[key].(map[string]any)
	if !ok {
		t.Fatalf("%s: %T (%v), ожидался объект", key, m[key], m[key])
	}
	return obj
}

func intField(t *testing.T, m map[string]any, key string) int {
	t.Helper()
	n, ok := m[key].(float64)
	if !ok {
		t.Fatalf("%s: %T (%v), ожидалось число", key, m[key], m[key])
	}
	return int(n)
}

func floatField(t *testing.T, m map[string]any, key string) float64 {
	t.Helper()
	n, ok := m[key].(float64)
	if !ok {
		t.Fatalf("%s: %T (%v), ожидалось число", key, m[key], m[key])
	}
	return n
}

func findProvider(t *testing.T, d map[string]any, name string) map[string]any {
	t.Helper()
	for _, item := range listField(t, d, "providers") {
		p := item.(map[string]any)
		if p["name"] == name {
			return p
		}
	}
	t.Fatalf("провайдер %q не найден в /api", name)
	return nil
}

func findUser(t *testing.T, d map[string]any, name string) map[string]any {
	t.Helper()
	for _, item := range listField(t, d, "users") {
		u := item.(map[string]any)
		if u["name"] == name {
			return u
		}
	}
	t.Fatalf("пользователь %q не найден в /api", name)
	return nil
}

func outboundsByTag(t *testing.T, profile map[string]any) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	items, ok := profile["outbounds"].([]any)
	if !ok {
		t.Fatalf("outbounds: %T", profile["outbounds"])
	}
	for _, item := range items {
		o := item.(map[string]any)
		if tag, _ := o["tag"].(string); tag != "" {
			out[tag] = o
		}
	}
	return out
}

func outboundTags(t *testing.T, profile map[string]any) map[string]bool {
	t.Helper()
	tags := map[string]bool{}
	for tag := range outboundsByTag(t, profile) {
		tags[tag] = true
	}
	return tags
}

func directRequest(t *testing.T, h http.Handler, method, target, host, remote string, headers map[string]string, body io.Reader) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, body)
	if host != "" {
		req.Host = host
	}
	if remote != "" {
		req.RemoteAddr = remote
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// --------------------------------------------------------------------------
// Middleware local(): Host, X-Orbit, source IP при заданном каталоге

func TestAppMiddleware(t *testing.T) {
	env := newAppEnv(t)
	h := env.app.Handler()

	// Ручной пользователь для проверки обхода /sub/.
	if err := env.trusted.LinkUser(env.db, 0, "Manual", "", env.user["home"].(string)); err != nil {
		t.Fatalf("LinkUser: %v", err)
	}
	token := env.users()[0].Token

	allowed := []struct {
		name   string
		host   string
		remote string
	}{
		{"localhost с портом", "localhost:8765", "127.0.0.1:5000"},
		{"testserver/testclient", "testserver", "testclient"},
		{"172.30.0.1/172.30.0.2", "172.30.0.1", "172.30.0.2:1234"},
		{"IPv6 loopback", "127.0.0.1:8765", "[::1]:1234"},
	}
	for _, c := range allowed {
		rec := directRequest(t, h, http.MethodGet, "/api", c.host, c.remote, nil, nil)
		if rec.Code != http.StatusOK {
			t.Errorf("%s: GET /api = %d, ожидалось 200 (%s)", c.name, rec.Code, rec.Body.String())
			continue
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s: Cache-Control = %q, ожидалось no-store", c.name, got)
		}
		if got := rec.Header().Get("Referrer-Policy"); got != "no-referrer" {
			t.Errorf("%s: Referrer-Policy = %q", c.name, got)
		}
		if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
			t.Errorf("%s: X-Frame-Options = %q", c.name, got)
		}
	}

	// Источник вне доверенных сетей → 403 (как test_network_boundary в Python).
	rec := directRequest(t, h, http.MethodGet, "/api", "172.30.0.1", "192.168.1.25:2123", nil, nil)
	if rec.Code != http.StatusForbidden {
		t.Errorf("чужой source IP: GET /api = %d, ожидалось 403", rec.Code)
	}
	if got := rec.Header().Get("Cache-Control"); got != "" {
		t.Errorf("ранний 403 получил Cache-Control = %q (в app.py без заголовков)", got)
	}
	// Неразрешённый Host → 403.
	rec = directRequest(t, h, http.MethodGet, "/api", "evil.example", "127.0.0.1:1234", nil, nil)
	if rec.Code != http.StatusForbidden {
		t.Errorf("чужой Host: GET /api = %d, ожидалось 403", rec.Code)
	}
	// POST без X-Orbit → 403; с X-Orbit → 200.
	postBody := `{"action":"rules","services":[],"domains":[]}`
	rec = directRequest(t, h, http.MethodPost, "/api", "127.0.0.1:8765", "127.0.0.1:1234",
		map[string]string{"Content-Type": "application/json"}, strings.NewReader(postBody))
	if rec.Code != http.StatusForbidden {
		t.Errorf("POST без X-Orbit = %d, ожидалось 403", rec.Code)
	}
	rec = directRequest(t, h, http.MethodPost, "/api", "127.0.0.1:8765", "127.0.0.1:1234",
		map[string]string{"Content-Type": "application/json", "X-Orbit": "1"}, strings.NewReader(postBody))
	if rec.Code != http.StatusOK {
		t.Errorf("POST с X-Orbit = %d, ожидалось 200 (%s)", rec.Code, rec.Body.String())
	}

	// /sub/ обходит Host, source IP и X-Orbit, но получает security-заголовки.
	rec = directRequest(t, h, http.MethodGet, "/sub/"+token, "public.example", "203.0.113.9:5555", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("/sub/ с публичного Host = %d, ожидалось 200: %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Errorf("/sub/ без security-заголовков: %v", rec.Header())
	}
	rec = directRequest(t, h, http.MethodGet, "/sub/nope", "public.example", "203.0.113.9:5555", nil, nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("/sub/nope с публичного Host = %d, ожидалось 404", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `{"detail":"Not Found"}`) {
		t.Errorf("/sub/nope body = %s", rec.Body.String())
	}

	// Без ORBIT_CATALOG_URL проверка source IP выключена (как trusted.URL == "").
	local := newAppEnv(t, func(cfg *orbit.AppConfig) {
		orig := cfg.Trusted
		cfg.Trusted = orbit.NewTrusted(orbit.TrustedConfig{URL: "", KeyPath: orig.KeyPath, Now: orig.Now})
	})
	lh := local.app.Handler()
	rec = directRequest(t, lh, http.MethodGet, "/api", "127.0.0.1:8765", "192.168.1.25:2123", nil, nil)
	if rec.Code != http.StatusOK {
		t.Errorf("без каталога source IP не должен проверяться: %d", rec.Code)
	}
	rec = directRequest(t, lh, http.MethodGet, "/api", "evil.example", "127.0.0.1:1234", nil, nil)
	if rec.Code != http.StatusForbidden {
		t.Errorf("без каталога чужой Host = %d, ожидалось 403", rec.Code)
	}
}

// --------------------------------------------------------------------------
// Несовпавшие маршруты и методы (404/405 в форме FastAPI)

func TestAppFallback(t *testing.T) {
	env := newAppEnv(t)
	h := env.app.Handler()
	rec := directRequest(t, h, http.MethodGet, "/nope", "127.0.0.1:8765", "127.0.0.1:1234", nil, nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("GET /nope = %d, ожидалось 404", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `{"detail":"Not Found"}`) {
		t.Errorf("GET /nope body = %s", rec.Body.String())
	}
	rec = directRequest(t, h, http.MethodPut, "/api", "127.0.0.1:8765", "127.0.0.1:1234",
		map[string]string{"X-Orbit": "1"}, nil)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("PUT /api = %d, ожидалось 405", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `{"detail":"Method Not Allowed"}`) {
		t.Errorf("PUT /api body = %s", rec.Body.String())
	}
	if got := rec.Header().Get("Allow"); got != "GET, POST" {
		t.Errorf("Allow = %q, ожидалось GET, POST", got)
	}
	rec = directRequest(t, h, http.MethodPost, "/sub/token", "public.example", "203.0.113.9:5555", nil, nil)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /sub/token = %d, ожидалось 405", rec.Code)
	}
}

// --------------------------------------------------------------------------
// GET / — index.html из go:embed

func TestAppIndex(t *testing.T) {
	env := newAppEnv(t)
	res := env.get(t, "/")
	if res.status != http.StatusOK {
		t.Fatalf("GET / = %d", res.status)
	}
	if ct := res.header.Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Errorf("Content-Type = %q", ct)
	}
	if !bytes.Equal(res.body, orbitassets.IndexHTML) {
		t.Error("GET / не совпадает со встроенным index.html")
	}
	if got := res.header.Get("Accept-Ranges"); got != "bytes" {
		t.Errorf("Accept-Ranges = %q, ожидалось %q (FileResponse)", got, "bytes")
	}
	if got := res.header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q", got)
	}
	if got := res.header.Get("Referrer-Policy"); got != "no-referrer" {
		t.Errorf("Referrer-Policy = %q", got)
	}
	if got := res.header.Get("X-Frame-Options"); got != "DENY" {
		t.Errorf("X-Frame-Options = %q", got)
	}
}

// --------------------------------------------------------------------------
// GET /api — форма dashboard()

func TestAppDashboard(t *testing.T) {
	env := newAppEnv(t)
	res := env.get(t, "/api")
	if res.status != http.StatusOK {
		t.Fatalf("GET /api = %d: %s", res.status, res.body)
	}
	if ct := res.header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q", ct)
	}
	if len(res.body) > 0 && res.body[len(res.body)-1] == '\n' {
		t.Error("ответ /api с завершающим \\n")
	}
	d := decodeObject(t, res.body)
	for _, key := range []string{
		"networks", "shared", "dedicated", "cidrs", "targets", "base", "services",
		"enabled", "domains", "modern", "trusted", "users", "providers",
	} {
		if _, ok := d[key]; !ok {
			t.Errorf("в /api нет ключа %q", key)
		}
	}
	if d["base"] != "http://127.0.0.1:8765" {
		t.Errorf("base = %v", d["base"])
	}
	if d["modern"] != true {
		t.Errorf("modern = %v, ожидалось true", d["modern"])
	}
	if shared := objectField(t, d, "shared"); len(shared) != 0 {
		t.Errorf("shared = %v, ожидалось {}", shared)
	}
	if dedicated := objectField(t, d, "dedicated"); len(dedicated) != 0 {
		t.Errorf("dedicated = %v, ожидалось {}", dedicated)
	}
	services := objectField(t, d, "services")
	if len(services) != len(orbit.Services) || services["telegram"] != "Telegram" || services["openai"] != "ChatGPT" {
		t.Errorf("services = %v", services)
	}
	assertJSONStrings(t, "enabled", d["enabled"], []string{"telegram", "instagram", "youtube"})
	assertJSONStrings(t, "domains", d["domains"], []string{})
	targets := objectField(t, d, "targets")
	assertJSONStrings(t, "targets.sites", targets["sites"], []string{"geosite:telegram", "geosite:instagram", "geosite:youtube"})
	assertJSONStrings(t, "targets.ips", targets["ips"], orbit.ServiceCIDRs["telegram"])
	cidrs := objectField(t, d, "cidrs")
	assertJSONStrings(t, "cidrs.telegram", cidrs["telegram"], orbit.ServiceCIDRs["telegram"])
	if networks := objectField(t, d, "networks"); len(networks) != 0 {
		t.Errorf("networks = %v, ожидалось {}", networks)
	}
	trusted := objectField(t, d, "trusted")
	if trusted["configured"] != true || trusted["available"] != true || trusted["failed"] != false {
		t.Errorf("trusted = %v", trusted)
	}
	if intField(t, trusted, "issued") != int(env.issued) {
		t.Errorf("trusted.issued = %v, ожидалось %d", trusted["issued"], env.issued)
	}
	if trusted["checked"] == nil {
		t.Error("trusted.checked = nil")
	}
	accounts := listField(t, trusted, "accounts")
	if len(accounts) != 1 {
		t.Fatalf("trusted.accounts = %v, ожидался 1", accounts)
	}
	acc := accounts[0].(map[string]any)
	if acc["ref"] != env.user["ref"] || acc["name"] != "Test" || acc["uid"] != nil {
		t.Errorf("trusted.accounts[0] = %v", acc)
	}
	if len(listField(t, d, "users")) != 0 {
		t.Errorf("users = %v, ожидалось []", d["users"])
	}
	if len(listField(t, d, "providers")) != 0 {
		t.Errorf("providers = %v, ожидалось []", d["providers"])
	}
	if n := env.scalarInt("SELECT modern FROM config WHERE id=1"); n != 1 {
		t.Errorf("config.modern = %d, ожидалось 1", n)
	}

	// Base очищается от завершающего слеша (rstrip("/") в app.py).
	env2 := newAppEnv(t, func(cfg *orbit.AppConfig) { cfg.Base = "https://orbit.example.net/" })
	if base := env2.dashboard(t)["base"]; base != "https://orbit.example.net" {
		t.Errorf("base = %v", base)
	}
}

// TestAppDashboardPythonFloats: REAL-значения в /api пишутся как float Python
// ("cap":0.0, "usage":4.0), а отсутствующее показание — int 0 (usage.get(...,0)).
func TestAppDashboardPythonFloats(t *testing.T) {
	env := newAppEnv(t)
	homeLink := env.user["home"].(string)
	if status, body := env.post(t, map[string]any{"action": "user", "name": "Manual", "data": homeLink}); status != http.StatusOK {
		t.Fatalf("user: %d %v", status, body)
	}
	for _, name := range []string{"P", "Q"} {
		if status, body := env.post(t, map[string]any{"action": "provider", "name": name, "mode": "both", "data": homeLink, "cap": 4}); status != http.StatusOK {
			t.Fatalf("provider %s: %d %v", name, status, body)
		}
	}
	d := env.dashboard(t)
	uid := intField(t, findUser(t, d, "Manual"), "id")
	pid := intField(t, findProvider(t, d, "P"), "id")
	qid := intField(t, findProvider(t, d, "Q"), "id")
	if status, body := env.post(t, map[string]any{"action": "usage", "uid": uid, "pid": pid, "cap": 4}); status != http.StatusOK {
		t.Fatalf("usage: %d %v", status, body)
	}
	if status, body := env.post(t, map[string]any{"action": "edit", "pid": pid, "cap": 0, "priority": 1}); status != http.StatusOK {
		t.Fatalf("edit: %d %v", status, body)
	}
	res := env.get(t, "/api")
	raw := string(res.body)
	if !strings.Contains(raw, `"cap":0.0`) {
		t.Errorf("в /api нет \"cap\":0.0: %s", res.body)
	}
	if want := `"` + strconv.Itoa(pid) + `":4.0`; !strings.Contains(raw, want) {
		t.Errorf("в /api нет %s: %s", want, res.body)
	}
	if a, b := `"`+strconv.Itoa(qid)+`":0,`, `"`+strconv.Itoa(qid)+`":0}`; !strings.Contains(raw, a) && !strings.Contains(raw, b) {
		t.Errorf("в /api нет %s/%s (int 0 для отсутствующего показания): %s", a, b, res.body)
	}
}

// --------------------------------------------------------------------------
// POST /api action=user

func TestAppChangeUser(t *testing.T) {
	env := newAppEnv(t)
	second := accountMap()
	second["name"] = "Second"
	third := accountMap()
	third["name"] = "Third"
	if !env.publish([]map[string]any{env.user, second, third}, 1) {
		t.Fatal("publish([user, second, third], 1) = false")
	}
	ref := env.user["ref"].(string)
	ref2 := second["ref"].(string)
	ref3 := third["ref"].(string)

	// user без ref: подбор по имени из каталога (casefold).
	status, body := env.post(t, map[string]any{"action": "user", "name": "test"})
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("user name-only: %d %v", status, body)
	}
	d := env.dashboard(t)
	users := listField(t, d, "users")
	if len(users) != 1 {
		t.Fatalf("users = %d, ожидался 1", len(users))
	}
	u := users[0].(map[string]any)
	if u["name"] != "test" || u["trusted_ref"] != ref || u["trusted_name"] != "Test" {
		t.Errorf("user = %v", u)
	}
	if u["host"] != "home.example.org" {
		t.Errorf("host = %v", u["host"])
	}
	rows := env.users()
	if len(rows) != 1 || u["link"] != "http://127.0.0.1:8765/sub/"+rows[0].Token {
		t.Errorf("link = %v (token %q)", u["link"], rows[0].Token)
	}
	if usage, ok := u["usage"].(map[string]any); !ok || len(usage) != 0 {
		t.Errorf("usage = %v", u["usage"])
	}
	uid := intField(t, u, "id")

	// Свободные/занятые профили в trusted.accounts.
	assigned := map[string]any{}
	for _, item := range listField(t, objectField(t, d, "trusted"), "accounts") {
		a := item.(map[string]any)
		assigned[a["ref"].(string)] = a["uid"]
	}
	if assigned[ref] == nil || int(assigned[ref].(float64)) != uid {
		t.Errorf("uid профиля %s = %v, ожидалось %d", ref, assigned[ref], uid)
	}
	if assigned[ref2] != nil || assigned[ref3] != nil {
		t.Errorf("свободные профили заняты: %v", assigned)
	}

	// Конфликт ref → 409.
	status, body = env.post(t, map[string]any{"action": "user", "name": "Duplicate", "trusted_ref": ref})
	assertStatusDetail(t, status, body, 409, "Для этого профиля уже выпущена подписка")
	// Неизвестный ref → 404.
	status, body = env.post(t, map[string]any{"action": "user", "name": "Unknown", "trusted_ref": refHex()})
	assertStatusDetail(t, status, body, 404, "Профиль отключён или отсутствует в VLESS Manager")
	// Дубль имени с другим свободным ref → 400 (IntegrityError).
	status, body = env.post(t, map[string]any{"action": "user", "name": "test", "trusted_ref": ref2})
	assertStatusDetail(t, status, body, 400, "Проверьте уникальность имени и наличие пользователя")
	// ref и data одновременно → 400.
	status, body = env.post(t, map[string]any{"action": "user", "name": "Both", "trusted_ref": ref2, "data": env.user["home"]})
	assertStatusDetail(t, status, body, 400, "Выберите один источник подключения")

	// ref без имени: имя берётся из каталога.
	status, body = env.post(t, map[string]any{"action": "user", "trusted_ref": ref2})
	if status != http.StatusOK {
		t.Fatalf("user ref-only: %d %v", status, body)
	}
	d = env.dashboard(t)
	users = listField(t, d, "users")
	if len(users) != 2 {
		t.Fatalf("users = %d, ожидалось 2", len(users))
	}
	u2 := users[1].(map[string]any)
	rows = env.users()
	if u2["name"] != "Second" || u2["trusted_ref"] != ref2 || u2["trusted_name"] != "Second" {
		t.Errorf("user2 = %v", u2)
	}
	if u2["link"] != "http://127.0.0.1:8765/sub/"+rows[1].Token {
		t.Errorf("link2 = %v", u2["link"])
	}

	// Ручной профиль data: host из settings.address, без привязки к каталогу.
	homeLink := env.user["home"].(string)
	status, body = env.post(t, map[string]any{"action": "user", "name": "Manual", "data": homeLink})
	if status != http.StatusOK {
		t.Fatalf("user manual: %d %v", status, body)
	}
	d = env.dashboard(t)
	users = listField(t, d, "users")
	if len(users) != 3 {
		t.Fatalf("users = %d, ожидался 3", len(users))
	}
	manual := users[2].(map[string]any)
	if manual["trusted_ref"] != nil || manual["trusted_name"] != nil {
		t.Errorf("ручной профиль с привязкой: %v", manual)
	}
	if manual["host"] != "home.example.org" {
		t.Errorf("host ручного профиля = %v", manual["host"])
	}
	manualID := intField(t, manual, "id")
	manualLink := manual["link"].(string)

	// /api не содержит vless:// и UUID домашней ноды.
	raw := string(env.get(t, "/api").body)
	if strings.Contains(raw, "vless://") {
		t.Error("/api содержит vless://")
	}
	homeUUID := strings.TrimPrefix(strings.Split(homeLink, "@")[0], "vless://")
	if strings.Contains(raw, homeUUID) {
		t.Error("/api содержит UUID домашней ноды")
	}

	// Ручной без имени → 400.
	status, body = env.post(t, map[string]any{"action": "user", "data": homeLink})
	assertStatusDetail(t, status, body, 400, "Укажите имя пользователя")

	// Замена выхода существующему uid: ссылка/токен не меняются.
	status, body = env.post(t, map[string]any{"action": "user", "uid": manualID, "name": "Manual", "trusted_ref": ref3})
	if status != http.StatusOK {
		t.Fatalf("user uid replace: %d %v", status, body)
	}
	d = env.dashboard(t)
	manual = listField(t, d, "users")[2].(map[string]any)
	if manual["link"] != manualLink {
		t.Errorf("ссылка изменилась при смене выхода: %v → %v", manualLink, manual["link"])
	}
	if manual["trusted_ref"] != ref3 || manual["trusted_name"] != "Third" || manual["host"] != "home.example.org" {
		t.Errorf("manual после замены = %v", manual)
	}
	if links := env.linkRefs(); links[manualID] != ref3 {
		t.Errorf("trusted_links[%d] = %q, ожидалось %q", manualID, links[manualID], ref3)
	}

	// Несуществующий uid → 404.
	status, body = env.post(t, map[string]any{"action": "user", "uid": 999, "name": "X", "trusted_ref": ref3})
	assertStatusDetail(t, status, body, 404, "Пользователь не найден")
}

// --------------------------------------------------------------------------
// POST /api action=rotate / remove-user

func TestAppChangeRotateRemove(t *testing.T) {
	env := newAppEnv(t)
	ref := env.user["ref"].(string)
	status, body := env.post(t, map[string]any{"action": "user", "trusted_ref": ref})
	if status != http.StatusOK {
		t.Fatalf("user: %d %v", status, body)
	}
	rows := env.users()
	if len(rows) != 1 || rows[0].Name != "Test" {
		t.Fatalf("users = %+v", rows)
	}
	uid, t1 := rows[0].ID, rows[0].Token
	if res := env.get(t, "/sub/"+t1); res.status != http.StatusOK {
		t.Fatalf("/sub до ротации = %d", res.status)
	}

	status, body = env.post(t, map[string]any{"action": "rotate", "uid": uid})
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("rotate: %d %v", status, body)
	}
	rows = env.users()
	t2 := rows[0].Token
	if t2 == t1 || t2 == "" {
		t.Fatalf("токен не изменился: %q → %q", t1, t2)
	}
	if res := env.get(t, "/sub/"+t1); res.status != http.StatusNotFound {
		t.Errorf("старый токен: /sub = %d, ожидалось 404", res.status)
	}
	if res := env.get(t, "/sub/"+t2); res.status != http.StatusOK {
		t.Errorf("новый токен: /sub = %d, ожидалось 200", res.status)
	}
	d := env.dashboard(t)
	if link := listField(t, d, "users")[0].(map[string]any)["link"]; link != "http://127.0.0.1:8765/sub/"+t2 {
		t.Errorf("link после ротации = %v", link)
	}
	status, body = env.post(t, map[string]any{"action": "rotate", "uid": 999})
	assertStatusDetail(t, status, body, 404, "Пользователь не найден")

	status, body = env.post(t, map[string]any{"action": "remove-user", "uid": uid})
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("remove-user: %d %v", status, body)
	}
	if len(env.users()) != 0 {
		t.Error("пользователь не удалён")
	}
	if _, ok := env.linkRefs()[uid]; ok {
		t.Error("trusted_links не удалён каскадом")
	}
	if res := env.get(t, "/sub/"+t2); res.status != http.StatusNotFound {
		t.Errorf("/sub удалённого = %d, ожидалось 404", res.status)
	}
	d = env.dashboard(t)
	acc := listField(t, objectField(t, d, "trusted"), "accounts")[0].(map[string]any)
	if acc["uid"] != nil {
		t.Errorf("uid после удаления = %v, ожидалось null", acc["uid"])
	}
	status, body = env.post(t, map[string]any{"action": "remove-user", "uid": uid})
	assertStatusDetail(t, status, body, 404, "Пользователь не найден")

	// Привязка освободилась: тот же ref выпускается заново.
	status, body = env.post(t, map[string]any{"action": "user", "name": "Again", "trusted_ref": ref})
	if status != http.StatusOK {
		t.Fatalf("повторный выпуск: %d %v", status, body)
	}
}

// --------------------------------------------------------------------------
// POST /api action=provider / edit / remove-provider / refresh

func TestAppChangeProvider(t *testing.T) {
	env := newAppEnv(t)
	homeLink := env.user["home"].(string)
	mobileLink := env.user["lte"].(string)
	bothFeed := homeLink + "\n" + mobileLink + "\n"

	status, body := env.post(t, map[string]any{
		"action": "provider", "name": "  Provider A  ", "mode": "both",
		"data": bothFeed, "priority": 5, "cap": 12.5,
	})
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("provider: %d %v", status, body)
	}
	d := env.dashboard(t)
	providers := listField(t, d, "providers")
	if len(providers) != 1 {
		t.Fatalf("providers = %d, ожидался 1", len(providers))
	}
	p := providers[0].(map[string]any)
	if p["name"] != "Provider A" || intField(t, p, "priority") != 5 || p["cap"] != 12.5 {
		t.Errorf("provider = %v", p)
	}
	if p["auto"] != false || p["failed"] != float64(0) || intField(t, p, "skipped") != 0 {
		t.Errorf("provider flags = %v", p)
	}
	if p["checked"] == nil {
		t.Error("checked = nil")
	}
	counts := objectField(t, p, "counts")
	if intField(t, counts, "home") != 2 || intField(t, counts, "lte") != 2 {
		t.Errorf("counts = %v", counts)
	}
	pidA := intField(t, p, "id")

	// Битые строки ленты считаются skipped.
	status, body = env.post(t, map[string]any{
		"action": "provider", "name": "partial", "mode": "home",
		"data": "vless://broken\n" + homeLink,
	})
	if status != http.StatusOK {
		t.Fatalf("provider partial: %d %v", status, body)
	}
	d = env.dashboard(t)
	partial := findProvider(t, d, "partial")
	if intField(t, partial, "priority") != 1 || intField(t, partial, "skipped") != 1 {
		t.Errorf("partial = %v", partial)
	}
	if c := objectField(t, partial, "counts"); intField(t, c, "home") != 1 || intField(t, c, "lte") != 0 {
		t.Errorf("partial.counts = %v", c)
	}

	// Провайдер из HTTPS-источника: загрузка с пиннингом IP и SNI.
	env.server.set([]byte(homeLink + "\n"))
	status, body = env.post(t, map[string]any{
		"action": "provider", "name": "Remote", "mode": "both",
		"data": "https://example.test/feed",
	})
	if status != http.StatusOK {
		t.Fatalf("provider url: %d %v", status, body)
	}
	d = env.dashboard(t)
	remote := findProvider(t, d, "Remote")
	if remote["auto"] != true {
		t.Errorf("Remote.auto = %v", remote["auto"])
	}
	if c := objectField(t, remote, "counts"); intField(t, c, "home") != 1 || intField(t, c, "lte") != 1 {
		t.Errorf("Remote.counts = %v", c)
	}
	if last := env.dlRec.last(); last != "93.184.216.34:443" {
		t.Errorf("dial = %q, ожидался пинованный 93.184.216.34:443", last)
	}
	req := env.server.lastRequest(t)
	if req.Host != "example.test" || req.ServerName != "example.test" {
		t.Errorf("Host/SNI = %q/%q", req.Host, req.ServerName)
	}
	remoteID := intField(t, remote, "id")
	var src string
	if err := env.db.ReadTx(context.Background(), func(conn *sql.Conn) error {
		return conn.QueryRowContext(context.Background(), "SELECT source FROM providers WHERE id=?", remoteID).Scan(&src)
	}); err != nil {
		t.Fatalf("source: %v", err)
	}
	if src != "https://example.test/feed" {
		t.Errorf("source = %q", src)
	}

	// Ошибки источника/данных → 400 с общим текстом app.py.
	env.server.setStatus(500)
	status, body = env.post(t, map[string]any{"action": "provider", "name": "badstatus", "mode": "both", "data": "https://example.test/feed"})
	assertStatusDetail(t, status, body, 400, "Проверьте адрес, формат VLESS, группу и доступность источника")
	env.server.set([]byte(homeLink + "\n"))
	status, body = env.post(t, map[string]any{"action": "provider", "name": "http", "mode": "both", "data": "http://example.test/feed"})
	assertStatusDetail(t, status, body, 400, "Проверьте адрес, формат VLESS, группу и доступность источника")
	status, body = env.post(t, map[string]any{"action": "provider", "name": "   ", "mode": "both", "data": homeLink})
	assertStatusDetail(t, status, body, 400, "Проверьте адрес, формат VLESS, группу и доступность источника")
	status, body = env.post(t, map[string]any{"action": "provider", "name": "garbage", "mode": "both", "data": "not vless"})
	assertStatusDetail(t, status, body, 400, "Проверьте адрес, формат VLESS, группу и доступность источника")
	status, body = env.post(t, map[string]any{"action": "provider", "name": "Provider A", "mode": "home", "data": homeLink})
	assertStatusDetail(t, status, body, 400, "Проверьте уникальность имени и наличие пользователя")

	// edit: лимит и приоритет.
	status, body = env.post(t, map[string]any{"action": "edit", "pid": pidA, "cap": 99.5, "priority": 2})
	if status != http.StatusOK {
		t.Fatalf("edit: %d %v", status, body)
	}
	d = env.dashboard(t)
	p = findProvider(t, d, "Provider A")
	if p["cap"] != 99.5 || intField(t, p, "priority") != 2 {
		t.Errorf("после edit: %v", p)
	}
	// Порядок providers — priority,id.
	var names []string
	for _, item := range listField(t, d, "providers") {
		names = append(names, item.(map[string]any)["name"].(string))
	}
	if got := strings.Join(names, ","); got != "partial,Remote,Provider A" {
		t.Errorf("порядок providers = %q", got)
	}
	status, body = env.post(t, map[string]any{"action": "edit", "pid": 999, "cap": 1, "priority": 1})
	assertStatusDetail(t, status, body, 404, "Провайдер не найден")

	// remove-provider.
	status, body = env.post(t, map[string]any{"action": "remove-provider", "pid": pidA})
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("remove-provider: %d %v", status, body)
	}
	d = env.dashboard(t)
	if len(listField(t, d, "providers")) != 2 {
		t.Errorf("providers после удаления = %d, ожидалось 2", len(listField(t, d, "providers")))
	}
	status, body = env.post(t, map[string]any{"action": "remove-provider", "pid": pidA})
	assertStatusDetail(t, status, body, 404, "Провайдер не найден")
}

// --------------------------------------------------------------------------
// POST /api action=usage / reset

func TestAppChangeUsageReset(t *testing.T) {
	env := newAppEnv(t)
	homeLink := env.user["home"].(string)
	ref := env.user["ref"].(string)
	status, body := env.post(t, map[string]any{"action": "user", "trusted_ref": ref})
	if status != http.StatusOK {
		t.Fatalf("user: %d %v", status, body)
	}
	status, body = env.post(t, map[string]any{"action": "user", "name": "Manual", "data": homeLink})
	if status != http.StatusOK {
		t.Fatalf("user manual: %d %v", status, body)
	}
	rows := env.users()
	if len(rows) != 2 {
		t.Fatalf("users = %d, ожидалось 2", len(rows))
	}
	uid1, uid2 := rows[0].ID, rows[1].ID
	status, body = env.post(t, map[string]any{"action": "provider", "name": "P", "mode": "both", "data": homeLink, "cap": 10})
	if status != http.StatusOK {
		t.Fatalf("provider: %d %v", status, body)
	}
	d := env.dashboard(t)
	pid := intField(t, findProvider(t, d, "P"), "id")

	// usage по одному пользователю: показание из cap.
	status, body = env.post(t, map[string]any{"action": "usage", "uid": uid1, "pid": pid, "cap": 3.5})
	if status != http.StatusOK {
		t.Fatalf("usage: %d %v", status, body)
	}
	d = env.dashboard(t)
	if got := objectField(t, findUser(t, d, "Test"), "usage")[strconv.Itoa(pid)]; got != 3.5 {
		t.Errorf("usage = %v, ожидалось 3.5", got)
	}

	// readings по нескольким пользователям.
	status, body = env.post(t, map[string]any{
		"action": "usage", "pid": pid,
		"readings": map[string]any{strconv.Itoa(uid1): 1.25, strconv.Itoa(uid2): 2.75},
	})
	if status != http.StatusOK {
		t.Fatalf("usage readings: %d %v", status, body)
	}
	d = env.dashboard(t)
	if got := objectField(t, findUser(t, d, "Test"), "usage")[strconv.Itoa(pid)]; got != 1.25 {
		t.Errorf("usage Test = %v", got)
	}
	if got := objectField(t, findUser(t, d, "Manual"), "usage")[strconv.Itoa(pid)]; got != 2.75 {
		t.Errorf("usage Manual = %v", got)
	}

	// Недопустимые readings (границы проверяет обработчик, а не pydantic) → 400.
	for _, payload := range []map[string]any{
		{"action": "usage", "pid": pid, "readings": map[string]any{}},
		{"action": "usage", "pid": pid, "readings": map[string]any{strconv.Itoa(uid1): -0.5}},
		{"action": "usage", "pid": pid, "readings": map[string]any{strconv.Itoa(uid1): 1e7 + 1}},
		{"action": "usage", "pid": pid, "readings": map[string]any{strconv.Itoa(uid1): 2.5, strconv.Itoa(uid2): -1}},
	} {
		status, body = env.post(t, payload)
		assertStatusDetail(t, status, body, 400, "Проверьте показания расхода")
	}
	// FK на несуществующего пользователя → IntegrityError → 400.
	status, body = env.post(t, map[string]any{"action": "usage", "pid": pid, "readings": map[string]any{"9999": 1.0}})
	assertStatusDetail(t, status, body, 400, "Проверьте уникальность имени и наличие пользователя")
	// Нет пользователя/провайдера → 404.
	status, body = env.post(t, map[string]any{"action": "usage", "uid": 999, "pid": pid, "cap": 1})
	assertStatusDetail(t, status, body, 404, "Пользователь не найден")
	status, body = env.post(t, map[string]any{"action": "usage", "uid": uid1, "pid": 999, "cap": 1})
	assertStatusDetail(t, status, body, 404, "Провайдер не найден")

	// reset обнуляет показания провайдера.
	status, body = env.post(t, map[string]any{"action": "reset", "pid": pid})
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("reset: %d %v", status, body)
	}
	d = env.dashboard(t)
	if got := objectField(t, findUser(t, d, "Test"), "usage")[strconv.Itoa(pid)]; got != float64(0) {
		t.Errorf("usage Test после reset = %v", got)
	}
	if got := objectField(t, findUser(t, d, "Manual"), "usage")[strconv.Itoa(pid)]; got != float64(0) {
		t.Errorf("usage Manual после reset = %v", got)
	}
	status, body = env.post(t, map[string]any{"action": "reset", "pid": 999})
	assertStatusDetail(t, status, body, 404, "Провайдер не найден")

	// Каскад: удаление провайдера удаляет usage.
	status, body = env.post(t, map[string]any{"action": "usage", "uid": uid1, "pid": pid, "cap": 4})
	if status != http.StatusOK {
		t.Fatalf("usage перед удалением: %d %v", status, body)
	}
	status, body = env.post(t, map[string]any{"action": "remove-provider", "pid": pid})
	if status != http.StatusOK {
		t.Fatalf("remove-provider: %d %v", status, body)
	}
	if n := env.scalarInt("SELECT count(*) FROM usage WHERE pid=?", pid); n != 0 {
		t.Errorf("usage после удаления провайдера = %d", n)
	}
	d = env.dashboard(t)
	if usage := objectField(t, findUser(t, d, "Test"), "usage"); len(usage) != 0 {
		t.Errorf("usage в /api после удаления провайдера = %v", usage)
	}

	// Каскад: удаление пользователя удаляет его показания.
	status, body = env.post(t, map[string]any{"action": "provider", "name": "Q", "mode": "both", "data": homeLink})
	if status != http.StatusOK {
		t.Fatalf("provider Q: %d %v", status, body)
	}
	pidQ := intField(t, findProvider(t, env.dashboard(t), "Q"), "id")
	status, body = env.post(t, map[string]any{"action": "usage", "uid": uid1, "pid": pidQ, "cap": 2})
	if status != http.StatusOK {
		t.Fatalf("usage Q: %d %v", status, body)
	}
	status, body = env.post(t, map[string]any{"action": "remove-user", "uid": uid1})
	if status != http.StatusOK {
		t.Fatalf("remove-user: %d %v", status, body)
	}
	if n := env.scalarInt("SELECT count(*) FROM usage WHERE uid=? AND pid=?", uid1, pidQ); n != 0 {
		t.Errorf("usage после удаления пользователя = %d", n)
	}
}

// --------------------------------------------------------------------------
// POST /api action=rules

func TestAppChangeRules(t *testing.T) {
	env := newAppEnv(t)
	if n := env.scalarInt("SELECT modern FROM config WHERE id=1"); n != 1 {
		t.Fatalf("config.modern = %d, ожидалось 1", n)
	}

	status, body := env.post(t, map[string]any{"action": "rules", "services": []string{"telegram", "unknown"}, "domains": []string{}})
	assertStatusDetail(t, status, body, 400, "Неизвестный сервис")
	status, body = env.post(t, map[string]any{"action": "rules", "services": []string{}, "domains": []string{}, "networks": map[string]any{"bogus": []string{"10.0.0.0/8"}}})
	assertStatusDetail(t, status, body, 400, "Неизвестный сервис")

	// Ошибки normalize_routes отдаются текстом в detail.
	_, wantErr := orbit.NormalizeRoutes([]string{"bad host"}, false, "")
	status, body = env.post(t, map[string]any{"action": "rules", "services": []string{}, "domains": []string{"bad host"}})
	assertStatusDetail(t, status, body, 400, wantErr.Error())
	_, wantErr = orbit.NormalizeRoutes([]string{"example.org"}, true, "youtube")
	status, body = env.post(t, map[string]any{"action": "rules", "services": []string{}, "domains": []string{}, "networks": map[string]any{"youtube": []string{"example.org"}}})
	assertStatusDetail(t, status, body, 400, wantErr.Error())

	// services не список → 422.
	status, body = env.postRaw(t, `{"action":"rules","services":"telegram"}`)
	assertStatusDetail(t, status, body, 422, "invalid request")

	// Валидные правила: дедуп сервисов, нормализация доменов и сетей.
	status, body = env.post(t, map[string]any{
		"action":   "rules",
		"services": []string{"telegram", "youtube", "telegram"},
		"domains":  []string{"https://Example.org/path", "192.0.2.0/24"},
		"networks": map[string]any{"youtube": []string{"2001:db8::/32"}},
	})
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("rules: %d %v", status, body)
	}
	d := env.dashboard(t)
	assertJSONStrings(t, "enabled", d["enabled"], []string{"telegram", "youtube"})
	assertJSONStrings(t, "domains", d["domains"], []string{"example.org", "192.0.2.0/24"})
	assertJSONStrings(t, "networks.youtube", objectField(t, d, "networks")["youtube"], []string{"2001:db8::/32"})
	targets := objectField(t, d, "targets")
	assertJSONStrings(t, "targets.sites", targets["sites"], []string{"geosite:telegram", "geosite:youtube", "domain:example.org"})
	wantIPs := append([]string{}, orbit.ServiceCIDRs["telegram"]...)
	wantIPs = append(wantIPs, "2001:db8::/32", "192.0.2.0/24")
	assertJSONStrings(t, "targets.ips", targets["ips"], wantIPs)

	var servicesText, domainsText string
	var modern int
	if err := env.db.ReadTx(context.Background(), func(conn *sql.Conn) error {
		return conn.QueryRowContext(context.Background(), "SELECT services,domains,modern FROM config WHERE id=1").Scan(&servicesText, &domainsText, &modern)
	}); err != nil {
		t.Fatalf("config: %v", err)
	}
	if servicesText != `["telegram","youtube"]` || domainsText != `["example.org","192.0.2.0/24"]` || modern != 1 {
		t.Errorf("config = services %q, domains %q, modern %d", servicesText, domainsText, modern)
	}

	// Пустые правила: списки очищаются, modern остаётся 1.
	status, body = env.post(t, map[string]any{"action": "rules", "services": []string{}, "domains": []string{}})
	if status != http.StatusOK {
		t.Fatalf("rules empty: %d %v", status, body)
	}
	d = env.dashboard(t)
	assertJSONStrings(t, "enabled", d["enabled"], []string{})
	assertJSONStrings(t, "domains", d["domains"], []string{})
	targets = objectField(t, d, "targets")
	assertJSONStrings(t, "targets.sites", targets["sites"], []string{})
	assertJSONStrings(t, "targets.ips", targets["ips"], []string{})
	if n := env.scalarInt("SELECT modern FROM config WHERE id=1"); n != 1 {
		t.Errorf("modern после rules = %d", n)
	}

	// Лишние поля игнорируются.
	status, body = env.postRaw(t, `{"action":"rules","services":[],"domains":[],"extra":123,"modern":false}`)
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("rules extra fields: %d %v", status, body)
	}
}

// --------------------------------------------------------------------------
// Валидация Change (pydantic-подобная): 422 с detail-строкой

func TestAppValidation(t *testing.T) {
	env := newAppEnv(t)
	bad := map[string]string{
		"пустое тело":          ``,
		"не JSON":              `{`,
		"null":                 `null`,
		"массив":               `[]`,
		"нет action":           `{}`,
		"неизвестный action":   `{"action":"explode"}`,
		"services null":        `{"action":"rules","services":null}`,
		"services не строки":   `{"action":"rules","services":[1]}`,
		"services строка":      `{"action":"rules","services":"telegram"}`,
		"domains с null":       `{"action":"rules","domains":["a",null]}`,
		"mode невалиден":       `{"action":"provider","mode":"wifi"}`,
		"mode null":            `{"action":"provider","mode":null}`,
		"cap отрицательный":    `{"action":"provider","cap":-0.1}`,
		"cap больше предела":   `{"action":"provider","cap":10000000.1}`,
		"priority 0":           `{"action":"provider","priority":0}`,
		"priority 1000":        `{"action":"provider","priority":1000}`,
		"priority дробный":     `{"action":"provider","priority":1.5}`,
		"name > 60":            `{"action":"user","name":"` + strings.Repeat("я", 61) + `"}`,
		"trusted_ref > 32":     `{"action":"user","trusted_ref":"` + strings.Repeat("a", 33) + `"}`,
		"data > 4MB":           `{"action":"provider","name":"x","data":"` + strings.Repeat("a", 4_000_001) + `"}`,
		"readings ключ не int": `{"action":"usage","readings":{"abc":1}}`,
		"readings null value":  `{"action":"usage","readings":{"1":null}}`,
		"networks значение не список": `{"action":"rules","networks":{"youtube":"10.0.0.0/8"}}`,
	}
	for name, raw := range bad {
		status, body := env.postRaw(t, raw)
		if status != http.StatusUnprocessableEntity {
			t.Errorf("%s: status = %d, ожидалось 422 (%v)", name, status, body)
			continue
		}
		if detail, _ := body["detail"].(string); detail != "invalid request" {
			t.Errorf("%s: detail = %v", name, body["detail"])
		}
	}

	good := []string{
		`{"action":"rules","services":[],"domains":[],"extra":123}`,
		`{"action":"rules","services":["telegram","instagram","youtube","discord","openai","whatsapp","netflix","twitter","spotify","twitch","github","tiktok","reddit","facebook"],"domains":[],"cap":10000000,"priority":999,"modern":true}`,
		`{"action":"rules","services":[],"domains":[],"trusted_ref":"` + strings.Repeat("a", 32) + `","name":"` + strings.Repeat("я", 60) + `"}`,
		`{"action":"rules","services":[],"domains":[],"networks":null,"readings":null}`,
		`{"action":"rules","services":[],"domains":[],"networks":{},"readings":{"1":0}}`,
	}
	for _, raw := range good {
		status, body := env.postRaw(t, raw)
		if status != http.StatusOK || body["ok"] != true {
			t.Errorf("raw %.80s = %d %v", raw, status, body)
		}
	}
}

// --------------------------------------------------------------------------
// Change: pydantic-lax числовые поля (строки из FormData в index.html)

func TestAppChangeLaxNumericStrings(t *testing.T) {
	env := newAppEnv(t)
	homeLink := env.user["home"].(string)

	// Точная форма UI: Object.fromEntries(new FormData(form)) отправляет
	// cap/priority строками ("0", "1"); action/pid добавляются в post().
	status, body := env.post(t, map[string]any{
		"name": "UI Provider", "data": homeLink, "mode": "home",
		"cap": "0", "priority": "1", "action": "provider", "pid": 0,
	})
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("provider со строковыми cap/priority: %d %v", status, body)
	}
	d := env.dashboard(t)
	p := findProvider(t, d, "UI Provider")
	if p["cap"] != float64(0) || intField(t, p, "priority") != 1 {
		t.Errorf("provider = %v", p)
	}
	pid := intField(t, p, "id")

	// edit из формы провайдера: в теле только cap/priority строками + action/pid.
	status, body = env.postRaw(t, fmt.Sprintf(`{"cap":"99.5","priority":"2","action":"edit","pid":%d}`, pid))
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("edit со строковыми cap/priority: %d %v", status, body)
	}
	p = findProvider(t, env.dashboard(t), "UI Provider")
	if p["cap"] != 99.5 || intField(t, p, "priority") != 2 {
		t.Errorf("после edit = %v", p)
	}
	status, body = env.postRaw(t, fmt.Sprintf(`{"cap":"0","priority":"1","action":"edit","pid":%d}`, pid))
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("edit cap/priority строками 0/1: %d %v", status, body)
	}
	p = findProvider(t, env.dashboard(t), "UI Provider")
	if p["cap"] != float64(0) || intField(t, p, "priority") != 1 {
		t.Errorf("после edit 0/1 = %v", p)
	}

	// Ввод расхода из meter(): cap приходит строкой "3.5", uid/pid — числа.
	status, body = env.post(t, map[string]any{"action": "user", "name": "UI User", "data": homeLink})
	if status != http.StatusOK {
		t.Fatalf("user: %d %v", status, body)
	}
	uid := env.users()[0].ID
	status, body = env.post(t, map[string]any{"cap": "3.5", "uid": uid, "pid": pid, "action": "usage"})
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("usage cap строкой: %d %v", status, body)
	}
	d = env.dashboard(t)
	if got := objectField(t, findUser(t, d, "UI User"), "usage")[strconv.Itoa(pid)]; got != 3.5 {
		t.Errorf("usage = %v, ожидалось 3.5", got)
	}

	// uid/pid строками (pydantic lax: "1" и "1.0" → 1).
	status, body = env.postRaw(t, fmt.Sprintf(`{"cap":"4.5","uid":"%d.0","pid":"%d.0","action":"usage"}`, uid, pid))
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("usage uid/pid строками: %d %v", status, body)
	}
	d = env.dashboard(t)
	if got := objectField(t, findUser(t, d, "UI User"), "usage")[strconv.Itoa(pid)]; got != 4.5 {
		t.Errorf("usage uid/pid строками = %v, ожидалось 4.5", got)
	}
	// Целочисленный JSON-float для int-полей: priority 2.0 → 2, pid 1.0 → 1.
	status, body = env.postRaw(t, fmt.Sprintf(`{"action":"edit","pid":%d,"cap":1.0,"priority":2.0}`, pid))
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("edit priority=2.0: %d %v", status, body)
	}
	p = findProvider(t, env.dashboard(t), "UI Provider")
	if p["cap"] != float64(1) || intField(t, p, "priority") != 2 {
		t.Errorf("после edit 2.0 = %v", p)
	}
	status, body = env.postRaw(t, fmt.Sprintf(`{"action":"reset","pid":%d.0}`, pid))
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("reset pid=1.0: %d %v", status, body)
	}

	// Негативы: мусорные строки, bool, дробные для int, NaN/Inf, границы.
	bad := map[string]string{
		"cap строка не число":      `{"action":"provider","cap":"abc"}`,
		"cap bool":                 `{"action":"provider","cap":true}`,
		"cap строка NaN":           `{"action":"provider","cap":"NaN"}`,
		"cap строка Inf":           `{"action":"provider","cap":"Inf"}`,
		"cap строка отрицательный": `{"action":"provider","cap":"-0.1"}`,
		"cap строка > 1e7":         `{"action":"provider","cap":"10000000.1"}`,
		"priority дробная строка":  `{"action":"provider","priority":"1.5"}`,
		"priority bool":            `{"action":"provider","priority":true}`,
		"priority строка bool":     `{"action":"provider","priority":"true"}`,
		"priority строка > 999":    `{"action":"provider","priority":"1000"}`,
		"priority дробное число":   `{"action":"provider","priority":1.5}`,
		"uid bool":                 `{"action":"user","uid":true}`,
		"uid строка не число":      `{"action":"user","uid":"abc"}`,
		"pid дробная строка":       `{"action":"refresh","pid":"1.5"}`,
		"pid дробное число":        `{"action":"refresh","pid":1.5}`,
	}
	for name, raw := range bad {
		status, body := env.postRaw(t, raw)
		if status != http.StatusUnprocessableEntity {
			t.Errorf("%s: status = %d, ожидалось 422 (%v)", name, status, body)
			continue
		}
		if detail, _ := body["detail"].(string); detail != "invalid request" {
			t.Errorf("%s: detail = %v", name, body["detail"])
		}
	}
}

// --------------------------------------------------------------------------
// GET /sub/{token}

func TestAppSubProfiles(t *testing.T) {
	env := newAppEnv(t)
	ref := env.user["ref"].(string)
	status, body := env.post(t, map[string]any{"action": "user", "trusted_ref": ref})
	if status != http.StatusOK {
		t.Fatalf("user: %d %v", status, body)
	}
	rows := env.users()
	if len(rows) != 1 {
		t.Fatalf("users = %d", len(rows))
	}
	uid, token := rows[0].ID, rows[0].Token
	homeUUID := strings.TrimPrefix(strings.Split(env.user["home"].(string), "@")[0], "vless://")
	lteUUID := strings.TrimPrefix(strings.Split(env.user["lte"].(string), "@")[0], "vless://")

	res := env.get(t, "/sub/"+token)
	if res.status != http.StatusOK {
		t.Fatalf("/sub = %d: %s", res.status, res.body)
	}
	if ct := res.header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q", ct)
	}
	if got := res.header.Get("Profile-Title"); got != "Orbit" {
		t.Errorf("profile-title = %q", got)
	}
	if got := res.header.Get("Profile-Update-Interval"); got != "1" {
		t.Errorf("profile-update-interval = %q", got)
	}
	if len(res.body) > 0 && res.body[len(res.body)-1] == '\n' {
		t.Error("ответ /sub с завершающим \\n")
	}
	if strings.Contains(string(res.body), "vnext") {
		t.Error("в профилях есть vnext (нужен плоский VLESS)")
	}
	var profiles []map[string]any
	if err := json.Unmarshal(res.body, &profiles); err != nil {
		t.Fatalf("профили: %v", err)
	}
	if len(profiles) != 2 {
		t.Fatalf("профилей %d, ожидалось 2", len(profiles))
	}
	if profiles[0]["remarks"] != "Домашний" || profiles[1]["remarks"] != "Мобильный" {
		t.Errorf("remarks = %v, %v", profiles[0]["remarks"], profiles[1]["remarks"])
	}
	homeNode := vlessOutbound(t, profiles[0])
	lteNode := vlessOutbound(t, profiles[1])
	if sec := homeNode["streamSettings"].(map[string]any)["security"]; sec != "tls" {
		t.Errorf("home security = %v", sec)
	}
	if sec := lteNode["streamSettings"].(map[string]any)["security"]; sec != "reality" {
		t.Errorf("lte security = %v", sec)
	}
	homeSettings := homeNode["settings"].(map[string]any)
	if homeSettings["address"] != "home.example.org" || homeSettings["id"] != homeUUID {
		t.Errorf("home settings = %v", homeSettings)
	}
	if _, ok := homeSettings["vnext"]; ok {
		t.Error("home settings содержит vnext")
	}
	lteSettings := lteNode["settings"].(map[string]any)
	if lteSettings["address"] != "lte.example.org" || lteSettings["id"] != lteUUID {
		t.Errorf("lte settings = %v", lteSettings)
	}
	if tags := outboundTags(t, profiles[0]); !tags["direct"] || !tags["via-0-0"] {
		t.Errorf("теги домашнего профиля = %v", tags)
	}

	// ws-провайдер в lte: маршрут через доверенный домашний узел (tls).
	relay := strings.Replace(env.user["home"].(string), "type=tcp", "type=ws", 1)
	status, body = env.post(t, map[string]any{"action": "provider", "name": "relay", "mode": "lte", "data": relay})
	if status != http.StatusOK {
		t.Fatalf("provider relay: %d %v", status, body)
	}
	res = env.get(t, "/sub/"+token)
	if res.status != http.StatusOK {
		t.Fatalf("/sub после relay = %d: %s", res.status, res.body)
	}
	if err := json.Unmarshal(res.body, &profiles); err != nil {
		t.Fatalf("профили после relay: %v", err)
	}
	out := outboundsByTag(t, profiles[1])
	security := func(tag string) string {
		t.Helper()
		o, ok := out[tag]
		if !ok {
			t.Fatalf("нет outbound %q", tag)
		}
		ss, _ := o["streamSettings"].(map[string]any)
		sec, _ := ss["security"].(string)
		return sec
	}
	if got := security("via-0-0"); got != "reality" {
		t.Errorf("via-0-0 security = %q, ожидалось reality", got)
	}
	if got := security("via-1-0"); got != "tls" {
		t.Errorf("via-1-0 security = %q, ожидалось tls", got)
	}
	sock, _ := out["via-1-0"]["streamSettings"].(map[string]any)["sockopt"].(map[string]any)
	if sock["dialerProxy"] != "entry-via-1-0" {
		t.Errorf("via-1-0 sockopt = %v", sock)
	}
	if got := out["via-1-0"]["settings"].(map[string]any)["id"]; got != homeUUID {
		t.Errorf("via-1-0 settings.id = %v, ожидался UUID домашнего профиля", got)
	}
	if entry, ok := out["entry-via-1-0"]; !ok || entry["protocol"] != "vless" {
		t.Errorf("entry-via-1-0 = %v", out["entry-via-1-0"])
	}

	// Ручной профиль: оба режима из endpoint, ws_exit не подставляется.
	homeLink := env.user["home"].(string)
	status, body = env.post(t, map[string]any{"action": "user", "name": "Manual", "data": homeLink})
	if status != http.StatusOK {
		t.Fatalf("user manual: %d %v", status, body)
	}
	rows = env.users()
	legacy := rows[len(rows)-1]
	res = env.get(t, "/sub/"+legacy.Token)
	if res.status != http.StatusOK {
		t.Fatalf("legacy /sub = %d: %s", res.status, res.body)
	}
	var legacyProfiles []map[string]any
	if err := json.Unmarshal(res.body, &legacyProfiles); err != nil {
		t.Fatalf("legacy профили: %v", err)
	}
	if len(legacyProfiles) != 2 {
		t.Fatalf("legacy профилей %d", len(legacyProfiles))
	}
	manualUUID := strings.TrimPrefix(strings.Split(homeLink, "@")[0], "vless://")
	for i, wantRemarks := range []string{"Домашний", "Мобильный"} {
		node := vlessOutbound(t, legacyProfiles[i])
		if legacyProfiles[i]["remarks"] != wantRemarks {
			t.Errorf("legacy remarks[%d] = %v", i, legacyProfiles[i]["remarks"])
		}
		settings := node["settings"].(map[string]any)
		if settings["address"] != "home.example.org" || settings["id"] != manualUUID {
			t.Errorf("legacy settings[%d] = %v", i, settings)
		}
	}
	lout := outboundsByTag(t, legacyProfiles[1])
	if o, ok := lout["via-1-0"]; !ok {
		t.Error("нет via-1-0 в ручном мобильном профиле")
	} else if got := o["settings"].(map[string]any)["id"]; got != manualUUID {
		t.Errorf("ручной via-1-0 settings.id = %v, ожидался %s", got, manualUUID)
	}

	// Лимит LTE: израсходованная доля исключает провайдера из мобильного профиля.
	status, body = env.post(t, map[string]any{"action": "provider", "name": "capped", "mode": "lte", "data": homeLink, "cap": 10, "priority": 2})
	if status != http.StatusOK {
		t.Fatalf("provider capped: %d %v", status, body)
	}
	cappedID := intField(t, findProvider(t, env.dashboard(t), "capped"), "id")
	cappedTag := "via-" + strconv.Itoa(cappedID) + "-0"
	res = env.get(t, "/sub/"+token)
	if err := json.Unmarshal(res.body, &profiles); err != nil {
		t.Fatalf("профили capped: %v", err)
	}
	if !outboundTags(t, profiles[1])[cappedTag] {
		t.Fatalf("провайдер capped не попал в мобильный профиль")
	}
	if outboundTags(t, profiles[0])[cappedTag] {
		t.Errorf("провайдер mode=lte попал в домашний профиль")
	}
	status, body = env.post(t, map[string]any{"action": "usage", "uid": uid, "pid": cappedID, "cap": 10})
	if status != http.StatusOK {
		t.Fatalf("usage capped: %d %v", status, body)
	}
	res = env.get(t, "/sub/"+token)
	if err := json.Unmarshal(res.body, &profiles); err != nil {
		t.Fatalf("профили после usage: %v", err)
	}
	if outboundTags(t, profiles[1])[cappedTag] {
		t.Errorf("исчерпанный провайдер остался в мобильном профиле")
	}

	// Неизвестный токен → 404.
	res = env.get(t, "/sub/nope")
	assertStatusDetail(t, res.status, decodeObject(t, res.body), 404, "Not Found")

	// Каталог истёк (TTL 1800 с): связанный профиль → 503, ручной работает.
	env.clock.advance(3600 * time.Second)
	res = env.get(t, "/sub/"+token)
	if res.status != http.StatusServiceUnavailable {
		t.Fatalf("истёкший каталог: %d %s", res.status, res.body)
	}
	assertStatusDetail(t, res.status, decodeObject(t, res.body), 503,
		"Каталог VPN недоступен. Обновите его и повторите попытку.")
	if res := env.get(t, "/sub/"+legacy.Token); res.status != http.StatusOK {
		t.Errorf("legacy при истёкшем каталоге: %d", res.status)
	}
	env.clock.set(time.Unix(env.issued+25, 0).UTC())

	// Профиль удалён из каталога → 404 с detail, ручной работает.
	if !env.publish([]map[string]any{}, 1) {
		t.Fatal("publish([]) = false")
	}
	res = env.get(t, "/sub/"+token)
	if res.status != http.StatusNotFound {
		t.Fatalf("удалённый профиль: %d %s", res.status, res.body)
	}
	assertStatusDetail(t, res.status, decodeObject(t, res.body), 404,
		"Профиль отключён или отсутствует в VLESS Manager")
	if res := env.get(t, "/sub/"+legacy.Token); res.status != http.StatusOK {
		t.Errorf("legacy после удаления профиля: %d", res.status)
	}
}

// --------------------------------------------------------------------------
// GET /api/qr/{uid} и QRCodeSVG

func TestAppQR(t *testing.T) {
	env := newAppEnv(t)
	status, body := env.post(t, map[string]any{"action": "user", "trusted_ref": env.user["ref"]})
	if status != http.StatusOK {
		t.Fatalf("user: %d %v", status, body)
	}
	rows := env.users()
	uid, token := rows[0].ID, rows[0].Token

	res := env.get(t, "/api/qr/"+strconv.Itoa(uid))
	if res.status != http.StatusOK {
		t.Fatalf("qr: %d %s", res.status, res.body)
	}
	if ct := res.header.Get("Content-Type"); ct != "image/svg+xml" {
		t.Errorf("Content-Type = %q", ct)
	}
	svg := string(res.body)
	if !strings.Contains(svg, "<svg") || !strings.Contains(svg, "<path") {
		t.Errorf("SVG без <svg/<path: %s", svg)
	}
	var doc struct {
		XMLName xml.Name
	}
	if err := xml.Unmarshal(res.body, &doc); err != nil {
		t.Errorf("SVG невалидный XML: %v", err)
	} else if doc.XMLName.Local != "svg" {
		t.Errorf("корневой элемент = %q", doc.XMLName.Local)
	}
	want, err := orbit.QRCodeSVG("http://127.0.0.1:8765/sub/" + token)
	if err != nil {
		t.Fatalf("QRCodeSVG: %v", err)
	}
	if svg != want {
		t.Error("SVG не соответствует QRCodeSVG(BASE + /sub/ + token)")
	}

	res = env.get(t, "/api/qr/9999")
	if res.status != http.StatusNotFound {
		t.Errorf("несуществующий uid: %d, ожидалось 404", res.status)
	}
	assertStatusDetail(t, res.status, decodeObject(t, res.body), 404, "Not Found")

	res = env.get(t, "/api/qr/abc")
	if res.status != http.StatusUnprocessableEntity {
		t.Errorf("нечисловой uid: %d, ожидалось 422", res.status)
	}
	if ct := res.header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q", ct)
	}
}

func TestQRSVG(t *testing.T) {
	svg, err := orbit.QRCodeSVG("http://127.0.0.1:8765/sub/token-one")
	if err != nil {
		t.Fatalf("QRCodeSVG: %v", err)
	}
	if !strings.HasPrefix(svg, "<?xml") || !strings.Contains(svg, "<svg") || !strings.Contains(svg, "<path") {
		t.Errorf("SVG = %.120s", svg)
	}
	if !strings.Contains(svg, `fill="#000000"`) {
		t.Error("SVG без чёрной заливки пути")
	}
	var doc struct {
		XMLName xml.Name
	}
	if err := xml.Unmarshal([]byte(svg), &doc); err != nil || doc.XMLName.Local != "svg" {
		t.Errorf("SVG невалидный XML: %v (%q)", err, doc.XMLName.Local)
	}
	other, err := orbit.QRCodeSVG("http://127.0.0.1:8765/sub/token-two")
	if err != nil {
		t.Fatalf("QRCodeSVG other: %v", err)
	}
	if other == svg {
		t.Error("SVG не зависит от содержимого")
	}
}

// --------------------------------------------------------------------------
// POST /api action=refresh / refresh-trusted

func TestAppRefreshTrustedAndProvider(t *testing.T) {
	env := newAppEnv(t)
	homeLink := env.user["home"].(string)
	mobileLink := env.user["lte"].(string)
	feedText := homeLink + "\n" + mobileLink + "\n"
	env.server.set([]byte(feedText))
	status, body := env.post(t, map[string]any{
		"action": "provider", "name": "src", "mode": "both", "data": "https://example.test/feed",
	})
	if status != http.StatusOK {
		t.Fatalf("provider: %d %v", status, body)
	}
	pid := intField(t, findProvider(t, env.dashboard(t), "src"), "id")
	checked0 := floatField(t, findProvider(t, env.dashboard(t), "src"), "checked")
	if checked0 != float64(env.clock.Now().Unix()) {
		t.Errorf("checked = %v, ожидалось %d", checked0, env.clock.Now().Unix())
	}

	// Успешное обновление ленты.
	env.clock.advance(10 * time.Second)
	env.server.set([]byte(homeLink + "\n"))
	status, body = env.post(t, map[string]any{"action": "refresh", "pid": pid})
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("refresh: %d %v", status, body)
	}
	p := findProvider(t, env.dashboard(t), "src")
	if c := objectField(t, p, "counts"); intField(t, c, "home") != 1 || intField(t, c, "lte") != 1 {
		t.Errorf("counts после refresh = %v", c)
	}
	if p["failed"] != float64(0) {
		t.Errorf("failed после refresh = %v", p["failed"])
	}
	if got := floatField(t, p, "checked"); got <= checked0 || got != float64(env.clock.Now().Unix()) {
		t.Errorf("checked = %v (было %v)", got, checked0)
	}

	// Ошибка источника → 400, failed=1, прежние ноды сохраняются.
	env.clock.advance(10 * time.Second)
	env.server.set([]byte("not a feed"))
	status, body = env.post(t, map[string]any{"action": "refresh", "pid": pid})
	assertStatusDetail(t, status, body, 400, "Источник недоступен. Сохранена предыдущая версия.")
	p = findProvider(t, env.dashboard(t), "src")
	if p["failed"] != float64(1) {
		t.Errorf("failed после ошибки = %v", p["failed"])
	}
	if c := objectField(t, p, "counts"); intField(t, c, "home") != 1 || intField(t, c, "lte") != 1 {
		t.Errorf("counts после ошибки = %v", c)
	}
	if got := floatField(t, p, "checked"); got != float64(env.clock.Now().Unix()) {
		t.Errorf("checked после ошибки = %v", got)
	}
	status, body = env.post(t, map[string]any{"action": "refresh", "pid": 999})
	assertStatusDetail(t, status, body, 400, "Источник недоступен. Сохранена предыдущая версия.")

	// refresh-trusted: успех обновляет снимок и issued.
	second := accountMap()
	second["name"] = "Second"
	doc, err := json.Marshal(map[string]any{"version": 1, "accounts": []map[string]any{env.user, second}})
	if err != nil {
		t.Fatalf("marshal catalog: %v", err)
	}
	env.server.set(fernetEncryptAtTime(t, env.key, doc, env.issued+5))
	status, body = env.post(t, map[string]any{"action": "refresh-trusted"})
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("refresh-trusted: %d %v", status, body)
	}
	d := env.dashboard(t)
	tr := objectField(t, d, "trusted")
	if tr["failed"] != false || tr["available"] != true || intField(t, tr, "issued") != int(env.issued+5) {
		t.Errorf("trusted после refresh = %v", tr)
	}
	if accounts := listField(t, tr, "accounts"); len(accounts) != 2 {
		t.Errorf("trusted.accounts = %v, ожидалось 2", accounts)
	}

	// refresh-trusted: плохой ответ → 503, старый снимок остаётся доступен.
	env.server.set([]byte("untrusted content"))
	status, body = env.post(t, map[string]any{"action": "refresh-trusted"})
	assertStatusDetail(t, status, body, 503,
		"Не удалось обновить каталог VPN. Проверьте источник или повторите позже.")
	d = env.dashboard(t)
	tr = objectField(t, d, "trusted")
	if tr["failed"] != true || tr["available"] != true || intField(t, tr, "issued") != int(env.issued+5) {
		t.Errorf("trusted после ошибки = %v", tr)
	}
	if accounts := listField(t, tr, "accounts"); len(accounts) != 2 {
		t.Errorf("trusted.accounts после ошибки = %v", accounts)
	}
}

// --------------------------------------------------------------------------
// SyncProviders / циклы sync 300 с и trusted 300 с

func TestAppSyncProviders(t *testing.T) {
	env := newAppEnv(t)
	homeLink := env.user["home"].(string)
	mobileLink := env.user["lte"].(string)
	env.server.set([]byte(homeLink + "\n" + mobileLink + "\n"))
	for _, name := range []string{"old", "fresh"} {
		status, body := env.post(t, map[string]any{
			"action": "provider", "name": name, "mode": "both", "data": "https://example.test/feed",
		})
		if status != http.StatusOK {
			t.Fatalf("provider %s: %d %v", name, status, body)
		}
	}
	d := env.dashboard(t)
	oldID := intField(t, findProvider(t, d, "old"), "id")
	freshID := intField(t, findProvider(t, d, "fresh"), "id")
	now := env.clock.Now().Unix()
	env.exec("UPDATE providers SET checked=? WHERE id=?", float64(now-13*3600), oldID)
	env.exec("UPDATE providers SET checked=? WHERE id=?", float64(now-1*3600), freshID)

	requestsBefore := env.server.requestCount()
	env.server.set([]byte(homeLink + "\n"))
	env.app.SyncProviders(context.Background())
	if got := env.server.requestCount(); got != requestsBefore+1 {
		t.Errorf("запросов к источнику %d, ожидалось %d", got, requestsBefore+1)
	}
	d = env.dashboard(t)
	old := findProvider(t, d, "old")
	if c := objectField(t, old, "counts"); intField(t, c, "home") != 1 || intField(t, c, "lte") != 1 {
		t.Errorf("old.counts = %v", c)
	}
	if old["failed"] != float64(0) {
		t.Errorf("old.failed = %v", old["failed"])
	}
	if got := floatField(t, old, "checked"); got != float64(now) {
		t.Errorf("old.checked = %v, ожидалось %d", got, now)
	}
	fresh := findProvider(t, d, "fresh")
	if got := floatField(t, fresh, "checked"); got != float64(now-3600) {
		t.Errorf("fresh.checked изменился: %v", got)
	}
	if c := objectField(t, fresh, "counts"); intField(t, c, "home") != 2 || intField(t, c, "lte") != 2 {
		t.Errorf("fresh.counts = %v", c)
	}

	// Ошибка синхронизации помечает failed=1, не меняя nodes.
	env.exec("UPDATE providers SET checked=? WHERE id=?", float64(now-13*3600), oldID)
	env.server.set([]byte("broken"))
	env.app.SyncProviders(context.Background())
	old = findProvider(t, env.dashboard(t), "old")
	if old["failed"] != float64(1) {
		t.Errorf("old.failed после ошибки = %v", old["failed"])
	}
	if c := objectField(t, old, "counts"); intField(t, c, "home") != 1 || intField(t, c, "lte") != 1 {
		t.Errorf("old.counts после ошибки = %v", c)
	}
}

func TestAppLoops(t *testing.T) {
	env := newAppEnv(t)

	// RunTrustedSync без URL каталога сразу завершается.
	localTrusted := orbit.NewTrusted(orbit.TrustedConfig{URL: "", KeyPath: env.keyPath, Now: env.clock.Now})
	local, err := orbit.NewApp(orbit.AppConfig{
		DBPath:  filepath.Join(env.dir, "loop.db"),
		Trusted: localTrusted,
		Now:     env.clock.Now,
	})
	if err != nil {
		t.Fatalf("NewApp local: %v", err)
	}
	t.Cleanup(func() { _ = local.Close() })
	done := make(chan struct{})
	go func() {
		local.RunTrustedSync(context.Background())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("RunTrustedSync не завершился при пустом URL")
	}

	// RunProviderSync: сразу обновляет истёкшего провайдера и останавливается по ctx.
	homeLink := env.user["home"].(string)
	env.server.set([]byte(homeLink + "\n"))
	status, body := env.post(t, map[string]any{
		"action": "provider", "name": "loop", "mode": "both", "data": "https://example.test/feed",
	})
	if status != http.StatusOK {
		t.Fatalf("provider loop: %d %v", status, body)
	}
	pid := intField(t, findProvider(t, env.dashboard(t), "loop"), "id")
	env.exec("UPDATE providers SET checked=? WHERE id=?", float64(env.clock.Now().Unix()-13*3600), pid)
	env.server.set([]byte(homeLink + "\n"))
	requestsBefore := env.server.requestCount()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		env.app.RunProviderSync(ctx)
		close(stopped)
	}()
	deadline := time.Now().Add(3 * time.Second)
	for env.server.requestCount() == requestsBefore && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if env.server.requestCount() != requestsBefore+1 {
		cancel()
		t.Fatalf("RunProviderSync не обновил провайдера (запросов %d)", env.server.requestCount()-requestsBefore)
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("RunProviderSync не остановился по отмене контекста")
	}
	p := findProvider(t, env.dashboard(t), "loop")
	if c := objectField(t, p, "counts"); intField(t, c, "home") != 1 || intField(t, c, "lte") != 1 {
		t.Errorf("loop.counts = %v", c)
	}
}
