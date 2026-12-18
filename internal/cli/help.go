package cli

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/term"
)

// longBreak is argparse's HelpFormatter _long_break_matcher.
var longBreak = regexp.MustCompile(`\n\n\n+`)

// maxHelpPosition is argparse's HelpFormatter max_help_position.
const maxHelpPosition = 24

// Columns is the terminal width argparse lays the help out for: COLUMNS when it is a positive number, else the width
// of the terminal on stdout, else 80 (shutil.get_terminal_size).
func Columns() int {
	if columns, err := strconv.Atoi(os.Getenv("COLUMNS")); err == nil && columns > 0 {
		return columns
	}
	if fd := int(os.Stdout.Fd()); term.IsTerminal(fd) {
		if columns, _, err := term.GetSize(fd); err == nil && columns > 0 {
			return columns
		}
	}
	return 80
}

func (o *Option) takesValue() bool {
	return o.kind != flagKind && o.kind != booleanOptionalKind && o.kind != versionKind
}

func (o *Option) valueName() string {
	if o.metavar != "" {
		return o.metavar
	}
	if len(o.choices) > 0 {
		return "{" + strings.Join(o.choices, ",") + "}"
	}
	dest := o.names[0]
	for _, name := range o.names {
		if strings.HasPrefix(name, "--") {
			dest = name
			break
		}
	}
	return strings.ToUpper(strings.ReplaceAll(strings.TrimLeft(dest, "-"), "-", "_"))
}

// valuePart is the option's value in the usage and help: its name, or "NAME [NAME ...]" for an Extend option.
func (o *Option) valuePart() string {
	if o.kind == extendKind {
		return o.valueName() + " [" + o.valueName() + " ...]"
	}
	return o.valueName()
}

// errorName is the positional in an error message (argparse's _get_action_name): its metavar, else its dest, never
// the {choices} its help shows.
func (a *Positional) errorName() string {
	if a.metavar != "" {
		return a.metavar
	}
	return a.name
}

func (a *Positional) valueName() string {
	if a.metavar != "" {
		return a.metavar
	}
	if len(a.choices) > 0 {
		return "{" + strings.Join(a.choices, ",") + "}"
	}
	return a.name
}

func (p *Parser) commandsName() string {
	if p.CommandMetavar != "" {
		return p.CommandMetavar
	}
	names := make([]string, len(p.commands))
	for index, sub := range p.commands {
		names[index] = sub.name
	}
	return "{" + strings.Join(names, ",") + "}"
}

// usagePart is an option's part of the usage, without the brackets of an optional one.
func (o *Option) usagePart() string {
	switch {
	case o.kind == booleanOptionalKind:
		return strings.Join(o.names, " | ")
	case o.takesValue():
		return o.names[0] + " " + o.valuePart()
	}
	return o.names[0]
}

func (p *Parser) group(o *Option) []*Option {
	for _, group := range p.groups {
		if slices.Contains(group, o) {
			return group
		}
	}
	return nil
}

// usageParts are argparse's (_get_actions_usage_parts): the optionals ([-h] first; a mutually exclusive group's
// visible members one part each, "[first |" ... "last]", at its first visible member's place), then the positionals
// and the subcommands.
func (p *Parser) usageParts() (optionals, positionals []string) {
	optionals = append(optionals, "[-h]")
	done := map[*Option]bool{}
	for _, action := range p.actions {
		a, ok := action.(*Option)
		if !ok || done[a] || a.hidden {
			continue
		}
		group := p.group(a)
		if len(group) < 2 {
			part := a.usagePart()
			if !a.required {
				part = "[" + part + "]"
			}
			optionals = append(optionals, part)
			continue
		}
		start := len(optionals)
		for _, member := range group {
			done[member] = true
			if !member.hidden { // a suppressed member is parsed but never shown
				optionals = append(optionals, member.usagePart())
			}
		}
		optionals[start] = "[" + optionals[start]
		for index := start; index < len(optionals)-1; index++ {
			optionals[index] += " |"
		}
		optionals[len(optionals)-1] += "]"
	}
	positionals = p.positionalParts()
	if len(p.commands) > 0 {
		positionals = append(positionals, p.commandsName()+" ...")
	}
	return optionals, positionals
}

