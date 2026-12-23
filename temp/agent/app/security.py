"""Least-privilege + autonomy order. Circuit breaker.
СОХРАНИ КАК agent/app/security.py"""
from app.db import get_persona_allowed_tools, write_audit

AUTONOMY_ORDER = {"L0": 0, "L1": 1, "L2": 2, "L3": 3}


def autonomy_at_least(level: str, minimum: str) -> bool:
    return AUTONOMY_ORDER.get(level, 0) >= AUTONOMY_ORDER.get(minimum, 0)


def enforce_min_autonomy(task_autonomy: str, persona_min_autonomy: str) -> str:
    if AUTONOMY_ORDER.get(task_autonomy, 0) < AUTONOMY_ORDER.get(persona_min_autonomy, 0):
        return persona_min_autonomy
    return task_autonomy


class PermissionDenied(Exception):
    pass


def check_tool_permission(persona_id: str, tool: str, task_slug: str, reasoning: str):
    allowed = get_persona_allowed_tools(persona_id)
    if tool not in allowed:
        write_audit(persona_id, task_slug, f"circuit_breaker:denied_tool:{tool}", reasoning,
                    "N/A", tool, f"persona {persona_id!r} not allowed to use {tool!r}; allowed={allowed}", False)
        raise PermissionDenied(
            f"Персона {persona_id!r} попыталась использовать {tool!r}, не входящий в её allowlist ({allowed}). "
            "Действие заблокировано, эскалировано в audit_log."
        )
