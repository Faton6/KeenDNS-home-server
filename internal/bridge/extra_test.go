package bridge

// Тесты Task 27 lab-bridge: local-AI (ping/TCP/ssh/модель, окно пробуждения,
// WoL UDP-пакет), weekbackup (юниты, last-success naive-UTC → age_hours,
// cloud_configured, timer_next, логи с префиксами) и сеть (default route,
// ping loss/rtt, getent, ip neigh с фильтром и численной сортировкой,
// rx/tx mbps по /proc/net/dev и Now). Внешние команды — fakeRunner; TCP-dial,
// WoL-адрес и путь /proc/net/dev — швы Config; модель — httptest.

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---------------------------------------------------------------- фикстура

type extraFixture struct {
	t        *testing.T
	srv      *Server
	ts       *httptest.Server
	client   *http.Client
	runner   *fakeRunner
	stateDir string
	clock    *testClock
	env      map[string]string
}

// newExtraFixture — сервер с тестовым окружением (Env + LookupEnv: наличие
// переменной важно, как os.getenv(key, default) в Python), fakeRunner и
// управляемыми часами. mutate дописывает швы Config (DialTCP/WOLAddr/...).
func newExtraFixture(t *testing.T, env map[string]string, handle func(name string, args []string) fakeResult, mutate func(*Config)) *extraFixture {
	t.Helper()
	f := &extraFixture{
		t:        t,
		stateDir: t.TempDir(),
		clock:    newTestClock(time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)),
	}
	f.env = map[string]string{
		"LAB_TOKEN_READ":    testReadAuth,
		"LAB_TOKEN_CONTROL": testControlAuth,
		"LAB_STATE_DIR":     f.stateDir,
	}
	for key, value := range env {
		f.env[key] = value
	}
	if handle == nil {
		handle = baseHandler()
	}
	f.runner = &fakeRunner{handle: handle}
	cfg := Config{
		Env:       func(key string) string { return f.env[key] },
		LookupEnv: func(key string) (string, bool) { value, ok := f.env[key]; return value, ok },
		Run:       f.runner,
		Now:       f.clock.Now,
		Tick:      10 * time.Millisecond,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	srv, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	f.srv = srv
	f.ts = httptest.NewServer(srv.Handler())
	t.Cleanup(f.ts.Close)
	f.client = &http.Client{Timeout: 5 * time.Second}
	return f
}

func (f *extraFixture) do(t *testing.T, method, path, auth string, body []byte) (*http.Response, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		reader = strings.NewReader(string(body))
	}
	req, err := http.NewRequest(method, f.ts.URL+path, reader)
	if err != nil {
		t.Fatalf("http.NewRequest: %v", err)
	}
	if auth != "" {
		req.Header.Set("Authorization", "Bearer "+auth)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("%s %s: чтение ответа: %v", method, path, err)
	}
	return resp, data
}

func (f *extraFixture) get(t *testing.T, path string) (*http.Response, []byte) {
	t.Helper()
	return f.do(t, http.MethodGet, path, testReadAuth, nil)
}

func (f *extraFixture) post(t *testing.T, path string, body []byte) (*http.Response, []byte) {
	t.Helper()
	return f.do(t, http.MethodPost, path, testControlAuth, body)
}

func (f *extraFixture) auditLines(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.stateDir, "audit.log"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatalf("audit.log: %v", err)
	}
	text := string(data)
	if text == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}

