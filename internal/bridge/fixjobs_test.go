package bridge

// Тесты Task 28 lab-bridge: updates (сценарии update-<target>.sh через sudo,
// updates.json, audit, статус), ИИ-воркер fix (Hermes /p/<profile>/v1/runs,
// approval до 20 раз, автоповтор обновления), modules (module-status.sh и
// module.sh через sudo, duration_text, TTL/сроки, валидации 422, атомарная
// запись modules.json) и планировщик модулей (Tick=10ms: истёкший модуль
// выключается; сбой шима или still-active → expires=now+60). Внешние команды —
// через fakeRunner, Hermes — httptest-сервер, STATE_DIR — t.TempDir().

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

const testFixKey = "hermes-fix-key-0123456789abcdef" // тестовый ключ, не секрет

var jobIDRe = regexp.MustCompile(`^[0-9a-f]{12}$`)

const wantFixInstructions = "Ты авторемонтный воркер AI Home Lab на домашнем сервере Debian (192.168.1.100), пользователь debian. " +
	"Работай самостоятельно, без вопросов пользователю. Используй terminal. Не выводи секреты и не меняй чужие данные. " +
	"Никогда не выполняй docker compose down -v и не удаляй тома Immich."

func wantFixPrompt(target, title, context string) string {
	return "Обновление сервиса «" + title + "» (" + target + ") на домашнем сервере завершилось ошибкой или сломалось.\n" +
		"Контекст:\n" + context + "\n\n" +
		"Диагностируй причину и исправь, чтобы обновление прошло успешно.\n" +
		"Подсказки: скрипт обновления — /opt/lab-bridge/scripts/update-" + target + ".sh " +
		"(перезапуск: sudo -n /opt/lab-bridge/scripts/update-" + target + ".sh). " +
		"Контур — /media/debian/service_disk/home_service (docker compose -f docker-compose.yml -f compose.studio.yml, сервис studio); " +
		"homeapp и Homarr — /media/debian/service_disk/homeapp (сервисы api/chat/orbit-ui/homarr, образ homeapp/api:1). " +
		"Сначала посмотри логи (docker logs, journalctl, git status), устрани причину, повтори обновление и убедись, что сервис отвечает. " +
		"В конце верни краткий отчёт: причина, что сделано, результат."
}

// ---------------------------------------------------------------- фикстура

type fixjobsOpts struct {
	env    map[string]string
	files  map[string]string
	handle func(name string, args []string) fakeResult
	mutate func(*Config)
	clock  *testClock
	tick   time.Duration
}

type fixjobsFixture struct {
	t        *testing.T
	srv      *Server
	ts       *httptest.Server
	client   *http.Client
	runner   *fakeRunner
	stateDir string
	clock    *testClock
	env      map[string]string
}

func newFixjobsFixture(t *testing.T, opts fixjobsOpts) *fixjobsFixture {
	t.Helper()
	f := &fixjobsFixture{t: t, stateDir: t.TempDir()}
	f.clock = newTestClock(time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC))
	if opts.clock != nil {
		f.clock = opts.clock
	}
	f.env = map[string]string{
		"LAB_TOKEN_READ":    testReadAuth,
		"LAB_TOKEN_CONTROL": testControlAuth,
		"LAB_STATE_DIR":     f.stateDir,
		"HERMES_FIX_KEY":    testFixKey,
	}
	for key, value := range opts.env {
		f.env[key] = value
	}
	for name, content := range opts.files {
		if err := os.WriteFile(filepath.Join(f.stateDir, name), []byte(content), 0o644); err != nil {
			t.Fatalf("запись %s: %v", name, err)
		}
	}
	handle := opts.handle
	if handle == nil {
		handle = func(name string, args []string) fakeResult {
			return fakeResult{1, "", "unexpected " + name + " " + strings.Join(args, " ")}
		}
	}
	f.runner = &fakeRunner{handle: handle}
	tick := opts.tick
	if tick == 0 {
		tick = 10 * time.Millisecond
	}
	cfg := Config{
		Env:        func(key string) string { return f.env[key] },
		LookupEnv:  func(key string) (string, bool) { value, ok := f.env[key]; return value, ok },
		Run:        f.runner,
		Now:        f.clock.Now,
		Tick:       tick,
		FixPoll:    time.Millisecond,
		ModuleWait: time.Millisecond,
	}
	if opts.mutate != nil {
		opts.mutate(&cfg)
	}
	srv, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	f.srv = srv
	f.ts = httptest.NewServer(srv.Handler())
	t.Cleanup(f.ts.Close)
	f.client = &http.Client{Timeout: 5 * time.Second}
	return f
}

func (f *fixjobsFixture) do(t *testing.T, method, path, auth string, body []byte) (*http.Response, []byte) {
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

func (f *fixjobsFixture) get(t *testing.T, path string) (*http.Response, []byte) {
	t.Helper()
	return f.do(t, http.MethodGet, path, testReadAuth, nil)
}

func (f *fixjobsFixture) post(t *testing.T, path string, body []byte) (*http.Response, []byte) {
	t.Helper()
	return f.do(t, http.MethodPost, path, testControlAuth, body)
}

func (f *fixjobsFixture) readFileJSON(name string) (map[string]any, bool) {
	data, err := os.ReadFile(filepath.Join(f.stateDir, name))
	if err != nil {
		return nil, false
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, false
	}
	return doc, true
}

func (f *fixjobsFixture) mustFileJSON(t *testing.T, name string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.stateDir, name))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("%s: не JSON: %v (%s)", name, err, data)
	}
	return doc
}

func (f *fixjobsFixture) auditLines(t *testing.T) []string {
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

func (f *fixjobsFixture) waitAuditLines(t *testing.T, want int) []string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		lines := f.auditLines(t)
		if len(lines) == want {
			return lines
		}
		if len(lines) > want {
			t.Fatalf("audit.log: строк %d, ожидалось %d (%v)", len(lines), want, lines)
		}
		if time.Now().After(deadline) {
			t.Fatalf("audit.log: не дождались %d строк (есть %d: %v)", want, len(lines), lines)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// waitFixDone ждёт завершения фонового fixWatch: fix-задание терминально,
// fix_active=false, а итоговая audit-строка уже записана (fixWatch пишет её
// после сохранения updates.json), поэтому горутина не тронет STATE_DIR после
// возврата теста.
func (f *fixjobsFixture) waitFixDone(t *testing.T, auditLines int) {
	t.Helper()
	f.waitFor("fix terminal и fix_active=false", func() bool {
		resp, body := f.get(t, "/updates/status")
		mustStatus(t, resp, body, http.StatusOK)
		doc := decodeBody(t, body)
		if doc["fix_active"] != false {
			return false
		}
		fix, _ := doc["fix"].(map[string]any)
		state, _ := fix["state"].(string)
		return isFixTerminalStatus(state)
	})
	f.waitAuditLines(t, auditLines)
}

func (f *fixjobsFixture) waitFor(what string, cond func() bool) {
	f.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	f.t.Fatalf("не дождались: %s", what)
}

func (f *fixjobsFixture) waitRunnerCalls(t *testing.T, min int) []fakeCall {
	t.Helper()
	f.waitFor(fmt.Sprintf("%d вызовов runner", min), func() bool {
		return len(f.runner.Calls()) >= min
	})
	return f.runner.Calls()
}

func (f *fixjobsFixture) waitJob(t *testing.T, id string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	var last map[string]any
	for time.Now().Before(deadline) {
		resp, body := f.get(t, "/jobs/"+id)
		mustStatus(t, resp, body, http.StatusOK)
		job := decodeBody(t, body)
		last = job
		if job["state"] != "running" {
			return job
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("задание %s не завершилось: %v", id, last)
	return nil
}

func (f *fixjobsFixture) assertNoTmp(t *testing.T) {
	t.Helper()
	entries, err := os.ReadDir(f.stateDir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".tmp") {
			t.Errorf("в STATE_DIR остался временный файл %s", entry.Name())
		}
	}
}

func asMap(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("ожидался объект, получено %T (%v)", v, v)
	}
	return m
}

func asSlice(t *testing.T, v any) []any {
	t.Helper()
	s, ok := v.([]any)
	if !ok {
		t.Fatalf("ожидался список, получено %T (%v)", v, v)
	}
	return s
}

func expectKeys(t *testing.T, doc map[string]any, keys ...string) {
	t.Helper()
	if len(doc) != len(keys) {
		t.Fatalf("ключей %d (%v), ожидалось %d (%v)", len(doc), doc, len(keys), keys)
	}
	for _, key := range keys {
		if _, ok := doc[key]; !ok {
			t.Fatalf("нет ключа %q в %v", key, doc)
		}
	}
}

func stampAt(sec int64) string {
	return time.Unix(sec, 0).Format("02.01 15:04")
}

// ---------------------------------------------------------------- Hermes

type hermesRequest struct {
	method      string
	path        string
	auth        string
	contentType string
	body        []byte
}

type fakeHermes struct {
	mu       sync.Mutex
	requests []hermesRequest
	respond  func(req hermesRequest, count int) (int, string)
	server   *httptest.Server
}

func newFakeHermes(t *testing.T, respond func(req hermesRequest, count int) (int, string)) *fakeHermes {
	t.Helper()
	fh := &fakeHermes{respond: respond}
	fh.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		req := hermesRequest{
			method:      r.Method,
			path:        r.URL.Path,
			auth:        r.Header.Get("Authorization"),
			contentType: r.Header.Get("Content-Type"),
			body:        raw,
		}
		fh.mu.Lock()
		fh.requests = append(fh.requests, req)
		status, text := fh.respond(req, len(fh.requests))
		fh.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, text)
	}))
	t.Cleanup(fh.server.Close)
	return fh
}

func (fh *fakeHermes) Requests() []hermesRequest {
	fh.mu.Lock()
	defer fh.mu.Unlock()
	out := make([]hermesRequest, len(fh.requests))
	copy(out, fh.requests)
	return out
}

func countHermes(fh *fakeHermes, method, path string) int {
	n := 0
	for _, req := range fh.Requests() {
		if req.method == method && req.path == path {
			n++
		}
	}
	return n
}

// ---------------------------------------------------------------- updates

