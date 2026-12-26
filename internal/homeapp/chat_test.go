package homeapp

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"
)

// --- Вспомогательные средства Task 17 (homeapp chat) ---

const (
	chatHTMLFixture = `<!doctype html><title>Hermes</title><script src="/client.js"></script>`
	chatJSFixture   = "console.log('chat')"
	chatTestCSP     = "default-src 'none'; script-src 'self'; style-src 'unsafe-inline'; connect-src 'self'; frame-ancestors http://192.168.1.100:7575; base-uri 'none'"
)

// chatSessionCall — вызов проверки сессии Homarr (BOARD/api/auth/session).
type chatSessionCall struct {
	method string
	path   string
	cookie string
	auth   string
	host   string
}

// chatHermesCall — вызов стрима Hermes.
type chatHermesCall struct {
	method string
	path   string
	auth   string
	cookie string
	ctype  string
	body   string
}

// chatFixture — приложение `homeapp chat` поверх httptest-заглушек Homarr и
// Hermes: env как в test_chat.py, адреса апстримов — через BaseURLs.
type chatFixture struct {
	t        *testing.T
	env      map[string]string
	baseURLs map[string]string
	handler  *chat
	server   *httptest.Server
	client   *http.Client

	mu          sync.Mutex
	sessions    []chatSessionCall
	hermes      []chatHermesCall
	sessionFunc func(w http.ResponseWriter, r *http.Request)
	streamFunc  func(w http.ResponseWriter, r *http.Request)
}

// defaultChatStream — поток Hermes по умолчанию: один чанк «hi» и [DONE],
// как в test_chat.py::_mock.
func defaultChatStream(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n")
}

// chatWriteJSON — ответ-заглушка с готовым JSON-телом.
func chatWriteJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

// chatSessionReply — заглушка сессии Homarr с заданным статусом и телом.
func chatSessionReply(status int, body string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) { chatWriteJSON(w, status, body) }
}

// newChatFixture поднимает NewChat с фейковыми Homarr и Hermes; overrides
// правят env (пустое значение — удалить переменную, как monkeypatch.delenv).
func newChatFixture(t *testing.T, overrides map[string]string) *chatFixture {
	t.Helper()
	f := &chatFixture{
		t:           t,
		sessionFunc: chatSessionReply(http.StatusOK, `{"user":{"id":"owner"}}`),
		streamFunc:  defaultChatStream,
	}
	board := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.sessions = append(f.sessions, chatSessionCall{
			method: r.Method, path: r.URL.Path, cookie: r.Header.Get("Cookie"),
			auth: r.Header.Get("Authorization"), host: r.Host,
		})
		session := f.sessionFunc
		f.mu.Unlock()
		session(w, r)
	}))
	t.Cleanup(board.Close)
	hermes := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.hermes = append(f.hermes, chatHermesCall{
			method: r.Method, path: r.URL.Path, auth: r.Header.Get("Authorization"),
			cookie: r.Header.Get("Cookie"), ctype: r.Header.Get("Content-Type"), body: string(raw),
		})
		stream := f.streamFunc
		f.mu.Unlock()
		stream(w, r)
	}))
	t.Cleanup(hermes.Close)
	f.env = map[string]string{
		"CHAT_DB":       filepath.Join(t.TempDir(), "messages.sqlite"),
		"CHAT_OWNER":    "owner",
		"CHAT_KEY":      "fixture",
		"CHAT_PROFILES": "prog,research",
	}
	for key, value := range overrides {
		if value == "" {
			delete(f.env, key)
		} else {
			f.env[key] = value
		}
	}
	f.baseURLs = map[string]string{"board": board.URL, "hermes": hermes.URL}
	web := fstest.MapFS{
		"app/chat.html": &fstest.MapFile{Data: []byte(chatHTMLFixture)},
		"app/client.js": &fstest.MapFile{Data: []byte(chatJSFixture)},
	}
	handler, err := NewChat(Config{
		Env:      func(key string) string { return f.env[key] },
		Web:      web,
		BaseURLs: f.baseURLs,
	})
	if err != nil {
		t.Fatalf("NewChat: %v", err)
	}
	f.handler = handler.(*chat)
	f.server = httptest.NewServer(handler)
	t.Cleanup(f.server.Close)
	f.client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	return f
}

// newRequest — запрос как от клиента client.js: Host 192.168.1.100, Origin
// ORIGIN, X-Home-Chat: 1, кука сессии Homarr; edit правит запрос до отправки.
func (f *chatFixture) newRequest(method, target, body string, edit func(*http.Request)) *http.Request {
	f.t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, f.server.URL+target, reader)
	if err != nil {
		f.t.Fatalf("new request: %v", err)
	}
	req.Host = chatHost
	req.Header.Set("Origin", chatOrigin)
	req.Header.Set("X-Home-Chat", "1")
	req.Header.Set("Cookie", "homarr.session-token=dummy")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if edit != nil {
		edit(req)
	}
	return req
}

func (f *chatFixture) do(method, target, body string, edit func(*http.Request)) *apiResponse {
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

func (f *chatFixture) get(target string, edit func(*http.Request)) *apiResponse {
	return f.do(http.MethodGet, target, "", edit)
}

func (f *chatFixture) post(target, body string, edit func(*http.Request)) *apiResponse {
	return f.do(http.MethodPost, target, body, edit)
}

// sendAsync — POST /send в горутине с чтением ответа целиком.
func (f *chatFixture) sendAsync(body string) <-chan chatRawReply {
	done := make(chan chatRawReply, 1)
	go func() {
		req := f.newRequest(http.MethodPost, "/send", body, nil)
		resp, err := f.client.Do(req)
		if err != nil {
			done <- chatRawReply{err: err}
			return
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		done <- chatRawReply{status: resp.StatusCode, body: string(data), err: err}
	}()
	return done
}

type chatRawReply struct {
	status int
	body   string
	err    error
}

func (f *chatFixture) onSession(fn func(http.ResponseWriter, *http.Request)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessionFunc = fn
}

func (f *chatFixture) onStream(fn func(http.ResponseWriter, *http.Request)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.streamFunc = fn
}

func (f *chatFixture) sessionCalls() []chatSessionCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]chatSessionCall(nil), f.sessions...)
}

func (f *chatFixture) hermesCalls() []chatHermesCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]chatHermesCall(nil), f.hermes...)
}

func (f *chatFixture) hermesPaths() []string {
	paths := make([]string, 0, len(f.hermesCalls()))
	for _, call := range f.hermesCalls() {
		paths = append(paths, call.path)
	}
	return paths
}

// db — открытая CHAT_DB теста (схема и миграция — как у приложения).
func (f *chatFixture) db() *sql.DB {
	f.t.Helper()
	db, err := f.handler.openChatDB()
	if err != nil {
		f.t.Fatalf("openChatDB: %v", err)
	}
	f.t.Cleanup(func() { _ = db.Close() })
	return db
}

