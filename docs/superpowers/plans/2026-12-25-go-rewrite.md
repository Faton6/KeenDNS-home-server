# AI Home Lab → Go: план реализации

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Заменить пять Python-сервисов AI Home Lab (`hub`, `homeapp`, `lab-bridge`, `orbit`, `home-catalog`) их Go-версиями с поведенческим паритетом, в ветке `go-rewrite`, с одним cutover-вечером.

**Architecture:** Один Go-модуль `github.com/Faton6/home-lab` в корне репо: `cmd/<service>` + `internal/<service>`, статика встроена через `go:embed`. Python-код сервисов остаётся в ветке как эталон и удаляется финальным коммитом (Task 33). Деплой прежний: `hub` и `homeapp` — Docker-образы (multi-stage golang→debian-slim), `lab-bridge`/`orbit`/`home-catalog` — статические бинарники в `/opt` под systemd.

**Tech Stack:** Go 1.26.6, `net/http` (ServeMux с методами и `{param}`), `modernc.org/sqlite` v1.64.0 (pure Go), `github.com/SherClockHolmes/webpush-go` v1.4.0, `golang.org/x/net` v0.65.0, `github.com/skip2/go-qrcode`, `github.com/google/uuid`; тесты — stdlib `testing` + `httptest`.

**Spec:** `docs/superpowers/specs/2026-12-25-go-rewrite-design.md` (читать вместе с планом; все номера разделов § — оттуда).

Фазы (один план, потому что фазы делят foundation и один cutover; исполнить и ревьюить можно независимо):
0 — подготовка и чистка (Task 1–5) · 1 — hub (6–13) · 2 — homeapp (14–20) · 3 — orbit (21–24) ·
4 — lab-bridge (25–29) · 5 — home-catalog (30–31) · 6 — deploy/docs/cutover (32–34).

## Global Constraints

- Ветка `go-rewrite` от `main`. Репо: `/home/kali/progrmming/AI-Home-Lab` в WSL (Hermes-инструменты видят как `\\wsl.localhost\kali-linux\home\kali\progrmming\AI-Home-Lab`).
- Go: в `go.mod` `go 1.26.0`. Системный `/usr/bin/go` (1.24.9) не годится. Во всех командах плана `go` = `$GO`:
  `GO=/home/kali/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.6.linux-amd64/bin/go`, `GOTOOLCHAIN=local`;
  загрузка модулей — `GOPROXY=https://goproxy.cn,https://proxy.golang.org,direct` (proxy.golang.org медленный ~60 КБ/с).
  Запуск в WSL: `wsl.exe -d kali-linux -- bash /path/to/script.sh` (переменные в `bash -lc '...'` не доезжают).
  Запись файлов в WSL из Hermes: писать в Windows-scratch и копировать (`cp`) — `patch`/`write_file` по UNC падают на новых файлах.
- Зависимости ровно: `modernc.org/sqlite v1.64.0`, `github.com/SherClockHolmes/webpush-go v1.4.0`, `golang.org/x/net v0.65.0`, `github.com/skip2/go-qrcode v0.0.0-20200617195104-da1b6568686e`, `github.com/google/uuid v1.6.0`. Новых внешних зависимостей не добавлять.
- Все бинари собираются с `CGO_ENABLED=0`.
- JSON: `SetEscapeHTML(false)`, UTF-8, без завершающего `\n` (§5.3). Формы ошибок по сервисам — §5.3.
- Не менять: имена env, порты, пути URL, схемы SQLite, имена/форматы файлов состояния, тексты ответов с русскими метками. Атомарная запись состояния: temp в том же каталоге + `os.Rename`.
- Секреты — только из env; в коммиты/доки/логи не тащить. Access-логов нет.
- Python-файлы сервисов в ветке не удалять и не менять (эталон для сверки) до Task 33. Исключения: Task 2 (чистка мёртвого) и deploy/доки в Task 19/28/30/32.
- Все исходящие HTTP-клиенты — через `internal/httpx` (`Proxy: nil`, редиректы по месту, таймауты как в Python). Внешние базовые адреса инжектируются в конфиг (прод-дефолты = адреса из Python); тесты подменяют на `httptest.Server`.
- После каждого коммита: `gofmt -l .` пуст, `go vet ./...`, `go test ./...` зелёные. Сообщение коммита (рус): что, зачем, чем проверено.
- Продовые пути/пользователи на .100 не трогать до Task 34 (cutover).

## Review Focus

1. **Chunked / отсутствующий Content-Length.** hub POST без `Content-Length` → 400 (Python: `int(... or 0)` → 0); lab-bridge POST без длины или >4096 байт → тело пустое (квирк); homeapp без тела → 422 `{"detail":"invalid request"}`. Тесты: Task 8, Task 14, Task 25.
2. **HTTP_PROXY в окружении.** При выставленном `HTTP_PROXY` исходящие вызовы идут напрямую (Python `trust_env=False`). Тесты: Task 4 и Task 9/22 (интеграционно).
3. **Кириллица/Unicode.** Поиск `q` в hub `/state` (casefold по-русски), `ideas.normalized` (пробелы+casefold), IDNA/punycode и канонизация IPv6 в orbit/routes. Тесты: Task 8, Task 14, Task 21.
4. **Время и границы.** Окно approve: `now-120 < due < now+31536000`; смена суток у слотов/напоминаний; naive-UTC в `weekbackup last-success`; Europe/Istanbul vs UTC в календаре. Тесты: Task 9, Task 10, Task 15, Task 27.
5. **Большие/битые/медленные апстримы.** Лимиты 600 МБ (Immich), 4 МБ (feed), 2 МБ (каталог), Range 416, zip-экспорт с `Content-Length`; таймаут/обрыв → 502/503 без утечки тела апстрима. Тесты: Task 9, Task 11, Task 22, Task 26, Task 28.

---

### Task 1: Ветка, модуль, зависимости, `.dockerignore`

**Files:**
- Create: `go.mod`, `go.sum`, `.dockerignore`; ветка `go-rewrite`.

**Steps:**
- [ ] В WSL: `git switch -c go-rewrite` (незакоммиченная правка `deploy/orbit/orbit-fw.service` остаётся в рабочем дереве — не коммитить её в Go-коммиты).
- [ ] `go mod init github.com/Faton6/home-lab`; в `go.mod` прописать `go 1.26.0`; `GOPROXY=… go get modernc.org/sqlite@v1.64.0 github.com/SherClockHolmes/webpush-go@v1.4.0 golang.org/x/net@v0.65.0 github.com/skip2/go-qrcode@v0.0.0-20200617195104-da1b6568686e github.com/google/uuid@v1.6.0`.
- [ ] Проверка: `go list -m all` содержит все пять модулей и их версии совпадают; `GOTOOLCHAIN=local go version` = go1.26.6.
- [ ] `.dockerignore` (корень): `.git`, `homarr`, `temp`, `docs`, `tools`, `hermes`, `deploy`, `parity`, `*.db`, `*.sqlite`, `*.log`, `__pycache__`, `.pytest_cache`, `manager.py`, `node_modules`.
- [ ] Commit: `go: модуль github.com/Faton6/home-lab и закреплённые зависимости`.

### Task 2: Чистка мёртвых файлов

**Files:**
- Delete: `temp/`, `trajectory-demo/`, `deploy/homeapp/widgets/ideas.json`, `studio.json`, `viblearn.json` (каталог `deploy/homeapp/widgets/` целиком), `compose.studio.hermes.yml`, `deploy/studio/` (оба файла), `tools/homarr/homarr_compact.py`, `homarr_immich_integration.py`, `homarr_place.py`, `homarr_studio_actions.py`, `homarr_studio_v2.py`, `orbit_board.py`.
- Modify: `README.md`.

**Steps:**
- [ ] `git rm -r` перечисленное. `git grep -n -E "contour-hermes|compose\.studio\.hermes|orbit_board|trajectory-demo|homarr_compact|homarr_place|homarr_studio|homarr_immich|temp/" -- . ':!docs' ':!ai-lab-tz*.md' ':!audit-*.md'` — из оставшихся упоминаний допустимы только исторические (ТЗ, audit); всё остальное поправить.
- [ ] `README.md`: из дерева репозитория убрать строки `trajectory-demo/` и `temp/`; упоминание `compose.studio.hermes.yml`/`deploy/studio` (если есть) убрать; остальное не трогать.
- [ ] Проверка: `git grep -n "trajectory-demo" README.md` пусто; `ls temp trajectory-demo deploy/studio 2>&1` — нет каталогов; `python3 -m py_compile tools/homarr/*.py` без ошибок (остальные скрипты целы).
- [ ] Commit: `chore: удалить мёртвые файлы (архивный MVP, скетч, legacy-установщики Homarr, неиспользуемый contour-hermes)`.

### Task 3: `internal/jsonx`

**Files:**
- Create: `internal/jsonx/jsonx.go`, `internal/jsonx/jsonx_test.go`.

**Interfaces:**
```go
package jsonx
func Marshal(v any) ([]byte, error)                    // SetEscapeHTML(false), без завершающего \n
func Write(w http.ResponseWriter, status int, contentType string, v any) // v []byte — как есть; nil contentType → "application/json"
func DecodeStrict(r io.Reader, v any) error            // DisallowUnknownFields
func DecodeLenient(r io.Reader, v any) error           // лишние поля игнорируются
```

