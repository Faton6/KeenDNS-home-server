import pytest
from fastapi import FastAPI
from fastapi.testclient import TestClient

from app import learning


@pytest.fixture
def study(monkeypatch):
    rows = [
        {
            "id": i,
            "title": f"Курс {i}",
            "done": 0,
            "total": 2,
            "status": "ready",
            "archived": int(i == 1),
            "brief": "private",
            "error": "private",
            "lessons": [
                {
                    "idx": 0,
                    "title": "Урок",
                    "ready": True,
                    "passed": False,
                    "terms": ["private"],
                    "attempts": 1,
                    "review": True,
                    "answered": 2,
                    "due": "2026-12-23",
                }
            ],
        }
        for i in range(1, 7)
    ]
    history = [{"day": "2026-12-23", "score": 2, "total": 4, "cid": 1, "idx": 0, "answers": "private"}] * 25
    data = {
        "catalog": {"courses": rows, "history": history, "sync": "private"},
        "read": {
            "theory": "Материал",
            "example": "Пример",
            "practice": "Задание",
            "solution": "Решение",
            "quiz": ["private"],
            "answers": ["private"],
            "terms": [["A", "B", "C"]],
            "walk": [["1", "2", "3", "4"]],
            "readings": [["Издание", "Статья", "Глава", "Вопрос", "https://private"]],
            "record": {"picks": "private"},
        },
    }
    calls = []

    async def request(url, headers, path, body):
        assert path == "/study"
        calls.append(body)
        return data[body["op"]]

    monkeypatch.setattr(learning, "_hub_client", lambda: ("http://hub", {}))
    monkeypatch.setattr(learning, "_hub_request", request)
    app = FastAPI()
    app.include_router(learning.router)
    return TestClient(app), data, calls


def test_catalog_is_bounded_and_only_forwards_catalog(study):
    client, data, calls = study
    first = client.get("/studio/courses?op=create")
    assert first.status_code == 200 and "private" not in first.text
    catalog = first.json()
    assert catalog["pages"] == 2 and len(catalog["history"]) == 20
    assert catalog["history"][0]["course"] == "Курс 1"
    assert [course["id"] for course in catalog["courses"]] == [2, 3, 4, 5]
    assert catalog["courses"][0]["lessons"][0]["attempts"] == 1
    tail = client.get("/studio/courses?page=2").json()
    assert [course["id"] for course in tail["courses"]] == [6, 1]
    assert tail["courses"][1]["archived"] and not tail["history"]
    assert calls == [{"op": "catalog"}] * 2
    data["catalog"] = {"courses": [], "history": []}
    assert client.get("/studio/courses").json()["courses"] == []


def test_lesson_omits_answers_and_does_not_change_progress(study):
    client, _, calls = study
    r = client.get("/studio/courses/4/lessons/0?op=answer")
    assert r.status_code == 200 and "private" not in r.text
    assert len(r.json()["sections"]) == 7
    assert r.json()["sections"][0]["text"] == "Материал"
    assert calls == [{"op": "read", "id": 4, "idx": 0}]


def test_invalid_or_write_requests_never_reach_hub(study):
    client, _, calls = study
    for path in ["?page=0", "/0/lessons/0", "/2/lessons/-1", "/2/lessons/16"]:
        assert client.get("/studio/courses" + path).status_code == 422
    assert client.post("/studio/courses", json={"op": "create"}).status_code == 405
    assert not calls


def test_invalid_upstream_data_is_not_echoed(study):
    client, data, _ = study
    data["read"]["theory"] = "private" * 1000
    data["catalog"]["courses"][2]["title"] = "private" * 1000
    for path in ["/studio/courses", "/studio/courses/3/lessons/0"]:
        response = client.get(path)
        assert response.status_code == 502 and "private" not in response.text