func TestUpdatesStartStatusAndAudit(t *testing.T) {
	t.Run("запуск, повтор 409, updates.json, /jobs и audit", func(t *testing.T) {
		gate := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(gate) }) }
		t.Cleanup(release)
		handle := func(name string, args []string) fakeResult {
			if name == "sudo" && len(args) == 2 && args[0] == "-n" && args[1] == "/opt/lab-bridge/scripts/update-hub.sh" {
				<-gate
				return fakeResult{0, "updated " + join(kwTok, "=", "topsecret") + "\n", ""}
			}
			return fakeResult{1, "", "unexpected " + name + " " + strings.Join(args, " ")}
		}
		f := newFixjobsFixture(t, fixjobsOpts{handle: handle})
		now := float64(f.clock.Now().Unix())

		resp, body := f.post(t, "/updates/hub", nil)
		mustStatus(t, resp, body, http.StatusAccepted)
		doc := decodeBody(t, body)
		expectKeys(t, doc, "job_id", "state", "action")
		id, _ := doc["job_id"].(string)
		if !jobIDRe.MatchString(id) {
			t.Fatalf("job_id = %q, ожидались 12 hex-символов", id)
		}
		if doc["state"] != "running" || doc["action"] != "update/hub" {
			t.Errorf("ответ 202 = %v", doc)
		}

		calls := f.waitRunnerCalls(t, 1)
		if calls[0].name != "sudo" || !reflect.DeepEqual(calls[0].args, []string{"-n", "/opt/lab-bridge/scripts/update-hub.sh"}) {
			t.Errorf("вызов шима = %+v", calls[0])
		}
		if calls[0].timeout != 1800*time.Second {
			t.Errorf("таймаут шима = %v, ожидалось 30m", calls[0].timeout)
		}

		resp, body = f.get(t, "/jobs/"+id)
		mustStatus(t, resp, body, http.StatusOK)
		job := decodeBody(t, body)
		expectKeys(t, job, "id", "kind", "action", "target", "state", "started", "exit")
		if job["kind"] != "update" || job["target"] != "hub" || job["state"] != "running" || job["exit"] != nil {
			t.Errorf("running job = %v", job)
		}
		if jsonNum(t, job["started"]) != now {
			t.Errorf("started = %v, ожидалось %v", job["started"], now)
		}

		resp, body = f.get(t, "/updates/status")
		mustStatus(t, resp, body, http.StatusOK)
		assertDoc(t, body, map[string]any{
			"targets": []any{
				map[string]any{"name": "hub", "title": "Контур · git + образ", "running": true, "job": id, "last": nil},
				map[string]any{"name": "homarr", "title": "Homarr · образ", "running": false, "job": nil, "last": nil},
				map[string]any{"name": "immich", "title": "Immich · образы", "running": false, "job": nil, "last": nil},
				map[string]any{"name": "homeapp", "title": "homeapp · код + образ", "running": false, "job": nil, "last": nil},
			},
			"fix":         nil,
			"fix_active":  false,
			"fix_enabled": true,
		})

		resp, body = f.post(t, "/updates/hub", nil)
		mustStatus(t, resp, body, http.StatusConflict)
		assertDoc(t, body, map[string]any{"error": "update already running"})
		if got := len(f.runner.Calls()); got != 1 {
			t.Errorf("повторный запуск вызвал шим: вызовов %d", got)
		}

		release()
		f.waitFor("updates.json: last.hub done", func() bool {
			doc, ok := f.readFileJSON("updates.json")
			if !ok {
				return false
			}
			last, _ := doc["last"].(map[string]any)
			hub, _ := last["hub"].(map[string]any)
			return hub != nil && hub["state"] == "done"
		})
		fileDoc := f.mustFileJSON(t, "updates.json")
		expectKeys(t, fileDoc, "last", "fix")
		if fileDoc["fix"] != nil {
			t.Errorf("fix = %v, ожидалось null", fileDoc["fix"])
		}
		last := asMap(t, fileDoc["last"])
		hub := asMap(t, last["hub"])
		expectKeys(t, hub, "state", "exit", "time", "text", "job", "tail")
		if hub["state"] != "done" || hub["exit"] != float64(0) || hub["job"] != id {
			t.Errorf("last.hub = %v", hub)
		}
		if hub["text"] != stampAt(f.clock.Now().Unix()) || hub["time"] != now {
			t.Errorf("last.hub время = %v/%v, ожидалось %q/%v", hub["text"], hub["time"], stampAt(f.clock.Now().Unix()), now)
		}
		if hub["tail"] != "updated token=***" {
			t.Errorf("last.hub.tail = %q", hub["tail"])
		}

		resp, body = f.get(t, "/jobs/"+id)
		mustStatus(t, resp, body, http.StatusOK)
		job = decodeBody(t, body)
		expectKeys(t, job, "id", "kind", "action", "target", "state", "started", "exit", "finished", "tail")
		if job["state"] != "done" || job["exit"] != float64(0) || job["tail"] != "updated token=***" {
			t.Errorf("готовое задание = %v", job)
		}
		if jsonNum(t, job["finished"]) != now {
			t.Errorf("finished = %v, ожидалось %v", job["finished"], now)
		}

		lines := f.waitAuditLines(t, 1)
		entry := decodeBody(t, []byte(lines[0]))
		expectKeys(t, entry, "action", "job", "exit", "result", "time")
		if entry["action"] != "update/hub" || entry["job"] != id || entry["exit"] != float64(0) || entry["result"] != "done" {
			t.Errorf("audit = %q", lines[0])
		}

		resp, body = f.get(t, "/updates/status")
		mustStatus(t, resp, body, http.StatusOK)
		statusDoc := decodeBody(t, body)
		targets := asSlice(t, statusDoc["targets"])
		first := asMap(t, targets[0])
		if first["running"] != false || first["job"] != nil {
			t.Errorf("после завершения target = %v", first)
		}
		statusLast := asMap(t, first["last"])
		if !reflect.DeepEqual(statusLast, hub) {
			t.Errorf("status last = %v, ожидалось %v", statusLast, hub)
		}
		f.assertNoTmp(t)
	})

	t.Run("провал скрипта: state failed, комбинированный вывод, sanitize", func(t *testing.T) {
		handle := func(name string, args []string) fakeResult {
			if name == "sudo" && len(args) == 2 && args[1] == "/opt/lab-bridge/scripts/update-immich.sh" {
				return fakeResult{2, "out-part " + join(kwTok, "=", "abc") + "\n", "err-part\n"}
			}
			return fakeResult{1, "", "unexpected " + name + " " + strings.Join(args, " ")}
		}
		f := newFixjobsFixture(t, fixjobsOpts{handle: handle})
		resp, body := f.post(t, "/updates/immich", nil)
		mustStatus(t, resp, body, http.StatusAccepted)
		id := decodeBody(t, body)["job_id"].(string)
		job := f.waitJob(t, id)
		wantTail := "out-part token=***\n\nerr-part"
		if job["state"] != "failed" || job["exit"] != float64(2) || job["tail"] != wantTail {
			t.Errorf("job = %v", job)
		}
		fileDoc := f.mustFileJSON(t, "updates.json")
		hub := asMap(t, asMap(t, fileDoc["last"])["immich"])
		if hub["state"] != "failed" || hub["exit"] != float64(2) || hub["tail"] != wantTail {
			t.Errorf("last.immich = %v", hub)
		}
		lines := f.waitAuditLines(t, 1)
		entry := decodeBody(t, []byte(lines[0]))
		if entry["action"] != "update/immich" || entry["result"] != "failed" || entry["exit"] != float64(2) || entry["job"] != id {
			t.Errorf("audit = %q", lines[0])
		}
	})
}

func TestUpdatesStatusFromFileAndUnknownRoutes(t *testing.T) {
	seed := `{"last":{"hub":{"state":"failed","exit":1,"time":100,"text":"01.01 00:00","job":"oldjob","tail":"boom"}},` +
		`"fix":{"target":"hub","run_id":"run-old","state":"running","started":10,"job":"oldjob"}}`
	f := newFixjobsFixture(t, fixjobsOpts{files: map[string]string{"updates.json": seed}})
	resp, body := f.get(t, "/updates/status")
	mustStatus(t, resp, body, http.StatusOK)
	assertDoc(t, body, map[string]any{
		"targets": []any{
			map[string]any{"name": "hub", "title": "Контур · git + образ", "running": false, "job": nil,
				"last": map[string]any{"state": "failed", "exit": float64(1), "time": float64(100), "text": "01.01 00:00", "job": "oldjob", "tail": "boom"}},
			map[string]any{"name": "homarr", "title": "Homarr · образ", "running": false, "job": nil, "last": nil},
			map[string]any{"name": "immich", "title": "Immich · образы", "running": false, "job": nil, "last": nil},
			map[string]any{"name": "homeapp", "title": "homeapp · код + образ", "running": false, "job": nil, "last": nil},
		},
		"fix": map[string]any{"target": "hub", "run_id": "run-old", "state": "running",
			"started": float64(10), "job": "oldjob"},
		"fix_active":  false,
		"fix_enabled": true,
	})

	for _, path := range []string{"/updates/nope", "/updates/nope/fix", "/updates/hub/fix/extra", "/updates/hub/extra"} {
		resp, body = f.post(t, path, nil)
		if resp.StatusCode != http.StatusNotFound || string(body) != `{"error":"not found"}` {
			t.Errorf("POST %s: статус %d, тело %q", path, resp.StatusCode, body)
		}
	}
	resp, body = f.get(t, "/updates/hub")
	if resp.StatusCode != http.StatusNotFound || string(body) != `{"error":"not found"}` {
		t.Errorf("GET /updates/hub: статус %d, тело %q", resp.StatusCode, body)
	}
	resp, body = f.get(t, "/updates/status")
	mustStatus(t, resp, body, http.StatusOK)

	t.Run("без HERMES_FIX_KEY fix_enabled=false", func(t *testing.T) {
		f2 := newFixjobsFixture(t, fixjobsOpts{env: map[string]string{"HERMES_FIX_KEY": ""}})
		resp, body := f2.get(t, "/updates/status")
		mustStatus(t, resp, body, http.StatusOK)
		doc := decodeBody(t, body)
		if doc["fix_enabled"] != false || doc["fix"] != nil || doc["fix_active"] != false {
			t.Errorf("status без ключа = %v", doc)
		}
	})
}

// ---------------------------------------------------------------- fix worker

