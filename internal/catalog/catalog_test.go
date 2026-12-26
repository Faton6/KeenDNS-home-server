package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Faton6/home-lab/internal/jsonx"
	"github.com/Faton6/home-lab/internal/runx"
)

// Фикстура lab-bridge/test_catalog.py: каталог self-host, ss -H -ltn, docker ps.
const (
	testAppsJSON  = `{"apps": [{"id": "ntfy", "name": "ntfy", "category": "Test", "port": 2586, "inputs": []}, {"id": "immich", "name": "immich", "category": "Test", "port": 2283, "inputs": []}, {"id": "navidrome", "name": "navidrome", "category": "Test", "port": 4533, "inputs": []}, {"id": "portainer", "name": "portainer", "category": "Test", "port": 9000, "inputs": []}]}`
	testSSOut     = "LISTEN 0 1 0.0.0.0:5083 0.0.0.0:*\n"
	testDockerOut = "immich_server\trunning\t0.0.0.0:5083->2283/tcp, :::5083->2283/tcp\nnavidrome\trunning\t4533/tcp"
	testStatusOut = `{"apps": []}`
	testEventsOut = `{"event":"run.end"}`

	testNotConfirmed = "Установка не подтверждена. На сервере выполните self-host debug ntfy."
	testNotChecked   = "Не удалось проверить результат. Обновите список перед повтором."
	testRepeat       = "Повторите проверку перед установкой."
	testChanged      = "Условия изменились. Повторите проверку."
	testPortBusy     = "Порт не опубликован или изменился. Обновите доску."
)

// fakeRun — порт invoke()/run() из test_catalog.py: отвечает по имени команды
// и записывает argv с таймаутами.
type fakeRun struct {
	mu sync.Mutex

	appsJSON string
	appsExit int

	ssOut  string
	ssExit int

	dockerOut  string
	dockerExit int

	statusOut  string
	statusErr  string
	statusExit int

	eventsOut  string
	eventsExit int

	installOut  string
	installErr  string
	installExit int

	calls      [][]string
	timeouts   []time.Duration
	unexpected []string
}

var _ runx.Runner = (*fakeRun)(nil)

func newFakeRun() *fakeRun {
	return &fakeRun{
		appsJSON:  testAppsJSON,
		ssOut:     testSSOut,
		dockerOut: testDockerOut,
		statusOut: testStatusOut,
		eventsOut: testEventsOut,
	}
}

func (f *fakeRun) Run(_ context.Context, timeout time.Duration, name string, args ...string) (int, string, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, append([]string{name}, args...))
	f.timeouts = append(f.timeouts, timeout)
	switch {
	case strings.HasSuffix(name, "/ss"):
		return f.ssExit, f.ssOut, ""
	case strings.HasSuffix(name, "/docker"):
		return f.dockerExit, f.dockerOut, ""
	}
	if len(args) > 0 {
		switch args[0] {
		case "apps":
			return f.appsExit, f.appsJSON, ""
		case "status":
			return f.statusExit, f.statusOut, f.statusErr
		case "doctor":
			return f.eventsExit, f.eventsOut, ""
		case "install":
			return f.installExit, f.installOut, f.installErr
		}
	}
	f.unexpected = append(f.unexpected, strings.Join(append([]string{name}, args...), " "))
	return 1, "", "unexpected"
}

