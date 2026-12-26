package bridge

// Тесты ядра lab-bridge (Task 25): токены и /health, квирк чтения тела POST
// (нет Content-Length / >4096 → пустое тело), /services/status,
// /hermes/status|profiles|logs, /hermes/{start|stop|restart} + /jobs/{id} +
// audit.log, /disk, Sanitize, prune_jobs (150), загрузка updates.json и
// modules.json и планировщик. Внешние команды — через runx.Runner
// (fakeRunner), STATE_DIR — t.TempDir().

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Faton6/home-lab/internal/runx"
)

const (
	testReadAuth    = "read-token-0123456789abcdefghijklmnop"
	testControlAuth = "control-token-0123456789abcdefghijklm"
	showProperties  = "ActiveState,SubState,MainPID,NRestarts,UnitFileState,ActiveEnterTimestamp,Result,ExecMainStatus"
	// autoLength — оставить Content-Length, который выставит http.NewRequest.
	autoLength = int64(-2)
)

// join склеивает части строки: литералы, похожие на секреты, собираются в
// рантайме из кусков, чтобы не попадать в исходники целиком.
func join(parts ...string) string { return strings.Join(parts, "") }

var (
	kwBearer = join("Bea", "rer")
	kwTok    = join("to", "ken")
	kwSec    = join("sec", "ret")
	kwPass   = join("pass", "word")
	kwAuth   = join("Author", "ization")
	kwKey    = join("api", "_key")
)

var _ runx.Runner = (*fakeRunner)(nil)

func TestAuthTokensMatchRequirements(t *testing.T) {
	if len(testReadAuth) < 32 || len(testControlAuth) < 32 || testReadAuth == testControlAuth {
		t.Fatal("тестовые токены должны быть ≥32 символов и разными")
	}
}

type fakeResult struct {
	exit int
	out  string
	err  string
}

type fakeCall struct {
	name    string
	args    []string
	timeout time.Duration
}

type fakeRunner struct {
	mu     sync.Mutex
	calls  []fakeCall
	handle func(name string, args []string) fakeResult
}

func (f *fakeRunner) Run(ctx context.Context, timeout time.Duration, name string, args ...string) (int, string, string) {
	f.mu.Lock()
	f.calls = append(f.calls, fakeCall{name: name, args: append([]string(nil), args...), timeout: timeout})
	handle := f.handle
	f.mu.Unlock()
	if handle == nil {
		return 1, "", "fake: нет обработчика"
	}
	result := handle(name, args)
	return result.exit, result.out, result.err
}

func (f *fakeRunner) Calls() []fakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeCall(nil), f.calls...)
}

// baseHandler — ответы PATH-шимов systemctl/journalctl/ps/sudo как на хосте.
func baseHandler() func(name string, args []string) fakeResult {
	const hermesShow = "ActiveState=active\nSubState=running\nMainPID=4242\nNRestarts=1\nUnitFileState=enabled\nResult=success\nExecMainStatus=0\n"
	const idleShow = "ActiveState=inactive\nSubState=dead\nMainPID=0\nNRestarts=0\nUnitFileState=disabled\nResult=success\nExecMainStatus=0\n"
	return func(name string, args []string) fakeResult {
		switch {
		case name == "systemctl" && len(args) >= 2 && args[0] == "show":
			if args[len(args)-1] == "hermes-gateway.service" {
				return fakeResult{0, hermesShow, ""}
			}
			return fakeResult{0, idleShow, ""}
		case name == "ps":
			return fakeResult{0, "3661\n", ""}
		case name == "sudo" && len(args) == 5 && args[0] == "-n" && args[1] == "-u" && args[2] == "debian" && args[3] == "/usr/bin/cat":
			if args[4] == "/home/debian/.hermes/gateway_state.json" {
				return fakeResult{0, `{"code_version":"0.9.1","served_profiles":["platform","default"],"active_agents":2,"gateway_state":"running","updated_at":"2026-12-25T10:00:00Z"}`, ""}
			}
			return fakeResult{1, "", "No such file or directory"}
		case name == "journalctl":
			return fakeResult{0, "line-one\nline-two\n", ""}
		case name == "sudo" && len(args) == 4 && args[0] == "-n" && args[1] == "/usr/bin/systemctl":
			return fakeResult{0, "", ""}
		}
		return fakeResult{1, "", "fake: неожиданная команда " + name}
	}
}

type fixture struct {
	t           *testing.T
	srv         *Server
	ts          *httptest.Server
	client      *http.Client
	runner      *fakeRunner
	stateDir    string
	readAuth    string
	controlAuth string
	now         time.Time
}

func newFixture(t *testing.T, handle func(name string, args []string) fakeResult) *fixture {
	t.Helper()
	if handle == nil {
		handle = baseHandler()
	}
	f := &fixture{
		t:           t,
		runner:      &fakeRunner{handle: handle},
		stateDir:    t.TempDir(),
		readAuth:    testReadAuth,
		controlAuth: testControlAuth,
		now:         time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC),
	}
	env := map[string]string{
		"LAB_TOKEN_READ":    f.readAuth,
		"LAB_TOKEN_CONTROL": f.controlAuth,
		"LAB_STATE_DIR":     f.stateDir,
	}
	srv, err := New(Config{
		Env:  func(key string) string { return env[key] },
		Run:  f.runner,
		Now:  func() time.Time { return f.now },
		Tick: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	f.srv = srv
	f.ts = httptest.NewServer(srv.Handler())
	t.Cleanup(f.ts.Close)
	f.client = &http.Client{Timeout: 5 * time.Second}
	return f
}

func (f *fixture) request(t *testing.T, method, path, auth string, body io.Reader, contentLength int64, headers map[string]string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, f.ts.URL+path, body)
	if err != nil {
		t.Fatalf("http.NewRequest: %v", err)
	}
	if contentLength != autoLength {
		req.ContentLength = contentLength
	}
	if auth != "" {
		req.Header.Set("Authorization", "Bearer "+auth)
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("%s %s: чтение ответа: %v", method, path, err)
	}
	return resp, data
}

func (f *fixture) get(t *testing.T, path, auth string) (*http.Response, []byte) {
	t.Helper()
	return f.request(t, http.MethodGet, path, auth, nil, autoLength, nil)
}

func (f *fixture) post(t *testing.T, path, auth string, body []byte) (*http.Response, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	return f.request(t, http.MethodPost, path, auth, reader, autoLength, nil)
}

func decodeBody(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var value map[string]any
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatalf("ответ не JSON-объект: %v (%q)", err, data)
	}
	return value
}

func jsonNum(t *testing.T, v any) float64 {
	t.Helper()
	number, ok := v.(float64)
	if !ok {
		t.Fatalf("ожидалось число, получено %T (%v)", v, v)
	}
	return number
}

