package homeapp

// Приложение `homeapp chat` — порт homeapp/app/chat.py: чат Hermes за
// сессией владельца Homarr. Только фиксированные адреса: доска Homarr
// (BOARD) и loopback Hermes (127.0.0.1:8642); тесты подменяют их через
// Config.BaseURLs ("board", "hermes"). Ответ /send — NDJSON в формате
// json.dumps Python: {"chunk": "..."} на токен, {"thread": "..."} после
// записи turn, {"error":true} при сбое; один активный стрим.
//
// Отличие от буквы брифа (там «Host не 192.168.1.100 → 403»): Python отдаёт
// 400 текстом «Invalid host header» (Starlette TrustedHostMiddleware) —
// воспроизведено поведение эталона (см. task-17-report.md).

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	_ "modernc.org/sqlite"

	"github.com/Faton6/home-lab/internal/jsonx"
)

const (
	chatBoard  = "http://192.168.1.100:7575" // BOARD из chat.py: доска Homarr
	chatOrigin = "http://192.168.1.100:7576" // ORIGIN: Origin клиента доски
	chatHost   = "192.168.1.100"             // TrustedHostMiddleware allowed_hosts
	chatHermes = "http://127.0.0.1:8642"     // Hermes gateway (loopback)
	chatDBPath = "/data/messages.sqlite"     // CHAT_DB по умолчанию

	// chatCSP — Content-Security-Policy из secure() в chat.py (BOARD дословно).
	chatCSP = "default-src 'none'; script-src 'self'; style-src 'unsafe-inline'; " +
		"connect-src 'self'; frame-ancestors " + chatBoard + "; base-uri 'none'"

	// Паттерны pydantic-полей Prompt (chat.py дословно).
	chatThreadPattern  = `^([a-f0-9]{32})?$`
	chatProfilePattern = `^([a-z][a-z0-9-]{0,15})?$`

	chatOwnerInterval  = 5 * time.Second   // перепроверка владельца в стриме
	chatSessionTimeout = 4 * time.Second   // httpx timeout=4 у проверки сессии
	chatStreamTimeout  = 150 * time.Second // httpx timeout=150 на чтение стрима

	chatContextPairs  = 6    // последние пары (question, reply) в контексте
	chatContextReply  = 6000 // reply[:6000] в контексте
	chatTurnsLimit    = 20   // история треда
	chatThreadsLimit  = 50   // список диалогов
	chatTextMaxLength = 6000 // text: max_length
)

var (
	chatThreadRe  = regexp.MustCompile(chatThreadPattern)
	chatProfileRe = regexp.MustCompile(chatProfilePattern)
)

// chat — приложение `homeapp chat` (chat.py): /, /client.js, /history, /send.
type chat struct {
	cfg     Config
	html    []byte
	script  []byte
	recheck time.Duration // период перепроверки владельца в стриме (тесты уменьшают)
	active  atomic.Bool   // lock из chat.py: один активный стрим
}

// NewChat собирает обработчик `homeapp chat`: GET /, GET /client.js,
// POST /history, POST /send. Статика — из Config.Web ("app/chat.html",
// "app/client.js"), внешние адреса — Config.BaseURLs ("board", "hermes").
func NewChat(cfg Config) (http.Handler, error) {
	if cfg.Web == nil {
		return nil, errors.New("homeapp: Config.Web не задан (статика chat)")
	}
	html, err := fs.ReadFile(cfg.Web, "app/chat.html")
	if err != nil {
		return nil, fmt.Errorf("homeapp: chat: %w", err)
	}
	script, err := fs.ReadFile(cfg.Web, "app/client.js")
	if err != nil {
		return nil, fmt.Errorf("homeapp: chat: %w", err)
	}
	return &chat{cfg: cfg, html: html, script: script, recheck: chatOwnerInterval}, nil
}

