"""AI Lab · OmniRoute and local AI host — Homarr Custom Widget v2."""

TEMPLATE = """
<Stack gap={4} p={6} h="100%">
  <Group justify="space-between" gap={4} wrap="nowrap">
    <Text fw={700} size="sm">AI Lab · OmniRoute</Text>
    <Group gap={4}>
      <SubFetch requestId="errors" trigger="manual" triggerContent={<Text size="xs">Ошибки</Text>} triggerAriaLabel="Показать ошибки">
        {e => (e.entries ?? []).length === 0 ? <Text size="xs" c="dimmed">Ошибок нет</Text> : <Stack gap={1}>{(e.entries ?? []).slice(0, 5).map((x, i) => <Text key={i} size="xs" style={{overflowWrap:"anywhere"}}>{x.time} {x.level} {x.component}: {x.message}</Text>)}</Stack>}
      </SubFetch>
      <RefreshButton size="xs" />
    </Group>
  </Group>
  {!status.status?.ok ? <Text size="xs" c={status.status?.loading ? "dimmed" : "red"}>{status.status?.loading ? "Загрузка…" : "OmniRoute недоступен"}</Text> : !data.status.reachable ? <Stack gap={4}>
    <Group gap={4} wrap="nowrap">
      <Badge size="xs" color={data.status.unit?.active === "active" ? "teal" : "red"} variant="light">{data.status.unit?.active} · {data.status.unit?.sub}</Badge>
      <Text size="xs" c="red" truncate style={{flex:1}}>{data.status.error ?? "OmniRoute не отвечает"}</Text>
      <ActionButton requestId="omniRestart" size="xs" variant="subtle">↻</ActionButton>
    </Group>
    <Text size="xs" c="dimmed">Служба {data.status.unit?.uptime ?? "—"} · подробности в «Ошибки»</Text>
  </Stack> : <Stack gap={4}>
    <Group gap={4} wrap="nowrap">
      <Badge size="xs" color={data.status.unit.active === "active" ? "teal" : "red"} variant="light">{data.status.unit.active} · {data.status.unit.sub}</Badge>
      <Text size="xs">v{data.status.version} · {data.status.health} · {data.status.unit.uptime}</Text>
      <ActionButton requestId="omniRestart" size="xs" variant="subtle">↻</ActionButton>
    </Group>
    <Text size="xs">Запросов {data.status.usage?.requests ?? 0} · токенов {data.status.usage?.tokens ?? 0} · успешно {data.status.usage?.ok_pct ?? 0}%</Text>
    {(data.status.providers ?? []).map(p => <Group key={p.id} gap={4} wrap="nowrap"><Badge size="xs" variant="outline">{p.provider}</Badge><Text size="xs" truncate style={{flex:1}}>{p.name} · {p.baseUrl}</Text><Badge size="xs" color={p.active && p.test === "active" ? "teal" : "gray"} variant="light">{p.test}</Badge></Group>)}
    {(data.status.combos ?? []).map(c => <Group key={c.id} gap={4} wrap="nowrap"><Badge size="xs" variant="light">{c.strategy || "combo"}</Badge><Text size="xs" truncate style={{flex:1}}>{c.name} · моделей {c.models}</Text></Group>)}
    <Group gap={4} wrap="nowrap">
      <TextInput bind="keyname" size="xs" style={{flex:1}} placeholder="Имя нового ключа" />
      <ActionButton requestId="createKey" size="xs" params={{name: inputs.keyname ?? ""}} errorMessage="Имя ключа не принято">Создать ключ</ActionButton>
    </Group>
    {(data.status.keys ?? []).map(k => <Group key={k.id} gap={4} wrap="nowrap"><Text size="xs" truncate style={{flex:1}}>{k.name} · {k.created} · моделей {k.models}</Text><ActionButton requestId="revokeKey" size="xs" variant="subtle" params={{key_id: k.id}} errorMessage="Ключ не отозван">✕</ActionButton></Group>)}
    <SubFetch requestId="newkey" trigger="manual" triggerContent={<Text size="xs">Показать новый ключ</Text>} triggerAriaLabel="Показать новый ключ">
      {nk => <Text size="xs" c={nk.key ? "teal" : "dimmed"} style={{overflowWrap:"anywhere"}}>{nk.key ? nk.key : "Нового ключа нет — значение показывается один раз"}</Text>}
    </SubFetch>
    <Divider my={2} />
    {!status.local?.ok ? <Text size="xs" c={status.local?.loading ? "dimmed" : "red"}>Состояние .64 недоступно</Text> : <Group gap={4} wrap="nowrap">
      <Badge size="xs" variant="light" color={data.local.state === "model" ? "teal" : data.local.state === "error" ? "red" : "gray"}>{data.local.label}</Badge>
      <Text size="xs" truncate style={{flex:1}}>{data.local.detail} · SSH: {data.local.ssh === "ok" ? "ок" : data.local.ssh === "not_configured" ? "не настроен" : data.local.ssh}</Text>
      <ActionButton requestId="wol" size="xs" variant="subtle" disabled={!data.local.wol?.configured} errorMessage="MAC не задан">Разбудить</ActionButton>
    </Group>}
  </Stack>}
</Stack>
"""

REQUESTS = {
    "status": {"path": "/lab/omniroute/status", "permission": "full", "cacheSeconds": 0},
    "local": {"path": "/lab/local-ai/status", "permission": "full", "cacheSeconds": 0},
    "errors": {"path": "/lab/omniroute/errors", "permission": "full", "cacheSeconds": 0, "trigger": "manual"},
    "newkey": {"path": "/lab/omniroute/new-key", "permission": "full", "cacheSeconds": 0, "trigger": "manual"},
    "createKey": {
        "kind": "action",
        "permission": "full",
        "method": "POST",
        "path": "/lab/omniroute/keys",
        "confirmation": "Создать новый ключ доступа OmniRoute?",
        "invalidates": ["status"],
        "body": {"name": {"$param": "name"}},
    },
    "revokeKey": {
        "kind": "action",
        "permission": "full",
        "method": "POST",
        "path": "/lab/omniroute/keys/{param:key_id}/revoke",
        "confirmation": "Отозвать этот ключ? Клиенты с ним перестанут работать.",
        "invalidates": ["status"],
        "body": {},
    },
    "omniRestart": {
        "kind": "action",
        "permission": "full",
        "method": "POST",
        "path": "/lab/omniroute/restart",
        "confirmation": "Перезапустить OmniRoute?",
        "invalidates": ["status", "local"],
        "body": {},
    },
    "wol": {
        "kind": "action",
        "permission": "full",
        "method": "POST",
        "path": "/lab/local-ai/wol",
        "confirmation": "Разбудить компьютер .64? Отправляется один пакет на закреплённый MAC.",
        "invalidates": ["local"],
        "body": {},
    },
}
