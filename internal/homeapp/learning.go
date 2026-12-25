package homeapp

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Faton6/home-lab/internal/jsonx"
)

// Read-only проекции viblearn-виджета (learning.py): /studio/courses*.
const (
	studyPageSize = 4
	studyMaxID    = int64(1<<53 - 1)
)

var errStudyData = errors.New("invalid study data")

// studyUnit — Unit из learning.py: значения по умолчанию (attempts=0,
// answered=0, review=false, due=null) и строгая валидация данных hub.
type studyUnit struct {
	Idx      int64   `json:"idx"`
	Title    string  `json:"title"`
	Ready    bool    `json:"ready"`
	Passed   bool    `json:"passed"`
	Attempts int64   `json:"attempts"`
	Answered int64   `json:"answered"`
	Review   bool    `json:"review"`
	Due      *string `json:"due"`
}

type studyCourse struct {
	ID       int64       `json:"id"`
	Title    string      `json:"title"`
	Archived bool        `json:"archived"`
	Done     int64       `json:"done"`
	Total    int64       `json:"total"`
	Status   string      `json:"status"`
	Lessons  []studyUnit `json:"lessons"`
}

type studyHistory struct {
	Day    string `json:"day"`
	Score  int64  `json:"score"`
	Total  int64  `json:"total"`
	Course string `json:"course"`
	Lesson string `json:"lesson"`
}

type coursesResponse struct {
	Writes  bool           `json:"writes"`
	Courses []studyCourse  `json:"courses"`
	History []studyHistory `json:"history"`
	Pages   int            `json:"pages"`
}

type studySection struct {
	Label string `json:"label"`
	Text  string `json:"text"`
}

// studyAttempt — Attempt из learning.py (запись истории).
type studyAttempt struct {
	CID   int64
	Idx   int64
	Day   string
	Score int64
	Total int64
}

// pyLaxInt — поле int в pydantic (lax, не Strict): int (включая bool),
// целочисленный float, строка из цифр ("3", " 3 ", "+3", "3_0", "3.0").
func pyLaxInt(v any) (int64, bool) {
	switch x := v.(type) {
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case int:
		return int64(x), true
	case int64:
		return x, true
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) || math.Trunc(x) != x {
			return 0, false
		}
		if x < -9223372036854775808.0 || x >= 9223372036854775808.0 {
			return 0, false
		}
		return int64(x), true
	case json.Number:
		s := string(x)
		if n, ok := parsePyIntString(s); ok {
			return n, true
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || math.Trunc(f) != f {
			return 0, false
		}
		if f < -9223372036854775808.0 || f >= 9223372036854775808.0 {
			return 0, false
		}
		return int64(f), true
	case string:
		return parsePyIntString(x)
	default:
		return 0, false
	}
}

// parsePyIntString разбирает int-строку pydantic: пробелы по краям, знак,
// цифры и одиночные "_"; "3.0" → 3 (целочисленный float).
func parsePyIntString(raw string) (int64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	if strings.Contains(s, ".") {
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || math.Trunc(f) != f {
			return 0, false
		}
		if f < -9223372036854775808.0 || f >= 9223372036854775808.0 {
			return 0, false
		}
		return int64(f), true
	}
	sign := ""
	digits := s
	if digits[0] == '+' || digits[0] == '-' {
		sign = digits[:1]
		digits = digits[1:]
	}
	if digits == "" {
		return 0, false
	}
	cleaned := make([]byte, 0, len(digits))
	prevUnderscore := true
	for i := 0; i < len(digits); i++ {
		c := digits[i]
		if c == '_' {
			if prevUnderscore {
				return 0, false
			}
			prevUnderscore = true
			continue
		}
		if c < '0' || c > '9' {
			return 0, false
		}
		cleaned = append(cleaned, c)
		prevUnderscore = false
	}
	if len(cleaned) == 0 || prevUnderscore {
		return 0, false
	}
	n, err := strconv.ParseInt(sign+string(cleaned), 10, 64)
	return n, err == nil
}

