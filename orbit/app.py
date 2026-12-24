import asyncio
import trusted
import json
import os
import secrets
import socket
import sqlite3
import time
from contextlib import asynccontextmanager, contextmanager
from pathlib import Path
from typing import Literal
from urllib.parse import urlsplit

import httpx
import qrcode
import qrcode.image.svg
import uvicorn
from fastapi import FastAPI, Request, HTTPException, Response
from fastapi.responses import FileResponse
from pydantic import BaseModel, Field
from routes import DEDICATED, SERVICE_CIDRS, SHARED, normalize_routes, route_targets, SERVICES, build, eligible, feed, hostname, vless

ROOT=Path(__file__).parent
DB=Path(os.environ.get("ORBIT_DB", ROOT/"orbit.db"))
BASE=os.environ.get("ORBIT_PUBLIC","http://127.0.0.1:8765").rstrip("/")
PERIOD=12*3600

@contextmanager
def db():
    con=sqlite3.connect(DB,timeout=10)
    con.row_factory=sqlite3.Row
    try:
        with con:
            con.execute("PRAGMA foreign_keys=ON")
            con.execute("BEGIN IMMEDIATE")
            yield con
    finally:
        con.close()

def init():
    with db() as c:
        c.executescript(trusted.SCHEMA)
        c.executescript("""
        CREATE TABLE IF NOT EXISTS users(id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT UNIQUE,
            token TEXT UNIQUE, endpoint TEXT);
        CREATE TABLE IF NOT EXISTS providers(id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT UNIQUE,
            priority INTEGER, limit_gb REAL, source TEXT, mode TEXT, nodes TEXT,
            checked INTEGER, skipped INTEGER, failed INTEGER DEFAULT 0);
        CREATE TABLE IF NOT EXISTS usage(uid INTEGER REFERENCES users ON DELETE CASCADE,
            pid INTEGER REFERENCES providers ON DELETE CASCADE, amount REAL, PRIMARY KEY(uid,pid));
        CREATE TABLE IF NOT EXISTS service_networks(service TEXT PRIMARY KEY, entries TEXT NOT NULL);
        CREATE TABLE IF NOT EXISTS config(id INTEGER PRIMARY KEY, services TEXT, domains TEXT, modern INTEGER);
        INSERT OR IGNORE INTO config VALUES(1,'["telegram","instagram","youtube"]','[]',0);
        """)

def download(url):
    addr=urlsplit(url)
    if addr.scheme!="https" or not addr.hostname or addr.username or addr.port not in (443,None):
        raise ValueError("Нужна HTTPS-подписка на порту 443")
    host=hostname(addr.hostname)
    ip=socket.getaddrinfo(host,443,type=socket.SOCK_STREAM)[0][4][0]
    hostname(ip)
    # Pin this validated address and retain hostname verification on the original domain.
    target=httpx.URL(url).copy_with(host=ip)
    headers={"Host":host,"User-Agent":"Happ/1.0","Accept-Encoding":"identity"}
    with httpx.Client(timeout=12,trust_env=False) as client, client.stream(
        "GET",target,headers=headers,extensions={"sni_hostname":host}
    ) as res:
        if res.status_code!=200 or res.headers.get("content-encoding","identity")!="identity":
            raise ValueError("Источник не выдал список VLESS")
        data=bytearray()
        for part in res.iter_raw():
            data.extend(part)
            if len(data)>4_000_000:
                raise ValueError("Слишком большой ответ")
    return data.decode("utf-8-sig")

def update(pid):
    with db() as c:
        p=c.execute("SELECT * FROM providers WHERE id=?",(pid,)).fetchone()
    if not p or not p["source"]:
        return False
    try:
        nodes,skipped=feed(download(p["source"]),p["mode"])
    except Exception:
        with db() as c:
            c.execute("UPDATE providers SET failed=1, checked=? WHERE id=?",(time.time(),pid))
        return False
    with db() as c:
        c.execute("UPDATE providers SET nodes=?,skipped=?,checked=?,failed=0 WHERE id=?",
                  (json.dumps(nodes),skipped,time.time(),pid))
    return True

async def sync():
    while True:
        with db() as c:
            ids=[p[0] for p in c.execute("SELECT id FROM providers WHERE source!='' AND checked<?",(time.time()-PERIOD,))]
        for pid in ids:
            await asyncio.to_thread(update,pid)
        await asyncio.sleep(300)

async def sync_trusted():
    while trusted.URL:
        await asyncio.to_thread(trusted.refresh, db)
        await asyncio.sleep(trusted.POLL_SECONDS)


@asynccontextmanager
async def lifespan(app):
    init()
    tasks = [asyncio.create_task(sync()), asyncio.create_task(sync_trusted())]
    try:
        yield
    finally:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)

app=FastAPI(lifespan=lifespan,docs_url=None,redoc_url=None,openapi_url=None)

