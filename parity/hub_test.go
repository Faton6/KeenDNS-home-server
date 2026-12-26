package parity

// Дифференциальная сверка hub: Go (internal/hub + hubassets.FS) против
// Python-эталона (hub/server.py через parity/hub_py.py, waitress без
// фоновых потоков).
//
// Подготовка данных (одинаковые для обоих серверов):
//  1. Python-хаб поднимается на временном DATA (jobs.init() в обёртке),
//     через HTTP выполняются POST /login и POST /study {"op":"demo"} — так
//     появляется демо-курс и проверяется живой запрос;
//  2. сервер останавливается; в DATA добавляются одинаковые фикстуры: файлы
//     media (jpg/mp4 для /media, /delivery, /export), посты с разными
//     состояниями (включая sending → unknown при init), задания jobs (включая
//     running → «Прервано при перезапуске» при init);
//  3. каталог DATA копируется для Go; Python и Go стартуют на идентичных
//     копиях, с одинаковым окружением (HUB_PASSWORD, TZ, LIVE, PUBLIC_URL,
//     TG_*); Go получает DATA отдельно через Config.DataDir.
//
// Фоновые циклы не запускаются ни у Go (hub.New не стартует циклы; StartJobs/
// StartProbe/StartStudy — в cmd/hub), ни у Python (hub_py.py вызывает только
// connections.load() + jobs.init()). Поэтому volatile-ключей (health probe,
// jobs note/status от воркеров) нет и ignore не используется.

import (
	"database/sql"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	hubassets "github.com/Faton6/home-lab/hub"
	"github.com/Faton6/home-lab/internal/hub"

	_ "modernc.org/sqlite"
)

// hubEnvVars — окружение hub, одинаковое для Python и Go (кроме DATA).
var hubEnvVars = map[string]string{
	"HUB_PASSWORD": hubPassword,
	"LIVE":         "1",
	"PUBLIC_URL":   hubPublicURL,
	"TG_BOT":       "123456:parity-bot",
	"TG_CHANNEL":   "@parity_channel",
	"TZ":           "Europe/Istanbul",
	// STUDIO_SERVICE_TOKEN — для кейсов сервис-токена (Bearer ≥32 символов).
	"STUDIO_SERVICE_TOKEN": strings.Repeat("s", 64),
}

func pythonHubEnv(dataDir string) []string {
	home := os.Getenv("HOME")
	if home == "" {
		home = "/tmp"
	}
	env := []string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"HOME=" + home,
		"LANG=C.UTF-8",
		"PYTHONDONTWRITEBYTECODE=1",
		"PYTHONUNBUFFERED=1",
		"DATA=" + dataDir,
	}
	keys := make([]string, 0, len(hubEnvVars))
	for key := range hubEnvVars {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		env = append(env, key+"="+hubEnvVars[key])
	}
	return env
}

func goHubEnv(dataDir string) map[string]string {
	env := make(map[string]string, len(hubEnvVars)+1)
	for key, value := range hubEnvVars {
		env[key] = value
	}
	env["DATA"] = dataDir
	return env
}

func TestHubParity(t *testing.T) {
	if os.Getenv("PARITY") != "1" {
		t.Skip("PARITY!=1: дифференциальная сверка hub пропущена")
	}
	python := os.Getenv("PARITY_PYTHON")
	if python == "" {
		python = "/tmp/ha-venv/bin/python"
	}
	if info, err := os.Stat(python); err != nil || info.IsDir() {
		t.Fatalf("PARITY_PYTHON=%q недоступен: %v", python, err)
	}
	hubDir, err := filepath.Abs(filepath.Join("..", "hub"))
	if err != nil {
		t.Fatalf("путь hub: %v", err)
	}
	script, err := filepath.Abs("hub_py.py")
	if err != nil {
		t.Fatalf("путь hub_py.py: %v", err)
	}
	for _, path := range []string{filepath.Join(hubDir, "server.py"), script} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("нет файла %s: %v", path, err)
		}
	}

	base := t.TempDir()
	pyData := filepath.Join(base, "python-data")
	goData := filepath.Join(base, "go-data")

	// Шаг 1: seed Python-хаба — init БД + /study op=demo через HTTP.
	seed := StartPython(t, python, script, pythonHubEnv(pyData), hubDir)
	seedLoginCookie := seedLogin(t, seed.BaseURL)
	seedDemo(t, seed.BaseURL, seedLoginCookie)
	seed.Close()
	if err := os.MkdirAll(filepath.Join(goData), 0o755); err != nil {
		t.Fatalf("каталог go-data: %v", err)
	}

	// Шаг 2: одинаковые фикстуры в pyData (медиа + посты + задания).
	seedHubFixtures(t, pyData)

	// Шаг 3: копия DATA для Go и запуск обоих серверов.
	copyTree(t, pyData, goData)

	pyServer := StartPython(t, python, script, pythonHubEnv(pyData), hubDir)

	goEnv := goHubEnv(goData)
	app, err := hub.New(hub.Config{
		DataDir:   goData,
		Web:       hubassets.FS,
		Env:       func(key string) string { return goEnv[key] },
		LookupEnv: func(key string) (string, bool) { value, ok := goEnv[key]; return value, ok },
	})
	if err != nil {
		t.Fatalf("hub.New: %v", err)
	}
	t.Cleanup(func() { _ = app.Close() })
	goServer := StartGo(t, app.Handler())

	cases := hubCases()
	t.Logf("hub parity: %d кейсов", len(cases))
	Compare(t, pyServer, goServer, cases, map[string][]string{})

	t.Run("pair exchange", func(t *testing.T) {
		verifyPairFlow(t, pyServer, goServer)
	})
}

