package hub

// Настройки подключений, привязка устройства и диагностика — порт
// hub/connections.py 1:1 (группы полей, patterns, секреты, атомарная запись
// DATA/connections.json, origin, paired/issue/exchange, homes/check/diagnose).

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Faton6/home-lab/internal/httpx"
	"github.com/Faton6/home-lab/internal/jsonx"
)

// ErrInvalid — ошибка валидации значений настроек (ValueError в Python).
// Оборачивается в ошибки UpdateConnections; badField в паре с ней — имя поля
// для 422 {"field": ...} (пустое — общая ошибка валидации).
var ErrInvalid = errors.New("hub: недопустимое значение настройки")

// connectionGroups — группы полей настроек в порядке describe() из Python.
var connectionGroups = []struct {
	title string
	keys  []string
}{
	{"DeepSeek · курсы", []string{"DEEPSEEK_API_KEY", "DEEPSEEK_MODEL"}},
	{"Hermes · исследования", []string{"HERMES_KEY", "HERMES_MODEL"}},
	{"Immich · медиатека", []string{"IMMICH_KEY", "IMMICH_ALBUM", "SCOPE"}},
	{"Ollama · описание кадров", []string{"VISION_MODEL"}},
	{"Telegram · уведомления", []string{"ALERT_BOT", "ALERT_OWNER"}},
	{"Telegram · публикации", []string{"TG_PUBLISH_BOT", "TG_CHANNEL"}},
	{"X", []string{"X_TOKEN", "X_NAME"}},
	{"LinkedIn", []string{"LI_TOKEN", "LI_PERSON"}},
	{"Instagram · профессиональный аккаунт", []string{"IG_TOKEN", "IG_ACCOUNT"}},
}

var (
	allFields         []string
	fieldSet          map[string]bool
	secretFields      map[string]bool
	publicationFields map[string]bool
	fieldPatterns     map[string]*regexp.Regexp
	alertOwnerPattern = regexp.MustCompile(`\A[1-9][0-9]{0,18}\z`)
)

func init() {
	fieldSet = map[string]bool{}
	for _, group := range connectionGroups {
		for _, key := range group.keys {
			allFields = append(allFields, key)
			fieldSet[key] = true
		}
	}
	secretFields = map[string]bool{}
	for _, key := range allFields {
		if strings.HasSuffix(key, "_KEY") || strings.HasSuffix(key, "_TOKEN") || strings.HasSuffix(key, "_BOT") {
			secretFields[key] = true
		}
	}
	publicationFields = map[string]bool{
		"TG_PUBLISH_BOT": true, "TG_CHANNEL": true,
		"LI_TOKEN": true, "LI_PERSON": true,
		"X_TOKEN": true, "X_NAME": true,
		"IG_ACCOUNT": true, "IG_TOKEN": true,
	}
	raws := map[string]string{
		"ALERT_OWNER":    `[1-9][0-9]{0,18}`,
		"ALERT_BOT":      `[0-9]+:[A-Za-z0-9_-]+`,
		"TG_PUBLISH_BOT": `[0-9]+:[A-Za-z0-9_-]+`,
		"TG_CHANNEL":     `(@[A-Za-z0-9_]{5,32}|-100[0-9]{5,17})`,
		"X_NAME":         `@?[A-Za-z0-9_]{1,15}`,
		"LI_PERSON":      `urn:li:person:[A-Za-z0-9_-]{1,128}`,
		"IG_ACCOUNT":     `[0-9]{1,32}`,
		"SCOPE":          `timeline|favorites`,
		"IMMICH_ALBUM":   `[0-9a-fA-F-]{1,64}`,
		"DEEPSEEK_MODEL": `[A-Za-z0-9_.:/-]{1,128}`,
		"HERMES_MODEL":   `[A-Za-z0-9_.:/-]{1,128}`,
		"VISION_MODEL":   `[A-Za-z0-9_.:/-]{1,128}`,
	}
	fieldPatterns = make(map[string]*regexp.Regexp, len(raws))
	for key, raw := range raws {
		fieldPatterns[key] = regexp.MustCompile(`\A(?:` + raw + `)\z`)
	}
}

