package parity

// Матрицы и фикстуры дифференциальной сверки homeapp:
//   - homeappEnvMap / pythonHomeappEnv — одинаковое окружение Python и Go;
//   - homeappHubFixtures — ответы фейкового hub (/state, /state?section=summary,
//     снимок без pages, /study catalog/read/answer) с богатым набором постов и
//     заданий (все состояния, кириллица, лимиты, null/числа в data);
//   - apiCases — матрица /studio/*, /calendar (негатив), /lab/*;
//   - ideasCases — матрица /studio/ideas (created нормализуется в тесте);
//   - chatCases, orbitUICases — матрицы chat и orbit-ui;
//   - readOnlyCases, unreachableCases — отдельные пары серверов с env
//     HOMEAPP_OWNER_WRITES=0 и недоступными апстримами.
//
// Кейсы выполняются по порядку на Python и Go; мутации зеркальны.

import (
	"fmt"
	"net/url"
	"strings"
	"time"
)

const (
	homeappWidgetToken   = "widget-token-parity-0123456789abcdef"
	homeappCalendarToken = "calendar-token-parity-0123456789abcd"
	homeappStudioToken   = "studio-token-parity-0123456789abcdef"
	homeappReadToken     = "lab-read-token-parity-0123456789abcde"
	homeappControlToken  = "lab-control-token-parity-0123456789ab"
	homeappChatKey       = "hermes-chat-key-parity-000000000000"
	homeappOwner         = "owner"
	homeappChatOrigin    = "http://192.168.1.100:7576"
	homeappOrbitOrigin   = "http://192.168.1.100:7577"
	homeappSeededThread  = "0123456789abcdef0123456789abcdef"
	homeappSeededThread2 = "fedcba9876543210fedcba9876543210"
)

// homeappEnvInput — параметры окружения пары серверов homeapp.
type homeappEnvInput struct {
	hubURL    string
	bridgeURL string
	orbitURL  string
	boardURL  string // PARITY_BOARD для Python (подмена BOARD в chat/orbit_ui)
	ideaDB    string
	chatDB    string
	writes    string
	publicURL string
	app       string // HOMEAPP_APP: main | chat | orbit_ui
}

func homeappEnvMap(in homeappEnvInput) map[string]string {
	env := map[string]string{
		"STUDIO_INTERNAL_URL":    in.hubURL,
		"STUDIO_SERVICE_TOKEN":   homeappStudioToken,
		"HOMEAPP_WIDGET_TOKEN":   homeappWidgetToken,
		"HOMEAPP_CALENDAR_TOKEN": homeappCalendarToken,
		"HOMEAPP_OWNER_WRITES":   in.writes,
		"IDEA_DATABASE":          in.ideaDB,
		"CHAT_DB":                in.chatDB,
		"CHAT_OWNER":             homeappOwner,
		"CHAT_KEY":               homeappChatKey,
		"CHAT_PROFILES":          "prog,research",
		"ORBIT_OWNER":            homeappOwner,
		"LAB_URL":                in.bridgeURL,
		"LAB_TOKEN_READ":         homeappReadToken,
		"LAB_TOKEN_CONTROL":      homeappControlToken,
		"ORBIT_URL":              in.orbitURL,
		"TZ":                     "Europe/Istanbul",
	}
	if in.publicURL != "" {
		env["STUDIO_PUBLIC_URL"] = in.publicURL
	}
	if in.app != "" {
		env["HOMEAPP_APP"] = in.app
	}
	if in.boardURL != "" {
		env["PARITY_BOARD"] = in.boardURL
	}
	return env
}

// pythonHomeappEnv — окружение процесса uvicorn (PARITY/референс): системные
// переменные + env пары (отсортированно).
func pythonHomeappEnv(env map[string]string) []string {
	home := "/tmp"
	out := []string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"HOME=" + home,
		"LANG=C.UTF-8",
		"PYTHONDONTWRITEBYTECODE=1",
		"PYTHONUNBUFFERED=1",
	}
	keys := make([]string, 0, len(env))
	for key := range env {
		keys = append(keys, key)
	}
	for i := 1; i < len(keys); i++ {
		for k := i; k > 0 && keys[k] < keys[k-1]; k-- {
			keys[k], keys[k-1] = keys[k-1], keys[k]
		}
	}
	for _, key := range keys {
		out = append(out, key+"="+env[key])
	}
	return out
}

func homeappWidgetAuth() map[string]string {
	return map[string]string{"Authorization": "Bearer " + homeappWidgetToken}
}

func homeappAuthWith(extra map[string]string) map[string]string {
	headers := homeappWidgetAuth()
	for key, value := range extra {
		headers[key] = value
	}
	return headers
}

// --- фикстуры hub ----------------------------------------------------------

func homeappResearchData(title, source string) map[string]any {
	return map[string]any{
		"title":  title,
		"source": source,
		"check":  "Проверка: " + title,
		"next":   "Следующий шаг: " + title,
		"tg":     "Текст для Telegram: " + title,
		"x":      "X text: " + title,
		"li":     "LinkedIn: " + title,
	}
}

func homeappPost(id, rev int, kind, state string, data, fields map[string]any) map[string]any {
	post := map[string]any{"id": id, "rev": rev, "kind": kind, "state": state, "data": data}
	for key, value := range fields {
		post[key] = value
	}
	return post
}

func homeappJob(id int, kind, status, note string) map[string]any {
	return map[string]any{"id": id, "kind": kind, "status": status, "note": note}
}

