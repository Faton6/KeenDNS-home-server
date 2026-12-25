package homeapp

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Faton6/home-lab/internal/jsonx"
)

// Подписи, лимиты и статусы — studio.py дословно.
var (
	channelLabels = map[string]string{
		"tg": "Telegram · RU",
		"x":  "X · EN",
		"li": "LinkedIn · EN",
		"ig": "Instagram",
	}
	channelLimits = map[string]int{"tg": 4096, "x": 280, "li": 3000, "ig": 2200}
	channelTarget = map[string]int{"tg": 1700, "x": 230, "li": 1100, "ig": 2200}
	stateLabels   = map[string]string{
		"review":    "На проверке",
		"scheduled": "Запланировано",
		"sending":   "Отправка",
		"test":      "Репетиция",
		"posted":    "Опубликовано",
		"rejected":  "Отложено",
		"unknown":   "Нужна сверка",
		"checked":   "Проверено",
		"exported":  "Экспортировано",
	}
	activeStates     = map[string]bool{"review": true, "scheduled": true, "sending": true, "unknown": true}
	kindLabels       = map[string]string{"research": "Исследования", "media": "Instagram"}
	kindOrder        = []string{"research", "media"}
	stateSections    = map[string]bool{"research": true, "media": true, "archive": true, "summary": true, "all": true}
	integrationNames = []string{
		"Hermes Gateway",
		"DeepSeek",
		"Immich",
		"Ollama",
		"Уведомления Telegram",
	}
	jobLabels   = map[string]string{"done": "Готово", "queued": "В очереди", "running": "В работе"}
	jobPrefixes = []string{
		"Нет новых подходящих кадров",
		"Проверьте Hermes и источник",
		"Проверьте Immich и ключ",
		"Файл больше 600 МБ",
		"Пустой результат FFmpeg",
		"Проверьте доступ к оригиналам Immich",
		"Сбой обработки медиа",
		"Прервано при перезапуске",
	}
	weekdays = []string{"", "Пн", "Вт", "Ср", "Чт", "Пт", "Сб", "Вс"}

	jobPartialRe  = regexp.MustCompile(`^Готово (\p{Nd}{1,5}) из (\p{Nd}{1,5}) · (.*)$`)
	jobProgressRe = regexp.MustCompile(`^(?:Чтение ленты Immich|Просмотрено в Immich · \p{Nd}{1,9}|Обработка подборки \p{Nd}{1,5} из \p{Nd}{1,5})$`)
	slotDayRe     = regexp.MustCompile(`^[0-7]$`)
)

func channelsOf(kind string) []string {
	if kind == "media" {
		return []string{"ig"}
	}
	return []string{"tg", "x", "li"}
}

func fieldOr(object map[string]any, key string, def any) any {
	if value, ok := object[key]; ok {
		return value
	}
	return def
}

type variantJSON struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Text   string `json:"text"`
	Target int    `json:"target"`
	Limit  int    `json:"limit"`
}

// cardJSON — карточка поста для виджета Studio (studio.py::card).
type cardJSON struct {
	ID         any           `json:"id"`
	Rev        any           `json:"rev"`
	Key        string        `json:"key"`
	SourceLink string        `json:"sourceLink"`
	Title      string        `json:"title"`
	State      string        `json:"state"`
	Label      string        `json:"label"`
	Kind       string        `json:"kind"`
	Section    string        `json:"section"`
	KindLabel  string        `json:"kindLabel"`
	Due        any           `json:"due"`
	Count      int           `json:"count"`
	Source     string        `json:"source"`
	Check      string        `json:"check"`
	Next       string        `json:"next"`
	Variants   []variantJSON `json:"variants"`
}

