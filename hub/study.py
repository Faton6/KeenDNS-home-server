"""Course generation, spaced review and phone reminders for the single-user hub."""
import os, json, time, secrets, threading, base64, re
from datetime import timedelta
from urllib.parse import urlparse
import requests, urllib.error, hashlib
from coursekit import text,validate,outline,lesson
import jobs as j
import connections

env=os.getenv

STEPS=(1,3,7,14,30)
def today():
    return j.now().date().isoformat()

def init():
    with j.db() as c:
        c.executescript("""
        CREATE TABLE IF NOT EXISTS courses(
          id INTEGER PRIMARY KEY AUTOINCREMENT, title TEXT, brief TEXT, total INTEGER,
          plan TEXT DEFAULT '[]', status TEXT DEFAULT 'queued', error TEXT DEFAULT '',
          archived INTEGER DEFAULT 0, request_id TEXT UNIQUE, created REAL);
        CREATE TABLE IF NOT EXISTS lessons(
          cid INTEGER, idx INTEGER, content TEXT, answers TEXT DEFAULT '[]',
          round INTEGER DEFAULT 0, level INTEGER DEFAULT 0, due TEXT, passed INTEGER DEFAULT 0,
          PRIMARY KEY(cid,idx));
        CREATE TABLE IF NOT EXISTS attempts(
          cid INTEGER, idx INTEGER, day TEXT, score INTEGER, total INTEGER, answers TEXT);
        UPDATE courses SET status='queued' WHERE status='running';
        """)

def create(req):
    title=text(req["title"],160)
    brief=text(req.get("brief") or title,16000)
    count=int(req.get("count",6))
    if not 2<=count<=16:raise ValueError("count")
    key="course-"+text(req["request_id"],100)
    with j.db() as c:
        prev=c.execute("SELECT id FROM courses WHERE request_id=?",(key,)).fetchone()
        if prev:return {"id":prev[0]}
        if not env("DEEPSEEK_API_KEY"):return {"error":"Добавьте ключ DeepSeek в настройках Студии."}
        if c.execute("SELECT count(*) FROM courses WHERE created>?",(time.time()-86400,)).fetchone()[0]>=10:
            return {"error":"Достигнут лимит в 10 курсов за сутки."}
        cur=c.execute("INSERT INTO courses(title,brief,total,request_id,created) VALUES(?,?,?,?,?)",
                      (title,brief,count,key,time.time()))
        return {"id":cur.lastrowid}

def generate():
    with j.db() as c:
        row=c.execute("SELECT * FROM courses WHERE status='queued' AND archived=0 ORDER BY id LIMIT 1").fetchone()
        if not row:return
        cid=row["id"]
        c.execute("UPDATE courses SET status='running' WHERE id=?",(cid,))
        done=c.execute("SELECT count(*) FROM lessons WHERE cid=?",(cid,)).fetchone()[0]
    try:
        plan=json.loads(row["plan"]) or outline(row)
        with j.db() as c:c.execute("UPDATE courses SET plan=? WHERE id=?",(j.dump(plan),cid))
        for idx in range(done,len(plan)):
            with j.db() as c:
                if c.execute("SELECT archived FROM courses WHERE id=?",(cid,)).fetchone()[0]:
                    c.execute("UPDATE courses SET status='queued' WHERE id=?",(cid,))
                    return
            content=lesson(row,[dict(title=x["title"],goal=x["goal"]) for x in plan],idx)
            with j.db() as c:
                c.execute("INSERT INTO lessons(cid,idx,content) VALUES(?,?,?)",(cid,idx,j.dump(content)))
                snapshot=json.loads(c.execute("SELECT plan FROM courses WHERE id=?",(cid,)).fetchone()[0])
                snapshot[idx]["terms"]=content.get("terms",[])
                c.execute("UPDATE courses SET plan=? WHERE id=?",(j.dump(snapshot),cid))
        with j.db() as c:c.execute("UPDATE courses SET status='ready',brief='' WHERE id=?",(cid,))
    except Exception as exc:
        error="Проверьте доступ к DeepSeek и формат ответа."
        if isinstance(exc,urllib.error.HTTPError):error=f"DeepSeek HTTP {exc.code}. Проверьте ключ, баланс и модель."
        elif isinstance(exc,TimeoutError):error="DeepSeek не ответил вовремя."
        with j.db() as c:c.execute("UPDATE courses SET status='failed',error=? WHERE id=?",(error,cid))
        return
    j.notify("Курс готов · "+row["title"])

