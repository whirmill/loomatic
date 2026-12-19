// Package py reproduces the Python semantics the gpu unit's port needs, so the Go reads, computes and prints what the
// Python did: operations on JSON values (dict.get, d[key], truthiness, ==, <, int()), the exceptions a malformed value
// raises, str.format's mini-language, round(), shlex.quote, fnmatch, str.split/strip on Unicode whitespace, and the
// Mersenne Twister of the random module (the eval fixtures and the bench filler are seeded).
//
// A value is what jsonvalue decodes (nil, bool, string, jsonvalue.Number, []any, *jsonvalue.Object) or a Go int, int64,
// float64 the port computes. A malformed value the Python would have crashed on panics with *Exception (the
// Python exception's name and message); each command's Main recovers it as the Python's handler or traceback did.
// The pilot's tools/discord/internal/discordbot/pyval.go is the model; these are exported for the unit's packages.
package py

import (
	"fmt"
	"math"
	"math/big"
	"strings"
	"unicode"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// Object is a JSON object (a Python dict).
type Object = *jsonvalue.Object

// Number is a JSON number as written.
type Number = jsonvalue.Number

// NewObject returns a dict with these key, value pairs.
func NewObject(pairs ...any) Object { return jsonvalue.NewObject(pairs...) }

// Exception is a Python exception a malformed value raised: Kind is its class name, Message its str().
type Exception struct {
	Kind    string
	Message string
}

func (e *Exception) Error() string { return e.Message }

// Raise panics with a Python exception.
func Raise(kind, format string, args ...any) {
	panic(&Exception{Kind: kind, Message: fmt.Sprintf(format, args...)})
}

// Recover turns a panicking *Exception into an error (other panics go on); use as defer py.Recover(&err).
func Recover(err *error) {
	if recovered := recover(); recovered != nil {
		if exception, ok := recovered.(*Exception); ok {
			*err = exception
			return
		}
		panic(recovered)
	}
}

// Catch runs fn and returns the *Exception it raised, if any.
func Catch(fn func()) (err error) {
	defer Recover(&err)
	fn()
	return nil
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
	case Object:
		return "dict"
	}
	return fmt.Sprintf("%T", value)
}

// AsObject is value as a dict; another type raises what calling .get on it would.
func AsObject(value any) Object {
	if o, ok := value.(Object); ok && o != nil {
		return o
	}
	Raise("AttributeError", "'%s' object has no attribute 'get'", TypeName(value))
	return nil
}

// IsDict reports isinstance(value, dict).
func IsDict(value any) bool {
	o, ok := value.(Object)
	return ok && o != nil
}

// IsList reports isinstance(value, list).
func IsList(value any) bool {
	switch value.(type) {
	case []any, []string:
		return true
	}
	return false
}

// IsStr reports isinstance(value, str).
func IsStr(value any) bool {
	_, ok := value.(string)
	return ok
}

// IsInt reports isinstance(value, int) and not isinstance(value, bool).
func IsInt(value any) bool {
	switch v := value.(type) {
	case int, int64:
		return true
	case jsonvalue.Number:
		return v.IsInt()
	}
	return false
}

// IsIntOrBool reports isinstance(value, int) (a bool is one).
func IsIntOrBool(value any) bool {
	_, ok := value.(bool)
	return ok || IsInt(value)
}

// IsNumber reports a Python int, float or bool.
func IsNumber(value any) bool {
	switch value.(type) {
	case bool, int, int64, float64, jsonvalue.Number:
		return true
	}
	return false
}

// IsIntOrFloat reports isinstance(value, (int, float)) (a bool is an int).
func IsIntOrFloat(value any) bool { return IsNumber(value) }

// Get is value.get(key): nil when the key is missing.
func Get(value any, key string) any {
	item, _ := AsObject(value).Get(key)
	return item
}

// GetOr is value.get(key, fallback).
func GetOr(value any, key string, fallback any) any {
	item, ok := AsObject(value).Get(key)
	if !ok {
		return fallback
	}
	return item
}

// Has is `key in value` for a dict.
func Has(value any, key string) bool { return AsObject(value).Has(key) }

