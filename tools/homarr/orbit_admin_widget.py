"""Orbit · full management widget (native Homarr Custom Widget v2, no iframe)."""

from orbit_widget import ISSUE_FORM, ISSUE_REQUEST, REFRESH_REQUEST


def act(path, fields, confirm, invalidate="state", **fixed):
    return {
        "kind": "action",
        "path": path,
        "permission": "full",
        "method": "POST",
        "confirmation": confirm,
        "invalidates": [invalidate],
        "body": {**{k: {"$param": k} for k in fields.split()}, **fixed},
    }


REQUESTS = {
    "state": {"path": "/lab/orbit/state", "permission": "full", "cacheSeconds": 0},
    "userAdd": ISSUE_REQUEST,
    "catalogRefresh": REFRESH_REQUEST,
    "userRotate": act("/lab/orbit/users/{param:uid}/rotate", "", "Выпустить новый токен? Старая ссылка перестанет обновляться."),
    "userRemove": act("/lab/orbit/users/{param:uid}/remove", "", "Удалить пользователя и его расход?"),
    "userEndpoint": act("/lab/orbit/users/{param:uid}/endpoint", "trusted_ref", "Заменить доверенный выход для выбранного пользователя?"),
    "providerAdd": act("/lab/orbit/providers", "name data mode priority cap", "Добавить провайдера? Источник загрузится сразу."),
    "providerEdit": act("/lab/orbit/providers/{param:pid}/edit", "priority cap", "Изменить приоритет и лимит провайдера?"),
    "providerRefresh": act("/lab/orbit/providers/{param:pid}/refresh", "", "Обновить узлы провайдера из источника?"),
    "providerReset": act("/lab/orbit/providers/{param:pid}/reset", "", "Сбросить расход провайдера?"),
    "providerRemove": act("/lab/orbit/providers/{param:pid}/remove", "", "Удалить провайдера?"),
    "rulesSave": act("/lab/orbit/rules", "services domains modern", "Сохранить маршруты и режим Xray?"),
    "usageSave": act("/lab/orbit/usage", "uid pid amount", "Записать значение расхода?"),
}

