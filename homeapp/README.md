# homeapp API

Go-бинарь `homeapp` (модуль `github.com/Faton6/home-lab`, `cmd/homeapp` + `internal/homeapp`) в образе `homeapp/api:1`. Сборка из корня чекаута: `docker build -f homeapp/Dockerfile -t homeapp/api:1 .` (multi-stage: Go 1.26 → debian:bookworm-slim). Развёртывание и откат описаны в ../deploy/homeapp/README.md. Открытого порта на хосте нет.

Подкоманды: `api` — адаптер виджетов (порт 8080 внутри сети `homeapp`), `chat` — чат Hermes (7576), `orbit-ui` — панель Orbit (7577). Статика `web/chat.html`, `web/client.js`, `web/orbit.html`, `web/orbit.js` встроена через `go:embed` (`homeapp/embed.go`, пакет `homeappassets`). Тесты: `go test ./...` из корня репозитория (пакеты `internal/homeapp`, `cmd/homeapp`).

- GET /health проверяет процесс. GET /calendar/{token}.ics — приватная лента на восемь недель без текстов, файлов, ссылок и адресов каналов. Не логировать URL.
- Все /studio требуют отдельный Bearer от Homarr. Изменения требуют HOMEAPP_OWNER_WRITES=1 после сверки ACL. Универсального /studio/action нет. Запросы к hub не используют системный прокси.
- GET /studio/state?page=1 возвращает до 12 карточек, 20 заданий, расписания и признаки наличия настроек. Список закрытых ключей, аккаунты, имена файлов и исходные заметки заданий не выдаются.
- GET и POST /studio/ideas, POST /studio/ideas/{id}/archive обслуживают локальную базу. До 50 идей в выдаче. Повтор одной нормализованной заметки в рубрике возвращает её из архива. Создание идеи не вызывает модель.
- POST /studio/posts/{id}/save принимает rev, channel и text. Остальные версии и файлы берутся из hub. POST /studio/posts/{id}/action допускает reject, restore и cancel с rev и проверкой состояния. Валидация ответов 4xx без возврата тела. Отправки и подтверждения нет.
- POST /studio/generate принимает kind из paper, project, win, media и note. POST /studio/retry принимает только id неуспешной задачи. Эти вызовы создают задания в Контуре и могут использовать модели и уведомления. Не вызывать на рабочих данных для проверки.
- GET /studio/courses и GET /studio/courses/{cid}/lessons/{idx} читают каталог, попытки и содержание урока. Доступ к управлению курсами через этот ключ не предоставляется.
