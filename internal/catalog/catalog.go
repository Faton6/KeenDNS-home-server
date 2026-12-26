// Package catalog — сервис home-catalog: локальный каталог self-host
// приложений для доски Homarr (план установки, установка, домены KeenDNS).
// Порт lab-bridge/catalog.py 1:1: команды self-host/ss/docker, состояние в
// $HOME (catalog-job.json, catalog-domains.json), публичного слушателя нет —
// сокет systemd передаёт cmd/home-catalog.
package catalog

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/Faton6/home-lab/internal/jsonx"
	"github.com/Faton6/home-lab/internal/runx"
)

const (
	// lanIP — LAN из catalog.py; zone — зона KeenDNS владельца.
	lanIP = "192.168.1.100"
	zone  = "kesha6.netcraze.pro"

	omniPort = 20128

	invokeTimeout  = 30 * time.Second // invoke(*args, timeout=30) по умолчанию
	doctorTimeout  = 40 * time.Second
	installTimeout = 1800 * time.Second
	planTTL        = 300 * time.Second
)

// selfHostCLI — путь к self-host (CLI из catalog.py). Переменная, а не
// константа: main_test.go и parity-сверка собирают бинарь с
// -X github.com/Faton6/home-lab/internal/catalog.selfHostCLI=<шим>, чтобы
// проверить сокет-активацию без /opt/home-catalog/self-host; в проде
// значение остаётся прежним.
var selfHostCLI = "/opt/home-catalog/self-host"

// ssCLI/dockerCLI — пути к ss и docker из catalog.py (/usr/bin/ss,
// /usr/bin/docker). Переменные, а не константы: в catalog.py пути абсолютные,
// поэтому PATH-шимы не перехватывают вызовы; parity-сверка собирает бинарь с
// -X ...ssCLI=<шим>/-X ...dockerCLI=<шим>, в проде значения прежние.
var (
	ssCLI     = "/usr/bin/ss"
	dockerCLI = "/usr/bin/docker"
)

var (
	// idRe — re.fullmatch(r"[a-z0-9][a-z0-9-]*", id) в catalog().
	idRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	// labelRe — re.fullmatch(r"[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?", label).
	labelRe = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	// publishedRe — основа published(); без lookbehind: границу проверяет код.
	publishedRe = regexp.MustCompile(`([0-9.]+):([0-9]+)->([0-9]+)/tcp`)
)

// localNames/ localOrder — LOCAL из catalog.py (порядок dict в Python).
var (
	localNames = map[string]string{"contur": "Контур", "omni": "OmniRoute"}
	localOrder = []string{"contur", "omni"}
)

// initial — домены, уже настроенные в развёртывании владельца (host-порты);
// порядок INITIAL из catalog.py.
var initial = []struct {
	name  string
	label string
	port  int
}{
	{"homarr", "kesha", 7575},
	{"immich", "immich", 5083},
	{"nextcloud", "nextcloud", 8080},
	{"contur", "contur", 8787},
}

// externalNames — существующие сервисы с другими именами compose-проекта и
// контейнера (EXTERNAL из catalog.py).
var externalNames = map[string]string{
	"immich":    "immich_server",
	"homarr":    "homarr",
	"nextcloud": "nextcloud",
	"navidrome": "navidrome",
	"contur":    "home_service-studio-1",
}

// special — приложения, меняющие сеть, открывающие панель управления или
// требующие отдельной настройки хоста (SPECIAL из catalog.py).
var special = map[string]bool{
	"adguard-home": true, "pihole": true, "technitium-dns": true, "unbound": true,
	"caddy": true, "nginx-proxy-manager": true, "traefik": true, "dockge": true,
	"portainer": true, "zerotier": true, "glances": true, "netdata": true,
	"dashdot": true, "scrypted": true, "homebridge": true, "frigate": true,
	"home-assistant": true, "postgresql": true, "valkey": true, "aria2": true,
	"vector": true, "loki": true, "prometheus": true, "victoria-metrics": true,
	"ollama": true, "lldap": true, "syncthing": true, "plex": true,
}

// Config — параметры home-catalog; нулевые поля заменяются прод-дефолтами.
type Config struct {
	Env  func(string) string // nil → os.Getenv; HOME, если Home пуст (Path.home())
	Run  runx.Runner         // nil → runx.Exec(); в тестах — фейк команд self-host/ss/docker
	Home string              // каталог catalog-job.json/catalog-domains.json; пусто → Env("HOME")
	Now  func() time.Time    // nil → time.Now; поле time в catalog-job.json
}

// installedApp — запись installed(): из status --json (state/health/setup/port)
// или внешний контейнер (state/port). Port уже проверен по слушающимся портам.
type installedApp struct {
	State  any
	Health any
	Setup  any
	Port   int
}

// planEntry — PLANS[revision] = (deadline, plan) из catalog.py.
type planEntry struct {
	deadline time.Time
	plan     plan
}

// plan — план установки: revision, id, port, warnings (порядок ключей Python).
type plan struct {
	Revision uint64   `json:"revision"`
	ID       string   `json:"id"`
	Port     int      `json:"port"`
	Warnings []string `json:"warnings"`
}

// row — строка снимка /catalog (порядок ключей dict в snapshot()).
type row struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Category    any    `json:"category"`
	Image       any    `json:"image"`
	Docs        any    `json:"docs"`
	Description any    `json:"description"`
	Mode        string `json:"mode"`
	State       any    `json:"state"`
	Port        int    `json:"port"`
	Default     any    `json:"default"`
	Busy        bool   `json:"busy"`
	PortText    string `json:"portText"`
	DNS         any    `json:"dns"`
	URL         string `json:"url"`
	Changed     bool   `json:"changed"`

	sortName string
}

