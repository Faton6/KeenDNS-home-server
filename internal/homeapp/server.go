package homeapp

import (
	"bytes"
	"crypto/hmac"
	"encoding/json"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Faton6/home-lab/internal/jsonx"
)

// api — приложение `homeapp api` (main.py): /health, /studio/* и /studio/ideas*.
type api struct {
	cfg Config
}

// NewAPI собирает HTTP-обработчик `homeapp api`: /health, /studio/*,
// /studio/ideas*, /calendar/*, /lab/* (прокси к hub, каталогу, lab-bridge и Orbit).
func NewAPI(cfg Config) (http.Handler, error) {
	a := &api{cfg: cfg}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", a.health)
	mux.HandleFunc("GET /studio/state", a.route(false, a.studioState))
	mux.HandleFunc("POST /studio/posts/{post_id}/action", a.route(true, a.transition))
	mux.HandleFunc("POST /studio/posts/{post_id}/save", a.route(true, a.save))
	mux.HandleFunc("POST /studio/generate", a.route(true, a.generate))
	mux.HandleFunc("POST /studio/retry", a.route(true, a.retry))
	mux.HandleFunc("POST /studio/slot", a.route(true, a.slot))
	mux.HandleFunc("GET /studio/ideas", a.route(false, a.inbox))
	mux.HandleFunc("POST /studio/ideas", a.route(true, a.remember))
	mux.HandleFunc("POST /studio/ideas/{idea_id}/archive", a.route(true, a.archive))
	mux.HandleFunc("GET /studio/courses", a.route(false, a.courses))
	mux.HandleFunc("GET /studio/courses/{cid}/lessons/{idx}", a.route(false, a.lesson))
	mux.HandleFunc("GET /studio/courses/{cid}/lessons/{idx}/quiz", a.route(false, a.quiz))
	mux.HandleFunc("POST /studio/courses/{cid}/lessons/{idx}/answer", a.route(true, a.answer))
	mux.HandleFunc("GET /calendar/{token}", a.calendar)
	mux.HandleFunc("GET /lab/catalog", a.route(false, a.catalogState))
	mux.HandleFunc("POST /lab/catalog/plan", a.route(true, a.catalogPlan))
	mux.HandleFunc("POST /lab/catalog/install", a.route(true, a.catalogInstall))
	mux.HandleFunc("POST /lab/catalog/domain", a.route(true, a.catalogDomain))
	mux.HandleFunc("GET /lab/hermes/status", a.route(false, a.labHermesStatus))
	mux.HandleFunc("GET /lab/hermes/logs", a.route(false, a.labHermesLogs))
	mux.HandleFunc("POST /lab/hermes/{action}", a.route(true, a.labHermesAction))
	mux.HandleFunc("GET /lab/jobs/{job_id}", a.route(false, a.labJob))
	mux.HandleFunc("GET /lab/services", a.route(false, a.labServices))
	mux.HandleFunc("GET /lab/omniroute/status", a.route(false, a.labOmnirouteStatus))
	mux.HandleFunc("GET /lab/omniroute/errors", a.route(false, a.labOmnirouteErrors))
	mux.HandleFunc("POST /lab/omniroute/keys", a.route(true, a.labOmnirouteKeyCreate))
	mux.HandleFunc("POST /lab/omniroute/keys/{key_id}/revoke", a.route(true, a.labOmnirouteKeyRevoke))
	mux.HandleFunc("GET /lab/omniroute/new-key", a.route(false, a.labOmnirouteNewKey))
	mux.HandleFunc("POST /lab/omniroute/{action}", a.route(true, a.labOmnirouteAction))
	mux.HandleFunc("GET /lab/weekbackup/status", a.route(false, a.labWeekbackupStatus))
	mux.HandleFunc("GET /lab/weekbackup/logs", a.route(false, a.labWeekbackupLogs))
	mux.HandleFunc("POST /lab/weekbackup/{action}", a.route(true, a.labWeekbackupAction))
	mux.HandleFunc("GET /lab/network/status", a.route(false, a.labNetworkStatus))
	mux.HandleFunc("GET /lab/local-ai/status", a.route(false, a.labLocalAIStatus))
	mux.HandleFunc("POST /lab/local-ai/wol", a.route(true, a.labLocalAIWol))
	mux.HandleFunc("GET /lab/orbit/state", a.route(false, a.labOrbitState))
	mux.HandleFunc("POST /lab/orbit/change", a.route(true, a.labOrbitChange))
	mux.HandleFunc("POST /lab/orbit/users", a.route(true, a.labOrbitUserAdd))
	mux.HandleFunc("POST /lab/orbit/users/{uid}/rotate", a.route(true, a.labOrbitUserRotate))
	mux.HandleFunc("POST /lab/orbit/users/{uid}/remove", a.route(true, a.labOrbitUserRemove))
	mux.HandleFunc("POST /lab/orbit/users/{uid}/endpoint", a.route(true, a.labOrbitUserEndpoint))
	mux.HandleFunc("POST /lab/orbit/providers", a.route(true, a.labOrbitProviderAdd))
	mux.HandleFunc("POST /lab/orbit/providers/{pid}/edit", a.route(true, a.labOrbitProviderEdit))
	mux.HandleFunc("POST /lab/orbit/providers/{pid}/{op}", a.route(true, a.labOrbitProviderOp))
	mux.HandleFunc("POST /lab/orbit/rules", a.route(true, a.labOrbitRules))
	mux.HandleFunc("POST /lab/orbit/usage", a.route(true, a.labOrbitUsage))
	mux.HandleFunc("GET /lab/updates/status", a.route(false, a.labUpdatesStatus))
	mux.HandleFunc("POST /lab/updates/{target}", a.route(true, a.labUpdatesRun))
	mux.HandleFunc("POST /lab/updates/{target}/fix", a.route(true, a.labUpdatesFix))
	mux.HandleFunc("GET /lab/modules/status", a.route(false, a.labModulesStatus))
	mux.HandleFunc("POST /lab/modules/{name}/{action}", a.route(true, a.labModuleSwitch))
	return jsonErrors{mux}, nil
}

