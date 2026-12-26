package homeapp

// Юнит-тесты исправлений, найденных дифференциальной сверкой T20:
//   - 404/405 api без X-Content-Type-Options: nosniff (FastAPI его не шлёт);
//   - необработанный 500 chat без secure-заголовков (как в orbit-ui/Starlette);
//   - float-поля Orbit (cap/amount) на проводе как float Python («100.0»);
//   - позиция/сообщение json_invalid как у json.loads (CPython 3.14).

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestPyJSONSyntaxError(t *testing.T) {
	cases := []struct {
		body string
		pos  int
		msg  string
	}{
		{"not json", 0, "Expecting value"},
		{"nul", 0, "Expecting value"},
		{"tru", 0, "Expecting value"},
		{"trux", 0, "Expecting value"},
		{"tru e", 0, "Expecting value"},
		{"x", 0, "Expecting value"},
		{"-", 0, "Expecting value"},
		{"- 1", 0, "Expecting value"},
		{"  not json", 2, "Expecting value"},
		{"\nnot json", 1, "Expecting value"},
		{" ", 1, "Expecting value"},
		{"{", 1, "Expecting property name enclosed in double quotes"},
		{"[", 1, "Expecting value"},
		{"{\"a\": }", 6, "Expecting value"},
		{"{\"a\": ", 6, "Expecting value"},
		{"{\"a\" ", 5, "Expecting ':' delimiter"},
		{"{\"a\" 1}", 5, "Expecting ':' delimiter"},
		{"{\"a\":1,}", 6, "Illegal trailing comma before end of object"},
		{"{\"thread\": \"x\", }", 14, "Illegal trailing comma before end of object"},
		{"{\"a\": {\"b\": 1,}}", 13, "Illegal trailing comma before end of object"},
		{"[1,]", 2, "Illegal trailing comma before end of array"},
		{"{\"a\": [1,]}", 8, "Illegal trailing comma before end of array"},
		{"{\"a\":1}x", 7, "Extra data"},
		{"{\"a\":1} extra", 8, "Extra data"},
		{"01", 1, "Extra data"},
		{"nulll", 4, "Extra data"},
		{"1.", 1, "Extra data"},
		{"1e+", 1, "Extra data"},
		{"[1 2]", 3, "Expecting ',' delimiter"},
		{"[1", 2, "Expecting ',' delimiter"},
		{"[1,", 3, "Expecting value"},
		{"[01]", 2, "Expecting ',' delimiter"},
		{"[,,]", 1, "Expecting value"},
		{"{\"a\":1 \"b\":2}", 7, "Expecting ',' delimiter"},
		{"{\"a\": 1,,}", 8, "Expecting property name enclosed in double quotes"},
		{"{\"a\": 01}", 7, "Expecting ',' delimiter"},
		{"{\"a\": truex}", 10, "Expecting ',' delimiter"},
		{"{\"a\": 1.}", 7, "Expecting ',' delimiter"},
		{"{\"a\": 1e}", 7, "Expecting ',' delimiter"},
		{"{\"a\": 1e+}", 7, "Expecting ',' delimiter"},
		{"{\"a\": .5}", 6, "Expecting value"},
		{"{\"a\": +1}", 6, "Expecting value"},
		{"{\"a\": -}", 6, "Expecting value"},
		{"{\"a\": [}", 7, "Expecting value"},
		{"{\"a\": {\"b\": }}", 12, "Expecting value"},
		{"{\"a\": 1", 7, "Expecting ',' delimiter"},
		{"{\"a\": 1, ", 9, "Expecting property name enclosed in double quotes"},
		{"{\"a\": \"x", 6, "Unterminated string starting at"},
		{"\"abc", 0, "Unterminated string starting at"},
		{"\"a\nb\"", 2, "Invalid control character at"},
		{"{\"a\": \"\\q\"}", 7, "Invalid \\escape"},
		{"{\"a\": \"\\u12\"}", 8, "Invalid \\uXXXX escape"},
		{"{\"a\": \"\\u12zz\"}", 8, "Invalid \\uXXXX escape"},
		{"{\"a\": \"\\u123\"}", 8, "Invalid \\uXXXX escape"},
		{"\t\n {\n \"a\" : } ", 12, "Expecting value"},
	}
	for _, tc := range cases {
		pos, msg := pyJSONSyntaxError([]byte(tc.body))
		if pos != tc.pos || msg != tc.msg {
			t.Errorf("pyJSONSyntaxError(%q) = (%d, %q), want (%d, %q)", tc.body, pos, msg, tc.pos, tc.msg)
		}
	}
}

