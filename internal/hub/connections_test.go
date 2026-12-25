package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Faton6/home-lab/internal/jsonx"
)

const connFirstJSON = `{"title":"Тест","check":"Проверка","next":"Далее","tg":"Текст","x":"Text","li":"Text","source":"https://example.test/a"}`

// connTestWeb — минимальная статика hub для тестов connections.
func connTestWeb() fstest.MapFS {
	return fstest.MapFS{
		"first.json": &fstest.MapFile{Data: []byte(connFirstJSON)},
		"brief.md":   &fstest.MapFile{Data: []byte("# Бриф\n")},
	}
}

func baseConnEnv() map[string]string {
	return map[string]string{
		"PUBLIC_URL":   "https://studio.example",
		"HUB_PASSWORD": strings.Repeat("a", 20),
	}
}

func connConfig(dir string, env map[string]string, baseURLs map[string]string) Config {
	return Config{
		DataDir:  dir,
		Web:      connTestWeb(),
		Env:      func(key string) string { return env[key] },
		Now:      func() time.Time { return time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC) },
		BaseURLs: baseURLs,
	}
}

func newConnApp(t *testing.T, env map[string]string, baseURLs map[string]string) (*App, string) {
	t.Helper()
	dir := t.TempDir()
	app, err := New(connConfig(dir, env, baseURLs))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() {
		if err := app.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return app, dir
}

func connStrPtr(s string) *string { return &s }

func updateOK(t *testing.T, app *App, values map[string]*string) {
	t.Helper()
	bad, err := app.UpdateConnections(values)
	if err != nil || bad != "" {
		t.Fatalf("UpdateConnections(%v): bad=%q err=%v", values, bad, err)
	}
}

// describeItems — плоский индекс items из DescribeConnections по ключу поля.
func describeItems(t *testing.T, described map[string]any) map[string]map[string]any {
	t.Helper()
	groups, ok := described["groups"].([]map[string]any)
	if !ok {
		t.Fatalf("describe: groups имеет тип %T", described["groups"])
	}
	items := map[string]map[string]any{}
	for _, group := range groups {
		groupItems, ok := group["items"].([]map[string]any)
		if !ok {
			t.Fatalf("describe: items группы %v имеют тип %T", group["title"], group["items"])
		}
		for _, item := range groupItems {
			key, _ := item["key"].(string)
			items[key] = item
		}
	}
	return items
}

func describeGroup(t *testing.T, described map[string]any, title string) map[string]any {
	t.Helper()
	groups, ok := described["groups"].([]map[string]any)
	if !ok {
		t.Fatalf("describe: groups имеет тип %T", described["groups"])
	}
	for _, group := range groups {
		if group["title"] == title {
			return group
		}
	}
	t.Fatalf("describe: группа %q не найдена", title)
	return nil
}

func TestChecks(t *testing.T) {
	type hit struct {
		method, path, query string
		header              http.Header
		body                string
	}
	var mu sync.Mutex
	var hits []hit
	const jsonFixture = `{"data":[{"id":"deepseek-flash"}],"assets":{"items":[]},"installed":true,"res":"pong","result":{"type":"private","id":7}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		hits = append(hits, hit{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Clone(), string(body)})
		mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/discovery"):
			_, _ = io.WriteString(w, "<wopi-discovery/>")
		case strings.HasPrefix(r.URL.Path, "/redirect"):
			http.Redirect(w, r, "/redirected", http.StatusFound)
		case strings.HasPrefix(r.URL.Path, "/badjson"):
			_, _ = io.WriteString(w, "not json")
		case strings.HasPrefix(r.URL.Path, "/wrongmodel"):
			_, _ = io.WriteString(w, `{"models":[{"name":"other"}]}`)
		case strings.HasPrefix(r.URL.Path, "/wrongshape"):
			_, _ = io.WriteString(w, `{"unexpected":true}`)
		case strings.HasPrefix(r.URL.Path, "/status500"):
			w.WriteHeader(http.StatusInternalServerError)
		case strings.HasSuffix(r.URL.Path, "/bot123:example/getChat"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"result":{"type":"channel"}}`)
		case strings.HasPrefix(r.URL.Path, "/2/users/me"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"data":{"id":"42","username":"studio_x"}}`)
		case strings.HasPrefix(r.URL.Path, "/v2/userinfo"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"sub":"abc"}`)
		case strings.HasPrefix(r.URL.Path, "/v24.0/"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"1234"}`)
		case strings.HasPrefix(r.URL.Path, "/api/albums/"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"assets":[]}`)
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, jsonFixture)
		}
	}))
	defer srv.Close()

	env := baseConnEnv()
	env["IMMICH_URL"] = srv.URL
	env["CLOUD_CHECK"] = srv.URL + "/status.php"
	env["OFFICE_CHECK"] = srv.URL + "/hosting/discovery"
	env["PORT_CHECK"] = ""
	baseURLs := map[string]string{
		"deepseek":  srv.URL,
		"telegram":  srv.URL,
		"x":         srv.URL,
		"linkedin":  srv.URL,
		"instagram": srv.URL,
	}
	app, _ := newConnApp(t, env, baseURLs)
	updateOK(t, app, map[string]*string{
		"DEEPSEEK_API_KEY": connStrPtr("private"),
		"IMMICH_KEY":       connStrPtr("private"),
		"ALERT_BOT":        connStrPtr("1:mock"),
		"ALERT_OWNER":      connStrPtr("7"),
	})

	results := app.Diagnose(context.Background())

	mu.Lock()
	gotHits := append([]hit(nil), hits...)
	mu.Unlock()
	allowed := []string{"/getChat", "/models", "/metadata", "/ping", "/status.php", "/discovery"}
	if len(gotHits) != 6 {
		t.Fatalf("HTTP-запросов %d, ожидалось 6: %+v", len(gotHits), gotHits)
	}
	for _, h := range gotHits {
		ok := false
		for _, suffix := range allowed {
			if strings.HasSuffix(h.path, suffix) {
				ok = true
				break
			}
		}
		if !ok {
			t.Errorf("неожиданный URL запроса: %s", h.path)
		}
	}

	available := 0
	for _, status := range results {
		if status == "Доступно" {
			available++
		}
	}
	if available != 6 {
		t.Errorf("Доступно = %d, ожидалось 6: %v", available, results)
	}
	if len(results) != 9 {
		t.Errorf("пунктов диагностики %d, ожидалось 9: %v", len(results), results)
	}
	for _, name := range []string{"Immich", "Nextcloud", "Collabora", "Immich · поиск", "DeepSeek", "Telegram · личный чат"} {
		if results[name] != "Доступно" {
			t.Errorf("%s = %q, ожидалось Доступно", name, results[name])
		}
	}
	if got := results["Ollama"]; got != "Не настроено" {
		t.Errorf("Ollama = %q, ожидалось Не настроено", got)
	}
	if got := results["Hermes · Gateway"]; got != "Не задан адрес Gateway" {
		t.Errorf("Hermes · Gateway = %q, ожидалось Не задан адрес Gateway", got)
	}
	if got := results["Hermes · курсы"]; got != "Нет привязки" {
		t.Errorf("Hermes · курсы = %q, ожидалось Нет привязки", got)
	}
	encoded, err := jsonx.Marshal(results)
	if err != nil {
		t.Fatalf("Marshal результатов: %v", err)
	}
	if strings.Contains(string(encoded), "private") {
		t.Errorf("секрет в результатах диагностики: %s", encoded)
	}

	byPath := map[string]hit{}
	for _, h := range gotHits {
		byPath[h.path] = h
	}
	if h, ok := byPath["/models"]; !ok || h.method != "GET" || h.header.Get("Authorization") != "Bearer private" {
		t.Errorf("DeepSeek /models: %+v", h)
	}
	if h, ok := byPath["/api/search/metadata"]; !ok || h.method != "POST" || h.header.Get("x-api-key") != "private" {
		t.Errorf("Immich · поиск: %+v", h)
	} else {
		v, err := decodeJSON([]byte(h.body))
		if err != nil {
			t.Fatalf("тело поиска Immich: %v (%q)", err, h.body)
		}
		body, _ := v.(map[string]any)
		if body["size"] != json.Number("1") || body["visibility"] != "timeline" {
			t.Errorf("тело поиска Immich = %v", body)
		}
	}
	if h, ok := byPath["/bot1:mock/getChat"]; !ok || h.method != "POST" {
		t.Errorf("Telegram getChat: %+v", h)
	} else {
		v, err := decodeJSON([]byte(h.body))
		if err != nil {
			t.Fatalf("тело getChat: %v (%q)", err, h.body)
		}
		body, _ := v.(map[string]any)
		if body["chat_id"] != "7" {
			t.Errorf("chat_id = %v, ожидалось \"7\"", body["chat_id"])
		}
	}

	t.Run("extended-providers", func(t *testing.T) {
		updateOK(t, app, map[string]*string{
			"TG_PUBLISH_BOT": connStrPtr("123:example"),
			"TG_CHANNEL":     connStrPtr("@sample"),
			"X_TOKEN":        connStrPtr("x-secret"),
			"X_NAME":         connStrPtr("@studio_x"),
			"LI_TOKEN":       connStrPtr("li-secret"),
			"LI_PERSON":      connStrPtr("urn:li:person:abc"),
			"IG_TOKEN":       connStrPtr("ig-secret"),
			"IG_ACCOUNT":     connStrPtr("1234"),
			"IMMICH_ALBUM":   connStrPtr("abc-123"),
		})
		mu.Lock()
		hits = nil
		mu.Unlock()
		extended := app.Diagnose(context.Background())
		for _, name := range []string{
			"Telegram · личный чат", "Telegram · канал", "X · профиль",
			"LinkedIn · профиль (OpenID)", "Instagram · профиль", "Immich · альбом",
		} {
			if extended[name] != "Доступно" {
				t.Errorf("%s = %q, ожидалось Доступно", name, extended[name])
			}
		}
		encoded, err := jsonx.Marshal(extended)
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		if strings.Contains(string(encoded), "secret") {
			t.Errorf("секрет в результатах диагностики: %s", encoded)
		}
		mu.Lock()
		gotHits := append([]hit(nil), hits...)
		mu.Unlock()
		byPath := map[string]hit{}
		for _, h := range gotHits {
			byPath[h.path] = h
		}
		if h := byPath["/2/users/me"]; h.method != "GET" || h.header.Get("Authorization") != "Bearer x-secret" {
			t.Errorf("X · профиль запрос: %+v", h)
		}
		if h := byPath["/v2/userinfo"]; h.method != "GET" || h.header.Get("Authorization") != "Bearer li-secret" {
			t.Errorf("LinkedIn запрос: %+v", h)
		}
		if h := byPath["/v24.0/1234"]; h.method != "GET" || h.header.Get("Authorization") != "Bearer ig-secret" || h.query != "fields=id" {
			t.Errorf("Instagram запрос: %+v", h)
		}
		if h := byPath["/api/albums/abc-123"]; h.method != "GET" || h.header.Get("x-api-key") != "private" {
			t.Errorf("Immich · альбом запрос: %+v", h)
		}
		if h := byPath["/bot123:example/getChat"]; h.method != "POST" || h.body != `{"chat_id":"@sample"}` {
			t.Errorf("Telegram · канал запрос: %+v", h)
		}
	})

	t.Run("check-statuses", func(t *testing.T) {
		cases := []struct{ suffix, want string }{
			{"/redirect", "HTTP 302"},
			{"/badjson", "Нет связи"},
			{"/wrongshape", "Неожиданный ответ"},
			{"/wrongmodel", "Проверьте ответ или модель"},
			{"/status500", "HTTP 500"},
		}
		for _, tc := range cases {
			env["VISION_URL"] = srv.URL + tc.suffix
			if got := app.Diagnose(context.Background())["Ollama"]; got != tc.want {
				t.Errorf("VISION_URL=%s: Ollama = %q, ожидалось %q", tc.suffix, got, tc.want)
			}
		}
		mu.Lock()
		defer mu.Unlock()
		for _, h := range hits {
			if h.path == "/redirected" {
				t.Errorf("редирект был выполнен: %+v", h)
			}
		}
	})

	t.Run("network-errors", func(t *testing.T) {
		closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		closedURL := closed.URL
		closed.Close()
		env["VISION_URL"] = closedURL
		if got := app.Diagnose(context.Background())["Ollama"]; got != "Нет связи" {
			t.Errorf("закрытый сервер: Ollama = %q, ожидалось Нет связи", got)
		}
		tlsSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		tlsSrv.Config.ErrorLog = log.New(io.Discard, "", 0)
		tlsSrv.StartTLS()
		defer tlsSrv.Close()
		env["VISION_URL"] = tlsSrv.URL
		if got := app.Diagnose(context.Background())["Ollama"]; got != "Ошибка TLS" {
			t.Errorf("TLS: Ollama = %q, ожидалось Ошибка TLS", got)
		}
		env["VISION_URL"] = ""
	})
}

