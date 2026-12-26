package parity

// Дифференциальная сверка homeapp Go⇄Python:
//
//	TestHomeappParity — api (uvicorn app.main:app против homeapp.NewAPI):
//	  /studio/state (фильтры, снимок без pages, ошибки hub), переходы/save/
//	  generate/retry/slot, ideas (created нормализуется — CURRENT_TIMESTAMP
//	  SQLite), courses/уроки/quiz/ответы, iCal (успешный фид — отдельно, с
//	  нормализацией DTSTAMP), /lab/* (все группы, кроме /lab/catalog: Python
//	  ходит на зашитый UDS /run/home-catalog/api.sock), ошибки 401/403/409/422.
//	  Отдельные пары серверов: read-only (HOMEAPP_OWNER_WRITES=0) и
//	  недоступные апстримы (502).
//	TestChatParity — chat (uvicorn app.chat:app против homeapp.NewChat):
//	  cookie-сессии Homarr, Origin/X-Home-Chat, история, /send NDJSON
//	  (байт-в-байт, включая экранирование кириллицы), профили, сценарии
//	  Hermes, новый тред (случайный id) и проверка Host.
//	TestOrbitUIParity — orbit-ui (uvicorn app.orbit_ui:app против
//	  homeapp.NewOrbitUI): авторизация/Origin/X-Home-Orbit, прокси Orbit
//	  (state/qr/change, коды 400/404/409/422/500/503), лимит 4.2 МБ, Host.
//
// Все тесты гейтятся PARITY=1. Фейковые апстримы — fake_upstreams.go:
// отдельный экземпляр на каждую сторону (hub, bridge, orbit, board), поэтому
// журналы запросов сравниваются позиционно; Hermes общий на 127.0.0.1:8642
// (chat.py зашивает адрес) — его журнал делится на чётные (Python) и нечётные
// (Go) запросы. Сравнение ответов — harness.Compare; здесь дополнительно:
//   - позитивные якоря (явные статусы/поля/тела статики против эталонных
//     файлов) — чтобы «одинаковый 401 у обоих» или молчаливая поломка не
//     прошли незаметно (урок ревью T13);
//   - сравнение журналов апстримов (метод/путь/query/заголовки/тело JSON) —
//     harness видит только ответы, а тела запросов к hub/bridge/orbit (save,
//     generate, slot, answer, model_dump орбиты) иначе не сверить.
//
// Host в chat/orbit-ui: Python TrustedHostMiddleware разрешает только
// 192.168.1.100, Go проверяет r.Host так же. Harness не умеет задавать свой
// Host (http.Client игнорирует Header["Host"]), поэтому Go-обработчик обёрнут
// canonicalHost (Host 127.0.0.1:* → 192.168.1.100), а Python-обёртка
// parity/homeapp_py.py добавляет 127.0.0.1 в allowed_hosts (и возвращает
// канонический BOARD в CSP-заголовке). Отказ по чужому Host сверяется
// подтестом «host check» на «сырых» обработчиках (Python-сервер и Go без
// обёртки) с Host: evil.example / 192.168.1.100.evil / 192.168.1.100:9999.
//
// CSP: Go-константы (orbitCSP/chatCSP) совпадают с Python дословно, включая
// «img-src 'self' data:;» — расхождения в один символ не обнаружено,
// нормализация не нужна. Успешный iCal-фид сравнивается после замены строк
// DTSTAMP (текущая секунда у каждого сервера своя).

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	homeappassets "github.com/Faton6/home-lab/homeapp"
	"github.com/Faton6/home-lab/internal/homeapp"

	_ "modernc.org/sqlite"
)

const (
	wantChatCSP = "default-src 'none'; script-src 'self'; style-src 'unsafe-inline'; " +
		"connect-src 'self'; frame-ancestors http://192.168.1.100:7575; base-uri 'none'"
	wantOrbitCSP = "default-src 'none'; script-src 'self'; style-src 'unsafe-inline'; " +
		"img-src 'self' data:; connect-src 'self'; frame-ancestors http://192.168.1.100:7575; base-uri 'none'"
)

func parityPython(t *testing.T) string {
	t.Helper()
	python := os.Getenv("PARITY_PYTHON")
	if python == "" {
		python = "/tmp/ha-venv/bin/python"
	}
	if info, err := os.Stat(python); err != nil || info.IsDir() {
		t.Fatalf("PARITY_PYTHON=%q недоступен: %v", python, err)
	}
	return python
}

// homeappPaths — homeapp_py.py (обёртка uvicorn) и каталог homeapp/ эталона.
func homeappPaths(t *testing.T) (script, dir string) {
	t.Helper()
	script, err := filepath.Abs("homeapp_py.py")
	if err != nil {
		t.Fatalf("путь homeapp_py.py: %v", err)
	}
	dir, err = filepath.Abs(filepath.Join("..", "homeapp"))
	if err != nil {
		t.Fatalf("путь homeapp: %v", err)
	}
	for _, path := range []string{
		script,
		filepath.Join(dir, "app", "main.py"),
		filepath.Join(dir, "app", "chat.py"),
		filepath.Join(dir, "app", "orbit_ui.py"),
		filepath.Join(dir, "app", "chat.html"),
		filepath.Join(dir, "app", "client.js"),
		filepath.Join(dir, "app", "orbit.html"),
		filepath.Join(dir, "app", "orbit.js"),
	} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("нет файла %s: %v", path, err)
		}
	}
	return script, dir
}

func parityClient() *http.Client {
	return &http.Client{
		Transport:     &http.Transport{Proxy: nil, DisableCompression: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       60 * time.Second,
	}
}

type parityResponse struct {
	status int
	header http.Header
	body   []byte
}

func fetchParity(t *testing.T, client *http.Client, s *Server, method, path string, headers map[string]string, body string) parityResponse {
	t.Helper()
	return fetchParityHost(t, client, s, method, path, "", headers, body)
}

// fetchParityHost — запрос с явным Host (host == "" → обычный Host из URL).
func fetchParityHost(t *testing.T, client *http.Client, s *Server, method, path, host string, headers map[string]string, body string) parityResponse {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, strings.TrimRight(s.BaseURL, "/")+path, reader)
	if err != nil {
		t.Fatalf("%s %s: сборка запроса: %v", method, path, err)
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	if host != "" {
		req.Host = host
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s (%s): запрос: %v", method, path, s.BaseURL, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("%s %s: чтение тела: %v", method, path, err)
	}
	return parityResponse{status: resp.StatusCode, header: resp.Header.Clone(), body: raw}
}

func parityJSON(t *testing.T, where string, raw []byte) map[string]any {
	t.Helper()
	value, err := decodeBodyJSON(raw)
	if err != nil {
		t.Fatalf("%s: JSON не декодируется: %v (тело %s)", where, err, snippet(raw))
	}
	obj, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("%s: ожидался JSON-объект, тело %s", where, snippet(raw))
	}
	return obj
}

func wantString(t *testing.T, where string, v any, want string) {
	t.Helper()
	got, ok := v.(string)
	if !ok || got != want {
		t.Errorf("%s: получено %v (%T), ожидалась строка %q", where, v, v, want)
	}
}

