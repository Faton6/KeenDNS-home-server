package homeapp

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"

	_ "modernc.org/sqlite"

	"github.com/Faton6/home-lab/internal/hub"
	"github.com/Faton6/home-lab/internal/jsonx"
)

var (
	testWidgetToken = strings.Repeat("w", 40)
	testStudioToken = strings.Repeat("s", 40)
)

// unitHubData — ответы фейкового hub для порта homeapp/tests/test_api.py.
const unitHubData = `{
	"zone":"UTC","research":[1,10],"media":[0,12],"links":["sensitive"],
	"integrations":{"Immich":true,"Hermes Gateway":true},
	"channels":{"tg":"sensitive"},
	"posts":[
		{"id":1,"rev":3,"kind":"research","state":"review","data":{"tg":"a","x":"b","li":"c"}},
		{"id":2,"rev":1,"kind":"media","state":"review","data":{"ig":"d","files":["sensitive"]}}
	],
	"jobs":[{"id":7,"status":"done","kind":"media","note":"sensitive"}]
}`

func decodeTestJSON(t *testing.T, data []byte) any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("decode JSON %q: %v", string(data), err)
	}
	return v
}

func mustObj(t *testing.T, v any) map[string]any {
	t.Helper()
	obj, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("want JSON object, got %T (%v)", v, v)
	}
	return obj
}

func mustArr(t *testing.T, v any) []any {
	t.Helper()
	arr, ok := v.([]any)
	if !ok {
		t.Fatalf("want JSON array, got %T (%v)", v, v)
	}
	return arr
}

func mustStr(t *testing.T, v any) string {
	t.Helper()
	s, ok := v.(string)
	if !ok {
		t.Fatalf("want JSON string, got %T (%v)", v, v)
	}
	return s
}

func mustNum(t *testing.T, v any) int64 {
	t.Helper()
	n, ok := v.(json.Number)
	if !ok {
		t.Fatalf("want JSON number, got %T (%v)", v, v)
	}
	i, err := n.Int64()
	if err != nil {
		t.Fatalf("want integer number, got %q", n.String())
	}
	return i
}

func mustBool(t *testing.T, v any) bool {
	t.Helper()
	b, ok := v.(bool)
	if !ok {
		t.Fatalf("want JSON bool, got %T (%v)", v, v)
	}
	return b
}

func assertJSONEqual(t *testing.T, got any, want string) {
	t.Helper()
	wantVal := decodeTestJSON(t, []byte(want))
	if !reflect.DeepEqual(got, wantVal) {
		t.Fatalf("JSON mismatch:\n got: %v\nwant: %s", got, want)
	}
}

type apiResponse struct {
	status int
	body   string
	header http.Header
}

func (r *apiResponse) json(t *testing.T) any {
	t.Helper()
	return decodeTestJSON(t, []byte(r.body))
}

func (r *apiResponse) detail(t *testing.T) string {
	t.Helper()
	return mustStr(t, mustObj(t, r.json(t))["detail"])
}

// apiFixture — тестовый homeapp api поверх фейкового или настоящего hub.
type apiFixture struct {
	t      *testing.T
	env    map[string]string
	server *httptest.Server
	hub    *fakeHub
}