func TestManagerNotificationsOnly(t *testing.T) {
	env := baseConnEnv()
	app, _ := newConnApp(t, env, nil)

	env["MANAGER_BOT"] = "1:mock"
	env["MANAGER_OWNER"] = "7"
	if bot, owner := app.Alerts(); bot != "1:mock" || owner != "7" {
		t.Fatalf("Alerts() = %q, %q, ожидались 1:mock, 7", bot, owner)
	}
	if app.Configured()["tg"] {
		t.Fatalf("MANAGER_* не должны настраивать публикацию tg: %v", app.Configured())
	}
	env["MANAGER_OWNER"] = "-100"
	if bot, owner := app.Alerts(); bot != "" || owner != "" {
		t.Fatalf("Alerts() с MANAGER_OWNER=-100 = %q, %q, ожидались пустые", bot, owner)
	}
	// TG_BOT == MANAGER_BOT: bot() в Python не опрашивает Telegram (сам bot() — Task 11).
	env["TG_BOT"] = "1:mock"
	env["TG_OWNER"] = "7"
	if bot, owner := app.Alerts(); bot != "1:mock" || owner != "7" {
		t.Fatalf("Alerts() с TG_BOT/TG_OWNER = %q, %q", bot, owner)
	}
	if app.Configured()["tg"] {
		t.Fatalf("TG_BOT без TG_CHANNEL не включает публикацию tg: %v", app.Configured())
	}
	updateOK(t, app, map[string]*string{"ALERT_BOT": connStrPtr("2:mock"), "ALERT_OWNER": connStrPtr("9")})
	if bot, owner := app.Alerts(); bot != "2:mock" || owner != "9" {
		t.Fatalf("Alerts() после сохранения ALERT_* = %q, %q, ожидались 2:mock, 9", bot, owner)
	}
	if app.Configured()["tg"] {
		t.Fatalf("ALERT_* не должны настраивать публикацию tg: %v", app.Configured())
	}
}

