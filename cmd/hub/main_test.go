package main

import (
	"bytes"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	hubassets "github.com/Faton6/home-lab/hub"
)

// diagnoseEnv — переменные, которые Diagnose читает из окружения; в тесте
// они выставляются явно (пустые = как без внешних ключей), чтобы результат не
// зависел от окружения хоста.
var diagnoseEnv = []string{
	"IMMICH_KEY", "IMMICH_ALBUM", "SCOPE", "DEEPSEEK_API_KEY", "DEEPSEEK_MODEL",
	"HERMES_KEY", "HERMES_MODEL", "HERMES_SOCKET", "HERMES_URL", "VISION_URL", "VISION_MODEL",
	"ALERT_BOT", "ALERT_OWNER", "TG_BOT", "TG_OWNER", "MANAGER_BOT", "MANAGER_OWNER",
	"TG_PUBLISH_BOT", "TG_CHANNEL", "X_TOKEN", "X_NAME", "LI_TOKEN", "LI_PERSON",
	"IG_TOKEN", "IG_ACCOUNT", "IG_VERSION", "STUDY_AGENT_TOKEN", "PUSH_CONTACT",
	"HUB_PASSWORD", "PUBLIC_URL", "LIVE",
}

// setDiagnoseEnv изолирует окружение Diagnose: temp DATA, никаких внешних
// ключей, адреса домашних проверок — на локально закрытые порты или тестовый
// сервер Portainer (чтобы тест не ходил в сеть и не ждал DNS).
func setDiagnoseEnv(t *testing.T, immichURL, cloudCheck, officeCheck, portCheck string) string {
	t.Helper()
	for _, key := range diagnoseEnv {
		t.Setenv(key, "")
	}
	dir := t.TempDir()
	t.Setenv("DATA", dir)
	t.Setenv("IMMICH_URL", immichURL)
	t.Setenv("CLOUD_CHECK", cloudCheck)
	t.Setenv("OFFICE_CHECK", officeCheck)
	t.Setenv("PORT_CHECK", portCheck)
	return dir
}

// TestDiagnose — `run(["diagnose"])` на temp DATA без внешних ключей печатает
// строки `name · status` для настроенных проверок (порядок connections.py::
// diagnose(); пустой PORT_CHECK пропускается, как `if u` в Python).
func TestDiagnose(t *testing.T) {
	const closed = "http://127.0.0.1:1"
	baseLines := []string{
		"Immich · Нет связи",
		"Nextcloud · Нет связи",
		"Collabora · Нет связи",
		"Immich · поиск · Не настроено",
		"DeepSeek · Не настроено",
		"Hermes · Gateway · Не задан адрес Gateway",
		"Ollama · Не настроено",
		"Telegram · личный чат · Не настроено",
		"Hermes · курсы · Нет привязки",
	}

	t.Run("без внешних ключей", func(t *testing.T) {
		dir := setDiagnoseEnv(t, closed, closed+"/status.php", closed+"/discovery", "")
		var stdout, stderr bytes.Buffer
		code := run([]string{"diagnose"}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("код %d, ожидался 0; stderr: %s", code, stderr.String())
		}
		if stderr.Len() != 0 {
			t.Errorf("stderr = %q, ожидалось пусто", stderr.String())
		}
		want := strings.Join(baseLines, "\n") + "\n"
		if stdout.String() != want {
			t.Errorf("вывод:\n%s\nожидалось:\n%s", stdout.String(), want)
		}
		// Как `import connections` в studio.sh: диагностика не открывает и не
		// создаёт hub.sqlite (не запускает init()/нормализацию БД).
		if _, err := os.Stat(filepath.Join(dir, "hub.sqlite")); !os.IsNotExist(err) {
			t.Errorf("hub.sqlite появился после diagnose: err=%v", err)
		}
	})

	t.Run("connections.json перекрывает env", func(t *testing.T) {
		dir := setDiagnoseEnv(t, closed, closed+"/status.php", closed+"/discovery", "")
		if err := os.WriteFile(filepath.Join(dir, "connections.json"), []byte(`{"device":"paired-device-token"}`), 0o600); err != nil {
			t.Fatalf("connections.json: %v", err)
		}
		var stdout, stderr bytes.Buffer
		code := run([]string{"diagnose"}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("код %d, ожидался 0; stderr: %s", code, stderr.String())
		}
		wantLines := append([]string{}, baseLines[:8]...)
		wantLines = append(wantLines, "Hermes · курсы · Устройство привязано")
		want := strings.Join(wantLines, "\n") + "\n"
		if stdout.String() != want {
			t.Errorf("вывод:\n%s\nожидалось:\n%s", stdout.String(), want)
		}
	})

	t.Run("Portainer настроен", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"Version":"2.19.0"}`)
		}))
		defer srv.Close()
		setDiagnoseEnv(t, closed, closed+"/status.php", closed+"/discovery", srv.URL)
		var stdout, stderr bytes.Buffer
		code := run([]string{"diagnose"}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("код %d, ожидался 0; stderr: %s", code, stderr.String())
		}
		wantLines := append([]string{}, baseLines[:3]...)
		wantLines = append(wantLines, "Portainer · Доступно")
		wantLines = append(wantLines, baseLines[3:]...)
		want := strings.Join(wantLines, "\n") + "\n"
		if stdout.String() != want {
			t.Errorf("вывод:\n%s\nожидалось:\n%s", stdout.String(), want)
		}
	})
}

// TestHealthcheck — `run(["healthcheck", "-url", ...])`: 0 против /health с
// 200, ненулевой против 500 и против недоступного сервера.
func TestHealthcheck(t *testing.T) {
	t.Run("200", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/health" {
				http.Error(w, "unexpected", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ok":true}`)
		}))
		defer srv.Close()
		var stdout, stderr bytes.Buffer
		code := run([]string{"healthcheck", "-url", srv.URL + "/health"}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("код %d, ожидался 0; stderr: %s", code, stderr.String())
		}
	})

	t.Run("500", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "boom", http.StatusInternalServerError)
		}))
		defer srv.Close()
		var stdout, stderr bytes.Buffer
		code := run([]string{"healthcheck", "-url", srv.URL + "/health"}, &stdout, &stderr)
		if code == 0 {
			t.Fatalf("код 0, ожидался ненулевой; stderr: %s", stderr.String())
		}
	})

	t.Run("нет связи", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		target := srv.URL + "/health"
		srv.Close()
		var stdout, stderr bytes.Buffer
		code := run([]string{"healthcheck", "-url", target}, &stdout, &stderr)
		if code == 0 {
			t.Fatalf("код 0, ожидался ненулевой; stderr: %s", stderr.String())
		}
	})
}

// TestEmbeddedAssets — в hub/embed.go встроены web/ (все файлы статики),
// first.json и brief.md: именно их hub.New и HTTP-слой читают из Config.Web.
func TestEmbeddedAssets(t *testing.T) {
	for _, name := range []string{
		"web/index.html", "web/ui.js", "web/ui.css", "web/study.js", "web/study.css",
		"web/sw.js", "web/icon.svg", "web/app.webmanifest", "first.json", "brief.md",
	} {
		info, err := fs.Stat(hubassets.FS, name)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if info.Size() == 0 {
			t.Errorf("%s пуст", name)
		}
	}
}
