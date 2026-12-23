# ТЗ v1.0 — «AI Lab» в Контуре: единое окно для Hermes, локального ИИ (Basalt + OmniRoute), Orbit, обслуживания Immich/Nextcloud

Дата: 2026-12-23. Статус: черновик к согласованию с заказчиком (реализация не начата).
Основание: запрос пользователя от 2026-12-23 + разведка инфраструктуры (сервер 192.168.1.100, проект
`/media/debian/service_disk/home_service`, Hermes `~debian/.hermes`, `~/.omniroute`, `~/.omniroute`, `/opt/weekbackup`,
Windows-проект Orbit, `~/progrmming/AI-Home-Lab`).

---

## 0. Контекст «как есть» (факты, собранные разведкой)

### 0.1 Сервер и доступ
- `debian@192.168.1.100`, Debian 13 (trixie), kernel 6.12, 349 ГБ свободно; сеть — Wi-Fi (`wlp1s0`).
- KeenDNS-домены (HTTPS через Keenetic): `contur.kesha6.netcraze.pro` (Studio), `immich.kesha6.netcraze.pro`,
  `nextcloud.kesha6.netcraze.pro`, `collabora.kesha6.netcraze.pro`. Планируется `hermes.kesha6.netcraze.pro` → порт `9120`.
- systemd: `home-service.service` (oneshot: `docker compose up -d`, WorkingDirectory `/media/debian/service_disk/home_service`),
  `weekbackup-local.timer/service` (02:00), `weekbackup-cloud.timer/service` (05:00, **сейчас failed**), `weekbackup-web.service` (панель «Сейф», порт 8091), `xray.service`, `xray-lan-guard.service`.
- `docker` есть; пользователь `debian` **не в группе docker** (нужен sudo) — важно для будущих привилегированных операций.
- ssh-ключ WSL-хоста добавлен в `~debian/.ssh/authorized_keys`.

### 0.2 Контур / Studio (`home_service`, каталог `/media/debian/service_disk/home_service`)
- Исходники: `hub/` — Python 3 WSGI-приложение (`server.py` 162 стр., `jobs.py`, `study.py`, `connections.py`, `sources.py`, `publish.py`, `coursekit.py`), SPA `hub/web/{index.html,ui.js,ui.css,study.js,study.css}`.
- Контейнер `home_service-studio-1` (docker-compose `compose.studio.yml`), порт `${HUB_BIND}:8787` = `192.168.1.100:8787`;
  `read_only: true`, `cap_drop: ALL`, без docker.sock; `extra_hosts: host.docker.internal:host-gateway`; volume `studio-data:/data`
  (SQLite `hub.sqlite`, `connections.json`).
- Аутентификация: пароль `HUB_PASSWORD` (cookie `hub`, 12 ч), CSRF-заголовок `X-Home: 1` + `Content-Type: application/json`;
  POST `/login` и `/connections` требуют пароль повторно; `PUBLIC_URL=https://contur.kesha6.netcraze.pro`; rate-limit 10 неудач/мин.
- Страницы SPA (`pages` в `ui.js`): Обзор, Исследования, Instagram, Архив, Сервисы, Настройки, viblearn.
  «Сервисы» = ссылки + health-точки (`data.health`: Immich, Nextcloud, Collabora, Portainer) с проверкой раз в 60 с.
- «Настройки → Подключения»: секреты `DEEPSEEK_API_KEY, IMMICH_KEY, HERMES_KEY, ALERT_BOT, ALERT_OWNER` (в `/data/connections.json`, 0600;
  приоритет над `hub.env`); диагностика `/diagnose` (Immich, DeepSeek, Hermes Gateway, Ollama, Telegram).
- `hub/hub.env` (текущее): `HERMES_URL=` пуст, `HERMES_KEY` задан, `HERMES_MODEL=hermes-agent`, `VISION_URL=` пуст, `STUDY_AGENT_TOKEN` задан,
  `IMMICH_URL=http://immich-server:2283`, ссылки `IMMICH_LINK/CLOUD_LINK/OFFICE_LINK` на `*.kesha6.netcraze.pro`.
- Интеграция «Hermes Gateway» задумана (STUDIO.md, §3): Hermes API-server (`API_SERVER_ENABLED=true`, `API_SERVER_KEY`, порт 8642),
  Studio шлёт `/v1/chat/completions`, `HERMES_URL=http://host.docker.internal:8642`. Сейчас не подключена (URL пуст).
- Приватность/безопасность: `X-Frame-Options`-эквивалент через CSP `frame-ancestors 'none'` (iframe сторонних страниц запрещён).
- Схема расширения (STUDIO.md): «Для новой автоматизации добавьте обработчик в jobs.py и карточку в web/ui.js».

