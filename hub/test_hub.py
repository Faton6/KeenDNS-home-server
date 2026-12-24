import os, tempfile, json, io, unittest, zipfile, time
from unittest.mock import patch, Mock
from pathlib import Path
import sources, jobs, server, publish

class Studio(unittest.TestCase):
    def setUp(self):
        tmp=tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        root=Path(tmp.name)
        for mod in (jobs,server,sources):
            for key in ("DATA","MEDIA"):
                patcher=patch.object(mod,key,root)
                patcher.start()
                self.addCleanup(patcher.stop)
        env=patch.dict(os.environ,{"HUB_PASSWORD":"test-only-password-1234","LIVE":"0","IMMICH_KEY":"example","SCOPE":"timeline","IMMICH_ALBUM":"","TG_OWNER":"","TG_BOT":""})
        env.start()
        self.addCleanup(env.stop)
        jobs.init()
        with jobs.db() as c:
            for k in ["media","research"]:jobs.put(c,k,[0,0])
        self.example=server.state()["posts"][0]
        self.req=dict(id=1,rev=1,action="approve",copy=self.example["data"],targets=["tg"])
    def http(self,url,body=None,cookie="",header="1",auth=""):
        payload=json.dumps(body).encode()
        meta={}
        def begin(status,headers):meta.update(status=status,headers=dict(headers))
        result=server.app({"PATH_INFO":url.partition("?")[0],"QUERY_STRING":url.partition("?")[2],"REQUEST_METHOD":"POST" if body else "GET",
            "HTTP_X_HOME":header,"HTTP_COOKIE":cookie,"HTTP_AUTHORIZATION":auth,"CONTENT_TYPE":"application/json",
            "CONTENT_LENGTH":len(payload),"wsgi.input":io.BytesIO(payload)},begin)
        data=b"".join(result)
        if hasattr(result,"close"):result.close()
        return int(meta["status"][:3]),data,meta["headers"]
    def login(self):
        return self.http("/login",dict(password=os.environ["HUB_PASSWORD"]))[2]["Set-Cookie"].split(";")[0]
    def test_auth(self):
        self.assertEqual(self.http("/state")[0],401)
        sid=self.login()
        self.assertEqual(self.http("/state",cookie=sid)[0],200)
        self.assertEqual(self.http("/action",self.req,sid,"")[0],403)
        self.http("/logout",dict(ok=True),sid)
        self.assertEqual(self.http("/state",cookie=sid)[0],401)
    def test_service_token(self):
        token="s"*64
        with patch.dict(os.environ,{"STUDIO_SERVICE_TOKEN":token}):
            self.assertEqual(self.http("/state",auth="Bearer "+token)[0],200)
            self.assertEqual(self.http("/state",auth="Bearer "+"x"*64)[0],401)
            self.assertEqual(self.http("/state")[0],401)
            self.assertEqual(self.http("/action",self.req,auth="Bearer "+token)[0],403)
            self.assertEqual(self.http("/connections",dict(action="token",password="wrong",values={}),auth="Bearer "+token)[0],403)
            self.assertEqual(self.http("/study",dict(op="demo"),auth="Bearer "+token)[0],403)
            self.assertEqual(self.http("/export/1",auth="Bearer "+token)[0],403)
            self.assertEqual(self.http("/study",dict(op="catalog"),auth="Bearer "+token)[0],200)
            self.assertEqual(self.http("/action",dict(self.req,action="save"),auth="Bearer "+token)[0],200)
    def test_download(self):
        self.assertEqual(self.http("/export/1")[0],401)
        z=zipfile.ZipFile(io.BytesIO(self.http("/export/1?rev=1",cookie=self.login())[1]))
        self.assertEqual(set(z.namelist()),{"tg.txt","li.txt","x.txt"})
    def test_approval(self):
        with patch.object(jobs,"publish") as publish_mock:
            jobs.dispatch()
            jobs.action(self.req)
            jobs.dispatch()
            publish_mock.assert_not_called()
        self.assertEqual(server.state()["posts"][0]["state"],"test")
    def test_stale(self):
        jobs.action(dict(self.req,action="save"))
        with self.assertRaises(ValueError):jobs.action(self.req)
    def test_reject(self):
        jobs.action(dict(self.req,action="reject"))
        with self.assertRaises(ValueError):jobs.action(dict(self.req,rev=2))
    def test_cancel(self):
        jobs.action(self.req)
        jobs.action(dict(self.req,action="cancel",rev=2))
        jobs.dispatch()
        self.assertEqual(server.state()["posts"][0]["state"],"review")
    def test_context(self):
        jobs.action(self.req)
        os.environ["LIVE"]="1"
        jobs.dispatch()
        self.assertEqual(server.state()["posts"][0]["state"],"review")
    def test_uncertain(self):
        with patch.dict(os.environ,{"LIVE":"1","TG_BOT":"fake","TG_CHANNEL":"fake"}),patch.object(jobs,"publish",side_effect=TimeoutError) as send:
            jobs.action(self.req)
            jobs.dispatch()
            jobs.dispatch()
            send.assert_called_once()
            self.assertEqual(server.state()["posts"][0]["state"],"unknown")
    def test_timeline(self):
        a=dict(id="first",type="IMAGE",fileCreatedAt="2026-03-01T10:00:00Z",isFavorite=False)
        b=dict(a,id="second",type="VIDEO")
        first=Mock()
        first.json.return_value={"assets":{"items":[a,dict(a,id="private",visibility="locked"),dict(a,id="old",isArchived=True)],"nextPage":"2"}}
        second=Mock()
        second.json.return_value={"assets":{"items":[b],"nextPage":None}}
        with patch.object(sources,"immich",side_effect=[first,second]) as get:
            progress=[]
            items=sources.candidates(set(),progress.append)
            self.assertEqual(progress[-1],"Просмотрено в Immich · 4")
            self.assertEqual([x["id"] for _,_,g in items for x in g],["first","second"])
            self.assertNotIn("isFavorite",get.call_args.kwargs["json"])
    def test_immich_duration(self):
        for value in (3000,3500,0,2999,"00:00:02.500","00:00:03.100",None):
            video=dict(id="clip",type="VIDEO",fileCreatedAt="2026-03-01T10:00:00Z",duration=value)
            page=Mock()
            page.json.return_value={"assets":{"items":[video]}}
            with patch.object(sources,"immich",return_value=page):
                self.assertEqual(bool(sources.candidates(set())),value in (3000,3500,"00:00:03.100",None))
    def test_duplicate_sources(self):
        self.assertEqual(sources.paper_id("https://arxiv.org/pdf/2512.12345v2.pdf"),
                         sources.paper_id("https://arxiv.org/abs/2512.12345?ref=mail"))
        self.assertEqual(sources.paper_id("https://doi.org/10.0000/AbC"),
                         sources.paper_id("https://dx.doi.org/10.0000/abc"))
        self.assertNotEqual(sources.paper_id("https://arxiv.org/abs/2512.12345"),
                            sources.paper_id("https://arxiv.org/abs/2512.12346"))
    def test_job(self):
        with jobs.db() as c:jobs.enqueue(c,"research","/win demo")
        with patch.object(jobs,"research",return_value=self.example["data"]):
            jobs.generate()
            jobs.generate()
        self.assertEqual(len(server.state()["posts"]),2)
    def test_media_access(self):
        f="a"*32+".jpg"
        (server.MEDIA/f).write_bytes(b"test")
        with patch.dict(os.environ,{"LIVE":"1"}):
            exp=int(time.time())+50
            link="/delivery/"+str(exp)+"/"+publish.ticket(f,exp)+"/"+f
            self.assertEqual(self.http(link)[1],b"test")
            self.assertEqual(self.http(link.replace(f,"b"*32+".jpg"))[0],403)
            self.assertEqual(self.http("/media/"+f)[0],401)
    def test_skip_missing_source(self):
        with patch.dict(os.environ,{"HERMES_URL":"http://example"}),patch.object(sources,"model",return_value=json.dumps(dict(self.example["data"],source=""))):
            with self.assertRaises(ValueError):sources.research("",[])
    def test_media_changes(self):
        with jobs.db() as c:jobs.add(c,"media",dict(files=["a.jpg","b.jpg"],ig="photo"))
        req=dict(id=2,rev=1,action="save",files=["c.jpg"],copy={"ig":"caption"})
        with self.assertRaises(ValueError):jobs.action(req)
        jobs.action(dict(req,files=["b.jpg"]))
        self.assertEqual(server.state()["posts"][0]["data"]["files"],["b.jpg"])

    def test_revision_bound_export(self):
        sid=self.login()
        with jobs.db() as c:jobs.add(c,"media",dict(files=["a.jpg","b.jpg"],ig="old"))
        (server.MEDIA/"b.jpg").write_bytes(b"selected")
        jobs.action(dict(id=2,rev=1,action="save",files=["b.jpg"],copy={"ig":"new"}))
        for suffix in ("","?rev=1"):
            self.assertEqual(self.http("/export/2"+suffix,cookie=sid)[0],409)
        with zipfile.ZipFile(io.BytesIO(self.http("/export/2?rev=2",cookie=sid)[1])) as z:
            self.assertEqual(z.namelist(),["1.jpg","ig.txt"])
            self.assertEqual(z.read("ig.txt"),b"new")
            self.assertEqual(z.read("1.jpg"),b"selected")

    def test_search_before_limit(self):
        with jobs.db() as c:
            jobs.add(c,"media",dict(ig="Море",files=[]))
            for _ in range(13):jobs.add(c,"research",self.example["data"])
        self.assertEqual(server.state("section=media&q=море&page=5")["posts"][0]["id"],2)
        self.assertEqual(server.state("section=research&page=2")["total"],14)
        self.assertEqual(server.state("section=summary")["posts"],[])

    def test_partial_media(self):
        with jobs.db() as c:
            jobs.enqueue(c,"media")
            jobs.enqueue(c,"media")
        with patch.object(jobs,"candidates",return_value=[(1,False,[])]*2), \
             patch.object(jobs,"assemble",side_effect=[{"files":[]},ValueError("size")]), \
             patch.object(jobs,"notify"):
            jobs.generate()
        result=server.state()["jobs"]
        self.assertEqual(len(result),1)
        self.assertEqual(result[0]["status"],"Готово 1 из 2 · Файл больше 600 МБ")

    def test_conflict_and_active_counts(self):
        sid=self.login()
        with jobs.db() as c:
            for n in range(15):jobs.add(c,"media",dict(ig=str(n),files=[]))
        jobs.action(dict(action="reject",id=1,rev=1))
        self.assertEqual(self.http("/action",self.req,cookie=sid)[0],409)
        active=server.state("section=active&page=2")
        self.assertEqual(len(active["posts"]),3)
        self.assertEqual(active["counts"],dict(review=15,scheduled=0,media=15))
        self.assertEqual(server.state("section=archive")["total"],1)
