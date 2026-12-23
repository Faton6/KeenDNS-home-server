#!/bin/sh
set -eu
cd "$(dirname "$0")"
umask 077
if [ ! -f hub/hub.env ]; then
  password=$(python3 -c 'import secrets;print(secrets.token_urlsafe(27))')
  sed "s/^HUB_PASSWORD=.*/HUB_PASSWORD=$password/" hub/hub.env.example >hub/hub.env
  printf 'Initial local password (saved in hub/hub.env): %s\n' "$password"
fi
if [ "$#" -gt 0 ]; then
  if [ "$1" = "--manager" ]; then
    docker compose -f docker-compose.yml -f compose.studio.yml -f compose.studio.manager.yml config -q
  fi
  python3 configure_studio.py "$@"
fi
if [ -f docker-compose.yml ]; then
  set -- -f docker-compose.yml -f compose.studio.yml
else
  set -- -f compose.studio.yml
  sed -i 's|^IMMICH_URL=http://immich-server:2283$|IMMICH_URL=http://host.docker.internal:2283|' hub/hub.env
fi
if grep -q '^STUDIO_MANAGER_ALERTS=1$' hub/hub.env; then
  set -- "$@" -f compose.studio.manager.yml
fi
if grep -q '^VISION_URL=http://studio-vision:11434$' hub/hub.env; then
  docker compose "$@" --profile vision up -d studio-vision
  tries=0
  until docker compose "$@" --profile vision exec -T studio-vision ollama list >/dev/null 2>&1; do
    tries=$((tries+1))
    [ "$tries" -lt 30 ] || exit 1
    sleep 2
  done
  model=$(sed -n 's/^VISION_MODEL=//p' hub/hub.env)
  docker compose "$@" --profile vision exec -T studio-vision ollama show "${model:-gemma3:4b}" >/dev/null 2>&1 ||
    docker compose "$@" --profile vision exec -T studio-vision ollama pull "${model:-gemma3:4b}"
fi
docker compose "$@" config -q
docker compose "$@" up -d --no-deps --build studio
docker compose "$@" ps studio
docker compose "$@" exec -T studio python -c '
import connections
connections.load()
for service,status in connections.diagnose().items():
    print(service, "·", status)
'