def catalog(c):
    result=[]
    for r in c.execute("SELECT id,title,total,status,error,archived,plan FROM courses ORDER BY id DESC"):
        course=dict(r)
        plan=json.loads(course.pop("plan"))
        for i,s in enumerate(plan):
            s.update(idx=i,ready=False,passed=False)
        for l in c.execute("SELECT idx,passed,due,level,round,answers FROM lessons WHERE cid=?",(r["id"],)):
            s=plan[l["idx"]]
            s.update(ready=True,labDone=j.setting(c,"lab:%d:%d"%(r["id"],l["idx"]),{}).get("solved",False),passed=bool(l["passed"]),due=l["due"],attempts=l["round"],
                review=bool(l["due"] and l["due"]<=today()),answered=len(json.loads(l["answers"])))
        course.update(lessons=plan,done=sum(s["passed"] for s in plan),ready=sum(s["ready"] for s in plan))
        result.append(course)
    return result

def summary(c):
    courses=[r for r in catalog(c) if not r["archived"]]
    due=sum(s.get("review",False) for r in courses for s in r["lessons"])
    new=sum(s["ready"] and not s["passed"] and not s.get("review") for r in courses for s in r["lessons"])
    return dict(due=due,new=new,active=len(courses),building=sum(r["status"] in ("queued","running") for r in courses))

def list_all(c):
    history=[dict(r) for r in c.execute("SELECT day,score,total,cid,idx FROM attempts ORDER BY rowid DESC LIMIT 20")]
    return dict(courses=catalog(c),history=history,clock=j.setting(c,"studyClock","19:00"),
        telegram=all(connections.alerts()),key=bool(env("DEEPSEEK_API_KEY")),
        push=bool(env("PUSH_CONTACT")),zone=env("TZ","Europe/Istanbul"),today=today(),
        sent=j.setting(c,"studyNotice",""),sync=j.setting(c,"courseSync","") if env("COURSE_REPO") else "")

def graded(quiz,answers):
    return [dict(question=q["question"],choice=q["options"][a],correct=q["options"][q["answer"]],
                 ok=a==q["answer"],why=q["why"]) for q,a in zip(quiz,answers)]