**Steps:**
- [ ] Тесты `jsonx_test.go`:
  - `TestMarshalEscaping`: строка `a < b & c > "d"` в структуре → `Marshal` даёт байты с сырыми `<`, `&`, `>`, без `\u003c`, и последний байт не `\n`.
  - `TestDecodeStrictUnknown`: `{"a":1,"b":2}` в `struct{A int}` → error у `DecodeStrict`, ok у `DecodeLenient` (A==1).
  - `TestDecodeTypes`: `{"a":"1"}` и `{"a":1.5}` в `struct{A int}` → error у обоих.
  - `TestWriteRaw`: `Write(w, 200, "", []byte("ok"))` → тело `ok`, `Content-Type: application/json`; JSON-структура сериализуется через `Marshal`.
- [ ] Запуск: `go test ./internal/jsonx/ -v` — FAIL (пакет пуст).
- [ ] Реализация по контракту.
- [ ] Запуск: `go test ./internal/jsonx/ -v` — PASS; `gofmt -l internal/jsonx` пуст.
- [ ] Commit: `feat(jsonx): JSON-кодирование как у Python (без HTML-экранирования, без \n) и строгий разбор`.

### Task 4: `internal/httpx`

**Files:**
- Create: `internal/httpx/httpx.go`, `internal/httpx/httpx_test.go`.

**Interfaces:**
```go
package httpx
func Client(timeout time.Duration, followRedirects bool) *http.Client // Transport{Proxy: nil}; без редиректов → ErrUseLastResponse
func UnixClient(socketPath string, timeout time.Duration) *http.Client // DialContext → unix; URL-хост задаёт вызывающий
```

**Steps:**
- [ ] Тесты:
  - `TestProxyEnvIgnored`: `t.Setenv("HTTP_PROXY","http://127.0.0.1:1")`, `httptest`-сервер, `Client(2*time.Second,true).Get(server.URL)` → 200.
  - `TestNoRedirect`: сервер отвечает 302 на `/` → `/final`; `Client(2*time.Second,false)` → статус 302; `follow=true` → 200.
  - `TestUnixClient`: `net.Listen("unix", sock)` в `t.TempDir()`, `http.Server`, `UnixClient(sock, 2*time.Second).Get("http://catalog/catalog")` → 200.
  - `TestTimeout`: сервер спит дольше таймаута → ошибка.
- [ ] Запуск: `go test ./internal/httpx/ -v` — FAIL.
- [ ] Реализация.
- [ ] Запуск: `go test ./internal/httpx/ -v` — PASS; gofmt/vet.
- [ ] Commit: `feat(httpx): HTTP-клиенты без env-прокси и с управляемыми редиректами, unix-сокет транспорт`.

### Task 5: `internal/fernet`

**Files:**
- Create: `internal/fernet/fernet.go`, `internal/fernet/fernet_test.go`, `internal/fernet/testdata/gen.py`, `internal/fernet/testdata/fixture.json`.

**Interfaces:**
```go
package fernet
// key — содержимое файла-ключа Fernet (base64url, 32 байта); token — base64url-токен.
// ttl==0 — без проверки срока (как cryptography). ttl!=0: issued+ttl < now → ошибка.
func Decrypt(token, key []byte, ttl time.Duration, now time.Time) (plaintext []byte, issued time.Time, err error)
```

**Steps:**
- [ ] `testdata/gen.py` (запуск: `python3 -m venv /tmp/ha-venv && /tmp/ha-venv/bin/pip install cryptography`, затем `/tmp/ha-venv/bin/python internal/fernet/testdata/gen.py > /dev/null`): генерирует случайный ключ Fernet, шифрует `{"version":1,"accounts":[]}`, пишет `testdata/fixture.json`: `{"key": "...", "token": "...", "plaintext": "...", "timestamp": <int>}`.
- [ ] Тесты: `TestDecryptFixture` (plaintext совпадает, `issued.Unix()==timestamp`); `TestTTL` (`ttl=0` → ok; `ttl=-time.Second` → ошибка; `ttl=time.Hour, now=issued+2h` → ошибка); `TestTampered` (порча символа, чужой ключ, версия не 0x80 → ошибки).
- [ ] Запуск: `go test ./internal/fernet/ -v` — FAIL.
- [ ] Реализация: base64url, проверка версии 0x80, HMAC-SHA256 (constant-time) над версией+timestamp+iv+ciphertext, AES-128-CBC (PKCS7), timestamp big-endian.
- [ ] Запуск: PASS; gofmt/vet.
- [ ] Commit: `feat(fernet): расшифровка Fernet-снимков каталога Orbit с TTL и timestamp`.

### Task 6: hub — хранилище и инициализация

**Files:**
- Create: `internal/hub/app.go`, `internal/hub/store.go`, `internal/hub/store_test.go`.

**Interfaces:**
```go
package hub
type Config struct {
    DataDir    string
    Web        fs.FS                                         // содержит "web/...", "first.json", "brief.md"
    Env        func(string) string                           // nil → os.Getenv
    Now        func() time.Time                              // nil → time.Now
    Location   *time.Location                                // nil → Europe/Istanbul, иначе фиксированный +03:00 (§5.4)
    HTTPClient func(timeout time.Duration, follow bool) *http.Client // nil → httpx.Client
    BaseURLs   map[string]string                             // переопределения базовых URL внешних сервисов (тесты)
}
func New(cfg Config) (*App, error) // открывает DATA/hub.sqlite, init(), загружает connections.json, сеет first.json
func (a *App) Close() error
```

**Steps:**
- [ ] Тесты (`store_test.go`, `testWeb(testdata fs)` — маленький `fstest.MapFS` с `first.json`/`brief.md`):
  - `TestInitSchemaAndSeed`: `New` на пустом каталоге создаёт таблицы `posts, jobs, settings, courses, lessons, attempts`; в `posts` один пост `kind=research, state=review, rev=1, targets='{}'`, `data` = содержимое `first.json`.
  - `TestRestartNormalization`: вставить пост `state='sending', rev=2` и job `status='running'`; повторный `New` → пост `unknown, rev=3`; job `'Прервано при перезапуске'`.
  - `TestInitIdempotent`: второй `New` не добавляет второй пост.
- [ ] Запуск: FAIL.
- [ ] Реализация: `modernc.org/sqlite` (`_ "modernc.org/sqlite"`), DSN с `_pragma=busy_timeout(10000)`, `PRAGMA foreign_keys` не нужен (как Python); `BEGIN IMMEDIATE` для записи; DDL-строки скопировать из `hub/jobs.py::init` и `hub/study.py::init` дословно.
- [ ] Запуск: PASS.
- [ ] Commit: `feat(hub): SQLite-хранилище, схема и инициализация как в Python`.

### Task 7: hub — connections и gateway-клиент

**Files:**
- Create: `internal/hub/connections.go`, `internal/hub/gateway.go`, `internal/hub/connections_test.go`.

**Interfaces (на `*App`):**
```go
func (a *App) env(key string) string        // overrides из connections.json → cfg.Env
func (a *App) Origin() string
func (a *App) DescribeConnections() map[string]any
func (a *App) UpdateConnections(values map[string]*string) (badField string, err error) // nil = удалить ключ
func (a *App) Alerts() (bot, owner string)
func (a *App) Paired(auth string) bool
func (a *App) IssuePair(revoke bool) map[string]string
func (a *App) ExchangePair(code string) (token string, ok bool)
func (a *App) Configured() map[string]bool
func (a *App) Diagnose(ctx context.Context) map[string]string
func (a *App) gateway(ctx context.Context, path string, payload []byte, timeout time.Duration) ([]byte, error)
```

**Steps:**
- [ ] Тесты (порт `hub/test_connections.py`): `TestChecks`, `TestManagerNotificationsOnly`, `TestGroupStorageAndRedaction`, `TestPublicationAccounts`, `TestGatewaySocket` (unix-сокет HTTP-сервер в tempdir, `HERMES_SOCKET`, проверка что сокет авторитетен и нет отката на URL).
- [ ] Запуск: FAIL.
- [ ] Реализация по `hub/connections.py` и `hub/sources.py::gateway/json_call/bearer`: группы полей, patterns, `secret_fields`, `publication_fields`, persist temp+rename, `paired` (`STUDY_AGENT_TOKEN` или `device`), `issue/exchange` (pending 300 с, token_urlsafe(18/36)), `origin()` (только https, без пути/юзерпароля/query/fragment, срез `:443`), `homes()`/`probe`/`diagnose` (порядок и подписи ключей как Python; параллельность не важна), gateway: `HERMES_SOCKET` → unix (Host `127.0.0.1:8642`) иначе `HERMES_URL`; только `GET /v1/models` и `POST /v1/chat/completions`.
- [ ] Запуск: PASS.
- [ ] Commit: `feat(hub): настройки подключений, привязка, диагностика и клиент Hermes gateway`.

### Task 8: hub — HTTP-сервер, авторизация, `/state`

**Files:**
- Create: `internal/hub/server.go`, `internal/hub/state.go`, `internal/hub/server_test.go`; Modify: `internal/hub/app.go` (поле `handler`/`mux`).

