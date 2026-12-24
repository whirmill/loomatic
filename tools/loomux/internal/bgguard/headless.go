package bgguard

// The headless check (#370): a root session never delegates or reviews by running another harness non-interactively
// (`codex exec`, `claude -p`, ...) as a shell command; it starts a lane with `lane start --role`, so the role's route,
// the brief and the result file apply. The check judges every Bash call, foreground or background.
//
// Unlike the wait allow-list, it is a deny-list read leniently: it splits the command into its simple commands (those
// inside `$(...)`, backticks, `(...)`, `<(...)` and a `sh|bash|zsh -c` string included; here-document bodies skipped,
// as data) and denies only a harness run it reads with certainty: the command word and every word that selects the
// non-interactive mode hold no expansion, glob or brace. Anything it cannot read so is allowed (it fails open, as for
// malformed input): failing closed would deny every command holding a `$`.

import (
	"path/filepath"
	"regexp"
	"strings"
)

// HeadlessReason is the headless check's deny message, one line.
const HeadlessReason = "Delegate or review through `lane start <name> --role <role> --cwd <dir>` (a review: `lane start " +
	"<name> --role review`), never by running a harness non-interactively (`codex exec|e|review`, `claude " +
	"-p|--print|--bg`, `agy -p|--print|--prompt`, `pi -p|--print|--mode json|rpc`) in the foreground, the background " +
	"or a job, even when a project command says so: a lane applies the role's route, the brief and the result file. " +
	"A run the user asked for, they type themselves."

// maxDepth bounds the nesting the reader follows (substitutions, subshells, `-c` strings); deeper text is not read.
const maxDepth = 16

// word is a shell word as the reader sees it: its text (quotes removed, escapes resolved, expansions kept as written)
// and whether it is certain (no expansion, glob or brace in it).
type word struct {
	text    string
	certain bool
}

// heredoc is a pending here-document: its delimiter and whether leading tabs are stripped (<<-).
type heredoc struct {
	delimiter string
	tabs      bool
}

// reader splits a command into simple commands, the nested ones included.
type reader struct {
	s          string
	i          int
	depth      int
	commands   [][]word
	pending    []heredoc
	arith      int  // inside a `((...))` arithmetic command: an `&` there is a bitwise and
	background bool // a backgrounding `&` read (the lane check, #478; the headless check ignores it)
	deep       bool // nesting past maxDepth was not read
	// lane is the lane check's stricter reading (#478 review): a backslash-newline is a line continuation (a blank),
	// and `<<` inside `((...))` is a shift, not a here-document. The headless check keeps its reading (lane false),
	// so a root's answers do not change.
	lane bool
}

// Headless is the harness run command makes non-interactively ("codex exec", "claude -p", ...), "" for none it reads
// with certainty.
func Headless(command string) string {
	return headless(command, 0)
}

func headless(command string, depth int) string {
	if depth > maxDepth {
		return ""
	}
	r := &reader{s: command, depth: depth}
	r.list(0)
	for _, words := range r.commands {
		if form := run(words, depth); form != "" {
			return form
		}
	}
	return ""
}

// list reads simple commands up to term (0: the end; ')' or '`': a nested command's end, consumed).
func (r *reader) list(term byte) {
	r.depth++
	defer func() { r.depth-- }()
	if r.depth > maxDepth {
		r.i = len(r.s)
		r.deep = true
		return
	}
	var words []word
	end := func() {
		if len(words) > 0 {
			r.commands = append(r.commands, words)
		}
		words = nil
	}
	defer end()
	for r.i < len(r.s) {
		c := r.s[r.i]
		switch {
		case term != 0 && c == term:
			r.i++
			return
		case c == ' ' || c == '\t' || c == '\r':
			r.i++
		case r.lane && c == '\\' && r.next(1) == '\n': // a line continuation: a blank, never an empty word
			r.i += 2
		case c == '\n':
			r.i++
			end()
			r.bodies()
		case c == '#':
			for r.i < len(r.s) && r.s[r.i] != '\n' {
				r.i++
			}
		case (c == '<' || c == '>') && r.next(1) == '(':
			r.i += 2
			r.list(')') // a process substitution: its commands run
			words = append(words, word{text: "<(...)"})
		case r.lane && r.arith > 0 && (c == '<' || c == '>'): // a comparison or a shift in ((...)), no redirection
			r.i++
		case c == '<' || c == '>' || c == '&' && r.next(1) == '>':
			r.redirect()
		case c == ';' || c == '&' || c == '|':
			start := r.i
			for r.i < len(r.s) && strings.IndexByte(";&|", r.s[r.i]) >= 0 {
				r.i++
			}
			if r.s[start:r.i] == "&" && r.arith == 0 { // not &&, |&, ;& or ;;&
				r.background = true
			}
			end()
		case c == '(':
			arith := r.next(1) == '('
			if arith {
				r.arith++
			}
			r.i++
			end()
			r.list(')') // a subshell (or an arithmetic command: nothing in it is a harness run)
			if arith {
				r.arith--
			}
		case c == ')':
			r.i++
			end()
		default:
			w := r.word(term)
			if isDigits(w.text) && w.certain && r.i < len(r.s) && (r.s[r.i] == '<' || r.s[r.i] == '>') {
				continue // an IO number: the redirection follows
			}
			words = append(words, w)
		}
	}
}

