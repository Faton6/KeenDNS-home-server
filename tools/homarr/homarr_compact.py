if __name__ == "__main__":
    raise SystemExit("Legacy installer disabled. Use homarr_sync.py --check instead.")

import sys

import homarr_widgets as hw

OVERVIEW = "\n".join(
    [
        '<Stack gap={4} p={6}>',
        '  <Group justify="space-between" gap="xs" wrap="nowrap">',
        '    <Text fw={700} size="sm">Студия</Text>',
        '    <Group gap={4}>',
        '      <Badge size="xs" variant="light">Проверка {(data.state?.posts ?? []).filter(post => post.state === "review").length}</Badge>',
        '      <Badge size="xs" variant="light">План {(data.state?.posts ?? []).filter(post => post.state === "scheduled").length}</Badge>',
        '      <Badge size="xs" variant="light">IG {(data.state?.posts ?? []).filter(post => post.kind === "media").length}</Badge>',
        '      <Badge size="xs" variant="light" color={data.state?.live ? "green" : "gray"}>{data.state?.live ? "LIVE" : "Репетиция"}</Badge>',
        "    </Group>",
        "  </Group>",
        '  {status.state?.loading ? <Skeleton height={40} /> : status.state?.error ? <Text c="red" size="xs">Студия недоступна</Text> : <Stack gap={2}>',
        '    {(data.state?.posts ?? []).length === 0 ? <Text size="xs" c="dimmed">Публикаций нет</Text> : (data.state?.posts ?? []).slice(0, 6).map(post => <Group key={post.id} gap={4} wrap="nowrap"><Text size="xs" c="dimmed">№{post.id}</Text><Text size="xs" truncate style={{ flex: 1 }}>{post.data?.title ?? "—"}</Text><Badge size="xs" variant="outline">{post.state}</Badge></Group>)}',
        "  </Stack>}",
        "</Stack>",
    ]
)

ACTIONS = "\n".join(
    [
        '<Stack gap={4} p={6}>',
        '  <Text fw={700} size="sm">Студия · Материал</Text>',
        '  <Group gap={4} align="flex-end" wrap="nowrap">',
        '    <Select bind="kind" size="xs" w={120} defaultValue="research" data={[{ value: "research", label: "Исследования" }, { value: "media", label: "Instagram" }]} />',
        '    <Textarea bind="note" size="xs" style={{ flex: 1 }} placeholder="Ссылка или заметка" autosize minRows={1} maxRows={2} />',
        "  </Group>",
        '  <Group gap={4}>',
        '    <ActionButton requestId="generate" size="xs" params={{ kind: inputs.kind ?? "research", note: inputs.note ?? "" }}>Черновик</ActionButton>',
        "    <RefreshButton />",
        "  </Group>",
        '  {(data.state?.jobs ?? []).slice(0, 4).map(job => <Group key={job.id} gap={4} wrap="nowrap"><Text size="xs" style={{ flex: 1 }}>{job.kind === "media" ? "IG" : "Наука"} №{job.id} · {job.status}</Text><ActionButton requestId="retry" size="xs" params={{ id: job.id }}>Повторить</ActionButton></Group>)}',
        "</Stack>",
    ]
)


def report(label, status, result):
    print(label, status, str(result)[:300])


def main():
    hw.login()
    status, listed = hw.call("customWidget.list")
    items = hw.unwrap(listed)
    by_name = {w["name"]: w["id"] for w in items}

    updates = [
        ("Студия · Контур", OVERVIEW),
        ("Студия · Материал и задания", ACTIONS),
    ]
    ids = {}
    for name, template in updates:
        if name not in by_name:
            print("missing definition", name)
            continue
        ids[name] = by_name[name]
        status, result = hw.call("customWidget.update", {"id": by_name[name], "template": template}, method="POST")
        report("update " + name, status, result)
        status, result = hw.call("customWidget.validateTemplate", {"template": template})
        if status == 200:
            payload = result[0]["result"]["data"]["json"]
            print("  valid:", payload.get("valid"), [(d.get("severity"), str(d.get("message"))[:120]) for d in payload.get("diagnostics", [])][:5])
        else:
            report("  validate", status, result)

    status, board = hw.call("board.getBoardByName", {"name": "home"})
    board = hw.unwrap(board)
    layouts = {layout["id"]: layout for layout in board.get("layouts", [])}
    print("layouts:", [(l["id"], l.get("name"), l.get("columnCount"), l.get("breakpoint")) for l in board.get("layouts", [])])
    for item in board.get("items", []):
        print("item", item["id"], item["kind"], {k: item["options"].get(k) for k in ("definitionId", "refreshInterval")}, [(l["layoutId"], l["xOffset"], l["yOffset"], l["width"], l["height"]) for l in item["layouts"]])

    desired = {}
    for item in board.get("items", []):
        definition_id = item.get("options", {}).get("definitionId")
        if item["kind"] == "customApi" and definition_id == ids.get("Студия · Контур"):
            desired[item["id"]] = "overview"
        elif item["kind"] == "customApi" and definition_id == ids.get("Студия · Материал и задания"):
            desired[item["id"]] = "actions"
        elif item["kind"] == "immich-serverStats":
            desired[item["id"]] = "immich"

    # target positions per item key: (x, y, width, height) for wide layouts; stacked full-width for narrow
    targets = {
        "overview": (0, 0, 6, 2),
        "actions": (6, 0, 6, 2),
        "immich": (0, 2, 4, 2),
    }
    order = sorted(desired.items(), key=lambda kv: targets[kv[1]][1] * 100 + targets[kv[1]][0])

    for item_id, key in order:
        item = next(i for i in board["items"] if i["id"] == item_id)
        for layout_row in item["layouts"]:
            layout_id = layout_row["layoutId"]
            columns = layouts[layout_id].get("columnCount", 12)
            if columns >= 6:
                x, y, w, h = targets[key]
                if key == "immich":
                    x, y, w, h = 0, 2, 4, 2
            else:
                index = list(targets).index(key)
                x, y, w, h = 0, sum(targets[k][3] for k in list(targets)[:index]), columns, targets[key][3]
            status, result = hw.call(
                "board.updateItemLayout",
                {"boardId": board["id"], "itemId": item_id, "layoutId": layout_id, "xOffset": x, "yOffset": y, "width": w, "height": h},
                method="POST",
            )
            report(f"layout {key} cols={columns}", status, result)
    return 0


if __name__ == "__main__":
    sys.exit(main())
