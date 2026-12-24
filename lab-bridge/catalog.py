"""Fixed self-host commands on a socket passed by systemd. No public listener."""
import json
import os
import re
import secrets
import socket
import subprocess
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

CLI = "/opt/home-catalog/self-host"
JOB = Path.home() / "catalog-job.json"
DOMAINS = JOB.with_name("catalog-domains.json")
LAN = "192.168.1.100"
ZONE = "kesha6.netcraze.pro"
LOCAL = {"contur": "Контур", "omni": "OmniRoute"}
# Already configured in the owner's deployment inventory (host ports).
INITIAL = {"homarr": ("kesha", 7575), "immich": ("immich", 5083),
           "nextcloud": ("nextcloud", 8080), "contur": ("contur", 8787)}
LOCK = threading.Lock()
PLANS = {}
APPS = {}
RUNNING = False
# Existing services use different Compose project and container names.
EXTERNAL = {"immich": "immich_server", "homarr": "homarr", "nextcloud": "nextcloud",
            "navidrome": "navidrome", "contur": "home_service-studio-1"}
# These change networking, expose a management plane, or need a separate host setup.
SPECIAL = {"adguard-home", "pihole", "technitium-dns", "unbound", "caddy",
           "nginx-proxy-manager", "traefik", "dockge", "portainer", "zerotier",
           "glances", "netdata", "dashdot", "scrypted", "homebridge", "frigate",
           "home-assistant", "postgresql", "valkey", "aria2", "vector", "loki",
           "prometheus", "victoria-metrics", "ollama", "lldap", "syncthing", "plex"}


class Rejected(Exception):
    pass


def invoke(*args, timeout=30):
    return subprocess.run(args, stdin=subprocess.DEVNULL, capture_output=True, text=True,
                          errors="replace", timeout=timeout, check=False)


def catalog():
    result = invoke(CLI, "apps", "list", "--json")
    if result.returncode:
        raise RuntimeError("catalog unavailable")
    return {item["id"]: item for item in json.loads(result.stdout)["apps"]
            if re.fullmatch(r"[a-z0-9][a-z0-9-]*", item["id"])}


def manual(item):
    return item["id"] in SPECIAL or not item["port"] or any(
        field.get("required") for field in item["inputs"])


def listening():
    result = invoke("/usr/bin/ss", "-H", "-ltn")
    if result.returncode:
        raise RuntimeError("port inventory unavailable")
    return {int(addr.rsplit(":", 1)[1]) for row in result.stdout.splitlines()
            if (addr := row.split()[3]).rsplit(":", 1)[0] in (LAN, "*", "0.0.0.0", "[::]")}


def published(ports):
    return {int(host): int(target) for address, host, target in
            re.findall(r"(?<![\d.])([\d.]+):(\d+)->(\d+)/tcp", ports)
            if address in ("0.0.0.0", LAN)}


def installed(bound=None):
    if bound is None:
        bound = listening()
    result = invoke(CLI, "status", "--json")
    apps = {}
    if result.returncode:
        if "no project yet" not in (result.stderr + result.stdout).lower():
            raise RuntimeError("status unavailable")
    else:
        status = json.loads(result.stdout)
        if status.get("docker_error"):
            raise RuntimeError("docker unavailable")
        for app in status.get("apps", []):
            apps[app["id"]] = {k: app.get(k) for k in ("state", "health", "setup", "port")}
    docker = invoke("/usr/bin/docker", "ps", "-a", "--format", "{{.Names}}\t{{.State}}\t{{.Ports}}")
    if docker.returncode:
        raise RuntimeError("docker unavailable")
    containers = {}
    for row in docker.stdout.splitlines():
        cname, state, ports = row.split("\t", 2)
        containers[cname] = (state, published(ports))
    for name, app in apps.items():
        port = int(app.get("port") or 0)
        app["port"] = port if app["state"] == "running" and port in bound else 0
    for name in (*APPS, "contur"):
        existing = EXTERNAL.get(name, name)
        if existing in containers and name not in apps:
            state, ports = containers[existing]
            target = APPS.get(name, {}).get("port")
            choices = [host for host, internal in ports.items() if internal == target or len(ports) == 1]
            port = choices[0] if state == "running" and len(choices) == 1 else 0
            apps[name] = {"external": True, "state": state, "port": port}
    if 20128 in bound:
        apps["omni"] = {"external": True, "state": "running", "port": 20128}
    return apps