// homeappHubFixtures собирает ответы фейкового hub. now — момент старта теста:
// слот research ставится на завтра 10:00 Europe/Istanbul, due запланированных
// постов — now+1 день и now+2 дня (с дробной частью .5, как REAL в hub).
func homeappHubFixtures(now time.Time) hubFixtures {
	loc := time.FixedZone("TRT", 3*3600)
	tomorrow := now.In(loc).AddDate(0, 0, 1)
	iso := int(tomorrow.Weekday())
	if iso == 0 {
		iso = 7
	}
	researchSlot := []any{iso, 10}
	mediaSlot := []any{0, 12}

	longData := map[string]any{
		"title":  strings.Repeat("Ж", 200) + " хвост",
		"source": "https://example.org/" + strings.Repeat("s", 600),
		"check":  strings.Repeat("ч", 1500),
		"next":   strings.Repeat("н", 1300),
		"tg":     strings.Repeat("т", 5000),
		"x":      strings.Repeat("и", 300),
		"li":     strings.Repeat("л", 3100),
	}
	posts := []any{
		homeappPost(1, 3, "research", "review", homeappResearchData("Море данных: обзор", "https://example.org/sea?ref=1"), nil),
		homeappPost(2, 2, "research", "scheduled", homeappResearchData("Risk detector notes", "https://example.org/risk-2"), map[string]any{"due": rawJSON(fmt.Sprintf("%d.5", now.Unix()+86400))}),
		homeappPost(3, 1, "research", "rejected", homeappResearchData("Отложенная заметка", "ftp://example.org/3"), nil),
		homeappPost(4, 1, "research", "review", map[string]any{"title": nil, "source": 123, "check": "", "next": nil, "tg": 42, "x": "x-only", "li": "li-only"}, nil),
		homeappPost(5, 1, "media", "review", map[string]any{"title": "Карусель · 01.01.2026", "files": []any{"a.jpg", "b.jpg"}, "ig": "Подпись для Instagram", "check": "Проверьте лица"}, nil),
		homeappPost(6, 1, "media", "review", map[string]any{"title": "Без файлов", "files": []any{}, "ig": "Без вложений"}, nil),
		homeappPost(7, 1, "media", "review", map[string]any{"title": "Дубли", "files": []any{"a.jpg", "a.jpg"}, "ig": "Дубли"}, nil),
		homeappPost(8, 1, "research", "review", map[string]any{"title": "Пустой li", "source": "https://example.org/8", "check": "c", "next": "n", "tg": "t", "x": "x"}, nil),
		homeappPost(9, 1, "research", "review", longData, nil),
		homeappPost(10, 1, "research", "review", homeappResearchData("Source with userinfo", "https://user:pass@example.org/secret"), nil),
		homeappPost(11, 1, "research", "review", homeappResearchData("IPv6 source", "https://[::1]:8443/path"), nil),
		homeappPost(12, 1, "research", "sending", homeappResearchData("Отправка поста", "https://example.org/12"), nil),
		homeappPost(13, 1, "research", "unknown", homeappResearchData("Нужна сверка поста", "https://example.org/13"), nil),
		homeappPost(14, 1, "research", "weird", homeappResearchData("Неизвестное состояние", "https://example.org/14"), nil),
		homeappPost(15, 1, "research", "test", homeappResearchData("Репетиция", "https://example.org/15"), nil),
		homeappPost(16, 1, "research", "posted", homeappResearchData("Пост опубликован", "https://example.org/16"), nil),
		homeappPost(17, 1, "research", "checked", homeappResearchData("Проверено", "https://example.org/17"), nil),
		homeappPost(18, 1, "research", "exported", homeappResearchData("Экспортировано", "https://example.org/18"), nil),
		homeappPost(19, 1, "other", "review", map[string]any{"title": "Чужой вид", "tg": "t"}, nil),
		homeappPost(20, 1, "media", "scheduled", map[string]any{"title": "Медиа запланировано", "files": []any{"a.jpg"}, "ig": "Подпись"}, map[string]any{"due": rawJSON(fmt.Sprintf("%d.5", now.Unix()+2*86400))}),
		homeappPost(21, 1, "research", "review", homeappResearchData("Море данных 2", "https://example.org/sea2"), nil),
		homeappPost(22, 1, "research", "review", homeappResearchData("Research 22", "https://example.org/22"), nil),
	}
	jobs := []any{
		homeappJob(1, "research", "done", "готово"),
		homeappJob(2, "research", "failed", ""),
		homeappJob(3, "media", "failed", "Проверьте Immich и ключ: 401"),
		homeappJob(4, "media", "running", "Чтение ленты Immich"),
		homeappJob(5, "media", "Готово 3 из 10 · Сборка подборки", "x"),
		homeappJob(6, "research", "queued", ""),
		homeappJob(7, "media", "running", "Обработка подборки 2 из 8"),
		homeappJob(8, "media", "running", "Просмотрено в Immich · 123"),
		homeappJob(9, "media", "failed", "Файл больше 600 МБ: big.mp4"),
		homeappJob(10, "other", "done", ""),
		homeappJob(11, "research", "Готово 100000 из 200000 · Проверка", ""),
		homeappJob(12, "research", "Готово 12 из 34", ""),
		homeappJob(13, "research", "Нет новых подходящих кадров", ""),
		homeappJob(14, "research", "running", ""),
		homeappJob(15, "research", "failed", "Прервано при перезапуске: x"),
		homeappJob(16, "research", "failed", "Сбой обработки медиа"),
		homeappJob(17, "research", "failed", "Проверьте Hermes и источник: timeout"),
		homeappJob(18, "media", "failed", "Проверьте доступ к оригиналам Immich: e"),
		homeappJob(19, "research", "failed", "Неизвестная ошибка"),
		homeappJob(20, "media", "Готово 5 из 5 · Готово", ""),
		homeappJob(21, "research", "running", "sensitive"),
		map[string]any{"id": 22, "kind": "media", "status": "Просмотрено в Immich · 42"},
	}
	state := map[string]any{
		"zone":      "Europe/Istanbul",
		"live":      true,
		"publicUrl": "https://hub.example/",
		"research":  researchSlot,
		"media":     mediaSlot,
		"integrations": map[string]any{
			"Hermes Gateway":       true,
			"DeepSeek":             1,
			"Immich":               true,
			"Ollama":               false,
			"Уведомления Telegram": "yes",
			"Лишняя интеграция":    "скрыта",
		},
		"pages": 2,
		"page":  1,
		"posts": posts,
		"jobs":  jobs,
	}
	unpaged := cloneObject(state)
	delete(unpaged, "pages")
	delete(unpaged, "page")

	summary := map[string]any{
		"zone":      "Europe/Istanbul",
		"live":      true,
		"publicUrl": "https://hub.example/",
		"research":  researchSlot,
		"media":     mediaSlot,
		"integrations": map[string]any{
			"Hermes Gateway":       true,
			"DeepSeek":             true,
			"Immich":               true,
			"Ollama":               false,
			"Уведомления Telegram": true,
		},
		"pages": 1,
		"page":  1,
		"posts": []any{},
		"jobs": []any{
			homeappJob(1, "research", "done", "x"),
			homeappJob(2, "research", "failed", ""),
			homeappJob(3, "media", "failed", "Проверьте Immich и ключ: 401"),
			homeappJob(4, "media", "running", "Чтение ленты Immich"),
			homeappJob(5, "media", "Готово 3 из 10 · Сборка подборки", "x"),
			homeappJob(6, "research", "queued", ""),
			homeappJob(7, "media", "running", "Обработка подборки 2 из 8"),
			homeappJob(99, "other", "failed", ""),
		},
	}

	return hubFixtures{
		State:   state,
		Summary: summary,
		Unpaged: unpaged,
		Catalog: homeappCatalog(),
		Read:    homeappReadFixtures(),
	}
}

func homeappCatalog() map[string]any {
	unit := func(idx int, title string, ready, passed bool, extra map[string]any) map[string]any {
		u := map[string]any{"idx": idx, "title": title, "ready": ready, "passed": passed}
		for key, value := range extra {
			u[key] = value
		}
		return u
	}
	u0 := unit(0, "Урок первый", true, true, map[string]any{"attempts": 2, "answered": 4, "review": true, "due": "2026-12-30"})
	u1 := unit(1, "Урок второй", true, false, map[string]any{"attempts": 0, "answered": 0, "review": false, "due": nil})
	u2 := unit(2, "Урок третий", false, false, nil)
	u3 := unit(0, "Единственный урок", true, false, map[string]any{"due": nil})
	u4 := unit(0, "Пройденный урок", true, true, map[string]any{"attempts": 1, "answered": 4})
	course := func(id int, title string, archived bool, done, total int, status string, lessons []any, extra map[string]any) map[string]any {
		c := map[string]any{
			"id": id, "title": title, "archived": archived,
			"done": done, "total": total, "status": status, "lessons": lessons,
		}
		for key, value := range extra {
			c[key] = value
		}
		return c
	}
	courses := []any{
		course(1, "Курс первый", false, 1, 2, "ready", []any{u0, u1, u2}, map[string]any{"slug": "private-slug", "private": "секрет"}),
		course(2, "Risk <detector> & «курс»", false, 0, 1, "ready", []any{u3}, nil),
		course(3, "Архивный курс", true, 2, 2, "ready", []any{u0, u1}, nil),
		course(4, "Курс четвёртый", false, 0, 1, "failed", []any{}, nil),
		course(5, "Курс пятый", false, 1, 1, "running", []any{u4}, nil),
		course(6, "Архивный второй", true, 0, 1, "queued", []any{}, nil),
		course(7, "Курс седьмой", false, 1, 1, "ready", []any{u4}, nil),
	}
	history := []any{
		map[string]any{"cid": 1, "idx": 0, "day": "2026-12-20", "score": 4, "total": 4},
		map[string]any{"cid": 2, "idx": 0, "day": "2026-12-21", "score": 2, "total": 4},
		map[string]any{"cid": 99, "idx": 0, "day": "2026-12-22", "score": 1, "total": 4},
		map[string]any{"cid": 5, "idx": 0, "day": "2026-12-23", "score": 3, "total": 4},
		map[string]any{"cid": 7, "idx": 0, "day": "2026-12-24", "score": 4, "total": 4},
		map[string]any{"cid": 1, "idx": 1, "day": "2026-12-25", "score": 0, "total": 4},
		map[string]any{"cid": 1, "idx": 2, "day": "2026-12-26", "score": 1, "total": 4},
	}
	return map[string]any{"courses": courses, "history": history}
}

