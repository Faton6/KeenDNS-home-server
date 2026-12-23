# homeapp API

Из каталога homeapp собрать общую основу `docker build -f Dockerfile.base -t homeapp/py:1 .` и затем `docker build -t homeapp/api:1 .`. Развёртывание и откат описаны в ../deploy/homeapp/README.md. Открытого порта на хосте нет.

- GET /health проверяет процесс. GET /calendar/{token}.ics — приватная лента на восемь недель без текстов, файлов, ссылок и адресов каналов. Не логировать URL.
- Все /studio требуют отдельный Bearer от Homarr. Изменения требуют HOMEAPP_OWNER_WRITES=1 после сверки ACL. Универсального /studio/action нет. Запросы к hub не используют системный прокси.
- GET /studio/state?page=1 возвращает до 12 карточек, 20 заданий, расписания и признаки наличия настроек. Список закрытых ключей, аккаунты, имена файлов и исходные заметки заданий не выдаются.
- GET и POST /studio/ideas, POST /studio/ideas/{id}/archive обслуживают локальную базу. До 50 идей в выдаче. Повтор одной нормализованной заметки в рубрике возвращает её из архива. Создание идеи не вызывает модель.
- POST /studio/posts/{id}/save принимает rev, channel и text. Остальные версии и файлы берутся из hub. POST /studio/posts/{id}/action допускает reject, restore и cancel с rev и проверкой состояния. Валидация ответов 4xx без возврата тела. Отправки и подтверждения нет.
- POST /studio/generate принимает kind из paper, project, win, media и note. POST /studio/retry принимает только id неуспешной задачи. Эти вызовы создают задания в Контуре и могут использовать модели и уведомления. Не вызывать на рабочих данных для проверки.
- GET /studio/courses и GET /studio/courses/{cid}/lessons/{idx} читают каталог, попытки и содержание урока. Доступ к управлению курсами через этот ключ не предоставляется.

В изолированное окружение установить requirements.txt, pytest и requests. Из homeapp запустить `python -m pytest -q`. Для test_hub_copy нужен соседний KeenDNS-home-server/hub. Тест использует WSGITransport, временную SQLite, тестовые данные и запрет сетевых вызовов. Пропущенный тест не засчитывать. Проверки установщика выполняются отдельно.