// httpErr — HTTPException FastAPI: ответ {"detail": "<строка>"}.
type httpErr struct {
	status int
	detail string
	// detailValue — нестроковый detail HTTPException: {"detail": <значение>}.
	detailValue    any
	hasDetailValue bool
	// forceJSON — FastAPI HTTPException с пустым detail шлёт {"detail": ""},
	// а не текст "Internal Server Error" (это только для internalErr).
	forceJSON bool
}

func fail(status int, detail string) *httpErr {
	return &httpErr{status: status, detail: detail}
}

// internalErr — необработанное исключение обработчика: FastAPI отдаёт 500
// текстом "Internal Server Error" (без деталей), а причину пишет в stderr
// (uvicorn traceback), не раскрывая её клиенту.
func internalErr(err error) *httpErr {
	if err != nil {
		log.Printf("homeapp: internal error: %v", err)
	}
	return &httpErr{status: http.StatusInternalServerError}
}

func invalidRequest() *httpErr {
	return fail(http.StatusUnprocessableEntity, "invalid request")
}

func writeHTTPErr(w http.ResponseWriter, e *httpErr) {
	if e.hasDetailValue {
		jsonx.Write(w, e.status, "", map[string]any{"detail": e.detailValue})
		return
	}
	if !e.forceJSON && e.status >= http.StatusInternalServerError && e.detail == "" {
		http.Error(w, "Internal Server Error", e.status)
		return
	}
	jsonx.Write(w, e.status, "", map[string]string{"detail": e.detail})
}

// route — зависимости authorize и writable до обработчика (FastAPI
// выполняет зависимости раньше валидации пути/тела).
func (a *api) route(writable bool, fn func(http.ResponseWriter, *http.Request) *httpErr) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if e := a.authorize(r); e != nil {
			writeHTTPErr(w, e)
			return
		}
		if writable {
			if e := a.writable(); e != nil {
				writeHTTPErr(w, e)
				return
			}
		}
		if e := fn(w, r); e != nil {
			writeHTTPErr(w, e)
		}
	}
}

// authorize — зависимость authorize() из studio.py: виджетный Bearer-токен
// HOMEAPP_WIDGET_TOKEN (≥32 символов, не равен сервисному и календарному).
func (a *api) authorize(r *http.Request) *httpErr {
	secret := a.cfg.env("HOMEAPP_WIDGET_TOKEN")
	if utf8.RuneCountInString(secret) < 32 ||
		secret == a.cfg.env("STUDIO_SERVICE_TOKEN") ||
		secret == a.cfg.env("HOMEAPP_CALENDAR_TOKEN") {
		return fail(http.StatusServiceUnavailable, "widget authentication not configured")
	}
	authorization := r.Header.Get("Authorization")
	if !hmac.Equal([]byte(authorization), []byte("Bearer "+secret)) {
		return fail(http.StatusUnauthorized, "unauthorized")
	}
	return nil
}

// writable — зависимость writable() из studio.py: запись только владельцу.
func (a *api) writable() *httpErr {
	if a.cfg.env("HOMEAPP_OWNER_WRITES") != "1" {
		return fail(http.StatusForbidden, "read-only")
	}
	return nil
}

func (a *api) health(w http.ResponseWriter, r *http.Request) {
	jsonx.Write(w, http.StatusOK, "", map[string]bool{"ok": true})
}

// jsonErrors переписывает 404/405 ServeMux в форму FastAPI
// ({"detail": "Not Found"} / {"detail": "Method Not Allowed"}).
type jsonErrors struct {
	next http.Handler
}

type errorWriter struct {
	http.ResponseWriter
	rewrite bool
	status  int
}

