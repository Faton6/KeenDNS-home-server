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


def test_lab_job_id_validation(monkeypatch):
    _env(monkeypatch)
    assert client.get("/lab/jobs/abc", headers=TOKEN).status_code == 422
    assert client.get("/lab/jobs/" + "a" * 12, headers=TOKEN).status_code in (200, 404, 502)