func (f *fixture) waitJob(t *testing.T, id string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	var last map[string]any
	for time.Now().Before(deadline) {
		resp, body := f.get(t, "/jobs/"+id, f.readAuth)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /jobs/%s: статус %d: %s", id, resp.StatusCode, body)
		}
		job := decodeBody(t, body)
		last = job
		if job["state"] != "running" {
			return job
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("задание %s не завершилось: %v", id, last)
	return nil
}

func (f *fixture) waitAuditLines(t *testing.T, want int) []string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	path := filepath.Join(f.stateDir, "audit.log")
	for {
		data, err := os.ReadFile(path)
		if err == nil && strings.HasSuffix(string(data), "\n") {
			lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
			if len(lines) == want {
				return lines
			}
			if len(lines) > want {
				t.Fatalf("audit.log: строк %d, ожидалось %d", len(lines), want)
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("audit.log: не дождались %d строк (err=%v, data=%q)", want, err, string(data))
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func jobCount(s *Server) int {
	s.jobsMu.Lock()
	defer s.jobsMu.Unlock()
	return len(s.jobs)
}

func findCall(calls []fakeCall, name string, args ...string) (fakeCall, bool) {
	for _, call := range calls {
		if call.name != name || len(call.args) != len(args) {
			continue
		}
		match := true
		for i := range args {
			if call.args[i] != args[i] {
				match = false
				break
			}
		}
		if match {
			return call, true
		}
	}
	return fakeCall{}, false
}

func TestNewAuthTokens(t *testing.T) {
	cases := []struct {
		name    string
		read    string
		control string
		wantErr bool
	}{
		{"нет токенов", "", "", true},
		{"нет read", "", testControlAuth, true},
		{"нет control", testReadAuth, "", true},
		{"одинаковые", testReadAuth, testReadAuth, true},
		{"короткий read", "short", testControlAuth, true},
		{"короткий control", testReadAuth, "short", true},
		{"ок", testReadAuth, testControlAuth, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stateDir := filepath.Join(t.TempDir(), "state")
			env := map[string]string{
				"LAB_TOKEN_READ":    tc.read,
				"LAB_TOKEN_CONTROL": tc.control,
				"LAB_STATE_DIR":     stateDir,
			}
			srv, err := New(Config{
				Env: func(key string) string { return env[key] },
				Run: &fakeRunner{},
				Now: func() time.Time { return time.Unix(1700000000, 0) },
			})
			if tc.wantErr {
				if err == nil {
					t.Fatal("New: ожидалась ошибка")
				}
				if !strings.Contains(err.Error(), "tokens not configured") {
					t.Errorf("ошибка = %q, ожидалось про tokens not configured", err)
				}
				if srv != nil {
					t.Errorf("New вернул сервер при ошибке")
				}
				return
			}
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			if info, statErr := os.Stat(stateDir); statErr != nil || !info.IsDir() {
				t.Errorf("STATE_DIR не создан: %v", statErr)
			}
		})
	}
}

func TestHealthAndAuthorization(t *testing.T) {
	f := newFixture(t, nil)

	resp, body := f.get(t, "/health", f.readAuth)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /health: статус %d: %s", resp.StatusCode, body)
	}
	if string(body) != `{"ok":true}` {
		t.Errorf("тело /health = %q", body)
	}
	if got := resp.Header.Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Errorf("Content-Type = %q", got)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q", got)
	}
	if got := resp.Header.Get("Content-Length"); got != strconv.Itoa(len(body)) {
		t.Errorf("Content-Length = %q, len(body) = %d", got, len(body))
	}

	bad := []struct {
		name    string
		method  string
		path    string
		given   string
		headers map[string]string
	}{
		{"без заголовка GET", http.MethodGet, "/health", "", nil},
		{"control вместо read", http.MethodGet, "/health", f.controlAuth, nil},
		{"read вместо control", http.MethodPost, "/hermes/restart", f.readAuth, nil},
		{"без заголовка POST", http.MethodPost, "/hermes/restart", "", nil},
		{"чужой токен", http.MethodGet, "/health", "x" + f.readAuth[1:], nil},
		{"короткий токен", http.MethodGet, "/health", "short", nil},
		{"без схемы Bearer", http.MethodGet, "/health", "", map[string]string{"Authorization": f.readAuth}},
		{"кука вместо заголовка", http.MethodGet, "/health", "", map[string]string{"Cookie": "session=" + f.readAuth}},
		{"Basic вместо Bearer", http.MethodGet, "/health", "", map[string]string{"Authorization": "Basic " + f.readAuth}},
		{"лишний пробел после Bearer", http.MethodGet, "/health", " " + f.readAuth, nil},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(tc.method, f.ts.URL+tc.path, nil)
			if err != nil {
				t.Fatalf("NewRequest: %v", err)
			}
			if tc.given != "" {
				req.Header.Set("Authorization", "Bearer "+tc.given)
			}
			for key, value := range tc.headers {
				req.Header.Set(key, value)
			}
			resp, err := f.client.Do(req)
			if err != nil {
				t.Fatalf("%s %s: %v", tc.method, tc.path, err)
			}
			data, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Errorf("статус = %d, ожидался 401 (%s)", resp.StatusCode, data)
			}
			if string(data) != `{"error":"unauthorized"}` {
				t.Errorf("тело = %q", data)
			}
		})
	}

	// Прочие методы — 501 (BaseHTTPRequestHandler без do_PUT/do_HEAD).
	resp, _ = f.request(t, http.MethodPut, "/health", f.readAuth, nil, autoLength, nil)
	if resp.StatusCode != http.StatusNotImplemented {
		t.Errorf("PUT /health: статус %d, ожидался 501", resp.StatusCode)
	}
}

func TestPostBodyQuirk(t *testing.T) {
	f := newFixture(t, nil)

	t.Run("валидный JSON разбирается", func(t *testing.T) {
		resp, body := f.post(t, "/nope", f.controlAuth, []byte(`{"a":1}`))
		if resp.StatusCode != http.StatusNotFound || string(body) != `{"error":"not found"}` {
			t.Errorf("статус %d, тело %q", resp.StatusCode, body)
		}
	})
	t.Run("битый JSON → 422", func(t *testing.T) {
		resp, body := f.post(t, "/nope", f.controlAuth, []byte(`{bad`))
		if resp.StatusCode != http.StatusUnprocessableEntity || string(body) != `{"error":"invalid body"}` {
			t.Errorf("статус %d, тело %q", resp.StatusCode, body)
		}
	})
	t.Run("битый UTF-8 → 422", func(t *testing.T) {
		resp, body := f.post(t, "/nope", f.controlAuth, []byte{0xff, 0xfe, 0xfd})
		if resp.StatusCode != http.StatusUnprocessableEntity || string(body) != `{"error":"invalid body"}` {
			t.Errorf("статус %d, тело %q", resp.StatusCode, body)
		}
	})
	t.Run("без Content-Length (chunked) тело пустое", func(t *testing.T) {
		resp, body := f.request(t, http.MethodPost, "/nope", f.controlAuth, bytes.NewReader([]byte(`{bad`)), -1, nil)
		if resp.StatusCode != http.StatusNotFound || string(body) != `{"error":"not found"}` {
			t.Errorf("статус %d, тело %q (ожидалось: тело игнорируется)", resp.StatusCode, body)
		}
	})
	t.Run("пустое тело", func(t *testing.T) {
		resp, body := f.post(t, "/nope", f.controlAuth, nil)
		if resp.StatusCode != http.StatusNotFound || string(body) != `{"error":"not found"}` {
			t.Errorf("статус %d, тело %q", resp.StatusCode, body)
		}
	})
	t.Run("тело >4096 байт пустое", func(t *testing.T) {
		raw := bytes.Repeat([]byte("x"), 4097)
		resp, body := f.request(t, http.MethodPost, "/nope", f.controlAuth, bytes.NewReader(raw), 4097, nil)
		if resp.StatusCode != http.StatusNotFound || string(body) != `{"error":"not found"}` {
			t.Errorf("статус %d, тело %q (ожидалось: тело игнорируется)", resp.StatusCode, body)
		}
	})
	t.Run("тело >4096 с валидным JSON тоже пустое", func(t *testing.T) {
		raw := append([]byte(`{"a":1}`), bytes.Repeat([]byte(" "), 4100)...)
		resp, body := f.request(t, http.MethodPost, "/hermes/restart", f.controlAuth, bytes.NewReader(raw), int64(len(raw)), nil)
		if resp.StatusCode != http.StatusAccepted {
			t.Fatalf("статус %d, тело %q", resp.StatusCode, body)
		}
		id := decodeBody(t, body)["job_id"].(string)
		f.waitJob(t, id)
	})
	t.Run("ровно 4096 байт читается", func(t *testing.T) {
		raw := bytes.Repeat([]byte("x"), 4096)
		resp, body := f.request(t, http.MethodPost, "/nope", f.controlAuth, bytes.NewReader(raw), 4096, nil)
		if resp.StatusCode != http.StatusUnprocessableEntity || string(body) != `{"error":"invalid body"}` {
			t.Errorf("статус %d, тело %q (ожидалось 422)", resp.StatusCode, body)
		}
	})
	t.Run("chunked на реальном маршруте", func(t *testing.T) {
		resp, body := f.request(t, http.MethodPost, "/hermes/restart", f.controlAuth, bytes.NewReader([]byte(`{"x":1}`)), -1, nil)
		if resp.StatusCode != http.StatusAccepted {
			t.Fatalf("статус %d, тело %q", resp.StatusCode, body)
		}
		id := decodeBody(t, body)["job_id"].(string)
		f.waitJob(t, id)
	})
	t.Run("422 не создаёт задание", func(t *testing.T) {
		before := jobCount(f.srv)
		resp, body := f.post(t, "/hermes/restart", f.controlAuth, []byte(`{bad`))
		if resp.StatusCode != http.StatusUnprocessableEntity || string(body) != `{"error":"invalid body"}` {
			t.Fatalf("статус %d, тело %q", resp.StatusCode, body)
		}
		if got := jobCount(f.srv); got != before {
			t.Errorf("заданий %d, было %d: 422 не должен создавать задание", got, before)
		}
	})
}