def handle(req):
    op=req["op"]
    if op=="import":return ingest(req["bundle"])
    if op=="demo":return demo()
    if op=="create":return create(req)
    if op=="publicKey":return {"key":push_key()}
    with j.db() as c:
        if op=="catalog":return list_all(c)
        if op=="clock":
            value=req["value"]
            if value and not re.fullmatch(r"(?:[01]\d|2[0-3]):[0-5]\d",value):raise ValueError()
            j.put(c,"studyClock",value)
            return {"ok":True}
        if op in ("subscribe","unsubscribe"):
            sub=req["subscription"]
            endpoint=text(sub["endpoint"],2500)
            url=urlparse(endpoint)
            if url.scheme!="https" or url.hostname not in ("fcm.googleapis.com","updates.push.services.mozilla.com","web.push.apple.com","push.services.mozilla.com") or url.port or url.username:raise ValueError()
            subs=[s for s in j.setting(c,"devices",[]) if s["endpoint"]!=endpoint]
            if op=="subscribe":
                if not env("PUSH_CONTACT"):raise ValueError()
                keys={k:text(sub["keys"][k],300) for k in ("auth","p256dh")}
                subs.append(dict(endpoint=endpoint,keys=keys))
            j.put(c,"devices",subs[-6:])
            return {"ok":True}
        cid=int(req["id"])
        course=c.execute("SELECT * FROM courses WHERE id=?",(cid,)).fetchone()
        if not course:raise ValueError()
        if op=="archive":
            c.execute("UPDATE courses SET archived=1-archived WHERE id=?",(cid,))
            return {"ok":True}
        if op=="retry" and course["status"]=="failed":
            c.execute("UPDATE courses SET status='queued',error='' WHERE id=?",(cid,))
            return {"ok":True}
        idx=int(req["idx"])
        row=c.execute("SELECT * FROM lessons WHERE cid=? AND idx=?",(cid,idx)).fetchone()
        if not row:raise ValueError()
        content=json.loads(row["content"])
        quiz=content.pop("quiz")
        answers=json.loads(row["answers"])
        key=f"lab:{cid}:{idx}"
        if op=="lab" and not course["archived"]:
            from coursekit import simulate
            result=simulate(content["lab"],req["picks"])
            record=j.setting(c,key,{})
            record.update(picks=req["picks"],tries=record.get("tries",0)+1,
                          solved=result["passed"] or record.get("solved",False))
            j.put(c,key,record)
            return dict(result,**record)
        if op=="read":
            if "lab" in content:content["record"]=j.setting(c,key,{})
            public=[dict(question=q["question"],options=q["options"]) for q in quiz]
            return dict(content,quiz=public,answers=graded(quiz,answers),turn=row["round"])
        if op!="answer" or course["archived"] or req["turn"]!=row["round"] or req["index"]!=len(answers):
            return {"error":"Прогресс изменился. Откройте урок заново."}
        answer=req["answer"]
        if type(answer)!=int or answer not in range(4):raise ValueError()
        answers.append(answer)
        result=graded(quiz,answers)
        if len(answers)<len(quiz):
            c.execute("UPDATE lessons SET answers=? WHERE cid=? AND idx=?",(j.dump(answers),cid,idx))
            return dict(answers=result)
        score=sum(q["ok"] for q in result)
        passed=score>=3
        level=row["level"]
        if not passed:level=0
        elif not row["due"] or row["due"]<=today():level=min(len(STEPS),level+1)
        due=((j.now().date()+timedelta(days=STEPS[level-1])).isoformat() if level and passed else today())
        if passed and row["due"] and row["due"]>today():due=row["due"]
        c.execute("INSERT INTO attempts VALUES(?,?,?,?,?,?)",(cid,idx,today(),score,len(quiz),j.dump(answers)))
        c.execute("UPDATE lessons SET round=round+1,answers='[]',level=?,due=?,passed=max(passed,?) WHERE cid=? AND idx=?",
                  (level,due,int(passed),cid,idx))
        return dict(answers=result,score=score,passed=passed,due=due)

key_guard=threading.Lock()
def push_key():
    from cryptography.hazmat.primitives import serialization as ser
    from cryptography.hazmat.primitives.asymmetric import ec
    path=j.DATA/"push.pem"
    with key_guard:
        if not path.exists():
            key=ec.generate_private_key(ec.SECP256R1())
            with path.open("xb") as f:
                f.write(key.private_bytes(ser.Encoding.PEM,ser.PrivateFormat.PKCS8,ser.NoEncryption()))
        key=ser.load_pem_private_key(path.read_bytes(),password=None)
    raw=key.public_key().public_bytes(ser.Encoding.X962,ser.PublicFormat.UncompressedPoint)
    return base64.urlsafe_b64encode(raw).decode().rstrip("=")

def remind():
    with j.db() as c:
        clock=j.setting(c,"studyClock","19:00")
        if not clock or j.now().strftime("%H:%M")<clock or j.setting(c,"studyNotice","")==today():return
        counts=summary(c)
        if not (counts["new"] or counts["due"]):return
        if not counts["due"] and c.execute("SELECT 1 FROM attempts WHERE day=?",(today(),)).fetchone():return
        devices=j.setting(c,"devices",[])
        if not devices and not all(connections.alerts()):return
        j.put(c,"studyNotice",today())
    msg=f'Время для занятия. Повторить уроков — {counts["due"]}, новых — {counts["new"]}.'
    j.notify(msg)
    for sub in devices:
        if not env("PUSH_CONTACT"):break
        try:
            from pywebpush import webpush
            webpush(subscription_info=sub,data=msg,vapid_private_key=str(j.DATA/"push.pem"),
                    vapid_claims={"sub":env("PUSH_CONTACT")},ttl=3600,timeout=12)
        except Exception as exc:
            if getattr(getattr(exc,"response",None),"status_code",0) in (404,410):
                with j.db() as c:j.put(c,"devices",[s for s in j.setting(c,"devices",[]) if s!=sub])
            print("push",type(exc).__name__,flush=True)