// validField — полное совпадение значения с pattern поля; по умолчанию
// [!-~]{1,4096} (печатаемый ASCII, 1–4096 символов; в Python re.fullmatch).
func validField(key, value string) bool {
	if re, ok := fieldPatterns[key]; ok {
		return re.MatchString(value)
	}
	if len(value) < 1 || len(value) > 4096 {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < 0x21 || value[i] > 0x7e {
			return false
		}
	}
	return true
}

// conns — рантайм-настройки подключений: сохранённые значения
// connections.json (перекрывают env), снимок env-дефолтов на момент load() и
// одноразовый pending-код привязки.
type conns struct {
	mu       sync.RWMutex
	saved    map[string]string
	defaults map[string]string
	pending  string
	expires  time.Time
}

// envLocked — действующее значение настройки без взятия блокировки:
// сохранённое значение поля перекрывает cfg.Env (как load() в Python,
// копирующий saved в os.environ). Ключи вне fields (например device)
// сохранённые значения не перекрывают.
func (a *App) envLocked(key string) string {
	if fieldSet[key] {
		if value, ok := a.conns.saved[key]; ok {
			return value
		}
	}
	return a.cfg.Env(key)
}

// envOr — env(key) с дефолтом для пустого значения (env(key, default) в Python).
func (a *App) envOr(key, def string) string {
	if value := a.env(key); value != "" {
		return value
	}
	return def
}

// loadConnections читает DATA/connections.json (если есть) и запоминает
// env-дефолты полей — аналог connections.load().
func (a *App) loadConnections() error {
	file := filepath.Join(a.cfg.DataDir, "connections.json")
	defaults := make(map[string]string, len(allFields))
	for _, key := range allFields {
		defaults[key] = a.cfg.Env(key)
	}
	saved := map[string]string{}
	raw, err := os.ReadFile(file)
	switch {
	case err == nil:
		var parsed map[string]string
		if err := jsonx.DecodeLenient(bytes.NewReader(raw), &parsed); err != nil {
			return fmt.Errorf("hub: разбор %s: %w", file, err)
		}
		if parsed != nil {
			saved = parsed
		}
	case errors.Is(err, fs.ErrNotExist):
	default:
		return fmt.Errorf("hub: чтение %s: %w", file, err)
	}
	a.conns.mu.Lock()
	a.conns.defaults = defaults
	a.conns.saved = saved
	a.conns.mu.Unlock()
	return nil
}

// persistLocked атомарно пишет connections.json (temp в том же каталоге +
// rename, права 0600) и обновляет saved. Вызывается под a.conns.mu.
func (a *App) persistLocked(values map[string]string) error {
	dir := a.cfg.DataDir
	file := filepath.Join(dir, "connections.json")
	data, err := jsonx.Marshal(values)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "connections-*.json")
	if err != nil {
		return err
	}
	name := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(name)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, file); err != nil {
		return err
	}
	committed = true
	a.conns.saved = values
	return nil
}

// Origin — PUBLIC_URL, если это https-адрес без пути, юзерпароля, query и
// fragment; порт :443 срезается (origin() из hub/connections.py).
func (a *App) Origin() string {
	raw := strings.TrimSpace(a.env("PUBLIC_URL"))
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if strings.ToLower(u.Scheme) != "https" || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.Fragment != "" || strings.Trim(u.Path, "/") != "" {
		return ""
	}
	return "https://" + strings.TrimSuffix(strings.ToLower(u.Host), ":443")
}

