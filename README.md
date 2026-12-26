# AI Home Lab — домашний сервер, Контур и единая панель Homarr

Объединённый репозиторий домашней инфраструктуры (Debian, `192.168.1.100`): штатный **Homarr**
как единая панель, веб-студия **Контур** (`hub`) с разделом обучения **viblearn**, менеджер
подписок **Orbit**, хост-агент **lab-bridge**, адаптер **homeapp** и инструменты раскладки
виджетов Homarr.

Репозиторий: <https://github.com/Faton6/home-lab>.

На закрытой доске [Приложения](https://kesha.kesha6.netcraze.pro/boards/apps) можно
проверить порт, установить приложение из self-host и скопировать IP, порт и DNS-имя для
KeenDNS. [Как устроены каталог и доступ](deploy/home-catalog/README.md).

> Проект рассчитан на Linux-сервер с Docker Engine и Docker Compose v2 (проверено на Debian,
> диск с данными может быть NTFS, смонтированный через ntfs-3g/fuseblk).

## Состав сервисов

Сервисы написаны на Go (модуль `github.com/Faton6/home-lab`, `cmd/<сервис>` + `internal/<сервис>`):
`hub` и `homeapp` собираются в Docker-образы, `lab-bridge`, `orbit` и `home-catalog` — статические
бинари (`CGO_ENABLED=0`) в `/opt/<сервис>` под systemd.

| Сервис | Контейнер / юнит | Порт | Назначение |
|---|---|---|---|
| Homarr | `homarr` (штатный образ, digest закреплён) | 7575 | Единая панель: доски «home» и «orbit», Custom Widgets v2 |
| homeapp API | `home-api` (образ `homeapp/api:1`, подкоманда `api`) | 8080 (внутри сети) | Адаптер для виджетов: `/studio/*`, `/lab/*`, календарь iCal |
| homeapp чат | `home-chat` (образ `homeapp/api:1`, подкоманда `chat`) | 7576 | Чат Hermes (профили `ctf/prog/ptlab/research`), iframe на доске |
| Orbit UI | `home-orbit-ui` (образ `homeapp/api:1`, подкоманда `orbit-ui`) | 7577 | Полная панель Orbit для LAN; в Homarr — нативный виджет «Orbit · Управление» |
| Navidrome | `navidrome` | 4533 (внутри сети) | Музыкальная библиотека; интеграция Homarr + виджет mediaServer |
| Контур (Studio) | `home_service-studio-1` (build: `hub/Dockerfile`) | 8787 | Студия: публикации, подборки Immich, `viblearn` |
| Studio vision (опц.) | `studio-vision` (Ollama) | — | Локальные подписи к изображениям (профиль `vision`) |
| Immich | `immich_server`, `immich_machine_learning`, `immich_postgres`, `immich_redis` | 5083 (web), 3003 (ML) | Хранилище фото и видео |
| Nextcloud | `nextcloud` + `nextcloud_db` (MariaDB) | 8080 | Облачное хранилище документов |
| Collabora | `collabora` | 8090 | Онлайн-редактор офисных документов для Nextcloud |
| Orbit | `orbit.service` (systemd, `/opt/orbit/orbit`) | 8765 | Подписки VLESS: выдача, ротация, провайдеры, расход |
| lab-bridge | `lab-bridge.service` (systemd, `/opt/lab-bridge/lab-bridge`) | 8790 (внутри `172.30.0.0/24`) | Управление службами, логи, WoL машины ИИ |
| home-catalog | `home-catalog.socket` (systemd, `/opt/home-catalog/catalog`) | сокет `/run/home-catalog/api.sock` | Каталог self-host приложений для доски `apps` |
| OmniRoute | `omniroute.service` (systemd) | 20128 (только lo) | Маршрутизатор моделей; управление через lab-bridge |
| Hermes gateway | `hermes-gateway.service` (systemd) | 127.0.0.1:8642 | API Hermes для чата и профилей |
| manager.py (legacy) | — | — | Старый Telegram-бот/бэкапы основного стека, не обязателен |

Все контейнеры основного стека объединены пользовательской сетью `cloud`, сервисы панели —
сетью `homeapp`.

## Структура репозитория

```
README.md                 # этот файл
docker-compose.yml        # основной стек домашнего сервера (Immich, Nextcloud, Collabora)
compose.studio.yml        # дополнительный стек Контура (hub + опционально Ollama)
compose.studio.manager.yml
.env-example              # пример окружения основного стека (скопировать в .env)
studio.sh                 # установка/запуск Контура (создаёт hub/hub.env, задаёт PUBLIC_URL)
configure_studio.py       # правка hub/hub.env без потери секретов
manager.py                # legacy Telegram-бот / бэкапы / health-check основного стека
cmd/                      # точки входа Go-сервисов: hub, homeapp, lab-bridge, orbit, home-catalog
internal/                 # реализация сервисов на Go (hub, homeapp, bridge, orbit, catalog, httpx, ...)
hub/                      # Контур: web/ (интерфейс, go:embed), first.json, brief.md, Dockerfile, embed.go
homeapp/                  # homeapp: web/ (статика чата и orbit-ui, go:embed), Dockerfile, embed.go
hermes/                   # интеграция Hermes: skill study-coach, pairing (connect.py, install.sh)
tools/homarr/             # скрипты Custom Widgets v2 и раскладки досок Homarr
deploy/                   # systemd-юниты, compose, примеры env, build-binaries.sh: homeapp/, lab-bridge/, orbit/, home-catalog/, omniroute/
docs/                     # план и спецификация переписывания на Go (docs/superpowers/)
STUDIO-hub.md             # документация Контура (Immich, Hermes, Telegram, Instagram)
STUDY.md                  # документация viblearn (курсы, напоминания, Hermes)
STUDIO.md                 # статус интеграции Homarr и Студии (P1)
ai-lab-tz-v2.3.md         # актуальное ТЗ; v1/v2/v2.1 — история
audit-2026-12-23.md       # журнал работ по этапам
```

## Сборка и тесты

Go 1.26 (`go.mod`), все бинари собираются с `CGO_ENABLED=0`, статика встроена через `go:embed`.
Из корня репозитория:

```bash
go test ./...                                         # тесты всех пакетов (cmd/*, internal/*)
go build ./...                                        # проверка сборки
docker build -f hub/Dockerfile .                      # образ Контура (compose собирает его же)
docker build -f homeapp/Dockerfile -t homeapp/api:1 . # образ homeapp (api, chat, orbit-ui)
./deploy/build-binaries.sh                            # dist/{lab-bridge,orbit,home-catalog} + sha256sum
```

Образы `hub/Dockerfile` и `homeapp/Dockerfile` — multi-stage: `golang:1.26-bookworm` →
`debian:bookworm-slim`. Бинари из `dist/` устанавливаются в `/opt/<сервис>/` и запускаются
systemd-юнитами из `deploy/` — см. README в `deploy/lab-bridge/`, `deploy/orbit/`,
`deploy/home-catalog/`.

## Быстрый старт

Основной стек и Контур (как на сервере `/media/debian/service_disk/home_service`):

```bash
cp .env-example .env            # заполнить пути, порты, пароли
docker compose -f docker-compose.yml up -d
sh studio.sh https://studio.example.org
```

Доступ к сервисам: Immich — `http://<host>:5083`, Nextcloud — `http://<host>:8080`,
Collabora — `http://<host>:8090`, Контур — `http://<host>:8787`.

Новый слой (Homarr, homeapp, Orbit, lab-bridge, home-catalog) разворачивается по README из `deploy/`:

- `deploy/homeapp/README.md` — образ `homeapp/api:1` (`homeapp/Dockerfile`), `update-homeapp.sh`,
  compose-фрагменты, `/etc/homeapp/*.env`, видимые ссылки и откат;
- `deploy/lab-bridge/README.md` — Go-бинарь `/opt/lab-bridge/lab-bridge`, пользователь `homeagent`,
  sudoers, юниты, сеть `homeapp-mgmt`;
- `deploy/orbit/README.md` — Go-бинарь `/opt/orbit/orbit`, systemd-юнит и правила iptables;
- `deploy/home-catalog/README.md` — Go-бинарь `/opt/home-catalog/catalog` (socket activation),
  доска `apps`;
- `deploy/omniroute/` — юниты OmniRoute и firewall;
- `tools/homarr/homarr_sync.py --check|--apply` — синхронизация Custom Widgets v2 и досок Homarr
  (справочно нужен клон исходников Homarr в `homarr/`, он не коммитится).

## Nextcloud

- Образ закреплён в `.env` (`NEXTCLOUD_IMAGE=nextcloud:35.0`). Nextcloud поддерживает обновление
  только **на один мажор за раз** (`34.0 → 35.0`). После смены тега: `docker compose -f
  docker-compose.yml up -d --no-deps nextcloud` и дождаться `occ upgrade` в логах.
- Для NTFS-тома (`ntfs-3g`) `chown/chmod` не работают: в compose заданы `user: "1000:1000"`,
  `APACHE_RUN_USER=#1000`, `APACHE_RUN_GROUP=#1000`, в `config.php` —
  `'check_data_directory_permissions' => false`. Файлы данных принадлежат uid/gid 1000.
- Смонтирован весь каталог данных в `/var/www/html` (код + `config`, `data`, `custom_apps`);
  полная выкладка кода — в `nextcloud/nextcloud-data`.

## Collabora

- Работает по HTTP на порту 8090; внутри сети `cloud` доступен как `http://collabora:9980`
  (`extra_params=--o:ssl.enable=false`).
- В Nextcloud (`richdocuments`): `wopi_url = http://collabora:9980`,
  `public_wopi_url = https://collabora.<домен>` (HTTPS-форвард KeenDNS на `http://<host>:8090`),
  `disable_certificate_verification = yes`.

## Контур и viblearn

- Установка и настройка Контура — в [STUDIO-hub.md](STUDIO-hub.md). Секреты — в `hub/hub.env`
  (не коммитится), пароль генерирует `studio.sh`.
- Раздел обучения `viblearn` и Hermes — в [STUDY.md](STUDY.md); на машине с Hermes:
  `sh hermes/install.sh`.
- Контур подключён к сети `cloud` и видит Immich как `http://immich-server:2283`.

## Управление (manager.py, legacy)

Telegram-бот и автоматизация для основного стека: статус/запуск/остановка сервисов, health-check,
ежедневные бэкапы (`BACKUP_<SERVICE>_SRC/DST`), пауза контейнеров при высокой нагрузке GPU.
Переменные `TELEGRAM_TOKEN`, `TELEGRAM_CHAT_ID`, `GPU_LOAD_THRESHOLD`, `CHECK_INTERVAL` — в `.env`.
Команды: `/help`, `/status [service]`, `/backup [service]`, `/stop [service]`,
`/startservice [service]`, `/health [service]`, `/update`, `/metrics`.

## Безопасность и данные

- `.env`, `hub/hub.env`, `*.db` и прочие секреты в git не попадают (см. `.gitignore`).
- Каталоги данных `immich/`, `nextcloud/`, `nginx/`, резервные копии `_backup_*` не коммитятся.
- Immich — основной сервис: **не** используйте `docker compose down -v` (удалит тома с БД).
  Данные Immich: `immich/immich-data` (bind) и том `immich_db_data`.
- Доступ к Homarr — только у владельца; проверка сессии для встроенных панелей выполняется
  на стороне homeapp.
