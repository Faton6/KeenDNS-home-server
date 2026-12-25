package hub

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// exampleData — data сид-поста id=1 (аналог server.state()["posts"][0]["data"]
// из test_hub.py::setUp).
func exampleData(t *testing.T, f *serverFixture) map[string]any {
	t.Helper()
	var raw string
	err := f.app.store.readTx(context.Background(), func(conn *sql.Conn) error {
		return conn.QueryRowContext(context.Background(), "select data from posts where id=1").Scan(&raw)
	})
	if err != nil {
		t.Fatalf("select seed data: %v", err)
	}
	value, err := decodeJSON([]byte(raw))
	if err != nil {
		t.Fatalf("seed data не JSON: %v", err)
	}
	object, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("seed data не объект: %T", value)
	}
	return object
}

// approveBody — self.req из test_hub.py: approve id/rev с copy из сид-поста и
// targets ["tg"].
func approveBody(example map[string]any, id, rev int64) map[string]any {
	copied := make(map[string]any, len(example))
	for key, value := range example {
		copied[key] = value
	}
	return map[string]any{
		"id": id, "rev": rev, "action": "approve",
		"copy": copied, "targets": []any{"tg"},
	}
}

func statePost(t *testing.T, f *serverFixture, sid string, id int64) map[string]any {
	t.Helper()
	state := f.getState(t, sid, "id="+strconv.FormatInt(id, 10))
	posts, _ := state["posts"].([]any)
	if len(posts) != 1 {
		t.Fatalf("GET /state?id=%d: постов %d, ожидался 1", id, len(posts))
	}
	post, ok := posts[0].(map[string]any)
	if !ok {
		t.Fatalf("пост не объект: %T", posts[0])
	}
	return post
}

func stateJobList(t *testing.T, state map[string]any) []map[string]any {
	t.Helper()
	raw, _ := state["jobs"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		job, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("job не объект: %T", item)
		}
		out = append(out, job)
	}
	return out
}

func writeMedia(t *testing.T, f *serverFixture, name string, content []byte) {
	t.Helper()
	dir := filepath.Join(f.dir, "media")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir media: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), content, 0o644); err != nil {
		t.Fatalf("write media %s: %v", name, err)
	}
}

// unzipBody читает zip из тела ответа: имена в порядке архива и содержимое.
func unzipBody(t *testing.T, body []byte) ([]string, map[string][]byte) {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatalf("тело не zip: %v", err)
	}
	names := make([]string, 0, len(reader.File))
	contents := make(map[string][]byte, len(reader.File))
	for _, file := range reader.File {
		names = append(names, file.Name)
		rc, err := file.Open()
		if err != nil {
			t.Fatalf("zip %s: %v", file.Name, err)
		}
		data, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatalf("zip %s: %v", file.Name, err)
		}
		contents[file.Name] = data
	}
	return names, contents
}

// --- порт hub/test_hub.py ---

func TestApproval(t *testing.T) {
	f := newServerFixture(t, authEnv())
	sid := f.login(t, testPassword)
	calls := 0
	f.app.publishFn = func(ctx context.Context, net string, data map[string]any) (string, error) {
		calls++
		return "1", nil
	}
	notified := ""
	f.app.notifyFn = func(ctx context.Context, text string) { notified = text }
	ctx := context.Background()
	f.app.dispatchOnce(ctx)
	rec := f.post(t, "/action", approveBody(exampleData(t, f), 1, 1), map[string]string{"Cookie": sid})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /action approve: код %d, тело %q", rec.Code, rec.Body.String())
	}
	f.app.dispatchOnce(ctx)
	if calls != 0 {
		t.Errorf("publish вызван %d раз при LIVE=0, ожидалось 0", calls)
	}
	post := statePost(t, f, sid, 1)
	if got := post["state"]; got != "test" {
		t.Errorf("state поста = %v, ожидалось test", got)
	}
	if want := `Выпуск 1 · test · {"tg": "test"}`; notified != want {
		t.Errorf("notify = %q, ожидалось %q", notified, want)
	}
}

func TestStale(t *testing.T) {
	f := newServerFixture(t, authEnv())
	sid := f.login(t, testPassword)
	example := exampleData(t, f)
	save := approveBody(example, 1, 1)
	save["action"] = "save"
	if rec := f.post(t, "/action", save, map[string]string{"Cookie": sid}); rec.Code != http.StatusOK {
		t.Fatalf("POST /action save: код %d, тело %q", rec.Code, rec.Body.String())
	}
	rec := f.post(t, "/action", approveBody(example, 1, 1), map[string]string{"Cookie": sid})
	if rec.Code != http.StatusConflict {
		t.Fatalf("POST /action approve устаревшей ревизии: код %d, ожидался 409", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("тело 409 = %q, ожидалось пустое", rec.Body.String())
	}
}

func TestReject(t *testing.T) {
	f := newServerFixture(t, authEnv())
	sid := f.login(t, testPassword)
	rec := f.post(t, "/action", map[string]any{"id": 1, "rev": 1, "action": "reject"}, map[string]string{"Cookie": sid})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /action reject: код %d, тело %q", rec.Code, rec.Body.String())
	}
	post := statePost(t, f, sid, 1)
	if post["state"] != "rejected" || numInt(t, post["rev"]) != 2 {
		t.Errorf("после reject: state=%v rev=%v, ожидались rejected и 2", post["state"], post["rev"])
	}
	rec = f.post(t, "/action", approveBody(exampleData(t, f), 1, 2), map[string]string{"Cookie": sid})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /action approve отклонённого поста: код %d, ожидался 400", rec.Code)
	}
}