// DescribeConnections — группы полей для GET /connections: секретные значения
// скрыты, configured/overridden/подсказки — как в connections.describe().
func (a *App) DescribeConnections() map[string]any {
	a.conns.mu.RLock()
	defer a.conns.mu.RUnlock()
	groups := make([]map[string]any, 0, len(connectionGroups))
	for _, group := range connectionGroups {
		items := make([]map[string]any, 0, len(group.keys))
		hasHermesKey, hasVisionModel, hasIGAccount := false, false, false
		for _, key := range group.keys {
			switch key {
			case "HERMES_KEY":
				hasHermesKey = true
			case "VISION_MODEL":
				hasVisionModel = true
			case "IG_ACCOUNT":
				hasIGAccount = true
			}
			value := a.envLocked(key)
			if value == "" && key == "TG_PUBLISH_BOT" {
				value = a.envLocked("TG_BOT")
			}
			secret := secretFields[key]
			_, overridden := a.conns.saved[key]
			display := ""
			if !secret {
				display = value
			}
			items = append(items, map[string]any{
				"key":        key,
				"secret":     secret,
				"configured": value != "",
				"overridden": overridden,
				"value":      display,
			})
		}
		hint := ""
		switch {
		case hasHermesKey:
			switch {
			case a.envLocked("HERMES_SOCKET") != "":
				hint = "Закрытый локальный прокси"
			case a.gatewayConfiguredLocked():
				hint = "Адрес задан на сервере"
			default:
				hint = "На сервере нужен HERMES_SOCKET или HERMES_URL. Одного ключа недостаточно."
			}
		case hasVisionModel && a.envLocked("VISION_URL") == "":
			hint = "На сервере нужен VISION_URL. Укажите адрес локального Ollama."
		case hasIGAccount:
			hint = "Для личного аккаунта оставьте поля пустыми и используйте ZIP."
		}
		groups = append(groups, map[string]any{"title": group.title, "items": items, "hint": hint})
	}
	return map[string]any{"groups": groups, "paired": a.conns.saved["device"] != ""}
}

// UpdateConnections сохраняет значения полей (nil — удалить ключ) в
// connections.json. При ошибке валидации возвращает имя недопустимого поля
// (или "") и ошибку, оборачивающую ErrInvalid; ошибка записи — обычная
// (в Python OSError → 503 {"error":"storage"}).
func (a *App) UpdateConnections(values map[string]*string) (string, error) {
	a.conns.mu.Lock()
	defer a.conns.mu.Unlock()
	for key := range values {
		if !fieldSet[key] {
			return "", fmt.Errorf("%w: неизвестное поле %q", ErrInvalid, key)
		}
	}
	next := make(map[string]string, len(a.conns.saved)+len(values))
	for key, value := range a.conns.saved {
		next[key] = value
	}
	for key, value := range values {
		if value == nil {
			delete(next, key)
			continue
		}
		if !validField(key, *value) {
			return key, fmt.Errorf("%w: %s", ErrInvalid, key)
		}
		next[key] = *value
	}
	_, alertBot := next["ALERT_BOT"]
	_, alertOwner := next["ALERT_OWNER"]
	if alertBot != alertOwner {
		return "ALERT_OWNER", fmt.Errorf("%w: ALERT_OWNER", ErrInvalid)
	}
	for _, pair := range [][2]string{
		{"TG_PUBLISH_BOT", "TG_CHANNEL"},
		{"LI_TOKEN", "LI_PERSON"},
		{"IG_TOKEN", "IG_ACCOUNT"},
	} {
		token, target := pair[0], pair[1]
		_, tokenInValues := values[token]
		_, targetInValues := values[target]
		if !tokenInValues && !targetInValues {
			continue
		}
		_, tokenInNext := next[token]
		_, targetInNext := next[target]
		if !tokenInNext && !targetInNext {
			continue
		}
		tokenValue := next[token]
		if tokenValue == "" {
			tokenValue = a.conns.defaults[token]
		}
		if tokenValue == "" && token == "TG_PUBLISH_BOT" {
			tokenValue = a.envLocked("TG_BOT")
		}
		if tokenValue == "" {
			return token, fmt.Errorf("%w: %s", ErrInvalid, token)
		}
		targetValue := next[target]
		if targetValue == "" {
			targetValue = a.conns.defaults[target]
		}
		if targetValue == "" {
			return target, fmt.Errorf("%w: %s", ErrInvalid, target)
		}
	}
	if err := a.persistLocked(next); err != nil {
		return "", err
	}
	return "", nil
}

