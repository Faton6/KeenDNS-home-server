# AI Home Lab: переписывание сервисов на Go — дизайн

Дата: 2026-12-25. Статус: утверждён владельцем 25.12.2026 (home-catalog включён пятым сервисом);
реализация — по плану `docs/superpowers/plans/2026-12-25-go-rewrite.md`.
Ветка для работ: `go-rewrite` (ответвление от `main`).

## 1. Смысл и зачем

AI-Home-Lab — домашняя лаборатория на Debian (`192.168.1.100`): Контур/Студия/viblearn (`hub`),
адаптер виджетов Homarr (`homeapp`), хост-мост (`lab-bridge`), менеджер VPN-подписок (`orbit`) и
локальный каталог приложений (`home-catalog`, сейчас лежит как `lab-bridge/catalog.py`). Всё это
написано на Python разными способами (wsgiref, FastAPI, ThreadingHTTPServer), обросло заплатками,
мёртвыми файлами и разными окружениями (venv, requirements, два базовых docker-образа).

Задача — переписать сервисы на Go одним залпом: пять статических бинарников вместо Python-процессов,
прежние HTTP-контракты и файлы данных, меньше зависимостей и мёртвого кода. Python-код сервисов
после переключения удаляется.

Честно про скорость: все пять сервисов — сетевые адаптеры/прокси и обёртки над внешними командами;
CPU-bound нагрузки, где Python заметно проигрывает, у них нет. Выигрыш — в одном статическом
бинарнике без venv и requirements, в старте и памяти, в параллельности там, где сейчас потоки или
asyncio, в отсутствии зоопарка фреймворков. Не ждать «в 10 раз быстрее».

## 2. Цели, не-цели, анти-цели

Цели:

- **G1. Поведенческий паритет.** Те же порты, пути, методы, коды ответов, JSON-формы, заголовки,
  куки, CSP, лимиты тел. Существующие виджеты Homarr (homarr_sync управляет 13 элементами),
  UI Контура, чат (`home-chat`), orbit-ui, deploy-скрипты и KeenDNS-домены работают без правок
  своей конфигурации.
- **G2. Совместимость данных.** Те же имена env-переменных; те же файлы состояния и SQLite-базы,
  существующие данные читаются и пишутся на месте, без миграций: `hub.sqlite`, `media/`,
  `connections.json`, `push.pem` (том `studio-data`), `orbit.db`, `messages.sqlite` (chat),
  `ideas.sqlite`, `/var/lib/lab-bridge/{audit.log,updates.json,modules.json}`,
  `catalog-job.json`, `catalog-domains.json`.
- **G3. Один Go-модуль** в корне репо; бинари `cmd/hub`, `cmd/homeapp`, `cmd/lab-bridge`,
  `cmd/orbit`, `cmd/home-catalog`; статика встроена (`go:embed`); внешние зависимости — короткий
  закреплённый список (см. §5.2).
- **G4. Проверка.** Все существующие сценарии тестов перенесены в Go 1:1 (hub 46, homeapp 34,
  orbit 8, lab-bridge 6 = 94) и зелёные; плюс дифференциальная сверка Go⇄Python на одинаковых
  данных; плюс живая проверка на сервере после выкладки.
- **G5. Чистка.** После cutover Python-код сервисов, их тесты, requirements и старые Dockerfile
  удалены; мёртвые файлы удалены; README и deploy-доки обновлены под Go.
- **G6. Откат.** Любой сервис можно вернуть на Python-версию без потери данных: старые образы
  получают тег `py-backup`, Python-исходники в `/opt` не удаляются до подтверждения, старые
  compose/юниты сохраняются в бэкапе.

Не-цели:

- Не трогаем штатный Homarr (образ, доски, виджеты, темы), `manager.py`, `tools/homarr`,
  `deploy/orbit/export_catalog.py` (работает на VPN-сервере), `hermes/`, `configure_studio.py`,
  `studio.sh` (кроме строки diagnose), firewall и роутер, данные Immich/Nextcloud.
- Никаких новых функций и редизайна UI.
- Никаких изменений схем SQLite и форматов файлов состояния.
- Не переносим Python-утилиты и тесты manager.py.

Анти-цели (провал, даже если формально «работает»):

- виджет Homarr получает не тот JSON или ломается;
- данные теряются или требуют ручной миграции;
- Python удалён, а откатиться некуда;
- «заодно улучшили» контракт, и что-то отвалилось.

## 3. Ограничения

- Сервер `192.168.1.100`: Debian, docker + compose v2, **Go нет**. WSL kali: системный go 1.24.9,
  в кэше модулей распакован рабочий go 1.26.6
  (`/home/kali/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.6.linux-amd64/bin/go`, с
  `GOTOOLCHAIN=local`), docker 28.5.2. Сеть медленная: `proxy.golang.org` ~60 КБ/с,
  `goproxy.cn` ~210 КБ/с, `go.dev` ~90 КБ/с.
- Все сервисы живые; данные в работе; секреты только в env-файлах на сервере (`/etc/homeapp/*.env`,
  `/etc/lab-bridge.env`, `/etc/orbit/catalog.env`, `hub/hub.env`), в репо/доки/коммиты не попадают.
- Деплой-чеккаут на сервере `/media/debian/service_disk/home_service` тянет `origin/main` из
  bare-зеркала `/home/debian/git/home-lab.git`; с Windows пушим в `origin` (GitHub) и `server`
  (bare) — см. скилл `ai-home-lab`.
- В рабочем дереве уже есть незакоммиченная правка `deploy/orbit/orbit-fw.service` (не наша).
  Её не потерять: закоммитить отдельно до ветки либо оставить как есть; в Go-коммиты не мешать.
- Один разработчик + агент; проверка на живом сервере обязательна (правила скилла `ai-home-lab`).

## 4. Рассмотренные пути

- **A. Перенос по одному сервису (strangler).** Go-модуль в репо, сервисы переезжают по очереди,
  Python удаляется по мере замены. Прод не страдает, откат по сервису; минус — дольше и долго
  живут два языка. Отклонён: владелец выбрал залп.
- **B. Три сервиса вместо четырёх** (растворить `homeapp` в `hub`/`lab-bridge`). Меньше процессов,
  но придётся перенастраивать все виджеты Homarr (`homarr_sync`) и исчезает узкая граница
  безопасности (homeapp — единственный, кто держит widget-токен; hub торчит в KeenDNS, lab-bridge
  умеет sudo). Отклонён.
