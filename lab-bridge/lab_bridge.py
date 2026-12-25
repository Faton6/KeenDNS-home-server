#!/usr/bin/env python3
"""Narrow host-operations bridge for the Home app (systemd unit lab-bridge).

Only whitelisted units, fixed actions and fixed adapters; stdlib only. Read
token for GET, control token for POST. Tokens live in /etc/lab-bridge.env (0600).
"""

import hmac
import json
import os
import re
import secrets
import shutil
import socket
import struct
import subprocess
import threading
import traceback
import time
import urllib.error
import urllib.parse
import urllib.request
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
OMNI_UNIT = "omniroute.service"
GATEWAY_STATE = "/home/debian/.hermes/gateway_state.json"
OMNI_ENV = "/home/debian/.omniroute/.env"
OMNI = os.getenv("OMNI_URL", "http://127.0.0.1:20128").rstrip("/")

LOCAL_AI_HOST = os.getenv("LOCAL_AI_HOST", "192.168.1.64")
LOCAL_AI_MAC = os.getenv("LOCAL_AI_MAC", "").strip()
LOCAL_AI_TIMEOUT = int(os.getenv("LOCAL_AI_WOL_TIMEOUT", "180") or 180)
LOCAL_AI_SSH_KEY = os.getenv("LOCAL_AI_SSH_KEY", "/etc/lab-bridge/local-ai/id_ed25519")
LOCAL_AI_SSH_USER = os.getenv("LOCAL_AI_SSH_USER", "").strip()
LOCAL_AI_KNOWN_HOSTS = os.getenv("LOCAL_AI_KNOWN_HOSTS", "/etc/lab-bridge/local-ai/known_hosts")
LOCAL_AI_MODEL_URL = os.getenv("LOCAL_AI_MODEL_URL", "http://192.168.1.64:1234/v1/models").strip()
LOCAL_AI_ALIAS = os.getenv("LOCAL_AI_MODEL_ALIAS", "").strip()

SERVICES = [
    "hermes-gateway.service",
    "omniroute.service",
    "homeapp.service",
    "home-service.service",
    "weekbackup-web.service",
    "weekbackup-local.service",
    "weekbackup-cloud.service",
    "weekbackup-local.timer",
    "weekbackup-cloud.timer",
    "tg-shell.service",
    "xray.service",
    "xray-lan-guard.service",
]
DISK_PATHS = ["/", "/media/debian/service_disk", "/mnt/backup-hdd"]
WB_LOCAL = "weekbackup-local.service"
WB_CLOUD = "weekbackup-cloud.service"
WB_VERIFY = "weekbackup-verify.service"
WB_LAST = "/mnt/backup-hdd/service-backups/last-success.txt"
WB_ENV = "/etc/weekbackup/.env"

jobs = {}
jobs_lock = threading.Lock()
session_lock = threading.Lock()
omni_session = {"cookie": None, "expires": 0.0, "blocked_until": 0.0}
new_key = {"value": None, "expires": 0.0}
new_key_lock = threading.Lock()
local_ai = {"polling_until": 0.0, "until": 0.0, "started": 0.0}
local_ai_lock = threading.Lock()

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
                        "ActiveState,SubState,MainPID,NRestarts,UnitFileState,ActiveEnterTimestamp,Result,ExecMainStatus",
                        unit])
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
        "result": data.get("Result", ""),
        "exit": int(data.get("ExecMainStatus") or 0),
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


def debian_file(path):
    code, out, _ = run(["sudo", "-n", "-u", "debian", "/usr/bin/cat", path], timeout=5)
    if code != 0:
        return None
    return out


def gateway_state():
    out = debian_file(GATEWAY_STATE)
    if not out:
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


# ---------------------------------------------------------------- hermes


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


def start_action(unit, action):
    job_id = secrets.token_hex(6)
    job = {"id": job_id, "action": f"{unit}/{action}", "state": "running", "started": time.time(), "exit": None}
    with jobs_lock:
        jobs[job_id] = job

    def work():
        code, out, err = run(["sudo", "-n", "/usr/bin/systemctl", action, unit], timeout=120)
        with jobs_lock:
            job.update(state="done" if code == 0 else "failed", exit=code, finished=time.time())
        audit({"action": f"{unit}/{action}", "job": job_id, "exit": code, "result": "ok" if code == 0 else "failed"})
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


# ---------------------------------------------------------------- omniroute


def omni_password():
    out = debian_file(OMNI_ENV)
    if not out:
        return ""
    for line in out.splitlines():
        if line.startswith("INITIAL_PASSWORD="):
            return line.split("=", 1)[1].strip().strip('"').strip("'")
    return ""


def omni_login():
    password = omni_password()
    if not password:
        raise RuntimeError("omniroute password unavailable")
    body = json.dumps({"password": password}).encode()
    req = urllib.request.Request(OMNI + "/api/auth/login", data=body,
                                 headers={"Content-Type": "application/json"}, method="POST")
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    try:
        response = opener.open(req, timeout=15)
    except urllib.error.HTTPError as error:
        if error.code == 429:
            try:
                wait = int(float(error.headers.get("Retry-After") or 60))
            except (TypeError, ValueError):
                wait = 60
            wait = max(1, wait)
            omni_session["blocked_until"] = time.time() + wait
            raise RuntimeError(f"вход в OmniRoute заблокирован после неудачных попыток, повтор через {wait} с") from None
        if error.code == 401:
            # не копим неудачные попытки: пауза перед следующим логином
            omni_session["blocked_until"] = time.time() + 180
            raise RuntimeError("OmniRoute отклонил пароль входа (проверьте INITIAL_PASSWORD)") from None
        raise RuntimeError(f"OmniRoute login HTTP {error.code}") from None
    except (urllib.error.URLError, OSError):
        raise RuntimeError("OmniRoute недоступен") from None
    cookies = response.headers.get_all("Set-Cookie") or []
    header = "; ".join(c.split(";")[0] for c in cookies)
    if "auth_token=" not in header:
        raise RuntimeError("omniroute login failed")
    omni_session["blocked_until"] = 0.0
    return header


