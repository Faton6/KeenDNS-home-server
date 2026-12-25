package hub

// Порт hub/test_study.py (16 сценариев) + новые проверки Task 10:
// напоминание до/после studyClock и без повтора в тот же день, интервалы
// повторения STEPS (1,3,7,14,30), публичный ключ Web Push из фикстуры
// Python, доставка Web Push (TTL 3600, 404/410 → удаление подписки) и
// HTTP-маршруты /study и /agent/study.

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Faton6/home-lab/internal/jsonx"
)

// studyEnv — окружение setUp из test_study.py.
func studyEnv(extra map[string]string) map[string]string {
	env := map[string]string{
		"DEEPSEEK_API_KEY": "testing",
		"COURSE_REPO":      "",
		"TG_BOT":           "",
		"TG_OWNER":         "",
		"HUB_PASSWORD":     testPassword,
	}
	for key, value := range extra {
		env[key] = value
	}
	return env
}

type studyFixture struct {
	*serverFixture
	cid  int64
	data map[string]any // content урока 0 демо-курса (декодированный JSON)
}

func newStudyFixture(t *testing.T, extra map[string]string, opts ...func(*Config)) *studyFixture {
	t.Helper()
	f := &studyFixture{serverFixture: newServerFixture(t, studyEnv(extra), opts...)}
	demo := callStudy(t, f.app, map[string]any{"op": "demo"})
	f.cid = numInt(t, demo["id"])
	f.data = lessonContent(t, f.app, f.cid, 0)
	return f
}

func studyCtx() context.Context { return context.Background() }

// callStudy вызывает handleStudy и возвращает ответ как после HTTP-сериализации
// (числа — json.Number, как у dict из JSON в Python-тестах).
func callStudy(t *testing.T, app *App, req map[string]any) map[string]any {
	t.Helper()
	result, err := app.handleStudy(studyCtx(), req)
	if err != nil {
		t.Fatalf("handleStudy(%v): %v", req["op"], err)
	}
	return roundTripMap(t, result)
}

func studyErr(t *testing.T, app *App, req map[string]any) error {
	t.Helper()
	result, err := app.handleStudy(studyCtx(), req)
	if err == nil {
		t.Fatalf("handleStudy(%v): ожидалась ошибка, получено %v", req["op"], result)
	}
	return err
}

func roundTripAny(v any) any {
	raw, err := jsonx.Marshal(v)
	if err != nil {
		panic(err)
	}
	decoded, err := decodeJSON(raw)
	if err != nil {
		panic(err)
	}
	return decoded
}

func roundTripMap(t *testing.T, v any) map[string]any {
	t.Helper()
	decoded := roundTripAny(v)
	object, ok := decoded.(map[string]any)
	if !ok {
		t.Fatalf("ответ не объект: %T", decoded)
	}
	return object
}

func jsonEqual(got, want any) bool {
	return reflect.DeepEqual(roundTripAny(got), roundTripAny(want))
}

func lessonContent(t *testing.T, app *App, cid, idx int64) map[string]any {
	t.Helper()
	var raw sql.NullString
	err := app.store.readTx(studyCtx(), func(conn *sql.Conn) error {
		return conn.QueryRowContext(studyCtx(), "select content from lessons where cid=? and idx=?", cid, idx).Scan(&raw)
	})
	if err != nil {
		t.Fatalf("select content: %v", err)
	}
	if !raw.Valid {
		t.Fatalf("content IS NULL (cid=%d idx=%d)", cid, idx)
	}
	value, err := decodeJSON([]byte(raw.String))
	if err != nil {
		t.Fatalf("content не JSON: %v", err)
	}
	object, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("content не объект: %T", value)
	}
	return object
}

var studyMissingSetting = new(int)

func studySetting(t *testing.T, app *App, name string) (any, bool) {
	t.Helper()
	var value any
	err := app.store.readTx(studyCtx(), func(conn *sql.Conn) error {
		v, err := app.setting(studyCtx(), conn, name, studyMissingSetting)
		value = v
		return err
	})
	if err != nil {
		t.Fatalf("setting %s: %v", name, err)
	}
	if value == any(studyMissingSetting) {
		return nil, false
	}
	return value, true
}

func studyPutSetting(t *testing.T, app *App, name string, value any) {
	t.Helper()
	err := app.store.writeTx(studyCtx(), func(conn *sql.Conn) error {
		return putSetting(studyCtx(), conn, name, value)
	})
	if err != nil {
		t.Fatalf("putSetting %s: %v", name, err)
	}
}

// studyCounts — summary(c) через существующий studySummary (T9).
func studyCounts(t *testing.T, app *App) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	err := app.store.readTx(studyCtx(), func(conn *sql.Conn) error {
		summary, err := app.studySummary(studyCtx(), conn)
		if err != nil {
			return err
		}
		for _, key := range summary.keys {
			value, ok := summary.values[key].(int)
			if !ok {
				return errors.New("studySummary: " + key + " не int")
			}
			out[key] = int64(value)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("studySummary: %v", err)
	}
	return out
}

func (f *studyFixture) packet() map[string]any {
	lessons := make([]any, 0, 2)
	for _, title := range []string{"One", "Two"} {
		lesson := make(map[string]any, len(f.data)+2)
		for key, value := range f.data {
			lesson[key] = value
		}
		lesson["title"] = title
		lesson["goal"] = "Measure"
		lessons = append(lessons, lesson)
	}
	return map[string]any{"slug": "test", "title": "Test", "version": 1, "lessons": lessons}
}

func (f *studyFixture) today() string { return f.app.now().Format("2006-01-02") }

func (f *studyFixture) quizAnswer(t *testing.T, question int) int64 {
	t.Helper()
	quiz, ok := f.data["quiz"].([]any)
	if !ok || question >= len(quiz) {
		t.Fatalf("quiz демо-данных: %T len %d", f.data["quiz"], len(quiz))
	}
	item, ok := quiz[question].(map[string]any)
	if !ok {
		t.Fatalf("quiz[%d] не объект: %T", question, quiz[question])
	}
	return numInt(t, item["answer"])
}

func (f *studyFixture) answerAt(t *testing.T, idx, question int, correct bool, turn int) map[string]any {
	t.Helper()
	answer := f.quizAnswer(t, question)
	if !correct {
		answer = (answer + 1) % 4
	}
	return callStudy(t, f.app, map[string]any{
		"id": f.cid, "idx": idx, "op": "answer", "turn": turn, "index": question, "answer": answer,
	})
}

func (f *studyFixture) answer(t *testing.T, question int, correct bool, turn int) map[string]any {
	t.Helper()
	return f.answerAt(t, 0, question, correct, turn)
}

// complete проходит урок целиком (turn берётся из read, как у телефона).
func (f *studyFixture) complete(t *testing.T, idx int, correct bool) map[string]any {
	t.Helper()
	read := callStudy(t, f.app, map[string]any{"id": f.cid, "idx": idx, "op": "read"})
	turn := int(numInt(t, read["turn"]))
	var result map[string]any
	for i := 0; i < 4; i++ {
		result = f.answerAt(t, idx, i, correct, turn)
	}
	return result
}

func (f *studyFixture) setDate(t *testing.T, day string) {
	t.Helper()
	parsed, err := time.Parse("2006-01-02", day)
	if err != nil {
		t.Fatalf("дата %q: %v", day, err)
	}
	*f.now = parsed.Add(12 * time.Hour) // 12:00 UTC == 15:00 Europe/Istanbul
}

type pushFixtureFile struct {
	PEM       string `json:"pem"`
	PublicKey string `json:"public_key"`
}

func loadPushFixture(t *testing.T) pushFixtureFile {
	t.Helper()
	raw, err := os.ReadFile("testdata/push_fixture.json")
	if err != nil {
		t.Fatalf("testdata/push_fixture.json: %v", err)
	}
	var fixture pushFixtureFile
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("push_fixture.json: %v", err)
	}
	if fixture.PEM == "" || fixture.PublicKey == "" {
		t.Fatalf("push_fixture.json неполный: %+v", fixture)
	}
	return fixture
}