func TestCancel(t *testing.T) {
	f := newServerFixture(t, authEnv())
	sid := f.login(t, testPassword)
	if rec := f.post(t, "/action", approveBody(exampleData(t, f), 1, 1), map[string]string{"Cookie": sid}); rec.Code != http.StatusOK {
		t.Fatalf("POST /action approve: код %d, тело %q", rec.Code, rec.Body.String())
	}
	rec := f.post(t, "/action", map[string]any{"id": 1, "rev": 2, "action": "cancel"}, map[string]string{"Cookie": sid})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /action cancel: код %d, тело %q", rec.Code, rec.Body.String())
	}
	f.app.dispatchOnce(context.Background())
	post := statePost(t, f, sid, 1)
	if post["state"] != "review" {
		t.Errorf("state после cancel+dispatch = %v, ожидалось review", post["state"])
	}
	if numInt(t, post["rev"]) != 3 {
		t.Errorf("rev = %v, ожидалось 3", post["rev"])
	}
}

func TestContext(t *testing.T) {
	f := newServerFixture(t, authEnv())
	sid := f.login(t, testPassword)
	if rec := f.post(t, "/action", approveBody(exampleData(t, f), 1, 1), map[string]string{"Cookie": sid}); rec.Code != http.StatusOK {
		t.Fatalf("POST /action approve: код %d, тело %q", rec.Code, rec.Body.String())
	}
	f.env["LIVE"] = "1"
	f.app.dispatchOnce(context.Background())
	post := statePost(t, f, sid, 1)
	if post["state"] != "review" {
		t.Errorf("state после смены контекста = %v, ожидалось review", post["state"])
	}
	if targets, ok := post["targets"].(map[string]any); !ok || len(targets) != 0 {
		t.Errorf("targets = %v, ожидался {}", post["targets"])
	}
	if post["due"] != nil {
		t.Errorf("due = %v, ожидался nil", post["due"])
	}
}

func TestUncertain(t *testing.T) {
	env := map[string]string{
		"HUB_PASSWORD": testPassword, "LIVE": "1", "TG_BOT": "fake", "TG_CHANNEL": "fake",
	}
	f := newServerFixture(t, env)
	sid := f.login(t, testPassword)
	calls := 0
	f.app.publishFn = func(ctx context.Context, net string, data map[string]any) (string, error) {
		calls++
		if net != "tg" {
			t.Errorf("publish net = %q, ожидался tg", net)
		}
		return "", errors.New("timeout")
	}
	notified := ""
	f.app.notifyFn = func(ctx context.Context, text string) { notified = text }
	if rec := f.post(t, "/action", approveBody(exampleData(t, f), 1, 1), map[string]string{"Cookie": sid}); rec.Code != http.StatusOK {
		t.Fatalf("POST /action approve: код %d, тело %q", rec.Code, rec.Body.String())
	}
	ctx := context.Background()
	f.app.dispatchOnce(ctx)
	f.app.dispatchOnce(ctx)
	if calls != 1 {
		t.Errorf("publish вызван %d раз, ожидался 1", calls)
	}
	post := statePost(t, f, sid, 1)
	if post["state"] != "unknown" {
		t.Errorf("state = %v, ожидалось unknown", post["state"])
	}
	targets, _ := post["targets"].(map[string]any)
	if got := targets["tg"]; got != "unknown" {
		t.Errorf("targets[tg] = %v, ожидалось unknown", got)
	}
	if want := `Выпуск 1 · unknown · {"tg": "unknown"}`; notified != want {
		t.Errorf("notify = %q, ожидалось %q", notified, want)
	}
}

