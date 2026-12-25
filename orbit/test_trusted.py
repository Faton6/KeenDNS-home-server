import json
import tempfile
import time
import unittest
from pathlib import Path
from unittest.mock import patch
from uuid import uuid4

from cryptography.fernet import Fernet
from fastapi.testclient import TestClient

import app
import trusted


def account():
    home = f"vless://{uuid4()}@home.example.org:443?security=tls&type=tcp"
    key = "9SL1IaCPY1kj5ZZ79Dbwz5ZBt2FFtiWDkIGh0UmWKyI"
    mobile = f"vless://{uuid4()}@lte.example.org:443?security=reality&flow=xtls-rprx-vision&pbk={key}&sid=1234"
    return dict(name="Test", ref=uuid4().hex, home=home, lte=mobile)


class CatalogTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        root = Path(tmp.name)
        key = Fernet.generate_key()
        (root / "key").write_bytes(key)
        self.cipher = Fernet(key)
        self.user = account()
        self.start = int(time.time()) - 25
        self.enterContext(patch.object(app, "DB", root / "orbit.db"))
        self.enterContext(patch.object(trusted, "KEY_FILE", root / "key"))
        self.enterContext(patch.object(trusted, "URL", "https://example.org/catalog"))
        app.init()
        self.client = TestClient(app.app)
        self.addCleanup(self.client.close)
        self.publish([self.user])

    def publish(self, accounts, offset=0):
        payload = self.cipher.encrypt_at_time(json.dumps(dict(version=1, accounts=accounts)).encode(),
                                              self.start + offset)
        with patch.object(trusted, "fetch", return_value=payload):
            return trusted.refresh(app.db)

    def post(self, **kw):
        return self.client.post("/api", headers={"X-Orbit":"1"}, json={"action":"user", **kw})

    def test_dashboard_alias_and_free_profiles(self):
        second = dict(account(), name="Second")
        self.assertTrue(self.publish([self.user, second], 1))

        def free():
            return {a["ref"] for a in self.client.get("/api").json()["trusted"]["accounts"] if not a["uid"]}

        ref = self.user["ref"]
        self.assertEqual(free(), {ref, second["ref"]})
        self.assertEqual(self.post(name="Другой логин", trusted_ref=ref, data="").status_code, 200)
        state = self.client.get("/api").json()
        user, = state["users"]
        self.assertEqual((user["name"], user["trusted_name"]), ("Другой логин", "Test"))
        self.assertEqual(free(), {second["ref"]})
        self.assertEqual(self.post(name="Другой логин", trusted_ref=second["ref"]).status_code, 400)
        self.assertEqual(self.post(name="Duplicate", trusted_ref=ref).status_code, 409)
        self.assertEqual(self.post(name="Unknown", trusted_ref=uuid4().hex).status_code, 404)
        self.assertEqual(self.post(name="Другой логин", uid=user["id"], trusted_ref=second["ref"]).status_code, 200)
        self.assertEqual(free(), {ref})
        self.assertEqual(self.client.get("/api").json()["users"][0]["link"], user["link"])

    def test_issue_rotation_and_removal(self):
        self.assertEqual(self.post(trusted_ref=self.user["ref"]).status_code, 200)
        self.assertEqual(self.post(name="Alias", trusted_ref=self.user["ref"]).status_code, 409)
        state = self.client.get("/api")
        self.assertNotIn("vless://", state.text)
        self.assertNotIn(self.user["home"].split("@")[0][8:], state.text)
        url = state.json()["users"][0]["link"]
        profiles = self.client.get(url).json()
        def node(profile):
            return next(o for o in profile["outbounds"] if o["protocol"] == "vless")
        self.assertEqual([p["remarks"] for p in profiles], ["Домашний", "Мобильный"])
        self.assertEqual([node(p)["streamSettings"]["security"] for p in profiles], ["tls","reality"])
        self.assertIn("address", node(profiles[0])["settings"])
        self.assertNotIn("vnext", node(profiles[0])["settings"])
        self.assertTrue(self.publish([dict(self.user,home=account()["home"])], 1))
        self.assertNotEqual(profiles[0], self.client.get(url).json()[0])
        self.assertTrue(self.publish([], 2))
        self.assertEqual(self.client.get(url).status_code,404)
        self.assertFalse(self.publish([self.user]))
        self.assertEqual(self.client.get(url).status_code,404)

    def test_fallback_expiry_and_legacy(self):
        self.assertEqual(self.post(name="test").status_code, 200)
        self.assertEqual(self.post(name="Manual", data=self.user["home"]).status_code, 200)
        with patch.object(trusted, "fetch", return_value=b"untrusted content"):
            self.assertFalse(trusted.refresh(app.db))
        u, legacy = self.client.get("/api").json()["users"]
        self.assertEqual(self.client.get(u["link"]).status_code,200)
        with patch.object(time,"time",return_value=time.time()+3600):
            self.assertEqual(self.client.get(u["link"]).status_code,503)
            self.assertEqual(self.client.get(legacy["link"]).status_code,200)
        self.assertEqual(self.post(action="remove-user",uid=u["id"]).status_code,200)
        self.assertEqual(self.post(name="Test").status_code,200)

    def test_network_boundary(self):
        client = TestClient(app.app, client=("192.168.1.25", 2123))
        self.addCleanup(client.close)
        self.assertEqual(client.get("/api",headers={"Host":"172.30.0.1"}).status_code,403)

    def test_mobile_ws_uses_trusted_tls(self):
        self.assertEqual(self.post(name="Test").status_code, 200)
        relay = account()["home"].replace("type=tcp", "type=ws")
        self.assertEqual(self.post(action="provider", name="relay", mode="lte", data=relay).status_code, 200)
        url = self.client.get("/api").json()["users"][0]["link"]
        mobile = self.client.get(url).json()[1]
        out = {o["tag"]: o for o in mobile["outbounds"]}
        self.assertEqual(out["via-0-0"]["streamSettings"]["security"], "reality")
        self.assertEqual(out["via-1-0"]["streamSettings"]["security"], "tls")
        self.assertEqual(out["via-1-0"]["streamSettings"]["sockopt"]["dialerProxy"], "entry-via-1-0")
        self.assertIn(out["via-1-0"]["settings"]["id"], self.user["home"])
