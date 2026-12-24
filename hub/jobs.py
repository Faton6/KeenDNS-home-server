from sources import *
from publish import publish,notify,configured,telegram,publication_bot
import sqlite3,threading,contextlib
from zoneinfo import ZoneInfo
try: TZ=ZoneInfo(env("TZ","Europe/Istanbul"))
except Exception: TZ=timezone(timedelta(hours=3))
def now():return datetime.now(TZ)
def dump(x):return json.dumps(x,ensure_ascii=False)
@contextlib.contextmanager
def db(*, read_only=False):
    conn=sqlite3.connect(DATA/"hub.sqlite",timeout=10)
    conn.row_factory=sqlite3.Row
    try:
        with conn:
            conn.execute("begin" if read_only else "begin immediate")
            yield conn
    finally:conn.close()

def init():
    import study
    study.init()
    with db() as c:
        c.executescript("""
        create table if not exists posts(id integer primary key, kind text, state text, rev integer, data text, due real, targets text, context text);
        create table if not exists jobs(id integer primary key, kind text, note text, status text, stamp text unique);
        create table if not exists settings(name text primary key,val text);
        update jobs set status='Прервано при перезапуске' where status='running';
        update posts set state='unknown',rev=rev+1 where state='sending';
        """)
        if not c.execute("select 1 from posts").fetchone():
            add(c,"research",research("/first",[]))
def add(c,kind,data):
    c.execute("insert into posts(kind,state,rev,data,targets) values(?,'review',1,?,'{}')",(kind,dump(data)))
def setting(c,name,default):
    r=c.execute("select val from settings where name=?",(name,)).fetchone()
    return json.loads(r[0]) if r else default
def put(c,name,val):
    c.execute("insert or replace into settings values(?,?)",(name,dump(val)))
def enqueue(c,kind,note="",stamp=None):
    if kind not in ("research","media"):raise ValueError()
    if stamp is None:
        duplicate=c.execute("""select 1 from jobs where kind=? and status in ('queued','running')
            and (kind='media' or note=?)""",(kind,note[:7000])).fetchone()
        if duplicate:return
    c.execute("insert or ignore into jobs(kind,note,status,stamp) values(?,?,'queued',?)",(kind,note[:7000],stamp))
def context():
    return hashlib.sha256(dump([publication_bot() if k=="TG_BOT" else env(k) for k in ("LIVE","TG_BOT","TG_CHANNEL","X_TOKEN","LI_TOKEN","LI_PERSON","IG_TOKEN","IG_ACCOUNT","PUBLIC_URL")]).encode()).hexdigest()

def action(req):
    op=req["action"]
    with db() as c:
        if op=="generate":
            enqueue(c,req["kind"],req.get("note","").strip())
            return
        if op=="retry":
            j=c.execute("select * from jobs where id=?",(req["id"],)).fetchone()
            if not j or j["status"] in ("running","queued","done"):raise ValueError()
            enqueue(c,j["kind"],"" if j["kind"]=="media" else j["note"])
            return
        if op=="slot":
            kind=req["kind"]
            slot=req["slot"]
            if kind not in ("research","media") or not isinstance(slot,list) or len(slot)!=2:raise ValueError()
            day,hour=slot
            if type(day)!=int or type(hour)!=int or day not in range(8) or hour not in range(24):raise ValueError()
            if setting(c,kind,[1,10] if kind=="research" else [7,18])!=req["previous"]:raise ValueError("stale")
            put(c,kind,slot)
            return
        if op=="settings":
            for k in ("research","media"):
                day,hour=map(int,req[k])
                if day not in range(8) or hour not in range(24):raise ValueError()
                put(c,k,[day,hour])
            links=req["links"]
            if len(links)>50:raise ValueError()
            for name,url in links:
                if not re.fullmatch(r"https?://[^\s]+",url) or not name.strip():raise ValueError()
            put(c,"links",links)
            return
        p=c.execute("select * from posts where id=? and rev=?",(req["id"],req["rev"])).fetchone()
        if not p:raise ValueError("stale")
        data=json.loads(p["data"])
        state=p["state"]
        targets={}
        due=None
        if op=="cancel" and state=="scheduled":state="review"
        elif op=="restore" and state=="rejected":state="review"
        elif op=="reject" and state=="review":state="rejected"
        elif op=="resolve" and state=="unknown":
            targets=json.loads(p["targets"])
            state="checked"
        elif op=="exported" and state=="review":state="exported"
        elif op in ("save","approve") and state=="review":
            keys=["ig"] if p["kind"]=="media" else ["tg","x","li"]
            for key in keys:
                value=req["copy"][key].strip()
                if not 0<len(value)<={"tg":4096,"x":280,"li":3000,"ig":2200}[key]:raise ValueError(key)
                data[key]=value
            if "ig" in keys:
                files=req["files"]
                if not files or len(files)!=len(set(files)) or not set(files)<=set(data["files"]):raise ValueError()
                data["files"]=files
            if op=="approve":
                targets=dict.fromkeys(req["targets"],"pending")
                if not targets or not set(targets)<=set(keys):raise ValueError()
                if "ig" in targets and not configured()["ig"]:raise ValueError("personal")
                if env("LIVE")=="1" and not all(configured()[k] for k in targets):raise ValueError("credentials")
                due=float(req.get("due") or time.time())
                if not time.time()-120<due<time.time()+31536000:raise ValueError("date")
                state="scheduled"
        else:raise ValueError("state")
        c.execute("update posts set data=?,state=?,targets=?,due=?,context=?,rev=rev+1 where id=?",
                  (dump(data),state,dump(targets),due,context(),p["id"]))

