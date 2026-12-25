package bridge

// Хост-команды lab-bridge: run/show/uptime_of/debian_file/gateway_state —
// порт lab_bridge.py; все внешние команды идут через runx.Runner (Config.Run).

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// run — subprocess.run(args, capture_output=True, text=True, timeout=timeout)
// через runx.Runner: код возврата, stdout, stderr.
func (s *Server) run(timeout time.Duration, name string, args ...string) (int, string, string) {
	return s.cfg.Run.Run(context.Background(), timeout, name, args...)
}

// unitState — результат show(unit): поля systemctl show и их дефолты.
type unitState struct {
	Active   string `json:"active"`
	Sub      string `json:"sub"`
	PID      int64  `json:"pid"`
	Restarts int64  `json:"restarts"`
	Enabled  string `json:"enabled"`
	Result   string `json:"result"`
	Exit     int64  `json:"exit"`
}

// show — systemctl show по фиксированному списку свойств. Ненулевой код
// systemctl игнорируется (дефолты unknown/0/""), нечисловой счётчик —
// ValueError → ошибка (500, как в Python).
func (s *Server) show(unit string) (unitState, error) {
	_, out, _ := s.run(10*time.Second, "systemctl", "show", "-p",
		"ActiveState,SubState,MainPID,NRestarts,UnitFileState,ActiveEnterTimestamp,Result,ExecMainStatus",
		unit)
	data := make(map[string]string)
	for _, line := range pySplitLines(out) {
		if key, value, ok := strings.Cut(line, "="); ok {
			data[key] = value
		}
	}
	state := unitState{
		Active:  dataOr(data, "ActiveState", "unknown"),
		Sub:     dataOr(data, "SubState", "unknown"),
		Enabled: dataOr(data, "UnitFileState", "unknown"),
		Result:  dataOr(data, "Result", ""),
	}
	var err error
	if state.PID, err = intOrZero(data["MainPID"]); err != nil {
		return unitState{}, fmt.Errorf("bridge: show %s: MainPID: %w", unit, err)
	}
	if state.Restarts, err = intOrZero(data["NRestarts"]); err != nil {
		return unitState{}, fmt.Errorf("bridge: show %s: NRestarts: %w", unit, err)
	}
	if state.Exit, err = intOrZero(data["ExecMainStatus"]); err != nil {
		return unitState{}, fmt.Errorf("bridge: show %s: ExecMainStatus: %w", unit, err)
	}
	return state, nil
}

// dataOr — data.get(key, def): значение из вывода systemctl show или дефолт,
// если ключа нет (пустое значение остаётся пустым, как в Python).
func dataOr(data map[string]string, key, def string) string {
	if value, ok := data[key]; ok {
		return value
	}
	return def
}

// intOrZero — int(data.get(key) or 0): пустое/отсутствующее → 0.
func intOrZero(value string) (int64, error) {
	if value == "" {
		return 0, nil
	}
	return pyIntString(value)
}

// uptimeOf — аптайм процесса в формате «Nч Mм»; без pid или при
// нечисловом выводе ps — «—» (как uptime_of в lab_bridge.py).
func (s *Server) uptimeOf(pid int64) string {
	if pid == 0 {
		return "—"
	}
	_, out, _ := s.run(10*time.Second, "ps", "-o", "etimes=", "-p", strconv.FormatInt(pid, 10))
	seconds, err := pyIntString(strings.TrimSpace(out))
	if err != nil {
		return "—"
	}
	return fmt.Sprintf("%dч %dм", floorDiv(seconds, 3600), floorMod(seconds, 3600)/60)
}

// floorDiv/floorMod — // и % Python (округление вниз для отрицательных).
func floorDiv(a, b int64) int64 {
	q := a / b
	if a%b != 0 && (a < 0) != (b < 0) {
		q--
	}
	return q
}

func floorMod(a, b int64) int64 {
	r := a % b
	if r != 0 && (r < 0) != (b < 0) {
		r += b
	}
	return r
}

// debianFile — файл, прочитанный от debian через
// `sudo -n -u debian /usr/bin/cat <path>` (timeout 5 с); код != 0 → ok=false
// (None в Python).
func (s *Server) debianFile(path string) (string, bool) {
	code, out, _ := s.run(5*time.Second, "sudo", "-n", "-u", "debian", "/usr/bin/cat", path)
	if code != 0 {
		return "", false
	}
	return out, true
}

// gatewayState — JSON из gateway_state.json (через debianFile); пусто,
// ошибка чтения или разбора → пустой объект {} (как gateway_state()).
func (s *Server) gatewayState() any {
	out, ok := s.debianFile(gatewayStatePath)
	if !ok || out == "" {
		return map[string]any{}
	}
	value, err := decodeJSON([]byte(out))
	if err != nil {
		return map[string]any{}
	}
	return value
}

// pySplitLines — str.splitlines(): строки по \n / \r\n / \r без пустого
// элемента в конце.
func pySplitLines(s string) []string {
	lines := make([]string, 0)
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\n', '\r':
			lines = append(lines, s[start:i])
			if s[i] == '\r' && i+1 < len(s) && s[i+1] == '\n' {
				i++
			}
			start = i + 1
		}
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}
