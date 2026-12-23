if __name__ == "__main__":
    raise SystemExit("Legacy installer disabled. Use homarr_sync.py --check instead.")

import sys

import homarr_widgets as hw

hw.login()

status, listed = hw.call("customWidget.list")
items = hw.unwrap(listed) if status == 200 else []
definition = next((w for w in items if w.get("name") == hw.WIDGET["name"]), None)
if not definition:
    print("widget definition not found")
    sys.exit(1)
print("definition:", definition["id"])

status, boards = hw.call("board.getAllBoards")
board_list = hw.unwrap(boards)
board = next((b for b in board_list if b.get("name") in ("home", "dashboard")), None)
if not board or board.get("name") != "home":
    status, result = hw.call("board.createBoard", {"name": "home", "columnCount": 12, "isPublic": False}, method="POST")
    print("createBoard:", status, str(result)[:300])
    status, boards = hw.call("board.getAllBoards")
    board = next((b for b in hw.unwrap(boards) if b.get("name") == "home"), None)
print("board:", board.get("id") if board else None)

status, detail = hw.call("board.getBoardById", {"id": board["id"]}) if board else (400, None)
if status == 200:
    board_data = hw.unwrap(detail)
    existing = [i for i in (board_data.get("items") or []) if i.get("kind") == "customApi"]
    print("existing customApi items:", len(existing))
    if existing:
        print("already placed:", existing[0].get("id"))
        sys.exit(0)

status, result = hw.call(
    "board.addItem",
    {
        "boardId": board["id"],
        "kind": "customApi",
        "options": {
            "definitionId": definition["id"],
            "configuration": {},
            "configurationVersion": 1,
            "refreshInterval": 30,
        },
        "integrationIds": [],
        "size": {"width": 12, "height": 8},
    },
    method="POST",
)
print("addItem:", status, str(result)[:500])
