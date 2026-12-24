"""Apply managed widgets only to the owner's known home board on v2.17.1."""

import sys
import os
import pathlib
import json
import datetime

from studio_widgets import WIDGETS
from homarr_widgets import BASE, login, opener, call

if not __debug__ or sys.argv[1:] not in (["--check"], ["--apply"]):
    raise SystemExit("use --check or --apply, without python -O")


def rpc(name, payload=None, write=False):
    code, result = call(name, payload, "POST" if write else "GET")
    if code != 200:
        raise SystemExit(f"{name} HTTP {code}")
    return result[0]["result"]["data"]["json"]


login()


def home():
    return rpc("board.getBoardByName", {"name": "home"})


b = home()


def integrations():
    data = rpc("integration.all")
    return data if isinstance(data, list) else data["items"]


def private():
    session = json.load(opener.open(BASE + "/api/auth/session"))["user"]["id"]
    assert session == b["creatorId"] and not b["isPublic"]
    members = {g["id"]: {m["id"] for m in g["members"]} for g in rpc("group.getAll")}
    for a in [rpc("board.getBoardPermissions", {"id": b["id"]})] + [
        rpc("integration.getIntegrationPermissions", {"id": i["id"]})
        for i in integrations()
        if i["kind"] in ("immich", "ical")
    ]:
        assert not a["users"] and not a["groups"]
        assert all(members[p["group"]["id"]] <= {session} for p in a["inherited"])
    ids = {i["options"]["definitionId"] for i in b["items"] if i["kind"] == "customApi"}
    ids.update(d["id"] for d in rpc("customWidget.list") if d["name"] in {w[0] for w in WIDGETS})
    for other in rpc("board.getAllBoards"):
        if other["id"] != b["id"]:
            ob = rpc("board.getBoardByName", {"name": other["name"]})
            assert not any(i["options"].get("definitionId") in ids for i in ob["items"])
    print("owner-only ACL verified")


private()


def snapshot():
    defs = []
    for i in b["items"]:
        if i["kind"] == "customApi":
            d = rpc("customWidget.get", {"id": i["options"]["definitionId"]})
            assert d["sources"]["default"]["baseUrl"] == "http://api:8080"
            defs.append(
                {
                    k: d[k]
                    for k in (
                        "id",
                        "$schema",
                        "name",
                        "description",
                        "sources",
                        "requests",
                        "options",
                        "template",
                    )
                }
            )
    return dict(
        definitions=defs,
        layouts=b["layouts"],
        items=[{k: i.get(k) for k in ("id", "kind", "layouts", "options", "integrationIds")} for i in b["items"]],
    )


def manifests():
    for name, t, r in WIDGETS:
        yield {
            "$schema": "homarr-custom-widget-v2",
            "name": name,
            "description": name,
            "sources": {"default": {"name": "home-api", "baseUrl": "http://api:8080", "auth": "bearer"}},
            "requests": r,
            "options": {},
            "template": t.strip(),
        }


def validate():
    for widget in manifests():
        status, result = call("customWidget.previewCreate", {"definition": widget}, "POST")
        if status != 200:
            print(widget["name"], status)
            raise SystemExit(1)
        print("valid", widget["name"])


validate()

assert len(b["layouts"]) == 2 and {l["columnCount"] for l in b["layouts"]} == {3, 12}
assert len([i for i in b["items"] if i["kind"] == "immich-serverStats"]) == 1
for d in snapshot()["definitions"]:
    assert d["name"] in {w[0] for w in WIDGETS}
for i in b["items"]:
    if i["kind"] == "calendar":
        assert i["integrationIds"] == [
            x["id"] for x in integrations() if x["kind"] == "ical" and x["name"] == "Студия · План"
        ]
assert all(i["kind"] in ("immich-serverStats", "customApi", "calendar", "iframe", "immich-albumCarousel", "mediaServer") for i in b["items"])
os.umask(0o077)
if sys.argv[1] == "--check":
    print("ACL and preview checked. No board mutation.")
    raise SystemExit(0)


os.umask(0o077)
p = pathlib.Path("/etc/homeapp/home-before-p1.json")
if not p.exists():
    p.write_text(json.dumps(snapshot(), ensure_ascii=False, indent=2))


env = dict(
    x.split("=", 1) for x in pathlib.Path("/etc/homeapp/api.env").read_text().splitlines() if "=" in x
)
name = "Студия · План"
found = [i for i in integrations() if i["name"] == name]
assert len(found) <= 1
if not found:
    response = rpc(
        "integration.create",
        dict(
            name=name,
            kind="ical",
            url="http://api:8080",
            secrets=[
                dict(kind="url", value="http://api:8080/calendar/" + env["HOMEAPP_CALENDAR_TOKEN"] + ".ics")
            ],
            attemptSearchEngineCreation=False,
        ),
        True,
    )
    if response.get("error"):
        raise SystemExit("iCal failed: " + str(list(response.keys())))
    found = [i for i in integrations() if i["name"] == name]
