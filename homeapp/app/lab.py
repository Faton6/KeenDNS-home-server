"""Narrow proxy to the host lab-bridge. Homarr authenticates with the widget token;
bridge tokens stay server-side and are never returned to the browser."""

import os
import re
from typing import Literal

import httpx
from fastapi import APIRouter, Depends, HTTPException, Query
from fastapi.responses import JSONResponse
from pydantic import Field

from .studio import Strict, authorize, writable
from .catalog import router as catalog_router

router = APIRouter(prefix="/lab", dependencies=[Depends(authorize)])
router.include_router(catalog_router)
ACTION = re.compile(r"^(start|stop|restart)$")
JOB = re.compile(r"^[a-f0-9]{12}$")
KEY_ID = re.compile(r"^[a-f0-9\-]{36}$")


def _bridge(token_name):
    url = os.getenv("LAB_URL", "").rstrip("/")
    token = os.getenv(token_name, "")
    if not url or len(token) < 32:
        raise HTTPException(503, "lab bridge is not configured")
    return url, {"Authorization": f"Bearer {token}"}


async def _call(method, path, token_name="LAB_TOKEN_READ", params=None, body=None):
    url, headers = _bridge(token_name)
    try:
        async with httpx.AsyncClient(timeout=25, trust_env=False) as client:
            response = await client.request(method, url + path, headers=headers, params=params, json=body)
    except httpx.HTTPError:
        raise HTTPException(502, "lab bridge is unreachable") from None
    try:
        data = response.json()
    except ValueError:
        raise HTTPException(502, "lab bridge returned invalid data") from None
    if response.status_code in (400, 409, 422):
        detail = data.get("error") if isinstance(data, dict) else None
        raise HTTPException(response.status_code, str(detail or "rejected")[:160])
    if response.status_code == 401:
        raise HTTPException(502, "lab bridge rejected the configured token")
    if response.status_code == 404:
        raise HTTPException(404, "lab bridge has no such operation")
    if response.status_code >= 400:
        raise HTTPException(502, "lab bridge rejected the request")
    return data, response.status_code


@router.get("/hermes/status")
async def hermes_status():
    return (await _call("GET", "/hermes/status"))[0]


@router.get("/hermes/logs")
async def hermes_logs(tail: int = Query(100, ge=1, le=100)):
    return (await _call("GET", "/hermes/logs", params={"tail": tail}))[0]


@router.post("/hermes/{action}", dependencies=[Depends(writable)])
async def hermes_action(action: str):
    if not ACTION.match(action):
        raise HTTPException(422, "unsupported action")
    data, _ = await _call("POST", f"/hermes/{action}", "LAB_TOKEN_CONTROL")
    return JSONResponse(data, status_code=202)


@router.get("/jobs/{job_id}")
async def job(job_id: str):
    if not JOB.match(job_id):
        raise HTTPException(422, "invalid job id")
    return (await _call("GET", f"/jobs/{job_id}"))[0]


@router.get("/services")
async def services():
    return (await _call("GET", "/services/status"))[0]


@router.get("/omniroute/status")
async def omniroute_status():
    return (await _call("GET", "/omniroute/status"))[0]


@router.get("/omniroute/errors")
async def omniroute_errors(limit: int = Query(20, ge=1, le=50)):
    return (await _call("GET", "/omniroute/errors", params={"limit": limit}))[0]


@router.post("/omniroute/keys", dependencies=[Depends(writable)])
async def omniroute_key_create(body: dict):
    name = body.get("name") if isinstance(body, dict) else None
    if not isinstance(name, str) or not re.fullmatch(r"[A-Za-z0-9 _\-]{1,40}", name.strip()):
        raise HTTPException(422, "invalid key name")
    data, code = await _call("POST", "/omniroute/keys", "LAB_TOKEN_CONTROL", body={"name": name.strip()})
    return JSONResponse(data, status_code=201)


@router.post("/omniroute/keys/{key_id}/revoke", dependencies=[Depends(writable)])
async def omniroute_key_revoke(key_id: str):
    if not KEY_ID.match(key_id):
        raise HTTPException(422, "invalid key id")
    data, _ = await _call("POST", f"/omniroute/keys/{key_id}", "LAB_TOKEN_CONTROL")
    return data


@router.get("/omniroute/new-key")
async def omniroute_new_key():
    return (await _call("GET", "/omniroute/new-key"))[0]


@router.post("/omniroute/{action}", dependencies=[Depends(writable)])
async def omniroute_action(action: str):
    if not ACTION.match(action):
        raise HTTPException(422, "unsupported action")
    data, _ = await _call("POST", f"/omniroute/{action}", "LAB_TOKEN_CONTROL")
    return JSONResponse(data, status_code=202)