### 0.3 Прочие сервисы стека
- Immich: `immich_server:5083`, `immich_machine_learning:3003`, `immich_postgres`, `immich_redis`; версия `IMMICH_VERSION=release`.
- Nextcloud: `nextcloud:8080` (образ `nextcloud:35.0`), `nextcloud_db` (MariaDB), `collabora:8090`; апгрейд по мажорам 33→34→35 уже сделан (git log).
- `manager.py` (host, 529 стр., python-telegram-bot): `/status /update /backup /health /metrics /stop /startservice` — устаревший, простой
  (`docker compose pull/up`), GPU-пауза контейнеров; systemd-юнита для manager.py сейчас нет.
- `/opt/weekbackup` — «Сейф»: недельные бэкапы (HDD + облако), `weekbackup.py`, `update_job.py`, `verify_job.py`, `restore_job.py`,
  Flask-панель `web/app.py` (порт **8091**, вход по паролю, только LAN, API: `GET /api/status`, `/api/logs`, `POST /api/login`,
  `/api/<action>`; root-хелпер `web_helper.py` с белым списком действий).
  **В панели уже есть раздел «Сервисы»: статус Immich/Nextcloud-контейнеров, версии, обновление Immich/Nextcloud с предварительным свежим
  дампом БД** — это и есть «попытки мониторинга/обновления», которые просили объединить.
- Xray: 127.0.0.1:1080 socks (локально), 0.0.0.0:11080 socks с логином (tv-lan), 0.0.0.0:11081 http (только ТВ .71/.75);
  outbound — stepavpn NL#3.2 (`217.60.32.178`), exit IP `94.183.228.167` (обновлено 2026-12-23, бэкап `config.json.bak-20261223`).
- Прочее на сервере: `~/projects/tg-shell-bot` (Telegram-шелл), `amnezia/awg0-client-debian.conf`.

### 0.4 Hermes Agent на сервере
- Установлен v1.0.8 (stable) в `/home/debian/.hermes` (бинарь `~/.local/bin/hermes`), перенесены настройки/ключи/скиллы/память/профили
  `ctf, prog, ptlab, research` (без истории); `hermes-modes sync` — drift `none`, обёртки `~/.local/bin/hermes-<mode>`.
- Модели: default → `deepseek-flash/deepseek` (Nous-логин истёк), `ctf/ptlab/research` → deepseek-flash, `prog` → `openai-codex/gpt-6.1-sol`.
- `.env`: `DEEPSEEK_API_KEY`, `TELEGRAM_*` (токен!), `TELEGRAM_PROXY=socks5://127.0.0.1:1080`, `HTTPS_PROXY/HTTP_PROXY=socks5h://127.0.0.1:1080`,
  `NO_PROXY=localhost,127.0.0.1,::1`, `TERMINAL_DOCKER_VOLUMES` → `/media/debian/service_disk/home_service`.
- **Gateway-сервис не установлен** (`--no-gateway-service`), `webapp.enabled=false`; в дефолтном `config.yaml` ключей `webapp/dashboard` нет.
- Возможности Hermes, релевантные задаче (docs + `--help` v1.0.8):
  - `hermes webapp` — браузерный Workspace (чат, файлы, настройки), его отдаёт gateway; `webapp.port` по умолчанию **9120**, `webapp.host` (127.0.0.1),
    `webapp.public_url`; при выходе за loopback обязателен провайдер входа: Nous Portal OAuth / self-hosted OIDC /
    deployment session token (`HERMES_DASHBOARD_SESSION_TOKEN`) / **username+password** (discouraged, только для доверенной сети; ставится `hermes webapp password`);
    за TLS-прокси нужен `dashboard.trusted_proxies` (список IP/CIDR), иначе X-Forwarded-Proto не принимается.
  - `hermes gateway install [--system --run-as-user debian --start-now]` — systemd-сервис (автозапуск).
  - API-server (OpenAI-compatible, по умолчанию `127.0.0.1:8642`, env `API_SERVER_ENABLED/API_SERVER_KEY/API_SERVER_PORT/API_SERVER_HOST`).
  - Hermes Desktop умеет multi-connection (несколько бэкендов, включая remote по URL webapp).
  - Web-dashboard (`hermes dashboard`) — deprecated, заменён Webapp.

### 0.5 OmniRoute на сервере
- `npm install -g omniroute` под nvm (Node v24.15.0), запуск `omniroute` (в истории — `nohup omniroute &`), сейчас **не запущен**.
- Данные: `~/.omniroute/` (`storage.sqlite` ~1 МБ, `.env` c `INITIAL_PASSWORD`, `OMNIROUTE_ALLOW_PRIVATE_PROVIDER_URLS`, `call_logs/`, `db_backups/`, `nohup.out`).
- Порт **20128** (Next.js 16): Dashboard `http://localhost:20128` (+ `/dashboard`), OpenAI-совместимый API `http://localhost:20128/v1`.
- В БД уже есть: `provider_connections` (1), `api_keys` (1), таблицы `combos`, `usage_history`, `call_logs`, `proxy_logs…`.
- Продукт: open-source AI-gateway (MIT, cheaper-inference/OmniRoute): ~540 провайдеров, 78 с бесплатным доступом, 311 бесплатных моделей,
  smart routing/fallback, quota-aware, кэш, шифрованные ключи, поддержка локальных OpenAI-совместимых провайдеров (есть флаг `OMNIROUTE_ALLOW_PRIVATE_PROVIDER_URLS`).

