package parity

// Дифференциальная сверка orbit: Go (internal/orbit) против Python-эталона
// (orbit/app.py через parity/orbit_py.py, uvicorn без lifespan-циклов).
//
// Подготовка данных (одинаковая для обоих серверов):
//  1. Python app.init() создаёт временную БД (схема trusted.SCHEMA + users/
//     providers/usage/service_networks/config с seed config);
//  2. в БД через SQL добавляются одинаковые фикстуры: два пользователя
//     (ручной endpoint с фиксированным токеном 43 символа и привязанный к
//     ref каталога — каталог не настроен, ORBIT_CATALOG_URL не задан), два
//     провайдера (один с source https — auto=true, но без фоновых циклов и
//     без refresh его никто не скачивает; второй ручной), usage, сеть
//     youtube; файл БД копируется для Go;
//  3. Python (orbit_py.py: init() + uvicorn lifespan="off") и Go (orbit.NewApp
//     на httptest, без RunProviderSync/RunTrustedSync) стартуют на идентичных
//     копиях БД с одинаковым ORBIT_PUBLIC (со слешем — оба rstrip("/")).
//
// Сравнение: harness.Compare для детерминированных ответов (72 кейса:
// маршруты/методы/404/405/403, POST /api все action'ы, GET /sub/{token});
// случайные значения нормализуются отдельными подтестами:
//  - токены подписки (link = BASE + "/sub/" + token_urlsafe(32), 43 символа;
//    создание пользователя и rotate дают разные токены у Python и Go) —
//    нормализация link в /api и сравнение профиля по своему токену на каждом
//    сервере;
//  - providers[*].checked (time.time() при создании провайдера) — сравнение
//    вида числа (float) без значения;
//  - QR: байты SVG различаются (SvgPathImage vs go-qrcode, T23) — сверяются
//    только статус, Content-Type "image/svg+xml", security-заголовки и факт
//    <svg; 404 — в общей матрице.
//
// Принятые расхождения T21–T23 (не входят в матрицу, см. README):
//  - 422 pydantic detail — список (Python) vs строка {"detail":"invalid
//    request"} (Go, §5.3) — кейсы валидации сверяют только статус 422;
//  - 500 JSON vs text/plain — не провоцируются;
//  - HEAD → 404 у Go vs 405+Allow у FastAPI, trailing slash 307 vs 404 —
//    не генерируются;
//  - ORBIT_PUBLIC="" fallback — не используется (задан непустой);
//  - hex-float/underscore-числовые строки, readings строками, modern:"true" —
//    вне матрицы (остаточные расхождения pydantic-lax из T23).

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Faton6/home-lab/internal/orbit"

	_ "modernc.org/sqlite"
)

const (
	// orbitBase — ORBIT_PUBLIC; env задаётся со слешем, оба сервера срезают.
	orbitBase      = "https://orbit.example"
	orbitEnvPublic = orbitBase + "/"

	// orbitTokenTail — 32 символа; с префиксом 11 символов = 43, как
	// secrets.token_urlsafe(32). Фиксированные токены фикстур позволяют
	// сравнивать /api и /sub/{token} точно до первого rotate.
	orbitTokenTail = "0123456789abcdefghijklmnopqrstuv"
)

var (
	orbitTokenAlice = "AliceToken_" + orbitTokenTail
	orbitTokenBob   = "BobToken___" + orbitTokenTail
)

// Фикстуры нод в формате Xray-core 26 (плоские settings, без vnext) —
// те же, что сохраняют vless()/flat() Python после разбора VLESS-ссылок.
const (
	orbitNodeHome1 = `{"protocol":"vless","settings":{"address":"home.example.org","port":443,"id":"123e4567-e89b-12d3-a456-426614174000","encryption":"none","flow":""},"streamSettings":{"network":"tcp","security":"tls","tlsSettings":{"serverName":"home.example.org","fingerprint":"chrome"}}}`
	orbitNodeWS1   = `{"protocol":"vless","settings":{"address":"relay.example.org","port":8443,"id":"223e4567-e89b-12d3-a456-426614174000","encryption":"none","flow":""},"streamSettings":{"network":"ws","security":"tls","tlsSettings":{"serverName":"relay.example.org","fingerprint":"chrome"},"wsSettings":{"host":"relay.example.org","path":"/ws"}}}`
	orbitNodeLTE1  = `{"protocol":"vless","settings":{"address":"mobile.example.org","port":443,"id":"323e4567-e89b-12d3-a456-426614174000","encryption":"none","flow":"xtls-rprx-vision"},"streamSettings":{"network":"tcp","security":"reality","realitySettings":{"serverName":"mobile.example.org","fingerprint":"chrome","publicKey":"9SL1IaCPY1kj5ZZ79Dbwz5ZBt2FFtiWDkIGh0UmWKyI","shortId":"1234","spiderX":""}}}`

	orbitNodeHome2 = `{"protocol":"vless","settings":{"address":"home2.example.org","port":443,"id":"423e4567-e89b-12d3-a456-426614174000","encryption":"none","flow":""},"streamSettings":{"network":"tcp","security":"tls","tlsSettings":{"serverName":"home2.example.org","fingerprint":"chrome"}}}`
	orbitNodeLTE2  = `{"protocol":"vless","settings":{"address":"mobile2.example.org","port":443,"id":"523e4567-e89b-12d3-a456-426614174000","encryption":"none","flow":"xtls-rprx-vision"},"streamSettings":{"network":"tcp","security":"reality","realitySettings":{"serverName":"mobile2.example.org","fingerprint":"chrome","publicKey":"9SL1IaCPY1kj5ZZ79Dbwz5ZBt2FFtiWDkIGh0UmWKyI","shortId":"5678","spiderX":""}}}`
)

var (
	orbitProvider1Nodes = `{"home":[` + orbitNodeHome1 + `,` + orbitNodeWS1 + `],"lte":[` + orbitNodeLTE1 + `]}`
	orbitProvider2Nodes = `{"home":[` + orbitNodeHome2 + `],"lte":[` + orbitNodeLTE2 + `]}`
)