- **C. Большой залп в ветке — выбран.** В ветке `go-rewrite` все сервисы переписаны, покрыты
  тестами и сверены с Python; затем один вечер: merge → деплой всех сервисов → удаление Python.
  Риск снимается дифференциальной сверкой Go⇄Python (Python — эталон, пока не удалён), бэкапами
  и откатом по сервису из §5.11.

Решения владельца: язык — Go; объём — `hub`, `homeapp`, `lab-bridge`, `orbit` плюс включённый
отдельным решением `home-catalog` (Homarr не трогать); неиспользуемые файлы удалить; путь — большой
залп.

## 5. Дизайн

### 5.1 Раскладка репозитория (итог после cutover)

```
go.mod, go.sum, .dockerignore         module github.com/Faton6/home-lab
cmd/hub/main.go                       Контур :8787 + фоновые воркеры; подкоманды diagnose | healthcheck
cmd/homeapp/main.go                   подкоманды: api | chat | orbit-ui
cmd/lab-bridge/main.go                хост-мост :8790 + планировщик модулей
cmd/orbit/main.go                     Orbit :8765, флаги --host --port
cmd/home-catalog/main.go              socket-activated каталог приложений
internal/
  jsonx/    JSON как у Python (SetEscapeHTML(false), без \n в конце), строгий разбор тел, сравнение для тестов
  httpx/    HTTP-клиент (Proxy: nil, редиректы по месту, таймауты), unix-socket транспорт, middleware
  hub/      store.go state.go actions.go jobs.go study.go coursekit.go publish.go media.go
            connections.go gateway.go push.go server.go
  homeapp/  api.go lab.go chat.go orbit_ui.go ideas.go learning.go calendar.go catalogclient.go hubclient.go
  bridge/   server.go services.go hermes.go omniroute.go localai.go weekbackup.go network.go
            updates.go modules.go state.go sanitize.go
  orbit/    store.go app.go routes.go trusted.go qr.go download.go
  catalog/  self-host каталог: приложения, план/установка, домены
  fernet/   минимальный Fernet (расшифровка с TTL и timestamp; только stdlib)
hub/        web/ (статика + embed.go), embed.go (web + first.json + brief.md), test_ui.cjs, Dockerfile
homeapp/    web/ (chat.html client.js orbit.html orbit.js + embed.go), Dockerfile
orbit/      index.html + embed.go
deploy/     обновлённые Dockerfile-цели/юниты/compose/скрипты (см. §5.9)
manager.py, tools/homarr/, hermes/, deploy/orbit/export_catalog.py, configure_studio.py, studio.sh,
docs/, README.md, STUDIO*.md, STUDY.md, audit-*.md, ТЗ  — остаются
```

Пока идёт работа в ветке, Python-каталоги (`hub/*.py`, `homeapp/app`, `orbit/*.py`,
`lab-bridge/*.py`) остаются на месте как эталон и удаляются одним коммитом cutover (§5.12).
Модуль называется `github.com/Faton6/home-lab`; Go 1.26.x, в `go.mod` `go 1.26.0`.

### 5.2 Зависимости (версии закреплены в go.mod/go.sum)

| Модуль | Версия | Зачем | Почему не stdlib |
|---|---|---|---|
| `modernc.org/sqlite` | v1.64.0 | SQLite в hub, orbit, homeapp (chat, ideas) | чистый Go без cgo: `CGO_ENABLED=0`, статический бинарь, без gcc в образах; обычный `database/sql` |
| `github.com/SherClockHolmes/webpush-go` | v1.4.0 | Web Push (VAPID ES256 + RFC 8291) для напоминаний viblearn | своя реализация шифрования — риск; ключ берём существующий `DATA/push.pem` (PKCS8 PEM → DER base64url), публичный ключ `/study publicKey` не меняется |
| `golang.org/x/net` | v0.65.0 | IDNA/punycode в `orbit/routes.go` | в stdlib нет |
| `github.com/skip2/go-qrcode` | v0.0.0-20200617195104-da1b6568686e | матрица QR для `/api/qr/{uid}` | SVG рисуем сами по матрице |
| `github.com/google/uuid` | v1.6.0 | разбор UUID в VLESS-ссылке как `uuid.UUID(...)` | мелочь; допустимо вручную |

Всё остальное — stdlib: `net/http` (ServeMux с методами и `{param}`), `database/sql`, `archive/zip`,
`crypto/*`, `os/exec`, `embed`, `time/tzdata` (встраиваем зону). Fernet — свой `internal/fernet`
(~80 строк, только stdlib) с тестом на фикстуре, сгенерированной Python `cryptography`.
Toolchain: Go 1.26.6 — образ сборки `golang:1.26-bookworm`; локально в WSL — распакованный
`…/toolchain@v0.0.1-go1.26.6.linux-amd64/bin/go` с `GOTOOLCHAIN=local` (системный go 1.24.9
не годится: зависимости требуют `go 1.26.0`). Для загрузок модулей задавать
`GOPROXY=https://goproxy.cn,https://proxy.golang.org,direct` — прямой proxy.golang.org медленный.

### 5.3 Общие правила паритета (грабли)

- **JSON.** `encoding/json` экранирует `<`, `>`, `&` — везде `Encoder.SetEscapeHTML(false)` и без
  завершающего `\n` (как `json.dumps(..., ensure_ascii=False)`). Порядок ключей — как в структурах
  (близко к Python); тесты сравнивают семантически.
- **Числа.** id/счётчики — int64; при разборе произвольных JSON — `Decoder.UseNumber()`; `bool` не
  считается числом (в Python `type(x) is int` — отдельная проверка).
- **Формы ошибок.** `homeapp api`: валидация → 422 `{"detail":"invalid request"}` (кастомный
  обработчик в `main.py`), `HTTPException` → `{"detail":"<строка>"}`. `chat`/`orbit-ui`: дефолтная
  форма FastAPI (список) — воспроизвести то, что реально ждёт клиент, проверить тестами. `orbit`:
  `{"detail":"<строка>"}`. `lab-bridge`: `{"error":"..."}`. `hub`: как в `server.py` (текстовые
  коды, местами `{"error":...}` / `{"field":...}`).
