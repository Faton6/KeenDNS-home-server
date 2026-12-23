"""Private iCalendar projection for Homarr. No publication or queue mutations."""

import hmac
import os
from datetime import UTC, datetime, time, timedelta, timezone
from zoneinfo import ZoneInfo, ZoneInfoNotFoundError

from fastapi import APIRouter, HTTPException, Response

from .studio import _hub_client, _hub_get_state

router = APIRouter(prefix="/calendar")
_LABELS = {"research": "Исследование", "media": "Instagram"}
_STAMP = "%Y%m%dT%H%M%SZ"


def _hub_zone(name: str):
    try:
        return ZoneInfo(name)
    except (ValueError, TypeError, ZoneInfoNotFoundError):
        # Slim images may lack tzdata. Only the hub's fixed-offset defaults
        # are safe to project without a time zone database.
        if name == "Europe/Istanbul":
            return timezone(timedelta(hours=3))
        if name == "UTC":
            return UTC
        raise HTTPException(502, "studio time zone unavailable") from None


def _calendar(state: dict, now: datetime) -> str:
    now = now.astimezone(UTC).replace(microsecond=0)
    until = now + timedelta(weeks=8)
    zone = _hub_zone(state.get("zone", "Europe/Istanbul"))
    today = now.astimezone(zone).date()
    events = []
    for kind, label in _LABELS.items():
        slot = state.get(kind)
        if not isinstance(slot, list) or len(slot) != 2:
            continue
        day, hour = slot
        # hub jobs.py uses ISO weekdays, with zero meaning disabled.
        if type(day) is not int or type(hour) is not int or not 1 <= day <= 7 or not 0 <= hour < 24:
            continue
        first = today + timedelta(days=(day - today.isoweekday()) % 7)
        for week in range(9):
            date = first + timedelta(weeks=week)
            start = datetime.combine(date, time(hour), zone).astimezone(UTC)
            if now <= start < until:
                events.append((start, f"prep-{kind}-{date}", f"Подготовка · {label}"))

    mode = "Публикация" if state.get("live") is True else "Репетиция"
    for post in state.get("posts", []):
        if post.get("state") != "scheduled" or post.get("kind") not in _LABELS:
            continue
        pid, due = post.get("id"), post.get("due")
        if type(pid) is not int or not 0 < pid < 2**63 or type(due) not in (int, float):
            continue
        if now.timestamp() <= due < until.timestamp():
            start = datetime.fromtimestamp(int(due), UTC)
            events.append((start, f"release-{pid}", f"{mode} · {_LABELS[post['kind']]}"))

    lines = ["BEGIN:VCALENDAR", "VERSION:2.0", "PRODID:-//Homeapp//Studio//RU"]
    # Use one-minute markers so a midnight job isn't rendered as all-day.
    # All strings are fixed labels or validated numbers; no upstream text.
    for start, uid, label in sorted(events):
        lines.extend(
            (
                "BEGIN:VEVENT",
                f"UID:{uid}@studio.homeapp",
                f"DTSTAMP:{now:{_STAMP}}",
                f"DTSTART:{start:{_STAMP}}",
                f"DTEND:{start + timedelta(minutes=1):{_STAMP}}",
                f"SUMMARY:{label}",
                "END:VEVENT",
            )
        )
    return "\r\n".join([*lines, "END:VCALENDAR", ""])


@router.get("/{token}.ics")
async def calendar_feed(token: str) -> Response:
    # Homarr's iCal adapter accepts only a private URL. Keep the token
    # out of access logs and store the complete URL as an integration secret.
    expected = os.getenv("HOMEAPP_CALENDAR_TOKEN", "")
    if (
        len(expected) < 32
        or not hmac.compare_digest(token.encode(), expected.encode())
        or hmac.compare_digest(expected.encode(), os.getenv("HOMEAPP_WIDGET_TOKEN", "").encode())
        or hmac.compare_digest(expected.encode(), os.getenv("STUDIO_SERVICE_TOKEN", "").encode())
    ):
        raise HTTPException(404)
    state = await _hub_get_state(*_hub_client())
    return Response(
        _calendar(state, datetime.now(UTC)),
        media_type="text/calendar",
        headers={"Cache-Control": "private, no-store"},
    )
