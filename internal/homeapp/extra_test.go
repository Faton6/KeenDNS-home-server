package homeapp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Faton6/home-lab/internal/jsonx"
)

// --- Общие вспомогательные средства Task 15 ---

func decodeAnyJSON(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, errors.New("trailing data")
	}
	return v, nil
}

func silenceLog(t *testing.T) {
	t.Helper()
	old := log.Writer()
	log.SetOutput(io.Discard)
	t.Cleanup(func() { log.SetOutput(old) })
}

func roundTripJSON(t *testing.T, v any) map[string]any {
	t.Helper()
	data, err := jsonx.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return mustObj(t, decodeTestJSON(t, data))
}

func stateFromJSON(t *testing.T, raw string) map[string]any {
	t.Helper()
	return mustObj(t, decodeTestJSON(t, []byte(raw)))
}

// studyHub — фейковый hub POST /study: отвечает по op из replies и пишет вызовы.
type studyReply struct {
	status int
	raw    string
	value  any
}

type studyHub struct {
	mu      sync.Mutex
	replies map[string]studyReply
	calls   []any
}

func newStudyHub(t *testing.T) *studyHub {
	t.Helper()
	return &studyHub{replies: map[string]studyReply{}}
}

func (h *studyHub) set(op string, value any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.replies[op] = studyReply{status: http.StatusOK, value: value}
}

func (h *studyHub) setRaw(op string, status int, raw string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.replies[op] = studyReply{status: status, raw: raw}
}

func (h *studyHub) fixture(t *testing.T) *apiFixture {
	t.Helper()
	return newRawAPI(t, http.HandlerFunc(h.serve), nil)
}

func (h *studyHub) serve(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+testStudioToken {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPost || r.URL.Path != "/study" {
		http.NotFound(w, r)
		return
	}
	if r.Header.Get("X-Home") != "1" || r.Header.Get("Content-Type") != "application/json" {
		http.Error(w, "bad headers", http.StatusBadRequest)
		return
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "read body", http.StatusBadRequest)
		return
	}
	decoded, err := decodeAnyJSON(raw)
	if err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	call, ok := decoded.(map[string]any)
	if !ok {
		http.Error(w, "not object", http.StatusBadRequest)
		return
	}
	op, _ := call["op"].(string)
	h.mu.Lock()
	h.calls = append(h.calls, decoded)
	reply, has := h.replies[op]
	h.mu.Unlock()
	if !has {
		http.Error(w, "no stub for op", http.StatusInternalServerError)
		return
	}
	status := reply.status
	if status == 0 {
		status = http.StatusOK
	}
	body := reply.raw
	if body == "" && reply.raw == "" && reply.value != nil {
		encoded, err := jsonx.Marshal(reply.value)
		if err != nil {
			http.Error(w, "marshal", http.StatusInternalServerError)
			return
		}
		body = string(encoded)
	}
	if body == "" && reply.value == nil && reply.raw == "" {
		body = "null"
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func (h *studyHub) recorded() []any {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]any(nil), h.calls...)
}

func (h *studyHub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.calls)
}

// calendarHub — фейковый hub GET /state для календарной ленты.
type calendarHub struct {
	mu      sync.Mutex
	state   string
	status  int
	methods []string
	headers []http.Header
}

func newCalendarHub(state string) *calendarHub {
	return &calendarHub{state: state}
}

func (h *calendarHub) serve(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	h.methods = append(h.methods, r.Method+" "+r.URL.Path)
	h.headers = append(h.headers, r.Header.Clone())
	h.mu.Unlock()
	if r.Method != http.MethodGet || r.URL.Path != "/state" {
		http.NotFound(w, r)
		return
	}
	status := h.status
	if status == 0 {
		status = http.StatusOK
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, h.state)
}

func (h *calendarHub) calls() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.methods)
}

func (h *calendarHub) request(t *testing.T, index int) (string, http.Header) {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if index >= len(h.methods) {
		t.Fatalf("hub вызов %d отсутствует; всего %d", index, len(h.methods))
	}
	return h.methods[index], h.headers[index]
}

// catalogFake — фейковый home-catalog на unix-сокете.
type catalogFake struct {
	mu           sync.Mutex
	methods      []string
	paths        []string
	hosts        []string
	contentTypes []string
	bodies       []any
	reply        func(path string, body any) (int, string)
}

func (c *catalogFake) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	decoded, err := decodeAnyJSON(raw)
	var body any
	if err == nil {
		body = decoded
	}
	c.mu.Lock()
	c.methods = append(c.methods, r.Method)
	c.paths = append(c.paths, r.URL.Path)
	c.hosts = append(c.hosts, r.Host)
	c.contentTypes = append(c.contentTypes, r.Header.Get("Content-Type"))
	c.bodies = append(c.bodies, body)
	reply := c.reply
	c.mu.Unlock()
	status, responseBody := http.StatusOK, `{"ok":true}`
	if reply != nil {
		status, responseBody = reply(strings.TrimPrefix(r.URL.Path, "/"), body)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, responseBody)
}

func (c *catalogFake) setReply(fn func(path string, body any) (int, string)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reply = fn
}

func (c *catalogFake) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.paths)
}

func (c *catalogFake) snapshot() (methods, paths, hosts, contentTypes []string, bodies []any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.methods...),
		append([]string(nil), c.paths...),
		append([]string(nil), c.hosts...),
		append([]string(nil), c.contentTypes...),
		append([]any(nil), c.bodies...)
}

func startUnixServer(t *testing.T, handler http.Handler) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "api.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	srv := &http.Server{Handler: handler}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return sock
}

func newSocketAPI(t *testing.T, env map[string]string, socket string) *apiFixture {
	t.Helper()
	handler, err := NewAPI(Config{
		Env:        func(key string) string { return env[key] },
		UnixSocket: socket,
	})
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return &apiFixture{t: t, env: env, server: srv}
}

func catalogEnv() map[string]string {
	return map[string]string{
		"HOMEAPP_WIDGET_TOKEN": testWidgetToken,
		"STUDIO_SERVICE_TOKEN": testStudioToken,
		"HOMEAPP_OWNER_WRITES": "1",
	}
}

// --- Порт homeapp/tests/test_learning.py (4 теста) ---

func studyRowsFixture() []any {
	rows := make([]any, 0, 6)
	for i := 1; i <= 6; i++ {
		archived := 0
		if i == 1 {
			archived = 1
		}
		rows = append(rows, map[string]any{
			"id": i, "title": fmt.Sprintf("Курс %d", i), "done": 0, "total": 2,
			"status": "ready", "archived": archived, "brief": "private", "error": "private",
			"lessons": []any{map[string]any{
				"idx": 0, "title": "Урок", "ready": true, "passed": false,
				"terms": []any{"private"}, "attempts": 1, "review": true,
				"answered": 2, "due": "2026-12-23",
			}},
		})
	}
	return rows
}

func studyHistoryFixture() []any {
	history := make([]any, 0, 25)
	for i := 0; i < 25; i++ {
		history = append(history, map[string]any{
			"day": "2026-12-23", "score": 2, "total": 4, "cid": 1, "idx": 0,
			"answers": "private",
		})
	}
	return history
}

func studyReadFixture() map[string]any {
	return map[string]any{
		"theory": "Материал", "example": "Пример", "practice": "Задание", "solution": "Решение",
		"quiz":     []any{"private"},
		"answers":  []any{"private"},
		"terms":    []any{[]any{"A", "B", "C"}},
		"walk":     []any{[]any{"1", "2", "3", "4"}},
		"readings": []any{[]any{"Издание", "Статья", "Глава", "Вопрос", "https://private"}},
		"record":   map[string]any{"picks": "private"},
	}
}

func TestCoursesCatalogIsBounded(t *testing.T) {
	h := newStudyHub(t)
	h.set("catalog", map[string]any{
		"courses": studyRowsFixture(), "history": studyHistoryFixture(), "sync": "private",
	})
	f := h.fixture(t)

	r := f.get("/studio/courses?op=create", "")
	if r.status != 200 {
		t.Fatalf("GET /studio/courses = %d %s", r.status, r.body)
	}
	if strings.Contains(r.body, "private") {
		t.Fatalf("ответ содержит приватные данные: %s", r.body)
	}
	catalog := mustObj(t, r.json(t))
	if !mustBool(t, catalog["writes"]) {
		t.Fatalf("writes = %v, want true", catalog["writes"])
	}
	if got := mustNum(t, catalog["pages"]); got != 2 {
		t.Fatalf("pages = %d, want 2", got)
	}
	history := mustArr(t, catalog["history"])
	if len(history) != 20 {
		t.Fatalf("len(history) = %d, want 20", len(history))
	}
	if got := mustStr(t, mustObj(t, history[0])["course"]); got != "Курс 1" {
		t.Fatalf("history[0].course = %q, want Курс 1", got)
	}
	if got := mustStr(t, mustObj(t, history[0])["lesson"]); got != "Урок" {
		t.Fatalf("history[0].lesson = %q, want Урок", got)
	}
	historyKeys := map[string]bool{"day": true, "score": true, "total": true, "course": true, "lesson": true}
	for _, raw := range history {
		entry := mustObj(t, raw)
		for key := range entry {
			if !historyKeys[key] {
				t.Fatalf("лишний ключ history: %q (%v)", key, entry)
			}
		}
	}
	courses := mustArr(t, catalog["courses"])
	ids := make([]int64, 0, len(courses))
	courseKeys := map[string]bool{"id": true, "title": true, "archived": true, "done": true, "total": true, "status": true, "lessons": true}
	unitKeys := map[string]bool{"idx": true, "title": true, "ready": true, "passed": true, "attempts": true, "answered": true, "review": true, "due": true}
	for _, raw := range courses {
		course := mustObj(t, raw)
		for key := range course {
			if !courseKeys[key] {
				t.Fatalf("лишний ключ course: %q (%v)", key, course)
			}
		}
		ids = append(ids, mustNum(t, course["id"]))
		for _, rawLesson := range mustArr(t, course["lessons"]) {
			unit := mustObj(t, rawLesson)
			for key := range unit {
				if !unitKeys[key] {
					t.Fatalf("лишний ключ unit: %q (%v)", key, unit)
				}
			}
		}
	}
	if !reflect.DeepEqual(ids, []int64{2, 3, 4, 5}) {
		t.Fatalf("ids первой страницы = %v, want [2 3 4 5]", ids)
	}
	firstUnit := mustObj(t, mustArr(t, mustObj(t, courses[0])["lessons"])[0])
	if mustNum(t, firstUnit["attempts"]) != 1 || mustStr(t, firstUnit["due"]) != "2026-12-23" ||
		mustNum(t, firstUnit["answered"]) != 2 || !mustBool(t, firstUnit["review"]) {
		t.Fatalf("unit = %v", firstUnit)
	}

	if calls := h.recorded(); len(calls) != 1 {
		t.Fatalf("hub calls = %d, want 1", len(calls))
	}
	assertJSONEqual(t, h.recorded()[0], `{"op":"catalog"}`)

	tail := mustObj(t, f.get("/studio/courses?page=2", "").json(t))
	tailCourses := mustArr(t, tail["courses"])
	tailIDs := []int64{}
	for _, raw := range tailCourses {
		tailIDs = append(tailIDs, mustNum(t, mustObj(t, raw)["id"]))
	}
	if !reflect.DeepEqual(tailIDs, []int64{6, 1}) {
		t.Fatalf("ids второй страницы = %v, want [6 1]", tailIDs)
	}
	if !mustBool(t, mustObj(t, tailCourses[1])["archived"]) {
		t.Fatalf("архивный курс второй страницы = %v", tailCourses[1])
	}
	if history := mustArr(t, tail["history"]); len(history) != 0 {
		t.Fatalf("history второй страницы = %v, want []", history)
	}
	if calls := h.recorded(); len(calls) != 2 {
		t.Fatalf("hub calls = %d, want 2", len(calls))
	}
	for _, call := range h.recorded() {
		assertJSONEqual(t, call, `{"op":"catalog"}`)
	}

	h.set("catalog", map[string]any{"courses": []any{}, "history": []any{}})
	empty := mustObj(t, f.get("/studio/courses", "").json(t))
	if courses := mustArr(t, empty["courses"]); len(courses) != 0 {
		t.Fatalf("courses пустого каталога = %v, want []", courses)
	}
	if pages := mustNum(t, empty["pages"]); pages != 0 {
		t.Fatalf("pages пустого каталога = %d, want 0", pages)
	}
}

