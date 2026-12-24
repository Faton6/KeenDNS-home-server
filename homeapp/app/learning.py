"""Read-only projections for the owner-only Homarr viblearn widget."""

import os
from datetime import date
from typing import Literal

from fastapi import Depends, APIRouter, HTTPException, Path, Query
from pydantic import BaseModel, Field, ValidationError

from .studio import Strict, writable, _hub_client, _hub_request

router = APIRouter(prefix="/studio/courses")
PAGE_SIZE = 4
MAX_ID = 2**53 - 1


class Unit(BaseModel):
    idx: int = Field(ge=0, lt=16)
    title: str = Field(max_length=140)
    ready: bool
    passed: bool
    attempts: int = Field(default=0, ge=0, le=MAX_ID)
    answered: int = Field(default=0, ge=0, le=4)
    review: bool = False
    due: date | None = None


class Course(BaseModel):
    id: int = Field(ge=1, le=MAX_ID)
    title: str = Field(max_length=160)
    archived: bool
    done: int = Field(ge=0, le=16)
    total: int = Field(ge=1, le=16)
    status: Literal["queued", "running", "ready", "failed"]
    lessons: list[Unit] = Field(max_length=16)


class Attempt(BaseModel):
    cid: int = Field(ge=1, le=MAX_ID)
    idx: int = Field(ge=0, lt=16)
    day: date
    score: int = Field(ge=0, le=4)
    total: int = Field(ge=1, le=4)


def _bad_data():
    return HTTPException(502, "invalid study data")


@router.get("")
async def courses(page: int = Query(default=1, ge=1, le=MAX_ID)) -> dict:
    url, headers = _hub_client()
    book = await _hub_request(url, headers, "/study", {"op": "catalog"})
    # The hub has one unpaginated catalog. Never forward the whole object,
    # private briefs, integration settings, generated terms or raw exceptions.
    try:
        rows = sorted(book["courses"], key=lambda row: bool(row["archived"]))
        start = (page - 1) * PAGE_SIZE
        items = [Course(**r) for r in rows[start : start + PAGE_SIZE]]
        history = []
        if page == 1:
            by_id = {r["id"]: r for r in rows}
            for record in book["history"][:20]:
                a = Attempt(**record)
                course = by_id.get(a.cid)
                if course is None:
                    continue
                if not isinstance(course["title"], str) or len(course["title"]) > 160:
                    raise _bad_data()
                unit = Unit(**course["lessons"][a.idx])
                history.append(
                    {
                        "day": a.day,
                        "score": a.score,
                        "total": a.total,
                        "course": course["title"],
                        "lesson": unit.title,
                    }
                )
    except (ValidationError, TypeError, KeyError, IndexError):
        raise _bad_data() from None
    return {
        "writes": os.getenv("HOMEAPP_OWNER_WRITES") == "1",
        "courses": items,
        "history": history,
        "pages": (len(rows) + PAGE_SIZE - 1) // PAGE_SIZE,
    }


def _blocks(content: dict) -> list[dict]:
    # Match the coursekit bounds. Exclude quiz answers, lab state and source URLs.
    def checked(value, limit):
        if not isinstance(value, str) or not 1 <= len(value) <= limit:
            raise _bad_data()
        return value

    sections = [
        {"label": label, "text": checked(content.get(key), limit)}
        for key, label, limit in (
            ("theory", "Теория", 5000),
            ("example", "Пример", 2200),
            ("practice", "Задание", 1200),
            ("solution", "Решение", 1800),
        )
    ]
    for key, label, count, limits in (
        ("walk", "По шагам", 12, (130, 450, 500, 500)),
        ("terms", "Термины", 20, (100, 180, 600)),
        ("readings", "Что прочитать", 6, (120, 200, 240, 400)),
    ):
        rows = content.get(key, [])
        if not isinstance(rows, list) or len(rows) > count:
            raise _bad_data()
        lines = []
        for row in rows:
            if not isinstance(row, list) or len(row) != len(limits) + int(key == "readings"):
                raise _bad_data()
            lines.append("\n".join(checked(value, limit) for value, limit in zip(row, limits)))
        if lines:
            sections.append({"label": label, "text": "\n\n".join(lines)})
    return sections


@router.get("/{cid}/lessons/{idx}")
async def lesson(cid: int = Path(ge=1, le=MAX_ID), idx: int = Path(ge=0, lt=16)) -> dict:
    url, headers = _hub_client()
    content = await _hub_request(url, headers, "/study", {"op": "read", "id": cid, "idx": idx})
    if not isinstance(content, dict):
        raise _bad_data()
    return {"sections": _blocks(content)}


class Answer(Strict):
    turn: int = Field(ge=0)
    index: int = Field(ge=0, le=3)
    answer: int = Field(ge=0, le=3)


@router.get("/{cid}/lessons/{idx}/quiz")
async def quiz(cid: int = Path(ge=1), idx: int = Path(ge=0, lt=16)):
    data = await _hub_request(*_hub_client(), "/study", dict(op="read", id=cid, idx=idx))
    index = len(data["answers"])
    if not 0 <= index < len(data["quiz"]) <= 4:
        raise _bad_data()
    item = data["quiz"][index]
    return dict(
        turn=data["turn"],
        index=index,
        question=item["question"],
        options=item["options"],
    )


@router.post("/{cid}/lessons/{idx}/answer", dependencies=[Depends(writable)])
async def answer(body: Answer, cid: int = Path(ge=1), idx: int = Path(ge=0, lt=16)):
    data = await _hub_request(
        *_hub_client(), "/study", dict(op="answer", id=cid, idx=idx, **body.model_dump())
    )
    last = data["answers"][-1]
    return dict(
        cid=cid,
        idx=idx,
        ok=last["ok"],
        why=last["why"],
        correct=last["correct"],
        score=data.get("score"),
        due=data.get("due"),
    )
