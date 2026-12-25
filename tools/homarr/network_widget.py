"""Network · Wi-Fi status (Keenetic LAN, no UniFi) — Homarr Custom Widget v2."""

TEMPLATE = """
<Stack gap={6}>
  <Group justify="space-between" wrap="nowrap">
    <Group gap={6} wrap="nowrap" style={{minWidth:0}}>
      <Text size="sm" fw={700} truncate>🌐 Шлюз {data.network.gateway?.ip ?? "—"}</Text>
      <Badge size="xs" variant="light" color={data.network.gateway?.ok ? "green" : "red"}>{data.network.gateway?.ok ? "ok" : "down"}</Badge>
    </Group>
    <Group gap={4} wrap="nowrap" style={{minWidth:0}}>
      <Text size="xs" c="dimmed" truncate>{data.network.iface?.name}</Text>
      <RefreshButton size="xs" />
    </Group>
  </Group>
  {!status.network?.ok ? <Text size="xs" c={status.network?.loading ? "dimmed" : "red"}>{status.network?.loading ? "Загрузка…" : "lab-bridge недоступен"}</Text> : <Stack gap={6}>
    <SimpleGrid cols={2} spacing="xs">
      <Paper withBorder radius="md" p="xs">
        <Text size="xs" c="dimmed" tt="uppercase">Шлюз · пинг</Text>
        <Text size="lg" fw={700} c={(data.network.gateway?.rtt_ms ?? 999) <= 10 ? "teal" : "orange"}>{data.network.gateway?.rtt_ms ?? "—"} ms</Text>
        <Text size="xs" c="dimmed">потери {data.network.gateway?.loss ?? "—"}%</Text>
      </Paper>
      <Paper withBorder radius="md" p="xs">
        <Text size="xs" c="dimmed" tt="uppercase">Интернет · пинг</Text>
        <Text size="lg" fw={700} c={data.network.internet?.ok ? ((data.network.internet?.rtt_ms ?? 999) <= 50 ? "teal" : "yellow") : "red"}>{data.network.internet?.rtt_ms ?? "—"} ms</Text>
        <Text size="xs" c="dimmed">потери {data.network.internet?.loss ?? "—"}%</Text>
      </Paper>
    </SimpleGrid>
    <Group gap={6}>
      <Badge size="xs" variant="light" color={data.network.dns?.ok ? "blue" : "red"}>DNS {data.network.dns?.ms ?? "—"} ms</Badge>
      <Badge size="xs" variant="light" color="gray">клиентов {data.network.count ?? 0}</Badge>
      <Badge size="xs" variant="light" color="teal">LAN ↓ {data.network.iface?.rx_mbps ?? 0} Mbps</Badge>
      <Badge size="xs" variant="light" color="orange">↑ {data.network.iface?.tx_mbps ?? 0} Mbps</Badge>
    </Group>
    <Divider my={2} />
    <TextInput bind="search" defaultValue="" placeholder="Поиск клиентов" size="xs" style={{flex:1}} />
    <ScrollArea h={140} type="auto" offsetScrollbars>
      <Stack gap={4}>
        {(data.network.clients ?? []).filter(c => (String(c.ip) + " " + String(c.mac) + " " + String(c.state)).toLowerCase().includes(String(inputs.search ?? "").toLowerCase())).map(c => <Card key={c.ip} withBorder radius="md" p="xs">
          <Group justify="space-between" wrap="nowrap" gap={8}>
            <Stack gap={0} style={{minWidth:0}}><Text size="sm" fw={600} truncate>{c.ip}</Text><Text size="xs" c="dimmed" truncate>{c.mac}</Text></Stack>
            <Badge size="xs" variant="light" color={c.state === "REACHABLE" ? "green" : c.state === "FAILED" ? "red" : "yellow"}>{c.state}</Badge>
          </Group>
        </Card>)}
        {(data.network.clients ?? []).length === 0 ? <Text size="xs" c="dimmed" ta="center">Клиенты не найдены</Text> : null}
      </Stack>
    </ScrollArea>
  </Stack>}
</Stack>
"""

REQUESTS = {
    "network": {"path": "/lab/network/status", "permission": "full", "cacheSeconds": 0},
}