func TestLessonOmitsAnswersAndDoesNotChangeProgress(t *testing.T) {
	h := newStudyHub(t)
	h.set("read", studyReadFixture())
	f := h.fixture(t)
	r := f.get("/studio/courses/4/lessons/0?op=answer", "")
	if r.status != 200 {
		t.Fatalf("GET lesson = %d %s", r.status, r.body)
	}
	if strings.Contains(r.body, "private") {
		t.Fatalf("урок содержит приватные данные: %s", r.body)
	}
	sections := mustArr(t, mustObj(t, r.json(t))["sections"])
	wantLabels := []string{"Теория", "Пример", "Задание", "Решение", "По шагам", "Термины", "Что прочитать"}
	wantTexts := []string{
		"Материал", "Пример", "Задание", "Решение",
		"1\n2\n3\n4", "A\nB\nC", "Издание\nСтатья\nГлава\nВопрос",
	}
	if len(sections) != len(wantLabels) {
		t.Fatalf("sections = %d, want %d", len(sections), len(wantLabels))
	}
	for i, raw := range sections {
		section := mustObj(t, raw)
		if len(section) != 2 {
			t.Fatalf("section keys = %v, want label/text", section)
		}
		if mustStr(t, section["label"]) != wantLabels[i] || mustStr(t, section["text"]) != wantTexts[i] {
			t.Fatalf("section %d = %v; want %q/%q", i, section, wantLabels[i], wantTexts[i])
		}
	}
	calls := h.recorded()
	if len(calls) != 1 {
		t.Fatalf("hub calls = %d, want 1", len(calls))
	}
	assertJSONEqual(t, calls[0], `{"op":"read","id":4,"idx":0}`)
}

func TestInvalidOrWriteRequestsNeverReachHub(t *testing.T) {
	h := newStudyHub(t)
	f := h.fixture(t)
	bad := []string{
		"/studio/courses?page=0",
		"/studio/courses?page=-1",
		"/studio/courses?page=abc",
		"/studio/courses?page=",
		"/studio/courses?page=true",
		"/studio/courses?page=1.0",
		"/studio/courses?page=9007199254740992",
		"/studio/courses?page=1&page=0",
		"/studio/courses/0/lessons/0",
		"/studio/courses/-1/lessons/0",
		"/studio/courses/abc/lessons/0",
		"/studio/courses/2/lessons/-1",
		"/studio/courses/2/lessons/16",
		"/studio/courses/2/lessons/abc",
		"/studio/courses/9007199254740992/lessons/0",
		"/studio/courses/0/lessons/0/quiz",
		"/studio/courses/1/lessons/16/quiz",
		"/studio/courses/abc/lessons/0/quiz",
	}
	for _, target := range bad {
		r := f.get(target, "")
		if r.status != 422 || r.detail(t) != "invalid request" {
			t.Errorf("GET %s = %d %s; want 422 invalid request", target, r.status, r.body)
		}
	}
	if r := f.post("/studio/courses", `{"op":"create"}`, ""); r.status != 405 || r.detail(t) != "Method Not Allowed" {
		t.Fatalf("POST /studio/courses = %d %s; want 405 Method Not Allowed", r.status, r.body)
	}
	if calls := h.recorded(); len(calls) != 0 {
		t.Fatalf("невалидные запросы дошли до hub: %v", calls)
	}
}

func TestInvalidUpstreamDataIsNotEchoed(t *testing.T) {
	read := studyReadFixture()
	read["theory"] = strings.Repeat("private", 1000)
	rows := studyRowsFixture()
	mustObj(t, rows[2])["title"] = strings.Repeat("private", 1000)
	h := newStudyHub(t)
	h.set("read", read)
	h.set("catalog", map[string]any{"courses": rows, "history": []any{}})
	f := h.fixture(t)
	for _, path := range []string{"/studio/courses", "/studio/courses/3/lessons/0"} {
		r := f.get(path, "")
		if r.status != 502 || r.detail(t) != "invalid study data" {
			t.Fatalf("GET %s = %d %s; want 502 invalid study data", path, r.status, r.body)
		}
		if strings.Contains(r.body, "private") {
			t.Fatalf("GET %s эхо невалидных данных: %s", path, r.body)
		}
	}
}

// --- Новые тесты learning ---

func validCourseMap() map[string]any {
	return map[string]any{
		"id": 1, "title": "Курс", "archived": false, "done": 0, "total": 1, "status": "ready",
		"lessons": []any{map[string]any{"idx": 0, "title": "Урок", "ready": true, "passed": false}},
	}
}

func validUnitMap() map[string]any {
	return map[string]any{"idx": 0, "title": "Урок", "ready": true, "passed": false}
}

func TestCoursesModelDefaultsAndHistory(t *testing.T) {
	// page=2 не читает history (даже если его нет)
	h := newStudyHub(t)
	h.set("catalog", map[string]any{"courses": studyRowsFixture()})
	f := h.fixture(t)
	r := f.get("/studio/courses?page=2", "")
	if r.status != 200 {
		t.Fatalf("page=2 без history = %d %s", r.status, r.body)
	}
	tail := mustObj(t, r.json(t))
	if history := mustArr(t, tail["history"]); len(history) != 0 {
		t.Fatalf("history = %v, want []", history)
	}

	// page=1 без history → 502
	r = f.get("/studio/courses", "")
	if r.status != 502 || r.detail(t) != "invalid study data" {
		t.Fatalf("page=1 без history = %d %s; want 502 invalid study data", r.status, r.body)
	}

	// записи history с неизвестным cid пропускаются
	h.set("catalog", map[string]any{
		"courses": studyRowsFixture(),
		"history": []any{
			map[string]any{"day": "2026-12-23", "score": 2, "total": 4, "cid": 999, "idx": 0},
		},
	})
	r = f.get("/studio/courses", "")
	if r.status != 200 {
		t.Fatalf("history с неизвестным cid = %d %s", r.status, r.body)
	}
	if history := mustArr(t, mustObj(t, r.json(t))["history"]); len(history) != 0 {
		t.Fatalf("history с неизвестным cid = %v, want []", history)
	}

	// история ссылается на курс вне страницы: title проверяется
	offpage := studyRowsFixture()
	offpage[5] = map[string]any{
		"id": 6, "title": 123, "archived": false, "done": 0, "total": 1, "status": "ready",
		"lessons": []any{validUnitMap()},
	}
	h.set("catalog", map[string]any{
		"courses": offpage,
		"history": []any{
			map[string]any{"day": "2026-12-23", "score": 2, "total": 4, "cid": 6, "idx": 0},
		},
	})
	r = f.get("/studio/courses", "")
	if r.status != 502 || r.detail(t) != "invalid study data" {
		t.Fatalf("history на курс с title не строкой = %d %s; want 502 invalid study data", r.status, r.body)
	}

	// значения по умолчанию Unit и запись дат/истории
	h.set("catalog", map[string]any{
		"courses": []any{
			map[string]any{
				"id": 1, "title": "Курс", "archived": "yes", "done": 0, "total": 1, "status": "queued",
				"lessons": []any{validUnitMap()},
			},
		},
		"history": []any{
			map[string]any{"day": "2026-12-23T00:00:00Z", "score": 2, "total": 4, "cid": 1, "idx": 0},
		},
	})
	r = f.get("/studio/courses", "")
	if r.status != 200 {
		t.Fatalf("курс с archived=yes = %d %s", r.status, r.body)
	}
	res := mustObj(t, r.json(t))
	course := mustObj(t, mustArr(t, res["courses"])[0])
	if !mustBool(t, course["archived"]) {
		t.Fatalf("archived = %v, want true", course["archived"])
	}
	unit := mustObj(t, mustArr(t, course["lessons"])[0])
	if mustNum(t, unit["attempts"]) != 0 || mustNum(t, unit["answered"]) != 0 || mustBool(t, unit["review"]) || unit["due"] != nil {
		t.Fatalf("unit defaults = %v", unit)
	}
	hist := mustArr(t, res["history"])
	if len(hist) != 1 || mustStr(t, mustObj(t, hist[0])["day"]) != "2026-12-23" ||
		mustStr(t, mustObj(t, hist[0])["lesson"]) != "Урок" {
		t.Fatalf("history = %v", hist)
	}
}

