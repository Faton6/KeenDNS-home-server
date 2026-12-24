#!/bin/bash
set -euo pipefail
echo "== git: home_service"
cd /media/debian/service_disk/home_service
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
