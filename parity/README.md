# parity — дифференциальная сверка Go-реализаций с Python-эталоном

Пакет `parity` содержит переиспользуемый harness (`harness.go`) и сверку hub
(`hub_test.go`, `hub_cases.go`, `hub_py.py`). Harness рассчитан и на будущие
сверки homeapp/orbit/lab-bridge/home-catalog (T20/T24/T29/T31): `StartGo`,
`StartPython`, `Compare` и `Case` не завязаны на hub.

## Запуск

```bash
# Сверка hub (нужен venv с waitress/cryptography/requests/pywebpush):
PARITY=1 PARITY_PYTHON=/tmp/ha-venv/bin/python \
  go test ./parity -run TestHubParity -v -count=1

# Обычный прогон (без Python) — тесты parity пропускаются:
go test ./...
```

`PARITY=1` обязателен; `PARITY_PYTHON` по умолчанию `/tmp/ha-venv/bin/python`.
`PARITY_LOG=1` печатает статус и размеры тел каждого кейса (отладка).

## Harness

```go
type Server struct{ BaseURL string; Close func() }
func StartGo(t *testing.T, handler http.Handler) *Server
func StartPython(t *testing.T, python, script string, env []string, dir string) *Server
func Compare(t *testing.T, a, b *Server, cases []Case, ignore map[string][]string)
type Case struct {
    Method, Path, Body string
    Headers            map[string]string
    SaveCookie         bool
    Volatile           []string // расширение брифа T13
}
```

- `StartGo` — `httptest.NewServer`, `Close` идемпотентен и зарегистрирован в
  `t.Cleanup`.
- `StartPython` — запускает `python script` с `env` в каталоге `dir`; порт
  берётся из `PORT=...` в `env`, иначе выбирается свободный и дописывается в
  `env`; готовность — TCP-подключение к `127.0.0.1:PORT` (до 30 с), stderr
  процесса попадает в сообщение об ошибке; `Close` убивает процесс.
- `Compare` выполняет `cases` по порядку на обоих серверах, у каждого свой
  cookie-jar. Для POST по умолчанию подставляются `X-Home: 1` и
  `Content-Type: application/json`, если эти ключи явно не заданы в `Headers`
  (пустое значение — валидный способ перекрыть/проверить отсутствие).
  `SaveCookie: true` сохраняет `Set-Cookie` ответа (`name=value`) и шлёт куки
  в последующих запросах этого сервера. Случайные значения (токены/ключи)
  помечаются в `Case.Volatile`: проверяются тип и длина, а не содержимое.
- `ignore` — `path → []string` ключей верхнего уровня JSON-объекта, которые
  не сравниваются (поиск по точному `Case.Path`, затем по пути без query).

### Семантика сравнения ответов

- **Статус** — равенство.
- **Заголовки** — точно сравниваются `Content-Type`, `Content-Disposition`,
  `Content-Range`, `Accept-Ranges`, `X-Content-Type-Options`,
  `Referrer-Policy`, `Cache-Control`, `Content-Security-Policy`.
- **Content-Length** — для JSON и ZIP между серверами не сравнивается (см.
  «Обоснованные расхождения»), но у каждого не-HEAD ответа проверяется
  `Content-Length == len(body)`; для остальных тел сравнивается точно.
- **Set-Cookie** — имя, длина значения (токены случайны), `Path`, `Max-Age`,
  `Secure`, `HttpOnly`, `SameSite`, `Domain`.
- **JSON** (`application/json`) — семантически: оба тела декодируются с
  `json.Number`, сравниваются значения и вид чисел (целое `1` и дробное `1.0`
  различаются, как в Python), порядок ключей объектов не важен, массивы — по
  порядку. `ignore`/`Volatile` применяются к ключам верхнего уровня.
- **ZIP** (`application/zip`) — по записям: имена и порядок, метод сжатия,
  содержимое; временные метки и атрибуты архива не сравниваются.
- **Прочие тела** — побайтно (статика, медиа, текст 409, пустые тела).
- **HEAD** — сравниваются статус/заголовки; тело ожидается пустым.