func installPushPEM(t *testing.T, dir string, fixture pushFixtureFile) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "push.pem"), []byte(fixture.PEM), 0o600); err != nil {
		t.Fatalf("запись push.pem: %v", err)
	}
}

// --- порт hub/test_study.py ---

func TestPhoneResume(t *testing.T) {
	f := newStudyFixture(t, nil)
	f.answer(t, 0, true, 0)
	if err := f.app.init(studyCtx()); err != nil { // «перезапуск»: jobs.init()
		t.Fatalf("init: %v", err)
	}
	d := callStudy(t, f.app, map[string]any{"id": f.cid, "idx": 0, "op": "read"})
	answers, ok := d["answers"].([]any)
	if !ok || len(answers) != 1 {
		t.Fatalf("read: answers = %v, ожидался 1 ответ", d["answers"])
	}
	quiz, ok := d["quiz"].([]any)
	if !ok || len(quiz) != 4 {
		t.Fatalf("read: quiz = %v, ожидались 4 вопроса", d["quiz"])
	}
	public, ok := quiz[1].(map[string]any)
	if !ok {
		t.Fatalf("quiz[1] не объект: %T", quiz[1])
	}
	if _, has := public["answer"]; has {
		t.Errorf("quiz[1] содержит answer: %v", public)
	}
	if _, has := public["why"]; has {
		t.Errorf("quiz[1] содержит why: %v", public)
	}
	res := f.answer(t, 0, true, 0)
	if got, _ := res["error"].(string); got != "Прогресс изменился. Откройте урок заново." {
		t.Errorf("повторный answer: error = %v, ожидалось сообщение о смене прогресса", res["error"])
	}
}

func TestPassRetake(t *testing.T) {
	f := newStudyFixture(t, nil)
	var r map[string]any
	for i := 0; i < 4; i++ {
		r = f.answer(t, i, true, 0)
	}
	if r["passed"] != true {
		t.Fatalf("passed = %v, ожидалось true", r["passed"])
	}
	due, _ := r["due"].(string)
	if due <= f.today() {
		t.Errorf("due = %q, ожидалось больше %q", due, f.today())
	}
	var res map[string]any
	for i := 0; i < 4; i++ {
		res = f.answer(t, i, true, 1)
	}
	if got, _ := res["due"].(string); got != due {
		t.Errorf("due повторного прохождения = %q, ожидалось %q", got, due)
	}
	history, ok := callStudy(t, f.app, map[string]any{"op": "catalog"})["history"].([]any)
	if !ok || len(history) != 2 {
		t.Fatalf("history = %v, ожидалось 2 попытки", history)
	}
}

func TestRepeatWrong(t *testing.T) {
	f := newStudyFixture(t, nil)
	var r map[string]any
	for i := 0; i < 4; i++ {
		r = f.answer(t, i, false, 0)
	}
	if r["passed"] != false {
		t.Fatalf("passed = %v, ожидалось false", r["passed"])
	}
	if got, _ := r["due"].(string); got != f.today() {
		t.Errorf("due = %q, ожидалось сегодня %q", got, f.today())
	}
	answers, ok := r["answers"].([]any)
	if !ok || len(answers) != 4 {
		t.Fatalf("answers = %v", r["answers"])
	}
	first, _ := answers[0].(map[string]any)
	if why, _ := first["why"].(string); why == "" {
		t.Errorf("answers[0][why] пусто или отсутствует: %v", first)
	}
	if first["ok"] != false {
		t.Errorf("answers[0][ok] = %v, ожидалось false", first["ok"])
	}
}

func TestReminder(t *testing.T) {
	f := newStudyFixture(t, nil)
	f.env["TG_OWNER"] = "1"
	f.env["TG_BOT"] = "mock"
	var sent []string
	f.app.notifyFn = func(_ context.Context, text string) { sent = append(sent, text) }
	callStudy(t, f.app, map[string]any{"op": "clock", "value": "00:00"})
	f.app.studyRemindOnce(studyCtx())
	f.app.studyRemindOnce(studyCtx())
	if len(sent) != 1 {
		t.Fatalf("уведомлений %d, ожидалось 1", len(sent))
	}
	want := "Время для занятия. Повторить уроков — 0, новых — 2."
	if sent[0] != want {
		t.Errorf("текст = %q, ожидалось %q", sent[0], want)
	}
	notice, ok := studySetting(t, f.app, "studyNotice")
	if !ok || notice != f.today() {
		t.Errorf("studyNotice = %v, ожидалось %q", notice, f.today())
	}
}

func TestArchive(t *testing.T) {
	f := newStudyFixture(t, nil)
	callStudy(t, f.app, map[string]any{"op": "archive", "id": f.cid})
	if counts := studyCounts(t, f.app); counts["new"] != 0 || counts["active"] != 0 {
		t.Errorf("summary после архива = %v, ожидалось new=0 active=0", counts)
	}
	// demo() повторно снимает архив и не пересоздаёт свежий курс.
	again := callStudy(t, f.app, map[string]any{"op": "demo"})
	if got := numInt(t, again["id"]); got != f.cid {
		t.Errorf("demo id = %d, ожидался %d", got, f.cid)
	}
	if counts := studyCounts(t, f.app); counts["new"] != 2 || counts["active"] != 1 {
		t.Errorf("summary после demo = %v, ожидалось new=2 active=1", counts)
	}
}