- **Валидация тел.** Модели `homeapp` (`studio.Strict`, learning, ideas, catalog, Orbit*): лишние
  поля запрещены, строгие типы (`extra=forbid`, `strict=True`) → 422. `orbit.Change`: лишние поля
  игнорируются (дефолт pydantic). `lab-bridge` POST: тело читается только если
  `0 < Content-Length <= 4096`, иначе пустое (квирк сохранить).
- **HTTP-клиент.** Python `requests`/`httpx` с `trust_env=False` игнорируют прокси-переменные —
  в Go `http.Transport{Proxy: nil}`. Редиректы — ровно как в Python: где `allow_redirects=False` /
  `follow_redirects=False` (почти все вызовы) — не следовать (`CheckRedirect` → `ErrUseLastResponse`).
  Таймауты — как в исходнике (12, 25, 45, 100, 240, 300, 900 с и т.д.).
- **Unix-сокеты.** `HERMES_SOCKET` (hub → Hermes gateway: `http.Host = 127.0.0.1:8642`) и
  `/run/home-catalog/api.sock` (homeapp → catalog: `Host: catalog`) — `http.Client` с `DialContext`
  на unix. Для `HERMES_SOCKET` сокет авторитетен, без отката на URL.
- **SQLite.** Те же DDL-строки, `busy_timeout` 10 с; запись — `BEGIN IMMEDIATE`, чтение — `BEGIN`.
  При старте — те же правки: `jobs running → 'Прервано при перезапуске'`,
  `posts sending → unknown, rev+1`, seed поста из `first.json` при пустой `posts`. На этапе сверки
  Go и Python не запускать на одном файле одновременно.
- **Поиск в `/state` hub.** Python регистрирует sqlite-функцию `matches` (casefold-подстрока по
  `title,source,check,tg,x,li,ig`). В Go — отфильтровать на стороне приложения после SQL-условий
  либо зарегистрировать функцию; итог (total/pages/страница) обязан совпасть. Тест на кириллицу.
- **Время.** `TZ` (по умолчанию `Europe/Istanbul`), импорт `time/tzdata`; форматы `dd.mm HH:MM`
  (lab-bridge `stamp`), `Готово N из M · ...`, ISO-даты, `last-success` без зоны = UTC, дни недели
  ISO 1..7 (0 = выключено).
- **Подписи.** Везде `hmac.Equal` там, где был `compare_digest`; `ticket(name,exp)` =
  hex(HMAC_SHA256(HUB_PASSWORD, "name/exp")). `origin()` из `PUBLIC_URL` — те же правила
  (https, без пути/юзерпароля/query/fragment, `:443` срезается).
- **Строки.** `casefold` ≈ `strings.ToLower` для ru/en; `strip` ≈ `TrimSpace`;
  `" ".join(split())` в `ideas.normalized`.
- **Regex.** RE2 без lookbehind: `catalog.published()` (`(?<![\d.])`) переписать разбором; `(?i)` и
  эмодзи-классы работают.
- **Адреса.** `orbit/routes.go`: `hostname()`/`normalize_routes()` — эквивалент Python `ipaddress`
  (strict-сети, канонический вид, `is_global`/`is_multicast`), punycode через `x/net/idna`;
  таблица кейсов из Python — в тестах.
- **Base64/BOM.** urlsafe-декод с добавлением `=` до кратности 4; снимать UTF-8 BOM (как `utf-8-sig`).
- **Статика.** Отдавать как Python: `.js → application/javascript`, `.html → text/html; charset=utf-8`,
  `.css`, `.svg`, `.webmanifest`; HEAD без тела; статика hub отдаётся **до** проверки пароля.
- **Range.** `/media/*`, `/delivery/*` в hub: 206/416, `Accept-Ranges`, `Content-Range` — как сейчас.
- **Стрим чата.** NDJSON: `{"chunk":"..."}\n` на токен, `{"thread":"..."}\n` в конце,
  `{"error":true}\n` при сбое; flush после каждого чанка; один активный стрим (второй → 409);
  перепроверка владельца не реже 5 с; никаких access-логов (в URL бывают токены — orbit `/sub/*`!).
- **Рантайм-настройки.** `connections.load()` накладывает сохранённые значения из
  `connections.json` поверх env: нужна обёртка `env(key)` с overrides; `persist()` — атомарно
  (temp в том же каталоге + `os.Rename`); `alerts()`/`configured()` — та же цепочка.
- **Состояние на диске.** `updates.json`, `modules.json`, `catalog-job.json`, `catalog-domains.json`,
  `connections.json` — атомарная запись temp+replace, те же права.
- **Внешние команды.** `sudo -n` argv — дословно как в Python (sudoers перечисляет точные пути и
  аргументы): `sudo -n /usr/bin/systemctl <action> <unit>`, `sudo -n -u debian /usr/bin/cat <path>`,
  `sudo -n /usr/bin/cat <path>`, `sudo -n /opt/lab-bridge/scripts/<script>`. Таймауты те же.
- **Валидация заголовков hub.** POST требует `X-Home: 1`, `Content-Type: application/json`, размер
  тела `0 < n < 950000` для `/agent/study` и `/study`, иначе `< 100000`; `GET /state` с
  сервис-токеном разрешён, прочие GET с сервис-токеном — 403 (`service_allowed`).
- **Логи.** Как в Python: без access-логов (uvicorn `--no-access-log`, WSGI молчит); ошибки — в stderr.
- **Завершение.** По SIGTERM — штатный `http.Server.Shutdown` (данные в транзакциях, потерь нет).

### 5.4 hub (cmd/hub)

Контур/Студия/viblearn. Порт 8787 в контейнере `studio`; наружу через KeenDNS; в сети `cloud` видит
Immich, nextcloud, collabora; том `studio-data` → `/data` (`DATA`).

Маршруты (как `hub/server.py`): `GET /health`, `GET /entry`, статика `/`, `/index.html`, `/ui.js`,
`/ui.css`, `/icon.svg`, `/app.webmanifest`, `/study.js`, `/study.css`, `/sw.js`; `POST /pair`;
`POST /login`, `GET/POST /connections`, `POST /logout`; `POST /study`; `POST /diagnose`;
`GET /state`; `POST /action`; `GET /export/{id}?rev=`; `GET /delivery/{exp}/{mac}/{name}`;
`GET /media/{name}`; `POST /agent/study`.

