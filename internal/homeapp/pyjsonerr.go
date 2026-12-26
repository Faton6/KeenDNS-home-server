package homeapp

// Синтаксические ошибки JSON как у json.loads (CPython 3.14): FastAPI ловит
// json.JSONDecodeError и отдаёт RequestValidationError
// {"type":"json_invalid","loc":["body",pos],"msg":"JSON decode error",
// "input":{},"ctx":{"error":msg}} — pos и msg берутся из исключения.
// encoding/json даёт другие позиции/тексты (offset на символе внутри
// литерала, «unexpected EOF» без позиции и т.п.), поэтому на пути
// синтаксической ошибки (только он) включается этот сканер: он повторяет
// разбор CPython json до первой ошибки — позиция 0-based в байтах (структура
// JSON ASCII, многобайтные символы внутри строк допустимы), сообщения —
// тексты json.JSONDecodeError (включая «Illegal trailing comma before end of
// object/array» из Python 3.13+ и откат незавершённой экспоненты числа).

type pyJSONScan struct {
	raw    []byte
	i      int
	comma  int // позиция последней запятой (для illegal trailing comma)
	pos    int
	msg    string
	failed bool
}

func (s *pyJSONScan) failAt(pos int, msg string) {
	s.failed = true
	s.pos = pos
	s.msg = msg
}

func (s *pyJSONScan) skipWS() {
	for s.i < len(s.raw) {
		switch s.raw[s.i] {
		case ' ', '\t', '\n', '\r':
			s.i++
		default:
			return
		}
	}
}

func isJSONDigit(c byte) bool { return c >= '0' && c <= '9' }

func isJSONHex(c byte) bool {
	return isJSONDigit(c) || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func (s *pyJSONScan) value() bool {
	s.skipWS()
	if s.i >= len(s.raw) {
		s.failAt(s.i, "Expecting value")
		return false
	}
	switch c := s.raw[s.i]; {
	case c == '{':
		return s.object()
	case c == '[':
		return s.array()
	case c == '"':
		return s.str()
	case c == 't':
		return s.literal("true")
	case c == 'f':
		return s.literal("false")
	case c == 'n':
		return s.literal("null")
	case c == '-' || isJSONDigit(c):
		return s.number()
	default:
		s.failAt(s.i, "Expecting value")
		return false
	}
}

// literal — true/false/null: несовпадение или обрыв → «Expecting value» на
// начале литерала (как json.loads: «not json», «tru» → char 0).
func (s *pyJSONScan) literal(word string) bool {
	start := s.i
	if len(s.raw)-s.i < len(word) || string(s.raw[s.i:s.i+len(word)]) != word {
		s.failAt(start, "Expecting value")
		return false
	}
	s.i += len(word)
	return true
}

// number — максимальный префикс по грамматике CPython: -?(0|[1-9]\d*)
// (\.\d+)? ([eE][+-]?\d+)?; незавершённые дробь/экспонента не съедаются
// («1.» → число 1 и '.' дальше; «1e+» → число 1 и 'e' дальше).
func (s *pyJSONScan) number() bool {
	start := s.i
	if s.raw[s.i] == '-' {
		s.i++
		if s.i >= len(s.raw) || !isJSONDigit(s.raw[s.i]) {
			s.failAt(start, "Expecting value")
			return false
		}
	}
	if s.raw[s.i] == '0' {
		s.i++
	} else {
		for s.i < len(s.raw) && isJSONDigit(s.raw[s.i]) {
			s.i++
		}
	}
	if s.i+1 < len(s.raw) && s.raw[s.i] == '.' && isJSONDigit(s.raw[s.i+1]) {
		s.i += 2
		for s.i < len(s.raw) && isJSONDigit(s.raw[s.i]) {
			s.i++
		}
	}
	if s.i < len(s.raw) && (s.raw[s.i] == 'e' || s.raw[s.i] == 'E') {
		j := s.i + 1
		if j < len(s.raw) && (s.raw[j] == '+' || s.raw[j] == '-') {
			j++
		}
		if j < len(s.raw) && isJSONDigit(s.raw[j]) {
			s.i = j + 1
			for s.i < len(s.raw) && isJSONDigit(s.raw[s.i]) {
				s.i++
			}
		}
	}
	return true
}

func (s *pyJSONScan) str() bool {
	start := s.i
	s.i++ // открывающая кавычка
	for s.i < len(s.raw) {
		switch c := s.raw[s.i]; {
		case c == '"':
			s.i++
			return true
		case c == '\\':
			s.i++
			if s.i >= len(s.raw) {
				s.failAt(start, "Unterminated string starting at")
				return false
			}
			switch s.raw[s.i] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				s.i++
			case 'u':
				for k := 1; k <= 4; k++ {
					if s.i+k >= len(s.raw) || !isJSONHex(s.raw[s.i+k]) {
						s.failAt(s.i, "Invalid \\uXXXX escape")
						return false
					}
				}
				s.i += 5
			default:
				s.failAt(s.i-1, "Invalid \\escape")
				return false
			}
		case c < 0x20:
			s.failAt(s.i, "Invalid control character at")
			return false
		default:
			s.i++
		}
	}
	s.failAt(start, "Unterminated string starting at")
	return false
}

