// Command lab-bridge — хост-мост AI Home Lab (systemd-юнит lab-bridge.service,
// слушает LAB_HOST:LAB_PORT, по умолчанию 172.30.0.1:8790). Токены
// LAB_TOKEN_READ/LAB_TOKEN_CONTROL, состояние LAB_STATE_DIR, фоновый
// планировщик модулей — как main() в lab_bridge.py.
package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/Faton6/home-lab/internal/bridge"
)

const (
	defaultHost = "172.30.0.1"
	defaultPort = "8790"
)

func main() {
	srv, err := bridge.New(bridge.Config{})
	if err != nil {
		fail(err)
	}
	addr, err := listenAddr(os.LookupEnv)
	if err != nil {
		fail(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	srv.StartScheduler(ctx)
	server := &http.Server{Addr: addr, Handler: srv.Handler()}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}()
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}

// listenAddr — HOST = os.getenv("LAB_HOST", "172.30.0.1"),
// PORT = int(os.getenv("LAB_PORT", "8790")).
func listenAddr(lookup func(string) (string, bool)) (string, error) {
	host := defaultHost
	if value, ok := lookup("LAB_HOST"); ok {
		host = value
	}
	port := defaultPort
	if value, ok := lookup("LAB_PORT"); ok {
		port = value
	}
	number, err := strconv.ParseInt(port, 10, 64)
	if err != nil {
		return "", fmt.Errorf("lab-bridge: LAB_PORT %q: %w", port, err)
	}
	return net.JoinHostPort(host, strconv.FormatInt(number, 10)), nil
}
