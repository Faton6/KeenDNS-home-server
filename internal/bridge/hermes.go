package bridge

// Hermes gateway: /hermes/status, /hermes/profiles, /hermes/logs — порт
// hermes_status/hermes_logs/gateway_state из lab_bridge.py.

import (
	"fmt"
	"strconv"
	"time"
)

const (
	hermesUnit       = "hermes-gateway.service"
	gatewayStatePath = "/home/debian/.hermes/gateway_state.json"
)

// hermesUnitInfo — unit из hermes_status: {**show(unit), "uptime": ...}.
type hermesUnitInfo struct {
	unitState
	Uptime string `json:"uptime"`
}

type hermesStatusResponse struct {
	Unit     hermesUnitInfo `json:"unit"`
	Version  string         `json:"version"`
	Profiles []any          `json:"profiles"`
	Agents   int64          `json:"agents"`
	Gateway  string         `json:"gateway"`
	Updated  string         `json:"updated"`
}

// hermesStatus — hermes_status(): show(hermes-gateway.service),
// gateway_state.json, uptime по pid. version/updated усечены до 40/32
// символов, profiles — только список (иначе []), agents — int(... or 0).
// Не-объект в gateway_state.json — AttributeError в Python → ошибка (500).
func (s *Server) hermesStatus() (hermesStatusResponse, error) {
	unit, err := s.show(hermesUnit)
	if err != nil {
		return hermesStatusResponse{}, err
	}
	stateAny := s.gatewayState()
	state, ok := stateAny.(map[string]any)
	if !ok {
		return hermesStatusResponse{}, fmt.Errorf("bridge: gateway_state не объект (%T)", stateAny)
	}
	profiles := make([]any, 0)
	if list, ok := state["served_profiles"].([]any); ok {
		profiles = list
	}
	agents, err := pyIntOr(state["active_agents"], 0)
	if err != nil {
		return hermesStatusResponse{}, err
	}
	return hermesStatusResponse{
		Unit:     hermesUnitInfo{unitState: unit, Uptime: s.uptimeOf(unit.PID)},
		Version:  truncRunes(pyStrOr(state["code_version"], "—"), 40),
		Profiles: profiles,
		Agents:   agents,
		Gateway:  pyStrOr(state["gateway_state"], "—"),
		Updated:  truncRunes(pyStrOr(state["updated_at"], "—"), 32),
	}, nil
}

type hermesProfilesResponse struct {
	Profiles []any `json:"profiles"`
}

type hermesLogsResponse struct {
	Lines []string `json:"lines"`
	Tail  int64    `json:"tail"`
}

type hermesLogsError struct {
	Lines []string `json:"lines"`
	Error string   `json:"error"`
}

// hermesLogs — hermes_logs(tail): journalctl -u hermes-gateway.service
// -n tail -o cat --no-pager (timeout 10 с), tail = max(1, min(100,
// int(tail or 100))), строки — Sanitize + обрез до 500 символов, берутся
// последние tail. Нечисловой tail → ValueError в Python → ошибка (500).
func (s *Server) hermesLogs(tailParam string) (any, error) {
	tail := int64(100)
	if tailParam != "" {
		parsed, err := pyIntString(tailParam)
		if err != nil {
			return nil, fmt.Errorf("bridge: hermes_logs: tail: %w", err)
		}
		tail = parsed
	}
	if tail < 1 {
		tail = 1
	}
	if tail > 100 {
		tail = 100
	}
	code, out, _ := s.run(10*time.Second, "journalctl", "-u", hermesUnit,
		"-n", strconv.FormatInt(tail, 10), "-o", "cat", "--no-pager")
	if code != 0 {
		return hermesLogsError{Lines: make([]string, 0), Error: "journal unavailable"}, nil
	}
	rawLines := pySplitLines(out)
	lines := make([]string, 0, len(rawLines))
	for _, line := range rawLines {
		lines = append(lines, truncRunes(Sanitize(line), 500))
	}
	if len(lines) > int(tail) {
		lines = lines[len(lines)-int(tail):]
	}
	return hermesLogsResponse{Lines: lines, Tail: tail}, nil
}
