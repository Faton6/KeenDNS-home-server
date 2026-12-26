package homeapp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Faton6/home-lab/internal/jsonx"
)

// lab.py: узкий прокси /lab/* к lab-bridge и Orbit (кроме /lab/catalog*,
// который обслуживает catalogclient.go).
const (
	labTimeout      = 25 * time.Second
	labTokenRead    = "LAB_TOKEN_READ"
	labTokenControl = "LAB_TOKEN_CONTROL"
	labMaxInt       = 1<<63 - 1
)

// pyFloat — float64, который в JSON пишется как float Python (json.dumps):
// всегда с дробной частью («100.0», «2.5», «10000000.0»), тогда как
// encoding/json печатает целочисленные float без «.0» («100»). Поля-float
// pydantic-моделей Orbit (cap/amount) в эталоне уходят наверх именно так
// (model_dump → json.dumps); сверка T20 показала расхождение вида числа.
// Диапазон полей — 0..1e7, поэтому 'f' без экспоненты совпадает с repr
// Python; крошечные (<1e-4) значения в этих полях не встречаются.
type pyFloat float64

func (f pyFloat) MarshalJSON() ([]byte, error) {
	value := float64(f)
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return nil, fmt.Errorf("homeapp: pyFloat: не число (%v)", value)
	}
	text := strconv.FormatFloat(value, 'f', -1, 64)
	if !strings.ContainsAny(text, ".eE") {
		text += ".0"
	}
	return []byte(text), nil
}

// pyFloatDefault — float-поле pydantic с дефолтом 0: пока поле не передано в
// запросе, pydantic (validate_default=False) отдаёт в model_dump целое 0, а
// переданное значение (даже 0) приводит к float. Поэтому незаданный Cap
// уходит как 0, заданный — как «0.0»/«100.0» (сверка T20: lab/orbit/change,
// providers, providers/{pid}/edit).
type pyFloatDefault struct {
	Set   bool
	Value float64
}

func (f pyFloatDefault) MarshalJSON() ([]byte, error) {
	if !f.Set {
		return []byte("0"), nil
	}
	return pyFloat(f.Value).MarshalJSON()
}

var (
	labActionPattern  = regexp.MustCompile(`^(start|stop|restart)$`)
	labJobPattern     = regexp.MustCompile(`^[a-f0-9]{12}$`)
	labKeyIDPattern   = regexp.MustCompile(`^[a-f0-9\-]{36}$`)
	labKeyNamePattern = regexp.MustCompile(`^[A-Za-z0-9 _\-]{1,40}$`)
)

var (
	labUpdateTargets = map[string]bool{
		"hub": true, "homarr": true, "immich": true, "homeapp": true,
	}
	labModules = map[string]bool{
		"hub": true, "orbit": true, "omniroute": true, "hermes": true,
		"nextcloud": true, "docmost": true, "music": true,
	}
	labOrbitActions = map[string]bool{
		"refresh-trusted": true, "user": true, "provider": true, "rules": true,
		"usage": true, "refresh": true, "remove-user": true,
		"remove-provider": true, "reset": true, "edit": true, "rotate": true,
	}
	labOrbitModes = map[string]bool{"auto": true, "both": true, "home": true, "lte": true}
)

// --- Strict-модели lab.py: разбор полей jsonObject ---

// value — разбор JSON-значения поля через json.Decoder с UseNumber.
func (o jsonObject) value(key string) (any, bool) {
	raw, ok := o[key]
	if !ok {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, false
	}
	return value, true
}

// number — строгое число Strict-модели: только JSON-число (int или float),
// bool/строка/словарь/список запрещены (pydantic strict=True).
func (o jsonObject) number(key string) (float64, bool) {
	raw, ok := o[key]
	if !ok {
		return 0, false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return 0, false
	}
	first := trimmed[0]
	if first != '-' && (first < '0' || first > '9') {
		return 0, false
	}
	value, err := strconv.ParseFloat(string(trimmed), 64)
	if err != nil {
		return 0, false
	}
	return value, true
}

// stringList — список строк Strict-модели (list[str]).
func (o jsonObject) stringList(key string) ([]string, bool) {
	value, ok := o.value(key)
	if !ok {
		return nil, false
	}
	items, ok := value.([]any)
	if !ok {
		return nil, false
	}
	result := make([]string, 0, len(items))
	for _, item := range items {
		text, ok := item.(string)
		if !ok {
			return nil, false
		}
		result = append(result, text)
	}
	return result, true
}

// validStrLen — length в pydantic: число символов (кодовых точек).
func validStrLen(value string, minLen, maxLen int) bool {
	n := utf8.RuneCountInString(value)
	return n >= minLen && n <= maxLen
}

func (o jsonObject) optStr(key, def string, maxLen int) (string, bool) {
	if _, has := o[key]; !has {
		return def, true
	}
	value, ok := o.str(key)
	if !ok || !validStrLen(value, 0, maxLen) {
		return "", false
	}
	return value, true
}

