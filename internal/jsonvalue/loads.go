package jsonvalue

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf16"
)

// DecodeError is json.JSONDecodeError: its Error() is the message Python prints (str(error)), the position in
// characters as Python counts them.
type DecodeError struct {
	Msg    string
	Pos    int
	Line   int
	Column int
}

func (e *DecodeError) Error() string {
	return fmt.Sprintf("%s: line %d column %d (char %d)", e.Msg, e.Line, e.Column, e.Pos)
}

// Loads reads one JSON document as json.loads does (Python 3.14): the same values as Decode, NaN, Infinity and
// -Infinity accepted (as float Numbers), the last of a repeated key winning, and json.JSONDecodeError's messages and
// positions for a malformed document. A lone surrogate escape (which a Go string cannot hold) becomes U+FFFD.
func Loads(text string) (any, error) {
	s := &scanner{text: []rune(text)}
	if len(s.text) > 0 && s.text[0] == '\ufeff' {
		return nil, s.fail("Unexpected UTF-8 BOM (decode using utf-8-sig)", 0)
	}
	index := s.skip(0)
	value, end, err := s.value(index)
	if err != nil {
		return nil, err
	}
	end = s.skip(end)
	if end != len(s.text) {
		return nil, s.fail("Extra data", end)
	}
	return value, nil
}

type scanner struct{ text []rune }

func (s *scanner) fail(msg string, pos int) error {
	line := 1
	last := -1
	for index := 0; index < pos && index < len(s.text); index++ {
		if s.text[index] == '\n' {
			line++
			last = index
		}
	}
	return &DecodeError{Msg: msg, Pos: pos, Line: line, Column: pos - last}
}

func (s *scanner) skip(index int) int {
	for index < len(s.text) {
		switch s.text[index] {
		case ' ', '\t', '\n', '\r':
			index++
			continue
		}
		break
	}
	return index
}

func (s *scanner) has(index int, word string) bool {
	runes := []rune(word)
	if index+len(runes) > len(s.text) {
		return false
	}
	for offset, r := range runes {
		if s.text[index+offset] != r {
			return false
		}
	}
	return true
}

func (s *scanner) value(index int) (any, int, error) {
	if index >= len(s.text) {
		return nil, index, s.fail("Expecting value", index)
	}
	switch r := s.text[index]; {
	case r == '"':
		return s.str(index + 1)
	case r == '{':
		return s.object(index + 1)
	case r == '[':
		return s.array(index + 1)
	case r == 'n' && s.has(index, "null"):
		return nil, index + 4, nil
	case r == 't' && s.has(index, "true"):
		return true, index + 4, nil
	case r == 'f' && s.has(index, "false"):
		return false, index + 5, nil
	case r == 'N' && s.has(index, "NaN"):
		return Number("NaN"), index + 3, nil
	case r == 'I' && s.has(index, "Infinity"):
		return Number("Infinity"), index + 8, nil
	case r == '-' && s.has(index, "-Infinity"):
		return Number("-Infinity"), index + 9, nil
	case r == '-' || (r >= '0' && r <= '9'):
		if end, ok := s.number(index); ok {
			return Number(string(s.text[index:end])), end, nil
		}
	}
	return nil, index, s.fail("Expecting value", index)
}

// number matches json's NUMBER_RE (-?(?:0|[1-9][0-9]*))(\.[0-9]+)?([eE][-+]?[0-9]+)? at index.
func (s *scanner) number(index int) (int, bool) {
	digit := func(at int) bool { return at < len(s.text) && s.text[at] >= '0' && s.text[at] <= '9' }
	end := index
	if s.text[end] == '-' {
		end++
	}
	if !digit(end) {
		return 0, false
	}
	if s.text[end] == '0' {
		end++
	} else {
		for digit(end) {
			end++
		}
	}
	if end < len(s.text) && s.text[end] == '.' && digit(end+1) {
		end += 2
		for digit(end) {
			end++
		}
	}
	if end < len(s.text) && (s.text[end] == 'e' || s.text[end] == 'E') {
		at := end + 1
		if at < len(s.text) && (s.text[at] == '+' || s.text[at] == '-') {
			at++
		}
		if digit(at) {
			for digit(at) {
				at++
			}
			end = at
		}
	}
	return end, true
}

