// Package bgguard is Claude Code's background-launch guard (#332): a PreToolUse hook on Bash, run as `loomux
// --as=bg-guard` with the hook payload (JSON) on stdin. Inside Rex or Herdr (REX_BLOCK set, or HERDR_ENV=1; lanes
// included) it denies a Bash call whose tool_input.run_in_background is true unless its command is an allowed wait:
// `lane wait|watch`, `lane send` without a --no-wait flag, or `loomux-job|mux-job|herdr-job wait`. Launches go through
// `loomux-job run` (one-shot work) or `loomux-service start` (servers and watchers), which own a pane, a log and a
// notification; the harness's background mode only waits on them.
//
// Only explicit background intent is judged, never the command's likely duration (a classifier of long commands was
// retired in #159). The command is parsed as shell words: the command word by its base name, after leading VAR=value
// assignments, `env` wrappers and one optional `cd [-L|-P]... [--] [<dir>] &&`; the wait may pipe (`|`, `|&`) only to
// plain stdin filters (`tail`/`head` with counts, `cat`, `cut -c|-f|-d`, no file operand). Comment and blank lines
// and a line break after `&&` or `|` are layout; any other chaining (a newline between two commands included), a
// substitution (Bash 5.3's `${ cmd; }` too), a numeric escape in `$'...'` or a here-document is not an allowed wait.
// It fails open: malformed input or an internal error is a diagnostic on stderr and exit 0,
// never exit 2 (which Claude Code would read as a block). LOOMUX_BG_GUARD=0 turns it off.
package bgguard

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// Entry is the multi-call binary's entry name for the hook.
const Entry = "bg-guard"

// Switch is the variable that turns the guard off when it is 0.
const Switch = "LOOMUX_BG_GUARD"

// maxPayload bounds the payload read (a Bash call's JSON; a larger one is malformed input: allowed).
const maxPayload = 4 << 20

// Reason is the deny message, one line: what to run instead.
const Reason = "Inside Rex/Herdr, launch long work with `loomux-job run <name> -- <command>` (then `loomux-job wait " +
	"<name>` with run_in_background) and servers or watchers with `loomux-service start`; run_in_background is only " +
	"for `lane wait|watch|send` and `loomux-job wait`, piped at most to `tail`/`head` (counts only), `cat` or `cut " +
	"-c|-f|-d` without a file."

// Deps are the hook's seams; the zero value is the process's own.
type Deps struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	Env            shared.Env // nil: the process's
}

// Main runs the hook; it always exits 0. A denial is Claude Code's PreToolUse JSON on stdout.
func Main(_ []string, d Deps) (code int) {
	stdin, stdout, stderr := d.Stdin, d.Stdout, d.Stderr
	if stdin == nil {
		stdin = os.Stdin
	}
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	defer func() {
		if failure := recover(); failure != nil {
			fmt.Fprintf(stderr, "loomux bg-guard: internal error, call allowed: %v\n", failure)
			code = 0
		}
	}()
	if !Active(d.Env) {
		return 0
	}
	data, err := io.ReadAll(io.LimitReader(stdin, maxPayload+1))
	if err != nil || len(data) > maxPayload {
		fmt.Fprintln(stderr, "loomux bg-guard: unreadable or oversized payload, call allowed")
		return 0
	}
	deny, err := Decide(data)
	if err != nil {
		fmt.Fprintf(stderr, "loomux bg-guard: %v, call allowed\n", err)
		return 0
	}
	if deny {
		encoder := json.NewEncoder(stdout) // one line; the reason's <name> kept as is
		encoder.SetEscapeHTML(false)
		encoder.Encode(map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "PreToolUse",
			"permissionDecision": "deny", "permissionDecisionReason": Reason}})
	}
	return 0
}

// Active is whether the guard applies: inside Rex or Herdr and not switched off.
func Active(env shared.Env) bool {
	if env.Get(Switch) == "0" {
		return false
	}
	return env.Get("REX_BLOCK") != "" || env.Get("HERDR_ENV") == "1"
}

