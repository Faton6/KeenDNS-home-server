package bridge

// OmniRoute-адаптер lab-bridge — порт omni_* из lab_bridge.py: пароль
// INITIAL_PASSWORD из ~/.omniroute/.env debian-пользователя (debianFile),
// логин с cookie-сессией на 30 минут, один повтор логина на 401, блокировка
// входа по 429 Retry-After и пауза 180 с после 401 логина, статус
// /omniroute/status, ошибки /omniroute/errors, одноразовый ключ 300 с,
// создание/удаление ключей и действия start/stop/restart. Исходящий HTTP —
// через Config.HTTPClient (httpx.Client по умолчанию), базовый адрес —
// Config.BaseURLs["omniroute"] / env OMNI_URL (прод-дефолт
// http://127.0.0.1:20128), таймауты 15 с (логин) и 20 с (вызовы).

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Faton6/home-lab/internal/jsonx"
)

const (
	omniUnit          = "omniroute.service"
	omniEnvPath       = "/home/debian/.omniroute/.env"
	omniDefaultURL    = "http://127.0.0.1:20128"
	omniLoginTimeout  = 15 * time.Second
	omniCallTimeout   = 20 * time.Second
	omniSessionTTL    = 1800.0 // сессия-cookie, 30 мин
	omniLoginPause    = 180.0  // пауза после 401 логина
	omniRetryDefault  = 60     // Retry-After по умолчанию
	omniNewKeyTTL     = 300.0  // одноразовый ключ, 5 мин
	omniErrorBodyMax  = 300    // sanitize(body)[:300]
	omniErrorTextMax  = 160    // result["error"] = str(...)[:160]
	omniErrorsMax     = 50     // omni_errors: min(50, limit)
	omniListProviders = 20
	omniListCombos    = 20
	omniListKeys      = 50
)

// omniState — сессия OmniRoute (omni_session в Python): cookie, срок
// действия и blocked_until под общим мьютексом (session_lock: вызовы
// сериализуются, как один замок вокруг omni_call).
type omniState struct {
	mu           sync.Mutex
	cookie       *string
	expires      float64
	blockedUntil float64
}

// omniBlockedBody — форма ответа omni_call при активной блокировке входа:
// {"error": "...", "retry_after": N} с кодом 429 (map, как dict в Python:
// порядок ключей error, retry_after совпадает с алфавитным).
func omniBlockedBody(message string, wait int64) map[string]any {
	return map[string]any{"error": message, "retry_after": wait}
}

func omniErrorBody(message string) map[string]any {
	return map[string]any{"error": message}
}

// omniUnitInfo — unit из omni_status: {**show(unit), "uptime": ...}.
type omniUnitInfo struct {
	unitState
	Uptime string `json:"uptime"`
}

type omniUsageInfo struct {
	Requests  int64   `json:"requests"`
	Tokens    int64   `json:"tokens"`
	Cost      pyFloat `json:"cost"`
	OkPct     pyFloat `json:"ok_pct"`
	Fallbacks int64   `json:"fallbacks"`
}

type omniProviderInfo struct {
	ID       any    `json:"id"`
	Name     string `json:"name"`
	Provider any    `json:"provider"`
	Active   bool   `json:"active"`
	Test     any    `json:"test"`
	BaseURL  string `json:"baseUrl"`
}

type omniComboInfo struct {
	ID       any    `json:"id"`
	Name     string `json:"name"`
	Strategy string `json:"strategy"`
	Models   int    `json:"models"`
	Active   bool   `json:"active"`
}

type omniKeyInfo struct {
	ID      any    `json:"id"`
	Name    string `json:"name"`
	Models  int    `json:"models"`
	NoLog   bool   `json:"noLog"`
	Created string `json:"created"`
}

type omniLogEntry struct {
	Time      string `json:"time"`
	Level     string `json:"level"`
	Component string `json:"component"`
	Message   string `json:"message"`
}

type omniErrorsOK struct {
	Entries []omniLogEntry `json:"entries"`
}

type omniErrorsFail struct {
	Entries []omniLogEntry `json:"entries"`
	Error   string         `json:"error"`
}

