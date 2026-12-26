package homeapp

// Приложение `homeapp orbit-ui` — порт orbit_ui.py из homeapp/app: полная
// панель Orbit за сессией владельца Homarr (iframe на приватной доске).
// Маршруты FastAPI: GET / (HTML, за владельцем), GET /client.js (без
// авторизации), GET /api/state, GET /api/qr/{uid}, POST /api/change.
// Апстримы: доска Homarr (BOARD, проверка сессии) и Orbit (ORBIT_URL, по
// умолчанию http://172.30.0.1:8765); тесты подменяют их через
// Config.BaseURLs ("board", "orbit"). Запросы к Orbit — с X-Orbit: 1;
// ответ проксируется: 400/409/503 — detail из JSON или «Проверьте
// параметры», 422/404 — свои тексты, прочие ≥400 → 502. Тело POST
// /api/change > 4.2 МБ → 413 «too large».
//
// Поведение сверено с эталоном (FastAPI 0.115.6 / Starlette 0.41.3 /
// pydantic 2.14.4, как в homeapp/requirements.txt): форма ошибок FastAPI,
// 405 с Allow и без HEAD, redirect_slashes (rstrip "/" → 307 до авторизации,
// любой метод), разбор uid как int pydantic (пробелы, знак, "_" между
// цифрами, «1.0» → 1, любая длина), Content-Type апстрима (charset=utf-8
// дописывается только к text/*), у необработанного 500 secure-заголовков
// нет (ServerErrorMiddleware снаружи secure-middleware).

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/Faton6/home-lab/internal/jsonx"
)

const (
	orbitBoard   = "http://192.168.1.100:7575" // BOARD из orbit_ui.py: доска Homarr
	orbitOrigin  = "http://192.168.1.100:7577" // ORIGIN: Origin клиента панели
	orbitHost    = "192.168.1.100"             // TrustedHostMiddleware allowed_hosts
	orbitDefault = "http://172.30.0.1:8765"    // ORBIT_URL по умолчанию

	orbitSessionTimeout = 4 * time.Second  // httpx timeout=4 у проверки сессии
	orbitProxyTimeout   = 30 * time.Second // httpx timeout=30 у запросов к Orbit
	orbitChangeLimit    = 4_200_000        // предел тела POST /api/change (байт)

	// orbitCSP — Content-Security-Policy из secure() в orbit_ui.py дословно.
	orbitCSP = "default-src 'none'; script-src 'self'; style-src 'unsafe-inline'; " +
		"img-src 'self' data:; connect-src 'self'; frame-ancestors http://192.168.1.100:7575; base-uri 'none'"
)

// orbitUI — приложение `homeapp orbit-ui` (orbit_ui.py).
type orbitUI struct {
	cfg    Config
	html   []byte
	script []byte
}

// NewOrbitUI собирает обработчик `homeapp orbit-ui`: GET /, GET /client.js,
// GET /api/state, GET /api/qr/{uid}, POST /api/change. Статика — из
// Config.Web ("web/orbit.html", "web/orbit.js"), внешние адреса — из
// Config.BaseURLs ("board", "orbit") / env ORBIT_URL.
func NewOrbitUI(cfg Config) (http.Handler, error) {
	if cfg.Web == nil {
		return nil, errors.New("homeapp: Config.Web не задан (статика orbit-ui)")
	}
	html, err := fs.ReadFile(cfg.Web, "web/orbit.html")
	if err != nil {
		return nil, fmt.Errorf("homeapp: orbit-ui: %w", err)
	}
	script, err := fs.ReadFile(cfg.Web, "web/orbit.js")
	if err != nil {
		return nil, fmt.Errorf("homeapp: orbit-ui: %w", err)
	}
	return &orbitUI{cfg: cfg, html: html, script: script}, nil
}

