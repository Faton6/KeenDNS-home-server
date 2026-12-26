// Package parity — дифференциальная сверка Go-реализаций сервисов AI Home
// Lab с Python-эталоном: оба сервера поднимаются на одинаковых данных и
// получают одинаковую последовательность HTTP-запросов, ответы сравниваются
// семантически.
package parity

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

// Server — поднятый для сверки сервер: BaseURL и идемпотентный Close.
type Server struct {
	BaseURL string
	Close   func()
}

// Case — один HTTP-запрос матрицы сверки.
//
// Поля Method/Path/Body/Headers/SaveCookie — интерфейс брифа T13. Расширение:
// Volatile — ключи верхнего уровня JSON-объекта ответа, значения которых
// случайны по природе (токены сессий/привязки, публичный ключ VAPID): они
// сравниваются по форме (тот же JSON-тип и длина строки/структуры), а не по
// значению. Для POST по умолчанию подставляются X-Home: 1 и
// Content-Type: application/json; явно заданный в Headers ключ (включая
// пустое значение) перекрывает умолчание.
type Case struct {
	Method     string
	Path       string
	Body       string
	Headers    map[string]string
	SaveCookie bool
	Volatile   []string
}

// StartGo поднимает handler на httptest.Server; Close регистрируется в
// t.Cleanup и идемпотентен.
func StartGo(t *testing.T, handler http.Handler) *Server {
	t.Helper()
	ts := httptest.NewServer(handler)
	var once sync.Once
	closeFn := func() { once.Do(ts.Close) }
	t.Cleanup(closeFn)
	return &Server{BaseURL: ts.URL, Close: closeFn}
}

