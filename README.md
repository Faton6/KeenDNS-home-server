# Home Service — домашний сервер (Immich, Nextcloud, Studio)

Единый репозиторий конфигурации домашнего сервера: Docker Compose, скрипт управления
`manager.py`, веб-студия **Studio** (`hub`) с разделом обучения **viblearn** и интеграцией
Hermes.

> Проект рассчитан на Linux-сервер с Docker Engine и Docker Compose v2 (проверено на Debian,
> диск с данными может быть NTFS, смонтированный через ntfs-3g/fuseblk).

## Состав сервисов

| Сервис | Контейнер | Порт по умолчанию | Назначение |
|---|---|---|---|
| Immich | `immich_server`, `immich_machine_learning`, `immich_postgres`, `immich_redis` | 5083 (web), 3003 (ML) | Основное хранилище фото и видео |
| Nextcloud | `nextcloud` + `nextcloud_db` (MariaDB) | 8080 | Облачное хранилище документов |
| Collabora | `collabora` | 8090 | Онлайн-редактор офисных документов для Nextcloud |
| Studio (hub) | `home_service-studio-1` | 8787 | Веб-студия: публикации, подборки из Immich, `viblearn` |
| Studio vision (опц.) | `studio-vision` (Ollama) | — | Локальные подписи к изображениям (профиль `vision`) |
| Portainer / Nginx Proxy Manager | — | 9000 / 80,81,443 | Опционально, в `docker-compose.yml` закомментированы |

Все контейнеры объединены в пользовательскую сеть `cloud`.

## Структура репозитория

```
docker-compose.yml      # основной стек (Immich, Nextcloud, Collabora)
compose.studio.yml      # дополнительный стек Studio (hub + опционально Ollama)
.env-example            # пример окружения (скопируйте в .env и заполните секреты)
.env                    # локальные секреты, НЕ коммитится
manager.py              # Telegram-бот, бэкапы, health-check, мониторинг GPU
studio.sh               # установка/запуск Studio (создаёт hub/hub.env)
hub/                    # исходники Studio (Python + web)
hermes/                 # навык study-coach и установщик для Hermes
trajectory-demo/        # демо-пример для Studio
STUDIO.md               # документация Studio (Immich, Hermes, Telegram, Instagram)
STUDY.md                # документация viblearn (курсы, напоминания, Hermes)
```

## Быстрый старт

1. Установите Docker Engine, Docker Compose v2 и Python 3.10+.
2. Создайте рабочую папку (например `/media/debian/service_disk/home_service`)
   и положите в неё файлы репозитория.
3. Скопируйте `.env-example` в `.env` и заполните пути, порты и пароли:
   ```bash
   cp .env-example .env
   ```
4. Запустите основной стек:
   ```bash
   docker compose -f docker-compose.yml up -d
   ```
5. Запустите Studio (создаст `hub/hub.env` со случайным паролем и поднимет `studio`):
   ```bash
   sh studio.sh
   ```
   Studio будет доступна по адресу `http://<HUB_BIND>:8787`.

Доступ к сервисам: Immich — `http://<host>:5083`, Nextcloud — `http://<host>:8080`,
Collabora — `http://<host>:8090`, Studio — `http://<host>:8787`.

## Nextcloud

- Образ закреплён в `.env` (`NEXTCLOUD_IMAGE=nextcloud:35.0`).
  Nextcloud поддерживает обновление только **на один мажор за раз** (например, `34.0 → 35.0`).
  Для обновления поменяйте тег, пересоздайте контейнер
  (`docker compose -f docker-compose.yml up -d --no-deps nextcloud`) и дождитесь
  завершения `occ upgrade` в логах (`docker logs -f nextcloud`).
- При использовании NTFS-тома (ntfs-3g) смена владельца/прав (`chown`/`chmod`) не работает,
  поэтому в compose заданы `user: "1000:1000"`, `APACHE_RUN_USER=#1000`,
  `APACHE_RUN_GROUP=#1000`, а в `config.php` — `'check_data_directory_permissions' => false`.
  Файлы данных должны принадлежать uid/gid 1000.
- Для Nextcloud смонтирован весь каталог данных в `/var/www/html` (код + `config`, `data`,
  `custom_apps`). Полная выкладка кода лежит в `nextcloud/nextcloud-data`.

## Collabora

- Collabora (Nextcloud Office) работает по HTTP на порту 8090; внутри сети `cloud` доступен
  как `http://collabora:9980` (задано `extra_params=--o:ssl.enable=false`).
- В Nextcloud (`richdocuments`): `wopi_url = http://collabora:9980` (сервер-сервер),
  `public_wopi_url = https://collabora.<домен>` (для браузера; нужен HTTPS-форвард
  KeenDNS/прокси на `http://<host>:8090`), `disable_certificate_verification = yes`.

## Studio и viblearn

- Установка и настройка Studio — в [STUDIO.md](STUDIO.md). Секреты Studio хранятся в
  `hub/hub.env` (не коммитится), пароль генерируется `studio.sh`.
- Раздел обучения `viblearn` и интеграция с Hermes — в [STUDY.md](STUDY.md).
  На машине с Hermes выполните `sh hermes/install.sh`.
- Studio подключена к сети `cloud`, поэтому видит Immich по адресу
  `http://immich-server:2283` (в `hub/hub.env` по умолчанию
  `IMMICH_URL=http://immich-server:2283`).

## Управление (manager.py)

`manager.py` — Telegram-бот и автоматизация:
- статус/запуск/остановка сервисов, health-check, обновление контейнеров;
- ежедневные бэкапы (`BACKUP_<SERVICE>_SRC/DST`);
- пауза контейнеров при высокой нагрузке GPU (`GPU_LOAD_THRESHOLD`).

Переменные `TELEGRAM_TOKEN`, `TELEGRAM_CHAT_ID`, `GPU_LOAD_THRESHOLD`, `CHECK_INTERVAL`
задаются в `.env`.

Команды: `/help`, `/status [service]`, `/backup [service]`, `/stop [service]`,
`/startservice [service]`, `/health [service]`, `/update`, `/metrics`.

Пример systemd-юнита:

```ini
[Unit]
Description=Home Service manager
After=docker.service
Requires=docker.service

[Service]
WorkingDirectory=/media/debian/service_disk/home_service
ExecStart=/usr/bin/python3 manager.py
Restart=always
RestartSec=10

[Install]
WantedBy=multi-user.target
```

## Безопасность и данные

- `.env`, `hub/hub.env` содержат пароли и токены и в git не попадают (см. `.gitignore`).
- Каталоги данных `immich/`, `nextcloud/`, `nginx/`, резервные копии `_backup_*` не коммитятся.
- Immich — основной сервис: не используйте `docker compose down -v` (удалит тома с БД).
  Данные Immich: `immich/immich-data` (bind) и том `immich_db_data`.
