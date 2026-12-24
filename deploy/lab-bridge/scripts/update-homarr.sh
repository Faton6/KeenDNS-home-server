#!/bin/bash
set -euo pipefail
cd /media/debian/service_disk/homeapp
echo "== pull homarr"
docker compose pull homarr
echo "== up homarr"
docker compose up -d --no-deps homarr
sleep 3
docker ps --filter name=homarr --format "{{.Names}} {{.Status}}"
echo "== done homarr"
