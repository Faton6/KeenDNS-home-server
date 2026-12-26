package homeapp

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// --- Общие вспомогательные средства Task 16 ---

// labCall — запись вызова фейкового lab-bridge или orbit.
type labCall struct {
	method      string
	url         string
	auth        string
	contentType string
	body        string
	xOrbit      string
}

// labFake — httptest-заглушка lab-bridge/orbit: пишет вызовы и отвечает
// через reply (по умолчанию 200 {"ok":true}).
type labFake struct {
	mu    sync.Mutex
	calls []labCall
	reply func(call labCall, index int, body any) (int, string)
}

func (f *labFake) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var decoded any
	if len(raw) > 0 {
		if value, err := decodeAnyJSON(raw); err == nil {
			decoded = value
		}
	}
	call := labCall{
		method:      r.Method,
		url:         "http://" + r.Host + r.URL.RequestURI(),
		auth:        r.Header.Get("Authorization"),
		contentType: r.Header.Get("Content-Type"),
		body:        string(raw),
		xOrbit:      r.Header.Get("X-Orbit"),
	}
	f.mu.Lock()
	index := len(f.calls)
	f.calls = append(f.calls, call)
	reply := f.reply
	f.mu.Unlock()
	status, text := http.StatusOK, `{"ok":true}`
	if reply != nil {
		status, text = reply(call, index, decoded)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, text)
}

func (f *labFake) snapshot() []labCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]labCall(nil), f.calls...)
}

func (f *labFake) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *labFake) setReply(fn func(call labCall, index int, body any) (int, string)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reply = fn
}

func newLabFixture(t *testing.T, bridge, orbit *labFake, overrides map[string]string) *apiFixture {
	t.Helper()
	f := newRawAPI(t, func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}, nil)
	if bridge != nil {
		srv := httptest.NewServer(http.HandlerFunc(bridge.serve))
		t.Cleanup(srv.Close)
		f.env["LAB_URL"] = srv.URL
		f.env["LAB_TOKEN_READ"] = strings.Repeat("r", 40)
		f.env["LAB_TOKEN_CONTROL"] = strings.Repeat("c", 40)
	}
	if orbit != nil {
		srv := httptest.NewServer(http.HandlerFunc(orbit.serve))
		t.Cleanup(srv.Close)
		f.env["ORBIT_URL"] = srv.URL
	}
	for key, value := range overrides {
		if value == "" {
			delete(f.env, key)
		} else {
			f.env[key] = value
		}
	}
	return f
}

func closedURL(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close()
	return url
}

func decodeCallBody(t *testing.T, call labCall) any {
	t.Helper()
	if call.body == "" {
		t.Fatalf("вызов %s %s без тела", call.method, call.url)
	}
	value, err := decodeAnyJSON([]byte(call.body))
	if err != nil {
		t.Fatalf("тело %q: %v", call.body, err)
	}
	return value
}

func assertCallJSON(t *testing.T, call labCall, want string) {
	t.Helper()
	assertJSONEqual(t, decodeCallBody(t, call), want)
}

func findCall(t *testing.T, calls []labCall, method, url string) labCall {
	t.Helper()
	for _, call := range calls {
		if call.method == method && call.url == url {
			return call
		}
	}
	t.Fatalf("нет вызова %s %s среди %+v", method, url, calls)
	return labCall{}
}

func assertCallCount(t *testing.T, fake *labFake, want int) {
	t.Helper()
	if got := fake.count(); got != want {
		t.Fatalf("вызовов апстрима = %d, want %d", got, want)
	}
}

// --- Порт homeapp/tests/test_lab.py (8 тестов) ---

func TestLabRequiresWidgetToken(t *testing.T) {
	bridge := &labFake{}
	f := newLabFixture(t, bridge, nil, nil)
	if r := f.get("/lab/hermes/status", "-"); r.status != 401 || r.detail(t) != "unauthorized" {
		t.Fatalf("без токена = %d %s; want 401 unauthorized", r.status, r.body)
	}
	if r := f.get("/lab/hermes/status", "Bearer nope"); r.status != 401 || r.detail(t) != "unauthorized" {
		t.Fatalf("неверный токен = %d %s; want 401 unauthorized", r.status, r.body)
	}
	assertCallCount(t, bridge, 0)
}

func TestLabStatusProxy(t *testing.T) {
	bridge := &labFake{reply: func(labCall, int, any) (int, string) {
		return 200, `{"unit":{"active":"active"},"profiles":["prog"]}`
	}}
	f := newLabFixture(t, bridge, nil, nil)
	r := f.get("/lab/hermes/status", "")
	if r.status != 200 {
		t.Fatalf("GET /lab/hermes/status = %d %s", r.status, r.body)
	}
	profiles := mustArr(t, mustObj(t, r.json(t))["profiles"])
	if len(profiles) != 1 || mustStr(t, profiles[0]) != "prog" {
		t.Fatalf("profiles = %v, want [prog]", profiles)
	}
	calls := bridge.snapshot()
	if len(calls) != 1 {
		t.Fatalf("вызовов bridge = %d, want 1", len(calls))
	}
	if calls[0].method != http.MethodGet {
		t.Fatalf("метод = %q, want GET", calls[0].method)
	}
	if calls[0].auth != "Bearer "+strings.Repeat("r", 40) {
		t.Fatalf("Authorization = %q", calls[0].auth)
	}
	if want := f.env["LAB_URL"] + "/hermes/status"; calls[0].url != want {
		t.Fatalf("url = %q, want %q", calls[0].url, want)
	}
}

func TestLabActionValidation(t *testing.T) {
	bridge := &labFake{}
	f := newLabFixture(t, bridge, nil, nil)
	if r := f.post("/lab/hermes/delete", "", ""); r.status != 422 || r.detail(t) != "unsupported action" {
		t.Fatalf("POST /lab/hermes/delete = %d %s; want 422 unsupported action", r.status, r.body)
	}
	f.env["HOMEAPP_OWNER_WRITES"] = "0"
	if r := f.post("/lab/hermes/restart", "", ""); r.status != 403 || r.detail(t) != "read-only" {
		t.Fatalf("read-only restart = %d %s; want 403 read-only", r.status, r.body)
	}
	if r := f.get("/lab/jobs/zzz", ""); r.status != 422 || r.detail(t) != "invalid job id" {
		t.Fatalf("GET /lab/jobs/zzz = %d %s; want 422 invalid job id", r.status, r.body)
	}
	assertCallCount(t, bridge, 0)
}

func TestOrbitUserWithCatalogReference(t *testing.T) {
	ref := strings.Repeat("ab", 16)
	orbit := &labFake{reply: func(call labCall, index int, body any) (int, string) {
		if index == 0 {
			return 200, `{"ok":true}`
		}
		return 409, `{"ok":false}`
	}}
	f := newLabFixture(t, nil, orbit, nil)
	payload := `{"name":"Alias","trusted_ref":"` + ref + `"}`
	if r := f.post("/lab/orbit/users", payload, "-"); r.status != 401 || r.detail(t) != "unauthorized" {
		t.Fatalf("без токена = %d %s; want 401 unauthorized", r.status, r.body)
	}
	if r := f.post("/lab/orbit/users", payload, ""); r.status != 200 {
		t.Fatalf("POST /lab/orbit/users = %d %s", r.status, r.body)
	}
	if r := f.post("/lab/orbit/users", payload, ""); r.status != 409 || r.detail(t) != "orbit rejected the change" {
		t.Fatalf("повторный POST = %d %s; want 409 orbit rejected the change", r.status, r.body)
	}
	calls := orbit.snapshot()
	if len(calls) != 2 {
		t.Fatalf("вызовов orbit = %d, want 2", len(calls))
	}
	for i, call := range calls {
		if call.method != http.MethodPost || call.url != f.env["ORBIT_URL"]+"/api" {
			t.Fatalf("вызов %d = %s %s; want POST %s/api", i, call.method, call.url, f.env["ORBIT_URL"])
		}
		if call.xOrbit != "1" {
			t.Fatalf("вызов %d: X-Orbit = %q, want 1", i, call.xOrbit)
		}
		if call.contentType != "application/json" {
			t.Fatalf("вызов %d: Content-Type = %q, want application/json", i, call.contentType)
		}
	}
	assertCallJSON(t, calls[0], `{"action":"user","data":"","name":"Alias","trusted_ref":"`+ref+`"}`)
}

