package homeapp

import (
	"crypto/hmac"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// calendar_feed.py: приватная iCal-проекция /calendar/{token}.ics.
const icalStamp = "20060102T150405Z"

// calendarLabels — kinds и подписи (порядок как в _LABELS).
var calendarLabels = []struct{ kind, label string }{
	{"research", "Исследование"},
	{"media", "Instagram"},
}

// pyStrictInt — значение, для которого Python type(x) is int:
// JSON-число без дробной части/экспоненты; bool и float не подходят.
func pyStrictInt(v any) (int64, bool) {
	switch x := v.(type) {
	case json.Number:
		s := string(x)
		digits := s
		if strings.HasPrefix(digits, "-") {
			digits = digits[1:]
		}
		if digits == "" {
			return 0, false
		}
		for i := 0; i < len(digits); i++ {
			if digits[i] < '0' || digits[i] > '9' {
				return 0, false
			}
		}
		n, err := strconv.ParseInt(s, 10, 64)
		return n, err == nil
	case int:
		return int64(x), true
	case int64:
		return x, true
	default:
		return 0, false
	}
}

// pyJSONNumber — значение, для которого Python type(x) in (int, float).
func pyJSONNumber(v any) (float64, bool) {
	switch x := v.(type) {
	case json.Number:
		f, err := strconv.ParseFloat(string(x), 64)
		if err != nil {
			return 0, false
		}
		return f, true
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	default:
		return 0, false
	}
}

// hubZone — _hub_zone из calendar_feed.py: без tzdata безопасны только
// фиксированные смещения hub по умолчанию (Europe/Istanbul → +03:00, UTC),
// любое другое имя → 502 "studio time zone unavailable".
func hubZone(value any) (*time.Location, *httpErr) {
	name, ok := value.(string)
	if !ok {
		return nil, fail(http.StatusBadGateway, "studio time zone unavailable")
	}
	switch name {
	case "Europe/Istanbul":
		return time.FixedZone("Europe/Istanbul", 3*3600), nil
	case "UTC":
		return time.UTC, nil
	default:
		return nil, fail(http.StatusBadGateway, "studio time zone unavailable")
	}
}

// calendarFeed — _calendar(state, now): события подготовки и публикации
// в окне [now, now+8 недель), CRLF, без текста апстрима.
func calendarFeed(state map[string]any, now time.Time) (string, *httpErr) {
	now = now.UTC().Truncate(time.Second)
	until := now.Add(8 * 7 * 24 * time.Hour)
	zoneValue, hasZone := state["zone"]
	if !hasZone {
		zoneValue = "Europe/Istanbul"
	}
	zone, e := hubZone(zoneValue)
	if e != nil {
		return "", e
	}

	// Сегодняшняя гражданская дата в зоне hub.
	ty, tm, td := now.In(zone).Date()
	today := time.Date(ty, tm, td, 0, 0, 0, 0, time.UTC)
	weekday := int(today.Weekday())
	if weekday == 0 {
		weekday = 7 // ISO: 1..7, воскресенье = 7
	}

	type calendarEvent struct {
		start time.Time
		uid   string
		label string
	}
	events := make([]calendarEvent, 0, 18)

	for _, entry := range calendarLabels {
		slotRaw, has := state[entry.kind]
		if !has {
			continue
		}
		slot, ok := slotRaw.([]any)
		if !ok || len(slot) != 2 {
			continue
		}
		day, okDay := pyStrictInt(slot[0])
		hour, okHour := pyStrictInt(slot[1])
		if !okDay || !okHour || day < 1 || day > 7 || hour < 0 || hour > 23 {
			continue
		}
		offset := int(((day-int64(weekday))%7 + 7) % 7)
		first := today.AddDate(0, 0, offset)
		for week := 0; week <= 8; week++ {
			date := first.AddDate(0, 0, 7*week)
			start := time.Date(date.Year(), date.Month(), date.Day(), int(hour), 0, 0, 0, zone).UTC()
			if !start.Before(now) && start.Before(until) {
				events = append(events, calendarEvent{
					start: start,
					uid:   fmt.Sprintf("prep-%s-%s", entry.kind, date.Format("2006-01-02")),
					label: "Подготовка · " + entry.label,
				})
			}
		}
	}

	mode := "Репетиция"
	if live, ok := state["live"].(bool); ok && live {
		mode = "Публикация"
	}
	if postsRaw, has := state["posts"]; has {
		posts, ok := postsRaw.([]any)
		if !ok {
			return "", internalErr(fmt.Errorf("homeapp: calendar: posts не список (%T)", postsRaw))
		}
		for _, rawPost := range posts {
			post, ok := rawPost.(map[string]any)
			if !ok {
				return "", internalErr(fmt.Errorf("homeapp: calendar: пост не объект (%T)", rawPost))
			}
			kindRaw := post["kind"]
			switch kindRaw.(type) {
			case []any, map[string]any:
				// kind not in _LABELS с нехешируемым значением → TypeError в Python
				return "", internalErr(fmt.Errorf("homeapp: calendar: kind не хешируется"))
			}
			kind, kindIsString := kindRaw.(string)
			label := ""
			knownKind := false
			if kindIsString {
				for _, entry := range calendarLabels {
					if entry.kind == kind {
						label = entry.label
						knownKind = true
						break
					}
				}
			}
			stateName, _ := post["state"].(string)
			if stateName != "scheduled" || !knownKind {
				continue
			}
			pid, pidOK := pyStrictInt(post["id"])
			due, dueOK := pyJSONNumber(post["due"])
			// int64-значения всегда < 2^63; большие числа не разбираются
			// pyStrictInt и отбрасываются, как в Python (pid < 2**63).
			if !pidOK || pid <= 0 || !dueOK {
				continue
			}
			if float64(now.Unix()) <= due && due < float64(until.Unix()) {
				start := time.Unix(int64(math.Trunc(due)), 0).UTC()
				events = append(events, calendarEvent{
					start: start,
					uid:   fmt.Sprintf("release-%d", pid),
					label: mode + " · " + label,
				})
			}
		}
	}

	sort.Slice(events, func(i, j int) bool {
		if !events[i].start.Equal(events[j].start) {
			return events[i].start.Before(events[j].start)
		}
		if events[i].uid != events[j].uid {
			return events[i].uid < events[j].uid
		}
		return events[i].label < events[j].label
	})

	lines := []string{"BEGIN:VCALENDAR", "VERSION:2.0", "PRODID:-//Homeapp//Studio//RU"}
	for _, event := range events {
		lines = append(lines,
			"BEGIN:VEVENT",
			"UID:"+event.uid+"@studio.homeapp",
			"DTSTAMP:"+now.Format(icalStamp),
			"DTSTART:"+event.start.Format(icalStamp),
			"DTEND:"+event.start.Add(time.Minute).Format(icalStamp),
			"SUMMARY:"+event.label,
			"END:VEVENT",
		)
	}
	lines = append(lines, "END:VCALENDAR", "")
	return strings.Join(lines, "\r\n"), nil
}

// calendar — GET /calendar/{token}.ics: отдельный read-only секрет,
// 404 при несовпадении (или совпадении с другими токенами), без access-логов.
func (a *api) calendar(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	if !strings.HasSuffix(token, ".ics") {
		writeHTTPErr(w, fail(http.StatusNotFound, "Not Found"))
		return
	}
	token = strings.TrimSuffix(token, ".ics")
	expected := a.cfg.env("HOMEAPP_CALENDAR_TOKEN")
	if utf8.RuneCountInString(expected) < 32 ||
		!hmac.Equal([]byte(token), []byte(expected)) ||
		hmac.Equal([]byte(expected), []byte(a.cfg.env("HOMEAPP_WIDGET_TOKEN"))) ||
		hmac.Equal([]byte(expected), []byte(a.cfg.env("STUDIO_SERVICE_TOKEN"))) {
		writeHTTPErr(w, fail(http.StatusNotFound, "Not Found"))
		return
	}
	state, e := a.hubRequest("/state", nil)
	if e != nil {
		writeHTTPErr(w, e)
		return
	}
	feed, e := calendarFeed(state, time.Now().UTC())
	if e != nil {
		writeHTTPErr(w, e)
		return
	}
	w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(feed))
}
