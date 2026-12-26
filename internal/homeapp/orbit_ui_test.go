package homeapp

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"testing/fstest"
)

// --- Вспомогательные средства Task 18 (homeapp orbit-ui) ---

const (
	orbitHTMLFixture = `<!doctype html><title>Orbit</title><script src="/client.js"></script>`
	orbitJSFixture   = "console.log('orbit')"
	// orbitTestCSP — Content-Security-Policy из secure() в orbit_ui.py дословно
	// (frame-ancestors — BOARD Homarr, константа из брифа).
	orbitTestCSP = "default-src 'none'; script-src 'self'; style-src 'unsafe-inline'; " +
		"img-src 'self' data:; connect-src 'self'; frame-ancestors http://192.168.1.100:7575; base-uri 'none'"
)

// orbitSessionCall — вызов проверки сессии Homarr (BOARD/api/auth/session).
type orbitSessionCall struct {
	method string
	path   string
	cookie string
	auth   string
	host   string
}

// orbitCall — вызов проксируемого Orbit-апстрима.
type orbitCall struct {
	method      string
	path        string
	xOrbit      string
	contentType string
	cookie      string
	body        string
}

// orbitFixture — приложение `homeapp orbit-ui` поверх httptest-заглушек
// Homarr и Orbit: адреса апстримов — через BaseURLs ("board", "orbit").
type orbitFixture struct {
	t        *testing.T
	env      map[string]string
	baseURLs map[string]string
	handler  *orbitUI
	server   *httptest.Server
	client   *http.Client
	boardURL string
	orbitURL string

	mu          sync.Mutex
	sessions    []orbitSessionCall
	calls       []orbitCall
	sessionFunc func(http.ResponseWriter, *http.Request)
	orbitFunc   func(http.ResponseWriter, *http.Request)
}

// orbitWriteJSON — заглушка с готовым JSON-телом.
func orbitWriteJSON(status int, body string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

// orbitRawReply — заглушка Orbit с произвольными статусом, типом и телом;
// пустой contentType подавляет автоопределение Content-Type в net/http
// (заголовок остаётся отсутствующим, как у апстрима без Content-Type).
func orbitRawReply(status int, contentType, body string, extra map[string]string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		if contentType == "" {
			w.Header()["Content-Type"] = nil
		} else {
			w.Header().Set("Content-Type", contentType)
		}
		for key, value := range extra {
			w.Header().Set(key, value)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

// orbitSessionReply — заглушка сессии Homarr с заданным статусом и телом.
func orbitSessionReply(status int, body string) func(http.ResponseWriter, *http.Request) {
	return orbitWriteJSON(status, body)
}

// newOrbitFixture поднимает NewOrbitUI с фейковыми Homarr и Orbit; overrides
// правят env (пустое значение — удалить переменную).
func newOrbitFixture(t *testing.T, overrides map[string]string) *orbitFixture {
	t.Helper()
	f := &orbitFixture{
		t:           t,
		sessionFunc: orbitSessionReply(http.StatusOK, `{"user":{"id":"owner"}}`),
		orbitFunc:   orbitWriteJSON(http.StatusOK, `{"ok":true}`),
	}
	board := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.sessions = append(f.sessions, orbitSessionCall{
			method: r.Method, path: r.URL.Path, cookie: r.Header.Get("Cookie"),
			auth: r.Header.Get("Authorization"), host: r.Host,
		})
		session := f.sessionFunc
		f.mu.Unlock()
		session(w, r)
	}))
	t.Cleanup(board.Close)
	orbit := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.calls = append(f.calls, orbitCall{
			method: r.Method, path: r.URL.Path, xOrbit: r.Header.Get("X-Orbit"),
			contentType: r.Header.Get("Content-Type"), cookie: r.Header.Get("Cookie"),
			body: string(raw),
		})
		reply := f.orbitFunc
		f.mu.Unlock()
		reply(w, r)
	}))
	t.Cleanup(orbit.Close)
	f.env = map[string]string{"ORBIT_OWNER": "owner"}
	for key, value := range overrides {
		if value == "" {
			delete(f.env, key)
		} else {
			f.env[key] = value
		}
	}
	f.boardURL, f.orbitURL = board.URL, orbit.URL
	f.baseURLs = map[string]string{"board": board.URL, "orbit": orbit.URL}
	web := fstest.MapFS{
		"web/orbit.html": &fstest.MapFile{Data: []byte(orbitHTMLFixture)},
		"web/orbit.js":   &fstest.MapFile{Data: []byte(orbitJSFixture)},
	}
	handler, err := NewOrbitUI(Config{
		Env:      func(key string) string { return f.env[key] },
		Web:      web,
		BaseURLs: f.baseURLs,
	})
	if err != nil {
		t.Fatalf("NewOrbitUI: %v", err)
	}
	f.handler = handler.(*orbitUI)
	f.server = httptest.NewServer(handler)
	t.Cleanup(f.server.Close)
	f.client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	return f
}

// newRequest — запрос как от клиента orbit.js: Host 192.168.1.100, Origin
// ORIGIN, X-Home-Orbit: 1, кука сессии Homarr; edit правит запрос до отправки.
func (f *orbitFixture) newRequest(method, target string, body []byte, edit func(*http.Request)) *http.Request {
	f.t.Helper()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, f.server.URL+target, reader)
	if err != nil {
		f.t.Fatalf("new request: %v", err)
	}
	req.Host = orbitHost
	req.Header.Set("Origin", orbitOrigin)
	req.Header.Set("X-Home-Orbit", "1")
	req.Header.Set("Cookie", "homarr.session-token=dummy")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if edit != nil {
		edit(req)
	}
	return req
}

