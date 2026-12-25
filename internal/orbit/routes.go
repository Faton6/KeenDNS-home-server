// Package orbit — бизнес-логика Orbit (менеджер подписок VLESS).
//
// routes.go — порт Python-эталона orbit/routes.py 1:1: разбор VLESS-ссылок,
// лент провайдеров, маршрутов/адресов и сборка Xray-профилей. Чистые функции
// без ввода-вывода; таблица кейсов из Python лежит в testdata/orbit_cases.json
// (генератор testdata/gen_cases.py).
package orbit

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/netip"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
)

// Services — поддерживаемые сервисы (ключ → подпись), как SERVICES в routes.py.
var Services = map[string]string{
	"telegram": "Telegram", "instagram": "Instagram", "youtube": "YouTube",
	"discord": "Discord", "openai": "ChatGPT", "whatsapp": "WhatsApp",
	"netflix": "Netflix", "twitter": "X / Twitter", "spotify": "Spotify",
	"twitch": "Twitch", "github": "GitHub", "tiktok": "TikTok",
	"reddit": "Reddit", "facebook": "Facebook",
}

// Shared и Dedicated — geoip-наборы по сервисам. Встроенный v2fly geoip.dat
// в OneXray содержит только коды стран, поэтому geoip-правила не выдаются
// (как SHARED = {} и DEDICATED = {} в routes.py).
var Shared = map[string]string{}
var Dedicated = map[string]string{}

// ServiceCIDRs — CIDR telegram на случай клиентов без geoip:telegram
// (https://core.telegram.org/resources/cidr.txt).
var ServiceCIDRs = map[string][]string{
	"telegram": {
		"91.108.56.0/22", "91.108.4.0/22", "91.108.8.0/22", "91.108.16.0/22",
		"91.108.12.0/22", "149.154.160.0/20", "91.105.192.0/23", "91.108.20.0/22",
		"185.76.151.0/24", "2001:b28:f23d::/48", "2001:b28:f23f::/48",
		"2001:67c:4e8::/48", "2001:b28:f23c::/48", "2a0a:f280::/32",
	},
}

// Node — VLESS-нода в формате Xray-core 26 (плоские settings без vnext).
type Node struct {
	Protocol       string         `json:"protocol"`
	Settings       map[string]any `json:"settings"`
	StreamSettings map[string]any `json:"streamSettings"`
}

// Provider — провайдер (строка таблицы providers) для отбора пулов.
type Provider struct {
	ID       int               `json:"id"`
	Priority int               `json:"priority"`
	LimitGB  float64           `json:"limit_gb"`
	Nodes    map[string][]Node `json:"nodes"`
}

// Pool — отобранный пул нод провайдера для профиля.
type Pool struct {
	ProviderID int    `json:"provider_id"`
	Nodes      []Node `json:"nodes"`
}

// NormalizeRoutes повторяет normalize_routes(): сохраняет формат списка API,
// но различает IP и доменные суффиксы; CIDR — strict (хостовые биты ошибка),
// IPv6 канонизируется, домены проходят IDNA/punycode.
func NormalizeRoutes(values []string, networksOnly bool, service string) ([]string, error) {
	joined := strings.Join(values, "\n")
	out := []string{}
	seen := map[string]bool{}
	for _, value := range splitRouteItems(trimPySpace(joined)) {
		item := strings.ToLower(value)
		if strings.HasPrefix(item, "geoip:") {
			if mapped, ok := Shared[service]; ok && item == "geoip:"+mapped {
				if !seen[item] {
					seen[item] = true
					out = append(out, item)
				}
				continue
			}
			return nil, errors.New("Для этой группы нет такого набора GeoIP")
		}
		if strings.HasPrefix(item, "https://") || strings.HasPrefix(item, "http://") {
			u, err := urlSplit(item)
			if err != nil {
				return nil, errors.New("Некорректный адрес сайта")
			}
			host, hasHost := u.hostname()
			if u.hasUsername() || !hasHost {
				return nil, errors.New("Некорректный адрес сайта")
			}
			item = host
		}
		fail := func() ([]string, error) {
			return nil, fmt.Errorf("Проверьте адрес «%s». Для CIDR укажите начало сети, например 192.0.2.0/24.", truncRunes(item, 65))
		}
		switch {
		case strings.Contains(item, "/"):
			canonical, ok := parseNetwork(item, true)
			if !ok {
				return fail()
			}
			item = canonical
		case strings.Contains(item, ":") || isDigitsDots(item):
			if strings.Contains(item, "%") {
				return fail()
			}
			addr, ok := parseIP(item)
			if !ok {
				return fail()
			}
			item = addr.String()
		case networksOnly:
			return fail()
		default:
			item = strings.TrimPrefix(item, "domain:")
			item = strings.TrimPrefix(item, "*.")
			item = strings.TrimRight(item, ".")
			encoded, err := idnaEncode(item)
			if err != nil {
				return fail()
			}
			host, err := Hostname(encoded)
			if err != nil {
				return fail()
			}
			item = host
		}
		if !seen[item] {
			seen[item] = true
			out = append(out, item)
		}
		if len(out) > 2048 {
			return nil, errors.New("Допустимо до 2048 адресов в списке")
		}
	}
	return out, nil
}

// RouteTargets — список целей маршрутизации (geosite/domain и ip/CIDR) как route_targets().
func RouteTargets(services, domains []string, networks map[string][]string) (sites, ips []string) {
	sites = []string{}
	ips = []string{}
	for _, name := range services {
		sites = append(sites, "geosite:"+name)
	}
	for _, name := range services {
		if target, ok := Dedicated[name]; ok {
			ips = append(ips, "geoip:"+target)
		}
	}
	for _, name := range services {
		ips = append(ips, ServiceCIDRs[name]...)
		ips = append(ips, networks[name]...)
	}
	for _, value := range domains {
		if _, ok := parseNetwork(value, true); ok {
			ips = append(ips, value)
		} else {
			sites = append(sites, "domain:"+value)
		}
	}
	return dedupeStrings(sites), dedupeStrings(ips)
}