// Alerts — пара бот/владелец для уведомлений: ALERT_* → TG_BOT/TG_OWNER →
// MANAGER_BOT + валидный MANAGER_OWNER (alerts() из Python).
func (a *App) Alerts() (string, string) {
	a.conns.mu.RLock()
	defer a.conns.mu.RUnlock()
	if bot, owner := a.envLocked("ALERT_BOT"), a.envLocked("ALERT_OWNER"); bot != "" && owner != "" {
		return bot, owner
	}
	if bot, owner := a.envLocked("TG_BOT"), a.envLocked("TG_OWNER"); bot != "" || owner != "" {
		return bot, owner
	}
	owner := a.envLocked("MANAGER_OWNER")
	if alertOwnerPattern.MatchString(owner) && a.envLocked("MANAGER_BOT") != "" {
		return a.envLocked("MANAGER_BOT"), owner
	}
	return "", ""
}

// Paired — предъявленный Authorization ("Bearer …") совпадает с
// STUDY_AGENT_TOKEN (≥32 символов) или сохранённым device.
func (a *App) Paired(auth string) bool {
	a.conns.mu.RLock()
	defer a.conns.mu.RUnlock()
	for _, token := range []string{a.envLocked("STUDY_AGENT_TOKEN"), a.conns.saved["device"]} {
		if len(token) >= 32 && hmac.Equal([]byte(auth), []byte("Bearer "+token)) {
			return true
		}
	}
	return false
}

const pairTTL = 300 * time.Second

func randomToken(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		panic(fmt.Sprintf("hub: crypto/rand: %v", err))
	}
	return base64.RawURLEncoding.EncodeToString(buf)
}

// IssuePair — выпустить одноразовый код привязки (secrets.token_urlsafe(18),
// жизнь 300 с) или отозвать устройство (revoke=True). Ошибка записи
// connections.json возвращается наружу (в Python OSError → HTTP 500); при
// ошибке saved и pending/expires не меняются.
func (a *App) IssuePair(revoke bool) (map[string]string, error) {
	a.conns.mu.Lock()
	defer a.conns.mu.Unlock()
	if revoke {
		next := make(map[string]string, len(a.conns.saved))
		for key, value := range a.conns.saved {
			if key != "device" {
				next[key] = value
			}
		}
		if err := a.persistLocked(next); err != nil {
			return nil, err
		}
		a.conns.pending = ""
		a.conns.expires = time.Time{}
		return map[string]string{}, nil
	}
	code := randomToken(18)
	a.conns.pending = code
	a.conns.expires = a.cfg.Now().Add(pairTTL)
	return map[string]string{"code": code}, nil
}

// ExchangePair — обменять действующий код на device-токен (token_urlsafe(36)),
// сохранив его в connections.json. Неверный или просроченный код → ok=false.
// Ошибка записи возвращается наружу, saved и pending/expires не меняются
// (код можно обменять повторно после устранения причины).
func (a *App) ExchangePair(code string) (string, bool, error) {
	a.conns.mu.Lock()
	defer a.conns.mu.Unlock()
	if a.conns.pending == "" || !a.conns.expires.After(a.cfg.Now()) ||
		!hmac.Equal([]byte(a.conns.pending), []byte(code)) {
		return "", false, nil
	}
	token := randomToken(36)
	next := make(map[string]string, len(a.conns.saved)+1)
	for key, value := range a.conns.saved {
		next[key] = value
	}
	next["device"] = token
	if err := a.persistLocked(next); err != nil {
		return "", false, err
	}
	a.conns.pending = ""
	a.conns.expires = time.Time{}
	return token, true, nil
}

// Configured — какие сети публикаций настроены (publish.configured()).
func (a *App) Configured() map[string]bool {
	publicationBot := a.env("TG_PUBLISH_BOT")
	if publicationBot == "" {
		publicationBot = a.env("TG_BOT")
	}
	return map[string]bool{
		"tg": publicationBot != "" && a.env("TG_CHANNEL") != "",
		"x":  a.env("X_TOKEN") != "",
		"li": a.env("LI_TOKEN") != "" && a.env("LI_PERSON") != "",
		"ig": a.env("IG_TOKEN") != "" && a.env("IG_ACCOUNT") != "" &&
			strings.HasPrefix(a.env("PUBLIC_URL"), "https://"),
	}
}

// client — исходящий HTTP-клиент через Config.HTTPClient (httpx.Client по умолчанию).
func (a *App) client(timeout time.Duration, follow bool) *http.Client {
	if a.cfg.HTTPClient != nil {
		return a.cfg.HTTPClient(timeout, follow)
	}
	return httpx.Client(timeout, follow)
}

