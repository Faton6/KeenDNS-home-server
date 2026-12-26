package parity

// Дифференциальная сверка lab-bridge: Go-бинарь cmd/lab-bridge (internal/bridge)
// против Python-эталона lab-bridge/lab_bridge.py на одинаковых env,
// PATH-шимах и состоянии.
//
// Матрица: все GET-эндпоинты status/logs/disk/services (+ ошибки авторизации,
// 404, границы tail/limit) и POST hermes/omniroute/weekbackup/updates/modules/wol;
// сравнение через harness Compare: статусы, заголовки, JSON семантически.
// Волатильные значения (job_id/job, started/finished/time, expires/until/
// remaining/remaining_text, age_hours, dns.ms, rx/tx_mbps, text) маскируются
// одинаково для обоих серверов нормализующим прокси (bridge_shims.go): числа —
// 0/0.0 с сохранением вида int/float, строки — «x» той же длины (кроме
// remaining_text → «VOLATILE»). Перед матрицей на каждом сервере отдельно
// выполняются положительные якорные проверки (ожидаемые статусы 200/4xx и
// ключевые значения), после матрицы — подтест жизненного цикла задания
// (POST /hermes/restart, /omniroute/restart → GET /jobs/{id}) с проверкой
// санитизации ошибки и видов чисел started/finished.

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func bridgeAuth(token string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + token}
}

func bridgeGetCase(path string) Case {
	return Case{Method: http.MethodGet, Path: path, Headers: bridgeAuth(bridgeReadToken)}
}

func bridgePostCase(path, body string) Case {
	return Case{Method: http.MethodPost, Path: path, Body: body, Headers: bridgeAuth(bridgeControlToken)}
}

// bridgeCases — матрица HTTP-запросов сверки. Порядок важен: он определяет
// эволюцию состояния (modules.json, updates.json, одноразовый ключ, окно WoL).
func bridgeCases() []Case {
	longBody := `{"hours":1}` + strings.Repeat(" ", 5000)
	return []Case{
		// Авторизация и маршрутизация.
		{Method: http.MethodGet, Path: "/health"},
		bridgeGetCase("/health"),
		{Method: http.MethodGet, Path: "/health", Headers: bridgeAuth(bridgeControlToken)},
		{Method: http.MethodGet, Path: "/health", Headers: bridgeAuth("r")},
		{Method: http.MethodGet, Path: "/unknown"},
		bridgeGetCase("/unknown"),
		bridgeGetCase("/jobs/unknown"),
		bridgeGetCase("/jobs/"),
		{Method: http.MethodPost, Path: "/hermes/restart", Headers: bridgeAuth(bridgeReadToken)},

		// GET статусов, логов, дисков, сервисов, сети.
		bridgeGetCase("/disk"),
		bridgeGetCase("/services/status"),
		bridgeGetCase("/hermes/status"),
		bridgeGetCase("/hermes/profiles"),
		bridgeGetCase("/hermes/logs"),
		bridgeGetCase("/hermes/logs?tail=2"),
		bridgeGetCase("/hermes/logs?tail=0"),
		bridgeGetCase("/hermes/logs?tail=-5"),
		bridgeGetCase("/hermes/logs?tail=500"),
		bridgeGetCase("/hermes/logs?tail=abc"),
		bridgeGetCase("/hermes/logs?tail=+2"),
		bridgeGetCase("/omniroute/status"),
		bridgeGetCase("/omniroute/errors"),
		bridgeGetCase("/omniroute/errors?limit=1"),
		bridgeGetCase("/omniroute/errors?limit=0"),
		bridgeGetCase("/omniroute/errors?limit=100"),
		bridgeGetCase("/omniroute/errors?limit=abc"),
		bridgeGetCase("/omniroute/new-key"),
		bridgeGetCase("/host/local-ai/status"),
		bridgeGetCase("/weekbackup/status"),
		bridgeGetCase("/weekbackup/logs"),
		bridgeGetCase("/weekbackup/logs?tail=2"),
		bridgeGetCase("/weekbackup/logs?tail=1"),
		bridgeGetCase("/weekbackup/logs?tail=0"),
		bridgeGetCase("/weekbackup/logs?tail=200"),
		bridgeGetCase("/weekbackup/logs?tail=xyz"),
		bridgeGetCase("/network/status"),
		bridgeGetCase("/network/status"),
		bridgeGetCase("/updates/status"),
		bridgeGetCase("/modules/status"),

		// POST /hermes/*, /omniroute/*.
		bridgePostCase("/hermes/restart", ""),
		bridgePostCase("/hermes/stop", ""),
		bridgePostCase("/hermes/start", ""),
		bridgePostCase("/hermes/unknown", ""),
		bridgePostCase("/omniroute/start", ""),
		bridgePostCase("/omniroute/stop", ""),
		bridgePostCase("/omniroute/restart", ""),
		bridgePostCase("/omniroute/keys", `{"name":"bad!"}`),
		bridgePostCase("/omniroute/keys", `{"name":""}`),
		bridgePostCase("/omniroute/keys", `{"name":"parity key"}`),
		bridgeGetCase("/omniroute/new-key"),
		bridgeGetCase("/omniroute/new-key"),
		bridgePostCase("/omniroute/keys", `{"name":"boom"}`),
		bridgePostCase("/omniroute/keys/11111111-2222-3333-4444-555555555555", ""),
		bridgePostCase("/omniroute/keys/not-a-valid-id", ""),
		bridgePostCase("/omniroute/keys/AAAAAAAA-BBBB-CCCC-DDDD-EEEEEEEEEEEE", ""),

		// POST /weekbackup/*.
		bridgePostCase("/weekbackup/local", ""),
		bridgePostCase("/weekbackup/cloud", ""),
		bridgePostCase("/weekbackup/verify", ""),
		bridgePostCase("/weekbackup/bogus", ""),

		// POST /updates/* и статус после завершения фоновых задач.
		bridgePostCase("/updates/hub", ""),
		bridgePostCase("/updates/homarr", ""),
		bridgePostCase("/updates/immich", ""),
		bridgePostCase("/updates/homeapp", ""),
		bridgePostCase("/updates/bogus", ""),
		bridgeGetCase("/updates/status"),
		bridgePostCase("/updates/hub", ""),
		bridgeGetCase("/updates/status"),
		bridgePostCase("/updates/hub/fix", ""),
		bridgePostCase("/updates/bogus/fix", ""),

		// POST /modules/* (валидации и переключения).
		bridgePostCase("/modules/immich/on", ""),
		bridgePostCase("/modules/bogus/on", ""),
		bridgePostCase("/modules/hub/on", `{"hours":"abc"}`),
		bridgePostCase("/modules/hub/on", `{"hours":169}`),
		bridgePostCase("/modules/hub/on", `{"days":366}`),
		bridgePostCase("/modules/hub/on", `{"hours":168,"days":360}`),
		bridgePostCase("/modules/hub/on", `{"hours":1}`),
		bridgeGetCase("/modules/status"),
		bridgePostCase("/modules/hub/off", ""),
		bridgeGetCase("/modules/status"),
		bridgePostCase("/modules/orbit/off", ""),
		bridgePostCase("/modules/orbit/on", `{"hours":0,"days":0}`),
		bridgePostCase("/modules/omniroute/on", `{"hours":"2"}`),
		bridgePostCase("/modules/docmost/off", ""),
		bridgePostCase("/modules/music/on", `{"hours":1}`),
		bridgePostCase("/modules/nextcloud/on", ""),
		bridgePostCase("/modules/hub/on", longBody),
		bridgePostCase("/modules/hub/on", `{bad`),
		bridgePostCase("/modules/immich/off", ""),
		bridgeGetCase("/modules/status"),

		// WoL и локальный ИИ.
		bridgePostCase("/wol/local-ai", ""),
		bridgePostCase("/wol/local-ai", ""),
		bridgeGetCase("/host/local-ai/status"),
		bridgeGetCase("/omniroute/status"),
		bridgeGetCase("/updates/status"),
	}
}