**Interfaces:**
```go
func (a *App) Handler() http.Handler // все маршруты (Tasks 9/10 добавляют свои в server.go)
```
Поведение — `hub/server.py` целиком: security-заголовки, `/health`, `/entry`, статика до авторизации, `HUB_PASSWORD < 16 → 503`, сессии (кука `hub`, HttpOnly, SameSite=Strict, Secure при https-origin, 12 ч, в памяти, чистка истёкших), rate-limit `/login` 10 неудач/60 с → 429 (общий на `/login` и `/connections`), сервис-токен `STUDIO_SERVICE_TOKEN` (`Bearer`, ≥32, `service_allowed`), POST-проверки (`X-Home: 1`, `Content-Type: application/json`, лимиты тела: `<950000` для `/agent/study`,`/study`, иначе `<100000`, `0<size`), `/connections` GET/POST (actions pair/revoke/saveKeys/resetKeys, проверка Origin только если присутствует, 409 при `sending`, 422 `{"field":...}`, 503 `{"error":"storage"}`), `/logout`, `/diagnose`, `/state` (вся сборка `state()`: section/status/q/id/size/page, поиск `matches` по `title,source,check,tg,x,li,ig` casefold, `counts`, `jobs` last 20, `links`, `study.summary`, `health`, `live`, `configured`, `research`, `media`, `integrations`, `channels`, `zone`; квирк: `limit/offset` только при непустом query), `/pair`.

**Steps:**
- [ ] Тесты (порт `hub/test_hub.py` и `hub/test_connections.py`): `TestAuth`, `TestServiceToken`, `TestConnectionsWithoutOrigin`, `TestPairing`, `TestBounds`, `TestBadPasswordLeavesSession`, `TestSearchBeforeLimit`, `TestConflictAndActiveCounts`. Новые: статика без пароля и с верными Content-Type; POST без `X-Home` → 403; chunked POST без Content-Length → 400 (Review Focus 1); тело > лимита → 400; поиск `q=ПОРОГ` находит пост с «порог» (Review Focus 3); `/entry` нормализация origin.
- [ ] Запуск: FAIL.
- [ ] Реализация. Для `state()` — фильтрация `q` на стороне Go после SQL-условий; SQL-порядок и `order by id desc` как в Python.
- [ ] Запуск: PASS.
- [ ] Commit: `feat(hub): HTTP-сервер, авторизация, сессии, /state и настройки подключений по HTTP`.

### Task 9: hub — действия, задания, экспорт, раздача медиа

**Files:**
- Create: `internal/hub/actions.go`, `internal/hub/jobs.go`, `internal/hub/export.go`, `internal/hub/delivery.go`, `internal/hub/actions_test.go`; Modify: `internal/hub/server.go` (маршруты `/action`, `/export/{id}`, `/delivery/...`, `/media/{name}`).

**Interfaces:**
```go
func (a *App) action(ctx context.Context, req map[string]json.RawMessage) error // ValueError("stale") → 409
func (a *App) enqueue(tx *sql.Tx, kind, note, stamp string) error
func (a *App) contextHash() string
func ticket(password, name string, exp int64) string // hex(HMAC-SHA256(password, name+"/"+exp))
func (a *App) dispatchOnce(ctx context.Context)  // выборка due<=now, context/1800с → review, sending, publish (T11)
func (a *App) loop(ctx context.Context, every time.Duration, fn func(context.Context) error)
```
Поведение — `hub/jobs.py::action/enqueue/context/dispatch/loop`, `hub/publish.py::ticket`, `server.py` (export/delivery/media c range).

**Steps:**
- [ ] Тесты: порт `test_hub.py`: `TestApproval`, `TestStale`, `TestReject`, `TestCancel`, `TestContext`, `TestUncertain`, `TestMediaAccess`, `TestMediaChanges`, `TestRevisionBoundExport`, `TestDownload`, `TestJob`. Новые: окно `due` (Review Focus 4: `now-121`, `now+31536001` → 422 `{"field"}`/ошибка, `now` и `now+3600` → ok); `Range: bytes=0-9` → 206 + `Content-Range`; `bytes=999999999-` → 416; `/export/{id}?rev=` → zip с `1.jpg`/`tg.txt`, точный `Content-Length` (Review Focus 5); dedup `enqueue` (тот же note queued → без дубля; `media` игнорирует note).
- [ ] Запуск: FAIL.
- [ ] Реализация.
- [ ] Запуск: PASS.
- [ ] Commit: `feat(hub): действия над постами, очередь заданий, экспорт ZIP и раздача медиа с Range`.

### Task 10: hub — viblearn (coursekit, ops, демо, воркеры, Web Push)

**Files:**
- Create: `internal/hub/coursekit.go`, `internal/hub/study.go`, `internal/hub/study_workers.go`, `internal/hub/push.go`, `internal/hub/study_test.go`, `internal/hub/testdata/push_fixture.json`, `internal/hub/testdata/push_fixture_gen.py`; Modify: `internal/hub/server.go` (маршруты `/study`, `/agent/study`).

**Interfaces:**
```go
func (a *App) handleStudy(ctx context.Context, req map[string]json.RawMessage) (map[string]any, error)
func (a *App) ingestStudy(ctx context.Context, req map[string]json.RawMessage) map[string]any // /agent/study
func (a *App) studySummary(tx *sql.Tx) map[string]int
func (a *App) studyGenerateOnce(ctx context.Context)
func (a *App) studyRemindOnce(ctx context.Context)
func (a *App) studySyncOnce(ctx context.Context)
func (a *App) pushPublicKey() (string, error)
```

**Steps:**
- [ ] Тесты (порт `hub/test_study.py`, 16): `TestPhoneResume`, `TestPassRetake`, `TestRepeatWrong`, `TestReminder`, `TestArchive`, `TestGeneration`, `TestImport`, `TestBadPacket`, `TestPollPrivate`, `TestPublicRefused`, `TestTokenScoped`, `TestPushOrigin`, `TestMobileLab`, `TestLabSchema`, `TestViblearnGuide`, `TestGeneratedGlossary`. Новые: напоминание до `studyClock` не срабатывает, после — пишет `studyNotice` и не повторяет в тот же день (Review Focus 4); интервалы повторения STEPS (1,3,7,14,30); `publicKey` совпадает с публичным ключом Python для одной и той же PEM: фикстура `internal/hub/testdata/push_fixture.json` (`pem`, `public_key`), сгенерированная `/tmp/ha-venv/bin/python -c` скриптом (EC P-256 PKCS8 PEM → uncompressed point base64url без `=`; скрипт-генератор положить рядом `push_fixture_gen.py`).
- [ ] Запуск: FAIL.
- [ ] Реализация: `coursekit.py` (text/ask/outline/validate/lesson/bundle/repository/lab_schema/simulate) — DeepSeek `https://api.deepseek.com/chat/completions` через BaseURLs; `study.py` (ops + `demo()` с текстами дословно + `ingest/sync` через GitHub API); `push.go`: `push.pem` PKCS8 → P-256, публичный ключ base64url без `=`, отправка через `webpush-go` (TTL 3600, таймаут 12 с), 404/410 → удалить подписку.
- [ ] Запуск: PASS.
- [ ] Commit: `feat(hub): viblearn — курсы, опросы, демо, синхронизация, напоминания и Web Push`.

### Task 11: hub — публикации, Immich/ffmpeg, research/generate, Telegram-бот

**Files:**
- Create: `internal/hub/publish.go`, `internal/hub/media.go`, `internal/hub/generate.go`, `internal/hub/generate_test.go`; Modify: `internal/hub/server.go` (ничего нового), `internal/hub/jobs.go` (вызов `generateOnce`).

**Interfaces:**
```go
func (a *App) publish(ctx context.Context, net string, data map[string]any) (string, error) // tg|x|li|ig
func (a *App) notify(ctx context.Context, text string)
func (a *App) model(ctx context.Context, prompt string, images []string) (string, error)
func (a *App) research(ctx context.Context, note string, history []string) (map[string]any, error)
func (a *App) candidateChoices(ctx context.Context, used map[string]bool, progress func(string)) ([]choice, error)
func (a *App) assemble(ctx context.Context, day string, video bool, items []item) (map[string]any, error)
func videoSeconds(raw any) (float64, bool)
func paperID(rawurl string) string
func (a *App) generateOnce(ctx context.Context)
func (a *App) botOnce(ctx context.Context)
```

**Steps:**
- [ ] Тесты: порт `test_hub.py`: `TestImmichDuration`, `TestTimeline`, `TestDuplicateSources`, `TestSkipMissingSource`, `TestPartialMedia`. Новые: публикации в фейковые TG/X/LI/IG (httptest через BaseURLs) — тела запросов и IG-контейнерный цикл; `configured()` матрица; `research()`: prompt = `brief.md` + `\n` + JSON (сверить с Python-фикстурой), валидация полей/дублей/`source`; `candidateChoices`: недельная ротация (salt = ISO-неделя `%G-%V` → `sha256(salt+day)` hex) детерминирована для фиксированного `Now`; `assemble`: лимит загрузки 600 МБ (пакетная переменная `maxDownloadBytes`, тест уменьшает), ошибки `download/size/empty`; `notify` в фейковый Telegram; `botOnce` — getUpdates offset, фильтр private/owner/forward_origin, команды `/media`, `/paper …`.
- [ ] Запуск: FAIL.
- [ ] Реализация по `hub/publish.py`, `hub/sources.py` (research/model/ff/immich/timeline/candidates/assemble), `hub/jobs.py` (generate/bot).
- [ ] Запуск: PASS.
- [ ] Commit: `feat(hub): публикации, Immich/ffmpeg-конвейер, research, генерация и Telegram-бот`.