func TestMediaAccess(t *testing.T) {
	env := map[string]string{"HUB_PASSWORD": testPassword, "LIVE": "1"}
	f := newServerFixture(t, env)
	name := strings.Repeat("a", 32) + ".jpg"
	writeMedia(t, f, name, []byte("test"))
	exp := f.now.Unix() + 50
	link := "/delivery/" + strconv.FormatInt(exp, 10) + "/" + ticket(testPassword, name, exp) + "/" + name
	rec := f.get(t, link, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET delivery по билету: код %d, тело %q", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != "test" {
		t.Errorf("тело delivery = %q, ожидалось test", rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "image/jpeg" {
		t.Errorf("Content-Type = %q, ожидался image/jpeg", got)
	}
	bad := strings.Replace(link, name, strings.Repeat("b", 32)+".jpg", 1)
	if rec := f.get(t, bad, nil); rec.Code != http.StatusForbidden {
		t.Errorf("GET delivery с чужим именем: код %d, ожидался 403", rec.Code)
	}
	if rec := f.get(t, "/media/"+name, nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("GET /media без сессии: код %d, ожидался 401", rec.Code)
	}
	sid := f.login(t, testPassword)
	if rec := f.get(t, "/media/"+name, map[string]string{"Cookie": sid}); rec.Code != http.StatusOK || rec.Body.String() != "test" {
		t.Errorf("GET /media с сессией: код %d тело %q, ожидались 200 и test", rec.Code, rec.Body.String())
	}
	// Просроченный билет и LIVE=0 → 403.
	expired := f.now.Unix() - 1
	expiredLink := "/delivery/" + strconv.FormatInt(expired, 10) + "/" + ticket(testPassword, name, expired) + "/" + name
	if rec := f.get(t, expiredLink, nil); rec.Code != http.StatusForbidden {
		t.Errorf("GET delivery просроченный: код %d, ожидался 403", rec.Code)
	}
	f.env["LIVE"] = "0"
	if rec := f.get(t, link, nil); rec.Code != http.StatusForbidden {
		t.Errorf("GET delivery при LIVE=0: код %d, ожидался 403", rec.Code)
	}
}

func TestMediaChanges(t *testing.T) {
	f := newServerFixture(t, authEnv())
	sid := f.login(t, testPassword)
	if id := insertPost(t, f.app, "media", "review", 1, `{"files":["a.jpg","b.jpg"],"ig":"photo"}`); id != 2 {
		t.Fatalf("id медиа-поста = %d, ожидался 2", id)
	}
	req := map[string]any{"id": 2, "rev": 1, "action": "save", "files": []any{"c.jpg"}, "copy": map[string]any{"ig": "caption"}}
	if rec := f.post(t, "/action", req, map[string]string{"Cookie": sid}); rec.Code != http.StatusBadRequest {
		t.Fatalf("save с чужим файлом: код %d, ожидался 400", rec.Code)
	}
	req["files"] = []any{"b.jpg"}
	if rec := f.post(t, "/action", req, map[string]string{"Cookie": sid}); rec.Code != http.StatusOK {
		t.Fatalf("save с files=[b.jpg]: код %d, тело %q", rec.Code, rec.Body.String())
	}
	post := statePost(t, f, sid, 2)
	data, _ := post["data"].(map[string]any)
	files, _ := data["files"].([]any)
	if len(files) != 1 || files[0] != "b.jpg" {
		t.Errorf("data.files = %v, ожидалось [b.jpg]", data["files"])
	}
	if data["ig"] != "caption" {
		t.Errorf("data.ig = %v, ожидалось caption", data["ig"])
	}
}

func TestRevisionBoundExport(t *testing.T) {
	f := newServerFixture(t, authEnv())
	sid := f.login(t, testPassword)
	if id := insertPost(t, f.app, "media", "review", 1, `{"files":["a.jpg","b.jpg"],"ig":"old"}`); id != 2 {
		t.Fatalf("id медиа-поста = %d, ожидался 2", id)
	}
	writeMedia(t, f, "b.jpg", []byte("selected"))
	req := map[string]any{"id": 2, "rev": 1, "action": "save", "files": []any{"b.jpg"}, "copy": map[string]any{"ig": "new"}}
	if rec := f.post(t, "/action", req, map[string]string{"Cookie": sid}); rec.Code != http.StatusOK {
		t.Fatalf("POST /action save: код %d, тело %q", rec.Code, rec.Body.String())
	}
	for _, suffix := range []string{"", "?rev=1"} {
		rec := f.get(t, "/export/2"+suffix, map[string]string{"Cookie": sid})
		if rec.Code != http.StatusConflict {
			t.Fatalf("GET /export/2%s: код %d, ожидался 409", suffix, rec.Code)
		}
		if got := rec.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
			t.Errorf("Content-Type 409 = %q, ожидался text/plain; charset=utf-8", got)
		}
		if got := rec.Body.String(); got != "Версия изменилась. Откройте материал заново." {
			t.Errorf("тело 409 = %q", got)
		}
	}
	rec := f.get(t, "/export/2?rev=2", map[string]string{"Cookie": sid})
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /export/2?rev=2: код %d, тело %q", rec.Code, rec.Body.String())
	}
	names, contents := unzipBody(t, rec.Body.Bytes())
	if len(names) != 2 || names[0] != "1.jpg" || names[1] != "ig.txt" {
		t.Fatalf("имена в zip = %v, ожидались [1.jpg ig.txt]", names)
	}
	if string(contents["1.jpg"]) != "selected" {
		t.Errorf("1.jpg = %q, ожидалось selected", contents["1.jpg"])
	}
	if string(contents["ig.txt"]) != "new" {
		t.Errorf("ig.txt = %q, ожидалось new", contents["ig.txt"])
	}
}

func TestDownload(t *testing.T) {
	f := newServerFixture(t, authEnv())
	if rec := f.get(t, "/export/1", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("GET /export/1 без сессии: код %d, ожидался 401", rec.Code)
	}
	sid := f.login(t, testPassword)
	rec := f.get(t, "/export/1?rev=1", map[string]string{"Cookie": sid})
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /export/1?rev=1: код %d, тело %q", rec.Code, rec.Body.String())
	}
	names, contents := unzipBody(t, rec.Body.Bytes())
	want := map[string]bool{"tg.txt": true, "li.txt": true, "x.txt": true}
	if len(names) != len(want) {
		t.Fatalf("имена в zip = %v, ожидалось %v", names, want)
	}
	for _, name := range names {
		if !want[name] {
			t.Errorf("лишний файл в zip: %q", name)
		}
	}
	if string(contents["tg.txt"]) != "Текст для телеграма" {
		t.Errorf("tg.txt = %q", contents["tg.txt"])
	}
	if got := rec.Header().Get("Content-Disposition"); got != `attachment; filename="post-1.zip"` {
		t.Errorf("Content-Disposition = %q", got)
	}
}

func TestJob(t *testing.T) {
	f := newServerFixture(t, authEnv())
	sid := f.login(t, testPassword)
	gen := map[string]any{"action": "generate", "kind": "research", "note": " /win demo "}
	if rec := f.post(t, "/action", gen, map[string]string{"Cookie": sid}); rec.Code != http.StatusOK {
		t.Fatalf("POST /action generate: код %d, тело %q", rec.Code, rec.Body.String())
	}
	example := exampleData(t, f)
	calls := 0
	var gotNote string
	var gotHistory []string
	f.app.researchFn = func(ctx context.Context, note string, history []string) (map[string]any, error) {
		calls++
		gotNote = note
		gotHistory = history
		return example, nil
	}
	notified := ""
	f.app.notifyFn = func(ctx context.Context, text string) { notified = text }
	ctx := context.Background()
	f.app.generateOnce(ctx)
	f.app.generateOnce(ctx)
	if want := "Черновики готовы · research"; notified != want {
		t.Errorf("notify = %q, ожидалось %q", notified, want)
	}
	state := f.getState(t, sid, "")
	posts, _ := state["posts"].([]any)
	if len(posts) != 2 {
		t.Fatalf("постов %d, ожидалось 2", len(posts))
	}
	if calls != 1 {
		t.Errorf("research вызван %d раз, ожидался 1", calls)
	}
	if gotNote != "/win demo" {
		t.Errorf("note research = %q, ожидалось /win demo", gotNote)
	}
	if len(gotHistory) != 1 || gotHistory[0] != "https://example.test/a" {
		t.Errorf("history = %v, ожидалось [https://example.test/a]", gotHistory)
	}
	jobs := stateJobList(t, state)
	if len(jobs) != 1 {
		t.Fatalf("jobs = %d, ожидалась 1", len(jobs))
	}
	if jobs[0]["status"] != "done" || jobs[0]["kind"] != "research" || jobs[0]["note"] != "/win demo" {
		t.Errorf("job = %v, ожидались status=done kind=research note=/win demo", jobs[0])
	}
}