type omniNewKeyResponse struct {
	Key any `json:"key"`
}

type omniKeyCreateResponse struct {
	ID   any `json:"id"`
	Name any `json:"name"`
}

type omniKeyPayload struct {
	Name string `json:"name"`
}

type omniLoginPayload struct {
	Password string `json:"password"`
}

type okResponse struct {
	OK bool `json:"ok"`
}

var (
	omniKeyNameRe = regexp.MustCompile(`^[A-Za-z0-9 _\-]{1,40}\z`)
	omniKeyIDRe   = regexp.MustCompile(`^[a-f0-9\-]{36}\z`)
)

// omniPassword — omni_password(): INITIAL_PASSWORD из ~/.omniroute/.env
// debian-пользователя (sudo -n -u debian /usr/bin/cat, timeout 5 с через
// debianFile); значение без пробелов по краям и внешних двойных/одинарных
// кавычек.
func (s *Server) omniPassword() string {
	out, ok := s.debianFile(omniEnvPath)
	if !ok || out == "" {
		return ""
	}
	for _, line := range pySplitLines(out) {
		if strings.HasPrefix(line, "INITIAL_PASSWORD=") {
			_, value, _ := strings.Cut(line, "=")
			value = strings.TrimSpace(value)
			value = strings.Trim(value, `"`)
			value = strings.Trim(value, "'")
			return value
		}
	}
	return ""
}

// retryAfterSeconds — int(float(Retry-After or 60)) с минимумом 1: пустое
// или нечисловое значение → 60 (как int(float(...)) в omni_login).
func retryAfterSeconds(header string) int64 {
	wait := int64(omniRetryDefault)
	if header != "" {
		if f, err := strconv.ParseFloat(strings.TrimSpace(header), 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			wait = int64(f)
		}
	}
	if wait < 1 {
		wait = 1
	}
	return wait
}