// Item is value[key]: a KeyError when it is missing.
func Item(value any, key string) any {
	switch v := value.(type) {
	case Object:
		if v != nil {
			if found, ok := v.Get(key); ok {
				return found
			}
			Raise("KeyError", "%s", jsonvalue.Repr(key))
		}
	case []any, []string:
		Raise("TypeError", "list indices must be integers or slices, not str")
	case string:
		Raise("TypeError", "string indices must be integers, not 'str'")
	}
	Raise("TypeError", "'%s' object is not subscriptable", TypeName(value))
	return nil
}

// Index is value[index] for a list.
func Index(value any, index int) any {
	items := List(value)
	if index < 0 {
		index += len(items)
	}
	if index < 0 || index >= len(items) {
		Raise("IndexError", "list index out of range")
	}
	return items[index]
}

// Str is Python's str() of a value; Repr its repr().
func Str(value any) string {
	switch v := value.(type) {
	case int:
		return fmt.Sprint(v)
	case int64:
		return fmt.Sprint(v)
	}
	return jsonvalue.Str(value)
}

// Repr is Python's repr() of a value.
func Repr(value any) string {
	switch v := value.(type) {
	case int:
		return fmt.Sprint(v)
	case int64:
		return fmt.Sprint(v)
	}
	return jsonvalue.Repr(value)
}

// Truthy is Python's bool().
func Truthy(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case jsonvalue.Number:
		return v.Float64() != 0 || strings.Contains(string(v), "N") // NaN is true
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
	case Object:
		return v.Len() > 0
	}
	return true
}

// Or is `a or b`.
func Or(a, b any) any {
	if Truthy(a) {
		return a
	}
	return b
}

