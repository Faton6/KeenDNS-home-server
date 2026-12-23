#!/usr/bin/env python3
"""Narrow host-operations bridge for the Home app (systemd unit lab-bridge).

Only whitelisted units and fixed actions; stdlib only. Read token for GET,
control token for POST. Tokens live in /etc/lab-bridge.env (0600).
"""

import hmac
import json
import os
import re
import secrets
import shutil
import subprocess
import threading
import time
from datetime import datetime, timezone
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, urlparse

HOST = os.getenv("LAB_HOST", "172.30.0.1")
PORT = int(os.getenv("LAB_PORT", "8790"))
TOKEN_READ = os.getenv("LAB_TOKEN_READ", "")
TOKEN_CONTROL = os.getenv("LAB_TOKEN_CONTROL", "")
STATE_DIR = os.getenv("LAB_STATE_DIR", "/var/lib/lab-bridge")
AUDIT = os.path.join(STATE_DIR, "audit.log")

HERMES_UNIT = "hermes-gateway.service"
GATEWAY_STATE = "/home/debian/.hermes/gateway_state.json"
SERVICES = [
    "hermes-gateway.service",
    "homeapp.service",
    "home-service.service",
    "weekbackup-web.service",
    "weekbackup-local.timer",
    "weekbackup-cloud.timer",
    "tg-shell.service",
    "xray.service",
    "xray-lan-guard.service",
]
DISK_PATHS = ["/", "/media/debian/service_disk", "/mnt/backup-hdd"]

jobs = {}
jobs_lock = threading.Lock()
SECRET = re.compile(
    r"(?i)(bearer\s+)[A-Za-z0-9._\-]+"
    r"|(sk-[A-Za-z0-9_\-]{8,})"
    r"|((?:api_?key|token|secret|password|authorization)[A-Za-z_]*\s*[=:]\s*)\S+"
)


def sanitize(text):
    return SECRET.sub(lambda m: (m.group(1) or m.group(3) or "") + "***", text)


def run(args, timeout=10):
    try:
        proc = subprocess.run(args, capture_output=True, text=True, timeout=timeout)
        return proc.returncode, proc.stdout, proc.stderr
    except (OSError, subprocess.TimeoutExpired) as error:
        return 1, "", type(error).__name__


def show(unit):
    code, out, _ = run(["systemctl", "show", "-p",
                        "ActiveState,SubState,MainPID,NRestarts,UnitFileState,ActiveEnterTimestamp", unit])
    data = {}
    for line in out.splitlines():
        if "=" in line:
            key, value = line.split("=", 1)
            data[key] = value
    return {
        "active": data.get("ActiveState", "unknown"),
        "sub": data.get("SubState", "unknown"),
        "pid": int(data.get("MainPID") or 0),
        "restarts": int(data.get("NRestarts") or 0),
        "enabled": data.get("UnitFileState", "unknown"),
    }


def uptime_of(pid):
    if not pid:
        return "—"
    code, out, _ = run(["ps", "-o", "etimes=", "-p", str(pid)])
    try:
        seconds = int(out.strip())
    except ValueError:
        return "—"
    return f"{seconds // 3600}ч {seconds % 3600 // 60}м"


def gateway_state():
    code, out, _ = run(["sudo", "-n", "-u", "debian", "/usr/bin/cat", GATEWAY_STATE], timeout=5)
    if code != 0:
        return {}
    try:
        return json.loads(out)
    except ValueError:
        return {}


def audit(entry):
    try:
        os.makedirs(STATE_DIR, exist_ok=True)
        entry["time"] = datetime.now(timezone.utc).isoformat(timespec="seconds")
        with open(AUDIT, "a", encoding="utf-8") as fh:
            fh.write(json.dumps(entry, ensure_ascii=False) + "\n")
    except OSError:
        pass


def hermes_status():
    unit = show(HERMES_UNIT)
    state = gateway_state()
    profiles = state.get("served_profiles") or []
    if not isinstance(profiles, list):
        profiles = []
    return {
        "unit": {**unit, "uptime": uptime_of(unit["pid"])},
        "version": str(state.get("code_version") or "—")[:40],
        "profiles": profiles,
        "agents": int(state.get("active_agents") or 0),
        "gateway": str(state.get("gateway_state") or "—"),
        "updated": str(state.get("updated_at") or "—")[:32],
    }


