package parity

// Инфраструктура дифференциальной сверки lab-bridge (Task 29): PATH-шимы
// (systemctl, journalctl, ping, ip, getent, ps, ssh, sudo), окружение и
// фикстуры состояния для Python-эталона и Go-бинаря, фейковые OmniRoute и
// model-серверы, нормализующий прокси для волатильных полей ответов
// (job_id/job, started/finished/time, expires/until/remaining/remaining_text,
// age_hours, dns.ms, rx/tx_mbps, text).
//
// Шимы — тонкие shell-обёртки над общим Python-диспетчером (bridgeShimScript),
// возвращающим детерминированный вывод по argv. Состояние переключателей
// модулей хранится в SHIM_STATE_DIR (отдельный каталог у Python и Go, как и
// LAB_STATE_DIR), поэтому серверы независимы, но получают одинаковые ответы
// на одинаковую последовательность запросов.

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

var (
	bridgeReadToken    = strings.Repeat("r", 48)
	bridgeControlToken = strings.Repeat("c", 48)
)

// bridgeShimScript — диспетчер PATH-шимов. argv: <tool> <args...>.
// Внешние команды, которые запускает lab_bridge.py и internal/bridge:
//
//	systemctl show -p ... <unit> | show -p NextElapseUSecRealtime --value <unit>
//	ps -o etimes= -p <pid>
//	journalctl -u <unit> -n N -o cat --no-pager
//	ping -c 1 -W 2 <host> | ping -n -c 3 -W 1 <host>
//	ip route show default | ip neigh show
//	getent hosts ya.ru
//	ssh -i ... <user>@<host> hostname
//	sudo -n -u debian /usr/bin/cat <path>
//	sudo -n /usr/bin/cat <path>
//	sudo -n /usr/bin/systemctl <action> <unit>  (пауза 0.2 с — как реальный
//	    systemctl, чтобы ответ 202 всегда был state=running в обоих серверах)
//	sudo -n <UPDATES_DIR>/module-status.sh | module.sh <name> <action>
//	sudo -n <UPDATES_DIR>/update-<target>.sh    (пауза 0.2 с)
const bridgeShimScript = `import json
import os
import sys
import time

tool = sys.argv[1]
args = sys.argv[2:]
state_dir = os.environ.get("SHIM_STATE_DIR", "")


def emit(text="", code=0, err=""):
    if text:
        sys.stdout.write(text)
        sys.stdout.flush()
    if err:
        sys.stderr.write(err)
        sys.stderr.flush()
    sys.exit(code)


if tool == "systemctl":
    if len(args) >= 2 and args[0] == "show":
        if "--value" in args:
            unit = args[-1]
            if unit == "weekbackup-local.timer":
                emit("Sun 2026-12-27 03:00:00 UTC\n")
            if unit == "weekbackup-cloud.timer":
                emit("Sun 2026-12-27 04:30:00 UTC\n")
            emit("\n")
        unit = args[-1]
        table = {
            "hermes-gateway.service": [
                "ActiveState=active", "SubState=running", "MainPID=1234", "NRestarts=2",
                "UnitFileState=enabled", "ActiveEnterTimestamp=Thu 2026-12-25 09:00:00 UTC",
                "Result=success", "ExecMainStatus=0",
            ],
            "omniroute.service": [
                "ActiveState=active", "SubState=running", "MainPID=2345", "NRestarts=0",
                "UnitFileState=enabled", "Result=success", "ExecMainStatus=0",
            ],
            "homeapp.service": [
                "ActiveState=active", "SubState=running", "MainPID=3456", "NRestarts=1",
                "UnitFileState=enabled", "Result=success", "ExecMainStatus=0",
            ],
            "home-service.service": [
                "ActiveState=inactive", "SubState=dead", "MainPID=0", "NRestarts=0",
                "UnitFileState=disabled", "Result=", "ExecMainStatus=0",
            ],
            "weekbackup-web.service": [
                "ActiveState=active", "SubState=running", "MainPID=4567", "NRestarts=0",
                "UnitFileState=enabled", "Result=success", "ExecMainStatus=0",
            ],
            "weekbackup-local.service": [
                "ActiveState=inactive", "SubState=dead", "MainPID=0", "NRestarts=0",
                "UnitFileState=static", "Result=success", "ExecMainStatus=0",
            ],
            "weekbackup-cloud.service": [
                "ActiveState=failed", "SubState=failed", "MainPID=0", "NRestarts=3",
                "UnitFileState=enabled", "Result=exit-code", "ExecMainStatus=1",
            ],
            "weekbackup-verify.service": [
                "ActiveState=inactive", "SubState=dead", "MainPID=0", "NRestarts=0",
                "UnitFileState=static", "Result=", "ExecMainStatus=0",
            ],
            "weekbackup-local.timer": [
                "ActiveState=active", "SubState=waiting", "MainPID=0", "NRestarts=0",
                "UnitFileState=enabled", "Result=success", "ExecMainStatus=0",
            ],
            "weekbackup-cloud.timer": [
                "ActiveState=active", "SubState=waiting", "MainPID=0", "NRestarts=0",
                "UnitFileState=enabled", "Result=success", "ExecMainStatus=0",
            ],
            "tg-shell.service": [
                "ActiveState=inactive", "SubState=dead", "MainPID=0", "NRestarts=0",
                "UnitFileState=disabled", "Result=success", "ExecMainStatus=0",
            ],
            "xray.service": [
                "ActiveState=active", "SubState=running", "MainPID=5678", "NRestarts=0",
                "UnitFileState=enabled", "Result=success", "ExecMainStatus=0",
            ],
            "xray-lan-guard.service": [
                "ActiveState=active", "SubState=exited", "MainPID=0", "NRestarts=0",
                "UnitFileState=enabled", "Result=success", "ExecMainStatus=0",
            ],
        }
        lines = table.get(unit, [])
        emit("\n".join(lines) + ("\n" if lines else ""))
    emit("", 1)

if tool == "ps":
    pid = args[-1] if args else ""
    table = {
        "1234": "7384\n",
        "2345": "3600\n",
        "3456": "59\n",
        "4567": "7200\n",
        "5678": "86399\n",
    }
    if pid in table:
        emit(table[pid])
    emit("", 1)

if tool == "journalctl":
    unit = ""
    if "-u" in args:
        unit = args[args.index("-u") + 1]
    logs = {
        "hermes-gateway.service": (
            "2026-12-25 10:00:00 gateway started\n"
            "2026-12-25 10:00:01 config api_key=parity-log-secret loaded\n"
            "\n"
            "2026-12-25 10:00:02 request Authorization: Bearer parity.bearer-token accepted\n"
            "2026-12-25 10:00:03 " + "ж" * 510 + " end\n"
            "2026-12-25 10:00:04 готово\n"
        ),
        "weekbackup-local.service": (
            "2026-12-25 02:00:00 local backup started\n"
            "2026-12-25 02:00:01 local snapshot ok token=parity-local-secret\n"
        ),
        "weekbackup-cloud.service": (
            "2026-12-25 03:00:00 cloud backup started\n"
            "2026-12-25 03:00:01 token=parity-cloud-secret uploading\n"
            "2026-12-25 03:00:02 cloud verify step\n"
            "2026-12-25 03:00:03 cloud backup ok " + "д" * 240 + " token=parity-cloud-secret\n"
        ),
    }
    if unit in logs:
        emit(logs[unit])
    emit("")

if tool == "ping":
    host = args[-1] if args else ""
    if host == "192.168.1.64":
        emit("PING 192.168.1.64 56(84) bytes of data.\n1 packets transmitted, 1 received, 0% packet loss, time 0ms\nrtt min/avg/max/mdev = 0.100/0.200/0.300/0.000 ms\n")
    if host == "192.168.1.1":
        emit("PING 192.168.1.1 56(84) bytes of data.\n3 packets transmitted, 3 received, 0% packet loss, time 2003ms\nrtt min/avg/max/mdev = 1.234/12.34/20.000/1.000 ms\n")
    if host == "1.1.1.1":
        emit("PING 1.1.1.1 56(84) bytes of data.\n3 packets transmitted, 2 received, 33.3% packet loss, time 2001ms\nrtt min/avg/max/mdev = 10.000/25.04/30.000/2.000 ms\n")
    emit("", 1)

if tool == "ip":
    if args[:2] == ["route", "show"]:
        emit("default via 192.168.1.1 dev eth0 proto dhcp src 192.168.1.100 metric 100\n")
    if args[:1] == ["neigh"]:
        emit(
            "192.168.1.10 dev eth0 lladdr aa:bb:cc:dd:ee:10 REACHABLE\n"
            "192.168.1.2 dev eth0 lladdr aa:bb:cc:dd:ee:02 STALE\n"
            "192.168.1.4 lladdr aa:bb:cc:dd:ee:04 DELAY\n"
            "10.0.0.9 dev eth1 lladdr aa:bb:cc:dd:ee:09 REACHABLE\n"
            "fe80::1 dev eth0 lladdr aa:bb:cc:dd:ee:01 router REACHABLE\n"
            "192.168.1.3 dev eth0 FAILED\n"
        )
    emit("\n")

if tool == "getent":
    if args == ["hosts", "ya.ru"]:
        emit("93.184.216.34      ya.ru\n")
    emit("", 1)

if tool == "ssh":
    emit("basalt\n")

if tool == "sudo":
    rest = list(args)
    if rest[:1] == ["-n"]:
        rest = rest[1:]
    if rest[:2] == ["-u", "debian"]:
        rest = rest[2:]
        if rest[:1] == ["/usr/bin/cat"]:
            path = rest[1] if len(rest) > 1 else ""
            if path == "/home/debian/.hermes/gateway_state.json":
                emit(json.dumps({
                    "code_version": "1.2.3",
                    "served_profiles": ["prog", "default"],
                    "active_agents": 3,
                    "gateway_state": "running",
                    "updated_at": "2026-12-25T10:00:00Z",
                }, ensure_ascii=False) + "\n")
            if path == "/home/debian/.omniroute/.env":
                emit('INITIAL_PASSWORD="parity-omni-password"\nOTHER=1\n')
            emit("", 1)
        emit("", 1)
    if rest[:1] == ["/usr/bin/cat"]:
        path = rest[1] if len(rest) > 1 else ""
        if path == "/mnt/backup-hdd/service-backups/last-success.txt":
            emit("2026-12-25T06:00:00\n")
        if path == "/etc/weekbackup/.env":
            emit("CLOUD_PROVIDER=yandex\nARCHIVE_PASSWORD=parity-archive-password\nYANDEX_TOKEN=parity-yandex-token\n")
        emit("", 1)
    if rest[:1] == ["/usr/bin/systemctl"]:
        action = rest[1] if len(rest) > 1 else ""
        unit = rest[2] if len(rest) > 2 else ""
        time.sleep(0.2)
        if unit == "omniroute.service" and action == "restart":
            emit("", 5, "Job for omniroute.service failed: token=parity-systemctl-secret\n")
        emit("")
    base = os.path.basename(rest[0]) if rest else ""
    if base == "module-status.sh":
        state_path = os.path.join(state_dir, "modules_state.json")
        with open(state_path, encoding="utf-8") as fh:
            state = json.load(fh)
        emit(json.dumps(state, ensure_ascii=False, separators=(",", ":"), sort_keys=True))
    if base == "module.sh":
        name = rest[1]
        action = rest[2]
        if name == "music" and action == "on":
            emit("", 3, "cannot enable music: token=parity-module-secret\n")
        state_path = os.path.join(state_dir, "modules_state.json")
        with open(state_path, encoding="utf-8") as fh:
            state = json.load(fh)
        state[name] = (action == "on")
        tmp = state_path + ".tmp"
        with open(tmp, "w", encoding="utf-8") as fh:
            json.dump(state, fh, ensure_ascii=False, separators=(",", ":"), sort_keys=True)
        os.replace(tmp, state_path)
        emit(name + " " + action + " ok\n")
    if base.startswith("update-") and base.endswith(".sh"):
        target = base[len("update-"):-len(".sh")]
        time.sleep(0.2)
        if target == "hub":
            emit("update hub ok token=parity-update-secret\n")
        if target == "homarr":
            emit("", 3, "homarr update failed token=parity-homarr-secret\n")
        if target == "immich":
            emit("immich " + "я" * 420 + " token=parity-immich-secret\n")
        if target == "homeapp":
            emit("homeapp updated\n")
        emit("", 1)
    emit("", 1)

emit("unknown shim tool: " + tool, 1)
`

