package parity

// Фейковые апстримы для дифференциальной сверки homeapp (api, chat, orbit-ui).
// Каждый апстрим — httptest.Server с детерминированными ответами; запросы
// записываются (recorder), чтобы после прогона матрицы сравнить ровно то, что
// Go и Python отправили наверх (метод, путь, query, ключевые заголовки, тело).
//
// Апстримы homeapp:
//   hub    — /state (пагинация, section=summary, снимок без pages, ошибки по
//            q=hub*), /action (ok, ok:false, 409, 500 по маркерам в теле),
//            /study (catalog, read, answer; ошибки по cid:idx);
//   bridge — /hermes/*, /jobs/*, /services, /omniroute/*, /weekbackup/*,
//            /network, /host/local-ai/*, /updates/*, /modules/* (ошибки
//            400/401/404/409/422/500 и не-JSON по путям/именам);
//   orbit  — GET /api (состояние), POST /api (эхо тела + ошибки по имени
//            провайдера), GET /api/qr/* (200/400/404/409/422/500/503, text,
//            image/png, charset);
//   board  — GET /api/auth/session по значению session-token-куки;
//   hermes — SSE-поток /v1/chat/completions и /p/{profile}/… на фиксированном
//            127.0.0.1:8642 (chat.py зашивает этот адрес) со сценариями
//            (обычный поток, error-событие, пустой [DONE], мусор и т.п.).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// rawJSON — готовый JSON-фрагмент (например число с плавающей точкой
// «1767…0.5» или «…0.0»), который MarshalJSON вставляет дословно.
type rawJSON string

func (r rawJSON) MarshalJSON() ([]byte, error) { return []byte(r), nil }

// upstreamRequest — записанный запрос к фейковому апстриму.
type upstreamRequest struct {
	Method        string
	Path          string
	Query         url.Values
	Authorization string
	XHome         string
	XOrbit        string
	Origin        string
	XHomeChat     string
	XHomeOrbit    string
	ContentType   string
	Cookie        string
	Body          string
}

type recorder struct {
	mu    sync.Mutex
	items []upstreamRequest
}

func (r *recorder) add(rec upstreamRequest, body []byte) {
	rec.Body = string(body)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.items = append(r.items, rec)
}

func (r *recorder) list() []upstreamRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]upstreamRequest, len(r.items))
	copy(out, r.items)
	return out
}

func baseRecord(r *http.Request) upstreamRequest {
	return upstreamRequest{
		Method:        r.Method,
		Path:          r.URL.Path,
		Query:         r.URL.Query(),
		Authorization: r.Header.Get("Authorization"),
		XHome:         r.Header.Get("X-Home"),
		XOrbit:        r.Header.Get("X-Orbit"),
		Origin:        r.Header.Get("Origin"),
		XHomeChat:     r.Header.Get("X-Home-Chat"),
		XHomeOrbit:    r.Header.Get("X-Home-Orbit"),
		ContentType:   r.Header.Get("Content-Type"),
		Cookie:        r.Header.Get("Cookie"),
	}
}

