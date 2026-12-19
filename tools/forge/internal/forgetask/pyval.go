package forgetask

// Python's operations on JSON and TOML values and strings, so the port reads gh's objects and the policy as the
// Python did. A malformed value the Python would have crashed on (a missing key, a value of the wrong type) panics
// with *Unexpected, the Python exception's name and message; Main recovers it into "unexpected <Kind>: ..." and exit
// 1 where the Python printed a traceback and exited 1. Nothing else panics.

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// Unexpected is what the Python would have raised as another exception.
type Unexpected struct{ Kind, Message string }

func (e *Unexpected) Error() string { return e.Kind + ": " + e.Message }

func raise(kind, format string, args ...any) {
	panic(&Unexpected{Kind: kind, Message: fmt.Sprintf(format, args...)})
}

type object = *jsonvalue.Object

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
	case time.Time:
		return tomlTimeKind(v)
	}
	return fmt.Sprintf("%T", value)
}

func asObject(value any) object {
	if o, ok := value.(object); ok && o != nil {
		return o
	}
	raise("AttributeError", "'%s' object has no attribute 'get'", typeName(value))
	return nil
}

// get is value.get(key).
func get(value any, key string) any {
	found, _ := asObject(value).Get(key)
	return found
}

// getOr is value.get(key, fallback).
func getOr(value any, key string, fallback any) any {
	found, ok := asObject(value).Get(key)
	if !ok {
		return fallback
	}
	return found
}