// choice — элемент choices: {"value": id, "label": name + " · " + category}.
type choice struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// snapshotResponse — ответ /catalog (порядок ключей snapshot()).
type snapshotResponse struct {
	Apps      []row    `json:"apps"`
	Choices   []choice `json:"choices"`
	IP        string   `json:"ip"`
	Zone      string   `json:"zone"`
	Job       any      `json:"job"`
	Plan      any      `json:"plan"`
	Count     int      `json:"count"`
	Total     int      `json:"total"`
	Available int      `json:"available"`
}

// Service — приложение home-catalog: APPS из self-host, состояние заданий и
// планов, обработчик POST /catalog /job /plan /install /domain.
type Service struct {
	cfg  Config
	cli  string
	home string

	apps     map[string]*orderedObj // APPS: id → элемент каталога self-host
	appOrder []string               // порядок id из ответа self-host

	mu        sync.Mutex // LOCK из catalog.py: RUNNING и PLANS
	running   bool
	plans     map[uint64]planEntry
	planOrder []uint64

	// Тестовые швы (в проде — реальные вызовы).
	bindPort  func(port int) error        // socket.bind(("0.0.0.0", port)) в examine
	mono      func() time.Time            // time.monotonic()
	goInstall func(name string, port int) // threading.Thread(target=install, daemon=True)
}

// New читает APPS (`self-host apps list --json`; ошибка → error, как падение
// catalog.py на старте) и готовит сервис. Каталог состояния — Config.Home,
// иначе HOME из Config.Env (Path.home()).
func New(cfg Config) (*Service, error) {
	if cfg.Env == nil {
		cfg.Env = os.Getenv
	}
	if cfg.Run == nil {
		cfg.Run = runx.Exec()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	home := cfg.Home
	if home == "" {
		home = cfg.Env("HOME")
	}
	if home == "" {
		dir, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("catalog: домашний каталог: %w", err)
		}
		home = dir
	}
	s := &Service{
		cfg:      cfg,
		cli:      selfHostCLI,
		home:     home,
		plans:    map[uint64]planEntry{},
		bindPort: bindFree,
		mono:     time.Now,
	}
	apps, order, err := s.catalog()
	if err != nil {
		return nil, err
	}
	s.apps, s.appOrder = apps, order
	s.goInstall = func(name string, port int) { go s.install(name, port) }
	return s, nil
}

func (s *Service) jobPath() string     { return filepath.Join(s.home, "catalog-job.json") }
func (s *Service) domainsPath() string { return filepath.Join(s.home, "catalog-domains.json") }

// invoke — subprocess.run(args, stdin=DEVNULL, capture_output=True, text=True,
// timeout=timeout, check=False) через runx.Runner.
func (s *Service) invoke(timeout time.Duration, name string, args ...string) (int, string, string) {
	return s.cfg.Run.Run(context.Background(), timeout, name, args...)
}

// catalog — catalog() из catalog.py: APPS = `self-host apps list --json`, id
// только [a-z0-9][a-z0-9-]*; ошибка запуска/разбора → error (выход main).
func (s *Service) catalog() (map[string]*orderedObj, []string, error) {
	exit, stdout, _ := s.invoke(invokeTimeout, s.cli, "apps", "list", "--json")
	if exit != 0 {
		return nil, nil, errors.New("catalog: catalog unavailable")
	}
	parsed, err := decodeOrderedJSON([]byte(stdout))
	if err != nil {
		return nil, nil, fmt.Errorf("catalog: apps list: %w", err)
	}
	root, ok := asObj(parsed)
	if !ok {
		return nil, nil, errors.New("catalog: apps list: не объект")
	}
	rawApps, ok := root.get("apps")
	if !ok {
		return nil, nil, errors.New("catalog: apps list: нет apps")
	}
	items, ok := asList(rawApps)
	if !ok {
		return nil, nil, errors.New("catalog: apps list: apps не список")
	}
	apps := map[string]*orderedObj{}
	var order []string
	for _, raw := range items {
		item, ok := asObj(raw)
		if !ok {
			return nil, nil, errors.New("catalog: apps list: приложение не объект")
		}
		idVal, ok := item.get("id")
		if !ok {
			return nil, nil, errors.New("catalog: apps list: нет id")
		}
		id, ok := asString(idVal)
		if !ok {
			return nil, nil, errors.New("catalog: apps list: id не строка")
		}
		if !idRe.MatchString(id) {
			continue
		}
		if _, seen := apps[id]; !seen {
			order = append(order, id)
		}
		apps[id] = item
	}
	return apps, order, nil
}

// manual — manual(item): приложение из SPECIAL, без порта (`not item["port"]`)
// или с обязательными полями ввода (любой field["required"] истинный).
func (s *Service) manual(id string, item *orderedObj) (bool, error) {
	if special[id] {
		return true, nil
	}
	port, ok := item.get("port")
	if !ok {
		return false, errKey("port")
	}
	if !pyTruthy(port) {
		return true, nil
	}
	inputs, ok := item.get("inputs")
	if !ok {
		return false, errKey("inputs")
	}
	fields, ok := asList(inputs)
	if !ok {
		// Python: итерация не-списка или field.get у не-словаря → ошибка 503.
		return false, errPy("inputs не список")
	}
	for _, field := range fields {
		obj, ok := asObj(field)
		if !ok {
			return false, errPy("inputs: поле не объект")
		}
		required, _ := obj.get("required")
		if pyTruthy(required) {
			return true, nil
		}
	}
	return false, nil
}

// listening — listening(): слушающиеся TCP-порты из `ss -H -ltn` на адресах
// LAN, *, 0.0.0.0, [::]; ошибка ss → error («port inventory unavailable»).
func (s *Service) listening() (map[int]bool, error) {
	exit, stdout, _ := s.invoke(invokeTimeout, ssCLI, "-H", "-ltn")
	if exit != 0 {
		return nil, errors.New("port inventory unavailable")
	}
	bound := map[int]bool{}
	for _, line := range pySplitLines(stdout) {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			return nil, errPy("ss: строка без адреса")
		}
		addr := fields[3]
		host, portText := addr, ""
		if i := strings.LastIndex(addr, ":"); i >= 0 {
			host, portText = addr[:i], addr[i+1:]
		}
		switch host {
		case lanIP, "*", "0.0.0.0", "[::]":
		default:
			continue
		}
		port, err := pyIntValue(portText)
		if err != nil {
			return nil, err
		}
		bound[port] = true
	}
	return bound, nil
}