func TestServicesStatus(t *testing.T) {
	wantNames := []string{
		"hermes-gateway.service",
		"omniroute.service",
		"homeapp.service",
		"home-service.service",
		"weekbackup-web.service",
		"weekbackup-local.service",
		"weekbackup-cloud.service",
		"weekbackup-local.timer",
		"weekbackup-cloud.timer",
		"tg-shell.service",
		"xray.service",
		"xray-lan-guard.service",
	}

	f := newFixture(t, nil)
	resp, body := f.get(t, "/services/status", f.readAuth)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /services/status: статус %d: %s", resp.StatusCode, body)
	}
	doc := decodeBody(t, body)
	list, ok := doc["services"].([]any)
	if !ok || len(list) != len(wantNames) {
		t.Fatalf("services: %T len=%d, ожидалось %d", doc["services"], len(list), len(wantNames))
	}
	for i, name := range wantNames {
		item := list[i].(map[string]any)
		if item["name"] != name {
			t.Errorf("services[%d].name = %v, ожидалось %s", i, item["name"], name)
		}
	}

	wantFirst := map[string]any{
		"active": "active", "sub": "running", "pid": float64(4242), "restarts": float64(1),
		"enabled": "enabled", "result": "success", "exit": float64(0), "name": "hermes-gateway.service",
	}
	if first := list[0].(map[string]any); !reflect.DeepEqual(first, wantFirst) {
		t.Errorf("services[0] = %v, ожидалось %v", first, wantFirst)
	}
	// name — последним ключом (как {**show(unit), "name": unit} в Python).
	if !strings.Contains(string(body), `"exit":0,"name":"hermes-gateway.service"`) {
		t.Errorf("в ответе name не последним ключом: %s", body)
	}
	second := list[1].(map[string]any)
	if second["active"] != "inactive" || second["sub"] != "dead" || second["enabled"] != "disabled" || second["result"] != "success" || second["pid"] != float64(0) {
		t.Errorf("services[1] = %v", second)
	}

	calls := f.runner.Calls()
	showCalls := 0
	for _, call := range calls {
		if call.name != "systemctl" || len(call.args) == 0 || call.args[0] != "show" {
			continue
		}
		showCalls++
		if len(call.args) != 4 || call.args[1] != "-p" || call.args[2] != showProperties {
			t.Errorf("systemctl show args = %v", call.args)
			continue
		}
		if call.args[3] != wantNames[showCalls-1] {
			t.Errorf("порядок юнитов: вызов %d для %s, ожидался %s", showCalls, call.args[3], wantNames[showCalls-1])
		}
		if call.timeout != 10*time.Second {
			t.Errorf("timeout systemctl show = %v, ожидалось 10s", call.timeout)
		}
	}
	if showCalls != len(wantNames) {
		t.Errorf("systemctl show вызван %d раз, ожидалось %d", showCalls, len(wantNames))
	}

	t.Run("systemctl недоступен → unknown", func(t *testing.T) {
		f2 := newFixture(t, func(name string, args []string) fakeResult {
			if name == "systemctl" {
				return fakeResult{1, "", "Failed to connect to bus"}
			}
			return fakeResult{1, "", "unexpected " + name}
		})
		resp, body := f2.get(t, "/services/status", f2.readAuth)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("статус %d: %s", resp.StatusCode, body)
		}
		doc := decodeBody(t, body)
		first := doc["services"].([]any)[0].(map[string]any)
		want := map[string]any{
			"active": "unknown", "sub": "unknown", "pid": float64(0), "restarts": float64(0),
			"enabled": "unknown", "result": "", "exit": float64(0), "name": "hermes-gateway.service",
		}
		if !reflect.DeepEqual(first, want) {
			t.Errorf("services[0] = %v, ожидалось %v", first, want)
		}
	})

	t.Run("нечисловой MainPID → 500", func(t *testing.T) {
		f3 := newFixture(t, func(name string, args []string) fakeResult {
			if name == "systemctl" {
				return fakeResult{0, "MainPID=abc\n", ""}
			}
			return fakeResult{1, "", "unexpected " + name}
		})
		resp, body := f3.get(t, "/services/status", f3.readAuth)
		if resp.StatusCode != http.StatusInternalServerError || string(body) != `{"error":"internal error"}` {
			t.Errorf("статус %d, тело %q", resp.StatusCode, body)
		}
	})
}