// VLESS-ссылки/ленты для POST /api (без https-источников: сеть не нужна).
const (
	orbitGuestLink = "vless://123e4567-e89b-12d3-a456-426614174000@guest.example.org:443?security=tls&type=tcp"
	orbitAliceLink = "vless://123e4567-e89b-12d3-a456-426614174000@alice-home.example.org:443?security=tls&type=tcp"
	orbitBobLink   = "vless://223e4567-e89b-12d3-a456-426614174000@relay.example.org:8443?security=tls&type=ws&host=relay.example.org&path=%2Fws"

	orbitProvider3Feed = "vless://123e4567-e89b-12d3-a456-426614174000@feed1.example.org:443?security=tls&type=tcp#node1\n" +
		"vless://223e4567-e89b-12d3-a456-426614174000@feed2.example.org:443?security=reality&pbk=9SL1IaCPY1kj5ZZ79Dbwz5ZBt2FFtiWDkIGh0UmWKyI&sid=abcd&type=tcp&flow=xtls-rprx-vision#node2"
	orbitProvider4Feed = "vless://323e4567-e89b-12d3-a456-426614174000@feed4.example.org:443?security=tls&type=ws&host=feed4.example.org&path=%2Fws"
)

func pythonOrbitEnv(dbPath string) []string {
	home := os.Getenv("HOME")
	if home == "" {
		home = "/tmp"
	}
	// ORBIT_CATALOG_URL/ORBIT_CATALOG_KEY намеренно отсутствуют.
	return []string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"HOME=" + home,
		"LANG=C.UTF-8",
		"PYTHONDONTWRITEBYTECODE=1",
		"PYTHONUNBUFFERED=1",
		"ORBIT_DB=" + dbPath,
		"ORBIT_PUBLIC=" + orbitEnvPublic,
	}
}

func TestOrbitParity(t *testing.T) {
	if os.Getenv("PARITY") != "1" {
		t.Skip("PARITY!=1: дифференциальная сверка orbit пропущена")
	}
	python := os.Getenv("PARITY_PYTHON")
	if python == "" {
		python = "/tmp/ha-venv/bin/python"
	}
	if info, err := os.Stat(python); err != nil || info.IsDir() {
		t.Fatalf("PARITY_PYTHON=%q недоступен: %v", python, err)
	}
	orbitDir, err := filepath.Abs(filepath.Join("..", "orbit"))
	if err != nil {
		t.Fatalf("путь orbit: %v", err)
	}
	script, err := filepath.Abs("orbit_py.py")
	if err != nil {
		t.Fatalf("путь orbit_py.py: %v", err)
	}
	for _, path := range []string{filepath.Join(orbitDir, "app.py"), script} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("нет файла %s: %v", path, err)
		}
	}

	base := t.TempDir()
	pyDir := filepath.Join(base, "python")
	goDir := filepath.Join(base, "go")
	for _, dir := range []string{pyDir, goDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("каталог %s: %v", dir, err)
		}
	}
	pyDB := filepath.Join(pyDir, "orbit.db")
	goDB := filepath.Join(goDir, "orbit.db")

	// Шаг 1-2: схема Python init() + одинаковые фикстуры; копия БД для Go.
	seedOrbitDB(t, python, orbitDir, pyDB)
	copyOrbitFile(t, pyDB, goDB)

	// Шаг 3: оба сервера на идентичных копиях БД.
	pyServer := StartPython(t, python, script, pythonOrbitEnv(pyDB), orbitDir)

	trusted := orbit.NewTrusted(orbit.TrustedConfig{URL: "", KeyPath: filepath.Join(base, "no-catalog.key")})
	app, err := orbit.NewApp(orbit.AppConfig{DBPath: goDB, Base: orbitEnvPublic, Trusted: trusted})
	if err != nil {
		t.Fatalf("orbit.NewApp: %v", err)
	}
	t.Cleanup(func() { _ = app.Close() })
	goServer := StartGo(t, app.Handler())

	cases := orbitCases()
	t.Logf("orbit parity: %d кейсов Compare", len(cases))
	Compare(t, pyServer, goServer, cases, map[string][]string{})

	t.Run("qr: статус и Content-Type", func(t *testing.T) { verifyOrbitQR(t, pyServer, goServer) })
	t.Run("чужой Host → 403", func(t *testing.T) { verifyOrbitHost(t, pyServer, goServer) })
	t.Run("валидация 422: только статус", func(t *testing.T) { verifyOrbitValidation(t, pyServer, goServer) })
	t.Run("якорные статусы матрицы", func(t *testing.T) { verifyOrbitAnchors(t, pyServer, goServer) })
	t.Run("dashboard после мутаций (токены/checked нормализованы)", func(t *testing.T) {
		verifyOrbitDashboard(t, pyServer, goServer)
	})
	t.Run("rotate: новый токен подписки", func(t *testing.T) { verifyOrbitRotatedSub(t, pyServer, goServer) })
}

func copyOrbitFile(t *testing.T, src, dst string) {
	t.Helper()
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("чтение %s: %v", src, err)
	}
	if err := os.WriteFile(dst, raw, 0o644); err != nil {
		t.Fatalf("запись %s: %v", dst, err)
	}
}

// seedOrbitDB создаёт БД через Python app.init() и добавляет фикстуры.
func seedOrbitDB(t *testing.T, python, orbitDir, dbPath string) {
	t.Helper()
	if len(orbitTokenAlice) != 43 || len(orbitTokenBob) != 43 {
		t.Fatalf("длины фиксированных токенов %d/%d, ожидалось 43", len(orbitTokenAlice), len(orbitTokenBob))
	}
	script := fmt.Sprintf("import sys\nsys.path.insert(0, %q)\nimport app\napp.init()\n", orbitDir)
	cmd := exec.Command(python, "-c", script)
	cmd.Dir = orbitDir
	cmd.Env = pythonOrbitEnv(dbPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("orbit init через Python: %v\n%s", err, out)
	}

	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(dbPath)+"?_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatalf("seed sqlite: %v", err)
	}
	defer db.Close()
	statements := []struct {
		query string
		args  []any
	}{
		{
			`INSERT INTO users(id,name,token,endpoint) VALUES(1,?,?,?),(2,?,?,?)`,
			[]any{"Алиса", orbitTokenAlice, orbitNodeHome1, "Борис", orbitTokenBob, "{}"},
		},
		{
			// Борис привязан к ref, но каталог не настроен: /api → «Профиль
			// недоступен», /sub → 503 (require_account).
			`INSERT INTO trusted_links(uid,ref) VALUES(2,?)`,
			[]any{"0123456789abcdef0123456789abcdef"},
		},
		{
			`INSERT INTO providers(id,name,priority,limit_gb,source,mode,nodes,checked,skipped,failed) VALUES(1,?,?,?,?,?,?,?,?,?),(2,?,?,?,?,?,?,?,?,?)`,
			[]any{
				"Домашний-пул", 1, 12.5, "", "both", orbitProvider1Nodes, 1700000000.5, 3, 0,
				"Лимит", 2, 50.5, "https://provider.invalid/feed.txt", "both", orbitProvider2Nodes, 1700000001.25, 0, 1,
			},
		},
		{
			`INSERT INTO usage(uid,pid,amount) VALUES(1,1,1.25),(2,1,3.5),(1,2,0.5)`,
			nil,
		},
		{
			`INSERT INTO service_networks(service,entries) VALUES('youtube',?)`,
			[]any{`["2001:db8::/32"]`},
		},
	}
	for _, st := range statements {
		if _, err := db.Exec(st.query, st.args...); err != nil {
			t.Fatalf("seed orbit: %v", err)
		}
	}
}