// ServeHTTP — secure-middleware (заголовки на все ответы), затем
// TrustedHostMiddleware, затем маршрутизация FastAPI: "/" и "/client.js" —
// только GET (HEAD, как и в FastAPI, → 405), "/history" и "/send" — только
// POST; "/x/" → 307 на "/x"; прочее — 404 {"detail":"Not Found"}.
func (c *chat) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	header := w.Header()
	header.Set("Cache-Control", "private, no-store")
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("Content-Security-Policy", chatCSP)
	// TrustedHostMiddleware: host = Host.split(":")[0] == 192.168.1.100.
	if strings.SplitN(r.Host, ":", 2)[0] != chatHost {
		writePlain(w, http.StatusBadRequest, "Invalid host header")
		return
	}
	switch r.URL.Path {
	case "/":
		if !chatAllow(w, r, http.MethodGet) {
			return
		}
		if e := c.owner(r); e != nil {
			writeChatError(w, e)
			return
		}
		writeBytes(w, http.StatusOK, "text/html; charset=utf-8", c.html)
	case "/client.js":
		if !chatAllow(w, r, http.MethodGet) {
			return
		}
		writeBytes(w, http.StatusOK, "text/javascript; charset=utf-8", c.script)
	case "/history":
		if !chatAllow(w, r, http.MethodPost) {
			return
		}
		c.history(w, r)
	case "/send":
		if !chatAllow(w, r, http.MethodPost) {
			return
		}
		c.send(w, r)
	default:
		if target, ok := chatSlashed(r.URL.Path); ok {
			header.Set("Location", "http://"+r.Host+target)
			w.WriteHeader(http.StatusTemporaryRedirect)
			return
		}
		writeChatError(w, &chatError{status: http.StatusNotFound})
	}
}

// chatAllow — метод маршрута как у @app.get/@app.post FastAPI: иной метод →
// 405 с Allow и {"detail":"Method Not Allowed"}.
func chatAllow(w http.ResponseWriter, r *http.Request, method string) bool {
	if r.Method == method {
		return true
	}
	w.Header().Set("Allow", method)
	writeChatError(w, &chatError{status: http.StatusMethodNotAllowed})
	return false
}

// chatSlashed — redirect_slashes FastAPI: "/x/" → "/x", если "/x" есть среди
// маршрутов (307 на абсолютный URL с Host запроса; авторизация не нужна).
func chatSlashed(path string) (string, bool) {
	if len(path) < 2 || path[len(path)-1] != '/' {
		return "", false
	}
	trimmed := path[:len(path)-1]
	switch trimmed {
	case "/client.js", "/history", "/send":
		return trimmed, true
	}
	return "", false
}

func writeBytes(w http.ResponseWriter, status int, contentType string, body []byte) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func writePlain(w http.ResponseWriter, status int, text string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(text)))
	w.WriteHeader(status)
	_, _ = io.WriteString(w, text)
}

// --- Ошибки в форме FastAPI ---

// chatError — ошибка chat: HTTPException (detail — стандартная фраза статуса
// или список pydantic), либо необработанное исключение (500 текстом).
type chatError struct {
	status int
	detail any // nil → фраза статуса; []validationError → RequestValidationError
}

// validationError — элемент списка ошибок валидации pydantic v2:
// {"type","loc","msg","input","ctx"?} в порядке ключей FastAPI.
type validationError struct {
	Type  string          `json:"type"`
	Loc   []any           `json:"loc"`
	Msg   string          `json:"msg"`
	Input json.RawMessage `json:"input"`
	Ctx   any             `json:"ctx,omitempty"`
}

type detailBody struct {
	Detail any `json:"detail"`
}

type validationFailure struct {
	Detail []validationError `json:"detail"`
}

// fastapiPhrase — detail HTTPException(status) без detail: фраза
// http.HTTPStatus (в Python 3.13+ 422 — «Unprocessable Content»).
func fastapiPhrase(status int) string {
	if status == http.StatusUnprocessableEntity {
		return "Unprocessable Content"
	}
	return http.StatusText(status)
}

