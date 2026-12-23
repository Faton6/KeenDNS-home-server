import httpx
from fastapi.testclient import TestClient
from app import chat


def _mock(monkeypatch, urls):
    def fake(req):
        if req.url.path == "/api/auth/session":
            assert "authorization" not in req.headers
            return httpx.Response(200, json={"user": {"id": "owner"}})
        urls.append(req.url.path)
        assert req.headers["authorization"] == "Bearer fixture" and "cookie" not in req.headers
        return httpx.Response(200, text='data: {"choices":[{"delta":{"content":"hi"}}]}\n\ndata: [DONE]\n\n')

    orig = httpx.AsyncClient
    monkeypatch.setattr(chat.httpx, "AsyncClient", lambda **kw: orig(transport=httpx.MockTransport(fake), **kw))


def _env(monkeypatch, tmp_path):
    monkeypatch.setenv("CHAT_DB", str(tmp_path / "db"))
    monkeypatch.setenv("CHAT_OWNER", "owner")
    monkeypatch.setenv("CHAT_KEY", "fixture")
    monkeypatch.setenv("CHAT_PROFILES", "prog,research")


def test_private_stream(tmp_path, monkeypatch):
    _env(monkeypatch, tmp_path)
    urls = []
    client = TestClient(chat.app, base_url=chat.ORIGIN)
    assert client.get("/").status_code == 401
    assert client.post("/send", json={"text": "demo", "thread": ""}).status_code == 403
    client.cookies.set("homarr.session-token", "dummy")
    _mock(monkeypatch, urls)
    client.headers.update({"origin": chat.ORIGIN, "x-home-chat": "1"})
    assert client.get("/").status_code == 200
    reply = client.post("/send", json={"thread": "", "text": "demo"})
    assert '"chunk": "hi"' in reply.text
    assert urls == ["/v1/chat/completions"]
    thread = client.post("/history").json()["chats"][0]["thread"]
    assert client.post("/history?thread=" + thread).json()["turns"][0]["reply"] == "hi"
    monkeypatch.setenv("CHAT_OWNER", "other")
    assert client.post("/history").status_code == 403


def test_profile_routing(tmp_path, monkeypatch):
    _env(monkeypatch, tmp_path)
    urls = []
    client = TestClient(chat.app, base_url=chat.ORIGIN)
    client.cookies.set("homarr.session-token", "dummy")
    _mock(monkeypatch, urls)
    client.headers.update({"origin": chat.ORIGIN, "x-home-chat": "1"})
    assert client.post("/send", json={"thread": "", "text": "demo", "profile": "prog"}).status_code == 200
    assert urls == ["/p/prog/v1/chat/completions"]
    assert client.post("/send", json={"thread": "", "text": "demo", "profile": "root"}).status_code == 422
    thread = client.post("/history").json()["chats"][0]["thread"]
    turn = client.post("/history?thread=" + thread).json()["turns"][0]
    assert turn["profile"] == "prog"
    assert client.post("/history").json()["chats"][0]["profile"] == "prog"
