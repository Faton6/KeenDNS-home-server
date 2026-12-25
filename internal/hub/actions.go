package hub

// Действия над постами и настройками расписания — порт hub/jobs.py::action
// (generate/retry/slot/settings/cancel/restore/reject/resolve/exported/save/
// approve). Все проверки и запись выполняются в одной транзакции
// BEGIN IMMEDIATE: ошибка валидации откатывает изменения и даёт HTTP 400,
// устаревшая ревизия или previous слота — errStale (HTTP 409); неожиданные
// типы (AttributeError в Python) возвращают прочие ошибки (HTTP 500).

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Faton6/home-lab/internal/jsonx"
)

// errStale — ValueError("stale") из jobs.action: HTTP 409.
var errStale = errors.New("hub: stale")

// action — jobs.action(req).
func (a *App) action(ctx context.Context, req map[string]any) error {
	opValue, has := req["action"]
	if !has {
		return errBadRequest // KeyError → 400
	}
	op := ""
	if value, ok := opValue.(string); ok {
		op = value
	}
	return a.store.writeTx(ctx, func(conn *sql.Conn) error {
		switch op {
		case "generate":
			return a.actionGenerate(ctx, conn, req)
		case "retry":
			return a.actionRetry(ctx, conn, req)
		case "slot":
			return a.actionSlot(ctx, conn, req)
		case "settings":
			return a.actionSettings(ctx, conn, req)
		}
		return a.actionPost(ctx, conn, req, op)
	})
}

// actionGenerate — enqueue(c, req["kind"], req.get("note","").strip()).
func (a *App) actionGenerate(ctx context.Context, conn *sql.Conn, req map[string]any) error {
	kindValue, has := req["kind"]
	if !has {
		return errBadRequest // KeyError → 400
	}
	kind, ok := kindValue.(string)
	if !ok || (kind != "research" && kind != "media") {
		return errBadRequest // ValueError → 400
	}
	note := ""
	if value, has := req["note"]; has {
		text, ok := value.(string)
		if !ok {
			// AttributeError: у None/числа нет .strip() → 500.
			return fmt.Errorf("hub: action generate: note не строка (%T)", value)
		}
		note = strings.TrimSpace(text)
	}
	return a.enqueue(ctx, conn, kind, note, "")
}

// actionRetry — повтор упавшей задачи с тем же kind/note (media — с пустым note).
func (a *App) actionRetry(ctx context.Context, conn *sql.Conn, req map[string]any) error {
	idValue, has := req["id"]
	if !has {
		return errBadRequest
	}
	idArg, err := pyDBArg(idValue)
	if err != nil {
		return err
	}
	var kind, note, status sql.NullString
	err = conn.QueryRowContext(ctx, "select kind,note,status from jobs where id=?", idArg).
		Scan(&kind, &note, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return errBadRequest
	}
	if err != nil {
		return err
	}
	if status.Valid && (status.String == "running" || status.String == "queued" || status.String == "done") {
		return errBadRequest
	}
	if !kind.Valid {
		return errBadRequest
	}
	replayNote := ""
	if kind.String == "research" {
		if !note.Valid {
			return errBadRequest // None[:7000] → TypeError → 400
		}
		replayNote = note.String
	}
	return a.enqueue(ctx, conn, kind.String, replayNote, "")
}

// defaultSlot — слот по умолчанию для вида задания.
func defaultSlot(kind string) []any {
	if kind == "research" {
		return []any{int64(1), int64(10)}
	}
	return []any{int64(7), int64(18)}
}

