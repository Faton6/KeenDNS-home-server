package jsonx_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Faton6/home-lab/internal/jsonx"
)

func TestMarshalEscaping(t *testing.T) {
	type payload struct {
		S string `json:"s"`
	}
	b, err := jsonx.Marshal(payload{S: `a < b & c > "d"`})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	raw := string(b)
	for _, ch := range []string{"<", "&", ">"} {
		if !strings.Contains(raw, ch) {
			t.Errorf("Marshal escaped %q, получено: %s", ch, raw)
		}
	}
	for _, esc := range []string{`\u003c`, `\u003e`, `\u0026`} {
		if strings.Contains(raw, esc) {
			t.Errorf("Marshal содержит HTML-экранирование %s: %s", esc, raw)
		}
	}
	if !strings.Contains(raw, `\"d\"`) {
		t.Errorf("кавычки внутри строки не экранированы как JSON: %s", raw)
	}
	if len(b) == 0 || b[len(b)-1] == '\n' {
		t.Errorf("Marshal: пустой вывод или завершающий \\n: %q", b)
	}
}

func TestDecodeStrictUnknown(t *testing.T) {
	type target struct {
		A int `json:"a"`
	}
	body := `{"a":1,"b":2}`

	var strict target
	if err := jsonx.DecodeStrict(strings.NewReader(body), &strict); err == nil {
		t.Fatalf("DecodeStrict: ожидалась ошибка на лишнее поле, получено %+v", strict)
	}

	var lenient target
	if err := jsonx.DecodeLenient(strings.NewReader(body), &lenient); err != nil {
		t.Fatalf("DecodeLenient: неожиданная ошибка: %v", err)
	}
	if lenient.A != 1 {
		t.Fatalf("DecodeLenient: A = %d, ожидалось 1", lenient.A)
	}
}

func TestDecodeTypes(t *testing.T) {
	type target struct {
		A int `json:"a"`
	}
	decoders := map[string]func(io.Reader, any) error{
		"DecodeStrict":  jsonx.DecodeStrict,
		"DecodeLenient": jsonx.DecodeLenient,
	}
	for _, body := range []string{`{"a":"1"}`, `{"a":1.5}`} {
		for name, decode := range decoders {
			var v target
			if err := decode(strings.NewReader(body), &v); err == nil {
				t.Errorf("%s(%s): ожидалась ошибка типа, получено A=%d", name, body, v.A)
			}
		}
	}
}

func TestDecodeTrailingData(t *testing.T) {
	type target struct {
		A int `json:"a"`
	}
	decoders := map[string]func(io.Reader, any) error{
		"DecodeStrict":  jsonx.DecodeStrict,
		"DecodeLenient": jsonx.DecodeLenient,
	}
	for name, decode := range decoders {
		// Хвостовые пробелы допустимы, как в json.loads.
		var v target
		if err := decode(strings.NewReader("{\"a\":7} \n\t"), &v); err != nil {
			t.Errorf("%s: хвостовые пробелы: неожиданная ошибка: %v", name, err)
		} else if v.A != 7 {
			t.Errorf("%s: A = %d, ожидалось 7", name, v.A)
		}
		// Второе значение после первого — ошибка, как в json.loads.
		v = target{}
		if err := decode(strings.NewReader(`{"a":1}{"a":2}`), &v); err == nil {
			t.Errorf("%s: ожидалась ошибка на данные после значения, получено %+v", name, v)
		}
	}
}

func TestWriteRaw(t *testing.T) {
	rec := httptest.NewRecorder()
	jsonx.Write(rec, http.StatusOK, "", []byte("ok"))
	if rec.Code != http.StatusOK {
		t.Errorf("статус = %d, ожидалось 200", rec.Code)
	}
	if got := rec.Body.String(); got != "ok" {
		t.Errorf("тело = %q, ожидалось %q", got, "ok")
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, ожидалось application/json", ct)
	}

	type payload struct {
		S string `json:"s"`
	}
	v := payload{S: "a < b & c > d"}
	want, err := jsonx.Marshal(v)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}

	rec = httptest.NewRecorder()
	jsonx.Write(rec, http.StatusCreated, "application/json; charset=utf-8", v)
	if rec.Code != http.StatusCreated {
		t.Errorf("статус = %d, ожидалось 201", rec.Code)
	}
	if got := rec.Body.String(); got != string(want) {
		t.Errorf("тело = %q, ожидалось %q", got, string(want))
	}
	if strings.HasSuffix(rec.Body.String(), "\n") {
		t.Errorf("тело завершается \\n: %q", rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Errorf("Content-Type = %q, ожидалось заданное значение", ct)
	}
}