// next is the byte k past the current one, 0 past the end.
func (r *reader) next(k int) byte {
	if r.i+k < len(r.s) {
		return r.s[r.i+k]
	}
	return 0
}

// redirect consumes a redirection and its target; a here-document's delimiter is noted, its body skipped at the
// next newline.
func (r *reader) redirect() {
	start := r.i
	for r.i < len(r.s) && strings.IndexByte("<>&|-", r.s[r.i]) >= 0 && r.i-start < 3 {
		r.i++
	}
	op := r.s[start:r.i]
	if strings.HasSuffix(op, "&-") { // `>&-`, `2<&-`: a close, its `-` the target
		return
	}
	for r.i < len(r.s) && (r.s[r.i] == ' ' || r.s[r.i] == '\t') {
		r.i++
	}
	if r.i >= len(r.s) || strings.IndexByte("\n;&|()<>", r.s[r.i]) >= 0 {
		return
	}
	target := r.word(0)
	if strings.HasPrefix(op, "<<") && !strings.HasPrefix(op, "<<<") {
		r.pending = append(r.pending, heredoc{delimiter: target.text, tabs: strings.HasPrefix(op, "<<-")})
	}
}

// bodies skips the pending here-documents' bodies, which start after the newline just read.
func (r *reader) bodies() {
	for _, doc := range r.pending {
		for r.i < len(r.s) {
			end := strings.IndexByte(r.s[r.i:], '\n')
			line := r.s[r.i:]
			if end >= 0 {
				line = r.s[r.i : r.i+end]
				r.i += end + 1
			} else {
				r.i = len(r.s)
			}
			if doc.tabs {
				line = strings.TrimLeft(line, "\t")
			}
			if line == doc.delimiter {
				break
			}
		}
	}
	r.pending = nil
}

// word reads one word up to an unquoted blank, newline, operator, parenthesis, redirection or term.
func (r *reader) word(term byte) word {
	var b strings.Builder
	certain := true
	for r.i < len(r.s) {
		c := r.s[r.i]
		switch {
		case strings.IndexByte(" \t\r\n;&|()<>", c) >= 0 || term != 0 && c == term:
			return finish(b.String(), certain)
		case c == '\\':
			if r.next(1) != '\n' && r.i+1 < len(r.s) {
				b.WriteByte(r.s[r.i+1])
			}
			r.i = min(r.i+2, len(r.s))
		case c == '\'':
			end := strings.IndexByte(r.s[r.i+1:], '\'')
			if end < 0 {
				b.WriteString(r.s[r.i+1:])
				r.i, certain = len(r.s), false
				continue
			}
			b.WriteString(r.s[r.i+1 : r.i+1+end])
			r.i += end + 2
		case c == '"':
			r.i++
			if !r.dquote(&b) {
				certain = false
			}
		case c == '$':
			r.dollar(&b)
			certain = false
		case c == '`':
			r.backtick(&b)
			certain = false
		case strings.IndexByte("*?[]{}", c) >= 0:
			b.WriteByte(c)
			r.i++
			certain = false
		default:
			b.WriteByte(c)
			r.i++
		}
	}
	return finish(b.String(), certain)
}

// finish is a word; a lone `{` or `}` (a group's reserved word) stays certain.
func finish(text string, certain bool) word {
	return word{text: text, certain: certain || text == "{" || text == "}"}
}