var bridgeShimTools = []string{"systemctl", "journalctl", "ping", "ip", "getent", "ps", "ssh", "sudo"}

func bridgeShellQuote(text string) string {
	return "'" + strings.ReplaceAll(text, "'", `'\''`) + "'"
}

// bridgeWriteShims создаёт каталог PATH-шимов: bridge_shim.py и обёртки на
// каждый инструмент (#!/bin/sh + exec /usr/bin/python3 bridge_shim.py <tool>).
func bridgeWriteShims(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("каталог шимов %s: %v", dir, err)
	}
	python := "/usr/bin/python3"
	if info, err := os.Stat(python); err != nil || info.IsDir() {
		found, lookErr := exec.LookPath("python3")
		if lookErr != nil {
			t.Fatalf("python3 для шимов не найден: %v", lookErr)
		}
		python = found
	}
	shimPath := filepath.Join(dir, "bridge_shim.py")
	if err := os.WriteFile(shimPath, []byte(bridgeShimScript), 0o644); err != nil {
		t.Fatalf("запись bridge_shim.py: %v", err)
	}
	for _, tool := range bridgeShimTools {
		script := "#!/bin/sh\nexec " + bridgeShellQuote(python) + " " + bridgeShellQuote(shimPath) + " " + tool + " \"$@\"\n"
		path := filepath.Join(dir, tool)
		if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
			t.Fatalf("запись шима %s: %v", tool, err)
		}
		if err := os.Chmod(path, 0o755); err != nil {
			t.Fatalf("chmod шима %s: %v", tool, err)
		}
	}
}

