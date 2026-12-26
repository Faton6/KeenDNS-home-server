package hub

// Research-конвейер, шаг generate для заданий research/media, вызов модели
// (Hermes gateway / Ollama) и Telegram-бот — порт hub/sources.py (model,
// research) и hub/jobs.py (generate, bot). Ошибки с Python-именами типов
// формируют тексты статусов заданий и « HTTP NNN» для ответов апстримов.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Faton6/home-lab/internal/jsonx"
)

// pyErr — ошибка с Python-именем типа: по нему generate() формирует статус
// («… · TypeError»), а статус ответа апстрима добавляется как « HTTP NNN»
// (getattr(e, "response", None) в Python).
type pyErr struct {
	name   string
	msg    string
	status int
	cause  error
}

func (e *pyErr) Error() string {
	if e.msg != "" {
		return e.msg
	}
	return e.name
}

func (e *pyErr) PythonTypeName() string { return e.name }
func (e *pyErr) HTTPStatusCode() int    { return e.status }
func (e *pyErr) Unwrap() error          { return e.cause }

type httpStatusCoder interface {
	HTTPStatusCode() int
}

func errorHTTPStatus(err error) int {
	var coder httpStatusCoder
	if errors.As(err, &coder) {
		return coder.HTTPStatusCode()
	}
	return 0
}

func errorHTTPStatusSuffix(err error) string {
	if code := errorHTTPStatus(err); code != 0 {
		return " HTTP " + strconv.Itoa(code)
	}
	return ""
}

func valueErr(msg string) error { return &pyErr{name: "ValueError", msg: msg} }
func keyErr(key string) error   { return &pyErr{name: "KeyError", msg: key} }
func typeErr(msg string) error  { return &pyErr{name: "TypeError", msg: msg} }
func attrErr(msg string) error  { return &pyErr{name: "AttributeError", msg: msg} }
func indexErr(msg string) error { return &pyErr{name: "IndexError", msg: msg} }

func pyMap(v any) (map[string]any, error) {
	if object, ok := v.(map[string]any); ok {
		return object, nil
	}
	return nil, typeErr(fmt.Sprintf("не объект (%T)", v))
}

func pyList(v any) ([]any, error) {
	if list, ok := v.([]any); ok {
		return list, nil
	}
	return nil, typeErr(fmt.Sprintf("не список (%T)", v))
}

func pyItem(v any, key string) (any, error) {
	object, ok := v.(map[string]any)
	if !ok {
		return nil, typeErr(fmt.Sprintf("не объект (%T)", v))
	}
	value, has := object[key]
	if !has {
		return nil, keyErr(key)
	}
	return value, nil
}

func decodeJSONPy(raw []byte) (any, error) {
	value, err := decodeJSON(raw)
	if err != nil {
		return nil, &pyErr{name: "JSONDecodeError", msg: err.Error(), cause: err}
	}
	return value, nil
}

// gatewayPyErr переводит ошибки gateway в Python-типы: URL-режим (json_call)
// даёт HTTPError со статусом, сокет — ValueError("HTTP NNN") без response.
func gatewayPyErr(err error, socket bool) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, errHermes) {
		return &pyErr{name: "ValueError", msg: "Hermes", cause: err}
	}
	if errors.Is(err, errGatewayInvalidJSON) {
		return &pyErr{name: "JSONDecodeError", msg: err.Error(), cause: err}
	}
	var statusErr *gatewayStatusError
	if errors.As(err, &statusErr) {
		if socket {
			return &pyErr{name: "ValueError", msg: statusErr.Error(), cause: err}
		}
		return &pyErr{name: "HTTPError", msg: statusErr.Error(), status: statusErr.code, cause: err}
	}
	if isTimeoutError(err) {
		if socket {
			return &pyErr{name: "TimeoutError", msg: err.Error(), cause: err}
		}
		return &pyErr{name: "ReadTimeout", msg: err.Error(), cause: err}
	}
	return &pyErr{name: "ConnectionError", msg: err.Error(), cause: err}
}