// ServeHTTP — secure-middleware (заголовки на все ответы), затем
// TrustedHostMiddleware, затем маршрутизация FastAPI: "/" и "/client.js" —
// только GET (HEAD → 405), "/api/state" и "/api/qr/{uid}" — только GET за
// владельцем, "/api/change" — только POST за владельцем; "/x/" → 307 на
// "/x" (redirect_slashes Starlette), прочее — 404 {"detail":"Not Found"}.
func (o *orbitUI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	header := w.Header()
	header.Set("Cache-Control", "private, no-store")
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("Content-Security-Policy", orbitCSP)
	// TrustedHostMiddleware: host = Host.split(":")[0] == 192.168.1.100.
	if strings.SplitN(r.Host, ":", 2)[0] != orbitHost {
		writePlain(w, http.StatusBadRequest, "Invalid host header")
		return
	}
	switch r.URL.Path {
	case "/":
		if !chatAllow(w, r, http.MethodGet) {
			return
		}
		if e := o.owner(r); e != nil {
			o.fail(w, e)
			return
		}
		writeBytes(w, http.StatusOK, "text/html; charset=utf-8", o.html)
	case "/client.js":
		if !chatAllow(w, r, http.MethodGet) {
			return
		}
		writeBytes(w, http.StatusOK, "text/javascript; charset=utf-8", o.script)
	case "/api/state":
		if !chatAllow(w, r, http.MethodGet) {
			return
		}
		if e := o.owner(r); e != nil {
			o.fail(w, e)
			return
		}
		o.proxy(w, r, http.MethodGet, "/api", nil)
	case "/api/change":
		if !chatAllow(w, r, http.MethodPost) {
			return
		}
		if e := o.owner(r); e != nil {
			o.fail(w, e)
			return
		}
		o.change(w, r)
	default:
		if uid, ok := orbitQRSegment(r.URL.Path); ok {
			if !chatAllow(w, r, http.MethodGet) {
				return
			}
			if e := o.owner(r); e != nil {
				o.fail(w, e)
				return
			}
			canonical, ok := orbitUID(uid)
			if !ok {
				o.fail(w, &chatError{status: http.StatusUnprocessableEntity,
					detail: []validationError{orbitIntParsing(uid)}})
				return
			}
			o.proxy(w, r, http.MethodGet, "/api/qr/"+canonical, nil)
			return
		}
		if target, ok := orbitSlashed(r.URL.Path); ok {
			location := "http://" + r.Host + (&url.URL{Path: target}).EscapedPath()
			header.Set("Location", location)
			w.WriteHeader(http.StatusTemporaryRedirect)
			return
		}
		o.fail(w, &chatError{status: http.StatusNotFound})
	}
}

// orbitQRSegment — сегмент uid маршрута /api/qr/{uid}: ровно один непустой
// сегмент без "/" (как path-параметр Starlette [^/]+).
func orbitQRSegment(path string) (string, bool) {
	const prefix = "/api/qr/"
	if !strings.HasPrefix(path, prefix) {
		return "", false
	}
	uid := path[len(prefix):]
	if uid == "" || strings.Contains(uid, "/") {
		return "", false
	}
	return uid, true
}

// orbitSlashed — redirect_slashes Starlette: путь с хвостовыми "/" после
// rstrip("/") совпал с маршрутом → 307 на абсолютный URL (до авторизации,
// независимо от метода).
func orbitSlashed(path string) (string, bool) {
	if len(path) < 2 || path[len(path)-1] != '/' {
		return "", false
	}
	trimmed := strings.TrimRight(path, "/")
	switch trimmed {
	case "/client.js", "/api/state", "/api/change":
		return trimmed, true
	}
	if _, ok := orbitQRSegment(trimmed); ok {
		return trimmed, true
	}
	return "", false
}

// orbitIntParsing — ошибка валидации FastAPI pydantic v2 для path-параметра
// uid: int (int_parsing), input — исходное (декодированное) значение.
func orbitIntParsing(input string) validationError {
	encoded, err := jsonx.Marshal(input)
	if err != nil {
		encoded = []byte("null")
	}
	return validationError{
		Type:  "int_parsing",
		Loc:   []any{"path", "uid"},
		Msg:   "Input should be a valid integer, unable to parse string as an integer",
		Input: json.RawMessage(encoded),
	}
}

// orbitUID — разбор path-параметра uid: int в pydantic v2 (lax str→int):
// пробелы по краям, знак, ASCII-цифры с одиночными '_' между цифрами,
// необязательная дробная часть из одних нулей («1.0» → 1); длина не
// ограничена. Возвращает каноническую запись str(int(s)) или false.
func orbitUID(raw string) (string, bool) {
	s := strings.TrimFunc(raw, unicode.IsSpace)
	negative := false
	if s != "" && (s[0] == '+' || s[0] == '-') {
		negative = s[0] == '-'
		s = s[1:]
	}
	if dot := strings.IndexByte(s, '.'); dot >= 0 {
		frac := s[dot+1:]
		s = s[:dot]
		if frac == "" {
			return "", false
		}
		for i := 0; i < len(frac); i++ {
			if frac[i] != '0' {
				return "", false
			}
		}
	}
	if s == "" {
		return "", false
	}
	var digits strings.Builder
	underscore := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '_' {
			if i == 0 || i == len(s)-1 || underscore {
				return "", false
			}
			underscore = true
			continue
		}
		if c < '0' || c > '9' {
			return "", false
		}
		underscore = false
		digits.WriteByte(c)
	}
	if underscore {
		return "", false
	}
	canonical := strings.TrimLeft(digits.String(), "0")
	if canonical == "" {
		return "0", true
	}
	if negative {
		return "-" + canonical, true
	}
	return canonical, true
}