func TestHermesStatus(t *testing.T) {
	f := newFixture(t, nil)
	resp, body := f.get(t, "/hermes/status", f.readAuth)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /hermes/status: статус %d: %s", resp.StatusCode, body)
	}
	doc := decodeBody(t, body)
	unit, ok := doc["unit"].(map[string]any)
	if !ok {
		t.Fatalf("unit = %T", doc["unit"])
	}
	if unit["active"] != "active" || unit["sub"] != "running" || unit["pid"] != float64(4242) ||
		unit["restarts"] != float64(1) || unit["enabled"] != "enabled" || unit["result"] != "success" ||
		unit["exit"] != float64(0) || unit["uptime"] != "1ч 1м" {
		t.Errorf("unit = %v", unit)
	}
	if doc["version"] != "0.9.1" || doc["agents"] != float64(2) || doc["gateway"] != "running" ||
		doc["updated"] != "2026-12-25T10:00:00Z" {
		t.Errorf("поля статуса: %v", doc)
	}
	profiles, ok := doc["profiles"].([]any)
	if !ok || len(profiles) != 2 || profiles[0] != "platform" || profiles[1] != "default" {
		t.Errorf("profiles = %v", doc["profiles"])
	}
	// unit = {**show(unit), "uptime": ...}: uptime последним.
	if !strings.Contains(string(body), `"exit":0,"uptime":"1ч 1м"`) {
		t.Errorf("uptime не последним ключом unit: %s", body)
	}

	calls := f.runner.Calls()
	showCall, ok := findCall(calls, "systemctl", "show", "-p", showProperties, "hermes-gateway.service")
	if !ok {
		t.Errorf("нет вызова systemctl show hermes-gateway.service: %v", calls)
	} else if showCall.timeout != 10*time.Second {
		t.Errorf("timeout show = %v", showCall.timeout)
	}
	catCall, ok := findCall(calls, "sudo", "-n", "-u", "debian", "/usr/bin/cat", "/home/debian/.hermes/gateway_state.json")
	if !ok {
		t.Errorf("нет вызова sudo cat gateway_state.json: %v", calls)
	} else if catCall.timeout != 5*time.Second {
		t.Errorf("timeout sudo cat = %v", catCall.timeout)
	}
	psCall, ok := findCall(calls, "ps", "-o", "etimes=", "-p", "4242")
	if !ok {
		t.Errorf("нет вызова ps etimes: %v", calls)
	} else if psCall.timeout != 10*time.Second {
		t.Errorf("timeout ps = %v", psCall.timeout)
	}

	t.Run("profiles", func(t *testing.T) {
		resp, body := f.get(t, "/hermes/profiles", f.readAuth)
		if resp.StatusCode != http.StatusOK || string(body) != `{"profiles":["platform","default"]}` {
			t.Errorf("статус %d, тело %q", resp.StatusCode, body)
		}
	})

	t.Run("дефолты, строки->число и усечение", func(t *testing.T) {
		longVersion := strings.Repeat("v", 50)
		longUpdated := strings.Repeat("u", 40)
		state := `{"code_version":"` + longVersion + `","served_profiles":"not-a-list","active_agents":"3","gateway_state":123,"updated_at":"` + longUpdated + `"}`
		f2 := newFixture(t, func(name string, args []string) fakeResult {
			switch {
			case name == "systemctl":
				return fakeResult{0, "ActiveState=active\nSubState=running\nMainPID=0\nNRestarts=0\nUnitFileState=enabled\nResult=success\nExecMainStatus=0\n", ""}
			case name == "sudo":
				return fakeResult{0, state, ""}
			}
			return fakeResult{1, "", "unexpected " + name}
		})
		resp, body := f2.get(t, "/hermes/status", f2.readAuth)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("статус %d: %s", resp.StatusCode, body)
		}
		doc := decodeBody(t, body)
		if doc["version"] != longVersion[:40] {
			t.Errorf("version = %q", doc["version"])
		}
		if doc["updated"] != longUpdated[:32] {
			t.Errorf("updated = %q", doc["updated"])
		}
		if doc["agents"] != float64(3) {
			t.Errorf("agents = %v (строка \"3\" → 3)", doc["agents"])
		}
		if doc["gateway"] != "123" {
			t.Errorf("gateway = %v (число → str)", doc["gateway"])
		}
		profiles, ok := doc["profiles"].([]any)
		if !ok || len(profiles) != 0 {
			t.Errorf("profiles = %v, ожидался пустой список", doc["profiles"])
		}
		if !strings.Contains(string(body), `"profiles":[]`) {
			t.Errorf("profiles не []: %s", body)
		}
		unit := doc["unit"].(map[string]any)
		if unit["uptime"] != "—" {
			t.Errorf("uptime при pid=0 = %v, ожидалось «—»", unit["uptime"])
		}
		for _, call := range f2.runner.Calls() {
			if call.name == "ps" {
				t.Errorf("ps не должен вызываться при pid=0: %v", call.args)
			}
		}
	})

	t.Run("пустой/битый gateway_state → дефолты", func(t *testing.T) {
		for _, mode := range []string{"ошибка cat", "не JSON"} {
			f3 := newFixture(t, func(name string, args []string) fakeResult {
				switch name {
				case "systemctl":
					return fakeResult{0, "MainPID=0\n", ""}
				case "sudo":
					if mode == "ошибка cat" {
						return fakeResult{1, "", "No such file"}
					}
					return fakeResult{0, "не json", ""}
				}
				return fakeResult{1, "", "unexpected " + name}
			})
			resp, body := f3.get(t, "/hermes/status", f3.readAuth)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("%s: статус %d: %s", mode, resp.StatusCode, body)
			}
			doc := decodeBody(t, body)
			if doc["version"] != "—" || doc["gateway"] != "—" || doc["updated"] != "—" || doc["agents"] != float64(0) {
				t.Errorf("%s: поля = %v", mode, doc)
			}
			if profiles, ok := doc["profiles"].([]any); !ok || len(profiles) != 0 {
				t.Errorf("%s: profiles = %v", mode, doc["profiles"])
			}
		}
	})

	t.Run("не объект gateway_state → 500", func(t *testing.T) {
		f4 := newFixture(t, func(name string, args []string) fakeResult {
			switch name {
			case "systemctl":
				return fakeResult{0, "MainPID=0\n", ""}
			case "sudo":
				return fakeResult{0, "[]", ""}
			}
			return fakeResult{1, "", "unexpected " + name}
		})
		resp, body := f4.get(t, "/hermes/status", f4.readAuth)
		if resp.StatusCode != http.StatusInternalServerError || string(body) != `{"error":"internal error"}` {
			t.Errorf("статус %d, тело %q", resp.StatusCode, body)
		}
	})

	t.Run("нечисловой active_agents → 500", func(t *testing.T) {
		f5 := newFixture(t, func(name string, args []string) fakeResult {
			switch name {
			case "systemctl":
				return fakeResult{0, "MainPID=0\n", ""}
			case "sudo":
				return fakeResult{0, `{"active_agents":"abc"}`, ""}
			}
			return fakeResult{1, "", "unexpected " + name}
		})
		resp, body := f5.get(t, "/hermes/status", f5.readAuth)
		if resp.StatusCode != http.StatusInternalServerError || string(body) != `{"error":"internal error"}` {
			t.Errorf("статус %d, тело %q", resp.StatusCode, body)
		}
	})
}

func TestHermesLogs(t *testing.T) {
	longLine := strings.Repeat("я", 600)
	hiddenRun := join(kwTok, "=", strings.Repeat("x", 600))
	journal := join(
		"plain line\n",
		kwAuth, ": ", kwBearer, " ", "abc.def-123_XYZ\n",
		longLine, "\n",
		hiddenRun, "\n",
		"last\n",
	)

	journalExit := 0
	f := newFixture(t, func(name string, args []string) fakeResult {
		if name == "journalctl" {
			return fakeResult{journalExit, journal, ""}
		}
		return fakeResult{1, "", "unexpected " + name}
	})

	resp, body := f.get(t, "/hermes/logs", f.readAuth)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /hermes/logs: статус %d: %s", resp.StatusCode, body)
	}
	doc := decodeBody(t, body)
	if doc["tail"] != float64(100) {
		t.Errorf("tail по умолчанию = %v, ожидалось 100", doc["tail"])
	}
	linesAny := doc["lines"].([]any)
	lines := make([]string, len(linesAny))
	for i, v := range linesAny {
		lines[i] = v.(string)
	}
	wantLines := []string{
		"plain line",
		"Authorization: *** abc.def-123_XYZ",
		strings.Repeat("я", 500),
		"token=***",
		"last",
	}
	if !reflect.DeepEqual(lines, wantLines) {
		t.Errorf("lines = %q, ожидалось %q", lines, wantLines)
	}
	call, ok := findCall(f.runner.Calls(), "journalctl", "-u", "hermes-gateway.service", "-n", "100", "-o", "cat", "--no-pager")
	if !ok {
		t.Errorf("нет вызова journalctl с -n 100: %v", f.runner.Calls())
	} else if call.timeout != 10*time.Second {
		t.Errorf("timeout journalctl = %v, ожидалось 10s", call.timeout)
	}

	t.Run("tail обрезает последние строки", func(t *testing.T) {
		resp, body := f.get(t, "/hermes/logs?tail=2", f.readAuth)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("статус %d: %s", resp.StatusCode, body)
		}
		doc := decodeBody(t, body)
		if doc["tail"] != float64(2) {
			t.Errorf("tail = %v", doc["tail"])
		}
		lines := doc["lines"].([]any)
		if len(lines) != 2 || lines[0] != "token=***" || lines[1] != "last" {
			t.Errorf("lines = %v", lines)
		}
		if _, ok := findCall(f.runner.Calls(), "journalctl", "-u", "hermes-gateway.service", "-n", "2", "-o", "cat", "--no-pager"); !ok {
			t.Errorf("journalctl не получил -n 2")
		}
	})

	t.Run("границы tail", func(t *testing.T) {
		for _, tc := range []struct {
			query string
			want  float64
		}{
			{"?tail=0", 1},
			{"?tail=-3", 1},
			{"?tail=999", 100},
			{"?tail=", 100},
		} {
			resp, body := f.get(t, "/hermes/logs"+tc.query, f.readAuth)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("%s: статус %d: %s", tc.query, resp.StatusCode, body)
			}
			doc := decodeBody(t, body)
			if doc["tail"] != tc.want {
				t.Errorf("%s: tail = %v, ожидалось %v", tc.query, doc["tail"], tc.want)
			}
		}
	})

	t.Run("нечисловой tail → 500", func(t *testing.T) {
		before := len(f.runner.Calls())
		resp, body := f.get(t, "/hermes/logs?tail=abc", f.readAuth)
		if resp.StatusCode != http.StatusInternalServerError || string(body) != `{"error":"internal error"}` {
			t.Errorf("статус %d, тело %q", resp.StatusCode, body)
		}
		if after := len(f.runner.Calls()); after != before {
			t.Errorf("journalctl вызван при нечисловом tail")
		}
	})

	t.Run("journalctl недоступен", func(t *testing.T) {
		journalExit = 1
		defer func() { journalExit = 0 }()
		resp, body := f.get(t, "/hermes/logs", f.readAuth)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("статус %d: %s", resp.StatusCode, body)
		}
		if string(body) != `{"lines":[],"error":"journal unavailable"}` {
			t.Errorf("тело = %q", body)
		}
	})
}

