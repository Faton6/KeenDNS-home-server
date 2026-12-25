"""Private Homarr v2 widgets. The preview has no action or network call."""

from learning_widget import TEMPLATE as COURSE, REQUESTS as STUDY
from models_widget import TEMPLATE as MODELS_TEMPLATE, REQUESTS as MODELS_REQUESTS
from weekbackup_widget import TEMPLATE as WB_TEMPLATE, REQUESTS as WB_REQUESTS
from orbit_widget import TEMPLATE as ORBIT_TEMPLATE, REQUESTS as ORBIT_REQUESTS
from updates_widget import TEMPLATE as UPD_TEMPLATE, REQUESTS as UPD_REQUESTS
from modules_widget import TEMPLATE as MOD_TEMPLATE, REQUESTS as MOD_REQUESTS
from network_widget import TEMPLATE as NET_TEMPLATE, REQUESTS as NET_REQUESTS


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


def paged(path, fields):
    return {**get(path), "trigger":"manual", "query":{k:{"$param":k} for k in fields.split()}}


STATE = {**get("/studio/state"),"query":{"section":"summary"}}
POST = "/studio/posts/{param:id}/"
READ = {
    "state": paged("/studio/state","section q status page"),
    "save": action(POST + "save", "rev channel text", "Сохранить текст этого канала без публикации?"),
}
for op, message in (
    ("reject", "Перенести в архив?"),
    ("restore", "Вернуть на проверку?"),
    ("cancel", "Снять с отправки и вернуть на проверку?"),
):
    READ[op] = action(POST + "action", "rev", message, action=op)

