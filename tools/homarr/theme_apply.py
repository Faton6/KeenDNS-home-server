#!/usr/bin/env python3
"""Apply a saved Homarr custom theme JSON (preset/theme/customCss) via owner session."""
import json
import pathlib
import sys

from homarr_widgets import call, login

if __name__ != "__main__" or len(sys.argv) != 2:
    raise SystemExit("usage: theme_apply.py <theme-json>")

path = pathlib.Path(sys.argv[1])
doc = json.loads(path.read_text(encoding="utf-8"))
custom = {key: doc[key] for key in ("preset", "theme", "customCss") if key in doc}
if "preset" not in custom:
    custom["preset"] = "default"
if "theme" not in custom:
    custom["theme"] = {}
login()
code, res = call("theme.update", {"themeId": "custom", "customTheme": custom}, "POST")
if code != 200:
    raise SystemExit(f"theme.update HTTP {code}: {str(res)[:300]}")
print("theme applied:", path.name, "css:", len(custom.get("customCss") or ""))