const (
	bridgeUpdatesFixture = `{"last":{"homarr":{"state":"done","exit":0,"time":1766700000.5,"text":"25.12 10:00","job":"abcdef123456","tail":"ok"}},"fix":{"target":"hub","run_id":"run-seed","state":"running","started":4102444800,"job":"seedjob0001"}}`
	bridgeModulesFixture = `{"modules":{"hub":{"expires":4102444800,"set_at":1766700000},"orbit":{"expires":4102444800.5,"set_at":1766700000.5},"bogus":{"expires":1},"music":{"expires":"bad"},"immich":{"expires":5}}}`
	bridgeModulesState   = `{"hub":true,"orbit":true,"omniroute":false,"hermes":true,"nextcloud":false,"docmost":true,"music":false}`
)

// bridgeWriteStateFixtures создаёт одинаковые LAB_STATE_DIR для Python и Go:
// updates.json (последний запуск homarr + активный fix-воркер с будущим
// started, чтобы POST /updates/hub/fix давал детерминированный 409) и
// modules.json (целочисленный expires у hub — проверка вида float, дробный у
// orbit, посторонние/битые записи игнорируются).
func bridgeWriteStateFixtures(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("каталог состояния %s: %v", dir, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "updates.json"), []byte(bridgeUpdatesFixture), 0o644); err != nil {
		t.Fatalf("updates.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "modules.json"), []byte(bridgeModulesFixture), 0o644); err != nil {
		t.Fatalf("modules.json: %v", err)
	}
}

