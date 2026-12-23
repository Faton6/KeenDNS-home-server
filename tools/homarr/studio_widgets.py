"""Private Homarr v2 widgets. The preview has no action or network call."""

from learning_widget import TEMPLATE as COURSE, REQUESTS as STUDY
from models_widget import TEMPLATE as MODELS_TEMPLATE, REQUESTS as MODELS_REQUESTS
from weekbackup_widget import TEMPLATE as WB_TEMPLATE, REQUESTS as WB_REQUESTS
from orbit_widget import TEMPLATE as ORBIT_TEMPLATE, REQUESTS as ORBIT_REQUESTS


def get(path):
    return {"path": path, "permission": "full", "cacheSeconds": 0}


def action(path, fields, confirm, invalidate="state", **fixed):
    return {
        "kind": "action",
        "path": path,
        "permission": "full",
        "method": "POST",
        "confirmation": confirm,
        "invalidates": [invalidate],
        "body": {**{k: {"$param": k} for k in fields.split()}, **fixed},
    }


STATE = get("/studio/state")
POST = "/studio/posts/{param:id}/"
READ = {
    "state": STATE,
    "more": {**STATE, "trigger": "manual", "query": {"page": {"$param": "page"}}},
    "save": action(POST + "save", "rev channel text", "Сохранить текст этого канала без публикации?"),
}
for op, message in (
    ("reject", "Перенести в архив?"),
    ("restore", "Вернуть на проверку?"),
    ("cancel", "Снять с отправки и вернуть на проверку?"),
):
    READ[op] = action(POST + "action", "rev", message, action=op)

FILTER = """book.posts.filter(p => p.section === (inputs.section ?? "research") &&
 (inputs.statusFilter === "all" || !inputs.statusFilter || p.state === inputs.statusFilter) &&
 (p.title + " " + p.source + " " + p.check + " " + p.variants.map(v => v.text).join(" ")).toLowerCase().includes((inputs.q ?? "").toLowerCase()))"""
EDITOR = """
<Stack gap={6}>
  <Group gap={6} wrap="nowrap">
    <Select size="xs" bind="statusFilter" defaultValue="all" w={142} allowDeselect={false}
      data={[{value:"all",label:"Все статусы"},{value:"review",label:"На проверке"},{value:"scheduled",label:"Запланировано"},{value:"unknown",label:"Нужна сверка"},{value:"posted",label:"Опубликовано"},{value:"rejected",label:"Отклонено"},{value:"test",label:"Репетиция"},{value:"exported",label:"Экспортировано"}]}/>
    <TextInput size="xs" bind="q" style={{flex:1}} placeholder="Найти материал"/>
  </Group>
  {FILTER.length === 0 ? <Text size="sm" c="dimmed">{inputs.q || (inputs.statusFilter && inputs.statusFilter !== "all") ? "Совпадений нет. Измените запрос или статус." : inputs.section === "media" ? "Нет активных подборок. Запросите фото и видео в разделе идей." : "В этом разделе пока нет материалов."}</Text> :
    <Stack gap={6}>
      {FILTER.length > 1 ? <Select bind="post" size="sm" placeholder="Выберите материал" data={FILTER.map(p => ({value:p.key,label:p.title}))} /> : null}
      {FILTER.filter(p => p.key === (FILTER.find(f => f.key === inputs.post)?.key ?? FILTER[0]?.key)).map(p =>
        <Stack gap={6} key={p.key}>
          <Group gap="xs" wrap="nowrap"><Text fw={700} size="md" style={{flex:1}}>{p.title}</Text><Badge variant="light">{p.label}</Badge></Group>
          {p.count ? <Text size="xs">Вложений · {p.count}</Text> : null}
          {p.due ? <Text size="xs">В плане · {Date.toLocaleString(p.due * 1000,"ru-RU","UTC")} UTC</Text> : null}
          <Group gap={4} justify="space-between">
            {p.kind === "research" ? <SegmentedControl bind="channel" size="xs" defaultValue="tg" data={p.variants.map(v => ({value:v.id,label:v.label}))}/> : <Badge>Instagram</Badge>}
            <Text size="xs" c="dimmed">№{p.id} · Версия {p.rev}</Text>
          </Group>
          {p.variants.filter(v => v.id === (p.kind === "media" ? "ig" : (inputs.channel ?? "tg"))).map(v =>
            <Stack gap={5} key={v.id}>
              <Group justify="space-between" gap={4}>
                <SegmentedControl size="xs" bind="mode" defaultValue="preview"
                 data={p.state === "review" && data.state.writes ? [{value:"preview",label:"Просмотр"},{value:"edit",label:"Правка"},{value:"check",label:"Проверка"}] : [{value:"preview",label:"Просмотр"},{value:"check",label:"Проверка"}]}/>
                <Text size="xs" c="dimmed">Без отправки</Text>
              </Group>
              {inputs.mode === "check" ? <Stack gap={4}>
                <Text size="sm" fw={600}>Перед выпуском</Text><Text size="sm">{p.check || "Уточните факты и право на публикацию."}</Text>
                {p.source ? <Text size="xs" c="blue">{p.source}</Text> : null}
                {p.next ? <Text size="sm">Дальше · {p.next}</Text> : null}
              </Stack> : inputs.mode === "edit" && p.state === "review" && data.state.writes ?
                <Stack gap={4}>
                  <Textarea bind="draft" resetKey={p.key + v.id} defaultValue={v.text} minRows={4} maxRows={9} autosize size="sm"/>
                  <Group gap={8}>
                    <ActionButton requestId="save" params={{id:p.id,rev:p.rev,channel:v.id,text:inputs.draft ?? v.text}}
                      size="xs" disabled={!(inputs.draft ?? v.text).trim() || (inputs.draft ?? v.text).length > v.limit}
                      errorMessage="Не сохранено. Проверьте версию и длину текста." successMessage="Черновик сохранён">Сохранить</ActionButton>
                    <Text size="xs">{(inputs.draft ?? v.text).length} / {v.limit} · ориентир {v.target}</Text>
                  </Group>
                  <Text size="xs" c="dimmed">Перед сменой канала или материала сохраните изменения.</Text>
                </Stack> :
                <Text size="sm" style={{whiteSpace:"pre-wrap",overflowWrap:"anywhere"}}>{v.text}</Text>}
            </Stack>)}
          {data.state.writes ? <Group gap="xs">
            {p.state === "review" ? <ActionButton requestId="reject" params={{id:p.id,rev:p.rev}} size="xs" variant="subtle" color="orange">В архив</ActionButton> : null}
            {p.state === "rejected" ? <ActionButton requestId="restore" params={{id:p.id,rev:p.rev}} size="xs">Вернуть на проверку</ActionButton> : null}
            {p.state === "scheduled" ? <ActionButton requestId="cancel" params={{id:p.id,rev:p.rev}} size="xs">Снять с отправки</ActionButton> : null}
          </Group> : null}
        </Stack>)}
    </Stack>}
</Stack>
""".replace("FILTER", FILTER)