// published — published(ports): {host: internal} из строки {{.Ports}} docker ps
// для адресов 0.0.0.0 и LAN. В Python regex с lookbehind (?<![\d.]): здесь то
// же условие проверяется по байту перед совпадением.
func published(ports string) map[int]int {
	result := map[int]int{}
	for _, loc := range publishedRe.FindAllStringSubmatchIndex(ports, -1) {
		start := loc[0]
		if start > 0 {
			prev := ports[start-1]
			if prev == '.' || (prev >= '0' && prev <= '9') {
				continue
			}
		}
		address := ports[loc[2]:loc[3]]
		if address != "0.0.0.0" && address != lanIP {
			continue
		}
		host, err1 := strconv.Atoi(ports[loc[4]:loc[5]])
		target, err2 := strconv.Atoi(ports[loc[6]:loc[7]])
		if err1 != nil || err2 != nil {
			continue
		}
		result[host] = target
	}
	return result
}

// installed — installed(bound=None): приложения из `self-host status --json`
// (порт только у running и слушающегося) + внешние контейнеры из `docker ps -a`
// (EXTERNAL-имена; единственный опубликованный порт или совпадение с портом
// каталога), omni при слушающемся 20128. «no project yet» — пустой список.
func (s *Service) installed(bound map[int]bool) (map[string]installedApp, error) {
	if bound == nil {
		var err error
		bound, err = s.listening()
		if err != nil {
			return nil, err
		}
	}
	apps := map[string]installedApp{}
	exit, stdout, stderr := s.invoke(invokeTimeout, s.cli, "status", "--json")
	if exit != 0 {
		if !strings.Contains(strings.ToLower(stderr+stdout), "no project yet") {
			return nil, errors.New("status unavailable")
		}
	} else {
		parsed, err := decodeOrderedJSON([]byte(stdout))
		if err != nil {
			return nil, err
		}
		status, ok := asObj(parsed)
		if !ok {
			return nil, errPy("status: не объект")
		}
		dockerError, _ := status.get("docker_error")
		if pyTruthy(dockerError) {
			return nil, errors.New("docker unavailable")
		}
		if rawApps, ok := status.get("apps"); ok {
			list, ok := asList(rawApps)
			if !ok {
				return nil, errPy("status: apps не список")
			}
			for _, raw := range list {
				app, ok := asObj(raw)
				if !ok {
					return nil, errPy("status: приложение не объект")
				}
				idVal, ok := app.get("id")
				if !ok {
					return nil, errKey("id")
				}
				id, ok := asString(idVal)
				if !ok {
					return nil, errPy("status: id не строка")
				}
				// int(app.get("port") or 0) — до проверки state/port.
				port, err := pyIntOr0(getOrNil(app, "port"))
				if err != nil {
					return nil, err
				}
				apps[id] = installedApp{
					State:  getOrNil(app, "state"),
					Health: getOrNil(app, "health"),
					Setup:  getOrNil(app, "setup"),
					Port:   port,
				}
			}
		}
	}
	exit, stdout, _ = s.invoke(invokeTimeout, dockerCLI, "ps", "-a", "--format", "{{.Names}}\t{{.State}}\t{{.Ports}}")
	if exit != 0 {
		return nil, errors.New("docker unavailable")
	}
	type container struct {
		state string
		ports map[int]int
	}
	containers := map[string]container{}
	for _, line := range pySplitLines(stdout) {
		parts := strings.SplitN(line, "\t", 3)
		if len(parts) != 3 {
			return nil, errPy("docker ps: строка без трёх колонок")
		}
		containers[parts[0]] = container{state: parts[1], ports: published(parts[2])}
	}
	// Порт приложения из status: только у running и если порт слушается.
	for id, app := range apps {
		state, _ := app.State.(string)
		port := app.Port
		if state != "running" || !bound[port] {
			port = 0
		}
		app.Port = port
		apps[id] = app
	}
	names := make([]string, 0, len(s.appOrder)+1)
	names = append(names, s.appOrder...)
	names = append(names, "contur") // (*APPS, "contur") в catalog.py
	for _, id := range names {
		existing, ok := externalNames[id]
		if !ok {
			existing = id
		}
		c, ok := containers[existing]
		if !ok {
			continue
		}
		if _, seen := apps[id]; seen {
			continue
		}
		var target any
		if item, ok := s.apps[id]; ok {
			target = getOrNil(item, "port") // APPS.get(id, {}).get("port") → None
		}
		port := 0
		if c.state == "running" {
			choices := make([]int, 0, len(c.ports))
			for host, internal := range c.ports {
				if len(c.ports) == 1 || intEqualsAny(internal, target) {
					choices = append(choices, host)
				}
			}
			if len(choices) == 1 {
				port = choices[0]
			}
		}
		apps[id] = installedApp{State: c.state, Port: port}
	}
	if bound[omniPort] {
		apps["omni"] = installedApp{State: "running", Port: omniPort}
	}
	return apps, nil
}

// mappings — mappings(): INITIAL (dns, port, active) + catalog-domains.json
// поверх (dict.update: существующие ключи сохраняют позицию, новые — в конец).
func (s *Service) mappings() (*orderedObj, error) {
	entries := newObj()
	for _, init := range initial {
		entry := newObj()
		entry.set("dns", init.label+"."+zone)
		entry.set("port", init.port)
		entry.set("active", true)
		entries.set(init.name, entry)
	}
	raw, err := os.ReadFile(s.domainsPath())
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return entries, nil
		}
		return nil, err
	}
	parsed, err := decodeOrderedJSON(raw)
	if err != nil {
		return nil, err
	}
	fileEntries, ok := asObj(parsed)
	if !ok {
		return nil, errPy("domains: не объект")
	}
	for _, key := range fileEntries.keys {
		entries.set(key, fileEntries.vals[key])
	}
	return entries, nil
}