def mappings():
    entries = {name: {"dns": f"{label}.{ZONE}", "port": port, "active": True}
               for name, (label, port) in INITIAL.items()}
    if DOMAINS.exists():
        entries.update(json.loads(DOMAINS.read_text()))
    return entries


def save_domain(body):
    name = body["id"]
    if name not in APPS and name not in LOCAL:
        raise Rejected("Приложение не найдено.")
    label = body["dns"].lower().strip().removesuffix("." + ZONE)
    if not re.fullmatch(r"[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?", label):
        raise Rejected("Введите поддомен или полное имя в зоне " + ZONE)
    dns = f"{label}.{ZONE}"
    entries = mappings()
    if any(key != name and item["dns"] == dns for key, item in entries.items()):
        raise Rejected("Имя уже используется другим приложением.")
    port = installed().get(name, {}).get("port", 0)
    active = body["active"] is True
    if active and (not port or port != body["port"]):
        raise Rejected("Порт не опубликован или изменился. Обновите доску.")
    entries[name] = {"dns": dns, "port": port, "active": active}
    tmp = DOMAINS.with_suffix(".tmp")
    tmp.write_text(json.dumps(entries))
    tmp.replace(DOMAINS)
    return entries[name]


def snapshot():
    bound = listening()
    existing = installed(bound)
    entries = mappings()
    rows = []
    for name, item in {**APPS, **{k: {"name": v} for k, v in LOCAL.items() if k in existing}}.items():
        current = existing.get(name, {})
        port = current.get("port", 0)
        default = item.get("port", 0)
        mode = "installed" if current else "manual" if manual(item) else "available"
        entry = entries.get(name, {})
        dns = entry.get("dns", f"{name}.{ZONE}")
        active = bool(port and entry.get("active") and port == entry["port"])
        rows.append(dict(id=name, name=item["name"], category=item.get("category", "Home Lab"),
                         image=item.get("image"), docs=item.get("docs"), description=item.get("description"),
                         mode=mode, state=current.get("state"), port=port, default=default, busy=default in bound,
                         portText=str(port), dns=dns, url="https://" + dns if active else "",
                         changed=bool(entry.get("active") and not active)))
    rows.sort(key=lambda x: (x["mode"] != "installed", x["name"].casefold()))
    choices = [{"value": a["id"], "label": a["name"] + " · " + a["category"]} for a in rows]
    with LOCK:
        pending = next((p for deadline, p in PLANS.values() if deadline > time.monotonic()), None)
    return {"apps": rows, "choices": choices, "ip": LAN, "zone": ZONE, "job": job(), "plan": pending,
            "count": len(APPS), "total": len(existing),
            "available": sum(a["mode"] == "available" for a in rows)}


def job():
    if not JOB.exists():
        return None
    data = json.loads(JOB.read_text())
    if data["state"] == "running" and not RUNNING:
        data.update(state="error", message="Служба перезапустилась. Проверьте состояние приложения.")
    return data


def record(name, state, message):
    data = {"id": name, "state": state, "message": message, "time": int(time.time())}
    tmp = JOB.with_suffix(".tmp")
    tmp.write_text(json.dumps(data))
    tmp.replace(JOB)


def options(name, port):
    return ["--set", f"{name}.port={port}"] if port != APPS[name]["port"] else []