OVERVIEW = """
<Stack h="100%" gap={6} p={4} style={{minWidth:0}}>
  <Group justify="space-between" gap={6} wrap="nowrap">
    <Text fw={700} size="md">Студия</Text>
    <SegmentedControl bind="section" size="xs" defaultValue="research"
      data={[{value:"research",label:"Исследования"},{value:"media",label:"Instagram"},{value:"archive",label:"Архив"}]}/>
    <RefreshButton />
  </Group>
  {!status.state?.ok ? <Text size="sm">{status.state?.loading ? "Загрузка…" : "Студия недоступна"}</Text> :
  <ScrollArea style={{flex:1,minHeight:0}} type="auto">
    {data.state.pages > 1 ? <Group gap={6}><Text size="xs">Поиск на странице</Text><Pagination size="xs" bind="page" defaultValue={1} total={data.state.pages}/></Group> : null}
    {(inputs.page ?? 1) === 1 ? [data.state].map(book => CONTENT) :
      <SubFetch requestId="more" trigger="manual" triggerContent={<Text>Открыть страницу {inputs.page}</Text>} triggerAriaLabel="Открыть страницу" params={{page:inputs.page}}>{book => CONTENT}</SubFetch>}
  </ScrollArea>}
</Stack>
""".replace("CONTENT", EDITOR)

