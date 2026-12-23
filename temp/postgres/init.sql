-- postgres/init.sql
CREATE EXTENSION IF NOT EXISTS vector;

CREATE TABLE IF NOT EXISTS personas (
    id                  TEXT PRIMARY KEY,
    responsibility      TEXT NOT NULL,
    min_autonomy        TEXT NOT NULL CHECK (min_autonomy IN ('L0','L1','L2','L3')),
    allowed_tools       JSONB NOT NULL DEFAULT '[]'::jsonb,
    last_security_review DATE,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS skills (
    name                TEXT PRIMARY KEY,
    persona             TEXT REFERENCES personas(id),
    autonomy_min        TEXT NOT NULL CHECK (autonomy_min IN ('L0','L1','L2','L3')),
    rag_on_complete      BOOLEAN NOT NULL DEFAULT true
);

CREATE TABLE IF NOT EXISTS telegram_topics (
    id                  BIGSERIAL PRIMARY KEY,
    chat_id             BIGINT NOT NULL,
    message_thread_id   BIGINT,
    task_slug           TEXT NOT NULL,
    project_path        TEXT NOT NULL,
    autonomy_level       TEXT NOT NULL CHECK (autonomy_level IN ('L0','L1','L2','L3')),
    task_type           TEXT,
    stage               TEXT NOT NULL DEFAULT 'classified',
    status              TEXT NOT NULL DEFAULT 'active',
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (chat_id, message_thread_id)
);

CREATE TABLE IF NOT EXISTS audit_log (
    id                  BIGSERIAL PRIMARY KEY,
    ts                  TIMESTAMPTZ NOT NULL DEFAULT now(),
    persona             TEXT,
    task_slug           TEXT,
    action              TEXT NOT NULL,
    reasoning           TEXT,
    autonomy_level       TEXT,
    target              TEXT,
    result              TEXT,
    success             BOOLEAN
);

CREATE INDEX IF NOT EXISTS idx_audit_log_task ON audit_log(task_slug);
CREATE INDEX IF NOT EXISTS idx_audit_log_ts ON audit_log(ts);

CREATE TABLE IF NOT EXISTS memory_chunks (
    id                  BIGSERIAL PRIMARY KEY,
    task_slug           TEXT,
    persona             TEXT,
    content             TEXT NOT NULL,
    content_hash        TEXT NOT NULL UNIQUE,
    tags                TEXT[] NOT NULL DEFAULT '{}',
    embedding           vector(256) NOT NULL,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_memory_chunks_embedding
    ON memory_chunks USING hnsw (embedding vector_cosine_ops);

INSERT INTO personas (id, responsibility, min_autonomy, allowed_tools, last_security_review) VALUES
    ('orchestrator-router', 'классификация запроса, создание рабочей папки, роутинг', 'L1', '["filesystem","persona_call","telegram"]', CURRENT_DATE),
    ('business-analyst', 'оценка идей, ТЗ, декомпозиция проекта', 'L1', '["filesystem","web_research_request"]', CURRENT_DATE),
    ('software-architect', 'архитектура, API/схемы БД', 'L1', '["filesystem","persona_call"]', CURRENT_DATE),
    ('software-developer', 'реализация, код-ревью, тесты', 'L1', '["filesystem","tool_runner","persona_call"]', CURRENT_DATE),
    ('devops-engineer', 'деплой, CI/CD, публикация', 'L1', '["filesystem","tool_runner"]', CURRENT_DATE),
    ('ux-designer', 'UX-ревью, структура презентаций', 'L2', '["filesystem"]', CURRENT_DATE),
    ('legal-checklist-advisor', 'первичный юридический чек-лист', 'L0', '["filesystem","web_research_request"]', CURRENT_DATE),
    ('finance-accountant-advisor', 'первичная финансовая оценка', 'L0', '["filesystem","web_research_request","finance_connector"]', CURRENT_DATE),
    ('web-research-persona', 'веб-поиск, сравнение вариантов', 'L2', '["web_search","fetch_url"]', CURRENT_DATE),
    ('evaluator-critic', 'верификация черновиков, сужение вариантов', 'L2', '["filesystem","web_search"]', CURRENT_DATE),
    ('security-pentest-orchestrator', 'CTF, пентест-методология, отчёты', 'L2', '["tool_runner","filesystem"]', CURRENT_DATE),
    ('research-scientist', 'обзор литературы, оценка источников, AI Security', 'L2', '["web_search","fetch_url","filesystem"]', CURRENT_DATE),
    ('travel-planner', 'маршруты, тайминги поездок', 'L3', '["web_search","fetch_url"]', CURRENT_DATE),
    ('presentation-builder', 'генерация PPTX', 'L1', '["filesystem","pptx_generate","persona_call"]', CURRENT_DATE),
    ('memory-rag-writer', 'единая точка записи в RAG', 'L2', '["memory_write"]', CURRENT_DATE)
ON CONFLICT (id) DO NOTHING;