func TestFixStartConflictsAndConfig(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	t.Run("409 при идущем fix в пределах 1800 с", func(t *testing.T) {
		seed := fmt.Sprintf(`{"last":{},"fix":{"target":"hub","run_id":"run-old","state":"running","started":%d,"job":"old"}}`, now.Unix()-100)
		hermes := newFakeHermes(t, func(hermesRequest, int) (int, string) { return 500, `{}` })
		f := newFixjobsFixture(t, fixjobsOpts{
			env:   map[string]string{"HERMES_URL": hermes.server.URL},
			files: map[string]string{"updates.json": seed},
		})
		resp, body := f.post(t, "/updates/hub/fix", nil)
		mustStatus(t, resp, body, http.StatusConflict)
		assertDoc(t, body, map[string]any{"error": "fix worker already running", "run_id": "run-old"})
		if n := len(hermes.Requests()); n != 0 {
			t.Errorf("Hermes запросов %d, ожидалось 0", n)
		}
		if calls := f.runner.Calls(); len(calls) != 0 {
			t.Errorf("runner вызван: %v", calls)
		}
	})

	t.Run("старый или завершённый fix не блокирует", func(t *testing.T) {
		for _, variant := range []struct {
			name string
			seed string
		}{
			{"started 1801 с назад", fmt.Sprintf(`{"last":{},"fix":{"target":"hub","run_id":"run-old","state":"running","started":%d}}`, now.Unix()-1801)},
			{"state не running", fmt.Sprintf(`{"last":{},"fix":{"target":"hub","run_id":"run-old","state":"done","started":%d}}`, now.Unix())},
			{"started отсутствует", `{"last":{},"fix":{"target":"hub","run_id":"run-old","state":"running"}}`},
		} {
			t.Run(variant.name, func(t *testing.T) {
				hermes := newFakeHermes(t, func(req hermesRequest, n int) (int, string) {
					switch {
					case req.method == http.MethodPost && req.path == "/p/platform/v1/runs":
						return 200, `{"run_id":"run-new"}`
					case req.method == http.MethodGet:
						return 200, `{"status":"failed","output":"x"}`
					}
					return 404, `{}`
				})
				f := newFixjobsFixture(t, fixjobsOpts{
					env:   map[string]string{"HERMES_URL": hermes.server.URL},
					files: map[string]string{"updates.json": variant.seed},
				})
				resp, body := f.post(t, "/updates/hub/fix", nil)
				mustStatus(t, resp, body, http.StatusAccepted)
				doc := decodeBody(t, body)
				if doc["run_id"] != "run-new" || doc["state"] != "running" || doc["action"] != "fix/hub" {
					t.Errorf("ответ 202 = %v", doc)
				}
				f.waitAuditLines(t, 2)
			})
		}
	})

	t.Run("503 без HERMES_FIX_KEY", func(t *testing.T) {
		f := newFixjobsFixture(t, fixjobsOpts{env: map[string]string{"HERMES_FIX_KEY": ""}})
		resp, body := f.post(t, "/updates/hub/fix", nil)
		mustStatus(t, resp, body, http.StatusServiceUnavailable)
		assertDoc(t, body, map[string]any{"error": "hermes fix worker is not configured"})
		if doc, ok := f.readFileJSON("updates.json"); ok {
			t.Errorf("updates.json создан: %v", doc)
		}
		if lines := f.auditLines(t); len(lines) != 0 {
			t.Errorf("audit: %v", lines)
		}
	})

	t.Run("409 раньше проверки ключа", func(t *testing.T) {
		seed := fmt.Sprintf(`{"last":{},"fix":{"target":"hub","run_id":"run-old","state":"running","started":%d}}`, now.Unix()-10)
		f := newFixjobsFixture(t, fixjobsOpts{
			env:   map[string]string{"HERMES_FIX_KEY": ""},
			files: map[string]string{"updates.json": seed},
		})
		resp, body := f.post(t, "/updates/hub/fix", nil)
		mustStatus(t, resp, body, http.StatusConflict)
		assertDoc(t, body, map[string]any{"error": "fix worker already running", "run_id": "run-old"})
	})

	t.Run("ошибки создания рана в Hermes", func(t *testing.T) {
		closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		closedURL := closed.URL
		closed.Close()
		for _, variant := range []struct {
			name   string
			url    string
			status int
			text   string
			want   string
		}{
			{"HTTP 500", "", 500, `{"error":"boom"}`, "hermes rejected run: HTTP 500"},
			{"HTTP 503", "", 503, `{}`, "hermes rejected run: HTTP 503"},
			{"нет run_id", "", 200, `{}`, "hermes did not return run_id"},
			{"пустой run_id", "", 200, `{"run_id":""}`, "hermes did not return run_id"},
			{"битый JSON", "", 200, `not-json`, "hermes gateway unreachable"},
			{"сеть", closedURL, 200, `{}`, "hermes gateway unreachable"},
		} {
			t.Run(variant.name, func(t *testing.T) {
				url := variant.url
				if url == "" {
					hermes := newFakeHermes(t, func(hermesRequest, int) (int, string) {
						return variant.status, variant.text
					})
					url = hermes.server.URL
				}
				f := newFixjobsFixture(t, fixjobsOpts{env: map[string]string{"HERMES_URL": url}})
				resp, body := f.post(t, "/updates/hub/fix", nil)
				mustStatus(t, resp, body, http.StatusBadGateway)
				assertDoc(t, body, map[string]any{"error": variant.want})
				if doc, ok := f.readFileJSON("updates.json"); ok {
					t.Errorf("updates.json создан: %v", doc)
				}
				if lines := f.auditLines(t); len(lines) != 0 {
					t.Errorf("audit: %v", lines)
				}
				f.srv.jobsMu.Lock()
				jobCount := len(f.srv.jobs)
				f.srv.jobsMu.Unlock()
				if jobCount != 0 {
					t.Errorf("заданий %d, ожидалось 0", jobCount)
				}
			})
		}
	})
}

func TestFixWorkerFlow(t *testing.T) {
	gets := 0
	hermes := newFakeHermes(t, func(req hermesRequest, n int) (int, string) {
		switch {
		case req.method == http.MethodPost && req.path == "/p/platform/v1/runs":
			return 200, `{"run_id":"run-42"}`
		case req.method == http.MethodGet && req.path == "/p/platform/v1/runs/run-42":
			gets++
			if gets == 1 {
				return 200, `{"status":"waiting_for_approval"}`
			}
			return 200, "{\"status\":\"completed\",\"output\":\"all fixed " + join(kwTok, "=", "abc123") + "\"}"
		case req.method == http.MethodPost && req.path == "/p/platform/v1/runs/run-42/approval":
			return 200, `{"ok":true}`
		}
		return 404, `{"error":"not found"}`
	})
	handle := func(name string, args []string) fakeResult {
		if name == "sudo" && len(args) == 2 && args[0] == "-n" && args[1] == "/opt/lab-bridge/scripts/update-hub.sh" {
			return fakeResult{0, "retry ok\n", ""}
		}
		return fakeResult{1, "", "unexpected " + name + " " + strings.Join(args, " ")}
	}
	f := newFixjobsFixture(t, fixjobsOpts{
		env:    map[string]string{"HERMES_URL": hermes.server.URL + "/"},
		handle: handle,
	})
	now := float64(f.clock.Now().Unix())

	resp, body := f.post(t, "/updates/hub/fix", nil)
	mustStatus(t, resp, body, http.StatusAccepted)
	doc := decodeBody(t, body)
	expectKeys(t, doc, "job_id", "run_id", "state", "action")
	id, _ := doc["job_id"].(string)
	if !jobIDRe.MatchString(id) || doc["run_id"] != "run-42" || doc["state"] != "running" || doc["action"] != "fix/hub" {
		t.Fatalf("ответ 202 = %v", doc)
	}

	job := f.waitJob(t, id)
	expectKeys(t, job, "id", "kind", "action", "target", "run_id", "state", "started", "exit", "finished", "output")
	if job["kind"] != "fix" || job["target"] != "hub" || job["action"] != "fix/hub" || job["run_id"] != "run-42" {
		t.Errorf("job = %v", job)
	}
	if job["state"] != "done" || job["exit"] != float64(0) || job["output"] != "all fixed token=***" {
		t.Errorf("job = %v", job)
	}
	if jsonNum(t, job["started"]) != now || jsonNum(t, job["finished"]) != now {
		t.Errorf("started/finished = %v/%v, ожидалось %v", job["started"], job["finished"], now)
	}

	lines := f.waitAuditLines(t, 4)
	startedEntry := decodeBody(t, []byte(lines[0]))
	expectKeys(t, startedEntry, "action", "job", "run_id", "result", "time")
	if startedEntry["action"] != "fix/hub" || startedEntry["job"] != id || startedEntry["run_id"] != "run-42" || startedEntry["result"] != "started" {
		t.Errorf("audit[0] = %q", lines[0])
	}
	approvalEntry := decodeBody(t, []byte(lines[1]))
	expectKeys(t, approvalEntry, "action", "job", "run_id", "event", "choice", "result", "time")
	if approvalEntry["action"] != "fix/hub" || approvalEntry["event"] != "approval" || approvalEntry["choice"] != "session" ||
		approvalEntry["result"] != float64(200) || approvalEntry["job"] != id || approvalEntry["run_id"] != "run-42" {
		t.Errorf("audit[1] = %q", lines[1])
	}
	doneEntry := decodeBody(t, []byte(lines[2]))
	expectKeys(t, doneEntry, "action", "job", "run_id", "result", "time")
	if doneEntry["action"] != "fix/hub" || doneEntry["result"] != "done" || doneEntry["job"] != id {
		t.Errorf("audit[2] = %q", lines[2])
	}
	updateEntry := decodeBody(t, []byte(lines[3]))
	expectKeys(t, updateEntry, "action", "job", "exit", "result", "time")
	updateJobID, _ := updateEntry["job"].(string)
	if updateEntry["action"] != "update/hub" || updateEntry["exit"] != float64(0) || updateEntry["result"] != "done" ||
		!jobIDRe.MatchString(updateJobID) || updateJobID == id {
		t.Errorf("audit[3] = %q", lines[3])
	}

	// Hermes: POST runs → GET (waiting) → POST approval → GET (completed).
	reqs := hermes.Requests()
	if len(reqs) != 4 {
		t.Fatalf("Hermes запросов %d, ожидалось 4: %+v", len(reqs), reqs)
	}
	if reqs[0].method != http.MethodPost || reqs[0].path != "/p/platform/v1/runs" ||
		reqs[0].auth != "Bearer "+testFixKey || reqs[0].contentType != "application/json" {
		t.Errorf("POST runs = %+v", reqs[0])
	}
	var createBody map[string]any
	if err := json.Unmarshal(reqs[0].body, &createBody); err != nil {
		t.Fatalf("тело POST runs не JSON: %v (%s)", err, reqs[0].body)
	}
	expectKeys(t, createBody, "input", "instructions")
	wantPrompt := wantFixPrompt("hub", "Контур · git + образ", "Запусков обновления ещё не было.")
	if createBody["input"] != wantPrompt {
		t.Errorf("prompt:\n got: %q\nwant: %q", createBody["input"], wantPrompt)
	}
	if createBody["instructions"] != wantFixInstructions {
		t.Errorf("instructions = %q", createBody["instructions"])
	}
	if reqs[1].method != http.MethodGet || reqs[1].path != "/p/platform/v1/runs/run-42" || reqs[1].auth != "Bearer "+testFixKey {
		t.Errorf("GET run = %+v", reqs[1])
	}
	if reqs[2].method != http.MethodPost || reqs[2].path != "/p/platform/v1/runs/run-42/approval" ||
		reqs[2].auth != "Bearer "+testFixKey || reqs[2].contentType != "application/json" {
		t.Errorf("POST approval = %+v", reqs[2])
	}
	if string(reqs[2].body) != `{"choice":"session","all":true}` {
		t.Errorf("тело approval = %q", reqs[2].body)
	}
	if reqs[3].method != http.MethodGet || reqs[3].path != "/p/platform/v1/runs/run-42" {
		t.Errorf("GET run #2 = %+v", reqs[3])
	}

	// updates.json: fix done и автоповтор обновления hub.
	fileDoc := f.mustFileJSON(t, "updates.json")
	fix := asMap(t, fileDoc["fix"])
	expectKeys(t, fix, "target", "run_id", "state", "started", "job", "finished", "output")
	if fix["target"] != "hub" || fix["run_id"] != "run-42" || fix["state"] != "done" || fix["job"] != id {
		t.Errorf("fix = %v", fix)
	}
	if fix["started"] != now || fix["finished"] != now || fix["output"] != "all fixed token=***" {
		t.Errorf("fix = %v", fix)
	}
	hubLast := asMap(t, asMap(t, fileDoc["last"])["hub"])
	if hubLast["state"] != "done" || hubLast["job"] != updateJobID || hubLast["tail"] != "retry ok" {
		t.Errorf("last.hub = %v", hubLast)
	}

	calls := f.runner.Calls()
	if len(calls) != 1 {
		t.Fatalf("вызовов runner %d, ожидался 1 (автоповтор update-hub.sh): %+v", len(calls), calls)
	}
	if calls[0].name != "sudo" || !reflect.DeepEqual(calls[0].args, []string{"-n", "/opt/lab-bridge/scripts/update-hub.sh"}) ||
		calls[0].timeout != 1800*time.Second {
		t.Errorf("автоповтор = %+v", calls[0])
	}

	resp, body = f.get(t, "/updates/status")
	mustStatus(t, resp, body, http.StatusOK)
	statusDoc := decodeBody(t, body)
	if statusDoc["fix_active"] != false || statusDoc["fix_enabled"] != true {
		t.Errorf("status = %v", statusDoc)
	}
	if got := asMap(t, statusDoc["fix"]); !reflect.DeepEqual(got, fix) {
		t.Errorf("status.fix = %v, ожидалось %v", got, fix)
	}
	targets := asSlice(t, statusDoc["targets"])
	first := asMap(t, targets[0])
	if first["running"] != false || first["job"] != nil || !reflect.DeepEqual(asMap(t, first["last"]), hubLast) {
		t.Errorf("status target hub = %v", first)
	}
	f.assertNoTmp(t)
}

