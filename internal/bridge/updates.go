package bridge

// Обновления и ИИ-воркер lab-bridge — порт updates_*/hermes_run_*/fix_* из
// lab_bridge.py: POST /updates/{target} запускает
// `sudo -n <UPDATES_DIR>/update-<target>.sh` (timeout 1800 с) в горутине,
// результат пишется в updates.json (атомарно: updates.json.tmp + rename) и
// audit.log; POST /updates/{target}/fix создаёт ран в Hermes gateway
// (POST /p/<HERMES_FIX_PROFILE>/v1/runs), фоново опрашивает его раз в
// FixPoll (5 с) до FixTimeout (30 мин), сам одобряет запросы подтверждения
// (POST .../approval {"choice":"session","all":true}, не более 20 раз) и
// после completed повторяет update_start. GET /updates/status — targets,
// fix, fix_active, fix_enabled. Исходящий HTTP — через Config.HTTPClient
// (httpx.Client: без прокси из окружения); русские тексты — дословно.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Faton6/home-lab/internal/jsonx"
)

const (
	hermesDefaultURL    = "http://127.0.0.1:8642"
	hermesFixTimeout    = 20 * time.Second // hermes_run_get/approve: timeout=20
	hermesCreateTimeout = 25 * time.Second // fix_start: timeout=25
	updatesDirDefault   = "/opt/lab-bridge/scripts"
	updateRunTimeout    = 1800 * time.Second // run([...], timeout=1800)
	fixDeadlineDefault  = 1800 * time.Second // deadline = time.time() + 1800
	fixPollDefault      = 5 * time.Second    // time.sleep(5) в watch
	fixRetryWindow      = 1800.0             // current.started > now - 1800
	fixMaxApprovals     = 20                 // не более 20 авто-одобрений

	updateTailMax     = 800  // tail = text[-800:]
	updateFileTailMax = 300  // updates["last"][target]["tail"] = tail[-300:]
	fixOutputJobMax   = 1200 // job output = sanitize(output)[-1200:]
	fixOutputFileMax  = 600  // updates["fix"]["output"] = sanitize(output)[-600:]
	fixContextTailMax = 700  // job["tail"][-700:]
)

// fixInstructions — FIX_INSTRUCTIONS из lab_bridge.py (дословно).
const fixInstructions = "Ты авторемонтный воркер AI Home Lab на домашнем сервере Debian (192.168.1.100), пользователь debian. " +
	"Работай самостоятельно, без вопросов пользователю. Используй terminal. Не выводи секреты и не меняй чужие данные. " +
	"Никогда не выполняй docker compose down -v и не удаляй тома Immich."

// updateTargets — UPDATE_TARGETS из lab_bridge.py (порядок как в Python).
var updateTargets = []struct {
	Name  string
	Title string
}{
	{"hub", "Контур · git + образ"},
	{"homarr", "Homarr · образ"},
	{"immich", "Immich · образы"},
	{"homeapp", "homeapp · код + образ"},
}

func isUpdateTarget(name string) bool {
	for _, target := range updateTargets {
		if target.Name == name {
			return true
		}
	}
	return false
}

func updateTargetTitle(name string) string {
	for _, target := range updateTargets {
		if target.Name == name {
			return target.Title
		}
	}
	return ""
}

// stampFloat — stamp(ts): локальное время «%d.%m %H:%M» (datetime.fromtimestamp
// в Python — локальная зона процесса); вне диапазона дат → «—».
func stampFloat(ts float64) string {
	if math.IsNaN(ts) || math.IsInf(ts, 0) {
		return "—"
	}
	sec, frac := math.Modf(ts)
	if sec < -62135596800 || sec > 253402300799 {
		return "—"
	}
	return time.Unix(int64(sec), int64(frac*1e9)).Format("02.01 15:04")
}

// stampValue — stamp(ts) для значения из json.loads: float(ts); нечисловое
// (None, нечисловая строка, объект) → «—» (TypeError/ValueError в Python).
func stampValue(v any) string {
	switch x := v.(type) {
	case nil:
		return "—"
	case bool:
		if x {
			return stampFloat(1)
		}
		return stampFloat(0)
	case json.Number:
		f, err := x.Float64()
		if err != nil {
			return "—"
		}
		return stampFloat(f)
	case float64:
		return stampFloat(x)
	case int:
		return stampFloat(float64(x))
	case int64:
		return stampFloat(float64(x))
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		if err != nil {
			return "—"
		}
		return stampFloat(f)
	default:
		return "—"
	}
}

