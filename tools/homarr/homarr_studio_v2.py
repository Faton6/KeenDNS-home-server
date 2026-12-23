if __name__ == "__main__":
    raise SystemExit("Legacy installer disabled. Use homarr_sync.py --check instead.")

import sys

import homarr_widgets as hw

OVERVIEW_TEMPLATE = "\n".join(
    [
        '<Stack gap={4} p={6}>',
        '  <Group justify="space-between" gap={4} wrap="nowrap">',
        '    <Text fw={700} size="sm">Студия</Text>',
        '    <Group gap={4}>',
        '      <Badge size="xs" variant="light">Проверка {(data.state?.posts ?? []).filter(post => post.state === "review").length}</Badge>',
        '      <Badge size="xs" variant="light">План {(data.state?.posts ?? []).filter(post => post.state === "scheduled").length}</Badge>',
        '      <Badge size="xs" variant="light">IG {(data.state?.posts ?? []).filter(post => post.kind === "media").length}</Badge>',
        '      <Badge size="xs" variant="light" color={data.state?.live ? "green" : "gray"}>{data.state?.live ? "LIVE" : "Репетиция"}</Badge>',
        "    </Group>",
        "  </Group>",
        '  {status.state?.loading ? <Skeleton height={40} /> : status.state?.error ? <Text c="red" size="xs">Студия недоступна</Text> : <Stack gap={2}>',
        '    {(data.state?.posts ?? []).length === 0 ? <Text size="xs" c="dimmed">Публикаций нет</Text> : (data.state?.posts ?? []).slice(0, 5).map(post => (',
        '      <Group key={post.id} gap={4} wrap="nowrap">',
        '        <Text size="xs" c="dimmed">№{post.id}</Text>',
        '        <Text size="xs" truncate style={{ flex: 1 }}>{post.data?.title ?? "—"}</Text>',
        '        <Badge size="xs" variant="outline">{post.state}</Badge>',
        '        {post.state === "review" ? <ActionButton requestId="approve" size="xs" variant="light" params={{ id: post.id, rev: post.rev }}>Провести</ActionButton> : null}',
        '        {post.state === "review" ? <ActionButton requestId="reject" size="xs" variant="subtle" params={{ id: post.id, rev: post.rev }}>Отклонить</ActionButton> : null}',
        '        {post.state === "scheduled" ? <ActionButton requestId="cancel" size="xs" variant="subtle" params={{ id: post.id, rev: post.rev }}>Отменить</ActionButton> : null}',
        "      </Group>",
        "    ))}",
        "  </Stack>}",
        "</Stack>",
    ]
)

OVERVIEW_REQUESTS = {
    "state": {"path": "/studio/state", "cacheSeconds": 15},
    "approve": {
        "kind": "action",
        "method": "POST",
        "path": "/studio/posts/{param:id}/action",
        "body": {"action": "approve", "rev": {"$param": "rev"}},
        "confirmation": "Провести репетицию публикации?",
        "invalidates": ["state"],
    },
    "reject": {
        "kind": "action",
        "method": "POST",
        "path": "/studio/posts/{param:id}/action",
        "body": {"action": "reject", "rev": {"$param": "rev"}},
        "confirmation": "Отклонить публикацию?",
        "invalidates": ["state"],
    },
    "cancel": {
        "kind": "action",
        "method": "POST",
        "path": "/studio/posts/{param:id}/action",
        "body": {"action": "cancel", "rev": {"$param": "rev"}},
        "confirmation": "Отменить отправку?",
        "invalidates": ["state"],
    },
}

ACTIONS_TEMPLATE = "\n".join(
    [
        '<Stack gap={4} p={6}>',
        '  <Group justify="space-between" gap={4} wrap="nowrap">',
        '    <Text fw={700} size="sm">Студия · Материал</Text>',
        "    <RefreshButton />",
        "  </Group>",
        '  <Group gap={4} align="flex-end" wrap="nowrap">',
        '    <Select bind="kind" size="xs" w={110} defaultValue="research" data={[{ value: "research", label: "Исследования" }, { value: "media", label: "Instagram" }]} />',
        '    <Textarea bind="note" size="xs" style={{ flex: 1 }} placeholder="Ссылка или заметка" autosize minRows={1} maxRows={2} />',
        '    <ActionButton requestId="generate" size="xs" params={{ kind: inputs.kind ?? "research", note: inputs.note ?? "" }}>Черновик</ActionButton>',
        "  </Group>",
        '  {(data.state?.jobs ?? []).slice(0, 3).map(job => <Group key={job.id} gap={4} wrap="nowrap"><Text size="xs" style={{ flex: 1 }}>{job.kind === "media" ? "IG" : "Наука"} №{job.id} · {job.status}</Text><ActionButton requestId="retry" size="xs" variant="subtle" params={{ id: job.id }}>Повторить</ActionButton></Group>)}',
        "</Stack>",
    ]
)

ACTIONS_REQUESTS = {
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
}


def update_widget(name, template, requests, items):
    definition = next((w for w in items if w.get("name") == name), None)
    if not definition:
        raise SystemExit("missing definition " + name)
    status, result = hw.call(
        "customWidget.update", {"id": definition["id"], "template": template, "requests": requests}, method="POST"
    )
    print("update", name, status, str(result)[:160])
    status, result = hw.call("customWidget.validateTemplate", {"template": template})
    if status == 200:
        payload = result[0]["result"]["data"]["json"]
        print("  valid:", payload.get("valid"), [(d.get("severity"), str(d.get("message"))[:100]) for d in payload.get("diagnostics", [])][:4])
    return definition["id"]


def main():
    hw.login()
    status, listed = hw.call("customWidget.list")
    items = hw.unwrap(listed)
    overview_id = update_widget("Студия · Контур", OVERVIEW_TEMPLATE, OVERVIEW_REQUESTS, items)
    actions_id = update_widget("Студия · Материал и задания", ACTIONS_TEMPLATE, ACTIONS_REQUESTS, items)

    status, board = hw.call("board.getBoardByName", {"name": "home"})
    board = hw.unwrap(board)
    layouts = {layout["id"]: layout for layout in board.get("layouts", [])}
    targets = {"overview": (0, 0, 6, 1), "actions": (6, 0, 6, 1), "immich": (0, 1, 4, 2)}
    mobile = {"overview": (0, 0, 3, 1), "actions": (0, 1, 3, 1), "immich": (0, 2, 3, 2)}
    order = ["overview", "actions", "immich"]

    for item in board.get("items", []):
        definition_id = item.get("options", {}).get("definitionId")
        if item["kind"] == "customApi" and definition_id == overview_id:
            key = "overview"
        elif item["kind"] == "customApi" and definition_id == actions_id:
            key = "actions"
        elif item["kind"] == "immich-serverStats":
            key = "immich"
        else:
            continue
        for layout_row in item["layouts"]:
            layout = layouts[layout_row["layoutId"]]
            if int(layout.get("breakpoint") or 0) == 0:
                x, y, w, h = mobile[key]
            else:
                x, y, w, h = targets[key]
            status, result = hw.call(
                "board.updateItemLayout",
                {"boardId": board["id"], "itemId": item["id"], "layoutId": layout["id"], "xOffset": x, "yOffset": y, "width": w, "height": h},
                method="POST",
            )
            print("layout", key, layout.get("name"), status, str(result)[:120])
    return 0


if __name__ == "__main__":
    sys.exit(main())