func (f *extraFixture) waitAuditLines(t *testing.T, want int) []string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		lines := f.auditLines(t)
		if len(lines) == want {
			return lines
		}
		if len(lines) > want {
			t.Fatalf("audit.log: строк %d, ожидалось %d (%v)", len(lines), want, lines)
		}
		if time.Now().After(deadline) {
			t.Fatalf("audit.log: не дождались %d строк (есть %d: %v)", want, len(lines), lines)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (f *extraFixture) waitJob(t *testing.T, id string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	var last map[string]any
	for time.Now().Before(deadline) {
		resp, body := f.get(t, "/jobs/"+id)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /jobs/%s: статус %d: %s", id, resp.StatusCode, body)
		}
		job := decodeBody(t, body)
		last = job
		if job["state"] != "running" {
			return job
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("задание %s не завершилось: %v", id, last)
	return nil
}

// assertDoc — точное сравнение JSON-ответа (порядок ключей не важен).
func assertDoc(t *testing.T, body []byte, want map[string]any) {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("ответ не JSON-объект: %v (%q)", err, body)
	}
	if !reflect.DeepEqual(got, want) {
		gotJSON, _ := json.Marshal(got)
		t.Errorf("ответ не совпал:\n got: %s\nwant: %v", gotJSON, want)
	}
}

func mustStatus(t *testing.T, resp *http.Response, body []byte, want int) {
	t.Helper()
	if resp.StatusCode != want {
		t.Fatalf("статус %d, ожидалось %d: %s", resp.StatusCode, want, body)
	}
}

// ---------------------------------------------------------------- local AI

func localAIHandler(pingExit int, ssh fakeResult) func(name string, args []string) fakeResult {
	return func(name string, args []string) fakeResult {
		switch name {
		case "ping":
			return fakeResult{pingExit, "", ""}
		case "ssh":
			return ssh
		}
		return fakeResult{1, "", "unexpected " + name}
	}
}

func TestLocalAIStatusOffline(t *testing.T) {
	var mu sync.Mutex
	var dials []string
	f := newExtraFixture(t,
		map[string]string{
			"LOCAL_AI_HOST": "192.168.1.50",
			"LOCAL_AI_MAC":  "AA:BB:CC:DD:EE:FF",
		},
		localAIHandler(1, fakeResult{1, "", ""}),
		func(cfg *Config) {
			cfg.DialTCP = func(host string, port int, timeout time.Duration) bool {
				mu.Lock()
				dials = append(dials, fmt.Sprintf("%s:%d:%s", host, port, timeout))
				mu.Unlock()
				return false
			}
		})
	resp, body := f.get(t, "/host/local-ai/status")
	mustStatus(t, resp, body, http.StatusOK)
	assertDoc(t, body, map[string]any{
		"host": "192.168.1.50",
		"wol":  map[string]any{"configured": true, "polling": false, "until": float64(0)},
		"ssh":  "not_configured",
		"model": map[string]any{
			"url": "http://192.168.1.64:1234/v1/models", "alias": "", "ready": false,
		},
		"state":  "offline",
		"label":  "Нет связи",
		"detail": "ping и порты не отвечают",
	})
	if call, ok := findCall(f.runner.Calls(), "ping", "-c", "1", "-W", "2", "192.168.1.50"); !ok {
		t.Errorf("нет вызова ping -c 1 -W 2 192.168.1.50: %v", f.runner.Calls())
	} else if call.timeout != 5*time.Second {
		t.Errorf("timeout ping = %v, ожидалось 5s", call.timeout)
	}
	wantDials := []string{"192.168.1.50:22:1.5s", "192.168.1.50:8080:1.5s"}
	mu.Lock()
	gotDials := append([]string(nil), dials...)
	mu.Unlock()
	if !reflect.DeepEqual(gotDials, wantDials) {
		t.Errorf("DialTCP = %v, ожидалось %v", gotDials, wantDials)
	}
}

func TestLocalAIStatusPingOrTCP(t *testing.T) {
	t.Run("ping отвечает → порты не проверяются, SSH не настроен → answer", func(t *testing.T) {
		f := newExtraFixture(t,
			map[string]string{"LOCAL_AI_MAC": "AA:BB:CC:DD:EE"},
			localAIHandler(0, fakeResult{255, "", ""}),
			func(cfg *Config) {
				cfg.DialTCP = func(host string, port int, timeout time.Duration) bool {
					t.Errorf("DialTCP не должен вызываться при успешном ping (%s:%d)", host, port)
					return true
				}
			})
		resp, body := f.get(t, "/host/local-ai/status")
		mustStatus(t, resp, body, http.StatusOK)
		assertDoc(t, body, map[string]any{
			"host": "192.168.1.64",
			"wol":  map[string]any{"configured": false, "polling": false, "until": float64(0)},
			"ssh":  "not_configured",
			"model": map[string]any{
				"url": "http://192.168.1.64:1234/v1/models", "alias": "", "ready": false,
			},
			"state":  "answer",
			"label":  "Получен ответ",
			"detail": "SSH не настроен",
		})
	})

	t.Run("ping молчит, порт 22 открыт → answer без проверки 8080", func(t *testing.T) {
		var mu sync.Mutex
		var ports []int
		f := newExtraFixture(t, nil, localAIHandler(1, fakeResult{255, "", ""}), func(cfg *Config) {
			cfg.DialTCP = func(host string, port int, timeout time.Duration) bool {
				mu.Lock()
				ports = append(ports, port)
				mu.Unlock()
				return port == 22
			}
		})
		resp, body := f.get(t, "/host/local-ai/status")
		mustStatus(t, resp, body, http.StatusOK)
		doc := decodeBody(t, body)
		if doc["state"] != "answer" || doc["detail"] != "SSH не настроен" || doc["ssh"] != "not_configured" {
			t.Errorf("ответ = %v", doc)
		}
		mu.Lock()
		got := append([]int(nil), ports...)
		mu.Unlock()
		if !reflect.DeepEqual(got, []int{22}) {
			t.Errorf("порты = %v, ожидалось [22]", got)
		}
	})

	t.Run("ping молчит, 22 закрыт, 8080 открыт → answer", func(t *testing.T) {
		var mu sync.Mutex
		var ports []int
		f := newExtraFixture(t, nil, localAIHandler(1, fakeResult{255, "", ""}), func(cfg *Config) {
			cfg.DialTCP = func(host string, port int, timeout time.Duration) bool {
				mu.Lock()
				ports = append(ports, port)
				mu.Unlock()
				return port == 8080
			}
		})
		resp, body := f.get(t, "/host/local-ai/status")
		mustStatus(t, resp, body, http.StatusOK)
		doc := decodeBody(t, body)
		if doc["state"] != "answer" || doc["label"] != "Получен ответ" {
			t.Errorf("ответ = %v", doc)
		}
		mu.Lock()
		got := append([]int(nil), ports...)
		mu.Unlock()
		if !reflect.DeepEqual(got, []int{22, 8080}) {
			t.Errorf("порты = %v, ожидалось [22 8080]", got)
		}
	})
}

// sshEnv — окружение с настроенным SSH (реальные temp-файлы ключа и
// known_hosts) и заданным URL модели (пустая строка — модель не настроена).
func sshEnv(t *testing.T, modelURL, alias string) map[string]string {
	t.Helper()
	dir := t.TempDir()
	key := filepath.Join(dir, "id_ed25519")
	known := filepath.Join(dir, "known_hosts")
	if err := os.WriteFile(key, []byte("ключ"), 0o600); err != nil {
		t.Fatalf("ключ: %v", err)
	}
	if err := os.WriteFile(known, []byte("known"), 0o600); err != nil {
		t.Fatalf("known_hosts: %v", err)
	}
	return map[string]string{
		"LOCAL_AI_HOST":        "192.168.1.64",
		"LOCAL_AI_MAC":         "aa:bb:cc:dd:ee:ff",
		"LOCAL_AI_SSH_USER":    " debian ",
		"LOCAL_AI_SSH_KEY":     key,
		"LOCAL_AI_KNOWN_HOSTS": known,
		"LOCAL_AI_MODEL_URL":   modelURL,
		"LOCAL_AI_MODEL_ALIAS": alias,
	}
}

func TestLocalAIStatusSSHStates(t *testing.T) {
	t.Run("SSH ошибка → state=answer, ssh=error, detail=SSH: note[:80]", func(t *testing.T) {
		f := newExtraFixture(t, sshEnv(t, "http://127.0.0.1:1/unused", ""),
			localAIHandler(0, fakeResult{255, "", "Permission denied (publickey)."}),
			func(cfg *Config) {
				cfg.DialTCP = func(string, int, time.Duration) bool {
					t.Errorf("DialTCP не должен вызываться при успешном ping")
					return true
				}
			})
		resp, body := f.get(t, "/host/local-ai/status")
		mustStatus(t, resp, body, http.StatusOK)
		assertDoc(t, body, map[string]any{
			"host": "192.168.1.64",
			"wol":  map[string]any{"configured": true, "polling": false, "until": float64(0)},
			"ssh":  "error",
			"model": map[string]any{
				"url": "http://127.0.0.1:1/unused", "alias": "", "ready": false,
			},
			"state":  "answer",
			"label":  "Получен ответ",
			"detail": "SSH: Permission denied (publickey).",
		})
		want := []string{
			"-i", f.env["LOCAL_AI_SSH_KEY"],
			"-o", "BatchMode=yes",
			"-o", "StrictHostKeyChecking=yes",
			"-o", "UserKnownHostsFile=" + f.env["LOCAL_AI_KNOWN_HOSTS"],
			"-o", "ConnectTimeout=4",
			"-o", "ProxyCommand=none",
			"debian@192.168.1.64",
			"hostname",
		}
		call, ok := findCall(f.runner.Calls(), "ssh", want...)
		if !ok {
			t.Errorf("нет вызова ssh с аргументами %v: %v", want, f.runner.Calls())
		} else if call.timeout != 8*time.Second {
			t.Errorf("timeout ssh = %v, ожидалось 8s", call.timeout)
		}
	})

	t.Run("SSH ошибка: note санитизируется и режется до 80 символов", func(t *testing.T) {
		stderr := "Bearer abcdef1234567890 " + strings.Repeat("я", 100)
		f := newExtraFixture(t, sshEnv(t, "http://127.0.0.1:1/unused", ""),
			localAIHandler(0, fakeResult{255, "", stderr}), nil)
		resp, body := f.get(t, "/host/local-ai/status")
		mustStatus(t, resp, body, http.StatusOK)
		doc := decodeBody(t, body)
		wantDetail := "SSH: " + "Bearer *** " + strings.Repeat("я", 69)
		if doc["detail"] != wantDetail {
			t.Errorf("detail = %q, ожидалось %q", doc["detail"], wantDetail)
		}
		if doc["ssh"] != "error" || doc["state"] != "answer" {
			t.Errorf("ответ = %v", doc)
		}
	})

	t.Run("SSH ок, модель отвечает (data без alias) → state=model", func(t *testing.T) {
		model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/models" {
				t.Errorf("запрос модели на %s", r.URL.Path)
			}
			jsonReply(w, http.StatusOK, `{"data":[{"id":"m1"},{"id":"m2"}]}`)
		}))
		t.Cleanup(model.Close)
		f := newExtraFixture(t, sshEnv(t, model.URL+"/v1/models", ""),
			localAIHandler(0, fakeResult{0, "basalt\n", ""}), nil)
		resp, body := f.get(t, "/host/local-ai/status")
		mustStatus(t, resp, body, http.StatusOK)
		assertDoc(t, body, map[string]any{
			"host": "192.168.1.64",
			"wol":  map[string]any{"configured": true, "polling": false, "until": float64(0)},
			"ssh":  "ok",
			"model": map[string]any{
				"url": model.URL + "/v1/models", "alias": "", "ready": true,
			},
			"state":  "model",
			"label":  "Модель готова",
			"detail": "SSH и модель отвечают",
		})
	})

	t.Run("SSH ок, alias задан, но модели нет → state=ssh, не загружена", func(t *testing.T) {
		model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			jsonReply(w, http.StatusOK, `{"data":[{"id":"other"},{"id":123},"строка",{"id":"qwen2"}]}`)
		}))
		t.Cleanup(model.Close)
		f := newExtraFixture(t, sshEnv(t, model.URL+"/v1/models", " qwen "),
			localAIHandler(0, fakeResult{0, "basalt", ""}), nil)
		resp, body := f.get(t, "/host/local-ai/status")
		mustStatus(t, resp, body, http.StatusOK)
		doc := decodeBody(t, body)
		if doc["state"] != "ssh" || doc["label"] != "Basalt доступен" ||
			doc["detail"] != "SSH отвечает, модель не загружена" || doc["ssh"] != "ok" {
			t.Errorf("ответ = %v", doc)
		}
		m := mustMap(t, doc["model"])
		if m["alias"] != "qwen" || m["ready"] != false {
			t.Errorf("model = %v", m)
		}
	})

	t.Run("SSH ок, alias найден → state=model", func(t *testing.T) {
		model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			jsonReply(w, http.StatusOK, `{"data":[{"id":"qwen"},{"id":"other"}]}`)
		}))
		t.Cleanup(model.Close)
		f := newExtraFixture(t, sshEnv(t, model.URL+"/v1/models", "qwen"),
			localAIHandler(0, fakeResult{0, "basalt", ""}), nil)
		resp, body := f.get(t, "/host/local-ai/status")
		mustStatus(t, resp, body, http.StatusOK)
		doc := decodeBody(t, body)
		if doc["state"] != "model" || doc["label"] != "Модель готова" ||
			doc["detail"] != "SSH и модель отвечают" {
			t.Errorf("ответ = %v", doc)
		}
		if mustMap(t, doc["model"])["ready"] != true {
			t.Errorf("model.ready = %v", mustMap(t, doc["model"])["ready"])
		}
	})

	t.Run("SSH ок, LOCAL_AI_MODEL_URL пуст → модель не настроена", func(t *testing.T) {
		f := newExtraFixture(t, sshEnv(t, "", ""), localAIHandler(0, fakeResult{0, "basalt", ""}), nil)
		resp, body := f.get(t, "/host/local-ai/status")
		mustStatus(t, resp, body, http.StatusOK)
		assertDoc(t, body, map[string]any{
			"host": "192.168.1.64",
			"wol":  map[string]any{"configured": true, "polling": false, "until": float64(0)},
			"ssh":  "ok",
			"model": map[string]any{
				"url": "", "alias": "", "ready": false,
			},
			"state":  "ssh",
			"label":  "Basalt доступен",
			"detail": "SSH отвечает, модель не настроена",
		})
	})

	t.Run("модель: plain 2xx не-JSON → готова", func(t *testing.T) {
		model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "OK")
		}))
		t.Cleanup(model.Close)
		f := newExtraFixture(t, sshEnv(t, model.URL, ""), localAIHandler(0, fakeResult{0, "basalt", ""}), nil)
		resp, body := f.get(t, "/host/local-ai/status")
		mustStatus(t, resp, body, http.StatusOK)
		doc := decodeBody(t, body)
		if doc["state"] != "model" || mustMap(t, doc["model"])["ready"] != true {
			t.Errorf("ответ = %v", doc)
		}
	})

	t.Run("модель: 200 объект без data → готова", func(t *testing.T) {
		model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			jsonReply(w, http.StatusOK, `{"status":"ok"}`)
		}))
		t.Cleanup(model.Close)
		f := newExtraFixture(t, sshEnv(t, model.URL, ""), localAIHandler(0, fakeResult{0, "basalt", ""}), nil)
		resp, body := f.get(t, "/host/local-ai/status")
		mustStatus(t, resp, body, http.StatusOK)
		doc := decodeBody(t, body)
		if doc["state"] != "model" || mustMap(t, doc["model"])["ready"] != true {
			t.Errorf("ответ = %v", doc)
		}
	})

	t.Run("модель: пустой data без alias → не готова", func(t *testing.T) {
		model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			jsonReply(w, http.StatusOK, `{"data":[]}`)
		}))
		t.Cleanup(model.Close)
		f := newExtraFixture(t, sshEnv(t, model.URL, ""), localAIHandler(0, fakeResult{0, "basalt", ""}), nil)
		resp, body := f.get(t, "/host/local-ai/status")
		mustStatus(t, resp, body, http.StatusOK)
		doc := decodeBody(t, body)
		if doc["state"] != "ssh" || doc["detail"] != "SSH отвечает, модель не загружена" ||
			mustMap(t, doc["model"])["ready"] != false {
			t.Errorf("ответ = %v", doc)
		}
	})

	t.Run("модель: 404 → не готова", func(t *testing.T) {
		model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			jsonReply(w, http.StatusNotFound, `{"error":"nope"}`)
		}))
		t.Cleanup(model.Close)
		f := newExtraFixture(t, sshEnv(t, model.URL, ""), localAIHandler(0, fakeResult{0, "basalt", ""}), nil)
		resp, body := f.get(t, "/host/local-ai/status")
		mustStatus(t, resp, body, http.StatusOK)
		doc := decodeBody(t, body)
		if doc["state"] != "ssh" || doc["detail"] != "SSH отвечает, модель не загружена" ||
			mustMap(t, doc["model"])["ready"] != false {
			t.Errorf("ответ = %v", doc)
		}
	})

	t.Run("модель: соединение отклонено → не готова", func(t *testing.T) {
		model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		url := model.URL + "/v1/models"
		model.Close()
		f := newExtraFixture(t, sshEnv(t, url, ""), localAIHandler(0, fakeResult{0, "basalt", ""}), nil)
		resp, body := f.get(t, "/host/local-ai/status")
		mustStatus(t, resp, body, http.StatusOK)
		doc := decodeBody(t, body)
		if doc["state"] != "ssh" || doc["detail"] != "SSH отвечает, модель не загружена" {
			t.Errorf("ответ = %v", doc)
		}
	})

	t.Run("модель: не-UTF-8 на 200 → 500 (UnicodeDecodeError в Python)", func(t *testing.T) {
		model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte{0xff, 0xfe, 0xfd})
		}))
		t.Cleanup(model.Close)
		f := newExtraFixture(t, sshEnv(t, model.URL, ""), localAIHandler(0, fakeResult{0, "basalt", ""}), nil)
		resp, body := f.get(t, "/host/local-ai/status")
		mustStatus(t, resp, body, http.StatusInternalServerError)
		assertDoc(t, body, map[string]any{"error": "internal error"})
	})

	t.Run("SSH не настроен: ключа нет (пользователь задан)", func(t *testing.T) {
		dir := t.TempDir()
		known := filepath.Join(dir, "known_hosts")
		if err := os.WriteFile(known, []byte("known"), 0o600); err != nil {
			t.Fatalf("known_hosts: %v", err)
		}
		env := sshEnv(t, "http://127.0.0.1:1/unused", "")
		env["LOCAL_AI_SSH_KEY"] = filepath.Join(dir, "missing_key")
		env["LOCAL_AI_KNOWN_HOSTS"] = known
		f := newExtraFixture(t, env, localAIHandler(0, fakeResult{0, "", ""}), nil)
		resp, body := f.get(t, "/host/local-ai/status")
		mustStatus(t, resp, body, http.StatusOK)
		doc := decodeBody(t, body)
		if doc["ssh"] != "not_configured" || doc["state"] != "answer" || doc["detail"] != "SSH не настроен" {
			t.Errorf("ответ = %v", doc)
		}
		if _, ok := findCall(f.runner.Calls(), "ssh"); ok {
			t.Errorf("ssh не должен запускаться без настроенного SSH: %v", f.runner.Calls())
		}
	})

	t.Run("SSH не настроен: ключ — каталог, не файл", func(t *testing.T) {
		env := sshEnv(t, "http://127.0.0.1:1/unused", "")
		env["LOCAL_AI_SSH_KEY"] = t.TempDir()
		f := newExtraFixture(t, env, localAIHandler(0, fakeResult{0, "", ""}), nil)
		resp, body := f.get(t, "/host/local-ai/status")
		mustStatus(t, resp, body, http.StatusOK)
		doc := decodeBody(t, body)
		if doc["ssh"] != "not_configured" || doc["state"] != "answer" || doc["detail"] != "SSH не настроен" {
			t.Errorf("ответ = %v", doc)
		}
	})

	t.Run("SSH не настроен: пустой пользователь при наличии файлов", func(t *testing.T) {
		env := sshEnv(t, "http://127.0.0.1:1/unused", "")
		env["LOCAL_AI_SSH_USER"] = "   "
		f := newExtraFixture(t, env, localAIHandler(0, fakeResult{0, "", ""}), nil)
		resp, body := f.get(t, "/host/local-ai/status")
		mustStatus(t, resp, body, http.StatusOK)
		doc := decodeBody(t, body)
		if doc["ssh"] != "not_configured" || doc["detail"] != "SSH не настроен" {
			t.Errorf("ответ = %v", doc)
		}
	})
}

