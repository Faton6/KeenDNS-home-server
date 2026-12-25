package hub

// study_workers.go — воркеры viblearn (порт hub/study.py: generate, remind и
// циклы study.start()): генерация уроков через DeepSeek, напоминания по
// studyClock с Web Push, синхронизация с GitHub. Каждый *Once — один шаг
// цикла; StartStudy запускает циклы (generate 5 с, remind 60 с, sync 300 с).

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/Faton6/home-lab/internal/jsonx"
)

// errStudyArchived — курс ушёл в архив во время генерации: статус возвращён в
// queued, уведомление «Курс готов» не отправляется (return внутри try).
var errStudyArchived = errors.New("hub: study: курс в архиве")

// StartStudy — study.start(): запускает фоновые циклы viblearn и сразу
// возвращается; циклы живут до отмены ctx.
func (a *App) StartStudy(ctx context.Context) {
	go a.loop(ctx, 5*time.Second, a.studyGenerate)
	go a.loop(ctx, 60*time.Second, a.studyRemind)
	go a.loop(ctx, 300*time.Second, a.studySync)
}

// studyGenerateOnce — один шаг study.generate() для цикла/тестов.
func (a *App) studyGenerateOnce(ctx context.Context) {
	if err := a.studyGenerate(ctx); err != nil && ctx.Err() == nil {
		log.Printf("hub: studyGenerateOnce: %T", err)
	}
}

// studyGenerate — study.generate(): берёт первый queued-курс (не архивный),
// помечает running, достраивает план (outline) и уроки с индекса done
// (lesson), после чего статус ready и brief очищается; ошибки → статус
// failed с текстом по типу (HTTP DeepSeek / таймаут / формат).
func (a *App) studyGenerate(ctx context.Context) error {
	var (
		found        bool
		cid          int64
		title, brief string
		total, done  int64
		planRaw      sql.NullString
	)
	err := a.store.writeTx(ctx, func(conn *sql.Conn) error {
		var id, totalV sql.NullInt64
		var titleV, briefV, planV sql.NullString
		err := conn.QueryRowContext(ctx,
			"SELECT id,title,brief,total,plan FROM courses WHERE status='queued' AND archived=0 ORDER BY id LIMIT 1").
			Scan(&id, &titleV, &briefV, &totalV, &planV)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		cid = id.Int64
		title, brief = titleV.String, briefV.String
		planRaw = planV
		total = totalV.Int64
		if _, err := conn.ExecContext(ctx, "UPDATE courses SET status='running' WHERE id=?", cid); err != nil {
			return err
		}
		return conn.QueryRowContext(ctx, "SELECT count(*) FROM lessons WHERE cid=?", cid).Scan(&done)
	})
	if err != nil || !found {
		return err
	}
	if err := a.studyGenerateRun(ctx, cid, title, brief, total, planRaw, done); err != nil {
		if errors.Is(err, errStudyArchived) {
			return nil
		}
		a.studyGenerateFail(ctx, cid, err)
		return nil
	}
	if a.notifyFn != nil {
		a.notifyFn(ctx, "Курс готов · "+title)
	}
	return nil
}