// writeHTTPJSON — JSON-ответ апстрима (application/json, компактно).
func writeHTTPJSON(w http.ResponseWriter, status int, value any) {
	raw, err := json.Marshal(value)
	if err != nil {
		http.Error(w, "marshal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func decodeJSONBody(raw []byte) map[string]any {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil
	}
	obj, _ := value.(map[string]any)
	return obj
}

func jsonNumberInt(v any) (int64, bool) {
	number, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	if i, err := number.Int64(); err == nil {
		return i, true
	}
	f, err := number.Float64()
	if err != nil {
		return 0, false
	}
	return int64(f), true
}

func jsonText(v any) string {
	s, _ := v.(string)
	return s
}

func queryInt(q url.Values, key string, def int64) int64 {
	raw := q.Get(key)
	if raw == "" {
		return def
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return def
	}
	return n
}

func cloneObject(src map[string]any) map[string]any {
	out := make(map[string]any, len(src))
	for key, value := range src {
		out[key] = value
	}
	return out
}

// compareUpstreamLogs сравнивает журналы запросов к апстриму у Python (a) и
// Go (b): число запросов, метод, путь, query (как отсортированную строку),
// ключевые заголовки и тело (JSON — семантически, иначе побайтно).
// Content-Length не сравнивается: компактный JSON Go короче Python.
func compareUpstreamLogs(t *testing.T, name string, a, b []upstreamRequest) {
	t.Helper()
	if len(a) != len(b) {
		t.Fatalf("%s: число запросов различается: python=%d go=%d", name, len(a), len(b))
	}
	if len(a) == 0 {
		t.Fatalf("%s: ни одного запроса к апстриму — кейсы не дошли до него", name)
	}
	for i := range a {
		ra, rb := a[i], b[i]
		where := fmt.Sprintf("%s[%d] %s %s", name, i, ra.Method, ra.Path)
		diff := func(field, va, vb string) {
			if va != vb {
				t.Errorf("%s: %s различается: python=%q go=%q", where, field, va, vb)
			}
		}
		diff("метод", ra.Method, rb.Method)
		diff("путь", ra.Path, rb.Path)
		diff("query", ra.Query.Encode(), rb.Query.Encode())
		diff("Authorization", ra.Authorization, rb.Authorization)
		diff("X-Home", ra.XHome, rb.XHome)
		diff("X-Orbit", ra.XOrbit, rb.XOrbit)
		diff("Origin", ra.Origin, rb.Origin)
		diff("X-Home-Chat", ra.XHomeChat, rb.XHomeChat)
		diff("X-Home-Orbit", ra.XHomeOrbit, rb.XHomeOrbit)
		diff("Content-Type", ra.ContentType, rb.ContentType)
		diff("Cookie", ra.Cookie, rb.Cookie)
		if ra.Body == rb.Body {
			continue
		}
		va, errA := decodeBodyJSON([]byte(ra.Body))
		vb, errB := decodeBodyJSON([]byte(rb.Body))
		if errA != nil || errB != nil {
			t.Errorf("%s: тело различается: python=%q go=%q", where, ra.Body, rb.Body)
			continue
		}
		if d := jsonDiff(va, vb, "$", nil, false); d != "" {
			t.Errorf("%s: JSON-тело различается: %s\npython=%s\ngo=%s", where, d, ra.Body, rb.Body)
		}
	}
}

// --- hub -------------------------------------------------------------------

// hubFixtures — ответы фейкового hub.
type hubFixtures struct {
	State   map[string]any // GET /state по умолчанию (paged)
	Summary map[string]any // GET /state?section=summary
	Unpaged map[string]any // GET /state?page=9 (снимок без pages/page)
	Catalog map[string]any // POST /study {"op":"catalog"}
	Read    map[string]any // POST /study {"op":"read"}: "cid:idx" → контент/ошибка
}

type fakeHub struct {
	server *httptest.Server
	rec    *recorder
	token  string
	fx     hubFixtures
}

func newFakeHub(t *testing.T, token string, fx hubFixtures) *fakeHub {
	t.Helper()
	h := &fakeHub{rec: &recorder{}, token: token, fx: fx}
	h.server = httptest.NewServer(http.HandlerFunc(h.handle))
	t.Cleanup(h.server.Close)
	return h
}

func (h *fakeHub) URL() string                 { return h.server.URL }
func (h *fakeHub) requests() []upstreamRequest { return h.rec.list() }

func (h *fakeHub) handle(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	h.rec.add(baseRecord(r), raw)
	if r.Header.Get("Authorization") != "Bearer "+h.token {
		writeHTTPJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
		return
	}
	if r.Method == http.MethodPost && r.Header.Get("X-Home") != "1" {
		writeHTTPJSON(w, http.StatusForbidden, map[string]any{"error": "forbidden"})
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/state":
		h.handleState(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/action":
		h.handleAction(w, raw)
	case r.Method == http.MethodPost && r.URL.Path == "/study":
		h.handleStudy(w, raw)
	default:
		writeHTTPJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
	}
}

func (h *fakeHub) handleState(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if id := q.Get("id"); id != "" {
		// Как hub: /state?id=N отдаёт только этот пост (пагинация из одного).
		filtered := cloneObject(h.fx.State)
		posts := make([]any, 0)
		if rawPosts, ok := h.fx.State["posts"].([]any); ok {
			for _, item := range rawPosts {
				post, ok := item.(map[string]any)
				if !ok {
					continue
				}
				if fmt.Sprint(post["id"]) == id {
					posts = append(posts, post)
				}
			}
		}
		filtered["posts"] = posts
		filtered["pages"] = 1
		filtered["page"] = 1
		writeHTTPJSON(w, http.StatusOK, filtered)
		return
	}
	switch q.Get("q") {
	case "hub500":
		writeHTTPJSON(w, http.StatusInternalServerError, map[string]any{"detail": "boom"})
		return
	case "hub400":
		writeHTTPJSON(w, http.StatusBadRequest, map[string]any{"error": "bad filter"})
		return
	case "hub409":
		writeHTTPJSON(w, http.StatusConflict, map[string]any{"error": "stale"})
		return
	case "hubnotdict":
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("[1, 2, 3]"))
		return
	case "huberror":
		writeHTTPJSON(w, http.StatusOK, map[string]any{"error": "oops"})
		return
	case "hubnotjson":
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("not json"))
		return
	}
	if q.Get("section") == "summary" {
		writeHTTPJSON(w, http.StatusOK, h.fx.Summary)
		return
	}
	if q.Get("page") == "9" {
		writeHTTPJSON(w, http.StatusOK, h.fx.Unpaged)
		return
	}
	resp := cloneObject(h.fx.State)
	if page, err := strconv.Atoi(q.Get("page")); err == nil && page > 0 {
		resp["page"] = page
	}
	writeHTTPJSON(w, http.StatusOK, resp)
}

