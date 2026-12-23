"""Owner-only streaming UI. Only fixed Homarr and loopback Hermes destinations."""

import asyncio
import json
import os
import sqlite3
import secrets
from contextlib import closing
from pathlib import Path
from typing import Literal  # noqa: F401
import httpx
from fastapi import FastAPI, Request, HTTPException, Depends
from fastapi.responses import HTMLResponse, StreamingResponse
from pydantic import BaseModel, ConfigDict, Field
from starlette.middleware.trustedhost import TrustedHostMiddleware

BOARD = "http://192.168.1.100:7575"
ORIGIN = "http://192.168.1.100:7576"
app = FastAPI(docs_url=None, redoc_url=None, openapi_url=None)
app.add_middleware(TrustedHostMiddleware, allowed_hosts=["192.168.1.100"])
lock = asyncio.Lock()


def allowed_profiles():
    return {name for name in os.getenv("CHAT_PROFILES", "").split(",") if name}


async def owner(request: Request):
    if request.method == "POST" and (
        request.headers.get("origin") != ORIGIN or request.headers.get("x-home-chat") != "1"
    ):
        raise HTTPException(403)
    cookies = {
        k: v
        for k, v in request.cookies.items()
        if ".session-token" in k or "-session-token" in k
    }
    if not cookies or not os.getenv("CHAT_OWNER"):
        raise HTTPException(401)
    try:
        async with httpx.AsyncClient(trust_env=False, timeout=4, cookies=cookies) as client:
            response = await client.get(BOARD + "/api/auth/session")
            session = response.json()
            if (
                response.status_code != 200
                or not isinstance(session, dict)
                or (session.get("user") or {}).get("id") != os.environ["CHAT_OWNER"]
            ):
                raise HTTPException(403)
    except (httpx.HTTPError, ValueError):
        raise HTTPException(503)


@app.middleware("http")
async def secure(request, call_next):
    response = await call_next(request)
    response.headers["Cache-Control"] = "private, no-store"
    response.headers["Referrer-Policy"] = "no-referrer"
    response.headers["Content-Security-Policy"] = (
        f"default-src 'none'; script-src 'self'; style-src 'unsafe-inline'; connect-src 'self'; frame-ancestors {BOARD}; base-uri 'none'"
    )
    return response


@app.get("/", dependencies=[Depends(owner)])
async def index():
    return HTMLResponse(Path(__file__).with_name("chat.html").read_text())


@app.get("/client.js")
async def script():
    from fastapi.responses import Response

    return Response(Path(__file__).with_name("client.js").read_text(), media_type="text/javascript")


def database():
    c = sqlite3.connect(os.getenv("CHAT_DB", "/data/messages.sqlite"))
    c.row_factory = sqlite3.Row
    c.execute(
        "CREATE TABLE IF NOT EXISTS turns (id integer primary key,owner text, thread text, question text, reply text)"
    )
    columns = {row[1] for row in c.execute("PRAGMA table_info(turns)")}
    if "profile" not in columns:
        c.execute("ALTER TABLE turns ADD COLUMN profile text NOT NULL DEFAULT ''")
    return c


def history(thread):
    with closing(database()) as c:
        return [
            dict(row)
            for row in c.execute(
                "SELECT id,question,reply,profile FROM turns WHERE owner=? AND thread=? ORDER BY id DESC LIMIT 20",
                (os.environ["CHAT_OWNER"], thread),
            )
        ][::-1]


@app.post("/history", dependencies=[Depends(owner)])
async def read(thread: str = ""):
    with closing(database()) as c:
        chats = [
            dict(r)
            for r in c.execute(
                "SELECT thread, substr(question,1,55) AS title, max(profile) AS profile FROM turns "
                "WHERE owner=? GROUP BY thread ORDER BY max(id) DESC LIMIT 50",
                (os.environ["CHAT_OWNER"],),
            )
        ]
    return dict(chats=chats, turns=history(thread) if thread else [])


class Prompt(BaseModel):
    model_config = ConfigDict(extra="forbid")
    thread: str = Field(pattern="^([a-f0-9]{32})?$")
    text: str = Field(min_length=1, max_length=6000)
    profile: str = Field(default="", pattern="^([a-z][a-z0-9-]{0,15})?$")


@app.post("/send", dependencies=[Depends(owner)])
async def send(body: Prompt, request: Request):
    if not body.text.strip():
        raise HTTPException(422)
    if body.profile and body.profile not in allowed_profiles():
        raise HTTPException(422)
    if lock.locked():
        raise HTTPException(409)
    thread = body.thread or secrets.token_hex(16)
    rows = history(thread)
    if body.thread and not rows:
        raise HTTPException(404)
    messages = []
    for row in rows[-6:]:
        messages.extend(
            [
                dict(role="user", content=row["question"]),
                dict(role="assistant", content=row["reply"][:6000]),
            ]
        )
    messages.append(dict(role="user", content=body.text))
    path = f"/p/{body.profile}/v1/chat/completions" if body.profile else "/v1/chat/completions"
    model = body.profile or "hermes-agent"

    async def stream():
        async with lock:
            parts = []
            try:
                async with httpx.AsyncClient(trust_env=False, timeout=150) as client:
                    async with client.stream(
                        "POST",
                        "http://127.0.0.1:8642" + path,
                        headers={"Authorization": "Bearer " + os.environ["CHAT_KEY"]},
                        json=dict(model=model, messages=messages, stream=True),
                    ) as res:
                        res.raise_for_status()
                        last = asyncio.get_running_loop().time()
                        async for line in res.aiter_lines():
                            now = asyncio.get_running_loop().time()
                            if now - last > 5:
                                await owner(request)
                                last = now
                            if not line.startswith("data:"):
                                continue
                            value = line[5:].strip()
                            if value == "[DONE]":
                                if not parts:
                                    break
                                await owner(request)
                                with closing(database()) as db, db:
                                    db.execute(
                                        "INSERT INTO turns(owner,thread,question,reply,profile) VALUES(?,?,?,?,?)",
                                        (os.environ["CHAT_OWNER"], thread, body.text, "".join(parts), body.profile),
                                    )
                                yield json.dumps({"thread": thread}) + "\n"
                                return
                            event = json.loads(value)
                            if event.get("error"):
                                break
                            for choice in event.get("choices", []):
                                text = choice.get("delta", {}).get("content")
                                if isinstance(text, str) and text:
                                    parts.append(text)
                                    yield json.dumps({"chunk": text}) + "\n"
            except (httpx.HTTPError, HTTPException, ValueError, KeyError):
                pass
            yield '{"error":true}\n'

    return StreamingResponse(stream(), media_type="application/x-ndjson")
