import io, os, json, base64, unittest,tempfile
from unittest.mock import patch,Mock
from pathlib import Path
import study,server,jobs,coursekit

class Learning(unittest.TestCase):
    def setUp(self):
        tmp=tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        for obj in [patch.object(jobs,"DATA",Path(tmp.name)),
                    patch.dict(os.environ,dict(DEEPSEEK_API_KEY="testing",COURSE_REPO="",TG_BOT="",TG_OWNER="",HUB_PASSWORD="testing-local-hub-only"))]:
            obj.start()
            self.addCleanup(obj.stop)
        jobs.init()
        self.cid=study.demo()["id"]
        self.unit=dict(id=self.cid,idx=0)
        with jobs.db() as c:
            self.data=json.loads(c.execute("select content from lessons where idx=0").fetchone()[0])
        self.packet=dict(slug="test",title="Test",version=1,lessons=[
            dict(self.data,title=t,goal="Measure") for t in ("One","Two")])
    def answer(self,i,correct=True,turn=0):
        k=self.data["quiz"][i]["answer"]
        return study.handle(dict(self.unit,op="answer",turn=turn,index=i,answer=k if correct else (k+1)%4))
    def test_phone_resume(self):
        self.answer(0)
        jobs.init()
        d=study.handle(dict(self.unit,op="read"))
        self.assertEqual(len(d["answers"]),1)
        self.assertNotIn("answer",d["quiz"][1])
        self.assertIn("error",self.answer(0))
    def test_pass_retake(self):
        for i in range(4):r=self.answer(i)
        self.assertTrue(r["passed"])
        self.assertGreater(r["due"],study.today())
        for i in range(4):res=self.answer(i,True,1)
        self.assertEqual(res["due"],r["due"])
        self.assertEqual(len(study.handle(dict(op="catalog"))["history"]),2)
    def test_repeat_wrong(self):
        for i in range(4):r=self.answer(i,False)
        self.assertFalse(r["passed"])
        self.assertEqual(r["due"],study.today())
        self.assertIn("why",r["answers"][0])
    def test_reminder(self):
        with patch.dict(os.environ,{"TG_OWNER":"1","TG_BOT":"mock"}),patch.object(jobs,"notify") as send:
            study.handle(dict(op="clock",value="00:00"))
            study.remind()
            study.remind()
            send.assert_called_once()
    def test_archive(self):
        study.handle(dict(op="archive",id=self.cid))
        with jobs.db() as c:self.assertEqual(study.summary(c)["new"],0)
    def test_generation(self):
        params=dict(title="Course",brief="Subject",count=2,request_id="trial")
        cid=study.create(params)["id"]
        self.assertEqual(study.create(params)["id"],cid)
        with patch.object(coursekit,"ask",side_effect=[{"lessons":self.packet["lessons"]},self.data,ValueError()]):
            study.generate()
        first=study.handle(dict(op="catalog"))["courses"][0]
        self.assertEqual((first["ready"],first["status"]),(1,"failed"))
        study.handle(dict(op="retry",id=cid))
        with patch.object(coursekit,"ask",return_value=self.data) as ai:
            study.generate()
            ai.assert_called_once()
        self.assertEqual(study.handle(dict(op="catalog"))["courses"][0]["ready"],2)
    def test_import(self):
        self.cid=study.ingest(self.packet)["id"]
        self.unit["id"]=self.cid
        for i in range(4):self.answer(i)
        self.assertFalse(study.ingest(self.packet)["new"])
        self.packet["lessons"][1]["theory"]="New"
        study.ingest(self.packet)
        latest,old,_=study.handle(dict(op="catalog"))["courses"]
        self.assertEqual(latest["done"],1)
        self.assertTrue(old["archived"])
    def test_bad_packet(self):
        self.packet["lessons"][1]["quiz"][0]["answer"]=8
        with self.assertRaises(ValueError):study.ingest(self.packet)
        self.assertEqual(len(study.handle(dict(op="catalog"))["courses"]),1)
    def test_poll_private(self):
        def answer(data):
            r=Mock(status_code=200)
            r.json.return_value=data
            return r
        listing=answer([dict(type="file",name="test.json",size=5000,sha="a"*40)])
        private=answer(dict(private=True))
        blob=answer(dict(content=base64.b64encode(json.dumps(self.packet).encode()).decode()))
        with patch.dict(os.environ,dict(COURSE_REPO="exam/private")),patch.object(study.requests,"get",side_effect=[private,listing,blob,private,listing]) as get:
            study.sync()
            study.sync()
            self.assertEqual(get.call_count,5)
        self.assertEqual(len(study.handle(dict(op="catalog"))["courses"]),2)
    def test_public_refused(self):
        resp=Mock(status_code=200)
        resp.json.return_value=dict(private=False)
        with patch.dict(os.environ,dict(COURSE_REPO="exam/public")),patch.object(study.requests,"get",return_value=resp) as get:
            study.sync()
            get.assert_called_once()
    def test_token_scoped(self):
        token="z"*36
        def post(path,key):
            body=json.dumps(self.packet).encode()
            status=[]
            server.app({"PATH_INFO":path,"REQUEST_METHOD":"POST","HTTP_X_HOME":"1",
                "HTTP_AUTHORIZATION":"Bearer "+key,"CONTENT_TYPE":"application/json","CONTENT_LENGTH":len(body),
                "wsgi.input":io.BytesIO(body)},lambda code,h:status.append(code))
            return status[0][:3]
        with patch.dict(os.environ,{"STUDY_AGENT_TOKEN":token}):
            self.assertEqual(post("/agent/study","bad"),"403")
            self.assertEqual(post("/agent/study",token),"200")
            self.assertEqual(post("/state",token),"401")
    def test_push_origin(self):
        with self.assertRaises(ValueError):
            study.handle(dict(op="subscribe",subscription={"endpoint":"http://127.0.0.1/"}))

    def test_mobile_lab(self):
        lab=dict(goal="Pick a rule",flags=["Verify","Block all"],cases=[
            ["Valid",1,[1]],["Invalid",0,[0,1]]])
        self.packet["lessons"][0]["lab"]=lab
        cid=study.handle(dict(op="import",bundle=self.packet))["id"]
        run=dict(op="lab",id=cid,idx=0)
        self.assertEqual(study.handle(dict(run,picks=[1]))["false"],1)
        self.assertEqual(study.handle(dict(run,picks=[]))["bad"],1)
        self.assertTrue(study.handle(dict(run,picks=[0]))["passed"])
        self.assertTrue(study.handle(dict(run,op="read"))["record"]["solved"])
        with self.assertRaises(ValueError):study.handle(dict(run,picks=[-1]))
    def test_lab_schema(self):
        self.packet["lessons"][0]["lab"]=dict(goal="Invalid",flags=["A","B"],cases=[
            ["Valid",1,[1]],["Invalid",0,[99]]])
        with self.assertRaises(ValueError):study.ingest(self.packet)


    def test_viblearn_guide(self):
        unit=self.packet["lessons"][0]
        unit["terms"]=[["TTL","Time to live","Cache lifetime"]]
        unit["readings"]=[["Example","Title","Section","Question","https://example.org/course"]]
        unit["walk"]=[["Start","Input","Action","Failure"]]
        cid=study.ingest(self.packet)["id"]
        catalog=study.handle(dict(op="catalog"))["courses"][0]
        self.assertEqual(catalog["lessons"][0]["terms"],unit["terms"])
        data=study.handle(dict(op="read",id=cid,idx=0))
        self.assertEqual(data["readings"],unit["readings"])
        self.assertEqual(data["walk"],unit["walk"])
        unit["readings"][0][-1]="file:///example"
        with self.assertRaises(ValueError):study.ingest(self.packet)

    def test_generated_glossary(self):
        cid=study.create(dict(title="Course",brief="Subject",count=2,request_id="new"))["id"]
        unit=dict(self.data,terms=[["Term","Full name","Definition"]])
        with patch.object(coursekit,"ask",side_effect=[{"lessons":self.packet["lessons"]},unit,unit]):
            study.generate()
        result=study.handle(dict(op="catalog"))["courses"][0]
        self.assertEqual(result["id"],cid)
        self.assertEqual(result["lessons"][1]["terms"],unit["terms"])