// objectFields — поля объекта из json.loads или внутреннего *ordered.
func objectFields(v any) map[string]any {
	switch x := v.(type) {
	case map[string]any:
		return x
	case *ordered:
		return x.values
	default:
		return nil
	}
}

// jsonValueEqual — равенство значений из json.loads как == в Python:
// числа сравниваются численно (int/float), строки и bool — по значению.
func jsonValueEqual(a, b any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	if as, ok := a.(string); ok {
		bs, ok := b.(string)
		return ok && as == bs
	}
	if ab, ok := a.(bool); ok {
		bb, ok := b.(bool)
		return ok && ab == bb
	}
	af, aok := numericValue(a)
	bf, bok := numericValue(b)
	if aok && bok {
		return af == bf
	}
	return false
}

// updatesFileShape — содержимое updates.json: {"last": {...}, "fix": ...|null}.
type updatesFileShape struct {
	Last map[string]any `json:"last"`
	Fix  map[string]any `json:"fix"`
}

// saveUpdatesLocked — save_updates(): атомарная запись updates.json (tmp в
// том же каталоге + os.Rename); ошибки ввода-вывода игнорируются (как
// try/except OSError). Вызывается под s.updatesMu.
func (s *Server) saveUpdatesLocked() {
	if err := os.MkdirAll(s.stateDir, 0o755); err != nil {
		return
	}
	if s.updates.last == nil {
		s.updates.last = make(map[string]any)
	}
	data, err := jsonx.Marshal(updatesFileShape{Last: s.updates.last, Fix: s.updates.fix})
	if err != nil {
		return
	}
	path := filepath.Join(s.stateDir, "updates.json")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o666); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}

// updateRunning — update_running(target): копия running-задания обновления
// этой цели или nil.
func (s *Server) updateRunning(target string) *job {
	s.jobsMu.Lock()
	defer s.jobsMu.Unlock()
	for _, j := range s.jobs {
		if j.Kind == "update" && j.Target == target && j.State == "running" {
			snapshot := *j
			return &snapshot
		}
	}
	return nil
}

// updateStart — update_start(target): 409 при идущем обновлении цели; иначе
// задание kind=update (running) и горутина с `sudo -n update-<target>.sh`
// (timeout 1800 с), 202 {"job_id","state","action"}.
func (s *Server) updateStart(target string) (int, any, error) {
	if !isUpdateTarget(target) {
		return 0, nil, fmt.Errorf("bridge: update_start: unknown target %q", target)
	}
	if s.updateRunning(target) != nil {
		return http.StatusConflict, errorResponse{Error: "update already running"}, nil
	}
	s.pruneJobs()
	jobID, err := newJobID()
	if err != nil {
		return 0, nil, err
	}
	script := filepath.Join(s.updatesDir, "update-"+target+".sh")
	j := &job{
		ID:      jobID,
		Kind:    "update",
		Action:  "update/" + target,
		Target:  target,
		State:   "running",
		Started: pyFloat(s.nowSec()),
	}
	s.jobsMu.Lock()
	s.jobsSeq++
	j.seq = s.jobsSeq
	s.jobs[j.ID] = j
	s.jobsMu.Unlock()
	snapshot := *j
	go s.updateWork(j, target, script)
	return http.StatusAccepted, actionResponse{JobID: jobID, State: snapshot.State, Action: snapshot.Action}, nil
}

// updateWork — фон update_start: запуск шима, state done/failed, tail
// (sanitize, последние 800 символов), запись updates["last"][target] (tail
// последние 300 символов), save_updates и audit update/<target>.
func (s *Server) updateWork(j *job, target, script string) {
	code, out, errOut := s.run(updateRunTimeout, "sudo", "-n", script)
	text := strings.TrimSpace(Sanitize(combineOutErr(out, errOut)))
	tail := tailRunes(text, updateTailMax)
	finished := pyFloat(s.nowSec())
	state := "done"
	if code != 0 {
		state = "failed"
	}
	exit := code
	s.jobsMu.Lock()
	j.State = state
	j.Exit = &exit
	j.Finished = &finished
	j.Tail = &tail
	s.jobsMu.Unlock()
	s.updatesMu.Lock()
	s.updates.last[target] = newOrdered().
		set("state", state).
		set("exit", code).
		set("time", finished).
		set("text", stampFloat(float64(finished))).
		set("job", j.ID).
		set("tail", tailRunes(tail, updateFileTailMax))
	s.saveUpdatesLocked()
	s.updatesMu.Unlock()
	s.audit(newOrdered().
		set("action", "update/"+target).
		set("job", j.ID).
		set("exit", code).
		set("result", state))
}

