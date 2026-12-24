"""Owner-only full Orbit panel (iframe on a private Homarr board)."""
import os
from pathlib import Path

import httpx
from fastapi import Depends, FastAPI, HTTPException, Request
from fastapi.responses import HTMLResponse, Response
from starlette.middleware.trustedhost import TrustedHostMiddleware

BOARD = "http://192.168.1.100:7575"
ORIGIN = "http://192.168.1.100:7577"
ORBIT = os.getenv("ORBIT_URL", "http://172.30.0.1:8765").rstrip("/")
app = FastAPI(docs_url=None, redoc_url=None, openapi_url=None)
app.add_middleware(TrustedHostMiddleware, allowed_hosts=["192.168.1.100"])


async def owner(request: Request):
    if request.method == "POST" and (
        request.headers.get("origin") != ORIGIN or request.headers.get("x-home-orbit") != "1"
    ):
        raise HTTPException(403)
    cookies = {
        k: v for k, v in request.cookies.items() if ".session-token" in k or "-session-token" in k
    }
    if not cookies or not os.getenv("ORBIT_OWNER"):
        raise HTTPException(401)
    try:
        async with httpx.AsyncClient(trust_env=False, timeout=4, cookies=cookies) as client:
            response = await client.get(BOARD + "/api/auth/session")
            session = response.json()
            if (
                response.status_code != 200
                or not isinstance(session, dict)
                or (session.get("user") or {}).get("id") != os.environ["ORBIT_OWNER"]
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
        "default-src 'none'; script-src 'self'; style-src 'unsafe-inline'; img-src 'self' data:; "
        f"connect-src 'self'; frame-ancestors {BOARD}; base-uri 'none'"
    )
    return response


@app.get("/", dependencies=[Depends(owner)])
async def index():
    return HTMLResponse(Path(__file__).with_name("orbit.html").read_text(encoding="utf-8"))


@app.get("/client.js")
async def script():
    return Response(Path(__file__).with_name("orbit.js").read_text(encoding="utf-8"), media_type="text/javascript")


async def _orbit(method, path, body=None):
    headers = {"X-Orbit": "1"}
    if body is not None:
        headers["Content-Type"] = "application/json"
    try:
        async with httpx.AsyncClient(timeout=30, trust_env=False) as client:
            r = await client.request(method, ORBIT + path, headers=headers, content=body)
    except httpx.HTTPError:
        raise HTTPException(502, "orbit unreachable") from None
    if r.status_code in (400, 409, 503):
        try:
            detail = r.json().get("detail")
        except (ValueError, AttributeError):
            detail = None
        raise HTTPException(r.status_code, detail if isinstance(detail, str) else "Проверьте параметры")
    if r.status_code == 422:
        raise HTTPException(422, "Проверьте формат полей, приоритет и лимит")
    if r.status_code == 404:
        raise HTTPException(404, "orbit: not found")
    if r.status_code >= 400:
        raise HTTPException(502, "orbit returned an error")
    return Response(content=r.content, media_type=r.headers.get("content-type", "application/json"))


@app.get("/api/state", dependencies=[Depends(owner)])
async def state():
    return await _orbit("GET", "/api")


@app.get("/api/qr/{uid}", dependencies=[Depends(owner)])
async def qr(uid: int):
    return await _orbit("GET", f"/api/qr/{uid}")


@app.post("/api/change", dependencies=[Depends(owner)])
async def change(request: Request):
    body = await request.body()
    if len(body) > 4_200_000:
        raise HTTPException(413, "too large")
    return await _orbit("POST", "/api", body=body)
