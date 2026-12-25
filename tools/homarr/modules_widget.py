"""AI Lab · Modules — power switches with timed auto-off (Homarr Custom Widget v2)."""

MODULES = [
    ("hub", "Контур · Студия"),
    ("orbit", "Orbit · Подписки"),
    ("omniroute", "OmniRoute · ИИ-шлюз"),
    ("hermes", "Hermes · Чат и агенты"),
    ("nextcloud", "Nextcloud · Документы"),
    ("docmost", "Docmost · Заметки"),
    ("music", "Музыка · Navidrome"),
]

REQUESTS = {
    "state": {"path": "/lab/modules/status", "permission": "full", "cacheSeconds": 0},
    "on": {
        "kind": "action",
        "permission": "full",
        "method": "POST",
        "path": "/lab/modules/{param:name}/on",
        "confirmation": "Включить модуль? Время работы берётся из полей «ч» и «д»; 0 и 0 — без авто-выключения.",
        "invalidates": ["state"],
        "body": {"hours": {"$param": "hours"}, "days": {"$param": "days"}},
    },
    "off": {
        "kind": "action",
        "permission": "full",
        "method": "POST",
        "path": "/lab/modules/{param:name}/off",
        "confirmation": "Выключить модуль сейчас? Он перестанет отвечать до следующего включения.",
        "invalidates": ["state"],
        "body": {},
    },
}

_ROW = """
      {(data.state.modules ?? []).filter(m => m.name === "__ID__").map(m => <Group key={m.name} gap={4} wrap="nowrap">
        <Text size="xs" fw={600} w={112}>{m.title}</Text>
        {m.active ? <Badge size="xs" color="teal" variant="light">{m.remaining_text ? "вкл · " + m.remaining_text : "вкл"}</Badge> : <Badge size="xs" color="gray" variant="light">выкл</Badge>}
        <Text size="xs" c="dimmed" truncate style={{flex:1}}>{m.active ? (m.expiring ? "выключается…" : m.remaining_text ? "до " + m.until : "без ограничения") : "—"}</Text>
        <NumberInput bind="hours___ID__" size="xs" w={68} min={0} max={168} suffix="ч" defaultValue={0} />
        <NumberInput bind="days___ID__" size="xs" w={68} min={0} max={365} suffix="д" defaultValue={0} />
        <ActionButton requestId="on" size="xs" variant="light" params={{name: "__ID__", hours: inputs.hours___ID__ ?? 0, days: inputs.days___ID__ ?? 0}} errorMessage="Не удалось включить модуль">Вкл</ActionButton>
        {m.active ? <ActionButton requestId="off" size="xs" variant="subtle" params={{name: "__ID__"}} errorMessage="Не удалось выключить модуль">Выкл</ActionButton> : null}
      </Group>)}
"""

TEMPLATE = (
    """
<Stack gap={4} p={6}>
  <Group justify="space-between" gap={4} wrap="nowrap">
    <Text fw={700} size="sm">AI Lab · Модули</Text>
    <RefreshButton size="xs" />
  </Group>
  {!status.state?.ok ? <Text size="xs" c={status.state?.loading ? "dimmed" : "red"}>{status.state?.loading ? "Загрузка…" : "lab-bridge недоступен"}</Text> : !data.state.ok ? <Text size="xs" c="orange">Нет данных о состоянии модулей</Text> : <Stack gap={4}>"""
    + "".join(_ROW.replace("__ID__", ident) for ident, _ in MODULES)
    + """
    <Text size="xs" c="dimmed">Immich · всегда включён · поля «ч»/«д»: срок до авто-выключения (0/0 — без ограничения)</Text>
  </Stack>}
</Stack>
"""
)