func (f *orbitFixture) do(method, target string, body []byte, edit func(*http.Request)) *apiResponse {
	f.t.Helper()
	req := f.newRequest(method, target, body, edit)
	resp, err := f.client.Do(req)
	if err != nil {
		f.t.Fatalf("%s %s: %v", method, target, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		f.t.Fatalf("read %s %s: %v", method, target, err)
	}
	return &apiResponse{status: resp.StatusCode, body: string(data), header: resp.Header}
}

func (f *orbitFixture) get(target string, edit func(*http.Request)) *apiResponse {
	return f.do(http.MethodGet, target, nil, edit)
}

func (f *orbitFixture) post(target string, body []byte, edit func(*http.Request)) *apiResponse {
	return f.do(http.MethodPost, target, body, edit)
}

func (f *orbitFixture) onSession(fn func(http.ResponseWriter, *http.Request)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessionFunc = fn
}

func (f *orbitFixture) onOrbit(fn func(http.ResponseWriter, *http.Request)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.orbitFunc = fn
}

func (f *orbitFixture) sessionCalls() []orbitSessionCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]orbitSessionCall(nil), f.sessions...)
}

func (f *orbitFixture) orbitCalls() []orbitCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]orbitCall(nil), f.calls...)
}

func dropXOrbit(r *http.Request) { r.Header.Del("X-Home-Orbit") }

func assertOrbitBody(t *testing.T, res *apiResponse, want string) {
	t.Helper()
	if res.body != want {
		t.Fatalf("тело ответа:\n got: %s\nwant: %s", res.body, want)
	}
}

// assertOrbitSecure — заголовки secure-middleware на ответе.
func assertOrbitSecure(t *testing.T, res *apiResponse, label string) {
	t.Helper()
	if got := res.header.Get("Cache-Control"); got != "private, no-store" {
		t.Fatalf("%s: Cache-Control = %q", label, got)
	}
	if got := res.header.Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("%s: Referrer-Policy = %q", label, got)
	}
	if got := res.header.Get("Content-Security-Policy"); got != orbitTestCSP {
		t.Fatalf("%s: CSP = %q", label, got)
	}
}

// --- Заголовки безопасности ---

// TestSecurityHeaders — secure-middleware orbit_ui.py: Cache-Control,
// Referrer-Policy и CSP (дословно константа брифа) на всех ответах —
// 200, 307, 400, 401, 403, 404, 405, 413, 502.
func TestSecurityHeaders(t *testing.T) {
	if orbitCSP != orbitTestCSP {
		t.Fatalf("orbitCSP = %q, want %q", orbitCSP, orbitTestCSP)
	}
	f := newOrbitFixture(t, nil)

	ok := f.get("/", nil)
	if ok.status != http.StatusOK {
		t.Fatalf("GET /: %d (%s)", ok.status, ok.body)
	}
	assertOrbitSecure(t, ok, "GET /")

	script := f.get("/client.js", dropCookie)
	if script.status != http.StatusOK {
		t.Fatalf("GET /client.js: %d (%s)", script.status, script.body)
	}
	assertOrbitSecure(t, script, "GET /client.js")

	unauth := f.get("/", dropCookie)
	if unauth.status != http.StatusUnauthorized {
		t.Fatalf("GET / без куки: %d (%s)", unauth.status, unauth.body)
	}
	assertOrbitSecure(t, unauth, "401")

	host := f.get("/", func(r *http.Request) { r.Host = "evil.example" })
	if host.status != http.StatusBadRequest {
		t.Fatalf("чужой Host: %d (%s)", host.status, host.body)
	}
	assertOrbitSecure(t, host, "400")

	forbidden := f.post("/api/change", []byte(`{}`), dropOrigin)
	if forbidden.status != http.StatusForbidden {
		t.Fatalf("POST /api/change без Origin: %d (%s)", forbidden.status, forbidden.body)
	}
	assertOrbitSecure(t, forbidden, "403")

	notFound := f.get("/nope", nil)
	if notFound.status != http.StatusNotFound {
		t.Fatalf("GET /nope: %d", notFound.status)
	}
	assertOrbitSecure(t, notFound, "404")

	method := f.post("/", nil, nil)
	if method.status != http.StatusMethodNotAllowed {
		t.Fatalf("POST /: %d", method.status)
	}
	assertOrbitSecure(t, method, "405")

	redirect := f.get("/api/state/", nil)
	if redirect.status != http.StatusTemporaryRedirect {
		t.Fatalf("GET /api/state/: %d", redirect.status)
	}
	assertOrbitSecure(t, redirect, "307")

	tooLarge := f.post("/api/change", bytes.Repeat([]byte("x"), 4_200_001), nil)
	if tooLarge.status != http.StatusRequestEntityTooLarge {
		t.Fatalf("POST /api/change > 4.2 МБ: %d (%s)", tooLarge.status, tooLarge.body)
	}
	assertOrbitSecure(t, tooLarge, "413")

	f.onOrbit(orbitRawReply(http.StatusInternalServerError, "application/json", `{"detail":"boom"}`, nil))
	badGateway := f.get("/api/state", nil)
	if badGateway.status != http.StatusBadGateway {
		t.Fatalf("GET /api/state при 500 апстрима: %d (%s)", badGateway.status, badGateway.body)
	}
	assertOrbitSecure(t, badGateway, "502")
}

// --- Статика и маршрутизация ---

