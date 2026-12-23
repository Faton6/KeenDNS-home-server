"""Network · Orbit subscriptions — Homarr Custom Widget v2."""

TEMPLATE = """
<Stack gap={4} p={6}>
  <Group justify="space-between" gap={4} wrap="nowrap">
    <Text fw={700} size="sm">Сеть · Подписки</Text>
    <RefreshButton size="xs" />
  </Group>
  {!status.state?.ok ? <Text size="xs" c={status.state?.loading ? "dimmed" : "red"}>{status.state?.loading ? "Загрузка…" : "Orbit недоступен"}</Text> : <Stack gap={4}>
    <Group gap={4} wrap="nowrap">
      <Badge size="xs" variant="light">{(data.state.enabled ?? []).join(", ") || "правила пусты"}</Badge>
      <Text size="xs" truncate style={{flex:1}}>{(data.state.domains ?? []).length} домен · modern {String(data.state.modern)}</Text>
    </Group>
    {(data.state.users ?? []).map(u => <Group key={u.id} gap={4} wrap="nowrap">
      <Text size="xs" fw={600}>{u.name}</Text>
      <Text size="xs" truncate style={{flex:1}}>{u.link}</Text>
      <ActionButton requestId="rotate" size="xs" variant="subtle" params={{uid: u.id}} errorMessage="Токен не заменён">↻</ActionButton>
      <ActionButton requestId="removeUser" size="xs" variant="subtle" params={{uid: u.id}} errorMessage="Пользователь не удалён">✕</ActionButton>
    </Group>)}
    <Group gap={4} wrap="nowrap">
      <TextInput bind="uname" size="xs" w={100} placeholder="Имя" />
      <Textarea bind="endpoint" size="xs" style={{flex:1}} placeholder="vless://… доверенный выход" autosize minRows={1} maxRows={2} />
      <ActionButton requestId="addUser" size="xs" params={{name: inputs.uname ?? "", endpoint: inputs.endpoint ?? ""}} errorMessage="Проверьте имя и VLESS">Выпустить</ActionButton>
    </Group>
    {(data.state.providers ?? []).map(p => <Group key={p.id} gap={4} wrap="nowrap">
      <Text size="xs" truncate style={{flex:1}}>{p.name} · приоритет {p.priority} · узлов {p.counts?.home ?? 0}/{p.counts?.lte ?? 0}{p.cap ? " · " + p.cap + " ГиБ" : ""}</Text>
      {p.failed ? <Badge size="xs" color="orange" variant="light">источник недоступен</Badge> : null}
      {p.auto ? <ActionButton requestId="refresh" size="xs" variant="subtle" params={{pid: p.id}} errorMessage="Источник не обновлён">↻</ActionButton> : null}
    </Group>)}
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
    "refresh": {
        "kind": "action",
        "permission": "full",
        "method": "POST",
        "path": "/lab/orbit/change",
        "confirmation": "Обновить список узлов провайдера из источника?",
        "invalidates": ["state"],
        "body": {"action": "refresh", "pid": {"$param": "pid"}},
    },
}