// ---------------------------------------------------------------- WoL

func TestWOLInvalidMAC(t *testing.T) {
	// fullmatch в Python: хвостовой \n не допускается (в Go — якорь \z).
	if localAIMACRe.MatchString("AA:BB:CC:DD:EE:FF\n") {
		t.Error("regex MAC не должен принимать хвостовой перевод строки")
	}
	for _, mac := range []string{"", "AA:BB:CC:DD:EE", "AA:BB:CC:DD:EE:FF:00", "AA-BB-CC-DD-EE-FF", "GG:BB:CC:DD:EE:FF"} {
		t.Run(fmt.Sprintf("MAC %q", mac), func(t *testing.T) {
			f := newExtraFixture(t, map[string]string{"LOCAL_AI_MAC": mac}, localAIHandler(1, fakeResult{}), func(cfg *Config) {
				cfg.WOLAddr = "127.0.0.1:notaport" // если бы отправка случилась — был бы 500
			})
			resp, body := f.post(t, "/wol/local-ai", nil)
			mustStatus(t, resp, body, http.StatusBadRequest)
			assertDoc(t, body, map[string]any{"error": "MAC не задан"})
			if lines := f.auditLines(t); len(lines) != 0 {
				t.Errorf("audit.log не должен появляться: %v", lines)
			}
		})
	}
}

