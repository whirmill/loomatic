package jsonvalue

// Python's operations on JSON values, as the mux tools' Python applied them to their records and the multiplexers'
// answers: json.loads and json.dumps, dict.get, truthiness, isinstance checks, ==, sort_keys, and the number formats
// of f-strings ({:g}, round()).

import (
	"math"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/whirmill/loomatic/internal/jsonout"
)

// DecodeString is Decode(text): json.loads(text) for the documents encoding/json reads (no NaN or Infinity), an
// error for text that is not one JSON document. Loads is the exact json.loads.
func DecodeString(text string) (any, error) { return Decode([]byte(text)) }

// DecodeObject is DecodeString(text) when it is an object, else nil.
func DecodeObject(text string) *Object {
	value, err := DecodeString(text)
	if err != nil {
		return nil
	}
	object, _ := value.(*Object)
	return object
}

// ReadObject is mux_shared.read_json: the JSON object in path, nil when it is missing, unreadable or no object.
func ReadObject(path string) *Object {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return DecodeObject(string(data))
}

// Dump is json.dumps(value) with the default separators and ASCII escapes.
func Dump(value any) string {
	text, err := Dumps(value, jsonout.Options{})
	if err != nil {
		panic(err)
	}
	return text
}

// DumpIndent is json.dumps(value, indent=n) (sort: sort_keys=True).
func DumpIndent(value any, n int, sort bool) string {
	if sort {
		value = SortKeys(value)
	}
	text, err := Dumps(value, jsonout.Options{Indent: n})
	if err != nil {
		panic(err)
	}
	return text
}

// SortKeys is the value as json.dumps(sort_keys=True) writes it: every object's keys sorted (by code point), nested
// ones too.
func SortKeys(value any) any {
	switch v := value.(type) {
	case *Object:
		keys := v.Keys()
		slices.Sort(keys)
		out := NewObject()
		for _, key := range keys {
			item, _ := v.Get(key)
			out.Set(key, SortKeys(item))
		}
		return out
	case []any:
		out := make([]any, len(v))
		for index, item := range v {
			out[index] = SortKeys(item)
		}
		return out
	}
	return value
}

// Truthy is Python's bool() of a value.
func Truthy(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case Number:
		return v.Float64() != 0
	case int:
		return v != 0
	case int64:
		return v != 0
	case float64:
		return v != 0
	case []any:
		return len(v) > 0
	case []string:
		return len(v) > 0
	case *Object:
		return v.Len() > 0
	case map[string]any:
		return len(v) > 0
	}
	return true
}

// TypeName is Python's type(value).__name__.
func TypeName(value any) string {
	switch v := value.(type) {
	case nil:
		return "NoneType"
	case bool:
		return "bool"
	case string:
		return "str"
	case Number:
		if v.IsInt() {
			return "int"
		}
		return "float"
	case int, int64:
		return "int"
	case float64:
		return "float"
	case []any, []string:
		return "list"
	case *Object:
		return "dict"
	}
	return "object"
}

// Int is isinstance(value, int) and not isinstance(value, bool): the value as an int64 (false for anything else, or
// an int beyond int64).
func Int(value any) (int64, bool) {
	switch v := value.(type) {
	case int:
		return int64(v), true
	case int64:
		return v, true
	case Number:
		if v.IsInt() {
			return v.Int64()
		}
	}
	return 0, false
}

// Float is isinstance(value, (int, float)) and not isinstance(value, bool): the value as a float64.
func Float(value any) (float64, bool) {
	switch v := value.(type) {
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case float64:
		return v, true
	case Number:
		return v.Float64(), true
	}
	return 0, false
}

// IsFloat is isinstance(value, float).
func IsFloat(value any) bool {
	switch v := value.(type) {
	case float64:
		return true
	case Number:
		return !v.IsInt()
	}
	return false
}

// String is isinstance(value, str): the string.
func String(value any) (string, bool) {
	text, ok := value.(string)
	return text, ok
}

