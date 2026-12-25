#!/bin/bash
# Power switch for a heavy Home Lab module. Root-owned; fixed whitelist.
# Usage: module.sh <module> <on|off>
set -euo pipefail

module="${1:-}"
action="${2:-}"
if [ "$#" -ne 2 ]; then echo "usage: module.sh <module> <on|off>" >&2; exit 2; fi
case "$action" in on) verb=start ;; off) verb=stop ;; *) echo "unknown action: $action" >&2; exit 2 ;; esac

HS=/media/debian/service_disk/home_service
HA=/media/debian/service_disk/homeapp
DOC=/var/lib/self-host/.self-host

compose_apply() {
  # compose_apply <dir> <on|off> <compose-file>... -- <service>...
  local dir="$1" act="$2"; shift 2
  local files=() services=()
  while [ "$1" != "--" ]; do files+=(-f "$1"); shift; done
  shift
  services=("$@")
  ( cd "$dir"
    if [ "$act" = "on" ]; then
      docker compose "${files[@]}" up -d --no-deps "${services[@]}"
    else
      docker compose "${files[@]}" stop "${services[@]}"
    fi )
}

case "$module" in
  hub)
    compose_apply "$HS" "$action" "$HS/docker-compose.yml" "$HS/compose.studio.yml" -- studio ;;
  orbit)
    systemctl --no-block "$verb" orbit.service ;;
  omniroute)
    systemctl --no-block "$verb" omniroute.service ;;
  hermes)
    systemctl --no-block "$verb" hermes-gateway.service ;;
  nextcloud)
    if [ "$action" = "on" ]; then
      compose_apply "$HS" on "$HS/docker-compose.yml" -- nextcloud_db
      compose_apply "$HS" on "$HS/docker-compose.yml" -- nextcloud collabora
    else
      compose_apply "$HS" off "$HS/docker-compose.yml" -- nextcloud collabora nextcloud_db
    fi ;;
  docmost)
    if [ "$action" = "on" ]; then
      compose_apply "$DOC" on "$DOC/compose.yml" -- docmost-db docmost-redis
      compose_apply "$DOC" on "$DOC/compose.yml" -- docmost
    else
      compose_apply "$DOC" off "$DOC/compose.yml" -- docmost docmost-redis docmost-db
    fi ;;
  music)
    compose_apply "$HA" "$action" "$HA/docker-compose.yml" -- navidrome ;;
  *)
    echo "unknown module: $module" >&2; exit 2 ;;
esac

echo "module $module: $action ok"