// insertTurn — прямая запись turn в CHAT_DB теста.
func (f *chatFixture) insertTurn(owner, thread, question, reply, profile string) {
	f.t.Helper()
	if _, err := f.db().Exec(
		"INSERT INTO turns(owner,thread,question,reply,profile) VALUES(?,?,?,?,?)",
		owner, thread, question, reply, profile); err != nil {
		f.t.Fatalf("insert turn: %v", err)
	}
}

// dropCookie/dropOrigin/dropXHome — убрать из запроса куку/Origin/X-Home-Chat.
func dropCookie(r *http.Request) { r.Header.Del("Cookie") }
func dropOrigin(r *http.Request) { r.Header.Del("Origin") }
func dropXHome(r *http.Request)  { r.Header.Del("X-Home-Chat") }

func assertChatBody(t *testing.T, res *apiResponse, want string) {
	t.Helper()
	if res.body != want {
		t.Fatalf("тело ответа:\n got: %s\nwant: %s", res.body, want)
	}
}

// chatThreadFromLine — thread из финальной строки {"thread": "..."} (32 hex).
func chatThreadFromLine(t *testing.T, line string) string {
	t.Helper()
	obj := mustObj(t, decodeTestJSON(t, []byte(line)))
	thread := mustStr(t, obj["thread"])
	if len(thread) != 32 || strings.Trim(thread, "0123456789abcdef") != "" {
		t.Fatalf("thread = %q, want 32 hex", thread)
	}
	return thread
}

// --- Порты homeapp/tests/test_chat.py ---

// TestChatPrivateStream — порт test_chat.py::test_private_stream: без куки
// GET / → 401, POST /send без Origin → 403; с кукой и заголовками — /,
// стрим чанков, запись в turns, /history; смена CHAT_OWNER → 403.
func TestChatPrivateStream(t *testing.T) {
	f := newChatFixture(t, nil)
	if res := f.get("/", dropCookie); res.status != http.StatusUnauthorized {
		t.Fatalf("GET / без куки: %d (%s)", res.status, res.body)
	}
	if res := f.post("/send", `{"text":"demo","thread":""}`, func(r *http.Request) {
		dropCookie(r)
		dropOrigin(r)
	}); res.status != http.StatusForbidden {
		t.Fatalf("POST /send без Origin: %d (%s)", res.status, res.body)
	}
	if res := f.get("/", nil); res.status != http.StatusOK {
		t.Fatalf("GET /: %d (%s)", res.status, res.body)
	}
	reply := f.post("/send", `{"thread":"","text":"demo"}`, nil)
	if reply.status != http.StatusOK {
		t.Fatalf("POST /send: %d (%s)", reply.status, reply.body)
	}
	if !strings.Contains(reply.body, `"chunk": "hi"`) {
		t.Fatalf("в ответе нет чанка: %q", reply.body)
	}
	if paths := f.hermesPaths(); len(paths) != 1 || paths[0] != "/v1/chat/completions" {
		t.Fatalf("пути Hermes: %v", paths)
	}
	chats := mustArr(t, mustObj(t, f.post("/history", "", nil).json(t))["chats"])
	thread := mustStr(t, mustObj(t, chats[0])["thread"])
	turns := mustArr(t, mustObj(t, f.post("/history?thread="+thread, "", nil).json(t))["turns"])
	if got := mustStr(t, mustObj(t, turns[0])["reply"]); got != "hi" {
		t.Fatalf("turn.reply = %q, want hi", got)
	}
	f.env["CHAT_OWNER"] = "other"
	if res := f.post("/history", "", nil); res.status != http.StatusForbidden {
		t.Fatalf("POST /history после смены владельца: %d (%s)", res.status, res.body)
	}
}

// TestChatProfileRouting — порт test_chat.py::test_profile_routing: профиль
// из CHAT_PROFILES уходит на /p/{profile}/v1/chat/completions с model=profile,
// неизвестный профиль — 422; profile сохраняется в turns и chats.
func TestChatProfileRouting(t *testing.T) {
	f := newChatFixture(t, nil)
	if res := f.post("/send", `{"thread":"","text":"demo","profile":"prog"}`, nil); res.status != http.StatusOK {
		t.Fatalf("POST /send profile=prog: %d (%s)", res.status, res.body)
	}
	if paths := f.hermesPaths(); len(paths) != 1 || paths[0] != "/p/prog/v1/chat/completions" {
		t.Fatalf("пути Hermes: %v", paths)
	}
	call := f.hermesCalls()[0]
	assertJSONEqual(t, decodeTestJSON(t, []byte(call.body)),
		`{"model":"prog","messages":[{"role":"user","content":"demo"}],"stream":true}`)
	if res := f.post("/send", `{"thread":"","text":"demo","profile":"root"}`, nil); res.status != http.StatusUnprocessableEntity {
		t.Fatalf("POST /send profile=root: %d (%s)", res.status, res.body)
	}
	assertChatBody(t, f.post("/send", `{"thread":"","text":"demo","profile":"root"}`, nil), `{"detail":"Unprocessable Content"}`)
	chats := mustArr(t, mustObj(t, f.post("/history", "", nil).json(t))["chats"])
	thread := mustStr(t, mustObj(t, chats[0])["thread"])
	turns := mustArr(t, mustObj(t, f.post("/history?thread="+thread, "", nil).json(t))["turns"])
	if got := mustStr(t, mustObj(t, turns[0])["profile"]); got != "prog" {
		t.Fatalf("turn.profile = %q, want prog", got)
	}
	chats = mustArr(t, mustObj(t, f.post("/history", "", nil).json(t))["chats"])
	if got := mustStr(t, mustObj(t, chats[0])["profile"]); got != "prog" {
		t.Fatalf("chats[0].profile = %q, want prog", got)
	}
}

// --- Статика, заголовки безопасности, маршрутизация ---