// Eq is Python's == on JSON values (numbers by value, a bool equal to 0 or 1).
func Eq(a, b any) bool {
	number := func(value any) (float64, bool) {
		if flag, ok := value.(bool); ok {
			if flag {
				return 1, true
			}
			return 0, true
		}
		return Float(value)
	}
	if x, ok := number(a); ok {
		if y, ok := number(b); ok {
			xi, xInt := Int(a)
			yi, yInt := Int(b)
			if xInt && yInt {
				return xi == yi
			}
			return x == y
		}
		return false
	}
	switch x := a.(type) {
	case nil:
		return b == nil
	case string:
		y, ok := b.(string)
		return ok && x == y
	case []string:
		items := make([]any, len(x))
		for index, item := range x {
			items[index] = item
		}
		return Eq(items, b)
	case []any:
		var y []any
		switch other := b.(type) {
		case []any:
			y = other
		case []string:
			for _, item := range other {
				y = append(y, item)
			}
		default:
			return false
		}
		if len(x) != len(y) {
			return false
		}
		for index := range x {
			if !Eq(x[index], y[index]) {
				return false
			}
		}
		return true
	case *Object:
		y, ok := b.(*Object)
		if !ok || x.Len() != y.Len() {
			return false
		}
		for _, key := range x.Keys() {
			left, _ := x.Get(key)
			right, found := y.Get(key)
			if !found || !Eq(left, right) {
				return false
			}
		}
		return true
	}
	return false
}

// List is value when it is a list ([]string items too), else nil and false.
func List(value any) ([]any, bool) {
	switch v := value.(type) {
	case []any:
		return v, true
	case []string:
		out := make([]any, len(v))
		for index, item := range v {
			out[index] = item
		}
		return out, true
	}
	return nil, false
}

// Strings is a list's string items, as `[str(word) for word in value or []]` reads a command.
func Strings(value any) []string {
	items, _ := List(value)
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, Str(item))
	}
	return out
}

// Get is o.get(key) on a value that may not be an object (nil then).
func Get(value any, key string) any {
	object, ok := value.(*Object)
	if !ok {
		return nil
	}
	item, _ := object.Get(key)
	return item
}

// Value is o.get(key): nil when the key is missing (a nil object has none).
func (o *Object) Value(key string) any {
	item, _ := o.Get(key)
	return item
}

// Str is `str(o.get(key) or "")`: "" for a missing or falsy value.
func (o *Object) Str(key string) string {
	item := o.Value(key)
	if !Truthy(item) {
		return ""
	}
	return Str(item)
}

// Text is o.get(key) when it is a str, else "".
func (o *Object) Text(key string) string {
	text, _ := o.Value(key).(string)
	return text
}

// Truthy is bool(o.get(key)).
func (o *Object) Truthy(key string) bool { return Truthy(o.Value(key)) }

// Object is o.get(key) when it is an object, else nil.
func (o *Object) Object(key string) *Object {
	object, _ := o.Value(key).(*Object)
	return object
}

// Update is o.update(other): other's keys set in order.
func (o *Object) Update(other *Object) *Object {
	for _, key := range other.Keys() {
		item, _ := other.Get(key)
		o.Set(key, item)
	}
	return o
}

// Pop is o.pop(key, None).
func (o *Object) Pop(key string) any {
	item, _ := o.Get(key)
	o.Delete(key)
	return item
}

// FormatG is Python's format(value, "g"): six significant digits, trailing zeros dropped.
func FormatG(value float64) string {
	switch {
	case math.IsInf(value, 1):
		return "inf"
	case math.IsInf(value, -1):
		return "-inf"
	case math.IsNaN(value):
		return "nan"
	}
	return strconv.FormatFloat(value, 'g', 6, 64)
}

// FormatF is Python's format(value, ".Nf").
func FormatF(value float64, digits int) string {
	switch {
	case math.IsInf(value, 1):
		return "inf"
	case math.IsInf(value, -1):
		return "-inf"
	case math.IsNaN(value):
		return "nan"
	}
	return strconv.FormatFloat(value, 'f', digits, 64)
}

// Round is Python's round(value, digits) for the values the tools round (durations, percentages): the value
// printed with that many digits and read back, which rounds the exact binary value half to even as Python does.
func Round(value float64, digits int) float64 {
	if math.IsInf(value, 0) || math.IsNaN(value) {
		return value
	}
	rounded, err := strconv.ParseFloat(strconv.FormatFloat(value, 'f', digits, 64), 64)
	if err != nil {
		return value
	}
	return rounded
}

// RoundInt is Python's round(value): to the nearest int, halves to even.
func RoundInt(value float64) int64 { return int64(math.RoundToEven(value)) }

// FloatRepr is Python's repr() of a float (1.0, 1e-05, inf).
func FloatRepr(value float64) string { return floatText(value) }

// Quote is the repr of a str (Python's !r on a string).
func Quote(text string) string { return reprString(text) }

// JoinRepr is ", ".join(repr(x) for x in values).
func JoinRepr(values []string) string {
	items := make([]string, len(values))
	for index, value := range values {
		items[index] = reprString(value)
	}
	return strings.Join(items, ", ")
}