// bridgeObjectAt — элемент массива-объекта по индексу.
func bridgeObjectAt(t *testing.T, items []any, index int, what string) map[string]any {
	t.Helper()
	if index < 0 || index >= len(items) {
		t.Fatalf("%s: индекс %d вне массива длины %d", what, index, len(items))
	}
	object, ok := items[index].(map[string]any)
	if !ok {
		t.Fatalf("%s: ожидался объект, получено %T", what, items[index])
	}
	return object
}

func bridgeStringAt(t *testing.T, object map[string]any, key, what string) string {
	t.Helper()
	value, ok := object[key].(string)
	if !ok {
		t.Fatalf("%s: %s = %v (%T), ожидалась строка", what, key, object[key], object[key])
	}
	return value
}

// bridgeGetAnchors — положительные якорные проверки ключевых GET-эндпоинтов
// (статус 200/401/404/500 и значения) на одном сервере: страхуют от
// «оба сервера одинаково сломались» (например, оба 401).
func bridgeGetAnchors(t *testing.T, server *Server, modelURL string) {
	t.Helper()
	client := bridgeHTTPClient()
	get := func(path, token string, want int) (int, map[string]any, []byte) {
		t.Helper()
		status, raw, _ := bridgeHTTPDo(t, client, http.MethodGet, server.BaseURL+path, token, "")
		if status != want {
			t.Errorf("GET %s: статус %d, ожидался %d (тело %s)", path, status, want, raw)
		}
		var object map[string]any
		if len(raw) > 0 {
			if decoded, ok := bridgeTryDecodeObject(raw); ok {
				object = decoded
			} else if want == http.StatusOK {
				t.Errorf("GET %s: тело не JSON-объект: %s", path, raw)
			}
		}
		return status, object, raw
	}
	checkStr := func(object map[string]any, key, want, what string) {
		t.Helper()
		value, ok := object[key].(string)
		if !ok || value != want {
			t.Errorf("%s: %s = %v, ожидалось %q", what, key, object[key], want)
		}
	}
	checkBool := func(object map[string]any, key string, want bool, what string) {
		t.Helper()
		value, ok := object[key].(bool)
		if !ok || value != want {
			t.Errorf("%s: %s = %v, ожидалось %v", what, key, object[key], want)
		}
	}
	checkInt := func(object map[string]any, key string, want int64, what string) {
		t.Helper()
		value, ok := object[key].(json.Number)
		if !ok {
			t.Errorf("%s: %s = %v (%T), ожидалось число", what, key, object[key], object[key])
			return
		}
		parsed, err := strconv.ParseInt(value.String(), 10, 64)
		if err != nil || parsed != want {
			t.Errorf("%s: %s = %s, ожидалось %d", what, key, value.String(), want)
		}
	}
	checkNum := func(object map[string]any, key, wantLexeme, what string) {
		t.Helper()
		value, ok := object[key].(json.Number)
		if !ok || value.String() != wantLexeme {
			t.Errorf("%s: %s = %v, ожидалось число %s (вид числа важен)", what, key, object[key], wantLexeme)
		}
	}
	checkNull := func(object map[string]any, key, what string) {
		t.Helper()
		if value, exists := object[key]; !exists || value != nil {
			t.Errorf("%s: %s = %v, ожидался null", what, key, object[key])
		}
	}
	checkArray := func(object map[string]any, key, what string) []any {
		t.Helper()
		items, ok := object[key].([]any)
		if !ok {
			t.Fatalf("%s: %s = %v (%T), ожидался массив", what, key, object[key], object[key])
		}
		return items
	}
	checkObject := func(object map[string]any, key, what string) map[string]any {
		t.Helper()
		nested, ok := object[key].(map[string]any)
		if !ok {
			t.Fatalf("%s: %s = %v (%T), ожидался объект", what, key, object[key], object[key])
		}
		return nested
	}

	// /health и ошибки авторизации/маршрутов.
	_, doc, _ := get("/health", "", http.StatusUnauthorized)
	checkStr(doc, "error", "unauthorized", "GET /health без токена")
	_, doc, _ = get("/health", bridgeControlToken, http.StatusUnauthorized)
	checkStr(doc, "error", "unauthorized", "GET /health с control-токеном")
	_, doc, _ = get("/health", bridgeReadToken, http.StatusOK)
	checkBool(doc, "ok", true, "GET /health")
	_, doc, _ = get("/unknown", bridgeReadToken, http.StatusNotFound)
	checkStr(doc, "error", "not found", "GET /unknown")
	_, doc, _ = get("/jobs/unknown", bridgeReadToken, http.StatusNotFound)
	checkStr(doc, "error", "unknown job", "GET /jobs/unknown")

	// /services/status.
	_, doc, _ = get("/services/status", bridgeReadToken, http.StatusOK)
	services := checkArray(doc, "services", "GET /services/status")
	if len(services) != 12 {
		t.Errorf("GET /services/status: сервисов %d, ожидалось 12", len(services))
	} else {
		hermes := bridgeObjectAt(t, services, 0, "services[0]")
		checkStr(hermes, "name", "hermes-gateway.service", "services[0]")
		checkStr(hermes, "active", "active", "services[0]")
		checkStr(hermes, "sub", "running", "services[0]")
		checkInt(hermes, "pid", 1234, "services[0]")
		checkInt(hermes, "restarts", 2, "services[0]")
		checkStr(hermes, "enabled", "enabled", "services[0]")
		checkStr(hermes, "result", "success", "services[0]")
		checkInt(hermes, "exit", 0, "services[0]")

		local := bridgeObjectAt(t, services, 5, "services[5]")
		checkStr(local, "name", "weekbackup-local.service", "services[5]")
		checkStr(local, "active", "inactive", "services[5]")
		checkStr(local, "sub", "dead", "services[5]")

		cloud := bridgeObjectAt(t, services, 6, "services[6]")
		checkStr(cloud, "name", "weekbackup-cloud.service", "services[6]")
		checkStr(cloud, "active", "failed", "services[6]")
		checkStr(cloud, "sub", "failed", "services[6]")
		checkInt(cloud, "restarts", 3, "services[6]")
		checkInt(cloud, "exit", 1, "services[6]")

		guard := bridgeObjectAt(t, services, 11, "services[11]")
		checkStr(guard, "name", "xray-lan-guard.service", "services[11]")
		checkStr(guard, "active", "active", "services[11]")
		checkStr(guard, "sub", "exited", "services[11]")
		checkInt(guard, "pid", 0, "services[11]")
	}

	// /disk.
	_, doc, _ = get("/disk", bridgeReadToken, http.StatusOK)
	disks := checkArray(doc, "disks", "GET /disk")
	if len(disks) != 3 {
		t.Errorf("GET /disk: дисков %d, ожидалось 3", len(disks))
	} else {
		root := bridgeObjectAt(t, disks, 0, "disks[0]")
		checkStr(root, "path", "/", "disks[0]")
		checkBool(root, "ok", true, "disks[0]")
		if total, ok := root["total"].(json.Number); !ok {
			t.Errorf("disks[0].total = %v, ожидалось число", root["total"])
		} else if value, err := strconv.ParseInt(total.String(), 10, 64); err != nil || value <= 0 {
			t.Errorf("disks[0].total = %s, ожидалось положительное целое", total.String())
		}
		if _, ok := root["free"].(json.Number); !ok {
			t.Errorf("disks[0].free = %v, ожидалось число", root["free"])
		}
		if _, ok := root["used_percent"].(json.Number); !ok {
			t.Errorf("disks[0].used_percent = %v, ожидалось число", root["used_percent"])
		}
		checkStr(bridgeObjectAt(t, disks, 1, "disks[1]"), "path", "/media/debian/service_disk", "disks[1]")
		checkStr(bridgeObjectAt(t, disks, 2, "disks[2]"), "path", "/mnt/backup-hdd", "disks[2]")
	}

	// /hermes/status, /hermes/profiles, /hermes/logs.
	_, doc, _ = get("/hermes/status", bridgeReadToken, http.StatusOK)
	unit := checkObject(doc, "unit", "GET /hermes/status")
	checkStr(unit, "active", "active", "hermes/status unit")
	checkInt(unit, "pid", 1234, "hermes/status unit")
	checkStr(unit, "uptime", "2ч 3м", "hermes/status unit")
	checkStr(doc, "version", "1.2.3", "GET /hermes/status")
	profiles := checkArray(doc, "profiles", "GET /hermes/status")
	if len(profiles) != 2 || profiles[0] != "prog" || profiles[1] != "default" {
		t.Errorf("hermes/status profiles = %v, ожидалось [prog default]", profiles)
	}
	checkInt(doc, "agents", 3, "GET /hermes/status")
	checkStr(doc, "gateway", "running", "GET /hermes/status")
	checkStr(doc, "updated", "2026-12-25T10:00:00Z", "GET /hermes/status")

	_, doc, _ = get("/hermes/profiles", bridgeReadToken, http.StatusOK)
	profiles = checkArray(doc, "profiles", "GET /hermes/profiles")
	if len(profiles) != 2 || profiles[0] != "prog" || profiles[1] != "default" {
		t.Errorf("hermes/profiles = %v, ожидалось [prog default]", profiles)
	}

	_, doc, _ = get("/hermes/logs", bridgeReadToken, http.StatusOK)
	checkInt(doc, "tail", 100, "GET /hermes/logs")
	lines := checkArray(doc, "lines", "GET /hermes/logs")
	if len(lines) != 6 {
		t.Errorf("hermes/logs: строк %d, ожидалось 6: %v", len(lines), lines)
	} else {
		expected := []string{
			"2026-12-25 10:00:00 gateway started",
			"2026-12-25 10:00:01 config api_key=*** loaded",
			"",
			"2026-12-25 10:00:02 request Authorization: *** parity.bearer-token accepted",
		}
		for i, want := range expected {
			if lines[i] != want {
				t.Errorf("hermes/logs lines[%d] = %q, ожидалось %q", i, lines[i], want)
			}
		}
		if long, ok := lines[4].(string); !ok || utf8.RuneCountInString(long) != 500 || !strings.HasPrefix(long, "2026-12-25 10:00:03 ") {
			t.Errorf("hermes/logs lines[4] = %v (рун %d), ожидалась строка из 500 рун с префиксом времени", lines[4], utf8.RuneCountInString(long))
		}
		if lines[5] != "2026-12-25 10:00:04 готово" {
			t.Errorf("hermes/logs lines[5] = %q", lines[5])
		}
	}
	_, doc, _ = get("/hermes/logs?tail=2", bridgeReadToken, http.StatusOK)
	checkInt(doc, "tail", 2, "GET /hermes/logs?tail=2")
	lines = checkArray(doc, "lines", "GET /hermes/logs?tail=2")
	if len(lines) != 2 || lines[1] != "2026-12-25 10:00:04 готово" {
		t.Errorf("hermes/logs?tail=2 lines = %v", lines)
	}
	_, doc, _ = get("/hermes/logs?tail=abc", bridgeReadToken, http.StatusInternalServerError)
	checkStr(doc, "error", "internal error", "GET /hermes/logs?tail=abc")

	// /omniroute/status, /omniroute/errors, /omniroute/new-key.
	_, doc, _ = get("/omniroute/status", bridgeReadToken, http.StatusOK)
	checkBool(doc, "reachable", true, "GET /omniroute/status")
	checkStr(doc, "version", "1.2.3", "GET /omniroute/status")
	checkStr(doc, "health", "ok", "GET /omniroute/status")
	checkInt(doc, "uptime", 3600, "GET /omniroute/status")
	usage := checkObject(doc, "usage", "GET /omniroute/status")
	checkInt(usage, "requests", 100, "omniroute usage")
	checkInt(usage, "tokens", 2000, "omniroute usage")
	checkNum(usage, "cost", "1.5", "omniroute usage")
	checkNum(usage, "ok_pct", "100.0", "omniroute usage")
	checkInt(usage, "fallbacks", 0, "omniroute usage")
	providers := checkArray(doc, "providers", "GET /omniroute/status")
	if len(providers) != 2 {
		t.Errorf("omniroute providers = %d, ожидалось 2", len(providers))
	} else {
		first := bridgeObjectAt(t, providers, 0, "providers[0]")
		checkStr(first, "id", "c1", "providers[0]")
		checkStr(first, "name", "Provider One", "providers[0]")
		checkStr(first, "provider", "openai", "providers[0]")
		checkBool(first, "active", true, "providers[0]")
		checkStr(first, "test", "ok", "providers[0]")
		checkStr(first, "baseUrl", "https://api.example/v1", "providers[0]")
		second := bridgeObjectAt(t, providers, 1, "providers[1]")
		checkStr(second, "id", "c2", "providers[1]")
		checkStr(second, "name", "Provider Two", "providers[1]")
		checkStr(second, "provider", "anthropic", "providers[1]")
		checkBool(second, "active", false, "providers[1]")
		checkNull(second, "test", "providers[1]")
		checkStr(second, "baseUrl", "", "providers[1]")
	}
	combos := checkArray(doc, "combos", "GET /omniroute/status")
	if len(combos) != 3 {
		t.Errorf("omniroute combos = %d, ожидалось 3", len(combos))
	} else {
		cb1 := bridgeObjectAt(t, combos, 0, "combos[0]")
		checkStr(cb1, "id", "cb1", "combos[0]")
		checkStr(cb1, "strategy", "round-robin", "combos[0]")
		checkInt(cb1, "models", 2, "combos[0]")
		checkBool(cb1, "active", true, "combos[0]")
		cb2 := bridgeObjectAt(t, combos, 1, "combos[1]")
		checkStr(cb2, "strategy", "priority", "combos[1]")
		checkInt(cb2, "models", 0, "combos[1]")
		checkBool(cb2, "active", false, "combos[1]")
		cb3 := bridgeObjectAt(t, combos, 2, "combos[2]")
		checkStr(cb3, "strategy", "fallback", "combos[2]")
		checkInt(cb3, "models", 1, "combos[2]")
		checkBool(cb3, "active", true, "combos[2]")
	}
	keys := checkArray(doc, "keys", "GET /omniroute/status")
	if len(keys) != 1 {
		t.Errorf("omniroute keys = %d, ожидалось 1", len(keys))
	} else {
		key := bridgeObjectAt(t, keys, 0, "keys[0]")
		checkStr(key, "id", "k1", "keys[0]")
		checkStr(key, "name", "Key One", "keys[0]")
		checkInt(key, "models", 1, "keys[0]")
		checkBool(key, "noLog", true, "keys[0]")
		checkStr(key, "created", "2026-12-20", "keys[0]")
	}

	_, doc, _ = get("/omniroute/errors", bridgeReadToken, http.StatusOK)
	entries := checkArray(doc, "entries", "GET /omniroute/errors")
	if len(entries) != 3 {
		t.Errorf("omniroute errors entries = %d, ожидалось 3", len(entries))
	} else {
		e0 := bridgeObjectAt(t, entries, 0, "entries[0]")
		checkStr(e0, "time", "2026-12-20 10:11:12", "entries[0]")
		checkStr(e0, "level", "error", "entries[0]")
		checkStr(e0, "component", "router", "entries[0]")
		checkStr(e0, "message", "upstream failed token=***", "entries[0]")
		e1 := bridgeObjectAt(t, entries, 1, "entries[1]")
		checkStr(e1, "time", "2026-12-20 10:12:00", "entries[1]")
		checkStr(e1, "level", "WARN", "entries[1]")
		checkStr(e1, "component", "auth", "entries[1]")
		checkStr(e1, "message", "slow response Bearer ***", "entries[1]")
		e2 := bridgeObjectAt(t, entries, 2, "entries[2]")
		checkStr(e2, "time", "2026-12-20 10:14:00", "entries[2]")
		checkStr(e2, "level", "warning", "entries[2]")
		checkStr(e2, "component", "abcdefghijklmnopqrstuvwx", "entries[2]")
		if message, ok := e2["message"].(string); !ok || utf8.RuneCountInString(message) != 200 {
			t.Errorf("entries[2].message = %v, ожидалось 200 рун", e2["message"])
		}
	}
	_, doc, _ = get("/omniroute/errors?limit=1", bridgeReadToken, http.StatusOK)
	if entries = checkArray(doc, "entries", "GET /omniroute/errors?limit=1"); len(entries) != 1 {
		t.Errorf("omniroute errors?limit=1 entries = %d, ожидалось 1", len(entries))
	}
	_, doc, _ = get("/omniroute/errors?limit=abc", bridgeReadToken, http.StatusInternalServerError)
	checkStr(doc, "error", "internal error", "GET /omniroute/errors?limit=abc")

	_, doc, _ = get("/omniroute/new-key", bridgeReadToken, http.StatusOK)
	checkNull(doc, "key", "GET /omniroute/new-key")

	// /host/local-ai/status.
	_, doc, _ = get("/host/local-ai/status", bridgeReadToken, http.StatusOK)
	checkStr(doc, "host", "192.168.1.64", "GET /host/local-ai/status")
	wol := checkObject(doc, "wol", "GET /host/local-ai/status")
	checkBool(wol, "configured", true, "local-ai wol")
	checkBool(wol, "polling", false, "local-ai wol")
	checkInt(wol, "until", 0, "local-ai wol")
	checkStr(doc, "ssh", "ok", "GET /host/local-ai/status")
	model := checkObject(doc, "model", "GET /host/local-ai/status")
	checkStr(model, "url", modelURL+"/v1/models", "local-ai model")
	checkStr(model, "alias", "qwen2", "local-ai model")
	checkBool(model, "ready", true, "local-ai model")
	checkStr(doc, "state", "model", "GET /host/local-ai/status")
	checkStr(doc, "label", "Модель готова", "GET /host/local-ai/status")
	checkStr(doc, "detail", "SSH и модель отвечают", "GET /host/local-ai/status")

	// /weekbackup/status и /weekbackup/logs.
	_, doc, _ = get("/weekbackup/status", bridgeReadToken, http.StatusOK)
	units := checkObject(doc, "units", "GET /weekbackup/status")
	wbLocal := checkObject(units, "local", "weekbackup units")
	checkStr(wbLocal, "active", "inactive", "weekbackup units.local")
	checkStr(wbLocal, "sub", "dead", "weekbackup units.local")
	wbCloud := checkObject(units, "cloud", "weekbackup units")
	checkStr(wbCloud, "active", "failed", "weekbackup units.cloud")
	checkInt(wbCloud, "restarts", 3, "weekbackup units.cloud")
	checkInt(wbCloud, "exit", 1, "weekbackup units.cloud")
	wbVerify := checkObject(units, "verify", "weekbackup units")
	checkStr(wbVerify, "active", "inactive", "weekbackup units.verify")
	wbTimerLocal := checkObject(units, "timer_local", "weekbackup units")
	checkStr(wbTimerLocal, "active", "active", "weekbackup units.timer_local")
	checkStr(wbTimerLocal, "sub", "waiting", "weekbackup units.timer_local")
	wbTimerCloud := checkObject(units, "timer_cloud", "weekbackup units")
	checkStr(wbTimerCloud, "active", "active", "weekbackup units.timer_cloud")
	checkStr(wbTimerCloud, "sub", "waiting", "weekbackup units.timer_cloud")
	checkStr(doc, "last_success", "2026-12-25T06:00:00", "GET /weekbackup/status")
	age, ok := doc["age_hours"].(json.Number)
	if !ok || !strings.ContainsAny(age.String(), ".eE") {
		t.Errorf("weekbackup age_hours = %v, ожидался float (вид числа)", doc["age_hours"])
	}
	checkBool(doc, "cloud_configured", true, "GET /weekbackup/status")
	checkStr(doc, "cloud_provider", "yandex", "GET /weekbackup/status")
	cloudLast, ok := doc["cloud_last_line"].(string)
	if !ok || utf8.RuneCountInString(cloudLast) != 200 || !strings.HasPrefix(cloudLast, "2026-12-25 03:00:03 cloud backup ok ") {
		t.Errorf("weekbackup cloud_last_line = %v (рун %d), ожидалось 200 рун с префиксом", doc["cloud_last_line"], utf8.RuneCountInString(cloudLast))
	}
	checkStr(doc, "local_last_line", "2026-12-25 02:00:01 local snapshot ok token=***", "GET /weekbackup/status")
	checkStr(doc, "next_local", "Sun 2026-12-27 03:00:00 UTC", "GET /weekbackup/status")
	checkStr(doc, "next_cloud", "Sun 2026-12-27 04:30:00 UTC", "GET /weekbackup/status")

	_, doc, _ = get("/weekbackup/logs", bridgeReadToken, http.StatusOK)
	checkInt(doc, "tail", 40, "GET /weekbackup/logs")
	wbLines := checkArray(doc, "lines", "GET /weekbackup/logs")
	if len(wbLines) != 6 {
		t.Errorf("weekbackup/logs: строк %d, ожидалось 6: %v", len(wbLines), wbLines)
	} else {
		if wbLines[0] != "weekbackup-local: 2026-12-25 02:00:00 local backup started" {
			t.Errorf("weekbackup/logs lines[0] = %q", wbLines[0])
		}
		if wbLines[1] != "weekbackup-local: 2026-12-25 02:00:01 local snapshot ok token=***" {
			t.Errorf("weekbackup/logs lines[1] = %q", wbLines[1])
		}
		if wbLines[3] != "weekbackup-cloud: 2026-12-25 03:00:01 token=*** uploading" {
			t.Errorf("weekbackup/logs lines[3] = %q", wbLines[3])
		}
		last, ok := wbLines[5].(string)
		if !ok || utf8.RuneCountInString(last) != 300 || !strings.HasPrefix(last, "weekbackup-cloud: 2026-12-25 03:00:03 cloud backup ok ") {
			t.Errorf("weekbackup/logs lines[5] = %v (рун %d), ожидалось 300 рун с префиксом", wbLines[5], utf8.RuneCountInString(last))
		}
	}
	_, doc, _ = get("/weekbackup/logs?tail=2", bridgeReadToken, http.StatusOK)
	checkInt(doc, "tail", 2, "GET /weekbackup/logs?tail=2")
	wbLines = checkArray(doc, "lines", "GET /weekbackup/logs?tail=2")
	if len(wbLines) != 2 {
		t.Errorf("weekbackup/logs?tail=2: строк %d, ожидалось 2", len(wbLines))
	}
	_, doc, _ = get("/weekbackup/logs?tail=xyz", bridgeReadToken, http.StatusInternalServerError)
	checkStr(doc, "error", "internal error", "GET /weekbackup/logs?tail=xyz")

	// /network/status (виды чисел ping/loss/rx/tx — целочисленные float).
	_, doc, _ = get("/network/status", bridgeReadToken, http.StatusOK)
	checkBool(doc, "ok", true, "GET /network/status")
	gateway := checkObject(doc, "gateway", "GET /network/status")
	checkStr(gateway, "host", "192.168.1.1", "gateway")
	checkBool(gateway, "ok", true, "gateway")
	checkNum(gateway, "rtt_ms", "12.3", "gateway")
	checkNum(gateway, "loss", "0.0", "gateway")
	internet := checkObject(doc, "internet", "GET /network/status")
	checkStr(internet, "host", "1.1.1.1", "internet")
	checkBool(internet, "ok", true, "internet")
	checkNum(internet, "rtt_ms", "25.0", "internet")
	checkNum(internet, "loss", "33.3", "internet")
	dns := checkObject(doc, "dns", "GET /network/status")
	checkStr(dns, "host", "ya.ru", "dns")
	checkBool(dns, "ok", true, "dns")
	if _, ok := dns["ms"].(json.Number); !ok {
		t.Errorf("dns.ms = %v, ожидалось число", dns["ms"])
	}
	iface := checkObject(doc, "iface", "GET /network/status")
	checkStr(iface, "name", "eth0", "iface")
	checkNum(iface, "rx_mbps", "0.0", "iface")
	checkNum(iface, "tx_mbps", "0.0", "iface")
	clients := checkArray(doc, "clients", "GET /network/status")
	if len(clients) != 2 {
		t.Errorf("network clients = %d, ожидалось 2: %v", len(clients), clients)
	} else {
		first := bridgeObjectAt(t, clients, 0, "clients[0]")
		checkStr(first, "ip", "192.168.1.2", "clients[0]")
		checkStr(first, "mac", "aa:bb:cc:dd:ee:02", "clients[0]")
		checkStr(first, "state", "STALE", "clients[0]")
		checkStr(first, "dev", "eth0", "clients[0]")
		second := bridgeObjectAt(t, clients, 1, "clients[1]")
		checkStr(second, "ip", "192.168.1.10", "clients[1]")
		checkStr(second, "mac", "aa:bb:cc:dd:ee:10", "clients[1]")
		checkStr(second, "state", "REACHABLE", "clients[1]")
		checkStr(second, "dev", "eth0", "clients[1]")
	}
	checkInt(doc, "count", 2, "GET /network/status")

	// /updates/status (начальное состояние из updates.json).
	_, doc, _ = get("/updates/status", bridgeReadToken, http.StatusOK)
	targets := checkArray(doc, "targets", "GET /updates/status")
	if len(targets) != 4 {
		t.Errorf("updates targets = %d, ожидалось 4", len(targets))
	} else {
		names := []string{"hub", "homarr", "immich", "homeapp"}
		titles := []string{"Контур · git + образ", "Homarr · образ", "Immich · образы", "homeapp · код + образ"}
		for i := range names {
			row := bridgeObjectAt(t, targets, i, "updates targets")
			checkStr(row, "name", names[i], "updates targets")
			checkStr(row, "title", titles[i], "updates targets")
			checkBool(row, "running", false, "updates targets")
			checkNull(row, "job", "updates targets")
		}
		hubRow := bridgeObjectAt(t, targets, 0, "updates targets[0]")
		checkNull(hubRow, "last", "updates targets[0]")
		homarrRow := bridgeObjectAt(t, targets, 1, "updates targets[1]")
		last := checkObject(homarrRow, "last", "updates targets[1]")
		checkStr(last, "state", "done", "updates last.homarr")
		checkInt(last, "exit", 0, "updates last.homarr")
		checkNum(last, "time", "1766700000.5", "updates last.homarr")
		checkStr(last, "text", "25.12 10:00", "updates last.homarr")
		checkStr(last, "job", "abcdef123456", "updates last.homarr")
		checkStr(last, "tail", "ok", "updates last.homarr")
	}
	fix := checkObject(doc, "fix", "GET /updates/status")
	checkStr(fix, "target", "hub", "updates fix")
	checkStr(fix, "run_id", "run-seed", "updates fix")
	checkStr(fix, "state", "running", "updates fix")
	checkNum(fix, "started", "4102444800", "updates fix")
	checkStr(fix, "job", "seedjob0001", "updates fix")
	checkBool(doc, "fix_active", false, "GET /updates/status")
	checkBool(doc, "fix_enabled", false, "GET /updates/status")

	// /modules/status (начальное состояние из modules.json).
	_, doc, _ = get("/modules/status", bridgeReadToken, http.StatusOK)
	checkBool(doc, "ok", true, "GET /modules/status")
	modules := checkArray(doc, "modules", "GET /modules/status")
	if len(modules) != 7 {
		t.Errorf("modules = %d, ожидалось 7", len(modules))
	} else {
		hub := bridgeObjectAt(t, modules, 0, "modules[0]")
		checkStr(hub, "name", "hub", "modules[0]")
		checkStr(hub, "title", "Контур · Студия и viblearn", "modules[0]")
		checkBool(hub, "active", true, "modules[0]")
		checkNum(hub, "expires", "4102444800.0", "modules[0]")
		checkStr(hub, "until", "01.01 03:00", "modules[0]")
		if remaining, ok := hub["remaining"].(json.Number); !ok {
			t.Errorf("modules[0].remaining = %v, ожидалось число", hub["remaining"])
		} else if value, err := strconv.ParseInt(remaining.String(), 10, 64); err != nil || value <= 0 {
			t.Errorf("modules[0].remaining = %s, ожидалось положительное целое", remaining.String())
		}
		if text, ok := hub["remaining_text"].(string); !ok || !strings.Contains(text, "д") {
			t.Errorf("modules[0].remaining_text = %v, ожидалось текст с «д»", hub["remaining_text"])
		}
		checkBool(hub, "expiring", false, "modules[0]")
		checkBool(hub, "indefinite", false, "modules[0]")

		orbit := bridgeObjectAt(t, modules, 1, "modules[1]")
		checkStr(orbit, "name", "orbit", "modules[1]")
		checkBool(orbit, "active", true, "modules[1]")
		checkNum(orbit, "expires", "4102444800.5", "modules[1]")
		checkStr(orbit, "until", "01.01 03:00", "modules[1]")
		checkBool(orbit, "indefinite", false, "modules[1]")

		omniroute := bridgeObjectAt(t, modules, 2, "modules[2]")
		checkStr(omniroute, "name", "omniroute", "modules[2]")
		checkBool(omniroute, "active", false, "modules[2]")
		checkNull(omniroute, "expires", "modules[2]")
		checkNull(omniroute, "until", "modules[2]")
		checkNull(omniroute, "remaining", "modules[2]")
		checkStr(omniroute, "remaining_text", "", "modules[2]")
		checkBool(omniroute, "indefinite", false, "modules[2]")

		hermes := bridgeObjectAt(t, modules, 3, "modules[3]")
		checkStr(hermes, "name", "hermes", "modules[3]")
		checkBool(hermes, "active", true, "modules[3]")
		checkNull(hermes, "expires", "modules[3]")
		checkBool(hermes, "indefinite", true, "modules[3]")

		docmost := bridgeObjectAt(t, modules, 5, "modules[5]")
		checkStr(docmost, "name", "docmost", "modules[5]")
		checkBool(docmost, "active", true, "modules[5]")
		checkBool(docmost, "indefinite", true, "modules[5]")
	}
	alwaysOn := checkArray(doc, "always_on", "GET /modules/status")
	if len(alwaysOn) != 1 {
		t.Errorf("always_on = %d, ожидалось 1", len(alwaysOn))
	} else {
		row := bridgeObjectAt(t, alwaysOn, 0, "always_on[0]")
		checkStr(row, "name", "immich", "always_on[0]")
		checkStr(row, "title", "Immich · Фото", "always_on[0]")
	}

	// PUT → 501 у обоих (тела различаются: HTML BaseHTTPRequestHandler vs
	// текст Go — принятое расхождение, проверяется только статус).
	status, _, _ := bridgeHTTPDo(t, client, http.MethodPut, server.BaseURL+"/hermes/status", bridgeReadToken, "")
	if status != http.StatusNotImplemented {
		t.Errorf("PUT /hermes/status: статус %d, ожидался 501", status)
	}
}

