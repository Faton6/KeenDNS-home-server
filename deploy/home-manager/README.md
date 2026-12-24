# Home Manager — Telegram-бот `manager.py` (systemd, `/opt/home-manager`)

Бот домашнего сервера: `/status`, `/health`, `/metrics`, `/backup`, `/update`,
`/stop`, `/startservice`, `/help`. Работает на Linux-сервере через `docker compose`
(на Windows остаётся robocopy-бэкап). Доступ — **только владелец** (`TELEGRAM_CHAT_ID`),
команды из чужих чатов игнорируются.

## Файлы на сервере

- `/opt/home-manager/manager.py` — код (+ `manager.log` рядом);
- `/opt/home-manager/venv/` — python-venv (python-telegram-bot, schedule, psutil, python-dotenv, requests);
- `/etc/home-manager.env` (0600 root) — токен, chat id владельца, compose-проекты, флаги;
- `/etc/systemd/system/home-manager.service` — unit (root, `Restart=always`).

## Настройка

1. `cp deploy/home-manager/home-manager.env.example /etc/home-manager.env` и заполнить
   `TELEGRAM_TOKEN`, `TELEGRAM_CHAT_ID`, `MANAGER_PROJECTS`.
2. `MANAGER_PROJECTS` — compose-проекты: группы файлов через `;`, файлы одного проекта через `:`.
   Пример для сервера:
   `/media/debian/service_disk/home_service/docker-compose.yml:/media/debian/service_disk/home_service/compose.studio.yml;/media/debian/service_disk/homeapp/docker-compose.yml`
3. `python3 -m venv /opt/home-manager/venv && /opt/home-manager/venv/bin/pip install python-telegram-bot schedule psutil python-dotenv requests`
4. `install -m644 home-manager.service /etc/systemd/system/ && systemctl daemon-reload && systemctl enable --now home-manager`.
5. Проверка: `journalctl -u home-manager -n 20` — «DockerManager запущен» и запуск polling.

## Флаги (по умолчанию всё выключено)

- `MANAGER_STARTUP_UP=1` — при старте делать `docker compose up -d --no-recreate` (по умолчанию нет);
- `MANAGER_SCHEDULED_BACKUP=1` — авто-бэкап в 03:00 (`BACKUP_<SVC>_SRC/DST`, rsync);
- `MANAGER_SCHEDULED_UPDATES=1` — авто-обновление в 04:00 (`pull` + `up -d` по всем проектам);
- `HEALTH_<SVC>_URL` — URL для `/health`;
- GPU-пауза контейнеров работает только при наличии `nvidia-smi`.

## Безопасность

- `/update` делает `pull` + `up -d` **без** `--remove-orphans` (не удаляет контейнеры
  соседних оверлеев); `/stop` без аргумента останавливает все проекты — только владелец.
- Токен — только в `/etc/home-manager.env` (0600), не в git.
- Тесты: `tests/test_manager.py` (owner-only, разбор MANAGER_PROJECTS, отсутствие remove-orphans).

## Прокси до Telegram (обязательно на этом сервере)

Сервер не ходит в api.telegram.org напрямую — в `/etc/home-manager.env` задан
`TELEGRAM_PROXY=socks5://127.0.0.1:1080` (тот же локальный socks, что у tg-shell-bot).
В venv нужны extras: `python-telegram-bot[socks]` и `requests[socks]` (socksio + PySocks).
В коде прокси ставится и на `Bot.request`, и на polling: `builder.proxy(...).get_updates_proxy(...)`
(иначе getUpdates идёт напрямую и падает по TimedOut). `send_telegram` тоже идёт через прокси.