func TestGeneration(t *testing.T) {
	f := newStudyFixture(t, nil)
	params := map[string]any{"op": "create", "title": "Course", "brief": "Subject", "count": 2, "request_id": "trial"}
	cid := numInt(t, callStudy(t, f.app, params)["id"])
	if again := numInt(t, callStudy(t, f.app, params)["id"]); again != cid {
		t.Fatalf("повторный create id = %d, ожидался %d", again, cid)
	}
	outline := map[string]any{"lessons": []any{
		map[string]any{"title": "One", "goal": "Measure"},
		map[string]any{"title": "Two", "goal": "Measure"},
	}}
	calls := 0
	oldAsk := ckAskFunc
	defer func() { ckAskFunc = oldAsk }()
	ckAskFunc = func(_ *App, _ context.Context, task string, _ any) (any, error) {
		calls++
		switch calls {
		case 1:
			if !strings.Contains(task, "Составь учебный маршрут") {
				t.Errorf("первый ask — не outline: %q", task)
			}
			return outline, nil
		case 2:
			return f.data, nil
		default:
			return nil, errors.New("boom")
		}
	}
	f.app.studyGenerateOnce(studyCtx())
	first, ok := callStudy(t, f.app, map[string]any{"op": "catalog"})["courses"].([]any)[0].(map[string]any)
	if !ok {
		t.Fatalf("курс не объект")
	}
	if numInt(t, first["ready"]) != 1 || first["status"] != "failed" {
		t.Errorf("после сбоя: ready=%v status=%v, ожидалось 1/failed", first["ready"], first["status"])
	}
	if first["error"] != "Проверьте доступ к DeepSeek и формат ответа." {
		t.Errorf("error = %v", first["error"])
	}
	if calls != 3 {
		t.Errorf("ask вызван %d раз, ожидалось 3", calls)
	}
	callStudy(t, f.app, map[string]any{"op": "retry", "id": cid})
	resumeCalls := 0
	ckAskFunc = func(_ *App, _ context.Context, task string, _ any) (any, error) {
		resumeCalls++
		if !strings.Contains(task, "Подготовь только выбранный урок") {
			t.Errorf("ask при продолжении — не lesson: %q", task)
		}
		return f.data, nil
	}
	f.app.studyGenerateOnce(studyCtx())
	if resumeCalls != 1 {
		t.Errorf("ask при продолжении вызван %d раз, ожидался 1", resumeCalls)
	}
	cat := callStudy(t, f.app, map[string]any{"op": "catalog"})["courses"].([]any)[0].(map[string]any)
	if numInt(t, cat["ready"]) != 2 || cat["status"] != "ready" {
		t.Errorf("после retry: ready=%v status=%v, ожидалось 2/ready", cat["ready"], cat["status"])
	}
	lessons := cat["lessons"].([]any)
	second := lessons[1].(map[string]any)
	if terms, ok := second["terms"].([]any); !ok || len(terms) == 0 {
		t.Errorf("terms урока 1 в плане = %v, ожидались из content", second["terms"])
	}
}

func TestImport(t *testing.T) {
	f := newStudyFixture(t, nil)
	packet := f.packet()
	res := callStudy(t, f.app, map[string]any{"op": "import", "bundle": packet})
	if res["new"] != true {
		t.Fatalf("первый ingest: new = %v, ожидалось true", res["new"])
	}
	f.cid = numInt(t, res["id"])
	for i := 0; i < 4; i++ {
		f.answer(t, i, true, 0)
	}
	again := callStudy(t, f.app, map[string]any{"op": "import", "bundle": packet})
	if again["new"] != false || numInt(t, again["id"]) != f.cid {
		t.Fatalf("повторный ingest: %v, ожидалось id=%d new=false", again, f.cid)
	}
	packet["lessons"].([]any)[1].(map[string]any)["theory"] = "New"
	changed := callStudy(t, f.app, map[string]any{"op": "import", "bundle": packet})
	newID := numInt(t, changed["id"])
	if changed["new"] != true || newID == f.cid {
		t.Fatalf("изменённый ingest: %v, ожидался новый id (старый %d)", changed, f.cid)
	}
	courses, ok := callStudy(t, f.app, map[string]any{"op": "catalog"})["courses"].([]any)
	if !ok || len(courses) != 3 {
		t.Fatalf("courses: %d, ожидалось 3", len(courses))
	}
	latest := courses[0].(map[string]any)
	old := courses[1].(map[string]any)
	if numInt(t, latest["done"]) != 1 {
		t.Errorf("latest.done = %v, ожидалось 1 (прогресс урока 0 перенесён)", latest["done"])
	}
	if numInt(t, latest["id"]) != newID {
		t.Errorf("latest.id = %v, ожидался %d", latest["id"], newID)
	}
	if numInt(t, old["archived"]) != 1 {
		t.Errorf("old.archived = %v, ожидалось 1", old["archived"])
	}
}

func TestBadPacket(t *testing.T) {
	f := newStudyFixture(t, nil)
	packet := f.packet()
	packet["lessons"].([]any)[1].(map[string]any)["quiz"].([]any)[0].(map[string]any)["answer"] = 8
	if err := studyErr(t, f.app, map[string]any{"op": "import", "bundle": packet}); !errors.Is(err, errBadRequest) {
		t.Errorf("ingest битого пакета: %v, ожидался errBadRequest", err)
	}
	courses, _ := callStudy(t, f.app, map[string]any{"op": "catalog"})["courses"].([]any)
	if len(courses) != 1 {
		t.Errorf("courses = %d, ожидался только демо-курс", len(courses))
	}
}

