package parity

// Дифференциальная сверка home-catalog: Go (cmd/home-catalog + internal/catalog)
// против Python-эталона (lab-bridge/catalog.py через parity/catalog_py.py).
//
// Оба сервиса socket-activated: запускаются как
//   sh -c 'LISTEN_PID=$$ LISTEN_FDS=1 exec <python catalog_py.py | catalog>'
// с сокетом на fd 3 (ExtraFiles=[listenerFile]), unix-сокеты в t.TempDir().
// У каждого сервера свой fake-HOME (catalog-job.json / catalog-domains.json)
// и свой каталог состояния шимов CATALOG_SHIM_STATE.
//
// Внешние команды подменены shell-шимами (self-host, ss, docker), которые
// читают выходы из CATALOG_SHIM_STATE:
//   - Python: catalog_py.py подменяет c.CLI по CATALOG_CLI, а жёсткие
//     /usr/bin/ss и /usr/bin/docker — через monkeypatch c.invoke (CATALOG_SS,
//     CATALOG_DOCKER) — catalog.py не меняется;
//   - Go: бинарь собирается с
//     -ldflags "-X ...internal/catalog.selfHostCLI=<шим>
//               -X ...internal/catalog.ssCLI=<шим>
//               -X ...internal/catalog.dockerCLI=<шим>"
//     (в проде значения остаются /opt/home-catalog/self-host, /usr/bin/ss,
//     /usr/bin/docker).
// Шим self-host install ждёт файл install.go (гейт): пока он закрыт,
// /install-задание детерминированно в состоянии running, затем шим подменяет
// status/ss/docker на «установленные» варианты и завершает установку.
//
// Последовательность запросов: /catalog (снимок), /job (включая
// прерванное running-задание в файле), отказы шимов, невалидные /plan,
// валидный /plan → pending в снимке → /plan без port сбрасывает план →
// /install со старым revision → 409 (регрессия clearPlansLocked найдена
// сверкой), смена warnings doctor, занятый порт, невалидные /install,
// валидный /install (running → done), /domain (draft/active/ошибки/устаревшая
// привязка), /job, финальный /catalog. Дополнительно семантически
// сравниваются файлы состояния и журналы вызовов self-host шима.
//
// Нормализация: случайный revision плана и поле time задания заменяются на 0
// (вид числа int сохраняется), затем JSON сравнивается семантически
// (harness: decodeBodyJSON/jsonDiff); статусы, Content-Type и Content-Length
// проверяются явно. На ключевых кейсах — положительные якоря (ожидаемые
// статусы/поля Go-ответа), чтобы молчаливая регрессия не прошла.
//
// Принятые отклонения (не ошибки Go): компактный UTF-8 JSON Go vs пробелы и
// ensure_ascii Python (файлы состояния сравниваются семантически); ответ 501
// на не-POST — простой текст Go vs HTML Python (сравниваются статус и
// Content-Type, тело документированно различается); ldflag-швы selfHostCLI/
// ssCLI/dockerCLI; имена приложений без экзотического регистра (casefold vs
// ToLower).

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// ===== Шимы внешних команд =====

const catalogSelfHostShim = `#!/bin/sh
state="${CATALOG_SHIM_STATE:?CATALOG_SHIM_STATE не задан}"
printf '%s\n' "$*" >> "$state/selfhost.calls"
if [ -f "$state/$1.exit" ]; then code=$(cat "$state/$1.exit"); else code=0; fi
case "$1" in
  apps)
    cat "$state/apps.json"
    exit "$code"
    ;;
  status)
    if [ -f "$state/status.json" ]; then cat "$state/status.json"; fi
    if [ -f "$state/status.stderr" ]; then cat "$state/status.stderr" >&2; fi
    exit "$code"
    ;;
  doctor)
    cat "$state/doctor.events"
    exit "$code"
    ;;
  install)
    while [ ! -e "$state/install.go" ]; do sleep 0.05; done
    if [ -f "$state/install.exit" ]; then code=$(cat "$state/install.exit"); fi
    [ -f "$state/status.installed.json" ] && cp "$state/status.installed.json" "$state/status.json"
    [ -f "$state/ss.installed.out" ] && cp "$state/ss.installed.out" "$state/ss.out"
    [ -f "$state/docker.installed.out" ] && cp "$state/docker.installed.out" "$state/docker.out"
    exit "$code"
    ;;
  *)
    echo "self-host shim: unsupported: $*" >&2
    exit 1
    ;;
esac
`

const catalogSSShim = `#!/bin/sh
state="${CATALOG_SHIM_STATE:?CATALOG_SHIM_STATE не задан}"
if [ -f "$state/ss.exit" ]; then exit "$(cat "$state/ss.exit")"; fi
cat "$state/ss.out"
`

const catalogDockerShim = `#!/bin/sh
state="${CATALOG_SHIM_STATE:?CATALOG_SHIM_STATE не задан}"
if [ -f "$state/docker.exit" ]; then exit "$(cat "$state/docker.exit")"; fi
cat "$state/docker.out"
`

// ===== Фикстуры (по мотивам lab-bridge/test_catalog.py) =====

const (
	catalogUnavailableDetail = "Проверьте доступность Docker и self-host."
	catalogRepeatDetail      = "Повторите проверку перед установкой."
	catalogChangedDetail     = "Условия изменились. Повторите проверку."
	catalogPortBusyDetail    = "Порт не опубликован или изменился. Обновите доску."
	catalogUnknownDetail     = "Неизвестный запрос."
	catalogSizeDetail        = "Неверный размер запроса."
	catalogBusyInstallDetail = "Дождитесь завершения текущей установки."
	catalogNoAppDetail       = "Приложение не найдено."
	catalogDuplicateDetail   = "Имя уже используется другим приложением."
	catalogLabelDetail       = "Введите поддомен или полное имя в зоне kesha6.netcraze.pro"
	catalogNeedsSetupDetail  = "Для приложения нужна отдельная настройка."
	catalogBadPortDetail     = "Укажите порт от 1024 до 65535."
	catalogAlreadyDetail     = "Приложение уже есть на сервере."
	catalogDoctorFailDetail  = "self-host doctor не подтвердил готовность сервера."

	catalogJobRunningMessage = "Загрузка образов и настройка контейнеров…"
	catalogJobDoneMessage    = "Контейнер запущен. Проверьте приложение при первом входе."
	catalogJobRestartMessage = "Служба перезапустилась. Проверьте состояние приложения."
)

const catalogAppsJSON = `{"apps": [
 {"id": "ntfy", "name": "ntfy", "category": "Test", "port": 2586, "inputs": []},
 {"id": "immich", "name": "immich", "category": "Test", "port": 2283, "inputs": []},
 {"id": "navidrome", "name": "navidrome", "category": "Test", "port": 4533, "inputs": []},
 {"id": "portainer", "name": "portainer", "category": "Test", "port": 9000, "inputs": []},
 {"id": "vaultwarden", "name": "Vaultwarden", "category": "Security", "port": 8222, "inputs": [{"name": "domain", "required": true}]},
 {"id": "miniflux", "name": "miniflux", "category": "News", "port": 8081, "inputs": [{"name": "admin", "required": false}]},
 {"id": "Bad_ID!", "name": "Bad", "category": "Test", "port": 1234, "inputs": []}
]}`

const catalogStatusEmpty = `{"apps": []}`

// catalogSSInitial: 0.0.0.0:5083 (immich из docker), 2586/9000 (busy у ntfy и
// portainer), [::]:20128 (omni), 127.0.0.1:3000 (не учитывается — чужой адрес).
const catalogSSInitial = "LISTEN 0 1 0.0.0.0:5083 0.0.0.0:*\n" +
	"LISTEN 0 1 0.0.0.0:2586 0.0.0.0:*\n" +
	"LISTEN 0 1 0.0.0.0:9000 0.0.0.0:*\n" +
	"LISTEN 0 1 [::]:20128 [::]:*\n" +
	"LISTEN 0 1 127.0.0.1:3000 0.0.0.0:*\n"

const catalogDockerInitial = "immich_server\trunning\t0.0.0.0:5083->2283/tcp, :::5083->2283/tcp\n" +
	"navidrome\trunning\t4533/tcp\n"

// catalogDockerStale — immich опубликован на 5500 вместо 5083 (устаревшая
// привязка домена: changed=true, url="", active-домен → отказ).
const catalogDockerStale = "immich_server\trunning\t0.0.0.0:5500->2283/tcp, :::5500->2283/tcp\n" +
	"navidrome\trunning\t4533/tcp\n"

const catalogEventsInitial = `{"event":"step.warn","msg":"navigating shared port check"}` + "\n" +
	`{"event":"run.end"}` + "\n"

const catalogEventsChanged = `{"event":"step.warn","msg":"something changed"}` + "\n" +
	`{"event":"step.warn","msg":"navigating shared port check"}` + "\n" +
	`{"event":"run.end"}` + "\n"

const catalogStatusInstalled = `{"apps": [{"id": "ntfy", "state": "running", "health": "healthy", "setup": "done", "port": 12586}]}`

const catalogSSInstalled = catalogSSInitial + "LISTEN 0 1 0.0.0.0:12586 0.0.0.0:*\n"

const catalogJobPreseed = `{"id": "ntfy", "state": "running", "message": "Загрузка образов и настройка контейнеров…", "time": 1700000000}`

// ===== Вспомогательные структуры и запуск серверов =====

type catalogSide struct {
	name   string
	srv    *Server
	client *http.Client
	state  string // CATALOG_SHIM_STATE
	home   string // fake HOME
}

func (s *catalogSide) post(t *testing.T, path, body string) response {
	t.Helper()
	return doCase(t, s.client, s.srv, Case{Method: http.MethodPost, Path: path, Body: body}, cookieJar{})
}

func catalogShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func catalogGoTool(t *testing.T) string {
	t.Helper()
	candidate := filepath.Join(runtime.GOROOT(), "bin", "go")
	if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
		return candidate
	}
	path, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("go не найден: %v", err)
	}
	return path
}