// TestOrbitUIStaticAndRouting — GET / (HTML, за владельцем), GET /client.js
// (без авторизации), 404/405/HEAD, редиректы trailing slash (redirect_slashes
// FastAPI: rstrip "/" и 307 до авторизации — как у Starlette).
func TestOrbitUIStaticAndRouting(t *testing.T) {
	f := newOrbitFixture(t, nil)

	index := f.get("/", nil)
	if index.status != http.StatusOK {
		t.Fatalf("GET /: %d (%s)", index.status, index.body)
	}
	if got := index.header.Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Fatalf("Content-Type / = %q", got)
	}
	assertOrbitBody(t, index, orbitHTMLFixture)
	if len(f.sessionCalls()) != 1 {
		t.Fatalf("GET /: вызовов сессии %d, want 1", len(f.sessionCalls()))
	}

	script := f.get("/client.js", dropCookie)
	if script.status != http.StatusOK {
		t.Fatalf("GET /client.js без куки: %d (%s)", script.status, script.body)
	}
	if got := script.header.Get("Content-Type"); got != "text/javascript; charset=utf-8" {
		t.Fatalf("Content-Type /client.js = %q", got)
	}
	assertOrbitBody(t, script, orbitJSFixture)
	if calls := f.sessionCalls(); len(calls) != 1 {
		t.Fatalf("/client.js не должен проверять владельца: вызовов сессии %d", len(calls))
	}

	unauth := f.get("/", dropCookie)
	if unauth.status != http.StatusUnauthorized {
		t.Fatalf("GET / без куки: %d (%s)", unauth.status, unauth.body)
	}
	assertOrbitBody(t, unauth, `{"detail":"Unauthorized"}`)

	// 404/405 — форма FastAPI
	notFound := f.get("/index.html", nil)
	if notFound.status != http.StatusNotFound {
		t.Fatalf("GET /index.html: %d", notFound.status)
	}
	assertOrbitBody(t, notFound, `{"detail":"Not Found"}`)
	if got := notFound.header.Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type 404 = %q", got)
	}

	methodCases := []struct {
		method, target, allow string
	}{
		{http.MethodPost, "/", "GET"},
		{http.MethodHead, "/", "GET"},
		{http.MethodOptions, "/", "GET"},
		{http.MethodDelete, "/client.js", "GET"},
		{http.MethodGet, "/api/change", "POST"},
		{http.MethodHead, "/api/change", "POST"},
		{http.MethodPost, "/api/state", "GET"},
		{http.MethodHead, "/api/state", "GET"},
		{http.MethodPost, "/api/qr/5", "GET"},
		{http.MethodPost, "/api/qr/abc", "GET"},
		{http.MethodPut, "/api/qr/5", "GET"},
	}
	for _, tc := range methodCases {
		res := f.do(tc.method, tc.target, nil, nil)
		if res.status != http.StatusMethodNotAllowed {
			t.Fatalf("%s %s: %d (%s)", tc.method, tc.target, res.status, res.body)
		}
		if got := res.header.Get("Allow"); got != tc.allow {
			t.Fatalf("%s %s: Allow = %q, want %q", tc.method, tc.target, got, tc.allow)
		}
		if tc.method != http.MethodHead {
			assertOrbitBody(t, res, `{"detail":"Method Not Allowed"}`)
		}
	}

	// "/x/" → 307 на "/x" (redirect_slashes Starlette: rstrip "/"), до
	// авторизации и независимо от метода.
	redirects := []struct {
		method, target, host, location string
		edit                           func(*http.Request)
	}{
		{http.MethodGet, "/api/state/", orbitHost, "http://192.168.1.100/api/state", dropCookie},
		{http.MethodPost, "/api/change/", orbitHost, "http://192.168.1.100/api/change", nil},
		{http.MethodGet, "/api/qr/5/", orbitHost, "http://192.168.1.100/api/qr/5", dropCookie},
		{http.MethodGet, "/api/qr/5//", orbitHost, "http://192.168.1.100/api/qr/5", nil},
		{http.MethodGet, "/api/qr/abc/", orbitHost, "http://192.168.1.100/api/qr/abc", nil},
		{http.MethodGet, "/api/state//", orbitHost, "http://192.168.1.100/api/state", nil},
		{http.MethodGet, "/client.js/", orbitHost, "http://192.168.1.100/client.js", dropCookie},
		{http.MethodGet, "/api/state/", "192.168.1.100:7577", "http://192.168.1.100:7577/api/state", nil},
	}
	for _, tc := range redirects {
		edit := tc.edit
		host := tc.host
		res := f.do(tc.method, tc.target, nil, func(r *http.Request) {
			r.Host = host
			if edit != nil {
				edit(r)
			}
		})
		if res.status != http.StatusTemporaryRedirect {
			t.Fatalf("%s %s: %d (%s)", tc.method, tc.target, res.status, res.body)
		}
		if got := res.header.Get("Location"); got != tc.location {
			t.Fatalf("%s %s: Location = %q, want %q", tc.method, tc.target, got, tc.location)
		}
		if res.body != "" {
			t.Fatalf("%s %s: тело редиректа %q", tc.method, tc.target, res.body)
		}
	}

	// Без совпадения с маршрутом после rstrip — 404 (не редирект).
	for _, target := range []string{"/api/qr/", "/api/qr", "/api/qr//", "/api/qr/5/extra", "/nope/"} {
		res := f.get(target, nil)
		if res.status != http.StatusNotFound {
			t.Fatalf("GET %s: %d (%s)", target, res.status, res.body)
		}
		assertOrbitBody(t, res, `{"detail":"Not Found"}`)
	}
}

