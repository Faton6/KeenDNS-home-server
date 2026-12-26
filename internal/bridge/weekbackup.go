package bridge

// Weekbackup lab-bridge — порт root_file/journal_tail/timer_next/
// weekbackup_state/weekbackup_logs из lab_bridge.py: `sudo -n /usr/bin/cat`
// last-success и /etc/weekbackup/.env, `journalctl -o cat --no-pager`,
// `systemctl show -p NextElapseUSecRealtime --value`; last-success без зоны
// трактуется как naive UTC (Review Focus 4), age_hours — round(..., 1) как
// в Python (half-even по точному значению float); cloud_configured —
// ARCHIVE_PASSWORD + провайдер yandex/google.

import (
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"time"
)

const (
	wbLocal  = "weekbackup-local.service"
	wbCloud  = "weekbackup-cloud.service"
	wbVerify = "weekbackup-verify.service"
	wbLast   = "/mnt/backup-hdd/service-backups/last-success.txt"
	wbEnv    = "/etc/weekbackup/.env"
)

// rootFile — root_file(path): `sudo -n /usr/bin/cat <path>` (timeout 6 с);
// ненулевой код → (\"\", false) (None в Python).
func (s *Server) rootFile(path string) (string, bool) {
	code, out, _ := s.run(6*time.Second, "sudo", "-n", "/usr/bin/cat", path)
	if code != 0 {
		return "", false
	}
	return out, true
}

// journalTail — journal_tail(unit, lines): `journalctl -u <unit> -n <lines>
// -o cat --no-pager` (timeout 8 с), непустые строки после strip, каждая —
// sanitize(line)[:300], хвост из lines строк (rows[-lines:]).
func (s *Server) journalTail(unit string, lines int) []string {
	_, out, _ := s.run(8*time.Second, "journalctl", "-u", unit, "-n", strconv.Itoa(lines), "-o", "cat", "--no-pager")
	rows := make([]string, 0)
	for _, line := range pySplitLines(out) {
		if strings.TrimSpace(line) == "" {
			continue
		}
		rows = append(rows, truncRunes(Sanitize(line), 300))
	}
	if lines > 0 && len(rows) > lines {
		rows = rows[len(rows)-lines:]
	}
	return rows
}

// timerNext — timer_next(unit): `systemctl show -p NextElapseUSecRealtime
// --value <unit>` (timeout 6 с); пусто/пробелы → «—».
func (s *Server) timerNext(unit string) string {
	_, out, _ := s.run(6*time.Second, "systemctl", "show", "-p", "NextElapseUSecRealtime", "--value", unit)
	text := strings.TrimSpace(out)
	if text == "" {
		return "—"
	}
	return text
}

// weekbackupUnits — поле units ответа /weekbackup/status (порядок как в Python).
type weekbackupUnits struct {
	Local      unitState `json:"local"`
	Cloud      unitState `json:"cloud"`
	Verify     unitState `json:"verify"`
	TimerLocal unitState `json:"timer_local"`
	TimerCloud unitState `json:"timer_cloud"`
}

// weekbackupResponse — weekbackup_state(): порядок ключей как в Python dict.
type weekbackupResponse struct {
	Units           weekbackupUnits `json:"units"`
	LastSuccess     string          `json:"last_success"`
	AgeHours        *pyFloat        `json:"age_hours"`
	CloudConfigured bool            `json:"cloud_configured"`
	CloudProvider   string          `json:"cloud_provider"`
	CloudLastLine   string          `json:"cloud_last_line"`
	LocalLastLine   string          `json:"local_last_line"`
	NextLocal       string          `json:"next_local"`
	NextCloud       string          `json:"next_cloud"`
}

// parseISO — datetime.fromisoformat: ISO 8601 с любым одиночным
// нецифровым разделителем даты и времени (T, пробел, t, ...), дробными
// секундами через '.' или ',', смещением Z/±hh/±hhmm/±hh:mm/±hhmmss/
// ±hh:mm:ss, без секунд, только дата. Без зоны результат — в UTC
// (naive → replace(tzinfo=utc)); со зоной — со смещением (сравнение
// instants как в Python).
func parseISO(value string) (time.Time, error) {
	normalized := value
	if len(normalized) > 10 && (normalized[10] < '0' || normalized[10] > '9') {
		normalized = normalized[:10] + "T" + normalized[11:]
	}
	if strings.Contains(normalized, ",") {
		normalized = strings.Replace(normalized, ",", ".", 1)
	}
	layouts := []string{
		"2006-01-02T15:04:05.999999999Z07:00:00",
		"2006-01-02T15:04:05.999999999Z070000",
		"2006-01-02T15:04:05.999999999Z07:00",
		"2006-01-02T15:04:05.999999999Z0700",
		"2006-01-02T15:04:05.999999999Z07",
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04Z07:00",
		"2006-01-02T15:04Z0700",
		"2006-01-02T15:04Z07",
		"2006-01-02T15:04",
		"2006-01-02",
	}
	for _, layout := range layouts {
		if stamp, err := time.Parse(layout, normalized); err == nil {
			return stamp, nil
		}
	}
	return time.Time{}, fmt.Errorf("bridge: weekbackup: не ISO-дата %q", value)
}