// catalogBuildBinary собирает cmd/home-catalog с ldflag-швами путей к шимам
// self-host/ss/docker (в проде — /opt/home-catalog/self-host, /usr/bin/ss,
// /usr/bin/docker).
func catalogBuildBinary(t *testing.T, root, shimDir string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "catalog")
	ldflags := strings.Join([]string{
		"-X github.com/Faton6/home-lab/internal/catalog.selfHostCLI=" + filepath.Join(shimDir, "self-host"),
		"-X github.com/Faton6/home-lab/internal/catalog.ssCLI=" + filepath.Join(shimDir, "ss"),
		"-X github.com/Faton6/home-lab/internal/catalog.dockerCLI=" + filepath.Join(shimDir, "docker"),
	}, " ")
	cmd := exec.Command(catalogGoTool(t), "build", "-ldflags", ldflags, "-o", bin, "./cmd/home-catalog")
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/home-catalog: %v\n%s", err, out)
	}
	return bin
}

// catalogStartServer запускает socket-activated сервер на unix-сокете:
// sh -c 'LISTEN_PID=$$ LISTEN_FDS=1 exec <argv...>' с сокетом на fd 3
// (как home-catalog.socket → /run/home-catalog/api.sock).
func catalogStartServer(t *testing.T, label string, argv []string, socketPath, stateDir, homeDir string, env []string, dir string) *catalogSide {
	t.Helper()
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatalf("%s: слушатель %s: %v", label, socketPath, err)
	}
	listenerFile, err := listener.(*net.UnixListener).File()
	if err != nil {
		listener.Close()
		t.Fatalf("%s: listener.File: %v", label, err)
	}
	quoted := make([]string, 0, len(argv))
	for _, arg := range argv {
		quoted = append(quoted, catalogShellQuote(arg))
	}
	script := "LISTEN_PID=$$ LISTEN_FDS=1 exec " + strings.Join(quoted, " ")

	cmd := exec.Command("sh", "-c", script)
	cmd.Dir = dir
	cmd.Env = env
	cmd.ExtraFiles = []*os.File{listenerFile} // fd 3
	stderr := &limitedBuffer{limit: 64 << 10}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		listenerFile.Close()
		listener.Close()
		t.Fatalf("%s: старт: %v", label, err)
	}
	listenerFile.Close()
	// Слушатель в тесте не закрываем до конца: Go-шный UnixListener.Close()
	// удаляет файл сокета, а он нужен клиенту (в main_test.go так же).
	t.Cleanup(func() { listener.Close() })
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var once sync.Once
	closeFn := func() {
		once.Do(func() {
			_ = cmd.Process.Kill()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
			}
		})
	}
	t.Cleanup(closeFn)

	transport := &http.Transport{
		Proxy:              nil,
		DisableCompression: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", socketPath)
		},
	}
	client := &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       60 * time.Second,
	}
	t.Cleanup(func() { transport.CloseIdleConnections() })

	// Готовность: POST /job {"body":"{}"}; если процесс упал — сразу fatal.
	deadline := time.Now().Add(20 * time.Second)
	for {
		select {
		case err := <-done:
			t.Fatalf("%s: процесс завершился до готовности (%v)\nstderr:\n%s", label, err, stderr.String())
		default:
		}
		reqCtx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		req, reqErr := http.NewRequestWithContext(reqCtx, http.MethodPost, "http://catalog/job", strings.NewReader("{}"))
		var probeErr error
		var status int
		if reqErr == nil {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Home", "1")
			resp, err := client.Do(req)
			if err != nil {
				probeErr = err
			} else {
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				status = resp.StatusCode
			}
		} else {
			probeErr = reqErr
		}
		cancel()
		if probeErr == nil && status == http.StatusOK {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: сервер не поднялся за 20 с (последняя ошибка: %v, статус %d)\nstderr:\n%s", label, probeErr, status, stderr.String())
		}
		time.Sleep(25 * time.Millisecond)
	}
	return &catalogSide{
		name:   label,
		srv:    &Server{BaseURL: "http://catalog", Close: closeFn},
		client: client,
		state:  stateDir,
		home:   homeDir,
	}
}

func catalogWriteShims(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("каталог шимов %s: %v", dir, err)
	}
	files := map[string]string{
		"self-host": catalogSelfHostShim,
		"ss":        catalogSSShim,
		"docker":    catalogDockerShim,
	}
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			t.Fatalf("шим %s: %v", path, err)
		}
	}
}

func catalogWriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("запись %s: %v", path, err)
	}
}

func catalogRemoveFile(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		t.Fatalf("удаление %s: %v", path, err)
	}
}

func catalogInitState(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("каталог состояния %s: %v", dir, err)
	}
	files := map[string]string{
		"apps.json":             catalogAppsJSON,
		"status.json":           catalogStatusEmpty,
		"ss.out":                catalogSSInitial,
		"docker.out":            catalogDockerInitial,
		"doctor.events":         catalogEventsInitial,
		"status.installed.json": catalogStatusInstalled,
		"ss.installed.out":      catalogSSInstalled,
		"docker.installed.out":  catalogDockerInitial,
	}
	for name, content := range files {
		catalogWriteFile(t, filepath.Join(dir, name), content)
	}
}

func catalogSetState(t *testing.T, sides []*catalogSide, name, content string) {
	t.Helper()
	for _, side := range sides {
		catalogWriteFile(t, filepath.Join(side.state, name), content)
	}
}

func catalogClearState(t *testing.T, sides []*catalogSide, name string) {
	t.Helper()
	for _, side := range sides {
		catalogRemoveFile(t, filepath.Join(side.state, name))
	}
}

func catalogSetHome(t *testing.T, sides []*catalogSide, name, content string) {
	t.Helper()
	for _, side := range sides {
		catalogWriteFile(t, filepath.Join(side.home, name), content)
	}
}

func catalogClearHome(t *testing.T, sides []*catalogSide, name string) {
	t.Helper()
	for _, side := range sides {
		catalogRemoveFile(t, filepath.Join(side.home, name))
	}
}

// ===== Сравнение и якоря =====

// catalogNormalizeValue заменяет случайные revision и time (числа) на 0,
// сохраняя вид числа int; всё остальное сравнивается как есть.
func catalogNormalizeValue(value any) any {
	switch x := value.(type) {
	case map[string]any:
		for key, item := range x {
			if key == "revision" || key == "time" {
				if _, ok := item.(json.Number); ok {
					x[key] = json.Number("0")
					continue
				}
			}
			x[key] = catalogNormalizeValue(item)
		}
		return x
	case []any:
		for i := range x {
			x[i] = catalogNormalizeValue(x[i])
		}
		return x
	default:
		return value
	}
}

func catalogNormalizeJSON(t *testing.T, label string, raw []byte) []byte {
	t.Helper()
	value, err := decodeBodyJSON(raw)
	if err != nil {
		t.Fatalf("%s: тело не JSON: %v (тело %q)", label, err, snippet(raw))
	}
	out, err := json.Marshal(catalogNormalizeValue(value))
	if err != nil {
		t.Fatalf("%s: сериализация нормализованного JSON: %v", label, err)
	}
	return out
}

func catalogCompareResponses(t *testing.T, py, goResp response) {
	t.Helper()
	if py.status != goResp.status {
		t.Errorf("статус: python=%d go=%d (python=%s go=%s)", py.status, goResp.status, snippet(py.body), snippet(goResp.body))
	}
	ctPy, ctGo := mediaTypeOf(py.header), mediaTypeOf(goResp.header)
	if ctPy != ctGo {
		t.Errorf("Content-Type: python=%q go=%q", py.header.Get("Content-Type"), goResp.header.Get("Content-Type"))
	}
	for name, resp := range map[string]response{"python": py, "go": goResp} {
		length, ok := contentLength(resp.header)
		if !ok {
			t.Errorf("%s: нет Content-Length", name)
		} else if length != int64(len(resp.body)) {
			t.Errorf("%s: Content-Length=%d не равен длине тела %d", name, length, len(resp.body))
		}
	}
	if isJSONMediaType(ctPy) || isJSONMediaType(ctGo) {
		normPy := catalogNormalizeJSON(t, "python", py.body)
		normGo := catalogNormalizeJSON(t, "go", goResp.body)
		compareJSONBodies(t, normPy, normGo, nil, nil)
		return
	}
	if !bytes.Equal(py.body, goResp.body) {
		t.Errorf("тела различаются: python=%q go=%q", snippet(py.body), snippet(goResp.body))
	}
}

type catalogParity struct {
	t     *testing.T
	sides []*catalogSide // [0] python, [1] go
	cases int
}

// step выполняет одинаковый POST на обоих серверах, сравнивает ответы и
// проверяет ожидаемый статус (и detail, если задан).
func (p *catalogParity) step(label, path, body string, wantStatus int, wantDetail string, extra func(t *testing.T, py, goResp response)) (response, response) {
	return p.stepPair(label, path, body, body, wantStatus, wantDetail, extra)
}

// stepPair — как step, но с разными телами запроса (revision у каждого
// сервера свой).
func (p *catalogParity) stepPair(label, path, bodyPy, bodyGo string, wantStatus int, wantDetail string, extra func(t *testing.T, py, goResp response)) (response, response) {
	t := p.t
	t.Helper()
	p.cases++
	var pyResp, goResp response
	t.Run(fmt.Sprintf("%03d %s", p.cases, label), func(t *testing.T) {
		pyResp = p.sides[0].post(t, path, bodyPy)
		goResp = p.sides[1].post(t, path, bodyGo)
		catalogCompareResponses(t, pyResp, goResp)
		if pyResp.status != wantStatus || goResp.status != wantStatus {
			t.Errorf("статус: python=%d go=%d, ожидалось %d (python=%s go=%s)",
				pyResp.status, goResp.status, wantStatus, snippet(pyResp.body), snippet(goResp.body))
		} else if wantDetail != "" {
			for name, resp := range map[string]response{"python": pyResp, "go": goResp} {
				if got := catalogDetailOf(t, resp); got != wantDetail {
					t.Errorf("%s detail = %q, ожидалось %q", name, got, wantDetail)
				}
			}
		}
		if extra != nil {
			extra(t, pyResp, goResp)
		}
	})
	return pyResp, goResp
}

