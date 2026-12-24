import pathlib
import sys

sys.path.insert(0, "/tmp/homarr_tools")
import homarr_widgets as hw  # noqa: E402
from orbit_admin_widget import REQUESTS, TEMPLATE  # noqa: E402

hw.login()
env = dict(l.split("=", 1) for l in pathlib.Path("/etc/homeapp/api.env").read_text().splitlines() if "=" in l)
manifest = {
    "$schema": "homarr-custom-widget-v2",
    "name": "Orbit · Управление",
    "description": "Полное управление Orbit внутри Homarr",
    "sources": {"default": {"name": "home-api", "baseUrl": "http://api:8080", "auth": "bearer"}},
    "requests": REQUESTS,
    "options": {},
    "template": TEMPLATE.strip(),
}
status, result = hw.call("customWidget.previewCreate", {"definition": manifest}, "POST")
print("preview:", status, str(result)[:140])
if status != 200:
    raise SystemExit(1)

items = hw.unwrap(hw.call("customWidget.list")[1])
existing = next((w for w in items if w["name"] == manifest["name"]), None)
secret = [dict(sourceId="default", kind="apiKey", value=env["HOMEAPP_WIDGET_TOKEN"])]
if existing:
    did = existing["id"]
    s, r = hw.call(
        "customWidget.update",
        dict(id=did, template=manifest["template"], requests=REQUESTS, sources=manifest["sources"], secrets=secret),
        "POST",
    )
    print("updated:", did, s)
else:
    s, r = hw.call("customWidget.import", dict(widget=manifest, secrets=secret), "POST")
    print("import:", s, str(r)[:140])
    if s != 200:
        raise SystemExit(1)
    did = hw.unwrap(r)["id"]
    print("definition:", did)

board = hw.unwrap(hw.call("board.getBoardByName", {"name": "orbit"})[1])
for item in board["items"]:
    if item["kind"] == "iframe":
        s, r = hw.call("board.deleteItem", {"boardId": board["id"], "itemId": item["id"]}, "POST")
        print("delete iframe:", s, str(r)[:80])

board = hw.unwrap(hw.call("board.getBoardByName", {"name": "orbit"})[1])
item = next((i for i in board["items"] if i["kind"] == "customApi" and i["options"].get("definitionId") == did), None)
if item:
    item_id = item["id"]
    print("item exists:", item_id)
else:
    s, r = hw.call(
        "board.addItem",
        {
            "boardId": board["id"],
            "kind": "customApi",
            "options": {"definitionId": did, "configuration": {}, "configurationVersion": 1, "refreshInterval": 60},
            "integrationIds": [],
            "size": {"width": 12, "height": 8},
        },
        "POST",
    )
    print("addItem:", s, str(r)[:140])
    item_id = hw.unwrap(r)["itemId"]
    board = hw.unwrap(hw.call("board.getBoardByName", {"name": "orbit"})[1])
    for layout in board["layouts"]:
        cols = layout["columnCount"]
        s, r = hw.call(
            "board.updateItemLayout",
            {"boardId": board["id"], "itemId": item_id, "layoutId": layout["id"], "xOffset": 0, "yOffset": 0,
             "width": cols, "height": 8},
            "POST",
        )
        print("layout", layout["name"], s)

s, r = hw.call("widget.customApi.getData", {"itemId": item_id})
data = r[0]["result"]["data"]["json"]
print("getData ok:", data["status"]["state"].get("ok"), "caps:", [c["id"] for c in data.get("requestCapabilities", [])])
final = hw.unwrap(hw.call("board.getBoardByName", {"name": "orbit"})[1])
print("orbit board items:", [i["kind"] for i in final["items"]], "public:", final.get("isPublic"))
