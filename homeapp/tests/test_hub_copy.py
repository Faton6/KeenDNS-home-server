"""Optional contract test against the adjacent Studio checkout, entirely in process."""

from functools import partial
from importlib import import_module
import os
from pathlib import Path
import socket
import sys

import httpx
import pytest
from fastapi.testclient import TestClient

from app.main import app

HUB = Path(__file__).resolve().parents[2] / "hub"
pytestmark = pytest.mark.skipif(not (HUB / "server.py").is_file(), reason="Studio checkout absent")


@pytest.fixture
def isolated_studio(monkeypatch, tmp_path):
    pytest.importorskip("requests", reason="Studio dependency not installed")
    # Do not load .env, operator credentials, the actual data volume or the
    # shipped first publication. A send would be possible on this dummy config.
    config = {
        "DATA": str(tmp_path),
        "LIVE": "1",
        "STUDIO_INTERNAL_URL": "http://studio.invalid",
        "STUDIO_SERVICE_TOKEN": "s" * 40,
        "HOMEAPP_WIDGET_TOKEN": "w" * 40,
        "HOMEAPP_OWNER_WRITES": "1",
        "HERMES_URL": "https://model.invalid",
        "HERMES_KEY": "dummy",
        "IMMICH_KEY": "dummy",
        "TG_BOT": "dummy",
        "TG_CHANNEL": "dummy",
    }
    monkeypatch.setattr(os, "environ", config)
    monkeypatch.setattr(sys, "dont_write_bytecode", True)
    monkeypatch.syspath_prepend(str(HUB))

    def forbidden(*args, **kwargs):
        pytest.fail("unexpected network, worker or publication in isolated Studio")

    monkeypatch.setattr(socket.socket, "connect", forbidden)
    monkeypatch.setattr(socket, "getaddrinfo", forbidden)
    # Hub modules use absolute imports. Undo all seven, even if they did not
    # previously exist, so no later tests retain this temporary database.
    for name in ("sources", "jobs", "publish", "study", "coursekit", "connections", "server"):
        monkeypatch.setitem(sys.modules, name, None)
        del sys.modules[name]
    server = import_module("server")
    jobs = server.j
    assert Path(server.__file__).resolve() == HUB / "server.py"
    assert jobs.DATA == tmp_path
    for method in ("publish", "notify", "telegram", "start", "dispatch", "generate", "bot"):
        monkeypatch.setattr(jobs, method, forbidden)
    monkeypatch.setattr(server.study, "start", forbidden)
    draft = {"title": "Synthetic", "tg": "text", "x": "short", "li": "long"}
    monkeypatch.setattr(jobs, "research", lambda note, history: draft.copy())
    jobs.init()
    with jobs.db() as db:
        jobs.add(db, "media", {"title": "Photo", "ig": "caption", "files": ["a.jpg", "b.jpg"]})
        jobs.add(db, "research", draft)
        db.execute(
            "UPDATE posts SET state='scheduled', due=4102444800, targets=? WHERE id=3",
            (jobs.dump({"tg": "pending"}),),
        )
        db.execute("INSERT INTO jobs(kind,note,status) VALUES('research','/win private','failed')")

    # Exercise the actual HTTP client, bearer header and WSGI routing, replacing
    # only the network hop. No listener or hub background loop is started.
    def bridge(req):
        assert req.url.host == "studio.invalid" and req.url.path in ("/state", "/action", "/study")
        with httpx.Client(transport=httpx.WSGITransport(app=server.app), trust_env=False) as local:
            response = local.send(req)
            return httpx.Response(response.status_code, content=response.content, headers=response.headers)

    monkeypatch.setattr(
        httpx, "AsyncClient", partial(httpx.AsyncClient, transport=httpx.MockTransport(bridge))
    )
    with TestClient(app, headers={"Authorization": "Bearer " + config["HOMEAPP_WIDGET_TOKEN"]}) as client:
        yield client, server


