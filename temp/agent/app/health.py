"""Health-check HTTP-сервер agent-контейнера.
СОХРАНИ КАК agent/app/health.py"""
import json
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

import httpx

from app.config import config

_status = {"ready": False}


def mark_ready():
    _status["ready"] = True


class _Handler(BaseHTTPRequestHandler):
    def log_message(self, fmt, *args):
        pass

    def do_GET(self):
        if self.path != "/health":
            self.send_response(404)
            self.end_headers()
            return
        llm_ok = self._check_llm()
        body = {"status": "ok" if _status["ready"] else "starting", "llm_reachable": llm_ok}
        code = 200 if _status["ready"] else 503
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(json.dumps(body).encode("utf-8"))

    def _check_llm(self) -> bool:
        try:
            with httpx.Client(timeout=2.0) as client:
                resp = client.get(f"{config.LLM_BASE_URL.rstrip('/')}/models")
                return resp.status_code == 200
        except Exception:
            return False


def start_health_server(port: int = 8000):
    server = ThreadingHTTPServer(("0.0.0.0", port), _Handler)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    return server