func TestFixApprovalLimit(t *testing.T) {
	clock := newTestClock(time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC))
	approvals := 0
	gets := 0
	hermes := newFakeHermes(t, func(req hermesRequest, n int) (int, string) {
		switch {
		case req.method == http.MethodPost && req.path == "/p/platform/v1/runs":
			return 200, `{"run_id":"run-loop"}`
		case req.method == http.MethodGet && req.path == "/p/platform/v1/runs/run-loop":
			gets++
			if approvals >= 20 {
				clock.Advance(31 * time.Minute)
			}
			return 200, `{"status":"waiting_for_approval"}`
		case req.method == http.MethodPost && req.path == "/p/platform/v1/runs/run-loop/approval":
			approvals++
			return 200, `{"ok":true}`
		}
		return 404, `{}`
	})
	f := newFixjobsFixture(t, fixjobsOpts{
		env:   map[string]string{"HERMES_URL": hermes.server.URL},
		clock: clock,
	})
	started := float64(clock.Now().Unix())
	resp, body := f.post(t, "/updates/hub/fix", nil)
	mustStatus(t, resp, body, http.StatusAccepted)
	id := decodeBody(t, body)["job_id"].(string)
	job := f.waitJob(t, id)
	expectKeys(t, job, "id", "kind", "action", "target", "run_id", "state", "started", "exit", "finished", "output")
	if job["state"] != "failed" || job["exit"] != float64(1) || job["output"] != "timeout" {
		t.Errorf("job = %v", job)
	}
	if jsonNum(t, job["started"]) != started || jsonNum(t, job["finished"]) != started+1860 {
		t.Errorf("started/finished = %v/%v", job["started"], job["finished"])
	}

	lines := f.waitAuditLines(t, 22)
	approvalLines := 0
	for i, line := range lines {
		entry := decodeBody(t, []byte(line))
		switch {
		case i == 0:
			if entry["result"] != "started" {
				t.Errorf("audit[0] = %q", line)
			}
		case i == 21:
			if entry["action"] != "fix/hub" || entry["result"] != "failed" || entry["job"] != id {
				t.Errorf("audit[21] = %q", line)
			}
		default:
			if entry["event"] != "approval" || entry["choice"] != "session" || entry["result"] != float64(200) {
				t.Errorf("audit[%d] = %q", i, line)
			}
			approvalLines++
		}
	}
	if approvalLines != 20 {
		t.Errorf("audit approval строк %d, ожидалось 20", approvalLines)
	}

	if got := countHermes(hermes, http.MethodPost, "/p/platform/v1/runs/run-loop/approval"); got != 20 {
		t.Errorf("approval POST %d, ожидалось 20", got)
	}
	if got := countHermes(hermes, http.MethodGet, "/p/platform/v1/runs/run-loop"); got != 21 {
		t.Errorf("GET run %d, ожидалось 21", got)
	}
	if got := countHermes(hermes, http.MethodPost, "/p/platform/v1/runs"); got != 1 {
		t.Errorf("POST runs %d, ожидалось 1", got)
	}

	fileDoc := f.mustFileJSON(t, "updates.json")
	fix := asMap(t, fileDoc["fix"])
	if fix["state"] != "failed" || fix["output"] != "timeout" || fix["started"] != started || fix["finished"] != started+1860 {
		t.Errorf("fix = %v", fix)
	}
	if calls := f.runner.Calls(); len(calls) != 0 {
		t.Errorf("runner вызван при провале: %v", calls)
	}
}

func TestFixTerminalStatuses(t *testing.T) {
	for _, variant := range []struct {
		status string
		answer string
		output string
	}{
		{"failed", `{"status":"failed","output":"why ` + join(kwTok, "=", "s") + `"}`, "why token=***"},
		{"cancelled", `{"status":"cancelled"}`, ""},
		{"error", `{"status":"error","output":null}`, ""},
		{"stopped", `{"status":"stopped","output":0}`, ""},
	} {
		t.Run(variant.status, func(t *testing.T) {
			hermes := newFakeHermes(t, func(req hermesRequest, n int) (int, string) {
				switch {
				case req.method == http.MethodPost && req.path == "/p/platform/v1/runs":
					return 200, `{"run_id":"run-t"}`
				case req.method == http.MethodGet:
					return 200, variant.answer
				}
				return 404, `{}`
			})
			f := newFixjobsFixture(t, fixjobsOpts{env: map[string]string{"HERMES_URL": hermes.server.URL}})
			resp, body := f.post(t, "/updates/hub/fix", nil)
			mustStatus(t, resp, body, http.StatusAccepted)
			id := decodeBody(t, body)["job_id"].(string)
			job := f.waitJob(t, id)
			if job["state"] != "failed" || job["exit"] != float64(1) {
				t.Errorf("job = %v", job)
			}
			out, has := job["output"]
			if !has || out != variant.output {
				t.Errorf("output = %v (есть=%v), ожидалось %q", out, has, variant.output)
			}
			f.waitAuditLines(t, 2)
			fileDoc := f.mustFileJSON(t, "updates.json")
			fix := asMap(t, fileDoc["fix"])
			if fix["state"] != "failed" || fix["output"] != variant.output {
				t.Errorf("fix = %v", fix)
			}
			if calls := f.runner.Calls(); len(calls) != 0 {
				t.Errorf("автоповтор при status=%s: %v", variant.status, calls)
			}
			if got := countHermes(hermes, http.MethodPost, "/p/platform/v1/runs/run-t/approval"); got != 0 {
				t.Errorf("approval POST %d, ожидалось 0", got)
			}
		})
	}
}

func TestFixContextVariants(t *testing.T) {
	failedHermes := func(t *testing.T) *fakeHermes {
		t.Helper()
		return newFakeHermes(t, func(req hermesRequest, n int) (int, string) {
			switch {
			case req.method == http.MethodPost && req.path == "/p/platform/v1/runs":
				return 200, `{"run_id":"run-ctx"}`
			case req.method == http.MethodGet:
				return 200, `{"status":"failed"}`
			}
			return 404, `{}`
		})
	}
	promptOf := func(t *testing.T, hermes *fakeHermes) string {
		t.Helper()
		for _, req := range hermes.Requests() {
			if req.method == http.MethodPost && strings.HasSuffix(req.path, "/v1/runs") {
				var body map[string]any
				if err := json.Unmarshal(req.body, &body); err != nil {
					t.Fatalf("тело POST runs: %v", err)
				}
				input, _ := body["input"].(string)
				return input
			}
		}
		t.Fatal("POST /v1/runs не найден")
		return ""
	}

	t.Run("последний запуск из updates.json", func(t *testing.T) {
		hermes := failedHermes(t)
		seed := `{"last":{"hub":{"state":"failed","exit":1,"time":100,"text":"25.12 14:00","job":"oldjob","tail":"boom"}},"fix":null}`
		f := newFixjobsFixture(t, fixjobsOpts{
			env:   map[string]string{"HERMES_URL": hermes.server.URL},
			files: map[string]string{"updates.json": seed},
		})
		resp, body := f.post(t, "/updates/hub/fix", nil)
		mustStatus(t, resp, body, http.StatusAccepted)
		f.waitFixDone(t, 2)
		want := wantFixPrompt("hub", "Контур · git + образ", "Последний запуск: state=failed exit=1 время=25.12 14:00")
		if got := promptOf(t, hermes); got != want {
			t.Errorf("prompt:\n got: %q\nwant: %q", got, want)
		}
	})

	t.Run("идущее обновление", func(t *testing.T) {
		hermes := failedHermes(t)
		gate := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(gate) }) }
		t.Cleanup(release)
		handle := func(name string, args []string) fakeResult {
			if name == "sudo" && len(args) == 2 && args[1] == "/opt/lab-bridge/scripts/update-hub.sh" {
				<-gate
				return fakeResult{0, "ok\n", ""}
			}
			return fakeResult{1, "", "unexpected"}
		}
		f := newFixjobsFixture(t, fixjobsOpts{
			env:    map[string]string{"HERMES_URL": hermes.server.URL},
			handle: handle,
		})
		resp, body := f.post(t, "/updates/hub", nil)
		mustStatus(t, resp, body, http.StatusAccepted)
		updateID := decodeBody(t, body)["job_id"].(string)
		f.waitRunnerCalls(t, 1)

		resp, body = f.post(t, "/updates/hub/fix", nil)
		mustStatus(t, resp, body, http.StatusAccepted)
		f.waitAuditLines(t, 2)
		want := wantFixPrompt("hub", "Контур · git + образ",
			"Обновление ещё выполняется (job "+updateID+") — учти это.")
		if got := promptOf(t, hermes); got != want {
			t.Errorf("prompt:\n got: %q\nwant: %q", got, want)
		}
		release()
		f.waitFor("завершение update после release", func() bool {
			doc, ok := f.readFileJSON("updates.json")
			if !ok {
				return false
			}
			last, _ := doc["last"].(map[string]any)
			hub, _ := last["hub"].(map[string]any)
			return hub != nil && hub["job"] == updateID
		})
		// Итоговая audit-строка update пишется после сохранения updates.json;
		// ждём и её, и завершения fix-горутины, чтобы не гоняться с TempDir.
		f.waitFixDone(t, 3)
	})

	t.Run("хвост последнего завершённого запуска", func(t *testing.T) {
		hermes := failedHermes(t)
		longOut := strings.Repeat("a", 900)
		handle := func(name string, args []string) fakeResult {
			if name == "sudo" && len(args) == 2 && args[1] == "/opt/lab-bridge/scripts/update-hub.sh" {
				return fakeResult{0, longOut, ""}
			}
			return fakeResult{1, "", "unexpected"}
		}
		f := newFixjobsFixture(t, fixjobsOpts{
			env:    map[string]string{"HERMES_URL": hermes.server.URL},
			handle: handle,
		})
		resp, body := f.post(t, "/updates/hub", nil)
		mustStatus(t, resp, body, http.StatusAccepted)
		updateID := decodeBody(t, body)["job_id"].(string)
		job := f.waitJob(t, updateID)
		if job["tail"] != strings.Repeat("a", 800) {
			t.Errorf("tail задания: длина %d, ожидалось 800", len(job["tail"].(string)))
		}
		f.waitFor("updates.json: last.hub done", func() bool {
			doc, ok := f.readFileJSON("updates.json")
			if !ok {
				return false
			}
			last, _ := doc["last"].(map[string]any)
			hub, _ := last["hub"].(map[string]any)
			return hub != nil && hub["state"] == "done"
		})
		fileDoc := f.mustFileJSON(t, "updates.json")
		hub := asMap(t, asMap(t, fileDoc["last"])["hub"])
		if hub["tail"] != strings.Repeat("a", 300) {
			t.Errorf("tail updates.json: длина %d, ожидалось 300", len(hub["tail"].(string)))
		}

		resp, body = f.post(t, "/updates/hub/fix", nil)
		mustStatus(t, resp, body, http.StatusAccepted)
		f.waitFixDone(t, 3)
		context := "Последний запуск: state=done exit=0 время=" + stampAt(f.clock.Now().Unix()) +
			"\nХвост вывода:\n" + strings.Repeat("a", 700)
		want := wantFixPrompt("hub", "Контур · git + образ", context)
		if got := promptOf(t, hermes); got != want {
			t.Errorf("prompt context не совпал:\n got: %q\nwant: %q", got, want)
		}
	})
}

