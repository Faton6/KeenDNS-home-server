# homeapp api — общий backend-образ для адаптеров Homarr

- `Dockerfile.base` → `homeapp/py:1` (python:3.13-slim + fastapi/uvicorn/httpx). Собирается один раз:
  `docker build -f Dockerfile.base -t homeapp/py:1 .`
- `Dockerfile` → `homeapp/api:1` (`FROM homeapp/py:1` + `COPY app`), пересборка — секунды.
- Тот же образ используется всеми Python-контейнерами (api, воркеры) с разными `command`.
- Эндпоинты: `GET /health`, `GET /studio/state`, `POST /studio/action` (прокси к hub через `STUDIO_SERVICE_TOKEN`).
- Конфигурация: `STUDIO_INTERNAL_URL`, `STUDIO_SERVICE_TOKEN` в `/etc/homeapp/api.env` (0600).
- Тесты: `python -m pytest` (в окружении разработки нужны `pytest` и `fastapi`).
