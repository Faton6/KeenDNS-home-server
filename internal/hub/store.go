package hub

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"

	_ "modernc.org/sqlite"

	"github.com/Faton6/home-lab/internal/jsonx"
)

// schemaStudy — DDL и нормализация при старте из hub/study.py::init() дословно.
const schemaStudy = `
        CREATE TABLE IF NOT EXISTS courses(
          id INTEGER PRIMARY KEY AUTOINCREMENT, title TEXT, brief TEXT, total INTEGER,
          plan TEXT DEFAULT '[]', status TEXT DEFAULT 'queued', error TEXT DEFAULT '',
          archived INTEGER DEFAULT 0, request_id TEXT UNIQUE, created REAL);
        CREATE TABLE IF NOT EXISTS lessons(
          cid INTEGER, idx INTEGER, content TEXT, answers TEXT DEFAULT '[]',
          round INTEGER DEFAULT 0, level INTEGER DEFAULT 0, due TEXT, passed INTEGER DEFAULT 0,
          PRIMARY KEY(cid,idx));
        CREATE TABLE IF NOT EXISTS attempts(
          cid INTEGER, idx INTEGER, day TEXT, score INTEGER, total INTEGER, answers TEXT);
        UPDATE courses SET status='queued' WHERE status='running';
`

// schemaJobs — DDL и нормализация при старте из hub/jobs.py::init() дословно.
const schemaJobs = `
        create table if not exists posts(id integer primary key, kind text, state text, rev integer, data text, due real, targets text, context text);
        create table if not exists jobs(id integer primary key, kind text, note text, status text, stamp text unique);
        create table if not exists settings(name text primary key,val text);
        update jobs set status='Прервано при перезапуске' where status='running';
        update posts set state='unknown',rev=rev+1 where state='sending';
`

// store — подключение к DATA/hub.sqlite. Запись идёт через BEGIN IMMEDIATE,
// чтение — через BEGIN (как db()/db(read_only=True) в hub/jobs.py).
type store struct {
	db *sql.DB
}

// openStore открывает DATA/hub.sqlite с busy_timeout 10000 мс. Журнал и
// остальные настройки SQLite — по умолчанию, как в Python.
func openStore(path string) (*store, error) {
	dsn := "file:" + filepath.ToSlash(path) + "?_pragma=busy_timeout(10000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("hub: открытие %s: %w", path, err)
	}
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("hub: подключение к %s: %w", path, err)
	}
	return &store{db: db}, nil
}

func (s *store) close() error {
	return s.db.Close()
}

// writeTx выполняет fn в транзакции BEGIN IMMEDIATE (аналог db() в Python).
func (s *store) writeTx(ctx context.Context, fn func(conn *sql.Conn) error) error {
	return s.tx(ctx, "BEGIN IMMEDIATE", fn)
}

// readTx выполняет fn в транзакции BEGIN (аналог db(read_only=True) в Python).
func (s *store) readTx(ctx context.Context, fn func(conn *sql.Conn) error) error {
	return s.tx(ctx, "BEGIN", fn)
}

func (s *store) tx(ctx context.Context, begin string, fn func(conn *sql.Conn) error) error {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, begin); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	if err := fn(conn); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return err
	}
	committed = true
	return nil
}

// init — аналог jobs.init() (который первым вызывает study.init()): схема,
// нормализация прерванных после перезапуска записей и seed первого поста из
// first.json, если таблица posts пуста.
func (a *App) init(ctx context.Context) error {
	return a.store.writeTx(ctx, func(conn *sql.Conn) error {
		if _, err := conn.ExecContext(ctx, schemaStudy); err != nil {
			return fmt.Errorf("hub: схема study: %w", err)
		}
		if _, err := conn.ExecContext(ctx, schemaJobs); err != nil {
			return fmt.Errorf("hub: схема jobs: %w", err)
		}
		var exists int
		err := conn.QueryRowContext(ctx, "select 1 from posts limit 1").Scan(&exists)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			data, err := a.firstPost()
			if err != nil {
				return err
			}
			if _, err := conn.ExecContext(ctx,
				"insert into posts(kind,state,rev,data,targets) values(?,'review',1,?,'{}')",
				"research", data); err != nil {
				return fmt.Errorf("hub: seed первого поста: %w", err)
			}
		case err != nil:
			return fmt.Errorf("hub: проверка posts: %w", err)
		}
		return nil
	})
}

// firstPost — содержимое first.json из встроенной статики, пересчитанное в
// компактный JSON (как research("/first") + dump в Python).
func (a *App) firstPost() (string, error) {
	raw, err := fs.ReadFile(a.cfg.Web, "first.json")
	if err != nil {
		return "", fmt.Errorf("hub: чтение first.json: %w", err)
	}
	var v any
	if err := jsonx.DecodeLenient(bytes.NewReader(raw), &v); err != nil {
		return "", fmt.Errorf("hub: разбор first.json: %w", err)
	}
	out, err := jsonx.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("hub: сериализация first.json: %w", err)
	}
	return string(out), nil
}
