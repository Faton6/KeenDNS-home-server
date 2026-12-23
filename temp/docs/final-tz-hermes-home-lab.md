# Финальное ТЗ: Домашняя AI-лаборатория на базе Hermes-агента

Версия: 1.0. Статус: готово к реализации.

## 1. Цель проекта
Развернуть Hermes-агента в изолированной WSL2 с доступом через Telegram — мультиперсональный ассистент для IT/security, науки и бытовых задач, с контролируемой автономностью и долгосрочной памятью.

## 2. Окружение и ресурсы
Windows+WSL2(Ubuntu), отдельный непривилегированный пользователь без /mnt/c, Docker Engine, до 4 CPU/8GB RAM, LM Studio 127.0.0.1:1234 (OpenAI-compatible, vision), доступ через host.docker.internal (fallback host-gateway).

## 3. Архитектура сервисов
```
Windows Host: LM Studio (127.0.0.1:1234)
        ▲ host.docker.internal
WSL2 (отдельный пользователь)
 └─ hermes-net
     ├─ agent (Telegram, оркестратор, персоны, LLM-клиент)
     ├─ tool-runner (allowlist CTF-тулинг, лимиты, аудит; volume ctf-workspace)
     ├─ postgres (pgvector; персоны, аудит, топики, RAG)
     └─ stt (faster-whisper, ru, CPU)
```
Никаких docker socket/host-mount кроме ctf-workspace, postgres-data. Секреты только через .env.

## 4. Telegram-интеграция
Приватная супергруппа + Topics; топик=задача=message_thread_id; маппинг в Postgres; allowlist по chat_id/user_id.

## 5. Персоны (реестр — personas-registry.md)
orchestrator-router(L1), business-analyst(L1), software-architect(L1), software-developer(L1/L2), devops-engineer(L1), ux-designer(L2), legal-checklist-advisor(L0), finance-accountant-advisor(L0), web-research-persona(L2/L3), evaluator-critic(L2), security-pentest-orchestrator(L2), research-scientist(L2), travel-planner(L3/L1), presentation-builder(L1), memory-rag-writer(L2).

## 6. Autonomy
L0 draft-only, L1 checkpoint-gated, L2 autonomous-reversible+audit, L3 full (whitelist). Персона декларирует минимум, оркестратор не понижает.

## 7. Skills
Agent Skills формат (SKILL.md), 32 skill/6 доменов (skills-library.md). Level0 description всегда в контексте, Level1 полное тело по требованию, Level2 references по запросу skill.

## 8. Память
1) Рабочая память — markdown в projects/<slug>/. 2) Postgres — реестр персон, audit_log, telegram_topics. 3) RAG (pgvector) — индексация всего через memory-rag-writer с дедупликацией.

## 9. Context Engineering
Write/Select/Compress/Isolate.

## 10. Чекпоинты
После классификации; после анализа за/против; после ТЗ; после архитектуры; на этапах разработки; перед публикующим/деструктивным действием.

## 11. Снижение галлюцинаций
Structured outputs, CoT, tool use, verification loop, citation grounding.

## 12. Security governance
Реестр персон в Postgres, least privilege, санитизация untrusted-контента, аудит решений, circuit breaker, adversarial-тестирование.

## 13. Threat model (сводка)
Prompt injection→allowlist+untrusted marker; SSRF→egress-фильтр; command injection→structured calls; path traversal→канонизация путей; секреты→.env+.gitignore; доступ к боту→allowlist chat_id; истощение ресурсов→docker limits+timeout.

## 14. Требования к репозиторию
docker-compose.yml(4 сервиса), Dockerfile'ы, .env.example, .gitignore, health checks, README, personas-registry.md/skills-library.md как читаемые файлы.

## 15. Вне MVP
Kubernetes, message queues, отдельные vector-БД, полностью автономные параллельные агенты, импорт публичных skills-репо, детальный egress allowlist, rate limiting Telegram.

## 16. Критерий готовности MVP
1) все сервисы healthy; 2) сообщение→классификация+папка; 3) business-analyst→software-architect с чекпоинтами; 4) CTF-skill через tool-runner с аудитом+лимитами; 5) артефакт в RAG находится retrieval; 6) откат работает.

## 17. Следующий шаг
(1)compose+Dockerfile+env+healthchecks; (2)Level0/1/2 загрузка; (3)Telegram-топики в Postgres; (4)tool-runner allowlist+первый CTF-skill; (5)RAG-запись+retrieval.