// positionalParts are the positionals' usage parts, in the order added.
func (p *Parser) positionalParts() []string {
	var parts []string
	for _, action := range p.actions {
		if a, ok := action.(*Positional); ok {
			name := a.valueName()
			switch a.nargs {
			case One:
				parts = append(parts, name)
			case Optional:
				parts = append(parts, "["+name+"]")
			case Any:
				parts = append(parts, "["+name+" ...]")
			case Some:
				parts = append(parts, name+" ["+name+" ...]")
			case Remainder:
				parts = append(parts, "...")
			}
		}
	}
	return parts
}

// FormatUsage is argparse's format_usage: "usage: ...\n", wrapped as argparse wraps it.
func (p *Parser) FormatUsage() string {
	const prefix = "usage: "
	if p.Usage != "" {
		return prefix + p.Usage + "\n"
	}
	textWidth := Columns() - 2
	optionals, positionals := p.usageParts()
	usage := strings.Join(append(append([]string{p.Prog}, optionals...), positionals...), " ")
	if len(prefix)+len(usage) <= textWidth {
		return prefix + usage + "\n"
	}
	lines := func(parts []string, indent string, first bool) []string {
		var out, line []string
		length := len(indent) - 1
		if first {
			length = len(prefix) - 1
		}
		for _, part := range parts {
			if length+1+len(part) > textWidth && len(line) > 0 {
				out = append(out, indent+strings.Join(line, " "))
				line, length = nil, len(indent)-1
			}
			line = append(line, part)
			length += len(part) + 1
		}
		if len(line) > 0 {
			out = append(out, indent+strings.Join(line, " "))
		}
		if first && len(out) > 0 {
			out[0] = out[0][len(indent):]
		}
		return out
	}
	var wrapped []string
	if float64(len(prefix)+len(p.Prog)) <= 0.75*float64(textWidth) {
		indent := strings.Repeat(" ", len(prefix)+len(p.Prog)+1)
		if len(optionals) > 0 {
			wrapped = lines(append([]string{p.Prog}, optionals...), indent, true)
			wrapped = append(wrapped, lines(positionals, indent, false)...)
		} else {
			wrapped = lines(append([]string{p.Prog}, positionals...), indent, true)
		}
	} else {
		indent := strings.Repeat(" ", len(prefix))
		parts := lines(append(append([]string{}, optionals...), positionals...), indent, false)
		if len(parts) > 1 {
			parts = append(lines(optionals, indent, false), lines(positionals, indent, false)...)
		}
		wrapped = append([]string{p.Prog}, parts...)
	}
	return prefix + strings.Join(wrapped, "\n") + "\n"
}

type helpItem struct {
	header string
	help   string
	indent int
}

// FormatHelp is argparse's format_help.
func (p *Parser) FormatHelp() string {
	width := Columns() - 2
	var positionals, optionals []helpItem
	optionals = append(optionals, helpItem{"-h, --help", "show this help message and exit", 2})
	for _, action := range p.actions {
		switch a := action.(type) {
		case *Option:
			if a.hidden {
				continue
			}
			header := strings.Join(a.names, ", ")
			if a.takesValue() && a.kind != versionKind {
				header += " " + a.valuePart()
			}
			optionals = append(optionals, helpItem{header, a.help, 2})
		case *Positional:
			positionals = append(positionals, helpItem{a.valueName(), a.help, 2})
		}
	}
	if len(p.commands) > 0 {
		positionals = append(positionals, helpItem{p.commandsName(), "", 2})
		for _, sub := range p.commands {
			if !p.unlisted[sub.name] {
				positionals = append(positionals, helpItem{sub.name, p.commandHelp[sub.name], 4})
			}
		}
	}
	longest := 0
	for _, item := range append(append([]helpItem{}, positionals...), optionals...) {
		longest = max(longest, len(item.header)+item.indent)
	}
	helpPosition := min(longest+2, min(maxHelpPosition, max(width-20, 4)))
	helpWidth := max(width-helpPosition, 11)

	var out strings.Builder
	out.WriteString(p.FormatUsage())
	text := func(text string) string {
		if p.raw() {
			return text
		}
		return strings.Join(wrap(text, width), "\n")
	}
	if p.Description != "" {
		out.WriteString("\n" + text(p.Description) + "\n")
	}
	section := func(title string, items []helpItem) {
		if len(items) == 0 {
			return
		}
		out.WriteString("\n" + title + ":\n")
		for _, item := range items {
			pad := strings.Repeat(" ", item.indent)
			lines := wrap(item.help, helpWidth)
			actionWidth := helpPosition - item.indent - 2
			switch {
			case len(lines) == 0:
				out.WriteString(pad + item.header + "\n")
				continue
			case len(item.header) <= actionWidth:
				fmt.Fprintf(&out, "%s%-*s  %s\n", pad, actionWidth, item.header, lines[0])
			default:
				out.WriteString(pad + item.header + "\n")
				out.WriteString(strings.Repeat(" ", helpPosition) + lines[0] + "\n")
			}
			for _, line := range lines[1:] {
				out.WriteString(strings.Repeat(" ", helpPosition) + line + "\n")
			}
		}
	}
	section("positional arguments", positionals)
	section("options", optionals)
	if p.Epilog != "" {
		out.WriteString("\n" + text(p.Epilog) + "\n")
	}
	if p.raw() { // argparse collapses the blank lines a raw text adds and ends the help with one newline
		return strings.TrimRight(longBreak.ReplaceAllString(out.String(), "\n\n"), "\n") + "\n"
	}
	return out.String()
}