// bridgeWriteShimState — начальное состояние module-status.sh (отдельно для
// каждого сервера через SHIM_STATE_DIR).
func bridgeWriteShimState(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("каталог состояния шимов %s: %v", dir, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "modules_state.json"), []byte(bridgeModulesState), 0o644); err != nil {
		t.Fatalf("modules_state.json: %v", err)
	}
}

type bridgeEnvParams struct {
	shimDir      string
	stateDir     string
	shimStateDir string
	updatesDir   string
	sshKey       string
	knownHosts   string
	omniURL      string
	modelURL     string
	port         int
}

// bridgeServerEnv — окружение сервера: одинаковое для Python и Go, кроме
// порта/каталога состояния/каталога состояния шимов (у каждого свои) и
// PORT+PYTHON* (нужны StartPython/интерпретатору).
func bridgeServerEnv(params bridgeEnvParams, python bool) []string {
	home := os.Getenv("HOME")
	if home == "" {
		home = "/tmp"
	}
	env := []string{
		"HOME=" + home,
		"LANG=C.UTF-8",
		"PATH=" + params.shimDir + ":/usr/local/bin:/usr/bin:/bin",
		"TZ=Europe/Istanbul",
		"LAB_HOST=127.0.0.1",
		"LAB_PORT=" + strconv.Itoa(params.port),
		"LAB_STATE_DIR=" + params.stateDir,
		"LAB_TOKEN_READ=" + bridgeReadToken,
		"LAB_TOKEN_CONTROL=" + bridgeControlToken,
		"SHIM_STATE_DIR=" + params.shimStateDir,
		"OMNI_URL=" + params.omniURL,
		"UPDATES_DIR=" + params.updatesDir,
		"LOCAL_AI_HOST=192.168.1.64",
		"LOCAL_AI_MAC=aa:bb:cc:dd:ee:ff",
		"LOCAL_AI_WOL_TIMEOUT=180",
		"LOCAL_AI_SSH_KEY=" + params.sshKey,
		"LOCAL_AI_SSH_USER=debian",
		"LOCAL_AI_KNOWN_HOSTS=" + params.knownHosts,
		"LOCAL_AI_MODEL_URL=" + params.modelURL + "/v1/models",
		"LOCAL_AI_MODEL_ALIAS=qwen2",
	}
	if python {
		env = append(env,
			"PORT="+strconv.Itoa(params.port),
			"PYTHONDONTWRITEBYTECODE=1",
			"PYTHONUNBUFFERED=1",
		)
	}
	return env
}