// TestChatStaticAndRouting — GET / (HTML, за владельцем), GET /client.js
// (без авторизации), заголовки secure-middleware, 404/405/HEAD/слэш.
func TestChatStaticAndRouting(t *testing.T) {
	f := newChatFixture(t, nil)
	res := f.get("/", nil)
	if res.status != http.StatusOK {
		t.Fatalf("GET /: %d (%s)", res.status, res.body)
	}
	if got := res.header.Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Fatalf("Content-Type / = %q", got)
	}
	assertChatBody(t, res, chatHTMLFixture)
	if got := res.header.Get("Cache-Control"); got != "private, no-store" {
		t.Fatalf("Cache-Control = %q", got)
	}
	if got := res.header.Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("Referrer-Policy = %q", got)
	}
	if got := res.header.Get("Content-Security-Policy"); got != chatTestCSP {
		t.Fatalf("CSP = %q", got)
	}

	script := f.get("/client.js", dropCookie)
	if script.status != http.StatusOK {
		t.Fatalf("GET /client.js без куки: %d (%s)", script.status, script.body)
	}
	if got := script.header.Get("Content-Type"); got != "text/javascript; charset=utf-8" {
		t.Fatalf("Content-Type /client.js = %q", got)
	}
	assertChatBody(t, script, chatJSFixture)
	if got := script.header.Get("Content-Security-Policy"); got != chatTestCSP {
		t.Fatalf("CSP /client.js = %q", got)
	}

	// 401 тоже с заголовками безопасности
	unauth := f.get("/", dropCookie)
	assertChatBody(t, unauth, `{"detail":"Unauthorized"}`)
	if got := unauth.header.Get("Content-Security-Policy"); got != chatTestCSP {
		t.Fatalf("CSP 401 = %q", got)
	}
	if got := unauth.header.Get("Cache-Control"); got != "private, no-store" {
		t.Fatalf("Cache-Control 401 = %q", got)
	}

	// 404/405 — форма FastAPI
	notFound := f.get("/index.html", nil)
	if notFound.status != http.StatusNotFound {
		t.Fatalf("GET /index.html: %d", notFound.status)
	}
	assertChatBody(t, notFound, `{"detail":"Not Found"}`)
	if got := notFound.header.Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type 404 = %q", got)
	}

	cases := []struct {
		method, target, allow string
	}{
		{http.MethodPost, "/", "GET"},
		{http.MethodHead, "/", "GET"},
		{http.MethodOptions, "/", "GET"},
		{http.MethodGet, "/send", "POST"},
		{http.MethodHead, "/send", "POST"},
		{http.MethodGet, "/history", "POST"},
		{http.MethodPost, "/client.js", "GET"},
	}
	for _, tc := range cases {
		res := f.do(tc.method, tc.target, "", nil)
		if res.status != http.StatusMethodNotAllowed {
			t.Fatalf("%s %s: %d (%s)", tc.method, tc.target, res.status, res.body)
		}
		if got := res.header.Get("Allow"); got != tc.allow {
			t.Fatalf("%s %s: Allow = %q, want %q", tc.method, tc.target, got, tc.allow)
		}
		if tc.method != http.MethodHead {
			assertChatBody(t, res, `{"detail":"Method Not Allowed"}`)
		}
	}

	// "/x/" → 307 на "/x" (redirect_slashes FastAPI), до авторизации
	redirect := f.do(http.MethodPost, "/send/", `{}`, func(r *http.Request) { r.Host = "192.168.1.100:7576" })
	if redirect.status != http.StatusTemporaryRedirect {
		t.Fatalf("POST /send/: %d", redirect.status)
	}
	if got := redirect.header.Get("Location"); got != "http://192.168.1.100:7576/send" {
		t.Fatalf("Location = %q", got)
	}
	if got := f.get("/client.js/", nil).header.Get("Location"); got != "http://192.168.1.100/client.js" {
		t.Fatalf("Location /client.js/ = %q", got)
	}
	if res := f.get("/nope/", nil); res.status != http.StatusNotFound {
		t.Fatalf("GET /nope/: %d", res.status)
	}
}

// TestChatHostCheck — TrustedHostMiddleware: Host не 192.168.1.100 → 400
// текстом «Invalid host header» (как Starlette; заголовки secure остаются).
func TestChatHostCheck(t *testing.T) {
	f := newChatFixture(t, nil)
	for _, host := range []string{"evil.example", "192.168.1.101", "127.0.0.1:7576", "192.168.1.100.evil", "192.168.1.100."} {
		for _, target := range []string{"/", "/client.js", "/history", "/send"} {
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
			if got := res.header.Get("Content-Security-Policy"); got != chatTestCSP {
				t.Fatalf("Host %q: CSP = %q", host, got)
			}
		}
	}
	if calls := f.sessionCalls(); len(calls) != 0 {
		t.Fatalf("при чужом Host сессия Homarr вызывалась %d раз", len(calls))
	}
	if res := f.get("/", func(r *http.Request) { r.Host = "192.168.1.100:7576" }); res.status != http.StatusOK {
		t.Fatalf("Host с портом: %d (%s)", res.status, res.body)
	}
}

// TestChatPostGuards — POST с чужим Origin или без X-Home-Chat → 403,
// сессия Homarr не вызывается; на GET проверка Origin не действует.
func TestChatPostGuards(t *testing.T) {
	f := newChatFixture(t, nil)
	body := `{"thread":"","text":"demo"}`
	cases := []struct {
		name string
		edit func(*http.Request)
	}{
		{"чужой Origin", func(r *http.Request) { r.Header.Set("Origin", "http://192.168.1.99:7576") }},
		{"без Origin", dropOrigin},
		{"Origin с хвостом", func(r *http.Request) { r.Header.Set("Origin", chatOrigin+"/") }},
		{"без X-Home-Chat", dropXHome},
		{"X-Home-Chat=0", func(r *http.Request) { r.Header.Set("X-Home-Chat", "0") }},
	}
	for _, tc := range cases {
		for _, target := range []string{"/send", "/history"} {
			res := f.post(target, body, tc.edit)
			if res.status != http.StatusForbidden {
				t.Fatalf("%s %s: %d (%s)", tc.name, target, res.status, res.body)
			}
			assertChatBody(t, res, `{"detail":"Forbidden"}`)
		}
	}
	if calls := f.sessionCalls(); len(calls) != 0 {
		t.Fatalf("сессия Homarr вызывалась %d раз при отказе по Origin", len(calls))
	}
	if res := f.get("/", dropOrigin); res.status != http.StatusOK {
		t.Fatalf("GET / без Origin: %d (%s)", res.status, res.body)
	}
}

// --- Владелец и сессия Homarr ---