func TestPollPrivate(t *testing.T) {
	f := newStudyFixture(t, nil)
	packet := f.packet()
	packetJSON, err := jsonx.Marshal(packet)
	if err != nil {
		t.Fatalf("marshal packet: %v", err)
	}
	sha := strings.Repeat("a", 40)
	blobContent := base64.StdEncoding.EncodeToString(packetJSON)
	var mu sync.Mutex
	var paths []string
	var authorizations, accepts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		authorizations = append(authorizations, r.Header.Get("Authorization"))
		accepts = append(accepts, r.Header.Get("Accept"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/repos/exam/private":
			_, _ = w.Write([]byte(`{"private":true}`))
		case r.URL.Path == "/repos/exam/private/contents/courses":
			_, _ = w.Write([]byte(`[{"type":"file","name":"test.json","size":5000,"sha":"` + sha + `"}]`))
		case r.URL.Path == "/repos/exam/private/git/blobs/"+sha:
			_, _ = w.Write([]byte(`{"content":"` + blobContent + `"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	f.env["COURSE_REPO"] = "exam/private"
	f.app.cfg.BaseURLs = map[string]string{"github": srv.URL}
	f.app.studySyncOnce(studyCtx())
	f.app.studySyncOnce(studyCtx())

	mu.Lock()
	gotPaths := append([]string(nil), paths...)
	gotAuth := append([]string(nil), authorizations...)
	gotAccept := append([]string(nil), accepts...)
	mu.Unlock()
	wantPaths := []string{
		"/repos/exam/private",
		"/repos/exam/private/contents/courses",
		"/repos/exam/private/git/blobs/" + sha,
		"/repos/exam/private",
		"/repos/exam/private/contents/courses",
	}
	if len(gotPaths) != len(wantPaths) {
		t.Fatalf("запросов %d (%v), ожидалось %d", len(gotPaths), gotPaths, len(wantPaths))
	}
	for i := range wantPaths {
		if gotPaths[i] != wantPaths[i] {
			t.Errorf("запрос %d: %q, ожидался %q", i, gotPaths[i], wantPaths[i])
		}
	}
	for i := range gotAuth {
		// header на проводе без хвостового пробела: "Bearer " + "" → "Bearer"
		if gotAuth[i] != "Bearer" {
			t.Errorf("Authorization запроса %d = %q, ожидалось %q", i, gotAuth[i], "Bearer")
		}
		if gotAccept[i] != "application/vnd.github+json" {
			t.Errorf("Accept запроса %d = %q", i, gotAccept[i])
		}
	}
	courses, _ := callStudy(t, f.app, map[string]any{"op": "catalog"})["courses"].([]any)
	if len(courses) != 2 {
		t.Errorf("courses = %d, ожидалось 2 (демо + импортированный)", len(courses))
	}
	if status, ok := studySetting(t, f.app, "courseSync"); !ok || status != "Синхронизировано · 25.12 15:00" {
		t.Errorf("courseSync = %v, ожидалось «Синхронизировано · 25.12 15:00»", status)
	}
}

func TestPublicRefused(t *testing.T) {
	var count int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&count, 1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"private":false}`))
	}))
	defer srv.Close()
	f := newStudyFixture(t, map[string]string{"COURSE_REPO": "exam/public"}, withBaseURLs(map[string]string{"github": srv.URL}))
	f.app.studySyncOnce(studyCtx())
	if got := atomic.LoadInt32(&count); got != 1 {
		t.Errorf("запросов %d, ожидался 1 (публичный репозиторий отклоняется)", got)
	}
	status, ok := studySetting(t, f.app, "courseSync")
	want := "Проверьте доступ к приватному репозиторию и папку courses · 25.12 15:00"
	if !ok || status != want {
		t.Errorf("courseSync = %v, ожидалось %q", status, want)
	}
	courses, _ := callStudy(t, f.app, map[string]any{"op": "catalog"})["courses"].([]any)
	if len(courses) != 1 {
		t.Errorf("courses = %d, ожидался только демо-курс", len(courses))
	}
}

func TestTokenScoped(t *testing.T) {
	token := strings.Repeat("z", 36)
	f := newStudyFixture(t, map[string]string{"STUDY_AGENT_TOKEN": token})
	body, err := jsonx.Marshal(f.packet())
	if err != nil {
		t.Fatalf("marshal packet: %v", err)
	}
	rec := f.postRaw(t, "/agent/study", body, map[string]string{"Authorization": "Bearer bad"})
	if rec.Code != http.StatusForbidden {
		t.Errorf("/agent/study с плохим токеном: код %d, ожидался 403", rec.Code)
	}
	rec = f.postRaw(t, "/agent/study", body, map[string]string{"Authorization": ""})
	if rec.Code != http.StatusForbidden {
		t.Errorf("/agent/study без токена: код %d, ожидался 403", rec.Code)
	}
	rec = f.postRaw(t, "/agent/study", body, map[string]string{"Authorization": "Bearer " + token})
	if rec.Code != http.StatusOK {
		t.Fatalf("/agent/study с токеном: код %d, тело %q", rec.Code, rec.Body.String())
	}
	imported := decodeBody(t, rec)
	if imported["new"] != true || numInt(t, imported["id"]) == 0 {
		t.Errorf("/agent/study ответ: %v", imported)
	}
	rec = f.get(t, "/state", map[string]string{"Authorization": "Bearer " + token})
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("/state с токеном агента: код %d, ожидался 401", rec.Code)
	}
}

func TestStudyHTTPRoutes(t *testing.T) {
	serviceToken := strings.Repeat("s", 32)
	f := newStudyFixture(t, map[string]string{"STUDIO_SERVICE_TOKEN": serviceToken})
	if rec := f.post(t, "/study", map[string]any{"op": "catalog"}, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("POST /study без сессии: код %d, ожидался 401", rec.Code)
	}
	sid := f.login(t, testPassword)
	cookie := map[string]string{"Cookie": sid}
	rec := f.post(t, "/study", map[string]any{"op": "catalog"}, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /study catalog: код %d, тело %q", rec.Code, rec.Body.String())
	}
	catalog := decodeBody(t, rec)
	courses, _ := catalog["courses"].([]any)
	if len(courses) != 1 {
		t.Errorf("courses = %d, ожидался 1", len(courses))
	}
	if catalog["today"] != "2026-12-25" || catalog["clock"] != "19:00" || catalog["zone"] != "Europe/Istanbul" {
		t.Errorf("catalog: %v", catalog)
	}
	if catalog["key"] != true || catalog["telegram"] != false || catalog["push"] != false || catalog["sync"] != "" || catalog["sent"] != "" {
		t.Errorf("catalog env-флаги: %v", catalog)
	}
	if rec := f.post(t, "/study", map[string]any{"op": "demo"}, cookie); rec.Code != http.StatusOK {
		t.Errorf("POST /study demo: код %d", rec.Code)
	}
	if rec := f.get(t, "/study", cookie); rec.Code != http.StatusNotFound {
		t.Errorf("GET /study: код %d, ожидался 404", rec.Code)
	}
	if rec := f.post(t, "/study", []any{}, cookie); rec.Code != http.StatusBadRequest {
		t.Errorf("POST /study не объект: код %d, ожидался 400", rec.Code)
	}
	// Сервис-токен: catalog разрешён, demo — нет.
	svc := map[string]string{"Authorization": "Bearer " + serviceToken}
	if rec := f.post(t, "/study", map[string]any{"op": "catalog"}, svc); rec.Code != http.StatusOK {
		t.Errorf("POST /study catalog с сервис-токеном: код %d, ожидался 200", rec.Code)
	}
	if rec := f.post(t, "/study", map[string]any{"op": "demo"}, svc); rec.Code != http.StatusForbidden {
		t.Errorf("POST /study demo с сервис-токеном: код %d, ожидался 403", rec.Code)
	}
	// /agent/study требует токен агента, даже с сессией.
	body, _ := jsonx.Marshal(f.packet())
	if rec := f.postRaw(t, "/agent/study", body, map[string]string{"Cookie": sid}); rec.Code != http.StatusForbidden {
		t.Errorf("/agent/study с сессией без токена агента: код %d, ожидался 403", rec.Code)
	}
}