// raw tells whether the description and epilog print as written (RawDescription, or its transitional alias Raw).
func (p *Parser) raw() bool { return p.RawDescription || p.Raw }

// PrintHelp writes FormatHelp to stdout.
func (p *Parser) PrintHelp() { fmt.Fprint(p.stdout(), p.FormatHelp()) }

// wrap is textwrap.wrap of the text with its whitespace collapsed: greedy lines of at most width (a longer word on a
// line of its own).
func wrap(text string, width int) []string {
	var lines []string
	line := ""
	for _, word := range strings.Fields(text) {
		for index, chunk := range hyphenChunks(word) {
			separator := " "
			if index > 0 {
				separator = "" // the rest of a hyphenated word follows its hyphen
			}
			switch {
			case line == "":
				line = chunk
			case utf8.RuneCountInString(line)+len(separator)+utf8.RuneCountInString(chunk) <= width:
				line += separator + chunk
			default:
				lines = append(lines, line)
				line = chunk
			}
		}
	}
	if line != "" {
		lines = append(lines, line)
	}
	return lines
}

// hyphenChunks splits a word into textwrap's chunks (wordsep_re with break_on_hyphens). A word breaks after a hyphen
// preceded by two letters (or by letter-hyphen-letter) and followed by a letter, an optional hyphen and a letter
// ("OpenAI-compatible" is "OpenAI-" and "compatible"; "13k-token" stays whole), and an em-dash, two or more hyphens
// after one of \w!"'&.,? and before a \w, is a chunk of its own ("foo--bar" is "foo", "--" and "bar"; "foo--" and
// "a)--b" stay whole). A letter is textwrap's [^\d\W], a word character its \w.
func hyphenChunks(word string) []string {
	runes := []rune(word)
	wordChar := func(at int) bool {
		if at < 0 || at >= len(runes) {
			return false
		}
		r := runes[at]
		return r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r)
	}
	letter := func(at int) bool { return wordChar(at) && !unicode.IsDigit(runes[at]) }
	hyphenBreak := func(at int) bool {
		if runes[at] != '-' {
			return false
		}
		before := letter(at-2) && letter(at-1) || letter(at-3) && at >= 2 && runes[at-2] == '-' && letter(at-1)
		after := letter(at+1) && (letter(at+2) || at+3 < len(runes) && runes[at+2] == '-' && letter(at+3))
		return before && after
	}
	emDash := func(at int) int { // the length of the em-dash starting at at, 0 for none
		n := 0
		for at+n < len(runes) && runes[at+n] == '-' {
			n++
		}
		if n >= 2 && at > 0 && (wordChar(at-1) || strings.ContainsRune(`!"'&.,?`, runes[at-1])) && wordChar(at+n) {
			return n
		}
		return 0
	}
	var chunks []string
	for start := 0; start < len(runes); {
		if n := emDash(start); n > 0 {
			chunks = append(chunks, string(runes[start:start+n]))
			start += n
			continue
		}
		end := start + 1
		for ; end < len(runes); end++ {
			if hyphenBreak(end) {
				end++
				break
			}
			if emDash(end) > 0 {
				break
			}
		}
		chunks = append(chunks, string(runes[start:end]))
		start = end
	}
	return chunks
}
