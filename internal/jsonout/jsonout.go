// Package jsonout writes JSON the way the Python CLIs it replaces print it with json.dumps, so a port keeps their
// output contracts byte for byte.
//
// The zero Options are json.dumps' defaults: separators ", " and ": ", every non-ASCII character escaped
// (ensure_ascii). Indent is json.dumps' indent (items on their own lines, "," then a newline, ": " after a key, an
// empty container as [] or {}), Compact its separators=(",", ":"), UTF8 its ensure_ascii=False. HTML characters are
// never escaped (encoding/json's default would turn < > & into < ...), nil slices and maps print as [] and {}
// (a Python list or dict is never None by accident: print null with a nil pointer or interface), struct fields keep
// their declaration order and map keys are sorted (sort_keys=True); Object keeps the order its fields are given in
// (a dict's insertion order). Float prints a float as Python's repr does (1.0, 1e-05, 1e+16).
package jsonout

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Options select json.dumps' formatting; the zero value is its default.
type Options struct {
	Indent  int  // json.dumps(indent=N); 0: on one line
	Compact bool // separators=(",", ":") on one line
	UTF8    bool // ensure_ascii=False: non-ASCII characters as they are
}

// Field is one key and value of an Object.
type Field struct {
	Key   string
	Value any
}

// Object is a JSON object whose keys keep the order given (a Python dict's insertion order).
type Object []Field

// MarshalJSON writes the fields in order (keys repeated are written as given).
func (o Object) MarshalJSON() ([]byte, error) {
	var buffer bytes.Buffer
	buffer.WriteByte('{')
	for index, field := range o {
		if index > 0 {
			buffer.WriteByte(',')
		}
		key, err := encode(field.Key)
		if err != nil {
			return nil, err
		}
		buffer.Write(key)
		buffer.WriteByte(':')
		value, err := encode(normalize(reflect.ValueOf(field.Value)))
		if err != nil {
			return nil, err
		}
		buffer.Write(value)
	}
	buffer.WriteByte('}')
	return buffer.Bytes(), nil
}

// Float is a float printed as Python's repr prints it: the shortest digits that read back the same, with ".0" on an
// integral value, in exponent form below 1e-4 or from 1e16 (two exponent digits at least).
type Float float64

// MarshalJSON refuses NaN and the infinities (json.dumps would write invalid JSON for them).
func (f Float) MarshalJSON() ([]byte, error) {
	value := float64(f)
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return nil, fmt.Errorf("jsonout: %v is not JSON", value)
	}
	return []byte(PythonFloat(value)), nil
}

// PythonFloat formats value as Python's repr(float) does.
func PythonFloat(value float64) string {
	if value == 0 {
		if math.Signbit(value) {
			return "-0.0"
		}
		return "0.0"
	}
	scientific := strconv.FormatFloat(value, 'e', -1, 64) // -d.ddde±XX
	mantissa, exponentText, _ := strings.Cut(scientific, "e")
	exponent, _ := strconv.Atoi(exponentText)
	sign := ""
	if strings.HasPrefix(mantissa, "-") {
		sign, mantissa = "-", mantissa[1:]
	}
	digits := strings.Replace(mantissa, ".", "", 1)
	if exponent < -4 || exponent >= 16 {
		out := digits[:1]
		if len(digits) > 1 {
			out += "." + digits[1:]
		}
		expSign := "+"
		if exponent < 0 {
			expSign, exponent = "-", -exponent
		}
		return fmt.Sprintf("%s%se%s%02d", sign, out, expSign, exponent)
	}
	var out string
	switch point := exponent + 1; {
	case point <= 0:
		out = "0." + strings.Repeat("0", -point) + digits
	case point >= len(digits):
		out = digits + strings.Repeat("0", point-len(digits)) + ".0"
	default:
		out = digits[:point] + "." + digits[point:]
	}
	return sign + out
}

// Marshal returns v as json.dumps(v, ...) with options would print it (no trailing newline).
func Marshal(v any, options Options) ([]byte, error) {
	compact, err := encode(normalize(reflect.ValueOf(v)))
	if err != nil {
		return nil, err
	}
	return format(compact, options), nil
}

// Write writes v as print(json.dumps(v, ...)) would: Marshal's bytes and a newline.
func Write(w io.Writer, v any, options Options) error {
	data, err := Marshal(v, options)
	if err != nil {
		return err
	}
	_, err = w.Write(append(data, '\n'))
	return err
}

// encode is encoding/json without HTML escaping, on one line.
func encode(v any) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buffer.Bytes(), []byte("\n")), nil
}

var marshalerType = reflect.TypeFor[json.Marshaler]()

// normalize returns a copy of value with every nil slice and map replaced by an empty one (a json.Marshaler is left
// to itself); the caller's value is never changed.
func normalize(value reflect.Value) any {
	if !value.IsValid() {
		return nil
	}
	return fill(value).Interface()
}