func (s *scanner) str(index int) (any, int, error) {
	begin := index - 1
	var out strings.Builder
	for {
		if index >= len(s.text) {
			return nil, index, s.fail("Unterminated string starting at", begin)
		}
		r := s.text[index]
		switch {
		case r == '"':
			return out.String(), index + 1, nil
		case r == '\\':
			if index+1 >= len(s.text) {
				return nil, index, s.fail("Unterminated string starting at", begin)
			}
			escape := s.text[index+1]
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
				code, ok := s.hex4(index + 2)
				if !ok {
					return nil, index, s.fail("Invalid \\uXXXX escape", index+1)
				}
				index += 6
				if utf16.IsSurrogate(rune(code)) && code < 0xdc00 && s.has(index, "\\u") {
					if low, ok := s.hex4(index + 2); ok && low >= 0xdc00 && low <= 0xdfff {
						out.WriteRune(utf16.DecodeRune(rune(code), rune(low)))
						index += 6
						continue
					}
				}
				if utf16.IsSurrogate(rune(code)) {
					out.WriteRune('\ufffd')
				} else {
					out.WriteRune(rune(code))
				}
				continue
			default:
				return nil, index, s.fail("Invalid \\escape", index)
			}
			index += 2
		case r < 0x20:
			return nil, index, s.fail("Invalid control character at", index)
		default:
			out.WriteRune(r)
			index++
		}
	}
}

func (s *scanner) hex4(index int) (int, bool) {
	if index+4 > len(s.text) {
		return 0, false
	}
	value, err := strconv.ParseUint(string(s.text[index:index+4]), 16, 32)
	if err != nil || strings.ContainsAny(string(s.text[index:index+4]), "+-xX_") {
		return 0, false
	}
	return int(value), true
}

func (s *scanner) object(index int) (any, int, error) {
	object := NewObject()
	index = s.skip(index)
	if index < len(s.text) && s.text[index] == '}' {
		return object, index + 1, nil
	}
	for {
		if index >= len(s.text) || s.text[index] != '"' {
			return nil, index, s.fail("Expecting property name enclosed in double quotes", index)
		}
		key, end, err := s.str(index + 1)
		if err != nil {
			return nil, end, err
		}
		index = s.skip(end)
		if index >= len(s.text) || s.text[index] != ':' {
			return nil, index, s.fail("Expecting ':' delimiter", index)
		}
		index = s.skip(index + 1)
		value, end, err := s.value(index)
		if err != nil {
			return nil, end, err
		}
		object.Set(key.(string), value)
		index = s.skip(end)
		if index < len(s.text) && s.text[index] == '}' {
			return object, index + 1, nil
		}
		if index >= len(s.text) || s.text[index] != ',' {
			return nil, index, s.fail("Expecting ',' delimiter", index)
		}
		comma := index
		index = s.skip(index + 1)
		if index < len(s.text) && s.text[index] == '}' {
			return nil, comma, s.fail("Illegal trailing comma before end of object", comma)
		}
	}
}

func (s *scanner) array(index int) (any, int, error) {
	list := []any{}
	index = s.skip(index)
	if index < len(s.text) && s.text[index] == ']' {
		return list, index + 1, nil
	}
	for {
		value, end, err := s.value(index)
		if err != nil {
			return nil, end, err
		}
		list = append(list, value)
		index = s.skip(end)
		if index < len(s.text) && s.text[index] == ']' {
			return list, index + 1, nil
		}
		if index >= len(s.text) || s.text[index] != ',' {
			return nil, index, s.fail("Expecting ',' delimiter", index)
		}
		comma := index
		index = s.skip(index + 1)
		if index < len(s.text) && s.text[index] == ']' {
			return nil, comma, s.fail("Illegal trailing comma before end of array", comma)
		}
	}
}
