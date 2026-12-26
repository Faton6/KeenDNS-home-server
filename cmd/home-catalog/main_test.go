package main

import (
	"bytes"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Faton6/home-lab/internal/httpx"
)

// maxBody — лимит тела POST из catalog.py (0 < length <= 2048).
const maxBody = 2048

// pkgDir — каталог пакета cmd/home-catalog (где лежит этот тест).
func pkgDir(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller")
	}
	return filepath.Dir(file)
}

// goTool — go текущего тулчейна: системный /usr/bin/go (1.24) не соберёт
// модуль с go 1.26.
func goTool(t *testing.T) string {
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

// buildCatalog собирает бинарь cmd/home-catalog в t.TempDir() командой
// `go build -o <t.TempDir()>/catalog .`. При непустом shim путь к self-host
// подменяется через -X (в проде остаётся /opt/home-catalog/self-host — CLI из
// catalog.py, как в юните ExecStart=/opt/home-catalog/catalog).
func buildCatalog(t *testing.T, shim string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "catalog")
	args := []string{"build"}
	if shim != "" {
		args = append(args, "-ldflags", "-X github.com/Faton6/home-lab/internal/catalog.selfHostCLI="+shim)
	}
	args = append(args, "-o", bin, ".")
	cmd := exec.Command(goTool(t), args...)
	cmd.Dir = pkgDir(t)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return bin
}

// writeSelfHostShim — шим self-host: отвечает только на `apps list --json`
// (этого достаточно для старта сервиса).
func writeSelfHostShim(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "self-host")
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"apps\" ] && [ \"$2\" = \"list\" ]; then\n" +
		"  printf '%s' '{\"apps\": []}'\n" +
		"  exit 0\n" +
		"fi\n" +
		"echo \"self-host shim: unsupported: $*\" >&2\n" +
		"exit 1\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("шим self-host: %v", err)
	}
	return path
}

// shellQuote — безопасная подстановка пути в sh -c.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// withEnv — os.Environ() с заменёнными (или добавленными) переменными key=value.
func withEnv(base []string, kv ...string) []string {
	out := make([]string, 0, len(base)+len(kv))
	for _, entry := range base {
		key, _, _ := strings.Cut(entry, "=")
		skip := false
		for _, add := range kv {
			if addKey, _, _ := strings.Cut(add, "="); addKey == key {
				skip = true
				break
			}
		}
		if !skip {
			out = append(out, entry)
		}
	}
	return append(out, kv...)
}

// TestSocketActivation — сокет-активация systemd: LISTEN_PID == pid,
// LISTEN_FDS == 1, слушающий сокет на fd 3 (как home-catalog.socket →
// /run/home-catalog/api.sock). POST /job → 200 {"job":null}, тело 0 или > 2048
// байт → 409 {"detail":"Неверный размер запроса."}.
func TestSocketActivation(t *testing.T) {
	bin := buildCatalog(t, writeSelfHostShim(t))
	home := t.TempDir()
	socketPath := filepath.Join(t.TempDir(), "api.sock")
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatalf("слушатель: %v", err)
	}
	defer listener.Close()
	listenerFile, err := listener.(*net.UnixListener).File()
	if err != nil {
		t.Fatalf("listener.File: %v", err)
	}
	defer listenerFile.Close()

	// LISTEN_PID=$$ — pid sh; exec сохраняет pid, поэтому равен pid catalog.
	cmd := exec.Command("sh", "-c", "LISTEN_PID=$$ LISTEN_FDS=1 exec "+shellQuote(bin))
	cmd.ExtraFiles = []*os.File{listenerFile} // fd 3
	cmd.Env = withEnv(os.Environ(), "HOME="+home)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("старт: %v", err)
	}
	exited := make(chan struct{})
	var waitErr error
	go func() { waitErr = cmd.Wait(); close(exited) }()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		select {
		case <-exited:
		case <-time.After(5 * time.Second):
		}
	})

	client := httpx.UnixClient(socketPath, 5*time.Second)
	defer client.CloseIdleConnections()
	post := func(body string) (int, string, error) {
		req, err := http.NewRequest(http.MethodPost, "http://catalog/job", strings.NewReader(body))
		if err != nil {
			return 0, "", err
		}
		resp, err := client.Do(req)
		if err != nil {
			return 0, "", err
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		return resp.StatusCode, string(raw), err
	}

	// Ждём готовности: сервис читает каталог через шим при старте.
	var status int
	var body string
	deadline := time.Now().Add(10 * time.Second)
	for {
		select {
		case <-exited:
			t.Fatalf("catalog завершился до готовности: %v\nstderr: %s", waitErr, stderr.String())
		default:
		}
		status, body, err = post("{}")
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("сервер не поднялся: %v\nstderr: %s", err, stderr.String())
		}
		time.Sleep(25 * time.Millisecond)
	}
	if status != http.StatusOK || body != `{"job":null}` {
		t.Fatalf("POST /job = %d %q, ожидалось 200 {\"job\":null}", status, body)
	}

	cases := []struct {
		name   string
		body   string
		status int
		want   string
	}{
		{"без тела", "", http.StatusConflict, `{"detail":"Неверный размер запроса."}`},
		{"тело > 2048", strings.Repeat("a", maxBody+1), http.StatusConflict, `{"detail":"Неверный размер запроса."}`},
		{"тело ровно 2048", `{"x":"` + strings.Repeat("a", 2040) + `"}`, http.StatusOK, `{"job":null}`},
	}
	for _, tc := range cases {
		status, body, err := post(tc.body)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if status != tc.status || body != tc.want {
			t.Errorf("%s: %d %q, ожидалось %d %q", tc.name, status, body, tc.status, tc.want)
		}
	}
}

// TestNoSocketActivation — без активации main выходит с сообщением
// «Start through home-catalog.socket» (SystemExit из catalog.py), код 1.
func TestNoSocketActivation(t *testing.T) {
	bin := buildCatalog(t, "")
	home := t.TempDir()
	cases := []struct {
		name string
		// argv для sh -c (LISTEN_PID=$$ → pid процесса после exec) или прямой env.
		directEnv []string
		shScript  string
	}{
		{name: "без LISTEN_PID/LISTEN_FDS", directEnv: []string{"LISTEN_PID=", "LISTEN_FDS="}},
		{name: "чужой LISTEN_PID", directEnv: []string{"LISTEN_PID=1", "LISTEN_FDS=1"}},
		{name: "LISTEN_PID не число", directEnv: []string{"LISTEN_PID=abc", "LISTEN_FDS=1"}},
		{name: "LISTEN_FDS=2", shScript: "LISTEN_PID=$$ LISTEN_FDS=2 exec " + shellQuote(bin)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var cmd *exec.Cmd
			if tc.shScript != "" {
				cmd = exec.Command("sh", "-c", tc.shScript)
				cmd.Env = withEnv(os.Environ(), "LISTEN_PID=", "LISTEN_FDS=", "HOME="+home)
			} else {
				cmd = exec.Command(bin)
				cmd.Env = withEnv(os.Environ(), append([]string{"HOME=" + home}, tc.directEnv...)...)
			}
			out, err := cmd.CombinedOutput()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) {
				t.Fatalf("ожидался ненулевой выход, получено err=%v, вывод: %s", err, out)
			}
			if exitErr.ExitCode() != 1 {
				t.Errorf("код выхода = %d, ожидалось 1", exitErr.ExitCode())
			}
			if string(out) != "Start through home-catalog.socket\n" {
				t.Errorf("вывод = %q, ожидалось сообщение об активации", out)
			}
		})
	}
}
