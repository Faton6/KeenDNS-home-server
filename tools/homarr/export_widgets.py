"""Generate standalone Homarr imports. No network, server data or credentials."""

import json
from pathlib import Path
from studio_widgets import WIDGETS


def export(destination):
    destination.mkdir(parents=True, exist_ok=True)
    for key, (name, template, requests) in zip(("studio", "ideas", "viblearn"), WIDGETS[:3], strict=True):
        assert all(r["permission"] == "full" for r in requests.values())
        assert all(r.get("cacheSeconds") == 0 for r in requests.values() if r.get("kind") != "action")
        widget = {
            "$schema": "homarr-custom-widget-v2",
            "name": name,
            "description": name,
            "sources": {"default": {"name": "home-api", "baseUrl": "http://api:8080", "auth": "bearer"}},
            "requests": requests,
            "options": {},
            "template": template.strip(),
        }
        (destination / f"{key}.json").write_text(
            json.dumps(widget, indent=2, ensure_ascii=False) + "\n", encoding="utf-8"
        )


if __name__ == "__main__":
    export(Path(__file__).resolve().parents[2] / "deploy/homeapp/widgets")
