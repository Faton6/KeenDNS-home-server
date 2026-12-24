"""Private Studio settings. Only server operators can change upstream addresses."""
import http.client
import hmac, json, os, re, secrets, tempfile, threading, time
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
import requests
from sources import DATA, env, bearer, gateway, gateway_configured
from urllib.parse import urlsplit

lock = threading.RLock()
file = DATA / "connections.json"
groups = {
    "DeepSeek · курсы": ("DEEPSEEK_API_KEY","DEEPSEEK_MODEL"),
    "Hermes · исследования": ("HERMES_KEY","HERMES_MODEL"),
    "Immich · медиатека": ("IMMICH_KEY","IMMICH_ALBUM","SCOPE"),
    "Ollama · описание кадров": ("VISION_MODEL",),
    "Telegram · уведомления": ("ALERT_BOT","ALERT_OWNER"),
    "Telegram · публикации": ("TG_PUBLISH_BOT","TG_CHANNEL"),
    "X": ("X_TOKEN","X_NAME"),
    "LinkedIn": ("LI_TOKEN","LI_PERSON"),
    "Instagram · профессиональный аккаунт": ("IG_TOKEN","IG_ACCOUNT"),
}
fields = set().union(*groups.values())
publication_fields = {"TG_PUBLISH_BOT","TG_CHANNEL","LI_TOKEN","LI_PERSON","X_TOKEN","X_NAME","IG_ACCOUNT","IG_TOKEN"}
secret_fields = {k for k in fields if k.endswith(("_KEY","_TOKEN","_BOT"))}
patterns = {
    "ALERT_OWNER": r"[1-9][0-9]{0,18}",
    "ALERT_BOT": r"[0-9]+:[A-Za-z0-9_-]+",
    "TG_PUBLISH_BOT": r"[0-9]+:[A-Za-z0-9_-]+",
    "TG_CHANNEL": r"(@[A-Za-z0-9_]{5,32}|-100[0-9]{5,17})",
    "X_NAME": r"@?[A-Za-z0-9_]{1,15}",
    "LI_PERSON": r"urn:li:person:[A-Za-z0-9_-]{1,128}",
    "IG_ACCOUNT": r"[0-9]{1,32}",
    "SCOPE": r"timeline|favorites",
    "IMMICH_ALBUM": r"[0-9a-fA-F-]{1,64}",
}
for key in ("DEEPSEEK_MODEL","HERMES_MODEL","VISION_MODEL"):
    patterns[key]=r"[A-Za-z0-9_.:/-]{1,128}"

def origin():
    try:
        url=urlsplit(env("PUBLIC_URL","").strip())
        if (url.scheme=="https" and url.hostname and url.username is None and not url.query
            and not url.fragment and not url.path.strip("/")):
            return "https://"+url.netloc.lower().removesuffix(":443")
    except ValueError:
        pass
    return ""

def describe():
    with lock:
        result=[]
        for title,keys in groups.items():
            items=[]
            for key in keys:
                value=env(key) or (env("TG_BOT") if key=="TG_PUBLISH_BOT" else "")
                items.append(dict(key=key,secret=key in secret_fields,configured=bool(value),
                                  overridden=key in saved,value="" if key in secret_fields else value or ""))
            hint=""
            if "HERMES_KEY" in keys:
                hint=("Закрытый локальный прокси" if env("HERMES_SOCKET") else
                      "Адрес задан на сервере" if gateway_configured() else
                      "На сервере нужен HERMES_SOCKET или HERMES_URL. Одного ключа недостаточно.")
            if "VISION_MODEL" in keys and not env("VISION_URL"):
                hint="На сервере нужен VISION_URL. Укажите адрес локального Ollama."
            if "IG_ACCOUNT" in keys:
                hint="Для личного аккаунта оставьте поля пустыми и используйте ZIP."
            result.append(dict(title=title,items=items,hint=hint))
        return {"groups":result,"paired":bool(saved.get("device"))}

pending = None
saved = {}
defaults = {}

def load():
    global saved, defaults
    defaults = {k: env(k) for k in fields}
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
    for k in fields:
        value=saved.get(k,defaults.get(k))
        if value is None:os.environ.pop(k,None)
        else:os.environ[k]=value

def update(values):
    with lock:
        if not isinstance(values, dict) or set(values)-fields:
            raise ValueError()
        new = saved.copy()
        for key, value in values.items():
            if value is None:
                new.pop(key, None)
                continue
            if not isinstance(value,str) or not re.fullmatch(patterns.get(key,r"[!-~]{1,4096}"),value):
                raise ValueError(key)
            new[key] = value
        if ("ALERT_BOT" in new) != ("ALERT_OWNER" in new):
            raise ValueError("ALERT_OWNER")
        for token,target in (("TG_PUBLISH_BOT","TG_CHANNEL"),("LI_TOKEN","LI_PERSON"),("IG_TOKEN","IG_ACCOUNT")):
            if not {token,target}.intersection(values):continue
            if token not in new and target not in new:continue
            if not (new.get(token) or defaults.get(token) or (token=="TG_PUBLISH_BOT" and env("TG_BOT"))):
                raise ValueError(token)
            if not (new.get(target) or defaults.get(target)):raise ValueError(target)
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

