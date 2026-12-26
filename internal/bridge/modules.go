package bridge

// Модули lab-bridge — порт MODULES/ALWAYS_ON/load_modules/modules_status/
// module_switch/module_scheduler из lab_bridge.py: GET /modules/status
// (module-status.sh через sudo -n, сроки из modules.json, duration_text,
// always_on), POST /modules/{name}/{on|off} (валидации 422, module.sh через
// sudo -n timeout 150 с, ожидание фактического состояния до 12 попыток,
// TTL часы/дни → expires, 0/0 — без срока, off снимает срок, атомарная
// запись modules.json) и schedulerTick (истёкшие модули выключаются; при
// сбое шима или still-active expires = now + 60 и повтор позже).

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Faton6/home-lab/internal/jsonx"
)

const (
	moduleStatusScript  = "module-status.sh"
	moduleScript        = "module.sh"
	moduleSwitchTimeout = 150 * time.Second // run([...], timeout=150)
	moduleStatesTimeout = 20 * time.Second  // module_states: timeout=20
	moduleWaitDefault   = time.Second       // time.sleep(1) в wait_module_state
	moduleWaitTries     = 12                // wait_module_state(..., tries=12)
	moduleExpireTries   = 10                // wait_module_state(..., tries=10)
	moduleRetryDelay    = 60.0              // expires = time.time() + 60
	moduleActionMax     = 300               // text[-300:] в error
	moduleDetailMax     = 200               // text[-200:] в audit detail
)

// alwaysOnModules — ALWAYS_ON из lab_bridge.py (выключить нельзя).
var alwaysOnModules = []struct {
	Name  string
	Title string
}{
	{"immich", "Immich · Фото"},
}

func isAlwaysOn(name string) bool {
	for _, item := range alwaysOnModules {
		if item.Name == name {
			return true
		}
	}
	return false
}

// moduleOrderIndex — позиция модуля в MODULES (порядок обхода due-модулей).
func moduleOrderIndex(name string) int {
	for i, item := range moduleTitles {
		if item.Name == name {
			return i
		}
	}
	return len(moduleTitles)
}

// modulesFileShape — содержимое modules.json: {"modules": {...}}.
type modulesFileShape struct {
	Modules map[string]moduleEntry `json:"modules"`
}

// saveModulesLocked — save_modules(): атомарная запись modules.json (tmp в
// том же каталоге + os.Rename); ошибки ввода-вывода игнорируются.
// Вызывается под s.modulesMu.
func (s *Server) saveModulesLocked() {
	if err := os.MkdirAll(s.stateDir, 0o755); err != nil {
		return
	}
	if s.modules == nil {
		s.modules = make(map[string]moduleEntry)
	}
	data, err := jsonx.Marshal(modulesFileShape{Modules: s.modules})
	if err != nil {
		return
	}
	path := filepath.Join(s.stateDir, "modules.json")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o666); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}

// moduleStates — module_states(): `sudo -n module-status.sh` (timeout 20 с);
// ненулевой код, не-JSON или не-объект → (nil, false) (None в Python).
func (s *Server) moduleStates() (map[string]any, bool) {
	code, out, _ := s.run(moduleStatesTimeout, "sudo", "-n", filepath.Join(s.updatesDir, moduleStatusScript))
	if code != 0 {
		return nil, false
	}
	value, err := decodeJSON([]byte(out))
	if err != nil {
		return nil, false
	}
	states, ok := value.(map[string]any)
	if !ok {
		return nil, false
	}
	return states, true
}

// waitModuleState — wait_module_state(name, wanted, tries): до tries проверок
// module_states с паузой ModuleWait (1 с) после каждой неудачной; истинность
// значения как bool(states.get(name)) в Python.
func (s *Server) waitModuleState(name string, wanted bool, tries int) bool {
	for i := 0; i < tries; i++ {
		states, ok := s.moduleStates()
		if ok && jsonTruthy(states[name]) == wanted {
			return true
		}
		time.Sleep(s.moduleWait)
	}
	return false
}

// durationText — duration_text(seconds): «<1м» до минуты; дни (+ часы, без
// минут), часы (+ минуты), минуты.
func durationText(seconds int64) string {
	if seconds < 0 {
		seconds = 0
	}
	if seconds < 60 {
		return "<1м"
	}
	days := seconds / 86400
	rest := seconds % 86400
	hours := rest / 3600
	rest = rest % 3600
	minutes := rest / 60
	if days > 0 {
		if hours > 0 {
			return fmt.Sprintf("%dд %dч", days, hours)
		}
		return fmt.Sprintf("%dд", days)
	}
	if hours > 0 {
		if minutes > 0 {
			return fmt.Sprintf("%dч %dм", hours, minutes)
		}
		return fmt.Sprintf("%dч", hours)
	}
	return fmt.Sprintf("%dм", minutes)
}

