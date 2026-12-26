package hub

// Сборка ответа GET /state — порт state(), matches(), study.summary() и
// j.setting() из hub (server.py, study.py, jobs.py).

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Faton6/home-lab/internal/jsonx"
)

// parseQuery — разбор query как parse_qs(query, max_num_fields=12) в Python:
// split по '&', пустые значения отбрасываются (keep_blank_values=False),
// больше 12 полей — ValueError (→ 400).
func parseQuery(raw string) (map[string][]string, error) {
	if strings.Count(raw, "&")+1 > 12 {
		return nil, errBadRequest
	}
	opts := make(map[string][]string)
	if raw == "" {
		return opts, nil
	}
	for _, pair := range strings.Split(raw, "&") {
		if pair == "" {
			continue
		}
		name, value := pair, ""
		if i := strings.IndexByte(pair, '='); i >= 0 {
			name, value = pair[:i], pair[i+1:]
		}
		name = unquotePlus(name)
		value = unquotePlus(value)
		if value == "" {
			continue
		}
		opts[name] = append(opts[name], value)
	}
	return opts, nil
}

func unquotePlus(s string) string {
	// Python unquote(errors='replace') не падает на битом %; Go QueryUnescape
	// возвращает ошибку — в этом случае оставляем строку как есть.
	if out, err := url.QueryUnescape(s); err == nil {
		return out
	}
	return s
}

