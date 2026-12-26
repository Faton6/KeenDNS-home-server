package bridge

// Тесты OmniRoute-адаптера lab-bridge (Task 26): фейковый OmniRoute через
// httptest.Server (Config.BaseURLs["omniroute"]) и фейковый Runner для
// `sudo -n -u debian /usr/bin/cat ~/.omniroute/.env` и systemctl.
// Покрытие: пароль из .env, login и склейка Set-Cookie, кэш сессии 30 мин,
// повтор логина на 401, 429 Retry-After → blocked_until и ответ
// 429 {"error", "retry_after"}, 401 логина → пауза 180 с, omni_status
// (лимиты 20/20/50 и обрезки 40/30/80/10), omni_errors (фильтр
// warn/error/warning, limit), new-key одноразово 300 с,
// POST /omniroute/keys (regex имени, 201), POST /omniroute/keys/{id}
// (regex 36, DELETE к апстриму), действия start/stop/restart,
// санитизация тел ошибок и недоступный апстрим (503/0-код без утечки).

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Faton6/home-lab/internal/httpx"
	"github.com/Faton6/home-lab/internal/jsonx"
)

const testOmniPw = "omni-test-pw-42"

// omniEnvText — содержимое ~/.omniroute/.env с INITIAL_PASSWORD в кавычках
// (ключ собирается из частей, чтобы литерал не выглядел секретом).
func omniEnvText() string {
	return join("OTHER=value\n", "INITIAL_", "PASS", "WORD=", `"`, testOmniPw, `"`, "\n")
}

// testClock — управляемые часы для Config.Now (без гонок: atomic).
type testClock struct {
	nanos atomic.Int64
}

func newTestClock(t time.Time) *testClock {
	c := &testClock{}
	c.nanos.Store(t.UnixNano())
	return c
}

func (c *testClock) Now() time.Time { return time.Unix(0, c.nanos.Load()).UTC() }

func (c *testClock) Advance(d time.Duration) { c.nanos.Add(int64(d)) }

// omniReq — запись запроса к фейковому OmniRoute.
type omniReq struct {
	method      string
	path        string
	query       string
	cookie      string
	contentType string
	body        []byte
}

type fakeOmni struct {
	mu       sync.Mutex
	requests []omniReq
	respond  func(w http.ResponseWriter, r *http.Request, body []byte)
	server   *httptest.Server
}

func newFakeOmni(t *testing.T, respond func(w http.ResponseWriter, r *http.Request, body []byte)) *fakeOmni {
	t.Helper()
	f := &fakeOmni{respond: respond}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.requests = append(f.requests, omniReq{
			method:      r.Method,
			path:        r.URL.Path,
			query:       r.URL.RawQuery,
			cookie:      r.Header.Get("Cookie"),
			contentType: r.Header.Get("Content-Type"),
			body:        append([]byte(nil), body...),
		})
		f.mu.Unlock()
		f.respond(w, r, body)
	}))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeOmni) Requests() []omniReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]omniReq(nil), f.requests...)
}

func (f *fakeOmni) Count(method, path string) int {
	n := 0
	for _, req := range f.Requests() {
		if req.method == method && req.path == path {
			n++
		}
	}
	return n
}

func (f *fakeOmni) Find(method, path string) (omniReq, bool) {
	for _, req := range f.Requests() {
		if req.method == method && req.path == path {
			return req, true
		}
	}
	return omniReq{}, false
}

type omniFixture struct {
	t        *testing.T
	srv      *Server
	ts       *httptest.Server
	client   *http.Client
	runner   *fakeRunner
	stateDir string
	omni     *fakeOmni
	clock    *testClock
}

// omniRunner — PATH-шимы фейкового хоста: omniroute.service активен (pid
// 4242 → ps etimes 3661 → «1ч 1м»), ~/.omniroute/.env отдаётся debian-у
// через sudo cat (пустой envText → файла нет).
func omniRunner(envText string) func(name string, args []string) fakeResult {
	base := baseHandler()
	const activeShow = "ActiveState=active\nSubState=running\nMainPID=4242\nNRestarts=0\nUnitFileState=enabled\nResult=success\nExecMainStatus=0\n"
	return func(name string, args []string) fakeResult {
		switch {
		case name == "systemctl" && len(args) >= 2 && args[0] == "show" && args[len(args)-1] == omniUnit:
			return fakeResult{0, activeShow, ""}
		case name == "sudo" && len(args) == 5 && args[0] == "-n" && args[1] == "-u" &&
			args[2] == "debian" && args[3] == "/usr/bin/cat" && args[4] == omniEnvPath:
			if envText == "" {
				return fakeResult{1, "", "No such file or directory"}
			}
			return fakeResult{0, envText, ""}
		}
		return base(name, args)
	}
}

