// download.go — загрузка провайдерских лент (порт download() из
// orbit/app.py): только https:443 без userinfo, резолв имени в IP с
// проверкой глобальности адреса, пиннинг IP с сохранением SNI/Host исходного
// домена, Content-Encoding: identity, лимит 4 МБ, снятие BOM (utf-8-sig).
package orbit

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Faton6/home-lab/internal/httpx"
)

// DownloadMaxBytes — лимит ответа источника подписки (4_000_000 в app.py).
const DownloadMaxBytes int64 = 4_000_000

var (
	errDownloadURL    = errors.New("Нужна HTTPS-подписка на порту 443")
	errDownloadSource = errors.New("Источник не выдал список VLESS")
	errDownloadSize   = errors.New("Слишком большой ответ")
	errDownloadUTF8   = errors.New("invalid utf-8")
)

// Download загружает текст ленты по rawURL (download() в app.py).
// client — httpx-подобный клиент вызывающего (таймаут 12 с, без редиректов);
// транспорт клонируется, поэтому исходный клиент не мутируется: прокси из
// окружения отключаются (HTTP_PROXY игнорируется), TLS проверяет сертификат
// и шлёт SNI исходного домена, а соединение идёт на пинованный после
// проверки IP. resolver == nil → net.DefaultResolver. maxBytes <= 0 →
// DownloadMaxBytes.
func Download(ctx context.Context, rawURL string, client *http.Client, resolver *net.Resolver, maxBytes int64) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if maxBytes <= 0 {
		maxBytes = DownloadMaxBytes
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", errDownloadURL
	}
	hostname := u.Hostname()
	port := u.Port()
	// Порт: отсутствует или 443 (Python: addr.port not in (443, None)).
	portOK := port == ""
	if !portOK {
		if p, err := strconv.Atoi(port); err == nil && p == 443 {
			portOK = true
		}
	}
	// userinfo отвергается целиком (в Python проверяется username; пустой
	// userinfo тоже считаем ошибкой — строже и безопаснее).
	if u.Scheme != "https" || hostname == "" || u.User != nil || !portOK {
		return "", errDownloadURL
	}
	host, err := Hostname(hostname)
	if err != nil {
		return "", err
	}
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	addrs, err := resolver.LookupIPAddr(ctx, host)
	if err != nil {
		return "", err
	}
	if len(addrs) == 0 {
		return "", &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	// Первый адрес (как socket.getaddrinfo(...)[0]), затем hostname(ip):
	// только глобальный не-магистральный IP (SSRF-защита).
	pinned, err := Hostname(addrs[0].IP.String())
	if err != nil {
		return "", err
	}
	target := *u
	if port != "" {
		target.Host = net.JoinHostPort(pinned, port)
	} else if strings.Contains(pinned, ":") {
		target.Host = "[" + pinned + "]"
	} else {
		target.Host = pinned
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return "", errDownloadURL
	}
	req.Host = host
	req.Header.Set("User-Agent", "Happ/1.0")
	req.Header.Set("Accept-Encoding", "identity")
	if client == nil {
		client = httpx.Client(12*time.Second, false)
	}
	resp, err := pinnedClient(client, host).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	encoding := resp.Header.Get("Content-Encoding")
	if resp.StatusCode != http.StatusOK || (encoding != "" && encoding != "identity") {
		return "", errDownloadSource
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return "", err
	}
	if int64(len(data)) > maxBytes {
		return "", errDownloadSize
	}
	// data.decode("utf-8-sig") в Python: снять BOM и проверить UTF-8.
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	if !utf8.Valid(data) {
		return "", errDownloadUTF8
	}
	return string(data), nil
}

// pinnedClient готовит копию клиента для загрузки с пинованным IP: транспорт
// клонируется, Proxy: nil (trust_env=False), редиректы не выполняются, а TLS
// проверяет сертификат и шлёт SNI на исходном домене (аналог
// extensions={"sni_hostname": host} в httpx), хотя URL указывает на IP.
func pinnedClient(client *http.Client, host string) *http.Client {
	c := *client
	if c.Timeout == 0 {
		c.Timeout = 12 * time.Second
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	var base *http.Transport
	switch tr := client.Transport.(type) {
	case *http.Transport:
		if tr != nil {
			base = tr.Clone()
		}
	case nil:
		base = http.DefaultTransport.(*http.Transport).Clone()
	}
	if base == nil {
		// Нестандартный RoundTripper: IP уже пинован в URL, но SNI
		// исходного домена выставить нельзя — используем клиент как есть.
		return client
	}
	base.Proxy = nil
	tlsCfg := &tls.Config{}
	if base.TLSClientConfig != nil {
		tlsCfg = base.TLSClientConfig.Clone()
	}
	tlsCfg.ServerName = host
	tlsCfg.InsecureSkipVerify = false
	base.TLSClientConfig = tlsCfg
	c.Transport = base
	return &c
}