// bridgeBuildGoBinary собирает cmd/lab-bridge во временный бинарь
// (CGO_ENABLED=0, GOTOOLCHAIN=local; go — из runtime.GOROOT()).
func bridgeBuildGoBinary(t *testing.T, repoRoot string) string {
	t.Helper()
	goBinary := filepath.Join(runtime.GOROOT(), "bin", "go")
	if info, err := os.Stat(goBinary); err != nil || info.IsDir() {
		t.Fatalf("go из runtime.GOROOT() (%s) недоступен: %v", goBinary, err)
	}
	out := filepath.Join(t.TempDir(), "lab-bridge")
	cmd := exec.Command(goBinary, "build", "-o", out, "./cmd/lab-bridge")
	cmd.Dir = repoRoot
	cmd.Env = bridgeReplaceEnv(os.Environ(), map[string]string{
		"CGO_ENABLED": "0",
		"GOTOOLCHAIN": "local",
	})
	var stderr limitedBuffer
	cmd.Stdout = io.Discard
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("сборка lab-bridge: %v\n%s", err, stderr.String())
	}
	return out
}

// bridgeReplaceEnv возвращает копию env с заменой/добавлением ключей.
func bridgeReplaceEnv(env []string, overrides map[string]string) []string {
	out := make([]string, 0, len(env)+len(overrides))
	for _, item := range env {
		key := item
		if idx := strings.IndexByte(item, '='); idx >= 0 {
			key = item[:idx]
		}
		if _, replaced := overrides[key]; replaced {
			continue
		}
		out = append(out, item)
	}
	for key, value := range overrides {
		out = append(out, key+"="+value)
	}
	return out
}

