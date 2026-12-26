// HTTP-слой home-catalog — порт Request.do_POST из catalog.py: только POST
// (прочие методы → 501, как BaseHTTPRequestHandler без do_<METHOD>), тело
// читается при 0 < Content-Length <= 2048 (иначе 409 «Неверный размер
// запроса.»), битый JSON и любая внутренняя ошибка → 503 «Проверьте
// доступность Docker и self-host.», отказ Rejected → 409 {"detail": ...}.
// Ответы — application/json, UTF-8 без HTML-экранирования, без перевода
// строки, с явным Content-Length.
package catalog

import (
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/Faton6/home-lab/internal/jsonx"
)

// maxBody — предел тела POST (0 < Content-Length <= 2048).
const maxBody = 2048

// unavailableDetail — ответ 503 на любую не-отказную ошибку (catalog.py:
// except (KeyError, TypeError, ValueError, OSError, RuntimeError,
// subprocess.SubprocessError)).
const unavailableDetail = "Проверьте доступность Docker и self-host."

// detailResponse — форма ошибок каталога: {"detail": "..."}.
type detailResponse struct {
	Detail string `json:"detail"`
}

// jobResponse — ответ {"job": ...} для /job и /install.
type jobResponse struct {
	Job any `json:"job"`
}

// Handler возвращает HTTP-обработчик home-catalog: POST /catalog /job /plan
// /install /domain поверх сокета systemd.
func (s *Service) Handler() http.Handler {
	return http.HandlerFunc(s.serveHTTP)
}

func (s *Service) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		// BaseHTTPRequestHandler без do_GET/do_PUT/... отвечает 501.
		w.Header().Set("Content-Type", "text/html;charset=utf-8")
		w.WriteHeader(http.StatusNotImplemented)
		_, _ = io.WriteString(w, "Unsupported method")
		return
	}
	status, payload := s.handlePost(r)
	body, err := jsonx.Marshal(payload)
	if err != nil {
		status = http.StatusServiceUnavailable
		body, _ = jsonx.Marshal(detailResponse{Detail: unavailableDetail})
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// handlePost — разбор запроса и вызов operation(): размер тела, JSON,
// путь (self.path в Python включает query), коды 200/409/503.
func (s *Service) handlePost(r *http.Request) (int, any) {
	// int(self.headers.get("content-length", "0")): нет заголовка → 0, chunked
	// (ContentLength == -1) → отказ; 0 < length <= 2048.
	if r.ContentLength <= 0 || r.ContentLength > maxBody {
		return http.StatusConflict, detailResponse{Detail: "Неверный размер запроса."}
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBody))
	if err != nil {
		return http.StatusServiceUnavailable, detailResponse{Detail: unavailableDetail}
	}
	// json.loads(self.rfile.read(length)): битый JSON → ValueError → 503.
	body, err := decodeOrderedJSON(raw)
	if err != nil {
		return http.StatusServiceUnavailable, detailResponse{Detail: unavailableDetail}
	}
	path := r.RequestURI
	if path == "" {
		path = r.URL.Path
	}
	payload, err := s.operation(path, body)
	if err != nil {
		var rej *rejectedError
		if errors.As(err, &rej) {
			return http.StatusConflict, detailResponse{Detail: rej.msg}
		}
		return http.StatusServiceUnavailable, detailResponse{Detail: unavailableDetail}
	}
	return http.StatusOK, payload
}