// handleAction: /action подтверждает {"ok": true}, если в теле нет маркеров
// marker-fail-confirm (ok:false), marker-not-ok (ok:1 — не bool),
// marker-stale-409 (409), marker-server-500 (500).
func (h *fakeHub) handleAction(w http.ResponseWriter, raw []byte) {
	text := string(raw)
	switch {
	case strings.Contains(text, "marker-fail-confirm"):
		writeHTTPJSON(w, http.StatusOK, map[string]any{"ok": false})
	case strings.Contains(text, "marker-not-ok"):
		writeHTTPJSON(w, http.StatusOK, map[string]any{"ok": 1})
	case strings.Contains(text, "marker-stale-409"):
		writeHTTPJSON(w, http.StatusConflict, map[string]any{"error": "stale"})
	case strings.Contains(text, "marker-server-500"):
		writeHTTPJSON(w, http.StatusInternalServerError, map[string]any{"error": "boom"})
	default:
		writeHTTPJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

func (h *fakeHub) handleStudy(w http.ResponseWriter, raw []byte) {
	body := decodeJSONBody(raw)
	op := jsonText(body["op"])
	switch op {
	case "catalog":
		writeHTTPJSON(w, http.StatusOK, h.fx.Catalog)
	case "read":
		cid, _ := jsonNumberInt(body["id"])
		idx, _ := jsonNumberInt(body["idx"])
		key := strconv.FormatInt(cid, 10) + ":" + strconv.FormatInt(idx, 10)
		if item, ok := h.fx.Read[key]; ok {
			writeHTTPJSON(w, http.StatusOK, item)
			return
		}
		writeHTTPJSON(w, http.StatusOK, map[string]any{"error": "no lesson"})
	case "answer":
		cid, _ := jsonNumberInt(body["id"])
		idx, _ := jsonNumberInt(body["idx"])
		switch idx {
		case 8:
			writeHTTPJSON(w, http.StatusOK, map[string]any{
				"answers": []any{map[string]any{"ok": false, "why": "нет", "correct": 1}},
			})
			return
		case 9:
			writeHTTPJSON(w, http.StatusOK, map[string]any{"error": "no lesson"})
			return
		}
		turn, _ := jsonNumberInt(body["turn"])
		index, _ := jsonNumberInt(body["index"])
		answer, _ := jsonNumberInt(body["answer"])
		writeHTTPJSON(w, http.StatusOK, map[string]any{
			"answers": []any{map[string]any{
				"ok":      answer == index,
				"why":     fmt.Sprintf("ответ %d (turn %d) для %d:%d", answer, turn, cid, idx),
				"correct": index,
			}},
			"score": 3,
			"due":   "2026-12-30",
		})
	default:
		writeHTTPJSON(w, http.StatusBadRequest, map[string]any{"error": "unknown op"})
	}
}

// --- lab-bridge ------------------------------------------------------------

type fakeBridge struct {
	server       *httptest.Server
	rec          *recorder
	readToken    string
	controlToken string
}

func newFakeBridge(t *testing.T, readToken, controlToken string) *fakeBridge {
	t.Helper()
	b := &fakeBridge{rec: &recorder{}, readToken: readToken, controlToken: controlToken}
	b.server = httptest.NewServer(http.HandlerFunc(b.handle))
	t.Cleanup(b.server.Close)
	return b
}

func (b *fakeBridge) URL() string                 { return b.server.URL }
func (b *fakeBridge) requests() []upstreamRequest { return b.rec.list() }

func (b *fakeBridge) handle(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	b.rec.add(baseRecord(r), raw)
	expected := b.readToken
	if r.Method == http.MethodPost {
		expected = b.controlToken
	}
	if r.Header.Get("Authorization") != "Bearer "+expected {
		writeHTTPJSON(w, http.StatusUnauthorized, map[string]any{"error": "bridge token rejected"})
		return
	}
	path := r.URL.Path
	q := r.URL.Query()
	switch {
	case r.Method == http.MethodGet && path == "/hermes/status":
		writeHTTPJSON(w, http.StatusOK, map[string]any{"status": "ok", "service": "hermes", "version": "1.2.3"})
	case r.Method == http.MethodGet && path == "/hermes/logs":
		writeHTTPJSON(w, http.StatusOK, map[string]any{
			"lines": []any{"line-1", "line-2", "строка-3"},
			"tail":  queryInt(q, "tail", 0),
		})
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/hermes/"):
		writeHTTPJSON(w, http.StatusOK, map[string]any{"ok": true, "action": strings.TrimPrefix(path, "/hermes/")})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/jobs/"):
		id := strings.TrimPrefix(path, "/jobs/")
		switch id {
		case "ffffffffffff":
			writeHTTPJSON(w, http.StatusUnauthorized, map[string]any{"error": "bridge token rejected"})
		case "eeeeeeeeeeee":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("not json"))
		case "dddddddddddd":
			writeHTTPJSON(w, http.StatusInternalServerError, map[string]any{"error": "job backend failed"})
		default:
			writeHTTPJSON(w, http.StatusOK, map[string]any{"id": id, "status": "running", "note": "сборка"})
		}
	case r.Method == http.MethodGet && path == "/services/status":
		writeHTTPJSON(w, http.StatusOK, map[string]any{"services": []any{"hermes", "hub"}, "ok": true})
	case r.Method == http.MethodGet && path == "/omniroute/status":
		writeHTTPJSON(w, http.StatusBadRequest, map[string]any{"error": "omniroute down: connection refused"})
	case r.Method == http.MethodGet && path == "/omniroute/errors":
		writeHTTPJSON(w, http.StatusOK, map[string]any{
			"errors": []any{map[string]any{"at": "2026-01-01T00:00:00Z", "message": "x"}},
			"limit":  queryInt(q, "limit", 0),
		})
	case r.Method == http.MethodGet && path == "/omniroute/new-key":
		writeHTTPJSON(w, http.StatusOK, map[string]any{"key": "***", "created": true})
	case r.Method == http.MethodPost && path == "/omniroute/keys":
		b.handleKeyCreate(w, raw)
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/omniroute/keys/"):
		id := strings.TrimPrefix(path, "/omniroute/keys/")
		if id == "00000000-0000-0000-0000-000000000000" {
			writeHTTPJSON(w, http.StatusNotFound, map[string]any{"error": "key not found"})
			return
		}
		writeHTTPJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id, "revoked": true})
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/omniroute/"):
		writeHTTPJSON(w, http.StatusOK, map[string]any{"ok": true, "action": strings.TrimPrefix(path, "/omniroute/")})
	case r.Method == http.MethodGet && path == "/weekbackup/status":
		writeHTTPJSON(w, http.StatusInternalServerError, map[string]any{"error": "backup unavailable"})
	case r.Method == http.MethodGet && path == "/weekbackup/logs":
		writeHTTPJSON(w, http.StatusOK, map[string]any{
			"logs": []any{"backup-1", "backup-2"},
			"tail": queryInt(q, "tail", 0),
		})
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/weekbackup/"):
		action := strings.TrimPrefix(path, "/weekbackup/")
		if action == "verify" {
			writeHTTPJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "verify failed: контрольная сумма не сошлась"})
			return
		}
		writeHTTPJSON(w, http.StatusOK, map[string]any{"ok": true, "action": action})
	case r.Method == http.MethodGet && path == "/network/status":
		writeHTTPJSON(w, http.StatusOK, map[string]any{"connected": true, "ssid": "home"})
	case r.Method == http.MethodGet && path == "/host/local-ai/status":
		writeHTTPJSON(w, http.StatusOK, map[string]any{"status": "up", "gpu": true})
	case r.Method == http.MethodPost && path == "/wol/local-ai":
		writeHTTPJSON(w, http.StatusOK, map[string]any{"ok": true, "woke": true})
	case r.Method == http.MethodGet && path == "/updates/status":
		writeHTTPJSON(w, http.StatusOK, map[string]any{"available": map[string]any{"hub": "1.2.3"}, "checked": true})
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/updates/") && strings.HasSuffix(path, "/fix"):
		target := strings.TrimSuffix(strings.TrimPrefix(path, "/updates/"), "/fix")
		writeHTTPJSON(w, http.StatusOK, map[string]any{"ok": true, "fix": target})
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/updates/"):
		writeHTTPJSON(w, http.StatusOK, map[string]any{"ok": true, "target": strings.TrimPrefix(path, "/updates/")})
	case r.Method == http.MethodGet && path == "/modules/status":
		writeHTTPJSON(w, http.StatusOK, map[string]any{"modules": map[string]any{"hub": "on", "orbit": "off"}, "ok": true})
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/modules/"):
		parts := strings.Split(strings.TrimPrefix(path, "/modules/"), "/")
		if len(parts) == 2 {
			writeHTTPJSON(w, http.StatusOK, map[string]any{
				"ok":     true,
				"name":   parts[0],
				"action": parts[1],
				"body":   decodeJSONBody(raw),
			})
			return
		}
		writeHTTPJSON(w, http.StatusNotFound, map[string]any{"error": "no such operation"})
	default:
		writeHTTPJSON(w, http.StatusNotFound, map[string]any{"error": "no such operation"})
	}
}