func TestGroupStorageAndRedaction(t *testing.T) {
	env := baseConnEnv()
	app, dir := newConnApp(t, env, nil)
	updateOK(t, app, map[string]*string{
		"DEEPSEEK_API_KEY": connStrPtr("fixture-secret"),
		"DEEPSEEK_MODEL":   connStrPtr("model-2"),
	})

	file := filepath.Join(dir, "connections.json")
	info, err := os.Stat(file)
	if err != nil {
		t.Fatalf("stat connections.json: %v", err)
	}
	if runtime.GOOS != "windows" {
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("права connections.json = %o, ожидалось 600", perm)
		}
	}

	described := app.DescribeConnections()
	encoded, err := jsonx.Marshal(described)
	if err != nil {
		t.Fatalf("Marshal describe: %v", err)
	}
	if strings.Contains(string(encoded), "fixture-secret") {
		t.Errorf("секрет в describe: %s", encoded)
	}
	if !strings.Contains(string(encoded), "model-2") {
		t.Errorf("model-2 не найден в describe: %s", encoded)
	}
	if paired, ok := described["paired"].(bool); !ok || paired {
		t.Errorf("describe paired = %v, ожидалось false", described["paired"])
	}

	var generic map[string]any
	if err := json.Unmarshal(encoded, &generic); err != nil {
		t.Fatalf("describe не JSON: %v", err)
	}
	groups, ok := generic["groups"].([]any)
	if !ok || len(groups) != 9 {
		t.Fatalf("describe groups = %v, ожидалось 9 групп", generic["groups"])
	}
	wantTitles := []string{
		"DeepSeek · курсы", "Hermes · исследования", "Immich · медиатека",
		"Ollama · описание кадров", "Telegram · уведомления", "Telegram · публикации",
		"X", "LinkedIn", "Instagram · профессиональный аккаунт",
	}
	wantHints := map[string]string{
		"Hermes · исследования":                "На сервере нужен HERMES_SOCKET или HERMES_URL. Одного ключа недостаточно.",
		"Ollama · описание кадров":             "На сервере нужен VISION_URL. Укажите адрес локального Ollama.",
		"Instagram · профессиональный аккаунт": "Для личного аккаунта оставьте поля пустыми и используйте ZIP.",
	}
	titles := make([]string, 0, len(groups))
	for _, raw := range groups {
		group, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("группа не объект: %T", raw)
		}
		title, _ := group["title"].(string)
		titles = append(titles, title)
		if _, ok := group["items"].([]any); !ok {
			t.Errorf("items группы %q не список", title)
		}
		hint, ok := group["hint"].(string)
		if !ok {
			t.Errorf("hint группы %q не строка", title)
		}
		if hint != wantHints[title] {
			t.Errorf("hint группы %q = %q, ожидалось %q", title, hint, wantHints[title])
		}
	}
	if !reflect.DeepEqual(titles, wantTitles) {
		t.Errorf("порядок групп = %v, ожидалось %v", titles, wantTitles)
	}

	items := describeItems(t, described)
	keyItem := items["DEEPSEEK_API_KEY"]
	if keyItem == nil {
		t.Fatalf("нет поля DEEPSEEK_API_KEY в describe")
	}
	if keyItem["secret"] != true || keyItem["configured"] != true || keyItem["overridden"] != true || keyItem["value"] != "" {
		t.Errorf("DEEPSEEK_API_KEY в describe = %v", keyItem)
	}
	modelItem := items["DEEPSEEK_MODEL"]
	if modelItem == nil {
		t.Fatalf("нет поля DEEPSEEK_MODEL в describe")
	}
	if modelItem["secret"] != false || modelItem["configured"] != true || modelItem["overridden"] != true || modelItem["value"] != "model-2" {
		t.Errorf("DEEPSEEK_MODEL в describe = %v", modelItem)
	}

	// Валидация: ALERT_OWNER без ALERT_BOT и неизвестное поле.
	bad, err := app.UpdateConnections(map[string]*string{"ALERT_OWNER": connStrPtr("9")})
	if err == nil || !errors.Is(err, ErrInvalid) || bad != "ALERT_OWNER" {
		t.Fatalf("ALERT_OWNER без ALERT_BOT: bad=%q err=%v", bad, err)
	}
	bad, err = app.UpdateConnections(map[string]*string{"HERMES_URL": connStrPtr("https://other.invalid")})
	if err == nil || !errors.Is(err, ErrInvalid) || bad != "" {
		t.Fatalf("HERMES_URL: bad=%q err=%v", bad, err)
	}
	if modelItem := describeItems(t, app.DescribeConnections())["DEEPSEEK_MODEL"]; modelItem["value"] != "model-2" {
		t.Errorf("отклонённые обновления изменили состояние: %v", modelItem)
	}

	updateOK(t, app, map[string]*string{"IMMICH_KEY": connStrPtr("media-secret")})
	updateOK(t, app, map[string]*string{"DEEPSEEK_API_KEY": nil, "DEEPSEEK_MODEL": nil})

	if got := app.env("IMMICH_KEY"); got != "media-secret" {
		t.Errorf("env(IMMICH_KEY) = %q, ожидалось media-secret", got)
	}
	if got := app.env("DEEPSEEK_MODEL"); got != "" {
		t.Errorf("env(DEEPSEEK_MODEL) = %q, ожидалось пусто", got)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("чтение connections.json: %v", err)
	}
	if strings.Contains(string(raw), "DEEPSEEK_MODEL") || strings.Contains(string(raw), "DEEPSEEK_API_KEY") {
		t.Errorf("удалённые поля остались в connections.json: %s", raw)
	}
	if !strings.Contains(string(raw), "IMMICH_KEY") {
		t.Errorf("IMMICH_KEY не сохранён в connections.json: %s", raw)
	}
	items = describeItems(t, app.DescribeConnections())
	if got := items["DEEPSEEK_MODEL"]; got["configured"] != false || got["overridden"] != false || got["value"] != "" {
		t.Errorf("DEEPSEEK_MODEL после reset = %v", got)
	}
	if got := items["DEEPSEEK_API_KEY"]; got["configured"] != false || got["overridden"] != false {
		t.Errorf("DEEPSEEK_API_KEY после reset = %v", got)
	}

	// load() при New подхватывает сохранённое.
	reloaded, err := New(connConfig(dir, env, nil))
	if err != nil {
		t.Fatalf("New (перезагрузка): %v", err)
	}
	defer reloaded.Close()
	if got := reloaded.env("IMMICH_KEY"); got != "media-secret" {
		t.Errorf("после перезагрузки env(IMMICH_KEY) = %q, ожидалось media-secret", got)
	}
	reloadedItems := describeItems(t, reloaded.DescribeConnections())
	if got := reloadedItems["IMMICH_KEY"]; got["configured"] != true || got["overridden"] != true {
		t.Errorf("IMMICH_KEY после перезагрузки = %v", got)
	}

	t.Run("fallback-to-env-default", func(t *testing.T) {
		env2 := baseConnEnv()
		env2["DEEPSEEK_MODEL"] = "model-env"
		app2, _ := newConnApp(t, env2, nil)
		item := describeItems(t, app2.DescribeConnections())["DEEPSEEK_MODEL"]
		if item["value"] != "model-env" || item["overridden"] != false {
			t.Errorf("до сохранения DEEPSEEK_MODEL = %v, ожидалось model-env из env", item)
		}
		updateOK(t, app2, map[string]*string{"DEEPSEEK_MODEL": connStrPtr("model-2")})
		if got := app2.env("DEEPSEEK_MODEL"); got != "model-2" {
			t.Errorf("сохранённое значение не перекрыло env: %q", got)
		}
		item = describeItems(t, app2.DescribeConnections())["DEEPSEEK_MODEL"]
		if item["value"] != "model-2" || item["overridden"] != true {
			t.Errorf("после сохранения DEEPSEEK_MODEL = %v", item)
		}
		updateOK(t, app2, map[string]*string{"DEEPSEEK_MODEL": nil})
		if got := app2.env("DEEPSEEK_MODEL"); got != "model-env" {
			t.Errorf("после удаления env(DEEPSEEK_MODEL) = %q, ожидалось model-env", got)
		}
		item = describeItems(t, app2.DescribeConnections())["DEEPSEEK_MODEL"]
		if item["value"] != "model-env" || item["overridden"] != false {
			t.Errorf("после удаления DEEPSEEK_MODEL = %v", item)
		}
	})

	t.Run("hermes-hints", func(t *testing.T) {
		env3 := baseConnEnv()
		app3, _ := newConnApp(t, env3, nil)
		hint := func() string {
			group := describeGroup(t, app3.DescribeConnections(), "Hermes · исследования")
			hint, _ := group["hint"].(string)
			return hint
		}
		if got := hint(); got != "На сервере нужен HERMES_SOCKET или HERMES_URL. Одного ключа недостаточно." {
			t.Errorf("hint без адреса = %q", got)
		}
		env3["HERMES_URL"] = "http://hermes.test"
		if got := hint(); got != "Адрес задан на сервере" {
			t.Errorf("hint с HERMES_URL = %q", got)
		}
		env3["HERMES_SOCKET"] = "/tmp/hermes.sock"
		if got := hint(); got != "Закрытый локальный прокси" {
			t.Errorf("hint с HERMES_SOCKET = %q", got)
		}
	})
}

