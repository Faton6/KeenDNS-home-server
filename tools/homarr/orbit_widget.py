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

TEMPLATE = """
<Stack gap={4} p={6} h="100%">
  <Group justify="space-between" gap={4} wrap="nowrap">
    <Text fw={700} size="sm">Сеть · Подписки</Text>
    <RefreshButton size="xs" />
  </Group>
  {!status.state?.ok ? <Text size="xs" c={status.state?.loading ? "dimmed" : "red"}>{status.state?.loading ? "Загрузка…" : "Orbit недоступен"}</Text> : <ScrollArea style={{flex:1,minHeight:0}} type="auto"><Stack gap={4}>
    <Group gap={4} wrap="nowrap">
      <Badge size="xs" variant="light">{(data.state.enabled ?? []).join(", ") || "правила пусты"}</Badge>
      <Text size="xs" truncate style={{flex:1}}>подписок {(data.state.users ?? []).length} · провайдеров {(data.state.providers ?? []).length}</Text>
    </Group>
    __ISSUE_FORM__
    {data.state.trusted?.available && !inputs.issueRef && data.state.trusted.accounts.some(a=>!a.uid) ? <Group gap={4}>
      <Text size="xs" c="dimmed">Быстрый выпуск</Text>
      {data.state.trusted.accounts.filter(a=>!a.uid).map(a=>
        <ActionButton key={a.ref} requestId="addUser" size="xs" variant="light" params={{name:a.name,trusted_ref:a.ref}}
          disabled={(data.state.users ?? []).some(u=>u.name===a.name)}
          successMessage="Подписка выпущена" errorMessage="Проверьте доступность профиля и имени.">{a.name}</ActionButton>)}
    </Group> : null}
    {(data.state.users ?? []).map(u => <Group key={u.id} gap={4} wrap="nowrap">
      <Text size="xs" fw={600}>{u.name}</Text>
      <Text size="xs" truncate style={{flex:1}}>{u.link}</Text>
      <CopyButton value={u.link} />
      <Text size="xs" c="dimmed">{(data.state.providers ?? []).map(p => p.name + " " + ((u.usage ?? {})[p.id] ?? 0) + " ГиБ").join(" · ") || "трафик 0"}</Text>
      <ActionButton requestId="rotate" size="xs" variant="subtle" params={{uid: u.id}} errorMessage="Токен не заменён">↻</ActionButton>
      <ActionButton requestId="removeUser" size="xs" variant="subtle" params={{uid: u.id}} errorMessage="Пользователь не удалён">✕</ActionButton>
    </Group>)}
    <Text size="xs" c="dimmed">Провайдеры, маршруты и расход — на доске «Сеть · Orbit»</Text>
  </Stack></ScrollArea>}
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