var domainRegexp = regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+(?:[a-z]{2,63}|xn--[a-z0-9-]{1,58}[a-z0-9])$`)

// Hostname — hostname() из routes.py: домен (lowercase) или глобальный
// не-магистральный IP (канонический вид с сохранением zone); иначе ошибка.
func Hostname(value string) (string, error) {
	if addr, ok := parseIP(value); ok {
		if !isGlobalAddr(addr) || isMulticastAddr(addr) {
			return "", errors.New("Служебный адрес")
		}
		return addr.String(), nil
	}
	lower := strings.ToLower(value)
	if utf8.RuneCountInString(lower) > 253 || !domainRegexp.MatchString(lower) {
		return "", errors.New("Неверное доменное имя")
	}
	return lower, nil
}

// Eligible — eligible() из routes.py: пулы провайдеров для пользователя и
// режима (home/lte) с сортировкой (в lte безлимитные впереди) и лимитами.
func Eligible(providers []Provider, usage map[[2]int]float64, users int, user int, mode string) []Pool {
	sorted := append([]Provider(nil), providers...)
	limited := func(p Provider) bool { return mode == "lte" && p.LimitGB > 0 }
	sort.SliceStable(sorted, func(i, j int) bool {
		a, b := sorted[i], sorted[j]
		if limited(a) != limited(b) {
			return !limited(a)
		}
		if a.Priority != b.Priority {
			return a.Priority < b.Priority
		}
		return a.ID < b.ID
	})
	out := []Pool{}
	for _, p := range sorted {
		if mode == "lte" && p.LimitGB != 0 {
			// В Python при users==0 было бы ZeroDivisionError; такого вызова
			// нет (подписка строится для существующего пользователя).
			if users <= 0 {
				continue
			}
			if usage[[2]int{user, p.ID}] >= p.LimitGB/float64(users) {
				continue
			}
			total := 0.0
			for key, amount := range usage {
				if key[1] == p.ID {
					total += amount
				}
			}
			if total >= p.LimitGB {
				continue
			}
		}
		pool := p.Nodes[mode]
		if len(pool) > 0 {
			out = append(out, Pool{ProviderID: p.ID, Nodes: pool})
		}
	}
	return out
}

// ParseVLESS — vless() из routes.py: разбор vless:// (tcp/raw/ws/grpc,
// tls/reality) в плоский Xray-core 26 Node.
func ParseVLESS(link string) (Node, error) {
	u, err := urlSplit(trimPySpace(link))
	if err != nil {
		return Node{}, err
	}
	if u.scheme != "vless" {
		return Node{}, errors.New("Нужна VLESS-ссылка с портом")
	}
	port, hasPort, err := u.port()
	if err != nil {
		return Node{}, err
	}
	rawHost, hasHost := u.hostname()
	if !hasPort || port == 0 || !hasHost {
		return Node{}, errors.New("Нужна VLESS-ссылка с портом")
	}
	host, err := Hostname(rawHost)
	if err != nil {
		return Node{}, err
	}
	opts := parseQSL(u.query)
	network := "tcp"
	if v, ok := opts["type"]; ok {
		network = v
	}
	security := opts["security"]
	flow := opts["flow"]
	if (network != "tcp" && network != "raw" && network != "ws" && network != "grpc") ||
		(security != "reality" && security != "tls") {
		return Node{}, errors.New("Поддерживаются TCP, WS и gRPC с TLS или REALITY")
	}
	if flow != "" && (flow != "xtls-rprx-vision" || (network != "tcp" && network != "raw")) {
		return Node{}, errors.New("Неподдерживаемый flow")
	}
	encryption, hasEnc := opts["encryption"]
	if !hasEnc {
		encryption = "none"
	}
	allowInsecure, hasAI := opts["allowInsecure"]
	if !hasAI {
		allowInsecure = "0"
	}
	aiLower := strings.ToLower(allowInsecure)
	if encryption != "none" || (aiLower != "0" && aiLower != "false") {
		return Node{}, errors.New("Проверьте шифрование и сертификат")
	}
	sni := opts["sni"]
	if sni == "" {
		sni = host
	}
	serverName, err := Hostname(sni)
	if err != nil {
		return Node{}, err
	}
	fp := opts["fp"]
	if fp == "" {
		fp = "chrome"
	}
	tls := map[string]any{"serverName": serverName, "fingerprint": fp}
	if security == "reality" {
		key, sid := opts["pbk"], opts["sid"]
		if !realityKeyRe.MatchString(key) || !realitySIDRe.MatchString(sid) {
			return Node{}, errors.New("Неверный ключ или short ID REALITY")
		}
		tls["publicKey"] = key
		tls["shortId"] = sid
		tls["spiderX"] = opts["spx"]
	} else if alpn := opts["alpn"]; alpn != "" {
		tls["alpn"] = strings.Split(alpn, ",")
	}
	stream := map[string]any{"network": network, "security": security, security + "Settings": tls}
	switch network {
	case "ws":
		wsHost := opts["host"]
		if wsHost == "" {
			wsHost = serverName
		}
		resolvedHost, err := Hostname(wsHost)
		if err != nil {
			return Node{}, err
		}
		path := opts["path"]
		if path == "" {
			path = "/"
		}
		stream["wsSettings"] = map[string]any{"host": resolvedHost, "path": path}
	case "grpc":
		stream["grpcSettings"] = map[string]any{"serviceName": opts["serviceName"], "multiMode": opts["mode"] == "multi"}
	}
	username, _ := u.username()
	id, err := pythonUUID(username)
	if err != nil {
		return Node{}, err
	}
	settings := map[string]any{
		"address": host, "port": port, "id": id, "encryption": "none", "flow": flow,
	}
	return Node{Protocol: "vless", Settings: settings, StreamSettings: stream}, nil
}

// Feed разбирает ленту провайдера (feed() в routes.py): plain или base64url
// (снисходительное декодирование как в Python), группы home/lte/both/auto
// с эмодзи-маркерами; возвращает ноды home/lte и число пропущенных ссылок.
func Feed(text, group string) (map[string][]Node, int, error) {
	text = trimPySpace(text)
	if !strings.HasPrefix(text, "vless://") && !strings.Contains(text, "vless://") {
		raw, err := decodeFeedBase64(text)
		if err != nil {
			return nil, 0, err
		}
		if !utf8.Valid(raw) {
			return nil, 0, errors.New("invalid utf-8 in feed")
		}
		text = string(raw)
	}
	nodes := map[string][]Node{"home": {}, "lte": {}}
	skipped := 0
	current := group
	for _, rawLine := range splitLines(text) {
		line := trimPySpace(rawLine)
		if !strings.HasPrefix(line, "vless://") {
			continue
		}
		fragment := ""
		if _, after, ok := strings.Cut(line, "#"); ok {
			fragment = after
		}
		name := strings.ToLower(trimPySpace(unquote(fragment)))
		if group == "auto" {
			if wifiMarkerRe.MatchString(name) {
				current = "home"
				continue
			}
			if lteMarkerRe.MatchString(name) {
				current = "lte"
				continue
			}
		}
		node, err := ParseVLESS(line)
		if err != nil {
			skipped++
			continue
		}
		for _, target := range []string{"home", "lte"} {
			if current != target && current != "both" {
				continue
			}
			if !nodeIn(nodes[target], node) {
				nodes[target] = append(nodes[target], node)
			}
		}
	}
	empty := len(nodes["home"]) == 0 && len(nodes["lte"]) == 0
	if empty || (group == "auto" && (len(nodes["home"]) == 0 || len(nodes["lte"]) == 0)) {
		return nil, 0, errors.New("Проверьте группу и наличие поддерживаемых VLESS-ссылок")
	}
	return nodes, skipped, nil
}

// Build — build() из routes.py: профиль Xray (outbounds, balancers, rules,
// observatory) для home/lte; modern-развёртку VLESS делает приложение.
func Build(exit Node, pools []Pool, services, domains []string, mobile bool, networks map[string][]string, wsExit *Node) map[string]any {
	exitMap := flatMap(nodeToMap(exit))
	var wsMap map[string]any
	if wsExit != nil {
		wsMap = flatMap(nodeToMap(*wsExit))
	}
	direct := map[string]any{"tag": "direct", "protocol": "freedom"}
	out := []any{direct}
	rules := []any{}
	balancers := []any{}
	tags := []string{}
	type tier struct {
		pid   int
		nodes []*Node
	}
	tiers := []tier{{pid: 0, nodes: []*Node{nil}}}
	for i := range pools {
		poolNodes := make([]*Node, len(pools[i].Nodes))
		for j := range pools[i].Nodes {
			node := pools[i].Nodes[j]
			poolNodes[j] = &node
		}
		tiers = append(tiers, tier{pid: pools[i].ProviderID, nodes: poolNodes})
	}
	for index, t := range tiers {
		prefix := fmt.Sprintf("via-%d-", t.pid)
		tags = append(tags, prefix)
		for i, raw := range t.nodes {
			var node map[string]any
			if raw != nil {
				node = flatMap(nodeToMap(*raw))
			}
			throughWS := false
			if node != nil {
				if ss, ok := node["streamSettings"].(map[string]any); ok {
					if n, ok := ss["network"].(string); ok && n == "ws" {
						throughWS = true
					}
				}
			}
			var route map[string]any
			if throughWS && wsMap != nil {
				route = deepCopy(wsMap).(map[string]any)
			} else {
				route = deepCopy(exitMap).(map[string]any)
			}
			tag := prefix + strconv.Itoa(i)
			route["tag"] = tag
			if node != nil {
				relay := "entry-" + tag
				tagged := copyMap(node)
				tagged["tag"] = relay
				out = append(out, tagged)
				ss, ok := route["streamSettings"].(map[string]any)
				if !ok {
					ss = map[string]any{}
					route["streamSettings"] = ss
				}
				ss["sockopt"] = map[string]any{"dialerProxy": relay}
			}
			out = append(out, route)
		}
		fallback := "direct"
		if index+1 < len(tiers) {
			fallback = fmt.Sprintf("next-%d", index+1)
			out = append(out, map[string]any{"protocol": "loopback", "tag": fallback,
				"settings": map[string]any{"inboundTag": fallback}})
		}
		balancers = append(balancers, map[string]any{
			"tag": prefix, "selector": []string{prefix},
			"strategy": map[string]any{"type": "leastPing"}, "fallbackTag": fallback,
		})
		if index > 0 {
			rules = append(rules, map[string]any{
				"type": "field", "inboundTag": []string{fmt.Sprintf("next-%d", index)}, "balancerTag": prefix,
			})
		}
	}
	sites, ips := RouteTargets(services, domains, networks)
	if len(sites) > 0 {
		rules = append(rules, map[string]any{"type": "field", "domain": sites, "balancerTag": tags[0]})
	}
	if len(ips) > 0 {
		rules = append(rules, map[string]any{"type": "field", "ip": ips, "balancerTag": tags[0]})
	}
	rules = append(rules, map[string]any{"type": "field", "network": "tcp,udp", "outboundTag": "direct"})
	remarks := "Домашний"
	if mobile {
		remarks = "Мобильный"
	}
	return map[string]any{
		"remarks": remarks,
		"log":     map[string]any{"loglevel": "warning"},
		"inbounds": []any{map[string]any{
			"listen": "127.0.0.1", "port": 10808, "protocol": "socks", "tag": "local",
			"settings": map[string]any{"udp": true},
			"sniffing": map[string]any{"enabled": true, "destOverride": []string{"http", "tls", "quic"}, "routeOnly": true},
		}},
		"outbounds": out,
		"routing":   map[string]any{"domainStrategy": "AsIs", "rules": rules, "balancers": balancers},
		"observatory": map[string]any{
			"subjectSelector": tags, "probeUrl": "https://www.gstatic.com/generate_204",
			"probeInterval": "90s", "enableConcurrency": true,
		},
	}
}

// --------------------------------------------------------------------------
// Строковые/JSON-хелперы

// pyIsSpace — str.isspace() Python: unicode whitespace + управляющие 0x1c-0x1f.
func pyIsSpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}

func trimPySpace(s string) string {
	return strings.TrimFunc(s, pyIsSpace)
}

// splitRouteItems — re.split(r"[\s,;]+", s) без пустых элементов.
func splitRouteItems(s string) []string {
	var items []string
	start := -1
	for i, r := range s {
		if pyIsSpace(r) || r == ',' || r == ';' {
			if start >= 0 {
				items = append(items, s[start:i])
				start = -1
			}
			continue
		}
		if start < 0 {
			start = i
		}
	}
	if start >= 0 {
		items = append(items, s[start:])
	}
	return items
}

// splitLines — str.splitlines() Python (включая \r, \v, \f, \x1c-\x1e, \x85, U+2028/9).
func splitLines(s string) []string {
	lines := []string{}
	start := 0
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if isLineBreak(r) {
			lines = append(lines, s[start:i])
			if r == '\r' && i+size < len(s) && s[i+size] == '\n' {
				i += size + 1
			} else {
				i += size
			}
			start = i
			continue
		}
		i += size
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}

func isLineBreak(r rune) bool {
	switch r {
	case '\n', '\r', '\v', '\f', '\x1c', '\x1d', '\x1e', '\x85', '\u2028', '\u2029':
		return true
	}
	return false
}

func truncRunes(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n])
}

func dedupeStrings(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func allSchemeChars(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '+' || c == '-' || c == '.') {
			return false
		}
	}
	return true
}

func allASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isDigitsDots(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && c != '.' {
			return false
		}
	}
	return true
}

func isHexDigit(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func unhex(c byte) byte {
	switch {
	case c >= '0' && c <= '9':
		return c - '0'
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10
	default:
		return c - 'A' + 10
	}
}

var (
	realityKeyRe = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
	realitySIDRe = regexp.MustCompile(`^(?:[a-fA-F0-9]{2}){0,8}$`)
	ipvFutureRe  = regexp.MustCompile(`^[vV][a-fA-F0-9]+\..+$`)
)

// pythonUUID — uuid.UUID(str) + str(): снимает urn:/uuid:/{}/- и требует 32 hex.
func pythonUUID(s string) (string, error) {
	h := strings.ReplaceAll(s, "urn:", "")
	h = strings.ReplaceAll(h, "uuid:", "")
	h = strings.Trim(h, "{}")
	h = strings.ReplaceAll(h, "-", "")
	if len(h) != 32 {
		return "", errors.New("badly formed hexadecimal UUID string")
	}
	for i := 0; i < len(h); i++ {
		if !isHexDigit(h[i]) {
			return "", fmt.Errorf("invalid literal for int() with base 16: '%s'", h)
		}
	}
	u, err := uuid.Parse(h)
	if err != nil {
		return "", errors.New("badly formed hexadecimal UUID string")
	}
	return u.String(), nil
}

// --------------------------------------------------------------------------
// IP-адреса и сети — эквивалент Python ipaddress (3.14) на net/netip

// parseIP — ipaddress.ip_address() для строки: IPv4/IPv6; у IPv6 допускается
// scope id ("%zone", непустой, без второго '%'); у IPv4 zone запрещена.
func parseIP(s string) (netip.Addr, bool) {
	if s == "" {
		return netip.Addr{}, false
	}
	if i := strings.IndexByte(s, '%'); i >= 0 {
		if strings.Count(s, "%") > 1 || i == len(s)-1 {
			return netip.Addr{}, false
		}
		body, zone := s[:i], s[i+1:]
		if !strings.Contains(body, ":") {
			return netip.Addr{}, false
		}
		addr, err := netip.ParseAddr(body)
		if err != nil || !addr.Is6() {
			return netip.Addr{}, false
		}
		return addr.WithZone(zone), true
	}
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, false
	}
	return addr, true
}

func mustPrefixes(list ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(list))
	for i, s := range list {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

// Таблицы iana-ipv4/ipv6-special-registry из Python 3.14 ipaddress.py.
var (
	v4PrivateNetworks = mustPrefixes(
		"0.0.0.0/8", "10.0.0.0/8", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12",
		"192.0.0.0/24", "192.0.0.170/31", "192.0.2.0/24", "192.168.0.0/16", "198.18.0.0/15",
		"198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4", "255.255.255.255/32",
	)
	v4PrivateExceptions = mustPrefixes("192.0.0.9/32", "192.0.0.10/32")
	v4SharedNetwork     = netip.MustParsePrefix("100.64.0.0/10") // не private, но не global
	v4Multicast         = netip.MustParsePrefix("224.0.0.0/4")
	// ::ffff:0:0/96 из списка Python не нужен: v4-mapped адреса проверяются
	// по правилам IPv4 (как ipv4_mapped в Python).
	v6PrivateNetworks = mustPrefixes(
		"::1/128", "::/128", "64:ff9b:1::/48", "100::/64", "2001::/23",
		"2001:db8::/32", "2002::/16", "3fff::/20", "fc00::/7", "fe80::/10",
	)
	v6PrivateExceptions = mustPrefixes(
		"2001:1::1/128", "2001:1::2/128", "2001:3::/32", "2001:4:112::/48",
		"2001:20::/28", "2001:30::/28",
	)
	v6Multicast = netip.MustParsePrefix("ff00::/8")
)

func inAnyPrefix(a netip.Addr, nets []netip.Prefix) bool {
	for _, p := range nets {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// isGlobalAddr — addr.is_global из Python 3.14 (IPv4-mapped → правила IPv4).
func isGlobalAddr(addr netip.Addr) bool {
	a := addr.WithZone("")
	if a.Is4In6() {
		a = a.Unmap()
	}
	if a.Is4() {
		if v4SharedNetwork.Contains(a) {
			return false
		}
		return !inAnyPrefix(a, v4PrivateNetworks) || inAnyPrefix(a, v4PrivateExceptions)
	}
	return !inAnyPrefix(a, v6PrivateNetworks) || inAnyPrefix(a, v6PrivateExceptions)
}

// isMulticastAddr — addr.is_multicast из Python 3.14.
func isMulticastAddr(addr netip.Addr) bool {
	a := addr.WithZone("")
	if a.Is4In6() {
		a = a.Unmap()
	}
	if a.Is4() {
		return v4Multicast.Contains(a)
	}
	return v6Multicast.Contains(a)
}

// parseNetwork — ipaddress.ip_network() для строки со strict-режимом:
// префикс, dotted-netmask/hostmask IPv4 (и инверсия), ведущие нули префикса;
// возвращает каноническую строку "адрес/префикс" или false.
func parseNetwork(value string, strict bool) (string, bool) {
	parts := strings.Split(value, "/")
	if len(parts) > 2 {
		return "", false
	}
	addr, ok := parseIP(parts[0])
	if !ok {
		return "", false
	}
	zone := addr.Zone()
	plain := addr.WithZone("")
	isV4 := plain.Is4()
	maxBits := 128
	if isV4 {
		maxBits = 32
	}
	prefixLen := maxBits
	if len(parts) == 2 {
		mask := parts[1]
		if allASCIIDigits(mask) {
			n, err := strconv.Atoi(mask)
			if err != nil || n < 0 || n > maxBits {
				return "", false
			}
			prefixLen = n
		} else if isV4 {
			m, err := netip.ParseAddr(mask)
			if err != nil || !m.Is4() {
				return "", false
			}
			b := m.As4()
			v := uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
			n, ok := prefixFromMask(v)
			if !ok {
				n, ok = prefixFromMask(^v)
				if !ok {
					return "", false
				}
			}
			prefixLen = n
		} else {
			return "", false
		}
	}
	var network netip.Addr
	if isV4 {
		b := plain.As4()
		v := uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
		var mask uint32
		if prefixLen > 0 {
			mask = ^uint32(0) << uint(32-prefixLen)
		}
		netv := v & mask
		if strict && netv != v {
			return "", false
		}
		network = netip.AddrFrom4([4]byte{byte(netv >> 24), byte(netv >> 16), byte(netv >> 8), byte(netv)})
	} else {
		b := plain.As16()
		masked := b
		for i := 0; i < 16; i++ {
			start := i * 8
			switch {
			case prefixLen <= start:
				masked[i] = 0
			case prefixLen < start+8:
				keep := uint(prefixLen - start)
				masked[i] &= byte(0xff) << (8 - keep)
			}
		}
		if strict && masked != b {
			return "", false
		}
		network = netip.AddrFrom16(masked)
	}
	if zone != "" && network == plain {
		network = network.WithZone(zone)
	}
	return fmt.Sprintf("%s/%d", network.String(), prefixLen), true
}

// prefixFromMask — _prefix_from_ip_int: число ведущих единиц (32-битная маска).
func prefixFromMask(v uint32) (int, bool) {
	if v == 0 {
		return 0, true
	}
	tz := 0
	for tz < 32 && v&(uint32(1)<<uint(tz)) == 0 {
		tz++
	}
	prefixLen := 32 - tz
	leading := v >> uint(tz)
	allOnes := (uint32(1) << uint(prefixLen)) - 1
	if leading != allOnes {
		return 0, false
	}
	return prefixLen, true
}

// --------------------------------------------------------------------------
// urllib.parse: urlsplit / parse_qsl / unquote — порт CPython 3.14

type splitURL struct {
	scheme   string
	netloc   string
	path     string
	query    string
	fragment string
}

// urlSplit — порт _urlsplit (без NFKC-проверки netloc: экзотика).
func urlSplit(raw string) (splitURL, error) {
	u := strings.TrimLeftFunc(raw, func(r rune) bool { return r <= 0x20 })
	u = strings.Map(func(r rune) rune {
		if r == '\t' || r == '\r' || r == '\n' {
			return -1
		}
		return r
	}, u)
	var scheme string
	if i := strings.IndexByte(u, ':'); i > 0 && isASCIIAlpha(u[0]) && allSchemeChars(u[:i]) {
		scheme = strings.ToLower(u[:i])
		u = u[i+1:]
	}
	var netloc, query, fragment string
	if strings.HasPrefix(u, "//") {
		nl, rest := splitNetloc(u, 2)
		netloc = nl
		u = rest
		hasOpen := strings.Contains(netloc, "[")
		hasClose := strings.Contains(netloc, "]")
		if (hasOpen && !hasClose) || (hasClose && !hasOpen) {
			return splitURL{}, errors.New("Invalid IPv6 URL")
		}
		if hasOpen && hasClose {
			if err := checkBracketedNetloc(netloc); err != nil {
				return splitURL{}, err
			}
		}
	}
	if i := strings.IndexByte(u, '#'); i >= 0 {
		fragment = u[i+1:]
		u = u[:i]
	}
	if i := strings.IndexByte(u, '?'); i >= 0 {
		query = u[i+1:]
		u = u[:i]
	}
	return splitURL{scheme: scheme, netloc: netloc, path: u, query: query, fragment: fragment}, nil
}

func splitNetloc(u string, start int) (string, string) {
	delim := len(u)
	for _, c := range []byte{'/', '?', '#'} {
		if i := strings.IndexByte(u[start:], c); i >= 0 && start+i < delim {
			delim = start + i
		}
	}
	return u[start:delim], u[delim:]
}

func checkBracketedNetloc(netloc string) error {
	hostport := netloc
	if i := strings.LastIndexByte(netloc, '@'); i >= 0 {
		hostport = netloc[i+1:]
	}
	before, after, hasOpen := strings.Cut(hostport, "[")
	var hostname string
	if hasOpen {
		if before != "" {
			return errors.New("Invalid IPv6 URL")
		}
		h, rest, _ := strings.Cut(after, "]")
		hostname = h
		if rest != "" && !strings.HasPrefix(rest, ":") {
			return errors.New("Invalid IPv6 URL")
		}
	} else {
		hostname, _, _ = strings.Cut(hostport, ":")
	}
	return checkBracketedHost(hostname)
}

func checkBracketedHost(host string) error {
	if strings.HasPrefix(host, "v") || strings.HasPrefix(host, "V") {
		if !ipvFutureRe.MatchString(host) {
			return errors.New("IPvFuture address is invalid")
		}
		return nil
	}
	addr, ok := parseIP(host)
	if !ok {
		return fmt.Errorf("'%s' does not appear to be an IPv4 or IPv6 address", host)
	}
	if addr.Is4() {
		return errors.New("An IPv4 address cannot be in brackets")
	}
	return nil
}

func (u splitURL) hostinfo() (hostname string, port string, hasPort bool) {
	hostpart := u.netloc
	if i := strings.LastIndexByte(u.netloc, '@'); i >= 0 {
		hostpart = u.netloc[i+1:]
	}
	_, after, hasOpen := strings.Cut(hostpart, "[")
	if hasOpen {
		h, rest, _ := strings.Cut(after, "]")
		hostname = h
		if strings.HasPrefix(rest, ":") {
			port = rest[1:]
			hasPort = true
		}
	} else {
		h, p, hasColon := strings.Cut(hostpart, ":")
		hostname = h
		if hasColon {
			port = p
			hasPort = true
		}
	}
	if port == "" {
		hasPort = false
	}
	return hostname, port, hasPort
}

func (u splitURL) hostname() (string, bool) {
	h, _, _ := u.hostinfo()
	if h == "" {
		return "", false
	}
	body, zone, hasZone := strings.Cut(h, "%")
	lower := strings.ToLower(body)
	if hasZone {
		return lower + "%" + zone, true
	}
	return lower, true
}

func (u splitURL) hasUsername() bool {
	return strings.LastIndexByte(u.netloc, '@') >= 0
}

func (u splitURL) username() (string, bool) {
	i := strings.LastIndexByte(u.netloc, '@')
	if i < 0 {
		return "", false
	}
	name, _, _ := strings.Cut(u.netloc[:i], ":")
	return name, true
}

func (u splitURL) port() (int, bool, error) {
	_, p, hasPort := u.hostinfo()
	if !hasPort {
		return 0, false, nil
	}
	if !allASCIIDigits(p) {
		return 0, false, fmt.Errorf("Port could not be cast to integer value as '%s'", p)
	}
	trimmed := strings.TrimLeft(p, "0")
	if trimmed == "" {
		return 0, true, nil
	}
	if len(trimmed) > 5 {
		return 0, false, errors.New("Port out of range 0-65535")
	}
	n, err := strconv.Atoi(trimmed)
	if err != nil || n < 0 || n > 65535 {
		return 0, false, errors.New("Port out of range 0-65535")
	}
	return n, true, nil
}

// parseQSL — parse_qsl(query) с keep_blank_values=False и dict(): пары с пустым
// значением отбрасываются, разделитель только '&', '+' → пробел, %XX декодируется.
func parseQSL(qs string) map[string]string {
	out := map[string]string{}
	if qs == "" {
		return out
	}
	for _, pair := range strings.Split(qs, "&") {
		if pair == "" {
			continue
		}
		name, value, _ := strings.Cut(pair, "=")
		if value == "" {
			continue
		}
		out[unquotePlus(name)] = unquotePlus(value)
	}
	return out
}

func unquotePlus(s string) string {
	return unquote(strings.ReplaceAll(s, "+", " "))
}

// unquote — urllib.parse.unquote(..., errors="replace"): %XX в ASCII-сегментах
// декодируются как UTF-8 с заменой; не-ASCII руны не трогаются.
func unquote(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var b strings.Builder
	var chunk []byte
	flush := func() {
		if len(chunk) > 0 {
			b.WriteString(decodeUTF8Replace(unquoteASCII(chunk)))
			chunk = chunk[:0]
		}
	}
	for _, r := range s {
		if r < 0x80 {
			chunk = append(chunk, byte(r))
		} else {
			flush()
			b.WriteRune(r)
		}
	}
	flush()
	return b.String()
}

func unquoteASCII(in []byte) []byte {
	parts := strings.Split(string(in), "%")
	if len(parts) == 1 {
		return in
	}
	out := append([]byte{}, parts[0]...)
	for _, p := range parts[1:] {
		if len(p) >= 2 && isHexDigit(p[0]) && isHexDigit(p[1]) {
			out = append(out, unhex(p[0])<<4|unhex(p[1]))
			out = append(out, p[2:]...)
		} else {
			out = append(out, '%')
			out = append(out, p...)
		}
	}
	return out
}

// decodeUTF8Replace — UTF-8 декодирование с errors="replace" (как Python:
// один U+FFFD на максимальную недопустимую подпоследовательность).
func decodeUTF8Replace(b []byte) string {
	var sb strings.Builder
	for i := 0; i < len(b); {
		c := b[i]
		if c < 0x80 {
			sb.WriteByte(c)
			i++
			continue
		}
		var need int
		lo, hi := byte(0x80), byte(0xBF)
		switch {
		case c >= 0xC2 && c <= 0xDF:
			need = 1
		case c == 0xE0:
			need = 2
			lo = 0xA0
		case c >= 0xE1 && c <= 0xEC:
			need = 2
		case c == 0xED:
			need = 2
			hi = 0x9F
		case c >= 0xEE && c <= 0xEF:
			need = 2
		case c == 0xF0:
			need = 3
			lo = 0x90
		case c >= 0xF1 && c <= 0xF3:
			need = 3
		case c == 0xF4:
			need = 3
			hi = 0x8F
		default:
			sb.WriteRune(0xFFFD)
			i++
			continue
		}
		if i+1 >= len(b) || b[i+1] < lo || b[i+1] > hi {
			sb.WriteRune(0xFFFD)
			i++
			continue
		}
		j := 2
		for j <= need {
			if i+j >= len(b) || b[i+j] < 0x80 || b[i+j] > 0xBF {
				break
			}
			j++
		}
		if j <= need {
			sb.WriteRune(0xFFFD)
			i += j
			continue
		}
		r, size := utf8.DecodeRune(b[i:])
		sb.WriteRune(r)
		i += size
	}
	return sb.String()
}

// decodeFeedBase64 — снисходительное urlsafe_b64decode Python: '-'→'+', '_'→'/',
// не-алфавитные символы (включая '=' и не-ASCII) отбрасываются; длина ≡ 1 mod 4 — ошибка.
func decodeFeedBase64(s string) ([]byte, error) {
	filtered := make([]byte, 0, len(s))
	for _, r := range s {
		if pyIsSpace(r) {
			continue
		}
		switch {
		case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '+', r == '/':
			filtered = append(filtered, byte(r))
		case r == '-':
			filtered = append(filtered, '+')
		case r == '_':
			filtered = append(filtered, '/')
		}
	}
	if len(filtered)%4 == 1 {
		return nil, fmt.Errorf("Invalid base64-encoded string: number of data characters (%d) cannot be 1 more than a multiple of 4", len(filtered))
	}
	out, err := base64.RawStdEncoding.DecodeString(string(filtered))
	if err != nil {
		return nil, err
	}
	return out, nil
}

// --------------------------------------------------------------------------
// Маркеры групп в auto-лентах: \s как в Python re + эмодзи 👇/⬇️

const pySpaceClass = `	\n\v\f\r \x1c-\x1f\x{85}\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}`

// pySpaceRe — \s из Python re (Unicode whitespace) в синтаксисе RE2.
const pySpaceRe = `[` + pySpaceClass + `]`

var (
	wifiMarkerRe = regexp.MustCompile(`^wi-?fi` + pySpaceRe + `*[\x{1F447}\x{2B07}\x{FE0F}]*$`)
	lteMarkerRe  = regexp.MustCompile(`^lte(?:` + pySpaceRe + `*\(мобильный интернет\))?` +
		pySpaceRe + `*[\x{1F447}\x{2B07}\x{FE0F}]*$`)
)

func nodeIn(list []Node, node Node) bool {
	for _, existing := range list {
		if reflect.DeepEqual(existing, node) {
			return true
		}
	}
	return false
}

// --------------------------------------------------------------------------
// flat() и сборка профиля

// nodeToMap превращает Node в map, опуская отсутствующие поля (как ключи
// dict в Python: Node{StreamSettings: {}} → {"streamSettings": {}}).
func nodeToMap(n Node) map[string]any {
	m := map[string]any{}
	if n.Protocol != "" {
		m["protocol"] = n.Protocol
	}
	if n.Settings != nil {
		m["settings"] = n.Settings
	}
	if n.StreamSettings != nil {
		m["streamSettings"] = n.StreamSettings
	}
	return m
}

// flatMap — flat() из routes.py: legacy settings.vnext (Xray < 26) → плоские
// Xray 26 settings; пустой/битый vnext оставляем как есть (в Python был бы IndexError).
func flatMap(node map[string]any) map[string]any {
	if node == nil {
		return nil
	}
	settings, ok := node["settings"].(map[string]any)
	if proto, _ := node["protocol"].(string); proto != "vless" || !ok {
		return node
	}
	vnext, ok := settings["vnext"]
	if !ok {
		return node
	}
	server := firstMap(vnext)
	if server == nil {
		return node
	}
	auth := map[string]any{}
	if first := firstMap(server["users"]); first != nil {
		auth = first
	}
	newSettings := map[string]any{}
	for k, v := range server {
		if k != "users" {
			newSettings[k] = v
		}
	}
	for k, v := range auth {
		newSettings[k] = v
	}
	out := copyMap(node)
	out["settings"] = newSettings
	return out
}

func firstMap(v any) map[string]any {
	switch list := v.(type) {
	case []any:
		if len(list) == 0 {
			return nil
		}
		m, _ := list[0].(map[string]any)
		return m
	case []map[string]any:
		if len(list) == 0 {
			return nil
		}
		return list[0]
	}
	return nil
}

func copyMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func deepCopy(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, item := range x {
			out[k] = deepCopy(item)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = deepCopy(item)
		}
		return out
	case []string:
		out := make([]string, len(x))
		copy(out, x)
		return out
	case map[string]string:
		out := make(map[string]string, len(x))
		for k, item := range x {
			out[k] = item
		}
		return out
	default:
		return v
	}
}

// --------------------------------------------------------------------------
// IDNA 2003 (encodings.idna Python): nameprep-подобная свёртка + punycode.
// x/net/idna недоступен: он тянет golang.org/x/text, которого нет в go.mod/go.sum.

var errIDNA = errors.New("invalid idna label")

// idnaEncode — encodings.idna.Codec.encode: ASCII-вход не меняется (проверка
// пустых/длинных меток), не-ASCII метки сворачиваются и кодируются punycode.
func idnaEncode(s string) (string, error) {
	if s == "" {
		return "", nil
	}
	if isASCII(s) {
		labels := strings.Split(s, ".")
		for i := 0; i < len(labels)-1; i++ {
			if labels[i] == "" {
				return "", errIDNA
			}
		}
		for _, label := range labels {
			if len(label) >= 64 {
				return "", errIDNA
			}
		}
		return s, nil
	}
	labels := splitIDNADots(s)
	trailing := false
	if len(labels) > 0 && labels[len(labels)-1] == "" {
		trailing = true
		labels = labels[:len(labels)-1]
	}
	out := make([]string, 0, len(labels))
	for _, label := range labels {
		enc, err := toASCIILabel(label)
		if err != nil {
			return "", err
		}
		out = append(out, enc)
	}
	res := strings.Join(out, ".")
	if trailing {
		res += "."
	}
	return res, nil
}

func splitIDNADots(s string) []string {
	labels := []string{}
	start := 0
	for i, r := range s {
		if r == '.' || r == '\u3002' || r == '\uff0e' || r == '\uff61' {
			labels = append(labels, s[start:i])
			start = i + utf8.RuneLen(r)
		}
	}
	labels = append(labels, s[start:])
	return labels
}

func toASCIILabel(label string) (string, error) {
	if isASCII(label) {
		if len(label) == 0 || len(label) >= 64 {
			return "", errIDNA
		}
		return label, nil
	}
	prepped, err := nameprep(label)
	if err != nil {
		return "", err
	}
	if isASCII(prepped) {
		if len(prepped) == 0 || len(prepped) >= 64 {
			return "", errIDNA
		}
		return prepped, nil
	}
	if strings.HasPrefix(strings.ToLower(prepped), "xn--") {
		return "", errIDNA
	}
	enc := "xn--" + punycodeEncode(prepped)
	if len(enc) >= 64 {
		return "", errIDNA
	}
	return enc, nil
}

// nameprep — RFC 3491-совместимая нормализация: B.1→ничто, B.2 (lower/NFKC-
// подобное свёртывание), запрещённые C.*, bidi D.1/D.2.
func nameprep(label string) (string, error) {
	var b strings.Builder
	for _, r := range label {
		if isTableB1(r) {
			continue
		}
		b.WriteString(foldRune(r))
	}
	prepped := b.String()
	for _, r := range prepped {
		if isProhibited(r) {
			return "", errIDNA
		}
	}
	runes := []rune(prepped)
	hasRandAL := false
	for _, r := range runes {
		if isRandAL(r) {
			hasRandAL = true
			break
		}
	}
	if hasRandAL {
		for _, r := range runes {
			// D.2 — bidi-класс L; у букв RandAL-письменностей класс R/AL, не L.
			if unicode.Is(unicode.L, r) && !isRandAL(r) {
				return "", errIDNA
			}
		}
		if !isRandAL(runes[0]) || !isRandAL(runes[len(runes)-1]) {
			return "", errIDNA
		}
	}
	return prepped, nil
}

func isTableB1(r rune) bool {
	switch {
	case r == 0x00AD, r == 0x034F, r == 0x1806, r == 0x2060, r == 0xFEFF:
		return true
	case r >= 0x180B && r <= 0x180D, r >= 0x200B && r <= 0x200D, r >= 0xFE00 && r <= 0xFE0F:
		return true
	}
	return false
}

var compatibilityMap = map[rune]string{
	0xFB00: "ff", 0xFB01: "fi", 0xFB02: "fl", 0xFB03: "ffi", 0xFB04: "ffl", 0xFB05: "st", 0xFB06: "st",
	0x2160: "i", 0x2161: "ii", 0x2162: "iii", 0x2163: "iv", 0x2164: "v", 0x2165: "vi", 0x2166: "vii",
	0x2167: "viii", 0x2168: "ix", 0x2169: "x", 0x216A: "xi", 0x216B: "xii", 0x216C: "l", 0x216D: "c",
	0x216E: "d", 0x216F: "m",
	0x2170: "i", 0x2171: "ii", 0x2172: "iii", 0x2173: "iv", 0x2174: "v", 0x2175: "vi", 0x2176: "vii",
	0x2177: "viii", 0x2178: "ix", 0x2179: "x", 0x217A: "xi", 0x217B: "xii", 0x217C: "l", 0x217D: "c",
	0x217E: "d", 0x217F: "m",
}

// foldRune — map_table_b2 одной руны (casefold + NFKC-подобные замены).
func foldRune(r rune) string {
	switch {
	case r == 'ß':
		return "ss"
	case r == 'ς':
		return "σ"
	case r == 'µ':
		return "μ"
	case r == 'ſ':
		return "s"
	case r >= 0xFF01 && r <= 0xFF5E: // полноширинные ASCII-формы
		return strings.ToLower(string(r - 0xFEE0))
	case r == 0x3000:
		return " "
	}
	if mapped, ok := compatibilityMap[r]; ok {
		return mapped
	}
	return strings.ToLower(string(unicode.ToLower(r)))
}

// isProhibited — таблицы RFC 3454 C.1.2, C.2.2, C.3–C.9.
func isProhibited(r rune) bool {
	switch {
	case r == 0x00A0 || r == 0x1680 || (r >= 0x2000 && r <= 0x200B) || r == 0x202F || r == 0x205F || r == 0x3000:
		return true
	case r <= 0x1F || r == 0x7F:
		return true
	case r >= 0xE000 && r <= 0xF8FF, r >= 0xF0000 && r <= 0xFFFFD, r >= 0x100000 && r <= 0x10FFFD:
		return true
	case r >= 0xFDD0 && r <= 0xFDEF, (r & 0xFFFE) == 0xFFFE:
		return true
	case r >= 0xD800 && r <= 0xDFFF:
		return true
	case r >= 0xFFF9 && r <= 0xFFFD:
		return true
	case r >= 0x2FF0 && r <= 0x2FFB:
		return true
	case r == 0x0340 || r == 0x0341 || r == 0x200E || r == 0x200F ||
		(r >= 0x202A && r <= 0x202E) || (r >= 0x206A && r <= 0x206F):
		return true
	case r == 0xE0001 || (r >= 0xE0020 && r <= 0xE007F):
		return true
	}
	return false
}

// isRandAL — таблица RFC 3454 D.1 (RandALCat): иврит/арабский и их формы.
func isRandAL(r rune) bool {
	switch {
	case r == 0x05BE || r == 0x05C0 || r == 0x05C3 || r == 0x200F:
		return true
	case r >= 0x05D0 && r <= 0x05EA, r >= 0x05F0 && r <= 0x05F4:
		return true
	case r == 0x061B || r == 0x061F || r == 0x06DD:
		return true
	case r >= 0x0621 && r <= 0x063A, r >= 0x0640 && r <= 0x064A, r >= 0x066D && r <= 0x066F:
		return true
	case r >= 0x0671 && r <= 0x06D5, r >= 0x06E5 && r <= 0x06E6, r >= 0x06FA && r <= 0x06FE:
		return true
	case r >= 0x0700 && r <= 0x070D, r == 0x0710, r >= 0x0712 && r <= 0x072C, r >= 0x0780 && r <= 0x07A5, r == 0x07B1:
		return true
	case r == 0xFB1D || (r >= 0xFB1F && r <= 0xFB28), r >= 0xFB2A && r <= 0xFB36, r >= 0xFB38 && r <= 0xFB3C:
		return true
	case r == 0xFB3E || r == 0xFB40 || r == 0xFB41 || r == 0xFB43 || r == 0xFB44:
		return true
	case r >= 0xFB46 && r <= 0xFBB1, r >= 0xFBD3 && r <= 0xFD3D, r >= 0xFD50 && r <= 0xFD8F:
		return true
	case r >= 0xFD92 && r <= 0xFDC7, r >= 0xFDF0 && r <= 0xFDFC:
		return true
	case r >= 0xFE70 && r <= 0xFE74, r >= 0xFE76 && r <= 0xFEFC:
		return true
	}
	return false
}

const (
	punyBase        = 36
	punyTMin        = 1
	punyTMax        = 26
	punySkew        = 38
	punyDamp        = 700
	punyInitialBias = 72
	punyInitialN    = 128
)

// punycodeEncode — RFC 3492 (label.encode("punycode") в Python).
func punycodeEncode(s string) string {
	runes := []rune(s)
	out := make([]byte, 0, len(s)+8)
	basic := 0
	for _, r := range runes {
		if r < 0x80 {
			out = append(out, byte(r))
			basic++
		}
	}
	h := basic
	if basic > 0 {
		out = append(out, '-')
	}
	n := punyInitialN
	delta := 0
	bias := punyInitialBias
	for h < len(runes) {
		m := int(^uint32(0) >> 1)
		for _, r := range runes {
			if int(r) >= n && int(r) < m {
				m = int(r)
			}
		}
		delta += (m - n) * (h + 1)
		n = m
		for _, r := range runes {
			if int(r) < n {
				delta++
			}
			if int(r) == n {
				q := delta
				for k := punyBase; ; k += punyBase {
					t := k - bias
					if t < punyTMin {
						t = punyTMin
					} else if t > punyTMax {
						t = punyTMax
					}
					if q < t {
						break
					}
					out = append(out, encodePunyDigit(t+(q-t)%(punyBase-t)))
					q = (q - t) / (punyBase - t)
				}
				out = append(out, encodePunyDigit(q))
				bias = adaptPunyBias(delta, h+1, h == basic)
				delta = 0
				h++
			}
		}
		delta++
		n++
	}
	return string(out)
}

func encodePunyDigit(d int) byte {
	if d < 26 {
		return byte('a' + d)
	}
	return byte('0' + (d - 26))
}

func adaptPunyBias(delta, numPoints int, firstTime bool) int {
	if firstTime {
		delta /= punyDamp
	} else {
		delta /= 2
	}
	delta += delta / numPoints
	k := 0
	for delta > (punyBase-punyTMin)*punyTMax/2 {
		delta /= punyBase - punyTMin
		k += punyBase
	}
	return k + (punyBase-punyTMin+1)*delta/(delta+punySkew)
}