func TestScriptsDirAndHermesEnv(t *testing.T) {
	t.Run("UPDATES_DIR и HERMES_FIX_PROFILE из env", func(t *testing.T) {
		hermes := newFakeHermes(t, func(req hermesRequest, n int) (int, string) {
			switch {
			case req.method == http.MethodPost && req.path == "/p/custom/v1/runs":
				return 200, `{"run_id":"run-env"}`
			case req.method == http.MethodGet:
				return 200, `{"status":"failed"}`
			}
			return 404, `{}`
		})
		handle := func(name string, args []string) fakeResult {
			if name == "sudo" && len(args) == 2 && args[0] == "-n" && args[1] == "/custom/scripts/update-hub.sh" {
				return fakeResult{0, "ok\n", ""}
			}
			return fakeResult{1, "", "unexpected " + name + " " + strings.Join(args, " ")}
		}
		f := newFixjobsFixture(t, fixjobsOpts{
			env: map[string]string{
				"HERMES_URL":         hermes.server.URL,
				"HERMES_FIX_PROFILE": "custom",
				"UPDATES_DIR":        "/custom/scripts",
			},
			handle: handle,
		})
		resp, body := f.post(t, "/updates/hub", nil)
		mustStatus(t, resp, body, http.StatusAccepted)
		id := decodeBody(t, body)["job_id"].(string)
		f.waitJob(t, id)
		calls := f.runner.Calls()
		if len(calls) != 1 || !reflect.DeepEqual(calls[0].args, []string{"-n", "/custom/scripts/update-hub.sh"}) {
			t.Errorf("вызовы runner = %+v", calls)
		}
		resp, body = f.post(t, "/updates/hub/fix", nil)
		mustStatus(t, resp, body, http.StatusAccepted)
		f.waitAuditLines(t, 3)
		if countHermes(hermes, http.MethodPost, "/p/custom/v1/runs") != 1 {
			t.Errorf("Hermes запросы = %+v", hermes.Requests())
		}
	})

	t.Run("BaseURLs[hermes] перекрывает HERMES_URL", func(t *testing.T) {
		hermes := newFakeHermes(t, func(req hermesRequest, n int) (int, string) {
			switch {
			case req.method == http.MethodPost && req.path == "/p/platform/v1/runs":
				return 200, `{"run_id":"run-b"}`
			case req.method == http.MethodGet:
				return 200, `{"status":"failed"}`
			}
			return 404, `{}`
		})
		f := newFixjobsFixture(t, fixjobsOpts{
			env: map[string]string{"HERMES_URL": "http://127.0.0.1:1"},
			mutate: func(cfg *Config) {
				cfg.BaseURLs = map[string]string{"hermes": hermes.server.URL}
			},
		})
		resp, body := f.post(t, "/updates/hub/fix", nil)
		mustStatus(t, resp, body, http.StatusAccepted)
		f.waitAuditLines(t, 2)
		if countHermes(hermes, http.MethodPost, "/p/platform/v1/runs") != 1 {
			t.Errorf("Hermes запросы = %+v", hermes.Requests())
		}
	})
}

// ---------------------------------------------------------------- modules

type shimState struct {
	mu     sync.Mutex
	active map[string]bool
}

func newShimState(initial map[string]bool) *shimState {
	s := &shimState{active: make(map[string]bool, len(initial))}
	for name, on := range initial {
		s.active[name] = on
	}
	return s
}

func (s *shimState) handler(extra func(name string, args []string) (fakeResult, bool)) func(string, []string) fakeResult {
	return func(name string, args []string) fakeResult {
		if extra != nil {
			if res, handled := extra(name, args); handled {
				return res
			}
		}
		if name == "sudo" && len(args) == 2 && args[0] == "-n" && args[1] == "/opt/lab-bridge/scripts/module-status.sh" {
			s.mu.Lock()
			data, err := json.Marshal(s.active)
			s.mu.Unlock()
			if err != nil {
				return fakeResult{1, "", err.Error()}
			}
			return fakeResult{0, string(data), ""}
		}
		if name == "sudo" && len(args) == 4 && args[0] == "-n" && args[1] == "/opt/lab-bridge/scripts/module.sh" {
			module, action := args[2], args[3]
			s.mu.Lock()
			if action == "on" {
				s.active[module] = true
			} else {
				s.active[module] = false
			}
			s.mu.Unlock()
			return fakeResult{0, "module " + module + " " + action + "\n", ""}
		}
		return fakeResult{1, "", "unexpected " + name + " " + strings.Join(args, " ")}
	}
}

func moduleRowDoc(name, title string, active bool, expires, until, remaining, remainingText, expiring, indefinite any) map[string]any {
	return map[string]any{
		"name": name, "title": title, "active": active,
		"expires": expires, "until": until, "remaining": remaining,
		"remaining_text": remainingText, "expiring": expiring, "indefinite": indefinite,
	}
}

func TestDurationText(t *testing.T) {
	table := map[int64]string{
		30: "<1м", 59: "<1м", 60: "1м", 90: "1м", 3600: "1ч", 3660: "1ч 1м",
		86400: "1д", 90000: "1д 1ч", 176400: "2д 1ч", 0: "<1м", -5: "<1м",
	}
	for seconds, want := range table {
		if got := durationText(seconds); got != want {
			t.Errorf("durationText(%d) = %q, ожидалось %q", seconds, got, want)
		}
	}
}

