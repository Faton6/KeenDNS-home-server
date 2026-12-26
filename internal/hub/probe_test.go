package hub

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
	"time"
)

// TestProbeOnce — probe() из hub/server.py: адреса homes() с непустым URL
// проверяются home(), checks[name] = (статус == "Доступно"); пустой
// PORT_CHECK пропускается; состояние доступно как healthChecks() (state.health).
func TestProbeOnce(t *testing.T) {
	var mu sync.Mutex
	good := true
	hits := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits[r.URL.Path]++
		ok := good
		mu.Unlock()
		if !ok {
			http.Error(w, "fail", http.StatusServiceUnavailable)
			return
		}
		switch r.URL.Path {
		case "/immich/api/server/ping":
			_, _ = io.WriteString(w, `{"res":"pong"}`)
		case "/nextcloud/status.php":
			_, _ = io.WriteString(w, `{"installed":true,"maintenance":false}`)
		case "/collabora/hosting/discovery":
			_, _ = io.WriteString(w, `<wopi-discovery/>`)
		case "/portainer":
			_, _ = io.WriteString(w, `{"Version":"2.19.0"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	env := baseConnEnv()
	env["IMMICH_URL"] = srv.URL + "/immich"
	env["CLOUD_CHECK"] = srv.URL + "/nextcloud/status.php"
	env["OFFICE_CHECK"] = srv.URL + "/collabora/hosting/discovery"
	env["PORT_CHECK"] = srv.URL + "/portainer"
	app, _ := newConnApp(t, env, nil)

	if got := app.healthChecks(); len(got) != 0 {
		t.Fatalf("до probe health = %v, ожидалось пусто", got)
	}
	app.probeOnce(context.Background())
	want := map[string]bool{"Immich": true, "Nextcloud": true, "Collabora": true, "Portainer": true}
	if got := app.healthChecks(); !reflect.DeepEqual(got, want) {
		t.Fatalf("health = %v, ожидалось %v", got, want)
	}
	mu.Lock()
	for _, path := range []string{"/immich/api/server/ping", "/nextcloud/status.php", "/collabora/hosting/discovery", "/portainer"} {
		if hits[path] != 1 {
			t.Errorf("%s: обращений %d, ожидалось 1", path, hits[path])
		}
	}
	mu.Unlock()

	// Недоступные сервисы → false; ключи остаются в checks, как в Python.
	mu.Lock()
	good = false
	mu.Unlock()
	app.probeOnce(context.Background())
	want = map[string]bool{"Immich": false, "Nextcloud": false, "Collabora": false, "Portainer": false}
	if got := app.healthChecks(); !reflect.DeepEqual(got, want) {
		t.Fatalf("health после сбоя = %v, ожидалось %v", got, want)
	}
}

// TestProbeSkipsEmptyURL — `if url:` в probe(): незаданный PORT_CHECK не
// появляется в health (и не получает ложного статуса).
func TestProbeSkipsEmptyURL(t *testing.T) {
	const closed = "http://127.0.0.1:1"
	env := baseConnEnv()
	env["IMMICH_URL"] = closed
	env["CLOUD_CHECK"] = closed + "/status.php"
	env["OFFICE_CHECK"] = closed + "/discovery"
	app, _ := newConnApp(t, env, nil)

	app.probeOnce(context.Background())
	want := map[string]bool{"Immich": false, "Nextcloud": false, "Collabora": false}
	got := app.healthChecks()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("health = %v, ожидалось %v", got, want)
	}
	if _, ok := got["Portainer"]; ok {
		t.Fatalf("Portainer с пустым PORT_CHECK не должен попадать в health: %v", got)
	}
}

// TestStartProbe — StartProbe запускает цикл probe: первый шаг выполняется
// сразу (как loop(): fn, затем sleep 60 с), health заполняется.
func TestStartProbe(t *testing.T) {
	hit := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/immich/api/server/ping":
			_, _ = io.WriteString(w, `{"res":"pong"}`)
		case "/nextcloud/status.php":
			_, _ = io.WriteString(w, `{"installed":true,"maintenance":false}`)
		case "/collabora/hosting/discovery":
			_, _ = io.WriteString(w, `<wopi-discovery/>`)
		default:
			http.NotFound(w, r)
		}
		select {
		case hit <- struct{}{}:
		default:
		}
	}))
	defer srv.Close()

	env := baseConnEnv()
	env["IMMICH_URL"] = srv.URL + "/immich"
	env["CLOUD_CHECK"] = srv.URL + "/nextcloud/status.php"
	env["OFFICE_CHECK"] = srv.URL + "/collabora/hosting/discovery"
	app, _ := newConnApp(t, env, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app.StartProbe(ctx)

	select {
	case <-hit:
	case <-time.After(5 * time.Second):
		t.Fatal("probe не выполнился сразу после старта цикла")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := app.healthChecks()
		if len(got) == 3 && got["Immich"] && got["Nextcloud"] && got["Collabora"] {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("health после старта probe = %v", got)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