def start():
    for fn,delay in [(generate,5),(remind,60),(sync,300)]:
        threading.Thread(target=j.loop,args=(fn,delay),daemon=True).start()

def demo():
    samples=[
        ("Как читать метрики детектора","Отличать полноту от точности положительных прогнозов.",
         "Представьте фильтр, который отправляет подозрительные события аналитику. Полнота (recall) показывает, какую долю всех реальных инцидентов нашли. В знаменателе все подтверждённые инциденты, включая пропущенные.\n\nТочность положительных прогнозов (precision) показывает, какая доля предупреждений подтвердилась. В знаменателе все предупреждения. Чем она ниже, тем больше времени команда тратит на ложные тревоги.",
         "За неделю было 20 инцидентов. Фильтр нашёл 15 и поднял ещё 45 ложных тревог. Полнота 15/20 = 75%. Из 60 предупреждений подтвердились 15, поэтому precision = 25%.",
         "Из 40 инцидентов нашли 32. В очереди 80 предупреждений. Каковы обе метрики?",
         "Полнота 32/40 = 80%. Precision 32/80 = 40%. Оставшиеся 48 предупреждений ложные.",
         [("Что стоит в знаменателе recall?",["Все события","Все инциденты","Все предупреждения","Только пропуски"],1,"Полнота считает найденные инциденты среди всех реальных."),
          ("Из 50 предупреждений подтвердились 10. Чему равен precision?",["20%","50%","10%","80%"],0,"10 / 50 = 0,2."),
          ("Найдено 9 из 12 инцидентов. Какова полнота?",["25%","90%","75%","100%"],2,"9 / 12 = 0,75."),
          ("Число верных тревог и число инцидентов прежние. Ложных тревог стало больше. Что снизилось?",["Полнота","Число пропусков","Число предупреждений","Precision"],3,"Знаменатель precision вырос, числитель остался прежним.")]),
        ("Выбор порога при ограниченной очереди","Обосновать выбор режима работы на собеседовании.",
         "Модель может присваивать каждому событию оценку риска. Аналитик получает только события с оценкой не ниже порога. Если на неизменной выборке снизить порог, к очереди добавятся события. Полнота не уменьшится, но нагрузка может вырасти.\n\nНа интервью уточните две вещи. Сколько предупреждений команда может проверить за день? Какова цена пропуска? Сравнивайте режимы на одной и той же выборке, отдельно от данных для настройки порога.",
         "При пороге 0,8 команда получает 40 предупреждений и находит 12 инцидентов. При 0,6 получает 90 и находит 16. Дополнительные 50 проверок дают четыре новых находки. При лимите 60 проверок второй режим превышает бюджет.",
         "Можно проверить 100 событий в день. Режим А даёт 95 тревог и 20 находок. Б даёт 130 тревог и 24 находки. Что предложите?",
         "А укладывается в бюджет. Для Б нужно оценить результаты среди первых 100 тревог по приоритету. Нельзя считать все 24 находки доступными команде.",
         [("Риск 0,72, порог 0,70. Событие попадёт в очередь?",["Нет","Да","Только ночью","Нужна метка класса"],1,"Оценка не ниже порога."),
          ("Что произойдёт при снижении порога на тех же оценках?",["Очередь не уменьшится","Нагрузка всегда упадёт","Полнота упадёт","Precision станет 100%"],0,"Все ранее прошедшие события останутся в очереди."),
          ("Очередь выросла с 40 до 90, находки с 12 до 16. Сколько дополнительных проверок на одну новую находку?",["4","50","12,5","5,625"],2,"Разделите прирост нагрузки 50 на прирост находок 4."),
          ("Как проверить выбранный порог?",["На самых лёгких примерах","Только по числу тревог","На данных настройки","На независимой выборке"],3,"Независимая выборка помогает увидеть, переносится ли решение на новые данные.")])]
    extras=[
        dict(
            walk=[
                ["Определите знаменатель","Recall считают среди всех подтверждённых инцидентов, precision — среди всех предупреждений.","Сначала выпишите оба множества: 20 инцидентов и 60 предупреждений — разные базы.","Если делить оба показателя на 20 инцидентов, precision завышается до 75%, а ложные тревоги исчезают из расчёта."],
                ["Посчитайте полноту","Найдено 15 из 20 инцидентов: recall = 15 / 20 = 75%.","Проверьте, что пропущенные 5 инцидентов входят в знаменатель.","Если делить на 60 предупреждений, выйдет 25% и полнота будет недооценена."],
                ["Посчитайте precision","Подтвердились 15 из 60 предупреждений: precision = 25%.","Проверьте, что 45 ложных тревог входят в знаменатель.","Если делить на 20 инцидентов, выйдет 75% — команда переоценит качество фильтра."],
                ["Сверьте режимы на одной выборке","Меняйте порог при фиксированных данных и отдельно проверяйте результат на независимой выборке.","Сравнение на данных настройки порога завышает ожидаемый эффект.","Если переносить выводы с настройки на боевые данные, прирост полноты может оказаться случайным."],
            ],
            terms=[
                ["Recall","Полнота (recall)","Доля найденных инцидентов среди всех реальных: 15 из 20 = 75%."],
                ["Precision","Точность положительных прогнозов","Доля подтвердившихся предупреждений: 15 из 60 = 25%."],
                ["False positive","Ложная тревога","Предупреждение без подтверждённого инцидента: 45 из 60 в примере."],
                ["Threshold","Порог риска","Оценка, ниже которой событие не попадает в очередь аналитика."],
            ],
            readings=[
                ["Google","Classification: Precision and Recall","ML Crash Course","Как формально определяются метрики и почему важен знаменатель.","https://developers.google.com/machine-learning/crash-course/classification/precision-and-recall"],
                ["scikit-learn","Precision-Recall","User Guide","Связь метрик, кривая precision-recall и выбор порога.","https://scikit-learn.org/stable/modules/model_evaluation.html#precision-recall-f-measure-metrics"],
            ],
        ),
        dict(
            walk=[
                ["Зафиксируйте бюджет проверок","Команда может проверить 100 событий в день — это ограничение очереди.","Порог выбирают под бюджет проверок, а не наоборот.","Если игнорировать бюджет, находки «на бумаге» некому будет проверить."],
                ["Сравните режимы на одних данных","Порог 0,8: 40 предупреждений и 12 инцидентов; порог 0,6: 90 и 16.","Прирост: +50 проверок ради +4 находок.","Если сравнивать на разных выборках, прирост может оказаться эффектом данных."],
                ["Оцените предельную полезность","При лимите 60 проверок режим Б (90 тревог) отдаст только первые 60 по приоритету.","Нельзя считать все 24 находки доступными команде.","Если считать все 24, режим Б выглядит выгоднее, хотя часть находок вне бюджета."],
                ["Проверьте на независимой выборке","Порог, выбранный на настройке, проверяют на новых данных.","Отдельная выборка показывает, переносится ли решение на новые данные.","Проверка на данных настройки даёт оптимистичную оценку."],
            ],
            terms=[
                ["Очередь","Ограниченная очередь аналитика","Множество предупреждений, которые команда реально может проверить."],
                ["Бюджет проверок","Дневной лимит проверок","В примере — 100 событий в день для режима А."],
                ["Threshold","Порог риска","Снижение порога расширяет очередь, но не уменьшает полноту."],
                ["Holdout","Независимая выборка","Данные, не участвовавшие в настройке порога."],
            ],
            readings=[
                ["scikit-learn","Tuning the decision threshold for class prediction","User Guide","Практические рекомендации по выбору порога и оценке на независимых данных.","https://scikit-learn.org/stable/modules/classification_threshold.html"],
                ["Google","Classification: ROC and AUC","ML Crash Course","Как сравнивать пороги и режимы по кривой ROC.","https://developers.google.com/machine-learning/crash-course/classification/roc-and-auc"],
            ],
        ),
    ]
    with j.db() as c:
        existing=c.execute("SELECT id FROM courses WHERE request_id='demo'").fetchone()
        if existing:
            cid=existing[0]
            fresh=c.execute("SELECT count(*) FROM lessons WHERE cid=? AND content LIKE ?",(cid,'%"terms"%')).fetchone()[0]==len(samples)
            if fresh:
                c.execute("UPDATE courses SET archived=0 WHERE id=?",(cid,))
                return {"id":cid}
            c.execute("DELETE FROM attempts WHERE cid=?",(cid,))
            c.execute("DELETE FROM lessons WHERE cid=?",(cid,))
            c.execute("DELETE FROM courses WHERE id=?",(cid,))
        plan=[dict(title=s[0],goal=s[1]) for s in samples]
        cid=c.execute("INSERT INTO courses(title,brief,total,plan,status,request_id,created) VALUES(?,?,?,?,?,?,?)",
             ("Собеседование · Оценка детектора","",2,j.dump(plan),"ready","demo",0)).lastrowid
        for idx,(_,_,t,e,p,s,q) in enumerate(samples):
            data=validate(dict(theory=t,example=e,practice=p,solution=s,quiz=[
                dict(question=a,options=b,answer=d,why=f) for a,b,d,f in q],**extras[idx]))
            c.execute("INSERT INTO lessons(cid,idx,content) VALUES(?,?,?)",(cid,idx,j.dump(data)))
        return {"id":cid}

