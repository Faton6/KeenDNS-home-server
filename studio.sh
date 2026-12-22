#!/bin/sh
set -eu
cd "$(dirname "$0")"
umask 077
if [ ! -f hub/hub.env ]; then
  password=$(python3 -c 'import secrets;print(secrets.token_urlsafe(27))')
  sed "s/^HUB_PASSWORD=.*/HUB_PASSWORD=$password/" hub/hub.env.example >hub/hub.env
  printf 'Initial local password (saved in hub/hub.env): %s\n' "$password"
fi
if [ -f docker-compose.yml ]; then
  set -- -f docker-compose.yml -f compose.studio.yml
else
  set -- -f compose.studio.yml
  sed -i 's|^IMMICH_URL=http://immich-server:2283$|IMMICH_URL=http://host.docker.internal:2283|' hub/hub.env
fi
if grep -q '^VISION_URL=http://studio-vision:11434$' hub/hub.env; then
  docker compose "$@" --profile vision up -d studio-vision
  model=$(sed -n 's/^VISION_MODEL=//p' hub/hub.env)
  docker compose "$@" --profile vision exec -T studio-vision ollama pull "${model:-gemma3:4b}"
fi
docker compose "$@" config -q
docker compose "$@" up -d --no-deps --build studio
docker compose "$@" ps studio
