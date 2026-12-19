// Package bgguard is Claude Code's background-launch guard (#332): a PreToolUse hook on Bash, run as `loomux
// --as=bg-guard` with the hook payload (JSON) on stdin. Inside Rex or Herdr (REX_BLOCK set, or HERDR_ENV=1; lanes
// included) it denies a Bash call whose tool_input.run_in_background is true unless its command is an allowed wait:
// `lane wait|watch`, `lane send` without a --no-wait flag, or `loomux-job|mux-job|herdr-job wait`. Launches go through
// `loomux-job run` (one-shot work) or `loomux-service start` (servers and watchers), which own a pane, a log and a
// notification; the harness's background mode only waits on them.
//
// Only explicit background intent is judged, never the command's likely duration (a classifier of long commands was
// retired in #159). The command is parsed as shell words: the command word by its base name, after leading VAR=value
// assignments, `env` wrappers and one optional `cd <dir> &&`; any other chaining, a substitution or a here-document
// is not an allowed wait. It fails open: malformed input or an internal error is a diagnostic on stderr and exit 0,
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
	"for `lane wait|watch|send` and `loomux-job wait`."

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
// command's `wait`.
func AllowedWait(command string) bool {
	tokens, ok := lex(strings.TrimSpace(command))
	if !ok {
		return false
	}
	if len(tokens) >= 4 && !tokens[0].op && tokens[0].text == "cd" && !tokens[1].op && tokens[2].op &&
		tokens[2].text == "&&" {
		tokens = tokens[3:]
	}
	words := make([]string, 0, len(tokens))
	for _, item := range tokens {
		if item.op {
			return false
		}
		words = append(words, item.text)
	}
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

// noWait is whether send's arguments carry the --no-wait flag (as argparse reads it: a unique prefix of at least
// --no, before a `--`); a prompt that mentions it is one word and does not match.
func noWait(args []string) bool {
	for _, arg := range args {
		if arg == "--" {
			return false
		}
		name, _, _ := strings.Cut(arg, "=")
		if len(name) >= len("--no") && strings.HasPrefix("--no-wait", name) {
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

// token is a shell word or an operator (&&, ||, ;, |, &, (, ), a newline as ;).
type token struct {
	text string
	op   bool
}

// lex splits command into shell words and operators, quotes removed and redirections dropped; not ok for what it does
// not follow (an unterminated quote, a command or process substitution, a here-document).
func lex(command string) ([]token, bool) {
	var (
		out     []token
		word    strings.Builder
		inWord  bool
		dropped bool // the next word is a redirection's target
	)
	flush := func() {
		if inWord {
			if dropped {
				dropped = false
			} else {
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
			out = append(out, token{text: ";", op: true})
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
					if i+1 < len(command) && command[i+1] == '(' {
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
		case c == '`' || (c == '$' && i+1 < len(command) && command[i+1] == '('):
			return nil, false
		case c == '<' || c == '>' || (c == '&' && i+1 < len(command) && command[i+1] == '>'):
			if inWord && strings.Trim(word.String(), "0123456789") == "" {
				word.Reset() // an IO number
				inWord = false
			}
			flush()
			if c == '&' {
				i++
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
			if i+1 < len(command) && (c == '&' || c == '|' || c == ';') && command[i+1] == c {
				text += string(c)
				i++
			}
			out = append(out, token{text: text, op: true})
		default:
			word.WriteByte(c)
			inWord = true
		}
	}
	flush()
	return out, !dropped
}
