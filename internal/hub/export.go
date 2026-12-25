package hub

// Экспорт версии поста в ZIP — порт package() и маршрута
// GET /export/{id}?rev= из hub/server.py.

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// errNoPostRow — версия поста не найдена (package() → None → 409).
var errNoPostRow = errors.New("hub: версия поста не найдена")

// exportID — re.fullmatch(r"/export/\d+", path); возвращает строку id как
// в URL (она же попадает в filename="post-<id>.zip").
func exportID(path string) (string, bool) {
	const prefix = "/export/"
	if !strings.HasPrefix(path, prefix) {
		return "", false
	}
	rest := path[len(prefix):]
	if rest == "" {
		return "", false
	}
	for i := 0; i < len(rest); i++ {
		if rest[i] < '0' || rest[i] > '9' {
			return "", false
		}
	}
	return rest, true
}

// exportRev — parse_qs(query).get("rev",["0"])[0] и int(...) из server.py:
// пустые значения parse_qs отбрасывает; первое непустое значение rev.
func exportRev(rawQuery string) (int64, error) {
	value := "0"
	for _, pair := range strings.Split(rawQuery, "&") {
		if pair == "" {
			continue
		}
		name, raw := pair, ""
		if i := strings.IndexByte(pair, '='); i >= 0 {
			name, raw = pair[:i], pair[i+1:]
		}
		if unquotePlus(name) != "rev" {
			continue
		}
		decoded := unquotePlus(raw)
		if decoded == "" {
			continue
		}
		value = decoded
		break
	}
	rev, err := pyInt(value)
	if err != nil {
		var numErr *strconv.NumError
		if errors.As(err, &numErr) && errors.Is(numErr.Err, strconv.ErrRange) {
			// Python int() без ограничения, но sqlite3 для такого int бросает
			// OverflowError → 500.
			return 0, fmt.Errorf("hub: export rev вне диапазона SQLite: %w", err)
		}
		return 0, errBadRequest // int("abc") → ValueError → 400
	}
	return rev, nil
}

// serveExport — GET/HEAD/POST /export/{id}?rev=.
func (a *App) serveExport(p *reply, r *http.Request, idStr string) error {
	pid, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		// Python int() без ограничения, затем OverflowError sqlite3 → 500.
		return fmt.Errorf("hub: export id вне диапазона SQLite: %w", err)
	}
	rev, err := exportRev(r.URL.RawQuery)
	if err != nil {
		return err
	}
	body, found, err := a.packageZip(r.Context(), pid, rev)
	if err != nil {
		return err
	}
	if !found {
		p.send(http.StatusConflict, "text/plain; charset=utf-8",
			[]byte("Версия изменилась. Откройте материал заново."))
		return nil
	}
	p.w.Header().Set("Content-Disposition", `attachment; filename="post-`+idStr+`.zip"`)
	p.send(http.StatusOK, "application/zip", body)
	return nil
}

// packageZip — package(pid, rev): ZIP (ZIP_STORED, как zipfile.ZipFile(f,"w"))
// из files медиа-поста (arcname = номер + суффикс) и текстов tg/x/li/ig.
// Content-Length ответа — размер готового архива.
func (a *App) packageZip(ctx context.Context, pid, rev int64) ([]byte, bool, error) {
	var raw sql.NullString
	err := a.store.readTx(ctx, func(conn *sql.Conn) error {
		err := conn.QueryRowContext(ctx, "select data from posts where id=? and rev=?", pid, rev).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return errNoPostRow
		}
		return err
	})
	if errors.Is(err, errNoPostRow) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !raw.Valid {
		return nil, false, errBadRequest // json.loads(None) → TypeError → 400
	}
	value, err := decodeJSON([]byte(raw.String))
	if err != nil {
		return nil, false, errBadRequest // json.loads ValueError → 400
	}
	data, ok := value.(map[string]any)
	if !ok {
		return nil, false, fmt.Errorf("hub: export: data не объект (%T)", value) // AttributeError → 500
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	if filesValue, has := data["files"]; has {
		files, ok := filesValue.([]any)
		if !ok {
			return nil, false, errBadRequest // enumerate(None/число) → TypeError → 400
		}
		for i, item := range files {
			name, ok := item.(string)
			if !ok {
				return nil, false, errBadRequest // Path(name) → TypeError → 400
			}
			full := filepath.Join(a.mediaDir(), name)
			info, err := os.Stat(full)
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					return nil, false, fs.ErrNotExist // FileNotFoundError → 404
				}
				return nil, false, err
			}
			content, err := os.ReadFile(full)
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					return nil, false, fs.ErrNotExist
				}
				return nil, false, err
			}
			header := &zip.FileHeader{Name: strconv.Itoa(i+1) + pySuffix(name), Method: zip.Store}
			header.Modified = info.ModTime()
			header.SetMode(info.Mode())
			w, err := zw.CreateHeader(header)
			if err != nil {
				return nil, false, err
			}
			if _, err := w.Write(content); err != nil {
				return nil, false, err
			}
		}
	}
	for _, key := range []string{"tg", "x", "li", "ig"} {
		item, has := data[key]
		if !has {
			continue
		}
		text, ok := item.(string)
		if !ok {
			return nil, false, errBadRequest // writestr не-str → TypeError → 400
		}
		header := &zip.FileHeader{Name: key + ".txt", Method: zip.Store}
		header.Modified = a.now()
		header.SetMode(0o600)
		w, err := zw.CreateHeader(header)
		if err != nil {
			return nil, false, err
		}
		if _, err := w.Write([]byte(text)); err != nil {
			return nil, false, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, false, err
	}
	return buf.Bytes(), true, nil
}

// pySuffix — Path(name).suffix из Python: ".jpg" для "a.jpg", "" для
// ".hidden", "a." и имён без точки (учитывается только последний компонент).
func pySuffix(name string) string {
	base := name
	if i := strings.LastIndexByte(base, '/'); i >= 0 {
		base = base[i+1:]
	}
	i := strings.LastIndexByte(base, '.')
	if i <= 0 || i >= len(base)-1 {
		return ""
	}
	return base[i:]
}