// homeappReadFixtures — ответы hub POST /study op=read по ключу "cid:idx".
// Индексы с особыми случаями: 3 (walk 13 строк → 502), 5 (нет theory → 502),
// 6 (quiz пуст → 502), 7 (4 ответа из 4 → quiz 502), 8 (ответ без score/due),
// 9 ({"error"} → 409 reload lesson), 10 (walk null), 11 (theory 5001),
// 12 (theory ""), 13 (readings из 4), 14 (walk из 3), 15 (только theory).
func homeappReadFixtures() map[string]any {
	quizItem := func(i int) map[string]any {
		return map[string]any{
			"question": "Вопрос " + fmt.Sprint(i),
			"options":  []any{"Вариант A", "Вариант B", "Вариант C", "Вариант D"},
			"answer":   i % 4,
			"why":      "Объяснение " + fmt.Sprint(i),
		}
	}
	quiz := func(n int) []any {
		items := make([]any, 0, n)
		for i := 1; i <= n; i++ {
			items = append(items, quizItem(i))
		}
		return items
	}
	base := func() map[string]any {
		return map[string]any{
			"theory":   "Теория: полнота и точность",
			"example":  "Пример: фильтр нашёл 15 из 20",
			"practice": "Задание: посчитайте полноту",
			"solution": "Решение: полнота 80%",
			"quiz":     quiz(1),
			"turn":     "t-base",
			"answers":  []any{},
		}
	}
	walkRows := func(n int) []any {
		rows := make([]any, 0, n)
		for i := 1; i <= n; i++ {
			rows = append(rows, []any{
				fmt.Sprintf("Шаг %d", i), "Соберите данные", "Опишите источник", "Проверьте границы",
			})
		}
		return rows
	}
	read := map[string]any{}

	full := base()
	full["turn"] = "t-1"
	full["answers"] = []any{0}
	full["quiz"] = quiz(4)
	full["walk"] = []any{
		[]any{"Шаг 1", "Соберите данные", "Опишите источник", "Проверьте границы"},
		[]any{"Шаг 2", "Посчитайте метрики", "Полнота и точность", "Сравните с порогом"},
	}
	full["terms"] = []any{[]any{"Полнота", "Доля найденных", "TP / (TP + FN)"}}
	// readings: 5-й элемент (42) не проверяется и отбрасывается zip(row, limits).
	full["readings"] = []any{[]any{"Статья", "Автор", "Раздел", "Ссылка", 42}}
	read["1:0"] = full

	minimal := base()
	minimal["turn"] = "t-2"
	read["1:1"] = minimal

	maxRows := base()
	maxRows["turn"] = "t-3"
	maxRows["answers"] = []any{0, 1, 2}
	maxRows["quiz"] = quiz(4)
	maxRows["walk"] = walkRows(12)
	terms := make([]any, 0, 20)
	for i := 1; i <= 20; i++ {
		terms = append(terms, []any{fmt.Sprintf("Термин %d", i), "Определение", "Подробности"})
	}
	maxRows["terms"] = terms
	readings := make([]any, 0, 6)
	for i := 1; i <= 6; i++ {
		readings = append(readings, []any{fmt.Sprintf("Источник %d", i), "Автор", "Раздел", "Ссылка", i})
	}
	maxRows["readings"] = readings
	read["1:2"] = maxRows

	tooManyWalk := base()
	tooManyWalk["turn"] = "t-4"
	tooManyWalk["walk"] = walkRows(13)
	read["1:3"] = tooManyWalk

	twoQuiz := base()
	twoQuiz["turn"] = "t-5"
	twoQuiz["answers"] = []any{0}
	twoQuiz["quiz"] = quiz(2)
	read["1:4"] = twoQuiz

	noTheory := base()
	delete(noTheory, "theory")
	noTheory["turn"] = "t-6"
	noTheory["quiz"] = quiz(5)
	read["1:5"] = noTheory

	emptyQuiz := base()
	emptyQuiz["turn"] = "t-7"
	emptyQuiz["quiz"] = quiz(0)
	read["1:6"] = emptyQuiz

	allAnswered := base()
	allAnswered["turn"] = "t-8"
	allAnswered["answers"] = []any{0, 1, 2, 3}
	allAnswered["quiz"] = quiz(4)
	read["1:7"] = allAnswered

	answerSpecial := base()
	answerSpecial["turn"] = "t-9"
	read["1:8"] = answerSpecial

	read["1:9"] = map[string]any{"error": "no lesson"}

	walkNull := base()
	walkNull["walk"] = nil
	read["1:10"] = walkNull

	longTheory := base()
	longTheory["theory"] = strings.Repeat("т", 5001)
	read["1:11"] = longTheory

	emptyTheory := base()
	emptyTheory["theory"] = ""
	read["1:12"] = emptyTheory

	shortReading := base()
	shortReading["readings"] = []any{[]any{"Статья", "Автор", "Раздел"}}
	read["1:13"] = shortReading

	shortWalk := base()
	shortWalk["walk"] = []any{[]any{"Шаг 1", "Только два"}}
	read["1:14"] = shortWalk

	onlyTheory := map[string]any{"theory": "Только теория"}
	read["1:15"] = onlyTheory
	return read
}

// --- матрица api -----------------------------------------------------------