// hermesRunURL — HERMES_URL + /p/<HERMES_FIX_PROFILE>/v1/runs[/{run_id}].
func (s *Server) hermesRunURL(runID string) string {
	url := s.hermesURL + "/p/" + s.hermesFixProfile + "/v1/runs"
	if runID != "" {
		url += "/" + runID
	}
	return url
}

// hermesRunGet — hermes_run_get(run_id): GET статуса рана (timeout 20 с,
// без прокси из окружения). Сеть, не-2xx (HTTPError → URLError), обрыв,
// не-UTF-8 или битый JSON → (0, {"error": "hermes gateway unreachable"}).
func (s *Server) hermesRunGet(runID string) (int, any) {
	if s.hermesFixKey == "" {
		return 0, errorResponse{Error: "hermes key is not configured"}
	}
	req, err := http.NewRequest(http.MethodGet, s.hermesRunURL(runID), nil)
	if err != nil {
		return 0, errorResponse{Error: "hermes gateway unreachable"}
	}
	req.Header.Set("Authorization", "Bearer "+s.hermesFixKey)
	resp, err := s.httpClient(hermesFixTimeout, true).Do(req)
	if err != nil {
		return 0, errorResponse{Error: "hermes gateway unreachable"}
	}
	raw, readErr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, errorResponse{Error: "hermes gateway unreachable"}
	}
	if readErr != nil || !utf8.Valid(raw) {
		return 0, errorResponse{Error: "hermes gateway unreachable"}
	}
	if len(raw) == 0 {
		return resp.StatusCode, map[string]any{}
	}
	value, err := decodeJSON(raw)
	if err != nil {
		return 0, errorResponse{Error: "hermes gateway unreachable"}
	}
	return resp.StatusCode, value
}

// hermesApprovalPayload — тело POST .../approval: {"choice": ..., "all": true}.
type hermesApprovalPayload struct {
	Choice string `json:"choice"`
	All    bool   `json:"all"`
}

// hermesRunApprove — hermes_run_approve(run_id, choice="session"): POST
// .../approval (timeout 20 с). Не-2xx → (код, {"error": "HTTP <код>"});
// сеть/битый JSON → (0, {"error": "hermes unreachable"}).
func (s *Server) hermesRunApprove(runID string) (int, any) {
	if s.hermesFixKey == "" {
		return 0, errorResponse{Error: "hermes key is not configured"}
	}
	body, err := jsonx.Marshal(hermesApprovalPayload{Choice: "session", All: true})
	if err != nil {
		return 0, errorResponse{Error: "hermes unreachable"}
	}
	req, err := http.NewRequest(http.MethodPost, s.hermesRunURL(runID)+"/approval", bytes.NewReader(body))
	if err != nil {
		return 0, errorResponse{Error: "hermes unreachable"}
	}
	req.Header.Set("Authorization", "Bearer "+s.hermesFixKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.httpClient(hermesFixTimeout, true).Do(req)
	if err != nil {
		return 0, errorResponse{Error: "hermes unreachable"}
	}
	raw, readErr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, errorResponse{Error: fmt.Sprintf("HTTP %d", resp.StatusCode)}
	}
	if readErr != nil || !utf8.Valid(raw) {
		return 0, errorResponse{Error: "hermes unreachable"}
	}
	if len(raw) == 0 {
		return resp.StatusCode, map[string]any{}
	}
	value, err := decodeJSON(raw)
	if err != nil {
		return 0, errorResponse{Error: "hermes unreachable"}
	}
	return resp.StatusCode, value
}