func TestContextHashAndTicket(t *testing.T) {
	// Значения посчитаны CPython по hub/jobs.py::context и hub/publish.py::ticket:
	// отсутствующие переменные окружения дают null (os.getenv → None).
	env := map[string]string{
		"HUB_PASSWORD": testPassword, "LIVE": "0",
		"TG_BOT": `bot"x`, "TG_CHANNEL": "chan", "PUBLIC_URL": "https://studio.example", "X_TOKEN": "x",
	}
	f := newServerFixture(t, env)
	if got, want := f.app.contextHash(), "c7c2b02313c3211cbf287bb752026c5247ab9071899211288834614d06a94161"; got != want {
		t.Errorf("contextHash = %s, ожидалось %s", got, want)
	}
	name := strings.Repeat("a", 32) + ".jpg"
	if got, want := ticket(testPassword, name, 1798190400), "5ccf27400d41286e16dcb1450ee25391dbc07c8763d64626de6a760f9be4bc27"; got != want {
		t.Errorf("ticket = %s, ожидалось %s", got, want)
	}
	// Явно заданная пустая переменная отличается от отсутствующей ("" ↔ null).
	f2 := newServerFixture(t, env, func(cfg *Config) {
		base := cfg.Env
		cfg.LookupEnv = func(key string) (string, bool) {
			if key == "LI_TOKEN" {
				return "", true
			}
			value := base(key)
			return value, value != ""
		}
	})
	if got, want := f2.app.contextHash(), "653c620d12f8de08967e2b85e4a45d960cd3adff1c6958e06b135cef5055acb1"; got != want {
		t.Errorf("contextHash с пустой LI_TOKEN = %s, ожидалось %s", got, want)
	}
	// Экранирование кавычек/переводов строк/обратного слэша и кириллица.
	envFull := map[string]string{
		"HUB_PASSWORD": testPassword, "LIVE": "1",
		"TG_BOT": "бoт\n\\\"", "TG_CHANNEL": "@канал", "PUBLIC_URL": "https://studio.example",
		"X_TOKEN": "x	", "LI_TOKEN": "l", "LI_PERSON": "p", "IG_TOKEN": "i", "IG_ACCOUNT": "a",
	}
	f3 := newServerFixture(t, envFull)
	if got, want := f3.app.contextHash(), "d1e98f2b77896ea2281d25880b7ccca4319a0da372698f1e1f9873cd3fc58df2"; got != want {
		t.Errorf("contextHash с экранированием = %s, ожидалось %s", got, want)
	}
}

// --- новые тесты Task 9 ---

func TestDueWindow(t *testing.T) {
	f := newServerFixture(t, authEnv())
	sid := f.login(t, testPassword)
	example := exampleData(t, f)
	now := f.app.nowSec()
	fail := []float64{now - 121, now + 31536001}
	for _, due := range fail {
		body := approveBody(example, 1, 1)
		body["due"] = due
		rec := f.post(t, "/action", body, map[string]string{"Cookie": sid})
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("approve due=now%+g: код %d, ожидался 400", due-now, rec.Code)
		}
		if rec.Body.Len() != 0 {
			t.Errorf("тело 400 = %q, ожидалось пустое", rec.Body.String())
		}
		post := statePost(t, f, sid, 1)
		if post["state"] != "review" || numInt(t, post["rev"]) != 1 {
			t.Fatalf("после отказа due=now%+g: state=%v rev=%v, ожидались review и 1", due-now, post["state"], post["rev"])
		}
	}
	ok := []float64{now, now + 3600}
	rev := int64(1)
	for i, due := range ok {
		body := approveBody(example, 1, rev)
		body["due"] = due
		rec := f.post(t, "/action", body, map[string]string{"Cookie": sid})
		if rec.Code != http.StatusOK {
			t.Fatalf("approve due=now%+g: код %d, тело %q", due-now, rec.Code, rec.Body.String())
		}
		post := statePost(t, f, sid, 1)
		if post["state"] != "scheduled" {
			t.Fatalf("после due=now%+g state = %v, ожидалось scheduled", due-now, post["state"])
		}
		number, isNumber := post["due"].(json.Number)
		if !isNumber {
			t.Fatalf("due в ответе не число: %T", post["due"])
		}
		stored, err := number.Float64()
		if err != nil || stored != due {
			t.Errorf("stored due = %v (err %v), ожидалось %v", stored, err, due)
		}
		rev++
		if i < len(ok)-1 {
			cancel := map[string]any{"id": 1, "rev": rev, "action": "cancel"}
			if rec := f.post(t, "/action", cancel, map[string]string{"Cookie": sid}); rec.Code != http.StatusOK {
				t.Fatalf("POST /action cancel: код %d, тело %q", rec.Code, rec.Body.String())
			}
			rev++
		}
	}
}