// newTestService — сервис с фейковым Runner (аналог patch c.invoke в
// test_catalog.py) и каталогом состояния в t.TempDir(); bind порта не делается.
func newTestService(t *testing.T) (*Service, *fakeRun) {
	t.Helper()
	fake := newFakeRun()
	svc, err := New(Config{Run: fake, Home: t.TempDir()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	svc.bindPort = func(int) error { return nil }
	return svc, fake
}

func mustBody(t *testing.T, raw string) any {
	t.Helper()
	value, err := decodeOrderedJSON([]byte(raw))
	if err != nil {
		t.Fatalf("decodeOrderedJSON(%s): %v", raw, err)
	}
	return value
}

// jsonBody — тело запроса так, как его увидит сервер: JSON → разбор.
func jsonBody(t *testing.T, payload any) any {
	t.Helper()
	raw, err := jsonx.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return mustBody(t, string(raw))
}

func marshalText(t *testing.T, v any) string {
	t.Helper()
	raw, err := jsonx.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(raw)
}

func rejectedMessage(t *testing.T, err error) string {
	t.Helper()
	if err == nil {
		t.Fatal("ожидался отказ (409), получено nil")
	}
	var rej *rejectedError
	if !errors.As(err, &rej) {
		t.Fatalf("ожидался отказ (409), получено: %v", err)
	}
	return rej.msg
}

func objField(t *testing.T, v any, key string) any {
	t.Helper()
	obj, ok := asObj(v)
	if !ok {
		t.Fatalf("ожидался объект, получено %T", v)
	}
	value, ok := obj.get(key)
	if !ok {
		t.Fatalf("в объекте нет ключа %q", key)
	}
	return value
}

func rowByID(t *testing.T, snap snapshotResponse, id string) row {
	t.Helper()
	for _, r := range snap.Apps {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("в снимке нет приложения %q", id)
	return row{}
}

// TestInventory — test_inventory: порт immich из docker ps (0.0.0.0:5083->2283),
// navidrome без публикации → 0, portainer (SPECIAL) → manual, published()
// игнорирует 127.0.0.1 и udp.
func TestInventory(t *testing.T) {
	svc, _ := newTestService(t)
	snap, err := svc.snapshot()
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	state := map[string]row{}
	for _, r := range snap.Apps {
		state[r.ID] = r
	}
	if got := state["immich"].Port; got != 5083 {
		t.Errorf("immich.port = %d, ожидалось 5083", got)
	}
	if got := state["navidrome"].Port; got != 0 {
		t.Errorf("navidrome.port = %d, ожидалось 0", got)
	}
	if got := state["portainer"].Mode; got != "manual" {
		t.Errorf("portainer.mode = %q, ожидалось manual", got)
	}
	if got := published("127.0.0.1:8080->80/tcp, 0.0.0.0:80->80/udp"); len(got) != 0 {
		t.Errorf("published(127.0.0.1/udp) = %v, ожидалось {}", got)
	}

	// Дополнительно: строки снимка как в snapshot() catalog.py.
	if state["immich"].Mode != "installed" || state["immich"].State != "running" {
		t.Errorf("immich = %+v", state["immich"])
	}
	if got, ok := jsonIntOnly(state["immich"].Default); !ok || got != 2283 {
		t.Errorf("immich.default = %#v, ожидалось 2283", state["immich"].Default)
	}
	if state["immich"].DNS != "immich.kesha6.netcraze.pro" || state["immich"].URL != "https://immich.kesha6.netcraze.pro" {
		t.Errorf("immich dns/url = %q/%q", state["immich"].DNS, state["immich"].URL)
	}
	if state["immich"].PortText != "5083" || state["immich"].Busy || state["immich"].Changed {
		t.Errorf("immich portText/busy/changed = %q/%v/%v", state["immich"].PortText, state["immich"].Busy, state["immich"].Changed)
	}
	if state["navidrome"].URL != "" || state["navidrome"].DNS != "navidrome.kesha6.netcraze.pro" {
		t.Errorf("navidrome dns/url = %q/%q", state["navidrome"].DNS, state["navidrome"].URL)
	}
	if state["ntfy"].Mode != "available" || state["ntfy"].URL != "" || state["ntfy"].State != nil {
		t.Errorf("ntfy = %+v", state["ntfy"])
	}
	if got, ok := jsonIntOnly(state["ntfy"].Default); !ok || got != 2586 {
		t.Errorf("ntfy.default = %#v, ожидалось 2586", state["ntfy"].Default)
	}
	ids := make([]string, 0, len(snap.Apps))
	for _, r := range snap.Apps {
		ids = append(ids, r.ID)
	}
	if want := []string{"immich", "navidrome", "ntfy", "portainer"}; !slices.Equal(ids, want) {
		t.Errorf("порядок строк = %v, ожидалось %v", ids, want)
	}
	if len(snap.Choices) != 4 || snap.Choices[0] != (choice{Value: "immich", Label: "immich · Test"}) {
		t.Errorf("choices = %+v", snap.Choices)
	}
	if snap.IP != "192.168.1.100" || snap.Zone != "kesha6.netcraze.pro" {
		t.Errorf("ip/zone = %q/%q", snap.IP, snap.Zone)
	}
	if snap.Job != nil || snap.Plan != nil {
		t.Errorf("job/plan = %#v/%#v, ожидалось nil", snap.Job, snap.Plan)
	}
	if snap.Count != 4 || snap.Total != 2 || snap.Available != 1 {
		t.Errorf("count/total/available = %d/%d/%d, ожидалось 4/2/1", snap.Count, snap.Total, snap.Available)
	}
}

// TestPublished — published() без lookbehind: таблица сверена с Python
// (re.findall(r"(?<![\d.])([\d.]+):(\d+)->(\d+)/tcp", ports)).
func TestPublished(t *testing.T) {
	cases := []struct {
		ports string
		want  map[int]int
	}{
		{"", map[int]int{}},
		{"4533/tcp", map[int]int{}},
		{"0.0.0.0:5083->2283/tcp, :::5083->2283/tcp", map[int]int{5083: 2283}},
		{"192.168.1.100:8080->80/tcp", map[int]int{8080: 80}},
		{"127.0.0.1:8080->80/tcp", map[int]int{}},
		{"127.0.0.1:8080->80/tcp, 0.0.0.0:80->80/udp", map[int]int{}},
		{"0.0.0.0:80->80/udp", map[int]int{}},
		{"127.0.0.1:8080->80/tcp, 0.0.0.0:8081->81/tcp", map[int]int{8081: 81}},
		{"0.0.0.0:5083->2283/tcp, 0.0.0.0:5084->2283/tcp", map[int]int{5083: 2283, 5084: 2283}},
		{".0.0.0:5083->2283/tcp", map[int]int{}},
		{"0.0.0.0:5083->2283/tcp, 0.0.0.0:5083->9999/tcp", map[int]int{5083: 9999}},
		{"10.0.0.0:5083->2283/tcp", map[int]int{}},
		{"000.0.0.0:5083->2283/tcp", map[int]int{}},
		{"x0.0.0.0:5083->2283/tcp", map[int]int{5083: 2283}},
		{"0.0.0.0:5083->2283/tcp, 0.0.0.0:5084->2283/udp", map[int]int{5083: 2283}},
	}
	for _, tc := range cases {
		if got := published(tc.ports); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("published(%q) = %v, ожидалось %v", tc.ports, got, tc.want)
		}
	}
}

// TestListeningParsesSS — listening(): слушающие адреса LAN, *, 0.0.0.0, [::];
// ошибка ss → «port inventory unavailable».
func TestListeningParsesSS(t *testing.T) {
	svc, fake := newTestService(t)
	fake.ssOut = strings.Join([]string{
		"LISTEN 0 4096 0.0.0.0:5083 0.0.0.0:*",
		"LISTEN 0 4096 [::]:8080 [::]:*",
		"LISTEN 0 4096 192.168.1.100:20128 0.0.0.0:*",
		"LISTEN 0 4096 *:80 *:*",
		"LISTEN 0 4096 127.0.0.1:9000 0.0.0.0:*",
		"LISTEN 0 4096 10.0.0.5:53 0.0.0.0:*",
	}, "\n") + "\n"
	bound, err := svc.listening()
	if err != nil {
		t.Fatalf("listening: %v", err)
	}
	want := map[int]bool{5083: true, 8080: true, 20128: true, 80: true}
	if !reflect.DeepEqual(bound, want) {
		t.Errorf("bound = %v, ожидалось %v", bound, want)
	}
	fake.ssExit = 1
	if _, err := svc.listening(); err == nil {
		t.Error("ожидалась ошибка port inventory unavailable")
	}
	if _, err := svc.snapshot(); err == nil {
		t.Error("ожидалась ошибка snapshot при сбое ss (503)")
	}
}

// TestInstalledStatusQuirks — status --json: «no project yet» при exit≠0 —
// пустой список; прочие ошибки, docker_error и сбой docker ps — ошибка (503).
func TestInstalledStatusQuirks(t *testing.T) {
	svc, fake := newTestService(t)
	fake.statusExit = 1
	fake.statusErr = "Error: no project yet\n"
	apps, err := svc.installed(map[int]bool{})
	if err != nil {
		t.Fatalf("no project yet: %v", err)
	}
	if len(apps) != 2 { // immich и navidrome из docker ps
		t.Errorf("installed = %v, ожидалось 2 внешних приложения", apps)
	}
	fake.statusErr = "boom"
	if _, err := svc.installed(map[int]bool{}); err == nil {
		t.Error("ожидалась ошибка status unavailable")
	}
	fake.statusExit = 0
	fake.statusErr = ""
	fake.statusOut = `{"docker_error": "daemon down"}`
	if _, err := svc.installed(map[int]bool{}); err == nil {
		t.Error("ожидалась ошибка docker unavailable (docker_error)")
	}
	fake.statusOut = testStatusOut
	fake.dockerExit = 1
	if _, err := svc.installed(map[int]bool{}); err == nil {
		t.Error("ожидалась ошибка docker unavailable (docker ps)")
	}
}

// TestDNSDraftAndStaleBinding — test_dns_draft_and_stale_binding: черновик
// скрывает ссылку, active показывает, смена порта публикации → changed и
// ссылка скрыта, повторный active → отказ.
func TestDNSDraftAndStaleBinding(t *testing.T) {
	svc, fake := newTestService(t)
	mapping := func(active bool) any {
		return jsonBody(t, map[string]any{"id": "immich", "dns": "Photos", "port": 5083, "active": active})
	}
	res, err := svc.operation("/domain", mapping(false))
	if err != nil {
		t.Fatalf("/domain draft: %v", err)
	}
	if got := marshalText(t, res); got != `{"dns":"photos.kesha6.netcraze.pro","port":5083,"active":false}` {
		t.Errorf("/domain draft = %s", got)
	}
	// Файл состояния: INITIAL в порядке catalog.py + immich на своей позиции.
	wantFile := `{"homarr":{"dns":"kesha.kesha6.netcraze.pro","port":7575,"active":true},` +
		`"immich":{"dns":"photos.kesha6.netcraze.pro","port":5083,"active":false},` +
		`"nextcloud":{"dns":"nextcloud.kesha6.netcraze.pro","port":8080,"active":true},` +
		`"contur":{"dns":"contur.kesha6.netcraze.pro","port":8787,"active":true}}`
	raw, err := os.ReadFile(filepath.Join(svc.home, "catalog-domains.json"))
	if err != nil {
		t.Fatalf("catalog-domains.json: %v", err)
	}
	if string(raw) != wantFile {
		t.Errorf("catalog-domains.json = %s\nожидалось %s", raw, wantFile)
	}
	if _, err := os.Stat(filepath.Join(svc.home, "catalog-domains.tmp")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("временный файл catalog-domains.tmp остался: %v", err)
	}

	rowNow := func() row {
		t.Helper()
		snap, err := svc.snapshot()
		if err != nil {
			t.Fatalf("snapshot: %v", err)
		}
		return rowByID(t, snap, "immich")
	}
	if got := rowNow().URL; got != "" {
		t.Errorf("черновик: url = %q, ожидалось пусто", got)
	}
	if _, err := svc.operation("/domain", mapping(true)); err != nil {
		t.Fatalf("/domain active: %v", err)
	}
	if got := rowNow().URL; got != "https://photos."+zone {
		t.Errorf("active: url = %q", got)
	}
	fake.dockerOut = strings.ReplaceAll(fake.dockerOut, "5083", "5500")
	r := rowNow()
	if !r.Changed {
		t.Error("после смены порта: changed = false, ожидалось true")
	}
	if r.URL != "" {
		t.Errorf("после смены порта: url = %q, ожидалось пусто", r.URL)
	}
	_, err = svc.operation("/domain", mapping(true))
	if msg := rejectedMessage(t, err); msg != testPortBusy {
		t.Errorf("повторный active: %q, ожидалось %q", msg, testPortBusy)
	}
}

// TestDomainRejections — test_domain_rejections: недопустимые метки, занятое
// имя (kesha у homarr), active без опубликованного порта.
func TestDomainRejections(t *testing.T) {
	svc, _ := newTestService(t)
	labelMsg := "Введите поддомен или полное имя в зоне " + zone
	for _, dns := range []string{"bad.xyz", "evil/x", "-one", "kesha", "bad@" + zone, "<img>"} {
		body := jsonBody(t, map[string]any{"id": "ntfy", "port": 0, "dns": dns, "active": false})
		_, err := svc.operation("/domain", body)
		want := labelMsg
		if dns == "kesha" {
			want = "Имя уже используется другим приложением."
		}
		if msg := rejectedMessage(t, err); msg != want {
			t.Errorf("dns %q: %q, ожидалось %q", dns, msg, want)
		}
	}
	body := jsonBody(t, map[string]any{"id": "navidrome", "port": 0, "dns": "music", "active": true})
	_, err := svc.operation("/domain", body)
	if msg := rejectedMessage(t, err); msg != testPortBusy {
		t.Errorf("navidrome active без порта: %q, ожидалось %q", msg, testPortBusy)
	}
}

// TestDomainLabelRules — метка поддомена: нижний регистр, короткое имя или
// полное в зоне ZONE, [a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])? (границы 1/63/64).
func TestDomainLabelRules(t *testing.T) {
	cases := []struct {
		dns    string
		label  string // пусто → отказ
		reason string
	}{
		{"music", "music", ""},
		{"Music", "music", ""},
		{"music." + zone, "music", ""},
		{"MUSIC." + strings.ToUpper(zone), "music", ""},
		{"  Photos  ", "photos", ""},
		{"a", "a", ""},
		{"a-b", "a-b", ""},
		{strings.Repeat("a", 63), strings.Repeat("a", 63), ""},
		{"music.", "", "label"},
		{strings.Repeat("a", 64), "", "label"},
		{"a-", "", "label"},
		{"-a", "", "label"},
		{"music..x", "", "label"},
	}
	for _, tc := range cases {
		svc, _ := newTestService(t)
		body := jsonBody(t, map[string]any{"id": "ntfy", "port": 0, "dns": tc.dns, "active": false})
		res, err := svc.operation("/domain", body)
		if tc.label == "" {
			want := "Введите поддомен или полное имя в зоне " + zone
			if msg := rejectedMessage(t, err); msg != want {
				t.Errorf("dns %q: %q, ожидалось %q", tc.dns, msg, want)
			}
			continue
		}
		if err != nil {
			t.Errorf("dns %q: неожиданная ошибка: %v", tc.dns, err)
			continue
		}
		if got := objField(t, res, "dns"); got != tc.label+"."+zone {
			t.Errorf("dns %q → %q, ожидалось %q", tc.dns, got, tc.label+"."+zone)
		}
	}
}

// TestUnsafeDuplicateAndConflict — test_unsafe_duplicate_and_conflict: уже
// установленное приложение, SPECIAL, чужой id, порт вне диапазона, занятый
// порт (bind 0.0.0.0:port → OSError).
func TestUnsafeDuplicateAndConflict(t *testing.T) {
	svc, _ := newTestService(t)
	cases := []struct {
		id   any
		port any
		want string
	}{
		{"immich", json.Number("2283"), "Приложение уже есть на сервере."},
		{"portainer", json.Number("9000"), "Для приложения нужна отдельная настройка."},
		{"bad;id", json.Number("10000"), "Для приложения нужна отдельная настройка."},
		{"ntfy", json.Number("80"), "Укажите порт от 1024 до 65535."},
	}
	for _, tc := range cases {
		_, err := svc.examine(tc.id, tc.port)
		if msg := rejectedMessage(t, err); msg != tc.want {
			t.Errorf("examine(%v, %v) = %q, ожидалось %q", tc.id, tc.port, msg, tc.want)
		}
	}
	svc.bindPort = func(int) error { return errors.New("bind: address already in use") }
	_, err := svc.examine("ntfy", json.Number("12586"))
	if msg := rejectedMessage(t, err); msg != "Порт 12586 занят. Выберите другой." {
		t.Errorf("занятый порт: %q", msg)
	}
}

// TestExaminePortValidation — type(port) is not int: bool, строка, float,
// None, список, отрицательное число и выход за 1024..65535.
func TestExaminePortValidation(t *testing.T) {
	ports := []any{
		json.Number("80"), json.Number("65536"), json.Number("12586.5"), json.Number("1e3"),
		json.Number("-5"), "12586", true, nil, []any{},
	}
	for _, port := range ports {
		svc, _ := newTestService(t)
		_, err := svc.examine("ntfy", port)
		if msg := rejectedMessage(t, err); msg != "Укажите порт от 1024 до 65535." {
			t.Errorf("порт %#v: %q, ожидалось сообщение о диапазоне", port, msg)
		}
	}
}

// TestExamineDoctorAndBind — examine(): argv doctor с --set (порт отличается
// от порта каталога) и без него (совпадает), таймаут 40 с, границы 1024/65535.
func TestExamineDoctorAndBind(t *testing.T) {
	svc, fake := newTestService(t)
	warnings, err := svc.examine("ntfy", json.Number("2586")) // = порт каталога → без --set
	if err != nil {
		t.Fatalf("examine(ntfy, 2586): %v", err)
	}
	if len(warnings) != 0 {
		t.Errorf("warnings = %v, ожидалось пусто", warnings)
	}
	if got, want := lastCall(fake, "doctor"), []string{svc.cli, "doctor", "ntfy", "--json"}; !slices.Equal(got, want) {
		t.Errorf("argv doctor = %v, ожидалось %v", got, want)
	}
	if got := lastTimeout(fake, "doctor"); got != 40*time.Second {
		t.Errorf("таймаут doctor = %v, ожидалось 40s", got)
	}
	for _, port := range []string{"1024", "65535"} {
		svc, fake := newTestService(t)
		if _, err := svc.examine("ntfy", json.Number(port)); err != nil {
			t.Errorf("порт %s: %v", port, err)
		}
		if got, want := lastCall(fake, "doctor"), []string{svc.cli, "doctor", "ntfy", "--set", "ntfy.port=" + port, "--json"}; !slices.Equal(got, want) {
			t.Errorf("argv doctor для %s = %v, ожидалось %v", port, got, want)
		}
	}
	for _, port := range []string{"1023", "65536"} {
		svc, _ := newTestService(t)
		_, err := svc.examine("ntfy", json.Number(port))
		if msg := rejectedMessage(t, err); msg != "Укажите порт от 1024 до 65535." {
			t.Errorf("порт %s: %q", port, msg)
		}
	}
}

func lastCall(fake *fakeRun, sub string) []string {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	for i := len(fake.calls) - 1; i >= 0; i-- {
		call := fake.calls[i]
		if len(call) > 1 && call[1] == sub {
			return call
		}
	}
	return nil
}

func lastTimeout(fake *fakeRun, sub string) time.Duration {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	for i := len(fake.calls) - 1; i >= 0; i-- {
		call := fake.calls[i]
		if len(call) > 1 && call[1] == sub {
			return fake.timeouts[i]
		}
	}
	return 0
}

func planFrom(t *testing.T, svc *Service) plan {
	t.Helper()
	payload, err := svc.operation("/plan", mustBody(t, `{"id": "ntfy", "port": 12586}`))
	if err != nil {
		t.Fatalf("/plan: %v", err)
	}
	p, ok := payload.(plan)
	if !ok {
		t.Fatalf("/plan: тип %T", payload)
	}
	return p
}

// installBody собирает тело /install из плана: dict(plan, confirm=True, **extra).
func installBody(p plan, mutate func(o *orderedObj)) any {
	o := newObj()
	o.set("revision", json.Number(strconv.FormatUint(p.Revision, 10)))
	o.set("id", p.ID)
	o.set("port", json.Number(strconv.Itoa(p.Port)))
	o.set("warnings", []any{})
	o.set("confirm", true)
	if mutate != nil {
		mutate(o)
	}
	return o
}

// TestSnapshotDefaultDNSFromID — default dns в snapshot(): catalog.py берёт
// имя из ключа APPS/LOCAL (id) — f"{name}.{ZONE}", а не display name.
// Сверка T31 поймала: Go подставлял item["name"] (Vaultwarden/OmniRoute
// вместо vaultwarden/omni).
func TestSnapshotDefaultDNSFromID(t *testing.T) {
	fake := newFakeRun()
	fake.appsJSON = `{"apps": [{"id": "vaultwarden", "name": "Vaultwarden", "category": "Security", "port": 8222, "inputs": []}]}`
	fake.ssOut = testSSOut + "LISTEN 0 1 [::]:20128 [::]:*\n"
	svc, err := New(Config{Run: fake, Home: t.TempDir()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	svc.bindPort = func(int) error { return nil }
	snap, err := svc.snapshot()
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if got := rowByID(t, snap, "vaultwarden").DNS; got != "vaultwarden."+zone {
		t.Errorf("vaultwarden.dns = %v, ожидалось vaultwarden.%s (id, не display name)", got, zone)
	}
	omni := rowByID(t, snap, "omni")
	if omni.DNS != "omni."+zone {
		t.Errorf("omni.dns = %v, ожидалось omni.%s", omni.DNS, zone)
	}
	if omni.Name != "OmniRoute" {
		t.Errorf("omni.name = %q, ожидалось OmniRoute", omni.Name)
	}
}

// TestReplayExpiryAndChanges — test_replay_expiry_and_changes: план привязан к
// id/port, требует confirm=True, живёт 300 с, используется один раз; изменившиеся
// условия (warnings doctor) → отказ.
func TestReplayExpiryAndChanges(t *testing.T) {
	svc, fake := newTestService(t)
	cases := []struct {
		name   string
		mutate func(o *orderedObj)
	}{
		{"чужой id", func(o *orderedObj) { o.set("id", "other") }},
		{"другой порт", func(o *orderedObj) { o.set("port", json.Number("12587")) }},
		{"confirm false", func(o *orderedObj) { o.set("confirm", false) }},
	}
	for _, tc := range cases {
		p := planFrom(t, svc)
		_, err := svc.operation("/install", installBody(p, tc.mutate))
		if msg := rejectedMessage(t, err); msg != testRepeat {
			t.Errorf("%s: %q, ожидалось %q", tc.name, msg, testRepeat)
		}
	}

	// Просроченный план: монотонное время ушло на 10 минут вперёд (300 с TTL).
	p := planFrom(t, svc)
	base := time.Now()
	svc.mono = func() time.Time { return base.Add(10 * time.Minute) }
	_, err := svc.operation("/install", installBody(p, nil))
	if msg := rejectedMessage(t, err); msg != testRepeat {
		t.Errorf("просроченный план: %q, ожидалось %q", msg, testRepeat)
	}
	svc.mono = time.Now

	// Условия изменились: doctor после плана выдал step.warn.
	p = planFrom(t, svc)
	fake.eventsOut = `{"event":"step.warn","msg":"something changed"}` + "\n" + testEventsOut
	_, err = svc.operation("/install", installBody(p, nil))
	if msg := rejectedMessage(t, err); msg != testChanged {
		t.Errorf("изменившиеся условия: %q, ожидалось %q", msg, testChanged)
	}
}

// TestPlanClearsPendingOnBadBody — catalog.py очищает PLANS до чтения
// body["id"]/body["port"]: неудачный /plan (не объект, без id или port)
// сбрасывает прежний pending-план, это видно в snapshot().plan.
func TestPlanClearsPendingOnBadBody(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"не объект", `[]`},
		{"без id", `{"port": 12586}`},
		{"без port", `{"id": "ntfy"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, _ := newTestService(t)
			_ = planFrom(t, svc)
			if _, err := svc.operation("/plan", mustBody(t, tc.body)); err == nil {
				t.Fatal("ожидалась ошибка /plan")
			}
			snap, err := svc.snapshot()
			if err != nil {
				t.Fatalf("snapshot: %v", err)
			}
			if snap.Plan != nil {
				t.Errorf("snapshot().plan после неудачного /plan = %#v, ожидался nil (PLANS.clear() до чтения тела)", snap.Plan)
			}
		})
	}
}

// TestInstallOnce — test_install_once: снимок показывает pending-план,
// /install запускает ровно один установщик (name, port), install() пишет
// done и вызывает self-host install --exposure lan --set ntfy.port=12586
// --json --yes (таймаут 1800 с), повторный /install с тем же планом → отказ.
func TestInstallOnce(t *testing.T) {
	svc, fake := newTestService(t)
	p := planFrom(t, svc)
	snap, err := svc.snapshot()
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if !reflect.DeepEqual(snap.Plan, p) {
		t.Errorf("snapshot().plan = %#v, ожидался план %#v", snap.Plan, p)
	}

	type spawn struct {
		name string
		port int
	}
	var spawns []spawn
	svc.goInstall = func(name string, port int) { spawns = append(spawns, spawn{name, port}) }
	res, err := svc.operation("/install", installBody(p, nil))
	if err != nil {
		t.Fatalf("/install: %v", err)
	}
	if len(spawns) != 1 || spawns[0] != (spawn{"ntfy", 12586}) {
		t.Fatalf("запуск установщика = %v, ожидалось ровно [ntfy 12586]", spawns)
	}
	job := res.(jobResponse).Job
	if got := objField(t, job, "state"); got != "running" {
		t.Errorf("job.state после /install = %v, ожидалось running", got)
	}
	if got := objField(t, job, "message"); got != "Загрузка образов и настройка контейнеров…" {
		t.Errorf("job.message после /install = %v", got)
	}

	// Установщик в «потоке»: status показывает ntfy running на 12586.
	fake.ssOut = "LISTEN 0 1 0.0.0.0:12586 0.0.0.0:*\n"
	fake.statusOut = `{"apps": [{"id": "ntfy", "state": "running", "health": "healthy", "setup": "done", "port": 12586}]}`
	svc.install("ntfy", 12586)
	jobVal, err := svc.job()
	if err != nil {
		t.Fatalf("job: %v", err)
	}
	if got := objField(t, jobVal, "state"); got != "done" {
		t.Errorf("job().state = %v, ожидалось done", got)
	}
	if got := objField(t, jobVal, "message"); got != "Контейнер запущен. Проверьте приложение при первом входе." {
		t.Errorf("job().message = %v", got)
	}
	svc.mu.Lock()
	running := svc.running
	svc.mu.Unlock()
	if running {
		t.Error("RUNNING не сброшен после install()")
	}

	wantArgv := []string{svc.cli, "install", "ntfy", "--exposure", "lan", "--set", "ntfy.port=12586", "--json", "--yes"}
	gotArgv := lastCall(fake, "install")
	if !slices.Equal(gotArgv, wantArgv) {
		t.Errorf("argv install = %v, ожидалось %v", gotArgv, wantArgv)
	}
	if got := lastTimeout(fake, "install"); got != 1800*time.Second {
		t.Errorf("таймаут install = %v, ожидалось 1800s", got)
	}

	_, err = svc.operation("/install", installBody(p, nil))
	if msg := rejectedMessage(t, err); msg != testRepeat {
		t.Errorf("повторный /install: %q, ожидалось %q", msg, testRepeat)
	}
}

// TestInstallRecords — install(): ветки record() (не подтверждена / manual /
// done / ошибка проверки, в т.ч. runx-таймаут = TimeoutExpired в Python).
func TestInstallRecords(t *testing.T) {
	runningStatus := func(setup string) string {
		return `{"apps": [{"id": "ntfy", "state": "running", "health": "healthy", "setup": "` + setup + `", "port": 12586}]}`
	}
	cases := []struct {
		name    string
		setup   func(f *fakeRun)
		state   string
		message string
	}{
		{
			name: "exit≠0 → не подтверждена",
			setup: func(f *fakeRun) {
				f.ssOut = "LISTEN 0 1 0.0.0.0:12586 0.0.0.0:*\n"
				f.statusOut = runningStatus("done")
				f.installExit = 1
			},
			state: "error", message: testNotConfirmed,
		},
		{
			name: "таймаут runx → не удалось проверить",
			setup: func(f *fakeRun) {
				f.ssOut = "LISTEN 0 1 0.0.0.0:12586 0.0.0.0:*\n"
				f.statusOut = runningStatus("done")
				f.installExit = 1
				f.installErr = "TimeoutExpired"
			},
			state: "error", message: testNotChecked,
		},
		{
			name: "setup manual → manual",
			setup: func(f *fakeRun) {
				f.ssOut = "LISTEN 0 1 0.0.0.0:12586 0.0.0.0:*\n"
				f.statusOut = runningStatus("manual")
			},
			state: "manual", message: "Контейнер запущен. Завершите настройку приложения.",
		},
		{
			name: "health unhealthy → не подтверждена",
			setup: func(f *fakeRun) {
				f.ssOut = "LISTEN 0 1 0.0.0.0:12586 0.0.0.0:*\n"
				f.statusOut = `{"apps": [{"id": "ntfy", "state": "running", "health": "unhealthy", "setup": "done", "port": 12586}]}`
			},
			state: "error", message: testNotConfirmed,
		},
		{
			name: "state не running → не подтверждена",
			setup: func(f *fakeRun) {
				f.statusOut = `{"apps": [{"id": "ntfy", "state": "exited", "health": "healthy", "setup": "done", "port": 12586}]}`
			},
			state: "error", message: testNotConfirmed,
		},
		{
			name: "status недоступен → не удалось проверить",
			setup: func(f *fakeRun) {
				f.statusExit = 1
				f.statusErr = "boom"
			},
			state: "error", message: testNotChecked,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, fake := newTestService(t)
			tc.setup(fake)
			svc.install("ntfy", 12586)
			jobVal, err := svc.job()
			if err != nil {
				t.Fatalf("job: %v", err)
			}
			if got := objField(t, jobVal, "state"); got != tc.state {
				t.Errorf("state = %v, ожидалось %q", got, tc.state)
			}
			if got := objField(t, jobVal, "message"); got != tc.message {
				t.Errorf("message = %v, ожидалось %q", got, tc.message)
			}
			if got := objField(t, jobVal, "id"); got != "ntfy" {
				t.Errorf("id = %v", got)
			}
			svc.mu.Lock()
			running := svc.running
			svc.mu.Unlock()
			if running {
				t.Error("RUNNING не сброшен после install()")
			}
		})
	}
}

// TestJob — job(): нет файла → null; running без RUNNING → error
// «Служба перезапустилась…» (только в ответе, файл не меняется), порядок
// ключей файла сохраняется.
func TestJob(t *testing.T) {
	svc, _ := newTestService(t)
	payload, err := svc.operation("/job", map[string]any{})
	if err != nil {
		t.Fatalf("/job: %v", err)
	}
	if got := marshalText(t, payload); got != `{"job":null}` {
		t.Errorf("/job без файла = %s, ожидалось {\"job\":null}", got)
	}
	jobPath := filepath.Join(svc.home, "catalog-job.json")
	runningJob := `{"id": "ntfy", "state": "running", "message": "Загрузка образов и настройка контейнеров…", "time": 1798000000}`
	if err := os.WriteFile(jobPath, []byte(runningJob), 0o600); err != nil {
		t.Fatalf("catalog-job.json: %v", err)
	}
	payload, err = svc.operation("/job", map[string]any{})
	if err != nil {
		t.Fatalf("/job: %v", err)
	}
	want := `{"job":{"id":"ntfy","state":"error","message":"Служба перезапустилась. Проверьте состояние приложения.","time":1798000000}}`
	if got := marshalText(t, payload); got != want {
		t.Errorf("/job после перезапуска = %s\nожидалось %s", got, want)
	}
	if raw, err := os.ReadFile(jobPath); err != nil || string(raw) != runningJob {
		t.Errorf("catalog-job.json изменён: %s (%v)", raw, err)
	}
}

// TestHTTPServer — HTTP-слой Request.do_POST: только POST (иначе 501), тело
// 0 < Content-Length <= 2048 (иначе 409 «Неверный размер запроса.»), битый
// JSON и внутренние ошибки → 503, неизвестный путь → 409, ответы
// application/json в UTF-8 без HTML-экранирования и без перевода строки.
func TestHTTPServer(t *testing.T) {
	svc, fake := newTestService(t)
	handler := svc.Handler()
	do := func(method, target, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	rec := do(http.MethodPost, "/job", "{}")
	if rec.Code != http.StatusOK || rec.Body.String() != `{"job":null}` {
		t.Errorf("POST /job = %d %q", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, ожидалось application/json", ct)
	}
	if cl := rec.Header().Get("Content-Length"); cl != strconv.Itoa(rec.Body.Len()) {
		t.Errorf("Content-Length = %q, тело %d байт", cl, rec.Body.Len())
	}

	tooBig := strings.Repeat("a", 2049)
	boundary := `{"x":"` + strings.Repeat("a", 2040) + `"}` // ровно 2048 байт
	sizeCases := []struct {
		name   string
		target string
		body   string
		status int
		want   string
	}{
		{"нет тела (длина 0)", "/job", "", http.StatusConflict, `{"detail":"Неверный размер запроса."}`},
		{"тело > 2048", "/job", tooBig, http.StatusConflict, `{"detail":"Неверный размер запроса."}`},
		{"тело ровно 2048", "/job", boundary, http.StatusOK, `{"job":null}`},
		{"битый JSON", "/job", "not json", http.StatusServiceUnavailable, `{"detail":"Проверьте доступность Docker и self-host."}`},
		{"неизвестный путь", "/nope", "{}", http.StatusConflict, `{"detail":"Неизвестный запрос."}`},
	}
	for _, tc := range sizeCases {
		rec := do(http.MethodPost, tc.target, tc.body)
		if rec.Code != tc.status || rec.Body.String() != tc.want {
			t.Errorf("%s: %d %q, ожидалось %d %q", tc.name, rec.Code, rec.Body.String(), tc.status, tc.want)
		}
	}

	// Chunked/неизвестная длина (ContentLength == -1) → отказ, как в Python
	// (нет заголовка Content-Length → int("0")).
	req := httptest.NewRequest(http.MethodPost, "/job", strings.NewReader("{}"))
	req.ContentLength = -1
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict || rec.Body.String() != `{"detail":"Неверный размер запроса."}` {
		t.Errorf("chunked /job = %d %q", rec.Code, rec.Body.String())
	}

	// Путь с query: self.path в Python включает строку запроса → неизвестный путь.
	if rec := do(http.MethodPost, "/job?x=1", "{}"); rec.Code != http.StatusConflict || rec.Body.String() != `{"detail":"Неизвестный запрос."}` {
		t.Errorf("POST /job?x=1 = %d %q", rec.Code, rec.Body.String())
	}

	// Не POST → 501 (BaseHTTPRequestHandler без do_<METHOD>).
	if rec := do(http.MethodGet, "/job", ""); rec.Code != http.StatusNotImplemented {
		t.Errorf("GET /job = %d, ожидалось 501", rec.Code)
	}

	// /catalog: UTF-8 без экранирования, форма снимка.
	rec = do(http.MethodPost, "/catalog", "{}")
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /catalog = %d %q", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{
		`"apps":[{"id":"immich"`, `"count":4`, `"total":2`, `"available":1`,
		`"zone":"kesha6.netcraze.pro"`, `"ip":"192.168.1.100"`, `"job":null`, `"plan":null`,
		`"label":"immich · Test"`, `"portText":"5083"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("POST /catalog: нет %q в %s", want, body)
		}
	}
	if strings.HasSuffix(body, "\n") {
		t.Error("POST /catalog: завершающий перевод строки")
	}
	if strings.Contains(body, `\u003c`) || strings.Contains(body, `\u041d`) {
		t.Errorf("POST /catalog: JSON экранирован: %s", body)
	}

	// Ошибка docker → 503 с русским текстом (UTF-8, без \u).
	fake.dockerExit = 1
	rec = do(http.MethodPost, "/catalog", "{}")
	if rec.Code != http.StatusServiceUnavailable || rec.Body.String() != `{"detail":"Проверьте доступность Docker и self-host."}` {
		t.Errorf("POST /catalog при сбое docker = %d %q", rec.Code, rec.Body.String())
	}
}
