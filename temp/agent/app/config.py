"""Конфигурация agent-контейнера — только из переменных окружения (.env).
СОХРАНИ КАК agent/app/config.py"""
import os


class Config:
    TELEGRAM_BOT_TOKEN = os.environ["TELEGRAM_BOT_TOKEN"]
    TELEGRAM_ALLOWED_CHAT_ID = int(os.environ["TELEGRAM_ALLOWED_CHAT_ID"])
    TELEGRAM_ALLOWED_USER_ID = int(os.environ["TELEGRAM_ALLOWED_USER_ID"])

    LLM_BASE_URL = os.environ.get("LLM_BASE_URL", "http://host.docker.internal:1234/v1")
    LLM_API_KEY = os.environ.get("LLM_API_KEY", "")
    LLM_MODEL = os.environ.get("LLM_MODEL", "")

    POSTGRES_HOST = os.environ.get("POSTGRES_HOST", "postgres")
    POSTGRES_PORT = os.environ.get("POSTGRES_PORT", "5432")
    POSTGRES_USER = os.environ.get("POSTGRES_USER", "hermes")
    POSTGRES_PASSWORD = os.environ.get("POSTGRES_PASSWORD", "")
    POSTGRES_DB = os.environ.get("POSTGRES_DB", "hermes_lab")

    TOOL_RUNNER_URL = os.environ.get("TOOL_RUNNER_URL", "http://tool-runner:8080")
    STT_URL = os.environ.get("STT_URL", "http://stt:8090")

    PROJECTS_ROOT = "/app/projects"
    DOCS_ROOT = "/app/docs"


config = Config()