// orbitCases — матрица детерминированных запросов. Порядок важен: мутации
// зеркальны на обоих серверах, последующие GET /sub/{token} детерминированы
// (в профиль не входят токен/checked).
func orbitCases() []Case {
	xOrbit := map[string]string{"X-Orbit": "1"}
	post := func(body string) Case {
		return Case{Method: "POST", Path: "/api", Body: body, Headers: xOrbit}
	}

	var cases []Case
	add := func(c Case) { cases = append(cases, c) }

	// --- 1. Чтение, маршруты и middleware (16) ---
	add(Case{Method: "GET", Path: "/"})
	add(Case{Method: "GET", Path: "/?x=1"})
	add(Case{Method: "GET", Path: "/api"})
	add(Case{Method: "GET", Path: "/nope"})
	add(Case{Method: "POST", Path: "/nope", Body: `{}`, Headers: xOrbit})
	add(Case{Method: "PUT", Path: "/api", Headers: xOrbit})
	add(Case{Method: "DELETE", Path: "/api/qr/1", Headers: xOrbit})
	// /sub/* обходит проверку X-Orbit: POST без заголовка доходит до 405.
	add(Case{Method: "POST", Path: "/sub/" + orbitTokenAlice})
	add(Case{Method: "GET", Path: "/sub/" + orbitTokenAlice})
	add(Case{Method: "GET", Path: "/sub/" + orbitTokenBob})
	add(Case{Method: "GET", Path: "/sub/unknown-token-000000000000000000000000"})
	add(Case{Method: "GET", Path: "/sub/"})
	add(Case{Method: "GET", Path: "/sub/" + orbitTokenAlice + "/extra"})
	add(Case{Method: "GET", Path: "/api/qr/999"})
	add(Case{Method: "GET", Path: "/api/qr/0"})
	// POST /api без X-Orbit → 403 (пустое тело).
	add(Case{Method: "POST", Path: "/api", Body: mustJSON(map[string]any{"action": "rules", "services": []string{}, "domains": []string{}})})

	// --- 2. user: создание/обновление (9) ---
	add(post(mustJSON(map[string]any{"action": "user", "name": "Гость", "data": orbitGuestLink})))
	add(post(mustJSON(map[string]any{"action": "user", "name": "Гость", "data": orbitGuestLink})))
	add(post(mustJSON(map[string]any{"action": "user", "name": "Без данных"})))
	add(post(mustJSON(map[string]any{"action": "user", "name": "И то и то", "trusted_ref": "0123456789abcdef0123456789abcdef", "data": orbitGuestLink})))
	add(post(mustJSON(map[string]any{"action": "user", "name": "Пусто", "data": "vless://bad"})))
	add(post(mustJSON(map[string]any{"action": "user", "uid": 1, "name": "Алиса Новая", "data": orbitAliceLink})))
	add(post(mustJSON(map[string]any{"action": "user", "uid": 999, "name": "Нет", "data": orbitAliceLink})))
	add(post(mustJSON(map[string]any{"action": "user", "uid": 2, "name": "Борис Новый", "data": orbitBobLink})))
	add(Case{Method: "GET", Path: "/sub/" + orbitTokenBob})

	// --- 3. provider: ленты из data, без сети (7) ---
	add(post(mustJSON(map[string]any{"action": "provider", "name": "Провайдер 3", "data": orbitProvider3Feed, "mode": "both", "cap": 7.5, "priority": 3})))
	add(post(mustJSON(map[string]any{"action": "provider", "name": "Домашний-пул", "data": orbitProvider3Feed, "mode": "both"})))
	add(post(mustJSON(map[string]any{"action": "provider", "name": "   ", "data": orbitProvider3Feed, "mode": "both"})))
	add(post(mustJSON(map[string]any{"action": "provider", "name": "Битая лента", "data": "aGVsbG8gd29ybGQ=", "mode": "home"})))
	add(post(mustJSON(map[string]any{"action": "provider", "name": "Авто", "data": orbitProvider4Feed, "mode": "auto"})))
	add(post(mustJSON(map[string]any{"action": "provider", "name": "  Провайдер 4  ", "data": orbitProvider4Feed, "mode": "home", "cap": "12.5", "priority": "4"})))
	add(Case{Method: "GET", Path: "/sub/" + orbitTokenAlice})

	// --- 4. edit / usage / reset (16) ---
	add(post(mustJSON(map[string]any{"action": "edit", "pid": 1, "cap": 0, "priority": 2})))
	add(post(mustJSON(map[string]any{"action": "edit", "pid": 999, "cap": 1, "priority": 1})))
	add(post(mustJSON(map[string]any{"action": "edit", "pid": 1, "cap": "15.75", "priority": "2"})))
	add(post(mustJSON(map[string]any{"action": "usage", "uid": 1, "pid": 1, "cap": 3.5})))
	add(post(mustJSON(map[string]any{"action": "usage", "uid": "1", "pid": "1", "cap": "4"})))
	add(post(mustJSON(map[string]any{"action": "usage", "pid": 1, "readings": map[string]any{"1": 1.25, "2": 2.75}})))
	add(post(mustJSON(map[string]any{"action": "usage", "pid": 1, "readings": map[string]any{}})))
	add(post(mustJSON(map[string]any{"action": "usage", "pid": 1, "readings": map[string]any{"1": -0.5}})))
	add(post(mustJSON(map[string]any{"action": "usage", "pid": 1, "readings": map[string]any{"1": 10000000.5}})))
	add(post(mustJSON(map[string]any{"action": "usage", "uid": 999, "pid": 1, "cap": 1})))
	add(post(mustJSON(map[string]any{"action": "usage", "uid": 1, "pid": 999, "cap": 1})))
	add(post(mustJSON(map[string]any{"action": "usage", "pid": 1, "readings": map[string]any{"999": 1.0}})))
	add(post(mustJSON(map[string]any{"action": "usage", "pid": 1, "readings": nil})))
	add(post(mustJSON(map[string]any{"action": "reset", "pid": 1})))
	add(post(mustJSON(map[string]any{"action": "reset", "pid": 999})))
	add(post(mustJSON(map[string]any{"action": "usage", "uid": 1, "pid": 2, "cap": 4})))

	// --- 5. rules (11) ---
	add(post(mustJSON(map[string]any{"action": "rules", "services": []string{"telegram"}, "domains": []string{}, "networks": nil, "modern": true})))
	add(post(mustJSON(map[string]any{
		"action":   "rules",
		"services": []string{"telegram", "youtube", "telegram", "discord"},
		"domains":  []string{"https://Example.org/path", "*.example.net;192.0.2.0/24\n2001:db8::1", "пример.рф"},
		"bogus":    123,
	})))
	add(post(mustJSON(map[string]any{
		"action":   "rules",
		"services": []string{"telegram", "youtube"},
		"domains":  []string{"example.com"},
		"networks": map[string]any{"youtube": []string{"2001:db8::/32", "192.0.2.0/24", " 192.0.2.0/24 "}, "discord": []string{"10.0.0.0/8"}},
	})))
	add(Case{Method: "GET", Path: "/sub/" + orbitTokenAlice})
	add(post(mustJSON(map[string]any{"action": "rules", "services": []string{"bogus"}, "domains": []string{}})))
	add(post(mustJSON(map[string]any{"action": "rules", "services": []string{}, "domains": []string{}, "networks": map[string]any{"bogus": []string{"10.0.0.0/8"}}})))
	add(post(mustJSON(map[string]any{"action": "rules", "services": []string{}, "domains": []string{"bad host"}})))
	add(post(mustJSON(map[string]any{"action": "rules", "services": []string{}, "domains": []string{"192.0.2.1/24"}})))
	add(post(mustJSON(map[string]any{"action": "rules", "services": []string{}, "domains": []string{"geoip:google"}})))
	add(post(mustJSON(map[string]any{"action": "rules", "services": []string{}, "domains": []string{}, "networks": map[string]any{"youtube": []string{"example.org"}}})))
	add(post(mustJSON(map[string]any{"action": "rules", "services": []string{}, "domains": []string{"https://user:pass@example.org"}})))

	// --- 6. rotate / remove / refresh / финал (13) ---
	add(post(mustJSON(map[string]any{"action": "rotate", "uid": 1})))
	add(Case{Method: "GET", Path: "/sub/" + orbitTokenAlice}) // старый токен после rotate → 404
	add(post(mustJSON(map[string]any{"action": "rotate", "uid": 999})))
	add(post(mustJSON(map[string]any{"action": "remove-user", "uid": 3})))
	add(post(mustJSON(map[string]any{"action": "remove-user", "uid": 999})))
	add(post(mustJSON(map[string]any{"action": "remove-provider", "pid": 3})))
	add(post(mustJSON(map[string]any{"action": "remove-provider", "pid": 999})))
	add(post(mustJSON(map[string]any{"action": "remove-provider", "pid": 4})))
	add(post(mustJSON(map[string]any{"action": "edit", "pid": 1, "cap": 0, "priority": 2})))
	add(post(mustJSON(map[string]any{"action": "refresh", "pid": 1})))
	add(post(mustJSON(map[string]any{"action": "refresh", "pid": 999})))
	add(post(mustJSON(map[string]any{"action": "refresh-trusted"})))
	add(Case{Method: "GET", Path: "/sub/" + orbitTokenBob})

	return cases
}