// model — model(prompt, images): с изображениями — Ollama VISION_URL
// (/api/generate, таймаут 240 с), без — Hermes gateway
// (/v1/chat/completions, таймаут 300 с); ответ .strip().
func (a *App) model(ctx context.Context, prompt string, images []string) (string, error) {
	if len(images) > 0 {
		rawurl := strings.TrimRight(a.env("VISION_URL"), "/") + "/api/generate"
		result, err := a.jsonCall(ctx, http.MethodPost, rawurl, jsonCallOptions{
			jsonBody: map[string]any{
				"model":  a.envOr("VISION_MODEL", "gemma3:4b"),
				"stream": false,
				"prompt": prompt,
				"images": images,
			},
			timeout: 240 * time.Second,
		})
		if err != nil {
			return "", err
		}
		object, err := pyMap(result)
		if err != nil {
			return "", err
		}
		value, has := object["response"]
		if !has {
			return "", keyErr("response")
		}
		text, ok := value.(string)
		if !ok {
			return "", attrErr("response")
		}
		return strings.TrimSpace(text), nil
	}
	payload, err := jsonx.Marshal(map[string]any{
		"model": a.envOr("HERMES_MODEL", "hermes-agent"),
		"messages": []any{
			map[string]any{"role": "user", "content": prompt},
		},
	})
	if err != nil {
		return "", err
	}
	raw, err := a.gateway(ctx, "/v1/chat/completions", payload, 300*time.Second)
	if err != nil {
		return "", gatewayPyErr(err, a.env("HERMES_SOCKET") != "")
	}
	value, err := decodeJSONPy(raw)
	if err != nil {
		return "", err
	}
	object, err := pyMap(value)
	if err != nil {
		return "", err
	}
	choicesValue, has := object["choices"]
	if !has {
		return "", keyErr("choices")
	}
	choices, err := pyList(choicesValue)
	if err != nil {
		return "", err
	}
	if len(choices) == 0 {
		return "", indexErr("choices")
	}
	first, err := pyMap(choices[0])
	if err != nil {
		return "", err
	}
	messageValue, has := first["message"]
	if !has {
		return "", keyErr("message")
	}
	message, err := pyMap(messageValue)
	if err != nil {
		return "", err
	}
	contentValue, has := message["content"]
	if !has {
		return "", keyErr("content")
	}
	content, ok := contentValue.(string)
	if !ok {
		return "", attrErr("content")
	}
	return strings.TrimSpace(content), nil
}

type pyKV struct {
	key   string
	value any
}

// pyDumpsOrdered — json.dumps(dict, ensure_ascii=False) с порядком ключей
// Python и разделителями ", " / ": ".
func pyDumpsOrdered(pairs []pyKV) string {
	var b strings.Builder
	b.WriteByte('{')
	for i, pair := range pairs {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(pyJSONQuote(pair.key))
		b.WriteString(": ")
		b.WriteString(pyDumpsValue(pair.value))
	}
	b.WriteByte('}')
	return b.String()
}