assert found[0]["kind"] == "ical"
cal = found[0]["id"]
private()
now = datetime.date.today() + datetime.timedelta(days=7)
spec = dict(releaseType=["inCinemas", "digitalRelease"], showUnmonitored=False)
events = rpc(
    "widget.calendar.findAllEvents", dict(integrationIds=[cal], year=now.year, month=now.month, **spec)
)
print("calendar events", len(events[0]["events"]))
assert not events[0].get("error")

def unique(values):
    assert len(values) <= 1
    return values[0] if values else None


def placed(kind, definition=None):
    return unique(
        [
            i
            for i in home()["items"]
            if i["kind"] == kind and (not definition or i["options"].get("definitionId") == definition)
        ]
    )


def add(kind, options, ids, width):
    return rpc(
        "board.addItem",
        dict(
            boardId=b["id"],
            kind=kind,
            options=options,
            integrationIds=ids,
            size=dict(width=width, height=2),
        ),
        True,
    )["itemId"]


def place_bottom(item_id):
    """Place a newly created item under the existing board without touching other items."""
    board = home()
    for layout in board["layouts"]:
        cols = layout["columnCount"]
        rows = [
            next(a for a in i["layouts"] if a["layoutId"] == layout["id"])
            for i in board["items"]
            if i["id"] != item_id
        ]
        bottom = max([r["yOffset"] + r["height"] for r in rows] or [0])
        rpc(
            "board.updateItemLayout",
            dict(
                boardId=board["id"],
                itemId=item_id,
                layoutId=layout["id"],
                xOffset=0,
                yOffset=bottom,
                width=6 if cols == 12 else 3,
                height=4,
            ),
            True,
        )


def normalized(reqs):
    return {
        k: dict(
            {
                "kind": "query",
                "source": "default",
                "method": "GET",
                "auth": "inherit",
                "trigger": "manual" if r.get("kind") == "action" else "load",
            },
            **r,
        )
        for k, r in reqs.items()
    }


ids = []
for widget in manifests():
    existing = unique([w for w in rpc("customWidget.list") if w["name"] == widget["name"]])
    secret = [dict(sourceId="default", kind="apiKey", value=env["HOMEAPP_WIDGET_TOKEN"])]
    if not existing:
        did = rpc("customWidget.import", dict(widget=widget, secrets=secret), True)["id"]
    else:
        did = existing["id"]
        old = rpc("customWidget.get", {"id": did})
        assert old["sources"]["default"].get("baseUrl") == "http://api:8080"
        if (
            old["template"].strip() != widget["template"]
            or old["sources"] != widget["sources"]
            or normalized(old["requests"]) != normalized(widget["requests"])
            or not old["secrets"]
        ):
            rpc(
                "customWidget.update",
                dict(
                    id=did,
                    template=widget["template"],
                    requests=widget["requests"],
                    sources=widget["sources"],
                    secrets=secret,
                ),
                True,
            )
            print("updated", widget["name"])
    item = placed("customApi", did)
    if item:
        ids.append(item["id"])
    else:
        fresh = add(
            "customApi",
            dict(definitionId=did, configuration={}, configurationVersion=1, refreshInterval=60),
            [],
            5,
        )
        ids.append(fresh)
        place_bottom(fresh)
    result = rpc("widget.customApi.getData", dict(itemId=ids[-1]))
    print(widget["name"], {k: r["status"] for k, r in result["status"].items()})
    assert all(r["ok"] for r in result["status"].values())
calendar = placed("calendar")
if calendar:
    assert calendar["integrationIds"] == [cal]
ids.append(
    calendar["id"]
    if calendar
    else add(
        "calendar",
        dict(viewMode="agenda", hideHeader=False, filterPastMonths=2, filterFutureMonths=2, **spec),
        [cal],
        4,
    )
)
ids.append(placed("immich-serverStats")["id"])
chat = placed("iframe")
assert chat and chat["options"].get("embedUrl") == "http://192.168.1.100:7576"
ids.append(chat["id"])
b = home()
item_ids = {i["id"] for i in b["items"]}
assert set(ids) <= item_ids and len(ids) == 10, "managed widgets changed"
extras = [i for i in b["items"] if i["id"] not in set(ids)]
assert all(i["kind"] in ("immich-serverStats", "customApi", "calendar", "iframe", "immich-albumCarousel", "mediaServer") for i in b["items"])
print("managed items:", len(ids), "owner extras:", [i["kind"] for i in extras])
print("layout is owner-managed; positions are not rewritten by sync")
private()
pathlib.Path("/etc/homeapp/home-p1.json").write_text(json.dumps(snapshot(), ensure_ascii=False, indent=2))