func apiCases() []Case {
	var cases []Case
	add := func(c Case) {
		cases = append(cases, c)
	}
	auth := homeappWidgetAuth
	badAuth := map[string]string{"Authorization": "Bearer wrong-token"}

	// health, авторизация, 404/405
	add(Case{Method: "GET", Path: "/health"})
	add(Case{Method: "GET", Path: "/nope"})
	add(Case{Method: "GET", Path: "/studio/state"})
	add(Case{Method: "GET", Path: "/studio/state", Headers: badAuth})
	add(Case{Method: "GET", Path: "/studio/state", Headers: map[string]string{"Authorization": "Basic YWJj"}})
	add(Case{Method: "GET", Path: "/studio/state", Headers: map[string]string{"Authorization": ""}})
	add(Case{Method: "POST", Path: "/studio/state", Headers: auth()})
	add(Case{Method: "POST", Path: "/studio/ideas", Body: `{"kind":"paper","note":"x"}`, Headers: badAuth})
	add(Case{Method: "POST", Path: "/studio/ideas", Body: `{}`, Headers: badAuth})
	add(Case{Method: "GET", Path: "/lab/hermes/status"})
	add(Case{Method: "GET", Path: "/lab/hermes/status", Headers: badAuth})
	add(Case{Method: "GET", Path: "/lab/nope", Headers: auth()})

	// /studio/state: фильтры и ошибки
	statePaths := []string{
		"/studio/state",
		"/studio/state?section=all",
		"/studio/state?section=research",
		"/studio/state?section=media",
		"/studio/state?section=archive",
		"/studio/state?section=summary",
		"/studio/state?section=bogus",
		"/studio/state?section=",
		"/studio/state?status=all",
		"/studio/state?status=review",
		"/studio/state?status=scheduled",
		"/studio/state?status=sending",
		"/studio/state?status=unknown",
		"/studio/state?status=rejected",
		"/studio/state?status=posted",
		"/studio/state?status=checked",
		"/studio/state?status=exported",
		"/studio/state?status=test",
		"/studio/state?status=bogus",
		"/studio/state?status=",
		"/studio/state?status=reviewxxxxxxx",
		"/studio/state?status=" + strings.Repeat("x", 17),
		"/studio/state?page=1",
		"/studio/state?page=2",
		"/studio/state?page=0",
		"/studio/state?page=1000001",
		"/studio/state?page=1000000",
		"/studio/state?page=abc",
		"/studio/state?page=",
		// page=1_0: Python int("1_0")=10 (pydantic принимает «_» в query-int),
		// Go laxInt → 422 — принятое расхождение T14/T15, в матрицу не входит.
		"/studio/state?page=%2B2",
		"/studio/state?q=",
		"/studio/state?q=" + url.QueryEscape("МОРЕ"),
		"/studio/state?q=Research",
		"/studio/state?q=research%2022",
		"/studio/state?q=" + url.QueryEscape("  море  "),
		"/studio/state?q=" + strings.Repeat("a", 180),
		"/studio/state?q=" + strings.Repeat("a", 181),
		"/studio/state?section=media&status=review&page=2",
		"/studio/state?section=research&status=review&q=" + url.QueryEscape("Море"),
		"/studio/state?q=hub500",
		"/studio/state?q=hub400",
		"/studio/state?q=hub409",
		"/studio/state?q=hubnotdict",
		"/studio/state?q=huberror",
		"/studio/state?q=hubnotjson",
		"/studio/state?q=hub500&section=summary",
		// непагинированный снимок старого hub (page=9 → фейк без pages/page)
		"/studio/state?page=9",
		"/studio/state?page=9&section=media",
		"/studio/state?page=9&status=review",
		"/studio/state?page=9&section=media&status=review",
		"/studio/state?page=9&status=rejected",
		"/studio/state?page=9&q=" + url.QueryEscape("МОРЕ"),
		"/studio/state?page=9&q=" + url.QueryEscape("нет такого"),
		"/studio/state?page=9&section=archive&status=test",
	}
	for _, path := range statePaths {
		add(Case{Method: "GET", Path: path, Headers: auth()})
	}

	// переходы /studio/posts/{id}/action
	action := func(id, body string, extra map[string]string) Case {
		return Case{Method: "POST", Path: "/studio/posts/" + id + "/action", Body: body, Headers: homeappAuthWith(extra)}
	}
	add(action("1", `{"action":"reject","rev":3}`, nil))
	add(action("2", `{"action":"cancel","rev":2}`, nil))
	add(action("3", `{"action":"restore","rev":1}`, nil))
	add(action("20", `{"action":"cancel","rev":1}`, nil))
	add(action("1", `{"action":"restore","rev":3}`, nil))
	add(action("1", `{"action":"reject","rev":2}`, nil))
	add(action("999", `{"action":"reject","rev":1}`, nil))
	add(action("19", `{"action":"reject","rev":1}`, nil))
	add(action("4", `{"action":"reject","rev":1}`, nil))
	add(action("1", `{"action":"approve","rev":3}`, nil))
	add(action("1", `{"action":"reject","rev":0}`, nil))
	add(action("1", `{"action":"reject","rev":"3"}`, nil))
	add(action("1", `{"action":"reject"}`, nil))
	add(action("1", `{"action":"reject","rev":3,"extra":1}`, nil))
	add(action("abc", `{"action":"reject","rev":3}`, nil))
	// posts/1.0/action: pydantic path-int принимает «1.0» → 1 (200), Go laxInt
	// → 422 — принятое расхождение T15, в матрицу не входит.
	add(action("-1", `{"action":"reject","rev":3}`, nil))
	add(action("1", `not json`, nil))
	add(action("1", `[]`, nil))
	add(action("1", `{}`, nil))
	add(action("1", `{"action":"reject","rev":3}`, map[string]string{"Content-Type": "text/plain"}))
	add(Case{Method: "POST", Path: "/studio/posts/1/action", Body: `{"action":"reject","rev":3}`, Headers: badAuth})

	// /studio/posts/{id}/save
	save := func(id, body string) Case {
		return Case{Method: "POST", Path: "/studio/posts/" + id + "/save", Body: body, Headers: auth()}
	}
	add(save("1", `{"rev":3,"channel":"tg","text":" Новый Telegram текст "}`))
	add(save("1", `{"rev":3,"channel":"x","text":"  "}`))
	add(save("1", `{"rev":3,"channel":"ig","text":"Подпись"}`))
	add(save("1", `{"rev":3,"channel":"tg","text":"marker-fail-confirm"}`))
	add(save("1", `{"rev":3,"channel":"tg","text":"marker-stale-409"}`))
	add(save("1", `{"rev":3,"channel":"tg","text":"marker-not-ok"}`))
	add(save("1", `{"rev":3,"channel":"tg","text":"marker-server-500"}`))
	add(save("1", `{"rev":2,"channel":"tg","text":"Старая ревизия"}`))
	add(save("2", `{"rev":2,"channel":"tg","text":"Нельзя"}`))
	add(save("8", `{"rev":1,"channel":"tg","text":"Пустой li"}`))
	add(save("5", `{"rev":1,"channel":"ig","text":"Новая подпись"}`))
	add(save("5", `{"rev":1,"channel":"tg","text":"Не тот канал"}`))
	add(save("6", `{"rev":1,"channel":"ig","text":"Без файлов"}`))
	add(save("7", `{"rev":1,"channel":"ig","text":"Дубли"}`))
	add(save("5", `{"rev":1,"channel":"ig","text":"   "}`))
	add(save("999", `{"rev":1,"channel":"tg","text":"Нет поста"}`))
	add(save("1", `{"rev":3,"channel":"tg","text":""}`))
	add(save("1", `{"rev":3,"channel":"tg","text":"`+strings.Repeat("я", 4096)+`"}`))
	add(save("1", `{"rev":3,"channel":"tg","text":"`+strings.Repeat("я", 4097)+`"}`))
	add(save("1", `{"rev":3,"channel":"fb","text":"x"}`))
	add(save("1", `{"rev":0,"channel":"tg","text":"x"}`))
	add(save("1", `{"rev":3,"channel":"tg"}`))
	add(save("1", `{"rev":3,"channel":"tg","text":42}`))
	add(save("1", `{"rev":3,"channel":"tg","text":"x","files":["a.jpg"]}`))
	add(save("9", `{"rev":1,"channel":"tg","text":"ok"}`))
	add(save("10", `{"rev":1,"channel":"li","text":"Новый LinkedIn"}`))
	add(save("4", `{"rev":1,"channel":"x","text":"ok"}`))
	add(save("20", `{"rev":1,"channel":"ig","text":"Нельзя"}`))
	add(save("1", `not json`))
	add(Case{Method: "POST", Path: "/studio/posts/5/save", Body: `{"rev":1,"channel":"ig","text":"x"}`, Headers: badAuth})

	// /studio/generate
	gen := func(body string) Case {
		return Case{Method: "POST", Path: "/studio/generate", Body: body, Headers: auth()}
	}
	add(gen(`{"kind":"paper","note":"  тема  "}`))
	add(gen(`{"kind":"paper","note":""}`))
	add(gen(`{"kind":"project","note":""}`))
	add(gen(`{"kind":"project","note":"   "}`))
	add(gen(`{"kind":"project","note":"проект"}`))
	add(gen(`{"kind":"win","note":"победа"}`))
	add(gen(`{"kind":"win","note":""}`))
	add(gen(`{"kind":"media","note":""}`))
	add(gen(`{"kind":"media","note":"  "}`))
	add(gen(`{"kind":"media","note":"текст"}`))
	add(gen(`{"kind":"paper","note":"` + strings.Repeat("a", 1800) + `"}`))
	add(gen(`{"kind":"paper","note":"` + strings.Repeat("a", 1801) + `"}`))
	add(gen(`{"kind":"media","note":"marker-fail-confirm"}`))
	add(gen(`{"kind":"paper","note":"marker-fail-confirm"}`))
	add(gen(`{"kind":"paper","note":"marker-stale-409"}`))
	add(gen(`{"kind":"paper","note":"marker-not-ok"}`))
	add(gen(`{"kind":"paper","note":"marker-server-500"}`))
	add(gen(`{"kind":"other","note":""}`))
	add(gen(`{"kind":"paper","note":null}`))
	add(gen(`{"kind":"paper","note":5}`))
	add(gen(`{"kind":"paper"}`))
	add(gen(`{"kind":"paper","note":"x","extra":1}`))
	add(gen(`not json`))
	add(Case{Method: "POST", Path: "/studio/generate", Body: `{"kind":"paper","note":"x"}`, Headers: badAuth})

	// /studio/retry
	retry := func(body string) Case {
		return Case{Method: "POST", Path: "/studio/retry", Body: body, Headers: auth()}
	}
	add(retry(`{"id":2}`))
	add(retry(`{"id":3}`))
	add(retry(`{"id":5}`))
	add(retry(`{"id":1}`))
	add(retry(`{"id":4}`))
	add(retry(`{"id":99}`))
	add(retry(`{"id":999}`))
	add(retry(`{"id":0}`))
	add(retry(`{"id":"2"}`))
	add(retry(`{"id":2,"extra":1}`))
	add(retry(`{}`))
	add(retry(`not json`))
	add(Case{Method: "POST", Path: "/studio/retry", Body: `{"id":2}`, Headers: badAuth})

	// /studio/slot
	slot := func(body string) Case {
		return Case{Method: "POST", Path: "/studio/slot", Body: body, Headers: auth()}
	}
	add(slot(`{"kind":"research","day":"3","hour":15,"oldDay":2,"oldHour":14}`))
	add(slot(`{"kind":"media","day":"0","hour":0,"oldDay":7,"oldHour":23}`))
	add(slot(`{"kind":"research","day":"7","hour":23,"oldDay":0,"oldHour":0}`))
	add(slot(`{"kind":"research","day":"8","hour":15,"oldDay":2,"oldHour":14}`))
	add(slot(`{"kind":"research","day":"-1","hour":15,"oldDay":2,"oldHour":14}`))
	add(slot(`{"kind":"research","day":"3","hour":24,"oldDay":2,"oldHour":14}`))
	add(slot(`{"kind":"research","day":"3","hour":-1,"oldDay":2,"oldHour":14}`))
	add(slot(`{"kind":"research","day":"3","hour":15,"oldDay":8,"oldHour":14}`))
	add(slot(`{"kind":"research","day":"3","hour":15,"oldDay":2,"oldHour":24}`))
	add(slot(`{"kind":"research","day":3,"hour":15,"oldDay":2,"oldHour":14}`))
	add(slot(`{"kind":"research","day":"3","hour":"15","oldDay":2,"oldHour":14}`))
	add(slot(`{"kind":"other","day":"3","hour":15,"oldDay":2,"oldHour":14}`))
	add(slot(`{"kind":"research","day":"3","hour":15,"oldDay":2,"oldHour":14,"extra":1}`))
	add(slot(`{"kind":"research","day":"3","hour":15,"oldDay":2}`))
	add(slot(`not json`))
	add(Case{Method: "POST", Path: "/studio/slot", Body: `{"kind":"research","day":"3","hour":15,"oldDay":2,"oldHour":14}`, Headers: badAuth})

	// /studio/courses*
	course := func(path string) Case {
		return Case{Method: "GET", Path: path, Headers: auth()}
	}
	for _, path := range []string{
		"/studio/courses",
		"/studio/courses?page=1",
		"/studio/courses?page=2",
		"/studio/courses?page=3",
		"/studio/courses?page=0",
		"/studio/courses?page=99999999999999999999",
		"/studio/courses?page=abc",
		"/studio/courses/1/lessons/0",
		"/studio/courses/1/lessons/1",
		"/studio/courses/1/lessons/2",
		"/studio/courses/1/lessons/3",
		"/studio/courses/1/lessons/4",
		"/studio/courses/1/lessons/5",
		"/studio/courses/1/lessons/6",
		"/studio/courses/1/lessons/7",
		"/studio/courses/1/lessons/8",
		"/studio/courses/1/lessons/9",
		"/studio/courses/1/lessons/10",
		"/studio/courses/1/lessons/11",
		"/studio/courses/1/lessons/12",
		"/studio/courses/1/lessons/13",
		"/studio/courses/1/lessons/14",
		"/studio/courses/1/lessons/15",
		"/studio/courses/1/lessons/16",
		"/studio/courses/1/lessons/-1",
		"/studio/courses/0/lessons/0",
		"/studio/courses/abc/lessons/0",
		"/studio/courses/2/lessons/0",
		"/studio/courses/1/lessons/abc",
		"/studio/courses/1/lessons/0/quiz",
		"/studio/courses/1/lessons/1/quiz",
		"/studio/courses/1/lessons/2/quiz",
		"/studio/courses/1/lessons/3/quiz",
		"/studio/courses/1/lessons/4/quiz",
		"/studio/courses/1/lessons/5/quiz",
		"/studio/courses/1/lessons/6/quiz",
		"/studio/courses/1/lessons/7/quiz",
		"/studio/courses/1/lessons/8/quiz",
		"/studio/courses/1/lessons/9/quiz",
		"/studio/courses/1/lessons/16/quiz",
		"/studio/courses/0/lessons/0/quiz",
	} {
		add(course(path))
	}
	answer := func(cid, idx, body string) Case {
		return Case{Method: "POST", Path: "/studio/courses/" + cid + "/lessons/" + idx + "/answer", Body: body, Headers: auth()}
	}
	add(answer("1", "0", `{"turn":2,"index":2,"answer":1}`))
	add(answer("1", "0", `{"turn":2,"index":2,"answer":2}`))
	add(answer("1", "1", `{"turn":0,"index":0,"answer":3}`))
	add(answer("1", "8", `{"turn":1,"index":1,"answer":1}`))
	add(answer("1", "9", `{"turn":1,"index":1,"answer":1}`))
	add(answer("1", "0", `{"turn":1,"index":4,"answer":0}`))
	add(answer("1", "0", `{"turn":-1,"index":0,"answer":0}`))
	add(answer("1", "0", `{"turn":1,"index":0,"answer":-1}`))
	add(answer("1", "0", `{"turn":"1","index":0,"answer":0}`))
	add(answer("1", "0", `{"index":0,"answer":0}`))
	add(answer("1", "0", `{"turn":1,"index":0,"answer":0,"extra":1}`))
	add(answer("1", "0", `{"turn":1,"index":0,"answer":0,"id":5}`))
	add(answer("1", "0", `not json`))
	add(answer("1", "16", `{"turn":1,"index":0,"answer":0}`))
	add(answer("0", "0", `{"turn":1,"index":0,"answer":0}`))
	add(answer("abc", "0", `{"turn":1,"index":0,"answer":0}`))
	add(Case{Method: "POST", Path: "/studio/courses/1/lessons/0/answer", Body: `{"turn":1,"index":0,"answer":0}`, Headers: badAuth})

	// /lab/*: hermes, jobs, services, omniroute, weekbackup, network, local-ai, updates, modules
	labGet := func(path string) Case { return Case{Method: "GET", Path: path, Headers: auth()} }
	labPost := func(path, body string) Case { return Case{Method: "POST", Path: path, Body: body, Headers: auth()} }
	for _, path := range []string{
		"/lab/hermes/status",
		"/lab/hermes/logs",
		"/lab/hermes/logs?tail=50",
		"/lab/hermes/logs?tail=1",
		"/lab/hermes/logs?tail=100",
		"/lab/hermes/logs?tail=0",
		"/lab/hermes/logs?tail=101",
		"/lab/hermes/logs?tail=abc",
		"/lab/jobs/0123456789ab",
		"/lab/jobs/ffffffffffff",
		"/lab/jobs/eeeeeeeeeeee",
		"/lab/jobs/dddddddddddd",
		"/lab/jobs/123",
		"/lab/jobs/ABCDEF012345",
		"/lab/jobs/gggggggggggg",
		"/lab/jobs/0123456789abc",
		"/lab/services",
		"/lab/omniroute/status",
		"/lab/omniroute/errors",
		"/lab/omniroute/errors?limit=10",
		"/lab/omniroute/errors?limit=50",
		"/lab/omniroute/errors?limit=0",
		"/lab/omniroute/errors?limit=51",
		"/lab/omniroute/errors?limit=abc",
		"/lab/omniroute/new-key",
		"/lab/weekbackup/status",
		"/lab/weekbackup/logs",
		"/lab/weekbackup/logs?tail=40",
		"/lab/weekbackup/logs?tail=101",
		"/lab/network/status",
		"/lab/local-ai/status",
		"/lab/updates/status",
		"/lab/modules/status",
		"/lab/orbit/state",
	} {
		add(labGet(path))
	}
	for _, path := range []string{"/lab/hermes/start", "/lab/hermes/stop", "/lab/hermes/restart", "/lab/hermes/bogus", "/lab/hermes/RESTART"} {
		add(labPost(path, ""))
	}
	add(labPost("/lab/omniroute/keys", `{"name":" My Key-1 "}`))
	add(labPost("/lab/omniroute/keys", `{"name":"fail-409"}`))
	add(labPost("/lab/omniroute/keys", `{"name":"fail-400"}`))
	add(labPost("/lab/omniroute/keys", `{"name":"fail-422"}`))
	add(labPost("/lab/omniroute/keys", `{"name":"fail-503"}`))
	add(labPost("/lab/omniroute/keys", `{"name":"fail-objerr"}`))
	add(labPost("/lab/omniroute/keys", `{"name":"fail-nullerr"}`))
	add(labPost("/lab/omniroute/keys", `{"name":"fail-nonjson"}`))
	add(labPost("/lab/omniroute/keys", `{"name":""}`))
	add(labPost("/lab/omniroute/keys", `{"name":"bad/name"}`))
	add(labPost("/lab/omniroute/keys", `{"name":"a.b"}`))
	add(labPost("/lab/omniroute/keys", `{"name":"`+strings.Repeat("k", 41)+`"}`))
	add(labPost("/lab/omniroute/keys", `{"name":"`+strings.Repeat("k", 40)+`"}`))
	add(labPost("/lab/omniroute/keys", `{"name":5}`))
	add(labPost("/lab/omniroute/keys", `[]`))
	add(labPost("/lab/omniroute/keys", `not json`))
	add(labPost("/lab/omniroute/keys", ``))
	add(labPost("/lab/omniroute/keys/12345678-1234-1234-1234-123456789abc/revoke", ""))
	add(labPost("/lab/omniroute/keys/00000000-0000-0000-0000-000000000000/revoke", ""))
	add(labPost("/lab/omniroute/keys/abc/revoke", ""))
	add(labPost("/lab/omniroute/keys/12345678-1234-1234-1234-123456789ABC/revoke", ""))
	add(labPost("/lab/omniroute/refresh", ""))
	add(labPost("/lab/omniroute/reset", ""))
	add(labPost("/lab/omniroute/bogus", ""))
	add(labPost("/lab/weekbackup/local", ""))
	add(labPost("/lab/weekbackup/cloud", ""))
	add(labPost("/lab/weekbackup/verify", ""))
	add(labPost("/lab/weekbackup/bogus", ""))
	add(labPost("/lab/local-ai/wol", ""))
	add(labPost("/lab/updates/hub", ""))
	add(labPost("/lab/updates/immich", ""))
	add(labPost("/lab/updates/bogus", ""))
	add(labPost("/lab/updates/hub/fix", ""))
	add(labPost("/lab/updates/bogus/fix", ""))
	add(labPost("/lab/modules/orbit/on", `{"hours":2,"days":3}`))
	add(labPost("/lab/modules/orbit/on", ``))
	add(labPost("/lab/modules/orbit/on", `{}`))
	add(labPost("/lab/modules/orbit/off", `{"hours":168,"days":365}`))
	add(labPost("/lab/modules/orbit/on", `{"hours":169}`))
	add(labPost("/lab/modules/orbit/on", `{"days":366}`))
	add(labPost("/lab/modules/orbit/on", `{"hours":-1}`))
	add(labPost("/lab/modules/orbit/on", `{"extra":1}`))
	add(labPost("/lab/modules/bogus/on", `{}`))
	add(labPost("/lab/modules/orbit/toggle", `{}`))
	add(labPost("/lab/modules/orbit/on", `not json`))

	// /lab/orbit/*
	add(labPost("/lab/orbit/change", `{"action":"refresh-trusted","trusted_ref":"abc","uid":5,"pid":3,"name":"имя","data":"строка","mode":"both","cap":10,"priority":3,"services":["docker","hub"],"domains":["a.example","b.example"],"networks":{"lan":["192.168.1.0/24"]},"modern":true}`))
	// readings: dict[int, float] в pydantic 2.14 отвергает строковые ключи JSON
	// (int_type) → 422 invalid request у обоих; пустой {} проходит.
	add(labPost("/lab/orbit/change", `{"action":"refresh","readings":{"1":2.5,"2":3}}`))
	add(labPost("/lab/orbit/change", `{"action":"refresh","readings":{}}`))
	add(labPost("/lab/orbit/change", `{"action":"refresh","networks":{"lan":["a.example","b.example"],"wan":[]}}`))
	add(labPost("/lab/orbit/change", `{"action":"refresh"}`))
	add(labPost("/lab/orbit/change", `{"action":"refresh","uid":-1}`))
	add(labPost("/lab/orbit/change", `{"action":"bogus"}`))
	add(labPost("/lab/orbit/change", `{"action":"refresh","cap":-1}`))
	add(labPost("/lab/orbit/change", `{"action":"refresh","cap":10000001}`))
	add(labPost("/lab/orbit/change", `{"action":"refresh","priority":0}`))
	add(labPost("/lab/orbit/change", `{"action":"refresh","priority":1000}`))
	add(labPost("/lab/orbit/change", `{"action":"refresh","mode":"x"}`))
	add(labPost("/lab/orbit/change", `{"action":"refresh","name":"`+strings.Repeat("n", 61)+`"}`))
	add(labPost("/lab/orbit/change", `{"action":"refresh","extra":1}`))
	add(labPost("/lab/orbit/change", `not json`))
	add(labPost("/lab/orbit/change", `{}`))
	add(labPost("/lab/orbit/users", `{"name":"Иван","endpoint":"vless://uuid@host:443?type=tcp","trusted_ref":"ref-1"}`))
	add(labPost("/lab/orbit/users", `{"name":"Без endpoint"}`))
	add(labPost("/lab/orbit/users", `{"name":""}`))
	add(labPost("/lab/orbit/users", `{"name":"`+strings.Repeat("ю", 61)+`"}`))
	add(labPost("/lab/orbit/users", `{}`))
	add(labPost("/lab/orbit/users", `{"name":"x","extra":1}`))
	add(labPost("/lab/orbit/users/5/rotate", ""))
	add(labPost("/lab/orbit/users/0/rotate", ""))
	add(labPost("/lab/orbit/users/-1/rotate", ""))
	add(labPost("/lab/orbit/users/abc/rotate", ""))
	add(labPost("/lab/orbit/users/5/remove", ""))
	add(labPost("/lab/orbit/users/0/remove", ""))
	add(labPost("/lab/orbit/users/5/endpoint", `{"endpoint":"vless://new","trusted_ref":"r2"}`))
	add(labPost("/lab/orbit/users/9/endpoint", `{"endpoint":"vless://x"}`))
	add(labPost("/lab/orbit/users/5/endpoint", `{"endpoint":"vless://x","extra":1}`))
	add(labPost("/lab/orbit/providers", `{"name":"p1","data":"secret-data","mode":"both","priority":2,"cap":100}`))
	add(labPost("/lab/orbit/providers", `{"name":"p2","data":"секрет","mode":"auto","priority":1,"cap":0}`))
	add(labPost("/lab/orbit/providers", `{"name":"p3","data":"корот"}`))
	add(labPost("/lab/orbit/providers", `{"name":"p4","data":"1234"}`))
	add(labPost("/lab/orbit/providers", `{"name":"p5"}`))
	add(labPost("/lab/orbit/providers", `{"name":"fail-400","data":"12345"}`))
	add(labPost("/lab/orbit/providers", `{"name":"fail-409","data":"12345"}`))
	add(labPost("/lab/orbit/providers", `{"name":"fail-503","data":"12345"}`))
	add(labPost("/lab/orbit/providers", `{"name":"fail-404","data":"12345"}`))
	add(labPost("/lab/orbit/providers", `{"name":"fail-500","data":"12345"}`))
	add(labPost("/lab/orbit/providers", `{"name":"fail-notjson","data":"12345"}`))
	add(labPost("/lab/orbit/providers", `{"name":"pf","data":"12345","mode":"lte","priority":999,"cap":10000000}`))
	add(labPost("/lab/orbit/providers", `{"name":"px","data":"12345","mode":"home","priority":0}`))
	add(labPost("/lab/orbit/providers/3/edit", `{"priority":5,"cap":2.5}`))
	add(labPost("/lab/orbit/providers/3/edit", `{"priority":5,"cap":2}`))
	add(labPost("/lab/orbit/providers/0/edit", `{"priority":5,"cap":2}`))
	add(labPost("/lab/orbit/providers/3/edit", `{"priority":5}`))
	add(labPost("/lab/orbit/providers/3/edit", `{"priority":1000,"cap":1}`))
	add(labPost("/lab/orbit/providers/3/refresh", ""))
	add(labPost("/lab/orbit/providers/3/reset", ""))
	add(labPost("/lab/orbit/providers/3/remove", ""))
	add(labPost("/lab/orbit/providers/3/bogus", ""))
	add(labPost("/lab/orbit/providers/0/refresh", ""))
	add(labPost("/lab/orbit/providers/abc/refresh", ""))
	add(labPost("/lab/orbit/rules", `{"services":"docker, hub","domains":"a.example, b.example;c.example\nd.example","modern":"true"}`))
	add(labPost("/lab/orbit/rules", `{"services":"docker","domains":"","modern":"0"}`))
	add(labPost("/lab/orbit/rules", `{"services":"","domains":" a  b ","modern":"yes"}`))
	add(labPost("/lab/orbit/rules", `{"services":"docker, nginx","domains":""}`))
	add(labPost("/lab/orbit/rules", `{"services":"docker","domains":"","modern":"TRUE"}`))
	add(labPost("/lab/orbit/rules", `{}`))
	add(labPost("/lab/orbit/rules", `{"services":"docker","domains":"","extra":1}`))
	add(labPost("/lab/orbit/usage", `{"uid":1,"pid":2,"amount":5.5}`))
	add(labPost("/lab/orbit/usage", `{"uid":1,"pid":2,"amount":5}`))
	add(labPost("/lab/orbit/usage", `{"uid":0,"pid":2,"amount":5}`))
	add(labPost("/lab/orbit/usage", `{"uid":1,"pid":0,"amount":5}`))
	add(labPost("/lab/orbit/usage", `{"uid":1,"pid":2,"amount":-1}`))
	add(labPost("/lab/orbit/usage", `{"uid":1,"pid":2,"amount":1000001}`))
	add(labPost("/lab/orbit/usage", `{"uid":1,"pid":2,"amount":1000000}`))

	// /calendar: только негативные кейсы (успешный фид сверяется отдельно:
	// DTSTAMP = текущая секунда, тело побайтно сравнивать через Compare нельзя)
	add(Case{Method: "GET", Path: "/calendar/wrong.ics"})
	add(Case{Method: "GET", Path: "/calendar/" + homeappWidgetToken + ".ics"})
	add(Case{Method: "GET", Path: "/calendar/" + homeappStudioToken + ".ics"})
	add(Case{Method: "GET", Path: "/calendar/short.ics"})
	add(Case{Method: "GET", Path: "/calendar/" + homeappCalendarToken + ".ics/extra"})
	add(Case{Method: "POST", Path: "/calendar/" + homeappCalendarToken + ".ics"})
	add(Case{Method: "GET", Path: "/calendar/" + homeappCalendarToken + "x.ics"})
	return cases
}