// moduleRow — строка modules в /modules/status (порядок ключей как в Python).
type moduleRow struct {
	Name          string   `json:"name"`
	Title         string   `json:"title"`
	Active        bool     `json:"active"`
	Expires       *pyFloat `json:"expires"`
	Until         *string  `json:"until"`
	Remaining     *int64   `json:"remaining"`
	RemainingText string   `json:"remaining_text"`
	Expiring      bool     `json:"expiring"`
	Indefinite    bool     `json:"indefinite"`
}

type alwaysOnRow struct {
	Name  string `json:"name"`
	Title string `json:"title"`
}

type modulesStatusResponse struct {
	OK       bool          `json:"ok"`
	Modules  []moduleRow   `json:"modules"`
	AlwaysOn []alwaysOnRow `json:"always_on"`
}

// modulesStatus — modules_status(): по MODULES (порядок как в Python) —
// active из module-status.sh (сбой → ok=false, active=false), expires/until/
// remaining из modules.json, remaining_text по duration_text, expiring
// (active и срок вышел), indefinite (active без срока); always_on — immich.
func (s *Server) modulesStatus() modulesStatusResponse {
	states, statesOK := s.moduleStates()
	now := s.nowSec()
	s.modulesMu.Lock()
	saved := make(map[string]moduleEntry, len(s.modules))
	for name, entry := range s.modules {
		saved[name] = entry
	}
	s.modulesMu.Unlock()
	rows := make([]moduleRow, 0, len(moduleTitles))
	for _, item := range moduleTitles {
		row := moduleRow{Name: item.Name, Title: item.Title}
		entry, hasExpiry := saved[item.Name]
		if hasExpiry {
			expires := entry.Expires
			until := stampFloat(float64(expires))
			remaining := int64(float64(expires) - now)
			row.Expires = &expires
			row.Until = &until
			row.Remaining = &remaining
		}
		if statesOK {
			row.Active = jsonTruthy(states[item.Name])
		}
		if row.Remaining != nil && *row.Remaining > 0 {
			row.RemainingText = durationText(*row.Remaining)
		}
		row.Expiring = row.Active && hasExpiry && row.Remaining != nil && *row.Remaining <= 0
		row.Indefinite = row.Active && !hasExpiry
		rows = append(rows, row)
	}
	alwaysOn := make([]alwaysOnRow, 0, len(alwaysOnModules))
	for _, item := range alwaysOnModules {
		alwaysOn = append(alwaysOn, alwaysOnRow{Name: item.Name, Title: item.Title})
	}
	return modulesStatusResponse{OK: statesOK, Modules: rows, AlwaysOn: alwaysOn}
}

// moduleSwitchResponse — ответ 200 POST /modules/{name}/{on|off}.
type moduleSwitchResponse struct {
	OK      bool                  `json:"ok"`
	Name    string                `json:"name"`
	State   string                `json:"state"`
	Changed bool                  `json:"changed"`
	Expires any                   `json:"expires"`
	Status  modulesStatusResponse `json:"status"`
}

// moduleSwitch — module_switch(name, action, hours, days): под
// moduleActionMu запускает `sudo -n module.sh <name> <action>` (timeout
// 150 с); сбой → audit failed и 502 {"error": text[-300:]|"module switch
// failed","exit":code}; успех → срок (on+TTL>0 → expires=now+ttl, иначе/off
// → удалить запись), save_modules, ожидание фактического состояния до 12
// попыток, audit module/<name> и 200 с полным modules_status.
func (s *Server) moduleSwitch(name, action string, hours, days int64) (int, any, error) {
	if !isModule(name) {
		return 0, nil, fmt.Errorf("bridge: module_switch: unknown module %q", name)
	}
	if action != "on" && action != "off" {
		return 0, nil, fmt.Errorf("bridge: module_switch: unknown action %q", action)
	}
	s.moduleActionMu.Lock()
	defer s.moduleActionMu.Unlock()
	code, out, errOut := s.run(moduleSwitchTimeout, "sudo", "-n", filepath.Join(s.updatesDir, moduleScript), name, action)
	text := strings.TrimSpace(Sanitize(combineOutErr(out, errOut)))
	if code != 0 {
		s.audit(newOrdered().
			set("action", "module/"+name).
			set("result", "failed").
			set("exit", code).
			set("detail", tailRunes(text, moduleDetailMax)))
		message := tailRunes(text, moduleActionMax)
		if message == "" {
			message = "module switch failed"
		}
		return http.StatusBadGateway, newOrdered().
			set("error", message).
			set("exit", code), nil
	}
	now := s.nowSec()
	s.modulesMu.Lock()
	if action == "off" {
		delete(s.modules, name)
	} else {
		ttl := hours*3600 + days*86400
		if ttl > 0 {
			s.modules[name] = moduleEntry{Expires: pyFloat(now + float64(ttl)), SetAt: pyFloat(now)}
		} else {
			delete(s.modules, name)
		}
	}
	s.saveModulesLocked()
	s.modulesMu.Unlock()
	changed := s.waitModuleState(name, action == "on", moduleWaitTries)
	s.modulesMu.Lock()
	entry, hasEntry := s.modules[name]
	s.modulesMu.Unlock()
	var expires any
	if hasEntry {
		expires = entry.Expires
	}
	s.audit(newOrdered().
		set("action", "module/"+name).
		set("result", action).
		set("hours", hours).
		set("days", days).
		set("exit", code).
		set("state_changed", changed))
	return http.StatusOK, moduleSwitchResponse{
		OK:      true,
		Name:    name,
		State:   action,
		Changed: changed,
		Expires: expires,
		Status:  s.modulesStatus(),
	}, nil
}