### Task 12: `cmd/hub`, встраивание статики, Dockerfile, compose, studio.sh

**Files:**
- Create: `hub/embed.go` (package `hubassets`, `//go:embed web first.json brief.md`; `var FS embed.FS`), `cmd/hub/main.go`, `cmd/hub/main_test.go`; Modify: `hub/Dockerfile`, `compose.studio.yml`, `studio.sh`.

**Steps:**
- [ ] Тест `cmd/hub/main_test.go`: `TestDiagnose` — бинарь (или `run()` из пакета) на temp `DATA` без внешних ключей печатает строки `name · status` для настроенных проверок; `TestHealthcheck` — против `httptest`-сервера `/health` возвращает 0, против 500 — ненулевой.
- [ ] Реализация `main.go`: `-addr` (default `:8787`), подкоманды `diagnose`, `healthcheck` (`-url`, default `http://127.0.0.1:8787/health`); старт: `hub.New`, фоновые `loop` (dispatch 3с, generate 8с, bot 15с, probe 60с, studyGenerate 5с, studyRemind 60с, studySync 300с), `http.Server` с `Shutdown` по SIGTERM; `DATA` env (default `/data` в образе, иначе `data`).
- [ ] `hub/Dockerfile`: `FROM golang:1.26-bookworm AS build` → `COPY go.mod go.sum ./` → `RUN go mod download` → `COPY cmd internal hub ./` → `RUN CGO_ENABLED=0 go build -o /out/hub ./cmd/hub`; финал `FROM debian:bookworm-slim`, `apt-get install ffmpeg ca-certificates tzdata`, `useradd --uid 10001 --create-home studio`, `mkdir /data && chown studio` , `COPY --from=build /out/hub /app/hub`, `USER studio`, `ENV DATA=/data`, `EXPOSE 8787`, `CMD ["/app/hub"]`.
- [ ] `compose.studio.yml`: `build: {context: ., dockerfile: hub/Dockerfile}`; healthcheck `["CMD", "/app/hub", "healthcheck"]`. `studio.sh`: `docker compose exec -T studio python -c '...'` → `docker compose exec -T studio /app/hub diagnose`.
- [ ] Проверка: `go build ./cmd/hub && go vet ./... && go test ./...`; `bash -n studio.sh`; `docker compose -f docker-compose.yml -f compose.studio.yml config -q` (если docker в WSL доступен).
- [ ] Commit: `feat(hub): cmd/hub, встраивание web/first.json/brief.md, Go-Dockerfile и compose/studio.sh`.

### Task 13: Дифференциальная сверка hub Go⇄Python

**Files:**
- Create: `parity/harness.go`, `parity/hub_test.go`, `parity/hub_cases.go`, `parity/hub_py.py` (Python-обёртка: импортирует `hub/server.py` и отдаёт `app` через waitress без старта фоновых потоков).

**Interfaces:**
```go
// package parity
type Server struct{ BaseURL string; Close func() }
func StartGo(t *testing.T, handler http.Handler) *Server        // httptest
func StartPython(t *testing.T, python, script string, env []string, dir string) *Server
func Compare(t *testing.T, a, b *Server, cases []Case, ignore map[string][]string) // ignore: path → ключи верхнего уровня
type Case struct{ Method, Path, Body string; Headers map[string]string; SaveCookie bool }
```

**Steps:**
- [ ] Окружение: `python3 -m venv /tmp/ha-venv && /tmp/ha-venv/bin/pip install -r homeapp/requirements.txt requests waitress pywebpush cryptography`.
- [ ] `hub_test.go` (пропускать без `PARITY=1`): подготовить temp `DATA`: запустить Python hub (`cd hub && python3 server.py` с env `HUB_PASSWORD`, `DATA`) один раз для инициализации БД и `/study op=demo` через HTTP, остановить, скопировать каталог для Go. Поднять Python и Go (`hub.New` + `httptest.NewServer`) на одинаковых данных. Матрица `hub_cases.go`: `/health`, `/entry`, статика; `/login` (ok, неверный, и без Origin), `/state` (все фильтры, `q`, `page`, `status`, без query), `/study` (catalog, read, answer по шагам, clock, demo, publicKey, import), `/action` (slot/save/reject/restore/cancel/generate/retry), `/export/{id}?rev=`, `/media` (Range), `/delivery` (плохой HMAC), `/connections` (GET/POST валид/невалид), `/pair`, `/logout`. Игнорировать volatile-ключи: `ignore` только для `health` (фоновый probe) и `jobs[*].note/status` при активных воркерах (остановить воркеры у Go: `hub.New` не запускает циклы — они в cmd; python-обёртка `parity/hub_py.py` отдаёт WSGI `app` без `j.start()`).
- [ ] Запуск: `PARITY=1 PARITY_PYTHON=/tmp/ha-venv/bin/python go test ./parity -run TestHubParity -v` — PASS (расхождения чинить в Go; если расход в Python — зафиксировать в спеке-примечании и повторить).
- [ ] Commit: `test(parity): дифференциальная сверка hub Go⇄Python на одинаковых данных`.

### Task 14: homeapp — ядро api (авторизация, hub-клиент, studio, ideas)

**Files:**
- Create: `internal/homeapp/config.go`, `internal/homeapp/server.go`, `internal/homeapp/hubclient.go`, `internal/homeapp/studio.go`, `internal/homeapp/ideas.go`, `internal/homeapp/studio_test.go`.

**Interfaces:**
```go
package homeapp
type Config struct {
    Env        func(string) string
    Client     func(timeout time.Duration, follow bool) *http.Client // nil → httpx.Client
    UnixSocket string                                                  // /run/home-catalog/api.sock
}
func NewAPI(cfg Config) (http.Handler, error) // api: /health, /studio/*, /studio/ideas* (T15 добавляет /studio/courses*, /calendar/*, /lab/catalog*; T16 — остальные /lab/*)
```

**Steps:**
- [ ] Тесты (`studio_test.go`): порт `homeapp/tests/test_api.py` (8): `TestAccess`, `TestForbidRelayAndSchedule`, `TestSavePreservesChannelAndFiles`, `TestJobs`, `TestIdeas`, `TestFilteredQueueAndPrivateErrors`, `TestInboxPagingAndRestore`, `TestSafeProgressAndLinks`; порт `test_hub_copy.py` (3) и `test_migration.py` (2) как интеграционные: поднять настоящий `hub.New` (temp `DATA`) на `httptest` и направить `STUDIO_INTERNAL_URL` туда. Новые: POST без тела → 422 `{"detail":"invalid request"}` (Review Focus 1); лишнее поле в Strict-модели → 422; `ideas` normalized с кириллицей и двойными пробелами (Review Focus 3).
- [ ] Запуск: FAIL.
- [ ] Реализация: `authorize` (HMAC `Bearer HOMEAPP_WIDGET_TOKEN`, ≥32, ≠ studio/calendar токенов; 503/401), `writable` (403 если `HOMEAPP_OWNER_WRITES != "1"`), hub-клиент (`STUDIO_INTERNAL_URL`, `STUDIO_SERVICE_TOKEN`, 12 с, `X-Home: 1` на POST, 400/409→409, `error` в `/study`→409, иное→502), `/studio/state` (карточки `card`, `job_card`, `schedule`, фильтр `KINDS`, fallback для старых ответов hub без `pages`), переходы/save/generate/retry/slot, `ideas` (SQLite `IDEA_DATABASE`, paging 12, `idea_activity`, `archive`). Маршруты `api` — Go 1.22 patterns; ошибки — формы из §5.3.
- [ ] Запуск: PASS.
- [ ] Commit: `feat(homeapp): api ядро — авторизация виджета, прокси к hub, studio и идеи`.

### Task 15: homeapp — learning, calendar, catalog-клиент (+ перенос test_snapshot)

**Files:**
- Create: `internal/homeapp/learning.go`, `internal/homeapp/calendar.go`, `internal/homeapp/catalogclient.go`, `internal/homeapp/extra_test.go`; Modify: `internal/homeapp/server.go` (маршруты); Move: `homeapp/tests/test_snapshot.py` → `tests/test_ideas_snapshot.py` (путь: `Path(__file__).resolve().parents[1] / "deploy/homeapp/ideas_snapshot.py"`).

**Steps:**
- [ ] Тесты (`extra_test.go`): порт `test_calendar_feed.py` (3), `test_catalog.py` (2), `test_learning.py` (4). Новые: iCal CRLF и fallback зоны (`Europe/Istanbul` → фиксированный +03:00, `UTC`, иное имя → 502) (Review Focus 4); `/lab/catalog*` недоступный сокет → 503 `{"detail":"Служба каталога недоступна."}`; Strict-валидация catalog-моделей (`id` regex, `port` 1024..65535, `revision < 2^52`, `confirm: true`).
- [ ] Запуск: FAIL.
- [ ] Реализация по `learning.py`, `calendar_feed.py`, `catalog.py` (UDS POST `/catalog`,`/plan`,`/install`(202),`/domain`).
- [ ] Запуск: `go test ./internal/homeapp/ -v` PASS; `python3 -m pytest tests/test_ideas_snapshot.py -q` PASS (из /tmp/ha-venv или системного python3 с pytest — если pytest нет, ставить в /tmp/ha-venv).
- [ ] Commit: `feat(homeapp): viblearn-проекции, iCal-канал и прокси каталога приложений`.

