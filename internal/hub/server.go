package hub

// HTTP-слой hub — порт hub/server.py: security-заголовки, /health, /entry,
// статика до авторизации, сервис-токен STUDIO_SERVICE_TOKEN, сессии (кука hub),
// rate-limit /login (10 неудач/60 с), POST-проверки (X-Home, Content-Type,
// лимиты тела), /login, /connections, /logout, /diagnose, /state, /pair.
// Маршруты действий, экспорта, медиа и viblearn добавляют Task 9/10.

import (
	"bytes"
	"crypto/hmac"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/Faton6/home-lab/internal/jsonx"
)

// srvState — рантайм-состояние HTTP-слоя hub (аналог глобалов sessions,
// failures, checks и lock guard из hub/server.py).
type srvState struct {
	mu       sync.Mutex
	sessions map[string]float64 // sid → unix-время истечения (секунды)
	failures []float64          // unix-время неудачных попыток пароля
	checks   map[string]bool    // health из probe()
}

// securityHeaders — заголовки безопасности, которые Python ставит на каждый ответ.
var securityHeaders = [][2]string{
	{"X-Content-Type-Options", "nosniff"},
	{"Referrer-Policy", "no-referrer"},
	{"Cache-Control", "private, no-store"},
	{"Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; object-src 'none'; base-uri 'none'; form-action 'self'"},
}

// staticMime — статические файлы hub/web и их Content-Type (как в server.py).
var staticMime = map[string]string{
	"/":                "text/html; charset=utf-8",
	"/index.html":      "text/html; charset=utf-8",
	"/ui.js":           "application/javascript",
	"/ui.css":          "text/css",
	"/icon.svg":        "image/svg+xml",
	"/app.webmanifest": "application/manifest+json",
	"/study.js":        "application/javascript",
	"/study.css":       "text/css",
	"/sw.js":           "application/javascript",
}

// errBadRequest — ValueError/TypeError/KeyError/IndexError в Python: 400.
var errBadRequest = errors.New("hub: bad request")

// reply — отправка ответа как send() в hub/server.py: Content-Type и
// Content-Length всегда явные, для HEAD тело не пишется.
type reply struct {
	w    http.ResponseWriter
	head bool
	sent bool
}

func (p *reply) send(status int, mime string, body []byte) {
	if p.sent {
		return
	}
	p.sent = true
	if mime == "" {
		mime = "application/json"
	}
	h := p.w.Header()
	h.Set("Content-Type", mime)
	h.Set("Content-Length", strconv.Itoa(len(body)))
	p.w.WriteHeader(status)
	if !p.head && len(body) > 0 {
		_, _ = p.w.Write(body)
	}
}

func (p *reply) json(status int, v any) error {
	body, err := jsonx.Marshal(v)
	if err != nil {
		return err
	}
	p.send(status, "application/json", body)
	return nil
}

// sendReader — ответ с потоковым телом известной длины: Content-Type и
// Content-Length задаются явно, для HEAD тело не пишется (как send() с
// генератором и size в hub/server.py).
func (p *reply) sendReader(status int, mime string, length int64, body io.Reader) {
	if p.sent {
		return
	}
	p.sent = true
	if mime == "" {
		mime = "application/json"
	}
	h := p.w.Header()
	h.Set("Content-Type", mime)
	h.Set("Content-Length", strconv.FormatInt(length, 10))
	p.w.WriteHeader(status)
	if p.head || body == nil || length <= 0 {
		return
	}
	_, _ = io.CopyN(p.w, body, length)
}

// orderedObject — JSON-объект с сохранением порядка ключей (Python dict):
// используется для /diagnose (порядок diagnose()) и /state.
type orderedObject struct {
	keys   []string
	values map[string]any
}

func newOrdered() *orderedObject {
	return &orderedObject{values: map[string]any{}}
}

func (o *orderedObject) set(key string, value any) {
	if _, exists := o.values[key]; !exists {
		o.keys = append(o.keys, key)
	}
	o.values[key] = value
}

func (o *orderedObject) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, key := range o.keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		encodedKey, err := jsonx.Marshal(key)
		if err != nil {
			return nil, err
		}
		encodedValue, err := jsonx.Marshal(o.values[key])
		if err != nil {
			return nil, err
		}
		buf.Write(encodedKey)
		buf.WriteByte(':')
		buf.Write(encodedValue)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// Handler возвращает HTTP-обработчик со всеми маршрутами hub.