Авторизация: `HUB_PASSWORD` ≥16 иначе 503 на всё кроме health/entry/статики; сессия — кука `hub`
(SameSite=Strict, HttpOnly, 12 ч, в памяти); `/login` — не более 10 неудач за 60 с → 429;
сервис-токен `STUDIO_SERVICE_TOKEN` (Bearer) — только `GET /state` и POST `/study` с
`op ∈ {catalog,read,answer,clock}` и `/action` с
`action ∈ {save,reject,restore,cancel,generate,retry,slot}`; `/pair` и `/agent/study` — pairing-токен
(`STUDY_AGENT_TOKEN` или выданный `device`); `/delivery/*` — только при `LIVE=1`, `exp < now`,
валидный HMAC-билет.

Фоновые циклы (как `jobs.start()`/`study.start()`/probe): dispatch 3 с, generate 8 с, bot 15 с
(Telegram `getUpdates`, команды `/media`, `/paper|/win|/project`), probe 60 с (homes health),
study.generate 5 с, study.remind 60 с (порог `studyClock`, Web Push), study.sync 300 с (GitHub).

Хранилище: `DATA/hub.sqlite` (posts, jobs, settings; study: courses, lessons, attempts),
`DATA/media/`, `DATA/connections.json`, `DATA/push.pem`.

Внешние: Immich (поиск/альбомы/скачивание оригиналов ≤600 МБ), ffmpeg (render/thumb — фильтр и
аргументы дословно), Hermes gateway (URL или unix-сокет), DeepSeek (`coursekit.ask`, JSON-ответы),
Telegram (уведомления/публикации/getUpdates), X/LinkedIn/Instagram (publish), Immich/Nextcloud/
Collabora/Portainer (probe/diagnose), GitHub API (COURSE_REPO), Web Push.

Демо-курсы (`study.demo`) с текстами и `first.json`/`brief.md` — перенести дословно.
Подкоманды: `hub` (сервер), `hub diagnose` (печатает `name · status` как `studio.sh`),
`hub healthcheck` (GET `127.0.0.1:8787/health`, код возврата).
Web-статика, `first.json`, `brief.md` встраиваются в бинарь; URL не меняются (`hub/web/` остаётся
на месте, `hub/test_ui.cjs` продолжает работать).
Dockerfile: `golang:1.26-bookworm` → `debian:bookworm-slim` + `ffmpeg ca-certificates tzdata`,
uid 10001 `studio`, `/data`; `read_only` контейнера как сейчас; healthcheck
`["CMD","/app/hub","healthcheck"]`. `compose.studio.yml`: `build: {context: ., dockerfile: hub/Dockerfile}`;
`studio.sh`: diagnose через `/app/hub diagnose`.
Тесты: `hub/test_{hub,connections,study}.py` (46) → `internal/hub/*_test.go`.

### 5.5 homeapp (cmd/homeapp)

Один образ `homeapp/api:1`, три приложения-подкоманды:

- `homeapp api` — `:8080` (сети `homeapp` + `mgmt`), env `/etc/homeapp/api.env`.
- `homeapp chat --host 192.168.1.100 --port 7576` — `network_mode: host`, env `chat.env`.
- `homeapp orbit-ui --host 192.168.1.100 --port 7577` — `network_mode: host`, env `orbitui.env`.

`api` (роуты как в `main.py`/`studio.py`/`learning.py`/`ideas.py`/`calendar_feed.py`/`lab.py`/`catalog.py`):
`GET /health`; `/studio/state`, `/studio/posts/{id}/action|save`, `/studio/generate`, `/studio/retry`,
`/studio/slot`; `/studio/ideas` (GET/POST), `/studio/ideas/{id}/archive`; `/studio/courses`,
`/studio/courses/{cid}/lessons/{idx}`, `/studio/courses/{cid}/lessons/{idx}/quiz|answer`;
`/calendar/{token}.ics`; `/lab/hermes/status|logs|{action}`, `/lab/jobs/{id}`, `/lab/services`,
`/lab/omniroute/status|errors|new-key|keys|keys/{id}/revoke|{action}`,
`/lab/weekbackup/status|logs|{action}`, `/lab/network/status`, `/lab/local-ai/status|wol`,
`/lab/orbit/state|change|users|users/{uid}/{rotate,remove,endpoint}|providers|providers/{pid}/edit|{op}|rules|usage`,
`/lab/updates/status|{target}|{target}/fix`, `/lab/modules/status|{name}/{action}`,
`/lab/catalog`, `/lab/catalog/plan|install|domain`.

Авторизация `api`: `HOMEAPP_WIDGET_TOKEN` (Bearer, ≥32 и не равен `STUDIO_SERVICE_TOKEN`/
`HOMEAPP_CALENDAR_TOKEN`) на `/studio/*` и `/lab/*`; `writable` = `HOMEAPP_OWNER_WRITES=1`;
календарь — свой токен в пути (404 при несовпадении или совпадении с другими токенами).
Прокси: к hub — `STUDIO_INTERNAL_URL` + `STUDIO_SERVICE_TOKEN`, `X-Home: 1`, 12 с; 400/409 → 409;
`error` в ответе `/study` → 409; прочее → 502. К lab-bridge — `LAB_URL`, `LAB_TOKEN_READ` (GET) /
`LAB_TOKEN_CONTROL` (POST), 25 с; 400/409/422 — код и `error` как есть, 401 → 502, 404 → 404,
≥400 → 502. К orbit — `ORBIT_URL`, `X-Orbit: 1`; 400/409/503 как есть, 404 → 404, ≥400 → 502.
К catalog — unix-сокет `/run/home-catalog/api.sock`, POST, 48 с; недоступен → 503.

`chat`: SQLite `CHAT_DB` (`/data/messages.sqlite`), таблица
`turns(id, owner, thread, question, reply)`, миграция `ALTER TABLE ... ADD COLUMN profile`;
владелец `CHAT_OWNER`; сессия Homarr проверяется по кукам `*.session-token`/`*-session-token`
на `http://192.168.1.100:7575/api/auth/session`; POST требует `Origin: http://192.168.1.100:7576`
и `X-Home-Chat: 1`; Host только `192.168.1.100`; CSP как в `chat.py`. Стрим к Hermes
`127.0.0.1:8642` (`CHAT_KEY`): `/p/{profile}/v1/chat/completions`, `model=profile` для
`profile ∈ CHAT_PROFILES`, иначе `/v1/chat/completions`, `model=hermes-agent`; контекст — последние
6 пар сообщений (`reply` обрезан до 6000); одна активная генерация. Роуты: `GET /`, `GET /client.js`,
`POST /history`, `POST /send`.

