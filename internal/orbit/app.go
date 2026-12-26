// app.go — HTTP-слой Orbit: порт orbit/app.py (FastAPI + middleware local(),
// Change-модель pydantic, /api, /api/qr/{uid}, /sub/{token}, index.html) и
// фоновые циклы sync()/sync_trusted() поверх Store/Trusted/routes.
package orbit

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Faton6/home-lab/internal/httpx"
	"github.com/Faton6/home-lab/internal/jsonx"
	orbitassets "github.com/Faton6/home-lab/orbit"
)

const (
	defaultBase = "http://127.0.0.1:8765"

	// ProviderPeriod — PERIOD из app.py: провайдер с source обновляется,
	// если checked старше 12 часов.
	ProviderPeriod = 12 * 3600
	// SyncInterval — пауза цикла sync() (await asyncio.sleep(300)).
	SyncInterval = 300 * time.Second

	changeMaxTrustedRef = 32
	changeMaxName       = 60
	changeMaxData       = 4_000_000
	changeMaxCap        = 1e7
	changeMinPriority   = 1
	changeMaxPriority   = 999
)

// Тексты ошибок — дословно из orbit/app.py и orbit/trusted.py.
const (
	msgProviderUnavailable = "Проверьте адрес, формат VLESS, группу и доступность источника"
	msgUnique              = "Проверьте уникальность имени и наличие пользователя"
	msgUserNotFound        = "Пользователь не найден"
	msgProviderNotFound    = "Провайдер не найден"
	msgReadings            = "Проверьте показания расхода"
	msgUnknownService      = "Неизвестный сервис"
	msgTrustedRefresh      = "Не удалось обновить каталог VPN. Проверьте источник или повторите позже."
	msgRefreshUnavailable  = "Источник недоступен. Сохранена предыдущая версия."
	msgNotFound            = "Not Found"
	msgInvalidRequest      = "invalid request"
	msgInternal            = "Internal Server Error"
)

var (
	// localHosts — request.url.hostname из middleware local() в app.py.
	localHosts = map[string]bool{
		"localhost": true, "127.0.0.1": true, "testserver": true, "172.30.0.1": true,
	}
	// localIPs — request.client.host из middleware local() при заданном
	// ORBIT_CATALOG_URL ("testclient" — TestClient в Python-тестах).
	localIPs = map[string]bool{
		"127.0.0.1": true, "::1": true, "172.30.0.1": true, "172.30.0.2": true, "testclient": true,
	}
	changeActions = map[string]bool{
		"refresh-trusted": true, "user": true, "provider": true, "rules": true,
		"usage": true, "refresh": true, "remove-user": true, "remove-provider": true,
		"reset": true, "edit": true, "rotate": true,
	}
	changeModes = map[string]bool{"auto": true, "both": true, "home": true, "lte": true}
)

// AppConfig — параметры App. Base — ORBIT_PUBLIC (пусто →
// http://127.0.0.1:8765); DownloadClient/DownloadResolver/Now подменяются в
// тестах (nil → httpx.Client(12s,false), системный резолвер, time.Now).
type AppConfig struct {
	DBPath           string
	Base             string
	Trusted          *Trusted
	DownloadClient   *http.Client
	DownloadResolver *net.Resolver
	Now              func() time.Time
}

// App — HTTP-приложение Orbit.
type App struct {
	store            *Store
	base             string
	trusted          *Trusted
	downloadClient   *http.Client
	downloadResolver *net.Resolver
	now              func() time.Time
	mux              *http.ServeMux
	handler          http.Handler
}

// NewApp открывает ORBIT_DB (схема init() из app.py) и собирает маршруты.
func NewApp(cfg AppConfig) (*App, error) {
	dbPath := cfg.DBPath
	if dbPath == "" {
		dbPath = "orbit.db"
	}
	store, err := OpenStore(dbPath)
	if err != nil {
		return nil, err
	}
	base := cfg.Base
	if base == "" {
		base = defaultBase
	}
	base = strings.TrimRight(base, "/")
	trusted := cfg.Trusted
	if trusted == nil {
		trusted = NewTrusted(TrustedConfig{})
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	a := &App{
		store: store, base: base, trusted: trusted,
		downloadClient: cfg.DownloadClient, downloadResolver: cfg.DownloadResolver,
		now: now,
	}
	a.mux = http.NewServeMux()
	a.mux.HandleFunc("GET /{$}", a.handleIndex)
	a.mux.HandleFunc("GET /api", a.handleDashboard)
	a.mux.HandleFunc("POST /api", a.handleChange)
	a.mux.HandleFunc("GET /api/qr/{uid}", a.handleQR)
	a.mux.HandleFunc("GET /sub/{token}", a.handleProfiles)
	a.mux.HandleFunc("/", a.handleFallback)
	a.handler = a.middleware()
	return a, nil
}

// Handler возвращает http.Handler с middleware local().
func (a *App) Handler() http.Handler { return a.handler }

// Close закрывает подключение к БД.
func (a *App) Close() error { return a.store.Close() }

// middleware — local() из app.py: для всего кроме /sub/ проверяются source
// IP (если задан каталог), Host и X-Orbit для не-GET; ответы получают
// Cache-Control/Referrer-Policy/X-Frame-Options. Ранние 403 — без них.
func (a *App) middleware() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/sub/") {
			// Host легко подделать с LAN; пускаем только локальную панель и home-api.
			if a.trusted.URL != "" && r.RemoteAddr != "" && !localIPs[remoteHost(r.RemoteAddr)] {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			if !localHosts[requestHostname(r)] {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			if r.Method != http.MethodGet && r.Header.Get("X-Orbit") != "1" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "DENY")
		a.mux.ServeHTTP(w, r)
	})
}