func (a *App) Handler() http.Handler {
	if a.handler == nil {
		return http.HandlerFunc(a.serveHTTP)
	}
	return a.handler
}

func (a *App) serveHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	for _, header := range securityHeaders {
		h.Set(header[0], header[1])
	}
	p := &reply{w: w, head: r.Method == http.MethodHead}
	err := a.route(p, r)
	if err == nil || p.sent {
		return
	}
	switch {
	case errors.Is(err, errBadRequest):
		p.send(http.StatusBadRequest, "", nil)
	case errors.Is(err, fs.ErrNotExist):
		p.send(http.StatusNotFound, "", nil)
	default:
		// Как print(type(exc).__name__) в Python — без текста ошибки.
		log.Printf("hub: %T", err)
		p.send(http.StatusInternalServerError, "", nil)
	}
}

func (a *App) route(p *reply, r *http.Request) error {
	path, method := r.URL.Path, r.Method

	if path == "/health" {
		return p.json(http.StatusOK, map[string]any{"ok": true})
	}
	if method != http.MethodGet && method != http.MethodPost && method != http.MethodHead {
		p.send(http.StatusMethodNotAllowed, "", nil)
		return nil
	}
	if path == "/entry" && method == http.MethodGet {
		return p.json(http.StatusOK, map[string]any{"origin": a.Origin()})
	}
	if mime, ok := staticMime[path]; ok {
		return a.serveStatic(p, path, mime)
	}

	service, err := a.serviceToken(r)
	if err != nil {
		return errBadRequest
	}
	password := a.env("HUB_PASSWORD")
	if !service && (password == "" || utf8.RuneCountInString(password) < 16) {
		p.send(http.StatusServiceUnavailable, "", nil)
		return nil
	}
	if service && method != http.MethodPost && !serviceAllowed(path, method, nil) {
		p.send(http.StatusForbidden, "", nil)
		return nil
	}
	sid := ""
	if cookie, err := r.Cookie("hub"); err == nil {
		sid = cookie.Value
	}

	var req any
	if method == http.MethodPost {
		if r.Header.Get("X-Home") != "1" || r.Header.Get("Content-Type") != "application/json" {
			p.send(http.StatusForbidden, "", nil)
			return nil
		}
		// int(CONTENT_LENGTH or 0): без Content-Length (chunked) → 0 → 400.
		size := r.ContentLength
		limit := int64(100000)
		if path == "/agent/study" || path == "/study" {
			limit = 950000
		}
		if size <= 0 || size >= limit {
			p.send(http.StatusBadRequest, "", nil)
			return nil
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, size))
		if err != nil || int64(len(raw)) != size {
			return errBadRequest
		}
		req, err = decodeJSON(raw)
		if err != nil {
			return errBadRequest
		}
		if service && !serviceAllowed(path, method, req) {
			p.send(http.StatusForbidden, "", nil)
			return nil
		}
		// POST /agent/study: приём пакета курса (study.ingest) по pairing-токену
		// STUDY_AGENT_TOKEN или выданному device (connectors.paired в Python).
		if path == "/agent/study" {
			if !a.Paired(r.Header.Get("Authorization")) {
				p.send(http.StatusForbidden, "", nil)
				return nil
			}
			result, err := a.ingestStudy(r.Context(), req)
			if err != nil {
				return err
			}
			return p.json(http.StatusOK, result)
		}
		if path == "/pair" {
			object, ok := req.(map[string]any)
			if !ok {
				return fmt.Errorf("hub: /pair: тело не объект (%T)", req) // AttributeError → 500
			}
			token, ok, err := a.ExchangePair(pyStr(object["code"]))
			if err != nil {
				return err // ошибка записи connections.json → 500 (OSError в Python)
			}
			if !ok {
				p.send(http.StatusForbidden, "", nil)
				return nil
			}
			return p.json(http.StatusOK, map[string]string{"token": token})
		}
		if path == "/login" || path == "/connections" {
			return a.postAuth(p, r, path, sid, service, req)
		}
	}
	// /delivery/{exp}/{mac}/{name}: билет проверяется до сессии (LIVE=1,
	// exp >= now, HMAC-SHA256(name/exp)); иначе обычная проверка сессии.
	delivery, isDelivery := parseDelivery(path)
	if isDelivery {
		exp, _ := strconv.ParseInt(delivery.exp, 10, 64) // ровно 10 цифр — влезает в int64
		if a.env("LIVE") != "1" || float64(exp) < a.nowSec() ||
			!hmac.Equal([]byte(delivery.mac), []byte(ticketString(a.env("HUB_PASSWORD"), delivery.name, delivery.exp))) {
			p.send(http.StatusForbidden, "", nil)
			return nil
		}
	} else if !service && !a.sessionValid(sid) {
		p.send(http.StatusUnauthorized, "", nil)
		return nil
	}
	if path == "/connections" && method == http.MethodGet {
		if a.Origin() == "" {
			p.send(http.StatusForbidden, "", nil)
			return nil
		}
		return p.json(http.StatusOK, a.DescribeConnections())
	}
	if path == "/logout" && method == http.MethodPost {
		a.srv.mu.Lock()
		delete(a.srv.sessions, sid)
		a.srv.mu.Unlock()
		return p.json(http.StatusOK, map[string]any{"ok": true})
	}
	// POST /study (viblearn): study.handle(req); ошибки валидации → 400.
	if path == "/study" && method == http.MethodPost {
		object, ok := req.(map[string]any)
		if !ok {
			return errBadRequest // TypeError: req["op"] у не-объекта → 400
		}
		result, err := a.handleStudy(r.Context(), object)
		if err != nil {
			return err
		}
		return p.json(http.StatusOK, result)
	}
	if path == "/diagnose" && method == http.MethodPost {
		return a.postDiagnose(p, r)
	}
	if path == "/state" {
		state, err := a.state(r.URL.RawQuery)
		if err != nil {
			return err
		}
		return p.json(http.StatusOK, state)
	}
	if path == "/action" && method == http.MethodPost {
		object, ok := req.(map[string]any)
		if !ok {
			return errBadRequest // TypeError: req["action"] у не-объекта → 400
		}
		if err := a.action(r.Context(), object); err != nil {
			if errors.Is(err, errStale) {
				p.send(http.StatusConflict, "", nil)
				return nil
			}
			return err
		}
		return p.json(http.StatusOK, map[string]any{"ok": true})
	}
	if idStr, ok := exportID(path); ok {
		return a.serveExport(p, r, idStr)
	}
	if isDelivery || mediaPattern.MatchString(path) {
		return a.serveMedia(p, r, path)
	}
	p.send(http.StatusNotFound, "", nil)
	return nil
}

