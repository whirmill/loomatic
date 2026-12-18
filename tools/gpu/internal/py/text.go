package py

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// IsSpace is Python's str.isspace() for one character (Unicode whitespace plus the \x1c-\x1f separators).
func IsSpace(r rune) bool {
	switch {
	case r >= 0x1c && r <= 0x1f:
		return true
	case r == '​':
		return false
	}
	return unicode.IsSpace(r)
}

// Strip is str.strip() (Unicode whitespace); StripChars is str.strip(chars).
func Strip(text string) string { return strings.TrimFunc(text, IsSpace) }

// StripChars is str.strip(chars).
func StripChars(text, chars string) string { return strings.Trim(text, chars) }

// Split is str.split() without arguments: runs of Unicode whitespace separate, none at the ends.
func Split(text string) []string { return strings.FieldsFunc(text, IsSpace) }

// SplitLines is str.splitlines(): \n, \r\n, \r and Python's other line boundaries end a line; no final empty line.
func SplitLines(text string) []string {
	var lines []string
	start := 0
	runes := []rune(text)
	for index := 0; index < len(runes); index++ {
		switch runes[index] {
		case '\n', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x85, 0x2028, 0x2029:
			lines = append(lines, string(runes[start:index]))
			start = index + 1
		case '\r':
			lines = append(lines, string(runes[start:index]))
			if index+1 < len(runes) && runes[index+1] == '\n' {
				index++
			}
			start = index + 1
		}
	}
	if start < len(runes) {
		lines = append(lines, string(runes[start:]))
	}
	return lines
}

// Slice is text[start:end] in characters (Python's indexes: negative from the end, clamped); end < 0 and
// end == len are the same, use NoEnd for "to the end".
func Slice(text string, start, end int) string {
	runes := []rune(text)
	n := len(runes)
	clamp := func(index int) int {
		if index < 0 {
			index += n
			if index < 0 {
				index = 0
			}
		}
		if index > n {
			index = n
		}
		return index
	}
	from := clamp(start)
	to := n
	if end != NoEnd {
		to = clamp(end)
	}
	if from >= to {
		return ""
	}
	return string(runes[from:to])
}

// NoEnd is Slice's end for text[start:].
const NoEnd = int(^uint(0) >> 1)

// RuneLen is len(text) in characters.
func RuneLen(text string) int { return utf8.RuneCountInString(text) }

var unsafeShell = regexp.MustCompile(`[^\w@%+=:,./-]`)

// Quote is shlex.quote: '' for an empty string, the text itself when it is safe (ASCII letters, digits and
// @%+=:,./-_), else single-quoted with ' as '"'"'.
func Quote(text string) string {
	if text == "" {
		return "''"
	}
	if !unsafeShell.MatchString(text) {
		return text
	}
	return "'" + strings.ReplaceAll(text, "'", `'"'"'`) + "'"
}

// FNMatch is fnmatch.fnmatch on POSIX (case-sensitive): * any characters, ? one, [seq] and [!seq] a set.
func FNMatch(name, pattern string) bool {
	return fnmatchRunes([]rune(name), []rune(pattern))
}

func fnmatchRunes(name, pattern []rune) bool {
	for len(pattern) > 0 {
		switch pattern[0] {
		case '*':
			for len(pattern) > 0 && pattern[0] == '*' {
				pattern = pattern[1:]
			}
			if len(pattern) == 0 {
				return true
			}
			for index := 0; index <= len(name); index++ {
				if fnmatchRunes(name[index:], pattern) {
					return true
				}
			}
			return false
		case '?':
			if len(name) == 0 {
				return false
			}
			name, pattern = name[1:], pattern[1:]
		case '[':
			end, matched, ok := fnmatchSet(pattern, name)
			if !ok { // no closing ]: a literal [
				if len(name) == 0 || name[0] != '[' {
					return false
				}
				name, pattern = name[1:], pattern[1:]
				continue
			}
			if !matched {
				return false
			}
			name, pattern = name[1:], pattern[end:]
		default:
			if len(name) == 0 || name[0] != pattern[0] {
				return false
			}
			name, pattern = name[1:], pattern[1:]
		}
	}
	return len(name) == 0
}

// fnmatchSet reads the set at pattern[0] == '[' (fnmatch.translate's rules: ! negates, a ] first is literal, a-b
// ranges) and returns the index after it and whether name's first character is in it.
func fnmatchSet(pattern, name []rune) (int, bool, bool) {
	index := 1
	if index < len(pattern) && pattern[index] == '!' {
		index++
	}
	if index < len(pattern) && pattern[index] == ']' {
		index++
	}
	for index < len(pattern) && pattern[index] != ']' {
		index++
	}
	if index >= len(pattern) {
		return 0, false, false
	}
	set := pattern[1:index]
	end := index + 1
	if len(name) == 0 {
		return end, false, true
	}
	negate := false
	if len(set) > 0 && set[0] == '!' {
		negate, set = true, set[1:]
	}
	r := name[0]
	found := false
	for position := 0; position < len(set); position++ {
		if position+2 < len(set) && set[position+1] == '-' {
			if set[position] <= r && r <= set[position+2] {
				found = true
			}
			position += 2
			continue
		}
		if set[position] == r {
			found = true
		}
	}
	return end, found != negate, true
}

// Capitalize is str.capitalize(): the first character title-cased, the rest lower-cased.
func Capitalize(text string) string {
	if text == "" {
		return ""
	}
	first, size := utf8.DecodeRuneInString(text)
	return string(unicode.ToTitle(first)) + strings.ToLower(text[size:])
}

// Pattern classes for translating a Python str pattern to Go's RE2: Python's \s, \d and \w are Unicode.
const (
	SpaceClass = `\t\n\v\f\r\x1c-\x1f \x{85}\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}`
	DigitClass = `\p{Nd}`
	WordClass  = `\p{L}\p{N}_`
)

// Pattern compiles a Python regular expression written with \s, \d and \w (outside or inside sets) as Go's regexp
// with Python's Unicode classes. \b stays RE2's ASCII word boundary (a deliberate approximation).
func Pattern(expr string) *regexp.Regexp {
	var out strings.Builder
	inSet := false
	for index := 0; index < len(expr); index++ {
		c := expr[index]
		if c == '\\' && index+1 < len(expr) {
			next := expr[index+1]
			class := ""
			switch next {
			case 's':
				class = SpaceClass
			case 'd':
				class = DigitClass
			case 'w':
				class = WordClass
			}
			if class != "" {
				if inSet {
					out.WriteString(class)
				} else {
					out.WriteString("[" + class + "]")
				}
				index++
				continue
			}
			out.WriteByte(c)
			out.WriteByte(next)
			index++
			continue
		}
		switch c {
		case '[':
			if !inSet {
				inSet = true
				out.WriteByte(c)
				// A ] right after [ or [^ is literal in both dialects.
				if index+1 < len(expr) && expr[index+1] == '^' {
					out.WriteByte('^')
					index++
				}
				if index+1 < len(expr) && expr[index+1] == ']' {
					out.WriteString(`\]`)
					index++
				}
				continue
			}
		case ']':
			inSet = false
		}
		out.WriteByte(c)
	}
	return regexp.MustCompile(out.String())
}