// actionSlot — смена слота расписания с проверкой previous (оптимистичная
// блокировка): несовпадение → "stale" → 409.
func (a *App) actionSlot(ctx context.Context, conn *sql.Conn, req map[string]any) error {
	kindValue, has := req["kind"]
	if !has {
		return errBadRequest
	}
	kind, ok := kindValue.(string)
	if !ok || (kind != "research" && kind != "media") {
		return errBadRequest
	}
	slotValue, has := req["slot"]
	if !has {
		return errBadRequest
	}
	slot, ok := slotValue.([]any)
	if !ok || len(slot) != 2 {
		return errBadRequest
	}
	day, okDay := strictJSONInt(slot[0])
	hour, okHour := strictJSONInt(slot[1])
	if !okDay || !okHour || day < 0 || day > 7 || hour < 0 || hour > 23 {
		return errBadRequest
	}
	previous, has := req["previous"]
	if !has {
		return errBadRequest
	}
	current, err := a.setting(ctx, conn, kind, defaultSlot(kind))
	if err != nil {
		return err
	}
	if !pyEqual(current, previous) {
		return errStale
	}
	return putSetting(ctx, conn, kind, []any{day, hour})
}

// actionSettings — слоты research/media (int(день), int(час)) и ссылки links
// (≤50 пар [имя, https?://…]).
func (a *App) actionSettings(ctx context.Context, conn *sql.Conn, req map[string]any) error {
	for _, kind := range []string{"research", "media"} {
		value, has := req[kind]
		if !has {
			return errBadRequest // KeyError → 400
		}
		day, hour, err := pyIntPair(value)
		if err != nil {
			return errBadRequest // TypeError/ValueError → 400
		}
		if day < 0 || day > 7 || hour < 0 || hour > 23 {
			return errBadRequest
		}
		if err := putSetting(ctx, conn, kind, []any{day, hour}); err != nil {
			return err
		}
	}
	linksValue, has := req["links"]
	if !has {
		return errBadRequest
	}
	count, err := pyLen(linksValue)
	if err != nil {
		return errBadRequest
	}
	if count > 50 {
		return errBadRequest
	}
	links, ok := linksValue.([]any)
	if !ok {
		return errBadRequest
	}
	for _, item := range links {
		pair, ok := item.([]any)
		if !ok || len(pair) != 2 {
			return errBadRequest
		}
		urlValue, ok := pair[1].(string)
		if !ok || !validLinkPattern(urlValue) {
			return errBadRequest
		}
		nameValue, ok := pair[0].(string)
		if !ok {
			// AttributeError: число.strip() → 500.
			return fmt.Errorf("hub: action settings: имя ссылки не строка (%T)", pair[0])
		}
		if strings.TrimSpace(nameValue) == "" {
			return errBadRequest
		}
	}
	return putSetting(ctx, conn, "links", linksValue)
}