// TestChatOwnerSession — проверка сессии Homarr: 401 без куки/CHAT_OWNER,
// 403 при чужом владельце или неверном ответе доски, 503 при сбое/не-JSON,
// 500 при user не-словаре (AttributeError в chat.py).
func TestChatOwnerSession(t *testing.T) {
	f := newChatFixture(t, nil)
	if res := f.post("/history", "", dropCookie); res.status != http.StatusUnauthorized {
		t.Fatalf("без куки: %d (%s)", res.status, res.body)
	} else {
		assertChatBody(t, res, `{"detail":"Unauthorized"}`)
	}
	if calls := f.sessionCalls(); len(calls) != 0 {
		t.Fatalf("без куки сессия вызывалась %d раз", len(calls))
	}

	noOwner := newChatFixture(t, map[string]string{"CHAT_OWNER": ""})
	if res := noOwner.post("/history", "", nil); res.status != http.StatusUnauthorized {
		t.Fatalf("без CHAT_OWNER: %d (%s)", res.status, res.body)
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
		{"сессия массивом", 200, `[1,2]`, 403, `{"detail":"Forbidden"}`},
		{"доска 403", 403, `{"user":{"id":"owner"}}`, 403, `{"detail":"Forbidden"}`},
		{"доска 500 с JSON", 500, `{"x":1}`, 403, `{"detail":"Forbidden"}`},
		{"доска 500 без JSON", 500, `oops`, 503, `{"detail":"Service Unavailable"}`},
		{"доска 200 не-JSON", 200, `<html>`, 503, `{"detail":"Service Unavailable"}`},
		{"user не словарь", 200, `{"user":"owner"}`, 500, `Internal Server Error`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f.onSession(chatSessionReply(tc.status, tc.body))
			res := f.post("/history", "", nil)
			if res.status != tc.want {
				t.Fatalf("статус %d, want %d (%s)", res.status, tc.want, res.body)
			}
			assertChatBody(t, res, tc.reply)
			if tc.want == 500 {
				if got := res.header.Get("Content-Type"); got != "text/plain; charset=utf-8" {
					t.Fatalf("Content-Type 500 = %q", got)
				}
			}
		})
	}
}

// TestChatSessionRequest — запрос к доске: GET BOARD/api/auth/session с
// куками сессии и без Authorization.
func TestChatSessionRequest(t *testing.T) {
	f := newChatFixture(t, nil)
	if res := f.post("/history", "", func(r *http.Request) {
		r.Header.Set("Cookie", "theme=dark; homarr.session-token=abc; homarr-session-token=def; other=1")
	}); res.status != http.StatusOK {
		t.Fatalf("POST /history: %d (%s)", res.status, res.body)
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
}

// TestChatBoardUnreachable — недоступная доска → 503.
func TestChatBoardUnreachable(t *testing.T) {
	f := newChatFixture(t, nil)
	f.baseURLs["board"] = closedURL(t)
	res := f.post("/history", "", nil)
	if res.status != http.StatusServiceUnavailable {
		t.Fatalf("недоступная доска: %d (%s)", res.status, res.body)
	}
	assertChatBody(t, res, `{"detail":"Service Unavailable"}`)
}

// --- /send: стрим ---

// TestChatSendConflictDuringStream — второй /send во время активного стрима
// → 409 (до Hermes не доходит), после завершения стрима снова можно.
func TestChatSendConflictDuringStream(t *testing.T) {
	f := newChatFixture(t, nil)
	started := make(chan struct{})
	release := make(chan struct{})
	f.onStream(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"one\"}}]}\n\n")
		flusher.Flush()
		close(started)
		<-release
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		flusher.Flush()
	})
	done := f.sendAsync(`{"thread":"","text":"first"}`)
	<-started
	second := f.post("/send", `{"thread":"","text":"second"}`, nil)
	if second.status != http.StatusConflict {
		t.Fatalf("второй /send во время стрима: %d (%s)", second.status, second.body)
	}
	assertChatBody(t, second, `{"detail":"Conflict"}`)
	if calls := f.hermesCalls(); len(calls) != 1 {
		t.Fatalf("во время стрима вызовов Hermes %d, want 1", len(calls))
	}
	close(release)
	first := <-done
	if first.err != nil || first.status != http.StatusOK {
		t.Fatalf("первый стрим: status %d, err %v", first.status, first.err)
	}
	lines := strings.Split(strings.TrimSuffix(first.body, "\n"), "\n")
	if len(lines) != 2 || lines[0] != `{"chunk": "one"}` {
		t.Fatalf("строки стрима: %q", first.body)
	}
	_ = chatThreadFromLine(t, lines[1])

	f.onStream(defaultChatStream)
	if res := f.post("/send", `{"thread":"","text":"third"}`, nil); res.status != http.StatusOK {
		t.Fatalf("после завершения стрима: %d (%s)", res.status, res.body)
	}
}

// TestChatUpstreamFailures — сбой апстрима всегда даёт строку {"error":true}
// и не пишет turn.
func TestChatUpstreamFailures(t *testing.T) {
	cases := []struct {
		name   string
		stream func(http.ResponseWriter, *http.Request)
		want   string
	}{
		{"обрыв без [DONE]", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"half\"}}]}\n\n")
		}, "{\"chunk\": \"half\"}\n{\"error\":true}\n"},
		{"обрыв соединения", func(w http.ResponseWriter, _ *http.Request) {
			flusher, _ := w.(http.Flusher)
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"half\"}}]}\n\n")
			flusher.Flush()
			panic(http.ErrAbortHandler)
		}, "{\"chunk\": \"half\"}\n{\"error\":true}\n"},
		{"апстрим 500", func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "nope", http.StatusInternalServerError)
		}, "{\"error\":true}\n"},
		{"[DONE] без чанков", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		}, "{\"error\":true}\n"},
		{"событие error", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "data: {\"error\":\"boom\"}\n\ndata: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n\n")
		}, "{\"error\":true}\n"},
		{"невалидный JSON в data", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "data: {oops\n\n")
		}, "{\"error\":true}\n"},
		{"пустой поток", func(w http.ResponseWriter, _ *http.Request) {}, "{\"error\":true}\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newChatFixture(t, nil)
			f.onStream(tc.stream)
			res := f.post("/send", `{"thread":"","text":"demo"}`, nil)
			if res.status != http.StatusOK {
				t.Fatalf("статус %d, want 200 (%s)", res.status, res.body)
			}
			if got := res.header.Get("Content-Type"); got != "application/x-ndjson" {
				t.Fatalf("Content-Type = %q", got)
			}
			assertChatBody(t, res, tc.want)
			hist := mustObj(t, f.post("/history", "", nil).json(t))
			if chats := mustArr(t, hist["chats"]); len(chats) != 0 {
				t.Fatalf("после сбоя записан turn: %v", chats)
			}
		})
	}
}

// TestChatHermesUnreachable — Hermes недоступен → 200 и {"error":true}.
func TestChatHermesUnreachable(t *testing.T) {
	f := newChatFixture(t, nil)
	f.baseURLs["hermes"] = closedURL(t)
	res := f.post("/send", `{"thread":"","text":"demo"}`, nil)
	if res.status != http.StatusOK {
		t.Fatalf("статус %d (%s)", res.status, res.body)
	}
	assertChatBody(t, res, "{\"error\":true}\n")
}