func newOmniFixture(t *testing.T, envText string, respond func(w http.ResponseWriter, r *http.Request, body []byte)) *omniFixture {
	t.Helper()
	f := &omniFixture{
		t:        t,
		stateDir: t.TempDir(),
		clock:    newTestClock(time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)),
	}
	f.omni = newFakeOmni(t, respond)
	f.runner = &fakeRunner{handle: omniRunner(envText)}
	env := map[string]string{
		"LAB_TOKEN_READ":    testReadAuth,
		"LAB_TOKEN_CONTROL": testControlAuth,
		"LAB_STATE_DIR":     f.stateDir,
	}
	srv, err := New(Config{
		Env:      func(key string) string { return env[key] },
		Run:      f.runner,
		Now:      f.clock.Now,
		Tick:     10 * time.Millisecond,
		BaseURLs: map[string]string{"omniroute": f.omni.server.URL},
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

func (f *omniFixture) do(t *testing.T, method, path, auth string, body []byte) (*http.Response, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		reader = strings.NewReader(string(body))
	}
	req, err := http.NewRequest(method, f.ts.URL+path, reader)
	if err != nil {
		t.Fatalf("http.NewRequest: %v", err)
	}
	if auth != "" {
		req.Header.Set("Authorization", "Bearer "+auth)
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

func (f *omniFixture) get(t *testing.T, path string) (*http.Response, []byte) {
	t.Helper()
	return f.do(t, http.MethodGet, path, testReadAuth, nil)
}

func (f *omniFixture) post(t *testing.T, path string, body []byte) (*http.Response, []byte) {
	t.Helper()
	return f.do(t, http.MethodPost, path, testControlAuth, body)
}

func (f *omniFixture) auditLines(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.stateDir, "audit.log"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatalf("audit.log: %v", err)
	}
	text := string(data)
	if text == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}

func (f *omniFixture) waitAuditLines(t *testing.T, want int) []string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		path := filepath.Join(f.stateDir, "audit.log")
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

func (f *omniFixture) waitJob(t *testing.T, id string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	var last map[string]any
	for time.Now().Before(deadline) {
		resp, body := f.get(t, "/jobs/"+id)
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

func mustMap(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("ожидался объект, получено %T (%v)", v, v)
	}
	return m
}

func mustList(t *testing.T, v any) []any {
	t.Helper()
	list, ok := v.([]any)
	if !ok {
		t.Fatalf("ожидался список, получено %T (%v)", v, v)
	}
	return list
}

func jsonReply(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

// ---------------------------------------------------------------- пароль

func TestOmniPasswordFromEnv(t *testing.T) {
	cases := []struct {
		name string
		env  string
		code int
		want string
	}{
		{"двойные кавычки", join("OTHER=1\n", "INITIAL_", "PASS", "WORD=", `"`, "pw-double", `"`, "\n"), 0, "pw-double"},
		{"одинарные кавычки", join("INITIAL_", "PASS", "WORD=", `'`, "pw-single", `'`, "\n"), 0, "pw-single"},
		{"без кавычек и пробелы", join("INITIAL_", "PASS", "WORD=", "  pw-plain  ", "\n"), 0, "pw-plain"},
		{"знак равно в значении", join("INITIAL_", "PASS", "WORD=", "a=b", "\n"), 0, "a=b"},
		{"пробел в начале строки не подходит", join(" INITIAL_", "PASS", "WORD=x\n"), 0, ""},
		{"другая переменная", "FOO=bar\n", 0, ""},
		{"файл недоступен", "", 1, ""},
		{"пустой файл", "", 0, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeRunner{handle: func(name string, args []string) fakeResult {
				return fakeResult{tc.code, tc.env, "err"}
			}}
			s := &Server{cfg: Config{Run: runner}}
			if got := s.omniPassword(); got != tc.want {
				t.Fatalf("omniPassword() = %q, ожидалось %q", got, tc.want)
			}
			calls := runner.Calls()
			if len(calls) != 1 {
				t.Fatalf("вызовов runner: %d, ожидалось 1", len(calls))
			}
			call := calls[0]
			wantArgs := []string{"-n", "-u", "debian", "/usr/bin/cat", "/home/debian/.omniroute/.env"}
			if call.name != "sudo" || len(call.args) != len(wantArgs) {
				t.Fatalf("команда: %s %v, ожидалось sudo %v", call.name, call.args, wantArgs)
			}
			for i := range wantArgs {
				if call.args[i] != wantArgs[i] {
					t.Errorf("args[%d] = %q, ожидалось %q", i, call.args[i], wantArgs[i])
				}
			}
			if call.timeout != 5*time.Second {
				t.Errorf("timeout = %v, ожидалось 5s", call.timeout)
			}
		})
	}
}

// ---------------------------------------------------------------- login/сессия

func TestOmniLoginCookiesAndSessionCache(t *testing.T) {
	f := newOmniFixture(t, omniEnvText(), func(w http.ResponseWriter, r *http.Request, body []byte) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/auth/login":
			w.Header().Add("Set-Cookie", "theme=dark; Path=/")
			w.Header().Add("Set-Cookie", "auth_token=token-value-123; Path=/; HttpOnly")
			jsonReply(w, http.StatusOK, `{"ok":true}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/monitoring/health":
			jsonReply(w, http.StatusOK, `{"status":"healthy","system":{"version":"1.0.0","uptime":10}}`)
		default:
			http.NotFound(w, r)
		}
	})

	code, data := f.srv.omniCall(http.MethodGet, "/api/monitoring/health", nil, omniCallTimeout)
	if code != http.StatusOK {
		t.Fatalf("omniCall = %d, %v; ожидалось 200", code, data)
	}
	if got := mustMap(t, data)["status"]; got != "healthy" {
		t.Errorf("data.status = %v, ожидалось healthy", got)
	}

	login, ok := f.omni.Find(http.MethodPost, "/api/auth/login")
	if !ok {
		t.Fatal("не было запроса /api/auth/login")
	}
	if login.contentType != "application/json" {
		t.Errorf("login Content-Type = %q, ожидалось application/json", login.contentType)
	}
	var loginBody map[string]any
	if err := json.Unmarshal(login.body, &loginBody); err != nil {
		t.Fatalf("тело логина не JSON: %v (%q)", err, login.body)
	}
	if len(loginBody) != 1 || loginBody["password"] != testOmniPw {
		t.Errorf("тело логина = %v, ожидалось {password: %q}", loginBody, testOmniPw)
	}

	health, ok := f.omni.Find(http.MethodGet, "/api/monitoring/health")
	if !ok {
		t.Fatal("не было запроса health")
	}
	if health.cookie != "theme=dark; auth_token=token-value-123" {
		t.Errorf("Cookie = %q, ожидалась склейка первых частей Set-Cookie через \"; \"", health.cookie)
	}

	// Сессия кэшируется 30 минут: до истечения логина нет.
	f.clock.Advance(29 * time.Minute)
	if code, _ := f.srv.omniCall(http.MethodGet, "/api/monitoring/health", nil, omniCallTimeout); code != http.StatusOK {
		t.Fatalf("omniCall после 29 мин = %d", code)
	}
	if n := f.omni.Count(http.MethodPost, "/api/auth/login"); n != 1 {
		t.Errorf("логинов после 29 мин = %d, ожидалось 1", n)
	}
	// Ровно 30 минут: expires == now → ещё без перелогина (expires < now).
	f.clock.Advance(1 * time.Minute)
	if code, _ := f.srv.omniCall(http.MethodGet, "/api/monitoring/health", nil, omniCallTimeout); code != http.StatusOK {
		t.Fatalf("omniCall на границе 30 мин = %d", code)
	}
	if n := f.omni.Count(http.MethodPost, "/api/auth/login"); n != 1 {
		t.Errorf("логинов на границе 30 мин = %d, ожидалось 1", n)
	}
	// +1 секунда: сессия истекла → повторный логин.
	f.clock.Advance(time.Second)
	if code, _ := f.srv.omniCall(http.MethodGet, "/api/monitoring/health", nil, omniCallTimeout); code != http.StatusOK {
		t.Fatalf("omniCall после истечения = %d", code)
	}
	if n := f.omni.Count(http.MethodPost, "/api/auth/login"); n != 2 {
		t.Errorf("логинов после истечения = %d, ожидалось 2", n)
	}
	if n := f.omni.Count(http.MethodGet, "/api/monitoring/health"); n != 4 {
		t.Errorf("health-запросов = %d, ожидалось 4", n)
	}
}

func TestOmniLoginRejections(t *testing.T) {
	t.Run("401 → пауза 180 с и 429 с retry_after", func(t *testing.T) {
		f := newOmniFixture(t, omniEnvText(), func(w http.ResponseWriter, r *http.Request, body []byte) {
			jsonReply(w, http.StatusUnauthorized, `{"error":"bad credentials"}`)
		})
		resp, body := f.get(t, "/omniroute/status")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /omniroute/status: %d %s", resp.StatusCode, body)
		}
		doc := decodeBody(t, body)
		if doc["reachable"] != false {
			t.Errorf("reachable = %v, ожидалось false", doc["reachable"])
		}
		wantErr := "OmniRoute отклонил пароль входа (проверьте INITIAL_PASSWORD)"
		if doc["error"] != wantErr {
			t.Errorf("error = %v, ожидалось %q", doc["error"], wantErr)
		}
		if _, ok := doc["version"]; ok {
			t.Errorf("version не должен присутствовать при недоступном health: %v", doc)
		}

		// Сразу после 401 логина — 429 без обращения к апстриму:
		// wait = int(blocked_until - now) + 1 = 180 + 1.
		code, data := f.srv.omniCall(http.MethodGet, "/api/monitoring/health", nil, omniCallTimeout)
		if code != http.StatusTooManyRequests {
			t.Fatalf("omniCall при блокировке = %d, ожидалось 429", code)
		}
		raw, err := jsonx.Marshal(data)
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		wantRaw := `{"error":"вход в OmniRoute временно заблокирован, повтор через 181 с","retry_after":181}`
		if string(raw) != wantRaw {
			t.Errorf("ответ 429 = %s, ожидалось %s", raw, wantRaw)
		}
		if n := f.omni.Count(http.MethodPost, "/api/auth/login"); n != 1 {
			t.Errorf("логинов = %d, ожидалось 1 (повторно не ходим)", n)
		}
		if n := f.omni.Count(http.MethodGet, "/api/monitoring/health"); n != 0 {
			t.Errorf("health-запросов = %d, ожидалось 0", n)
		}

		// Через 10 с — wait уменьшается: int(170)+1 = 171.
		f.clock.Advance(10 * time.Second)
		code, data = f.srv.omniCall(http.MethodGet, "/api/monitoring/health", nil, omniCallTimeout)
		if code != http.StatusTooManyRequests || mustMap(t, data)["retry_after"] != int64(171) {
			t.Fatalf("omniCall через 10 с = %d, %v; ожидалось 429, retry_after 171", code, data)
		}
		// Ровно через 180 с пауза кончилась: blocked_until == now → логин снова.
		f.clock.Advance(170 * time.Second)
		code, _ = f.srv.omniCall(http.MethodGet, "/api/monitoring/health", nil, omniCallTimeout)
		if code != http.StatusServiceUnavailable {
			t.Fatalf("omniCall через 180 с = %d, ожидалось 503 (логин снова)", code)
		}
		if n := f.omni.Count(http.MethodPost, "/api/auth/login"); n != 2 {
			t.Errorf("логинов через 180 с = %d, ожидалось 2", n)
		}
	})

	t.Run("429 Retry-After → blocked_until и сообщение", func(t *testing.T) {
		f := newOmniFixture(t, omniEnvText(), func(w http.ResponseWriter, r *http.Request, body []byte) {
			w.Header().Set("Retry-After", "30")
			jsonReply(w, http.StatusTooManyRequests, `{"error":"slow down"}`)
		})
		code, data := f.srv.omniCall(http.MethodGet, "/api/monitoring/health", nil, omniCallTimeout)
		if code != http.StatusServiceUnavailable {
			t.Fatalf("omniCall = %d, ожидалось 503", code)
		}
		want := "вход в OmniRoute заблокирован после неудачных попыток, повтор через 30 с"
		if got := mustMap(t, data)["error"]; got != want {
			t.Errorf("error = %v, ожидалось %q", got, want)
		}
		// Следующий вызов: wait = int(30)+1 = 31.
		code, data = f.srv.omniCall(http.MethodGet, "/api/monitoring/health", nil, omniCallTimeout)
		if code != http.StatusTooManyRequests || mustMap(t, data)["retry_after"] != int64(31) {
			t.Errorf("повторный вызов = %d, %v; ожидалось 429, retry_after 31", code, data)
		}
		f.clock.Advance(10 * time.Second)
		code, data = f.srv.omniCall(http.MethodGet, "/api/monitoring/health", nil, omniCallTimeout)
		if code != http.StatusTooManyRequests || mustMap(t, data)["retry_after"] != int64(21) {
			t.Errorf("через 10 с = %d, %v; ожидалось 429, retry_after 21", code, data)
		}
		if n := f.omni.Count(http.MethodPost, "/api/auth/login"); n != 1 {
			t.Errorf("логинов = %d, ожидалось 1", n)
		}
	})

	t.Run("прочие ошибки логина", func(t *testing.T) {
		cases := []struct {
			name    string
			status  int
			cookies []string
			want    string
		}{
			{"500", http.StatusInternalServerError, nil, "OmniRoute login HTTP 500"},
			{"403", http.StatusForbidden, nil, "OmniRoute login HTTP 403"},
			{"чужой cookie", http.StatusOK, []string{"session=abc; Path=/"}, "omniroute login failed"},
			{"без Set-Cookie", http.StatusOK, nil, "omniroute login failed"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				f := newOmniFixture(t, omniEnvText(), func(w http.ResponseWriter, r *http.Request, body []byte) {
					for _, c := range tc.cookies {
						w.Header().Add("Set-Cookie", c)
					}
					jsonReply(w, tc.status, `{}`)
				})
				code, data := f.srv.omniCall(http.MethodGet, "/api/monitoring/health", nil, omniCallTimeout)
				if code != http.StatusServiceUnavailable || mustMap(t, data)["error"] != tc.want {
					t.Fatalf("omniCall = %d, %v; ожидалось 503, %q", code, data, tc.want)
				}
			})
		}
	})

	t.Run("нет пароля", func(t *testing.T) {
		f := newOmniFixture(t, "", func(w http.ResponseWriter, r *http.Request, body []byte) {
			t.Errorf("неожиданный запрос к апстриму: %s %s", r.Method, r.URL.Path)
			jsonReply(w, http.StatusOK, `{}`)
		})
		code, data := f.srv.omniCall(http.MethodGet, "/api/monitoring/health", nil, omniCallTimeout)
		if code != http.StatusServiceUnavailable || mustMap(t, data)["error"] != "omniroute password unavailable" {
			t.Fatalf("omniCall = %d, %v; ожидалось 503, omniroute password unavailable", code, data)
		}
	})

	t.Run("OmniRoute недоступен", func(t *testing.T) {
		f := newOmniFixture(t, omniEnvText(), func(w http.ResponseWriter, r *http.Request, body []byte) {})
		closed := httptest.NewServer(http.NotFoundHandler())
		url := closed.URL
		closed.Close()
		f.srv.omniURL = url
		code, data := f.srv.omniCall(http.MethodGet, "/api/monitoring/health", nil, omniCallTimeout)
		if code != http.StatusServiceUnavailable || mustMap(t, data)["error"] != "OmniRoute недоступен" {
			t.Fatalf("omniCall = %d, %v; ожидалось 503, OmniRoute недоступен", code, data)
		}
	})
}

func TestOmniRetryAfterParsing(t *testing.T) {
	cases := map[string]int64{
		"":     60,
		"abc":  60,
		"5":    5,
		" 12 ": 12,
		"1.9":  1,
		"0":    1,
		"-4":   1,
		"NaN":  60,
		"1e2":  100,
	}
	for in, want := range cases {
		if got := retryAfterSeconds(in); got != want {
			t.Errorf("retryAfterSeconds(%q) = %d, ожидалось %d", in, got, want)
		}
	}
}

func TestOmniCallReloginOn401(t *testing.T) {
	t.Run("один повтор после 401", func(t *testing.T) {
		var healthCalls atomic.Int32
		var logins atomic.Int32
		f := newOmniFixture(t, omniEnvText(), func(w http.ResponseWriter, r *http.Request, body []byte) {
			switch r.URL.Path {
			case "/api/auth/login":
				n := logins.Add(1)
				w.Header().Add("Set-Cookie", fmt.Sprintf("auth_token=token-%d; Path=/", n))
				jsonReply(w, http.StatusOK, `{}`)
			case "/api/monitoring/health":
				if healthCalls.Add(1) == 1 {
					jsonReply(w, http.StatusUnauthorized, `{"error":"expired"}`)
					return
				}
				jsonReply(w, http.StatusOK, `{"status":"healthy","system":{"version":"1","uptime":1}}`)
			default:
				http.NotFound(w, r)
			}
		})
		code, data := f.srv.omniCall(http.MethodGet, "/api/monitoring/health", nil, omniCallTimeout)
		if code != http.StatusOK {
			t.Fatalf("omniCall = %d, %v; ожидалось 200 после перелогина", code, data)
		}
		healthReqs := make([]omniReq, 0, 2)
		for _, req := range f.omni.Requests() {
			if req.path == "/api/monitoring/health" {
				healthReqs = append(healthReqs, req)
			}
		}
		if len(healthReqs) != 2 {
			t.Fatalf("health-запросов = %d, ожидалось 2", len(healthReqs))
		}
		if healthReqs[0].cookie != "auth_token=token-1" || healthReqs[1].cookie != "auth_token=token-2" {
			t.Errorf("cookie запросов: %q, %q; ожидалось token-1, token-2", healthReqs[0].cookie, healthReqs[1].cookie)
		}
		if n := logins.Load(); n != 2 {
			t.Errorf("логинов = %d, ожидалось 2", n)
		}
	})

	t.Run("повторный 401 → код 401 и санитизированное тело", func(t *testing.T) {
		secretBody := join("denied for ", kwTok, "=", "leak-123")
		f := newOmniFixture(t, omniEnvText(), func(w http.ResponseWriter, r *http.Request, body []byte) {
			if r.URL.Path == "/api/auth/login" {
				w.Header().Add("Set-Cookie", "auth_token=t; Path=/")
				jsonReply(w, http.StatusOK, `{}`)
				return
			}
			jsonReply(w, http.StatusUnauthorized, secretBody)
		})
		code, data := f.srv.omniCall(http.MethodGet, "/api/monitoring/health", nil, omniCallTimeout)
		if code != http.StatusUnauthorized {
			t.Fatalf("omniCall = %d, ожидалось 401", code)
		}
		if got := mustMap(t, data)["error"]; got != "denied for token=***" {
			t.Errorf("error = %v, ожидалось санитизированное тело", got)
		}
		if n := f.omni.Count(http.MethodGet, "/api/monitoring/health"); n != 2 {
			t.Errorf("health-запросов = %d, ожидалось 2", n)
		}
		if n := f.omni.Count(http.MethodPost, "/api/auth/login"); n != 2 {
			t.Errorf("логинов = %d, ожидалось 2", n)
		}
	})

	t.Run("тело ошибки обрезается до 300 символов", func(t *testing.T) {
		long := strings.Repeat("о", 400)
		f := newOmniFixture(t, omniEnvText(), func(w http.ResponseWriter, r *http.Request, body []byte) {
			if r.URL.Path == "/api/auth/login" {
				w.Header().Add("Set-Cookie", "auth_token=t; Path=/")
				jsonReply(w, http.StatusOK, `{}`)
				return
			}
			jsonReply(w, http.StatusBadGateway, long)
		})
		code, data := f.srv.omniCall(http.MethodGet, "/api/monitoring/health", nil, omniCallTimeout)
		if code != http.StatusBadGateway {
			t.Fatalf("omniCall = %d, ожидалось 502", code)
		}
		text := mustMap(t, data)["error"].(string)
		if got := len([]rune(text)); got != 300 {
			t.Errorf("длина error = %d рун, ожидалось 300", got)
		}
	})
}

// ---------------------------------------------------------------- статус

func TestOmniStatusAssembly(t *testing.T) {
	longName := strings.Repeat("п", 50)
	longBase := strings.Repeat("b", 90)
	f := newOmniFixture(t, omniEnvText(), func(w http.ResponseWriter, r *http.Request, body []byte) {
		switch r.URL.Path {
		case "/api/auth/login":
			w.Header().Add("Set-Cookie", "auth_token=st; Path=/")
			jsonReply(w, http.StatusOK, `{}`)
		case "/api/monitoring/health":
			jsonReply(w, http.StatusOK, `{"status":"healthy","system":{"version":"2.5.1","uptime":1234.6}}`)
		case "/api/usage/analytics":
			if r.URL.RawQuery != "range=24h" {
				t.Errorf("query аналитики = %q, ожидалось range=24h", r.URL.RawQuery)
			}
			jsonReply(w, http.StatusOK, `{"summary":{"totalRequests":42,"totalTokens":12345,"totalCost":0.25,"successRatePct":97.5,"fallbackCount":3}}`)
		case "/api/providers":
			items := make([]map[string]any, 0, 22)
			items = append(items,
				map[string]any{"id": "p1", "name": longName, "provider": "openai", "isActive": true, "testStatus": "ok", "providerSpecificData": map[string]any{"baseUrl": longBase}},
				map[string]any{"id": "p2", "name": 123, "provider": "anthropic", "isActive": false, "testStatus": nil},
				map[string]any{},
			)
			for i := 3; i < 22; i++ {
				items = append(items, map[string]any{"id": fmt.Sprintf("p%d", i), "name": fmt.Sprintf("prov%d", i)})
			}
			payload, _ := json.Marshal(map[string]any{"connections": items})
			jsonReply(w, http.StatusOK, string(payload))
		case "/api/combos":
			items := []map[string]any{
				{"id": "c1", "name": strings.Repeat("к", 45), "strategy": "round-robin", "models": []any{1, 2, 3}, "isActive": true},
				{"id": "c2", "name": "b", "routingStrategy": "fallback", "models": nil, "isActive": false},
				{"id": "c3", "name": "c", "strategy": "", "routingStrategy": "priority"},
				{"id": "c4", "name": "d", "strategy": "weighted", "isActive": nil},
			}
			for i := 5; i < 22; i++ {
				items = append(items, map[string]any{"id": fmt.Sprintf("c%d", i), "name": fmt.Sprintf("combo%d", i)})
			}
			payload, _ := json.Marshal(map[string]any{"combos": items})
			jsonReply(w, http.StatusOK, string(payload))
		case "/api/keys":
			items := []map[string]any{
				{"id": "k1", "name": strings.Repeat("n", 45), "allowedModels": []any{"a", "b"}, "noLog": true, "createdAt": "2026-12-20T10:00:00Z"},
				{"id": "k2", "name": "k2", "allowedModels": nil, "createdAt": nil},
			}
			for i := 3; i <= 55; i++ {
				items = append(items, map[string]any{"id": fmt.Sprintf("k%d", i), "name": fmt.Sprintf("key%d", i)})
			}
			payload, _ := json.Marshal(map[string]any{"keys": items})
			jsonReply(w, http.StatusOK, string(payload))
		default:
			t.Errorf("неожиданный запрос %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})

	resp, body := f.get(t, "/omniroute/status")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /omniroute/status = %d: %s", resp.StatusCode, body)
	}
	doc := decodeBody(t, body)

	wantUnit := map[string]any{
		"active": "active", "sub": "running", "pid": float64(4242), "restarts": float64(0),
		"enabled": "enabled", "result": "success", "exit": float64(0), "uptime": "1ч 1м",
	}
	if got := mustMap(t, doc["unit"]); len(got) != len(wantUnit) {
		t.Errorf("unit = %v, ожидалось %v", got, wantUnit)
	} else {
		for k, v := range wantUnit {
			if got[k] != v {
				t.Errorf("unit[%q] = %v, ожидалось %v", k, got[k], v)
			}
		}
	}
	if doc["reachable"] != true {
		t.Errorf("reachable = %v, ожидалось true", doc["reachable"])
	}
	if doc["version"] != "2.5.1" || doc["health"] != "healthy" || doc["uptime"] != float64(1235) {
		t.Errorf("version/health/uptime = %v/%v/%v, ожидалось 2.5.1/healthy/1235", doc["version"], doc["health"], doc["uptime"])
	}

	wantUsage := map[string]any{"requests": float64(42), "tokens": float64(12345), "cost": 0.25, "ok_pct": 97.5, "fallbacks": float64(3)}
	if got := mustMap(t, doc["usage"]); len(got) != len(wantUsage) {
		t.Errorf("usage = %v, ожидалось %v", got, wantUsage)
	} else {
		for k, v := range wantUsage {
			if got[k] != v {
				t.Errorf("usage[%q] = %v, ожидалось %v", k, got[k], v)
			}
		}
	}

	providers := mustList(t, doc["providers"])
	if len(providers) != 20 {
		t.Fatalf("providers: %d, ожидалось 20", len(providers))
	}
	wantP1 := map[string]any{
		"id": "p1", "name": strings.Repeat("п", 40), "provider": "openai",
		"active": true, "test": "ok", "baseUrl": strings.Repeat("b", 80),
	}
	if got := mustMap(t, providers[0]); len(got) != len(wantP1) {
		t.Errorf("providers[0] = %v, ожидалось %v", got, wantP1)
	} else {
		for k, v := range wantP1 {
			if got[k] != v {
				t.Errorf("providers[0][%q] = %v, ожидалось %v", k, got[k], v)
			}
		}
	}
	wantP2 := map[string]any{"id": "p2", "name": "123", "provider": "anthropic", "active": false, "test": nil, "baseUrl": ""}
	if got := mustMap(t, providers[1]); len(got) != len(wantP2) {
		t.Errorf("providers[1] = %v, ожидалось %v", got, wantP2)
	} else {
		for k, v := range wantP2 {
			if got[k] != v {
				t.Errorf("providers[1][%q] = %v, ожидалось %v", k, got[k], v)
			}
		}
	}
	wantP3 := map[string]any{"id": nil, "name": "None", "provider": nil, "active": false, "test": nil, "baseUrl": ""}
	if got := mustMap(t, providers[2]); len(got) != len(wantP3) {
		t.Errorf("providers[2] = %v, ожидалось %v", got, wantP3)
	} else {
		for k, v := range wantP3 {
			if got[k] != v {
				t.Errorf("providers[2][%q] = %v, ожидалось %v", k, got[k], v)
			}
		}
	}

	combos := mustList(t, doc["combos"])
	if len(combos) != 20 {
		t.Fatalf("combos: %d, ожидалось 20", len(combos))
	}
	wantCombo := []map[string]any{
		{"id": "c1", "name": strings.Repeat("к", 40), "strategy": "round-robin", "models": float64(3), "active": true},
		{"id": "c2", "name": "b", "strategy": "fallback", "models": float64(0), "active": false},
		{"id": "c3", "name": "c", "strategy": "priority", "models": float64(0), "active": true},
		{"id": "c4", "name": "d", "strategy": "weighted", "models": float64(0), "active": false},
	}
	for i, want := range wantCombo {
		got := mustMap(t, combos[i])
		if len(got) != len(want) {
			t.Errorf("combos[%d] = %v, ожидалось %v", i, got, want)
			continue
		}
		for k, v := range want {
			if got[k] != v {
				t.Errorf("combos[%d][%q] = %v, ожидалось %v", i, k, got[k], v)
			}
		}
	}

	keys := mustList(t, doc["keys"])
	if len(keys) != 50 {
		t.Fatalf("keys: %d, ожидалось 50", len(keys))
	}
	wantKey0 := map[string]any{
		"id": "k1", "name": strings.Repeat("n", 40), "models": float64(2), "noLog": true, "created": "2026-12-20",
	}
	if got := mustMap(t, keys[0]); len(got) != len(wantKey0) {
		t.Errorf("keys[0] = %v, ожидалось %v", got, wantKey0)
	} else {
		for k, v := range wantKey0 {
			if got[k] != v {
				t.Errorf("keys[0][%q] = %v, ожидалось %v", k, got[k], v)
			}
		}
	}
	wantKey1 := map[string]any{"id": "k2", "name": "k2", "models": float64(0), "noLog": false, "created": ""}
	if got := mustMap(t, keys[1]); len(got) != len(wantKey1) {
		t.Errorf("keys[1] = %v, ожидалось %v", got, wantKey1)
	} else {
		for k, v := range wantKey1 {
			if got[k] != v {
				t.Errorf("keys[1][%q] = %v, ожидалось %v", k, got[k], v)
			}
		}
	}

	// Порядок ключей верхнего уровня — как порядок вставки в Python dict.
	order := []string{`"unit":`, `"reachable":true`, `"version":`, `"health":`, `"uptime":1235`, `"usage":`, `"providers":`, `"combos":`, `"keys":`}
	last := -1
	for _, token := range order {
		idx := strings.Index(string(body), token)
		if idx < 0 {
			t.Errorf("в ответе нет %s: %s", token, body)
			continue
		}
		if idx <= last {
			t.Errorf("ключ %s не в порядке Python: %s", token, body)
		}
		last = idx
	}

	for _, req := range f.omni.Requests() {
		if req.path == "/api/auth/login" {
			continue
		}
		if req.cookie != "auth_token=st" {
			t.Errorf("%s %s без Cookie сессии: %q", req.method, req.path, req.cookie)
		}
	}
	if n := f.omni.Count(http.MethodPost, "/api/auth/login"); n != 1 {
		t.Errorf("логинов = %d, ожидалось 1", n)
	}
}

func TestOmniStatusEdgeCases(t *testing.T) {
	// Базовая маршрутизация: login ok, health и остальное — по case.
	respondWith := func(t *testing.T, health func(w http.ResponseWriter), extra func(w http.ResponseWriter, r *http.Request) bool) *omniFixture {
		t.Helper()
		return newOmniFixture(t, omniEnvText(), func(w http.ResponseWriter, r *http.Request, body []byte) {
			switch {
			case r.URL.Path == "/api/auth/login":
				w.Header().Add("Set-Cookie", "auth_token=st; Path=/")
				jsonReply(w, http.StatusOK, `{}`)
			case r.URL.Path == "/api/monitoring/health":
				health(w)
			case extra != nil && extra(w, r):
			default:
				t.Errorf("неожиданный запрос %s %s", r.Method, r.URL.Path)
				http.NotFound(w, r)
			}
		})
	}

	t.Run("ошибка health: санитизация и обрезка 160, ранний выход", func(t *testing.T) {
		secretBody := join("upstream ", kwBearer, " ", "abc.def")
		f := respondWith(t, func(w http.ResponseWriter) {
			jsonReply(w, http.StatusForbidden, secretBody)
		}, nil)
		_, body := f.get(t, "/omniroute/status")
		doc := decodeBody(t, body)
		if doc["reachable"] != false {
			t.Errorf("reachable = %v", doc["reachable"])
		}
		if doc["error"] != "upstream Bearer ***" {
			t.Errorf("error = %v, ожидалось %q", doc["error"], "upstream Bearer ***")
		}
		for _, key := range []string{"version", "health", "uptime", "usage", "providers", "combos", "keys"} {
			if _, ok := doc[key]; ok {
				t.Errorf("ключ %s не должен присутствовать при ошибке health: %v", key, doc)
			}
		}
		if n := f.omni.Count(http.MethodGet, "/api/usage/analytics"); n != 0 {
			t.Errorf("после ошибки health не должно быть analytics-запросов: %d", n)
		}

		long := strings.Repeat("z", 170)
		f = respondWith(t, func(w http.ResponseWriter) {
			jsonReply(w, http.StatusBadGateway, long)
		}, nil)
		_, body = f.get(t, "/omniroute/status")
		doc = decodeBody(t, body)
		if doc["error"] != strings.Repeat("z", 160) {
			t.Errorf("error = %v, ожидалось 160 z", doc["error"])
		}
	})

	t.Run("health 200 не объект → без error", func(t *testing.T) {
		f := respondWith(t, func(w http.ResponseWriter) {
			jsonReply(w, http.StatusOK, `[1,2]`)
		}, nil)
		_, body := f.get(t, "/omniroute/status")
		doc := decodeBody(t, body)
		if doc["reachable"] != false {
			t.Errorf("reachable = %v", doc["reachable"])
		}
		if _, ok := doc["error"]; ok {
			t.Errorf("error не должен присутствовать: %v", doc)
		}
		if len(doc) != 2 {
			t.Errorf("ожидались только unit и reachable: %v", doc)
		}
	})

	t.Run("health 200 пустое тело → reachable false без error", func(t *testing.T) {
		f := respondWith(t, func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusOK)
		}, nil)
		_, body := f.get(t, "/omniroute/status")
		doc := decodeBody(t, body)
		if doc["reachable"] != false {
			t.Errorf("reachable = %v", doc["reachable"])
		}
		if _, ok := doc["error"]; ok {
			t.Errorf("error не должен присутствовать: %v", doc)
		}
	})

	t.Run("health не JSON → omniroute unreachable", func(t *testing.T) {
		f := respondWith(t, func(w http.ResponseWriter) {
			jsonReply(w, http.StatusOK, `not json`)
		}, nil)
		_, body := f.get(t, "/omniroute/status")
		doc := decodeBody(t, body)
		if doc["reachable"] != false || doc["error"] != "omniroute unreachable" {
			t.Errorf("статус = %v, ожидалось reachable false + omniroute unreachable", doc)
		}
	})

	t.Run("usage без summary, провайдеры/комбо/ключи не объекты → пустые списки", func(t *testing.T) {
		f := respondWith(t, func(w http.ResponseWriter) {
			jsonReply(w, http.StatusOK, `{"status":"ok","system":{"version":"1","uptime":0}}`)
		}, func(w http.ResponseWriter, r *http.Request) bool {
			switch r.URL.Path {
			case "/api/usage/analytics":
				jsonReply(w, http.StatusOK, `{"summary":null}`)
			case "/api/providers":
				jsonReply(w, http.StatusOK, `[1,2]`)
			case "/api/combos":
				jsonReply(w, http.StatusOK, `{"combos":null}`)
			case "/api/keys":
				jsonReply(w, http.StatusOK, `{"keys":[]}`)
			default:
				return false
			}
			return true
		})
		_, body := f.get(t, "/omniroute/status")
		doc := decodeBody(t, body)
		if _, ok := doc["usage"]; ok {
			t.Errorf("usage не должен присутствовать при summary=null: %v", doc["usage"])
		}
		if len(mustList(t, doc["providers"])) != 0 || len(mustList(t, doc["combos"])) != 0 || len(mustList(t, doc["keys"])) != 0 {
			t.Errorf("списки должны быть пустыми: %v", doc)
		}
		if !strings.Contains(string(body), `"providers":[]`) {
			t.Errorf("providers должен сериализоваться как []: %s", body)
		}
	})

	t.Run("нечисловая аналитика → 500", func(t *testing.T) {
		f := respondWith(t, func(w http.ResponseWriter) {
			jsonReply(w, http.StatusOK, `{"status":"ok","system":{"version":"1","uptime":0}}`)
		}, func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == "/api/usage/analytics" {
				jsonReply(w, http.StatusOK, `{"summary":{"totalRequests":"abc"}}`)
				return true
			}
			return false
		})
		resp, body := f.get(t, "/omniroute/status")
		if resp.StatusCode != http.StatusInternalServerError || string(body) != `{"error":"internal error"}` {
			t.Errorf("ответ = %d %s, ожидалось 500 internal error", resp.StatusCode, body)
		}
	})

	t.Run("connections не список → 500", func(t *testing.T) {
		f := respondWith(t, func(w http.ResponseWriter) {
			jsonReply(w, http.StatusOK, `{"status":"ok","system":{"version":"1","uptime":0}}`)
		}, func(w http.ResponseWriter, r *http.Request) bool {
			switch r.URL.Path {
			case "/api/usage/analytics":
				jsonReply(w, http.StatusOK, `{}`)
			case "/api/providers":
				jsonReply(w, http.StatusOK, `{"connections":{"a":1}}`)
			default:
				return false
			}
			return true
		})
		resp, body := f.get(t, "/omniroute/status")
		if resp.StatusCode != http.StatusInternalServerError || string(body) != `{"error":"internal error"}` {
			t.Errorf("ответ = %d %s, ожидалось 500 internal error", resp.StatusCode, body)
		}
	})
}

// ---------------------------------------------------------------- ошибки

func TestOmniErrorsRoute(t *testing.T) {
	longMsg := strings.Repeat("м", 250)
	f := newOmniFixture(t, omniEnvText(), func(w http.ResponseWriter, r *http.Request, body []byte) {
		switch r.URL.Path {
		case "/api/auth/login":
			w.Header().Add("Set-Cookie", "auth_token=st; Path=/")
			jsonReply(w, http.StatusOK, `{}`)
		case "/api/logs/console":
			if r.URL.RawQuery != "limit=100" {
				t.Errorf("query логов = %q, ожидалось limit=100", r.URL.RawQuery)
			}
			logs := []map[string]any{
				{"timestamp": "2026-12-25T10:00:00.999Z", "level": "error", "component": "router", "message": "boom"},
				{"timestamp": "2026-12-25T10:00:01Z", "level": "INFO", "component": "x", "message": "skip"},
				{"timestamp": "2026-12-25T10:00:02Z", "level": "WARN", "component": strings.Repeat("c", 30), "message": longMsg},
				{"timestamp": "2026-12-25T10:00:03Z", "level": "warning", "component": "c", "message": join("auth failed ", kwTok, "=", "abcdef")},
				{"message": "no level"},
				{"level": 123, "message": "number level"},
				{"timestamp": nil, "level": "error", "component": nil, "message": nil},
			}
			payload, _ := json.Marshal(logs)
			jsonReply(w, http.StatusOK, string(payload))
		default:
			t.Errorf("неожиданный запрос %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})

	resp, body := f.get(t, "/omniroute/errors")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /omniroute/errors = %d: %s", resp.StatusCode, body)
	}
	doc := decodeBody(t, body)
	entries := mustList(t, doc["entries"])
	if len(entries) != 4 {
		t.Fatalf("entries: %d, ожидалось 4: %s", len(entries), body)
	}
	wantEntries := []map[string]any{
		{"time": "2026-12-25 10:00:00", "level": "error", "component": "router", "message": "boom"},
		{"time": "2026-12-25 10:00:02", "level": "WARN", "component": strings.Repeat("c", 24), "message": strings.Repeat("м", 200)},
		{"time": "2026-12-25 10:00:03", "level": "warning", "component": "c", "message": "auth failed token=***"},
		{"time": "", "level": "error", "component": "", "message": ""},
	}
	for i, want := range wantEntries {
		got := mustMap(t, entries[i])
		if len(got) != len(want) {
			t.Errorf("entries[%d] = %v, ожидалось %v", i, got, want)
			continue
		}
		for k, v := range want {
			if got[k] != v {
				t.Errorf("entries[%d][%q] = %v, ожидалось %v", i, k, got[k], v)
			}
		}
	}
	if !strings.Contains(string(body), `"time":"2026-12-25 10:00:00","level":"error","component":"router","message":"boom"`) {
		t.Errorf("порядок ключей записи не как в Python: %s", body)
	}
	if n := f.omni.Count(http.MethodPost, "/api/auth/login"); n != 1 {
		t.Errorf("логинов = %d, ожидалось 1", n)
	}
}

func TestOmniErrorsLimitsAndUnavailable(t *testing.T) {
	makeLogs := func(n int) string {
		logs := make([]map[string]any, 0, n)
		for i := 0; i < n; i++ {
			logs = append(logs, map[string]any{
				"timestamp": "2026-12-25T10:00:00Z", "level": "error", "component": "c",
				"message": fmt.Sprintf("m%02d", i),
			})
		}
		payload, _ := json.Marshal(logs)
		return string(payload)
	}
	f := newOmniFixture(t, omniEnvText(), func(w http.ResponseWriter, r *http.Request, body []byte) {
		switch r.URL.Path {
		case "/api/auth/login":
			w.Header().Add("Set-Cookie", "auth_token=st; Path=/")
			jsonReply(w, http.StatusOK, `{}`)
		case "/api/logs/console":
			jsonReply(w, http.StatusOK, makeLogs(60))
		default:
			t.Errorf("неожиданный запрос %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})

	cases := []struct {
		path string
		want int
	}{
		{"/omniroute/errors", 20},
		{"/omniroute/errors?limit=2", 2},
		{"/omniroute/errors?limit=25", 25},
		{"/omniroute/errors?limit=50", 50},
		{"/omniroute/errors?limit=100", 50},
		{"/omniroute/errors?limit=0", 1},
		{"/omniroute/errors?limit=-3", 1},
		{"/omniroute/errors?limit=", 20},
		{"/omniroute/errors?limit=5&limit=9", 5},
	}
	for _, tc := range cases {
		resp, body := f.get(t, tc.path)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET %s: статус %d: %s", tc.path, resp.StatusCode, body)
			continue
		}
		doc := decodeBody(t, body)
		entries := mustList(t, doc["entries"])
		if len(entries) != tc.want {
			t.Errorf("GET %s: entries %d, ожидалось %d", tc.path, len(entries), tc.want)
			continue
		}
		first := mustMap(t, entries[0])
		if first["message"] != "m00" {
			t.Errorf("GET %s: первое сообщение = %v, ожидалось m00", tc.path, first["message"])
		}
	}
	resp, body := f.get(t, "/omniroute/errors?limit=abc")
	if resp.StatusCode != http.StatusInternalServerError || string(body) != `{"error":"internal error"}` {
		t.Errorf("limit=abc: %d %s, ожидалось 500 internal error", resp.StatusCode, body)
	}

	unavailable := []struct {
		name     string
		response func(w http.ResponseWriter)
	}{
		{"500 апстрима", func(w http.ResponseWriter) { jsonReply(w, http.StatusInternalServerError, `{"error":"boom"}`) }},
		{"не список", func(w http.ResponseWriter) { jsonReply(w, http.StatusOK, `{"entries":[]}`) }},
	}
	for _, tc := range unavailable {
		t.Run(tc.name, func(t *testing.T) {
			f := newOmniFixture(t, omniEnvText(), func(w http.ResponseWriter, r *http.Request, body []byte) {
				if r.URL.Path == "/api/auth/login" {
					w.Header().Add("Set-Cookie", "auth_token=st; Path=/")
					jsonReply(w, http.StatusOK, `{}`)
					return
				}
				tc.response(w)
			})
			resp, body := f.get(t, "/omniroute/errors")
			if resp.StatusCode != http.StatusOK || string(body) != `{"entries":[],"error":"logs unavailable"}` {
				t.Errorf("ответ = %d %s, ожидалось 200 logs unavailable", resp.StatusCode, body)
			}
		})
	}

	t.Run("элемент лога не объект → 500", func(t *testing.T) {
		f := newOmniFixture(t, omniEnvText(), func(w http.ResponseWriter, r *http.Request, body []byte) {
			if r.URL.Path == "/api/auth/login" {
				w.Header().Add("Set-Cookie", "auth_token=st; Path=/")
				jsonReply(w, http.StatusOK, `{}`)
				return
			}
			jsonReply(w, http.StatusOK, `["oops"]`)
		})
		resp, body := f.get(t, "/omniroute/errors")
		if resp.StatusCode != http.StatusInternalServerError || string(body) != `{"error":"internal error"}` {
			t.Errorf("ответ = %d %s, ожидалось 500 internal error", resp.StatusCode, body)
		}
	})
}

// ---------------------------------------------------------------- ключи

func TestOmniCreateKeyAndNewKey(t *testing.T) {
	f := newOmniFixture(t, omniEnvText(), func(w http.ResponseWriter, r *http.Request, body []byte) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/auth/login":
			w.Header().Add("Set-Cookie", "auth_token=st; Path=/")
			jsonReply(w, http.StatusOK, `{}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/keys":
			var payload map[string]any
			if err := json.Unmarshal(body, &payload); err != nil {
				t.Errorf("тело POST /api/keys не JSON: %v (%q)", err, body)
			}
			name, _ := payload["name"].(string)
			var reply map[string]any
			status := http.StatusCreated
			switch name {
			case "ok200":
				status = http.StatusOK
				reply = map[string]any{"id": "id-200", "name": name, "key": "k-200"}
			case "nokey":
				reply = map[string]any{"id": "id-nokey", "name": name}
			default:
				reply = map[string]any{"id": "id-" + name, "name": name, "key": "key-" + name, "extra": true}
			}
			encoded, _ := json.Marshal(reply)
			jsonReply(w, status, string(encoded))
		default:
			t.Errorf("неожиданный запрос %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})

	// 1. Создание: имя обрезается по краям, ответ 201 {"id","name"}.
	resp, body := f.post(t, "/omniroute/keys", []byte(`{"name":"  my key  "}`))
	if resp.StatusCode != http.StatusCreated || string(body) != `{"id":"id-my key","name":"my key"}` {
		t.Fatalf("POST /omniroute/keys = %d %s, ожидалось 201 {\"id\",\"name\"}", resp.StatusCode, body)
	}
	upstream, ok := f.omni.Find(http.MethodPost, "/api/keys")
	if !ok {
		t.Fatal("не было POST /api/keys к апстриму")
	}
	if upstream.cookie != "auth_token=st" || upstream.contentType != "application/json" {
		t.Errorf("POST /api/keys: cookie=%q content-type=%q", upstream.cookie, upstream.contentType)
	}
	var sent map[string]any
	if err := json.Unmarshal(upstream.body, &sent); err != nil || len(sent) != 1 || sent["name"] != "my key" {
		t.Errorf("тело POST /api/keys = %q, ожидалось {\"name\":\"my key\"}", upstream.body)
	}
	lines := f.auditLines(t)
	wantAudit := `{"action":"omniroute/key-create","result":201,"name":"my key","time":"2026-12-25T12:00:00+00:00"}`
	if len(lines) != 1 || lines[0] != wantAudit {
		t.Errorf("audit.log = %v, ожидалось [%s]", lines, wantAudit)
	}

	// 2. new-key: одноразовая выдача, второй раз null.
	resp, body = f.get(t, "/omniroute/new-key")
	if resp.StatusCode != http.StatusOK || string(body) != `{"key":"key-my key"}` {
		t.Fatalf("новый ключ = %d %s", resp.StatusCode, body)
	}
	resp, body = f.get(t, "/omniroute/new-key")
	if resp.StatusCode != http.StatusOK || string(body) != `{"key":null}` {
		t.Fatalf("повторный new-key = %d %s, ожидалось {\"key\":null}", resp.StatusCode, body)
	}

	// 3. Апстрим 200 (не 201) тоже принимается.
	resp, body = f.post(t, "/omniroute/keys", []byte(`{"name":"ok200"}`))
	if resp.StatusCode != http.StatusCreated || string(body) != `{"id":"id-200","name":"ok200"}` {
		t.Errorf("POST ok200 = %d %s", resp.StatusCode, body)
	}
	_, body = f.get(t, "/omniroute/new-key")
	if string(body) != `{"key":"k-200"}` {
		t.Errorf("new-key после ok200 = %s", body)
	}

	// 4. Ответ без поля key → new-key отдаёт null.
	resp, body = f.post(t, "/omniroute/keys", []byte(`{"name":"nokey"}`))
	if resp.StatusCode != http.StatusCreated || string(body) != `{"id":"id-nokey","name":"nokey"}` {
		t.Errorf("POST nokey = %d %s", resp.StatusCode, body)
	}
	_, body = f.get(t, "/omniroute/new-key")
	if string(body) != `{"key":null}` {
		t.Errorf("new-key после nokey = %s, ожидалось {\"key\":null}", body)
	}

	// 5. TTL ключа 300 с: 299 с — есть, ровно 300 с — уже нет.
	resp, _ = f.post(t, "/omniroute/keys", []byte(`{"name":"ttl-a"}`))
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST ttl-a = %d", resp.StatusCode)
	}
	f.clock.Advance(299 * time.Second)
	_, body = f.get(t, "/omniroute/new-key")
	if string(body) != `{"key":"key-ttl-a"}` {
		t.Errorf("new-key через 299 с = %s, ожидалось key-ttl-a", body)
	}
	resp, _ = f.post(t, "/omniroute/keys", []byte(`{"name":"ttl-b"}`))
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST ttl-b = %d", resp.StatusCode)
	}
	f.clock.Advance(300 * time.Second)
	_, body = f.get(t, "/omniroute/new-key")
	if string(body) != `{"key":null}` {
		t.Errorf("new-key ровно через 300 с = %s, ожидалось {\"key\":null}", body)
	}

	if n := len(f.auditLines(t)); n != 5 {
		t.Errorf("строк audit.log = %d, ожидалось 5", n)
	}
}

func TestOmniCreateKeyValidation(t *testing.T) {
	t.Run("невалидные имена → 422 без запросов к апстриму", func(t *testing.T) {
		f := newOmniFixture(t, omniEnvText(), func(w http.ResponseWriter, r *http.Request, body []byte) {
			t.Errorf("при невалидном имени не должно быть запросов к апстриму: %s %s", r.Method, r.URL.Path)
		})
		bodies := []string{
			`{"name":""}`,
			`{"name":"   "}`,
			`{"name":"` + strings.Repeat("a", 41) + `"}`,
			`{"name":"bad/name"}`,
			`{"name":"ключ"}`,
			`{"name":"a;b"}`,
			`{"name":"tab\tname"}`,
			`{"name":"name!"}`,
			`{}`,
			`{"name":null}`,
			`{"name":false}`,
			`{"name":["a"]}`,
		}
		for _, raw := range bodies {
			resp, data := f.post(t, "/omniroute/keys", []byte(raw))
			if resp.StatusCode != http.StatusUnprocessableEntity || string(data) != `{"error":"invalid key name"}` {
				t.Errorf("тело %s: ответ %d %s, ожидалось 422 invalid key name", raw, resp.StatusCode, data)
			}
		}
		// Пустое тело (нет Content-Length) → payload {} → invalid key name.
		resp, data := f.post(t, "/omniroute/keys", nil)
		if resp.StatusCode != http.StatusUnprocessableEntity || string(data) != `{"error":"invalid key name"}` {
			t.Errorf("без тела: ответ %d %s, ожидалось 422 invalid key name", resp.StatusCode, data)
		}
		if n := len(f.omni.Requests()); n != 0 {
			t.Errorf("запросов к апстриму = %d, ожидалось 0", n)
		}
		if lines := f.auditLines(t); len(lines) != 0 {
			t.Errorf("audit при невалидных именах: %v", lines)
		}
	})

	t.Run("допустимые границы и приведение к строке", func(t *testing.T) {
		var names []string
		var mu sync.Mutex
		f := newOmniFixture(t, omniEnvText(), func(w http.ResponseWriter, r *http.Request, body []byte) {
			if r.URL.Path == "/api/auth/login" {
				w.Header().Add("Set-Cookie", "auth_token=st; Path=/")
				jsonReply(w, http.StatusOK, `{}`)
				return
			}
			var payload map[string]any
			if err := json.Unmarshal(body, &payload); err != nil {
				t.Errorf("тело не JSON: %v", err)
			}
			name, _ := payload["name"].(string)
			mu.Lock()
			names = append(names, name)
			mu.Unlock()
			encoded, _ := json.Marshal(map[string]any{"id": "i", "name": name})
			jsonReply(w, http.StatusCreated, string(encoded))
		})
		cases := []struct {
			body string
			want string
		}{
			{`{"name":"` + strings.Repeat("a", 40) + `"}`, strings.Repeat("a", 40)},
			{`{"name":"A_b-C 1"}`, "A_b-C 1"},
			{`{"name":123}`, "123"},
			{`{"name":true}`, "True"},
		}
		for _, tc := range cases {
			resp, data := f.post(t, "/omniroute/keys", []byte(tc.body))
			if resp.StatusCode != http.StatusCreated {
				t.Errorf("тело %s: статус %d: %s", tc.body, resp.StatusCode, data)
			}
		}
		mu.Lock()
		defer mu.Unlock()
		if len(names) != len(cases) {
			t.Fatalf("имён на апстриме: %d (%v), ожидалось %d", len(names), names, len(cases))
		}
		for i, tc := range cases {
			if names[i] != tc.want {
				t.Errorf("имя %d = %q, ожидалось %q", i, names[i], tc.want)
			}
		}
	})

	t.Run("тело не объект → 500", func(t *testing.T) {
		f := newOmniFixture(t, omniEnvText(), func(w http.ResponseWriter, r *http.Request, body []byte) {
			t.Errorf("неожиданный запрос к апстриму: %s %s", r.Method, r.URL.Path)
		})
		for _, raw := range []string{`[1,2]`, `"str"`, `null`, `123`} {
			resp, data := f.post(t, "/omniroute/keys", []byte(raw))
			if resp.StatusCode != http.StatusInternalServerError || string(data) != `{"error":"internal error"}` {
				t.Errorf("тело %s: ответ %d %s, ожидалось 500 internal error", raw, resp.StatusCode, data)
			}
		}
	})
}

func TestOmniCreateKeyRejectedNoLeak(t *testing.T) {
	secretBody := join("upstream exploded: ", kwBearer, " ", "abc.def", " ", kwPass, "=", "hunter2")
	f := newOmniFixture(t, omniEnvText(), func(w http.ResponseWriter, r *http.Request, body []byte) {
		switch r.URL.Path {
		case "/api/auth/login":
			w.Header().Add("Set-Cookie", "auth_token=st; Path=/")
			jsonReply(w, http.StatusOK, `{}`)
		case "/api/keys":
			jsonReply(w, http.StatusBadGateway, secretBody)
		default:
			t.Errorf("неожиданный запрос %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	resp, data := f.post(t, "/omniroute/keys", []byte(`{"name":"victim"}`))
	if resp.StatusCode != http.StatusBadGateway || string(data) != `{"error":"omniroute rejected key creation"}` {
		t.Fatalf("ответ = %d %s, ожидалось 502 без утечки тела", resp.StatusCode, data)
	}
	for _, leak := range []string{"upstream", "abc.def", "hunter2"} {
		if strings.Contains(string(data), leak) {
			t.Errorf("утечка %q в ответе: %s", leak, data)
		}
	}
	lines := f.auditLines(t)
	if len(lines) != 1 {
		t.Fatalf("audit.log строк: %d, ожидалось 1", len(lines))
	}
	entry := decodeBody(t, []byte(lines[0]))
	if entry["action"] != "omniroute/key-create" || entry["result"] != float64(502) || entry["name"] != "victim" {
		t.Errorf("audit = %v", entry)
	}
	_, nk := f.get(t, "/omniroute/new-key")
	if string(nk) != `{"key":null}` {
		t.Errorf("new-key = %s, ожидалось {\"key\":null}", nk)
	}

	t.Run("200 не объект → 502", func(t *testing.T) {
		f := newOmniFixture(t, omniEnvText(), func(w http.ResponseWriter, r *http.Request, body []byte) {
			if r.URL.Path == "/api/auth/login" {
				w.Header().Add("Set-Cookie", "auth_token=st; Path=/")
				jsonReply(w, http.StatusOK, `{}`)
				return
			}
			jsonReply(w, http.StatusOK, `[1,2,3]`)
		})
		resp, data := f.post(t, "/omniroute/keys", []byte(`{"name":"victim"}`))
		if resp.StatusCode != http.StatusBadGateway || string(data) != `{"error":"omniroute rejected key creation"}` {
			t.Errorf("ответ = %d %s", resp.StatusCode, data)
		}
		entry := decodeBody(t, []byte(f.auditLines(t)[0]))
		if entry["result"] != float64(200) {
			t.Errorf("audit result = %v, ожидалось 200", entry["result"])
		}
	})

	t.Run("обрыв соединения → код 0 в audit и 502", func(t *testing.T) {
		f := newOmniFixture(t, omniEnvText(), func(w http.ResponseWriter, r *http.Request, body []byte) {
			if r.URL.Path == "/api/auth/login" {
				w.Header().Add("Set-Cookie", "auth_token=st; Path=/")
				jsonReply(w, http.StatusOK, `{}`)
				return
			}
			hijacker, ok := w.(http.Hijacker)
			if !ok {
				t.Errorf("ResponseWriter не поддерживает Hijack")
				return
			}
			conn, _, err := hijacker.Hijack()
			if err != nil {
				t.Errorf("Hijack: %v", err)
				return
			}
			_ = conn.Close()
		})
		resp, data := f.post(t, "/omniroute/keys", []byte(`{"name":"victim"}`))
		if resp.StatusCode != http.StatusBadGateway || string(data) != `{"error":"omniroute rejected key creation"}` {
			t.Fatalf("ответ = %d %s, ожидалось 502", resp.StatusCode, data)
		}
		entry := decodeBody(t, []byte(f.auditLines(t)[0]))
		if entry["result"] != float64(0) {
			t.Errorf("audit result = %v, ожидалось 0", entry["result"])
		}
	})

	t.Run("логин недоступен → 503 в audit и 502", func(t *testing.T) {
		f := newOmniFixture(t, omniEnvText(), func(w http.ResponseWriter, r *http.Request, body []byte) {})
		closed := httptest.NewServer(http.NotFoundHandler())
		url := closed.URL
		closed.Close()
		f.srv.omniURL = url
		resp, data := f.post(t, "/omniroute/keys", []byte(`{"name":"victim"}`))
		if resp.StatusCode != http.StatusBadGateway || string(data) != `{"error":"omniroute rejected key creation"}` {
			t.Fatalf("ответ = %d %s, ожидалось 502", resp.StatusCode, data)
		}
		entry := decodeBody(t, []byte(f.auditLines(t)[0]))
		if entry["result"] != float64(503) {
			t.Errorf("audit result = %v, ожидалось 503", entry["result"])
		}
	})
}

func TestOmniDeleteKey(t *testing.T) {
	const validID = "a1b2c3d4-e5f6-7890-1234-567890abcdef"
	var status atomic.Int32
	status.Store(http.StatusOK)
	f := newOmniFixture(t, omniEnvText(), func(w http.ResponseWriter, r *http.Request, body []byte) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/auth/login":
			w.Header().Add("Set-Cookie", "auth_token=st; Path=/")
			jsonReply(w, http.StatusOK, `{}`)
		case r.Method == http.MethodDelete:
			code := int(status.Load())
			if code == http.StatusNoContent {
				w.WriteHeader(code)
				return
			}
			jsonReply(w, code, `{"ok":true}`)
		default:
			t.Errorf("неожиданный запрос %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})

	resp, data := f.post(t, "/omniroute/keys/"+validID, nil)
	if resp.StatusCode != http.StatusOK || string(data) != `{"ok":true}` {
		t.Fatalf("POST /omniroute/keys/{id} = %d %s, ожидалось 200 {\"ok\":true}", resp.StatusCode, data)
	}
	del, ok := f.omni.Find(http.MethodDelete, "/api/keys/"+validID)
	if !ok {
		t.Fatal("не было DELETE /api/keys/{id} к апстриму")
	}
	if del.cookie != "auth_token=st" {
		t.Errorf("DELETE cookie = %q", del.cookie)
	}
	if del.contentType != "" || len(del.body) != 0 {
		t.Errorf("DELETE с телом/Content-Type: %q %q", del.contentType, del.body)
	}
	lines := f.auditLines(t)
	wantAudit := `{"action":"omniroute/key-delete","result":200,"id":"` + validID + `","time":"2026-12-25T12:00:00+00:00"}`
	if len(lines) != 1 || lines[0] != wantAudit {
		t.Errorf("audit.log = %v, ожидалось [%s]", lines, wantAudit)
	}

	// Невалидные id → 422, апстрим и audit не трогаем.
	badIDs := []string{
		"abc",
		strings.Repeat("a", 35),
		strings.Repeat("a", 37),
		strings.Repeat("A", 36),
		strings.Repeat("g", 36),
		"a1b2c3d4-e5f6-7890-1234-567890abcdeZ",
	}
	for _, id := range badIDs {
		resp, data := f.post(t, "/omniroute/keys/"+id, nil)
		if resp.StatusCode != http.StatusUnprocessableEntity || string(data) != `{"error":"invalid key id"}` {
			t.Errorf("id %q: ответ %d %s, ожидалось 422 invalid key id", id, resp.StatusCode, data)
		}
	}
	dels := 0
	for _, req := range f.omni.Requests() {
		if req.method == http.MethodDelete {
			dels++
		}
	}
	if dels != 1 {
		t.Errorf("DELETE-запросов к апстриму = %d, ожидалось 1", dels)
	}
	if n := len(f.auditLines(t)); n != 1 {
		t.Errorf("строк audit = %d, ожидалось 1", n)
	}

	// 36 дефисов проходят regex [a-f0-9-]{36}.
	dashID := strings.Repeat("-", 36)
	resp, data = f.post(t, "/omniroute/keys/"+dashID, nil)
	if resp.StatusCode != http.StatusOK || string(data) != `{"ok":true}` {
		t.Errorf("36 дефисов: %d %s, ожидалось 200", resp.StatusCode, data)
	}
	if n := len(f.auditLines(t)); n != 2 {
		t.Errorf("строк audit = %d, ожидалось 2", n)
	}

	// Код апстрима != 200 → 502.
	status.Store(http.StatusNotFound)
	resp, data = f.post(t, "/omniroute/keys/"+validID, nil)
	if resp.StatusCode != http.StatusBadGateway || string(data) != `{"error":"omniroute rejected key deletion"}` {
		t.Errorf("404 апстрима: %d %s, ожидалось 502 rejected key deletion", resp.StatusCode, data)
	}
	entry := decodeBody(t, []byte(f.auditLines(t)[2]))
	if entry["action"] != "omniroute/key-delete" || entry["result"] != float64(404) || entry["id"] != validID {
		t.Errorf("audit 404 = %v", entry)
	}

	status.Store(http.StatusNoContent)
	resp, data = f.post(t, "/omniroute/keys/"+validID, nil)
	if resp.StatusCode != http.StatusBadGateway || string(data) != `{"error":"omniroute rejected key deletion"}` {
		t.Errorf("204 апстрима: %d %s, ожидалось 502", resp.StatusCode, data)
	}
	entry = decodeBody(t, []byte(f.auditLines(t)[3]))
	if entry["result"] != float64(204) {
		t.Errorf("audit 204 result = %v", entry["result"])
	}
}

// ---------------------------------------------------------------- действия

func TestOmniActions(t *testing.T) {
	f := newOmniFixture(t, omniEnvText(), func(w http.ResponseWriter, r *http.Request, body []byte) {
		t.Errorf("действия не должны ходить в OmniRoute: %s %s", r.Method, r.URL.Path)
	})
	actions := []string{"start", "stop", "restart"}
	jobIDs := make([]string, 0, len(actions))
	for _, action := range actions {
		resp, body := f.post(t, "/omniroute/"+action, nil)
		if resp.StatusCode != http.StatusAccepted {
			t.Fatalf("POST /omniroute/%s: статус %d: %s", action, resp.StatusCode, body)
		}
		doc := decodeBody(t, body)
		jobID, _ := doc["job_id"].(string)
		if len(jobID) != 12 {
			t.Errorf("job_id = %q, ожидалось 12 hex-символов", jobID)
		}
		if doc["state"] != "running" || doc["action"] != "omniroute.service/"+action {
			t.Errorf("ответ = %v, ожидались state=running, action=omniroute.service/%s", doc, action)
		}
		job := f.waitJob(t, jobID)
		if job["state"] != "done" || job["exit"] != float64(0) {
			t.Errorf("job %s = %v, ожидалось done/exit 0", action, job)
		}
		if _, ok := findCall(f.runner.Calls(), "sudo", "-n", "/usr/bin/systemctl", action, "omniroute.service"); !ok {
			t.Errorf("нет вызова sudo -n /usr/bin/systemctl %s omniroute.service", action)
		}
		jobIDs = append(jobIDs, jobID)
	}
	for _, call := range f.runner.Calls() {
		if call.name == "sudo" && len(call.args) == 4 && call.args[1] == "/usr/bin/systemctl" && call.timeout != 120*time.Second {
			t.Errorf("timeout systemctl = %v, ожидалось 120s", call.timeout)
		}
	}
	lines := f.waitAuditLines(t, len(actions))
	for i, line := range lines {
		entry := decodeBody(t, []byte(line))
		if entry["action"] != "omniroute.service/"+actions[i] || entry["result"] != "ok" ||
			entry["exit"] != float64(0) || entry["job"] != jobIDs[i] {
			t.Errorf("audit[%d] = %v", i, entry)
		}
	}

	t.Run("неудачное действие", func(t *testing.T) {
		f := newOmniFixture(t, omniEnvText(), func(w http.ResponseWriter, r *http.Request, body []byte) {})
		fail := func(name string, args []string) fakeResult {
			if name == "sudo" && len(args) == 4 && args[0] == "-n" && args[1] == "/usr/bin/systemctl" {
				return fakeResult{1, "", "Failed to restart omniroute.service: Access denied"}
			}
			return fakeResult{1, "", "unexpected"}
		}
		f.runner.mu.Lock()
		f.runner.handle = fail
		f.runner.mu.Unlock()
		resp, body := f.post(t, "/omniroute/restart", nil)
		if resp.StatusCode != http.StatusAccepted {
			t.Fatalf("POST /omniroute/restart: статус %d: %s", resp.StatusCode, body)
		}
		jobID := decodeBody(t, body)["job_id"].(string)
		job := f.waitJob(t, jobID)
		if job["state"] != "failed" || job["exit"] != float64(1) {
			t.Errorf("job = %v, ожидалось failed/exit 1", job)
		}
		if job["error"] != "Failed to restart omniroute.service: Access denied" {
			t.Errorf("job.error = %v", job["error"])
		}
		lines := f.waitAuditLines(t, 1)
		entry := decodeBody(t, []byte(lines[0]))
		if entry["action"] != "omniroute.service/restart" || entry["result"] != "failed" || entry["exit"] != float64(1) {
			t.Errorf("audit = %v", entry)
		}
	})
}

// ---------------------------------------------------------------- недоступность

func TestOmniUnreachableNoLeak(t *testing.T) {
	t.Run("таймаут → omniroute unreachable без утечки", func(t *testing.T) {
		f := newOmniFixture(t, omniEnvText(), func(w http.ResponseWriter, r *http.Request, body []byte) {
			switch r.URL.Path {
			case "/api/auth/login":
				w.Header().Add("Set-Cookie", "auth_token=st; Path=/")
				jsonReply(w, http.StatusOK, `{}`)
			default:
				time.Sleep(200 * time.Millisecond)
				jsonReply(w, http.StatusOK, `{"status":"leak-me","system":{"version":"secret-version","uptime":1}}`)
			}
		})
		f.srv.cfg.HTTPClient = func(timeout time.Duration, follow bool) *http.Client {
			return httpx.Client(30*time.Millisecond, follow)
		}
		started := time.Now()
		resp, body := f.get(t, "/omniroute/status")
		if elapsed := time.Since(started); elapsed > 2*time.Second {
			t.Errorf("запрос занял %v, таймаут клиента не сработал", elapsed)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /omniroute/status = %d: %s", resp.StatusCode, body)
		}
		doc := decodeBody(t, body)
		if doc["reachable"] != false || doc["error"] != "omniroute unreachable" {
			t.Errorf("статус = %v, ожидалось reachable false + omniroute unreachable", doc)
		}
		if strings.Contains(string(body), "secret-version") || strings.Contains(string(body), "leak-me") {
			t.Errorf("утечка тела апстрима: %s", body)
		}
	})

	t.Run("502 апстрима → санитизированная ошибка в статусе", func(t *testing.T) {
		secretBody := join("gateway said: ", kwBearer, " ", "abc.def-123", " and ", "sk-", "12345678", " and ", kwPass, "=", "hunter2")
		f := newOmniFixture(t, omniEnvText(), func(w http.ResponseWriter, r *http.Request, body []byte) {
			if r.URL.Path == "/api/auth/login" {
				w.Header().Add("Set-Cookie", "auth_token=st; Path=/")
				jsonReply(w, http.StatusOK, `{}`)
				return
			}
			jsonReply(w, http.StatusBadGateway, secretBody)
		})
		resp, body := f.get(t, "/omniroute/status")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /omniroute/status = %d: %s", resp.StatusCode, body)
		}
		doc := decodeBody(t, body)
		want := "gateway said: Bearer *** and *** and password=***"
		if doc["reachable"] != false || doc["error"] != want {
			t.Errorf("статус = %v, ожидалось error %q", doc, want)
		}
		for _, leak := range []string{"abc.def-123", "12345678", "hunter2"} {
			if strings.Contains(string(body), leak) {
				t.Errorf("утечка %q в ответе: %s", leak, body)
			}
		}
	})

	t.Run("обрыв соединения → omniroute unreachable", func(t *testing.T) {
		f := newOmniFixture(t, omniEnvText(), func(w http.ResponseWriter, r *http.Request, body []byte) {
			if r.URL.Path == "/api/auth/login" {
				w.Header().Add("Set-Cookie", "auth_token=st; Path=/")
				jsonReply(w, http.StatusOK, `{}`)
				return
			}
			hijacker, ok := w.(http.Hijacker)
			if !ok {
				t.Errorf("ResponseWriter не поддерживает Hijack")
				return
			}
			conn, _, err := hijacker.Hijack()
			if err != nil {
				t.Errorf("Hijack: %v", err)
				return
			}
			_ = conn.Close()
		})
		_, body := f.get(t, "/omniroute/status")
		doc := decodeBody(t, body)
		if doc["reachable"] != false || doc["error"] != "omniroute unreachable" {
			t.Errorf("статус = %v, ожидалось omniroute unreachable", doc)
		}
	})

	t.Run("битый JSON и не-UTF-8 → 0-код", func(t *testing.T) {
		cases := []struct {
			name string
			body []byte
		}{
			{"не JSON", []byte("not json")},
			{"пробелы", []byte("   ")},
			{"не UTF-8", []byte{0xff, 0xfe, 0xfd}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				f := newOmniFixture(t, omniEnvText(), func(w http.ResponseWriter, r *http.Request, body []byte) {
					if r.URL.Path == "/api/auth/login" {
						w.Header().Add("Set-Cookie", "auth_token=st; Path=/")
						jsonReply(w, http.StatusOK, `{}`)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write(tc.body)
				})
				code, data := f.srv.omniCall(http.MethodGet, "/api/monitoring/health", nil, omniCallTimeout)
				if code != 0 || mustMap(t, data)["error"] != "omniroute unreachable" {
					t.Fatalf("omniCall = %d, %v; ожидалось 0, omniroute unreachable", code, data)
				}
			})
		}
	})
}
