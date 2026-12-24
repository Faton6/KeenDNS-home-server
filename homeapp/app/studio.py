"""Single-owner adapter. Homarr checks the board ACL, this service authenticates Homarr."""

import hmac
import os
import re
from urllib.parse import urlencode, urlsplit
from typing import Literal

import httpx
from fastapi import APIRouter, Depends, Header, HTTPException, Query
from pydantic import BaseModel, ConfigDict, Field

from .config import get_config


def authorize(authorization: str = Header(default="")):
    secret = os.getenv("HOMEAPP_WIDGET_TOKEN", "")
    if len(secret) < 32 or secret in (
        get_config().studio_token,
        os.getenv("HOMEAPP_CALENDAR_TOKEN"),
    ):
        raise HTTPException(503, "widget authentication not configured")
    if not hmac.compare_digest(authorization.encode(), f"Bearer {secret}".encode()):
        raise HTTPException(401, "unauthorized")


def writable():
    if os.getenv("HOMEAPP_OWNER_WRITES") != "1":
        raise HTTPException(403, "read-only")


router = APIRouter(prefix="/studio", dependencies=[Depends(authorize)])
LABELS = {
    "tg": "Telegram · RU",
    "x": "X · EN",
    "li": "LinkedIn · EN",
    "ig": "Instagram",
}
LIMITS = {"tg": 4096, "x": 280, "li": 3000, "ig": 2200}
TARGET = {"tg": 1700, "x": 230, "li": 1100, "ig": 2200}
STATES = {
    "review": "На проверке",
    "scheduled": "Запланировано",
    "sending": "Отправка",
    "test": "Репетиция",
    "posted": "Опубликовано",
    "rejected": "Отложено",
    "unknown": "Нужна сверка",
    "checked": "Проверено",
    "exported": "Экспортировано",
}
ACTIVE = {"review", "scheduled", "sending", "unknown"}
KINDS = {"research": "Исследования", "media": "Instagram"}


class Strict(BaseModel):
    model_config = ConfigDict(extra="forbid", strict=True, hide_input_in_errors=True)


class Transition(Strict):
    action: Literal["reject", "restore", "cancel"]
    rev: int = Field(ge=1)


class Edit(Strict):
    rev: int = Field(ge=1)
    channel: Literal["tg", "li", "x", "ig"]
    text: str = Field(min_length=1, max_length=4096)


class Generate(Strict):
    kind: Literal["paper", "project", "win", "media"]
    note: str = Field(max_length=1800)


class Retry(Strict):
    id: int = Field(ge=1)


def _hub_client() -> tuple[str, dict[str, str]]:
    config = get_config()
    if not config.studio_url or len(config.studio_token or "") < 32:
        raise HTTPException(503, "studio hub is not configured")
    return config.studio_url.rstrip("/"), {"Authorization": f"Bearer {config.studio_token}"}


async def _hub_request(url, headers, path, body=None):
    try:
        async with httpx.AsyncClient(timeout=12, trust_env=False) as client:
            response = (
                await client.get(url + path, headers=headers)
                if body is None
                else await client.post(url + path, json=body, headers={**headers, "X-Home": "1"})
            )
        if response.status_code in (400, 409):
            raise HTTPException(409, "refresh and check the current state")
        response.raise_for_status()
        result = response.json()
        if isinstance(result, dict) and result.get("error") and path == "/study":
            raise HTTPException(409, "reload lesson")
        if not isinstance(result, dict) or result.get("error"):
            raise HTTPException(502, "invalid response")
        return result
    except (httpx.HTTPError, ValueError):
        raise HTTPException(502, "studio hub unavailable") from None


async def _hub_get_state(url, headers):
    return await _hub_request(url, headers, "/state")


async def state(**filters):
    path = "/state" + ("?" + urlencode(filters) if filters else "")
    return await _hub_request(*_hub_client(), path)


def public_url(value):
    try:
        parts = urlsplit(value)
        if parts.scheme in ("https", "http") and parts.hostname and not parts.username and not parts.password:
            return value
    except ValueError:
        pass
    return ""