// state собирает ответ GET /state (state(query) из hub/server.py).
func (a *App) state(rawQuery string) (*orderedObject, error) {
	opts, err := parseQuery(rawQuery)
	if err != nil {
		return nil, err
	}
	param := func(key string) string {
		if values := opts[key]; len(values) > 0 {
			return values[0]
		}
		return ""
	}
	section := param("section")
	status := param("status")
	term := strings.ToLower(strings.TrimSpace(param("q")))
	if runes := []rune(term); len(runes) > 180 {
		term = string(runes[:180])
	}

	var where []string
	var args []any
	if section == "active" || section == "archive" || section == "media" || section == "research" {
		op := "in"
		if section == "archive" {
			op = "not in"
		}
		where = append(where, "state "+op+" ('review','scheduled','unknown','sending')")
		if section == "media" || section == "research" {
			where = append(where, "kind=?")
			args = append(args, section)
		}
	} else if section == "summary" {
		where = append(where, "0")
	}
	if idParam := param("id"); idParam != "" {
		id, err := pyInt(idParam)
		if err != nil {
			return nil, errBadRequest
		}
		where = append(where, "id=?")
		args = append(args, id)
	}
	if status != "" && status != "all" {
		where = append(where, "state=?")
		args = append(args, status)
	}
	clause := ""
	if len(where) > 0 {
		clause = " where " + strings.Join(where, " and ")
	}

	ctx := context.Background()
	var result *orderedObject
	err = a.store.readTx(ctx, func(conn *sql.Conn) error {
		sqlText := "select id,kind,state,rev,data,due,targets from posts" + clause + " order by id desc"
		rows, err := conn.QueryContext(ctx, sqlText, args...)
		if err != nil {
			return err
		}
		type postRow struct {
			id      int64
			kind    sql.NullString
			state   sql.NullString
			rev     sql.NullInt64
			data    sql.NullString
			due     sql.NullFloat64
			targets sql.NullString
		}
		var matched []postRow
		for rows.Next() {
			var row postRow
			if err := rows.Scan(&row.id, &row.kind, &row.state, &row.rev, &row.data, &row.due, &row.targets); err != nil {
				rows.Close()
				return err
			}
			// Фильтр q (SQL-функция matches в Python): применяется до подсчёта
			// total и пагинации, поэтому фильтруем до limit/offset.
			if term != "" {
				if !row.data.Valid {
					rows.Close()
					return fmt.Errorf("hub: state: data IS NULL у поста %d", row.id)
				}
				ok, err := matchesTerm(row.data.String, term)
				if err != nil {
					rows.Close()
					return err
				}
				if !ok {
					continue
				}
			}
			matched = append(matched, row)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		total := len(matched)
		sizeParam := param("size")
		if sizeParam == "" {
			sizeParam = "12"
		}
		size, err := pyInt(sizeParam)
		if err != nil {
			return errBadRequest
		}
		if size < 1 {
			size = 1
		}
		if size > 48 {
			size = 48
		}
		pages := (total + int(size) - 1) / int(size)
		if pages < 1 {
			pages = 1
		}
		pageParam := param("page")
		if pageParam == "" {
			pageParam = "1"
		}
		page, err := pyInt(pageParam)
		if err != nil {
			return errBadRequest
		}
		if page < 1 {
			page = 1
		}
		if int(page) > pages {
			page = int64(pages)
		}
		selected := matched
		if len(opts) > 0 {
			// Квирк Python: limit/offset добавляются только при непустом query.
			start := (int(page) - 1) * int(size)
			end := start + int(size)
			if start > len(matched) {
				start = len(matched)
			}
			if end > len(matched) {
				end = len(matched)
			}
			selected = matched[start:end]
		}

		posts := make([]any, 0, len(selected))
		for _, row := range selected {
			data, err := decodePostJSON(row.data)
			if err != nil {
				return err
			}
			targets, err := decodePostJSON(row.targets)
			if err != nil {
				return err
			}
			post := newOrdered()
			post.set("id", row.id)
			post.set("kind", nullString(row.kind))
			post.set("state", nullString(row.state))
			post.set("rev", nullInt(row.rev))
			post.set("data", data)
			post.set("due", nullFloat(row.due))
			post.set("targets", targets)
			posts = append(posts, post)
		}

		jobRows, err := conn.QueryContext(ctx, "select id,kind,status,note from jobs order by id desc limit 20")
		if err != nil {
			return err
		}
		jobs := make([]any, 0, 20)
		for jobRows.Next() {
			var id int64
			var kind, jobStatus, note sql.NullString
			if err := jobRows.Scan(&id, &kind, &jobStatus, &note); err != nil {
				jobRows.Close()
				return err
			}
			job := newOrdered()
			job.set("id", id)
			job.set("kind", nullString(kind))
			job.set("status", nullString(jobStatus))
			job.set("note", nullString(note))
			jobs = append(jobs, job)
		}
		if err := jobRows.Err(); err != nil {
			jobRows.Close()
			return err
		}
		jobRows.Close()

		defaultLinks := make([][]string, 0, 4)
		for _, link := range [][2]string{
			{"Immich", "IMMICH_LINK"}, {"Nextcloud", "CLOUD_LINK"},
			{"Collabora", "OFFICE_LINK"}, {"Portainer", "PORT_LINK"},
		} {
			if value := a.env(link[1]); value != "" {
				defaultLinks = append(defaultLinks, []string{link[0], value})
			}
		}
		links, err := a.setting(ctx, conn, "links", defaultLinks)
		if err != nil {
			return err
		}

		counts := newOrdered()
		reviewCount, scheduledCount, mediaCount := 0, 0, 0
		if section == "active" {
			for _, row := range matched {
				if row.state.Valid {
					switch row.state.String {
					case "review":
						reviewCount++
					case "scheduled":
						scheduledCount++
					}
				}
				if row.kind.Valid && row.kind.String == "media" {
					mediaCount++
				}
			}
		}
		counts.set("review", reviewCount)
		counts.set("scheduled", scheduledCount)
		counts.set("media", mediaCount)

		study, err := a.studySummary(ctx, conn)
		if err != nil {
			return err
		}
		research, err := a.setting(ctx, conn, "research", []int{1, 10})
		if err != nil {
			return err
		}
		mediaSetting, err := a.setting(ctx, conn, "media", []int{7, 18})
		if err != nil {
			return err
		}

		integrations := newOrdered()
		integrations.set("DeepSeek", a.env("DEEPSEEK_API_KEY") != "")
		integrations.set("Hermes Gateway", a.gatewayConfigured() && a.env("HERMES_KEY") != "")
		integrations.set("Immich", a.env("IMMICH_KEY") != "")
		integrations.set("Ollama", a.env("VISION_URL") != "")
		bot, owner := a.Alerts()
		integrations.set("Уведомления Telegram", bot != "" && owner != "")

		channels := newOrdered()
		channels.set("tg", a.env("TG_CHANNEL"))
		channels.set("ig", a.env("IG_ACCOUNT"))
		channels.set("li", a.env("LI_PERSON"))
		channels.set("x", a.env("X_NAME"))

		result = newOrdered()
		result.set("publicUrl", a.env("PUBLIC_URL"))
		result.set("counts", counts)
		result.set("page", int(page))
		result.set("pages", pages)
		result.set("total", total)
		result.set("study", study)
		result.set("posts", posts)
		result.set("jobs", jobs)
		result.set("links", links)
		result.set("health", a.healthChecks())
		result.set("live", a.env("LIVE") == "1")
		result.set("configured", a.Configured())
		result.set("research", research)
		result.set("media", mediaSetting)
		result.set("integrations", integrations)
		result.set("channels", channels)
		result.set("zone", a.envOr("TZ", "Europe/Istanbul"))
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// matchesTerm — SQL-функция matches из Python: подстрока term в casefold
// значениях полей title,source,check,tg,x,li,ig (отсутствующее поле — "").
func matchesTerm(raw, term string) (bool, error) {
	item, err := decodeJSON([]byte(raw))
	if err != nil {
		return false, fmt.Errorf("hub: state: data не JSON: %w", err)
	}
	object, ok := item.(map[string]any)
	if !ok {
		return false, fmt.Errorf("hub: state: data не объект (%T)", item)
	}
	for _, key := range []string{"title", "source", "check", "tg", "x", "li", "ig"} {
		value := ""
		if fieldValue, exists := object[key]; exists {
			value = pyStr(fieldValue)
		}
		if strings.Contains(strings.ToLower(value), term) {
			return true, nil
		}
	}
	return false, nil
}

// pyStr — str(v) для значения из json.loads (числа — json.Number).
func pyStr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case string:
		return x
	case bool:
		if x {
			return "True"
		}
		return "False"
	case json.Number:
		return x.String()
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	case int64:
		return strconv.FormatInt(x, 10)
	case int:
		return strconv.Itoa(x)
	default:
		if encoded, err := jsonx.Marshal(v); err == nil {
			return string(encoded)
		}
		return fmt.Sprint(v)
	}
}

// pyLen — len(v) для значения из json.loads (list/dict/str).
func pyLen(v any) (int, error) {
	switch x := v.(type) {
	case []any:
		return len(x), nil
	case map[string]any:
		return len(x), nil
	case string:
		return utf8.RuneCountInString(x), nil
	default:
		return 0, fmt.Errorf("hub: len(%T)", v)
	}
}

// pyInt — int(str) для параметров query и строк из JSON: пробелы по краям,
// необязательный знак, десятичные ASCII-цифры; '_' допустим только одиночным
// разделителем между цифрами (int("_1") и int("1__0") в Python — ValueError).
func pyInt(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, errBadRequest
	}
	i := 0
	negative := false
	if s[0] == '+' || s[0] == '-' {
		negative = s[0] == '-'
		i++
		if i == len(s) {
			return 0, errBadRequest
		}
	}
	var digits strings.Builder
	prevDigit := false
	for ; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9':
			digits.WriteByte(c)
			prevDigit = true
		case c == '_':
			if !prevDigit || i == len(s)-1 {
				return 0, errBadRequest
			}
			prevDigit = false
		default:
			return 0, errBadRequest
		}
	}
	if digits.Len() == 0 || !prevDigit {
		return 0, errBadRequest
	}
	number := digits.String()
	if negative {
		number = "-" + number
	}
	return strconv.ParseInt(number, 10, 64)
}