func TestModulesStatus(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	n := now.Unix()
	seedDoc := map[string]any{"modules": map[string]any{
		"hub":       map[string]any{"expires": n + 30, "set_at": n - 100},
		"orbit":     map[string]any{"expires": n + 90, "set_at": n - 100},
		"omniroute": map[string]any{"expires": n + 3600, "set_at": n - 100},
		"hermes":    map[string]any{"expires": n + 3660, "set_at": n - 100},
		"nextcloud": map[string]any{"expires": n + 86400, "set_at": n - 100},
		"docmost":   map[string]any{"expires": n + 90000, "set_at": n - 100},
		"music":     map[string]any{"expires": n - 10, "set_at": n - 100},
	}}
	seed, err := json.Marshal(seedDoc)
	if err != nil {
		t.Fatalf("seed: %v", err)
	}

	t.Run("remaining_text по таблице duration_text и флаги", func(t *testing.T) {
		shim := newShimState(map[string]bool{
			"hub": true, "orbit": true, "omniroute": true, "hermes": false,
			"nextcloud": true, "docmost": true, "music": true, "immich": true,
		})
		f := newFixjobsFixture(t, fixjobsOpts{
			files:  map[string]string{"modules.json": string(seed)},
			handle: shim.handler(nil),
			clock:  newTestClock(now),
		})
		resp, body := f.get(t, "/modules/status")
		mustStatus(t, resp, body, http.StatusOK)
		assertDoc(t, body, map[string]any{
			"ok": true,
			"modules": []any{
				moduleRowDoc("hub", "Контур · Студия и viblearn", true,
					float64(n+30), stampAt(n+30), float64(30), "<1м", false, false),
				moduleRowDoc("orbit", "Orbit · Подписки", true,
					float64(n+90), stampAt(n+90), float64(90), "1м", false, false),
				moduleRowDoc("omniroute", "OmniRoute · ИИ-шлюз", true,
					float64(n+3600), stampAt(n+3600), float64(3600), "1ч", false, false),
				moduleRowDoc("hermes", "Hermes · Чат и агенты", false,
					float64(n+3660), stampAt(n+3660), float64(3660), "1ч 1м", false, false),
				moduleRowDoc("nextcloud", "Nextcloud · Документы", true,
					float64(n+86400), stampAt(n+86400), float64(86400), "1д", false, false),
				moduleRowDoc("docmost", "Docmost · Заметки", true,
					float64(n+90000), stampAt(n+90000), float64(90000), "1д 1ч", false, false),
				moduleRowDoc("music", "Музыка · Navidrome", true,
					float64(n-10), stampAt(n-10), float64(-10), "", true, false),
			},
			"always_on": []any{map[string]any{"name": "immich", "title": "Immich · Фото"}},
		})
		calls := f.runner.Calls()
		if len(calls) != 1 || calls[0].name != "sudo" ||
			!reflect.DeepEqual(calls[0].args, []string{"-n", "/opt/lab-bridge/scripts/module-status.sh"}) ||
			calls[0].timeout != 20*time.Second {
			t.Errorf("вызовы module-status = %+v", calls)
		}
	})

	t.Run("сбой или битый вывод module-status.sh → ok=false", func(t *testing.T) {
		for _, variant := range []struct {
			name string
			res  fakeResult
		}{
			{"код 1", fakeResult{1, `{"hub":true}`, "boom"}},
			{"не JSON", fakeResult{0, "not json", ""}},
			{"пустой вывод", fakeResult{0, "", ""}},
			{"не объект", fakeResult{0, "[]", ""}},
		} {
			t.Run(variant.name, func(t *testing.T) {
				handle := func(name string, args []string) fakeResult {
					if name == "sudo" && len(args) == 2 && args[1] == "/opt/lab-bridge/scripts/module-status.sh" {
						return variant.res
					}
					return fakeResult{1, "", "unexpected"}
				}
				f := newFixjobsFixture(t, fixjobsOpts{
					files:  map[string]string{"modules.json": string(seed)},
					handle: handle,
					clock:  newTestClock(now),
				})
				resp, body := f.get(t, "/modules/status")
				mustStatus(t, resp, body, http.StatusOK)
				doc := decodeBody(t, body)
				if doc["ok"] != false {
					t.Errorf("ok = %v, ожидалось false", doc["ok"])
				}
				rows := asSlice(t, doc["modules"])
				if len(rows) != 7 {
					t.Fatalf("строк %d, ожидалось 7", len(rows))
				}
				hub := asMap(t, rows[0])
				if hub["active"] != false || hub["expires"] != float64(n+30) || hub["remaining"] != float64(30) ||
					hub["remaining_text"] != "<1м" || hub["expiring"] != false || hub["indefinite"] != false {
					t.Errorf("hub = %v", hub)
				}
			})
		}
	})

	t.Run("без сохранённых сроков: indefinite у активных", func(t *testing.T) {
		shim := newShimState(map[string]bool{"hub": true})
		f := newFixjobsFixture(t, fixjobsOpts{handle: shim.handler(nil), clock: newTestClock(now)})
		resp, body := f.get(t, "/modules/status")
		mustStatus(t, resp, body, http.StatusOK)
		doc := decodeBody(t, body)
		rows := asSlice(t, doc["modules"])
		hub := asMap(t, rows[0])
		expectKeys(t, hub, "name", "title", "active", "expires", "until", "remaining", "remaining_text", "expiring", "indefinite")
		if hub["active"] != true || hub["expires"] != nil || hub["until"] != nil || hub["remaining"] != nil ||
			hub["remaining_text"] != "" || hub["expiring"] != false || hub["indefinite"] != true {
			t.Errorf("hub = %v", hub)
		}
		orbit := asMap(t, rows[1])
		if orbit["active"] != false || orbit["indefinite"] != false {
			t.Errorf("orbit = %v", orbit)
		}
	})
}

func TestModuleSwitchTTLAndOff(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	n := now.Unix()

	t.Run("on с часами: expires и modules.json", func(t *testing.T) {
		shim := newShimState(nil)
		f := newFixjobsFixture(t, fixjobsOpts{handle: shim.handler(nil), clock: newTestClock(now)})
		resp, body := f.post(t, "/modules/hub/on", []byte(`{"hours":2}`))
		mustStatus(t, resp, body, http.StatusOK)
		doc := decodeBody(t, body)
		expectKeys(t, doc, "ok", "name", "state", "changed", "expires", "status")
		if doc["ok"] != true || doc["name"] != "hub" || doc["state"] != "on" || doc["changed"] != true ||
			doc["expires"] != float64(n+7200) {
			t.Errorf("ответ = %v", doc)
		}
		statusDoc := asMap(t, doc["status"])
		if statusDoc["ok"] != true {
			t.Errorf("status.ok = %v", statusDoc["ok"])
		}
		hubRow := asMap(t, asSlice(t, statusDoc["modules"])[0])
		if hubRow["name"] != "hub" || hubRow["active"] != true || hubRow["expires"] != float64(n+7200) ||
			hubRow["remaining"] != float64(7200) || hubRow["remaining_text"] != "2ч" ||
			hubRow["expiring"] != false || hubRow["indefinite"] != false {
			t.Errorf("hub row = %v", hubRow)
		}

		fileDoc := f.mustFileJSON(t, "modules.json")
		expectKeys(t, fileDoc, "modules")
		mods := asMap(t, fileDoc["modules"])
		if len(mods) != 1 {
			t.Fatalf("modules.json = %v", mods)
		}
		hub := asMap(t, mods["hub"])
		expectKeys(t, hub, "expires", "set_at")
		if hub["expires"] != float64(n+7200) || hub["set_at"] != float64(n) {
			t.Errorf("modules.json hub = %v", hub)
		}

		calls := f.runner.Calls()
		if len(calls) != 3 {
			t.Fatalf("вызовов runner %d, ожидалось 3 (module.sh + 2×module-status.sh): %+v", len(calls), calls)
		}
		if calls[0].name != "sudo" || !reflect.DeepEqual(calls[0].args,
			[]string{"-n", "/opt/lab-bridge/scripts/module.sh", "hub", "on"}) || calls[0].timeout != 150*time.Second {
			t.Errorf("module.sh = %+v", calls[0])
		}
		for _, call := range calls[1:] {
			if !reflect.DeepEqual(call.args, []string{"-n", "/opt/lab-bridge/scripts/module-status.sh"}) || call.timeout != 20*time.Second {
				t.Errorf("module-status.sh = %+v", call)
			}
		}

		lines := f.waitAuditLines(t, 1)
		entry := decodeBody(t, []byte(lines[0]))
		expectKeys(t, entry, "action", "result", "hours", "days", "exit", "state_changed", "time")
		if entry["action"] != "module/hub" || entry["result"] != "on" || entry["hours"] != float64(2) ||
			entry["days"] != float64(0) || entry["exit"] != float64(0) || entry["state_changed"] != true {
			t.Errorf("audit = %q", lines[0])
		}
		f.assertNoTmp(t)
	})

	t.Run("on с днями и с часами+днями", func(t *testing.T) {
		for _, variant := range []struct {
			name   string
			body   string
			ttl    int64
			hours  float64
			days   float64
			remain string
		}{
			{"дни", `{"days":3}`, 3 * 86400, 0, 3, "3д"},
			{"часы и дни", `{"hours":1,"days":1}`, 86400 + 3600, 1, 1, "1д 1ч"},
		} {
			t.Run(variant.name, func(t *testing.T) {
				shim := newShimState(nil)
				f := newFixjobsFixture(t, fixjobsOpts{handle: shim.handler(nil), clock: newTestClock(now)})
				resp, body := f.post(t, "/modules/orbit/on", []byte(variant.body))
				mustStatus(t, resp, body, http.StatusOK)
				doc := decodeBody(t, body)
				if doc["expires"] != float64(n+variant.ttl) || doc["changed"] != true {
					t.Errorf("ответ = %v", doc)
				}
				statusDoc := asMap(t, doc["status"])
				orbitRow := asMap(t, asSlice(t, statusDoc["modules"])[1])
				if orbitRow["remaining"] != float64(variant.ttl) || orbitRow["remaining_text"] != variant.remain {
					t.Errorf("orbit row = %v", orbitRow)
				}
				lines := f.waitAuditLines(t, 1)
				entry := decodeBody(t, []byte(lines[0]))
				if entry["hours"] != variant.hours || entry["days"] != variant.days || entry["result"] != "on" {
					t.Errorf("audit = %q", lines[0])
				}
			})
		}
	})

	t.Run("on 0/0: без срока", func(t *testing.T) {
		shim := newShimState(nil)
		f := newFixjobsFixture(t, fixjobsOpts{handle: shim.handler(nil), clock: newTestClock(now)})
		resp, body := f.post(t, "/modules/docmost/on", nil)
		mustStatus(t, resp, body, http.StatusOK)
		doc := decodeBody(t, body)
		if doc["ok"] != true || doc["expires"] != nil || doc["state"] != "on" || doc["changed"] != true {
			t.Errorf("ответ = %v", doc)
		}
		statusDoc := asMap(t, doc["status"])
		row := asMap(t, asSlice(t, statusDoc["modules"])[5])
		if row["name"] != "docmost" || row["active"] != true || row["expires"] != nil || row["until"] != nil ||
			row["remaining"] != nil || row["remaining_text"] != "" || row["indefinite"] != true || row["expiring"] != false {
			t.Errorf("docmost row = %v", row)
		}
		fileDoc := f.mustFileJSON(t, "modules.json")
		if mods := asMap(t, fileDoc["modules"]); len(mods) != 0 {
			t.Errorf("modules.json = %v, ожидались пустые модули", mods)
		}
		lines := f.waitAuditLines(t, 1)
		entry := decodeBody(t, []byte(lines[0]))
		if entry["hours"] != float64(0) || entry["days"] != float64(0) || entry["result"] != "on" || entry["state_changed"] != true {
			t.Errorf("audit = %q", lines[0])
		}
	})

	t.Run("off снимает срок", func(t *testing.T) {
		seedDoc, _ := json.Marshal(map[string]any{"modules": map[string]any{
			"hub": map[string]any{"expires": n + 99999, "set_at": n - 5},
		}})
		shim := newShimState(map[string]bool{"hub": true})
		f := newFixjobsFixture(t, fixjobsOpts{
			files:  map[string]string{"modules.json": string(seedDoc)},
			handle: shim.handler(nil),
			clock:  newTestClock(now),
		})
		resp, body := f.post(t, "/modules/hub/off", []byte(`{"hours":999}`))
		mustStatus(t, resp, body, http.StatusOK)
		doc := decodeBody(t, body)
		if doc["ok"] != true || doc["name"] != "hub" || doc["state"] != "off" || doc["changed"] != true || doc["expires"] != nil {
			t.Errorf("ответ = %v", doc)
		}
		statusDoc := asMap(t, doc["status"])
		row := asMap(t, asSlice(t, statusDoc["modules"])[0])
		if row["active"] != false || row["expires"] != nil || row["indefinite"] != false || row["expiring"] != false {
			t.Errorf("hub row = %v", row)
		}
		fileDoc := f.mustFileJSON(t, "modules.json")
		if mods := asMap(t, fileDoc["modules"]); len(mods) != 0 {
			t.Errorf("modules.json = %v, ожидались пустые модули", mods)
		}
		calls := f.runner.Calls()
		if len(calls) != 3 || !reflect.DeepEqual(calls[0].args,
			[]string{"-n", "/opt/lab-bridge/scripts/module.sh", "hub", "off"}) {
			t.Errorf("вызовы runner = %+v", calls)
		}
		lines := f.waitAuditLines(t, 1)
		entry := decodeBody(t, []byte(lines[0]))
		if entry["action"] != "module/hub" || entry["result"] != "off" || entry["hours"] != float64(0) ||
			entry["days"] != float64(0) || entry["state_changed"] != true {
			t.Errorf("audit = %q", lines[0])
		}
	})

	t.Run("off: шим не выключил модуль → changed=false, срок всё равно снят", func(t *testing.T) {
		seedDoc, _ := json.Marshal(map[string]any{"modules": map[string]any{
			"hub": map[string]any{"expires": n + 99999, "set_at": n - 5},
		}})
		shim := newShimState(map[string]bool{"hub": true})
		handle := shim.handler(func(name string, args []string) (fakeResult, bool) {
			if name == "sudo" && len(args) == 4 && args[1] == "/opt/lab-bridge/scripts/module.sh" {
				// module.sh отвечает успехом, но модуль остаётся активным.
				return fakeResult{0, "module hub off\n", ""}, true
			}
			return fakeResult{}, false
		})
		f := newFixjobsFixture(t, fixjobsOpts{
			files:  map[string]string{"modules.json": string(seedDoc)},
			handle: handle,
			clock:  newTestClock(now),
		})
		resp, body := f.post(t, "/modules/hub/off", nil)
		mustStatus(t, resp, body, http.StatusOK)
		doc := decodeBody(t, body)
		if doc["changed"] != false || doc["expires"] != nil || doc["state"] != "off" {
			t.Errorf("ответ = %v", doc)
		}
		statusDoc := asMap(t, doc["status"])
		row := asMap(t, asSlice(t, statusDoc["modules"])[0])
		if row["active"] != true || row["expires"] != nil || row["indefinite"] != true {
			t.Errorf("hub row = %v", row)
		}
		fileDoc := f.mustFileJSON(t, "modules.json")
		if mods := asMap(t, fileDoc["modules"]); len(mods) != 0 {
			t.Errorf("modules.json = %v, ожидались пустые модули", mods)
		}
		lines := f.waitAuditLines(t, 1)
		entry := decodeBody(t, []byte(lines[0]))
		if entry["state_changed"] != false || entry["result"] != "off" {
			t.Errorf("audit = %q", lines[0])
		}
	})

	t.Run("сбой module.sh → 502, modules.json не тронут, audit failed", func(t *testing.T) {
		seedDoc, _ := json.Marshal(map[string]any{"modules": map[string]any{
			"hub": map[string]any{"expires": n + 500, "set_at": n - 5},
		}})
		handle := func(name string, args []string) fakeResult {
			if name == "sudo" && len(args) == 4 && args[1] == "/opt/lab-bridge/scripts/module.sh" {
				return fakeResult{2, "", "boom " + join(kwTok, "=", "abc") + "\n"}
			}
			return fakeResult{1, "", "unexpected " + name + " " + strings.Join(args, " ")}
		}
		f := newFixjobsFixture(t, fixjobsOpts{
			files:  map[string]string{"modules.json": string(seedDoc)},
			handle: handle,
			clock:  newTestClock(now),
		})
		resp, body := f.post(t, "/modules/hub/on", []byte(`{"hours":1}`))
		mustStatus(t, resp, body, http.StatusBadGateway)
		assertDoc(t, body, map[string]any{"error": "boom token=***", "exit": float64(2)})
		fileDoc := f.mustFileJSON(t, "modules.json")
		hub := asMap(t, asMap(t, fileDoc["modules"])["hub"])
		if hub["expires"] != float64(n+500) || hub["set_at"] != float64(n-5) {
			t.Errorf("modules.json изменён: %v", hub)
		}
		if calls := f.runner.Calls(); len(calls) != 1 {
			t.Errorf("вызовов runner %d, ожидался 1", len(calls))
		}
		lines := f.waitAuditLines(t, 1)
		entry := decodeBody(t, []byte(lines[0]))
		expectKeys(t, entry, "action", "result", "exit", "detail", "time")
		if entry["action"] != "module/hub" || entry["result"] != "failed" || entry["exit"] != float64(2) ||
			entry["detail"] != "boom token=***" {
			t.Errorf("audit = %q", lines[0])
		}
	})

	t.Run("сбой module.sh: длинный текст режется 300/200", func(t *testing.T) {
		long := strings.Repeat("я", 350)
		handle := func(name string, args []string) fakeResult {
			if name == "sudo" && len(args) == 4 && args[1] == "/opt/lab-bridge/scripts/module.sh" {
				return fakeResult{1, "", long}
			}
			return fakeResult{1, "", "unexpected"}
		}
		f := newFixjobsFixture(t, fixjobsOpts{handle: handle, clock: newTestClock(now)})
		resp, body := f.post(t, "/modules/hub/off", nil)
		mustStatus(t, resp, body, http.StatusBadGateway)
		doc := decodeBody(t, body)
		if doc["error"] != strings.Repeat("я", 300) || doc["exit"] != float64(1) {
			t.Errorf("ответ: error len=%d exit=%v", len(doc["error"].(string)), doc["exit"])
		}
		lines := f.waitAuditLines(t, 1)
		entry := decodeBody(t, []byte(lines[0]))
		if entry["detail"] != strings.Repeat("я", 200) {
			t.Errorf("detail len=%d, ожидалось 200", len(entry["detail"].(string)))
		}
	})

	t.Run("module-status не отвечает → changed=false после 12 попыток", func(t *testing.T) {
		shim := newShimState(nil)
		handle := shim.handler(func(name string, args []string) (fakeResult, bool) {
			if name == "sudo" && len(args) == 2 && args[1] == "/opt/lab-bridge/scripts/module-status.sh" {
				return fakeResult{1, "", "down"}, true
			}
			return fakeResult{}, false
		})
		f := newFixjobsFixture(t, fixjobsOpts{handle: handle, clock: newTestClock(now)})
		resp, body := f.post(t, "/modules/hub/on", []byte(`{"hours":1}`))
		mustStatus(t, resp, body, http.StatusOK)
		doc := decodeBody(t, body)
		if doc["changed"] != false || doc["expires"] != float64(n+3600) {
			t.Errorf("ответ = %v", doc)
		}
		statusDoc := asMap(t, doc["status"])
		if statusDoc["ok"] != false {
			t.Errorf("status.ok = %v", statusDoc["ok"])
		}
		row := asMap(t, asSlice(t, statusDoc["modules"])[0])
		if row["active"] != false || row["expires"] != float64(n+3600) || row["remaining_text"] != "1ч" {
			t.Errorf("hub row = %v", row)
		}
		calls := f.runner.Calls()
		wantStatusCalls := 12 + 1
		if len(calls) != 1+wantStatusCalls {
			t.Errorf("вызовов runner %d, ожидалось %d (module.sh + 12 ожиданий + status)", len(calls), 1+wantStatusCalls)
		}
		fileDoc := f.mustFileJSON(t, "modules.json")
		hub := asMap(t, asMap(t, fileDoc["modules"])["hub"])
		if hub["expires"] != float64(n+3600) {
			t.Errorf("modules.json hub = %v", hub)
		}
	})
}

