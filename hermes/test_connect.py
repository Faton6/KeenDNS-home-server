import io, json, os, tempfile, unittest
from pathlib import Path
from unittest.mock import patch
import connect

class Pair(unittest.TestCase):
    def test_https_only(self):
        for url in ("http://studio.example","https://user@studio.example","https://studio.example/path"):
            with self.assertRaises(ValueError):
                connect.connect(url,None)

    def test_install(self):
        with tempfile.TemporaryDirectory() as d, patch.dict(os.environ,{},clear=True), \
             patch("getpass.getpass",side_effect=["local-key","one-time"]), \
             patch("urllib.request.build_opener") as client:
            home=Path(d)
            client.return_value.open.return_value=io.BytesIO(json.dumps({"token":"t"*48}).encode())
            connect.connect("https://studio.example/",home)
            request=client.return_value.open.call_args.args[0]
            self.assertEqual(request.full_url,"https://studio.example/pair")
            self.assertEqual(json.loads(request.data),{"code":"one-time"})
            self.assertEqual(json.loads((home/"viblearn.json").read_text())["DEEPSEEK_API_KEY"],"local-key")
            for path in ["SKILL.md","scripts/coursekit.py","scripts/submit.py"]:
                self.assertTrue((home/"skills"/"study-coach"/path).exists())