func TestMediaRange(t *testing.T) {
	f := newServerFixture(t, authEnv())
	sid := f.login(t, testPassword)
	name := strings.Repeat("c", 32) + ".jpg"
	content := []byte(strings.Repeat("0123456789", 10))
	writeMedia(t, f, name, content)
	cookie := map[string]string{"Cookie": sid}

	rec := f.get(t, "/media/"+name, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /media: код %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Length"); got != "100" {
		t.Errorf("Content-Length = %q, ожидалось 100", got)
	}
	if got := rec.Header().Get("Accept-Ranges"); got != "bytes" {
		t.Errorf("Accept-Ranges = %q, ожидалось bytes", got)
	}
	if rec.Header().Get("Content-Range") != "" {
		t.Errorf("Content-Range без Range = %q, ожидалось пусто", rec.Header().Get("Content-Range"))
	}
	if !bytes.Equal(rec.Body.Bytes(), content) {
		t.Errorf("тело 200 не совпало с файлом")
	}

	rec = f.get(t, "/media/"+name, map[string]string{"Cookie": sid, "Range": "bytes=0-9"})
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("Range bytes=0-9: код %d, ожидался 206", rec.Code)
	}
	if got := rec.Header().Get("Content-Range"); got != "bytes 0-9/100" {
		t.Errorf("Content-Range = %q, ожидалось bytes 0-9/100", got)
	}
	if got := rec.Header().Get("Content-Length"); got != "10" {
		t.Errorf("Content-Length = %q, ожидалось 10", got)
	}
	if rec.Body.String() != "0123456789" {
		t.Errorf("тело 206 = %q, ожидалось 0123456789", rec.Body.String())
	}

	rec = f.get(t, "/media/"+name, map[string]string{"Cookie": sid, "Range": "bytes=90-"})
	if rec.Code != http.StatusPartialContent || rec.Header().Get("Content-Range") != "bytes 90-99/100" || rec.Body.Len() != 10 {
		t.Errorf("Range bytes=90-: код %d, Content-Range %q, тело %d", rec.Code, rec.Header().Get("Content-Range"), rec.Body.Len())
	}

	rec = f.get(t, "/media/"+name, map[string]string{"Cookie": sid, "Range": "bytes=50-60"})
	if rec.Code != http.StatusPartialContent || rec.Body.String() != string(content[50:61]) {
		t.Errorf("Range bytes=50-60: код %d, тело %q", rec.Code, rec.Body.String())
	}

	rec = f.get(t, "/media/"+name, map[string]string{"Cookie": sid, "Range": "bytes=999999999-"})
	if rec.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("Range bytes=999999999-: код %d, ожидался 416", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("тело 416 = %q, ожидалось пустое", rec.Body.String())
	}
	if got := rec.Header().Get("Accept-Ranges"); got != "bytes" {
		t.Errorf("Accept-Ranges 416 = %q, ожидалось bytes", got)
	}

	rec = f.get(t, "/media/"+name, map[string]string{"Cookie": sid, "Range": "bytes=abc"})
	if rec.Code != http.StatusOK || rec.Body.Len() != 100 {
		t.Errorf("Range bytes=abc: код %d, тело %d, ожидались 200 и 100", rec.Code, rec.Body.Len())
	}

	// mp4 → video/mp4; отсутствующий файл → 404 (в т.ч. без каталога media).
	mp4 := strings.Repeat("d", 32) + ".mp4"
	writeMedia(t, f, mp4, []byte("vid"))
	rec = f.get(t, "/media/"+mp4, cookie)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "video/mp4" {
		t.Errorf("mp4: код %d, Content-Type %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if rec := f.get(t, "/media/"+strings.Repeat("e", 32)+".jpg", cookie); rec.Code != http.StatusNotFound {
		t.Errorf("GET отсутствующего медиа: код %d, ожидался 404", rec.Code)
	}
	if err := os.RemoveAll(filepath.Join(f.dir, "media")); err != nil {
		t.Fatalf("remove media: %v", err)
	}
	if rec := f.get(t, "/media/"+name, cookie); rec.Code != http.StatusNotFound {
		t.Errorf("GET медиа без каталога: код %d, ожидался 404", rec.Code)
	}
}

func TestExportZipContentLength(t *testing.T) {
	f := newServerFixture(t, authEnv())
	sid := f.login(t, testPassword)
	id := insertPost(t, f.app, "media", "review", 1, `{"files":["photo.jpg"],"tg":"Текст поста","ig":"Кадр"}`)
	photo := []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 'J', 'F', 'I', 'F'}
	writeMedia(t, f, "photo.jpg", photo)
	rec := f.get(t, "/export/"+strconv.FormatInt(id, 10)+"?rev=1", map[string]string{"Cookie": sid})
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /export: код %d, тело %q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/zip" {
		t.Errorf("Content-Type = %q, ожидался application/zip", got)
	}
	if got := rec.Header().Get("Content-Disposition"); got != `attachment; filename="post-2.zip"` {
		t.Errorf("Content-Disposition = %q", got)
	}
	if got, want := rec.Header().Get("Content-Length"), strconv.Itoa(rec.Body.Len()); got != want {
		t.Errorf("Content-Length = %q, ожидалось %q (длина тела)", got, want)
	}
	names, contents := unzipBody(t, rec.Body.Bytes())
	if len(names) != 3 || names[0] != "1.jpg" || names[1] != "tg.txt" || names[2] != "ig.txt" {
		t.Fatalf("имена в zip = %v, ожидались [1.jpg tg.txt ig.txt]", names)
	}
	if !bytes.Equal(contents["1.jpg"], photo) {
		t.Errorf("1.jpg не совпал с файлом")
	}
	if string(contents["tg.txt"]) != "Текст поста" || string(contents["ig.txt"]) != "Кадр" {
		t.Errorf("txt в zip = %q / %q", contents["tg.txt"], contents["ig.txt"])
	}
	// HEAD отдаёт тот же Content-Length без тела.
	headReq := httptest.NewRequest(http.MethodHead, "/export/"+strconv.FormatInt(id, 10)+"?rev=1", nil)
	headReq.Header.Set("Cookie", sid)
	head := f.do(t, headReq)
	if head.Code != http.StatusOK {
		t.Fatalf("HEAD /export: код %d", head.Code)
	}
	if head.Body.Len() != 0 {
		t.Errorf("HEAD /export: тело = %d байт, ожидалось пусто", head.Body.Len())
	}
	if got := head.Header().Get("Content-Length"); got != strconv.Itoa(rec.Body.Len()) {
		t.Errorf("HEAD Content-Length = %q, ожидалось %d", got, rec.Body.Len())
	}
	// Отсутствующий файл медиа → 404.
	missing := insertPost(t, f.app, "media", "review", 1, `{"files":["nope.jpg"],"ig":"x"}`)
	if rec := f.get(t, "/export/"+strconv.FormatInt(missing, 10)+"?rev=1", map[string]string{"Cookie": sid}); rec.Code != http.StatusNotFound {
		t.Errorf("GET /export с отсутствующим файлом: код %d, ожидался 404", rec.Code)
	}
	// Битая ревизия → 400.
	if rec := f.get(t, "/export/"+strconv.FormatInt(id, 10)+"?rev=abc", map[string]string{"Cookie": sid}); rec.Code != http.StatusBadRequest {
		t.Errorf("GET /export?rev=abc: код %d, ожидался 400", rec.Code)
	}
}

