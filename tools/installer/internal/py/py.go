// Package py holds values the way the Python installer held them, so the Go port reads, compares, prints and writes
// its JSON and TOML files byte for byte as the Python did (the installer keeps every on-disk format until its
// switchover).
//
// A value is nil (None), bool, int64 (int), *big.Int (an int beyond int64), float64 (float), string (str), []any
// (list), *Object (dict, keys in insertion order) or, from TOML only, a Datetime. Loads is json.loads, Dumps
// json.dumps, LoadsTOML tomllib.loads (tables in document order), Repr repr(), Str str(), Equal ==, Truthy bool(),
// DeepCopy copy.deepcopy.
//
// The helpers come from the discord pilot (its pyjson, now internal/jsonvalue, and pyval), extended for the installer:
// an own JSON reader (json.loads' NaN, Infinity and duplicate keys), sort_keys and the TOML reader.
package py

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"math/big"
	"slices"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/whirmill/loomatic/internal/jsonout"
)

// Object is a dict: its keys keep their insertion order (a repeated Set keeps the key's place).
type Object struct {
	keys   []string
	values map[string]any
}

// NewObject returns an object with these key, value pairs (keys are strings).
func NewObject(pairs ...any) *Object {
	o := &Object{values: map[string]any{}}
	for index := 0; index+1 < len(pairs); index += 2 {
		o.Set(pairs[index].(string), pairs[index+1])
	}
	return o
}

// Get returns the value of key and whether the object has it.
func (o *Object) Get(key string) (any, bool) {
	if o == nil {
		return nil, false
	}
	value, ok := o.values[key]
	return value, ok
}

// Value is dict.get(key): nil when absent.
func (o *Object) Value(key string) any {
	value, _ := o.Get(key)
	return value
}

// Has reports whether the object has key.
func (o *Object) Has(key string) bool {
	_, ok := o.Get(key)
	return ok
}

// Set gives key a value: a new key goes last, an existing one keeps its place. It returns the object.
func (o *Object) Set(key string, value any) *Object {
	if o.values == nil {
		o.values = map[string]any{}
	}
	if _, ok := o.values[key]; !ok {
		o.keys = append(o.keys, key)
	}
	o.values[key] = value
	return o
}

// SetDefault is dict.setdefault(key, value): the value key has, else value, set.
func (o *Object) SetDefault(key string, value any) any {
	if existing, ok := o.Get(key); ok {
		return existing
	}
	o.Set(key, value)
	return value
}

// Delete removes key (nothing when absent).
func (o *Object) Delete(key string) {
	if o == nil {
		return
	}
	if _, ok := o.values[key]; !ok {
		return
	}
	delete(o.values, key)
	if index := slices.Index(o.keys, key); index >= 0 {
		o.keys = slices.Delete(o.keys, index, index+1)
	}
}

// Pop is dict.pop(key, None).
func (o *Object) Pop(key string) any {
	value, ok := o.Get(key)
	if ok {
		o.Delete(key)
	}
	return value
}

// Keys returns the keys in order.
func (o *Object) Keys() []string {
	if o == nil {
		return nil
	}
	return slices.Clone(o.keys)
}

// Len is the number of keys.
func (o *Object) Len() int {
	if o == nil {
		return 0
	}
	return len(o.keys)
}

// Copy returns a shallow copy ({**o}; an empty object for nil).
func (o *Object) Copy() *Object {
	out := &Object{values: make(map[string]any, o.Len())}
	for _, key := range o.Keys() {
		out.Set(key, o.values[key])
	}
	return out
}

// Update is dict.update(other): other's keys set in its order.
func (o *Object) Update(other *Object) *Object {
	for _, key := range other.Keys() {
		o.Set(key, other.values[key])
	}
	return o
}

// Merged is {**o, **other}.
func (o *Object) Merged(other *Object) *Object { return o.Copy().Update(other) }

// Datetime is a TOML date, time or date-time, kept as written (tomllib's datetime, date and time objects).
type Datetime struct {
	Text string // as the TOML document wrote it, normalized by the TOML reader
	Kind string // "datetime", "date" or "time"
}

// DeepCopy is copy.deepcopy of a value.
func DeepCopy(value any) any {
	switch v := value.(type) {
	case []any:
		out := make([]any, len(v))
		for index, item := range v {
			out[index] = DeepCopy(item)
		}
		return out
	case *Object:
		if v == nil {
			return v
		}
		out := &Object{values: make(map[string]any, v.Len())}
		for _, key := range v.keys {
			out.Set(key, DeepCopy(v.values[key]))
		}
		return out
	case []string:
		return slices.Clone(v)
	}
	return value
}