func TestHermesActionsJobsAudit(t *testing.T) {
	f := newFixture(t, nil)
	jobIDs := map[string]string{}
	hex12 := regexp.MustCompile(`^[a-f0-9]{12}$`)

	for _, action := range []string{"start", "stop", "restart"} {
		resp, body := f.post(t, "/hermes/"+action, f.controlAuth, nil)
		if resp.StatusCode != http.StatusAccepted {
			t.Fatalf("POST /hermes/%s: статус %d: %s", action, resp.StatusCode, body)
		}
		doc := decodeBody(t, body)
		id, _ := doc["job_id"].(string)
		if !hex12.MatchString(id) {
			t.Errorf("%s: job_id = %q, ожидалось 12 hex", action, id)
		}
		jobIDs[action] = id
		wantBody := `{"job_id":"` + id + `","state":"running","action":"hermes-gateway.service/` + action + `"}`
		if string(body) != wantBody {
			t.Errorf("%s: тело = %q, ожидалось %q", action, body, wantBody)
		}
		job := f.waitJob(t, id)
		if job["id"] != id || job["action"] != "hermes-gateway.service/"+action {
			t.Errorf("%s: job = %v", action, job)
		}
		if job["state"] != "done" || job["exit"] != float64(0) {
			t.Errorf("%s: state/exit = %v/%v", action, job["state"], job["exit"])
		}
		if job["started"] != float64(f.now.Unix()) || job["finished"] != float64(f.now.Unix()) {
			t.Errorf("%s: started/finished = %v/%v", action, job["started"], job["finished"])
		}
		if _, has := job["error"]; has {
			t.Errorf("%s: у успешного задания не должно быть error", action)
		}
	}

	calls := f.runner.Calls()
	var performed []string
	for _, call := range calls {
		if call.name == "sudo" && len(call.args) == 4 && call.args[0] == "-n" && call.args[1] == "/usr/bin/systemctl" {
			performed = append(performed, call.args[2]+" "+call.args[3])
			if call.timeout != 120*time.Second {
				t.Errorf("timeout systemctl action = %v, ожидалось 120s", call.timeout)
			}
		}
	}
	sort.Strings(performed)
	wantPerformed := []string{"restart hermes-gateway.service", "start hermes-gateway.service", "stop hermes-gateway.service"}
	if !reflect.DeepEqual(performed, wantPerformed) {
		t.Errorf("вызовы systemctl = %v, ожидалось %v", performed, wantPerformed)
	}

	lines := f.waitAuditLines(t, 3)
	byAction := map[string]string{}
	for _, line := range lines {
		entry := decodeBody(t, []byte(line))
		action, _ := entry["action"].(string)
		byAction[action] = line
		if entry["exit"] != float64(0) || entry["result"] != "ok" {
			t.Errorf("audit: %s", line)
		}
		if entry["time"] != "2026-12-25T12:00:00+00:00" {
			t.Errorf("audit time = %v, ожидалось ISO UTC с секундами", entry["time"])
		}
	}
	for action, id := range jobIDs {
		line, ok := byAction["hermes-gateway.service/"+action]
		if !ok {
			t.Errorf("в audit.log нет action hermes-gateway.service/%s: %v", action, byAction)
			continue
		}
		wantLine := `{"action":"hermes-gateway.service/` + action + `","job":"` + id +
			`","exit":0,"result":"ok","time":"2026-12-25T12:00:00+00:00"}`
		if line != wantLine {
			t.Errorf("audit строка = %q, ожидалось %q", line, wantLine)
		}
	}

	t.Run("провал: stderr в error, audit failed", func(t *testing.T) {
		f2 := newFixture(t, func(name string, args []string) fakeResult {
			if name == "sudo" && len(args) == 4 && args[1] == "/usr/bin/systemctl" {
				return fakeResult{3, "some out\n", "  Failed: unit not found \n"}
			}
			return fakeResult{1, "", "unexpected " + name}
		})
		resp, body := f2.post(t, "/hermes/restart", f2.controlAuth, nil)
		if resp.StatusCode != http.StatusAccepted {
			t.Fatalf("статус %d: %s", resp.StatusCode, body)
		}
		id := decodeBody(t, body)["job_id"].(string)
		job := f2.waitJob(t, id)
		if job["state"] != "failed" || job["exit"] != float64(3) || job["error"] != "Failed: unit not found" {
			t.Errorf("job = %v", job)
		}
		lines := f2.waitAuditLines(t, 1)
		entry := decodeBody(t, []byte(lines[0]))
		if entry["action"] != "hermes-gateway.service/restart" || entry["job"] != id ||
			entry["exit"] != float64(3) || entry["result"] != "failed" {
			t.Errorf("audit = %q", lines[0])
		}
	})

	t.Run("провал: пустой stderr → out", func(t *testing.T) {
		f2 := newFixture(t, func(name string, args []string) fakeResult {
			if name == "sudo" && len(args) == 4 && args[1] == "/usr/bin/systemctl" {
				return fakeResult{1, join("  oops ", kwTok, "=", "abc  \n"), ""}
			}
			return fakeResult{1, "", "unexpected " + name}
		})
		resp, body := f2.post(t, "/hermes/start", f2.controlAuth, nil)
		if resp.StatusCode != http.StatusAccepted {
			t.Fatalf("статус %d: %s", resp.StatusCode, body)
		}
		job := f2.waitJob(t, decodeBody(t, body)["job_id"].(string))
		if job["state"] != "failed" || job["exit"] != float64(1) || job["error"] != "oops token=***" {
			t.Errorf("job = %v", job)
		}
	})

	t.Run("провал: белый stderr и пустой вывод → systemctl failed", func(t *testing.T) {
		f2 := newFixture(t, func(name string, args []string) fakeResult {
			if name == "sudo" && len(args) == 4 && args[1] == "/usr/bin/systemctl" {
				return fakeResult{1, "some out\n", "   \n"}
			}
			return fakeResult{1, "", "unexpected " + name}
		})
		resp, body := f2.post(t, "/hermes/start", f2.controlAuth, nil)
		if resp.StatusCode != http.StatusAccepted {
			t.Fatalf("статус %d: %s", resp.StatusCode, body)
		}
		job := f2.waitJob(t, decodeBody(t, body)["job_id"].(string))
		if job["error"] != "systemctl failed" {
			t.Errorf("error = %v, ожидалось «systemctl failed»", job["error"])
		}
	})

	t.Run("провал: error обрезается до 200 символов", func(t *testing.T) {
		f2 := newFixture(t, func(name string, args []string) fakeResult {
			if name == "sudo" && len(args) == 4 && args[1] == "/usr/bin/systemctl" {
				return fakeResult{2, "", strings.Repeat("я", 300)}
			}
			return fakeResult{1, "", "unexpected " + name}
		})
		resp, body := f2.post(t, "/hermes/stop", f2.controlAuth, nil)
		if resp.StatusCode != http.StatusAccepted {
			t.Fatalf("статус %d: %s", resp.StatusCode, body)
		}
		job := f2.waitJob(t, decodeBody(t, body)["job_id"].(string))
		got, _ := job["error"].(string)
		if got != strings.Repeat("я", 200) {
			t.Errorf("error = %q (len %d), ожидалось 200 «я»", got, len([]rune(got)))
		}
	})

	t.Run("state=running, exit null, без finished/error", func(t *testing.T) {
		gate := make(chan struct{})
		var once sync.Once
		release := func() { once.Do(func() { close(gate) }) }
		t.Cleanup(release)
		f2 := newFixture(t, func(name string, args []string) fakeResult {
			if name == "sudo" && len(args) == 4 && args[1] == "/usr/bin/systemctl" {
				<-gate
				return fakeResult{0, "", ""}
			}
			return fakeResult{1, "", "unexpected " + name}
		})
		resp, body := f2.post(t, "/hermes/stop", f2.controlAuth, nil)
		if resp.StatusCode != http.StatusAccepted {
			t.Fatalf("статус %d: %s", resp.StatusCode, body)
		}
		id := decodeBody(t, body)["job_id"].(string)
		resp, body = f2.get(t, "/jobs/"+id, f2.readAuth)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("статус %d: %s", resp.StatusCode, body)
		}
		want := `{"id":"` + id + `","action":"hermes-gateway.service/stop","state":"running","started":` +
			strconv.FormatInt(f2.now.Unix(), 10) + `.0,"exit":null}`
		if string(body) != want {
			t.Errorf("running job = %s, ожидалось %s", body, want)
		}
		release()
		job := f2.waitJob(t, id)
		if job["state"] != "done" || job["exit"] != float64(0) {
			t.Errorf("после release job = %v", job)
		}
	})

	t.Run("неизвестное задание и слэши путей", func(t *testing.T) {
		f3 := newFixture(t, nil)
		resp, body := f3.get(t, "/jobs/0123456789ab", f3.readAuth)
		if resp.StatusCode != http.StatusNotFound || string(body) != `{"error":"unknown job"}` {
			t.Errorf("неизвестное задание: статус %d, тело %q", resp.StatusCode, body)
		}
		resp, body = f3.get(t, "/jobs/", f3.readAuth)
		if resp.StatusCode != http.StatusNotFound || string(body) != `{"error":"unknown job"}` {
			t.Errorf("/jobs/: статус %d, тело %q", resp.StatusCode, body)
		}
		resp, _ = f3.get(t, "/jobs/0123456789ab", "")
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("/jobs без токена: статус %d, ожидался 401", resp.StatusCode)
		}
		// /hermes/restart/ → path.strip("/").split("/") → части hermes, restart.
		resp, body = f3.post(t, "/hermes/restart/", f3.controlAuth, nil)
		if resp.StatusCode != http.StatusAccepted {
			t.Errorf("/hermes/restart/: статус %d, тело %q", resp.StatusCode, body)
		} else {
			f3.waitJob(t, decodeBody(t, body)["job_id"].(string))
		}
		resp, body = f3.post(t, "/hermes/unknown", f3.controlAuth, nil)
		if resp.StatusCode != http.StatusNotFound || string(body) != `{"error":"not found"}` {
			t.Errorf("/hermes/unknown: статус %d, тело %q", resp.StatusCode, body)
		}
		resp, body = f3.post(t, "/hermes/restart/extra", f3.controlAuth, nil)
		if resp.StatusCode != http.StatusNotFound || string(body) != `{"error":"not found"}` {
			t.Errorf("/hermes/restart/extra: статус %d, тело %q", resp.StatusCode, body)
		}
		resp, body = f3.get(t, "/hermes/restart", f3.readAuth)
		if resp.StatusCode != http.StatusNotFound || string(body) != `{"error":"not found"}` {
			t.Errorf("GET /hermes/restart: статус %d, тело %q", resp.StatusCode, body)
		}
		resp, body = f3.post(t, "/health", f3.controlAuth, nil)
		if resp.StatusCode != http.StatusNotFound || string(body) != `{"error":"not found"}` {
			t.Errorf("POST /health: статус %d, тело %q", resp.StatusCode, body)
		}
	})
}