func TestWOLStartAcceptConflictAndPacket(t *testing.T) {
	pc, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("ListenUDP: %v", err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	mac := "AA:BB:CC:DD:EE:FF"
	handle := func(name string, args []string) fakeResult {
		if name == "ping" {
			return fakeResult{1, "", ""}
		}
		return fakeResult{1, "", "unexpected " + name}
	}
	f := newExtraFixture(t,
		map[string]string{
			"LOCAL_AI_HOST":        "192.168.1.64",
			"LOCAL_AI_MAC":         mac,
			"LOCAL_AI_WOL_TIMEOUT": "120",
		},
		handle,
		func(cfg *Config) {
			cfg.WOLAddr = pc.LocalAddr().String()
			cfg.DialTCP = func(string, int, time.Duration) bool { return false }
		})
	base := f.clock.Now().Unix()
	// now = base (ровно секунда) → until = base+120.
	resp, body := f.post(t, "/wol/local-ai", nil)
	mustStatus(t, resp, body, http.StatusAccepted)
	assertDoc(t, body, map[string]any{
		"state": "starting", "until": float64(base + 120), "timeout": float64(120),
	})

	buf := make([]byte, 512)
	if err := pc.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("SetReadDeadline: %v", err)
	}
	n, _, err := pc.ReadFromUDP(buf)
	if err != nil {
		t.Fatalf("UDP-пакет не пришёл: %v", err)
	}
	if n != 102 {
		t.Fatalf("длина WoL-пакета = %d, ожидалось 102", n)
	}
	pkt := buf[:n]
	for i := 0; i < 6; i++ {
		if pkt[i] != 0xff {
			t.Fatalf("байт %d = %#x, ожидалось 0xff", i, pkt[i])
		}
	}
	macBytes := []byte{0xAA, 0xBB, 0xCC, 0xDD, 0xEE, 0xFF}
	for i := 0; i < 16; i++ {
		for j := 0; j < 6; j++ {
			if pkt[6+i*6+j] != macBytes[j] {
				t.Fatalf("повтор %d: байт %d = %#x, ожидалось %#x", i, j, pkt[6+i*6+j], macBytes[j])
			}
		}
	}

	lines := f.auditLines(t)
	if len(lines) != 1 {
		t.Fatalf("audit.log: строк %d, ожидалось 1 (%v)", len(lines), lines)
	}
	entry := decodeBody(t, []byte(lines[0]))
	if entry["action"] != "wol/local-ai" || entry["result"] != "sent" ||
		entry["time"] != "2026-12-25T12:00:00+00:00" {
		t.Errorf("audit = %v", entry)
	}

	// Повтор в окне → 409 без второго пакета и без новой записи audit.
	resp, body = f.post(t, "/wol/local-ai", nil)
	mustStatus(t, resp, body, http.StatusConflict)
	assertDoc(t, body, map[string]any{"error": "wake already running", "until": float64(base + 120)})
	if err := pc.SetReadDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		t.Fatalf("SetReadDeadline: %v", err)
	}
	if n, _, err := pc.ReadFromUDP(buf); err == nil {
		t.Errorf("при 409 отправлен лишний пакет (%d байт)", n)
	}
	if lines := f.auditLines(t); len(lines) != 1 {
		t.Errorf("audit.log: строк %d, ожидалось 1", len(lines))
	}

	// Статус в окне: real progress — «ожидание до N с».
	resp, body = f.get(t, "/host/local-ai/status")
	mustStatus(t, resp, body, http.StatusOK)
	assertDoc(t, body, map[string]any{
		"host": "192.168.1.64",
		"wol":  map[string]any{"configured": true, "polling": true, "until": float64(base + 120)},
		"ssh":  "not_configured",
		"model": map[string]any{
			"url": "http://192.168.1.64:1234/v1/models", "alias": "", "ready": false,
		},
		"state":  "starting",
		"label":  "Запускается",
		"detail": "ожидание до 120 с",
	})
	f.clock.Advance(30 * time.Second)
	resp, body = f.get(t, "/host/local-ai/status")
	mustStatus(t, resp, body, http.StatusOK)
	if doc := decodeBody(t, body); doc["detail"] != "ожидание до 90 с" || doc["state"] != "starting" {
		t.Errorf("через 30 с ответ = %v", doc)
	}

	// Окно истекло → offline, polling=false; новый POST снова 202.
	f.clock.Advance(91 * time.Second)
	resp, body = f.get(t, "/host/local-ai/status")
	mustStatus(t, resp, body, http.StatusOK)
	assertDoc(t, body, map[string]any{
		"host": "192.168.1.64",
		"wol":  map[string]any{"configured": true, "polling": false, "until": float64(0)},
		"ssh":  "not_configured",
		"model": map[string]any{
			"url": "http://192.168.1.64:1234/v1/models", "alias": "", "ready": false,
		},
		"state":  "offline",
		"label":  "Нет связи",
		"detail": "ping и порты не отвечают",
	})
	newBase := f.clock.Now().Unix()
	resp, body = f.post(t, "/wol/local-ai", nil)
	mustStatus(t, resp, body, http.StatusAccepted)
	assertDoc(t, body, map[string]any{
		"state": "starting", "until": float64(newBase + 120), "timeout": float64(120),
	})
	if err := pc.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("SetReadDeadline: %v", err)
	}
	if n, _, err := pc.ReadFromUDP(buf); err != nil || n != 102 {
		t.Errorf("повторный пакет: n=%d err=%v", n, err)
	}
	lines = f.auditLines(t)
	if len(lines) != 2 {
		t.Fatalf("audit.log: строк %d, ожидалось 2", len(lines))
	}
	if entry := decodeBody(t, []byte(lines[1])); entry["time"] != "2026-12-25T12:02:01+00:00" || entry["result"] != "sent" {
		t.Errorf("audit[1] = %v", entry)
	}
}

func TestWOLStartSendFailureResetsWindow(t *testing.T) {
	pc, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("ListenUDP: %v", err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	handle := func(name string, args []string) fakeResult {
		if name == "ping" {
			return fakeResult{1, "", ""}
		}
		return fakeResult{1, "", "unexpected " + name}
	}
	f := newExtraFixture(t,
		map[string]string{"LOCAL_AI_MAC": "AA:BB:CC:DD:EE:FF"},
		handle,
		func(cfg *Config) {
			cfg.WOLAddr = "127.0.0.1:notaport"
			cfg.DialTCP = func(string, int, time.Duration) bool { return false }
		})
	resp, body := f.post(t, "/wol/local-ai", nil)
	mustStatus(t, resp, body, http.StatusInternalServerError)
	assertDoc(t, body, map[string]any{"error": "wol send failed: OSError"})
	if lines := f.auditLines(t); len(lines) != 0 {
		t.Errorf("audit.log при ошибке отправки: %v", lines)
	}
	// Окно сброшено: после починки адреса POST снова 202, а не 409.
	f.srv.cfg.WOLAddr = pc.LocalAddr().String()
	resp, body = f.post(t, "/wol/local-ai", nil)
	mustStatus(t, resp, body, http.StatusAccepted)
	if doc := decodeBody(t, body); doc["state"] != "starting" {
		t.Errorf("ответ = %v", doc)
	}
	buf := make([]byte, 512)
	if err := pc.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("SetReadDeadline: %v", err)
	}
	if n, _, err := pc.ReadFromUDP(buf); err != nil || n != 102 {
		t.Errorf("пакет после починки: n=%d err=%v", n, err)
	}
}

// ---------------------------------------------------------------- weekbackup

func wbShow(active, sub string, pid int) string {
	return fmt.Sprintf("ActiveState=%s\nSubState=%s\nMainPID=%d\nNRestarts=0\nUnitFileState=enabled\nActiveEnterTimestamp=\nResult=success\nExecMainStatus=0\n", active, sub, pid)
}

func wbUnit(active, sub string, pid int) map[string]any {
	return map[string]any{
		"active": active, "sub": sub, "pid": float64(pid), "restarts": float64(0),
		"enabled": "enabled", "result": "success", "exit": float64(0),
	}
}

type wbOptions struct {
	lastText    string
	lastMissing bool
	envText     string
	envMissing  bool
	next        map[string]string
	journal     map[string]string
}

func wbHandler(opts wbOptions) func(name string, args []string) fakeResult {
	units := map[string]string{
		"weekbackup-local.service":  wbShow("active", "running", 1111),
		"weekbackup-cloud.service":  wbShow("inactive", "dead", 0),
		"weekbackup-verify.service": wbShow("inactive", "dead", 0),
		"weekbackup-local.timer":    wbShow("active", "waiting", 0),
		"weekbackup-cloud.timer":    wbShow("active", "waiting", 0),
	}
	return func(name string, args []string) fakeResult {
		switch {
		case name == "systemctl" && len(args) == 5 && args[0] == "show" && args[1] == "-p" &&
			args[2] == "NextElapseUSecRealtime" && args[3] == "--value":
			return fakeResult{0, opts.next[args[4]], ""}
		case name == "systemctl" && len(args) >= 2 && args[0] == "show":
			if text, ok := units[args[len(args)-1]]; ok {
				return fakeResult{0, text, ""}
			}
			return fakeResult{0, wbShow("inactive", "dead", 0), ""}
		case name == "sudo" && len(args) == 3 && args[0] == "-n" && args[1] == "/usr/bin/cat":
			switch args[2] {
			case "/mnt/backup-hdd/service-backups/last-success.txt":
				if opts.lastMissing {
					return fakeResult{1, "", "No such file or directory"}
				}
				return fakeResult{0, opts.lastText, ""}
			case "/etc/weekbackup/.env":
				if opts.envMissing {
					return fakeResult{1, "", "No such file or directory"}
				}
				return fakeResult{0, opts.envText, ""}
			}
			return fakeResult{1, "", "No such file or directory"}
		case name == "journalctl" && len(args) == 7 && args[0] == "-u" && args[2] == "-n" &&
			args[4] == "-o" && args[5] == "cat" && args[6] == "--no-pager":
			return fakeResult{0, opts.journal[args[1]], ""}
		}
		return fakeResult{1, "", "unexpected " + name}
	}
}