// actionPost — действия над постом (требуют id и rev).
func (a *App) actionPost(ctx context.Context, conn *sql.Conn, req map[string]any, op string) error {
	idValue, has := req["id"]
	if !has {
		return errBadRequest
	}
	revValue, has := req["rev"]
	if !has {
		return errBadRequest
	}
	idArg, err := pyDBArg(idValue)
	if err != nil {
		return err
	}
	revArg, err := pyDBArg(revValue)
	if err != nil {
		return err
	}
	var rowID int64
	var kind, state, data, targets sql.NullString
	err = conn.QueryRowContext(ctx,
		"select id,kind,state,data,targets from posts where id=? and rev=?", idArg, revArg).
		Scan(&rowID, &kind, &state, &data, &targets)
	if errors.Is(err, sql.ErrNoRows) {
		return errStale
	}
	if err != nil {
		return err
	}
	if !data.Valid {
		return errBadRequest // json.loads(None) → TypeError → 400
	}
	dataValue, err := decodeJSON([]byte(data.String))
	if err != nil {
		return errBadRequest // json.loads ValueError → 400
	}
	currentState := ""
	if state.Valid {
		currentState = state.String
	}
	kindName := ""
	if kind.Valid {
		kindName = kind.String
	}
	var targetsValue any = map[string]any{}
	var dueValue any

	switch {
	case op == "cancel" && currentState == "scheduled":
		currentState = "review"
	case op == "restore" && currentState == "rejected":
		currentState = "review"
	case op == "reject" && currentState == "review":
		currentState = "rejected"
	case op == "resolve" && currentState == "unknown":
		if !targets.Valid {
			return errBadRequest // json.loads(None) → TypeError → 400
		}
		loaded, err := decodeJSON([]byte(targets.String))
		if err != nil {
			return errBadRequest
		}
		targetsValue = loaded
		currentState = "checked"
	case op == "exported" && currentState == "review":
		currentState = "exported"
	case (op == "save" || op == "approve") && currentState == "review":
		dataMap, ok := dataValue.(map[string]any)
		if !ok {
			return errBadRequest // data[key]=... TypeError → 400
		}
		keys := []string{"tg", "x", "li"}
		if kindName == "media" {
			keys = []string{"ig"}
		}
		copyValue, has := req["copy"]
		if !has {
			return errBadRequest
		}
		copyMap, ok := copyValue.(map[string]any)
		if !ok {
			return errBadRequest
		}
		limits := map[string]int{"tg": 4096, "x": 280, "li": 3000, "ig": 2200}
		for _, key := range keys {
			textValue, has := copyMap[key]
			if !has {
				return errBadRequest // KeyError → 400
			}
			text, ok := textValue.(string)
			if !ok {
				// AttributeError: число.strip() → 500.
				return fmt.Errorf("hub: action %s: copy[%s] не строка (%T)", op, key, textValue)
			}
			text = strings.TrimSpace(text)
			length := utf8.RuneCountInString(text)
			if length < 1 || length > limits[key] {
				return errBadRequest
			}
			dataMap[key] = text
		}
		if keys[0] == "ig" {
			if err := applyMediaFiles(req, dataMap); err != nil {
				return err
			}
		}
		dataValue = dataMap
		if op == "approve" {
			approvedTargets, err := a.approveTargets(keys, req)
			if err != nil {
				return err
			}
			targetsValue = approvedTargets
			due, err := approveDue(req, a)
			if err != nil {
				return err
			}
			dueValue = due
			currentState = "scheduled"
		}
	default:
		return errBadRequest // ValueError("state")
	}
	dataJSON, err := jsonx.Marshal(dataValue)
	if err != nil {
		return err
	}
	targetsJSON, err := jsonx.Marshal(targetsValue)
	if err != nil {
		return err
	}
	_, err = conn.ExecContext(ctx,
		"update posts set data=?,state=?,targets=?,due=?,context=?,rev=rev+1 where id=?",
		string(dataJSON), currentState, string(targetsJSON), dueValue, a.contextHash(), rowID)
	return err
}

// applyMediaFiles — проверка files для media-поста: непустой список
// уникальных строк, подмножество data["files"]; в data сохраняется список
// запроса (как data["files"]=files в Python).
func applyMediaFiles(req map[string]any, data map[string]any) error {
	value, has := req["files"]
	if !has {
		return errBadRequest
	}
	list, ok := value.([]any)
	if !ok || len(list) == 0 {
		return errBadRequest
	}
	selected := make([]string, 0, len(list))
	seen := make(map[string]bool, len(list))
	for _, item := range list {
		name, ok := item.(string)
		if !ok {
			return errBadRequest
		}
		if seen[name] {
			return errBadRequest
		}
		seen[name] = true
		selected = append(selected, name)
	}
	allowedValue, has := data["files"]
	if !has {
		return errBadRequest
	}
	allowedList, ok := allowedValue.([]any)
	if !ok {
		return errBadRequest
	}
	allowed := make(map[string]bool, len(allowedList))
	for _, item := range allowedList {
		if name, ok := item.(string); ok {
			allowed[name] = true
		}
	}
	for _, name := range selected {
		if !allowed[name] {
			return errBadRequest
		}
	}
	data["files"] = value
	return nil
}

