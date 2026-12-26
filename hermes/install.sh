#!/bin/sh
set -eu
cd "$(dirname "$0")"
umask 077
target="${HERMES_HOME:-$HOME/.hermes}/skills/study-coach"
mkdir -p "$target/scripts"
cp study-coach/SKILL.md "$target/"
cp study-coach/scripts/submit.py study-coach/scripts/coursekit.py "$target/scripts/"
python3 -m py_compile "$target/scripts/submit.py" "$target/scripts/coursekit.py"
printf 'Installed %s\n' "$target"
