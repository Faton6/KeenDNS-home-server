"""Maintenance · weekbackup copies — Homarr Custom Widget v2."""

TEMPLATE = """<Stack gap="sm" h="100%" pl="sm" pr="xs" style={{minHeight:0,minWidth:0}}>
  <Group justify="space-between" wrap="nowrap">
    <Text fw={700} size="sm" style={{overflowWrap:"anywhere",flex:1,minWidth:0}}>Копии · Сейф</Text>
    <RefreshButton requestId="status" size="xs" />
  </Group>
  {!status.status?.ok ? <Alert color="red" title="Сервер недоступен">{status.status?.loading ? "Загрузка…" : "lab-bridge недоступен"}</Alert> : <ScrollArea type="auto" offsetScrollbars style={{flex:1,minHeight:0,minWidth:0}}>
    <Stack gap="md">
      <Paper withBorder radius="lg" p="sm">
        <Stack gap="sm">
          <Group justify="space-between" wrap="wrap">
            <Stack gap={2} style={{minWidth:0}}>
              <Text fw={600} size="sm">Копия HDD · локальный архив</Text>
              <Text size="xs" c="dimmed">успех {String(data.status.last_success ?? "—").slice(0,16).replace("T"," ")} · {data.status.age_hours ?? "—"} ч назад</Text>
            </Stack>
            <Badge size="lg" variant="light" color={data.status.units.local.result === "success" ? "green" : "orange"}>{data.status.units.local.result === "success" ? "Успешно" : String(data.status.units.local.result ?? "нет данных")}</Badge>
          </Group>
          <SimpleGrid cols={{base:1, sm:3}} spacing="xs">
            <Paper withBorder p="sm" radius="md"><Text size="xs" c="dimmed">Состояние</Text><Text fw={700} size="lg">{data.status.units.local.active}</Text></Paper>
            <Paper withBorder p="sm" radius="md"><Text size="xs" c="dimmed">Давность</Text><Text fw={700} size="lg">{data.status.age_hours ?? "—"} ч</Text></Paper>
            <Paper withBorder p="sm" radius="md"><Text size="xs" c="dimmed">Таймер</Text><Text fw={700} size="lg">{data.status.units.timer_local.active}</Text></Paper>
          </SimpleGrid>
          <Paper radius="md" p="sm" bg="var(--mantine-color-blue-light)">
            <Group justify="space-between" wrap="wrap"><Text size="sm" fw={600}>Следующий запуск</Text><Text size="sm">{data.status.next_local ?? "—"}</Text></Group>
          </Paper>
          <Text size="xs" c="dimmed" truncate>{data.status.local_last_line}</Text>
          <Group gap="xs">
            <ActionButton requestId="backup" size="xs" variant="light">Копия HDD</ActionButton>
            <ActionButton requestId="verify" size="xs" variant="subtle">Проверка</ActionButton>
          </Group>
        </Stack>
      </Paper>
      <Paper withBorder radius="lg" p="sm">
        <Stack gap="sm">
          <Group justify="space-between" wrap="wrap">
            <Stack gap={2} style={{minWidth:0}}>
              <Text fw={600} size="sm">Облачная копия</Text>
              <Text size="xs" c="dimmed">{data.status.cloud_configured ? data.status.cloud_provider : "не настроено"}</Text>
            </Stack>
            <Badge size="lg" variant="light" color={!data.status.cloud_configured ? "gray" : data.status.units.cloud.result === "success" ? "green" : "orange"}>{!data.status.cloud_configured ? "Не настроено" : data.status.units.cloud.result === "success" ? "Успешно" : String(data.status.units.cloud.result ?? "нет данных")}</Badge>
          </Group>
          <SimpleGrid cols={{base:1, sm:2}} spacing="xs">
            <Paper withBorder p="sm" radius="md"><Text size="xs" c="dimmed">Таймер</Text><Text fw={700} size="lg">{data.status.units.timer_cloud.active}</Text></Paper>
            <Paper withBorder p="sm" radius="md"><Text size="xs" c="dimmed">Следующий запуск</Text><Text fw={700} size="sm">{data.status.next_cloud ?? "—"}</Text></Paper>
          </SimpleGrid>
          <Text size="xs" c="dimmed" truncate>{data.status.cloud_last_line || "Журнал облачной копии пуст"}</Text>
          {data.status.cloud_configured ? <ActionButton requestId="cloud" size="xs" variant="light">Облачная копия</ActionButton> : null}
        </Stack>
      </Paper>
      <Paper withBorder radius="lg" p="sm">
        <Group justify="space-between" wrap="nowrap">
          <Stack gap={0}><Text fw={600} size="sm">Проверка архивов</Text><Text size="xs" c="dimmed">юнит {data.status.units.verify.active}</Text></Stack>
          <Badge variant="light" color={data.status.units.verify.result === "success" ? "green" : "orange"}>{String(data.status.units.verify.result ?? "—")}</Badge>
        </Group>
      </Paper>
      <Stack gap="xs">
        <Divider />
        <SubFetch requestId="logs" trigger="manual" params={{tail: 30}} triggerContent={<Text size="xs">Журнал</Text>} triggerAriaLabel="Показать журнал">
          {log => <Paper withBorder p="xs" radius="md"><Stack gap={0}>{(log.lines ?? []).map((line, i) => <Text key={i} size="xs" style={{overflowWrap:"anywhere"}}>{line}</Text>)}</Stack></Paper>}
        </SubFetch>
      </Stack>
    </Stack>
  </ScrollArea>}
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
    "cloud": {
        "kind": "action",
        "permission": "full",
        "method": "POST",
        "path": "/lab/weekbackup/cloud",
        "confirmation": "Запустить облачную копию сейчас?",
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