func (f *apiFixture) do(method, target, body, auth string) *apiResponse {
	f.t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, f.server.URL+target, reader)
	if err != nil {
		f.t.Fatalf("new request: %v", err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	switch auth {
	case "":
		req.Header.Set("Authorization", "Bearer "+testWidgetToken)
	case "-":
		// гость: без заголовка Authorization
	default:
		req.Header.Set("Authorization", auth)
	}
	resp, err := f.server.Client().Do(req)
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

func (f *apiFixture) get(target, auth string) *apiResponse {
	return f.do(http.MethodGet, target, "", auth)
}

func (f *apiFixture) post(target, body, auth string) *apiResponse {
	return f.do(http.MethodPost, target, body, auth)
}

// fakeHub — httptest-заглушка hub: GET /state отдаёт data, POST /action
// записывает тело и отвечает {"ok": true}.
type fakeHub struct {
	t      *testing.T
	mu     sync.Mutex
	data   map[string]any
	calls  []string
	server *httptest.Server
}

func newFakeHub(t *testing.T, data map[string]any) *fakeHub {
	fh := &fakeHub{t: t, data: data}
	fh.server = httptest.NewServer(http.HandlerFunc(fh.serve))
	t.Cleanup(fh.server.Close)
	return fh
}

func (fh *fakeHub) serve(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+testStudioToken {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	switch {
	case r.URL.Path == "/state" && r.Method == http.MethodGet:
		fh.mu.Lock()
		body, err := jsonx.Marshal(fh.data)
		fh.mu.Unlock()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	case r.URL.Path == "/action" && r.Method == http.MethodPost:
		if r.Header.Get("X-Home") != "1" || r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "bad headers", http.StatusForbidden)
			return
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		fh.mu.Lock()
		fh.calls = append(fh.calls, string(raw))
		fh.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	default:
		http.NotFound(w, r)
	}
}

func (fh *fakeHub) mutate(fn func(map[string]any)) {
	fh.mu.Lock()
	defer fh.mu.Unlock()
	fn(fh.data)
}

func (fh *fakeHub) recorded() []string {
	fh.mu.Lock()
	defer fh.mu.Unlock()
	return append([]string(nil), fh.calls...)
}

func (fh *fakeHub) assertNoCalls(t *testing.T) {
	t.Helper()
	if calls := fh.recorded(); len(calls) != 0 {
		t.Fatalf("unexpected hub /action calls: %v", calls)
	}
}

func (fh *fakeHub) popCall(t *testing.T) any {
	t.Helper()
	fh.mu.Lock()
	defer fh.mu.Unlock()
	if len(fh.calls) == 0 {
		t.Fatal("expected a hub /action call, got none")
	}
	last := fh.calls[len(fh.calls)-1]
	fh.calls = fh.calls[:len(fh.calls)-1]
	return decodeTestJSON(t, []byte(last))
}

func newAPIForHub(t *testing.T, fh *fakeHub, env map[string]string) *apiFixture {
	t.Helper()
	handler, err := NewAPI(Config{Env: func(key string) string { return env[key] }})
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return &apiFixture{t: t, env: env, server: srv, hub: fh}
}

func newUnitAPI(t *testing.T) *apiFixture {
	t.Helper()
	fh := newFakeHub(t, decodeTestJSON(t, []byte(unitHubData)).(map[string]any))
	env := map[string]string{
		"STUDIO_INTERNAL_URL":  fh.server.URL,
		"STUDIO_SERVICE_TOKEN": testStudioToken,
		"HOMEAPP_WIDGET_TOKEN": testWidgetToken,
		"HOMEAPP_OWNER_WRITES": "1",
		"IDEA_DATABASE":        filepath.Join(t.TempDir(), "ideas.sqlite"),
	}
	return newAPIForHub(t, fh, env)
}

func newRawAPI(t *testing.T, handler http.HandlerFunc, overrides map[string]string) *apiFixture {
	t.Helper()
	hubSrv := httptest.NewServer(handler)
	t.Cleanup(hubSrv.Close)
	env := map[string]string{
		"STUDIO_INTERNAL_URL":  hubSrv.URL,
		"STUDIO_SERVICE_TOKEN": testStudioToken,
		"HOMEAPP_WIDGET_TOKEN": testWidgetToken,
		"HOMEAPP_OWNER_WRITES": "1",
		"IDEA_DATABASE":        filepath.Join(t.TempDir(), "ideas.sqlite"),
	}
	for key, value := range overrides {
		if value == "" {
			delete(env, key)
		} else {
			env[key] = value
		}
	}
	apiHandler, err := NewAPI(Config{Env: func(key string) string { return env[key] }})
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	srv := httptest.NewServer(apiHandler)
	t.Cleanup(srv.Close)
	return &apiFixture{t: t, env: env, server: srv}
}

func expectError(t *testing.T, r *apiResponse, status int, detail string) {
	t.Helper()
	if r.status != status || r.detail(t) != detail {
		t.Fatalf("got %d %s; want %d %q", r.status, r.body, status, detail)
	}
}

// --- Порт homeapp/tests/test_api.py (8 тестов) ---

func TestAccess(t *testing.T) {
	f := newUnitAPI(t)
	if r := f.get("/health", "-"); r.status != 200 || r.body != `{"ok":true}` {
		t.Fatalf("GET /health = %d %s", r.status, r.body)
	}
	for _, path := range []string{"/studio/state", "/studio/ideas", "/studio/courses"} {
		if r := f.get(path, "-"); r.status != 401 || r.detail(t) != "unauthorized" {
			t.Fatalf("guest GET %s = %d %s", path, r.status, r.body)
		}
		if r := f.get(path, "Bearer "+testStudioToken); r.status != 401 {
			t.Fatalf("studio-token GET %s = %d %s", path, r.status, r.body)
		}
	}
	state := f.get("/studio/state", "")
	if state.status != 200 {
		t.Fatalf("GET /studio/state = %d %s", state.status, state.body)
	}
	if strings.Contains(state.body, "sensitive") {
		t.Fatalf("state leaks private fields: %s", state.body)
	}
	delete(f.env, "HOMEAPP_OWNER_WRITES")
	if r := f.post("/studio/posts/1/action", `{"rev":3,"action":"reject"}`, ""); r.status != 403 || r.detail(t) != "read-only" {
		t.Fatalf("read-only action = %d %s", r.status, r.body)
	}
	f.env["HOMEAPP_OWNER_WRITES"] = "1"
	// Виджетный токен не может совпадать с сервисным или календарным.
	f.env["HOMEAPP_WIDGET_TOKEN"] = testStudioToken
	expectError(t, f.get("/studio/state", ""), 503, "widget authentication not configured")
	calendarToken := strings.Repeat("c", 40)
	f.env["HOMEAPP_CALENDAR_TOKEN"] = calendarToken
	f.env["HOMEAPP_WIDGET_TOKEN"] = calendarToken
	if r := f.get("/studio/state", "Bearer "+calendarToken); r.status != 503 {
		t.Fatalf("widget token == calendar token = %d %s", r.status, r.body)
	}
	delete(f.env, "HOMEAPP_WIDGET_TOKEN")
	expectError(t, f.get("/studio/state", ""), 503, "widget authentication not configured")
	f.hub.assertNoCalls(t)
}

func TestForbidRelayAndSchedule(t *testing.T) {
	f := newUnitAPI(t)
	if r := f.post("/studio/action", `{"action":"approve"}`, ""); r.status != 404 {
		t.Fatalf("POST /studio/action = %d %s", r.status, r.body)
	}
	for _, body := range []string{
		`{"rev":3,"action":"approve"}`,
		`{"rev":3,"action":"settings"}`,
		`{"rev":3,"action":"resolve"}`,
		`{"rev":3,"action":"reject","targets":["tg"]}`,
		`{"rev":true,"action":"cancel"}`,
	} {
		if r := f.post("/studio/posts/1/action", body, ""); r.status != 422 || r.detail(t) != "invalid request" {
			t.Fatalf("POST action %s = %d %s", body, r.status, r.body)
		}
	}
	expectError(t, f.post("/studio/posts/1/action", `{"rev":3,"action":"restore"}`, ""), 409, "invalid transition")
	expectError(t, f.post("/studio/posts/5/action", `{"rev":1,"action":"reject"}`, ""), 404, "post not found")
	expectError(t, f.post("/studio/posts/1/action", `{"rev":1,"action":"reject"}`, ""), 409, "post changed")
	f.hub.assertNoCalls(t)
}

func TestSavePreservesChannelAndFiles(t *testing.T) {
	f := newUnitAPI(t)
	for _, body := range []string{
		`{"rev":3,"channel":"x","text":"  "}`,
		`{"rev":3,"channel":"x","text":"` + strings.Repeat("z", 281) + `"}`,
		`{"rev":3,"channel":"ig","text":"v"}`,
		`{"rev":3,"channel":"x","text":"v","files":[]}`,
		`{"rev":3,"channel":"x","text":"v","action":"approve"}`,
	} {
		if r := f.post("/studio/posts/1/save", body, ""); r.status < 400 {
			t.Fatalf("save %s = %d %s", body, r.status, r.body)
		}
	}
	f.hub.assertNoCalls(t)
	r := f.post("/studio/posts/1/save", `{"rev":3,"channel":"x","text":" v "}`, "")
	if r.status != 200 {
		t.Fatalf("save post 1 = %d %s", r.status, r.body)
	}
	assertJSONEqual(t, r.json(t), `{"ok":true,"revision":"1-4"}`)
	assertJSONEqual(t, f.hub.popCall(t), `{"id":1,"rev":3,"action":"save","copy":{"tg":"a","x":"v","li":"c"}}`)
	r = f.post("/studio/posts/2/save", `{"rev":1,"channel":"ig","text":"caption"}`, "")
	if r.status != 200 {
		t.Fatalf("save post 2 = %d %s", r.status, r.body)
	}
	assertJSONEqual(t, r.json(t), `{"ok":true,"revision":"2-2"}`)
	assertJSONEqual(t, f.hub.popCall(t), `{"id":2,"rev":1,"action":"save","copy":{"ig":"caption"},"files":["sensitive"]}`)
	f.hub.assertNoCalls(t)
}

func TestJobs(t *testing.T) {
	f := newUnitAPI(t)
	for _, kind := range []string{"paper", "win", "project"} {
		r := f.post("/studio/generate", fmt.Sprintf(`{"kind":%q,"note":"topic"}`, kind), "")
		if r.status != 200 {
			t.Fatalf("generate %s = %d %s", kind, r.status, r.body)
		}
		assertJSONEqual(t, f.hub.popCall(t), fmt.Sprintf(`{"action":"generate","kind":"research","note":"/%s topic"}`, kind))
	}
	if r := f.post("/studio/retry", `{"id":7}`, ""); r.status != 409 {
		t.Fatalf("retry done job = %d %s", r.status, r.body)
	}
	f.hub.mutate(func(d map[string]any) { d["integrations"] = map[string]any{} })
	if r := f.post("/studio/generate", `{"kind":"paper","note":""}`, ""); r.status != 409 {
		t.Fatalf("generate without integrations = %d %s", r.status, r.body)
	}
	f.hub.assertNoCalls(t)
}

func TestIdeas(t *testing.T) {
	f := newUnitAPI(t)
	for _, note := range []string{"Some  Idea", "some idea"} {
		if r := f.post("/studio/ideas", fmt.Sprintf(`{"kind":"project","note":%q}`, note), ""); r.status != 200 {
			t.Fatalf("create idea = %d %s", r.status, r.body)
		}
	}
	inbox := mustObj(t, f.get("/studio/ideas", "").json(t))
	rows := mustArr(t, inbox["ideas"])
	if len(rows) != 1 {
		t.Fatalf("ideas len = %d, want 1", len(rows))
	}
	first := mustObj(t, rows[0])
	if mustNum(t, first["archived"]) != 0 || mustStr(t, first["note"]) != "Some  Idea" ||
		mustStr(t, first["label"]) != "Проект" || mustStr(t, first["kind"]) != "project" {
		t.Fatalf("idea = %v", first)
	}
	if r := f.post("/studio/ideas/1/archive", "", ""); r.status != 200 {
		t.Fatalf("archive = %d %s", r.status, r.body)
	}
	rows = mustArr(t, mustObj(t, f.get("/studio/ideas", "").json(t))["ideas"])
	if mustNum(t, mustObj(t, rows[0])["archived"]) != 1 {
		t.Fatalf("archived idea = %v", rows[0])
	}
	f.hub.assertNoCalls(t)
}

func TestFilteredQueueAndPrivateErrors(t *testing.T) {
	f := newUnitAPI(t)
	f.hub.mutate(func(d map[string]any) {
		posts := mustArr(t, d["posts"])
		base := mustObj(t, posts[0])
		extra := make([]any, 0, 13)
		for n := 0; n < 13; n++ {
			copied := make(map[string]any, len(base))
			for k, v := range base {
				copied[k] = v
			}
			copied["id"] = json.Number(fmt.Sprint(n + 10))
			extra = append(extra, copied)
		}
		d["posts"] = append(extra, posts...)
		job := mustObj(t, mustArr(t, d["jobs"])[0])
		job["status"] = "Готово 1 из 2 · Файл больше 600 МБ · private"
	})
	r := f.get("/studio/state?section=media&q=D&page=2", "")
	if r.status != 200 {
		t.Fatalf("filtered state = %d %s", r.status, r.body)
	}
	res := mustObj(t, r.json(t))
	if mustNum(t, res["pages"]) != 1 {
		t.Fatalf("pages = %v, want 1", res["pages"])
	}
	rows := mustArr(t, res["posts"])
	if len(rows) != 1 || mustStr(t, mustObj(t, rows[0])["key"]) != "2" {
		t.Fatalf("posts = %v, want post key 2", rows)
	}
	jobs := mustArr(t, res["jobs"])
	if got := mustStr(t, mustObj(t, jobs[0])["status"]); got != "Готово 1 из 2 · Файл больше 600 МБ" {
		t.Fatalf("job status = %q", got)
	}
	if strings.Contains(r.body, "private") {
		t.Fatalf("state leaks private text: %s", r.body)
	}
	archive := mustObj(t, f.get("/studio/state?section=archive", "").json(t))
	if posts := mustArr(t, archive["posts"]); len(posts) != 0 {
		t.Fatalf("archive posts = %v, want []", posts)
	}
}

func TestInboxPagingAndRestore(t *testing.T) {
	f := newUnitAPI(t)
	for i := 0; i < 51; i++ {
		if r := f.post("/studio/ideas", fmt.Sprintf(`{"kind":"project","note":"%d"}`, i), ""); r.status != 200 {
			t.Fatalf("create idea %d = %d %s", i, r.status, r.body)
		}
	}
	page5 := mustArr(t, mustObj(t, f.get("/studio/ideas?page=5", "").json(t))["ideas"])
	if mustNum(t, mustObj(t, page5[len(page5)-1])["id"]) != 1 {
		t.Fatalf("last idea on page 5 = %v, want id 1", page5[len(page5)-1])
	}
	if r := f.post("/studio/ideas/1/archive", "", ""); r.status != 200 {
		t.Fatalf("archive = %d %s", r.status, r.body)
	}
	archived := mustArr(t, mustObj(t, f.get("/studio/ideas?view=archive", "").json(t))["ideas"])
	if len(archived) == 0 || mustNum(t, mustObj(t, archived[0])["id"]) != 1 {
		t.Fatalf("archive view = %v", archived)
	}
	restored := mustObj(t, f.post("/studio/ideas", `{"kind":"project","note":"0"}`, "").json(t))
	if mustNum(t, restored["id"]) != 1 || mustStr(t, restored["result"]) != "restored" {
		t.Fatalf("restore = %v", restored)
	}
	first := mustObj(t, mustArr(t, mustObj(t, f.get("/studio/ideas", "").json(t))["ideas"])[0])
	if mustNum(t, first["id"]) != 1 {
		t.Fatalf("first idea after restore = %v, want id 1", first)
	}
}

func TestSafeProgressAndLinks(t *testing.T) {
	f := newUnitAPI(t)
	f.env["STUDIO_PUBLIC_URL"] = "https://studio.example.org/"
	f.hub.mutate(func(d map[string]any) {
		job := mustObj(t, mustArr(t, d["jobs"])[0])
		job["status"] = "running"
		job["note"] = "Обработка подборки 2 из 4"
		post := mustObj(t, mustArr(t, d["posts"])[0])
		mustObj(t, post["data"])["source"] = "https://example.org/source"
	})
	res := mustObj(t, f.get("/studio/state", "").json(t))
	if got := mustStr(t, mustObj(t, mustArr(t, res["jobs"])[0])["status"]); got != "Обработка подборки 2 из 4" {
		t.Fatalf("job status = %q", got)
	}
	if got := mustStr(t, res["publicUrl"]); got != "https://studio.example.org" {
		t.Fatalf("publicUrl = %q", got)
	}
	if got := mustStr(t, mustObj(t, mustArr(t, res["posts"])[0])["sourceLink"]); got != "https://example.org/source" {
		t.Fatalf("sourceLink = %q", got)
	}
	f.hub.mutate(func(d map[string]any) {
		job := mustObj(t, mustArr(t, d["jobs"])[0])
		job["note"] = "Обработка подборки 2 из 4 private text"
	})
	res = mustObj(t, f.get("/studio/state", "").json(t))
	if got := mustStr(t, mustObj(t, mustArr(t, res["jobs"])[0])["status"]); got != "В работе" {
		t.Fatalf("job status with private note = %q, want «В работе»", got)
	}
}

// --- Новые тесты Task 14 ---

func TestPostWithoutBodyIsInvalidRequest(t *testing.T) {
	f := newUnitAPI(t)
	for _, target := range []string{
		"/studio/posts/1/action", "/studio/posts/1/save", "/studio/generate",
		"/studio/retry", "/studio/slot", "/studio/ideas",
	} {
		r := f.post(target, "", "")
		if r.status != 422 || r.detail(t) != "invalid request" {
			t.Fatalf("POST %s без тела = %d %s", target, r.status, r.body)
		}
	}
	for _, body := range []string{`{`, `[]`, `null`, `"x"`, `1`} {
		r := f.post("/studio/generate", body, "")
		if r.status != 422 || r.detail(t) != "invalid request" {
			t.Fatalf("POST /studio/generate %q = %d %s", body, r.status, r.body)
		}
	}
	// Тело не-JSON Content-Type, даже с валидным JSON внутри, — 422.
	req, err := http.NewRequest(http.MethodPost, f.server.URL+"/studio/generate", strings.NewReader(`{"kind":"paper","note":"x"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+testWidgetToken)
	req.Header.Set("Content-Type", "text/plain")
	resp, err := f.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 422 {
		t.Fatalf("text/plain body status = %d, want 422", resp.StatusCode)
	}
	// archive не требует тела запроса.
	if r := f.post("/studio/ideas", `{"kind":"paper","note":"идея"}`, ""); r.status != 200 {
		t.Fatalf("create idea = %d %s", r.status, r.body)
	}
	if r := f.post("/studio/ideas/1/archive", "", ""); r.status != 200 {
		t.Fatalf("archive without body = %d %s", r.status, r.body)
	}
	f.hub.assertNoCalls(t)
}

func TestStrictModelValidation(t *testing.T) {
	f := newUnitAPI(t)
	long := func(n int) string { return strings.Repeat("n", n) }
	cases := []struct {
		target string
		body   string
		detail string
	}{
		{"/studio/generate", `{"kind":"paper","note":"x","extra":1}`, "invalid request"},
		{"/studio/generate", `{"kind":"paper","note":"x","Kind":"paper"}`, "invalid request"},
		{"/studio/generate", `{"kind":"paper","note":123}`, "invalid request"},
		{"/studio/generate", `{"kind":"paper"}`, "invalid request"},
		{"/studio/generate", `{"kind":"blog","note":"x"}`, "invalid request"},
		{"/studio/generate", `{"kind":"paper","note":"` + long(1801) + `"}`, "invalid request"},
		{"/studio/slot", `{"kind":"media","day":"0","hour":22,"oldDay":7,"oldHour":18,"x":1}`, "invalid request"},
		{"/studio/slot", `{"kind":"media","day":"8","hour":22,"oldDay":7,"oldHour":18}`, "invalid request"},
		{"/studio/slot", `{"kind":"media","day":0,"hour":22,"oldDay":7,"oldHour":18}`, "invalid request"},
		{"/studio/slot", `{"kind":"media","day":"0","hour":24,"oldDay":7,"oldHour":18}`, "invalid request"},
		{"/studio/slot", `{"kind":"media","day":"0","hour":22,"oldDay":8,"oldHour":18}`, "invalid request"},
		{"/studio/slot", `{"kind":"paper","day":"0","hour":22,"oldDay":7,"oldHour":18}`, "invalid request"},
		{"/studio/posts/1/action", `{"action":"reject"}`, "invalid request"},
		{"/studio/posts/1/action", `{"rev":0,"action":"reject"}`, "invalid request"},
		{"/studio/posts/1/action", `{"rev":3.0,"action":"reject"}`, "invalid request"},
		{"/studio/posts/1/action", `{"rev":"3","action":"reject"}`, "invalid request"},
		{"/studio/posts/abc/action", `{"rev":3,"action":"reject"}`, "invalid request"},
		{"/studio/posts/1/save", `{"rev":3,"channel":"foo","text":"v"}`, "invalid request"},
		{"/studio/posts/1/save", `{"rev":3,"channel":"x","text":""}`, "invalid request"},
		{"/studio/posts/1/save", `{"rev":3,"channel":"x","text":"` + long(4097) + `"}`, "invalid request"},
		{"/studio/posts/1/save", `{"rev":3,"channel":"x","text":"v","targets":["tg"]}`, "invalid request"},
		{"/studio/posts/1/save", `{"Rev":3,"channel":"x","text":"v"}`, "invalid request"},
		{"/studio/ideas", `{"kind":"project","note":""}`, "invalid request"},
		{"/studio/ideas", `{"kind":"project","note":"   "}`, "empty note"},
		{"/studio/ideas", `{"kind":"project","note":"` + long(1801) + `"}`, "invalid request"},
		{"/studio/ideas", `{"kind":"project","note":"x","extra":true}`, "invalid request"},
		{"/studio/ideas/abc/archive", ``, "invalid request"},
	}
	for _, tc := range cases {
		r := f.post(tc.target, tc.body, "")
		if r.status != 422 || r.detail(t) != tc.detail {
			t.Errorf("POST %s %s = %d %s; want 422 %q", tc.target, tc.body, r.status, r.body, tc.detail)
		}
	}
	queryCases := []struct {
		target string
		detail string
	}{
		{"/studio/state?section=foo", "invalid request"},
		{"/studio/state?page=0", "invalid request"},
		{"/studio/state?page=1000001", "invalid request"},
		{"/studio/state?page=abc", "invalid request"},
		{"/studio/state?page=", "invalid request"},
		{"/studio/state?q=" + long(181), "invalid request"},
		{"/studio/state?status=" + long(17), "invalid request"},
		{"/studio/state?status=weird", "invalid status"},
		{"/studio/ideas?view=weird", "invalid request"},
		{"/studio/ideas?page=0", "invalid request"},
	}
	for _, tc := range queryCases {
		r := f.get(tc.target, "")
		if r.status != 422 || r.detail(t) != tc.detail {
			t.Errorf("GET %s = %d %s; want 422 %q", tc.target, r.status, r.body, tc.detail)
		}
	}
	f.hub.assertNoCalls(t)
}

func TestSlotGenerateAndTransitions(t *testing.T) {
	f := newUnitAPI(t)
	r := f.post("/studio/slot", `{"kind":"media","day":"0","hour":22,"oldDay":7,"oldHour":18}`, "")
	if r.status != 200 {
		t.Fatalf("slot = %d %s", r.status, r.body)
	}
	assertJSONEqual(t, r.json(t), `{"ok":true}`)
	assertJSONEqual(t, f.hub.popCall(t), `{"action":"slot","kind":"media","slot":[0,22],"previous":[7,18]}`)
	if r := f.post("/studio/generate", `{"kind":"media","note":"x"}`, ""); r.status != 422 || r.detail(t) != "check note" {
		t.Fatalf("media with note = %d %s", r.status, r.body)
	}
	if r := f.post("/studio/generate", `{"kind":"project","note":""}`, ""); r.status != 422 || r.detail(t) != "check note" {
		t.Fatalf("project without note = %d %s", r.status, r.body)
	}
	if r := f.post("/studio/generate", `{"kind":"win","note":"   "}`, ""); r.status != 422 || r.detail(t) != "check note" {
		t.Fatalf("win with blank note = %d %s", r.status, r.body)
	}
	r = f.post("/studio/generate", `{"kind":"media","note":""}`, "")
	if r.status != 200 {
		t.Fatalf("media generate = %d %s", r.status, r.body)
	}
	assertJSONEqual(t, f.hub.popCall(t), `{"action":"generate","kind":"media","note":""}`)
	r = f.post("/studio/generate", `{"kind":"paper","note":""}`, "")
	if r.status != 200 {
		t.Fatalf("paper generate = %d %s", r.status, r.body)
	}
	assertJSONEqual(t, f.hub.popCall(t), `{"action":"generate","kind":"research","note":"/paper "}`)
	r = f.post("/studio/posts/1/action", `{"rev":3,"action":"reject"}`, "")
	if r.status != 200 {
		t.Fatalf("reject = %d %s", r.status, r.body)
	}
	assertJSONEqual(t, r.json(t), `{"ok":true}`)
	assertJSONEqual(t, f.hub.popCall(t), `{"id":1,"rev":3,"action":"reject"}`)
	expectError(t, f.post("/studio/posts/1/action", `{"rev":3,"action":"cancel"}`, ""), 409, "invalid transition")
	f.hub.assertNoCalls(t)
}

func TestRoutingErrorForms(t *testing.T) {
	f := newUnitAPI(t)
	expectError(t, f.get("/studio/slot", ""), 405, "Method Not Allowed")
	expectError(t, f.post("/studio/state", `{}`, ""), 405, "Method Not Allowed")
	expectError(t, f.get("/studio/unknown", ""), 404, "Not Found")
	expectError(t, f.post("/studio/action", `{}`, ""), 404, "Not Found")
	// Без авторизации неизвестный маршрут тоже 404 (зависимости не выполняются).
	expectError(t, f.get("/studio/unknown", "-"), 404, "Not Found")
}

func TestIdeasNormalizedCyrillicAndSpaces(t *testing.T) {
	f := newUnitAPI(t)
	created := mustObj(t, f.post("/studio/ideas", `{"kind":"project","note":"  Привет   Мир  "}`, "").json(t))
	if mustStr(t, created["result"]) != "created" || mustNum(t, created["id"]) != 1 {
		t.Fatalf("create = %v", created)
	}
	for _, note := range []string{"привет мир", "ПРИВЕТ   МИР", "  привет\tмир  "} {
		body, err := jsonx.Marshal(map[string]string{"kind": "project", "note": note})
		if err != nil {
			t.Fatal(err)
		}
		res := mustObj(t, f.post("/studio/ideas", string(body), "").json(t))
		if mustStr(t, res["result"]) != "existing" || mustNum(t, res["id"]) != 1 {
			t.Fatalf("note %q: %v", note, res)
		}
	}
	other := mustObj(t, f.post("/studio/ideas", `{"kind":"win","note":"Привет   Мир"}`, "").json(t))
	if mustStr(t, other["result"]) != "created" || mustNum(t, other["id"]) != 2 {
		t.Fatalf("other kind = %v", other)
	}
	inbox := mustArr(t, mustObj(t, f.get("/studio/ideas", "").json(t))["ideas"])
	if len(inbox) != 2 {
		t.Fatalf("ideas len = %d, want 2", len(inbox))
	}
	found := false
	for _, raw := range inbox {
		idea := mustObj(t, raw)
		if mustNum(t, idea["id"]) == 1 {
			found = true
			if mustStr(t, idea["note"]) != "Привет   Мир" || mustStr(t, idea["label"]) != "Проект" {
				t.Fatalf("stored idea = %v", idea)
			}
		}
	}
	if !found {
		t.Fatal("idea id 1 not found in inbox")
	}
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(f.env["IDEA_DATABASE"])+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("open ideas db: %v", err)
	}
	defer db.Close()
	rows, err := db.Query("SELECT normalized FROM ideas ORDER BY id")
	if err != nil {
		t.Fatalf("select normalized: %v", err)
	}
	defer rows.Close()
	var normalized []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			t.Fatal(err)
		}
		normalized = append(normalized, value)
	}
	want := []string{"project:привет мир", "win:привет мир"}
	if !reflect.DeepEqual(normalized, want) {
		t.Fatalf("normalized = %v, want %v", normalized, want)
	}
}

func TestHubErrorMapping(t *testing.T) {
	stateOnly := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}
	}
	actionHub := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/state":
				_, _ = io.WriteString(w, unitHubData)
			case "/action":
				w.WriteHeader(status)
				_, _ = io.WriteString(w, body)
			default:
				http.NotFound(w, r)
			}
		}
	}
	cases := []struct {
		name      string
		hub       http.HandlerFunc
		overrides map[string]string
		target    string
		body      string
		status    int
		detail    string
	}{
		{"state 400", stateOnly(400, ""), nil, "/studio/state", "", 409, "refresh and check the current state"},
		{"state 409", stateOnly(409, ""), nil, "/studio/state", "", 409, "refresh and check the current state"},
		{"state 404", stateOnly(404, ""), nil, "/studio/state", "", 502, "studio hub unavailable"},
		{"state 500", stateOnly(500, "boom"), nil, "/studio/state", "", 502, "studio hub unavailable"},
		{"state 302", stateOnly(302, unitHubData), nil, "/studio/state", "", 502, "studio hub unavailable"},
		{"state non-json", stateOnly(200, "oops"), nil, "/studio/state", "", 502, "studio hub unavailable"},
		{"state trailing data", stateOnly(200, `{"posts":[]} tail`), nil, "/studio/state", "", 502, "studio hub unavailable"},
		{"state list", stateOnly(200, `[]`), nil, "/studio/state", "", 502, "invalid response"},
		{"state error object", stateOnly(200, `{"error":"boom"}`), nil, "/studio/state", "", 502, "invalid response"},
		{"no hub url", stateOnly(200, "{}"), map[string]string{"STUDIO_INTERNAL_URL": ""}, "/studio/state", "", 503, "studio hub is not configured"},
		{"short token", stateOnly(200, "{}"), map[string]string{"STUDIO_SERVICE_TOKEN": "short"}, "/studio/state", "", 503, "studio hub is not configured"},
		{"action ok false", actionHub(200, `{"ok":false}`), nil, "/studio/posts/1/action", `{"rev":3,"action":"reject"}`, 502, "studio did not confirm"},
		{"action ok 1", actionHub(200, `{"ok":1}`), nil, "/studio/posts/1/action", `{"rev":3,"action":"reject"}`, 502, "studio did not confirm"},
		{"action 400", actionHub(400, ""), nil, "/studio/posts/1/action", `{"rev":3,"action":"reject"}`, 409, "refresh and check the current state"},
		{"action 404", actionHub(404, ""), nil, "/studio/posts/1/action", `{"rev":3,"action":"reject"}`, 502, "studio hub unavailable"},
		{"action 307", actionHub(307, `{"ok":true}`), nil, "/studio/posts/1/action", `{"rev":3,"action":"reject"}`, 502, "studio hub unavailable"},
		{"action non-json", actionHub(200, "oops"), nil, "/studio/posts/1/action", `{"rev":3,"action":"reject"}`, 502, "studio hub unavailable"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newRawAPI(t, tc.hub, tc.overrides)
			var r *apiResponse
			if tc.body == "" {
				r = f.get(tc.target, "")
			} else {
				r = f.post(tc.target, tc.body, "")
			}
			if r.status != tc.status || r.detail(t) != tc.detail {
				t.Fatalf("got %d %s; want %d %q", r.status, r.body, tc.status, tc.detail)
			}
		})
	}
}

func TestInternalErrorLogsCause(t *testing.T) {
	hub := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"posts":"broken"}`)
	})
	f := newRawAPI(t, hub, nil)
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(old)
	r := f.get("/studio/state", "")
	if r.status != 500 || r.body != "Internal Server Error\n" {
		t.Fatalf("internal error response = %d %q", r.status, r.body)
	}
	logged := buf.String()
	if !strings.Contains(logged, "posts") {
		t.Fatalf("internal error cause not logged to stderr: %q", logged)
	}
	for _, leak := range []string{testWidgetToken, testStudioToken, "broken"} {
		if strings.Contains(logged, leak) {
			t.Fatalf("internal error log leaks %q: %q", leak, logged)
		}
	}
}

// --- Интеграционные тесты: настоящий hub.New на httptest ---

const realHubFirstJSON = `{"title":"Synthetic","tg":"text","x":"short","li":"long"}`

const realHubPassword = "test-only-password-1234"

type realHubFixture struct {
	t      *testing.T
	dir    string
	hubEnv map[string]string
	hub    *hub.App
	server *httptest.Server
	api    *apiFixture
}

func newRealHub(t *testing.T, wrap func(http.Handler) http.Handler) *realHubFixture {
	t.Helper()
	dir := t.TempDir()
	hubEnv := map[string]string{
		"DATA":                 dir,
		"LIVE":                 "1",
		"HUB_PASSWORD":         realHubPassword,
		"STUDIO_SERVICE_TOKEN": testStudioToken,
		"HERMES_URL":           "https://model.invalid",
		"HERMES_KEY":           "dummy",
		"IMMICH_KEY":           "dummy",
		"TG_BOT":               "dummy",
		"TG_CHANNEL":           "dummy",
	}
	web := fstest.MapFS{
		"first.json":     &fstest.MapFile{Data: []byte(realHubFirstJSON)},
		"brief.md":       &fstest.MapFile{Data: []byte("# Бриф\n")},
		"web/index.html": &fstest.MapFile{Data: []byte("<!doctype html><title>Studio</title>")},
	}
	app, err := hub.New(hub.Config{
		DataDir: dir,
		Web:     web,
		Env:     func(key string) string { return hubEnv[key] },
	})
	if err != nil {
		t.Fatalf("hub.New: %v", err)
	}
	t.Cleanup(func() {
		if err := app.Close(); err != nil {
			t.Errorf("hub.Close: %v", err)
		}
	})
	seedRealHub(t, dir)
	handler := app.Handler()
	if wrap != nil {
		handler = wrap(handler)
	}
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	env := map[string]string{
		"STUDIO_INTERNAL_URL":  srv.URL,
		"STUDIO_SERVICE_TOKEN": testStudioToken,
		"HOMEAPP_WIDGET_TOKEN": testWidgetToken,
		"HOMEAPP_OWNER_WRITES": "1",
		"IDEA_DATABASE":        filepath.Join(t.TempDir(), "ideas.sqlite"),
	}
	apiHandler, err := NewAPI(Config{Env: func(key string) string { return env[key] }})
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	apiSrv := httptest.NewServer(apiHandler)
	t.Cleanup(apiSrv.Close)
	return &realHubFixture{
		t: t, dir: dir, hubEnv: hubEnv, hub: app, server: srv,
		api: &apiFixture{t: t, env: env, server: apiSrv},
	}
}

// seedRealHub повторяет наполнение изолята из test_hub_copy.py::isolated_studio.
func seedRealHub(t *testing.T, dir string) {
	t.Helper()
	dsn := "file:" + filepath.ToSlash(filepath.Join(dir, "hub.sqlite")) + "?_pragma=busy_timeout(10000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("open hub sqlite: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(`insert into posts(kind,state,rev,data,targets) values('media','review',1,?,'{}')`,
		`{"title":"Photo","ig":"caption","files":["a.jpg","b.jpg"]}`); err != nil {
		t.Fatalf("seed media post: %v", err)
	}
	if _, err := db.Exec(`insert into posts(kind,state,rev,data,targets) values('research','review',1,?,'{}')`,
		realHubFirstJSON); err != nil {
		t.Fatalf("seed research post: %v", err)
	}
	if _, err := db.Exec(`update posts set state='scheduled', due=4102444800, targets=? where id=3`,
		`{"tg":"pending"}`); err != nil {
		t.Fatalf("seed scheduled post: %v", err)
	}
	if _, err := db.Exec(`insert into jobs(kind,note,status) values('research','/win private','failed')`); err != nil {
		t.Fatalf("seed job: %v", err)
	}
	rows, err := db.Query("select id from posts order by id")
	if err != nil {
		t.Fatalf("seed post ids: %v", err)
	}
	var postIDs []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		postIDs = append(postIDs, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if !reflect.DeepEqual(postIDs, []int64{1, 2, 3}) {
		t.Fatalf("seeded post ids = %v, want [1 2 3]", postIDs)
	}
	var jobID int64
	if err := db.QueryRow("select id from jobs order by id limit 1").Scan(&jobID); err != nil || jobID != 1 {
		t.Fatalf("seeded job id = %d (%v), want 1", jobID, err)
	}
}

func serviceHeaders() map[string]string {
	return map[string]string{
		"Authorization": "Bearer " + testStudioToken,
		"X-Home":        "1",
		"Content-Type":  "application/json",
	}
}

func sessionHeaders(cookie string) map[string]string {
	return map[string]string{
		"Cookie":       "hub=" + cookie,
		"X-Home":       "1",
		"Content-Type": "application/json",
	}
}

func (h *realHubFixture) request(method, target, body string, headers map[string]string) *apiResponse {
	h.t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, h.server.URL+target, reader)
	if err != nil {
		h.t.Fatalf("new hub request: %v", err)
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := h.server.Client().Do(req)
	if err != nil {
		h.t.Fatalf("%s %s: %v", method, target, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		h.t.Fatalf("read %s %s: %v", method, target, err)
	}
	return &apiResponse{status: resp.StatusCode, body: string(data), header: resp.Header}
}

func (h *realHubFixture) hubState(t *testing.T) map[string]any {
	t.Helper()
	r := h.request(http.MethodGet, "/state", "", map[string]string{"Authorization": "Bearer " + testStudioToken})
	if r.status != 200 {
		t.Fatalf("hub GET /state = %d %s", r.status, r.body)
	}
	return mustObj(t, r.json(t))
}

func (h *realHubFixture) post(t *testing.T, id int64) map[string]any {
	t.Helper()
	for _, raw := range mustArr(t, h.hubState(t)["posts"]) {
		post := mustObj(t, raw)
		if mustNum(t, post["id"]) == id {
			return post
		}
	}
	t.Fatalf("hub post %d not found", id)
	return nil
}

func (h *realHubFixture) loginCookie(t *testing.T) string {
	t.Helper()
	r := h.request(http.MethodPost, "/login", `{"password":"`+realHubPassword+`"}`, map[string]string{
		"X-Home":       "1",
		"Content-Type": "application/json",
	})
	if r.status != 200 {
		t.Fatalf("hub POST /login = %d %s", r.status, r.body)
	}
	for _, cookie := range (&http.Response{Header: r.header}).Cookies() {
		if cookie.Name == "hub" && cookie.Value != "" {
			return cookie.Value
		}
	}
	t.Fatalf("hub /login: нет куки hub в %v", r.header)
	return ""
}

func (h *realHubFixture) study(body string) *apiResponse {
	h.t.Helper()
	return h.request(http.MethodPost, "/study", body, serviceHeaders())
}

func hubSupportsAction(t *testing.T, h *realHubFixture) bool {
	t.Helper()
	// Валидный для service_allowed action с заведомо устаревшим previous:
	// реализованный /action отвечает 409, отсутствующий маршрут — 404.
	r := h.request(http.MethodPost, "/action",
		`{"action":"slot","kind":"research","slot":[1,10],"previous":[9,9]}`, serviceHeaders())
	return r.status != http.StatusNotFound && r.status != http.StatusMethodNotAllowed
}

func hubSupportsStudy(t *testing.T, h *realHubFixture) bool {
	t.Helper()
	r := h.study(`{"op":"catalog"}`)
	return r.status != http.StatusNotFound && r.status != http.StatusMethodNotAllowed
}

func (f *apiFixture) supportsLearning(t *testing.T) bool {
	t.Helper()
	r := f.get("/studio/courses", "")
	return r.status != http.StatusNotFound
}

const (
	skipHubAction   = "hub /action отсутствует в базе ветки (Task 9 трека hub не влит) — тест включится после слияния"
	skipHubStudy    = "hub /study отсутствует в базе ветки (Task 10 трека hub не влит) — тест включится после слияния"
	skipHubLearning = "GET /studio/courses вернул 404 — learning-маршруты отсутствуют"
)

func TestRealHubEditsTransitionsAndQueue(t *testing.T) {
	h := newRealHub(t, nil)
	if !hubSupportsAction(t, h) {
		t.Skip(skipHubAction)
	}
	state := h.hubState(t)
	if !mustBool(t, state["live"]) {
		t.Fatalf("hub state live = %v", state["live"])
	}
	if !mustBool(t, mustObj(t, state["configured"])["tg"]) {
		t.Fatalf("hub state configured = %v", state["configured"])
	}
	send := func(path, payload string, expected int) *apiResponse {
		t.Helper()
		r := h.api.post("/studio/"+path, payload, "")
		if r.status != expected {
			t.Fatalf("POST /studio/%s = %d, want %d: %s", path, r.status, expected, r.body)
		}
		return r
	}
	send("posts/1/save", `{"channel":"tg","text":"  Edited  ","rev":1}`, 200)
	send("posts/1/save", `{"channel":"tg","text":"Stale","rev":1}`, 409)
	p1 := h.post(t, 1)
	if mustNum(t, p1["rev"]) != 2 {
		t.Fatalf("post 1 rev = %v, want 2", p1["rev"])
	}
	assertJSONEqual(t, p1["data"], `{"title":"Synthetic","tg":"Edited","x":"short","li":"long"}`)
	send("posts/1/action", `{"action":"reject","rev":2}`, 200)
	if got := mustStr(t, h.post(t, 1)["state"]); got != "rejected" {
		t.Fatalf("post 1 state = %q, want rejected", got)
	}
	send("posts/1/action", `{"action":"restore","rev":3}`, 200)
	p1 = h.post(t, 1)
	if mustStr(t, p1["state"]) != "review" || mustNum(t, p1["rev"]) != 4 {
		t.Fatalf("post 1 after restore = state %v rev %v", p1["state"], p1["rev"])
	}
	send("posts/2/save", `{"channel":"ig","text":"Updated","rev":1}`, 200)
	assertJSONEqual(t, h.post(t, 2)["data"], `{"title":"Photo","ig":"Updated","files":["a.jpg","b.jpg"]}`)
	send("posts/3/action", `{"action":"cancel","rev":1}`, 200)
	if rev := mustNum(t, h.post(t, 3)["rev"]); rev != 2 {
		t.Fatalf("post 3 rev = %d, want 2", rev)
	}

	send("posts/1/action", `{"action":"approve","rev":4}`, 422)
	p1 = h.post(t, 1)
	approve, err := jsonx.Marshal(map[string]any{
		"id": 1, "action": "approve", "rev": 4, "targets": []string{"tg"}, "copy": p1["data"],
	})
	if err != nil {
		t.Fatal(err)
	}
	send("action", string(approve), 404)
	send("posts/1/save", `{"channel":"tg","text":"Edited","rev":4,"targets":["tg"]}`, 422)
	if rev := mustNum(t, h.post(t, 1)["rev"]); rev != 4 {
		t.Fatalf("post 1 rev after rejects = %d, want 4", rev)
	}
	send("generate", `{"kind":"project","note":"draft only"}`, 200)
	send("retry", `{"id":1}`, 200)
	send("retry", `{"id":2}`, 409)
	state = h.hubState(t)
	queued := []string{}
	for _, raw := range mustArr(t, state["jobs"]) {
		job := mustObj(t, raw)
		if mustStr(t, job["status"]) == "queued" {
			queued = append(queued, mustStr(t, job["kind"])+" "+mustStr(t, job["note"]))
		}
	}
	want := []string{"research /win private", "research /project draft only"}
	if !reflect.DeepEqual(queued, want) {
		t.Fatalf("queued jobs = %v, want %v", queued, want)
	}
	for _, raw := range mustArr(t, state["posts"]) {
		post := mustObj(t, raw)
		if mustStr(t, post["state"]) != "review" {
			t.Fatalf("post %v state = %v, want review", post["id"], post["state"])
		}
		if targets := mustObj(t, post["targets"]); len(targets) != 0 {
			t.Fatalf("post %v targets = %v, want {}", post["id"], targets)
		}
		if post["due"] != nil {
			t.Fatalf("post %v due = %v, want null", post["id"], post["due"])
		}
	}
	result := h.api.get("/studio/state", "")
	if result.status != 200 {
		t.Fatalf("GET /studio/state = %d %s", result.status, result.body)
	}
	if strings.Contains(result.body, "private") {
		t.Fatalf("state leaks private notes: %s", result.body)
	}
}

func TestRealHubRechecksRevisionUnderLock(t *testing.T) {
	var armed atomic.Bool
	var once sync.Once
	h := newRealHub(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if armed.Load() && r.Method == http.MethodPost && r.URL.Path == "/action" {
				first := false
				once.Do(func() { first = true })
				if first {
					body, err := io.ReadAll(r.Body)
					if err != nil {
						http.Error(w, "read body", http.StatusInternalServerError)
						return
					}
					_ = r.Body.Close()
					// Другой редактор успевает сохранить между GET и POST адаптера.
					competing := httptest.NewRequest(http.MethodPost, "/action",
						strings.NewReader(`{"action":"save","id":1,"rev":1,"copy":{"tg":"Other editor","x":"short","li":"long"}}`))
					competing.Header.Set("Authorization", "Bearer "+testStudioToken)
					competing.Header.Set("X-Home", "1")
					competing.Header.Set("Content-Type", "application/json")
					rec := httptest.NewRecorder()
					next.ServeHTTP(rec, competing)
					if rec.Code != http.StatusOK {
						http.Error(w, "competing edit: "+rec.Body.String(), http.StatusInternalServerError)
						return
					}
					r.Body = io.NopCloser(bytes.NewReader(body))
				}
			}
			next.ServeHTTP(w, r)
		})
	})
	if !hubSupportsAction(t, h) {
		t.Skip(skipHubAction)
	}
	armed.Store(true)
	reply := h.api.post("/studio/posts/1/save", `{"rev":1,"channel":"tg","text":"Stale"}`, "")
	if reply.status != 409 {
		t.Fatalf("save after competing edit = %d %s, want 409", reply.status, reply.body)
	}
	latest := h.post(t, 1)
	if mustNum(t, latest["rev"]) != 2 {
		t.Fatalf("latest rev = %v, want 2", latest["rev"])
	}
	if got := mustStr(t, mustObj(t, latest["data"])["tg"]); got != "Other editor" {
		t.Fatalf("latest tg = %q, want Other editor", got)
	}
}

