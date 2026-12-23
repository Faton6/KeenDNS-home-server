# ТЗ v2.1 — «AI Lab» на базе Homarr: единое окно для Hermes, локального ИИ (Basalt + OmniRoute), Orbit, обслуживания Immich/Nextcloud

Дата: 2026-12-23. Статус: черновик к согласованию (реализация не начата). Заменяет v1.0 и v2.0.
Изменение v2.0: в качестве единого окна/дашборда выбирается **Homarr v2** (https://homarr.dev, open-source); Контур (Studio) остаётся специализированным
приложением (viblearn, публикации; прокси для Orbit). Вся логика управления сервисами — через host-агент `lab-bridge`; Homarr получает статусы/действия
через **Custom Widgets v2** и интеграции.
Изменение v2.1: учтены ответы заказчика (§6.0). Ключевое: **Homarr — главный фреймворк управления всеми сервисами**; Hermes Webapp — вход по паролю;
Telegram включаем на сервере (на Windows заказчик выключает); 192.168.1.64 — включение по WoL, управление по SSH-ключу (на .64 пока ничего не настраивать);
OmniRoute — наружу только API-домен `aichat.kesha6.netcraze.pro` (дашборд не публикуется), OmniRoute подключается к Hermes; Orbit — публичный домен только для раздачи
подписок, управление через общий сервис; KeenDNS-привязки настраивает заказчик.

---

## 0. Контекст «как есть» (разведка 2026-12-23)

### 0.1 Сервер и доступ
- `debian@192.168.1.100`, Debian 13 (trixie), kernel 6.12, 349 ГБ свободно; сеть — Wi-Fi (`wlp1s0`).
- KeenDNS-домены: `contur.kesha6.netcraze.pro` (Studio), `immich.…`, `nextcloud.…`, `collabora.…`. Планируется `hermes.kesha6.netcraze.pro` → `192.168.1.100:9120`;
  под Homarr — предложено `home.kesha6.netcraze.pro` (или `hub/…`, обсудить) → `:7575` (см. §6).
- systemd: `home-service.service` (docker compose up, WorkingDirectory `/media/debian/service_disk/home_service`), `weekbackup-local.timer` (02:00),
  `weekbackup-cloud.timer` (05:00; **сейчас failed**), `weekbackup-web.service` (панель «Сейф» :8091), `xray.service`, `xray-lan-guard.service`.
- Пользователь `debian` **не в группе docker** (docker требует sudo).

### 0.2 Контур / Studio (`/media/debian/service_disk/home_service`)
- `hub/` — Python WSGI (`server.py`, `jobs.py`, `study.py`, `connections.py`, `sources.py`, `publish.py`, `coursekit.py`), SPA `hub/web/{index.html,ui.js,study.js,…}`.
- Контейнер `home_service-studio-1` (compose `compose.studio.yml`), `192.168.1.100:8787`, `read_only: true`, `cap_drop: ALL`, без docker.sock,
  `extra_hosts: host.docker.internal:host-gateway`, volume `studio-data:/data` (SQLite `hub.sqlite`, `connections.json`).
- Аутентификация: `HUB_PASSWORD`, cookie `hub` (12 ч), CSRF `X-Home: 1` + JSON; rate-limit; `PUBLIC_URL=https://contur.kesha6.netcraze.pro`.
- Страницы SPA: Обзор, Исследования, Instagram, Архив, Сервисы, Настройки, viblearn. «Сервисы» — ссылки + health-точки (Immich/Nextcloud/Collabora/Portainer).
- `hub.env`: `HERMES_URL` пуст, `HERMES_KEY` задан, `HERMES_MODEL=hermes-agent`, `IMMICH_URL=http://immich-server:2283`, `VISION_URL` пуст, ссылки `IMMICH_LINK/CLOUD_LINK/OFFICE_LINK`.
- CSP: `default-src 'self'; frame-ancestors 'none'` — встраивание Контура во iframe **запрещено** без правки заголовка.
- Задуманная интеграция с Hermes Gateway (API-server :8642, `HERMES_URL=http://host.docker.internal:8642`) не включена.

### 0.3 Сервисы стека
- Immich: `immich_server:5083`, `immich_machine_learning:3003`, `immich_postgres`, `immich_redis`; `IMMICH_VERSION=release`.
- Nextcloud: `nextcloud:8080` (`nextcloud:35.0`), `nextcloud_db` (MariaDB), `collabora:8090`; апгрейд 33→34→35 выполнен.
- `manager.py` (host): Telegram-бот (`/status /update /backup /health /metrics /stop /startservice`), простой `docker compose pull/up`, GPU-пауза; systemd-юнита нет.
- `/opt/weekbackup` («Сейф», Flask :8091, LAN-only, пароль): бэкапы HDD/облако, verify/restore; **раздел «Сервисы» уже умеет: статус Immich/Nextcloud-контейнеров, версии,
  обновление Immich/Nextcloud с предварительным свежим дампом БД**; root-хелпер `web_helper.py` с белым списком; API `/api/status`, `/api/logs`, `POST /api/<action>`.
- Xray: 127.0.0.1:1080 socks, 0.0.0.0:11080 socks (лог/пароль, tv-lan), 0.0.0.0:11081 http (только ТВ .71/.75); outbound stepavpn NL#3.2 `217.60.32.178`, exit `94.183.228.167`.
- Прочее: `~/projects/tg-shell-bot`; `amnezia/awg0-client-debian.conf`.

### 0.4 Hermes Agent v1.0.8 на сервере (~debian/.hermes)
- Перенесены настройки/ключи/скиллы/память/профили `ctf, prog, ptlab, research` (без истории); `hermes-modes sync` — drift none; обёртки `~/.local/bin/hermes-<mode>`.
- Модели: default → `deepseek-flash/deepseek` (Nous-логин истёк), ctf/ptlab/research → deepseek-flash, prog → `openai-codex/gpt-6.1-sol`.
- `.env`: `DEEPSEEK_API_KEY`, `TELEGRAM_*`, `TELEGRAM_PROXY=socks5://127.0.0.1:1080`, `HTTPS_PROXY/HTTP_PROXY=socks5h://127.0.0.1:1080`, `NO_PROXY=localhost,127.0.0.1,::1`.
- Gateway-сервис **не установлен**; `webapp.enabled=false`.
- Возможности: `hermes webapp` (отдаёт gateway; `webapp.port` default **9120**, `webapp.host`, `webapp.public_url`; вне loopback обязателен
  провайдер входа: Nous OAuth / self-hosted OIDC / session token / **username+password** (`hermes webapp password`); за TLS-прокси — `dashboard.trusted_proxies`);
  `hermes gateway install [--system --run-as-user debian --start-now]`; API-server (OpenAI-compat, `API_SERVER_ENABLED/KEY/PORT/HOST`, default 127.0.0.1:8642);
  Hermes Desktop — multi-connection (remote backend'ы). `hermes dashboard` — deprecated.

### 0.5 OmniRoute
- Установлен npm-global под nvm (Node v24.15.0), команда `omniroute`, данные `~/.omniroute` (`storage.sqlite` ~1 МБ, `.env` c `INITIAL_PASSWORD`,
  `OMNIROUTE_ALLOW_PRIVATE_PROVIDER_URLS`, `call_logs/`, `db_backups/`), сейчас **не запущен**, systemd-юнита нет.
- Порт **20128** (Next.js 16): Dashboard `http://localhost:20128` (+ `/dashboard`), OpenAI-совместимый API `http://localhost:20128/v1`.
- Open-source AI-gateway (MIT): ~540 провайдеров, 78 free, 311 free-моделей, smart routing/fallback, quota-aware, кэш, шифрованные ключи, локальные OpenAI-совместимые провайдеры.
- В БД: `provider_connections` 1, `api_keys` 1, `usage_history` 4, `call_logs` 7 и др.

### 0.6 Устройство локального ИИ `192.168.1.64`
- Заказчик (2026-12-23): устройство **включено**, **включение по WoL** работает; **SSH поднят** (порт 22); бэкенд сервиса будет подключаться **по SSH-ключу**.
  На .64 пока ничего настраивать не требуется — только заложить управление в сервисе (WoL + SSH-транспорт). RTX 5070 Ti (Blackwell sm_120), 32 ГБ RAM, Basalt.
- Basalt (jesdga95/basalt): локальный engine, OpenAI+Anthropic API и web UI на одном порту, MoE-оффлоад в RAM; `basalt serve --config basalt_config.json`
  (пример: `server.port: 8080`, `models[].alias`, `max-context`, `kv`); `GET /health` (поле `loaded`). Порт/модель/конфиг на .64 уточняются при внедрении.
- Наблюдение (2026-12-23): с сервера `192.168.1.64` не пингуется (ARP INCOMPLETE), с Windows-хоста проверки недостоверны (TUN-перехват) — см. §6.1 п.8.

### 0.7 Orbit (vless-manager)
- Источник: `C:\Users\PC\Documents\Codex\2026-12-23\github-com-sweetpotatohack-vless-manager-c\outputs\Orbit` (app.py, routes.py, index.html, orbit.db, requirements: fastapi/uvicorn/httpx/qrcode).
- Панель Happ-подписок VLESS: users, providers (HTTPS-подписки/строки), маршруты (Telegram/Instagram/YouTube/Discord/OpenAI), расход LTE, `modern`-формат, QR.
  Выдача `GET /sub/<token>` (профили home/LTE, группа only Mobile). `uvicorn` на `127.0.0.1:8765`; middleware пускает только localhost (кроме `/sub/*`),
  POST `/api` требует `X-Orbit: 1`; `ORBIT_PUBLIC`; sync раз в 12 ч; X-Frame-Options DENY.

### 0.8 Homarr v2 — выбранный единый дашборд (research 2026-12-23)
- Открытый self-hosted dashboard (homarr.dev, `homarr-labs/homarr`): v2 (тег `ghcr.io/homarr-labs/homarr:v2`), Docker Compose, порт **7575**,
  данные `/appdata` (SQLite `/appdata/db/db.sqlite`), env `SECRET_ENCRYPTION_KEY` (64 hex, хранить и не менять).
- Опционально монтируется `/var/run/docker.sock` → интеграция **Docker** (виджет Docker stats: статусы контейнеров; «Mount the Docker socket only when Homarr needs Docker discovery or management»).
- Онбординг `/init`: локальный администратор (логин/пароль), тема, язык (26), колонки борда; затем **Management**: Boards, Apps, Widgets, Integrations, Custom Widgets, API.
- **Boards** (страницы-дашборды, у каждой Base+Mobile layout, фикс. ячейки 200×200, «Контейнеры»/секции для группировки; доступ: public / users / groups; у пользователя своя home-board).
- **Apps** — плитка-ссылка (имя, URL, иконка, опциональная проверка статуса). Десятки встроенных **Widgets**: iFrame (клиентский embed; сайт должен разрешать
  `frame-ancestors`), Custom API (рендер Custom Widget), Docker stats, Immich Album Carousel / Immich Server Stats, Nextcloud Calendar/Notifications, llama.cpp (health/модель/скорость) и др.
- **Integrations** (80+): Immich (API key со списком прав), Nextcloud (логин + app password), Docker (env/сокет), llama.cpp и др. URL интеграций должны быть доступны
  **из контейнера Homarr** (в сети `cloud`: `http://immich-server:2283`, `http://nextcloud`).
- **Custom Widgets v2**: JSON-определение `homarr-custom-widget-v2` (API sources, queries, actions, опции, safe JSX); запросы выполняются **на сервере** Homarr;
  креды шифруются отдельно (в exports/браузер не попадают); **ActionButton/ToggleSwitch** (действия — только для аутентифицированных и с объявленным правом);
  обновление по refresh interval; авторство — в Management → Custom Widgets (workbench/MCP/Workshop-импорт).
- **Auth**: credentials, OIDC, LDAP (Single Sign-On); **API**: REST + tRPC + MCP, ключи `ApiKey: <id>.<token>`, read-only ключи; `GET /api/health/live` без auth.
- Роль в проекте: **единое окно** (входная точка + статусы + быстрые действия + плитки-ссылки на всё, включая Hermes Webapp, OmniRoute, Orbit, Контур, Сейф).
  Тяжёлые/специализированные интерфейсы (viblearn/публикации Контура) остаются в Контуре; при необходимости встраиваются в Homarr через iFrame после ослабления CSP у Контура.

---

## 1. Цель и границы

Цель: **одно окно — Homarr** для управления домашней AI-лабораторией и связанными сервисами + удобный удалённый доступ к Hermes с любого устройства.

1. **Homarr** разворачивается на сервере, публикуется (KeenDNS) и наполняется бордами «Дом», «AI Lab», «Сервисы/Обслуживание», «Сеть» (см. FR-0).
2. **Удалённый Hermes**: Webapp на `https://hermes.kesha6.netcraze.pro` (KeenDNS → `192.168.1.100:9120`) с авторизацией (FR-1).
3. **AI Lab → Hermes** (борд Homarr): статус/управление Hermes через Custom Widget → `lab-bridge` (FR-2).
4. **AI Lab → Локальный ИИ** (борд Homarr): включение/статус 192.168.1.64 (Basalt) + OmniRoute как единый API-шлюз (DeepSeek + local + free) (FR-3).
5. **Orbit**: сервис на сервере, перенос БД, доступ из Homarr (плитка/через Контур-прокси при необходимости), публичный `/sub/<token>` (FR-4).
6. **Обслуживание Immich/Nextcloud**: статусы, версии, бэкапы, обновления — на борде Homarr (Custom Widget + интеграции + Docker) с переиспользованием «Сейфа» (FR-5).
7. Никаких изменений в текущих данных/сервисах без бэкапа; существующие separated-сервисы продолжают работать.

Вне рамок: замена Контура, переписывание viblearn, изменение Xray-роутинга (кроме интеграции Orbit), мобильное приложение, Kubernetes.

---

## 2. Функциональные требования

### 2.1 FR-0. Платформа единого окна — Homarr v2

1. **Развёртывание**: сервис `homarr` в `docker-compose.yml` проекта home_service (или отдельный compose-файл, подключаемый к сети `cloud`):
   - image `ghcr.io/homarr-labs/homarr:v2` (зафиксировать минорную версию; обновление — по регламенту с бэкапом `/appdata`);
   - порт `7575`, bind: `192.168.1.100:7575` (наружу — только через KeenDNS, см. п.2);
   - volume: `./homarr/appdata:/appdata` (или named volume) + `SECRET_ENCRYPTION_KEY` (64 hex) в `.env` проекта (не коммитить; при бэкапах сохранять);
   - сеть `cloud` (доступ к `immich-server:2283`, `nextcloud:80`, `collabora:9980`), `extra_hosts: host.docker.internal:host-gateway` (для lab-bridge);
   - по решению — сокет Docker: `/var/run/docker.sock:/var/run/docker.sock` (для интеграции Docker/виджета Docker stats; альтернатива — docker-socket-proxy; риск: Homarr получает доступ к docker API);
   - `restart: unless-stopped`, healthcheck (по `GET /api/health/live`), лимиты ресурсов.
2. **Публикация**: KeenDNS-домен (например `home.kesha6.netcraze.pro` → `192.168.1.100:7575`, HTTPS терминирует роутер); доступ только через HTTPS;
   проверить поведение Homarr за прокси (заголовки, `AUTH_URL`/`BASE_URL`-подобные настройки, если требует; см. docs «Proxies and Certificates»).
3. **Аутентификация**: локальный админ (`username/password`; пароль длинный, хранить в менеджере) — основной вариант; при желании — SSO (OIDC/LDAP) позже.
   Борды с чувствительными действиями (AI Lab, Обслуживание) — restricted (только admin-пользователи); «Дом» может быть доступен локальным пользователям.
   Обязательно: сменить дефолтный пароль онбординга, отключить анонимный доступ к бордам с действиями.
4. **Борды и наполнение (MVP)**:
   - **«Дом»**: Apps-плитки (Immich, Nextcloud, Collabora, Контур, Hermes, OmniRoute, Orbit, Сейф/бэкапы, портainer? нет) с иконками и status-check URL;
     опционально часы/погода/календарь Nextcloud.
   - **«AI Lab»**: секции/контейнеры **Hermes** (Custom Widget FR-2 + плитка «Открыть Hermes»), **Локальный ИИ** (Custom Widget FR-3: состояние .64/WoL/Basalt),
     **OmniRoute** (Custom Widget FR-3 + плитка «OmniRoute Dashboard»).
   - **«Сервисы / Обслуживание»**: интеграционные виджеты Immich (Server Stats), Nextcloud (Notifications/Calendar), Docker stats (контейнеры),
     Custom Widget «Обновления» (FR-5), плитка «Сейф» (weekbackup :8091).
   - **«Сеть»** (опционально): Orbit плитка, Custom Widget «Xray/прокси» (проверка SOCKS 1080 → exit IP, статус xray.service).
   - **Роль Homarr (решение заказчика):** Homarr — главный фреймворк управления всеми домашними сервисами; в него переносим управление Hermes, локальным ИИ/OmniRoute,
     Orbit (панель — через Контур-прокси), обновления/бэкапы Immich/Nextcloud. Контур остаётся специализированным приложением (viblearn, публикации) и прокси-владельцем Orbit.
5. **Бэкап/экспорт**: `/appdata` (БД+ключ) включается в регулярный бэкап (weekbackup или отдельная задача); проверить restore на тестовой копии;
   Management → Tools → Backups/Export использовать для переносов.
6. **Обновления Homarr**: pin тега; обновление — после бэкапа `/appdata` (v1→v2 миграция БД необратима; у нас сразу v2).
7. **Совместимость**: не ломать существующие порты/сервисы; Homarr не заменяет Контур и Сейф, а агрегирует.

**Критерии приёмки FR-0:** борд открывается по HTTPS-домену, вход по паролю; виджеты/плитки отдают актуальные статусы; после ребута сервера Homarr поднимается
(compose restart), данные на месте; бэкап/восстановление `/appdata` проверены; секреты не в git.

### 2.2 FR-1. Удалённый доступ к Hermes (Webapp) — `hermes.kesha6.netcraze.pro:9120`

1. Установить gateway как systemd-сервис от `debian` (`hermes gateway install --system --run-as-user debian --start-now` или user-unit + linger), автозапуск.
2. Включить Webapp: `webapp.enabled: true`, `webapp.host: 192.168.1.100` (или `0.0.0.0`), `webapp.port: 9120`, `webapp.public_url: "https://hermes.kesha6.netcraze.pro"`.
3. Авторизация: **username+password** (`hermes webapp password`) — решение заказчика (OAuth/OIDC не используем).
4. `dashboard.trusted_proxies: ["<IP роутера/CIDR>"]` (KeenDNS терминирует TLS и ходит на `192.168.1.100:9120` по HTTP) — иначе `X-Forwarded-Proto: https` отвергается.
5. Проверить с телефона/ПК: вход, чат, вложения, смена пароля; `hermes webapp --status` → Serving at …; порт наружу не публиковать.
6. (Опционально) API-server Hermes `127.0.0.1:8642` (`API_SERVER_ENABLED`, `API_SERVER_KEY`) и `HERMES_URL=http://host.docker.internal:8642` в Контуре — оживит интеграцию viblearn.
7. **Telegram на сервере (решение заказчика):** включить — gateway поднимет бота по `TELEGRAM_BOT_TOKEN` + `TELEGRAM_PROXY=socks5://127.0.0.1:1080` из `.env`.
   На Windows-инстансе Telegram отключает заказчик (один токен — один polling).

**Критерии:** Webapp отвечает 200 через KeenDNS, редирект на форму входа; без входа недоступно; gateway переживает ребут; в Homarr плитка «Hermes» и Custom Widget видят статус webapp (см. FR-2); Telegram-бот на сервере работает (на Windows выключен).

### 2.3 FR-2. AI Lab → секция «Hermes» (Homarr)

- **Custom Widget «Hermes» (v2)**:
  - API source: `lab-bridge` (`http://host.docker.internal:8790`, bearer-токен в зашифрованных кредах Homarr);
  - queries: `/hermes/status` (systemd active/state, PID, uptime, версия, `gateway_state.json`: served_profiles/active_agents, webapp статус/порт),
    `/hermes/profiles` (профиль → model/provider, скиллы enabled, drift), `/hermes/logs?tail=100` (gateway/errors), при желании `/hermes/sessions?limit=10`;
  - actions (ActionButton): `restart gateway`, `start`, `stop` (по подтверждению — cм. примечание о подтверждениях); кнопка-ссылка «Открыть Hermes ↗»;
  - отображение: бейджи статуса, карточки профилей, сворачиваемый лог-хвост, подсветка ошибок; при недоступности — degraded-состояние без падения виджета.
- **Плитка**: App «Hermes» → `https://hermes.kesha6.netcraze.pro` с проверкой статуса.
- **Подтверждения опасных действий**: Homarr ActionButton не запрашивает пароль; политика — либо разрешить только admin-пользователям (борд restricted),
  либо перенести «опасные» кнопки в Контур-страницу (если заказчик хочет re-auth паролем) — см. §6.
- «Интеграция viblearn» (HERMES_URL/HERMES_KEY, `/diagnose`) остаётся в Контуре (Настройки → Подключения) — блок «Проверить» можно показать в виджете ссылкой.

**Критерии:** виджет обновляется ≤10–15 с; показывает живые данные; restart из виджета поднимает gateway; ошибки видны; при выключенном Hermes борд работает.

### 2.4 FR-3. AI Lab → секция «Локальный ИИ» (Basalt + OmniRoute)

#### 2.4.1 Машина 192.168.1.64
- **Статус (решение заказчика, 2026-12-23):** устройство включено, **включение по WoL** работает; **SSH поднят** (порт 22). На .64 пока ничего настраивать
  не требуется — управление закладывается в сервисе: бэкенд `lab-bridge` подключается к .64 **по SSH-ключу** (ключ генерируется на сервере, публичная часть
  один раз добавляется в `authorized_keys` на .64 на этапе внедрения).
- **Custom Widget «Local AI»**: состояние `off / booting / online / basalt starting / model ready / error`:
  - наличие в сети: ping/ARP через `lab-bridge` (`/host/ping?host=192.168.1.64`);
  - **кнопка «Включить»** → `POST /wol` (magic packet; MAC/broadcast-интерфейс фиксируются на этапе внедрения);
  - SSH-проверка: `lab-bridge` → `ssh` по ключу (uptime/load, факт запуска `basalt`, `basalt doctor` при наличии) — в MVP только чтение;
  - Basalt (когда запущен): `GET http://192.168.1.64:8080/health` (поле `loaded`), модель/alias; ссылка «Basalt UI» (`http://192.168.1.64:8080`) — если включён;
  - расширение (по мере надобности): `restart basalt`, просмотр/правка `basalt_config.json` (модель/alias/gpu/kv/max-context/port), список моделей — через SSH-транспорт lab-bridge.
- Деградация: при `off` карточка показывает «Выключен (последний онлайн …)», кнопка «Включить» доступна; после WoL — опрос до `online`/`model ready` с прогрессом.
- **Замечание (проверить на P3):** 2026-12-23 с сервера `192.168.1.64` не пингуется (ARP INCOMPLETE), хотя заказчик подтверждает WoL/SSH; с Windows-хоста проверки
  недостоверны (TUN-перехват). До реализации убедиться, что сервер видит .64 по сети (AP-изоляция Wi-Fi, сон устройства) и что WoL из LAN сервера работает.

#### 2.4.2 OmniRoute
- Запустить как systemd-сервис (автозапуск), порт `20128`, данные `~/.omniroute`; привязка `127.0.0.1`/`192.168.1.100`; **дашборд наружу не публикуется** (решение заказчика).
- Провайдеры: **DeepSeek** (ключ), **Локальная модель** (OpenAI-compatible `http://192.168.1.64:8080/v1`, когда online), **free-провайдеры OmniRoute** (1–2 проверенных на старте, набор расширяется).
  Комбо/маршрут по умолчанию: `local(online) → deepseek → free-fallback` (политику фиксируем в настройке OmniRoute).
- **Custom Widget «OmniRoute»**: статус сервиса (systemd), uptime, `GET /v1/models` (наличие deepseek/local/free), сводка usage/call_logs, ошибки последних запросов;
  кнопки start/stop/restart; плитка «OmniRoute Dashboard» (`http://192.168.1.100:20128`, только LAN); API-ключи клиентов — в дашборде OmniRoute (MVP), при желании — из виджета.
- **Наружу (решение заказчика):** отдельный домен **`https://aichat.kesha6.netcraze.pro`** — только для доступа к API (KeenDNS-привязку настраивает заказчик;
  ориентир — порт 20128 / путь `/v1`, уточнить на внедрении). Дашборд по этому домену не публикуется. Внешние чат-клиенты (Open WebUI и т.п.) используют `https://aichat.kesha6.netcraze.pro/v1` + ключ OmniRoute.
- **Hermes подключается к OmniRoute (решение заказчика):** в Hermes добавляется провайдер OpenAI-compatible `base_url=http://127.0.0.1:20128/v1` + ключ OmniRoute —
  для default и/или профилей (Hermes получает DeepSeek + local + free через OmniRoute).
- LAN-адрес для прочих клиентов: `http://192.168.1.100:20128/v1`.

**Критерии:** WoL доводит .64 до online/`model ready`; OmniRoute живёт как сервис и переживает ребут; `/v1/models` с ключом возвращает deepseek + local(online) + free; чат-запрос проходит
для deepseek и local; при выключенной .64 запросы к local не валят роутер (fallback); виджет обновляется ≤15 с; `https://aichat.kesha6.netcraze.pro/v1` отвечает (дашборд снаружи закрыт);
Hermes использует OmniRoute как провайдера.

### 2.5 FR-4. Orbit: сервис + доступ из Homarr

- **Перенос и развёртывание**: код Orbit + `orbit.db` (миграция с Windows); сервис на сервере (Docker-контейнер в сети `cloud` или systemd+venv), слушает loopback/внутренний порт;
  `ORBIT_PUBLIC` — публичный базовый URL для ссылок подписки.
- **Публичный домен (решение заказчика)**: будет отдельный домен **только для раздачи конфигов** — публикуется лишь `GET /sub/<token>` (без панели и `/api`, без журналирования URL);
  имя домена и KeenDNS-привязку настраивает заказчик (ориентир — `sub.kesha6.netcraze.pro`, уточнить в §6.1).
- **Управление — через общий сервис (решение заказчика)**: панель Orbit остаётся localhost-only (middleware Orbit пускает только localhost/127.0.0.1, кроме `/sub/*`);
  тонкий **same-origin прокси в Контуре** (`/orbit/*` → сервис Orbit, сессия Контура; прокси передаёт `Host: localhost`; POST — с CSRF-заголовком Контура + `X-Orbit: 1`),
  Homarr-плитка «Orbit» открывает `https://contur…/orbit/…`. Отдельный домен для панели не создаётся.
- Функционал панели без изменений: users/providers/usage/rules/QR; sync 12 ч; данные из перенесённого `orbit.db`.

**Критерии:** в Homarr плитка Orbit открывает панель (авторизованно, через Контур); CRUD сохраняется; `/sub/<token>` по публичному HTTPS-домену раздачи подписок принимается Happ (проверка curl + QR);
падение Orbit не ломает Homarr/Контур.

### 2.6 FR-5. Обслуживание Immich/Nextcloud (Homarr)

- **Решение заказчика:** Homarr — главный фреймворк управления всеми сервисами; в него переносим управление всем (включая обновления/бэкапы).
  «Сейф» (`weekbackup`, :8091) остаётся бэкендом/исполнителем бэкапов и обновлений, его веб-панель — вторичный доступ (плитка).
  `manager.py` не развивается и выводится из эксплуатации (функции покрываются Homarr + lab-bridge; подтвердить в §6.1 п.9).
- **Интеграции Homarr**: Immich (API key со списком прав из docs: `album.statistics, album.read, album.create, user.read, user.update, asset.read, asset.view, asset.download, asset.statistics, server.statistics, server.about`; URL `http://immich-server:2283`),
  Nextcloud (пользователь + app-password; URL `http://nextcloud`), Docker (сокет/`DOCKER_SOCKET_PATHS`) — виджеты: Immich Server Stats, Nextcloud Notifications/Calendar, Docker stats.
- **Custom Widget «Обслуживание»** (через `lab-bridge` → `/opt/weekbackup` root-хелпер и/или docker):
  - статусы контейнеров и health (Immich, Nextcloud, Collabora, Studio), текущие версии (running image/tag vs `.env`: `IMMICH_VERSION`, `NEXTCLOUD_IMAGE`),
  - доступные обновления (Immich — GitHub releases/ghcr; Nextcloud — Docker Hub; правило «только следующий мажор»: 35→36, не 35→37),
  - состояние weekbackup: последний успешный локальный проход (`/mnt/backup-hdd/service-backups/last-success.txt`), статусы `weekbackup-local/cloud` (cloud сейчас **failed** → алерт),
  - кнопка «Проверить обновления»; кнопка «Обновить» (Immich/Nextcloud) → задание lab-bridge: свежий дамп БД (как в `update_job.py` weekbackup) → pull/пересоздание контейнеров → ожидание health → отчёт;
    длительная операция — статус опрашивается виджетом (job id).
  - опасные действия: подтверждение (Homarr ActionButton не спрашивает пароль → политика: только admin-борд; либо кнопка ведёт на Контур-страницу с re-auth; §6).
- Сохранить «Сейф» (:8091) как отдельный UI для бэкапов/восстановления/проверки (плитка в Homarr + ссылка из виджета).

**Критерии:** видны версии/апдейты/бэкапы; обновление создаёт дамп и логирует шаги; попытка перескока мажора блокируется; failed-статус бэкапа виден.

---

## 3. Архитектура

### 3.1 Схема (обновлено под Homarr)
```
                       Keenetic (KeenDNS, HTTPS-прокси)
   hermes.…:9120   home.…:7575 (Homarr)   contur.…:8787 (Studio)   sub.…:Orbit   (LAN-порты не в интернет)
        │                 │                      │                      │
        ▼                 ▼                      ▼                      ▼
┌────────────────┐  ┌───────────────────────────────┐   ┌──────────────────────────┐   ┌───────────────┐
│ Hermes gateway │  │ Homarr v2 (docker :7575)       │   │ Контур (studio :8787)     │   │ Orbit service │
│ systemd(debian)│  │  boards/widgets/integrations   │   │ SPA/WSGI, hub.sqlite      │   │ FastAPI :8765 │
│ API-server:8642│  │  Custom Widgets → lab-bridge   │   │ /orbit/* proxy (вариант A)│   │ /sub/<token>  │
└───────┬────────┘  └───────────┬───────────────────┘   └────────────┬─────────────┘   └───────┬───────┘
        │ systemctl/journal     │ HTTP (token) host.docker.internal:8790                     │
        │ /hermes/**            ▼                                                            │
        │            ┌────────────────────────────────────────────────────┐                   │
        └───────────►│ lab-bridge (host root/systemd, 127.0.0.1:8790)      │◄──────────────────┘(нет)
                     │ whitelist: hermes status/restart/logs; omniroute     │
                     │ start/stop; WoL .64; ping/health; docker compose      │
                     │ update (делегирует weekbackup root-хелперу)          │
                     └───────┬───────────────────────┬──────────────────────┘
                             ▼                       ▼
                 OmniRoute :20128 (systemd)   weekbackup «Сейф» :8091 + /opt/weekbackup (root helper)
                  ├ DeepSeek (key)             Docker: immich/nextcloud/collabora/studio/homarr
                  ├ local Basalt 192.168.1.64:8080
                  └ free providers
```

### 3.2 lab-bridge (host-агент, без изменений по смыслу)
- Python, systemd (root или дедик с правами), слушает `127.0.0.1:8790`; доступ из Homarr/Контура: `http://host.docker.internal:8790` (уже есть `extra_hosts`; Homarr добавить `host-gateway`).
- Bearer-токен (генерируется при установке; хранится в `hub/hub.env`/Homarr-кредах шифрованно); IP-фильтр (docker bridge подсети); аудит-лог вызовов.
- Эндпоинты: `GET /health`; `GET /hermes/status|profiles|logs|sessions`; `POST /hermes/{start,stop,restart}`; `GET /omniroute/status`; `POST /omniroute/{start,stop,restart}`;
  `POST /wol/{host}`; `GET /host/{ping,arp,port}`; `GET /services/status|updates`; `POST /services/update`; `GET /weekbackup/status|logs`; `GET /disk`. Белый список, таймауты, только JSON.
- Для обновлений/статусов переиспользовать root-хелпер `/opt/weekbackup` (импорт функций или вызов его локального API) — не дублировать привилегированный код.

### 3.3 Изменения по компонентам
- **Homarr**: compose-сервис `homarr`, `.env` (`SECRET_ENCRYPTION_KEY`, `HOMARR_URL` и пр.), борды/плитки/интеграции (Immich, Nextcloud, Docker), Custom Widgets
  («Hermes», «Local AI», «OmniRoute», «Обслуживание», опц. «Xray»), API-источники → lab-bridge; при необходимости iFrame-виджеты (после проверки `frame-ancestors`).
- **Контур (минимально)**: без перестройки UI; опционально: `/orbit/*` прокси (вариант A FR-4), при желании — ослабить CSP `frame-ancestors` под домен Homarr (для iFrame),
  опционально `HERMES_URL/HERMES_KEY` для viblearn. Никаких новых страниц AI Lab в Контуре (роль отдана Homarr), если заказчик не решит иначе (§6).
- **Hermes**: `webapp.*`, `dashboard.trusted_proxies`, systemd gateway; опционально API-server и провайдер OmniRoute.
- **OmniRoute**: systemd unit; провайдеры/комбо; порт 20128 (LAN/loopback).
- **Orbit**: сервис + БД + публичный `/sub/`.
- **weekbackup**: без изменений; используется как исполнитель обновлений/дампов; при желании — в его `web_helper` добавить вызовы/эндпоинты под lab-bridge.

### 3.4 Секреты и безопасность
- Секреты: `.env` проекта, `hub/hub.env`, `connections.json`, зашифрованные креды Custom Widgets (Homarr, `SECRET_ENCRYPTION_KEY`), токен lab-bridge — не в git, не в UI, не в логах.
- Наружу — только HTTPS через KeenDNS: `contur.*`, `immich.*`, `nextcloud.*`, `collabora.*`, `hermes.*` (:9120), `home.*` (Homarr :7575), `sub.*` (Orbit, только /sub/). Порты 8091, 8642, 8765, 8790, 20128 — не в интернет.
- Homarr: restricted boards для админ-действий; API-ключи read-only где возможно; проверить, что `/api/health/live` — единственный неаутентифицированный.
- Docker socket в Homarr — по решению: если не хотим давать сокет, отказаться от Docker-виджета (статусы контейнеров пойдут через lab-bridge) — см. §6.
- Опасные действия (обновления, рестарты, ребут .64) — только admin-борд; при требовании re-auth — вынести кнопку в Контур (сессия + пароль).

---

## 4. Этапы

| Этап | Содержание | Результат |
|---|---|---|
| P0 | Hermes: gateway systemd, webapp 9120, пароль, public_url, trusted proxy, KeenDNS, Telegram на сервере (Windows выкл.), провайдер OmniRoute | `https://hermes.kesha6.netcraze.pro` с телефона/ПК; Telegram работает на сервере |
| P1 | Homarr: compose-сервис, KeenDNS-домен, онбординг/админ, борд «Дом» (плитки), базовые интеграции (Immich/Nextcloud/Docker) | единое окно открывается, плитки/статусы живые |
| P2 | lab-bridge + Custom Widgets «Hermes»/«Обслуживание»(статусы) на борде «AI Lab» | статус/рестарт Hermes, статусы сервисов и бэкапов из Homarr |
| P3 | OmniRoute systemd + провайдеры (DeepSeek/local/free) + виджеты Local AI/OmniRoute + WoL/Basalt | включение .64, единый `/v1`, статусы провайдеров |
| P4 | Orbit: развёртывание, БД, прокси в Контуре, публичный /sub на домене заказчика; плитка в Homarr | плитка Orbit, подписки Happ работают |
| P5 | «Обслуживание»: обновления Immich/Nextcloud через weekbackup-хелпер (кнопки/задания), алерты бэкапов | обновления и контроль из Homarr |
| P6 | Документация (README/STUDIO.md/AI-LAB.md, runbook восстановления Homarr/lab-bridge), тесты, ревью безопасности | готовность к эксплуатации |

---

## 5. Приёмка (сводно)
1. **Единое окно**: `https://home.kesha6.netcraze.pro` → вход → борд «Дом» с плитками всех сервисов; «AI Lab» с секциями Hermes/Локальный ИИ/OmniRoute; «Сервисы» со статистикой Immich/Docker/обновлениями.
2. **Hermes**: с телефона открывается `https://hermes.kesha6.netcraze.pro`, чат работает; виджет Homarr показывает статус, рестарт из виджета поднимает gateway; Telegram-бот на сервере работает (на Windows выключен).
3. **Local AI**: .64 off → «Включить» → через N с online → Basalt `loaded`; `/v1/models` OmniRoute содержит deepseek/local/free; чат через local при online, fallback на deepseek при off; Hermes подключён к OmniRoute; `https://aichat.kesha6.netcraze.pro/v1` отвечает (дашборд наружу закрыт).
4. **Orbit**: панель из Homarr (через Контур-прокси), данные с Windows перенесены; `/sub/<token>` открывается по публичному HTTPS-домену раздачи подписок и импортируется в Happ.
5. **Обслуживание**: видны версии/доступные апдейты/бэкапы; обновление делает свежий дамп и логирует шаги; блокировка перескока мажора; failed-cloud виден.
6. **Устойчивость**: падение Hermes/OmniRoute/.64/Orbit не роняет Homarr/Контур; существующие страницы/viblearn работают; тесты `python -m unittest -v` в контейнере studio — зелёные;
   Homarr `/appdata` backup/restore проверен; секреты отсутствуют в git/логах; без сессии новые действия недоступны.

---

## 6. Решения заказчика и открытые вопросы

### 6.0 Решения заказчика (ответы от 2026-12-23)

| # | Вопрос | Решение |
|---|---|---|
| 1 | Устройство 192.168.1.64 | Включено; **включение по WoL**; **SSH поднят** (порт 22). Бэкенд сервиса подключается **по SSH-ключу**. На .64 пока ничего настраивать не нужно — только заложить управление в сервисе. |
| 2 | Авторизация Hermes Webapp | **username + password** (`hermes webapp password`); OAuth/OIDC не используем. |
| 3 | Orbit | Публичный домен будет, но **только для раздачи конфигов** (`/sub/<token>`); **управление — через общий сервис** (Контур-прокси из Homarr). |
| 4 | OmniRoute | **Дашборд наружу не публикуется**; для доступа есть домен **`aichat.kesha6.netcraze.pro`** (заказчик сам настраивает KeenDNS); **OmniRoute подключить к Hermes**. |
| 5 | Единый фреймворк | **Homarr — главный фреймворк управления всем**; «в него переносим все сервисы» (управление из Homarr). |
| 6 | Hermes Telegram | **Включать** на сервере; **на Windows заказчик выключит**. |
| 7 | KeenDNS | Привязки настраивает заказчик (hermes → 9120, aichat → OmniRoute, Orbit sub-домен и пр.). |

### 6.1 Остаются открытыми (уточнить до/во время соответствующих этапов)

1. **Доступ к самому Homarr**: домен/имя дашборда (например `home.kesha6.netcraze.pro`) и проброс KeenDNS — или доступ только из LAN? (в §5 использован пример домена).
2. **Docker socket**: монтировать `/var/run/docker.sock` в Homarr (Docker-виджет/статусы контейнеров) или статусы контейнеров получать только через `lab-bridge` (без сокета)?
3. **Аутентификация Homarr**: локальный admin-пароль (по умолчанию) или SSO (OIDC/LDAP)?
4. **Политика подтверждения опасных действий**: admin-only борд (Homarr ActionButton пароль не спрашивает) или для опасных кнопок (обновления, reboot .64, restart Hermes) делать re-auth через Контур?
5. **iFrame/CSP**: ослаблять ли `frame-ancestors` у Контура/Orbit для встраивания в Homarr, или обойтись плитками и Custom Widgets (рекомендация)?
6. **OmniRoute**: какие free-провайдеры включать (по умолчанию 1–2 проверенных, расширяемо)? Подтвердить, что маршрут `aichat.kesha6.netcraze.pro` ведёт на `:20128` (`/v1`) и дашборд снаружи закрыт.
7. **Домен раздачи подписок Orbit**: точное имя (например `sub.kesha6.netcraze.pro`) и порт для KeenDNS.
8. **Сеть до 192.168.1.64**: 2026-12-23 с сервера устройство не пингуется (ARP INCOMPLETE), хотя заказчик поднял его по WoL и SSH «поднят» (проверки с Windows-хоста
   недостоверны из-за TUN). Проверить доступность .64 с сервера (Wi-Fi/AP-изоляция, сон устройства), MAC/broadcast для WoL — до P3.
9. **manager.py** (Telegram-бот): подтвердить вывод из эксплуатации (не развиваем; функции — в Homarr + lab-bridge; сейчас unit-а нет).
10. **Hermes Desktop multi-connection** на Windows: нужно подключать сервер как remote-бэкенд или достаточно Webapp?
11. **trusted_proxies** для Hermes Webapp: IP источника запросов от KeenDNS (обычно LAN-IP роутера, 192.168.1.1) — зафиксировать при настройке P0.

---

## 7. Приложения
- **Homarr docs (использованы):** `/docs/getting-started/installation/docker`, `/docs/getting-started/after-the-installation`, `/docs/management/boards`,
  `/docs/management/integrations`, `/docs/management/custom-widgets`, `/docs/management/api`, `/docs/integrations/{docker,immich,nextcloud,llama-cpp}`,
  `/docs/widgets/{iframe,custom-api}`, `/docs/advanced/{single-sign-on,proxy}`; `https://homarr.dev/llms.txt`.
- **Контекст-файлы:** `README.md`, `STUDIO.md`, `STUDY.md` (`~/progrmming/KeenDNS-home-server`), `docker-compose.yml`, `compose.studio.yml`, `hub/*`, `manager.py`, `.env-example`;
  `/opt/weekbackup/{README.md,WEB.md,STATUS.md,web/,web_helper.py}` (сервер); `~/.omniroute/*` (сервер); Orbit `README.md/app.py/routes.py/index.html`;
  `~/progrmming/AI-Home-Lab/temp/docs/final-tz-hermes-home-lab.md` (исторический контекст).
- Снимки 2026-12-23: `hub/hub.env` (ключи), `~/.hermes/config.yaml`, xray `config.json`, `docker compose config`.