`orbit-ui`: владелец `ORBIT_OWNER`, `Origin: http://192.168.1.100:7577`, `X-Home-Orbit: 1`,
Host `192.168.1.100`; прокси `/api/state`, `/api/qr/{uid}`, `/api/change` (тело ≤ 4.2 МБ).

`ideas`: `IDEA_DATABASE` (`/data/ideas.sqlite`), страницы по 12, `normalized` unique,
`idea_activity.seq`, archive.
`learning`: проекции `courses`/`lessons`/`quiz`/`answer` из hub `/study` с валидацией и лимитами
как в `learning.py` (PAGE_SIZE 4, лимиты блоков).
`calendar`: iCal с CRLF, события подготовки и публикации, зона из `state.zone`
(`Europe/Istanbul`/`UTC`, иначе 502).
Env — как в `deploy/homeapp/api.env.example`, `deploy/homeapp/README.md` и `/etc/homeapp/*.env`.

Dockerfile: multi-stage Go → `debian:bookworm-slim` (+`ca-certificates`, `tzdata`); `CMD ["/app/homeapp","api"]`.
`deploy/homeapp/docker-compose.yml`: команды `chat`/`orbit-ui` — бинарь с флагами; том
`/run/home-catalog` остаётся. `update-homeapp.sh`: fetch/reset репо в `home_service` (как в
`update-hub.sh`, с `safe.directory`) → `docker build -f homeapp/Dockerfile -t homeapp/api:1 .` →
`docker compose up -d api chat orbit-ui`.
Тесты: `homeapp/tests` (34) → `internal/homeapp/*_test.go` с фейковыми hub/bridge/orbit/Hermes
через `httptest`.

### 5.6 lab-bridge (cmd/lab-bridge)

Хост-мост, systemd-юнит `lab-bridge.service` (user `homeagent`), слушает `LAB_HOST:LAB_PORT`
(по умолчанию `172.30.0.1:8790`), токены `LAB_TOKEN_READ` (GET) / `LAB_TOKEN_CONTROL` (POST),
оба ≥32 и разные, состояние `LAB_STATE_DIR=/var/lib/lab-bridge`.

Маршруты как в `_get`/`_post`: `GET /health`, `/disk`, `/services/status`, `/hermes/status|profiles|logs`,
`/omniroute/status|errors|new-key`, `/host/local-ai/status`, `/weekbackup/status|logs`,
`/network/status`, `/updates/status`, `/modules/status`, `/jobs/{id}`; `POST /hermes/{start|stop|restart}`,
`/omniroute/{start|stop|restart}`, `/omniroute/keys`, `/omniroute/keys/{id}`, `/weekbackup/{local|cloud|verify}`,
`/updates/{hub|homarr|immich|homeapp}`, `/updates/{target}/fix`, `/modules/{name}/{on|off}`,
`/wol/local-ai`.

Логика (переносить 1:1): jobs с pruning до 150; `start_action` (systemctl через sudo, audit);
`show()` разбор `systemctl show`; `uptime_of` (`ps etimes`); OmniRoute-адаптер (пароль из
`~/.omniroute/.env` через `sudo -n -u debian cat`; сессия-cookie 30 мин; 429 → `blocked_until` по
`Retry-After`; 401 → пауза 180 с; вызовы, ошибки, одноразовый ключ 300 с); local-AI (ping/tcp 22/8080,
ssh-проба, проверка модели, WoL UDP-broadcast на 255.255.255.255:9, окно опроса);
weekbackup (`sudo -n cat` last-success и `/etc/weekbackup/.env`, `journalctl`, таймеры `systemctl show`);
network (дефолтный маршрут, `ping -c 3` до шлюза и 1.1.1.1, `getent hosts ya.ru` с замером,
`ip neigh` только по интерфейсу, `/proc/net/dev` с предыдущим замером); updates
(сценарии `update-<target>.sh` через sudo, 30 мин, хвост, `updates.json`, audit; ИИ-воркер
`/p/{HERMES_FIX_PROFILE}/v1/runs` + опрос каждые 5 с до 30 мин, авто-approval до 20 раз,
автоповтор обновления после успеха); modules (`module-status.sh`, `module.sh`, ожидание фактического
состояния до 12 с, планировщик каждые 10 с, ретрай +60 с, `modules.json`, audit); `sanitize`
секретов; `stamp()`, `duration_text()`, тексты и ключи ответов — дословно.

Linux-специфика: `syscall.Statfs` для диска, UDP-broadcast для WoL, `/proc/net/dev`, разбор вывода
`ping`/`ip`/`systemctl`/`journalctl` (строки — как сейчас).
Деплой: `/opt/lab-bridge/lab-bridge` (root:homeagent 0755); юнит
`ExecStart=/opt/lab-bridge/lab-bridge`; `EnvironmentFile=/etc/lab-bridge.env`, user/группа,
`ProtectSystem=full`, `UMask=0077` — как сейчас; скрипты в `/opt/lab-bridge/scripts` не меняются.
Тесты: перенос `test_catalog.py` (6) идёт в `internal/catalog`; для bridge — тесты парсеров
(`sanitize`, `duration_text`, ping/route/neigh, `omni_status` на фейках), jobs/prune, scheduler
через PATH-шимы `systemctl/journalctl/ping/ip/getent/sudo/ps/ssh`.

### 5.7 orbit (cmd/orbit)

Менеджер подписок VLESS. Флаги `--host` (по умолчанию `127.0.0.1`), `--port` (8765); env
`ORBIT_DB` (`/var/lib/orbit/orbit.db`), `ORBIT_PUBLIC` (база ссылок), `ORBIT_CATALOG_URL`,
`ORBIT_CATALOG_KEY` (`/etc/orbit/catalog.key`).

БД: схемы `trusted.SCHEMA` + `users`, `providers`, `usage`, `service_networks`, `config` (seed
`["telegram","instagram","youtube"], [], 0`), `PRAGMA foreign_keys=ON`, `BEGIN IMMEDIATE`.

