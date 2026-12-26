// Package bridge — сервис lab-bridge: узкий хост-мост для home-api
// (systemd unit lab-bridge.service, порт 8790). Task 25 — HTTP-ядро,
// токены, задания, /services/status, /hermes/*, /disk, Sanitize и audit;
// Task 26 — OmniRoute-адаптер; Task 27 — local-AI/WoL, weekbackup, network;
// Task 28 — updates, ИИ-воркер fix, modules, планировщик, cmd/lab-bridge.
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
	Env        func(string) string                                     // nil → os.Getenv
	LookupEnv  func(string) (string, bool)                             // nil → вывод из Env (непустое = задано) либо os.LookupEnv
	Run        runx.Runner                                             // nil → runx.Exec()
	Now        func() time.Time                                        // nil → time.Now
	ReadFile   func(string) ([]byte, error)                            // nil → os.ReadFile
	Tick       time.Duration                                           // период планировщика модулей; default 10s (тесты — 10ms)
	FixPoll    time.Duration                                           // пауза опроса Hermes-рана в fix_start; default 5s (тесты — мс)
	FixTimeout time.Duration                                           // общий лимит наблюдения за fix-раном; default 30m
	ModuleWait time.Duration                                           // пауза wait_module_state; default 1s (тесты — мс)
	HTTPClient func(timeout time.Duration, follow bool) *http.Client   // nil → httpx.Client
	BaseURLs   map[string]string                                       // переопределения базовых URL (тесты): "omniroute", "hermes"
	DialTCP    func(host string, port int, timeout time.Duration) bool // TCP-проба local-AI; nil → реальный dial
	WOLAddr    string                                                  // UDP-адрес WoL-пакета; default 255.255.255.255:9 (тесты — 127.0.0.1:port)
	ProcNetDev string                                                  // путь /proc/net/dev для network_state; default /proc/net/dev
}

// httpClient — исходящий HTTP-клиент через Config.HTTPClient (httpx.Client
// по умолчанию): прокси из окружения игнорируются (Proxy: nil).
func (s *Server) httpClient(timeout time.Duration, follow bool) *http.Client {
	if s.cfg.HTTPClient != nil {
		return s.cfg.HTTPClient(timeout, follow)
	}
	return httpx.Client(timeout, follow)
}

// envDefault — os.getenv(key, def) Python: дефолт только для отсутствующей
// переменной, явно пустая остаётся пустой (через Config.LookupEnv).
func envDefault(lookup func(string) (string, bool), key, def string) string {
	if value, ok := lookup(key); ok {
		return value
	}
	return def
}

// New читает LAB_* env, создаёт STATE_DIR и загружает updates.json и
// modules.json (как main() + load_updates()/load_modules() в lab_bridge.py).
// Токены LAB_TOKEN_READ (GET) и LAB_TOKEN_CONTROL (POST) обязательны: оба
// непустые, ≥32 символов и разные (spec §5.6; в Python main() проверяет
// непустоту и различие, authorized() — длину при каждом запросе).
func New(cfg Config) (*Server, error) {
	if cfg.Env == nil {
		cfg.Env = os.Getenv
		if cfg.LookupEnv == nil {
			cfg.LookupEnv = os.LookupEnv
		}
	} else if cfg.LookupEnv == nil {
		envFunc := cfg.Env
		cfg.LookupEnv = func(key string) (string, bool) {
			value := envFunc(key)
			return value, value != ""
		}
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
	if cfg.FixPoll <= 0 {
		cfg.FixPoll = fixPollDefault
	}
	if cfg.FixTimeout <= 0 {
		cfg.FixTimeout = fixDeadlineDefault
	}
	if cfg.ModuleWait <= 0 {
		cfg.ModuleWait = moduleWaitDefault
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = httpx.Client
	}
	if cfg.DialTCP == nil {
		cfg.DialTCP = dialTCP
	}
	if cfg.WOLAddr == "" {
		cfg.WOLAddr = defaultWOLAddr
	}
	if cfg.ProcNetDev == "" {
		cfg.ProcNetDev = defaultProcNetDev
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
	// HERMES_URL как HERMES_URL в lab_bridge.py: прод-дефолт
	// http://127.0.0.1:8642, хвостовые '/' срезаются (rstrip("/")); тесты
	// подменяют Config.BaseURLs["hermes"].
	hermesURL := envDefault(cfg.LookupEnv, "HERMES_URL", hermesDefaultURL)
	if override := cfg.BaseURLs["hermes"]; override != "" {
		hermesURL = override
	}
	hermesURL = strings.TrimRight(hermesURL, "/")
	read := cfg.Env("LAB_TOKEN_READ")
	control := cfg.Env("LAB_TOKEN_CONTROL")
	if read == "" || control == "" || read == control ||
		utf8.RuneCountInString(read) < minAuthLen || utf8.RuneCountInString(control) < minAuthLen {
		return nil, errors.New("lab-bridge: tokens not configured")
	}
	// LOCAL_AI_* как в lab_bridge.py: дефолт только для отсутствующей
	// переменной (LookupEnv), где в Python есть .strip() — TrimSpace.
	// LOCAL_AI_WOL_TIMEOUT: int(os.getenv(..., "180") or 180) — пусто/нет → 180.
	wolTimeout := int64(localAIDefaultWOLTimeout)
	if raw, _ := cfg.LookupEnv("LOCAL_AI_WOL_TIMEOUT"); raw != "" {
		parsed, err := pyIntString(raw)
		if err != nil {
			return nil, fmt.Errorf("lab-bridge: LOCAL_AI_WOL_TIMEOUT: %w", err)
		}
		wolTimeout = parsed
	}
	stateDir := cfg.Env("LAB_STATE_DIR")
	if stateDir == "" {
		stateDir = defaultStateDir
	}
	s := &Server{
		cfg:              cfg,
		readAuth:         read,
		controlAuth:      control,
		stateDir:         stateDir,
		auditPath:        filepath.Join(stateDir, "audit.log"),
		tick:             cfg.Tick,
		diskPaths:        append([]string(nil), defaultDiskPaths...),
		omniURL:          omniURL,
		hermesURL:        hermesURL,
		hermesFixKey:     cfg.Env("HERMES_FIX_KEY"),
		hermesFixProfile: envDefault(cfg.LookupEnv, "HERMES_FIX_PROFILE", "platform"),
		updatesDir:       envDefault(cfg.LookupEnv, "UPDATES_DIR", updatesDirDefault),
		fixPoll:          cfg.FixPoll,
		fixTimeout:       cfg.FixTimeout,
		moduleWait:       cfg.ModuleWait,
		localAI: localAIConfig{
			Host:       envDefault(cfg.LookupEnv, "LOCAL_AI_HOST", localAIDefaultHost),
			MAC:        strings.TrimSpace(cfg.Env("LOCAL_AI_MAC")),
			Timeout:    wolTimeout,
			SSHKey:     envDefault(cfg.LookupEnv, "LOCAL_AI_SSH_KEY", localAIDefaultSSHKey),
			SSHUser:    strings.TrimSpace(cfg.Env("LOCAL_AI_SSH_USER")),
			KnownHosts: envDefault(cfg.LookupEnv, "LOCAL_AI_KNOWN_HOSTS", localAIDefaultKnownHosts),
			ModelURL:   strings.TrimSpace(envDefault(cfg.LookupEnv, "LOCAL_AI_MODEL_URL", localAIDefaultModelURL)),
			Alias:      strings.TrimSpace(cfg.Env("LOCAL_AI_MODEL_ALIAS")),
		},
		jobs:    make(map[string]*job),
		modules: make(map[string]moduleEntry),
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
