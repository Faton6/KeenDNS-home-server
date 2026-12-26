// Package homeapp — HTTP-приложения AI Home Lab (api, chat, orbit-ui):
// адаптер виджетов Homarr, прокси к Studio и Orbit, идеи и чат.
package homeapp

import (
	"io/fs"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/Faton6/home-lab/internal/httpx"
)

// Config — общие параметры приложений homeapp.
type Config struct {
	Env        func(string) string                                   // nil → os.Getenv
	Client     func(timeout time.Duration, follow bool) *http.Client // nil → httpx.Client
	UnixSocket string                                                // сокет home-catalog; пусто → /run/home-catalog/api.sock
	Web        fs.FS                                                 // встроенная статика chat/orbit-ui: "app/chat.html", "app/client.js", …
	BaseURLs   map[string]string                                     // переопределения внешних базовых адресов (тесты): "board", "hermes"
}

// defaultUnixSocket — путь сокета каталога приложений (как в catalog.py).
const defaultUnixSocket = "/run/home-catalog/api.sock"

func (c Config) env(key string) string {
	if c.Env == nil {
		return os.Getenv(key)
	}
	return c.Env(key)
}

func (c Config) client(timeout time.Duration, follow bool) *http.Client {
	if c.Client == nil {
		return httpx.Client(timeout, follow)
	}
	return c.Client(timeout, follow)
}

func (c Config) unixSocket() string {
	if c.UnixSocket == "" {
		return defaultUnixSocket
	}
	return c.UnixSocket
}

// baseURL — базовый адрес внешнего сервиса: переопределение из Config.BaseURLs
// (тесты) или продовый адрес из Python.
func (c Config) baseURL(key, prod string) string {
	if override := c.BaseURLs[key]; override != "" {
		return strings.TrimRight(override, "/")
	}
	return prod
}