@router.get("/weekbackup/status")
async def weekbackup_status():
    return (await _call("GET", "/weekbackup/status"))[0]


@router.get("/weekbackup/logs")
async def weekbackup_logs(tail: int = Query(40, ge=1, le=100)):
    return (await _call("GET", "/weekbackup/logs", params={"tail": tail}))[0]


@router.post("/weekbackup/{action}", dependencies=[Depends(writable)])
async def weekbackup_action(action: str):
    if action not in ("local", "cloud", "verify"):
        raise HTTPException(422, "unsupported action")
    data, _ = await _call("POST", f"/weekbackup/{action}", "LAB_TOKEN_CONTROL")
    return JSONResponse(data, status_code=202)


@router.get("/network/status")
async def network_status():
    return (await _call("GET", "/network/status"))[0]


@router.get("/local-ai/status")
async def local_ai_status():
    return (await _call("GET", "/host/local-ai/status"))[0]


@router.post("/local-ai/wol", dependencies=[Depends(writable)])
async def local_ai_wol():
    data, _ = await _call("POST", "/wol/local-ai", "LAB_TOKEN_CONTROL")
    return JSONResponse(data, status_code=202)


class OrbitChange(Strict):
    action: Literal["refresh-trusted", "user", "provider", "rules", "usage", "refresh", "remove-user", "remove-provider", "reset", "edit", "rotate"]
    trusted_ref: str = Field("", max_length=32)
    uid: int = Field(0, ge=0)
    pid: int = Field(0, ge=0)
    name: str = Field("", max_length=60)
    data: str = Field("", max_length=4000000)
    mode: Literal["auto", "both", "home", "lte"] = "auto"
    cap: float = Field(0, ge=0, le=1e7)
    priority: int = Field(1, ge=1, le=999)
    services: list[str] = Field(default_factory=list)
    domains: list[str] = Field(default_factory=list)
    networks: dict[str, list[str]] | None = None
    readings: dict[int, float] | None = None
    modern: bool = False


def _orbit_url():
    url = os.getenv("ORBIT_URL", "").rstrip("/")
    if not url.startswith("http://") or len(url) > 80:
        raise HTTPException(503, "orbit adapter is not configured")
    return url


async def _orbit(method, path, body=None):
    try:
        async with httpx.AsyncClient(timeout=25, trust_env=False) as client:
            response = await client.request(method, _orbit_url() + path, headers={"X-Orbit": "1"}, json=body)
    except httpx.HTTPError:
        raise HTTPException(502, "orbit is unreachable") from None
    if response.status_code in (400, 409, 503):
        raise HTTPException(response.status_code, "orbit rejected the change")
    if response.status_code == 404:
        raise HTTPException(404, "orbit: not found")
    if response.status_code >= 400:
        raise HTTPException(502, "orbit returned an error")
    try:
        return response.json()
    except ValueError:
        raise HTTPException(502, "orbit returned invalid data") from None


@router.get("/orbit/state")
async def orbit_state():
    return await _orbit("GET", "/api")


@router.post("/orbit/change", dependencies=[Depends(writable)])
async def orbit_change(body: OrbitChange):
    return await _orbit("POST", "/api", body.model_dump())


class OrbitUser(Strict):
    name: str = Field(min_length=1, max_length=60)
    endpoint: str = Field("", max_length=4000000)
    trusted_ref: str = Field("", max_length=32)


class OrbitEndpoint(Strict):
    endpoint: str = Field("", max_length=4000000)
    trusted_ref: str = Field("", max_length=32)


class OrbitProvider(Strict):
    name: str = Field(min_length=1, max_length=60)
    data: str = Field(min_length=5, max_length=4000000)
    mode: Literal["auto", "both", "home", "lte"] = "auto"
    priority: int = Field(1, ge=1, le=999)
    cap: float = Field(0, ge=0, le=1e7)


class OrbitProviderEdit(Strict):
    priority: int = Field(1, ge=1, le=999)
    cap: float = Field(0, ge=0, le=1e7)


class OrbitRules(Strict):
    services: str = Field(default="", max_length=300)
    domains: str = Field(default="", max_length=4000)
    modern: str = Field(default="0", max_length=5)


class OrbitUsage(Strict):
    uid: int = Field(ge=1)
    pid: int = Field(ge=1)
    amount: float = Field(ge=0, le=1e6)


@router.post("/orbit/users", dependencies=[Depends(writable)])
async def orbit_user_add(body: OrbitUser):
    return await _orbit("POST", "/api", {"action": "user", "name": body.name, "data": body.endpoint, "trusted_ref": body.trusted_ref})


