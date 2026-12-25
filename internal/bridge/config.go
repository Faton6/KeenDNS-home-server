// Package bridge — сервис lab-bridge: узкий хост-мост для home-api
// (systemd unit lab-bridge.service, порт 8790). В Task 25 — HTTP-ядро,
// токены, задания, /services/status, /hermes/*, /disk, Sanitize и audit;
// маршруты OmniRoute, local-AI/weekbackup/network, updates/modules и
// cmd/lab-bridge добавляют Task 26–28.
package bridge

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
	"unicode/utf8"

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
	Env      func(string) string          // nil → os.Getenv
	Run      runx.Runner                  // nil → runx.Exec()
	Now      func() time.Time             // nil → time.Now
	ReadFile func(string) ([]byte, error) // nil → os.ReadFile
	Tick     time.Duration                // период планировщика модулей; default 10s (тесты — 10ms)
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