// baseURL — базовый адрес внешнего сервиса: переопределение из
// Config.BaseURLs (тесты) или продовый адрес из Python.
func (a *App) baseURL(key, prod string) string {
	if override := a.cfg.BaseURLs[key]; override != "" {
		return strings.TrimRight(override, "/")
	}
	return prod
}

var homeOrder = []string{"Immich", "Nextcloud", "Collabora", "Portainer"}

// homes — адреса проверок доступности (homes() из Python).
func (a *App) homes() map[string]string {
	return map[string]string{
		"Immich":    strings.TrimRight(a.envOr("IMMICH_URL", "http://immich-server:2283"), "/") + "/api/server/ping",
		"Nextcloud": a.envOr("CLOUD_CHECK", "http://nextcloud/status.php"),
		"Collabora": a.envOr("OFFICE_CHECK", "https://collabora:9980/hosting/discovery"),
		"Portainer": a.env("PORT_CHECK"),
	}
}

type validator func(body []byte) (bool, error)

type checkOptions struct {
	method   string
	headers  map[string]string
	jsonBody any
	query    url.Values
	host     string
}

// check — HTTP-проверка доступности: GET/POST с таймаутом 5 с без редиректов;
// тексты результатов дословно как в connections.check().
func (a *App) check(ctx context.Context, rawurl string, validate validator, opts checkOptions) string {
	if rawurl == "" {
		return "Не настроено"
	}
	method := opts.method
	if method == "" {
		method = http.MethodGet
	}
	var body io.Reader
	if opts.jsonBody != nil {
		data, err := jsonx.Marshal(opts.jsonBody)
		if err != nil {
			return "Неожиданный ответ"
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawurl, body)
	if err != nil {
		return "Нет связи"
	}
	if opts.jsonBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for key, value := range opts.headers {
		req.Header.Set(key, value)
	}
	if opts.query != nil {
		q := req.URL.Query()
		for key, values := range opts.query {
			for _, value := range values {
				q.Add(key, value)
			}
		}
		req.URL.RawQuery = q.Encode()
	}
	if opts.host != "" {
		req.Host = opts.host
	}
	resp, err := a.client(5*time.Second, false).Do(req)
	if err != nil {
		if isTLSError(err) {
			return "Ошибка TLS"
		}
		return "Нет связи"
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		if isTLSError(err) {
			return "Ошибка TLS"
		}
		return "Нет связи"
	}
	if resp.StatusCode != http.StatusOK {
		return "HTTP " + strconv.Itoa(resp.StatusCode)
	}
	ok, err := validate(data)
	if err != nil {
		// В Python r.json() при битом JSON бросает JSONDecodeError
		// (RequestException) → «Нет связи»; «Неожиданный ответ» — только
		// ошибки формы на валидном JSON.
		if !json.Valid(data) {
			return "Нет связи"
		}
		return "Неожиданный ответ"
	}
	if ok {
		return "Доступно"
	}
	return "Проверьте ответ или модель"
}

func isTLSError(err error) bool {
	var certErr *tls.CertificateVerificationError
	if errors.As(err, &certErr) {
		return true
	}
	var unknown x509.UnknownAuthorityError
	if errors.As(err, &unknown) {
		return true
	}
	var hostname x509.HostnameError
	if errors.As(err, &hostname) {
		return true
	}
	var invalid x509.CertificateInvalidError
	if errors.As(err, &invalid) {
		return true
	}
	var record tls.RecordHeaderError
	if errors.As(err, &record) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "tls:") || strings.Contains(msg, "x509:")
}

// decodeJSON разбирает одно JSON-значение, сохраняя числа как json.Number
// (как int/float в Python — для str(id) и сравнений).
func decodeJSON(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, err
	}
	if err := dec.Decode(&json.RawMessage{}); err != io.EOF {
		if err == nil {
			return nil, errors.New("лишние данные после JSON-значения")
		}
		return nil, err
	}
	return value, nil
}