func catalogObject(t *testing.T, raw []byte, what string) map[string]any {
	t.Helper()
	value, err := decodeBodyJSON(raw)
	if err != nil {
		t.Fatalf("%s: тело не JSON: %v (%q)", what, err, snippet(raw))
	}
	obj, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("%s: тело не объект: %s", what, snippet(raw))
	}
	return obj
}

func catalogDetailOf(t *testing.T, r response) string {
	t.Helper()
	obj := catalogObject(t, r.body, "ответ с detail")
	return catalogStringField(t, obj, "detail", "detail")
}

func catalogField(t *testing.T, obj map[string]any, key, what string) any {
	t.Helper()
	value, ok := obj[key]
	if !ok {
		t.Fatalf("%s: нет ключа %q (объект: %v)", what, key, obj)
	}
	return value
}

func catalogStringField(t *testing.T, obj map[string]any, key, what string) string {
	t.Helper()
	value := catalogField(t, obj, key, what)
	text, ok := value.(string)
	if !ok {
		t.Fatalf("%s: %s не строка: %T (%v)", what, key, value, value)
	}
	return text
}

func catalogNumberTextField(t *testing.T, obj map[string]any, key, what string) string {
	t.Helper()
	value := catalogField(t, obj, key, what)
	number, ok := value.(json.Number)
	if !ok {
		t.Fatalf("%s: %s не число: %T (%v)", what, key, value, value)
	}
	return number.String()
}

func catalogIntField(t *testing.T, obj map[string]any, key, what string) int64 {
	t.Helper()
	text := catalogNumberTextField(t, obj, key, what)
	if strings.ContainsAny(text, ".eE") {
		t.Fatalf("%s: %s не целое: %s", what, key, text)
	}
	value, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		t.Fatalf("%s: %s: %v", what, key, err)
	}
	return value
}

func catalogBoolField(t *testing.T, obj map[string]any, key, what string) bool {
	t.Helper()
	value := catalogField(t, obj, key, what)
	flag, ok := value.(bool)
	if !ok {
		t.Fatalf("%s: %s не bool: %T (%v)", what, key, value, value)
	}
	return flag
}

func catalogStringList(t *testing.T, value any, what string) []string {
	t.Helper()
	items, ok := value.([]any)
	if !ok {
		t.Fatalf("%s: не список: %T", what, value)
	}
	result := make([]string, 0, len(items))
	for _, item := range items {
		text, ok := item.(string)
		if !ok {
			t.Fatalf("%s: элемент не строка: %T", what, item)
		}
		result = append(result, text)
	}
	return result
}

func catalogCheckString(t *testing.T, what, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s = %q, ожидалось %q", what, got, want)
	}
}

func catalogCheckInt(t *testing.T, what string, got, want int64) {
	t.Helper()
	if got != want {
		t.Errorf("%s = %d, ожидалось %d", what, got, want)
	}
}

func catalogCheckBool(t *testing.T, what string, got, want bool) {
	t.Helper()
	if got != want {
		t.Errorf("%s = %v, ожидалось %v", what, got, want)
	}
}

func catalogCheckNullField(t *testing.T, obj map[string]any, key, what string) {
	t.Helper()
	value, ok := obj[key]
	if !ok {
		t.Errorf("%s: нет ключа %q", what, key)
		return
	}
	if value != nil {
		t.Errorf("%s: %s = %v, ожидался null", what, key, value)
	}
}

func catalogSnapshotObject(t *testing.T, r response, what string) map[string]any {
	t.Helper()
	return catalogObject(t, r.body, what)
}

type catalogSnapshot struct {
	byID    map[string]map[string]any
	order   []string
	choices map[string]string
}

func catalogSnapshotRows(t *testing.T, snap map[string]any, what string) catalogSnapshot {
	t.Helper()
	rawRows, ok := snap["apps"].([]any)
	if !ok {
		t.Fatalf("%s: apps не список", what)
	}
	out := catalogSnapshot{byID: map[string]map[string]any{}, choices: map[string]string{}}
	for _, raw := range rawRows {
		row, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("%s: строка apps не объект: %v", what, raw)
		}
		id := catalogStringField(t, row, "id", what)
		out.order = append(out.order, id)
		out.byID[id] = row
	}
	rawChoices, ok := snap["choices"].([]any)
	if !ok {
		t.Fatalf("%s: choices не список", what)
	}
	choiceOrder := make([]string, 0, len(rawChoices))
	for _, raw := range rawChoices {
		obj, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("%s: choice не объект: %v", what, raw)
		}
		value := catalogStringField(t, obj, "value", what)
		choiceOrder = append(choiceOrder, value)
		out.choices[value] = catalogStringField(t, obj, "label", what)
	}
	if !slices.Equal(choiceOrder, out.order) {
		t.Errorf("%s: порядок choices = %v, порядок apps = %v", what, choiceOrder, out.order)
	}
	return out
}

func catalogCheckSnapshotBasics(t *testing.T, snap map[string]any, what string, wantOrder []string, wantCount, wantTotal, wantAvailable int64) catalogSnapshot {
	t.Helper()
	catalogCheckInt(t, what+" count", catalogIntField(t, snap, "count", what), wantCount)
	catalogCheckInt(t, what+" total", catalogIntField(t, snap, "total", what), wantTotal)
	catalogCheckInt(t, what+" available", catalogIntField(t, snap, "available", what), wantAvailable)
	catalogCheckString(t, what+" ip", catalogStringField(t, snap, "ip", what), "192.168.1.100")
	catalogCheckString(t, what+" zone", catalogStringField(t, snap, "zone", what), "kesha6.netcraze.pro")
	view := catalogSnapshotRows(t, snap, what)
	if !slices.Equal(view.order, wantOrder) {
		t.Errorf("%s: порядок apps = %v, ожидалось %v", what, view.order, wantOrder)
	}
	return view
}

func catalogJobObject(t *testing.T, r response, what string) map[string]any {
	t.Helper()
	obj := catalogObject(t, r.body, what)
	raw, ok := obj["job"]
	if !ok {
		t.Fatalf("%s: нет ключа job", what)
	}
	if raw == nil {
		return nil
	}
	job, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("%s: job не объект и не null: %T", what, raw)
	}
	return job
}

func catalogAssertJob(t *testing.T, job map[string]any, wantID, wantState, wantMessage, what string) {
	t.Helper()
	if job == nil {
		t.Fatalf("%s: job = null, ожидался объект", what)
	}
	catalogCheckString(t, what+" id", catalogStringField(t, job, "id", what), wantID)
	catalogCheckString(t, what+" state", catalogStringField(t, job, "state", what), wantState)
	catalogCheckString(t, what+" message", catalogStringField(t, job, "message", what), wantMessage)
	if ts := catalogIntField(t, job, "time", what); ts <= 1_600_000_000 {
		t.Errorf("%s: time=%d, ожидалось > 1.6e9", what, ts)
	}
}

func catalogPlanObject(t *testing.T, raw any, what string) map[string]any {
	t.Helper()
	if raw == nil {
		return nil
	}
	obj, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("%s: план не объект и не null: %T", what, raw)
	}
	return obj
}

func catalogAssertPlanFields(t *testing.T, plan map[string]any, wantWarnings []string, what string) {
	t.Helper()
	if plan == nil {
		t.Fatalf("%s: план = null, ожидался объект", what)
	}
	revision := catalogNumberTextField(t, plan, "revision", what)
	if strings.ContainsAny(revision, ".eE") {
		t.Fatalf("%s: revision не целое: %s", what, revision)
	}
	number, err := strconv.ParseUint(revision, 10, 64)
	if err != nil {
		t.Fatalf("%s: revision: %v", what, err)
	}
	if number >= uint64(1)<<52 {
		t.Errorf("%s: revision=%d вне 52 бит", what, number)
	}
	catalogCheckString(t, what+" id", catalogStringField(t, plan, "id", what), "ntfy")
	catalogCheckInt(t, what+" port", catalogIntField(t, plan, "port", what), 12586)
	warnings := catalogStringList(t, catalogField(t, plan, "warnings", what), what+" warnings")
	if !slices.Equal(warnings, wantWarnings) {
		t.Errorf("%s: warnings = %q, ожидалось %q", what, warnings, wantWarnings)
	}
}

func catalogPlanRevision(t *testing.T, r response, what string) string {
	t.Helper()
	obj := catalogObject(t, r.body, what)
	revision := catalogNumberTextField(t, obj, "revision", what)
	if strings.ContainsAny(revision, ".eE") {
		t.Fatalf("%s: revision не целое: %s", what, revision)
	}
	number, err := strconv.ParseUint(revision, 10, 64)
	if err != nil {
		t.Fatalf("%s: revision: %v", what, err)
	}
	if number >= uint64(1)<<52 {
		t.Fatalf("%s: revision=%d вне 52 бит", what, number)
	}
	return revision
}

// catalogInvalidRevision — заведомо чужой revision (не равен текущему).
func catalogInvalidRevision(t *testing.T, revision string) string {
	t.Helper()
	number, err := strconv.ParseUint(revision, 10, 64)
	if err != nil {
		t.Fatalf("revision %q: %v", revision, err)
	}
	other := (number + 1) & (1<<52 - 1)
	return strconv.FormatUint(other, 10)
}

func catalogAssertDomain(t *testing.T, r response, wantDNS string, wantPort int64, wantActive bool, what string) {
	t.Helper()
	obj := catalogObject(t, r.body, what)
	catalogCheckString(t, what+" dns", catalogStringField(t, obj, "dns", what), wantDNS)
	catalogCheckInt(t, what+" port", catalogIntField(t, obj, "port", what), wantPort)
	catalogCheckBool(t, what+" active", catalogBoolField(t, obj, "active", what), wantActive)
}