func writeChatError(w http.ResponseWriter, e *chatError) {
	if e.status == http.StatusInternalServerError && e.detail == nil {
		// Необработанное исключение: FastAPI/Starlette — 500 текстом.
		writePlain(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}
	if errs, ok := e.detail.([]validationError); ok {
		jsonx.Write(w, e.status, "", validationFailure{Detail: errs})
		return
	}
	detail := e.detail
	if detail == nil {
		detail = fastapiPhrase(e.status)
	}
	jsonx.Write(w, e.status, "", detailBody{Detail: detail})
}

// chatInternal — необработанная ошибка (БД и т.п.): в лог, клиенту 500.
func chatInternal(w http.ResponseWriter, err error) {
	log.Printf("homeapp chat: internal error: %v", err)
	writeChatError(w, &chatError{status: http.StatusInternalServerError})
}

// --- Владелец: зависимость owner() из chat.py ---

// owner — проверка владельца. POST требует Origin=ORIGIN и X-Home-Chat: 1
// (→ 403); без кук *.session-token/*-session-token *** CHAT_OWNER — 401;
// сессия Homarr (BOARD/api/auth/session) должна вернуть 200 и
// user.id == CHAT_OWNER, иначе 403; сбой или не-JSON ответа — 503.
func (c *chat) owner(r *http.Request) *chatError {
	if r.Method == http.MethodPost &&
		(r.Header.Get("Origin") != chatOrigin || r.Header.Get("X-Home-Chat") != "1") {
		return &chatError{status: http.StatusForbidden}
	}
	cookie := chatCookies(r.Header.Get("Cookie"))
	if cookie == "" || c.cfg.env("CHAT_OWNER") == "" {
		return &chatError{status: http.StatusUnauthorized}
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet,
		c.cfg.baseURL("board", chatBoard)+"/api/auth/session", nil)
	if err != nil {
		return &chatError{status: http.StatusServiceUnavailable}
	}
	req.Header.Set("Cookie", cookie)
	resp, err := c.cfg.client(chatSessionTimeout, false).Do(req)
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
		// AttributeError в chat.py: у не-словаря нет .get — 500.
		log.Printf("homeapp chat: owner: user is %T, not an object", user)
		return &chatError{status: http.StatusInternalServerError}
	}
	id, ok := fields["id"].(string)
	if !ok || id != c.cfg.env("CHAT_OWNER") {
		return &chatError{status: http.StatusForbidden}
	}
	return nil
}

// chatCookies — куки сессии для проверки: имена с ".session-token" или
// "-session-token" (owner() в chat.py) в исходном порядке; разбор как у
// Starlette: split по ";", trim, percent-unquote значения.
func chatCookies(header string) string {
	var parts []string
	for _, chunk := range strings.Split(header, ";") {
		key, value, found := strings.Cut(chunk, "=")
		if !found {
			key, value = "", chunk
		}
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if key == "" {
			continue
		}
		if !strings.Contains(key, ".session-token") && !strings.Contains(key, "-session-token") {
			continue
		}
		if unquoted, err := url.PathUnescape(value); err == nil {
			value = unquoted
		}
		parts = append(parts, key+"="+value)
	}
	return strings.Join(parts, "; ")
}

// truthy — истинность значения JSON как в Python (None/False/0/""/[]/{} —
// ложь; используется для (user or {}) и event.get("error")).
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case float64:
		return x != 0
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	default:
		return true
	}
}

// --- SQLite: turns и миграция profile ---

// openChatDB открывает CHAT_DB (по умолчанию /data/messages.sqlite): создаёт
// таблицу turns и добавляет колонку profile — как database() в chat.py.
func (c *chat) openChatDB() (*sql.DB, error) {
	path := c.cfg.env("CHAT_DB")
	if path == "" {
		path = chatDBPath
	}
	dsn := "file:" + strings.ReplaceAll(path, "\\", "/") + "?_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec("CREATE TABLE IF NOT EXISTS turns " +
		"(id integer primary key,owner text, thread text, question text, reply text)"); err != nil {
		db.Close()
		return nil, err
	}
	columns, err := chatColumns(db)
	if err != nil {
		db.Close()
		return nil, err
	}
	if !columns["profile"] {
		if _, err := db.Exec("ALTER TABLE turns ADD COLUMN profile text NOT NULL DEFAULT ''"); err != nil {
			db.Close()
			return nil, err
		}
	}
	return db, nil
}

// chatColumns — имена колонок turns (PRAGMA table_info(turns)).
func chatColumns(db *sql.DB) (map[string]bool, error) {
	rows, err := db.Query("PRAGMA table_info(turns)")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns := make(map[string]bool, 6)
	for rows.Next() {
		var cid, notNull, pk int64
		var name string
		var columnType, dflt sql.NullString
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &dflt, &pk); err != nil {
			return nil, err
		}
		columns[name] = true
	}
	return columns, rows.Err()
}

// chatTurn — запись треда в /history: id, question, reply, profile.
type chatTurn struct {
	ID       int64  `json:"id"`
	Question string `json:"question"`
	Reply    string `json:"reply"`
	Profile  string `json:"profile"`
}