## Сверка hub

`hub_test.go`:

1. **Seed Python-хаба.** `hub_py.py` импортирует `hub/server.py` и отдаёт
   `server.app` через waitress **без фоновых потоков**: вместо `j.start()` /
   `study.start()` / probe вызываются только `connections.load()` и
   `jobs.init()` (схема БД, нормализация прерванных записей, seed первого
   поста). На временном `DATA` через HTTP выполняются `POST /login` и
   `POST /study {"op":"demo"}` (курс `id=1`), сервер останавливается.
2. **Фикстуры.** В `DATA` добавляются одинаковые для обоих серверов данные:
   `media/` (jpg 1024 Б, jpg 500 Б, mp4 300 Б), 16 постов с разными
   состояниями (`review/scheduled/rejected/posted/test/exported/checked` и
   `sending` → `unknown` при init) и 4 задания `jobs` (включая `running` →
   `Прервано при перезапуске` при init).
3. **Копия и запуск.** `DATA` копируется для Go; Python и Go стартуют на
   идентичных копиях. Окружение одинаковое: `HUB_PASSWORD`
   (`parity-hub-password-1234`), `TZ=Europe/Istanbul`, `LIVE=1`,
   `PUBLIC_URL=https://hub.example`, `TG_BOT`, `TG_CHANNEL`,
   `STUDIO_SERVICE_TOKEN` (64 `s`). У Python `DATA` — его копия, у Go —
   `Config.DataDir` (env-функции `hub.Config` отдают тот же набор переменных,
   чтобы не зависеть от окружения хоста). `hub.New` не запускает фоновые
   циклы (`StartJobs`/`StartProbe`/`StartStudy` вызывает только `cmd/hub`).
4. **Сравнение.** `hubCases()` — 208 HTTP-кейсов; затем отдельный подтест
   `pair exchange` проверяет успешный обмен кода привязки
   (`/connections action=pair` → `/pair` → device-токен → `revoke`) на каждом
   сервере (значения случайны — сравниваются статусы, длины и `paired`).

### Матрица `hub_cases.go` (208 кейсов)

Счётчики — по секциям исходника; всего 208.

- **Публичные маршруты, методы и границы авторизации (18):** `/health`
  (GET/HEAD), `/entry`, статика (`/`, `/index.html`, `/ui.js`, `/ui.css`,
  `/icon.svg`, `/app.webmanifest`, `/study.js`, `/study.css`, `/sw.js`),
  неизвестный путь до авторизации (`/favicon.ico` → 401), `PUT /state` → 405,
  `GET /state`, `/connections`, `/media/<jpg>`, `/export/1?rev=1` без сессии →
  401.
- **Сервис-токен `STUDIO_SERVICE_TOKEN` (6):** `GET /state` с валидным Bearer →
  200 / с неверным → 401; `GET /connections`, `GET /export/1` → 403;
  `POST /study catalog` → 200, `demo` → 403.
- **POST-проверки заголовков/тела и `/login` (7):** без `X-Home` и с
  `Content-Type: text/plain` → 403; неверный пароль → 401; без пароля,
  не-объект `[]`, не-JSON → 400; успешный вход без `Origin` (`SaveCookie`).
- **`/delivery` (4):** валидный билет (200, байты файла), плохой HMAC,
  истёкший `exp`, чужое имя файла → 403.
- **`/state` (42):** без query и с `section=active|archive|media|research|summary`,
  `status=review|scheduled|all|bogus`, `q` (кириллица `МОРЕ` casefold, `risk`,
  `TrajGuard`, пробелы, пустой), `page`/`size` (границы, клэмпы, мусор),
  `id` (есть/нет/мусор/подчёркивания), комбинации, >12 полей → 400,
  quirk пустого query (без limit/offset), malformed percent-encoding
  (`%C3`, `%D0`, `%ZZ`), `page=_1` и `size=1__0` → 400.
