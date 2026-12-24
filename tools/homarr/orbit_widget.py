"""Network · Subscriptions (issue + traffic) — Homarr Custom Widget v2."""

TEMPLATE = """
<Stack gap={4} p={6}>
  <Group justify="space-between" gap={4} wrap="nowrap">
    <Text fw={700} size="sm">Сеть · Подписки</Text>
    <RefreshButton size="xs" />
  </Group>
  {!status.state?.ok ? <Text size="xs" c={status.state?.loading ? "dimmed" : "red"}>{status.state?.loading ? "Загрузка…" : "Orbit недоступен"}</Text> : <Stack gap={4}>
    <Group gap={4} wrap="nowrap">
      <Badge size="xs" variant="light">{(data.state.enabled ?? []).join(", ") || "правила пусты"}</Badge>
      <Text size="xs" truncate style={{flex:1}}>подписок {(data.state.users ?? []).length} · провайдеров {(data.state.providers ?? []).length}</Text>
    </Group>
    {(data.state.users ?? []).map(u => <Group key={u.id} gap={4} wrap="nowrap">
      <Text size="xs" fw={600}>{u.name}</Text>
      <Text size="xs" truncate style={{flex:1}}>{u.link}</Text>
      <Text size="xs" c="dimmed">{(data.state.providers ?? []).map(p => p.name + " " + ((u.usage ?? {})[p.id] ?? 0) + " ГиБ").join(" · ") || "трафик 0"}</Text>
      <ActionButton requestId="rotate" size="xs" variant="subtle" params={{uid: u.id}} errorMessage="Токен не заменён">↻</ActionButton>
      <ActionButton requestId="removeUser" size="xs" variant="subtle" params={{uid: u.id}} errorMessage="Пользователь не удалён">✕</ActionButton>
    </Group>)}
    <Group gap={4} wrap="nowrap">
      <TextInput bind="uname" size="xs" style={{flex:1}} placeholder="Имя из VLESS Manager" />
      <ActionButton requestId="addUser" size="xs" params={{name: inputs.uname ?? "", endpoint: ""}} errorMessage="Имя должно совпадать с каталогом VLESS Manager">Выпустить</ActionButton>
    </Group>
    <Group gap={4} wrap="wrap">
      <Text size="xs" c="dimmed">Свободные профили:</Text>
      {(data.state.trusted?.accounts ?? []).filter(a => !a.uid).map(a => <ActionButton key={a.ref} requestId="addUser" size="xs" variant="light" params={{name: a.name, endpoint: ""}} errorMessage="Профиль не выпущен">{a.name}</ActionButton>)}
      {(data.state.trusted?.accounts ?? []).length && !(data.state.trusted?.accounts ?? []).some(a => !a.uid) ? <Text size="xs" c="dimmed">все заняты</Text> : null}
    </Group>
    <Text size="xs" c="dimmed">Провайдеры, маршруты и расход — на доске «Сеть · Orbit»</Text>
  </Stack>}
</Stack>
"""

REQUESTS = {
    "state": {"path": "/lab/orbit/state", "permission": "full", "cacheSeconds": 0},
    "addUser": {
        "kind": "action",
        "permission": "full",
        "method": "POST",
        "path": "/lab/orbit/change",
        "confirmation": "Создать пользователя и выпустить ссылку подписки?",
        "invalidates": ["state"],
        "body": {"action": "user", "name": {"$param": "name"}, "data": {"$param": "endpoint"}},
    },
    "rotate": {
        "kind": "action",
        "permission": "full",
        "method": "POST",
        "path": "/lab/orbit/change",
        "confirmation": "Выпустить новый токен? Старая ссылка перестанет обновляться.",
        "invalidates": ["state"],
        "body": {"action": "rotate", "uid": {"$param": "uid"}},
    },
    "removeUser": {
        "kind": "action",
        "permission": "full",
        "method": "POST",
        "path": "/lab/orbit/change",
        "confirmation": "Удалить пользователя и его показания расхода?",
        "invalidates": ["state"],
        "body": {"action": "remove-user", "uid": {"$param": "uid"}},
    },
}