func TestPushOrigin(t *testing.T) {
	f := newStudyFixture(t, nil)
	bad := []map[string]any{
		{"endpoint": "http://127.0.0.1/"},
		{"endpoint": "https://evil.example/x"},
		{"endpoint": "https://fcm.googleapis.com:443/x"},
		{"endpoint": "https://user@fcm.googleapis.com/x"},
		{"endpoint": "https:///path"},
		{"endpoint": "https://fcm.googleapis.com:bad/x"},
	}
	for _, sub := range bad {
		if err := studyErr(t, f.app, map[string]any{"op": "subscribe", "subscription": sub}); !errors.Is(err, errBadRequest) {
			t.Errorf("subscribe %v: %v, ожидался errBadRequest", sub["endpoint"], err)
		}
	}
	sub := map[string]any{
		"endpoint": "https://fcm.googleapis.com/fcm/send/abc",
		"keys":     map[string]any{"auth": "auth-key", "p256dh": "p256dh-key"},
	}
	if err := studyErr(t, f.app, map[string]any{"op": "subscribe", "subscription": sub}); !errors.Is(err, errBadRequest) {
		t.Errorf("subscribe без PUSH_CONTACT: %v, ожидался errBadRequest", err)
	}
	f.env["PUSH_CONTACT"] = "admin@example.org"
	if res := callStudy(t, f.app, map[string]any{"op": "subscribe", "subscription": sub}); res["ok"] != true {
		t.Errorf("subscribe: %v", res)
	}
	// Endpoint без пути и другой разрешённый хост.
	second := map[string]any{
		"endpoint": "https://updates.push.services.mozilla.com",
		"keys":     map[string]any{"auth": "auth-2", "p256dh": "p256dh-2"},
	}
	if res := callStudy(t, f.app, map[string]any{"op": "subscribe", "subscription": second}); res["ok"] != true {
		t.Errorf("subscribe без пути: %v", res)
	}
	// Повторная подписка на тот же endpoint заменяет запись, а не дублирует.
	callStudy(t, f.app, map[string]any{"op": "subscribe", "subscription": sub})
	devices, ok := studySetting(t, f.app, "devices")
	list, _ := devices.([]any)
	if !ok || len(list) != 2 {
		t.Fatalf("devices = %v, ожидалось 2 подписки", devices)
	}
	var item map[string]any
	for _, raw := range list {
		entry := raw.(map[string]any)
		if entry["endpoint"] == sub["endpoint"] {
			item = entry
		}
	}
	if item == nil || !jsonEqual(item["keys"], sub["keys"]) {
		t.Errorf("сохранённая подписка = %v, ожидались keys %v", item, sub["keys"])
	}
	callStudy(t, f.app, map[string]any{"op": "unsubscribe", "subscription": sub})
	callStudy(t, f.app, map[string]any{"op": "unsubscribe", "subscription": second})
	devices, _ = studySetting(t, f.app, "devices")
	if list, _ := devices.([]any); len(list) != 0 {
		t.Errorf("devices после unsubscribe = %v, ожидалось пусто", devices)
	}
}

func TestMobileLab(t *testing.T) {
	f := newStudyFixture(t, nil)
	packet := f.packet()
	lab := map[string]any{
		"goal":  "Pick a rule",
		"flags": []any{"Verify", "Block all"},
		"cases": []any{
			[]any{"Valid", int64(1), []any{1}},
			[]any{"Invalid", int64(0), []any{0, 1}},
		},
	}
	packet["lessons"].([]any)[0].(map[string]any)["lab"] = lab
	cid := numInt(t, callStudy(t, f.app, map[string]any{"op": "import", "bundle": packet})["id"])

	run := func(op string, picks []any) map[string]any {
		return callStudy(t, f.app, map[string]any{"op": op, "id": cid, "idx": 0, "picks": picks})
	}
	if res := run("lab", []any{1}); numInt(t, res["false"]) != 1 {
		t.Errorf("picks=[1]: false = %v, ожидалось 1", res["false"])
	}
	if res := run("lab", []any{}); numInt(t, res["bad"]) != 1 {
		t.Errorf("picks=[]: bad = %v, ожидалось 1", res["bad"])
	}
	res := run("lab", []any{0})
	if res["passed"] != true {
		t.Errorf("picks=[0]: passed = %v, ожидалось true", res["passed"])
	}
	if numInt(t, res["tries"]) != 3 {
		t.Errorf("tries = %v, ожидалось 3", res["tries"])
	}
	data := callStudy(t, f.app, map[string]any{"op": "read", "id": cid, "idx": 0})
	record, ok := data["record"].(map[string]any)
	if !ok || record["solved"] != true {
		t.Errorf("read.record = %v, ожидалось solved=true", data["record"])
	}
	if numInt(t, record["tries"]) != 3 {
		t.Errorf("record.tries = %v, ожидалось 3", record["tries"])
	}
	if err := studyErr(t, f.app, map[string]any{"op": "lab", "id": cid, "idx": 0, "picks": []any{-1}}); !errors.Is(err, errBadRequest) {
		t.Errorf("picks=[-1]: %v, ожидался errBadRequest", err)
	}
}

func TestLabSchema(t *testing.T) {
	f := newStudyFixture(t, nil)
	packet := f.packet()
	packet["lessons"].([]any)[0].(map[string]any)["lab"] = map[string]any{
		"goal":  "Invalid",
		"flags": []any{"A", "B"},
		"cases": []any{
			[]any{"Valid", int64(1), []any{1}},
			[]any{"Invalid", int64(0), []any{99}},
		},
	}
	if err := studyErr(t, f.app, map[string]any{"op": "import", "bundle": packet}); !errors.Is(err, errBadRequest) {
		t.Errorf("lab с индексом 99: %v, ожидался errBadRequest", err)
	}
	// Классы 0/1 должны присутствовать оба.
	packet = f.packet()
	packet["lessons"].([]any)[0].(map[string]any)["lab"] = map[string]any{
		"goal":  "One class",
		"flags": []any{"A", "B"},
		"cases": []any{
			[]any{"Valid", int64(1), []any{1}},
			[]any{"Valid2", int64(1), []any{0}},
		},
	}
	if err := studyErr(t, f.app, map[string]any{"op": "import", "bundle": packet}); !errors.Is(err, errBadRequest) {
		t.Errorf("lab без класса 0: %v, ожидался errBadRequest", err)
	}
}

