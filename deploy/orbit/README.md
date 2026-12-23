# Orbit на Debian (P4)

- Исходники: `AI-Home-Lab/orbit/` (app.py с единственной правкой — разрешён Host 172.30.0.1 для внутреннего адаптера; index.html, routes.py, requirements.txt; Orbit.cmd удалён).
- Установка: `/opt/orbit` (root), venv `/opt/orbit/venv`, БД `/var/lib/orbit/orbit.db` (копия orbit.db с Windows; пользователей 0, провайдеров 0, usage 0, config: telegram/instagram/youtube, modern=0).
- Системный пользователь `orbit` (nologin). Юнит `orbit.service`: uvicorn app:app --host 172.30.0.1 --port 8765, ORBIT_DB=/var/lib/orbit/orbit.db, ORBIT_PUBLIC=https://sub.kesha6.netcraze.pro (кандидат, подтверждает владелец), ProtectSystem=strict, ReadWritePaths=/var/lib/orbit.
- `orbit-fw.service`: iptables — 8765 только с lo и из 172.30.0.0/24 (адаптер home-api 172.30.0.2).
- Синхронизация источников: встроенная задача app.py (sync(), период 12 ч, проверка раз в 5 мин) работает, пока служба запущена.
- home-api: ORBIT_URL=http://172.30.0.1:8765; GET /lab/orbit/state → GET /api; POST /lab/orbit/change (Strict-модель, writable) → POST /api с X-Orbit: 1.
- Homarr: Custom Widget v2 «Сеть · Подписки» — состояние (enabled/domains/modern), список пользователей (ссылка, ↻ rotate, ✕ remove), форма выпуска (имя + vless), список провайдеров (узлы home/lte, ошибка, ↻ refresh). Base (0,12,6,4), Mobile (0,32,3,4); capabilities [state, addUser, rotate, removeUser, refresh].
- Проверено через адаптер из home-api: create user → rotate (токен изменился) → create provider (nodes home 1/lte 1) → remove provider/user; неверный VLESS → 400; состояние после теста пустое (0/0). Публичный HTML-панель: `/` не проксируется адаптером; прямой доступ с LAN отсечён iptables (кроме lo и mgmt-подсети).
- Открыто: формы «Маршруты» (services/domains/modern) и «Расход» (usage/limit) в виджете, QR, включение поддомена sub.* и прокси только GET /sub/<token> (владелец KeenDNS), полноценный отзыв ключей на сервере Xray (вне Orbit).