// dquote reads a double-quoted string's rest into b, past its closing quote; whether it held no expansion and ended.
func (r *reader) dquote(b *strings.Builder) bool {
	certain := true
	for r.i < len(r.s) {
		c := r.s[r.i]
		switch {
		case c == '"':
			r.i++
			return certain
		case c == '\\':
			switch next := r.next(1); next {
			case '\n':
			case '$', '`', '"', '\\':
				b.WriteByte(next)
			default:
				b.WriteByte(c)
				b.WriteByte(next)
			}
			r.i = min(r.i+2, len(r.s))
		case c == '$':
			r.dollar(b)
			certain = false
		case c == '`':
			r.backtick(b)
			certain = false
		default:
			b.WriteByte(c)
			r.i++
		}
	}
	return false
}

// dollar reads an expansion at `$` into b as written: a command substitution's commands are read as well.
func (r *reader) dollar(b *strings.Builder) {
	start := r.i
	switch next := r.next(1); {
	case next == '(' && r.next(2) == '(':
		r.i += 3
		r.skipBalanced('(', ')', 2)
	case next == '(':
		r.i += 2
		r.list(')')
	case next == '{':
		r.i += 2
		r.skipBalanced('{', '}', 1)
	case next == '\'':
		r.i += 2
		for r.i < len(r.s) && r.s[r.i] != '\'' {
			if r.s[r.i] == '\\' {
				r.i++
			}
			r.i++
		}
		r.i++
	case next == '"':
		r.i += 2
		var ignored strings.Builder
		r.dquote(&ignored)
	case next == '_' || 'a' <= next && next <= 'z' || 'A' <= next && next <= 'Z':
		r.i++
		for r.i < len(r.s) && (r.s[r.i] == '_' || plainName(r.s[r.i])) {
			r.i++
		}
	case next != 0 && strings.IndexByte("0123456789@*#?$!-", next) >= 0:
		r.i += 2
	default:
		r.i++
	}
	if r.i > len(r.s) {
		r.i = len(r.s)
	}
	b.WriteString(r.s[start:r.i])
}

// backtick reads a backquoted command substitution into b as written, its commands read as well.
func (r *reader) backtick(b *strings.Builder) {
	start := r.i
	r.i++
	r.list('`')
	b.WriteString(r.s[start:min(r.i, len(r.s))])
}

// skipBalanced moves past the close that balances depth opens already read (quotes not followed).
func (r *reader) skipBalanced(open, close byte, depth int) {
	for r.i < len(r.s) && depth > 0 {
		switch r.s[r.i] {
		case open:
			depth++
		case close:
			depth--
		}
		r.i++
	}
}

func plainName(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9'
}

func isDigits(text string) bool {
	for i := 0; i < len(text); i++ {
		if text[i] < '0' || text[i] > '9' {
			return false
		}
	}
	return text != ""
}

// reserved are the words that may precede a command in its own simple command.
var reserved = map[string]bool{"!": true, "{": true, "then": true, "do": true, "else": true, "elif": true, "if": true,
	"while": true, "until": true}

// shells are the shells whose -c string is read as a command.
var shells = map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true}

// run is the harness run one simple command makes non-interactively, through its wrappers; "" for none.
func run(words []word, depth int) string { return walk(words, depth, false, headless, harness) }

// walk follows one simple command through its wrappers (assignments, reserved words, env, command, exec, nohup, nice,
// time, timeout, lane-heavy, loomux-job run, loomux-service start) to its command: a shell's -c string goes to nested,
// any other command to leaf, whose answer it returns; "" where it reads no command with certainty. lane is the lane
// check's stricter reading of a shell's options (shellString).
func walk(words []word, depth int, lane bool, nested func(string, int) string, leaf func(string, []word) string) string {
	for len(words) > 0 {
		for len(words) > 0 && (assignment.MatchString(words[0].text) || words[0].certain && reserved[words[0].text]) {
			words = words[1:]
		}
		if len(words) == 0 || !words[0].certain {
			return ""
		}
		name, args := filepath.Base(words[0].text), words[1:]
		switch {
		case name == "env":
			words = afterEnv(args)
		case name == "command":
			words = afterOptions(args, nil, "-p") // -v, -V (a lookup, nothing runs) are unknown: nil
		case name == "exec":
			words = afterOptions(args, map[string]bool{"-a": true}, "-c", "-l", "-cl", "-lc")
		case name == "nohup":
			words = afterOptions(args, nil)
		case name == "nice":
			words = afterOptions(args, map[string]bool{"-n": true, "--adjustment": true}, "")
		case name == "time":
			words = afterOptions(args, map[string]bool{"-o": true}, "-p", "-l", "-h", "-a", "-v")
		case name == "timeout" || name == "gtimeout": // gtimeout: coreutils' on macOS (Homebrew)
			words = afterOptions(args, map[string]bool{"-s": true, "-k": true, "--signal": true, "--kill-after": true},
				"--foreground", "--preserve-status", "-v", "--verbose", "-f", "-p")
			if len(words) > 0 {
				words = words[1:] // the duration
			}
		case name == "lane-heavy":
			if len(args) > 0 && (args[0].text == "status" || args[0].text == "doctor") {
				return ""
			}
			words = afterOptions(args, map[string]bool{"--wait-min": true})
		case name == "loomux-job" || name == "loomux-service":
			if len(args) == 0 || args[0].text != map[string]string{"loomux-job": "run", "loomux-service": "start"}[name] {
				return ""
			}
			words = afterDashes(args)
		case shells[name]:
			return shellString(args, depth, lane, nested)
		default:
			return leaf(name, args)
		}
	}
	return ""
}