func cardOf(post map[string]any) (cardJSON, error) {
	id, hasID := post["id"]
	if !hasID {
		return cardJSON{}, fmt.Errorf("homeapp: card: нет id")
	}
	rev, hasRev := post["rev"]
	if !hasRev {
		return cardJSON{}, fmt.Errorf("homeapp: card: нет rev")
	}
	state, ok := post["state"].(string)
	if !ok {
		return cardJSON{}, fmt.Errorf("homeapp: card: state не строка (%T)", post["state"])
	}
	kind, ok := post["kind"].(string)
	if !ok {
		return cardJSON{}, fmt.Errorf("homeapp: card: kind не строка (%T)", post["kind"])
	}
	labelKind, known := kindLabels[kind]
	if !known {
		return cardJSON{}, fmt.Errorf("homeapp: card: неизвестный kind %q", kind)
	}
	data, ok := post["data"].(map[string]any)
	if !ok {
		return cardJSON{}, fmt.Errorf("homeapp: card: data не объект (%T)", post["data"])
	}
	due, hasDue := post["due"]
	if !hasDue {
		due = nil
	}
	count := 0
	if files, hasFiles := data["files"]; hasFiles {
		n, err := pyLen(files)
		if err != nil {
			return cardJSON{}, err
		}
		count = n
	}
	sourceText := pyStr(fieldOr(data, "source", ""))
	sourceLink := ""
	if strings.HasPrefix(sourceText, "https://") {
		sourceLink = publicURL(pyRuneSlice(sourceText, 512))
	}
	variants := make([]variantJSON, 0, 3)
	for _, key := range channelsOf(kind) {
		limit := channelLimits[key]
		variants = append(variants, variantJSON{
			ID:     key,
			Label:  channelLabels[key],
			Text:   pyRuneSlice(pyStr(fieldOr(data, key, "")), limit),
			Target: channelTarget[key],
			Limit:  limit,
		})
	}
	falseyField := func(key string, limit int) string {
		value, has := data[key]
		if !has || !pyTruthy(value) {
			return ""
		}
		return pyRuneSlice(pyStr(value), limit)
	}
	section := "archive"
	if activeStates[state] {
		section = kind
	}
	label, ok := stateLabels[state]
	if !ok {
		label = "Нужна сверка"
	}
	return cardJSON{
		ID:         id,
		Rev:        rev,
		Key:        pyStr(id),
		SourceLink: sourceLink,
		Title:      pyRuneSlice(pyStr(fieldOr(data, "title", "")), 180),
		State:      state,
		Label:      label,
		Kind:       kind,
		Section:    section,
		KindLabel:  labelKind,
		Due:        due,
		Count:      count,
		Source:     falseyField("source", 512),
		Check:      falseyField("check", 1400),
		Next:       falseyField("next", 1200),
		Variants:   variants,
	}, nil
}

// jobJSON — карточка задания (studio.py::job_card).
type jobJSON struct {
	ID     any    `json:"id"`
	Kind   string `json:"kind"`
	Label  string `json:"label"`
	Status string `json:"status"`
	Retry  bool   `json:"retry"`
}

func jobCardOf(job map[string]any) (jobJSON, error) {
	id, hasID := job["id"]
	if !hasID {
		return jobJSON{}, fmt.Errorf("homeapp: job: нет id")
	}
	kind, ok := job["kind"].(string)
	if !ok {
		return jobJSON{}, fmt.Errorf("homeapp: job: kind не строка (%T)", job["kind"])
	}
	labelKind, known := kindLabels[kind]
	if !known {
		return jobJSON{}, fmt.Errorf("homeapp: job: неизвестный kind %q", kind)
	}
	status, ok := job["status"].(string)
	if !ok {
		return jobJSON{}, fmt.Errorf("homeapp: job: status не строка (%T)", job["status"])
	}
	prefix := ""
	if match := jobPartialRe.FindStringSubmatch(status); match != nil {
		prefix = "Готово " + match[1] + " из " + match[2] + " · "
		status = match[3]
	}
	runningLabel := jobLabels["running"]
	if kind == "media" && status == "running" {
		note := ""
		if raw, has := job["note"]; has && pyTruthy(raw) {
			text, ok := raw.(string)
			if !ok {
				return jobJSON{}, fmt.Errorf("homeapp: job: note не строка (%T)", raw)
			}
			note = text
		}
		if jobProgressRe.MatchString(note) {
			runningLabel = note
		}
	}
	lookup := func(key string) (string, bool) {
		if key == "running" {
			return runningLabel, true
		}
		value, ok := jobLabels[key]
		return value, ok
	}
	// Не раскрываем приватные заметки, исключения и строки апстримов.
	problem := "Ошибка задания"
	for _, candidate := range jobPrefixes {
		if strings.HasPrefix(status, candidate) {
			problem = candidate
			break
		}
	}
	text, knownStatus := lookup(status)
	if !knownStatus {
		text = problem
	}
	return jobJSON{
		ID:     id,
		Kind:   kind,
		Label:  labelKind,
		Status: prefix + text,
		Retry:  !knownStatus,
	}, nil
}