func TestPublicationAccounts(t *testing.T) {
	env := baseConnEnv()
	app, dir := newConnApp(t, env, nil)

	// IG_TOKEN без IG_ACCOUNT — ошибка валидации с полем IG_ACCOUNT (422 в HTTP).
	bad, err := app.UpdateConnections(map[string]*string{"IG_TOKEN": connStrPtr("secret")})
	if err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("IG_TOKEN без IG_ACCOUNT: bad=%q err=%v, ожидалась ошибка валидации", bad, err)
	}
	if bad != "IG_ACCOUNT" {
		t.Errorf("badField = %q, ожидалось IG_ACCOUNT", bad)
	}

	updateOK(t, app, map[string]*string{
		"TG_CHANNEL":     connStrPtr("@sample"),
		"TG_PUBLISH_BOT": connStrPtr("123:example"),
		"X_TOKEN":        connStrPtr("secret"),
		"LI_PERSON":      connStrPtr("urn:li:person:sample"),
		"LI_TOKEN":       connStrPtr("secret"),
		"IG_TOKEN":       connStrPtr("secret"),
		"IG_ACCOUNT":     connStrPtr("123"),
	})

	configured := app.Configured()
	for _, net := range []string{"tg", "x", "li", "ig"} {
		if !configured[net] {
			t.Errorf("Configured()[%q] = false, ожидалось true: %v", net, configured)
		}
	}
	if bot, owner := app.Alerts(); bot != "" || owner != "" {
		t.Errorf("Alerts() = %q, %q, ожидались пустые", bot, owner)
	}
	if got := app.env("TG_BOT"); got != "" {
		t.Errorf("TG_BOT = %q, ожидалось пусто", got)
	}
	described := app.DescribeConnections()
	if paired, _ := described["paired"].(bool); paired {
		t.Errorf("describe paired = true, ожидалось false")
	}
	items := describeItems(t, described)
	for key, item := range items {
		if secret, _ := item["secret"].(bool); secret {
			if value, _ := item["value"].(string); value != "" {
				t.Errorf("секретное поле %s показало value %q", key, value)
			}
		}
	}
	if items["TG_PUBLISH_BOT"]["secret"] != true || items["TG_PUBLISH_BOT"]["configured"] != true || items["TG_PUBLISH_BOT"]["overridden"] != true {
		t.Errorf("TG_PUBLISH_BOT в describe = %v", items["TG_PUBLISH_BOT"])
	}
	if items["TG_CHANNEL"]["value"] != "@sample" || items["TG_CHANNEL"]["secret"] != false {
		t.Errorf("TG_CHANNEL в describe = %v", items["TG_CHANNEL"])
	}
	if items["LI_PERSON"]["value"] != "urn:li:person:sample" {
		t.Errorf("LI_PERSON в describe = %v", items["LI_PERSON"])
	}
	if items["X_TOKEN"]["value"] != "" || items["X_TOKEN"]["configured"] != true || items["X_TOKEN"]["overridden"] != true {
		t.Errorf("X_TOKEN в describe = %v", items["X_TOKEN"])
	}
	if items["X_NAME"]["value"] != "" || items["X_NAME"]["configured"] != false || items["X_NAME"]["overridden"] != false {
		t.Errorf("X_NAME в describe = %v", items["X_NAME"])
	}

	// Сохранённые публикационные поля переживают перезагрузку (load() при New).
	reloaded, err := New(connConfig(dir, env, nil))
	if err != nil {
		t.Fatalf("New (перезагрузка): %v", err)
	}
	defer reloaded.Close()
	for net, ok := range reloaded.Configured() {
		if !ok {
			t.Errorf("после перезагрузки Configured()[%q] = false", net)
		}
	}
	if bot, owner := reloaded.Alerts(); bot != "" || owner != "" {
		t.Errorf("после перезагрузки Alerts() = %q, %q", bot, owner)
	}
}