### Task 16: homeapp — прокси `/lab/*` к lab-bridge и orbit

**Files:**
- Create: `internal/homeapp/lab.go`, `internal/homeapp/lab_test.go`; Modify: `internal/homeapp/server.go`.

**Steps:**
- [ ] Тесты (порт `test_lab.py`, 8): `TestLabRequiresWidgetToken`, `TestLabStatusProxy`, `TestLabActionValidation`, `TestOrbitUserWithCatalogReference`, `TestLabJobIDValidation`, `TestUpdatesEndpoints`, `TestModulesEndpoints`, `TestNetworkStatusProxy`. Новое: POST `/lab/modules/hub/on` без тела → payload `{}` и 200 (Review Focus 1); неизвестное поле в `OrbitChange` → 422.
- [ ] Запуск: FAIL.
- [ ] Реализация по `lab.py`: выбор токена (GET→`LAB_TOKEN_READ`, POST→`LAB_TOKEN_CONTROL`), таймаут 25 с, маппинг кодов (400/409/422 — как есть, 401→502, 404→404, ≥400→502), все маршруты и модели (Strict), `_orbit` (X-Orbit, 400/409/503 как есть, 404→404).
- [ ] Запуск: PASS.
- [ ] Commit: `feat(homeapp): прокси /lab/* к lab-bridge и Orbit с валидацией запросов`.

### Task 17: homeapp — чат

**Files:**
- Create: `internal/homeapp/chat.go`, `internal/homeapp/chat_test.go`.

**Interfaces:**
```go
func NewChat(cfg Config) (http.Handler, error) // /, /client.js, /history, /send
```

**Steps:**
- [ ] Тесты: порт `test_chat.py` (2): `TestPrivateStream`, `TestProfileRouting`. Новые: второй `/send` во время активного стрима → 409; POST с чужим Origin/без `X-Home-Chat` → 403; Host не `192.168.1.100` → 403; апстрим обрывается → `{"error":true}\n`; запись в `turns` и `/history` (threads/limit 20/turns последние 6 пар в контексте).
- [ ] Запуск: FAIL.
- [ ] Реализация по `chat.py`: сессия Homarr (`BOARD/api/auth/session`, куки `*.session-token`/`*-session-token`), `CHAT_OWNER`, SQLite `CHAT_DB` (таблица turns + миграция `profile`), стрим Hermes `127.0.0.1:8642` (`CHAT_KEY`), NDJSON-ответ, перепроверка владельца раз в 5 с.
- [ ] Запуск: PASS.
- [ ] Commit: `feat(homeapp): чат — OWNER-авторизация через Homarr, NDJSON-стрим Hermes, история в SQLite`.

### Task 18: homeapp — orbit-ui

**Files:**
- Create: `internal/homeapp/orbit_ui.go`, `internal/homeapp/orbit_ui_test.go`.

**Interfaces:**
```go
func NewOrbitUI(cfg Config) (http.Handler, error) // /, /client.js, /api/state, /api/qr/{uid}, /api/change
```

**Steps:**
- [ ] Тесты: 401 без куки; 403 чужой Origin / без `X-Home-Orbit` / не-владелец; 503 недоступный BOARD; GET `/api/state`, `/api/qr/{uid}` (проксирование); POST `/api/change` тело ≤ 4.2 МБ проксируется, > 4.2 МБ → 413; `TestSecurityHeaders` — `Cache-Control: private, no-store`, `Referrer-Policy: no-referrer`, CSP ровно `default-src 'none'; script-src 'self'; style-src 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-ancestors http://192.168.1.100:7575; base-uri 'none'`.
- [ ] Запуск: FAIL.
- [ ] Реализация по `orbit_ui.py` (ORIGIN `http://192.168.1.100:7577`, `ORBIT_OWNER`, `ORBIT_URL` default `http://172.30.0.1:8765`).
- [ ] Запуск: PASS.
- [ ] Commit: `feat(homeapp): orbit-ui — панель Orbit за Homarr-сессией владельца`.

### Task 19: `cmd/homeapp`, статика, Dockerfile, compose, `update-homeapp.sh`

**Files:**
- Create: `homeapp/embed.go` (package `homeappassets`, `//go:embed app/chat.html app/client.js app/orbit.html app/orbit.js`; `var FS embed.FS`), `cmd/homeapp/main.go`, `cmd/homeapp/main_test.go`; Modify: `homeapp/Dockerfile`, `deploy/homeapp/docker-compose.yml`, `deploy/lab-bridge/scripts/update-homeapp.sh`.

**Steps:**
- [ ] Тест `cmd/homeapp/main_test.go`: разбор флагов `chat`/`orbit-ui` (`--host`, `--port`), дефолты `api 0.0.0.0:8080`, `chat 127.0.0.1:7576`, `orbit-ui 127.0.0.1:7577`; smoke: `api` на свободном порту отвечает `/health` 200 (запуск handler из `run()` с ctx).
- [ ] `main.go`: подкоманды `api|chat|orbit-ui`; `NewAPI/NewChat/NewOrbitUI`; `http.Server` + SIGTERM shutdown.
- [ ] `homeapp/Dockerfile`: `FROM golang:1.26-bookworm AS build` → `COPY go.mod go.sum ./` → `RUN go mod download` → `COPY cmd internal homeapp ./` → `RUN CGO_ENABLED=0 go build -o /out/homeapp ./cmd/homeapp`; финал `FROM debian:bookworm-slim` + `ca-certificates tzdata`, `USER 10001:10001`, `WORKDIR /app`, `COPY --from=build /out/homeapp /app/homeapp`, `EXPOSE 8080`, `CMD ["/app/homeapp","api"]`.
- [ ] `deploy/homeapp/docker-compose.yml`: `chat.command: ["/app/homeapp","chat","--host","192.168.1.100","--port","7576"]`; `orbit-ui.command: ["/app/homeapp","orbit-ui","--host","192.168.1.100","--port","7577"]`.
- [ ] `deploy/lab-bridge/scripts/update-homeapp.sh`: fetch/reset `home_service` как в `update-hub.sh` (с `GIT_CONFIG_*`/safe.directory), затем `docker build -q -f homeapp/Dockerfile -t homeapp/api:1 .` из корня чекаута, затем `cd /media/debian/service_disk/homeapp && docker compose up -d api chat orbit-ui` и `docker ps --filter name=home-`.
- [ ] Проверка: `go build ./cmd/homeapp && go test ./...`; `bash -n deploy/lab-bridge/scripts/update-homeapp.sh`; `python3 -c "import yaml,sys; yaml.safe_load(open('deploy/homeapp/docker-compose.yml'))"` (если PyYAML нет — `python3 -m pip install pyyaml` в /tmp/ha-venv).
- [ ] Commit: `feat(homeapp): cmd/homeapp (api|chat|orbit-ui), встраивание статики, Go-Dockerfile и обновление деплоя`.

### Task 20: Дифференциальная сверка homeapp Go⇄Python

**Files:**
- Create: `parity/homeapp_test.go`, `parity/fake_upstreams.go`, `parity/homeapp_cases.go`.

**Steps:**
- [ ] Фейковые апстримы (Go `httptest`, одинаковые для обоих): hub (отдаёт заранее заданные ответы `/state`, `/action`, `/study`), bridge (несколько GET/POST), orbit, Hermes SSE-поток. Python api запускается `uvicorn app.main:app --port <free>` c env (`STUDIO_INTERNAL_URL`, `LAB_URL`, `ORBIT_URL`, токены, `HOMEAPP_OWNER_WRITES=1`, `IDEA_DATABASE`, `HOMEAPP_CALENDAR_TOKEN`); Go — `homeapp.NewAPI`.
- [ ] Матрица: `/studio/state` (фильтры), actions/save/generate/retry/slot, ideas (inbox/remember/archive), courses, iCal, `/lab/*` по одному на группу, ошибки 401/403/409/422. Отдельно chat (`uvicorn app.chat:app`, fake Homarr session + Hermes) и orbit-ui.
- [ ] Запуск: `PARITY=1 PARITY_PYTHON=/tmp/ha-venv/bin/python go test ./parity -run 'TestHomeappParity|TestChatParity|TestOrbitUIParity' -v` — PASS; расхождения чинить в Go.
- [ ] Commit: `test(parity): дифференциальная сверка homeapp (api, chat, orbit-ui) Go⇄Python`.

### Task 21: orbit — чистые маршруты VLESS (`routes.go`)

**Files:**
- Create: `internal/orbit/routes.go`, `internal/orbit/routes_test.go`, `internal/orbit/testdata/gen_cases.py`, `internal/orbit/testdata/orbit_cases.json`.