func TestLabJobIDValidation(t *testing.T) {
	bridge := &labFake{}
	f := newLabFixture(t, bridge, nil, nil)
	if r := f.get("/lab/jobs/abc", ""); r.status != 422 || r.detail(t) != "invalid job id" {
		t.Fatalf("GET /lab/jobs/abc = %d %s; want 422 invalid job id", r.status, r.body)
	}
	assertCallCount(t, bridge, 0)
	jobID := strings.Repeat("a", 12)
	if r := f.get("/lab/jobs/"+jobID, ""); r.status != 200 {
		t.Fatalf("GET /lab/jobs/%s = %d %s", jobID, r.status, r.body)
	}
	calls := bridge.snapshot()
	if len(calls) != 1 || calls[0].url != f.env["LAB_URL"]+"/jobs/"+jobID {
		t.Fatalf("calls = %+v", calls)
	}
	if calls[0].auth != "Bearer "+strings.Repeat("r", 40) {
		t.Fatalf("Authorization = %q", calls[0].auth)
	}
}

func TestUpdatesEndpoints(t *testing.T) {
	bridge := &labFake{reply: func(call labCall, _ int, _ any) (int, string) {
		if call.method == http.MethodPost {
			return 202, `{"job_id":"aaaaaaaaaaaa","state":"running","action":"update/hub"}`
		}
		return 200, `{"targets":[],"fix":null,"fix_enabled":true}`
	}}
	f := newLabFixture(t, bridge, nil, nil)
	r := f.get("/lab/updates/status", "")
	if r.status != 200 || !mustBool(t, mustObj(t, r.json(t))["fix_enabled"]) {
		t.Fatalf("GET /lab/updates/status = %d %s", r.status, r.body)
	}
	post := f.post("/lab/updates/hub", "", "")
	if post.status != 202 {
		t.Fatalf("POST /lab/updates/hub = %d %s", post.status, post.body)
	}
	assertJSONEqual(t, post.json(t), `{"job_id":"aaaaaaaaaaaa","state":"running","action":"update/hub"}`)
	if r := f.post("/lab/updates/hub/fix", "", ""); r.status != 202 {
		t.Fatalf("POST /lab/updates/hub/fix = %d %s", r.status, r.body)
	}
	if r := f.post("/lab/updates/evil", "", ""); r.status != 422 || r.detail(t) != "unsupported target" {
		t.Fatalf("POST /lab/updates/evil = %d %s; want 422 unsupported target", r.status, r.body)
	}
	if r := f.post("/lab/updates/evil/fix", "", ""); r.status != 422 || r.detail(t) != "unsupported target" {
		t.Fatalf("POST /lab/updates/evil/fix = %d %s; want 422 unsupported target", r.status, r.body)
	}
	calls := bridge.snapshot()
	if len(calls) != 3 {
		t.Fatalf("вызовов bridge = %d, want 3: %+v", len(calls), calls)
	}
	base := f.env["LAB_URL"]
	if calls[0].method != http.MethodGet || calls[0].url != base+"/updates/status" {
		t.Fatalf("вызов 0 = %+v", calls[0])
	}
	if calls[1].method != http.MethodPost || calls[1].url != base+"/updates/hub" {
		t.Fatalf("вызов 1 = %+v", calls[1])
	}
	if calls[2].method != http.MethodPost || calls[2].url != base+"/updates/hub/fix" {
		t.Fatalf("вызов 2 = %+v", calls[2])
	}
	if calls[1].auth != "Bearer "+strings.Repeat("c", 40) || calls[2].auth != "Bearer "+strings.Repeat("c", 40) {
		t.Fatalf("POST /updates должен идти с LAB_TOKEN_CONTROL: %+v", calls)
	}
}

func TestModulesEndpoints(t *testing.T) {
	bridge := &labFake{reply: func(call labCall, _ int, _ any) (int, string) {
		if call.method == http.MethodPost {
			return 200, `{"ok":true,"name":"orbit","state":"on"}`
		}
		return 200, `{"ok":true,"modules":[],"always_on":[{"name":"immich"}]}`
	}}
	f := newLabFixture(t, bridge, nil, nil)
	r := f.get("/lab/modules/status", "")
	if r.status != 200 || !mustBool(t, mustObj(t, r.json(t))["ok"]) {
		t.Fatalf("GET /lab/modules/status = %d %s", r.status, r.body)
	}
	if r := f.post("/lab/modules/orbit/on", `{"hours":2,"days":1}`, ""); r.status != 200 {
		t.Fatalf("POST /lab/modules/orbit/on = %d %s", r.status, r.body)
	}
	if r := f.post("/lab/modules/orbit/off", "", ""); r.status != 200 {
		t.Fatalf("POST /lab/modules/orbit/off = %d %s", r.status, r.body)
	}
	if r := f.post("/lab/modules/orbit/on", `{"hours":0,"days":0}`, ""); r.status != 200 {
		t.Fatalf("POST /lab/modules/orbit/on 0/0 = %d %s", r.status, r.body)
	}

	base := f.env["LAB_URL"]
	calls := bridge.snapshot()
	on := findCall(t, calls, http.MethodPost, base+"/modules/orbit/on")
	if on.contentType != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", on.contentType)
	}
	assertCallJSON(t, on, `{"hours":2,"days":1}`)
	off := findCall(t, calls, http.MethodPost, base+"/modules/orbit/off")
	assertCallJSON(t, off, `{}`)

	if r := f.post("/lab/modules/immich/off", "", ""); r.status != 422 || r.detail(t) != "unsupported module" {
		t.Fatalf("POST /lab/modules/immich/off = %d %s; want 422 unsupported module", r.status, r.body)
	}
	if r := f.post("/lab/modules/evil/on", "", ""); r.status != 422 || r.detail(t) != "unsupported module" {
		t.Fatalf("POST /lab/modules/evil/on = %d %s; want 422 unsupported module", r.status, r.body)
	}
	if r := f.post("/lab/modules/orbit/explode", "", ""); r.status != 422 || r.detail(t) != "unsupported action" {
		t.Fatalf("POST /lab/modules/orbit/explode = %d %s; want 422 unsupported action", r.status, r.body)
	}
	if r := f.post("/lab/modules/orbit/on", `{"hours":999}`, ""); r.status != 422 || r.detail(t) != "invalid request" {
		t.Fatalf("POST hours 999 = %d %s; want 422 invalid request", r.status, r.body)
	}
	if r := f.post("/lab/modules/orbit/on", `{"bogus":1}`, ""); r.status != 422 || r.detail(t) != "invalid request" {
		t.Fatalf("POST bogus = %d %s; want 422 invalid request", r.status, r.body)
	}
	assertCallCount(t, bridge, 4)
}

func TestNetworkStatusProxy(t *testing.T) {
	bridge := &labFake{reply: func(labCall, int, any) (int, string) {
		return 200, `{"ok":true,"gateway":{"ip":"192.168.1.1","ok":true,"rtt_ms":1.0},"clients":[],"count":0}`
	}}
	f := newLabFixture(t, bridge, nil, nil)
	r := f.get("/lab/network/status", "")
	if r.status != 200 || !mustBool(t, mustObj(t, r.json(t))["ok"]) {
		t.Fatalf("GET /lab/network/status = %d %s", r.status, r.body)
	}
	calls := bridge.snapshot()
	if len(calls) != 1 || calls[0].method != http.MethodGet || calls[0].url != f.env["LAB_URL"]+"/network/status" {
		t.Fatalf("calls = %+v", calls)
	}
}

// --- Новые тесты Task 16 (Review Focus 1 и строгая модель OrbitChange) ---

