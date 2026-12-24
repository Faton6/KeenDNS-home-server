"""viblearn · Homarr Custom Widget v2."""

_READ = {"kind": "query", "method": "GET", "permission": "full", "cacheSeconds": 0}
REQUESTS = {
    "quiz": {**_READ, "trigger": "manual", "path": "/studio/courses/{param:cid}/lessons/{param:idx}/quiz"},
    "answer": {
        "kind": "action",
        "permission": "full",
        "method": "POST",
        "path": "/studio/courses/{param:cid}/lessons/{param:idx}/answer",
        "body": {k: {"$param": k} for k in ("turn", "index", "answer")},
        "invalidates": ["catalog", "quiz", "lesson"],
    },
    "catalog": {**_READ, "trigger": "load", "path": "/studio/courses"},
    "page": {
        **_READ,
        "trigger": "manual",
        "path": "/studio/courses",
        "query": {"page": {"$param": "page"}},
    },
    "lesson": {**_READ, "trigger": "manual", "path": "/studio/courses/{param:cid}/lessons/{param:idx}"},
}

_COURSES = """
<Accordion key={inputs.page ?? 1} defaultValue={String(book.courses[0]?.id)} variant="default">
  {book.courses.map(course => (
    <Accordion.Item key={course.id} value={String(course.id)}>
      <Accordion.Control py={0}>
        <Text size="sm" fw={600}>{course.title}</Text>
        <Text size="xs" c="dimmed">
          {course.archived ? "Архив · " : ""}Пройдено {course.done} из {course.total}
          {course.status === "failed" ? " · Ошибка подготовки" : course.status === "queued" ? " · В очереди" : course.status === "running" ? " · Готовится" : ""}
        </Text>
      </Accordion.Control>
      <Accordion.Panel>
        <Stack gap="xs">
          {course.lessons.map(unit => (
            <Box key={unit.idx}>
              <Text size="xs" c="dimmed">
                Урок {unit.idx + 1} · {unit.ready ? unit.answered ? "Ответов " + unit.answered + "/4" : unit.review ? "Пора повторить" : unit.passed ? "Пройден" : "Новый" : "В подготовке"}
                {unit.attempts ? " · Попыток " + unit.attempts : ""}{unit.due ? " · Повтор " + unit.due : ""}
              </Text>
              {unit.ready ? (
                <SubFetch requestId="lesson" trigger="manual" params={{ cid: course.id, idx: unit.idx }}
                  loadingLabel="Загружаем урок" errorMessage="Не удалось загрузить урок."
                  triggerAriaLabel={"Читать урок " + unit.title}
                  triggerContent={<Text size="sm" fw={600} c="blue">{unit.title} →</Text>}>
                  {(lesson) => (
                    <Stack gap={2}>
                      <Text size="sm" fw={600}>{unit.title}</Text>
  {data.answer && data.answer.cid===course.id && data.answer.idx===unit.idx ? <Text size="xs" c={data.answer.ok ? "teal" : "orange"}>{data.answer.ok ? "Верно. " : "Правильный ответ · " + data.answer.correct + ". "}{data.answer.why}{data.answer.due ? " Итог " + data.answer.score + "/4 · повтор " + data.answer.due : ""}</Text> : null}
                      {!course.archived && data.catalog.writes ? <SubFetch requestId="quiz" trigger="manual" params={{cid:course.id,idx:unit.idx}}
                         triggerAriaLabel="Открыть тест" triggerContent={<Text fw={600} c="teal">Пройти тест →</Text>}>
                         {q => <Stack gap={5}>
                           <Text size="sm" fw={600}>Вопрос {q.index + 1} · {q.question}</Text>
                           {q.options.map((opt,n) => <Group key={n} wrap="nowrap" gap={6}>
                             <ActionButton requestId="answer" size="sm" variant="light" params={{cid:course.id,idx:unit.idx,turn:q.turn,index:q.index,answer:n}}
                              errorMessage="Проверьте доступ к записи и обновите вопрос">{String(n+1)}</ActionButton>
                             <Text size="sm" style={{flex:1}}>{opt}</Text>
                           </Group>)}
                           <Group><RefreshButton requestId="quiz"/><Text size="xs">Обновить вопрос</Text></Group>
                         </Stack>}
                       </SubFetch> : null}
                      {lesson.sections.map(section => (
                        <Collapsible key={section.label} title={section.label} defaultOpen={section.label === "Теория"}>
                          <Text size="sm" style={{ whiteSpace: "pre-wrap", overflowWrap: "anywhere" }}>{section.text}</Text>
                        </Collapsible>
                      ))}
                    </Stack>
                  )}
                </SubFetch>
              ) : <Text size="sm">{unit.title}</Text>}
            </Box>
          ))}
        </Stack>
      </Accordion.Panel>
    </Accordion.Item>
  ))}
</Accordion>
"""

TEMPLATE = """
<Stack h="100%" gap={4} style={{ minWidth: 0, overflowWrap: "anywhere" }}>
  <Group gap={6} justify="space-between">
    <Text size="sm" fw={700}>viblearn</Text>
    <SegmentedControl size="xs" bind="view" defaultValue="courses"
      data={[{value:"courses",label:"Курсы"},{value:"history",label:"Попытки"}]} />
    <RefreshButton size="xs" label="Обновить курсы" />
  </Group>
  <ScrollArea style={{ flex: 1, minHeight: 0 }} type="auto">
    {status.catalog?.loading ? <Text size="sm">Загружаем курсы…</Text> :
      !status.catalog?.ok || !data.catalog ? <Text size="sm" c="red">Не удалось загрузить курсы.</Text> :
      inputs.view === "history" ? (
        <Stack gap="xs">
          {!data.catalog.history.length ? <Text c="dimmed" size="sm">Завершённых попыток пока нет.</Text> : null}
          {data.catalog.history.map((item, index) => (
            <Box key={index}>
              <Text size="xs" c="dimmed">{item.day} · {item.course}</Text>
              <Group gap={6} wrap="nowrap" justify="space-between">
                <Text size="sm">{item.lesson}</Text>
                <Badge variant="light" color={item.score >= 3 ? "teal" : "orange"} style={{flexShrink: 0}}>{item.score}/{item.total}</Badge>
              </Group>
            </Box>
          ))}
        </Stack>
      ) : !data.catalog.courses.length ? <Text size="sm" c="dimmed">Курсов пока нет.</Text> : (
        <Stack gap={4}>
          {data.catalog.pages > 1 ? <Pagination size="xs" siblings={0} bind="page" defaultValue={1} total={data.catalog.pages} resetKey={data.catalog.pages} /> : null}
          {(inputs.page ?? 1) === 1 ? FIRST_PAGE : (
            <SubFetch requestId="page" params={{ page: inputs.page }} loadingLabel="Загружаем курсы" errorMessage="Не удалось загрузить список курсов.">
              {(book) => NEXT_PAGE}
            </SubFetch>
          )}
        </Stack>
      )}
  </ScrollArea>
</Stack>
""".replace("FIRST_PAGE", _COURSES.replace("book.", "data.catalog.")).replace("NEXT_PAGE", _COURSES).strip()