func TestRealHubStudyReadOnly(t *testing.T) {
	h := newRealHub(t, nil)
	if !hubSupportsStudy(t, h) {
		t.Skip(skipHubStudy)
	}
	if !h.api.supportsLearning(t) {
		t.Skip(skipHubLearning)
	}
	if r := h.api.get("/studio/courses", "-"); r.status != 401 {
		t.Fatalf("guest GET /studio/courses = %d %s", r.status, r.body)
	}
	if courses := mustArr(t, mustObj(t, h.api.get("/studio/courses", "").json(t))["courses"]); len(courses) != 0 {
		t.Fatalf("initial courses = %v, want []", courses)
	}
	cookie := h.loginCookie(t)
	demo := h.request(http.MethodPost, "/study", `{"op":"demo"}`, sessionHeaders(cookie))
	if demo.status != 200 {
		t.Fatalf("hub demo = %d %s", demo.status, demo.body)
	}
	cid := mustNum(t, mustObj(t, demo.json(t))["id"])
	for index := 0; index < 4; index++ {
		answer := fmt.Sprintf(`{"op":"answer","id":%d,"idx":0,"index":%d,"turn":0,"answer":0}`, cid, index)
		if r := h.study(answer); r.status != 200 {
			t.Fatalf("hub answer %d = %d %s", index, r.status, r.body)
		}
	}
	before := h.study(`{"op":"catalog"}`)
	if before.status != 200 {
		t.Fatalf("hub catalog = %d %s", before.status, before.body)
	}
	book := mustObj(t, h.api.get("/studio/courses", "").json(t))
	courses := mustArr(t, book["courses"])
	if len(courses) == 0 {
		t.Fatal("courses is empty after demo")
	}
	firstCourse := mustObj(t, courses[0])
	lessons := mustArr(t, firstCourse["lessons"])
	if attempts := mustNum(t, mustObj(t, lessons[0])["attempts"]); attempts != 1 {
		t.Fatalf("lesson attempts = %d, want 1", attempts)
	}
	history := mustArr(t, book["history"])
	if total := mustNum(t, mustObj(t, history[0])["total"]); total != 4 {
		t.Fatalf("history[0].total = %d, want 4", total)
	}
	path := fmt.Sprintf("/studio/courses/%d/lessons/0", cid)
	if r := h.api.get(path, "-"); r.status != 401 {
		t.Fatalf("guest GET %s = %d %s", path, r.status, r.body)
	}
	lessonResp := h.api.get(path, "")
	if lessonResp.status != 200 {
		t.Fatalf("GET %s = %d %s", path, lessonResp.status, lessonResp.body)
	}
	lesson := mustObj(t, lessonResp.json(t))
	if len(lesson) != 1 {
		t.Fatalf("lesson keys = %v, want только sections", lesson)
	}
	labels := []string{}
	for _, raw := range mustArr(t, lesson["sections"]) {
		section := mustObj(t, raw)
		if len(section) != 2 {
			t.Fatalf("section keys = %v, want label/text", section)
		}
		labels = append(labels, mustStr(t, section["label"]))
	}
	wantLabels := []string{"Теория", "Пример", "Задание", "Решение", "По шагам", "Термины", "Что прочитать"}
	if !reflect.DeepEqual(labels, wantLabels) {
		t.Fatalf("section labels = %v, want %v", labels, wantLabels)
	}
	after := h.study(`{"op":"catalog"}`)
	if after.status != 200 || !reflect.DeepEqual(after.json(t), before.json(t)) {
		t.Fatalf("catalog changed after read-only projections: %d %s", after.status, after.body)
	}
}