def ingest(payload):
    from coursekit import bundle
    data=bundle(payload)
    slug=data["slug"]
    digest=hashlib.sha256(j.dump(data).encode()).hexdigest()
    key="bundle-"+digest
    with j.db() as c:
        found=c.execute("SELECT id FROM courses WHERE request_id=?",(key,)).fetchone()
        if found:return {"id":found[0],"new":False}
        old=j.setting(c,"source:"+slug,None)
        plan=[dict(title=s["title"],goal=s["goal"],terms=s.get("terms",[])) for s in data["lessons"]]
        cid=c.execute("INSERT INTO courses(title,brief,total,plan,status,request_id,created) VALUES(?,?,?,?,?,?,?)",
             (data["title"],"",len(plan),j.dump(plan),"ready",key,time.time())).lastrowid
        if old:c.execute("UPDATE courses SET archived=1 WHERE id=?",(old,))
        for idx,u in enumerate(data["lessons"]):
            content=j.dump(validate(u))
            previous=c.execute("SELECT * FROM lessons WHERE cid=? AND content=?",(old,content)).fetchone()
            if previous:
                saved=j.setting(c,"lab:%d:%d"%(old,previous["idx"]),None)
                if saved:j.put(c,f"lab:{cid}:{idx}",saved)
                c.execute("INSERT INTO lessons VALUES(?,?,?,?,?,?,?,?)",(cid,idx,content,previous["answers"],
                          previous["round"],previous["level"],previous["due"],previous["passed"]))
            else:c.execute("INSERT INTO lessons(cid,idx,content) VALUES(?,?,?)",(cid,idx,content))
        j.put(c,"source:"+slug,cid)
    return {"id":cid,"new":True}

