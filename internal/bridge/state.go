package bridge

// Состояние lab-bridge: реестр заданий (start_action/prune_jobs), audit.log,
// updates.json/modules.json и планировщик модулей — порт lab_bridge.py
// (jobs, audit, load_updates/load_modules, module_scheduler).

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Faton6/home-lab/internal/jsonx"
)

// maxJobs — предел prune_jobs(): не больше 150 заданий.
const maxJobs = 150

// job — задание в /jobs/{id}; поля и порядок ключей как в словаре Python:
// id, [kind], action, [target], [run_id], state, started, exit, затем
// finished и [tail]/[output]/[error] (только после завершения; kind/… —
// задания updates/fix из Task 28).
type job struct {
	ID       string   `json:"id"`
	Kind     string   `json:"kind,omitempty"`
	Action   string   `json:"action"`
	Target   string   `json:"target,omitempty"`
	RunID    any      `json:"run_id,omitempty"`
	State    string   `json:"state"`
	Started  pyFloat  `json:"started"`
	Exit     *int     `json:"exit"`
	Finished *pyFloat `json:"finished,omitempty"`
	Tail     *string  `json:"tail,omitempty"`
	Output   *string  `json:"output,omitempty"`
	Error    string   `json:"error,omitempty"`

	// seq — порядок добавления: pruneJobs сортирует по started, а для равных
	// started — по seq (dict в Python сохраняет порядок вставки).
	seq int64
}

// nowSec — time.time(): секунды Unix с долями.
func (s *Server) nowSec() float64 {
	return float64(s.cfg.Now().UnixNano()) / 1e9
}