func (w *errorWriter) WriteHeader(status int) {
	// Ошибки самого ServeMux (404/405) приходят без application/json;
	// осознанные HTTPException обработчиков ({"detail": "..."}) проходят как есть.
	if (status == http.StatusNotFound || status == http.StatusMethodNotAllowed) &&
		w.Header().Get("Content-Type") != "application/json" {
		w.rewrite = true
		w.status = status
		return
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *errorWriter) Write(data []byte) (int, error) {
	if w.rewrite {
		return len(data), nil
	}
	return w.ResponseWriter.Write(data)
}

func (j jsonErrors) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ew := &errorWriter{ResponseWriter: w}
	j.next.ServeHTTP(ew, r)
	if !ew.rewrite {
		return
	}
	// ServeMux отдаёт 404/405 через http.Error: тот успевает выставить
	// X-Content-Type-Options: nosniff (Content-Type перезапишет jsonx.Write).
	// FastAPI/Starlette таких заголовков не шлёт — убираем (сверка T20).
	w.Header().Del("X-Content-Type-Options")
	detail := "Not Found"
	if ew.status == http.StatusMethodNotAllowed {
		detail = "Method Not Allowed"
	}
	jsonx.Write(w, ew.status, "", map[string]string{"detail": detail})
}

// pathInt — параметр пути как int (FastAPI path-конвертация, ошибка → 422).
func pathInt(r *http.Request, name string) (int64, *httpErr) {
	value, ok := laxInt(r.PathValue(name))
	if !ok {
		return 0, invalidRequest()
	}
	return value, nil
}

// queryValue — последнее значение query-параметра (как FastAPI/Starlette).
func queryValue(q url.Values, key string) (string, bool) {
	values, ok := q[key]
	if !ok || len(values) == 0 {
		return "", false
	}
	return values[len(values)-1], true
}

// laxInt — int(str) pydantic (не strict): пробелы по краям и знак.
func laxInt(raw string) (int64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	digits := s
	if digits[0] == '+' || digits[0] == '-' {
		digits = digits[1:]
	}
	if digits == "" {
		return 0, false
	}
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return 0, false
		}
	}
	value, err := strconv.ParseInt(s, 10, 64)
	return value, err == nil
}

// jsonObject — строгое тело-объект Strict-моделей homeapp: лишние поля,
// неверные типы и отсутствующие поля запрещены (→ 422 "invalid request").
type jsonObject map[string]json.RawMessage

// jsonContentTypeValid — FastAPI разбирает тело как JSON только для
// application/json (и */*+json) или без Content-Type.
func jsonContentTypeValid(r *http.Request) bool {
	contentType := r.Header.Get("Content-Type")
	if contentType == "" {
		return true
	}
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return false
	}
	main, sub, ok := strings.Cut(mediaType, "/")
	return ok && main == "application" && (sub == "json" || strings.HasSuffix(sub, "+json"))
}

// readJSONBody читает тело как JSON: FastAPI разбирает JSON только для
// application/json (и */*+json) или без Content-Type; иное → 422.
func readJSONBody(r *http.Request) ([]byte, *httpErr) {
	if !jsonContentTypeValid(r) {
		return nil, invalidRequest()
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, invalidRequest()
	}
	return data, nil
}

func readBodyObject(r *http.Request) (jsonObject, *httpErr) {
	raw, e := readJSONBody(r)
	if e != nil {
		return nil, e
	}
	var obj map[string]json.RawMessage
	if err := jsonx.DecodeStrict(bytes.NewReader(raw), &obj); err != nil || obj == nil {
		return nil, invalidRequest()
	}
	return jsonObject(obj), nil
}

// only проверяет, что в объекте только перечисленные ключи (extra=forbid).
func (o jsonObject) only(keys ...string) bool {
	if len(o) > len(keys) {
		return false
	}
	for key := range o {
		found := false
		for _, allowed := range keys {
			if key == allowed {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// str — строка JSON (null/число/bool запрещены: strict=True).
func (o jsonObject) str(key string) (string, bool) {
	raw, ok := o[key]
	if !ok {
		return "", false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return "", false
	}
	var value string
	if err := json.Unmarshal(trimmed, &value); err != nil {
		return "", false
	}
	return value, true
}

// integer — целое JSON-число без дробной части и экспоненты (strict int).
func (o jsonObject) integer(key string) (int64, bool) {
	raw, ok := o[key]
	if !ok {
		return 0, false
	}
	trimmed := string(bytes.TrimSpace(raw))
	if trimmed == "" {
		return 0, false
	}
	digits := trimmed
	if digits[0] == '-' {
		digits = digits[1:]
	}
	if digits == "" {
		return 0, false
	}
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return 0, false
		}
	}
	if len(digits) > 1 && digits[0] == '0' {
		return 0, false
	}
	value, err := strconv.ParseInt(trimmed, 10, 64)
	return value, err == nil
}
