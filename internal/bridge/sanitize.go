package bridge

// Sanitize — порт SECRET/sanitize() из lab_bridge.py: вырезает секреты из
// текста перед выдачей наружу и записью в audit.log.

import "regexp"

// redactRe — тот же regex, что SECRET в lab_bridge.py:
//
//	(?i)(bearer\s+)[A-Za-z0-9._\-]+
//	|(sk-[A-Za-z0-9_\-]{8,})
//	|((?:api_?key|token|secret|password|authorization)[A-Za-z_]*\s*[=:]\s*)\S+
var redactRe = regexp.MustCompile(
	`(?i)(bearer\s+)[A-Za-z0-9._\-]+` +
		`|(sk-[A-Za-z0-9_\-]{8,})` +
		`|((?:api_?key|token|secret|password|authorization)[A-Za-z_]*\s*[=:]\s*)\S+`,
)

// Sanitize заменяет секреты на «***», сохраняя префикс группы 1 или группы 3
// (как SECRET.sub(lambda m: (m.group(1) or m.group(3) or "") + "***", text)).
func Sanitize(text string) string {
	return redactRe.ReplaceAllStringFunc(text, func(match string) string {
		groups := redactRe.FindStringSubmatch(match)
		if len(groups) > 1 && groups[1] != "" {
			return groups[1] + "***"
		}
		if len(groups) > 3 && groups[3] != "" {
			return groups[3] + "***"
		}
		return "***"
	})
}