// studyGenerateRun — try-блок study.generate() после захвата курса.
func (a *App) studyGenerateRun(ctx context.Context, cid int64, title, brief string, total int64, planRaw sql.NullString, done int64) error {
	if !planRaw.Valid {
		return errBadRequest // json.loads(None) → TypeError
	}
	decoded, err := decodeJSON([]byte(planRaw.String))
	if err != nil {
		return err // битый plan — как JSONDecodeError в Python
	}
	var plan []any
	if list, ok := decoded.([]any); ok {
		plan = list
	} else if jsonTruthy(decoded) {
		return fmt.Errorf("hub: study: plan не список (%T)", decoded)
	}
	if len(plan) == 0 {
		course := map[string]any{"title": title, "brief": brief, "total": total}
		outline, err := a.ckOutline(ctx, course)
		if err != nil {
			return err
		}
		plan = outline
		raw, err := jsonx.Marshal(plan)
		if err != nil {
			return err
		}
		if err := a.store.writeTx(ctx, func(conn *sql.Conn) error {
			_, err := conn.ExecContext(ctx, "UPDATE courses SET plan=? WHERE id=?", string(raw), cid)
			return err
		}); err != nil {
			return err
		}
	}
	course := map[string]any{"title": title, "brief": brief}
	for idx := done; idx < int64(len(plan)); idx++ {
		var archived bool
		err := a.store.readTx(ctx, func(conn *sql.Conn) error {
			var value sql.NullInt64
			if err := conn.QueryRowContext(ctx, "SELECT archived FROM courses WHERE id=?", cid).Scan(&value); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return errBadRequest // None[0] → TypeError
				}
				return err
			}
			archived = value.Valid && value.Int64 != 0
			return nil
		})
		if err != nil {
			return err
		}
		if archived {
			if err := a.store.writeTx(ctx, func(conn *sql.Conn) error {
				_, err := conn.ExecContext(ctx, "UPDATE courses SET status='queued' WHERE id=?", cid)
				return err
			}); err != nil {
				return err
			}
			return errStudyArchived
		}
		content, err := a.ckLesson(ctx, course, plan, int(idx))
		if err != nil {
			return err
		}
		contentRaw, err := jsonx.Marshal(content)
		if err != nil {
			return err
		}
		err = a.store.writeTx(ctx, func(conn *sql.Conn) error {
			if _, err := conn.ExecContext(ctx, "INSERT INTO lessons(cid,idx,content) VALUES(?,?,?)", cid, idx, string(contentRaw)); err != nil {
				return err
			}
			var snapshotRaw sql.NullString
			if err := conn.QueryRowContext(ctx, "SELECT plan FROM courses WHERE id=?", cid).Scan(&snapshotRaw); err != nil {
				return err
			}
			if !snapshotRaw.Valid {
				return errBadRequest
			}
			snapshotValue, err := decodeJSON([]byte(snapshotRaw.String))
			if err != nil {
				return err
			}
			snapshot, ok := snapshotValue.([]any)
			if !ok {
				return fmt.Errorf("hub: study: plan не список (%T)", snapshotValue)
			}
			if idx < 0 || idx >= int64(len(snapshot)) {
				return errBadRequest // IndexError snapshot[idx]
			}
			item, ok := snapshot[idx].(map[string]any)
			if !ok {
				return fmt.Errorf("hub: study: план урок не объект (%T)", snapshot[idx])
			}
			terms, has := content["terms"]
			if !has {
				terms = []any{}
			}
			item["terms"] = terms
			raw, err := jsonx.Marshal(snapshot)
			if err != nil {
				return err
			}
			_, err = conn.ExecContext(ctx, "UPDATE courses SET plan=? WHERE id=?", string(raw), cid)
			return err
		})
		if err != nil {
			return err
		}
	}
	return a.store.writeTx(ctx, func(conn *sql.Conn) error {
		_, err := conn.ExecContext(ctx, "UPDATE courses SET status='ready',brief='' WHERE id=?", cid)
		return err
	})
}

// studyGenerateFail — except-блок study.generate(): статус failed и текст
// ошибки по типу исключения (HTTPError / TimeoutError / прочее).
func (a *App) studyGenerateFail(ctx context.Context, cid int64, cause error) {
	message := "Проверьте доступ к DeepSeek и формат ответа."
	var httpErr *ckHTTPError
	var timeoutErr *ckTimeoutError
	if errors.As(cause, &httpErr) {
		message = "DeepSeek HTTP " + strconv.Itoa(httpErr.code) + ". Проверьте ключ, баланс и модель."
	} else if errors.As(cause, &timeoutErr) {
		message = "DeepSeek не ответил вовремя."
	}
	if err := a.store.writeTx(ctx, func(conn *sql.Conn) error {
		_, err := conn.ExecContext(ctx, "UPDATE courses SET status='failed',error=? WHERE id=?", message, cid)
		return err
	}); err != nil && ctx.Err() == nil {
		log.Printf("hub: studyGenerateFail: %T", err)
	}
}

// studyRemindOnce — один шаг study.remind() для цикла/тестов.
func (a *App) studyRemindOnce(ctx context.Context) {
	if err := a.studyRemind(ctx); err != nil && ctx.Err() == nil {
		log.Printf("hub: studyRemindOnce: %T", err)
	}
}

