package parity

// Матрица HTTP-кейсов дифференциальной сверки hub: Go (internal/hub) против
// Python-эталона (hub/server.py). Все кейсы выполняются по порядку на обоих
// серверах с одинаковыми начальными данными; мутации (сессии, посты,
// настройки, курсы) зеркальны, поэтому состояние серверов остаётся
// сопоставимым на каждом шаге.
//
// Данные готовит hub_test.go: seed Python-хаба (init + /study op=demo),
// затем одинаковые фикстуры (посты/задания/media-файлы) копируются Go.

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

// Константы окружения и фикстур (используются hub_test.go и hub_cases.go).
const (
	hubPassword  = "parity-hub-password-1234"
	hubPublicURL = "https://hub.example"

	// media-файлы в DATA/media (имена по шаблону /media/<32hex>.(jpg|mp4)).
	hubMediaJPG1 = "0123456789abcdef0123456789abcdef.jpg"
	hubMediaJPG2 = "fedcba9876543210fedcba9876543210.jpg"
	hubMediaMP4  = "11111111111111111111111111111111.mp4"
)

func mustJSON(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

// hubTicket — publish.ticket(HUB_PASSWORD, name, exp): hex(HMAC-SHA256).
func hubTicket(name string, exp int64) string {
	mac := hmac.New(sha256.New, []byte(hubPassword))
	mac.Write([]byte(name + "/" + strconv.FormatInt(exp, 10)))
	return hex.EncodeToString(mac.Sum(nil))
}

// hubImportPacket — валидный пакет курса для POST /study op=import.
func hubImportPacket(theory string) map[string]any {
	lesson := func(title, goal string) map[string]any {
		quiz := make([]any, 0, 4)
		for i := 1; i <= 4; i++ {
			quiz = append(quiz, map[string]any{
				"question": "Вопрос " + strconv.Itoa(i) + " · " + title,
				"options":  []any{"Вариант A", "Вариант B", "Вариант C", "Вариант D"},
				"answer":   (i - 1) % 4,
				"why":      "Объяснение " + strconv.Itoa(i) + " для " + title + ".",
			})
		}
		return map[string]any{
			"title":    title,
			"goal":     goal,
			"theory":   theory + " " + title,
			"example":  "Фильтр нашёл 15 из 20 инцидентов при 60 предупреждениях.",
			"practice": "Посчитайте полноту и точность для 32 из 40.",
			"solution": "Полнота 80%, точность 40%.",
			"quiz":     quiz,
		}
	}
	return map[string]any{
		"version": 1,
		"slug":    "parity",
		"title":   "Parity Course",
		"lessons": []any{
			lesson("Parity One", "Первый навык"),
			lesson("Parity Two", "Второй навык"),
		},
	}
}

func hubCopyWith(tg, x, li string) map[string]any {
	return map[string]any{"tg": tg, "x": x, "li": li}
}

// hubCases собирает матрицу запросов. Порядок важен: сессия из /login
// переиспользуется через SaveCookie, посты проходят save/reject/restore/
// approve/cancel по возрастанию rev, затем создаются задания и меняются
// настройки, в конце — /logout и повторный /login.
func hubCases() []Case {
	now := time.Now()
	exp := now.Unix() + 3600
	due := float64(now.Unix() + 3600)
	mac := hubTicket(hubMediaJPG1, exp)
	badMAC := "0" + mac[1:]
	if badMAC == mac {
		badMAC = "1" + mac[1:]
	}
	expiredExp := now.Unix() - 7200
	expiredMAC := hubTicket(hubMediaJPG1, expiredExp)
	loginBody := mustJSON(map[string]any{"password": hubPassword})
	packet := hubImportPacket("Теория")
	importBody := mustJSON(map[string]any{"op": "import", "bundle": packet})
	importBody2 := mustJSON(map[string]any{"op": "import", "bundle": hubImportPacket("Теория обновлённая")})
	badPacket := hubImportPacket("Плохой пакет")
	badPacket["version"] = 2
	badImportBody := mustJSON(map[string]any{"op": "import", "bundle": badPacket})
	serviceAuth := map[string]string{"Authorization": "Bearer " + strings.Repeat("s", 64)}
	badServiceAuth := map[string]string{"Authorization": "Bearer " + strings.Repeat("x", 64)}
	catalogBody := mustJSON(map[string]any{"op": "catalog"})
	demoBody := mustJSON(map[string]any{"op": "demo"})
	saveCopy1 := hubCopyWith("Новый Telegram текст", "New X post", "New LinkedIn post")
	saveCopy2 := hubCopyWith("Новый Telegram текст 2", "New X post", "New LinkedIn post")

	var cases []Case
	add := func(c Case) { cases = append(cases, c) }

	// --- публичные маршруты (без сессии) ---
	add(Case{Method: "GET", Path: "/health"})
	add(Case{Method: "HEAD", Path: "/health"})
	add(Case{Method: "GET", Path: "/entry"})
	add(Case{Method: "GET", Path: "/"})
	add(Case{Method: "GET", Path: "/index.html"})
	add(Case{Method: "GET", Path: "/ui.js"})
	add(Case{Method: "GET", Path: "/ui.css"})
	add(Case{Method: "GET", Path: "/icon.svg"})
	add(Case{Method: "GET", Path: "/app.webmanifest"})
	add(Case{Method: "GET", Path: "/study.js"})
	add(Case{Method: "GET", Path: "/study.css"})
	add(Case{Method: "GET", Path: "/sw.js"})
	add(Case{Method: "GET", Path: "/favicon.ico"})
	add(Case{Method: "PUT", Path: "/state"})
	add(Case{Method: "GET", Path: "/state"})
	add(Case{Method: "GET", Path: "/connections"})
	add(Case{Method: "GET", Path: "/media/" + hubMediaJPG1})
	add(Case{Method: "GET", Path: "/export/1?rev=1"})

	// --- сервис-токен STUDIO_SERVICE_TOKEN (без сессии) ---
	add(Case{Method: "GET", Path: "/state", Headers: serviceAuth})
	add(Case{Method: "GET", Path: "/state", Headers: badServiceAuth})
	add(Case{Method: "GET", Path: "/connections", Headers: serviceAuth})
	add(Case{Method: "GET", Path: "/export/1?rev=1", Headers: serviceAuth})
	add(Case{Method: "POST", Path: "/study", Body: catalogBody, Headers: serviceAuth})
	add(Case{Method: "POST", Path: "/study", Body: demoBody, Headers: serviceAuth})

	// --- POST-проверки заголовков/тела и /login ---
	add(Case{Method: "POST", Path: "/login", Body: loginBody, Headers: map[string]string{"X-Home": ""}})
	add(Case{Method: "POST", Path: "/login", Body: loginBody, Headers: map[string]string{"Content-Type": "text/plain"}})
	add(Case{Method: "POST", Path: "/login", Body: mustJSON(map[string]any{"password": "wrong-password-0000"})})
	add(Case{Method: "POST", Path: "/login", Body: `{"nope":1}`})
	add(Case{Method: "POST", Path: "/login", Body: `[]`})
	add(Case{Method: "POST", Path: "/login", Body: `not json`})
	add(Case{Method: "POST", Path: "/login", Body: loginBody, SaveCookie: true})

	// --- /delivery: валидный билет, плохой HMAC, истёкший билет, чужое имя ---
	add(Case{Method: "GET", Path: "/delivery/" + strconv.FormatInt(exp, 10) + "/" + mac + "/" + hubMediaJPG1})
	add(Case{Method: "GET", Path: "/delivery/" + strconv.FormatInt(exp, 10) + "/" + badMAC + "/" + hubMediaJPG1})
	add(Case{Method: "GET", Path: "/delivery/" + strconv.FormatInt(expiredExp, 10) + "/" + expiredMAC + "/" + hubMediaJPG1})
	add(Case{Method: "GET", Path: "/delivery/" + strconv.FormatInt(exp, 10) + "/" + mac + "/" + hubMediaJPG2})

	// --- /state: все фильтры, q (кириллица casefold), page/size/status, quirks ---
	add(Case{Method: "GET", Path: "/state"})
	add(Case{Method: "GET", Path: "/state?section=active"})
	add(Case{Method: "GET", Path: "/state?section=archive"})
	add(Case{Method: "GET", Path: "/state?section=media"})
	add(Case{Method: "GET", Path: "/state?section=research"})
	add(Case{Method: "GET", Path: "/state?section=summary"})
	add(Case{Method: "GET", Path: "/state?status=review"})
	add(Case{Method: "GET", Path: "/state?status=scheduled"})
	add(Case{Method: "GET", Path: "/state?status=all"})
	add(Case{Method: "GET", Path: "/state?status=bogus"})
	add(Case{Method: "GET", Path: "/state?q=%D0%9C%D0%9E%D0%A0%D0%95"}) // МОРЕ → casefold «море»
	add(Case{Method: "GET", Path: "/state?q=risk"})
	add(Case{Method: "GET", Path: "/state?q=TrajGuard"})
	add(Case{Method: "GET", Path: "/state?q=%20%20"})
	add(Case{Method: "GET", Path: "/state?q="})
	add(Case{Method: "GET", Path: "/state?page=2"})
	add(Case{Method: "GET", Path: "/state?page=99"})
	add(Case{Method: "GET", Path: "/state?page=0"})
	add(Case{Method: "GET", Path: "/state?page=-3"})
	add(Case{Method: "GET", Path: "/state?size=5&page=2"})
	add(Case{Method: "GET", Path: "/state?size=0"})
	add(Case{Method: "GET", Path: "/state?size=100"})
	add(Case{Method: "GET", Path: "/state?size=abc"})
	add(Case{Method: "GET", Path: "/state?page=abc"})
	add(Case{Method: "GET", Path: "/state?id=1"})
	add(Case{Method: "GET", Path: "/state?id=2"})
	add(Case{Method: "GET", Path: "/state?id=999"})
	add(Case{Method: "GET", Path: "/state?section=summary&id=1"})
	add(Case{Method: "GET", Path: "/state?section=active&page=1"})
	add(Case{Method: "GET", Path: "/state?section=active&status=review&page=1"})
	add(Case{Method: "GET", Path: "/state?section=archive&size=48"})
	add(Case{Method: "GET", Path: "/state?unknown=param"})
	add(Case{Method: "GET", Path: "/state?a=1&b=2&c=3&d=4&e=5&f=6&g=7&h=8&i=9&j=10&k=11&l=12&m=13"})
	add(Case{Method: "GET", Path: "/state?section=active&section=archive"})
	add(Case{Method: "GET", Path: "/state?page=1_0"})
	add(Case{Method: "GET", Path: "/state?id=1_0"})
	add(Case{Method: "GET", Path: "/state?size=1_2"})
	add(Case{Method: "GET", Path: "/state?page=_1"})
	add(Case{Method: "GET", Path: "/state?size=1__0"})
	add(Case{Method: "GET", Path: "/state?q=%C3"})
	add(Case{Method: "GET", Path: "/state?q=%D0"})
	add(Case{Method: "GET", Path: "/state?q=%ZZ"})

	// --- /study: catalog/read/answer по шагам/clock/demo/publicKey/import ---
	add(Case{Method: "POST", Path: "/study", Body: mustJSON(map[string]any{"op": "catalog"})})
	add(Case{Method: "POST", Path: "/study", Body: mustJSON(map[string]any{"op": "read", "id": 1, "idx": 0})})
	add(Case{Method: "POST", Path: "/study", Body: mustJSON(map[string]any{"op": "answer", "id": 1, "idx": 0, "turn": 0, "index": 0, "answer": 1})})
	add(Case{Method: "POST", Path: "/study", Body: mustJSON(map[string]any{"op": "read", "id": 1, "idx": 0})})
	add(Case{Method: "POST", Path: "/study", Body: mustJSON(map[string]any{"op": "answer", "id": 1, "idx": 0, "turn": 0, "index": 0, "answer": 1})})
	add(Case{Method: "POST", Path: "/study", Body: mustJSON(map[string]any{"op": "answer", "id": 1, "idx": 0, "turn": 0, "index": 1, "answer": 0})})
	add(Case{Method: "POST", Path: "/study", Body: mustJSON(map[string]any{"op": "answer", "id": 1, "idx": 0, "turn": 0, "index": 2, "answer": 2})})
	add(Case{Method: "POST", Path: "/study", Body: mustJSON(map[string]any{"op": "answer", "id": 1, "idx": 0, "turn": 0, "index": 3, "answer": 3})})
	add(Case{Method: "POST", Path: "/study", Body: mustJSON(map[string]any{"op": "catalog"})})
	add(Case{Method: "POST", Path: "/study", Body: mustJSON(map[string]any{"op": "answer", "id": 1, "idx": 1, "turn": 0, "index": 0, "answer": 2})})
	add(Case{Method: "POST", Path: "/study", Body: mustJSON(map[string]any{"op": "answer", "id": 1, "idx": 1, "turn": 0, "index": 1, "answer": 1})})
	add(Case{Method: "POST", Path: "/study", Body: mustJSON(map[string]any{"op": "answer", "id": 1, "idx": 1, "turn": 0, "index": 2, "answer": 3})})
	add(Case{Method: "POST", Path: "/study", Body: mustJSON(map[string]any{"op": "answer", "id": 1, "idx": 1, "turn": 0, "index": 3, "answer": 0})})
	add(Case{Method: "POST", Path: "/study", Body: mustJSON(map[string]any{"op": "catalog"})})
	add(Case{Method: "POST", Path: "/study", Body: mustJSON(map[string]any{"op": "answer", "id": 1, "idx": 0, "turn": 1, "index": 0, "answer": "1"})})
	add(Case{Method: "POST", Path: "/study", Body: mustJSON(map[string]any{"op": "answer", "id": 1, "idx": 0, "turn": 1, "index": 0, "answer": 4})})
	add(Case{Method: "POST", Path: "/study", Body: mustJSON(map[string]any{"op": "clock", "value": "20:30"})})
	add(Case{Method: "POST", Path: "/study", Body: mustJSON(map[string]any{"op": "catalog"})})
	add(Case{Method: "POST", Path: "/study", Body: mustJSON(map[string]any{"op": "clock", "value": "25:00"})})
	add(Case{Method: "POST", Path: "/study", Body: mustJSON(map[string]any{"op": "clock", "value": 123})})
	add(Case{Method: "POST", Path: "/study", Body: mustJSON(map[string]any{"op": "clock", "value": ""})})
	add(Case{Method: "POST", Path: "/study", Body: mustJSON(map[string]any{"op": "demo"})})
	add(Case{Method: "POST", Path: "/study", Body: mustJSON(map[string]any{"op": "publicKey"}), Volatile: []string{"key"}})
	add(Case{Method: "POST", Path: "/study", Body: mustJSON(map[string]any{"op": "publicKey"}), Volatile: []string{"key"}})
	add(Case{Method: "POST", Path: "/study", Body: mustJSON(map[string]any{"op": "bogus"})})
	add(Case{Method: "POST", Path: "/study", Body: `[]`})
	add(Case{Method: "POST", Path: "/study", Body: mustJSON(map[string]any{"op": "clock"})})
	add(Case{Method: "POST", Path: "/study", Body: importBody})
	add(Case{Method: "POST", Path: "/study", Body: mustJSON(map[string]any{"op": "catalog"})})
	add(Case{Method: "POST", Path: "/study", Body: importBody})
	add(Case{Method: "POST", Path: "/study", Body: importBody2})
	add(Case{Method: "POST", Path: "/study", Body: mustJSON(map[string]any{"op": "catalog"})})
	add(Case{Method: "POST", Path: "/study", Body: badImportBody})
	add(Case{Method: "POST", Path: "/study", Body: mustJSON(map[string]any{"op": "import"})})
	add(Case{Method: "POST", Path: "/study", Body: mustJSON(map[string]any{"op": "archive", "id": 1})})
	add(Case{Method: "POST", Path: "/study", Body: mustJSON(map[string]any{"op": "catalog"})})
	add(Case{Method: "POST", Path: "/study", Body: mustJSON(map[string]any{"op": "demo"})})
	add(Case{Method: "POST", Path: "/study", Body: mustJSON(map[string]any{"op": "archive", "id": 999})})

	// --- /connections: GET/POST, валидация, Origin, /pair ---
	add(Case{Method: "GET", Path: "/connections"})
	add(Case{Method: "POST", Path: "/connections", Body: mustJSON(map[string]any{"password": "wrong-password-0000", "action": "saveKeys", "values": map[string]any{"SCOPE": "timeline"}})})
	add(Case{Method: "POST", Path: "/connections", Body: mustJSON(map[string]any{"password": hubPassword, "action": "saveKeys", "values": map[string]any{"DEEPSEEK_MODEL": "deepseek-chat"}})})
	add(Case{Method: "GET", Path: "/connections"})
	add(Case{Method: "POST", Path: "/connections", Body: mustJSON(map[string]any{"password": hubPassword, "action": "saveKeys", "values": map[string]any{"X_NAME": "bad name!"}})})
	add(Case{Method: "POST", Path: "/connections", Body: mustJSON(map[string]any{"password": hubPassword, "action": "saveKeys", "values": map[string]any{"BOGUS": "x"}})})
	add(Case{Method: "POST", Path: "/connections", Body: mustJSON(map[string]any{"password": hubPassword, "action": "saveKeys", "values": map[string]any{}})})
	add(Case{Method: "POST", Path: "/connections", Body: mustJSON(map[string]any{"password": hubPassword, "action": "saveKeys", "values": map[string]any{"ALERT_BOT": "123:abc"}})})
	add(Case{Method: "POST", Path: "/connections", Body: mustJSON(map[string]any{"password": hubPassword, "action": "saveKeys", "values": map[string]any{"SCOPE": "invalid"}})})
	add(Case{Method: "POST", Path: "/connections", Body: mustJSON(map[string]any{"password": hubPassword, "action": "bogus"})})
	add(Case{Method: "POST", Path: "/connections", Body: mustJSON(map[string]any{"password": hubPassword, "action": "pair"}), Volatile: []string{"code"}})
	add(Case{Method: "POST", Path: "/connections", Body: mustJSON(map[string]any{"password": hubPassword, "action": "saveKeys", "values": map[string]any{"SCOPE": "favorites"}}), Headers: map[string]string{"Origin": "https://evil.example"}})
	add(Case{Method: "POST", Path: "/connections", Body: mustJSON(map[string]any{"password": hubPassword, "action": "saveKeys", "values": map[string]any{"SCOPE": "favorites"}})})
	add(Case{Method: "GET", Path: "/connections"})
	add(Case{Method: "POST", Path: "/pair", Body: mustJSON(map[string]any{"code": "wrong-code"})})
	add(Case{Method: "POST", Path: "/pair", Body: `{}`})
	add(Case{Method: "POST", Path: "/pair", Body: `[]`})

	// --- /export: версия/revision, 409/400/404, ZIP, HEAD ---
	add(Case{Method: "GET", Path: "/export/1?rev=1"})
	add(Case{Method: "GET", Path: "/export/1"})
	add(Case{Method: "GET", Path: "/export/1?rev=2"})
	add(Case{Method: "GET", Path: "/export/1?rev=abc"})
	add(Case{Method: "GET", Path: "/export/1?rev=1&rev=2"})
	add(Case{Method: "GET", Path: "/export/999?rev=1"})
	add(Case{Method: "GET", Path: "/export/abc"})
	add(Case{Method: "HEAD", Path: "/export/1?rev=1"})

	// --- /media: Range (206/416), MIME, HEAD, отсутствие файла ---
	add(Case{Method: "GET", Path: "/media/" + hubMediaJPG1})
	add(Case{Method: "GET", Path: "/media/" + hubMediaJPG1, Headers: map[string]string{"Range": "bytes=0-9"}})
	add(Case{Method: "GET", Path: "/media/" + hubMediaJPG1, Headers: map[string]string{"Range": "bytes=10-"}})
	add(Case{Method: "GET", Path: "/media/" + hubMediaJPG1, Headers: map[string]string{"Range": "bytes=100-199"}})
	add(Case{Method: "GET", Path: "/media/" + hubMediaJPG1, Headers: map[string]string{"Range": "bytes=1024-"}})
	add(Case{Method: "GET", Path: "/media/" + hubMediaJPG1, Headers: map[string]string{"Range": "bytes=999999999999999999999999-"}})
	add(Case{Method: "GET", Path: "/media/" + hubMediaJPG1, Headers: map[string]string{"Range": "bytes=5-2"}})
	add(Case{Method: "GET", Path: "/media/" + hubMediaJPG1, Headers: map[string]string{"Range": "bytes=-5"}})
	add(Case{Method: "GET", Path: "/media/" + hubMediaMP4})
	add(Case{Method: "HEAD", Path: "/media/" + hubMediaJPG1})
	add(Case{Method: "GET", Path: "/media/ffffffffffffffffffffffffffffffff.jpg"})
	add(Case{Method: "GET", Path: "/media/" + hubMediaJPG1 + ".jpeg"})

	// --- /action: save/reject/restore/approve/cancel, media files, jobs, slots ---
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "save", "id": 1, "rev": 1, "copy": saveCopy1})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "save", "id": 1, "rev": 1, "copy": saveCopy1})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "save", "id": 1, "rev": 2, "copy": hubCopyWith("   ", "x", "li")})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "save", "id": 1, "rev": 2, "copy": map[string]any{"tg": 123, "x": "x", "li": "li"}})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "reject", "id": 1, "rev": 2})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "reject", "id": 1, "rev": 3})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "restore", "id": 1, "rev": 3})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "save", "id": 1, "rev": 4, "copy": saveCopy2})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "approve", "id": 1, "rev": 5, "copy": saveCopy2, "targets": []any{"tg"}, "due": due})})
	add(Case{Method: "GET", Path: "/state?status=scheduled"})
	add(Case{Method: "GET", Path: "/state?id=1"})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "cancel", "id": 1, "rev": 6})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "cancel", "id": 1, "rev": 7})})
	add(Case{Method: "GET", Path: "/state?id=1"})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "approve", "id": 1, "rev": 7, "copy": saveCopy2, "targets": []any{"x"}, "due": due})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "approve", "id": 1, "rev": 7, "copy": saveCopy2, "targets": []any{"tg"}, "due": float64(now.Unix() - 3600)})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "approve", "id": 1, "rev": 7, "copy": saveCopy2, "targets": []any{}, "due": due})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "approve", "id": 1, "rev": 7, "copy": saveCopy2, "targets": []any{"ig"}, "due": due})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "save", "id": 14, "rev": 1, "files": []any{hubMediaJPG2}, "copy": map[string]any{"ig": "Новая подпись"}})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "save", "id": 14, "rev": 2, "files": []any{"deadbeefdeadbeefdeadbeefdeadbeef.jpg"}, "copy": map[string]any{"ig": "x"}})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "save", "id": 14, "rev": 2, "files": []any{hubMediaJPG2, hubMediaJPG2}, "copy": map[string]any{"ig": "x"}})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "save", "id": 14, "rev": 2, "files": []any{}, "copy": map[string]any{"ig": "x"}})})
	add(Case{Method: "GET", Path: "/state?id=14"})
	add(Case{Method: "GET", Path: "/export/14?rev=2"})
	add(Case{Method: "GET", Path: "/export/14?rev=1"})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "generate", "kind": "research", "note": "  /paper тема  "})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "generate", "kind": "research", "note": "/paper тема"})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "generate", "kind": "bogus"})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "generate", "kind": "media"})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "generate", "kind": "media"})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "generate", "kind": "research", "note": nil})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "retry", "id": 2})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "retry", "id": 2})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "retry", "id": 1})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "retry", "id": 4})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "retry", "id": 3})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "retry", "id": 999})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "slot", "kind": "research", "slot": []any{2, 11}, "previous": []any{1, 10}})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "slot", "kind": "research", "slot": []any{3, 12}, "previous": []any{1, 10}})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "slot", "kind": "research", "slot": []any{8, 11}, "previous": []any{2, 11}})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "slot", "kind": "research", "slot": []any{2, 24}, "previous": []any{2, 11}})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "slot", "kind": "research", "slot": "bad", "previous": []any{2, 11}})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "slot", "kind": "media", "slot": []any{3, 9}, "previous": []any{7, 18}})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "slot", "kind": "media", "slot": []any{3, 9}, "previous": []any{7, 18}})})
	add(Case{Method: "POST", Path: "/action", Body: `{"action":"slot","kind":"research","slot":[2.0,11],"previous":[2,11]}`})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "settings", "research": []any{4, 12}, "media": []any{5, 13}, "links": []any{[]any{"Docs", "https://example.com/docs"}, []any{"Local", "http://localhost:8080"}}})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "settings", "research": []any{4, 12}, "media": []any{5, 13}, "links": []any{[]any{"Bad", "ftp://example.com"}}})})
	add(Case{Method: "POST", Path: "/action", Body: mustJSON(map[string]any{"action": "settings", "research": []any{4, 12}, "media": []any{5, 13}, "links": []any{[]any{"", "https://example.com"}}})})
	add(Case{Method: "GET", Path: "/state"})
	add(Case{Method: "GET", Path: "/state?section=active&page=2"})

	// --- /logout и повторный /login ---
	add(Case{Method: "POST", Path: "/logout", Body: `{"ok":true}`})
	add(Case{Method: "GET", Path: "/state"})
	add(Case{Method: "GET", Path: "/connections"})
	add(Case{Method: "GET", Path: "/state?section=active"})
	add(Case{Method: "POST", Path: "/login", Body: loginBody, SaveCookie: true})
	add(Case{Method: "GET", Path: "/state"})

	return cases
}
