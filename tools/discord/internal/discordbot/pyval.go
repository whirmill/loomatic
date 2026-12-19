package discordbot

// Python's operations on JSON values (dict.get, d[key], truthiness, int(), ==, <), so the port reads Discord's
// objects as the Python did. A malformed response the Python would have crashed on (a missing key, a value of the
// wrong type) panics with *Unexpected, the Python exception's name and message; Main recovers it into
// "unexpected <Kind>: ..." and exit 1, as the Python's catch-all did. Nothing else panics.

import (
	"fmt"
	"math"
	"math/big"
	"strings"
	"unicode"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// object is a JSON object (a Python dict).
type object = *jsonvalue.Object

func newObject(pairs ...any) object { return jsonvalue.NewObject(pairs...) }

func raise(kind, format string, args ...any) {
	panic(&Unexpected{Kind: kind, Message: fmt.Sprintf(format, args...)})
}

// typeName is Python's type(value).__name__.
func typeName(value any) string {
	switch v := value.(type) {
	case nil:
		return "NoneType"
	case bool:
		return "bool"
	case string:
		return "str"
	case jsonvalue.Number:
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
	case object:
		return "dict"
	}
	return fmt.Sprintf("%T", value)
}

// asObject is value as a dict; another type raises what calling .get on it would.
func asObject(value any) object {
	if o, ok := value.(object); ok && o != nil {
		return o
	}
	raise("AttributeError", "'%s' object has no attribute 'get'", typeName(value))
	return nil
}

// get is value.get(key): nil when the key is missing.
func get(value any, key string) any {
	item, _ := asObject(value).Get(key)
	return item
}

// getOr is value.get(key, fallback).
func getOr(value any, key string, fallback any) any {
	item, ok := asObject(value).Get(key)
	if !ok {
		return fallback
	}
	return item
}

// item is value[key]: a KeyError when it is missing.
func item(value any, key string) any {
	switch v := value.(type) {
	case object:
		if found, ok := v.Get(key); ok {
			return found
		}
		raise("KeyError", "%s", jsonvalue.Repr(key))
	case []any, []string:
		raise("TypeError", "list indices must be integers or slices, not str")
	case string:
		raise("TypeError", "string indices must be integers, not 'str'")
	}
	raise("TypeError", "'%s' object is not subscriptable", typeName(value))
	return nil
}

// str is Python's str() of a value; repr its repr().
func str(value any) string  { return jsonvalue.Str(value) }
func repr(value any) string { return jsonvalue.Repr(value) }

// itemStr is str(value[key]).
func itemStr(value any, key string) string { return str(item(value, key)) }

// orStr is `value.get(key) or ""` (a falsy value gives ""; another is printed with str()).
func orStr(value any, key string) string {
	found := get(value, key)
	if !truthy(found) {
		return ""
	}
	return str(found)
}

// truthy is Python's bool().
func truthy(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case jsonvalue.Number:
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
	case object:
		return v.Len() > 0
	}
	return true
}

// asInt returns a number's integral value (a bool is 0 or 1, as in Python) and whether value is one.
func asInt(value any) (int64, bool) {
	switch v := value.(type) {
	case bool:
		if v {
			return 1, true
		}
		return 0, true
	case int:
		return int64(v), true
	case int64:
		return v, true
	case float64:
		return int64(v), v == math.Trunc(v)
	case jsonvalue.Number:
		if v.IsInt() {
			return v.Int64()
		}
		f := v.Float64()
		return int64(f), f == math.Trunc(f) && math.Abs(f) < 1<<63
	}
	return 0, false
}

// isNumber reports a Python int, float or bool.
func isNumber(value any) bool {
	switch value.(type) {
	case bool, int, int64, float64, jsonvalue.Number:
		return true
	}
	return false
}

func asFloat(value any) float64 {
	switch v := value.(type) {
	case bool:
		if v {
			return 1
		}
		return 0
	case int:
		return float64(v)
	case int64:
		return float64(v)
	case float64:
		return v
	case jsonvalue.Number:
		return v.Float64()
	}
	return math.NaN()
}

// pyEq is Python's == on JSON values (numbers compare by value, 1 == 1.0 == True).
func pyEq(a, b any) bool {
	if isNumber(a) && isNumber(b) {
		x, xInt := asInt(a)
		y, yInt := asInt(b)
		if xInt && yInt {
			return x == y
		}
		return asFloat(a) == asFloat(b)
	}
	switch x := a.(type) {
	case nil:
		return b == nil
	case string:
		y, ok := b.(string)
		return ok && x == y
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for index := range x {
			if !pyEq(x[index], y[index]) {
				return false
			}
		}
		return true
	case object:
		y, ok := b.(object)
		if !ok || x.Len() != y.Len() {
			return false
		}
		for _, key := range x.Keys() {
			left, _ := x.Get(key)
			right, found := y.Get(key)
			if !found || !pyEq(left, right) {
				return false
			}
		}
		return true
	}
	return false
}

// pyLess is Python's < on numbers; another type raises TypeError, as sorted() would.
func pyLess(a, b any) bool {
	if !isNumber(a) || !isNumber(b) {
		if x, ok := a.(string); ok {
			if y, ok := b.(string); ok {
				return x < y
			}
		}
		raise("TypeError", "'<' not supported between instances of '%s' and '%s'", typeName(a), typeName(b))
	}
	x, xInt := asInt(a)
	y, yInt := asInt(b)
	if xInt && yInt {
		return x < y
	}
	return asFloat(a) < asFloat(b)
}