// --- Владелец: зависимость owner() из orbit_ui.py ---

// owner — проверка владельца. POST требует Origin=ORIGIN и X-Home-Orbit: 1
// (→ 403); без кук *.session-token/*-session-token *** ORBIT_OWNER — 401;
// сессия Homarr (BOARD/api/auth/session) должна вернуть 200 и JSON-объект
// с user.id == ORBIT_OWNER, иначе 403 (status != 200 — тоже 403, но только
// после разбора JSON); сбой, таймаут или не-JSON — 503; user truthy-не-
// словарь — 500 (AttributeError, как в Python).
func (o *orbitUI) owner(r *http.Request) *chatError {
	if r.Method == http.MethodPost &&
		(r.Header.Get("Origin") != orbitOrigin || r.Header.Get("X-Home-Orbit") != "1") {
		return &chatError{status: http.StatusForbidden}
	}
	cookie := chatCookies(r.Header.Get("Cookie"))
	owner := o.cfg.env("ORBIT_OWNER")
	if cookie == "" || owner == "" {
		return &chatError{status: http.StatusUnauthorized}
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet,
		o.cfg.baseURL("board", orbitBoard)+"/api/auth/session", nil)
	if err != nil {
		return &chatError{status: http.StatusServiceUnavailable}
	}
	req.Header.Set("Cookie", cookie)
	client := o.cfg.client(orbitSessionTimeout, false)
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if err != nil {
		return &chatError{status: http.StatusServiceUnavailable}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return &chatError{status: http.StatusServiceUnavailable}
	}
	var session any
	if err := json.Unmarshal(data, &session); err != nil {
		return &chatError{status: http.StatusServiceUnavailable} // ValueError → 503
	}
	if resp.StatusCode != http.StatusOK {
		return &chatError{status: http.StatusForbidden}
	}
	obj, ok := session.(map[string]any)
	if !ok {
		return &chatError{status: http.StatusForbidden} // не dict
	}
	user := obj["user"]
	if !truthy(user) {
		return &chatError{status: http.StatusForbidden} // (user or {}) → {}
	}
	fields, ok := user.(map[string]any)
	if !ok {
		// AttributeError в orbit_ui.py: у не-словаря нет .get — 500.
		log.Printf("homeapp orbit-ui: owner: user is %T, not an object", user)
		return &chatError{status: http.StatusInternalServerError}
	}
	if id, ok := fields["id"].(string); !ok || id != owner {
		return &chatError{status: http.StatusForbidden}
	}
	return nil
}

// --- Ответы об ошибках ---

// fail — HTTPException FastAPI формой {"detail": ...}; необработанный 500
// (detail == nil) — текстом «Internal Server Error», как ServerErrorMiddleware
// Starlette: secure-middleware не успевает добавить заголовки, поэтому у 500
// их нет (в Python проверено пробой).
func (o *orbitUI) fail(w http.ResponseWriter, e *chatError) {
	if e.status == http.StatusInternalServerError && e.detail == nil {
		header := w.Header()
		header.Del("Cache-Control")
		header.Del("Referrer-Policy")
		header.Del("Content-Security-Policy")
	}
	writeChatError(w, e)
}

// internal — необработанная ошибка (чтение тела и т.п.): в лог, клиенту 500.
func (o *orbitUI) internal(w http.ResponseWriter, err error) {
	log.Printf("homeapp orbit-ui: internal error: %v", err)
	o.fail(w, &chatError{status: http.StatusInternalServerError})
}

// --- Проксирование Orbit ---