// requestHostname — request.url.hostname: хост без порта, в нижнем регистре.
func requestHostname(r *http.Request) string {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	} else if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	return strings.ToLower(host)
}

// remoteHost — request.client.host из RemoteAddr.
func remoteHost(addr string) string {
	if h, _, err := net.SplitHostPort(addr); err == nil {
		return h
	}
	if strings.HasPrefix(addr, "[") && strings.HasSuffix(addr, "]") {
		return addr[1 : len(addr)-1]
	}
	return addr
}

func writeDetail(w http.ResponseWriter, status int, detail string) {
	jsonx.Write(w, status, "application/json", map[string]string{"detail": detail})
}

func writeOK(w http.ResponseWriter) {
	jsonx.Write(w, http.StatusOK, "application/json", map[string]bool{"ok": true})
}

// respondError отдаёт *HTTPError как {"detail": ...}, прочее — 500.
func (a *App) respondError(w http.ResponseWriter, err error) {
	var he *HTTPError
	if errors.As(err, &he) {
		writeDetail(w, he.Status, he.Detail)
		return
	}
	writeDetail(w, http.StatusInternalServerError, msgInternal)
}

// --------------------------------------------------------------------------
// Маршруты

// GET / — index.html из go:embed (FileResponse index.html в app.py).
func (a *App) handleIndex(w http.ResponseWriter, r *http.Request) {
	body := orbitassets.IndexHTML
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// FileResponse Starlette отдаёт accept-ranges: bytes и для index.html.
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// handleFallback — несовпавший маршрут: 404/405 в форме FastAPI.
func (a *App) handleFallback(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	var allow string
	switch {
	case path == "/":
		allow = "GET"
	case path == "/api":
		allow = "GET, POST"
	case strings.HasPrefix(path, "/api/qr/") && len(path) > len("/api/qr/") &&
		!strings.Contains(path[len("/api/qr/"):], "/"):
		allow = "GET"
	case strings.HasPrefix(path, "/sub/") && len(path) > len("/sub/") &&
		!strings.Contains(path[len("/sub/"):], "/"):
		allow = "GET"
	}
	if allow != "" && r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", allow)
		writeDetail(w, http.StatusMethodNotAllowed, "Method Not Allowed")
		return
	}
	writeDetail(w, http.StatusNotFound, msgNotFound)
}

// GET /api/qr/{uid} — SVG QR-код BASE+/sub/<token> (SvgPathImage в app.py).
func (a *App) handleQR(w http.ResponseWriter, r *http.Request) {
	uid, err := strconv.Atoi(r.PathValue("uid"))
	if err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, msgInvalidRequest)
		return
	}
	ctx := r.Context()
	var token string
	found := false
	err = a.store.WithTx(ctx, func(conn *sql.Conn) error {
		err := conn.QueryRowContext(ctx, "SELECT token FROM users WHERE id=?", uid).Scan(&token)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		return nil
	})
	if err != nil {
		a.respondError(w, err)
		return
	}
	if !found {
		writeDetail(w, http.StatusNotFound, msgNotFound)
		return
	}
	svg, err := QRCodeSVG(a.base + "/sub/" + token)
	if err != nil {
		a.respondError(w, err)
		return
	}
	jsonx.Write(w, http.StatusOK, "image/svg+xml", []byte(svg))
}

// --------------------------------------------------------------------------
// Снимок БД для dashboard()/profiles()

type dbUser struct {
	ID       int
	Name     string
	Token    string
	Endpoint string
}

type dbProvider struct {
	ID       int
	Name     string
	Priority int
	LimitGB  float64
	Source   string
	Mode     string
	Nodes    string
	Checked  any
	Skipped  int
	Failed   any
}

type snapshot struct {
	users     []dbUser
	providers []dbProvider
	usage     map[[2]int]float64
	services  []string
	domains   []string
	networks  map[string][]string
	links     map[int]string
}