// fixContext — fix_context(target): строка контекста для ИИ-воркера —
// идущее обновление, последний завершённый запуск задания (state/exit/
// время + хвост 700) или запись updates["last"] (state/exit/text); без
// данных — «Запусков обновления ещё не было.».
func (s *Server) fixContext(target string) string {
	running := s.updateRunning(target)
	s.jobsMu.Lock()
	done := make([]job, 0)
	for _, j := range s.jobs {
		if j.Kind == "update" && j.Target == target && j.State != "running" {
			done = append(done, *j)
		}
	}
	s.jobsMu.Unlock()
	sort.SliceStable(done, func(i, k int) bool {
		fi, fk := 0.0, 0.0
		if done[i].Finished != nil {
			fi = float64(*done[i].Finished)
		}
		if done[k].Finished != nil {
			fk = float64(*done[k].Finished)
		}
		if fi != fk {
			return fi < fk
		}
		return done[i].seq < done[k].seq
	})
	lines := make([]string, 0)
	if running != nil {
		lines = append(lines, "Обновление ещё выполняется (job "+running.ID+") — учти это.")
	}
	if len(done) > 0 {
		last := done[len(done)-1]
		lines = append(lines, "Последний запуск: state="+last.State+
			" exit="+pyStr(intPtrValue(last.Exit))+
			" время="+stampFloatPtr(last.Finished))
		if last.Tail != nil && *last.Tail != "" {
			lines = append(lines, "Хвост вывода:\n"+tailRunes(*last.Tail, fixContextTailMax))
		}
	} else {
		s.updatesMu.Lock()
		fields := objectFields(s.updates.last[target])
		var state, exit, text any
		hasLast := len(fields) > 0
		if hasLast {
			state, exit, text = fields["state"], fields["exit"], fields["text"]
		}
		s.updatesMu.Unlock()
		if hasLast {
			lines = append(lines, "Последний запуск: state="+pyStr(state)+
				" exit="+pyStr(exit)+
				" время="+pyStr(text))
		}
	}
	if len(lines) == 0 {
		return "Запусков обновления ещё не было."
	}
	return strings.Join(lines, "\n")
}