// omniLogin — omni_login(): POST /api/auth/login с паролем из .env
// (timeout 15 с). 429 → blocked_until = now + Retry-After (дефолт 60, ≥1) и
// ошибка с wait; 401 → пауза 180 с (не копим неудачные попытки); прочие
// не-2xx → «OmniRoute login HTTP N»; сеть → «OmniRoute недоступен»;
// cookie — первые части Set-Cookie через "; ", без "auth_token=" →
// «omniroute login failed». Вызывается под s.omni.mu.
func (s *Server) omniLogin() (string, error) {
	password := s.omniPassword()
	if password == "" {
		return "", fmt.Errorf("omniroute password unavailable")
	}
	body, err := jsonx.Marshal(omniLoginPayload{Password: password})
	if err != nil {
		return "", fmt.Errorf("OmniRoute недоступен")
	}
	req, err := http.NewRequest(http.MethodPost, s.omniURL+"/api/auth/login", bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("OmniRoute недоступен")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.httpClient(omniLoginTimeout, true).Do(req)
	if err != nil {
		return "", fmt.Errorf("OmniRoute недоступен")
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		wait := retryAfterSeconds(resp.Header.Get("Retry-After"))
		s.omni.blockedUntil = s.nowSec() + float64(wait)
		return "", fmt.Errorf("вход в OmniRoute заблокирован после неудачных попыток, повтор через %d с", wait)
	case resp.StatusCode == http.StatusUnauthorized:
		s.omni.blockedUntil = s.nowSec() + omniLoginPause
		return "", fmt.Errorf("OmniRoute отклонил пароль входа (проверьте INITIAL_PASSWORD)")
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		return "", fmt.Errorf("OmniRoute login HTTP %d", resp.StatusCode)
	}
	cookies := resp.Header.Values("Set-Cookie")
	parts := make([]string, 0, len(cookies))
	for _, cookie := range cookies {
		first, _, _ := strings.Cut(cookie, ";")
		parts = append(parts, first)
	}
	header := strings.Join(parts, "; ")
	if !strings.Contains(header, "auth_token=") {
		return "", fmt.Errorf("omniroute login failed")
	}
	s.omni.blockedUntil = 0
	return header, nil
}

// omniCall — omni_call(method, path, payload=None, timeout=20): вызов
// /api/... с Cookie сессии под общим мьютексом (session_lock). Сессия
// обновляется при отсутствии/истечении cookie (30 мин); активная блокировка
// входа → (429, {"error", "retry_after"}) без обращения к апстриму; ошибка
// логина → (503, {"error"}); 401 на первой попытке → сброс cookie и один
// повтор; не-2xx → (код, {"error": sanitize(body)[:300]}); сеть, таймаут,
// обрыв, не-UTF-8 или битый JSON → (0, {"error": "omniroute unreachable"}).
func (s *Server) omniCall(method, path string, payload any, timeout time.Duration) (int, any) {
	s.omni.mu.Lock()
	defer s.omni.mu.Unlock()
	for attempt := 1; attempt <= 2; attempt++ {
		if s.omni.cookie == nil || s.omni.expires < s.nowSec() {
			if s.omni.blockedUntil > s.nowSec() {
				wait := int64(s.omni.blockedUntil-s.nowSec()) + 1
				return http.StatusTooManyRequests, omniBlockedBody(
					fmt.Sprintf("вход в OmniRoute временно заблокирован, повтор через %d с", wait), wait)
			}
			cookie, err := s.omniLogin()
			if err != nil {
				return http.StatusServiceUnavailable, omniErrorBody(err.Error())
			}
			s.omni.cookie = &cookie
			s.omni.expires = s.nowSec() + omniSessionTTL
		}
		var reqBody io.Reader
		if payload != nil {
			data, err := jsonx.Marshal(payload)
			if err != nil {
				return 0, omniErrorBody("omniroute unreachable")
			}
			reqBody = bytes.NewReader(data)
		}
		req, err := http.NewRequest(method, s.omniURL+path, reqBody)
		if err != nil {
			return 0, omniErrorBody("omniroute unreachable")
		}
		req.Header.Set("Cookie", *s.omni.cookie)
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := s.httpClient(timeout, true).Do(req)
		if err != nil {
			return 0, omniErrorBody("omniroute unreachable")
		}
		if resp.StatusCode == http.StatusUnauthorized && attempt == 1 {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			s.omni.cookie = nil
			continue
		}
		raw, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return resp.StatusCode, omniErrorBody(truncRunes(Sanitize(string(raw)), omniErrorBodyMax))
		}
		if readErr != nil || !utf8.Valid(raw) {
			return 0, omniErrorBody("omniroute unreachable")
		}
		if len(raw) == 0 {
			return resp.StatusCode, nil
		}
		value, err := decodeJSON(raw)
		if err != nil {
			return 0, omniErrorBody("omniroute unreachable")
		}
		return resp.StatusCode, value
	}
	return 0, omniErrorBody("omniroute unreachable")
}

