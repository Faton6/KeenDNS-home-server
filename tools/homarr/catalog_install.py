"""Validate or deploy the private apps board without changing home or Orbit."""

import json
import pathlib
import sys

import homarr_widgets as hw
from catalog_widget import MANIFEST


def rpc(name, payload=None, write=False):
    code, value = hw.call(name, payload, "POST" if write else "GET")
    if code != 200:
        raise SystemExit(f"{name} HTTP {code}")
    return hw.unwrap(value)


def private(board, owner):
    permissions = rpc("board.getBoardPermissions", {"id": board["id"]})
    members = {g["id"]: {m["id"] for m in g["members"]} for g in rpc("group.getAll")}
    if (board["isPublic"] or owner != board["creatorId"] or permissions["users"] or permissions["groups"]
            or any(members[p["group"]["id"]] - {owner} for p in permissions["inherited"])):
        raise SystemExit("Board must be private to the owner")


def get_board():
    return rpc("board.getBoardByName", {"name": "apps"})


def main():
    if sys.argv[1:] not in (["--check"], ["--apply"]):
        raise SystemExit("Expected --check or --apply")
    hw.login()
    owner = json.load(hw.opener.open(hw.BASE + "/api/auth/session"))["user"]["id"]
    private(rpc("board.getBoardByName", {"name": "home"}), owner)
    rpc("customWidget.previewCreate", {"definition": MANIFEST}, True)
    definitions = [d for d in rpc("customWidget.list") if d["name"] == MANIFEST["name"]]
    if len(definitions) > 1:
        raise SystemExit("Duplicate catalog definitions")
    did = definitions[0]["id"] if definitions else None
    board = None
    for b in rpc("board.getAllBoards"):
        current = rpc("board.getBoardByName", {"name": b["name"]})
        if b["name"] == "apps":
            private(current, owner)
            if any(not did or i["options"].get("definitionId") != did for i in current["items"]):
                raise SystemExit("The apps board is already used")
            board = current
        elif did and any(i["options"].get("definitionId") == did for i in current["items"]):
            raise SystemExit("Definition is used elsewhere")
    if sys.argv[1] == "--check":
        print("Owner permissions and template checked")
        return
    if board is None:
        rpc("board.createBoard", {"name": "apps", "columnCount": 12, "isPublic": False}, True)
        board = get_board()
        private(board, owner)
    lines = pathlib.Path("/etc/homeapp/api.env").read_text().splitlines()
    env = dict(s.split("=", 1) for s in lines if "=" in s)
    secret = [dict(sourceId="default", kind="apiKey", value=env["HOMEAPP_WIDGET_TOKEN"])]
    if did:
        rpc("customWidget.update", dict(id=did, template=MANIFEST["template"], requests=MANIFEST["requests"],
                                        sources=MANIFEST["sources"], secrets=secret), True)
    else:
        did = rpc("customWidget.import", dict(widget=MANIFEST, secrets=secret), True)["id"]
    if not board["items"]:
        options = dict(definitionId=did, configuration={}, configurationVersion=1, refreshInterval=60)
        item_id = rpc("board.addItem", dict(boardId=board["id"], kind="customApi", options=options,
                                            integrationIds=[], size=dict(width=12, height=10)), True)["itemId"]
        for layout in get_board()["layouts"]:
            cols = layout["columnCount"]
            rpc("board.updateItemLayout", dict(boardId=board["id"], itemId=item_id, layoutId=layout["id"],
                                               xOffset=0, yOffset=0, width=cols, height=12 if cols < 6 else 10), True)
    board = get_board()
    private(board, owner)
    item, = board["items"]
    data = rpc("widget.customApi.getData", {"itemId": item["id"]})
    if not data["status"]["state"].get("ok"):
        raise SystemExit("Catalog unavailable")
    print("Private /boards/apps ready", [c["id"] for c in data.get("requestCapabilities", [])])


if __name__ == "__main__":
    main()
