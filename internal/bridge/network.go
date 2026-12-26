package bridge

// Сеть lab-bridge — порт ping_stat/default_route/network_state из
// lab_bridge.py: `ip route show default`, `ping -n -c 3 -W 1` до шлюза и
// 1.1.1.1 (loss/rtt), `getent hosts ya.ru` с замером времени, `ip neigh
// show` (только по интерфейсу маршрута, численная сортировка IP), скорости
// rx/tx по /proc/net/dev (Config.ProcNetDev) относительно предыдущего замера
// (Config.Now, интервал строго > 1 с).

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const defaultProcNetDev = "/proc/net/dev"

var (
	pingLossRe = regexp.MustCompile(`(\d+(?:\.\d+)?)% packet loss`)
	pingRTTRe  = regexp.MustCompile(`= [\d.]+/([\d.]+)/`)
	routeDevRe = regexp.MustCompile(`dev (\S+)`)
	routeGWRe  = regexp.MustCompile(`via (\d+\.\d+\.\d+\.\d+)`)
)

// netSample — предыдущий замер /proc/net/dev (net_prev в Python).
type netSample struct {
	iface string
	rx    int64
	tx    int64
	ts    float64
}

// pingStat — ping_stat(host): `ping -n -c 3 -W 1 <host>` (timeout 8 с);
// loss из «N% packet loss», rtt_ms = round(avg, 1) из «= min/avg/max/».
type pingStat struct {
	Host  string   `json:"host"`
	OK    bool     `json:"ok"`
	RTTMS *pyFloat `json:"rtt_ms"`
	Loss  *pyFloat `json:"loss"`
}

type networkDNS struct {
	Host string `json:"host"`
	OK   bool   `json:"ok"`
	MS   int64  `json:"ms"`
}

type networkIface struct {
	Name   string  `json:"name"`
	RxMbps pyFloat `json:"rx_mbps"`
	TxMbps pyFloat `json:"tx_mbps"`
}

type networkClient struct {
	IP    string `json:"ip"`
	MAC   string `json:"mac"`
	State string `json:"state"`
	Dev   string `json:"dev"`
}

// networkResponse — network_state(): порядок ключей как в Python dict.
type networkResponse struct {
	OK       bool            `json:"ok"`
	Gateway  pingStat        `json:"gateway"`
	Internet pingStat        `json:"internet"`
	DNS      networkDNS      `json:"dns"`
	Iface    networkIface    `json:"iface"`
	Clients  []networkClient `json:"clients"`
	Count    int             `json:"count"`
}

func (s *Server) pingStat(host string) pingStat {
	code, out, _ := s.run(8*time.Second, "ping", "-n", "-c", "3", "-W", "1", host)
	result := pingStat{Host: host, OK: code == 0}
	if match := pingLossRe.FindStringSubmatch(out); match != nil {
		if value, err := strconv.ParseFloat(match[1], 64); err == nil {
			loss := pyFloat(value)
			result.Loss = &loss
		}
	}
	if match := pingRTTRe.FindStringSubmatch(out); match != nil {
		if value, err := strconv.ParseFloat(match[1], 64); err == nil {
			rounded := pyFloat(pyRound(value, 1))
			result.RTTMS = &rounded
		}
	}
	return result
}

// defaultRoute — default_route(): `ip route show default` (timeout 5 с);
// шлюз из «via a.b.c.d» (иначе 192.168.1.1), интерфейс из «dev X» (иначе "").
func (s *Server) defaultRoute() (string, string) {
	_, out, _ := s.run(5*time.Second, "ip", "route", "show", "default")
	gateway := "192.168.1.1"
	if match := routeGWRe.FindStringSubmatch(out); match != nil {
		gateway = match[1]
	}
	iface := ""
	if match := routeDevRe.FindStringSubmatch(out); match != nil {
		iface = match[1]
	}
	return gateway, iface
}

func indexOf(parts []string, want string) int {
	for i, part := range parts {
		if part == want {
			return i
		}
	}
	return -1
}

// compareIntKeys — сравнение tuple(int, ...) как в Python.
func compareIntKeys(a, b []int64) int {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	for i := 0; i < n; i++ {
		if a[i] != b[i] {
			if a[i] < b[i] {
				return -1
			}
			return 1
		}
	}
	switch {
	case len(a) < len(b):
		return -1
	case len(a) > len(b):
		return 1
	}
	return 0
}

