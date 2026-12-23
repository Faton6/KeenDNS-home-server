import httpx
from fastapi import APIRouter, HTTPException, Request
from pydantic import BaseModel

from .config import get_config

router = APIRouter(prefix="/studio")


class PostAction(BaseModel):
    action: str
    rev: int


def _hub_client() -> tuple[str, dict[str, str]]:
    config = get_config()
    if not config.studio_url or not config.studio_token:
        raise HTTPException(status_code=503, detail="studio hub is not configured")
    return config.studio_url.rstrip("/"), {"Authorization": f"Bearer {config.studio_token}"}


async def _hub_get_state(url: str, headers: dict[str, str]) -> dict:
    try:
        async with httpx.AsyncClient(timeout=10) as client:
            response = await client.get(f"{url}/state", headers=headers)
    except httpx.HTTPError as error:
        raise HTTPException(status_code=502, detail="studio hub is unreachable") from error
    if response.status_code != 200:
        raise HTTPException(status_code=502, detail="studio hub returned an error")
    return response.json()


async def _hub_post_action(url: str, headers: dict[str, str], body: dict) -> dict:
    try:
        async with httpx.AsyncClient(timeout=60) as client:
            response = await client.post(
                f"{url}/action",
                json=body,
                headers={**headers, "X-Home": "1"},
            )
    except httpx.HTTPError as error:
        raise HTTPException(status_code=502, detail="studio hub is unreachable") from error
    if response.status_code == 400:
        raise HTTPException(status_code=400, detail="studio hub rejected the action")
    if response.status_code != 200:
        raise HTTPException(status_code=502, detail="studio hub rejected the action")
    return response.json()


@router.get("/state")
async def studio_state() -> object:
    url, headers = _hub_client()
    return await _hub_get_state(url, headers)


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


@router.post("/posts/{post_id}/action")
async def studio_post_action(post_id: int, payload: PostAction) -> object:
    if payload.action not in ("approve", "reject", "restore", "exported", "cancel", "resolve"):
        raise HTTPException(status_code=422, detail="unsupported action")
    url, headers = _hub_client()
    state = await _hub_get_state(url, headers)
    post = next((item for item in state.get("posts", []) if item.get("id") == post_id), None)
    if post is None:
        raise HTTPException(status_code=404, detail="post not found")
    if post.get("rev") != payload.rev:
        raise HTTPException(status_code=409, detail="post was changed, reload the widget")
    body: dict = {"id": post_id, "rev": payload.rev, "action": payload.action}
    if payload.action == "approve":
        data = post.get("data") or {}
        if post.get("kind") == "media":
            body["copy"] = {"ig": data.get("ig", "")}
            body["files"] = data.get("files", [])
            body["targets"] = ["ig"]
        else:
            copy = {key: data.get(key, "") for key in ("tg", "x", "li")}
            body["copy"] = copy
            body["targets"] = list(copy)
    return await _hub_post_action(url, headers, body)