func (a *App) serveStatic(p *reply, path, mime string) error {
	name := strings.TrimPrefix(path, "/")
	if name == "" {
		name = "index.html"
	}
	body, err := fs.ReadFile(a.cfg.Web, "web/"+name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			p.send(http.StatusNotFound, "", nil)
			return nil
		}
		return err
	}
	p.send(http.StatusOK, mime, body)
	return nil
}

func isASCII(value string) bool {
	for i := 0; i < len(value); i++ {
		if value[i] >= 0x80 {
			return false
		}
	}
	return true
}

// serviceToken — сервис-токен STUDIO_SERVICE_TOKEN (≥32 символа) в
// Authorization: "Bearer …". Не-ASCII строки в hmac.compare_digest Python
// бросают TypeError → 400; длина проверяется до сравнения (short-circuit).
func (a *App) serviceToken(r *http.Request) (bool, error) {
	expected := a.env("STUDIO_SERVICE_TOKEN")
	if utf8.RuneCountInString(expected) < 32 {
		return false, nil
	}
	auth := r.Header.Get("Authorization")
	if !isASCII(auth) || !isASCII(expected) {
		return false, errBadRequest
	}
	return hmac.Equal([]byte(auth), []byte("Bearer "+expected)), nil
}

// serviceAllowed — что разрешено сервис-токену (service_allowed в Python):
// чтение /state и ограниченные POST /study, /action.
func serviceAllowed(path, method string, req any) bool {
	if method == http.MethodGet {
		return path == "/state"
	}
	if method != http.MethodPost {
		return false
	}
	object, ok := req.(map[string]any)
	if !ok {
		return false
	}
	switch path {
	case "/study":
		op, _ := object["op"].(string)
		switch op {
		case "catalog", "read", "answer", "clock":
			return true
		}
	case "/action":
		action, _ := object["action"].(string)
		switch action {
		case "save", "reject", "restore", "cancel", "generate", "retry", "slot":
			return true
		}
	}
	return false
}

