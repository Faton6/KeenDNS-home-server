"""Narrow proxy to the host lab-bridge. Homarr authenticates with the widget token;
bridge tokens stay server-side and are never returned to the browser."""

import os
import re

import httpx
from fastapi import APIRouter, Depends, HTTPException, Query
from fastapi.responses import JSONResponse

from .studio import authorize, writable

router = APIRouter(prefix="/lab", dependencies=[Depends(authorize)])
ACTION = re.compile(r"^(start|stop|restart)$")
JOB = re.compile(r"^[a-f0-9]{12}$")


def _bridge(token_name):
    url = os.getenv("LAB_URL", "").rstrip("/")
    token = os.getenv(token_name, "")
    if not url or len(token) < 32:
        raise HTTPException(503, "lab bridge is not configured")
    return url, {"Authorization": f"Bearer {token}"}


async def _call(method, path, token_name="LAB_TOKEN_READ", params=None):
    url, headers = _bridge(token_name)
    try:
        async with httpx.AsyncClient(timeout=25, trust_env=False) as client:
            response = await client.request(method, url + path, headers=headers, params=params)
    except httpx.HTTPError:
        raise HTTPException(502, "lab bridge is unreachable") from None
    if response.status_code == 401:
        raise HTTPException(502, "lab bridge rejected the configured token")
    if response.status_code == 404:
        raise HTTPException(404, "lab bridge has no such operation")
    try:
        data = response.json()
    except ValueError:
        raise HTTPException(502, "lab bridge returned invalid data") from None
    if response.status_code >= 400:
        raise HTTPException(502, "lab bridge rejected the request")
    return data


@router.get("/hermes/status")
async def hermes_status():
    return await _call("GET", "/hermes/status")


@router.get("/hermes/logs")
async def hermes_logs(tail: int = Query(100, ge=1, le=100)):
    return await _call("GET", "/hermes/logs", params={"tail": tail})


@router.post("/hermes/{action}", dependencies=[Depends(writable)])
async def hermes_action(action: str):
    if not ACTION.match(action):
        raise HTTPException(422, "unsupported action")
    data = await _call("POST", f"/hermes/{action}", "LAB_TOKEN_CONTROL")
    return JSONResponse(data, status_code=202)


@router.get("/jobs/{job_id}")
async def job(job_id: str):
    if not JOB.match(job_id):
        raise HTTPException(422, "invalid job id")
    return await _call("GET", f"/jobs/{job_id}")


@router.get("/services")
async def services():
    return await _call("GET", "/services/status")