func TestAttempt(t *testing.T) {
	h := newRealHub(t, nil)
	if !hubSupportsStudy(t, h) {
		t.Skip(skipHubStudy)
	}
	if !h.api.supportsLearning(t) {
		t.Skip(skipHubLearning)
	}
	cookie := h.loginCookie(t)
	demo := h.request(http.MethodPost, "/study", `{"op":"demo"}`, sessionHeaders(cookie))
	if demo.status != 200 {
		t.Fatalf("hub demo = %d %s", demo.status, demo.body)
	}
	cid := mustNum(t, mustObj(t, demo.json(t))["id"])
	path := fmt.Sprintf("/studio/courses/%d/lessons/0/", cid)
	var last *apiResponse
	for index := 0; index < 4; index++ {
		q := h.api.get(path+"quiz", "")
		if q.status != 200 {
			t.Fatalf("quiz %d = %d %s", index, q.status, q.body)
		}
		quiz := mustObj(t, q.json(t))
		if mustNum(t, quiz["index"]) != int64(index) {
			t.Fatalf("quiz index = %v, want %d", quiz["index"], index)
		}
		if _, has := quiz["correct"]; has {
			t.Fatalf("quiz leaks correct answer: %v", quiz)
		}
		body := fmt.Sprintf(`{"turn":%d,"index":%d,"answer":0}`, mustNum(t, quiz["turn"]), index)
		res := h.api.post(path+"answer", body, "")
		if res.status != 200 {
			t.Fatalf("answer %d = %d %s", index, res.status, res.body)
		}
		if _, has := mustObj(t, res.json(t))["why"]; !has {
			t.Fatalf("answer %d has no why: %s", index, res.body)
		}
		dup := h.api.post(path+"answer", body, "")
		if dup.status != 409 {
			t.Fatalf("duplicate answer %d = %d %s", index, dup.status, dup.body)
		}
		last = res
	}
	if mustObj(t, last.json(t))["score"] == nil {
		t.Fatalf("final answer has no score: %s", last.body)
	}
	turn := mustNum(t, mustObj(t, h.api.get(path+"quiz", "").json(t))["turn"])
	if turn != 1 {
		t.Fatalf("quiz turn after round = %d, want 1", turn)
	}
}

