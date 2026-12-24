#!/bin/bash
set -euo pipefail
echo "== git: home_service"
REPO=/media/debian/service_disk/home_service
cd "$REPO"
GIT="git -c safe.directory=$REPO"
# origin может быть локальным bare-зеркалом (владелец debian, скрипт — root)
REMOTE=$($GIT config --get remote.origin.url || true)
case "$REMOTE" in
  /*) GIT="$GIT -c safe.directory=$REMOTE" ;;
esac
$GIT fetch origin main
$GIT reset --hard origin/main
$GIT --no-pager log --oneline -1
echo "== build studio"
docker compose -f docker-compose.yml -f compose.studio.yml build studio
echo "== up studio"
docker compose -f docker-compose.yml -f compose.studio.yml up -d --no-deps studio
sleep 3
docker ps --filter name=studio --format "{{.Names}} {{.Status}}"
echo "== done hub"
