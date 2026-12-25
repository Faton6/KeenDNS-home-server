#!/usr/bin/env python3
"""Генератор testdata/orbit_cases.json из эталонного orbit/routes.py.

Запуск из любого каталога:  python3 internal/orbit/testdata/gen_cases.py
Пишет orbit_cases.json рядом с собой. Скрипт импортирует Python-эталон
(orbit/routes.py) и фиксирует вход+ожидаемый выход чистых функций:
vless, feed, normalize_routes, route_targets, hostname, eligible, build.
Новые кейсы добавлять сюда, а не в JSON руками.
"""
import base64
import json
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[3]
sys.path.insert(0, str(ROOT / "orbit"))
import routes  # noqa: E402

OUT = Path(__file__).with_name("orbit_cases.json")
UUID = "123e4567-e89b-12d3-a456-426614174000"
PBK = "A" * 43


def ok_err(fn, *args, **kwargs):
    try:
        return {"ok": fn(*args, **kwargs)}
    except Exception as exc:  # noqa: BLE001 — фиксируем текст ошибки эталона
        return {"error": str(exc)}


# ---------------------------------------------------------------- vless

def vless_case(name, link):
    return {"name": name, "link": link, **ok_err(routes.vless, link)}


VLESS = [
    vless_case("tcp-tls-basic", f"vless://{UUID}@example.org:443?security=tls&type=tcp"),
    vless_case("tcp-tls-default-type", f"vless://{UUID}@example.org:443?security=tls"),
    vless_case("raw-tls-flow-vision", f"vless://{UUID}@example.org:443?security=tls&type=raw&flow=xtls-rprx-vision"),
    vless_case("tcp-flow-vision", f"vless://{UUID}@example.org:443?security=tls&type=tcp&flow=xtls-rprx-vision"),
    vless_case("ws-tls-full", f"vless://{UUID}@example.org:443?security=tls&type=ws&path=%2Fws%3Fed%3D2048"
                              f"&host=CDN.Example.org&sni=Example.COM&fp=firefox&alpn=h2,http/1.1"),
    vless_case("ws-defaults", f"vless://{UUID}@example.org:443?security=tls&type=ws"),
    vless_case("ws-blank-query-values", f"vless://{UUID}@example.org:443?security=tls&type=ws&host=cdn.example.org&path=&alpn="),
    vless_case("grpc-multi", f"vless://{UUID}@example.org:443?security=tls&type=grpc&serviceName=svc&mode=multi"),
    vless_case("grpc-gun", f"vless://{UUID}@example.org:443?security=tls&type=grpc&serviceName=svc&mode=gun"),
    vless_case("grpc-blank-servicename", f"vless://{UUID}@example.org:443?security=tls&type=grpc&serviceName=&mode=multi"),
    vless_case("reality-basic", f"vless://{UUID}@example.org:443?security=reality&pbk={PBK}&sid=abcdef12"
                                f"&spx=%2Fabc&sni=www.example.org&fp=chrome&type=tcp&flow=xtls-rprx-vision"),
    vless_case("reality-no-sid", f"vless://{UUID}@example.org:443?security=reality&pbk={PBK}"),
    vless_case("reality-ws", f"vless://{UUID}@example.org:443?security=reality&type=ws&pbk={PBK}&sid=ab"),
    vless_case("reality-raw-sid-empty", f"vless://{UUID}@example.org:443?security=reality&type=raw&pbk={PBK}&sid="),
    vless_case("reality-sid-uppercase", f"vless://{UUID}@example.org:443?security=reality&pbk={PBK}&sid=ABCDEF12"),
    vless_case("ipv4-host", f"vless://{UUID}@8.8.8.8:443?security=tls"),
    vless_case("ipv6-host", f"vless://{UUID}@[2001:4860:4860::8888]:443?security=tls"),
    vless_case("ipv6-host-expanded", f"vless://{UUID}@[2001:4860:4860:0:0:0:0:8888]:443?security=tls"),
    vless_case("uppercase-scheme-host-uuid", f"VLESS://123E4567-E89B-12D3-A456-426614174000@EXAMPLE.ORG:443?security=tls&sni=EXAMPLE.COM"),
    vless_case("uuid-no-hyphens", f"vless://123e4567e89b12d3a456426614174000@example.org:443?security=tls"),
    vless_case("uuid-braces", f"vless://{{{UUID}}}@example.org:443?security=tls"),
    vless_case("port-leading-zero", f"vless://{UUID}@example.org:0443?security=tls"),
    vless_case("sni-ip-global", f"vless://{UUID}@example.org:443?security=tls&sni=8.8.8.8"),
    vless_case("allowinsecure-false", f"vless://{UUID}@example.org:443?security=tls&allowInsecure=FALSE"),
    vless_case("allowinsecure-0", f"vless://{UUID}@example.org:443?security=tls&allowInsecure=0"),
    vless_case("encryption-none", f"vless://{UUID}@example.org:443?security=tls&encryption=none"),
    vless_case("blank-encryption-default", f"vless://{UUID}@example.org:443?security=tls&encryption="),
    vless_case("blank-allowinsecure-default", f"vless://{UUID}@example.org:443?security=tls&allowInsecure="),
    vless_case("blank-type-default", f"vless://{UUID}@example.org:443?security=tls&type="),
    vless_case("link-surrounding-space", f"  vless://{UUID}@example.org:443?security=tls  "),
    vless_case("fragment-name", f"vless://{UUID}@example.org:443?security=tls#Name%20Here"),
    vless_case("percent-encoded-query", f"vless://{UUID}@example.org:443?security=tls&type=grpc&serviceName=a%20b"),
    vless_case("ws-host-ip", f"vless://{UUID}@example.org:443?security=tls&type=ws&host=8.8.8.8"),
    vless_case("alpn-single", f"vless://{UUID}@example.org:443?security=tls&alpn=h2"),
    vless_case("ws-path-with-question", f"vless://{UUID}@example.org:443?security=tls&type=ws&path=/ws?ed=2048"),
    vless_case("userinfo-password-ignored", f"vless://{UUID}:secret@example.org:443?security=tls"),
    vless_case("not-vless-scheme", f"https://{UUID}@example.org:443?security=tls"),
    vless_case("no-scheme", "example.org:443?security=tls"),
    vless_case("empty-link", ""),
    vless_case("no-port", f"vless://{UUID}@example.org?security=tls"),
    vless_case("port-zero", f"vless://{UUID}@example.org:0?security=tls"),
    vless_case("port-nonnumeric", f"vless://{UUID}@example.org:abc?security=tls"),
    vless_case("port-out-of-range", f"vless://{UUID}@example.org:70000?security=tls"),
    vless_case("port-empty-after-colon", f"vless://{UUID}@example.org:?security=tls"),
    vless_case("no-host", f"vless://{UUID}@:443?security=tls"),
    vless_case("no-user", "vless://example.org:443?security=tls"),
    vless_case("empty-user", "vless://@example.org:443?security=tls"),
    vless_case("security-missing", f"vless://{UUID}@example.org:443?type=tcp"),
    vless_case("security-none", f"vless://{UUID}@example.org:443?security=none&type=tcp"),
    vless_case("type-xhttp", f"vless://{UUID}@example.org:443?security=tls&type=xhttp"),
    vless_case("flow-invalid", f"vless://{UUID}@example.org:443?security=tls&type=tcp&flow=xtls-rprx-direct"),
    vless_case("flow-on-ws", f"vless://{UUID}@example.org:443?security=tls&type=ws&flow=xtls-rprx-vision"),
    vless_case("flow-udp443", f"vless://{UUID}@example.org:443?security=tls&type=tcp&flow=xtls-rprx-vision-udp443"),
    vless_case("encryption-aes", f"vless://{UUID}@example.org:443?security=tls&encryption=aes-128-gcm"),
    vless_case("allowinsecure-1", f"vless://{UUID}@example.org:443?security=tls&allowInsecure=1"),
    vless_case("allowinsecure-true", f"vless://{UUID}@example.org:443?security=tls&allowInsecure=true"),
    vless_case("reality-pbk-short", f"vless://{UUID}@example.org:443?security=reality&pbk={'A' * 42}"),
    vless_case("reality-pbk-long", f"vless://{UUID}@example.org:443?security=reality&pbk={'A' * 44}"),
    vless_case("reality-pbk-badchar", f"vless://{UUID}@example.org:443?security=reality&pbk={'A' * 42}!"),
    vless_case("reality-missing-pbk", f"vless://{UUID}@example.org:443?security=reality&sid=ab"),
    vless_case("reality-sid-odd", f"vless://{UUID}@example.org:443?security=reality&pbk={PBK}&sid=xyz"),
    vless_case("reality-sid-too-long", f"vless://{UUID}@example.org:443?security=reality&pbk={PBK}&sid=abcdef01234567890"),
    vless_case("reality-sid-nonhex", f"vless://{UUID}@example.org:443?security=reality&pbk={PBK}&sid=zz"),
    vless_case("host-private-ip", f"vless://{UUID}@127.0.0.1:443?security=tls"),
    vless_case("host-cgnat", f"vless://{UUID}@100.64.0.1:443?security=tls"),
    vless_case("host-doc-ipv6", f"vless://{UUID}@[2001:db8::1]:443?security=tls"),
    vless_case("host-localhost", f"vless://{UUID}@localhost:443?security=tls"),
    vless_case("host-trailing-dot", f"vless://{UUID}@example.org.:443?security=tls"),
    vless_case("host-space", f"vless://{UUID}@ex ample.org:443?security=tls"),
    vless_case("uuid-invalid", "vless://not-a-uuid@example.org:443?security=tls"),
    vless_case("uuid-invalid-hex", "vless://g23e4567-e89b-12d3-a456-426614174000@example.org:443?security=tls"),
    vless_case("sni-private", f"vless://{UUID}@example.org:443?security=tls&sni=127.0.0.1"),
    vless_case("sni-bad", f"vless://{UUID}@example.org:443?security=tls&sni=bad..name"),
    vless_case("sni-localhost", f"vless://{UUID}@example.org:443?security=tls&sni=localhost"),
    vless_case("ws-host-bad", f"vless://{UUID}@example.org:443?security=tls&type=ws&host=bad_host.com"),
    vless_case("invalid-ipv6-bracket", f"vless://{UUID}@[2001:db8::1:443?security=tls"),
    vless_case("ipv4-in-brackets", f"vless://{UUID}@[8.8.8.8]:443?security=tls"),
]


