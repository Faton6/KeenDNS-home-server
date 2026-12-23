"""HTTP-клиент к tool-runner.
СОХРАНИ КАК agent/app/tool_runner_client.py"""
import httpx

from app.config import config


async def recon(task_slug: str, target: str, reasoning: str, top_ports: int = 100) -> dict:
    payload = {"task_slug": task_slug, "persona": "security-pentest-orchestrator",
               "autonomy_level": "L2", "target": target, "top_ports": top_ports, "reasoning": reasoning}
    async with httpx.AsyncClient(timeout=150.0) as client:
        resp = await client.post(f"{config.TOOL_RUNNER_URL}/recon", json=payload)
        if resp.status_code >= 400:
            return {"error": resp.status_code, "detail": resp.text}
        return resp.json()


async def ping() -> bool:
    try:
        async with httpx.AsyncClient(timeout=3.0) as client:
            resp = await client.get(f"{config.TOOL_RUNNER_URL}/health")
            return resp.status_code == 200
    except Exception:
        return False