TEMPLATE = """
<Stack gap={4} p={6} h="100%">
  <Group justify="space-between" gap={4}>
    <Text fw={700} size="sm">Orbit · Управление</Text>
    <SegmentedControl bind="area" size="xs" defaultValue="users" data={[{value:"users",label:"Подписки"},{value:"providers",label:"Провайдеры"},{value:"rules",label:"Маршруты"},{value:"usage",label:"Расход"}]} />
    <RefreshButton size="xs" />
  </Group>
  {!status.state?.ok ? <Text size="xs" c={status.state?.loading ? "dimmed" : "red"}>{status.state?.loading ? "Загрузка…" : "Orbit недоступен"}</Text> : <ScrollArea style={{flex:1,minHeight:0}} type="auto"><Stack gap={4}>
    {inputs.area === "providers" ? <Stack gap={4}>
      {(data.state.providers ?? []).map(p => <Group key={p.id} gap={4} wrap="nowrap">
        <Text size="xs" fw={600}>#{p.id} {p.name}</Text>
        <Text size="xs" truncate style={{flex:1}}>приоритет {p.priority} · лимит {p.cap ?? 0} ГиБ · узлы {p.counts?.home ?? 0}/{p.counts?.lte ?? 0}{p.failed ? " · ИСТОЧНИК НЕДОСТУПЕН" : ""}</Text>
        <ActionButton requestId="providerRefresh" size="xs" variant="subtle" params={{pid: p.id}}>↻</ActionButton>
        <ActionButton requestId="providerEdit" size="xs" variant="subtle" params={{pid: p.id, priority: inputs.pprio ?? 1, cap: inputs.pcap ?? 0}}>✎</ActionButton>
        <ActionButton requestId="providerReset" size="xs" variant="subtle" params={{pid: p.id}}>0</ActionButton>
        <ActionButton requestId="providerRemove" size="xs" variant="subtle" params={{pid: p.id}}>✕</ActionButton>
      </Group>)}
      <Group gap={4} wrap="nowrap">
        <TextInput bind="pname" size="xs" w={90} placeholder="Имя" />
        <NumberInput bind="pprio" size="xs" w={64} min={1} max={999} defaultValue={1} />
        <NumberInput bind="pcap" size="xs" w={80} min={0} defaultValue={0} />
        <Select bind="pmode" size="xs" w={100} defaultValue="auto" data={[{value:"auto",label:"auto"},{value:"both",label:"both"},{value:"home",label:"home"},{value:"lte",label:"lte"}]} />
      </Group>
      <Group gap={4} wrap="nowrap">
        <Textarea bind="psource" size="xs" style={{flex:1}} placeholder="https-подписка или VLESS-ссылки" autosize minRows={1} maxRows={2} />
        <ActionButton requestId="providerAdd" size="xs" params={{name: inputs.pname ?? "", data: inputs.psource ?? "", mode: inputs.pmode ?? "auto", priority: inputs.pprio ?? 1, cap: inputs.pcap ?? 0}}>Добавить</ActionButton>
      </Group>
    </Stack> : inputs.area === "rules" ? <Stack gap={4}>
      <TextInput bind="rsvc" size="xs" defaultValue={(data.state.enabled ?? []).join(",")} placeholder="telegram,instagram,youtube" />
      <Text size="xs" c="dimmed">Сервисы: telegram, instagram, youtube, discord, openai (через запятую)</Text>
      <Textarea bind="rdom" size="xs" defaultValue={(data.state.domains ?? []).join(", ")} placeholder="свои домены через запятую" autosize minRows={1} maxRows={2} />
      <Group gap={4} wrap="nowrap">
        <Select bind="rmodern" size="xs" w={150} defaultValue={data.state.modern ? "1" : "0"} data={[{value:"0",label:"vnext"},{value:"1",label:"modern Xray"}]} />
        <ActionButton requestId="rulesSave" size="xs" params={{services: inputs.rsvc ?? "", domains: inputs.rdom ?? "", modern: inputs.rmodern ?? "0"}}>Сохранить</ActionButton>
      </Group>
    </Stack> : inputs.area === "usage" ? <Stack gap={4}>
      {(data.state.providers ?? []).map(p => <Group key={p.id} gap={6} wrap="nowrap">
        <Text size="xs" fw={600}>#{p.id} {p.name}</Text>
        {(data.state.users ?? []).map(u => <Text key={u.id} size="xs" c="dimmed">#{u.id} {u.name}: {(u.usage ?? {})[p.id] ?? 0} ГиБ</Text>)}
      </Group>)}
      <Group gap={4} wrap="nowrap">
        <NumberInput bind="uUid" size="xs" w={70} min={1} placeholder="uid" />
        <NumberInput bind="uPid" size="xs" w={70} min={1} placeholder="pid" />
        <NumberInput bind="uAmt" size="xs" w={90} min={0} step={0.1} defaultValue={0} />
        <ActionButton requestId="usageSave" size="xs" params={{uid: inputs.uUid ?? 0, pid: inputs.uPid ?? 0, amount: inputs.uAmt ?? 0}}>Сохранить расход</ActionButton>
      </Group>
    </Stack> : <Stack gap={4}>
      <Paper withBorder radius="md" p="sm">__ISSUE_FORM__</Paper>
      <Text fw={600} size="sm">Подписки · {(data.state.users ?? []).length}</Text>
      {(data.state.users ?? []).map(u => <Group key={u.id} gap={6}>
        <Text size="xs" fw={600}>#{u.id} {u.name}</Text>
        <Text size="xs" c="dimmed">{u.trusted_name ?? u.host}</Text>
        <Text size="xs" style={{flex:"1 1 190px",overflowWrap:"anywhere"}}>{u.link}</Text>
        <CopyButton value={u.link} />
        <ActionButton requestId="userRotate" size="xs" variant="subtle" params={{uid: u.id}}>↻</ActionButton>
        <ActionButton requestId="userRemove" size="xs" variant="subtle" params={{uid: u.id}}>✕</ActionButton>
      </Group>)}
      {(data.state.users ?? []).length && (data.state.trusted?.accounts ?? []).some(a=>!a.uid) ? <Paper withBorder radius="md" p="sm">
        <Stack gap={6}>
          <Text size="sm" fw={600}>Заменить профиль существующей подписки</Text>
          <Select bind="newRef" searchable size="xs" placeholder="Новый профиль VPN"
            data={data.state.trusted.accounts.filter(a=>!a.uid).map(a=>({value:a.ref,label:a.name}))} />
          {data.state.trusted.accounts.some(a=>!a.uid && a.ref===inputs.newRef) ? <Group gap={4}>
            {(data.state.users ?? []).map(u => <ActionButton key={u.id} requestId="userEndpoint" size="xs" variant="light" params={{uid:u.id,trusted_ref:inputs.newRef}}>Заменить для {u.name}</ActionButton>)}
          </Group> : null}
        </Stack>
      </Paper> : null}
    </Stack>}
  </Stack></ScrollArea>}
</Stack>
""".replace("__ISSUE_FORM__", ISSUE_FORM.replace("__ISSUE_ACTION__", "userAdd"))