// limitedBuffer — потокобезопасный буфер stderr процесса с ограничением.
type limitedBuffer struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if room := b.limit - b.buf.Len(); room > 0 {
		if len(p) > room {
			b.buf.Write(p[:room])
		} else {
			b.buf.Write(p)
		}
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func freePort() (int, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port, nil
}

func envLookupList(env []string, key string) (string, bool) {
	prefix := key + "="
	for i := len(env) - 1; i >= 0; i-- {
		if strings.HasPrefix(env[i], prefix) {
			return env[i][len(prefix):], true
		}
	}
	return "", false
}

// StartPython запускает `python script` с окружением env в каталоге dir и
// ждёт, пока сервер начнёт принимать TCP-соединения на 127.0.0.1:PORT. Порт
// берётся из env (PORT=...), иначе выбирается свободный и дописывается в env.
// Процесс останавливается в Close (идемпотентно, также через t.Cleanup).
func StartPython(t *testing.T, python, script string, env []string, dir string) *Server {
	t.Helper()
	if info, err := os.Stat(python); err != nil || info.IsDir() {
		t.Fatalf("StartPython: интерпретатор %q недоступен: %v", python, err)
	}
	portText, hasPort := envLookupList(env, "PORT")
	if !hasPort {
		port, err := freePort()
		if err != nil {
			t.Fatalf("StartPython: свободный порт: %v", err)
		}
		portText = strconv.Itoa(port)
	} else if _, err := strconv.Atoi(portText); err != nil {
		t.Fatalf("StartPython: некорректный PORT=%q", portText)
	}
	envList := append([]string{}, env...)
	if !hasPort {
		envList = append(envList, "PORT="+portText)
	}

	cmd := exec.Command(python, script)
	cmd.Dir = dir
	cmd.Env = envList
	stderr := &limitedBuffer{limit: 64 << 10}
	cmd.Stdout = io.Discard
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("StartPython: запуск %s %s: %v", python, script, err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	var once sync.Once
	closeFn := func() {
		once.Do(func() {
			_ = cmd.Process.Kill()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
			}
		})
	}
	t.Cleanup(closeFn)

	address := net.JoinHostPort("127.0.0.1", portText)
	deadline := time.Now().Add(30 * time.Second)
	for {
		select {
		case err := <-done:
			t.Fatalf("StartPython: процесс завершился до готовности (%v)\nstderr:\n%s", err, stderr.String())
		default:
		}
		conn, err := net.DialTimeout("tcp", address, 200*time.Millisecond)
		if err == nil {
			conn.Close()
			break
		}
		if time.Now().After(deadline) {
			closeFn()
			t.Fatalf("StartPython: сервер не поднялся на %s за 30 с\nstderr:\n%s", address, stderr.String())
		}
		time.Sleep(25 * time.Millisecond)
	}
	return &Server{BaseURL: "http://" + address, Close: closeFn}
}

// response — снятый ответ сервера.
type response struct {
	status  int
	header  http.Header
	body    []byte
	cookies []*http.Cookie
}

type cookieJar map[string]string

func (j cookieJar) header() string {
	names := make([]string, 0, len(j))
	for name := range j {
		names = append(names, name)
	}
	// Порядок кук в заголовке не важен для серверов, но фиксируем его.
	for i := 1; i < len(names); i++ {
		for k := i; k > 0 && names[k] < names[k-1]; k-- {
			names[k], names[k-1] = names[k-1], names[k]
		}
	}
	parts := make([]string, 0, len(names))
	for _, name := range names {
		parts = append(parts, name+"="+j[name])
	}
	return strings.Join(parts, "; ")
}

func doCase(t *testing.T, client *http.Client, s *Server, c Case, jar cookieJar) response {
	t.Helper()
	method := c.Method
	if method == "" {
		method = http.MethodGet
	}
	var body io.Reader
	if c.Body != "" {
		body = strings.NewReader(c.Body)
	}
	req, err := http.NewRequest(method, strings.TrimRight(s.BaseURL, "/")+c.Path, body)
	if err != nil {
		t.Fatalf("%s %s: сборка запроса: %v", method, c.Path, err)
	}
	headers := make(map[string]string, len(c.Headers)+2)
	for key, value := range c.Headers {
		headers[key] = value
	}
	if method == http.MethodPost {
		if _, ok := headers["Content-Type"]; !ok {
			headers["Content-Type"] = "application/json"
		}
		if _, ok := headers["X-Home"]; !ok {
			headers["X-Home"] = "1"
		}
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	if _, explicit := headers["Cookie"]; !explicit && len(jar) > 0 {
		req.Header.Set("Cookie", jar.header())
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s (%s): запрос: %v", method, c.Path, s.BaseURL, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("%s %s: чтение тела: %v", method, c.Path, err)
	}
	out := response{status: resp.StatusCode, header: resp.Header.Clone(), body: raw, cookies: resp.Cookies()}
	if c.SaveCookie {
		for _, cookie := range out.cookies {
			if cookie.MaxAge < 0 {
				delete(jar, cookie.Name)
			} else {
				jar[cookie.Name] = cookie.Value
			}
		}
	}
	return out
}

// Compare выполняет cases по порядку на серверах a и b (одинаковая
// последовательность запросов, у каждого свой cookie-jar) и сравнивает
// ответы. Семантика сравнения:
//   - статус; Content-Type; Content-Disposition, Content-Range,
//     Accept-Ranges, security-заголовки — точно; Set-Cookie — имя, длина
//     значения и атрибуты (сам токен случаен); Content-Length — точно для
//     не-JSON/не-ZIP тел (у JSON он разный из-за компактной записи Go §5.3,
//     у ZIP — из-за data descriptor/меток времени Go archive/zip; при этом
//     для каждого ответа отдельно проверяется Content-Length == длине тела);
//   - JSON (Content-Type application/json) — семантически: тела декодируются
//     с json.Number, сравниваются значения и вид чисел (целое 1 и дробное 1.0
//     различаются, как в Python), порядок ключей объектов не важен;
//   - ZIP (application/zip) — по записям: имена, метод сжатия и содержимое,
//     без сравнения временных меток/атрибутов архива;
//   - остальные тела — побайтно.
//
// ignore: путь запроса (точное значение Case.Path, затем путь без query) →
// ключи верхнего уровня JSON-объекта, которые не сравниваются. Case.Volatile
// вместо игнорирования проверяет форму значения (тип и длину).
// При PARITY_LOG=1 в лог каждого кейса пишутся статусы и размеры тел.
func Compare(t *testing.T, a, b *Server, cases []Case, ignore map[string][]string) {
	t.Helper()
	client := &http.Client{
		Transport:     &http.Transport{Proxy: nil, DisableCompression: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       30 * time.Second,
	}
	jars := map[*Server]cookieJar{a: {}, b: {}}
	for i, c := range cases {
		method := c.Method
		if method == "" {
			method = http.MethodGet
		}
		c := c
		t.Run(fmt.Sprintf("%03d %s %s", i, method, c.Path), func(t *testing.T) {
			ra := doCase(t, client, a, c, jars[a])
			rb := doCase(t, client, b, c, jars[b])
			if os.Getenv("PARITY_LOG") == "1" {
				t.Logf("статус a=%d b=%d (тело %d/%d байт)", ra.status, rb.status, len(ra.body), len(rb.body))
			}

			ignoreKeys := map[string]bool{}
			if ignore != nil {
				for _, key := range ignore[c.Path] {
					ignoreKeys[key] = true
				}
				if i := strings.IndexByte(c.Path, '?'); i >= 0 {
					for _, key := range ignore[c.Path[:i]] {
						ignoreKeys[key] = true
					}
				}
			}
			volatile := map[string]bool{}
			for _, key := range c.Volatile {
				volatile[key] = true
			}
			compareResponses(t, c, ra, rb, ignoreKeys, volatile)
		})
	}
}

var comparedExactHeaders = []string{
	"Content-Type",
	"Content-Disposition",
	"Content-Range",
	"Accept-Ranges",
	"X-Content-Type-Options",
	"Referrer-Policy",
	"Cache-Control",
	"Content-Security-Policy",
}

func sameSiteName(v http.SameSite) string {
	switch v {
	case http.SameSiteDefaultMode:
		return ""
	case http.SameSiteLaxMode:
		return "Lax"
	case http.SameSiteStrictMode:
		return "Strict"
	case http.SameSiteNoneMode:
		return "None"
	default:
		return fmt.Sprintf("mode(%d)", int(v))
	}
}

func compareSetCookies(t *testing.T, a, b response) {
	t.Helper()
	if len(a.cookies) != len(b.cookies) {
		t.Errorf("Set-Cookie: a=%d кук, b=%d кук (a=%v, b=%v)", len(a.cookies), len(b.cookies), headerValues(a.header, "Set-Cookie"), headerValues(b.header, "Set-Cookie"))
		return
	}
	for i := range a.cookies {
		ca, cb := a.cookies[i], b.cookies[i]
		if ca.Name != cb.Name || len(ca.Value) != len(cb.Value) ||
			ca.Path != cb.Path || ca.MaxAge != cb.MaxAge ||
			ca.Secure != cb.Secure || ca.HttpOnly != cb.HttpOnly ||
			sameSiteName(ca.SameSite) != sameSiteName(cb.SameSite) ||
			ca.Domain != cb.Domain {
			t.Errorf("Set-Cookie[%d] различаются: a={name=%s valueLen=%d path=%q maxAge=%d secure=%v httpOnly=%v sameSite=%q domain=%q} b={name=%s valueLen=%d path=%q maxAge=%d secure=%v httpOnly=%v sameSite=%q domain=%q}",
				i,
				ca.Name, len(ca.Value), ca.Path, ca.MaxAge, ca.Secure, ca.HttpOnly, sameSiteName(ca.SameSite), ca.Domain,
				cb.Name, len(cb.Value), cb.Path, cb.MaxAge, cb.Secure, cb.HttpOnly, sameSiteName(cb.SameSite), cb.Domain)
		}
	}
}

func headerValues(h http.Header, key string) []string {
	return h.Values(key)
}

func compareResponses(t *testing.T, c Case, a, b response, ignoreKeys, volatile map[string]bool) {
	t.Helper()
	if a.status != b.status {
		t.Errorf("статус: a=%d b=%d (тело a=%q, b=%q)", a.status, b.status, snippet(a.body), snippet(b.body))
	}
	for _, key := range comparedExactHeaders {
		va, vb := a.header.Get(key), b.header.Get(key)
		if va != vb {
			t.Errorf("заголовок %s: a=%q b=%q", key, va, vb)
		}
	}
	mediaTypeA := mediaTypeOf(a.header)
	mediaTypeB := mediaTypeOf(b.header)
	isJSON := isJSONMediaType(mediaTypeA) || isJSONMediaType(mediaTypeB)
	isZIP := mediaTypeA == "application/zip" || mediaTypeB == "application/zip"

	method := c.Method
	if method == "" {
		method = http.MethodGet
	}
	if method != http.MethodHead {
		// Content-Length каждого ответа обязан совпадать с длиной его тела.
		if la, hasA := contentLength(a.header); hasA && la != int64(len(a.body)) {
			t.Errorf("Content-Length a=%d не равен длине тела %d", la, len(a.body))
		}
		if lb, hasB := contentLength(b.header); hasB && lb != int64(len(b.body)) {
			t.Errorf("Content-Length b=%d не равен длине тела %d", lb, len(b.body))
		}
	}
	if !isJSON && !isZIP {
		// Content-Length не-JSON тел сравнивается между серверами. Для JSON
		// он заведомо разный (Python json.dumps с пробелами, Go — компактный
		// UTF-8 по §5.3); для ZIP байты архива тоже различаются (Go
		// archive/zip пишет data descriptor/расширенные метки времени, Python
		// zipfile — нет) при одинаковых записях. Семантика важнее байтов;
		// согласованность Content-Length с телом проверяется у каждого
		// ответа отдельно выше.
		if la, hasA := contentLength(a.header); hasA {
			if lb, hasB := contentLength(b.header); !hasB || la != lb {
				t.Errorf("Content-Length: a=%d (есть=%v) b=%d (есть=%v)", la, hasA, lb, hasB)
			}
		} else if lb, hasB := contentLength(b.header); hasB {
			t.Errorf("Content-Length: a отсутствует, b=%d", lb)
		}
	}
	compareSetCookies(t, a, b)

	if method == http.MethodHead && len(a.body) == 0 && len(b.body) == 0 {
		return
	}
	if len(a.body) == 0 && len(b.body) == 0 {
		return
	}
	switch {
	case isJSON:
		compareJSONBodies(t, a.body, b.body, ignoreKeys, volatile)
	case isZIP:
		if len(a.body) == 0 && len(b.body) == 0 {
			return
		}
		if diff := zipDiff(a.body, b.body); diff != "" {
			t.Errorf("ZIP-тела различаются: %s", diff)
		}
	default:
		if !bytes.Equal(a.body, b.body) {
			t.Errorf("тела различаются (a=%d байт, b=%d байт): a=%q b=%q", len(a.body), len(b.body), snippet(a.body), snippet(b.body))
		}
	}
}

func mediaTypeOf(h http.Header) string {
	return strings.ToLower(strings.TrimSpace(strings.SplitN(h.Get("Content-Type"), ";", 2)[0]))
}

func isJSONMediaType(mediaType string) bool {
	return mediaType == "application/json" || strings.HasSuffix(mediaType, "+json")
}

func contentLength(h http.Header) (int64, bool) {
	values := h.Values("Content-Length")
	if len(values) == 0 {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(values[0]), 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

func snippet(body []byte) string {
	const limit = 200
	if len(body) <= limit {
		return string(body)
	}
	return string(body[:limit]) + "…"
}

func decodeBodyJSON(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, err
	}
	if err := dec.Decode(&json.RawMessage{}); err != io.EOF {
		if err == nil {
			return nil, errors.New("лишние данные после JSON-значения")
		}
		return nil, err
	}
	return value, nil
}

func compareJSONBodies(t *testing.T, rawA, rawB []byte, ignoreKeys, volatile map[string]bool) {
	t.Helper()
	va, errA := decodeBodyJSON(rawA)
	vb, errB := decodeBodyJSON(rawB)
	if errA != nil || errB != nil {
		t.Errorf("JSON-тело не декодируется: a=%v (a=%q), b=%v (b=%q)", errA, snippet(rawA), errB, snippet(rawB))
		return
	}
	if len(ignoreKeys) > 0 {
		stripTopLevel(va, ignoreKeys)
		stripTopLevel(vb, ignoreKeys)
	}
	if diff := jsonDiff(va, vb, "$", volatile, true); diff != "" {
		t.Errorf("JSON-тела различаются: %s\na=%s\nb=%s", diff, snippet(rawA), snippet(rawB))
	}
}

func stripTopLevel(v any, keys map[string]bool) {
	object, ok := v.(map[string]any)
	if !ok {
		return
	}
	for key := range keys {
		delete(object, key)
	}
}

func typeName(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case bool:
		return fmt.Sprintf("bool(%v)", x)
	case string:
		return fmt.Sprintf("string(len=%d)", utf8.RuneCountInString(x))
	case json.Number:
		return fmt.Sprintf("number(%s)", x.String())
	case []any:
		return fmt.Sprintf("array(%d)", len(x))
	case map[string]any:
		return fmt.Sprintf("object(%d)", len(x))
	default:
		return fmt.Sprintf("%T", v)
	}
}

func numberKind(n json.Number) string {
	if strings.ContainsAny(string(n), ".eE") {
		return "float"
	}
	return "int"
}

func numbersEqual(a, b json.Number) (bool, string) {
	ka, kb := numberKind(a), numberKind(b)
	if ka != kb {
		return false, fmt.Sprintf("вид числа %s vs %s (%s vs %s)", ka, kb, a, b)
	}
	if ka == "int" {
		var ai, bi big.Int
		if _, ok := ai.SetString(string(a), 10); !ok {
			return false, fmt.Sprintf("неразбираемое целое %q", a)
		}
		if _, ok := bi.SetString(string(b), 10); !ok {
			return false, fmt.Sprintf("неразбираемое целое %q", b)
		}
		if ai.Cmp(&bi) != 0 {
			return false, fmt.Sprintf("%s != %s", a, b)
		}
		return true, ""
	}
	fa, errA := strconv.ParseFloat(string(a), 64)
	fb, errB := strconv.ParseFloat(string(b), 64)
	if errA != nil || errB != nil {
		if string(a) == string(b) {
			return true, ""
		}
		return false, fmt.Sprintf("%s != %s (не разбираются как float: %v, %v)", a, b, errA, errB)
	}
	if math.IsNaN(fa) || math.IsNaN(fb) {
		return math.IsNaN(fa) && math.IsNaN(fb), fmt.Sprintf("%s vs %s", a, b)
	}
	if fa != fb {
		return false, fmt.Sprintf("%s != %s", a, b)
	}
	return true, ""
}

// shapeDiff сравнивает форму случайного значения: тип, длину строки, состав
// структуры; содержимое строк не сравнивается.
func shapeDiff(a, b any, path string) string {
	switch x := a.(type) {
	case nil:
		if b != nil {
			return fmt.Sprintf("%s: a=null b=%s", path, typeName(b))
		}
		return ""
	case bool:
		y, ok := b.(bool)
		if !ok || x != y {
			return fmt.Sprintf("%s: a=%s b=%s", path, typeName(a), typeName(b))
		}
		return ""
	case string:
		y, ok := b.(string)
		if !ok {
			return fmt.Sprintf("%s: a=%s b=%s", path, typeName(a), typeName(b))
		}
		if utf8.RuneCountInString(x) != utf8.RuneCountInString(y) {
			return fmt.Sprintf("%s: длина строки a=%d b=%d", path, utf8.RuneCountInString(x), utf8.RuneCountInString(y))
		}
		return ""
	case json.Number:
		y, ok := b.(json.Number)
		if !ok {
			return fmt.Sprintf("%s: a=%s b=%s", path, typeName(a), typeName(b))
		}
		if numberKind(x) != numberKind(y) {
			return fmt.Sprintf("%s: вид числа a=%s b=%s", path, numberKind(x), numberKind(y))
		}
		return ""
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return fmt.Sprintf("%s: a=%s b=%s", path, typeName(a), typeName(b))
		}
		for i := range x {
			if diff := shapeDiff(x[i], y[i], fmt.Sprintf("%s[%d]", path, i)); diff != "" {
				return diff
			}
		}
		return ""
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return fmt.Sprintf("%s: a=%s b=%s", path, typeName(a), typeName(b))
		}
		for key, value := range x {
			other, has := y[key]
			if !has {
				return fmt.Sprintf("%s.%s: ключ отсутствует в b", path, key)
			}
			if diff := shapeDiff(value, other, path+"."+key); diff != "" {
				return diff
			}
		}
		return ""
	default:
		if diff := jsonDiff(a, b, path, nil, false); diff != "" {
			return diff
		}
		return ""
	}
}

func jsonDiff(a, b any, path string, volatile map[string]bool, top bool) string {
	switch x := a.(type) {
	case nil:
		if b != nil {
			return fmt.Sprintf("%s: a=null b=%s", path, typeName(b))
		}
		return ""
	case bool:
		y, ok := b.(bool)
		if !ok || x != y {
			return fmt.Sprintf("%s: a=%v b=%s", path, x, typeName(b))
		}
		return ""
	case string:
		y, ok := b.(string)
		if !ok || x != y {
			return fmt.Sprintf("%s: a=%s b=%s", path, typeName(a), typeName(b))
		}
		return ""
	case json.Number:
		y, ok := b.(json.Number)
		if !ok {
			return fmt.Sprintf("%s: a=%s b=%s", path, typeName(a), typeName(b))
		}
		if equal, why := numbersEqual(x, y); !equal {
			return fmt.Sprintf("%s: %s", path, why)
		}
		return ""
	case []any:
		y, ok := b.([]any)
		if !ok {
			return fmt.Sprintf("%s: a=%s b=%s", path, typeName(a), typeName(b))
		}
		if len(x) != len(y) {
			return fmt.Sprintf("%s: длина массива a=%d b=%d", path, len(x), len(y))
		}
		for i := range x {
			if diff := jsonDiff(x[i], y[i], fmt.Sprintf("%s[%d]", path, i), nil, false); diff != "" {
				return diff
			}
		}
		return ""
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok {
			return fmt.Sprintf("%s: a=%s b=%s", path, typeName(a), typeName(b))
		}
		for key, value := range x {
			other, has := y[key]
			if !has {
				return fmt.Sprintf("%s.%s: ключ отсутствует в b", path, key)
			}
			if top && volatile[key] {
				if diff := shapeDiff(value, other, path+"."+key); diff != "" {
					return diff
				}
				continue
			}
			if diff := jsonDiff(value, other, path+"."+key, nil, false); diff != "" {
				return diff
			}
		}
		for key := range y {
			if _, has := x[key]; !has {
				return fmt.Sprintf("%s.%s: лишний ключ в b", path, key)
			}
		}
		return ""
	default:
		if fmt.Sprintf("%v", a) != fmt.Sprintf("%v", b) {
			return fmt.Sprintf("%s: a=%v b=%v", path, a, b)
		}
		return ""
	}
}

func zipDiff(a, b []byte) string {
	za, errA := zip.NewReader(bytes.NewReader(a), int64(len(a)))
	zb, errB := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if errA != nil || errB != nil {
		return fmt.Sprintf("не разбираются как ZIP: a=%v b=%v", errA, errB)
	}
	if len(za.File) != len(zb.File) {
		return fmt.Sprintf("число записей a=%d b=%d", len(za.File), len(zb.File))
	}
	for i := range za.File {
		fa, fb := za.File[i], zb.File[i]
		if fa.Name != fb.Name {
			return fmt.Sprintf("запись[%d]: имя a=%q b=%q", i, fa.Name, fb.Name)
		}
		if fa.Method != fb.Method {
			return fmt.Sprintf("запись %q: метод a=%d b=%d", fa.Name, fa.Method, fb.Method)
		}
		ra, errA := fa.Open()
		if errA != nil {
			return fmt.Sprintf("запись %q: открытие a: %v", fa.Name, errA)
		}
		contentA, errA := io.ReadAll(ra)
		ra.Close()
		if errA != nil {
			return fmt.Sprintf("запись %q: чтение a: %v", fa.Name, errA)
		}
		rb, errB := fb.Open()
		if errB != nil {
			return fmt.Sprintf("запись %q: открытие b: %v", fa.Name, errB)
		}
		contentB, errB := io.ReadAll(rb)
		rb.Close()
		if errB != nil {
			return fmt.Sprintf("запись %q: чтение b: %v", fa.Name, errB)
		}
		if !bytes.Equal(contentA, contentB) {
			return fmt.Sprintf("запись %q: содержимое a=%q b=%q", fa.Name, snippet(contentA), snippet(contentB))
		}
	}
	return ""
}
