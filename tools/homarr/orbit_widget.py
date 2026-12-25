"""Network · Subscriptions (issue + traffic) — Homarr Custom Widget v2."""

ISSUE_REQUEST = {
    "kind": "action", "permission": "full", "method": "POST", "path": "/lab/orbit/users",
    "confirmation": "Создать пользователя Orbit и выпустить подписку для выбранного профиля?",
    "invalidates": ["state"],
    "body": {"name": {"$param": "name"}, "trusted_ref": {"$param": "trusted_ref"}},
}
REFRESH_REQUEST = {
    "kind": "action", "permission": "full", "method": "POST", "path": "/lab/orbit/change",
    "invalidates": ["state"], "body": {"action": "refresh-trusted"},
}

# Keep both dashboards on the same contract. The profile reference is independent
# of the display name. Render the action only while the profile is still free.
ISSUE_FORM = """
<Stack gap={6}>
  <Group gap={6} justify="space-between">
    <Text size="sm" fw={600}>Новый пользователь</Text>
    {data.state.trusted?.configured ? <ActionButton requestId="catalogRefresh" size="xs" variant="subtle"
      errorMessage="Не удалось обновить каталог VPN. Повторите позже.">Обновить каталог</ActionButton> : null}
  </Group>
  {!data.state.trusted?.configured ? <Text size="xs" c="orange">Каталог VLESS Manager не подключён к Orbit.</Text>
    : !data.state.trusted.available ? <Text size="xs" c="orange">Каталог VPN недоступен. Обновите каталог и повторите попытку.</Text>
    : !(data.state.trusted.accounts ?? []).some(a=>!a.uid) ? <Text size="xs" c="dimmed">Свободных профилей нет. Добавьте профиль в VLESS Manager и обновите каталог.</Text>
    : <Stack gap={6}>
      <Group gap={6} align="flex-end">
        <Select bind="issueRef" searchable size="xs" style={{flex:"2 1 190px",minWidth:0}}
          placeholder="Свободный профиль VPN" nothingFoundMessage="Нет такого профиля"
          resetKey={(data.state.users ?? []).map(u=>u.id).join(",")}
          data={data.state.trusted.accounts.filter(a=>!a.uid).map(a=>({value:a.ref,label:a.name}))} />
        <TextInput bind="issueName" size="xs" disabled={!inputs.issueRef} maxLength={60} style={{flex:"1 1 155px",minWidth:0}}
          resetKey={inputs.issueRef ?? ""} placeholder="Имя в Orbit (необязательно)" />
        {data.state.trusted.accounts.filter(a=>!a.uid && a.ref===inputs.issueRef).map(a=>
          (data.state.users ?? []).some(u=>u.name===((inputs.issueName ?? "").trim() || a.name))
          ? <Text key={a.ref} size="xs" c="orange">Имя занято. Укажите другое имя в Orbit.</Text>
          : <ActionButton key={a.ref} requestId="__ISSUE_ACTION__" size="xs"
              params={{name:(inputs.issueName ?? "").trim() || a.name,trusted_ref:a.ref}}
              successMessage="Подписка выпущена" errorMessage="Обновите каталог и проверьте, свободны ли профиль и имя.">Выпустить</ActionButton>)}
      </Group>
      {!data.state.trusted.accounts.some(a=>!a.uid && a.ref===inputs.issueRef)
        ? <Text size="xs" c="dimmed">Выберите профиль из списка. По умолчанию используется его имя.</Text> : null}
    </Stack>}
</Stack>
"""