// TestChatOwnerRecheck — перепроверка владельца во время стрима: сессия
// доски отдаёт уже другого пользователя → {"error":true} без записи turn.
func TestChatOwnerRecheck(t *testing.T) {
	f := newChatFixture(t, nil)
	f.handler.recheck = 50 * time.Millisecond
	var calls atomic.Int32
	f.onSession(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			chatWriteJSON(w, http.StatusOK, `{"user":{"id":"owner"}}`)
			return
		}
		chatWriteJSON(w, http.StatusOK, `{"user":{"id":"other"}}`)
	})
	f.onStream(func(w http.ResponseWriter, r *http.Request) {
		flusher, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"one\"}}]}\n\n")
		flusher.Flush()
		time.Sleep(200 * time.Millisecond)
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"two\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		flusher.Flush()
	})
	res := f.post("/send", `{"thread":"","text":"demo"}`, nil)
	assertChatBody(t, res, "{\"chunk\": \"one\"}\n{\"error\":true}\n")
	if got := calls.Load(); got != 2 {
		t.Fatalf("проверок сессии %d, want 2", got)
	}
	var turns int
	if err := f.db().QueryRow("SELECT COUNT(*) FROM turns").Scan(&turns); err != nil {
		t.Fatalf("count turns: %v", err)
	}
	if turns != 0 {
		t.Fatalf("при потере владельца записано turn: %d", turns)
	}
}

// TestChatUpstreamRequest — запрос к Hermes: путь, Bearer CHAT_KEY,
// Content-Type, без кук; тело — model/messages/stream в порядке chat.py.
func TestChatUpstreamRequest(t *testing.T) {
	f := newChatFixture(t, nil)
	if res := f.post("/send", `{"thread":"","text":"demo"}`, nil); res.status != http.StatusOK {
		t.Fatalf("POST /send: %d (%s)", res.status, res.body)
	}
	call := f.hermesCalls()[0]
	if call.method != http.MethodPost {
		t.Fatalf("метод Hermes = %s", call.method)
	}
	if call.auth != "Bearer fixture" {
		t.Fatalf("Authorization Hermes = %q", call.auth)
	}
	if call.cookie != "" {
		t.Fatalf("Hermes получил Cookie = %q", call.cookie)
	}
	if call.ctype != "application/json" {
		t.Fatalf("Content-Type Hermes = %q", call.ctype)
	}
	assertChatBody(t, &apiResponse{body: call.body},
		`{"model":"hermes-agent","messages":[{"role":"user","content":"demo"}],"stream":true}`)
}

// TestChatNDJSONEncoding — формат строк NDJSON как json.dumps Python:
// пробел после двоеточия, не-ASCII — \uXXXX (суррогатные пары вне BMP),
// кавычки/слэши/управляющие экранируются, <, >, & и / — нет.
func TestChatNDJSONEncoding(t *testing.T) {
	f := newChatFixture(t, nil)
	chunks := []string{"привет", `"quote"`, `back\slash`, "<tag>&", "emoji 😀", "tab\tnl\n"}
	f.onStream(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, chunk := range chunks {
			event, _ := json.Marshal(map[string]any{
				"choices": []any{map[string]any{"delta": map[string]any{"content": chunk}}},
			})
			_, _ = io.WriteString(w, "data: "+string(event)+"\n\n")
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	})
	res := f.post("/send", `{"thread":"","text":"demo"}`, nil)
	if res.status != http.StatusOK {
		t.Fatalf("POST /send: %d (%s)", res.status, res.body)
	}
	lines := strings.Split(strings.TrimSuffix(res.body, "\n"), "\n")
	want := []string{
		`{"chunk": "\u043f\u0440\u0438\u0432\u0435\u0442"}`,
		`{"chunk": "\"quote\""}`,
		`{"chunk": "back\\slash"}`,
		`{"chunk": "<tag>&"}`,
		`{"chunk": "emoji \ud83d\ude00"}`,
		`{"chunk": "tab\tnl\n"}`,
	}
	if len(lines) != len(want)+1 {
		t.Fatalf("строк %d, want %d: %q", len(lines), len(want)+1, res.body)
	}
	for i, w := range want {
		if lines[i] != w {
			t.Fatalf("строка %d:\n got: %s\nwant: %s", i, lines[i], w)
		}
	}
	thread := chatThreadFromLine(t, lines[len(want)])
	if !strings.HasPrefix(lines[len(want)], `{"thread": "`) {
		t.Fatalf("финальная строка: %s", lines[len(want)])
	}
	// reply в истории — исходный текст чанков
	turns := mustArr(t, mustObj(t, f.post("/history?thread="+thread, "", nil).json(t))["turns"])
	if got := mustStr(t, mustObj(t, turns[0])["reply"]); got != strings.Join(chunks, "") {
		t.Fatalf("reply = %q", got)
	}
}

// TestChatContinueThread — продолжение существующего треда: контекст из
// истории, тот же thread в ответе и в turns.
func TestChatContinueThread(t *testing.T) {
	f := newChatFixture(t, nil)
	thread := strings.Repeat("b", 32)
	f.insertTurn("owner", thread, "old question", "old reply", "")
	res := f.post("/send", `{"thread":"`+thread+`","text":"next"}`, nil)
	if res.status != http.StatusOK {
		t.Fatalf("POST /send в существующий тред: %d (%s)", res.status, res.body)
	}
	lines := strings.Split(strings.TrimSuffix(res.body, "\n"), "\n")
	if got := chatThreadFromLine(t, lines[len(lines)-1]); got != thread {
		t.Fatalf("thread в ответе = %q, want %q", got, thread)
	}
	assertJSONEqual(t, decodeTestJSON(t, []byte(f.hermesCalls()[0].body)),
		`{"model":"hermes-agent","messages":[{"role":"user","content":"old question"},{"role":"assistant","content":"old reply"},{"role":"user","content":"next"}],"stream":true}`)
	turns := mustArr(t, mustObj(t, f.post("/history?thread="+thread, "", nil).json(t))["turns"])
	if len(turns) != 2 {
		t.Fatalf("turns в треде %d, want 2", len(turns))
	}
	if got := mustStr(t, mustObj(t, turns[1])["question"]); got != "next" {
		t.Fatalf("новый turn: %v", turns[1])
	}
}

// TestChatUnknownThread — /send в несуществующий тред (валидный hex) → 404,
// в тред другого владельца — тоже 404.
func TestChatUnknownThread(t *testing.T) {
	f := newChatFixture(t, nil)
	thread := strings.Repeat("c", 32)
	res := f.post("/send", `{"thread":"`+thread+`","text":"demo"}`, nil)
	if res.status != http.StatusNotFound {
		t.Fatalf("неизвестный тред: %d (%s)", res.status, res.body)
	}
	assertChatBody(t, res, `{"detail":"Not Found"}`)
	f.insertTurn("other", thread, "q", "r", "")
	if res := f.post("/send", `{"thread":"`+thread+`","text":"demo"}`, nil); res.status != http.StatusNotFound {
		t.Fatalf("тред другого владельца: %d (%s)", res.status, res.body)
	}
	if calls := f.hermesCalls(); len(calls) != 0 {
		t.Fatalf("Hermes вызывался %d раз", len(calls))
	}
	// лок не залипает после 404
	if res := f.post("/send", `{"thread":"","text":"demo"}`, nil); res.status != http.StatusOK {
		t.Fatalf("/send после 404: %d (%s)", res.status, res.body)
	}
}