# Selection uses a stable ID. A single bound draft stays mounted throughout editing.
# While editing, pin the query and channel so navigation cannot reset the draft.
OVERVIEW = """
<Stack h="100%" gap={6} p={4} style={{minWidth:0}}>
  <Group gap={6} justify="space-between">
    <Text fw={700} size="md">Студия</Text>
    <SegmentedControl bind="section" disabled={inputs.mode==="edit"} defaultValue="research" size="sm"
      data={[{value:"research",label:"Исследования"},{value:"media",label:"Instagram"},{value:"archive",label:"Архив"}]}/>
    {inputs.mode!=="edit" ? <RefreshButton label="Обновить материалы"/> : null}
  </Group>
  <Group gap={6} wrap="nowrap" style={{display:inputs.mode==="edit"?"none":"flex"}}>
    <Select size="sm" bind="statusFilter" resetKey={inputs.section ?? "research"} defaultValue="all" w={142} allowDeselect={false}
      data={inputs.section==="archive" ? [{value:"all",label:"Все статусы"},{value:"posted",label:"Опубликовано"},{value:"rejected",label:"Отложено"},{value:"test",label:"Репетиция"},{value:"checked",label:"Проверено"},{value:"exported",label:"Выгружено"}] :
        [{value:"all",label:"Все статусы"},{value:"review",label:"На проверке"},{value:"scheduled",label:"В плане"},{value:"sending",label:"Отправка"},{value:"unknown",label:"Нужна сверка"}]}/>
    <TextInput size="sm" bind="q" maxLength={180} style={{flex:1,minWidth:0}} placeholder="Найти в разделе" aria-label="Найти материал"/>
  </Group>
  <Pagination size="sm" siblings={0} bind="page" defaultValue={1} total={data.state?.pages ?? inputs.page ?? 1}
    style={{display:(data.state?.pages ?? 1)>1 && inputs.mode!=="edit"?"flex":"none"}}
    resetKey={(inputs.section ?? "research")+"|"+(inputs.q ?? "")+"|"+(inputs.statusFilter ?? "all")}/>
  <SubFetch requestId="state" params={{section:inputs.section ?? "research",q:inputs.q ?? "",status:inputs.statusFilter ?? "all",page:inputs.page ?? 1}}
    loadingLabel="Ищем материалы…" errorMessage="Не удалось загрузить материалы">
    {book => <Stack gap={6} style={{flex:1,minHeight:0}}>
      {!book.posts.length ? <Text size="sm" c="dimmed">{inputs.q || (inputs.statusFilter && inputs.statusFilter!=="all") ? "Совпадений нет. Измените запрос или статус." : "В этом разделе пока нет материалов."}</Text> :
       <Stack gap={6} style={{flex:1,minHeight:0}}>
        <Select size="sm" bind="post" placeholder="Выберите материал" defaultValue={book.posts[0].key} allowDeselect={false} aria-label="Материал"
          disabled={inputs.mode==="edit"} resetKey={(inputs.section ?? "research")+"|"+book.page+"|"+(inputs.q ?? "")+"|"+(inputs.statusFilter ?? "all")}
          data={book.posts.map(p=>({value:p.key,label:"№"+p.id+" · "+p.title}))}/>
        {inputs.post && !book.posts.find(p=>p.key===inputs.post) ? <Text size="sm">Материал больше не в списке. Выберите другой.</Text> : null}
        {book.posts.filter(p=>p.key===(inputs.post ?? book.posts[0].key)).map(p=>
          <Stack key={p.key} gap={6} style={{flex:1,minHeight:0}}>
            <Group gap={6} justify="space-between">
              {p.kind==="research" ? <SegmentedControl disabled={inputs.mode==="edit"} bind="channel" size="sm" defaultValue="tg"
                 data={p.variants.map(v=>({value:v.id,label:v.label}))}/> : <Badge>Instagram · {p.count} медиа</Badge>}
              <Badge variant="light">{p.label}</Badge>
            </Group>
            {p.variants.filter(v=>v.id===(p.kind==="media"?"ig":(inputs.channel ?? "tg"))).map(v=>
             <Stack key={v.id} gap={6} style={{flex:1,minHeight:0}}>
              <Group gap={6} justify="space-between">
                <SegmentedControl bind="mode" size="sm" defaultValue="preview"
                  disabled={p.state==="review" && book.writes && inputs.mode==="edit" && inputs.draft!=null && inputs.draft.trim()!==v.text && !inputs.discard}
                  data={p.state==="review" && book.writes ? [{value:"preview",label:"Просмотр"},{value:"edit",label:"Правка"},{value:"check",label:"Проверка"}] : [{value:"preview",label:"Просмотр"},{value:"check",label:"Проверка"}]}/>
                {book.publicUrl ? <Anchor size="sm" href={book.publicUrl+"/#post-"+p.id} target="_blank">{p.count?"Проверить медиа ↗":"В Контур ↗"}</Anchor> : null}
              </Group>
              {inputs.mode==="edit" && p.state==="review" && book.writes ?
               <Stack gap={5} style={{flex:1,minHeight:0,overflowY:"auto"}}>
                <NumberInput bind="baseRev" defaultValue={p.rev} disabled style={{display:"none"}}/>
                <Checkbox bind="previewDraft" label="Просмотр текущей правки"/>
                <Textarea bind="draft" defaultValue={v.text} aria-label={v.label} rows={5} size="sm"
                  style={{display:inputs.previewDraft?"none":"block"}}/>
                {inputs.previewDraft ? <Text size="md" style={{whiteSpace:"pre-wrap",overflowWrap:"anywhere",maxWidth:"76ch"}}>{inputs.draft ?? v.text}</Text> : null}
                <Group gap={8}>
                  <ActionButton requestId="save" params={{id:p.id,rev:p.rev,channel:v.id,text:inputs.draft ?? v.text}}
                    size="sm" disabled={!(inputs.draft ?? "").trim() || (inputs.draft ?? "").trim()===v.text || (inputs.draft ?? "").length>v.limit || ((inputs.baseRev ?? p.rev)!==p.rev && data.save?.revision!==p.key+"-"+p.rev)}
                    errorMessage="Не сохранено. Скопируйте правки перед обновлением версии." successMessage="Черновик сохранён">Сохранить</ActionButton>
                  <Text size="sm">{(inputs.draft ?? v.text).length} / {v.limit}</Text>
                  {inputs.draft!=null && inputs.draft.trim()!==v.text ? <Badge color="orange">Не сохранено</Badge> : null}
                  {inputs.draft!=null && inputs.draft.trim()!==v.text ?
                    <Checkbox bind="discard" resetKey={inputs.draft ?? ""} label="Разрешить выход без сохранения"/> : null}
                </Group>
                {((inputs.baseRev ?? p.rev)!==p.rev && data.save?.revision!==p.key+"-"+p.rev) ? <Text size="sm">Версия изменилась. Скопируйте правки и откройте актуальный материал.</Text> : null}
               </Stack> :
               <ScrollArea style={{flex:1,minHeight:0}} type="auto">
                <Stack gap="sm" style={{maxWidth:"76ch"}}>
                 {p.due ? <Text size="sm">В плане · {Date.toLocaleString(p.due*1000,"ru-RU","UTC")} UTC</Text> : null}
                 {p.count && !book.publicUrl ? <Text size="sm">Проверить файлы и обложку можно в Контуре · №{p.id}</Text> : null}
                 {inputs.mode==="check" ? <Stack gap={6}>
                    <Text size="sm">{p.check || "Уточните факты и право на публикацию."}</Text>
                    {p.sourceLink ? <Anchor href={p.sourceLink} target="_blank">Первоисточник ↗</Anchor> : <Text size="sm">{p.source}</Text>}
                    {p.next ? <Text size="sm">Дальше · {p.next}</Text> : null}
                 </Stack> : <Text size="md" style={{whiteSpace:"pre-wrap",overflowWrap:"anywhere"}}>{v.text}</Text>}
                 {book.writes ? <Group gap="xs">
                  {p.state==="review" ? <ActionButton requestId="reject" params={{id:p.id,rev:p.rev}} size="sm" variant="subtle">В архив</ActionButton> : null}
                  {p.state==="rejected" ? <ActionButton requestId="restore" params={{id:p.id,rev:p.rev}} size="sm">Вернуть на проверку</ActionButton> : null}
                  {p.state==="scheduled" ? <ActionButton requestId="cancel" params={{id:p.id,rev:p.rev}} size="sm">Снять с отправки</ActionButton> : null}
                 </Group> : null}
                </Stack>
               </ScrollArea>}
             </Stack>)}
          </Stack>)}
       </Stack>}
    </Stack>}
  </SubFetch>
</Stack>
"""

