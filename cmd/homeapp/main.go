// Command homeapp — единый бинарь приложений AI Home Lab homeapp:
// подкоманды api (адаптер виджетов Homarr и прокси), chat (чат Hermes за
// сессией владельца) и orbit-ui (панель Orbit за сессией владельца).
// В Python-эталоне три отдельных uvicorn-приложения (app.main, app.chat,
// app.orbit_ui); здесь один образ и один процесс на приложение — compose
// запускает api, chat и orbit-ui отдельными сервисами.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	homeappassets "github.com/Faton6/home-lab/homeapp"
	"github.com/Faton6/home-lab/internal/homeapp"
)

// usage — подсказка при неверных аргументах.
const usage = "использование: homeapp api|chat|orbit-ui [--host HOST] [--port PORT]"

// shutdownTimeout — сколько ждём активные запросы при SIGTERM/SIGINT.
const shutdownTimeout = 5 * time.Second

// serverConfig — разобранные аргументы запуска: подкоманда и адрес.
type serverConfig struct {
	cmd  string
	host string
	port int
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Getenv, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// parseArgs разбирает подкоманду и флаги --host/--port. Дефолты — как в
// продовом деплое: api 0.0.0.0:8080 (сеть контейнеров homeapp), chat
// 127.0.0.1:7576 и orbit-ui 127.0.0.1:7577 (compose передаёт 192.168.1.100
// и явные порты).
func parseArgs(args []string) (serverConfig, error) {
	if len(args) == 0 {
		return serverConfig{}, errors.New(usage)
	}
	cmd := args[0]
	var defaultHost string
	var defaultPort int
	switch cmd {
	case "api":
		defaultHost, defaultPort = "0.0.0.0", 8080
	case "chat":
		defaultHost, defaultPort = "127.0.0.1", 7576
	case "orbit-ui":
		defaultHost, defaultPort = "127.0.0.1", 7577
	default:
		return serverConfig{}, fmt.Errorf("homeapp: неизвестная подкоманда %q\n%s", cmd, usage)
	}
	flags := flag.NewFlagSet("homeapp "+cmd, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	host := flags.String("host", defaultHost, "адрес прослушивания")
	port := flags.Int("port", defaultPort, "порт прослушивания")
	if err := flags.Parse(args[1:]); err != nil {
		return serverConfig{}, fmt.Errorf("homeapp %s: %w", cmd, err)
	}
	if flags.NArg() > 0 {
		return serverConfig{}, fmt.Errorf("homeapp %s: лишние аргументы: %s", cmd, strings.Join(flags.Args(), " "))
	}
	if *port < 1 || *port > 65535 {
		return serverConfig{}, fmt.Errorf("homeapp %s: недопустимый порт %d", cmd, *port)
	}
	return serverConfig{cmd: cmd, host: *host, port: *port}, nil
}

// newHandler собирает обработчик подкоманды. Внешние адреса — продовые
// дефолты internal/homeapp (тесты пакета подменяют их через BaseURLs);
// статика chat/orbit-ui — встроенные web/chat.html, web/client.js,
// web/orbit.html, web/orbit.js из homeappassets.FS.
func newHandler(cfg serverConfig, getenv func(string) string) (http.Handler, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	appCfg := homeapp.Config{Env: getenv, Web: homeappassets.FS}
	switch cfg.cmd {
	case "api":
		return homeapp.NewAPI(appCfg)
	case "chat":
		return homeapp.NewChat(appCfg)
	case "orbit-ui":
		return homeapp.NewOrbitUI(appCfg)
	default:
		return nil, fmt.Errorf("homeapp: неизвестная подкоманда %q\n%s", cfg.cmd, usage)
	}
}

// run разбирает аргументы, собирает обработчик, слушает адрес и отдаёт
// запросы до отмены ctx или ошибки сервера. Обработчик ставится в
// http.Server напрямую, без обёрток-ServeMux: NewAPI/NewChat/NewOrbitUI уже
// сами воспроизводят маршрутизацию Starlette (включая 404/405 и редирект
// "/x/" → "/x"), и дополнительная чистка путей сломала бы паритет.
func run(ctx context.Context, args []string, getenv func(string) string, stderr io.Writer) error {
	if stderr == nil {
		stderr = io.Discard
	}
	cfg, err := parseArgs(args)
	if err != nil {
		return err
	}
	handler, err := newHandler(cfg, getenv)
	if err != nil {
		return err
	}
	addr := net.JoinHostPort(cfg.host, strconv.Itoa(cfg.port))
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("homeapp %s: слушатель %s: %w", cfg.cmd, addr, err)
	}
	fmt.Fprintf(stderr, "homeapp %s: слушаю %s\n", cfg.cmd, listener.Addr())
	return serve(ctx, listener, handler, cfg.cmd, stderr)
}

// serve — http.Server с graceful shutdown по ctx (в main ctx отменяется по
// SIGTERM/SIGINT): сервер перестаёт принимать соединения и ждёт активные
// запросы до shutdownTimeout, после чего закрывается принудительно.
func serve(ctx context.Context, listener net.Listener, handler http.Handler, name string, stderr io.Writer) error {
	server := &http.Server{
		Handler:  handler,
		ErrorLog: log.New(stderr, "", log.LstdFlags),
	}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	select {
	case err := <-served:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("homeapp %s: %w", name, err)
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		_ = server.Close()
		return fmt.Errorf("homeapp %s: остановка: %w", name, err)
	}
	if err := <-served; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("homeapp %s: %w", name, err)
	}
	return nil
}