func TestModuleValidations422(t *testing.T) {
	t.Run("422 без вызова шимов", func(t *testing.T) {
		shim := newShimState(nil)
		f := newFixjobsFixture(t, fixjobsOpts{handle: shim.handler(nil)})
		for _, variant := range []struct {
			name string
			path string
			body string
			want string
		}{
			{"неизвестный модуль on", "/modules/bogus/on", `{}`, "unknown module"},
			{"неизвестный модуль off", "/modules/bogus/off", "", "unknown module"},
			{"immich on", "/modules/immich/on", `{"hours":1}`, "module is always on"},
			{"immich off", "/modules/immich/off", "", "module is always on"},
			{"часы 169", "/modules/hub/on", `{"hours":169}`, "duration out of range"},
			{"дни 366", "/modules/hub/on", `{"days":366}`, "duration out of range"},
			{"сумма > 366 дней", "/modules/hub/on", `{"hours":168,"days":360}`, "duration out of range"},
			{"часы -1", "/modules/hub/on", `{"hours":-1}`, "duration out of range"},
			{"дни -1", "/modules/hub/on", `{"days":-1}`, "duration out of range"},
			{"часы не число", "/modules/hub/on", `{"hours":"abc"}`, "invalid duration"},
			{"дни список", "/modules/hub/on", `{"days":[1]}`, "invalid duration"},
			{"часы объект", "/modules/hub/on", `{"hours":{"a":1}}`, "invalid duration"},
		} {
			t.Run(variant.name, func(t *testing.T) {
				var bodyBytes []byte
				if variant.body != "" {
					bodyBytes = []byte(variant.body)
				}
				resp, body := f.post(t, variant.path, bodyBytes)
				mustStatus(t, resp, body, http.StatusUnprocessableEntity)
				assertDoc(t, body, map[string]any{"error": variant.want})
			})
		}
		if calls := f.runner.Calls(); len(calls) != 0 {
			t.Errorf("валидации вызвали шимы: %+v", calls)
		}
		if lines := f.auditLines(t); len(lines) != 0 {
			t.Errorf("audit при валидации: %v", lines)
		}
		if doc, ok := f.readFileJSON("modules.json"); ok {
			t.Errorf("modules.json создан: %v", doc)
		}
	})

	t.Run("граничные допустимые", func(t *testing.T) {
		for _, variant := range []struct {
			name  string
			body  string
			hours float64
			days  float64
			ttl   int64
		}{
			{"часы 168", `{"hours":168}`, 168, 0, 168 * 3600},
			{"дни 365", `{"days":365}`, 0, 365, 365 * 86400},
			{"ровно 366 дней", `{"hours":144,"days":360}`, 144, 360, 366 * 86400},
			{"часы строкой", `{"hours":"2"}`, 2, 0, 7200},
			{"часы дробные", `{"hours":1.9}`, 1, 0, 3600},
		} {
			t.Run(variant.name, func(t *testing.T) {
				now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
				shim := newShimState(nil)
				f := newFixjobsFixture(t, fixjobsOpts{handle: shim.handler(nil), clock: newTestClock(now)})
				resp, body := f.post(t, "/modules/hub/on", []byte(variant.body))
				mustStatus(t, resp, body, http.StatusOK)
				doc := decodeBody(t, body)
				if doc["expires"] != float64(now.Unix()+variant.ttl) {
					t.Errorf("expires = %v, ожидалось %v", doc["expires"], float64(now.Unix()+variant.ttl))
				}
				lines := f.waitAuditLines(t, 1)
				entry := decodeBody(t, []byte(lines[0]))
				if entry["hours"] != variant.hours || entry["days"] != variant.days {
					t.Errorf("audit = %q", lines[0])
				}
			})
		}
	})
}

// ---------------------------------------------------------------- scheduler

