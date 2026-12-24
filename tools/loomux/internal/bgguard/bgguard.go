// Package bgguard is Claude Code's background-launch guard (#332): a PreToolUse hook on Bash, run as `loomux
// --as=bg-guard` with the hook payload (JSON) on stdin. Inside Rex or Herdr (REX_BLOCK set, or HERDR_ENV=1; lanes
// included) it denies a Bash call that runs a harness non-interactively, foreground or background (the headless check,
// #370, headless.go), and a Bash call whose tool_input.run_in_background is true unless its command is an allowed wait:
// `lane wait|watch`, `lane send` without a --no-wait flag, or `loomux-job wait`. Launches go through
// `loomux-job run` (one-shot work) or `loomux-service start` (servers and watchers), which own a pane, a log and a
// notification; the harness's background mode only waits on them.
//
// Only explicit background intent is judged, never the command's likely duration (a classifier of long commands was
// retired in #159). The guard models no shell expansion: an allowed wait is a plain command line, made only of words
// it reads with certainty (unquoted letters, digits and `_./:=,@%+-`, a word-leading `~`; '...' holding anything;
// "..." holding no `$`, backtick, `\` or `!`); any other byte outside single quotes (`$`, `\`, a backtick, a brace,
// bracket, glob, parenthesis, `!`, a mid-word `#` or `~`) is not a wait. The command word is matched by its base name,
// after leading VAR=value assignments, `env` wrappers and one optional `cd [-L|-P]... [--] [<dir>] &&`; the wait may
// pipe (`|`, `|&`) only to plain stdin filters (`tail`/`head` with counts, `cat`, `cut -c|-f|-d`, no file operand, no
// redirection). Comment and blank lines and a line break after `&&` or `|` are layout; any other chaining (a newline
// between two commands included) or a here-document is not an allowed wait.
// Outside a lane it fails open: malformed input or an internal error is a diagnostic on stderr and exit 0,
// never exit 2 (which Claude Code would read as a block). LOOMUX_BG_GUARD=0 turns it off.
//
// The lane check (#478, laneguard.go) runs only in a delegated lane, for every harness the routing table uses (its one
// argument: claude, the default, codex, agy or pi): it refuses a backgrounding `&` and a destructive git form the
// lane's record does not grant, and fails closed (a payload it cannot read, or an internal error, is a denial).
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
	"-c|-f|-d` without a file or redirection. A wait must be a plain command line: no `$`, backslashes, globs or " +
	"braces outside single quotes."

// Deps are the hook's seams; the zero value is the process's own.
type Deps struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	Env            shared.Env // nil: the process's
}

// The hook adapters Main takes as its one argument (none: claude). Only claude carries the root checks (the headless
// and background-launch ones, inside Rex or Herdr); every adapter carries the lane check (laneguard.go) in a lane.
const (
	HarnessClaude = "claude" // Claude Code's PreToolUse payload on Bash; a denial is its hookSpecificOutput JSON
	HarnessCodex  = "codex"  // Codex's PreToolUse payload ({tool_name, tool_input: {command}}); the same denial
	HarnessAgy    = "agy"    // Antigravity's ({toolCall: {name, args: {CommandLine}}}); always a decision, deny or ask
	HarnessPi     = "pi"     // Pi's loomatic-core bridge ({command}); always {"block": bool[, "reason"]}
)

// agyPass is Antigravity's neutral answer (hconfig.AgyPass): `ask` hands the call to its normal permission flow.
const agyPass = `{"decision":"ask"}`

// Main runs the hook; it always exits 0. A denial is the harness's own deny answer on stdout. Outside a lane only
// claude judges anything, and it fails open (malformed input or an internal error is a diagnostic on stderr); in a
// lane every adapter fails closed: input it cannot read, or an internal error, is a denial.
func Main(args []string, d Deps) (code int) {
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
	harness := HarnessClaude
	if len(args) > 0 {
		harness = args[0]
	}
	switch harness {
	case HarnessClaude, HarnessCodex, HarnessAgy, HarnessPi:
	default:
		fmt.Fprintf(stderr, "loomux bg-guard: unknown harness %q, call allowed\n", harness)
		return 0
	}
	lane := d.Env.Get(Switch) != "0" && InLane(d.Env)
	defer func() {
		if failure := recover(); failure != nil {
			if lane {
				answer(stdout, harness, "In a lane, the lane guard failed and refuses the call: "+fmt.Sprint(failure))
			} else {
				fmt.Fprintf(stderr, "loomux bg-guard: internal error, call allowed: %v\n", failure)
				answer(stdout, harness, "")
			}
			code = 0
		}
	}()
	if lane {
		answer(stdout, harness, laneDecide(stdin, harness, d.Env))
		return 0
	}
	if harness != HarnessClaude || !Active(d.Env) {
		answer(stdout, harness, "")
		return 0
	}
	data, err := io.ReadAll(io.LimitReader(stdin, maxPayload+1))
	if err != nil || len(data) > maxPayload {
		fmt.Fprintln(stderr, "loomux bg-guard: unreadable or oversized payload, call allowed")
		return 0
	}
	reason, err := Decide(data)
	if err != nil {
		fmt.Fprintf(stderr, "loomux bg-guard: %v, call allowed\n", err)
		return 0
	}
	answer(stdout, harness, reason)
	return 0
}