func pyDumpsValue(v any) string {
	switch x := v.(type) {
	case string:
		return pyJSONQuote(x)
	case []string:
		parts := make([]string, len(x))
		for i, value := range x {
			parts[i] = pyJSONQuote(value)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case []any:
		parts := make([]string, len(x))
		for i, value := range x {
			parts[i] = pyDumpsValue(value)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case bool:
		if x {
			return "true"
		}
		return "false"
	case nil:
		return "null"
	case json.Number:
		return x.String()
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	default:
		raw, err := jsonx.Marshal(v)
		if err != nil {
			return "null"
		}
		return string(raw)
	}
}

// research — research(note, history): /first читает first.json; иначе
// prompt = brief.md + "\n" + JSON (рубрика/дата UTC/материал/тематика/языки/
// архив[-30:]), модель, очистка ```json-обёртки, валидация полей и источника.
func (a *App) research(ctx context.Context, note string, history []string) (map[string]any, error) {
	if note == "/first" {
		raw, err := fs.ReadFile(a.cfg.Web, "first.json")
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil, &pyErr{name: "FileNotFoundError", msg: "first.json", cause: err}
			}
			return nil, err
		}
		value, err := decodeJSONPy(raw)
		if err != nil {
			return nil, err
		}
		return pyMap(value)
	}
	if !a.gatewayConfigured() {
		return nil, valueErr("Hermes")
	}
	kind := "статья"
	first := strings.SplitN(strings.TrimLeft(note, "/"), " ", 2)[0]
	switch first {
	case "project":
		kind = "проект"
	case "win":
		kind = "достижение"
	}
	briefRaw, err := fs.ReadFile(a.cfg.Web, "brief.md")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, &pyErr{name: "FileNotFoundError", msg: "brief.md", cause: err}
		}
		return nil, err
	}
	archive := history
	if len(archive) > 30 {
		archive = archive[len(archive)-30:]
	}
	if archive == nil {
		archive = []string{}
	}
	date := a.cfg.Now().UTC().Format("2006-01-02")
	prompt := string(briefRaw) + "\n" + pyDumpsOrdered([]pyKV{
		{"рубрика", kind},
		{"дата", date},
		{"материал", note},
		{"тематика", "Безопасность ИИ и применение ИИ в кибербезопасности"},
		{"языки", "Telegram русский, X и LinkedIn English"},
		{"архив", archive},
	})
	text, err := a.model(ctx, prompt, nil)
	if err != nil {
		return nil, err
	}
	cleaned := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(text, "```json"), "```"))
	value, err := decodeJSONPy([]byte(cleaned))
	if err != nil {
		return nil, err
	}
	data, err := pyMap(value)
	if err != nil {
		return nil, err
	}
	for _, field := range []struct {
		key string
		max int
	}{
		{"title", 160}, {"check", 1400}, {"next", 1200}, {"tg", 4000}, {"x", 260}, {"li", 2800},
	} {
		rawValue, has := data[field.key]
		if !has {
			return nil, keyErr(field.key)
		}
		fieldText, ok := rawValue.(string)
		if !ok {
			return nil, valueErr(field.key)
		}
		length := utf8.RuneCountInString(strings.TrimSpace(fieldText))
		if length <= 0 || length > field.max {
			return nil, valueErr(field.key)
		}
	}
	if kind == "статья" {
		sourceRaw, has := data["source"]
		if !has {
			return nil, keyErr("source")
		}
		source, ok := sourceRaw.(string)
		if !ok {
			return nil, typeErr("source")
		}
		if !validHTTPSURL(source) {
			return nil, valueErr("source")
		}
		for _, key := range []string{"tg", "x", "li"} {
			fieldText, _ := data[key].(string)
			if !strings.Contains(fieldText, source) {
				return nil, valueErr("source")
			}
		}
		for _, previous := range history {
			if paperID(source) == paperID(previous) {
				return nil, valueErr("duplicate")
			}
		}
	}
	return data, nil
}

// runJob — try-блок generate() после захвата задания: статус задания по
// результату research или media-конвейера.
func (a *App) runJob(ctx context.Context, jobID int64, kind, note string, archive []any) string {
	if kind == "research" {
		return a.runResearchJob(ctx, kind, note, archive)
	}
	return a.runMediaJob(ctx, jobID, archive)
}

