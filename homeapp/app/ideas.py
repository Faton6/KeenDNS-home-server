"""Private idea inbox. No scheduler, agent or notification side effects."""

import os
import sqlite3
from contextlib import closing
from typing import Literal

from fastapi import APIRouter, Depends, HTTPException
from pydantic import Field

from .studio import Strict, authorize, writable

router = APIRouter(prefix="/studio/ideas", dependencies=[Depends(authorize)])
LABELS = {"paper": "Статья", "project": "Проект", "win": "Достижение"}


class Idea(Strict):
    kind: Literal["paper", "project", "win"]
    note: str = Field(min_length=1, max_length=1800)


def connect():
    db = sqlite3.connect(os.getenv("IDEA_DATABASE", "/data/ideas.sqlite"))
    db.row_factory = sqlite3.Row
    db.execute("""CREATE TABLE IF NOT EXISTS ideas(
        id INTEGER PRIMARY KEY, kind TEXT NOT NULL, note TEXT NOT NULL,
        normalized TEXT NOT NULL UNIQUE, created TEXT DEFAULT CURRENT_TIMESTAMP,
        archived INTEGER DEFAULT 0)""")
    return db


@router.get("")
def inbox():
    with closing(connect()) as db:
        return {
            "ideas": [
                dict(r, label=LABELS[r["kind"]])
                for r in db.execute(
                    "SELECT id,kind,note,created,archived FROM ideas ORDER BY archived,id DESC LIMIT 50"
                )
            ]
        }


@router.post("", dependencies=[Depends(writable)])
def remember(req: Idea):
    note = req.note.strip()
    if not note:
        raise HTTPException(422, "empty note")
    key = req.kind + ":" + " ".join(note.casefold().split())
    with closing(connect()) as db, db:
        db.execute(
            """INSERT INTO ideas(kind,note,normalized) VALUES (?,?,?)
                      ON CONFLICT(normalized) DO UPDATE SET archived=0""",
            (req.kind, note, key),
        )
    return {"ok": True}


@router.post("/{idea_id}/archive", dependencies=[Depends(writable)])
def archive(idea_id: int):
    with closing(connect()) as db, db:
        if not db.execute("UPDATE ideas SET archived=1 WHERE id=?", (idea_id,)).rowcount:
            raise HTTPException(404, "idea missing")
    return {"ok": True}