// Decide is whether a PreToolUse payload is a background launch to deny; an error for malformed input.
func Decide(data []byte) (bool, error) {
	var payload struct {
		ToolName  *string         `json:"tool_name"`
		ToolInput json.RawMessage `json:"tool_input"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return false, fmt.Errorf("malformed payload JSON")
	}
	if payload.ToolName != nil && *payload.ToolName != "Bash" {
		return false, nil
	}
	var input struct {
		Command    *string `json:"command"`
		Background any     `json:"run_in_background"`
	}
	if len(payload.ToolInput) == 0 || json.Unmarshal(payload.ToolInput, &input) != nil {
		return false, fmt.Errorf("malformed tool_input")
	}
	if input.Background != true && input.Background != "true" {
		return false, nil
	}
	if input.Command == nil {
		return false, fmt.Errorf("tool_input.command missing")
	}
	return !AllowedWait(*input.Command), nil
}

// jobCommands are the job commands whose `wait` is an allowed background wait (loomux-service has no wait).
var jobCommands = map[string]bool{"loomux-job": true, "mux-job": true, "herdr-job": true}

// AllowedWait is whether command is one allowed wait: `lane wait|watch`, `lane send` without --no-wait, or a job
// command's `wait`, after an optional cd prefix and piped only to plain filters.
func AllowedWait(command string) bool {
	tokens, ok := lex(command)
	if !ok {
		return false
	}
	segments := pipeline(withoutCd(tokens))
	if len(segments) == 0 {
		return false
	}
	for _, filter := range segments[1:] {
		if !plainFilter(filter) {
			return false
		}
	}
	return wait(segments[0])
}

// withoutCd is tokens without a leading `cd [-L|-P]... [--] [<dir>] &&` (as is without one).
func withoutCd(tokens []token) []token {
	word := func(i int) bool { return i < len(tokens) && !tokens[i].op }
	if !word(0) || tokens[0].text != "cd" {
		return tokens
	}
	i := 1
	for word(i) && (tokens[i].text == "-L" || tokens[i].text == "-P") {
		i++
	}
	ended := word(i) && tokens[i].text == "--"
	if ended {
		i++
	}
	if word(i) && (ended || tokens[i].text == "-" || !strings.HasPrefix(tokens[i].text, "-")) {
		i++
	}
	if i+1 < len(tokens) && tokens[i].op && tokens[i].text == "&&" {
		return tokens[i+1:]
	}
	return tokens
}

// pipeline is tokens' words split on `|` and `|&`; nil for any other operator or an empty segment.
func pipeline(tokens []token) [][]string {
	segments := [][]string{nil}
	for _, item := range tokens {
		switch {
		case item.op && (item.text == "|" || item.text == "|&"):
			if len(segments[len(segments)-1]) == 0 {
				return nil
			}
			segments = append(segments, nil)
		case item.op:
			return nil
		default:
			segments[len(segments)-1] = append(segments[len(segments)-1], item.text)
		}
	}
	if len(segments[len(segments)-1]) == 0 {
		return nil
	}
	return segments
}

var (
	digitsFlag = regexp.MustCompile(`^-[0-9]+$`)
	count      = regexp.MustCompile(`^[+-]?[0-9]+$`)
	fieldList  = regexp.MustCompile(`^[0-9,-]+$`)
)

// plainFilter is whether words is a plain stdin filter, which neither follows, opens nor writes a file, runs nothing
// and ends with its input: `tail`/`head` with only line or byte counts, a bare `cat`, or `cut` with only -c, -f
// (lists) and -d.
func plainFilter(words []string) bool {
	args := words[1:]
	switch filepath.Base(words[0]) {
	case "tail", "head":
		return options(args, map[string]*regexp.Regexp{"-n": count, "-c": count, "--lines": count, "--bytes": count},
			digitsFlag)
	case "cat":
		return len(args) == 0
	case "cut":
		return options(args, map[string]*regexp.Regexp{"-c": fieldList, "-f": fieldList, "-d": nil}, nil)
	}
	return false
}

// options is whether args are only the given options, each with a value matching its pattern (nil: any value):
// `-x V`, `-xV`, `--long V` or `--long=V`, and bare words matching bare; nothing else, so no file operand.
func options(args []string, valued map[string]*regexp.Regexp, bare *regexp.Regexp) bool {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if bare != nil && bare.MatchString(arg) {
			continue
		}
		name, value, attached := arg, "", false
		if strings.HasPrefix(arg, "--") {
			name, value, attached = strings.Cut(arg, "=")
		} else if len(arg) > 2 && arg[0] == '-' {
			name, value, attached = arg[:2], arg[2:], true
		}
		pattern, known := valued[name]
		if !known {
			return false
		}
		if !attached {
			if i++; i >= len(args) {
				return false
			}
			value = args[i]
		}
		if pattern != nil && !pattern.MatchString(value) {
			return false
		}
	}
	return true
}

// wait is whether words are one allowed wait.
func wait(words []string) bool {
	words = unwrap(words)
	if len(words) < 2 {
		return false
	}
	name, sub := filepath.Base(words[0]), words[1]
	switch {
	case name == "lane" && (sub == "wait" || sub == "watch"):
		return true
	case name == "lane" && sub == "send":
		return !noWait(words[2:])
	case jobCommands[name]:
		return sub == "wait"
	}
	return false
}

// noWait is whether send's arguments, before a `--`, make it no wait: the --no-wait flag as internal/cli reads it
// (--no-w to --no-wait, its unique prefixes), or a shorter prefix (--n, --no, --no-), which the suppressed
// --no-detach and --new-result make ambiguous: `lane send` exits 2, no wait either. A prompt that mentions the flag
// is one word and does not match.
func noWait(args []string) bool {
	for _, arg := range args {
		if arg == "--" {
			return false
		}
		name, _, _ := strings.Cut(arg, "=")
		if len(name) >= len("--n") && strings.HasPrefix("--no-wait", name) {
			return true
		}
	}
	return false
}

var assignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// unwrap is words without their leading assignments and `env` wrappers (env's -i, -, -u NAME and --unset[=]NAME,
// then its assignments); nil for an env option it does not know.
func unwrap(words []string) []string {
	for {
		for len(words) > 0 && assignment.MatchString(words[0]) {
			words = words[1:]
		}
		if len(words) == 0 || filepath.Base(words[0]) != "env" {
			return words
		}
		words = words[1:]
	options:
		for len(words) > 0 && strings.HasPrefix(words[0], "-") {
			switch arg := words[0]; {
			case arg == "-i" || arg == "--ignore-environment" || arg == "-":
				words = words[1:]
			case arg == "-u" || arg == "--unset":
				if len(words) < 2 {
					return nil
				}
				words = words[2:]
			case strings.HasPrefix(arg, "--unset=") || (strings.HasPrefix(arg, "-u") && len(arg) > 2):
				words = words[1:]
			case arg == "--":
				words = words[1:]
				break options
			default:
				return nil
			}
		}
	}
}

// token is a shell word or an operator (&&, ||, ;, |, |&, &, (, ), a newline between two commands as ;).
type token struct {
	text string
	op   bool
}

// continued are the operators after which a newline continues the command.
var continued = map[string]bool{"&&": true, "||": true, "|": true, "|&": true}

// ansiEscapes are the `$'...'` escapes lex decodes; a numeric or control one (\0-7, \x, \u, \U, \c) is not followed,
// any other keeps its backslash, as Bash does.
var ansiEscapes = map[byte]byte{'a': '\a', 'b': '\b', 'e': 0x1b, 'E': 0x1b, 'f': '\f', 'n': '\n', 'r': '\r',
	't': '\t', 'v': '\v', '\\': '\\', '\'': '\'', '"': '"', '?': '?'}

// funsub is whether s, just after a `$`, opens Bash 5.3's in-shell command substitution: `${` and a blank, a newline
// or `|`.
func funsub(s string) bool {
	return len(s) >= 2 && s[0] == '{' && strings.IndexByte(" \t\n|", s[1]) >= 0
}

// lex splits command into shell words and operators, quotes removed and redirections dropped; not ok for what it does
// not follow (an unterminated quote, a command or process substitution, a numeric escape in `$'...'`, a
// here-document). Comment and blank lines and a newline after &&, ||, | or |& are layout, not a separator.
func lex(command string) ([]token, bool) {
	var (
		out     []token
		word    strings.Builder
		inWord  bool
		dropped bool // the next word is a redirection's target
		newline bool // a newline since the last token
	)
	separate := func() { // a pending newline between two commands is a ;
		if newline && len(out) > 0 && !(out[len(out)-1].op && continued[out[len(out)-1].text]) {
			out = append(out, token{text: ";", op: true})
		}
		newline = false
	}
	flush := func() {
		if inWord {
			if dropped {
				dropped = false
			} else {
				separate()
				out = append(out, token{text: word.String()})
			}
		}
		word.Reset()
		inWord = false
	}
	for i := 0; i < len(command); i++ {
		c := command[i]
		switch {
		case c == ' ' || c == '\t':
			flush()
		case c == '\n':
			flush()
			if dropped {
				return nil, false // a redirection without its target
			}
			newline = true
		case c == '#' && !inWord:
			for i < len(command) && command[i] != '\n' {
				i++
			}
			i--
		case c == '\\':
			if i+1 < len(command) {
				i++
				if command[i] != '\n' {
					word.WriteByte(command[i])
					inWord = true
				}
			}
		case c == '\'':
			end := strings.IndexByte(command[i+1:], '\'')
			if end < 0 {
				return nil, false
			}
			word.WriteString(command[i+1 : i+1+end])
			inWord = true
			i += end + 1
		case c == '"':
			i++
			for ; i < len(command) && command[i] != '"'; i++ {
				switch command[i] {
				case '`':
					return nil, false
				case '$':
					if i+1 < len(command) && command[i+1] == '(' || funsub(command[i+1:]) {
						return nil, false
					}
				case '\\':
					if i+1 < len(command) && strings.IndexByte("$`\"\\\n", command[i+1]) >= 0 {
						i++
						if command[i] == '\n' {
							continue
						}
					}
				}
				word.WriteByte(command[i])
			}
			if i >= len(command) {
				return nil, false
			}
			inWord = true
		case c == '`' || (c == '$' && i+1 < len(command) && command[i+1] == '(') || (c == '$' && funsub(command[i+1:])):
			return nil, false
		case c == '$' && i+1 < len(command) && command[i+1] == '"':
			// $"..." (a translated string) is its double-quoted text: the next byte opens it
		case c == '$' && i+1 < len(command) && command[i+1] == '\'':
			// $'...' (ANSI-C quoting): \' does not close it
			for i += 2; i < len(command) && command[i] != '\''; i++ {
				if command[i] == '\\' {
					if i++; i >= len(command) {
						return nil, false
					}
					if strings.IndexByte("01234567xuUc", command[i]) >= 0 {
						return nil, false // a numeric or control escape spells what we do not follow
					}
					if decoded, known := ansiEscapes[command[i]]; known {
						word.WriteByte(decoded)
						continue
					}
					word.WriteByte('\\')
				}
				word.WriteByte(command[i])
			}
			if i >= len(command) {
				return nil, false
			}
			inWord = true
		case c == '<' || c == '>' || (c == '&' && i+1 < len(command) && command[i+1] == '>'):
			if inWord && strings.Trim(word.String(), "0123456789") == "" {
				word.Reset() // an IO number
				inWord = false
			}
			flush()
			separate() // a redirection on its own line is a command
			if c == '&' {
				i, c = i+1, '>' // &> and &>> are > and >> of both streams
			}
			rest := command[i+1:]
			if c == '<' && (strings.HasPrefix(rest, "<") || strings.HasPrefix(rest, "(")) ||
				c == '>' && strings.HasPrefix(rest, "(") {
				return nil, false // a here-document or a process substitution
			}
			if len(rest) > 0 && strings.IndexByte("<>&|", rest[0]) >= 0 {
				i++
			}
			dropped = true
		case strings.IndexByte(";&|()", c) >= 0:
			flush()
			if dropped {
				return nil, false // a redirection without its target
			}
			text := string(c)
			if i+1 < len(command) && ((c == '&' || c == '|' || c == ';') && command[i+1] == c ||
				c == '|' && command[i+1] == '&') {
				text += string(command[i+1])
				i++
			}
			separate()
			out = append(out, token{text: text, op: true})
		default:
			word.WriteByte(c)
			inWord = true
		}
	}
	flush()
	return out, !dropped
}