// scheduleOf — подпись слота (studio.py::schedule): [day, hour].
func scheduleOf(slot any) (string, error) {
	values, ok := slot.([]any)
	if !ok || len(values) != 2 {
		return "", fmt.Errorf("homeapp: слот не пара (%v)", slot)
	}
	day, ok := pyIntValue(values[0])
	if !ok {
		return "", fmt.Errorf("homeapp: день слота не int (%v)", values[0])
	}
	hour, ok := pyIntValue(values[1])
	if !ok {
		return "", fmt.Errorf("homeapp: час слота не int (%v)", values[1])
	}
	if day == 0 {
		return "Выключено", nil
	}
	if day < 1 || day > 7 {
		return "", fmt.Errorf("homeapp: день недели вне 1..7: %d", day)
	}
	return fmt.Sprintf("%s · %02d:00", weekdays[day], hour), nil
}

type integrationJSON struct {
	Name  string `json:"name"`
	Ready bool   `json:"ready"`
}

// stateResponse — ответ GET /studio/state (studio.py::studio_state).
type stateResponse struct {
	Posts        []cardJSON        `json:"posts"`
	Pages        any               `json:"pages"`
	Page         any               `json:"page"`
	PublicURL    string            `json:"publicUrl"`
	Jobs         []jobJSON         `json:"jobs"`
	Zone         any               `json:"zone"`
	Slots        map[string]any    `json:"slots"`
	Research     string            `json:"research"`
	Media        string            `json:"media"`
	Integrations []integrationJSON `json:"integrations"`
	Hermes       bool              `json:"hermes"`
	Immich       bool              `json:"immich"`
	Writes       bool              `json:"writes"`
}

