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
def probe():
    for name,url in [("Immich",env("IMMICH_URL","http://immich-server:2283")+"/api/server/ping"),
                     ("Nextcloud",env("CLOUD_CHECK","http://host.docker.internal:8081/status.php")),
                     ("Portainer",env("PORT_CHECK","http://host.docker.internal:9000/api/status"))]:
        try: checks[name]=requests.get(url,timeout=4,allow_redirects=False).status_code==200
        except Exception:checks[name]=False

def state():
    with j.db() as c:
        posts=[dict(r) for r in c.execute("select id,kind,state,rev,data,due,targets from posts order by id desc")]
        for p in posts:
            p["data"]=json.loads(p["data"])
            p["targets"]=json.loads(p["targets"])
        jobs=[dict(r) for r in c.execute("select id,kind,status,note from jobs order by id desc limit 20")]
        links=j.setting(c,"links",[[n,env(k,"http://localhost:"+port)] for n,k,port in [
            ("Immich","IMMICH_LINK","2283"),("Nextcloud","CLOUD_LINK","8081"),("Portainer","PORT_LINK","9000")]])
        return dict(study=study.summary(c),posts=posts,jobs=jobs,links=links,health=checks.copy(),live=env("LIVE")=="1",
                    configured=configured(),research=j.setting(c,"research",[1,10]),media=j.setting(c,"media",[7,18]),
                    integrations={k:bool(env(v)) for k,v in [("Hermes","HERMES_URL"),("Immich","IMMICH_KEY"),("Ollama","VISION_URL"),("Бот","TG_OWNER")]},
                    channels={"tg":env("TG_CHANNEL",""),"ig":env("IG_ACCOUNT",""),"li":env("LI_PERSON",""),"x":env("X_NAME","")},
                    zone=env("TZ","Europe/Istanbul"))

def package(pid):
    with j.db() as c:
        p=c.execute("select data from posts where id=?",(pid,)).fetchone()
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
        if path in ("/","/index.html","/ui.js","/ui.css","/icon.svg","/app.webmanifest","/study.js","/study.css","/sw.js"):
            file=ROOT/"web"/(path[1:] or "index.html")
            return send(body=file.read_bytes(),mime={".js":"application/javascript",".html":"text/html; charset=utf-8",
                ".css":"text/css",".svg":"image/svg+xml",".webmanifest":"application/manifest+json"}[file.suffix])
        if not env("HUB_PASSWORD") or len(env("HUB_PASSWORD"))<16:return send("503 Service Unavailable")
        cookies=SimpleCookie(e.get("HTTP_COOKIE",""))
        sid=cookies["hub"].value if "hub" in cookies else ""
        if method=="POST":
            if e.get("HTTP_X_HOME")!="1" or e.get("CONTENT_TYPE")!="application/json":return send("403 Forbidden")
            size=int(e.get("CONTENT_LENGTH") or "0")
            if not 0<size<(950000 if path in ("/agent/study","/study") else 100000):return send("400 Bad Request")
            req=json.loads(e["wsgi.input"].read(size))
            if path=="/agent/study":
                key=env("STUDY_AGENT_TOKEN","")
                if len(key)<32 or not hmac.compare_digest(e.get("HTTP_AUTHORIZATION","").encode(),("Bearer "+key).encode()):
                    return send("403 Forbidden")
                return send(body=study.ingest(req))
            if path=="/login":
                with guard:
                    failures[:]=[t for t in failures if t>time.time()-60]
                    if len(failures)>=10:return send("429 Too Many Requests")
                    if not hmac.compare_digest(str(req["password"]).encode(),env("HUB_PASSWORD").encode()):
                        failures.append(time.time())
                        return send("401 Unauthorized")
                    for key in list(sessions):
                        if sessions[key]<time.time():sessions.pop(key)
                    token=secrets.token_urlsafe(32)
                    sessions[token]=time.time()+43200
                headers.append(("Set-Cookie","hub="+token+"; Path=/; HttpOnly; SameSite=Strict; Max-Age=43200"+("; Secure" if env("PUBLIC_URL","").startswith("https://") else "")))
                return send(body={"ok":True})
        delivery=re.fullmatch(r"/delivery/(\d{10})/([0-9a-f]{64})/([0-9a-f]{32}\.(?:jpg|mp4))",path)
        if delivery:
            exp,mac,name=delivery.groups()
            if env("LIVE")!="1" or int(exp)<time.time() or not hmac.compare_digest(mac,ticket(name,exp)):return send("403 Forbidden")
        elif sessions.get(sid,0)<time.time():return send("401 Unauthorized")
        if path=="/logout" and method=="POST":
            sessions.pop(sid,None)
            return send(body={"ok":True})
        if path=="/study" and method=="POST":return send(body=study.handle(req))
        if path=="/state":return send(body=state())
        if path=="/action" and method=="POST":
            j.action(req)
            return send(body={"ok":True})
        if re.fullmatch(r"/export/\d+",path):
            n,f=package(int(path.split("/")[-1]))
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
    j.start()
    study.start()
    threading.Thread(target=j.loop,args=(probe,60),daemon=True).start()
    try:from waitress import serve
    except ImportError:
        from wsgiref.simple_server import make_server
        make_server("127.0.0.1",8787,app).serve_forever()
    else:serve(app,host="0.0.0.0",port=8787,threads=8,max_request_body_size=950000)