func wantNumber(t *testing.T, where string, v any, want string) {
	t.Helper()
	number, ok := v.(json.Number)
	if !ok || number.String() != want {
		t.Errorf("%s: получено %v (%T), ожидалось число %s", where, v, v, want)
	}
}

func wantBool(t *testing.T, where string, v any, want bool) {
	t.Helper()
	got, ok := v.(bool)
	if !ok || got != want {
		t.Errorf("%s: получено %v (%T), ожидалось %v", where, v, v, want)
	}
}

func wantMap(t *testing.T, where string, v any) map[string]any {
	t.Helper()
	obj, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("%s: ожидался объект, получено %v (%T)", where, v, v)
	}
	return obj
}

func wantList(t *testing.T, where string, v any) []any {
	t.Helper()
	list, ok := v.([]any)
	if !ok {
		t.Fatalf("%s: ожидался список, получено %v (%T)", where, v, v)
	}
	return list
}

// canonicalHost — обёртка Go-обработчиков chat/orbit-ui для harness: Host
// 127.0.0.1:* / localhost / [::1] переписывается на разрешённый 192.168.1.100
// (симметрично allowed_hosts в parity/homeapp_py.py). Отказ по чужому Host
// проверяется отдельным подтестом без этой обёртки.
func canonicalHost(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if i := strings.IndexByte(host, ':'); i >= 0 {
			host = host[:i]
		}
		if host == "127.0.0.1" || host == "localhost" || host == "[::1]" {
			clone := r.Clone(r.Context())
			clone.Host = "192.168.1.100"
			r = clone
		}
		next.ServeHTTP(w, r)
	})
}

// bothServers выполняет одну проверку сначала на Python, затем на Go —
// запросы к общим/парным апстримам остаются выровненными по позициям.
func bothServers(t *testing.T, py, goServer *Server, fn func(t *testing.T, s *Server)) {
	t.Helper()
	for i, s := range []*Server{py, goServer} {
		label := "python"
		if i == 1 {
			label = "go"
		}
		t.Run(label, func(t *testing.T) { fn(t, s) })
	}
}

func errorDetail(t *testing.T, res parityResponse, wantStatus int, wantDetail string) {
	t.Helper()
	if res.status != wantStatus {
		t.Fatalf("статус %d, want %d (тело %s)", res.status, wantStatus, snippet(res.body))
	}
	obj := parityJSON(t, "ошибка", res.body)
	wantString(t, "detail", obj["detail"], wantDetail)
}

// --- TestHomeappParity -----------------------------------------------------

func TestHomeappParity(t *testing.T) {
	if os.Getenv("PARITY") != "1" {
		t.Skip("PARITY!=1: дифференциальная сверка homeapp api пропущена")
	}
	python := parityPython(t)
	script, homeappDir := homeappPaths(t)
	now := time.Now()
	base := t.TempDir()

	hubPy := newFakeHub(t, homeappStudioToken, homeappHubFixtures(now))
	hubGo := newFakeHub(t, homeappStudioToken, homeappHubFixtures(now))
	bridgePy := newFakeBridge(t, homeappReadToken, homeappControlToken)
	bridgeGo := newFakeBridge(t, homeappReadToken, homeappControlToken)
	orbitPy := newFakeOrbit(t)
	orbitGo := newFakeOrbit(t)

	pyEnv := homeappEnvMap(homeappEnvInput{
		hubURL: hubPy.URL(), bridgeURL: bridgePy.URL(), orbitURL: orbitPy.URL(),
		ideaDB: filepath.Join(base, "py-ideas.sqlite"), chatDB: filepath.Join(base, "py-chat.sqlite"),
		writes: "1", app: "main",
	})
	goEnv := homeappEnvMap(homeappEnvInput{
		hubURL: hubGo.URL(), bridgeURL: bridgeGo.URL(), orbitURL: orbitGo.URL(),
		ideaDB: filepath.Join(base, "go-ideas.sqlite"), chatDB: filepath.Join(base, "go-chat.sqlite"),
		writes: "1", app: "main",
	})
	pyServer := StartPython(t, python, script, pythonHomeappEnv(pyEnv), homeappDir)
	goHandler, err := homeapp.NewAPI(homeapp.Config{Env: func(key string) string { return goEnv[key] }})
	if err != nil {
		t.Fatalf("homeapp.NewAPI: %v", err)
	}
	goServer := StartGo(t, goHandler)
	client := parityClient()

	// Позитивные якоря до матрицы (на состоянии «как после старта»).
	bothServers(t, pyServer, goServer, func(t *testing.T, s *Server) {
		anchorHomeappAPI(t, client, s, now)
	})
	t.Run("unreachable upstreams", func(t *testing.T) {
		runUnreachableParity(t, python, script, homeappDir, base)
	})
	t.Run("read-only", func(t *testing.T) {
		runReadOnlyParity(t, python, script, homeappDir, base, now)
	})

	cases := apiCases()
	t.Logf("homeapp api: %d кейсов Compare", len(cases))
	Compare(t, pyServer, goServer, cases, map[string][]string{})

	ideas := ideasCases()
	t.Logf("homeapp api: %d кейсов /studio/ideas (created маскируется)", len(ideas))
	runIdeasParity(t, pyServer, goServer, ideas)
	bothServers(t, pyServer, goServer, func(t *testing.T, s *Server) {
		res := fetchParity(t, client, s, http.MethodGet, "/studio/ideas?view=archive", homeappWidgetAuth(), "")
		if res.status != 200 {
			t.Fatalf("ideas archive: статус %d, тело %s", res.status, snippet(res.body))
		}
		obj := parityJSON(t, "ideas archive", res.body)
		list := wantList(t, "ideas", obj["ideas"])
		if len(list) != 1 {
			t.Fatalf("ideas archive: %d идей, ожидалась 1 (архивная №3)", len(list))
		}
		idea := wantMap(t, "idea[0]", list[0])
		wantNumber(t, "idea.id", idea["id"], "3")
		wantString(t, "idea.label", idea["label"], "Достижение")
		wantNumber(t, "pages", obj["pages"], "1")
		wantNumber(t, "page", obj["page"], "1")
	})

	t.Run("calendar feed", func(t *testing.T) {
		verifyCalendarParity(t, client, pyServer, goServer)
	})

	compareUpstreamLogs(t, "hub", hubPy.requests(), hubGo.requests())
	compareUpstreamLogs(t, "bridge", bridgePy.requests(), bridgeGo.requests())
	compareUpstreamLogs(t, "orbit", orbitPy.requests(), orbitGo.requests())
}