func intPtrValue(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

func stampFloatPtr(p *pyFloat) string {
	if p == nil {
		return stampValue(nil)
	}
	return stampFloat(float64(*p))
}

// fixPrompt — текст задания ИИ-воркеру (f-string из lab_bridge.py, дословно;
// путь скрипта в подсказке фиксированный — /opt/lab-bridge/scripts).
func fixPrompt(target, context string) string {
	return "Обновление сервиса «" + updateTargetTitle(target) + "» (" + target + ") на домашнем сервере завершилось ошибкой или сломалось.\n" +
		"Контекст:\n" + context + "\n\n" +
		"Диагностируй причину и исправь, чтобы обновление прошло успешно.\n" +
		"Подсказки: скрипт обновления — /opt/lab-bridge/scripts/update-" + target + ".sh " +
		"(перезапуск: sudo -n /opt/lab-bridge/scripts/update-" + target + ".sh). " +
		"Контур — /media/debian/service_disk/home_service (docker compose -f docker-compose.yml -f compose.studio.yml, сервис studio); " +
		"homeapp и Homarr — /media/debian/service_disk/homeapp (сервисы api/chat/orbit-ui/homarr, образ homeapp/api:1). " +
		"Сначала посмотри логи (docker logs, journalctl, git status), устрани причину, повтори обновление и убедись, что сервис отвечает. " +
		"В конце верни краткий отчёт: причина, что сделано, результат."
}

type hermesRunCreatePayload struct {
	Input        string `json:"input"`
	Instructions string `json:"instructions"`
}

// fixStart — fix_start(target): 409 при идущем fix (started > now - 1800);
// 503 без HERMES_FIX_KEY; POST /p/<profile>/v1/runs (timeout 25 с) →
// run_id; задание kind=fix и запись updates["fix"] (running) + audit
// fix/<target> started; 202 {"job_id","run_id","state","action"}; фоновый
// watcher — fixWatch. Ошибки Hermes: не-2xx → 502 «hermes rejected run:
// HTTP N», сеть/битый JSON → 502 «hermes gateway unreachable», без run_id →
// 502 «hermes did not return run_id».
func (s *Server) fixStart(target string) (int, any, error) {
	if !isUpdateTarget(target) {
		return 0, nil, fmt.Errorf("bridge: fix_start: unknown target %q", target)
	}
	now := s.nowSec()
	s.updatesMu.Lock()
	current := s.updates.fix
	if current != nil && current["state"] == "running" {
		started, err := pyFloatOr(current["started"], 0)
		if err != nil {
			s.updatesMu.Unlock()
			return 0, nil, fmt.Errorf("bridge: fix_start: started: %w", err)
		}
		if started > now-fixRetryWindow {
			runID := current["run_id"]
			s.updatesMu.Unlock()
			return http.StatusConflict, newOrdered().
				set("error", "fix worker already running").
				set("run_id", runID), nil
		}
	}
	s.updatesMu.Unlock()
	if s.hermesFixKey == "" {
		return http.StatusServiceUnavailable, errorResponse{Error: "hermes fix worker is not configured"}, nil
	}
	prompt := fixPrompt(target, s.fixContext(target))
	payload, err := jsonx.Marshal(hermesRunCreatePayload{Input: prompt, Instructions: fixInstructions})
	if err != nil {
		return http.StatusBadGateway, errorResponse{Error: "hermes gateway unreachable"}, nil
	}
	req, err := http.NewRequest(http.MethodPost, s.hermesRunURL(""), bytes.NewReader(payload))
	if err != nil {
		return http.StatusBadGateway, errorResponse{Error: "hermes gateway unreachable"}, nil
	}
	req.Header.Set("Authorization", "Bearer "+s.hermesFixKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.httpClient(hermesCreateTimeout, true).Do(req)
	if err != nil {
		return http.StatusBadGateway, errorResponse{Error: "hermes gateway unreachable"}, nil
	}
	raw, readErr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return http.StatusBadGateway, errorResponse{Error: fmt.Sprintf("hermes rejected run: HTTP %d", resp.StatusCode)}, nil
	}
	if readErr != nil || !utf8.Valid(raw) {
		return http.StatusBadGateway, errorResponse{Error: "hermes gateway unreachable"}, nil
	}
	var createdAny any = map[string]any{}
	if len(raw) > 0 {
		value, err := decodeJSON(raw)
		if err != nil {
			return http.StatusBadGateway, errorResponse{Error: "hermes gateway unreachable"}, nil
		}
		createdAny = value
	}
	created, ok := createdAny.(map[string]any)
	if !ok {
		return 0, nil, fmt.Errorf("bridge: fix_start: ответ Hermes не объект (%T)", createdAny)
	}
	runID := created["run_id"]
	if !jsonTruthy(runID) {
		return http.StatusBadGateway, errorResponse{Error: "hermes did not return run_id"}, nil
	}
	s.pruneJobs()
	jobID, err := newJobID()
	if err != nil {
		return 0, nil, err
	}
	started := s.nowSec()
	j := &job{
		ID:      jobID,
		Kind:    "fix",
		Action:  "fix/" + target,
		Target:  target,
		RunID:   runID,
		State:   "running",
		Started: pyFloat(started),
	}
	s.jobsMu.Lock()
	s.jobsSeq++
	j.seq = s.jobsSeq
	s.jobs[j.ID] = j
	s.jobsMu.Unlock()
	s.updatesMu.Lock()
	s.updates.fix = map[string]any{
		"target":  target,
		"run_id":  runID,
		"state":   "running",
		"started": pyFloat(started),
		"job":     jobID,
	}
	s.saveUpdatesLocked()
	s.updatesMu.Unlock()
	s.audit(newOrdered().
		set("action", "fix/"+target).
		set("job", jobID).
		set("run_id", runID).
		set("result", "started"))
	go s.fixWatch(j, target, runID, jobID)
	return http.StatusAccepted, newOrdered().
		set("job_id", jobID).
		set("run_id", runID).
		set("state", "running").
		set("action", "fix/"+target), nil
}

func isFixTerminalStatus(status string) bool {
	switch status {
	case "completed", "failed", "cancelled", "error", "stopped":
		return true
	}
	return false
}

// fixWatch — фоновое наблюдение за раном ИИ-воркера: опрос раз в FixPoll
// до FixTimeout; waiting_for_approval → одобрение на сессию (не более 20
// раз) с audit-строкой; терминальный статус → done/failed и output
// (sanitize, job 1200 / updates.fix 600); по дедлайну output="timeout";
// audit fix/<target> с итогом; после done — повтор update_start, если
// обновление цели сейчас не идёт.
func (s *Server) fixWatch(j *job, target string, runID any, jobID string) {
	runIDStr := pyStr(runID)
	final := "failed"
	output := ""
	deadline := s.nowSec() + s.fixTimeout.Seconds()
	approvals := 0
	terminated := false
	for s.nowSec() < deadline {
		time.Sleep(s.fixPoll)
		code, data := s.hermesRunGet(runIDStr)
		dataMap, _ := data.(map[string]any)
		status := pyStrOr(dataMap["status"], "")
		if code == http.StatusOK && status == "waiting_for_approval" {
			approvals++
			if approvals <= fixMaxApprovals {
				acode, _ := s.hermesRunApprove(runIDStr)
				s.audit(newOrdered().
					set("action", "fix/"+target).
					set("job", jobID).
					set("run_id", runID).
					set("event", "approval").
					set("choice", "session").
					set("result", acode))
				continue
			}
		}
		if code == http.StatusOK && isFixTerminalStatus(status) {
			output = pyStrOr(dataMap["output"], "")
			if status == "completed" {
				final = "done"
			}
			terminated = true
			break
		}
	}
	if !terminated {
		output = "timeout"
	}
	finished := pyFloat(s.nowSec())
	exit := 1
	if final == "done" {
		exit = 0
	}
	jobOutput := tailRunes(Sanitize(output), fixOutputJobMax)
	s.jobsMu.Lock()
	j.State = final
	j.Exit = &exit
	j.Finished = &finished
	j.Output = &jobOutput
	s.jobsMu.Unlock()
	s.updatesMu.Lock()
	if current := s.updates.fix; current != nil && jsonValueEqual(current["run_id"], runID) {
		current["state"] = final
		current["finished"] = finished
		current["output"] = tailRunes(Sanitize(output), fixOutputFileMax)
		s.updates.fix = current
		s.saveUpdatesLocked()
	}
	s.updatesMu.Unlock()
	s.audit(newOrdered().
		set("action", "fix/"+target).
		set("job", jobID).
		set("run_id", runID).
		set("result", final))
	if final == "done" && s.updateRunning(target) == nil {
		_, _, _ = s.updateStart(target)
	}
}

// updateTargetStatus — строка targets в /updates/status.
type updateTargetStatus struct {
	Name    string  `json:"name"`
	Title   string  `json:"title"`
	Running bool    `json:"running"`
	Job     *string `json:"job"`
	Last    any     `json:"last"`
}

type updatesStatusResponse struct {
	Targets    []updateTargetStatus `json:"targets"`
	Fix        any                  `json:"fix"`
	FixActive  bool                 `json:"fix_active"`
	FixEnabled bool                 `json:"fix_enabled"`
}

// updatesStatus — updates_status(): targets по UPDATE_TARGETS (running/job
// из идущих update-заданий, last из updates["last"]), fix (копия
// updates["fix"] или null), fix_active (идёт fix-задание), fix_enabled
// (HERMES_FIX_KEY задан).
func (s *Server) updatesStatus() updatesStatusResponse {
	s.jobsMu.Lock()
	active := make(map[string]string)
	fixActive := false
	for _, j := range s.jobs {
		if j.Kind == "update" && j.State == "running" {
			active[j.Target] = j.ID
		}
		if j.Kind == "fix" && j.State == "running" {
			fixActive = true
		}
	}
	s.jobsMu.Unlock()
	s.updatesMu.Lock()
	last := make(map[string]any, len(s.updates.last))
	for name, entry := range s.updates.last {
		last[name] = entry
	}
	var fix any
	if s.updates.fix != nil {
		fixCopy := make(map[string]any, len(s.updates.fix))
		for key, value := range s.updates.fix {
			fixCopy[key] = value
		}
		fix = fixCopy
	}
	s.updatesMu.Unlock()
	targets := make([]updateTargetStatus, 0, len(updateTargets))
	for _, target := range updateTargets {
		row := updateTargetStatus{Name: target.Name, Title: target.Title, Last: last[target.Name]}
		if id, ok := active[target.Name]; ok {
			row.Running = true
			idCopy := id
			row.Job = &idCopy
		}
		targets = append(targets, row)
	}
	return updatesStatusResponse{
		Targets:    targets,
		Fix:        fix,
		FixActive:  fixActive,
		FixEnabled: s.hermesFixKey != "",
	}
}
