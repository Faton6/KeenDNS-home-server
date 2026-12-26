package bridge

// HTTP-слой lab-bridge — порт Handler._get/_post из lab_bridge.py:
// заголовок Authorization (схема Bearer) с токеном READ для GET и CONTROL
// для POST; ответы application/json; charset=utf-8 с Cache-Control: no-store;
// тело POST читается только при 0 < Content-Length <= 4096 (квирк Python:
// иначе тело пустое); любая ошибка маршрута → 500 {"error":"internal error"}.
// Task 25: /health, /disk, /services/status, /hermes/status|profiles|logs,
// /jobs/{id}, POST /hermes/{start|stop|restart}. Task 26: /omniroute/status|
// errors|new-key, POST /omniroute/{start|stop|restart}, /omniroute/keys и
// /omniroute/keys/{id}. Task 27: /host/local-ai/status, /weekbackup/status|
// logs, /network/status, POST /weekbackup/{local|cloud|verify}, /wol/local-ai.
// Task 28: /updates/status, /modules/status, POST /updates/{target}[/fix],
// POST /modules/{name}/{on|off}.

import (
	"crypto/hmac"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Faton6/home-lab/internal/jsonx"
)

const maxPostBody = 4096

// Server — приложение lab-bridge: конфиг с дефолтами, токены, STATE_DIR,
// реестр заданий, состояние updates/modules и планировщик модулей.
type Server struct {
	cfg Config

	readAuth    string
	controlAuth string
	stateDir    string
	auditPath   string
	tick        time.Duration
	diskPaths   []string // DISK_PATHS из Python; тесты подменяют на temp-путь

	jobsMu  sync.Mutex
	jobs    map[string]*job
	jobsSeq int64

	updatesMu sync.Mutex
	updates   updatesState

	modulesMu sync.Mutex
	modules   map[string]moduleEntry

	// OmniRoute-адаптер (Task 26): базовый адрес, сессия и одноразовый ключ.
	omniURL string
	omni    omniState

	// Updates и ИИ-воркер (Task 28): Hermes gateway, каталог скриптов,
	// периоды опроса/ожидания.
	hermesURL        string
	hermesFixKey     string
	hermesFixProfile string
	updatesDir       string
	fixPoll          time.Duration
	fixTimeout       time.Duration
	moduleWait       time.Duration

	// moduleActionMu — module_action_lock: сериализует module.sh и шаги
	// планировщика (module_switch/module_scheduler в Python).
	moduleActionMu sync.Mutex

	newKeyMu      sync.Mutex
	newKeyValue   any
	newKeyExpires float64

	// Local-AI / WoL (Task 27): настройки LOCAL_AI_* и окно пробуждения
	// (local_ai = {"polling_until", "until", "started"} в Python).
	localAI             localAIConfig
	localAIMu           sync.Mutex
	localAIPollingUntil float64
	localAIUntil        float64

	// network_state (Task 27): предыдущий замер /proc/net/dev (net_prev).
	netMu   sync.Mutex
	netPrev netSample
}

// Handler возвращает HTTP-обработчик lab-bridge.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(s.serveHTTP)
}

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	// Как BaseHTTPRequestHandler в Python: есть только do_GET и do_POST,
	// остальные методы → 501.
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Content-Type", "text/html;charset=utf-8")
		w.WriteHeader(http.StatusNotImplemented)
		_, _ = io.WriteString(w, "Unsupported method")
		return
	}
	// bridge всегда отвечает JSON: исключение → 500 {"error":"internal error"}.
	defer func() {
		if recovered := recover(); recovered != nil {
			log.Printf("bridge: panic: %v", recovered)
			s.reply(w, http.StatusInternalServerError, errBody("internal error"))
		}
	}()
	if !s.check(w, r) {
		return
	}
	var err error
	if r.Method == http.MethodPost {
		err = s.servePost(w, r)
	} else {
		err = s.serveGet(w, r)
	}
	if err != nil {
		log.Printf("bridge: %s %s: %v", r.Method, r.URL.Path, err)
		s.reply(w, http.StatusInternalServerError, errBody("internal error"))
	}
}

// errorResponse — форма ошибки lab-bridge: {"error": "..."}.
type errorResponse struct {
	Error string `json:"error"`
}

func errBody(message string) errorResponse {
	return errorResponse{Error: message}
}

