// Package bridge — сервис lab-bridge: узкий хост-мост для home-api
// (systemd unit lab-bridge.service, порт 8790). Task 25 — HTTP-ядро,
// токены, задания, /services/status, /hermes/*, /disk, Sanitize и audit;
// Task 26 — OmniRoute-адаптер; маршруты local-AI/weekbackup/network
// (Task 27), updates/modules и cmd/lab-bridge (Task 28) — дальше.
package bridge

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Faton6/home-lab/internal/httpx"
	"github.com/Faton6/home-lab/internal/runx"
)

const (
	defaultStateDir = "/var/lib/lab-bridge"
	defaultTick     = 10 * time.Second
	// minAuthLen — минимальная длина токена в authorized() (len(token) < 32).
	minAuthLen = 32
)

// Config — параметры lab-bridge; нулевые поля заменяются продакшн-дефолтами.
type Config struct {
	Env        func(string) string                                   // nil → os.Getenv
	Run        runx.Runner                                           // nil → runx.Exec()
	Now        func() time.Time                                      // nil → time.Now
	ReadFile   func(string) ([]byte, error)                          // nil → os.ReadFile
	Tick       time.Duration                                         // период планировщика модулей; default 10s (тесты — 10ms)
	HTTPClient func(timeout time.Duration, follow bool) *http.Client // nil → httpx.Client
	BaseURLs   map[string]string                                     // переопределения базовых URL внешних сервисов (тесты): "omniroute"
}

// httpClient — исходящий HTTP-клиент через Config.HTTPClient (httpx.Client
// по умолчанию): прокси из окружения игнорируются (Proxy: nil).
func (s *Server) httpClient(timeout time.Duration, follow bool) *http.Client {
	if s.cfg.HTTPClient != nil {
		return s.cfg.HTTPClient(timeout, follow)
	}
	return httpx.Client(timeout, follow)
}

// New читает LAB_* env, создаёт STATE_DIR и загружает updates.json и
// modules.json (как main() + load_updates()/load_modules() в lab_bridge.py).
// Токены LAB_TOKEN_READ (GET) и LAB_TOKEN_CONTROL (POST) обязательны: оба
// непустые, ≥32 символов и разные (spec §5.6; в Python main() проверяет
// непустоту и различие, authorized() — длину при каждом запросе).
func New(cfg Config) (*Server, error) {
	if cfg.Env == nil {
		cfg.Env = os.Getenv
	}
	if cfg.Run == nil {
		cfg.Run = runx.Exec()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.ReadFile == nil {
		cfg.ReadFile = os.ReadFile
	}
	if cfg.Tick <= 0 {
		cfg.Tick = defaultTick
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = httpx.Client
	}
	// OMNI_URL как OMNI в lab_bridge.py: прод-дефолт
	// http://127.0.0.1:20128, хвостовые '/' срезаются; тесты подменяют
	// Config.BaseURLs["omniroute"].
	omniURL := cfg.Env("OMNI_URL")
	if omniURL == "" {
		omniURL = omniDefaultURL
	}
	if override := cfg.BaseURLs["omniroute"]; override != "" {
		omniURL = override
	}
	omniURL = strings.TrimRight(omniURL, "/")
	read := cfg.Env("LAB_TOKEN_READ")
	control := cfg.Env("LAB_TOKEN_CONTROL")
	if read == "" || control == "" || read == control ||
		utf8.RuneCountInString(read) < minAuthLen || utf8.RuneCountInString(control) < minAuthLen {
		return nil, errors.New("lab-bridge: tokens not configured")
	}
	stateDir := cfg.Env("LAB_STATE_DIR")
	if stateDir == "" {
		stateDir = defaultStateDir
	}
	s := &Server{
		cfg:         cfg,
		readAuth:    read,
		controlAuth: control,
		stateDir:    stateDir,
		auditPath:   filepath.Join(stateDir, "audit.log"),
		tick:        cfg.Tick,
		diskPaths:   append([]string(nil), defaultDiskPaths...),
		omniURL:     omniURL,
		jobs:        make(map[string]*job),
		modules:     make(map[string]moduleEntry),
	}
	s.updates = updatesState{last: make(map[string]any)}
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		return nil, fmt.Errorf("lab-bridge: STATE_DIR %s: %w", stateDir, err)
	}
	s.loadUpdates()
	if err := s.loadModules(); err != nil {
		return nil, err
	}
	return s, nil
}