// anchorHomeappAPI — позитивные якоря api на обоих серверах: реальные 200 и
// ожидаемые поля, а не только совпадение ответов.
func anchorHomeappAPI(t *testing.T, client *http.Client, s *Server, now time.Time) {
	t.Helper()
	auth := homeappWidgetAuth()

	res := fetchParity(t, client, s, http.MethodGet, "/health", nil, "")
	if res.status != 200 {
		t.Fatalf("/health: статус %d, тело %s", res.status, snippet(res.body))
	}
	wantBool(t, "health.ok", parityJSON(t, "/health", res.body)["ok"], true)

	res = fetchParity(t, client, s, http.MethodGet, "/studio/state", nil, "")
	errorDetail(t, res, 401, "unauthorized")

	res = fetchParity(t, client, s, http.MethodGet, "/studio/state", auth, "")
	if res.status != 200 {
		t.Fatalf("/studio/state: статус %d, тело %s", res.status, snippet(res.body))
	}
	state := parityJSON(t, "/studio/state", res.body)
	wantBool(t, "state.writes", state["writes"], true)
	wantString(t, "state.zone", state["zone"], "Europe/Istanbul")
	wantString(t, "state.publicUrl", state["publicUrl"], "https://hub.example")
	wantNumber(t, "state.pages", state["pages"], "2")
	wantNumber(t, "state.page", state["page"], "1")
	wantBool(t, "state.hermes", state["hermes"], true)
	wantBool(t, "state.immich", state["immich"], true)
	if posts := wantList(t, "state.posts", state["posts"]); len(posts) != 21 {
		t.Errorf("state.posts: %d постов, ожидался 21 (22 минус kind=other)", len(posts))
	}
	if jobs := wantList(t, "state.jobs", state["jobs"]); len(jobs) != 21 {
		t.Errorf("state.jobs: %d заданий, ожидался 21 (22 минус kind=other)", len(jobs))
	}
	first := wantMap(t, "state.posts[0]", wantList(t, "state.posts", state["posts"])[0])
	wantString(t, "post[0].title", first["title"], "Море данных: обзор")
	wantString(t, "post[0].section", first["section"], "research")
	wantString(t, "post[0].label", first["label"], "На проверке")
	wantString(t, "post[0].sourceLink", first["sourceLink"], "https://example.org/sea?ref=1")
	variants := wantList(t, "post[0].variants", first["variants"])
	if len(variants) != 3 {
		t.Fatalf("post[0].variants: %d, ожидалось 3 (tg/x/li)", len(variants))
	}
	quirk := wantMap(t, "state.posts[3]", wantList(t, "state.posts", state["posts"])[3])
	wantString(t, "post[3].title", quirk["title"], "None")
	wantString(t, "post[3].source", quirk["source"], "123")
	integrations := wantList(t, "state.integrations", state["integrations"])
	if len(integrations) != 5 {
		t.Fatalf("state.integrations: %d, ожидалось 5", len(integrations))
	}
	if text := fmt.Sprint(state["research"]); text == "Выключено" {
		t.Errorf("state.research = «Выключено», ожидался слот на завтра 10:00")
	}
	wantString(t, "state.media", state["media"], "Выключено")
	slots := wantMap(t, "state.slots", state["slots"])
	researchSlot := wantList(t, "state.slots.research", slots["research"])
	tomorrow := now.In(time.FixedZone("TRT", 3*3600)).AddDate(0, 0, 1)
	iso := int(tomorrow.Weekday())
	if iso == 0 {
		iso = 7
	}
	if len(researchSlot) != 2 {
		t.Fatalf("state.slots.research: %v", researchSlot)
	}
	wantNumber(t, "slots.research[0]", researchSlot[0], fmt.Sprint(iso))
	wantNumber(t, "slots.research[1]", researchSlot[1], "10")

	res = fetchParity(t, client, s, http.MethodPost, "/studio/posts/1/action",
		auth, `{"action":"reject","rev":3}`)
	if res.status != 200 {
		t.Fatalf("action reject: статус %d, тело %s", res.status, snippet(res.body))
	}
	wantBool(t, "action.ok", parityJSON(t, "action", res.body)["ok"], true)

	res = fetchParity(t, client, s, http.MethodGet, "/studio/courses", auth, "")
	if res.status != 200 {
		t.Fatalf("/studio/courses: статус %d, тело %s", res.status, snippet(res.body))
	}
	page := parityJSON(t, "/studio/courses", res.body)
	wantBool(t, "courses.writes", page["writes"], true)
	wantNumber(t, "courses.pages", page["pages"], "2")
	courses := wantList(t, "courses", page["courses"])
	if len(courses) != 4 {
		t.Fatalf("courses: %d, ожидалось 4 (PAGE_SIZE)", len(courses))
	}
	course0 := wantMap(t, "courses[0]", courses[0])
	wantNumber(t, "courses[0].id", course0["id"], "1")
	wantString(t, "courses[0].title", course0["title"], "Курс первый")
	if _, leaked := course0["slug"]; leaked {
		t.Errorf("courses[0]: лишнее поле slug попало в ответ")
	}
	wantString(t, "courses[1].title", wantMap(t, "courses[1]", courses[1])["title"], "Risk <detector> & «курс»")
	wantNumber(t, "courses[2].id", wantMap(t, "courses[2]", courses[2])["id"], "4")
	wantNumber(t, "courses[3].id", wantMap(t, "courses[3]", courses[3])["id"], "5")
	history := wantList(t, "history", page["history"])
	if len(history) != 6 {
		t.Fatalf("history: %d, ожидалось 6 (одна запись без курса пропущена)", len(history))
	}
	hist0 := wantMap(t, "history[0]", history[0])
	wantString(t, "history[0].day", hist0["day"], "2026-12-20")
	wantString(t, "history[0].course", hist0["course"], "Курс первый")
	wantString(t, "history[0].lesson", hist0["lesson"], "Урок первый")
	wantNumber(t, "history[0].score", hist0["score"], "4")

	res = fetchParity(t, client, s, http.MethodGet, "/studio/courses/1/lessons/0", auth, "")
	if res.status != 200 {
		t.Fatalf("lesson: статус %d, тело %s", res.status, snippet(res.body))
	}
	sections := wantList(t, "lesson.sections", parityJSON(t, "lesson", res.body)["sections"])
	if len(sections) != 7 {
		t.Fatalf("lesson.sections: %d, ожидалось 7", len(sections))
	}
	wantString(t, "sections[0].label", wantMap(t, "sections[0]", sections[0])["label"], "Теория")
	wantString(t, "sections[4].label", wantMap(t, "sections[4]", sections[4])["label"], "По шагам")
	wantString(t, "sections[6].label", wantMap(t, "sections[6]", sections[6])["label"], "Что прочитать")
	wantString(t, "sections[4].text", wantMap(t, "sections[4]", sections[4])["text"],
		"Шаг 1\nСоберите данные\nОпишите источник\nПроверьте границы\n\nШаг 2\nПосчитайте метрики\nПолнота и точность\nСравните с порогом")
	for _, section := range sections {
		text := fmt.Sprint(wantMap(t, "section", section)["text"])
		if strings.Contains(text, "answer") || strings.Contains(text, "Объяснение") {
			t.Errorf("lesson: в секциях утекли ответы quiz: %q", text)
		}
	}

	res = fetchParity(t, client, s, http.MethodGet, "/studio/courses/1/lessons/0/quiz", auth, "")
	if res.status != 200 {
		t.Fatalf("quiz: статус %d, тело %s", res.status, snippet(res.body))
	}
	quiz := parityJSON(t, "quiz", res.body)
	wantNumber(t, "quiz.index", quiz["index"], "1")
	wantString(t, "quiz.question", quiz["question"], "Вопрос 2")
	wantString(t, "quiz.turn", quiz["turn"], "t-1")
	if options := wantList(t, "quiz.options", quiz["options"]); len(options) != 4 {
		t.Errorf("quiz.options: %d, ожидалось 4", len(options))
	}

	res = fetchParity(t, client, s, http.MethodPost, "/studio/courses/1/lessons/0/answer",
		auth, `{"turn":2,"index":2,"answer":2}`)
	if res.status != 200 {
		t.Fatalf("answer: статус %d, тело %s", res.status, snippet(res.body))
	}
	answer := parityJSON(t, "answer", res.body)
	wantBool(t, "answer.ok", answer["ok"], true)
	wantNumber(t, "answer.correct", answer["correct"], "2")
	wantNumber(t, "answer.score", answer["score"], "3")
	wantString(t, "answer.due", answer["due"], "2026-12-30")
	wantNumber(t, "answer.cid", answer["cid"], "1")

	res = fetchParity(t, client, s, http.MethodGet, "/studio/ideas", auth, "")
	if res.status != 200 {
		t.Fatalf("/studio/ideas: статус %d, тело %s", res.status, snippet(res.body))
	}
	inbox := parityJSON(t, "/studio/ideas", res.body)
	if list := wantList(t, "ideas", inbox["ideas"]); len(list) != 0 {
		t.Errorf("ideas до матрицы: %d записей, ожидалось 0", len(list))
	}
	wantNumber(t, "ideas.pages", inbox["pages"], "1")

	res = fetchParity(t, client, s, http.MethodGet, "/lab/hermes/status", auth, "")
	if res.status != 200 {
		t.Fatalf("/lab/hermes/status: статус %d, тело %s", res.status, snippet(res.body))
	}
	wantString(t, "hermes.status", parityJSON(t, "/lab/hermes/status", res.body)["status"], "ok")

	res = fetchParity(t, client, s, http.MethodGet, "/lab/jobs/0123456789ab", auth, "")
	if res.status != 200 {
		t.Fatalf("/lab/jobs: статус %d, тело %s", res.status, snippet(res.body))
	}
	wantString(t, "job.id", parityJSON(t, "/lab/jobs", res.body)["id"], "0123456789ab")

	res = fetchParity(t, client, s, http.MethodGet, "/lab/orbit/state", auth, "")
	if res.status != 200 {
		t.Fatalf("/lab/orbit/state: статус %d, тело %s", res.status, snippet(res.body))
	}
	orbitState := parityJSON(t, "/lab/orbit/state", res.body)
	if services := wantMap(t, "orbit.services", orbitState["services"]); services["docker"] == nil {
		t.Errorf("/lab/orbit/state: нет services.docker")
	}

	res = fetchParity(t, client, s, http.MethodPost, "/lab/orbit/users/5/endpoint",
		auth, `{"endpoint":"vless://anchor","trusted_ref":"tr"}`)
	if res.status != 200 {
		t.Fatalf("/lab/orbit/users/5/endpoint: статус %d, тело %s", res.status, snippet(res.body))
	}
	echo := wantMap(t, "orbit.echo", parityJSON(t, "/lab/orbit/users/5/endpoint", res.body)["echo"])
	wantString(t, "echo.action", echo["action"], "user")
	wantNumber(t, "echo.uid", echo["uid"], "5")
	wantString(t, "echo.name", echo["name"], "user-five")
	wantString(t, "echo.data", echo["data"], "vless://anchor")
	wantString(t, "echo.trusted_ref", echo["trusted_ref"], "tr")
}