// ideasCases — матрица /studio/ideas. Поле created (CURRENT_TIMESTAMP SQLite)
// у Python и Go генерируется в разные секунды, поэтому runIdeasParity
// маскирует его перед сравнением JSON.
func ideasCases() []Case {
	var cases []Case
	add := func(c Case) {
		cases = append(cases, c)
	}
	auth := homeappWidgetAuth()
	idea := func(kind, note string) Case {
		return Case{
			Method:  "POST",
			Path:    "/studio/ideas",
			Body:    mustJSON(map[string]any{"kind": kind, "note": note}),
			Headers: auth,
		}
	}
	get := func(path string) Case { return Case{Method: "GET", Path: path, Headers: auth} }

	add(get("/studio/ideas"))
	add(idea("paper", "  Первая идея  "))
	add(idea("paper", "Первая идея"))
	add(idea("paper", "первая   ИДЕЯ"))
	add(idea("project", "Первая идея"))
	add(idea("win", "   "))
	add(idea("win", ""))
	add(idea("win", strings.Repeat("и", 1800)))
	add(idea("win", strings.Repeat("и", 1801)))
	add(idea("other", "идея"))
	add(Case{Method: "POST", Path: "/studio/ideas", Body: `{"kind":"paper","note":"идея","extra":1}`, Headers: auth})
	add(Case{Method: "POST", Path: "/studio/ideas", Body: `{"kind":"paper","note":5}`, Headers: auth})
	add(Case{Method: "POST", Path: "/studio/ideas", Body: `{"kind":"paper"}`, Headers: auth})
	add(Case{Method: "POST", Path: "/studio/ideas", Body: `not json`, Headers: auth})
	add(Case{Method: "POST", Path: "/studio/ideas", Body: `[]`, Headers: auth})
	add(idea("paper", "Идея №4 с юникодом 😀"))
	add(idea("project", "Идея проекта"))
	add(idea("win", "Достижение недели"))
	add(idea("paper", "Идея 7"))
	add(idea("project", "Идея 8"))
	add(idea("win", "Идея 9"))
	add(idea("paper", "Идея 10"))
	add(idea("project", "Идея 11"))
	add(idea("win", "Идея 12"))
	add(idea("paper", "Идея 13"))
	add(idea("project", "Идея 14"))
	add(get("/studio/ideas"))
	add(get("/studio/ideas?page=2"))
	add(get("/studio/ideas?page=3"))
	add(get("/studio/ideas?view=all&page=1"))
	add(get("/studio/ideas?view=active"))
	add(get("/studio/ideas?view=archive"))
	add(get("/studio/ideas?view=bogus"))
	add(get("/studio/ideas?page=0"))
	add(get("/studio/ideas?page=1000001"))
	add(get("/studio/ideas?page=abc"))
	add(get("/studio/ideas?page="))
	add(Case{Method: "POST", Path: "/studio/ideas/3/archive", Headers: auth})
	add(Case{Method: "POST", Path: "/studio/ideas/7/archive", Headers: auth})
	add(Case{Method: "POST", Path: "/studio/ideas/3/archive", Headers: auth})
	add(Case{Method: "POST", Path: "/studio/ideas/999/archive", Headers: auth})
	add(Case{Method: "POST", Path: "/studio/ideas/abc/archive", Headers: auth})
	add(Case{Method: "POST", Path: "/studio/ideas/0/archive", Headers: auth})
	add(get("/studio/ideas?view=archive"))
	add(idea("paper", "Идея 7"))
	add(get("/studio/ideas?view=archive"))
	add(get("/studio/ideas?view=active&page=1"))
	add(get("/studio/ideas?view=active&page=2"))
	add(get("/studio/ideas?view=all&page=2"))
	add(Case{Method: "POST", Path: "/studio/ideas/2/archive", Headers: map[string]string{"Authorization": "Bearer wrong"}})
	return cases
}

