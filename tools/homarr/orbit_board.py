import json
import sys

sys.path.insert(0, "/tmp/homarr_tools")
import homarr_widgets as hw  # noqa: E402

hw.login()
NAME = "orbit"
URL = "http://192.168.1.100:7577"
status, boards = hw.call("board.getAllBoards")
items = hw.unwrap(boards)
items = items if isinstance(items, list) else items.get("items", [])
board = next((b for b in items if b.get("name") == NAME), None)
if board:
    board_id = board["id"]
    print("board exists:", board_id)
else:
    status, result = hw.call("board.createBoard", {"name": NAME, "columnCount": 12, "isPublic": False}, method="POST")
    print("createBoard:", status, str(result)[:200])
    if status != 200:
        raise SystemExit(1)
    status, boards = hw.call("board.getAllBoards")
    items = hw.unwrap(boards)
    items = items if isinstance(items, list) else items.get("items", [])
    board = next((b for b in items if b.get("name") == NAME), None)
    board_id = board["id"]

full = hw.unwrap(hw.call("board.getBoardByName", {"name": NAME})[1])
existing = next((i for i in full["items"] if i["kind"] == "iframe" and i["options"].get("embedUrl") == URL), None)
if existing:
    print("iframe exists:", existing["id"])
else:
    status, result = hw.call(
        "board.addItem",
        {
            "boardId": board_id,
            "kind": "iframe",
            "options": {"embedUrl": URL, "allowFullScreen": True, "allowScrolling": True, "allowPayment": False,
                        "allowAutoPlay": False, "allowMicrophone": False, "allowCamera": False,
                        "allowGeolocation": False, "allowModals": False},
            "integrationIds": [],
            "size": {"width": 12, "height": 8},
        },
        method="POST",
    )
    print("addItem:", status, str(result)[:160])
    item_id = hw.unwrap(result)["itemId"]
    full = hw.unwrap(hw.call("board.getBoardByName", {"name": NAME})[1])
    for layout in full["layouts"]:
        cols = layout["columnCount"]
        s, r = hw.call(
            "board.updateItemLayout",
            {"boardId": board_id, "itemId": item_id, "layoutId": layout["id"], "xOffset": 0, "yOffset": 0,
             "width": cols if cols >= 6 else cols, "height": 8},
            method="POST",
        )
        print("layout", layout["name"], cols, s)

state = hw.unwrap(hw.call("board.getBoardByName", {"name": NAME})[1])
print("board state: public=", state.get("isPublic"), "items=", len(state["items"]))