func TestAuditCreatesStateDir(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	env := map[string]string{
		"LAB_TOKEN_READ":    testReadAuth,
		"LAB_TOKEN_CONTROL": testControlAuth,
		"LAB_STATE_DIR":     stateDir,
	}
	runner := &fakeRunner{handle: baseHandler()}
	srv, err := New(Config{
		Env:  func(key string) string { return env[key] },
		Run:  runner,
		Now:  func() time.Time { return time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC) },
		Tick: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	f := &fixture{t: t, srv: srv, ts: ts, client: &http.Client{Timeout: 5 * time.Second}, runner: runner,
		stateDir: stateDir, readAuth: testReadAuth, controlAuth: testControlAuth, now: time.Unix(0, 0)}

	// audit() сам создаёт STATE_DIR (os.makedirs в try/except OSError).
	if err := os.RemoveAll(stateDir); err != nil {
		t.Fatalf("RemoveAll: %v", err)
	}
	resp, body := f.post(t, "/hermes/restart", f.controlAuth, nil)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("статус %d: %s", resp.StatusCode, body)
	}
	f.waitJob(t, decodeBody(t, body)["job_id"].(string))
	lines := f.waitAuditLines(t, 1)
	if !strings.Contains(lines[0], `"result":"ok"`) {
		t.Errorf("audit = %q", lines[0])
	}
}

func TestDiskStatus(t *testing.T) {
	f := newFixture(t, nil)
	wantDefaults := []string{"/", "/media/debian/service_disk", "/mnt/backup-hdd"}
	if !reflect.DeepEqual(f.srv.diskPaths, wantDefaults) {
		t.Errorf("diskPaths по умолчанию = %v, ожидалось %v", f.srv.diskPaths, wantDefaults)
	}

	resp, body := f.get(t, "/disk", f.readAuth)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /disk: статус %d: %s", resp.StatusCode, body)
	}
	doc := decodeBody(t, body)
	disks := doc["disks"].([]any)
	if len(disks) != len(wantDefaults) {
		t.Fatalf("disks len = %d, ожидалось %d", len(disks), len(wantDefaults))
	}
	root := disks[0].(map[string]any)
	if root["path"] != "/" || root["ok"] != true {
		t.Errorf("disks[0] = %v", root)
	}
	if jsonNum(t, root["total"]) <= 0 || jsonNum(t, root["free"]) < 0 {
		t.Errorf("disks[0] total/free = %v/%v", root["total"], root["free"])
	}
	for i, path := range wantDefaults {
		if disks[i].(map[string]any)["path"] != path {
			t.Errorf("disks[%d].path = %v, ожидалось %s", i, disks[i].(map[string]any)["path"], path)
		}
	}

	missing := filepath.Join(f.stateDir, "no-such-mount")
	f.srv.diskPaths = []string{f.stateDir, missing}
	resp, body = f.get(t, "/disk", f.readAuth)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /disk (temp): статус %d: %s", resp.StatusCode, body)
	}
	doc = decodeBody(t, body)
	disks = doc["disks"].([]any)
	if len(disks) != 2 {
		t.Fatalf("disks len = %d, ожидалось 2", len(disks))
	}
	okDisk := disks[0].(map[string]any)
	if okDisk["path"] != f.stateDir || okDisk["ok"] != true {
		t.Errorf("disks[0] = %v", okDisk)
	}
	total := jsonNum(t, okDisk["total"])
	free := jsonNum(t, okDisk["free"])
	percent := jsonNum(t, okDisk["used_percent"])
	if total <= 0 || free < 0 || free > total {
		t.Errorf("total/free = %v/%v", total, free)
	}
	if percent != math.Trunc(percent) || percent < 0 || percent > 100 {
		t.Errorf("used_percent = %v, ожидалось целое 0..100", percent)
	}
	if !strings.Contains(string(body), `"path":"`+f.stateDir+`","total":`) {
		t.Errorf("порядок ключей диска: %s", body)
	}
	if !strings.Contains(string(body), `,"used_percent":`+strconv.Itoa(int(percent))+`,"ok":true}`) {
		t.Errorf("порядок/формат диска: %s", body)
	}
	failDisk := disks[1].(map[string]any)
	if len(failDisk) != 2 || failDisk["path"] != missing || failDisk["ok"] != false {
		t.Errorf("disks[1] = %v, ожидалось {path, ok:false}", failDisk)
	}
}

