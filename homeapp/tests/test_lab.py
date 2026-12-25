from fastapi.testclient import TestClient

from app import lab
from app.main import app

client = TestClient(app)
TOKEN = {"Authorization": "Bearer " + "w" * 40}


def _env(monkeypatch):
    monkeypatch.setenv("HOMEAPP_WIDGET_TOKEN", "w" * 40)
    monkeypatch.setenv("HOMEAPP_OWNER_WRITES", "1")
    monkeypatch.setenv("LAB_URL", "http://lab.invalid")
    monkeypatch.setenv("LAB_TOKEN_READ", "r" * 40)
    monkeypatch.setenv("LAB_TOKEN_CONTROL", "c" * 40)


def test_lab_requires_widget_token(monkeypatch):
    _env(monkeypatch)
    assert client.get("/lab/hermes/status").status_code == 401
    assert client.get("/lab/hermes/status", headers={"Authorization": "Bearer nope"}).status_code == 401


def test_lab_status_proxy(monkeypatch):
    _env(monkeypatch)
    seen = {}

    def handler(request):
        seen["url"] = str(request.url)
        seen["auth"] = request.headers.get("authorization")
        return __import__("httpx").Response(200, json={"unit": {"active": "active"}, "profiles": ["prog"]})

    import httpx

    orig = httpx.AsyncClient
    monkeypatch.setattr(lab.httpx, "AsyncClient", lambda **kw: orig(transport=httpx.MockTransport(handler), **kw))
    response = client.get("/lab/hermes/status", headers=TOKEN)
    assert response.status_code == 200 and response.json()["profiles"] == ["prog"]
    assert seen["auth"] == "Bearer " + "r" * 40
    assert seen["url"] == "http://lab.invalid/hermes/status"


def test_lab_action_validation(monkeypatch):
    _env(monkeypatch)
    assert client.post("/lab/hermes/delete", headers=TOKEN).status_code == 422
    monkeypatch.setenv("HOMEAPP_OWNER_WRITES", "0")
    assert client.post("/lab/hermes/restart", headers=TOKEN).status_code == 403
    assert client.get("/lab/jobs/zzz", headers=TOKEN).status_code == 422


def test_orbit_user_with_catalog_reference(monkeypatch):
    import json
    import httpx

    _env(monkeypatch)
    monkeypatch.setenv("ORBIT_URL", "http://orbit.invalid")
    ref = "ab" * 16
    seen = []

    def handler(request):
        assert str(request.url) == "http://orbit.invalid/api"
        assert request.headers["X-Orbit"] == "1"
        seen.append(json.loads(request.content))
        return httpx.Response(200 if len(seen) == 1 else 409, json={"ok": len(seen) == 1})

    orig = httpx.AsyncClient
    monkeypatch.setattr(lab.httpx, "AsyncClient", lambda **kw: orig(transport=httpx.MockTransport(handler), **kw))
    payload = {"name": "Alias", "trusted_ref": ref}
    assert client.post("/lab/orbit/users", json=payload).status_code == 401
    assert client.post("/lab/orbit/users", headers=TOKEN, json=payload).status_code == 200
    assert seen == [{"action": "user", "data": "", **payload}]
    assert client.post("/lab/orbit/users", headers=TOKEN, json=payload).status_code == 409


def test_lab_job_id_validation(monkeypatch):
    _env(monkeypatch)
    assert client.get("/lab/jobs/abc", headers=TOKEN).status_code == 422
    assert client.get("/lab/jobs/" + "a" * 12, headers=TOKEN).status_code in (200, 404, 502)


def test_updates_endpoints(monkeypatch):
    _env(monkeypatch)
    import httpx

    seen = []

    def handler(request):
        seen.append((request.method, str(request.url)))
        if request.method == "POST":
            return httpx.Response(202, json={"job_id": "a" * 12, "state": "running", "action": "update/hub"})
        return httpx.Response(200, json={"targets": [], "fix": None, "fix_enabled": True})

    orig = httpx.AsyncClient
    monkeypatch.setattr(lab.httpx, "AsyncClient", lambda **kw: orig(transport=httpx.MockTransport(handler), **kw))
    response = client.get("/lab/updates/status", headers=TOKEN)
    assert response.status_code == 200 and response.json()["fix_enabled"] is True
    assert client.post("/lab/updates/hub", headers=TOKEN).status_code == 202
    assert client.post("/lab/updates/hub/fix", headers=TOKEN).status_code == 202
    assert client.post("/lab/updates/evil", headers=TOKEN).status_code == 422
    assert client.post("/lab/updates/evil/fix", headers=TOKEN).status_code == 422
    assert ("POST", "http://lab.invalid/updates/hub") in seen
    assert ("POST", "http://lab.invalid/updates/hub/fix") in seen


def test_modules_endpoints(monkeypatch):
    _env(monkeypatch)
    import httpx

    seen = []

    def handler(request):
        seen.append((request.method, str(request.url), request.content.decode()))
        if request.method == "POST":
            return httpx.Response(200, json={"ok": True, "name": "orbit", "state": "on"})
        return httpx.Response(200, json={"ok": True, "modules": [], "always_on": [{"name": "immich"}]})

    orig = httpx.AsyncClient
    monkeypatch.setattr(lab.httpx, "AsyncClient", lambda **kw: orig(transport=httpx.MockTransport(handler), **kw))
    response = client.get("/lab/modules/status", headers=TOKEN)
    assert response.status_code == 200 and response.json()["ok"] is True
    assert client.post("/lab/modules/orbit/on", headers=TOKEN, json={"hours": 2, "days": 1}).status_code == 200
    import json

    assert any(
        method == "POST" and url == "http://lab.invalid/modules/orbit/on"
        and json.loads(body) == {"hours": 2, "days": 1}
        for method, url, body in seen
    )
    assert client.post("/lab/modules/orbit/off", headers=TOKEN).status_code == 200
    assert client.post("/lab/modules/orbit/on", headers=TOKEN, json={"hours": 0, "days": 0}).status_code == 200
    assert client.post("/lab/modules/immich/off", headers=TOKEN).status_code == 422
    assert client.post("/lab/modules/evil/on", headers=TOKEN).status_code == 422
    assert client.post("/lab/modules/orbit/explode", headers=TOKEN).status_code == 422
    assert client.post("/lab/modules/orbit/on", headers=TOKEN, json={"hours": 999}).status_code == 422
    assert client.post("/lab/modules/orbit/on", headers=TOKEN, json={"bogus": 1}).status_code == 422


def test_network_status_proxy(monkeypatch):
    _env(monkeypatch)
    import httpx

    seen = []

    def handler(request):
        seen.append((request.method, str(request.url)))
        return httpx.Response(200, json={"ok": True, "gateway": {"ip": "192.168.1.1", "ok": True, "rtt_ms": 1.0},
                                         "clients": [], "count": 0})

    orig = httpx.AsyncClient
    monkeypatch.setattr(lab.httpx, "AsyncClient", lambda **kw: orig(transport=httpx.MockTransport(handler), **kw))
    response = client.get("/lab/network/status", headers=TOKEN)
    assert response.status_code == 200 and response.json()["ok"] is True
    assert ("GET", "http://lab.invalid/network/status") in seen