// saveDomain — save_domain(body): id из APPS/LOCAL, метка поддомена (нижний
// регистр, без .ZONE), уникальность dns, active требует опубликованный порт,
// равный body["port"]. catalog-domains.json пишется атомарно (.tmp + rename).
func (s *Service) saveDomain(body any) (any, error) {
	obj, ok := asObj(body)
	if !ok {
		return nil, errPy("domain: тело не объект")
	}
	idVal, err := need(obj, "id")
	if err != nil {
		return nil, err
	}
	name, isStr := asString(idVal)
	if !isStr {
		switch idVal.(type) {
		case []any, *orderedObj:
			return nil, errPy("domain: unhashable id")
		default:
			return nil, rejected("Приложение не найдено.")
		}
	}
	if _, ok := s.apps[name]; !ok {
		if _, ok := localNames[name]; !ok {
			return nil, rejected("Приложение не найдено.")
		}
	}
	dnsVal, err := need(obj, "dns")
	if err != nil {
		return nil, err
	}
	dnsText, ok := asString(dnsVal)
	if !ok {
		return nil, errPy("domain: dns не строка")
	}
	label := strings.TrimSpace(strings.ToLower(dnsText))
	label = strings.TrimSuffix(label, "."+zone)
	if !labelRe.MatchString(label) {
		return nil, rejected("Введите поддомен или полное имя в зоне " + zone)
	}
	dns := label + "." + zone
	entries, err := s.mappings()
	if err != nil {
		return nil, err
	}
	for _, key := range entries.keys {
		if key == name {
			continue
		}
		item, ok := asObj(entries.vals[key])
		if !ok {
			return nil, errPy("domain: запись не объект")
		}
		itemDNS, err := need(item, "dns")
		if err != nil {
			return nil, err
		}
		if text, ok := asString(itemDNS); ok && text == dns {
			return nil, rejected("Имя уже используется другим приложением.")
		}
	}
	installedApps, err := s.installed(nil)
	if err != nil {
		return nil, err
	}
	port := 0
	if app, ok := installedApps[name]; ok {
		port = app.Port
	}
	activeVal, err := need(obj, "active")
	if err != nil {
		return nil, err
	}
	active, _ := activeVal.(bool)
	if active {
		// `active and (not port or port != body["port"])`: body["port"]
		// читается только при active и ненулевом port.
		if port == 0 {
			return nil, rejected("Порт не опубликован или изменился. Обновите доску.")
		}
		bodyPort, err := need(obj, "port")
		if err != nil {
			return nil, err
		}
		if !intEqualsAny(port, bodyPort) {
			return nil, rejected("Порт не опубликован или изменился. Обновите доску.")
		}
	}
	entry := newObj()
	entry.set("dns", dns)
	entry.set("port", port)
	entry.set("active", active)
	entries.set(name, entry)
	raw, err := jsonx.Marshal(entries)
	if err != nil {
		return nil, err
	}
	if err := writeAtomic(s.domainsPath(), raw); err != nil {
		return nil, err
	}
	return entry, nil
}

// snapshot — snapshot(): строки приложений (APPS + LOCAL среди installed),
// сортировка (mode != "installed", name.casefold()), choices, ip/zone, job,
// pending-план, count/total/available.
func (s *Service) snapshot() (snapshotResponse, error) {
	bound, err := s.listening()
	if err != nil {
		return snapshotResponse{}, err
	}
	existing, err := s.installed(bound)
	if err != nil {
		return snapshotResponse{}, err
	}
	entries, err := s.mappings()
	if err != nil {
		return snapshotResponse{}, err
	}
	type snapshotItem struct {
		id  string
		obj *orderedObj
	}
	items := make([]snapshotItem, 0, len(s.appOrder)+len(localOrder))
	seen := make(map[string]bool, len(s.appOrder)+len(localOrder))
	// {**APPS, **{k: {"name": v} for k, v in LOCAL.items() if k in existing}}
	for _, id := range s.appOrder {
		item := s.apps[id]
		if _, ok := localNames[id]; ok {
			if _, isInstalled := existing[id]; isInstalled {
				item = newObj()
				item.set("name", localNames[id])
			}
		}
		items = append(items, snapshotItem{id: id, obj: item})
		seen[id] = true
	}
	for _, id := range localOrder {
		if seen[id] {
			continue
		}
		if _, isInstalled := existing[id]; !isInstalled {
			continue
		}
		item := newObj()
		item.set("name", localNames[id])
		items = append(items, snapshotItem{id: id, obj: item})
	}
	rows := make([]row, 0, len(items))
	for _, it := range items {
		current, isInstalled := existing[it.id]
		port := 0
		var state any
		if isInstalled {
			port = current.Port
			state = current.State
		}
		var defaultPort any = 0
		if v, ok := it.obj.get("port"); ok {
			defaultPort = v
		}
		mode := "installed"
		if !isInstalled {
			isManual, err := s.manual(it.id, it.obj)
			if err != nil {
				return snapshotResponse{}, err
			}
			if isManual {
				mode = "manual"
			} else {
				mode = "available"
			}
		}
		nameVal, ok := it.obj.get("name")
		if !ok {
			return snapshotResponse{}, errKey("name")
		}
		name, ok := asString(nameVal)
		if !ok {
			return snapshotResponse{}, errPy("name не строка")
		}
		var category any = "Home Lab"
		if v, ok := it.obj.get("category"); ok {
			category = v
		}
		entry := newObj()
		if v, ok := entries.get(it.id); ok {
			obj, isObj := asObj(v)
			if !isObj {
				return snapshotResponse{}, errPy("домен не объект")
			}
			entry = obj
		}
		// catalog.py: f"{name}.{ZONE}" где name — ключ APPS/LOCAL (id), а не
		// display name приложения (item["name"]).
		var dns any = it.id + "." + zone
		if v, ok := entry.get("dns"); ok {
			dns = v
		}
		entryActive, _ := entry.get("active")
		active := false
		if port != 0 && pyTruthy(entryActive) {
			entryPort, ok := entry.get("port")
			if !ok {
				return snapshotResponse{}, errKey("port")
			}
			active = intEqualsAny(port, entryPort)
		}
		url := ""
		if active {
			dnsText, ok := asString(dns)
			if !ok {
				return snapshotResponse{}, errPy("dns не строка")
			}
			url = "https://" + dnsText
		}
		rows = append(rows, row{
			ID:          it.id,
			Name:        name,
			Category:    category,
			Image:       getOrNil(it.obj, "image"),
			Docs:        getOrNil(it.obj, "docs"),
			Description: getOrNil(it.obj, "description"),
			Mode:        mode,
			State:       state,
			Port:        port,
			Default:     defaultPort,
			Busy:        defaultInBound(defaultPort, bound),
			PortText:    strconv.Itoa(port),
			DNS:         dns,
			URL:         url,
			Changed:     pyTruthy(entryActive) && !active,
			sortName:    name,
		})
	}
	sort.SliceStable(rows, func(i, j int) bool {
		iOther := rows[i].Mode != "installed"
		jOther := rows[j].Mode != "installed"
		if iOther != jOther {
			return !iOther
		}
		return strings.ToLower(rows[i].sortName) < strings.ToLower(rows[j].sortName)
	})
	choices := make([]choice, 0, len(rows))
	available := 0
	for _, r := range rows {
		category, ok := asString(r.Category)
		if !ok {
			return snapshotResponse{}, errPy("category не строка")
		}
		choices = append(choices, choice{Value: r.ID, Label: r.sortName + " · " + category})
		if r.Mode == "available" {
			available++
		}
	}
	jobVal, err := s.job()
	if err != nil {
		return snapshotResponse{}, err
	}
	s.mu.Lock()
	var pending any
	now := s.mono()
	for _, revision := range s.planOrder {
		entry, ok := s.plans[revision]
		if ok && entry.deadline.After(now) {
			pending = entry.plan
			break
		}
	}
	s.mu.Unlock()
	return snapshotResponse{
		Apps:      rows,
		Choices:   choices,
		IP:        lanIP,
		Zone:      zone,
		Job:       jobVal,
		Plan:      pending,
		Count:     len(s.apps),
		Total:     len(existing),
		Available: available,
	}, nil
}