def hermes_logs(tail):
    tail = max(1, min(100, int(tail or 100)))
    code, out, err = run(["journalctl", "-u", HERMES_UNIT, "-n", str(tail), "-o", "cat", "--no-pager"], timeout=10)
    if code != 0:
        return {"lines": [], "error": "journal unavailable"}
    lines = [sanitize(line)[:500] for line in out.splitlines()][-tail:]
    return {"lines": lines, "tail": tail}


def start_action(action):
    job_id = secrets.token_hex(6)
    job = {"id": job_id, "action": action, "state": "running", "started": time.time(), "exit": None}
    with jobs_lock:
        jobs[job_id] = job

    def work():
        code, out, err = run(["sudo", "-n", "/usr/bin/systemctl", action, HERMES_UNIT], timeout=120)
        with jobs_lock:
            job.update(state="done" if code == 0 else "failed", exit=code, finished=time.time())
        audit({"action": f"hermes/{action}", "job": job_id, "exit": code, "result": "ok" if code == 0 else "failed"})
        if code != 0:
            job["error"] = sanitize((err or out).strip())[:200] or "systemctl failed"

    threading.Thread(target=work, daemon=True).start()
    return job


def services_status():
    return {"services": [{**show(unit), "name": unit} for unit in SERVICES]}


def disk_status():
    result = []
    for path in DISK_PATHS:
        try:
            usage = shutil.disk_usage(path)
            result.append({
                "path": path,
                "total": usage.total,
                "free": usage.free,
                "used_percent": round(100 * usage.used / usage.total) if usage.total else 0,
                "ok": True,
            })
        except OSError:
            result.append({"path": path, "ok": False})
    return {"disks": result}


class Handler(BaseHTTPRequestHandler):
    server_version = "lab-bridge/1"

    def log_message(self, *args):
        pass

    def reply(self, code, payload):
        body = json.dumps(payload, ensure_ascii=False).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("Content-Length", str(len(body)))
        self.send_header("Cache-Control", "no-store")
        self.end_headers()
        self.wfile.write(body)

    def authorized(self, token):
        if len(token) < 32:
            return False
        expected = TOKEN_CONTROL if self.command == "POST" else TOKEN_READ
        return bool(expected) and hmac.compare_digest(token.encode(), expected.encode())

    def check(self):
        header = self.headers.get("Authorization", "")
        token = header[7:] if header.startswith("Bearer ") else ""
        if not self.authorized(token):
            self.reply(401, {"error": "unauthorized"})
            return False
        return True

    def do_GET(self):
        if not self.check():
            return
        url = urlparse(self.path)
        query = parse_qs(url.query)
        path = url.path
        if path == "/health":
            return self.reply(200, {"ok": True})
        if path == "/disk":
            return self.reply(200, disk_status())
        if path == "/services/status":
            return self.reply(200, services_status())
        if path == "/hermes/status":
            return self.reply(200, hermes_status())
        if path == "/hermes/profiles":
            return self.reply(200, {"profiles": hermes_status()["profiles"]})
        if path == "/hermes/logs":
            return self.reply(200, hermes_logs(query.get("tail", ["100"])[0]))
        if path.startswith("/jobs/"):
            with jobs_lock:
                job = jobs.get(path[len("/jobs/"):])
            if not job:
                return self.reply(404, {"error": "unknown job"})
            return self.reply(200, job)
        self.reply(404, {"error": "not found"})

    def do_POST(self):
        if not self.check():
            return
        path = urlparse(self.path).path
        parts = path.strip("/").split("/")
        if len(parts) == 2 and parts[0] == "hermes" and parts[1] in ("start", "stop", "restart"):
            job = start_action(parts[1])
            return self.reply(202, {"job_id": job["id"], "state": job["state"], "action": job["action"]})
        self.reply(404, {"error": "not found"})


def main():
    if not TOKEN_READ or not TOKEN_CONTROL or TOKEN_READ == TOKEN_CONTROL:
        raise SystemExit("lab-bridge: tokens not configured")
    os.makedirs(STATE_DIR, exist_ok=True)
    server = ThreadingHTTPServer((HOST, PORT), Handler)
    server.serve_forever()


if __name__ == "__main__":
    main()
