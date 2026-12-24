"""Run from repository root with python3 -m unittest discover -s hermes."""
import json, tempfile, os, sys, unittest, base64, urllib.error
from pathlib import Path
from unittest.mock import patch
sys.path.insert(0,str(Path(__file__).parent/"study-coach"/"scripts"))
import submit,coursekit

class Coach(unittest.TestCase):
    def setUp(self):
        dir=tempfile.TemporaryDirectory()
        self.addCleanup(dir.cleanup)
        self.brief=Path(dir.name)/"brief.json"
        self.course=Path(dir.name)/"course.json"
        self.brief.write_text(json.dumps(dict(title="Example",slug="example",brief="private brief",count=2)))
        self.plan={"lessons":[dict(title=t,goal="Practice") for t in ("One","Two")]}
        self.unit=dict(theory="Concept",example="Example",practice="Try",solution="Check",
            quiz=[dict(question=str(i),options=["first","second","third","fourth"],answer=i,why="Proof") for i in range(4)])
        env=patch.dict(os.environ,dict(COURSE_REPO="owner/private",COURSE_WRITE_TOKEN="mock",STUDY_URL="https://example.org",DEEPSEEK_API_KEY="mock"))
        env.start()
        self.addCleanup(env.stop)
    def build(self):
        with patch.object(coursekit,"ask",side_effect=[self.plan,self.unit,self.unit]):submit.build(self.brief,self.course)
    def test_build_resume(self):
        with patch.object(coursekit,"ask",side_effect=[self.plan,self.unit,TimeoutError()]):
            with self.assertRaises(TimeoutError):submit.build(self.brief,self.course)
        self.assertFalse(self.course.exists())
        with patch.object(coursekit,"ask",return_value=self.unit) as model:
            submit.build(self.brief,self.course)
            model.assert_called_once()
        self.assertNotIn("private brief",self.course.read_text())
    def test_no_public_repo(self):
        self.build()
        with patch.object(submit,"request",return_value={"private":False}) as req:
            with self.assertRaises(ValueError):submit.deliver(self.course)
            req.assert_called_once()
    def test_commit(self):
        self.build()
        missing=urllib.error.HTTPError("url",404,"missing",{},None)
        with patch.object(submit,"request",side_effect=[{"private":True},missing,{"commit":{"sha":"abc"}}]) as req:
            submit.deliver(self.course)
            url,_,method,payload=req.call_args.args
            self.assertTrue(url.endswith("/contents/courses/example.json"))
            self.assertEqual(method,"PUT")
            self.assertEqual(json.loads(base64.b64decode(payload["content"])),json.loads(self.course.read_bytes()))
    def test_direct(self):
        self.build()
        with patch.dict(os.environ,{"COURSE_REPO":"","STUDY_AGENT_TOKEN":"x"*36}),patch.object(submit,"request",return_value={"id":1}) as req:
            submit.deliver(self.course)
            self.assertEqual(req.call_args.args[0],"https://example.org/agent/study")

