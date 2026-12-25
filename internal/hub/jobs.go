package hub

// Очередь заданий, контекст публикаций, билеты доставки, диспетчер, циклы и
// шаг генерации — порт hub/jobs.py (enqueue/context/dispatch/loop/generate) и
// hub/publish.py::ticket. Сетевые публикация/уведомления/research-конвейер
// подключаются в Task 11 через хуки App (publishFn/notifyFn/researchFn).

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Faton6/home-lab/internal/jsonx"
)

// enqueue — jobs.enqueue(c, kind, note, stamp): kind ∈ research|media, note
// обрезается до 7000 символов; при пустом stamp (Python None) проверяется
// дубль среди queued/running (media игнорирует note, research сравнивает note),
// затем insert or ignore (stamp=NULL не конфликтует по UNIQUE).
func (a *App) enqueue(ctx context.Context, conn *sql.Conn, kind, note, stamp string) error {
	if kind != "research" && kind != "media" {
		return errBadRequest // ValueError → 400
	}
	note = truncateRunes(note, 7000)
	if stamp == "" {
		query := "select 1 from jobs where kind=? and status in ('queued','running') and (kind='media' or note=?)"
		args := []any{kind, note}
		if kind == "media" {
			query = "select 1 from jobs where kind=? and status in ('queued','running')"
			args = []any{kind}
		}
		var one int
		err := conn.QueryRowContext(ctx, query, args...).Scan(&one)
		switch {
		case err == nil:
			return nil
		case errors.Is(err, sql.ErrNoRows):
		default:
			return err
		}
	}
	var stampArg any
	if stamp != "" {
		stampArg = stamp
	}
	_, err := conn.ExecContext(ctx,
		"insert or ignore into jobs(kind,note,status,stamp) values(?,?,'queued',?)", kind, note, stampArg)
	return err
}

func truncateRunes(s string, limit int) string {
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	return string([]rune(s)[:limit])
}