func fill(value reflect.Value) reflect.Value {
	if !value.IsValid() || value.Type().Implements(marshalerType) {
		return value
	}
	switch value.Kind() {
	case reflect.Interface:
		if value.IsNil() {
			return value
		}
		filled := fill(value.Elem())
		out := reflect.New(value.Type()).Elem()
		out.Set(filled)
		return out
	case reflect.Pointer:
		if value.IsNil() {
			return value
		}
		out := reflect.New(value.Type().Elem())
		out.Elem().Set(fill(value.Elem()))
		return out
	case reflect.Slice:
		if value.Type().Elem().Kind() == reflect.Uint8 { // []byte: base64, as encoding/json writes it
			return value
		}
		out := reflect.MakeSlice(value.Type(), value.Len(), value.Len())
		for index := range value.Len() {
			out.Index(index).Set(fill(value.Index(index)))
		}
		return out
	case reflect.Array:
		out := reflect.New(value.Type()).Elem()
		for index := range value.Len() {
			out.Index(index).Set(fill(value.Index(index)))
		}
		return out
	case reflect.Map:
		out := reflect.MakeMapWithSize(value.Type(), value.Len())
		iterator := value.MapRange()
		for iterator.Next() {
			out.SetMapIndex(iterator.Key(), fill(iterator.Value()))
		}
		return out
	case reflect.Struct:
		out := reflect.New(value.Type()).Elem()
		out.Set(value)
		for index := range value.NumField() {
			if field := out.Field(index); field.CanSet() {
				field.Set(fill(value.Field(index)))
			}
		}
		return out
	}
	return value
}

// format re-emits compact JSON (encoding/json's) with json.dumps' separators, indentation and escaping.
func format(compact []byte, options Options) []byte {
	itemSeparator, keySeparator := ", ", ": "
	if options.Compact {
		itemSeparator, keySeparator = ",", ":"
	}
	if options.Indent > 0 {
		itemSeparator = ","
	}
	var out bytes.Buffer
	depth := 0
	newline := func() {
		out.WriteByte('\n')
		out.WriteString(strings.Repeat(" ", options.Indent*depth))
	}
	for index := 0; index < len(compact); index++ {
		switch char := compact[index]; char {
		case '"':
			index = copyString(&out, compact, index, options.UTF8)
		case '{', '[':
			if index+1 < len(compact) && (compact[index+1] == '}' || compact[index+1] == ']') {
				out.WriteByte(char)
				out.WriteByte(compact[index+1])
				index++
				continue
			}
			out.WriteByte(char)
			depth++
			if options.Indent > 0 {
				newline()
			}
		case '}', ']':
			depth--
			if options.Indent > 0 {
				newline()
			}
			out.WriteByte(char)
		case ',':
			out.WriteString(itemSeparator)
			if options.Indent > 0 {
				newline()
			}
		case ':':
			out.WriteString(keySeparator)
		default:
			out.WriteByte(char)
		}
	}
	return out.Bytes()
}

// copyString copies the string starting at compact[start] ('"') to out and returns the index of its closing quote:
// with ensure_ascii, each non-ASCII character (and DEL) as \uXXXX (a surrogate pair above U+FFFF); without it,
// U+2028 and U+2029 as themselves (encoding/json always escapes them; json.dumps does not).
func copyString(out *bytes.Buffer, compact []byte, start int, utf8Out bool) int {
	out.WriteByte('"')
	for index := start + 1; index < len(compact); {
		char := compact[index]
		switch {
		case char == '"':
			out.WriteByte('"')
			return index
		case char == '\\':
			if utf8Out && bytes.HasPrefix(compact[index:], []byte(`\u202`)) && index+5 < len(compact) &&
				(compact[index+5] == '8' || compact[index+5] == '9') {
				out.WriteRune(rune(0x2020 + int(compact[index+5]-'0')))
				index += 6
				continue
			}
			end := index + 2
			if compact[index+1] == 'u' {
				end = index + 6
			}
			out.Write(compact[index:end])
			index = end
		case char < utf8.RuneSelf:
			if char == 0x7f && !utf8Out {
				out.WriteString(`\u007f`)
			} else {
				out.WriteByte(char)
			}
			index++
		default:
			r, size := utf8.DecodeRune(compact[index:])
			if utf8Out {
				out.Write(compact[index : index+size])
			} else if r > 0xffff {
				r -= 0x10000
				fmt.Fprintf(out, `\u%04x\u%04x`, 0xd800+(r>>10), 0xdc00+(r&0x3ff))
			} else {
				fmt.Fprintf(out, `\u%04x`, r)
			}
			index += size
		}
	}
	return len(compact) - 1
}
