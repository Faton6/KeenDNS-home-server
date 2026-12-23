if __name__ == "__main__":
    raise SystemExit("Legacy installer disabled. Use homarr_sync.py --check instead.")

import http.cookiejar
import json
import pathlib
import sys
import urllib.error
import urllib.parse
import urllib.request

BASE = "http://192.168.1.100:7575"
cred = pathlib.Path("/etc/homeapp/owner-credentials").read_text().split("\n")
USER, PASSWORD = cred[0], cred[1]

class SameOrigin(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        if not newurl.startswith(BASE + "/"):
            raise ValueError("unexpected Homarr redirect")
        return super().redirect_request(req, fp, code, msg, headers, newurl)


cj = http.cookiejar.CookieJar()
opener = urllib.request.build_opener(SameOrigin(), urllib.request.ProxyHandler({}), urllib.request.HTTPCookieProcessor(cj))


def login():
    csrf = json.loads(opener.open(BASE + "/api/auth/csrf").read().decode())["csrfToken"]
    data = urllib.parse.urlencode(
        {"csrfToken": csrf, "name": USER, "password": PASSWORD, "redirect": "false", "callbackUrl": BASE}
    ).encode()
    opener.open(
        urllib.request.Request(
            BASE + "/api/auth/callback/credentials",
            data=data,
            headers={"Content-Type": "application/x-www-form-urlencoded"},
        )
    )


def call(path, payload=None, method="GET"):
    if method == "GET":
        q = ""
        if payload is not None:
            q = "&input=" + urllib.parse.quote(json.dumps({"0": {"json": payload}}))
        req = urllib.request.Request(f"{BASE}/api/trpc/{path}?batch=1{q}")
    else:
        body = json.dumps({"0": {"json": payload}}).encode()
        req = urllib.request.Request(
            f"{BASE}/api/trpc/{path}?batch=1", data=body, headers={"Content-Type": "application/json"}
        )
    try:
        r = opener.open(req)
        return r.status, json.loads(r.read().decode())
    except urllib.error.HTTPError as e:
        return e.code, e.read().decode()


TEMPLATE = "\n".join(
    [
        '<Stack gap="md" p="md">',
        '  <Group justify="space-between" wrap="wrap">',
        '    <Text fw={700}>Студия</Text>',
        '    <Badge color={data.state?.live ? "green" : "gray"}>{data.state?.live ? "Публикация включена" : "Режим репетиции"}</Badge>',
        "  </Group>",
        '  {status.state?.loading ? <Skeleton height={160} radius="md" /> : status.state?.error ? <Alert color="red" title="Студия недоступна">Нет связи с сервисом Студии. Остальные разделы продолжают работать.</Alert> : (',
        '    <Stack gap="md">',
        '      <SimpleGrid cols={{ base: 1, sm: 3 }}>',
        '        <Paper withBorder p="sm"><Text size="xs" c="dimmed">На проверке</Text><Text fw={700}>{(data.state?.posts ?? []).filter(post => post.state === "review").length}</Text></Paper>',
        '        <Paper withBorder p="sm"><Text size="xs" c="dimmed">В плане</Text><Text fw={700}>{(data.state?.posts ?? []).filter(post => post.state === "scheduled").length}</Text></Paper>',
        '        <Paper withBorder p="sm"><Text size="xs" c="dimmed">Instagram</Text><Text fw={700}>{(data.state?.posts ?? []).filter(post => post.kind === "media").length}</Text></Paper>',
        "      </SimpleGrid>",
        "      <Divider />",
        '      <Text fw={600}>Очередь публикаций</Text>',
        "      <Table>",
        "        <Table.Thead><Table.Tr><Table.Th>№</Table.Th><Table.Th>Рубрика</Table.Th><Table.Th>Заголовок</Table.Th><Table.Th>Состояние</Table.Th></Table.Tr></Table.Thead>",
        "        <Table.Tbody>",
        '          {(data.state?.posts ?? []).map(post => <Table.Tr key={post.id}><Table.Td>{post.id}</Table.Td><Table.Td>{post.kind === "media" ? "Instagram" : "Исследования"}</Table.Td><Table.Td>{post.data?.title ?? "—"}</Table.Td><Table.Td><Badge variant="light">{post.state}</Badge></Table.Td></Table.Tr>)}',
        "        </Table.Tbody>",
        "      </Table>",
        "    </Stack>",
        "  )}",
        "</Stack>",
    ]
)

WIDGET = {
    "$schema": "homarr-custom-widget-v2",
    "name": "Студия · Контур",
    "description": "Обзор очереди публикаций и заданий Контура",
    "sources": {"default": {"name": "home-api", "baseUrl": "http://api:8080", "auth": "none"}},
    "requests": {"state": {"path": "/studio/state", "cacheSeconds": 30}},
    "options": {},
    "template": TEMPLATE,
}


def unwrap(result):
    if isinstance(result, list) and result:
        first = result[0]
        if "result" in first:
            return first["result"]["data"]["json"]
        return first
    return result


def main():
    login()
    status, listed = call("customWidget.list")
    items = unwrap(listed) if status == 200 else []
    existing = next((w for w in items if w.get("name") == WIDGET["name"]), None) if isinstance(items, list) else None

    if existing:
        definition_id = existing["id"]
        print("widget exists:", definition_id)
    else:
        status, result = call("customWidget.import", {"widget": WIDGET, "secrets": []}, method="POST")
        if status != 200:
            print("import failed", status, str(result)[:1500])
            return 1
        definition_id = unwrap(result)["id"] if isinstance(unwrap(result), dict) else None
        print("imported:", status, result if definition_id is None else definition_id)
    print("definition id:", definition_id)

    status, boards = call("board.getAllBoards")
    board_list = unwrap(boards) if status == 200 else []
    print("boards:", status, [b.get("name") for b in board_list] if isinstance(board_list, list) else str(boards)[:300])

    board = next((b for b in board_list if b.get("name") == "Дом"), None) if isinstance(board_list, list) else None
    if not board:
        status, result = call("board.createBoard", {"name": "Дом", "columnCount": 12, "isPublic": False}, method="POST")
        print("createBoard:", status, str(result)[:500])
        status, boards = call("board.getAllBoards")
        board_list = unwrap(boards)
        board = next((b for b in board_list if b.get("name") == "Дом"), None)
    print("board:", board.get("id") if board else None)

    if board:
        status, result = call(
            "board.addItem",
            {
                "boardId": board["id"],
                "kind": "customApi",
                "options": {
                    "definitionId": definition_id,
                    "configuration": {},
                    "configurationVersion": 1,
                    "refreshInterval": 30,
                },
                "integrationIds": [],
                "size": {"width": 12, "height": 8},
            },
            method="POST",
        )
        print("addItem:", status, str(result)[:800])
    return 0


if __name__ == "__main__":
    sys.exit(main())