func TestEnqueueDedup(t *testing.T) {
	f := newServerFixture(t, authEnv())
	sid := f.login(t, testPassword)
	cookie := map[string]string{"Cookie": sid}
	generate := func(kind, note string) int {
		rec := f.post(t, "/action", map[string]any{"action": "generate", "kind": kind, "note": note}, cookie)
		return rec.Code
	}
	if code := generate("research", "/paper тема"); code != http.StatusOK {
		t.Fatalf("generate research: код %d", code)
	}
	if code := generate("research", " /paper тема "); code != http.StatusOK {
		t.Fatalf("generate дубля research: код %d", code)
	}
	if code := generate("research", "/win другой"); code != http.StatusOK {
		t.Fatalf("generate research 2: код %d", code)
	}
	if code := generate("media", "первое"); code != http.StatusOK {
		t.Fatalf("generate media: код %d", code)
	}
	if code := generate("media", "второе"); code != http.StatusOK {
		t.Fatalf("generate media 2: код %d", code)
	}
	state := f.getState(t, sid, "")
	jobs := stateJobList(t, state)
	if len(jobs) != 3 {
		t.Fatalf("jobs = %d, ожидалось 3: %v", len(jobs), jobs)
	}
	counts := map[string]int{}
	for _, job := range jobs {
		kind, _ := job["kind"].(string)
		counts[kind]++
		if job["status"] != "queued" {
			t.Errorf("job %v: status = %v, ожидался queued", job, job["status"])
		}
	}
	if counts["research"] != 2 || counts["media"] != 1 {
		t.Errorf("счётчики jobs = %v, ожидались research=2 media=1", counts)
	}
	// note у media сохраняется от первого запроса.
	foundMedia := false
	for _, job := range jobs {
		if job["kind"] == "media" {
			foundMedia = true
			if job["note"] != "первое" {
				t.Errorf("note media-задания = %v, ожидалось первое", job["note"])
			}
		}
	}
	if !foundMedia {
		t.Errorf("media-задание не найдено")
	}
	if code := generate("video", "x"); code != http.StatusBadRequest {
		t.Errorf("generate kind=video: код %d, ожидался 400", code)
	}
	if rec := f.post(t, "/action", map[string]any{"action": "generate"}, cookie); rec.Code != http.StatusBadRequest {
		t.Errorf("generate без kind: код %d, ожидался 400", rec.Code)
	}
}

