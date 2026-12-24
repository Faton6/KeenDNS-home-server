import os, json, tempfile, time, unittest, io
from pathlib import Path
from unittest.mock import patch, Mock
import connections as c, server, publish

class Connections(unittest.TestCase):
    def setUp(self):
        folder=tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        for override in (patch.dict(os.environ,dict(PUBLIC_URL="https://studio.example",HUB_PASSWORD="a"*20),clear=True),
                         patch.object(c,"file",Path(folder.name)/"settings"),
                         patch.object(c,"pending",None),patch.object(c,"saved",{}),patch.object(c,"defaults",{}),
                         patch.dict(server.sessions,{"test":time.time()+500})):
            override.start()
            self.addCleanup(override.stop)
        c.load()

    def post(self,body,origin="https://studio.example",cookie="hub=test",path="/connections"):
        data=json.dumps(body).encode()
        response=[]
        result=server.app({"PATH_INFO":path,"REQUEST_METHOD":"POST","HTTP_X_HOME":"1","HTTP_COOKIE":cookie,
            "HTTP_ORIGIN":origin,"CONTENT_TYPE":"application/json","CONTENT_LENGTH":len(data),
            "wsgi.input":io.BytesIO(data)},lambda status,headers:response.append(status[:3]))
        return response[0],b"".join(result)

    def test_auth(self):
        req=dict(password="a"*20,values={"DEEPSEEK_API_KEY":"private"})
        self.assertEqual(self.post(req,cookie="")[0],"401")
        self.assertEqual(self.post(req,origin="https://other.example")[0],"403")
        self.assertEqual(self.post(dict(req,password="bad"))[0],"401")
        self.assertFalse(c.file.exists())
        status,body=self.post(req)
        self.assertEqual(status,"200")
        self.assertNotIn(b"private",body)
        self.assertEqual(c.file.stat().st_mode & 0o777,0o600)
        os.environ.pop("DEEPSEEK_API_KEY")
        c.load()
        self.assertEqual(os.getenv("DEEPSEEK_API_KEY"),"private")
        c.update({"DEEPSEEK_API_KEY":None})
        self.assertFalse(os.getenv("DEEPSEEK_API_KEY"))

    def test_pairing(self):
        code=json.loads(self.post(dict(password="a"*20,action="pair"))[1])["code"]
        def exchange():
            return self.post({"code":code},cookie="",path="/pair")
        result=exchange()
        auth="Bearer "+json.loads(result[1])["token"]
        self.assertTrue(c.paired(auth))
        self.assertEqual(exchange()[0],"403")
        self.assertEqual(self.post({},cookie="",path="/diagnose")[0],"401")
        c.issue(True)
        self.assertFalse(c.paired(auth))
        code=c.issue()["code"]
        with patch.object(time,"monotonic",return_value=time.monotonic()+301):
            self.assertEqual(exchange()[0],"403")

    def test_bounds(self):
        for values in ({"LIVE":"1"},{"HERMES_URL":"https://other.example"},{"ALERT_OWNER":"-1"},
                       {"ALERT_OWNER":"7"},{"ALERT_BOT":"token/other","ALERT_OWNER":"7"}):
            with self.assertRaises(ValueError):c.update(values)
        c.update({"ALERT_BOT":"1:mock","ALERT_OWNER":"7"})
        with patch.object(publish,"json_call") as call:
            publish.notify("hi")
            self.assertEqual(call.call_args.kwargs["json"]["chat_id"],"7")
        self.assertFalse(publish.configured()["tg"])

    def test_manager_notifications_only(self):
        import jobs
        with patch.dict(os.environ,{"MANAGER_BOT":"1:mock","MANAGER_OWNER":"7"}):
            self.assertEqual(c.alerts(),("1:mock","7"))
            self.assertFalse(publish.configured()["tg"])
            os.environ["MANAGER_OWNER"]="-100"
            self.assertEqual(c.alerts(),(None,None))
            os.environ.update(TG_BOT="1:mock",TG_OWNER="7")
            with patch.object(jobs,"telegram") as api:
                jobs.bot()
                api.assert_not_called()
            c.update({"ALERT_BOT":"2:mock","ALERT_OWNER":"9"})
            self.assertEqual(c.alerts(),("2:mock","9"))

    def test_checks(self):
        c.update({"DEEPSEEK_API_KEY":"private","IMMICH_KEY":"private","ALERT_BOT":"1:mock","ALERT_OWNER":"7"})
        def fake(method,url,**kwargs):
            self.assertFalse(kwargs["allow_redirects"])
            response=Mock(status_code=200)
            response.json.return_value={"data":[{"id":"deepseek-flash"}],"assets":{"items":[]},
                                        "installed":True,"res":"pong","result":{"type":"private","id":7}}
            response.content=b"<wopi-discovery/>"
            return response
        with patch("requests.request",side_effect=fake) as calls:
            results=c.diagnose()
            self.assertTrue(all(x.args[1].endswith(("/getChat","/models","/metadata","/ping","/status.php","/discovery")) for x in calls.call_args_list))
            self.assertEqual(list(results.values()).count("Доступно"),6)
            self.assertNotIn("private",str(results))
