// Package jsonvalue holds JSON values the way Python's json.loads returns them, so Loomatic's commands pass records and
// API objects through and print them in the stable format their Python originals set (the Go port, #303): objects
// keep their keys' order (a dict's insertion order, the last of a repeated key winning in the first one's place),
// numbers keep Python's int/float distinction, and Str and Repr format a value as Python's str() and repr() do.
//
// A decoded value is nil, bool, string, Number, []any or *Object. Values a port builds may also hold Go ints, int64,
// float64, []string and nested *Object; Str, Repr and Object's MarshalJSON accept them.
//
// Decode (and DecodeString) reads a document with encoding/json, Loads exactly as json.loads does (NaN, Infinity and
// its error messages); ops.go holds the Python operations the ports apply to these values.
package jsonvalue

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/whirmill/loomatic/internal/jsonout"
)

// Number is a JSON number as written: Python reads it as an int when it has no fraction or exponent, else a float.
type Number string

// IsInt reports whether Python reads the number as an int.
func (n Number) IsInt() bool { return !strings.ContainsAny(string(n), ".eEIN") } // NaN and Infinity are floats

// Int64 returns the number as an int64 (a float truncated, as Python's int() does) and whether it fits.
func (n Number) Int64() (int64, bool) {
	if n.IsInt() {
		value, err := strconv.ParseInt(string(n), 10, 64)
		return value, err == nil
	}
	value, err := strconv.ParseFloat(string(n), 64)
	if err != nil || math.IsInf(value, 0) || math.IsNaN(value) || math.Abs(value) >= 1<<63 {
		return 0, false
	}
	return int64(value), true
}

// Float64 returns the number as a float.
func (n Number) Float64() float64 {
	value, _ := strconv.ParseFloat(string(n), 64)
	return value
}

// String is the number as Python's str() prints it (an int's digits; a float's repr).
func (n Number) String() string {
	if n.IsInt() {
		if strings.TrimLeft(string(n), "-0") == "" {
			return "0"
		}
		return string(n)
	}
	return floatText(n.Float64())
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

// MarshalJSON writes the number as json.dumps does.
func (n Number) MarshalJSON() ([]byte, error) {
	if n.IsInt() {
		return []byte(n.String()), nil
	}
	return []byte(floatJSON(n.Float64())), nil
}

func floatJSON(value float64) string {
	switch {
	case math.IsInf(value, 1):
		return "Infinity"
	case math.IsInf(value, -1):
		return "-Infinity"
	case math.IsNaN(value):
		return "NaN"
	}
	return jsonout.PythonFloat(value)
}

// Object is a JSON object whose keys keep their order.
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

// Delete removes key.
func (o *Object) Delete(key string) {
	if _, ok := o.values[key]; !ok {
		return
	}
	delete(o.values, key)
	for index, existing := range o.keys {
		if existing == key {
			o.keys = append(o.keys[:index:index], o.keys[index+1:]...)
			return
		}
	}
}

// Keys returns the keys in order.
func (o *Object) Keys() []string {
	if o == nil {
		return nil
	}
	return append([]string(nil), o.keys...)
}

// Len is the number of keys.
func (o *Object) Len() int {
	if o == nil {
		return 0
	}
	return len(o.keys)
}

// Copy returns a shallow copy ({**o}).
func (o *Object) Copy() *Object {
	out := &Object{values: make(map[string]any, o.Len())}
	for _, key := range o.Keys() {
		out.Set(key, o.values[key])
	}
	return out
}

// MarshalJSON writes the keys in order, on one line (jsonout lays it out).
func (o *Object) MarshalJSON() ([]byte, error) {
	var buffer bytes.Buffer
	buffer.WriteByte('{')
	for index, key := range o.Keys() {
		if index > 0 {
			buffer.WriteByte(',')
		}
		name, err := encode(key)
		if err != nil {
			return nil, err
		}
		buffer.Write(name)
		buffer.WriteByte(':')
		value, err := encode(o.values[key])
		if err != nil {
			return nil, err
		}
		buffer.Write(value)
	}
	buffer.WriteByte('}')
	return buffer.Bytes(), nil
}

func encode(value any) ([]byte, error) {
	switch v := value.(type) {
	case float64:
		return []byte(floatJSON(v)), nil
	case []any:
		var buffer bytes.Buffer
		buffer.WriteByte('[')
		for index, item := range v {
			if index > 0 {
				buffer.WriteByte(',')
			}
			data, err := encode(item)
			if err != nil {
				return nil, err
			}
			buffer.Write(data)
		}
		buffer.WriteByte(']')
		return buffer.Bytes(), nil
	}
	return jsonout.Marshal(value, jsonout.Options{Compact: true, UTF8: true})
}

// Dumps is json.dumps(value, ...) with options (no trailing newline).
func Dumps(value any, options jsonout.Options) (string, error) {
	compact, err := encode(value)
	if err != nil {
		return "", err
	}
	data, err := jsonout.Marshal(json.RawMessage(compact), options)
	return string(data), err
}

// Decode reads one JSON document as json.loads does.
func Decode(data []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	value, err := decodeValue(decoder)
	if err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("extra data after the JSON value")
	}
	return value, nil
}

