// store.go — SQLite-хранилище Orbit (порт db()/init() из orbit/app.py).
package orbit

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

// schemaTrusted — trusted.SCHEMA из orbit/trusted.py дословно.
const schemaTrusted = `
CREATE TABLE IF NOT EXISTS trusted_snapshot(
    id INTEGER PRIMARY KEY CHECK(id=1), payload BLOB, issued INTEGER, checked INTEGER, failed INTEGER
);
CREATE TABLE IF NOT EXISTS trusted_links(
    uid INTEGER PRIMARY KEY REFERENCES users ON DELETE CASCADE, ref TEXT UNIQUE NOT NULL
);
`

// schemaApp — остальная схема init() из orbit/app.py дословно (seed config
// с modern=1 — как в текущем Python-эталоне; спека §5.7 упоминает 0).
const schemaApp = `
CREATE TABLE IF NOT EXISTS users(id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT UNIQUE,
    token TEXT UNIQUE, endpoint TEXT);
CREATE TABLE IF NOT EXISTS providers(id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT UNIQUE,
    priority INTEGER, limit_gb REAL, source TEXT, mode TEXT, nodes TEXT,
    checked INTEGER, skipped INTEGER, failed INTEGER DEFAULT 0);
CREATE TABLE IF NOT EXISTS usage(uid INTEGER REFERENCES users ON DELETE CASCADE,
    pid INTEGER REFERENCES providers ON DELETE CASCADE, amount REAL, PRIMARY KEY(uid,pid));
CREATE TABLE IF NOT EXISTS service_networks(service TEXT PRIMARY KEY, entries TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS config(id INTEGER PRIMARY KEY, services TEXT, domains TEXT, modern INTEGER);
INSERT OR IGNORE INTO config VALUES(1,'["telegram","instagram","youtube"]','[]',1);
`

// Store — подключение к ORBIT_DB. Запись идёт через BEGIN IMMEDIATE,
// чтение — через BEGIN; busy_timeout 10000 мс и PRAGMA foreign_keys=ON на
// каждом соединении (как sqlite3.connect(timeout=10) + db() в app.py).
type Store struct {
	db *sql.DB
}

// OpenStore открывает ORBIT_DB (создаёт файл при отсутствии) и применяет
// схему init() из app.py: trusted.SCHEMA + users/providers/usage/
// service_networks/config с seed.
func OpenStore(path string) (*Store, error) {
	dsn := "file:" + filepath.ToSlash(path) + "?_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("orbit: открытие %s: %w", path, err)
	}
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("orbit: подключение к %s: %w", path, err)
	}
	s := &Store{db: db}
	ctx := context.Background()
	if err := s.WithTx(ctx, func(conn *sql.Conn) error {
		if _, err := conn.ExecContext(ctx, schemaTrusted); err != nil {
			return fmt.Errorf("orbit: схема trusted: %w", err)
		}
		if _, err := conn.ExecContext(ctx, schemaApp); err != nil {
			return fmt.Errorf("orbit: схема приложения: %w", err)
		}
		return nil
	}); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close закрывает подключение к БД.
func (s *Store) Close() error {
	return s.db.Close()
}

// WithTx выполняет fn в транзакции BEGIN IMMEDIATE (аналог db() в app.py).
// При ошибке fn транзакция откатывается.
func (s *Store) WithTx(ctx context.Context, fn func(conn *sql.Conn) error) error {
	return s.tx(ctx, "BEGIN IMMEDIATE", fn)
}

// ReadTx выполняет fn в транзакции BEGIN (чтение согласованного снимка).
func (s *Store) ReadTx(ctx context.Context, fn func(conn *sql.Conn) error) error {
	return s.tx(ctx, "BEGIN", fn)
}

func (s *Store) tx(ctx context.Context, begin string, fn func(conn *sql.Conn) error) error {
	if ctx == nil {
		ctx = context.Background()
	}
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

// IsConstraintError сообщает, что ошибка SQLite — нарушение ограничения
// (аналог sqlite3.IntegrityError: UNIQUE/PRIMARY KEY/CHECK/FOREIGN KEY).
func IsConstraintError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "constraint failed")
}