def omni_call(method, path, payload=None, timeout=20):
    """Authenticated management call to OmniRoute; refreshes the session on 401."""
    with session_lock:
        opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
        for attempt in (1, 2):
            if omni_session["cookie"] is None or omni_session["expires"] < time.time():
                if omni_session.get("blocked_until", 0.0) > time.time():
                    wait = int(omni_session["blocked_until"] - time.time()) + 1
                    return 429, {"error": f"вход в OmniRoute временно заблокирован, повтор через {wait} с", "retry_after": wait}
                try:
                    omni_session["cookie"] = omni_login()
                except RuntimeError as error:
                    return 503, {"error": str(error)}
                omni_session["expires"] = time.time() + 1800
            headers = {"Cookie": omni_session["cookie"]}
            data = None
            if payload is not None:
                data = json.dumps(payload).encode()
                headers["Content-Type"] = "application/json"
            req = urllib.request.Request(OMNI + path, data=data, headers=headers, method=method)
            try:
                response = opener.open(req, timeout=timeout)
                raw = response.read().decode()
                return response.status, (json.loads(raw) if raw else None)
            except urllib.error.HTTPError as error:
                if error.code == 401 and attempt == 1:
                    omni_session["cookie"] = None
                    continue
                raw = error.read().decode()
                return error.code, {"error": sanitize(raw)[:300]}
            except (urllib.error.URLError, OSError, ValueError):
                return 0, {"error": "omniroute unreachable"}


def omni_status():
    unit = show(OMNI_UNIT)
    result = {"unit": {**unit, "uptime": uptime_of(unit["pid"])}, "reachable": False}
    code, health = omni_call("GET", "/api/monitoring/health")
    if code != 200 or not isinstance(health, dict):
        if isinstance(health, dict) and health.get("error"):
            result["error"] = str(health["error"])[:160]
        return result
    result["reachable"] = True
    system = health.get("system") or {}
    result["version"] = str(system.get("version") or "—")
    result["health"] = str(health.get("status") or "unknown")
    result["uptime"] = round(float(system.get("uptime") or 0))
    code, usage = omni_call("GET", "/api/usage/analytics?range=24h")
    summary = (usage or {}).get("summary") if isinstance(usage, dict) else {}
    if isinstance(summary, dict):
        result["usage"] = {
            "requests": int(summary.get("totalRequests") or 0),
            "tokens": int(summary.get("totalTokens") or 0),
            "cost": float(summary.get("totalCost") or 0),
            "ok_pct": float(summary.get("successRatePct") or 0),
            "fallbacks": int(summary.get("fallbackCount") or 0),
        }
    code, providers = omni_call("GET", "/api/providers")
    items = (providers or {}).get("connections") if isinstance(providers, dict) else []
    result["providers"] = [
        {
            "id": p.get("id"),
            "name": str(p.get("name"))[:40],
            "provider": p.get("provider"),
            "active": bool(p.get("isActive")),
            "test": p.get("testStatus"),
            "baseUrl": str((p.get("providerSpecificData") or {}).get("baseUrl") or "")[:80],
        }
        for p in (items or [])[:20]
    ]
    code, combos = omni_call("GET", "/api/combos")
    items = (combos or {}).get("combos") if isinstance(combos, dict) else []
    result["combos"] = [
        {
            "id": c.get("id"),
            "name": str(c.get("name"))[:40],
            "strategy": str(c.get("strategy") or c.get("routingStrategy") or "")[:30],
            "models": len(c.get("models") or []),
            "active": bool(c.get("isActive", True)),
        }
        for c in (items or [])[:20]
    ]
    code, keys = omni_call("GET", "/api/keys")
    items = (keys or {}).get("keys") if isinstance(keys, dict) else []
    result["keys"] = [
        {
            "id": k.get("id"),
            "name": str(k.get("name"))[:40],
            "models": len(k.get("allowedModels") or []),
            "noLog": bool(k.get("noLog")),
            "created": str(k.get("createdAt") or "")[:10],
        }
        for k in (items or [])[:50]
    ]
    return result


def omni_errors(limit=20):
    limit = max(1, min(50, int(limit or 20)))
    code, logs = omni_call("GET", "/api/logs/console?limit=100")
    if code != 200 or not isinstance(logs, list):
        return {"entries": [], "error": "logs unavailable"}
    entries = [
        {
            "time": str(e.get("timestamp") or "")[:19].replace("T", " "),
            "level": str(e.get("level") or "")[:8],
            "component": str(e.get("component") or "")[:24],
            "message": sanitize(str(e.get("message") or ""))[:200],
        }
        for e in logs
        if str(e.get("level") or "").lower() in ("error", "warn", "warning")
    ]
    return {"entries": entries[:limit]}


# ---------------------------------------------------------------- local AI / WoL

LABELS = {
    "offline": "Нет связи",
    "answer": "Получен ответ",
    "starting": "Запускается",
    "ssh": "Basalt доступен",
    "model": "Модель готова",
    "error": "Ошибка",
}


def tcp_open(port, timeout=1.5):
    try:
        with socket.create_connection((LOCAL_AI_HOST, port), timeout=timeout):
            return True
    except OSError:
        return False


def ssh_configured():
    return bool(LOCAL_AI_SSH_USER and os.path.isfile(LOCAL_AI_SSH_KEY) and os.path.isfile(LOCAL_AI_KNOWN_HOSTS))