func TestViblearnGuide(t *testing.T) {
	f := newStudyFixture(t, nil)
	packet := f.packet()
	unit := packet["lessons"].([]any)[0].(map[string]any)
	terms := []any{[]any{"TTL", "Time to live", "Cache lifetime"}}
	readings := []any{[]any{"Example", "Title", "Section", "Question", "https://example.org/course"}}
	walk := []any{[]any{"Start", "Input", "Action", "Failure"}}
	unit["terms"] = terms
	unit["readings"] = readings
	unit["walk"] = walk
	cid := numInt(t, callStudy(t, f.app, map[string]any{"op": "import", "bundle": packet})["id"])
	catalog := callStudy(t, f.app, map[string]any{"op": "catalog"})["courses"].([]any)[0].(map[string]any)
	lesson := catalog["lessons"].([]any)[0].(map[string]any)
	if !jsonEqual(lesson["terms"], terms) {
		t.Errorf("catalog.lessons[0].terms = %v, ожидалось %v", lesson["terms"], terms)
	}
	data := callStudy(t, f.app, map[string]any{"op": "read", "id": cid, "idx": 0})
	if !jsonEqual(data["readings"], readings) {
		t.Errorf("read.readings = %v, ожидалось %v", data["readings"], readings)
	}
	if !jsonEqual(data["walk"], walk) {
		t.Errorf("read.walk = %v, ожидалось %v", data["walk"], walk)
	}
	unit["readings"] = []any{[]any{"Example", "Title", "Section", "Question", "file:///example"}}
	if err := studyErr(t, f.app, map[string]any{"op": "import", "bundle": packet}); !errors.Is(err, errBadRequest) {
		t.Errorf("readings с file://: %v, ожидался errBadRequest", err)
	}
}

func TestGeneratedGlossary(t *testing.T) {
	f := newStudyFixture(t, nil)
	cid := numInt(t, callStudy(t, f.app, map[string]any{
		"op": "create", "title": "Course", "brief": "Subject", "count": 2, "request_id": "new",
	})["id"])
	unit := make(map[string]any, len(f.data))
	for key, value := range f.data {
		unit[key] = value
	}
	unit["terms"] = []any{[]any{"Term", "Full name", "Definition"}}
	outline := map[string]any{"lessons": []any{
		map[string]any{"title": "One", "goal": "Measure"},
		map[string]any{"title": "Two", "goal": "Measure"},
	}}
	calls := 0
	oldAsk := ckAskFunc
	defer func() { ckAskFunc = oldAsk }()
	ckAskFunc = func(_ *App, _ context.Context, _ string, _ any) (any, error) {
		calls++
		if calls == 1 {
			return outline, nil
		}
		return unit, nil
	}
	f.app.studyGenerateOnce(studyCtx())
	result := callStudy(t, f.app, map[string]any{"op": "catalog"})["courses"].([]any)[0].(map[string]any)
	if numInt(t, result["id"]) != cid {
		t.Errorf("id = %v, ожидался %d", result["id"], cid)
	}
	lesson := result["lessons"].([]any)[1].(map[string]any)
	if !jsonEqual(lesson["terms"], unit["terms"]) {
		t.Errorf("terms урока = %v, ожидалось %v", lesson["terms"], unit["terms"])
	}
}

// --- новые проверки Task 10 ---

func TestReminderClockBoundaryAndSameDay(t *testing.T) {
	f := newStudyFixture(t, nil)
	f.env["TG_OWNER"] = "1"
	f.env["TG_BOT"] = "mock"
	var sent []string
	f.app.notifyFn = func(_ context.Context, text string) { sent = append(sent, text) }

	// По умолчанию studyClock=19:00, сейчас 15:00 — напоминание не срабатывает.
	f.app.studyRemindOnce(studyCtx())
	if len(sent) != 0 {
		t.Fatalf("напоминание до studyClock: %v", sent)
	}
	if _, ok := studySetting(t, f.app, "studyNotice"); ok {
		t.Fatalf("studyNotice записан до studyClock")
	}
	// 15:01 — тоже рано.
	callStudy(t, f.app, map[string]any{"op": "clock", "value": "15:01"})
	f.app.studyRemindOnce(studyCtx())
	if len(sent) != 0 {
		t.Fatalf("напоминание в 15:00 при clock 15:01: %v", sent)
	}
	// Ровно studyClock — срабатывает и пишет studyNotice.
	callStudy(t, f.app, map[string]any{"op": "clock", "value": "15:00"})
	f.app.studyRemindOnce(studyCtx())
	if len(sent) != 1 {
		t.Fatalf("напоминание в 15:00 при clock 15:00: %d уведомлений, ожидалось 1", len(sent))
	}
	notice, ok := studySetting(t, f.app, "studyNotice")
	if !ok || notice != "2026-12-25" {
		t.Fatalf("studyNotice = %v, ожидалось 2026-12-25", notice)
	}
	// Повтор в тот же день не отправляется.
	f.app.studyRemindOnce(studyCtx())
	if len(sent) != 1 {
		t.Fatalf("повторное напоминание в тот же день: %d уведомлений", len(sent))
	}
	// На следующий день напоминание снова срабатывает.
	*f.now = f.now.Add(24 * time.Hour)
	f.app.studyRemindOnce(studyCtx())
	if len(sent) != 2 {
		t.Fatalf("напоминание на следующий день: %d уведомлений, ожидалось 2", len(sent))
	}
	notice, _ = studySetting(t, f.app, "studyNotice")
	if notice != "2026-12-26" {
		t.Errorf("studyNotice на следующий день = %v, ожидалось 2026-12-26", notice)
	}
}

func TestReminderSkipsAfterPracticeToday(t *testing.T) {
	f := newStudyFixture(t, nil)
	f.env["TG_OWNER"] = "1"
	f.env["TG_BOT"] = "mock"
	var sent []string
	f.app.notifyFn = func(_ context.Context, text string) { sent = append(sent, text) }
	callStudy(t, f.app, map[string]any{"op": "clock", "value": "00:00"})
	// Урок 0 пройден сегодня (due завтра), урок 1 остаётся новым: due=0, new=1.
	f.complete(t, 0, true)
	counts := studyCounts(t, f.app)
	if counts["due"] != 0 || counts["new"] != 1 {
		t.Fatalf("summary = %v, ожидалось due=0 new=1", counts)
	}
	f.app.studyRemindOnce(studyCtx())
	if len(sent) != 0 {
		t.Fatalf("напоминание после занятия сегодня: %v", sent)
	}
	if _, ok := studySetting(t, f.app, "studyNotice"); ok {
		t.Fatalf("studyNotice записан, хотя занятие уже было сегодня")
	}
	// На следующий день попытки за сегодня нет — напоминание уходит.
	*f.now = f.now.Add(24 * time.Hour)
	f.app.studyRemindOnce(studyCtx())
	if len(sent) != 1 {
		t.Fatalf("напоминание на следующий день: %d уведомлений, ожидалось 1", len(sent))
	}
}