func TestSlotAndSettings(t *testing.T) {
	f := newServerFixture(t, authEnv())
	sid := f.login(t, testPassword)
	cookie := map[string]string{"Cookie": sid}

	// slot: неверное «previous» → 409 stale, успешная смена сохраняется.
	slot := map[string]any{"action": "slot", "kind": "research", "slot": []any{2, 15}, "previous": []any{1, 10}}
	if rec := f.post(t, "/action", slot, cookie); rec.Code != http.StatusOK {
		t.Fatalf("slot: код %d, тело %q", rec.Code, rec.Body.String())
	}
	state := f.getState(t, sid, "")
	assertSlot := func(key string, wantDay, wantHour int64) {
		t.Helper()
		s, ok := state[key].([]any)
		if !ok || len(s) != 2 || numInt(t, s[0]) != wantDay || numInt(t, s[1]) != wantHour {
			t.Errorf("%s = %v, ожидалось [%d %d]", key, state[key], wantDay, wantHour)
		}
	}
	assertSlot("research", 2, 15)
	if rec := f.post(t, "/action", slot, cookie); rec.Code != http.StatusConflict {
		t.Errorf("slot с устаревшим previous: код %d, ожидался 409", rec.Code)
	}
	// slot с актуальным previous и кривыми значениями
	badSlots := []map[string]any{
		{"action": "slot", "kind": "research", "slot": []any{8, 0}, "previous": []any{2, 15}},
		{"action": "slot", "kind": "research", "slot": []any{true, 10}, "previous": []any{2, 15}},
		{"action": "slot", "kind": "research", "slot": []any{1.5, 10}, "previous": []any{2, 15}},
		{"action": "slot", "kind": "research", "slot": []any{1}, "previous": []any{2, 15}},
		{"action": "slot", "kind": "video", "slot": []any{1, 10}, "previous": []any{2, 15}},
		{"action": "slot", "kind": "research", "slot": []any{1, 10}},
	}
	for i, body := range badSlots {
		if rec := f.post(t, "/action", body, cookie); rec.Code != http.StatusBadRequest {
			t.Errorf("slot #%d: код %d, ожидался 400 (тело %v)", i, rec.Code, body)
		}
	}
	// slot с актуальным previous меняет значение
	slot2 := map[string]any{"action": "slot", "kind": "research", "slot": []any{3, 9}, "previous": []any{2, 15}}
	if rec := f.post(t, "/action", slot2, cookie); rec.Code != http.StatusOK {
		t.Fatalf("slot2: код %d, тело %q", rec.Code, rec.Body.String())
	}
	// settings: слоты и ссылки
	settings := map[string]any{
		"action": "settings", "research": []any{4, 11}, "media": []any{5, 12},
		"links": []any{[]any{"Immich", "https://immich.example"}, []any{"X", "http://x.example/path"}},
	}
	if rec := f.post(t, "/action", settings, cookie); rec.Code != http.StatusOK {
		t.Fatalf("settings: код %d, тело %q", rec.Code, rec.Body.String())
	}
	state = f.getState(t, sid, "")
	assertSlot("research", 4, 11)
	assertSlot("media", 5, 12)
	links := state["links"].([]any)
	if len(links) != 2 {
		t.Fatalf("links = %v, ожидалось 2", links)
	}
	firstLink := links[0].([]any)
	if firstLink[0] != "Immich" || firstLink[1] != "https://immich.example" {
		t.Errorf("links[0] = %v", firstLink)
	}
	badSettings := []map[string]any{
		{"action": "settings", "research": []any{0, 0}, "media": []any{5, 12}, "links": []any{[]any{"A", "ftp://bad"}}},
		{"action": "settings", "research": []any{0, 0}, "media": []any{5, 12}, "links": []any{[]any{" ", "https://ok.example"}}},
		{"action": "settings", "research": []any{0, 0}, "media": []any{5, 12}, "links": []any{[]any{"A", "https://bad url"}}},
		{"action": "settings", "research": []any{8, 0}, "media": []any{5, 12}, "links": []any{}},
		{"action": "settings", "research": []any{0, 0}, "media": []any{5, 12}},
	}
	for i, body := range badSettings {
		if rec := f.post(t, "/action", body, cookie); rec.Code != http.StatusBadRequest {
			t.Errorf("settings #%d: код %d, ожидался 400", i, rec.Code)
		}
	}
	tooMany := make([]any, 51)
	for i := range tooMany {
		tooMany[i] = []any{"n", "https://ok.example"}
	}
	if rec := f.post(t, "/action", map[string]any{"action": "settings", "research": []any{0, 0}, "media": []any{1, 1}, "links": tooMany}, cookie); rec.Code != http.StatusBadRequest {
		t.Errorf("settings 51 ссылка: код %d, ожидался 400", rec.Code)
	}
	// настройки не изменились после ошибок
	state = f.getState(t, sid, "")
	assertSlot("research", 4, 11)
	assertSlot("media", 5, 12)
}

