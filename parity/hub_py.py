"""WSGI-обёртка Python-эталона hub для дифференциальной сверки Go⇄Python.

Импортирует hub/server.py и отдаёт его WSGI app через waitress БЕЗ запуска
фоновых потоков: не вызываются jobs.start()/study.start() и поток probe.
Вместо jobs.start() выполняется только jobs.init() (схема БД, нормализация
прерванных записей и seed первого поста — как первая строка start()), плюс
connections.load() — как в hub/server.py::__main__.

Окружение (задаёт parity/hub_test.go, одинаковое для Python и Go):
  DATA          — каталог данных (hub.sqlite, media/, connections.json);
  HUB_PASSWORD  — пароль ≥16 символов;
  PORT          — порт waitress (подставляет StartPython, если не задан);
  HOST          — адрес прослушивания (по умолчанию 127.0.0.1);
  TZ, LIVE, PUBLIC_URL, TG_* — как у Go-сервера.
"""
import os
import sys
from pathlib import Path

HUB_DIR = Path(__file__).resolve().parent.parent / "hub"
sys.path.insert(0, str(HUB_DIR))

import connections  # noqa: E402
import jobs  # noqa: E402
import server  # noqa: E402


def init():
    """Аналог __main__ без start(): connections.load() + jobs.init()."""
    connections.load()
    jobs.init()


if __name__ == "__main__":
    init()
    host = os.environ.get("HOST", "127.0.0.1")
    port = int(os.environ.get("PORT", "8787"))
    try:
        from waitress import serve
    except ImportError:
        from wsgiref.simple_server import make_server

        make_server(host, port, server.app).serve_forever()
    else:
        serve(server.app, host=host, port=port, threads=8, max_request_body_size=950000)
