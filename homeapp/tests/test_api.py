import pytest
from fastapi.testclient import TestClient

from app import studio
from app.main import app


@pytest.fixture
def ctx(monkeypatch, tmp_path):
    for k, v in {
        "STUDIO_INTERNAL_URL": "http://hub",
        "STUDIO_SERVICE_TOKEN": "s" * 40,
        "HOMEAPP_WIDGET_TOKEN": "w" * 40,
        "HOMEAPP_OWNER_WRITES": "1",
        "IDEA_DATABASE": str(tmp_path / "ideas.sqlite"),
    }.items():
        monkeypatch.setenv(k, v)
    calls = []
    data = dict(
        zone="UTC",
        research=[1, 10],
        media=[0, 12],
        links=["sensitive"],
        integrations={"Immich": True, "Hermes Gateway": True},
        channels={"tg": "sensitive"},
        posts=[
            dict(
                id=1,
                rev=3,
                kind="research",
                state="review",
                data=dict(tg="a", x="b", li="c"),
            ),
            dict(
                id=2,
                rev=1,
                kind="media",
                state="review",
                data=dict(ig="d", files=["sensitive"]),
            ),
        ],
        jobs=[dict(id=7, status="done", kind="media", note="sensitive")],
    )

    async def fake(url, headers, path, body=None):
        if path.partition("?")[0] == "/state":
            return data
        assert path == "/action"
        calls.append(body)
        return {"ok": True}

    monkeypatch.setattr(studio, "_hub_request", fake)
    return TestClient(app, headers={"Authorization": "Bearer " + "w" * 40}), data, calls


def test_access(ctx, monkeypatch):
    client, _, calls = ctx
    guest = TestClient(app)
    assert guest.get("/health").json() == {"ok": True}
    for path in ("/studio/state", "/studio/ideas", "/studio/courses"):
        assert guest.get(path).status_code == 401
        assert guest.get(path, headers={"Authorization": "Bearer " + "s" * 40}).status_code == 401
    assert "sensitive" not in client.get("/studio/state").text
    monkeypatch.delenv("HOMEAPP_OWNER_WRITES")
    assert client.post("/studio/posts/1/action", json=dict(rev=3, action="reject")).status_code == 403
    monkeypatch.delenv("HOMEAPP_WIDGET_TOKEN")
    assert client.get("/studio/state").status_code == 503
    assert not calls


def test_forbid_relay_and_schedule(ctx):
    client, _, calls = ctx
    assert client.post("/studio/action", json={"action": "approve"}).status_code == 404
    for extra in (
        dict(action="approve"),
        dict(action="settings"),
        dict(action="resolve"),
        dict(action="reject", targets=["tg"]),
        dict(action="cancel", rev=True),
    ):
        assert client.post("/studio/posts/1/action", json={"rev": 3, **extra}).status_code == 422
    assert client.post("/studio/posts/1/action", json=dict(rev=3, action="restore")).status_code == 409
    assert client.post("/studio/posts/5/action", json=dict(rev=1, action="reject")).status_code == 404
    assert client.post("/studio/posts/1/action", json=dict(rev=1, action="reject")).status_code == 409
    assert calls == []


def test_save_preserves_channel_and_files(ctx):
    c, _, calls = ctx
    for params in (
        {"text": "  "},
        {"text": "z" * 281},
        {"channel": "ig"},
        {"files": []},
        {"action": "approve"},
    ):
        assert (
            c.post(
                "/studio/posts/1/save",
                json={"rev": 3, "channel": "x", "text": "v", **params},
            ).status_code
            >= 400
        )
    assert not calls
    assert c.post("/studio/posts/1/save", json=dict(rev=3, channel="x", text=" v ")).is_success
    assert calls.pop() == dict(id=1, rev=3, action="save", copy=dict(tg="a", x="v", li="c"))
    assert c.post("/studio/posts/2/save", json=dict(rev=1, channel="ig", text="caption")).is_success
    assert calls.pop() == dict(id=2, rev=1, action="save", copy=dict(ig="caption"), files=["sensitive"])


def test_jobs(ctx):
    c, s, calls = ctx
    for kind in ("paper", "win", "project"):
        assert c.post("/studio/generate", json=dict(kind=kind, note="topic")).is_success
        assert calls.pop() == dict(action="generate", kind="research", note=f"/{kind} topic")
    assert c.post("/studio/retry", json=dict(id=7)).status_code == 409
    s["integrations"] = {}
    assert c.post("/studio/generate", json=dict(kind="paper", note="")).status_code == 409
    assert not calls


def test_ideas(ctx):
    c, _, calls = ctx
    for note in ("Some  Idea", "some idea"):
        assert c.post("/studio/ideas", json=dict(kind="project", note=note)).is_success
    rows = c.get("/studio/ideas").json()["ideas"]
    assert len(rows) == 1 and not rows[0]["archived"]
    assert c.post("/studio/ideas/1/archive").is_success
    assert c.get("/studio/ideas").json()["ideas"][0]["archived"] == 1
    assert not calls


def test_filtered_queue_and_private_errors(ctx):
    c, data, _ = ctx
    data["posts"][:0] = [dict(data["posts"][0], id=n + 10) for n in range(13)]
    data["jobs"][0]["status"] = "Готово 1 из 2 · Файл больше 600 МБ · private"
    result = c.get("/studio/state", params=dict(section="media", q="D", page=2)).json()
    assert result["pages"] == 1 and result["posts"][0]["key"] == "2"
    assert result["jobs"][0]["status"] == "Готово 1 из 2 · Файл больше 600 МБ"
    assert "private" not in str(result)
    assert c.get("/studio/state?section=archive").json()["posts"] == []


def test_inbox_paging_and_restore(ctx):
    c, _, _ = ctx
    for i in range(51):
        assert c.post("/studio/ideas", json=dict(kind="project", note=str(i))).is_success
    assert c.get("/studio/ideas?page=5").json()["ideas"][-1]["id"] == 1
    assert c.post("/studio/ideas/1/archive").is_success
    assert c.get("/studio/ideas?view=archive").json()["ideas"][0]["id"] == 1
    restored = c.post("/studio/ideas", json=dict(kind="project", note="0")).json()
    assert restored["id"] == 1 and restored["result"] == "restored"
    assert c.get("/studio/ideas").json()["ideas"][0]["id"] == 1


def test_safe_progress_and_links(ctx, monkeypatch):
    client, data, _ = ctx
    monkeypatch.setenv("STUDIO_PUBLIC_URL", "https://studio.example.org/")
    data["jobs"][0].update(status="running", note="Обработка подборки 2 из 4")
    data["posts"][0]["data"]["source"] = "https://example.org/source"
    result = client.get("/studio/state").json()
    assert result["jobs"][0]["status"] == "Обработка подборки 2 из 4"
    assert result["publicUrl"] == "https://studio.example.org"
    assert result["posts"][0]["sourceLink"] == "https://example.org/source"
    data["jobs"][0]["note"] += " private text"
    assert client.get("/studio/state").json()["jobs"][0]["status"] == "В работе"