@app.middleware("http")
async def local(request:Request, call_next):
    if not request.url.path.startswith("/sub/"):
        # Host alone can be supplied by LAN clients. Only allow the local UI and home-api.
        if trusted.URL and (not request.client or request.client.host not in
                            {"127.0.0.1", "::1", "172.30.0.1", "172.30.0.2", "testclient"}):
            return Response(status_code=403)
        if request.url.hostname not in ("localhost","127.0.0.1","testserver","172.30.0.1"):
            return Response(status_code=403)
        if request.method!="GET" and request.headers.get("X-Orbit")!="1":
            return Response(status_code=403)
    result=await call_next(request)
    result.headers.update({"Cache-Control":"no-store","Referrer-Policy":"no-referrer","X-Frame-Options":"DENY"})
    return result

@app.get("/")
def index():
    return FileResponse(ROOT/"index.html")

def service_networks(c):
    return {key: json.loads(value) for key, value in c.execute("SELECT service,entries FROM service_networks")}


def snapshot(c):
    users=c.execute("SELECT * FROM users ORDER BY id").fetchall()
    providers=c.execute("SELECT * FROM providers ORDER BY priority,id").fetchall()
    usage={(u,p):v for u,p,v in c.execute("SELECT * FROM usage")}
    cfg=c.execute("SELECT * FROM config").fetchone()
    return users,providers,usage,cfg

@app.get("/api")
def dashboard():
    with db() as c:
        users,providers,usage,cfg=snapshot(c)
        networks = service_networks(c)
        catalog, accounts = trusted.read(c)
        links = dict(c.execute("SELECT uid, ref FROM trusted_links"))
    assigned = {ref: uid for uid, ref in links.items()}
    catalog["accounts"] = [{"ref": ref, "name": item["name"], "uid": assigned.get(ref)}
                           for ref, item in accounts.items()]
    def user_info(u):
        ref = links.get(u["id"])
        account = accounts.get(ref)
        if not ref:
            host = trusted.address(json.loads(u["endpoint"]))
        elif account:
            host = trusted.address(account["home"])
        else:
            host = "Профиль недоступен"
        return dict(id=u["id"], name=u["name"], link=BASE+"/sub/"+u["token"], host=host,
                    trusted_ref=ref, trusted_name=account["name"] if account else None,
                    usage={p["id"]: usage.get((u["id"],p["id"]),0) for p in providers})
    sites, ips = route_targets(json.loads(cfg["services"]), json.loads(cfg["domains"]), networks)
    return dict(networks=networks, shared=SHARED, dedicated=DEDICATED, cidrs=SERVICE_CIDRS,
                targets={"sites":sites, "ips":ips}, base=BASE, services=SERVICES,
                enabled=json.loads(cfg["services"]),domains=json.loads(cfg["domains"]),
                modern=bool(cfg["modern"]),
                trusted=catalog, users=[user_info(u) for u in users],
                providers=[dict(id=p["id"],name=p["name"],priority=p["priority"],cap=p["limit_gb"],
                                auto=bool(p["source"]),failed=p["failed"],checked=p["checked"],skipped=p["skipped"],
                                counts={k:len(v) for k,v in json.loads(p["nodes"]).items()}) for p in providers])

@app.get("/api/qr/{uid}")
def qr(uid:int):
    with db() as c:
        row=c.execute("SELECT token FROM users WHERE id=?",(uid,)).fetchone()
    if not row:
        raise HTTPException(404)
    code=qrcode.make(BASE+"/sub/"+row[0],image_factory=qrcode.image.svg.SvgPathImage)
    return Response(code.to_string(),media_type="image/svg+xml")

class Change(BaseModel):
    action:Literal["refresh-trusted","user","provider","rules","usage","refresh","remove-user","remove-provider","reset","edit","rotate"]
    trusted_ref:str=Field("",max_length=32)
    uid:int=0
    pid:int=0
    name:str=Field("",max_length=60)
    data:str=Field("",max_length=4000000)
    mode:Literal["auto","both","home","lte"]="auto"
    cap:float=Field(0,ge=0,le=1e7,allow_inf_nan=False)
    priority:int=Field(1,ge=1,le=999)
    services:list[str]=Field(default_factory=list)
    domains:list[str]=Field(default_factory=list)
    networks: dict[str,list[str]] | None = None
    readings: dict[int,float] | None = None
    modern:bool=False

