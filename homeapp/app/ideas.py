"""Private idea inbox. No scheduler, agent or notification side effects."""

import os
import sqlite3
from contextlib import closing
from typing import Literal

from fastapi import APIRouter, Depends, HTTPException, Query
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
    db.execute("CREATE TABLE IF NOT EXISTS idea_activity(id INTEGER PRIMARY KEY, seq INTEGER)")
    return db


@router.get("")
def inbox(
    view: Literal["all", "active", "archive"] = "all",
    page: int = Query(1, ge=1, le=1000000),
):
    where = {"all": "", "active": " WHERE archived=0", "archive": " WHERE archived=1"}[view]
    with closing(connect()) as db:
        total = db.execute("SELECT COUNT(*) FROM ideas" + where).fetchone()[0]
        pages = max(1, (total + 11) // 12)
        page = min(page, pages)
        rows = db.execute(
            "SELECT id,kind,note,created,archived FROM ideas"
            + where
            + " ORDER BY archived, COALESCE((SELECT seq FROM idea_activity WHERE idea_activity.id=ideas.id),0) DESC, id DESC LIMIT 12 OFFSET ?",
            (12 * (page - 1),),
        )
        return dict(
            ideas=[dict(r, label=LABELS[r["kind"]]) for r in rows],
            pages=pages,
            page=page,
        )


@router.post("", dependencies=[Depends(writable)])
def remember(req: Idea):
    note = req.note.strip()
    if not note:
        raise HTTPException(422, "empty note")
    key = req.kind + ":" + " ".join(note.casefold().split())
    with closing(connect()) as db, db:
        db.execute("BEGIN IMMEDIATE")
        old = db.execute("SELECT id,archived FROM ideas WHERE normalized=?", (key,)).fetchone()
        db.execute(
            """INSERT INTO ideas(kind,note,normalized) VALUES (?,?,?)
                      ON CONFLICT(normalized) DO UPDATE SET archived=0""",
            (req.kind, note, key),
        )
        idea_id = db.execute("SELECT id FROM ideas WHERE normalized=?", (key,)).fetchone()[0]
        db.execute(
            "INSERT OR REPLACE INTO idea_activity SELECT ?,COALESCE(MAX(seq),0)+1 FROM idea_activity",
            (idea_id,),
        )
        result = "created" if not old else "restored" if old["archived"] else "existing"
    return {"ok": True, "id": idea_id, "result": result}


@router.post("/{idea_id}/archive", dependencies=[Depends(writable)])
def archive(idea_id: int):
    with closing(connect()) as db, db:
        if not db.execute("UPDATE ideas SET archived=1 WHERE id=?", (idea_id,)).rowcount:
            raise HTTPException(404, "idea missing")
    return {"ok": True}