// --- матрица chat ----------------------------------------------------------

const (
	chatCookieGood      = "homarr.session-token=good-token"
	chatCookieDash      = "home-session-token=good-token"
	chatCookieOtherName = "other=good-token"
	chatCookieOther     = "homarr.session-token=other-token"
	chatCookieNoUser    = "homarr.session-token=no-user"
	chatCookieEmptyUser = "homarr.session-token=empty-user"
	chatCookieStrUser   = "homarr.session-token=str-user"
	chatCookie500       = "homarr.session-token=status500"
	chatCookie500Text   = "homarr.session-token=status500text"
	chatCookieBadJSON   = "homarr.session-token=badjson"
	chatCookieEncoded   = "homarr.session-token=good%2Dtoken"
	chatCookieMulti     = "a.session-token=good-token; b.session-token=bad-token"
	chatCookieBadValue  = "homarr.session-token=weird"
)

func chatGet(cookie string) Case {
	c := Case{Method: "GET", Path: "/", Headers: map[string]string{}}
	if cookie != "" {
		c.Headers["Cookie"] = cookie
	}
	return c
}

func chatPostHeaders(cookie, origin, xHomeChat string) map[string]string {
	headers := map[string]string{"Cookie": cookie}
	if origin != "" {
		headers["Origin"] = origin
	}
	if xHomeChat != "" {
		headers["X-Home-Chat"] = xHomeChat
	}
	return headers
}