// approveTargets — targets approve: непустой dict.fromkeys(req["targets"],
// "pending"), сети только из keys; ig требует configured()["ig"], при LIVE=1
// все сети должны быть настроены.
func (a *App) approveTargets(keys []string, req map[string]any) (map[string]any, error) {
	value, has := req["targets"]
	if !has {
		return nil, errBadRequest
	}
	names := make([]string, 0)
	switch targets := value.(type) {
	case []any:
		for _, item := range targets {
			name, ok := item.(string)
			if !ok {
				return nil, errBadRequest // unhashable/не строка → TypeError/подмножество → 400
			}
			names = append(names, name)
		}
	case map[string]any:
		for name := range targets {
			names = append(names, name) // dict.fromkeys(dict) перебирает ключи
		}
	case string:
		for _, r := range targets {
			names = append(names, string(r)) // dict.fromkeys(str) перебирает символы
		}
	default:
		return nil, errBadRequest
	}
	targets := make(map[string]any, len(names))
	for _, name := range names {
		allowed := false
		for _, key := range keys {
			if key == name {
				allowed = true
				break
			}
		}
		if !allowed {
			return nil, errBadRequest
		}
		targets[name] = "pending"
	}
	if len(targets) == 0 {
		return nil, errBadRequest
	}
	if _, has := targets["ig"]; has && !a.Configured()["ig"] {
		return nil, errBadRequest // "personal"
	}
	if a.env("LIVE") == "1" {
		configured := a.Configured()
		for target := range targets {
			if !configured[target] {
				return nil, errBadRequest // "credentials"
			}
		}
	}
	return targets, nil
}

// approveDue — float(req.get("due") or time.time()) и окно
// now-120 < due < now+31536000 (Review Focus 4). Как в Python, время для
// окна берётся отдельным вызовом после разбора due.
func approveDue(req map[string]any, a *App) (float64, error) {
	due := a.nowSec()
	if value, has := req["due"]; has && jsonTruthy(value) {
		converted, err := pyFloatValue(value)
		if err != nil {
			return 0, errBadRequest
		}
		due = converted
	}
	now := a.nowSec()
	if !(now-120 < due && due < now+31536000) {
		return 0, errBadRequest // "date"
	}
	return due, nil
}

// putSetting — jobs.put(c, name, val): insert or replace в settings.
func putSetting(ctx context.Context, conn *sql.Conn, name string, value any) error {
	raw, err := jsonx.Marshal(value)
	if err != nil {
		return err
	}
	_, err = conn.ExecContext(ctx, "insert or replace into settings values(?,?)", name, string(raw))
	return err
}

// strictJSONInt — int из json.loads без bool/float (type(day)!=int в Python).
func strictJSONInt(v any) (int64, bool) {
	number, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	text := number.String()
	if text == "" {
		return 0, false
	}
	for i := 0; i < len(text); i++ {
		if i == 0 && text[i] == '-' && len(text) > 1 {
			continue
		}
		if text[i] < '0' || text[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return 0, false // вне int64 → не в range(8)/range(24) → 400
	}
	return n, true
}

// pyIntPair — day,hour=map(int, req[k]) для settings (список или строка из
// двух символов, как перебираемые в Python).
func pyIntPair(v any) (int64, int64, error) {
	var items []any
	switch x := v.(type) {
	case []any:
		if len(x) != 2 {
			return 0, 0, errors.New("длина не 2")
		}
		items = x
	case string:
		runes := []rune(x)
		if len(runes) != 2 {
			return 0, 0, errors.New("длина не 2")
		}
		items = []any{string(runes[0]), string(runes[1])}
	default:
		return 0, 0, errors.New("не перебираемое значение")
	}
	day, err := pyIntValue(items[0])
	if err != nil {
		return 0, 0, err
	}
	hour, err := pyIntValue(items[1])
	if err != nil {
		return 0, 0, err
	}
	return day, hour, nil
}

// pyIntValue — int(v) для значения из json.loads.
func pyIntValue(v any) (int64, error) {
	switch x := v.(type) {
	case json.Number:
		text := x.String()
		if i, err := strconv.ParseInt(text, 10, 64); err == nil {
			return i, nil
		}
		f, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return 0, err
		}
		if math.IsInf(f, 0) || math.IsNaN(f) {
			return 0, errors.New("int: не конечное число")
		}
		return int64(f), nil
	case string:
		return pyInt(x)
	case bool:
		if x {
			return 1, nil
		}
		return 0, nil
	case int64:
		return x, nil
	case int:
		return int64(x), nil
	case float64:
		if math.IsInf(x, 0) || math.IsNaN(x) {
			return 0, errors.New("int: не конечное число")
		}
		return int64(x), nil
	default:
		return 0, fmt.Errorf("int(%T)", v)
	}
}