// catalogWaitJobDone опрашивает /job, пока state не перестанет быть running.
func catalogWaitJobDone(t *testing.T, side *catalogSide) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		resp := side.post(t, "/job", "{}")
		if resp.status != http.StatusOK {
			t.Fatalf("%s: /job статус %d (%s)", side.name, resp.status, snippet(resp.body))
		}
		job := catalogJobObject(t, resp, side.name+" /job")
		if job != nil {
			state := catalogStringField(t, job, "state", side.name+" /job")
			if state != "running" {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: задание не завершилось за 20 с: %s", side.name, snippet(resp.body))
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// ===== Тест =====

func TestCatalogParity(t *testing.T) {
	if os.Getenv("PARITY") != "1" {
		t.Skip("PARITY!=1: дифференциальная сверка home-catalog пропущена")
	}
	python := os.Getenv("PARITY_PYTHON")
	if python == "" {
		python = "/tmp/ha-venv/bin/python"
	}
	if info, err := os.Stat(python); err != nil || info.IsDir() {
		t.Fatalf("PARITY_PYTHON=%q недоступен: %v", python, err)
	}
	root, err := filepath.Abs(filepath.Join(".."))
	if err != nil {
		t.Fatalf("корень репозитория: %v", err)
	}
	script, err := filepath.Abs("catalog_py.py")
	if err != nil {
		t.Fatalf("путь catalog_py.py: %v", err)
	}
	for _, path := range []string{
		filepath.Join(root, "lab-bridge", "catalog.py"),
		filepath.Join(root, "cmd", "home-catalog", "main.go"),
		script,
	} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("нет файла %s: %v", path, err)
		}
	}

	base := t.TempDir()
	shimDir := filepath.Join(base, "shims")
	catalogWriteShims(t, shimDir)
	goBin := catalogBuildBinary(t, root, shimDir)

	pyState := filepath.Join(base, "py-state")
	goState := filepath.Join(base, "go-state")
	catalogInitState(t, pyState)
	catalogInitState(t, goState)
	pyHome := filepath.Join(base, "py-home")
	goHome := filepath.Join(base, "go-home")
	for _, dir := range []string{pyHome, goHome} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("каталог %s: %v", dir, err)
		}
	}

	pySide := catalogStartServer(t, "python", []string{python, script},
		filepath.Join(base, "py.sock"), pyState, pyHome,
		[]string{
			"PATH=/usr/local/bin:/usr/bin:/bin",
			"HOME=" + pyHome,
			"LANG=C.UTF-8",
			"PYTHONDONTWRITEBYTECODE=1",
			"PYTHONUNBUFFERED=1",
			"CATALOG_SHIM_STATE=" + pyState,
			"CATALOG_CLI=" + filepath.Join(shimDir, "self-host"),
			"CATALOG_SS=" + filepath.Join(shimDir, "ss"),
			"CATALOG_DOCKER=" + filepath.Join(shimDir, "docker"),
		}, root)
	goSide := catalogStartServer(t, "go", []string{goBin},
		filepath.Join(base, "go.sock"), goState, goHome,
		[]string{
			"PATH=/usr/local/bin:/usr/bin:/bin",
			"HOME=" + goHome,
			"LANG=C.UTF-8",
			"CATALOG_SHIM_STATE=" + goState,
		}, root)

	sides := []*catalogSide{pySide, goSide}
	p := &catalogParity{t: t, sides: sides}

	initialOrder := []string{"immich", "navidrome", "omni", "miniflux", "ntfy", "portainer", "vaultwarden"}
	installedOrder := []string{"immich", "navidrome", "ntfy", "omni", "miniflux", "portainer", "vaultwarden"}
	initialWarnings := []string{"navigating shared port check"}

	// ----- /catalog: начальный снимок -----
	p.step("/catalog: начальный снимок", "/catalog", "{}", http.StatusOK, "", func(t *testing.T, _, goResp response) {
		snap := catalogSnapshotObject(t, goResp, "go /catalog")
		view := catalogCheckSnapshotBasics(t, snap, "go /catalog", initialOrder, 6, 3, 2)
		catalogCheckNullField(t, snap, "job", "go /catalog")
		catalogCheckNullField(t, snap, "plan", "go /catalog")

		immich := view.byID["immich"]
		catalogCheckString(t, "go immich.mode", catalogStringField(t, immich, "mode", "immich"), "installed")
		catalogCheckInt(t, "go immich.port", catalogIntField(t, immich, "port", "immich"), 5083)
		catalogCheckString(t, "go immich.state", catalogStringField(t, immich, "state", "immich"), "running")
		catalogCheckString(t, "go immich.url", catalogStringField(t, immich, "url", "immich"), "https://immich.kesha6.netcraze.pro")
		catalogCheckBool(t, "go immich.changed", catalogBoolField(t, immich, "changed", "immich"), false)
		catalogCheckInt(t, "go immich.default", catalogIntField(t, immich, "default", "immich"), 2283)
		catalogCheckBool(t, "go immich.busy", catalogBoolField(t, immich, "busy", "immich"), false)

		navidrome := view.byID["navidrome"]
		catalogCheckString(t, "go navidrome.mode", catalogStringField(t, navidrome, "mode", "navidrome"), "installed")
		catalogCheckInt(t, "go navidrome.port", catalogIntField(t, navidrome, "port", "navidrome"), 0)
		catalogCheckString(t, "go navidrome.url", catalogStringField(t, navidrome, "url", "navidrome"), "")

		omni := view.byID["omni"]
		catalogCheckString(t, "go omni.name", catalogStringField(t, omni, "name", "omni"), "OmniRoute")
		catalogCheckString(t, "go omni.category", catalogStringField(t, omni, "category", "omni"), "Home Lab")
		catalogCheckString(t, "go omni.mode", catalogStringField(t, omni, "mode", "omni"), "installed")
		catalogCheckInt(t, "go omni.port", catalogIntField(t, omni, "port", "omni"), 20128)
		catalogCheckString(t, "go omni.dns", catalogStringField(t, omni, "dns", "omni"), "omni.kesha6.netcraze.pro")
		catalogCheckString(t, "go omni.url", catalogStringField(t, omni, "url", "omni"), "")
		catalogCheckString(t, "go omni.portText", catalogStringField(t, omni, "portText", "omni"), "20128")
		catalogCheckString(t, "go choices omni", view.choices["omni"], "OmniRoute · Home Lab")

		ntfy := view.byID["ntfy"]
		catalogCheckString(t, "go ntfy.mode", catalogStringField(t, ntfy, "mode", "ntfy"), "available")
		catalogCheckInt(t, "go ntfy.port", catalogIntField(t, ntfy, "port", "ntfy"), 0)
		catalogCheckInt(t, "go ntfy.default", catalogIntField(t, ntfy, "default", "ntfy"), 2586)
		catalogCheckBool(t, "go ntfy.busy", catalogBoolField(t, ntfy, "busy", "ntfy"), true)
		catalogCheckString(t, "go ntfy.portText", catalogStringField(t, ntfy, "portText", "ntfy"), "0")
		catalogCheckString(t, "go ntfy.dns", catalogStringField(t, ntfy, "dns", "ntfy"), "ntfy.kesha6.netcraze.pro")
		catalogCheckBool(t, "go ntfy.changed", catalogBoolField(t, ntfy, "changed", "ntfy"), false)

		portainer := view.byID["portainer"]
		catalogCheckString(t, "go portainer.mode", catalogStringField(t, portainer, "mode", "portainer"), "manual")
		catalogCheckBool(t, "go portainer.busy", catalogBoolField(t, portainer, "busy", "portainer"), true)
		catalogCheckString(t, "go choices portainer", view.choices["portainer"], "portainer · Test")

		vaultwarden := view.byID["vaultwarden"]
		catalogCheckString(t, "go vaultwarden.mode", catalogStringField(t, vaultwarden, "mode", "vaultwarden"), "manual")
		catalogCheckBool(t, "go vaultwarden.busy", catalogBoolField(t, vaultwarden, "busy", "vaultwarden"), false)
		catalogCheckString(t, "go vaultwarden.dns", catalogStringField(t, vaultwarden, "dns", "vaultwarden"), "vaultwarden.kesha6.netcraze.pro")
		catalogCheckString(t, "go choices vaultwarden", view.choices["vaultwarden"], "Vaultwarden · Security")

		miniflux := view.byID["miniflux"]
		catalogCheckString(t, "go miniflux.mode", catalogStringField(t, miniflux, "mode", "miniflux"), "available")
		catalogCheckInt(t, "go miniflux.default", catalogIntField(t, miniflux, "default", "miniflux"), 8081)
		catalogCheckString(t, "go choices miniflux", view.choices["miniflux"], "miniflux · News")
	})

	p.step("/job: задания нет", "/job", "{}", http.StatusOK, "", func(t *testing.T, _, goResp response) {
		if job := catalogJobObject(t, goResp, "go /job"); job != nil {
			t.Errorf("go /job: ожидался null, получено %v", job)
		}
	})

	p.step("неизвестный путь /nope", "/nope", "{}", http.StatusConflict, catalogUnknownDetail, nil)
	p.step("query в пути /catalog?x=1", "/catalog?x=1", "{}", http.StatusConflict, catalogUnknownDetail, nil)
	p.step("query в пути /job?x=1", "/job?x=1", "{}", http.StatusConflict, catalogUnknownDetail, nil)

	// Не-POST: оба 501; тело Go — простой текст, Python — HTML (принятое
	// расхождение, сравниваются только статус и Content-Type).
	t.Run(fmt.Sprintf("%03d GET /catalog → 501 (тело HTML/текст — принятое расхождение)", p.cases+1), func(t *testing.T) {
		p.cases++
		getCase := Case{Method: http.MethodGet, Path: "/catalog"}
		pyResp := doCase(t, pySide.client, pySide.srv, getCase, cookieJar{})
		goResp := doCase(t, goSide.client, goSide.srv, getCase, cookieJar{})
		if pyResp.status != http.StatusNotImplemented || goResp.status != http.StatusNotImplemented {
			t.Errorf("GET /catalog: python=%d go=%d, ожидалось 501", pyResp.status, goResp.status)
		}
		if mediaTypeOf(pyResp.header) != mediaTypeOf(goResp.header) {
			t.Errorf("GET /catalog Content-Type: python=%q go=%q", pyResp.header.Get("Content-Type"), goResp.header.Get("Content-Type"))
		}
		if got := string(goResp.body); got != "Unsupported method" {
			t.Errorf("go GET /catalog тело = %q, ожидалось %q", got, "Unsupported method")
		}
		catalogCheckString(t, "python GET Content-Type", pyResp.header.Get("Content-Type"), "text/html;charset=utf-8")
		catalogCheckString(t, "go GET Content-Type", goResp.header.Get("Content-Type"), "text/html;charset=utf-8")
	})

	// ----- /job: прерванное задание running при перезапуске службы -----
	catalogSetHome(t, sides, "catalog-job.json", catalogJobPreseed)
	p.step("/job: running при перезапуске → error", "/job", "{}", http.StatusOK, "", func(t *testing.T, _, goResp response) {
		job := catalogJobObject(t, goResp, "go /job")
		catalogAssertJob(t, job, "ntfy", "error", catalogJobRestartMessage, "go /job")
		catalogCheckInt(t, "go /job time", catalogIntField(t, job, "time", "go /job"), 1700000000)
	})
	p.step("/catalog: job из файла (error при перезапуске)", "/catalog", "{}", http.StatusOK, "", func(t *testing.T, _, goResp response) {
		snap := catalogSnapshotObject(t, goResp, "go /catalog")
		catalogCheckSnapshotBasics(t, snap, "go /catalog", initialOrder, 6, 3, 2)
		job := catalogJobObject(t, goResp, "go /catalog")
		if job == nil {
			t.Fatal("go /catalog: job = null, ожидалось прерванное задание")
		}
		catalogCheckString(t, "go /catalog job.state", catalogStringField(t, job, "state", "job"), "error")
		catalogCheckString(t, "go /catalog job.message", catalogStringField(t, job, "message", "job"), catalogJobRestartMessage)
	})
	catalogClearHome(t, sides, "catalog-job.json")
	p.step("/job: после удаления файла null", "/job", "{}", http.StatusOK, "", nil)

	// ----- Отказы внешних команд (503) и квирк «no project yet» -----
	catalogSetState(t, sides, "ss.exit", "1")
	p.step("/catalog при ошибке ss → 503", "/catalog", "{}", http.StatusServiceUnavailable, catalogUnavailableDetail, nil)
	p.step("/plan при ошибке ss → 503", "/plan", `{"id":"ntfy","port":12586}`, http.StatusServiceUnavailable, catalogUnavailableDetail, nil)
	catalogClearState(t, sides, "ss.exit")

	catalogSetState(t, sides, "docker.exit", "1")
	p.step("/catalog при ошибке docker → 503", "/catalog", "{}", http.StatusServiceUnavailable, catalogUnavailableDetail, nil)
	catalogClearState(t, sides, "docker.exit")

	catalogSetState(t, sides, "status.exit", "1")
	catalogSetState(t, sides, "status.stderr", "boom\n")
	p.step("/catalog при ошибке status → 503", "/catalog", "{}", http.StatusServiceUnavailable, catalogUnavailableDetail, nil)
	catalogSetState(t, sides, "status.stderr", "Error: no project yet\n")
	p.step("/catalog: status «no project yet» → пустые приложения", "/catalog", "{}", http.StatusOK, "", func(t *testing.T, _, goResp response) {
		snap := catalogSnapshotObject(t, goResp, "go /catalog")
		catalogCheckSnapshotBasics(t, snap, "go /catalog", initialOrder, 6, 3, 2)
	})
	catalogClearState(t, sides, "status.exit")
	catalogClearState(t, sides, "status.stderr")

	// ----- /plan: невалидные запросы -----
	planErrors := []struct {
		label  string
		body   string
		status int
		detail string
	}{
		{"неизвестное приложение", `{"id":"nope","port":12586}`, http.StatusConflict, catalogNeedsSetupDetail},
		{"SPECIAL → manual", `{"id":"portainer","port":12586}`, http.StatusConflict, catalogNeedsSetupDetail},
		{"обязательный input → manual", `{"id":"vaultwarden","port":12586}`, http.StatusConflict, catalogNeedsSetupDetail},
		{"id null", `{"id":null,"port":12586}`, http.StatusConflict, catalogNeedsSetupDetail},
		{"id число", `{"id":5,"port":12586}`, http.StatusConflict, catalogNeedsSetupDetail},
		{"id список (unhashable)", `{"id":["ntfy"],"port":12586}`, http.StatusServiceUnavailable, catalogUnavailableDetail},
		{"порт 80", `{"id":"ntfy","port":80}`, http.StatusConflict, catalogBadPortDetail},
		{"порт 1023", `{"id":"ntfy","port":1023}`, http.StatusConflict, catalogBadPortDetail},
		{"порт 65536", `{"id":"ntfy","port":65536}`, http.StatusConflict, catalogBadPortDetail},
		{"порт строкой", `{"id":"ntfy","port":"12586"}`, http.StatusConflict, catalogBadPortDetail},
		{"порт float", `{"id":"ntfy","port":12586.0}`, http.StatusConflict, catalogBadPortDetail},
		{"порт bool", `{"id":"ntfy","port":true}`, http.StatusConflict, catalogBadPortDetail},
		{"порт null", `{"id":"ntfy","port":null}`, http.StatusConflict, catalogBadPortDetail},
		{"immich уже установлен", `{"id":"immich","port":12586}`, http.StatusConflict, catalogAlreadyDetail},
		{"navidrome уже установлен", `{"id":"navidrome","port":12586}`, http.StatusConflict, catalogAlreadyDetail},
		{"нет id", `{"port":12586}`, http.StatusServiceUnavailable, catalogUnavailableDetail},
		{"нет port", `{"id":"ntfy"}`, http.StatusServiceUnavailable, catalogUnavailableDetail},
		{"тело не объект []", `[]`, http.StatusServiceUnavailable, catalogUnavailableDetail},
		{"тело null", `null`, http.StatusServiceUnavailable, catalogUnavailableDetail},
		{"тело строка", `"ntfy"`, http.StatusServiceUnavailable, catalogUnavailableDetail},
		{"битый JSON", `{bad`, http.StatusServiceUnavailable, catalogUnavailableDetail},
		{"пустое тело (0 байт)", ``, http.StatusConflict, catalogSizeDetail},
	}
	for _, tc := range planErrors {
		p.step("/plan: "+tc.label, "/plan", tc.body, tc.status, tc.detail, nil)
	}

	bigPlan := `{"id":"ntfy","port":12586,"pad":"` + strings.Repeat("x", 2100) + `"}`
	p.step("/plan: тело > 2048 байт", "/plan", bigPlan, http.StatusConflict, catalogSizeDetail, nil)

	// Ровно 2048 байт — граница включительно: план принимается.
	prefix := `{"id":"ntfy","port":12586,"pad":"`
	suffix := `"}`
	boundaryBody := prefix + strings.Repeat("x", 2048-len(prefix)-len(suffix)) + suffix
	if len(boundaryBody) != 2048 {
		t.Fatalf("граничное тело %d байт, ожидалось 2048", len(boundaryBody))
	}
	p.step("/plan: тело ровно 2048 байт → план", "/plan", boundaryBody, http.StatusOK, "", func(t *testing.T, _, goResp response) {
		plan := catalogAssertPlanObject(t, goResp)
		catalogAssertPlanFields(t, plan, initialWarnings, "go /plan 2048")
	})

	// ----- /plan: валидный план, pending в снимке -----
	pyPlan, goPlan := p.step("/plan: валидный ntfy 12586", "/plan", `{"id":"ntfy","port":12586}`, http.StatusOK, "", func(t *testing.T, _, goResp response) {
		catalogAssertPlanFields(t, catalogAssertPlanObject(t, goResp), initialWarnings, "go /plan")
	})
	pyRev := catalogPlanRevision(t, pyPlan, "python /plan")
	goRev := catalogPlanRevision(t, goPlan, "go /plan")

	p.step("/catalog: pending-план виден в снимке", "/catalog", "{}", http.StatusOK, "", func(t *testing.T, _, goResp response) {
		snap := catalogSnapshotObject(t, goResp, "go /catalog")
		catalogCheckSnapshotBasics(t, snap, "go /catalog", initialOrder, 6, 3, 2)
		plan := catalogPlanObject(t, snapshotPlanRaw(t, snap), "go snapshot.plan")
		catalogAssertPlanFields(t, plan, initialWarnings, "go snapshot.plan")
	})

	// catalog.py: PLANS.clear() до чтения body["port"]; неудачный /plan
	// сбрасывает прежний pending-план (исправлено в startPlan).
	p.step("/plan без port сбрасывает pending-план", "/plan", `{"id":"ntfy"}`, http.StatusServiceUnavailable, catalogUnavailableDetail, nil)
	p.step("/catalog: план сброшен после неудачного /plan", "/catalog", "{}", http.StatusOK, "", func(t *testing.T, _, goResp response) {
		snap := catalogSnapshotObject(t, goResp, "go /catalog")
		catalogCheckNullField(t, snap, "plan", "go /catalog")
	})
	p.stepPair("/install со старым revision после сброса → 409",
		"/install",
		fmt.Sprintf(`{"revision":%s,"confirm":true,"id":"ntfy","port":12586}`, pyRev),
		fmt.Sprintf(`{"revision":%s,"confirm":true,"id":"ntfy","port":12586}`, goRev),
		http.StatusConflict, catalogRepeatDetail, nil)

	// То же для не-объекта: PLANS.clear() до разбора тела.
	pyPlan2, goPlan2 := p.step("/plan: валидный перед не-объектом", "/plan", `{"id":"ntfy","port":12586}`, http.StatusOK, "", nil)
	pyRev2 := catalogPlanRevision(t, pyPlan2, "python /plan 2")
	goRev2 := catalogPlanRevision(t, goPlan2, "go /plan 2")
	p.step("/plan: не-объект сбрасывает pending-план", "/plan", `[]`, http.StatusServiceUnavailable, catalogUnavailableDetail, nil)
	p.step("/catalog: план сброшен после /plan []", "/catalog", "{}", http.StatusOK, "", func(t *testing.T, _, goResp response) {
		catalogCheckNullField(t, catalogSnapshotObject(t, goResp, "go /catalog"), "plan", "go /catalog")
	})
	p.stepPair("/install со старым revision после /plan [] → 409",
		"/install",
		fmt.Sprintf(`{"revision":%s,"confirm":true,"id":"ntfy","port":12586}`, pyRev2),
		fmt.Sprintf(`{"revision":%s,"confirm":true,"id":"ntfy","port":12586}`, goRev2),
		http.StatusConflict, catalogRepeatDetail, nil)

	// ----- Смена условий doctor между /plan и /install -----
	catalogSetState(t, sides, "doctor.events", catalogEventsChanged)
	changedPlanPy, changedPlanGo := p.step("/plan: план с другими warnings", "/plan", `{"id":"ntfy","port":12586}`, http.StatusOK, "", func(t *testing.T, _, goResp response) {
		plan := catalogAssertPlanObject(t, goResp)
		catalogAssertPlanFields(t, plan, []string{"something changed", "navigating shared port check"}, "go /plan changed")
	})
	changedRevPy := catalogPlanRevision(t, changedPlanPy, "python /plan changed")
	changedRevGo := catalogPlanRevision(t, changedPlanGo, "go /plan changed")
	catalogSetState(t, sides, "doctor.events", catalogEventsInitial)
	p.stepPair("/install: условия изменились → 409",
		"/install",
		fmt.Sprintf(`{"revision":%s,"confirm":true,"id":"ntfy","port":12586}`, changedRevPy),
		fmt.Sprintf(`{"revision":%s,"confirm":true,"id":"ntfy","port":12586}`, changedRevGo),
		http.StatusConflict, catalogChangedDetail, nil)

	catalogSetState(t, sides, "doctor.exit", "1")
	p.step("/plan: doctor exit 1 → 409 с warnings", "/plan", `{"id":"ntfy","port":12586}`, http.StatusConflict, "navigating shared port check", nil)
	catalogClearState(t, sides, "doctor.exit")

	catalogSetState(t, sides, "doctor.events", `{"event":"step.fail","msg":"нет docker"}`+"\n")
	p.step("/plan: doctor без run.end → step.fail", "/plan", `{"id":"ntfy","port":12586}`, http.StatusConflict, "нет docker", nil)

	catalogSetState(t, sides, "doctor.events", "")
	p.step("/plan: doctor без вывода → дефолтный отказ", "/plan", `{"id":"ntfy","port":12586}`, http.StatusConflict, catalogDoctorFailDetail, nil)

	// Обрезка msg до 240 символов (кириллица: руны, не байты).
	longMsg := strings.Repeat("я", 250)
	quotedLong, err := json.Marshal(longMsg)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	catalogSetState(t, sides, "doctor.events", fmt.Sprintf(`{"event":"step.warn","msg":%s}`+"\n"+`{"event":"run.end"}`+"\n", quotedLong))
	p.step("/plan: msg обрезается до 240 рун", "/plan", `{"id":"ntfy","port":12586}`, http.StatusOK, "", func(t *testing.T, _, goResp response) {
		plan := catalogAssertPlanObject(t, goResp)
		catalogAssertPlanFields(t, plan, []string{strings.Repeat("я", 240)}, "go /plan long msg")
	})
	catalogSetState(t, sides, "doctor.events", catalogEventsInitial)

	// ----- Занятый порт (bind 0.0.0.0:port) -----
	var busyListener net.Listener
	var busyPort int
	for attempt := 0; attempt < 5; attempt++ {
		candidate, listenErr := net.Listen("tcp", "0.0.0.0:0")
		if listenErr != nil {
			t.Fatalf("слушатель для занятого порта: %v", listenErr)
		}
		busyPort = candidate.Addr().(*net.TCPAddr).Port
		if busyPort != 12586 && busyPort >= 1024 {
			busyListener = candidate
			break
		}
		candidate.Close()
	}
	if busyListener == nil {
		t.Fatal("не удалось подобрать занятый порт")
	}
	p.step("/plan: занятый порт → 409",
		"/plan",
		fmt.Sprintf(`{"id":"ntfy","port":%d}`, busyPort),
		http.StatusConflict,
		fmt.Sprintf("Порт %d занят. Выберите другой.", busyPort),
		nil)
	busyListener.Close()

	// ----- /install: невалидные попытки, одноразовость плана -----
	planRev := func(t *testing.T, label string) (string, string) {
		t.Helper()
		pyResp, goResp := p.step(label, "/plan", `{"id":"ntfy","port":12586}`, http.StatusOK, "", func(t *testing.T, _, goResp response) {
			catalogAssertPlanFields(t, catalogAssertPlanObject(t, goResp), initialWarnings, "go "+label)
		})
		return catalogPlanRevision(t, pyResp, "python "+label), catalogPlanRevision(t, goResp, "go "+label)
	}

	revApy, revAgo := planRev(t, "/plan: план A")
	invApy := catalogInvalidRevision(t, revApy)
	invAgo := catalogInvalidRevision(t, revAgo)
	p.stepPair("/install: чужой revision → 409",
		"/install",
		fmt.Sprintf(`{"revision":%s,"confirm":true,"id":"ntfy","port":12586}`, invApy),
		fmt.Sprintf(`{"revision":%s,"confirm":true,"id":"ntfy","port":12586}`, invAgo),
		http.StatusConflict, catalogRepeatDetail, nil)
	p.stepPair("/install: confirm false → 409 (план потрачен)",
		"/install",
		fmt.Sprintf(`{"revision":%s,"confirm":false,"id":"ntfy","port":12586}`, revApy),
		fmt.Sprintf(`{"revision":%s,"confirm":false,"id":"ntfy","port":12586}`, revAgo),
		http.StatusConflict, catalogRepeatDetail, nil)
	p.stepPair("/install: повтор с тем же revision → 409",
		"/install",
		fmt.Sprintf(`{"revision":%s,"confirm":true,"id":"ntfy","port":12586}`, revApy),
		fmt.Sprintf(`{"revision":%s,"confirm":true,"id":"ntfy","port":12586}`, revAgo),
		http.StatusConflict, catalogRepeatDetail, nil)

	revBpy, revBgo := planRev(t, "/plan: план B")
	p.stepPair("/install: чужой id → 409",
		"/install",
		fmt.Sprintf(`{"revision":%s,"confirm":true,"id":"other","port":12586}`, revBpy),
		fmt.Sprintf(`{"revision":%s,"confirm":true,"id":"other","port":12586}`, revBgo),
		http.StatusConflict, catalogRepeatDetail, nil)

	revCpy, revCgo := planRev(t, "/plan: план C")
	p.stepPair("/install: другой порт → 409",
		"/install",
		fmt.Sprintf(`{"revision":%s,"confirm":true,"id":"ntfy","port":12587}`, revCpy),
		fmt.Sprintf(`{"revision":%s,"confirm":true,"id":"ntfy","port":12587}`, revCgo),
		http.StatusConflict, catalogRepeatDetail, nil)

	revDpy, revDgo := planRev(t, "/plan: план D")
	p.stepPair("/install: без confirm → 409",
		"/install",
		fmt.Sprintf(`{"revision":%s,"id":"ntfy","port":12586}`, revDpy),
		fmt.Sprintf(`{"revision":%s,"id":"ntfy","port":12586}`, revDgo),
		http.StatusConflict, catalogRepeatDetail, nil)

	revEpy, revEgo := planRev(t, "/plan: план E")
	p.stepPair("/install: port 12586.0 (== 12586, но не int) → 409",
		"/install",
		fmt.Sprintf(`{"revision":%s,"confirm":true,"id":"ntfy","port":12586.0}`, revEpy),
		fmt.Sprintf(`{"revision":%s,"confirm":true,"id":"ntfy","port":12586.0}`, revEgo),
		http.StatusConflict, catalogBadPortDetail, nil)

	revFpy, revFgo := planRev(t, "/plan: план F")
	p.step("/install: revision список (unhashable) → 503",
		"/install",
		`{"revision":[],"confirm":true,"id":"ntfy","port":12586}`,
		http.StatusServiceUnavailable, catalogUnavailableDetail, nil)
	p.step("/install: без revision → 503",
		"/install",
		`{"confirm":true,"id":"ntfy","port":12586}`,
		http.StatusServiceUnavailable, catalogUnavailableDetail, nil)

	// ----- Валидный /install: running → (гейт) → done -----
	installPy, installGo := p.stepPair("/install: валидный план F → job running",
		"/install",
		fmt.Sprintf(`{"revision":%s,"confirm":true,"id":"ntfy","port":12586}`, revFpy),
		fmt.Sprintf(`{"revision":%s,"confirm":true,"id":"ntfy","port":12586}`, revFgo),
		http.StatusOK, "", func(t *testing.T, _, goResp response) {
			job := catalogJobObject(t, goResp, "go /install")
			catalogAssertJob(t, job, "ntfy", "running", catalogJobRunningMessage, "go /install")
		})
	_ = installPy
	_ = installGo

	p.step("/job: задание выполняется (running)", "/job", "{}", http.StatusOK, "", func(t *testing.T, _, goResp response) {
		job := catalogJobObject(t, goResp, "go /job running")
		catalogAssertJob(t, job, "ntfy", "running", catalogJobRunningMessage, "go /job running")
	})
	p.step("/plan во время установки → 409", "/plan", `{"id":"ntfy","port":12586}`, http.StatusConflict, catalogBusyInstallDetail, nil)
	p.step("/domain во время установки → 409", "/domain", `{"id":"immich","dns":"x","port":0,"active":false}`, http.StatusConflict, catalogBusyInstallDetail, nil)
	p.step("/install во время установки → 409", "/install", `{"revision":0,"confirm":true,"id":"ntfy","port":12586}`, http.StatusConflict, catalogBusyInstallDetail, nil)
	p.step("/catalog во время установки: job running, план сброшен", "/catalog", "{}", http.StatusOK, "", func(t *testing.T, _, goResp response) {
		snap := catalogSnapshotObject(t, goResp, "go /catalog running")
		catalogCheckSnapshotBasics(t, snap, "go /catalog running", initialOrder, 6, 3, 2)
		catalogCheckNullField(t, snap, "plan", "go /catalog running")
		job := catalogJobObject(t, goResp, "go /catalog running")
		catalogAssertJob(t, job, "ntfy", "running", catalogJobRunningMessage, "go /catalog running")
	})

	// Отпускаем гейт: шим install подменяет status/ss/docker на «установлено».
	catalogSetState(t, sides, "install.go", "")
	catalogWaitJobDone(t, pySide)
	catalogWaitJobDone(t, goSide)

	p.step("/job: установка завершена → done", "/job", "{}", http.StatusOK, "", func(t *testing.T, _, goResp response) {
		job := catalogJobObject(t, goResp, "go /job done")
		catalogAssertJob(t, job, "ntfy", "done", catalogJobDoneMessage, "go /job done")
	})

	p.step("/catalog после установки ntfy", "/catalog", "{}", http.StatusOK, "", func(t *testing.T, _, goResp response) {
		snap := catalogSnapshotObject(t, goResp, "go /catalog installed")
		view := catalogCheckSnapshotBasics(t, snap, "go /catalog installed", installedOrder, 6, 4, 1)
		catalogCheckNullField(t, snap, "plan", "go /catalog installed")
		job := catalogJobObject(t, goResp, "go /catalog installed")
		catalogAssertJob(t, job, "ntfy", "done", catalogJobDoneMessage, "go /catalog installed")
		ntfy := view.byID["ntfy"]
		catalogCheckString(t, "go ntfy.mode", catalogStringField(t, ntfy, "mode", "ntfy"), "installed")
		catalogCheckString(t, "go ntfy.state", catalogStringField(t, ntfy, "state", "ntfy"), "running")
		catalogCheckInt(t, "go ntfy.port", catalogIntField(t, ntfy, "port", "ntfy"), 12586)
		catalogCheckString(t, "go ntfy.portText", catalogStringField(t, ntfy, "portText", "ntfy"), "12586")
		catalogCheckInt(t, "go ntfy.default", catalogIntField(t, ntfy, "default", "ntfy"), 2586)
		catalogCheckBool(t, "go ntfy.busy", catalogBoolField(t, ntfy, "busy", "ntfy"), true)
		catalogCheckString(t, "go ntfy.url", catalogStringField(t, ntfy, "url", "ntfy"), "")
	})

	p.step("/plan: ntfy уже установлен → 409", "/plan", `{"id":"ntfy","port":12586}`, http.StatusConflict, catalogAlreadyDetail, nil)

	// ----- /domain: draft, active, устаревшая привязка, ошибки -----
	p.step("/domain: immich draft Photos", "/domain", `{"id":"immich","dns":"Photos","port":5083,"active":false}`, http.StatusOK, "", func(t *testing.T, _, goResp response) {
		catalogAssertDomain(t, goResp, "photos.kesha6.netcraze.pro", 5083, false, "go /domain draft")
	})
	p.step("/catalog: immich draft (url пуст, changed false)", "/catalog", "{}", http.StatusOK, "", func(t *testing.T, _, goResp response) {
		snap := catalogSnapshotObject(t, goResp, "go /catalog draft")
		view := catalogCheckSnapshotBasics(t, snap, "go /catalog draft", installedOrder, 6, 4, 1)
		immich := view.byID["immich"]
		catalogCheckString(t, "go immich.dns", catalogStringField(t, immich, "dns", "immich"), "photos.kesha6.netcraze.pro")
		catalogCheckString(t, "go immich.url", catalogStringField(t, immich, "url", "immich"), "")
		catalogCheckBool(t, "go immich.changed", catalogBoolField(t, immich, "changed", "immich"), false)
	})
	p.step("/domain: immich active (пробелы и регистр)", "/domain", `{"id":"immich","dns":" Photos ","port":5083,"active":true}`, http.StatusOK, "", func(t *testing.T, _, goResp response) {
		catalogAssertDomain(t, goResp, "photos.kesha6.netcraze.pro", 5083, true, "go /domain active")
	})
	p.step("/catalog: immich active (url задан)", "/catalog", "{}", http.StatusOK, "", func(t *testing.T, _, goResp response) {
		snap := catalogSnapshotObject(t, goResp, "go /catalog active")
		view := catalogCheckSnapshotBasics(t, snap, "go /catalog active", installedOrder, 6, 4, 1)
		immich := view.byID["immich"]
		catalogCheckString(t, "go immich.url", catalogStringField(t, immich, "url", "immich"), "https://photos.kesha6.netcraze.pro")
		catalogCheckBool(t, "go immich.changed", catalogBoolField(t, immich, "changed", "immich"), false)
	})

	catalogSetState(t, sides, "docker.out", catalogDockerStale)
	p.step("/catalog: порт immich изменился → changed true, url пуст", "/catalog", "{}", http.StatusOK, "", func(t *testing.T, _, goResp response) {
		snap := catalogSnapshotObject(t, goResp, "go /catalog stale")
		view := catalogCheckSnapshotBasics(t, snap, "go /catalog stale", installedOrder, 6, 4, 1)
		immich := view.byID["immich"]
		catalogCheckInt(t, "go immich.port", catalogIntField(t, immich, "port", "immich"), 5500)
		catalogCheckString(t, "go immich.url", catalogStringField(t, immich, "url", "immich"), "")
		catalogCheckBool(t, "go immich.changed", catalogBoolField(t, immich, "changed", "immich"), true)
	})
	p.step("/domain: immich active со старым портом → 409", "/domain", `{"id":"immich","dns":"photos","port":5083,"active":true}`, http.StatusConflict, catalogPortBusyDetail, nil)
	catalogSetState(t, sides, "docker.out", catalogDockerInitial)
	p.step("/catalog: порт immich вернулся → url снова задан", "/catalog", "{}", http.StatusOK, "", func(t *testing.T, _, goResp response) {
		snap := catalogSnapshotObject(t, goResp, "go /catalog restored")
		view := catalogCheckSnapshotBasics(t, snap, "go /catalog restored", installedOrder, 6, 4, 1)
		immich := view.byID["immich"]
		catalogCheckInt(t, "go immich.port", catalogIntField(t, immich, "port", "immich"), 5083)
		catalogCheckString(t, "go immich.url", catalogStringField(t, immich, "url", "immich"), "https://photos.kesha6.netcraze.pro")
		catalogCheckBool(t, "go immich.changed", catalogBoolField(t, immich, "changed", "immich"), false)
	})
	p.step("/domain: immich своё имя повторно → 200", "/domain", `{"id":"immich","dns":"photos","port":5083,"active":true}`, http.StatusOK, "", func(t *testing.T, _, goResp response) {
		catalogAssertDomain(t, goResp, "photos.kesha6.netcraze.pro", 5083, true, "go /domain own")
	})

	p.step("/domain: ntfy draft notes без port", "/domain", `{"id":"ntfy","dns":"notes","active":false}`, http.StatusOK, "", func(t *testing.T, _, goResp response) {
		catalogAssertDomain(t, goResp, "notes.kesha6.netcraze.pro", 12586, false, "go /domain ntfy draft")
	})
	p.step("/catalog: ntfy draft (url пуст)", "/catalog", "{}", http.StatusOK, "", func(t *testing.T, _, goResp response) {
		snap := catalogSnapshotObject(t, goResp, "go /catalog ntfy draft")
		view := catalogCheckSnapshotBasics(t, snap, "go /catalog ntfy draft", installedOrder, 6, 4, 1)
		ntfy := view.byID["ntfy"]
		catalogCheckString(t, "go ntfy.dns", catalogStringField(t, ntfy, "dns", "ntfy"), "notes.kesha6.netcraze.pro")
		catalogCheckString(t, "go ntfy.url", catalogStringField(t, ntfy, "url", "ntfy"), "")
		catalogCheckInt(t, "go ntfy.port", catalogIntField(t, ntfy, "port", "ntfy"), 12586)
	})
	p.step("/domain: ntfy active notes 12586", "/domain", `{"id":"ntfy","dns":"notes","port":12586,"active":true}`, http.StatusOK, "", func(t *testing.T, _, goResp response) {
		catalogAssertDomain(t, goResp, "notes.kesha6.netcraze.pro", 12586, true, "go /domain ntfy active")
	})
	p.step("/catalog: ntfy active (url задан)", "/catalog", "{}", http.StatusOK, "", func(t *testing.T, _, goResp response) {
		snap := catalogSnapshotObject(t, goResp, "go /catalog ntfy active")
		view := catalogCheckSnapshotBasics(t, snap, "go /catalog ntfy active", installedOrder, 6, 4, 1)
		ntfy := view.byID["ntfy"]
		catalogCheckString(t, "go ntfy.url", catalogStringField(t, ntfy, "url", "ntfy"), "https://notes.kesha6.netcraze.pro")
		catalogCheckBool(t, "go ntfy.changed", catalogBoolField(t, ntfy, "changed", "ntfy"), false)
	})

	p.step("/domain: miniflux полное имя в зоне + регистр/пробелы", "/domain", `{"id":"miniflux","dns":" Reader.KESHA6.netcraze.pro ","port":0,"active":false}`, http.StatusOK, "", func(t *testing.T, _, goResp response) {
		catalogAssertDomain(t, goResp, "reader.kesha6.netcraze.pro", 0, false, "go /domain miniflux")
	})
	p.step("/domain: navidrome draft music", "/domain", `{"id":"navidrome","dns":"music","port":0,"active":false}`, http.StatusOK, "", func(t *testing.T, _, goResp response) {
		catalogAssertDomain(t, goResp, "music.kesha6.netcraze.pro", 0, false, "go /domain navidrome draft")
	})
	p.step("/domain: navidrome active без порта → 409", "/domain", `{"id":"navidrome","dns":"music","port":0,"active":true}`, http.StatusConflict, catalogPortBusyDetail, nil)
	p.step("/domain: ntfy active чужой порт → 409", "/domain", `{"id":"ntfy","dns":"notes","port":9999,"active":true}`, http.StatusConflict, catalogPortBusyDetail, nil)
	p.step("/domain: ntfy active порт строкой → 409", "/domain", `{"id":"ntfy","dns":"notes","port":"12586","active":true}`, http.StatusConflict, catalogPortBusyDetail, nil)

	domainErrors := []struct {
		label  string
		body   string
		status int
		detail string
	}{
		{"неизвестное приложение", `{"id":"nope","dns":"x","port":0,"active":false}`, http.StatusConflict, catalogNoAppDetail},
		{"id число", `{"id":5,"dns":"x","port":0,"active":false}`, http.StatusConflict, catalogNoAppDetail},
		{"id список", `{"id":[],"dns":"x","port":0,"active":false}`, http.StatusServiceUnavailable, catalogUnavailableDetail},
		{"id объект", `{"id":{},"dns":"x","port":0,"active":false}`, http.StatusServiceUnavailable, catalogUnavailableDetail},
		{"дубль photos (immich)", `{"id":"miniflux","dns":"photos","port":0,"active":false}`, http.StatusConflict, catalogDuplicateDetail},
		{"дубль kesha (INITIAL homarr)", `{"id":"ntfy","dns":"kesha","port":12586,"active":false}`, http.StatusConflict, catalogDuplicateDetail},
		{"дубль music по полному имени", `{"id":"ntfy","dns":"music.kesha6.netcraze.pro","port":12586,"active":false}`, http.StatusConflict, catalogDuplicateDetail},
		{"нет dns", `{"id":"ntfy","active":false}`, http.StatusServiceUnavailable, catalogUnavailableDetail},
		{"нет active", `{"id":"ntfy","dns":"fresh"}`, http.StatusServiceUnavailable, catalogUnavailableDetail},
		{"тело []", `[]`, http.StatusServiceUnavailable, catalogUnavailableDetail},
		{"тело null", `null`, http.StatusServiceUnavailable, catalogUnavailableDetail},
	}
	for _, tc := range domainErrors {
		p.step("/domain: "+tc.label, "/domain", tc.body, tc.status, tc.detail, nil)
	}
	for _, dns := range []string{"bad.xyz", "evil/x", "-one", "bad@kesha6.netcraze.pro", "<img>", "one-", "", strings.Repeat("a", 64)} {
		bodyObj := map[string]any{"id": "ntfy", "dns": dns, "port": 12586, "active": false}
		raw, err := json.Marshal(bodyObj)
		if err != nil {
			t.Fatalf("json.Marshal dns %q: %v", dns, err)
		}
		p.step(fmt.Sprintf("/domain: метка %q недопустима", dns), "/domain", string(raw), http.StatusConflict, catalogLabelDetail, nil)
	}
	p.step("/domain: portainer draft admin (без port)", "/domain", `{"id":"portainer","dns":"admin","active":false}`, http.StatusOK, "", func(t *testing.T, _, goResp response) {
		catalogAssertDomain(t, goResp, "admin.kesha6.netcraze.pro", 0, false, "go /domain portainer")
	})
	p.step("/domain: portainer active без порта → 409", "/domain", `{"id":"portainer","dns":"admin","port":0,"active":true}`, http.StatusConflict, catalogPortBusyDetail, nil)

	// ----- Финал: /job и /catalog -----
	p.step("/job: финальное задание done", "/job", "{}", http.StatusOK, "", func(t *testing.T, _, goResp response) {
		job := catalogJobObject(t, goResp, "go /job final")
		catalogAssertJob(t, job, "ntfy", "done", catalogJobDoneMessage, "go /job final")
	})
	p.step("/catalog: финальный снимок", "/catalog", "{}", http.StatusOK, "", func(t *testing.T, _, goResp response) {
		snap := catalogSnapshotObject(t, goResp, "go /catalog final")
		view := catalogCheckSnapshotBasics(t, snap, "go /catalog final", installedOrder, 6, 4, 1)
		catalogCheckNullField(t, snap, "plan", "go /catalog final")
		job := catalogJobObject(t, goResp, "go /catalog final")
		catalogAssertJob(t, job, "ntfy", "done", catalogJobDoneMessage, "go /catalog final")

		immich := view.byID["immich"]
		catalogCheckString(t, "go immich.dns", catalogStringField(t, immich, "dns", "immich"), "photos.kesha6.netcraze.pro")
		catalogCheckString(t, "go immich.url", catalogStringField(t, immich, "url", "immich"), "https://photos.kesha6.netcraze.pro")
		catalogCheckBool(t, "go immich.changed", catalogBoolField(t, immich, "changed", "immich"), false)

		ntfy := view.byID["ntfy"]
		catalogCheckString(t, "go ntfy.dns", catalogStringField(t, ntfy, "dns", "ntfy"), "notes.kesha6.netcraze.pro")
		catalogCheckString(t, "go ntfy.url", catalogStringField(t, ntfy, "url", "ntfy"), "https://notes.kesha6.netcraze.pro")
		catalogCheckInt(t, "go ntfy.port", catalogIntField(t, ntfy, "port", "ntfy"), 12586)

		navidrome := view.byID["navidrome"]
		catalogCheckString(t, "go navidrome.dns", catalogStringField(t, navidrome, "dns", "navidrome"), "music.kesha6.netcraze.pro")
		catalogCheckString(t, "go navidrome.url", catalogStringField(t, navidrome, "url", "navidrome"), "")

		miniflux := view.byID["miniflux"]
		catalogCheckString(t, "go miniflux.dns", catalogStringField(t, miniflux, "dns", "miniflux"), "reader.kesha6.netcraze.pro")
		catalogCheckString(t, "go miniflux.url", catalogStringField(t, miniflux, "url", "miniflux"), "")

		portainer := view.byID["portainer"]
		catalogCheckString(t, "go portainer.mode", catalogStringField(t, portainer, "mode", "portainer"), "manual")
		catalogCheckString(t, "go portainer.dns", catalogStringField(t, portainer, "dns", "portainer"), "admin.kesha6.netcraze.pro")

		omni := view.byID["omni"]
		catalogCheckString(t, "go omni.dns", catalogStringField(t, omni, "dns", "omni"), "omni.kesha6.netcraze.pro")
		catalogCheckString(t, "go omni.url", catalogStringField(t, omni, "url", "omni"), "")
	})

	// ----- Журналы вызовов self-host шима и файлы состояния -----
	t.Run("журналы вызовов self-host совпадают", func(t *testing.T) {
		pyLog, err := os.ReadFile(filepath.Join(pyState, "selfhost.calls"))
		if err != nil {
			t.Fatalf("python selfhost.calls: %v", err)
		}
		goLog, err := os.ReadFile(filepath.Join(goState, "selfhost.calls"))
		if err != nil {
			t.Fatalf("go selfhost.calls: %v", err)
		}
		if !bytes.Equal(pyLog, goLog) {
			t.Errorf("журналы вызовов self-host различаются:\npython:\n%s\ngo:\n%s", pyLog, goLog)
		}
		wantInstall := "install ntfy --exposure lan --set ntfy.port=12586 --json --yes\n"
		if !strings.Contains(string(goLog), wantInstall) {
			t.Errorf("в журнале go нет строки %q", wantInstall)
		}
		if !strings.Contains(string(goLog), "doctor ntfy --set ntfy.port=12586 --json\n") {
			t.Errorf("в журнале go нет вызова doctor с --set ntfy.port=12586")
		}
		if !strings.HasPrefix(string(goLog), "apps list --json\n") {
			t.Errorf("журнал go не начинается с apps list --json: %q", snippet(goLog))
		}
	})

	t.Run("файлы состояния эквивалентны семантически", func(t *testing.T) {
		for _, name := range []string{"catalog-job.json", "catalog-domains.json"} {
			pyRaw, err := os.ReadFile(filepath.Join(pyHome, name))
			if err != nil {
				t.Errorf("python %s: %v", name, err)
				continue
			}
			goRaw, err := os.ReadFile(filepath.Join(goHome, name))
			if err != nil {
				t.Errorf("go %s: %v", name, err)
				continue
			}
			normPy := catalogNormalizeJSON(t, "python "+name, pyRaw)
			normGo := catalogNormalizeJSON(t, "go "+name, goRaw)
			if !bytes.Equal(normPy, normGo) {
				t.Errorf("%s: JSON различаются:\npython=%s\ngo=%s", name, normPy, normGo)
			}
			compareJSONBodies(t, normPy, normGo, nil, nil)
		}
		for _, tmp := range []string{"catalog-job.tmp", "catalog-domains.tmp"} {
			for _, side := range sides {
				if _, err := os.Stat(filepath.Join(side.home, tmp)); err == nil {
					t.Errorf("%s: временный файл %s остался после переименования", side.name, tmp)
				}
			}
		}
	})

	t.Logf("home-catalog parity: %d HTTP-кейсов + журналы вызовов и файлы состояния", p.cases)
}

// snapshotPlanRaw достаёт сырое значение поля plan из снимка /catalog.
func snapshotPlanRaw(t *testing.T, snap map[string]any) any {
	t.Helper()
	value, ok := snap["plan"]
	if !ok {
		t.Fatal("в снимке нет ключа plan")
	}
	return value
}

// catalogAssertPlanObject разбирает /plan-ответ как объект плана.
func catalogAssertPlanObject(t *testing.T, r response) map[string]any {
	t.Helper()
	return catalogObject(t, r.body, "ответ /plan")
}