### 0.6 Устройство локального ИИ `192.168.1.64`
- Сейчас **выключено** (с сервера ping/ARP — INCOMPLETE). Заявлено: RTX 5070 Ti (Blackwell, sm_120), 32 ГБ RAM, Basalt.
- Basalt (jesdga95/basalt) — локальный inference engine для Blackwell (Linux x64/Windows x64), OpenAI+Anthropic API, web UI на том же порту,
  MoE-оффлоад экспертов в RAM, `basalt serve --config basalt_config.json`, пример конфига: `server.port: 8080`, `models[].alias`, `max-context`, `kv`,
  health-check `GET /health` (поле `loaded`).
- MAC-адрес, ОС, способ включения (WoL?), наличие SSH/агента и путь к Basalt — **неизвестны** (см. открытые вопросы).

### 0.7 Orbit (проект-донор)
- Источник: `C:\Users\PC\Documents\Codex\2026-12-23\github-com-sweetpotatohack-vless-manager-c\outputs\Orbit`
  (`app.py` 10.5 КБ, `routes.py` 6.7 КБ, `index.html` 14.5 КБ, `orbit.db` 40 КБ, `requirements.txt`: fastapi 0.168.4, uvicorn 0.58.0, httpx 0.29.0, qrcode 8.3.1).
- Назначение: локальная панель персональных Happ-подписок VLESS (пользователи → персональный VLESS URI, провайдеры → списки узлов
  из HTTPS-подписок/строк, маршруты сервисов Telegram/Instagram/YouTube/Discord/OpenAI, расход LTE по провайдерам, `modern`-формат Xray,
  QR-коды). Выдаёт подписку `GET /sub/<token>` (два профиля: home/LTE, группа `only Mobile`).
- Запуск: `uvicorn` на `127.0.0.1:8765`; middleware запрещает всё кроме `/sub/*`, если hostname не localhost; POST `/api` требует заголовок `X-Orbit: 1`;
  `ORBIT_PUBLIC` — базовый адрес для публичных ссылок; фоновый sync подписок каждые 12 ч; `orbit.db` содержит токены и узлы.
- Требование README: наружу публиковать только `GET /sub/<token>` (без журналирования URL), панель и `/api` — только локально.

---

## 1. Цель и границы

Цель: одно окно (**Контур**) для управления домашней AI-лабораторией и связанной инфраструктурой, плюс удобный удалённый доступ к Hermes
с любого устройства. В рамках работ:

1. **Удалённый Hermes**: Hermes Webapp доступен по `https://hermes.kesha6.netcraze.pro` (KeenDNS → `192.168.1.100:9120`), с авторизацией.
2. **AI Lab → Hermes**: подвкладка в Контуре — статус/управление Hermes (без дублирования самого чата: ссылка на Webapp).
3. **AI Lab → Локальный ИИ**: включение/контроль устройства `192.168.1.64` (Basalt) + управление **OmniRoute** как единым API-шлюзом
   (DeepSeek + локальная модель + бесплатные провайдеры).
4. **Orbit**: перенос и интеграция панели VLESS-подписок в Контур (из одного окна), публичная выдача `/sub/<token>` для Happ.
5. **Обслуживание Immich/Nextcloud**: мониторинг версий/контейнеров/бэкапов и обновления из Контура (переиспользуя существующий «Сейф»/`/opt/weekbackup`).

Вне рамок: замена Контура, переезд viblearn-логики, изменение Xray-роутинга (кроме вопросов интеграции Orbit), мобильное приложение.

---

## 2. Функциональные требования

### 2.1 FR-1. Удалённый доступ к Hermes (Webapp) — `hermes.kesha6.netcraze.pro:9120`

1. Установить gateway как systemd-сервис от пользователя `debian` (вариант: `hermes gateway install --system --run-as-user debian --start-now`
   либо user-unit + linger) с автозапуском при загрузке.
2. Включить Webapp: `webapp.enabled: true`, `webapp.host: 192.168.1.100` (или `0.0.0.0`), `webapp.port: 9120`,
   `webapp.public_url: "https://hermes.kesha6.netcraze.pro"`.
3. Авторизация: username+password (`hermes webapp password`) — минимально достаточный вариант для закрытого контура; в перспективе — self-hosted OIDC
   (если появится). Пароль хранить только на сервере; в UI Контура — маскированно.