func loadSnapshot(ctx context.Context, conn *sql.Conn) (*snapshot, error) {
	snap := &snapshot{
		users: []dbUser{}, providers: []dbProvider{},
		usage: map[[2]int]float64{}, networks: map[string][]string{}, links: map[int]string{},
	}

	rows, err := conn.QueryContext(ctx, "SELECT id,name,token,endpoint FROM users ORDER BY id")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var u dbUser
		if err := rows.Scan(&u.ID, &u.Name, &u.Token, &u.Endpoint); err != nil {
			rows.Close()
			return nil, err
		}
		snap.users = append(snap.users, u)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	rows, err = conn.QueryContext(ctx,
		"SELECT id,name,priority,limit_gb,source,mode,nodes,checked,skipped,failed FROM providers ORDER BY priority,id")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var (
			p            dbProvider
			source, mode sql.NullString
			skipped      sql.NullInt64
		)
		if err := rows.Scan(&p.ID, &p.Name, &p.Priority, &p.LimitGB, &source, &mode, &p.Nodes,
			&p.Checked, &skipped, &p.Failed); err != nil {
			rows.Close()
			return nil, err
		}
		p.Source = source.String
		p.Mode = mode.String
		p.Skipped = int(skipped.Int64)
		snap.providers = append(snap.providers, p)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	rows, err = conn.QueryContext(ctx, "SELECT uid,pid,amount FROM usage")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var uid, pid int
		var amount float64
		if err := rows.Scan(&uid, &pid, &amount); err != nil {
			rows.Close()
			return nil, err
		}
		snap.usage[[2]int{uid, pid}] = amount
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	rows, err = conn.QueryContext(ctx, "SELECT service,entries FROM service_networks")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var service, entries string
		if err := rows.Scan(&service, &entries); err != nil {
			rows.Close()
			return nil, err
		}
		values, err := decodeStringArray(entries)
		if err != nil {
			rows.Close()
			return nil, err
		}
		snap.networks[service] = values
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	var servicesText, domainsText string
	err = conn.QueryRowContext(ctx, "SELECT services,domains FROM config LIMIT 1").Scan(&servicesText, &domainsText)
	if err != nil {
		return nil, err
	}
	if snap.services, err = decodeStringArray(servicesText); err != nil {
		return nil, err
	}
	if snap.domains, err = decodeStringArray(domainsText); err != nil {
		return nil, err
	}

	rows, err = conn.QueryContext(ctx, "SELECT uid,ref FROM trusted_links")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var uid int
		var ref string
		if err := rows.Scan(&uid, &ref); err != nil {
			rows.Close()
			return nil, err
		}
		snap.links[uid] = ref
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	return snap, nil
}

func decodeStringArray(text string) ([]string, error) {
	var out []string
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = []string{}
	}
	return out, nil
}

func (p dbProvider) nodesMap() (map[string][]Node, error) {
	var nodes map[string][]Node
	if err := json.Unmarshal([]byte(p.Nodes), &nodes); err != nil {
		return nil, err
	}
	if nodes == nil {
		nodes = map[string][]Node{}
	}
	return nodes, nil
}

// --------------------------------------------------------------------------
// GET /api — dashboard() из app.py

type dashboardTargets struct {
	Sites []string `json:"sites"`
	IPs   []string `json:"ips"`
}

// pyFloat — float64 в JSON как float в Python (json.dumps(0.0) → "0.0"):
// целозначное значение пишется с ".0", чтобы не терять вид числа int/float
// (как internal/hub/state.go::pyFloat).
type pyFloat float64

func (f pyFloat) MarshalJSON() ([]byte, error) {
	v := float64(f)
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return []byte("null"), nil
	}
	abs := math.Abs(v)
	if abs == 0 || (abs >= 1e-4 && abs < 1e16) {
		text := strconv.FormatFloat(v, 'f', -1, 64)
		if !strings.Contains(text, ".") {
			text += ".0"
		}
		return []byte(text), nil
	}
	return []byte(strconv.FormatFloat(v, 'g', -1, 64)), nil
}

// pyNumber — значение колонки SQLite в JSON: REAL (float64) как float Python
// (с ".0" для целозначных), остальное (int64/bool/nil/строка) как есть —
// так же динамически типизирует sqlite3 в Python.
func pyNumber(v any) any {
	if f, ok := v.(float64); ok {
		return pyFloat(f)
	}
	return v
}

type providerInfo struct {
	ID       int            `json:"id"`
	Name     string         `json:"name"`
	Priority int            `json:"priority"`
	Cap      pyFloat        `json:"cap"`
	Auto     bool           `json:"auto"`
	Failed   any            `json:"failed"`
	Checked  any            `json:"checked"`
	Skipped  int            `json:"skipped"`
	Counts   map[string]int `json:"counts"`
}

type userInfo struct {
	ID          int            `json:"id"`
	Name        string         `json:"name"`
	Link        string         `json:"link"`
	Host        string         `json:"host"`
	TrustedRef  any            `json:"trusted_ref"`
	TrustedName any            `json:"trusted_name"`
	Usage       map[string]any `json:"usage"`
}