func TestWeekbackupState(t *testing.T) {
	opts := wbOptions{
		lastText: "2026-12-25T10:30:00\n",
		envText:  "# comment=1\nCLOUD_PROVIDER = \"yandex\"\nARCHIVE_PASSWORD='***'\nYANDEX_TOKEN=tok\n",
		next: map[string]string{
			"weekbackup-local.timer": "Sun 2026-12-27 03:00:00 UTC\n",
			"weekbackup-cloud.timer": "   \n",
		},
		journal: map[string]string{
			"weekbackup-cloud.service": "cloud start\nsync Bearer abc.def-123 done\n",
			"weekbackup-local.service": "\n  \nlocal final\n",
		},
	}
	f := newExtraFixture(t, nil, wbHandler(opts), nil)
	resp, body := f.get(t, "/weekbackup/status")
	mustStatus(t, resp, body, http.StatusOK)
	assertDoc(t, body, map[string]any{
		"units": map[string]any{
			"local":       wbUnit("active", "running", 1111),
			"cloud":       wbUnit("inactive", "dead", 0),
			"verify":      wbUnit("inactive", "dead", 0),
			"timer_local": wbUnit("active", "waiting", 0),
			"timer_cloud": wbUnit("active", "waiting", 0),
		},
		"last_success":     "2026-12-25T10:30:00",
		"age_hours":        1.5,
		"cloud_configured": true,
		"cloud_provider":   "yandex",
		"cloud_last_line":  "sync Bearer *** done",
		"local_last_line":  "local final",
		"next_local":       "Sun 2026-12-27 03:00:00 UTC",
		"next_cloud":       "—",
	})
	// Таймауты и argv внешних команд — как в Python.
	for _, unit := range []string{"weekbackup-local.service", "weekbackup-cloud.service", "weekbackup-verify.service", "weekbackup-local.timer", "weekbackup-cloud.timer"} {
		if call, ok := findCall(f.runner.Calls(), "systemctl", "show", "-p",
			"ActiveState,SubState,MainPID,NRestarts,UnitFileState,ActiveEnterTimestamp,Result,ExecMainStatus", unit); !ok {
			t.Errorf("нет systemctl show для %s", unit)
		} else if call.timeout != 10*time.Second {
			t.Errorf("timeout show = %v", call.timeout)
		}
	}
	if call, ok := findCall(f.runner.Calls(), "systemctl", "show", "-p", "NextElapseUSecRealtime", "--value", "weekbackup-local.timer"); !ok {
		t.Errorf("нет systemctl show NextElapseUSecRealtime для local.timer")
	} else if call.timeout != 6*time.Second {
		t.Errorf("timeout timer_next = %v, ожидалось 6s", call.timeout)
	}
	for _, path := range []string{"/mnt/backup-hdd/service-backups/last-success.txt", "/etc/weekbackup/.env"} {
		if call, ok := findCall(f.runner.Calls(), "sudo", "-n", "/usr/bin/cat", path); !ok {
			t.Errorf("нет sudo -n /usr/bin/cat %s", path)
		} else if call.timeout != 6*time.Second {
			t.Errorf("timeout root_file(%s) = %v, ожидалось 6s", path, call.timeout)
		}
	}
	if call, ok := findCall(f.runner.Calls(), "journalctl", "-u", "weekbackup-cloud.service", "-n", "4", "-o", "cat", "--no-pager"); !ok {
		t.Errorf("нет journalctl -n 4 для cloud")
	} else if call.timeout != 8*time.Second {
		t.Errorf("timeout journalctl = %v, ожидалось 8s", call.timeout)
	}
	if _, ok := findCall(f.runner.Calls(), "journalctl", "-u", "weekbackup-local.service", "-n", "2", "-o", "cat", "--no-pager"); !ok {
		t.Errorf("нет journalctl -n 2 для local")
	}
}

func TestWeekbackupAgeHours(t *testing.T) {
	cases := []struct {
		name     string
		lastText string
		missing  bool
		wantLast string
		wantAge  any
	}{
		{"naive UTC (Review Focus 4)", "2026-12-25T10:30:00\n", false, "2026-12-25T10:30:00", float64(1.5)},
		{"naive через пробел", "2026-12-25 10:30:00\n", false, "2026-12-25 10:30:00", float64(1.5)},
		{"со смещением +03:00", "2026-12-25T13:30:00+03:00\n", false, "2026-12-25T13:30:00+03:00", float64(1.5)},
		{"с Z", "2026-12-25T10:30:00Z\n", false, "2026-12-25T10:30:00Z", float64(1.5)},
		{"смещение +03 без минут", "2026-12-25T13:30:00+03\n", false, "2026-12-25T13:30:00+03", float64(1.5)},
		{"смещение +0300", "2026-12-25T13:30:00+0300\n", false, "2026-12-25T13:30:00+0300", float64(1.5)},
		{"смещение +03:00:00", "2026-12-25T13:30:00+03:00:00\n", false, "2026-12-25T13:30:00+03:00:00", float64(1.5)},
		{"строчная t", "2026-12-25t10:30:00\n", false, "2026-12-25t10:30:00", float64(1.5)},
		{"дробные секунды", "2026-12-25T10:30:00.500\n", false, "2026-12-25T10:30:00.500", float64(1.5)},
		{"дробные с запятой", "2026-12-25T10:30:00,5\n", false, "2026-12-25T10:30:00,5", float64(1.5)},
		{"без секунд", "2026-12-25T10:30\n", false, "2026-12-25T10:30", float64(1.5)},
		{"только дата", "2026-12-25\n", false, "2026-12-25", float64(12)},
		{"half-even 1.25 → 1.2", "2026-12-25T10:45:00\n", false, "2026-12-25T10:45:00", float64(1.2)},
		{"1.2583 → 1.3", "2026-12-25T10:44:30\n", false, "2026-12-25T10:44:30", float64(1.3)},
		{"будущее → отрицательный возраст", "2026-12-25T13:00:00\n", false, "2026-12-25T13:00:00", float64(-1)},
		{"битая дата", "not-a-date\n", false, "not-a-date", nil},
		{"пустой файл", "", false, "—", nil},
		{"только пробелы", "  \n\n", false, "—", nil},
		{"вторая строка игнорируется", "2026-12-25T10:30:00\n2026-01-01T00:00:00\n", false, "2026-12-25T10:30:00", float64(1.5)},
		{"строка длиннее 40 режется", strings.Repeat("x", 50), false, strings.Repeat("x", 40), nil},
		{"файла нет", "", true, "—", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newExtraFixture(t, nil, wbHandler(wbOptions{
				lastText: tc.lastText, lastMissing: tc.missing, envMissing: true,
			}), nil)
			resp, body := f.get(t, "/weekbackup/status")
			mustStatus(t, resp, body, http.StatusOK)
			doc := decodeBody(t, body)
			if doc["last_success"] != tc.wantLast {
				t.Errorf("last_success = %v, ожидалось %v", doc["last_success"], tc.wantLast)
			}
			gotAge, ok := doc["age_hours"]
			if tc.wantAge == nil {
				if gotAge != nil {
					t.Errorf("age_hours = %v, ожидалось null", gotAge)
				}
			} else if !ok || gotAge != tc.wantAge {
				t.Errorf("age_hours = %v (%T), ожидалось %v", gotAge, gotAge, tc.wantAge)
			}
			if doc["cloud_configured"] != false || doc["cloud_provider"] != "—" {
				t.Errorf("cloud = %v/%v, ожидалось false/—", doc["cloud_configured"], doc["cloud_provider"])
			}
		})
	}
}

func TestWeekbackupCloudProviders(t *testing.T) {
	cases := []struct {
		name       string
		envText    string
		missing    bool
		configured bool
		provider   string
	}{
		{"yandex полный", "CLOUD_PROVIDER=yandex\nARCHIVE_PASSWORD=pw1\nYANDEX_TOKEN=yt\n", false, true, "yandex"},
		{"google refresh", "CLOUD_PROVIDER=google\nARCHIVE_PASSWORD=pw1\nGOOGLE_REFRESH_TOKEN=gr\n", false, true, "google"},
		{"google drive refresh", "CLOUD_PROVIDER=google\nARCHIVE_PASSWORD=pw1\nGOOGLE_DRIVE_REFRESH_TOKEN=gd\n", false, true, "google"},
		{"google без токена", "CLOUD_PROVIDER=google\nARCHIVE_PASSWORD=pw1\n", false, false, "google"},
		{"yandex без токена", "CLOUD_PROVIDER=yandex\nARCHIVE_PASSWORD=pw1\n", false, false, "yandex"},
		{"нет ARCHIVE_PASSWORD", "CLOUD_PROVIDER=yandex\nYANDEX_TOKEN=yt\n", false, false, "yandex"},
		{"нет CLOUD_PROVIDER", "ARCHIVE_PASSWORD=pw1\nYANDEX_TOKEN=yt\nGOOGLE_REFRESH_TOKEN=gr\n", false, false, "—"},
		{"yandex без пароля", "CLOUD_PROVIDER=yandex\nYANDEX_TOKEN=yt\n", false, false, "yandex"},
		{"файла .env нет", "", true, false, "—"},
		{"кавычки, пробелы, комментарий", "#CLOUD_PROVIDER=google\n CLOUD_PROVIDER = 'yandex' \nARCHIVE_PASSWORD=\"a=b\"\n  YANDEX_TOKEN = \"tok\"  \n", false, true, "yandex"},
		{"google не подходит к yandex-токену", "CLOUD_PROVIDER=google\nARCHIVE_PASSWORD=pw1\nYANDEX_TOKEN=yt\n", false, false, "google"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newExtraFixture(t, nil, wbHandler(wbOptions{
				lastText: "", envText: tc.envText, envMissing: tc.missing,
			}), nil)
			resp, body := f.get(t, "/weekbackup/status")
			mustStatus(t, resp, body, http.StatusOK)
			doc := decodeBody(t, body)
			if doc["cloud_configured"] != tc.configured || doc["cloud_provider"] != tc.provider {
				t.Errorf("cloud_configured=%v cloud_provider=%v, ожидалось %v/%v (body=%s)",
					doc["cloud_configured"], doc["cloud_provider"], tc.configured, tc.provider, body)
			}
		})
	}
}