func TestSlot(t *testing.T) {
	h := newRealHub(t, nil)
	if !hubSupportsAction(t, h) {
		t.Skip(skipHubAction)
	}
	state := h.hubState(t)
	media := mustArr(t, state["media"])
	body := fmt.Sprintf(`{"kind":"media","day":"0","hour":22,"oldDay":%d,"oldHour":%d}`,
		mustNum(t, media[0]), mustNum(t, media[1]))
	if r := h.api.post("/studio/slot", body, ""); r.status != 200 {
		t.Fatalf("slot = %d %s", r.status, r.body)
	}
	if r := h.api.post("/studio/slot", body, ""); r.status != 409 {
		t.Fatalf("repeat slot = %d %s", r.status, r.body)
	}
	after := h.hubState(t)
	if !reflect.DeepEqual(after["media"], []any{json.Number("0"), json.Number("22")}) {
		t.Fatalf("media slot = %v, want [0 22]", after["media"])
	}
	if !reflect.DeepEqual(after["links"], state["links"]) {
		t.Fatalf("links changed: %v -> %v", state["links"], after["links"])
	}
	bad := fmt.Sprintf(`{"kind":"media","day":"0","hour":24,"oldDay":%d,"oldHour":%d}`,
		mustNum(t, media[0]), mustNum(t, media[1]))
	if r := h.api.post("/studio/slot", bad, ""); r.status != 422 {
		t.Fatalf("slot hour 24 = %d %s", r.status, r.body)
	}
}