def examine(name, port):
    if name not in APPS or manual(APPS[name]):
        raise Rejected("Для приложения нужна отдельная настройка.")
    if type(port) is not int or not 1024 <= port <= 65535:
        raise Rejected("Укажите порт от 1024 до 65535.")
    if name in installed():
        raise Rejected("Приложение уже есть на сервере.")
    result = invoke(CLI, "doctor", name, *options(name, port), "--json", timeout=40)
    events = [json.loads(line) for line in result.stdout.splitlines() if line.strip()]
    warnings = [e.get("msg", "")[:240] for e in events if e["event"] in ("step.warn", "step.fail")]
    if result.returncode or not any(e["event"] == "run.end" for e in events):
        raise Rejected(" · ".join(warnings) or "self-host doctor не подтвердил готовность сервера.")
    # Doctor may report a port conflict only as a warning on some versions.
    try:
        with socket.socket() as sock:
            sock.bind(("0.0.0.0", port))
    except OSError:
        raise Rejected(f"Порт {port} занят. Выберите другой.") from None
    return warnings


def install(name, port):
    global RUNNING
    try:
        result = invoke(CLI, "install", name, "--exposure", "lan", *options(name, port),
                        "--json", "--yes", timeout=1800)
        app = installed().get(name, {})
        if result.returncode or app.get("state") != "running" or app.get("health") == "unhealthy":
            record(name, "error", f"Установка не подтверждена. На сервере выполните self-host debug {name}.")
        elif app.get("setup") in ("manual", "pending", "incomplete"):
            record(name, "manual", "Контейнер запущен. Завершите настройку приложения.")
        else:
            record(name, "done", "Контейнер запущен. Проверьте приложение при первом входе.")
    except (OSError, ValueError, RuntimeError, subprocess.SubprocessError):
        record(name, "error", "Не удалось проверить результат. Обновите список перед повтором.")
    finally:
        with LOCK:
            RUNNING = False


def operation(path, body):
    global RUNNING
    if path == "/catalog":
        return snapshot()
    if path == "/job":
        return {"job": job()}
    if path not in ("/plan", "/install", "/domain"):
        raise Rejected("Неизвестный запрос.")
    with LOCK:
        if RUNNING:
            raise Rejected("Дождитесь завершения текущей установки.")
        if path == "/domain":
            return save_domain(body)
        if path == "/plan":
            PLANS.clear()
            name, port = body["id"], body["port"]
            warnings = examine(name, port)
            revision = secrets.randbits(52)
            plan = {"revision": revision, "id": name, "port": port, "warnings": warnings}
            PLANS[revision] = (time.monotonic() + 300, plan)
            return plan
        plan = PLANS.pop(body["revision"], None)
        if (not plan or plan[0] <= time.monotonic() or body.get("confirm") is not True
                or any(plan[1][k] != body.get(k) for k in ("id", "port"))):
            raise Rejected("Повторите проверку перед установкой.")
        name, port = body["id"], body["port"]
        if examine(name, port) != plan[1]["warnings"]:
            raise Rejected("Условия изменились. Повторите проверку.")
        PLANS.clear()
        record(name, "running", "Загрузка образов и настройка контейнеров…")
        RUNNING = True
        threading.Thread(target=install, args=(name,port), daemon=True).start()
        return {"job": job()}


class Request(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_POST(self):
        try:
            length = int(self.headers.get("content-length", "0"))
            if not 0 < length <= 2048:
                raise Rejected("Неверный размер запроса.")
            body = json.loads(self.rfile.read(length))
            payload = operation(self.path, body)
            code = 200
        except Rejected as exc:
            code, payload = 409, {"detail": str(exc)}
        except (KeyError, TypeError, ValueError, OSError, RuntimeError, subprocess.SubprocessError):
            code, payload = 503, {"detail": "Проверьте доступность Docker и self-host."}
        data = json.dumps(payload).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)


if __name__ == "__main__":
    if int(os.environ.get("LISTEN_PID", "0")) != os.getpid() or os.environ.get("LISTEN_FDS") != "1":
        raise SystemExit("Start through home-catalog.socket")
    APPS = catalog()
    server = ThreadingHTTPServer(("localhost", 0), Request, bind_and_activate=False)
    server.socket.close()
    server.socket = socket.socket(fileno=3)
    server.serve_forever()