// verifyCalendarParity — успешный iCal-фид: DTSTAMP у каждого сервера свой
// (текущая секунда), поэтому строки DTSTAMP заменяются перед побайтным
// сравнением; остальное тело (события, порядок, CRLF) должно совпасть.
func verifyCalendarParity(t *testing.T, client *http.Client, py, goServer *Server) {
	t.Helper()
	var bodies [2]string
	for i, s := range []*Server{py, goServer} {
		res := fetchParity(t, client, s, http.MethodGet, "/calendar/"+homeappCalendarToken+".ics", nil, "")
		if res.status != 200 {
			t.Fatalf("calendar %d: статус %d, тело %s", i, res.status, snippet(res.body))
		}
		if ct := res.header.Get("Content-Type"); ct != "text/calendar; charset=utf-8" {
			t.Errorf("calendar: Content-Type=%q", ct)
		}
		if cc := res.header.Get("Cache-Control"); cc != "private, no-store" {
			t.Errorf("calendar: Cache-Control=%q", cc)
		}
		body := string(res.body)
		if !strings.HasPrefix(body, "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Homeapp//Studio//RU\r\n") {
			t.Errorf("calendar: неожиданное начало тела: %q", snippet(res.body))
		}
		if !strings.HasSuffix(body, "END:VCALENDAR\r\n") {
			t.Errorf("calendar: тело не заканчивается END:VCALENDAR CRLF: %q", snippet(res.body[len(body)-40:]))
		}
		if count := strings.Count(body, "BEGIN:VEVENT\r\n"); count != 10 {
			t.Errorf("calendar: %d VEVENT, ожидалось 10 (8 подготовок + 2 публикации)", count)
		}
		for _, want := range []string{
			"UID:release-2@studio.homeapp",
			"UID:release-20@studio.homeapp",
			"SUMMARY:Подготовка · Исследование",
			"SUMMARY:Публикация · Исследование",
			"SUMMARY:Публикация · Instagram",
			"UID:prep-research-",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("calendar: в теле нет %q", want)
			}
		}
		// Событие release-2: due = now+86400.5 → int(due) в UTC.
		bodies[i] = normalizeCalendar(body)
	}
	if bodies[0] != bodies[1] {
		t.Errorf("calendar: тело после нормализации DTSTAMP различается:\npython=%q\ngo=%q", bodies[0], bodies[1])
	}
}

func normalizeCalendar(body string) string {
	lines := strings.Split(body, "\r\n")
	for i, line := range lines {
		if strings.HasPrefix(line, "DTSTAMP:") {
			lines[i] = "DTSTAMP:NORMALIZED"
		}
	}
	return strings.Join(lines, "\r\n")
}

// runIdeasParity — /studio/ideas через doCase harness, но с маскировкой
// created: SQLite CURRENT_TIMESTAMP у Python и Go может отличаться на секунду.
func runIdeasParity(t *testing.T, a, b *Server, cases []Case) {
	t.Helper()
	client := parityClient()
	jars := map[*Server]cookieJar{a: {}, b: {}}
	for i, c := range cases {
		c := c
		t.Run(fmt.Sprintf("ideas %03d %s %s", i, c.Method, c.Path), func(t *testing.T) {
			ra := doCase(t, client, a, c, jars[a])
			rb := doCase(t, client, b, c, jars[b])
			if ra.status != rb.status {
				t.Errorf("статус: python=%d go=%d (тело python=%q, go=%q)", ra.status, rb.status, snippet(ra.body), snippet(rb.body))
			}
			if ca, cb := ra.header.Get("Content-Type"), rb.header.Get("Content-Type"); ca != cb {
				t.Errorf("Content-Type: python=%q go=%q", ca, cb)
			}
			if len(ra.body) == 0 && len(rb.body) == 0 {
				return
			}
			va, errA := decodeBodyJSON(ra.body)
			vb, errB := decodeBodyJSON(rb.body)
			if errA != nil || errB != nil {
				if !bytes.Equal(ra.body, rb.body) {
					t.Errorf("тела различаются: python=%q go=%q", snippet(ra.body), snippet(rb.body))
				}
				return
			}
			maskIdeaCreated(va)
			maskIdeaCreated(vb)
			if d := jsonDiff(va, vb, "$", nil, false); d != "" {
				t.Errorf("JSON-тела различаются (created замаскирован): %s\npython=%s\ngo=%s", d, snippet(ra.body), snippet(rb.body))
			}
		})
	}
}

