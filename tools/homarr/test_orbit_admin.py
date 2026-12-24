import json
import os
import urllib.error
import urllib.request

TOKEN = os.environ.get("HOMEAPP_WIDGET_TOKEN", "")
BASE = "http://127.0.0.1:8080"
OP = urllib.request.build_opener(urllib.request.ProxyHandler({}))
L1 = "vless://11111111-1111-4111-8111-111111111111@example.com:443?security=tls&type=ws&path=%2Fws&sni=example.com#a"
L2 = "vless://22222222-2222-4222-8222-222222222222@example.org:443?security=tls&type=ws&path=%2Fws&sni=example.org#b"


def call(method, path, body=None):
    headers = {"Authorization": "Bearer " + TOKEN}
    data = None
    if body is not None:
        data = json.dumps(body).encode()
        headers["Content-Type"] = "application/json"
    req = urllib.request.Request(BASE + path, data=data, headers=headers, method=method)
    try:
        r = OP.open(req, timeout=30)
        return r.status, r.read().decode()
    except urllib.error.HTTPError as e:
        return e.code, e.read().decode()[:200]


def state():
    return json.loads(call("GET", "/lab/orbit/state")[1])


print("state:", state()["users"].__len__(), state()["providers"].__len__(), "enabled", state()["enabled"])
print("add user:", call("POST", "/lab/orbit/users", {"name": "adm-test", "endpoint": L1}))
u = next(x for x in state()["users"] if x["name"] == "adm-test")
uid = u["id"]
print("user id", uid)
print("rotate:", call("POST", f"/lab/orbit/users/{uid}/rotate")[0])
print("link changed:", next(x for x in state()["users"] if x["id"] == uid)["link"] != u["link"])
print("endpoint replace:", call("POST", f"/lab/orbit/users/{uid}/endpoint", {"endpoint": L2})[0])
print("add provider:", call("POST", "/lab/orbit/providers", {"name": "adm-prov", "data": L1, "mode": "both", "priority": 3, "cap": 10}))
p = next(x for x in state()["providers"] if x["name"] == "adm-prov")
pid = p["id"]
print("provider id", pid, "counts", p["counts"])
print("edit provider:", call("POST", f"/lab/orbit/providers/{pid}/edit", {"priority": 4, "cap": 20})[0])
p2 = next(x for x in state()["providers"] if x["id"] == pid)
print("edited:", p2["priority"], p2["cap"])
print("usage save:", call("POST", "/lab/orbit/usage", {"uid": uid, "pid": pid, "amount": 2.5})[0])
print("usage value:", next(x for x in state()["users"] if x["id"] == uid)["usage"].get(str(pid)))
print("usage reset:", call("POST", f"/lab/orbit/providers/{pid}/reset")[0])
print("usage after reset:", next(x for x in state()["users"] if x["id"] == uid)["usage"].get(str(pid)))
print("refresh static provider (expect 400):", call("POST", f"/lab/orbit/providers/{pid}/refresh")[0])
print("rules change:", call("POST", "/lab/orbit/rules", {"services": "telegram, youtube", "domains": "", "modern": "0"})[0], state()["enabled"])
print("rules bad:", call("POST", "/lab/orbit/rules", {"services": "nope", "domains": "", "modern": "0"})[0])
print("rules restore:", call("POST", "/lab/orbit/rules", {"services": "telegram,instagram,youtube", "domains": "", "modern": "0"})[0], state()["enabled"])
print("remove provider:", call("POST", f"/lab/orbit/providers/{pid}/remove")[0])
print("remove user:", call("POST", f"/lab/orbit/users/{uid}/remove")[0])
final = state()
print("final:", len(final["users"]), len(final["providers"]), "enabled", final["enabled"], "modern", final["modern"])