type seedClient struct {
	client *http.Client
}

func newSeedClient() *seedClient {
	return &seedClient{client: &http.Client{
		Transport:     &http.Transport{Proxy: nil, DisableCompression: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       30 * time.Second,
	}}
}

func (s *seedClient) post(t *testing.T, baseURL, path, body, cookie string) (int, []byte, []*http.Cookie) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, baseURL+path, strings.NewReader(body))
	if err != nil {
		t.Fatalf("seed request %s: %v", path, err)
	}
	req.Header.Set("X-Home", "1")
	req.Header.Set("Content-Type", "application/json")
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		t.Fatalf("seed POST %s: %v", path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("seed POST %s: чтение тела: %v", path, err)
	}
	return resp.StatusCode, raw, resp.Cookies()
}

func (s *seedClient) get(t *testing.T, baseURL, path, cookie string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, baseURL+path, nil)
	if err != nil {
		t.Fatalf("seed request %s: %v", path, err)
	}
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		t.Fatalf("seed GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("seed GET %s: чтение тела: %v", path, err)
	}
	return resp.StatusCode, raw
}

// seedLogin — POST /login на seed-сервере, возвращает Cookie «hub=…».
func seedLogin(t *testing.T, baseURL string) string {
	t.Helper()
	client := newSeedClient()
	status, body, cookies := client.post(t, baseURL, "/login", mustJSON(map[string]any{"password": hubPassword}), "")
	if status != http.StatusOK {
		t.Fatalf("seed /login: статус %d, тело %s", status, body)
	}
	for _, cookie := range cookies {
		if cookie.Name == "hub" && cookie.Value != "" {
			return "hub=" + cookie.Value
		}
	}
	t.Fatalf("seed /login: нет куки hub в Set-Cookie")
	return ""
}

// seedDemo — POST /study {"op":"demo"} через HTTP; проверяет, что демо-курс
// создан с id=1 (на него опирается матрица кейсов).
func seedDemo(t *testing.T, baseURL, cookie string) {
	t.Helper()
	client := newSeedClient()
	status, body, _ := client.post(t, baseURL, "/study", mustJSON(map[string]any{"op": "demo"}), cookie)
	if status != http.StatusOK {
		t.Fatalf("seed /study demo: статус %d, тело %s", status, body)
	}
	var result map[string]any
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatalf("seed /study demo: разбор ответа %s: %v", body, err)
	}
	if id, ok := result["id"].(float64); !ok || id != 1 {
		t.Fatalf("seed /study demo: ожидался id=1, ответ %s", body)
	}
}

type postFixture struct {
	id      int64
	kind    string
	state   string
	rev     int64
	data    any
	due     any
	targets string
}

func researchFixtureData(title, source string, extra map[string]any) map[string]any {
	data := map[string]any{
		"title":  title,
		"source": source,
		"check":  "Проверка: " + title,
		"next":   "Следующий шаг",
		"tg":     "Текст для Telegram: " + title,
		"x":      "X text: " + title,
		"li":     "LinkedIn: " + title,
	}
	for key, value := range extra {
		data[key] = value
	}
	return data
}