Маршруты: `GET /` (index.html из embed), `GET /api`, `GET /api/qr/{uid}` (SVG), `POST /api`
(`Change`: `refresh-trusted`, `refresh`, `provider`, `edit`, `usage`, `reset`, `rules`, `remove-user`,
`remove-provider`, `rotate`, `user`), `GET /sub/{token}` (JSON-массив двух профилей, заголовки
`profile-title: Orbit`, `profile-update-interval: 1`; `modern`-развёртка VLESS; 404/503 с detail).
Middleware: для всего кроме `/sub/` — Host ∈ {`localhost`,`127.0.0.1`,`testserver`,`172.30.0.1`},
при заданном `ORBIT_CATALOG_URL` — source IP ∈ {`127.0.0.1`,`::1`,`172.30.0.1`,`172.30.0.2`}, POST
требует `X-Orbit: 1`; ответы — `Cache-Control: no-store`, `Referrer-Policy: no-referrer`,
`X-Frame-Options: DENY`. `Change` — дефолтная pydantic-валидация (лишние поля игнорируются).

Логика: `routes.go` (порт `routes.py` 1:1: SERVICES/SHARED/DEDICATED/SERVICE_CIDRS, `normalize_routes`,
`route_targets`, `hostname`, `vless`, `feed`, `eligible`, `build`) — чистые функции + таблица кейсов
из Python; `trusted.go` (fetch https с `Cache-Control: no-cache`, `Accept-Encoding: identity`, лимит
2 МБ; Fernet-декод с TTL 1800 и timestamp; `refresh` не откатывает снапшот на более старый issued;
`read`, `require_account`, `link_user`, `address`); `download()` (https:443 без userinfo, резолв,
проверка IP, пиннинг IP с SNI/Host исходного домена, таймаут 12 с, identity, лимит 4 МБ, BOM);
`update(pid)`; циклы sync (провайдеры раз в 300 с, если `checked < now-12h`) и sync_trusted (300 с).
QR: матрица через `skip2/go-qrcode`, SVG — по матрице (как `SvgPathImage`), содержимое
`BASE + "/sub/" + token`.
Деплой: `/opt/orbit/orbit` (root:orbit 0755); юнит
`ExecStart=/opt/orbit/orbit --host 0.0.0.0 --port 8765`; `ORBIT_DB`/`ORBIT_PUBLIC`/drop-in
`catalog.conf` — без изменений; `venv`, `requirements.txt`, `*.py` на сервере удаляются после
подтверждения; статики рядом нет (index.html встроен).
Тесты: `orbit/test_routes.py` (3) и `test_trusted.py` (5) → Go; фикстура Fernet-токена и ключа
генерируется Python-скриптом один раз и коммитится.

### 5.8 home-catalog (cmd/home-catalog) — решение дизайна

Сейчас это `lab-bridge/catalog.py` — отдельный socket-activated сервис `home-catalog.service`
/`home-catalog.socket` (user `homecatalog`, `SupplementaryGroups=docker`, сокет
`/run/home-catalog/api.sock` 0600 uid 10001), который вызывает `/opt/home-catalog/self-host` и
парсит `ss`/`docker ps`. Его `/lab/catalog*` вызывает homeapp (`api`), а на доске `apps` висит виджет.
Это пятый и самый маленький сервис (~290 строк), но без него пришлось бы оставить Python в проде и
городить смешанный Go↔Python-мост через сокет. **Включён в перенос по решению владельца (25.12.2026).**

Контракт: `POST /catalog`, `/job`, `/plan`, `/install` (202), `/domain`; коды 200 / 409
`{"detail":"..."}` / 503 `{"detail":"..."}`; тело 0 < len ≤ 2048; socket activation —
`LISTEN_PID == os.Getpid()` и `LISTEN_FDS == 1`, слушатель на fd 3 (без активации — выход с
сообщением, как сейчас). Логика 1:1: `catalog()` (`self-host apps list --json`, фильтр id),
`manual()`/SPECIAL, `listening()` (`ss -H -ltn`), `published()` (разбор `docker ps` без
lookbehind), `installed()`, `mappings()` (`INITIAL`, `DOMAINS` в `$HOME`), `save_domain`,
`snapshot`, `job` (running без RUNNING → error), `examine` (`doctor --json`, проверка bind порта),
`install` (таймаут 1800 с), `PLANS` с TTL 300 с, ревизия 52 бита, `RUNNING` один установщик.
Деплой: `/opt/home-catalog/catalog` (root:root 0755); юнит `ExecStart=/opt/home-catalog/catalog`;
socket-юнит без изменений; `/opt/home-catalog/self-host` не трогаем; `lab-bridge/catalog.py` и
`lab-bridge/test_catalog.py` удаляются (тесты переезжают в `internal/catalog`).

### 5.9 Сборка и деплой: какие файлы меняются

| Файл | Изменение |
|---|---|
| `hub/Dockerfile` | multi-stage Go → `debian:bookworm-slim` + ffmpeg/ca-certificates/tzdata; uid 10001; `CMD ["/app/hub"]` |
| `compose.studio.yml` | `studio.build: {context: ., dockerfile: hub/Dockerfile}`; healthcheck `["CMD","/app/hub","healthcheck"]` |
| `studio.sh` | `docker compose exec -T studio python -c ...` → `/app/hub diagnose` |
| `homeapp/Dockerfile` | multi-stage Go → `debian:bookworm-slim`; `CMD ["/app/homeapp","api"]`; `homeapp/Dockerfile.base` удаляется |
| `deploy/homeapp/docker-compose.yml` | `chat.command` и `orbit-ui.command` → `/app/homeapp chat|orbit-ui --host ... --port ...` |
| `deploy/lab-bridge/scripts/update-homeapp.sh` | fetch/reset `home_service` (как `update-hub.sh`) + `docker build -f homeapp/Dockerfile -t homeapp/api:1 .` + up |
| `deploy/lab-bridge/lab-bridge.service` | `ExecStart=/opt/lab-bridge/lab-bridge` |
| `deploy/orbit/orbit.service` | `ExecStart=/opt/orbit/orbit --host 0.0.0.0 --port 8765` |
| `deploy/home-catalog/home-catalog.service` | `ExecStart=/opt/home-catalog/catalog` |
| `.dockerignore` (новый, корень) | `.git`, `homarr`, `manager.log`, `__pycache__`, `*.db`, `docs`, `tools`, `hermes`, `deploy` |
| `deploy/build-binaries.sh` (новый) | сборка статических бинарей (`CGO_ENABLED=0`) в `dist/` через `docker run --rm -v "$PWD":/src -w /src golang:1.26-bookworm go build ./cmd/<name>` |
| без изменений | `deploy/homeapp/homeapp.service`, `hermes-gateway.service`, `deploy/home-manager/*`, `deploy/omniroute/*`, `deploy/lab-bridge/lab-bridge-fw.service`, `sudoers-lab-bridge`, `scripts/*` (кроме `update-homeapp.sh`), `deploy/orbit/catalog.conf`, `export_catalog.py`, `orbit-*.timer/service`, `deploy/home-catalog/home-catalog.socket` |