def sync():
    from coursekit import repository
    name=env("COURSE_REPO")
    if not name:return
    try:
        base=repository(name)
        def get(suffix):
            r=requests.get(base+suffix,headers={"Authorization":"Bearer "+env("COURSE_READ_TOKEN",""),
                "Accept":"application/vnd.github+json"},timeout=30,allow_redirects=False)
            if r.status_code!=200:raise ValueError("HTTP "+str(r.status_code))
            return r.json()
        if get("")["private"] is not True:raise ValueError("private")
        items=get("/contents/courses")
        errors=0
        for item in items:
            if item.get("type")!="file" or not re.fullmatch(r"[a-z0-9][a-z0-9-]{0,63}\.json",item["name"]):continue
            try:
                key="blob:"+name+"/"+item["name"]
                with j.db() as c:
                    if j.setting(c,key,None)==item["sha"]:continue
                if item["size"]>950000 or not re.fullmatch("[a-f0-9]{40,64}",item["sha"]):raise ValueError()
                blob=get("/git/blobs/"+item["sha"])
                data=json.loads(base64.b64decode(blob["content"]))
                if data["slug"]+".json"!=item["name"]:raise ValueError()
                result=ingest(data)
                with j.db() as c:j.put(c,key,item["sha"])
                if result["new"]:j.notify("Готов новый курс · "+data["title"])
            except Exception:errors+=1
        status=f"Не удалось импортировать файлов: {errors}" if errors else "Синхронизировано"
    except Exception:status="Проверьте доступ к приватному репозиторию и папку courses"
    with j.db() as c:j.put(c,"courseSync",status+" · "+j.now().strftime("%d.%m %H:%M"))
