from unittest.mock import AsyncMock, patch

from fastapi.testclient import TestClient

from app.main import app

client = TestClient(app)
AUTH = {"Authorization": "Bearer " + "w" * 40}
URL = "/lab/catalog"


def test_access(monkeypatch):
    monkeypatch.setenv("HOMEAPP_WIDGET_TOKEN", "w" * 40)
    monkeypatch.setenv("HOMEAPP_OWNER_WRITES", "0")
    assert client.get(URL).status_code == 401
    for action in ("/plan", "/domain", "/install"):
        assert client.post(URL + action, json={}).status_code == 401
        assert client.post(URL + action, json={}, headers=AUTH).status_code == 403


def test_catalog_validation(monkeypatch):
    monkeypatch.setenv("HOMEAPP_WIDGET_TOKEN", "w" * 40)
    monkeypatch.setenv("HOMEAPP_OWNER_WRITES", "1")
    plan = dict(id="ntfy", port=12586)
    with patch("app.catalog.call", new=AsyncMock(return_value={"ok": True})) as call:
        for body in (dict(plan, port=80), dict(plan, id="--help"), dict(plan, command="shell")):
            assert client.post(URL + "/plan", headers=AUTH, json=body).status_code == 422
        assert client.post(URL + "/install", headers=AUTH, json=plan).status_code == 422
        call.assert_not_called()
        assert client.get(URL, headers=AUTH).json() == {"ok": True}
        assert client.post(URL + "/plan", headers=AUTH, json=plan).status_code == 200
        assert client.post(URL + "/install", headers=AUTH, json=dict(plan, revision=3, confirm=True)).status_code == 202
        assert client.post(URL + "/domain", headers=AUTH, json=dict(plan, dns="news", active=False)).status_code == 200
        assert [x.args[0] for x in call.await_args_list] == ["catalog", "plan", "install", "domain"]