**Interfaces:**
```go
package orbit
type Node struct{ Protocol string; Settings map[string]any; StreamSettings map[string]any }
type Provider struct{ ID int; Priority int; LimitGB float64; Nodes map[string][]Node }
type Pool struct{ ProviderID int; Nodes []Node }
func NormalizeRoutes(values []string, networksOnly bool, service string) ([]string, error)
func RouteTargets(services, domains []string, networks map[string][]string) (sites, ips []string)
func Hostname(value string) (string, error) // домен/глобальный IP, иначе ошибка
func ParseVLESS(link string) (Node, error)
func Feed(text, group string) (map[string][]Node, int, error) // nodes home/lte, skipped
func Eligible(providers []Provider, usage map[[2]int]float64, users int, user int, mode string) []Pool
func Build(exit Node, pools []Pool, services, domains []string, mobile bool, networks map[string][]string, wsExit *Node) map[string]any
```

**Steps:**
- [ ] `internal/orbit/testdata/gen_cases.py` (запускается один раз, вывод коммитится): импортирует `orbit/routes.py` и пишет `orbit_cases.json`: `vless` (валидные/невалидные ссылки, все транспорты, REALITY/flow/encryption/allowInsecure), `feed` (base64, plain, auto-группы с эмодзи, skipped), `normalize_routes` (домены, `domain:`, `*.`, CIDR strict/host-bits, IPv6, punycode/IDN, URLs, geoip), `route_targets`, `hostname`, `build` (выходы home/lte; modern-развёртку делает app), `eligible` (приоритеты, лимиты, сумма по провайдеру) — вход+ожидаемый выход.
- [ ] Тесты: порт `orbit/test_routes.py` (3): `TestPaste`, `TestScopeAndRuleOrder`, `TestInvalidRanges`; `TestCasesFixture` — прогон всех кейсов `testdata/orbit_cases.json` (сравнение семантически); новые: IPv6-канонизация `2001:0db8:...`, punycode `пример.рф` → `xn--e1afmkfd.xn--p1ai` (Review Focus 3), CIDR с хостовыми битами → ошибка.
- [ ] Запуск: FAIL.
- [ ] Реализация по `orbit/routes.py` (ipaddress → net/netip, idna → x/net/idna, uuid → google/uuid).
- [ ] Запуск: PASS.
- [ ] Commit: `feat(orbit): разбор VLESS-ссылок, лент, маршрутов и сборка Xray-профилей`.

### Task 22: orbit — каталог `trusted` и `download`

**Files:**
- Create: `internal/orbit/trusted.go`, `internal/orbit/download.go`, `internal/orbit/store.go`, `internal/orbit/trusted_test.go`, `internal/orbit/testdata/gen.py`, `internal/orbit/testdata/fixture.json`.

**Interfaces:**
```go
type Store struct{ ... }         // open(ORBIT_DB), schema init (trusted.SCHEMA + users/providers/usage/service_networks/config), WithTx (BEGIN IMMEDIATE), ReadTx
func OpenStore(path string) (*Store, error)
type TrustedConfig struct {
    URL      string // ORBIT_CATALOG_URL
    KeyPath  string // ORBIT_CATALOG_KEY, default /etc/orbit/catalog.key
    Now      func() time.Time
    Client   *http.Client          // httpx.Client(12s,false)
    Resolver *net.Resolver         // nil → net.DefaultResolver
    RootCAs  *x509.CertPool        // nil → системные
}
type Account struct{ Name string; Home, LTE Node }
func (t *Trusted) Fetch() ([]byte, error)
func (t *Trusted) Decode(payload []byte) (issued time.Time, accounts map[string]Account, err error)
func (t *Trusted) Refresh(db *Store) bool
func (t *Trusted) Read(db *Store) (info TrustedInfo, accounts map[string]Account)
func (t *Trusted) RequireAccount(db *Store, ref string) (Account, error)
func (t *Trusted) LinkUser(db *Store, uid int, name, ref, data string) error
func Download(ctx context.Context, rawURL string, client *http.Client, resolver *net.Resolver, maxBytes int64) (string, error) // 4_000_000
```

**Steps:**
- [ ] `testdata/gen.py`: Fernet-ключ + токен с документом `{"version":1,"accounts":[{"ref":"<32hex>","name":"...","home":"vless://…tls…","lte":"vless://…reality…"}]}` → `fixture.json` (`key`, `token`, `issued`).
- [ ] Тесты: порт `orbit/test_trusted.py` (5): `TestDashboardAliasAndFreeProfiles`, `TestIssueRotationAndRemoval`, `TestFallbackExpiryAndLegacy`, `TestNetworkBoundary`, `TestMobileWSUSesTrustedTLS`. Новые: `Download` — https-only, порт не 443/userinfo → ошибка; резолв в IP + пиннинг с SNI исходного домена (тестовый TLS-сервер: самоподписанный CA + сертификат на `example.test` через RootCAs/Resolver); лимит 4 МБ (Review Focus 5); `Content-Encoding != identity` → ошибка; BOM снимается; `HTTP_PROXY` окружение игнорируется (Review Focus 2).
- [ ] Запуск: FAIL.
- [ ] Реализация по `orbit/trusted.py` (Fernet-часть — `internal/fernet`, TTL 1800), `orbit/app.py::download`.
- [ ] Запуск: PASS.
- [ ] Commit: `feat(orbit): шифрованный каталог VLESS Manager (Fernet) и загрузка провайдерских лент с пиннингом IP`.

### Task 23: orbit — хранилище, API, QR, `cmd/orbit`, юнит

**Files:**
- Create: `internal/orbit/app.go`, `internal/orbit/qr.go`, `internal/orbit/app_test.go`, `orbit/embed.go` (package `orbitassets`, `//go:embed index.html`), `cmd/orbit/main.go`; Modify: `deploy/orbit/orbit.service`.

**Steps:**
- [ ] Тесты (`app_test.go`, `httptest` + temp `ORBIT_DB`): middleware (Host/`X-Orbit`/source IP при заданном каталоге); `GET /api` форма (networks/shared/dedicated/cidrs/targets/services/enabled/domains/modern/trusted/users/providers); `POST /api` actions: `user` (без ref → подбор по имени из каталога, конфликт ref → 409), `rotate`, `remove-user`, `provider` (лента в data/URL), `edit`, `usage`, `reset`, `rules` (неизвестный сервис → 400/422), `remove-provider`; `GET /sub/{token}`: два профиля, заголовки `profile-title`/`profile-update-interval`, `modern`-формат, 404, 503 при недоступном каталоге; `GET /api/qr/{uid}` — `image/svg+xml`, содержит `<svg` и путь/прямоугольники, 404 для чужого uid.
- [ ] Запуск: FAIL.
- [ ] Реализация по `orbit/app.py` + `orbit/index.html` в embed + `cmd/orbit/main.go` (`--host` default `127.0.0.1`, `--port` default `8765`; `ORBIT_DB`, `ORBIT_PUBLIC`; циклы sync 300 с и trusted 300 с).
- [ ] `deploy/orbit/orbit.service`: `ExecStart=/opt/orbit/orbit --host 0.0.0.0 --port 8765`; остальное без изменений.
- [ ] Запуск: `go test ./internal/orbit/ -v` PASS.
- [ ] Commit: `feat(orbit): API подписок, QR, хранилище и cmd/orbit; юнит на бинарь`.

### Task 24: Дифференциальная сверка orbit Go⇄Python

**Files:**
- Create: `parity/orbit_test.go`.

**Steps:**
- [ ] Python: `uvicorn app:app --app-dir orbit` с env `ORBIT_DB=<temp>`, `ORBIT_PUBLIC=...`, без каталога (алиас-режим), затем вариант с `ORBIT_CATALOG_URL`/`ORBIT_CATALOG_KEY` (фикстура T22) — сервер-источник отдаёт токен по HTTPS? каталог требует https; используем тестовый TLS-сервер + `ORBIT_CATALOG_URL` на него (Python httpx проверит сертификат — самоподписанный не пройдёт; поэтому для parity каталог-режим: выдать через CLI-команду? Упростить: сверять API в режиме без каталога; trusted-режим покрыт Go-тестами + Fernet-фикстурой). Матрица: `GET /api`, `POST /api` (user/provider/edit/usage/reset/rules/rotate/remove-user), `GET /sub/{token}`, чужой Host → 403. Игнорировать `token`/`link`? — токены генерируются случайно: нормализовать поля `users[*].token`, `link`, `checked`, `failed`? Входные данные одинаковые (созданы через POST на каждом сервере) — токены разные; ignore: `users[*].link`, `users[*].token` отсутствуют в /api... в /api user имеет `link` (с токеном) и `host`. Нормализовать: `link` заменить на `<sub>` по regex. QR — сравнить только статус и content-type.
- [ ] Запуск: `PARITY=1 … go test ./parity -run TestOrbitParity -v` — PASS; расхождения чинить.
- [ ] Commit: `test(parity): дифференциальная сверка orbit Go⇄Python`.

### Task 25: lab-bridge — ядро (сервер, авторизация, jobs/state, services, hermes, disk, sanitize)

**Files:**
- Create: `internal/runx/runx.go`, `internal/bridge/config.go`, `internal/bridge/runner.go`, `internal/bridge/server.go`, `internal/bridge/state.go`, `internal/bridge/services.go`, `internal/bridge/hermes.go`, `internal/bridge/sanitize.go`, `internal/bridge/core_test.go`.

