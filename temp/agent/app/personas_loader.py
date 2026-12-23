"""Парсер docs/personas-registry.md — Level 0/1 загрузка персон.
СОХРАНИ КАК agent/app/personas_loader.py"""
import re
from functools import lru_cache

from app.config import config

SECTION_RE = re.compile(r"^## (?P<id>[a-z0-9\-]+)\s*$", re.MULTILINE)


@lru_cache(maxsize=1)
def _raw_sections():
    path = f"{config.DOCS_ROOT}/personas-registry.md"
    with open(path, "r", encoding="utf-8") as f:
        text = f.read()
    matches = list(SECTION_RE.finditer(text))
    sections = {}
    for i, m in enumerate(matches):
        pid = m.group("id")
        start = m.end()
        end = matches[i + 1].start() if i + 1 < len(matches) else len(text)
        sections[pid] = text[start:end].strip()
    return sections


def list_level0():
    result = {}
    for pid, body in _raw_sections().items():
        m = re.search(r"\*\*Когда применять:\*\*\s*(.+)", body)
        result[pid] = m.group(1).strip() if m else ""
    return result


def get_level1(persona_id: str) -> str:
    sections = _raw_sections()
    if persona_id not in sections:
        raise KeyError(f"unknown persona: {persona_id!r}")
    return sections[persona_id]


def get_system_prompt(persona_id: str) -> str:
    body = get_level1(persona_id)
    m = re.search(r"\*\*Системный промпт:\*\*\s*(.+?)(?=\n\*\*Autonomy:)", body, re.DOTALL)
    return m.group(1).strip() if m else body