func maskIdeaCreated(v any) {
	switch x := v.(type) {
	case map[string]any:
		if value, has := x["created"]; has {
			if _, isString := value.(string); isString {
				x["created"] = "CREATED"
			}
		}
		for _, child := range x {
			maskIdeaCreated(child)
		}
	case []any:
		for _, child := range x {
			maskIdeaCreated(child)
		}
	}
}

// runReadOnlyParity — пара серверов с HOMEAPP_OWNER_WRITES=0 и
// STUDIO_PUBLIC_URL: записи → 403 read-only, чтение и переопределение
// publicUrl работают.
func runReadOnlyParity(t *testing.T, python, script, homeappDir, base string, now time.Time) {
	t.Helper()
	hubPy := newFakeHub(t, homeappStudioToken, homeappHubFixtures(now))
	hubGo := newFakeHub(t, homeappStudioToken, homeappHubFixtures(now))
	bridgePy := newFakeBridge(t, homeappReadToken, homeappControlToken)
	bridgeGo := newFakeBridge(t, homeappReadToken, homeappControlToken)
	orbitPy := newFakeOrbit(t)
	orbitGo := newFakeOrbit(t)
	pyEnv := homeappEnvMap(homeappEnvInput{
		hubURL: hubPy.URL(), bridgeURL: bridgePy.URL(), orbitURL: orbitPy.URL(),
		ideaDB: filepath.Join(base, "ro-py-ideas.sqlite"), chatDB: filepath.Join(base, "ro-py-chat.sqlite"),
		writes: "0", publicURL: "https://public.example/", app: "main",
	})
	goEnv := homeappEnvMap(homeappEnvInput{
		hubURL: hubGo.URL(), bridgeURL: bridgeGo.URL(), orbitURL: orbitGo.URL(),
		ideaDB: filepath.Join(base, "ro-go-ideas.sqlite"), chatDB: filepath.Join(base, "ro-go-chat.sqlite"),
		writes: "0", publicURL: "https://public.example/", app: "main",
	})
	pyServer := StartPython(t, python, script, pythonHomeappEnv(pyEnv), homeappDir)
	goHandler, err := homeapp.NewAPI(homeapp.Config{Env: func(key string) string { return goEnv[key] }})
	if err != nil {
		t.Fatalf("homeapp.NewAPI (read-only): %v", err)
	}
	goServer := StartGo(t, goHandler)
	client := parityClient()

	bothServers(t, pyServer, goServer, func(t *testing.T, s *Server) {
		res := fetchParity(t, client, s, http.MethodGet, "/studio/state", homeappWidgetAuth(), "")
		if res.status != 200 {
			t.Fatalf("read-only state: статус %d, тело %s", res.status, snippet(res.body))
		}
		state := parityJSON(t, "read-only state", res.body)
		wantBool(t, "state.writes", state["writes"], false)
		wantString(t, "state.publicUrl", state["publicUrl"], "https://public.example")
		res = fetchParity(t, client, s, http.MethodPost, "/studio/ideas", homeappWidgetAuth(), `{"kind":"paper","note":"идея"}`)
		errorDetail(t, res, 403, "read-only")
		res = fetchParity(t, client, s, http.MethodGet, "/studio/ideas", homeappWidgetAuth(), "")
		if res.status != 200 {
			t.Fatalf("read-only ideas: статус %d", res.status)
		}
		if list := wantList(t, "ideas", parityJSON(t, "ideas", res.body)["ideas"]); len(list) != 0 {
			t.Errorf("read-only ideas: %d записей, ожидалось 0", len(list))
		}
		res = fetchParity(t, client, s, http.MethodPost, "/studio/ideas", map[string]string{"Authorization": "Bearer wrong"}, `{"kind":"paper","note":"идея"}`)
		errorDetail(t, res, 401, "unauthorized")
	})

	cases := readOnlyCases()
	t.Logf("homeapp api read-only: %d кейсов", len(cases))
	Compare(t, pyServer, goServer, cases, map[string][]string{})
	compareUpstreamLogs(t, "hub (read-only)", hubPy.requests(), hubGo.requests())
	compareUpstreamLogs(t, "bridge (read-only)", bridgePy.requests(), bridgeGo.requests())
	compareUpstreamLogs(t, "orbit (read-only)", orbitPy.requests(), orbitGo.requests())
}

// runUnreachableParity — пара серверов с закрытыми портами hub/bridge/orbit:
// апстримы недоступны → 502 с текстами эталона, идеи и health работают.
func runUnreachableParity(t *testing.T, python, script, homeappDir, base string) {
	t.Helper()
	closed := func() string {
		port, err := freePort()
		if err != nil {
			t.Fatalf("свободный порт: %v", err)
		}
		return fmt.Sprintf("http://127.0.0.1:%d", port)
	}
	pyDead, goDead := closed(), closed()
	pyEnv := homeappEnvMap(homeappEnvInput{
		hubURL: pyDead, bridgeURL: pyDead, orbitURL: pyDead,
		ideaDB: filepath.Join(base, "dead-py-ideas.sqlite"), chatDB: filepath.Join(base, "dead-py-chat.sqlite"),
		writes: "1", app: "main",
	})
	goEnv := homeappEnvMap(homeappEnvInput{
		hubURL: goDead, bridgeURL: goDead, orbitURL: goDead,
		ideaDB: filepath.Join(base, "dead-go-ideas.sqlite"), chatDB: filepath.Join(base, "dead-go-chat.sqlite"),
		writes: "1", app: "main",
	})
	pyServer := StartPython(t, python, script, pythonHomeappEnv(pyEnv), homeappDir)
	goHandler, err := homeapp.NewAPI(homeapp.Config{Env: func(key string) string { return goEnv[key] }})
	if err != nil {
		t.Fatalf("homeapp.NewAPI (unreachable): %v", err)
	}
	goServer := StartGo(t, goHandler)
	client := parityClient()

	bothServers(t, pyServer, goServer, func(t *testing.T, s *Server) {
		auth := homeappWidgetAuth()
		res := fetchParity(t, client, s, http.MethodGet, "/health", nil, "")
		if res.status != 200 {
			t.Fatalf("health: статус %d", res.status)
		}
		res = fetchParity(t, client, s, http.MethodGet, "/studio/ideas", auth, "")
		if res.status != 200 {
			t.Fatalf("ideas: статус %d, тело %s", res.status, snippet(res.body))
		}
		errorDetail(t, fetchParity(t, client, s, http.MethodGet, "/studio/state", auth, ""), 502, "studio hub unavailable")
		errorDetail(t, fetchParity(t, client, s, http.MethodGet, "/lab/hermes/status", auth, ""), 502, "lab bridge is unreachable")
		errorDetail(t, fetchParity(t, client, s, http.MethodGet, "/lab/orbit/state", auth, ""), 502, "orbit is unreachable")
		errorDetail(t, fetchParity(t, client, s, http.MethodGet, "/calendar/wrong.ics", nil, ""), 404, "Not Found")
		errorDetail(t, fetchParity(t, client, s, http.MethodGet, "/calendar/"+homeappCalendarToken+".ics", nil, ""), 502, "studio hub unavailable")
	})

	cases := unreachableCases()
	t.Logf("homeapp api unreachable: %d кейсов", len(cases))
	Compare(t, pyServer, goServer, cases, map[string][]string{})
}