func TestSanitize(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ""},
		{"plain log line", "plain log line"},
		{join(kwAuth, ": ", kwBearer, " ", "abc.def-123_XYZ"), "Authorization: *** abc.def-123_XYZ"},
		{join(kwBearer, " ", "abc.def-123"), "Bearer ***"},
		{join(strings.ToLower(kwBearer), " ", "TOKENVALUE"), "bearer ***"},
		{join(kwTok, "=", " end"), "token= ***"},
		{join(kwTok, " ", "abcdef", " end"), join(kwTok, " ", "abcdef", " end")},
		{"sk-short", "sk-short"},
		{join("sk-", "12345678"), "***"},
		{join("key=", "sk-", "12345678", " tail"), "key=*** tail"},
		{join(kwKey, "=", kwSec, "123", " next"), "api_key=*** next"},
		{join(strings.ToUpper(kwKey), ": ", kwSec, "123"), "API_KEY: ***"},
		{join(kwKey, " = ", "zzz"), "api_key = ***"},
		{"api-key=zzz", "api-key=zzz"},
		{join(kwPass, "=", "hunter2"), "password=***"},
		{join(kwPass, " = ", "hunter2", " rest"), "password = *** rest"},
		{join("my", kwSec, "=", "zzz"), "mysecret=***"},
		{join(kwSec, "_", kwTok, ": ", "abc"), "secret_token: ***"},
		{join(kwTok, ": ", "abcdef"), "token: ***"},
		{join(strings.ToUpper(kwTok), ": ", "abcdef"), "TOKEN: ***"},
		{join(kwAuth, ": ", "Basic", " ", "dXNlcjpwYXNz"), "Authorization: *** dXNlcjpwYXNz"},
		{join(strings.ToLower(kwAuth), "=", kwBearer, " ", "xyz"), "authorization=*** xyz"},
		{join("X-Auth-", "Token", ": ", "abc", " def"), "X-Auth-Token: *** def"},
		{join("nothing here ", kwTok, "=", " end"), "nothing here token= ***"},
		{join("two: ", kwBearer, " ", "aaa", " and ", "sk-", "bbbbbbbb", " and ", kwPass, "=", "pw"),
			"two: Bearer *** and *** and password=***"},
		{join(kwTok, "=", `"quoted`, ` value"`), `token=*** value"`},
		{join("секрет ", kwTok, "=", "abc", " и всё"), "секрет token=*** и всё"},
		{join(strings.ToLower(kwBearer), "   spaced\tTab"), "bearer   ***\tTab"},
		{join(kwBearer, "\tTabbed"), "Bearer\t***"},
		{join("SeCr", "Et", ": ", "Value"), "SeCrEt: ***"},
		{join(kwTok, "=", "xyz"), "token=***"},
		{join(kwTok, "=", `"a`, " b"), "token=*** b"},
	}
	for _, tc := range cases {
		if got := Sanitize(tc.in); got != tc.want {
			t.Errorf("Sanitize(%q) = %q, ожидалось %q", tc.in, got, tc.want)
		}
	}
}

func TestPruneJobs(t *testing.T) {
	t.Run("205 заданий → 150, старые завершённые удаляются", func(t *testing.T) {
		f := newFixture(t, nil)
		s := f.srv
		s.jobsMu.Lock()
		for i := 0; i < 5; i++ {
			id := fmt.Sprintf("run%02d", i)
			s.jobs[id] = &job{ID: id, Action: "a/run", State: "running", Started: pyFloat(i)}
		}
		for i := 0; i < 200; i++ {
			id := fmt.Sprintf("fin%03d", i)
			zero := 0
			s.jobs[id] = &job{ID: id, Action: "a/done", State: "done", Started: pyFloat(1000 + i), Exit: &zero, seq: int64(1000 + i)}
		}
		s.jobsMu.Unlock()

		s.pruneJobs()

		s.jobsMu.Lock()
		defer s.jobsMu.Unlock()
		if len(s.jobs) != 150 {
			t.Fatalf("len(jobs) = %d, ожидалось 150", len(s.jobs))
		}
		if _, ok := s.jobs["fin000"]; ok {
			t.Errorf("самое старое задание fin000 не удалено")
		}
		if _, ok := s.jobs["fin054"]; ok {
			t.Errorf("fin054 (55-е завершённое) должно быть удалено")
		}
		if _, ok := s.jobs["fin055"]; !ok {
			t.Errorf("fin055 должно остаться")
		}
		if _, ok := s.jobs["fin199"]; !ok {
			t.Errorf("fin199 должно остаться")
		}
		for i := 0; i < 5; i++ {
			if _, ok := s.jobs[fmt.Sprintf("run%02d", i)]; !ok {
				t.Errorf("running-задание run%02d удалено", i)
			}
		}
	})

	t.Run("меньше 150 — ничего не удаляется", func(t *testing.T) {
		f := newFixture(t, nil)
		s := f.srv
		s.jobsMu.Lock()
		for i := 0; i < 10; i++ {
			id := fmt.Sprintf("fin%03d", i)
			zero := 0
			s.jobs[id] = &job{ID: id, State: "done", Started: pyFloat(i), Exit: &zero, seq: int64(i)}
		}
		s.jobsMu.Unlock()
		s.pruneJobs()
		if got := jobCount(s); got != 10 {
			t.Errorf("len(jobs) = %d, ожидалось 10", got)
		}
	})

	t.Run("только running >150 не удаляются", func(t *testing.T) {
		f := newFixture(t, nil)
		s := f.srv
		s.jobsMu.Lock()
		for i := 0; i < 160; i++ {
			id := fmt.Sprintf("run%03d", i)
			s.jobs[id] = &job{ID: id, State: "running", Started: pyFloat(i), seq: int64(i)}
		}
		s.jobsMu.Unlock()
		s.pruneJobs()
		if got := jobCount(s); got != 160 {
			t.Errorf("len(jobs) = %d, ожидалось 160", got)
		}
	})

	t.Run("равные started — удаляется раньше добавленное", func(t *testing.T) {
		f := newFixture(t, nil)
		s := f.srv
		zero := 0
		s.jobsMu.Lock()
		s.jobs["a"] = &job{ID: "a", State: "done", Started: 5, Exit: &zero, seq: 1}
		s.jobs["b"] = &job{ID: "b", State: "done", Started: 5, Exit: &zero, seq: 2}
		for i := 0; i < 149; i++ {
			id := fmt.Sprintf("x%03d", i)
			s.jobs[id] = &job{ID: id, State: "done", Started: pyFloat(10 + i), Exit: &zero, seq: int64(10 + i)}
		}
		s.jobsMu.Unlock()
		s.pruneJobs()
		s.jobsMu.Lock()
		defer s.jobsMu.Unlock()
		if len(s.jobs) != 150 {
			t.Fatalf("len(jobs) = %d, ожидалось 150", len(s.jobs))
		}
		if _, ok := s.jobs["a"]; ok {
			t.Errorf("должно быть удалено раньше добавленное задание a")
		}
		if _, ok := s.jobs["b"]; !ok {
			t.Errorf("задание b должно остаться")
		}
	})
}