- **`/study` (38):** `catalog`, `read`, `answer` по шагам (верные 4/4 →
  `passed`, `due`; неверные 4/4 → `due=today`), устаревший `index` →
  сообщение об ошибке, неверный тип ответа → 400, `clock`
  (валидный/невалидный/число/пустой/без value), `demo`, `publicKey` ×2
  (`Volatile: ["key"]`), неизвестный op → 400, не-объект → 400, `import`
  (новый курс, повторный — `new:false`, изменённый — новый курс/архив),
  невалидный пакет и отсутствие bundle → 400, `archive`/`demo` (снятие
  архива), `archive` несуществующего курса → 400.
- **`/connections` и `/pair` (17):** GET (до/после сохранения), POST с неверным
  паролем → 401, валидное сохранение `DEEPSEEK_MODEL`, `X_NAME`/`BOGUS`/
  `ALERT_BOT`/`SCOPE` → 422 `{"field":…}`, пустые `values`/неизвестный
  action → 400, `pair` (`Volatile: ["code"]`), `Origin:
  https://evil.example` → 403, без `Origin` → 200; `/pair` с неверным кодом →
  403, без `code` → 403, не-объект → 500.
- **`/export` (8):** `/export/1?rev=1` (ZIP), без `rev` / несовпадающий `rev` →
  409 текст, `rev=abc` → 400, повтор `rev` (первый), несуществующий id → 409,
  нечисловой id → 404, HEAD.
- **`/media` (12):** полный файл, Range `0-9`, `10-`, `100-199`, `1024-` → 416,
  переполнение → 416, `5-2` → 416, `bytes=-5` → 200, mp4 (video/mp4), HEAD,
  отсутствующий файл → 404, неверное расширение → 404.
- **`/action` (50):** `save` (успех, stale 409, пустой текст 400, не-строка →
  500), `reject`/повторный reject/`restore`/повторный `save`, `approve`
  (tg → scheduled, просмотр `/state` с float `due`, `x` без credentials → 400,
  старое `due` → 400, пустые targets → 400, `ig` не из keys → 400), `cancel`/
  повторный cancel, save медиа-поста (files subset/чужой файл/дубли/пусто),
  ZIP медиа-поста (`/export/14?rev=2`, старый `rev` → 409), `generate`
  research/media с дедупликацией, неверный kind → 400, `note:null` → 500,
  `retry` failed research (повтор — дедуп), done → 400, нормализованного
  `running` → 200, failed media → 200, несуществующего → 400, `slot`
  research/media (успех, stale 409, day=8/hour=24/не-список/float `2.0` → 400),
  `settings` (успех, невалидные ссылки/пустое имя → 400).
- **`/logout` и повторный вход (6):** logout → 200, затем `/state`,
  `/connections`, `/state?section=active` со старой кукой → 401; повторный
  `/login` (`SaveCookie`) и `/state` → 200.

Итог: 208 HTTP-кейсов + подтест `pair exchange`.

`ignore` для hub пуст: фоновые циклы (probe/jobs/study-воркеры) не запущены ни
у Go, ни у Python, поэтому `health` у обоих `{}`, а `jobs[*].note/status`
детерминированы (создаются только действиями из матрицы). Если в будущем
воркеры будут запускаться, добавить `/state: ["health"]` и volatile-политику
для `jobs`.

## Обоснованные расхождения (не ошибки Go)

1. **Компактный JSON vs пробелы Python.** Go пишет компактный UTF-8 без
   `\n` (§5.3 глобальных ограничений), Python `json.dumps` — с пробелами и
   `ensure_ascii`. Байты и `Content-Length` JSON-ответов различаются; harness
   сравнивает статус + `Content-Type` + JSON семантически (включая вид чисел
   `int`/`float`) и не сравнивает `Content-Length` JSON между серверами
   (проверяя его согласованность с телом у каждого ответа).
2. **ZIP-экспорт.** Go `archive/zip` пишет data descriptor и расширенные
   метки времени, Python `zipfile` — локальные заголовки без них; байты и
   размер архива различаются при одинаковом содержимом (проверено: 3589 vs
   3691 Б для `export/1`). Harness сравнивает ZIP по записям (имена/порядок,
   метод, содержимое) и не сравнивает `Content-Length` ZIP между серверами.
   `Content-Disposition` сравнивается точно.