// --- TestChatParity --------------------------------------------------------

func seedChatDB(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatalf("seed chat DB: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS turns (
		id integer primary key, owner text, thread text, question text, reply text,
		profile text NOT NULL DEFAULT '')`); err != nil {
		t.Fatalf("seed chat DB: схема: %v", err)
	}
	rows := []struct {
		id       int
		owner    string
		thread   string
		question string
		reply    string
		profile  string
	}{
		{1, homeappOwner, homeappSeededThread, "Старый вопрос", "Старый ответ", "prog"},
		{2, homeappOwner, homeappSeededThread, "Второй вопрос", "Второй ответ", "prog"},
		{3, homeappOwner, homeappSeededThread2, "Другой тред", "Ответ другой", ""},
		{4, "other", homeappSeededThread, "Чужой вопрос", "Чужой ответ", "prog"},
	}
	for _, row := range rows {
		if _, err := db.Exec(
			"INSERT INTO turns(id,owner,thread,question,reply,profile) VALUES(?,?,?,?,?,?)",
			row.id, row.owner, row.thread, row.question, row.reply, row.profile,
		); err != nil {
			t.Fatalf("seed chat DB: insert %d: %v", row.id, err)
		}
	}
}

func TestChatParity(t *testing.T) {
	if os.Getenv("PARITY") != "1" {
		t.Skip("PARITY!=1: дифференциальная сверка homeapp chat пропущена")
	}
	python := parityPython(t)
	script, homeappDir := homeappPaths(t)
	base := t.TempDir()

	hermes := newFakeHermes(t, homeappChatKey)
	boardPy := newFakeBoard(t, homeappOwner)
	boardGo := newFakeBoard(t, homeappOwner)
	pyChatDB := filepath.Join(base, "py-chat.sqlite")
	goChatDB := filepath.Join(base, "go-chat.sqlite")
	seedChatDB(t, pyChatDB)
	seedChatDB(t, goChatDB)

	pyEnv := homeappEnvMap(homeappEnvInput{boardURL: boardPy.URL(), chatDB: pyChatDB, app: "chat"})
	goEnv := homeappEnvMap(homeappEnvInput{boardURL: boardGo.URL(), chatDB: goChatDB, app: "chat"})
	pyServer := StartPython(t, python, script, pythonHomeappEnv(pyEnv), homeappDir)
	goHandler, err := homeapp.NewChat(homeapp.Config{
		Env: func(key string) string { return goEnv[key] },
		Web: homeappassets.FS,
		BaseURLs: map[string]string{
			"board":  boardGo.URL(),
			"hermes": hermes.URL(),
		},
	})
	if err != nil {
		t.Fatalf("homeapp.NewChat: %v", err)
	}
	goRaw := StartGo(t, goHandler) // без обёртки Host — для host check
	goServer := StartGo(t, canonicalHost(goHandler))
	client := parityClient()

	refs := chatRefs(t, homeappDir)
	bothServers(t, pyServer, goServer, func(t *testing.T, s *Server) {
		anchorChat(t, client, s, refs)
	})

	cases := chatCases()
	t.Logf("homeapp chat: %d кейсов Compare", len(cases))
	Compare(t, pyServer, goServer, cases, map[string][]string{})

	t.Run("new thread", func(t *testing.T) {
		verifyNewThread(t, client, pyServer, goServer)
	})
	t.Run("host check", func(t *testing.T) {
		verifyHostCheck(t, client, pyServer, goRaw, homeappChatOrigin)
	})

	compareUpstreamLogs(t, "board (chat)", boardPy.requests(), boardGo.requests())
	even, odd := splitAlternating(t, "hermes", hermes.requests())
	compareUpstreamLogs(t, "hermes", even, odd)
}

type staticRefs struct {
	chatHTML  []byte
	chatJS    []byte
	orbitHTML []byte
	orbitJS   []byte
}

func chatRefs(t *testing.T, homeappDir string) staticRefs {
	t.Helper()
	read := func(name string) []byte {
		raw, err := os.ReadFile(filepath.Join(homeappDir, "app", name))
		if err != nil {
			t.Fatalf("эталон %s: %v", name, err)
		}
		return raw
	}
	return staticRefs{chatHTML: read("chat.html"), chatJS: read("client.js"), orbitHTML: read("orbit.html"), orbitJS: read("orbit.js")}
}

func anchorChat(t *testing.T, client *http.Client, s *Server, refs staticRefs) {
	t.Helper()
	res := fetchParity(t, client, s, http.MethodGet, "/client.js", nil, "")
	if res.status != 200 {
		t.Fatalf("chat /client.js: статус %d, тело %s", res.status, snippet(res.body))
	}
	if !bytes.Equal(res.body, refs.chatJS) {
		t.Errorf("chat /client.js: тело (%d Б) не совпадает с эталоном app/client.js (%d Б)", len(res.body), len(refs.chatJS))
	}
	if ct := res.header.Get("Content-Type"); ct != "text/javascript; charset=utf-8" {
		t.Errorf("chat /client.js: Content-Type=%q", ct)
	}
	if csp := res.header.Get("Content-Security-Policy"); csp != wantChatCSP {
		t.Errorf("chat /client.js: CSP=%q", csp)
	}

	res = fetchParity(t, client, s, http.MethodGet, "/", map[string]string{"Cookie": chatCookieGood}, "")
	if res.status != 200 {
		t.Fatalf("chat /: статус %d, тело %s", res.status, snippet(res.body))
	}
	if !bytes.Equal(res.body, refs.chatHTML) {
		t.Errorf("chat /: тело (%d Б) не совпадает с эталоном app/chat.html (%d Б)", len(res.body), len(refs.chatHTML))
	}
	if csp := res.header.Get("Content-Security-Policy"); csp != wantChatCSP {
		t.Errorf("chat /: CSP=%q", csp)
	}
	if cc := res.header.Get("Cache-Control"); cc != "private, no-store" {
		t.Errorf("chat /: Cache-Control=%q", cc)
	}
	if rp := res.header.Get("Referrer-Policy"); rp != "no-referrer" {
		t.Errorf("chat /: Referrer-Policy=%q", rp)
	}

	errorDetail(t, fetchParity(t, client, s, http.MethodGet, "/", nil, ""), 401, "Unauthorized")
	errorDetail(t, fetchParity(t, client, s, http.MethodGet, "/", map[string]string{"Cookie": chatCookieOther}, ""), 403, "Forbidden")
}

// verifyNewThread — /send без thread: id треда случаен, поэтому NDJSON
// сверяется построчно (чанки равны, последняя строка — {"thread": "<32hex>"}),
// затем сравнивается история по каждому треду с заменой id на «THREAD».
func verifyNewThread(t *testing.T, client *http.Client, py, goServer *Server) {
	t.Helper()
	headers := map[string]string{
		"Origin":       homeappChatOrigin,
		"X-Home-Chat":  "1",
		"Cookie":       chatCookieGood,
		"Content-Type": "application/json",
	}
	type threadResult struct {
		thread string
		chunks []string
	}
	var results [2]threadResult
	threadLine := regexp.MustCompile(`^\{"thread": "([0-9a-f]{32})"\}$`)
	for i, s := range []*Server{py, goServer} {
		res := fetchParity(t, client, s, http.MethodPost, "/send", headers, `{"thread":"","text":"Новый тред"}`)
		if res.status != 200 {
			t.Fatalf("/send новый тред: статус %d, тело %s", res.status, snippet(res.body))
		}
		if ct := res.header.Get("Content-Type"); ct != "application/x-ndjson" {
			t.Errorf("/send новый тред: Content-Type=%q", ct)
		}
		lines := strings.Split(strings.TrimRight(string(res.body), "\n"), "\n")
		if len(lines) < 2 {
			t.Fatalf("/send новый тред: строк NDJSON %d, тело %q", len(lines), snippet(res.body))
		}
		match := threadLine.FindStringSubmatch(lines[len(lines)-1])
		if match == nil {
			t.Fatalf("/send новый тред: последняя строка %q не {\"thread\": \"<32hex>\"}", lines[len(lines)-1])
		}
		for _, line := range lines[:len(lines)-1] {
			if !strings.HasPrefix(line, `{"chunk": "`) {
				t.Errorf("/send новый тред: неожиданная строка NDJSON %q", line)
			}
		}
		results[i] = threadResult{thread: match[1], chunks: lines[:len(lines)-1]}
	}
	if len(results[0].chunks) < 2 {
		t.Errorf("/send новый тред: чанков %d, ожидалось не меньше 2", len(results[0].chunks))
	}
	if strings.Join(results[0].chunks, "\n") != strings.Join(results[1].chunks, "\n") {
		t.Errorf("/send новый тред: чанки различаются: python=%q go=%q", results[0].chunks, results[1].chunks)
	}

	var histories [2]any
	for i, s := range []*Server{py, goServer} {
		res := fetchParity(t, client, s, http.MethodPost, "/history?thread="+results[i].thread,
			map[string]string{"Origin": homeappChatOrigin, "X-Home-Chat": "1", "Cookie": chatCookieGood}, "")
		if res.status != 200 {
			t.Fatalf("/history нового треда: статус %d, тело %s", res.status, snippet(res.body))
		}
		value, err := decodeBodyJSON(res.body)
		if err != nil {
			t.Fatalf("/history нового треда: JSON: %v", err)
		}
		histories[i] = replaceThreadID(value, results[i].thread)
	}
	if d := jsonDiff(histories[0], histories[1], "$", nil, false); d != "" {
		t.Errorf("/history нового треда различается после замены id: %s", d)
	}
	obj := wantMap(t, "история нового треда", histories[0])
	turns := wantList(t, "turns", obj["turns"])
	if len(turns) != 1 {
		t.Fatalf("история нового треда: %d реплик, ожидалась 1", len(turns))
	}
	turn := wantMap(t, "turns[0]", turns[0])
	wantString(t, "turns[0].question", turn["question"], "Новый тред")
	wantString(t, "turns[0].reply", turn["reply"], "model=hermes-agent; n=1; first=Новый тред; last=Новый тред")
	chats := wantList(t, "chats", obj["chats"])
	if len(chats) == 0 {
		t.Fatalf("история нового треда: список chats пуст")
	}
	wantString(t, "chats[0].title", wantMap(t, "chats[0]", chats[0])["title"], "Новый тред")
	wantString(t, "chats[0].thread", wantMap(t, "chats[0]", chats[0])["thread"], "THREAD")
}