// job — job(): catalog-job.json как есть (порядок ключей файла); state=running
// при RUNNING=false → error «Служба перезапустилась…» (только в ответе).
func (s *Service) job() (any, error) {
	s.mu.Lock()
	running := s.running
	s.mu.Unlock()
	return s.jobState(running)
}

// jobState — job() с известным RUNNING (вызывается и под s.mu).
func (s *Service) jobState(running bool) (any, error) {
	raw, err := os.ReadFile(s.jobPath())
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	parsed, err := decodeOrderedJSON(raw)
	if err != nil {
		return nil, err
	}
	data, ok := asObj(parsed)
	if !ok {
		return nil, errPy("job: не объект")
	}
	stateVal, ok := data.get("state")
	if !ok {
		return nil, errKey("state")
	}
	if state, ok := asString(stateVal); ok && state == "running" && !running {
		data.set("state", "error")
		data.set("message", "Служба перезапустилась. Проверьте состояние приложения.")
	}
	return data, nil
}

// record — record(name, state, message): catalog-job.json атомарно, ключи
// id/state/message/time (int(time.time())).
func (s *Service) record(name, state, message string) error {
	data := newObj()
	data.set("id", name)
	data.set("state", state)
	data.set("message", message)
	data.set("time", s.cfg.Now().Unix())
	raw, err := jsonx.Marshal(data)
	if err != nil {
		return err
	}
	return writeAtomic(s.jobPath(), raw)
}

// options — options(name, port): --set name.port=N, только если порт
// отличается от порта приложения в каталоге.
func (s *Service) options(name string, port int) ([]string, error) {
	item, ok := s.apps[name]
	if !ok {
		return nil, errKey(name)
	}
	catalogPort, ok := item.get("port")
	if !ok {
		return nil, errKey("port")
	}
	if intEqualsAny(port, catalogPort) {
		return nil, nil
	}
	return []string{"--set", fmt.Sprintf("%s.port=%d", name, port)}, nil
}

