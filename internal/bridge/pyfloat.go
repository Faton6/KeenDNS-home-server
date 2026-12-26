package bridge

// pyFloat — float64, сериализуемый как float в json.dumps Python: целые
// значения получают «.0» (0 → 0.0, 4102444800 → 4102444800.0), остальные —
// кратчайшую десятичную запись; для |x| вне [1e-4, 1e16) — экспоненциальную
// форму как repr() Python. Нужен для паритета вида чисел JSON: harness T13
// различает int 0 и float 0.0, как это делает Python (ср. nullFloat в hub).

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

type pyFloat float64

// MarshalJSON кодирует значение как json.dumps(float) в Python.
func (f pyFloat) MarshalJSON() ([]byte, error) {
	value := float64(f)
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return nil, fmt.Errorf("bridge: pyFloat: не число (%v)", value)
	}
	abs := math.Abs(value)
	var text string
	if value == 0 || (abs >= 1e-4 && abs < 1e16) {
		text = strconv.FormatFloat(value, 'f', -1, 64)
	} else {
		text = strconv.FormatFloat(value, 'g', -1, 64)
	}
	if !strings.ContainsAny(text, ".eE") {
		text += ".0"
	}
	return []byte(text), nil
}