// --------------------------------------------------------------------------
// Вспомогательный HTTP-клиент для подтестов с нормализацией

type orbitHTTP struct {
	client *http.Client
}

func newOrbitHTTP() *orbitHTTP {
	return &orbitHTTP{client: &http.Client{
		Transport:     &http.Transport{Proxy: nil, DisableCompression: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       30 * time.Second,
	}}
}

type orbitResult struct {
	status int
	header http.Header
	body   []byte
}

// request шлёт запрос; host (если не пуст) подменяет Host через req.Host —
// заголовок Host в Headers net/http игнорирует.
func (c *orbitHTTP) request(t *testing.T, baseURL, method, path, host, body string, headers map[string]string) orbitResult {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, strings.TrimRight(baseURL, "/")+path, reader)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	if host != "" {
		req.Host = host
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s (%s): %v", method, path, baseURL, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("%s %s: чтение тела: %v", method, path, err)
	}
	return orbitResult{status: resp.StatusCode, header: resp.Header.Clone(), body: raw}
}

// verifyOrbitQR: байты SVG различаются (SvgPathImage vs go-qrcode, T23) —
// сверяются только статус, Content-Type, security-заголовки и <svg.
func verifyOrbitQR(t *testing.T, py, goSrv *Server) {
	t.Helper()
	client := newOrbitHTTP()
	security := map[string]string{"Cache-Control": "no-store", "Referrer-Policy": "no-referrer", "X-Frame-Options": "DENY"}
	for _, uid := range []string{"1", "2"} {
		t.Run("uid "+uid, func(t *testing.T) {
			ra := client.request(t, py.BaseURL, http.MethodGet, "/api/qr/"+uid, "", "", nil)
			rb := client.request(t, goSrv.BaseURL, http.MethodGet, "/api/qr/"+uid, "", "", nil)
			if ra.status != http.StatusOK || rb.status != http.StatusOK {
				t.Fatalf("статус: python=%d go=%d (python=%q go=%q)", ra.status, rb.status, snippet(ra.body), snippet(rb.body))
			}
			if ct := ra.header.Get("Content-Type"); ct != "image/svg+xml" {
				t.Errorf("python Content-Type=%q", ct)
			}
			if ct := rb.header.Get("Content-Type"); ct != "image/svg+xml" {
				t.Errorf("go Content-Type=%q", ct)
			}
			for name, res := range map[string]orbitResult{"python": ra, "go": rb} {
				if !bytes.Contains(res.body, []byte("<svg")) {
					t.Errorf("%s: тело не SVG: %q", name, snippet(res.body))
				}
				for key, want := range security {
					if got := res.header.Get(key); got != want {
						t.Errorf("%s %s=%q, ожидалось %q", name, key, got, want)
					}
				}
				if cl := res.header.Get("Content-Length"); cl != "" && cl != strconv.Itoa(len(res.body)) {
					t.Errorf("%s Content-Length=%q при теле %d байт", name, cl, len(res.body))
				}
			}
			t.Logf("QR uid=%s: python %d Б, go %d Б (байты различаются)", uid, len(ra.body), len(rb.body))
		})
	}
}

