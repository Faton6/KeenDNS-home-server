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
echo "== build studio"
docker compose -f docker-compose.yml -f compose.studio.yml build studio
echo "== up studio"
docker compose -f docker-compose.yml -f compose.studio.yml up -d --no-deps studio
sleep 3
docker ps --filter name=studio --format "{{.Names}} {{.Status}}"
echo "== done hub"