# ---------------------------------------------------------------- feed

def feed_case(name, text, group):
    res = ok_err(routes.feed, text, group)
    if "ok" in res:
        nodes, skipped = res["ok"]
        return {"name": name, "text": text, "group": group, "ok": nodes, "skipped": skipped}
    return {"name": name, "text": text, "group": group, "error": res["error"]}


L1 = f"vless://{UUID}@one.example.org:443?security=tls&type=tcp#One"
L2 = f"vless://{UUID}@two.example.org:443?security=reality&pbk={PBK}&sid=ab&type=tcp&flow=xtls-rprx-vision#Two"
L3 = f"vless://{UUID}@three.example.org:8443?security=tls&type=ws&path=%2Fws#Three"
BAD1 = "vless://not-a-uuid@bad.example.org:443?security=tls"
BAD2 = "vless://@nohost"
BAD3 = "vless://nope"

FEED_PLAIN = "\n".join([L1, "# comment line", BAD1, L2])
FEED_AUTO = "\n".join([
    f"vless://marker#Wi-Fi ⬇️",
    L1,
    f"vless://marker#LTE (мобильный интернет) ⬇️",
    L2,
    L3,
    f"vless://marker#wi-fi",
    L1,
])
FEED_PCT_MARKERS = "\n".join([
    "vless://m#Wi-Fi%20%E2%AC%87%EF%B8%8F",
    L1,
    "vless://m#LTE%20(%D0%BC%D0%BE%D0%B1%D0%B8%D0%BB%D1%8C%D0%BD%D1%8B%D0%B9%20%D0%B8%D0%BD%D1%82%D0%B5%D1%80%D0%BD%D0%B5%D1%82)%20%E2%AC%87%EF%B8%8F",
    L2,
])


