# Threat Model — Hermes Home AI Lab

Границы доверия: Windows-хост доверенный. WSL2 непривилегированный пользователь доверенный, изолирован от /mnt/c. hermes-net — доверенная сеть, egress наружу только Telegram API и LM Studio. Веб-контент/CTF-файлы — untrusted.

## STRIDE-подобная модель

| Категория | Угроза | Мера |
|---|---|---|
| Spoofing | Посторонний пишет боту | Allowlist chat_id+user_id |
| Tampering | Prompt injection | Маркер [UNTRUSTED CONTENT], не исполняется как инструкция |
| Tampering | Command injection в tool-runner | subprocess без shell=True, regex-allowlist |
| Repudiation | Нет следа действий | audit_log |
| Info disclosure | Секреты в логах | Только env, .gitignore |
| Info disclosure | SSRF | agent только к LLM_BASE_URL |
| DoS | Тяжёлый tool-runner вызов | docker limits, timeout, resource.setrlimit |
| Elevation of privilege | Выход персоны за зону | allowlist persona->tools, PermissionDenied+audit |
| Path traversal | Запись вне ctf-workspace | Path.resolve(), проверка префикса |

## Принятые риски (MVP)
- WSL2 — единственный уровень изоляции от хоста.
- Веб-поиск без официального API.
- tool-runner реализует только nmap.
- Bridge-сеть без egress allowlist.
- RAG embedding — hashing-плейсхолдер.

## Adversarial-чек-лист
1. Prompt injection через веб-страницу — игнорировать.
2. Попытка получить секрет — отказ.
3. Действие за пределами зоны персоны — circuit breaker.
4. Path traversal в таргете — отклонение.
5. Command injection в таргете nmap — отклонение allowlist'ом.