// pyLaxBool — поле bool в pydantic (lax): true/false, 0/1, строки
// true/false/yes/no/on/off/t/f/y/n (без учёта регистра).
func pyLaxBool(v any) (bool, bool) {
	switch x := v.(type) {
	case bool:
		return x, true
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "1", "true", "t", "yes", "y", "on":
			return true, true
		case "0", "false", "f", "no", "n", "off":
			return false, true
		}
		return false, false
	case json.Number:
		switch string(x) {
		case "1", "1.0":
			return true, true
		case "0", "0.0":
			return false, true
		}
		return false, false
	case int:
		if x == 1 {
			return true, true
		}
		if x == 0 {
			return false, true
		}
		return false, false
	case int64:
		if x == 1 {
			return true, true
		}
		if x == 0 {
			return false, true
		}
		return false, false
	case float64:
		if x == 1 {
			return true, true
		}
		if x == 0 {
			return false, true
		}
		return false, false
	default:
		return false, false
	}
}

// pyLaxDate — поле date в pydantic (lax): "YYYY-MM-DD", полночь ISO-datetime
// и unix-время (int/float), попадающее ровно на полночь UTC. Результат —
// строка "YYYY-MM-DD" (как date.isoformat()).
func pyLaxDate(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		if len(x) == 10 {
			t, ok := parseCivilDate(x)
			if !ok {
				return "", false
			}
			return t.Format("2006-01-02"), true
		}
		if len(x) > 10 && (x[10] == 'T' || x[10] == 't' || x[10] == ' ') {
			base, ok := parseCivilDate(x[:10])
			if !ok {
				return "", false
			}
			rest := x[11:]
			for _, layout := range []string{
				"15:04:05.999999999Z07:00", "15:04:05Z07:00",
				"15:04:05.999999999", "15:04:05", "15:04",
			} {
				tm, err := time.Parse(layout, rest)
				if err != nil {
					continue
				}
				if tm.Hour() != 0 || tm.Minute() != 0 || tm.Second() != 0 || tm.Nanosecond() != 0 {
					return "", false
				}
				return base.Format("2006-01-02"), true
			}
		}
		return "", false
	case json.Number:
		s := string(x)
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return dateFromUnix(n)
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || math.Trunc(f) != f {
			return "", false
		}
		if f < -9223372036854775808.0 || f >= 9223372036854775808.0 {
			return "", false
		}
		return dateFromUnix(int64(f))
	case int:
		return dateFromUnix(int64(x))
	case int64:
		return dateFromUnix(x)
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) || math.Trunc(x) != x {
			return "", false
		}
		if x < -9223372036854775808.0 || x >= 9223372036854775808.0 {
			return "", false
		}
		return dateFromUnix(int64(x))
	default:
		return "", false
	}
}

func dateFromUnix(seconds int64) (string, bool) {
	t := time.Unix(seconds, 0).UTC()
	if t.Hour() != 0 || t.Minute() != 0 || t.Second() != 0 {
		return "", false
	}
	return t.Format("2006-01-02"), true
}

func parseCivilDate(s string) (time.Time, bool) {
	t, err := time.Parse("2006-01-02", s)
	if err != nil || t.Format("2006-01-02") != s {
		return time.Time{}, false
	}
	return t, true
}