func TestModulesPostWithoutBodySendsEmptyObject(t *testing.T) {
	bridge := &labFake{}
	f := newLabFixture(t, bridge, nil, nil)
	r := f.post("/lab/modules/hub/on", "", "")
	if r.status != 200 {
		t.Fatalf("POST /lab/modules/hub/on без тела = %d %s; want 200", r.status, r.body)
	}
	calls := bridge.snapshot()
	if len(calls) != 1 {
		t.Fatalf("вызовов bridge = %d, want 1", len(calls))
	}
	base := f.env["LAB_URL"]
	if calls[0].method != http.MethodPost || calls[0].url != base+"/modules/hub/on" {
		t.Fatalf("вызов = %s %s", calls[0].method, calls[0].url)
	}
	if calls[0].contentType != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", calls[0].contentType)
	}
	if calls[0].auth != "Bearer "+strings.Repeat("c", 40) {
		t.Fatalf("Authorization = %q", calls[0].auth)
	}
	assertCallJSON(t, calls[0], `{}`)
}

func TestOrbitChangeRejectsUnknownField(t *testing.T) {
	orbit := &labFake{}
	f := newLabFixture(t, nil, orbit, nil)
	r := f.post("/lab/orbit/change", `{"action":"refresh","bogus":1}`, "")
	if r.status != 422 || r.detail(t) != "invalid request" {
		t.Fatalf("POST /lab/orbit/change с лишним полем = %d %s; want 422 invalid request", r.status, r.body)
	}
	assertCallCount(t, orbit, 0)
}

// --- Дополнительные тесты Task 16 ---

func TestLabBridgeConfigAndTokens(t *testing.T) {
	bridge := &labFake{}
	f := newLabFixture(t, bridge, nil, nil)
	base := f.env["LAB_URL"]

	f.env["LAB_URL"] = ""
	if r := f.get("/lab/services", ""); r.status != 503 || r.detail(t) != "lab bridge is not configured" {
		t.Fatalf("без LAB_URL = %d %s; want 503", r.status, r.body)
	}
	f.env["LAB_URL"] = base + "/" // rstrip("/") в _bridge
	f.env["LAB_TOKEN_READ"] = strings.Repeat("r", 31)
	if r := f.get("/lab/services", ""); r.status != 503 || r.detail(t) != "lab bridge is not configured" {
		t.Fatalf("короткий LAB_TOKEN_READ = %d %s; want 503", r.status, r.body)
	}
	f.env["LAB_TOKEN_READ"] = strings.Repeat("r", 40)
	f.env["LAB_TOKEN_CONTROL"] = strings.Repeat("c", 31)
	if r := f.post("/lab/hermes/restart", "", ""); r.status != 503 || r.detail(t) != "lab bridge is not configured" {
		t.Fatalf("короткий LAB_TOKEN_CONTROL = %d %s; want 503", r.status, r.body)
	}
	f.env["LAB_TOKEN_CONTROL"] = strings.Repeat("c", 40)

	if r := f.get("/lab/services", ""); r.status != 200 {
		t.Fatalf("GET /lab/services = %d %s", r.status, r.body)
	}
	if r := f.post("/lab/hermes/restart", "", ""); r.status != 202 {
		t.Fatalf("POST /lab/hermes/restart = %d %s", r.status, r.body)
	}
	calls := bridge.snapshot()
	if len(calls) != 2 {
		t.Fatalf("вызовов bridge = %d, want 2", len(calls))
	}
	if calls[0].url != base+"/services/status" {
		t.Fatalf("url = %q, want %q (без двойного слэша)", calls[0].url, base+"/services/status")
	}
	if calls[0].auth != "Bearer "+strings.Repeat("r", 40) {
		t.Fatalf("GET Authorization = %q, want LAB_TOKEN_READ", calls[0].auth)
	}
	if calls[1].url != base+"/hermes/restart" || calls[1].auth != "Bearer "+strings.Repeat("c", 40) {
		t.Fatalf("POST вызов = %+v, want CONTROL token", calls[1])
	}
	if calls[1].contentType != "" || calls[1].body != "" {
		t.Fatalf("POST без тела не должен слать Content-Type/тело: %+v", calls[1])
	}
}

func TestLabQueryValidationAndForwarding(t *testing.T) {
	bridge := &labFake{}
	f := newLabFixture(t, bridge, nil, nil)
	base := f.env["LAB_URL"]
	cases := []struct {
		target string
		want   int
		url    string
	}{
		{"/lab/hermes/logs", 200, base + "/hermes/logs?tail=100"},
		{"/lab/hermes/logs?tail=1", 200, base + "/hermes/logs?tail=1"},
		{"/lab/hermes/logs?tail=100", 200, base + "/hermes/logs?tail=100"},
		{"/lab/hermes/logs?tail=5&tail=7", 200, base + "/hermes/logs?tail=7"},
		{"/lab/hermes/logs?tail=0", 422, ""},
		{"/lab/hermes/logs?tail=101", 422, ""},
		{"/lab/hermes/logs?tail=abc", 422, ""},
		{"/lab/hermes/logs?tail=", 422, ""},
		{"/lab/hermes/logs?tail=1.5", 422, ""},
		{"/lab/hermes/logs?tail=-1", 422, ""},
		{"/lab/weekbackup/logs", 200, base + "/weekbackup/logs?tail=40"},
		{"/lab/weekbackup/logs?tail=100", 200, base + "/weekbackup/logs?tail=100"},
		{"/lab/weekbackup/logs?tail=101", 422, ""},
		{"/lab/omniroute/errors", 200, base + "/omniroute/errors?limit=20"},
		{"/lab/omniroute/errors?limit=50", 200, base + "/omniroute/errors?limit=50"},
		{"/lab/omniroute/errors?limit=51", 422, ""},
		{"/lab/omniroute/errors?limit=0", 422, ""},
	}
	for _, tc := range cases {
		before := bridge.count()
		r := f.get(tc.target, "")
		if r.status != tc.want {
			t.Fatalf("GET %s = %d %s; want %d", tc.target, r.status, r.body, tc.want)
		}
		if tc.want == 422 {
			if r.detail(t) != "invalid request" {
				t.Fatalf("GET %s detail = %q, want invalid request", tc.target, r.detail(t))
			}
			if bridge.count() != before {
				t.Fatalf("GET %s дошёл до bridge", tc.target)
			}
			continue
		}
		calls := bridge.snapshot()
		if len(calls) != before+1 {
			t.Fatalf("GET %s: вызовов bridge = %d, want %d", tc.target, len(calls), before+1)
		}
		if last := calls[len(calls)-1]; last.url != tc.url {
			t.Fatalf("GET %s → %s, want %s", tc.target, last.url, tc.url)
		}
	}
}

