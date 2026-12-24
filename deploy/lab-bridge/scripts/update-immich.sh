#!/bin/bash
set -euo pipefail
cd /media/debian/service_disk/home_service
echo "== pull immich"
docker compose -f docker-compose.yml pull immich-server immich-machine-learning
echo "== up immich"
docker compose -f docker-compose.yml up -d immich-server immich-machine-learning
sleep 5
docker ps --filter name=immich --format "{{.Names}} {{.Status}}"
echo "== done immich"