QUEUE = {
    "slot": action(
        "/studio/slot",
        "kind day hour oldDay oldHour",
        "Изменить время подготовки? Сегодняшнее задание может начаться сразу.",
    ),
    "state": STATE,
    "inbox": get("/studio/ideas"),
    "remember": action("/studio/ideas", "kind note", "Сохранить только на домашнем сервере?", "inbox"),
    "archive": action("/studio/ideas/{param:id}/archive", "", "Убрать идею из активных?", "inbox"),
    "generate": action(
        "/studio/generate",
        "kind note",
        "Создать задание? Контур может вызвать настроенную модель и уведомления. Публикации не будет.",
    ),
    "retry": action(
        "/studio/retry", "id", "Повторить задание с исходными данными и настроенными подключениями?"
    ),
}
ACTIONS = """
<Stack h="100%" gap={6} p={4}>
  <Group justify="space-between" gap={6} wrap="nowrap">
    <Text size="md" fw={700}>Агент</Text>
    <SegmentedControl bind="area" defaultValue="ideas" size="xs" data={[{value:"ideas",label:"Идеи"},{value:"jobs",label:"Задания"},{value:"settings",label:"Подключения"}]}/>
    <RefreshButton />
  </Group>
  {!status.state?.ok ? <Text size="sm">{status.state?.loading ? "Загрузка…" : "Студия недоступна"}</Text> :
   <ScrollArea style={{flex:1,minHeight:0}} type="auto">
    {inputs.area === "settings" ? <Stack gap="xs">
      <Text fw={600} size="sm">Подготовка по расписанию · {data.state.zone}</Text>
      <Group gap="md"><Text size="sm">Исследования · {data.state.research}</Text><Text size="sm">Instagram · {data.state.media}</Text></Group>
      <Divider/>
      <Select size="xs" bind="scheduleKind" defaultValue="research" allowDeselect={false} data={[{value:"research",label:"Исследования"},{value:"media",label:"Instagram"}]}/>
      {[data.state.slots[inputs.scheduleKind ?? "research"]].map(slot => <Group gap={5} wrap="nowrap">
        <Select bind="day" resetKey={(inputs.scheduleKind ?? "research")+slot.join("-")} size="xs" style={{flex:1}} defaultValue={String(slot[0])} allowDeselect={false}
          data={["Выкл.","Пн","Вт","Ср","Чт","Пт","Сб","Вс"].map((label,i)=>({label:label,value:String(i)}))}/>
        <NumberInput bind="hour" resetKey={(inputs.scheduleKind ?? "research")+slot.join("-")} size="xs" w={74} min={0} max={23} defaultValue={slot[1]}/>
        <ActionButton requestId="slot" size="xs" params={{kind:inputs.scheduleKind ?? "research",day:inputs.day ?? String(slot[0]),hour:inputs.hour ?? slot[1],oldDay:slot[0],oldHour:slot[1]}}>Сохранить</ActionButton>
      </Group>)}
      {data.state.integrations.map(i => <Group key={i.name} justify="space-between"><Text size="sm">{i.name}</Text><Badge color={i.ready ? "teal" : "gray"} variant="light">{i.ready ? "Настроено" : "Нет настроек"}</Badge></Group>)}
      <Text size="xs" c="dimmed">Показано наличие настроек. Доступность сервисов проверяется отдельно.</Text>
    </Stack> : inputs.area === "jobs" ? <Stack gap="xs">
      {data.state.jobs.length === 0 ? <Text size="sm">Заданий пока нет.</Text> : null}
      {data.state.jobs.map(j => <Group key={j.id} gap={6} wrap="nowrap">
        <Stack gap={1} style={{flex:1}}><Text size="sm" fw={600}>{j.label} · №{j.id}</Text><Text size="sm" c={j.retry ? "orange" : "dimmed"}>{j.status}</Text></Stack>
        {j.retry && data.state.writes && (j.kind === "media" ? data.state.immich : data.state.hermes) ? <ActionButton size="xs" requestId="retry" variant="light" params={{id:j.id}}>Повторить</ActionButton> : null}
      </Group>)}
    </Stack> :
    <Stack gap={8}>
      <SegmentedControl bind="kind" defaultValue="paper" size="xs" data={[{value:"paper",label:"Статья"},{value:"project",label:"Проект"},{value:"win",label:"Достижение"},{value:"media",label:"Instagram"}]}/>
      {inputs.kind === "media" ? <Stack gap={6}><Text size="sm">Подобрать фото и видео из Immich для личного аккаунта. Оригиналы останутся без изменений.</Text>
        <ActionButton requestId="generate" disabled={!data.state.immich || !data.state.writes} size="sm" params={{kind:"media",note:""}}>Собрать варианты</ActionButton>
        <Text size="xs">Подготовка · {data.state.media} · {data.state.zone}</Text></Stack> :
       <Stack gap={6}>
        <Text size="sm">{inputs.kind === "project" ? "Какую задачу решили, что выбрали и как проверили?" : inputs.kind === "win" ? "Что произошло, каков ваш вклад и следующий шаг?" : "Ссылка на исследование или идея для практической проверки"}</Text>
        <Textarea size="sm" bind="note" defaultValue="" minRows={2} maxRows={5} autosize placeholder="Запишите идею…"/>
        <Group gap="xs">
          <ActionButton requestId="remember" size="xs" disabled={!data.state.writes || !(inputs.note ?? "").trim() || (inputs.note ?? "").length > 1800} params={{kind:inputs.kind ?? "paper",note:inputs.note ?? ""}} successMessage="Идея сохранена">Сохранить идею</ActionButton>
          <Text size="xs" c="dimmed">{(inputs.note ?? "").length} / 1800</Text>
        </Group>
        <Text size="xs" c="dimmed">{data.state.hermes ? "Выберите сохранённую идею для подготовки черновика." : "Hermes не настроен. Идеи сохраняются локально."}</Text>
       </Stack>}
      <Divider/>
      {!status.inbox?.ok ? <Text size="sm">Входящие недоступны</Text> :
       data.inbox.ideas.length === 0 ? <Text size="sm" c="dimmed">Сохранённых идей пока нет.</Text> :
       data.inbox.ideas.map(i => <Stack gap={2} key={i.id}>
        <Text size="xs" fw={600}>{i.label} · {i.created.slice(0,10)}{i.archived ? " · Архив" : ""}</Text>
        <Text size="sm" style={{overflowWrap:"anywhere"}}>{i.note}</Text>
        {!i.archived && data.state.writes ? <Group gap={4}>
          {data.state.hermes ? <ActionButton size="xs" requestId="generate" params={{kind:i.kind,note:i.note}}>Подготовить</ActionButton> : null}
          <ActionButton size="xs" requestId="archive" variant="subtle" params={{id:i.id}}>В архив идей</ActionButton>
        </Group> : null}
       </Stack>)}
    </Stack>}
   </ScrollArea>}
</Stack>
"""
LAB_TEMPLATE = """
<Stack gap={4} p={6}>
  <Group justify="space-between" gap={4} wrap="nowrap">
    <Text fw={700} size="sm">AI Lab · Hermes</Text>
    <RefreshButton size="xs" />
  </Group>
  {!status.status?.ok ? <Text size="xs" c={status.status?.loading ? "dimmed" : "red"}>{status.status?.loading ? "Загрузка…" : "lab-bridge недоступен"}</Text> : <Stack gap={4}>
    <Group gap={4} wrap="nowrap">
      <Badge size="xs" color={data.status.unit.active === "active" ? "teal" : "red"} variant="light">{data.status.unit.active} · {data.status.unit.sub}</Badge>
      <Text size="xs">PID {data.status.unit.pid || "—"} · {data.status.unit.uptime} · v{data.status.version}</Text>
    </Group>
    <Group gap={4}>
      {(data.status.profiles ?? []).map(name => <Badge key={name} size="xs" variant="outline">{name}</Badge>)}
      <Text size="xs" c="dimmed">агентов {data.status.agents}</Text>
    </Group>
    <Group gap={4}>
      <ActionButton requestId="restart" size="xs" variant="light">Перезапустить</ActionButton>
      <ActionButton requestId="stop" size="xs" variant="subtle">Стоп</ActionButton>
      <ActionButton requestId="start" size="xs" variant="subtle">Старт</ActionButton>
      <SubFetch requestId="logs" trigger="manual" params={{tail: 100}} triggerContent={<Text size="xs">Журнал</Text>} triggerAriaLabel="Показать журнал">
        {log => <ScrollArea h={110} type="auto"><Stack gap={0}>{(log.lines ?? []).map((line, i) => <Text key={i} size="xs" style={{overflowWrap:"anywhere"}}>{line}</Text>)}</Stack></ScrollArea>}
      </SubFetch>
    </Group>
  </Stack>}
</Stack>
"""

