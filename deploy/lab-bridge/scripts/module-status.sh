#!/bin/bash
# Running state of switchable Home Lab modules as JSON (root).
set -euo pipefail
python3 - <<'PY'
import json
import subprocess


def container(name):
    r = subprocess.run(["docker", "inspect", "-f", "{{.State.Status}}", name], capture_output=True, text=True)
    return r.returncode == 0 and r.stdout.strip() in ("running", "restarting")


def unit(name):
    r = subprocess.run(["systemctl", "is-active", name], capture_output=True, text=True)
    return r.stdout.strip() in ("active", "activating", "reloading")


print(json.dumps({
    "hub": container("home_service-studio-1"),
    "orbit": unit("orbit.service"),
    "omniroute": unit("omniroute.service"),
    "hermes": unit("hermes-gateway.service"),
    "nextcloud": container("nextcloud") and container("nextcloud_db"),
    "docmost": container("selfhost-docmost-1"),
    "music": container("navidrome"),
}))
PY