// chatThread — диалог в /history: thread, title (substr(question,1,55)), profile.
type chatThread struct {
	Thread  string `json:"thread"`
	Title   string `json:"title"`
	Profile string `json:"profile"`
}

type chatHistory struct {
	Chats []chatThread `json:"chats"`
	Turns []chatTurn   `json:"turns"`
}

// chatTurns — history(thread) из chat.py: последние 20 записей владельца в
// треде, в порядке возрастания id.
func chatTurns(db *sql.DB, owner, thread string) ([]chatTurn, error) {
	rows, err := db.Query(
		"SELECT id,question,reply,profile FROM turns WHERE owner=? AND thread=? ORDER BY id DESC LIMIT 20",
		owner, thread)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	turns := make([]chatTurn, 0, chatTurnsLimit)
	for rows.Next() {
		var turn chatTurn
		var question, reply, profile sql.NullString
		if err := rows.Scan(&turn.ID, &question, &reply, &profile); err != nil {
			return nil, err
		}
		turn.Question, turn.Reply, turn.Profile = question.String, reply.String, profile.String
		turns = append(turns, turn)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i, j := 0, len(turns)-1; i < j; i, j = i+1, j-1 {
		turns[i], turns[j] = turns[j], turns[i]
	}
	return turns, nil
}

// chatThreads — список диалогов владельца (chats в /history): последние 50
// по времени последней записи.
func chatThreads(db *sql.DB, owner string) ([]chatThread, error) {
	rows, err := db.Query(
		"SELECT thread, substr(question,1,55) AS title, max(profile) AS profile FROM turns "+
			"WHERE owner=? GROUP BY thread ORDER BY max(id) DESC LIMIT 50", owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	threads := make([]chatThread, 0, chatThreadsLimit)
	for rows.Next() {
		var thread chatThread
		var name, title, profile sql.NullString
		if err := rows.Scan(&name, &title, &profile); err != nil {
			return nil, err
		}
		thread = chatThread{Thread: name.String, Title: title.String, Profile: profile.String}
		threads = append(threads, thread)
	}
	return threads, rows.Err()
}

// history — POST /history?thread=...: список диалогов и записи треда
// (thread — query-параметр, тело игнорируется, как во FastAPI).
func (c *chat) history(w http.ResponseWriter, r *http.Request) {
	if e := c.owner(r); e != nil {
		writeChatError(w, e)
		return
	}
	thread, _ := queryValue(r.URL.Query(), "thread")
	owner := c.cfg.env("CHAT_OWNER")
	db, err := c.openChatDB()
	if err != nil {
		chatInternal(w, fmt.Errorf("history: %w", err))
		return
	}
	defer db.Close()
	chats, err := chatThreads(db, owner)
	if err != nil {
		chatInternal(w, fmt.Errorf("history: chats: %w", err))
		return
	}
	turns := make([]chatTurn, 0)
	if thread != "" {
		if turns, err = chatTurns(db, owner, thread); err != nil {
			chatInternal(w, fmt.Errorf("history: turns: %w", err))
			return
		}
	}
	jsonx.Write(w, http.StatusOK, "", chatHistory{Chats: chats, Turns: turns})
}

// --- /send ---

// chatMessage — сообщение Hermes (role + content).
type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// chatCompletion — тело POST Hermes /v1/chat/completions: model, messages, stream.
type chatCompletion struct {
	Model    string        `json:"model"`
	Messages []chatMessage `json:"messages"`
	Stream   bool          `json:"stream"`
}

// prompt — модель Prompt из chat.py: thread (regex, обязательное), text
// (1..6000 символов, обязательное), profile (regex, по умолчанию "").
type prompt struct {
	thread  string
	text    string
	profile string
}

// promptInput — разобранное тело /send: JSON-объект с порядком ключей либо
// иное значение (null, массив, строка, число, bool; для не-JSON
// Content-Type — тело строкой); пустые поля — тела не было.
type promptInput struct {
	object *orderedObject
	other  json.RawMessage
}

// readPromptInput — разбор тела /send как FastAPI: JSON разбирается только
// для application/json (и */*+json) или без Content-Type; синтаксическая
// ошибка — 422 json_invalid сразу (до зависимости owner); иной Content-Type —
// тело-строка (ошибка модели уже после owner); пустое тело — «нет тела».
func readPromptInput(r *http.Request) (*promptInput, *chatError) {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, &chatError{status: http.StatusInternalServerError}
	}
	if len(raw) == 0 {
		return &promptInput{}, nil
	}
	if !jsonContentTypeValid(r) {
		encoded, err := jsonx.Marshal(string(raw))
		if err != nil {
			return nil, &chatError{status: http.StatusInternalServerError}
		}
		return &promptInput{other: encoded}, nil
	}
	value, perr := decodeJSONValue(raw)
	if perr != nil {
		return nil, &chatError{status: http.StatusUnprocessableEntity, detail: []validationError{*perr}}
	}
	switch value.(type) {
	case nil:
		return &promptInput{other: json.RawMessage("null")}, nil
	case map[string]any:
		obj, err := orderedObjectFrom(raw)
		if err != nil {
			return nil, &chatError{status: http.StatusInternalServerError}
		}
		return &promptInput{object: obj}, nil
	default:
		return &promptInput{other: compactJSON(raw)}, nil
	}
}

// validate — тело как модель Prompt: объект — поля, null или пустое тело —
// missing ["body"], прочее — model_attributes_type.
func (in *promptInput) validate() (prompt, []validationError) {
	if in.object != nil {
		return validatePrompt(in.object)
	}
	if len(in.other) == 0 || string(in.other) == "null" {
		return prompt{}, []validationError{{
			Type: "missing", Loc: []any{"body"}, Msg: "Field required", Input: json.RawMessage("null"),
		}}
	}
	return prompt{}, []validationError{{
		Type:  "model_attributes_type",
		Loc:   []any{"body"},
		Msg:   "Input should be a valid dictionary or object to extract fields from",
		Input: in.other,
	}}
}

// orderedObject — JSON-объект с порядком ключей исходного тела: pydantic
// сохраняет его в input ошибок ({"bogus":1,"text":""}); дубли — последнее
// значение, порядок первого вхождения (как dict в Python).
type orderedObject struct {
	keys   []string
	values map[string]json.RawMessage
}

// raw — объект в исходном порядке ключей, компактно.
func (o *orderedObject) raw() json.RawMessage {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, key := range o.keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		encoded, _ := jsonx.Marshal(key)
		buf.Write(encoded)
		buf.WriteByte(':')
		buf.Write(o.values[key])
	}
	buf.WriteByte('}')
	return compactJSON(buf.Bytes())
}