func TestLabActionEndpoints(t *testing.T) {
	bridge := &labFake{}
	f := newLabFixture(t, bridge, nil, nil)
	base := f.env["LAB_URL"]
	ok := []struct {
		method   string
		target   string
		backPath string
		want     int
	}{
		{"GET", "/lab/services", "/services/status", 200},
		{"GET", "/lab/omniroute/status", "/omniroute/status", 200},
		{"GET", "/lab/omniroute/new-key", "/omniroute/new-key", 200},
		{"GET", "/lab/weekbackup/status", "/weekbackup/status", 200},
		{"GET", "/lab/local-ai/status", "/host/local-ai/status", 200},
		{"POST", "/lab/hermes/start", "/hermes/start", 202},
		{"POST", "/lab/hermes/stop", "/hermes/stop", 202},
		{"POST", "/lab/hermes/restart", "/hermes/restart", 202},
		{"POST", "/lab/omniroute/start", "/omniroute/start", 202},
		{"POST", "/lab/omniroute/restart", "/omniroute/restart", 202},
		{"POST", "/lab/weekbackup/local", "/weekbackup/local", 202},
		{"POST", "/lab/weekbackup/cloud", "/weekbackup/cloud", 202},
		{"POST", "/lab/weekbackup/verify", "/weekbackup/verify", 202},
		{"POST", "/lab/local-ai/wol", "/wol/local-ai", 202},
	}
	for _, tc := range ok {
		var r *apiResponse
		if tc.method == "GET" {
			r = f.get(tc.target, "")
		} else {
			r = f.post(tc.target, "", "")
		}
		if r.status != tc.want {
			t.Fatalf("%s %s = %d %s; want %d", tc.method, tc.target, r.status, r.body, tc.want)
		}
	}
	calls := bridge.snapshot()
	if len(calls) != len(ok) {
		t.Fatalf("вызовов bridge = %d, want %d", len(calls), len(ok))
	}
	control := "Bearer " + strings.Repeat("c", 40)
	read := "Bearer " + strings.Repeat("r", 40)
	for i, tc := range ok {
		if calls[i].method != tc.method || calls[i].url != base+tc.backPath {
			t.Fatalf("вызов %d = %s %s; want %s %s", i, calls[i].method, calls[i].url, tc.method, base+tc.backPath)
		}
		if tc.method == "POST" {
			if calls[i].auth != control {
				t.Fatalf("вызов %d Authorization = %q, want CONTROL token", i, calls[i].auth)
			}
			if calls[i].body != "" {
				t.Fatalf("вызов %d: POST без тела прислал %q", i, calls[i].body)
			}
		} else if calls[i].auth != read {
			t.Fatalf("вызов %d Authorization = %q, want READ token", i, calls[i].auth)
		}
	}
	for _, target := range []string{"/lab/hermes/pause", "/lab/omniroute/delete", "/lab/weekbackup/restore"} {
		r := f.post(target, "", "")
		if r.status != 422 || r.detail(t) != "unsupported action" {
			t.Fatalf("POST %s = %d %s; want 422 unsupported action", target, r.status, r.body)
		}
	}
	if bridge.count() != len(ok) {
		t.Fatalf("невалидные действия дошли до bridge: %d", bridge.count())
	}
}

func TestOmnirouteKeys(t *testing.T) {
	bridge := &labFake{}
	f := newLabFixture(t, bridge, nil, nil)
	base := f.env["LAB_URL"]
	r := f.post("/lab/omniroute/keys", `{"name":"  my key_-1  "}`, "")
	if r.status != 201 {
		t.Fatalf("POST /lab/omniroute/keys = %d %s; want 201", r.status, r.body)
	}
	calls := bridge.snapshot()
	if len(calls) != 1 || calls[0].method != http.MethodPost || calls[0].url != base+"/omniroute/keys" {
		t.Fatalf("calls = %+v", calls)
	}
	if calls[0].auth != "Bearer "+strings.Repeat("c", 40) {
		t.Fatalf("Authorization = %q, want CONTROL token", calls[0].auth)
	}
	assertCallJSON(t, calls[0], `{"name":"my key_-1"}`)

	// словарь принимает лишние поля, но наверх уходит только name
	if r := f.post("/lab/omniroute/keys", `{"name":"ok","extra":1}`, ""); r.status != 201 {
		t.Fatalf("POST с лишним полем = %d %s; want 201", r.status, r.body)
	}
	assertCallJSON(t, bridge.snapshot()[1], `{"name":"ok"}`)

	bad := []struct{ body, detail string }{
		{``, "invalid request"},
		{`null`, "invalid request"},
		{`[]`, "invalid request"},
		{`{}`, "invalid key name"},
		{`{"name":""}`, "invalid key name"},
		{`{"name":"   "}`, "invalid key name"},
		{`{"name":5}`, "invalid key name"},
		{`{"name":null}`, "invalid key name"},
		{`{"name":"` + strings.Repeat("a", 41) + `"}`, "invalid key name"},
		{`{"name":"ключ"}`, "invalid key name"},
		{`{"name":"a/b"}`, "invalid key name"},
		{`{"name":"a\tb"}`, "invalid key name"},
	}
	for _, tc := range bad {
		r := f.post("/lab/omniroute/keys", tc.body, "")
		if r.status != 422 || r.detail(t) != tc.detail {
			t.Errorf("POST keys %s = %d %s; want 422 %s", tc.body, r.status, r.body, tc.detail)
		}
	}
	if r := f.post("/lab/omniroute/keys", `{"name":"`+strings.Repeat("b", 40)+`"}`, ""); r.status != 201 {
		t.Fatalf("имя из 40 символов = %d %s; want 201", r.status, r.body)
	}
	assertCallCount(t, bridge, 3)

	keyID := "abcdefab-1234-5678-9abc-abcdefabcdef"
	if len(keyID) != 36 {
		t.Fatalf("тестовый key_id не 36 символов")
	}
	if r := f.post("/lab/omniroute/keys/"+keyID+"/revoke", "", ""); r.status != 200 {
		t.Fatalf("POST revoke = %d %s; want 200", r.status, r.body)
	}
	revoke := bridge.snapshot()[3]
	if revoke.method != http.MethodPost || revoke.url != base+"/omniroute/keys/"+keyID {
		t.Fatalf("revoke вызов = %+v", revoke)
	}
	for _, badID := range []string{"short", strings.Repeat("A", 36), strings.Repeat("a", 37), strings.Repeat("a", 35)} {
		r := f.post("/lab/omniroute/keys/"+badID+"/revoke", "", "")
		if r.status != 422 || r.detail(t) != "invalid key id" {
			t.Errorf("POST revoke %q = %d %s; want 422 invalid key id", badID, r.status, r.body)
		}
	}
	assertCallCount(t, bridge, 4)
}

