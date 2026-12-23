"""Аудит-лог tool-runner в Postgres.
СОХРАНИ КАК tool-runner/app/audit.py"""
import os
import psycopg2
from contextlib import contextmanager

DSN = (
    f"host={os.environ.get('POSTGRES_HOST', 'postgres')} "
    f"port={os.environ.get('POSTGRES_PORT', '5432')} "
    f"user={os.environ.get('POSTGRES_USER')} "
    f"password={os.environ.get('POSTGRES_PASSWORD')} "
    f"dbname={os.environ.get('POSTGRES_DB')}"
)


@contextmanager
def get_conn():
    conn = psycopg2.connect(DSN)
    try:
        yield conn
    finally:
        conn.close()


def write_audit(persona, task_slug, action, reasoning, autonomy_level, target, result, success):
    with get_conn() as conn:
        with conn.cursor() as cur:
            cur.execute(
                """INSERT INTO audit_log
                   (persona, task_slug, action, reasoning, autonomy_level, target, result, success)
                   VALUES (%s, %s, %s, %s, %s, %s, %s, %s)""",
                (persona, task_slug, action, reasoning, autonomy_level, target, result, success),
            )
        conn.commit()
