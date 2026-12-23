from fastapi.testclient import TestClient

from app.main import app

client = TestClient(app)


def test_health(monkeypatch):
    assert client.get("/health").json() == {"ok": True}


def test_studio_state_without_configuration_is_unavailable(monkeypatch):
    monkeypatch.delenv("STUDIO_INTERNAL_URL", raising=False)
    monkeypatch.delenv("STUDIO_SERVICE_TOKEN", raising=False)
    assert client.get("/studio/state").status_code == 503