async def send(body):
    result = await _hub_request(*_hub_client(), "/action", body)
    if result.get("ok") is not True:
        raise HTTPException(502, "studio did not confirm")
    return {"ok": True}


def channels(post):
    return {"media": ("ig",), "research": ("tg", "x", "li")}[post["kind"]]


def card(post):
    d = post["data"]
    active = post["state"] in ACTIVE
    return dict(
        id=post["id"],
        rev=post["rev"],
        key=str(post["id"]),
        sourceLink=(
            public_url(str(d.get("source", ""))[:512])
            if str(d.get("source", "")).startswith("https://")
            else ""
        ),
        title=str(d.get("title", ""))[:180],
        state=post["state"],
        label=STATES.get(post["state"], "Нужна сверка"),
        kind=post["kind"],
        section=post["kind"] if active else "archive",
        kindLabel=KINDS[post["kind"]],
        due=post.get("due"),
        count=len(d.get("files", [])),
        **{k: str(d.get(k) or "")[:n] for k, n in (("source", 512), ("check", 1400), ("next", 1200))},
        variants=[
            dict(
                id=k,
                label=LABELS[k],
                text=str(d.get(k, ""))[: LIMITS[k]],
                target=TARGET[k],
                limit=LIMITS[k],
            )
            for k in channels(post)
        ],
    )


def job_card(j):
    status = j["status"]
    partial = re.fullmatch(r"Готово (\d{1,5}) из (\d{1,5}) · (.*)", status)
    if partial:
        status = partial[3]
    labels = {"done": "Готово", "queued": "В очереди", "running": "В работе"}
    if (
        j["kind"] == "media"
        and status == "running"
        and re.fullmatch(
            r"Чтение ленты Immich|Просмотрено в Immich · \d{1,9}|Обработка подборки \d{1,5} из \d{1,5}",
            j.get("note") or "",
        )
    ):
        labels["running"] = j["note"]
    # Do not expose private input notes, raw exceptions or arbitrary upstream strings.
    problem = next(
        (
            s
            for s in (
                "Нет новых подходящих кадров",
                "Проверьте Hermes и источник",
                "Проверьте Immich и ключ",
                "Файл больше 600 МБ",
                "Пустой результат FFmpeg",
                "Проверьте доступ к оригиналам Immich",
                "Сбой обработки медиа",
                "Прервано при перезапуске",
            )
            if status.startswith(s)
        ),
        "Ошибка задания",
    )
    return dict(
        id=j["id"],
        kind=j["kind"],
        label=KINDS[j["kind"]],
        status=(f"Готово {partial[1]} из {partial[2]} · " if partial else "") + labels.get(status, problem),
        retry=status not in labels,
    )


def schedule(slot):
    day, hour = slot
    return "Выключено" if not day else f"{['','Пн','Вт','Ср','Чт','Пт','Сб','Вс'][day]} · {hour:02d}:00"