TEMPLATE = """<Stack gap="sm" p="sm" h="100%">
  <Group justify="space-between" wrap="nowrap">
    <Stack gap={0}>
      <Text fw={700} size="lg">Orbit · Подписки</Text>
      <Text size="sm" c="dimmed">Подключения, трафик и маршруты</Text>
    </Stack>
    <RefreshButton size="xs" />
  </Group>
  {!status.state?.ok ? <Alert color="red" title="Orbit недоступен">{status.state?.loading ? "Загрузка…" : "Нет связи с Orbit"}</Alert> : <ScrollArea type="auto" offsetScrollbars style={{flex:1,minHeight:0,minWidth:0}}>
    <Stack gap="sm">
      <Paper p="sm" radius="md" withBorder>
        <Stack gap="xs">
          <Group justify="space-between"><Text fw={600}>Orbit VPN</Text><Badge color="green" variant="light">active</Badge></Group>
          <Group grow>
            <Stack gap={0}><Text size="xs" c="dimmed">Подписок</Text><Text fw={700}>{(data.state.users ?? []).length}</Text></Stack>
            <Stack gap={0}><Text size="xs" c="dimmed">Направлений</Text><Text fw={700}>{(data.state.enabled ?? []).length}</Text></Stack>
            <Stack gap={0}><Text size="xs" c="dimmed">Провайдеров</Text><Text fw={700}>{(data.state.providers ?? []).length}</Text></Stack>
          </Group>
        </Stack>
      </Paper>
      <Paper p="sm" radius="md" withBorder>
        <Stack gap="xs">
          <Text fw={700}>Трафик</Text>
          <Group grow>
            <Stack gap={0}><Text size="xs" c="dimmed">↓ Расход</Text><Text fw={600}>{(data.state.providers ?? []).reduce((sum, p) => sum + (data.state.users ?? []).reduce((s2, u) => s2 + Number((u.usage ?? {})[p.id] ?? 0), 0), 0).toFixed(2)} ГиБ</Text></Stack>
            <Stack gap={0}><Text size="xs" c="dimmed">↑ Лимит</Text><Text fw={600}>{(data.state.providers ?? []).reduce((sum, p) => sum + Number(p.cap ?? 0), 0).toFixed(0)} ГиБ</Text></Stack>
          </Group>
          <Progress size="sm" color="teal" value={Math.min(100, ((data.state.providers ?? []).reduce((sum, p) => sum + (data.state.users ?? []).reduce((s2, u) => s2 + Number((u.usage ?? {})[p.id] ?? 0), 0), 0) / Math.max(1, (data.state.providers ?? []).reduce((sum, p) => sum + Number(p.cap ?? 0), 0))) * 100)} />
        </Stack>
      </Paper>
      <Paper p="sm" radius="md" withBorder>
        <Stack gap="xs">
          <Text fw={700}>Маршруты</Text>
          <Group gap={4}>{(data.state.enabled ?? []).map(s => <Badge key={s} size="sm" variant="light" color="green">{s}</Badge>)}</Group>
          <Text size="xs" c="dimmed">режим {data.state.modern ? "modern Xray" : "vnext"} · доменов {(data.state.domains ?? []).length}</Text>
        </Stack>
      </Paper>
      <Stack gap="xs">
        <Text fw={700}>Провайдеры</Text>
        {(data.state.providers ?? []).length ? (data.state.providers ?? []).map(p => <Paper key={p.id} p="sm" radius="md" withBorder>
          <Group justify="space-between" wrap="nowrap">
            <Stack gap={0} style={{minWidth:0}}>
              <Text fw={600} size="sm" truncate>{p.name}</Text>
              <Text size="xs" c="dimmed">приоритет {p.priority} · лимит {p.cap ?? 0} ГиБ · узлы {p.counts?.home ?? 0}/{p.counts?.lte ?? 0}</Text>
            </Stack>
            <Badge size="sm" color={p.failed ? "red" : "green"} variant="light">{p.failed ? "недоступен" : "ok"}</Badge>
          </Group>
        </Paper>) : <Text size="sm" c="dimmed">Провайдеров пока нет.</Text>}
      </Stack>
      <Stack gap="xs">
        <Text fw={700}>Подписки</Text>
        {(data.state.users ?? []).length ? (data.state.users ?? []).map(u => <Paper key={u.id} p="sm" radius="md" withBorder>
          <Stack gap={4}>
            <Group justify="space-between" wrap="nowrap">
              <Stack gap={0} style={{minWidth:0}}>
                <Text fw={600} size="sm" truncate>#{u.id} {u.name}</Text>
                <Text size="xs" c="dimmed" truncate>{u.trusted_name ?? u.host}</Text>
              </Stack>
              <Group gap={4} wrap="nowrap">
                <CopyButton value={u.link} />
                <ActionButton requestId="rotate" size="xs" variant="subtle" params={{uid: u.id}} errorMessage="Токен не заменён">↻</ActionButton>
                <ActionButton requestId="removeUser" size="xs" variant="subtle" params={{uid: u.id}} errorMessage="Пользователь не удалён">✕</ActionButton>
              </Group>
            </Group>
            <Group gap="sm" wrap="wrap">
              {(data.state.providers ?? []).map(p => <Text key={p.id} size="xs"><Text span c="dimmed">{p.name} </Text>{((u.usage ?? {})[p.id] ?? 0)} ГиБ</Text>)}
            </Group>
          </Stack>
        </Paper>) : <Text size="sm" c="dimmed">Подписок пока нет.</Text>}
      </Stack>
      <Paper p="sm" radius="md" withBorder>
        <Stack gap="sm">
          __ISSUE_FORM__
          {data.state.trusted?.available && !inputs.issueRef && data.state.trusted.accounts.some(a=>!a.uid) ? <Group gap={4}>
            <Text size="xs" c="dimmed">Быстрый выпуск</Text>
            {data.state.trusted.accounts.filter(a=>!a.uid).map(a=>
              <ActionButton key={a.ref} requestId="addUser" size="xs" variant="light" params={{name:a.name,trusted_ref:a.ref}}
                disabled={(data.state.users ?? []).some(u=>u.name===a.name)}
                successMessage="Подписка выпущена" errorMessage="Проверьте доступность профиля и имени.">{a.name}</ActionButton>)}
          </Group> : null}
        </Stack>
      </Paper>
      <Text size="xs" c="dimmed">Провайдеры, маршруты и расход — на доске «Сеть · Orbit»</Text>
    </Stack>
  </ScrollArea>}
</Stack>
""".replace("__ISSUE_FORM__", ISSUE_FORM.replace("__ISSUE_ACTION__", "addUser"))

REQUESTS = {
    "state": {"path": "/lab/orbit/state", "permission": "full", "cacheSeconds": 0},
    "addUser": ISSUE_REQUEST,
    "catalogRefresh": REFRESH_REQUEST,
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