// answer prints the harness's answer: a denial for a reason, else its neutral answer (none for claude and codex).
func answer(stdout io.Writer, harness, reason string) {
	encoder := json.NewEncoder(stdout) // one line; the reason's <name> kept as is
	encoder.SetEscapeHTML(false)
	switch {
	case harness == HarnessAgy && reason == "":
		fmt.Fprintln(stdout, agyPass)
	case harness == HarnessAgy:
		encoder.Encode(map[string]any{"decision": "deny", "reason": reason})
	case harness == HarnessPi && reason == "":
		fmt.Fprintln(stdout, `{"block":false}`)
	case harness == HarnessPi:
		encoder.Encode(map[string]any{"block": true, "reason": reason})
	case reason != "":
		encoder.Encode(map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "PreToolUse",
			"permissionDecision": "deny", "permissionDecisionReason": reason}})
	}
}

// laneUnread is the lane check's denial for a payload it cannot read (it fails closed).
const laneUnread = "In a lane, the lane guard could not read this call and refuses it: "

// laneDecide is a lane's deny reason for the payload on stdin, "" to allow it: the lane check on the shell command,
// then, for claude inside Rex or Herdr, the root checks (headless and background launch). Input it cannot read is
// denied.
func laneDecide(stdin io.Reader, harness string, env shared.Env) string {
	data, err := io.ReadAll(io.LimitReader(stdin, maxPayload+1))
	if err != nil || len(data) > maxPayload {
		return laneUnread + "unreadable or oversized payload."
	}
	command, shell, err := ShellCommand(harness, data)
	if err != nil {
		return laneUnread + err.Error() + "."
	}
	if shell {
		if reason := LaneReason(command, env); reason != "" {
			return reason
		}
	}
	if harness != HarnessClaude || !Active(env) {
		return ""
	}
	reason, err := Decide(data)
	if err != nil {
		return laneUnread + err.Error() + "."
	}
	return reason
}

// shellTools are the tool names whose call runs a shell command (Claude Code's Bash; Codex's shell tools by the names
// its versions use: its 0.179 PreToolUse schema leaves tool_name and tool_input free, so every known name is read);
// otherTools run none. For Codex, a call of any other name holding a command or cmd is read as one too (fail closed).
var (
	shellTools = map[string]bool{"Bash": true, "bash": true, "shell": true, "shell_command": true, "local_shell": true,
		"exec_command": true, "unified_exec": true, "container.exec": true}
	otherTools = map[string]bool{"apply_patch": true, "write_stdin": true}
)

// jsonString is raw as a JSON string: ok false for anything else (null, a number, an object).
func jsonString(raw json.RawMessage) (string, bool) {
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return "", false
	}
	text, ok := value.(string)
	return text, ok
}