**Interfaces:**
```go
package runx // общий запуск внешних команд (bridge, catalog)
type Runner interface{ Run(ctx context.Context, timeout time.Duration, name string, args ...string) (exit int, stdout, stderr string) }
func Exec() Runner // os/exec: ошибки запуска/таймаута → exit 1, stderr = имя ошибки (как Python run())

package bridge
type Config struct {
    Env   func(string) string
    Run   runx.Runner                  // nil → runx.Exec()
    Now   func() time.Time
    ReadFile func(string) ([]byte, error) // nil → os.ReadFile
    Tick  time.Duration                // период планировщика модулей, default 10s (тесты — 10ms)
}
func New(cfg Config) (*Server, error) // читает LAB_* env, STATE_DIR, грузит updates.json/modules.json
func (s *Server) Handler() http.Handler
func (s *Server) StartScheduler(ctx context.Context)
func Sanitize(text string) string
```

**Steps:**
- [ ] Тесты: токены (`LAB_TOKEN_READ` get, `LAB_TOKEN_CONTROL` post; кук/другой токен → 401; нет токенов → `New` ошибка); `/health`; тело POST (нет длины → пустое, >4096 → пустое, битый JSON → 422); `/services/status` (шим `systemctl show` → поля active/sub/pid/restarts/enabled/result/exit); `/hermes/status` (шим `sudo -n -u debian cat gateway_state.json`, `ps etimes`), `/hermes/logs` (шим `journalctl`, sanitize, обрез 500), `/hermes/{start|stop|restart}` → 202 job → `/jobs/{id}` done; `/disk` (statfs); `TestSanitize` (таблица из `SECRET` regex); audit-строка в `STATE_DIR/audit.log`; `prune_jobs` (150).
- [ ] Запуск: FAIL.
- [ ] Реализация по `lab_bridge.py` (`show/uptime_of/debian_file/audit/hermes_*/start_action/services_status/disk_status/sanitize`, HTTP-обвязка `_get/_post`).
- [ ] Запуск: PASS.
- [ ] Commit: `feat(lab-bridge): HTTP-ядро, токены, задания, сервисы, Hermes и диск`.

### Task 26: lab-bridge — OmniRoute-адаптер

**Files:**
- Create: `internal/bridge/omniroute.go`, `internal/bridge/omniroute_test.go`.

**Steps:**
- [ ] Тесты (фейковый OmniRoute `httptest` + `Runner`-фейк для `sudo cat ~/.omniroute/.env`): login (Set-Cookie несколько → склейка `k=v`), сессия кэшируется 30 мин (`Now`), 401 → один повтор логина, 429 c `Retry-After` → `blocked_until` и ответ 429 `{"error": ..., "retry_after": N}`, 401-логин → пауза 180 с; `omni_status` (сборка из `/api/monitoring/health`, `/api/usage/analytics?range=24h`, `/api/providers`, `/api/combos`, `/api/keys`; лимиты списков 20/20/50 и обрезки 40/30/80/10); `omni_errors` (фильтр warn/error/warning, limit); `new-key` одноразово 300 с; `POST /omniroute/keys` (regex имени; 201 `{"id","name"}`), `POST /omniroute/keys/{id}` (regex 36; DELETE к апстриму), action start/stop/restart; санитизация тел ошибок (таймаут/502 — Review Focus 5: недоступный апстрим → 503/0-код без утечки).
- [ ] Запуск: FAIL.
- [ ] Реализация по `lab_bridge.py::omni_*`.
- [ ] Запуск: PASS.
- [ ] Commit: `feat(lab-bridge): адаптер OmniRoute — сессия, блокировки входа, статус, ключи, ошибки`.

### Task 27: lab-bridge — local AI/WoL, weekbackup, network

**Files:**
- Create: `internal/bridge/localai.go`, `internal/bridge/weekbackup.go`, `internal/bridge/network.go`, `internal/bridge/extra_test.go`.

**Steps:**
- [ ] Тесты: `local_ai_status` (состояния offline/starting/answer/ssh/model/error; `ping`/`ssh`/TCP-порт через инжектируемые `Run`/`DialTCP`; `model_ready` c `LOCAL_AI_MODEL_URL` на httptest); `POST /wol/local-ai` (MAC regex → 400; успех 202 + audit; повтор в окне → 409; UDP-пакет: инжектируемый адрес, слушатель 127.0.0.1, проверить 102 байта `FF*6+MAC*16`); `weekbackup_state` (шим `sudo -n cat` для last-success/env, `journalctl`, `systemctl show NextElapseUSecRealtime`; `last-success` без зоны = UTC → `age_hours` (Review Focus 4); `cloud_configured` yandex/google; `cloud_provider` `—`; `timer_next`), `weekbackup_logs` (префиксы `weekbackup-local:`/`weekbackup-cloud:`, хвост tail); `network_state` (шим `ip route`, `ping -n -c 3 -W 1` с loss/rtt, `getent hosts ya.ru`, `ip neigh` — фильтр по iface, сортировка IP численно; `rx_mbps`/`tx_mbps` из инжектируемого `/proc/net/dev` и `Now`, второй замер > 1 c).
- [ ] Запуск: FAIL.
- [ ] Реализация по `lab_bridge.py::local_ai_*/wol_*/weekbackup_*/network_state` (+ `default_route/ping_stat`).
- [ ] Запуск: PASS.
- [ ] Commit: `feat(lab-bridge): local-ai/WoL, weekbackup и сетевой статус`.

### Task 28: lab-bridge — updates, ИИ-воркер, modules, `cmd/lab-bridge`, юнит

**Files:**
- Create: `internal/bridge/updates.go`, `internal/bridge/modules.go`, `internal/bridge/fixjobs_test.go`, `cmd/lab-bridge/main.go`; Modify: `deploy/lab-bridge/lab-bridge.service`.

**Steps:**
- [ ] Тесты: `updates_status`/`update_start` (шим `sudo -n /opt/lab-bridge/scripts/update-hub.sh`; 202; повтор → 409; `updates.json` с `state/exit/time/text/job/tail`; audit); `fix_start` (409 при идущем fix; 503 без `HERMES_FIX_KEY`; 202 → фейковый Hermes: `POST /p/platform/v1/runs` → run_id; опрос `waiting_for_approval` → `POST .../approval` с телом `{"choice":"session","all":true}` (не более 20); `completed` → `fix.state=done`, авто-повтор `update_start` (вызов шима снова)); `modules_status` (шим `module-status.sh`; `remaining_text` по таблице `duration_text`: 30→`<1м`, 90→`1м`, 3600→`1ч`, 3660→`1ч 1м`, 86400→`1д`, 90000→`1д 1ч`); `module_switch` on+TTL (часы/дни → `expires`, 0/0 → без срока), off снимает; валидации 422 (неизвестный модуль, `immich` always_on, часы 169, дни 366, сумма > 366 дней); scheduler с `Tick=10ms`: истёкший модуль выключается, при сбое шима `expires=now+60` (повтор), при `still-active` тоже; state-файлы атомарно.
- [ ] Запуск: FAIL.
- [ ] Реализация по `lab_bridge.py::updates_*/hermes_run_*/fix_*/modules_*/module_*/module_scheduler` + `cmd/lab-bridge/main.go` (env `LAB_HOST` default `172.30.0.1`, `LAB_PORT` default `8790`; `StartScheduler`).
- [ ] `deploy/lab-bridge/lab-bridge.service`: `ExecStart=/opt/lab-bridge/lab-bridge`.
- [ ] Запуск: PASS.
- [ ] Commit: `feat(lab-bridge): обновления с ИИ-воркером, модули с таймером и cmd/lab-bridge`.

### Task 29: Дифференциальная сверка lab-bridge Go⇄Python

**Files:**
- Create: `parity/bridge_test.go`, `parity/bridge_shims.go`.

**Steps:**
- [ ] Шимы (tmpdir `PATH`): `systemctl`, `journalctl`, `ping`, `ip`, `getent`, `ps`, `ssh`, `sudo` — возвращают детерминированный вывод по argv. Поднять Python `python3 lab_bridge.py` (`LAB_HOST=127.0.0.1`, `LAB_PORT=<free>`, `LAB_STATE_DIR=<temp>`, `LAB_TOKEN_*`) и Go-бинарь с теми же env и `PATH`; запросы GET ко всем `/…/status|logs|disk|services` и POST (hermes/omniroute/weekbackup/updates/modules/wol → нормализовать `job_id`, `started/finished/until/expires` → маскировать; сравнение семантическое).
- [ ] Запуск: `PARITY=1 … go test ./parity -run TestBridgeParity -v` — PASS; расхождения чинить.
- [ ] Commit: `test(parity): дифференциальная сверка lab-bridge Go⇄Python (PATH-шимы)`.

### Task 30: home-catalog — сервис каталога, socket activation, `cmd/home-catalog`, юнит

**Files:**
- Create: `internal/catalog/catalog.go`, `internal/catalog/server.go`, `internal/catalog/catalog_test.go`, `cmd/home-catalog/main.go`, `cmd/home-catalog/main_test.go`; Modify: `deploy/home-catalog/home-catalog.service`.

