"""Owner-only catalog. Mounted behind lab.authorize, no Docker access in home-api."""
from typing import Literal

import httpx
from fastapi import APIRouter, Depends, HTTPException
from pydantic import Field

from .studio import Strict, writable

router = APIRouter(prefix="/catalog")
WRITE = [Depends(writable)]


class App(Strict):
    id: str = Field(pattern=r"^[a-z0-9][a-z0-9-]{0,62}$")


class Plan(App):
    port: int = Field(ge=1024, le=65535)


class Install(Plan):
    revision: int = Field(ge=0, lt=2**52)
    confirm: Literal[True]


class Mapping(App):
    dns: str = Field(min_length=1, max_length=128)
    port: int = Field(ge=0, le=65535)
    active: bool


async def call(path, body=None):
    transport = httpx.AsyncHTTPTransport(uds="/run/home-catalog/api.sock")
    try:
        async with httpx.AsyncClient(transport=transport, timeout=48, trust_env=False) as client:
            response = await client.post("http://catalog/" + path, json=body.model_dump() if body else {})
            data = response.json()
    except (httpx.HTTPError, ValueError):
        raise HTTPException(503, "Служба каталога недоступна.") from None
    if not response.is_success:
        raise HTTPException(response.status_code, data.get("detail", "Ошибка каталога."))
    return data


@router.get("")
async def state():
    return await call("catalog")


@router.post("/plan", dependencies=WRITE)
async def plan(body: Plan):
    return await call("plan", body)


@router.post("/install", dependencies=WRITE, status_code=202)
async def install(body: Install):
    return await call("install", body)


@router.post("/domain", dependencies=WRITE)
async def domain(body: Mapping):
    return await call("domain", body)