// setting — j.setting(c, name, default): значение settings JSON или default.
func (a *App) setting(ctx context.Context, conn *sql.Conn, name string, def any) (any, error) {
	var raw sql.NullString
	err := conn.QueryRowContext(ctx, "select val from settings where name=?", name).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return def, nil
	}
	if err != nil {
		return nil, err
	}
	if !raw.Valid {
		return nil, errBadRequest // json.loads(None) → TypeError → 400
	}
	value, err := decodeJSON([]byte(raw.String))
	if err != nil {
		return nil, errBadRequest // json.loads ValueError → 400
	}
	return value, nil
}

// studySummary — study.summary(c) из hub/study.py: due/new/active/building по
// неархивным курсам (catalog() с отметками lessons).
func (a *App) studySummary(ctx context.Context, conn *sql.Conn) (*orderedObject, error) {
	today := a.now().Format("2006-01-02")
	rows, err := conn.QueryContext(ctx, "SELECT id,status,plan,archived FROM courses ORDER BY id DESC")
	if err != nil {
		return nil, err
	}
	type course struct {
		id       int64
		status   sql.NullString
		plan     sql.NullString
		archived sql.NullInt64
	}
	var courses []course
	for rows.Next() {
		var c course
		if err := rows.Scan(&c.id, &c.status, &c.plan, &c.archived); err != nil {
			rows.Close()
			return nil, err
		}
		courses = append(courses, c)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	due, newCount, active, building := 0, 0, 0, 0
	for _, c := range courses {
		if c.archived.Valid && c.archived.Int64 != 0 {
			continue
		}
		if !c.plan.Valid {
			return nil, errBadRequest // json.loads(None) → TypeError → 400
		}
		planValue, err := decodeJSON([]byte(c.plan.String))
		if err != nil {
			return nil, errBadRequest // json.loads ValueError → 400
		}
		plan, ok := planValue.([]any)
		if !ok {
			return nil, fmt.Errorf("hub: study: plan курса %d не список (%T)", c.id, planValue)
		}
		type lessonState struct {
			ready  bool
			passed bool
			review bool
		}
		lessons := make([]lessonState, len(plan))
		lessonRows, err := conn.QueryContext(ctx, "SELECT idx,passed,due FROM lessons WHERE cid=?", c.id)
		if err != nil {
			return nil, err
		}
		for lessonRows.Next() {
			var idx, passed sql.NullInt64
			var lessonDue sql.NullString
			if err := lessonRows.Scan(&idx, &passed, &lessonDue); err != nil {
				lessonRows.Close()
				return nil, err
			}
			if !idx.Valid || idx.Int64 < 0 || idx.Int64 >= int64(len(plan)) {
				lessonRows.Close()
				return nil, errBadRequest // IndexError: plan[l.idx] → 400
			}
			lesson := &lessons[idx.Int64]
			lesson.ready = true
			lesson.passed = passed.Valid && passed.Int64 != 0
			lesson.review = lessonDue.Valid && lessonDue.String != "" && lessonDue.String <= today
		}
		if err := lessonRows.Err(); err != nil {
			lessonRows.Close()
			return nil, err
		}
		lessonRows.Close()
		for _, lesson := range lessons {
			if lesson.review {
				due++
			}
			if lesson.ready && !lesson.passed && !lesson.review {
				newCount++
			}
		}
		active++
		if c.status.Valid && (c.status.String == "queued" || c.status.String == "running") {
			building++
		}
	}
	out := newOrdered()
	out.set("due", due)
	out.set("new", newCount)
	out.set("active", active)
	out.set("building", building)
	return out, nil
}

// decodePostJSON — json.loads(p["data"]) в state(): NULL или битый JSON → 400.
func decodePostJSON(v sql.NullString) (any, error) {
	if !v.Valid {
		return nil, errBadRequest
	}
	value, err := decodeJSON([]byte(v.String))
	if err != nil {
		return nil, errBadRequest
	}
	return value, nil
}

func nullString(v sql.NullString) any {
	if v.Valid {
		return v.String
	}
	return nil
}

func nullInt(v sql.NullInt64) any {
	if v.Valid {
		return v.Int64
	}
	return nil
}

// pyFloat — float64 в JSON как float в Python: целозначное значение пишется
// с дробной частью («1.0», а не «1»), чтобы не терять тип float (json.loads
// в Python различает int и float).
type pyFloat float64

func (f pyFloat) MarshalJSON() ([]byte, error) {
	v := float64(f)
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return jsonx.Marshal(nil)
	}
	abs := math.Abs(v)
	if abs == 0 || (abs >= 1e-4 && abs < 1e16) {
		text := strconv.FormatFloat(v, 'f', -1, 64)
		if !strings.Contains(text, ".") {
			text += ".0"
		}
		return []byte(text), nil
	}
	return []byte(strconv.FormatFloat(v, 'g', -1, 64)), nil
}

func nullFloat(v sql.NullFloat64) any {
	if v.Valid {
		return pyFloat(v.Float64)
	}
	return nil
}
