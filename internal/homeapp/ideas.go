package homeapp

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	_ "modernc.org/sqlite"

	"github.com/Faton6/home-lab/internal/jsonx"
)

// ideaLabels — подписи видов заметок (ideas.py дословно).
var ideaLabels = map[string]string{"paper": "Статья", "project": "Проект", "win": "Достижение"}

const ideasPageSize = 12

// ideasSchema — DDL из ideas.py::connect() дословно.
const ideasSchema = `
CREATE TABLE IF NOT EXISTS ideas(
        id INTEGER PRIMARY KEY, kind TEXT NOT NULL, note TEXT NOT NULL,
        normalized TEXT NOT NULL UNIQUE, created TEXT DEFAULT CURRENT_TIMESTAMP,
        archived INTEGER DEFAULT 0);
CREATE TABLE IF NOT EXISTS idea_activity(id INTEGER PRIMARY KEY, seq INTEGER);`

// openIdeas открывает IDEA_DATABASE (по умолчанию /data/ideas.sqlite) и
// обеспечивает схему — как sqlite3.connect + CREATE TABLE в ideas.py.
func (a *api) openIdeas() (*sql.DB, error) {
	path := a.cfg.env("IDEA_DATABASE")
	if path == "" {
		path = "/data/ideas.sqlite"
	}
	dsn := "file:" + strings.ReplaceAll(path, "\\", "/") + "?_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(ideasSchema); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// withImmediate — транзакция BEGIN IMMEDIATE (как `with db:` в ideas.py).
func withImmediate(db *sql.DB, fn func(context.Context, *sql.Conn) error) error {
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	if err := fn(ctx, conn); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return err
	}
	committed = true
	return nil
}

type ideaJSON struct {
	ID       int64  `json:"id"`
	Kind     string `json:"kind"`
	Note     string `json:"note"`
	Created  any    `json:"created"`
	Archived any    `json:"archived"`
	Label    string `json:"label"`
}

type inboxResponse struct {
	Ideas []ideaJSON `json:"ideas"`
	Pages int        `json:"pages"`
	Page  int64      `json:"page"`
}

func (a *api) inbox(w http.ResponseWriter, r *http.Request) *httpErr {
	q := r.URL.Query()
	view := "all"
	if raw, has := queryValue(q, "view"); has {
		view = raw
	}
	if view != "all" && view != "active" && view != "archive" {
		return invalidRequest()
	}
	page := int64(1)
	if raw, has := queryValue(q, "page"); has {
		value, ok := laxInt(raw)
		if !ok || value < 1 || value > 1000000 {
			return invalidRequest()
		}
		page = value
	}
	where := ""
	switch view {
	case "active":
		where = " WHERE archived=0"
	case "archive":
		where = " WHERE archived=1"
	}
	db, err := a.openIdeas()
	if err != nil {
		return internalErr(fmt.Errorf("homeapp: inbox: open: %w", err))
	}
	defer db.Close()
	var total int64
	if err := db.QueryRow("SELECT COUNT(*) FROM ideas" + where).Scan(&total); err != nil {
		return internalErr(fmt.Errorf("homeapp: inbox: count: %w", err))
	}
	pages := int((total + 11) / 12)
	if pages < 1 {
		pages = 1
	}
	if page > int64(pages) {
		page = int64(pages)
	}
	rows, err := db.Query(
		"SELECT id,kind,note,created,archived FROM ideas"+where+
			" ORDER BY archived, COALESCE((SELECT seq FROM idea_activity WHERE idea_activity.id=ideas.id),0) DESC, id DESC LIMIT 12 OFFSET ?",
		12*(page-1),
	)
	if err != nil {
		return internalErr(fmt.Errorf("homeapp: inbox: query: %w", err))
	}
	defer rows.Close()
	ideas := make([]ideaJSON, 0, ideasPageSize)
	for rows.Next() {
		var id int64
		var kind, note string
		var created sql.NullString
		var archived sql.NullInt64
		if err := rows.Scan(&id, &kind, &note, &created, &archived); err != nil {
			return internalErr(fmt.Errorf("homeapp: inbox: scan: %w", err))
		}
		label, known := ideaLabels[kind]
		if !known {
			return internalErr(fmt.Errorf("homeapp: inbox: неизвестный kind %q", kind))
		}
		var createdValue any
		if created.Valid {
			createdValue = created.String
		}
		var archivedValue any
		if archived.Valid {
			archivedValue = archived.Int64
		}
		ideas = append(ideas, ideaJSON{
			ID:       id,
			Kind:     kind,
			Note:     note,
			Created:  createdValue,
			Archived: archivedValue,
			Label:    label,
		})
	}
	if err := rows.Err(); err != nil {
		return internalErr(fmt.Errorf("homeapp: inbox: rows: %w", err))
	}
	jsonx.Write(w, http.StatusOK, "", inboxResponse{Ideas: ideas, Pages: pages, Page: page})
	return nil
}