def b64_variants(text):
    enc = base64.urlsafe_b64encode(text.encode("utf-8")).decode("ascii")
    return enc, enc.rstrip("="), " \n".join(enc[i:i + 16] for i in range(0, len(enc), 16))


def b64_dash_underscore_text():
    """Текст с vless-ссылкой, чей base64url содержит и '-' и '_' (проверка translate)."""
    import random
    import string
    rng = random.Random(20261225)
    alphabet = string.ascii_letters + string.digits + "~?!*"
    for _ in range(5000):
        suffix = "".join(rng.choice(alphabet) for _ in range(12))
        candidate = L1 + "\n#tail:" + suffix
        enc = base64.urlsafe_b64encode(candidate.encode("utf-8")).decode("ascii")
        if "-" in enc and "_" in enc:
            return candidate, enc
    raise RuntimeError("не найден текст с '-' и '_' в base64url")


B64_TEXT = "\n".join([
    "# subscription header",
    L1,
    "vless://m#Wi-Fi 👇",
    L2,
    "vless://m#LTE 👇",
    L3,
])
B64_PADDED, B64_UNPADDED, B64_SPACED = b64_variants(B64_TEXT)
DU_TEXT, DU_ENC = b64_dash_underscore_text()
MIXED_CRLF = "\r\n".join(["vless://m#Wi-Fi", L1, "vless://m#LTE", L2]) + "\r\n"
WS_MARKERS = "\n".join([
    "vless://m#WiFi",
    L1,
    "vless://m#wi-fi 👇",
    L2,
    "vless://m#LTE 👇",
    L3,
    "vless://m#lte",
    L1,
])
UPPER_MARKERS = "\n".join([
    "vless://m#WI-FI",
    L1,
    "vless://m#LTE (МОБИЛЬНЫЙ ИНТЕРНЕТ)",
    L2,
])
BEFORE_MARKER = "\n".join([L1, "vless://m#Wi-Fi", L2, "vless://m#LTE", L3])
VALID_MARKER_LINK = "\n".join([
    "vless://m#Wi-Fi",
    L1,
    f"vless://{UUID}@lte.example.org:443?security=tls#LTE (мобильный интернет) ⬇️",
    L2,
])
BOM_TEXT = "\ufeff" + L1 + "\n" + L2
SKIPPED_ONLY_BAD = "\n".join([BAD1, BAD2, BAD3, L1])

FEED = [
    feed_case("plain-home", FEED_PLAIN, "home"),
    feed_case("plain-lte", FEED_PLAIN, "lte"),
    feed_case("both-dedup", "\n".join([L1, L2, L1, L3]), "both"),
    feed_case("auto-markers", FEED_AUTO, "auto"),
    feed_case("auto-percent-markers", FEED_PCT_MARKERS, "auto"),
    feed_case("auto-upper-markers", UPPER_MARKERS, "auto"),
    feed_case("auto-wifi-variants", WS_MARKERS, "auto"),
    feed_case("auto-before-marker-dropped", BEFORE_MARKER, "auto"),
    feed_case("auto-valid-link-marker-fragment", VALID_MARKER_LINK, "auto"),
    feed_case("home-ignores-markers", FEED_AUTO, "home"),
    feed_case("markers-skipped-in-home", "\n".join(["vless://m#Wi-Fi", L1]), "home"),
    feed_case("skipped-count", SKIPPED_ONLY_BAD, "home"),
    feed_case("non-vless-lines-ignored", "# head\n\n" + L1 + "\nnot a link\n" + L2, "both"),
    feed_case("crlf", MIXED_CRLF, "auto"),
    feed_case("bom-first-line-ignored", BOM_TEXT, "home"),
    feed_case("leading-spaces", "   " + L1 + "\n\t" + L2, "home"),
    feed_case("base64-padded", B64_PADDED, "auto"),
    feed_case("base64-unpadded", B64_UNPADDED, "auto"),
    feed_case("base64-whitespace", B64_SPACED, "auto"),
    feed_case("base64-dash-underscore", DU_ENC, "home"),
    feed_case("base64-plain-both", b64_variants(FEED_PLAIN)[1], "both"),
    feed_case("home-single-lte-named-link", L2, "home"),
    feed_case("lte-single-tls-link", L1, "lte"),
    feed_case("err-home-no-valid", "\n".join([BAD1, BAD2]), "home"),
    feed_case("err-lte-no-valid", "\n".join([BAD1, BAD3]), "lte"),
    feed_case("err-auto-missing-lte", "\n".join(["vless://m#Wi-Fi", L1]), "auto"),
    feed_case("err-auto-missing-home", "\n".join(["vless://m#LTE", L2]), "auto"),
    feed_case("err-auto-no-markers", FEED_PLAIN, "auto"),
    feed_case("err-both-no-valid", "\n".join([BAD1, BAD2]), "both"),
    feed_case("err-empty", "", "home"),
    feed_case("err-spaces-only", "   \n  ", "home"),
    feed_case("err-unknown-group", L1, "weird"),
    feed_case("err-invalid-base64", "!!!notbase64!!!", "home"),
    feed_case("err-base64-not-utf8", base64.urlsafe_b64encode(b"\xbe").decode(), "home"),
    feed_case("err-base64-no-links", base64.urlsafe_b64encode(b"hello world").decode(), "home"),
    feed_case("err-bad-vless-only", "vless://bad", "auto"),
]