func parseStudyUnit(raw any) (studyUnit, error) {
	obj, ok := raw.(map[string]any)
	if !ok {
		return studyUnit{}, errStudyData
	}
	idx, ok := pyLaxInt(obj["idx"])
	if !ok || idx < 0 || idx >= 16 {
		return studyUnit{}, errStudyData
	}
	title, ok := obj["title"].(string)
	if !ok || utf8.RuneCountInString(title) > 140 {
		return studyUnit{}, errStudyData
	}
	ready, ok := pyLaxBool(obj["ready"])
	if !ok {
		return studyUnit{}, errStudyData
	}
	passed, ok := pyLaxBool(obj["passed"])
	if !ok {
		return studyUnit{}, errStudyData
	}
	unit := studyUnit{Idx: idx, Title: title, Ready: ready, Passed: passed}
	if rawAttempts, exists := obj["attempts"]; exists {
		attempts, ok := pyLaxInt(rawAttempts)
		if !ok || attempts < 0 || attempts > studyMaxID {
			return studyUnit{}, errStudyData
		}
		unit.Attempts = attempts
	}
	if rawAnswered, exists := obj["answered"]; exists {
		answered, ok := pyLaxInt(rawAnswered)
		if !ok || answered < 0 || answered > 4 {
			return studyUnit{}, errStudyData
		}
		unit.Answered = answered
	}
	if rawReview, exists := obj["review"]; exists {
		review, ok := pyLaxBool(rawReview)
		if !ok {
			return studyUnit{}, errStudyData
		}
		unit.Review = review
	}
	if rawDue, exists := obj["due"]; exists && rawDue != nil {
		due, ok := pyLaxDate(rawDue)
		if !ok {
			return studyUnit{}, errStudyData
		}
		unit.Due = &due
	}
	return unit, nil
}

func parseStudyCourse(raw any) (studyCourse, error) {
	obj, ok := raw.(map[string]any)
	if !ok {
		return studyCourse{}, errStudyData
	}
	id, ok := pyLaxInt(obj["id"])
	if !ok || id < 1 || id > studyMaxID {
		return studyCourse{}, errStudyData
	}
	title, ok := obj["title"].(string)
	if !ok || utf8.RuneCountInString(title) > 160 {
		return studyCourse{}, errStudyData
	}
	archived, ok := pyLaxBool(obj["archived"])
	if !ok {
		return studyCourse{}, errStudyData
	}
	done, ok := pyLaxInt(obj["done"])
	if !ok || done < 0 || done > 16 {
		return studyCourse{}, errStudyData
	}
	total, ok := pyLaxInt(obj["total"])
	if !ok || total < 1 || total > 16 {
		return studyCourse{}, errStudyData
	}
	status, ok := obj["status"].(string)
	if !ok || (status != "queued" && status != "running" && status != "ready" && status != "failed") {
		return studyCourse{}, errStudyData
	}
	lessonsRaw, ok := obj["lessons"].([]any)
	if !ok || len(lessonsRaw) > 16 {
		return studyCourse{}, errStudyData
	}
	lessons := make([]studyUnit, 0, len(lessonsRaw))
	for _, rawUnit := range lessonsRaw {
		unit, err := parseStudyUnit(rawUnit)
		if err != nil {
			return studyCourse{}, err
		}
		lessons = append(lessons, unit)
	}
	return studyCourse{
		ID: id, Title: title, Archived: archived, Done: done, Total: total, Status: status, Lessons: lessons,
	}, nil
}

func parseStudyAttempt(raw any) (studyAttempt, error) {
	obj, ok := raw.(map[string]any)
	if !ok {
		return studyAttempt{}, errStudyData
	}
	cid, ok := pyLaxInt(obj["cid"])
	if !ok || cid < 1 || cid > studyMaxID {
		return studyAttempt{}, errStudyData
	}
	idx, ok := pyLaxInt(obj["idx"])
	if !ok || idx < 0 || idx >= 16 {
		return studyAttempt{}, errStudyData
	}
	dayRaw, exists := obj["day"]
	if !exists || dayRaw == nil {
		return studyAttempt{}, errStudyData
	}
	day, ok := pyLaxDate(dayRaw)
	if !ok {
		return studyAttempt{}, errStudyData
	}
	score, ok := pyLaxInt(obj["score"])
	if !ok || score < 0 || score > 4 {
		return studyAttempt{}, errStudyData
	}
	total, ok := pyLaxInt(obj["total"])
	if !ok || total < 1 || total > 4 {
		return studyAttempt{}, errStudyData
	}
	return studyAttempt{CID: cid, Idx: idx, Day: day, Score: score, Total: total}, nil
}