// pyCompare orders a and b as Python's sorted() does (-1, 0, 1).
func pyCompare(a, b any) int {
	switch {
	case pyLess(a, b):
		return -1
	case pyLess(b, a):
		return 1
	}
	return 0
}

// pyIntBig is Python's int(): a number truncated, a string of decimal digits (spaces around, a sign, single
// underscores between digits; any Unicode decimal digit); anything else raises ValueError or TypeError.
func pyIntBig(value any) *big.Int {
	switch v := value.(type) {
	case bool, int, int64:
		number, _ := asInt(v)
		return big.NewInt(number)
	case float64:
		return floatInt(v)
	case jsonvalue.Number:
		if v.IsInt() {
			result, _ := new(big.Int).SetString(string(v), 10)
			return result
		}
		return floatInt(v.Float64())
	case string:
		if number, ok := parseDecimal(v); ok {
			return number
		}
		raise("ValueError", "invalid literal for int() with base 10: %s", repr(v))
	}
	raise("TypeError", "int() argument must be a string, a bytes-like object or a real number, not '%s'",
		typeName(value))
	return nil
}

// floatInt is int() of a float: truncated; infinity (1e400 in JSON) raises OverflowError and NaN ValueError, as in
// Python.
func floatInt(value float64) *big.Int {
	switch {
	case math.IsInf(value, 0):
		raise("OverflowError", "cannot convert float infinity to integer")
	case math.IsNaN(value):
		raise("ValueError", "cannot convert float NaN to integer")
	}
	result, _ := big.NewFloat(math.Trunc(value)).Int(nil)
	return result
}

// pyInt is pyIntBig as an int64 (larger values raise OverflowError: no Discord field is one).
func pyInt(value any) int64 {
	number := pyIntBig(value)
	if !number.IsInt64() {
		raise("OverflowError", "int too large to convert")
	}
	return number.Int64()
}

// parseDecimal is int(text) for base 10.
func parseDecimal(text string) (*big.Int, bool) {
	text = strings.TrimFunc(text, unicode.IsSpace)
	negative := false
	if strings.HasPrefix(text, "-") || strings.HasPrefix(text, "+") {
		negative, text = text[0] == '-', text[1:]
	}
	var digits strings.Builder
	previousUnderscore := true
	for _, r := range text {
		switch {
		case r == '_' && !previousUnderscore:
			previousUnderscore = true
			continue
		case unicode.IsDigit(r):
			digits.WriteByte(byte('0' + digitValue(r)))
			previousUnderscore = false
			continue
		}
		return nil, false
	}
	if digits.Len() == 0 || previousUnderscore {
		return nil, false
	}
	number, ok := new(big.Int).SetString(digits.String(), 10)
	if ok && negative {
		number.Neg(number)
	}
	return number, ok
}

// digitValue is a Unicode decimal digit's value: digits sit in runs of ten from their zero (adjacent runs too).
func digitValue(r rune) int {
	zero := r
	for unicode.IsDigit(zero - 1) {
		zero--
	}
	return int(r-zero) % 10
}

// isDigits is Python's str.isdigit() for the decimal digits int() reads.
func isDigits(text string) bool {
	if text == "" {
		return false
	}
	for _, r := range text {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

// casefold is str.casefold(): simple case folding (lower of upper, so final sigma folds to sigma) with the
// multi-character folds of the common letters; Python's full table differs only for rare ligatures and Greek
// iota-subscript forms.
func casefold(text string) string {
	var out strings.Builder
	for _, r := range text {
		switch r {
		case 'ß', 'ẞ':
			out.WriteString("ss")
		case 'ﬀ':
			out.WriteString("ff")
		case 'ﬁ':
			out.WriteString("fi")
		case 'ﬂ':
			out.WriteString("fl")
		case 'ﬃ':
			out.WriteString("ffi")
		case 'ﬄ':
			out.WriteString("ffl")
		case 'ﬅ', 'ﬆ':
			out.WriteString("st")
		case 'İ':
			out.WriteString("i̇")
		default:
			out.WriteRune(unicode.ToLower(unicode.ToUpper(r)))
		}
	}
	return out.String()
}

// isWordRune is Python's \w in a str pattern: a letter, a number or the underscore.
func isWordRune(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r)
}

// list is value as a list (a non-list raises TypeError, as iterating it would).
func list(value any) []any {
	switch v := value.(type) {
	case []any:
		return v
	case nil:
		raise("TypeError", "'NoneType' object is not iterable")
	case object:
		out := make([]any, 0, v.Len())
		for _, key := range v.Keys() {
			out = append(out, key)
		}
		return out
	case string:
		out := []any{}
		for _, r := range v {
			out = append(out, string(r))
		}
		return out
	}
	raise("TypeError", "'%s' object is not iterable", typeName(value))
	return nil
}

// orList is `value or []` as a list.
func orList(value any) []any {
	if !truthy(value) {
		return nil
	}
	return list(value)
}

// objects is a list whose items are dicts (an item that is not raises when it is read).
func objects(value any) []object {
	items := list(value)
	out := make([]object, len(items))
	for index, entry := range items {
		out[index] = asObject(entry)
	}
	return out
}

// rawNumber is a Python int as a JSON number.
func rawNumber(value *big.Int) jsonvalue.Number { return jsonvalue.Number(value.String()) }