# ---------------------------------------------------------------- normalize_routes

def nr_case(name, values, networks_only=False, service=None):
    res = ok_err(routes.normalize_routes, values, networks_only=networks_only, service=service)
    return {"name": name, "values": values, "networks_only": networks_only, "service": service, **res}


NORMALIZE = [
    nr_case("paste", ["https://Example.org/path, *.example.org;192.0.2.0/24\n2001:db8::1", "пример.рф"]),
    nr_case("empty-list", []),
    nr_case("only-separators", ["", "  ", ",", ";\n", " , ; "]),
    nr_case("domain-lower", ["EXAMPLE.ORG"]),
    nr_case("wildcard-prefix", ["*.EXAMPLE.org"]),
    nr_case("wildcard-trailing-dots", ["*.example.org.."]),
    nr_case("trailing-dot", ["example.org."]),
    nr_case("multi-trailing-dots", ["example.org.."]),
    nr_case("domain-prefix-is-ip-branch", ["domain:Example.ORG."]),
    nr_case("domain-prefix-ip-branch-2", ["DOMAIN:a.b.c"]),
    nr_case("wildcard-domain-prefix", ["*.domain:a.com"]),
    nr_case("dedupe-order", ["B.com", "b.com", "*.b.com", "https://B.com/"]),
    nr_case("separators-mixed", ["a.com,b.com;c.com\n d.com e.com"]),
    nr_case("cidr-v4", ["192.0.2.0/24"]),
    nr_case("cidr-v4-host32", ["192.0.2.1/32"]),
    nr_case("cidr-v4-zero", ["0.0.0.0/0"]),
    nr_case("cidr-v4-netmask", ["192.0.2.0/255.255.255.0"]),
    nr_case("cidr-v4-hostmask", ["192.0.2.0/0.0.0.255"]),
    nr_case("cidr-v4-leading-zero-prefix", ["192.0.2.0/024"]),
    nr_case("cidr-v6", ["2001:0db8::/32"]),
    nr_case("cidr-v6-full", ["2001:db8::1/128"]),
    nr_case("err-host-bits-v6-zero", ["2001:db8::/0"]),
    nr_case("ipv6-canonical", ["2001:0db8:0000:0000:0000:0000:0000:0001"]),
    nr_case("ipv6-canonical-tie", ["2001:DB8:0:0:1:0:0:1"]),
    nr_case("ipv4-mapped", ["::ffff:192.0.2.1"]),
    nr_case("ipv4-mapped-global", ["::FFFF:8.8.8.8"]),
    nr_case("ipv4-mapped-expanded", ["0:0:0:0:0:ffff:1.2.3.4"]),
    nr_case("ipv6-compat", ["::1.2.3.4"]),
    nr_case("unspecified-v6", ["::"]),
    nr_case("loopback-v6", ["::1"]),
    nr_case("loopback-v4", ["127.0.0.1"]),
    nr_case("public-ip", ["8.8.8.8"]),
    nr_case("idna-ru", ["пример.рф"]),
    nr_case("idna-ru-upper", ["ПРИМЕР.РФ"]),
    nr_case("idna-moscow", ["МОСКВА.РФ"]),
    nr_case("idna-de", ["münchen.de"]),
    nr_case("idna-de-sharp-s", ["straße.de"]),
    nr_case("idna-roman-numeral", ["Ⅻ.com"]),
    nr_case("idna-ligature", ["ﬁ.com"]),
    nr_case("idna-cjk", ["示例.中国"]),
    nr_case("idna-greek", ["ελλάδα.gr"]),
    nr_case("idna-soft-hyphen", ["a\u00adb.com"]),
    nr_case("idna-leading-hyphen-label", ["-пример.рф"]),
    nr_case("idna-trailing-hyphen-label", ["пример-.рф"]),
    nr_case("idna-mixed-case", ["ЕКА.teSt"]),
    nr_case("idna-rtl-arabic", ["موقع.مصر"]),
    nr_case("idna-rtl-hebrew", ["עברית.il"]),
    nr_case("err-idna-bidi-mixed-latin", ["aموقع.مصر"]),
    nr_case("err-idna-bidi-leading-digit", ["1موقع.مصر"]),
    nr_case("err-idna-bidi-trailing-digit", ["موقع1.مصر"]),
    nr_case("punycode-passthrough", ["xn--e1afmkfd.xn--p1ai"]),
    nr_case("punycode-tld", ["example.xn--p1ai"]),
    nr_case("punycode-weird-label", ["xn--zzz.com"]),
    nr_case("punycode-short-label", ["a.xn--ab"]),
    nr_case("punycode-hyphen-label", ["a.xn---a"]),
    nr_case("idna-trailing-dot", ["пример.рф."]),
    nr_case("url-plain", ["https://Example.org/path"]),
    nr_case("url-port", ["http://example.org:80/x"]),
    nr_case("url-bad-port-ignored", ["https://example.org:bad/x"]),
    nr_case("url-port-path-query-fragment", ["https://example.org:8443/path?q=1#f"]),
    nr_case("url-ipv6", ["http://[2001:4860:4860::8888]/"]),
    nr_case("url-ipv6-doc", ["https://[2001:0db8::1]/"]),
    nr_case("url-ipv6-mapped", ["http://[::ffff:192.0.2.1]/"]),
    nr_case("url-idna", ["https://пример.рф/x"]),
    nr_case("url-trailing-dot", ["https://example.org."]),
    nr_case("url-path-slashes", ["https://example.org/a/b/c"]),
    nr_case("networks-only-cidr", ["2001:db8::/32"], networks_only=True, service="discord"),
    nr_case("networks-only-ip", ["8.8.8.8"], networks_only=True, service="discord"),
    nr_case("networks-only-v6", ["::1"], networks_only=True, service="discord"),
    nr_case("err-host-bits-v4", ["192.0.2.1/24"]),
    nr_case("err-host-bits-v4-prefix", ["1.2.3.4/4"]),
    nr_case("err-host-bits-v6", ["2001:db8::1/64"]),
    nr_case("err-prefix-33", ["192.0.2.0/33"]),
    nr_case("err-prefix-129", ["2001:db8::/130"]),
    nr_case("err-prefix-empty", ["192.0.2.0/"]),
    nr_case("err-cidr-no-addr", ["/24"]),
    nr_case("err-ip-300", ["300.1.1.1"]),
    nr_case("err-ip-leading-zero", ["010.1.1.1"]),
    nr_case("err-ip-too-many", ["1.2.3.4.5"]),
    nr_case("err-ip-trailing-slash", ["8.8.8.8/"]),
    nr_case("err-zone", ["fe80::1%eth0"]),
    nr_case("err-bad-host-split", ["bad host"]),
    nr_case("err-url-userinfo", ["https://user:pass@example.org"]),
    nr_case("err-url-empty-user", ["https://@example.org/"]),
    nr_case("err-url-unclosed-bracket", ["http://[::1"]),
    nr_case("err-url-no-host", ["https://"]),
    nr_case("err-url-path-only", ["https:///path"]),
    nr_case("err-url-zone", ["http://[fe80::1%25eth0]/"]),
    nr_case("err-url-unclosed-bracket-2", ["http://[2001:db8::1"]),
    nr_case("err-ftp-scheme", ["ftp://example.org/x"]),
    nr_case("err-empty-label", ["a..b"]),
    nr_case("err-idna-dot-label", ["пример..рф"]),
    nr_case("err-idna-leading-dot", [".пример.рф"]),
    nr_case("err-idna-double-trailing-dot", ["пример.рф.."]),
    nr_case("err-underscore", ["a_b.com"]),
    nr_case("err-single-label", ["localhost"]),
    nr_case("err-leading-hyphen", ["-example.org"]),
    nr_case("err-trailing-hyphen", ["example-.org"]),
    nr_case("err-tld-one", ["example.o"]),
    nr_case("err-tld-digits", ["example.123"]),
    nr_case("err-label-64", ["a" * 64 + ".com"]),
    nr_case("ok-label-63", ["a" * 63 + ".com"]),
    nr_case("err-punycode-tld-short", ["a.xn--"]),
    nr_case("err-punycode-tld-one", ["a.xn--a"]),
    nr_case("err-punycode-label-hyphen", ["a.xn---"]),
    nr_case("err-only-punycode", ["xn--"]),
    nr_case("err-idna-single-label-error-item", ["münchen"]),
    nr_case("err-idna-tld-digits", ["тест.123"]),
    nr_case("err-networks-only-domain", ["example.org"], networks_only=True, service="discord"),
    nr_case("err-networks-only-geoip", ["geoip:telegram"], networks_only=True, service="telegram"),
    nr_case("err-geoip-unknown", ["geoip:unknown"]),
    nr_case("err-geoip-google-youtube", ["geoip:google"], service="youtube"),
    nr_case("err-geoip-telegram-service", ["geoip:telegram"], service="telegram"),
    nr_case("err-second-item", ["example.org", "300.1.1.1"]),
    nr_case("err-long-item-truncated", ["a" * 80 + ".com"]),
]