// pyFloatValue — float(v) для значения из json.loads.
func pyFloatValue(v any) (float64, error) {
	switch x := v.(type) {
	case json.Number:
		return strconv.ParseFloat(x.String(), 64)
	case string:
		return strconv.ParseFloat(strings.TrimSpace(x), 64)
	case bool:
		if x {
			return 1, nil
		}
		return 0, nil
	case int64:
		return float64(x), nil
	case int:
		return float64(x), nil
	case float64:
		return x, nil
	default:
		return 0, fmt.Errorf("float(%T)", v)
	}
}

// pyDBArg приводит значение из json.loads к параметру sqlite3 как Python:
// int → INTEGER, float → REAL, bool → 1/0, str → TEXT, None → NULL; слишком
// большое целое/список/объект — ошибка (OverflowError/InterfaceError → 500).
func pyDBArg(v any) (any, error) {
	switch x := v.(type) {
	case nil:
		return nil, nil
	case bool:
		if x {
			return int64(1), nil
		}
		return int64(0), nil
	case string:
		return x, nil
	case json.Number:
		text := x.String()
		if !strings.ContainsAny(text, ".eE") {
			if i, err := strconv.ParseInt(text, 10, 64); err == nil {
				return i, nil
			}
			return nil, fmt.Errorf("hub: целое вне диапазона SQLite: %s", text)
		}
		f, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return nil, err
		}
		return f, nil
	case float64:
		return x, nil
	case int64:
		return x, nil
	case int:
		return int64(x), nil
	default:
		return nil, fmt.Errorf("hub: неподдерживаемый параметр SQLite %T", v)
	}
}

// pyEqual — == для значений из json.loads: числа (включая bool ↔ int, как в
// Python) сравниваются по значению, списки и объекты — рекурсивно.
func pyEqual(a, b any) bool {
	if af, ok := numberValue(a); ok {
		bf, ok := numberValue(b)
		return ok && af == bf
	}
	switch x := a.(type) {
	case nil:
		return b == nil
	case string:
		y, ok := b.(string)
		return ok && x == y
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !pyEqual(x[i], y[i]) {
				return false
			}
		}
		return true
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for key, value := range x {
			other, has := y[key]
			if !has || !pyEqual(value, other) {
				return false
			}
		}
		return true
	}
	return false
}

func numberValue(v any) (float64, bool) {
	switch x := v.(type) {
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case float64:
		return x, true
	case int64:
		return float64(x), true
	case int:
		return float64(x), true
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	default:
		return 0, false
	}
}

// validLinkPattern — re.fullmatch(r"https?://[^\s]+", url): схема http/https
// и хотя бы один не-пробельный символ (unicode-пробелы как \s в Python).
func validLinkPattern(rawurl string) bool {
	var rest string
	switch {
	case strings.HasPrefix(rawurl, "https://"):
		rest = rawurl[len("https://"):]
	case strings.HasPrefix(rawurl, "http://"):
		rest = rawurl[len("http://"):]
	default:
		return false
	}
	if rest == "" {
		return false
	}
	for _, r := range rest {
		if unicode.IsSpace(r) {
			return false
		}
	}
	return true
}