// TestOrbitUIHostCheck — TrustedHostMiddleware: Host не 192.168.1.100 → 400
// текстом «Invalid host header» (заголовки secure остаются), апстримы не
// вызываются; Host с портом допустим.
func TestOrbitUIHostCheck(t *testing.T) {
	f := newOrbitFixture(t, nil)
	for _, host := range []string{"evil.example", "192.168.1.101", "127.0.0.1:7577", "192.168.1.100.evil", "192.168.1.100."} {
		for _, target := range []string{"/", "/client.js", "/api/state", "/api/change", "/api/state/"} {
			res := f.get(target, func(r *http.Request) { r.Host = host })
			if res.status != http.StatusBadRequest {
				t.Fatalf("Host %q %s: %d (%s)", host, target, res.status, res.body)
			}
			if res.body != "Invalid host header" {
				t.Fatalf("Host %q: тело %q", host, res.body)
			}
			if got := res.header.Get("Content-Type"); got != "text/plain; charset=utf-8" {
				t.Fatalf("Host %q: Content-Type = %q", host, got)
			}
			if got := res.header.Get("Content-Security-Policy"); got != orbitTestCSP {
				t.Fatalf("Host %q: CSP = %q", host, got)
			}
		}
	}
	if calls := f.sessionCalls(); len(calls) != 0 {
		t.Fatalf("при чужом Host сессия Homarr вызывалась %d раз", len(calls))
	}
	if calls := f.orbitCalls(); len(calls) != 0 {
		t.Fatalf("при чужом Host Orbit вызывался %d раз", len(calls))
	}
	for _, host := range []string{"192.168.1.100", "192.168.1.100:7577"} {
		if res := f.get("/", func(r *http.Request) { r.Host = host }); res.status != http.StatusOK {
			t.Fatalf("Host %q: %d (%s)", host, res.status, res.body)
		}
	}
}

// TestOrbitUIPostGuards — POST с чужим Origin или без X-Home-Orbit → 403,
// сессия Homarr и Orbit не вызываются; на GET проверка Origin не действует.
func TestOrbitUIPostGuards(t *testing.T) {
	f := newOrbitFixture(t, nil)
	body := []byte(`{"enabled":true}`)
	cases := []struct {
		name string
		edit func(*http.Request)
	}{
		{"чужой Origin", func(r *http.Request) { r.Header.Set("Origin", "http://192.168.1.99:7577") }},
		{"без Origin", dropOrigin},
		{"Origin с хвостом", func(r *http.Request) { r.Header.Set("Origin", orbitOrigin+"/") }},
		{"без X-Home-Orbit", dropXOrbit},
		{"X-Home-Orbit=0", func(r *http.Request) { r.Header.Set("X-Home-Orbit", "0") }},
	}
	for _, tc := range cases {
		res := f.post("/api/change", body, tc.edit)
		if res.status != http.StatusForbidden {
			t.Fatalf("%s POST /api/change: %d (%s)", tc.name, res.status, res.body)
		}
		assertOrbitBody(t, res, `{"detail":"Forbidden"}`)
	}
	if calls := f.sessionCalls(); len(calls) != 0 {
		t.Fatalf("сессия Homarr вызывалась %d раз при отказе по Origin", len(calls))
	}
	if calls := f.orbitCalls(); len(calls) != 0 {
		t.Fatalf("Orbit вызывался %d раз при отказе по Origin", len(calls))
	}
	// Проверки Origin нет на GET; метод проверяется раньше owner.
	if res := f.get("/", func(r *http.Request) { r.Header.Set("Origin", "http://evil") }); res.status != http.StatusOK {
		t.Fatalf("GET / с чужим Origin: %d (%s)", res.status, res.body)
	}
	if res := f.get("/api/state", dropXOrbit); res.status != http.StatusOK {
		t.Fatalf("GET /api/state без X-Home-Orbit: %d (%s)", res.status, res.body)
	}
	if res := f.post("/api/qr/5", body, dropOrigin); res.status != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/qr/5 без Origin: %d (%s)", res.status, res.body)
	}
}

// --- Владелец и сессия Homarr ---

// TestOrbitUIOwnerSession — проверка сессии Homarr: 401 без куки/ORBIT_OWNER,
// 403 при чужом владельце или неверном ответе доски, 503 при сбое/не-JSON,
// 500 текстом без secure-заголовков при user truthy-не-словаре (AttributeError
// в orbit_ui.py вне secure-middleware — как ServerErrorMiddleware Starlette).
func TestOrbitUIOwnerSession(t *testing.T) {
	f := newOrbitFixture(t, nil)
	if res := f.get("/api/state", dropCookie); res.status != http.StatusUnauthorized {
		t.Fatalf("без куки: %d (%s)", res.status, res.body)
	} else {
		assertOrbitBody(t, res, `{"detail":"Unauthorized"}`)
	}
	if calls := f.sessionCalls(); len(calls) != 0 {
		t.Fatalf("без куки сессия вызывалась %d раз", len(calls))
	}
	if res := f.post("/api/change", []byte(`{}`), dropCookie); res.status != http.StatusUnauthorized {
		t.Fatalf("POST /api/change без куки: %d (%s)", res.status, res.body)
	}
	if res := f.get("/", func(r *http.Request) { r.Header.Set("Cookie", "theme=dark; other=1") }); res.status != http.StatusUnauthorized {
		t.Fatalf("без *session-token: %d (%s)", res.status, res.body)
	}

	noOwner := newOrbitFixture(t, map[string]string{"ORBIT_OWNER": ""})
	if res := noOwner.get("/", nil); res.status != http.StatusUnauthorized {
		t.Fatalf("без ORBIT_OWNER: %d (%s)", res.status, res.body)
	}
	if calls := noOwner.sessionCalls(); len(calls) != 0 {
		t.Fatalf("без ORBIT_OWNER сессия вызывалась %d раз", len(calls))
	}

	cases := []struct {
		name   string
		status int
		body   string
		want   int
		reply  string
	}{
		{"чужой владелец", 200, `{"user":{"id":"other"}}`, 403, `{"detail":"Forbidden"}`},
		{"id числом", 200, `{"user":{"id":123}}`, 403, `{"detail":"Forbidden"}`},
		{"нет user", 200, `{}`, 403, `{"detail":"Forbidden"}`},
		{"user null", 200, `{"user":null}`, 403, `{"detail":"Forbidden"}`},
		{"user пустой словарь", 200, `{"user":{}}`, 403, `{"detail":"Forbidden"}`},
		{"сессия массивом", 200, `[1,2]`, 403, `{"detail":"Forbidden"}`},
		{"доска 403", 403, `{"user":{"id":"owner"}}`, 403, `{"detail":"Forbidden"}`},
		{"доска 404", 404, `{"user":{"id":"owner"}}`, 403, `{"detail":"Forbidden"}`},
		{"доска 500 с JSON", 500, `{"x":1}`, 403, `{"detail":"Forbidden"}`},
		{"доска 500 без JSON", 500, `oops`, 503, `{"detail":"Service Unavailable"}`},
		{"доска 200 не-JSON", 200, `<html>`, 503, `{"detail":"Service Unavailable"}`},
		{"user не словарь", 200, `{"user":"owner"}`, 500, `Internal Server Error`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f.onSession(orbitSessionReply(tc.status, tc.body))
			res := f.get("/api/state", nil)
			if res.status != tc.want {
				t.Fatalf("статус %d, want %d (%s)", res.status, tc.want, res.body)
			}
			assertOrbitBody(t, res, tc.reply)
			if tc.want == 500 {
				if got := res.header.Get("Content-Type"); got != "text/plain; charset=utf-8" {
					t.Fatalf("Content-Type 500 = %q", got)
				}
				if got := res.header.Get("Content-Security-Policy"); got != "" {
					t.Fatalf("CSP 500 = %q, want пусто (secure-middleware не срабатывает)", got)
				}
				if got := res.header.Get("Cache-Control"); got != "" {
					t.Fatalf("Cache-Control 500 = %q, want пусто", got)
				}
				if got := res.header.Get("Referrer-Policy"); got != "" {
					t.Fatalf("Referrer-Policy 500 = %q, want пусто", got)
				}
			}
		})
	}
}