# ---------------------------------------------------------------- hostname

def host_case(name, value):
    return {"name": name, "input": value, **ok_err(routes.hostname, value)}


HOSTNAME = [
    host_case("domain", "example.org"),
    host_case("domain-upper", "EXAMPLE.ORG"),
    host_case("domain-mixed", "Sub.Example.CO.UK"),
    host_case("domain-single-char-label", "a.co"),
    host_case("domain-label-63", "a" * 63 + ".com"),
    host_case("domain-total-253", "a" * 63 + "." + "b" * 63 + "." + "c" * 63 + "." + "d" * 61),
    host_case("punycode-domain", "xn--e1afmkfd.xn--p1ai"),
    host_case("punycode-short-tld", "a.xn--ab"),
    host_case("punycode-hyphen-tld", "a.xn---a"),
    host_case("ipv4-public-1", "8.8.8.8"),
    host_case("ipv4-public-2", "1.1.1.1"),
    host_case("ipv4-public-3", "93.184.216.34"),
    host_case("ipv4-public-outside-172", "172.32.0.1"),
    host_case("ipv4-public-outside-192-168", "192.169.0.1"),
    host_case("ipv4-public-outside-198-18", "198.20.0.1"),
    host_case("ipv4-public-outside-100-64", "100.128.0.1"),
    host_case("ipv4-exception-9", "192.0.0.9"),
    host_case("ipv4-exception-10", "192.0.0.10"),
    host_case("ipv4-public-192-88-99", "192.88.99.1"),
    host_case("ipv6-public-1", "2001:4860:4860::8888"),
    host_case("ipv6-public-expanded", "2001:4860:4860:0:0:0:0:8888"),
    host_case("ipv6-public-zone", "2001:4860:4860::8888%eth0"),
    host_case("ipv6-mapped-public", "::ffff:8.8.8.8"),
    host_case("ipv6-nat64", "64:ff9b::8.8.8.8"),
    host_case("ipv6-exception-2001-3", "2001:3::1"),
    host_case("ipv6-exception-2001-1-1", "2001:1::1"),
    host_case("ipv6-exception-2001-1-2", "2001:1::2"),
    host_case("ipv6-exception-2001-20", "2001:20::1"),
    host_case("ipv6-exception-2001-4-112", "2001:4:112::1"),
    host_case("ipv6-exception-2001-30", "2001:30::1"),
    host_case("ipv6-outside-3fff", "3fff:1000::1"),
    host_case("ipv6-public-2", "2606:4700:4700::1111"),
    host_case("ipv6-compat", "::1.2.3.4"),
    host_case("err-domain-trailing-dot", "example.org."),
    host_case("err-domain-single-label", "localhost"),
    host_case("err-domain-tld-one", "a.c"),
    host_case("err-domain-label-64", "a" * 64 + ".com"),
    host_case("err-domain-total-254", "a" * 63 + "." + "b" * 63 + "." + "c" * 63 + "." + "d" * 62),
    host_case("err-domain-underscore", "a_b.com"),
    host_case("err-domain-leading-hyphen", "-a.com"),
    host_case("err-domain-trailing-hyphen", "a-.com"),
    host_case("err-domain-double-dot", "a..com"),
    host_case("err-domain-leading-space", " example.com"),
    host_case("err-domain-trailing-space", "example.com "),
    host_case("err-domain-newline", "example.com\n"),
    host_case("err-domain-unicode-direct", "пример.рф"),
    host_case("err-domain-tld-digits", "example.123"),
    host_case("err-domain-punycode-tld-short", "a.xn--"),
    host_case("err-domain-punycode-tld-one", "a.xn--a"),
    host_case("err-domain-punycode-tld-hyphen", "a.xn---"),
    host_case("err-domain-punycode-tld-long", "a.xn--" + "a" * 60),
    host_case("err-ipv4-unspecified", "0.0.0.0"),
    host_case("err-ipv4-private-10", "10.0.0.1"),
    host_case("err-ipv4-loopback", "127.0.0.1"),
    host_case("err-ipv4-linklocal", "169.254.0.1"),
    host_case("err-ipv4-private-172", "172.16.0.1"),
    host_case("err-ipv4-private-172-end", "172.31.255.255"),
    host_case("err-ipv4-192-0-0-1", "192.0.0.1"),
    host_case("err-ipv4-192-0-0-8", "192.0.0.8"),
    host_case("err-ipv4-192-0-0-11", "192.0.0.11"),
    host_case("err-ipv4-192-0-0-170-31", "192.0.0.170"),
    host_case("err-ipv4-192-0-0-171", "192.0.0.171"),
    host_case("err-ipv4-doc", "192.0.2.1"),
    host_case("err-ipv4-private-192-168", "192.168.1.1"),
    host_case("err-ipv4-benchmark", "198.18.0.1"),
    host_case("err-ipv4-benchmark-end", "198.19.255.255"),
    host_case("err-ipv4-doc-2", "198.51.100.1"),
    host_case("err-ipv4-doc-3", "203.0.113.1"),
    host_case("err-ipv4-multicast", "224.0.0.1"),
    host_case("err-ipv4-multicast-end", "239.255.255.255"),
    host_case("err-ipv4-reserved", "240.0.0.1"),
    host_case("err-ipv4-broadcast", "255.255.255.255"),
    host_case("err-ipv4-cgnat", "100.64.0.1"),
    host_case("err-ipv4-cgnat-end", "100.127.255.255"),
    host_case("err-ipv6-unspecified", "::"),
    host_case("err-ipv6-loopback", "::1"),
    host_case("err-ipv6-doc", "2001:db8::1"),
    host_case("err-ipv6-doc-zone", "2001:db8::1%x"),
    host_case("err-ipv6-teredo", "2001::1"),
    host_case("err-ipv6-2001-2", "2001:2::1"),
    host_case("err-ipv6-2001-1-3", "2001:1::3"),
    host_case("err-ipv6-2001-4-113", "2001:4:113::1"),
    host_case("err-ipv6-2002", "2002::1"),
    host_case("err-ipv6-3fff", "3fff::1"),
    host_case("err-ipv6-ula", "fc00::1"),
    host_case("err-ipv6-ula-fd", "fd00::1"),
    host_case("err-ipv6-linklocal", "fe80::1"),
    host_case("err-ipv6-linklocal-zone", "fe80::1%eth0"),
    host_case("err-ipv6-mapped-private", "::ffff:192.0.2.1"),
    host_case("err-ipv6-mapped-loopback", "::ffff:127.0.0.1"),
    host_case("err-ipv6-mapped-multicast", "::ffff:224.0.0.1"),
    host_case("err-ipv6-nat64-local", "64:ff9b:1::1"),
    host_case("err-ipv6-discard", "100::1"),
    host_case("err-ipv6-multicast", "ff02::1"),
    host_case("err-ipv6-multicast-ff00", "ff00::1"),
    host_case("err-ipv6-empty-zone", "fe80::1%"),
    host_case("err-ipv6-double-zone", "2001:db8::1%a%b"),
    host_case("err-ipv6-public-double-zone", "2001:4860:4860::8888%a%b"),
    host_case("err-ipv4-zone", "1.2.3.4%x"),
    host_case("err-ipv4-leading-zero", "008.8.8.8"),
]


