package main

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	homeappassets "github.com/Faton6/home-lab/homeapp"
)

// --- Task 19: cmd/homeapp (подкоманды api|chat|orbit-ui) ---

// TestParseArgsDefaults — дефолтные адреса подкоманд: api 0.0.0.0:8080,
// chat 127.0.0.1:7576, orbit-ui 127.0.0.1:7577.
func TestParseArgsDefaults(t *testing.T) {
	cases := []struct {
		args []string
		want serverConfig
	}{
		{[]string{"api"}, serverConfig{cmd: "api", host: "0.0.0.0", port: 8080}},
		{[]string{"chat"}, serverConfig{cmd: "chat", host: "127.0.0.1", port: 7576}},
		{[]string{"orbit-ui"}, serverConfig{cmd: "orbit-ui", host: "127.0.0.1", port: 7577}},
	}
	for _, tc := range cases {
		got, err := parseArgs(tc.args)
		if err != nil {
			t.Fatalf("parseArgs(%q): неожиданная ошибка: %v", tc.args, err)
		}
		if got != tc.want {
			t.Errorf("parseArgs(%q) = %+v, ожидалось %+v", tc.args, got, tc.want)
		}
	}
}

// TestParseArgsFlags — разбор --host/--port у chat, orbit-ui и api
// (включая форму --flag=value).
func TestParseArgsFlags(t *testing.T) {
	cases := []struct {
		args []string
		want serverConfig
	}{
		{[]string{"chat", "--host", "192.168.1.100", "--port", "7576"},
			serverConfig{cmd: "chat", host: "192.168.1.100", port: 7576}},
		{[]string{"orbit-ui", "--host", "192.168.1.100", "--port", "7577"},
			serverConfig{cmd: "orbit-ui", host: "192.168.1.100", port: 7577}},
		{[]string{"chat", "--host=192.168.1.100", "--port=7580"},
			serverConfig{cmd: "chat", host: "192.168.1.100", port: 7580}},
		{[]string{"orbit-ui", "--port", "7578", "--host", "0.0.0.0"},
			serverConfig{cmd: "orbit-ui", host: "0.0.0.0", port: 7578}},
		{[]string{"api", "--host", "127.0.0.1", "--port", "8081"},
			serverConfig{cmd: "api", host: "127.0.0.1", port: 8081}},
	}
	for _, tc := range cases {
		got, err := parseArgs(tc.args)
		if err != nil {
			t.Fatalf("parseArgs(%q): неожиданная ошибка: %v", tc.args, err)
		}
		if got != tc.want {
			t.Errorf("parseArgs(%q) = %+v, ожидалось %+v", tc.args, got, tc.want)
		}
	}
}

// TestParseArgsErrors — некорректные аргументы дают ошибку, а не запуск.
func TestParseArgsErrors(t *testing.T) {
	cases := [][]string{
		{},
		{"serve"},
		{"api", "--unknown"},
		{"chat", "--port", "abc"},
		{"chat", "--port", "0"},
		{"chat", "--port", "65536"},
		{"orbit-ui", "extra"},
	}
	for _, args := range cases {
		if got, err := parseArgs(args); err == nil {
			t.Errorf("parseArgs(%q) = %+v, ожидалась ошибка", args, got)
		}
	}
}

// TestEmbeddedAssets — встроенная статика содержит файлы, которые читают
// NewChat/NewOrbitUI из Config.Web.
func TestEmbeddedAssets(t *testing.T) {
	for _, name := range []string{"web/chat.html", "web/client.js", "web/orbit.html", "web/orbit.js"} {
		data, err := fs.ReadFile(homeappassets.FS, name)
		if err != nil {
			t.Errorf("встроенная статика: %s: %v", name, err)
			continue
		}
		if len(data) == 0 {
			t.Errorf("встроенная статика: %s пуст", name)
		}
	}
}

// TestNewHandlerEmbeddedAssets — newHandler собирает api, chat и orbit-ui
// из встроенного FS (NewChat/NewOrbitUI читают web/chat.html, web/client.js,
// web/orbit.html, web/orbit.js).
func TestNewHandlerEmbeddedAssets(t *testing.T) {
	for _, cmd := range []string{"api", "chat", "orbit-ui"} {
		cfg, err := parseArgs([]string{cmd})
		if err != nil {
			t.Fatalf("parseArgs(%q): %v", cmd, err)
		}
		h, err := newHandler(cfg, func(string) string { return "" })
		if err != nil {
			t.Fatalf("newHandler(%s): %v", cmd, err)
		}
		if h == nil {
			t.Fatalf("newHandler(%s) вернул nil", cmd)
		}
	}
	if _, err := newHandler(serverConfig{cmd: "nope"}, nil); err == nil {
		t.Error("newHandler(nope): ожидалась ошибка")
	}
}

// freePort — свободный TCP-порт на 127.0.0.1 для smoke-теста.
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("не удалось занять свободный порт: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		t.Fatalf("не удалось закрыть пробный слушатель: %v", err)
	}
	return port
}

// TestRunAPISmoke — run() поднимает api на свободном порту, GET /health
// отвечает 200 {"ok":true}, отмена ctx останавливает сервер без ошибки.
func TestRunAPISmoke(t *testing.T) {
	port := freePort(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, []string{"api", "--host", "127.0.0.1", "--port", strconv.Itoa(port)},
			func(string) string { return "" }, io.Discard)
	}()

	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{Proxy: nil}}
	url := fmt.Sprintf("http://127.0.0.1:%d/health", port)
	deadline := time.Now().Add(5 * time.Second)
	var resp *http.Response
	for {
		r, err := client.Get(url)
		if err == nil {
			resp = r
			break
		}
		select {
		case runErr := <-done:
			t.Fatalf("run завершился до ответа /health: %v", runErr)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("GET %s: нет ответа за 5 с: %v", url, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("чтение тела /health: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /health: статус %d, ожидалось 200", resp.StatusCode)
	}
	if got := strings.TrimSpace(string(body)); got != `{"ok":true}` {
		t.Fatalf("GET /health: тело %q, ожидалось {\"ok\":true}", got)
	}

	cancel()
	select {
	case runErr := <-done:
		if runErr != nil {
			t.Fatalf("run вернул ошибку при остановке: %v", runErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("run не завершился после отмены ctx")
	}
}

// TestRunBadArgs — run() с неизвестной подкомандой возвращает ошибку.
func TestRunBadArgs(t *testing.T) {
	if err := run(context.Background(), []string{"nope"}, nil, io.Discard); err == nil {
		t.Fatal("run(nope): ожидалась ошибка")
	}
}
