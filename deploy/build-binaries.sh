#!/bin/bash
set -euo pipefail

# Статические бинари systemd-сервисов (CGO_ENABLED=0) в dist/.
# Скрипт переходит в корень репозитория (родитель deploy/), поэтому его можно
# запускать из любого каталога. hub и homeapp собираются Docker-образами:
#   docker build -f hub/Dockerfile .
#   docker build -f homeapp/Dockerfile -t homeapp/api:1 .
cd "$(dirname "$0")/.."

mkdir -p dist
for name in lab-bridge orbit home-catalog; do
  docker run --rm -e CGO_ENABLED=0 -v "$PWD":/src -w /src golang:1.26-bookworm \
    go build -trimpath -o dist/"$name" ./cmd/"$name"
done
sha256sum dist/*