// TypeName is type(value).__name__.
func TypeName(value any) string {
	switch value.(type) {
	case nil:
		return "NoneType"
	case bool:
		return "bool"
	case int, int64, *big.Int:
		return "int"
	case float64:
		return "float"
	case string:
		return "str"
	case []any, []string:
		return "list"
	case *Object:
		return "dict"
	case Datetime:
		return value.(Datetime).Kind
	}
	return fmt.Sprintf("%T", value)
}

// IsInt reports a Python int (bool excluded, as isinstance(value, int) and not bool would).
func IsInt(value any) bool {
	switch value.(type) {
	case int, int64, *big.Int:
		return true
	}
	return false
}

// AsInt returns an int value (a bool as 0 or 1, as Python's int subclass) and whether it is one that fits.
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
	case *big.Int:
		if v.IsInt64() {
			return v.Int64(), true
		}
	}
	return 0, false
}

// Truthy is bool(value).
func Truthy(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case int:
		return v != 0
	case int64:
		return v != 0
	case *big.Int:
		return v.Sign() != 0
	case float64:
		return v != 0
	case string:
		return v != ""
	case []any:
		return len(v) > 0
	case []string:
		return len(v) > 0
	case *Object:
		return v.Len() > 0
	}
	return true
}

// number returns a numeric value (bool, int or float) as a big.Float and whether it is one.
func number(value any) (*big.Float, bool) {
	switch v := value.(type) {
	case bool:
		if v {
			return big.NewFloat(1), true
		}
		return big.NewFloat(0), true
	case int:
		return new(big.Float).SetInt64(int64(v)), true
	case int64:
		return new(big.Float).SetInt64(v), true
	case *big.Int:
		return new(big.Float).SetInt(v), true
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, false
		}
		return big.NewFloat(v), true
	}
	return nil, false
}

// Equal is Python's ==: numbers by value (True == 1 == 1.0), lists in order, dicts whatever their order.
func Equal(a, b any) bool {
	if x, ok := a.(float64); ok && (math.IsNaN(x) || math.IsInf(x, 0)) {
		y, ok := b.(float64)
		return ok && x == y // NaN != NaN, as Python's
	}
	if y, ok := b.(float64); ok && (math.IsNaN(y) || math.IsInf(y, 0)) {
		return false
	}
	if x, ok := number(a); ok {
		y, ok := number(b)
		return ok && x.Cmp(y) == 0
	}
	switch x := a.(type) {
	case nil:
		return b == nil
	case string:
		y, ok := b.(string)
		return ok && x == y
	case []string:
		return Equal(Strings(x), b)
	case []any:
		var y []any
		switch other := b.(type) {
		case []any:
			y = other
		case []string:
			y = Strings(other)
		default:
			return false
		}
		if len(x) != len(y) {
			return false
		}
		for index := range x {
			if !Equal(x[index], y[index]) {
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
			other, ok := y.Get(key)
			if !ok || !Equal(x.values[key], other) {
				return false
			}
		}
		return true
	case Datetime:
		y, ok := b.(Datetime)
		return ok && x == y
	}
	return false
}

// Strings returns a []string as a list.
func Strings(items []string) []any {
	out := make([]any, len(items))
	for index, item := range items {
		out[index] = item
	}
	return out
}

// StringList returns value as its strings when it is a list of strings only.
func StringList(value any) ([]string, bool) {
	switch v := value.(type) {
	case []string:
		return v, true
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			text, ok := item.(string)
			if !ok {
				return nil, false
			}
			out = append(out, text)
		}
		return out, true
	}
	return nil, false
}

// Str is str(value).
func Str(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case float64:
		return floatText(v)
	case Datetime:
		return strings.Replace(v.Text, "T", " ", 1)
	}
	return Repr(value)
}

func floatText(value float64) string {
	switch {
	case math.IsInf(value, 1):
		return "inf"
	case math.IsInf(value, -1):
		return "-inf"
	case math.IsNaN(value):
		return "nan"
	}
	return jsonout.PythonFloat(value)
}