# ---------------------------------------------------------------- route_targets

def rt_case(name, services, domains, networks):
    sites, ips = routes.route_targets(services, domains, networks)
    return {"name": name, "services": services, "domains": domains, "networks": networks,
            "sites": sites, "ips": ips}


ROUTE_TARGETS = [
    rt_case("empty", [], [], {}),
    rt_case("scope-example", ["youtube", "telegram"], ["example.org", "8.8.8.8"],
            {"youtube": ["2001:db8::/32"], "discord": ["192.0.2.0/24"]}),
    rt_case("company-no-geoip", ["twitter", "netflix", "telegram"], [], {}),
    rt_case("domain-classification",
            ["telegram"],
            ["192.0.2.0/24", "192.0.2.1/24", "2001:0db8::/32", "example.org", "8.8.8.8", "2001:db8::1", "::ffff:192.0.2.1"],
            {}),
    rt_case("dedupe", ["telegram", "telegram"], ["example.org", "example.org"],
            {"telegram": ["91.108.56.0/22", "198.51.100.0/24", "198.51.100.0/24"]}),
    rt_case("unknown-network-ignored", ["youtube"], [], {"discord": ["192.0.2.0/24"]}),
    rt_case("only-domains", [], ["example.org", "8.8.8.8", "192.0.2.1/24"], {}),
    rt_case("shared-not-dedicated", ["openai", "whatsapp"], ["example.org"], {}),
]