def ssh_ready():
    if not ssh_configured():
        return None
    code, out, err = run([
        "ssh", "-i", LOCAL_AI_SSH_KEY, "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes",
        "-o", "UserKnownHostsFile=" + LOCAL_AI_KNOWN_HOSTS, "-o", "ConnectTimeout=4",
        "-o", "ProxyCommand=none", f"{LOCAL_AI_SSH_USER}@{LOCAL_AI_HOST}", "hostname",
    ], timeout=8)
    return code == 0, sanitize((out or err).strip())[:120]


def model_ready():
    if not LOCAL_AI_MODEL_URL:
        return None
    try:
        opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
        response = opener.open(LOCAL_AI_MODEL_URL, timeout=4)
        raw = response.read().decode()
    except (urllib.error.URLError, OSError):
        return False
    try:
        body = json.loads(raw)
    except ValueError:
        return True  # plain 2xx health/status response
    if isinstance(body, dict) and isinstance(body.get("data"), list):
        names = [str(m.get("id") or "") for m in body["data"] if isinstance(m, dict)]
        if LOCAL_AI_ALIAS:
            return LOCAL_AI_ALIAS in names
        return bool(names)
    return True


def local_ai_status():
    now = time.time()
    with local_ai_lock:
        polling_until = local_ai["polling_until"]
    result = {
        "host": LOCAL_AI_HOST,
        "wol": {"configured": bool(re.fullmatch(r"([0-9A-Fa-f]{2}:){5}[0-9A-Fa-f]{2}", LOCAL_AI_MAC)),
                "polling": polling_until > now,
                "until": int(polling_until) if polling_until > now else 0},
        "ssh": "not_configured" if not ssh_configured() else "configured",
        "model": {"url": LOCAL_AI_MODEL_URL, "alias": LOCAL_AI_ALIAS, "ready": False},
    }
    ping = run(["ping", "-c", "1", "-W", "2", LOCAL_AI_HOST], timeout=5)[0] == 0
    answered = ping or tcp_open(22) or tcp_open(8080)
    if polling_until > now:
        # While a wake window is open, report real progress instead of a blind timer.
        if not answered:
            result.update(state="starting", label=LABELS["starting"], detail=f"ожидание до {int(polling_until - now)} с")
            return result
    if not answered:
        result.update(state="offline", label=LABELS["offline"], detail="ping и порты не отвечают")
        return result
    ssh = ssh_ready()
    if ssh is None:
        result.update(state="answer", label=LABELS["answer"], detail="SSH не настроен")
        return result
    ok, note = ssh
    result["ssh"] = "ok" if ok else "error"
    if not ok:
        result.update(state="answer", label=LABELS["answer"], detail="SSH: " + note[:80])
        return result
    model = model_ready()
    if model is None:
        result.update(state="ssh", label=LABELS["ssh"], detail="SSH отвечает, модель не настроена")
        return result
    if model is True:
        result["model"]["ready"] = True
        result.update(state="model", label=LABELS["model"], detail="SSH и модель отвечают")
        return result
    result.update(state="ssh", label=LABELS["ssh"], detail="SSH отвечает, модель не загружена")
    return result


def wol_packet(mac):
    clean = mac.replace(":", "")
    data = bytes.fromhex("ff" * 6 + clean * 16)
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as sock:
        sock.setsockopt(socket.SOL_SOCKET, socket.SO_BROADCAST, 1)
        sock.sendto(data, ("255.255.255.255", 9))


def wol_start():
    now = time.time()
    with local_ai_lock:
        if local_ai["polling_until"] > now:
            return 409, {"error": "wake already running", "until": int(local_ai["polling_until"])}
        local_ai["polling_until"] = now + LOCAL_AI_TIMEOUT
        local_ai["until"] = now + LOCAL_AI_TIMEOUT
    try:
        wol_packet(LOCAL_AI_MAC)
    except OSError as error:
        with local_ai_lock:
            local_ai["polling_until"] = 0
        return 500, {"error": "wol send failed: " + type(error).__name__}
    audit({"action": "wol/local-ai", "result": "sent"})
    return 202, {"state": "starting", "until": int(now + LOCAL_AI_TIMEOUT), "timeout": LOCAL_AI_TIMEOUT}


# ---------------------------------------------------------------- weekbackup


def root_file(path):
    code, out, _ = run(["sudo", "-n", "/usr/bin/cat", path], timeout=6)
    if code != 0:
        return None
    return out


def journal_tail(unit, lines=3):
    code, out, _ = run(["journalctl", "-u", unit, "-n", str(lines), "-o", "cat", "--no-pager"], timeout=8)
    rows = [sanitize(line)[:300] for line in out.splitlines() if line.strip()]
    return rows[-lines:]


def timer_next(unit):
    code, out, _ = run(["systemctl", "show", "-p", "NextElapseUSecRealtime", "--value", unit], timeout=6)
    return out.strip() or "—"