func (o jsonObject) optInt(key string, def, min, max int64) (int64, bool) {
	if _, has := o[key]; !has {
		return def, true
	}
	value, ok := o.integer(key)
	if !ok || value < min || value > max {
		return 0, false
	}
	return value, true
}

func (o jsonObject) optNumber(key string, def, min, max float64) (float64, bool) {
	if _, has := o[key]; !has {
		return def, true
	}
	value, ok := o.number(key)
	if !ok || value < min || value > max {
		return 0, false
	}
	return value, true
}

func (o jsonObject) optBool(key string, def bool) (bool, bool) {
	if _, has := o[key]; !has {
		return def, true
	}
	value, ok := o.boolean(key)
	if !ok {
		return false, false
	}
	return value, true
}

// parseNetworks — dict[str, list[str]] | None.
func parseNetworks(value any) (map[string][]string, bool) {
	if value == nil {
		return nil, true
	}
	object, ok := value.(map[string]any)
	if !ok {
		return nil, false
	}
	result := make(map[string][]string, len(object))
	for key, raw := range object {
		items, ok := raw.([]any)
		if !ok {
			return nil, false
		}
		list := make([]string, 0, len(items))
		for _, item := range items {
			text, ok := item.(string)
			if !ok {
				return nil, false
			}
			list = append(list, text)
		}
		result[key] = list
	}
	return result, true
}

// parseReadings — dict[int, float] | None. Pydantic 2.x в strict-режиме
// отклоняет строковые JSON-ключи для dict[int, float], поэтому валидны
// только null и пустой объект.
func parseReadings(value any) (map[int64]float64, bool) {
	if value == nil {
		return nil, true
	}
	object, ok := value.(map[string]any)
	if !ok || len(object) != 0 {
		return nil, false
	}
	return map[int64]float64{}, true
}

// --- Модели запросов ---

type orbitChange struct {
	Action     string              `json:"action"`
	TrustedRef string              `json:"trusted_ref"`
	UID        int64               `json:"uid"`
	PID        int64               `json:"pid"`
	Name       string              `json:"name"`
	Data       string              `json:"data"`
	Mode       string              `json:"mode"`
	Cap        pyFloatDefault      `json:"cap"`
	Priority   int64               `json:"priority"`
	Services   []string            `json:"services"`
	Domains    []string            `json:"domains"`
	Networks   map[string][]string `json:"networks"`
	Readings   map[int64]float64   `json:"readings"`
	Modern     bool                `json:"modern"`
}

type orbitUser struct {
	Name       string
	Endpoint   string
	TrustedRef string
}

type orbitEndpoint struct {
	Endpoint   string
	TrustedRef string
}

type orbitProvider struct {
	Name     string
	Data     string
	Mode     string
	Priority int64
	Cap      pyFloatDefault
}

type orbitProviderEdit struct {
	Priority int64
	Cap      pyFloatDefault
}

type orbitRules struct {
	Services string
	Domains  string
	Modern   string
}

type orbitUsage struct {
	UID    int64
	PID    int64
	Amount float64
}

type modulePower struct {
	Hours int64 `json:"hours"`
	Days  int64 `json:"days"`
}

type orbitUserPayload struct {
	Action     string `json:"action"`
	Name       string `json:"name"`
	Data       string `json:"data"`
	TrustedRef string `json:"trusted_ref"`
}

type orbitUserEndpointPayload struct {
	Action     string `json:"action"`
	UID        int64  `json:"uid"`
	Name       any    `json:"name"`
	Data       string `json:"data"`
	TrustedRef string `json:"trusted_ref"`
}

type orbitUIDPayload struct {
	Action string `json:"action"`
	UID    int64  `json:"uid"`
}

type orbitPIDPayload struct {
	Action string `json:"action"`
	PID    int64  `json:"pid"`
}

type orbitProviderPayload struct {
	Action   string         `json:"action"`
	Name     string         `json:"name"`
	Data     string         `json:"data"`
	Mode     string         `json:"mode"`
	Priority int64          `json:"priority"`
	Cap      pyFloatDefault `json:"cap"`
}

type orbitProviderEditPayload struct {
	Action   string         `json:"action"`
	PID      int64          `json:"pid"`
	Priority int64          `json:"priority"`
	Cap      pyFloatDefault `json:"cap"`
}

type orbitRulesPayload struct {
	Action   string   `json:"action"`
	Services []string `json:"services"`
	Domains  []string `json:"domains"`
	Modern   bool     `json:"modern"`
}

type orbitUsagePayload struct {
	Action string  `json:"action"`
	UID    int64   `json:"uid"`
	PID    int64   `json:"pid"`
	Cap    pyFloat `json:"cap"`
}

