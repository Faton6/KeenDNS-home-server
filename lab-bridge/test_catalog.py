"""Offline bridge tests, with no Docker calls or access to the owner's configuration."""
import json
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch, Mock

import catalog as c


def application(name, port):
    return dict(id=name, name=name, category="Test", port=port, inputs=[])


class BridgeTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        root = Path(tmp.name)
        apps = {"ntfy": application("ntfy", 2586), "immich": application("immich", 2283),
                "navidrome": application("navidrome", 4533), "portainer": application("portainer", 9000)}
        changes = patch.multiple(c, APPS=apps, JOB=root / "job.json", DOMAINS=root / "domains.json",
                                 RUNNING=False, PLANS={})
        changes.start()
        self.addCleanup(changes.stop)
        self.docker = "immich_server\trunning\t0.0.0.0:5083->2283/tcp, :::5083->2283/tcp\nnavidrome\trunning\t4533/tcp"
        self.events = '{"event":"run.end"}'
        self.calls = []
        mock = patch.object(c, "invoke", side_effect=self.invoke)
        mock.start()
        self.addCleanup(mock.stop)

    def invoke(self, *args, **kwargs):
        self.calls.append(args)
        result = Mock(returncode=0, stderr="")
        if args[0].endswith("/ss"):
            result.stdout = "LISTEN 0 1 0.0.0.0:5083 0.0.0.0:*\n"
        elif args[0].endswith("/docker"):
            result.stdout = self.docker
        elif args[1] == "status":
            result.stdout = json.dumps({"apps": []})
        elif args[1] == "doctor":
            result.stdout = self.events
        elif args[1] != "install":
            raise AssertionError(args)
        return result

    def test_inventory(self):
        state = {a["id"]: a for a in c.snapshot()["apps"]}
        self.assertEqual(state["immich"]["port"], 5083)
        self.assertEqual(state["navidrome"]["port"], 0)
        self.assertEqual(state["portainer"]["mode"], "manual")
        self.assertEqual(c.published("127.0.0.1:8080->80/tcp, 0.0.0.0:80->80/udp"), {})

    def test_dns_draft_and_stale_binding(self):
        mapping = dict(id="immich", dns="Photos", port=5083, active=False)
        c.operation("/domain", mapping)
        def row():
            return next(a for a in c.snapshot()["apps"] if a["id"] == "immich")
        self.assertEqual(row()["url"], "")
        c.operation("/domain", dict(mapping, active=True))
        self.assertEqual(row()["url"], "https://photos." + c.ZONE)
        self.docker = self.docker.replace("5083", "5500")
        self.assertTrue(row()["changed"])
        self.assertEqual(row()["url"], "")
        with self.assertRaises(c.Rejected):
            c.operation("/domain", dict(mapping, active=True))

    def test_domain_rejections(self):
        for dns in ("bad.xyz", "evil/x", "-one", "kesha", "bad@" + c.ZONE, "<img>"):
            with self.assertRaises(c.Rejected):
                c.operation("/domain", dict(id="ntfy", port=0, dns=dns, active=False))
        with self.assertRaises(c.Rejected):
            c.operation("/domain", dict(id="navidrome", port=0, dns="music", active=True))

    def test_unsafe_duplicate_and_conflict(self):
        for name, port in (("immich", 2283), ("portainer", 9000), ("bad;id", 10000), ("ntfy", 80)):
            with self.assertRaises(c.Rejected):
                c.examine(name, port)
        with patch.object(c.socket, "socket") as sock:
            sock.return_value.__enter__.return_value.bind.side_effect = OSError()
            with self.assertRaises(c.Rejected):
                c.examine("ntfy", 12586)

    @patch.object(c.socket, "socket")
    def test_replay_expiry_and_changes(self, _):
        for field in (dict(id="other"), dict(port=12587), dict(confirm=False)):
            plan = c.operation("/plan", dict(id="ntfy", port=12586))
            with self.assertRaises(c.Rejected):
                c.operation("/install", {**plan, "confirm": True, **field})
        plan = c.operation("/plan", dict(id="ntfy", port=12586))
        with patch.object(c.time, "monotonic", return_value=float("inf")), self.assertRaises(c.Rejected):
            c.operation("/install", dict(plan, confirm=True))
        plan = c.operation("/plan", dict(id="ntfy", port=12586))
        self.events = '{"event":"step.warn","msg":"something changed"}' + "\n" + self.events
        with self.assertRaises(c.Rejected):
            c.operation("/install", dict(plan, confirm=True))

    @patch.object(c.socket, "socket")
    def test_install_once(self, _):
        plan = c.operation("/plan", dict(id="ntfy", port=12586))
        self.assertEqual(c.snapshot()["plan"], plan)
        with patch.object(c.threading, "Thread") as thread:
            c.operation("/install", dict(plan, confirm=True))
            thread.return_value.start.assert_called_once()
            thread.assert_called_once_with(target=c.install, args=("ntfy", 12586), daemon=True)
        with patch.object(c, "installed", return_value={"ntfy": {"state": "running", "port": 12586}}):
            c.install("ntfy", 12586)
        self.assertEqual(c.job()["state"], "done")
        self.assertIn((c.CLI, "install", "ntfy", "--exposure", "lan", "--set", "ntfy.port=12586",
                       "--json", "--yes"), self.calls)
        with self.assertRaises(c.Rejected):
            c.operation("/install", dict(plan, confirm=True))


if __name__ == "__main__":
    unittest.main()