func journalHandler(outputs map[string]string) func(name string, args []string) fakeResult {
	return func(name string, args []string) fakeResult {
		if name == "journalctl" && len(args) == 7 && args[0] == "-u" && args[2] == "-n" {
			return fakeResult{0, outputs[args[1]], ""}
		}
		return fakeResult{1, "", "unexpected " + name}
	}
}

func TestWeekbackupLogs(t *testing.T) {
	outputs := map[string]string{
		"weekbackup-local.service": "l1\nl2\nl3\nl4\n",
		"weekbackup-cloud.service": "c1\nc2\nc3\n",
	}

	t.Run("tail=2: хвост общего списка и префиксы юнитов", func(t *testing.T) {
		f := newExtraFixture(t, nil, journalHandler(outputs), nil)
		resp, body := f.get(t, "/weekbackup/logs?tail=2")
		mustStatus(t, resp, body, http.StatusOK)
		assertDoc(t, body, map[string]any{
			"lines": []any{"weekbackup-cloud: c2", "weekbackup-cloud: c3"},
			"tail":  float64(2),
		})
		for _, unit := range []string{"weekbackup-local.service", "weekbackup-cloud.service"} {
			if _, ok := findCall(f.runner.Calls(), "journalctl", "-u", unit, "-n", "2", "-o", "cat", "--no-pager"); !ok {
				t.Errorf("нет journalctl -n 2 для %s", unit)
			}
		}
	})

	t.Run("tail больше числа строк: всё, local затем cloud", func(t *testing.T) {
		f := newExtraFixture(t, nil, journalHandler(outputs), nil)
		resp, body := f.get(t, "/weekbackup/logs?tail=10")
		mustStatus(t, resp, body, http.StatusOK)
		assertDoc(t, body, map[string]any{
			"lines": []any{
				"weekbackup-local: l1", "weekbackup-local: l2", "weekbackup-local: l3", "weekbackup-local: l4",
				"weekbackup-cloud: c1", "weekbackup-cloud: c2", "weekbackup-cloud: c3",
			},
			"tail": float64(10),
		})
	})

	t.Run("санитизация, фильтр пустых строк и обрезка 300", func(t *testing.T) {
		long := "token=abc " + strings.Repeat("я", 350)
		outs := map[string]string{
			"weekbackup-local.service": "first\n\n   \n" + long + "\n",
			"weekbackup-cloud.service": "   \n",
		}
		f := newExtraFixture(t, nil, journalHandler(outs), nil)
		resp, body := f.get(t, "/weekbackup/logs?tail=5")
		mustStatus(t, resp, body, http.StatusOK)
		doc := decodeBody(t, body)
		lines := mustList(t, doc["lines"])
		if len(lines) != 2 {
			t.Fatalf("lines = %v, ожидалось 2 строки", lines)
		}
		if lines[0] != "weekbackup-local: first" {
			t.Errorf("lines[0] = %q", lines[0])
		}
		row := lines[1].(string)
		if !strings.HasPrefix(row, "weekbackup-local: token=*** ") {
			t.Errorf("санитизация строки: %q", row[:60])
		}
		if got := len([]rune(row)); got != 300 {
			t.Errorf("длина строки = %d рун, ожидалось 300", got)
		}
		if doc["tail"] != float64(5) {
			t.Errorf("tail = %v", doc["tail"])
		}
	})

	t.Run("clamp и default tail", func(t *testing.T) {
		cases := []struct {
			path string
			want int64
		}{
			{"/weekbackup/logs", 40},
			{"/weekbackup/logs?tail=", 40},
			{"/weekbackup/logs?tail=0", 1},
			{"/weekbackup/logs?tail=-3", 1},
			{"/weekbackup/logs?tail=500", 100},
			{"/weekbackup/logs?tail=1_0", 10},
			{"/weekbackup/logs?tail=7", 7},
			{"/weekbackup/logs?tail=%207%20", 7},
		}
		for _, tc := range cases {
			t.Run(tc.path, func(t *testing.T) {
				f := newExtraFixture(t, nil, journalHandler(map[string]string{}), nil)
				resp, body := f.get(t, tc.path)
				mustStatus(t, resp, body, http.StatusOK)
				doc := decodeBody(t, body)
				if doc["tail"] != float64(tc.want) {
					t.Errorf("tail = %v, ожидалось %d", doc["tail"], tc.want)
				}
				if lines, ok := doc["lines"].([]any); !ok || len(lines) != 0 {
					t.Errorf("lines = %v, ожидалось []", doc["lines"])
				}
				for _, unit := range []string{"weekbackup-local.service", "weekbackup-cloud.service"} {
					if _, ok := findCall(f.runner.Calls(), "journalctl", "-u", unit, "-n", strconv.FormatInt(tc.want, 10), "-o", "cat", "--no-pager"); !ok {
						t.Errorf("нет journalctl -n %d для %s", tc.want, unit)
					}
				}
			})
		}
	})

	t.Run("нечисловой tail → 500", func(t *testing.T) {
		f := newExtraFixture(t, nil, journalHandler(outputs), nil)
		resp, body := f.get(t, "/weekbackup/logs?tail=abc")
		mustStatus(t, resp, body, http.StatusInternalServerError)
		assertDoc(t, body, map[string]any{"error": "internal error"})
	})
}

func TestWeekbackupActions(t *testing.T) {
	f := newExtraFixture(t, nil, nil, nil)
	actions := []string{"local", "cloud", "verify"}
	jobIDs := make([]string, 0, len(actions))
	for _, action := range actions {
		resp, body := f.post(t, "/weekbackup/"+action, nil)
		mustStatus(t, resp, body, http.StatusAccepted)
		doc := decodeBody(t, body)
		jobID, _ := doc["job_id"].(string)
		if len(jobID) != 12 {
			t.Errorf("job_id = %q, ожидалось 12 hex-символов", jobID)
		}
		wantAction := "weekbackup-" + action + ".service/start"
		if doc["state"] != "running" || doc["action"] != wantAction {
			t.Errorf("ответ = %v, ожидалось state=running action=%s", doc, wantAction)
		}
		job := f.waitJob(t, jobID)
		if job["state"] != "done" || job["exit"] != float64(0) {
			t.Errorf("job %s = %v, ожидалось done/exit 0", action, job)
		}
		if _, ok := findCall(f.runner.Calls(), "sudo", "-n", "/usr/bin/systemctl", "start", "weekbackup-"+action+".service"); !ok {
			t.Errorf("нет вызова sudo -n /usr/bin/systemctl start weekbackup-%s.service", action)
		}
		jobIDs = append(jobIDs, jobID)
	}
	lines := f.waitAuditLines(t, len(actions))
	for i, line := range lines {
		entry := decodeBody(t, []byte(line))
		if entry["action"] != "weekbackup-"+actions[i]+".service/start" ||
			entry["result"] != "ok" || entry["exit"] != float64(0) || entry["job"] != jobIDs[i] {
			t.Errorf("audit[%d] = %v", i, entry)
		}
	}
	resp, body := f.post(t, "/weekbackup/other", nil)
	mustStatus(t, resp, body, http.StatusNotFound)
	assertDoc(t, body, map[string]any{"error": "not found"})
}

// ---------------------------------------------------------------- сеть

type netOptions struct {
	route      string
	neigh      string
	pingOut    map[string]string
	pingExit   map[string]int
	getentOut  string
	getentExit int
	onGetent   func()
}

func networkHandler(opts netOptions) func(name string, args []string) fakeResult {
	return func(name string, args []string) fakeResult {
		switch name {
		case "ip":
			if len(args) == 3 && args[0] == "route" && args[1] == "show" && args[2] == "default" {
				return fakeResult{0, opts.route, ""}
			}
			if len(args) == 2 && args[0] == "neigh" && args[1] == "show" {
				return fakeResult{0, opts.neigh, ""}
			}
		case "ping":
			host := args[len(args)-1]
			if out, ok := opts.pingOut[host]; ok {
				return fakeResult{opts.pingExit[host], out, ""}
			}
			return fakeResult{1, "", "unexpected ping " + host}
		case "getent":
			if len(args) == 2 && args[0] == "hosts" && args[1] == "ya.ru" {
				if opts.onGetent != nil {
					opts.onGetent()
				}
				return fakeResult{opts.getentExit, opts.getentOut, ""}
			}
		}
		return fakeResult{1, "", "unexpected " + name}
	}
}

func netDevLine(iface string, rx, tx int64) string {
	return fmt.Sprintf("  %s: %d 1 0 0 0 0 0 0 %d 2 0 0 0 0 0 0\n", iface, rx, tx)
}

func netDevContent(rx, tx int64) string {
	return "Inter-|   Receive                                                |  Transmit\n" +
		" face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed\n" +
		netDevLine("eth0", rx, tx) + netDevLine("wlan0", 7, 8)
}

func writeNetDev(t *testing.T, path string, rx, tx int64) {
	t.Helper()
	if err := os.WriteFile(path, []byte(netDevContent(rx, tx)), 0o644); err != nil {
		t.Fatalf("net_dev: %v", err)
	}
}