func (b *fakeBridge) handleKeyCreate(w http.ResponseWriter, raw []byte) {
	body := decodeJSONBody(raw)
	name := jsonText(body["name"])
	switch name {
	case "fail-409":
		writeHTTPJSON(w, http.StatusConflict, map[string]any{"error": "уже существует: " + strings.Repeat("я", 200)})
	case "fail-400":
		writeHTTPJSON(w, http.StatusBadRequest, map[string]any{"error": "bad name"})
	case "fail-422":
		writeHTTPJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "unprocessable"})
	case "fail-503":
		writeHTTPJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "busy"})
	case "fail-objerr":
		writeHTTPJSON(w, http.StatusConflict, map[string]any{"error": 123})
	case "fail-nullerr":
		writeHTTPJSON(w, http.StatusBadRequest, map[string]any{"error": nil})
	case "fail-nonjson":
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("oops"))
	default:
		writeHTTPJSON(w, http.StatusOK, map[string]any{
			"ok": true, "id": "11111111-2222-3333-4444-555555555555", "name": name,
		})
	}
}

// --- orbit (лабораторный прокси и orbit-ui) --------------------------------

var fakeOrbitState = map[string]any{
	"services": map[string]any{
		"docker": map[string]any{"ok": true},
		"hub":    map[string]any{"ok": true},
		"orbit":  map[string]any{"ok": true},
	},
	"users": []any{
		map[string]any{"id": 1, "name": "u-one"},
		map[string]any{"id": 5, "name": "user-five"},
	},
	"providers": []any{
		map[string]any{"id": 3, "name": "p1"},
	},
	"version": "1.0.0",
}