// has is `key in value` for a dict.
func has(value any, key string) bool {
	o, ok := value.(object)
	return ok && o.Has(key)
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

// items is value[k1][k2]...
func items(value any, keys ...string) any {
	for _, key := range keys {
		value = item(value, key)
	}
	return value
}

// str is Python's str() of a value; repr its repr().
func str(value any) string {
	switch v := value.(type) {
	case int64:
		return strconv.FormatInt(v, 10)
	case int:
		return strconv.Itoa(v)
	}
	return jsonvalue.Str(value)
}

func repr(value any) string {
	switch v := value.(type) {
	case int64:
		return strconv.FormatInt(v, 10)
	case int:
		return strconv.Itoa(v)
	case []any:
		parts := make([]string, len(v))
		for index, entry := range v {
			parts[index] = repr(entry)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case object:
		parts := make([]string, 0, v.Len())
		for _, key := range v.Keys() {
			entry, _ := v.Get(key)
			parts = append(parts, jsonvalue.Repr(key)+": "+repr(entry))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	case time.Time:
		return reprTime(v)
	}
	return jsonvalue.Repr(value)
}

// tomlTimeKind is the Python type tomllib gives a TOML date-time: date, time (the local kinds BurntSushi/toml marks
// with its zone names) or datetime.
func tomlTimeKind(value time.Time) string {
	switch value.Location().String() {
	case "date-local":
		return "date"
	case "time-local":
		return "time"
	}
	return "datetime"
}

// reprTime is the repr() of tomllib's datetime.date, datetime.time or datetime.datetime (microseconds, truncated as
// tomllib truncates; an offset as a datetime.timezone, timezone.utc for zero).
func reprTime(value time.Time) string {
	kind := tomlTimeKind(value)
	var fields []string
	if kind != "time" {
		fields = append(fields, strconv.Itoa(value.Year()), strconv.Itoa(int(value.Month())), strconv.Itoa(value.Day()))
	}
	if kind != "date" {
		fields = append(fields, strconv.Itoa(value.Hour()), strconv.Itoa(value.Minute()))
		if micro := value.Nanosecond() / 1000; micro != 0 {
			fields = append(fields, strconv.Itoa(value.Second()), strconv.Itoa(micro))
		} else if value.Second() != 0 {
			fields = append(fields, strconv.Itoa(value.Second()))
		}
	}
	if kind == "datetime" && value.Location().String() != "datetime-local" {
		zone := "datetime.timezone.utc"
		if _, offset := value.Zone(); offset > 0 {
			zone = fmt.Sprintf("datetime.timezone(datetime.timedelta(seconds=%d))", offset)
		} else if offset < 0 {
			zone = fmt.Sprintf("datetime.timezone(datetime.timedelta(days=-1, seconds=%d))", 86400+offset)
		}
		fields = append(fields, "tzinfo="+zone)
	}
	return "datetime." + kind + "(" + strings.Join(fields, ", ") + ")"
}

// itemStr is value[key] as a str (a non-str is the TypeError the Python's string operation would raise).
func itemStr(value any, key string) string {
	return asStr(item(value, key))
}

// asStr is a value the Python uses as a str.
func asStr(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	raise("TypeError", "expected str, got %s", typeName(value))
	return ""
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
	case object:
		return v.Len() > 0
	}
	return true
}

// asInt is a value Python's isinstance(value, int) accepts (a bool too), as an int.
func asInt(value any) (int64, bool) {
	switch v := value.(type) {
	case bool:
		if v {
			return 1, true
		}
		return 0, true
	case int64:
		return v, true
	case int:
		return int64(v), true
	case jsonvalue.Number:
		if v.IsInt() {
			return v.Int64()
		}
	}
	return 0, false
}

// asNumber is an int or float (never a bool), as a float, for a range check.
func asNumber(value any) (float64, bool) {
	switch v := value.(type) {
	case int64:
		return float64(v), true
	case int:
		return float64(v), true
	case float64:
		return v, true
	case jsonvalue.Number:
		return v.Float64(), true
	}
	return 0, false
}

// pyEq is Python's == on JSON and TOML values (numbers by value, True == 1).
func pyEq(a, b any) bool {
	x, xNumber := numeric(a)
	y, yNumber := numeric(b)
	if xNumber || yNumber {
		return xNumber && yNumber && x == y
	}
	switch v := a.(type) {
	case nil:
		return b == nil
	case string:
		w, ok := b.(string)
		return ok && v == w
	case []any:
		w, ok := b.([]any)
		if !ok || len(v) != len(w) {
			return false
		}
		for index := range v {
			if !pyEq(v[index], w[index]) {
				return false
			}
		}
		return true
	case object:
		w, ok := b.(object)
		if !ok || v.Len() != w.Len() {
			return false
		}
		for _, key := range v.Keys() {
			left, _ := v.Get(key)
			right, found := w.Get(key)
			if !found || !pyEq(left, right) {
				return false
			}
		}
		return true
	}
	return fmt.Sprint(a) == fmt.Sprint(b)
}

func numeric(value any) (float64, bool) {
	if b, ok := value.(bool); ok {
		if b {
			return 1, true
		}
		return 0, true
	}
	return asNumber(value)
}

// list is value as a list (a non-list raises what iterating it would).
func list(value any) []any {
	switch v := value.(type) {
	case []any:
		return v
	case object:
		out := make([]any, 0, v.Len())
		for _, key := range v.Keys() {
			out = append(out, key)
		}
		return out
	}
	raise("TypeError", "'%s' object is not iterable", typeName(value))
	return nil
}

// casefold is str.casefold() for the letters a Status name holds (the pilot's simple folding).
func casefold(text string) string {
	var out strings.Builder
	for _, r := range text {
		switch r {
		case 'ß', 'ẞ':
			out.WriteString("ss")
		case 'ﬁ':
			out.WriteString("fi")
		case 'ﬂ':
			out.WriteString("fl")
		case 'İ':
			out.WriteString("i̇")
		default:
			out.WriteRune(unicode.ToLower(unicode.ToUpper(r)))
		}
	}
	return out.String()
}

// isPySpace is str.isspace() of one character.
func isPySpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}

// pyStrip is str.strip().
func pyStrip(text string) string { return strings.TrimFunc(text, isPySpace) }

// pyRStrip is str.rstrip().
func pyRStrip(text string) string { return strings.TrimRightFunc(text, isPySpace) }

// pyFields is str.split() (on whitespace runs).
func pyFields(text string) []string { return strings.FieldsFunc(text, isPySpace) }

// isLineBreak is a character str.splitlines() splits on.
func isLineBreak(r rune) bool {
	switch r {
	case '\n', '\r', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x85, 0x2028, 0x2029:
		return true
	}
	return false
}

// splitKeepEnds is str.splitlines(keepends=True).
func splitKeepEnds(text string) []string {
	var lines []string
	start := 0
	for index := 0; index < len(text); {
		r, size := utf8.DecodeRuneInString(text[index:])
		if !isLineBreak(r) {
			index += size
			continue
		}
		end := index + size
		if r == '\r' && end < len(text) && text[end] == '\n' {
			end++
		}
		lines = append(lines, text[start:end])
		start, index = end, end
	}
	if start < len(text) {
		lines = append(lines, text[start:])
	}
	return lines
}

// pySplitLines is str.splitlines().
func pySplitLines(text string) []string {
	lines := splitKeepEnds(text)
	for index, line := range lines {
		if strings.HasSuffix(line, "\r\n") {
			lines[index] = line[:len(line)-2]
		} else if r, size := utf8.DecodeLastRuneInString(line); isLineBreak(r) {
			lines[index] = line[:len(line)-size]
		}
	}
	return lines
}

// cut is text[:n] (characters).
func cut(text string, n int) string {
	count := 0
	for index := range text {
		if count == n {
			return text[:index]
		}
		count++
	}
	return text
}

// cutLast is text[-n:] (characters).
func cutLast(text string, n int) string {
	runes := []rune(text)
	if len(runes) <= n {
		return text
	}
	return string(runes[len(runes)-n:])
}

// squash is " ".join(text.split()).
func squash(text string) string { return strings.Join(pyFields(text), " ") }

// fmtG is a float as Python's format(value, "g").
func fmtG(value float64) string {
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

var shellUnsafe = regexp.MustCompile(`[^\w@%+=:,./-]`)

// shellQuote is shlex.quote.
func shellQuote(text string) string {
	if text == "" {
		return "''"
	}
	if !shellUnsafe.MatchString(text) {
		return text
	}
	return "'" + strings.ReplaceAll(text, "'", `'"'"'`) + "'"
}

// shellJoin is shlex.join.
func shellJoin(words []string) string {
	quoted := make([]string, len(words))
	for index, word := range words {
		quoted[index] = shellQuote(word)
	}
	return strings.Join(quoted, " ")
}

// pathStr is str(Path(text)): repeated slashes and "." parts dropped, no trailing slash ("." for an empty path).
func pathStr(text string) string {
	if text == "" {
		return "."
	}
	prefix := ""
	switch {
	case strings.HasPrefix(text, "//") && !strings.HasPrefix(text, "///"):
		prefix = "//"
	case strings.HasPrefix(text, "/"):
		prefix = "/"
	}
	var parts []string
	for _, part := range strings.Split(text, "/") {
		if part != "" && part != "." {
			parts = append(parts, part)
		}
	}
	joined := prefix + strings.Join(parts, "/")
	if joined == "" {
		return "."
	}
	return joined
}
