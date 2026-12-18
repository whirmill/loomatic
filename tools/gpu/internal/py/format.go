package py

import (
	"math"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/whirmill/loomatic/internal/jsonout"
)

// Format is format(value, spec), Python's format-spec mini-language for str, int, float, bool and None:
// [[fill]align][sign][0][width][,][.precision][type] with the types s, d, f, F, e, E, g, G and %.
func Format(value any, spec string) string {
	if spec == "" {
		return Str(value) // format(x, "") is str(x) for every type
	}
	s := parseSpec(spec)
	switch v := value.(type) {
	case nil:
		if spec != "" {
			Raise("TypeError", "unsupported format string passed to NoneType.__format__")
		}
		return "None"
	case bool:
		if spec == "" {
			return Str(v)
		}
		if v {
			return formatInt(1, s)
		}
		return formatInt(0, s)
	case string:
		if s.kind != 0 && s.kind != 's' {
			Raise("ValueError", "Unknown format code '%c' for object of type 'str'", s.kind)
		}
		text := v
		if s.precision >= 0 {
			text = Slice(text, 0, s.precision)
		}
		return s.pad(text, '<')
	case int:
		return formatNumber(int64(v), 0, true, s)
	case int64:
		return formatNumber(v, 0, true, s)
	case float64:
		return formatNumber(0, v, false, s)
	case Number:
		if v.IsInt() {
			number, ok := v.Int64()
			if !ok {
				return s.pad(string(v), '>') // a huge int keeps its digits
			}
			return formatNumber(number, 0, true, s)
		}
		return formatNumber(0, v.Float64(), false, s)
	}
	Raise("TypeError", "unsupported format string passed to %s.__format__", TypeName(value))
	return ""
}

type formatSpec struct {
	fill      rune
	align     rune
	sign      rune
	zero      bool
	width     int
	comma     bool
	precision int
	kind      rune
}

func parseSpec(spec string) formatSpec {
	s := formatSpec{fill: ' ', precision: -1}
	runes := []rune(spec)
	index := 0
	isAlign := func(r rune) bool { return r == '<' || r == '>' || r == '^' || r == '=' }
	if len(runes) >= 2 && isAlign(runes[1]) {
		s.fill, s.align, index = runes[0], runes[1], 2
	} else if len(runes) >= 1 && isAlign(runes[0]) {
		s.align, index = runes[0], 1
	}
	if index < len(runes) && (runes[index] == '+' || runes[index] == '-' || runes[index] == ' ') {
		s.sign = runes[index]
		index++
	}
	if index < len(runes) && runes[index] == '0' {
		s.zero = true
		index++
	}
	start := index
	for index < len(runes) && runes[index] >= '0' && runes[index] <= '9' {
		index++
	}
	if index > start {
		s.width, _ = strconv.Atoi(string(runes[start:index]))
	}
	if index < len(runes) && runes[index] == ',' {
		s.comma = true
		index++
	}
	if index < len(runes) && runes[index] == '.' {
		index++
		start = index
		for index < len(runes) && runes[index] >= '0' && runes[index] <= '9' {
			index++
		}
		s.precision, _ = strconv.Atoi(string(runes[start:index]))
	}
	if index < len(runes) {
		s.kind = runes[index]
		index++
	}
	if index != len(runes) {
		Raise("ValueError", "Invalid format specifier '%s'", spec)
	}
	return s
}

func (s formatSpec) pad(text string, defaultAlign rune) string {
	align := s.align
	if align == 0 {
		align = defaultAlign
	}
	missing := s.width - utf8.RuneCountInString(text)
	if missing <= 0 {
		return text
	}
	fill := strings.Repeat(string(s.fill), missing)
	switch align {
	case '<':
		return text + fill
	case '^':
		left := strings.Repeat(string(s.fill), missing/2)
		return left + text + strings.Repeat(string(s.fill), missing-missing/2)
	case '=':
		if text != "" && (text[0] == '-' || text[0] == '+' || text[0] == ' ') {
			return text[:1] + fill + text[1:]
		}
	}
	return fill + text
}

func formatInt(number int64, s formatSpec) string { return formatNumber(number, 0, true, s) }