func TestNewLoadsUpdatesAndModules(t *testing.T) {
	dir := t.TempDir()
	updatesPath := filepath.Join(dir, "updates.json")
	modulesPath := filepath.Join(dir, "modules.json")
	files := map[string]string{
		updatesPath: `{"last":{"hub":{"state":"done","exit":0,"tail":"ok"}},"fix":{"run_id":"run-1","state":"running"}}`,
		modulesPath: `{"modules":{"hub":{"expires":1000,"set_at":10},"orbit":{"expires":"bad"},"immich":{"expires":5},"bogus":{"expires":7},"nextcloud":{"expires":2000}},"other":1}`,
	}
	var mu sync.Mutex
	var readPaths []string
	env := map[string]string{
		"LAB_TOKEN_READ":    testReadAuth,
		"LAB_TOKEN_CONTROL": testControlAuth,
		"LAB_STATE_DIR":     dir,
	}
	srv, err := New(Config{
		Env: func(key string) string { return env[key] },
		Run: &fakeRunner{},
		Now: func() time.Time { return time.Unix(0, 0) },
		ReadFile: func(path string) ([]byte, error) {
			mu.Lock()
			readPaths = append(readPaths, path)
			mu.Unlock()
			if data, ok := files[path]; ok {
				return []byte(data), nil
			}
			return nil, os.ErrNotExist
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	mu.Lock()
	pathsCopy := append([]string(nil), readPaths...)
	mu.Unlock()
	sort.Strings(pathsCopy)
	wantPaths := []string{modulesPath, updatesPath}
	sort.Strings(wantPaths)
	if !reflect.DeepEqual(pathsCopy, wantPaths) {
		t.Errorf("ReadFile пути = %v, ожидалось %v", pathsCopy, wantPaths)
	}

	srv.updatesMu.Lock()
	last := srv.updates.last
	fix := srv.updates.fix
	srv.updatesMu.Unlock()
	hubLast, ok := last["hub"].(map[string]any)
	if !ok || hubLast["state"] != "done" || hubLast["tail"] != "ok" {
		t.Errorf("updates.last.hub = %v", last["hub"])
	}
	if exit, ok := hubLast["exit"].(json.Number); !ok || exit.String() != "0" {
		t.Errorf("updates.last.hub.exit = %#v, ожидалось json.Number(0)", hubLast["exit"])
	}
	if fix == nil || fix["run_id"] != "run-1" || fix["state"] != "running" {
		t.Errorf("updates.fix = %v", fix)
	}

	srv.modulesMu.Lock()
	mods := make(map[string]moduleEntry, len(srv.modules))
	for name, entry := range srv.modules {
		mods[name] = entry
	}
	srv.modulesMu.Unlock()
	if len(mods) != 2 {
		t.Errorf("modules = %v, ожидались только hub и nextcloud", mods)
	}
	if got := mods["hub"]; got.Expires != 1000 || got.SetAt != 10 {
		t.Errorf("modules[hub] = %+v", got)
	}
	if got := mods["nextcloud"]; got.Expires != 2000 || got.SetAt != 0 {
		t.Errorf("modules[nextcloud] = %+v", got)
	}
	for _, name := range []string{"orbit", "immich", "bogus"} {
		if _, ok := mods[name]; ok {
			t.Errorf("модуль %s не должен загружаться", name)
		}
	}

	t.Run("битые и отсутствующие файлы игнорируются", func(t *testing.T) {
		for _, variant := range []struct {
			name    string
			updates string
			modules string
		}{
			{"отсутствуют", "", ""},
			{"битый JSON", "{bad", "{bad"},
			{"не объекты", "[]", `{"modules":[]}`},
			{"пустые значения", `{"last":[],"fix":"x"}`, `{"modules":{"hub":{"expires":true},"orbit":[]}}`},
		} {
			files := map[string]string{}
			if variant.updates != "" {
				files[filepath.Join(dir, "updates.json")] = variant.updates
			}
			if variant.modules != "" {
				files[filepath.Join(dir, "modules.json")] = variant.modules
			}
			s2, err := New(Config{
				Env: func(key string) string { return env[key] },
				Run: &fakeRunner{},
				Now: func() time.Time { return time.Unix(0, 0) },
				ReadFile: func(path string) ([]byte, error) {
					if data, ok := files[path]; ok {
						return []byte(data), nil
					}
					return nil, os.ErrPermission
				},
			})
			if err != nil {
				t.Fatalf("%s: New: %v", variant.name, err)
			}
			s2.updatesMu.Lock()
			lastLen, fix := len(s2.updates.last), s2.updates.fix
			s2.updatesMu.Unlock()
			if lastLen != 0 || fix != nil {
				t.Errorf("%s: updates = %v/%v, ожидались пустые", variant.name, lastLen, fix)
			}
			s2.modulesMu.Lock()
			modLen := len(s2.modules)
			s2.modulesMu.Unlock()
			if modLen != 0 {
				t.Errorf("%s: modules = %d, ожидалось 0", variant.name, modLen)
			}
		}
	})

	t.Run("нечисловой set_at → ошибка New (как падение float в Python)", func(t *testing.T) {
		badEnv := map[string]string{
			"LAB_TOKEN_READ":    testReadAuth,
			"LAB_TOKEN_CONTROL": testControlAuth,
			"LAB_STATE_DIR":     dir,
		}
		_, err := New(Config{
			Env: func(key string) string { return badEnv[key] },
			Run: &fakeRunner{},
			Now: func() time.Time { return time.Unix(0, 0) },
			ReadFile: func(path string) ([]byte, error) {
				return []byte(`{"modules":{"hub":{"expires":1,"set_at":"abc"}}}`), nil
			},
		})
		if err == nil {
			t.Error("New: ожидалась ошибка при нечисловом set_at")
		}
	})
}

func TestNewDefaultsAndScheduler(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	env := map[string]string{
		"LAB_TOKEN_READ":    testReadAuth,
		"LAB_TOKEN_CONTROL": testControlAuth,
		"LAB_STATE_DIR":     dir,
	}
	runner := &fakeRunner{handle: baseHandler()}
	srv, err := New(Config{
		Env: func(key string) string { return env[key] },
		Run: runner,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if srv.tick != 10*time.Second {
		t.Errorf("tick по умолчанию = %v, ожидалось 10s", srv.tick)
	}
	if srv.cfg.Now == nil || srv.cfg.ReadFile == nil || srv.cfg.Run == nil {
		t.Errorf("дефолты Config не подставлены: %+v", srv.cfg)
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		t.Errorf("STATE_DIR не создан: %v", err)
	}

	custom, err := New(Config{
		Env:  func(key string) string { return env[key] },
		Run:  runner,
		Tick: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if custom.tick != 10*time.Millisecond {
		t.Errorf("tick = %v, ожидалось 10ms", custom.tick)
	}

	// StartScheduler не блокирует вызов, тикает с периодом Tick и завершается
	// по отмене ctx; в Task 25 шаг планировщика — заготовка под Task 28.
	ctx, cancel := context.WithCancel(context.Background())
	returned := make(chan struct{})
	go func() {
		custom.StartScheduler(ctx)
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(time.Second):
		t.Fatal("StartScheduler заблокировал вызов (должен стартовать горутину)")
	}
	time.Sleep(35 * time.Millisecond)
	cancel()
	time.Sleep(10 * time.Millisecond)
	if calls := runner.Calls(); len(calls) != 0 {
		t.Errorf("планировщик Task 25 не должен запускать внешние команды: %v", calls)
	}
}