func TestErrorResponsesWithoutNosniff(t *testing.T) {
	handler, err := NewAPI(Config{Env: func(string) string { return "" }})
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	client := &http.Client{Transport: &http.Transport{Proxy: nil}}

	do := func(method, path string, wantStatus int, wantBody string) {
		t.Helper()
		req, err := http.NewRequest(method, server.URL+path, nil)
		if err != nil {
			t.Fatalf("request %s %s: %v", method, path, err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != wantStatus {
			t.Errorf("%s %s: статус %d, want %d", method, path, resp.StatusCode, wantStatus)
		}
		if string(body) != wantBody {
			t.Errorf("%s %s: тело %q, want %q", method, path, body, wantBody)
		}
		if got := resp.Header.Get("X-Content-Type-Options"); got != "" {
			t.Errorf("%s %s: X-Content-Type-Options=%q, FastAPI его не шлёт", method, path, got)
		}
		if got := resp.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("%s %s: Content-Type=%q", method, path, got)
		}
	}
	do("GET", "/health", 200, `{"ok":true}`)
	do("GET", "/nope", 404, `{"detail":"Not Found"}`)
	do("POST", "/health", 405, `{"detail":"Method Not Allowed"}`)
	do("GET", "/studio/nope", 404, `{"detail":"Not Found"}`)
}

func TestChatUnhandled500WithoutSecureHeaders(t *testing.T) {
	board := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Header.Get("Cookie") {
		case "x.session-token=good":
			_, _ = w.Write([]byte(`{"user":{"id":"owner"}}`))
		default:
			_, _ = w.Write([]byte(`{"user":"str"}`))
		}
	}))
	defer board.Close()
	env := map[string]string{
		"CHAT_OWNER": "owner",
		"CHAT_DB":    t.TempDir() + "/chat.sqlite",
		"CHAT_KEY":   "k",
	}
	web := fstest.MapFS{
		"web/chat.html": &fstest.MapFile{Data: []byte("<!doctype html><title>chat</title>")},
		"web/client.js": &fstest.MapFile{Data: []byte("console.log(1)")},
	}
	handler, err := NewChat(Config{
		Env:      func(key string) string { return env[key] },
		Web:      web,
		BaseURLs: map[string]string{"board": board.URL},
	})
	if err != nil {
		t.Fatalf("NewChat: %v", err)
	}

	call := func(cookie string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "http://192.168.1.100/", nil)
		req.Header.Set("Cookie", cookie)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// Позитивный якорь: владелец — 200 и secure-заголовки на месте.
	ok := call("x.session-token=good")
	if ok.Code != 200 {
		t.Fatalf("GET / владелец: статус %d, тело %q", ok.Code, ok.Body.String())
	}
	if ok.Header().Get("Content-Security-Policy") == "" || ok.Header().Get("Cache-Control") != "private, no-store" {
		t.Errorf("GET / владелец: пропали secure-заголовки: %v", ok.Header())
	}

	// user не объект: AttributeError в owner() → необработанный 500 текстом,
	// ServerErrorMiddleware снаружи secure-middleware — secure-заголовков нет.
	bad := call("x.session-token=bad")
	if bad.Code != 500 {
		t.Fatalf("GET / user:str: статус %d, want 500 (тело %q)", bad.Code, bad.Body.String())
	}
	if bad.Body.String() != "Internal Server Error" {
		t.Errorf("GET / user:str: тело %q", bad.Body.String())
	}
	for _, key := range []string{"Cache-Control", "Referrer-Policy", "Content-Security-Policy"} {
		if got := bad.Header().Get(key); got != "" {
			t.Errorf("GET / user:str: %s=%q, у необработанного 500 secure-заголовков нет", key, got)
		}
	}
}

