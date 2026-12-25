package hub

// Клиент Hermes gateway — порт hub/sources.py::gateway/json_call/bearer и
// check_gateway из hub/connections.py. HERMES_SOCKET авторитетен: при заданном
// сокете запросы идут только через unix-сокет (Host 127.0.0.1:8642), без
// отката на HERMES_URL.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Faton6/home-lab/internal/httpx"
)

// errHermes — недопустимый вызов gateway (ValueError("Hermes") в Python):
// путь вне /v1/models и /v1/chat/completions, нет HERMES_KEY или адреса.
var errHermes = errors.New("Hermes")

// errGatewayInvalidJSON — тело ответа gateway не является JSON (ValueError).
var errGatewayInvalidJSON = errors.New("gateway: ответ не JSON")

// gatewayStatusError — ответ gateway со статусом ошибки: в URL-режиме
// raise_for_status() (≥ 400), у сокета — != 200. Текст "HTTP NNN" как в Python.
type gatewayStatusError struct{ code int }

func (e *gatewayStatusError) Error() string { return "HTTP " + strconv.Itoa(e.code) }

// gatewayConfigured — задан ли адрес Hermes gateway (сокет или URL).
func (a *App) gatewayConfigured() bool {
	a.conns.mu.RLock()
	defer a.conns.mu.RUnlock()
	return a.gatewayConfiguredLocked()
}

// gatewayConfiguredLocked — то же под уже взятой блокировкой a.conns.mu.
func (a *App) gatewayConfiguredLocked() bool {
	return a.envLocked("HERMES_SOCKET") != "" || a.envLocked("HERMES_URL") != ""
}

// gateway вызывает Hermes gateway. payload == nil — GET, иначе POST с телом
// payload (JSON). Возвращает тело ответа (валидный JSON) как есть. Только
// /v1/models и /v1/chat/completions; при HERMES_SOCKET — unix-сокет с
// Host 127.0.0.1:8642, иначе HERMES_URL. Таймаут — как timeout (5 с у моделей,
// 300 с у чата), редиректы не выполняются.
func (a *App) gateway(ctx context.Context, path string, payload []byte, timeout time.Duration) ([]byte, error) {
	key := a.env("HERMES_KEY")
	if (path != "/v1/models" && path != "/v1/chat/completions") || key == "" {
		return nil, errHermes
	}
	method := http.MethodGet
	var body io.Reader
	if payload != nil {
		method = http.MethodPost
		body = bytes.NewReader(payload)
	}
	address := a.env("HERMES_SOCKET")
	if address == "" {
		base := a.env("HERMES_URL")
		if base == "" {
			return nil, errHermes
		}
		req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(base, "/")+path, body)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+key)
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := a.client(timeout, false).Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode >= http.StatusBadRequest {
			return nil, &gatewayStatusError{resp.StatusCode}
		}
		if !json.Valid(data) {
			return nil, errGatewayInvalidJSON
		}
		return data, nil
	}
	client := httpx.UnixClient(address, timeout)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, err := http.NewRequestWithContext(ctx, method, "http://127.0.0.1:8642"+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	req.Close = true
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &gatewayStatusError{resp.StatusCode}
	}
	if !json.Valid(data) {
		return nil, errGatewayInvalidJSON
	}
	return data, nil
}

// checkGateway — статус Hermes gateway для диагностики (check_gateway()).
func (a *App) checkGateway(ctx context.Context) string {
	if !a.gatewayConfigured() {
		return "Не задан адрес Gateway"
	}
	if a.env("HERMES_KEY") == "" {
		return "Нет ключа"
	}
	body, err := a.gateway(ctx, "/v1/models", nil, 5*time.Second)
	if err != nil {
		var statusErr *gatewayStatusError
		switch {
		case errors.As(err, &statusErr):
			return statusErr.Error()
		case errors.Is(err, errGatewayInvalidJSON), errors.Is(err, errHermes):
			return "Неожиданный ответ"
		default:
			return "Нет связи с Gateway"
		}
	}
	value, err := decodeJSON(body)
	if err != nil {
		return "Неожиданный ответ"
	}
	object, ok := value.(map[string]any)
	if !ok {
		return "Нет связи с Gateway"
	}
	if jsonTruthy(object["data"]) {
		return "Доступно"
	}
	return "Нет доступных моделей"
}