// examine — examine(name, port): приложение из каталога и не manual, порт —
// целое 1024..65535, приложение не установлено, `self-host doctor` подтвердил
// готовность (run.end), порт свободен (bind 0.0.0.0:port). Возвращает warnings.
func (s *Service) examine(nameVal, portVal any) ([]string, error) {
	name, isStr := asString(nameVal)
	if isStr {
		item, ok := s.apps[name]
		if !ok {
			return nil, rejected("Для приложения нужна отдельная настройка.")
		}
		isManual, err := s.manual(name, item)
		if err != nil {
			return nil, err
		}
		if isManual {
			return nil, rejected("Для приложения нужна отдельная настройка.")
		}
	} else {
		switch nameVal.(type) {
		case []any, *orderedObj:
			return nil, errPy("examine: unhashable id")
		default:
			return nil, rejected("Для приложения нужна отдельная настройка.")
		}
	}
	port, ok := jsonIntOnly(portVal)
	if !ok || port < 1024 || port > 65535 {
		return nil, rejected("Укажите порт от 1024 до 65535.")
	}
	installedApps, err := s.installed(nil)
	if err != nil {
		return nil, err
	}
	if _, ok := installedApps[name]; ok {
		return nil, rejected("Приложение уже есть на сервере.")
	}
	opts, err := s.options(name, port)
	if err != nil {
		return nil, err
	}
	args := make([]string, 0, 3+len(opts))
	args = append(args, "doctor", name)
	args = append(args, opts...)
	args = append(args, "--json")
	exit, stdout, _ := s.invoke(doctorTimeout, s.cli, args...)
	warnings := []string{}
	hasEnd := false
	for _, line := range pySplitLines(stdout) {
		if strings.TrimSpace(line) == "" {
			continue
		}
		parsed, err := decodeOrderedJSON([]byte(line))
		if err != nil {
			return nil, err
		}
		event, ok := asObj(parsed)
		if !ok {
			return nil, errPy("doctor: событие не объект")
		}
		eventName, ok := event.get("event")
		if !ok {
			return nil, errKey("event")
		}
		eventText, _ := asString(eventName)
		if eventText == "run.end" {
			hasEnd = true
		}
		if eventText == "step.warn" || eventText == "step.fail" {
			// e.get("msg", "")[:240]: сообщение читается только у warn/fail.
			message := ""
			if raw, ok := event.get("msg"); ok {
				text, isText := asString(raw)
				if !isText {
					return nil, errPy("doctor: msg не строка")
				}
				message = text
			}
			if runes := []rune(message); len(runes) > 240 {
				message = string(runes[:240])
			}
			warnings = append(warnings, message)
		}
	}
	if exit != 0 || !hasEnd {
		joined := strings.Join(warnings, " · ")
		if joined == "" {
			joined = "self-host doctor не подтвердил готовность сервера."
		}
		return nil, rejected(joined)
	}
	if err := s.bindPort(port); err != nil {
		return nil, rejected(fmt.Sprintf("Порт %d занят. Выберите другой.", port))
	}
	return warnings, nil
}

// install — install(name, port): `self-host install --exposure lan [--set
// name.port=N] --json --yes` (таймаут 1800 с), проверка status и запись итога
// в catalog-job.json. Ошибка запуска/таймаута (runx: stderr = имя исключения
// Python) или проверки → «Не удалось проверить результат…».
func (s *Service) install(name string, port int) {
	defer func() {
		s.mu.Lock()
		s.running = false
		s.mu.Unlock()
	}()
	opts, err := s.options(name, port)
	if err != nil {
		// Python: KeyError из options() не входит в except-список install().
		return
	}
	args := make([]string, 0, 8)
	args = append(args, "install", name, "--exposure", "lan")
	args = append(args, opts...)
	args = append(args, "--json", "--yes")
	exit, stdout, stderr := s.invoke(installTimeout, s.cli, args...)
	if exit != 0 && stdout == "" && isRunxError(stderr) {
		_ = s.record(name, "error", "Не удалось проверить результат. Обновите список перед повтором.")
		return
	}
	apps, err := s.installed(nil)
	if err != nil {
		_ = s.record(name, "error", "Не удалось проверить результат. Обновите список перед повтором.")
		return
	}
	app := apps[name]
	state, _ := app.State.(string)
	health, _ := app.Health.(string)
	setup, _ := app.Setup.(string)
	switch {
	case exit != 0 || state != "running" || health == "unhealthy":
		_ = s.record(name, "error", fmt.Sprintf("Установка не подтверждена. На сервере выполните self-host debug %s.", name))
	case setup == "manual" || setup == "pending" || setup == "incomplete":
		_ = s.record(name, "manual", "Контейнер запущен. Завершите настройку приложения.")
	default:
		_ = s.record(name, "done", "Контейнер запущен. Проверьте приложение при первом входе.")
	}
}

// isRunxError — runx сообщает об ошибке запуска/таймаута как exit 1, пустой
// stdout, stderr = имя исключения Python; в catalog.py это OSError и
// subprocess.SubprocessError (TimeoutExpired).
func isRunxError(stderr string) bool {
	switch stderr {
	case "FileNotFoundError", "PermissionError", "TimeoutExpired", "OSError", "Canceled":
		return true
	}
	return false
}

// operation — operation(path, body): диспетчер POST-запросов. Отказы —
// rejectedError (409), прочие ошибки — 503.
func (s *Service) operation(path string, body any) (any, error) {
	switch path {
	case "/catalog":
		snap, err := s.snapshot()
		if err != nil {
			return nil, err
		}
		return snap, nil
	case "/job":
		j, err := s.job()
		if err != nil {
			return nil, err
		}
		return jobResponse{Job: j}, nil
	case "/plan", "/install", "/domain":
	default:
		return nil, rejected("Неизвестный запрос.")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return nil, rejected("Дождитесь завершения текущей установки.")
	}
	switch path {
	case "/domain":
		return s.saveDomain(body)
	case "/plan":
		return s.startPlan(body)
	default:
		return s.startInstall(body)
	}
}

// startPlan — ветка /plan: PLANS.clear(), examine, revision = randbits(52),
// план живёт 300 с. Вызывается под s.mu.
func (s *Service) startPlan(body any) (any, error) {
	// catalog.py: PLANS.clear() выполняется до чтения body["id"]/body["port"],
	// поэтому даже неудачный /plan (не объект, без id/port) сбрасывает
	// прежний pending-план.
	s.clearPlansLocked()
	obj, ok := asObj(body)
	if !ok {
		return nil, errPy("plan: тело не объект")
	}
	idVal, err := need(obj, "id")
	if err != nil {
		return nil, err
	}
	portVal, err := need(obj, "port")
	if err != nil {
		return nil, err
	}
	warnings, err := s.examine(idVal, portVal)
	if err != nil {
		return nil, err
	}
	name, _ := asString(idVal)
	port, _ := jsonIntOnly(portVal)
	revision, err := randRevision()
	if err != nil {
		return nil, err
	}
	p := plan{Revision: revision, ID: name, Port: port, Warnings: warnings}
	s.setPlanLocked(revision, planEntry{deadline: s.mono().Add(planTTL), plan: p})
	return p, nil
}