func TestCoursesInvalidModelVariants(t *testing.T) {
	withUnit := func(mutate func(map[string]any)) map[string]any {
		course := validCourseMap()
		unit := course["lessons"].([]any)[0].(map[string]any)
		mutate(unit)
		return course
	}
	long := func(n int, s string) string { return strings.Repeat(s, n) }
	cases := []struct {
		name   string
		course map[string]any
	}{
		{"id 0", func() map[string]any { c := validCourseMap(); c["id"] = 0; return c }()},
		{"id abc", func() map[string]any { c := validCourseMap(); c["id"] = "abc"; return c }()},
		{"id float", func() map[string]any { c := validCourseMap(); c["id"] = 1.5; return c }()},
		{"id > MAX", func() map[string]any { c := validCourseMap(); c["id"] = int64(1) << 53; return c }()},
		{"title int", func() map[string]any { c := validCourseMap(); c["title"] = 123; return c }()},
		{"title long", func() map[string]any { c := validCourseMap(); c["title"] = long(161, "т"); return c }()},
		{"archived bad", func() map[string]any { c := validCourseMap(); c["archived"] = "maybe"; return c }()},
		{"done 17", func() map[string]any { c := validCourseMap(); c["done"] = 17; return c }()},
		{"done -1", func() map[string]any { c := validCourseMap(); c["done"] = -1; return c }()},
		{"total 0", func() map[string]any { c := validCourseMap(); c["total"] = 0; return c }()},
		{"total 17", func() map[string]any { c := validCourseMap(); c["total"] = 17; return c }()},
		{"status bad", func() map[string]any { c := validCourseMap(); c["status"] = "done"; return c }()},
		{"status int", func() map[string]any { c := validCourseMap(); c["status"] = 1; return c }()},
		{"lessons string", func() map[string]any { c := validCourseMap(); c["lessons"] = "x"; return c }()},
		{"lessons missing", func() map[string]any { c := validCourseMap(); delete(c, "lessons"); return c }()},
		{"lessons 17", func() map[string]any {
			c := validCourseMap()
			lessons := make([]any, 17)
			for i := range lessons {
				lessons[i] = validUnitMap()
			}
			c["lessons"] = lessons
			return c
		}()},
		{"unit not map", func() map[string]any { c := validCourseMap(); c["lessons"] = []any{1}; return c }()},
		{"unit idx 16", withUnit(func(u map[string]any) { u["idx"] = 16 })},
		{"unit idx -1", withUnit(func(u map[string]any) { u["idx"] = -1 })},
		{"unit title long", withUnit(func(u map[string]any) { u["title"] = long(141, "у") })},
		{"unit title int", withUnit(func(u map[string]any) { u["title"] = 5 })},
		{"unit ready bad", withUnit(func(u map[string]any) { u["ready"] = "maybe" })},
		{"unit passed missing", withUnit(func(u map[string]any) { delete(u, "passed") })},
		{"unit attempts -1", withUnit(func(u map[string]any) { u["attempts"] = -1 })},
		{"unit attempts > MAX", withUnit(func(u map[string]any) { u["attempts"] = int64(1) << 53 })},
		{"unit answered 5", withUnit(func(u map[string]any) { u["answered"] = 5 })},
		{"unit review bad", withUnit(func(u map[string]any) { u["review"] = "maybe" })},
		{"unit due bad", withUnit(func(u map[string]any) { u["due"] = "bad-date" })},
		{"unit due bool", withUnit(func(u map[string]any) { u["due"] = true })},
		{"unit due inexact", withUnit(func(u map[string]any) { u["due"] = "2026-12-23T10:00:00" })},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newStudyHub(t)
			h.set("catalog", map[string]any{"courses": []any{tc.course}, "history": []any{}})
			f := h.fixture(t)
			r := f.get("/studio/courses", "")
			if r.status != 502 || r.detail(t) != "invalid study data" {
				t.Fatalf("got %d %s; want 502 invalid study data", r.status, r.body)
			}
		})
	}
}

func TestCoursesHistoryAttemptVariants(t *testing.T) {
	baseRecord := func() map[string]any {
		return map[string]any{"day": "2026-12-23", "score": 2, "total": 4, "cid": 1, "idx": 0}
	}
	invalid := []struct {
		name   string
		record map[string]any
	}{
		{"cid 0", func() map[string]any { r := baseRecord(); r["cid"] = 0; return r }()},
		{"idx 16", func() map[string]any { r := baseRecord(); r["idx"] = 16; return r }()},
		{"day missing", func() map[string]any { r := baseRecord(); delete(r, "day"); return r }()},
		{"day bad", func() map[string]any { r := baseRecord(); r["day"] = "bad"; return r }()},
		{"day null", func() map[string]any { r := baseRecord(); r["day"] = nil; return r }()},
		{"score 5", func() map[string]any { r := baseRecord(); r["score"] = 5; return r }()},
		{"score -1", func() map[string]any { r := baseRecord(); r["score"] = -1; return r }()},
		{"total 0", func() map[string]any { r := baseRecord(); r["total"] = 0; return r }()},
		{"total 5", func() map[string]any { r := baseRecord(); r["total"] = 5; return r }()},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			h := newStudyHub(t)
			h.set("catalog", map[string]any{
				"courses": studyRowsFixture(),
				"history": []any{tc.record},
			})
			f := h.fixture(t)
			r := f.get("/studio/courses", "")
			if r.status != 502 || r.detail(t) != "invalid study data" {
				t.Fatalf("got %d %s; want 502 invalid study data", r.status, r.body)
			}
		})
	}

	// idx за пределами lessons курса → IndexError → 502
	h := newStudyHub(t)
	record := baseRecord()
	record["cid"] = 2
	record["idx"] = 1
	h.set("catalog", map[string]any{"courses": studyRowsFixture(), "history": []any{record}})
	f := h.fixture(t)
	if r := f.get("/studio/courses", ""); r.status != 502 || r.detail(t) != "invalid study data" {
		t.Fatalf("idx вне lessons = %d %s; want 502 invalid study data", r.status, r.body)
	}

	// lessons в курсе из history не список → 502
	courses := studyRowsFixture()
	mustObj(t, courses[1])["lessons"] = "x" // id 2 — на первой странице, но дело не в этом
	h.set("catalog", map[string]any{"courses": courses, "history": []any{baseRecord()}})
	if r := f.get("/studio/courses", ""); r.status != 502 || r.detail(t) != "invalid study data" {
		t.Fatalf("lessons не список = %d %s; want 502 invalid study data", r.status, r.body)
	}
}

func TestLessonBlockValidation(t *testing.T) {
	long := func(n int) string { return strings.Repeat("т", n) }
	mutate := func(fn func(map[string]any)) map[string]any {
		content := studyReadFixture()
		fn(content)
		return content
	}
	invalid := []struct {
		name    string
		content map[string]any
	}{
		{"theory missing", mutate(func(c map[string]any) { delete(c, "theory") })},
		{"theory empty", mutate(func(c map[string]any) { c["theory"] = "" })},
		{"theory long", mutate(func(c map[string]any) { c["theory"] = long(5001) })},
		{"theory int", mutate(func(c map[string]any) { c["theory"] = 5 })},
		{"example missing", mutate(func(c map[string]any) { delete(c, "example") })},
		{"example long", mutate(func(c map[string]any) { c["example"] = long(2201) })},
		{"practice long", mutate(func(c map[string]any) { c["practice"] = long(1201) })},
		{"solution long", mutate(func(c map[string]any) { c["solution"] = long(1801) })},
		{"walk not list", mutate(func(c map[string]any) { c["walk"] = "x" })},
		{"walk null", mutate(func(c map[string]any) { c["walk"] = nil })},
		{"walk 13 rows", mutate(func(c map[string]any) {
			rows := make([]any, 13)
			for i := range rows {
				rows[i] = []any{"1", "2", "3", "4"}
			}
			c["walk"] = rows
		})},
		{"walk row len 3", mutate(func(c map[string]any) { c["walk"] = []any{[]any{"1", "2", "3"}} })},
		{"walk row len 5", mutate(func(c map[string]any) { c["walk"] = []any{[]any{"1", "2", "3", "4", "5"}} })},
		{"walk row not list", mutate(func(c map[string]any) { c["walk"] = []any{"1234"} })},
		{"walk value long", mutate(func(c map[string]any) { c["walk"] = []any{[]any{long(131), "2", "3", "4"}} })},
		{"walk value int", mutate(func(c map[string]any) { c["walk"] = []any{[]any{1, "2", "3", "4"}} })},
		{"terms row len 4", mutate(func(c map[string]any) { c["terms"] = []any{[]any{"A", "B", "C", "D"}} })},
		{"terms value long", mutate(func(c map[string]any) { c["terms"] = []any{[]any{long(101), "B", "C"}} })},
		{"readings row len 4", mutate(func(c map[string]any) { c["readings"] = []any{[]any{"A", "B", "C", "D"}} })},
		{"readings row len 6", mutate(func(c map[string]any) { c["readings"] = []any{[]any{"A", "B", "C", "D", "E", "F"}} })},
		{"readings value long", mutate(func(c map[string]any) {
			c["readings"] = []any{[]any{long(121), "B", "C", "D", "u"}}
		})},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			h := newStudyHub(t)
			h.set("read", tc.content)
			f := h.fixture(t)
			r := f.get("/studio/courses/1/lessons/0", "")
			if r.status != 502 || r.detail(t) != "invalid study data" {
				t.Fatalf("got %d %s; want 502 invalid study data", r.status, r.body)
			}
		})
	}

	// пустые/отсутствующие списки не дают секций; 5-й элемент readings не проверяется
	h := newStudyHub(t)
	content := studyReadFixture()
	delete(content, "walk")
	content["terms"] = []any{}
	content["readings"] = []any{[]any{"А", "Б", "В", "Г", 5}}
	h.set("read", content)
	f := h.fixture(t)
	r := f.get("/studio/courses/1/lessons/0", "")
	if r.status != 200 {
		t.Fatalf("пустые списки = %d %s", r.status, r.body)
	}
	sections := mustArr(t, mustObj(t, r.json(t))["sections"])
	if len(sections) != 5 {
		t.Fatalf("sections = %d, want 5 (без walk и пустых terms)", len(sections))
	}
	if got := mustStr(t, mustObj(t, sections[4])["text"]); got != "А\nБ\nВ\nГ" {
		t.Fatalf("readings = %q, want А\\nБ\\nВ\\nГ", got)
	}

	// границы длин допустимы (5000/2200/1200/1800)
	h2 := newStudyHub(t)
	content2 := map[string]any{
		"theory": long(5000), "example": long(2200), "practice": long(1200), "solution": long(1800),
	}
	h2.set("read", content2)
	f2 := h2.fixture(t)
	if r := f2.get("/studio/courses/1/lessons/0", ""); r.status != 200 {
		t.Fatalf("граничные длины = %d %s", r.status, r.body)
	}
}