// orbitBase — базовый адрес Orbit: BaseURLs["orbit"] (тесты) → env
// ORBIT_URL → прод-дефолт; хвостовые "/" срезаются (rstrip("/") в Python).
func (o *orbitUI) orbitBase() string {
	if override := o.cfg.BaseURLs["orbit"]; override != "" {
		return strings.TrimRight(override, "/")
	}
	base := o.cfg.env("ORBIT_URL")
	if base == "" {
		base = orbitDefault
	}
	return strings.TrimRight(base, "/")
}

// orbitCall — _orbit из orbit_ui.py: запрос к Orbit с X-Orbit: 1 (body != nil
// — Content-Type: application/json, даже для пустого тела), таймаут 30 с,
// без прокси и редиректов. Ошибка сети/чтения → 502 «orbit unreachable»;
// 400/409/503 — detail из JSON-объекта (строка) или «Проверьте параметры»;
// 422 → 422 «Проверьте формат полей, приоритет и лимит»; 404 → 404 «orbit:
// not found»; прочие ≥400 → 502 «orbit returned an error». Успех — тело и
// Content-Type апстрима (orbit-ui отдаёт их всегда со статусом 200).
func (o *orbitUI) orbitCall(r *http.Request, method, path string, body []byte) (string, []byte, *chatError) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(r.Context(), method, o.orbitBase()+path, reader)
	if err != nil {
		return "", nil, &chatError{status: http.StatusBadGateway, detail: "orbit unreachable"}
	}
	req.Header.Set("X-Orbit", "1")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := o.cfg.client(orbitProxyTimeout, false)
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if err != nil {
		return "", nil, &chatError{status: http.StatusBadGateway, detail: "orbit unreachable"}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", nil, &chatError{status: http.StatusBadGateway, detail: "orbit unreachable"}
	}
	switch resp.StatusCode {
	case http.StatusBadRequest, http.StatusConflict, http.StatusServiceUnavailable:
		return "", nil, &chatError{status: resp.StatusCode, detail: orbitDetail(raw)}
	case http.StatusUnprocessableEntity:
		return "", nil, &chatError{status: http.StatusUnprocessableEntity, detail: "Проверьте формат полей, приоритет и лимит"}
	case http.StatusNotFound:
		return "", nil, &chatError{status: http.StatusNotFound, detail: "orbit: not found"}
	}
	if resp.StatusCode >= http.StatusBadRequest {
		return "", nil, &chatError{status: http.StatusBadGateway, detail: "orbit returned an error"}
	}
	return resp.Header.Get("Content-Type"), raw, nil
}

// orbitDetail — detail из JSON-объекта ответа Orbit (только строка), иначе
// «Проверьте параметры» (в Python: isinstance(detail, str)).
func orbitDetail(raw []byte) string {
	var value any
	if err := json.Unmarshal(raw, &value); err == nil {
		if obj, ok := value.(map[string]any); ok {
			if detail, ok := obj["detail"].(string); ok {
				return detail
			}
		}
	}
	return "Проверьте параметры"
}

// orbitMediaType — Content-Type ответа Orbit как у Starlette Response:
// отсутствующий → application/json; для text/* без charset дописывается
// «; charset=utf-8».
func orbitMediaType(contentType string) string {
	if contentType == "" {
		contentType = "application/json"
	}
	if strings.HasPrefix(contentType, "text/") && !strings.Contains(strings.ToLower(contentType), "charset=") {
		contentType += "; charset=utf-8"
	}
	return contentType
}

// proxy — выполнить запрос к Orbit и отдать ответ как 200 с Content-Type
// апстрима (Starlette Response(content=r.content, media_type=...)).
func (o *orbitUI) proxy(w http.ResponseWriter, r *http.Request, method, path string, body []byte) {
	contentType, raw, e := o.orbitCall(r, method, path, body)
	if e != nil {
		o.fail(w, e)
		return
	}
	writeBytes(w, http.StatusOK, orbitMediaType(contentType), raw)
}

// change — POST /api/change: тело читается целиком (request.body()), > 4.2 МБ
// → 413 «too large» без вызова Orbit, иначе — POST ORBIT/api с телом как есть.
func (o *orbitUI) change(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		o.internal(w, fmt.Errorf("orbit-ui: change: чтение тела: %w", err))
		return
	}
	if len(body) > orbitChangeLimit {
		o.fail(w, &chatError{status: http.StatusRequestEntityTooLarge, detail: "too large"})
		return
	}
	if body == nil {
		body = []byte{} // пустое тело — не nil: Content-Type всё равно ставится
	}
	o.proxy(w, r, http.MethodPost, "/api", body)
}
