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
        env={"PATH_INFO":path,"REQUEST_METHOD":"POST","HTTP_X_HOME":"1","HTTP_COOKIE":cookie,
            "CONTENT_TYPE":"application/json","CONTENT_LENGTH":len(data),
            "wsgi.input":io.BytesIO(data)}
        if origin is not None:env["HTTP_ORIGIN"]=origin
        result=server.app(env,lambda status,headers:response.append(status[:3]))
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

    def test_connections_without_origin(self):
        # KeenDNS-прокси вырезает Origin: без него запрос с верным паролем проходит
        # (невалидное значение -> 422, а не 403), с чужим Origin — по-прежнему 403.
        req=dict(password="a"*20,values={"SCOPE":"bogus"})
        self.assertEqual(self.post(req,origin=None)[0],"422")
        self.assertEqual(self.post(req,origin="http://192.168.1.100:8787")[0],"403")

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

    def test_group_storage_and_redaction(self):
        def read(cookie):
            status=[]
            body=server.app({"PATH_INFO":"/connections","REQUEST_METHOD":"GET","HTTP_COOKIE":cookie},
                lambda result,headers:status.append(result[:3]))
            return status[0],b"".join(body)
        self.assertEqual(read("")[0],"401")
        req=dict(password="a"*20,action="saveKeys",values={"DEEPSEEK_API_KEY":"fixture-secret","DEEPSEEK_MODEL":"model-2"})
        self.assertEqual(self.post(req)[0],"200")
        status,body=read("hub=test")
        self.assertEqual(status,"200")
        self.assertNotIn(b"fixture-secret",body)
        self.assertIn(b"model-2",body)
        self.assertEqual(self.post(dict(req,values={"ALERT_OWNER":"9"}))[0],"422")
        self.assertEqual(self.post(dict(req,values={"HERMES_URL":"https://other.invalid"}))[0],"422")
        self.assertEqual(self.post(dict(req,values={"IMMICH_KEY":"media-secret"}))[0],"200")
        self.assertEqual(self.post(dict(req,action="resetKeys",values={k:None for k in req["values"]}))[0],"200")
        self.assertEqual(os.getenv("IMMICH_KEY"),"media-secret")
        self.assertNotIn("DEEPSEEK_MODEL",os.environ)

    def test_publication_accounts(self):
        import jobs
        with patch.object(jobs,"DATA",c.file.parent):
            jobs.init()
            old=jobs.context()
            self.assertEqual(self.post(dict(password="a"*20,values={"IG_TOKEN":"secret"}))[0],"422")
            values={"TG_CHANNEL":"@sample","TG_PUBLISH_BOT":"123:example","X_TOKEN":"secret",
                    "LI_PERSON":"urn:li:person:sample","LI_TOKEN":"secret","IG_TOKEN":"secret","IG_ACCOUNT":"123"}
            self.assertEqual(self.post(dict(password="a"*20,values=values))[0],"200")
            self.assertTrue(all(publish.configured().values()))
            self.assertNotEqual(old,jobs.context())
            self.assertEqual(c.alerts(),(None,None))
            self.assertFalse(os.getenv("TG_BOT"))
            for group in c.describe()["groups"]:
                for field in group["items"]:
                    if field["secret"]:self.assertEqual(field["value"],"")
            with jobs.db() as db:db.execute("update posts set state='sending'")
            self.assertEqual(self.post(dict(password="a"*20,values={"X_TOKEN":"changed"}))[0],"409")
            self.assertEqual(os.getenv("X_TOKEN"),"secret")

    def test_gateway_socket(self):
        import socket, socketserver, threading, sources
        from http.server import BaseHTTPRequestHandler
        if not hasattr(socket,"AF_UNIX"):self.skipTest("Unix sockets required")
        seen=[]
        class Handler(BaseHTTPRequestHandler):
            def log_message(self,*a):pass
            def handle_request(self):
                seen.append((self.command,self.path,self.headers.get("Authorization")))
                self.rfile.read(int(self.headers.get("Content-Length",0)))
                self.send_response(200)
                self.end_headers()
                self.wfile.write(b'{"data":[{"id":"hermes-agent"}],"choices":[{"message":{"content":"ok"}}]}')
            do_GET=do_POST=handle_request
        address=str(c.file.parent/"gateway.sock")
        os.environ["HERMES_SOCKET"]=address
        c.update({"HERMES_KEY":"test-only"})
        with socketserver.UnixStreamServer(address,Handler) as local:
            worker=threading.Thread(target=local.serve_forever,daemon=True)
            worker.start()
            try:
                self.assertEqual(c.check_gateway(),"Доступно")
                self.assertEqual(sources.model("fixture"),"ok")
            finally:
                local.shutdown()
                worker.join()
        self.assertEqual(seen,[("GET","/v1/models","Bearer test-only"),
                               ("POST","/v1/chat/completions","Bearer test-only")])
        self.assertEqual(c.check_gateway(),"Нет связи с Gateway")

    def test_bad_password_leaves_session(self):
        req=dict(password="bad",action="saveKeys",values={"IMMICH_KEY":"test"})
        self.assertEqual(self.post(req)[0],"401")
        self.assertEqual(self.post(dict(req,password="a"*20))[0],"200")
        self.assertEqual(c.origin(),"https://studio.example")
        with patch.dict(os.environ,PUBLIC_URL="https://studio.example:443/"):
            self.assertEqual(c.origin(),"https://studio.example")
        with patch.dict(os.environ,PUBLIC_URL="https://user:example@studio.example"):
            self.assertEqual(c.origin(),"")
