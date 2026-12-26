package bridge

// Local-AI и WoL lab-bridge — порт LABELS/tcp_open/ssh_configured/ssh_ready/
// model_ready/local_ai_status/wol_packet/wol_start из lab_bridge.py: ping +
// TCP 22/8080, SSH-проба (BatchMode, known_hosts), проверка модели через
// LOCAL_AI_MODEL_URL (без прокси из окружения), окно пробуждения
// LOCAL_AI_WOL_TIMEOUT и WoL-пакет 102 байта (FF*6 + MAC*16) UDP-broadcast
// на 255.255.255.255:9. Швы: Config.Run (ping/ssh), Config.DialTCP
// (TCP-проба), Config.WOLAddr (адрес получателя WoL; тесты — 127.0.0.1),
// Config.HTTPClient (модель). Русские тексты состояний — дословно.

import (
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	localAIDefaultHost       = "192.168.1.64"
	localAIDefaultWOLTimeout = 180
	localAIDefaultSSHKey     = "/etc/lab-bridge/local-ai/id_ed25519"
	localAIDefaultKnownHosts = "/etc/lab-bridge/local-ai/known_hosts"
	localAIDefaultModelURL   = "http://192.168.1.64:1234/v1/models"
	defaultWOLAddr           = "255.255.255.255:9"
	localAITCPTimeout        = 1500 * time.Millisecond // socket.create_connection(..., timeout=1.5)
	localAIPingTimeout       = 5 * time.Second
	localAISSHTimeout        = 8 * time.Second
	localAIModelTimeout      = 4 * time.Second
	localAINoteMax           = 120 // sanitize((out or err).strip())[:120]
	localAIDetailNoteMax     = 80  // note[:80] в detail

	wolRepeatCount = 16 // MAC повторяется 16 раз после 6 байт 0xFF
)

// localAIMACRe — re.fullmatch(r"([0-9A-Fa-f]{2}:){5}[0-9A-Fa-f]{2}", MAC);
// якорь \z (а не $) — хвостовой перевод строки не допускается.
var localAIMACRe = regexp.MustCompile(`^([0-9A-Fa-f]{2}:){5}[0-9A-Fa-f]{2}\z`)

// localAILabels — LABELS из lab_bridge.py (русские подписи состояний).
var localAILabels = map[string]string{
	"offline":  "Нет связи",
	"answer":   "Получен ответ",
	"starting": "Запускается",
	"ssh":      "Basalt доступен",
	"model":    "Модель готова",
	"error":    "Ошибка",
}

// localAIConfig — настройки LOCAL_AI_* (читаются в New).
type localAIConfig struct {
	Host       string
	MAC        string
	Timeout    int64
	SSHKey     string
	SSHUser    string
	KnownHosts string
	ModelURL   string
	Alias      string
}

// dialTCP — tcp_open(port, timeout=1.5): socket.create_connection.
func dialTCP(host string, port int, timeout time.Duration) bool {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), timeout)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// fileExists — os.path.isfile: обычный файл (симлинки разыменовываются).
func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// sshConfigured — ssh_configured(): пользователь задан и оба файла (ключ,
// known_hosts) существуют как обычные файлы.
func (s *Server) sshConfigured() bool {
	return s.localAI.SSHUser != "" &&
		fileExists(s.localAI.SSHKey) &&
		fileExists(s.localAI.KnownHosts)
}

// sshReady — ssh_ready(): проба `ssh ... user@host hostname` (timeout 8 с);
// без настроенного SSH — configured=false (None в Python). note —
// sanitize((out or err).strip())[:120].
func (s *Server) sshReady() (configured, ok bool, note string) {
	if !s.sshConfigured() {
		return false, false, ""
	}
	code, out, errOut := s.run(localAISSHTimeout, "ssh",
		"-i", s.localAI.SSHKey,
		"-o", "BatchMode=yes",
		"-o", "StrictHostKeyChecking=yes",
		"-o", "UserKnownHostsFile="+s.localAI.KnownHosts,
		"-o", "ConnectTimeout=4",
		"-o", "ProxyCommand=none",
		s.localAI.SSHUser+"@"+s.localAI.Host,
		"hostname",
	)
	text := out
	if text == "" {
		text = errOut
	}
	return true, code == 0, truncRunes(Sanitize(strings.TrimSpace(text)), localAINoteMax)
}