type fakeOrbit struct {
	server *httptest.Server
	rec    *recorder
}

func newFakeOrbit(t *testing.T) *fakeOrbit {
	t.Helper()
	o := &fakeOrbit{rec: &recorder{}}
	o.server = httptest.NewServer(http.HandlerFunc(o.handle))
	t.Cleanup(o.server.Close)
	return o
}

func (o *fakeOrbit) URL() string                 { return o.server.URL }
func (o *fakeOrbit) requests() []upstreamRequest { return o.rec.list() }

func (o *fakeOrbit) handle(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	o.rec.add(baseRecord(r), raw)
	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && path == "/api":
		writeHTTPJSON(w, http.StatusOK, fakeOrbitState)
	case r.Method == http.MethodPost && path == "/api":
		o.handleChange(w, raw)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/api/qr/"):
		o.handleQR(w, strings.TrimPrefix(path, "/api/qr/"))
	default:
		writeHTTPJSON(w, http.StatusNotFound, map[string]any{"detail": "not found"})
	}
}

func (o *fakeOrbit) handleChange(w http.ResponseWriter, raw []byte) {
	body := decodeJSONBody(raw)
	if body == nil {
		writeHTTPJSON(w, http.StatusBadRequest, map[string]any{"detail": "invalid json"})
		return
	}
	action := jsonText(body["action"])
	if action == "provider" {
		switch jsonText(body["name"]) {
		case "fail-400":
			writeHTTPJSON(w, http.StatusBadRequest, map[string]any{"detail": "bad provider"})
			return
		case "fail-409":
			writeHTTPJSON(w, http.StatusConflict, map[string]any{"detail": "provider exists"})
			return
		case "fail-503":
			writeHTTPJSON(w, http.StatusServiceUnavailable, map[string]any{"detail": "provider paused"})
			return
		case "fail-404":
			writeHTTPJSON(w, http.StatusNotFound, map[string]any{"detail": "missing"})
			return
		case "fail-500":
			writeHTTPJSON(w, http.StatusInternalServerError, map[string]any{"detail": "boom"})
			return
		case "fail-notjson":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("oops"))
			return
		}
	}
	writeHTTPJSON(w, http.StatusOK, map[string]any{"ok": true, "echo": body})
}