# ---------------------------------------------------------------- eligible

def enode(addr):
    return {"protocol": "vless",
            "settings": {"address": addr, "port": 443, "id": UUID, "encryption": "none", "flow": ""},
            "streamSettings": {"network": "tcp", "security": "tls",
                               "tlsSettings": {"serverName": addr, "fingerprint": "chrome"}}}


def prov(pid, priority=1, limit=0, home=None, lte=None):
    return {"id": pid, "priority": priority, "limit_gb": limit,
            "nodes": {"home": home or [], "lte": lte or []}}


def el_case(name, providers, usage, count, user, mode):
    py_providers = [{"id": p["id"], "priority": p["priority"], "limit_gb": p["limit_gb"],
                     "nodes": json.dumps(p["nodes"])} for p in providers]
    py_usage = {(u, pid): amount for u, pid, amount in usage}
    pools = [{"provider_id": pid, "nodes": nodes}
             for pid, nodes in routes.eligible(py_providers, py_usage, count, user, mode)]
    return {"name": name, "providers": providers, "usage": usage, "count": count,
            "user": user, "mode": mode, "pools": pools}


H1, H2, H3, L1N, L2N, L3N = (enode("home1.example.org"), enode("home2.example.org"),
                             enode("home3.example.org"), enode("lte1.example.org"),
                             enode("lte2.example.org"), enode("lte3.example.org"))

ELIGIBLE = [
    el_case("home-order", [
        prov(3, priority=2, home=[H3], lte=[L3N]),
        prov(1, priority=2, home=[H1], lte=[L1N]),
        prov(2, priority=1, home=[H2], lte=[L2N]),
        prov(4, priority=0, home=[], lte=[L3N]),
    ], [], 2, 1, "home"),
    el_case("lte-unlimited-first", [
        prov(1, priority=1, limit=10, lte=[L1N]),
        prov(2, priority=5, limit=0, lte=[L2N]),
        prov(3, priority=2, limit=0, lte=[L3N]),
    ], [], 2, 1, "lte"),
    el_case("lte-user-cap-under", [prov(1, priority=1, limit=10, lte=[L1N])],
            [[1, 1, 2.4]], 4, 1, "lte"),
    el_case("lte-user-cap-equal", [prov(1, priority=1, limit=10, lte=[L1N])],
            [[1, 1, 2.5]], 4, 1, "lte"),
    el_case("lte-user-cap-other-user-fits", [prov(1, priority=1, limit=10, lte=[L1N])],
            [[1, 1, 2.5], [2, 1, 0]], 4, 2, "lte"),
    el_case("lte-total-cap-under", [prov(1, priority=1, limit=10, lte=[L1N])],
            [[1, 1, 4], [2, 1, 5.9]], 2, 1, "lte"),
    el_case("lte-total-cap-equal", [prov(1, priority=1, limit=10, lte=[L1N])],
            [[1, 1, 5], [2, 1, 5]], 2, 1, "lte"),
    el_case("lte-total-cap-other-user", [prov(1, priority=1, limit=10, lte=[L1N])],
            [[1, 1, 5], [2, 1, 0]], 2, 2, "lte"),
    el_case("lte-zero-limit-ignores-usage", [prov(1, priority=1, limit=0, lte=[L1N])],
            [[1, 1, 100000]], 2, 1, "lte"),
    el_case("lte-missing-pool", [prov(1, priority=1, limit=0, home=[H1], lte=[])],
            [], 1, 1, "lte"),
    el_case("home-ignores-limits", [prov(1, priority=1, limit=0.5, home=[H1], lte=[L1N])],
            [[1, 1, 1000]], 2, 1, "home"),
    el_case("lte-float-division-under", [prov(1, priority=1, limit=10, lte=[L1N])],
            [[1, 1, 3.33]], 3, 1, "lte"),
    el_case("lte-float-division-equal", [prov(1, priority=1, limit=10, lte=[L1N])],
            [[1, 1, 10 / 3]], 3, 1, "lte"),
    el_case("lte-float-division-over", [prov(1, priority=1, limit=10, lte=[L1N])],
            [[1, 1, 3.34]], 3, 1, "lte"),
    el_case("lte-usage-other-provider", [prov(1, priority=1, limit=10, lte=[L1N]),
                                         prov(2, priority=2, limit=10, lte=[L2N])],
            [[1, 2, 9]], 1, 1, "lte"),
    el_case("lte-mixed-pools-order", [
        prov(1, priority=3, limit=5, lte=[L1N]),
        prov(2, priority=1, limit=5, lte=[L2N]),
        prov(3, priority=2, limit=0, lte=[]),
        prov(4, priority=2, limit=0, lte=[L3N]),
    ], [[1, 2, 5]], 2, 1, "lte"),
    el_case("empty-providers", [], [], 1, 1, "home"),
    el_case("user-cap-count-one", [prov(1, priority=1, limit=10, lte=[L1N])],
            [[1, 1, 9.9]], 1, 1, "lte"),
    el_case("lte-user-cap-exact-blocks-user", [prov(1, priority=1, limit=10, lte=[L1N, L2N], home=[H1])],
            [[1, 1, 5], [2, 1, 0]], 2, 1, "lte"),
    el_case("lte-empty-pool-home-present", [prov(1, priority=1, limit=0, home=[H1], lte=[])],
            [], 1, 1, "lte"),
]