**Interfaces:**
```go
package catalog
type Config struct {
    Env  func(string) string
    Run  runx.Runner         // PATH-шимы в тестах
    Home string              // каталог для catalog-job.json/catalog-domains.json
    Now  func() time.Time
}
func New(cfg Config) (*Service, error)   // APPS = self-host apps list --json (ошибка → error)
func (s *Service) Handler() http.Handler // POST /catalog /job /plan /install /domain
```

**Steps:**
- [ ] Тесты: порт `lab-bridge/test_catalog.py` (6): `TestInventory`, `TestDNSDraftAndStaleBinding`, `TestDomainRejections`, `TestUnsafeDuplicateAndConflict`, `TestReplayExpiryAndChanges`, `TestInstallOnce`. Новые: `TestSocketActivation` — в `cmd/home-catalog/main_test.go`: собрать бинарь (`go build -o <t.TempDir()>/catalog .`), слушатель в тесте, `exec.Command("sh","-c","LISTEN_PID=$$ LISTEN_FDS=1 exec <abs>/catalog", …)` c `ExtraFiles=[listenerFile]` → POST `/job` на сокет → 200 `{"job":null}`; без активации `main` выходит с сообщением; тело > 2048 или 0 → 409 `{"detail":"Неверный размер запроса."}` (Review Focus 1).
- [ ] Запуск: FAIL.
- [ ] Реализация по `lab-bridge/catalog.py` (`published()` — без lookbehind: токенизация строки `ports`).
- [ ] `deploy/home-catalog/home-catalog.service`: `ExecStart=/opt/home-catalog/catalog`.
- [ ] Запуск: PASS.
- [ ] Commit: `feat(home-catalog): каталог self-host, план/установка/домены, socket activation и cmd`.

### Task 31: Дифференциальная сверка home-catalog Go⇄Python

**Files:**
- Create: `parity/catalog_test.go`.

**Steps:**
- [ ] Шимы `self-host`, `docker`, `ss`; fake `HOME`; оба сервиса — socket-activated (через `sh -c 'LISTEN_PID=$$ LISTEN_FDS=1 exec …'`), сокеты в `t.TempDir()`. Последовательность: `/catalog`, `/plan`, `/install` (невалидный revision, затем валидный), `/domain` (draft/active/ошибки), `/job`; нормализовать `revision` (случаен) и `time`; сравнить статусы и JSON.
- [ ] Запуск: `PARITY=1 … go test ./parity -run TestCatalogParity -v` — PASS; расхождения чинить.
- [ ] Commit: `test(parity): дифференциальная сверка home-catalog Go⇄Python`.

### Task 32: `deploy/build-binaries.sh` и документация

**Files:**
- Create: `deploy/build-binaries.sh`; Modify: `README.md`, `deploy/lab-bridge/README.md`, `deploy/orbit/README.md`, `deploy/home-catalog/README.md`, `deploy/homeapp/README.md`.

**Steps:**
- [ ] `deploy/build-binaries.sh`: `set -euo pipefail`; для `lab-bridge orbit home-catalog`: `mkdir -p dist`, `docker run --rm -e CGO_ENABLED=0 -v "$PWD":/src -w /src golang:1.26-bookworm go build -trimpath -o dist/<name> ./cmd/<name>` (плюс `sha256sum dist/*`).
- [ ] Проверка: `bash -n deploy/build-binaries.sh`.
- [ ] Документация: README — структура (Go `cmd/`, `internal/`, `hub/web`, `homeapp/web`, `docs/`), состав сервисов (Go-бинари), команды `go test ./...` и сборки образов, убрать описания Python-запуска; deploy README — Go-сборка (`docker build -f hub/Dockerfile .`, `docker build -f homeapp/Dockerfile .`, `update-homeapp.sh` новый, `build-binaries.sh` и установка в `/opt/<svc>`), команды запуска (`/opt/orbit/orbit --host 0.0.0.0 --port 8765` и т.п.), тесты `go test ./...`; Python-специфика убрана. Точные команды сверять с изменёнными файлами Task 12/19/23/28/30.
- [ ] Проверка: `git grep -n "uvicorn\|python3 server.py\|requirements.txt" README.md deploy/*/README.md` — не осталось живых инструкций (историчные упоминания допустимы точечно, пометить как исторические).
- [ ] Commit: `docs+deploy: сборка Go-бинарей и README под Go-версии сервисов`.

### Task 33: Cutover-коммит в ветке (удаление Python, перенос coursekit и статики)

**Files:**
- Move: `hub/coursekit.py` → `hermes/study-coach/scripts/coursekit.py`; `homeapp/app/chat.html`, `client.js`, `orbit.html`, `orbit.js` → `homeapp/web/`; Modify: `homeapp/embed.go` (`//go:embed web/chat.html web/client.js web/orbit.html web/orbit.js`), `hermes/install.sh`, `hermes/connect.py`, `hermes/study-coach/scripts/submit.py` (убрать запасной путь `parents[3]/hub`), `README.md` (если ещё ссылается на python-файлы).
- Delete: `hub/*.py` и `hub/test_*.py` (кроме `hub/test_ui.cjs`), `homeapp/app/*.py`, `homeapp/app/__init__.py`, `homeapp/tests/` (все оставшиеся), `homeapp/requirements.txt`, `homeapp/Dockerfile.base`, `orbit/*.py`, `orbit/requirements.txt`, `lab-bridge/lab_bridge.py`, `lab-bridge/catalog.py`, `lab-bridge/test_catalog.py`, `parity/` (весь каталог: harness сверяет с Python, который удалён), `internal/orbit/testdata/gen_cases.py` (генератор ссылался на `orbit/routes.py`; JSON-кейсы остаются).

**Steps:**
- [ ] `git mv`/`git rm` по списку; проверить `hermes/install.sh`: `cp study-coach/scripts/submit.py study-coach/scripts/coursekit.py "$target/scripts/"`; `hermes/connect.py`: `shutil.copyfile(root/"study-coach"/"scripts"/"coursekit.py", target/"scripts"/"coursekit.py")`.
- [ ] Проверка: `go build ./... && go vet ./... && go test ./...`; `python3 -m unittest discover -s hermes` (из корня — 5 тестов: test_connect, test_delivery); `git grep -n "from app\." -- '*.py'` пусто; `git grep -n "hub/coursekit"` пусто; `ls hub lab-bridge orbit homeapp` — только ожидаемое (web/Dockerfile/embed.go и т.д.).
- [ ] Commit: `cutover: удалить Python-сервисы, coursekit в hermes/study-coach, статика homeapp в web/`.

### Task 34: Cutover на .100 (вечер с владельцем)

**Files:** серверная сторона; Modify: `audit-2026-12-23.md` (запись).

**Steps:**
- [ ] Перед вечером: `git switch main && git merge --ff-only go-rewrite && git push origin main && git push server main`.
- [ ] 0. Бэкап на .100 (`umask 077`): tar баз/compose/юнитов/`/opt/{orbit,lab-bridge,home-catalog}` в `/home/debian/backup-go-<ts>.tgz`; `docker tag` текущих образов studio и `homeapp/api:1` в `:py-backup` (имена проверить `docker images`).
- [ ] 0б. Серверные копии deploy: `deploy/homeapp/docker-compose.yml` → `/media/debian/service_disk/homeapp/`, `deploy/lab-bridge/scripts/update-homeapp.sh` → `/opt/lab-bridge/scripts/` (root:root 0755), юниты `lab-bridge`/`orbit`/`home-catalog` → `/etc/systemd/system/` (с бэкапами), `systemctl daemon-reload`.
- [ ] 1. hub: `sudo -n /opt/lab-bridge/scripts/update-hub.sh` → `/health`, `/entry`, `/state` (сервис-токен), `/`, виджеты «Студия/Материал/viblearn» (getData ok), браузер.
- [ ] 2. homeapp: `sudo -n /opt/lab-bridge/scripts/update-homeapp.sh` → `/health` в `home-api`, `/studio/state` с токеном (401 без), `/lab/modules/status`, виджеты, чат (вопрос-ответ), orbit-ui.
- [ ] 3. lab-bridge: `systemctl stop lab-bridge`, положить `/opt/lab-bridge/lab-bridge` (root:homeagent 0755), `systemctl start`, проверить `/health`, `/services/status`, `/modules/status`, `/updates/status`, `/network/status` (токеном из `/etc/lab-bridge.env`).
- [ ] 4. orbit: `systemctl stop orbit`, `/opt/orbit/orbit` (root:orbit 0755), `systemctl start`, `GET /api` (localhost), `/api/qr/{uid}`, `/sub/<реальный токен>` не логировать (только код/размер).
- [ ] 5. home-catalog: `systemctl stop home-catalog` (или по сокету), `/opt/home-catalog/catalog` (root:root 0755), `systemctl start`, `/lab/catalog` через homeapp, доска `apps`.
- [ ] 6. После подтверждения: убрать Python-файлы/venv из `/opt/{orbit,lab-bridge,home-catalog}` (бэкап есть).
- [ ] 7. `audit-2026-12-23.md`: запись (что, чем проверено, откат); commit + push origin/server.
- [ ] Откат (при сбое любого шага): hub/homeapp — вернуть `:py-backup` теги + старые compose из бэкапа, `up -d --no-deps`; lab-bridge/orbit/home-catalog — вернуть `ExecStart` на Python-версию из `/opt` (не удалены до шага 6), `daemon-reload`, restart. Данные не откатываются (§5.11).