// modelReady — model_ready(): None (модель не настроена — пустой URL; *bool
// nil), false при ошибке соединения/не-2xx, true для не-JSON 2xx и объекта
// без data-списка; для {"data": [...]} — наличие моделей (или alias).
// Не-UTF-8 тело на 2xx — UnicodeDecodeError в Python (не ловится) → ошибка
// (500). Запрос без прокси из окружения (httpx.Client), редиректы — как
// urllib (следуем).
func (s *Server) modelReady() (*bool, error) {
	if s.localAI.ModelURL == "" {
		return nil, nil
	}
	trueVal, falseVal := true, false
	resp, err := s.httpClient(localAIModelTimeout, true).Get(s.localAI.ModelURL)
	if err != nil {
		return &falseVal, nil
	}
	raw, readErr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &falseVal, nil
	}
	if readErr != nil {
		return &falseVal, nil
	}
	if !utf8.Valid(raw) {
		return nil, fmt.Errorf("bridge: model_ready: ответ не в UTF-8")
	}
	body, err := decodeJSON(raw)
	if err != nil {
		return &trueVal, nil // plain 2xx health/status response
	}
	object, ok := body.(map[string]any)
	if !ok {
		return &trueVal, nil
	}
	list, ok := object["data"].([]any)
	if !ok {
		return &trueVal, nil
	}
	names := make([]string, 0, len(list))
	for _, item := range list {
		if entry, ok := item.(map[string]any); ok {
			names = append(names, pyStrOr(entry["id"], ""))
		}
	}
	if s.localAI.Alias != "" {
		for _, name := range names {
			if name == s.localAI.Alias {
				return &trueVal, nil
			}
		}
		return &falseVal, nil
	}
	if len(names) > 0 {
		return &trueVal, nil
	}
	return &falseVal, nil
}

// localAIWOL — поле wol ответа /host/local-ai/status.
type localAIWOL struct {
	Configured bool  `json:"configured"`
	Polling    bool  `json:"polling"`
	Until      int64 `json:"until"`
}

// localAIModel — поле model ответа /host/local-ai/status.
type localAIModel struct {
	URL   string `json:"url"`
	Alias string `json:"alias"`
	Ready bool   `json:"ready"`
}

// localAIStatusResponse — local_ai_status(): порядок ключей как в Python
// dict (host, wol, ssh, model, state, label, detail).
type localAIStatusResponse struct {
	Host   string       `json:"host"`
	WOL    localAIWOL   `json:"wol"`
	SSH    string       `json:"ssh"`
	Model  localAIModel `json:"model"`
	State  string       `json:"state"`
	Label  string       `json:"label"`
	Detail string       `json:"detail"`
}

// localAIStatus — local_ai_status(): ping, затем TCP 22/8080; в открытом
// окне пробуждения без ответа — starting с обратным отсчётом; без ответа —
// offline; SSH не настроен — answer; ошибка SSH — answer + «SSH: note[:80]»;
// модель не настроена/не готова — ssh; готова — model.
func (s *Server) localAIStatus() (localAIStatusResponse, error) {
	now := s.nowSec()
	s.localAIMu.Lock()
	pollingUntil := s.localAIPollingUntil
	s.localAIMu.Unlock()
	sshState := "not_configured"
	if s.sshConfigured() {
		sshState = "configured"
	}
	wolUntil := int64(0)
	if pollingUntil > now {
		wolUntil = int64(pollingUntil)
	}
	result := localAIStatusResponse{
		Host: s.localAI.Host,
		WOL: localAIWOL{
			Configured: localAIMACRe.MatchString(s.localAI.MAC),
			Polling:    pollingUntil > now,
			Until:      wolUntil,
		},
		SSH:   sshState,
		Model: localAIModel{URL: s.localAI.ModelURL, Alias: s.localAI.Alias, Ready: false},
	}
	ping := false
	if code, _, _ := s.run(localAIPingTimeout, "ping", "-c", "1", "-W", "2", s.localAI.Host); code == 0 {
		ping = true
	}
	answered := ping ||
		s.cfg.DialTCP(s.localAI.Host, 22, localAITCPTimeout) ||
		s.cfg.DialTCP(s.localAI.Host, 8080, localAITCPTimeout)
	if pollingUntil > now && !answered {
		// While a wake window is open, report real progress instead of a blind timer.
		result.State = "starting"
		result.Label = localAILabels["starting"]
		result.Detail = fmt.Sprintf("ожидание до %d с", int64(pollingUntil-now))
		return result, nil
	}
	if !answered {
		result.State = "offline"
		result.Label = localAILabels["offline"]
		result.Detail = "ping и порты не отвечают"
		return result, nil
	}
	configured, ok, note := s.sshReady()
	if !configured {
		result.State = "answer"
		result.Label = localAILabels["answer"]
		result.Detail = "SSH не настроен"
		return result, nil
	}
	if ok {
		result.SSH = "ok"
	} else {
		result.SSH = "error"
	}
	if !ok {
		result.State = "answer"
		result.Label = localAILabels["answer"]
		result.Detail = "SSH: " + truncRunes(note, localAIDetailNoteMax)
		return result, nil
	}
	model, err := s.modelReady()
	if err != nil {
		return localAIStatusResponse{}, err
	}
	if model == nil {
		result.State = "ssh"
		result.Label = localAILabels["ssh"]
		result.Detail = "SSH отвечает, модель не настроена"
		return result, nil
	}
	if *model {
		result.Model.Ready = true
		result.State = "model"
		result.Label = localAILabels["model"]
		result.Detail = "SSH и модель отвечают"
		return result, nil
	}
	result.State = "ssh"
	result.Label = localAILabels["ssh"]
	result.Detail = "SSH отвечает, модель не загружена"
	return result, nil
}