func TestGatewaySocket(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("нужны unix-сокеты")
	}
	dir := t.TempDir()
	address := filepath.Join(dir, "gateway.sock")
	listener, err := net.Listen("unix", address)
	if err != nil {
		t.Fatalf("net.Listen unix: %v", err)
	}
	type gwHit struct {
		method, path, auth, host, contentType, body string
		close                                       bool
	}
	var mu sync.Mutex
	var seen []gwHit
	const gwResponse = `{"data":[{"id":"hermes-agent"}],"choices":[{"message":{"content":"ok"}}]}`
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = append(seen, gwHit{
			method: r.Method, path: r.URL.Path, auth: r.Header.Get("Authorization"),
			host: r.Host, contentType: r.Header.Get("Content-Type"), body: string(body), close: r.Close,
		})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, gwResponse)
	})
	server := &http.Server{Handler: handler}
	serveDone := make(chan struct{})
	go func() {
		_ = server.Serve(listener)
		close(serveDone)
	}()

	// URL-сервер: при заданном сокете к нему не должно быть обращений (нет отката).
	var urlMu sync.Mutex
	var urlSeen []string
	urlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		urlMu.Lock()
		urlSeen = append(urlSeen, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		urlMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, gwResponse)
	}))
	defer urlSrv.Close()

	env := baseConnEnv()
	env["HERMES_SOCKET"] = address
	env["HERMES_URL"] = urlSrv.URL
	app, _ := newConnApp(t, env, nil)
	updateOK(t, app, map[string]*string{"HERMES_KEY": connStrPtr("test-only")})

	ctx := context.Background()
	if got := app.checkGateway(ctx); got != "Доступно" {
		t.Fatalf("checkGateway = %q, ожидалось Доступно", got)
	}
	payload := []byte(`{"model":"hermes-agent","messages":[{"role":"user","content":"fixture"}]}`)
	raw, err := app.gateway(ctx, "/v1/chat/completions", payload, 300*time.Second)
	if err != nil {
		t.Fatalf("gateway chat: %v", err)
	}
	value, err := decodeJSON(raw)
	if err != nil {
		t.Fatalf("ответ gateway не JSON: %v", err)
	}
	object, _ := value.(map[string]any)
	choices, _ := object["choices"].([]any)
	if len(choices) == 0 {
		t.Fatalf("в ответе gateway нет choices: %s", raw)
	}
	first, _ := choices[0].(map[string]any)
	message, _ := first["message"].(map[string]any)
	if message["content"] != "ok" {
		t.Fatalf("content = %v, ожидалось ok", message["content"])
	}

	_ = server.Close()
	<-serveDone

	if got := app.checkGateway(ctx); got != "Нет связи с Gateway" {
		t.Fatalf("checkGateway после остановки сокета = %q, ожидалось Нет связи с Gateway", got)
	}
	urlMu.Lock()
	if len(urlSeen) != 0 {
		t.Errorf("обращения к HERMES_URL при заданном сокете: %v", urlSeen)
	}
	urlMu.Unlock()

	mu.Lock()
	gotSeen := append([]gwHit(nil), seen...)
	mu.Unlock()
	if len(gotSeen) != 2 {
		t.Fatalf("запросов к сокету %d, ожидалось 2: %+v", len(gotSeen), gotSeen)
	}
	want := []gwHit{
		{method: "GET", path: "/v1/models", auth: "Bearer test-only", host: "127.0.0.1:8642", contentType: "application/json", close: true},
		{method: "POST", path: "/v1/chat/completions", auth: "Bearer test-only", host: "127.0.0.1:8642", contentType: "application/json", body: string(payload), close: true},
	}
	if !reflect.DeepEqual(gotSeen, want) {
		t.Errorf("запросы к сокету:\n got  %+v\n want %+v", gotSeen, want)
	}

	t.Run("url-mode", func(t *testing.T) {
		env["HERMES_SOCKET"] = ""
		urlMu.Lock()
		urlSeen = nil
		urlMu.Unlock()
		if got := app.checkGateway(ctx); got != "Доступно" {
			t.Fatalf("checkGateway по URL = %q, ожидалось Доступно", got)
		}
		if _, err := app.gateway(ctx, "/v1/chat/completions", payload, 5*time.Second); err != nil {
			t.Fatalf("gateway chat по URL: %v", err)
		}
		urlMu.Lock()
		gotURL := append([]string(nil), urlSeen...)
		urlMu.Unlock()
		wantURL := []string{
			"GET /v1/models Bearer test-only",
			"POST /v1/chat/completions Bearer test-only",
		}
		if !reflect.DeepEqual(gotURL, wantURL) {
			t.Errorf("запросы по URL = %v, ожидалось %v", gotURL, wantURL)
		}
	})

	t.Run("url-errors", func(t *testing.T) {
		env["HERMES_SOCKET"] = ""
		statusSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer statusSrv.Close()
		env["HERMES_URL"] = statusSrv.URL
		if got := app.checkGateway(ctx); got != "HTTP 503" {
			t.Errorf("HTTP 503 от URL: checkGateway = %q, ожидалось HTTP 503", got)
		}
		for _, status := range []int{http.StatusCreated, http.StatusFound} {
			okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Location", "/elsewhere")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, gwResponse)
			}))
			env["HERMES_URL"] = okSrv.URL
			if got := app.checkGateway(ctx); got != "Доступно" {
				t.Errorf("HTTP %d с JSON от URL: checkGateway = %q, ожидалось Доступно", status, got)
			}
			okSrv.Close()
		}
		jsonSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "not json")
		}))
		defer jsonSrv.Close()
		env["HERMES_URL"] = jsonSrv.URL
		if got := app.checkGateway(ctx); got != "Неожиданный ответ" {
			t.Errorf("не-JSON от URL: checkGateway = %q, ожидалось Неожиданный ответ", got)
		}

		env["HERMES_URL"] = ""
		if got := app.checkGateway(ctx); got != "Не задан адрес Gateway" {
			t.Errorf("без адреса: checkGateway = %q, ожидалось Не задан адрес Gateway", got)
		}
		updateOK(t, app, map[string]*string{"HERMES_KEY": nil})
		env["HERMES_URL"] = urlSrv.URL
		if got := app.checkGateway(ctx); got != "Нет ключа" {
			t.Errorf("без ключа: checkGateway = %q, ожидалось Нет ключа", got)
		}
		updateOK(t, app, map[string]*string{"HERMES_KEY": connStrPtr("test-only")})

		urlMu.Lock()
		urlSeen = nil
		urlMu.Unlock()
		if _, err := app.gateway(ctx, "/v1/other", nil, time.Second); err == nil {
			t.Errorf("gateway /v1/other: ожидалась ошибка")
		}
		urlMu.Lock()
		if len(urlSeen) != 0 {
			t.Errorf("запрещённый путь дошёл до сервера: %v", urlSeen)
		}
		urlMu.Unlock()
	})
}