// contextHash — jobs.context(): sha256 от json.dumps([...9 значений...],
// ensure_ascii=False) с Python-разделителями ", "; TG_BOT — publication_bot(),
// отсутствующая переменная — null (os.getenv → None), явно пустая — "".
func (a *App) contextHash() string {
	keys := []string{
		"LIVE", "TG_BOT", "TG_CHANNEL", "X_TOKEN", "LI_TOKEN", "LI_PERSON",
		"IG_TOKEN", "IG_ACCOUNT", "PUBLIC_URL",
	}
	a.conns.mu.RLock()
	values := make([]string, 0, len(keys))
	for _, key := range keys {
		var value string
		var present bool
		if key == "TG_BOT" {
			value, present = a.envLookupLocked("TG_PUBLISH_BOT")
			if value == "" {
				value, present = a.envLookupLocked("TG_BOT")
			}
		} else {
			value, present = a.envLookupLocked(key)
		}
		if present {
			values = append(values, pyJSONQuote(value))
		} else {
			values = append(values, "null")
		}
	}
	a.conns.mu.RUnlock()
	var b strings.Builder
	b.WriteByte('[')
	b.WriteString(strings.Join(values, ", "))
	b.WriteByte(']')
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

// pyJSONQuote — строка JSON как json.dumps(s, ensure_ascii=False): без
// HTML-экранирования и без \u2028/\u2029; управляющие символы как в Python.
func pyJSONQuote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

// ticket — publish.ticket(password, name, exp): hex(HMAC-SHA256(password,
// name+"/"+exp)).
func ticket(password, name string, exp int64) string {
	return ticketString(password, name, strconv.FormatInt(exp, 10))
}

func ticketString(password, name, exp string) string {
	mac := hmac.New(sha256.New, []byte(password))
	mac.Write([]byte(name + "/" + exp))
	return hex.EncodeToString(mac.Sum(nil))
}

// dispatchOnce — один шаг jobs.dispatch(): выбирает scheduled-пост c
// due<=now; при смене контекста или опоздании >1800 с возвращает в review,
// иначе помечает sending и публикует по сетям (LIVE=1 → publishFn, иначе
// "test"), обновляя targets после каждой сети, затем state и notifyFn.
func (a *App) dispatchOnce(ctx context.Context) {
	if err := a.dispatch(ctx); err != nil && ctx.Err() == nil {
		log.Printf("hub: dispatchOnce: %T", err)
	}
}

func (a *App) dispatch(ctx context.Context) error {
	var postID int64
	var data, targets, hash sql.NullString
	var due sql.NullFloat64
	proceed := false
	err := a.store.writeTx(ctx, func(conn *sql.Conn) error {
		now := a.nowSec()
		err := conn.QueryRowContext(ctx,
			"select id,data,targets,context,due from posts where state='scheduled' and due<=? order by due limit 1",
			now).Scan(&postID, &data, &targets, &hash, &due)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		late := a.nowSec()-due.Float64 > 1800
		if !hash.Valid || hash.String != a.contextHash() || late {
			_, err := conn.ExecContext(ctx,
				"update posts set state='review',targets='{}',due=null,rev=rev+1 where id=?", postID)
			return err
		}
		if _, err := conn.ExecContext(ctx,
			"update posts set state='sending',rev=rev+1 where id=?", postID); err != nil {
			return err
		}
		proceed = true
		return nil
	})
	if err != nil {
		return err
	}
	if !proceed {
		return nil
	}
	if !targets.Valid {
		return fmt.Errorf("hub: dispatch: targets IS NULL у поста %d", postID) // json.loads(None) → TypeError
	}
	decodedTargets, err := decodeJSON([]byte(targets.String))
	if err != nil {
		return fmt.Errorf("hub: dispatch: targets: %w", err)
	}
	targetMap, ok := decodedTargets.(map[string]any)
	if !ok {
		return fmt.Errorf("hub: dispatch: targets не объект (%T)", decodedTargets)
	}
	live := a.env("LIVE") == "1"
	networks := make([]string, 0, len(targetMap))
	for network := range targetMap {
		networks = append(networks, network)
	}
	sort.Strings(networks)
	for _, network := range networks {
		value := "test"
		if live {
			value = "unknown"
			if dataValue, err := decodePostJSON(data); err == nil {
				if dataMap, ok := dataValue.(map[string]any); ok && a.publishFn != nil {
					if result, err := a.publishFn(ctx, network, dataMap); err == nil {
						value = "ok " + result
					}
				}
			}
		}
		targetMap[network] = value
		raw, err := jsonx.Marshal(targetMap)
		if err != nil {
			return err
		}
		if err := a.store.writeTx(ctx, func(conn *sql.Conn) error {
			_, err := conn.ExecContext(ctx, "update posts set targets=? where id=?", string(raw), postID)
			return err
		}); err != nil {
			return err
		}
	}
	state := "test"
	if live {
		state = "posted"
	}
	for _, value := range targetMap {
		if text, ok := value.(string); ok && text == "unknown" {
			state = "unknown"
			break
		}
	}
	if err := a.store.writeTx(ctx, func(conn *sql.Conn) error {
		_, err := conn.ExecContext(ctx, "update posts set state=?,rev=rev+1 where id=?", state, postID)
		return err
	}); err != nil {
		return err
	}
	if a.notifyFn != nil {
		a.notifyFn(ctx, "Выпуск "+strconv.FormatInt(postID, 10)+" · "+state+" · "+pyDumps(targetMap))
	}
	return nil
}

// pyDumps — json.dumps(dict, ensure_ascii=False) с Python-разделителями
// (", " / ": ") для текста уведомления; ключи сортируются (порядок map в Go
// не сохраняется, для одной сети совпадает с Python дословно).
func pyDumps(m map[string]any) string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteByte('{')
	for i, key := range keys {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(pyJSONQuote(key))
		b.WriteString(": ")
		if text, ok := m[key].(string); ok {
			b.WriteString(pyJSONQuote(text))
			continue
		}
		if raw, err := jsonx.Marshal(m[key]); err == nil {
			b.Write(raw)
		} else {
			b.WriteString("null")
		}
	}
	b.WriteByte('}')
	return b.String()
}

