# Hermes Home AI Lab — MVP

Домашняя AI-лаборатория на базе Hermes-агента: Telegram-бот с оркестрацией персон,
локальная LLM через LM Studio, изолированный tool-runner для CTF-тулинга,
Postgres+pgvector для аудита/памяти, STT на faster-whisper.

Реализация соответствует `docs/final-tz-hermes-home-lab.md`. Объём ограничен
критерием готовности MVP (раздел 16 ТЗ): orchestrator-router → business-analyst →
software-architect (цепочка с чекпоинтами), security-pentest-orchestrator →
tool-runner (CTF recon через nmap), memory-rag-writer (запись+retrieval в RAG).

## Структура репозитория (пересобери локально из приложенных файлов)

```
hermes-lab/
├── docker-compose.yml
├── .env.example
├── .gitignore
├── docs/
│   ├── final-tz-hermes-home-lab.md
│   ├── personas-registry.md
│   ├── skills-library.md
│   └── threat-model.md
├── agent/
│   ├── Dockerfile
│   ├── requirements.txt
│   └── app/
│       ├── __init__.py
│       ├── config.py
│       ├── llm_client.py
│       ├── db.py
│       ├── security.py
│       ├── personas_loader.py
│       ├── skills_loader.py
│       ├── tool_runner_client.py
│       ├── stt_client.py
│       ├── health.py
│       ├── orchestrator.py
│       ├── telegram_bot.py
│       ├── main.py
│       └── memory/
│           ├── __init__.py
│           ├── embedding.py
│           └── rag.py
├── tool-runner/
│   ├── Dockerfile
│   ├── requirements.txt
│   └── app/
│       ├── __init__.py
│       ├── allowlist.py
│       ├── audit.py
│       ├── sandbox.py
│       └── server.py
├── stt/
│   ├── Dockerfile
│   ├── requirements.txt
│   └── app/
│       ├── __init__.py
│       └── server.py
└── postgres/
    └── init.sql
```

Все файлы этой структуры прикреплены к сообщению по отдельности (архив не
доставляется корректно в этой среде). Разложи их по указанным путям локально.

## Архитектура

```
Windows Host: LM Studio  (127.0.0.1:1234, OpenAI-compatible API)
        ▲ host.docker.internal
WSL2 Ubuntu (отдельный непривилегированный пользователь, без /mnt/c)
 └─ docker network: hermes-net
     ├─ agent          — Telegram-бот, оркестратор, персоны, LLM-клиент
     ├─ tool-runner     — allowlisted CTF-тулинг (MVP: nmap), лимиты, аудит
     ├─ postgres        — pgvector, реестр персон/skills, аудит, topics, память
     └─ stt             — faster-whisper (ru), CPU
```

Никаких docker socket и host-directory mounts. Персистентность — только через
именованные volume: `postgres-data`, `ctf-workspace`, `agent-projects-data`.
Секреты — только через `.env` (не в Git).

## Явные допущения MVP

1. **Embeddings — плейсхолдер.** RAG использует детерминированный hashing-эмбеддинг
   (`agent/app/memory/embedding.py`), не настоящую sentence-transformer модель.
2. **Vision для фото не реализован** — TODO в `agent/app/telegram_bot.py`.
3. **CTF-тулинг ограничен `nmap`.** Полный список (netexec, Metasploit, Burp CLI,
   EyeWitness, trufflehog) — в `docs/skills-library.md`, но не забиндлен в tool-runner.
4. **Egress-фильтрация базовая** — bridge-сеть без allowlist по доменам/IP.
5. **Rate limiting Telegram не реализован.**

## Запуск

1. Установи Docker Engine внутри WSL2 (не Docker Desktop с Windows-интеграцией).
2. Скопируй `.env.example` → `.env`, заполни реальные значения.
3. Убедись, что LM Studio слушает `0.0.0.0:1234`, не только `127.0.0.1`.
4. Запусти:

   ```bash
   docker compose build
   docker compose up -d
   docker compose ps
   ```

## Проверка результата (критерий готовности MVP, ТЗ раздел 16)

| # | Критерий | Как проверить |
|---|---|---|
| 1 | Все 4 сервиса healthy | `docker compose ps` |
| 2 | Текст в новом топике → классификация, рабочая папка | `docker exec hermes-agent ls /app/projects/` |
| 3 | business-analyst → software-architect с чекпоинтами | Подтвердить "да" дважды, проверить `02-analysis.md`/`04-architecture.md` |
| 4 | CTF-skill через tool-runner с аудитом | `/recon <ip>` (IP в `ctf-workspace/targets_allowlist.txt`), проверить `audit_log` |
| 5 | RAG retrieval похожей задачи | Похожий запрос в новом топике |
| 6 | Откат работает | `docker compose down` + `up -d` с предыдущим тегом |

## Откат

```bash
docker compose down
git checkout <previous-tag>
docker compose up -d --build
```
