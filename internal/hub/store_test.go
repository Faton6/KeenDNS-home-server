package hub_test

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"
	"testing/fstest"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Faton6/home-lab/internal/hub"
)

// first.json из встроенной статики hub (упрощённая копия формы).
const testFirstJSON = `{
  "title": "Когда один всплеск риска ничего не доказывает",
  "check": "Проверьте ссылку и лица.",
  "next": "Что меняется при трёх сигналах подряд?",
  "tg": "Стоит ли останавливать ответ модели?\n\n<текст> & детали",
  "x": "One risk spike or three in a row?",
  "li": "How often would a monitor interrupt?",
  "source": "https://arxiv.org/abs/2604.07727"
}`

// testWeb — маленькая статика hub для тестов: first.json и brief.md.
func testWeb() fstest.MapFS {
	return fstest.MapFS{
		"first.json": &fstest.MapFile{Data: []byte(testFirstJSON)},
		"brief.md":   &fstest.MapFile{Data: []byte("# Бриф\n")},
	}
}

func testConfig(dir string) hub.Config {
	return hub.Config{
		DataDir: dir,
		Web:     testWeb(),
		Env:     func(string) string { return "" },
		Now:     func() time.Time { return time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC) },
	}
}

func openSQLite(t *testing.T, dir string) *sql.DB {
	t.Helper()
	dsn := "file:" + filepath.ToSlash(filepath.Join(dir, "hub.sqlite")) + "?_pragma=busy_timeout(10000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestInitSchemaAndSeed(t *testing.T) {
	dir := t.TempDir()
	app, err := hub.New(testConfig(dir))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := app.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	db := openSQLite(t, dir)

	rows, err := db.Query("select name from sqlite_master where type='table'")
	if err != nil {
		t.Fatalf("sqlite_master: %v", err)
	}
	tables := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("Scan table name: %v", err)
		}
		tables[name] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	rows.Close()
	for _, name := range []string{"posts", "jobs", "settings", "courses", "lessons", "attempts"} {
		if !tables[name] {
			t.Errorf("нет таблицы %q; есть: %v", name, tables)
		}
	}

	var count int
	if err := db.QueryRow("select count(*) from posts").Scan(&count); err != nil {
		t.Fatalf("count(posts): %v", err)
	}
	if count != 1 {
		t.Fatalf("posts = %d, ожидался 1 пост из first.json", count)
	}

	var kind, state, data, targets string
	var rev int64
	var due sql.NullFloat64
	var ctx sql.NullString
	err = db.QueryRow("select kind,state,rev,data,targets,due,context from posts").
		Scan(&kind, &state, &rev, &data, &targets, &due, &ctx)
	if err != nil {
		t.Fatalf("select posts: %v", err)
	}
	if kind != "research" {
		t.Errorf("kind = %q, ожидалось %q", kind, "research")
	}
	if state != "review" {
		t.Errorf("state = %q, ожидалось %q", state, "review")
	}
	if rev != 1 {
		t.Errorf("rev = %d, ожидалось 1", rev)
	}
	if targets != "{}" {
		t.Errorf("targets = %q, ожидалось %q", targets, "{}")
	}
	if due.Valid {
		t.Errorf("due = %v, ожидался NULL", due.Float64)
	}
	if ctx.Valid {
		t.Errorf("context = %q, ожидался NULL", ctx.String)
	}

	var got, want any
	if err := json.Unmarshal([]byte(data), &got); err != nil {
		t.Fatalf("data не JSON: %v (%q)", err, data)
	}
	if err := json.Unmarshal([]byte(testFirstJSON), &want); err != nil {
		t.Fatalf("testFirstJSON не JSON: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("data = %s, ожидалось содержимое first.json %s", data, testFirstJSON)
	}
}

func TestRestartNormalization(t *testing.T) {
	dir := t.TempDir()
	first, err := hub.New(testConfig(dir))
	if err != nil {
		t.Fatalf("New (первый запуск): %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("Close (первый запуск): %v", err)
	}

	db := openSQLite(t, dir)
	res, err := db.Exec("insert into posts(kind,state,rev,data,targets) values('research','sending',2,'{}','{\"tg\":\"pending\"}')")
	if err != nil {
		t.Fatalf("insert posts: %v", err)
	}
	postID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("LastInsertId posts: %v", err)
	}
	if _, err := db.Exec("insert into jobs(kind,note,status,stamp) values('research','','running','research-2026-12-25')"); err != nil {
		t.Fatalf("insert jobs: %v", err)
	}

	second, err := hub.New(testConfig(dir))
	if err != nil {
		t.Fatalf("New (повторный запуск): %v", err)
	}
	if err := second.Close(); err != nil {
		t.Fatalf("Close (повторный запуск): %v", err)
	}

	var state string
	var rev int64
	if err := db.QueryRow("select state,rev from posts where id=?", postID).Scan(&state, &rev); err != nil {
		t.Fatalf("select post: %v", err)
	}
	if state != "unknown" {
		t.Errorf("state поста = %q, ожидалось %q", state, "unknown")
	}
	if rev != 3 {
		t.Errorf("rev поста = %d, ожидалось 3", rev)
	}

	var status string
	if err := db.QueryRow("select status from jobs where stamp='research-2026-12-25'").Scan(&status); err != nil {
		t.Fatalf("select job: %v", err)
	}
	if status != "Прервано при перезапуске" {
		t.Errorf("status джобы = %q, ожидалось %q", status, "Прервано при перезапуске")
	}

	var count int
	if err := db.QueryRow("select count(*) from posts").Scan(&count); err != nil {
		t.Fatalf("count(posts): %v", err)
	}
	if count != 2 {
		t.Errorf("posts = %d, ожидалось 2 (seed не должен дублироваться)", count)
	}
}

func TestInitIdempotent(t *testing.T) {
	dir := t.TempDir()
	for i := 1; i <= 2; i++ {
		app, err := hub.New(testConfig(dir))
		if err != nil {
			t.Fatalf("New #%d: %v", i, err)
		}
		if err := app.Close(); err != nil {
			t.Fatalf("Close #%d: %v", i, err)
		}
	}

	db := openSQLite(t, dir)
	var count int
	if err := db.QueryRow("select count(*) from posts").Scan(&count); err != nil {
		t.Fatalf("count(posts): %v", err)
	}
	if count != 1 {
		t.Fatalf("posts = %d после повторного New, ожидался 1", count)
	}
	var state string
	var rev int64
	if err := db.QueryRow("select state,rev from posts").Scan(&state, &rev); err != nil {
		t.Fatalf("select posts: %v", err)
	}
	if state != "review" || rev != 1 {
		t.Errorf("пост после повторного New: state=%q rev=%d, ожидались review и 1", state, rev)
	}
}