def dispatch():
    with db() as c:
        p=c.execute("select * from posts where state='scheduled' and due<=? order by due limit 1",(time.time(),)).fetchone()
        if not p:return
        if p["context"]!=context() or time.time()-p["due"]>1800:
            c.execute("update posts set state='review',targets='{}',due=null,rev=rev+1 where id=?",(p["id"],))
            return
        c.execute("update posts set state='sending',rev=rev+1 where id=?",(p["id"],))
    targets=json.loads(p["targets"])
    live=env("LIVE")=="1"
    for k in targets:
        try: targets[k]="ok "+str(publish(k,json.loads(p["data"]))) if live else "test"
        except Exception: targets[k]="unknown"
        with db() as c:c.execute("update posts set targets=? where id=?",(dump(targets),p["id"]))
    state="unknown" if "unknown" in targets.values() else ("posted" if live else "test")
    with db() as c:
        c.execute("update posts set state=?,rev=rev+1 where id=?",(state,p["id"]))
    notify(f"Выпуск {p['id']} · {state} · {dump(targets)}")

def generate():
    with db() as c:
        for kind,default in [("research",[1,10]),("media",[7,18])]:
            day,hour=setting(c,kind,default)
            dt=now()
            if day==dt.isoweekday() and dt.hour>=hour:enqueue(c,kind,stamp=f"{kind}-{dt.date()}")
        job=c.execute("select * from jobs where status='queued' order by id limit 1").fetchone()
        if not job:return
        c.execute("update jobs set status='running' where id=?",(job["id"],))
        archive=[json.loads(r[0]) for r in c.execute("select data from posts order by id")]
    status="done"
    kind=job["kind"]
    try:
        if kind=="research":
            d=research(job["note"],[p.get("source") or p["title"] for p in archive])
            with db() as c:add(c,kind,d)
        else:
            def progress(note):
                with db() as c:c.execute("update jobs set note=? where id=?",(note,job["id"]))
            progress("Чтение ленты Immich")
            choices=candidates({a for p in archive for a in p.get("assets",[])},progress)
            if not choices:status="Нет новых подходящих кадров"
            completed=0
            for position,(day,video,items) in enumerate(choices,1):
                progress(f"Обработка подборки {position} из {len(choices)}")
                try:
                    d=assemble(day,video,items)
                    with db() as c:add(c,kind,d)
                    completed+=1
                except Exception as exc:
                    reasons={"download":"Проверьте доступ к оригиналам Immich","size":"Файл больше 600 МБ","empty":"Пустой результат FFmpeg"}
                    status=reasons.get(str(exc),"Сбой обработки медиа · "+type(exc).__name__)
            if 0 < completed < len(choices):
                status=f"Готово {completed} из {len(choices)} · {status}"
    except Exception as e:
        status=("Проверьте Hermes и источник" if kind=="research" else "Проверьте Immich и ключ")+" · "+type(e).__name__
        if getattr(e,"response",None) is not None:status+=" HTTP "+str(e.response.status_code)
    with db() as c:c.execute("update jobs set status=? where id=?",(status,job["id"]))
    notify(("Черновики готовы" if status=="done" else status)+" · "+kind)

def bot():
    if not env("TG_OWNER") or not env("TG_BOT") or env("TG_BOT")==env("MANAGER_BOT"):return
    with db() as c:offset=setting(c,"offset",0)
    for u in telegram("getUpdates",offset=offset,timeout=0,allowed_updates=["message"]):
        m=u.get("message",{})
        text=m.get("text","").strip()
        private=m.get("chat",{}).get("type")=="private" and str(m.get("from",{}).get("id"))==env("TG_OWNER")
        with db() as c:
            put(c,"offset",u["update_id"]+1)
            if not private or not text or "forward_origin" in m:continue
            if text=="/media":enqueue(c,"media")
            elif text.startswith(("/paper ","/win ","/project ")):enqueue(c,"research",text)
            else:text=""
        notify("Запрос принят" if text else "Команды /paper тема, /project факт, /win событие, /media. Согласование в приложении.")

def loop(fn,delay):
    while True:
        try:fn()
        except Exception as e:print(fn.__name__,type(e).__name__,flush=True)
        time.sleep(delay)
def start():
    init()
    for fn,delay in [(dispatch,3),(generate,8),(bot,15)]:
        threading.Thread(target=loop,args=(fn,delay),daemon=True).start()