4. Доверенный прокси: KeenDNS/роутер терминирует TLS и ходит на `192.168.1.100:9120` по HTTP; в `config.yaml` прописать
   `dashboard.trusted_proxies: ["<IP роутера/CIDR>"]` (проверить: 192.168.1.1 или иной), иначе `X-Forwarded-Proto: https` будет отвергаться
   и часть браузерных функций (клипборд/микрофон/уведомления) деградирует.
5. Проверить на практике: вход с телефона/ПК через `https://hermes.kesha6.netcraze.pro`, чат, вложения, смену пароля.
6. Не открывать 9120 в интернет ничем, кроме KeenDNS; bind только LAN/loopback; логи входов — в `~/.hermes/logs`.
7. (Опционально, если нужно внешним клиентам) Включить API-server Hermes на `127.0.0.1:8642` (`API_SERVER_ENABLED=true`, `API_SERVER_KEY`,
   `API_SERVER_HOST=127.0.0.1`) и прописать в Studio `HERMES_URL=http://host.docker.internal:8642`, `HERMES_KEY=<тот же ключ>` —
   оживит интеграцию «Hermes Gateway» в диагностике и генерации идей (viblearn/исследования).

**Критерии приёмки:** Webapp отвечает 200 через KeenDNS, редирект на форму входа; без входа API/страница недоступны; gateway переживает
перезагрузку сервера; в `hermes webapp --status` — «Serving at https://hermes…».

### 2.2 FR-2. AI Lab → подвкладка «Hermes»

Разместить в навигации Контура новый раздел **AI Lab** (верхний уровень) с подвкладками **Hermes** и **Локальный ИИ** (см. FR-3).
Подвкладка Hermes — оперативный пульт (не дублирует Webapp-чат):

- **Статус**: systemd-юнит gateway (active/failed, PID, uptime, кол-во рестартов), `gateway_state.json` (served_profiles, active_agents),
  версия Hermes, порт webapp, кнопка «Открыть Hermes ↗» (внешняя ссылка на `https://hermes.kesha6.netcraze.pro`).
- **Действия** (через lab-bridge, см. §3): `start / stop / restart` gateway; `hermes webapp --status`; рестарт webapp-сборки при необходимости.
  Действия, влияющие на работу, требуют подтверждения (ввод пароля Контура в модалке — как в «Подключениях»).
- **Профили**: список `default, ctf, prog, ptlab, research` (модель провайдера/модель, статус, кол-во включённых скиллов, `drift` по hermes-modes).
  По клику — детали профиля (конфиг-ключи, память — без секретов).
- **Сессии**: последние N сессий (из `state.db`; title, model, время, message_count) — только чтение; экспорт/удаление не в MVP.
- **Логи**: хвост `~/.hermes/logs/gateway.log` и `errors.log` (последние 100–200 строк, обновление раз в 5–10 с).
- **Ключи и модель**: маскированный список заданных ключей (DEEPSEEK_API_KEY, TELEGRAM_*, HTTPS_PROXY…) и их проверка кнопкой
  «Проверить провайдера» (лёгкий запрос: /v1/models через тот же прокси-путь); отображение текущей модели default и модель на профиль.
- **Связь со Studio**: блок «Интеграция viblearn» — статус HERMES_URL/HERMES_KEY и результат `/diagnose` «Hermes · Gateway», кнопка
  «Подключить» (записать URL/ключ в `connections.json` при наличии прав).

**Критерии приёмки:** статус обновляется ≤10 с; рестарт gateway из UI приводит к поднятию сервиса; ошибки (failed, missing key) подсвечиваются;
при выключенном/недоступном Hermes панель не падает (degraded-состояние).

### 2.3 FR-3. AI Lab → подвкладка «Локальный ИИ» (Basalt + OmniRoute)

Две карточки: **Локальная машина** и **OmniRoute**. Общий статус-бар «AI API готов: да/нет, активный маршрут».

#### 2.3.1 Локальная машина 192.168.1.64
- Состояние: `off` (нет ARP/ping), `booting`, `online` (ping ok), `basalt starting`, `model ready` (`GET :8080/health` → `loaded=true`), `error`.
- **Включение**: отправить Wake-on-LAN magic packet (нужен MAC и уверенность, что NIC/BIOS допускает WoL и шнурок не Wi-Fi; если сервер по Wi-Fi —
  проверяется broadcast в LAN). Альтернативы (обсудить): розетка/ARP-ping из ядра/API Keenetic. В UI — кнопка «Включить» + прогресс опроса.
