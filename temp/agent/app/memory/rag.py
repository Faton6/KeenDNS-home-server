"""memory-rag-writer — единая точка записи/чтения RAG.
СОХРАНИ КАК agent/app/memory/rag.py"""
import hashlib
import psycopg2.extras

from app.db import get_conn, write_audit
from app.memory.embedding import embed, to_pgvector_literal

SIMILARITY_THRESHOLD_RELEVANT = 0.35


def _content_hash(content: str) -> str:
    return hashlib.sha256(content.strip().encode("utf-8")).hexdigest()


def write_memory(task_slug: str, persona: str, content: str, tags: list) -> dict:
    content_hash = _content_hash(content)
    vec_literal = to_pgvector_literal(embed(content))

    with get_conn() as conn:
        with conn.cursor(cursor_factory=psycopg2.extras.RealDictCursor) as cur:
            cur.execute("SELECT id FROM memory_chunks WHERE content_hash = %s", (content_hash,))
            existing = cur.fetchone()
            if existing:
                write_audit(persona, task_slug, "memory_write:skipped_duplicate",
                            "identical content_hash already indexed", "L2",
                            f"memory_chunks.id={existing['id']}", "duplicate", True)
                return {"status": "duplicate", "id": existing["id"]}

            cur.execute(
                """INSERT INTO memory_chunks (task_slug, persona, content, content_hash, tags, embedding)
                   VALUES (%s, %s, %s, %s, %s, %s::vector) RETURNING id""",
                (task_slug, persona, content, content_hash, tags, vec_literal),
            )
            new_id = cur.fetchone()["id"]
        conn.commit()

    write_audit(persona, task_slug, "memory_write:indexed", "new artifact indexed to RAG",
                "L2", f"memory_chunks.id={new_id}", "success", True)
    return {"status": "indexed", "id": new_id}


def search_memory(query: str, top_k: int = 3):
    vec_literal = to_pgvector_literal(embed(query))
    with get_conn() as conn:
        with conn.cursor(cursor_factory=psycopg2.extras.RealDictCursor) as cur:
            cur.execute(
                """SELECT id, task_slug, persona, content, tags, 1 - (embedding <=> %s::vector) AS similarity
                   FROM memory_chunks ORDER BY embedding <=> %s::vector LIMIT %s""",
                (vec_literal, vec_literal, top_k),
            )
            rows = cur.fetchall()
    return [r for r in rows if r["similarity"] >= SIMILARITY_THRESHOLD_RELEVANT]