// bridgeIntValue — целое значение поля (для подтеста жизненного цикла).
func bridgeIntValue(t *testing.T, object map[string]any, key string) int64 {
	t.Helper()
	number, ok := object[key].(json.Number)
	if !ok {
		t.Fatalf("%s = %v (%T), ожидалось число", key, object[key], object[key])
	}
	value, err := strconv.ParseInt(number.String(), 10, 64)
	if err != nil {
		t.Fatalf("%s = %s, ожидалось целое: %v", key, number.String(), err)
	}
	return value
}

// bridgeTryDecodeObject — мягкий разбор JSON-объекта (json.Number).
func bridgeTryDecodeObject(raw []byte) (map[string]any, bool) {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, false
	}
	object, ok := value.(map[string]any)
	return object, ok
}

// bridgeJobFlow — наблюдаемые результаты подтеста жизненного цикла задания.
type bridgeJobFlow struct {
	RestartStatus       int
	RestartIDLen        int
	RestartIDHex        bool
	RestartState        string
	RestartAction       string
	RestartDoneState    string
	RestartDoneExit     int64
	RestartDoneKeys     string
	RestartStartedKind  string
	RestartFinishedKind string
	DoneIDMatches       bool
	DoneAction          string

	FailedStatus int
	FailedState  string
	FailedExit   int64
	FailedError  string
	FailedKeys   string

	NoAuthStatus        int
	NoAuthError         string
	UnknownStatus       int
	UnknownError        string
	KeysInvalidStatus   int
	KeysInvalidError    string
	ImmichStatus        int
	ImmichError         string
	BadBodyStatus       int
	BadBodyError        string
	UpdateUnknownStatus int
	UpdateUnknownError  string
	FixStatus           int
	FixError            string
	FixRunID            string
}