// omniStatus — omni_status(): show(omniroute.service) + uptime, затем
// /api/monitoring/health; при не-200/не-объекте — reachable=false и error из
// ответа (sanitize уже сделан в omniCall, здесь [:160]), иначе version,
// health, uptime (round), usage из /api/usage/analytics?range=24h,
// providers (/api/providers, connections[:20]), combos (/api/combos,
// combos[:20]), keys (/api/keys, keys[:50]) с обрезками 40/40/30/80/10.
// Порядок ключей ответа — как порядок вставки в Python dict (ordered).
func (s *Server) omniStatus() (*ordered, error) {
	unit, err := s.show(omniUnit)
	if err != nil {
		return nil, err
	}
	result := newOrdered().
		set("unit", omniUnitInfo{unitState: unit, Uptime: s.uptimeOf(unit.PID)}).
		set("reachable", false)
	code, healthAny := s.omniCall(http.MethodGet, "/api/monitoring/health", nil, omniCallTimeout)
	health, healthOK := healthAny.(map[string]any)
	if code != http.StatusOK || !healthOK {
		if healthOK && jsonTruthy(health["error"]) {
			result.set("error", truncRunes(pyStr(health["error"]), omniErrorTextMax))
		}
		return result, nil
	}
	result.set("reachable", true)
	system, err := pyDictOrEmpty(health["system"])
	if err != nil {
		return nil, err
	}
	result.set("version", pyStrOr(system["version"], "—"))
	result.set("health", pyStrOr(health["status"], "unknown"))
	uptimeFloat, err := pyFloatOr(system["uptime"], 0)
	if err != nil {
		return nil, err
	}
	result.set("uptime", int64(math.RoundToEven(uptimeFloat)))

	_, usageAny := s.omniCall(http.MethodGet, "/api/usage/analytics?range=24h", nil, omniCallTimeout)
	if usage, ok := usageAny.(map[string]any); ok {
		if summary, ok := usage["summary"].(map[string]any); ok {
			info, err := omniUsageFromSummary(summary)
			if err != nil {
				return nil, err
			}
			result.set("usage", info)
		}
	}

	_, providersAny := s.omniCall(http.MethodGet, "/api/providers", nil, omniCallTimeout)
	providers := make([]omniProviderInfo, 0)
	if envelope, ok := providersAny.(map[string]any); ok {
		items, err := pyListOrEmpty(envelope["connections"])
		if err != nil {
			return nil, err
		}
		if len(items) > omniListProviders {
			items = items[:omniListProviders]
		}
		for _, item := range items {
			p, ok := item.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("bridge: omni_status: провайдер не объект (%T)", item)
			}
			baseURL := ""
			if psdValue := p["providerSpecificData"]; jsonTruthy(psdValue) {
				psd, ok := psdValue.(map[string]any)
				if !ok {
					return nil, fmt.Errorf("bridge: omni_status: providerSpecificData не объект (%T)", psdValue)
				}
				baseURL = truncRunes(pyStrOr(psd["baseUrl"], ""), 80)
			}
			providers = append(providers, omniProviderInfo{
				ID:       p["id"],
				Name:     truncRunes(pyStr(p["name"]), 40),
				Provider: p["provider"],
				Active:   jsonTruthy(p["isActive"]),
				Test:     p["testStatus"],
				BaseURL:  baseURL,
			})
		}
	}
	result.set("providers", providers)

	_, combosAny := s.omniCall(http.MethodGet, "/api/combos", nil, omniCallTimeout)
	combos := make([]omniComboInfo, 0)
	if envelope, ok := combosAny.(map[string]any); ok {
		items, err := pyListOrEmpty(envelope["combos"])
		if err != nil {
			return nil, err
		}
		if len(items) > omniListCombos {
			items = items[:omniListCombos]
		}
		for _, item := range items {
			c, ok := item.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("bridge: omni_status: комбо не объект (%T)", item)
			}
			strategy := c["strategy"]
			if !jsonTruthy(strategy) {
				strategy = c["routingStrategy"]
			}
			models, err := pyLenOrZero(c["models"])
			if err != nil {
				return nil, err
			}
			active := true
			if value, exists := c["isActive"]; exists {
				active = jsonTruthy(value)
			}
			combos = append(combos, omniComboInfo{
				ID:       c["id"],
				Name:     truncRunes(pyStr(c["name"]), 40),
				Strategy: truncRunes(pyStrOr(strategy, ""), 30),
				Models:   models,
				Active:   active,
			})
		}
	}
	result.set("combos", combos)

	_, keysAny := s.omniCall(http.MethodGet, "/api/keys", nil, omniCallTimeout)
	keys := make([]omniKeyInfo, 0)
	if envelope, ok := keysAny.(map[string]any); ok {
		items, err := pyListOrEmpty(envelope["keys"])
		if err != nil {
			return nil, err
		}
		if len(items) > omniListKeys {
			items = items[:omniListKeys]
		}
		for _, item := range items {
			k, ok := item.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("bridge: omni_status: ключ не объект (%T)", item)
			}
			models, err := pyLenOrZero(k["allowedModels"])
			if err != nil {
				return nil, err
			}
			keys = append(keys, omniKeyInfo{
				ID:      k["id"],
				Name:    truncRunes(pyStr(k["name"]), 40),
				Models:  models,
				NoLog:   jsonTruthy(k["noLog"]),
				Created: truncRunes(pyStrOr(k["createdAt"], ""), 10),
			})
		}
	}
	result.set("keys", keys)
	return result, nil
}