func jsonIndex(v any, key string) (any, error) {
	object, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("ожидался объект, получено %T", v)
	}
	value, ok := object[key]
	if !ok {
		return nil, fmt.Errorf("нет ключа %q", key)
	}
	return value, nil
}

// jsonGet — m[key] с None для отсутствующего ключа (dict.get в Python);
// не-объект — ошибка (AttributeError).
func jsonGet(v any, key string) (any, error) {
	object, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("ожидался объект, получено %T", v)
	}
	return object[key], nil
}

func jsonStr(v any) (string, error) {
	switch x := v.(type) {
	case string:
		return x, nil
	case json.Number:
		return x.String(), nil
	default:
		return "", fmt.Errorf("ожидалась строка, получено %T", v)
	}
}

func jsonTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case json.Number:
		f, err := x.Float64()
		return err != nil || f != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	default:
		return true
	}
}

func jsonList(v any) ([]any, error) {
	list, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("ожидался список, получено %T", v)
	}
	return list, nil
}

func bearerHeader(token string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + token}
}

func validateNextcloud(data []byte) (bool, error) {
	v, err := decodeJSON(data)
	if err != nil {
		return false, err
	}
	installed, err := jsonIndex(v, "installed")
	if err != nil {
		return false, err
	}
	maintenance, err := jsonGet(v, "maintenance")
	if err != nil {
		return false, err
	}
	return jsonTruthy(installed) && !jsonTruthy(maintenance), nil
}

func validateImmichPing(data []byte) (bool, error) {
	v, err := decodeJSON(data)
	if err != nil {
		return false, err
	}
	res, err := jsonIndex(v, "res")
	if err != nil {
		return false, err
	}
	return res == "pong", nil
}

func validateCollabora(data []byte) (bool, error) {
	return bytes.Contains(data, []byte("wopi-discovery")), nil
}

func validatePortainer(data []byte) (bool, error) {
	v, err := decodeJSON(data)
	if err != nil {
		return false, err
	}
	version, err := jsonGet(v, "Version")
	if err != nil {
		return false, err
	}
	return jsonTruthy(version), nil
}

func validateImmichSearch(data []byte) (bool, error) {
	v, err := decodeJSON(data)
	if err != nil {
		return false, err
	}
	assets, err := jsonIndex(v, "assets")
	if err != nil {
		return false, err
	}
	items, err := jsonIndex(assets, "items")
	if err != nil {
		return false, err
	}
	_, ok := items.([]any)
	return ok, nil
}

func validateImmichAlbum(data []byte) (bool, error) {
	v, err := decodeJSON(data)
	if err != nil {
		return false, err
	}
	assets, err := jsonIndex(v, "assets")
	if err != nil {
		return false, err
	}
	_, ok := assets.([]any)
	return ok, nil
}

func validateDeepSeek(model string) validator {
	return func(data []byte) (bool, error) {
		v, err := decodeJSON(data)
		if err != nil {
			return false, err
		}
		rawData, err := jsonIndex(v, "data")
		if err != nil {
			return false, err
		}
		list, err := jsonList(rawData)
		if err != nil {
			return false, err
		}
		for _, item := range list {
			id, err := jsonIndex(item, "id")
			if err != nil {
				return false, err
			}
			if name, ok := id.(string); ok && name == model {
				return true, nil
			}
		}
		return false, nil
	}
}

func validateOllama(model string) validator {
	return func(data []byte) (bool, error) {
		v, err := decodeJSON(data)
		if err != nil {
			return false, err
		}
		rawModels, err := jsonIndex(v, "models")
		if err != nil {
			return false, err
		}
		list, err := jsonList(rawModels)
		if err != nil {
			return false, err
		}
		for _, item := range list {
			name, err := jsonIndex(item, "name")
			if err != nil {
				return false, err
			}
			if s, ok := name.(string); ok && s == model {
				return true, nil
			}
		}
		return false, nil
	}
}

func validateTelegramPrivate(owner string) validator {
	return func(data []byte) (bool, error) {
		v, err := decodeJSON(data)
		if err != nil {
			return false, err
		}
		result, err := jsonIndex(v, "result")
		if err != nil {
			return false, err
		}
		kind, err := jsonIndex(result, "type")
		if err != nil {
			return false, err
		}
		if kind != "private" {
			return false, nil
		}
		id, err := jsonIndex(result, "id")
		if err != nil {
			return false, err
		}
		s, err := jsonStr(id)
		if err != nil {
			return false, err
		}
		return s == owner, nil
	}
}