func (a *api) studioState(w http.ResponseWriter, r *http.Request) *httpErr {
	q := r.URL.Query()
	page := int64(1)
	if raw, has := queryValue(q, "page"); has {
		value, ok := laxInt(raw)
		if !ok || value < 1 || value > 1000000 {
			return invalidRequest()
		}
		page = value
	}
	section := "all"
	if raw, has := queryValue(q, "section"); has {
		section = raw
	}
	if !stateSections[section] {
		return invalidRequest()
	}
	search := ""
	if raw, has := queryValue(q, "q"); has {
		search = raw
	}
	if utf8.RuneCountInString(search) > 180 {
		return invalidRequest()
	}
	status := "all"
	if raw, has := queryValue(q, "status"); has {
		status = raw
	}
	if utf8.RuneCountInString(status) > 16 {
		return invalidRequest()
	}
	if status != "all" {
		if _, known := stateLabels[status]; !known {
			return fail(http.StatusUnprocessableEntity, "invalid status")
		}
	}
	params := url.Values{}
	params.Set("page", strconv.FormatInt(page, 10))
	params.Set("section", section)
	params.Set("q", search)
	params.Set("status", status)
	s, e := a.hubState(params)
	if e != nil {
		return e
	}
	postsRaw, ok := s["posts"].([]any)
	if !ok {
		return internalErr(fmt.Errorf("homeapp: state: posts не список (%T)", s["posts"]))
	}
	posts := make([]map[string]any, 0, len(postsRaw))
	for _, raw := range postsRaw {
		post, ok := raw.(map[string]any)
		if !ok {
			return internalErr(fmt.Errorf("homeapp: state: пост не объект (%T)", raw))
		}
		kind, ok := post["kind"].(string)
		if !ok {
			return internalErr(fmt.Errorf("homeapp: state: kind поста не строка (%T)", post["kind"]))
		}
		if _, known := kindLabels[kind]; known {
			posts = append(posts, post)
		}
	}
	rows := make([]cardJSON, 0, len(posts))
	var pagesOut any
	var pageOut any
	if _, hasPages := s["pages"]; !hasPages {
		// Старый hub отдаёт непагинированный снимок: фильтруем и режем сами.
		needle := strings.ToLower(strings.TrimSpace(search))
		filtered := make([]cardJSON, 0, len(posts))
		for _, post := range posts {
			card, err := cardOf(post)
			if err != nil {
				return internalErr(err)
			}
			if section != "all" && card.Section != section {
				continue
			}
			if status != "all" && card.State != status {
				continue
			}
			if !cardMatches(card, needle) {
				continue
			}
			filtered = append(filtered, card)
		}
		pages := (len(filtered) + 11) / 12
		if pages < 1 {
			pages = 1
		}
		if page > int64(pages) {
			page = int64(pages)
		}
		start := int(12 * (page - 1))
		end := start + 12
		if start > len(filtered) {
			start = len(filtered)
		}
		if end > len(filtered) {
			end = len(filtered)
		}
		rows = filtered[start:end]
		pagesOut = pages
		pageOut = page
	} else {
		pagesOut = s["pages"]
		var hasPage bool
		pageOut, hasPage = s["page"]
		if !hasPage {
			return internalErr(fmt.Errorf("homeapp: state: нет page"))
		}
		for _, post := range posts {
			card, err := cardOf(post)
			if err != nil {
				return internalErr(err)
			}
			rows = append(rows, card)
		}
	}
	jobsRaw, ok := s["jobs"].([]any)
	if !ok {
		return internalErr(fmt.Errorf("homeapp: state: jobs не список (%T)", s["jobs"]))
	}
	jobs := make([]jobJSON, 0, len(jobsRaw))
	for _, raw := range jobsRaw {
		job, ok := raw.(map[string]any)
		if !ok {
			return internalErr(fmt.Errorf("homeapp: state: job не объект (%T)", raw))
		}
		kind, ok := job["kind"].(string)
		if !ok {
			return internalErr(fmt.Errorf("homeapp: state: kind задания не строка (%T)", job["kind"]))
		}
		if _, known := kindLabels[kind]; !known {
			continue
		}
		card, err := jobCardOf(job)
		if err != nil {
			return internalErr(err)
		}
		jobs = append(jobs, card)
	}
	flags := map[string]any{}
	if raw, has := s["integrations"]; has {
		value, ok := raw.(map[string]any)
		if !ok {
			return internalErr(fmt.Errorf("homeapp: state: integrations не объект (%T)", raw))
		}
		flags = value
	}
	publicSource := a.cfg.env("STUDIO_PUBLIC_URL")
	if publicSource == "" {
		if raw, has := s["publicUrl"]; has {
			text, ok := raw.(string)
			if !ok {
				return internalErr(fmt.Errorf("homeapp: state: publicUrl не строка (%T)", raw))
			}
			publicSource = text
		}
	}
	zone, hasZone := s["zone"]
	if !hasZone {
		return internalErr(fmt.Errorf("homeapp: state: нет zone"))
	}
	researchSlot, hasResearch := s["research"]
	mediaSlot, hasMedia := s["media"]
	if !hasResearch || !hasMedia {
		return internalErr(fmt.Errorf("homeapp: state: нет research или media"))
	}
	researchText, err := scheduleOf(researchSlot)
	if err != nil {
		return internalErr(err)
	}
	mediaText, err := scheduleOf(mediaSlot)
	if err != nil {
		return internalErr(err)
	}
	integrations := make([]integrationJSON, 0, len(integrationNames))
	for _, name := range integrationNames {
		integrations = append(integrations, integrationJSON{Name: name, Ready: pyTruthy(flags[name])})
	}
	slots := make(map[string]any, len(kindOrder))
	for _, kind := range kindOrder {
		value, has := s[kind]
		if !has {
			return internalErr(fmt.Errorf("homeapp: state: нет %s", kind))
		}
		slots[kind] = value
	}
	response := stateResponse{
		Posts:        rows,
		Pages:        pagesOut,
		Page:         pageOut,
		PublicURL:    publicURL(strings.TrimRight(publicSource, "/")),
		Jobs:         jobs,
		Zone:         zone,
		Slots:        slots,
		Research:     researchText,
		Media:        mediaText,
		Integrations: integrations,
		Hermes:       pyTruthy(flags["Hermes Gateway"]),
		Immich:       pyTruthy(flags["Immich"]),
		Writes:       a.cfg.env("HOMEAPP_OWNER_WRITES") == "1",
	}
	jsonx.Write(w, http.StatusOK, "", response)
	return nil
}