// orderedObjectFrom — объект с порядком ключей из уже провалидированного JSON.
func orderedObjectFrom(raw []byte) (*orderedObject, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	obj := &orderedObject{values: map[string]json.RawMessage{}}
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, _ := token.(string)
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, err
		}
		if _, seen := obj.values[key]; !seen {
			obj.keys = append(obj.keys, key)
		}
		obj.values[key] = value
	}
	return obj, nil
}

// errTrailingJSON — лишние данные после JSON-значения (json.loads: Extra data).
var errTrailingJSON = errors.New("homeapp chat: trailing data after JSON value")

// decodeJSONValue разбирает одно JSON-значение; ошибка → json_invalid
// (RequestValidationError pydantic: loc ["body", pos], msg, ctx.error).
func decodeJSONValue(raw []byte) (any, *validationError) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, jsonInvalid(raw, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		if err == nil {
			err = errTrailingJSON
		}
		return nil, jsonInvalid(raw, err)
	}
	return value, nil
}

// jsonInvalid — ошибка json_invalid: позиция и сообщение в духе json.loads
// (Go SyntaxError.Offset — 1-based байт символа, как pos в Python).
func jsonInvalid(raw []byte, err error) *validationError {
	pos := len(raw)
	message := "Expecting value"
	var syntax *json.SyntaxError
	switch {
	case errors.As(err, &syntax):
		pos = int(syntax.Offset) - 1
		message = pyJSONError(syntax.Error())
	case errors.Is(err, errTrailingJSON):
		message = "Extra data"
	}
	if pos < 0 {
		pos = 0
	}
	if pos > len(raw) {
		pos = len(raw)
	}
	return &validationError{
		Type:  "json_invalid",
		Loc:   []any{"body", pos},
		Msg:   "JSON decode error",
		Input: json.RawMessage("{}"),
		Ctx:   map[string]any{"error": message},
	}
}