func TestNetworkState(t *testing.T) {
	netDev := filepath.Join(t.TempDir(), "net_dev")
	writeNetDev(t, netDev, 1000, 2000)
	opts := netOptions{
		route: "default via 192.168.1.1 dev eth0 proto dhcp src 192.168.1.100 metric 100\n",
		pingOut: map[string]string{
			"192.168.1.1": "PING 192.168.1.1 (192.168.1.1) 56(84) bytes of data.\n" +
				"3 packets transmitted, 3 received, 0% packet loss, time 2001ms\n" +
				"rtt min/avg/max/mdev = 1.100/2.360/3.000/0.100 ms\n",
			"1.1.1.1": "3 packets transmitted, 2 received, 33.3333% packet loss, time 2003ms\n" +
				"rtt min/avg/max/mdev = 10.100/12.340/15.000/1.000 ms\n",
		},
		pingExit:  map[string]int{"192.168.1.1": 0, "1.1.1.1": 1},
		getentOut: "2a02:6b8::feed:0ff  ya.ru\n",
		neigh: "192.168.1.10 dev eth0 lladdr 11:22:33:44:55:66 REACHABLE\n" +
			"192.168.1.2 dev eth0 lladdr 22:33:44:55:66:77 stale\n" +
			"10.0.0.5 dev wlan0 lladdr aa:bb:cc:dd:ee:ff REACHABLE\n" +
			"fe80::1 dev eth0 lladdr aa:bb:cc:dd:ee:ff FAILED\n" +
			"192.168.1.9 dev eth0 FAILED\n" +
			"192.168.1.3 dev eth0 lladdr 33:44:55:66:77:88 DELAY\n" +
			"192.168.1.4 lladdr 55:66:77:88:99:aa REACHABLE\n",
	}
	f := newExtraFixture(t, nil, networkHandler(opts), func(cfg *Config) {
		cfg.ProcNetDev = netDev
	})
	wantClients := []any{
		map[string]any{"ip": "192.168.1.2", "mac": "22:33:44:55:66:77", "state": "STALE", "dev": "eth0"},
		map[string]any{"ip": "192.168.1.3", "mac": "33:44:55:66:77:88", "state": "DELAY", "dev": "eth0"},
		map[string]any{"ip": "192.168.1.10", "mac": "11:22:33:44:55:66", "state": "REACHABLE", "dev": "eth0"},
	}
	resp, body := f.get(t, "/network/status")
	mustStatus(t, resp, body, http.StatusOK)
	assertDoc(t, body, map[string]any{
		"ok": true,
		"gateway": map[string]any{
			"host": "192.168.1.1", "ok": true, "rtt_ms": 2.4, "loss": float64(0),
		},
		"internet": map[string]any{
			"host": "1.1.1.1", "ok": false, "rtt_ms": 12.3, "loss": 33.3333,
		},
		"dns": map[string]any{"host": "ya.ru", "ok": true, "ms": float64(0)},
		"iface": map[string]any{
			"name": "eth0", "rx_mbps": float64(0), "tx_mbps": float64(0),
		},
		"clients": wantClients,
		"count":   float64(3),
	})
	// Проверим argv и таймауты команд.
	if call, ok := findCall(f.runner.Calls(), "ip", "route", "show", "default"); !ok {
		t.Errorf("нет ip route show default")
	} else if call.timeout != 5*time.Second {
		t.Errorf("timeout ip route = %v, ожидалось 5s", call.timeout)
	}
	for _, host := range []string{"192.168.1.1", "1.1.1.1"} {
		if call, ok := findCall(f.runner.Calls(), "ping", "-n", "-c", "3", "-W", "1", host); !ok {
			t.Errorf("нет ping -n -c 3 -W 1 %s", host)
		} else if call.timeout != 8*time.Second {
			t.Errorf("timeout ping = %v, ожидалось 8s", call.timeout)
		}
	}
	if call, ok := findCall(f.runner.Calls(), "getent", "hosts", "ya.ru"); !ok {
		t.Errorf("нет getent hosts ya.ru")
	} else if call.timeout != 5*time.Second {
		t.Errorf("timeout getent = %v, ожидалось 5s", call.timeout)
	}
	if call, ok := findCall(f.runner.Calls(), "ip", "neigh", "show"); !ok {
		t.Errorf("нет ip neigh show")
	} else if call.timeout != 5*time.Second {
		t.Errorf("timeout ip neigh = %v, ожидалось 5s", call.timeout)
	}

	// Второй замер спустя 1.5 с: rx 1 МБ, tx 0.5 МБ → 5.33 / 2.67 Мбит/с.
	f.clock.Advance(1500 * time.Millisecond)
	writeNetDev(t, netDev, 1000+1_000_000, 2000+500_000)
	resp, body = f.get(t, "/network/status")
	mustStatus(t, resp, body, http.StatusOK)
	iface := mustMap(t, decodeBody(t, body)["iface"])
	if iface["rx_mbps"] != 5.33 || iface["tx_mbps"] != 2.67 {
		t.Errorf("iface = %v, ожидалось rx_mbps=5.33 tx_mbps=2.67", iface)
	}

	// Третий замер без паузы: интервал ≤ 1 с → нули, но предыдущий замер
	// обновляется (rx=1501000, tx=752000 в той же точке времени).
	writeNetDev(t, netDev, 1000+1_000_000+500_000, 2000+500_000+250_000)
	resp, body = f.get(t, "/network/status")
	mustStatus(t, resp, body, http.StatusOK)
	iface = mustMap(t, decodeBody(t, body)["iface"])
	if iface["rx_mbps"] != float64(0) || iface["tx_mbps"] != float64(0) {
		t.Errorf("при интервале ≤ 1 с iface = %v, ожидались нули", iface)
	}
	// Следующий замер через 2 с от обновлённой точки: delta rx = 1_000_000
	// за 2 с → 4.0 Мбит/с, tx не изменился → 0.0.
	f.clock.Advance(2 * time.Second)
	writeNetDev(t, netDev, 1000+1_000_000+500_000+1_000_000, 2000+500_000+250_000)
	resp, body = f.get(t, "/network/status")
	mustStatus(t, resp, body, http.StatusOK)
	iface = mustMap(t, decodeBody(t, body)["iface"])
	if iface["rx_mbps"] != float64(4) || iface["tx_mbps"] != float64(0) {
		t.Errorf("iface = %v, ожидалось rx_mbps=4 tx_mbps=0", iface)
	}
}

func TestNetworkDNSTiming(t *testing.T) {
	var f *extraFixture
	f = newExtraFixture(t, nil, networkHandler(netOptions{
		route:     "",
		getentOut: "1.2.3.4 ya.ru\n",
		onGetent:  func() { f.clock.Advance(12 * time.Millisecond) },
	}), func(cfg *Config) {
		cfg.ProcNetDev = filepath.Join(t.TempDir(), "missing")
	})
	resp, body := f.get(t, "/network/status")
	mustStatus(t, resp, body, http.StatusOK)
	doc := decodeBody(t, body)
	if dns := mustMap(t, doc["dns"]); dns["ms"] != float64(12) || dns["ok"] != true || dns["host"] != "ya.ru" {
		t.Errorf("dns = %v, ожидалось ms=12 ok=true", dns)
	}
	if iface := mustMap(t, doc["iface"]); iface["name"] != "" || iface["rx_mbps"] != float64(0) || iface["tx_mbps"] != float64(0) {
		t.Errorf("iface = %v", iface)
	}
}

func TestNetworkRateEdgeCases(t *testing.T) {
	t.Run("счётчик уменьшился → нули, затем снова считает от нового значения", func(t *testing.T) {
		netDev := filepath.Join(t.TempDir(), "net_dev")
		writeNetDev(t, netDev, 5_000_000, 5_000_000)
		f := newExtraFixture(t, nil, networkHandler(netOptions{
			route: "default via 192.168.1.1 dev eth0\n",
		}), func(cfg *Config) {
			cfg.ProcNetDev = netDev
		})
		resp, body := f.get(t, "/network/status")
		mustStatus(t, resp, body, http.StatusOK)
		f.clock.Advance(2 * time.Second)
		writeNetDev(t, netDev, 100, 100)
		resp, body = f.get(t, "/network/status")
		mustStatus(t, resp, body, http.StatusOK)
		if iface := mustMap(t, decodeBody(t, body)["iface"]); iface["rx_mbps"] != float64(0) || iface["tx_mbps"] != float64(0) {
			t.Errorf("после сброса счётчиков iface = %v", iface)
		}
		f.clock.Advance(2 * time.Second)
		// Считает уже от нового значения 100: rx delta 2_000_000 → 8.0,
		// tx delta 4_999_900 → 20.0 (за 2 с).
		writeNetDev(t, netDev, 2_000_100, 5_000_000)
		resp, body = f.get(t, "/network/status")
		mustStatus(t, resp, body, http.StatusOK)
		if iface := mustMap(t, decodeBody(t, body)["iface"]); iface["rx_mbps"] != float64(8) || iface["tx_mbps"] != float64(20) {
			t.Errorf("после роста iface = %v, ожидалось 8/20", iface)
		}
	})

	t.Run("файла /proc/net/dev нет → нули, ok=true", func(t *testing.T) {
		f := newExtraFixture(t, nil, networkHandler(netOptions{
			route: "default via 192.168.1.1 dev eth0\n",
		}), func(cfg *Config) {
			cfg.ProcNetDev = filepath.Join(t.TempDir(), "missing")
		})
		resp, body := f.get(t, "/network/status")
		mustStatus(t, resp, body, http.StatusOK)
		doc := decodeBody(t, body)
		if iface := mustMap(t, doc["iface"]); iface["name"] != "eth0" || iface["rx_mbps"] != float64(0) || iface["tx_mbps"] != float64(0) {
			t.Errorf("iface = %v", iface)
		}
	})

	t.Run("битый /proc/net/dev → нули, ok=true", func(t *testing.T) {
		netDev := filepath.Join(t.TempDir(), "net_dev")
		if err := os.WriteFile(netDev, []byte("  eth0: abc 1 0 0 0 0 0 0 5\n"), 0o644); err != nil {
			t.Fatalf("net_dev: %v", err)
		}
		f := newExtraFixture(t, nil, networkHandler(netOptions{
			route: "default via 192.168.1.1 dev eth0\n",
		}), func(cfg *Config) {
			cfg.ProcNetDev = netDev
		})
		resp, body := f.get(t, "/network/status")
		mustStatus(t, resp, body, http.StatusOK)
		if iface := mustMap(t, decodeBody(t, body)["iface"]); iface["rx_mbps"] != float64(0) || iface["tx_mbps"] != float64(0) {
			t.Errorf("iface = %v", iface)
		}
	})

	t.Run("интерфейса нет в /proc/net/dev → нули", func(t *testing.T) {
		netDev := filepath.Join(t.TempDir(), "net_dev")
		if err := os.WriteFile(netDev, []byte(netDevLine("wlan0", 100, 200)), 0o644); err != nil {
			t.Fatalf("net_dev: %v", err)
		}
		f := newExtraFixture(t, nil, networkHandler(netOptions{
			route: "default via 192.168.1.1 dev eth0\n",
		}), func(cfg *Config) {
			cfg.ProcNetDev = netDev
		})
		resp, body := f.get(t, "/network/status")
		mustStatus(t, resp, body, http.StatusOK)
		if iface := mustMap(t, decodeBody(t, body)["iface"]); iface["rx_mbps"] != float64(0) || iface["tx_mbps"] != float64(0) {
			t.Errorf("iface = %v", iface)
		}
	})
}