func cardMatches(card cardJSON, needle string) bool {
	texts := []string{card.Title, card.Source, card.Check}
	for _, variant := range card.Variants {
		texts = append(texts, variant.Text)
	}
	for _, text := range texts {
		if strings.Contains(strings.ToLower(text), needle) {
			return true
		}
	}
	return false
}

// current — проверка, что пост существует, нужного вида и не изменился
// после прочитанной ревизии (studio.py::current).
func (a *api) current(postID, rev int64) (map[string]any, *httpErr) {
	params := url.Values{}
	params.Set("id", strconv.FormatInt(postID, 10))
	s, e := a.hubState(params)
	if e != nil {
		return nil, e
	}
	postsRaw, ok := s["posts"].([]any)
	if !ok {
		return nil, internalErr(fmt.Errorf("homeapp: current: posts не список (%T)", s["posts"]))
	}
	var found map[string]any
	for _, raw := range postsRaw {
		post, ok := raw.(map[string]any)
		if !ok {
			return nil, internalErr(fmt.Errorf("homeapp: current: пост не объект (%T)", raw))
		}
		kind, ok := post["kind"].(string)
		if !ok {
			return nil, internalErr(fmt.Errorf("homeapp: current: kind поста не строка (%T)", post["kind"]))
		}
		if _, known := kindLabels[kind]; !known {
			continue
		}
		id, ok := pyIntValue(post["id"])
		if !ok {
			return nil, internalErr(fmt.Errorf("homeapp: current: id не int (%T)", post["id"]))
		}
		if id == postID {
			found = post
			break
		}
	}
	if found == nil {
		return nil, fail(http.StatusNotFound, "post not found")
	}
	currentRev, ok := pyIntValue(found["rev"])
	if !ok {
		return nil, internalErr(fmt.Errorf("homeapp: current: rev не int (%T)", found["rev"]))
	}
	if currentRev != rev {
		return nil, fail(http.StatusConflict, "post changed")
	}
	return found, nil
}

var transitionSource = map[string]string{
	"reject":  "review",
	"restore": "rejected",
	"cancel":  "scheduled",
}

type actionBody struct {
	Action string `json:"action"`
	ID     int64  `json:"id"`
	Rev    int64  `json:"rev"`
}

func writeOK(w http.ResponseWriter) *httpErr {
	jsonx.Write(w, http.StatusOK, "", map[string]bool{"ok": true})
	return nil
}

func (a *api) transition(w http.ResponseWriter, r *http.Request) *httpErr {
	postID, e := pathInt(r, "post_id")
	if e != nil {
		return e
	}
	obj, e := readBodyObject(r)
	if e != nil {
		return e
	}
	if !obj.only("action", "rev") {
		return invalidRequest()
	}
	action, ok := obj.str("action")
	if !ok {
		return invalidRequest()
	}
	expected, ok := transitionSource[action]
	if !ok {
		return invalidRequest()
	}
	rev, ok := obj.integer("rev")
	if !ok || rev < 1 {
		return invalidRequest()
	}
	post, e := a.current(postID, rev)
	if e != nil {
		return e
	}
	state, ok := post["state"].(string)
	if !ok {
		return internalErr(fmt.Errorf("homeapp: action: state не строка (%T)", post["state"]))
	}
	if state != expected {
		return fail(http.StatusConflict, "invalid transition")
	}
	if _, e := a.send(actionBody{Action: action, ID: postID, Rev: rev}); e != nil {
		return e
	}
	return writeOK(w)
}

type saveBody struct {
	Action string         `json:"action"`
	ID     int64          `json:"id"`
	Rev    int64          `json:"rev"`
	Copy   map[string]any `json:"copy"`
	Files  []any          `json:"files,omitempty"`
}

type saveResponse struct {
	OK       bool   `json:"ok"`
	Revision string `json:"revision"`
}

