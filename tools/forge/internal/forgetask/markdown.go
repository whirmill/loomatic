package forgetask

// What of a PR body's Markdown GitHub reads closing keywords in.

import (
	"regexp"
	"strings"
)

var (
	// fenceOpen is a fenced code block's first line, also inside quotes and list items: prefix, fence, info string.
	fenceOpen = regexp.MustCompile("^([ \\t]*(?:(?:>[ \\t]*)|(?:(?:[-*+]|\\d{1,9}[.)])[ \\t]+))*)(`{3,}|~{3,})(.*)$")
	// fenceClose is a line that can close one: prefix and fence, nothing after.
	fenceClose = regexp.MustCompile("^([ \\t]*(?:>[ \\t]*)*)(`{3,}|~{3,})[ \\t]*$")
	// blockStart is a line no inline code span continues into: blank, a heading, a list item or a comment.
	blockStart = regexp.MustCompile(`^[ \t]*(?:$|#{1,6}(?:[ \t]|$)|[-*+][ \t]|\d{1,9}[.)][ \t]|<!--)`)
)

// removedMark stands for a removed span, so the text around it never joins into a keyword and its number.
const removedMark = "\x00"

// renderedText is the body without its fenced code blocks, inline code spans and HTML comments, where GitHub reads no
// closing keyword.
func renderedText(body string) string {
	text := strings.ReplaceAll(body, "\r\n", "\n")
	var out strings.Builder
	for index := 0; index < len(text); {
		if index == 0 || text[index-1] == '\n' {
			if end, ok := fencedBlock(text, index); ok {
				out.WriteString(removedMark + "\n")
				index = end
				continue
			}
		}
		rest := text[index:]
		switch {
		case len(rest) > 1 && rest[0] == '\\' && strings.IndexByte("\\`<", rest[1]) >= 0:
			out.WriteString(rest[:2])
			index += 2
		case strings.HasPrefix(rest, "<!--"):
			if end := strings.Index(rest[2:], "-->"); end >= 0 {
				out.WriteString(removedMark)
				index += 2 + end + len("-->")
				continue
			}
			// Never closed: opening its line it hides the rest, inside one it is literal text.
			if pyStrip(text[strings.LastIndexByte(text[:index], '\n')+1:index]) == "" {
				return out.String()
			}
			out.WriteString("<!--")
			index += len("<!--")
		case rest[0] == '`':
			run := len(rest) - len(strings.TrimLeft(rest, "`"))
			if end, ok := codeSpanEnd(text, index+run, run); ok {
				out.WriteString(removedMark)
				index = end
				continue
			}
			out.WriteString(rest[:run])
			index += run
		default:
			out.WriteByte(rest[0])
			index++
		}
	}
	return out.String()
}

// lineAt is the line starting at index and where the next one starts.
func lineAt(text string, index int) (string, int) {
	if end := strings.IndexByte(text[index:], '\n'); end >= 0 {
		return text[index : index+end], index + end + 1
	}
	return text[index:], len(text)
}

// opensFence is the prefix and fence of a line that opens a fenced code block.
func opensFence(line string) (string, string, bool) {
	match := fenceOpen.FindStringSubmatch(line)
	// A backtick in a backtick fence's info string makes the line inline code.
	if match == nil || match[2][0] == '`' && strings.Contains(match[3], "`") {
		return "", "", false
	}
	return match[1], match[2], true
}

// fencedBlock is where the fenced code block starting at index ends: after its closing fence, with the quote that holds
// it, else with the body.
func fencedBlock(text string, index int) (int, bool) {
	line, next := lineAt(text, index)
	prefix, fence, ok := opensFence(line)
	if !ok {
		return 0, false
	}
	quoted := strings.Contains(prefix, ">")
	for next < len(text) {
		line, after := lineAt(text, next)
		if quoted && !strings.HasPrefix(strings.TrimLeft(line, " \t"), ">") {
			return next, true
		}
		// The same character, at least as long, and not indented into the block's content.
		if match := fenceClose.FindStringSubmatch(line); match != nil && strings.HasPrefix(match[2], fence) &&
			len(match[1]) <= len(prefix)+3 {
			return after, true
		}
		next = after
	}
	return len(text), true
}

// codeSpanEnd is where the inline code span opened by run backticks ends, searching from index to the end of its
// paragraph.
func codeSpanEnd(text string, index, run int) (int, bool) {
	for index < len(text) {
		switch text[index] {
		case '`':
			length := len(text[index:]) - len(strings.TrimLeft(text[index:], "`"))
			index += length
			if length == run {
				return index, true
			}
		case '\n':
			line, _ := lineAt(text, index+1)
			if _, _, fence := opensFence(line); fence || blockStart.MatchString(line) {
				return 0, false
			}
			index++
		default:
			index++
		}
	}
	return 0, false
}