def weekbackup_state():
    units = {
        "local": show(WB_LOCAL),
        "cloud": show(WB_CLOUD),
        "verify": show(WB_VERIFY),
        "timer_local": show("weekbackup-local.timer"),
        "timer_cloud": show("weekbackup-cloud.timer"),
    }
    text = root_file(WB_LAST)
    last, age = "—", None
    if text and text.strip():
        last = text.strip().splitlines()[0][:40]
        try:
            stamp = datetime.fromisoformat(last)
            if stamp.tzinfo is None:
                stamp = stamp.replace(tzinfo=timezone.utc)
            age = round((datetime.now(timezone.utc) - stamp).total_seconds() / 3600, 1)
        except ValueError:
            age = None
    env_text = root_file(WB_ENV) or ""
    env = {}
    for line in env_text.splitlines():
        if "=" in line and not line.startswith("#"):
            key, value = line.split("=", 1)
            env[key.strip()] = value.strip().strip("'").strip('"')
    provider = env.get("CLOUD_PROVIDER", "")
    configured = bool(
        env.get("ARCHIVE_PASSWORD")
        and (
            (provider == "yandex" and env.get("YANDEX_TOKEN"))
            or (provider == "google" and (env.get("GOOGLE_REFRESH_TOKEN") or env.get("GOOGLE_DRIVE_REFRESH_TOKEN")))
        )
    )
    cloud_log = journal_tail(WB_CLOUD, 4)
    local_log = journal_tail(WB_LOCAL, 2)
    return {
        "units": units,
        "last_success": last,
        "age_hours": age,
        "cloud_configured": configured,
        "cloud_provider": provider or "—",
        "cloud_last_line": (cloud_log[-1] if cloud_log else "")[:200],
        "local_last_line": (local_log[-1] if local_log else "")[:200],
        "next_local": timer_next("weekbackup-local.timer"),
        "next_cloud": timer_next("weekbackup-cloud.timer"),
    }


def weekbackup_logs(tail):
    tail = max(1, min(100, int(tail or 40)))
    rows = []
    for unit in (WB_LOCAL, WB_CLOUD):
        for line in journal_tail(unit, tail):
            rows.append(f"{unit.split('.')[0]}: {line}"[:300])
    return {"lines": rows[-tail:], "tail": tail}


# ---------------------------------------------------------------- network

net_lock = threading.Lock()
net_prev = {"iface": "", "rx": 0, "tx": 0, "ts": 0.0}


def ping_stat(host):
    code, out, _ = run(["ping", "-n", "-c", "3", "-W", "1", host], timeout=8)
    text = out or ""
    loss = None
    match = re.search(r"(\d+(?:\.\d+)?)% packet loss", text)
    if match:
        loss = float(match.group(1))
    rtt = None
    match = re.search(r"= [\d.]+/([\d.]+)/", text)
    if match:
        rtt = round(float(match.group(1)), 1)
    return {"host": host, "ok": code == 0, "rtt_ms": rtt, "loss": loss}


def default_route():
    code, out, _ = run(["ip", "route", "show", "default"], timeout=5)
    text = out or ""
    dev = re.search(r"dev (\S+)", text)
    gw = re.search(r"via (\d+\.\d+\.\d+\.\d+)", text)
    return (gw.group(1) if gw else "192.168.1.1"), (dev.group(1) if dev else "")


def network_state():
    gateway_ip, iface = default_route()
    gateway = ping_stat(gateway_ip)
    internet = ping_stat("1.1.1.1")
    started = time.time()
    dns_code, dns_out, _ = run(["getent", "hosts", "ya.ru"], timeout=5)
    dns_ms = round((time.time() - started) * 1000)
    dns_ok = dns_code == 0 and bool((dns_out or "").strip())
    neighbours_code, neighbours_out, _ = run(["ip", "neigh", "show"], timeout=5)
    clients = []
    for line in (neighbours_out or "").splitlines():
        parts = line.split()
        if not parts or "lladdr" not in parts or ":" in parts[0]:
            continue
        dev = parts[parts.index("dev") + 1] if "dev" in parts else ""
        if iface and dev != iface:
            continue
        mac = parts[parts.index("lladdr") + 1] if parts.index("lladdr") + 1 < len(parts) else ""
        clients.append({"ip": parts[0], "mac": mac, "state": parts[-1].upper(), "dev": dev})
    clients.sort(key=lambda c: tuple(int(part) for part in c["ip"].split(".")))
    rx_mbps = tx_mbps = 0.0
    try:
        with open("/proc/net/dev", encoding="utf-8") as fh:
            for line in fh:
                if ":" in line and line.split(":")[0].strip() == iface:
                    fields = line.split(":")[1].split()
                    rx, tx = int(fields[0]), int(fields[8])
                    now = time.time()
                    with net_lock:
                        previous = dict(net_prev)
                        if previous["iface"] == iface and now > previous["ts"] + 1 and rx >= previous["rx"] and tx >= previous["tx"]:
                            delta = now - previous["ts"]
                            rx_mbps = round((rx - previous["rx"]) * 8 / delta / 1_000_000, 2)
                            tx_mbps = round((tx - previous["tx"]) * 8 / delta / 1_000_000, 2)
                        net_prev.update(iface=iface, rx=rx, tx=tx, ts=now)
                    break
    except (OSError, IndexError, ValueError):
        pass
    return {"ok": True, "gateway": gateway, "internet": internet,
            "dns": {"host": "ya.ru", "ok": dns_ok, "ms": dns_ms},
            "iface": {"name": iface, "rx_mbps": rx_mbps, "tx_mbps": tx_mbps},
            "clients": clients, "count": len(clients)}


# ---------------------------------------------------------------- updates

HERMES_URL = os.getenv("HERMES_URL", "http://127.0.0.1:8642").rstrip("/")
HERMES_FIX_KEY = os.getenv("HERMES_FIX_KEY", "")
HERMES_FIX_PROFILE = os.getenv("HERMES_FIX_PROFILE", "platform")
UPDATES_DIR = os.getenv("UPDATES_DIR", "/opt/lab-bridge/scripts")
UPDATE_TARGETS = {
    "hub": "Контур · git + образ",
    "homarr": "Homarr · образ",
    "immich": "Immich · образы",
    "homeapp": "homeapp · код + образ",
}
UPDATES_FILE = os.path.join(STATE_DIR, "updates.json")
updates = {"last": {}, "fix": None}
updates_lock = threading.Lock()

