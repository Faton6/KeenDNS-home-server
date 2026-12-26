"""Запуск Python-эталона homeapp (api/chat/orbit-ui) под uvicorn для
дифференциальной сверки Go⇄Python (parity/homeapp_test.go).

Окружение:
  HOMEAPP_APP=main|chat|orbit_ui  — какое приложение поднять (по умолчанию main);
  PORT, HOST (127.0.0.1)          — адрес uvicorn (порт подставляет StartPython);
  PARITY_BOARD                    — адрес фейковой доски Homarr для chat/orbit-ui:
                                    заменяет константу BOARD модуля (в эталоне
                                    адрес 192.168.1.100:7575 зашит, а harness
                                    ходит на loopback). В ответных заголовках
                                    (CSP frame-ancestors) адрес возвращается к
                                    каноническому BOARD — Go сверяется с эталоном;
  остальные переменные (STUDIO_INTERNAL_URL, LAB_URL, ORBIT_URL, токены,
  IDEA_DATABASE, CHAT_DB, CHAT_OWNER, CHAT_KEY, CHAT_PROFILES, ORBIT_OWNER,
  HOMEAPP_OWNER_WRITES, HOMEAPP_CALENDAR_TOKEN, ...) — как в эталоне.

Дополнительно для chat/orbit-ui TrustedHostMiddleware разрешает 127.0.0.1 и
localhost (запросы harness идут на loopback). Симметрично Go-обёртка в
homeapp_test.go переписывает Host 127.0.0.1:* → 192.168.1.100. Отказ по
чужому Host сверяется отдельным подтестом без обёрток.
"""
import os
import sys
from pathlib import Path

HOMEAPP_DIR = Path(__file__).resolve().parent.parent / "homeapp"
sys.path.insert(0, str(HOMEAPP_DIR))

CANON_BOARD = "http://192.168.1.100:7575"


def _relax_trusted_host(application):
    from starlette.middleware.trustedhost import TrustedHostMiddleware

    for mw in application.user_middleware:
        if mw.cls is TrustedHostMiddleware:
            hosts = list(mw.kwargs.get("allowed_hosts") or [])
            for extra in ("127.0.0.1", "localhost"):
                if extra not in hosts:
                    hosts.append(extra)
            mw.kwargs["allowed_hosts"] = hosts


def _restore_board_in_headers(application, fake, canonical):
    if fake == canonical:
        return
    for mw in application.user_middleware:
        dispatch = mw.kwargs.get("dispatch")
        if dispatch is None:
            continue

        async def wrapped(request, call_next, _orig=dispatch):
            response = await _orig(request, call_next)
            for key in list(response.headers.keys()):
                value = response.headers[key]
                if fake in value:
                    response.headers[key] = value.replace(fake, canonical)
            return response

        mw.kwargs["dispatch"] = wrapped


def load_application():
    name = os.environ.get("HOMEAPP_APP", "main")
    if name == "main":
        import app.main as mod

        return mod.app
    if name == "chat":
        import app.chat as mod
    elif name == "orbit_ui":
        import app.orbit_ui as mod
    else:
        raise SystemExit("unknown HOMEAPP_APP=" + name)
    board = os.environ.get("PARITY_BOARD", "")
    if board:
        fake = board.rstrip("/")
        mod.BOARD = fake
        _relax_trusted_host(mod.app)
        _restore_board_in_headers(mod.app, fake, CANON_BOARD)
    return mod.app


def main():
    import uvicorn

    host = os.environ.get("HOST", "127.0.0.1")
    port = int(os.environ.get("PORT", "8080"))
    uvicorn.run(load_application(), host=host, port=port, log_level="warning", access_log=False)


if __name__ == "__main__":
    main()