type trustedAccountInfo struct {
	Ref  string `json:"ref"`
	Name string `json:"name"`
	UID  *int   `json:"uid"`
}

type trustedResponse struct {
	TrustedInfo
	Accounts []trustedAccountInfo `json:"accounts"`
}

type dashboardResponse struct {
	Networks  map[string][]string `json:"networks"`
	Shared    map[string]string   `json:"shared"`
	Dedicated map[string]string   `json:"dedicated"`
	CIDRs     map[string][]string `json:"cidrs"`
	Targets   dashboardTargets    `json:"targets"`
	Base      string              `json:"base"`
	Services  map[string]string   `json:"services"`
	Enabled   []string            `json:"enabled"`
	Domains   []string            `json:"domains"`
	Modern    bool                `json:"modern"`
	Trusted   trustedResponse     `json:"trusted"`
	Users     []userInfo          `json:"users"`
	Providers []providerInfo      `json:"providers"`
}

func (a *App) handleDashboard(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var resp dashboardResponse
	err := a.store.WithTx(ctx, func(conn *sql.Conn) error {
		snap, err := loadSnapshot(ctx, conn)
		if err != nil {
			return err
		}
		info, accounts, err := a.trusted.readTx(ctx, conn)
		if err != nil {
			return err
		}
		assigned := map[string]int{}
		for uid, ref := range snap.links {
			assigned[ref] = uid
		}
		refs := make([]string, 0, len(accounts))
		for ref := range accounts {
			refs = append(refs, ref)
		}
		// Python сохраняет порядок документа каталога (в проде — ORDER BY
		// username); map Go его теряет, поэтому сортируем по имени и ref.
		sort.Slice(refs, func(i, j int) bool {
			ni, nj := accounts[refs[i]].Name, accounts[refs[j]].Name
			if ni != nj {
				return ni < nj
			}
			return refs[i] < refs[j]
		})
		trustedAccounts := make([]trustedAccountInfo, 0, len(refs))
		for _, ref := range refs {
			entry := trustedAccountInfo{Ref: ref, Name: accounts[ref].Name}
			if uid, ok := assigned[ref]; ok {
				id := uid
				entry.UID = &id
			}
			trustedAccounts = append(trustedAccounts, entry)
		}

		providersInfo := make([]providerInfo, 0, len(snap.providers))
		for _, p := range snap.providers {
			nodes, err := p.nodesMap()
			if err != nil {
				return err
			}
			counts := make(map[string]int, len(nodes))
			for key, list := range nodes {
				counts[key] = len(list)
			}
			providersInfo = append(providersInfo, providerInfo{
				ID: p.ID, Name: p.Name, Priority: p.Priority, Cap: pyFloat(p.LimitGB),
				Auto: p.Source != "", Failed: pyNumber(p.Failed), Checked: pyNumber(p.Checked),
				Skipped: p.Skipped, Counts: counts,
			})
		}

		usersInfo := make([]userInfo, 0, len(snap.users))
		for _, u := range snap.users {
			ref, hasRef := snap.links[u.ID]
			account, hasAccount := accounts[ref]
			var host string
			switch {
			case ref == "":
				var node Node
				if err := json.Unmarshal([]byte(u.Endpoint), &node); err != nil {
					return err
				}
				host = Address(node)
			case hasAccount:
				host = Address(account.Home)
			default:
				host = "Профиль недоступен"
			}
			var trustedRef, trustedName any
			if hasRef {
				trustedRef = ref
			}
			if hasAccount {
				trustedName = account.Name
			}
			// Как Python: значение из REAL-колонки — float (4.0), а отсутствие
			// показания (usage.get(...,0)) — int 0.
			usage := make(map[string]any, len(snap.providers))
			for _, p := range snap.providers {
				key := strconv.Itoa(p.ID)
				if amount, ok := snap.usage[[2]int{u.ID, p.ID}]; ok {
					usage[key] = pyFloat(amount)
				} else {
					usage[key] = 0
				}
			}
			usersInfo = append(usersInfo, userInfo{
				ID: u.ID, Name: u.Name, Link: a.base + "/sub/" + u.Token, Host: host,
				TrustedRef: trustedRef, TrustedName: trustedName, Usage: usage,
			})
		}

		sites, ips := RouteTargets(snap.services, snap.domains, snap.networks)
		resp.Networks = snap.networks
		resp.Shared = Shared
		resp.Dedicated = Dedicated
		resp.CIDRs = ServiceCIDRs
		resp.Targets = dashboardTargets{Sites: sites, IPs: ips}
		resp.Base = a.base
		resp.Services = Services
		resp.Enabled = snap.services
		resp.Domains = snap.domains
		resp.Modern = true
		resp.Trusted = trustedResponse{TrustedInfo: info, Accounts: trustedAccounts}
		resp.Users = usersInfo
		resp.Providers = providersInfo
		return nil
	})
	if err != nil {
		a.respondError(w, err)
		return
	}
	jsonx.Write(w, http.StatusOK, "application/json", resp)
}