// studyRemind — study.remind(): если время ≥ studyClock, сегодня ещё не
// напоминали, есть due/new и (due > 0 или сегодня не было попыток) и есть
// устройства/Telegram-алерты — пишет studyNotice=today, шлёт notify и Web
// Push; на 404/410 подписка удаляется.
func (a *App) studyRemind(ctx context.Context) error {
	var (
		skip    bool
		message string
		devices []any
	)
	err := a.store.writeTx(ctx, func(conn *sql.Conn) error {
		clockRaw, err := a.setting(ctx, conn, "studyClock", "19:00")
		if err != nil {
			return err
		}
		if !pyTruthy(clockRaw) {
			skip = true
			return nil
		}
		clock, ok := clockRaw.(string)
		if !ok {
			return fmt.Errorf("hub: study: studyClock не строка (%T)", clockRaw) // TypeError при <
		}
		if a.now().Format("15:04") < clock {
			skip = true
			return nil
		}
		noticeRaw, err := a.setting(ctx, conn, "studyNotice", "")
		if err != nil {
			return err
		}
		today := a.studyToday()
		if notice, ok := noticeRaw.(string); ok && notice == today {
			skip = true
			return nil
		}
		summary, err := a.studySummary(ctx, conn)
		if err != nil {
			return err
		}
		due, newCount := summaryCount(summary, "due"), summaryCount(summary, "new")
		if due == 0 && newCount == 0 {
			skip = true
			return nil
		}
		if due == 0 {
			var one int
			err := conn.QueryRowContext(ctx, "SELECT 1 FROM attempts WHERE day=?", today).Scan(&one)
			if err == nil {
				skip = true
				return nil
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		devicesRaw, err := a.setting(ctx, conn, "devices", []any{})
		if err != nil {
			return err
		}
		deviceList, ok := devicesRaw.([]any)
		if !ok {
			if pyTruthy(devicesRaw) {
				return fmt.Errorf("hub: study: devices не список (%T)", devicesRaw)
			}
			deviceList = []any{}
		}
		if len(deviceList) == 0 {
			bot, owner := a.Alerts()
			if bot == "" || owner == "" {
				skip = true
				return nil
			}
		}
		if err := putSetting(ctx, conn, "studyNotice", today); err != nil {
			return err
		}
		devices = deviceList
		message = fmt.Sprintf("Время для занятия. Повторить уроков — %d, новых — %d.", due, newCount)
		return nil
	})
	if err != nil || skip {
		return err
	}
	if a.notifyFn != nil {
		a.notifyFn(ctx, message)
	}
	for _, subRaw := range devices {
		if a.env("PUSH_CONTACT") == "" {
			break
		}
		sub, ok := subRaw.(map[string]any)
		if !ok {
			log.Printf("hub: push %T", errors.New("hub: push: подписка не объект"))
			continue
		}
		status, err := a.pushNotify(ctx, sub, message)
		if err != nil {
			log.Printf("hub: push %T", err)
			continue
		}
		if status < 200 || status > 299 {
			if status == http.StatusNotFound || status == http.StatusGone {
				if err := a.pushDeleteDevice(ctx, sub); err != nil && ctx.Err() == nil {
					log.Printf("hub: push delete: %T", err)
				}
			}
			log.Printf("hub: push HTTP %d", status)
		}
	}
	return nil
}

// summaryCount — целочисленное поле summary (studySummary/orderedObject).
func summaryCount(summary *orderedObject, key string) int {
	value, _ := summary.values[key].(int)
	return value
}

// pushDeleteDevice — удалить подписку из settings.devices по глубокому
// равенству (s != sub в Python).
func (a *App) pushDeleteDevice(ctx context.Context, sub map[string]any) error {
	return a.store.writeTx(ctx, func(conn *sql.Conn) error {
		devicesRaw, err := a.setting(ctx, conn, "devices", []any{})
		if err != nil {
			return err
		}
		list, ok := devicesRaw.([]any)
		if !ok {
			list = []any{}
		}
		kept := make([]any, 0, len(list))
		for _, item := range list {
			if !pyEqual(item, sub) {
				kept = append(kept, item)
			}
		}
		return putSetting(ctx, conn, "devices", kept)
	})
}

// studySyncOnce — один шаг study.sync() для цикла/тестов.
func (a *App) studySyncOnce(ctx context.Context) {
	if err := a.studySync(ctx); err != nil && ctx.Err() == nil {
		log.Printf("hub: studySyncOnce: %T", err)
	}
}