// omniUsageFromSummary — поля usage из summary аналитики: int(v or 0) для
// totalRequests/totalTokens/fallbackCount, float(v or 0) для
// totalCost/successRatePct (нечисловое → ValueError → ошибка → 500).
func omniUsageFromSummary(summary map[string]any) (omniUsageInfo, error) {
	requests, err := pyIntOr(summary["totalRequests"], 0)
	if err != nil {
		return omniUsageInfo{}, err
	}
	tokens, err := pyIntOr(summary["totalTokens"], 0)
	if err != nil {
		return omniUsageInfo{}, err
	}
	cost, err := pyFloatOr(summary["totalCost"], 0)
	if err != nil {
		return omniUsageInfo{}, err
	}
	okPct, err := pyFloatOr(summary["successRatePct"], 0)
	if err != nil {
		return omniUsageInfo{}, err
	}
	fallbacks, err := pyIntOr(summary["fallbackCount"], 0)
	if err != nil {
		return omniUsageInfo{}, err
	}
	return omniUsageInfo{
		Requests:  requests,
		Tokens:    tokens,
		Cost:      pyFloat(cost),
		OkPct:     pyFloat(okPct),
		Fallbacks: fallbacks,
	}, nil
}

// pyDictOrEmpty — (value or {}) с последующим .get в Python: ложное
// значение → пустой объект, истинное не-объект → AttributeError (ошибка →
// 500).
func pyDictOrEmpty(value any) (map[string]any, error) {
	if !jsonTruthy(value) {
		return map[string]any{}, nil
	}
	m, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("bridge: ожидался объект, получено %T", value)
	}
	return m, nil
}

// pyListOrEmpty — (value or []) перед срезом/перебором: ложное значение →
// пустой список, истинное не-список → TypeError/AttributeError в Python
// (ошибка → 500).
func pyListOrEmpty(value any) ([]any, error) {
	if !jsonTruthy(value) {
		return []any{}, nil
	}
	list, ok := value.([]any)
	if !ok {
		return nil, fmt.Errorf("bridge: ожидался список, получено %T", value)
	}
	return list, nil
}

// pyLenOrZero — len(value or []): ложное → 0; список/объект → длина,
// строка → число символов (как len(str) в Python); число/true → TypeError
// (ошибка → 500).
func pyLenOrZero(value any) (int, error) {
	if !jsonTruthy(value) {
		return 0, nil
	}
	switch x := value.(type) {
	case []any:
		return len(x), nil
	case string:
		return utf8.RuneCountInString(x), nil
	case map[string]any:
		return len(x), nil
	default:
		return 0, fmt.Errorf("bridge: len(%T)", value)
	}
}

// omniErrors — omni_errors(limit=20): limit = max(1, min(50, int(limit or
// 20))) (нечисловой → ValueError → 500); GET /api/logs/console?limit=100;
// не-200/не-список → {"entries": [], "error": "logs unavailable"}; фильтр
// уровней error/warn/warning (lower), time — [:19] с заменой T на пробел,
// level [:8], component [:24], message — sanitize + [:200]; entries[:limit].
func (s *Server) omniErrors(limitParam string) (any, error) {
	limit := int64(20)
	if limitParam != "" {
		parsed, err := pyIntString(limitParam)
		if err != nil {
			return nil, fmt.Errorf("bridge: omni_errors: limit: %w", err)
		}
		limit = parsed
	}
	if limit < 1 {
		limit = 1
	}
	if limit > omniErrorsMax {
		limit = omniErrorsMax
	}
	code, logsAny := s.omniCall(http.MethodGet, "/api/logs/console?limit=100", nil, omniCallTimeout)
	logs, ok := logsAny.([]any)
	if code != http.StatusOK || !ok {
		return omniErrorsFail{Entries: make([]omniLogEntry, 0), Error: "logs unavailable"}, nil
	}
	entries := make([]omniLogEntry, 0, len(logs))
	for _, item := range logs {
		e, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("bridge: omni_errors: запись лога не объект (%T)", item)
		}
		level := pyStrOr(e["level"], "")
		if !isOmniErrorLevel(level) {
			continue
		}
		entries = append(entries, omniLogEntry{
			Time:      strings.ReplaceAll(truncRunes(pyStrOr(e["timestamp"], ""), 19), "T", " "),
			Level:     truncRunes(level, 8),
			Component: truncRunes(pyStrOr(e["component"], ""), 24),
			Message:   truncRunes(Sanitize(pyStrOr(e["message"], "")), 200),
		})
	}
	if int64(len(entries)) > limit {
		entries = entries[:limit]
	}
	return omniErrorsOK{Entries: entries}, nil
}

