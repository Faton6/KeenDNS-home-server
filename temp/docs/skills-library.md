# Библиотека Skills (Agent Skills формат)

Frontmatter: name, description(Level0), persona, autonomy_min, rag_on_complete.

---

## IT/Разработка

### skill: architecture-design
```yaml
name: architecture-design
description: Проектирование системной архитектуры — компоненты, границы, технологии с обоснованием.
persona: software-architect
autonomy_min: L1
rag_on_complete: true
```
Тело: ТЗ → декомпозиция → альтернативы/выбор → риски → ASCII-диаграмма → `04-architecture.md`.

### skill: code-review
```yaml
name: code-review
description: Ревью и рефакторинг кода — баги, антипаттерны, несоответствие архитектуре.
persona: software-developer
autonomy_min: L2
rag_on_complete: true
```
Тело: сверка с архитектурой → конкретные строки/файлы → исправление.

### skill: api-schema-design
```yaml
name: api-schema-design
description: Проектирование REST/GraphQL API и схем БД с версионированием.
persona: software-architect
autonomy_min: L1
rag_on_complete: true
```
Тело: сущности/связи → эндпоинты с идемпотентностью → breaking/non-breaking.

### skill: devops-cicd-setup
```yaml
name: devops-cicd-setup
description: Настройка CI/CD, health checks, процедур отката.
persona: devops-engineer
autonomy_min: L1
rag_on_complete: true
```
Тело: окружения → пайплайн с фикс. версиями → health check + rollback.

### skill: testing-strategy
```yaml
name: testing-strategy
description: Стратегия тестирования (unit/integration/e2e).
persona: software-developer
autonomy_min: L2
rag_on_complete: true
```
Тело: критичные пути → уровни тестирования → реально запущено vs предложено.

### skill: tech-documentation
```yaml
name: tech-documentation
description: Генерация технической документации (README, API-docs, ADR).
persona: software-developer
autonomy_min: L2
rag_on_complete: true
```
Тело: аудитория → стандартные разделы.

### skill: git-secret-scan
```yaml
name: git-secret-scan
description: Скан репозитория на утечки секретов (trufflehog).
persona: devops-engineer
autonomy_min: L2
rag_on_complete: true
```
Тело: trufflehog через tool-runner → находки, без значений секретов.

---

## Security/Пентест/CTF

### skill: recon-enumeration
```yaml
name: recon-enumeration
description: Разведка/энумерация инфраструктуры (nmap) против разрешённого таргета.
persona: security-pentest-orchestrator
autonomy_min: L2
rag_on_complete: true
```
Тело: подтвердить разрешение → tool-runner allowlist → структурировать результат.

### skill: web-app-security-review
```yaml
name: web-app-security-review
description: Методология проверки веб-приложений (SQLi/XSS/auth bypass).
persona: security-pentest-orchestrator
autonomy_min: L2
rag_on_complete: true
```
Тело: OWASP-чек-лист → методология на находку.

### skill: ad-exploitation-methodology
```yaml
name: ad-exploitation-methodology
description: Методология работы с Active Directory в лаб. среде.
persona: security-pentest-orchestrator
autonomy_min: L2
rag_on_complete: true
```
Тело: перечисление объектов → карта эскалации.

### skill: ctf-web
```yaml
name: ctf-web
description: Подходы к CTF web (SSTI, IDOR, десериализация).
persona: security-pentest-orchestrator
autonomy_min: L2
rag_on_complete: true
```
Тело: технология цели → классы уязвимостей → проверка гипотез.

### skill: ctf-pwn
```yaml
name: ctf-pwn
description: Подходы к CTF pwn (buffer overflow, ROP).
persona: security-pentest-orchestrator
autonomy_min: L2
rag_on_complete: true
```
Тело: защиты бинарника → эксплойт пошагово.

### skill: ctf-crypto
```yaml
name: ctf-crypto
description: Подходы к криптографическим CTF-задачам.
persona: security-pentest-orchestrator
autonomy_min: L2
rag_on_complete: true
```
Тело: тип шифра → известные слабости.

### skill: ctf-forensics
```yaml
name: ctf-forensics
description: Форензика CTF (файлы, стеганография, дампы).
persona: security-pentest-orchestrator
autonomy_min: L2
rag_on_complete: true
```
Тело: тип артефакта → инструментарий через tool-runner.

### skill: ctf-reverse
```yaml
name: ctf-reverse
description: Реверс-инжиниринг бинарников для CTF.
persona: security-pentest-orchestrator
autonomy_min: L2
rag_on_complete: true
```
Тело: статический анализ → ключевая логика.

### skill: pentest-report-writing
```yaml
name: pentest-report-writing
description: Структурированный пентест-отчёт с оценкой критичности.
persona: security-pentest-orchestrator
autonomy_min: L1
rag_on_complete: true
```
Тело: находка → доказательства → критичность → рекомендация.

### skill: threat-modeling
```yaml
name: threat-modeling
description: Модель угроз (STRIDE) для системы/проекта.
persona: security-pentest-orchestrator
autonomy_min: L2
rag_on_complete: true
```
Тело: границы доверия → категории угроз → мера снижения.

---

## Research/Наука