func TestQuizProjection(t *testing.T) {
	quiz := func() []any {
		return []any{
			map[string]any{"question": "Q0", "options": []any{"a", "b", "c", "d"}, "correct": 1},
			map[string]any{"question": "Q1", "options": []any{"e", "f", "g", "h"}, "correct": 2},
			map[string]any{"question": "Q2", "options": []any{"i", "j", "k", "l"}, "correct": 3},
			map[string]any{"question": "Q3", "options": []any{"m", "n", "o", "p"}, "correct": 0},
		}
	}
	read := func(answers []any, turn any) map[string]any {
		return map[string]any{"turn": turn, "quiz": quiz(), "answers": answers}
	}
	h := newStudyHub(t)
	h.set("read", read([]any{}, 0))
	f := h.fixture(t)

	r := f.get("/studio/courses/4/lessons/0/quiz", "")
	if r.status != 200 {
		t.Fatalf("GET quiz = %d %s", r.status, r.body)
	}
	if strings.Contains(r.body, "correct") {
		t.Fatalf("quiz раскрывает правильный ответ: %s", r.body)
	}
	assertJSONEqual(t, r.json(t), `{"turn":0,"index":0,"question":"Q0","options":["a","b","c","d"]}`)
	assertJSONEqual(t, h.recorded()[0], `{"op":"read","id":4,"idx":0}`)

	h.set("read", read([]any{map[string]any{"ok": true}, map[string]any{"ok": false}}, 1))
	r = f.get("/studio/courses/4/lessons/0/quiz", "")
	if r.status != 200 {
		t.Fatalf("GET quiz index 2 = %d %s", r.status, r.body)
	}
	assertJSONEqual(t, r.json(t), `{"turn":1,"index":2,"question":"Q2","options":["i","j","k","l"]}`)

	// все вопросы отвечены → 502
	h.set("read", read([]any{map[string]any{}, map[string]any{}, map[string]any{}, map[string]any{}}, 1))
	r = f.get("/studio/courses/4/lessons/0/quiz", "")
	if r.status != 502 || r.detail(t) != "invalid study data" {
		t.Fatalf("исчерпанные вопросы = %d %s; want 502 invalid study data", r.status, r.body)
	}

	// > 4 вопросов → 502
	five := quiz()
	five = append(five, map[string]any{"question": "Q4", "options": []any{}, "correct": 0})
	h.set("read", map[string]any{"turn": 0, "quiz": five, "answers": []any{}})
	r = f.get("/studio/courses/4/lessons/0/quiz", "")
	if r.status != 502 || r.detail(t) != "invalid study data" {
		t.Fatalf("5 вопросов = %d %s; want 502 invalid study data", r.status, r.body)
	}

	// cid в quiz без верхней границы (Path(ge=1) без le)
	h.set("read", read([]any{}, 0))
	r = f.get("/studio/courses/9007199254740992/lessons/0/quiz", "")
	if r.status != 200 {
		t.Fatalf("quiz cid > MAX_ID = %d %s", r.status, r.body)
	}
	last := h.recorded()[len(h.recorded())-1]
	assertJSONEqual(t, last, `{"op":"read","id":9007199254740992,"idx":0}`)

	// без answers в ответе hub → 500 (KeyError в Python)
	silenceLog(t)
	h.set("read", map[string]any{"turn": 0, "quiz": []any{}})
	r = f.get("/studio/courses/4/lessons/0/quiz", "")
	if r.status != 500 || r.body != "Internal Server Error\n" {
		t.Fatalf("quiz без answers = %d %q; want 500 Internal Server Error", r.status, r.body)
	}
}

func TestAnswerWritesThroughHub(t *testing.T) {
	h := newStudyHub(t)
	h.set("answer", map[string]any{
		"answers": []any{
			map[string]any{"ok": false, "why": "неверно", "correct": 1},
			map[string]any{"ok": true, "why": "верно", "correct": false},
		},
		"score": 2,
		"due":   "2026-12-25",
	})
	f := h.fixture(t)
	r := f.post("/studio/courses/4/lessons/0/answer", `{"turn":0,"index":1,"answer":2}`, "")
	if r.status != 200 {
		t.Fatalf("POST answer = %d %s", r.status, r.body)
	}
	assertJSONEqual(t, r.json(t), `{"cid":4,"idx":0,"ok":true,"why":"верно","correct":false,"score":2,"due":"2026-12-25"}`)
	assertJSONEqual(t, h.recorded()[0], `{"op":"answer","id":4,"idx":0,"turn":0,"index":1,"answer":2}`)

	// score/due отсутствуют → null
	h.set("answer", map[string]any{"answers": []any{map[string]any{"ok": true, "why": "w", "correct": true}}})
	r = f.post("/studio/courses/7/lessons/1/answer", `{"turn":3,"index":0,"answer":3}`, "")
	if r.status != 200 {
		t.Fatalf("POST answer без score = %d %s", r.status, r.body)
	}
	assertJSONEqual(t, r.json(t), `{"cid":7,"idx":1,"ok":true,"why":"w","correct":true,"score":null,"due":null}`)

	// cid без верхней границы
	r = f.post("/studio/courses/9007199254740992/lessons/0/answer", `{"turn":0,"index":0,"answer":0}`, "")
	if r.status != 200 {
		t.Fatalf("answer cid > MAX_ID = %d %s", r.status, r.body)
	}
	assertJSONEqual(t, h.recorded()[2], `{"op":"answer","id":9007199254740992,"idx":0,"turn":0,"index":0,"answer":0}`)

	// пустой answers → 500 (IndexError в Python)
	silenceLog(t)
	h.set("answer", map[string]any{"answers": []any{}})
	r = f.post("/studio/courses/4/lessons/0/answer", `{"turn":0,"index":0,"answer":0}`, "")
	if r.status != 500 || r.body != "Internal Server Error\n" {
		t.Fatalf("answer без answers = %d %q; want 500 Internal Server Error", r.status, r.body)
	}
}

