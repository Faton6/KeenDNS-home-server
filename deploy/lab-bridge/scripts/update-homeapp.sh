#!/bin/bash
set -euo pipefail
echo "== git: home_service"
REPO=/media/debian/service_disk/home_service
cd "$REPO"
# origin может быть локальным bare-зеркалом (владелец debian, скрипт — root).
# GIT_CONFIG_* передаются дочернему git-upload-pack, флаг -c — нет.
REMOTE=$(git -c safe.directory="$REPO" config --get remote.origin.url || true)
export GIT_CONFIG_COUNT=2
export GIT_CONFIG_KEY_0=safe.directory GIT_CONFIG_VALUE_0="$REPO"
export GIT_CONFIG_KEY_1=safe.directory GIT_CONFIG_VALUE_1="${REMOTE:-$REPO}"
git fetch origin main
git reset --hard origin/main
git --no-pager log --oneline -1
echo "== build homeapp/api:1"
docker build -q -f homeapp/Dockerfile -t homeapp/api:1 .
echo "== up api chat orbit-ui"
cd /media/debian/service_disk/homeapp
docker compose up -d api chat orbit-ui
sleep 3
docker ps --filter name=home- --format "{{.Names}} {{.Status}}"
echo "== done homeapp"