### skill: literature-review
```yaml
name: literature-review
description: Систематический обзор литературы с оценкой достоверности.
persona: research-scientist
autonomy_min: L2
rag_on_complete: true
```
Тело: сбор источников → классификация → синтез с цитированием.

### skill: source-credibility-assessment
```yaml
name: source-credibility-assessment
description: Оценка достоверности источника/утверждения.
persona: research-scientist
autonomy_min: L2
rag_on_complete: true
```
Тело: репутация, дата, подтверждения → вердикт.

### skill: hypothesis-methodology-structuring
```yaml
name: hypothesis-methodology-structuring
description: Структурирование гипотезы и методологии исследования.
persona: research-scientist
autonomy_min: L1
rag_on_complete: true
```
Тело: гипотеза → методология → ограничения.

### skill: ai-security-monitoring
```yaml
name: ai-security-monitoring
description: Поиск и синтез публикаций по AI Security.
persona: research-scientist
autonomy_min: L2
rag_on_complete: true
```
Тело: поиск публикаций → синтез с источником/датой.

---

## Бизнес/Продукт

### skill: feasibility-analysis
```yaml
name: feasibility-analysis
description: Оценка реализуемости идеи — за и против.
persona: business-analyst
autonomy_min: L1
rag_on_complete: true
```
Тело: уточнения → анализ → за/против → рекомендация.

### skill: spec-writing
```yaml
name: spec-writing
description: Составление ТЗ на основе идеи и уточнений.
persona: business-analyst
autonomy_min: L1
rag_on_complete: true
```
Тело: уточнения → разделы ТЗ → открытые вопросы явно.

### skill: legal-checklist
```yaml
name: legal-checklist
description: Первичный юридический чек-лист (не консультация).
persona: legal-checklist-advisor
autonomy_min: L0
rag_on_complete: true
```
Тело: см. промпт legal-checklist-advisor.

### skill: finance-estimation
```yaml
name: finance-estimation
description: Первичная финансовая оценка — не бухгалтерская консультация.
persona: finance-accountant-advisor
autonomy_min: L0
rag_on_complete: true
```
Тело: см. промпт finance-accountant-advisor.

### skill: project-decomposition
```yaml
name: project-decomposition
description: Декомпозиция проекта на этапы с рисками и чекпоинтами.
persona: business-analyst
autonomy_min: L1
rag_on_complete: true
```
Тело: этапы → риск/зависимость/чекпоинт.

---

## Личные/бытовые задачи

### skill: travel-route-optimization
```yaml
name: travel-route-optimization
description: Оптимальный маршрут с учётом тайминга и дедлайнов.
persona: travel-planner
autonomy_min: L3
rag_on_complete: true
```
Тело: вводные → веб-поиск данных → маршрут с запасом.

### skill: hotel-flight-comparison
```yaml
name: hotel-flight-comparison
description: Поиск и сравнение отелей/билетов, сужение воронки.
persona: web-research-persona
autonomy_min: L3
rag_on_complete: true
```
Тело: web-research+evaluator-critic → таблица сравнения.

### skill: image-based-product-search
```yaml
name: image-based-product-search
description: Поиск товара по изображению со ссылкой на источник.
persona: web-research-persona
autonomy_min: L2
rag_on_complete: true
```
Тело: описание от vision → поисковые запросы → товары → источник+цена.

### skill: presentation-generation
```yaml
name: presentation-generation
description: Генерация презентации PPTX по плану/теме.
persona: presentation-builder
autonomy_min: L1
rag_on_complete: true
```
Тело: аудитория/тон → структура → PPTX через python-pptx.

### skill: voice-task-transcription
```yaml
name: voice-task-transcription
description: Транскрипция голосового сообщения (ru) в задачу.
persona: orchestrator-router
autonomy_min: L2
rag_on_complete: false
```
Тело: аудио в STT → текст → оркестратору как обычное сообщение.

---

## Meta/Оркестрация

### skill: task-classification-routing
```yaml
name: task-classification-routing
description: Классификация запроса и выбор персон/skills.
persona: orchestrator-router
autonomy_min: L1
rag_on_complete: false
```
Тело: см. промпт orchestrator-router.

### skill: checkpoint-confirmation
```yaml
name: checkpoint-confirmation
description: Структурированный чекпоинт для подтверждения пользователем.
persona: orchestrator-router
autonomy_min: L0
rag_on_complete: false
```
Тело: вопрос с вариантами "да/нет/правки" → ожидание ответа.

### skill: memory-write
```yaml
name: memory-write
description: Запись артефакта в RAG через memory-rag-writer.
persona: memory-rag-writer
autonomy_min: L2
rag_on_complete: true
```
Тело: см. промпт memory-rag-writer.

### skill: verification-loop
```yaml
name: verification-loop
description: Проверка черновика перед финальным ответом.
persona: evaluator-critic
autonomy_min: L2
rag_on_complete: false
```
Тело: неподтверждённые утверждения → источник или удаление.

### skill: citation-grounding
```yaml
name: citation-grounding
description: Привязка фактов к источнику.
persona: web-research-persona
autonomy_min: L2
rag_on_complete: false
```
Тело: источник рядом с фактом; противоречия — обе версии явно.