func chatSend(text, thread, profile string) string {
	body := map[string]any{"thread": thread, "text": text}
	if profile != "" {
		body["profile"] = profile
	}
	return mustJSON(body)
}

// chatCases — матрица chat (после сида БД: тред A с 2 репликами, тред B с 1;
// четвёртая запись принадлежит другому owner). Все /send — с явным thread или
// новой темой (новый тред сверяется отдельным подтестом: токен случаен).
func chatCases() []Case {
	var cases []Case
	add := func(c Case) {
		cases = append(cases, c)
	}
	good := chatCookieGood
	sendBody := func(text string) string { return chatSend(text, homeappSeededThread, "") }
	sendHeaders := chatPostHeaders(good, homeappChatOrigin, "1")

	// статика, методы, авторизация
	add(Case{Method: "GET", Path: "/client.js"})
	add(Case{Method: "HEAD", Path: "/client.js"})
	add(Case{Method: "POST", Path: "/client.js"})
	add(Case{Method: "GET", Path: "/bogus"})
	add(Case{Method: "GET", Path: "/history"})
	add(Case{Method: "GET", Path: "/send"})
	add(Case{Method: "GET", Path: "/send/"})
	add(Case{Method: "POST", Path: "/send/", Body: `{}`, Headers: map[string]string{"Origin": homeappChatOrigin, "X-Home-Chat": "1"}})
	add(Case{Method: "GET", Path: "/client.js/"})
	add(chatGet(""))
	add(chatGet(good))
	add(chatGet(chatCookieDash))
	add(chatGet(chatCookieOtherName))
	add(chatGet(chatCookieOther))
	add(chatGet(chatCookieNoUser))
	add(chatGet(chatCookieEmptyUser))
	add(chatGet(chatCookieStrUser))
	add(chatGet(chatCookie500))
	add(chatGet(chatCookie500Text))
	add(chatGet(chatCookieBadJSON))
	// Cookie с percent-encoding (good%2Dtoken): Go chatCookies декодирует →
	// владелец 200; Python Starlette request.cookies не декодирует → 403 —
	// принятое расхождение T17, в матрицу не входит.
	add(chatGet(chatCookieMulti))
	add(chatGet(chatCookieBadValue))

	// /history
	add(Case{Method: "POST", Path: "/history", Headers: chatPostHeaders("", homeappChatOrigin, "1")})
	add(Case{Method: "POST", Path: "/history", Headers: map[string]string{"Cookie": good, "X-Home-Chat": "1"}})
	add(Case{Method: "POST", Path: "/history", Headers: chatPostHeaders(good, "http://evil.example", "1")})
	add(Case{Method: "POST", Path: "/history", Headers: chatPostHeaders(good, homeappChatOrigin, "")})
	add(Case{Method: "POST", Path: "/history", Headers: chatPostHeaders(good, homeappChatOrigin, "1")})
	add(Case{Method: "POST", Path: "/history?thread=" + homeappSeededThread, Headers: chatPostHeaders(good, homeappChatOrigin, "1")})
	add(Case{Method: "POST", Path: "/history?thread=" + homeappSeededThread2, Headers: chatPostHeaders(good, homeappChatOrigin, "1")})
	add(Case{Method: "POST", Path: "/history?thread=ffffffffffffffffffffffffffffffff", Headers: chatPostHeaders(good, homeappChatOrigin, "1")})
	add(Case{Method: "POST", Path: "/history?thread=zzz", Headers: chatPostHeaders(good, homeappChatOrigin, "1")})

	// /send: авторизация и валидация
	add(Case{Method: "POST", Path: "/send", Body: sendBody("x"), Headers: chatPostHeaders("", homeappChatOrigin, "1")})
	add(Case{Method: "POST", Path: "/send", Body: sendBody("x"), Headers: map[string]string{"Cookie": good, "X-Home-Chat": "1"}})
	add(Case{Method: "POST", Path: "/send", Body: sendBody("x"), Headers: map[string]string{"Cookie": good, "Origin": "http://evil.example", "X-Home-Chat": "1"}})
	add(Case{Method: "POST", Path: "/send", Body: sendBody("x"), Headers: map[string]string{"Cookie": good, "Origin": homeappChatOrigin}})
	add(Case{Method: "POST", Path: "/send", Body: sendBody("x"), Headers: map[string]string{"Cookie": good, "Origin": homeappChatOrigin, "X-Home-Chat": "0"}})
	add(Case{Method: "POST", Path: "/send", Body: sendBody("x"), Headers: chatPostHeaders(chatCookieOther, homeappChatOrigin, "1")})
	add(Case{Method: "POST", Path: "/send", Body: sendBody("x"), Headers: chatPostHeaders(chatCookieBadJSON, homeappChatOrigin, "1")})
	add(Case{Method: "POST", Path: "/send", Body: `{"thread":"","text":""}`, Headers: sendHeaders})
	add(Case{Method: "POST", Path: "/send", Body: `{"thread":""}`, Headers: sendHeaders})
	add(Case{Method: "POST", Path: "/send", Body: `{"thread":"zz","text":"x"}`, Headers: sendHeaders})
	add(Case{Method: "POST", Path: "/send", Body: `{"thread":"","text":"x","profile":"Bad"}`, Headers: sendHeaders})
	add(Case{Method: "POST", Path: "/send", Body: `{"thread":"","text":"x","profile":"unknown"}`, Headers: sendHeaders})
	add(Case{Method: "POST", Path: "/send", Body: `{"thread":"","text":"   "}`, Headers: sendHeaders})
	add(Case{Method: "POST", Path: "/send", Body: `{"thread":"","text":"x","bogus":1}`, Headers: sendHeaders})
	add(Case{Method: "POST", Path: "/send", Body: `{"thread":"","text":5}`, Headers: sendHeaders})
	add(Case{Method: "POST", Path: "/send", Body: `{"thread":"","text":"` + strings.Repeat("a", 6001) + `"}`, Headers: sendHeaders})
	add(Case{Method: "POST", Path: "/send", Body: `{"text":"x"}`, Headers: sendHeaders})
	add(Case{Method: "POST", Path: "/send", Body: `[]`, Headers: sendHeaders})
	add(Case{Method: "POST", Path: "/send", Body: `not json`, Headers: sendHeaders})
	add(Case{Method: "POST", Path: "/send", Body: ``, Headers: sendHeaders})
	add(Case{Method: "POST", Path: "/send", Body: `{"thread":"ffffffffffffffffffffffffffffffff","text":"нет треда"}`, Headers: sendHeaders})

	// /send: успешные потоки (явный thread = сид) и сценарии Hermes
	add(Case{Method: "POST", Path: "/send", Body: sendBody("Привет"), Headers: sendHeaders})
	add(Case{Method: "POST", Path: "/send", Body: sendBody("Как дела?"), Headers: sendHeaders})
	add(Case{Method: "POST", Path: "/send", Body: chatSend("профиль research", homeappSeededThread, "research"), Headers: sendHeaders})
	add(Case{Method: "POST", Path: "/send", Body: chatSend("профиль prog", homeappSeededThread, "prog"), Headers: sendHeaders})
	add(Case{Method: "POST", Path: "/send", Body: sendBody("ошибка error-event"), Headers: sendHeaders})
	add(Case{Method: "POST", Path: "/send", Body: sendBody("empty-done"), Headers: sendHeaders})
	add(Case{Method: "POST", Path: "/send", Body: sendBody("no-data"), Headers: sendHeaders})
	add(Case{Method: "POST", Path: "/send", Body: sendBody("bad-json"), Headers: sendHeaders})
	add(Case{Method: "POST", Path: "/send", Body: sendBody("null-content"), Headers: sendHeaders})
	add(Case{Method: "POST", Path: "/send", Body: sendBody("empty-choices"), Headers: sendHeaders})
	add(Case{Method: "POST", Path: "/send", Body: sendBody("http-500"), Headers: sendHeaders})
	add(Case{Method: "POST", Path: "/send", Body: sendBody("nonstream-json"), Headers: sendHeaders})
	add(Case{Method: "POST", Path: "/send", Body: sendBody("unicode-escape"), Headers: sendHeaders})

	// история после отправок
	add(Case{Method: "POST", Path: "/history?thread=" + homeappSeededThread, Headers: chatPostHeaders(good, homeappChatOrigin, "1")})
	add(Case{Method: "POST", Path: "/history?thread=" + homeappSeededThread2, Headers: chatPostHeaders(good, homeappChatOrigin, "1")})
	add(Case{Method: "POST", Path: "/history", Headers: chatPostHeaders(good, homeappChatOrigin, "1")})
	return cases
}