func validateTelegramChannel(data []byte) (bool, error) {
	v, err := decodeJSON(data)
	if err != nil {
		return false, err
	}
	result, err := jsonIndex(v, "result")
	if err != nil {
		return false, err
	}
	kind, err := jsonIndex(result, "type")
	if err != nil {
		return false, err
	}
	return kind == "channel", nil
}

func validateX(name string) validator {
	return func(data []byte) (bool, error) {
		v, err := decodeJSON(data)
		if err != nil {
			return false, err
		}
		info, err := jsonIndex(v, "data")
		if err != nil {
			return false, err
		}
		id, err := jsonIndex(info, "id")
		if err != nil {
			return false, err
		}
		if !jsonTruthy(id) {
			return false, nil
		}
		if name == "" {
			return true, nil
		}
		username, err := jsonIndex(info, "username")
		if err != nil {
			return false, err
		}
		s, err := jsonStr(username)
		if err != nil {
			return false, err
		}
		return strings.ToLower(s) == strings.ToLower(strings.TrimLeft(name, "@")), nil
	}
}

func validateLinkedIn(person string) validator {
	return func(data []byte) (bool, error) {
		v, err := decodeJSON(data)
		if err != nil {
			return false, err
		}
		sub, err := jsonIndex(v, "sub")
		if err != nil {
			return false, err
		}
		s, err := jsonStr(sub)
		if err != nil {
			return false, err
		}
		return "urn:li:person:"+s == person, nil
	}
}

func validateInstagram(account string) validator {
	return func(data []byte) (bool, error) {
		v, err := decodeJSON(data)
		if err != nil {
			return false, err
		}
		id, err := jsonIndex(v, "id")
		if err != nil {
			return false, err
		}
		s, err := jsonStr(id)
		if err != nil {
			return false, err
		}
		return s == account, nil
	}
}

// home — проверка домашнего сервиса с валидатором по имени (home() из Python).
func (a *App) home(ctx context.Context, name, rawurl string) string {
	var validate validator
	switch name {
	case "Nextcloud":
		validate = validateNextcloud
	case "Immich":
		validate = validateImmichPing
	case "Collabora":
		validate = validateCollabora
	case "Portainer":
		validate = validatePortainer
	default:
		return "Неожиданный ответ"
	}
	opts := checkOptions{}
	if rawurl == "http://nextcloud/status.php" {
		opts.host = "localhost"
	}
	return a.check(ctx, rawurl, validate, opts)
}