# ---------------------------------------------------------------- build

def ntls(org="example.org"):
    return routes.vless(f"vless://{UUID}@{org}:443?security=tls&type=tcp")


def nws(org="example.org"):
    return routes.vless(f"vless://{UUID}@{org}:443?security=tls&type=ws&host={org}&path=%2Fws")


def ngrpc(org="example.org"):
    return routes.vless(f"vless://{UUID}@{org}:443?security=tls&type=grpc&serviceName=svc")


def nreality(org="example.org"):
    return routes.vless(f"vless://{UUID}@{org}:443?security=reality&pbk={PBK}&sid=ab&sni=www.example.net&type=tcp&flow=xtls-rprx-vision")


LEGACY = {"protocol": "vless",
          "settings": {"vnext": [{"address": "example.org", "port": 443,
                                  "users": [{"id": UUID, "encryption": "none", "flow": ""}]}]},
          "streamSettings": {"network": "tcp", "security": "tls",
                             "tlsSettings": {"serverName": "example.org"}}}


def build_case(name, exit_node, pools, services, domains, mobile, networks=None, ws_exit=None):
    py_pools = [(p["provider_id"], p["nodes"]) for p in pools]
    profile = routes.build(exit_node, py_pools, services, domains, mobile, networks or {}, ws_exit)
    return {"name": name, "exit": exit_node, "pools": pools, "services": services,
            "domains": domains, "mobile": mobile, "networks": networks or {},
            "ws_exit": ws_exit, "profile": profile}


def pool(pid, nodes):
    return {"provider_id": pid, "nodes": nodes}


BUILD = [
    build_case("minimal-home", ntls(), [], [], [], False, {}),
    build_case("minimal-mobile", ntls(), [], [], [], True, {}),
    build_case("exit-empty-streamsettings", {"streamSettings": {}}, [], [], [], False, {}),
    build_case("rules-scope", ntls(), [], ["youtube", "telegram"], ["example.org", "8.8.8.8"],
               True, {"youtube": ["2001:db8::/32"]}),
    build_case("rules-no-company-geoip", ntls(), [], ["twitter", "netflix", "telegram"], [], False, {}),
    build_case("one-pool-mixed", ntls(), [pool(7, [ntls("a.example.org"), nws("b.example.org")])],
               ["telegram"], ["example.org"], False, {}),
    build_case("one-pool-ws-exit", ntls("home.example.org"),
               [pool(7, [ntls("a.example.org"), nws("b.example.org")])],
               ["telegram"], ["example.org"], True, {},
               ws_exit=nws("relay.example.org")),
    build_case("two-tiers", ntls(), [pool(7, [ntls("a.example.org")]), pool(9, [ntls("b.example.org"), ntls("c.example.org")])],
               ["youtube"], ["example.org", "8.8.8.8"], False, {"youtube": ["2001:db8::/32"]}),
    build_case("three-tiers", ntls(), [pool(1, [ntls()]), pool(2, [ntls()]), pool(3, [ntls()])],
               [], [], True, {}),
    build_case("legacy-vnext-exit-and-node", LEGACY, [pool(5, [LEGACY])],
               ["telegram"], [], False, {}),
    build_case("grpc-node", ntls(), [pool(3, [ngrpc()])], [], [], False, {}),
    build_case("reality-exit-and-node", nreality("exit.example.org"),
               [pool(4, [nreality("node.example.org")])], ["telegram"], [], False, {}),
    build_case("empty-pool-tier", ntls(), [pool(5, [])], [], [], False, {}),
    build_case("ws-node-without-ws-exit", ntls(), [pool(2, [nws()])], [], [], False, {}),
    build_case("ws-node-mobile-no-ws-exit", ntls(), [pool(2, [nws()])], ["telegram"], [], True, {}),
    build_case("ws-exit-but-tcp-node", ntls(), [pool(2, [ntls()])], [], [], True, {},
               ws_exit=nws("relay.example.org")),
]


def main():
    data = {
        "vless": VLESS,
        "feed": FEED,
        "normalize_routes": NORMALIZE,
        "hostname": HOSTNAME,
        "route_targets": ROUTE_TARGETS,
        "eligible": ELIGIBLE,
        "build": BUILD,
    }
    OUT.write_text(json.dumps(data, ensure_ascii=False, indent=1) + "\n", encoding="utf-8")
    counts = ", ".join(f"{k}={len(v)}" for k, v in data.items())
    print(f"wrote {OUT} ({OUT.stat().st_size} bytes): {counts}")


if __name__ == "__main__":
    main()