- **Выключение/перезагрузка** — только если есть способ выполнения команд (SSH/агент); иначе недоступно.
- **Basalt**: health, модель/alias, контекст, счётчики (если отдаёт API), ссылка на встроенный web UI (`http://192.168.1.64:<port>`), ссылка на логи — по возможности.
- **Управление (если есть SSH/агент на .64)**: просмотр/редактирование `basalt_config.json` (models/alias/gpu/kv/max-context/port), выбор активной модели,
  `restart basalt serve`, `basalt doctor`, список `.basalt`-файлов. В MVP — минимум: power-on + health + ссылки; расширенное — по ответу на открытый вопрос.
- Таймауты/деградация: все проверки — с короткими таймаутами; при off-состоянии карточка показывает «Выключен (последний раз онлайн …)».

#### 2.3.2 OmniRoute как единый шлюз API
- Запустить OmniRoute как systemd-сервис (system/user), автозапуск; рабочая директория/данные `~/.omniroute`; порт `20128`.
  Привязка: `127.0.0.1`/`192.168.1.100` (в интернет не публиковать, кроме решения по отдельному домену).
- Провайдеры (настраиваются через UI Контура и/или сам дашборд OmniRoute):
  1. **DeepSeek** — `DEEPSEEK_API_KEY` (переиспользовать ключ из Контура/Hermes), модели `deepseek-flash`/`deepseek-…`.
  2. **Локальная модель** — OpenAI-compatible `http://192.168.1.64:8080/v1` (или фактический порт Basalt), только когда машина online.
  3. **Бесплатные провайдеры OmniRoute** (78 шт./311 моделей) — включить подмножество (по умолчанию — 1–2 проверенных free-провайдера, лимиты/квоты).
- Маршрутизация: «комбо» в OmniRoute: например `default = local(если online) → deepseek → free-fallback`; отображение выбранной политики в UI.
- Наружу (LAN) один OpenAI-совместимый endpoint `http://192.168.1.100:20128/v1` + API-ключ(и) OmniRoute (создание/ротация из UI Контура).
- UI Контура: статус сервиса (systemd), uptime, ссылка на дашборд OmniRoute (через реверс-прокси `/ai/omniroute/…` или отдельный домен — обсудить),
  список провайдеров с индикатором доступности/последней ошибки, счётчики usage/call_logs (сводка), кнопки start/stop/restart, «Проверить» (запрос
  `/v1/models` + тестовый чат-запрос при желании), управление API-ключами клиентов (кто использует: Hermes, Studio viblearn, прочие).
- Интеграция с Hermes (по решению заказчика): добавить в Hermes провайдера OpenAI-compatible `base_url=http://127.0.0.1:20128/v1` (ключ OmniRoute),
  назначить его default (или отдельным профилям) — тогда Hermes получает и DeepSeek, и локальную модель, и free-модели через единый роутер.

**Критерии приёмки:** кнопка «Включить» доводит машину до `model ready` (при наличии WoL/питания), статус обновляется ≤10 с; OmniRoute живёт как сервис
и переживает перезагрузку; `curl /v1/models` с ключом возвращает deepseek + local (когда online) + free; тестовый chat-completion проходит для deepseek и
(при online) для local; при выключенной локальной машине запросы к ней не валят роутер (fallback).

### 2.4 FR-4. Orbit в Контуре

- **Перенос**: код Orbit (`app.py`, `routes.py`, `index.html`, `requirements.txt`) + миграция `orbit.db` с Windows; развернуть на сервере как
  сервис (рекомендуется Docker-контейнер в сети `cloud`, либо systemd+venv; отдельный порт, наружу не публиковать).
- **Интеграция в UI**: новая вкладка (вариант A — верхний уровень «Orbit», вариант B — подвкладка в «AI Lab»/«Сеть»; обсудить).
  Так как CSP Контура запрещает iframe сторонних origin, встроить через **same-origin reverse-proxy**: Контур проксирует `/orbit/*` → сервис Orbit
  (сохраняя его middleware-ограничения и добавляя проверку сессии Контура + CSRF для POST; Orbit ждёт заголовок `X-Orbit: 1`).
  Либо перенести UI-разметку Orbit в SPA Контура + API-прокси. Рекомендация: прокси `/orbit/` + отдельная проверка сессии (минимальные изменения Orbit).
- **Публичная выдача подписок**: `GET https://<orbit-public-domain>/sub/<token>` для Happ; отдельный KeenDNS-домен/порт (напр.
  `sub.kesha6.netcraze.pro` → порт сервиса) с публикацией только `/sub/*`; `ORBIT_PUBLIC` задать равным этому домену; не логировать URL.
  (Вариант: тот же `orbit.kesha6.netcraze.pro` с маршрутизацией только /sub/ — зависит от возможностей KeenDNS.)
- **Данные**: пользователи/провайдеры/расход/маршруты из `orbit.db` (перенести как есть; проверить секреты/токены). Фоновый sync 12 ч — работает и на сервере.
- **Опционально**: статус подписки/QR в Контуре; уведомления при исчерпании LTE-лимита; связь с xray/stepavpn (сейчас Xray-конфиг статический, Orbit его не меняет).