@router.get("/state")
async def studio_state(
    page: int = Query(1, ge=1, le=1000000),
    section: Literal["research", "media", "archive", "summary", "all"] = "all",
    q: str = Query("", max_length=180),
    status: str = Query("all", max_length=16),
):
    if status != "all" and status not in STATES:
        raise HTTPException(422, "invalid status")
    s = await state(page=page, section=section, q=q, status=status)
    posts = [p for p in s["posts"] if p["kind"] in KINDS]
    # Older hubs return an unpaged snapshot. Filter it before slicing during rollout.
    if "pages" not in s:
        rows = [card(p) for p in posts]
        rows = [
            p
            for p in rows
            if section in ("all", p["section"])
            and status in ("all", p["state"])
            and any(
                q.strip().casefold() in t.casefold()
                for t in [
                    p["title"],
                    p["source"],
                    p["check"],
                    *(v["text"] for v in p["variants"]),
                ]
            )
        ]
        pages = max(1, (len(rows) + 11) // 12)
        page = min(page, pages)
        rows = rows[12 * (page - 1) : 12 * page]
    else:
        pages = s["pages"]
        page = s["page"]
        rows = [card(p) for p in posts]
    jobs = [job_card(j) for j in s["jobs"] if j["kind"] in KINDS]
    flags = s.get("integrations", {})
    return dict(
        posts=rows,
        pages=pages,
        page=page,
        publicUrl=public_url((os.getenv("STUDIO_PUBLIC_URL") or s.get("publicUrl", "")).rstrip("/")),
        jobs=jobs,
        zone=s["zone"],
        slots={k: s[k] for k in KINDS},
        research=schedule(s["research"]),
        media=schedule(s["media"]),
        integrations=[
            dict(name=k, ready=bool(flags.get(k)))
            for k in (
                "Hermes Gateway",
                "DeepSeek",
                "Immich",
                "Ollama",
                "Уведомления Telegram",
            )
        ],
        hermes=bool(flags.get("Hermes Gateway")),
        immich=bool(flags.get("Immich")),
        writes=os.getenv("HOMEAPP_OWNER_WRITES") == "1",
    )


async def current(post_id, rev):
    p = next(
        (p for p in (await state(id=post_id))["posts"] if p["id"] == post_id and p["kind"] in KINDS),
        None,
    )
    if not p:
        raise HTTPException(404, "post not found")
    if p["rev"] != rev:
        raise HTTPException(409, "post changed")
    return p


@router.post("/posts/{post_id}/action", dependencies=[Depends(writable)])
async def transition(post_id: int, payload: Transition):
    p = await current(post_id, payload.rev)
    if p["state"] != {"reject": "review", "restore": "rejected", "cancel": "scheduled"}[payload.action]:
        raise HTTPException(409, "invalid transition")
    return await send(dict(id=post_id, rev=payload.rev, action=payload.action))


@router.post("/posts/{post_id}/save", dependencies=[Depends(writable)])
async def save(post_id: int, payload: Edit):
    p = await current(post_id, payload.rev)
    if p["state"] != "review" or payload.channel not in channels(p):
        raise HTTPException(409, "not editable")
    data = p["data"]
    copy = {k: data.get(k, "") for k in channels(p)}
    copy[payload.channel] = payload.text.strip()
    if any(not isinstance(v, str) or not 0 < len(v.strip()) <= LIMITS[k] for k, v in copy.items()):
        raise HTTPException(422, "invalid copy")
    body = dict(action="save", id=post_id, rev=payload.rev, copy=copy)
    if p["kind"] == "media":
        files = data.get("files", [])
        if not files or len(files) != len(set(files)):
            raise HTTPException(409, "invalid attachments")
        body["files"] = files
    await send(body)
    return {"ok": True, "revision": f"{post_id}-{payload.rev + 1}"}


def ready(s, kind):
    required = "Immich" if kind == "media" else "Hermes Gateway"
    if not s["integrations"].get(required):
        raise HTTPException(409, "source not configured")


@router.post("/generate", dependencies=[Depends(writable)])
async def generate(req: Generate):
    note = req.note.strip()
    if (req.kind == "media" and note) or (req.kind in ("project", "win") and not note):
        raise HTTPException(422, "check note")
    s = await state(section="summary")
    ready(s, req.kind)
    kind = "media" if req.kind == "media" else "research"
    return await send(
        dict(
            action="generate",
            kind=kind,
            note="" if kind == "media" else f"/{req.kind} {note}",
        )
    )


@router.post("/retry", dependencies=[Depends(writable)])
async def retry(req: Retry):
    s = await state(section="summary")
    job = next((j for j in s["jobs"] if j["id"] == req.id and j["kind"] in KINDS), None)
    if not job or not job_card(job)["retry"]:
        raise HTTPException(409, "not retryable")
    ready(s, job["kind"])
    return await send(dict(action="retry", id=req.id))


class Slot(Strict):
    kind: Literal["research", "media"]
    day: str = Field(pattern=r"^[0-7]$")
    hour: int = Field(ge=0, le=23)
    oldDay: int = Field(ge=0, le=7)
    oldHour: int = Field(ge=0, le=23)


@router.post("/slot", dependencies=[Depends(writable)])
async def slot(body: Slot):
    return await send(
        dict(
            action="slot",
            kind=body.kind,
            slot=[int(body.day), body.hour],
            previous=[body.oldDay, body.oldHour],
        )
    )