FIX_INSTRUCTIONS = (
    "Ты авторемонтный воркер AI Home Lab на домашнем сервере Debian (192.168.1.100), пользователь debian. "
    "Работай самостоятельно, без вопросов пользователю. Используй terminal. Не выводи секреты и не меняй чужие данные. "
    "Никогда не выполняй docker compose down -v и не удаляй тома Immich."
)


def load_updates():
    try:
        with open(UPDATES_FILE, encoding="utf-8") as fh:
            data = json.load(fh)
    except (OSError, ValueError):
        return
    if isinstance(data, dict):
        if isinstance(data.get("last"), dict):
            updates["last"] = data["last"]
        if isinstance(data.get("fix"), dict):
            updates["fix"] = data["fix"]


def save_updates():
    try:
        os.makedirs(STATE_DIR, exist_ok=True)
        tmp = UPDATES_FILE + ".tmp"
        with open(tmp, "w", encoding="utf-8") as fh:
            json.dump(updates, fh, ensure_ascii=False)
        os.replace(tmp, UPDATES_FILE)
    except OSError:
        pass


def stamp(ts):
    try:
        return datetime.fromtimestamp(float(ts)).strftime("%d.%m %H:%M")
    except (TypeError, OSError, ValueError):
        return "—"


def prune_jobs():
    with jobs_lock:
        finished = sorted(
            (j for j in jobs.values() if j.get("state") != "running"), key=lambda j: j.get("started", 0)
        )
        for old in finished[: max(0, len(jobs) - 150)]:
            jobs.pop(old["id"], None)


def update_running(target):
    with jobs_lock:
        for job in jobs.values():
            if job.get("kind") == "update" and job.get("target") == target and job.get("state") == "running":
                return dict(job)
    return None


def update_start(target):
    if target not in UPDATE_TARGETS:
        raise ValueError("unknown target")
    if update_running(target):
        return 409, {"error": "update already running"}
    prune_jobs()
    script = os.path.join(UPDATES_DIR, "update-" + target + ".sh")
    job_id = secrets.token_hex(6)
    job = {"id": job_id, "kind": "update", "action": "update/" + target, "target": target,
           "state": "running", "started": time.time(), "exit": None}
    with jobs_lock:
        jobs[job_id] = job

    def work():
        code, out, err = run(["sudo", "-n", script], timeout=1800)
        text = sanitize((out or "") + ("\n" + err if err else "")).strip()
        tail = text[-800:]
        with jobs_lock:
            job.update(state="done" if code == 0 else "failed", exit=code, finished=time.time(), tail=tail)
        with updates_lock:
            updates["last"][target] = {"state": job["state"], "exit": code, "time": job["finished"],
                                       "text": stamp(job["finished"]), "job": job_id, "tail": tail[-300:]}
            save_updates()
        audit({"action": "update/" + target, "job": job_id, "exit": code, "result": job["state"]})

    threading.Thread(target=work, daemon=True).start()
    return 202, {"job_id": job_id, "state": job["state"], "action": job["action"]}


def hermes_run_get(run_id):
    if not HERMES_FIX_KEY:
        return 0, {"error": "hermes key is not configured"}
    req = urllib.request.Request(
        HERMES_URL + f"/p/{HERMES_FIX_PROFILE}/v1/runs/{run_id}",
        headers={"Authorization": "Bearer " + HERMES_FIX_KEY}, method="GET",
    )
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    try:
        with opener.open(req, timeout=20) as response:
            return response.status, json.loads(response.read().decode() or "{}")
    except (urllib.error.URLError, OSError, ValueError):
        return 0, {"error": "hermes gateway unreachable"}


def hermes_run_approve(run_id, choice="session"):
    """Одобрить запрос approval от ИИ-воркера (воркер автономный)."""
    if not HERMES_FIX_KEY:
        return 0, {"error": "hermes key is not configured"}
    req = urllib.request.Request(
        HERMES_URL + f"/p/{HERMES_FIX_PROFILE}/v1/runs/{run_id}/approval",
        data=json.dumps({"choice": choice, "all": True}).encode(),
        headers={"Authorization": "Bearer " + HERMES_FIX_KEY, "Content-Type": "application/json"},
        method="POST",
    )
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    try:
        with opener.open(req, timeout=20) as response:
            return response.status, json.loads(response.read().decode() or "{}")
    except urllib.error.HTTPError as error:
        return error.code, {"error": f"HTTP {error.code}"}
    except (urllib.error.URLError, OSError, ValueError):
        return 0, {"error": "hermes unreachable"}


def fix_context(target):
    running = update_running(target)
    with jobs_lock:
        done = [dict(j) for j in jobs.values()
                if j.get("kind") == "update" and j.get("target") == target and j.get("state") != "running"]
    done.sort(key=lambda j: j.get("finished") or 0)
    lines = []
    if running:
        lines.append("Обновление ещё выполняется (job " + running["id"] + ") — учти это.")
    if done:
        job = done[-1]
        lines.append(f"Последний запуск: state={job['state']} exit={job.get('exit')} время={stamp(job.get('finished'))}")
        if job.get("tail"):
            lines.append("Хвост вывода:\n" + job["tail"][-700:])
    else:
        with updates_lock:
            last = (updates.get("last") or {}).get(target)
        if last:
            lines.append(f"Последний запуск: state={last.get('state')} exit={last.get('exit')} время={last.get('text')}")
    return "\n".join(lines) or "Запусков обновления ещё не было."