func TestOrigin(t *testing.T) {
	cases := []struct{ publicURL, want string }{
		{"https://studio.example", "https://studio.example"},
		{"https://studio.example/", "https://studio.example"},
		{"https://studio.example:443/", "https://studio.example"},
		{" https://STUDIO.Example:443/ ", "https://studio.example"},
		{"https://studio.example:8443", "https://studio.example:8443"},
		{"https://user:***@studio.example", ""},
		{"https://@studio.example", ""},
		{"http://studio.example", ""},
		{"https://studio.example/path", ""},
		{"https://studio.example/?q=1", ""},
		{"https://studio.example/#frag", ""},
		{"", ""},
		{"not a url", ""},
	}
	for _, tc := range cases {
		env := baseConnEnv()
		env["PUBLIC_URL"] = tc.publicURL
		app, _ := newConnApp(t, env, nil)
		if got := app.Origin(); got != tc.want {
			t.Errorf("Origin() при PUBLIC_URL=%q = %q, ожидалось %q", tc.publicURL, got, tc.want)
		}
	}
}

func TestIssueExchangePair(t *testing.T) {
	env := baseConnEnv()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	cfg := connConfig(dir, env, nil)
	cfg.Now = func() time.Time { return now }
	app, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer app.Close()

	urlSafe := func(s string) bool {
		for _, r := range s {
			if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
				return false
			}
		}
		return true
	}
	issueCode := func() string {
		t.Helper()
		result, err := app.IssuePair(false)
		if err != nil {
			t.Fatalf("IssuePair(false): %v", err)
		}
		return result["code"]
	}
	exchange := func(code string) (string, bool) {
		t.Helper()
		token, ok, err := app.ExchangePair(code)
		if err != nil {
			t.Fatalf("ExchangePair(%q): %v", code, err)
		}
		return token, ok
	}

	first := issueCode()
	if len(first) != 24 || !urlSafe(first) {
		t.Fatalf("код привязки = %q (len=%d), ожидался token_urlsafe(18) из 24 url-safe символов", first, len(first))
	}
	second := issueCode()
	if second == first || len(second) != 24 {
		t.Fatalf("повторный issue не заменил pending: first=%q second=%q", first, second)
	}
	if app.Paired("Bearer " + first) {
		t.Errorf("pending-код не должен приниматься как токен")
	}
	if _, ok := exchange(first); ok {
		t.Errorf("старый код принят после выпуска нового")
	}
	token, ok := exchange(second)
	if !ok || len(token) != 48 || !urlSafe(token) {
		t.Fatalf("ExchangePair: ok=%v token=%q (len=%d), ожидался token_urlsafe(36) из 48 символов", ok, token, len(token))
	}
	if !app.Paired("Bearer " + token) {
		t.Errorf("Paired не признал выданный device-токен")
	}
	if _, ok := exchange(second); ok {
		t.Errorf("повторный обмен кода должен быть отклонён")
	}
	if paired, _ := app.DescribeConnections()["paired"].(bool); !paired {
		t.Errorf("describe paired = false после привязки")
	}
	if got := app.env("device"); got != "" {
		t.Errorf("env(device) = %q, сохранённый device не должен перекрывать env", got)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "connections.json"))
	if err != nil || !strings.Contains(string(raw), `"device"`) {
		t.Errorf("device не сохранён в connections.json: %s (%v)", raw, err)
	}

	if got, err := app.IssuePair(true); err != nil || len(got) != 0 {
		t.Errorf("IssuePair(revoke) = %v, %v, ожидалось {}, nil", got, err)
	}
	if app.Paired("Bearer " + token) {
		t.Errorf("токен после revoke всё ещё принимается")
	}
	if paired, _ := app.DescribeConnections()["paired"].(bool); paired {
		t.Errorf("describe paired = true после revoke")
	}

	code := issueCode()
	now = now.Add(301 * time.Second)
	if _, ok := exchange(code); ok {
		t.Errorf("просроченный код (301 с) принят")
	}
	code = issueCode()
	now = now.Add(299 * time.Second)
	if token, ok := exchange(code); !ok || len(token) != 48 {
		t.Errorf("код за 299 с до истечения отклонён")
	}

	// STUDY_AGENT_TOKEN: принимается только при длине >= 32.
	env["STUDY_AGENT_TOKEN"] = strings.Repeat("s", 32)
	if !app.Paired("Bearer " + strings.Repeat("s", 32)) {
		t.Errorf("STUDY_AGENT_TOKEN из 32 символов не принят")
	}
	env["STUDY_AGENT_TOKEN"] = strings.Repeat("s", 31)
	if app.Paired("Bearer " + strings.Repeat("s", 31)) {
		t.Errorf("STUDY_AGENT_TOKEN из 31 символа принят")
	}
}

