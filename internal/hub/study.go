package hub

// study.go — viblearn: порт hub/study.py (ops handle, ingest пакетов курсов,
// синхронизация с приватным GitHub-репозиторием, демо-курс с текстами
// дословно). Воркеры generate/remind/sync-циклы — study_workers.go, Web Push —
// push.go. Все ошибки валидации (ValueError/TypeError/KeyError/IndexError в
// Python) — errBadRequest (HTTP 400).

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Faton6/home-lab/internal/jsonx"
)

const studyDateLayout = "2006-01-02"

// studySteps — интервалы повторения уроков (STEPS в hub/study.py).
var studySteps = []int{1, 3, 7, 14, 30}

// studyClockPattern — (?:[01]\d|2[0-3]):[0-5]\d из handle(): «ЧЧ:ММ»
// (\d в Python — любая десятичная цифра Unicode, поэтому \p{Nd}).
var studyClockPattern = regexp.MustCompile(`^(?:[01]\p{Nd}|2[0-3]):[0-5]\p{Nd}$`)

func (a *App) studyToday() string { return a.now().Format(studyDateLayout) }

// handleStudy — study.handle(req): POST /study (op import/demo/create/
// publicKey — без БД; catalog/clock/subscribe/unsubscribe/archive/retry/lab/
// read/answer — в одной транзакции BEGIN IMMEDIATE).
func (a *App) handleStudy(ctx context.Context, req map[string]any) (map[string]any, error) {
	opRaw, has := req["op"]
	if !has {
		return nil, errBadRequest // KeyError → 400
	}
	op, _ := opRaw.(string)
	switch op {
	case "import":
		bundleRaw, has := req["bundle"]
		if !has {
			return nil, errBadRequest
		}
		return a.ingestStudy(ctx, bundleRaw)
	case "demo":
		return a.studyDemo(ctx)
	case "create":
		return a.studyCreate(ctx, req)
	case "publicKey":
		key, err := a.pushPublicKey()
		if err != nil {
			return nil, err
		}
		return map[string]any{"key": key}, nil
	}
	var out map[string]any
	err := a.store.writeTx(ctx, func(conn *sql.Conn) error {
		var err error
		out, err = a.studyOp(ctx, conn, op, req)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// studyOp — операции handle() под открытой транзакцией БД.
func (a *App) studyOp(ctx context.Context, conn *sql.Conn, op string, req map[string]any) (map[string]any, error) {
	switch op {
	case "catalog":
		return a.studyListAll(ctx, conn)
	case "clock":
		value, has := req["value"]
		if !has {
			return nil, errBadRequest // KeyError
		}
		if pyTruthy(value) {
			text, ok := value.(string)
			if !ok || !studyClockPattern.MatchString(text) {
				return nil, errBadRequest // TypeError/ValueError re.fullmatch
			}
		}
		if err := putSetting(ctx, conn, "studyClock", value); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil
	case "subscribe", "unsubscribe":
		return a.studySubscription(ctx, conn, op, req)
	}
	cidRaw, has := req["id"]
	if !has {
		return nil, errBadRequest // KeyError
	}
	cid, err := pyIntValue(cidRaw)
	if err != nil {
		return nil, errBadRequest
	}
	var status sql.NullString
	var archived sql.NullInt64
	err = conn.QueryRowContext(ctx, "SELECT status,archived FROM courses WHERE id=?", cid).Scan(&status, &archived)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errBadRequest
	}
	if err != nil {
		return nil, err
	}
	isArchived := archived.Valid && archived.Int64 != 0
	switch op {
	case "archive":
		if _, err := conn.ExecContext(ctx, "UPDATE courses SET archived=1-archived WHERE id=?", cid); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil
	case "retry":
		if status.Valid && status.String == "failed" {
			if _, err := conn.ExecContext(ctx, "UPDATE courses SET status='queued',error='' WHERE id=?", cid); err != nil {
				return nil, err
			}
			return map[string]any{"ok": true}, nil
		}
	}
	idxRaw, has := req["idx"]
	if !has {
		return nil, errBadRequest // KeyError
	}
	idx, err := pyIntValue(idxRaw)
	if err != nil {
		return nil, errBadRequest
	}
	var contentRaw, answersRaw, dueRaw sql.NullString
	var round, level, passed sql.NullInt64
	err = conn.QueryRowContext(ctx,
		"SELECT content,answers,round,level,due,passed FROM lessons WHERE cid=? AND idx=?", cid, idx).
		Scan(&contentRaw, &answersRaw, &round, &level, &dueRaw, &passed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errBadRequest
	}
	if err != nil {
		return nil, err
	}
	if !contentRaw.Valid {
		return nil, errBadRequest // json.loads(None) → TypeError
	}
	contentValue, err := decodeJSON([]byte(contentRaw.String))
	if err != nil {
		return nil, errBadRequest
	}
	content, ok := contentValue.(map[string]any)
	if !ok {
		return nil, errBadRequest
	}
	quizRaw, has := content["quiz"]
	if !has {
		return nil, errBadRequest // KeyError content.pop("quiz")
	}
	quiz, ok := quizRaw.([]any)
	if !ok {
		return nil, errBadRequest
	}
	delete(content, "quiz")
	if !answersRaw.Valid {
		return nil, errBadRequest
	}
	answersValue, err := decodeJSON([]byte(answersRaw.String))
	if err != nil {
		return nil, errBadRequest
	}
	answers, ok := answersValue.([]any)
	if !ok {
		return nil, errBadRequest
	}
	labKey := "lab:" + strconv.FormatInt(cid, 10) + ":" + strconv.FormatInt(idx, 10)
	if op == "lab" && !isArchived {
		labRaw, has := content["lab"]
		if !has {
			return nil, errBadRequest // KeyError content["lab"]
		}
		picksRaw, has := req["picks"]
		if !has {
			return nil, errBadRequest
		}
		result, err := ckSimulate(labRaw, picksRaw)
		if err != nil {
			return nil, err
		}
		recordRaw, err := a.setting(ctx, conn, labKey, map[string]any{})
		if err != nil {
			return nil, err
		}
		record, ok := recordRaw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("hub: study: lab-запись не объект (%T)", recordRaw)
		}
		tries := int64(0)
		if existing, has := record["tries"]; has {
			tries, err = pyIntValue(existing)
			if err != nil {
				return nil, err
			}
		}
		var solved any = false
		if result["passed"] == true {
			solved = true
		} else if existing, has := record["solved"]; has && pyTruthy(existing) {
			solved = existing
		}
		record["picks"] = picksRaw
		record["tries"] = tries + 1
		record["solved"] = solved
		if err := putSetting(ctx, conn, labKey, record); err != nil {
			return nil, err
		}
		out := make(map[string]any, len(result)+len(record))
		for key, value := range result {
			out[key] = value
		}
		for key, value := range record {
			out[key] = value
		}
		return out, nil
	}
	if op == "read" {
		if _, has := content["lab"]; has {
			record, err := a.setting(ctx, conn, labKey, map[string]any{})
			if err != nil {
				return nil, err
			}
			content["record"] = record
		}
		public := make([]any, 0, len(quiz))
		for _, item := range quiz {
			question, ok := item.(map[string]any)
			if !ok {
				return nil, errBadRequest
			}
			questionText, has := question["question"]
			if !has {
				return nil, errBadRequest
			}
			options, has := question["options"]
			if !has {
				return nil, errBadRequest
			}
			public = append(public, map[string]any{"question": questionText, "options": options})
		}
		graded, err := studyGraded(quiz, answers)
		if err != nil {
			return nil, err
		}
		out := make(map[string]any, len(content)+3)
		for key, value := range content {
			out[key] = value
		}
		out["quiz"] = public
		out["answers"] = graded
		var turn any
		if round.Valid {
			turn = round.Int64
		}
		out["turn"] = turn
		return out, nil
	}
	const progressChanged = "Прогресс изменился. Откройте урок заново."
	if op != "answer" || isArchived {
		return map[string]any{"error": progressChanged}, nil
	}
	turnRaw, has := req["turn"]
	if !has {
		return nil, errBadRequest // KeyError
	}
	var roundValue any
	if round.Valid {
		roundValue = round.Int64
	}
	if !pyEqual(turnRaw, roundValue) {
		return map[string]any{"error": progressChanged}, nil
	}
	indexRaw, has := req["index"]
	if !has {
		return nil, errBadRequest
	}
	if !pyEqual(indexRaw, int64(len(answers))) {
		return map[string]any{"error": progressChanged}, nil
	}
	answerRaw, has := req["answer"]
	if !has {
		return nil, errBadRequest
	}
	answer, ok := strictInt(answerRaw)
	if !ok || answer < 0 || answer > 3 {
		return nil, errBadRequest // ValueError
	}
	answers = append(answers, answer)
	graded, err := studyGraded(quiz, answers)
	if err != nil {
		return nil, err
	}
	if len(answers) < len(quiz) {
		raw, err := jsonx.Marshal(answers)
		if err != nil {
			return nil, err
		}
		if _, err := conn.ExecContext(ctx, "UPDATE lessons SET answers=? WHERE cid=? AND idx=?", string(raw), cid, idx); err != nil {
			return nil, err
		}
		return map[string]any{"answers": graded}, nil
	}
	score := 0
	for _, item := range graded {
		if item.(map[string]any)["ok"] == true {
			score++
		}
	}
	passedNow := score >= 3
	levelVal := int64(0)
	if level.Valid {
		levelVal = level.Int64
	}
	dueText := ""
	if dueRaw.Valid {
		dueText = dueRaw.String
	}
	today := a.studyToday()
	if !passedNow {
		levelVal = 0
	} else if dueText == "" || dueText <= today {
		levelVal = min64(int64(len(studySteps)), levelVal+1)
	}
	due := today
	if levelVal > 0 && passedNow {
		now := a.now()
		base := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
		index := levelVal - 1
		if index >= int64(len(studySteps)) {
			index = int64(len(studySteps)) - 1 // IndexError в Python при битом level
		}
		due = base.AddDate(0, 0, studySteps[index]).Format(studyDateLayout)
	}
	if passedNow && dueText != "" && dueText > today {
		due = dueText
	}
	answersRawOut, err := jsonx.Marshal(answers)
	if err != nil {
		return nil, err
	}
	if _, err := conn.ExecContext(ctx, "INSERT INTO attempts VALUES(?,?,?,?,?,?)",
		cid, idx, today, int64(score), int64(len(quiz)), string(answersRawOut)); err != nil {
		return nil, err
	}
	passedInt := int64(0)
	if passedNow {
		passedInt = 1
	}
	if _, err := conn.ExecContext(ctx,
		"UPDATE lessons SET round=round+1,answers='[]',level=?,due=?,passed=max(passed,?) WHERE cid=? AND idx=?",
		levelVal, due, passedInt, cid, idx); err != nil {
		return nil, err
	}
	return map[string]any{"answers": graded, "score": score, "passed": passedNow, "due": due}, nil
}

func min64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

// studyGraded — graded(quiz, answers): разбор ответов с правильными
// вариантами и пояснениями (zip останавливается на коротком списке).
func studyGraded(quiz, answers []any) ([]any, error) {
	out := make([]any, 0, len(answers))
	for i := 0; i < len(quiz) && i < len(answers); i++ {
		question, ok := quiz[i].(map[string]any)
		if !ok {
			return nil, errBadRequest
		}
		answer, ok := strictInt(answers[i])
		if !ok {
			return nil, errBadRequest
		}
		optionsRaw, has := question["options"]
		if !has {
			return nil, errBadRequest
		}
		options, ok := optionsRaw.([]any)
		if !ok {
			return nil, errBadRequest
		}
		correctRaw, has := question["answer"]
		if !has {
			return nil, errBadRequest
		}
		correct, ok := strictInt(correctRaw)
		if !ok {
			return nil, errBadRequest
		}
		if answer < 0 || answer >= int64(len(options)) || correct < 0 || correct >= int64(len(options)) {
			return nil, errBadRequest // IndexError q["options"][a]
		}
		questionText, has := question["question"]
		if !has {
			return nil, errBadRequest
		}
		why, has := question["why"]
		if !has {
			return nil, errBadRequest
		}
		out = append(out, map[string]any{
			"question": questionText,
			"choice":   options[answer],
			"correct":  options[correct],
			"ok":       answer == correct,
			"why":      why,
		})
	}
	return out, nil
}

// studySubscription — ops subscribe/unsubscribe: проверка endpoint (https и
// whitelist push-сервисов без порта и пользователя), сохранение подписки
// (нужен PUSH_CONTACT), хранение последних 6 устройств.
func (a *App) studySubscription(ctx context.Context, conn *sql.Conn, op string, req map[string]any) (map[string]any, error) {
	subRaw, has := req["subscription"]
	if !has {
		return nil, errBadRequest
	}
	sub, ok := subRaw.(map[string]any)
	if !ok {
		return nil, errBadRequest
	}
	endpointRaw, has := sub["endpoint"]
	if !has {
		return nil, errBadRequest
	}
	endpoint, err := ckText(endpointRaw, 2500)
	if err != nil {
		return nil, err
	}
	if !studyPushEndpoint(endpoint) {
		return nil, errBadRequest
	}
	devicesRaw, err := a.setting(ctx, conn, "devices", []any{})
	if err != nil {
		return nil, err
	}
	devicesList, ok := devicesRaw.([]any)
	if !ok {
		return nil, errBadRequest
	}
	subs := make([]any, 0, len(devicesList)+1)
	for _, item := range devicesList {
		entry, ok := item.(map[string]any)
		if !ok {
			return nil, errBadRequest
		}
		existingRaw, has := entry["endpoint"]
		if !has {
			return nil, errBadRequest
		}
		if existing, ok := existingRaw.(string); ok && existing == endpoint {
			continue
		}
		subs = append(subs, item)
	}
	if op == "subscribe" {
		if a.env("PUSH_CONTACT") == "" {
			return nil, errBadRequest
		}
		keysRaw, has := sub["keys"]
		if !has {
			return nil, errBadRequest
		}
		keysMap, ok := keysRaw.(map[string]any)
		if !ok {
			return nil, errBadRequest
		}
		keys := make(map[string]any, 2)
		for _, name := range []string{"auth", "p256dh"} {
			valueRaw, has := keysMap[name]
			if !has {
				return nil, errBadRequest
			}
			value, err := ckText(valueRaw, 300)
			if err != nil {
				return nil, err
			}
			keys[name] = value
		}
		subs = append(subs, map[string]any{"endpoint": endpoint, "keys": keys})
	}
	if len(subs) > 6 {
		subs = subs[len(subs)-6:]
	}
	if err := putSetting(ctx, conn, "devices", subs); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

// studyPushEndpoint — проверка endpoint подписки как в handle(): схема
// https, hostname из белого списка (без учёта регистра), без порта и
// непустого username.
func studyPushEndpoint(endpoint string) bool {
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return false
	}
	if strings.ToLower(parsed.Scheme) != "https" || parsed.Opaque != "" {
		return false
	}
	switch strings.ToLower(parsed.Hostname()) {
	case "fcm.googleapis.com", "updates.push.services.mozilla.com", "web.push.apple.com", "push.services.mozilla.com":
	default:
		return false
	}
	if parsed.User != nil && parsed.User.Username() != "" {
		return false
	}
	if parsed.Port() != "" {
		return false
	}
	return true
}

// studyCreate — op create: курс в очередь генерации (дедупликация по
// request_id, лимит 10 курсов за сутки, без ключа DeepSeek — сообщение).
func (a *App) studyCreate(ctx context.Context, req map[string]any) (map[string]any, error) {
	titleRaw, has := req["title"]
	if !has {
		return nil, errBadRequest
	}
	title, err := ckText(titleRaw, 160)
	if err != nil {
		return nil, err
	}
	var briefRaw any = title
	if value, has := req["brief"]; has && pyTruthy(value) {
		briefRaw = value
	}
	brief, err := ckText(briefRaw, 16000)
	if err != nil {
		return nil, err
	}
	count := int64(6)
	if value, has := req["count"]; has {
		count, err = pyIntValue(value)
		if err != nil {
			return nil, errBadRequest
		}
	}
	if count < 2 || count > 16 {
		return nil, errBadRequest
	}
	requestRaw, has := req["request_id"]
	if !has {
		return nil, errBadRequest
	}
	requestID, err := ckText(requestRaw, 100)
	if err != nil {
		return nil, err
	}
	key := "course-" + requestID
	var out map[string]any
	err = a.store.writeTx(ctx, func(conn *sql.Conn) error {
		var prev int64
		err := conn.QueryRowContext(ctx, "SELECT id FROM courses WHERE request_id=?", key).Scan(&prev)
		if err == nil {
			out = map[string]any{"id": prev}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if a.env("DEEPSEEK_API_KEY") == "" {
			out = map[string]any{"error": "Добавьте ключ DeepSeek в настройках Студии."}
			return nil
		}
		var recent int64
		if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM courses WHERE created>?", a.nowSec()-86400).Scan(&recent); err != nil {
			return err
		}
		if recent >= 10 {
			out = map[string]any{"error": "Достигнут лимит в 10 курсов за сутки."}
			return nil
		}
		res, err := conn.ExecContext(ctx,
			"INSERT INTO courses(title,brief,total,request_id,created) VALUES(?,?,?,?,?)",
			title, brief, count, key, a.nowSec())
		if err != nil {
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		out = map[string]any{"id": id}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// studyListAll — list_all(c): каталог, история попыток (последние 20),
// часы, флаги Telegram/DeepSeek/Push, зона, дата, studyNotice, courseSync.
func (a *App) studyListAll(ctx context.Context, conn *sql.Conn) (map[string]any, error) {
	catalog, err := a.studyCatalog(ctx, conn)
	if err != nil {
		return nil, err
	}
	rows, err := conn.QueryContext(ctx, "SELECT day,score,total,cid,idx FROM attempts ORDER BY rowid DESC LIMIT 20")
	if err != nil {
		return nil, err
	}
	history := make([]any, 0, 20)
	for rows.Next() {
		var day sql.NullString
		var score, total, cid, idx sql.NullInt64
		if err := rows.Scan(&day, &score, &total, &cid, &idx); err != nil {
			rows.Close()
			return nil, err
		}
		history = append(history, map[string]any{
			"day":   nullString(day),
			"score": nullInt(score),
			"total": nullInt(total),
			"cid":   nullInt(cid),
			"idx":   nullInt(idx),
		})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	clock, err := a.setting(ctx, conn, "studyClock", "19:00")
	if err != nil {
		return nil, err
	}
	sent, err := a.setting(ctx, conn, "studyNotice", "")
	if err != nil {
		return nil, err
	}
	var syncValue any = ""
	if a.env("COURSE_REPO") != "" {
		syncValue, err = a.setting(ctx, conn, "courseSync", "")
		if err != nil {
			return nil, err
		}
	}
	bot, owner := a.Alerts()
	return map[string]any{
		"courses":  catalog,
		"history":  history,
		"clock":    clock,
		"telegram": bot != "" && owner != "",
		"key":      a.env("DEEPSEEK_API_KEY") != "",
		"push":     a.env("PUSH_CONTACT") != "",
		"zone":     a.envOr("TZ", "Europe/Istanbul"),
		"today":    a.studyToday(),
		"sent":     sent,
		"sync":     syncValue,
	}, nil
}

// studyCatalog — catalog(c): курсы с планом-уроками (ready/passed/due/
// attempts/review/answered/labDone) и счётчиками done/ready.
func (a *App) studyCatalog(ctx context.Context, conn *sql.Conn) ([]any, error) {
	today := a.studyToday()
	rows, err := conn.QueryContext(ctx, "SELECT id,title,total,status,error,archived,plan FROM courses ORDER BY id DESC")
	if err != nil {
		return nil, err
	}
	type courseRow struct {
		id                           int64
		title, status, errText, plan sql.NullString
		total, archived              sql.NullInt64
	}
	var courses []courseRow
	for rows.Next() {
		var c courseRow
		if err := rows.Scan(&c.id, &c.title, &c.total, &c.status, &c.errText, &c.archived, &c.plan); err != nil {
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
	result := make([]any, 0, len(courses))
	for _, c := range courses {
		if !c.plan.Valid {
			return nil, errBadRequest // json.loads(None) → TypeError
		}
		planValue, err := decodeJSON([]byte(c.plan.String))
		if err != nil {
			return nil, errBadRequest
		}
		planList, ok := planValue.([]any)
		if !ok {
			return nil, fmt.Errorf("hub: study: plan курса %d не список (%T)", c.id, planValue)
		}
		lessons := make([]any, 0, len(planList))
		entries := make([]map[string]any, len(planList))
		for i, item := range planList {
			source, ok := item.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("hub: study: урок плана %d не объект (%T)", i, item)
			}
			entry := make(map[string]any, len(source)+8)
			for key, value := range source {
				entry[key] = value
			}
			entry["idx"] = int64(i)
			entry["ready"] = false
			entry["passed"] = false
			entries[i] = entry
			lessons = append(lessons, entry)
		}
		type lessonRow struct {
			idx, passed, level, round sql.NullInt64
			due, answers              sql.NullString
		}
		lessonRows, err := conn.QueryContext(ctx, "SELECT idx,passed,due,level,round,answers FROM lessons WHERE cid=?", c.id)
		if err != nil {
			return nil, err
		}
		var saved []lessonRow
		for lessonRows.Next() {
			var row lessonRow
			if err := lessonRows.Scan(&row.idx, &row.passed, &row.due, &row.level, &row.round, &row.answers); err != nil {
				lessonRows.Close()
				return nil, err
			}
			saved = append(saved, row)
		}
		if err := lessonRows.Err(); err != nil {
			lessonRows.Close()
			return nil, err
		}
		lessonRows.Close()
		for _, row := range saved {
			if !row.idx.Valid || row.idx.Int64 < 0 || row.idx.Int64 >= int64(len(lessons)) {
				return nil, errBadRequest // IndexError plan[l.idx]
			}
			entry := entries[row.idx.Int64]
			labRaw, err := a.setting(ctx, conn, "lab:"+strconv.FormatInt(c.id, 10)+":"+strconv.FormatInt(row.idx.Int64, 10), map[string]any{})
			if err != nil {
				return nil, err
			}
			labRecord, ok := labRaw.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("hub: study: lab-запись не объект (%T)", labRaw)
			}
			labDone, has := labRecord["solved"]
			if !has {
				labDone = false
			}
			entry["ready"] = true
			entry["labDone"] = labDone
			entry["passed"] = row.passed.Valid && row.passed.Int64 != 0
			if row.due.Valid {
				entry["due"] = row.due.String
			} else {
				entry["due"] = nil
			}
			if row.round.Valid {
				entry["attempts"] = row.round.Int64
			} else {
				entry["attempts"] = nil
			}
			review := row.due.Valid && row.due.String != "" && row.due.String <= today
			entry["review"] = review
			if !row.answers.Valid {
				return nil, errBadRequest // json.loads(None) → TypeError
			}
			answersValue, err := decodeJSON([]byte(row.answers.String))
			if err != nil {
				return nil, errBadRequest
			}
			answered, err := pyLen(answersValue)
			if err != nil {
				return nil, errBadRequest
			}
			entry["answered"] = answered
		}
		done, ready := 0, 0
		for _, item := range lessons {
			entry := item.(map[string]any)
			if entry["passed"] == true {
				done++
			}
			if entry["ready"] == true {
				ready++
			}
		}
		result = append(result, map[string]any{
			"id":       c.id,
			"title":    nullString(c.title),
			"total":    nullInt(c.total),
			"status":   nullString(c.status),
			"error":    nullString(c.errText),
			"archived": nullInt(c.archived),
			"lessons":  lessons,
			"done":     done,
			"ready":    ready,
		})
	}
	return result, nil
}

// ingestStudy — study.ingest(payload) и POST /agent/study: bundle(), дедуп по
// sha256 (request_id "bundle-"+hex), новый курс ready, архивирование
// предыдущего курса того же slug и перенос прогресса/лабораторий по
// совпадающему content уроков.
func (a *App) ingestStudy(ctx context.Context, payload any) (map[string]any, error) {
	data, err := ckBundle(payload)
	if err != nil {
		return nil, err
	}
	slug := data["slug"].(string)
	digestRaw, err := jsonx.Marshal(data)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(digestRaw)
	key := "bundle-" + hex.EncodeToString(sum[:])
	var out map[string]any
	err = a.store.writeTx(ctx, func(conn *sql.Conn) error {
		var found int64
		err := conn.QueryRowContext(ctx, "SELECT id FROM courses WHERE request_id=?", key).Scan(&found)
		if err == nil {
			out = map[string]any{"id": found, "new": false}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		oldRaw, err := a.setting(ctx, conn, "source:"+slug, nil)
		if err != nil {
			return err
		}
		var oldID int64
		hasOld := false
		if oldRaw != nil {
			if id, err := pyIntValue(oldRaw); err == nil {
				oldID, hasOld = id, true
			}
		}
		var oldArg any
		if hasOld {
			oldArg = oldID
		}
		lessons := data["lessons"].([]any)
		plan := make([]any, 0, len(lessons))
		for _, lessonRaw := range lessons {
			lesson := lessonRaw.(map[string]any)
			terms, has := lesson["terms"]
			if !has {
				terms = []any{}
			}
			plan = append(plan, map[string]any{"title": lesson["title"], "goal": lesson["goal"], "terms": terms})
		}
		planRaw, err := jsonx.Marshal(plan)
		if err != nil {
			return err
		}
		res, err := conn.ExecContext(ctx,
			"INSERT INTO courses(title,brief,total,plan,status,request_id,created) VALUES(?,?,?,?,?,?,?)",
			data["title"], "", int64(len(plan)), string(planRaw), "ready", key, a.nowSec())
		if err != nil {
			return err
		}
		cid, err := res.LastInsertId()
		if err != nil {
			return err
		}
		if hasOld {
			if _, err := conn.ExecContext(ctx, "UPDATE courses SET archived=1 WHERE id=?", oldID); err != nil {
				return err
			}
		}
		for idx, lessonRaw := range lessons {
			validated, err := ckValidate(lessonRaw)
			if err != nil {
				return err
			}
			contentRaw, err := jsonx.Marshal(validated)
			if err != nil {
				return err
			}
			content := string(contentRaw)
			var prevIdx, prevRound, prevLevel, prevPassed sql.NullInt64
			var prevAnswers, prevDue sql.NullString
			err = conn.QueryRowContext(ctx,
				"SELECT idx,answers,round,level,due,passed FROM lessons WHERE cid=? AND content=?", oldArg, content).
				Scan(&prevIdx, &prevAnswers, &prevRound, &prevLevel, &prevDue, &prevPassed)
			switch {
			case err == nil:
				savedRaw, err := a.setting(ctx, conn, "lab:"+strconv.FormatInt(oldID, 10)+":"+strconv.FormatInt(prevIdx.Int64, 10), nil)
				if err != nil {
					return err
				}
				if pyTruthy(savedRaw) {
					if err := putSetting(ctx, conn, "lab:"+strconv.FormatInt(cid, 10)+":"+strconv.FormatInt(int64(idx), 10), savedRaw); err != nil {
						return err
					}
				}
				if _, err := conn.ExecContext(ctx, "INSERT INTO lessons VALUES(?,?,?,?,?,?,?,?)",
					cid, int64(idx), content, prevAnswers, prevRound, prevLevel, prevDue, prevPassed); err != nil {
					return err
				}
			case errors.Is(err, sql.ErrNoRows):
				if _, err := conn.ExecContext(ctx, "INSERT INTO lessons(cid,idx,content) VALUES(?,?,?)", cid, int64(idx), content); err != nil {
					return err
				}
			default:
				return err
			}
		}
		if err := putSetting(ctx, conn, "source:"+slug, cid); err != nil {
			return err
		}
		out = map[string]any{"id": cid, "new": true}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// decodeBase64 — base64.b64decode(validate=False): неалфавитные символы
// (переводы строк GitHub) отбрасываются.
func decodeBase64(s string) ([]byte, error) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '+' || c == '/' || c == '=' {
			b.WriteByte(c)
		}
	}
	return base64.StdEncoding.DecodeString(b.String())
}

const studySyncDenied = "Проверьте доступ к приватному репозиторию и папку courses"

// studySync — study.sync(): синхронизация курсов из приватного репозитория
// COURSE_REPO через GitHub API; результат (или причину отказа) пишет в
// настройку courseSync с отметкой времени.
func (a *App) studySync(ctx context.Context) error {
	name := a.env("COURSE_REPO")
	if name == "" {
		return nil
	}
	status := a.studySyncRun(ctx, name)
	return a.store.writeTx(ctx, func(conn *sql.Conn) error {
		return putSetting(ctx, conn, "courseSync", status+" · "+a.now().Format("02.01 15:04"))
	})
}

func (a *App) studySyncRun(ctx context.Context, name string) string {
	base, err := a.ckRepository(name)
	if err != nil {
		return studySyncDenied
	}
	token := a.env("COURSE_READ_TOKEN")
	client := a.client(30*time.Second, false)
	get := func(suffix string) (any, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+suffix, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/vnd.github+json")
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		return decodeJSON(raw)
	}
	repoInfo, err := get("")
	if err != nil {
		return studySyncDenied
	}
	privateRaw, err := jsonIndex(repoInfo, "private")
	if err != nil {
		return studySyncDenied
	}
	if flag, ok := privateRaw.(bool); !ok || !flag {
		return studySyncDenied // private is not True
	}
	itemsRaw, err := get("/contents/courses")
	if err != nil {
		return studySyncDenied
	}
	items, ok := itemsRaw.([]any)
	if !ok {
		return studySyncDenied
	}
	errorsCount := 0
	for _, itemRaw := range items {
		item, ok := itemRaw.(map[string]any)
		if !ok {
			return studySyncDenied // AttributeError вне try в Python
		}
		typeRaw, has := item["type"]
		if !has || typeRaw != "file" {
			continue
		}
		nameRaw, has := item["name"]
		if !has {
			return studySyncDenied // KeyError вне try в Python
		}
		itemName, ok := nameRaw.(string)
		if !ok {
			return studySyncDenied
		}
		if !ckCourseJSONRegex.MatchString(itemName) {
			continue
		}
		if err := a.studySyncItem(ctx, name, item, itemName, get); err != nil {
			errorsCount++
		}
	}
	if errorsCount > 0 {
		return "Не удалось импортировать файлов: " + strconv.Itoa(errorsCount)
	}
	return "Синхронизировано"
}

// studySyncItem — импорт одного файла курса из репозитория (ошибки
// считаются в errors и не прерывают остальные файлы).
func (a *App) studySyncItem(ctx context.Context, repo string, item map[string]any, itemName string, get func(string) (any, error)) error {
	key := "blob:" + repo + "/" + itemName
	var stored any
	hasStored := false
	err := a.store.readTx(ctx, func(conn *sql.Conn) error {
		value, err := a.setting(ctx, conn, key, nil)
		if err != nil {
			return err
		}
		if value != nil {
			stored = value
			hasStored = true
		}
		return nil
	})
	if err != nil {
		return err
	}
	shaRaw, has := item["sha"]
	if !has {
		return errBadRequest
	}
	sha, ok := shaRaw.(string)
	if !ok {
		return errBadRequest
	}
	if hasStored && pyEqual(stored, sha) {
		return nil // blob уже импортирован
	}
	sizeRaw, has := item["size"]
	if !has {
		return errBadRequest
	}
	size, err := pyIntValue(sizeRaw)
	if err != nil {
		return errBadRequest
	}
	if size > 950000 || !ckSHAPattern.MatchString(sha) {
		return errBadRequest
	}
	blobRaw, err := get("/git/blobs/" + sha)
	if err != nil {
		return err
	}
	contentRaw, err := jsonIndex(blobRaw, "content")
	if err != nil {
		return err
	}
	contentText, err := jsonStr(contentRaw)
	if err != nil {
		return err
	}
	blobBytes, err := decodeBase64(contentText)
	if err != nil {
		return err
	}
	data, err := decodeJSON(blobBytes)
	if err != nil {
		return err
	}
	slugRaw, err := jsonIndex(data, "slug")
	if err != nil {
		return err
	}
	slug, err := jsonStr(slugRaw)
	if err != nil {
		return err
	}
	if slug+".json" != itemName {
		return errBadRequest
	}
	result, err := a.ingestStudy(ctx, data)
	if err != nil {
		return err
	}
	if err := a.store.writeTx(ctx, func(conn *sql.Conn) error {
		return putSetting(ctx, conn, key, sha)
	}); err != nil {
		return err
	}
	if result["new"] == true {
		titleRaw, err := jsonIndex(data, "title")
		if err != nil {
			return err
		}
		title, err := jsonStr(titleRaw)
		if err != nil {
			return err
		}
		if a.notifyFn != nil {
			a.notifyFn(ctx, "Готов новый курс · "+title)
		}
	}
	return nil
}

// --- демо-курс (study.demo()) ---

type studyDemoQuiz struct {
	Question string
	Options  []string
	Answer   int64
	Why      string
}

type studyDemoSample struct {
	Title    string
	Goal     string
	Theory   string
	Example  string
	Practice string
	Solution string
	Quiz     []studyDemoQuiz
}

type studyDemoExtra struct {
	Walk     [][]string
	Terms    [][]string
	Readings [][]string
}

// studyDemoSamples — тексты демо-курса из hub/study.py::demo() дословно.
var studyDemoSamples = []studyDemoSample{
	{
		Title:    "Как читать метрики детектора",
		Goal:     "Отличать полноту от точности положительных прогнозов.",
		Theory:   "Представьте фильтр, который отправляет подозрительные события аналитику. Полнота (recall) показывает, какую долю всех реальных инцидентов нашли. В знаменателе все подтверждённые инциденты, включая пропущенные.\n\nТочность положительных прогнозов (precision) показывает, какая доля предупреждений подтвердилась. В знаменателе все предупреждения. Чем она ниже, тем больше времени команда тратит на ложные тревоги.",
		Example:  "За неделю было 20 инцидентов. Фильтр нашёл 15 и поднял ещё 45 ложных тревог. Полнота 15/20 = 75%. Из 60 предупреждений подтвердились 15, поэтому precision = 25%.",
		Practice: "Из 40 инцидентов нашли 32. В очереди 80 предупреждений. Каковы обе метрики?",
		Solution: "Полнота 32/40 = 80%. Precision 32/80 = 40%. Оставшиеся 48 предупреждений ложные.",
		Quiz: []studyDemoQuiz{
			{Question: "Что стоит в знаменателе recall?", Options: []string{"Все события", "Все инциденты", "Все предупреждения", "Только пропуски"}, Answer: 1, Why: "Полнота считает найденные инциденты среди всех реальных."},
			{Question: "Из 50 предупреждений подтвердились 10. Чему равен precision?", Options: []string{"20%", "50%", "10%", "80%"}, Answer: 0, Why: "10 / 50 = 0,2."},
			{Question: "Найдено 9 из 12 инцидентов. Какова полнота?", Options: []string{"25%", "90%", "75%", "100%"}, Answer: 2, Why: "9 / 12 = 0,75."},
			{Question: "Число верных тревог и число инцидентов прежние. Ложных тревог стало больше. Что снизилось?", Options: []string{"Полнота", "Число пропусков", "Число предупреждений", "Precision"}, Answer: 3, Why: "Знаменатель precision вырос, числитель остался прежним."},
		},
	},
	{
		Title:    "Выбор порога при ограниченной очереди",
		Goal:     "Обосновать выбор режима работы на собеседовании.",
		Theory:   "Модель может присваивать каждому событию оценку риска. Аналитик получает только события с оценкой не ниже порога. Если на неизменной выборке снизить порог, к очереди добавятся события. Полнота не уменьшится, но нагрузка может вырасти.\n\nНа интервью уточните две вещи. Сколько предупреждений команда может проверить за день? Какова цена пропуска? Сравнивайте режимы на одной и той же выборке, отдельно от данных для настройки порога.",
		Example:  "При пороге 0,8 команда получает 40 предупреждений и находит 12 инцидентов. При 0,6 получает 90 и находит 16. Дополнительные 50 проверок дают четыре новых находки. При лимите 60 проверок второй режим превышает бюджет.",
		Practice: "Можно проверить 100 событий в день. Режим А даёт 95 тревог и 20 находок. Б даёт 130 тревог и 24 находки. Что предложите?",
		Solution: "А укладывается в бюджет. Для Б нужно оценить результаты среди первых 100 тревог по приоритету. Нельзя считать все 24 находки доступными команде.",
		Quiz: []studyDemoQuiz{
			{Question: "Риск 0,72, порог 0,70. Событие попадёт в очередь?", Options: []string{"Нет", "Да", "Только ночью", "Нужна метка класса"}, Answer: 1, Why: "Оценка не ниже порога."},
			{Question: "Что произойдёт при снижении порога на тех же оценках?", Options: []string{"Очередь не уменьшится", "Нагрузка всегда упадёт", "Полнота упадёт", "Precision станет 100%"}, Answer: 0, Why: "Все ранее прошедшие события останутся в очереди."},
			{Question: "Очередь выросла с 40 до 90, находки с 12 до 16. Сколько дополнительных проверок на одну новую находку?", Options: []string{"4", "50", "12,5", "5,625"}, Answer: 2, Why: "Разделите прирост нагрузки 50 на прирост находок 4."},
			{Question: "Как проверить выбранный порог?", Options: []string{"На самых лёгких примерах", "Только по числу тревог", "На данных настройки", "На независимой выборке"}, Answer: 3, Why: "Независимая выборка помогает увидеть, переносится ли решение на новые данные."},
		},
	},
}

// studyDemoExtras — walk/terms/readings для демо-уроков (extras из study.py::demo()).
var studyDemoExtras = []studyDemoExtra{
	{
		Walk: [][]string{
			{"Определите знаменатель", "Recall считают среди всех подтверждённых инцидентов, precision — среди всех предупреждений.", "Сначала выпишите оба множества: 20 инцидентов и 60 предупреждений — разные базы.", "Если делить оба показателя на 20 инцидентов, precision завышается до 75%, а ложные тревоги исчезают из расчёта."},
			{"Посчитайте полноту", "Найдено 15 из 20 инцидентов: recall = 15 / 20 = 75%.", "Проверьте, что пропущенные 5 инцидентов входят в знаменатель.", "Если делить на 60 предупреждений, выйдет 25% и полнота будет недооценена."},
			{"Посчитайте precision", "Подтвердились 15 из 60 предупреждений: precision = 25%.", "Проверьте, что 45 ложных тревог входят в знаменатель.", "Если делить на 20 инцидентов, выйдет 75% — команда переоценит качество фильтра."},
			{"Сверьте режимы на одной выборке", "Меняйте порог при фиксированных данных и отдельно проверяйте результат на независимой выборке.", "Сравнение на данных настройки порога завышает ожидаемый эффект.", "Если переносить выводы с настройки на боевые данные, прирост полноты может оказаться случайным."},
		},
		Terms: [][]string{
			{"Recall", "Полнота (recall)", "Доля найденных инцидентов среди всех реальных: 15 из 20 = 75%."},
			{"Precision", "Точность положительных прогнозов", "Доля подтвердившихся предупреждений: 15 из 60 = 25%."},
			{"False positive", "Ложная тревога", "Предупреждение без подтверждённого инцидента: 45 из 60 в примере."},
			{"Threshold", "Порог риска", "Оценка, ниже которой событие не попадает в очередь аналитика."},
		},
		Readings: [][]string{
			{"Google", "Classification: Precision and Recall", "ML Crash Course", "Как формально определяются метрики и почему важен знаменатель.", "https://developers.google.com/machine-learning/crash-course/classification/precision-and-recall"},
			{"scikit-learn", "Precision-Recall", "User Guide", "Связь метрик, кривая precision-recall и выбор порога.", "https://scikit-learn.org/stable/modules/model_evaluation.html#precision-recall-f-measure-metrics"},
		},
	},
	{
		Walk: [][]string{
			{"Зафиксируйте бюджет проверок", "Команда может проверить 100 событий в день — это ограничение очереди.", "Порог выбирают под бюджет проверок, а не наоборот.", "Если игнорировать бюджет, находки «на бумаге» некому будет проверить."},
			{"Сравните режимы на одних данных", "Порог 0,8: 40 предупреждений и 12 инцидентов; порог 0,6: 90 и 16.", "Прирост: +50 проверок ради +4 находок.", "Если сравнивать на разных выборках, прирост может оказаться эффектом данных."},
			{"Оцените предельную полезность", "При лимите 60 проверок режим Б (90 тревог) отдаст только первые 60 по приоритету.", "Нельзя считать все 24 находки доступными команде.", "Если считать все 24, режим Б выглядит выгоднее, хотя часть находок вне бюджета."},
			{"Проверьте на независимой выборке", "Порог, выбранный на настройке, проверяют на новых данных.", "Отдельная выборка показывает, переносится ли решение на новые данные.", "Проверка на данных настройки даёт оптимистичную оценку."},
		},
		Terms: [][]string{
			{"Очередь", "Ограниченная очередь аналитика", "Множество предупреждений, которые команда реально может проверить."},
			{"Бюджет проверок", "Дневной лимит проверок", "В примере — 100 событий в день для режима А."},
			{"Threshold", "Порог риска", "Снижение порога расширяет очередь, но не уменьшает полноту."},
			{"Holdout", "Независимая выборка", "Данные, не участвовавшие в настройке порога."},
		},
		Readings: [][]string{
			{"scikit-learn", "Tuning the decision threshold for class prediction", "User Guide", "Практические рекомендации по выбору порога и оценке на независимых данных.", "https://scikit-learn.org/stable/modules/classification_threshold.html"},
			{"Google", "Classification: ROC and AUC", "ML Crash Course", "Как сравнивать пороги и режимы по кривой ROC.", "https://developers.google.com/machine-learning/crash-course/classification/roc-and-auc"},
		},
	},
}

// studyDemoData — data для validate() из сэмпла и extras[idx].
func studyDemoData(idx int) map[string]any {
	sample := studyDemoSamples[idx]
	extra := studyDemoExtras[idx]
	quiz := make([]any, 0, len(sample.Quiz))
	for _, q := range sample.Quiz {
		options := make([]any, 0, len(q.Options))
		for _, option := range q.Options {
			options = append(options, option)
		}
		quiz = append(quiz, map[string]any{"question": q.Question, "options": options, "answer": q.Answer, "why": q.Why})
	}
	rows := func(source [][]string) []any {
		out := make([]any, 0, len(source))
		for _, row := range source {
			cells := make([]any, 0, len(row))
			for _, cell := range row {
				cells = append(cells, cell)
			}
			out = append(out, cells)
		}
		return out
	}
	return map[string]any{
		"theory":   sample.Theory,
		"example":  sample.Example,
		"practice": sample.Practice,
		"solution": sample.Solution,
		"quiz":     quiz,
		"walk":     rows(extra.Walk),
		"terms":    rows(extra.Terms),
		"readings": rows(extra.Readings),
	}
}

// studyDemo — study.demo(): курс «Собеседование · Оценка детектора» из двух
// демо-уроков (request_id='demo'); при существующем свежем демо — снимает
// архив, при устаревшем (без terms) — пересоздаёт.
func (a *App) studyDemo(ctx context.Context) (map[string]any, error) {
	var cid int64
	err := a.store.writeTx(ctx, func(conn *sql.Conn) error {
		var existing int64
		err := conn.QueryRowContext(ctx, "SELECT id FROM courses WHERE request_id='demo'").Scan(&existing)
		found := err == nil
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if found {
			cid = existing
			var fresh int64
			if err := conn.QueryRowContext(ctx,
				"SELECT count(*) FROM lessons WHERE cid=? AND content LIKE ?", cid, `%"terms"%`).Scan(&fresh); err != nil {
				return err
			}
			if fresh == int64(len(studyDemoSamples)) {
				if _, err := conn.ExecContext(ctx, "UPDATE courses SET archived=0 WHERE id=?", cid); err != nil {
					return err
				}
				return nil
			}
			for _, query := range []string{"DELETE FROM attempts WHERE cid=?", "DELETE FROM lessons WHERE cid=?", "DELETE FROM courses WHERE id=?"} {
				if _, err := conn.ExecContext(ctx, query, cid); err != nil {
					return err
				}
			}
		}
		plan := make([]any, 0, len(studyDemoSamples))
		for _, sample := range studyDemoSamples {
			plan = append(plan, map[string]any{"title": sample.Title, "goal": sample.Goal})
		}
		planRaw, err := jsonx.Marshal(plan)
		if err != nil {
			return err
		}
		res, err := conn.ExecContext(ctx,
			"INSERT INTO courses(title,brief,total,plan,status,request_id,created) VALUES(?,?,?,?,?,?,?)",
			"Собеседование · Оценка детектора", "", int64(len(studyDemoSamples)), string(planRaw), "ready", "demo", 0)
		if err != nil {
			return err
		}
		newID, err := res.LastInsertId()
		if err != nil {
			return err
		}
		cid = newID
		for idx := range studyDemoSamples {
			validated, err := ckValidate(studyDemoData(idx))
			if err != nil {
				return err
			}
			contentRaw, err := jsonx.Marshal(validated)
			if err != nil {
				return err
			}
			if _, err := conn.ExecContext(ctx, "INSERT INTO lessons(cid,idx,content) VALUES(?,?,?)", cid, int64(idx), string(contentRaw)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": cid}, nil
}
