package hub

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Faton6/home-lab/internal/jsonx"
)

const (
	serverFirstJSON = `{"title":"Первый пост","check":"Проверка","next":"Далее","tg":"Текст для телеграма","x":"Text for X","li":"Text for LinkedIn","source":"https://example.test/a"}`
	testPassword    = "test-only-password-1234"
	indexHTML       = "<!doctype html><title>Studio</title>"
)

// serverTestWeb — статика hub для тестов HTTP-слоя (first.json, brief.md и web/).
func serverTestWeb() fstest.MapFS {
	return fstest.MapFS{
		"first.json":          &fstest.MapFile{Data: []byte(serverFirstJSON)},
		"brief.md":            &fstest.MapFile{Data: []byte("# Бриф\n")},
		"web/index.html":      &fstest.MapFile{Data: []byte(indexHTML)},
		"web/ui.js":           &fstest.MapFile{Data: []byte("console.log('ui')")},
		"web/ui.css":          &fstest.MapFile{Data: []byte("body{color:#000}")},
		"web/icon.svg":        &fstest.MapFile{Data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`)},
		"web/app.webmanifest": &fstest.MapFile{Data: []byte(`{"name":"Studio"}`)},
	}
}

type serverFixture struct {
	app *App
	h   http.Handler
	env map[string]string
	now *time.Time
	dir string
}

func newServerFixture(t *testing.T, env map[string]string, opts ...func(*Config)) *serverFixture {
	t.Helper()
	if env == nil {
		env = map[string]string{}
	}
	clock := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	f := &serverFixture{env: env, now: &clock}
	f.dir = t.TempDir()
	cfg := Config{
		DataDir: f.dir,
		Web:     serverTestWeb(),
		Env:     func(key string) string { return env[key] },
		Now:     func() time.Time { return *f.now },
	}
	for _, opt := range opts {
		opt(&cfg)
	}
	app, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	f.app = app
	f.h = app.Handler()
	t.Cleanup(func() {
		if err := app.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return f
}

func withBaseURLs(base map[string]string) func(*Config) {
	return func(cfg *Config) { cfg.BaseURLs = base }
}

func authEnv() map[string]string {
	return map[string]string{"HUB_PASSWORD": testPassword, "LIVE": "0"}
}

// opaqueBody — тело, для которого httptest.NewRequest не выставляет
// Content-Length (как chunked-запрос).
type opaqueBody struct{ r io.Reader }

func (o opaqueBody) Read(p []byte) (int, error) { return o.r.Read(p) }

func (f *serverFixture) do(t *testing.T, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	return rec
}

func (f *serverFixture) get(t *testing.T, target string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return f.do(t, req)
}

// postRaw отправляет POST с X-Home: 1 и Content-Type: application/json;
// пустое значение в headers удаляет соответствующий заголовок.
func (f *serverFixture) postRaw(t *testing.T, target string, data []byte, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(data))
	req.Header.Set("X-Home", "1")
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		if v == "" {
			req.Header.Del(k)
			continue
		}
		req.Header.Set(k, v)
	}
	return f.do(t, req)
}

func (f *serverFixture) post(t *testing.T, target string, body any, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	data, err := jsonx.Marshal(body)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	return f.postRaw(t, target, data, headers)
}

// postChunked — POST без Content-Length (Transfer-Encoding: chunked).
func (f *serverFixture) postChunked(t *testing.T, target string, data []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, target, opaqueBody{bytes.NewReader(data)})
	req.TransferEncoding = []string{"chunked"}
	req.Header.Set("X-Home", "1")
	req.Header.Set("Content-Type", "application/json")
	if req.ContentLength != -1 {
		t.Fatalf("ожидался Content-Length -1, получено %d", req.ContentLength)
	}
	return f.do(t, req)
}

func (f *serverFixture) login(t *testing.T, password string) string {
	t.Helper()
	rec := f.post(t, "/login", map[string]any{"password": password}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /login: код %d, тело %q", rec.Code, rec.Body.String())
	}
	return strings.Split(rec.Header().Get("Set-Cookie"), ";")[0]
}

func (f *serverFixture) addSession(sid string, ttl time.Duration) {
	f.app.srv.mu.Lock()
	f.app.srv.sessions[sid] = f.app.nowSec() + ttl.Seconds()
	f.app.srv.mu.Unlock()
}

func (f *serverFixture) getState(t *testing.T, cookie, query string) map[string]any {
	t.Helper()
	target := "/state"
	if query != "" {
		target += "?" + query
	}
	headers := map[string]string{}
	if cookie != "" {
		headers["Cookie"] = cookie
	}
	rec := f.get(t, target, headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: код %d, тело %q", target, rec.Code, rec.Body.String())
	}
	return decodeBody(t, rec)
}

func decodeBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	value, err := decodeJSON(rec.Body.Bytes())
	if err != nil {
		t.Fatalf("тело не JSON: %v (%q)", err, rec.Body.String())
	}
	object, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("тело не объект: %T (%q)", value, rec.Body.String())
	}
	return object
}

func numInt(t *testing.T, v any) int64 {
	t.Helper()
	n, ok := v.(json.Number)
	if !ok {
		t.Fatalf("ожидалось число, получено %T (%v)", v, v)
	}
	i, err := n.Int64()
	if err != nil {
		t.Fatalf("число %q не целое: %v", n, err)
	}
	return i
}

func insertPost(t *testing.T, app *App, kind, state string, rev int64, data string) int64 {
	t.Helper()
	var id int64
	err := app.store.writeTx(context.Background(), func(conn *sql.Conn) error {
		res, err := conn.ExecContext(context.Background(),
			"insert into posts(kind,state,rev,data,targets) values(?,?,?,?,'{}')", kind, state, rev, data)
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	})
	if err != nil {
		t.Fatalf("insert post: %v", err)
	}
	return id
}

func execSQL(t *testing.T, app *App, query string, args ...any) {
	t.Helper()
	err := app.store.writeTx(context.Background(), func(conn *sql.Conn) error {
		_, err := conn.ExecContext(context.Background(), query, args...)
		return err
	})
	if err != nil {
		t.Fatalf("exec %q: %v", query, err)
	}
}

func TestAuth(t *testing.T) {
	f := newServerFixture(t, authEnv())
	if rec := f.get(t, "/state", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("GET /state без сессии: код %d, ожидался 401", rec.Code)
	}
	sid := f.login(t, testPassword)
	if !strings.HasPrefix(sid, "hub=") {
		t.Fatalf("Set-Cookie = %q, ожидалась кука hub=…", sid)
	}
	if rec := f.get(t, "/state", map[string]string{"Cookie": sid}); rec.Code != http.StatusOK {
		t.Fatalf("GET /state с сессией: код %d, ожидался 200", rec.Code)
	}
	body := map[string]any{"id": 1, "rev": 1, "action": "approve"}
	if rec := f.post(t, "/action", body, map[string]string{"Cookie": sid, "X-Home": ""}); rec.Code != http.StatusForbidden {
		t.Fatalf("POST /action без X-Home: код %d, ожидался 403", rec.Code)
	}
	if rec := f.post(t, "/logout", map[string]any{"ok": true}, map[string]string{"Cookie": sid}); rec.Code != http.StatusOK {
		t.Fatalf("POST /logout: код %d, ожидался 200", rec.Code)
	}
	if rec := f.get(t, "/state", map[string]string{"Cookie": sid}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("GET /state после logout: код %d, ожидался 401", rec.Code)
	}
}

func TestLoginCookieAttributesAndExpiry(t *testing.T) {
	f := newServerFixture(t, map[string]string{"HUB_PASSWORD": testPassword, "PUBLIC_URL": "https://studio.example"})
	rec := f.post(t, "/login", map[string]any{"password": testPassword}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /login: код %d", rec.Code)
	}
	cookie := rec.Header().Get("Set-Cookie")
	for _, part := range []string{"Path=/", "HttpOnly", "SameSite=Strict", "Max-Age=43200", "; Secure"} {
		if !strings.Contains(cookie, part) {
			t.Errorf("Set-Cookie = %q, нет %q", cookie, part)
		}
	}
	// без https-origin флаг Secure не ставится
	f2 := newServerFixture(t, authEnv())
	rec2 := f2.post(t, "/login", map[string]any{"password": testPassword}, nil)
	if strings.Contains(rec2.Header().Get("Set-Cookie"), "Secure") {
		t.Errorf("без PUBLIC_URL Set-Cookie = %q, не должно быть Secure", rec2.Header().Get("Set-Cookie"))
	}
	// просроченная сессия не принимается; на границе exp == now — ещё жива
	f.addSession("expired", -time.Second)
	if got := f.get(t, "/state", map[string]string{"Cookie": "hub=expired"}).Code; got != http.StatusUnauthorized {
		t.Errorf("просроченная сессия: код %d, ожидался 401", got)
	}
	f.addSession("edge", 0)
	if got := f.get(t, "/state", map[string]string{"Cookie": "hub=edge"}).Code; got != http.StatusOK {
		t.Errorf("сессия с exp == now: код %d, ожидался 200", got)
	}
	// /login чистит истёкшие сессии
	f.addSession("stale", -time.Hour)
	f.login(t, testPassword)
	f.app.srv.mu.Lock()
	_, staleAlive := f.app.srv.sessions["stale"]
	f.app.srv.mu.Unlock()
	if staleAlive {
		t.Errorf("после /login истёкшая сессия осталась в sessions")
	}
}

func TestServiceToken(t *testing.T) {
	f := newServerFixture(t, authEnv())
	token := strings.Repeat("s", 64)
	f.env["STUDIO_SERVICE_TOKEN"] = token
	auth := map[string]string{"Authorization": "Bearer " + token}
	if rec := f.get(t, "/state", auth); rec.Code != http.StatusOK {
		t.Fatalf("GET /state с сервис-токеном: код %d, ожидался 200", rec.Code)
	}
	if rec := f.get(t, "/state", map[string]string{"Authorization": "Bearer " + strings.Repeat("x", 64)}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("GET /state с чужим токеном: код %d, ожидался 401", rec.Code)
	}
	if rec := f.get(t, "/state", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("GET /state без токена: код %d, ожидался 401", rec.Code)
	}
	// Короткий (<32) STUDIO_SERVICE_TOKEN не принимается
	f.env["STUDIO_SERVICE_TOKEN"] = strings.Repeat("s", 31)
	if rec := f.get(t, "/state", map[string]string{"Authorization": "Bearer " + strings.Repeat("s", 31)}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("GET /state с токеном длиной 31: код %d, ожидался 401", rec.Code)
	}
	f.env["STUDIO_SERVICE_TOKEN"] = token
	approve := map[string]any{"action": "approve", "id": 1, "rev": 1, "copy": map[string]any{}, "targets": []string{"tg"}}
	if rec := f.post(t, "/action", approve, auth); rec.Code != http.StatusForbidden {
		t.Fatalf("POST /action approve с токеном: код %d, ожидался 403", rec.Code)
	}
	if rec := f.post(t, "/connections", map[string]any{"action": "token", "password": "wrong", "values": map[string]any{}}, auth); rec.Code != http.StatusForbidden {
		t.Fatalf("POST /connections с токеном: код %d, ожидался 403", rec.Code)
	}
	if rec := f.post(t, "/study", map[string]any{"op": "demo"}, auth); rec.Code != http.StatusForbidden {
		t.Fatalf("POST /study demo с токеном: код %d, ожидался 403", rec.Code)
	}
	if rec := f.get(t, "/export/1", auth); rec.Code != http.StatusForbidden {
		t.Fatalf("GET /export/1 с токеном: код %d, ожидался 403", rec.Code)
	}
	if rec := f.get(t, "/connections", auth); rec.Code != http.StatusForbidden {
		t.Fatalf("GET /connections с токеном: код %d, ожидался 403", rec.Code)
	}
	// POST /action {action: save} проходит service_allowed и исполняется → 200;
	// POST /study {op: catalog} проходит service_allowed (маршрут — Task 10).
	save := approveBody(exampleData(t, f), 1, 1)
	save["action"] = "save"
	if rec := f.post(t, "/action", save, auth); rec.Code != http.StatusOK {
		t.Fatalf("POST /action save с токеном: код %d, тело %q", rec.Code, rec.Body.String())
	}
	if rec := f.post(t, "/study", map[string]any{"op": "catalog"}, auth); rec.Code == http.StatusForbidden {
		t.Fatalf("POST /study catalog с токеном: неожиданный 403")
	}
}

func TestStaticBeforeAuth(t *testing.T) {
	f := newServerFixture(t, map[string]string{}) // без HUB_PASSWORD
	cases := []struct{ path, mime, body string }{
		{"/", "text/html; charset=utf-8", indexHTML},
		{"/index.html", "text/html; charset=utf-8", indexHTML},
		{"/ui.js", "application/javascript", "console.log('ui')"},
		{"/ui.css", "text/css", "body{color:#000}"},
		{"/icon.svg", "image/svg+xml", `<svg xmlns="http://www.w3.org/2000/svg"/>`},
		{"/app.webmanifest", "application/manifest+json", `{"name":"Studio"}`},
	}
	for _, tc := range cases {
		rec := f.get(t, tc.path, nil)
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s: код %d, ожидался 200", tc.path, rec.Code)
			continue
		}
		if got := rec.Header().Get("Content-Type"); got != tc.mime {
			t.Errorf("GET %s: Content-Type = %q, ожидался %q", tc.path, got, tc.mime)
		}
		if got := rec.Body.String(); got != tc.body {
			t.Errorf("GET %s: тело = %q, ожидалось %q", tc.path, got, tc.body)
		}
	}
	// отсутствующий статический файл → 404 (FileNotFoundError до проверки пароля)
	if rec := f.get(t, "/sw.js", nil); rec.Code != http.StatusNotFound {
		t.Errorf("GET /sw.js: код %d, ожидался 404", rec.Code)
	}
	// HEAD: Content-Length как у GET, тело пустое
	head := f.do(t, httptest.NewRequest(http.MethodHead, "/", nil))
	if head.Code != http.StatusOK || head.Body.Len() != 0 {
		t.Errorf("HEAD /: код %d, тело %q", head.Code, head.Body.String())
	}
	if got := head.Header().Get("Content-Length"); got != strconv.Itoa(len(indexHTML)) {
		t.Errorf("HEAD / Content-Length = %q, ожидался %d", got, len(indexHTML))
	}
	if got := head.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Errorf("HEAD / Content-Type = %q", got)
	}
	// без пароля остальные маршруты → 503
	if rec := f.get(t, "/state", nil); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("GET /state без HUB_PASSWORD: код %d, ожидался 503", rec.Code)
	}
	if rec := f.get(t, "/connections", nil); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("GET /connections без HUB_PASSWORD: код %d, ожидался 503", rec.Code)
	}
	if rec := f.get(t, "/entry", nil); rec.Code != http.StatusOK {
		t.Errorf("GET /entry без HUB_PASSWORD: код %d, ожидался 200", rec.Code)
	}
	// короткий пароль (<16) → 503, статика по-прежнему доступна
	f.env["HUB_PASSWORD"] = "short"
	if rec := f.get(t, "/state", nil); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("GET /state с коротким HUB_PASSWORD: код %d, ожидался 503", rec.Code)
	}
	if rec := f.get(t, "/ui.js", nil); rec.Code != http.StatusOK {
		t.Errorf("GET /ui.js с коротким паролем: код %d, ожидался 200", rec.Code)
	}
}

func TestHealthAndMethods(t *testing.T) {
	f := newServerFixture(t, map[string]string{})
	// /health — без пароля и без POST-заголовков, любым методом
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodHead} {
		req := httptest.NewRequest(method, "/health", nil)
		rec := f.do(t, req)
		if rec.Code != http.StatusOK {
			t.Errorf("%s /health: код %d, ожидался 200", method, rec.Code)
		}
		if method == http.MethodHead {
			if rec.Body.Len() != 0 {
				t.Errorf("HEAD /health: тело = %q, ожидалось пустое", rec.Body.String())
			}
			if cl := rec.Header().Get("Content-Length"); cl != "11" {
				t.Errorf("HEAD /health Content-Length = %q, ожидалось 11", cl)
			}
			continue
		}
		body := decodeBody(t, rec)
		if ok, _ := body["ok"].(bool); !ok || len(body) != 1 {
			t.Errorf("%s /health тело = %v, ожидалось {\"ok\":true}", method, body)
		}
	}
	// Методы вне GET/POST/HEAD → 405
	for _, method := range []string{http.MethodPut, http.MethodDelete, http.MethodPatch, http.MethodOptions} {
		req := httptest.NewRequest(method, "/state", nil)
		if rec := f.do(t, req); rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s /state: код %d, ожидался 405", method, rec.Code)
		}
	}
}

func TestEntryOrigin(t *testing.T) {
	cases := []struct{ publicURL, want string }{
		{"https://studio.example", "https://studio.example"},
		{"https://Studio.Example:443/", "https://studio.example"},
		{"https://user:***@studio.example", ""},
		{"http://192.168.1.100:8787", ""},
		{"", ""},
	}
	for _, tc := range cases {
		env := map[string]string{}
		if tc.publicURL != "" {
			env["PUBLIC_URL"] = tc.publicURL
		}
		f := newServerFixture(t, env)
		rec := f.get(t, "/entry", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("/entry (%q): код %d", tc.publicURL, rec.Code)
		}
		body := decodeBody(t, rec)
		if got, _ := body["origin"].(string); got != tc.want {
			t.Errorf("/entry при PUBLIC_URL=%q: origin = %q, ожидалось %q", tc.publicURL, got, tc.want)
		}
	}
}

func TestPostChecks(t *testing.T) {
	f := newServerFixture(t, authEnv())
	if rec := f.post(t, "/login", map[string]any{"password": testPassword}, nil); rec.Code != http.StatusOK {
		t.Fatalf("POST /login: код %d", rec.Code)
	}
	// Без X-Home / с неверным Content-Type → 403
	if rec := f.post(t, "/login", map[string]any{"password": testPassword}, map[string]string{"X-Home": ""}); rec.Code != http.StatusForbidden {
		t.Errorf("без X-Home: код %d, ожидался 403", rec.Code)
	}
	if rec := f.post(t, "/login", map[string]any{"password": testPassword}, map[string]string{"X-Home": "0"}); rec.Code != http.StatusForbidden {
		t.Errorf("X-Home: 0: код %d, ожидался 403", rec.Code)
	}
	for _, ct := range []string{"", "text/plain", "application/json; charset=utf-8"} {
		if rec := f.post(t, "/login", map[string]any{"password": testPassword}, map[string]string{"Content-Type": ct}); rec.Code != http.StatusForbidden {
			t.Errorf("Content-Type %q: код %d, ожидался 403", ct, rec.Code)
		}
	}
	// Chunked POST без Content-Length → 400 (Review Focus 1)
	if rec := f.postChunked(t, "/login", []byte(`{"password": "`+testPassword+`"}`)); rec.Code != http.StatusBadRequest {
		t.Errorf("chunked POST /login: код %d, ожидался 400", rec.Code)
	}
	if rec := f.postChunked(t, "/pair", []byte(`{"code": "x"}`)); rec.Code != http.StatusBadRequest {
		t.Errorf("chunked POST /pair: код %d, ожидался 400", rec.Code)
	}
	// POST без тела (Content-Length 0) → 400
	req := httptest.NewRequest(http.MethodPost, "/login", nil)
	req.Header.Set("X-Home", "1")
	req.Header.Set("Content-Type", "application/json")
	if rec := f.do(t, req); rec.Code != http.StatusBadRequest {
		t.Errorf("POST /login без тела: код %d, ожидался 400", rec.Code)
	}
	// Битый JSON / не объект / без password → 400
	if rec := f.postRaw(t, "/login", []byte("{bad"), nil); rec.Code != http.StatusBadRequest {
		t.Errorf("битый JSON: код %d, ожидался 400", rec.Code)
	}
	if rec := f.post(t, "/login", []any{"x"}, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("JSON-массив: код %d, ожидался 400", rec.Code)
	}
	if rec := f.post(t, "/login", map[string]any{}, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("без password: код %d, ожидался 400", rec.Code)
	}
	if rec := f.post(t, "/login", map[string]any{"password": []string{"x"}}, nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("password-массив: код %d, ожидался 401", rec.Code)
	}
	// Граница лимита тела: < 100000 проходит, >= 100000 → 400
	base := `{"password": "` + testPassword + `"}`
	okBody := []byte(base + strings.Repeat(" ", 99999-len(base)))
	if len(okBody) != 99999 {
		t.Fatalf("len(okBody) = %d", len(okBody))
	}
	if rec := f.postRaw(t, "/login", okBody, nil); rec.Code != http.StatusOK {
		t.Errorf("тело 99999 байт: код %d, ожидался 200", rec.Code)
	}
	bigBody := []byte(base + strings.Repeat(" ", 100000-len(base)))
	if rec := f.postRaw(t, "/login", bigBody, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("тело 100000 байт: код %d, ожидался 400", rec.Code)
	}
	// /study и /agent/study — лимит 950000
	small := `{"op":"catalog"}`
	studyBody := []byte(small + strings.Repeat(" ", 100000-len(small)))
	if rec := f.postRaw(t, "/study", studyBody, nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("/study тело 100000 байт: код %d, ожидался 401 (лимит 950000)", rec.Code)
	}
	hugeBody := []byte(small + strings.Repeat(" ", 950000-len(small)))
	if rec := f.postRaw(t, "/study", hugeBody, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("/study тело 950000 байт: код %d, ожидался 400", rec.Code)
	}
	// /agent/study без токена агента: размер проходит (лимит 950000), но
	// pairing-проверка (connectors.paired) даёт 403 — как в Python.
	if rec := f.postRaw(t, "/agent/study", studyBody, nil); rec.Code != http.StatusForbidden {
		t.Errorf("/agent/study тело 100000 байт: код %d, ожидался 403 (лимит 950000, pairing)", rec.Code)
	}
	if rec := f.postRaw(t, "/agent/study", hugeBody, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("/agent/study тело 950000 байт: код %d, ожидался 400", rec.Code)
	}
}

func TestSecurityHeaders(t *testing.T) {
	f := newServerFixture(t, authEnv())
	recs := []*httptest.ResponseRecorder{
		f.get(t, "/health", nil),
		f.get(t, "/state", nil),
		f.get(t, "/ui.css", nil),
		f.get(t, "/sw.js", nil),
		f.postRaw(t, "/login", []byte("{"), nil),
	}
	want := map[string]string{
		"X-Content-Type-Options":  "nosniff",
		"Referrer-Policy":         "no-referrer",
		"Cache-Control":           "private, no-store",
		"Content-Security-Policy": "default-src 'self'; frame-ancestors 'none'; object-src 'none'; base-uri 'none'; form-action 'self'",
	}
	for i, rec := range recs {
		for key, value := range want {
			if got := rec.Header().Get(key); got != value {
				t.Errorf("ответ #%d (код %d): %s = %q, ожидалось %q", i, rec.Code, key, got, value)
			}
		}
	}
}

func TestConnectionsAuth(t *testing.T) {
	env := map[string]string{"PUBLIC_URL": "https://studio.example", "HUB_PASSWORD": strings.Repeat("a", 20)}
	f := newServerFixture(t, env)
	f.addSession("test", 500*time.Second)
	cookie := "hub=test"
	origin := "https://studio.example"
	connPost := func(body map[string]any, origin, cookie string) *httptest.ResponseRecorder {
		headers := map[string]string{}
		if origin != "" {
			headers["Origin"] = origin
		}
		if cookie != "" {
			headers["Cookie"] = cookie
		}
		return f.post(t, "/connections", body, headers)
	}
	req := map[string]any{"password": strings.Repeat("a", 20), "values": map[string]any{"DEEPSEEK_API_KEY": "private"}}
	if rec := connPost(req, origin, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("POST /connections без сессии: код %d, ожидался 401", rec.Code)
	}
	if rec := connPost(req, "https://other.example", cookie); rec.Code != http.StatusForbidden {
		t.Fatalf("POST /connections с чужим Origin: код %d, ожидался 403", rec.Code)
	}
	bad := map[string]any{"password": "bad", "values": map[string]any{"DEEPSEEK_API_KEY": "private"}}
	if rec := connPost(bad, origin, cookie); rec.Code != http.StatusUnauthorized {
		t.Fatalf("POST /connections с неверным паролем: код %d, ожидался 401", rec.Code)
	}
	file := filepath.Join(f.dir, "connections.json")
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("connections.json не должен существовать после неудачных попыток (err=%v)", err)
	}
	rec := connPost(req, origin, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /connections saveKeys: код %d, тело %q", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "private") {
		t.Errorf("ответ содержит секрет: %q", rec.Body.String())
	}
	body := decodeBody(t, rec)
	if ok, _ := body["ok"].(bool); !ok || len(body) != 1 {
		t.Errorf("ответ = %v, ожидалось {\"ok\":true}", body)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatalf("connections.json: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("права connections.json = %o, ожидались 600", perm)
	}
	if got := f.app.env("DEEPSEEK_API_KEY"); got != "private" {
		t.Errorf("env DEEPSEEK_API_KEY = %q, ожидалось private", got)
	}
	reset := map[string]any{"password": strings.Repeat("a", 20), "action": "resetKeys", "values": map[string]any{"DEEPSEEK_API_KEY": nil}}
	if rec := connPost(reset, origin, cookie); rec.Code != http.StatusOK {
		t.Fatalf("POST /connections resetKeys: код %d", rec.Code)
	}
	if got := f.app.env("DEEPSEEK_API_KEY"); got != "" {
		t.Errorf("после resetKeys env DEEPSEEK_API_KEY = %q, ожидалось пусто", got)
	}
}

func TestConnectionsWithoutOrigin(t *testing.T) {
	env := map[string]string{"PUBLIC_URL": "https://studio.example", "HUB_PASSWORD": strings.Repeat("a", 20)}
	f := newServerFixture(t, env)
	f.addSession("test", 500*time.Second)
	post := func(origin string) *httptest.ResponseRecorder {
		body := map[string]any{"password": strings.Repeat("a", 20), "values": map[string]any{"SCOPE": "bogus"}}
		headers := map[string]string{"Cookie": "hub=test"}
		if origin != "" {
			headers["Origin"] = origin
		}
		return f.post(t, "/connections", body, headers)
	}
	// KeenDNS-прокси вырезает Origin: без него запрос с верным паролем проходит
	// (невалидное значение → 422, а не 403), с чужим Origin — по-прежнему 403.
	if rec := post(""); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("POST /connections без Origin: код %d, ожидался 422", rec.Code)
	}
	if rec := post("http://192.168.1.100:8787"); rec.Code != http.StatusForbidden {
		t.Fatalf("POST /connections с чужим Origin: код %d, ожидался 403", rec.Code)
	}
	// Без https PUBLIC_URL (origin пуст) — 403 даже без Origin
	f2 := newServerFixture(t, map[string]string{"HUB_PASSWORD": strings.Repeat("a", 20)})
	f2.addSession("test", 500*time.Second)
	body := map[string]any{"password": strings.Repeat("a", 20), "values": map[string]any{"SCOPE": "bogus"}}
	if rec := f2.post(t, "/connections", body, map[string]string{"Cookie": "hub=test"}); rec.Code != http.StatusForbidden {
		t.Fatalf("POST /connections без PUBLIC_URL: код %d, ожидался 403", rec.Code)
	}
}

func TestBounds(t *testing.T) {
	env := map[string]string{"PUBLIC_URL": "https://studio.example", "HUB_PASSWORD": strings.Repeat("a", 20)}
	f := newServerFixture(t, env)
	f.addSession("test", 500*time.Second)
	post := func(values map[string]any) *httptest.ResponseRecorder {
		body := map[string]any{"password": strings.Repeat("a", 20), "values": values}
		return f.post(t, "/connections", body, map[string]string{"Cookie": "hub=test", "Origin": "https://studio.example"})
	}
	cases := []struct {
		values map[string]any
		field  string
	}{
		{map[string]any{"LIVE": "1"}, ""},
		{map[string]any{"HERMES_URL": "https://other.example"}, ""},
		{map[string]any{"ALERT_OWNER": "-1"}, "ALERT_OWNER"},
		{map[string]any{"ALERT_OWNER": "7"}, "ALERT_OWNER"},
		{map[string]any{"ALERT_BOT": "token/other", "ALERT_OWNER": "7"}, "ALERT_BOT"},
		{map[string]any{"SCOPE": "bogus"}, "SCOPE"},
		{map[string]any{"DEEPSEEK_API_KEY": 5}, "DEEPSEEK_API_KEY"},
	}
	for _, tc := range cases {
		rec := post(tc.values)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%v: код %d, ожидался 422 (тело %q)", tc.values, rec.Code, rec.Body.String())
			continue
		}
		body := decodeBody(t, rec)
		if field, _ := body["field"].(string); field != tc.field {
			t.Errorf("%v: field = %q, ожидалось %q", tc.values, field, tc.field)
		}
	}
	if _, err := os.Stat(filepath.Join(f.dir, "connections.json")); !os.IsNotExist(err) {
		t.Errorf("connections.json не должен существовать после невалидных значений")
	}
	if rec := post(map[string]any{"ALERT_BOT": "1:mock", "ALERT_OWNER": "7"}); rec.Code != http.StatusOK {
		t.Fatalf("валидные ALERT_BOT/ALERT_OWNER: код %d, тело %q", rec.Code, rec.Body.String())
	}
	if bot, owner := f.app.Alerts(); bot != "1:mock" || owner != "7" {
		t.Errorf("Alerts() = (%q, %q), ожидались (\"1:mock\", \"7\")", bot, owner)
	}
	// Неизвестное действие и пустые/неверные values → 400
	for _, body := range []map[string]any{
		{"password": strings.Repeat("a", 20), "action": "token", "values": map[string]any{"SCOPE": "timeline"}},
		{"password": strings.Repeat("a", 20), "action": "saveKeys"},
		{"password": strings.Repeat("a", 20), "action": "saveKeys", "values": map[string]any{}},
		{"password": strings.Repeat("a", 20), "action": "saveKeys", "values": []string{"SCOPE"}},
	} {
		rec := f.post(t, "/connections", body, map[string]string{"Cookie": "hub=test", "Origin": "https://studio.example"})
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%v: код %d, ожидался 400", body, rec.Code)
		}
	}
}

func TestBadPasswordLeavesSession(t *testing.T) {
	env := map[string]string{"PUBLIC_URL": "https://studio.example", "HUB_PASSWORD": strings.Repeat("a", 20)}
	f := newServerFixture(t, env)
	f.addSession("test", 500*time.Second)
	post := func(password string) *httptest.ResponseRecorder {
		body := map[string]any{"password": password, "action": "saveKeys", "values": map[string]any{"IMMICH_KEY": "test"}}
		return f.post(t, "/connections", body, map[string]string{"Cookie": "hub=test", "Origin": "https://studio.example"})
	}
	if rec := post("bad"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("неверный пароль: код %d, ожидался 401", rec.Code)
	}
	if rec := post(strings.Repeat("a", 20)); rec.Code != http.StatusOK {
		t.Fatalf("верный пароль: код %d, ожидался 200", rec.Code)
	}
	if got := f.app.Origin(); got != "https://studio.example" {
		t.Fatalf("Origin() = %q", got)
	}
	f.env["PUBLIC_URL"] = "https://studio.example:443/"
	if got := f.app.Origin(); got != "https://studio.example" {
		t.Errorf("Origin() с :443/ = %q, ожидалось https://studio.example", got)
	}
	f.env["PUBLIC_URL"] = "https://user:***@studio.example"
	if got := f.app.Origin(); got != "" {
		t.Errorf("Origin() с userinfo = %q, ожидалось пусто", got)
	}
}

func TestPairing(t *testing.T) {
	env := map[string]string{"PUBLIC_URL": "https://studio.example", "HUB_PASSWORD": strings.Repeat("a", 20)}
	f := newServerFixture(t, env)
	f.addSession("test", 500*time.Second)
	rec := f.post(t, "/connections", map[string]any{"password": strings.Repeat("a", 20), "action": "pair"},
		map[string]string{"Cookie": "hub=test", "Origin": "https://studio.example"})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /connections action=pair: код %d, тело %q", rec.Code, rec.Body.String())
	}
	code, _ := decodeBody(t, rec)["code"].(string)
	if code == "" {
		t.Fatalf("нет кода привязки: %q", rec.Body.String())
	}
	exchange := func() *httptest.ResponseRecorder {
		return f.post(t, "/pair", map[string]any{"code": code}, nil)
	}
	first := exchange()
	if first.Code != http.StatusOK {
		t.Fatalf("POST /pair: код %d, тело %q", first.Code, first.Body.String())
	}
	token, _ := decodeBody(t, first)["token"].(string)
	auth := "Bearer " + token
	if !f.app.Paired(auth) {
		t.Fatalf("Paired(%q) = false после обмена кода", auth)
	}
	if rec := exchange(); rec.Code != http.StatusForbidden {
		t.Fatalf("повторный обмен кода: код %d, ожидался 403", rec.Code)
	}
	if rec := f.post(t, "/diagnose", map[string]any{}, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("POST /diagnose без сессии: код %d, ожидался 401", rec.Code)
	}
	if _, err := f.app.IssuePair(true); err != nil {
		t.Fatalf("IssuePair(revoke): %v", err)
	}
	if f.app.Paired(auth) {
		t.Fatalf("Paired() = true после отзыва устройства")
	}
	pair, err := f.app.IssuePair(false)
	if err != nil {
		t.Fatalf("IssuePair: %v", err)
	}
	code = pair["code"]
	*f.now = f.now.Add(301 * time.Second)
	if rec := exchange(); rec.Code != http.StatusForbidden {
		t.Fatalf("просроченный код: код %d, ожидался 403", rec.Code)
	}
}

func TestPairPersistErrorHTTP500(t *testing.T) {
	env := map[string]string{"PUBLIC_URL": "https://studio.example", "HUB_PASSWORD": strings.Repeat("a", 20)}
	f := newServerFixture(t, env)
	f.addSession("test", 500*time.Second)
	rec := f.post(t, "/connections", map[string]any{"password": strings.Repeat("a", 20), "action": "pair"},
		map[string]string{"Cookie": "hub=test", "Origin": "https://studio.example"})
	if rec.Code != http.StatusOK {
		t.Fatalf("action=pair: код %d", rec.Code)
	}
	code, _ := decodeBody(t, rec)["code"].(string)
	// Ошибка записи — PermissionError (OSError, не FileNotFoundError) → 500.
	if err := os.Chmod(f.dir, 0o500); err != nil {
		t.Fatalf("chmod dir: %v", err)
	}
	restore := func() {
		if err := os.Chmod(f.dir, 0o755); err != nil {
			t.Fatalf("restore dir: %v", err)
		}
	}
	rec = f.post(t, "/pair", map[string]any{"code": code}, nil)
	restore()
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("POST /pair при ошибке записи: код %d, ожидался 500", rec.Code)
	}
	// Код остался действующим (состояние не изменилось) — обмен проходит
	rec = f.post(t, "/pair", map[string]any{"code": code}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /pair после восстановления: код %d, тело %q", rec.Code, rec.Body.String())
	}
	token, _ := decodeBody(t, rec)["token"].(string)
	auth := "Bearer " + token
	// revoke: ошибка записи → 500, устройство по-прежнему привязано
	if err := os.Chmod(f.dir, 0o500); err != nil {
		t.Fatalf("chmod dir: %v", err)
	}
	rec = f.post(t, "/connections", map[string]any{"password": strings.Repeat("a", 20), "action": "revoke"},
		map[string]string{"Cookie": "hub=test", "Origin": "https://studio.example"})
	restore()
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("POST /connections revoke при ошибке записи: код %d, ожидался 500", rec.Code)
	}
	if !f.app.Paired(auth) {
		t.Fatalf("после неудачного revoke устройство не должно отвязываться")
	}
}

func TestRateLimit(t *testing.T) {
	f := newServerFixture(t, map[string]string{"HUB_PASSWORD": testPassword})
	for i := 0; i < 10; i++ {
		if rec := f.post(t, "/login", map[string]any{"password": "wrong"}, nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("попытка %d: код %d, ожидался 401", i+1, rec.Code)
		}
	}
	if rec := f.post(t, "/login", map[string]any{"password": testPassword}, nil); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("11-я попытка с верным паролем: код %d, ожидался 429", rec.Code)
	}
	*f.now = f.now.Add(61 * time.Second)
	if rec := f.post(t, "/login", map[string]any{"password": testPassword}, nil); rec.Code != http.StatusOK {
		t.Fatalf("после окна 60 с: код %d, ожидался 200", rec.Code)
	}
	// Счётчик общий для /login и /connections
	f2 := newServerFixture(t, map[string]string{"PUBLIC_URL": "https://studio.example", "HUB_PASSWORD": strings.Repeat("a", 20)})
	f2.addSession("test", 500*time.Second)
	for i := 0; i < 10; i++ {
		rec := f2.post(t, "/connections", map[string]any{"password": "wrong", "values": map[string]any{"SCOPE": "timeline"}},
			map[string]string{"Cookie": "hub=test", "Origin": "https://studio.example"})
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("/connections попытка %d: код %d, ожидался 401", i+1, rec.Code)
		}
	}
	if rec := f2.post(t, "/login", map[string]any{"password": strings.Repeat("a", 20)}, nil); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("/login после 10 неудач на /connections: код %d, ожидался 429", rec.Code)
	}
}

func TestSearchBeforeLimit(t *testing.T) {
	env := authEnv()
	env["IMMICH_KEY"] = "example"
	env["SCOPE"] = "timeline"
	f := newServerFixture(t, env)
	sid := f.login(t, testPassword)
	var seedData string
	err := f.app.store.readTx(context.Background(), func(conn *sql.Conn) error {
		return conn.QueryRowContext(context.Background(), "select data from posts where id=1").Scan(&seedData)
	})
	if err != nil {
		t.Fatalf("select seed data: %v", err)
	}
	mediaID := insertPost(t, f.app, "media", "review", 1, `{"ig":"Море","files":[]}`)
	if mediaID != 2 {
		t.Fatalf("id медиа-поста = %d, ожидался 2", mediaID)
	}
	for i := 0; i < 13; i++ {
		insertPost(t, f.app, "research", "review", 1, seedData)
	}
	media := f.getState(t, sid, "section=media&q="+url.QueryEscape("море")+"&page=5")
	posts, _ := media["posts"].([]any)
	if len(posts) != 1 {
		t.Fatalf("section=media&q=море&page=5: постов %d, ожидался 1", len(posts))
	}
	first, _ := posts[0].(map[string]any)
	if id := numInt(t, first["id"]); id != mediaID {
		t.Errorf("id найденного поста = %d, ожидался %d", id, mediaID)
	}
	if total := numInt(t, media["total"]); total != 1 {
		t.Errorf("total = %d, ожидался 1", total)
	}
	research := f.getState(t, sid, "section=research&page=2")
	if total := numInt(t, research["total"]); total != 14 {
		t.Errorf("section=research&page=2 total = %d, ожидался 14", total)
	}
	if rposts, _ := research["posts"].([]any); len(rposts) != 2 {
		t.Errorf("section=research&page=2: постов %d, ожидалось 2", len(rposts))
	}
	summary := f.getState(t, sid, "section=summary")
	if sposts, ok := summary["posts"].([]any); !ok || len(sposts) != 0 {
		t.Errorf("section=summary: posts = %v, ожидался пустой список", summary["posts"])
	}
	if total := numInt(t, summary["total"]); total != 0 {
		t.Errorf("section=summary total = %d, ожидался 0", total)
	}
}

func TestConflictAndActiveCounts(t *testing.T) {
	f := newServerFixture(t, authEnv())
	sid := f.login(t, testPassword)
	for n := 0; n < 15; n++ {
		insertPost(t, f.app, "media", "review", 1, `{"ig":"`+strconv.Itoa(n)+`","files":[]}`)
	}
	// Как jobs.action({"action":"reject","id":1,"rev":1}) в Python-тесте.
	reject := map[string]any{"action": "reject", "id": 1, "rev": 1}
	if rec := f.post(t, "/action", reject, map[string]string{"Cookie": sid}); rec.Code != http.StatusOK {
		t.Fatalf("POST /action reject: код %d, тело %q", rec.Code, rec.Body.String())
	}
	// Устаревшая ревизия approve после reject → 409 (как self.http("/action", self.req)).
	if rec := f.post(t, "/action", approveBody(exampleData(t, f), 1, 1), map[string]string{"Cookie": sid}); rec.Code != http.StatusConflict {
		t.Fatalf("POST /action approve устаревшей ревизии: код %d, ожидался 409", rec.Code)
	}
	active := f.getState(t, sid, "section=active&page=2")
	posts, _ := active["posts"].([]any)
	if len(posts) != 3 {
		t.Fatalf("section=active&page=2: постов %d, ожидалось 3", len(posts))
	}
	counts, _ := active["counts"].(map[string]any)
	if counts == nil {
		t.Fatalf("нет counts: %v", active["counts"])
	}
	for key, want := range map[string]int64{"review": 15, "scheduled": 0, "media": 15} {
		if got := numInt(t, counts[key]); got != want {
			t.Errorf("counts[%s] = %d, ожидалось %d", key, got, want)
		}
	}
	arch := f.getState(t, sid, "section=archive")
	if total := numInt(t, arch["total"]); total != 1 {
		t.Errorf("section=archive total = %d, ожидался 1", total)
	}
}

func TestSearchCasefoldCyrillic(t *testing.T) {
	f := newServerFixture(t, authEnv())
	sid := f.login(t, testPassword)
	fields := []struct{ key, word string }{
		{"title", "альфа"}, {"source", "бета"}, {"check", "гамма"}, {"tg", "дельта"},
		{"x", "эпсилон"}, {"li", "дзета"}, {"ig", "эта"},
	}
	for _, item := range fields {
		data, err := jsonx.Marshal(map[string]any{item.key: "Значение " + item.word})
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		insertPost(t, f.app, "research", "review", 1, string(data))
	}
	for _, item := range fields {
		state := f.getState(t, sid, "q="+url.QueryEscape(strings.ToUpper(item.word)))
		posts, _ := state["posts"].([]any)
		if len(posts) != 1 {
			t.Errorf("%s: по q=%q найдено %d постов, ожидался 1", item.key, strings.ToUpper(item.word), len(posts))
			continue
		}
		post, _ := posts[0].(map[string]any)
		if id := numInt(t, post["id"]); id < 2 {
			t.Errorf("%s: найден сид-пост id=%d вместо вставленного", item.key, id)
		}
	}
	if state := f.getState(t, sid, "q="+url.QueryEscape("НЕТТАКОГОСЛОВА")); numInt(t, state["total"]) != 0 {
		t.Errorf("запрос без совпадений: total = %v, ожидался 0", state["total"])
	}
}

func TestStateShape(t *testing.T) {
	env := map[string]string{
		"HUB_PASSWORD":     testPassword,
		"PUBLIC_URL":       "https://studio.example",
		"LIVE":             "1",
		"DEEPSEEK_API_KEY": "key",
		"IMMICH_KEY":       "i",
		"VISION_URL":       "http://vision.example",
		"HERMES_URL":       "http://hermes.example",
		"HERMES_KEY":       "h",
		"TG_BOT":           "1:mock",
		"TG_OWNER":         "7",
		"TG_CHANNEL":       "@chan",
		"IG_ACCOUNT":       "123",
		"LI_PERSON":        "urn:li:person:x",
		"X_NAME":           "xn",
		"IMMICH_LINK":      "https://immich.example",
	}
	f := newServerFixture(t, env)
	sid := f.login(t, testPassword)
	execSQL(t, f.app, "insert into settings(name,val) values('research','[2, 9]')")
	execSQL(t, f.app, "insert into settings(name,val) values('media','[3, 10]')")
	state := f.getState(t, sid, "")
	if got := state["publicUrl"]; got != "https://studio.example" {
		t.Errorf("publicUrl = %v", got)
	}
	if numInt(t, state["page"]) != 1 || numInt(t, state["pages"]) != 1 || numInt(t, state["total"]) != 1 {
		t.Errorf("page/pages/total = %v/%v/%v, ожидались 1/1/1", state["page"], state["pages"], state["total"])
	}
	posts, _ := state["posts"].([]any)
	if len(posts) != 1 {
		t.Fatalf("posts: %d, ожидался 1 (сид)", len(posts))
	}
	post, _ := posts[0].(map[string]any)
	if id := numInt(t, post["id"]); id != 1 {
		t.Errorf("id сид-поста = %d", id)
	}
	if data, ok := post["data"].(map[string]any); !ok || data["title"] != "Первый пост" {
		t.Errorf("data поста = %v", post["data"])
	}
	if targets, ok := post["targets"].(map[string]any); !ok || len(targets) != 0 {
		t.Errorf("targets = %v, ожидался {}", post["targets"])
	}
	if post["due"] != nil {
		t.Errorf("due = %v, ожидался null", post["due"])
	}
	if jobs, ok := state["jobs"].([]any); !ok || len(jobs) != 0 {
		t.Errorf("jobs = %v, ожидался пустой список", state["jobs"])
	}
	study, _ := state["study"].(map[string]any)
	for key, want := range map[string]int64{"due": 0, "new": 0, "active": 0, "building": 0} {
		if got := numInt(t, study[key]); got != want {
			t.Errorf("study[%s] = %d, ожидалось %d", key, got, want)
		}
	}
	links, _ := state["links"].([]any)
	if len(links) != 1 {
		t.Fatalf("links = %v, ожидалась одна ссылка Immich", state["links"])
	}
	link, _ := links[0].([]any)
	if len(link) != 2 || link[0] != "Immich" || link[1] != "https://immich.example" {
		t.Errorf("links[0] = %v", links[0])
	}
	if health, ok := state["health"].(map[string]any); !ok || len(health) != 0 {
		t.Errorf("health = %v, ожидался {}", state["health"])
	}
	if live, _ := state["live"].(bool); !live {
		t.Errorf("live = %v, ожидалось true", state["live"])
	}
	configured, _ := state["configured"].(map[string]any)
	for key, want := range map[string]bool{"tg": true, "x": false, "li": false, "ig": false} {
		if got, _ := configured[key].(bool); got != want {
			t.Errorf("configured[%s] = %v, ожидалось %v", key, configured[key], want)
		}
	}
	integrations, _ := state["integrations"].(map[string]any)
	for key, want := range map[string]bool{
		"DeepSeek": true, "Hermes Gateway": true, "Immich": true, "Ollama": true, "Уведомления Telegram": true,
	} {
		if got, _ := integrations[key].(bool); got != want {
			t.Errorf("integrations[%s] = %v, ожидалось %v", key, integrations[key], want)
		}
	}
	channels, _ := state["channels"].(map[string]any)
	for key, want := range map[string]string{"tg": "@chan", "ig": "123", "li": "urn:li:person:x", "x": "xn"} {
		if got, _ := channels[key].(string); got != want {
			t.Errorf("channels[%s] = %v, ожидалось %q", key, channels[key], want)
		}
	}
	if research, ok := state["research"].([]any); !ok || len(research) != 2 || numInt(t, research[0]) != 2 || numInt(t, research[1]) != 9 {
		t.Errorf("research = %v, ожидалось [2,9]", state["research"])
	}
	if media, ok := state["media"].([]any); !ok || len(media) != 2 || numInt(t, media[0]) != 3 || numInt(t, media[1]) != 10 {
		t.Errorf("media = %v, ожидалось [3,10]", state["media"])
	}
	if got := state["zone"]; got != "Europe/Istanbul" {
		t.Errorf("zone = %v, ожидалось Europe/Istanbul", got)
	}
	counts, _ := state["counts"].(map[string]any)
	for key, want := range map[string]int64{"review": 0, "scheduled": 0, "media": 0} {
		if got := numInt(t, counts[key]); got != want {
			t.Errorf("counts[%s] = %d, ожидалось %d", key, got, want)
		}
	}
}

func TestStateNoQueryQuirk(t *testing.T) {
	f := newServerFixture(t, authEnv())
	sid := f.login(t, testPassword)
	for i := 0; i < 13; i++ {
		insertPost(t, f.app, "research", "review", 1, serverFirstJSON)
	}
	all := f.getState(t, sid, "")
	if total := numInt(t, all["total"]); total != 14 {
		t.Fatalf("total = %d, ожидался 14", total)
	}
	if posts, _ := all["posts"].([]any); len(posts) != 14 {
		t.Errorf("без query: постов %d, ожидалось 14 (limit/offset только при непустом query)", len(posts))
	}
	paged := f.getState(t, sid, "page=1")
	if posts, _ := paged["posts"].([]any); len(posts) != 12 {
		t.Errorf("page=1: постов %d, ожидалось 12", len(posts))
	}
	if pages := numInt(t, paged["pages"]); pages != 2 {
		t.Errorf("pages = %d, ожидалось 2", pages)
	}
	// Пустые значения parse_qs отбрасывает: opts пуст → без limit/offset
	blank := f.getState(t, sid, "page=")
	if posts, _ := blank["posts"].([]any); len(posts) != 14 {
		t.Errorf("page=: постов %d, ожидалось 14 (пустое значение — opts пуст)", len(posts))
	}
	// слишком много полей → 400
	many := strings.Repeat("a=1&", 12) + "b=2"
	if rec := f.get(t, "/state?"+many, map[string]string{"Cookie": sid}); rec.Code != http.StatusBadRequest {
		t.Errorf("13 полей query: код %d, ожидался 400", rec.Code)
	}
	// нецелые id/page/size → 400
	for _, query := range []string{"id=abc", "page=x", "size=x"} {
		if rec := f.get(t, "/state?"+query, map[string]string{"Cookie": sid}); rec.Code != http.StatusBadRequest {
			t.Errorf("query %q: код %d, ожидался 400", query, rec.Code)
		}
	}
}

func TestStudySummary(t *testing.T) {
	f := newServerFixture(t, authEnv())
	sid := f.login(t, testPassword)
	execSQL(t, f.app, "insert into courses(id,title,total,plan,status,archived,created) values(1,'Курс',3,?,'ready',0,1)",
		`[{"title":"A"},{"title":"B"},{"title":"C"}]`)
	execSQL(t, f.app, "insert into lessons(cid,idx,passed,due) values(1,0,1,'2026-01-01')")
	execSQL(t, f.app, "insert into lessons(cid,idx,passed,due) values(1,1,0,NULL)")
	execSQL(t, f.app, "insert into lessons(cid,idx,passed,due) values(1,2,0,'2026-12-30')")
	execSQL(t, f.app, "insert into courses(id,title,total,plan,status,archived,created) values(2,'Архив',1,?,'ready',1,1)", `[{"title":"X"}]`)
	execSQL(t, f.app, "insert into lessons(cid,idx,passed,due) values(2,0,0,'2026-01-01')")
	execSQL(t, f.app, "insert into courses(id,title,total,plan,status,archived,created) values(3,'В очереди',2,'[]','queued',0,1)")
	state := f.getState(t, sid, "")
	study, _ := state["study"].(map[string]any)
	for key, want := range map[string]int64{"due": 1, "new": 2, "active": 2, "building": 1} {
		if got := numInt(t, study[key]); got != want {
			t.Errorf("study[%s] = %d, ожидалось %d", key, got, want)
		}
	}
}

func TestDiagnoseOrder(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/server/ping":
			_, _ = io.WriteString(w, `{"res":"pong"}`)
		case "/status.php":
			_, _ = io.WriteString(w, `{"installed":true}`)
		case "/hosting/discovery":
			_, _ = io.WriteString(w, "<wopi-discovery/>")
		case "/2/users/me":
			_, _ = io.WriteString(w, `{"data":{"id":"1","username":"xn"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	env := map[string]string{
		"HUB_PASSWORD": testPassword,
		"IMMICH_URL":   srv.URL,
		"CLOUD_CHECK":  srv.URL + "/status.php",
		"OFFICE_CHECK": srv.URL + "/hosting/discovery",
	}
	f := newServerFixture(t, env, withBaseURLs(map[string]string{"x": srv.URL}))
	sid := f.login(t, testPassword)
	rec := f.post(t, "/diagnose", map[string]any{}, map[string]string{"Cookie": sid})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /diagnose: код %d, тело %q", rec.Code, rec.Body.String())
	}
	body := decodeBody(t, rec)
	order := []string{
		"Immich", "Nextcloud", "Collabora", "Immich · поиск", "DeepSeek",
		"Hermes · Gateway", "Ollama", "Telegram · личный чат", "Hermes · курсы", "Web Push",
	}
	checkOrder(t, rec.Body.String(), order)
	if len(body) != len(order) {
		t.Errorf("ключей %d, ожидалось %d: %s", len(body), len(order), rec.Body.String())
	}
	want := map[string]string{
		"Immich": "Доступно", "Nextcloud": "Доступно", "Collabora": "Доступно",
		"Immich · поиск": "Не настроено", "DeepSeek": "Не настроено",
		"Hermes · Gateway": "Не задан адрес Gateway", "Ollama": "Не настроено",
		"Telegram · личный чат": "Не настроено", "Hermes · курсы": "Нет привязки",
		"Web Push": "Не настроено",
	}
	for key, value := range want {
		if got, _ := body[key].(string); got != value {
			t.Errorf("diagnose[%q] = %q, ожидалось %q", key, got, value)
		}
	}
	// Web Push: PUSH_CONTACT + devices; X · профиль — на своём месте
	f.env["PUSH_CONTACT"] = "mailto:owner@example.test"
	f.env["X_TOKEN"] = "xtoken"
	f.env["X_NAME"] = "xn"
	execSQL(t, f.app, "insert into settings(name,val) values('devices','[\"a\",\"b\"]')")
	rec = f.post(t, "/diagnose", map[string]any{}, map[string]string{"Cookie": sid})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /diagnose #2: код %d", rec.Code)
	}
	body = decodeBody(t, rec)
	if got, _ := body["Web Push"].(string); got != "Подписок: 2" {
		t.Errorf("Web Push = %q, ожидалось \"Подписок: 2\"", got)
	}
	if got, _ := body["X · профиль"].(string); got != "Доступно" {
		t.Errorf("X · профиль = %q, ожидалось Доступно", got)
	}
	checkOrder(t, rec.Body.String(), []string{
		"Telegram · личный чат", "X · профиль", "Hermes · курсы", "Web Push",
	})
}

func checkOrder(t *testing.T, raw string, keys []string) {
	t.Helper()
	last := -1
	for _, key := range keys {
		encoded, err := jsonx.Marshal(key)
		if err != nil {
			t.Fatalf("marshal key: %v", err)
		}
		pos := strings.Index(raw, string(encoded)+":")
		if pos < 0 {
			t.Errorf("в ответе нет ключа %q: %s", key, raw)
			continue
		}
		if pos <= last {
			t.Errorf("ключ %q не в порядке: позиция %d после %d", key, pos, last)
		}
		last = pos
	}
}

func TestConnectionsConflictAndStorage(t *testing.T) {
	env := map[string]string{"PUBLIC_URL": "https://studio.example", "HUB_PASSWORD": strings.Repeat("a", 20)}
	f := newServerFixture(t, env)
	f.addSession("test", 500*time.Second)
	conn := func(values map[string]any) *httptest.ResponseRecorder {
		body := map[string]any{"password": strings.Repeat("a", 20), "values": values}
		return f.post(t, "/connections", body, map[string]string{"Cookie": "hub=test", "Origin": "https://studio.example"})
	}
	execSQL(t, f.app, "update posts set state='sending' where id=1")
	rec := conn(map[string]any{"X_TOKEN": "changed"})
	if rec.Code != http.StatusConflict {
		t.Fatalf("публикационное поле при sending: код %d, ожидался 409", rec.Code)
	}
	body := decodeBody(t, rec)
	if body["error"] != "sending" {
		t.Errorf("тело 409 = %v, ожидалось {\"error\":\"sending\"}", body)
	}
	if got := f.env["X_TOKEN"]; got != "" {
		t.Errorf("X_TOKEN изменён при 409: %q", got)
	}
	// Непубликационное поле не конфликтует с sending
	if rec := conn(map[string]any{"SCOPE": "favorites"}); rec.Code != http.StatusOK {
		t.Fatalf("непубликационное поле при sending: код %d, ожидался 200", rec.Code)
	}
	execSQL(t, f.app, "update posts set state='review' where id=1")
	if rec := conn(map[string]any{"X_TOKEN": "changed"}); rec.Code != http.StatusOK {
		t.Fatalf("публикационное поле после снятия sending: код %d, ожидался 200", rec.Code)
	}
	if got := f.app.env("X_TOKEN"); got != "changed" {
		t.Errorf("X_TOKEN = %q, ожидалось changed", got)
	}
	// Ошибка записи → 503 {"error":"storage"}
	backup := f.dir + ".bak"
	if err := os.Rename(f.dir, backup); err != nil {
		t.Fatalf("rename dir: %v", err)
	}
	rec = conn(map[string]any{"SCOPE": "timeline"})
	if err := os.Rename(backup, f.dir); err != nil {
		t.Fatalf("restore dir: %v", err)
	}
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("ошибка записи: код %d, ожидался 503", rec.Code)
	}
	body = decodeBody(t, rec)
	if body["error"] != "storage" {
		t.Errorf("тело 503 = %v, ожидалось {\"error\":\"storage\"}", body)
	}
	if got := f.app.env("SCOPE"); got != "favorites" {
		t.Errorf("SCOPE = %q после неудачной записи, ожидалось favorites", got)
	}
}

func TestUnknownRoutesAndMethods(t *testing.T) {
	f := newServerFixture(t, authEnv())
	sid := f.login(t, testPassword)
	if rec := f.get(t, "/nope", map[string]string{"Cookie": sid}); rec.Code != http.StatusNotFound {
		t.Fatalf("GET /nope: код %d, ожидался 404", rec.Code)
	}
	if rec := f.get(t, "/login", map[string]string{"Cookie": sid}); rec.Code != http.StatusNotFound {
		t.Fatalf("GET /login: код %d, ожидался 404", rec.Code)
	}
	if rec := f.get(t, "/action", map[string]string{"Cookie": sid}); rec.Code != http.StatusNotFound {
		t.Fatalf("GET /action: код %d, ожидался 404", rec.Code)
	}
	// POST /state с сессией — как в Python: POST-проверки пройдены, маршрут /state без проверки метода
	if rec := f.post(t, "/state", map[string]any{}, map[string]string{"Cookie": sid}); rec.Code != http.StatusOK {
		t.Fatalf("POST /state с сессией: код %d, ожидался 200", rec.Code)
	}
	if rec := f.post(t, "/nope", map[string]any{}, map[string]string{"Cookie": sid}); rec.Code != http.StatusNotFound {
		t.Fatalf("POST /nope с сессией: код %d, ожидался 404", rec.Code)
	}
}
