"""Run from orbit/ with python -m unittest test_routes."""
import unittest
from routes import SERVICE_CIDRS, build, normalize_routes, route_targets, vless


class RoutingTests(unittest.TestCase):
    def test_paste(self):
        self.assertEqual(normalize_routes([
            "https://Example.org/path, *.example.org;192.0.2.0/24\n2001:db8::1",
            "пример.рф",
        ]), ["example.org", "192.0.2.0/24", "2001:db8::1", "xn--e1afmkfd.xn--p1ai"])

    def test_scope_and_rule_order(self):
        groups = {"youtube": ["2001:db8::/32"], "discord": ["192.0.2.0/24"]}
        profile = build({"streamSettings": {}}, [], ["youtube", "telegram"],
                        ["example.org", "8.8.8.8"], True, groups)
        site, network, default = profile["routing"]["rules"]
        self.assertEqual(site["domain"], ["geosite:youtube", "geosite:telegram", "domain:example.org"])
        self.assertCountEqual(network["ip"], [*SERVICE_CIDRS["telegram"], "2001:db8::/32", "8.8.8.8"])
        self.assertIn("149.154.160.0/20", network["ip"])
        self.assertIn("2001:b28:f23d::/48", network["ip"])
        self.assertEqual(default["outboundTag"], "direct")
        self.assertEqual(route_targets([], [], groups), ([], []))

    def test_invalid_ranges(self):
        for value in ("192.0.2.1/24", "300.1.1.1", "bad host", "geoip:unknown", "2001:db8::/130"):
            with self.subTest(value=value), self.assertRaises(ValueError):
                normalize_routes([value])
        with self.assertRaises(ValueError):
            normalize_routes(["example.org"], networks_only=True, service="discord")
        with self.assertRaises(ValueError):
            normalize_routes(["geoip:google"], service="youtube")

    def test_no_company_geoip_and_flat_vless(self):
        profile = build({"streamSettings": {}}, [], ["twitter", "netflix", "telegram"], [], False, {})
        self.assertNotIn("geoip:", str(profile["routing"]))
        node = vless("vless://123e4567-e89b-12d3-a456-426614174000@example.org:443?security=tls&type=tcp")
        self.assertEqual(node["settings"], {
            "address": "example.org", "port": 443, "id": "123e4567-e89b-12d3-a456-426614174000",
            "encryption": "none", "flow": ""})

    def test_legacy_vnext_nodes_are_flattened(self):
        legacy = {"protocol": "vless", "settings": {"vnext": [{"address": "example.org", "port": 443, "users": [
            {"id": "123e4567-e89b-12d3-a456-426614174000", "encryption": "none", "flow": ""}]}]},
            "streamSettings": {"network": "tcp", "security": "tls", "tlsSettings": {"serverName": "example.org"}}}
        profile = build(legacy, [("p", [legacy])], ["telegram"], [], False, {})
        nodes = [o for o in profile["outbounds"] if o.get("protocol") == "vless"]
        self.assertTrue(nodes)
        for o in nodes:
            self.assertNotIn("vnext", o["settings"])
            self.assertEqual(o["settings"]["address"], "example.org")
            self.assertEqual(o["settings"]["port"], 443)