// Repr is repr(value).
func Repr(value any) string {
	switch v := value.(type) {
	case nil:
		return "None"
	case bool:
		if v {
			return "True"
		}
		return "False"
	case int:
		return fmt.Sprint(v)
	case int64:
		return fmt.Sprint(v)
	case *big.Int:
		return v.String()
	case float64:
		return floatText(v)
	case string:
		return ReprString(v)
	case []string:
		return Repr(Strings(v))
	case []any:
		items := make([]string, len(v))
		for index, item := range v {
			items[index] = Repr(item)
		}
		return "[" + strings.Join(items, ", ") + "]"
	case *Object:
		items := make([]string, 0, v.Len())
		for _, key := range v.Keys() {
			items = append(items, ReprString(key)+": "+Repr(v.values[key]))
		}
		return "{" + strings.Join(items, ", ") + "}"
	case Datetime:
		return fmt.Sprintf("%s(%s)", v.Kind, v.Text)
	}
	return fmt.Sprint(value)
}

// ReprString is repr() of a str: single quotes unless it holds one and no double quote, backslash escapes for the
// quote, the backslash, \t \n \r and every character Python does not print.
func ReprString(text string) string {
	quote := '\''
	if strings.ContainsRune(text, '\'') && !strings.ContainsRune(text, '"') {
		quote = '"'
	}
	var out strings.Builder
	out.WriteRune(quote)
	for _, r := range text {
		switch {
		case r == quote || r == '\\':
			out.WriteRune('\\')
			out.WriteRune(r)
		case r == '\t':
			out.WriteString(`\t`)
		case r == '\n':
			out.WriteString(`\n`)
		case r == '\r':
			out.WriteString(`\r`)
		case r == utf8.RuneError:
			out.WriteRune(r)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&out, `\x%02x`, r)
		case r < 0x80 || (unicode.IsPrint(r) && r != 0xa0 && r != 0xad):
			out.WriteRune(r)
		case r < 0x100:
			fmt.Fprintf(&out, `\x%02x`, r)
		case r < 0x10000:
			fmt.Fprintf(&out, `\u%04x`, r)
		default:
			fmt.Fprintf(&out, `\U%08x`, r)
		}
	}
	out.WriteRune(quote)
	return out.String()
}

// Error is what the Python would have raised as an exception the installer does not catch (a malformed manifest or
// record shape): the Go port panics with it, and the command's Main prints it as Python's last traceback line
// ("<Kind>: <Message>") and exits 1.
type Error struct{ Kind, Message string }

func (e *Error) Error() string { return e.Kind + ": " + e.Message }

// Raise panics with an Error.
func Raise(kind, format string, args ...any) {
	panic(&Error{kind, fmt.Sprintf(format, args...)})
}

// Dict is a value used as a dict (its .get, .items): an *Object, an empty one for a missing value (nil); any other
// value raises AttributeError as Python's attribute lookup would.
func Dict(value any) *Object {
	switch v := value.(type) {
	case *Object:
		if v == nil {
			return NewObject()
		}
		return v
	case nil:
		return NewObject()
	}
	Raise("AttributeError", "'%s' object has no attribute 'get'", TypeName(value))
	return nil
}

// AsDict returns value as an *Object and whether it is one (isinstance(value, dict)).
func AsDict(value any) (*Object, bool) {
	object, ok := value.(*Object)
	return object, ok && object != nil
}

// Iter is iterating over a value as a list: a list's items, a dict's keys, a str's characters; nil (a missing
// value iterated as []) is empty; anything else raises TypeError.
func Iter(value any) []any {
	switch v := value.(type) {
	case nil:
		return nil
	case []any:
		return v
	case []string:
		return Strings(v)
	case *Object:
		return Strings(v.Keys())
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

// Get is value.get(key) of a dict-like value (Dict).
func Get(value any, key string) any { return Dict(value).Value(key) }

// GetOr is value.get(key, fallback).
func GetOr(value any, key string, fallback any) any {
	if found, ok := Dict(value).Get(key); ok {
		return found
	}
	return fallback
}

// Text is value when it is a str, else "".
func Text(value any) string {
	text, _ := value.(string)
	return text
}

// OSErrorText is str() of the OSError Python would have raised for err: "[Errno N] <strerror>: '<path>'" for a path
// error, else the error's text.
func OSErrorText(err error) string {
	var pathError *fs.PathError
	if errors.As(err, &pathError) {
		var errno syscall.Errno
		if errors.As(pathError.Err, &errno) {
			return fmt.Sprintf("[Errno %d] %s: %s", int(errno), Strerror(errno), ReprString(pathError.Path))
		}
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return fmt.Sprintf("[Errno %d] %s", int(errno), Strerror(errno))
	}
	return err.Error()
}

// Strerror is the C library's message of an errno (Go's, capitalized as the C library writes it).
func Strerror(errno syscall.Errno) string {
	text := errno.Error()
	if text == "" {
		return text
	}
	return strings.ToUpper(text[:1]) + text[1:]
}