type rememberResponse struct {
	OK     bool   `json:"ok"`
	ID     int64  `json:"id"`
	Result string `json:"result"`
}

func (a *api) remember(w http.ResponseWriter, r *http.Request) *httpErr {
	obj, e := readBodyObject(r)
	if e != nil {
		return e
	}
	if !obj.only("kind", "note") {
		return invalidRequest()
	}
	kind, ok := obj.str("kind")
	if !ok {
		return invalidRequest()
	}
	if _, known := ideaLabels[kind]; !known {
		return invalidRequest()
	}
	noteRaw, ok := obj.str("note")
	if !ok {
		return invalidRequest()
	}
	if length := utf8.RuneCountInString(noteRaw); length < 1 || length > 1800 {
		return invalidRequest()
	}
	note := strings.TrimSpace(noteRaw)
	if note == "" {
		return fail(http.StatusUnprocessableEntity, "empty note")
	}
	// normalized: kind + casefold(note) с одиночными пробелами (split/join).
	key := kind + ":" + strings.Join(strings.Fields(strings.ToLower(note)), " ")
	db, err := a.openIdeas()
	if err != nil {
		return internalErr(fmt.Errorf("homeapp: remember: open: %w", err))
	}
	defer db.Close()
	var ideaID int64
	var result string
	err = withImmediate(db, func(ctx context.Context, conn *sql.Conn) error {
		var oldID int64
		var oldArchived sql.NullInt64
		oldErr := conn.QueryRowContext(ctx, "SELECT id,archived FROM ideas WHERE normalized=?", key).
			Scan(&oldID, &oldArchived)
		if oldErr != nil && !errors.Is(oldErr, sql.ErrNoRows) {
			return oldErr
		}
		hasOld := oldErr == nil
		if _, err := conn.ExecContext(ctx,
			"INSERT INTO ideas(kind,note,normalized) VALUES (?,?,?) ON CONFLICT(normalized) DO UPDATE SET archived=0",
			kind, note, key); err != nil {
			return err
		}
		if err := conn.QueryRowContext(ctx, "SELECT id FROM ideas WHERE normalized=?", key).Scan(&ideaID); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx,
			"INSERT OR REPLACE INTO idea_activity SELECT ?,COALESCE(MAX(seq),0)+1 FROM idea_activity",
			ideaID); err != nil {
			return err
		}
		switch {
		case !hasOld:
			result = "created"
		case oldArchived.Valid && oldArchived.Int64 != 0:
			result = "restored"
		default:
			result = "existing"
		}
		return nil
	})
	if err != nil {
		return internalErr(fmt.Errorf("homeapp: remember: write: %w", err))
	}
	jsonx.Write(w, http.StatusOK, "", rememberResponse{OK: true, ID: ideaID, Result: result})
	return nil
}

func (a *api) archive(w http.ResponseWriter, r *http.Request) *httpErr {
	ideaID, e := pathInt(r, "idea_id")
	if e != nil {
		return e
	}
	db, err := a.openIdeas()
	if err != nil {
		return internalErr(fmt.Errorf("homeapp: archive: open: %w", err))
	}
	defer db.Close()
	res, err := db.Exec("UPDATE ideas SET archived=1 WHERE id=?", ideaID)
	if err != nil {
		return internalErr(fmt.Errorf("homeapp: archive: update: %w", err))
	}
	changed, err := res.RowsAffected()
	if err != nil {
		return internalErr(fmt.Errorf("homeapp: archive: rows affected: %w", err))
	}
	if changed == 0 {
		return fail(http.StatusNotFound, "idea missing")
	}
	return writeOK(w)
}
