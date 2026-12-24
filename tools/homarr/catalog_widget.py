"""Self-host catalog and the owner's manual KeenDNS workflow in Homarr v2."""


def action(path, params, confirmation=None, **fixed):
    req = dict(kind="action", path="/lab/catalog/" + path, method="POST", permission="full",
               invalidates=["state"], body={**{k: {"$param": k} for k in params.split()}, **fixed})
    if confirmation:
        req["confirmation"] = confirmation
    return req


REQUESTS = {
    "state": dict(path="/lab/catalog", permission="full", cacheSeconds=0),
    "plan": action("plan", "id port"),
    "install": action("install", "id port revision", "Загрузить образы и запустить приложение на указанном порту в домашней сети?", confirm=True),
    "draft": action("domain", "id port dns", "Сохранить имя как черновик и скрыть внешнюю ссылку?", active=False),
    "activate": action("domain", "id port dns", "Вы уже задали IP, порт и DNS в KeenDNS и проверили вход в приложение?", active=True),
}

TEMPLATE = """
<Stack gap="sm" h="100%" p="sm" style={{maxWidth:1340,margin:"0 auto"}}>
  <Group justify="space-between" gap="xs">
    <Group gap="xs">
      <Text fw={700} size="lg">Приложения</Text>
      {status.state?.ok ? <Badge color="teal" variant="light">{data.state.total} на сервере</Badge> : null}
    </Group>
    <Group gap="xs">
      <Anchor size="xs" href="https://self-host.fyi/apps" target="_blank">self-host.fyi ↗</Anchor>
      <RefreshButton label="Обновить" />
    </Group>
  </Group>
  {!status.state?.ok ? <Text size="sm" c="dimmed">{status.state?.loading ? "Загрузка каталога…" : "Служба каталога недоступна. Обновите доску."}</Text> : <Stack gap="xs" style={{flex:1,minHeight:0}}>
  <ScrollArea style={{flex:1,minHeight:0}} type="auto" offsetScrollbars>
    <Group gap="lg" align="flex-start">
    <Stack gap="sm" style={{flex:"3 1 520px",minWidth:0}}>
      <Group gap={6} justify="space-between">
        <Text fw={600} size="sm">Каталог · {data.state.count}</Text>
        <Text size="xs" c="dimmed">Для установки с доски · {data.state.available}</Text>
      </Group>
      <Select bind="app" searchable allowDeselect={false} defaultValue="homarr" data={data.state.choices ?? []}
        label="Поиск по названию или категории" placeholder="Например, Docmost" nothingFoundMessage="Нет совпадений" />
      {data.state.job ? <Paper p="xs" radius="md" withBorder>
        <Text size="sm" fw={600}>{data.state.job.id} · {data.state.job.message}</Text>
      </Paper> : null}
      {(data.state.apps ?? []).filter(a=>a.id===(inputs.app ?? "homarr")).map(a=>
        <Stack gap="sm" key="selected">
          <Paper withBorder p="sm" radius="md">
            <Stack gap="xs">
              <Group justify="space-between" gap="xs">
                <Group gap="xs">
                  <Text fw={700}>{a.name}</Text>
                  <Badge variant="light" color={a.mode==="installed"?"teal":a.mode==="manual"?"orange":"blue"}>
                    {a.mode==="installed"?(a.state==="running"?"Запущено":a.state):a.mode==="manual"?"Вручную":"Доступно"}
                  </Badge>
                </Group>
                {a.docs ? <Anchor size="sm" href={a.docs} target="_blank">Документация ↗</Anchor> : null}
              </Group>
              {a.description ? <Text size="sm">{a.description}</Text> : null}
              {a.mode==="manual" ? <Text size="sm" c="orange">Нужны дополнительные параметры, сетевые разрешения или отдельная настройка. Следуйте документации приложения.</Text> : null}
              {a.mode==="available" ? <Stack gap="xs">
                <Text size="xs" c="dimmed" style={{overflowWrap:"anywhere"}}>{a.image}</Text>
                <Group gap="xs" align="flex-end">
                  <NumberInput size="sm" w={145} label="Порт сервера" bind="port" resetKey={a.id} min={1024} max={65535} defaultValue={a.default} />
                  <ActionButton requestId="plan" variant="light" errorMessage="Проверьте порт и доступность Docker" params={{id:a.id,port:inputs.port ?? a.default}}>Проверить</ActionButton>
                </Group>
                {a.busy && (inputs.port ?? a.default)===a.default ? <Text size="sm" c="orange">Порт занят. Выберите другой.</Text> : null}
                {data.state.plan?.id===a.id && data.state.plan.port===(inputs.port ?? a.default) ? <Stack gap={6}>
                  <Text size="sm">Проверено · {a.name} · LAN {data.state.ip}:{data.state.plan.port} · подтверждение в течение 5 минут</Text>
                  {data.state.plan.warnings.map(w=><Text key={w} c="orange" size="sm">{w}</Text>)}
                  <ActionButton requestId="install" color="teal" params={{id:a.id,port:data.state.plan.port,revision:data.state.plan.revision}}>Установить {a.name}</ActionButton>
                </Stack> : null}
              </Stack> : null}
              {a.mode==="installed" && !a.port ? <Text size="sm" c="orange">Нет опубликованного порта в домашней сети. Проверьте запуск и привязку порта.</Text> : null}
            </Stack>
          </Paper>
          {a.mode!=="manual" ? <Paper withBorder p="sm" radius="md">
            <Stack gap="xs">
              <Group justify="space-between" gap="xs">
                <Text fw={700}>KeenDNS</Text>
                {a.url ? <Anchor href={a.url} target="_blank" size="sm">Открыть по домену ↗</Anchor> : <Badge variant="light" color="gray">Черновик</Badge>}
              </Group>
              {a.changed ? <Text size="sm" c="orange">Порт изменился или недоступен. Перепроверьте правило на роутере.</Text> : null}
              <Group gap="xl">
                <Group gap={6}><Text c="dimmed" size="sm">IP</Text><Code>{data.state.ip}</Code><CopyButton value={data.state.ip} /></Group>
                <Group gap={6}><Text c="dimmed" size="sm">{a.mode==="available"?"Планируемый порт":"Порт"}</Text>
                  <Code>{a.port ? a.portText : a.mode==="available" ? (inputs.port ?? a.default) : "—"}</Code>
                  {a.port ? <CopyButton value={a.portText} /> : null}
                </Group>
              </Group>
              <Group gap="xs" align="flex-end">
                <TextInput bind="dns" label="DNS-имя" resetKey={a.id+a.dns} defaultValue={a.dns} style={{flex:1,minWidth:190}} />
                <CopyButton value={inputs.dns ?? a.dns} />
              </Group>
              <Text c="dimmed" size="xs">{a.url ? "При смене порта или имени обновите правило на роутере." : "Защитите вход в приложение. Затем добавьте правило на роутере и проверьте домен."}</Text>
              <Group gap="xs">
                <ActionButton requestId="draft" variant="light" size="xs" errorMessage="Проверьте зону и уникальность имени" params={{id:a.id,port:a.port,dns:inputs.dns ?? a.dns}}>Сохранить черновик</ActionButton>
                {a.port && (!a.url || (inputs.dns ?? a.dns)!==a.dns) ? <ActionButton requestId="activate" size="xs" color="teal" params={{id:a.id,port:a.port,dns:inputs.dns ?? a.dns}}>Настроено в KeenDNS</ActionButton> : null}
              </Group>
            </Stack>
          </Paper> : null}
        </Stack>)}
      <Text size="xs" c="dimmed">Если копирование по HTTP заблокировано, выделите значение вручную или <Anchor size="xs" href="https://kesha.kesha6.netcraze.pro/boards/apps" target="_blank">откройте доску по HTTPS ↗</Anchor></Text>
    </Stack>
    <Stack gap="sm" style={{flex:"2 1 335px",minWidth:0}}>
      <Group justify="space-between" gap={4}>
        <Text size="sm" fw={600}>На сервере</Text>
        <Code>{data.state.ip}</Code>
      </Group>
      {(data.state.apps ?? []).filter(a=>a.mode==="installed").map(a=>
        <Paper key={a.id} withBorder p="sm" radius="md">
          <Stack gap={4}>
            <Group justify="space-between" gap={6}>
              <Group gap={8}>
                <Text fw={600} size="sm">{a.name}</Text>
                {a.port ? <Code>{a.portText}</Code> : null}
              </Group>
              <Badge size="xs" color={a.url?"teal":a.port?"orange":"gray"} variant="light">{a.url?"KeenDNS":a.port?"Черновик":"Нет порта"}</Badge>
            </Group>
            {a.url ? <Anchor href={a.url} target="_blank" size="sm">{a.dns} ↗</Anchor> : <Text size="sm" c="dimmed">{a.dns}</Text>}
          </Stack>
        </Paper>)}
    </Stack>
    </Group>
  </ScrollArea>
  </Stack>}
</Stack>
"""

MANIFEST = {
    "$schema": "homarr-custom-widget-v2",
    "name": "Приложения · self-host",
    "description": "Установка приложений и параметры ручного доступа через KeenDNS",
    "sources": {"default": {"name": "home-api", "baseUrl": "http://api:8080", "auth": "bearer"}},
    "requests": REQUESTS, "options": {}, "template": TEMPLATE.strip(),
}