func parseOrbitChange(obj jsonObject) (orbitChange, bool) {
	if !obj.only("action", "trusted_ref", "uid", "pid", "name", "data",
		"mode", "cap", "priority", "services", "domains", "networks",
		"readings", "modern") {
		return orbitChange{}, false
	}
	action, ok := obj.str("action")
	if !ok || !labOrbitActions[action] {
		return orbitChange{}, false
	}
	change := orbitChange{Action: action, Mode: "auto", Priority: 1}
	if change.TrustedRef, ok = obj.optStr("trusted_ref", "", 32); !ok {
		return orbitChange{}, false
	}
	if change.UID, ok = obj.optInt("uid", 0, 0, labMaxInt); !ok {
		return orbitChange{}, false
	}
	if change.PID, ok = obj.optInt("pid", 0, 0, labMaxInt); !ok {
		return orbitChange{}, false
	}
	if change.Name, ok = obj.optStr("name", "", 60); !ok {
		return orbitChange{}, false
	}
	if change.Data, ok = obj.optStr("data", "", 4000000); !ok {
		return orbitChange{}, false
	}
	if _, has := obj["mode"]; has {
		mode, ok := obj.str("mode")
		if !ok || !labOrbitModes[mode] {
			return orbitChange{}, false
		}
		change.Mode = mode
	}
	rawCap, ok := obj.optNumber("cap", 0, 0, 1e7)
	if !ok {
		return orbitChange{}, false
	}
	_, capSet := obj["cap"]
	change.Cap = pyFloatDefault{Set: capSet, Value: rawCap}
	if change.Priority, ok = obj.optInt("priority", 1, 1, 999); !ok {
		return orbitChange{}, false
	}
	change.Services = make([]string, 0)
	if _, has := obj["services"]; has {
		list, ok := obj.stringList("services")
		if !ok {
			return orbitChange{}, false
		}
		change.Services = list
	}
	change.Domains = make([]string, 0)
	if _, has := obj["domains"]; has {
		list, ok := obj.stringList("domains")
		if !ok {
			return orbitChange{}, false
		}
		change.Domains = list
	}
	if value, has := obj.value("networks"); has {
		networks, ok := parseNetworks(value)
		if !ok {
			return orbitChange{}, false
		}
		change.Networks = networks
	}
	if value, has := obj.value("readings"); has {
		readings, ok := parseReadings(value)
		if !ok {
			return orbitChange{}, false
		}
		change.Readings = readings
	}
	if change.Modern, ok = obj.optBool("modern", false); !ok {
		return orbitChange{}, false
	}
	return change, true
}

func parseOrbitUser(obj jsonObject) (orbitUser, bool) {
	if !obj.only("name", "endpoint", "trusted_ref") {
		return orbitUser{}, false
	}
	name, ok := obj.str("name")
	if !ok || !validStrLen(name, 1, 60) {
		return orbitUser{}, false
	}
	user := orbitUser{Name: name}
	if user.Endpoint, ok = obj.optStr("endpoint", "", 4000000); !ok {
		return orbitUser{}, false
	}
	if user.TrustedRef, ok = obj.optStr("trusted_ref", "", 32); !ok {
		return orbitUser{}, false
	}
	return user, true
}

func parseOrbitEndpoint(obj jsonObject) (orbitEndpoint, bool) {
	if !obj.only("endpoint", "trusted_ref") {
		return orbitEndpoint{}, false
	}
	endpoint := orbitEndpoint{}
	var ok bool
	if endpoint.Endpoint, ok = obj.optStr("endpoint", "", 4000000); !ok {
		return orbitEndpoint{}, false
	}
	if endpoint.TrustedRef, ok = obj.optStr("trusted_ref", "", 32); !ok {
		return orbitEndpoint{}, false
	}
	return endpoint, true
}

func parseOrbitProvider(obj jsonObject) (orbitProvider, bool) {
	if !obj.only("name", "data", "mode", "priority", "cap") {
		return orbitProvider{}, false
	}
	name, ok := obj.str("name")
	if !ok || !validStrLen(name, 1, 60) {
		return orbitProvider{}, false
	}
	data, ok := obj.str("data")
	if !ok || !validStrLen(data, 5, 4000000) {
		return orbitProvider{}, false
	}
	provider := orbitProvider{Name: name, Data: data, Mode: "auto", Priority: 1}
	if _, has := obj["mode"]; has {
		mode, ok := obj.str("mode")
		if !ok || !labOrbitModes[mode] {
			return orbitProvider{}, false
		}
		provider.Mode = mode
	}
	if provider.Priority, ok = obj.optInt("priority", 1, 1, 999); !ok {
		return orbitProvider{}, false
	}
	providerCap, ok := obj.optNumber("cap", 0, 0, 1e7)
	if !ok {
		return orbitProvider{}, false
	}
	_, providerCapSet := obj["cap"]
	provider.Cap = pyFloatDefault{Set: providerCapSet, Value: providerCap}
	return provider, true
}

func parseOrbitProviderEdit(obj jsonObject) (orbitProviderEdit, bool) {
	if !obj.only("priority", "cap") {
		return orbitProviderEdit{}, false
	}
	edit := orbitProviderEdit{Priority: 1}
	var ok bool
	if edit.Priority, ok = obj.optInt("priority", 1, 1, 999); !ok {
		return orbitProviderEdit{}, false
	}
	editCap, ok := obj.optNumber("cap", 0, 0, 1e7)
	if !ok {
		return orbitProviderEdit{}, false
	}
	_, editCapSet := obj["cap"]
	edit.Cap = pyFloatDefault{Set: editCapSet, Value: editCap}
	return edit, true
}