func TestRetryAndTransitions(t *testing.T) {
	f := newServerFixture(t, authEnv())
	sid := f.login(t, testPassword)
	cookie := map[string]string{"Cookie": sid}

	// retry: queued/done/running → 400, сбой → новая задача с тем же note.
	if rec := f.post(t, "/action", map[string]any{"action": "generate", "kind": "research", "note": "/paper a"}, cookie); rec.Code != http.StatusOK {
		t.Fatalf("generate: код %d", rec.Code)
	}
	if rec := f.post(t, "/action", map[string]any{"action": "retry", "id": 1}, cookie); rec.Code != http.StatusBadRequest {
		t.Errorf("retry queued: код %d, ожидался 400", rec.Code)
	}
	execSQL(t, f.app, "update jobs set status='Сбой' where id=1")
	if rec := f.post(t, "/action", map[string]any{"action": "retry", "id": 1}, cookie); rec.Code != http.StatusOK {
		t.Fatalf("retry сбойной задачи: код %d, тело %q", rec.Code, rec.Body.String())
	}
	jobs := stateJobList(t, f.getState(t, sid, ""))
	if len(jobs) != 2 {
		t.Fatalf("jobs после retry = %d, ожидалось 2", len(jobs))
	}
	if jobs[0]["status"] != "queued" || jobs[0]["note"] != "/paper a" || jobs[0]["kind"] != "research" {
		t.Errorf("новая задача = %v", jobs[0])
	}
	if rec := f.post(t, "/action", map[string]any{"action": "retry", "id": 99}, cookie); rec.Code != http.StatusBadRequest {
		t.Errorf("retry несуществующей задачи: код %d, ожидался 400", rec.Code)
	}
	if rec := f.post(t, "/action", map[string]any{"action": "retry"}, cookie); rec.Code != http.StatusBadRequest {
		t.Errorf("retry без id: код %d, ожидался 400", rec.Code)
	}

	// resolve unknown сохраняет targets и не меняет due на число.
	unknown := insertPost(t, f.app, "media", "unknown", 1, `{"files":[],"ig":"x"}`)
	execSQL(t, f.app, "update posts set targets='{\"tg\":\"unknown\"}' where id=?", unknown)
	rec := f.post(t, "/action", map[string]any{"action": "resolve", "id": unknown, "rev": 1}, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("resolve: код %d, тело %q", rec.Code, rec.Body.String())
	}
	post := statePost(t, f, sid, unknown)
	if post["state"] != "checked" {
		t.Errorf("state после resolve = %v, ожидалось checked", post["state"])
	}
	targets, _ := post["targets"].(map[string]any)
	if targets["tg"] != "unknown" {
		t.Errorf("targets после resolve = %v, ожидалось tg=unknown", post["targets"])
	}
	if post["due"] != nil {
		t.Errorf("due после resolve = %v, ожидался nil", post["due"])
	}

	// restore rejected → review; exported review → exported; повторный reject rejected → 400.
	execSQL(t, f.app, "update posts set state='rejected', rev=5 where id=1")
	if rec := f.post(t, "/action", map[string]any{"action": "restore", "id": 1, "rev": 5}, cookie); rec.Code != http.StatusOK {
		t.Fatalf("restore: код %d, тело %q", rec.Code, rec.Body.String())
	}
	if post := statePost(t, f, sid, 1); post["state"] != "review" {
		t.Errorf("state после restore = %v, ожидалось review", post["state"])
	}
	if rec := f.post(t, "/action", map[string]any{"action": "exported", "id": 1, "rev": 6}, cookie); rec.Code != http.StatusOK {
		t.Fatalf("exported: код %d, тело %q", rec.Code, rec.Body.String())
	}
	if post := statePost(t, f, sid, 1); post["state"] != "exported" {
		t.Errorf("state после exported = %v, ожидалось exported", post["state"])
	}
	if rec := f.post(t, "/action", map[string]any{"action": "reject", "id": 1, "rev": 7}, cookie); rec.Code != http.StatusBadRequest {
		t.Errorf("reject exported: код %d, ожидался 400", rec.Code)
	}

	// approve без targets / с неизвестной сетью / с лишним полем copy → 400.
	example := exampleData(t, f)
	execSQL(t, f.app, "update posts set state='review', rev=10 where id=1")
	if rec := f.post(t, "/action", map[string]any{"id": 1, "rev": 10}, cookie); rec.Code != http.StatusBadRequest {
		t.Errorf("action без поля action: код %d, ожидался 400", rec.Code)
	}
	for _, mutate := range []func(map[string]any){
		func(b map[string]any) { b["targets"] = []any{} },
		func(b map[string]any) { b["targets"] = []any{"vk"} },
		func(b map[string]any) { delete(b["copy"].(map[string]any), "tg") },
	} {
		body := approveBody(example, 1, 10)
		mutate(body)
		if rec := f.post(t, "/action", body, cookie); rec.Code != http.StatusBadRequest {
			t.Errorf("approve %v: код %d, ожидался 400", body["targets"], rec.Code)
		}
	}
	// LIVE=1 без настроек → credentials → 400.
	body := approveBody(example, 1, 10)
	f.env["LIVE"] = "1"
	if rec := f.post(t, "/action", body, cookie); rec.Code != http.StatusBadRequest {
		t.Errorf("approve при LIVE=1 без credentials: код %d, ожидался 400", rec.Code)
	}
	f.env["LIVE"] = "0"
	if rec := f.post(t, "/action", body, cookie); rec.Code != http.StatusOK {
		t.Errorf("approve после снятия LIVE=1: код %d, тело %q", rec.Code, rec.Body.String())
	}
}

func TestDispatchLate(t *testing.T) {
	f := newServerFixture(t, authEnv())
	sid := f.login(t, testPassword)
	if rec := f.post(t, "/action", approveBody(exampleData(t, f), 1, 1), map[string]string{"Cookie": sid}); rec.Code != http.StatusOK {
		t.Fatalf("POST /action approve: код %d, тело %q", rec.Code, rec.Body.String())
	}
	// approve поставил due=now; сдвигаем часы на 1801 с → опоздание > 1800 с → review.
	*f.now = f.now.Add(1801 * time.Second)
	f.app.dispatchOnce(context.Background())
	post := statePost(t, f, sid, 1)
	if post["state"] != "review" {
		t.Errorf("state после опоздания >1800с = %v, ожидалось review", post["state"])
	}
	// ровно 1800 с — ещё публикуется (LIVE=0 → test).
	if rec := f.post(t, "/action", approveBody(exampleData(t, f), 1, 3), map[string]string{"Cookie": sid}); rec.Code != http.StatusOK {
		t.Fatalf("повторный approve: код %d, тело %q", rec.Code, rec.Body.String())
	}
	*f.now = f.now.Add(1800 * time.Second)
	f.app.dispatchOnce(context.Background())
	post = statePost(t, f, sid, 1)
	if post["state"] != "test" {
		t.Errorf("state при опоздании 1800с = %v, ожидалось test", post["state"])
	}
}

func TestLoopRunsAndCancels(t *testing.T) {
	f := newServerFixture(t, authEnv())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := make(chan struct{}, 4)
	done := make(chan struct{})
	go func() {
		f.app.loop(ctx, 5*time.Millisecond, func(context.Context) error {
			calls <- struct{}{}
			return errors.New("boom") // ошибка логируется, цикл продолжается
		})
		close(done)
	}()
	for i := 0; i < 2; i++ {
		select {
		case <-calls:
		case <-time.After(2 * time.Second):
			t.Fatal("loop не вызвал fn")
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("loop не завершился после отмены контекста")
	}
}

func TestServiceTokenActionRoutes(t *testing.T) {
	f := newServerFixture(t, authEnv())
	token := strings.Repeat("s", 64)
	f.env["STUDIO_SERVICE_TOKEN"] = token
	auth := map[string]string{"Authorization": "Bearer " + token}
	example := exampleData(t, f)
	save := approveBody(example, 1, 1)
	save["action"] = "save"
	if rec := f.post(t, "/action", save, auth); rec.Code != http.StatusOK {
		t.Fatalf("POST /action save с сервис-токеном: код %d, тело %q", rec.Code, rec.Body.String())
	}
	if rec := f.post(t, "/action", approveBody(example, 1, 2), auth); rec.Code != http.StatusForbidden {
		t.Errorf("POST /action approve с сервис-токеном: код %d, ожидался 403", rec.Code)
	}
}
