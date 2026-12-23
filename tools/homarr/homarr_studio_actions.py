if __name__ == "__main__":
    raise SystemExit("Legacy installer disabled. Use homarr_sync.py --check instead.")

import sys

import homarr_widgets as hw

TEMPLATE = "\n".join(
    [
        '<Stack gap="md" p="md">',
        '  <Text fw={700}>Студия · Новый материал</Text>',
        '  <Select bind="kind" label="Рубрика" defaultValue="research" data={[{ value: "research", label: "Исследования" }, { value: "media", label: "Instagram" }]} />',
        '  <Textarea bind="note" label="Материал" placeholder="Ссылка на статью или заметка" autosize minRows={2} />',
        "  <Group>",
        '    <ActionButton requestId="generate" params={{ kind: inputs.kind ?? "research", note: inputs.note ?? "" }}>Подготовить черновик</ActionButton>',
        "    <RefreshButton />",
        "  </Group>",
        "  <Divider />",
        '  <Text fw={600}>Последние задания</Text>',
        '  {(data.state?.jobs ?? []).map(job => (',
        '    <Group key={job.id} justify="space-between" wrap="wrap">',
        '      <Text size="sm">{job.kind === "media" ? "Instagram" : "Исследования"} · №{job.id} · {job.status}</Text>',
        '      <ActionButton requestId="retry" params={{ id: job.id }}>Повторить</ActionButton>',
        "    </Group>",
        "  ))}",
        "</Stack>",
    ]
)

WIDGET = {
    "$schema": "homarr-custom-widget-v2",
    "name": "Студия · Материал и задания",
    "description": "Запуск подготовки черновика и повтор заданий Контура",
    "sources": {"default": {"name": "home-api", "baseUrl": "http://api:8080", "auth": "none"}},
    "requests": {
        "state": {"path": "/studio/state", "cacheSeconds": 15},
        "generate": {
            "kind": "action",
            "method": "POST",
            "path": "/studio/action",
            "body": {"action": "generate", "kind": {"$param": "kind"}, "note": {"$param": "note"}},
            "confirmation": "Подготовить черновик?",
            "invalidates": ["state"],
        },
        "retry": {
            "kind": "action",
            "method": "POST",
            "path": "/studio/action",
            "body": {"action": "retry", "id": {"$param": "id"}},
            "confirmation": "Повторить задание?",
            "invalidates": ["state"],
        },
    },
    "options": {},
    "template": TEMPLATE,
}


def main():
    hw.login()
    status, listed = hw.call("customWidget.list")
    items = hw.unwrap(listed) if status == 200 else []
    existing = next((w for w in items if w.get("name") == WIDGET["name"]), None) if isinstance(items, list) else None

    if existing:
        definition_id = existing["id"]
        print("widget exists:", definition_id)
    else:
        status, result = hw.call("customWidget.import", {"widget": WIDGET, "secrets": []}, method="POST")
        if status != 200:
            print("import failed", status, str(result)[:1200])
            return 1
        definition_id = hw.unwrap(result)["id"]
        print("imported:", definition_id)

    status, boards = hw.call("board.getAllBoards")
    board = next((b for b in hw.unwrap(boards) if b.get("name") == "home"), None)
    if not board:
        print("board home not found")
        return 1

    status, result = hw.call(
        "board.addItem",
        {
            "boardId": board["id"],
            "kind": "customApi",
            "options": {
                "definitionId": definition_id,
                "configuration": {},
                "configurationVersion": 1,
                "refreshInterval": 15,
            },
            "integrationIds": [],
            "size": {"width": 12, "height": 8},
        },
        method="POST",
    )
    print("addItem:", status, str(result)[:400])
    if status == 200:
        item_id = hw.unwrap(result)["itemId"]
        status, data = hw.call("widget.customApi.getData", {"itemId": item_id})
        if status == 200:
            payload = data[0]["result"]["data"]["json"]
            print("item:", item_id)
            print("status.state:", payload["status"].get("state"))
            print("capabilities:", [(c["id"], c["kind"], c["method"]) for c in payload.get("requestCapabilities", [])])
        else:
            print("getData failed", status, str(data)[:300])
    return 0


if __name__ == "__main__":
    sys.exit(main())