func mediaFixtureData(title string, files []string, assets []string, ig string) map[string]any {
	fileList := make([]any, 0, len(files))
	for _, name := range files {
		fileList = append(fileList, name)
	}
	assetList := make([]any, 0, len(assets))
	for _, id := range assets {
		assetList = append(assetList, id)
	}
	return map[string]any{
		"title":  title,
		"files":  fileList,
		"assets": assetList,
		"ig":     ig,
		"check":  "Проверьте лица и личные детали. Подпись по дате. Для описания кадра подключите Ollama.",
	}
}

func writeFixtureFile(t *testing.T, path string, size int) {
	t.Helper()
	data := make([]byte, size)
	for i := range data {
		data[i] = byte((i*7 + 13) % 251)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("запись %s: %v", path, err)
	}
}

// seedHubFixtures добавляет в DATA (после остановки seed-сервера) медиа-файлы,
// посты с разными состояниями и задания jobs. Всё детерминировано: те же id,
// rev, data, due и status попадут в копию для Go.
func seedHubFixtures(t *testing.T, dataDir string) {
	t.Helper()
	mediaDir := filepath.Join(dataDir, "media")
	writeFixtureFile(t, filepath.Join(mediaDir, hubMediaJPG1), 1024)
	writeFixtureFile(t, filepath.Join(mediaDir, hubMediaJPG2), 500)
	writeFixtureFile(t, filepath.Join(mediaDir, hubMediaMP4), 300)

	dbPath := filepath.Join(dataDir, "hub.sqlite")
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(dbPath)+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatalf("seed sqlite: %v", err)
	}
	defer db.Close()

	var count int
	if err := db.QueryRow("select count(*) from posts").Scan(&count); err != nil {
		t.Fatalf("seed: подсчёт posts: %v", err)
	}
	if count != 1 {
		t.Fatalf("seed: ожидался 1 пост из first.json, получено %d", count)
	}

	posts := []postFixture{
		{2, "research", "review", 1, researchFixtureData("Море данных", "https://example.org/sea", nil), nil, "{}"},
		{3, "research", "scheduled", 1, researchFixtureData("Risk detector notes", "https://example.org/risk-1", map[string]any{"x": "risk signal в X"}), 2000000000.5, `{"tg":"pending"}`},
		{4, "research", "rejected", 1, researchFixtureData("Research note 4", "https://example.org/4", nil), nil, "{}"},
		{5, "research", "posted", 1, researchFixtureData("Research note 5", "https://example.org/5", nil), nil, "{}"},
		{6, "research", "test", 1, researchFixtureData("Research note 6", "https://example.org/6", nil), nil, "{}"},
		{7, "research", "exported", 1, researchFixtureData("Research note 7", "https://example.org/7", nil), nil, "{}"},
		{8, "research", "checked", 1, researchFixtureData("Research note 8", "https://example.org/8", nil), nil, "{}"},
		{9, "research", "review", 1, researchFixtureData("Research note 9", "https://example.org/9", nil), nil, "{}"},
		{10, "research", "review", 1, researchFixtureData("Research note 10", "https://example.org/10", nil), nil, "{}"},
		{11, "research", "review", 1, researchFixtureData("Research note 11", "https://example.org/11", nil), nil, "{}"},
		{12, "research", "review", 1, researchFixtureData("Research note 12", "https://example.org/12", nil), nil, "{}"},
		{13, "research", "review", 1, researchFixtureData("Research note 13", "https://example.org/13", nil), nil, "{}"},
		{14, "media", "review", 1, mediaFixtureData("Карусель · 01.01.2026", []string{hubMediaJPG1, hubMediaJPG2}, []string{"asset-a", "asset-b"}, "Подпись для Instagram"), nil, "{}"},
		{15, "media", "posted", 1, mediaFixtureData("Фото · 02.01.2026", []string{hubMediaJPG1}, []string{"asset-c"}, "Ещё одна подпись"), nil, "{}"},
		{16, "research", "sending", 1, researchFixtureData("Прерванный пост", "https://example.org/16", nil), nil, "{}"},
	}
	for _, post := range posts {
		raw, err := json.Marshal(post.data)
		if err != nil {
			t.Fatalf("seed: JSON поста %d: %v", post.id, err)
		}
		if _, err := db.Exec(
			"insert into posts(id,kind,state,rev,data,due,targets) values(?,?,?,?,?,?,?)",
			post.id, post.kind, post.state, post.rev, string(raw), post.due, post.targets); err != nil {
			t.Fatalf("seed: insert поста %d: %v", post.id, err)
		}
	}

	jobs := []struct {
		id     int64
		kind   string
		note   string
		status string
		stamp  string
	}{
		{1, "research", "/win старый факт", "done", "seed-done"},
		{2, "research", "/paper старая тема", "failed", "seed-failed-research"},
		{3, "media", "", "failed", "seed-failed-media"},
		{4, "research", "/project проект", "running", "seed-running"},
	}
	for _, job := range jobs {
		if _, err := db.Exec(
			"insert into jobs(id,kind,note,status,stamp) values(?,?,?,?,?)",
			job.id, job.kind, job.note, job.status, job.stamp); err != nil {
			t.Fatalf("seed: insert задания %d: %v", job.id, err)
		}
	}
}

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, raw, 0o644)
	})
	if err != nil {
		t.Fatalf("копирование DATA %s → %s: %v", src, dst, err)
	}
}