func formatNumber(integer int64, float float64, isInt bool, s formatSpec) string {
	if isInt && (s.kind == 0 || s.kind == 'd') {
		if s.precision >= 0 {
			Raise("ValueError", "Precision not allowed in integer format specifier")
		}
		negative := integer < 0
		digits := strconv.FormatInt(integer, 10)
		if negative {
			digits = digits[1:]
		}
		return s.number(digits, negative)
	}
	if isInt {
		float = float64(integer)
	}
	if s.kind == 'd' {
		Raise("ValueError", "Unknown format code 'd' for object of type 'float'")
	}
	negative := math.Signbit(float) && !math.IsNaN(float)
	magnitude := math.Abs(float)
	var text string
	switch {
	case math.IsInf(magnitude, 1):
		text = "inf"
	case math.IsNaN(magnitude):
		text = "nan"
	default:
		precision := s.precision
		switch s.kind {
		case 'f', 'F', '%':
			if precision < 0 {
				precision = 6
			}
			if s.kind == '%' {
				magnitude *= 100
			}
			text = strconv.FormatFloat(magnitude, 'f', precision, 64)
		case 'e', 'E':
			if precision < 0 {
				precision = 6
			}
			text = strconv.FormatFloat(magnitude, 'e', precision, 64)
		case 'g', 'G':
			if precision < 0 {
				precision = 6
			}
			if precision == 0 {
				precision = 1
			}
			text = strconv.FormatFloat(magnitude, 'g', precision, 64)
		case 0:
			if precision >= 0 {
				// Python's '' type with a precision: 'g' whose fixed notation keeps a digit after the point and
				// switches to the exponent one digit sooner (Py_DTSF_ADD_DOT_0).
				precision = max(precision, 1)
				scientific := strconv.FormatFloat(magnitude, 'e', precision-1, 64)
				mantissa, exponentText, _ := strings.Cut(scientific, "e")
				exponent, _ := strconv.Atoi(exponentText)
				if exponent < -4 || exponent >= precision-1 {
					if strings.Contains(mantissa, ".") {
						mantissa = strings.TrimRight(strings.TrimRight(mantissa, "0"), ".")
					}
					text = mantissa + "e" + exponentText
				} else {
					text = strconv.FormatFloat(magnitude, 'f', precision-1-exponent, 64)
					if strings.Contains(text, ".") {
						text = strings.TrimRight(text, "0")
					}
					if strings.HasSuffix(text, ".") || !strings.Contains(text, ".") {
						text = strings.TrimSuffix(text, ".") + ".0"
					}
				}
			} else {
				text = jsonout.PythonFloat(magnitude)
			}
		default:
			Raise("ValueError", "Unknown format code '%c' for object of type 'float'", s.kind)
		}
		if s.kind == 'E' || s.kind == 'G' || s.kind == 'F' {
			text = strings.ToUpper(text)
		}
	}
	if s.kind == '%' {
		text += "%"
	}
	return s.number(text, negative)
}

// number lays out the digits of a number: grouping, sign, zero padding or alignment (right by default).
func (s formatSpec) number(text string, negative bool) string {
	if s.comma {
		integer, rest := text, ""
		if cut := strings.IndexAny(text, ".e%"); cut >= 0 {
			integer, rest = text[:cut], text[cut:]
		}
		var grouped strings.Builder
		for index, r := range integer {
			if index > 0 && (len(integer)-index)%3 == 0 {
				grouped.WriteByte(',')
			}
			grouped.WriteRune(r)
		}
		text = grouped.String() + rest
	}
	sign := ""
	switch {
	case negative:
		sign = "-"
	case s.sign == '+':
		sign = "+"
	case s.sign == ' ':
		sign = " "
	}
	if s.zero && s.align == 0 {
		if missing := s.width - len(sign) - utf8.RuneCountInString(text); missing > 0 {
			text = strings.Repeat("0", missing) + text
		}
		return sign + text
	}
	return s.pad(sign+text, '>')
}

// Round is round(value, digits) for a float: the correctly rounded decimal (half to even on the exact binary value).
func Round(value float64, digits int) float64 {
	if math.IsInf(value, 0) || math.IsNaN(value) {
		return value
	}
	rounded, _ := strconv.ParseFloat(strconv.FormatFloat(value, 'f', digits, 64), 64)
	return rounded
}

// RoundInt is round(value) for a float: the nearest int, ties to even.
func RoundInt(value float64) int64 { return int64(math.RoundToEven(value)) }

// FloatStr is str(float) (repr).
func FloatStr(value float64) string {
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

// G is f"{value:g}".
func G(value float64) string { return Format(value, "g") }

// ParseFloat is float(text) for a str: spaces around, a sign, digits with single underscores, inf, nan, infinity
// (any case); anything else raises ValueError as Python does.
func ParseFloat(text string) float64 {
	trimmed := asciiDigits(Strip(text))
	lower := strings.ToLower(trimmed)
	body := strings.TrimLeft(lower, "+-")
	switch body {
	case "inf", "infinity", "nan":
		value, _ := strconv.ParseFloat(strings.Replace(lower, "infinity", "inf", 1), 64)
		return value
	}
	valid := trimmed != "" && !strings.HasPrefix(body, "0x") && !strings.Contains(trimmed, "__") &&
		!strings.HasPrefix(body, "_") && !strings.HasSuffix(trimmed, "_")
	if valid {
		for _, r := range trimmed {
			if !(r >= '0' && r <= '9' || r == '.' || r == 'e' || r == 'E' || r == '+' || r == '-' || r == '_') {
				valid = false
				break
			}
		}
	}
	if valid {
		cleaned := strings.ReplaceAll(trimmed, "_", "")
		if value, err := strconv.ParseFloat(cleaned, 64); err == nil || isRangeError(err) {
			return value
		}
	}
	Raise("ValueError", "could not convert string to float: %s", Repr(text))
	return 0
}

func isRangeError(err error) bool {
	numError, ok := err.(*strconv.NumError)
	return ok && numError.Err == strconv.ErrRange
}

// asciiDigits maps every Unicode decimal digit to its ASCII one (float() and int() read any of them).
func asciiDigits(text string) string {
	return strings.Map(func(r rune) rune {
		if r > 0x7f && unicode.IsDigit(r) {
			return rune('0' + digitValue(r))
		}
		return r
	}, text)
}