// --- матрица orbit-ui ------------------------------------------------------

func orbitPostHeaders(origin, xHomeOrbit, cookie string) map[string]string {
	headers := map[string]string{}
	if cookie != "" {
		headers["Cookie"] = cookie
	}
	if origin != "" {
		headers["Origin"] = origin
	}
	if xHomeOrbit != "" {
		headers["X-Home-Orbit"] = xHomeOrbit
	}
	return headers
}

func orbitUICases() []Case {
	var cases []Case
	add := func(c Case) {
		cases = append(cases, c)
	}
	good := chatCookieGood
	getCookie := func(path, cookie string) Case {
		c := Case{Method: "GET", Path: path, Headers: map[string]string{}}
		if cookie != "" {
			c.Headers["Cookie"] = cookie
		}
		return c
	}
	change := func(body string, headers map[string]string) Case {
		return Case{Method: "POST", Path: "/api/change", Body: body, Headers: headers}
	}

	add(Case{Method: "GET", Path: "/client.js"})
	add(Case{Method: "HEAD", Path: "/client.js"})
	add(Case{Method: "POST", Path: "/client.js"})
	add(Case{Method: "GET", Path: "/bogus"})
	add(Case{Method: "GET", Path: "/client.js/"})
	add(Case{Method: "GET", Path: "/api/state/"})
	add(Case{Method: "GET", Path: "/api/change/"})
	add(Case{Method: "GET", Path: "/api/qr/5/"})
	add(Case{Method: "GET", Path: "/api/change"})
	add(Case{Method: "POST", Path: "/api/state"})
	add(Case{Method: "HEAD", Path: "/"})

	add(getCookie("/", ""))
	add(getCookie("/", good))
	add(getCookie("/", chatCookieOther))
	add(getCookie("/", chatCookieNoUser))
	add(getCookie("/", chatCookieEmptyUser))
	add(getCookie("/", chatCookieStrUser))
	add(getCookie("/", chatCookie500))
	add(getCookie("/", chatCookie500Text))
	add(getCookie("/", chatCookieBadJSON))
	// chatCookieEncoded: принятое расхождение percent-decode (см. chat), в матрицу не входит.

	add(getCookie("/api/state", ""))
	add(getCookie("/api/state", good))
	add(getCookie("/api/state", chatCookieOther))
	add(getCookie("/api/state", chatCookieStrUser))
	add(getCookie("/api/state", chatCookieBadJSON))
	add(getCookie("/api/state", chatCookie500))

	add(getCookie("/api/qr/1", ""))
	add(getCookie("/api/qr/1", good))
	add(getCookie("/api/qr/1", chatCookieOther))
	for _, uid := range []string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "0", "-1", "1.0", "+1", "999999999999999999999999", "abc", "1a", "1.5", "%201"} {
		add(getCookie("/api/qr/"+uid, good))
	}

	add(change(`{"action":"refresh-trusted"}`, orbitPostHeaders("", "1", good)))
	add(change(`{"action":"refresh-trusted"}`, orbitPostHeaders("http://evil.example", "1", good)))
	add(change(`{"action":"refresh-trusted"}`, orbitPostHeaders(homeappChatOrigin, "1", good)))
	add(change(`{"action":"refresh-trusted"}`, orbitPostHeaders(homeappOrbitOrigin, "", good)))
	add(change(`{"action":"refresh-trusted"}`, orbitPostHeaders(homeappOrbitOrigin, "0", good)))
	add(change(`{"action":"refresh-trusted"}`, orbitPostHeaders(homeappOrbitOrigin, "1", "")))
	add(change(`{"action":"refresh-trusted"}`, orbitPostHeaders(homeappOrbitOrigin, "1", chatCookieOther)))
	add(change(`{"action":"refresh-trusted"}`, orbitPostHeaders(homeappOrbitOrigin, "1", chatCookieBadJSON)))
	add(change(`{"action":"refresh-trusted"}`, orbitPostHeaders(homeappOrbitOrigin, "1", good)))
	add(change(`{"action":"edit","note":"Привет мир","n":1.5}`, orbitPostHeaders(homeappOrbitOrigin, "1", good)))
	add(change(`not json`, orbitPostHeaders(homeappOrbitOrigin, "1", good)))
	add(change(strings.Repeat("a", 4200001), orbitPostHeaders(homeappOrbitOrigin, "1", good)))
	return cases
}

// --- read-only (HOMEAPP_OWNER_WRITES=0) ------------------------------------

func readOnlyCases() []Case {
	var cases []Case
	add := func(c Case) {
		cases = append(cases, c)
	}
	auth := homeappWidgetAuth()
	post := func(path, body string) Case {
		return Case{Method: "POST", Path: path, Body: body, Headers: auth}
	}
	get := func(path string) Case { return Case{Method: "GET", Path: path, Headers: auth} }

	add(get("/studio/state"))
	add(get("/studio/state?section=media"))
	add(get("/studio/courses"))
	add(get("/studio/courses/1/lessons/0"))
	add(get("/studio/ideas"))
	add(get("/lab/hermes/status"))
	add(get("/lab/orbit/state"))
	add(post("/studio/ideas", `{"kind":"paper","note":"идея"}`))
	add(post("/studio/ideas", `{}`))
	add(Case{Method: "POST", Path: "/studio/ideas/1/archive", Headers: auth})
	add(post("/studio/posts/1/action", `{"action":"reject","rev":3}`))
	add(post("/studio/posts/1/save", `{"rev":3,"channel":"tg","text":"x"}`))
	add(post("/studio/generate", `{"kind":"paper","note":"x"}`))
	add(post("/studio/retry", `{"id":2}`))
	add(post("/studio/slot", `{"kind":"research","day":"3","hour":15,"oldDay":2,"oldHour":14}`))
	add(post("/studio/courses/1/lessons/0/answer", `{"turn":1,"index":0,"answer":0}`))
	add(post("/lab/hermes/start", ""))
	add(post("/lab/omniroute/keys", `{"name":"k"}`))
	add(post("/lab/omniroute/keys/12345678-1234-1234-1234-123456789abc/revoke", ""))
	add(post("/lab/orbit/change", `{"action":"refresh"}`))
	add(post("/lab/modules/orbit/on", `{"hours":1}`))
	add(post("/lab/updates/hub", ""))
	add(post("/lab/weekbackup/local", ""))
	add(post("/lab/local-ai/wol", ""))
	add(Case{Method: "POST", Path: "/studio/ideas", Body: `{"kind":"paper","note":"идея"}`, Headers: map[string]string{"Authorization": "Bearer wrong"}})
	add(Case{Method: "POST", Path: "/studio/posts/1/action", Body: `{"action":"reject","rev":3}`, Headers: map[string]string{"Authorization": "Bearer wrong"}})
	return cases
}

// --- недоступные апстримы ---------------------------------------------------

func unreachableCases() []Case {
	var cases []Case
	add := func(c Case) {
		cases = append(cases, c)
	}
	auth := homeappWidgetAuth()
	post := func(path, body string) Case {
		return Case{Method: "POST", Path: path, Body: body, Headers: auth}
	}
	get := func(path string) Case { return Case{Method: "GET", Path: path, Headers: auth} }

	add(Case{Method: "GET", Path: "/health"})
	add(get("/studio/ideas"))
	add(post("/studio/ideas", `{"kind":"paper","note":"офлайн идея"}`))
	add(get("/studio/state"))
	add(get("/studio/state?section=summary"))
	add(get("/studio/courses"))
	add(get("/studio/courses/1/lessons/0"))
	add(post("/studio/posts/1/action", `{"action":"reject","rev":1}`))
	add(post("/studio/generate", `{"kind":"paper","note":"x"}`))
	add(post("/studio/retry", `{"id":2}`))
	add(post("/studio/slot", `{"kind":"research","day":"3","hour":15,"oldDay":2,"oldHour":14}`))
	add(get("/lab/hermes/status"))
	add(post("/lab/hermes/start", ""))
	add(get("/lab/services"))
	add(post("/lab/omniroute/keys", `{"name":"k"}`))
	add(get("/lab/orbit/state"))
	add(post("/lab/orbit/change", `{"action":"refresh"}`))
	add(post("/lab/orbit/users/5/rotate", ""))
	add(Case{Method: "GET", Path: "/calendar/wrong.ics"})
	add(Case{Method: "GET", Path: "/calendar/" + homeappCalendarToken + ".ics"})
	return cases
}
