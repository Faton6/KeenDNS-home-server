if __name__ == "__main__":
    raise SystemExit("Legacy installer disabled. Use homarr_sync.py --check instead.")

import json
import pathlib
import sys

import homarr_widgets as hw


def hub_env():
    return dict(
        line.split("=", 1)
        for line in pathlib.Path("/media/debian/service_disk/home_service/hub/hub.env").read_text().splitlines()
        if "=" in line
    )


def main():
    hw.login()
    env = hub_env()

    status, listed = hw.call("integration.all")
    existing = []
    if status == 200:
        payload = hw.unwrap(listed)
        existing = payload if isinstance(payload, list) else (payload.get("items") or [])
    immich = next((i for i in existing if i.get("kind") == "immich"), None)

    if immich:
        integration_id = immich["id"]
        print("integration exists:", integration_id)
    else:
        body = {
            "name": "Immich",
            "url": "http://192.168.1.100:5083",
            "kind": "immich",
            "secrets": [{"kind": "apiKey", "value": env["IMMICH_KEY"]}],
            "attemptSearchEngineCreation": False,
        }
        status, result = hw.call("integration.create", body, method="POST")
        if status != 200:
            print("create failed:", status, str(result)[:1200])
            return 1
        payload = hw.unwrap(result)
        integration_id = payload.get("id") or (payload.get("integration") or {}).get("id")
        print("created:", integration_id)

    status, stats = hw.call("widget.immich.getServerStats", {"integrationId": integration_id})
    print("stats:", status, str(stats)[:300])

    status, boards = hw.call("board.getAllBoards")
    board = next((b for b in hw.unwrap(boards) if b.get("name") == "home"), None)
    status, result = hw.call(
        "board.addItem",
        {
            "boardId": board["id"],
            "kind": "immich-serverStats",
            "options": {"showUsers": True, "showPhotos": True, "showVideos": True, "showStorage": True},
            "integrationIds": [integration_id],
            "size": {"width": 12, "height": 4},
        },
        method="POST",
    )
    print("addItem:", status, str(result)[:400])
    return 0


if __name__ == "__main__":
    sys.exit(main())