// TestOrbitUISessionRequest — запрос к доске: GET BOARD/api/auth/session с
// куками *session-token и без Authorization; прочие куки отбрасываются.
func TestOrbitUISessionRequest(t *testing.T) {
	f := newOrbitFixture(t, nil)
	res := f.get("/api/state", func(r *http.Request) {
		r.Header.Set("Cookie", "theme=dark; homarr.session-token=abc; homarr-session-token=def; other=1")
	})
	if res.status != http.StatusOK {
		t.Fatalf("GET /api/state: %d (%s)", res.status, res.body)
	}
	calls := f.sessionCalls()
	if len(calls) != 1 {
		t.Fatalf("вызовов сессии %d, want 1", len(calls))
	}
	call := calls[0]
	if call.method != http.MethodGet || call.path != "/api/auth/session" {
		t.Fatalf("запрос сессии: %s %s", call.method, call.path)
	}
	if call.cookie != "homarr.session-token=abc; homarr-session-token=def" {
		t.Fatalf("Cookie к доске = %q", call.cookie)
	}
	if call.auth != "" {
		t.Fatalf("Authorization к доске = %q, want пусто", call.auth)
	}
	orbit := f.orbitCalls()
	if len(orbit) != 1 {
		t.Fatalf("вызовов Orbit %d, want 1", len(orbit))
	}
	if orbit[0].cookie != "" {
		t.Fatalf("Cookie к Orbit = %q, want пусто (куки клиента не уходят в Orbit)", orbit[0].cookie)
	}
}

// TestOrbitUIBoardUnreachable — недоступная доска → 503.
func TestOrbitUIBoardUnreachable(t *testing.T) {
	f := newOrbitFixture(t, nil)
	f.baseURLs["board"] = closedURL(t)
	res := f.get("/api/state", nil)
	if res.status != http.StatusServiceUnavailable {
		t.Fatalf("недоступная доска: %d (%s)", res.status, res.body)
	}
	assertOrbitBody(t, res, `{"detail":"Service Unavailable"}`)
	if res := f.get("/", nil); res.status != http.StatusServiceUnavailable {
		t.Fatalf("GET / при недоступной доске: %d (%s)", res.status, res.body)
	}
	if calls := f.orbitCalls(); len(calls) != 0 {
		t.Fatalf("Orbit вызывался %d раз без проверки владельца", len(calls))
	}
}

// --- Проксирование Orbit ---