func TestReviewSteps(t *testing.T) {
	f := newStudyFixture(t, nil)
	r := f.complete(t, 0, true)
	if r["passed"] != true {
		t.Fatalf("первое прохождение: passed = %v", r["passed"])
	}
	due, _ := r["due"].(string)
	if want := "2026-12-26"; due != want { // STEPS[0] = 1 день
		t.Fatalf("due после первого прохождения = %q, ожидалось %q", due, want)
	}
	// STEPS = (1, 3, 7, 14, 30): каждый следующий повтор сдвигает due на шаг.
	steps := []int{3, 7, 14, 30, 30}
	for i, step := range steps {
		f.setDate(t, due)
		r = f.complete(t, 0, true)
		if r["passed"] != true {
			t.Fatalf("повтор %d: passed = %v", i+2, r["passed"])
		}
		next, _ := r["due"].(string)
		parsed, err := time.Parse("2006-01-02", due)
		if err != nil {
			t.Fatalf("due %q: %v", due, err)
		}
		want := parsed.AddDate(0, 0, step).Format("2006-01-02")
		if next != want {
			t.Errorf("повтор %d: due = %q, ожидалось %q (+%d дней)", i+2, next, want, step)
		}
		due = next
	}
}

func TestReviewWrongResetsLevel(t *testing.T) {
	f := newStudyFixture(t, nil)
	r := f.complete(t, 0, true)
	due, _ := r["due"].(string)
	if due != "2026-12-26" {
		t.Fatalf("due = %q", due)
	}
	// Наступил день повтора: неудачное прохождение сбрасывает уровень и due=today.
	f.setDate(t, due)
	r = f.complete(t, 0, false)
	if r["passed"] != false {
		t.Fatalf("неудачный повтор: passed = %v", r["passed"])
	}
	if got, _ := r["due"].(string); got != due {
		t.Errorf("due после неудачи = %q, ожидалось сегодня %q", got, due)
	}
	// Следующее успешное прохождение снова даёт шаг 1 (уровень с нуля).
	r = f.complete(t, 0, true)
	if r["passed"] != true {
		t.Fatalf("успешный повтор: passed = %v", r["passed"])
	}
	want := f.app.now().AddDate(0, 0, 1).Format("2006-01-02")
	if got, _ := r["due"].(string); got != want {
		t.Errorf("due после сброса = %q, ожидалось %q", got, want)
	}
}

func TestClockValidation(t *testing.T) {
	f := newStudyFixture(t, nil)
	for _, bad := range []any{"25:00", "9:00", "12:60", "12:0", "12:00:00", 5, true} {
		if err := studyErr(t, f.app, map[string]any{"op": "clock", "value": bad}); !errors.Is(err, errBadRequest) {
			t.Errorf("clock %v: %v, ожидался errBadRequest", bad, err)
		}
	}
	if err := studyErr(t, f.app, map[string]any{"op": "clock"}); !errors.Is(err, errBadRequest) {
		t.Errorf("clock без value: %v, ожидался errBadRequest", err)
	}
	if res := callStudy(t, f.app, map[string]any{"op": "clock", "value": "23:59"}); res["ok"] != true {
		t.Errorf("clock 23:59: %v", res)
	}
	if value, ok := studySetting(t, f.app, "studyClock"); !ok || value != "23:59" {
		t.Errorf("studyClock = %v, ожидалось 23:59", value)
	}
	// Пустое значение допустимо (выключает напоминания) и хранится как "".
	if res := callStudy(t, f.app, map[string]any{"op": "clock", "value": ""}); res["ok"] != true {
		t.Errorf("clock пусто: %v", res)
	}
	if value, ok := studySetting(t, f.app, "studyClock"); !ok || value != "" {
		t.Errorf("studyClock = %v, ожидалось пусто", value)
	}
}

func TestCreateValidation(t *testing.T) {
	noKey := newStudyFixture(t, map[string]string{"DEEPSEEK_API_KEY": ""})
	res := callStudy(t, noKey.app, map[string]any{"op": "create", "title": "Course", "request_id": "r1"})
	if res["error"] != "Добавьте ключ DeepSeek в настройках Студии." {
		t.Errorf("create без ключа: %v", res)
	}
	if _, has := res["id"]; has {
		t.Errorf("create без ключа вернул id: %v", res)
	}

	f := newStudyFixture(t, nil)
	for _, count := range []any{1, 17, "x"} {
		if err := studyErr(t, f.app, map[string]any{"op": "create", "title": "Course", "count": count, "request_id": "bad"}); !errors.Is(err, errBadRequest) {
			t.Errorf("create count=%v: %v, ожидался errBadRequest", count, err)
		}
	}
	if err := studyErr(t, f.app, map[string]any{"op": "create", "request_id": "no-title"}); !errors.Is(err, errBadRequest) {
		t.Errorf("create без title: %v, ожидался errBadRequest", err)
	}
	if err := studyErr(t, f.app, map[string]any{"op": "create", "title": "Course"}); !errors.Is(err, errBadRequest) {
		t.Errorf("create без request_id: %v, ожидался errBadRequest", err)
	}
	// brief по умолчанию = title; лимит 10 курсов за сутки.
	for i := 0; i < 10; i++ {
		created := callStudy(t, f.app, map[string]any{"op": "create", "title": "Course", "request_id": "r" + strconv.Itoa(i)})
		if _, has := created["id"]; !has || created["error"] != nil {
			t.Fatalf("create %d: %v", i, created)
		}
	}
	var brief string
	err := f.app.store.readTx(studyCtx(), func(conn *sql.Conn) error {
		return conn.QueryRowContext(studyCtx(), "SELECT brief FROM courses WHERE request_id='course-r0'").Scan(&brief)
	})
	if err != nil || brief != "Course" {
		t.Errorf("brief по умолчанию = %q, %v; ожидалось название курса", brief, err)
	}
	capped := callStudy(t, f.app, map[string]any{"op": "create", "title": "Course", "request_id": "r10"})
	if capped["error"] != "Достигнут лимит в 10 курсов за сутки." {
		t.Errorf("create 11-го курса: %v", capped)
	}
}

