"""Maintenance · Updates — Homarr Custom Widget v2 (host update scripts + AI fix worker)."""

from orbit_admin_widget import act

REQUESTS = {
    "state": {"path": "/lab/updates/status", "permission": "full", "cacheSeconds": 0},
    "update": act("/lab/updates/{param:target}", "", "Запустить обновление сервиса? Он может перезапуститься на несколько секунд."),
    "fix": act("/lab/updates/{param:target}/fix", "", "Запустить ИИ-воркера: он изучит ошибку и попробует починить обновление?"),
}

TEMPLATE = """
<Stack gap={4} p={6}>
  <Group justify="space-between" gap={4} wrap="nowrap">
    <Text fw={700} size="sm">Обслуживание · Обновления</Text>
    <RefreshButton size="xs" />
  </Group>
  {!status.state?.ok ? <Text size="xs" c={status.state?.loading ? "dimmed" : "red"}>{status.state?.loading ? "Загрузка…" : "lab-bridge недоступен"}</Text> : <Stack gap={4}>
    {(data.state.targets ?? []).map(t => <Group key={t.name} gap={4} wrap="nowrap">
      <Text size="xs" fw={600} w={150}>{t.title}</Text>
      {t.running ? <Badge size="xs" color="blue" variant="light">идёт…</Badge> : t.last ? <Badge size="xs" color={t.last.state === "done" ? "teal" : "red"} variant="light">{t.last.state === "done" ? "ок" : "ошибка"} · {t.last.text}</Badge> : <Badge size="xs" color="gray" variant="light">не запускалось</Badge>}
      <Text size="xs" truncate c="dimmed" style={{flex:1}}>{t.running ? "выполняется…" : (t.last?.tail ?? "")}</Text>
      {!t.running ? <ActionButton requestId="update" size="xs" variant="light" params={{target: t.name}} errorMessage="Обновление не запустилось">Обновить</ActionButton> : null}
      {!t.running && t.last && t.last.state !== "done" && data.state.fix_enabled ? <ActionButton requestId="fix" size="xs" variant="subtle" params={{target: t.name}} errorMessage="ИИ-воркер не запустился">ИИ-воркер</ActionButton> : null}
    </Group>)}
    {data.state.fix ? <Group gap={4} wrap="nowrap">
      <Badge size="xs" variant="light" color={data.state.fix.state === "running" ? "blue" : data.state.fix.state === "done" ? "teal" : "red"}>ИИ-воркер · {data.state.fix.target}</Badge>
      <Text size="xs" truncate c="dimmed" style={{flex:1}}>{data.state.fix.state === "running" ? "изучает ошибку и чинит…" : (data.state.fix.output ?? "").slice(0, 400)}</Text>
    </Group> : null}
  </Stack>}
</Stack>
"""