// TestOrbitUIStateProxy — GET /api/state → GET ORBIT/api с X-Orbit: 1 (без
// Content-Type, тела и query); ответ апстрима проксируется: статус всегда
// 200, Content-Type с charset для text/*, 404/422/400/409/503/прочие ≥400 —
// форма HTTPException orbit_ui.py; недоступный Orbit → 502.
func TestOrbitUIStateProxy(t *testing.T) {
	f := newOrbitFixture(t, nil)
	res := f.get("/api/state?x=1", nil)
	if res.status != http.StatusOK {
		t.Fatalf("GET /api/state: %d (%s)", res.status, res.body)
	}
	assertOrbitBody(t, res, `{"ok":true}`)
	if got := res.header.Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q", got)
	}
	if calls := f.sessionCalls(); len(calls) != 1 {
		t.Fatalf("вызовов сессии %d, want 1", len(calls))
	}
	calls := f.orbitCalls()
	if len(calls) != 1 {
		t.Fatalf("вызовов Orbit %d, want 1", len(calls))
	}
	call := calls[0]
	if call.method != http.MethodGet || call.path != "/api" {
		t.Fatalf("запрос к Orbit: %s %s, want GET /api", call.method, call.path)
	}
	if call.xOrbit != "1" {
		t.Fatalf("X-Orbit = %q, want 1", call.xOrbit)
	}
	if call.contentType != "" || call.body != "" {
		t.Fatalf("GET к Orbit с телом/типом: %q / %q", call.contentType, call.body)
	}

	relay := []struct {
		name        string
		status      int
		contentType string
		body        string
		extra       map[string]string
		wantStatus  int
		wantType    string
		wantBody    string
	}{
		{"200 json", 200, "application/json", `{"ok":true}`, nil, 200, "application/json", `{"ok":true}`},
		{"200 text/plain", 200, "text/plain", "plain", nil, 200, "text/plain; charset=utf-8", "plain"},
		{"200 text/plain charset", 200, "text/plain; charset=iso-8859-1", "plain", nil, 200, "text/plain; charset=iso-8859-1", "plain"},
		{"200 text/html", 200, "text/html", "<b>x</b>", nil, 200, "text/html; charset=utf-8", "<b>x</b>"},
		{"200 без Content-Type", 200, "", "raw-bytes", nil, 200, "application/json", "raw-bytes"},
		{"200 json charset", 200, "application/json; charset=utf-8", `{"a":1}`, nil, 200, "application/json; charset=utf-8", `{"a":1}`},
		{"200 пустое тело", 200, "application/json", "", nil, 200, "application/json", ""},
		{"204", 204, "", "", nil, 200, "application/json", ""},
		{"302", 302, "text/html", "", map[string]string{"Location": "http://other/"}, 200, "text/html; charset=utf-8", ""},
	}
	for _, tc := range relay {
		t.Run(tc.name, func(t *testing.T) {
			f.onOrbit(orbitRawReply(tc.status, tc.contentType, tc.body, tc.extra))
			res := f.get("/api/state", nil)
			if res.status != tc.wantStatus {
				t.Fatalf("статус %d, want %d (%s)", res.status, tc.wantStatus, res.body)
			}
			if got := res.header.Get("Content-Type"); got != tc.wantType {
				t.Fatalf("Content-Type = %q, want %q", got, tc.wantType)
			}
			assertOrbitBody(t, res, tc.wantBody)
			if got := res.header.Get("Location"); got != "" {
				t.Fatalf("Location проксирован: %q", got)
			}
		})
	}
	f.onOrbit(orbitRawReply(200, "application/json", `{"a":1}`, map[string]string{"X-Foo": "bar"}))
	if got := f.get("/api/state", nil).header.Get("X-Foo"); got != "" {
		t.Fatalf("заголовок апстрима X-Foo проксирован: %q", got)
	}

	errors := []struct {
		name       string
		status     int
		contentTyp string
		body       string
		wantStatus int
		wantBody   string
	}{
		{"400 detail строка", 400, "application/json", `{"detail":"Причина"}`, 400, `{"detail":"Причина"}`},
		{"400 detail число", 400, "application/json", `{"detail":123}`, 400, `{"detail":"Проверьте параметры"}`},
		{"400 detail null", 400, "application/json", `{"detail":null}`, 400, `{"detail":"Проверьте параметры"}`},
		{"400 detail список", 400, "application/json", `{"detail":["a"]}`, 400, `{"detail":"Проверьте параметры"}`},
		{"400 массив", 400, "application/json", `[1]`, 400, `{"detail":"Проверьте параметры"}`},
		{"400 не JSON", 400, "text/plain", "bad", 400, `{"detail":"Проверьте параметры"}`},
		{"400 пустое тело", 400, "", "", 400, `{"detail":"Проверьте параметры"}`},
		{"409 detail пустая строка", 409, "application/json", `{"detail":""}`, 409, `{"detail":""}`},
		{"409 другой ключ", 409, "application/json", `{"x":"y"}`, 409, `{"detail":"Проверьте параметры"}`},
		{"503 detail", 503, "application/json", `{"detail":"нет"}`, 503, `{"detail":"нет"}`},
		{"422", 422, "application/json", `{"detail":"x"}`, 422, `{"detail":"Проверьте формат полей, приоритет и лимит"}`},
		{"404", 404, "application/json", `{"detail":"z"}`, 404, `{"detail":"orbit: not found"}`},
		{"500", 500, "application/json", `{"detail":"boom"}`, 502, `{"detail":"orbit returned an error"}`},
		{"401", 401, "application/json", `x`, 502, `{"detail":"orbit returned an error"}`},
		{"403", 403, "application/json", `x`, 502, `{"detail":"orbit returned an error"}`},
		{"405", 405, "application/json", `x`, 502, `{"detail":"orbit returned an error"}`},
	}
	for _, tc := range errors {
		t.Run("ошибка "+tc.name, func(t *testing.T) {
			f.onOrbit(orbitRawReply(tc.status, tc.contentTyp, tc.body, nil))
			res := f.get("/api/state", nil)
			if res.status != tc.wantStatus {
				t.Fatalf("статус %d, want %d (%s)", res.status, tc.wantStatus, res.body)
			}
			assertOrbitBody(t, res, tc.wantBody)
			if got := res.header.Get("Content-Type"); got != "application/json" {
				t.Fatalf("Content-Type = %q", got)
			}
		})
	}
}