// verifyOrbitHost: чужой Host → 403 (кроме /sub/*), разрешённые Host → 200.
func verifyOrbitHost(t *testing.T, py, goSrv *Server) {
	t.Helper()
	client := newOrbitHTTP()
	cases := []struct {
		name, host, path string
		want             int
	}{
		{"чужой Host", "evil.example", "/api", http.StatusForbidden},
		{"чужой Host с портом", "evil.example:8765", "/api", http.StatusForbidden},
		{"172.30.0.2 не в списке Host", "172.30.0.2", "/api", http.StatusForbidden},
		{"localhost", "localhost:8765", "/api", http.StatusOK},
		{"LOCALHOST в верхнем регистре", "LOCALHOST:8765", "/api", http.StatusOK},
		{"127.0.0.1", "127.0.0.1:1", "/api", http.StatusOK},
		{"testserver", "testserver", "/api", http.StatusOK},
		{"172.30.0.1", "172.30.0.1:8765", "/api", http.StatusOK},
		{"чужой Host на /sub", "evil.example", "/sub/" + orbitTokenBob, http.StatusOK},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ra := client.request(t, py.BaseURL, http.MethodGet, c.path, c.host, "", nil)
			rb := client.request(t, goSrv.BaseURL, http.MethodGet, c.path, c.host, "", nil)
			if ra.status != c.want || rb.status != c.want {
				t.Fatalf("статус: python=%d go=%d, ожидалось %d (python=%q go=%q)",
					ra.status, rb.status, c.want, snippet(ra.body), snippet(rb.body))
			}
			if c.want == http.StatusForbidden {
				if len(ra.body) != 0 || len(rb.body) != 0 {
					t.Errorf("тело 403 должно быть пустым: python=%q go=%q", ra.body, rb.body)
				}
				for name, res := range map[string]orbitResult{"python": ra, "go": rb} {
					if got := res.header.Get("Cache-Control"); got != "" {
						t.Errorf("%s: ранний 403 получил Cache-Control=%q", name, got)
					}
				}
				return
			}
			if c.path == "/sub/"+orbitTokenBob {
				va, errA := decodeBodyJSON(ra.body)
				vb, errB := decodeBodyJSON(rb.body)
				if errA != nil || errB != nil {
					t.Fatalf("JSON /sub: python=%v go=%v", errA, errB)
				}
				if diff := jsonDiff(va, vb, "$", nil, true); diff != "" {
					t.Errorf("тело /sub с чужим Host различается: %s", diff)
				}
			}
		})
	}
}

// verifyOrbitValidation: 422 FastAPI (detail — список) vs Go (detail — строка,
// §5.3) — сверяется только статус 422.
func verifyOrbitValidation(t *testing.T, py, goSrv *Server) {
	t.Helper()
	client := newOrbitHTTP()
	xOrbit := map[string]string{"X-Orbit": "1", "Content-Type": "application/json"}
	longName := strings.Repeat("я", 61)
	longRef := strings.Repeat("a", 33)
	cases := []struct {
		name, method, path, body string
	}{
		{"неизвестный action", http.MethodPost, "/api", `{"action":"bogus"}`},
		{"пустой объект", http.MethodPost, "/api", `{}`},
		{"не объект", http.MethodPost, "/api", `[]`},
		{"не JSON", http.MethodPost, "/api", `{`},
		{"mode вне Literal", http.MethodPost, "/api", `{"action":"provider","name":"X","mode":"bogus"}`},
		{"cap отрицательный", http.MethodPost, "/api", `{"action":"edit","pid":1,"cap":-1,"priority":1}`},
		{"cap больше 1e7", http.MethodPost, "/api", `{"action":"edit","pid":1,"cap":10000001,"priority":1}`},
		{"priority 0", http.MethodPost, "/api", `{"action":"edit","pid":1,"cap":1,"priority":0}`},
		{"priority 1000", http.MethodPost, "/api", `{"action":"edit","pid":1,"cap":1,"priority":1000}`},
		{"name 61 руна", http.MethodPost, "/api", mustJSON(map[string]any{"action": "user", "name": longName, "data": orbitGuestLink})},
		{"trusted_ref 33", http.MethodPost, "/api", mustJSON(map[string]any{"action": "user", "name": "X", "trusted_ref": longRef})},
		{"readings ключ не int", http.MethodPost, "/api", `{"action":"usage","pid":1,"readings":{"abc":1}}`},
		{"uid дробный", http.MethodPost, "/api", `{"action":"rotate","uid":1.5}`},
		{"uid строка дробная", http.MethodPost, "/api", `{"action":"rotate","uid":"1.5"}`},
		{"qr uid не число", http.MethodGet, "/api/qr/abc", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			headers := xOrbit
			if c.method == http.MethodGet {
				headers = nil
			}
			ra := client.request(t, py.BaseURL, c.method, c.path, "", c.body, headers)
			rb := client.request(t, goSrv.BaseURL, c.method, c.path, "", c.body, headers)
			if ra.status != http.StatusUnprocessableEntity || rb.status != http.StatusUnprocessableEntity {
				t.Errorf("статус: python=%d go=%d, ожидалось 422 (python=%q go=%q)",
					ra.status, rb.status, snippet(ra.body), snippet(rb.body))
			}
		})
	}
}