**Серверные копии deploy-файлов (вне git-чекаута).** На .100 часть изменённых файлов живёт не в
`/media/debian/service_disk/home_service`, а отдельно; при cutover их нужно положить вручную с
бэкапом (шаг 0б в §5.11):

- `/media/debian/service_disk/homeapp/docker-compose.yml` ← `deploy/homeapp/docker-compose.yml`
  (бэкап `docker-compose.yml.bak-go-<ts>` рядом);
- `/opt/lab-bridge/scripts/update-homeapp.sh` ← `deploy/lab-bridge/scripts/update-homeapp.sh`
  (root:root 0755, бэкап `update-homeapp.sh.bak-go-<ts>`). Новая версия делает fetch/reset
  `home_service` как `update-hub.sh` (с `GIT_CONFIG_*`/safe.directory), затем
  `docker build -q -f homeapp/Dockerfile -t homeapp/api:1 .` из корня чекаута и
  `docker compose up -d api chat orbit-ui`. Старый скрипт (rsync `homeapp/` в `backend/`) с
  Go-образом несовместим: в контексте нет `go.mod/cmd/internal`, а старый compose запускает
  `uvicorn` — поэтому обе копии ставятся до шага 2;
- `/etc/systemd/system/lab-bridge.service`, `/etc/systemd/system/orbit.service`,
  `/etc/systemd/system/home-catalog.service` ← файлы из `deploy/` (бэкап рядом), затем
  `systemctl daemon-reload`. Drop-in `/etc/systemd/system/orbit.service.d/catalog.conf` и все
  env-файлы не трогаем;
- `update-hub.sh` не меняется: `compose.studio.yml`, `hub/Dockerfile` и `studio.sh` приезжают в
  чекаут `home_service` через `git reset --hard origin/main`.

Установка бинарей на .100 — вручную по ssh (бэкап старого `/opt/*` → копия бинаря → daemon-reload →
restart), см. §5.11.

### 5.10 Тесты, дифференциальная сверка, живая проверка

1. **Go-тесты.** `gofmt -l` пуст, `go vet ./...`, `go test ./...` (WSL, Go 1.26.6): портированные
   94 сценария + новые на паритетные грабли (JSON-экранирование, strict-валидация, range,
   Fernet, webpush-ключ, парсеры).
2. **Дифференциальная сверка Go⇄Python** (на ветке, пока Python на месте; harness в `parity/`
   удаляется вместе с Python на cutover): одинаковые запросы к обеим версиям на одинаковых
   временных данных, сравнение статусов, заголовков и JSON семантически.
   - `hub`: временный `DATA` с сид-БД; внешние вызовы отключены/замоканы (httptest); матрица
     ~70 запросов: auth-ошибки, `/state` (фильтры, страницы, поиск), `/study` (catalog, read,
     answer, clock, demo, import), `/action` (slot, save, reject, restore, cancel, generate,
     retry), `/export` zip, `/media` range, `/delivery`, `/connections`, `/diagnose` (без сети).
   - `homeapp`: фейковые hub/bridge/orbit/Hermes (`httptest`) + оба сервера: все `/studio/*`,
     `/studio/ideas*`, `/studio/courses/*`, `/lab/*`, `/calendar/*.ics`, `/api/*`, `/send` (SSE),
     валидационные 422 и Strict.
   - `orbit`: таблица кейсов на `routes.py` (vless/feed/normalize_routes/hostname/build/eligible)
     + HTTP на временной копии схемы; trusted — Fernet-фикстура из Python.
   - `lab-bridge`: PATH-шимы `systemctl/journalctl/ping/ip/getent/sudo/ps/ssh` в tmpdir; одинаковые
     GET/POST на обоих.
   - `home-catalog`: fake `$HOME` + шимы `self-host/docker/ss`; сокет-активация — отдельный тест.
3. **Живая проверка** после выкладки — чек-лист §5.11: `/health`, `/entry`, `/state`,
   сервис-токеном, виджеты Homarr (все 13 managed, getData ok), реальный браузер (UI Контура:
   вход/лента/статья/viblearn; чат: вопрос-ответ; orbit-ui; доска apps), `audit`-запись.

### 5.11 Cutover в один вечер и откат

Порядок (после merge ветки в `main` и push в `origin` + `server`):

0. **Бэкап на .100** (`umask 077`): tar баз, compose, юнитов и старых `/opt/*` в
   `/home/debian/backup-go-<ts>.tgz`; `docker tag` текущих образов `studio` и `homeapp/api:1`
   в `:py-backup` (точные имена образов проверить `docker images` до cutover).
0б. **Серверные копии deploy-файлов** (см. §5.9): положить `deploy/homeapp/docker-compose.yml` в
   `/media/debian/service_disk/homeapp/`, новый `update-homeapp.sh` в `/opt/lab-bridge/scripts/`
   (root:root 0755), новые юниты `lab-bridge`/`orbit`/`home-catalog` в `/etc/systemd/system/`
   (каждый с бэкапом), затем `systemctl daemon-reload`. Обязательно до шага 2: старый скрипт
   и старый compose с `uvicorn` несовместимы с Go-образом.
1. **hub**: `update-hub.sh` (fetch/reset, build studio, up -d --no-deps studio) → проверить
   `/health`, `/entry`, `/state` с сервис-токеном, `/`, виджеты «Студия/Материал/viblearn», браузером.
2. **homeapp**: `update-homeapp.sh` (Go-образ, up api chat orbit-ui) → `/health`, `/studio/state`,
   `/lab/modules/status`, виджеты, чат, orbit-ui.
