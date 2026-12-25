package httpx_test

import (
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/Faton6/home-lab/internal/httpx"
)

// HTTP_PROXY из окружения не должен влиять на исходящие запросы
// (в Python-сервисах клиенты создаются с trust_env=False).
func TestProxyEnvIgnored(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := httpx.Client(2*time.Second, true)
	tr, ok := c.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("Transport = %T, ожидался *http.Transport", c.Transport)
	}
	if tr.Proxy != nil {
		t.Fatalf("Transport.Proxy != nil: клиент не должен читать прокси из окружения")
	}

	resp, err := c.Get(srv.URL)
	if err != nil {
		t.Fatalf("GET при выставленном HTTP_PROXY: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("статус = %d, ожидался %d", resp.StatusCode, http.StatusOK)
	}
}

func TestNoRedirect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			http.Redirect(w, r, "/final", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	resp, err := httpx.Client(2*time.Second, false).Get(srv.URL + "/")
	if err != nil {
		t.Fatalf("GET без редиректов: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("статус без редиректов = %d, ожидался %d", resp.StatusCode, http.StatusFound)
	}

	resp2, err := httpx.Client(2*time.Second, true).Get(srv.URL + "/")
	if err != nil {
		t.Fatalf("GET с редиректами: %v", err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("статус с редиректами = %d, ожидался %d", resp2.StatusCode, http.StatusOK)
	}
}

func TestUnixClient(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "catalog.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("net.Listen(unix): %v", err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/catalog" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	})}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	resp, err := httpx.UnixClient(sock, 2*time.Second).Get("http://catalog/catalog")
	if err != nil {
		t.Fatalf("GET через unix-сокет: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("статус = %d, ожидался %d", resp.StatusCode, http.StatusOK)
	}
}

func TestTimeout(t *testing.T) {
	unblock := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-unblock
	}))
	defer srv.Close()
	defer close(unblock)

	if _, err := httpx.Client(100*time.Millisecond, true).Get(srv.URL); err == nil {
		t.Fatal("ожидалась ошибка таймаута, её нет")
	}
}