def test_real_hub_edits_transitions_and_queue(isolated_studio):
    client, server = isolated_studio
    assert server.state()["live"] and server.state()["configured"]["tg"]

    def post(pid):
        return next(p for p in server.state()["posts"] if p["id"] == pid)

    def send(path, payload, expected=200):
        response = client.post("/studio/" + path, json=payload)
        assert response.status_code == expected, response.text

    send("posts/1/save", {"channel": "tg", "text": "  Edited  ", "rev": 1})
    send("posts/1/save", {"channel": "tg", "text": "Stale", "rev": 1}, 409)
    assert post(1)["rev"] == 2 and post(1)["data"] == {
        "title": "Synthetic",
        "tg": "Edited",
        "x": "short",
        "li": "long",
    }
    send("posts/1/action", {"action": "reject", "rev": 2})
    assert post(1)["state"] == "rejected"
    send("posts/1/action", {"action": "restore", "rev": 3})
    assert post(1)["state"] == "review" and post(1)["rev"] == 4
    send("posts/2/save", {"channel": "ig", "text": "Updated", "rev": 1})
    assert post(2)["data"] == {"title": "Photo", "ig": "Updated", "files": ["a.jpg", "b.jpg"]}
    send("posts/3/action", {"action": "cancel", "rev": 1})
    assert post(3)["rev"] == 2

    send("posts/1/action", {"action": "approve", "rev": 4}, 422)
    send(
        "action", {"id": 1, "action": "approve", "rev": 4, "targets": ["tg"], "copy": post(1)["data"]}, 404
    )
    send("posts/1/save", {"channel": "tg", "text": "Edited", "rev": 4, "targets": ["tg"]}, 422)
    assert post(1)["rev"] == 4
    send("generate", {"kind": "project", "note": "draft only"})
    send("retry", {"id": 1})
    send("retry", {"id": 2}, 409)
    state = server.state()
    assert [(j["kind"], j["note"]) for j in state["jobs"] if j["status"] == "queued"] == [
        ("research", "/win private"),
        ("research", "/project draft only"),
    ]
    assert all(p["state"] == "review" and not p["targets"] and p["due"] is None for p in state["posts"])
    result = client.get("/studio/state")
    assert result.status_code == 200 and "private" not in result.text


def test_real_hub_rechecks_revision_under_lock(isolated_studio, monkeypatch):
    client, server = isolated_studio
    action = server.j.action

    def competing_edit(req):
        # Another editor commits after the adapter's GET and before the
        # adapter's POST reaches the transaction in jobs.action.
        action(
            {
                "action": "save",
                "id": 1,
                "rev": 1,
                "copy": {"tg": "Other editor", "x": "short", "li": "long"},
            }
        )
        action(req)

    monkeypatch.setattr(server.j, "action", competing_edit)
    reply = client.post("/studio/posts/1/save", json={"rev": 1, "channel": "tg", "text": "Stale"})
    assert reply.status_code == 409
    latest = next(p for p in server.state()["posts"] if p["id"] == 1)
    assert latest["rev"] == 2 and latest["data"]["tg"] == "Other editor"


def test_real_hub_study_read_only(isolated_studio):
    client, server = isolated_studio
    assert client.get("/studio/courses", headers={"Authorization": ""}).status_code == 401
    assert client.get("/studio/courses").json()["courses"] == []
    cid = server.study.demo()["id"]
    for index in range(4):
        server.study.handle({"op": "answer", "id": cid, "idx": 0, "index": index, "turn": 0, "answer": 0})
    before = server.study.handle({"op": "catalog"})
    book = client.get("/studio/courses").json()
    assert book["courses"][0]["lessons"][0]["attempts"] == 1
    assert book["history"][0]["total"] == 4
    path = f"/studio/courses/{cid}/lessons/0"
    assert client.get(path, headers={"Authorization": ""}).status_code == 401
    lesson = client.get(path).json()
    assert set(lesson) == {"sections"}
    assert [part["label"] for part in lesson["sections"]] == [
        "Теория", "Пример", "Задание", "Решение", "По шагам", "Термины", "Что прочитать"
    ]
    assert all(set(part) == {"label", "text"} for part in lesson["sections"])
    assert server.study.handle({"op": "catalog"}) == before