func (a *api) save(w http.ResponseWriter, r *http.Request) *httpErr {
	postID, e := pathInt(r, "post_id")
	if e != nil {
		return e
	}
	obj, e := readBodyObject(r)
	if e != nil {
		return e
	}
	if !obj.only("rev", "channel", "text") {
		return invalidRequest()
	}
	rev, ok := obj.integer("rev")
	if !ok || rev < 1 {
		return invalidRequest()
	}
	channel, ok := obj.str("channel")
	if !ok {
		return invalidRequest()
	}
	if channel != "tg" && channel != "li" && channel != "x" && channel != "ig" {
		return invalidRequest()
	}
	text, ok := obj.str("text")
	if !ok {
		return invalidRequest()
	}
	if length := utf8.RuneCountInString(text); length < 1 || length > 4096 {
		return invalidRequest()
	}
	post, e := a.current(postID, rev)
	if e != nil {
		return e
	}
	state, ok := post["state"].(string)
	if !ok {
		return internalErr(fmt.Errorf("homeapp: save: state не строка (%T)", post["state"]))
	}
	kind, ok := post["kind"].(string)
	if !ok {
		return internalErr(fmt.Errorf("homeapp: save: kind не строка (%T)", post["kind"]))
	}
	allowed := false
	for _, candidate := range channelsOf(kind) {
		if candidate == channel {
			allowed = true
			break
		}
	}
	if state != "review" || !allowed {
		return fail(http.StatusConflict, "not editable")
	}
	data, ok := post["data"].(map[string]any)
	if !ok {
		return internalErr(fmt.Errorf("homeapp: save: data не объект (%T)", post["data"]))
	}
	copyMap := make(map[string]any, 3)
	for _, key := range channelsOf(kind) {
		copyMap[key] = fieldOr(data, key, "")
	}
	copyMap[channel] = strings.TrimSpace(text)
	for _, key := range channelsOf(kind) {
		value, ok := copyMap[key].(string)
		if !ok {
			return fail(http.StatusUnprocessableEntity, "invalid copy")
		}
		length := utf8.RuneCountInString(strings.TrimSpace(value))
		if length < 1 || length > channelLimits[key] {
			return fail(http.StatusUnprocessableEntity, "invalid copy")
		}
	}
	body := saveBody{Action: "save", ID: postID, Rev: rev, Copy: copyMap}
	if kind == "media" {
		filesRaw, has := data["files"]
		if !has || !pyTruthy(filesRaw) {
			return fail(http.StatusConflict, "invalid attachments")
		}
		files, ok := filesRaw.([]any)
		if !ok {
			return fail(http.StatusConflict, "invalid attachments")
		}
		seen := make(map[string]bool, len(files))
		for _, item := range files {
			key := pyStr(item)
			if seen[key] {
				return fail(http.StatusConflict, "invalid attachments")
			}
			seen[key] = true
		}
		body.Files = files
	}
	if _, e := a.send(body); e != nil {
		return e
	}
	jsonx.Write(w, http.StatusOK, "", saveResponse{
		OK:       true,
		Revision: fmt.Sprintf("%d-%d", postID, rev+1),
	})
	return nil
}

type generateBody struct {
	Action string `json:"action"`
	Kind   string `json:"kind"`
	Note   string `json:"note"`
}

// ready — проверка настроек источника для вида задания (studio.py::ready).
func ready(s map[string]any, kind string) *httpErr {
	flags, ok := s["integrations"].(map[string]any)
	if !ok {
		return internalErr(fmt.Errorf("homeapp: ready: integrations не объект (%T)", s["integrations"]))
	}
	required := "Hermes Gateway"
	if kind == "media" {
		required = "Immich"
	}
	if !pyTruthy(flags[required]) {
		return fail(http.StatusConflict, "source not configured")
	}
	return nil
}