// reply — как Handler.reply: JSON (ensure_ascii=False, без перевода строки),
// Content-Type "application/json; charset=utf-8", явный Content-Length,
// Cache-Control: no-store.
func (s *Server) reply(w http.ResponseWriter, status int, payload any) {
	body, err := jsonx.Marshal(payload)
	if err != nil {
		log.Printf("bridge: reply: %T", err)
		body = []byte(`{"error":"internal error"}`)
		status = http.StatusInternalServerError
	}
	header := w.Header()
	header.Set("Content-Type", "application/json; charset=utf-8")
	header.Set("Content-Length", strconv.Itoa(len(body)))
	header.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// check — Handler.check(): заголовок Authorization со схемой Bearer; куки не
// принимаются. Нет или неверный токен → 401 {"error":"unauthorized"}.
func (s *Server) check(w http.ResponseWriter, r *http.Request) bool {
	given := ""
	if header := r.Header.Get("Authorization"); strings.HasPrefix(header, "Bearer ") {
		given = header[len("Bearer "):]
	}
	expected := s.readAuth
	if r.Method == http.MethodPost {
		expected = s.controlAuth
	}
	if !s.authorized(given, expected) {
		s.reply(w, http.StatusUnauthorized, errBody("unauthorized"))
		return false
	}
	return true
}

// authorized — Handler.authorized(): токен не короче 32 символов и совпадает
// с ожидаемым (hmac.compare_digest → hmac.Equal).
func (s *Server) authorized(given, expected string) bool {
	if utf8.RuneCountInString(given) < minAuthLen {
		return false
	}
	if expected == "" {
		return false
	}
	return hmac.Equal([]byte(given), []byte(expected))
}

type healthResponse struct {
	OK bool `json:"ok"`
}

// actionResponse — ответ 202 на POST /hermes/{start|stop|restart} и др.
type actionResponse struct {
	JobID  string `json:"job_id"`
	State  string `json:"state"`
	Action string `json:"action"`
}

// serveGet — Handler._get(). Ошибки возвращаются в serveHTTP → 500.
func (s *Server) serveGet(w http.ResponseWriter, r *http.Request) error {
	path := r.URL.Path
	switch {
	case path == "/health":
		s.reply(w, http.StatusOK, healthResponse{OK: true})
	case path == "/disk":
		s.reply(w, http.StatusOK, s.diskStatus())
	case path == "/services/status":
		res, err := s.servicesStatus()
		if err != nil {
			return err
		}
		s.reply(w, http.StatusOK, res)
	case path == "/hermes/status":
		res, err := s.hermesStatus()
		if err != nil {
			return err
		}
		s.reply(w, http.StatusOK, res)
	case path == "/hermes/profiles":
		res, err := s.hermesStatus()
		if err != nil {
			return err
		}
		s.reply(w, http.StatusOK, hermesProfilesResponse{Profiles: res.Profiles})
	case path == "/hermes/logs":
		res, err := s.hermesLogs(r.URL.Query().Get("tail"))
		if err != nil {
			return err
		}
		s.reply(w, http.StatusOK, res)
	// Task 26: /omniroute/status, /omniroute/errors, /omniroute/new-key.
	case path == "/omniroute/status":
		res, err := s.omniStatus()
		if err != nil {
			return err
		}
		s.reply(w, http.StatusOK, res)
	case path == "/omniroute/errors":
		res, err := s.omniErrors(r.URL.Query().Get("limit"))
		if err != nil {
			return err
		}
		s.reply(w, http.StatusOK, res)
	case path == "/omniroute/new-key":
		s.reply(w, http.StatusOK, s.omniNewKey())
	// Task 27: /host/local-ai/status, /weekbackup/status, /weekbackup/logs,
	// /network/status.
	case path == "/host/local-ai/status":
		res, err := s.localAIStatus()
		if err != nil {
			return err
		}
		s.reply(w, http.StatusOK, res)
	case path == "/weekbackup/status":
		res, err := s.weekbackupState()
		if err != nil {
			return err
		}
		s.reply(w, http.StatusOK, res)
	case path == "/weekbackup/logs":
		res, err := s.weekbackupLogs(r.URL.Query().Get("tail"))
		if err != nil {
			return err
		}
		s.reply(w, http.StatusOK, res)
	case path == "/network/status":
		res, err := s.networkState()
		if err != nil {
			return err
		}
		s.reply(w, http.StatusOK, res)
	// Task 28: /updates/status, /modules/status.
	case path == "/updates/status":
		s.reply(w, http.StatusOK, s.updatesStatus())
	case path == "/modules/status":
		s.reply(w, http.StatusOK, s.modulesStatus())
	case strings.HasPrefix(path, "/jobs/"):
		j, ok := s.jobSnapshot(path[len("/jobs/"):])
		if !ok {
			s.reply(w, http.StatusNotFound, errBody("unknown job"))
			return nil
		}
		s.reply(w, http.StatusOK, j)
	default:
		s.reply(w, http.StatusNotFound, errBody("not found"))
	}
	return nil
}

// pathParts — path.strip("/").split("/") как в Handler._post.
func pathParts(path string) []string {
	return strings.Split(strings.Trim(path, "/"), "/")
}

// servePost — Handler._post(): авторизация уже проверена; тело читается
// только при 0 < Content-Length <= 4096 (иначе пустое, квирк Python),
// невалидный JSON/UTF-8 → 422 {"error":"invalid body"}.
func (s *Server) servePost(w http.ResponseWriter, r *http.Request) error {
	path := r.URL.Path
	parts := pathParts(path)
	length := 0
	if rawLength := r.Header.Get("Content-Length"); rawLength != "" {
		// Как int(self.headers.get("Content-Length") or 0): ValueError → 500.
		parsed, err := pyIntString(rawLength)
		if err != nil {
			return fmt.Errorf("bridge: Content-Length %q: %w", rawLength, err)
		}
		length = int(parsed)
	}
	var raw []byte
	if length > 0 && length <= maxPostBody {
		buf := make([]byte, length)
		n, err := io.ReadFull(r.Body, buf)
		if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
			return err
		}
		raw = buf[:n]
	}
	payload := any(map[string]any{})
	if len(raw) > 0 {
		if !utf8.Valid(raw) {
			// Python raw.decode() → UnicodeDecodeError (ValueError) → 422.
			s.reply(w, http.StatusUnprocessableEntity, errBody("invalid body"))
			return nil
		}
		value, err := decodeJSON(raw)
		if err != nil {
			s.reply(w, http.StatusUnprocessableEntity, errBody("invalid body"))
			return nil
		}
		payload = value
	}
	// Task 26–28 читают payload в /omniroute/keys, /updates/*, /modules/*.
	if len(parts) == 2 && parts[0] == "hermes" &&
		(parts[1] == "start" || parts[1] == "stop" || parts[1] == "restart") {
		j, err := s.startAction(hermesUnit, parts[1])
		if err != nil {
			return err
		}
		s.reply(w, http.StatusAccepted, actionResponse{JobID: j.ID, State: j.State, Action: j.Action})
		return nil
	}
	// Task 26: /omniroute/{start|stop|restart}, /omniroute/keys[/{id}].
	if len(parts) == 2 && parts[0] == "omniroute" &&
		(parts[1] == "start" || parts[1] == "stop" || parts[1] == "restart") {
		j, err := s.startAction(omniUnit, parts[1])
		if err != nil {
			return err
		}
		s.reply(w, http.StatusAccepted, actionResponse{JobID: j.ID, State: j.State, Action: j.Action})
		return nil
	}
	if path == "/omniroute/keys" {
		status, body, err := s.omniCreateKey(payload)
		if err != nil {
			return err
		}
		s.reply(w, status, body)
		return nil
	}
	if len(parts) == 3 && parts[0] == "omniroute" && parts[1] == "keys" {
		status, body, err := s.omniDeleteKey(parts[2])
		if err != nil {
			return err
		}
		s.reply(w, status, body)
		return nil
	}
	// Task 27: /weekbackup/{local|cloud|verify}.
	if len(parts) == 2 && parts[0] == "weekbackup" &&
		(parts[1] == "local" || parts[1] == "cloud" || parts[1] == "verify") {
		unit := map[string]string{"local": wbLocal, "cloud": wbCloud, "verify": wbVerify}[parts[1]]
		j, err := s.startAction(unit, "start")
		if err != nil {
			return err
		}
		s.reply(w, http.StatusAccepted, actionResponse{JobID: j.ID, State: j.State, Action: j.Action})
		return nil
	}
	// Task 28: /updates/{target}[/fix], /modules/{name}/{on|off}.
	if len(parts) == 2 && parts[0] == "updates" && isUpdateTarget(parts[1]) {
		status, body, err := s.updateStart(parts[1])
		if err != nil {
			return err
		}
		s.reply(w, status, body)
		return nil
	}
	if len(parts) == 3 && parts[0] == "updates" && parts[2] == "fix" && isUpdateTarget(parts[1]) {
		status, body, err := s.fixStart(parts[1])
		if err != nil {
			return err
		}
		s.reply(w, status, body)
		return nil
	}
	if len(parts) == 3 && parts[0] == "modules" && (parts[2] == "on" || parts[2] == "off") {
		status, body, err := s.moduleAction(parts[1], parts[2], payload)
		if err != nil {
			return err
		}
		s.reply(w, status, body)
		return nil
	}
	// Task 27: /wol/local-ai (последним, как в Python _post).
	if path == "/wol/local-ai" {
		if !localAIMACRe.MatchString(s.localAI.MAC) {
			s.reply(w, http.StatusBadRequest, errBody("MAC не задан"))
			return nil
		}
		status, body := s.wolStart()
		s.reply(w, status, body)
		return nil
	}
	s.reply(w, http.StatusNotFound, errBody("not found"))
	return nil
}