LAB_REQUESTS = {
    "status": {"path": "/lab/hermes/status", "permission": "full", "cacheSeconds": 0},
    "logs": {
        "path": "/lab/hermes/logs",
        "permission": "full",
        "cacheSeconds": 0,
        "trigger": "manual",
        "query": {"tail": {"$param": "tail"}},
    },
    "restart": {
        "kind": "action",
        "permission": "full",
        "method": "POST",
        "path": "/lab/hermes/restart",
        "confirmation": "Перезапустить Hermes? Активные ответы прервутся.",
        "invalidates": ["status", "logs"],
        "body": {},
    },
    "stop": {
        "kind": "action",
        "permission": "full",
        "method": "POST",
        "path": "/lab/hermes/stop",
        "confirmation": "Остановить Hermes? Чат и Telegram перестанут отвечать.",
        "invalidates": ["status", "logs"],
        "body": {},
    },
    "start": {
        "kind": "action",
        "permission": "full",
        "method": "POST",
        "path": "/lab/hermes/start",
        "confirmation": "Запустить Hermes?",
        "invalidates": ["status", "logs"],
        "body": {},
    },
}

WIDGETS = [
    ("Студия · Контур", OVERVIEW, READ),
    ("Студия · Материал и задания", ACTIONS, QUEUE),
    ("Студия · viblearn", COURSE, STUDY),
    ("AI Lab · Hermes", LAB_TEMPLATE, LAB_REQUESTS),
    ("AI Lab · OmniRoute", MODELS_TEMPLATE, MODELS_REQUESTS),
    ("Обслуживание · Копии", WB_TEMPLATE, WB_REQUESTS),
    ("Сеть · Подписки", ORBIT_TEMPLATE, ORBIT_REQUESTS),
]