QUEUE = {
    "slot": action(
        "/studio/slot",
        "kind day hour oldDay oldHour",
        "Изменить время подготовки? Сегодняшнее задание может начаться сразу.",
    ),
    "state": STATE,
    "inbox": paged("/studio/ideas","page view"),
    "remember": action("/studio/ideas", "kind note", "Сохранить только на домашнем сервере?", "inbox"),
    "archive": action("/studio/ideas/{param:id}/archive", "", "Убрать идею из активных?", "inbox"),
    "generate": action(
        "/studio/generate",
        "kind note",
        "Создать задание? Контур может вызвать настроенную модель и уведомления. Публикации не будет.",
    ),
    "retry": action(
        "/studio/retry", "id", "Запустить новое задание? Для Instagram будет выполнен новый подбор по библиотеке."
    ),
}
ACTIONS = """
<Stack h="100%" gap={6} p={4}>
  <Group justify="space-between" gap={6}>
    <Text size="md" fw={700}>Агент</Text>
    <SegmentedControl bind="area" defaultValue="ideas" size="sm" data={[{value:"ideas",label:"Идеи"},{value:"jobs",label:"Задания"},{value:"settings",label:"Подключения"}]}/>
    <RefreshButton />
  </Group>
  {!status.state?.ok ? <Text size="sm">{status.state?.loading ? "Загрузка…" : "Студия недоступна"}</Text> :
   <ScrollArea style={{flex:1,minHeight:0}} type="auto">
    {inputs.area === "settings" ? <Stack gap="xs">
      <Text fw={600} size="sm">Подготовка по расписанию · {data.state.zone}</Text>
      <Group gap="md"><Text size="sm">Исследования · {data.state.research}</Text><Text size="sm">Instagram · {data.state.media}</Text></Group>
      <Divider/>
      {data.state.writes ? <Stack gap={6}>
      <Select size="sm" bind="scheduleKind" defaultValue="research" allowDeselect={false} data={[{value:"research",label:"Исследования"},{value:"media",label:"Instagram"}]}/>
      {[data.state.slots[inputs.scheduleKind ?? "research"]].map(slot => <Group gap={5} wrap="nowrap">
        <Select bind="day" resetKey={(inputs.scheduleKind ?? "research")+slot.join("-")} size="xs" style={{flex:1}} defaultValue={String(slot[0])} allowDeselect={false}
          data={["Выкл.","Пн","Вт","Ср","Чт","Пт","Сб","Вс"].map((label,i)=>({label:label,value:String(i)}))}/>
        <NumberInput bind="hour" resetKey={(inputs.scheduleKind ?? "research")+slot.join("-")} size="xs" w={74} min={0} max={23} defaultValue={slot[1]}/>
        <ActionButton requestId="slot" size="xs" params={{kind:inputs.scheduleKind ?? "research",day:inputs.day ?? String(slot[0]),hour:inputs.hour ?? slot[1],oldDay:slot[0],oldHour:slot[1]}}>Сохранить</ActionButton>
      </Group>)}
      </Stack> : <Text size="sm">Только просмотр · изменение расписания отключено</Text>}
      {data.state.integrations.map(i => <Group key={i.name} justify="space-between"><Text size="sm">{i.name}</Text><Badge color={i.ready ? "teal" : "gray"} variant="light">{i.ready ? "Настроено" : "Нет настроек"}</Badge></Group>)}
      <Text size="xs" c="dimmed">Показано наличие настроек. Доступность сервисов проверяется отдельно.</Text>
    </Stack> : inputs.area === "jobs" ? <Stack gap="xs">
      {data.state.jobs.length === 0 ? <Text size="sm">Заданий пока нет.</Text> : null}
      {data.state.jobs.map(j => <Group key={j.id} gap={6} wrap="nowrap">
        <Stack gap={1} style={{flex:1}}><Text size="sm" fw={600}>{j.label} · №{j.id}</Text><Text size="sm" c={j.retry ? "orange" : "dimmed"}>{j.status}</Text></Stack>
        {j.retry && data.state.writes && (j.kind === "media" ? data.state.immich : data.state.hermes) ? <ActionButton size="xs" requestId="retry" variant="light" params={{id:j.id}}>{j.kind==="media"?"Собрать заново":"Повторить"}</ActionButton> : null}
      </Group>)}
    </Stack> :
    <Stack gap={8}>
      <SegmentedControl bind="kind" defaultValue="paper" size="sm" style={{maxWidth:"100%",overflowX:"auto"}} data={[{value:"paper",label:"Статья"},{value:"project",label:"Проект"},{value:"win",label:"Достижение"},{value:"media",label:"Instagram"}]}/>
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
        <Text size="xs" c="dimmed">{data.state.hermes ? "Выберите сохранённую идею для подготовки черновика." : "Студия не подключена к Hermes Gateway. Идеи сохраняются локально."}</Text>
       </Stack>}
      <Divider/>
      <SegmentedControl bind="ideaView" size="sm" defaultValue="active" data={[{value:"active",label:"Активные"},{value:"archive",label:"Архив идей"}]}/>
      {data.remember ? <Text size="sm">№{data.remember.id} · {data.remember.result==="restored"?"Возвращено из архива":data.remember.result==="existing"?"Уже сохранено":"Сохранено"}</Text> : null}
      <Pagination bind="ideaPage" defaultValue={1} total={data.inbox?.pages ?? inputs.ideaPage ?? 1} resetKey={inputs.ideaView ?? "active"}
        size="sm" siblings={0} style={{display:(data.inbox?.pages ?? 1)>1?"flex":"none"}}/>
      <SubFetch requestId="inbox" params={{page:inputs.ideaPage ?? 1,view:inputs.ideaView ?? "active"}} loadingLabel="Загрузка идей…" errorMessage="Не удалось загрузить идеи">
       {inbox => <Stack gap="sm">{!inbox.ideas.length ? <Text size="sm" c="dimmed">В этом списке пока нет идей.</Text> :
       inbox.ideas.map(i => <Stack gap={2} key={i.id}>
        <Text size="xs" fw={600}>{i.label} · {i.created.slice(0,10)}{i.archived ? " · Архив" : ""}</Text>
        <Text size="sm" style={{overflowWrap:"anywhere"}}>{i.note}</Text>
        {!i.archived && data.state.writes ? <Group gap={4}>
          {data.state.hermes ? <ActionButton size="xs" requestId="generate" params={{kind:i.kind,note:i.note}}>Подготовить</ActionButton> : null}
          <ActionButton size="xs" requestId="archive" variant="subtle" params={{id:i.id}}>В архив идей</ActionButton>
        </Group> : null}
        {i.archived && data.state.writes ? <ActionButton requestId="remember" params={{kind:i.kind,note:i.note}}>Восстановить</ActionButton> : null}
       </Stack>)}</Stack>}
      </SubFetch>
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
    ("Обслуживание · Обновления", UPD_TEMPLATE, UPD_REQUESTS),
    ("AI Lab · Модули", MOD_TEMPLATE, MOD_REQUESTS),
    ("Сеть · Wi-Fi", NET_TEMPLATE, NET_REQUESTS),
]