func parseOrbitRules(obj jsonObject) (orbitRules, bool) {
	if !obj.only("services", "domains", "modern") {
		return orbitRules{}, false
	}
	rules := orbitRules{Modern: "0"}
	var ok bool
	if rules.Services, ok = obj.optStr("services", "", 300); !ok {
		return orbitRules{}, false
	}
	if rules.Domains, ok = obj.optStr("domains", "", 4000); !ok {
		return orbitRules{}, false
	}
	if rules.Modern, ok = obj.optStr("modern", "0", 5); !ok {
		return orbitRules{}, false
	}
	return rules, true
}

func parseOrbitUsage(obj jsonObject) (orbitUsage, bool) {
	if !obj.only("uid", "pid", "amount") {
		return orbitUsage{}, false
	}
	usage := orbitUsage{}
	var ok bool
	uid, ok := obj.integer("uid")
	if !ok || uid < 1 {
		return orbitUsage{}, false
	}
	usage.UID = uid
	pid, ok := obj.integer("pid")
	if !ok || pid < 1 {
		return orbitUsage{}, false
	}
	usage.PID = pid
	amount, ok := obj.number("amount")
	if !ok || amount < 0 || amount > 1e6 {
		return orbitUsage{}, false
	}
	usage.Amount = amount
	return usage, true
}

func parseModulePower(obj jsonObject) (modulePower, bool) {
	if !obj.only("hours", "days") {
		return modulePower{}, false
	}
	power := modulePower{}
	var ok bool
	if power.Hours, ok = obj.optInt("hours", 0, 0, 168); !ok {
		return modulePower{}, false
	}
	if power.Days, ok = obj.optInt("days", 0, 0, 365); !ok {
		return modulePower{}, false
	}
	return power, true
}

// --- Вызовы апстримов ---

// labBridge — _bridge из lab.py: LAB_URL и токен (≥32 символов), иначе 503.
func (a *api) labBridge(tokenName string) (string, string, *httpErr) {
	base := strings.TrimRight(a.cfg.env("LAB_URL"), "/")
	token := a.cfg.env(tokenName)
	if base == "" || utf8.RuneCountInString(token) < 32 {
		return "", "", fail(http.StatusServiceUnavailable, "lab bridge is not configured")
	}
	return base, token, nil
}

// labCall — _call из lab.py: запрос к lab-bridge, json.loads ответа и
// маппинг кодов (400/409/422 как есть, 401 → 502, 404 → 404, ≥400 → 502).
func (a *api) labCall(method, path, tokenName string, query url.Values, body any) (any, int, *httpErr) {
	base, token, e := a.labBridge(tokenName)
	if e != nil {
		return nil, 0, e
	}
	target := base + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var reader io.Reader
	if body != nil {
		encoded, err := jsonx.Marshal(body)
		if err != nil {
			return nil, 0, internalErr(fmt.Errorf("homeapp: lab: marshal: %w", err))
		}
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequest(method, target, reader)
	if err != nil {
		return nil, 0, fail(http.StatusBadGateway, "lab bridge is unreachable")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := a.cfg.client(labTimeout, false)
	resp, err := client.Do(req)
	if err != nil {
		client.CloseIdleConnections()
		return nil, 0, fail(http.StatusBadGateway, "lab bridge is unreachable")
	}
	defer func() {
		resp.Body.Close()
		client.CloseIdleConnections()
	}()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, 0, fail(http.StatusBadGateway, "lab bridge is unreachable")
	}
	// response.json() в httpx: одно значение json.loads, ошибка → 502.
	data, err := readCatalogJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, 0, fail(http.StatusBadGateway, "lab bridge returned invalid data")
	}
	status := resp.StatusCode
	if status == http.StatusBadRequest || status == http.StatusConflict ||
		status == http.StatusUnprocessableEntity {
		detail := "rejected"
		if object, ok := data.(map[string]any); ok {
			if value, has := object["error"]; has && pyTruthy(value) {
				detail = pyStr(value)
			}
		}
		return nil, 0, fail(status, pyRuneSlice(detail, 160))
	}
	if status == http.StatusUnauthorized {
		return nil, 0, fail(http.StatusBadGateway, "lab bridge rejected the configured token")
	}
	if status == http.StatusNotFound {
		return nil, 0, fail(http.StatusNotFound, "lab bridge has no such operation")
	}
	if status >= http.StatusBadRequest {
		return nil, 0, fail(http.StatusBadGateway, "lab bridge rejected the request")
	}
	return data, status, nil
}

// labOrbitURL — _orbit_url из lab.py: ORBIT_URL только http:// и ≤80 символов.
func (a *api) labOrbitURL() (string, *httpErr) {
	base := strings.TrimRight(a.cfg.env("ORBIT_URL"), "/")
	if !strings.HasPrefix(base, "http://") || utf8.RuneCountInString(base) > 80 {
		return "", fail(http.StatusServiceUnavailable, "orbit adapter is not configured")
	}
	return base, nil
}

