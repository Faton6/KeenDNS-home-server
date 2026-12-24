# lab-bridge

Узкий мост хост-операций для home-api (ТЗ §3.2). Python stdlib, systemd-юнит
от непривилегированного пользователя `homeagent`, слушает только адрес шлюза
docker-сети управления `homeapp-mgmt` (172.30.0.1:8790).

Права: sudoers-файл `sudoers-lab-bridge` (systemctl start/stop/restart
hermes-gateway.service и omniroute.service; чтение gateway_state.json и
~/.omniroute/.env от debian), группа systemd-journal для журнала.

Токены: LAB_TOKEN_READ (GET), LAB_TOKEN_CONTROL (POST) из /etc/lab-bridge.env;
в браузер не передаются, home-api держит их в /etc/homeapp/api.env.

Методы (P2/P3):
- GET /health, /disk, /services/status, /jobs/{id}
- GET /hermes/status, /hermes/profiles, /hermes/logs?tail=N; POST /hermes/{start|stop|restart}
- GET /omniroute/status, /omniroute/errors?limit=N; POST /omniroute/{start|stop|restart};
  POST /omniroute/keys {name} → 201 (ключ показывается один раз); DELETE… см. POST /omniroute/keys/{id}
- GET /host/local-ai/status (состояния: Нет связи / Получен ответ / Запускается /
  Basalt доступен / Модель готова / Ошибка; проверка статуса не будит компьютер)
- POST /wol/local-ai — один пакет на зафиксированный MAC, затем окно ожидания
  LOCAL_AI_WOL_TIMEOUT (180 с); повторный запуск в окне → 409; MAC не задан → 400

OmniRoute-адаптер входит в штатный `/api` под сессией (пароль из
~/.omniroute/.env), токены/секреты наружу не возвращаются; запросы и тела
не логируются, в /omniroute/errors — только сообщения журнала уровня warn/error.

Обновления сервисов и ИИ-воркер:
- GET /updates/status — по целям hub/homarr/immich/homeapp: идёт ли обновление, последний
  результат (state, exit, время, хвост вывода), последний запуск ИИ-воркера;
- POST /updates/{target} — запуск sudo-скрипта /opt/lab-bridge/scripts/update-{target}.sh
  (job, 202; повтор во время выполнения → 409); скрипты root-owned и разрешены в sudoers;
- POST /updates/{target}/fix — ИИ-воркер: POST /p/<HERMES_FIX_PROFILE>/v1/runs в Hermes gateway
  (ключ HERMES_FIX_KEY из /etc/lab-bridge.env, тот же, что у чата) с контекстом ошибки; фоновый
  опрос статуса run (до 30 мин), результат — в /updates/status (поле fix) и в audit.log.
- Последние результаты хранятся в /var/lib/lab-bridge/updates.json (переживают рестарт).