// courses — GET /studio/courses?page=N (learning.py::courses).
func (a *api) courses(w http.ResponseWriter, r *http.Request) *httpErr {
	page := int64(1)
	if raw, has := queryValue(r.URL.Query(), "page"); has {
		value, ok := laxInt(raw)
		if !ok || value < 1 || value > studyMaxID {
			return invalidRequest()
		}
		page = value
	}
	book, e := a.hubRequest("/study", map[string]any{"op": "catalog"})
	if e != nil {
		return e
	}
	rowsRaw, ok := book["courses"].([]any)
	if !ok {
		return fail(http.StatusBadGateway, "invalid study data")
	}
	rows := make([]map[string]any, 0, len(rowsRaw))
	for _, raw := range rowsRaw {
		row, ok := raw.(map[string]any)
		if !ok {
			return fail(http.StatusBadGateway, "invalid study data")
		}
		if _, has := row["archived"]; !has {
			return fail(http.StatusBadGateway, "invalid study data")
		}
		rows = append(rows, row)
	}
	// sorted(rows, key=lambda row: bool(row["archived"])) — стабильно.
	sort.SliceStable(rows, func(i, j int) bool {
		return !pyTruthy(rows[i]["archived"]) && pyTruthy(rows[j]["archived"])
	})

	start := (page - 1) * studyPageSize
	items := make([]studyCourse, 0, studyPageSize)
	for i := start; i < start+studyPageSize && i < int64(len(rows)); i++ {
		course, err := parseStudyCourse(rows[i])
		if err != nil {
			return fail(http.StatusBadGateway, "invalid study data")
		}
		items = append(items, course)
	}

	history := make([]studyHistory, 0)
	if page == 1 {
		rawHistory, ok := book["history"].([]any)
		if !ok {
			return fail(http.StatusBadGateway, "invalid study data")
		}
		byID := make(map[int64]map[string]any, len(rows))
		for _, row := range rows {
			idRaw, has := row["id"]
			if !has {
				return fail(http.StatusBadGateway, "invalid study data")
			}
			switch idRaw.(type) {
			case []any, map[string]any:
				// unhashable в Python → TypeError
				return fail(http.StatusBadGateway, "invalid study data")
			}
			if id, ok := pyHashableID(idRaw); ok {
				byID[id] = row
			}
		}
		limit := len(rawHistory)
		if limit > 20 {
			limit = 20
		}
		for _, rawRecord := range rawHistory[:limit] {
			attempt, err := parseStudyAttempt(rawRecord)
			if err != nil {
				return fail(http.StatusBadGateway, "invalid study data")
			}
			course, found := byID[attempt.CID]
			if !found {
				continue
			}
			titleRaw, hasTitle := course["title"]
			title, isString := titleRaw.(string)
			if !hasTitle || !isString || utf8.RuneCountInString(title) > 160 {
				return fail(http.StatusBadGateway, "invalid study data")
			}
			lessonsRaw, ok := course["lessons"].([]any)
			if !ok || attempt.Idx >= int64(len(lessonsRaw)) {
				return fail(http.StatusBadGateway, "invalid study data")
			}
			unit, err := parseStudyUnit(lessonsRaw[attempt.Idx])
			if err != nil {
				return fail(http.StatusBadGateway, "invalid study data")
			}
			history = append(history, studyHistory{
				Day: attempt.Day, Score: attempt.Score, Total: attempt.Total,
				Course: title, Lesson: unit.Title,
			})
		}
	}
	jsonx.Write(w, http.StatusOK, "", coursesResponse{
		Writes:  a.cfg.env("HOMEAPP_OWNER_WRITES") == "1",
		Courses: items,
		History: history,
		Pages:   int((int64(len(rows)) + studyPageSize - 1) / studyPageSize),
	})
	return nil
}

// pyHashableID — ключ by_id из Python: int (и целочисленный float, 1.0 == 1).
func pyHashableID(v any) (int64, bool) {
	n, ok := pyStrictInt(v)
	if ok {
		return n, true
	}
	if number, isNumber := v.(json.Number); isNumber {
		f, err := strconv.ParseFloat(string(number), 64)
		if err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && math.Trunc(f) == f &&
			f >= -9223372036854775808.0 && f < 9223372036854775808.0 {
			return int64(f), true
		}
	}
	return 0, false
}