// moduleAction — маршрут POST /modules/{name}/{on|off} (Handler._post):
// immich → 422 «module is always on», неизвестный → 422 «unknown module»;
// off не читает тело; on разбирает hours/days как int(v or 0) (ошибка →
// 422 «invalid duration»), границы 0..168 ч, 0..365 дн и сумма ≤ 366 дней
// (иначе 422 «duration out of range»).
func (s *Server) moduleAction(name, action string, payload any) (int, any, error) {
	if isAlwaysOn(name) {
		return http.StatusUnprocessableEntity, errorResponse{Error: "module is always on"}, nil
	}
	if !isModule(name) {
		return http.StatusUnprocessableEntity, errorResponse{Error: "unknown module"}, nil
	}
	if action == "off" {
		return s.moduleSwitch(name, "off", 0, 0)
	}
	fields, ok := payload.(map[string]any)
	if !ok {
		return 0, nil, fmt.Errorf("bridge: /modules/%s/%s: тело не объект (%T)", name, action, payload)
	}
	hours, err := pyIntOr(fields["hours"], 0)
	if err != nil {
		return http.StatusUnprocessableEntity, errorResponse{Error: "invalid duration"}, nil
	}
	days, err := pyIntOr(fields["days"], 0)
	if err != nil {
		return http.StatusUnprocessableEntity, errorResponse{Error: "invalid duration"}, nil
	}
	if hours < 0 || hours > 168 || days < 0 || days > 365 || hours*3600+days*86400 > 366*86400 {
		return http.StatusUnprocessableEntity, errorResponse{Error: "duration out of range"}, nil
	}
	return s.moduleSwitch(name, "on", hours, days)
}

// schedulerTick — один шаг module_scheduler: модули с истёкшим сроком
// (expires <= now) выключаются по одному под moduleActionMu: сбой шима →
// expires = now + 60 и audit failed; иначе ожидание фактического
// выключения до 10 попыток: выключен → удаление из modules.json + audit off,
// остался активным → expires = now + 60 + audit still-active.
func (s *Server) schedulerTick(ctx context.Context) {
	now := s.nowSec()
	s.modulesMu.Lock()
	due := make([]string, 0)
	for name, entry := range s.modules {
		if float64(entry.Expires) <= now {
			due = append(due, name)
		}
	}
	s.modulesMu.Unlock()
	if len(due) == 0 {
		return
	}
	sort.SliceStable(due, func(i, k int) bool {
		return moduleOrderIndex(due[i]) < moduleOrderIndex(due[k])
	})
	for _, name := range due {
		s.expireModule(name)
	}
}

// expireModule — обработка одного истёкшего модуля в schedulerTick.
func (s *Server) expireModule(name string) {
	s.moduleActionMu.Lock()
	defer s.moduleActionMu.Unlock()
	s.modulesMu.Lock()
	entry, ok := s.modules[name]
	if !ok || entry.Expires == 0 || float64(entry.Expires) > s.nowSec() {
		s.modulesMu.Unlock()
		return
	}
	s.modulesMu.Unlock()
	code, _, _ := s.run(moduleSwitchTimeout, "sudo", "-n", filepath.Join(s.updatesDir, moduleScript), name, "off")
	if code != 0 {
		s.modulesMu.Lock()
		if current, present := s.modules[name]; present {
			current.Expires = pyFloat(s.nowSec() + moduleRetryDelay)
			s.modules[name] = current
			s.saveModulesLocked()
		}
		s.modulesMu.Unlock()
		s.audit(newOrdered().
			set("action", "module/"+name).
			set("event", "expire").
			set("result", "failed").
			set("exit", code))
		return
	}
	if s.waitModuleState(name, false, moduleExpireTries) {
		s.modulesMu.Lock()
		delete(s.modules, name)
		s.saveModulesLocked()
		s.modulesMu.Unlock()
		s.audit(newOrdered().
			set("action", "module/"+name).
			set("event", "expire").
			set("result", "off"))
		return
	}
	s.modulesMu.Lock()
	if current, present := s.modules[name]; present {
		current.Expires = pyFloat(s.nowSec() + moduleRetryDelay)
		s.modules[name] = current
		s.saveModulesLocked()
	}
	s.modulesMu.Unlock()
	s.audit(newOrdered().
		set("action", "module/"+name).
		set("event", "expire").
		set("result", "still-active"))
}