3. **lab-bridge**: stop; положить `/opt/lab-bridge/lab-bridge`; юнит; start → `/health`,
   `/services/status`, `/modules/status`, `/updates/status`, `/network/status`.
4. **orbit**: stop; `/opt/orbit/orbit`; юнит; start → `/api`, `/sub/<токен>` (не логировать),
   `/api/qr/{uid}`, существующие пользователи и каталог на месте.
5. **home-catalog**: stop; `/opt/home-catalog/catalog`; юнит; start (сокет) → `/lab/catalog`
   через homeapp, доска `apps`.
6. **Чистка на сервере** (после успешных проверок): убрать Python-файлы/venv из `/opt/orbit`,
   `/opt/lab-bridge`, `/opt/home-catalog` — только при наличии бэкапа.
7. Запись в `audit-2026-12-23.md`, обновление README/доков, финальный коммит чистки.

**Откат** (любой шаг): hub/homeapp — вернуть тег `:py-backup` и старые compose-файлы из бэкапа
(или `git reset --hard <prev>` + пересборка), `up -d --no-deps`; lab-bridge/orbit/home-catalog —
исходные `.py` остаются в `/opt` рядом с бинарями до подтверждения: вернуть `ExecStart` на Python,
`daemon-reload`, restart. Данные не откатываются: схемы и форматы совместимы.

### 5.12 Чистка файлов

**Удалить сразу (мёртвое, не связано с переносом):**

- `temp/` — архив раннего MVP; README: «не разворачивается»; ссылок из кода/скриптов/тестов нет.
- `trajectory-demo/` — исследовательский скетч; упоминается только в текстах поста `first.json`
  и доков; ничем не запускается.
- `deploy/homeapp/widgets/*.json` (ideas/studio/viblearn) — сгенерированные снимки
  `export_widgets.py`, никем не читаются; определения живут в `tools/homarr/studio_widgets.py`.
- `compose.studio.hermes.yml`, `deploy/studio/contour-hermes.{service,socket}` — на .100 не
  установлены (systemd не знает `contour-hermes`, `/run/contour-hermes` отсутствует), оверлей
  никем не подключается; код-путь `HERMES_SOCKET` в hub остаётся (покрыт тестом).
- `tools/homarr/`: `homarr_compact.py`, `homarr_immich_integration.py`, `homarr_place.py`,
  `homarr_studio_actions.py`, `homarr_studio_v2.py` — legacy-установщики, уже сейчас падают с
  «Legacy installer disabled. Use homarr_sync.py --check instead.»; `orbit_board.py` — старый
  iframe-установщик доски orbit (заменён нативным виджетом, iframe удалён с доски 24.12).

**Удалить при cutover (Python сервисов):** `hub/*.py` (кроме `coursekit.py` — см. ниже) +
`hub/test_*.py` (кроме `hub/test_ui.cjs`); `homeapp/app/*` (статика переносится в `homeapp/web/`),
`homeapp/tests/*`, `homeapp/requirements.txt`, `homeapp/Dockerfile.base`; `orbit/*.py`,
`orbit/test_*.py`, `orbit/requirements.txt`; `lab-bridge/lab_bridge.py`, `lab-bridge/catalog.py`,
`lab-bridge/test_catalog.py`; `docs`-описания Python-структуры — обновить.

**Перенос `coursekit.py` (в коммите cutover).** `hub/coursekit.py` копируют и импортируют
Python-утилиты из `hermes/`, которые остаются: `hermes/install.sh`
(`cp study-coach/scripts/submit.py ../hub/coursekit.py "$target/scripts/"`), `hermes/connect.py`
(`root.parent/"hub"/coursekit.py`), а `hermes/study-coach/scripts/submit.py` ищет `coursekit.py`
рядом с собой (в `hub/` — лишь запасной путь). Поэтому: `git mv hub/coursekit.py
hermes/study-coach/scripts/coursekit.py`; в `hermes/install.sh` —
`cp study-coach/scripts/submit.py study-coach/scripts/coursekit.py "$target/scripts/"`; в
`hermes/connect.py` — `shutil.copyfile(root/"study-coach"/"scripts"/"coursekit.py",
target/"scripts"/"coursekit.py")`; запасной путь на `hub/` в `submit.py` убрать (не обязателен).
`hermes/test_delivery.py` уже добавляет `study-coach/scripts` в `sys.path`, `test_connect.py`
проверяет наличие `scripts/coursekit.py` — оба продолжают работать. До cutover `hub/coursekit.py`
остаётся на месте: им пользуется Python-hub при сверке.

**Оставить (Python вне задачи):** `manager.py`, `tests/test_manager.py`, `tools/homarr/*` (кроме
удалённых), `deploy/orbit/export_catalog.py` + `orbit-export.*`, `hermes/*`, `configure_studio.py`,
`studio.sh`, `deploy/homeapp/clipboard.cjs`, `deploy/homeapp/ideas_snapshot.py`, `hub/test_ui.cjs`,
все юниты/compose/примеры env, документация (`README.md`, `STUDIO*.md`, `STUDY.md`, ТЗ v1/v2/v2.1/v2.3
как история, `audit-*.md`).

**Документация:** обновить `README.md` (структура, состав сервисов, сборка/тесты `go test ./...`),
`deploy/lab-bridge/README.md`, `deploy/orbit/README.md`, `deploy/home-catalog/README.md`,
`deploy/homeapp/README.md` (сборка образов, установка бинарей, launch-команды).

### 5.13 Что остаётся на долю исполнителя

- Внутренняя раскладка файлов и имён внутри `internal/*`, порядок и нарезка коммитов ветки
  (рекомендация: foundation → hub → homeapp → orbit → lab-bridge → home-catalog → deploy/docs →
  cutover; после каждого шага `gofmt`/`go vet`/`go test ./...`).
- Точный перенос каждого эндпоинта/функции — по коду Python (эталон) и портированным тестам.
- Реализация `internal/fernet` и SVG-рендера QR по матрице; обвязка `webpush-go` вокруг
  существующего `push.pem` (со сверкой публичного ключа с выводом Python).
- Устройство parity-harness (подпроцессы или in-process) — лишь бы одинаковые запросы и
  семантическое сравнение.
- Разбиение плана на задачи и оценки; тексты коммитов, audit-записи, README.
- Мелкие решения по умолчанию там, где дизайн молчит (имена флагов, лог-формат и т.п.).