func (a *App) runResearchJob(ctx context.Context, kind, note string, archive []any) string {
	history, err := researchHistory(archive)
	if err != nil {
		return "Проверьте Hermes и источник · " + pythonErrorName(err)
	}
	var result map[string]any
	if a.researchFn == nil {
		err = errors.New("hub: research не настроен")
	} else {
		result, err = a.researchFn(ctx, note, history)
	}
	if err != nil {
		return "Проверьте Hermes и источник · " + pythonErrorName(err) + errorHTTPStatusSuffix(err)
	}
	if err := a.store.writeTx(ctx, func(conn *sql.Conn) error {
		return addPost(ctx, conn, kind, result)
	}); err != nil {
		return "Проверьте Hermes и источник · " + pythonErrorName(err)
	}
	return "done"
}

// usedAssets — {a for p in archive for a in p.get("assets", [])}.
func usedAssets(archive []any) (map[string]bool, error) {
	used := make(map[string]bool)
	for _, raw := range archive {
		post, err := pyMap(raw)
		if err != nil {
			return nil, attrErr("post")
		}
		assetsValue, has := post["assets"]
		if !has {
			continue
		}
		if assetsValue == nil {
			return nil, typeErr("assets")
		}
		list, ok := assetsValue.([]any)
		if !ok {
			return nil, typeErr("assets")
		}
		for _, asset := range list {
			used[pyStr(asset)] = true
		}
	}
	return used, nil
}

// runMediaJob — try-блок generate() для kind=media: прогресс в jobs.note,
// candidates, assemble+add каждого варианта с причинами ошибок дословно,
// частичный результат «Готово X из Y · …», ошибки — «Проверьте Immich и ключ».
func (a *App) runMediaJob(ctx context.Context, jobID int64, archive []any) string {
	status := "done"
	progress := func(text string) error {
		return a.store.writeTx(ctx, func(conn *sql.Conn) error {
			_, err := conn.ExecContext(ctx, "update jobs set note=? where id=?", text, jobID)
			return err
		})
	}
	err := func() error {
		if err := progress("Чтение ленты Immich"); err != nil {
			return err
		}
		used, err := usedAssets(archive)
		if err != nil {
			return err
		}
		var progressErr error
		callback := func(text string) {
			if progressErr != nil {
				return
			}
			progressErr = progress(text)
		}
		choices, err := a.candidateChoices(ctx, used, callback)
		if progressErr != nil {
			return progressErr
		}
		if err != nil {
			return err
		}
		if len(choices) == 0 {
			status = "Нет новых подходящих кадров"
			return nil
		}
		completed := 0
		for index, ch := range choices {
			if err := progress(fmt.Sprintf("Обработка подборки %d из %d", index+1, len(choices))); err != nil {
				return err
			}
			media, err := a.assemble(ctx, ch.day, ch.video, ch.items)
			if err == nil {
				if addErr := a.store.writeTx(ctx, func(conn *sql.Conn) error {
					return addPost(ctx, conn, "media", media)
				}); addErr != nil {
					err = addErr
				}
			}
			if err != nil {
				reasons := map[string]string{
					"download": "Проверьте доступ к оригиналам Immich",
					"size":     "Файл больше 600 МБ",
					"empty":    "Пустой результат FFmpeg",
				}
				if mapped, ok := reasons[err.Error()]; ok {
					status = mapped
				} else {
					status = "Сбой обработки медиа · " + pythonErrorName(err)
				}
				continue
			}
			completed++
		}
		if completed > 0 && completed < len(choices) {
			status = fmt.Sprintf("Готово %d из %d · %s", completed, len(choices), status)
		}
		return nil
	}()
	if err != nil {
		status = "Проверьте Immich и ключ · " + pythonErrorName(err) + errorHTTPStatusSuffix(err)
	}
	return status
}

// botOnce — один шаг jobs.bot() для цикла/тестов.
func (a *App) botOnce(ctx context.Context) {
	if err := a.bot(ctx); err != nil && ctx.Err() == nil {
		log.Printf("hub: botOnce: %T", err)
	}
}