// verifyOrbitAnchors — явные ожидания статуса/detail на ключевых маршрутах
// (защита от «одинаково неверных» ответов обоих серверов): позитивные якоря
// 200/4xx/405/503 после завершения матрицы. Запросы не меняют состояние
// (edit pid 1 идемпотентен финальному состоянию).
func verifyOrbitAnchors(t *testing.T, py, goSrv *Server) {
	t.Helper()
	client := newOrbitHTTP()
	xOrbit := map[string]string{"X-Orbit": "1", "Content-Type": "application/json"}
	// Токен Алисы (id=1) после rotate — у каждого сервера свой.
	tokenOf := func(s *Server, label string) string {
		value, _ := orbitFetchDashboard(t, client, s, label)
		users := orbitList(t, orbitMap(t, value, label)["users"], label+" users")
		for _, item := range users {
			user := orbitMap(t, item, label+" user")
			if orbitNumIs(user["id"], "1") {
				link, _ := user["link"].(string)
				m := orbitLinkRe.FindStringSubmatch(link)
				if m == nil {
					t.Fatalf("%s: ссылка пользователя 1 %q не подходит под %s/sub/<43>", label, link, orbitBase)
				}
				return m[1]
			}
		}
		t.Fatalf("%s: пользователь id=1 не найден в /api", label)
		return ""
	}
	cases := []struct {
		name, method, path, host, body string
		headers                        map[string]string
		wantStatus                     int
		wantDetail                     string
		ownToken                       bool
	}{
		{"GET / → 200", "GET", "/", "", "", nil, http.StatusOK, "", false},
		{"GET /api → 200", "GET", "/api", "", "", nil, http.StatusOK, "", false},
		{"GET /sub/<токен> → 200", "GET", "/sub/", "", "", nil, http.StatusOK, "", true},
		{"GET /sub/unknown → 404", "GET", "/sub/unknown-token-000000000000000000000000", "", "", nil, http.StatusNotFound, "Not Found", false},
		{"POST /sub/<токен> → 405", "POST", "/sub/", "", "", nil, http.StatusMethodNotAllowed, "Method Not Allowed", true},
		{"POST /api без X-Orbit → 403", "POST", "/api", "", `{"action":"rules"}`, nil, http.StatusForbidden, "", false},
		{"POST /api bogus action → 422", "POST", "/api", "", `{"action":"bogus"}`, xOrbit, http.StatusUnprocessableEntity, "", false},
		{"POST /api edit pid 999 → 404", "POST", "/api", "", `{"action":"edit","pid":999,"cap":1,"priority":1}`, xOrbit, http.StatusNotFound, "Провайдер не найден", false},
		{"POST /api edit pid 1 → 200", "POST", "/api", "", `{"action":"edit","pid":1,"cap":0,"priority":2}`, xOrbit, http.StatusOK, "", false},
		{"POST /api rotate uid 999 → 404", "POST", "/api", "", `{"action":"rotate","uid":999}`, xOrbit, http.StatusNotFound, "Пользователь не найден", false},
		{"POST /api rules bogus → 400", "POST", "/api", "", `{"action":"rules","services":["bogus"],"domains":[]}`, xOrbit, http.StatusBadRequest, "Неизвестный сервис", false},
		{"POST /api refresh pid 999 → 400", "POST", "/api", "", `{"action":"refresh","pid":999}`, xOrbit, http.StatusBadRequest, "Источник недоступен. Сохранена предыдущая версия.", false},
		{"POST /api refresh-trusted → 503", "POST", "/api", "", `{"action":"refresh-trusted"}`, xOrbit, http.StatusServiceUnavailable, "Не удалось обновить каталог VPN. Проверьте источник или повторите позже.", false},
		{"GET /api чужой Host → 403", "GET", "/api", "evil.example", "", nil, http.StatusForbidden, "", false},
	}
	// Токен Алисы после rotate у каждого сервера свой.
	tokens := map[string]string{"python": tokenOf(py, "python"), "go": tokenOf(goSrv, "go")}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for name, s := range map[string]*Server{"python": py, "go": goSrv} {
				path := c.path
				if c.ownToken {
					path += tokens[name]
				}
				res := client.request(t, s.BaseURL, c.method, path, c.host, c.body, c.headers)
				if res.status != c.wantStatus {
					t.Errorf("%s: статус %d, ожидалось %d: %s", name, res.status, c.wantStatus, snippet(res.body))
					continue
				}
				if c.wantDetail != "" {
					if detail := orbitDetail(t, res.body); detail != c.wantDetail {
						t.Errorf("%s: detail=%q, ожидалось %q", name, detail, c.wantDetail)
					}
				}
				if c.method == http.MethodPost && c.wantStatus == http.StatusOK {
					value, err := decodeBodyJSON(res.body)
					if err != nil {
						t.Errorf("%s: JSON: %v (%q)", name, err, snippet(res.body))
						continue
					}
					if object, ok := value.(map[string]any); !ok || object["ok"] != true {
						t.Errorf("%s: тело=%q, ожидалось {\"ok\":true}", name, snippet(res.body))
					}
				}
			}
		})
	}
}

// --------------------------------------------------------------------------
// Нормализованная сверка /api

var orbitLinkRe = regexp.MustCompile(`^` + regexp.QuoteMeta(orbitBase) + `/sub/([A-Za-z0-9_-]{43})$`)

func orbitFetchDashboard(t *testing.T, client *orbitHTTP, s *Server, label string) (any, []byte) {
	t.Helper()
	res := client.request(t, s.BaseURL, http.MethodGet, "/api", "", "", nil)
	if res.status != http.StatusOK {
		t.Fatalf("%s: GET /api = %d: %s", label, res.status, snippet(res.body))
	}
	value, err := decodeBodyJSON(res.body)
	if err != nil {
		t.Fatalf("%s: /api JSON: %v", label, err)
	}
	return value, res.body
}

// orbitNormalizeDashboard заменяет случайные значения на маркеры:
// users[*].link → BASE/sub/<token43> (проверяя форму 43-символьного токена) и
// providers[*].checked → "<checked-float>" (проверяя, что это float).
func orbitNormalizeDashboard(t *testing.T, value any, label string) any {
	t.Helper()
	object, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("%s: /api не объект", label)
	}
	if base, _ := object["base"].(string); base != orbitBase {
		t.Errorf("%s: base=%q, ожидалось %q (ORBIT_PUBLIC со слешем срезан)", label, base, orbitBase)
	}
	users, ok := object["users"].([]any)
	if !ok {
		t.Fatalf("%s: users не список", label)
	}
	for i, item := range users {
		user, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("%s: users[%d] не объект", label, i)
		}
		link, _ := user["link"].(string)
		if !orbitLinkRe.MatchString(link) {
			t.Errorf("%s: users[%d].link=%q, ожидалась ссылка %s/sub/<43 символа>", label, i, link, orbitBase)
			continue
		}
		user["link"] = orbitBase + "/sub/<token43>"
	}
	providers, ok := object["providers"].([]any)
	if !ok {
		t.Fatalf("%s: providers не список", label)
	}
	for i, item := range providers {
		provider, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("%s: providers[%d] не объект", label, i)
		}
		checked, has := provider["checked"]
		if !has || checked == nil {
			continue
		}
		number, ok := checked.(json.Number)
		if !ok || !strings.ContainsAny(number.String(), ".eE") {
			t.Errorf("%s: providers[%d].checked=%v, ожидался float (time.time в Python)", label, i, checked)
			continue
		}
		provider["checked"] = "<checked-float>"
	}
	return object
}

