// Package hub — сервис Home Lab Studio: посты, публикации, курсы и настройки.
package hub

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"time"
	_ "time/tzdata"

	"github.com/Faton6/home-lab/internal/httpx"
)

// Config — параметры приложения hub.
type Config struct {
	DataDir    string                                                // каталог данных (DATA): hub.sqlite, media/…
	Web        fs.FS                                                 // встроенная статика: "web/...", "first.json", "brief.md"
	Env        func(string) string                                   // nil → os.Getenv
	Now        func() time.Time                                      // nil → time.Now
	Location   *time.Location                                        // nil → Europe/Istanbul из TZ, иначе фиксированный +03:00
	HTTPClient func(timeout time.Duration, follow bool) *http.Client // nil → httpx.Client
	BaseURLs   map[string]string                                     // переопределения базовых URL внешних сервисов (тесты)
}

// App — приложение hub: конфиг с подставленными дефолтами и хранилище SQLite.
type App struct {
	cfg   Config
	store *store
}

// New открывает DATA/hub.sqlite, создаёт схему и нормализует состояние после
// перезапуска, затем сеет первый пост из first.json. Загрузка connections.json
// подключается вместе с connections.go (Task 7).
func New(cfg Config) (*App, error) {
	if cfg.DataDir == "" {
		return nil, errors.New("hub: Config.DataDir не задан")
	}
	if cfg.Web == nil {
		return nil, errors.New("hub: Config.Web не задан")
	}
	if cfg.Env == nil {
		cfg.Env = os.Getenv
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Location == nil {
		cfg.Location = defaultLocation(cfg.Env("TZ"))
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = httpx.Client
	}
	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		return nil, fmt.Errorf("hub: каталог данных %s: %w", cfg.DataDir, err)
	}
	st, err := openStore(filepath.Join(cfg.DataDir, "hub.sqlite"))
	if err != nil {
		return nil, err
	}
	a := &App{cfg: cfg, store: st}
	if err := a.init(context.Background()); err != nil {
		st.close()
		return nil, err
	}
	return a, nil
}

// Close закрывает хранилище.
func (a *App) Close() error {
	return a.store.close()
}

// defaultLocation — зона из TZ, как в hub/jobs.py: ZoneInfo(env("TZ","Europe/Istanbul")),
// при ошибке — фиксированный UTC+03:00 (timezone(timedelta(hours=3))).
func defaultLocation(tz string) *time.Location {
	if tz == "" {
		tz = "Europe/Istanbul"
	}
	if loc, err := time.LoadLocation(tz); err == nil {
		return loc
	}
	return time.FixedZone("UTC+03:00", 3*60*60)
}

func (a *App) env(key string) string { return a.cfg.Env(key) }

// now — текущее время в зоне сервиса (как jobs.now()).
func (a *App) now() time.Time { return a.cfg.Now().In(a.cfg.Location) }
