"""Парсер docs/skills-library.md — трёхуровневая загрузка skills.
СОХРАНИ КАК agent/app/skills_loader.py"""
import re
from functools import lru_cache

from app.config import config

SKILL_BLOCK_RE = re.compile(
    r"### skill: (?P<name>[a-z0-9\-]+)\n```yaml\n(?P<frontmatter>.*?)```\n(?P<body>.*?)(?=\n### skill:|\n---|\Z)",
    re.DOTALL,
)


def _parse_frontmatter(raw: str) -> dict:
    result = {}
    for line in raw.strip().splitlines():
        if ":" not in line:
            continue
        key, _, value = line.partition(":")
        result[key.strip()] = value.strip()
    return result


@lru_cache(maxsize=1)
def _all_skills():
    path = f"{config.DOCS_ROOT}/skills-library.md"
    with open(path, "r", encoding="utf-8") as f:
        text = f.read()
    skills = {}
    for m in SKILL_BLOCK_RE.finditer(text):
        fm = _parse_frontmatter(m.group("frontmatter"))
        name = fm.get("name", m.group("name"))
        skills[name] = {
            "name": name, "description": fm.get("description", ""), "persona": fm.get("persona", ""),
            "autonomy_min": fm.get("autonomy_min", "L2"),
            "rag_on_complete": fm.get("rag_on_complete", "true") == "true",
            "body": m.group("body").strip(),
        }
    return skills


def list_level0():
    return {name: s["description"] for name, s in _all_skills().items()}


def get_level1(skill_name: str) -> dict:
    skills = _all_skills()
    if skill_name not in skills:
        raise KeyError(f"unknown skill: {skill_name!r}")
    return skills[skill_name]


def skills_for_persona(persona_id: str):
    return [s for s in _all_skills().values() if s["persona"] == persona_id]
