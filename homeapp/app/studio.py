import httpx
from fastapi import APIRouter, HTTPException, Request

from .config import get_config

router = APIRouter(prefix="/studio")


def _hub_client() -> tuple[str, dict[str, str]]:
    config = get_config()
    if not config.studio_url or not config.studio_token:
        raise HTTPException(status_code=503, detail="studio hub is not configured")
    return config.studio_url.rstrip("/"), {"Authorization": f"Bearer {config.studio_token}"}


@router.get("/state")
async def studio_state() -> object:
    url, headers = _hub_client()
    try:
        async with httpx.AsyncClient(timeout=10) as client:
            response = await client.get(f"{url}/state", headers=headers)
    except httpx.HTTPError as error:
        raise HTTPException(status_code=502, detail="studio hub is unreachable") from error
    if response.status_code != 200:
        raise HTTPException(status_code=502, detail="studio hub returned an error")
    return response.json()


@router.post("/action")
async def studio_action(request: Request) -> object:
    url, headers = _hub_client()
    body = await request.body()
    try:
        async with httpx.AsyncClient(timeout=60) as client:
            response = await client.post(
                f"{url}/action",
                content=body,
                headers={**headers, "Content-Type": "application/json", "X-Home": "1"},
            )
    except httpx.HTTPError as error:
        raise HTTPException(status_code=502, detail="studio hub is unreachable") from error
    if response.status_code == 400:
        raise HTTPException(status_code=400, detail="studio hub rejected the action")
    if response.status_code != 200:
        raise HTTPException(status_code=502, detail="studio hub rejected the action")
    return response.json()