**Критерии приёмки:** вкладка открывается из Контура (одна сессия/пароль), CRUD пользователей/провайдеров/маршрутов сохраняется в БД; `/sub/<token>` отдаётся
по публичному HTTPS-адресу и принимается Happ (проверка через curl + QR); при падении Orbit вкладка показывает ошибку, Контур продолжает работать.

### 2.5 FR-5. Обслуживание Immich/Nextcloud и мониторинг

Сейчас разрознено: health-точки Контура, кнопки «Проверить» (`/diagnose`), `manager.py` (`/update`, `/backup`), «Сейф» (`weekbackup`, порт 8091, раздел «Сервисы»
с обновлением Immich/Nextcloud и предварительным дампом БД). Целевое состояние — единый раздел в Контуре:

- **«Сервисы → Обслуживание»** (подвкладка/страница; решить: внутри «Сервисы» или как плитка на «Обзоре»):
  - Карточки сервисов: Immich, Nextcloud, Collabora, (Studio) — состояние контейнеров, healthcheck, текущая версия (running image/tag vs `IMMICH_VERSION`/`NEXTCLOUD_IMAGE` в `.env`),
    дата последнего успешного бэкапа (weekbackup `last-success.txt`), последний статус `weekbackup-local`/`weekbackup-cloud` (сейчас cloud — **failed** → алерт).
  - **Доступные обновления**: проверка последних релизов (Immich — GitHub releases/ghcr; Nextcloud — Docker Hub tags; правило «по одному мажору»: показывать
    «доступно 36.0, сначала 35.x→…», запрет перескока). Кнопка «Проверить обновления».
  - **Обновление**: кнопка «Обновить» → подтверждение (пароль Контура) → задание: свежий дамп БД (как в weekbackup update_job) → pull/пересоздание контейнеров →
    ожидание health → запись лога/статуса; прогресс и итог в UI (операция длительная, асинхронная через jobs.py).
    Реализация: переиспользовать root-хелпер `/opt/weekbackup` (его `/api/<action>`) через lab-bridge, не дублировать привилегированные операции.
  - **Мониторинг**: uptime-проверки (уже есть раз в 60 с) + история последних N проверок (по желанию), диск `/`/`/media/debian/service_disk`/`/mnt/backup-hdd`,
    логи `docker logs` выбранного контейнера (хвост), журнал weekbackup.
  - **Не ломать**: существующую панель «Сейф» (8091) и её пароль; Telegram-бота manager.py (или явно объявить его устаревшим и выключить — обсудить).

**Критерии приёмки:** страница показывает актуальные версии и доступные апдейты; обновление Nextcloud блокируется при попытке перескочить мажор;
тест обновления (на минорном/безопасном шаге или имитация в dry-run) создаёт дамп и завершается отчётом; `weekbackup-cloud failed` виден как предупреждение.

---

## 3. Архитектура решения

### 3.1 Ключевое ограничение
Studio-контейнер без root/docker.sock. Привилегированные операции (systemctl, WoL, docker compose, обновления, чтение логов Hermes) выполняет
**host-агент `lab-bridge`**.

### 3.2 Компоненты
```
                       Keenetic (KeenDNS, HTTPS)
   hermes.kesha6.netcraze.pro:9120     contur.kesha6.netcraze.pro (8787)      sub/orbit…
                 │                               │
                 ▼                               ▼
     ┌───────────────────────┐        ┌──────────────────────────────┐
     │ Hermes gateway/webapp │        │ Studio (hub) container :8787 │
     │ systemd (debian)      │◄───────┤  SPA + WSGI + SQLite hub.sqlite│
     │ API server :8642      │  HTTP  │  новые разделы AI Lab / Orbit  │
     └─────────┬─────────────┘        └──────────────┬───────────────┘
               │ systemctl/journal/state.db          │ HTTP (token) через host.docker.internal:8790
               ▼                                      ▼
     ┌───────────────────────────────────────────────────────────────┐
     │ lab-bridge (host, root/systemd, 127.0.0.1:8790)                │
     │ whitelist: hermes status/restart/logs; omniroute start/stop;   │
     │ WoL magic packet; ping/health .64; docker compose update       │
     │ (делегирует weekbackup root-хелперу); чтение статусов          │
     └───────┬──────────────────────────┬────────────────────────────┘
             ▼                          ▼
     OmniRoute :20128 (systemd)   weekbackup «Сейф» :8091 + /opt/weekbackup (root helper)
       ├─ providers: DeepSeek,      Orbit service (FastAPI :8765 контейнер/systemd)
       ├─ local Basalt 192.168.1.64:8080   └─ /sub/<token> через публичный домен
       └─ free providers
```

