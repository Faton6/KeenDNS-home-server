# lab-bridge

Узкий мост хост-операций для home-api (ТЗ §3.2). Python stdlib, systemd-юнит
от непривилегированного пользователя `homeagent`, слушает только адрес шлюза
docker-сети управления `homeapp-mgmt` (172.30.0.1:8790).

Права: sudoers-файл `sudoers-lab-bridge` (только systemctl start/stop/restart
hermes-gateway.service и чтение gateway_state.json от debian), группа
systemd-journal для чтения журнала.

Токены: LAB_TOKEN_READ (GET), LAB_TOKEN_CONTROL (POST) из /etc/lab-bridge.env;
в браузер не передаются, home-api держит их в /etc/homeapp/api.env.

Методы: GET /health, /disk, /hermes/status, /hermes/profiles, /hermes/logs?tail=N,
/services/status, /jobs/{id}; POST /hermes/{start|stop|restart} → 202 {job_id}.