// startInstall — ветка /install: одноразовый план (revision, confirm: true,
// id/port совпадают, не истёк), повторный examine сравнивается с warnings
// плана, запись running и запуск install в фоне (RUNNING — один установщик).
// Вызывается под s.mu.
func (s *Service) startInstall(body any) (any, error) {
	obj, ok := asObj(body)
	if !ok {
		return nil, errPy("install: тело не объект")
	}
	revisionVal, ok := obj.get("revision")
	if !ok {
		return nil, errKey("revision")
	}
	var entry planEntry
	found := false
	if revision, ok := jsonIntOnly(revisionVal); ok {
		entry, found = s.popPlanLocked(uint64(revision))
	} else {
		switch revisionVal.(type) {
		case []any, *orderedObj:
			return nil, errPy("install: unhashable revision")
		}
	}
	confirmVal, _ := obj.get("confirm")
	confirm, _ := confirmVal.(bool)
	repeat := rejected("Повторите проверку перед установкой.")
	if !found || !entry.deadline.After(s.mono()) || !confirm {
		return nil, repeat
	}
	idVal, _ := obj.get("id")
	portVal, _ := obj.get("port")
	if !equalString(entry.plan.ID, idVal) || !intEqualsAny(entry.plan.Port, portVal) {
		return nil, repeat
	}
	warnings, err := s.examine(idVal, portVal)
	if err != nil {
		return nil, err
	}
	if !equalStrings(warnings, entry.plan.Warnings) {
		return nil, rejected("Условия изменились. Повторите проверку.")
	}
	s.clearPlansLocked()
	if err := s.record(entry.plan.ID, "running", "Загрузка образов и настройка контейнеров…"); err != nil {
		return nil, err
	}
	s.running = true
	s.goInstall(entry.plan.ID, entry.plan.Port)
	j, err := s.jobState(s.running)
	if err != nil {
		return nil, err
	}
	return jobResponse{Job: j}, nil
}

func (s *Service) clearPlansLocked() {
	s.plans = map[uint64]planEntry{}
	s.planOrder = nil
}

func (s *Service) setPlanLocked(revision uint64, entry planEntry) {
	if _, ok := s.plans[revision]; !ok {
		s.planOrder = append(s.planOrder, revision)
	}
	s.plans[revision] = entry
}

func (s *Service) popPlanLocked(revision uint64) (planEntry, bool) {
	entry, ok := s.plans[revision]
	if !ok {
		return planEntry{}, false
	}
	delete(s.plans, revision)
	for i, rev := range s.planOrder {
		if rev == revision {
			s.planOrder = append(s.planOrder[:i], s.planOrder[i+1:]...)
			break
		}
	}
	return entry, true
}

// randRevision — secrets.randbits(52): 52 случайных бита из CSPRNG.
func randRevision() (uint64, error) {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint64(buf[:]) & (1<<52 - 1), nil
}

// bindFree — socket.socket(); sock.bind(("0.0.0.0", port)) из examine, без
// SO_REUSEADDR: занятый порт → ошибка → «Порт N занят. Выберите другой.».
func bindFree(port int) error {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	return syscall.Bind(fd, &syscall.SockaddrInet4{Port: port})
}

// writeAtomic — temp в том же каталоге (Path.with_suffix(".tmp") из Python) +
// os.Rename; права 0666 под umask, как у write_text().
func writeAtomic(path string, data []byte) error {
	tmp := tmpPath(path)
	if err := os.WriteFile(tmp, data, 0o666); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// tmpPath — Path.with_suffix(".tmp"): catalog-domains.json → catalog-domains.tmp.
func tmpPath(path string) string {
	return strings.TrimSuffix(path, filepath.Ext(path)) + ".tmp"
}

// equalString — a == b для строки и значения JSON (иные типы не равны).
func equalString(a string, b any) bool {
	text, ok := asString(b)
	return ok && text == a
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func getOrNil(obj *orderedObj, key string) any {
	if value, ok := obj.get(key); ok {
		return value
	}
	return nil
}

func need(obj *orderedObj, key string) (any, error) {
	value, ok := obj.get(key)
	if !ok {
		return nil, errKey(key)
	}
	return value, nil
}

// rejectedError — отказ Rejected из catalog.py (409 {"detail": msg}).
type rejectedError struct {
	msg string
}

func (e *rejectedError) Error() string { return e.msg }

func rejected(msg string) error { return &rejectedError{msg: msg} }

// pyError — ошибка-аналог необработанных Python-исключений (KeyError,
// TypeError, ValueError…): 503 «Проверьте доступность Docker и self-host.».
type pyError struct {
	what string
}

func (e *pyError) Error() string { return e.what }

func errKey(key string) error { return &pyError{"key: " + key} }

func errPy(what string) error { return &pyError{what} }

// defaultInBound — `default in bound` из snapshot(): default — число JSON.
func defaultInBound(value any, bound map[int]bool) bool {
	if port, ok := jsonIntOnly(value); ok {
		return bound[port]
	}
	if flag, ok := value.(bool); ok && flag {
		return bound[1] // True == 1 в Python
	}
	return false
}

// pyTruthy — истинность значения JSON (и Go-чисел из INITIAL) как в Python.
func pyTruthy(value any) bool {
	switch t := value.(type) {
	case nil:
		return false
	case bool:
		return t
	case int:
		return t != 0
	case int64:
		return t != 0
	case float64:
		return t != 0
	case json.Number:
		f, err := t.Float64()
		return err != nil || f != 0
	case string:
		return t != ""
	case []any:
		return len(t) > 0
	case *orderedObj:
		return len(t.keys) > 0
	default:
		return true
	}
}

// pyIntValue — int(v) из Python для значения JSON.
func pyIntValue(value any) (int, error) {
	switch t := value.(type) {
	case bool:
		if t {
			return 1, nil
		}
		return 0, nil
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return int(i), nil
		}
		f, err := t.Float64()
		if err != nil {
			return 0, errPy("int(): " + t.String())
		}
		return int(f), nil // int(float) усекает к нулю, как в Python
	case int:
		return t, nil
	case int64:
		return int(t), nil
	case float64:
		return int(t), nil
	case string:
		return pyParseIntString(t)
	default:
		return 0, errPy("int(): неподходящий тип")
	}
}

// pyParseIntString — int(строка): пробелы по краям, знак, цифры (и '_').
func pyParseIntString(text string) (int, error) {
	text = strings.TrimSpace(text)
	sign := ""
	if strings.HasPrefix(text, "+") || strings.HasPrefix(text, "-") {
		sign, text = text[:1], text[1:]
	}
	digits := strings.ReplaceAll(text, "_", "")
	if digits == "" {
		return 0, errPy("int(): пустая строка")
	}
	for _, r := range digits {
		if r < '0' || r > '9' {
			return 0, errPy("int(): " + text)
		}
	}
	value, err := strconv.Atoi(sign + digits)
	if err != nil {
		return 0, errPy("int(): переполнение")
	}
	return value, nil
}

// pyIntOr0 — int(v or 0) из Python.
func pyIntOr0(value any) (int, error) {
	if !pyTruthy(value) {
		return 0, nil
	}
	return pyIntValue(value)
}

// jsonIntOnly — только целое число JSON (json.loads дал бы int, а не
// float/bool/строку): type(port) is not int в examine().
func jsonIntOnly(value any) (int, bool) {
	number, ok := value.(json.Number)
	if !ok {
		return 0, false
	}
	text := number.String()
	if strings.ContainsAny(text, ".eE") {
		return 0, false
	}
	i, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return 0, false
	}
	if int64(int(i)) != i {
		return 0, false
	}
	return int(i), true
}