def check_gateway():
    if not gateway_configured():return "Не задан адрес Gateway"
    if not env("HERMES_KEY"):return "Нет ключа"
    try:
        return "Доступно" if gateway("/v1/models").get("data") else "Нет доступных моделей"
    except requests.HTTPError as error:
        return "HTTP "+str(error.response.status_code)
    except ValueError as error:
        return str(error) if re.fullmatch(r"HTTP [0-9]{3}",str(error)) else "Неожиданный ответ"
    except (OSError,AttributeError,TypeError,http.client.HTTPException):
        return "Нет связи с Gateway"

def diagnose():
    bot,owner=alerts()
    tasks={n:(lambda n=n,u=u:home(n,u)) for n,u in homes().items() if u}
    tasks.update({
        "Immich · поиск":lambda:check("media",env("IMMICH_URL","http://immich-server:2283").rstrip("/")+"/api/search/metadata" if env("IMMICH_KEY") else "",
            lambda r:isinstance(r.json()["assets"]["items"],list),method="POST",headers={"x-api-key":env("IMMICH_KEY","")},json={"size":1,"visibility":"timeline"}),
        "DeepSeek":lambda:check("llm","https://api.deepseek.com/models" if env("DEEPSEEK_API_KEY") else "",
            lambda r:any(x["id"]==(env("DEEPSEEK_MODEL") or "deepseek-flash") for x in r.json()["data"]),headers=bearer(env("DEEPSEEK_API_KEY",""))),
        "Hermes · Gateway":check_gateway,
        "Ollama":lambda:check("vision",env("VISION_URL","").rstrip("/")+"/api/tags" if env("VISION_URL") else "",
            lambda r:any(x["name"]==env("VISION_MODEL","gemma3:4b") for x in r.json()["models"])),
        "Telegram · личный чат":lambda:check("tg",f"https://api.telegram.org/bot{bot}/getChat" if bot and owner else "",
            lambda r:r.json()["result"]["type"]=="private" and str(r.json()["result"]["id"])==owner,method="POST",json={"chat_id":owner})})
    publication_bot=env("TG_PUBLISH_BOT") or env("TG_BOT")
    if publication_bot and env("TG_CHANNEL"):
        tasks["Telegram · канал"]=lambda:check("tg",f"https://api.telegram.org/bot{publication_bot}/getChat",
            lambda r:r.json()["result"]["type"]=="channel",method="POST",json={"chat_id":env("TG_CHANNEL")})
    if env("X_TOKEN"):
        tasks["X · профиль"]=lambda:check("x","https://api.x.com/2/users/me",
            lambda r:bool(r.json()["data"]["id"]) and (not env("X_NAME") or
                r.json()["data"]["username"].lower()==env("X_NAME").lstrip("@").lower()),
            headers=bearer(env("X_TOKEN")))
    if env("LI_TOKEN"):
        tasks["LinkedIn · профиль (OpenID)"]=lambda:check("li","https://api.linkedin.com/v2/userinfo",
            lambda r:"urn:li:person:"+r.json()["sub"]==env("LI_PERSON"),headers=bearer(env("LI_TOKEN")))
    if env("IG_TOKEN") and env("IG_ACCOUNT"):
        tasks["Instagram · профиль"]=lambda:check("ig","https://graph.instagram.com/"+env("IG_VERSION","v24.0")+"/"+env("IG_ACCOUNT"),
            lambda r:str(r.json()["id"])==env("IG_ACCOUNT"),headers=bearer(env("IG_TOKEN")),params={"fields":"id"})
    if env("IMMICH_ALBUM") and env("IMMICH_KEY"):
        tasks["Immich · альбом"]=lambda:check("album",env("IMMICH_URL","http://immich-server:2283").rstrip("/")+"/api/albums/"+env("IMMICH_ALBUM"),
            lambda r:isinstance(r.json()["assets"],list),headers={"x-api-key":env("IMMICH_KEY")})
    with ThreadPoolExecutor(5) as pool:
        result=dict(zip(tasks,pool.map(lambda f:f(),tasks.values())))
    result["Hermes · курсы"]="Устройство привязано" if saved.get("device") else ("Токен задан" if len(env("STUDY_AGENT_TOKEN",""))>=32 else "Нет привязки")
    return result