// TestOrbitUIChangeProxy — POST /api/change: тело ≤ 4.2 МБ проксируется в
// ORBIT/api как есть (POST, X-Orbit: 1, Content-Type: application/json,
// даже для пустого тела); > 4.2 МБ → 413 «too large» без вызова Orbit;
// отказ owner (403) раньше проверки размера.
func TestOrbitUIChangeProxy(t *testing.T) {
	f := newOrbitFixture(t, nil)

	res := f.post("/api/change", []byte(`{"enabled":true}`), nil)
	if res.status != http.StatusOK {
		t.Fatalf("POST /api/change: %d (%s)", res.status, res.body)
	}
	assertOrbitBody(t, res, `{"ok":true}`)
	calls := f.orbitCalls()
	if len(calls) != 1 {
		t.Fatalf("вызовов Orbit %d, want 1", len(calls))
	}
	call := calls[0]
	if call.method != http.MethodPost || call.path != "/api" {
		t.Fatalf("запрос к Orbit: %s %s, want POST /api", call.method, call.path)
	}
	if call.xOrbit != "1" || call.contentType != "application/json" {
		t.Fatalf("заголовки к Orbit: X-Orbit=%q Content-Type=%q", call.xOrbit, call.contentType)
	}
	if call.body != `{"enabled":true}` {
		t.Fatalf("тело к Orbit = %q", call.body)
	}

	// Не-JSON тело и чужой Content-Type клиента не мешают: байты как есть.
	f2 := newOrbitFixture(t, nil)
	res = f2.post("/api/change", []byte(`{"a":`), func(r *http.Request) {
		r.Header.Set("Content-Type", "text/plain")
	})
	if res.status != http.StatusOK {
		t.Fatalf("POST /api/change raw: %d (%s)", res.status, res.body)
	}
	call = f2.orbitCalls()[0]
	if call.contentType != "application/json" || call.body != `{"a":` {
		t.Fatalf("raw к Orbit: Content-Type=%q body=%q", call.contentType, call.body)
	}

	// Пустое тело — всё равно Content-Type: application/json (body is not None).
	f3 := newOrbitFixture(t, nil)
	res = f3.post("/api/change", []byte{}, nil)
	if res.status != http.StatusOK {
		t.Fatalf("POST /api/change пустое тело: %d (%s)", res.status, res.body)
	}
	call = f3.orbitCalls()[0]
	if call.method != http.MethodPost || call.path != "/api" || call.body != "" || call.contentType != "application/json" {
		t.Fatalf("пустое тело к Orbit: %+v", call)
	}

	// Ровно 4.2 МБ — проходит; 4.2 МБ + 1 байт — 413 без вызова Orbit.
	f4 := newOrbitFixture(t, nil)
	limit := bytes.Repeat([]byte("x"), 4_200_000)
	res = f4.post("/api/change", limit, nil)
	if res.status != http.StatusOK {
		t.Fatalf("POST /api/change 4.2 МБ: %d (%s)", res.status, res.body)
	}
	calls = f4.orbitCalls()
	if len(calls) != 1 || len(calls[0].body) != 4_200_000 {
		t.Fatalf("4.2 МБ: вызовов Orbit %d, длина тела %d", len(calls), len(calls[0].body))
	}
	if calls[0].body != string(limit) {
		t.Fatal("тело 4.2 МБ дошло до Orbit с искажением")
	}

	f5 := newOrbitFixture(t, nil)
	over := bytes.Repeat([]byte("x"), 4_200_001)
	res = f5.post("/api/change", over, nil)
	if res.status != http.StatusRequestEntityTooLarge {
		t.Fatalf("POST /api/change > 4.2 МБ: %d (%s)", res.status, res.body)
	}
	assertOrbitBody(t, res, `{"detail":"too large"}`)
	if got := res.header.Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type 413 = %q", got)
	}
	if len(f5.orbitCalls()) != 0 {
		t.Fatal("тело > 4.2 МБ не должно уходить в Orbit")
	}

	f6 := newOrbitFixture(t, nil)
	res = f6.post("/api/change", over, dropOrigin)
	if res.status != http.StatusForbidden {
		t.Fatalf("POST /api/change > 4.2 МБ без Origin: %d (%s)", res.status, res.body)
	}
	assertOrbitBody(t, res, `{"detail":"Forbidden"}`)
	if len(f6.orbitCalls()) != 0 || len(f6.sessionCalls()) != 0 {
		t.Fatal("отказ по Origin должен быть раньше чтения тела и вызова апстримов")
	}

	// Ошибки Orbit на /api/change — та же форма, что у /api/state.
	f7 := newOrbitFixture(t, nil)
	f7.onOrbit(orbitRawReply(http.StatusConflict, "application/json", `{"detail":"Проверьте пользователя"}`, nil))
	res = f7.post("/api/change", []byte(`{}`), nil)
	if res.status != http.StatusConflict {
		t.Fatalf("POST /api/change 409: %d (%s)", res.status, res.body)
	}
	assertOrbitBody(t, res, `{"detail":"Проверьте пользователя"}`)

	// Недоступный Orbit → 502 «orbit unreachable» и на POST.
	f8 := newOrbitFixture(t, nil)
	f8.baseURLs["orbit"] = closedURL(t)
	res = f8.post("/api/change", []byte(`{}`), nil)
	if res.status != http.StatusBadGateway {
		t.Fatalf("POST /api/change при недоступном Orbit: %d (%s)", res.status, res.body)
	}
	assertOrbitBody(t, res, `{"detail":"orbit unreachable"}`)
}