func (a *api) generate(w http.ResponseWriter, r *http.Request) *httpErr {
	obj, e := readBodyObject(r)
	if e != nil {
		return e
	}
	if !obj.only("kind", "note") {
		return invalidRequest()
	}
	kind, ok := obj.str("kind")
	if !ok {
		return invalidRequest()
	}
	if kind != "paper" && kind != "project" && kind != "win" && kind != "media" {
		return invalidRequest()
	}
	note, ok := obj.str("note")
	if !ok {
		return invalidRequest()
	}
	if utf8.RuneCountInString(note) > 1800 {
		return invalidRequest()
	}
	note = strings.TrimSpace(note)
	if (kind == "media" && note != "") || ((kind == "project" || kind == "win") && note == "") {
		return fail(http.StatusUnprocessableEntity, "check note")
	}
	s, e := a.hubState(url.Values{"section": []string{"summary"}})
	if e != nil {
		return e
	}
	if e := ready(s, kind); e != nil {
		return e
	}
	sendKind, sendNote := "research", "/"+kind+" "+note
	if kind == "media" {
		sendKind, sendNote = "media", ""
	}
	if _, e := a.send(generateBody{Action: "generate", Kind: sendKind, Note: sendNote}); e != nil {
		return e
	}
	return writeOK(w)
}

type retryBody struct {
	Action string `json:"action"`
	ID     int64  `json:"id"`
}

func (a *api) retry(w http.ResponseWriter, r *http.Request) *httpErr {
	obj, e := readBodyObject(r)
	if e != nil {
		return e
	}
	if !obj.only("id") {
		return invalidRequest()
	}
	id, ok := obj.integer("id")
	if !ok || id < 1 {
		return invalidRequest()
	}
	s, e := a.hubState(url.Values{"section": []string{"summary"}})
	if e != nil {
		return e
	}
	jobsRaw, ok := s["jobs"].([]any)
	if !ok {
		return internalErr(fmt.Errorf("homeapp: retry: jobs не список (%T)", s["jobs"]))
	}
	var job map[string]any
	for _, raw := range jobsRaw {
		candidate, ok := raw.(map[string]any)
		if !ok {
			return internalErr(fmt.Errorf("homeapp: retry: job не объект (%T)", raw))
		}
		kind, ok := candidate["kind"].(string)
		if !ok {
			return internalErr(fmt.Errorf("homeapp: retry: kind задания не строка (%T)", candidate["kind"]))
		}
		if _, known := kindLabels[kind]; !known {
			continue
		}
		candidateID, ok := pyIntValue(candidate["id"])
		if !ok {
			return internalErr(fmt.Errorf("homeapp: retry: id задания не int (%T)", candidate["id"]))
		}
		if candidateID == id {
			job = candidate
			break
		}
	}
	if job == nil {
		return fail(http.StatusConflict, "not retryable")
	}
	card, err := jobCardOf(job)
	if err != nil {
		return internalErr(err)
	}
	if !card.Retry {
		return fail(http.StatusConflict, "not retryable")
	}
	kind, _ := job["kind"].(string)
	if e := ready(s, kind); e != nil {
		return e
	}
	if _, e := a.send(retryBody{Action: "retry", ID: id}); e != nil {
		return e
	}
	return writeOK(w)
}

type slotBody struct {
	Action   string `json:"action"`
	Kind     string `json:"kind"`
	Slot     []int  `json:"slot"`
	Previous []int  `json:"previous"`
}

func (a *api) slot(w http.ResponseWriter, r *http.Request) *httpErr {
	obj, e := readBodyObject(r)
	if e != nil {
		return e
	}
	if !obj.only("kind", "day", "hour", "oldDay", "oldHour") {
		return invalidRequest()
	}
	kind, ok := obj.str("kind")
	if !ok || (kind != "research" && kind != "media") {
		return invalidRequest()
	}
	day, ok := obj.str("day")
	if !ok || !slotDayRe.MatchString(day) {
		return invalidRequest()
	}
	hour, ok := obj.integer("hour")
	if !ok || hour < 0 || hour > 23 {
		return invalidRequest()
	}
	oldDay, ok := obj.integer("oldDay")
	if !ok || oldDay < 0 || oldDay > 7 {
		return invalidRequest()
	}
	oldHour, ok := obj.integer("oldHour")
	if !ok || oldHour < 0 || oldHour > 23 {
		return invalidRequest()
	}
	body := slotBody{
		Action:   "slot",
		Kind:     kind,
		Slot:     []int{int(day[0] - '0'), int(hour)},
		Previous: []int{int(oldDay), int(oldHour)},
	}
	if _, e := a.send(body); e != nil {
		return e
	}
	return writeOK(w)
}
