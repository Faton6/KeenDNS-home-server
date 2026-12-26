package homeapp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Faton6/home-lab/internal/jsonx"
)

// hubTimeout — таймаут вызовов hub (httpx.AsyncClient(timeout=12)).
const hubTimeout = 12 * time.Second

// hubClient — адрес и токен hub из env (studio.py::_hub_client):
// STUDIO_INTERNAL_URL и STUDIO_SERVICE_TOKEN (≥32 символов), иначе 503.
func (a *api) hubClient() (string, string, *httpErr) {
	base := a.cfg.env("STUDIO_INTERNAL_URL")
	token := a.cfg.env("STUDIO_SERVICE_TOKEN")
	if base == "" || utf8.RuneCountInString(token) < 32 {
		return "", "", fail(http.StatusServiceUnavailable, "studio hub is not configured")
	}
	return strings.TrimRight(base, "/"), token, nil
}

// hubRequest — вызов hub с маппингом ошибок studio.py::_hub_request:
// 400/409 → 409, error в /study → 409 "reload lesson", иное → 502.
func (a *api) hubRequest(path string, body any) (map[string]any, *httpErr) {
	base, token, e := a.hubClient()
	if e != nil {
		return nil, e
	}
	method := http.MethodGet
	var reader io.Reader
	if body != nil {
		data, err := jsonx.Marshal(body)
		if err != nil {
			return nil, internalErr(fmt.Errorf("homeapp: hub: marshal: %w", err))
		}
		method = http.MethodPost
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, base+path, reader)
	if err != nil {
		return nil, fail(http.StatusBadGateway, "studio hub unavailable")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("X-Home", "1")
		req.Header.Set("Content-Type", "application/json")
	}
	client := a.cfg.client(hubTimeout, false)
	resp, err := client.Do(req)
	if err != nil {
		client.CloseIdleConnections()
		return nil, fail(http.StatusBadGateway, "studio hub unavailable")
	}
	defer func() {
		resp.Body.Close()
		client.CloseIdleConnections()
	}()
	if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusConflict {
		return nil, fail(http.StatusConflict, "refresh and check the current state")
	}
	if resp.StatusCode >= 300 {
		// httpx raise_for_status(): 3xx/4xx/5xx → HTTPError → 502
		// (follow_redirects=False — редиректы не выполняются).
		return nil, fail(http.StatusBadGateway, "studio hub unavailable")
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fail(http.StatusBadGateway, "studio hub unavailable")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, fail(http.StatusBadGateway, "studio hub unavailable")
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		// json.loads: данные после значения — ValueError → 502.
		return nil, fail(http.StatusBadGateway, "studio hub unavailable")
	}
	object, isObject := value.(map[string]any)
	if isObject && pyTruthy(object["error"]) && path == "/study" {
		return nil, fail(http.StatusConflict, "reload lesson")
	}
	if !isObject || pyTruthy(object["error"]) {
		return nil, fail(http.StatusBadGateway, "invalid response")
	}
	return object, nil
}

// hubState — GET /state с параметрами (urlencode(filters) в studio.py).
func (a *api) hubState(params url.Values) (map[string]any, *httpErr) {
	path := "/state"
	if encoded := params.Encode(); encoded != "" {
		path += "?" + encoded
	}
	return a.hubRequest(path, nil)
}

// send — POST /action и проверка подтверждения {"ok": true} (is True).
func (a *api) send(body any) (map[string]any, *httpErr) {
	result, e := a.hubRequest("/action", body)
	if e != nil {
		return nil, e
	}
	confirmed, ok := result["ok"].(bool)
	if !ok || !confirmed {
		return nil, fail(http.StatusBadGateway, "studio did not confirm")
	}
	return result, nil
}

// pyTruthy — bool(value) из Python для значений, разобранных из JSON.
func pyTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i != 0
		}
		f, err := x.Float64()
		return err != nil || f != 0
	case float64:
		return x != 0
	case int64:
		return x != 0
	case int:
		return x != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	default:
		return true
	}
}

// pyStr — str(value) для значений json.loads (json.Number — как есть).
func pyStr(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case nil:
		return "None"
	case bool:
		if x {
			return "True"
		}
		return "False"
	case json.Number:
		return x.String()
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	case int64:
		return strconv.FormatInt(x, 10)
	case int:
		return strconv.Itoa(x)
	default:
		if encoded, err := jsonx.Marshal(v); err == nil {
			return string(encoded)
		}
		return fmt.Sprint(v)
	}
}

// pyRuneSlice — s[:n] в Python (срез по кодовым точкам).
func pyRuneSlice(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// pyLen — len(value) для JSON-значения (list/dict/str).
func pyLen(v any) (int, error) {
	switch x := v.(type) {
	case []any:
		return len(x), nil
	case map[string]any:
		return len(x), nil
	case string:
		return utf8.RuneCountInString(x), nil
	default:
		return 0, fmt.Errorf("homeapp: len(%T)", v)
	}
}

// pyIntValue — целое значение из JSON-числа (для слотов и сверки id/rev).
func pyIntValue(v any) (int64, bool) {
	switch x := v.(type) {
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return n, true
		}
		return 0, false
	case float64:
		if x == float64(int64(x)) {
			return int64(x), true
		}
		return 0, false
	case int64:
		return x, true
	case int:
		return int64(x), true
	default:
		return 0, false
	}
}

// publicURL — studio.py::public_url: только http(s)-URL с хостом и без
// userinfo (разбор как urlsplit; при сомнении — "").
func publicURL(value string) string {
	scheme, rest, ok := splitScheme(value)
	if !ok || (scheme != "http" && scheme != "https") {
		return ""
	}
	if !strings.HasPrefix(rest, "//") {
		return ""
	}
	rest = rest[2:]
	netloc := rest
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		netloc = rest[:i]
	}
	hostinfo := netloc
	if i := strings.LastIndexByte(netloc, '@'); i >= 0 {
		userinfo := netloc[:i]
		hostinfo = netloc[i+1:]
		user, password, hasPassword := strings.Cut(userinfo, ":")
		if user != "" || (hasPassword && password != "") {
			return ""
		}
	}
	host := hostinfo
	if strings.HasPrefix(hostinfo, "[") {
		end := strings.IndexByte(hostinfo, ']')
		if end < 0 {
			return ""
		}
		host = hostinfo[1:end]
	} else if i := strings.IndexByte(hostinfo, ':'); i >= 0 {
		host = hostinfo[:i]
	}
	if host == "" {
		return ""
	}
	return value
}

// splitScheme — выделение scheme как в urllib.parse.urlsplit.
func splitScheme(value string) (string, string, bool) {
	for i := 0; i < len(value); i++ {
		c := value[i]
		if c == ':' {
			if i == 0 {
				return "", value, false
			}
			return strings.ToLower(value[:i]), value[i+1:], true
		}
		letter := c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
		rest := c >= '0' && c <= '9' || c == '+' || c == '-' || c == '.'
		if letter || (i > 0 && rest) {
			continue
		}
		return "", value, false
	}
	return "", value, false
}