// nowSec — текущее время в секундах (time.time() в Python).
func (a *App) nowSec() float64 {
	return float64(a.cfg.Now().UnixNano()) / 1e9
}

// sessionValid — sessions.get(sid, 0) >= time.time(): сессия есть и не истекла.
func (a *App) sessionValid(sid string) bool {
	a.srv.mu.Lock()
	defer a.srv.mu.Unlock()
	expires, ok := a.srv.sessions[sid]
	if !ok {
		return false
	}
	return !(expires < a.nowSec())
}

// healthChecks — копия checks (health=checks.copy() в state()).
func (a *App) healthChecks() map[string]bool {
	a.srv.mu.Lock()
	defer a.srv.mu.Unlock()
	out := make(map[string]bool, len(a.srv.checks))
	for name, ok := range a.srv.checks {
		out[name] = ok
	}
	return out
}

// postAuth — общая часть POST /login и POST /connections после проверок
// заголовков и тела: сессия/Origin для /connections, rate-limit 10 неудач за
// 60 с (общий на /login и /connections), пароль, затем действие.
func (a *App) postAuth(p *reply, r *http.Request, path, sid string, service bool, req any) error {
	if path == "/connections" {
		if !service && !a.sessionValid(sid) {
			p.send(http.StatusUnauthorized, "", nil)
			return nil
		}
		origin := a.Origin()
		if !service {
			// Нужен HTTPS-origin из PUBLIC_URL. KeenDNS-прокси вырезает Origin
			// (и переписывает Host), поэтому без Origin запрос допускаем: его всё
			// равно защищают SameSite=Strict cookie, X-Home и JSON без CORS.
			requestOrigin := r.Header.Get("Origin")
			if !strings.HasPrefix(origin, "https://") || (requestOrigin != "" && requestOrigin != origin) {
				p.send(http.StatusForbidden, "", nil)
				return nil
			}
		}
	}

	a.srv.mu.Lock()
	now := a.nowSec()
	kept := make([]float64, 0, len(a.srv.failures))
	for _, t := range a.srv.failures {
		if t > now-60 {
			kept = append(kept, t)
		}
	}
	a.srv.failures = kept
	if len(a.srv.failures) >= 10 {
		a.srv.mu.Unlock()
		p.send(http.StatusTooManyRequests, "", nil)
		return nil
	}
	object, ok := req.(map[string]any)
	if !ok {
		a.srv.mu.Unlock()
		return errBadRequest // TypeError: req["password"] у не-объекта
	}
	password, has := object["password"]
	if !has {
		a.srv.mu.Unlock()
		return errBadRequest // KeyError: req["password"]
	}
	if !hmac.Equal([]byte(pyStr(password)), []byte(a.env("HUB_PASSWORD"))) {
		a.srv.failures = append(a.srv.failures, now)
		a.srv.mu.Unlock()
		p.send(http.StatusUnauthorized, "", nil)
		return nil
	}
	if path == "/connections" {
		a.srv.mu.Unlock()
		return a.postConnections(p, r, object)
	}
	for key, expires := range a.srv.sessions {
		if expires < now {
			delete(a.srv.sessions, key)
		}
	}
	token := randomToken(32)
	a.srv.sessions[token] = now + 43200
	a.srv.mu.Unlock()
	cookie := "hub=" + token + "; Path=/; HttpOnly; SameSite=Strict; Max-Age=43200"
	if a.Origin() != "" {
		cookie += "; Secure"
	}
	p.w.Header().Add("Set-Cookie", cookie)
	return p.json(http.StatusOK, map[string]any{"ok": true})
}