func decodeValue(decoder *json.Decoder) (any, error) {
	token, err := decoder.Token()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("expecting value: unexpected end of input")
		}
		return nil, err
	}
	switch t := token.(type) {
	case json.Delim:
		switch t {
		case '{':
			object := NewObject()
			for decoder.More() {
				keyToken, err := decoder.Token()
				if err != nil {
					return nil, err
				}
				key, ok := keyToken.(string)
				if !ok {
					return nil, errors.New("expecting a property name")
				}
				value, err := decodeValue(decoder)
				if err != nil {
					return nil, err
				}
				object.Set(key, value)
			}
			if _, err := decoder.Token(); err != nil {
				return nil, err
			}
			return object, nil
		case '[':
			list := []any{}
			for decoder.More() {
				value, err := decodeValue(decoder)
				if err != nil {
					return nil, err
				}
				list = append(list, value)
			}
			if _, err := decoder.Token(); err != nil {
				return nil, err
			}
			return list, nil
		}
		return nil, fmt.Errorf("unexpected %v", t)
	case json.Number:
		return Number(t), nil
	}
	return token, nil // nil, bool or string
}

// Str is Python's str() of a value.
func Str(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case Number:
		return v.String()
	case float64:
		return floatText(v)
	case nil, bool, []any, []string, *Object:
		return Repr(v)
	}
	return fmt.Sprint(value)
}

// Repr is Python's repr() of a value.
func Repr(value any) string {
	switch v := value.(type) {
	case nil:
		return "None"
	case bool:
		if v {
			return "True"
		}
		return "False"
	case string:
		return reprString(v)
	case Number:
		return v.String()
	case float64:
		return floatText(v)
	case []string:
		items := make([]string, len(v))
		for index, item := range v {
			items[index] = reprString(item)
		}
		return "[" + strings.Join(items, ", ") + "]"
	case []any:
		items := make([]string, len(v))
		for index, item := range v {
			items[index] = Repr(item)
		}
		return "[" + strings.Join(items, ", ") + "]"
	case *Object:
		items := make([]string, 0, v.Len())
		for _, key := range v.Keys() {
			item, _ := v.Get(key)
			items = append(items, reprString(key)+": "+Repr(item))
		}
		return "{" + strings.Join(items, ", ") + "}"
	}
	return fmt.Sprint(value)
}

// reprString is Python's repr of a str: single quotes unless it holds one and no double quote, backslash escapes
// for the quote, backslash, \t \n \r and every character Python does not print.
func reprString(text string) string {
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
		case r < 0x80 || unicode.IsPrint(r):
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
