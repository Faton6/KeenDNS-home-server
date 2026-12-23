from fastapi.testclient import TestClient

from app import studio
from app.main import app

client = TestClient(app)


def test_health():
    assert client.get("/health").json() == {"ok": True}


def test_studio_state_without_configuration_is_unavailable():
    assert client.get("/studio/state").status_code == 503


def test_post_action_rejects_unknown_post(monkeypatch):
    async def fake_state(url, headers):
        return {"posts": []}

    monkeypatch.setattr(studio, "_hub_get_state", fake_state)
    monkeypatch.setenv("STUDIO_INTERNAL_URL", "http://hub")
    monkeypatch.setenv("STUDIO_SERVICE_TOKEN", "t" * 40)
    response = client.post("/studio/posts/1/action", json={"action": "reject", "rev": 1})
    assert response.status_code == 404


def test_post_action_rejects_stale_revision(monkeypatch):
    async def fake_state(url, headers):
        return {"posts": [{"id": 1, "rev": 2, "kind": "research", "data": {}}]}

    monkeypatch.setattr(studio, "_hub_get_state", fake_state)
    monkeypatch.setenv("STUDIO_INTERNAL_URL", "http://hub")
    monkeypatch.setenv("STUDIO_SERVICE_TOKEN", "t" * 40)
    response = client.post("/studio/posts/1/action", json={"action": "reject", "rev": 1})
    assert response.status_code == 409


def test_approve_builds_copy_and_targets(monkeypatch):
    calls = []

    async def fake_state(url, headers):
        return {
            "posts": [
                {"id": 7, "rev": 3, "kind": "research", "data": {"tg": "a", "x": "b", "li": "c"}}
            ]
        }

    async def fake_action(url, headers, body):
        calls.append(body)
        return {"ok": True}

    monkeypatch.setattr(studio, "_hub_get_state", fake_state)
    monkeypatch.setattr(studio, "_hub_post_action", fake_action)
    monkeypatch.setenv("STUDIO_INTERNAL_URL", "http://hub")
    monkeypatch.setenv("STUDIO_SERVICE_TOKEN", "t" * 40)
    response = client.post("/studio/posts/7/action", json={"action": "approve", "rev": 3})
    assert response.status_code == 200
    assert calls[0]["copy"] == {"tg": "a", "x": "b", "li": "c"}
    assert calls[0]["targets"] == ["tg", "x", "li"]
    assert calls[0]["id"] == 7 and calls[0]["rev"] == 3