def fix_start(target):
    if target not in UPDATE_TARGETS:
        raise ValueError("unknown target")
    with updates_lock:
        current = updates.get("fix")
        if isinstance(current, dict) and current.get("state") == "running" and current.get("started", 0) > time.time() - 1800:
            return 409, {"error": "fix worker already running", "run_id": current.get("run_id")}
    if not HERMES_FIX_KEY:
        return 503, {"error": "hermes fix worker is not configured"}
    context = fix_context(target)
    prompt = (
        f"Обновление сервиса «{UPDATE_TARGETS[target]}» ({target}) на домашнем сервере завершилось ошибкой или сломалось.\n"
        f"Контекст:\n{context}\n\n"
        f"Диагностируй причину и исправь, чтобы обновление прошло успешно.\n"
        f"Подсказки: скрипт обновления — /opt/lab-bridge/scripts/update-{target}.sh "
        f"(перезапуск: sudo -n /opt/lab-bridge/scripts/update-{target}.sh). "
        f"Контур — /media/debian/service_disk/home_service (docker compose -f docker-compose.yml -f compose.studio.yml, сервис studio); "
        f"homeapp и Homarr — /media/debian/service_disk/homeapp (сервисы api/chat/orbit-ui/homarr, образ homeapp/api:1). "
        f"Сначала посмотри логи (docker logs, journalctl, git status), устрани причину, повтори обновление и убедись, что сервис отвечает. "
        f"В конце верни краткий отчёт: причина, что сделано, результат."
    )
    body = json.dumps({"input": prompt, "instructions": FIX_INSTRUCTIONS}).encode()
    req = urllib.request.Request(
        HERMES_URL + f"/p/{HERMES_FIX_PROFILE}/v1/runs", data=body, method="POST",
        headers={"Authorization": "Bearer " + HERMES_FIX_KEY, "Content-Type": "application/json"},
    )
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    try:
        with opener.open(req, timeout=25) as response:
            created = json.loads(response.read().decode() or "{}")
    except urllib.error.HTTPError as error:
        return 502, {"error": f"hermes rejected run: HTTP {error.code}"}
    except (urllib.error.URLError, OSError, ValueError):
        return 502, {"error": "hermes gateway unreachable"}
    run_id = created.get("run_id")
    if not run_id:
        return 502, {"error": "hermes did not return run_id"}
    prune_jobs()
    job_id = secrets.token_hex(6)
    job = {"id": job_id, "kind": "fix", "action": "fix/" + target, "target": target, "run_id": run_id,
           "state": "running", "started": time.time(), "exit": None}
    with jobs_lock:
        jobs[job_id] = job
    with updates_lock:
        updates["fix"] = {"target": target, "run_id": run_id, "state": "running",
                          "started": job["started"], "job": job_id}
        save_updates()
    audit({"action": "fix/" + target, "job": job_id, "run_id": run_id, "result": "started"})

    def watch():
        final, output = "failed", ""
        deadline = time.time() + 1800
        approvals = 0
        while time.time() < deadline:
            time.sleep(5)
            code, data = hermes_run_get(run_id)
            status = str((data or {}).get("status") or "")
            if code == 200 and status == "waiting_for_approval":
                # воркер автономный: его запросы подтверждения одобряем на сессию
                approvals += 1
                if approvals <= 20:
                    acode, _ = hermes_run_approve(run_id)
                    audit({"action": "fix/" + target, "job": job_id, "run_id": run_id,
                           "event": "approval", "choice": "session", "result": acode})
                    continue
            if code == 200 and status in ("completed", "failed", "cancelled", "error", "stopped"):
                output = str((data or {}).get("output") or "")
                final = "done" if status == "completed" else "failed"
                break
        else:
            output = "timeout"
        with jobs_lock:
            job.update(state=final, exit=0 if final == "done" else 1, finished=time.time(),
                       output=sanitize(output)[-1200:])
        with updates_lock:
            current = updates.get("fix") or {}
            if current.get("run_id") == run_id:
                current.update(state=final, finished=job["finished"], output=sanitize(output)[-600:])
                updates["fix"] = current
                save_updates()
        audit({"action": "fix/" + target, "job": job_id, "run_id": run_id, "result": final})
        if final == "done" and not update_running(target):
            try:
                update_start(target)
            except ValueError:
                pass

    threading.Thread(target=watch, daemon=True).start()
    return 202, {"job_id": job_id, "run_id": run_id, "state": "running", "action": job["action"]}


def updates_status():
    with jobs_lock:
        active = {j.get("target"): j["id"] for j in jobs.values()
                  if j.get("kind") == "update" and j.get("state") == "running"}
        fix_active = any(j.get("kind") == "fix" and j.get("state") == "running" for j in jobs.values())
    with updates_lock:
        last = dict(updates.get("last") or {})
        fix = dict(updates["fix"]) if isinstance(updates.get("fix"), dict) else None
    targets = [{"name": name, "title": title, "running": name in active, "job": active.get(name),
                "last": last.get(name)} for name, title in UPDATE_TARGETS.items()]
    return {"targets": targets, "fix": fix, "fix_active": fix_active, "fix_enabled": bool(HERMES_FIX_KEY)}


# ---------------------------------------------------------------- modules

MODULES = {
    "hub": "Контур · Студия и viblearn",
    "orbit": "Orbit · Подписки",
    "omniroute": "OmniRoute · ИИ-шлюз",
    "hermes": "Hermes · Чат и агенты",
    "nextcloud": "Nextcloud · Документы",
    "docmost": "Docmost · Заметки",
    "music": "Музыка · Navidrome",
}
ALWAYS_ON = {"immich": "Immich · Фото"}
MODULES_FILE = os.path.join(STATE_DIR, "modules.json")
MODULE_SCRIPT = os.path.join(UPDATES_DIR, "module.sh")
MODULE_STATUS_SCRIPT = os.path.join(UPDATES_DIR, "module-status.sh")
modules = {}
modules_lock = threading.Lock()
module_action_lock = threading.Lock()