// --------------------------------------------------------------------------
// Change-модель (pydantic) и POST /api

type change struct {
	Action     string
	TrustedRef string
	UID        int
	PID        int
	Name       string
	Data       string
	Mode       string
	Cap        float64
	Priority   int
	Services   []string
	Domains    []string
	Networks   map[string][]string
	Readings   map[int]float64
	Modern     bool
}

func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

// decodeFloatLax — pydantic lax для float: JSON-число (не bool) либо строка
// с числом («99.5», пробелы по краям допускаются); NaN/Inf отвергаются
// (allow_inf_nan=False у cap).
func decodeFloatLax(raw json.RawMessage) (float64, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return 0, false
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return 0, false
		}
		f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	}
	// true/false и прочие нечисловые токены json.Unmarshal во float64 не примет.
	if trimmed[0] != '-' && (trimmed[0] < '0' || trimmed[0] > '9') {
		return 0, false
	}
	var f float64
	if err := json.Unmarshal(trimmed, &f); err != nil {
		return 0, false
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

// decodeIntLax — pydantic lax для int: целое JSON-число или целочисленный
// JSON-float (2.0 → 2), строка с целым («1», «1.0») или целочисленным float
// («2.0» → 2); bool и дробные (1.5, «1.5») отвергаются.
func decodeIntLax(raw json.RawMessage) (int, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return 0, false
	}
	intFromFloat := func(f float64) (int, bool) {
		if math.IsNaN(f) || math.IsInf(f, 0) || f != math.Trunc(f) {
			return 0, false
		}
		// 2^63 не представимо как int64, поэтому верхняя граница строгая.
		if f < -9223372036854775808.0 || f >= 9223372036854775808.0 {
			return 0, false
		}
		return int(f), true
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return 0, false
		}
		s = strings.TrimSpace(s)
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return int(n), true
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return 0, false
		}
		return intFromFloat(f)
	}
	if trimmed[0] != '-' && (trimmed[0] < '0' || trimmed[0] > '9') {
		return 0, false
	}
	if n, err := strconv.ParseInt(string(trimmed), 10, 64); err == nil {
		return int(n), true
	}
	var num json.Number
	if err := json.Unmarshal(trimmed, &num); err != nil {
		return 0, false
	}
	f, err := strconv.ParseFloat(num.String(), 64)
	if err != nil {
		return 0, false
	}
	return intFromFloat(f)
}

// decodeChange разбирает тело Change: лишние поля игнорируются, отсутствующие
// получают дефолты pydantic; null/типы/границы — 422. Числовые поля
// принимают строки (pydantic lax; FormData в index.html шлёт их строками).
func decodeChange(r io.Reader) (change, bool) {
	x := change{Mode: "auto", Priority: 1, Services: []string{}, Domains: []string{}}
	var fields map[string]json.RawMessage
	if err := jsonx.DecodeLenient(r, &fields); err != nil || fields == nil {
		return change{}, false
	}
	strField := func(name string, dst *string) bool {
		raw, ok := fields[name]
		if !ok {
			return true
		}
		if isJSONNull(raw) {
			return false
		}
		return json.Unmarshal(raw, dst) == nil
	}
	intField := func(name string, dst *int) bool {
		raw, ok := fields[name]
		if !ok {
			return true
		}
		n, valid := decodeIntLax(raw)
		if !valid {
			return false
		}
		*dst = n
		return true
	}

	rawAction, ok := fields["action"]
	if !ok || isJSONNull(rawAction) || json.Unmarshal(rawAction, &x.Action) != nil || !changeActions[x.Action] {
		return change{}, false
	}
	if !strField("trusted_ref", &x.TrustedRef) || utf8.RuneCountInString(x.TrustedRef) > changeMaxTrustedRef {
		return change{}, false
	}
	if !intField("uid", &x.UID) || !intField("pid", &x.PID) {
		return change{}, false
	}
	if !strField("name", &x.Name) || utf8.RuneCountInString(x.Name) > changeMaxName {
		return change{}, false
	}
	if !strField("data", &x.Data) || utf8.RuneCountInString(x.Data) > changeMaxData {
		return change{}, false
	}
	if !strField("mode", &x.Mode) || !changeModes[x.Mode] {
		return change{}, false
	}
	if raw, ok := fields["cap"]; ok {
		capVal, valid := decodeFloatLax(raw)
		if !valid || capVal < 0 || capVal > changeMaxCap {
			return change{}, false
		}
		x.Cap = capVal
	}
	if raw, ok := fields["priority"]; ok {
		pr, valid := decodeIntLax(raw)
		if !valid || pr < changeMinPriority || pr > changeMaxPriority {
			return change{}, false
		}
		x.Priority = pr
	}
	if raw, ok := fields["services"]; ok {
		list, valid := decodeStringList(raw)
		if !valid {
			return change{}, false
		}
		x.Services = list
	}
	if raw, ok := fields["domains"]; ok {
		list, valid := decodeStringList(raw)
		if !valid {
			return change{}, false
		}
		x.Domains = list
	}
	if raw, ok := fields["networks"]; ok && !isJSONNull(raw) {
		nets, valid := decodeNetworks(raw)
		if !valid {
			return change{}, false
		}
		x.Networks = nets
	}
	if raw, ok := fields["readings"]; ok && !isJSONNull(raw) {
		readings, valid := decodeReadings(raw)
		if !valid {
			return change{}, false
		}
		x.Readings = readings
	}
	if raw, ok := fields["modern"]; ok {
		if isJSONNull(raw) {
			return change{}, false
		}
		var m bool
		if err := json.Unmarshal(raw, &m); err != nil {
			return change{}, false
		}
		x.Modern = m
	}
	return x, true
}