func (s *pyJSONScan) object() bool {
	s.i++ // '{'
	s.skipWS()
	if s.i >= len(s.raw) {
		s.failAt(s.i, "Expecting property name enclosed in double quotes")
		return false
	}
	if s.raw[s.i] == '}' {
		s.i++
		return true
	}
	for {
		s.skipWS()
		if s.i >= len(s.raw) {
			s.failAt(s.i, "Expecting property name enclosed in double quotes")
			return false
		}
		if s.raw[s.i] == '}' {
			s.failAt(s.comma, "Illegal trailing comma before end of object")
			return false
		}
		if s.raw[s.i] != '"' {
			s.failAt(s.i, "Expecting property name enclosed in double quotes")
			return false
		}
		if !s.str() {
			return false
		}
		s.skipWS()
		if s.i >= len(s.raw) || s.raw[s.i] != ':' {
			s.failAt(s.i, "Expecting ':' delimiter")
			return false
		}
		s.i++
		if !s.value() {
			return false
		}
		s.skipWS()
		if s.i >= len(s.raw) {
			s.failAt(s.i, "Expecting ',' delimiter")
			return false
		}
		switch s.raw[s.i] {
		case '}':
			s.i++
			return true
		case ',':
			s.comma = s.i
			s.i++
		default:
			s.failAt(s.i, "Expecting ',' delimiter")
			return false
		}
	}
}

func (s *pyJSONScan) array() bool {
	s.i++ // '['
	s.skipWS()
	if s.i >= len(s.raw) {
		s.failAt(s.i, "Expecting value")
		return false
	}
	if s.raw[s.i] == ']' {
		s.i++
		return true
	}
	for {
		s.skipWS()
		if s.i >= len(s.raw) {
			s.failAt(s.i, "Expecting value")
			return false
		}
		if s.raw[s.i] == ']' {
			s.failAt(s.comma, "Illegal trailing comma before end of array")
			return false
		}
		if !s.value() {
			return false
		}
		s.skipWS()
		if s.i >= len(s.raw) {
			s.failAt(s.i, "Expecting ',' delimiter")
			return false
		}
		switch s.raw[s.i] {
		case ']':
			s.i++
			return true
		case ',':
			s.comma = s.i
			s.i++
		default:
			s.failAt(s.i, "Expecting ',' delimiter")
			return false
		}
	}
}

// pyJSONSyntaxError — первая синтаксическая ошибка raw по правилам json.loads:
// позиция (0-based) и текст json.JSONDecodeError. Для валидного JSON
// возвращает (len(raw), "Expecting value") — вызывается только после
// неуспеха encoding/json.
func pyJSONSyntaxError(raw []byte) (int, string) {
	s := &pyJSONScan{raw: raw}
	if !s.value() {
		return s.pos, s.msg
	}
	s.skipWS()
	if s.i < len(s.raw) {
		return s.i, "Extra data"
	}
	return len(raw), "Expecting value"
}