// loop — jobs.loop(fn, delay): fn выполняется сразу и затем каждые every до
// отмены ctx; ошибки fn пишутся в stderr (как print(fn.__name__, type(exc)) в
// Python). Блокирующий: вызывать как `go a.loop(...)`.
func (a *App) loop(ctx context.Context, every time.Duration, fn func(context.Context) error) {
	for {
		if err := fn(ctx); err != nil && ctx.Err() == nil {
			log.Printf("hub: loop: %T", err)
		}
		timer := time.NewTimer(every)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// generateOnce — один шаг jobs.generate(): расписание слотов research/media
// (enqueue со stamp kind-YYYY-MM-DD), затем первая queued-задача: running →
// research (researchFn) → новый пост review → статус done → notifyFn.
// В Task 9 реализованы расписание и ветка research; media-конвейер
// (Immich/ffmpeg/assemble), тексты ошибок по Python-типам и бот — Task 11.
func (a *App) generateOnce(ctx context.Context) {
	if err := a.generate(ctx); err != nil && ctx.Err() == nil {
		log.Printf("hub: generateOnce: %T", err)
	}
}

func (a *App) generate(ctx context.Context) error {
	for _, schedule := range []struct {
		kind string
		def  []any
	}{
		{"research", []any{int64(1), int64(10)}},
		{"media", []any{int64(7), int64(18)}},
	} {
		err := a.store.writeTx(ctx, func(conn *sql.Conn) error {
			value, err := a.setting(ctx, conn, schedule.kind, schedule.def)
			if err != nil {
				return err
			}
			day, hour, err := slotSchedule(value)
			if err != nil {
				return err
			}
			now := a.now()
			weekday := int64(now.Weekday())
			if weekday == 0 {
				weekday = 7 // isoweekday: Пн=1..Вс=7
			}
			if day == float64(weekday) && float64(now.Hour()) >= hour {
				stamp := schedule.kind + "-" + now.Format("2006-01-02")
				return a.enqueue(ctx, conn, schedule.kind, "", stamp)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}

	var jobID int64
	var jobKind, jobNote string
	var archive []any
	claimed := false
	err := a.store.writeTx(ctx, func(conn *sql.Conn) error {
		var kind, note sql.NullString
		err := conn.QueryRowContext(ctx,
			"select id,kind,note from jobs where status='queued' order by id limit 1").
			Scan(&jobID, &kind, &note)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, "update jobs set status='running' where id=?", jobID); err != nil {
			return err
		}
		rows, err := conn.QueryContext(ctx, "select data from posts order by id")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw sql.NullString
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			if !raw.Valid {
				return fmt.Errorf("hub: generate: data IS NULL") // json.loads(None) → TypeError
			}
			value, err := decodeJSON([]byte(raw.String))
			if err != nil {
				return err
			}
			archive = append(archive, value)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if kind.Valid {
			jobKind = kind.String
		}
		if note.Valid {
			jobNote = note.String
		}
		claimed = true
		return nil
	})
	if err != nil {
		return err
	}
	if !claimed {
		return nil
	}
	status := "done"
	if jobKind == "research" {
		history, err := researchHistory(archive)
		if err != nil {
			return err
		}
		var result map[string]any
		if a.researchFn == nil {
			err = errors.New("hub: research не настроен")
		} else {
			result, err = a.researchFn(ctx, jobNote, history)
		}
		if err != nil {
			status = "Проверьте Hermes и источник · " + pythonErrorName(err)
		} else if err := a.store.writeTx(ctx, func(conn *sql.Conn) error {
			return addPost(ctx, conn, jobKind, result)
		}); err != nil {
			// try в generate() покрывает и research(), и add().
			status = "Проверьте Hermes и источник · " + pythonErrorName(err)
		}
	} else {
		// media-конвейер (Immich/ffmpeg/assemble) — Task 11.
		status = "Проверьте Immich и ключ · " + pythonErrorName(errors.New("hub: media не реализовано"))
	}
	if err := a.store.writeTx(ctx, func(conn *sql.Conn) error {
		_, err := conn.ExecContext(ctx, "update jobs set status=? where id=?", status, jobID)
		return err
	}); err != nil {
		return err
	}
	text := "Черновики готовы"
	if status != "done" {
		text = status
	}
	if a.notifyFn != nil {
		a.notifyFn(ctx, text+" · "+jobKind)
	}
	return nil
}

// researchHistory — [p.get("source") or p["title"] for p in archive].
func researchHistory(archive []any) ([]string, error) {
	history := make([]string, 0, len(archive))
	for _, item := range archive {
		post, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("hub: generate: пост не объект (%T)", item) // AttributeError
		}
		if source, has := post["source"]; has && jsonTruthy(source) {
			history = append(history, pyStr(source))
			continue
		}
		title, has := post["title"]
		if !has {
			return nil, fmt.Errorf("hub: generate: нет title у поста") // KeyError
		}
		history = append(history, pyStr(title))
	}
	return history, nil
}

// slotSchedule — day,hour из setting слота как числа (bool → 1/0, как
// True==1 в Python); нечисловой day не совпадает с днём недели (NaN).
func slotSchedule(v any) (float64, float64, error) {
	list, ok := v.([]any)
	if !ok || len(list) != 2 {
		return 0, 0, fmt.Errorf("hub: слот не пара из двух элементов (%T)", v)
	}
	day, err := numberFloat(list[0])
	if err != nil {
		return math.NaN(), 0, nil
	}
	hour, err := numberFloat(list[1])
	if err != nil {
		return day, math.NaN(), nil
	}
	return day, hour, nil
}

func numberFloat(v any) (float64, error) {
	switch x := v.(type) {
	case json.Number:
		return strconv.ParseFloat(x.String(), 64)
	case float64:
		return x, nil
	case int64:
		return float64(x), nil
	case int:
		return float64(x), nil
	case bool:
		if x {
			return 1, nil
		}
		return 0, nil
	default:
		return 0, fmt.Errorf("не число (%T)", v)
	}
}

// addPost — jobs.add(c, kind, data): новый пост review, rev=1, targets '{}'.
func addPost(ctx context.Context, conn *sql.Conn, kind string, data map[string]any) error {
	raw, err := jsonx.Marshal(data)
	if err != nil {
		return err
	}
	_, err = conn.ExecContext(ctx,
		"insert into posts(kind,state,rev,data,targets) values(?,'review',1,?,'{}')", kind, string(raw))
	return err
}

// pyNamedError — ошибка с Python-именем типа для статусов заданий (Task 11
// может реализовать интерфейс на своих типах ошибок).
type pyNamedError interface {
	PythonTypeName() string
}

func pythonErrorName(err error) string {
	var named pyNamedError
	if errors.As(err, &named) {
		return named.PythonTypeName()
	}
	return "Ошибка"
}