func decodeStringList(raw json.RawMessage) ([]string, bool) {
	if isJSONNull(raw) {
		return nil, false
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, false
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if isJSONNull(item) {
			return nil, false
		}
		var s string
		if err := json.Unmarshal(item, &s); err != nil {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

func decodeNetworks(raw json.RawMessage) (map[string][]string, bool) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, false
	}
	out := make(map[string][]string, len(fields))
	for key, value := range fields {
		list, valid := decodeStringList(value)
		if !valid {
			return nil, false
		}
		out[key] = list
	}
	return out, true
}

func decodeReadings(raw json.RawMessage) (map[int]float64, bool) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, false
	}
	out := make(map[int]float64, len(fields))
	for key, value := range fields {
		uid, err := strconv.Atoi(strings.TrimSpace(key))
		if err != nil {
			return nil, false
		}
		if isJSONNull(value) {
			return nil, false
		}
		var amount float64
		if err := json.Unmarshal(value, &amount); err != nil {
			return nil, false
		}
		out[uid] = amount
	}
	return out, true
}

func rowExists(ctx context.Context, conn *sql.Conn, query string, args ...any) (bool, error) {
	var one int
	err := conn.QueryRowContext(ctx, query, args...).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// POST /api — change(x: Change) из app.py.
func (a *App) handleChange(w http.ResponseWriter, r *http.Request) {
	x, ok := decodeChange(r.Body)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, msgInvalidRequest)
		return
	}
	ctx := r.Context()
	switch x.Action {
	case "refresh-trusted":
		if !a.trusted.Refresh(a.store) {
			writeDetail(w, http.StatusServiceUnavailable, msgTrustedRefresh)
			return
		}
		writeOK(w)
		return
	case "refresh":
		if !a.UpdateProvider(x.PID) {
			writeDetail(w, http.StatusBadRequest, msgRefreshUnavailable)
			return
		}
		writeOK(w)
		return
	}

	// provider: лента из data или HTTPS-источник — до открытия транзакции.
	var (
		providerSource  string
		providerNodes   map[string][]Node
		providerSkipped int
	)
	if x.Action == "provider" {
		if trimPySpace(x.Name) == "" {
			writeDetail(w, http.StatusBadRequest, msgProviderUnavailable)
			return
		}
		if trimmed := trimPySpace(x.Data); strings.HasPrefix(trimmed, "https://") {
			providerSource = trimmed
		}
		text := x.Data
		if providerSource != "" {
			downloaded, err := a.download(ctx, providerSource)
			if err != nil {
				writeDetail(w, http.StatusBadRequest, msgProviderUnavailable)
				return
			}
			text = downloaded
		}
		nodes, skipped, err := Feed(text, x.Mode)
		if err != nil {
			writeDetail(w, http.StatusBadRequest, msgProviderUnavailable)
			return
		}
		providerNodes, providerSkipped = nodes, skipped
	}

	err := a.store.WithTx(ctx, func(conn *sql.Conn) error {
		needsUser := x.Action == "remove-user" || x.Action == "rotate" ||
			(x.Action == "user" && x.UID != 0) ||
			(x.Action == "usage" && x.Readings == nil)
		if needsUser {
			found, err := rowExists(ctx, conn, "SELECT 1 FROM users WHERE id=?", x.UID)
			if err != nil {
				return err
			}
			if !found {
				return &HTTPError{Status: http.StatusNotFound, Detail: msgUserNotFound}
			}
		}
		if x.Action == "usage" || x.Action == "edit" || x.Action == "remove-provider" || x.Action == "reset" {
			found, err := rowExists(ctx, conn, "SELECT 1 FROM providers WHERE id=?", x.PID)
			if err != nil {
				return err
			}
			if !found {
				return &HTTPError{Status: http.StatusNotFound, Detail: msgProviderNotFound}
			}
		}
		switch x.Action {
		case "user":
			if err := a.trusted.linkUserTx(ctx, conn, x.UID, trimPySpace(x.Name), x.TrustedRef, x.Data); err != nil {
				var he *HTTPError
				if errors.As(err, &he) || IsConstraintError(err) {
					return err
				}
				// ValueError из vless() в Python → общий текст ошибки ввода.
				return &HTTPError{Status: http.StatusBadRequest, Detail: msgProviderUnavailable}
			}
			return nil
		case "provider":
			encoded, err := jsonx.Marshal(providerNodes)
			if err != nil {
				return err
			}
			_, err = conn.ExecContext(ctx,
				`INSERT INTO providers(name,priority,limit_gb,source,mode,nodes,checked,skipped) VALUES(?,?,?,?,?,?,?,?)`,
				trimPySpace(x.Name), x.Priority, x.Cap, providerSource, x.Mode, string(encoded),
				unixSeconds(a.now()), providerSkipped)
			return err
		case "edit":
			_, err := conn.ExecContext(ctx, "UPDATE providers SET limit_gb=?,priority=? WHERE id=?",
				x.Cap, x.Priority, x.PID)
			return err
		case "usage":
			readings := x.Readings
			if readings == nil {
				readings = map[int]float64{x.UID: x.Cap}
			}
			if len(readings) == 0 {
				return &HTTPError{Status: http.StatusBadRequest, Detail: msgReadings}
			}
			for _, amount := range readings {
				if math.IsNaN(amount) || amount < 0 || amount > changeMaxCap {
					return &HTTPError{Status: http.StatusBadRequest, Detail: msgReadings}
				}
			}
			for uid, amount := range readings {
				if _, err := conn.ExecContext(ctx, "INSERT OR REPLACE INTO usage VALUES(?,?,?)", uid, x.PID, amount); err != nil {
					return err
				}
			}
			return nil
		case "reset":
			_, err := conn.ExecContext(ctx, "DELETE FROM usage WHERE pid=?", x.PID)
			return err
		case "rules":
			for _, service := range x.Services {
				if _, ok := Services[service]; !ok {
					return &HTTPError{Status: http.StatusBadRequest, Detail: msgUnknownService}
				}
			}
			for service := range x.Networks {
				if _, ok := Services[service]; !ok {
					return &HTTPError{Status: http.StatusBadRequest, Detail: msgUnknownService}
				}
			}
			domains, err := NormalizeRoutes(x.Domains, false, "")
			if err != nil {
				return &HTTPError{Status: http.StatusBadRequest, Detail: err.Error()}
			}
			keys := make([]string, 0, len(x.Networks))
			for key := range x.Networks {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				normalized, err := NormalizeRoutes(x.Networks[key], true, key)
				if err != nil {
					return &HTTPError{Status: http.StatusBadRequest, Detail: err.Error()}
				}
				encoded, err := jsonx.Marshal(normalized)
				if err != nil {
					return err
				}
				if _, err := conn.ExecContext(ctx, "INSERT OR REPLACE INTO service_networks VALUES(?,?)", key, string(encoded)); err != nil {
					return err
				}
			}
			encodedServices, err := jsonx.Marshal(dedupeStrings(x.Services))
			if err != nil {
				return err
			}
			encodedDomains, err := jsonx.Marshal(domains)
			if err != nil {
				return err
			}
			_, err = conn.ExecContext(ctx, "UPDATE config SET services=?,domains=?,modern=1",
				string(encodedServices), string(encodedDomains))
			return err
		case "remove-user":
			_, err := conn.ExecContext(ctx, "DELETE FROM users WHERE id=?", x.UID)
			return err
		case "remove-provider":
			_, err := conn.ExecContext(ctx, "DELETE FROM providers WHERE id=?", x.PID)
			return err
		case "rotate":
			token, err := tokenURLSafe(32)
			if err != nil {
				return err
			}
			_, err = conn.ExecContext(ctx, "UPDATE users SET token=? WHERE id=?", token, x.UID)
			return err
		}
		return &HTTPError{Status: http.StatusUnprocessableEntity, Detail: msgInvalidRequest}
	})
	if err != nil {
		var he *HTTPError
		if errors.As(err, &he) {
			writeDetail(w, he.Status, he.Detail)
			return
		}
		if IsConstraintError(err) {
			writeDetail(w, http.StatusBadRequest, msgUnique)
			return
		}
		writeDetail(w, http.StatusInternalServerError, msgInternal)
		return
	}
	writeOK(w)
}