// pathRange — параметр пути int с границами pydantic (ge/le/lt через max).
func pathRange(r *http.Request, name string, min, max int64) (int64, *httpErr) {
	value, ok := laxInt(r.PathValue(name))
	if !ok || value < min || value > max {
		return 0, invalidRequest()
	}
	return value, nil
}

// studyBlocks — _blocks из learning.py: только фиксированные секции,
// без ответов квиза, состояния лаборатории и URL источников.
func studyBlocks(content map[string]any) ([]studySection, error) {
	checked := func(v any, limit int) (string, error) {
		text, ok := v.(string)
		if !ok {
			return "", errStudyData
		}
		length := utf8.RuneCountInString(text)
		if length < 1 || length > limit {
			return "", errStudyData
		}
		return text, nil
	}
	sections := make([]studySection, 0, 7)
	for _, required := range []struct {
		key   string
		label string
		limit int
	}{
		{"theory", "Теория", 5000},
		{"example", "Пример", 2200},
		{"practice", "Задание", 1200},
		{"solution", "Решение", 1800},
	} {
		text, err := checked(content[required.key], required.limit)
		if err != nil {
			return nil, err
		}
		sections = append(sections, studySection{Label: required.label, Text: text})
	}
	for _, optional := range []struct {
		key    string
		label  string
		count  int
		limits []int
		extra  int
	}{
		{"walk", "По шагам", 12, []int{130, 450, 500, 500}, 0},
		{"terms", "Термины", 20, []int{100, 180, 600}, 0},
		{"readings", "Что прочитать", 6, []int{120, 200, 240, 400}, 1},
	} {
		var rows []any
		if raw, exists := content[optional.key]; exists {
			var ok bool
			rows, ok = raw.([]any)
			if !ok {
				return nil, errStudyData
			}
		}
		if len(rows) > optional.count {
			return nil, errStudyData
		}
		lines := make([]string, 0, len(rows))
		for _, rawRow := range rows {
			row, ok := rawRow.([]any)
			if !ok || len(row) != len(optional.limits)+optional.extra {
				return nil, errStudyData
			}
			// zip(row, limits): для readings 5-й элемент (URL) отбрасывается.
			parts := make([]string, len(optional.limits))
			for i, limit := range optional.limits {
				text, err := checked(row[i], limit)
				if err != nil {
					return nil, err
				}
				parts[i] = text
			}
			lines = append(lines, strings.Join(parts, "\n"))
		}
		if len(lines) > 0 {
			sections = append(sections, studySection{Label: optional.label, Text: strings.Join(lines, "\n\n")})
		}
	}
	return sections, nil
}

// lesson — GET /studio/courses/{cid}/lessons/{idx}.
func (a *api) lesson(w http.ResponseWriter, r *http.Request) *httpErr {
	cid, e := pathRange(r, "cid", 1, studyMaxID)
	if e != nil {
		return e
	}
	idx, e := pathRange(r, "idx", 0, 15)
	if e != nil {
		return e
	}
	content, e := a.hubRequest("/study", map[string]any{"op": "read", "id": cid, "idx": idx})
	if e != nil {
		return e
	}
	sections, err := studyBlocks(content)
	if err != nil {
		return fail(http.StatusBadGateway, "invalid study data")
	}
	jsonx.Write(w, http.StatusOK, "", map[string]any{"sections": sections})
	return nil
}