// pyJSONError — сообщение json.loads по тексту ошибки encoding/json.
func pyJSONError(message string) string {
	switch {
	case strings.Contains(message, "looking for beginning of object key string"):
		return "Expecting property name enclosed in double quotes"
	case strings.Contains(message, "after object key"):
		return "Expecting ':' delimiter"
	case strings.Contains(message, "after object key:value pair"),
		strings.Contains(message, "after array element"):
		return "Expecting ',' delimiter"
	case strings.Contains(message, "after top-level value"):
		return "Extra data"
	default:
		return "Expecting value"
	}
}

// compactJSON — компактная форма JSON-значения (как ре-сериализация
// pydantic/FastAPI); при сбое — исходные байты.
func compactJSON(raw []byte) json.RawMessage {
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return json.RawMessage(append([]byte(nil), raw...))
	}
	return json.RawMessage(buf.Bytes())
}

// jsonString — значение-строка JSON (числа/bool/null строками не становятся,
// как string-поле pydantic в lax-режиме).
func jsonString(raw json.RawMessage) (string, bool) {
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

// validatePrompt — валидация Prompt как pydantic (extra=forbid): ошибки
// полей в порядке thread, text, profile, затем extra_forbidden в порядке
// ключей тела; input — значения в исходном виде.
func validatePrompt(obj *orderedObject) (prompt, []validationError) {
	var p prompt
	var errs []validationError
	objectInput := obj.raw()
	if raw, ok := obj.values["thread"]; !ok {
		errs = append(errs, missingField("thread", objectInput))
	} else if s, ok := jsonString(raw); !ok {
		errs = append(errs, stringTypeField("thread", raw))
	} else if !chatThreadRe.MatchString(s) {
		errs = append(errs, patternField("thread", raw, chatThreadPattern))
	} else {
		p.thread = s
	}
	if raw, ok := obj.values["text"]; !ok {
		errs = append(errs, missingField("text", objectInput))
	} else if s, ok := jsonString(raw); !ok {
		errs = append(errs, stringTypeField("text", raw))
	} else if utf8.RuneCountInString(s) < 1 {
		errs = append(errs, validationError{
			Type:  "string_too_short",
			Loc:   []any{"body", "text"},
			Msg:   "String should have at least 1 character",
			Input: compactJSON(raw),
			Ctx:   map[string]any{"min_length": 1},
		})
	} else if utf8.RuneCountInString(s) > chatTextMaxLength {
		errs = append(errs, validationError{
			Type:  "string_too_long",
			Loc:   []any{"body", "text"},
			Msg:   "String should have at most 6000 characters",
			Input: compactJSON(raw),
			Ctx:   map[string]any{"max_length": chatTextMaxLength},
		})
	} else {
		p.text = s
	}
	if raw, ok := obj.values["profile"]; ok {
		if s, ok := jsonString(raw); !ok {
			errs = append(errs, stringTypeField("profile", raw))
		} else if !chatProfileRe.MatchString(s) {
			errs = append(errs, patternField("profile", raw, chatProfilePattern))
		} else {
			p.profile = s
		}
	}
	for _, key := range obj.keys {
		switch key {
		case "thread", "text", "profile":
			continue
		}
		errs = append(errs, validationError{
			Type:  "extra_forbidden",
			Loc:   []any{"body", key},
			Msg:   "Extra inputs are not permitted",
			Input: compactJSON(obj.values[key]),
		})
	}
	return p, errs
}

func missingField(name string, input json.RawMessage) validationError {
	return validationError{Type: "missing", Loc: []any{"body", name}, Msg: "Field required", Input: input}
}

func stringTypeField(name string, raw json.RawMessage) validationError {
	return validationError{
		Type:  "string_type",
		Loc:   []any{"body", name},
		Msg:   "Input should be a valid string",
		Input: compactJSON(raw),
	}
}

func patternField(name string, raw json.RawMessage, pattern string) validationError {
	return validationError{
		Type:  "string_pattern_mismatch",
		Loc:   []any{"body", name},
		Msg:   "String should match pattern '" + pattern + "'",
		Input: compactJSON(raw),
		Ctx:   map[string]any{"pattern": pattern},
	}
}

// send — POST /send: владелец, модель Prompt, проверки текста/профиля, лок
// (409 при активном стриме), контекст из истории и NDJSON-стрим Hermes.
func (c *chat) send(w http.ResponseWriter, r *http.Request) {
	input, e := readPromptInput(r)
	if e != nil {
		writeChatError(w, e)
		return
	}
	if e := c.owner(r); e != nil {
		writeChatError(w, e)
		return
	}
	p, errs := input.validate()
	if len(errs) > 0 {
		writeChatError(w, &chatError{status: http.StatusUnprocessableEntity, detail: errs})
		return
	}
	if strings.TrimSpace(p.text) == "" {
		writeChatError(w, &chatError{status: http.StatusUnprocessableEntity})
		return
	}
	if p.profile != "" && !allowedProfile(c.cfg.env("CHAT_PROFILES"), p.profile) {
		writeChatError(w, &chatError{status: http.StatusUnprocessableEntity})
		return
	}
	if !c.active.CompareAndSwap(false, true) {
		writeChatError(w, &chatError{status: http.StatusConflict})
		return
	}
	defer c.active.Store(false)

	owner := c.cfg.env("CHAT_OWNER")
	thread := p.thread
	if thread == "" {
		thread = newThreadID()
	}
	db, err := c.openChatDB()
	if err != nil {
		chatInternal(w, fmt.Errorf("send: %w", err))
		return
	}
	rows, err := chatTurns(db, owner, thread)
	db.Close()
	if err != nil {
		chatInternal(w, fmt.Errorf("send: history: %w", err))
		return
	}
	if p.thread != "" && len(rows) == 0 {
		writeChatError(w, &chatError{status: http.StatusNotFound})
		return
	}
	request := chatCompletion{Model: "hermes-agent", Messages: chatMessages(rows, p.text), Stream: true}
	path := "/v1/chat/completions"
	if p.profile != "" {
		path = "/p/" + p.profile + "/v1/chat/completions"
		request.Model = p.profile
	}
	c.stream(w, r, thread, p, request, path)
}

// allowedProfile — profile ∈ CHAT_PROFILES (непустые имена через запятую).
func allowedProfile(list, name string) bool {
	for _, item := range strings.Split(list, ",") {
		if item != "" && item == name {
			return true
		}
	}
	return false
}

// newThreadID — secrets.token_hex(16): 32 hex-символа.
func newThreadID() string {
	var buf [16]byte
	_, _ = rand.Read(buf[:])
	return hex.EncodeToString(buf[:])
}

// chatMessages — контекст запроса: последние 6 пар (question, reply[:6000])
// и новый вопрос пользователя.
func chatMessages(rows []chatTurn, text string) []chatMessage {
	if len(rows) > chatContextPairs {
		rows = rows[len(rows)-chatContextPairs:]
	}
	messages := make([]chatMessage, 0, len(rows)*2+1)
	for _, row := range rows {
		messages = append(messages,
			chatMessage{Role: "user", Content: row.Question},
			chatMessage{Role: "assistant", Content: truncateRunes(row.Reply, chatContextReply)})
	}
	return append(messages, chatMessage{Role: "user", Content: text})
}

// truncateRunes — s[:n] по символам (срез строки в Python).
func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	count := 0
	for i := range s {
		if count == n {
			return s[:i]
		}
		count++
	}
	return s
}