// newJobID — secrets.token_hex(6): 12 hex-символов.
func newJobID() (string, error) {
	buf := make([]byte, 6)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// startAction — start_action(unit, action): задание state=running, затем в
// горутине `sudo -n /usr/bin/systemctl <action> <unit>` (timeout 120 с):
// state done/failed, exit, finished, error (санитизированный stderr или
// stdout, ≤200 символов) и строка в audit.log.
func (s *Server) startAction(unit, action string) (*job, error) {
	id, err := newJobID()
	if err != nil {
		return nil, err
	}
	j := &job{
		ID:      id,
		Action:  unit + "/" + action,
		State:   "running",
		Started: pyFloat(s.nowSec()),
	}
	s.jobsMu.Lock()
	s.jobsSeq++
	j.seq = s.jobsSeq
	s.jobs[id] = j
	s.jobsMu.Unlock()
	snapshot := *j
	go func() {
		code, out, errOut := s.run(120*time.Second, "sudo", "-n", "/usr/bin/systemctl", action, unit)
		finished := pyFloat(s.nowSec())
		state := "done"
		result := "ok"
		errorText := ""
		if code != 0 {
			state = "failed"
			result = "failed"
			chosen := errOut
			if chosen == "" {
				chosen = out
			}
			errorText = truncRunes(Sanitize(strings.TrimSpace(chosen)), 200)
			if errorText == "" {
				errorText = "systemctl failed"
			}
		}
		exit := code
		s.jobsMu.Lock()
		j.State = state
		j.Exit = &exit
		j.Finished = &finished
		j.Error = errorText
		s.jobsMu.Unlock()
		s.audit(newOrdered().
			set("action", unit+"/"+action).
			set("job", id).
			set("exit", code).
			set("result", result))
	}()
	return &snapshot, nil
}

// jobSnapshot — копия задания для ответа /jobs/{id}.
func (s *Server) jobSnapshot(id string) (job, bool) {
	s.jobsMu.Lock()
	defer s.jobsMu.Unlock()
	j, ok := s.jobs[id]
	if !ok {
		return job{}, false
	}
	return *j, true
}

// pruneJobs — prune_jobs(): при числе заданий больше 150 удаляет самые старые
// завершённые (running не трогает); при равных started — раньше добавленные.
func (s *Server) pruneJobs() {
	s.jobsMu.Lock()
	defer s.jobsMu.Unlock()
	finished := make([]*job, 0, len(s.jobs))
	for _, j := range s.jobs {
		if j.State != "running" {
			finished = append(finished, j)
		}
	}
	sort.SliceStable(finished, func(i, k int) bool {
		if finished[i].Started != finished[k].Started {
			return finished[i].Started < finished[k].Started
		}
		return finished[i].seq < finished[k].seq
	})
	excess := len(s.jobs) - maxJobs
	if excess < 0 {
		excess = 0
	}
	if excess > len(finished) {
		excess = len(finished)
	}
	for _, old := range finished[:excess] {
		delete(s.jobs, old.ID)
	}
}

// audit — запись события в STATE_DIR/audit.log: time добавляется последним
// (ISO 8601 UTC с секундами), ошибки ввода-вывода игнорируются (как
// try/except OSError в audit()).
func (s *Server) audit(entry *ordered) {
	if err := os.MkdirAll(s.stateDir, 0o755); err != nil {
		return
	}
	entry.set("time", s.cfg.Now().UTC().Format("2006-01-02T15:04:05+00:00"))
	line, err := jsonx.Marshal(entry)
	if err != nil {
		return
	}
	line = append(line, '\n')
	fh, err := os.OpenFile(s.auditPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o666)
	if err != nil {
		return
	}
	_, _ = fh.Write(line)
	_ = fh.Close()
}

// ordered — JSON-объект с порядком ключей как в Python dict (audit.log и
// динамические ответы). Повторный set сохраняет исходную позицию ключа.
type ordered struct {
	keys   []string
	values map[string]any
}

func newOrdered() *ordered {
	return &ordered{values: make(map[string]any)}
}

func (o *ordered) set(key string, value any) *ordered {
	if _, exists := o.values[key]; !exists {
		o.keys = append(o.keys, key)
	}
	o.values[key] = value
	return o
}

func (o *ordered) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, key := range o.keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		encodedKey, err := jsonx.Marshal(key)
		if err != nil {
			return nil, err
		}
		encodedValue, err := jsonx.Marshal(o.values[key])
		if err != nil {
			return nil, err
		}
		buf.Write(encodedKey)
		buf.WriteByte(':')
		buf.Write(encodedValue)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// updatesState — содержимое STATE_DIR/updates.json:
// {"last": {цель: {...}}, "fix": {...}|null} (load_updates); запись —
// saveUpdatesLocked (updates.go).
type updatesState struct {
	last map[string]any
	fix  map[string]any
}

// moduleEntry — срок модуля из STATE_DIR/modules.json.
type moduleEntry struct {
	Expires pyFloat `json:"expires"`
	SetAt   pyFloat `json:"set_at"`
}

// moduleTitles — MODULES из lab_bridge.py (имя → заголовок, порядок как в
// Python); нужно load_modules и Task 28 (маршруты /modules/*).
var moduleTitles = []struct {
	Name  string
	Title string
}{
	{"hub", "Контур · Студия и viblearn"},
	{"orbit", "Orbit · Подписки"},
	{"omniroute", "OmniRoute · ИИ-шлюз"},
	{"hermes", "Hermes · Чат и агенты"},
	{"nextcloud", "Nextcloud · Документы"},
	{"docmost", "Docmost · Заметки"},
	{"music", "Музыка · Navidrome"},
}

func isModule(name string) bool {
	for _, item := range moduleTitles {
		if item.Name == name {
			return true
		}
	}
	return false
}

// loadUpdates — load_updates(): читает updates.json через Config.ReadFile;
// отсутствующий/битый файл и значения не-словари игнорируются.
func (s *Server) loadUpdates() {
	raw, err := s.cfg.ReadFile(filepath.Join(s.stateDir, "updates.json"))
	if err != nil || !utf8.Valid(raw) {
		return
	}
	value, err := decodeJSON(raw)
	if err != nil {
		return
	}
	data, ok := value.(map[string]any)
	if !ok {
		return
	}
	s.updatesMu.Lock()
	defer s.updatesMu.Unlock()
	if last, ok := data["last"].(map[string]any); ok {
		s.updates.last = last
	}
	if fix, ok := data["fix"].(map[string]any); ok {
		s.updates.fix = fix
	}
}

// loadModules — load_modules(): читает modules.json; берёт только известные
// модули (MODULES) с числовым expires (bool числом не считается); set_at
// приводится как float(item.get("set_at") or 0) — в Python нечисловой set_at
// роняет main(), здесь это ошибка New.
func (s *Server) loadModules() error {
	raw, err := s.cfg.ReadFile(filepath.Join(s.stateDir, "modules.json"))
	if err != nil || !utf8.Valid(raw) {
		return nil
	}
	value, err := decodeJSON(raw)
	if err != nil {
		return nil
	}
	data, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	items, ok := data["modules"].(map[string]any)
	if !ok {
		return nil
	}
	loaded := make(map[string]moduleEntry)
	for name, item := range items {
		if !isModule(name) {
			continue
		}
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		expires, ok := numericValue(entry["expires"])
		if !ok {
			continue
		}
		setAt, err := pyFloatOr(entry["set_at"], 0)
		if err != nil {
			return fmt.Errorf("lab-bridge: modules.json: set_at модуля %s: %w", name, err)
		}
		loaded[name] = moduleEntry{Expires: pyFloat(expires), SetAt: pyFloat(setAt)}
	}
	s.modulesMu.Lock()
	s.modules = loaded
	s.modulesMu.Unlock()
	return nil
}

// numericValue — число из json.loads (int/float, но не bool — как
// isinstance(x, (int, float)) and not isinstance(x, bool) в Python).
func numericValue(v any) (float64, bool) {
	switch x := v.(type) {
	case json.Number:
		f, err := x.Float64()
		if err != nil {
			return 0, false
		}
		return f, true
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	default:
		return 0, false
	}
}

// pyFloatOr — float(v or def) для значения из json.loads.
func pyFloatOr(v any, def float64) (float64, error) {
	if !jsonTruthy(v) {
		return def, nil
	}
	switch x := v.(type) {
	case bool:
		if x {
			return 1, nil
		}
		return 0, nil
	case json.Number:
		f, err := x.Float64()
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, fmt.Errorf("bridge: float(%s)", x.String())
		}
		return f, nil
	case float64:
		return x, nil
	case int:
		return float64(x), nil
	case int64:
		return float64(x), nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		if err != nil {
			return 0, fmt.Errorf("bridge: float(%q)", x)
		}
		return f, nil
	default:
		return 0, fmt.Errorf("bridge: float(%T)", v)
	}
}