// replaceThreadID заменяет значения thread во всех объектах на «THREAD».
func replaceThreadID(v any, thread string) any {
	switch x := v.(type) {
	case map[string]any:
		for key, child := range x {
			if key == "thread" {
				if _, isString := child.(string); isString {
					x[key] = "THREAD"
					continue
				}
			}
			x[key] = replaceThreadID(child, thread)
		}
		return x
	case []any:
		for i, child := range x {
			x[i] = replaceThreadID(child, thread)
		}
		return x
	default:
		return v
	}
}

// verifyHostCheck — TrustedHostMiddleware: разрешённый Host (с портом и без)
// отдаёт статику (200), чужой — 400 text/plain «Invalid host header» с
// secure-заголовками. Go-сервер здесь без canonicalHost-обёртки.
func verifyHostCheck(t *testing.T, client *http.Client, py, goRaw *Server, _ string) {
	t.Helper()
	csp := wantChatCSP
	if strings.Contains(t.Name(), "Orbit") {
		csp = wantOrbitCSP
	}
	for _, host := range []string{"192.168.1.100", "192.168.1.100:9999"} {
		ra := fetchParityHost(t, client, py, http.MethodGet, "/client.js", host, nil, "")
		rb := fetchParityHost(t, client, goRaw, http.MethodGet, "/client.js", host, nil, "")
		if ra.status != 200 || rb.status != 200 {
			t.Fatalf("Host %q: статусы python=%d go=%d, ожидалось 200/200", host, ra.status, rb.status)
		}
		if !bytes.Equal(ra.body, rb.body) || len(ra.body) == 0 {
			t.Errorf("Host %q: тело /client.js различается (python %d Б, go %d Б)", host, len(ra.body), len(rb.body))
		}
		if ra.header.Get("Content-Security-Policy") != csp || rb.header.Get("Content-Security-Policy") != csp {
			t.Errorf("Host %q: CSP python=%q go=%q", host, ra.header.Get("Content-Security-Policy"), rb.header.Get("Content-Security-Policy"))
		}
	}
	for _, host := range []string{"evil.example", "192.168.1.100.evil", "192.168.1.10"} {
		ra := fetchParityHost(t, client, py, http.MethodGet, "/client.js", host, nil, "")
		rb := fetchParityHost(t, client, goRaw, http.MethodGet, "/client.js", host, nil, "")
		if ra.status != 400 || rb.status != 400 {
			t.Fatalf("Host %q: статусы python=%d go=%d, ожидалось 400/400", host, ra.status, rb.status)
		}
		if string(ra.body) != "Invalid host header" || string(rb.body) != "Invalid host header" {
			t.Errorf("Host %q: тела python=%q go=%q, ожидалось «Invalid host header»", host, snippet(ra.body), snippet(rb.body))
		}
		for name, res := range map[string]parityResponse{"python": ra, "go": rb} {
			if ct := res.header.Get("Content-Type"); ct != "text/plain; charset=utf-8" {
				t.Errorf("Host %q (%s): Content-Type=%q", host, name, ct)
			}
			if cspGot := res.header.Get("Content-Security-Policy"); cspGot != csp {
				t.Errorf("Host %q (%s): CSP=%q", host, name, cspGot)
			}
		}
	}
}