func TestNetworkDefaultsAndPingEdges(t *testing.T) {
	t.Run("нет default-маршрута → шлюз 192.168.1.1, iface пуст, клиенты без фильтра", func(t *testing.T) {
		f := newExtraFixture(t, nil, networkHandler(netOptions{
			route: "",
			pingOut: map[string]string{
				"192.168.1.1": "3 packets transmitted, 3 received, 0% packet loss, time 2001ms\n",
			},
			neigh: "192.168.1.7 dev eth0 lladdr aa:bb:cc:dd:ee:ff REACHABLE\n" +
				"192.168.1.8 lladdr 11:22:33:44:55:66 STALE\n",
		}), func(cfg *Config) {
			cfg.ProcNetDev = filepath.Join(t.TempDir(), "missing")
		})
		resp, body := f.get(t, "/network/status")
		mustStatus(t, resp, body, http.StatusOK)
		doc := decodeBody(t, body)
		gateway := mustMap(t, doc["gateway"])
		if gateway["host"] != "192.168.1.1" || gateway["ok"] != true || gateway["rtt_ms"] != nil || gateway["loss"] != float64(0) {
			t.Errorf("gateway = %v", gateway)
		}
		if iface := mustMap(t, doc["iface"]); iface["name"] != "" {
			t.Errorf("iface = %v", iface)
		}
		clients := mustList(t, doc["clients"])
		if len(clients) != 2 {
			t.Fatalf("clients = %v, ожидалось 2", clients)
		}
		if c := mustMap(t, clients[0]); c["ip"] != "192.168.1.7" || c["dev"] != "eth0" || c["state"] != "REACHABLE" {
			t.Errorf("clients[0] = %v", c)
		}
		if c := mustMap(t, clients[1]); c["ip"] != "192.168.1.8" || c["dev"] != "" || c["mac"] != "11:22:33:44:55:66" {
			t.Errorf("clients[1] = %v", c)
		}
		if doc["count"] != float64(2) {
			t.Errorf("count = %v", doc["count"])
		}
	})

	t.Run("нестандартный шлюз и интерфейс", func(t *testing.T) {
		f := newExtraFixture(t, nil, networkHandler(netOptions{
			route: "default via 10.0.0.1 dev wlan0 proto dhcp metric 600\n",
		}), func(cfg *Config) {
			cfg.ProcNetDev = filepath.Join(t.TempDir(), "missing")
		})
		resp, body := f.get(t, "/network/status")
		mustStatus(t, resp, body, http.StatusOK)
		doc := decodeBody(t, body)
		if g := mustMap(t, doc["gateway"]); g["host"] != "10.0.0.1" || g["ok"] != false {
			t.Errorf("gateway = %v", g)
		}
		if iface := mustMap(t, doc["iface"]); iface["name"] != "wlan0" {
			t.Errorf("iface = %v", iface)
		}
	})

	t.Run("ping недоступен и 100% потерь", func(t *testing.T) {
		f := newExtraFixture(t, nil, networkHandler(netOptions{
			route: "default via 192.168.1.1 dev eth0\n",
			pingOut: map[string]string{
				"192.168.1.1": "ping: connect: Network is unreachable\n",
				"1.1.1.1":     "3 packets transmitted, 0 received, 100% packet loss, time 2003ms\n",
			},
			pingExit: map[string]int{"192.168.1.1": 2, "1.1.1.1": 1},
		}), func(cfg *Config) {
			cfg.ProcNetDev = filepath.Join(t.TempDir(), "missing")
		})
		resp, body := f.get(t, "/network/status")
		mustStatus(t, resp, body, http.StatusOK)
		doc := decodeBody(t, body)
		assertMap(t, mustMap(t, doc["gateway"]), map[string]any{
			"host": "192.168.1.1", "ok": false, "rtt_ms": nil, "loss": nil,
		})
		assertMap(t, mustMap(t, doc["internet"]), map[string]any{
			"host": "1.1.1.1", "ok": false, "rtt_ms": nil, "loss": float64(100),
		})
	})

	t.Run("getent: ошибка и пустой вывод → dns.ok=false", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			opts netOptions
		}{
			{"exit 2", netOptions{getentExit: 2}},
			{"пустой вывод", netOptions{getentOut: "   \n"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				opts := tc.opts
				opts.route = "default via 192.168.1.1 dev eth0\n"
				f := newExtraFixture(t, nil, networkHandler(opts), func(cfg *Config) {
					cfg.ProcNetDev = filepath.Join(t.TempDir(), "missing")
				})
				resp, body := f.get(t, "/network/status")
				mustStatus(t, resp, body, http.StatusOK)
				if dns := mustMap(t, decodeBody(t, body)["dns"]); dns["ok"] != false || dns["host"] != "ya.ru" {
					t.Errorf("dns = %v", dns)
				}
			})
		}
	})

	t.Run("ip neigh: dev последним токеном → 500 (IndexError в Python)", func(t *testing.T) {
		f := newExtraFixture(t, nil, networkHandler(netOptions{
			route: "default via 192.168.1.1 dev eth0\n",
			neigh: "192.168.1.5 lladdr aa:bb:cc:dd:ee:ff dev\n",
		}), func(cfg *Config) {
			cfg.ProcNetDev = filepath.Join(t.TempDir(), "missing")
		})
		resp, body := f.get(t, "/network/status")
		mustStatus(t, resp, body, http.StatusInternalServerError)
		assertDoc(t, body, map[string]any{"error": "internal error"})
	})

	t.Run("ip neigh: IP не разбирается в числа → 500 (ValueError в Python)", func(t *testing.T) {
		f := newExtraFixture(t, nil, networkHandler(netOptions{
			route: "default via 192.168.1.1 dev eth0\n",
			neigh: "host.local dev eth0 lladdr aa:bb:cc:dd:ee:ff REACHABLE\n",
		}), func(cfg *Config) {
			cfg.ProcNetDev = filepath.Join(t.TempDir(), "missing")
		})
		resp, body := f.get(t, "/network/status")
		mustStatus(t, resp, body, http.StatusInternalServerError)
		assertDoc(t, body, map[string]any{"error": "internal error"})
	})
}

// assertMap — сравнение вложенного объекта целиком (без учёта порядка ключей).
func assertMap(t *testing.T, got map[string]any, want map[string]any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("объект не совпал:\n got: %v\nwant: %v", got, want)
	}
}

// ---------------------------------------------------------------- pyRound

func TestPyRound(t *testing.T) {
	cases := []struct {
		x      float64
		digits int
		want   float64
	}{
		{2.36, 1, 2.4},
		{12.34, 1, 12.3},
		{1.25, 1, 1.2},
		{1.35, 1, 1.4},
		{-1.25, 1, -1.2},
		{-1.35, 1, -1.4},
		{2.675, 2, 2.67},
		{1.005, 2, 1.0},
		{0.15, 1, 0.1},
		{0.05, 1, 0.1},
		{5.333333333333333, 2, 5.33},
		{2.6666666666666665, 2, 2.67},
		{0, 1, 0},
		{-2.5, 0, -2},
		{2.5, 0, 2},
	}
	for _, tc := range cases {
		if got := pyRound(tc.x, tc.digits); got != tc.want {
			t.Errorf("pyRound(%v, %d) = %v, ожидалось %v", tc.x, tc.digits, got, tc.want)
		}
	}
}