// pyRound — round(x, digits) Python: округление половины к чётному по
// точному двоичному значению float (как _Py_dg_dtoa, а не naive x*10).
func pyRound(x float64, digits int) float64 {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return x
	}
	rat := new(big.Rat).SetFloat64(x)
	if rat == nil {
		return x
	}
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(digits)), nil)
	rat.Mul(rat, new(big.Rat).SetInt(scale))
	num := new(big.Int).Set(rat.Num())
	den := rat.Denom()
	q, rem := new(big.Int).QuoRem(num, den, new(big.Int))
	twice := new(big.Int).Abs(rem)
	twice.Lsh(twice, 1)
	cmp := twice.Cmp(den)
	if cmp > 0 || (cmp == 0 && q.Bit(0) == 1) {
		if num.Sign() < 0 {
			q.Sub(q, big.NewInt(1))
		} else {
			q.Add(q, big.NewInt(1))
		}
	}
	out, _ := new(big.Rat).SetFrac(q, scale).Float64()
	return out
}

// parseEnvLines — разбор .env как в weekbackup_state: строки с «=» и не
// начинающиеся с «#»; key.strip(), value.strip().strip("'").strip('"').
func parseEnvLines(text string) map[string]string {
	env := make(map[string]string)
	for _, line := range pySplitLines(text) {
		if !strings.Contains(line, "=") || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, _ := strings.Cut(line, "=")
		value = strings.TrimSpace(value)
		value = strings.Trim(value, "'")
		value = strings.Trim(value, `"`)
		env[strings.TrimSpace(key)] = value
	}
	return env
}

// weekbackupState — weekbackup_state(): статусы юнитов, last_success и
// age_hours (naive → UTC, round(..., 1)), cloud_configured/cloud_provider,
// последние строки логов (cloud 4, local 2; [:200]), ближайшие запуски
// таймеров.
func (s *Server) weekbackupState() (weekbackupResponse, error) {
	local, err := s.show(wbLocal)
	if err != nil {
		return weekbackupResponse{}, err
	}
	cloud, err := s.show(wbCloud)
	if err != nil {
		return weekbackupResponse{}, err
	}
	verify, err := s.show(wbVerify)
	if err != nil {
		return weekbackupResponse{}, err
	}
	timerLocal, err := s.show("weekbackup-local.timer")
	if err != nil {
		return weekbackupResponse{}, err
	}
	timerCloud, err := s.show("weekbackup-cloud.timer")
	if err != nil {
		return weekbackupResponse{}, err
	}
	units := weekbackupUnits{
		Local:      local,
		Cloud:      cloud,
		Verify:     verify,
		TimerLocal: timerLocal,
		TimerCloud: timerCloud,
	}

	last := "—"
	var age *pyFloat
	if text, ok := s.rootFile(wbLast); ok && strings.TrimSpace(text) != "" {
		stripped := strings.TrimSpace(text)
		lines := pySplitLines(stripped)
		last = truncRunes(lines[0], 40)
		if stamp, err := parseISO(last); err == nil {
			hours := s.cfg.Now().UTC().Sub(stamp).Seconds() / 3600
			rounded := pyFloat(pyRound(hours, 1))
			age = &rounded
		}
	}

	envText, _ := s.rootFile(wbEnv)
	env := parseEnvLines(envText)
	provider := env["CLOUD_PROVIDER"]
	configured := env["ARCHIVE_PASSWORD"] != "" &&
		((provider == "yandex" && env["YANDEX_TOKEN"] != "") ||
			(provider == "google" && (env["GOOGLE_REFRESH_TOKEN"] != "" || env["GOOGLE_DRIVE_REFRESH_TOKEN"] != "")))

	cloudLog := s.journalTail(wbCloud, 4)
	localLog := s.journalTail(wbLocal, 2)
	cloudLastLine := ""
	if len(cloudLog) > 0 {
		cloudLastLine = truncRunes(cloudLog[len(cloudLog)-1], 200)
	}
	localLastLine := ""
	if len(localLog) > 0 {
		localLastLine = truncRunes(localLog[len(localLog)-1], 200)
	}
	cloudProvider := provider
	if cloudProvider == "" {
		cloudProvider = "—"
	}
	return weekbackupResponse{
		Units:           units,
		LastSuccess:     last,
		AgeHours:        age,
		CloudConfigured: configured,
		CloudProvider:   cloudProvider,
		CloudLastLine:   cloudLastLine,
		LocalLastLine:   localLastLine,
		NextLocal:       s.timerNext("weekbackup-local.timer"),
		NextCloud:       s.timerNext("weekbackup-cloud.timer"),
	}, nil
}

// weekbackupLogsResponse — ответ /weekbackup/logs: lines, tail.
type weekbackupLogsResponse struct {
	Lines []string `json:"lines"`
	Tail  int64    `json:"tail"`
}

// weekbackupLogs — weekbackup_logs(tail): tail = max(1, min(100, int(tail
// or 40))) (нечисловой → ValueError → 500); по каждому юниту
// journal_tail(unit, tail) с префиксом «weekbackup-local: »/«weekbackup-cloud: »
// и обрезкой 300; в ответе — хвост из tail строк.
func (s *Server) weekbackupLogs(tailParam string) (weekbackupLogsResponse, error) {
	tail := int64(40)
	if tailParam != "" {
		parsed, err := pyIntString(tailParam)
		if err != nil {
			return weekbackupLogsResponse{}, fmt.Errorf("bridge: weekbackup_logs: tail: %w", err)
		}
		tail = parsed
	}
	if tail < 1 {
		tail = 1
	}
	if tail > 100 {
		tail = 100
	}
	rows := make([]string, 0)
	for _, unit := range []string{wbLocal, wbCloud} {
		prefix := strings.Split(unit, ".")[0] + ": "
		for _, line := range s.journalTail(unit, int(tail)) {
			rows = append(rows, truncRunes(prefix+line, 300))
		}
	}
	if int64(len(rows)) > tail {
		rows = rows[len(rows)-int(tail):]
	}
	return weekbackupLogsResponse{Lines: rows, Tail: tail}, nil
}
