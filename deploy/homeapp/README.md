# Homarr · базовое развёртывание (P1)

- Каталог на Debian: `/media/debian/service_disk/homeapp` (compose, `appdata/`).
- Секрет: `/etc/homeapp/homarr.env` (root, 0600) — только `SECRET_ENCRYPTION_KEY` (64 hex).
- Учётная запись владельца: логин `owner`, сгенерированный пароль — `/etc/homeapp/owner-credentials` (root, 0600).
  Сменить пароль в профиле Homarr или `docker exec homarr homarr reset-password -u owner`.
- Onboarding завершён (`onboarding.step=finish`), регистрация по приглашениям.
- Юнит: `homeapp.service` (enabled). Health: `GET http://192.168.1.100:7575/api/health/live`.
- Образ: `ghcr.io/homarr-labs/homarr:v2.17.1` (digest `sha256:b0b3ce2b…`), собранный форк — `homeapp/homarr:2.17.1-home.1`.

## Форк

`homarr/` — клон Homarr v2.17.1 (commit b7950da685b3bc54924e6e2a32a10bbfe03f1794), ветка `homeapp`.
Добавленные пути: `apps/nextjs/src/app/[locale]/home/**` (разделы /home/*), доступ по сессии Homarr и ролям.

Сборка: `docker build -t homeapp/homarr:2.17.1-home.1` в корне исходников на Debian (`/home/debian/homarr-src`).