func TestLabCallErrorMapping(t *testing.T) {
	long := strings.Repeat("я", 200)
	cases := []struct {
		name       string
		status     int
		body       string
		wantStatus int
		wantDetail string
		wantBody   string
	}{
		{"400 error", 400, `{"error":"bad news"}`, 400, "bad news", ""},
		{"409 error", 409, `{"error":"conflict"}`, 409, "conflict", ""},
		{"422 error", 422, `{"error":"unprocessable"}`, 422, "unprocessable", ""},
		{"400 без error", 400, `{"detail":"x"}`, 400, "rejected", ""},
		{"400 пустой error", 400, `{"error":""}`, 400, "rejected", ""},
		{"400 error 0", 400, `{"error":0}`, 400, "rejected", ""},
		{"400 error число", 400, `{"error":42}`, 400, "42", ""},
		{"400 error bool", 400, `{"error":true}`, 400, "True", ""},
		{"400 error null", 400, `{"error":null}`, 400, "rejected", ""},
		{"400 error не словарь", 400, `[1,2]`, 400, "rejected", ""},
		{"400 длинный error", 400, `{"error":"` + long + `"}`, 400, strings.Repeat("я", 160), ""},
		{"401", 401, `{}`, 502, "lab bridge rejected the configured token", ""},
		{"404", 404, `{}`, 404, "lab bridge has no such operation", ""},
		{"500", 500, `{}`, 502, "lab bridge rejected the request", ""},
		{"403", 403, `{}`, 502, "lab bridge rejected the request", ""},
		{"200 не json", 200, `oops`, 502, "lab bridge returned invalid data", ""},
		{"200 trailing", 200, `{"a":1} x`, 502, "lab bridge returned invalid data", ""},
		{"200 пусто", 200, ``, 502, "lab bridge returned invalid data", ""},
		{"409 не json", 409, `oops`, 502, "lab bridge returned invalid data", ""},
		{"200 null", 200, `null`, 200, "", `null`},
		{"200 список", 200, `[1,2]`, 200, "", `[1,2]`},
		{"200 строка", 200, `"ok"`, 200, "", `"ok"`},
		{"200 объект", 200, `{"a":1}`, 200, "", `{"a":1}`},
		{"302 json", 302, `{"ok":true}`, 200, "", `{"ok":true}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bridge := &labFake{reply: func(labCall, int, any) (int, string) {
				return tc.status, tc.body
			}}
			f := newLabFixture(t, bridge, nil, nil)
			r := f.get("/lab/hermes/status", "")
			if r.status != tc.wantStatus {
				t.Fatalf("got %d %s; want %d", r.status, r.body, tc.wantStatus)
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
}

func TestLabCallUnreachable(t *testing.T) {
	f := newLabFixture(t, &labFake{}, nil, nil)
	f.env["LAB_URL"] = closedURL(t)
	r := f.get("/lab/hermes/status", "")
	if r.status != 502 || r.detail(t) != "lab bridge is unreachable" {
		t.Fatalf("недоступный bridge = %d %s; want 502 lab bridge is unreachable", r.status, r.body)
	}
}

func TestOrbitChangeModel(t *testing.T) {
	orbit := &labFake{}
	f := newLabFixture(t, nil, orbit, nil)
	base := f.env["ORBIT_URL"]

	full := `{"action":"user","trusted_ref":"ref","uid":2,"pid":3,"name":"N","data":"D","mode":"home","cap":1.5,"priority":5,"services":["a","b"],"domains":["x"],"networks":{"lan":["10.0.0.0/24"]},"readings":{},"modern":true}`
	if r := f.post("/lab/orbit/change", full, ""); r.status != 200 {
		t.Fatalf("POST /lab/orbit/change = %d %s", r.status, r.body)
	}
	calls := orbit.snapshot()
	if len(calls) != 1 || calls[0].method != http.MethodPost || calls[0].url != base+"/api" || calls[0].xOrbit != "1" {
		t.Fatalf("calls = %+v", calls)
	}
	assertCallJSON(t, calls[0], full)

	// значения по умолчанию попадают в model_dump целиком
	if r := f.post("/lab/orbit/change", `{"action":"refresh"}`, ""); r.status != 200 {
		t.Fatalf("минимальный change = %d %s", r.status, r.body)
	}
	assertCallJSON(t, orbit.snapshot()[1], `{"action":"refresh","trusted_ref":"","uid":0,"pid":0,"name":"","data":"","mode":"auto","cap":0,"priority":1,"services":[],"domains":[],"networks":null,"readings":null,"modern":false}`)

	actions := []string{
		"refresh-trusted", "user", "provider", "rules", "usage", "refresh",
		"remove-user", "remove-provider", "reset", "edit", "rotate",
	}
	for _, action := range actions {
		body := `{"action":"` + action + `"}`
		if r := f.post("/lab/orbit/change", body, ""); r.status != 200 {
			t.Fatalf("action %q = %d %s", action, r.status, r.body)
		}
	}
	validCount := 2 + len(actions)
	assertCallCount(t, orbit, validCount)

	invalid := []string{
		``,
		`null`,
		`[]`,
		`{}`,
		`{"action":"bogus"}`,
		`{"action":5}`,
		`{"action":"refresh","bogus":1}`,
		`{"action":"refresh","trusted_ref":"` + strings.Repeat("r", 33) + `"}`,
		`{"action":"refresh","trusted_ref":5}`,
		`{"action":"refresh","trusted_ref":null}`,
		`{"action":"refresh","uid":-1}`,
		`{"action":"refresh","uid":1.0}`,
		`{"action":"refresh","uid":"1"}`,
		`{"action":"refresh","uid":true}`,
		`{"action":"refresh","pid":-1}`,
		`{"action":"refresh","name":"` + strings.Repeat("n", 61) + `"}`,
		`{"action":"refresh","name":null}`,
		`{"action":"refresh","data":5}`,
		`{"action":"refresh","mode":"fast"}`,
		`{"action":"refresh","mode":null}`,
		`{"action":"refresh","cap":-1}`,
		`{"action":"refresh","cap":10000001}`,
		`{"action":"refresh","cap":"1"}`,
		`{"action":"refresh","cap":true}`,
		`{"action":"refresh","priority":0}`,
		`{"action":"refresh","priority":1000}`,
		`{"action":"refresh","priority":1.0}`,
		`{"action":"refresh","services":"a"}`,
		`{"action":"refresh","services":[1]}`,
		`{"action":"refresh","services":null}`,
		`{"action":"refresh","domains":{}}`,
		`{"action":"refresh","networks":[]}`,
		`{"action":"refresh","networks":{"lan":"x"}}`,
		`{"action":"refresh","networks":{"lan":[1]}}`,
		`{"action":"refresh","networks":{"lan":null}}`,
		`{"action":"refresh","readings":[]}`,
		`{"action":"refresh","readings":{"7":2.5}}`,
		`{"action":"refresh","readings":{"07":1}}`,
		`{"action":"refresh","readings":{"+7":1}}`,
		`{"action":"refresh","readings":{" 7":1}}`,
		`{"action":"refresh","readings":{"a":1}}`,
		`{"action":"refresh","readings":{"1":"x"}}`,
		`{"action":"refresh","readings":{"1":true}}`,
		`{"action":"refresh","modern":"true"}`,
		`{"action":"refresh","modern":1}`,
		`{"action":"refresh"} tail`,
	}
	for _, body := range invalid {
		r := f.post("/lab/orbit/change", body, "")
		if r.status != 422 || r.detail(t) != "invalid request" {
			t.Errorf("POST /lab/orbit/change %s = %d %s; want 422 invalid request", body, r.status, r.body)
		}
	}
	assertCallCount(t, orbit, validCount)

	// граничные значения допустимы
	edge := []string{
		`{"action":"refresh","trusted_ref":"` + strings.Repeat("r", 32) + `"}`,
		`{"action":"refresh","name":"` + strings.Repeat("n", 60) + `"}`,
		`{"action":"refresh","cap":0,"priority":1,"uid":0,"pid":0}`,
		`{"action":"refresh","cap":10000000,"priority":999}`,
		`{"action":"refresh","services":[],"domains":[],"networks":{},"readings":{}}`,
		`{"action":"refresh","readings":null}`,
	}
	for _, body := range edge {
		if r := f.post("/lab/orbit/change", body, ""); r.status != 200 {
			t.Errorf("граничный change %s = %d %s; want 200", body, r.status, r.body)
		}
	}
}

func TestOrbitUserAndModels(t *testing.T) {
	orbit := &labFake{}
	f := newLabFixture(t, nil, orbit, nil)
	base := f.env["ORBIT_URL"]

	if r := f.post("/lab/orbit/users", `{"name":"Alice"}`, ""); r.status != 200 {
		t.Fatalf("POST users = %d %s", r.status, r.body)
	}
	if r := f.post("/lab/orbit/users", `{"name":"Bob","endpoint":"vless://x","trusted_ref":"`+strings.Repeat("r", 32)+`"}`, ""); r.status != 200 {
		t.Fatalf("POST users full = %d %s", r.status, r.body)
	}
	calls := orbit.snapshot()
	if len(calls) != 2 || calls[0].url != base+"/api" {
		t.Fatalf("calls = %+v", calls)
	}
	assertCallJSON(t, calls[0], `{"action":"user","name":"Alice","data":"","trusted_ref":""}`)
	assertCallJSON(t, calls[1], `{"action":"user","name":"Bob","data":"vless://x","trusted_ref":"`+strings.Repeat("r", 32)+`"}`)

	invalid := []string{
		`{}`,
		`{"name":""}`,
		`{"name":5}`,
		`{"name":null}`,
		`{"name":"` + strings.Repeat("n", 61) + `"}`,
		`{"name":"A","endpoint":null}`,
		`{"name":"A","endpoint":5}`,
		`{"name":"A","trusted_ref":null}`,
		`{"name":"A","trusted_ref":"` + strings.Repeat("r", 33) + `"}`,
		`{"name":"A","bogus":1}`,
		`{"name":"A"} tail`,
	}
	for _, body := range invalid {
		r := f.post("/lab/orbit/users", body, "")
		if r.status != 422 || r.detail(t) != "invalid request" {
			t.Errorf("POST users %s = %d %s; want 422 invalid request", body, r.status, r.body)
		}
	}
	assertCallCount(t, orbit, 2)
}

func TestOrbitUserRotateAndRemove(t *testing.T) {
	orbit := &labFake{}
	f := newLabFixture(t, nil, orbit, nil)
	base := f.env["ORBIT_URL"]

	if r := f.post("/lab/orbit/users/2/rotate", "", ""); r.status != 200 {
		t.Fatalf("POST rotate = %d %s", r.status, r.body)
	}
	if r := f.post("/lab/orbit/users/3/remove", "", ""); r.status != 200 {
		t.Fatalf("POST remove = %d %s", r.status, r.body)
	}
	calls := orbit.snapshot()
	if len(calls) != 2 || calls[0].url != base+"/api" || calls[1].url != base+"/api" {
		t.Fatalf("calls = %+v", calls)
	}
	assertCallJSON(t, calls[0], `{"action":"rotate","uid":2}`)
	assertCallJSON(t, calls[1], `{"action":"remove-user","uid":3}`)

	for _, target := range []string{"/lab/orbit/users/0/rotate", "/lab/orbit/users/-1/remove"} {
		r := f.post(target, "", "")
		if r.status != 422 || r.detail(t) != "invalid user" {
			t.Errorf("POST %s = %d %s; want 422 invalid user", target, r.status, r.body)
		}
	}
	for _, target := range []string{"/lab/orbit/users/abc/rotate", "/lab/orbit/users/1.5/remove"} {
		r := f.post(target, "", "")
		if r.status != 422 || r.detail(t) != "invalid request" {
			t.Errorf("POST %s = %d %s; want 422 invalid request", target, r.status, r.body)
		}
	}
	assertCallCount(t, orbit, 2)
}

func TestOrbitUserEndpoint(t *testing.T) {
	state := `{"users":[{"id":1,"name":"Alice"},{"id":2,"name":7}]}`
	orbit := &labFake{reply: func(call labCall, _ int, _ any) (int, string) {
		if call.method == http.MethodGet {
			return 200, state
		}
		return 200, `{"ok":true}`
	}}
	f := newLabFixture(t, nil, orbit, nil)
	base := f.env["ORBIT_URL"]

	if r := f.post("/lab/orbit/users/1/endpoint", `{"endpoint":"vless://x","trusted_ref":"r"}`, ""); r.status != 200 {
		t.Fatalf("POST endpoint = %d %s", r.status, r.body)
	}
	calls := orbit.snapshot()
	if len(calls) != 2 || calls[0].method != http.MethodGet || calls[1].method != http.MethodPost {
		t.Fatalf("calls = %+v", calls)
	}
	if calls[0].url != base+"/api" || calls[0].xOrbit != "1" || calls[0].body != "" {
		t.Fatalf("GET state = %+v", calls[0])
	}
	if calls[1].url != base+"/api" || calls[1].xOrbit != "1" {
		t.Fatalf("POST = %+v", calls[1])
	}
	assertCallJSON(t, calls[1], `{"action":"user","uid":1,"name":"Alice","data":"vless://x","trusted_ref":"r"}`)

	// имя пользователя передаётся как есть (не строка)
	if r := f.post("/lab/orbit/users/2/endpoint", `{}`, ""); r.status != 200 {
		t.Fatalf("POST endpoint users=7 = %d %s", r.status, r.body)
	}
	last := orbit.snapshot()[len(orbit.snapshot())-1]
	assertCallJSON(t, last, `{"action":"user","uid":2,"name":7,"data":"","trusted_ref":""}`)

	// пользователь не найден → 404, POST не отправляется
	before := orbit.count()
	if r := f.post("/lab/orbit/users/9/endpoint", `{}`, ""); r.status != 404 || r.detail(t) != "orbit user not found" {
		t.Fatalf("неизвестный uid = %d %s; want 404 orbit user not found", r.status, r.body)
	}
	if orbit.count() != before+1 {
		t.Fatalf("после 404 ушёл POST: вызовов %d, want %d", orbit.count(), before+1)
	}
	// uid=0 не отклоняется явно: поиск и 404
	if r := f.post("/lab/orbit/users/0/endpoint", `{}`, ""); r.status != 404 || r.detail(t) != "orbit user not found" {
		t.Fatalf("uid 0 endpoint = %d %s; want 404", r.status, r.body)
	}
	// невалидный uid в пути и невалидное тело → 422 invalid request до orbit
	before = orbit.count()
	if r := f.post("/lab/orbit/users/abc/endpoint", `{}`, ""); r.status != 422 || r.detail(t) != "invalid request" {
		t.Fatalf("uid abc = %d %s; want 422 invalid request", r.status, r.body)
	}
	if r := f.post("/lab/orbit/users/1/endpoint", `{"bogus":1}`, ""); r.status != 422 || r.detail(t) != "invalid request" {
		t.Fatalf("bogus endpoint = %d %s; want 422 invalid request", r.status, r.body)
	}
	if orbit.count() != before {
		t.Fatalf("невалидный endpoint дошёл до orbit: %d", orbit.count())
	}

	// состояние без users → 404
	orbit.setReply(func(call labCall, _ int, _ any) (int, string) { return 200, `{"services":{}}` })
	if r := f.post("/lab/orbit/users/1/endpoint", `{}`, ""); r.status != 404 || r.detail(t) != "orbit user not found" {
		t.Fatalf("без users = %d %s; want 404", r.status, r.body)
	}
}

func TestOrbitUserEndpointStateErrors(t *testing.T) {
	f := newLabFixture(t, nil, &labFake{}, nil)
	silenceLog(t)
	cases := []struct {
		name  string
		state string
		uid   int
	}{
		{"state not object", `[]`, 1},
		{"users null", `{"users":null}`, 1},
		{"users not list", `{"users":{"id":1,"name":"A"}}`, 1},
		{"user not object", `{"users":["x"]}`, 1},
		{"user without name", `{"users":[{"id":1}]}`, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			orbit := &labFake{reply: func(labCall, int, any) (int, string) {
				return 200, tc.state
			}}
			ff := newLabFixture(t, nil, orbit, nil)
			target := "/lab/orbit/users/" + strconv.Itoa(tc.uid) + "/endpoint"
			r := ff.post(target, `{}`, "")
			if r.status != 500 || r.body != "Internal Server Error\n" {
				t.Fatalf("got %d %q; want 500 Internal Server Error", r.status, r.body)
			}
			if orbit.count() != 1 {
				t.Fatalf("вызовов orbit = %d, want 1 (только GET)", orbit.count())
			}
		})
	}
	_ = f
}

func TestOrbitProviderEndpoints(t *testing.T) {
	orbit := &labFake{}
	f := newLabFixture(t, nil, orbit, nil)
	base := f.env["ORBIT_URL"]

	if r := f.post("/lab/orbit/providers", `{"name":"P","data":"vless://abc","mode":"lte","priority":9,"cap":100.5}`, ""); r.status != 200 {
		t.Fatalf("POST provider = %d %s", r.status, r.body)
	}
	if r := f.post("/lab/orbit/providers", `{"name":"P2","data":"12345"}`, ""); r.status != 200 {
		t.Fatalf("POST provider minimal = %d %s", r.status, r.body)
	}
	calls := orbit.snapshot()
	if len(calls) != 2 || calls[0].url != base+"/api" || calls[0].xOrbit != "1" {
		t.Fatalf("calls = %+v", calls)
	}
	assertCallJSON(t, calls[0], `{"action":"provider","name":"P","data":"vless://abc","mode":"lte","priority":9,"cap":100.5}`)
	assertCallJSON(t, calls[1], `{"action":"provider","name":"P2","data":"12345","mode":"auto","priority":1,"cap":0}`)

	if r := f.post("/lab/orbit/providers/5/edit", `{"priority":7,"cap":2.5}`, ""); r.status != 200 {
		t.Fatalf("POST edit = %d %s", r.status, r.body)
	}
	assertCallJSON(t, orbit.snapshot()[2], `{"action":"edit","pid":5,"priority":7,"cap":2.5}`)
	// умолчания edit и pid=0 допустим (в lab.py нет проверки pid для edit)
	if r := f.post("/lab/orbit/providers/0/edit", `{}`, ""); r.status != 200 {
		t.Fatalf("POST edit pid 0 = %d %s", r.status, r.body)
	}
	assertCallJSON(t, orbit.snapshot()[3], `{"action":"edit","pid":0,"priority":1,"cap":0}`)

	ops := []struct{ op, action string }{
		{"refresh", "refresh"}, {"reset", "reset"}, {"remove", "remove-provider"},
	}
	for i, tc := range ops {
		if r := f.post("/lab/orbit/providers/4/"+tc.op, "", ""); r.status != 200 {
			t.Fatalf("POST op %s = %d %s", tc.op, r.status, r.body)
		}
		assertCallJSON(t, orbit.snapshot()[4+i], `{"action":"`+tc.action+`","pid":4}`)
	}
	for _, target := range []string{
		"/lab/orbit/providers/4/explode", "/lab/orbit/providers/0/refresh", "/lab/orbit/providers/-1/remove",
	} {
		r := f.post(target, "", "")
		if r.status != 422 || r.detail(t) != "unsupported provider action" {
			t.Errorf("POST %s = %d %s; want 422 unsupported provider action", target, r.status, r.body)
		}
	}
	for _, target := range []string{"/lab/orbit/providers/abc/refresh", "/lab/orbit/providers/1.0/refresh"} {
		r := f.post(target, "", "")
		if r.status != 422 || r.detail(t) != "invalid request" {
			t.Errorf("POST %s = %d %s; want 422 invalid request", target, r.status, r.body)
		}
	}

	invalidProvider := []string{
		`{"name":"P","data":"1234"}`,
		`{"name":"P","data":"12345","mode":"x"}`,
		`{"name":"P","data":"12345","priority":0}`,
		`{"name":"P","data":"12345","priority":1000}`,
		`{"name":"P","data":"12345","cap":-1}`,
		`{"name":"P","data":"12345","cap":10000001}`,
		`{"name":"P","data":"12345","bogus":1}`,
		`{"name":"","data":"12345"}`,
		`{}`,
		`{"name":"P"}`,
	}
	before := orbit.count()
	for _, body := range invalidProvider {
		r := f.post("/lab/orbit/providers", body, "")
		if r.status != 422 || r.detail(t) != "invalid request" {
			t.Errorf("POST provider %s = %d %s; want 422 invalid request", body, r.status, r.body)
		}
	}
	invalidEdit := []string{`{"priority":0}`, `{"cap":-1}`, `{"priority":1.0}`, `{"bogus":1}`, `{"cap":"1"}`}
	for _, body := range invalidEdit {
		r := f.post("/lab/orbit/providers/5/edit", body, "")
		if r.status != 422 || r.detail(t) != "invalid request" {
			t.Errorf("POST edit %s = %d %s; want 422 invalid request", body, r.status, r.body)
		}
	}
	if orbit.count() != before {
		t.Fatalf("невалидные модели провайдера дошли до orbit: %d, want %d", orbit.count(), before)
	}
}

func TestOrbitRulesEndpoint(t *testing.T) {
	state := `{"services":{"svc1":true,"svc2":false}}`
	orbit := &labFake{reply: func(call labCall, _ int, _ any) (int, string) {
		if call.method == http.MethodGet {
			return 200, state
		}
		return 200, `{"ok":true}`
	}}
	f := newLabFixture(t, nil, orbit, nil)

	r := f.post("/lab/orbit/rules", `{"services":" svc1 , svc2,","domains":"a.com, b.com;c.com\nd.com","modern":"yes"}`, "")
	if r.status != 200 {
		t.Fatalf("POST rules = %d %s", r.status, r.body)
	}
	calls := orbit.snapshot()
	if len(calls) != 2 || calls[0].method != http.MethodGet || calls[1].method != http.MethodPost {
		t.Fatalf("calls = %+v", calls)
	}
	assertCallJSON(t, calls[1], `{"action":"rules","services":["svc1","svc2"],"domains":["a.com","b.com","c.com","d.com"],"modern":true}`)

	// modern: "1"/"true"/"on"/"yes" истинны, остальные ложны
	for _, tc := range []struct {
		modern string
		want   bool
	}{
		{"1", true}, {"true", true}, {"on", true}, {"yes", true},
		{"", false}, {"TRUE", false}, {"0", false}, {"no", false},
	} {
		body := `{"modern":"` + tc.modern + `"}`
		if r := f.post("/lab/orbit/rules", body, ""); r.status != 200 {
			t.Fatalf("rules modern=%q = %d %s", tc.modern, r.status, r.body)
		}
		last := orbit.snapshot()[len(orbit.snapshot())-1]
		assertCallJSON(t, last, `{"action":"rules","services":[],"domains":[],"modern":`+strconv.FormatBool(tc.want)+`}`)
	}

	// неизвестный сервис → 422, POST не отправляется
	before := orbit.count()
	if r := f.post("/lab/orbit/rules", `{"services":"svc1,evil"}`, ""); r.status != 422 || r.detail(t) != "unknown service" {
		t.Fatalf("неизвестный сервис = %d %s; want 422 unknown service", r.status, r.body)
	}
	if orbit.count() != before+1 {
		t.Fatalf("после unknown service ушёл POST: %d", orbit.count())
	}

	// services null/[]/отсутствует в state → известных нет; пустой список допустим
	for _, stateBody := range []string{`{"services":null}`, `{"services":[]}`, `{}`} {
		orbit.setReply(func(call labCall, _ int, _ any) (int, string) {
			if call.method == http.MethodGet {
				return 200, stateBody
			}
			return 200, `{"ok":true}`
		})
		if r := f.post("/lab/orbit/rules", `{"services":""}`, ""); r.status != 200 {
			t.Fatalf("пустые rules при state %s = %d %s", stateBody, r.status, r.body)
		}
		if r := f.post("/lab/orbit/rules", `{"services":"svc1"}`, ""); r.status != 422 || r.detail(t) != "unknown service" {
			t.Fatalf("svc1 при state %s = %d %s; want 422 unknown service", stateBody, r.status, r.body)
		}
	}

	// services не словарь (истинный список) → 500 (AttributeError в Python)
	orbit.setReply(func(call labCall, _ int, _ any) (int, string) {
		if call.method == http.MethodGet {
			return 200, `{"services":["svc1"]}`
		}
		return 200, `{"ok":true}`
	})
	silenceLog(t)
	if r := f.post("/lab/orbit/rules", `{}`, ""); r.status != 500 {
		t.Fatalf("services-список = %d %s; want 500", r.status, r.body)
	}

	// невалидная модель rules → 422 invalid request
	orbit.setReply(func(call labCall, _ int, _ any) (int, string) {
		if call.method == http.MethodGet {
			return 200, state
		}
		return 200, `{"ok":true}`
	})
	before = orbit.count()
	invalid := []string{
		`{"services":"` + strings.Repeat("a", 301) + `"}`,
		`{"domains":"` + strings.Repeat("d", 4001) + `"}`,
		`{"modern":"123456"}`,
		`{"services":5}`,
		`{"domains":null}`,
		`{"modern":true}`,
		`{"bogus":1}`,
	}
	for _, body := range invalid {
		r := f.post("/lab/orbit/rules", body, "")
		if r.status != 422 || r.detail(t) != "invalid request" {
			t.Errorf("POST rules %s = %d %s; want 422 invalid request", body, r.status, r.body)
		}
	}
	if orbit.count() != before {
		t.Fatalf("невалидные rules дошли до orbit: %d", orbit.count())
	}
}

func TestOrbitUsageEndpoint(t *testing.T) {
	orbit := &labFake{}
	f := newLabFixture(t, nil, orbit, nil)
	if r := f.post("/lab/orbit/usage", `{"uid":1,"pid":2,"amount":3.5}`, ""); r.status != 200 {
		t.Fatalf("POST usage = %d %s", r.status, r.body)
	}
	assertCallJSON(t, orbit.snapshot()[0], `{"action":"usage","uid":1,"pid":2,"cap":3.5}`)
	if r := f.post("/lab/orbit/usage", `{"uid":1,"pid":2,"amount":5}`, ""); r.status != 200 {
		t.Fatalf("POST usage int amount = %d %s", r.status, r.body)
	}
	// amount — float-поле pydantic: целое 5 приводится к 5.0 (как в эталоне,
	// сверка T20), поэтому на проводе «cap»: 5.0.
	assertCallJSON(t, orbit.snapshot()[1], `{"action":"usage","uid":1,"pid":2,"cap":5.0}`)
	if r := f.post("/lab/orbit/usage", `{"uid":1,"pid":2,"amount":1000000}`, ""); r.status != 200 {
		t.Fatalf("POST usage max amount = %d %s", r.status, r.body)
	}
	invalid := []string{
		`{"pid":2,"amount":1}`,
		`{"uid":1,"amount":1}`,
		`{"uid":1,"pid":2}`,
		`{"uid":0,"pid":2,"amount":1}`,
		`{"uid":1,"pid":0,"amount":1}`,
		`{"uid":-1,"pid":2,"amount":1}`,
		`{"uid":1,"pid":2,"amount":-0.1}`,
		`{"uid":1,"pid":2,"amount":1000000.1}`,
		`{"uid":"1","pid":2,"amount":1}`,
		`{"uid":1,"pid":2,"amount":"1"}`,
		`{"uid":1,"pid":2,"amount":true}`,
		`{"uid":1,"pid":2,"amount":1,"bogus":1}`,
		`{"uid":1,"pid":2,"amount":1} tail`,
	}
	for _, body := range invalid {
		r := f.post("/lab/orbit/usage", body, "")
		if r.status != 422 || r.detail(t) != "invalid request" {
			t.Errorf("POST usage %s = %d %s; want 422 invalid request", body, r.status, r.body)
		}
	}
	assertCallCount(t, orbit, 3)
}

func TestOrbitErrorsAndConfig(t *testing.T) {
	orbit := &labFake{}
	f := newLabFixture(t, nil, orbit, nil)
	base := f.env["ORBIT_URL"]

	for _, value := range []string{"", "https://orbit.invalid", "http://" + strings.Repeat("a", 80)} {
		f.env["ORBIT_URL"] = value
		r := f.get("/lab/orbit/state", "")
		if r.status != 503 || r.detail(t) != "orbit adapter is not configured" {
			t.Fatalf("ORBIT_URL=%q → %d %s; want 503 orbit adapter is not configured", value, r.status, r.body)
		}
	}
	// ровно 80 символов допустимо: запрос уходит и падает на соединении (502)
	f.env["ORBIT_URL"] = "http://127.0.0.1:1/" + strings.Repeat("a", 61)
	if got := len(f.env["ORBIT_URL"]); got != 80 {
		t.Fatalf("длина тестового ORBIT_URL = %d, want 80", got)
	}
	if r := f.get("/lab/orbit/state", ""); r.status != 502 || r.detail(t) != "orbit is unreachable" {
		t.Fatalf("ORBIT_URL 80 символов = %d %s; want 502 orbit is unreachable", r.status, r.body)
	}

	// rstrip("/") в _orbit_url
	f.env["ORBIT_URL"] = base + "/"
	if r := f.get("/lab/orbit/state", ""); r.status != 200 {
		t.Fatalf("GET state с завершающим слэшем = %d %s", r.status, r.body)
	}
	calls := orbit.snapshot()
	if len(calls) != 1 || calls[0].method != http.MethodGet || calls[0].url != base+"/api" || calls[0].xOrbit != "1" || calls[0].body != "" {
		t.Fatalf("calls = %+v", calls)
	}
	f.env["ORBIT_URL"] = base

	cases := []struct {
		name       string
		status     int
		body       string
		wantStatus int
		wantDetail string
		wantBody   string
	}{
		{"400", 400, `{"detail":"x"}`, 400, "orbit rejected the change", ""},
		{"409", 409, `{"detail":"x"}`, 409, "orbit rejected the change", ""},
		{"503", 503, `oops`, 503, "orbit rejected the change", ""},
		{"404", 404, `{"detail":"x"}`, 404, "orbit: not found", ""},
		{"500", 500, `{}`, 502, "orbit returned an error", ""},
		{"401", 401, `{}`, 502, "orbit returned an error", ""},
		{"200 не json", 200, `oops`, 502, "orbit returned invalid data", ""},
		{"200 trailing", 200, `{"ok":true} x`, 502, "orbit returned invalid data", ""},
		{"200 пусто", 200, ``, 502, "orbit returned invalid data", ""},
		{"200 null", 200, `null`, 200, "", `null`},
		{"302 json", 302, `{"ok":true}`, 200, "", `{"ok":true}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			orbit.setReply(func(labCall, int, any) (int, string) { return tc.status, tc.body })
			r := f.get("/lab/orbit/state", "")
			if r.status != tc.wantStatus {
				t.Fatalf("got %d %s; want %d", r.status, r.body, tc.wantStatus)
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

	f.env["ORBIT_URL"] = closedURL(t)
	if r := f.get("/lab/orbit/state", ""); r.status != 502 || r.detail(t) != "orbit is unreachable" {
		t.Fatalf("недоступный orbit = %d %s; want 502 orbit is unreachable", r.status, r.body)
	}
}

func TestModulesBodyVariants(t *testing.T) {
	bridge := &labFake{}
	f := newLabFixture(t, bridge, nil, nil)
	base := f.env["LAB_URL"]

	if r := f.post("/lab/modules/orbit/on", `{}`, ""); r.status != 200 {
		t.Fatalf("modules {} = %d %s", r.status, r.body)
	}
	assertCallJSON(t, bridge.snapshot()[0], `{"hours":0,"days":0}`)
	if bridge.snapshot()[0].url != base+"/modules/orbit/on" {
		t.Fatalf("url = %q", bridge.snapshot()[0].url)
	}

	if r := f.post("/lab/modules/orbit/on", `null`, ""); r.status != 200 {
		t.Fatalf("modules null = %d %s", r.status, r.body)
	}
	assertCallJSON(t, bridge.snapshot()[1], `{}`)

	if r := f.post("/lab/modules/orbit/on", `{"hours":168,"days":365}`, ""); r.status != 200 {
		t.Fatalf("modules max = %d %s", r.status, r.body)
	}
	assertCallJSON(t, bridge.snapshot()[2], `{"hours":168,"days":365}`)

	invalid := []string{
		`{"hours":-1}`,
		`{"hours":169}`,
		`{"days":-1}`,
		`{"days":366}`,
		`{"hours":"2"}`,
		`{"hours":2.0}`,
		`{"hours":true}`,
		`{"days":null}`,
		`{"bogus":1}`,
		`[]`,
		`"x"`,
	}
	for _, body := range invalid {
		r := f.post("/lab/modules/orbit/on", body, "")
		if r.status != 422 || r.detail(t) != "invalid request" {
			t.Errorf("modules %s = %d %s; want 422 invalid request", body, r.status, r.body)
		}
	}
	assertCallCount(t, bridge, 3)

	// валидация тела идёт до проверки имени/действия (как FastAPI)
	if r := f.post("/lab/modules/evil/on", `{"hours":999}`, ""); r.status != 422 || r.detail(t) != "invalid request" {
		t.Fatalf("evil+999 = %d %s; want 422 invalid request", r.status, r.body)
	}
	if r := f.post("/lab/modules/evil/on", `{}`, ""); r.status != 422 || r.detail(t) != "unsupported module" {
		t.Fatalf("evil+{} = %d %s; want 422 unsupported module", r.status, r.body)
	}

	// не-JSON Content-Type для непустого тела → 422
	req, err := http.NewRequest(http.MethodPost, f.server.URL+"/lab/modules/orbit/on", strings.NewReader(`{"hours":1}`))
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
		t.Fatalf("text/plain body = %d, want 422", resp.StatusCode)
	}

	// read-only проверяется до тела
	f.env["HOMEAPP_OWNER_WRITES"] = "0"
	if r := f.post("/lab/modules/orbit/on", `{"hours":999}`, ""); r.status != 403 || r.detail(t) != "read-only" {
		t.Fatalf("read-only modules = %d %s; want 403 read-only", r.status, r.body)
	}
	assertCallCount(t, bridge, 3)
}