func bridgeSortedKeys(object map[string]any) string {
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return strings.Join(keys, ",")
}

func bridgeNumberKind(lexeme string) string {
	if strings.ContainsAny(lexeme, ".eE") {
		return "float"
	}
	return "int"
}

// bridgeRunJobFlow выполняет сценарий на одном сервере и проверяет
// абсолютные ожидания (статусы, поля, санитизация, вид чисел).
func bridgeRunJobFlow(t *testing.T, server *Server) bridgeJobFlow {
	t.Helper()
	client := bridgeHTTPClient()
	var flow bridgeJobFlow
	do := func(method, path, token, body string) (int, map[string]any) {
		t.Helper()
		status, raw, _ := bridgeHTTPDo(t, client, method, server.BaseURL+path, token, body)
		var object map[string]any
		if len(raw) > 0 {
			decoded, ok := bridgeTryDecodeObject(raw)
			if !ok {
				t.Fatalf("%s %s: тело не JSON-объект: %s", method, path, raw)
			}
			object = decoded
		}
		return status, object
	}
	poll := func(jobID string) map[string]any {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			status, job := do(http.MethodGet, "/jobs/"+jobID, bridgeReadToken, "")
			if status != http.StatusOK {
				t.Fatalf("GET /jobs/%s: статус %d (%v)", jobID, status, job)
			}
			if state, _ := job["state"].(string); state != "running" {
				return job
			}
			if time.Now().After(deadline) {
				t.Fatalf("job %s не завершилось за 5 с: %v", jobID, job)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}

	// Успешное задание: POST /hermes/restart → job done, exit 0.
	status, created := do(http.MethodPost, "/hermes/restart", bridgeControlToken, "")
	flow.RestartStatus = status
	if status != http.StatusAccepted {
		t.Errorf("POST /hermes/restart: статус %d, ожидался 202 (%v)", status, created)
	}
	jobID := bridgeStringAt(t, created, "job_id", "POST /hermes/restart")
	flow.RestartIDLen = len(jobID)
	flow.RestartIDHex = len(jobID) == 12
	for _, ch := range jobID {
		if !strings.ContainsRune("0123456789abcdef", ch) {
			flow.RestartIDHex = false
		}
	}
	if !flow.RestartIDHex {
		t.Errorf("job_id = %q, ожидались 12 hex-символов", jobID)
	}
	checkStr := func(object map[string]any, key, want, what string) {
		t.Helper()
		if value, ok := object[key].(string); !ok || value != want {
			t.Errorf("%s: %s = %v, ожидалось %q", what, key, object[key], want)
		}
	}
	checkStr(created, "state", "running", "POST /hermes/restart")
	checkStr(created, "action", "hermes-gateway.service/restart", "POST /hermes/restart")
	flow.RestartState, _ = created["state"].(string)
	flow.RestartAction, _ = created["action"].(string)

	done := poll(jobID)
	flow.RestartDoneState, _ = done["state"].(string)
	flow.RestartDoneExit = bridgeIntValue(t, done, "exit")
	flow.RestartDoneKeys = bridgeSortedKeys(done)
	flow.DoneIDMatches = done["id"] == jobID
	flow.DoneAction, _ = done["action"].(string)
	if started, ok := done["started"].(json.Number); !ok {
		t.Errorf("job.started = %v, ожидалось число", done["started"])
	} else {
		flow.RestartStartedKind = bridgeNumberKind(started.String())
	}
	if finished, ok := done["finished"].(json.Number); !ok {
		t.Errorf("job.finished = %v, ожидалось число", done["finished"])
	} else {
		flow.RestartFinishedKind = bridgeNumberKind(finished.String())
	}
	if flow.RestartDoneState != "done" || flow.RestartDoneExit != 0 ||
		flow.RestartDoneKeys != "action,exit,finished,id,started,state" ||
		!flow.DoneIDMatches || flow.DoneAction != "hermes-gateway.service/restart" ||
		flow.RestartStartedKind != "float" || flow.RestartFinishedKind != "float" {
		t.Errorf("GET /jobs/%s: state=%v exit=%v keys=%q idMatch=%v action=%q started=%s finished=%s",
			jobID, done["state"], done["exit"], flow.RestartDoneKeys, flow.DoneIDMatches,
			flow.DoneAction, flow.RestartStartedKind, flow.RestartFinishedKind)
	}

	// Неуспешное задание: POST /omniroute/restart → job failed, exit 5,
	// error санитизирован (token=***).
	status, created = do(http.MethodPost, "/omniroute/restart", bridgeControlToken, "")
	flow.FailedStatus = status
	if status != http.StatusAccepted {
		t.Errorf("POST /omniroute/restart: статус %d, ожидался 202 (%v)", status, created)
	}
	failedID := bridgeStringAt(t, created, "job_id", "POST /omniroute/restart")
	failed := poll(failedID)
	flow.FailedState, _ = failed["state"].(string)
	flow.FailedExit = bridgeIntValue(t, failed, "exit")
	flow.FailedError, _ = failed["error"].(string)
	flow.FailedKeys = bridgeSortedKeys(failed)
	if flow.FailedState != "failed" || flow.FailedExit != 5 ||
		flow.FailedError != "Job for omniroute.service failed: token=***" ||
		flow.FailedKeys != "action,error,exit,finished,id,started,state" {
		t.Errorf("GET /jobs/%s: state=%v exit=%v error=%q keys=%q",
			failedID, failed["state"], failed["exit"], flow.FailedError, flow.FailedKeys)
	}

	// Ошибки авторизации/валидации/маршрутизации (положительные якоря POST).
	status, doc := do(http.MethodPost, "/hermes/restart", bridgeReadToken, "")
	flow.NoAuthStatus = status
	flow.NoAuthError, _ = doc["error"].(string)
	if status != http.StatusUnauthorized || flow.NoAuthError != "unauthorized" {
		t.Errorf("POST /hermes/restart с read-токеном: статус %d error=%q", status, flow.NoAuthError)
	}
	status, doc = do(http.MethodPost, "/hermes/nope", bridgeControlToken, "")
	flow.UnknownStatus = status
	flow.UnknownError, _ = doc["error"].(string)
	if status != http.StatusNotFound || flow.UnknownError != "not found" {
		t.Errorf("POST /hermes/nope: статус %d error=%q", status, flow.UnknownError)
	}
	status, doc = do(http.MethodPost, "/omniroute/keys", bridgeControlToken, `{"name":"bad!"}`)
	flow.KeysInvalidStatus = status
	flow.KeysInvalidError, _ = doc["error"].(string)
	if status != http.StatusUnprocessableEntity || flow.KeysInvalidError != "invalid key name" {
		t.Errorf("POST /omniroute/keys bad: статус %d error=%q", status, flow.KeysInvalidError)
	}
	status, doc = do(http.MethodPost, "/modules/immich/on", bridgeControlToken, "")
	flow.ImmichStatus = status
	flow.ImmichError, _ = doc["error"].(string)
	if status != http.StatusUnprocessableEntity || flow.ImmichError != "module is always on" {
		t.Errorf("POST /modules/immich/on: статус %d error=%q", status, flow.ImmichError)
	}
	status, doc = do(http.MethodPost, "/modules/hub/on", bridgeControlToken, `{bad`)
	flow.BadBodyStatus = status
	flow.BadBodyError, _ = doc["error"].(string)
	if status != http.StatusUnprocessableEntity || flow.BadBodyError != "invalid body" {
		t.Errorf("POST /modules/hub/on битое тело: статус %d error=%q", status, flow.BadBodyError)
	}
	status, doc = do(http.MethodPost, "/updates/nope", bridgeControlToken, "")
	flow.UpdateUnknownStatus = status
	flow.UpdateUnknownError, _ = doc["error"].(string)
	if status != http.StatusNotFound || flow.UpdateUnknownError != "not found" {
		t.Errorf("POST /updates/nope: статус %d error=%q", status, flow.UpdateUnknownError)
	}
	status, doc = do(http.MethodPost, "/updates/hub/fix", bridgeControlToken, "")
	flow.FixStatus = status
	flow.FixError, _ = doc["error"].(string)
	flow.FixRunID, _ = doc["run_id"].(string)
	if status != http.StatusConflict || flow.FixError != "fix worker already running" || flow.FixRunID != "run-seed" {
		t.Errorf("POST /updates/hub/fix: статус %d error=%q run_id=%q", status, flow.FixError, flow.FixRunID)
	}
	return flow
}

func TestBridgeParity(t *testing.T) {
	if os.Getenv("PARITY") != "1" {
		t.Skip("PARITY!=1: дифференциальная сверка lab-bridge пропущена")
	}
	python := os.Getenv("PARITY_PYTHON")
	if python == "" {
		python = "/tmp/ha-venv/bin/python"
	}
	if info, err := os.Stat(python); err != nil || info.IsDir() {
		t.Fatalf("PARITY_PYTHON=%q недоступен: %v", python, err)
	}
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatalf("путь репозитория: %v", err)
	}
	script, err := filepath.Abs(filepath.Join("..", "lab-bridge", "lab_bridge.py"))
	if err != nil {
		t.Fatalf("путь lab_bridge.py: %v", err)
	}
	if _, err := os.Stat(script); err != nil {
		t.Fatalf("нет файла %s: %v", script, err)
	}

	base := t.TempDir()
	shimDir := filepath.Join(base, "bin")
	bridgeWriteShims(t, shimDir)

	pyState := filepath.Join(base, "python-state")
	goState := filepath.Join(base, "go-state")
	bridgeWriteStateFixtures(t, pyState)
	bridgeWriteStateFixtures(t, goState)
	pyShimState := filepath.Join(base, "python-shim-state")
	goShimState := filepath.Join(base, "go-shim-state")
	bridgeWriteShimState(t, pyShimState)
	bridgeWriteShimState(t, goShimState)

	sshDir := filepath.Join(base, "ssh")
	if err := os.MkdirAll(sshDir, 0o755); err != nil {
		t.Fatalf("каталог ssh: %v", err)
	}
	sshKey := filepath.Join(sshDir, "id_ed25519")
	knownHosts := filepath.Join(sshDir, "known_hosts")
	if err := os.WriteFile(sshKey, []byte("parity-key\n"), 0o600); err != nil {
		t.Fatalf("ssh key: %v", err)
	}
	if err := os.WriteFile(knownHosts, []byte("parity-host\n"), 0o644); err != nil {
		t.Fatalf("known_hosts: %v", err)
	}
	updatesDir := filepath.Join(base, "scripts")
	if err := os.MkdirAll(updatesDir, 0o755); err != nil {
		t.Fatalf("каталог UPDATES_DIR: %v", err)
	}

	omniURL := bridgeStartFakeOmni(t)
	modelURL := bridgeStartFakeModel(t)

	goBinary := bridgeBuildGoBinary(t, repoRoot)
	pyPort, err := freePort()
	if err != nil {
		t.Fatalf("свободный порт python: %v", err)
	}
	goPort, err := freePort()
	if err != nil {
		t.Fatalf("свободный порт go: %v", err)
	}
	pyEnv := bridgeServerEnv(bridgeEnvParams{
		shimDir: shimDir, stateDir: pyState, shimStateDir: pyShimState,
		updatesDir: updatesDir, sshKey: sshKey, knownHosts: knownHosts,
		omniURL: omniURL, modelURL: modelURL, port: pyPort,
	}, true)
	goEnv := bridgeServerEnv(bridgeEnvParams{
		shimDir: shimDir, stateDir: goState, shimStateDir: goShimState,
		updatesDir: updatesDir, sshKey: sshKey, knownHosts: knownHosts,
		omniURL: omniURL, modelURL: modelURL, port: goPort,
	}, false)
	pyServer := StartPython(t, python, script, pyEnv, filepath.Join(repoRoot, "lab-bridge"))
	goServer := bridgeStartGoBinary(t, goBinary, goPort, goEnv, base)

	t.Run("anchors python", func(t *testing.T) { bridgeGetAnchors(t, pyServer, modelURL) })
	t.Run("anchors go", func(t *testing.T) { bridgeGetAnchors(t, goServer, modelURL) })

	pyProxy := bridgeStartProxy(t, pyServer.BaseURL, bridgeProxyOptions{tokenRead: bridgeReadToken, waitUpdates: true})
	goProxy := bridgeStartProxy(t, goServer.BaseURL, bridgeProxyOptions{tokenRead: bridgeReadToken, waitUpdates: true})

	cases := bridgeCases()
	t.Logf("bridge parity: %d кейсов", len(cases))
	Compare(t, pyProxy, goProxy, cases, map[string][]string{})

	t.Run("job lifecycle", func(t *testing.T) {
		pyFlow := bridgeRunJobFlow(t, pyServer)
		goFlow := bridgeRunJobFlow(t, goServer)
		if pyFlow != goFlow {
			t.Errorf("жизненный цикл задания различается:\npython=%+v\ngo=%+v", pyFlow, goFlow)
		}
	})
}