// postConnections — POST /connections после успешной проверки пароля:
// actions pair/revoke/saveKeys/resetKeys (как в hub/server.py).
func (a *App) postConnections(p *reply, r *http.Request, req map[string]any) error {
	action := "saveKeys"
	isString := true
	if value, has := req["action"]; has {
		action, isString = value.(string)
	}
	if isString && (action == "pair" || action == "revoke") {
		result, err := a.IssuePair(action == "revoke")
		if err != nil {
			return err // OSError записи connections.json → 500
		}
		return p.json(http.StatusOK, result)
	}
	if !isString || (action != "saveKeys" && action != "resetKeys") {
		p.send(http.StatusBadRequest, "", nil)
		return nil
	}
	rawValues, has := req["values"]
	valuesMap, ok := rawValues.(map[string]any)
	if !has || !ok || len(valuesMap) == 0 {
		p.send(http.StatusBadRequest, "", nil)
		return nil
	}
	publication := false
	for key := range valuesMap {
		if publicationFields[key] {
			publication = true
			break
		}
	}
	if publication {
		// Serialize the context change with the dispatch claim.
		ctx := r.Context()
		sending := false
		err := a.store.writeTx(ctx, func(conn *sql.Conn) error {
			var one int
			err := conn.QueryRowContext(ctx, "SELECT 1 FROM posts WHERE state='sending'").Scan(&one)
			switch {
			case err == nil:
				sending = true
			case errors.Is(err, sql.ErrNoRows):
			default:
				return err
			}
			return nil
		})
		if err != nil {
			return err
		}
		if sending {
			return p.json(http.StatusConflict, map[string]string{"error": "sending"})
		}
	}
	// update(values): сначала неизвестные поля (ValueError() → field ""),
	// затем по значению: nil — удалить ключ, не-строка/pattern → field=key.
	for key := range valuesMap {
		if !fieldSet[key] {
			return p.json(http.StatusUnprocessableEntity, map[string]string{"field": ""})
		}
	}
	values := make(map[string]*string, len(valuesMap))
	for key, raw := range valuesMap {
		if raw == nil {
			values[key] = nil
			continue
		}
		text, ok := raw.(string)
		if !ok {
			return p.json(http.StatusUnprocessableEntity, map[string]string{"field": key})
		}
		values[key] = &text
	}
	badField, err := a.UpdateConnections(values)
	if err != nil {
		if errors.Is(err, ErrInvalid) {
			return p.json(http.StatusUnprocessableEntity, map[string]string{"field": badField})
		}
		// OSError записи connections.json → 503 {"error":"storage"}.
		return p.json(http.StatusServiceUnavailable, map[string]string{"error": "storage"})
	}
	return p.json(http.StatusOK, map[string]any{"ok": true})
}

// diagnoseOrder — канонический порядок ключей /diagnose как в
// hub/connections.py::diagnose() (+ "Web Push" из server.py); лишние ключи
// дописываются сортированно в конец.
var diagnoseOrder = []string{
	"Immich", "Nextcloud", "Collabora", "Portainer",
	"Immich · поиск", "DeepSeek", "Hermes · Gateway", "Ollama", "Telegram · личный чат",
	"Telegram · канал", "X · профиль", "LinkedIn · профиль (OpenID)", "Instagram · профиль", "Immich · альбом",
	"Hermes · курсы", "Web Push",
}

// postDiagnose — POST /diagnose: результат Diagnose() в Python-порядке ключей
// плюс "Web Push" (подписки из settings.devices при заданном PUSH_CONTACT).
func (a *App) postDiagnose(p *reply, r *http.Request) error {
	ctx := r.Context()
	result := a.Diagnose(ctx)
	webPush := "Не настроено"
	if a.env("PUSH_CONTACT") != "" {
		count := 0
		err := a.store.readTx(ctx, func(conn *sql.Conn) error {
			value, err := a.setting(ctx, conn, "devices", []any{})
			if err != nil {
				return err
			}
			n, err := pyLen(value)
			if err != nil {
				return errBadRequest // len(None) → TypeError → 400
			}
			count = n
			return nil
		})
		if err != nil {
			return err
		}
		webPush = "Подписок: " + strconv.Itoa(count)
	}
	result["Web Push"] = webPush
	return p.json(http.StatusOK, orderedDiagnose(result))
}

func orderedDiagnose(result map[string]string) *orderedObject {
	out := newOrdered()
	seen := make(map[string]bool, len(result))
	for _, key := range diagnoseOrder {
		if value, ok := result[key]; ok {
			out.set(key, value)
			seen[key] = true
		}
	}
	var extra []string
	for key := range result {
		if !seen[key] {
			extra = append(extra, key)
		}
	}
	sort.Strings(extra)
	for _, key := range extra {
		out.set(key, result[key])
	}
	return out
}