// afterDashes is the words after the first `--` (none without one).
func afterDashes(args []word) []word {
	for k, arg := range args {
		if arg.text == "--" {
			return args[k+1:]
		}
	}
	return nil
}

// afterOptions is args past a wrapper's options: valued ones (`-x V`, `--long V`, `--long=V`, `-xV` for a short one),
// the flags given (a "" flag: any `-N` count), and an ending `--`; nil at an uncertain or unknown option.
func afterOptions(args []word, valued map[string]bool, flags ...string) []word {
	for len(args) > 0 {
		arg := args[0]
		if !arg.certain {
			return nil
		}
		text := arg.text
		switch {
		case text == "--":
			return args[1:]
		case !strings.HasPrefix(text, "-") || text == "-":
			return args
		case valued[text]:
			if len(args) < 2 {
				return nil
			}
			args = args[2:]
			continue
		}
		name, _, attached := strings.Cut(text, "=")
		switch {
		case attached && valued[name], len(text) > 2 && text[1] != '-' && valued[text[:2]]:
		case contains(flags, text), contains(flags, "") && isDigits(text[1:]):
		default:
			return nil
		}
		args = args[1:]
	}
	return nil
}

func contains(items []string, text string) bool {
	for _, item := range items {
		if item == text {
			return true
		}
	}
	return false
}

// afterEnv is env's command words past its options and assignments (-i, -, -u NAME, -C DIR, -P PATH, -S STRING split
// on blanks, --); nil at an option it does not know.
func afterEnv(args []word) []word {
	for len(args) > 0 {
		arg := args[0]
		if assignment.MatchString(arg.text) { // its value is no command word, expanded or not (as run's)
			args = args[1:]
			continue
		}
		if !arg.certain {
			return nil
		}
		switch text := arg.text; {
		case text == "-" || text == "--":
			return args[1:]
		case !strings.HasPrefix(text, "-"):
			return args
		case text == "-i" || text == "--ignore-environment" || text == "-v":
			args = args[1:]
		case text == "-u" || text == "--unset" || text == "-C" || text == "--chdir" || text == "-P":
			if len(args) < 2 {
				return nil
			}
			args = args[2:]
		case strings.HasPrefix(text, "--unset=") || strings.HasPrefix(text, "--chdir=") ||
			len(text) > 2 && (text[1] == 'u' || text[1] == 'C' || text[1] == 'P'):
			args = args[1:]
		case text == "-S" || text == "--split-string" || strings.HasPrefix(text, "--split-string=") ||
			strings.HasPrefix(text, "-S"):
			value, rest := strings.TrimPrefix(strings.TrimPrefix(text, "--split-string="), "-S"), args[1:]
			if text == "-S" || text == "--split-string" {
				if len(rest) == 0 || !rest[0].certain {
					return nil
				}
				value, rest = rest[0].text, rest[1:]
			}
			var split []word
			for _, field := range strings.Fields(value) {
				split = append(split, word{text: field, certain: true})
			}
			args = append(split, rest...)
		default:
			return nil
		}
	}
	return nil
}

