// cmd/orbit — сервер Orbit: HTTP-панель и подписки (:8765), фоновый sync
// провайдеров (ленты старше 12 ч, проверка каждые 300 с) и каталога VLESS
// Manager (каждые 300 с). Порт orbit/app.py + uvicorn без access-логов.
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/Faton6/home-lab/internal/orbit"
)

func main() {
	host := flag.String("host", "127.0.0.1", "адрес прослушивания")
	port := flag.Int("port", 8765, "порт HTTP")
	flag.Parse()

	dbPath := os.Getenv("ORBIT_DB")
	if dbPath == "" {
		dbPath = "orbit.db"
	}
	trusted := orbit.NewTrusted(orbit.TrustedConfig{
		URL:     os.Getenv("ORBIT_CATALOG_URL"),
		KeyPath: os.Getenv("ORBIT_CATALOG_KEY"),
	})
	app, err := orbit.NewApp(orbit.AppConfig{
		DBPath:  dbPath,
		Base:    os.Getenv("ORBIT_PUBLIC"),
		Trusted: trusted,
	})
	if err != nil {
		log.Fatalf("orbit: %v", err)
	}
	defer app.Close()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); app.RunProviderSync(ctx) }()
	go func() { defer wg.Done(); app.RunTrustedSync(ctx) }()

	addr := net.JoinHostPort(*host, strconv.Itoa(*port))
	server := &http.Server{Addr: addr, Handler: app.Handler()}
	errCh := make(chan error, 1)
	go func() { errCh <- server.ListenAndServe() }()
	log.Printf("orbit: слушаю http://%s", addr)

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			log.Printf("orbit: остановка сервера: %v", err)
		}
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			stop()
			log.Fatalf("orbit: %v", err)
		}
	}
	stop()
	wg.Wait()
}
