"""Postgres-доступ agent-контейнера: топики, аудит, реестр персон.
СОХРАНИ КАК agent/app/db.py"""
import psycopg2
import psycopg2.extras
from contextlib import contextmanager

from app.config import config

DSN = (
    f"host={config.POSTGRES_HOST} port={config.POSTGRES_PORT} "
    f"user={config.POSTGRES_USER} password={config.POSTGRES_PASSWORD} "
    f"dbname={config.POSTGRES_DB}"
)


@contextmanager
def get_conn():
    conn = psycopg2.connect(DSN)
    try:
        yield conn
    finally:
        conn.close()


def check_connection() -> bool:
    try:
        with get_conn() as conn:
            with conn.cursor() as cur:
                cur.execute("SELECT 1")
                cur.fetchone()
        return True
    except Exception:
        return False


def get_topic(chat_id, message_thread_id):
    with get_conn() as conn:
        with conn.cursor(cursor_factory=psycopg2.extras.RealDictCursor) as cur:
            cur.execute(
                "SELECT * FROM telegram_topics WHERE chat_id = %s AND message_thread_id IS NOT DISTINCT FROM %s",
                (chat_id, message_thread_id),
            )
            return cur.fetchone()


def create_topic(chat_id, message_thread_id, task_slug, project_path, autonomy_level, task_type):
    with get_conn() as conn:
        with conn.cursor(cursor_factory=psycopg2.extras.RealDictCursor) as cur:
            cur.execute(
                """INSERT INTO telegram_topics (chat_id, message_thread_id, task_slug, project_path, autonomy_level, task_type)
                   VALUES (%s, %s, %s, %s, %s, %s)
                   ON CONFLICT (chat_id, message_thread_id) DO UPDATE SET status = 'active'
                   RETURNING *""",
                (chat_id, message_thread_id, task_slug, project_path, autonomy_level, task_type),
            )
            conn.commit()
            return cur.fetchone()


def update_topic_stage(chat_id, message_thread_id, stage: str):
    with get_conn() as conn:
        with conn.cursor() as cur:
            cur.execute(
                "UPDATE telegram_topics SET stage = %s WHERE chat_id = %s AND message_thread_id IS NOT DISTINCT FROM %s",
                (stage, chat_id, message_thread_id),
            )
        conn.commit()


def write_audit(persona, task_slug, action, reasoning, autonomy_level, target, result, success):
    with get_conn() as conn:
        with conn.cursor() as cur:
            cur.execute(
                """INSERT INTO audit_log (persona, task_slug, action, reasoning, autonomy_level, target, result, success)
                   VALUES (%s, %s, %s, %s, %s, %s, %s, %s)""",
                (persona, task_slug, action, reasoning, autonomy_level, target, result, success),
            )
        conn.commit()


def get_persona_allowed_tools(persona_id: str):
    with get_conn() as conn:
        with conn.cursor() as cur:
            cur.execute("SELECT allowed_tools FROM personas WHERE id = %s", (persona_id,))
            row = cur.fetchone()
            return row[0] if row else []