// labOrbit — _orbit из lab.py: X-Orbit: 1; 400/409/503 как есть,
// 404 → 404, прочие ≥400 → 502, json ошибка → 502 invalid data.
func (a *api) labOrbit(method, path string, body any) (any, *httpErr) {
	base, e := a.labOrbitURL()
	if e != nil {
		return nil, e
	}
	var reader io.Reader
	if body != nil {
		encoded, err := jsonx.Marshal(body)
		if err != nil {
			return nil, internalErr(fmt.Errorf("homeapp: orbit: marshal: %w", err))
		}
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequest(method, base+path, reader)
	if err != nil {
		return nil, fail(http.StatusBadGateway, "orbit is unreachable")
	}
	req.Header.Set("X-Orbit", "1")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := a.cfg.client(labTimeout, false)
	resp, err := client.Do(req)
	if err != nil {
		client.CloseIdleConnections()
		return nil, fail(http.StatusBadGateway, "orbit is unreachable")
	}
	defer func() {
		resp.Body.Close()
		client.CloseIdleConnections()
	}()
	switch resp.StatusCode {
	case http.StatusBadRequest, http.StatusConflict, http.StatusServiceUnavailable:
		return nil, fail(resp.StatusCode, "orbit rejected the change")
	case http.StatusNotFound:
		return nil, fail(http.StatusNotFound, "orbit: not found")
	}
	if resp.StatusCode >= http.StatusBadRequest {
		return nil, fail(http.StatusBadGateway, "orbit returned an error")
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fail(http.StatusBadGateway, "orbit is unreachable")
	}
	data, err := readCatalogJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, fail(http.StatusBadGateway, "orbit returned invalid data")
	}
	return data, nil
}

// --- Вспомогательные функции маршрутов ---

func (a *api) labProxy(w http.ResponseWriter, method, path, tokenName string, query url.Values, body any, status int) *httpErr {
	data, _, e := a.labCall(method, path, tokenName, query, body)
	if e != nil {
		return e
	}
	jsonx.Write(w, status, "", data)
	return nil
}

func (a *api) labOrbitWrite(w http.ResponseWriter, method, path string, body any) *httpErr {
	data, e := a.labOrbit(method, path, body)
	if e != nil {
		return e
	}
	jsonx.Write(w, http.StatusOK, "", data)
	return nil
}

func labQueryInt(r *http.Request, name string, def, min, max int64) (int64, *httpErr) {
	raw, has := queryValue(r.URL.Query(), name)
	if !has {
		return def, nil
	}
	value, ok := laxInt(raw)
	if !ok || value < min || value > max {
		return 0, invalidRequest()
	}
	return value, nil
}

func labQuery(name string, value int64) url.Values {
	return url.Values{name: []string{strconv.FormatInt(value, 10)}}
}

// splitDomains — re.split(r"[\s,;]+", s) с фильтром пустых (orbit_rules).
func splitDomains(s string) []string {
	result := make([]string, 0)
	start := -1
	flush := func(end int) {
		if start >= 0 && end > start {
			if token := strings.TrimSpace(s[start:end]); token != "" {
				result = append(result, token)
			}
		}
		start = -1
	}
	for i, r := range s {
		if r == ',' || r == ';' || unicode.IsSpace(r) {
			if start >= 0 {
				flush(i)
			}
			continue
		}
		if start < 0 {
			start = i
		}
	}
	if start >= 0 {
		flush(len(s))
	}
	return result
}

// pyIDEquals — u.get("id") == uid в Python (числа и bool-эквиваленты).
func pyIDEquals(value any, uid int64) bool {
	switch x := value.(type) {
	case json.Number:
		f, err := strconv.ParseFloat(string(x), 64)
		return err == nil && f == float64(uid)
	case bool:
		if x {
			return uid == 1
		}
		return uid == 0
	default:
		return false
	}
}

// readOptionalBodyObject читает тело как Strict-объект; пустое тело или
// JSON null → nil (FastAPI: body: ModulePower | None = None). Content-Type
// проверяется только при непустом теле — как FastAPI.
func readOptionalBodyObject(r *http.Request) (jsonObject, *httpErr) {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, invalidRequest()
	}
	if len(raw) == 0 {
		return nil, nil
	}
	if !jsonContentTypeValid(r) {
		return nil, invalidRequest()
	}
	if string(bytes.TrimSpace(raw)) == "null" {
		return nil, nil
	}
	var obj map[string]json.RawMessage
	if err := jsonx.DecodeStrict(bytes.NewReader(raw), &obj); err != nil || obj == nil {
		return nil, invalidRequest()
	}
	return jsonObject(obj), nil
}

// --- lab-bridge: GET-прокси ---

func (a *api) labHermesStatus(w http.ResponseWriter, r *http.Request) *httpErr {
	return a.labProxy(w, http.MethodGet, "/hermes/status", labTokenRead, nil, nil, http.StatusOK)
}

