"""Обёртка Python-эталона home-catalog (lab-bridge/catalog.py) для
дифференциальной сверки Go⇄Python (parity/catalog_test.go).

Импортирует catalog.py без изменений и воспроизводит его блок __main__:
проверка systemd-активации (LISTEN_PID == pid, LISTEN_FDS == 1), APPS =
catalog(), сокет на fd 3, serve_forever. Отличия только в подмене внешних
команд на шимы из временного каталога теста:
  CATALOG_CLI     — путь к шиму self-host (catalog.CLI);
  CATALOG_SS      — путь к шиму ss (в catalog.py жёстко /usr/bin/ss);
  CATALOG_DOCKER  — путь к шиму docker (в catalog.py жёстко /usr/bin/docker).
Пути абсолютные, поэтому PATH-шимы не перехватили бы вызовы — обёртка
подменяет argv[0] в catalog.invoke для этих двух путей.
"""
import os
import socket
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent.parent / "lab-bridge"))

import catalog as c  # noqa: E402

_cli = os.environ.get("CATALOG_CLI")
if _cli:
    c.CLI = _cli

_SHIMS = {
    "/usr/bin/ss": os.environ.get("CATALOG_SS"),
    "/usr/bin/docker": os.environ.get("CATALOG_DOCKER"),
}
_orig_invoke = c.invoke


def _invoke(*args, **kwargs):
    if args:
        replacement = _SHIMS.get(args[0])
        if replacement:
            args = (replacement,) + args[1:]
    return _orig_invoke(*args, **kwargs)


c.invoke = _invoke


if __name__ == "__main__":
    if int(os.environ.get("LISTEN_PID", "0")) != os.getpid() or os.environ.get("LISTEN_FDS") != "1":
        raise SystemExit("Start through home-catalog.socket")
    c.APPS = c.catalog()
    server = c.ThreadingHTTPServer(("localhost", 0), c.Request, bind_and_activate=False)
    server.socket.close()
    server.socket = socket.socket(fileno=3)
    server.serve_forever()
