// Command hub — сервис Home Lab Studio: HTTP-контур (:8787), фоновые циклы
// (dispatch 3 с, generate 8 с, bot 15 с, probe 60 с, viblearn 5/60/300 с) и
// подкоманды diagnose | healthcheck. Порт hub/server.py::__main__,
// hub/jobs.py::start(), hub/study.py::start() и probe.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"time"

	hubassets "github.com/Faton6/home-lab/hub"
	"github.com/Faton6/home-lab/internal/httpx"
	"github.com/Faton6/home-lab/internal/hub"
)

// healthcheckTimeout — таймаут GET /health в healthcheck (как timeout=3 у
// бывшей проверки urllib в compose.studio.yml).
const healthcheckTimeout = 3 * time.Second

// diagnoseOrder — порядок вывода `name · status` как у dict из
// connections.diagnose() (hub/connections.py): сначала homes() в порядке
// Immich, Nextcloud, Collabora, Portainer, затем задачи diagnose() и
// «Hermes · курсы». Лишние ключи дописываются сортированно в конец.
var diagnoseOrder = []string{
	"Immich", "Nextcloud", "Collabora", "Portainer",
	"Immich · поиск", "DeepSeek", "Hermes · Gateway", "Ollama", "Telegram · личный чат",
	"Telegram · канал", "X · профиль", "LinkedIn · профиль (OpenID)", "Instagram · профиль",
	"Immich · альбом", "Hermes · курсы",
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run — точка входа CLI: подкоманды diagnose/healthcheck, иначе сервер.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "diagnose":
			return runDiagnose(args[1:], stdout, stderr)
		case "healthcheck":
			return runHealthcheck(args[1:], stdout, stderr)
		default:
			fmt.Fprintf(stderr, "hub: неизвестная подкоманда %q\n", args[0])
			return 2
		}
	}
	return runServer(args, stderr)
}

// dataDir — DATA (каталог hub.sqlite/media/connections.json); в образе
// ENV DATA=/data, локально по умолчанию «data» (спека §5.4).
func dataDir() string {
	if value := os.Getenv("DATA"); value != "" {
		return value
	}
	return "data"
}

// runDiagnose — `hub diagnose`: соединения из DATA (connections.json поверх
// env — как connections.load()), затем connections.diagnose() и строки
// «name · status» (то, что раньше печатал studio.sh через python -c).
func runDiagnose(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("hub diagnose", flag.ContinueOnError)
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "hub diagnose: лишние аргументы: %s\n", strings.Join(fs.Args(), " "))
		return 2
	}
	app, err := hub.NewDiagnostics(hub.Config{DataDir: dataDir()})
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer app.Close()
	result := app.Diagnose(context.Background())
	seen := make(map[string]bool, len(result))
	for _, name := range diagnoseOrder {
		status, ok := result[name]
		if !ok {
			continue
		}
		seen[name] = true
		fmt.Fprintf(stdout, "%s · %s\n", name, status)
	}
	var extra []string
	for name := range result {
		if !seen[name] {
			extra = append(extra, name)
		}
	}
	sort.Strings(extra)
	for _, name := range extra {
		fmt.Fprintf(stdout, "%s · %s\n", name, result[name])
	}
	return 0
}

// runHealthcheck — `hub healthcheck`: GET /health (по умолчанию
// http://127.0.0.1:8787/health); 0 только при HTTP 200, иначе 1 (ошибка
// сети/таймаут/не-200 — сообщение в stderr).
func runHealthcheck(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("hub healthcheck", flag.ContinueOnError)
	fs.SetOutput(stderr)
	target := fs.String("url", "http://127.0.0.1:8787/health", "адрес проверки /health")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "hub healthcheck: лишние аргументы: %s\n", strings.Join(fs.Args(), " "))
		return 2
	}
	client := httpx.Client(healthcheckTimeout, false)
	defer client.CloseIdleConnections()
	resp, err := client.Get(*target)
	if err != nil {
		fmt.Fprintf(stderr, "hub healthcheck: %v\n", err)
		return 1
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(stderr, "hub healthcheck: HTTP %d\n", resp.StatusCode)
		return 1
	}
	return 0
}

// runServer — `hub [-addr host:port]`: hub.New, фоновые циклы и http.Server
// с graceful Shutdown по SIGINT/SIGTERM.
func runServer(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("hub", flag.ContinueOnError)
	fs.SetOutput(stderr)
	addr := fs.String("addr", ":8787", "адрес прослушивания")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "hub: лишние аргументы: %s\n", strings.Join(fs.Args(), " "))
		return 2
	}
	app, err := hub.New(hub.Config{DataDir: dataDir(), Web: hubassets.FS})
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer app.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	app.StartJobs(ctx)
	app.StartProbe(ctx)
	app.StartStudy(ctx)

	server := &http.Server{Addr: *addr, Handler: app.Handler()}
	errCh := make(chan error, 1)
	go func() { errCh <- server.ListenAndServe() }()
	log.Printf("hub: слушаю http://%s", *addr)

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			log.Printf("hub: остановка сервера: %v", err)
		}
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			stop()
			fmt.Fprintf(stderr, "hub: %v\n", err)
			return 1
		}
	}
	stop()
	return 0
}