// verifyPairFlow проверяет успешный обмен кода привязки (/connections
// action=pair → /pair → device-токен → revoke) на каждом сервере отдельно:
// значения кодов/токенов случайны, поэтому сравниваются статусы, длины и
// признак paired, а не сами значения.
func verifyPairFlow(t *testing.T, a, b *Server) {
	t.Helper()
	type pairResult struct {
		issueStatus    int
		codeLen        int
		exchangeStatus int
		tokenLen       int
		reuseStatus    int
		pairedAfter    bool
		revokeStatus   int
		pairedRevoked  bool
	}
	run := func(s *Server) pairResult {
		client := newSeedClient()
		result := pairResult{}
		status, body, cookies := client.post(t, s.BaseURL, "/login", mustJSON(map[string]any{"password": hubPassword}), "")
		if status != http.StatusOK {
			t.Fatalf("pair flow: /login статус %d, тело %s", status, body)
		}
		var cookie string
		for _, c := range cookies {
			if c.Name == "hub" {
				cookie = "hub=" + c.Value
			}
		}
		status, body, _ = client.post(t, s.BaseURL, "/connections", mustJSON(map[string]any{"password": hubPassword, "action": "pair"}), cookie)
		result.issueStatus = status
		var issued map[string]any
		_ = json.Unmarshal(body, &issued)
		code, _ := issued["code"].(string)
		result.codeLen = len(code)

		status, body, _ = client.post(t, s.BaseURL, "/pair", mustJSON(map[string]any{"code": code}), "")
		result.exchangeStatus = status
		var exchanged map[string]any
		_ = json.Unmarshal(body, &exchanged)
		token, _ := exchanged["token"].(string)
		result.tokenLen = len(token)

		status, _, _ = client.post(t, s.BaseURL, "/pair", mustJSON(map[string]any{"code": code}), "")
		result.reuseStatus = status

		status, body = client.get(t, s.BaseURL, "/connections", cookie)
		if status != http.StatusOK {
			t.Fatalf("pair flow: GET /connections статус %d, тело %s", status, body)
		}
		var described map[string]any
		_ = json.Unmarshal(body, &described)
		result.pairedAfter, _ = described["paired"].(bool)

		status, _, _ = client.post(t, s.BaseURL, "/connections", mustJSON(map[string]any{"password": hubPassword, "action": "revoke"}), cookie)
		result.revokeStatus = status
		status, body = client.get(t, s.BaseURL, "/connections", cookie)
		if status != http.StatusOK {
			t.Fatalf("pair flow: GET /connections после revoke статус %d, тело %s", status, body)
		}
		described = nil
		_ = json.Unmarshal(body, &described)
		result.pairedRevoked, _ = described["paired"].(bool)
		return result
	}

	ra, rb := run(a), run(b)
	t.Logf("pair flow: python=%+v go=%+v", ra, rb)
	if ra != rb {
		t.Errorf("pair flow различается: python=%+v go=%+v", ra, rb)
	}
	if ra.issueStatus != http.StatusOK || ra.codeLen != 24 ||
		ra.exchangeStatus != http.StatusOK || ra.tokenLen != 48 ||
		ra.reuseStatus != http.StatusForbidden || !ra.pairedAfter ||
		ra.revokeStatus != http.StatusOK || ra.pairedRevoked {
		t.Errorf("pair flow: неожиданный результат %+v", ra)
	}
}