// pyAddOne — u["update_id"] + 1 (int/float; bool/строка → TypeError).
func pyAddOne(v any) (any, error) {
	switch x := v.(type) {
	case json.Number:
		text := x.String()
		if !strings.ContainsAny(text, ".eE") {
			if i, err := strconv.ParseInt(text, 10, 64); err == nil {
				return i + 1, nil
			}
		}
		f, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return nil, &pyErr{name: "ValueError", msg: text}
		}
		return f + 1, nil
	case int:
		return int64(x) + 1, nil
	case int64:
		return x + 1, nil
	case float64:
		return x + 1, nil
	default:
		return nil, typeErr("update_id")
	}
}

// bot — bot(): getUpdates (offset из settings), фильтр private/owner/
// forward_origin, команды /media и /paper|/win|/project, уведомления
// «Запрос принят» / справка; offset сохраняется для каждого update до continue.
func (a *App) bot(ctx context.Context) error {
	owner := a.env("TG_OWNER")
	botToken := a.env("TG_BOT")
	if owner == "" || botToken == "" || botToken == a.env("MANAGER_BOT") {
		return nil
	}
	var offset any = int64(0)
	if err := a.store.readTx(ctx, func(conn *sql.Conn) error {
		value, err := a.setting(ctx, conn, "offset", 0)
		if err != nil {
			return err
		}
		offset = value
		return nil
	}); err != nil {
		return err
	}
	result, err := a.telegram(ctx, "getUpdates", map[string]any{
		"offset":          offset,
		"timeout":         0,
		"allowed_updates": []any{"message"},
	})
	if err != nil {
		return err
	}
	updates, err := pyList(result)
	if err != nil {
		return err
	}
	for _, rawUpdate := range updates {
		update, err := pyMap(rawUpdate)
		if err != nil {
			return err
		}
		message := map[string]any{}
		if rawMessage, has := update["message"]; has {
			if rawMessage == nil {
				return attrErr("message")
			}
			message, err = pyMap(rawMessage)
			if err != nil {
				return attrErr("message")
			}
		}
		text := ""
		if rawText, has := message["text"]; has {
			value, ok := rawText.(string)
			if !ok {
				return attrErr("text")
			}
			text = strings.TrimSpace(value)
		}
		private := false
		chat := map[string]any{}
		if rawChat, has := message["chat"]; has {
			if rawChat == nil {
				return attrErr("chat")
			}
			chat, err = pyMap(rawChat)
			if err != nil {
				return attrErr("chat")
			}
		}
		if chatType, ok := chat["type"].(string); ok && chatType == "private" {
			from := map[string]any{}
			if rawFrom, has := message["from"]; has {
				if rawFrom == nil {
					return attrErr("from")
				}
				from, err = pyMap(rawFrom)
				if err != nil {
					return attrErr("from")
				}
			}
			private = pyStr(from["id"]) == owner
		}
		updateID, has := update["update_id"]
		if !has {
			return keyErr("update_id")
		}
		nextOffset, err := pyAddOne(updateID)
		if err != nil {
			return err
		}
		skip := false
		err = a.store.writeTx(ctx, func(conn *sql.Conn) error {
			if err := putSetting(ctx, conn, "offset", nextOffset); err != nil {
				return err
			}
			if !private || text == "" {
				skip = true
				return nil
			}
			if _, has := message["forward_origin"]; has {
				skip = true
				return nil
			}
			if text == "/media" {
				return a.enqueue(ctx, conn, "media", "", "")
			}
			if strings.HasPrefix(text, "/paper ") || strings.HasPrefix(text, "/win ") || strings.HasPrefix(text, "/project ") {
				return a.enqueue(ctx, conn, "research", text, "")
			}
			text = ""
			return nil
		})
		if err != nil {
			return err
		}
		if skip {
			continue
		}
		notice := "Команды /paper тема, /project факт, /win событие, /media. Согласование в приложении."
		if text != "" {
			notice = "Запрос принят"
		}
		if a.notifyFn != nil {
			a.notifyFn(ctx, notice)
		}
	}
	return nil
}