func isOmniErrorLevel(level string) bool {
	switch strings.ToLower(level) {
	case "error", "warn", "warning":
		return true
	}
	return false
}

// omniNewKey — GET /omniroute/new-key: одноразовая выдача ключа, созданного
// POST /omniroute/keys (хранится 300 с: new_key["expires"] > now); чтение
// всегда сбрасывает значение и срок.
func (s *Server) omniNewKey() omniNewKeyResponse {
	now := s.nowSec()
	s.newKeyMu.Lock()
	var value any
	if s.newKeyExpires > now {
		value = s.newKeyValue
	}
	s.newKeyValue = nil
	s.newKeyExpires = 0
	s.newKeyMu.Unlock()
	return omniNewKeyResponse{Key: value}
}

// omniCreateKey — POST /omniroute/keys: имя = str(payload["name"] or
// "").strip() по regex [A-Za-z0-9 _-]{1,40} (иначе 422 invalid key name);
// POST /api/keys {"name": ...}; audit omniroute/key-create с кодом; код не
// 200/201 или ответ не объект → 502 "omniroute rejected key creation" (тело
// апстрима не отдаётся); иначе data["key"] кладётся в одноразовое
// хранилище на 300 с и ответ 201 {"id", "name"}. Тело не объект —
// AttributeError в Python → ошибка (500).
func (s *Server) omniCreateKey(payload any) (int, any, error) {
	fields, ok := payload.(map[string]any)
	if !ok {
		return 0, nil, fmt.Errorf("bridge: /omniroute/keys: тело не объект (%T)", payload)
	}
	name := strings.TrimSpace(pyStrOr(fields["name"], ""))
	if !omniKeyNameRe.MatchString(name) {
		return http.StatusUnprocessableEntity, errorResponse{Error: "invalid key name"}, nil
	}
	code, data := s.omniCall(http.MethodPost, "/api/keys", omniKeyPayload{Name: name}, omniCallTimeout)
	s.audit(newOrdered().
		set("action", "omniroute/key-create").
		set("result", code).
		set("name", name))
	dataMap, isMap := data.(map[string]any)
	if (code != http.StatusOK && code != http.StatusCreated) || !isMap {
		return http.StatusBadGateway, errorResponse{Error: "omniroute rejected key creation"}, nil
	}
	s.newKeyMu.Lock()
	s.newKeyValue = dataMap["key"]
	s.newKeyExpires = s.nowSec() + omniNewKeyTTL
	s.newKeyMu.Unlock()
	return http.StatusCreated, omniKeyCreateResponse{ID: dataMap["id"], Name: dataMap["name"]}, nil
}

// omniDeleteKey — POST /omniroute/keys/{id}: id по regex [a-f0-9-]{36}
// (иначе 422 invalid key id); DELETE /api/keys/{id}; audit
// omniroute/key-delete с кодом; код != 200 → 502 "omniroute rejected key
// deletion"; иначе 200 {"ok": true}.
func (s *Server) omniDeleteKey(keyID string) (int, any, error) {
	if !omniKeyIDRe.MatchString(keyID) {
		return http.StatusUnprocessableEntity, errorResponse{Error: "invalid key id"}, nil
	}
	code, _ := s.omniCall(http.MethodDelete, "/api/keys/"+keyID, nil, omniCallTimeout)
	s.audit(newOrdered().
		set("action", "omniroute/key-delete").
		set("result", code).
		set("id", keyID))
	if code != http.StatusOK {
		return http.StatusBadGateway, errorResponse{Error: "omniroute rejected key deletion"}, nil
	}
	return http.StatusOK, okResponse{OK: true}, nil
}