// --- /history ---

// TestChatHistoryEndpoint — chats (порядок, title 55, max(profile)),
// turns (последние 20, по возрастанию), изоляция владельцев, пустые срезы.
func TestChatHistoryEndpoint(t *testing.T) {
	f := newChatFixture(t, nil)
	empty := f.post("/history", "", nil)
	if empty.status != http.StatusOK {
		t.Fatalf("POST /history: %d", empty.status)
	}
	assertChatBody(t, empty, `{"chats":[],"turns":[]}`)

	db := f.db()
	threadA := strings.Repeat("a", 32)
	long := strings.Repeat("ж", 60)
	for i := 0; i < 25; i++ {
		profile := ""
		if i == 20 {
			profile = "prog"
		}
		question := fmt.Sprintf("q%d", i+1)
		if i == 0 {
			question = long
		}
		if _, err := db.Exec("INSERT INTO turns(owner,thread,question,reply,profile) VALUES(?,?,?,?,?)",
			"owner", threadA, question, "r", profile); err != nil {
			t.Fatalf("insert: %v", err)
		}
	}
	threadB := strings.Repeat("b", 32)
	if _, err := db.Exec("INSERT INTO turns(owner,thread,question,reply,profile) VALUES(?,?,?,?,?)",
		"owner", threadB, long, "r", ""); err != nil {
		t.Fatalf("insert: %v", err)
	}
	// чужие записи не видны
	if _, err := db.Exec("INSERT INTO turns(owner,thread,question,reply,profile) VALUES(?,?,?,?,?)",
		"other", threadA, "secret", "r", "prog"); err != nil {
		t.Fatalf("insert: %v", err)
	}

	res := f.post("/history", "", nil)
	hist := mustObj(t, res.json(t))
	chats := mustArr(t, hist["chats"])
	if len(chats) != 2 {
		t.Fatalf("chats: %v", chats)
	}
	assertJSONEqual(t, chats[0], `{"thread":"`+threadB+`","title":"`+strings.Repeat("ж", 55)+`","profile":""}`)
	// тот же SQL, что в chat.py: max(profile) = prog, bare-колонки — как их
	// выбирает SQLite (проверено на Python 3.14 + sqlite 3.46: title = q25)
	assertJSONEqual(t, chats[1], `{"thread":"`+threadA+`","title":"q25","profile":"prog"}`)
	if turns := mustArr(t, hist["turns"]); len(turns) != 0 {
		t.Fatalf("turns без thread: %v", turns)
	}

	turnsRes := mustObj(t, f.post("/history?thread="+threadA, "", nil).json(t))
	turns := mustArr(t, turnsRes["turns"])
	if len(turns) != 20 {
		t.Fatalf("turns треда: %d, want 20", len(turns))
	}
	if got := mustNum(t, mustObj(t, turns[0])["id"]); got != 6 {
		t.Fatalf("первый turn id = %d, want 6", got)
	}
	if got := mustNum(t, mustObj(t, turns[19])["id"]); got != 25 {
		t.Fatalf("последний turn id = %d, want 25", got)
	}
	if got := mustStr(t, mustObj(t, turns[5])["question"]); got != "q11" {
		t.Fatalf("turn id 11 question = %q", got)
	}
	assertJSONEqual(t, turns[0],
		`{"id":6,"question":"q6","reply":"r","profile":""}`)
	if got := mustStr(t, mustObj(t, turns[15])["profile"]); got != "prog" {
		t.Fatalf("turn id 21 profile = %q, want prog", got)
	}
	if got := mustStr(t, mustObj(t, turns[15])["question"]); got != "q21" {
		t.Fatalf("turn id 21 question = %q", got)
	}

	// неизвестный тред — пустой список, не null
	unknown := f.post("/history?thread="+strings.Repeat("d", 32), "", nil)
	if unknown.body != `{"chats":[],"turns":[]}` && !strings.HasSuffix(unknown.body, `"turns":[]}`) {
		t.Fatalf("неизвестный тред: %s", unknown.body)
	}
}

// TestChatHistoryThreadsLimit — не больше 50 диалогов, свежие первыми.
func TestChatHistoryThreadsLimit(t *testing.T) {
	f := newChatFixture(t, nil)
	db := f.db()
	for i := 1; i <= 52; i++ {
		if _, err := db.Exec("INSERT INTO turns(owner,thread,question,reply,profile) VALUES(?,?,?,?,?)",
			"owner", fmt.Sprintf("%032x", i), fmt.Sprintf("q%d", i), "r", ""); err != nil {
			t.Fatalf("insert: %v", err)
		}
	}
	chats := mustArr(t, mustObj(t, f.post("/history", "", nil).json(t))["chats"])
	if len(chats) != 50 {
		t.Fatalf("chats: %d, want 50", len(chats))
	}
	if got := mustStr(t, mustObj(t, chats[0])["thread"]); got != fmt.Sprintf("%032x", 52) {
		t.Fatalf("первый диалог = %q", got)
	}
	if got := mustStr(t, mustObj(t, chats[49])["thread"]); got != fmt.Sprintf("%032x", 3) {
		t.Fatalf("последний диалог = %q, want ...003", got)
	}
}

// TestChatContextWindow — в контекст Hermes идут последние 6 пар (question,
// reply[:6000]) и новый вопрос.
func TestChatContextWindow(t *testing.T) {
	f := newChatFixture(t, nil)
	thread := strings.Repeat("e", 32)
	db := f.db()
	for i := 1; i <= 8; i++ {
		reply := fmt.Sprintf("r%d", i)
		if i == 4 {
			reply = strings.Repeat("я", 6005)
		}
		if _, err := db.Exec("INSERT INTO turns(owner,thread,question,reply,profile) VALUES(?,?,?,?,?)",
			"owner", thread, fmt.Sprintf("q%d", i), reply, ""); err != nil {
			t.Fatalf("insert: %v", err)
		}
	}
	if res := f.post("/send", `{"thread":"`+thread+`","text":"new"}`, nil); res.status != http.StatusOK {
		t.Fatalf("POST /send: %d (%s)", res.status, res.body)
	}
	body := mustObj(t, decodeTestJSON(t, []byte(f.hermesCalls()[0].body)))
	if mustStr(t, body["model"]) != "hermes-agent" || body["stream"] != true {
		t.Fatalf("model/stream: %v", body)
	}
	messages := mustArr(t, body["messages"])
	if len(messages) != 13 {
		t.Fatalf("сообщений %d, want 13", len(messages))
	}
	for i := 0; i < 6; i++ {
		user := mustObj(t, messages[2*i])
		assistant := mustObj(t, messages[2*i+1])
		wantQ := fmt.Sprintf("q%d", i+3)
		if mustStr(t, user["role"]) != "user" || mustStr(t, user["content"]) != wantQ {
			t.Fatalf("сообщение %d: %v", 2*i, user)
		}
		if mustStr(t, assistant["role"]) != "assistant" {
			t.Fatalf("сообщение %d: %v", 2*i+1, assistant)
		}
		content := mustStr(t, assistant["content"])
		if i == 1 {
			if got := len([]rune(content)); got != 6000 {
				t.Fatalf("reply в контексте: %d символов, want 6000", got)
			}
		} else if want := fmt.Sprintf("r%d", i+3); content != want {
			t.Fatalf("reply в контексте = %q, want %q", content, want)
		}
	}
	last := mustObj(t, messages[12])
	if mustStr(t, last["role"]) != "user" || mustStr(t, last["content"]) != "new" {
		t.Fatalf("последнее сообщение: %v", last)
	}
}