### 3.3 lab-bridge (новый сервис)
- Python (stdlib/Flask/uvicorn), systemd-unit (root или пользователь с правами docker + sudo на whitelisted команды).
- Слушает `127.0.0.1:8790`; доступ из контейнера Studio — `http://host.docker.internal:8790` (уже настроено в compose).
- Авторизация: Bearer-токен (генерируется при установке, кладётся в `hub/hub.env` как `LAB_BRIDGE_URL/KEY`); проверка токена на каждом запросе; опционально IP-фильтр (docker bridge subnet).
- Эндпоинты (проект): `GET /health`; `GET /hermes/status`; `POST /hermes/{start,stop,restart}`; `GET /hermes/logs?file=gateway|errors&lines=N`;
  `GET /hermes/profiles`; `GET /hermes/sessions?limit=N`; `GET /omniroute/status`; `POST /omniroute/{start,stop,restart}`; `POST /wol/{host}`; `GET /host/{ping,arp,port}?host=192.168.1.64&port=8080`;
  `GET /services/status`; `GET /services/updates`; `POST /services/update {service}`; `GET /weekbackup/status`; `GET /weekbackup/logs`; `GET /disk`.
- Все действия — белый список, с таймаутами; возвращают JSON; логировать вызовы; никаких произвольных shell-строк (формирование argv списком).
- Для обновлений/статусов переиспользовать существующий root-хелпер weekbackup (`web_helper.py`) — либо импортировать его функции, либо вызывать локально его API, чтобы не плодить привилегированный код.

### 3.4 Изменения в hub (Контур)
- `hub/web/ui.js`: добавить в `pages` «AI Lab» (с внутренними подвкладками Hermes/Локальный ИИ), «Orbit» (или подвкладку), «Обслуживание» — по решениям заказчика;
  рендер по образцу существующих страниц; состояние из нового `/state` полей (или отдельного `/lab/state`).
- `hub/server.py`: новые GET/POST эндпоинты (`/lab/*`, `/orbitproxy/*`), прокси к lab-bridge и Orbit; сохранить CSRF-схему (`X-Home: 1`, `Content-Type`), cookie-сессию,
  проверку `Origin` для изменяющих POST; rate-limit; увеличить max body при необходимости.
- `hub/jobs.py`/новый модуль: фоновый опрос статусов (кэш 5–10 с) и очередь заданий обновления; логирование в `hub.sqlite` (таблица `lab_jobs`/`settings`).
- `hub/connections.py`: новые секреты (OMNIROUTE_KEY/админ-пароль, ORBIT_TOKEN при необходимости, LAB_BRIDGE_KEY) — по правилам `fields`, маскирование.
- CSP: для same-origin проксируемых страниц сохранить `default-src 'self'`; iframe запрещён — встраивание только через прокси-путь (или отдельные ссылки).
- Тесты: юнит-тесты на парсеры статусов и на прокси (моки lab-bridge), не ломать `hub/test_*.py`.

### 3.5 Изменения в Hermes
- `config.yaml`: `webapp.enabled/host/port/public_url`, `dashboard.trusted_proxies`; при необходимости — провайдер OmniRoute (OpenAI-compatible, base_url `http://127.0.0.1:20128/v1`, ключ).
- `.env`: `API_SERVER_ENABLED/KEY/PORT` (если включаем интеграцию Studio), при включении Telegram на сервере — учесть конфликт токена с Windows-инстансом
  (одновременный polling одним токеном запрещён: либо выключить TG на Windows, либо оставить серверный TG выключенным).
- systemd: gateway-сервис (автозапуск), опционально — таймер health-проверок.

### 3.6 Секреты и доступы
- Все новые секреты — только в `hub/hub.env`/`connections.json` (0600) и на сервере; в UI не показывать.
- Порты 20128, 8091, 8765, 8642, 8790 — не публиковать в интернет; LAN/loopback + KeenDNS-only для `contur` и `hermes`.
- Пароль Контура ≥16 символов (уже enforced), повторная аутентификация для опасных действий (обновления, рестарты, ребут/выключение .64).

---

## 4. Этапы и оценка

| Этап | Содержание | Результат |
|---|---|---|
| P0 | Hermes: gateway systemd, webapp 9120, пароль, public_url, trusted proxy, проверка KeenDNS | `https://hermes.kesha6.netcraze.pro` работает с телефона/ПК |
| P1 | lab-bridge + API Контура + «AI Lab → Hermes» | подвкладка со статусом/рестартом/логами/профилями |
| P2 | OmniRoute как сервис + провайдеры (DeepSeek, local, free) + «AI Lab → Локальный ИИ» + WoL/Basalt health | кнопка «Включить», единый `/v1`, статусы провайдеров |
| P3 | Orbit: развёртывание, перенос БД, прокси `/orbit/`, публичный `/sub/<token>` | вкладка Orbit и рабочие подписки Happ |
| P4 | «Обслуживание»: версии, апдейты Immich/Nextcloud через weekbackup-хелпер, статус бэкапов | обновления и мониторинг из Контура |
| P5 | Документация (README/STUDIO.md/AI-LAB.md), тесты, инструкция восстановления, ревью безопасности | готовность к эксплуатации |