// ShellCommand is the shell command a harness's payload runs and whether it runs one; an error for a payload that is
// no JSON object of its shape (a null where a string or an object belongs included: it fails closed in a lane). A
// Codex command given as an argument vector is joined, each word quoted; Codex's command may be under command or cmd.
func ShellCommand(harness string, data []byte) (string, bool, error) {
	var object map[string]json.RawMessage
	if json.Unmarshal(data, &object) != nil || object == nil {
		return "", false, fmt.Errorf("malformed payload JSON")
	}
	switch harness {
	case HarnessPi:
		command, ok := jsonString(object["command"])
		if !ok {
			return "", false, fmt.Errorf("no command in the payload")
		}
		return command, true, nil
	case HarnessAgy:
		var call struct {
			Name *string                    `json:"name"`
			Args map[string]json.RawMessage `json:"args"`
		}
		if json.Unmarshal(object["toolCall"], &call) != nil || call.Name == nil {
			return "", false, fmt.Errorf("malformed toolCall")
		}
		for _, key := range []string{"CommandLine", "command"} {
			if raw, ok := call.Args[key]; ok {
				command, ok := jsonString(raw)
				if !ok {
					return "", false, fmt.Errorf("malformed toolCall.args.%s", key)
				}
				return command, true, nil
			}
		}
		if *call.Name == "run_command" {
			return "", false, fmt.Errorf("run_command without a command")
		}
		return "", false, nil
	}
	known := true // no tool_name: Claude Code's Bash (the hook's matcher)
	if raw, ok := object["tool_name"]; ok {
		name, ok := jsonString(raw)
		if !ok {
			return "", false, fmt.Errorf("malformed tool_name")
		}
		switch {
		case shellTools[name]:
		case harness != HarnessCodex || otherTools[name] || strings.HasPrefix(name, "mcp__"):
			return "", false, nil
		default:
			known = false // a Codex tool of another name: read it only when it names a command
		}
	}
	var input map[string]json.RawMessage
	if json.Unmarshal(object["tool_input"], &input) != nil || input == nil {
		if !known {
			return "", false, nil
		}
		return "", false, fmt.Errorf("malformed tool_input")
	}
	keys := []string{"command"}
	if harness == HarnessCodex {
		keys = append(keys, "cmd")
	}
	for _, key := range keys {
		raw, ok := input[key]
		if !ok {
			continue
		}
		if command, ok := jsonString(raw); ok {
			return command, true, nil
		}
		var argv []string
		if harness == HarnessCodex && json.Unmarshal(raw, &argv) == nil && argv != nil {
			quoted := make([]string, len(argv))
			for k, arg := range argv {
				quoted[k] = "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
			}
			return strings.Join(quoted, " "), true, nil
		}
		return "", false, fmt.Errorf("malformed tool_input.%s", key)
	}
	if !known {
		return "", false, nil
	}
	return "", false, fmt.Errorf("tool_input.command missing")
}

// Active is whether the guard applies: inside Rex or Herdr and not switched off.
func Active(env shared.Env) bool {
	if env.Get(Switch) == "0" {
		return false
	}
	return env.Get("REX_BLOCK") != "" || env.Get("HERDR_ENV") == "1"
}