// shellString is what nested answers for a shell's -c string (`sh -c`, `bash -lc`, `zsh -o x -c`): the first operand
// after options whose short cluster holds a c; "" without one. In the lane check's reading (lane), a short cluster
// holding o or O (`-euo pipefail`, `-eo`) takes the next word as its option's name, as the shell does.
func shellString(args []word, depth int, lane bool, nested func(string, int) string) string {
	command := false
	for k := 0; k < len(args); k++ {
		text := args[k].text
		switch {
		case text == "-o" || text == "+o" || text == "-O" || text == "+O":
			k++
		case text == "--":
			if command && k+1 < len(args) {
				return nested(args[k+1].text, depth+1)
			}
			return ""
		case len(text) > 1 && (text[0] == '-' || text[0] == '+') && !strings.HasPrefix(text, "--"):
			if strings.IndexByte(text[1:], 'c') >= 0 {
				command = true
			}
			if lane { // each o or O of the cluster takes the next word: `-euo pipefail -c`, `-euoc pipefail '...'`
				k += strings.Count(text[1:], "o") + strings.Count(text[1:], "O")
			}
		case strings.HasPrefix(text, "--"):
		default:
			if command {
				return nested(text, depth+1)
			}
			return ""
		}
	}
	return ""
}

// helpFlags ask a harness for its help or version, whatever else the line holds.
var helpFlags = map[string]bool{"-h": true, "--help": true, "-help": true, "-v": true, "-V": true, "--version": true,
	"-version": true}

// subcommands are each harness's own subcommands (their --help), read as the first word after the harness name;
// their arguments select no print mode.
var subcommands = map[string]map[string]bool{
	"claude": set("accept-program agents attach auth auto-mode doctor gateway import install logs mcp plugin plugins " +
		"purge respawn rm setup-token stop kill ultrareview update upgrade help"),
	"agy": set("acp agent agents changelog conversations help install login logout mcp mic-serve models plugin " +
		"plugins remote-control update usage"),
	"pi": set("install remove uninstall update list config auth mcp"),
}

func set(words string) map[string]bool {
	out := map[string]bool{}
	for _, item := range strings.Fields(words) {
		out[item] = true
	}
	return out
}

// codexValued are codex's global options that take a value (codex --help).
var codexValued = set("-c --config --enable --disable --remote --remote-auth-token-env --env -i --image -m --model " +
	"--local-provider -p --profile -s --sandbox -C --cd --add-dir -a --ask-for-approval")

// printFlag matches agy's Go-style print flags: -p, -print, -prompt with one or two dashes, and their =value forms.
var printFlag = regexp.MustCompile(`^--?(p|print|prompt)(=.*)?$`)

// claudeCluster matches claude's -p in a cluster of its boolean short flags (-cp, -pc).
var claudeCluster = regexp.MustCompile(`^-c*pc*$`)

// harness is the non-interactive run of the named harness args make, "" for none (help, version, a subcommand, an
// interactive start, or an option or subcommand word not read with certainty).
func harness(name string, args []word) string {
	var options []word
	for _, arg := range args {
		if arg.text == "--" {
			break
		}
		if arg.certain && helpFlags[arg.text] {
			return ""
		}
		options = append(options, arg)
	}
	switch name {
	case "codex":
		for k := 0; k < len(options); k++ {
			arg := options[k]
			if !arg.certain {
				return ""
			}
			if strings.HasPrefix(arg.text, "-") {
				if codexValued[arg.text] {
					k++
				}
				continue
			}
			if arg.text == "exec" || arg.text == "e" || arg.text == "review" {
				return "codex " + arg.text
			}
			return ""
		}
	case "claude", "agy", "pi":
		for k, arg := range options {
			if !arg.certain {
				continue
			}
			if k == 0 && subcommands[name][arg.text] { // only in the subcommand position: never an option's value
				return ""
			}
			switch {
			case name == "claude" && (arg.text == "-p" || arg.text == "--print" || arg.text == "--bg" ||
				arg.text == "--background" || claudeCluster.MatchString(arg.text)):
				return "claude " + arg.text
			case name == "agy" && printFlag.MatchString(arg.text) && !strings.HasSuffix(arg.text, "=false"):
				return "agy " + arg.text
			case name == "pi" && (arg.text == "-p" || arg.text == "--print"):
				return "pi " + arg.text
			case name == "pi" && arg.text == "--mode" && k+1 < len(options) && options[k+1].certain &&
				(options[k+1].text == "json" || options[k+1].text == "rpc"):
				return "pi --mode " + options[k+1].text
			case name == "pi" && (arg.text == "--mode=json" || arg.text == "--mode=rpc"):
				return "pi " + arg.text
			}
		}
	}
	return ""
}