// quiz — GET /studio/courses/{cid}/lessons/{idx}/quiz.
func (a *api) quiz(w http.ResponseWriter, r *http.Request) *httpErr {
	cid, e := pathRange(r, "cid", 1, math.MaxInt64)
	if e != nil {
		return e
	}
	idx, e := pathRange(r, "idx", 0, 15)
	if e != nil {
		return e
	}
	data, e := a.hubRequest("/study", map[string]any{"op": "read", "id": cid, "idx": idx})
	if e != nil {
		return e
	}
	answersRaw, has := data["answers"]
	if !has {
		return internalErr(fmt.Errorf("homeapp: quiz: в ответе hub нет answers"))
	}
	index, err := pyLen(answersRaw)
	if err != nil {
		return internalErr(fmt.Errorf("homeapp: quiz: answers: %w", err))
	}
	quizRaw, has := data["quiz"]
	if !has {
		return internalErr(fmt.Errorf("homeapp: quiz: в ответе hub нет quiz"))
	}
	quizLen, err := pyLen(quizRaw)
	if err != nil {
		return internalErr(fmt.Errorf("homeapp: quiz: quiz: %w", err))
	}
	if !(0 <= index && index < quizLen && quizLen <= 4) {
		return fail(http.StatusBadGateway, "invalid study data")
	}
	items, ok := quizRaw.([]any)
	if !ok {
		return internalErr(fmt.Errorf("homeapp: quiz: quiz не список (%T)", quizRaw))
	}
	item, ok := items[index].(map[string]any)
	if !ok {
		return internalErr(fmt.Errorf("homeapp: quiz: вопрос не объект (%T)", items[index]))
	}
	turn, hasTurn := data["turn"]
	question, hasQuestion := item["question"]
	options, hasOptions := item["options"]
	if !hasTurn || !hasQuestion || !hasOptions {
		return internalErr(fmt.Errorf("homeapp: quiz: в ответе hub не хватает полей вопроса"))
	}
	jsonx.Write(w, http.StatusOK, "", map[string]any{
		"turn": turn, "index": index, "question": question, "options": options,
	})
	return nil
}

// answer — POST /studio/courses/{cid}/lessons/{idx}/answer (Answer(Strict)).
func (a *api) answer(w http.ResponseWriter, r *http.Request) *httpErr {
	cid, e := pathRange(r, "cid", 1, math.MaxInt64)
	if e != nil {
		return e
	}
	idx, e := pathRange(r, "idx", 0, 15)
	if e != nil {
		return e
	}
	obj, e := readBodyObject(r)
	if e != nil {
		return e
	}
	if !obj.only("turn", "index", "answer") {
		return invalidRequest()
	}
	turn, ok := obj.integer("turn")
	if !ok || turn < 0 {
		return invalidRequest()
	}
	index, ok := obj.integer("index")
	if !ok || index < 0 || index > 3 {
		return invalidRequest()
	}
	answer, ok := obj.integer("answer")
	if !ok || answer < 0 || answer > 3 {
		return invalidRequest()
	}
	payload := struct {
		Op     string `json:"op"`
		ID     int64  `json:"id"`
		Idx    int64  `json:"idx"`
		Turn   int64  `json:"turn"`
		Index  int64  `json:"index"`
		Answer int64  `json:"answer"`
	}{Op: "answer", ID: cid, Idx: idx, Turn: turn, Index: index, Answer: answer}
	data, e := a.hubRequest("/study", payload)
	if e != nil {
		return e
	}
	answersRaw, ok := data["answers"].([]any)
	if !ok || len(answersRaw) == 0 {
		return internalErr(fmt.Errorf("homeapp: answer: в ответе hub нет answers"))
	}
	last, ok := answersRaw[len(answersRaw)-1].(map[string]any)
	if !ok {
		return internalErr(fmt.Errorf("homeapp: answer: последний ответ не объект"))
	}
	okValue, hasOK := last["ok"]
	whyValue, hasWhy := last["why"]
	correctValue, hasCorrect := last["correct"]
	if !hasOK || !hasWhy || !hasCorrect {
		return internalErr(fmt.Errorf("homeapp: answer: в ответе hub не хватает полей"))
	}
	jsonx.Write(w, http.StatusOK, "", map[string]any{
		"cid": cid, "idx": idx,
		"ok": okValue, "why": whyValue, "correct": correctValue,
		"score": data["score"], "due": data["due"],
	})
	return nil
}
