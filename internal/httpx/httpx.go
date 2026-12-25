// Package httpx — исходящие HTTP-клиенты AI Home Lab: без учёта прокси
// из окружения (как trust_env=False в Python), с управляемыми редиректами
// и транспортом через unix-сокет.
package httpx

import (
	"context"
	"net"
	"net/http"
	"time"
)

// Client возвращает HTTP-клиент с общим таймаутом на запрос.
// Прокси из окружения (HTTP_PROXY и т.п.) игнорируются: Transport.Proxy == nil.
// followRedirects=false: редиректы не выполняются, возвращается первый ответ
// (CheckRedirect отдаёт http.ErrUseLastResponse — без ошибки).
func Client(timeout time.Duration, followRedirects bool) *http.Client {
	c := &http.Client{
		Timeout:   timeout,
		Transport: &http.Transport{Proxy: nil},
	}
	if !followRedirects {
		c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		}
	}
	return c
}

// UnixClient возвращает HTTP-клиент, который соединяется с unix-сокетом
// socketPath; URL-хост задаёт вызывающий (например, http://catalog/catalog).
func UnixClient(socketPath string, timeout time.Duration) *http.Client {
	tr := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socketPath)
		},
	}
	return &http.Client{Timeout: timeout, Transport: tr}
}
