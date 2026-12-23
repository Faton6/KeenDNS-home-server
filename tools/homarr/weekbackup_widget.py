"""Maintenance · weekbackup copies — Homarr Custom Widget v2."""

TEMPLATE = """
<Stack gap={4} p={6}>
  <Group justify="space-between" gap={4} wrap="nowrap">
    <Text fw={700} size="sm">Копии · Сейф</Text>
    <RefreshButton size="xs" />
  </Group>
  {!status.status?.ok ? <Text size="xs" c={status.status?.loading ? "dimmed" : "red"}>{status.status?.loading ? "Загрузка…" : "lab-bridge недоступен"}</Text> : <Stack gap={4}>
    <Group gap={4} wrap="nowrap">
      <Badge size="xs" color={data.status.units.local.result === "success" ? "teal" : "orange"} variant="light">HDD {data.status.units.local.result}</Badge>
      <Text size="xs" truncate style={{flex:1}}>успех {String(data.status.last_success ?? "—").slice(0, 16).replace("T", " ")} · {data.status.age_hours ?? "—"} ч назад</Text>
    </Group>
    <Group gap={4} wrap="nowrap">
      <Badge size="xs" color={data.status.units.cloud.result === "success" ? "teal" : "orange"} variant="light">облако {data.status.units.cloud.result}</Badge>
      <Text size="xs" truncate style={{flex:1}}>{data.status.cloud_configured ? data.status.cloud_provider : "не настроено"} · таймер {data.status.units.timer_cloud.active}</Text>
    </Group>
    <Text size="xs" c="dimmed" truncate>{data.status.cloud_last_line}</Text>
    <Group gap={4}>
      <ActionButton requestId="backup" size="xs" variant="light">Копия HDD</ActionButton>
      <ActionButton requestId="verify" size="xs" variant="subtle">Проверка</ActionButton>
      <SubFetch requestId="logs" trigger="manual" params={{tail: 20}} triggerContent={<Text size="xs">Журнал</Text>} triggerAriaLabel="Показать журнал">
        {log => <Stack gap={0}>{(log.lines ?? []).map((line, i) => <Text key={i} size="xs" style={{overflowWrap:"anywhere"}}>{line}</Text>)}</Stack>}
      </SubFetch>
    </Group>
  </Stack>}
</Stack>
"""

REQUESTS = {
    "status": {"path": "/lab/weekbackup/status", "permission": "full", "cacheSeconds": 0},
    "logs": {
        "path": "/lab/weekbackup/logs",
        "permission": "full",
        "cacheSeconds": 0,
        "trigger": "manual",
        "query": {"tail": {"$param": "tail"}},
    },
    "backup": {
        "kind": "action",
        "permission": "full",
        "method": "POST",
        "path": "/lab/weekbackup/local",
        "confirmation": "Запустить копию на HDD сейчас?",
        "invalidates": ["status", "logs"],
        "body": {},
    },
    "verify": {
        "kind": "action",
        "permission": "full",
        "method": "POST",
        "path": "/lab/weekbackup/verify",
        "confirmation": "Запустить проверку архивов сейчас?",
        "invalidates": ["status", "logs"],
        "body": {},
    },
}
