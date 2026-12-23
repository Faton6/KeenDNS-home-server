from datetime import UTC, datetime, timedelta
from unittest.mock import AsyncMock

from fastapi import FastAPI
from fastapi.testclient import TestClient

from app import calendar_feed

START = datetime(2026, 12, 21, 0, 0, tzinfo=UTC)  # Monday


def test_weekly_preparation_is_local_but_exported_as_utc():
    state = {"zone": "Europe/Istanbul", "research": [1, 10], "media": [7, 18]}
    feed = calendar_feed._calendar(state, START)
    assert feed.count("BEGIN:VEVENT") == 16
    assert feed.count("SUMMARY:Подготовка · Исследование") == 8
    assert feed.count("SUMMARY:Подготовка · Instagram") == 8
    assert "DTSTART:20261221T070000Z\r\nDTEND:20261221T070100Z" in feed
    assert "DTSTART:20261227T150000Z" in feed
    assert "DTSTART:20270215" not in feed
    assert feed.endswith("END:VCALENDAR\r\n")
    assert all(len(line.encode()) <= 75 for line in feed.split("\r\n"))
    assert len({line for line in feed.splitlines() if line.startswith("UID:")}) == 16
    state.update(research=[0, 10], media=[0, 18])
    assert "VEVENT" not in calendar_feed._calendar(state, START)


def test_only_pending_releases_in_window_and_no_draft_data():
    scheduled = {
        "id": 7,
        "state": "scheduled",
        "kind": "media",
        "due": (START + timedelta(hours=5)).timestamp(),
        "data": {"ig": "private\r\nBEGIN:VEVENT", "files": ["private/path"]},
        "targets": {"ig": "private-account"},
    }
    state = {
        "posts": [
            scheduled,
            {**scheduled, "id": 8, "due": START.timestamp() - 1},
            {**scheduled, "id": 9, "due": (START + timedelta(weeks=8)).timestamp()},
            {**scheduled, "id": 10, "due": None},
            {**scheduled, "id": 11, "state": "sent"},
            {**scheduled, "id": 12, "kind": "private"},
        ],
        "live": False,
    }
    feed = calendar_feed._calendar(state, START)
    assert "private" not in feed
    assert feed.count("BEGIN:VEVENT") == 1
    assert "DTSTART:20261221T050000Z" in feed
    assert "SUMMARY:Репетиция · Instagram" in feed
    state["live"] = True
    assert "SUMMARY:Публикация · Instagram" in calendar_feed._calendar(state, START)
    scheduled["state"] = "review"
    assert "VEVENT" not in calendar_feed._calendar(state, START)


def test_feed_uses_a_separate_read_only_secret(monkeypatch):
    app = FastAPI()
    app.include_router(calendar_feed.router)
    client = TestClient(app)
    hub = AsyncMock(return_value={"research": [1, 10]})
    monkeypatch.setattr(calendar_feed, "_hub_get_state", hub)
    monkeypatch.setenv("STUDIO_INTERNAL_URL", "http://hub")
    monkeypatch.setenv("STUDIO_SERVICE_TOKEN", "s" * 40)
    monkeypatch.setenv("HOMEAPP_WIDGET_TOKEN", "w" * 40)
    token = "c" * 40
    path = f"/calendar/{token}.ics"
    monkeypatch.delenv("HOMEAPP_CALENDAR_TOKEN", raising=False)
    assert client.get(path).status_code == 404
    for bad in ("c" * 31, "w" * 40, "s" * 40):
        monkeypatch.setenv("HOMEAPP_CALENDAR_TOKEN", bad)
        assert client.get(f"/calendar/{bad}.ics").status_code == 404
    monkeypatch.setenv("HOMEAPP_CALENDAR_TOKEN", token)
    assert client.get("/calendar/неверный.ics").status_code == 404
    assert client.post(path).status_code == 405
    hub.assert_not_awaited()
    response = client.get(path)
    assert response.status_code == 200 and "BEGIN:VEVENT" in response.text
    assert response.headers["content-type"].startswith("text/calendar")
    assert "no-store" in response.headers["cache-control"]
    assert token not in response.text
    hub.assert_awaited_once_with("http://hub", {"Authorization": "Bearer " + "s" * 40})