---

## 5. Приёмка (сводно)
1. Сценарий «с телефона»: вход в Контур → AI Lab → Hermes: статус зелёный, «Открыть Hermes» → чат в Webapp работает; рестарт gateway выполняется.
2. Сценарий «локальный ИИ»: .64 выключен → кнопка «Включить» → через N сек `online` → Basalt `loaded`; OmniRoute `/v1/models` содержит deepseek/local/free;
   тестовый запрос проходит через local при включённой машине и падает на deepseek при выключенной (fallback).
3. Orbit: вкладка из Контура, данные с Windows перенесены; `/sub/<token>` открывается на публичном HTTPS-домене и импортируется в Happ (QR).
4. Обслуживание: видны версии Immich/Nextcloud, статус weekbackup (включая failed cloud), доступные обновления; обновление создаёт свежий дамп и логирует шаги.
5. Отказоустойчивость: недоступность Hermes/OmniRoute/.64/Orbit не ломает Контур; существующие страницы и viblearn работают; тесты `python -m unittest -v` в контейнере studio — зелёные.
6. Безопасность: без сессии/пароля новые API 401/403; секреты не покидают сервер; порты управления не торчат в интернет; в логах нет токенов.

---

## 6. Открытые вопросы к заказчику (нужны ответы до старта P2–P4)

1. **Устройство 192.168.1.64**: ОС (Windows/Linux)? Как включать (Wake-on-LAN по Ethernet MAC? умная розетка? иное)? MAC-адрес/Ethernet-порт;
   есть ли SSH (пользователь/ключ) или агент для управления Basalt (запуск/конфиг)? Basalt: порт (8080?), какая модель/alias, где `basalt_config.json`,
   стартует ли автоматически при загрузке? (Сейчас машина выключена, с сервера не видна.)
2. **Авторизация Hermes Webapp**: username+password (предлагаю) или Nous Portal OAuth / self-hosted OIDC? (Nous refresh-token истёк 2026-11-26 —
   потребуется перелогин, если выбираем OAuth.)
3. **Расположение Orbit в UI**: отдельная верхняя вкладка «Orbit» или подвкладка внутри AI Lab/«Сеть»? Какой публичный домен для подписок Happ
   (например `sub.kesha6.netcraze.pro` или `orbit.kesha6.netcraze.pro`) и можно ли пробросить его на сервер через KeenDNS?
4. **OmniRoute и Hermes**: делать ли OmniRoute основным провайдером Hermes (default и/или профилей) или только отдельным шлюзом для сторонних клиентов?
   Какие бесплатные провайдеры OmniRoute включать (или «включить все с авто-роутингом»)? Нужен ли OmniRoute-дашборд наружу (отдельный домен) или достаточно Контура?
5. **Immich/Nextcloud**: считаем существующую панель «Сейф» (`weekbackup`, 8091) каноническим механизмом обновления и оборачиваем её в Контур,
   или переносим логику обновлений в hub/lab-bridge (панель 8091 можно оставить как есть)? Оставляем ли Telegram-бота `manager.py` или выводим из эксплуатации?
6. **Hermes Telegram на сервере**: включать ли бота на сервере (тогда нужно выключить его на Windows, чтобы не было конфликта одного токена)?
7. **Прокси/сеть**: KeenDNS пробрасывает HTTPS → HTTP на `192.168.1.100:9120`? Известен ли IP, с которого приходят запросы (для `trusted_proxies`)?
   Нужно ли публиковать API-server Hermes (8642) дальше LAN?
8. **Desktop-приложение Hermes**: кроме Webapp, нужно ли зарегистрировать сервер как remote-бэкенд в Hermes Desktop на Windows (multi-connection),
   или достаточно браузера/телефона?

---

## 7. Приложения
- Контекст-файлы: `README.md`, `STUDIO.md`, `STUDY.md`, `docker-compose.yml`, `compose.studio.yml`, `hub/*`, `manager.py`, `.env-example`,
  `/opt/weekbackup/{README.md,WEB.md,STATUS.md,web/}` (сервер), `~/.omniroute/*` (сервер), Orbit `README.md/app.py/routes.py/index.html`,
  `~/progrmming/AI-Home-Lab/temp/docs/final-tz-hermes-home-lab.md` (исторический контекст «AI Lab»).
- Снимки состояния на 2026-12-23: `docker compose config` (в проекте), `hub/hub.env` (ключи), `~/.hermes/config.yaml`, xray `config.json`.