func (a *api) labHermesLogs(w http.ResponseWriter, r *http.Request) *httpErr {
	tail, e := labQueryInt(r, "tail", 100, 1, 100)
	if e != nil {
		return e
	}
	return a.labProxy(w, http.MethodGet, "/hermes/logs", labTokenRead, labQuery("tail", tail), nil, http.StatusOK)
}

func (a *api) labJob(w http.ResponseWriter, r *http.Request) *httpErr {
	jobID := r.PathValue("job_id")
	if !labJobPattern.MatchString(jobID) {
		return fail(http.StatusUnprocessableEntity, "invalid job id")
	}
	return a.labProxy(w, http.MethodGet, "/jobs/"+jobID, labTokenRead, nil, nil, http.StatusOK)
}

func (a *api) labServices(w http.ResponseWriter, r *http.Request) *httpErr {
	return a.labProxy(w, http.MethodGet, "/services/status", labTokenRead, nil, nil, http.StatusOK)
}

func (a *api) labOmnirouteStatus(w http.ResponseWriter, r *http.Request) *httpErr {
	return a.labProxy(w, http.MethodGet, "/omniroute/status", labTokenRead, nil, nil, http.StatusOK)
}

func (a *api) labOmnirouteErrors(w http.ResponseWriter, r *http.Request) *httpErr {
	limit, e := labQueryInt(r, "limit", 20, 1, 50)
	if e != nil {
		return e
	}
	return a.labProxy(w, http.MethodGet, "/omniroute/errors", labTokenRead, labQuery("limit", limit), nil, http.StatusOK)
}

func (a *api) labOmnirouteNewKey(w http.ResponseWriter, r *http.Request) *httpErr {
	return a.labProxy(w, http.MethodGet, "/omniroute/new-key", labTokenRead, nil, nil, http.StatusOK)
}

func (a *api) labWeekbackupStatus(w http.ResponseWriter, r *http.Request) *httpErr {
	return a.labProxy(w, http.MethodGet, "/weekbackup/status", labTokenRead, nil, nil, http.StatusOK)
}

func (a *api) labWeekbackupLogs(w http.ResponseWriter, r *http.Request) *httpErr {
	tail, e := labQueryInt(r, "tail", 40, 1, 100)
	if e != nil {
		return e
	}
	return a.labProxy(w, http.MethodGet, "/weekbackup/logs", labTokenRead, labQuery("tail", tail), nil, http.StatusOK)
}

func (a *api) labNetworkStatus(w http.ResponseWriter, r *http.Request) *httpErr {
	return a.labProxy(w, http.MethodGet, "/network/status", labTokenRead, nil, nil, http.StatusOK)
}

func (a *api) labLocalAIStatus(w http.ResponseWriter, r *http.Request) *httpErr {
	return a.labProxy(w, http.MethodGet, "/host/local-ai/status", labTokenRead, nil, nil, http.StatusOK)
}

func (a *api) labUpdatesStatus(w http.ResponseWriter, r *http.Request) *httpErr {
	return a.labProxy(w, http.MethodGet, "/updates/status", labTokenRead, nil, nil, http.StatusOK)
}

func (a *api) labModulesStatus(w http.ResponseWriter, r *http.Request) *httpErr {
	return a.labProxy(w, http.MethodGet, "/modules/status", labTokenRead, nil, nil, http.StatusOK)
}

// --- lab-bridge: POST-действия ---

func (a *api) labHermesAction(w http.ResponseWriter, r *http.Request) *httpErr {
	action := r.PathValue("action")
	if !labActionPattern.MatchString(action) {
		return fail(http.StatusUnprocessableEntity, "unsupported action")
	}
	return a.labProxy(w, http.MethodPost, "/hermes/"+action, labTokenControl, nil, nil, http.StatusAccepted)
}

func (a *api) labOmnirouteKeyCreate(w http.ResponseWriter, r *http.Request) *httpErr {
	obj, e := readBodyObject(r)
	if e != nil {
		return e
	}
	name, ok := obj.str("name")
	if !ok {
		return fail(http.StatusUnprocessableEntity, "invalid key name")
	}
	trimmed := strings.TrimSpace(name)
	if !labKeyNamePattern.MatchString(trimmed) {
		return fail(http.StatusUnprocessableEntity, "invalid key name")
	}
	return a.labProxy(w, http.MethodPost, "/omniroute/keys", labTokenControl, nil,
		map[string]any{"name": trimmed}, http.StatusCreated)
}

func (a *api) labOmnirouteKeyRevoke(w http.ResponseWriter, r *http.Request) *httpErr {
	keyID := r.PathValue("key_id")
	if !labKeyIDPattern.MatchString(keyID) {
		return fail(http.StatusUnprocessableEntity, "invalid key id")
	}
	return a.labProxy(w, http.MethodPost, "/omniroute/keys/"+keyID, labTokenControl, nil, nil, http.StatusOK)
}