// --------------------------------------------------------------------------
// GET /sub/{token} — profiles() из app.py

func (a *App) handleProfiles(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	ctx := r.Context()
	var result []map[string]any
	err := a.store.WithTx(ctx, func(conn *sql.Conn) error {
		snap, err := loadSnapshot(ctx, conn)
		if err != nil {
			return err
		}
		var user *dbUser
		for i := range snap.users {
			if snap.users[i].Token == token {
				user = &snap.users[i]
				break
			}
		}
		if user == nil {
			return &HTTPError{Status: http.StatusNotFound, Detail: msgNotFound}
		}
		ref, hasRef := snap.links[user.ID]
		var exits map[string]Node
		if hasRef {
			account, err := a.trusted.requireAccountTx(ctx, conn, ref)
			if err != nil {
				return err
			}
			exits = map[string]Node{"home": account.Home, "lte": account.LTE}
		} else {
			var node Node
			if err := json.Unmarshal([]byte(user.Endpoint), &node); err != nil {
				return err
			}
			exits = map[string]Node{"home": node, "lte": node}
		}
		providers := make([]Provider, 0, len(snap.providers))
		for _, p := range snap.providers {
			nodes, err := p.nodesMap()
			if err != nil {
				return err
			}
			providers = append(providers, Provider{
				ID: p.ID, Priority: p.Priority, LimitGB: p.LimitGB, Nodes: nodes,
			})
		}
		result = make([]map[string]any, 0, 2)
		for _, mode := range []string{"home", "lte"} {
			pools := Eligible(providers, snap.usage, len(snap.users), user.ID, mode)
			var wsExit *Node
			if hasRef && mode == "lte" {
				home := exits["home"]
				wsExit = &home
			}
			conf := Build(exits[mode], pools, snap.services, snap.domains, mode == "lte",
				snap.networks, wsExit)
			result = append(result, conf)
		}
		return nil
	})
	if err != nil {
		a.respondError(w, err)
		return
	}
	body, err := jsonx.Marshal(result)
	if err != nil {
		a.respondError(w, err)
		return
	}
	w.Header().Set("profile-title", "Orbit")
	w.Header().Set("profile-update-interval", "1")
	jsonx.Write(w, http.StatusOK, "application/json", body)
}