func TestPyFloatWire(t *testing.T) {
	cases := []struct {
		value pyFloat
		want  string
	}{
		{0, "0.0"},
		{100, "100.0"},
		{2.5, "2.5"},
		{0.5, "0.5"},
		{1000000, "1000000.0"},
		{10000000, "10000000.0"},
	}
	for _, tc := range cases {
		raw, err := json.Marshal(tc.value)
		if err != nil {
			t.Errorf("marshal %v: %v", float64(tc.value), err)
			continue
		}
		if string(raw) != tc.want {
			t.Errorf("marshal %v = %s, want %s", float64(tc.value), raw, tc.want)
		}
	}
	if _, err := json.Marshal(pyFloat(math.Inf(1))); err == nil {
		t.Errorf("pyFloat(+Inf) должен отклоняться")
	}
	// Дефолт 0 у float-поля pydantic (validate_default=False): не передан —
	// целое 0, передан (даже 0) — float.
	for _, tc := range []struct {
		value pyFloatDefault
		want  string
	}{
		{pyFloatDefault{}, "0"},
		{pyFloatDefault{Set: true, Value: 0}, "0.0"},
		{pyFloatDefault{Set: true, Value: 100}, "100.0"},
		{pyFloatDefault{Set: true, Value: 2.5}, "2.5"},
	} {
		raw, err := json.Marshal(tc.value)
		if err != nil {
			t.Errorf("marshal pyFloatDefault %+v: %v", tc.value, err)
			continue
		}
		if string(raw) != tc.want {
			t.Errorf("marshal pyFloatDefault %+v = %s, want %s", tc.value, raw, tc.want)
		}
	}
	// Поля float pydantic-моделей Orbit на проводе как float Python.
	for _, payload := range []any{
		orbitProviderPayload{Action: "provider", Name: "p", Data: "12345", Mode: "auto", Priority: 1, Cap: pyFloatDefault{Set: true, Value: 100}},
		orbitProviderEditPayload{Action: "edit", PID: 3, Priority: 5, Cap: pyFloatDefault{Set: true, Value: 2}},
		orbitUsagePayload{Action: "usage", UID: 1, PID: 2, Cap: 5},
		orbitChange{Action: "refresh", Cap: pyFloatDefault{Set: true, Value: 10}},
	} {
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal %#v: %v", payload, err)
		}
		if idx := bytes.Index(raw, []byte(`"cap":`)); idx < 0 {
			t.Errorf("marshal %#v: нет cap: %s", payload, raw)
		} else {
			rest := raw[idx+len(`"cap":`):]
			end := bytes.IndexAny(rest, ",}")
			field := string(rest[:end])
			if !strings.Contains(field, ".") {
				t.Errorf("marshal %#v: cap=%s без дробной части (Python шлёт float)", payload, field)
			}
		}
	}
	// Незаданный cap (дефолт pydantic) уходит целым 0, как в эталоне.
	raw, err := json.Marshal(orbitChange{Action: "refresh"})
	if err != nil {
		t.Fatalf("marshal orbitChange: %v", err)
	}
	if !bytes.Contains(raw, []byte(`"cap":0`)) || bytes.Contains(raw, []byte(`"cap":0.`)) {
		t.Errorf("orbitChange без cap: %s, ожидалось \"cap\":0 (дефолт pydantic — int)", raw)
	}
}