// stream — NDJSON-ответ /send: {"chunk": "..."} на токен, {"thread": "..."}
// после записи turn в turns, {"error":true} при любом сбое (обрыв или
// ошибка апстрима, потеря владельца, пустой ответ). Лок (c.active) держится
// до конца стрима.
func (c *chat) stream(w http.ResponseWriter, r *http.Request, thread string, p prompt, request chatCompletion, path string) {
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	flush := func() {
		if flusher != nil {
			flusher.Flush()
		}
	}
	fail := func() {
		_, _ = io.WriteString(w, "{\"error\":true}\n")
		flush()
	}
	flush()

	payload, err := jsonx.Marshal(request)
	if err != nil {
		fail()
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	// httpx timeout=150 — на операцию чтения: нет данных 150 с → обрыв.
	timer := time.AfterFunc(chatStreamTimeout, cancel)
	defer timer.Stop()
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.cfg.baseURL("hermes", chatHermes)+path, bytes.NewReader(payload))
	if err != nil {
		fail()
		return
	}
	httpReq.Header.Set("Authorization", "Bearer "+c.cfg.env("CHAT_KEY"))
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := c.cfg.client(0, false).Do(httpReq)
	if err != nil {
		fail()
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 { // raise_for_status: 4xx/5xx
		fail()
		return
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	parts := make([]string, 0, 64)
	last := time.Now()
	for scanner.Scan() {
		timer.Reset(chatStreamTimeout)
		line := strings.TrimSuffix(scanner.Text(), "\r")
		now := time.Now()
		if now.Sub(last) > c.recheck {
			if e := c.owner(r); e != nil {
				break
			}
			last = now
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		value := strings.TrimSpace(line[len("data:"):])
		if value == "[DONE]" {
			if len(parts) == 0 {
				break
			}
			if e := c.owner(r); e != nil {
				break
			}
			if err := c.saveTurn(thread, p.text, strings.Join(parts, ""), p.profile); err != nil {
				log.Printf("homeapp chat: send: запись turn: %v", err)
				fail()
				return
			}
			_, _ = io.WriteString(w, "{\"thread\": "+pyJSONString(thread)+"}\n")
			flush()
			return
		}
		event, ok := parseChatEvent(value)
		if !ok || truthy(event["error"]) {
			break
		}
		for _, chunk := range eventChunks(event) {
			parts = append(parts, chunk)
			_, _ = io.WriteString(w, "{\"chunk\": "+pyJSONString(chunk)+"}\n")
			flush()
		}
	}
	fail()
}

// parseChatEvent — событие стрима Hermes: JSON-объект data-строки; не JSON
// или не объект — сбой (в chat.py: ValueError / AttributeError).
func parseChatEvent(value string) (map[string]any, bool) {
	var event any
	if err := json.Unmarshal([]byte(value), &event); err != nil {
		return nil, false
	}
	obj, ok := event.(map[string]any)
	if !ok {
		return nil, false
	}
	return obj, true
}

// eventChunks — тексты чанков из choices[].delta.content (непустые строки).
func eventChunks(event map[string]any) []string {
	choices, ok := event["choices"].([]any)
	if !ok {
		return nil
	}
	chunks := make([]string, 0, len(choices))
	for _, item := range choices {
		choice, ok := item.(map[string]any)
		if !ok {
			continue
		}
		delta, ok := choice["delta"].(map[string]any)
		if !ok {
			continue
		}
		if text, ok := delta["content"].(string); ok && text != "" {
			chunks = append(chunks, text)
		}
	}
	return chunks
}

// saveTurn — INSERT в turns: owner — текущий CHAT_OWNER (os.environ в
// chat.py читается в момент записи).
func (c *chat) saveTurn(thread, question, reply, profile string) error {
	db, err := c.openChatDB()
	if err != nil {
		return err
	}
	defer db.Close()
	_, err = db.Exec("INSERT INTO turns(owner,thread,question,reply,profile) VALUES(?,?,?,?,?)",
		c.cfg.env("CHAT_OWNER"), thread, question, reply, profile)
	return err
}

// pyJSONString — строка в кавычках как json.dumps(s) Python (ensure_ascii=True):
// не-ASCII экранируется \uXXXX (суррогатные пары вне BMP), управляющие —
// \n, \r, \t, \b, \f или \u00xx; /, <, >, & не трогаются.
func pyJSONString(s string) string {
	const hexDigits = "0123456789abcdef"
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\b':
			b.WriteString(`\b`)
		case r == '\f':
			b.WriteString(`\f`)
		case r >= 0x20 && r <= 0x7e:
			b.WriteRune(r)
		case r < 0x10000:
			b.WriteString(`\u`)
			writeHex4(&b, uint32(r), hexDigits)
		default:
			u := uint32(r) - 0x10000
			b.WriteString(`\u`)
			writeHex4(&b, 0xD800+(u>>10), hexDigits)
			b.WriteString(`\u`)
			writeHex4(&b, 0xDC00+(u&0x3FF), hexDigits)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func writeHex4(b *strings.Builder, value uint32, digits string) {
	b.WriteByte(digits[(value>>12)&0xF])
	b.WriteByte(digits[(value>>8)&0xF])
	b.WriteByte(digits[(value>>4)&0xF])
	b.WriteByte(digits[value&0xF])
}