func TestAnswerValidationAndWritable(t *testing.T) {
	h := newStudyHub(t)
	f := h.fixture(t)
	invalid := []string{
		``,
		`{}`,
		`{"turn":0,"index":1}`,
		`{"turn":0,"index":1,"answer":2,"x":1}`,
		`{"turn":-1,"index":1,"answer":2}`,
		`{"turn":0,"index":4,"answer":2}`,
		`{"turn":0,"index":1,"answer":4}`,
		`{"turn":0,"index":1,"answer":-1}`,
		`{"turn":"0","index":1,"answer":2}`,
		`{"turn":true,"index":1,"answer":2}`,
		`{"turn":1.0,"index":1,"answer":2}`,
		`{"turn":0,"index":1,"answer":2} tail`,
		`{"turn":0,"index":1,"answer":2,"Turn":1}`,
	}
	for _, body := range invalid {
		r := f.post("/studio/courses/4/lessons/0/answer", body, "")
		if r.status != 422 || r.detail(t) != "invalid request" {
			t.Errorf("POST answer %q = %d %s; want 422 invalid request", body, r.status, r.body)
		}
	}
	for _, target := range []string{
		"/studio/courses/0/lessons/0/answer",
		"/studio/courses/abc/lessons/0/answer",
		"/studio/courses/4/lessons/16/answer",
		"/studio/courses/4/lessons/-1/answer",
	} {
		r := f.post(target, `{"turn":0,"index":1,"answer":2}`, "")
		if r.status != 422 || r.detail(t) != "invalid request" {
			t.Errorf("POST %s = %d %s; want 422 invalid request", target, r.status, r.body)
		}
	}
	// не-JSON Content-Type → 422
	req, err := http.NewRequest(http.MethodPost, f.server.URL+"/studio/courses/4/lessons/0/answer",
		strings.NewReader(`{"turn":0,"index":1,"answer":2}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+testWidgetToken)
	req.Header.Set("Content-Type", "text/plain")
	resp, err := f.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 422 {
		t.Fatalf("text/plain answer = %d, want 422", resp.StatusCode)
	}

	// read-only: writable проверяется до валидации тела и пути
	f.env["HOMEAPP_OWNER_WRITES"] = "0"
	for _, body := range []string{``, `{}`, `{"turn":0,"index":1,"answer":2}`} {
		r := f.post("/studio/courses/4/lessons/0/answer", body, "")
		if r.status != 403 || r.detail(t) != "read-only" {
			t.Errorf("read-only answer %q = %d %s; want 403 read-only", body, r.status, r.body)
		}
	}
	if r := f.post("/studio/courses/0/lessons/0/answer", `{"turn":0,"index":1,"answer":2}`, ""); r.status != 403 {
		t.Errorf("read-only answer с плохим путём = %d %s; want 403", r.status, r.body)
	}
	if r := f.post("/studio/courses/4/lessons/0/answer", `{}`, "-"); r.status != 401 || r.detail(t) != "unauthorized" {
		t.Fatalf("гостевой answer = %d %s; want 401 unauthorized", r.status, r.body)
	}
	if calls := h.recorded(); len(calls) != 0 {
		t.Fatalf("невалидные answer дошли до hub: %v", calls)
	}
}

func TestCoursesWritesFlag(t *testing.T) {
	h := newStudyHub(t)
	h.set("catalog", map[string]any{"courses": []any{}, "history": []any{}})
	f := newRawAPI(t, http.HandlerFunc(h.serve), map[string]string{"HOMEAPP_OWNER_WRITES": ""})
	r := f.get("/studio/courses", "")
	if r.status != 200 {
		t.Fatalf("GET /studio/courses = %d %s", r.status, r.body)
	}
	res := mustObj(t, r.json(t))
	if mustBool(t, res["writes"]) {
		t.Fatalf("writes = true, want false")
	}
	if mustNum(t, res["pages"]) != 0 || len(mustArr(t, res["courses"])) != 0 || len(mustArr(t, res["history"])) != 0 {
		t.Fatalf("пустой каталог = %v", res)
	}
}

func TestLearningAuthAndHubErrors(t *testing.T) {
	h := newStudyHub(t)
	h.set("catalog", map[string]any{"courses": []any{}, "history": []any{}})
	h.set("read", studyReadFixture())
	h.set("answer", map[string]any{"answers": []any{map[string]any{"ok": true, "why": "w", "correct": true}}})
	f := h.fixture(t)

	paths := []string{"/studio/courses", "/studio/courses/1/lessons/0", "/studio/courses/1/lessons/0/quiz"}
	for _, path := range paths {
		if r := f.get(path, "-"); r.status != 401 || r.detail(t) != "unauthorized" {
			t.Errorf("гость GET %s = %d %s; want 401", path, r.status, r.body)
		}
		if r := f.get(path, "Bearer "+testStudioToken); r.status != 401 || r.detail(t) != "unauthorized" {
			t.Errorf("сервисный токен GET %s = %d %s; want 401", path, r.status, r.body)
		}
	}
	if r := f.post("/studio/courses/1/lessons/0/answer", `{"turn":0,"index":0,"answer":0}`, "-"); r.status != 401 {
		t.Fatalf("гостевой answer = %d %s; want 401", r.status, r.body)
	}
	if r := f.post("/studio/courses/1/lessons/0/answer", `{"turn":0,"index":0,"answer":0}`, "Bearer "+testStudioToken); r.status != 401 {
		t.Fatalf("сервисный answer = %d %s; want 401", r.status, r.body)
	}
	if calls := h.recorded(); len(calls) != 0 {
		t.Fatalf("неавторизованные запросы дошли до hub: %v", calls)
	}

	// виджет-токен не настроен → 503
	fNoWidget := newRawAPI(t, http.HandlerFunc(h.serve), map[string]string{"HOMEAPP_WIDGET_TOKEN": ""})
	for _, path := range paths {
		if r := fNoWidget.get(path, ""); r.status != 503 || r.detail(t) != "widget authentication not configured" {
			t.Errorf("без widget-токена GET %s = %d %s; want 503", path, r.status, r.body)
		}
	}
	if r := fNoWidget.post("/studio/courses/1/lessons/0/answer", `{"turn":0,"index":0,"answer":0}`, ""); r.status != 503 {
		t.Fatalf("без widget-токена answer = %d %s; want 503", r.status, r.body)
	}

	// hub не настроен → 503
	fNoHub := newRawAPI(t, http.HandlerFunc(h.serve), map[string]string{"STUDIO_INTERNAL_URL": ""})
	if r := fNoHub.get("/studio/courses", ""); r.status != 503 || r.detail(t) != "studio hub is not configured" {
		t.Fatalf("без STUDIO_INTERNAL_URL = %d %s; want 503 studio hub is not configured", r.status, r.body)
	}
	fShort := newRawAPI(t, http.HandlerFunc(h.serve), map[string]string{"STUDIO_SERVICE_TOKEN": "short"})
	if r := fShort.get("/studio/courses", ""); r.status != 503 || r.detail(t) != "studio hub is not configured" {
		t.Fatalf("короткий STUDIO_SERVICE_TOKEN = %d %s; want 503", r.status, r.body)
	}

	// маппинг ошибок hub на /study
	mapping := []struct {
		name   string
		status int
		body   string
		want   int
		detail string
	}{
		{"400", 400, "", 409, "refresh and check the current state"},
		{"409", 409, "", 409, "refresh and check the current state"},
		{"404", 404, "", 502, "studio hub unavailable"},
		{"500", 500, "boom", 502, "studio hub unavailable"},
		{"302", 302, `{"courses":[],"history":[]}`, 502, "studio hub unavailable"},
		{"error object", 200, `{"error":"private"}`, 409, "reload lesson"},
		{"error falsy", 200, `{"error":"","courses":[]}`, 502, "invalid study data"},
		{"non-object", 200, `[]`, 502, "invalid response"},
		{"non-json", 200, `oops`, 502, "studio hub unavailable"},
		{"trailing", 200, `{"courses":[]} tail`, 502, "studio hub unavailable"},
	}
	for _, tc := range mapping {
		t.Run(tc.name, func(t *testing.T) {
			hh := newStudyHub(t)
			hh.setRaw("catalog", tc.status, tc.body)
			ff := hh.fixture(t)
			r := ff.get("/studio/courses", "")
			if r.status != tc.want || r.detail(t) != tc.detail {
				t.Fatalf("got %d %s; want %d %q", r.status, r.body, tc.want, tc.detail)
			}
		})
	}

	h.setRaw("read", 200, `{"error":"boom"}`)
	if r := f.get("/studio/courses/1/lessons/0", ""); r.status != 409 || r.detail(t) != "reload lesson" {
		t.Fatalf("read error = %d %s; want 409 reload lesson", r.status, r.body)
	}
	if r := f.get("/studio/courses/1/lessons/0/quiz", ""); r.status != 409 || r.detail(t) != "reload lesson" {
		t.Fatalf("quiz error = %d %s; want 409 reload lesson", r.status, r.body)
	}
	h.setRaw("answer", 409, "")
	if r := f.post("/studio/courses/1/lessons/0/answer", `{"turn":0,"index":0,"answer":0}`, ""); r.status != 409 || r.detail(t) != "refresh and check the current state" {
		t.Fatalf("answer 409 = %d %s; want 409 refresh and check the current state", r.status, r.body)
	}
	h.setRaw("answer", 500, "boom")
	if r := f.post("/studio/courses/1/lessons/0/answer", `{"turn":0,"index":0,"answer":0}`, ""); r.status != 502 || r.detail(t) != "studio hub unavailable" {
		t.Fatalf("answer 500 = %d %s; want 502 studio hub unavailable", r.status, r.body)
	}
}

// --- Порт homeapp/tests/test_calendar_feed.py (3 теста) ---

func calendarStart() time.Time {
	// Понедельник.
	return time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
}

func TestWeeklyPreparationIsLocalExportedAsUTC(t *testing.T) {
	start := calendarStart()
	state := stateFromJSON(t, `{"zone":"Europe/Istanbul","research":[1,10],"media":[7,18]}`)
	feed, e := calendarFeed(state, start)
	if e != nil {
		t.Fatalf("calendarFeed: %+v", e)
	}
	if got := strings.Count(feed, "BEGIN:VEVENT"); got != 16 {
		t.Fatalf("BEGIN:VEVENT = %d, want 16", got)
	}
	if got := strings.Count(feed, "SUMMARY:Подготовка · Исследование"); got != 8 {
		t.Fatalf("Подготовка · Исследование = %d, want 8", got)
	}
	if got := strings.Count(feed, "SUMMARY:Подготовка · Instagram"); got != 8 {
		t.Fatalf("Подготовка · Instagram = %d, want 8", got)
	}
	if !strings.Contains(feed, "DTSTART:20261221T070000Z\r\nDTEND:20261221T070100Z") {
		t.Fatalf("нет события исследования 21.12 07:00Z:\n%s", feed)
	}
	if !strings.Contains(feed, "DTSTART:20261227T150000Z") {
		t.Fatalf("нет события Instagram 27.12 15:00Z")
	}
	if strings.Contains(feed, "DTSTART:20270215") {
		t.Fatalf("событие за пределами 8 недель")
	}
	if !strings.HasSuffix(feed, "END:VCALENDAR\r\n") {
		t.Fatalf("лента не заканчивается END:VCALENDAR CRLF: %q", feed[len(feed)-30:])
	}
	if strings.Count(feed, "\n") != strings.Count(feed, "\r\n") {
		t.Fatalf("лента содержит LF без CR")
	}
	for _, line := range strings.Split(feed, "\r\n") {
		if len([]byte(line)) > 75 {
			t.Fatalf("строка длиннее 75 байт: %q", line)
		}
	}
	uids := map[string]bool{}
	for _, line := range strings.Split(feed, "\r\n") {
		if strings.HasPrefix(line, "UID:") {
			uids[line] = true
		}
	}
	if len(uids) != 16 {
		t.Fatalf("уникальных UID = %d, want 16", len(uids))
	}
	if strings.Contains(feed, "private") {
		t.Fatalf("лента содержит private")
	}

	// нулевые дни отключают подготовку
	off := stateFromJSON(t, `{"zone":"Europe/Istanbul","research":[0,10],"media":[0,18]}`)
	feed, e = calendarFeed(off, start)
	if e != nil {
		t.Fatalf("calendarFeed off: %+v", e)
	}
	if strings.Contains(feed, "VEVENT") {
		t.Fatalf("отключённые слоты дали события:\n%s", feed)
	}
}

func TestOnlyPendingReleasesInWindowAndNoDraftData(t *testing.T) {
	start := calendarStart()
	due := start.Add(5 * time.Hour)
	posts := func() []any {
		return []any{
			map[string]any{
				"id": 7, "state": "scheduled", "kind": "media", "due": float64(due.Unix()) + 0.75,
				"data":    map[string]any{"ig": "private\r\nBEGIN:VEVENT", "files": []any{"private/path"}},
				"targets": map[string]any{"ig": "private-account"},
			},
			map[string]any{"id": 8, "state": "scheduled", "kind": "media", "due": start.Unix() - 1},
			map[string]any{"id": 9, "state": "scheduled", "kind": "media", "due": start.Add(8 * 7 * 24 * time.Hour).Unix()},
			map[string]any{"id": 10, "state": "scheduled", "kind": "media", "due": nil},
			map[string]any{"id": 11, "state": "sent", "kind": "media", "due": due.Unix()},
			map[string]any{"id": 12, "state": "scheduled", "kind": "private", "due": due.Unix()},
		}
	}
	state := map[string]any{"posts": posts(), "live": false}
	feed, e := calendarFeed(roundTripJSON(t, state), start)
	if e != nil {
		t.Fatalf("calendarFeed: %+v", e)
	}
	if strings.Contains(feed, "private") {
		t.Fatalf("лента содержит private:\n%s", feed)
	}
	if got := strings.Count(feed, "BEGIN:VEVENT"); got != 1 {
		t.Fatalf("BEGIN:VEVENT = %d, want 1:\n%s", got, feed)
	}
	if !strings.Contains(feed, "DTSTART:20261221T050000Z") {
		t.Fatalf("нет DTSTART:20261221T050000Z:\n%s", feed)
	}
	if !strings.Contains(feed, "SUMMARY:Репетиция · Instagram") {
		t.Fatalf("нет SUMMARY:Репетиция · Instagram:\n%s", feed)
	}

	state["live"] = true
	feed, e = calendarFeed(roundTripJSON(t, state), start)
	if e != nil {
		t.Fatalf("calendarFeed live: %+v", e)
	}
	if !strings.Contains(feed, "SUMMARY:Публикация · Instagram") {
		t.Fatalf("live=true не дал Публикация:\n%s", feed)
	}

	// live строго is True: 1 — не True
	state["live"] = 1
	feed, e = calendarFeed(roundTripJSON(t, state), start)
	if e != nil {
		t.Fatalf("calendarFeed live=1: %+v", e)
	}
	if strings.Contains(feed, "Публикация") || !strings.Contains(feed, "SUMMARY:Репетиция · Instagram") {
		t.Fatalf("live=1 должен быть Репетицией:\n%s", feed)
	}

	state["live"] = false
	postsList := state["posts"].([]any)
	mustObj(t, postsList[0])["state"] = "review"
	feed, e = calendarFeed(roundTripJSON(t, state), start)
	if e != nil {
		t.Fatalf("calendarFeed review: %+v", e)
	}
	if strings.Contains(feed, "VEVENT") {
		t.Fatalf("пост не в scheduled попал в ленту:\n%s", feed)
	}
}

func TestFeedUsesSeparateReadOnlySecret(t *testing.T) {
	hub := newCalendarHub(`{"research":[1,10]}`)
	f := newRawAPI(t, http.HandlerFunc(hub.serve), nil)
	token := strings.Repeat("c", 40)
	path := "/calendar/" + token + ".ics"

	if r := f.get(path, "-"); r.status != 404 || r.detail(t) != "Not Found" {
		t.Fatalf("без HOMEAPP_CALENDAR_TOKEN = %d %s; want 404", r.status, r.body)
	}
	for _, bad := range []string{strings.Repeat("c", 31), testWidgetToken, testStudioToken} {
		f.env["HOMEAPP_CALENDAR_TOKEN"] = bad
		r := f.get("/calendar/"+bad+".ics", "-")
		if r.status != 404 || r.detail(t) != "Not Found" {
			t.Fatalf("плохой токен %q = %d %s; want 404", bad, r.status, r.body)
		}
	}
	f.env["HOMEAPP_CALENDAR_TOKEN"] = token
	// токен из одного пробела/кириллицы и без суффикса .ics
	if r := f.get("/calendar/%D0%BD%D0%B5%D0%B2%D0%B5%D1%80%D0%BD%D1%8B%D0%B9.ics", "-"); r.status != 404 {
		t.Fatalf("неверный токен = %d %s; want 404", r.status, r.body)
	}
	if r := f.get("/calendar/"+token, "-"); r.status != 404 {
		t.Fatalf("без .ics = %d %s; want 404", r.status, r.body)
	}
	if r := f.get("/calendar/.ics", "-"); r.status != 404 {
		t.Fatalf("/calendar/.ics = %d %s; want 404", r.status, r.body)
	}
	if r := f.post(path, "", "-"); r.status != 405 || r.detail(t) != "Method Not Allowed" {
		t.Fatalf("POST calendar = %d %s; want 405 Method Not Allowed", r.status, r.body)
	}
	if hub.calls() != 0 {
		t.Fatalf("hub вызван до валидного запроса: %d", hub.calls())
	}

	r := f.get(path, "-")
	if r.status != 200 || !strings.Contains(r.body, "BEGIN:VEVENT") {
		t.Fatalf("GET feed = %d %s", r.status, r.body)
	}
	if ct := r.header.Get("Content-Type"); !strings.HasPrefix(ct, "text/calendar") {
		t.Fatalf("Content-Type = %q", ct)
	}
	if cc := r.header.Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Fatalf("Cache-Control = %q", cc)
	}
	if strings.Contains(r.body, token) {
		t.Fatalf("ответ содержит календарный токен")
	}
	if hub.calls() != 1 {
		t.Fatalf("hub calls = %d, want 1", hub.calls())
	}
	method, headers := hub.request(t, 0)
	if method != "GET /state" {
		t.Fatalf("hub запрос = %q, want GET /state", method)
	}
	if headers.Get("Authorization") != "Bearer "+testStudioToken {
		t.Fatalf("Authorization = %q", headers.Get("Authorization"))
	}
	if headers.Get("X-Home") != "" {
		t.Fatalf("GET /state не должен нести X-Home: %q", headers.Get("X-Home"))
	}

	// календарь не зависит от widget-аутентификации
	f.env["HOMEAPP_WIDGET_TOKEN"] = ""
	if r := f.get(path, "-"); r.status != 200 {
		t.Fatalf("календарь без widget-токена = %d %s; want 200", r.status, r.body)
	}
}

// --- Новые тесты calendar ---

func TestCalendarZones(t *testing.T) {
	start := calendarStart()
	cases := []struct {
		name   string
		state  string
		want   string
		detail string
	}{
		{"istanbul", `{"zone":"Europe/Istanbul","research":[1,10]}`, "DTSTART:20261221T070000Z", ""},
		{"utc", `{"zone":"UTC","research":[1,10]}`, "DTSTART:20261221T100000Z", ""},
		{"default", `{"research":[1,10]}`, "DTSTART:20261221T070000Z", ""},
		{"tokyo", `{"zone":"Asia/Tokyo","research":[1,10]}`, "", "studio time zone unavailable"},
		{"unknown", `{"zone":"Nope/Zone","research":[1,10]}`, "", "studio time zone unavailable"},
		{"empty", `{"zone":"","research":[1,10]}`, "", "studio time zone unavailable"},
		{"local", `{"zone":"Local","research":[1,10]}`, "", "studio time zone unavailable"},
		{"dotdot", `{"zone":"../x","research":[1,10]}`, "", "studio time zone unavailable"},
		{"abs", `{"zone":"/etc/localtime","research":[1,10]}`, "", "studio time zone unavailable"},
		{"utc lower", `{"zone":"utc","research":[1,10]}`, "", "studio time zone unavailable"},
		{"int", `{"zone":5,"research":[1,10]}`, "", "studio time zone unavailable"},
		{"bool", `{"zone":true,"research":[1,10]}`, "", "studio time zone unavailable"},
		{"null", `{"zone":null,"research":[1,10]}`, "", "studio time zone unavailable"},
		{"list", `{"zone":["UTC"],"research":[1,10]}`, "", "studio time zone unavailable"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			feed, e := calendarFeed(stateFromJSON(t, tc.state), start)
			if tc.detail != "" {
				if e == nil || e.status != 502 || e.detail != tc.detail {
					t.Fatalf("got feed=%q err=%+v; want 502 %q", feed, e, tc.detail)
				}
				return
			}
			if e != nil {
				t.Fatalf("calendarFeed: %+v", e)
			}
			if !strings.Contains(feed, tc.want) {
				t.Fatalf("лента без %s:\n%s", tc.want, feed)
			}
		})
	}

	// HTTP: зона берётся из /state; иное имя → 502 {"detail":"studio time zone unavailable"}
	hub := newCalendarHub(`{"zone":"Asia/Tokyo","research":[1,10]}`)
	f := newRawAPI(t, http.HandlerFunc(hub.serve), nil)
	token := strings.Repeat("c", 40)
	f.env["HOMEAPP_CALENDAR_TOKEN"] = token
	r := f.get("/calendar/"+token+".ics", "-")
	if r.status != 502 || r.detail(t) != "studio time zone unavailable" {
		t.Fatalf("HTTP зона Asia/Tokyo = %d %s; want 502 studio time zone unavailable", r.status, r.body)
	}
}

func TestCalendarInvalidEventsAndOrdering(t *testing.T) {
	start := calendarStart()
	due := start.Add(5 * time.Hour).Unix()
	state := map[string]any{
		"zone":     "UTC",
		"research": []any{0, 10},
		"media":    []any{7, 24},
		"live":     1,
		"posts": []any{
			map[string]any{"id": 7, "state": "scheduled", "kind": "media", "due": nil},
			map[string]any{"id": 8, "state": "scheduled", "kind": "media", "due": "2026-12-21T05:00:00Z"},
			map[string]any{"id": true, "state": "scheduled", "kind": "media", "due": due},
			map[string]any{"id": 0, "state": "scheduled", "kind": "media", "due": due},
			map[string]any{"id": -5, "state": "scheduled", "kind": "media", "due": due},
			map[string]any{"id": 10, "state": "sent", "kind": "media", "due": due},
			map[string]any{"id": 11, "state": "scheduled", "kind": "unknown", "due": due},
			map[string]any{"id": 12, "state": "scheduled", "kind": "media", "due": true},
			map[string]any{"id": 13, "state": "scheduled", "kind": "media", "due": float64(due) + 0.5},
		},
	}
	feed, e := calendarFeed(roundTripJSON(t, state), start)
	if e != nil {
		t.Fatalf("calendarFeed: %+v", e)
	}
	// Единственный валидный пост — id 13 с дробной due (усечение вниз до секунды).
	if got := strings.Count(feed, "BEGIN:VEVENT"); got != 1 {
		t.Fatalf("BEGIN:VEVENT = %d, want 1:\n%s", got, feed)
	}
	if !strings.Contains(feed, "UID:release-13@studio.homeapp") || !strings.Contains(feed, "DTSTART:20261221T050000Z") {
		t.Fatalf("пост 13 не отрендерен:\n%s", feed)
	}
	if strings.Contains(feed, "Публикация") {
		t.Fatalf("live=1 не должен давать Публикацию")
	}

	// невалидные формы слотов пропускаются
	for _, stateJSON := range []string{
		`{"zone":"UTC","research":[1]}`,
		`{"zone":"UTC","research":"x"}`,
		`{"zone":"UTC","research":[1,10,2]}`,
		`{"zone":"UTC","research":[1.0,10]}`,
		`{"zone":"UTC","research":[true,10]}`,
		`{"zone":"UTC","research":["1",10]}`,
		`{"zone":"UTC","research":[8,10]}`,
		`{"zone":"UTC","research":[1,24]}`,
		`{"zone":"UTC","research":[-1,10]}`,
	} {
		feed, e := calendarFeed(stateFromJSON(t, stateJSON), start)
		if e != nil {
			t.Fatalf("%s: calendarFeed: %+v", stateJSON, e)
		}
		if strings.Contains(feed, "VEVENT") {
			t.Fatalf("%s: невалидный слот дал событие:\n%s", stateJSON, feed)
		}
	}

	// сортировка по времени, затем по UID
	ordered := stateFromJSON(t, fmt.Sprintf(
		`{"zone":"UTC","research":[1,10],"media":[1,10],"live":true,"posts":[{"id":7,"state":"scheduled","kind":"media","due":%d}]}`,
		start.Add(10*time.Hour).Unix()))
	feed, e = calendarFeed(ordered, start)
	if e != nil {
		t.Fatalf("calendarFeed ordered: %+v", e)
	}
	first := strings.Index(feed, "UID:prep-media-2026-12-21@studio.homeapp")
	second := strings.Index(feed, "UID:prep-research-2026-12-21@studio.homeapp")
	third := strings.Index(feed, "UID:release-7@studio.homeapp")
	if first < 0 || second < 0 || third < 0 || !(first < second && second < third) {
		t.Fatalf("порядок событий неверен: prep-media=%d prep-research=%d release=%d\n%s", first, second, third, feed)
	}
	if !strings.Contains(feed, "SUMMARY:Публикация · Instagram") {
		t.Fatalf("нет Публикация · Instagram:\n%s", feed)
	}
}

func TestCalendarFeedHubErrors(t *testing.T) {
	token := strings.Repeat("c", 40)
	path := "/calendar/" + token + ".ics"
	mapping := []struct {
		name   string
		status int
		state  string
		want   int
		detail string
	}{
		{"400", 400, "", 409, "refresh and check the current state"},
		{"409", 409, "", 409, "refresh and check the current state"},
		{"404", 404, "", 502, "studio hub unavailable"},
		{"500", 500, "boom", 502, "studio hub unavailable"},
		{"302", 302, `{"research":[1,10]}`, 502, "studio hub unavailable"},
		{"non-json", 200, `oops`, 502, "studio hub unavailable"},
		{"error object", 200, `{"error":"private"}`, 502, "invalid response"},
	}
	for _, tc := range mapping {
		t.Run(tc.name, func(t *testing.T) {
			hub := newCalendarHub(tc.state)
			hub.status = tc.status
			f := newRawAPI(t, http.HandlerFunc(hub.serve), nil)
			f.env["HOMEAPP_CALENDAR_TOKEN"] = token
			r := f.get(path, "-")
			if r.status != tc.want || r.detail(t) != tc.detail {
				t.Fatalf("got %d %s; want %d %q", r.status, r.body, tc.want, tc.detail)
			}
		})
	}

	hub := newCalendarHub(`{"research":[1,10]}`)
	fNoHub := newRawAPI(t, http.HandlerFunc(hub.serve), map[string]string{"STUDIO_INTERNAL_URL": ""})
	fNoHub.env["HOMEAPP_CALENDAR_TOKEN"] = token
	if r := fNoHub.get(path, "-"); r.status != 503 || r.detail(t) != "studio hub is not configured" {
		t.Fatalf("без STUDIO_INTERNAL_URL = %d %s; want 503 studio hub is not configured", r.status, r.body)
	}
}

// --- Порт homeapp/tests/test_catalog.py (2 теста) + новые ---

func TestCatalogAccess(t *testing.T) {
	fake := &catalogFake{}
	sock := startUnixServer(t, http.HandlerFunc(fake.serve))
	env := catalogEnv()
	env["HOMEAPP_OWNER_WRITES"] = "0"
	f := newSocketAPI(t, env, sock)
	const base = "/lab/catalog"

	if r := f.get(base, "-"); r.status != 401 || r.detail(t) != "unauthorized" {
		t.Fatalf("гость GET %s = %d %s; want 401 unauthorized", base, r.status, r.body)
	}
	if r := f.get(base, "Bearer "+testStudioToken); r.status != 401 || r.detail(t) != "unauthorized" {
		t.Fatalf("сервисный токен GET %s = %d %s; want 401", base, r.status, r.body)
	}
	for _, action := range []string{"/plan", "/domain", "/install"} {
		if r := f.post(base+action, `{}`, "-"); r.status != 401 || r.detail(t) != "unauthorized" {
			t.Errorf("гость POST %s = %d %s; want 401", action, r.status, r.body)
		}
		if r := f.post(base+action, `{}`, ""); r.status != 403 || r.detail(t) != "read-only" {
			t.Errorf("read-only POST %s = %d %s; want 403 read-only", action, r.status, r.body)
		}
	}
	if fake.count() != 0 {
		t.Fatalf("неавторизованные запросы дошли до каталога: %d", fake.count())
	}

	// GET не требует writable
	r := f.get(base, "")
	if r.status != 200 {
		t.Fatalf("GET %s = %d %s", base, r.status, r.body)
	}
	assertJSONEqual(t, r.json(t), `{"ok":true}`)
	if fake.count() != 1 {
		t.Fatalf("каталог получил %d вызовов, want 1", fake.count())
	}

	// формы маршрутизации
	if r := f.post(base, `{}`, ""); r.status != 405 || r.detail(t) != "Method Not Allowed" {
		t.Fatalf("POST %s = %d %s; want 405 Method Not Allowed", base, r.status, r.body)
	}
	if r := f.get(base+"/plan", ""); r.status != 405 || r.detail(t) != "Method Not Allowed" {
		t.Fatalf("GET %s/plan = %d %s; want 405 Method Not Allowed", base, r.status, r.body)
	}
	if r := f.get(base+"/unknown", ""); r.status != 404 || r.detail(t) != "Not Found" {
		t.Fatalf("GET %s/unknown = %d %s; want 404 Not Found", base, r.status, r.body)
	}

	// виджет-токен не настроен → 503
	f.env["HOMEAPP_WIDGET_TOKEN"] = "short"
	if r := f.get(base, ""); r.status != 503 || r.detail(t) != "widget authentication not configured" {
		t.Fatalf("короткий widget-токен = %d %s; want 503", r.status, r.body)
	}
	if r := f.post(base+"/plan", `{"id":"ntfy","port":12586}`, ""); r.status != 503 {
		t.Fatalf("короткий widget-токен POST = %d %s; want 503", r.status, r.body)
	}
}

func TestCatalogValidationAndProxy(t *testing.T) {
	fake := &catalogFake{}
	sock := startUnixServer(t, http.HandlerFunc(fake.serve))
	f := newSocketAPI(t, catalogEnv(), sock)
	const base = "/lab/catalog"

	invalid := []struct{ target, body string }{
		{"/plan", `{"id":"ntfy","port":80}`},
		{"/plan", `{"id":"--help","port":12586}`},
		{"/plan", `{"id":"ntfy","port":12586,"command":"shell"}`},
		{"/install", `{"id":"ntfy","port":12586}`},
		{"/plan", ``},
	}
	for _, tc := range invalid {
		r := f.post(base+tc.target, tc.body, "")
		if r.status != 422 || r.detail(t) != "invalid request" {
			t.Fatalf("POST %s %s = %d %s; want 422 invalid request", tc.target, tc.body, r.status, r.body)
		}
	}
	if fake.count() != 0 {
		t.Fatalf("валидация не должна доходить до каталога: %d", fake.count())
	}

	r := f.get(base, "")
	if r.status != 200 {
		t.Fatalf("GET %s = %d %s", base, r.status, r.body)
	}
	assertJSONEqual(t, r.json(t), `{"ok":true}`)

	planBody := `{"id":"ntfy","port":12586}`
	if r := f.post(base+"/plan", planBody, ""); r.status != 200 {
		t.Fatalf("POST /plan = %d %s", r.status, r.body)
	}
	assertJSONEqual(t, r.json(t), `{"ok":true}`)

	installBody := `{"id":"ntfy","port":12586,"revision":3,"confirm":true}`
	if r := f.post(base+"/install", installBody, ""); r.status != 202 {
		t.Fatalf("POST /install = %d %s", r.status, r.body)
	}
	assertJSONEqual(t, r.json(t), `{"ok":true}`)

	domainBody := `{"id":"ntfy","dns":"news","port":12586,"active":false}`
	if r := f.post(base+"/domain", domainBody, ""); r.status != 200 {
		t.Fatalf("POST /domain = %d %s", r.status, r.body)
	}
	assertJSONEqual(t, r.json(t), `{"ok":true}`)

	methods, paths, hosts, contentTypes, bodies := fake.snapshot()
	wantPaths := []string{"/catalog", "/plan", "/install", "/domain"}
	if !reflect.DeepEqual(paths, wantPaths) {
		t.Fatalf("пути каталога = %v, want %v", paths, wantPaths)
	}
	for i := range methods {
		if methods[i] != http.MethodPost {
			t.Fatalf("метод %d = %q, want POST", i, methods[i])
		}
		if hosts[i] != "catalog" {
			t.Fatalf("Host %d = %q, want catalog", i, hosts[i])
		}
		if contentTypes[i] != "application/json" {
			t.Fatalf("Content-Type %d = %q, want application/json", i, contentTypes[i])
		}
	}
	assertJSONEqual(t, bodies[0], `{}`)
	assertJSONEqual(t, bodies[1], planBody)
	assertJSONEqual(t, bodies[2], installBody)
	assertJSONEqual(t, bodies[3], domainBody)
}

func TestCatalogUnreachableSocket(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "missing.sock")
	f := newSocketAPI(t, catalogEnv(), sock)
	cases := []struct{ method, target, body string }{
		{"GET", "/lab/catalog", ""},
		{"POST", "/lab/catalog/plan", `{"id":"ntfy","port":12586}`},
		{"POST", "/lab/catalog/install", `{"id":"ntfy","port":12586,"revision":1,"confirm":true}`},
		{"POST", "/lab/catalog/domain", `{"id":"ntfy","dns":"news","port":12586,"active":true}`},
	}
	for _, tc := range cases {
		var r *apiResponse
		if tc.method == http.MethodGet {
			r = f.get(tc.target, "")
		} else {
			r = f.post(tc.target, tc.body, "")
		}
		if r.status != 503 || r.detail(t) != "Служба каталога недоступна." {
			t.Fatalf("%s %s = %d %s; want 503 {\"detail\":\"Служба каталога недоступна.\"}", tc.method, tc.target, r.status, r.body)
		}
	}
}

func TestCatalogStrictModels(t *testing.T) {
	fake := &catalogFake{}
	sock := startUnixServer(t, http.HandlerFunc(fake.serve))
	f := newSocketAPI(t, catalogEnv(), sock)
	const base = "/lab/catalog"
	longID := strings.Repeat("a", 64)
	longDNS := strings.Repeat("d", 129)
	invalid := []struct{ target, body string }{
		// id regex ^[a-z0-9][a-z0-9-]{0,62}$
		{"/plan", `{"id":"","port":12586}`},
		{"/plan", `{"id":"Ntfy","port":12586}`},
		{"/plan", `{"id":"a_b","port":12586}`},
		{"/plan", `{"id":"ntfy\n","port":12586}`},
		{"/plan", `{"id":"` + longID + `","port":12586}`},
		{"/plan", `{"id":123,"port":12586}`},
		{"/plan", `{"Id":"ntfy","port":12586}`},
		// port 1024..65535, strict int
		{"/plan", `{"id":"ntfy","port":1023}`},
		{"/plan", `{"id":"ntfy","port":65536}`},
		{"/plan", `{"id":"ntfy","port":"12586"}`},
		{"/plan", `{"id":"ntfy","port":12586.0}`},
		{"/plan", `{"id":"ntfy","port":true}`},
		{"/plan", `{"id":"ntfy"}`},
		{"/plan", `{"port":12586}`},
		{"/plan", `{}`},
		// install: revision 0..2^52-1, confirm Literal[True]
		{"/install", `{"id":"ntfy","port":12586}`},
		{"/install", `{"id":"ntfy","port":12586,"revision":-1,"confirm":true}`},
		{"/install", `{"id":"ntfy","port":12586,"revision":4503599627370496,"confirm":true}`},
		{"/install", `{"id":"ntfy","port":12586,"revision":3,"confirm":false}`},
		{"/install", `{"id":"ntfy","port":12586,"revision":3,"confirm":1}`},
		{"/install", `{"id":"ntfy","port":12586,"revision":3,"confirm":"true"}`},
		{"/install", `{"id":"ntfy","port":12586,"revision":3.0,"confirm":true}`},
		{"/install", `{"id":"ntfy","port":12586,"revision":"3","confirm":true}`},
		{"/install", `{"id":"ntfy","port":12586,"revision":3,"confirm":true,"x":1}`},
		{"/install", `{"id":"ntfy","port":80,"revision":3,"confirm":true}`},
		// domain: dns 1..128, port 0..65535, active bool
		{"/domain", `{"id":"ntfy","dns":"","port":12586,"active":true}`},
		{"/domain", `{"id":"ntfy","dns":"` + longDNS + `","port":12586,"active":true}`},
		{"/domain", `{"id":"ntfy","dns":5,"port":12586,"active":true}`},
		{"/domain", `{"id":"ntfy","dns":"news","port":65536,"active":true}`},
		{"/domain", `{"id":"ntfy","dns":"news","port":-1,"active":true}`},
		{"/domain", `{"id":"ntfy","dns":"news","port":"12586","active":true}`},
		{"/domain", `{"id":"ntfy","dns":"news","port":12586,"active":1}`},
		{"/domain", `{"id":"ntfy","dns":"news","port":12586,"active":"true"}`},
		{"/domain", `{"id":"ntfy","dns":"news","active":true}`},
		{"/domain", `{"id":"ntfy","dns":"news","port":12586}`},
		{"/domain", `{"id":"ntfy","dns":"news","port":12586,"active":true,"x":1}`},
		{"/domain", `{"id":"Bad","dns":"news","port":12586,"active":true}`},
		{"/domain", `{}`},
	}
	for _, tc := range invalid {
		r := f.post(base+tc.target, tc.body, "")
		if r.status != 422 || r.detail(t) != "invalid request" {
			t.Errorf("POST %s %s = %d %s; want 422 invalid request", tc.target, tc.body, r.status, r.body)
		}
	}
	if fake.count() != 0 {
		t.Fatalf("невалидные модели дошли до каталога: %d", fake.count())
	}

	// не-JSON Content-Type → 422
	req, err := http.NewRequest(http.MethodPost, f.server.URL+base+"/plan",
		strings.NewReader(`{"id":"ntfy","port":12586}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+testWidgetToken)
	req.Header.Set("Content-Type", "text/plain")
	resp, err := f.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 422 {
		t.Fatalf("text/plain plan = %d, want 422", resp.StatusCode)
	}
	if fake.count() != 0 {
		t.Fatalf("text/plain тело дошло до каталога")
	}

	// допустимые граничные значения
	valid := []struct {
		target string
		body   string
		want   int
	}{
		{"/plan", `{"id":"a","port":1024}`, 200},
		{"/plan", `{"id":"` + strings.Repeat("a", 63) + `","port":65535}`, 200},
		{"/plan", `{"id":"a-b-c","port":12586}`, 200},
		{"/install", `{"id":"ntfy","port":12586,"revision":0,"confirm":true}`, 202},
		{"/install", `{"id":"ntfy","port":12586,"revision":4503599627370495,"confirm":true}`, 202},
		{"/domain", `{"id":"ntfy","dns":"` + strings.Repeat("d", 128) + `","port":0,"active":true}`, 200},
		{"/domain", `{"id":"ntfy","dns":"news","port":65535,"active":false}`, 200},
	}
	for _, tc := range valid {
		r := f.post(base+tc.target, tc.body, "")
		if r.status != tc.want {
			t.Errorf("POST %s %s = %d %s; want %d", tc.target, tc.body, r.status, r.body, tc.want)
		}
	}
	if fake.count() != len(valid) {
		t.Fatalf("каталог получил %d вызовов, want %d", fake.count(), len(valid))
	}
}

func TestCatalogErrorMapping(t *testing.T) {
	fake := &catalogFake{}
	sock := startUnixServer(t, http.HandlerFunc(fake.serve))
	f := newSocketAPI(t, catalogEnv(), sock)
	silenceLog(t)

	cases := []struct {
		name       string
		status     int
		body       string
		wantStatus int
		wantDetail string
		wantBody   string
	}{
		{"409 detail", 409, `{"detail":"Уже установлено"}`, 409, "Уже установлено", ""},
		{"422 detail", 422, `{"detail":"плохой план"}`, 422, "плохой план", ""},
		{"400 без detail", 400, `{"error":"x"}`, 400, "Ошибка каталога.", ""},
		{"404 пусто", 404, `{}`, 404, "Ошибка каталога.", ""},
		{"500 detail", 500, `{"detail":"boom"}`, 500, "boom", ""},
		{"500 пустой detail", 500, `{"detail":""}`, 500, "", `{"detail":""}`},
		{"500 detail число", 500, `{"detail":42}`, 500, "", `{"detail":42}`},
		{"500 detail null", 500, `{"detail":null}`, 500, "", `{"detail":null}`},
		{"500 не json", 500, `oops`, 503, "Служба каталога недоступна.", ""},
		{"503 не json", 503, `oops`, 503, "Служба каталога недоступна.", ""},
		{"200 не json", 200, `oops`, 503, "Служба каталога недоступна.", ""},
		{"200 trailing", 200, `{"ok":true} x`, 503, "Служба каталога недоступна.", ""},
		{"200 строка", 200, `"ok"`, 200, "", `"ok"`},
		{"200 список", 200, `[1,2]`, 200, "", `[1,2]`},
		{"200 null", 200, `null`, 200, "", `null`},
		{"200 объект", 200, `{"a":1}`, 200, "", `{"a":1}`},
		{"302 detail", 302, `{"detail":"moved"}`, 302, "moved", ""},
		{"500 список", 500, `[1]`, 500, "", "Internal Server Error\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake.setReply(func(string, any) (int, string) { return tc.status, tc.body })
			r := f.get("/lab/catalog", "")
			if r.status != tc.wantStatus {
				t.Fatalf("got status %d body %s; want %d", r.status, r.body, tc.wantStatus)
			}
			if tc.wantDetail != "" {
				if r.detail(t) != tc.wantDetail {
					t.Fatalf("detail = %q; want %q", r.detail(t), tc.wantDetail)
				}
				return
			}
			if r.body != tc.wantBody {
				t.Fatalf("body = %q; want %q", r.body, tc.wantBody)
			}
		})
	}

	// POST /install: ошибка каталога не превращается в 202
	fake.setReply(func(string, any) (int, string) { return 409, `{"detail":"уже установлено"}` })
	r := f.post("/lab/catalog/install", `{"id":"ntfy","port":12586,"revision":3,"confirm":true}`, "")
	if r.status != 409 || r.detail(t) != "уже установлено" {
		t.Fatalf("POST /install ошибка = %d %s; want 409 уже установлено", r.status, r.body)
	}
}