// bridgeStartGoBinary запускает Go-бинарь lab-bridge с env в dir и ждёт
// готовности TCP на 127.0.0.1:<port> (аналог StartPython для Go-бинаря).
func bridgeStartGoBinary(t *testing.T, binary string, port int, env []string, dir string) *Server {
	t.Helper()
	cmd := exec.Command(binary)
	cmd.Dir = dir
	cmd.Env = env
	stderr := &limitedBuffer{limit: 64 << 10}
	cmd.Stdout = io.Discard
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("StartGoBinary: запуск %s: %v", binary, err)
	}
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

	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	deadline := time.Now().Add(30 * time.Second)
	for {
		select {
		case err := <-done:
			t.Fatalf("StartGoBinary: процесс завершился до готовности (%v)\nstderr:\n%s", err, stderr.String())
		default:
		}
		conn, err := net.DialTimeout("tcp", address, 200*time.Millisecond)
		if err == nil {
			conn.Close()
			return &Server{BaseURL: "http://" + address, Close: closeFn}
		}
		if time.Now().After(deadline) {
			closeFn()
			t.Fatalf("StartGoBinary: сервер не поднялся на %s за 30 с\nstderr:\n%s", address, stderr.String())
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// bridgeStartFakeOmni — фейковый OmniRoute: логин по паролю из
// /home/debian/.omniroute/.env, cookie auth_token=parity-session, health,
// usage (ok_pct=100 — целочисленный float), providers, combos, keys,
// logs/console, создание/удаление ключей. Статистики нет — ответы
// детерминированы и одинаковы для обоих серверов.
func bridgeStartFakeOmni(t *testing.T) string {
	t.Helper()
	const (
		sessionCookie = "auth_token=parity-session"
		password      = "parity-omni-password"
		keyID         = "11111111-2222-3333-4444-555555555555"
	)
	writeJSON := func(w http.ResponseWriter, status int, body any) {
		raw, err := json.Marshal(body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(raw)
	}
	requireAuth := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !strings.Contains(r.Header.Get("Cookie"), sessionCookie) {
				writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
				return
			}
			next(w, r)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/auth/login", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method"})
			return
		}
		var payload struct {
			Password string `json:"password"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "bad body"})
			return
		}
		if payload.Password != password {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "bad password"})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Set-Cookie", sessionCookie+"; Path=/; HttpOnly")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	})
	mux.HandleFunc("/api/monitoring/health", requireAuth(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"status": "ok",
			"system": map[string]any{"version": "1.2.3", "uptime": 3600.4},
		})
	}))
	mux.HandleFunc("/api/usage/analytics", requireAuth(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"summary": map[string]any{
				"totalRequests":  100,
				"totalTokens":    2000,
				"totalCost":      1.5,
				"successRatePct": 100,
				"fallbackCount":  0,
			},
		})
	}))
	mux.HandleFunc("/api/providers", requireAuth(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"connections": []any{
				map[string]any{
					"id": "c1", "name": "Provider One", "provider": "openai",
					"isActive": true, "testStatus": "ok",
					"providerSpecificData": map[string]any{"baseUrl": "https://api.example/v1"},
				},
				map[string]any{
					"id": "c2", "name": "Provider Two", "provider": "anthropic",
					"isActive": false, "testStatus": nil,
				},
			},
		})
	}))
	mux.HandleFunc("/api/combos", requireAuth(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"combos": []any{
				map[string]any{
					"id": "cb1", "name": "Combo One", "strategy": "round-robin",
					"models": []any{"m1", "m2"}, "isActive": true,
				},
				map[string]any{
					"id": "cb2", "name": "Combo Two", "strategy": "priority",
					"models": []any{}, "isActive": false,
				},
				map[string]any{
					"id": "cb3", "name": "Combo Three", "strategy": "",
					"routingStrategy": "fallback", "models": []any{"m3"},
				},
			},
		})
	}))
	mux.HandleFunc("/api/keys", requireAuth(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, http.StatusOK, map[string]any{
				"keys": []any{
					map[string]any{
						"id": "k1", "name": "Key One", "allowedModels": []any{"m1"},
						"noLog": true, "createdAt": "2026-12-20T10:00:00Z",
					},
				},
			})
		case http.MethodPost:
			var payload struct {
				Name string `json:"name"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "bad body"})
				return
			}
			if payload.Name == "boom" {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "boom"})
				return
			}
			writeJSON(w, http.StatusCreated, map[string]any{
				"id": keyID, "name": payload.Name, "key": "sk-parity-new-key-0001",
			})
		default:
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method"})
		}
	}))
	mux.HandleFunc("/api/keys/", requireAuth(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method"})
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/api/keys/")
		if id != keyID {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))
	mux.HandleFunc("/api/logs/console", requireAuth(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, []any{
			map[string]any{
				"timestamp": "2026-12-20T10:11:12.123Z", "level": "error",
				"component": "router", "message": "upstream failed token=parity-omni-secret",
			},
			map[string]any{
				"timestamp": "2026-12-20T10:12:00Z", "level": "WARN",
				"component": "auth", "message": "slow response Bearer abc.def-ghi",
			},
			map[string]any{
				"timestamp": "2026-12-20T10:13:00Z", "level": "info",
				"component": "router", "message": "ignored info line",
			},
			map[string]any{
				"timestamp": "2026-12-20T10:14:00Z", "level": "warning",
				"component": "abcdefghijklmnopqrstuvwxyz0123",
				"message":   strings.Repeat("m", 250),
			},
			map[string]any{
				"timestamp": "2026-12-20T10:15:00Z", "level": "debug",
				"component": "router", "message": "debug line",
			},
		})
	}))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server.URL
}