func TestPushPublicKeyFixture(t *testing.T) {
	fixture := loadPushFixture(t)
	raw, err := base64.RawURLEncoding.DecodeString(fixture.PublicKey)
	if err != nil {
		t.Fatalf("public_key фикстуры не base64url: %v", err)
	}
	if len(raw) != 65 || raw[0] != 0x04 {
		t.Fatalf("public_key фикстуры: %d байт, старт 0x%02x — ожидалась несжатая точка P-256", len(raw), raw[0])
	}
	f := newStudyFixture(t, nil)
	installPushPEM(t, f.dir, fixture)
	key, err := f.app.pushPublicKey()
	if err != nil {
		t.Fatalf("pushPublicKey: %v", err)
	}
	if key != fixture.PublicKey {
		t.Errorf("pushPublicKey = %q, фикстура Python = %q", key, fixture.PublicKey)
	}
	if strings.Contains(key, "=") {
		t.Errorf("publicKey содержит '=': %q", key)
	}
	again, err := f.app.pushPublicKey()
	if err != nil || again != key {
		t.Errorf("повторный pushPublicKey = %q, %v", again, err)
	}
	pemBytes, err := os.ReadFile(filepath.Join(f.dir, "push.pem"))
	if err != nil || string(pemBytes) != fixture.PEM {
		t.Errorf("push.pem изменён при чтении существующего ключа")
	}
	res := callStudy(t, f.app, map[string]any{"op": "publicKey"})
	if res["key"] != fixture.PublicKey {
		t.Errorf("op publicKey = %v, ожидалось %q", res["key"], fixture.PublicKey)
	}
}

func TestPushKeyGenerated(t *testing.T) {
	f := newStudyFixture(t, nil)
	path := filepath.Join(f.dir, "push.pem")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("push.pem существует до первого обращения: %v", err)
	}
	key, err := f.app.pushPublicKey()
	if err != nil {
		t.Fatalf("pushPublicKey: %v", err)
	}
	pemBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("push.pem не создан: %v", err)
	}
	block, _ := pem.Decode(pemBytes)
	if block == nil || block.Type != "PRIVATE KEY" {
		t.Fatalf("push.pem не PKCS8 PEM: %v", block)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		t.Fatalf("PKCS8: %v", err)
	}
	private, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || private.Curve != elliptic.P256() {
		t.Fatalf("ключ не ECDSA P-256: %T", parsed)
	}
	public, err := private.PublicKey.ECDH()
	if err != nil {
		t.Fatalf("ECDH: %v", err)
	}
	if want := base64.RawURLEncoding.EncodeToString(public.Bytes()); key != want {
		t.Errorf("pushPublicKey = %q, ожидалось %q", key, want)
	}
	again, err := f.app.pushPublicKey()
	if err != nil || again != key {
		t.Errorf("повторный pushPublicKey = %q, %v", again, err)
	}
}

type pushRequestRecord struct {
	method  string
	ttl     string
	enc     string
	auth    string
	bodyLen int
}

func TestPushDelivery(t *testing.T) {
	fixture := loadPushFixture(t)
	auth := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{7}, 16))
	var mu sync.Mutex
	var requests []pushRequestRecord
	status := http.StatusCreated
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		requests = append(requests, pushRequestRecord{
			method:  r.Method,
			ttl:     r.Header.Get("TTL"),
			enc:     r.Header.Get("Content-Encoding"),
			auth:    r.Header.Get("Authorization"),
			bodyLen: len(body),
		})
		code := status
		mu.Unlock()
		w.WriteHeader(code)
	}))
	defer srv.Close()

	f := newStudyFixture(t, map[string]string{"PUSH_CONTACT": "mailto:admin@example.org"})
	installPushPEM(t, f.dir, fixture)
	callStudy(t, f.app, map[string]any{"op": "clock", "value": "00:00"})
	subscription := map[string]any{
		"endpoint": srv.URL + "/push",
		"keys":     map[string]any{"auth": auth, "p256dh": fixture.PublicKey},
	}
	studyPutSetting(t, f.app, "devices", []any{subscription})

	f.app.studyRemindOnce(studyCtx())
	mu.Lock()
	got := append([]pushRequestRecord(nil), requests...)
	mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("push-запросов %d, ожидался 1", len(got))
	}
	if got[0].method != http.MethodPost || got[0].ttl != "3600" || got[0].enc != "aes128gcm" {
		t.Errorf("push-запрос: %+v", got[0])
	}
	if !strings.HasPrefix(got[0].auth, "vapid t=") || got[0].bodyLen == 0 {
		t.Errorf("VAPID/тело push-запроса: %+v", got[0])
	}
	// JWT VAPID: sub — PUSH_CONTACT как есть (mailto:…, без удвоения), aud —
	// origin endpoint, k — публичный ключ из push.pem.
	token := strings.TrimPrefix(got[0].auth, "vapid t=")
	comma := strings.Index(token, ", k=")
	if comma < 0 {
		t.Fatalf("VAPID Authorization без k=: %q", got[0].auth)
	}
	if k := token[comma+len(", k="):]; k != fixture.PublicKey {
		t.Errorf("VAPID k = %q, ожидался публичный ключ из push.pem %q", k, fixture.PublicKey)
	}
	parts := strings.Split(token[:comma], ".")
	if len(parts) != 3 {
		t.Fatalf("VAPID JWT не из 3 частей: %q", token[:comma])
	}
	claimsRaw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("VAPID JWT payload: %v", err)
	}
	claimsValue, err := decodeJSON(claimsRaw)
	if err != nil {
		t.Fatalf("VAPID JWT payload не JSON: %v", err)
	}
	claims := claimsValue.(map[string]any)
	if claims["sub"] != "mailto:admin@example.org" {
		t.Errorf("VAPID sub = %v, ожидалось mailto:admin@example.org", claims["sub"])
	}
	if claims["aud"] != srv.URL {
		t.Errorf("VAPID aud = %v, ожидалось %s", claims["aud"], srv.URL)
	}
	devices, _ := studySetting(t, f.app, "devices")
	if list, _ := devices.([]any); len(list) != 1 {
		t.Errorf("успешная отправка удалила подписку: %v", devices)
	}

	// 410 Gone — подписка удаляется; на следующий день напоминание снова уходит.
	mu.Lock()
	status = http.StatusGone
	mu.Unlock()
	*f.now = f.now.Add(24 * time.Hour)
	f.app.studyRemindOnce(studyCtx())
	devices, _ = studySetting(t, f.app, "devices")
	if list, _ := devices.([]any); len(list) != 0 {
		t.Errorf("после 410 devices = %v, ожидалось пусто", devices)
	}
}
