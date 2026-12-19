package shared

import (
	"errors"
	"regexp"
	"strings"
)

var unsafeShell = regexp.MustCompile(`[^A-Za-z0-9_@%+=:,./-]`)

// Quote is Python's shlex.quote: the word as one shell word.
func Quote(word string) string {
	if word == "" {
		return "''"
	}
	if !unsafeShell.MatchString(word) {
		return word
	}
	return "'" + strings.ReplaceAll(word, "'", `'"'"'`) + "'"
}

// Join is Python's shlex.join.
func Join(words []string) string {
	quoted := make([]string, len(words))
	for index, word := range words {
		quoted[index] = Quote(word)
	}
	return strings.Join(quoted, " ")
}

// ErrNoClosingQuotation and ErrNoEscapedCharacter are shlex.split's ValueErrors.
var (
	ErrNoClosingQuotation = errors.New("No closing quotation")
	ErrNoEscapedCharacter = errors.New("No escaped character")
)

// Split is Python's shlex.split(text, comments=comments) in POSIX mode: words split on whitespace, single quotes
// literal, double quotes with \" and \\ escaped, a backslash escaping any character outside quotes, and (comments) a
// `#` starting a word starting a comment to the end of the line.
func Split(text string, comments bool) ([]string, error) {
	var words []string
	var word strings.Builder
	inWord := false
	runes := []rune(text)
	for index := 0; index < len(runes); index++ {
		r := runes[index]
		switch {
		case r == ' ' || r == '\t' || r == '\n' || r == '\r':
			if inWord {
				words = append(words, word.String())
				word.Reset()
				inWord = false
			}
		case r == '#' && comments && !inWord:
			for index < len(runes) && runes[index] != '\n' {
				index++
			}
		case r == '\\':
			index++
			if index >= len(runes) {
				return nil, ErrNoEscapedCharacter
			}
			if runes[index] != '\n' {
				word.WriteRune(runes[index])
			}
			inWord = true
		case r == '\'':
			inWord = true
			closed := false
			for index++; index < len(runes); index++ {
				if runes[index] == '\'' {
					closed = true
					break
				}
				word.WriteRune(runes[index])
			}
			if !closed {
				return nil, ErrNoClosingQuotation
			}
		case r == '"':
			inWord = true
			closed := false
			for index++; index < len(runes); index++ {
				c := runes[index]
				if c == '"' {
					closed = true
					break
				}
				if c == '\\' && index+1 < len(runes) && (runes[index+1] == '"' || runes[index+1] == '\\') {
					index++
					c = runes[index]
				} else if c == '\\' && index+1 >= len(runes) {
					return nil, ErrNoClosingQuotation
				}
				word.WriteRune(c)
			}
			if !closed {
				return nil, ErrNoClosingQuotation
			}
		default:
			word.WriteRune(r)
			inWord = true
		}
	}
	if inWord {
		words = append(words, word.String())
	}
	return words, nil
}