// TestPairPersistErrors: ошибка записи connections.json возвращается наружу
// (в Python OSError → HTTP 500), а saved/pending в памяти не меняются.
func TestPairPersistErrors(t *testing.T) {
	env := baseConnEnv()
	app, dir := newConnApp(t, env, nil)

	initial, err := app.IssuePair(false)
	if err != nil {
		t.Fatalf("IssuePair(false): %v", err)
	}
	oldToken, ok, err := app.ExchangePair(initial["code"])
	if err != nil || !ok || oldToken == "" {
		t.Fatalf("исходный ExchangePair: token=%q ok=%v err=%v", oldToken, ok, err)
	}
	file := filepath.Join(dir, "connections.json")
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("чтение connections.json: %v", err)
	}
	pendingRes, err := app.IssuePair(false)
	if err != nil {
		t.Fatalf("IssuePair(false) перед поломкой: %v", err)
	}
	pendingCode := pendingRes["code"]

	moved := dir + ".moved"
	if err := os.Rename(dir, moved); err != nil {
		t.Fatalf("rename DATA: %v", err)
	}
	restored := false
	restore := func() {
		if restored {
			return
		}
		restored = true
		if err := os.Rename(moved, dir); err != nil {
			t.Fatalf("restore DATA: %v", err)
		}
	}
	t.Cleanup(restore)

	// revoke: ошибка записи, device остаётся привязанным, pending не сброшен.
	if got, err := app.IssuePair(true); err == nil {
		t.Fatalf("IssuePair(true) при недоступном DATA = %v, nil; ожидалась ошибка", got)
	} else if len(got) != 0 {
		t.Errorf("IssuePair(true) при ошибке = %v, ожидалось пусто", got)
	}
	if !app.Paired("Bearer " + oldToken) {
		t.Errorf("после неудачного revoke старый device-токен перестал приниматься")
	}
	if paired, _ := app.DescribeConnections()["paired"].(bool); !paired {
		t.Errorf("после неудачного revoke describe paired = false")
	}

	// exchange: ошибка записи (а не «неверный код»), состояние не меняется.
	if token, ok, err := app.ExchangePair(pendingCode); err == nil {
		t.Fatalf("ExchangePair при недоступном DATA: token=%q ok=%v err=nil; ожидалась ошибка", token, ok)
	} else if ok || token != "" {
		t.Errorf("ExchangePair при ошибке: token=%q ok=%v, ожидалось \"\", false", token, ok)
	}
	if !app.Paired("Bearer " + oldToken) {
		t.Errorf("после неудачного exchange старый device-токен перестал приниматься")
	}
	if paired, _ := app.DescribeConnections()["paired"].(bool); !paired {
		t.Errorf("после неудачного exchange describe paired = false")
	}

	restore()
	after, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("чтение connections.json после восстановления: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Errorf("connections.json изменился после неудачных persist:\n было %s\n стало %s", before, after)
	}

	// pending пережил неудачные revoke и exchange: повторный обмен проходит.
	newToken, ok, err := app.ExchangePair(pendingCode)
	if err != nil || !ok || newToken == "" || newToken == oldToken {
		t.Fatalf("повторный ExchangePair после восстановления: token=%q ok=%v err=%v", newToken, ok, err)
	}
	if app.Paired("Bearer " + oldToken) {
		t.Errorf("старый device-токен всё ещё принимается после успешного exchange")
	}
	if !app.Paired("Bearer " + newToken) {
		t.Errorf("новый device-токен не принимается после успешного exchange")
	}
}