// Diagnose — все проверки подключений (diagnose() из Python): порядок
// задач и тексты статусов дословно, ключи результата — как имена задач.
func (a *App) Diagnose(ctx context.Context) map[string]string {
	type task struct {
		name string
		fn   func() string
	}
	bot, owner := a.Alerts()
	immich := a.envOr("IMMICH_URL", "http://immich-server:2283")
	immichKey := a.env("IMMICH_KEY")
	homes := a.homes()
	var tasks []task
	for _, name := range homeOrder {
		name, rawurl := name, homes[name]
		if rawurl == "" {
			continue
		}
		tasks = append(tasks, task{name, func() string { return a.home(ctx, name, rawurl) }})
	}
	immichSearchURL := ""
	if immichKey != "" {
		immichSearchURL = strings.TrimRight(immich, "/") + "/api/search/metadata"
	}
	tasks = append(tasks, task{"Immich · поиск", func() string {
		return a.check(ctx, immichSearchURL, validateImmichSearch, checkOptions{
			method:   http.MethodPost,
			headers:  map[string]string{"x-api-key": immichKey},
			jsonBody: map[string]any{"size": 1, "visibility": "timeline"},
		})
	}})
	tasks = append(tasks, task{"DeepSeek", func() string {
		key := a.env("DEEPSEEK_API_KEY")
		rawurl := ""
		if key != "" {
			rawurl = a.baseURL("deepseek", "https://api.deepseek.com") + "/models"
		}
		model := a.env("DEEPSEEK_MODEL")
		if model == "" {
			model = "deepseek-flash"
		}
		return a.check(ctx, rawurl, validateDeepSeek(model), checkOptions{headers: bearerHeader(key)})
	}})
	tasks = append(tasks, task{"Hermes · Gateway", func() string { return a.checkGateway(ctx) }})
	tasks = append(tasks, task{"Ollama", func() string {
		rawurl := ""
		if vision := a.env("VISION_URL"); vision != "" {
			rawurl = strings.TrimRight(vision, "/") + "/api/tags"
		}
		model := a.env("VISION_MODEL")
		if model == "" {
			model = "gemma3:4b"
		}
		return a.check(ctx, rawurl, validateOllama(model), checkOptions{})
	}})
	telegramURL := ""
	if bot != "" && owner != "" {
		telegramURL = a.baseURL("telegram", "https://api.telegram.org") + "/bot" + bot + "/getChat"
	}
	tasks = append(tasks, task{"Telegram · личный чат", func() string {
		return a.check(ctx, telegramURL, validateTelegramPrivate(owner), checkOptions{
			method:   http.MethodPost,
			jsonBody: map[string]any{"chat_id": owner},
		})
	}})
	publicationBot := a.env("TG_PUBLISH_BOT")
	if publicationBot == "" {
		publicationBot = a.env("TG_BOT")
	}
	channel := a.env("TG_CHANNEL")
	if publicationBot != "" && channel != "" {
		telegramURL := a.baseURL("telegram", "https://api.telegram.org") + "/bot" + publicationBot + "/getChat"
		tasks = append(tasks, task{"Telegram · канал", func() string {
			return a.check(ctx, telegramURL, validateTelegramChannel, checkOptions{
				method:   http.MethodPost,
				jsonBody: map[string]any{"chat_id": channel},
			})
		}})
	}
	if token := a.env("X_TOKEN"); token != "" {
		xName := a.env("X_NAME")
		rawurl := a.baseURL("x", "https://api.x.com") + "/2/users/me"
		tasks = append(tasks, task{"X · профиль", func() string {
			return a.check(ctx, rawurl, validateX(xName), checkOptions{headers: bearerHeader(token)})
		}})
	}
	if token := a.env("LI_TOKEN"); token != "" {
		person := a.env("LI_PERSON")
		rawurl := a.baseURL("linkedin", "https://api.linkedin.com") + "/v2/userinfo"
		tasks = append(tasks, task{"LinkedIn · профиль (OpenID)", func() string {
			return a.check(ctx, rawurl, validateLinkedIn(person), checkOptions{headers: bearerHeader(token)})
		}})
	}
	if token, account := a.env("IG_TOKEN"), a.env("IG_ACCOUNT"); token != "" && account != "" {
		version := a.envOr("IG_VERSION", "v24.0")
		rawurl := a.baseURL("instagram", "https://graph.instagram.com") + "/" + version + "/" + account
		tasks = append(tasks, task{"Instagram · профиль", func() string {
			return a.check(ctx, rawurl, validateInstagram(account), checkOptions{
				headers: bearerHeader(token),
				query:   url.Values{"fields": {"id"}},
			})
		}})
	}
	if album, key := a.env("IMMICH_ALBUM"), a.env("IMMICH_KEY"); album != "" && key != "" {
		rawurl := strings.TrimRight(immich, "/") + "/api/albums/" + album
		tasks = append(tasks, task{"Immich · альбом", func() string {
			return a.check(ctx, rawurl, validateImmichAlbum, checkOptions{headers: map[string]string{"x-api-key": key}})
		}})
	}
	result := make(map[string]string, len(tasks)+1)
	for _, t := range tasks {
		result[t.name] = t.fn()
	}
	a.conns.mu.RLock()
	device := a.conns.saved["device"]
	a.conns.mu.RUnlock()
	switch {
	case device != "":
		result["Hermes · курсы"] = "Устройство привязано"
	case len(a.env("STUDY_AGENT_TOKEN")) >= 32:
		result["Hermes · курсы"] = "Токен задан"
	default:
		result["Hermes · курсы"] = "Нет привязки"
	}
	return result
}
