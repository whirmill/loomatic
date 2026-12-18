// Package scripts holds the Go tests of the unit's shell commands (tools/helpers/bin: safe-run,
// agent-aware-ssh-sign and the rex CLI shim), which stay shell scripts; it has no code of its own beyond what those
// tests share.
package scripts

// ShlexSplit is Python's shlex.split(text) (POSIX mode): words split on whitespace, single quotes literal, a backslash
// escaping the next character outside quotes and only " \ inside double quotes.
func ShlexSplit(text string) []string {
	var words []string
	var word []rune
	inWord := false
	state := ' ' // ' ' between or in a plain word, '\'' or '"' inside quotes
	runes := []rune(text)
	for index := 0; index < len(runes); index++ {
		r := runes[index]
		switch state {
		case '\'':
			if r == '\'' {
				state = ' '
			} else {
				word = append(word, r)
			}
		case '"':
			switch {
			case r == '"':
				state = ' '
			case r == '\\' && index+1 < len(runes) && (runes[index+1] == '"' || runes[index+1] == '\\'):
				index++
				word = append(word, runes[index])
			default:
				word = append(word, r)
			}
		default:
			switch {
			case r == ' ' || r == '\t' || r == '\n' || r == '\r':
				if inWord {
					words = append(words, string(word))
					word, inWord = nil, false
				}
			case r == '\'' || r == '"':
				state, inWord = r, true
			case r == '\\':
				inWord = true
				if index+1 < len(runes) {
					index++
					word = append(word, runes[index])
				}
			default:
				word, inWord = append(word, r), true
			}
		}
	}
	if inWord {
		words = append(words, string(word))
	}
	return words
}

// ShlexJoin is Python's shlex.join(words): each word quoted where it needs it.
func ShlexJoin(words []string) string {
	quoted := make([]string, len(words))
	for index, word := range words {
		quoted[index] = shlexQuote(word)
	}
	return joinSpace(quoted)
}

func shlexQuote(word string) string {
	if word == "" {
		return "''"
	}
	safe := true
	for _, r := range word {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '@' || r == '%' || r == '+' ||
			r == '=' || r == ':' || r == ',' || r == '.' || r == '/' || r == '-' || r == '_') {
			safe = false
			break
		}
	}
	if safe {
		return word
	}
	out := "'"
	for _, r := range word {
		if r == '\'' {
			out += `'"'"'`
		} else {
			out += string(r)
		}
	}
	return out + "'"
}

func joinSpace(words []string) string {
	out := ""
	for index, word := range words {
		if index > 0 {
			out += " "
		}
		out += word
	}
	return out
}
