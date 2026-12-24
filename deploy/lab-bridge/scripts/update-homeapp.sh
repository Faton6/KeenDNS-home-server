#!/bin/bash
set -euo pipefail
SRC=/media/debian/service_disk/home_service/homeapp
BACKEND=/media/debian/service_disk/homeapp/backend
echo "== sync homeapp sources"
rsync -a --delete --exclude __pycache__ --exclude '*.pyc' "$SRC"/ "$BACKEND"/
echo "== build homeapp/api:1"
cd "$BACKEND"
docker build -q -t homeapp/api:1 .
echo "== up api chat orbit-ui"
cd /media/debian/service_disk/homeapp
docker compose up -d api chat orbit-ui
sleep 3
docker ps --filter name=home- --format "{{.Names}} {{.Status}}"
echo "== done homeapp"
