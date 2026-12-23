"""Tool-runner API — единственная точка выполнения CTF-тулинга (nmap, MVP).
СОХРАНИ КАК tool-runner/app/server.py"""
import os
import time
from pathlib import Path

from fastapi import FastAPI, HTTPException
from pydantic import BaseModel

from app.allowlist import resolve_binary, validate_target, validate_nmap_args, load_targets_allowlist
from app.audit import write_audit
from app.sandbox import run_sandboxed

app = FastAPI(title="hermes-tool-runner")

CTF_WORKSPACE = Path("/ctf-workspace").resolve()
TARGETS_FILE = CTF_WORKSPACE / "targets_allowlist.txt"

TIMEOUT_SECONDS = int(os.environ.get("TOOL_RUNNER_TIMEOUT_SECONDS", "120"))
MAX_CPU_SECONDS = int(os.environ.get("TOOL_RUNNER_MAX_CPU_SECONDS", "60"))
MAX_RSS_MB = int(os.environ.get("TOOL_RUNNER_MAX_RSS_MB", "512"))
MAX_PIDS = int(os.environ.get("TOOL_RUNNER_MAX_PIDS", "32"))


class ReconRequest(BaseModel):
    task_slug: str
    persona: str = "security-pentest-orchestrator"
    autonomy_level: str = "L2"
    target: str
    top_ports: int = 100
    reasoning: str


@app.get("/health")
def health():
    return {"status": "ok", "ctf_workspace": str(CTF_WORKSPACE)}


@app.post("/recon")
def recon(req: ReconRequest):
    allowlist = load_targets_allowlist(str(TARGETS_FILE))
    if not allowlist:
        raise HTTPException(412, "targets_allowlist.txt пуст/отсутствует — добавь таргет в ctf-workspace/targets_allowlist.txt")

    try:
        target = validate_target(req.target)
    except ValueError as e:
        write_audit(req.persona, req.task_slug, "recon", req.reasoning, req.autonomy_level, req.target, f"rejected: {e}", False)
        raise HTTPException(400, str(e))

    if target not in allowlist:
        write_audit(req.persona, req.task_slug, "recon", req.reasoning, req.autonomy_level, target, "rejected: not in allowlist", False)
        raise HTTPException(403, f"target {target!r} is not in ctf-workspace/targets_allowlist.txt")

    try:
        extra_args = validate_nmap_args(["-sV", "-Pn", "--top-ports", str(req.top_ports)])
    except ValueError as e:
        raise HTTPException(400, str(e))

    binary = resolve_binary("nmap")
    argv = [binary, *extra_args, target]

    write_audit(req.persona, req.task_slug, "recon:start", req.reasoning, req.autonomy_level, target, "dispatched", True)

    started = time.monotonic()
    result = run_sandboxed(argv, TIMEOUT_SECONDS, MAX_CPU_SECONDS, MAX_RSS_MB, MAX_PIDS, str(CTF_WORKSPACE))
    duration = round(time.monotonic() - started, 2)

    outcome = "timed_out" if result["timed_out"] else ("success" if result["returncode"] == 0 else f"exit_code={result['returncode']}")
    write_audit(req.persona, req.task_slug, "recon:complete", req.reasoning, req.autonomy_level, target, outcome,
                not result["timed_out"] and result["returncode"] == 0)

    return {"target": target, "duration_seconds": duration, "outcome": outcome,
            "stdout": result["stdout"], "stderr": result["stderr"]}
