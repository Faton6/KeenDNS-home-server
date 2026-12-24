from urllib.parse import parse_qs
import connections as connectors
import io,zipfile,threading,mimetypes,hmac
from http.cookies import SimpleCookie
from wsgiref.util import FileWrapper
import jobs as j
import study
from sources import *
from publish import ticket,configured

sessions={}
failures=[]
guard=threading.Lock()
checks={}
def service_token(e):
    expected=env("STUDIO_SERVICE_TOKEN","")
    return len(expected)>=32 and hmac.compare_digest(e.get("HTTP_AUTHORIZATION",""),"Bearer "+expected)
def service_allowed(path,method,req):
    # A bridge token cannot grant approval, resolve uncertain outcomes,
    # export media, change settings, or submit learning progress.
    if method=="GET":return path=="/state"
    if method!="POST" or not isinstance(req,dict):return False
    if path=="/study":return req.get("op") in ("catalog","read","answer","clock")
    if path=="/action":return req.get("action") in ("save","reject","restore","cancel","generate","retry","slot")
    return False

def probe():
    for name,url in connectors.homes().items():
        if url: checks[name]=connectors.home(name,url)=="Доступно"

def state(query=None):
    opts=parse_qs(query or "",max_num_fields=12)
    def param(key,default=""):
        return opts.get(key,[default])[0]
    with j.db(read_only=True) as c:
        where=[]
        args=[]
        section=param("section")
        if section in ("active","archive","media","research"):
            op="not in" if section=="archive" else "in"
            where.append(f"state {op} ('review','scheduled','unknown','sending')")
            if section in ("media","research"):
                where.append("kind=?")
                args.append(section)
        elif section=="summary":
            where.append("0")
        if param("id"):
            where.append("id=?")
            args.append(int(param("id")))
        if param("status") not in ("","all"):
            where.append("state=?")
            args.append(param("status"))
        term=param("q").strip().casefold()[:180]
        if term:
            def matches(raw):
                item=json.loads(raw)
                return any(term in str(item.get(k,"")).casefold()
                           for k in ("title","source","check","tg","x","li","ig"))
            c.create_function("matches",1,matches)
            where.append("matches(data)")
        clause=" where "+" and ".join(where) if where else ""
        total=c.execute("select count(*) from posts"+clause,args).fetchone()[0]
        size=min(48,max(1,int(param("size","12"))))
        pages=max(1,(total+size-1)//size)
        page=min(pages,max(1,int(param("page","1"))))
        sql="select id,kind,state,rev,data,due,targets from posts"+clause+" order by id desc"
        page_args=args
        if opts:
            sql+=" limit ? offset ?"
            page_args=[*args,size,(page-1)*size]
        posts=[dict(r) for r in c.execute(sql,page_args)]
        for p in posts:
            p["data"]=json.loads(p["data"])
            p["targets"]=json.loads(p["targets"])
        jobs=[dict(r) for r in c.execute("select id,kind,status,note from jobs order by id desc limit 20")]
        links=j.setting(c,"links",[[n,env(k)] for n,k in [
            ("Immich","IMMICH_LINK"),("Nextcloud","CLOUD_LINK"),("Collabora","OFFICE_LINK"),("Portainer","PORT_LINK")] if env(k)])
        counts=dict(review=0,scheduled=0,media=0)
        if section=="active":
            for kind,status,n in c.execute("select kind,state,count(*) from posts"+clause+" group by kind,state",args):
                if status in ("review","scheduled"):counts[status]+=n
                if kind=="media":counts["media"]+=n
        return dict(publicUrl=env("PUBLIC_URL",""),counts=counts,page=page,pages=pages,total=total,study=study.summary(c),posts=posts,jobs=jobs,links=links,health=checks.copy(),live=env("LIVE")=="1",
                    configured=configured(),research=j.setting(c,"research",[1,10]),media=j.setting(c,"media",[7,18]),
                    integrations={"DeepSeek":bool(env("DEEPSEEK_API_KEY")),"Hermes Gateway":bool(gateway_configured() and env("HERMES_KEY")),
                        "Immich":bool(env("IMMICH_KEY")),"Ollama":bool(env("VISION_URL")),"Уведомления Telegram":all(connectors.alerts())},
                    channels={"tg":env("TG_CHANNEL",""),"ig":env("IG_ACCOUNT",""),"li":env("LI_PERSON",""),"x":env("X_NAME","")},
                    zone=env("TZ","Europe/Istanbul"))

def package(pid,rev):
    with j.db(read_only=True) as c:
        p=c.execute("select data from posts where id=? and rev=?",(pid,rev)).fetchone()
        if not p:return None
        data=json.loads(p[0])
    f=tempfile.SpooledTemporaryFile(max_size=2000000)
    with zipfile.ZipFile(f,"w") as z:
        for i,name in enumerate(data.get("files",[]),1):z.write(MEDIA/name,str(i)+Path(name).suffix)
        for k in ("tg","x","li","ig"):
            if k in data:z.writestr(k+".txt",data[k])
    n=f.tell()
    f.seek(0)
    return n,f

def app(e,start):
    path=e["PATH_INFO"]
    method=e["REQUEST_METHOD"]
    headers=[("X-Content-Type-Options","nosniff"),("Referrer-Policy","no-referrer"),("Cache-Control","private, no-store"),
        ("Content-Security-Policy","default-src 'self'; frame-ancestors 'none'; object-src 'none'; base-uri 'none'; form-action 'self'")]
    def send(status="200 OK",body=b"",mime="application/json",size=None):
        if isinstance(body,dict):body=j.dump(body).encode()
        start(status,headers+[("Content-Type",mime),("Content-Length",str(len(body) if size is None else size))])
        if method=="HEAD":
            if hasattr(body,"close"):body.close()
            return []
        return [body] if isinstance(body,bytes) else body
    try:
        if path=="/health":return send(body={"ok":True})
        if method not in ("GET","POST","HEAD"):return send("405 Method Not Allowed")
        if path=="/entry" and method=="GET":
            return send(body={"origin":connectors.origin()})
        if path in ("/","/index.html","/ui.js","/ui.css","/icon.svg","/app.webmanifest","/study.js","/study.css","/sw.js"):
            file=ROOT/"web"/(path[1:] or "index.html")
            return send(body=file.read_bytes(),mime={".js":"application/javascript",".html":"text/html; charset=utf-8",
                ".css":"text/css",".svg":"image/svg+xml",".webmanifest":"application/manifest+json"}[file.suffix])
        if not service_token(e) and (not env("HUB_PASSWORD") or len(env("HUB_PASSWORD"))<16):return send("503 Service Unavailable")
        if service_token(e) and method!="POST" and not service_allowed(path,method,None):
            return send("403 Forbidden")
        cookies=SimpleCookie(e.get("HTTP_COOKIE",""))
        sid=cookies["hub"].value if "hub" in cookies else ""
        if method=="POST":
            if e.get("HTTP_X_HOME")!="1" or e.get("CONTENT_TYPE")!="application/json":return send("403 Forbidden")
            size=int(e.get("CONTENT_LENGTH") or "0")
            if not 0<size<(950000 if path in ("/agent/study","/study") else 100000):return send("400 Bad Request")
            req=json.loads(e["wsgi.input"].read(size))
            if service_token(e) and not service_allowed(path,method,req):
                return send("403 Forbidden")
            if path=="/agent/study":
                if not connectors.paired(e.get("HTTP_AUTHORIZATION","")):
                    return send("403 Forbidden")
                return send(body=study.ingest(req))
            if path=="/pair":
                result=connectors.exchange(req.get("code"))
                return send(body=result) if result else send("403 Forbidden")
            if path in ("/login","/connections"):
                if path=="/connections":
                    if not service_token(e) and sessions.get(sid,0)<time.time():return send("401 Unauthorized")
                    origin=connectors.origin()
                    if not service_token(e):
                        # Нужен HTTPS-origin из PUBLIC_URL. KeenDNS-прокси вырезает Origin
                        # (и переписывает Host), поэтому без Origin запрос допускаем: его всё
                        # равно защищают SameSite=Strict cookie, X-Home и JSON без CORS.
                        request_origin=e.get("HTTP_ORIGIN")
                        if not origin.startswith("https://") or (request_origin and request_origin!=origin):return send("403 Forbidden")
                with guard:
                    failures[:]=[t for t in failures if t>time.time()-60]
                    if len(failures)>=10:return send("429 Too Many Requests")
                    if not hmac.compare_digest(str(req["password"]).encode(),env("HUB_PASSWORD").encode()):
                        failures.append(time.time())
                        return send("401 Unauthorized")
                    if path=="/connections":
                        if req.get("action") in ("pair","revoke"):
                            return send(body=connectors.issue(req["action"]=="revoke"))
                        if req.get("action","saveKeys") not in ("saveKeys","resetKeys"):
                            return send("400 Bad Request")
                        values=req.get("values")
                        if not isinstance(values,dict) or not values:return send("400 Bad Request")
                        try:
                            if connectors.publication_fields.intersection(values):
                                # Serialize the context change with the dispatch claim.
                                with j.db() as db:
                                    if db.execute("SELECT 1 FROM posts WHERE state='sending'").fetchone():
                                        return send("409 Conflict",{"error":"sending"})
                                    connectors.update(values)
                            else:
                                connectors.update(values)
                        except ValueError as exc:
                            field=str(exc) if str(exc) in connectors.fields else ""
                            return send("422 Unprocessable Entity",{"field":field})
                        except OSError:
                            return send("503 Service Unavailable",{"error":"storage"})
                        return send(body={"ok":True})
                    for key in list(sessions):
                        if sessions[key]<time.time():sessions.pop(key)
                    token=secrets.token_urlsafe(32)
                    sessions[token]=time.time()+43200
                headers.append(("Set-Cookie","hub="+token+"; Path=/; HttpOnly; SameSite=Strict; Max-Age=43200"+("; Secure" if connectors.origin() else "")))
                return send(body={"ok":True})
        delivery=re.fullmatch(r"/delivery/(\d{10})/([0-9a-f]{64})/([0-9a-f]{32}\.(?:jpg|mp4))",path)
        if delivery:
            exp,mac,name=delivery.groups()
            if env("LIVE")!="1" or int(exp)<time.time() or not hmac.compare_digest(mac,ticket(name,exp)):return send("403 Forbidden")
        elif not service_token(e) and sessions.get(sid,0)<time.time():return send("401 Unauthorized")
        if path=="/connections" and method=="GET":
            if not connectors.origin():return send("403 Forbidden")
            return send(body=connectors.describe())
        if path=="/logout" and method=="POST":
            sessions.pop(sid,None)
            return send(body={"ok":True})
        if path=="/study" and method=="POST":return send(body=study.handle(req))
        if path=="/diagnose" and method=="POST":
            result=connectors.diagnose()
            with j.db() as c:
                result["Web Push"]=("Подписок: "+str(len(j.setting(c,"devices",[])))) if env("PUSH_CONTACT") else "Не настроено"
            return send(body=result)
        if path=="/state":return send(body=state(e.get("QUERY_STRING")))
        if path=="/action" and method=="POST":
            try:j.action(req)
            except ValueError as exc:
                if str(exc)=="stale":return send("409 Conflict")
                raise
            return send(body={"ok":True})
        if re.fullmatch(r"/export/\d+",path):
            rev=parse_qs(e.get("QUERY_STRING","")).get("rev",["0"])[0]
            result=package(int(path.split("/")[-1]),int(rev))
            if not result:
                return send("409 Conflict","Версия изменилась. Откройте материал заново.".encode(),"text/plain; charset=utf-8")
            n,f=result
            headers.append(("Content-Disposition",'attachment; filename="post-'+path[8:]+'.zip"'))
            return send(body=FileWrapper(f,65536),mime="application/zip",size=n)
        if delivery or re.fullmatch(r"/media/[0-9a-f]{32}\.(?:jpg|mp4)",path):
            file=MEDIA/path.split("/")[-1]
            n=file.stat().st_size
            a,b=0,n-1
            r=re.fullmatch(r"bytes=(\d+)-(\d*)",e.get("HTTP_RANGE",""))
            headers.append(("Accept-Ranges","bytes"))
            if r:
                a=int(r[1]);b=min(int(r[2] or b),b)
                if a>b:return send("416 Range Not Satisfiable")
                headers.append(("Content-Range",f"bytes {a}-{b}/{n}"))
            def stream():
                with file.open("rb") as f:
                    f.seek(a)
                    left=b-a+1
                    while left:
                        block=f.read(min(65536,left))
                        if not block:break
                        yield block
                        left-=len(block)
            return send("206 Partial Content" if r else "200 OK",stream(),"video/mp4" if file.suffix==".mp4" else "image/jpeg",b-a+1)
        return send("404 Not Found")
    except (ValueError,TypeError,KeyError,IndexError):return send("400 Bad Request")
    except FileNotFoundError:return send("404 Not Found")
    except Exception as exc:
        print(type(exc).__name__,flush=True)
        return send("500 Internal Server Error")

if __name__=="__main__":
    if len(env("HUB_PASSWORD",""))<16:raise SystemExit("Set HUB_PASSWORD (16+ characters)")
    connectors.load()
    j.start()
    study.start()
    threading.Thread(target=j.loop,args=(probe,60),daemon=True).start()
    try:from waitress import serve
    except ImportError:
        from wsgiref.simple_server import make_server
        make_server("127.0.0.1",8787,app).serve_forever()
    else:serve(app,host="0.0.0.0",port=8787,threads=8,max_request_body_size=950000)
