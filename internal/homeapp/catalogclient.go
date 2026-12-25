package homeapp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"time"
	"unicode/utf8"

	"github.com/Faton6/home-lab/internal/httpx"
	"github.com/Faton6/home-lab/internal/jsonx"
)

// catalog.py: узкий прокси /lab/catalog* к home-catalog через unix-сокет.
const catalogTimeout = 48 * time.Second

var catalogIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// boolean — строгое bool-поле Strict-модели: только JSON true/false.
func (o jsonObject) boolean(key string) (bool, bool) {
	raw, ok := o[key]
	if !ok {
		return false, false
	}
	switch string(bytes.TrimSpace(raw)) {
	case "true":
		return true, true
	case "false":
		return false, true
	}
	return false, false
}

// catalogPlan — Plan(App): id + port 1024..65535 (Strict).
type catalogPlan struct {
	ID   string `json:"id"`
	Port int64  `json:"port"`
}

// catalogInstall — Install(Plan): + revision < 2^52 и confirm: true (Strict).
type catalogInstall struct {
	ID       string `json:"id"`
	Port     int64  `json:"port"`
	Revision int64  `json:"revision"`
	Confirm  bool   `json:"confirm"`
}

// catalogMapping — Mapping(App): домен для приложения (Strict).
type catalogMapping struct {
	ID     string `json:"id"`
	DNS    string `json:"dns"`
	Port   int64  `json:"port"`
	Active bool   `json:"active"`
}

// readCatalogJSON — json.loads ответа каталога: одно значение, без хвоста.
func readCatalogJSON(r io.Reader) (any, error) {
	raw, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, fmt.Errorf("homeapp: catalog: лишние данные после JSON")
	}
	return value, nil
}

// catalogCall — call() из catalog.py: POST http://catalog/<path> через
// /run/home-catalog/api.sock, 48 с, без редиректов и прокси из env.
func (a *api) catalogCall(path string, payload any) (any, int, *httpErr) {
	if payload == nil {
		payload = struct{}{}
	}
	body, err := jsonx.Marshal(payload)
	if err != nil {
		return nil, 0, internalErr(fmt.Errorf("homeapp: catalog: marshal: %w", err))
	}
	client := httpx.UnixClient(a.cfg.unixSocket(), catalogTimeout)
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	defer client.CloseIdleConnections()
	req, err := http.NewRequest(http.MethodPost, "http://catalog/"+path, bytes.NewReader(body))
	if err != nil {
		return nil, 0, fail(http.StatusServiceUnavailable, "Служба каталога недоступна.")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, fail(http.StatusServiceUnavailable, "Служба каталога недоступна.")
	}
	defer resp.Body.Close()
	data, err := readCatalogJSON(resp.Body)
	if err != nil {
		return nil, 0, fail(http.StatusServiceUnavailable, "Служба каталога недоступна.")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		object, ok := data.(map[string]any)
		if !ok {
			// В Python data.get("detail") на не-словаре — AttributeError → 500.
			return nil, 0, internalErr(fmt.Errorf("homeapp: catalog: ошибка не словарь (%T)", data))
		}
		detail, has := object["detail"]
		if !has {
			return nil, 0, fail(resp.StatusCode, "Ошибка каталога.")
		}
		if text, isString := detail.(string); isString {
			return nil, 0, &httpErr{status: resp.StatusCode, detail: text, forceJSON: true}
		}
		return nil, 0, &httpErr{status: resp.StatusCode, detailValue: detail, hasDetailValue: true}
	}
	return data, resp.StatusCode, nil
}

func parseCatalogPlan(obj jsonObject) (catalogPlan, bool) {
	id, ok := obj.str("id")
	if !ok || !catalogIDPattern.MatchString(id) {
		return catalogPlan{}, false
	}
	port, ok := obj.integer("port")
	if !ok || port < 1024 || port > 65535 {
		return catalogPlan{}, false
	}
	return catalogPlan{ID: id, Port: port}, true
}

// catalogState — GET /lab/catalog.
func (a *api) catalogState(w http.ResponseWriter, r *http.Request) *httpErr {
	data, _, e := a.catalogCall("catalog", nil)
	if e != nil {
		return e
	}
	jsonx.Write(w, http.StatusOK, "", data)
	return nil
}

// catalogPlan — POST /lab/catalog/plan.
func (a *api) catalogPlan(w http.ResponseWriter, r *http.Request) *httpErr {
	obj, e := readBodyObject(r)
	if e != nil {
		return e
	}
	if !obj.only("id", "port") {
		return invalidRequest()
	}
	plan, ok := parseCatalogPlan(obj)
	if !ok {
		return invalidRequest()
	}
	data, _, e := a.catalogCall("plan", plan)
	if e != nil {
		return e
	}
	jsonx.Write(w, http.StatusOK, "", data)
	return nil
}

// catalogInstall — POST /lab/catalog/install (успех — 202).
func (a *api) catalogInstall(w http.ResponseWriter, r *http.Request) *httpErr {
	obj, e := readBodyObject(r)
	if e != nil {
		return e
	}
	if !obj.only("id", "port", "revision", "confirm") {
		return invalidRequest()
	}
	plan, ok := parseCatalogPlan(obj)
	if !ok {
		return invalidRequest()
	}
	revision, ok := obj.integer("revision")
	if !ok || revision < 0 || revision >= int64(1)<<52 {
		return invalidRequest()
	}
	confirm, ok := obj.boolean("confirm")
	if !ok || !confirm {
		return invalidRequest()
	}
	install := catalogInstall{ID: plan.ID, Port: plan.Port, Revision: revision, Confirm: confirm}
	data, _, e := a.catalogCall("install", install)
	if e != nil {
		return e
	}
	jsonx.Write(w, http.StatusAccepted, "", data)
	return nil
}

// catalogDomain — POST /lab/catalog/domain.
func (a *api) catalogDomain(w http.ResponseWriter, r *http.Request) *httpErr {
	obj, e := readBodyObject(r)
	if e != nil {
		return e
	}
	if !obj.only("id", "dns", "port", "active") {
		return invalidRequest()
	}
	id, ok := obj.str("id")
	if !ok || !catalogIDPattern.MatchString(id) {
		return invalidRequest()
	}
	dns, ok := obj.str("dns")
	if !ok {
		return invalidRequest()
	}
	if length := utf8.RuneCountInString(dns); length < 1 || length > 128 {
		return invalidRequest()
	}
	port, ok := obj.integer("port")
	if !ok || port < 0 || port > 65535 {
		return invalidRequest()
	}
	active, ok := obj.boolean("active")
	if !ok {
		return invalidRequest()
	}
	mapping := catalogMapping{ID: id, DNS: dns, Port: port, Active: active}
	data, _, e := a.catalogCall("domain", mapping)
	if e != nil {
		return e
	}
	jsonx.Write(w, http.StatusOK, "", data)
	return nil
}
