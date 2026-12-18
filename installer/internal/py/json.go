package py

import (
	"fmt"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// JSONError is json.JSONDecodeError: its message and where (Python's "<msg>: line L column C (char N)").
type JSONError struct {
	Msg                string
	Line, Column, Char int
}

func (e *JSONError) Error() string {
	return fmt.Sprintf("%s: line %d column %d (char %d)", e.Msg, e.Line, e.Column, e.Char)
}

type decoder struct {
	text  []rune
	index int
}

func (d *decoder) fail(msg string, at int) error {
	line, column := 1, at+1
	for _, r := range d.text[:at] {
		if r == '\n' {
			line++
		}
	}
	if newline := lastIndexRune(d.text[:at], '\n'); newline >= 0 {
		column = at - newline
	}
	return &JSONError{Msg: msg, Line: line, Column: column, Char: at}
}

func lastIndexRune(text []rune, target rune) int {
	for index := len(text) - 1; index >= 0; index-- {
		if text[index] == target {
			return index
		}
	}
	return -1
}

// Loads is json.loads(text): objects keep their keys' order (a repeated key's last value in its first place), ints
// beyond int64 become *big.Int, and NaN, Infinity and -Infinity are read as Python reads them.
func Loads(text string) (any, error) {
	d := &decoder{text: []rune(text)}
	d.space()
	value, err := d.value()
	if err != nil {
		return nil, err
	}
	d.space()
	if d.index != len(d.text) {
		return nil, d.fail("Extra data", d.index)
	}
	return value, nil
}

func (d *decoder) space() {
	for d.index < len(d.text) {
		switch d.text[d.index] {
		case ' ', '\t', '\n', '\r':
			d.index++
		default:
			return
		}
	}
}

func (d *decoder) has(word string) bool {
	runes := []rune(word)
	return d.index+len(runes) <= len(d.text) && string(d.text[d.index:d.index+len(runes)]) == word
}

func (d *decoder) value() (any, error) {
	if d.index >= len(d.text) {
		return nil, d.fail("Expecting value", d.index)
	}
	switch r := d.text[d.index]; {
	case r == '{':
		return d.object()
	case r == '[':
		return d.array()
	case r == '"':
		return d.string()
	case d.has("null"):
		d.index += 4
		return nil, nil
	case d.has("true"):
		d.index += 4
		return true, nil
	case d.has("false"):
		d.index += 5
		return false, nil
	case d.has("NaN"):
		d.index += 3
		return math.NaN(), nil
	case d.has("Infinity"):
		d.index += 8
		return math.Inf(1), nil
	case d.has("-Infinity"):
		d.index += 9
		return math.Inf(-1), nil
	case r == '-' || (r >= '0' && r <= '9'):
		return d.number()
	}
	return nil, d.fail("Expecting value", d.index)
}

func isDigit(r rune) bool { return r >= '0' && r <= '9' }

func (d *decoder) number() (any, error) {
	start := d.index
	if d.text[d.index] == '-' {
		d.index++
	}
	if d.index >= len(d.text) || !isDigit(d.text[d.index]) {
		return nil, d.fail("Expecting value", start)
	}
	if d.text[d.index] == '0' {
		d.index++
	} else {
		for d.index < len(d.text) && isDigit(d.text[d.index]) {
			d.index++
		}
	}
	integer := true
	if d.index+1 < len(d.text) && d.text[d.index] == '.' && isDigit(d.text[d.index+1]) {
		integer = false
		d.index++
		for d.index < len(d.text) && isDigit(d.text[d.index]) {
			d.index++
		}
	}
	if d.index < len(d.text) && (d.text[d.index] == 'e' || d.text[d.index] == 'E') {
		save := d.index
		d.index++
		if d.index < len(d.text) && (d.text[d.index] == '+' || d.text[d.index] == '-') {
			d.index++
		}
		if d.index < len(d.text) && isDigit(d.text[d.index]) {
			integer = false
			for d.index < len(d.text) && isDigit(d.text[d.index]) {
				d.index++
			}
		} else {
			d.index = save
		}
	}
	literal := string(d.text[start:d.index])
	if integer {
		if value, err := strconv.ParseInt(literal, 10, 64); err == nil {
			return value, nil
		}
		// Python's int() refuses a literal past sys.get_int_max_str_digits() (4300 by default): a ValueError.
		if digits := len(strings.TrimPrefix(literal, "-")); digits > IntMaxStrDigits {
			return nil, &IntDigitsError{digits}
		}
		value, _ := new(big.Int).SetString(literal, 10)
		return value, nil
	}
	value, err := strconv.ParseFloat(literal, 64)
	if err != nil && !strings.Contains(err.Error(), "range") {
		return nil, d.fail("Expecting value", start)
	}
	return value, nil
}

func (d *decoder) string() (string, error) {
	start := d.index
	d.index++ // the opening quote
	var out strings.Builder
	for {
		if d.index >= len(d.text) {
			return "", d.fail("Unterminated string starting at", start)
		}
		r := d.text[d.index]
		switch {
		case r == '"':
			d.index++
			return out.String(), nil
		case r == '\\':
			if d.index+1 >= len(d.text) {
				return "", d.fail("Unterminated string starting at", start)
			}
			escape := d.text[d.index+1]
			switch escape {
			case '"', '\\', '/':
				out.WriteRune(escape)
			case 'b':
				out.WriteByte('\b')
			case 'f':
				out.WriteByte('\f')
			case 'n':
				out.WriteByte('\n')
			case 'r':
				out.WriteByte('\r')
			case 't':
				out.WriteByte('\t')
			case 'u':
				code, ok := d.hex4(d.index + 2)
				if !ok {
					return "", d.fail("Invalid \\uXXXX escape", d.index+1)
				}
				d.index += 6
				if utf16.IsSurrogate(rune(code)) && code < 0xdc00 && d.index+1 < len(d.text) &&
					d.text[d.index] == '\\' && d.text[d.index+1] == 'u' {
					if low, ok := d.hex4(d.index + 2); ok && low >= 0xdc00 && low <= 0xdfff {
						out.WriteRune(utf16.DecodeRune(rune(code), rune(low)))
						d.index += 6
						continue
					}
				}
				if utf16.IsSurrogate(rune(code)) {
					out.WriteRune(utf8.RuneError) // a lone surrogate: Go strings cannot hold it
				} else {
					out.WriteRune(rune(code))
				}
				continue
			default:
				return "", d.fail("Invalid \\escape", d.index)
			}
			d.index += 2
		case r < 0x20:
			return "", d.fail("Invalid control character at", d.index)
		default:
			out.WriteRune(r)
			d.index++
		}
	}
}

func (d *decoder) hex4(at int) (int, bool) {
	if at+4 > len(d.text) {
		return 0, false
	}
	text := string(d.text[at : at+4])
	if strings.ContainsAny(text, "xX+-") {
		return 0, false
	}
	value, err := strconv.ParseUint(text, 16, 32)
	return int(value), err == nil
}

func (d *decoder) object() (any, error) {
	d.index++
	object := NewObject()
	d.space()
	if d.index < len(d.text) && d.text[d.index] == '}' {
		d.index++
		return object, nil
	}
	for {
		if d.index >= len(d.text) || d.text[d.index] != '"' {
			return nil, d.fail("Expecting property name enclosed in double quotes", d.index)
		}
		key, err := d.string()
		if err != nil {
			return nil, err
		}
		d.space()
		if d.index >= len(d.text) || d.text[d.index] != ':' {
			return nil, d.fail("Expecting ':' delimiter", d.index)
		}
		d.index++
		d.space()
		value, err := d.value()
		if err != nil {
			return nil, err
		}
		object.Set(key, value)
		d.space()
		if d.index >= len(d.text) {
			return nil, d.fail("Expecting ',' delimiter", d.index)
		}
		switch d.text[d.index] {
		case '}':
			d.index++
			return object, nil
		case ',':
			d.index++
			d.space()
			if d.index < len(d.text) && d.text[d.index] == '}' {
				return nil, d.fail("Illegal trailing comma before end of object", d.index-1)
			}
		default:
			return nil, d.fail("Expecting ',' delimiter", d.index)
		}
	}
}

func (d *decoder) array() (any, error) {
	d.index++
	list := []any{}
	d.space()
	if d.index < len(d.text) && d.text[d.index] == ']' {
		d.index++
		return list, nil
	}
	for {
		value, err := d.value()
		if err != nil {
			return nil, err
		}
		list = append(list, value)
		d.space()
		if d.index >= len(d.text) {
			return nil, d.fail("Expecting ',' delimiter", d.index)
		}
		switch d.text[d.index] {
		case ']':
			d.index++
			return list, nil
		case ',':
			d.index++
			d.space()
			if d.index < len(d.text) && d.text[d.index] == ']' {
				return nil, d.fail("Illegal trailing comma before end of array", d.index-1)
			}
		default:
			return nil, d.fail("Expecting ',' delimiter", d.index)
		}
	}
}

// DumpOptions are json.dumps' keyword arguments; the zero value is its default (one line, ", " and ": ",
// ensure_ascii).
type DumpOptions struct {
	Indent   int  // indent=N (0: None, on one line)
	SortKeys bool // sort_keys=True
	UTF8     bool // ensure_ascii=False
	Compact  bool // separators=(",", ":")
}

// Dumps is json.dumps(value, ...). A value json.dumps cannot serialize is a TypeError (an error naming its type).
func Dumps(value any, options DumpOptions) (string, error) {
	var out strings.Builder
	if err := dump(&out, value, options, 0); err != nil {
		return "", err
	}
	return out.String(), nil
}

// MustDumps is Dumps for values built of JSON types only.
func MustDumps(value any, options DumpOptions) string {
	text, err := Dumps(value, options)
	if err != nil {
		panic(err)
	}
	return text
}

func dump(out *strings.Builder, value any, options DumpOptions, depth int) error {
	itemSeparator, keySeparator := ", ", ": "
	if options.Compact {
		itemSeparator, keySeparator = ",", ":"
	}
	if options.Indent > 0 {
		itemSeparator = ","
	}
	newline := func(level int) {
		if options.Indent > 0 {
			out.WriteByte('\n')
			out.WriteString(strings.Repeat(" ", options.Indent*level))
		}
	}
	switch v := value.(type) {
	case nil:
		out.WriteString("null")
	case bool:
		if v {
			out.WriteString("true")
		} else {
			out.WriteString("false")
		}
	case int:
		out.WriteString(strconv.Itoa(v))
	case int64:
		out.WriteString(strconv.FormatInt(v, 10))
	case *big.Int:
		out.WriteString(v.String())
	case float64:
		switch {
		case math.IsNaN(v):
			out.WriteString("NaN")
		case math.IsInf(v, 1):
			out.WriteString("Infinity")
		case math.IsInf(v, -1):
			out.WriteString("-Infinity")
		default:
			out.WriteString(floatText(v))
		}
	case string:
		out.WriteString(QuoteJSON(v, !options.UTF8))
	case []string:
		return dump(out, Strings(v), options, depth)
	case []any:
		if len(v) == 0 {
			out.WriteString("[]")
			return nil
		}
		out.WriteByte('[')
		for index, item := range v {
			if index > 0 {
				out.WriteString(itemSeparator)
			}
			newline(depth + 1)
			if err := dump(out, item, options, depth+1); err != nil {
				return err
			}
		}
		newline(depth)
		out.WriteByte(']')
	case *Object:
		if v.Len() == 0 {
			out.WriteString("{}")
			return nil
		}
		keys := v.Keys()
		if options.SortKeys {
			slices.Sort(keys)
		}
		out.WriteByte('{')
		for index, key := range keys {
			if index > 0 {
				out.WriteString(itemSeparator)
			}
			newline(depth + 1)
			out.WriteString(QuoteJSON(key, !options.UTF8))
			out.WriteString(keySeparator)
			if err := dump(out, v.values[key], options, depth+1); err != nil {
				return err
			}
		}
		newline(depth)
		out.WriteByte('}')
	default:
		return fmt.Errorf("Object of type %s is not JSON serializable", TypeName(value))
	}
	return nil
}

// QuoteJSON is json.dumps of a str: ascii escapes every non-ASCII character as \uXXXX (ensure_ascii).
func QuoteJSON(text string, ascii bool) string {
	var out strings.Builder
	out.WriteByte('"')
	for _, r := range text {
		switch r {
		case '"':
			out.WriteString(`\"`)
		case '\\':
			out.WriteString(`\\`)
		case '\n':
			out.WriteString(`\n`)
		case '\r':
			out.WriteString(`\r`)
		case '\t':
			out.WriteString(`\t`)
		case '\b':
			out.WriteString(`\b`)
		case '\f':
			out.WriteString(`\f`)
		default:
			switch {
			case r < 0x20 || (ascii && r == 0x7f):
				fmt.Fprintf(&out, `\u%04x`, r)
			case ascii && r > 0x7f:
				if r > 0xffff {
					high, low := utf16.EncodeRune(r)
					fmt.Fprintf(&out, `\u%04x\u%04x`, high, low)
				} else {
					fmt.Fprintf(&out, `\u%04x`, r)
				}
			default:
				out.WriteRune(r)
			}
		}
	}
	out.WriteByte('"')
	return out.String()
}

// IntMaxStrDigits is Python's default sys.get_int_max_str_digits().
const IntMaxStrDigits = 4300

// IntDigitsError is the ValueError Python's json raises for an integer literal past IntMaxStrDigits.
type IntDigitsError struct{ Digits int }

func (e *IntDigitsError) Error() string {
	return fmt.Sprintf("Exceeds the limit (%d digits) for integer string conversion: value has %d digits; use "+
		"sys.set_int_max_str_digits() to increase the limit", IntMaxStrDigits, e.Digits)
}