// Decide is the deny reason for a PreToolUse payload, "" to allow it; an error for malformed input. A call that runs a
// harness non-interactively is denied with HeadlessReason, foreground or background (#370); a background launch that
// is no allowed wait with Reason.
func Decide(data []byte) (string, error) {
	var payload struct {
		ToolName  *string         `json:"tool_name"`
		ToolInput json.RawMessage `json:"tool_input"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return "", fmt.Errorf("malformed payload JSON")
	}
	if payload.ToolName != nil && *payload.ToolName != "Bash" {
		return "", nil
	}
	var input struct {
		Command    *string `json:"command"`
		Background any     `json:"run_in_background"`
	}
	if len(payload.ToolInput) == 0 || json.Unmarshal(payload.ToolInput, &input) != nil {
		return "", fmt.Errorf("malformed tool_input")
	}
	if input.Command != nil && Headless(*input.Command) != "" {
		return HeadlessReason, nil
	}
	if input.Background != true && input.Background != "true" {
		return "", nil
	}
	if input.Command == nil {
		return "", fmt.Errorf("tool_input.command missing")
	}
	if AllowedWait(*input.Command) {
		return "", nil
	}
	return Reason, nil
}

// jobCommands are the job commands whose `wait` is an allowed background wait (loomux-service has no wait): the
// former names mux-job (#310) and herdr-job (#334) no longer run anything.
var jobCommands = map[string]bool{"loomux-job": true}

// AllowedWait is whether command is one allowed wait: `lane wait|watch`, `lane send` without --no-wait, or a job
// command's `wait`, after an optional cd prefix and piped only to plain filters without a redirection, every word one
// lex reads with certainty.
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
		if filter.redirected || !plainFilter(filter.words) {
			return false
		}
	}
	return wait(segments[0].words)
}

// withoutCd is tokens without a leading `cd [-L|-P]... [--] [<dir>] &&` (as is without one).
func withoutCd(tokens []token) []token {
	var words []string
	for k, item := range tokens {
		switch {
		case item.redir:
		case !item.op:
			words = append(words, item.text)
		case item.text == "&&" && cdPrefix(words):
			return tokens[k+1:]
		default:
			return tokens
		}
	}
	return tokens
}

// cdPrefix is whether words are `cd [-L|-P]... [--] [<dir>]`.
func cdPrefix(words []string) bool {
	if len(words) == 0 || words[0] != "cd" {
		return false
	}
	i := 1
	for i < len(words) && (words[i] == "-L" || words[i] == "-P") {
		i++
	}
	ended := i < len(words) && words[i] == "--"
	if ended {
		i++
	}
	if i < len(words) && (ended || words[i] == "-" || !strings.HasPrefix(words[i], "-")) {
		i++
	}
	return i == len(words)
}

// segment is one command of a pipeline: its words and whether it carries a redirection.
type segment struct {
	words      []string
	redirected bool
}

// pipeline is tokens split on `|` and `|&`; nil for any other operator or an empty segment.
func pipeline(tokens []token) []segment {
	segments := []segment{{}}
	for _, item := range tokens {
		last := &segments[len(segments)-1]
		switch {
		case item.redir:
			last.redirected = true
		case item.op && (item.text == "|" || item.text == "|&"):
			if len(last.words) == 0 {
				return nil
			}
			segments = append(segments, segment{})
		case item.op:
			return nil
		default:
			last.words = append(last.words, item.text)
		}
	}
	if len(segments[len(segments)-1].words) == 0 {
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
			case arg == "-i" || arg == "--ignore-environment":
				words = words[1:]
			case arg == "-": // GNU env ends its options at a lone -; BSD env goes on: take the stricter
				words = words[1:]
				break options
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

// token is a shell word, an operator (&&, ||, ;, |, |&, &, a newline between two commands as ;) or a redirection.
type token struct {
	text  string
	op    bool
	redir bool // a redirection (its target dropped)
}

// continued are the operators after which a newline continues the command.
var continued = map[string]bool{"&&": true, "||": true, "|": true, "|&": true}

// plain is whether c may stand unquoted anywhere in a word: it means only itself to Bash and zsh. A `~` may also
// start a word (tilde expansion); mid-word it is zsh's EXTENDED_GLOB exclusion, and a mid-word `#` its repetition.
func plain(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("_./:=,@%+-", c) >= 0
}

// lex splits command into shell words, operators and redirections, quotes removed and redirection targets dropped;
// not ok unless every word is one the guard reads with certainty (#332): unquoted only plain bytes (a word-leading
// `~`), blanks, newlines, comments, the operators and redirections; '...' holding anything; "..." holding no `$`,
// backtick, `\` or `!`. Any `$`, `\`, backtick, brace, bracket, glob, parenthesis or `!` outside single quotes, a
// here-document, an unterminated quote or any other byte is not followed. Comment and blank lines and a newline after
// &&, ||, | or |& are layout, not a separator.
func lex(command string) ([]token, bool) {
	var (
		out     []token
		word    strings.Builder
		inWord  bool
		quoted  bool // the word holds a quote (so it is no IO number)
		named   bool // a quote came before the word's first = (so it is no assignment, but a command name)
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
				text := word.String()
				if named && assignment.MatchString(text) {
					text = "'" + text // 'X=1' lane ... runs a command named X=1: never an assignment
				}
				out = append(out, token{text: text})
			}
		}
		word.Reset()
		inWord, quoted, named = false, false, false
	}
	for i := 0; i < len(command); i++ {
		c := command[i]
		switch {
		case plain(c) || c == '~' && !inWord:
			word.WriteByte(c)
			inWord = true
		case c == ' ' || c == '\t':
			flush()
		case c == '\n':
			flush()
			if dropped {
				return nil, false // a redirection without its target
			}
			newline = true
		case c == '#' && !inWord: // a comment, up to the line's end
			for i < len(command) && command[i] != '\n' {
				i++
			}
			i--
		case c == '\'' || c == '"':
			end := strings.IndexByte(command[i+1:], c)
			if end < 0 {
				return nil, false
			}
			text := command[i+1 : i+1+end]
			if c == '"' && strings.ContainsAny(text, "$`\\!") {
				return nil, false // an expansion, an escape or a history reference
			}
			if !strings.Contains(word.String(), "=") {
				named = true
			}
			word.WriteString(text)
			inWord, quoted = true, true
			i += end + 1
		case c == '<' || c == '>':
			// The one redirection a wait needs is 2>&1. Any other (an input, a file, &>, an IO number other than
			// a bare 2, zsh's <m-n> range globs) is not read: the command is no plain wait.
			rest := command[i+1:]
			if c != '>' || !inWord || quoted || word.String() != "2" || !strings.HasPrefix(rest, "&1") ||
				len(rest) > 2 && strings.IndexByte(" \t\n|", rest[2]) < 0 {
				return nil, false
			}
			word.Reset()
			inWord = false
			flush()
			separate()
			out = append(out, token{text: ">", redir: true}) // a filter still takes none
			i += 2                                           // past &1: 2>&1 only joins stderr to the wait's output
		case c == ';' || c == '&' || c == '|':
			flush()
			if dropped {
				return nil, false // a redirection without its target
			}
			text := string(c)
			if i+1 < len(command) && (command[i+1] == c || c == '|' && command[i+1] == '&') {
				text += string(command[i+1])
				i++
			}
			separate()
			out = append(out, token{text: text, op: true})
		default: // $ \ ` { } [ ] * ? ( ) ! ^ a mid-word # or ~, any other byte
			return nil, false
		}
	}
	flush()
	return out, !dropped
}