func (a *api) labOmnirouteAction(w http.ResponseWriter, r *http.Request) *httpErr {
	action := r.PathValue("action")
	if !labActionPattern.MatchString(action) {
		return fail(http.StatusUnprocessableEntity, "unsupported action")
	}
	return a.labProxy(w, http.MethodPost, "/omniroute/"+action, labTokenControl, nil, nil, http.StatusAccepted)
}

func (a *api) labWeekbackupAction(w http.ResponseWriter, r *http.Request) *httpErr {
	action := r.PathValue("action")
	if action != "local" && action != "cloud" && action != "verify" {
		return fail(http.StatusUnprocessableEntity, "unsupported action")
	}
	return a.labProxy(w, http.MethodPost, "/weekbackup/"+action, labTokenControl, nil, nil, http.StatusAccepted)
}

func (a *api) labLocalAIWol(w http.ResponseWriter, r *http.Request) *httpErr {
	return a.labProxy(w, http.MethodPost, "/wol/local-ai", labTokenControl, nil, nil, http.StatusAccepted)
}

func (a *api) labUpdatesAction(w http.ResponseWriter, r *http.Request, suffix string) *httpErr {
	target := r.PathValue("target")
	if !labUpdateTargets[target] {
		return fail(http.StatusUnprocessableEntity, "unsupported target")
	}
	return a.labProxy(w, http.MethodPost, "/updates/"+target+suffix, labTokenControl, nil, nil, http.StatusAccepted)
}

func (a *api) labUpdatesRun(w http.ResponseWriter, r *http.Request) *httpErr {
	return a.labUpdatesAction(w, r, "")
}

func (a *api) labUpdatesFix(w http.ResponseWriter, r *http.Request) *httpErr {
	return a.labUpdatesAction(w, r, "/fix")
}

func (a *api) labModuleSwitch(w http.ResponseWriter, r *http.Request) *httpErr {
	obj, e := readOptionalBodyObject(r)
	if e != nil {
		return e
	}
	var power *modulePower
	if obj != nil {
		parsed, ok := parseModulePower(obj)
		if !ok {
			return invalidRequest()
		}
		power = &parsed
	}
	name := r.PathValue("name")
	if !labModules[name] {
		return fail(http.StatusUnprocessableEntity, "unsupported module")
	}
	action := r.PathValue("action")
	if action != "on" && action != "off" {
		return fail(http.StatusUnprocessableEntity, "unsupported action")
	}
	var payload any = map[string]any{}
	if power != nil {
		payload = *power
	}
	return a.labProxy(w, http.MethodPost, "/modules/"+name+"/"+action, labTokenControl, nil, payload, http.StatusOK)
}

// --- Orbit ---

func (a *api) labOrbitState(w http.ResponseWriter, r *http.Request) *httpErr {
	return a.labOrbitWrite(w, http.MethodGet, "/api", nil)
}

func (a *api) labOrbitChange(w http.ResponseWriter, r *http.Request) *httpErr {
	obj, e := readBodyObject(r)
	if e != nil {
		return e
	}
	change, ok := parseOrbitChange(obj)
	if !ok {
		return invalidRequest()
	}
	return a.labOrbitWrite(w, http.MethodPost, "/api", change)
}

func (a *api) labOrbitUserAdd(w http.ResponseWriter, r *http.Request) *httpErr {
	obj, e := readBodyObject(r)
	if e != nil {
		return e
	}
	user, ok := parseOrbitUser(obj)
	if !ok {
		return invalidRequest()
	}
	payload := orbitUserPayload{
		Action: "user", Name: user.Name, Data: user.Endpoint, TrustedRef: user.TrustedRef,
	}
	return a.labOrbitWrite(w, http.MethodPost, "/api", payload)
}

func (a *api) labOrbitUserAction(w http.ResponseWriter, r *http.Request, action string) *httpErr {
	uid, e := pathInt(r, "uid")
	if e != nil {
		return e
	}
	if uid < 1 {
		return fail(http.StatusUnprocessableEntity, "invalid user")
	}
	return a.labOrbitWrite(w, http.MethodPost, "/api", orbitUIDPayload{Action: action, UID: uid})
}

func (a *api) labOrbitUserRotate(w http.ResponseWriter, r *http.Request) *httpErr {
	return a.labOrbitUserAction(w, r, "rotate")
}

func (a *api) labOrbitUserRemove(w http.ResponseWriter, r *http.Request) *httpErr {
	return a.labOrbitUserAction(w, r, "remove-user")
}

