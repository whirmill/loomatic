package memory

// Python's semantics where the CLI's behavior depends on them: str methods (strip, lower, casefold, splitlines), the
// Unicode classes of a str pattern (\s, \w, \d), truthiness, == and str() of JSON values. The Python CLI is the
// specification; these keep the port's outputs equal to its outputs.

import (
	"fmt"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// object is a JSON object (a Python dict).
type object = *jsonvalue.Object

func newObject(pairs ...any) object { return jsonvalue.NewObject(pairs...) }

// isSpace is Python's str.isspace() for one character (the \s of a str pattern).
func isSpace(r rune) bool {
	switch {
	case r >= '\t' && r <= '\r', r == ' ', r >= 0x1c && r <= 0x1f, r == 0x85, r == 0xa0, r == 0x1680,
		r >= 0x2000 && r <= 0x200a, r == 0x2028, r == 0x2029, r == 0x202f, r == 0x205f, r == 0x3000:
		return true
	}
	return false
}

// spaceClass is isSpace as the body of an RE2 character class.
const spaceClass = `\t-\r \x1c-\x1f\x{85}\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}`

// wordClass is a str pattern's \w (str.isalnum() or "_") as the body of an RE2 character class.
const wordClass = `\p{L}\p{N}_`

// digitClass is a str pattern's \d (a Unicode decimal digit).
const digitClass = `\p{Nd}`

// isWord is the \w of a str pattern: a letter, a number or the underscore.
func isWord(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r) }

// strip is str.strip() (Python's whitespace).
func strip(text string) string { return strings.TrimFunc(text, isSpace) }

// rstrip is str.rstrip().
func rstrip(text string) string { return strings.TrimRightFunc(text, isSpace) }

// lower is str.lower(): the full lowercase mapping (İ becomes i and a combining dot; a final sigma ς).
func lower(text string) string {
	runes := []rune(text)
	var out strings.Builder
	for index, r := range runes {
		switch {
		case r == 'İ':
			out.WriteString("i̇")
		case r == 'Σ' && finalSigma(runes, index):
			out.WriteRune('ς')
		default:
			out.WriteRune(unicode.ToLower(r))
		}
	}
	return out.String()
}

// finalSigma is Unicode's Final_Sigma condition as Python applies it: a cased letter before (case-ignorable ones
// skipped) and none after.
func finalSigma(runes []rune, index int) bool {
	cased := func(r rune) bool { return unicode.IsUpper(r) || unicode.IsLower(r) || unicode.IsTitle(r) }
	ignorable := func(r rune) bool {
		return unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf, unicode.Lm, unicode.Sk) || r == '\'' || r == '.' || r == ':'
	}
	before := false
	for j := index - 1; j >= 0; j-- {
		if ignorable(runes[j]) {
			continue
		}
		before = cased(runes[j])
		break
	}
	if !before {
		return false
	}
	for j := index + 1; j < len(runes); j++ {
		if ignorable(runes[j]) {
			continue
		}
		return !cased(runes[j])
	}
	return true
}

// casefold is str.casefold(): simple case folding (lower of upper) with the multi-character folds of the common
// letters; Python's full table differs only for rare ligatures and Greek iota-subscript forms.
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

// lineBreak is a character str.splitlines() splits at.
func lineBreak(r rune) bool {
	switch r {
	case '\n', '\r', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x85, 0x2028, 0x2029:
		return true
	}
	return false
}

// splitlines is str.splitlines(): lines without their ends ("\r\n" is one end), no empty last line.
func splitlines(text string) []string {
	var lines []string
	start := 0
	for index := 0; index < len(text); {
		r, size := utf8.DecodeRuneInString(text[index:])
		if !lineBreak(r) {
			index += size
			continue
		}
		lines = append(lines, text[start:index])
		index += size
		if r == '\r' && index < len(text) && text[index] == '\n' {
			index++
		}
		start = index
	}
	if start < len(text) {
		lines = append(lines, text[start:])
	}
	return lines
}

// universalNewlines is what a text-mode pipe reads (subprocess text=True): "\r\n" and "\r" become "\n".
func universalNewlines(text string) string {
	if !strings.Contains(text, "\r") {
		return text
	}
	return strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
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
	case []byte:
		return len(v) > 0
	case []any:
		return len(v) > 0
	case []string:
		return len(v) > 0
	case object:
		return v.Len() > 0
	}
	return true
}

// asInt returns a number's integral value (a bool is 0 or 1) and whether value is an integral number.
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
		return int64(v), v == math.Trunc(v) && math.Abs(v) < 1<<63
	case jsonvalue.Number:
		if v.IsInt() {
			return v.Int64()
		}
		f := v.Float64()
		return int64(f), f == math.Trunc(f) && math.Abs(f) < 1<<63
	}
	return 0, false
}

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

// pyEq is Python's == on JSON (and SQLite) values: numbers by value (1 == 1.0 == True).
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
	case []byte:
		y, ok := b.([]byte)
		return ok && string(x) == string(y)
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

// str is Python's str() of a value (SQLite's int64, float64, []byte included).
func str(value any) string {
	switch v := value.(type) {
	case int:
		return fmt.Sprint(v)
	case int64:
		return fmt.Sprint(v)
	case []byte:
		return bytesRepr(v)
	}
	return jsonvalue.Str(value)
}

// bytesRepr is Python's repr() of bytes: b'...' (or b"..." when it holds a single quote and no double quote).
func bytesRepr(data []byte) string {
	quote := byte('\'')
	if strings.IndexByte(string(data), '\'') >= 0 && strings.IndexByte(string(data), '"') < 0 {
		quote = '"'
	}
	var out strings.Builder
	out.WriteString("b")
	out.WriteByte(quote)
	for _, c := range data {
		switch {
		case c == quote || c == '\\':
			out.WriteByte('\\')
			out.WriteByte(c)
		case c == '\t':
			out.WriteString(`\t`)
		case c == '\n':
			out.WriteString(`\n`)
		case c == '\r':
			out.WriteString(`\r`)
		case c < 0x20 || c >= 0x7f:
			fmt.Fprintf(&out, `\x%02x`, c)
		default:
			out.WriteByte(c)
		}
	}
	out.WriteByte(quote)
	return out.String()
}

// get is dict.get(key) on a row (nil when missing or not a dict).
func get(row object, key string) any {
	value, _ := row.Get(key)
	return value
}

// getStr is str(row.get(key) or "").
func getStr(row object, key string) string {
	value := get(row, key)
	if !truthy(value) {
		return ""
	}
	return str(value)
}

// isStr reports a str equal to text.
func isStr(value any, text string) bool {
	s, ok := value.(string)
	return ok && s == text
}

// digitValue is a Unicode decimal digit's value: digits sit in runs of ten from their zero (adjacent runs too).
func digitValue(r rune) int {
	zero := r
	for unicode.Is(unicode.Nd, zero-1) {
		zero--
	}
	return int(r-zero) % 10
}

// pyInt is int() of a str of decimal digits (any Unicode decimal digit); ok false when it is not one.
func pyInt(text string) (int, bool) {
	if text == "" {
		return 0, false
	}
	value := 0
	for _, r := range text {
		if !unicode.Is(unicode.Nd, r) {
			return 0, false
		}
		value = value*10 + digitValue(r)
	}
	return value, true
}
