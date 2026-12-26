package hub

// Публикации в соцсети и уведомления — порт hub/publish.py: Telegram
// (sendMessage через publication_bot, notify через alerts), X, LinkedIn,
// Instagram (контейнерный цикл с опросом статуса). Базовые адреса внешних
// сервисов переопределяются через Config.BaseURLs (прод — адреса из Python);
// запросы идут через a.client без редиректов и без прокси. Ошибки несут
// Python-имена типов (ValueError/KeyError/HTTPError/JSONDecodeError/…).

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Faton6/home-lab/internal/jsonx"
)

type httpResult struct {
	status int
	header http.Header
	body   []byte
}

// isTimeoutError — таймаут запроса или контекста.
func isTimeoutError(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// transportPyErr — сетевая ошибка запроса с Python-именем типа.
func transportPyErr(err error) error {
	if isTimeoutError(err) {
		return &pyErr{name: "ReadTimeout", msg: err.Error(), cause: err}
	}
	return &pyErr{name: "ConnectionError", msg: err.Error(), cause: err}
}

// doRequest выполняет HTTP-запрос как json_call в Python: без редиректов
// (allow_redirects=False), без прокси (httpx), таймаут по умолчанию 45 с.
// Статус не проверяется — это делают вызывающие (raise_for_status).
func (a *App) doRequest(ctx context.Context, method, rawurl string, headers map[string]string, query url.Values, body []byte, contentType string, timeout time.Duration) (*httpResult, error) {
	if timeout <= 0 {
		timeout = 45 * time.Second
	}
	if len(query) > 0 {
		encoded := query.Encode()
		if strings.Contains(rawurl, "?") {
			rawurl += "&" + encoded
		} else {
			rawurl += "?" + encoded
		}
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawurl, reader)
	if err != nil {
		return nil, &pyErr{name: "InvalidURL", msg: err.Error(), cause: err}
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := a.client(timeout, false).Do(req)
	if err != nil {
		return nil, transportPyErr(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, transportPyErr(err)
	}
	return &httpResult{status: resp.StatusCode, header: resp.Header, body: data}, nil
}

type formField struct {
	key   string
	value string
}

// encodeForm — urllib.parse.urlencode: пробел как '+', порядок пар сохраняется.
func encodeForm(fields []formField) string {
	parts := make([]string, len(fields))
	for i, field := range fields {
		parts[i] = url.QueryEscape(field.key) + "=" + url.QueryEscape(field.value)
	}
	return strings.Join(parts, "&")
}

type jsonCallOptions struct {
	headers  map[string]string
	jsonBody any
	form     []formField
	query    url.Values
	timeout  time.Duration
}

// jsonCall — json_call из hub/sources.py: запрос, raise_for_status (>=400 →
// HTTPError со статусом), разбор JSON (ошибка → JSONDecodeError).
func (a *App) jsonCall(ctx context.Context, method, rawurl string, opts jsonCallOptions) (any, error) {
	var body []byte
	contentType := ""
	if opts.jsonBody != nil {
		raw, err := jsonx.Marshal(opts.jsonBody)
		if err != nil {
			return nil, err
		}
		body = raw
		contentType = "application/json"
	} else if opts.form != nil {
		body = []byte(encodeForm(opts.form))
		contentType = "application/x-www-form-urlencoded"
	}
	res, err := a.doRequest(ctx, method, rawurl, opts.headers, opts.query, body, contentType, opts.timeout)
	if err != nil {
		return nil, err
	}
	if res.status >= 400 {
		return nil, &pyErr{name: "HTTPError", msg: "HTTP " + strconv.Itoa(res.status), status: res.status}
	}
	return decodeJSONPy(res.body)
}

// publicationBot — publication_bot(): TG_PUBLISH_BOT или TG_BOT.
func (a *App) publicationBot() string {
	if bot := a.env("TG_PUBLISH_BOT"); bot != "" {
		return bot
	}
	return a.env("TG_BOT")
}

// telegram — telegram(method, **body): токен publication_bot для sendMessage,
// иначе TG_BOT; res["ok"] ложен → ValueError("telegram").
func (a *App) telegram(ctx context.Context, method string, body any) (any, error) {
	token := a.env("TG_BOT")
	if method == "sendMessage" {
		token = a.publicationBot()
	}
	rawurl := a.baseURL("telegram", "https://api.telegram.org") + "/bot" + token + "/" + method
	result, err := a.jsonCall(ctx, http.MethodPost, rawurl, jsonCallOptions{jsonBody: body})
	if err != nil {
		return nil, err
	}
	object, err := pyMap(result)
	if err != nil {
		return nil, err
	}
	okValue, has := object["ok"]
	if !has {
		return nil, keyErr("ok")
	}
	if !pyTruthy(okValue) {
		return nil, valueErr("telegram")
	}
	value, has := object["result"]
	if !has {
		return nil, keyErr("result")
	}
	return value, nil
}

// notify — notify(text): алерты через Alerts(), текст с PUBLIC_URL; ошибки
// отправки проглатываются (только лог).
func (a *App) notify(ctx context.Context, text string) {
	bot, owner := a.Alerts()
	if bot == "" || owner == "" {
		return
	}
	rawurl := a.baseURL("telegram", "https://api.telegram.org") + "/bot" + bot + "/sendMessage"
	_, err := a.jsonCall(ctx, http.MethodPost, rawurl, jsonCallOptions{jsonBody: map[string]any{
		"chat_id": owner,
		"text":    text + "\n" + a.env("PUBLIC_URL"),
	}})
	if err != nil {
		log.Printf("Telegram notification failed")
	}
}

// mediaURL — media_url(name): /delivery/{exp}/{ticket}/{name} с билетом на
// час вперёд (int(time.time())+3600) и без хвостового '/' в PUBLIC_URL.
func (a *App) mediaURL(name string) string {
	expiry := int64(a.nowSec()) + 3600
	return strings.TrimRight(a.env("PUBLIC_URL"), "/") + "/delivery/" + strconv.FormatInt(expiry, 10) + "/" +
		ticket(a.env("HUB_PASSWORD"), name, expiry) + "/" + name
}

// instagram — instagram(data): контейнеры media (carousel/reels/image),
// опрос статуса до FINISHED (90 попыток с паузой 4 с), media_publish.
func (a *App) instagram(ctx context.Context, data map[string]any) (string, error) {
	version := a.envOr("IG_VERSION", "v24.0")
	base := a.baseURL("instagram", "https://graph.instagram.com") + "/" + version + "/"
	account := a.env("IG_ACCOUNT") + "/"
	headers := bearerHeader(a.env("IG_TOKEN"))
	create := func(fields []formField) (string, error) {
		result, err := a.jsonCall(ctx, http.MethodPost, base+account+"media", jsonCallOptions{
			headers: headers,
			form:    fields,
		})
		if err != nil {
			return "", err
		}
		object, err := pyMap(result)
		if err != nil {
			return "", err
		}
		idValue, has := object["id"]
		if !has {
			return "", keyErr("id")
		}
		cid := pyStr(idValue)
		for i := 0; i < 90; i++ {
			a.sleep(4 * time.Second)
			statusResult, err := a.jsonCall(ctx, http.MethodGet, base+cid, jsonCallOptions{
				headers: headers,
				query:   url.Values{"fields": {"status_code"}},
			})
			if err != nil {
				return "", err
			}
			statusObject, err := pyMap(statusResult)
			if err != nil {
				return "", err
			}
			statusValue, has := statusObject["status_code"]
			if !has {
				return "", keyErr("status_code")
			}
			status, ok := statusValue.(string)
			if !ok {
				return "", typeErr("status_code")
			}
			if status == "FINISHED" {
				return cid, nil
			}
			if status == "ERROR" || status == "EXPIRED" {
				return "", valueErr("container")
			}
		}
		return "", &pyErr{name: "TimeoutError", msg: "container"}
	}

	filesValue, has := data["files"]
	if !has {
		return "", keyErr("files")
	}
	fileList, ok := filesValue.([]any)
	if !ok {
		return "", typeErr("files")
	}
	files := make([]string, 0, len(fileList))
	for _, raw := range fileList {
		name, ok := raw.(string)
		if !ok {
			return "", typeErr("files")
		}
		files = append(files, name)
	}
	caption := func() (string, error) {
		value, has := data["ig"]
		if !has {
			return "", keyErr("ig")
		}
		return pyStr(value), nil
	}
	var cid string
	var err error
	switch {
	case len(files) > 1:
		ids := make([]string, 0, len(files))
		for _, name := range files {
			id, err := create([]formField{
				{"image_url", a.mediaURL(name)},
				{"is_carousel_item", "true"},
			})
			if err != nil {
				return "", err
			}
			ids = append(ids, id)
		}
		captionText, capErr := caption()
		if capErr != nil {
			return "", capErr
		}
		cid, err = create([]formField{
			{"media_type", "CAROUSEL"},
			{"children", strings.Join(ids, ",")},
			{"caption", captionText},
		})
	case len(files) == 1 && strings.HasSuffix(files[0], ".mp4"):
		captionText, capErr := caption()
		if capErr != nil {
			return "", capErr
		}
		cid, err = create([]formField{
			{"media_type", "REELS"},
			{"video_url", a.mediaURL(files[0])},
			{"caption", captionText},
		})
	case len(files) == 1:
		captionText, capErr := caption()
		if capErr != nil {
			return "", capErr
		}
		cid, err = create([]formField{
			{"image_url", a.mediaURL(files[0])},
			{"caption", captionText},
		})
	default:
		return "", indexErr("files")
	}
	if err != nil {
		return "", err
	}
	result, err := a.jsonCall(ctx, http.MethodPost, base+account+"media_publish", jsonCallOptions{
		headers: headers,
		form:    []formField{{"creation_id", cid}},
	})
	if err != nil {
		return "", err
	}
	object, err := pyMap(result)
	if err != nil {
		return "", err
	}
	idValue, has := object["id"]
	if !has {
		return "", keyErr("id")
	}
	return pyStr(idValue), nil
}

// publish — publish(net, data): ig|tg|x|li; неизвестная сеть →
// ValueError("target").
func (a *App) publish(ctx context.Context, net string, data map[string]any) (string, error) {
	switch net {
	case "ig":
		return a.instagram(ctx, data)
	case "tg":
		text, has := data["tg"]
		if !has {
			return "", keyErr("tg")
		}
		result, err := a.telegram(ctx, "sendMessage", map[string]any{
			"chat_id":              a.env("TG_CHANNEL"),
			"text":                 text,
			"link_preview_options": map[string]any{"is_disabled": true},
		})
		if err != nil {
			return "", err
		}
		object, err := pyMap(result)
		if err != nil {
			return "", err
		}
		idValue, has := object["message_id"]
		if !has {
			return "", keyErr("message_id")
		}
		return pyStr(idValue), nil
	case "x":
		text, has := data["x"]
		if !has {
			return "", keyErr("x")
		}
		rawurl := a.baseURL("x", "https://api.x.com") + "/2/tweets"
		result, err := a.jsonCall(ctx, http.MethodPost, rawurl, jsonCallOptions{
			headers:  bearerHeader(a.env("X_TOKEN")),
			jsonBody: map[string]any{"text": text},
		})
		if err != nil {
			return "", err
		}
		root, err := pyItem(result, "data")
		if err != nil {
			return "", err
		}
		idValue, err := pyItem(root, "id")
		if err != nil {
			return "", err
		}
		return pyStr(idValue), nil
	case "li":
		text, has := data["li"]
		if !has {
			return "", keyErr("li")
		}
		headers := bearerHeader(a.env("LI_TOKEN"))
		headers["X-Restli-Protocol-Version"] = "2.0.0"
		rawurl := a.baseURL("linkedin", "https://api.linkedin.com") + "/v2/ugcPosts"
		body, err := jsonx.Marshal(map[string]any{
			"author":         a.env("LI_PERSON"),
			"lifecycleState": "PUBLISHED",
			"specificContent": map[string]any{
				"com.linkedin.ugc.ShareContent": map[string]any{
					"shareCommentary":    map[string]any{"text": text},
					"shareMediaCategory": "NONE",
				},
			},
			"visibility": map[string]any{"com.linkedin.ugc.MemberNetworkVisibility": "PUBLIC"},
		})
		if err != nil {
			return "", err
		}
		res, err := a.doRequest(ctx, http.MethodPost, rawurl, headers, nil, body, "application/json", 45*time.Second)
		if err != nil {
			return "", err
		}
		if res.status >= 400 {
			return "", &pyErr{name: "HTTPError", msg: "HTTP " + strconv.Itoa(res.status), status: res.status}
		}
		if id := res.header.Get("x-restli-id"); id != "" {
			return id, nil
		}
		value, err := decodeJSONPy(res.body)
		if err != nil {
			return "", err
		}
		idValue, err := pyItem(value, "id")
		if err != nil {
			return "", err
		}
		return pyStr(idValue), nil
	default:
		return "", valueErr("target")
	}
}