// intEqualsAny — n == v для int и значения JSON (или Go-числа из INITIAL):
// число (int/float), bool (True == 1 в Python); прочие типы не равны.
func intEqualsAny(n int, value any) bool {
	switch t := value.(type) {
	case int:
		return t == n
	case int64:
		return t == int64(n)
	case float64:
		return t == float64(n)
	case json.Number:
		if i, ok := jsonIntOnly(t); ok {
			return i == n
		}
		f, err := t.Float64()
		return err == nil && f == float64(n)
	case bool:
		if t {
			return n == 1
		}
		return n == 0
	default:
		return false
	}
}

// pySplitLines — str.splitlines() для \n, \r\n, \r и прочих границ строк.
func pySplitLines(text string) []string {
	if text == "" {
		return nil
	}
	var lines []string
	start := 0
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		switch r {
		case '\n', '\v', '\f', '\x1c', '\x1d', '\x1e', '\x85', '\u2028', '\u2029':
			lines = append(lines, text[start:i])
			i += size
			start = i
		case '\r':
			lines = append(lines, text[start:i])
			i += size
			if i < len(text) && text[i] == '\n' {
				i++
			}
			start = i
		default:
			i += size
		}
	}
	if start < len(text) {
		lines = append(lines, text[start:])
	}
	return lines
}

// orderedObj — JSON-объект с порядком ключей как у dict в Python: json.loads
// сохраняет порядок файла, присваивание/update — позицию существующего ключа.
// Нужен для catalog-domains.json и catalog-job.json (и точного порядка ключей).
type orderedObj struct {
	keys []string
	vals map[string]any
}

func newObj() *orderedObj { return &orderedObj{vals: map[string]any{}} }

func (o *orderedObj) set(key string, value any) {
	if _, ok := o.vals[key]; !ok {
		o.keys = append(o.keys, key)
	}
	o.vals[key] = value
}

func (o *orderedObj) get(key string) (any, bool) {
	value, ok := o.vals[key]
	return value, ok
}

// MarshalJSON пишет ключи в порядке вставки, значения — через jsonx (UTF-8,
// без HTML-экранирования), как json.dumps(ensure_ascii=False).
func (o *orderedObj) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, key := range o.keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		keyJSON, err := jsonx.Marshal(key)
		if err != nil {
			return nil, err
		}
		buf.Write(keyJSON)
		buf.WriteByte(':')
		valueJSON, err := jsonx.Marshal(o.vals[key])
		if err != nil {
			return nil, err
		}
		buf.Write(valueJSON)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// decodeOrderedJSON — json.loads(bytes): одно значение JSON (объекты → *orderedObj,
// массивы → []any, числа → json.Number), UTF-8 (BOM снимается), после значения
// допустим только пробел до конца ввода.
func decodeOrderedJSON(raw []byte) (any, error) {
	raw = bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	value, err := decodeOrderedValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		if err == nil {
			return nil, errors.New("catalog: лишние данные после JSON")
		}
		return nil, err
	}
	return value, nil
}

func decodeOrderedValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return tok, nil
	}
	switch delim {
	case '{':
		obj := newObj()
		for dec.More() {
			keyTok, err := dec.Token()
			if err != nil {
				return nil, err
			}
			key, ok := keyTok.(string)
			if !ok {
				return nil, errors.New("catalog: ключ JSON не строка")
			}
			value, err := decodeOrderedValue(dec)
			if err != nil {
				return nil, err
			}
			obj.set(key, value)
		}
		if _, err := dec.Token(); err != nil { // '}'
			return nil, err
		}
		return obj, nil
	case '[':
		list := []any{}
		for dec.More() {
			value, err := decodeOrderedValue(dec)
			if err != nil {
				return nil, err
			}
			list = append(list, value)
		}
		if _, err := dec.Token(); err != nil { // ']'
			return nil, err
		}
		return list, nil
	default:
		return nil, fmt.Errorf("catalog: неожиданный разделитель %q", delim)
	}
}

func asObj(value any) (*orderedObj, bool) {
	obj, ok := value.(*orderedObj)
	return obj, ok
}

func asList(value any) ([]any, bool) {
	list, ok := value.([]any)
	return list, ok
}

func asString(value any) (string, bool) {
	text, ok := value.(string)
	return text, ok
}