func (a *api) labOrbitUserEndpoint(w http.ResponseWriter, r *http.Request) *httpErr {
	uid, e := pathInt(r, "uid")
	if e != nil {
		return e
	}
	obj, e := readBodyObject(r)
	if e != nil {
		return e
	}
	body, ok := parseOrbitEndpoint(obj)
	if !ok {
		return invalidRequest()
	}
	state, e := a.labOrbit(http.MethodGet, "/api", nil)
	if e != nil {
		return e
	}
	stateObj, ok := state.(map[string]any)
	if !ok {
		return internalErr(fmt.Errorf("homeapp: orbit: state не словарь (%T)", state))
	}
	usersValue, has := stateObj["users"]
	if !has {
		return fail(http.StatusNotFound, "orbit user not found")
	}
	if usersValue == nil {
		return internalErr(fmt.Errorf("homeapp: orbit: users = null"))
	}
	users, ok := usersValue.([]any)
	if !ok {
		return internalErr(fmt.Errorf("homeapp: orbit: users не список (%T)", usersValue))
	}
	var found map[string]any
	for _, raw := range users {
		user, ok := raw.(map[string]any)
		if !ok {
			return internalErr(fmt.Errorf("homeapp: orbit: пользователь не словарь (%T)", raw))
		}
		if pyIDEquals(user["id"], uid) {
			found = user
			break
		}
	}
	if found == nil {
		return fail(http.StatusNotFound, "orbit user not found")
	}
	name, has := found["name"]
	if !has {
		return internalErr(fmt.Errorf("homeapp: orbit: у пользователя %d нет name", uid))
	}
	payload := orbitUserEndpointPayload{
		Action: "user", UID: uid, Name: name, Data: body.Endpoint, TrustedRef: body.TrustedRef,
	}
	return a.labOrbitWrite(w, http.MethodPost, "/api", payload)
}

func (a *api) labOrbitProviderAdd(w http.ResponseWriter, r *http.Request) *httpErr {
	obj, e := readBodyObject(r)
	if e != nil {
		return e
	}
	provider, ok := parseOrbitProvider(obj)
	if !ok {
		return invalidRequest()
	}
	payload := orbitProviderPayload{
		Action: "provider", Name: provider.Name, Data: provider.Data,
		Mode: provider.Mode, Priority: provider.Priority, Cap: provider.Cap,
	}
	return a.labOrbitWrite(w, http.MethodPost, "/api", payload)
}

func (a *api) labOrbitProviderEdit(w http.ResponseWriter, r *http.Request) *httpErr {
	pid, e := pathInt(r, "pid")
	if e != nil {
		return e
	}
	obj, e := readBodyObject(r)
	if e != nil {
		return e
	}
	edit, ok := parseOrbitProviderEdit(obj)
	if !ok {
		return invalidRequest()
	}
	payload := orbitProviderEditPayload{
		Action: "edit", PID: pid, Priority: edit.Priority, Cap: edit.Cap,
	}
	return a.labOrbitWrite(w, http.MethodPost, "/api", payload)
}

func (a *api) labOrbitProviderOp(w http.ResponseWriter, r *http.Request) *httpErr {
	pid, e := pathInt(r, "pid")
	if e != nil {
		return e
	}
	op := r.PathValue("op")
	action := map[string]string{
		"refresh": "refresh", "reset": "reset", "remove": "remove-provider",
	}[op]
	if action == "" || pid < 1 {
		return fail(http.StatusUnprocessableEntity, "unsupported provider action")
	}
	return a.labOrbitWrite(w, http.MethodPost, "/api", orbitPIDPayload{Action: action, PID: pid})
}

func (a *api) labOrbitRules(w http.ResponseWriter, r *http.Request) *httpErr {
	obj, e := readBodyObject(r)
	if e != nil {
		return e
	}
	rules, ok := parseOrbitRules(obj)
	if !ok {
		return invalidRequest()
	}
	state, e := a.labOrbit(http.MethodGet, "/api", nil)
	if e != nil {
		return e
	}
	stateObj, ok := state.(map[string]any)
	if !ok {
		return internalErr(fmt.Errorf("homeapp: orbit: state не словарь (%T)", state))
	}
	known := map[string]bool{}
	if servicesValue := stateObj["services"]; pyTruthy(servicesValue) {
		servicesObj, ok := servicesValue.(map[string]any)
		if !ok {
			return internalErr(fmt.Errorf("homeapp: orbit: services не словарь (%T)", servicesValue))
		}
		for key := range servicesObj {
			known[key] = true
		}
	}
	services := make([]string, 0)
	for _, part := range strings.Split(rules.Services, ",") {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			continue
		}
		if !known[trimmed] {
			return fail(http.StatusUnprocessableEntity, "unknown service")
		}
		services = append(services, trimmed)
	}
	modern := rules.Modern == "1" || rules.Modern == "true" ||
		rules.Modern == "on" || rules.Modern == "yes"
	payload := orbitRulesPayload{
		Action: "rules", Services: services, Domains: splitDomains(rules.Domains), Modern: modern,
	}
	return a.labOrbitWrite(w, http.MethodPost, "/api", payload)
}

func (a *api) labOrbitUsage(w http.ResponseWriter, r *http.Request) *httpErr {
	obj, e := readBodyObject(r)
	if e != nil {
		return e
	}
	usage, ok := parseOrbitUsage(obj)
	if !ok {
		return invalidRequest()
	}
	payload := orbitUsagePayload{Action: "usage", UID: usage.UID, PID: usage.PID, Cap: pyFloat(usage.Amount)}
	return a.labOrbitWrite(w, http.MethodPost, "/api", payload)
}
