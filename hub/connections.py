"""Private Studio settings. Only server operators can change upstream addresses."""
import hmac, json, os, re, secrets, tempfile, threading, time
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
import requests
from sources import DATA, env, bearer

lock = threading.RLock()
file = DATA / "connections.json"
fields = {"DEEPSEEK_API_KEY", "IMMICH_KEY", "HERMES_KEY", "ALERT_BOT", "ALERT_OWNER"}
pending = None
saved = {}
defaults = {}

def load():
    global saved, defaults
    defaults = {k: env(k, "") for k in fields}
    saved = json.loads(file.read_text()) if file.exists() else {}
    os.environ.update({k: saved[k] for k in fields if k in saved})

def persist(values):
    global saved
    fd, name = tempfile.mkstemp(dir=file.parent)
    try:
        with os.fdopen(fd, "w") as out:
            json.dump(values, out)
        os.replace(name, file)
    finally:
        Path(name).unlink(missing_ok=True)
    saved = values
    os.environ.update({**defaults, **{k:v for k,v in saved.items() if k in fields}})

def update(values):
    with lock:
        if not isinstance(values, dict) or set(values)-fields:
            raise ValueError()
        new = saved.copy()
        for key, value in values.items():
            if value is None:
                new.pop(key, None)
                continue
            if not isinstance(value, str) or not re.fullmatch(r"[!-~]{1,512}", value):
                raise ValueError()
            if key=="ALERT_OWNER" and not re.fullmatch(r"[1-9][0-9]{0,18}",value):
                raise ValueError()
            if key=="ALERT_BOT" and not re.fullmatch(r"\d+:[\w-]+",value):
                raise ValueError()
            new[key] = value
        if ("ALERT_BOT" in new) != ("ALERT_OWNER" in new):
            raise ValueError()
        persist(new)

def alerts():
    with lock:
        if env("ALERT_BOT") and env("ALERT_OWNER"):
            return env("ALERT_BOT"), env("ALERT_OWNER")
        if env("TG_BOT") or env("TG_OWNER"):
            return env("TG_BOT"), env("TG_OWNER")
        owner=env("MANAGER_OWNER","")
        if re.fullmatch(r"[1-9][0-9]{0,18}",owner) and env("MANAGER_BOT"):
            return env("MANAGER_BOT"), owner
        return None,None

def paired(auth):
    with lock:
        return any(len(t)>=32 and hmac.compare_digest(auth.encode(), ("Bearer "+t).encode())
                   for t in (env("STUDY_AGENT_TOKEN",""),saved.get("device","")))

def issue(revoke=False):
    global pending
    with lock:
        if revoke:
            pending = None
            persist({k:v for k,v in saved.items() if k!="device"})
            return {}
        pending = (secrets.token_urlsafe(18),time.monotonic()+300)
        return {"code":pending[0]}

def exchange(code):
    global pending
    with lock:
        if not pending or pending[1]<=time.monotonic() or not hmac.compare_digest(pending[0].encode(),str(code).encode()):
            return None
        pending = None
        token = secrets.token_urlsafe(36)
        persist(dict(saved,device=token))
        return {"token":token}

def homes():
    return {"Immich":env("IMMICH_URL","http://immich-server:2283").rstrip("/")+"/api/server/ping",
            "Nextcloud":env("CLOUD_CHECK","http://nextcloud/status.php"),
            "Collabora":env("OFFICE_CHECK","https://collabora:9980/hosting/discovery"),
            "Portainer":env("PORT_CHECK","")}

def check(name,url,validate,**options):
    if not url:
        return "Не настроено"
    try:
        r=requests.request(options.pop("method","GET"),url,timeout=5,allow_redirects=False,**options)
        if r.status_code!=200:
            return f"HTTP {r.status_code}"
        return "Доступно" if validate(r) else "Проверьте ответ или модель"
    except requests.exceptions.SSLError:
        return "Ошибка TLS"
    except requests.RequestException:
        return "Нет связи"
    except (ValueError,TypeError,KeyError,AttributeError):
        return "Неожиданный ответ"

def home(name,url):
    validators={"Nextcloud":lambda r:r.json()["installed"] and not r.json().get("maintenance"),
                "Immich":lambda r:r.json()["res"]=="pong",
                "Collabora":lambda r:b"wopi-discovery" in r.content,
                "Portainer":lambda r:bool(r.json().get("Version"))}
    return check(name,url,validators[name],headers={"Host":"localhost"} if url=="http://nextcloud/status.php" else {})

def diagnose():
    bot,owner=alerts()
    tasks={n:(lambda n=n,u=u:home(n,u)) for n,u in homes().items() if u}
    tasks.update({
        "Immich · поиск":lambda:check("media",env("IMMICH_URL","http://immich-server:2283").rstrip("/")+"/api/search/metadata" if env("IMMICH_KEY") else "",
            lambda r:isinstance(r.json()["assets"]["items"],list),method="POST",headers={"x-api-key":env("IMMICH_KEY","")},json={"size":1,"visibility":"timeline"}),
        "DeepSeek":lambda:check("llm","https://api.deepseek.com/models" if env("DEEPSEEK_API_KEY") else "",
            lambda r:any(x["id"]==env("DEEPSEEK_MODEL","deepseek-flash") for x in r.json()["data"]),headers=bearer(env("DEEPSEEK_API_KEY",""))),
        "Hermes · Gateway":lambda:check("agent",env("HERMES_URL","").rstrip("/")+"/v1/models" if env("HERMES_URL") and env("HERMES_KEY") else "",
            lambda r:bool(r.json()["data"]),headers=bearer(env("HERMES_KEY",""))),
        "Ollama":lambda:check("vision",env("VISION_URL","").rstrip("/")+"/api/tags" if env("VISION_URL") else "",
            lambda r:any(x["name"]==env("VISION_MODEL","gemma3:4b") for x in r.json()["models"])),
        "Telegram · личный чат":lambda:check("tg",f"https://api.telegram.org/bot{bot}/getChat" if bot and owner else "",
            lambda r:r.json()["result"]["type"]=="private" and str(r.json()["result"]["id"])==owner,method="POST",json={"chat_id":owner})})
    with ThreadPoolExecutor(5) as pool:
        result=dict(zip(tasks,pool.map(lambda f:f(),tasks.values())))
    result["Hermes · курсы"]="Устройство привязано" if saved.get("device") else ("Токен задан" if len(env("STUDY_AGENT_TOKEN",""))>=32 else "Нет привязки")
    return result
