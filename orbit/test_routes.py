"""Run from orbit/ with python -m unittest test_routes."""
import unittest
from routes import build, normalize_routes, route_targets


class RoutingTests(unittest.TestCase):
    def test_paste(self):
        self.assertEqual(normalize_routes([
            "https://Example.org/path, *.example.org;192.0.2.0/24\n2001:db8::1",
            "пример.рф",
        ]), ["example.org", "192.0.2.0/24", "2001:db8::1", "xn--e1afmkfd.xn--p1ai"])

    def test_scope_and_rule_order(self):
        groups = {"youtube": ["geoip:google", "2001:db8::/32"], "discord": ["192.0.2.0/24"]}
        profile = build({"streamSettings": {}}, [], ["youtube", "telegram"],
                        ["example.org", "8.8.8.8"], True, groups)
        site, network, default = profile["routing"]["rules"]
        self.assertEqual(site["domain"], ["geosite:youtube", "geosite:telegram", "domain:example.org"])
        self.assertEqual(network["ip"], ["geoip:telegram", "geoip:google", "2001:db8::/32", "8.8.8.8"])
        self.assertEqual(default["outboundTag"], "direct")
        self.assertEqual(route_targets([], [], groups), ([], []))

    def test_invalid_ranges(self):
        for value in ("192.0.2.1/24", "300.1.1.1", "bad host", "geoip:unknown", "2001:db8::/130"):
            with self.subTest(value=value), self.assertRaises(ValueError):
                normalize_routes([value])
        with self.assertRaises(ValueError):
            normalize_routes(["example.org"], networks_only=True, service="discord")