func readModulesState(f *fixjobsFixture) (map[string]any, bool) {
	doc, ok := f.readFileJSON("modules.json")
	if !ok {
		return nil, false
	}
	if doc["modules"] == nil {
		return nil, false
	}
	mods, ok := doc["modules"].(map[string]any)
	if !ok {
		return nil, false
	}
	return mods, true
}

func TestModuleSchedulerExpiredOff(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	n := now.Unix()
	seedDoc, _ := json.Marshal(map[string]any{"modules": map[string]any{
		"hub": map[string]any{"expires": n - 1, "set_at": n - 1000},
	}})
	shim := newShimState(map[string]bool{"hub": true})
	f := newFixjobsFixture(t, fixjobsOpts{
		files:  map[string]string{"modules.json": string(seedDoc)},
		handle: shim.handler(nil),
		clock:  newTestClock(now),
	})
	ctx, cancel := context.WithCancel(context.Background())
	f.srv.StartScheduler(ctx)
	defer func() {
		cancel()
		time.Sleep(10 * time.Millisecond)
	}()

	f.waitFor("modules.json опустел после выключения", func() bool {
		mods, ok := readModulesState(f)
		return ok && len(mods) == 0
	})
	calls := f.runner.Calls()
	if len(calls) != 2 {
		t.Fatalf("вызовов runner %d, ожидалось 2 (module.sh off + module-status.sh): %+v", len(calls), calls)
	}
	if calls[0].name != "sudo" || !reflect.DeepEqual(calls[0].args,
		[]string{"-n", "/opt/lab-bridge/scripts/module.sh", "hub", "off"}) || calls[0].timeout != 150*time.Second {
		t.Errorf("module.sh = %+v", calls[0])
	}
	if !reflect.DeepEqual(calls[1].args, []string{"-n", "/opt/lab-bridge/scripts/module-status.sh"}) {
		t.Errorf("module-status.sh = %+v", calls[1])
	}

	lines := f.waitAuditLines(t, 1)
	entry := decodeBody(t, []byte(lines[0]))
	expectKeys(t, entry, "action", "event", "result", "time")
	if entry["action"] != "module/hub" || entry["event"] != "expire" || entry["result"] != "off" {
		t.Errorf("audit = %q", lines[0])
	}
	f.assertNoTmp(t)
}

func TestModuleSchedulerIgnoresNotExpired(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	n := now.Unix()
	seedDoc, _ := json.Marshal(map[string]any{"modules": map[string]any{
		"hub": map[string]any{"expires": n + 1000, "set_at": n - 1000},
	}})
	shim := newShimState(map[string]bool{"hub": true})
	f := newFixjobsFixture(t, fixjobsOpts{
		files:  map[string]string{"modules.json": string(seedDoc)},
		handle: shim.handler(nil),
		clock:  newTestClock(now),
	})
	ctx, cancel := context.WithCancel(context.Background())
	f.srv.StartScheduler(ctx)
	time.Sleep(80 * time.Millisecond)
	cancel()
	time.Sleep(10 * time.Millisecond)

	if calls := f.runner.Calls(); len(calls) != 0 {
		t.Errorf("планировщик тронул неистёкший модуль: %+v", calls)
	}
	mods, ok := readModulesState(f)
	if !ok || len(mods) != 1 {
		t.Fatalf("modules.json = %v", mods)
	}
	hub := asMap(t, mods["hub"])
	if hub["expires"] != float64(n+1000) || hub["set_at"] != float64(n-1000) {
		t.Errorf("modules.json изменён: %v", hub)
	}
	if lines := f.auditLines(t); len(lines) != 0 {
		t.Errorf("audit: %v", lines)
	}
}

func TestModuleSchedulerRetryOnShimFailure(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	n := now.Unix()
	seedDoc, _ := json.Marshal(map[string]any{"modules": map[string]any{
		"hub": map[string]any{"expires": n - 1, "set_at": n - 1000},
	}})
	shim := newShimState(map[string]bool{"hub": true})
	offCalls := 0
	handle := shim.handler(func(name string, args []string) (fakeResult, bool) {
		if name == "sudo" && len(args) == 4 && args[1] == "/opt/lab-bridge/scripts/module.sh" {
			shim.mu.Lock()
			offCalls++
			call := offCalls
			shim.mu.Unlock()
			if call == 1 {
				return fakeResult{3, "", "shim failed"}, true
			}
			return fakeResult{}, false // успешный путь shimState.handler
		}
		return fakeResult{}, false
	})
	f := newFixjobsFixture(t, fixjobsOpts{
		files:  map[string]string{"modules.json": string(seedDoc)},
		handle: handle,
		clock:  newTestClock(now),
	})
	ctx, cancel := context.WithCancel(context.Background())
	f.srv.StartScheduler(ctx)
	defer func() {
		cancel()
		time.Sleep(10 * time.Millisecond)
	}()

	lines := f.waitAuditLines(t, 1)
	entry := decodeBody(t, []byte(lines[0]))
	expectKeys(t, entry, "action", "event", "result", "exit", "time")
	if entry["action"] != "module/hub" || entry["event"] != "expire" || entry["result"] != "failed" || entry["exit"] != float64(3) {
		t.Errorf("audit[0] = %q", lines[0])
	}
	mods, ok := readModulesState(f)
	if !ok {
		t.Fatal("modules.json пропал")
	}
	hub := asMap(t, mods["hub"])
	if hub["expires"] != float64(n+60) || hub["set_at"] != float64(n-1000) {
		t.Errorf("после сбоя modules.json = %v, ожидался expires=%v", hub, float64(n+60))
	}
	// Пока expires в будущем, повторов нет.
	time.Sleep(50 * time.Millisecond)
	if calls := f.runner.Calls(); len(calls) != 1 {
		t.Errorf("повтор до истечения +60 с: вызовов %d (%+v)", len(calls), calls)
	}

	f.clock.Advance(61 * time.Second)
	f.waitFor("повторное выключение после +60 с", func() bool {
		mods, ok := readModulesState(f)
		return ok && len(mods) == 0
	})
	lines = f.waitAuditLines(t, 2)
	entry = decodeBody(t, []byte(lines[1]))
	expectKeys(t, entry, "action", "event", "result", "time")
	if entry["action"] != "module/hub" || entry["event"] != "expire" || entry["result"] != "off" {
		t.Errorf("audit[1] = %q", lines[1])
	}
	if calls := f.runner.Calls(); len(calls) != 3 {
		t.Errorf("вызовов runner %d, ожидалось 3 (2×module.sh + status): %+v", len(calls), calls)
	}
}

func TestModuleSchedulerRetryOnStillActive(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	n := now.Unix()
	seedDoc, _ := json.Marshal(map[string]any{"modules": map[string]any{
		"hub": map[string]any{"expires": n - 1, "set_at": n - 1000},
	}})
	shim := newShimState(map[string]bool{"hub": true})
	handle := shim.handler(func(name string, args []string) (fakeResult, bool) {
		if name == "sudo" && len(args) == 4 && args[1] == "/opt/lab-bridge/scripts/module.sh" {
			// module.sh «выполнен», но модуль остаётся активным.
			return fakeResult{0, "module hub off\n", ""}, true
		}
		return fakeResult{}, false
	})
	f := newFixjobsFixture(t, fixjobsOpts{
		files:  map[string]string{"modules.json": string(seedDoc)},
		handle: handle,
		clock:  newTestClock(now),
	})
	ctx, cancel := context.WithCancel(context.Background())
	f.srv.StartScheduler(ctx)
	defer func() {
		cancel()
		time.Sleep(10 * time.Millisecond)
	}()

	lines := f.waitAuditLines(t, 1)
	entry := decodeBody(t, []byte(lines[0]))
	expectKeys(t, entry, "action", "event", "result", "time")
	if entry["action"] != "module/hub" || entry["event"] != "expire" || entry["result"] != "still-active" {
		t.Errorf("audit[0] = %q", lines[0])
	}
	mods, ok := readModulesState(f)
	if !ok {
		t.Fatal("modules.json пропал")
	}
	hub := asMap(t, mods["hub"])
	if hub["expires"] != float64(n+60) || hub["set_at"] != float64(n-1000) {
		t.Errorf("после still-active modules.json = %v, ожидался expires=%v", hub, float64(n+60))
	}
	calls := f.runner.Calls()
	if len(calls) != 11 {
		t.Fatalf("вызовов runner %d, ожидалось 11 (module.sh + 10×module-status): %+v", len(calls), calls)
	}
	for _, call := range calls[1:] {
		if !reflect.DeepEqual(call.args, []string{"-n", "/opt/lab-bridge/scripts/module-status.sh"}) {
			t.Errorf("ожидался module-status.sh, получено %+v", call)
		}
	}
	time.Sleep(50 * time.Millisecond)
	if got := len(f.runner.Calls()); got != 11 {
		t.Errorf("повтор до истечения +60 с: вызовов %d", got)
	}

	shim.mu.Lock()
	shim.active["hub"] = false
	shim.mu.Unlock()
	f.clock.Advance(61 * time.Second)
	f.waitFor("модуль выключился после повтора", func() bool {
		mods, ok := readModulesState(f)
		return ok && len(mods) == 0
	})
	lines = f.waitAuditLines(t, 2)
	entry = decodeBody(t, []byte(lines[1]))
	if entry["result"] != "off" {
		t.Errorf("audit[1] = %q", lines[1])
	}
	if calls := f.runner.Calls(); len(calls) != 13 {
		t.Errorf("вызовов runner %d, ожидалось 13 (2×module.sh + 11×module-status): %+v", len(calls), calls)
	}
}

func TestStateFilesAtomic(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	shim := newShimState(nil)
	handle := func(name string, args []string) fakeResult {
		if name == "sudo" && len(args) == 2 && args[0] == "-n" && args[1] == "/opt/lab-bridge/scripts/update-hub.sh" {
			return fakeResult{0, "ok\n", ""}
		}
		return shim.handler(nil)(name, args)
	}
	f := newFixjobsFixture(t, fixjobsOpts{handle: handle, clock: newTestClock(now)})
	resp, body := f.post(t, "/modules/hub/on", []byte(`{"hours":1}`))
	mustStatus(t, resp, body, http.StatusOK)
	resp, body = f.post(t, "/updates/hub", nil)
	mustStatus(t, resp, body, http.StatusAccepted)
	f.waitJob(t, decodeBody(t, body)["job_id"].(string))
	f.waitAuditLines(t, 2)

	modulesDoc := f.mustFileJSON(t, "modules.json")
	expectKeys(t, modulesDoc, "modules")
	updatesDoc := f.mustFileJSON(t, "updates.json")
	expectKeys(t, updatesDoc, "last", "fix")
	hub := asMap(t, asMap(t, updatesDoc["last"])["hub"])
	expectKeys(t, hub, "state", "exit", "time", "text", "job", "tail")
	f.assertNoTmp(t)
}
