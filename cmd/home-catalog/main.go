// cmd/home-catalog — socket-activated сервис каталога home-catalog: слушает
// сокет systemd (LISTEN_PID == свой pid, LISTEN_FDS == 1, слушающий сокет на
// fd 3), публичного порта нет; без активации выходит с сообщением
// «Start through home-catalog.socket» (SystemExit из catalog.py).
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/Faton6/home-lab/internal/catalog"
)

// noActivation — сообщение SystemExit("Start through home-catalog.socket").
const noActivation = "Start through home-catalog.socket"

func main() {
	os.Exit(run())
}

// run — main() catalog.py: проверка активации → APPS (self-host apps list) →
// сокет fd 3 → serve_forever (здесь http.Server с остановкой по SIGTERM).
func run() int {
	if !activated() {
		fmt.Fprintln(os.Stderr, noActivation)
		return 1
	}
	svc, err := catalog.New(catalog.Config{Env: os.Getenv})
	if err != nil {
		log.Printf("home-catalog: %v", err)
		return 1
	}
	listener, err := systemdListener()
	if err != nil {
		log.Printf("home-catalog: %v", err)
		return 1
	}
	defer listener.Close()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	server := &http.Server{Handler: svc.Handler()}
	errCh := make(chan error, 1)
	go func() { errCh <- server.Serve(listener) }()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			log.Printf("home-catalog: остановка сервера: %v", err)
		}
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			stop()
			log.Printf("home-catalog: сервер: %v", err)
			return 1
		}
	}
	return 0
}

// activated — условие catalog.py: int(os.environ.get("LISTEN_PID", "0")) ==
// os.getpid() и LISTEN_FDS == "1".
func activated() bool {
	pid, err := strconv.Atoi(os.Getenv("LISTEN_PID"))
	return err == nil && pid == os.Getpid() && os.Getenv("LISTEN_FDS") == "1"
}

// systemdListener — слушающий сокет на fd 3: socket.socket(fileno=3) из
// catalog.py; FileListener дублирует дескриптор.
func systemdListener() (net.Listener, error) {
	file := os.NewFile(3, "home-catalog.socket")
	if file == nil {
		return nil, errors.New("сокет systemd (fd 3) недоступен")
	}
	defer file.Close()
	listener, err := net.FileListener(file)
	if err != nil {
		return nil, fmt.Errorf("сокет systemd (fd 3): %w", err)
	}
	return listener, nil
}