// bridgeStartFakeModel — фейковый LM Studio /v1/models: список с qwen2
// (LOCAL_AI_MODEL_ALIAS=qwen2) → model_ready() == true.
func bridgeStartFakeModel(t *testing.T) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"data":[{"id":"qwen2"},{"id":"other"}]}`))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server.URL
}

// bridgeVolatileKeys — ключи JSON, значения которых зависят от момента
// запроса или случайны: маскируются нормализующим прокси одинаково для обоих
// серверов с сохранением вида числа (int/float) и длины строки (кроме
// remaining_text, где длина зависит от тайминга).
var bridgeVolatileKeys = map[string]bool{
	"job_id":         true,
	"job":            true,
	"started":        true,
	"finished":       true,
	"time":           true,
	"expires":        true,
	"until":          true,
	"remaining":      true,
	"remaining_text": true,
	"age_hours":      true,
	"ms":             true,
	"rx_mbps":        true,
	"tx_mbps":        true,
	"text":           true,
}

// bridgeMaskScalar маскирует значение волатильного ключа: число → 0/0.0 с
// сохранением вида (int/float), строка → «x» той же длины (remaining_text →
// фиксированная строка), null/bool не меняются.
func bridgeMaskScalar(key string, value any) any {
	switch x := value.(type) {
	case json.Number:
		if strings.ContainsAny(string(x), ".eE") {
			return json.Number("0.0")
		}
		return json.Number("0")
	case string:
		if key == "remaining_text" {
			return "VOLATILE"
		}
		return strings.Repeat("x", utf8.RuneCountInString(x))
	case map[string]any, []any:
		return bridgeMaskJSONValue(value)
	default:
		return value
	}
}

func bridgeMaskJSONValue(value any) any {
	switch x := value.(type) {
	case map[string]any:
		for key, item := range x {
			if bridgeVolatileKeys[key] {
				x[key] = bridgeMaskScalar(key, item)
			} else {
				x[key] = bridgeMaskJSONValue(item)
			}
		}
		return x
	case []any:
		for i := range x {
			x[i] = bridgeMaskJSONValue(x[i])
		}
		return x
	default:
		return value
	}
}

// bridgeNormalizeJSONBody перекодирует JSON-тело ответа с маскировкой
// волатильных ключей. Для не-JSON возвращает (nil, false).
func bridgeNormalizeJSONBody(raw []byte) ([]byte, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, false
	}
	value = bridgeMaskJSONValue(value)
	out, err := json.Marshal(value)
	if err != nil {
		return nil, false
	}
	return out, true
}

type bridgeProxyOptions struct {
	tokenRead   string
	waitUpdates bool
}

// bridgeWaitUpdatesSettled ждёт, пока у upstream не останется идущих
// update/fix-заданий (двойная проверка с паузой 100 мс — чтобы фоновый
// обработчик успел записать updates.json после смены state).
func bridgeWaitUpdatesSettled(t *testing.T, client *http.Client, upstream, token string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	settledOnce := false
	for time.Now().Before(deadline) {
		running := true
		req, err := http.NewRequest(http.MethodGet, upstream+"/updates/status", nil)
		if err == nil {
			req.Header.Set("Authorization", "Bearer "+token)
			resp, reqErr := client.Do(req)
			if reqErr == nil {
				raw, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					var payload struct {
						Targets []struct {
							Running bool `json:"running"`
						} `json:"targets"`
						FixActive bool `json:"fix_active"`
					}
					if json.Unmarshal(raw, &payload) == nil {
						running = payload.FixActive
						for _, target := range payload.Targets {
							if target.Running {
								running = true
							}
						}
					}
				}
			}
		}
		if !running {
			if settledOnce {
				return
			}
			settledOnce = true
			time.Sleep(100 * time.Millisecond)
			continue
		}
		settledOnce = false
		time.Sleep(20 * time.Millisecond)
	}
}

// bridgeStartProxy поднимает нормализующий reverse-proxy перед сервером:
// пересылает метод/путь/заголовки/тело, JSON-ответы прогоняет через
// bridgeMaskJSONBody (одинаковая маскировка для Python и Go), выставляет
// согласованный Content-Length. Для GET /updates/status (waitUpdates)
// предварительно ждёт завершения фоновых update-заданий.
func bridgeStartProxy(t *testing.T, upstream string, opts bridgeProxyOptions) *Server {
	t.Helper()
	client := &http.Client{
		Transport:     &http.Transport{Proxy: nil, DisableCompression: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       30 * time.Second,
	}
	upstream = strings.TrimRight(upstream, "/")
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if opts.waitUpdates && r.Method == http.MethodGet && r.URL.Path == "/updates/status" {
			bridgeWaitUpdatesSettled(t, client, upstream, opts.tokenRead)
		}
		var body []byte
		if r.Body != nil {
			body, _ = io.ReadAll(r.Body)
			_ = r.Body.Close()
		}
		req, err := http.NewRequestWithContext(r.Context(), r.Method, upstream+r.URL.RequestURI(), bytes.NewReader(body))
		if err != nil {
			http.Error(w, "bridge proxy: request", http.StatusBadGateway)
			return
		}
		for key, values := range r.Header {
			if strings.EqualFold(key, "Host") || strings.EqualFold(key, "Content-Length") ||
				strings.EqualFold(key, "Connection") || strings.EqualFold(key, "Accept-Encoding") {
				continue
			}
			for _, value := range values {
				req.Header.Add(key, value)
			}
		}
		resp, err := client.Do(req)
		if err != nil {
			http.Error(w, "bridge proxy: upstream", http.StatusBadGateway)
			return
		}
		raw, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr != nil {
			http.Error(w, "bridge proxy: read", http.StatusBadGateway)
			return
		}
		final := raw
		mediaType := strings.ToLower(strings.TrimSpace(strings.SplitN(resp.Header.Get("Content-Type"), ";", 2)[0]))
		if mediaType == "application/json" || strings.HasSuffix(mediaType, "+json") {
			if normalized, ok := bridgeNormalizeJSONBody(raw); ok {
				final = normalized
			}
		}
		for key, values := range resp.Header {
			if strings.EqualFold(key, "Content-Length") || strings.EqualFold(key, "Transfer-Encoding") ||
				strings.EqualFold(key, "Connection") {
				continue
			}
			for _, value := range values {
				w.Header().Add(key, value)
			}
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(final)))
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(final)
	})
	ts := httptest.NewServer(handler)
	var once sync.Once
	closeFn := func() { once.Do(ts.Close) }
	t.Cleanup(closeFn)
	return &Server{BaseURL: ts.URL, Close: closeFn}
}

// bridgeHTTPClient — клиент без прокси и без редиректов для якорных проверок
// и подтеста жизненного цикла задания (запросы напрямую к серверам).
func bridgeHTTPClient() *http.Client {
	return &http.Client{
		Transport:     &http.Transport{Proxy: nil, DisableCompression: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       30 * time.Second,
	}
}

func bridgeHTTPDo(t *testing.T, client *http.Client, method, url, token, body string) (int, []byte, http.Header) {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatalf("%s %s: запрос: %v", method, url, err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Home", "1")
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("%s %s: чтение тела: %v", method, url, err)
	}
	return resp.StatusCode, raw, resp.Header.Clone()
}

// bridgeGetAnchor — короткая обёртка GET с read-токеном.
func bridgeGetAnchor(t *testing.T, client *http.Client, baseURL, path string) (int, []byte) {
	t.Helper()
	status, raw, _ := bridgeHTTPDo(t, client, http.MethodGet, baseURL+path, bridgeReadToken, "")
	return status, raw
}

// bridgeDecodeObject разбирает JSON-объект с json.Number.
func bridgeDecodeObject(t *testing.T, raw []byte, what string) map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		t.Fatalf("%s: JSON (%s): %v", what, raw, err)
	}
	object, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("%s: ожидался JSON-объект, получено %T (%s)", what, value, raw)
	}
	return object
}