// wolPacket — wol_packet(mac): UDP-датаграмма FF*6 + MAC*16 (102 байта) на
// Config.WOLAddr (прод — 255.255.255.255:9) с SO_BROADCAST.
func (s *Server) wolPacket(mac string) error {
	clean := strings.ReplaceAll(mac, ":", "")
	macBytes, err := hex.DecodeString(clean)
	if err != nil {
		return err
	}
	if len(macBytes) != 6 {
		return fmt.Errorf("bridge: неверная длина MAC")
	}
	data := make([]byte, 0, 6+wolRepeatCount*len(macBytes))
	for i := 0; i < 6; i++ {
		data = append(data, 0xff)
	}
	for i := 0; i < wolRepeatCount; i++ {
		data = append(data, macBytes...)
	}
	addr, err := net.ResolveUDPAddr("udp4", s.cfg.WOLAddr)
	if err != nil {
		return err
	}
	conn, err := net.ListenUDP("udp4", nil)
	if err != nil {
		return err
	}
	defer conn.Close()
	raw, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	var sockErr error
	if err := raw.Control(func(fd uintptr) {
		sockErr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_BROADCAST, 1)
	}); err != nil {
		return err
	}
	if sockErr != nil {
		return sockErr
	}
	_, err = conn.WriteToUDP(data, addr)
	return err
}

// wolAcceptedResponse — ответ 202 wol_start: state, until, timeout.
type wolAcceptedResponse struct {
	State   string `json:"state"`
	Until   int64  `json:"until"`
	Timeout int64  `json:"timeout"`
}

// wolConflictResponse — ответ 409 wol_start: error, until.
type wolConflictResponse struct {
	Error string `json:"error"`
	Until int64  `json:"until"`
}

// wolStart — wol_start(): окно пробуждения на LOCAL_AI_WOL_TIMEOUT; повтор в
// окне → 409 {"error": "wake already running", "until": int(polling_until)};
// ошибка отправки → сброс окна и 500 «wol send failed: OSError»; успех —
// audit wol/local-ai sent и 202 {"state": "starting", "until", "timeout"}.
func (s *Server) wolStart() (int, any) {
	now := s.nowSec()
	timeout := float64(s.localAI.Timeout)
	s.localAIMu.Lock()
	if s.localAIPollingUntil > now {
		until := int64(s.localAIPollingUntil)
		s.localAIMu.Unlock()
		return http.StatusConflict, wolConflictResponse{Error: "wake already running", Until: until}
	}
	s.localAIPollingUntil = now + timeout
	s.localAIUntil = now + timeout
	s.localAIMu.Unlock()
	if err := s.wolPacket(s.localAI.MAC); err != nil {
		s.localAIMu.Lock()
		s.localAIPollingUntil = 0
		s.localAIMu.Unlock()
		return http.StatusInternalServerError, errorResponse{Error: "wol send failed: OSError"}
	}
	s.audit(newOrdered().
		set("action", "wol/local-ai").
		set("result", "sent"))
	return http.StatusAccepted, wolAcceptedResponse{
		State:   "starting",
		Until:   int64(now + timeout),
		Timeout: s.localAI.Timeout,
	}
}