func verifyOrbitDashboard(t *testing.T, py, goSrv *Server) {
	t.Helper()
	client := newOrbitHTTP()
	va, rawA := orbitFetchDashboard(t, client, py, "python")
	vb, rawB := orbitFetchDashboard(t, client, goSrv, "go")
	na := orbitNormalizeDashboard(t, va, "python")
	nb := orbitNormalizeDashboard(t, vb, "go")
	if diff := jsonDiff(na, nb, "$", nil, true); diff != "" {
		t.Errorf("GET /api (нормализованный) различается: %s\npython=%s\ngo=%s", diff, snippet(rawA), snippet(rawB))
	}
	// Явные проверки финального состояния — защита от одинаково неверных no-op.
	assertFinalOrbitDashboard(t, nb.(map[string]any), "go")
	assertFinalOrbitDashboard(t, na.(map[string]any), "python")

	// pyFloat: Python json.dumps отдаёт целые REAL-значения с ".0" ("cap": 0.0,
	// usage "2": 4.0); Go должен писать так же, а не 0/4.
	floatCap := regexp.MustCompile(`"cap":\s*0\.0([,}])`)
	floatUsage := regexp.MustCompile(`"2":\s*4\.0([,}])`)
	for name, raw := range map[string][]byte{"python": rawA, "go": rawB} {
		if !floatCap.Match(raw) {
			t.Errorf("%s: в /api нет \"cap\": 0.0: %s", name, snippet(raw))
		}
		if !floatUsage.Match(raw) {
			t.Errorf("%s: в /api нет \"2\": 4.0: %s", name, snippet(raw))
		}
	}
}

func orbitMap(t *testing.T, v any, what string) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("%s: %T (%v), ожидался объект", what, v, v)
	}
	return m
}

func orbitList(t *testing.T, v any, what string) []any {
	t.Helper()
	l, ok := v.([]any)
	if !ok {
		t.Fatalf("%s: %T (%v), ожидался список", what, v, v)
	}
	return l
}

func orbitNumIs(v any, want string) bool {
	n, ok := v.(json.Number)
	return ok && n.String() == want
}

func orbitSameJSON(a, b any) bool {
	return mustJSON(a) == mustJSON(b)
}

func assertFinalOrbitDashboard(t *testing.T, object map[string]any, label string) {
	t.Helper()

	// users: Алиса Новая (id 1, токен после rotate) и Борис Новый (id 2);
	// оба отвязаны от каталога после action=user с ручным VLESS.
	users := orbitList(t, object["users"], label+" users")
	if len(users) != 2 {
		t.Fatalf("%s: users=%d, ожидалось 2", label, len(users))
	}
	wantUsers := []struct{ name, host string }{
		{"Алиса Новая", "alice-home.example.org"},
		{"Борис Новый", "relay.example.org"},
	}
	for i, want := range wantUsers {
		user := orbitMap(t, users[i], fmt.Sprintf("%s users[%d]", label, i))
		if user["name"] != want.name {
			t.Errorf("%s: users[%d].name=%v, ожидалось %q", label, i, user["name"], want.name)
		}
		if user["host"] != want.host {
			t.Errorf("%s: users[%d].host=%v, ожидалось %q", label, i, user["host"], want.host)
		}
		if user["trusted_ref"] != nil || user["trusted_name"] != nil {
			t.Errorf("%s: users[%d] остался привязан: ref=%v name=%v", label, i, user["trusted_ref"], user["trusted_name"])
		}
		if !orbitNumIs(user["id"], strconv.Itoa(i+1)) {
			t.Errorf("%s: users[%d].id=%v", label, i, user["id"])
		}
	}
	wantUsageAlice := map[string]any{"1": json.Number("0"), "2": json.Number("4.0")}
	wantUsageBob := map[string]any{"1": json.Number("0"), "2": json.Number("0")}
	if got := orbitMap(t, users[0], label+" user1")["usage"]; !orbitSameJSON(got, wantUsageAlice) {
		t.Errorf("%s: usage Алисы=%s, ожидалось %s", label, mustJSON(got), mustJSON(wantUsageAlice))
	}
	if got := orbitMap(t, users[1], label+" user2")["usage"]; !orbitSameJSON(got, wantUsageBob) {
		t.Errorf("%s: usage Бориса=%s, ожидалось %s", label, mustJSON(got), mustJSON(wantUsageBob))
	}

	// providers: после удалений остались 1 («Домашний-пул», cap 0.0) и 2
	// («Лимит», cap 50.5, auto=true, failed=1).
	providers := orbitList(t, object["providers"], label+" providers")
	if len(providers) != 2 {
		t.Fatalf("%s: providers=%d, ожидалось 2", label, len(providers))
	}
	p1 := orbitMap(t, providers[0], label+" providers[0]")
	p2 := orbitMap(t, providers[1], label+" providers[1]")
	if p1["name"] != "Домашний-пул" || p2["name"] != "Лимит" {
		t.Errorf("%s: providers=%v, %v (ожидались Домашний-пул, Лимит)", label, p1["name"], p2["name"])
	}
	if !orbitNumIs(p1["priority"], "2") || !orbitNumIs(p2["priority"], "2") {
		t.Errorf("%s: priority=%v, %v", label, p1["priority"], p2["priority"])
	}
	if !orbitNumIs(p1["cap"], "0.0") {
		t.Errorf("%s: cap провайдера 1 = %v, ожидалось 0.0 (float, как в Python)", label, p1["cap"])
	}
	if !orbitNumIs(p2["cap"], "50.5") {
		t.Errorf("%s: cap провайдера 2 = %v, ожидалось 50.5", label, p2["cap"])
	}
	if p1["auto"] != false || p2["auto"] != true {
		t.Errorf("%s: auto=%v, %v", label, p1["auto"], p2["auto"])
	}
	if !orbitNumIs(p1["failed"], "0") || !orbitNumIs(p2["failed"], "1") {
		t.Errorf("%s: failed=%v, %v", label, p1["failed"], p2["failed"])
	}
	if !orbitNumIs(p1["skipped"], "3") || !orbitNumIs(p2["skipped"], "0") {
		t.Errorf("%s: skipped=%v, %v", label, p1["skipped"], p2["skipped"])
	}
	if !orbitSameJSON(p1["counts"], map[string]any{"home": json.Number("2"), "lte": json.Number("1")}) {
		t.Errorf("%s: counts provider1=%s", label, mustJSON(p1["counts"]))
	}
	if !orbitSameJSON(p2["counts"], map[string]any{"home": json.Number("1"), "lte": json.Number("1")}) {
		t.Errorf("%s: counts provider2=%s", label, mustJSON(p2["counts"]))
	}
	if checked, _ := p1["checked"].(string); checked != "<checked-float>" {
		t.Errorf("%s: checked provider1 не нормализован: %v", label, p1["checked"])
	}

	// rules после последнего успешного вызова: services ["telegram","youtube"],
	// domains ["example.com"], networks youtube/discord; modern=true.
	if got := mustJSON(object["enabled"]); got != `["telegram","youtube"]` {
		t.Errorf("%s: enabled=%s", label, got)
	}
	if got := mustJSON(object["domains"]); got != `["example.com"]` {
		t.Errorf("%s: domains=%s", label, got)
	}
	wantNetworks := map[string]any{
		"youtube": []any{"2001:db8::/32", "192.0.2.0/24"},
		"discord": []any{"10.0.0.0/8"},
	}
	if !orbitSameJSON(object["networks"], wantNetworks) {
		t.Errorf("%s: networks=%s", label, mustJSON(object["networks"]))
	}
	if got := mustJSON(object["modern"]); got != "true" {
		t.Errorf("%s: modern=%s", label, got)
	}

	// targets: geosite по enabled + domain; ips = CIDR telegram + сети youtube.
	wantSites := []any{"geosite:telegram", "geosite:youtube", "domain:example.com"}
	wantIPs := make([]any, 0, len(orbit.ServiceCIDRs["telegram"])+2)
	for _, cidr := range orbit.ServiceCIDRs["telegram"] {
		wantIPs = append(wantIPs, cidr)
	}
	wantIPs = append(wantIPs, "2001:db8::/32", "192.0.2.0/24")
	targets := orbitMap(t, object["targets"], label+" targets")
	if !orbitSameJSON(targets["sites"], wantSites) {
		t.Errorf("%s: targets.sites=%s", label, mustJSON(targets["sites"]))
	}
	if !orbitSameJSON(targets["ips"], wantIPs) {
		t.Errorf("%s: targets.ips=%s", label, mustJSON(targets["ips"]))
	}

	// Каталог не настроен: trusted пуст.
	trusted := orbitMap(t, object["trusted"], label+" trusted")
	if trusted["configured"] != false || trusted["available"] != false || trusted["failed"] != false {
		t.Errorf("%s: trusted=%s", label, mustJSON(trusted))
	}
	if trusted["issued"] != nil || trusted["checked"] != nil {
		t.Errorf("%s: trusted issued/checked=%v/%v, ожидались null", label, trusted["issued"], trusted["checked"])
	}
	if accounts := orbitList(t, trusted["accounts"], label+" trusted.accounts"); len(accounts) != 0 {
		t.Errorf("%s: trusted.accounts=%s, ожидался пустой список", label, mustJSON(accounts))
	}
}

