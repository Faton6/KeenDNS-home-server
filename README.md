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

| Сервис | Контейнер / юнит | Порт | Назначение |
|---|---|---|---|
| Homarr | `homarr` (штатный образ, digest закреплён) | 7575 | Единая панель: доски «home» и «orbit», Custom Widgets v2 |
| homeapp API | `home-api` | 8080 (внутри сети) | Адаптер для виджетов: `/studio/*`, `/lab/*`, календарь iCal |
| homeapp чат | `home-chat` | 7576 | Чат Hermes (профили `ctf/prog/ptlab/research`), iframe на доске |
| Orbit UI | `home-orbit-ui` | 7577 | Полная панель Orbit для LAN; в Homarr — нативный виджет «Orbit · Управление» |
| Navidrome | `navidrome` | 4533 (внутри сети) | Музыкальная библиотека; интеграция Homarr + виджет mediaServer |
| Контур (Studio) | `home_service-studio-1` (build `./hub`) | 8787 | Студия: публикации, подборки Immich, `viblearn` |
| Studio vision (опц.) | `studio-vision` (Ollama) | — | Локальные подписи к изображениям (профиль `vision`) |
| Immich | `immich_server`, `immich_machine_learning`, `immich_postgres`, `immich_redis` | 5083 (web), 3003 (ML) | Хранилище фото и видео |
| Nextcloud | `nextcloud` + `nextcloud_db` (MariaDB) | 8080 | Облачное хранилище документов |
| Collabora | `collabora` | 8090 | Онлайн-редактор офисных документов для Nextcloud |
| Orbit | `orbit.service` (systemd) | 8765 | Подписки VLESS: выдача, ротация, провайдеры, расход |
| lab-bridge | `lab-bridge.service` (systemd) | 8790 (внутри `172.30.0.0/24`) | Управление службами, логи, WoL машины ИИ |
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
hub/                      # Контур: сервер (server.py, jobs.py, publish.py, study.py=viblearn, coursekit.py), web-интерфейс
homeapp/                  # адаптер home-api: studio.py, learning.py, ideas.py, lab.py, chat.py, orbit_ui.py, calendar_feed.py
lab-bridge/               # хост-агент системы (systemd): статусы, логи, рестарты, WoL (.34)
orbit/                    # Orbit: приложение и база (systemd)
hermes/                   # интеграция Hermes: skill study-coach, pairing (connect.py, install.sh)
tools/homarr/             # скрипты Custom Widgets v2 и раскладки досок Homarr
deploy/                   # systemd-юниты, compose, примеры env: homeapp/, lab-bridge/, orbit/, omniroute/
trajectory-demo/          # демо-пример для Студии (исследовательский скетч)
temp/                     # ранний MVP Hermes Home AI Lab (архив, не разворачивается)
STUDIO-hub.md             # документация Контура (Immich, Hermes, Telegram, Instagram)
STUDY.md                  # документация viblearn (курсы, напоминания, Hermes)
STUDIO.md                 # статус интеграции Homarr и Студии (P1)
ai-lab-tz-v2.3.md         # актуальное ТЗ; v1/v2/v2.1 — история
audit-2026-12-23.md       # журнал работ по этапам
```

## Быстрый старт

Основной стек и Контур (как на сервере `/media/debian/service_disk/home_service`):

```bash
cp .env-example .env            # заполнить пути, порты, пароли
docker compose -f docker-compose.yml up -d
sh studio.sh https://studio.example.org
```

Доступ к сервисам: Immich — `http://<host>:5083`, Nextcloud — `http://<host>:8080`,
Collabora — `http://<host>:8090`, Контур — `http://<host>:8787`.

Новый слой (Homarr, homeapp, Orbit, lab-bridge) разворачивается по README из `deploy/`:

- `deploy/homeapp/README.md` — образы `homeapp/py:1` → `homeapp/api:1`, compose-фрагменты,
  `/etc/homeapp/*.env`, видимые ссылки и откат;
- `deploy/lab-bridge/README.md` — пользователь `homeagent`, sudoers, юниты, сеть `homeapp-mgmt`;
- `deploy/orbit/README.md` — systemd-юнит и правила iptables;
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
