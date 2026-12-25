// Package jsonx — JSON-кодирование и разбор как в Python-сервисах AI Home Lab:
// без HTML-экранирования (<, >, &), без завершающего перевода строки,
// строгий и мягкий разбор тел запросов.
package jsonx

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

// Marshal сериализует v как json.dumps(..., ensure_ascii=False):
// Encoder с SetEscapeHTML(false), без завершающего '\n'.
func Marshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte{'\n'}), nil
}

// Write отправляет v в ответ с заданным статусом.
// v типа []byte пишется как есть, остальное сериализуется через Marshal.
// Пустой contentType заменяется на "application/json".
func Write(w http.ResponseWriter, status int, contentType string, v any) {
	body, ok := v.([]byte)
	if !ok {
		var err error
		body, err = Marshal(v)
		if err != nil {
			// Значение не сериализуется — внутренняя ошибка, а не данные ответа.
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			return
		}
	}
	if contentType == "" {
		contentType = "application/json"
	}
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// DecodeStrict разбирает одно JSON-значение из r: неизвестные поля запрещены,
// данные после значения — ошибка (как json.loads в Python).
func DecodeStrict(r io.Reader, v any) error {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	return decodeOne(dec, v)
}

// DecodeLenient разбирает одно JSON-значение из r, лишние поля игнорируются.
func DecodeLenient(r io.Reader, v any) error {
	return decodeOne(json.NewDecoder(r), v)
}

func decodeOne(dec *json.Decoder, v any) error {
	if err := dec.Decode(v); err != nil {
		return err
	}
	// Как json.loads: после значения допустим только пробел до конца ввода.
	if err := dec.Decode(&json.RawMessage{}); err != io.EOF {
		if err == nil {
			return errors.New("jsonx: лишние данные после JSON-значения")
		}
		return err
	}
	return nil
}
