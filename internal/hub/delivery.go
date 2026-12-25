package hub

// Раздача медиа: /delivery/{exp}/{mac}/{name} с HMAC-билетом и /media/{name}
// с сессией; Range (206/416), Accept-Ranges, Content-Range — порт
// hub/server.py. Каталог DATA/media может отсутствовать — тогда 404, как
// FileNotFoundError в Python.

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var (
	deliveryPattern = regexp.MustCompile(`^/delivery/(\d{10})/([0-9a-f]{64})/([0-9a-f]{32}\.(?:jpg|mp4))$`)
	mediaPattern    = regexp.MustCompile(`^/media/[0-9a-f]{32}\.(?:jpg|mp4)$`)
	rangePattern    = regexp.MustCompile(`^bytes=([0-9]+)-([0-9]*)$`)
)

type deliveryTicket struct {
	exp  string
	mac  string
	name string
}

func parseDelivery(path string) (deliveryTicket, bool) {
	match := deliveryPattern.FindStringSubmatch(path)
	if match == nil {
		return deliveryTicket{}, false
	}
	return deliveryTicket{exp: match[1], mac: match[2], name: match[3]}, true
}

// mediaDir — DATA/media.
func (a *App) mediaDir() string {
	return filepath.Join(a.cfg.DataDir, "media")
}

// serveMedia — /delivery/... (билет уже проверен) и /media/...: файл из
// DATA/media, Range bytes=A-B → 206 с Content-Range, невыполнимый → 416.
func (a *App) serveMedia(p *reply, r *http.Request, path string) error {
	name := path[strings.LastIndexByte(path, '/')+1:]
	file, err := os.Open(filepath.Join(a.mediaDir(), name))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fs.ErrNotExist // FileNotFoundError → 404
		}
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if info.IsDir() {
		return fmt.Errorf("hub: media: %s — каталог", name) // IsADirectoryError → 500
	}
	size := info.Size()
	start, end := int64(0), size-1
	status := http.StatusOK
	rangeMatch := rangePattern.FindStringSubmatch(r.Header.Get("Range"))
	if rangeMatch != nil {
		start = parseRangeStart(rangeMatch[1])
		if rangeMatch[2] != "" {
			if bound, ok := parseRangeBound(rangeMatch[2]); ok && bound < end {
				end = bound
			}
		}
		if start > end {
			p.w.Header().Set("Accept-Ranges", "bytes")
			p.send(http.StatusRequestedRangeNotSatisfiable, "", nil)
			return nil
		}
		status = http.StatusPartialContent
		p.w.Header().Set("Content-Range",
			"bytes "+strconv.FormatInt(start, 10)+"-"+strconv.FormatInt(end, 10)+"/"+strconv.FormatInt(size, 10))
	}
	p.w.Header().Set("Accept-Ranges", "bytes")
	mime := "image/jpeg"
	if strings.HasSuffix(name, ".mp4") {
		mime = "video/mp4"
	}
	length := end - start + 1
	if length < 0 {
		length = 0
	}
	var body io.Reader
	if length > 0 {
		if _, err := file.Seek(start, io.SeekStart); err != nil {
			return err
		}
		body = io.LimitReader(file, length)
	}
	p.sendReader(status, mime, length, body)
	return nil
}

// parseRangeStart — начало диапазона; переполнение int64 → заведомо больше
// конца файла (в Python int без ограничения → 416).
func parseRangeStart(text string) int64 {
	n, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return int64(^uint64(0) >> 1)
	}
	return n
}

// parseRangeBound — конец диапазона; переполнение → ok=false (в Python
// min(огромное, b) = b, т.е. конец остаётся прежним).
func parseRangeBound(text string) (int64, bool) {
	n, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}