3. **Порядок ключей объектов.** Python сохраняет порядок вставки, Go
   `encoding/json` сортирует ключи map; JSON-сравнение семантическое, порядок
   ключей объектов не учитывается (T8: «алфавитный порядок вложенных
   json-map» — принятый минор).
4. **Случайные значения.** Токен сессии/привязки, код `pair`, публичный ключ
   VAPID случайны по природе; сравниваются длины (`hub`-кука, `code` 24,
   `token` 48, `key` 87) и форма, а не значения (`Case.Volatile`,
   нормализованный `Set-Cookie`).
5. **`HUB_PASSWORD` при старте.** Спека §5.4: Go при пароле <16 отдаёт 503 на
   всё кроме health/entry/статики; Python `__main__` завершается с ошибкой
   (WSGI-приложение тоже отдаёт 503). Сверка идёт с валидным паролем ≥16;
   поведение при коротком пароле — спек-решение T12, не расхождение HTTP-слоя.
6. **500-ответы hub.** Оба сервера отдают `500` с пустым телом и
   `Content-Type: application/json` (проверено кейсами: не-строка в `copy`,
   `note:null` в `generate`, не-объект в `/pair`).
7. **Известные принятые расхождения T8/T9/T11/T12, не входящие в матрицу:**
   - `q`-фильтр `/state` по `NULL`/битому JSON в data поста: Go 500, Python
     400 (T8, принятый минор; требует порчи БД — фикстуры валидны);
     `plan` курса не-список: Go 500 vs Python 400 для `null` (T8, там же);
   - `/connections` 422 `{"field":…}` при **нескольких** невалидных полях:
     Go перебирает map в случайном порядке, Python — первое по JSON (T8,
     принятый минор; в матрице — по одному невалидному полю);
   - `unquotePlus` на битом percent-encoding: Go `QueryUnescape` при ошибке
     возвращает строку как есть, Python `unquote(errors="replace")` декодирует
     валидные части и заменяет плохой UTF-8 на U+FFFD; HTTP-ответы матрицы
     (`q=%C3`, `q=%D0`, `q=%ZZ`) совпадают (T8, принятый внутренний минор);
   - `pending` после ошибки записи `connections.json`: T7 сознательно
     сохраняет код привязки (в Python — теряет); требует инъекции ошибки
     записи;
   - фоновая генерация research/media: `researchHistory`-ошибка статуса
     (T9/T11), `randomHex` (формат совпадает с `secrets.token_hex`: 2n hex),
     приближения `fromisoformat`, aware+naive — HTTP-паритетом не покрываются
     (нужны воркеры/Immich/ffmpeg/внешние сервисы); T9/T11-реестр.
8. **Хранение JSON в SQLite.** Go хранит `data`/`content`/`request_id`
   компактным JSON с сортированными ключами; Python — с пробелами в порядке
   вставки. HTTP-паритет от этого не страдает (JSON-сравнение семантическое),
   но при cutover остаётся известный риск T10: digest пакета курса
   (`bundle-…`) и строки `content` уроков, созданные Python, не совпадут с
   вычисляемыми Go при повторном импорте того же пакета на перенесённой БД
   (может создать дубль курса вместо дедупликации/переноса прогресса). В
   рамках T13 не исправлялось (требует Python-совместимой сериализации
   coursekit с порядком вставки; вне матрицы HTTP-паритета).

## Исправленные ошибки Go (найдены сверкой)

- `internal/hub/state.go` — `pyInt`: раньше удалял все `_`, принимая
  `_1`/`1__0`; теперь правила `int()` Python (одиночный `_` только между
  цифрами) → 400 на `page=_1`, `size=1__0` (кейсы матрицы).
- `internal/hub/state.go` — `nullFloat`/`pyFloat`: `due` (REAL) в `/state`
  теперь сериализуется как float Python (`1766…0.0`, а не `1766…0`), чтобы
  не терять вид числа int/float (кейсы `GET /state?status=scheduled`,
  `GET /state?id=1` после approve).