func (o *fakeOrbit) handleQR(w http.ResponseWriter, uid string) {
	switch uid {
	case "1":
		w.Header().Set("Content-Type", "image/png")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x01, 0x02, 0xff})
	case "2":
		writeHTTPJSON(w, http.StatusNotFound, map[string]any{"detail": "no qr"})
	case "3":
		writeHTTPJSON(w, http.StatusServiceUnavailable, map[string]any{"detail": "orbit paused"})
	case "4":
		writeHTTPJSON(w, http.StatusBadRequest, map[string]any{"detail": 123})
	case "5":
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte("conflict"))
	case "6":
		writeHTTPJSON(w, http.StatusUnprocessableEntity, map[string]any{"detail": "unprocessable"})
	case "7":
		writeHTTPJSON(w, http.StatusInternalServerError, map[string]any{"detail": "boom"})
	case "8":
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("plain qr unavailable"))
	case "9":
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"qr":"ok","note":"<&>"}`))
	default:
		writeHTTPJSON(w, http.StatusNotFound, map[string]any{"detail": "missing"})
	}
}

// --- доска Homarr (сессии chat/orbit-ui) -----------------------------------

type fakeBoard struct {
	server *httptest.Server
	rec    *recorder
	owner  string
}

func newFakeBoard(t *testing.T, owner string) *fakeBoard {
	t.Helper()
	b := &fakeBoard{rec: &recorder{}, owner: owner}
	b.server = httptest.NewServer(http.HandlerFunc(b.handle))
	t.Cleanup(b.server.Close)
	return b
}

func (b *fakeBoard) URL() string                 { return b.server.URL }
func (b *fakeBoard) requests() []upstreamRequest { return b.rec.list() }

func (b *fakeBoard) handle(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	b.rec.add(baseRecord(r), raw)
	if r.Method != http.MethodGet || r.URL.Path != "/api/auth/session" {
		writeHTTPJSON(w, http.StatusNotFound, map[string]any{"detail": "not found"})
		return
	}
	switch sessionCookieValue(r.Header.Get("Cookie")) {
	case "good-token":
		writeHTTPJSON(w, http.StatusOK, map[string]any{
			"user":    map[string]any{"id": b.owner, "name": "Owner"},
			"expires": "2027-01-01T00:00:00Z",
		})
	case "other-token":
		writeHTTPJSON(w, http.StatusOK, map[string]any{
			"user":    map[string]any{"id": "someone", "name": "Someone"},
			"expires": "2027-01-01T00:00:00Z",
		})
	case "no-user":
		writeHTTPJSON(w, http.StatusOK, map[string]any{"user": nil})
	case "empty-user":
		writeHTTPJSON(w, http.StatusOK, map[string]any{"user": map[string]any{}})
	case "str-user":
		writeHTTPJSON(w, http.StatusOK, map[string]any{"user": "str"})
	case "status500":
		writeHTTPJSON(w, http.StatusInternalServerError, map[string]any{"detail": "boom"})
	case "status500text":
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("boom"))
	case "badjson":
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("not json"))
	default:
		writeHTTPJSON(w, http.StatusOK, map[string]any{
			"user": map[string]any{"id": "not-owner"},
		})
	}
}

// sessionCookieValue — значение первой куки с ".session-token" или
// "-session-token" в имени (фильтр owner() в chat.py/orbit_ui.py).
func sessionCookieValue(header string) string {
	for _, chunk := range strings.Split(header, ";") {
		name, value, found := strings.Cut(strings.TrimSpace(chunk), "=")
		if !found {
			continue
		}
		if strings.Contains(name, ".session-token") || strings.Contains(name, "-session-token") {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// --- Hermes (SSE-поток для chat) -------------------------------------------

const fakeHermesAddr = "127.0.0.1:8642"

type fakeHermes struct {
	server *httptest.Server
	rec    *recorder
	key    string
}

// newFakeHermes поднимает фейковый Hermes на 127.0.0.1:8642: chat.py зашивает
// этот адрес строкой, поэтому подменить его можно только портом.
func newFakeHermes(t *testing.T, key string) *fakeHermes {
	t.Helper()
	h := &fakeHermes{rec: &recorder{}, key: key}
	ts := httptest.NewUnstartedServer(http.HandlerFunc(h.handle))
	listener, err := net.Listen("tcp", fakeHermesAddr)
	if err != nil {
		t.Fatalf("fake Hermes: порт %s занят (chat.py зашивает адрес 127.0.0.1:8642): %v", fakeHermesAddr, err)
	}
	ts.Listener = listener
	ts.Start()
	t.Cleanup(ts.Close)
	h.server = ts
	return h
}

func (h *fakeHermes) URL() string                 { return "http://" + fakeHermesAddr }
func (h *fakeHermes) requests() []upstreamRequest { return h.rec.list() }

func (h *fakeHermes) handle(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	h.rec.add(baseRecord(r), raw)
	validPath := r.Method == http.MethodPost &&
		(r.URL.Path == "/v1/chat/completions" ||
			(strings.HasPrefix(r.URL.Path, "/p/") && strings.HasSuffix(r.URL.Path, "/v1/chat/completions")))
	if !validPath {
		writeHTTPJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+h.key {
		writeHTTPJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
		return
	}
	body := decodeJSONBody(raw)
	model := jsonText(body["model"])
	messages, _ := body["messages"].([]any)
	firstContent := ""
	text := ""
	for i, item := range messages {
		msg, ok := item.(map[string]any)
		if !ok {
			continue
		}
		content := jsonText(msg["content"])
		if i == 0 {
			firstContent = content
		}
		text = content
	}
	if strings.Contains(text, "http-500") {
		writeHTTPJSON(w, http.StatusInternalServerError, map[string]any{"error": "hermes boom"})
		return
	}
	if strings.Contains(text, "nonstream-json") {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"не поток"}}]}`))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	line := func(s string) { _, _ = io.WriteString(w, s+"\n") }
	chunk := func(content string) {
		payload, _ := json.Marshal(map[string]any{
			"choices": []any{map[string]any{"delta": map[string]any{"content": content}}},
		})
		line("data: " + string(payload))
		line("")
	}
	switch {
	case strings.Contains(text, "error-event"):
		chunk("Часть")
		line(`data: {"error": "upstream"}`)
		line("")
		chunk("после ошибки")
		line("data: [DONE]")
	case strings.Contains(text, "empty-done"):
		line("data: [DONE]")
	case strings.Contains(text, "no-data"):
		line(": keepalive")
		line("event: ping")
		line("")
	case strings.Contains(text, "bad-json"):
		line("data: {oops")
		line("")
		line("data: [DONE]")
	case strings.Contains(text, "null-content"):
		line(`data: {"choices":[{"delta":{"content":null}}]}`)
		line(`data: {"choices":[{"delta":{"content":"после null"}}]}`)
		line("data: [DONE]")
	case strings.Contains(text, "empty-choices"):
		line(`data: {"choices":[]}`)
		line(`data: {"choices":[{"delta":{}}]}`)
		line(`data: {"choices":[{"delta":{"content":""}}]}`)
		line("data: [DONE]")
	case strings.Contains(text, "unicode-escape"):
		chunk("Привет \"мир\" \\ <tag>&")
		chunk("строка\nвторая\tтаб\b\f\r\x7f\u2028😀")
		line("data: [DONE]")
	default:
		reply := fmt.Sprintf("model=%s; n=%d; first=%s; last=%s", model, len(messages), firstContent, text)
		runes := []rune(reply)
		half := len(runes) / 2
		chunk(string(runes[:half]))
		if half < len(runes) {
			chunk(string(runes[half:]))
		}
		line("data: [DONE]")
	}
}