@app.post("/api")
def change(x:Change):
    action=x.action
    if action=="refresh-trusted":
        if not trusted.refresh(db):
            raise HTTPException(503,"Не удалось обновить каталог VPN. Проверьте источник или повторите позже.")
        return {"ok":True}
    if action=="refresh":
        if not update(x.pid):
            raise HTTPException(400,"Источник недоступен. Сохранена предыдущая версия.")
        return {"ok":True}
    try:
        if action=="provider" and not x.name.strip():
            raise ValueError()
        if action=="provider":
            source=x.data.strip() if x.data.strip().startswith("https://") else ""
            nodes,skipped=feed(download(source) if source else x.data,x.mode)
        with db() as c:
            needs_user = (action in {"remove-user", "rotate"} or (action == "user" and x.uid)
                          or (action == "usage" and x.readings is None))
            if needs_user and not c.execute("SELECT 1 FROM users WHERE id=?", (x.uid,)).fetchone():
                raise HTTPException(404, "Пользователь не найден")
            if action in {"usage", "edit", "remove-provider", "reset"}:
                if not c.execute("SELECT 1 FROM providers WHERE id=?", (x.pid,)).fetchone():
                    raise HTTPException(404, "Провайдер не найден")
            if action=="user":
                trusted.link_user(c,x.uid,x.name.strip(),x.trusted_ref,x.data)
            elif action=="provider":
                c.execute("""INSERT INTO providers(name,priority,limit_gb,source,mode,nodes,checked,skipped)
                             VALUES(?,?,?,?,?,?,?,?)""",
                          (x.name.strip(),x.priority,x.cap,source,x.mode,json.dumps(nodes),time.time(),skipped))
            elif action=="edit":
                c.execute("UPDATE providers SET limit_gb=?,priority=? WHERE id=?",(x.cap,x.priority,x.pid))
            elif action=="usage":
                readings = x.readings if x.readings is not None else {x.uid: x.cap}
                if not readings or any(not 0 <= amount <= 1e7 for amount in readings.values()):
                    raise HTTPException(400, "Проверьте показания расхода")
                c.executemany("INSERT OR REPLACE INTO usage VALUES(?,?,?)",
                              [(uid, x.pid, amount) for uid, amount in readings.items()])
            elif action=="reset":
                c.execute("DELETE FROM usage WHERE pid=?",(x.pid,))
            elif action=="rules":
                if not set(x.services) <= SERVICES.keys() or not set(x.networks or {}) <= SERVICES.keys():
                    raise HTTPException(400, "Неизвестный сервис")
                try:
                    domains = normalize_routes(x.domains)
                    for key, entries in (x.networks or {}).items():
                        normalized = normalize_routes(entries, networks_only=True, service=key)
                        c.execute("INSERT OR REPLACE INTO service_networks VALUES(?,?)",
                                  (key, json.dumps(normalized)))
                except ValueError as exc:
                    raise HTTPException(400, str(exc)) from None
                c.execute("UPDATE config SET services=?,domains=?,modern=?",
                          (json.dumps(list(dict.fromkeys(x.services))),json.dumps(domains),x.modern))
            elif action=="remove-user":
                c.execute("DELETE FROM users WHERE id=?",(x.uid,))
            elif action=="remove-provider":
                c.execute("DELETE FROM providers WHERE id=?",(x.pid,))
            elif action=="rotate":
                c.execute("UPDATE users SET token=? WHERE id=?",(secrets.token_urlsafe(32),x.uid))
    except sqlite3.IntegrityError:
        raise HTTPException(400,"Проверьте уникальность имени и наличие пользователя")
    except (ValueError,OSError,httpx.HTTPError):
        raise HTTPException(400,"Проверьте адрес, формат VLESS, группу и доступность источника")
    return {"ok":True}

@app.get("/sub/{token}")
def profiles(token:str):
    with db() as c:
        users,providers,usage,cfg=snapshot(c)
        networks = service_networks(c)
        user=next((u for u in users if u["token"]==token),None)
        if not user:
            raise HTTPException(404)
        link = c.execute("SELECT ref FROM trusted_links WHERE uid=?", (user["id"],)).fetchone()
        if link:
            exits = trusted.require_account(c, link[0])
        else:
            exits = dict.fromkeys(("home","lte"), json.loads(user["endpoint"]))
    result=[]
    for mode in ("home","lte"):
        pools=eligible(providers,usage,len(users),user["id"],mode)
        conf = build(exits[mode], pools, json.loads(cfg["services"]), json.loads(cfg["domains"]),
                     mobile=mode=="lte", networks=networks,
                     ws_exit=exits["home"] if link and mode=="lte" else None)
        if cfg["modern"]:
            for o in conf["outbounds"]:
                if o["protocol"]=="vless":
                    server=o["settings"]["vnext"][0]
                    auth=server.pop("users")[0]
                    o["settings"]={**server,**auth}
        result.append(conf)
    return Response(json.dumps(result,ensure_ascii=False),media_type="application/json",
                    headers={"profile-title":"Orbit","profile-update-interval":"1"})

if __name__=="__main__":
    uvicorn.run(app,host="127.0.0.1",port=8765,access_log=False,proxy_headers=False)