@router.post("/orbit/users/{uid}/rotate", dependencies=[Depends(writable)])
async def orbit_user_rotate(uid: int):
    if uid < 1:
        raise HTTPException(422, "invalid user")
    return await _orbit("POST", "/api", {"action": "rotate", "uid": uid})


@router.post("/orbit/users/{uid}/remove", dependencies=[Depends(writable)])
async def orbit_user_remove(uid: int):
    if uid < 1:
        raise HTTPException(422, "invalid user")
    return await _orbit("POST", "/api", {"action": "remove-user", "uid": uid})


@router.post("/orbit/users/{uid}/endpoint", dependencies=[Depends(writable)])
async def orbit_user_endpoint(uid: int, body: OrbitEndpoint):
    state = await _orbit("GET", "/api")
    user = next((u for u in state.get("users", []) if u.get("id") == uid), None)
    if not user:
        raise HTTPException(404, "orbit user not found")
    return await _orbit("POST", "/api", {"action": "user", "uid": uid, "name": user["name"], "data": body.endpoint, "trusted_ref": body.trusted_ref})


@router.post("/orbit/providers", dependencies=[Depends(writable)])
async def orbit_provider_add(body: OrbitProvider):
    return await _orbit(
        "POST", "/api",
        {"action": "provider", "name": body.name, "data": body.data, "mode": body.mode,
         "priority": body.priority, "cap": body.cap},
    )


@router.post("/orbit/providers/{pid}/edit", dependencies=[Depends(writable)])
async def orbit_provider_edit(pid: int, body: OrbitProviderEdit):
    return await _orbit("POST", "/api", {"action": "edit", "pid": pid, "priority": body.priority, "cap": body.cap})


@router.post("/orbit/providers/{pid}/{op}", dependencies=[Depends(writable)])
async def orbit_provider_op(pid: int, op: str):
    action = {"refresh": "refresh", "reset": "reset", "remove": "remove-provider"}.get(op)
    if not action or pid < 1:
        raise HTTPException(422, "unsupported provider action")
    return await _orbit("POST", "/api", {"action": action, "pid": pid})


@router.post("/orbit/rules", dependencies=[Depends(writable)])
async def orbit_rules(body: OrbitRules):
    state = await _orbit("GET", "/api")
    known = set((state.get("services") or {}).keys())
    services = [s.strip() for s in body.services.split(",") if s.strip()]
    if not set(services) <= known:
        raise HTTPException(422, "unknown service")
    domains = [d.strip() for d in re.split(r"[\s,;]+", body.domains) if d.strip()]
    modern = body.modern in ("1", "true", "on", "yes")
    return await _orbit("POST", "/api", {"action": "rules", "services": services, "domains": domains, "modern": modern})


@router.post("/orbit/usage", dependencies=[Depends(writable)])
async def orbit_usage(body: OrbitUsage):
    return await _orbit("POST", "/api", {"action": "usage", "uid": body.uid, "pid": body.pid, "cap": body.amount})


UPDATE_TARGETS = ("hub", "homarr", "immich", "homeapp")


@router.get("/updates/status")
async def updates_status():
    return (await _call("GET", "/updates/status"))[0]


@router.post("/updates/{target}", dependencies=[Depends(writable)])
async def updates_run(target: str):
    if target not in UPDATE_TARGETS:
        raise HTTPException(422, "unsupported target")
    data, _ = await _call("POST", f"/updates/{target}", "LAB_TOKEN_CONTROL")
    return JSONResponse(data, status_code=202)


@router.post("/updates/{target}/fix", dependencies=[Depends(writable)])
async def updates_fix(target: str):
    if target not in UPDATE_TARGETS:
        raise HTTPException(422, "unsupported target")
    data, _ = await _call("POST", f"/updates/{target}/fix", "LAB_TOKEN_CONTROL")
    return JSONResponse(data, status_code=202)


MODULES = ("hub", "orbit", "omniroute", "hermes", "nextcloud", "docmost", "music")


class ModulePower(Strict):
    hours: int = Field(0, ge=0, le=168)
    days: int = Field(0, ge=0, le=365)


@router.get("/modules/status")
async def modules_status():
    return (await _call("GET", "/modules/status"))[0]


@router.post("/modules/{name}/{action}", dependencies=[Depends(writable)])
async def module_switch(name: str, action: str, body: ModulePower | None = None):
    if name not in MODULES:
        raise HTTPException(422, "unsupported module")
    if action not in ("on", "off"):
        raise HTTPException(422, "unsupported action")
    payload = body.model_dump() if body else {}
    data, _ = await _call("POST", f"/modules/{name}/{action}", "LAB_TOKEN_CONTROL", body=payload)
    return data