// decodeJSON — json.loads: одно JSON-значение (числа — json.Number, как
// int/float в Python), после значения допустим только пробел.
func decodeJSON(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, err
	}
	if err := dec.Decode(&json.RawMessage{}); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("bridge: лишние данные после JSON-значения")
		}
		return nil, err
	}
	return value, nil
}

// jsonTruthy — истинность значения из json.loads в Python: ложны None,
// False, 0, "", [], {}.
func jsonTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case json.Number:
		f, err := x.Float64()
		if err != nil {
			return true
		}
		return f != 0
	case float64:
		return x != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	default:
		return true
	}
}

// pyStr — str(v) для значения из json.loads (числа — json.Number).
func pyStr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case string:
		return x
	case bool:
		if x {
			return "True"
		}
		return "False"
	case json.Number:
		return x.String()
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	case int64:
		return strconv.FormatInt(x, 10)
	case int:
		return strconv.Itoa(x)
	default:
		if encoded, err := jsonx.Marshal(v); err == nil {
			return string(encoded)
		}
		return fmt.Sprint(v)
	}
}

// pyStrOr — str(v or def): пустые/ложные значения заменяются на def.
func pyStrOr(v any, def string) string {
	if !jsonTruthy(v) {
		return def
	}
	return pyStr(v)
}

const (
	maxInt64PlusOne = 9223372036854775808.0  // 2^63
	minInt64        = -9223372036854775808.0 // -2^63
)

// pyIntValue — int(v) для значения из json.loads: bool → 0/1, float
// усекается к нулю, строка разбирается как int(); ошибка → ValueError/
// TypeError (500).
func pyIntValue(v any) (int64, error) {
	switch x := v.(type) {
	case nil:
		return 0, nil
	case bool:
		if x {
			return 1, nil
		}
		return 0, nil
	case json.Number:
		if i, err := strconv.ParseInt(x.String(), 10, 64); err == nil {
			return i, nil
		}
		f, err := strconv.ParseFloat(x.String(), 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f >= maxInt64PlusOne || f < minInt64 {
			return 0, fmt.Errorf("bridge: int(%s)", x.String())
		}
		return int64(f), nil
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) || x >= maxInt64PlusOne || x < minInt64 {
			return 0, fmt.Errorf("bridge: int(%v)", x)
		}
		return int64(x), nil
	case int:
		return int64(x), nil
	case int64:
		return x, nil
	case string:
		return pyIntString(x)
	default:
		return 0, fmt.Errorf("bridge: int(%T)", v)
	}
}

// pyIntOr — int(v or def) для значения из json.loads.
func pyIntOr(v any, def int64) (int64, error) {
	if !jsonTruthy(v) {
		return def, nil
	}
	return pyIntValue(v)
}

// pyIntString — int(str) Python: пробелы по краям, '_' удаляются.
func pyIntString(s string) (int64, error) {
	clean := strings.ReplaceAll(strings.TrimSpace(s), "_", "")
	if clean == "" {
		return 0, fmt.Errorf("bridge: int(%q)", s)
	}
	return strconv.ParseInt(clean, 10, 64)
}

// truncRunes — s[:n] по символам (Python режет строку по code points).
func truncRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// tailRunes — s[-n:] по символам (отрицательный срез Python: если символов
// меньше n — вся строка).
func tailRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[len(runes)-n:])
}

// combineOutErr — (out or "") + ("\n" + err if err else "").
func combineOutErr(out, errOut string) string {
	if errOut == "" {
		return out
	}
	return out + "\n" + errOut
}

// StartScheduler запускает фоновый планировщик модулей (Python
// module_scheduler): раз в Tick (default 10 с) вызывает schedulerTick
// (modules.go: выключение модулей с истёкшим сроком) и завершается по
// отмене ctx. Как daemon-поток в Python — возвращает управление сразу.
func (s *Server) StartScheduler(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(s.tick)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.schedulerTick(ctx)
			}
		}
	}()
}