def load_modules():
    try:
        with open(MODULES_FILE, encoding="utf-8") as fh:
            data = json.load(fh)
    except (OSError, ValueError):
        return
    items = data.get("modules") if isinstance(data, dict) else None
    if not isinstance(items, dict):
        return
    for name, item in items.items():
        if name in MODULES and isinstance(item, dict):
            expires = item.get("expires")
            if isinstance(expires, (int, float)) and not isinstance(expires, bool):
                modules[name] = {"expires": float(expires), "set_at": float(item.get("set_at") or 0)}


def save_modules():
    try:
        os.makedirs(STATE_DIR, exist_ok=True)
        tmp = MODULES_FILE + ".tmp"
        with open(tmp, "w", encoding="utf-8") as fh:
            json.dump({"modules": modules}, fh, ensure_ascii=False)
        os.replace(tmp, MODULES_FILE)
    except OSError:
        pass


def module_states():
    code, out, _ = run(["sudo", "-n", MODULE_STATUS_SCRIPT], timeout=20)
    if code != 0:
        return None
    try:
        data = json.loads(out)
    except ValueError:
        return None
    return data if isinstance(data, dict) else None


def wait_module_state(name, wanted, tries=12):
    for _ in range(tries):
        states = module_states()
        if states is not None and bool(states.get(name)) == wanted:
            return True
        time.sleep(1)
    return False


def duration_text(seconds):
    seconds = int(max(0, seconds))
    if seconds < 60:
        return "<1м"
    days, rest = divmod(seconds, 86400)
    hours, rest = divmod(rest, 3600)
    minutes = rest // 60
    if days:
        return f"{days}д {hours}ч" if hours else f"{days}д"
    if hours:
        return f"{hours}ч {minutes}м" if minutes else f"{hours}ч"
    return f"{minutes}м"


def modules_status():
    states = module_states()
    now = time.time()
    with modules_lock:
        saved = {name: dict(entry) for name, entry in modules.items()}
    rows = []
    for name, title in MODULES.items():
        entry = saved.get(name) or {}
        expires = entry.get("expires")
        has_expiry = isinstance(expires, (int, float))
        remaining = int(expires - now) if has_expiry else None
        active = bool(states.get(name)) if states is not None else False
        rows.append({
            "name": name,
            "title": title,
            "active": active,
            "expires": expires if has_expiry else None,
            "until": stamp(expires) if has_expiry else None,
            "remaining": remaining,
            "remaining_text": duration_text(remaining) if remaining and remaining > 0 else "",
            "expiring": active and has_expiry and remaining is not None and remaining <= 0,
            "indefinite": active and not has_expiry,
        })
    return {
        "ok": states is not None,
        "modules": rows,
        "always_on": [{"name": name, "title": title} for name, title in ALWAYS_ON.items()],
    }


def module_switch(name, action, hours=0, days=0):
    if name not in MODULES:
        raise ValueError("unknown module")
    if action not in ("on", "off"):
        raise ValueError("unknown action")
    with module_action_lock:
        code, out, err = run(["sudo", "-n", MODULE_SCRIPT, name, action], timeout=150)
        text = sanitize((out or "") + ("\n" + err if err else "")).strip()
        if code != 0:
            audit({"action": "module/" + name, "result": "failed", "exit": code, "detail": text[-200:]})
            return 502, {"error": (text[-300:] or "module switch failed"), "exit": code}
        now = time.time()
        with modules_lock:
            if action == "off":
                modules.pop(name, None)
            else:
                ttl = int(hours) * 3600 + int(days) * 86400
                if ttl > 0:
                    modules[name] = {"expires": now + ttl, "set_at": now}
                else:
                    modules.pop(name, None)
            save_modules()
        changed = wait_module_state(name, action == "on")
        with modules_lock:
            entry = dict(modules.get(name) or {})
        audit({"action": "module/" + name, "result": action, "hours": int(hours), "days": int(days),
               "exit": code, "state_changed": changed})
        return 200, {"ok": True, "name": name, "state": action, "changed": changed,
                     "expires": entry.get("expires"), "status": modules_status()}


def module_scheduler():
    while True:
        time.sleep(10)
        now = time.time()
        with modules_lock:
            due = [name for name, entry in modules.items()
                   if isinstance(entry.get("expires"), (int, float)) and entry["expires"] <= now]
        for name in due:
            with module_action_lock:
                with modules_lock:
                    entry = modules.get(name) or {}
                    if not entry.get("expires") or entry["expires"] > time.time():
                        continue
                code, out, err = run(["sudo", "-n", MODULE_SCRIPT, name, "off"], timeout=150)
                if code != 0:
                    with modules_lock:
                        if name in modules:
                            modules[name]["expires"] = time.time() + 60
                            save_modules()
                    audit({"action": "module/" + name, "event": "expire", "result": "failed", "exit": code})
                    continue
                if wait_module_state(name, False, tries=10):
                    with modules_lock:
                        modules.pop(name, None)
                        save_modules()
                    audit({"action": "module/" + name, "event": "expire", "result": "off"})
                else:
                    with modules_lock:
                        if name in modules:
                            modules[name]["expires"] = time.time() + 60
                            save_modules()
                    audit({"action": "module/" + name, "event": "expire", "result": "still-active"})


# ---------------------------------------------------------------- http