// TestOrbitUIQRProxy — GET /api/qr/{uid}: uid разбирается как path-параметр
// int (pydantic v2 lax: пробелы, знак, '_' между цифрами, «1.0» → 1,
// произвольная длина) и уходит в Orbit канонической записью; невалидный uid —
// 422 int_parsing формой FastAPI (после проверки владельца).
func TestOrbitUIQRProxy(t *testing.T) {
	f := newOrbitFixture(t, nil)
	valid := []struct {
		target string
		path   string
	}{
		{"/api/qr/5", "/api/qr/5"},
		{"/api/qr/007", "/api/qr/7"},
		{"/api/qr/+7", "/api/qr/7"},
		{"/api/qr/%2B7", "/api/qr/7"},
		{"/api/qr/-3", "/api/qr/-3"},
		{"/api/qr/%2D5", "/api/qr/-5"},
		{"/api/qr/1_0", "/api/qr/10"},
		{"/api/qr/1_2_3", "/api/qr/123"},
		{"/api/qr/0_0", "/api/qr/0"},
		{"/api/qr/1.0", "/api/qr/1"},
		{"/api/qr/999999999999999999999999999999", "/api/qr/999999999999999999999999999999"},
		{"/api/qr/%205%20", "/api/qr/5"},
	}
	for _, tc := range valid {
		before := len(f.orbitCalls())
		res := f.get(tc.target, nil)
		if res.status != http.StatusOK {
			t.Fatalf("GET %s: %d (%s)", tc.target, res.status, res.body)
		}
		assertOrbitBody(t, res, `{"ok":true}`)
		calls := f.orbitCalls()[before:]
		if len(calls) != 1 {
			t.Fatalf("GET %s: вызовов Orbit %d, want 1", tc.target, len(calls))
		}
		call := calls[0]
		if call.method != http.MethodGet || call.path != tc.path {
			t.Fatalf("GET %s: запрос к Orbit %s %s, want GET %s", tc.target, call.method, call.path, tc.path)
		}
		if call.xOrbit != "1" || call.contentType != "" || call.body != "" {
			t.Fatalf("GET %s: заголовки/тело к Orbit: %+v", tc.target, call)
		}
	}

	invalid := []struct {
		target string
		input  string
	}{
		{"/api/qr/abc", "abc"},
		{"/api/qr/1.5", "1.5"},
		{"/api/qr/0x10", "0x10"},
		{"/api/qr/1e3", "1e3"},
		{"/api/qr/5.", "5."},
		{"/api/qr/1.0_0", "1.0_0"},
		{"/api/qr/1__0", "1__0"},
		{"/api/qr/_1", "_1"},
		{"/api/qr/1_", "1_"},
		{"/api/qr/1%202", "1 2"},
		{"/api/qr/-", "-"},
		{"/api/qr/+", "+"},
		{"/api/qr/%D9%A5", "٥"},
		{"/api/qr/%20", " "},
		{"/api/qr/abc%20", "abc "},
	}
	for _, tc := range invalid {
		before := len(f.orbitCalls())
		res := f.get(tc.target, nil)
		if res.status != http.StatusUnprocessableEntity {
			t.Fatalf("GET %s: %d (%s)", tc.target, res.status, res.body)
		}
		if got := res.header.Get("Content-Type"); got != "application/json" {
			t.Fatalf("GET %s: Content-Type = %q", tc.target, got)
		}
		encoded, err := json.Marshal(tc.input)
		if err != nil {
			t.Fatalf("marshal %q: %v", tc.input, err)
		}
		want := `{"detail":[{"type":"int_parsing","loc":["path","uid"],` +
			`"msg":"Input should be a valid integer, unable to parse string as an integer",` +
			`"input":` + string(encoded) + `}]}`
		assertOrbitBody(t, res, want)
		if len(f.orbitCalls()) != before {
			t.Fatalf("GET %s: Orbit не должен вызываться при невалидном uid", tc.target)
		}
	}

	// Проверка владельца раньше валидации uid.
	res := f.get("/api/qr/abc", dropCookie)
	if res.status != http.StatusUnauthorized {
		t.Fatalf("GET /api/qr/abc без куки: %d (%s)", res.status, res.body)
	}
	assertOrbitBody(t, res, `{"detail":"Unauthorized"}`)
}

// TestOrbitUIOrbitURL — адрес Orbit: ORBIT_URL из env (хвостовые «/»
// срезаются), прод-дефолт http://172.30.0.1:8765, BaseURLs["orbit"] важнее env.
func TestOrbitUIOrbitURL(t *testing.T) {
	web := fstest.MapFS{
		"web/orbit.html": &fstest.MapFile{Data: []byte(orbitHTMLFixture)},
		"web/orbit.js":   &fstest.MapFile{Data: []byte(orbitJSFixture)},
	}
	cases := []struct {
		name     string
		env      map[string]string
		baseURLs map[string]string
		want     string
	}{
		{"по умолчанию", map[string]string{}, nil, "http://172.30.0.1:8765"},
		{"ORBIT_URL из env", map[string]string{"ORBIT_URL": "http://orbit.local:8765/"}, nil, "http://orbit.local:8765"},
		{"ORBIT_URL с хвостом", map[string]string{"ORBIT_URL": "http://orbit.local:8765///"}, nil, "http://orbit.local:8765"},
		{"BaseURLs важнее env", map[string]string{"ORBIT_URL": "http://orbit.local:8765"}, map[string]string{"orbit": "http://127.0.0.1:9/"}, "http://127.0.0.1:9"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handler, err := NewOrbitUI(Config{
				Env:      func(key string) string { return tc.env[key] },
				Web:      web,
				BaseURLs: tc.baseURLs,
			})
			if err != nil {
				t.Fatalf("NewOrbitUI: %v", err)
			}
			if got := handler.(*orbitUI).orbitBase(); got != tc.want {
				t.Fatalf("orbitBase() = %q, want %q", got, tc.want)
			}
		})
	}

	// ORBIT_URL из env реально используется для проксирования.
	f := newOrbitFixture(t, nil)
	delete(f.baseURLs, "orbit")
	f.baseURLs["board"] = f.boardURL
	f.env["ORBIT_URL"] = f.orbitURL
	if res := f.get("/api/state", nil); res.status != http.StatusOK {
		t.Fatalf("GET /api/state по ORBIT_URL: %d (%s)", res.status, res.body)
	}
}

// TestOrbitUINewOrbitUIErrors — NewOrbitUI требует Config.Web и оба файла
// статики orbit-ui (web/orbit.html, web/orbit.js).
func TestOrbitUINewOrbitUIErrors(t *testing.T) {
	if _, err := NewOrbitUI(Config{}); err == nil {
		t.Fatal("NewOrbitUI без Config.Web должен вернуть ошибку")
	}
	noJS := fstest.MapFS{"web/orbit.html": &fstest.MapFile{Data: []byte(orbitHTMLFixture)}}
	if _, err := NewOrbitUI(Config{Web: noJS}); err == nil {
		t.Fatal("NewOrbitUI без web/orbit.js должен вернуть ошибку")
	}
	noHTML := fstest.MapFS{"web/orbit.js": &fstest.MapFile{Data: []byte(orbitJSFixture)}}
	if _, err := NewOrbitUI(Config{Web: noHTML}); err == nil {
		t.Fatal("NewOrbitUI без web/orbit.html должен вернуть ошибку")
	}
}