// AsInt returns a number's integral value (a bool is 0 or 1) and whether value is an integral number.
func AsInt(value any) (int64, bool) {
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

// Float is float(value) for a number (a bool is 0.0 or 1.0); another type raises TypeError, as arithmetic would.
func Float(value any) float64 {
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
	Raise("TypeError", "unsupported operand type(s) for arithmetic: '%s'", TypeName(value))
	return 0
}

// Eq is Python's == on JSON values (numbers compare by value, 1 == 1.0 == True).
func Eq(a, b any) bool {
	if IsNumber(a) && IsNumber(b) {
		x, xInt := AsInt(a)
		y, yInt := AsInt(b)
		if xInt && yInt && IsIntOrBool(a) && IsIntOrBool(b) {
			return x == y
		}
		return Float(a) == Float(b)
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
			y = make([]any, len(other))
			for index, item := range other {
				y[index] = item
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
	case Object:
		y, ok := b.(Object)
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

// Less is Python's < on numbers or strings; another pair raises TypeError, as sorted() would.
func Less(a, b any) bool {
	if !IsNumber(a) || !IsNumber(b) {
		if x, ok := a.(string); ok {
			if y, ok := b.(string); ok {
				return x < y
			}
		}
		Raise("TypeError", "'<' not supported between instances of '%s' and '%s'", TypeName(a), TypeName(b))
	}
	x, xInt := AsInt(a)
	y, yInt := AsInt(b)
	if xInt && yInt && IsIntOrBool(a) && IsIntOrBool(b) {
		return x < y
	}
	return Float(a) < Float(b)
}

// IntBig is Python's int(): a number truncated, a string of decimal digits (spaces around, a sign, single underscores
// between digits; any Unicode decimal digit); anything else raises ValueError or TypeError.
func IntBig(value any) *big.Int {
	switch v := value.(type) {
	case bool, int, int64:
		number, _ := AsInt(v)
		return big.NewInt(number)
	case float64:
		if math.IsNaN(v) {
			Raise("ValueError", "cannot convert float NaN to integer")
		}
		if math.IsInf(v, 0) {
			Raise("OverflowError", "cannot convert float infinity to integer")
		}
		result, _ := big.NewFloat(math.Trunc(v)).Int(nil)
		return result
	case jsonvalue.Number:
		if v.IsInt() {
			result, _ := new(big.Int).SetString(string(v), 10)
			return result
		}
		return IntBig(v.Float64())
	case string:
		if number, ok := parseDecimal(v); ok {
			return number
		}
		Raise("ValueError", "invalid literal for int() with base 10: %s", Repr(v))
	}
	Raise("TypeError", "int() argument must be a string, a bytes-like object or a real number, not '%s'",
		TypeName(value))
	return nil
}

// Int is IntBig as an int64 (larger values raise OverflowError).
func Int(value any) int64 {
	number := IntBig(value)
	if !number.IsInt64() {
		Raise("OverflowError", "int too large to convert")
	}
	return number.Int64()
}

func parseDecimal(text string) (*big.Int, bool) {
	text = strings.TrimFunc(text, IsSpace)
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

// digitValue is a Unicode decimal digit's value: digits sit in runs of ten from their zero.
func digitValue(r rune) int {
	zero := r
	for unicode.IsDigit(zero - 1) {
		zero--
	}
	return int(r-zero) % 10
}

// IsDigits is Python's str.isdigit() (decimal digits; Python also counts superscripts, which no caller meets).
func IsDigits(text string) bool {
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

// List is value as a list (a non-list raises TypeError, as iterating it would; a dict iterates its keys).
func List(value any) []any {
	switch v := value.(type) {
	case []any:
		return v
	case []string:
		out := make([]any, len(v))
		for index, item := range v {
			out[index] = item
		}
		return out
	case nil:
		Raise("TypeError", "'NoneType' object is not iterable")
	case Object:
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
	Raise("TypeError", "'%s' object is not iterable", TypeName(value))
	return nil
}

// OrList is `value or []` as a list.
func OrList(value any) []any {
	if !Truthy(value) {
		return nil
	}
	return List(value)
}

// Contains is `item in container` (a list's items by ==, a dict's keys, a str's substrings).
func Contains(container, item any) bool {
	switch v := container.(type) {
	case Object:
		key, ok := item.(string)
		if !ok {
			return false // only str keys exist in JSON objects
		}
		return v.Has(key)
	case string:
		text, ok := item.(string)
		if !ok {
			Raise("TypeError", "'in <string>' requires string as left operand, not %s", TypeName(item))
		}
		return strings.Contains(v, text)
	}
	for _, entry := range List(container) {
		if Eq(entry, item) {
			return true
		}
	}
	return false
}

// Len is len(value).
func Len(value any) int {
	switch v := value.(type) {
	case string:
		return len([]rune(v))
	case Object:
		return v.Len()
	case []any, []string:
		return len(List(v))
	}
	Raise("TypeError", "object of type '%s' has no len()", TypeName(value))
	return 0
}

// Copy is copy.deepcopy of a JSON value.
func Copy(value any) any {
	switch v := value.(type) {
	case Object:
		out := NewObject()
		for _, key := range v.Keys() {
			item, _ := v.Get(key)
			out.Set(key, Copy(item))
		}
		return out
	case []any:
		out := make([]any, len(v))
		for index, item := range v {
			out[index] = Copy(item)
		}
		return out
	case []string:
		return append([]string(nil), v...)
	}
	return value
}

// ToFloat is the float() builtin: a number, or a str Python reads as a float; anything else raises TypeError.
func ToFloat(value any) float64 {
	if text, ok := value.(string); ok {
		return ParseFloat(text)
	}
	if !IsNumber(value) {
		Raise("TypeError", "float() argument must be a string or a real number, not '%s'", TypeName(value))
	}
	return Float(value)
}

// Add is a + b on numbers: an int when both are ints (a bool counts as one), else a float.
func Add(a, b any) any {
	if IsIntOrBool(a) && IsIntOrBool(b) {
		return new(big.Int).Add(IntBig(a), IntBig(b))
	}
	return Float(a) + Float(b)
}

// Sub is a - b on numbers.
func Sub(a, b any) any {
	if IsIntOrBool(a) && IsIntOrBool(b) {
		return new(big.Int).Sub(IntBig(a), IntBig(b))
	}
	return Float(a) - Float(b)
}

// RoundAny is round(value, digits): an int stays the int, a float is rounded.
func RoundAny(value any, digits int) any {
	if IsIntOrBool(value) {
		return IntBig(value)
	}
	return Round(Float(value), digits)
}

// JSONValue makes a computed value printable by jsonvalue: a *big.Int becomes a Number.
func JSONValue(value any) any {
	if number, ok := value.(*big.Int); ok {
		return Number(number.String())
	}
	return value
}
