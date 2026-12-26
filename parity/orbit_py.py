"""Обёртка Python-эталона orbit для дифференциальной сверки Go⇄Python.

Импортирует orbit/app.py и отдаёт FastAPI-приложение через uvicorn с
выключенным lifespan: фоновые циклы sync()/sync_trusted() не запускаются
(как hub_py.py для hub). init() (схема БД + seed config) вызывается явно —
то же, что делает lifespan при штатном старте.

Окружение (задаёт parity/orbit_test.go, одинаковое для Python и Go):
  ORBIT_DB      — путь к БД (временный файл);
  ORBIT_PUBLIC  — база ссылок (со слешем: оба сервера срезают "/");
  PORT          — порт uvicorn (подставляет StartPython, если не задан);
  HOST          — адрес прослушивания (по умолчанию 127.0.0.1).
ORBIT_CATALOG_URL не задаётся: сверка идёт в режиме без каталога.
"""
import os
import sys
from pathlib import Path

ORBIT_DIR = Path(__file__).resolve().parent.parent / "orbit"
sys.path.insert(0, str(ORBIT_DIR))

import app as orbit_app  # noqa: E402
import uvicorn  # noqa: E402


if __name__ == "__main__":
    orbit_app.init()
    host = os.environ.get("HOST", "127.0.0.1")
    port = int(os.environ.get("PORT", "8765"))
    uvicorn.run(orbit_app.app, host=host, port=port, access_log=False,
                proxy_headers=False, lifespan="off")