// --- TestOrbitUIParity -----------------------------------------------------

func TestOrbitUIParity(t *testing.T) {
	if os.Getenv("PARITY") != "1" {
		t.Skip("PARITY!=1: дифференциальная сверка homeapp orbit-ui пропущена")
	}
	python := parityPython(t)
	script, homeappDir := homeappPaths(t)
	base := t.TempDir()

	boardPy := newFakeBoard(t, homeappOwner)
	boardGo := newFakeBoard(t, homeappOwner)
	orbitPy := newFakeOrbit(t)
	orbitGo := newFakeOrbit(t)

	pyEnv := homeappEnvMap(homeappEnvInput{
		boardURL: boardPy.URL(), orbitURL: orbitPy.URL(),
		ideaDB: filepath.Join(base, "orbit-py-ideas.sqlite"), chatDB: filepath.Join(base, "orbit-py-chat.sqlite"),
		app: "orbit_ui",
	})
	goEnv := homeappEnvMap(homeappEnvInput{
		boardURL: boardGo.URL(), orbitURL: orbitGo.URL(),
		ideaDB: filepath.Join(base, "orbit-go-ideas.sqlite"), chatDB: filepath.Join(base, "orbit-go-chat.sqlite"),
		app: "orbit_ui",
	})
	pyServer := StartPython(t, python, script, pythonHomeappEnv(pyEnv), homeappDir)
	goHandler, err := homeapp.NewOrbitUI(homeapp.Config{
		Env: func(key string) string { return goEnv[key] },
		Web: homeappassets.FS,
		BaseURLs: map[string]string{
			"board": boardGo.URL(),
			"orbit": orbitGo.URL(),
		},
	})
	if err != nil {
		t.Fatalf("homeapp.NewOrbitUI: %v", err)
	}
	goRaw := StartGo(t, goHandler)
	goServer := StartGo(t, canonicalHost(goHandler))
	client := parityClient()

	refs := chatRefs(t, homeappDir)
	bothServers(t, pyServer, goServer, func(t *testing.T, s *Server) {
		anchorOrbitUI(t, client, s, refs)
	})

	cases := orbitUICases()
	t.Logf("homeapp orbit-ui: %d кейсов Compare", len(cases))
	Compare(t, pyServer, goServer, cases, map[string][]string{})

	t.Run("host check", func(t *testing.T) {
		verifyHostCheck(t, client, pyServer, goRaw, homeappOrbitOrigin)
	})

	compareUpstreamLogs(t, "board (orbit-ui)", boardPy.requests(), boardGo.requests())
	compareUpstreamLogs(t, "orbit (orbit-ui)", orbitPy.requests(), orbitGo.requests())
}

func anchorOrbitUI(t *testing.T, client *http.Client, s *Server, refs staticRefs) {
	t.Helper()
	res := fetchParity(t, client, s, http.MethodGet, "/client.js", nil, "")
	if res.status != 200 {
		t.Fatalf("orbit /client.js: статус %d, тело %s", res.status, snippet(res.body))
	}
	if !bytes.Equal(res.body, refs.orbitJS) {
		t.Errorf("orbit /client.js: тело (%d Б) не совпадает с эталоном app/orbit.js (%d Б)", len(res.body), len(refs.orbitJS))
	}
	if ct := res.header.Get("Content-Type"); ct != "text/javascript; charset=utf-8" {
		t.Errorf("orbit /client.js: Content-Type=%q", ct)
	}
	if csp := res.header.Get("Content-Security-Policy"); csp != wantOrbitCSP {
		t.Errorf("orbit /client.js: CSP=%q", csp)
	}

	res = fetchParity(t, client, s, http.MethodGet, "/", map[string]string{"Cookie": chatCookieGood}, "")
	if res.status != 200 {
		t.Fatalf("orbit /: статус %d, тело %s", res.status, snippet(res.body))
	}
	if !bytes.Equal(res.body, refs.orbitHTML) {
		t.Errorf("orbit /: тело (%d Б) не совпадает с эталоном app/orbit.html (%d Б)", len(res.body), len(refs.orbitHTML))
	}
	if csp := res.header.Get("Content-Security-Policy"); csp != wantOrbitCSP {
		t.Errorf("orbit /: CSP=%q", csp)
	}
	errorDetail(t, fetchParity(t, client, s, http.MethodGet, "/", nil, ""), 401, "Unauthorized")
	errorDetail(t, fetchParity(t, client, s, http.MethodGet, "/", map[string]string{"Cookie": chatCookieOther}, ""), 403, "Forbidden")

	res = fetchParity(t, client, s, http.MethodGet, "/api/state", map[string]string{"Cookie": chatCookieGood}, "")
	if res.status != 200 {
		t.Fatalf("orbit /api/state: статус %d, тело %s", res.status, snippet(res.body))
	}
	state := parityJSON(t, "orbit /api/state", res.body)
	wantString(t, "orbit state.version", state["version"], "1.0.0")
	if services := wantMap(t, "orbit state.services", state["services"]); services["docker"] == nil {
		t.Errorf("orbit /api/state: нет services.docker")
	}

	res = fetchParity(t, client, s, http.MethodGet, "/api/qr/1", map[string]string{"Cookie": chatCookieGood}, "")
	if res.status != 200 {
		t.Fatalf("orbit /api/qr/1: статус %d", res.status)
	}
	if ct := res.header.Get("Content-Type"); ct != "image/png" {
		t.Errorf("orbit /api/qr/1: Content-Type=%q", ct)
	}
	if !bytes.HasPrefix(res.body, []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}) {
		t.Errorf("orbit /api/qr/1: тело не PNG: %q", snippet(res.body))
	}

	headers := orbitPostHeaders(homeappOrbitOrigin, "1", chatCookieGood)
	res = fetchParity(t, client, s, http.MethodPost, "/api/change", headers, `{"action":"refresh-trusted"}`)
	if res.status != 200 {
		t.Fatalf("orbit /api/change: статус %d, тело %s", res.status, snippet(res.body))
	}
	change := parityJSON(t, "orbit /api/change", res.body)
	wantBool(t, "change.ok", change["ok"], true)
	wantString(t, "change.echo.action", wantMap(t, "change.echo", change["echo"])["action"], "refresh-trusted")
}

// splitAlternating делит общий журнал запросов на чётные (Python) и нечётные
// (Go): Compare выполняет кейс сначала на Python, затем на Go.
func splitAlternating(t *testing.T, name string, items []upstreamRequest) ([]upstreamRequest, []upstreamRequest) {
	t.Helper()
	if len(items) == 0 || len(items)%2 != 0 {
		t.Fatalf("%s: ожидалось чётное число запросов (пары python/go), получено %d", name, len(items))
	}
	even := make([]upstreamRequest, 0, len(items)/2)
	odd := make([]upstreamRequest, 0, len(items)/2)
	for i := 0; i < len(items); i += 2 {
		even = append(even, items[i])
		odd = append(odd, items[i+1])
	}
	return even, odd
}