// verifyOrbitRotatedSub: токены после rotate случайны и различаются у Python
// и Go — каждый сервер проверяется по своему новому токену из /api; старый
// токен → 404; содержимое профилей по новому токену совпадает.
func verifyOrbitRotatedSub(t *testing.T, py, goSrv *Server) {
	t.Helper()
	client := newOrbitHTTP()
	tokenOfAlice := func(s *Server, label string) string {
		value, _ := orbitFetchDashboard(t, client, s, label)
		users := orbitList(t, orbitMap(t, value, label)["users"], label+" users")
		for _, item := range users {
			user := orbitMap(t, item, label+" user")
			if orbitNumIs(user["id"], "1") {
				link, _ := user["link"].(string)
				m := orbitLinkRe.FindStringSubmatch(link)
				if m == nil {
					t.Fatalf("%s: ссылка пользователя 1 %q не подходит под %s/sub/<43>", label, link, orbitBase)
				}
				return m[1]
			}
		}
		t.Fatalf("%s: пользователь id=1 не найден в /api", label)
		return ""
	}
	tokPy := tokenOfAlice(py, "python")
	tokGo := tokenOfAlice(goSrv, "go")
	for label, tok := range map[string]string{"python": tokPy, "go": tokGo} {
		if tok == orbitTokenAlice {
			t.Errorf("%s: токен после rotate не изменился", label)
		}
		if len(tok) != 43 {
			t.Errorf("%s: длина токена после rotate = %d, ожидалось 43", label, len(tok))
		}
	}

	for label, s := range map[string]*Server{"python": py, "go": goSrv} {
		res := client.request(t, s.BaseURL, http.MethodGet, "/sub/"+orbitTokenAlice, "", "", nil)
		if res.status != http.StatusNotFound {
			t.Errorf("%s: GET /sub/<старый токен> = %d, ожидалось 404: %s", label, res.status, snippet(res.body))
		}
		if detail := orbitDetail(t, res.body); detail != "Not Found" {
			t.Errorf("%s: detail старого токена = %q", label, detail)
		}
	}

	// Новый токен: у каждого сервера свой; профили должны совпадать.
	pa := client.request(t, py.BaseURL, http.MethodGet, "/sub/"+tokPy, "", "", nil)
	pb := client.request(t, goSrv.BaseURL, http.MethodGet, "/sub/"+tokGo, "", "", nil)
	if pa.status != http.StatusOK || pb.status != http.StatusOK {
		t.Fatalf("новый токен: python=%d go=%d (%q / %q)", pa.status, pb.status, snippet(pa.body), snippet(pb.body))
	}
	security := map[string]string{
		"Cache-Control":           "no-store",
		"Referrer-Policy":         "no-referrer",
		"X-Frame-Options":         "DENY",
		"Profile-Title":           "Orbit",
		"Profile-Update-Interval": "1",
		"Content-Type":            "application/json",
	}
	for name, res := range map[string]orbitResult{"python": pa, "go": pb} {
		for key, want := range security {
			if got := res.header.Get(key); got != want {
				t.Errorf("%s %s=%q, ожидалось %q", name, key, got, want)
			}
		}
	}
	va, errA := decodeBodyJSON(pa.body)
	vb, errB := decodeBodyJSON(pb.body)
	if errA != nil || errB != nil {
		t.Fatalf("/sub JSON: python=%v go=%v", errA, errB)
	}
	if diff := jsonDiff(va, vb, "$", nil, true); diff != "" {
		t.Errorf("профили по новому токену различаются: %s", diff)
	}
	if profiles, ok := vb.([]any); !ok || len(profiles) != 2 {
		t.Errorf("профилей go=%d, ожидалось 2", len(orbitList(t, vb, "go profiles")))
	}
}

func orbitDetail(t *testing.T, body []byte) string {
	t.Helper()
	value, err := decodeBodyJSON(body)
	if err != nil {
		t.Fatalf("JSON: %v (%q)", err, snippet(body))
	}
	object, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("не объект: %q", snippet(body))
	}
	detail, _ := object["detail"].(string)
	return detail
}