class Handler(BaseHTTPRequestHandler):
    server_version = "lab-bridge/2"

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
        try:
            self._get()
        except Exception:  # noqa: BLE001 - bridge всегда отвечает JSON
            traceback.print_exc()
            try:
                self.reply(500, {"error": "internal error"})
            except OSError:
                pass

    def do_POST(self):
        try:
            self._post()
        except Exception:  # noqa: BLE001 - bridge всегда отвечает JSON
            traceback.print_exc()
            try:
                self.reply(500, {"error": "internal error"})
            except OSError:
                pass

    def _get(self):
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
        if path == "/omniroute/status":
            return self.reply(200, omni_status())
        if path == "/omniroute/errors":
            return self.reply(200, omni_errors(query.get("limit", ["20"])[0]))
        if path == "/omniroute/new-key":
            now = time.time()
            with new_key_lock:
                value = new_key["value"] if new_key["expires"] > now else None
                new_key["value"], new_key["expires"] = None, 0.0
            return self.reply(200, {"key": value})
        if path == "/host/local-ai/status":
            return self.reply(200, local_ai_status())
        if path == "/weekbackup/status":
            return self.reply(200, weekbackup_state())
        if path == "/weekbackup/logs":
            return self.reply(200, weekbackup_logs(query.get("tail", ["40"])[0]))
        if path == "/network/status":
            return self.reply(200, network_state())
        if path == "/updates/status":
            return self.reply(200, updates_status())
        if path == "/modules/status":
            return self.reply(200, modules_status())
        if path.startswith("/jobs/"):
            with jobs_lock:
                job = jobs.get(path[len("/jobs/"):])
            if not job:
                return self.reply(404, {"error": "unknown job"})
            return self.reply(200, job)
        self.reply(404, {"error": "not found"})

    def _post(self):
        if not self.check():
            return
        url = urlparse(self.path)
        path = url.path
        parts = path.strip("/").split("/")
        length = int(self.headers.get("Content-Length") or 0)
        raw = self.rfile.read(length) if 0 < length <= 4096 else b""
        try:
            payload = json.loads(raw.decode()) if raw else {}
        except ValueError:
            return self.reply(422, {"error": "invalid body"})

        if len(parts) == 2 and parts[0] == "hermes" and parts[1] in ("start", "stop", "restart"):
            job = start_action(HERMES_UNIT, parts[1])
            return self.reply(202, {"job_id": job["id"], "state": job["state"], "action": job["action"]})
        if len(parts) == 2 and parts[0] == "omniroute" and parts[1] in ("start", "stop", "restart"):
            job = start_action(OMNI_UNIT, parts[1])
            return self.reply(202, {"job_id": job["id"], "state": job["state"], "action": job["action"]})
        if path == "/omniroute/keys":
            name = str(payload.get("name") or "").strip()
            if not re.fullmatch(r"[A-Za-z0-9 _\-]{1,40}", name):
                return self.reply(422, {"error": "invalid key name"})
            code, data = omni_call("POST", "/api/keys", {"name": name})
            audit({"action": "omniroute/key-create", "result": code, "name": name})
            if code not in (200, 201) or not isinstance(data, dict):
                return self.reply(502, {"error": "omniroute rejected key creation"})
            with new_key_lock:
                new_key["value"] = data.get("key")
                new_key["expires"] = time.time() + 300
            return self.reply(201, {"id": data.get("id"), "name": data.get("name")})
        if len(parts) == 3 and parts[0] == "omniroute" and parts[1] == "keys":
            key_id = parts[2]
            if not re.fullmatch(r"[a-f0-9\-]{36}", key_id):
                return self.reply(422, {"error": "invalid key id"})
            code, data = omni_call("DELETE", "/api/keys/" + key_id)
            audit({"action": "omniroute/key-delete", "result": code, "id": key_id})
            if code != 200:
                return self.reply(502, {"error": "omniroute rejected key deletion"})
            return self.reply(200, {"ok": True})
        if len(parts) == 2 and parts[0] == "weekbackup" and parts[1] in ("local", "cloud", "verify"):
            unit = {"local": WB_LOCAL, "cloud": WB_CLOUD, "verify": WB_VERIFY}[parts[1]]
            job = start_action(unit, "start")
            return self.reply(202, {"job_id": job["id"], "state": job["state"], "action": job["action"]})
        if len(parts) == 2 and parts[0] == "updates" and parts[1] in UPDATE_TARGETS:
            code, data = update_start(parts[1])
            return self.reply(code, data)
        if len(parts) == 3 and parts[0] == "updates" and parts[2] == "fix" and parts[1] in UPDATE_TARGETS:
            code, data = fix_start(parts[1])
            return self.reply(code, data)
        if len(parts) == 3 and parts[0] == "modules" and parts[2] in ("on", "off"):
            name = parts[1]
            if name in ALWAYS_ON:
                return self.reply(422, {"error": "module is always on"})
            if name not in MODULES:
                return self.reply(422, {"error": "unknown module"})
            if parts[2] == "off":
                code, data = module_switch(name, "off")
                return self.reply(code, data)
            try:
                hours = int(payload.get("hours") or 0)
                days = int(payload.get("days") or 0)
            except (TypeError, ValueError):
                return self.reply(422, {"error": "invalid duration"})
            if not 0 <= hours <= 168 or not 0 <= days <= 365 or hours * 3600 + days * 86400 > 366 * 86400:
                return self.reply(422, {"error": "duration out of range"})
            code, data = module_switch(name, "on", hours, days)
            return self.reply(code, data)
        if path == "/wol/local-ai":
            if not re.fullmatch(r"([0-9A-Fa-f]{2}:){5}[0-9A-Fa-f]{2}", LOCAL_AI_MAC):
                return self.reply(400, {"error": "MAC не задан"})
            code, data = wol_start()
            return self.reply(code, data)
        self.reply(404, {"error": "not found"})


def main():
    if not TOKEN_READ or not TOKEN_CONTROL or TOKEN_READ == TOKEN_CONTROL:
        raise SystemExit("lab-bridge: tokens not configured")
    os.makedirs(STATE_DIR, exist_ok=True)
    load_updates()
    load_modules()
    threading.Thread(target=module_scheduler, daemon=True).start()
    server = ThreadingHTTPServer((HOST, PORT), Handler)
    server.serve_forever()


if __name__ == "__main__":
    main()