// --- Валидация /send (форма pydantic/FastAPI) ---

// TestChatValidation — ошибки тела /send: список {"detail":[...]} pydantic
// v2 (type/loc/msg/input/ctx) в порядке полей thread, text, profile, затем
// extra_forbidden в порядке ключей тела; json_invalid — до проверки владельца.
func TestChatValidation(t *testing.T) {
	f := newChatFixture(t, nil)
	cases := []struct {
		name string
		body string
		edit func(*http.Request)
		want string
	}{
		{"лишнее поле", `{"thread":"","text":"demo","bogus":1}`, nil,
			`{"detail":[{"type":"extra_forbidden","loc":["body","bogus"],"msg":"Extra inputs are not permitted","input":1}]}`},
		{"несколько лишних полей", `{"thread":"","text":"a","z":1,"b":2}`, nil,
			`{"detail":[{"type":"extra_forbidden","loc":["body","z"],"msg":"Extra inputs are not permitted","input":1},{"type":"extra_forbidden","loc":["body","b"],"msg":"Extra inputs are not permitted","input":2}]}`},
		{"пустой объект", `{}`, nil,
			`{"detail":[{"type":"missing","loc":["body","thread"],"msg":"Field required","input":{}},{"type":"missing","loc":["body","text"],"msg":"Field required","input":{}}]}`},
		{"thread не hex32", `{"thread":"ZZ","text":"demo"}`, nil,
			`{"detail":[{"type":"string_pattern_mismatch","loc":["body","thread"],"msg":"String should match pattern '^([a-f0-9]{32})?$'","input":"ZZ","ctx":{"pattern":"^([a-f0-9]{32})?$"}}]}`},
		{"thread с переводом строки", `{"thread":"` + strings.Repeat("a", 32) + `\n","text":"demo"}`, nil,
			`{"detail":[{"type":"string_pattern_mismatch","loc":["body","thread"],"msg":"String should match pattern '^([a-f0-9]{32})?$'","input":"` + strings.Repeat("a", 32) + `\n","ctx":{"pattern":"^([a-f0-9]{32})?$"}}]}`},
		{"thread не строка", `{"thread":null,"text":"demo"}`, nil,
			`{"detail":[{"type":"string_type","loc":["body","thread"],"msg":"Input should be a valid string","input":null}]}`},
		{"text пустой", `{"thread":"","text":""}`, nil,
			`{"detail":[{"type":"string_too_short","loc":["body","text"],"msg":"String should have at least 1 character","input":"","ctx":{"min_length":1}}]}`},
		{"text не строка", `{"thread":"","text":5}`, nil,
			`{"detail":[{"type":"string_type","loc":["body","text"],"msg":"Input should be a valid string","input":5}]}`},
		{"text bool", `{"thread":"","text":true}`, nil,
			`{"detail":[{"type":"string_type","loc":["body","text"],"msg":"Input should be a valid string","input":true}]}`},
		{"profile не подходит", `{"thread":"","text":"demo","profile":"Prog"}`, nil,
			`{"detail":[{"type":"string_pattern_mismatch","loc":["body","profile"],"msg":"String should match pattern '^([a-z][a-z0-9-]{0,15})?$'","input":"Prog","ctx":{"pattern":"^([a-z][a-z0-9-]{0,15})?$"}}]}`},
		{"profile не строка", `{"thread":"","text":"demo","profile":5}`, nil,
			`{"detail":[{"type":"string_type","loc":["body","profile"],"msg":"Input should be a valid string","input":5}]}`},
		{"порядок ошибок pydantic", `{"bogus":1,"text":""}`, nil,
			`{"detail":[{"type":"missing","loc":["body","thread"],"msg":"Field required","input":{"bogus":1,"text":""}},{"type":"string_too_short","loc":["body","text"],"msg":"String should have at least 1 character","input":"","ctx":{"min_length":1}},{"type":"extra_forbidden","loc":["body","bogus"],"msg":"Extra inputs are not permitted","input":1}]}`},
		{"ошибка поля и лишнее поле", `{"thread":"ZZ","bogus":1}`, nil,
			`{"detail":[{"type":"string_pattern_mismatch","loc":["body","thread"],"msg":"String should match pattern '^([a-f0-9]{32})?$'","input":"ZZ","ctx":{"pattern":"^([a-f0-9]{32})?$"}},{"type":"missing","loc":["body","text"],"msg":"Field required","input":{"thread":"ZZ","bogus":1}},{"type":"extra_forbidden","loc":["body","bogus"],"msg":"Extra inputs are not permitted","input":1}]}`},
		{"массив вместо объекта", `[]`, nil,
			`{"detail":[{"type":"model_attributes_type","loc":["body"],"msg":"Input should be a valid dictionary or object to extract fields from","input":[]}]}`},
		{"строка вместо объекта", `"x"`, nil,
			`{"detail":[{"type":"model_attributes_type","loc":["body"],"msg":"Input should be a valid dictionary or object to extract fields from","input":"x"}]}`},
		{"число вместо объекта", `123`, nil,
			`{"detail":[{"type":"model_attributes_type","loc":["body"],"msg":"Input should be a valid dictionary or object to extract fields from","input":123}]}`},
		{"null вместо объекта", `null`, nil,
			`{"detail":[{"type":"missing","loc":["body"],"msg":"Field required","input":null}]}`},
		{"пустое тело", ``, nil,
			`{"detail":[{"type":"missing","loc":["body"],"msg":"Field required","input":null}]}`},
		{"невалидный JSON", `{"a": }`, nil,
			`{"detail":[{"type":"json_invalid","loc":["body",6],"msg":"JSON decode error","input":{},"ctx":{"error":"Expecting value"}}]}`},
		{"не-JSON Content-Type", `{"thread":"","text":"demo"}`, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") },
			`{"detail":[{"type":"model_attributes_type","loc":["body"],"msg":"Input should be a valid dictionary or object to extract fields from","input":"{\"thread\":\"\",\"text\":\"demo\"}"}]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := f.post("/send", tc.body, tc.edit)
			if res.status != http.StatusUnprocessableEntity {
				t.Fatalf("статус %d, want 422 (%s)", res.status, res.body)
			}
			assertChatBody(t, res, tc.want)
			if res.header.Get("Content-Type") != "application/json" {
				t.Fatalf("Content-Type = %q", res.header.Get("Content-Type"))
			}
		})
	}
	if calls := f.hermesCalls(); len(calls) != 0 {
		t.Fatalf("при ошибках валидации Hermes вызывался %d раз", len(calls))
	}

	// text длиннее 6000 символов — string_too_long с ctx.max_length
	long := f.post("/send", `{"thread":"","text":"`+strings.Repeat("x", 6001)+`"}`, nil)
	if long.status != http.StatusUnprocessableEntity {
		t.Fatalf("text 6001: %d", long.status)
	}
	if !strings.Contains(long.body, `{"type":"string_too_long","loc":["body","text"],"msg":"String should have at most 6000 characters","input":"`) ||
		!strings.Contains(long.body, `"ctx":{"max_length":6000}}]}`) {
		t.Fatalf("text 6001: %s", long.body)
	}
	// 6000 символов (кириллицей) — допустимо
	if res := f.post("/send", `{"thread":"","text":"`+strings.Repeat("я", 6000)+`"}`, nil); res.status != http.StatusOK {
		t.Fatalf("text 6000: %d (%s)", res.status, res.body)
	}
}

// TestChatValidationOrder — синтаксическая ошибка JSON → 422 до проверки
// владельца; ошибки полей — после неё (без куки/Origin сначала 403/401).
func TestChatValidationOrder(t *testing.T) {
	f := newChatFixture(t, nil)
	bad := f.post("/send", `{"a": }`, func(r *http.Request) {
		dropCookie(r)
		dropOrigin(r)
	})
	if bad.status != http.StatusUnprocessableEntity {
		t.Fatalf("битый JSON без куки: %d (%s)", bad.status, bad.body)
	}
	if !strings.Contains(bad.body, `"type":"json_invalid"`) {
		t.Fatalf("битый JSON: %s", bad.body)
	}
	if calls := f.sessionCalls(); len(calls) != 0 {
		t.Fatalf("на битом JSON сессия вызывалась %d раз", len(calls))
	}
	fields := f.post("/send", `{}`, func(r *http.Request) {
		dropCookie(r)
		dropOrigin(r)
	})
	if fields.status != http.StatusForbidden {
		t.Fatalf("пустой объект без Origin: %d (%s)", fields.status, fields.body)
	}
	noCookie := f.post("/send", `{}`, dropCookie)
	if noCookie.status != http.StatusUnauthorized {
		t.Fatalf("пустой объект без куки: %d (%s)", noCookie.status, noCookie.body)
	}
	nonJSON := f.post("/send", `{"a": }`, func(r *http.Request) {
		r.Header.Set("Content-Type", "text/plain")
		dropOrigin(r)
	})
	if nonJSON.status != http.StatusForbidden {
		t.Fatalf("не-JSON Content-Type без Origin: %d (%s)", nonJSON.status, nonJSON.body)
	}
}

// TestChatSendContentErrors — HTTPException(422) после валидации: текст из
// пробелов и профиль не из CHAT_PROFILES → {"detail":"Unprocessable Content"}.
func TestChatSendContentErrors(t *testing.T) {
	f := newChatFixture(t, nil)
	blank := f.post("/send", `{"thread":"","text":"   "}`, nil)
	if blank.status != http.StatusUnprocessableEntity {
		t.Fatalf("текст из пробелов: %d (%s)", blank.status, blank.body)
	}
	assertChatBody(t, blank, `{"detail":"Unprocessable Content"}`)
	unicodeSpace := f.post("/send", `{"thread":"","text":"\u00a0\u2003"}`, nil)
	assertChatBody(t, unicodeSpace, `{"detail":"Unprocessable Content"}`)
	root := f.post("/send", `{"thread":"","text":"demo","profile":"root"}`, nil)
	if root.status != http.StatusUnprocessableEntity {
		t.Fatalf("profile=root: %d (%s)", root.status, root.body)
	}
	assertChatBody(t, root, `{"detail":"Unprocessable Content"}`)
	// без CHAT_PROFILES любой профиль запрещён
	f.env["CHAT_PROFILES"] = ""
	empty := f.post("/send", `{"thread":"","text":"demo","profile":"prog"}`, nil)
	assertChatBody(t, empty, `{"detail":"Unprocessable Content"}`)
	if calls := f.hermesCalls(); len(calls) != 0 {
		t.Fatalf("Hermes вызывался %d раз", len(calls))
	}
}

// --- SQLite: миграция и сборка ---

// TestChatDBMigration — старая таблица turns без profile: ALTER добавляет
// колонку с пустой строкой; старые записи видны в /history.
func TestChatDBMigration(t *testing.T) {
	f := newChatFixture(t, nil)
	db, err := sql.Open("sqlite", "file:"+f.env["CHAT_DB"]+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	if _, err := db.Exec("CREATE TABLE turns (id integer primary key,owner text, thread text, question text, reply text)"); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := db.Exec("INSERT INTO turns(owner,thread,question,reply) VALUES('owner','t1','q','r')"); err != nil {
		t.Fatalf("insert: %v", err)
	}
	db.Close()

	res := f.post("/history?thread=t1", "", nil)
	if res.status != http.StatusOK {
		t.Fatalf("POST /history: %d (%s)", res.status, res.body)
	}
	assertChatBody(t, res, `{"chats":[{"thread":"t1","title":"q","profile":""}],"turns":[{"id":1,"question":"q","reply":"r","profile":""}]}`)
	// повторный запрос — колонка уже есть
	if res := f.post("/history", "", nil); res.status != http.StatusOK {
		t.Fatalf("повторный /history: %d (%s)", res.status, res.body)
	}
}

// TestChatNewChatErrors — NewChat требует Config.Web и файлы статики.
func TestChatNewChatErrors(t *testing.T) {
	if _, err := NewChat(Config{}); err == nil {
		t.Fatal("NewChat без Config.Web должен вернуть ошибку")
	}
	partial := fstest.MapFS{"app/chat.html": &fstest.MapFile{Data: []byte(chatHTMLFixture)}}
	if _, err := NewChat(Config{Web: partial}); err == nil {
		t.Fatal("NewChat без app/client.js должен вернуть ошибку")
	}
}
