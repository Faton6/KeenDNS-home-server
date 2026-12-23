"""Оркестратор Hermes: classify -> business-analyst -> software-architect, с чекпоинтами.
СОХРАНИ КАК agent/app/orchestrator.py"""
import json
import os
import re
import unicodedata
from datetime import datetime

from app.config import config
from app.llm_client import llm_client
from app.personas_loader import list_level0 as personas_level0, get_system_prompt
from app.skills_loader import list_level0 as skills_level0
from app.memory.rag import write_memory, search_memory
from app.db import write_audit


def _slugify(text: str) -> str:
    text = unicodedata.normalize("NFKD", text).encode("ascii", "ignore").decode()
    text = re.sub(r"[^a-zA-Z0-9]+", "-", text).strip("-").lower()
    return (text or "task")[:40]


def new_task_slug(user_text: str) -> str:
    date_part = datetime.utcnow().strftime("%Y%m%d-%H%M%S")
    return f"{date_part}-{_slugify(user_text)}"


def project_path_for(task_slug: str) -> str:
    return os.path.join(config.PROJECTS_ROOT, task_slug)


def _write_file(project_path, filename, content):
    os.makedirs(project_path, exist_ok=True)
    with open(os.path.join(project_path, filename), "w", encoding="utf-8") as f:
        f.write(content)


def _append_file(project_path, filename, content):
    os.makedirs(project_path, exist_ok=True)
    with open(os.path.join(project_path, filename), "a", encoding="utf-8") as f:
        f.write(content + "\n")


def _read_file(project_path, filename) -> str:
    path = os.path.join(project_path, filename)
    if not os.path.exists(path):
        return ""
    with open(path, "r", encoding="utf-8") as f:
        return f.read()


def _write_state(project_path, state):
    _write_file(project_path, "state.json", json.dumps(state, ensure_ascii=False, indent=2))


def _read_state(project_path) -> dict:
    raw = _read_file(project_path, "state.json")
    return json.loads(raw) if raw else {}


async def classify_task(user_text: str) -> dict:
    personas_ctx = "\n".join(f"- {pid}: {desc}" for pid, desc in personas_level0().items())
    skills_ctx = "\n".join(f"- {name}: {desc}" for name, desc in skills_level0().items())

    prior = search_memory(user_text, top_k=2)
    prior_note = ""
    if prior:
        prior_note = "\n\nПохожие прошлые задачи найдены в памяти:\n" + "\n".join(
            f"- [{p['task_slug']}] {p['content'][:150]}..." for p in prior
        )

    system_prompt = get_system_prompt("orchestrator-router")
    user_prompt = f"""Доступные персоны (Level 0):
{personas_ctx}

Доступные skills (Level 0):
{skills_ctx}
{prior_note}

Сообщение пользователя: \"\"\"{user_text}\"\"\"

Ответь СТРОГО в формате JSON:
{{
  "task_type": "development|qa|pentest|research|personal|other",
  "classification_summary": "краткое описание классификации",
  "needs_clarification": true|false,
  "clarifying_question": "вопрос, если needs_clarification=true, иначе пустая строка",
  "autonomy_level": "L0|L1|L2|L3"
}}"""
    result = await llm_client.chat_json(
        [{"role": "system", "content": system_prompt}, {"role": "user", "content": user_prompt}]
    )
    result["prior_matches"] = prior
    return result


async def run_business_analyst(project_path, task_slug, user_text, clarifications) -> str:
    system_prompt = get_system_prompt("business-analyst")
    user_prompt = f"""Исходный запрос пользователя: \"\"\"{user_text}\"\"\"
Уточнения пользователя: \"\"\"{clarifications}\"\"\"

Составь анализ строго в формате Markdown с разделами:
## За
## Против
## Открытые риски
## Рекомендация

Явно помечай предположения как предположения, не как факты."""
    content = await llm_client.chat(
        [{"role": "system", "content": system_prompt}, {"role": "user", "content": user_prompt}], temperature=0.3
    )
    _write_file(project_path, "02-analysis.md", content)
    write_audit("business-analyst", task_slug, "analysis:complete",
                "feasibility-analysis skill executed", "L1", task_slug, "written to 02-analysis.md", True)
    write_memory(task_slug, "business-analyst", content, tags=["business-analyst", "analysis"])
    return content


async def run_software_architect(project_path, task_slug) -> str:
    analysis = _read_file(project_path, "02-analysis.md")
    intake = _read_file(project_path, "00-intake.md")
    system_prompt = get_system_prompt("software-architect")
    user_prompt = f"""Классификация задачи (00-intake.md):
{intake}

Бизнес-анализ (02-analysis.md):
{analysis}

Предложи архитектуру в формате Markdown: компоненты, границы ответственности,
выбор технологий с обоснованием, план деплоя, оценка сложности, явные компромиссы,
ASCII-диаграмма связей компонентов."""
    content = await llm_client.chat(
        [{"role": "system", "content": system_prompt}, {"role": "user", "content": user_prompt}], temperature=0.3
    )
    _write_file(project_path, "04-architecture.md", content)
    write_audit("software-architect", task_slug, "architecture:complete",
                "architecture-design skill executed", "L1", task_slug, "written to 04-architecture.md", True)
    write_memory(task_slug, "software-architect", content, tags=["software-architect", "architecture"])
    return content


def write_intake(project_path, task_slug, user_text, classification):
    content = f"""# Intake — {task_slug}

## Исходный запрос
{user_text}

## Классификация оркестратора
- task_type: {classification.get('task_type')}
- classification_summary: {classification.get('classification_summary')}
- autonomy_level: {classification.get('autonomy_level')}
"""
    _write_file(project_path, "00-intake.md", content)


def get_state(project_path) -> dict:
    return _read_state(project_path)


def set_state(project_path, **kwargs):
    state = _read_state(project_path)
    state.update(kwargs)
    _write_state(project_path, state)


def append_clarification(project_path, text):
    _append_file(project_path, "01-clarifications.md", f"- {text}")


def read_clarifications(project_path) -> str:
    return _read_file(project_path, "01-clarifications.md")