// readNetDevRates — часть network_state по /proc/net/dev: первая строка
// интерфейса iface, rx = fields[0], tx = fields[8]; при предыдущем замере
// того же интерфейса со строго большим интервалом (> 1 с) и неубывающих
// счётчиках — round((delta)*8/delta_t/1e6, 2); предыдущий замер обновляется
// всегда. Ошибки чтения/разбора (OSError/IndexError/ValueError) → (0, 0).
func (s *Server) readNetDevRates(iface string) (pyFloat, pyFloat) {
	raw, err := s.cfg.ReadFile(s.cfg.ProcNetDev)
	if err != nil || !utf8.Valid(raw) {
		return 0, 0
	}
	for _, line := range pySplitLines(string(raw)) {
		if !strings.Contains(line, ":") {
			continue
		}
		head, rest, _ := strings.Cut(line, ":")
		if strings.TrimSpace(head) != iface {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) < 9 {
			return 0, 0
		}
		rx, errRX := pyIntString(fields[0])
		tx, errTX := pyIntString(fields[8])
		if errRX != nil || errTX != nil {
			return 0, 0
		}
		now := s.nowSec()
		rxMbps, txMbps := pyFloat(0), pyFloat(0)
		s.netMu.Lock()
		previous := s.netPrev
		if previous.iface == iface && now > previous.ts+1 && rx >= previous.rx && tx >= previous.tx {
			delta := now - previous.ts
			rxMbps = pyFloat(pyRound(float64(rx-previous.rx)*8/delta/1_000_000, 2))
			txMbps = pyFloat(pyRound(float64(tx-previous.tx)*8/delta/1_000_000, 2))
		}
		s.netPrev = netSample{iface: iface, rx: rx, tx: tx, ts: now}
		s.netMu.Unlock()
		return rxMbps, txMbps
	}
	return 0, 0
}

// networkState — network_state(): шлюз и интернет через ping_stat, DNS
// getent с замером (round(мс)), соседи из `ip neigh show` (lladdr,
// не-двоеточие в IP, фильтр по интерфейсу при непустом iface, state в
// верхнем регистре, численная сортировка IP), rx/tx mbps из /proc/net/dev.
func (s *Server) networkState() (networkResponse, error) {
	gatewayIP, iface := s.defaultRoute()
	gateway := s.pingStat(gatewayIP)
	internet := s.pingStat("1.1.1.1")
	started := s.nowSec()
	dnsCode, dnsOut, _ := s.run(5*time.Second, "getent", "hosts", "ya.ru")
	dnsMS := int64(math.RoundToEven((s.nowSec() - started) * 1000))
	dnsOK := dnsCode == 0 && strings.TrimSpace(dnsOut) != ""

	_, neighOut, _ := s.run(5*time.Second, "ip", "neigh", "show")
	clients := make([]networkClient, 0)
	for _, line := range pySplitLines(neighOut) {
		parts := strings.Fields(line)
		if len(parts) == 0 || indexOf(parts, "lladdr") < 0 || strings.Contains(parts[0], ":") {
			continue
		}
		dev := ""
		if idx := indexOf(parts, "dev"); idx >= 0 {
			if idx+1 >= len(parts) {
				return networkResponse{}, fmt.Errorf("bridge: network_state: ip neigh: dev без значения (%q)", line)
			}
			dev = parts[idx+1]
		}
		if iface != "" && dev != iface {
			continue
		}
		mac := ""
		if idx := indexOf(parts, "lladdr"); idx+1 < len(parts) {
			mac = parts[idx+1]
		}
		clients = append(clients, networkClient{
			IP:    parts[0],
			MAC:   mac,
			State: strings.ToUpper(parts[len(parts)-1]),
			Dev:   dev,
		})
	}

	// clients.sort(key=lambda c: tuple(int(part) for part in c["ip"].split(".")))
	type keyedClient struct {
		client networkClient
		key    []int64
	}
	keyed := make([]keyedClient, 0, len(clients))
	for _, client := range clients {
		parts := strings.Split(client.IP, ".")
		key := make([]int64, 0, len(parts))
		for _, part := range parts {
			value, err := pyIntString(part)
			if err != nil {
				return networkResponse{}, fmt.Errorf("bridge: network_state: ip %q: %w", client.IP, err)
			}
			key = append(key, value)
		}
		keyed = append(keyed, keyedClient{client: client, key: key})
	}
	sort.SliceStable(keyed, func(i, j int) bool {
		return compareIntKeys(keyed[i].key, keyed[j].key) < 0
	})
	for i := range keyed {
		clients[i] = keyed[i].client
	}

	rxMbps, txMbps := s.readNetDevRates(iface)
	return networkResponse{
		OK:       true,
		Gateway:  gateway,
		Internet: internet,
		DNS:      networkDNS{Host: "ya.ru", OK: dnsOK, MS: dnsMS},
		Iface:    networkIface{Name: iface, RxMbps: rxMbps, TxMbps: txMbps},
		Clients:  clients,
		Count:    len(clients),
	}, nil
}