// --------------------------------------------------------------------------
// Загрузка лент, update(pid) и фоновые циклы

// unixSeconds — time.time() в Python: секунды с дробной частью.
func unixSeconds(t time.Time) float64 {
	return float64(t.Unix()) + float64(t.Nanosecond())/1e9
}

func (a *App) download(ctx context.Context, rawURL string) (string, error) {
	client := a.downloadClient
	if client == nil {
		client = httpx.Client(12*time.Second, false)
	}
	return Download(ctx, rawURL, client, a.downloadResolver, DownloadMaxBytes)
}

// UpdateProvider — update(pid) из app.py: скачивает и разбирает ленту
// провайдера; при ошибке помечает failed=1 и сохраняет прежние ноды.
func (a *App) UpdateProvider(pid int) bool {
	ctx := context.Background()
	var (
		source, mode sql.NullString
		exists       bool
	)
	err := a.store.WithTx(ctx, func(conn *sql.Conn) error {
		err := conn.QueryRowContext(ctx, "SELECT source,mode FROM providers WHERE id=?", pid).Scan(&source, &mode)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		exists = true
		return nil
	})
	if err != nil || !exists || !source.Valid || source.String == "" {
		return false
	}
	nodes, skipped, err := func() (map[string][]Node, int, error) {
		text, err := a.download(ctx, source.String)
		if err != nil {
			return nil, 0, err
		}
		return Feed(text, mode.String)
	}()
	if err != nil {
		_ = a.store.WithTx(ctx, func(conn *sql.Conn) error {
			_, err := conn.ExecContext(ctx, "UPDATE providers SET failed=1, checked=? WHERE id=?",
				unixSeconds(a.now()), pid)
			return err
		})
		return false
	}
	encoded, err := jsonx.Marshal(nodes)
	if err != nil {
		return false
	}
	err = a.store.WithTx(ctx, func(conn *sql.Conn) error {
		_, err := conn.ExecContext(ctx,
			"UPDATE providers SET nodes=?,skipped=?,checked=?,failed=0 WHERE id=?",
			string(encoded), skipped, unixSeconds(a.now()), pid)
		return err
	})
	return err == nil
}

// SyncProviders — один проход цикла sync(): обновляет провайдеров с
// непустым source и устаревшим checked (старше 12 часов).
func (a *App) SyncProviders(ctx context.Context) {
	var ids []int
	err := a.store.WithTx(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, "SELECT id FROM providers WHERE source!='' AND checked<?",
			unixSeconds(a.now())-ProviderPeriod)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	})
	if err != nil {
		return
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		a.UpdateProvider(id)
	}
}

// RunProviderSync — цикл sync() из app.py: сразу выполняет проход и
// повторяет каждые SyncInterval (300 с) до отмены ctx.
func (a *App) RunProviderSync(ctx context.Context) {
	for {
		a.SyncProviders(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(SyncInterval):
		}
	}
}

// RunTrustedSync — цикл sync_trusted(): пока задан URL каталога, обновляет
// снимок и ждёт TrustedPollInterval (300 с).
func (a *App) RunTrustedSync(ctx context.Context) {
	for a.trusted.URL != "" {
		a.trusted.Refresh(a.store)
		select {
		case <-ctx.Done():
			return
		case <-time.After(TrustedPollInterval):
		}
	}
}
