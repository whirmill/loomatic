package bgguard

// The lane check (#478, owner decision 2026-12-24): inside a delegated lane a shell command is refused when it
// backgrounds with `&`, or runs a destructive git form its lane record does not grant (shared.GitForms: git reset
// --hard; git checkout -- / -f / ., git restore of the worktree, git switch -f / --discard-changes; git clean -f; git
// stash drop / clear; git branch -D; git push --force / --force-with-lease / -f / +refspec / --mirror). The grant is the
// lane record's shared.GitGrantKey list, which `lane brief --git-grant` writes; the check fails closed: no lane name,
// no readable record, a record of another generation or one without the key grants nothing.
//
// It reads commands with the headless check's lenient reader (its simple commands, the nested ones included; here-
// document bodies skipped as data) and its wrappers (walk), plus `eval`. A word holding an expansion is read as
// written, so `git push $FLAGS` or a git the shell assembles is not seen: friction against mistakes, never a security
// boundary (docs/principles.md, principle 2). A root session (no lane marker) is never judged by it.

import (
	"fmt"
	"slices"
	"strings"

	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// LaneBackgroundReason is the lane check's deny message for a backgrounding `&`, one line; no grant allows it.
const LaneBackgroundReason = "In a lane, never background a command with `&` (it has no owner, pane or log): launch " +
	"long work with `loomux-job run <name> -- <command>` and servers or watchers with `loomux-service start`, then " +
	"wait on them with your harness's wait (`loomux-job wait <name>`)."

// gitFormWords are each form's commands, as a refusal names them.
var gitFormWords = map[string]string{
	shared.GitResetHard:    "`git reset --hard`",
	shared.GitDiscard:      "`git checkout --|-f|.`, `git restore` of the worktree or `git switch -f|--discard-changes`",
	shared.GitClean:        "`git clean -f`",
	shared.GitStashDrop:    "`git stash drop|clear`",
	shared.GitBranchDelete: "`git branch -D` (`--delete --force`)",
	shared.GitForcePush:    "`git push --force|--force-with-lease|-f|--mirror` or a `+refspec`",
}

// InLane is whether env marks a delegated lane by its variables alone (LOOMATIC_LANE, a lane marker, a pre-rename
// DOTFILES_LANE*); no record is read, so a root session's check costs nothing more.
func InLane(env shared.Env) bool {
	if shared.InLaneEnv(env) {
		return true
	}
	for _, key := range shared.LaneMarkers {
		if env.Get(key) != "" {
			return true
		}
	}
	return false
}

// laneScan is what one command holds for the lane check.
type laneScan struct {
	forms      []string // the destructive git forms, each once, in GitForms order
	background bool     // a backgrounding `&`
	deep       bool     // nesting past maxDepth, not read
}

// LaneForms is the destructive git forms command runs (GitForms order), whether it backgrounds with `&`, and whether
// it nests too deeply to read.
func LaneForms(command string) (forms []string, background, deep bool) {
	s := &laneScan{}
	s.read(command, 0)
	for _, form := range shared.GitForms {
		if slices.Contains(s.forms, form) {
			forms = append(forms, form)
		}
	}
	return forms, s.background, s.deep
}

func (s *laneScan) read(command string, depth int) {
	if depth > maxDepth {
		s.deep = true
		return
	}
	r := &reader{s: command, depth: depth, lane: true}
	r.list(0)
	s.background = s.background || r.background
	s.deep = s.deep || r.deep
	for _, words := range r.commands {
		s.command(words, depth)
	}
}

// command reads one simple command through its wrappers (walk, then eval and xargs).
func (s *laneScan) command(words []word, depth int) {
	if depth > maxDepth {
		s.deep = true
		return
	}
	nested := func(text string, depth int) string { s.read(text, depth); return "" }
	walk(words, depth, true, nested, func(name string, args []word) string {
		switch name {
		case "git":
			s.forms = append(s.forms, gitForms(args)...)
		case "eval":
			if len(args) > 0 && args[0].text == "--" {
				args = args[1:]
			}
			var parts []string
			for _, arg := range args {
				parts = append(parts, arg.text)
			}
			s.read(strings.Join(parts, " "), depth+1)
		case "xargs":
			s.command(afterXargs(args), depth+1)
		}
		return ""
	})
}

// xargsValued are xargs's options that take the next word (GNU and BSD): its command follows its options. GNU's
// optional-value -i, -l, -e, --replace, --max-lines and --eof take a value only attached (-i{}, --replace={}), so a
// bare one is a flag and the next word is the command (#478 review round 2).
var xargsValued = set("-I -L -n -P -s -d -E -a -J -R -S --max-args --max-procs --max-chars --delimiter " +
	"--arg-file --process-slot-var")

// afterXargs is xargs's command words past its options (`-x V`, `-xV`, `--long=V`, flags, an ending `--`).
func afterXargs(args []word) []word {
	for len(args) > 0 {
		text := args[0].text
		switch {
		case text == "--":
			return args[1:]
		case !strings.HasPrefix(text, "-") || text == "-":
			return args
		case xargsValued[text]:
			if len(args) < 2 {
				return nil
			}
			args = args[2:]
		default: // a flag, an attached value (-I{}, -n1, --max-args=1)
			args = args[1:]
		}
	}
	return nil
}

// gitValued are git's global options that take the next word as their value (git --help).
var gitValued = set("-C -c --git-dir --work-tree --namespace --config-env --super-prefix --attr-source")

// gitForms is the destructive forms one git command runs; args follow the git word.
func gitForms(args []word) []string {
	k := 0
	for k < len(args) && strings.HasPrefix(args[k].text, "-") {
		if gitValued[args[k].text] {
			k++
		}
		k++
	}
	if k >= len(args) {
		return nil
	}
	sub := args[k].text
	var options, operands []string
	dashes := false
	for _, arg := range args[k+1:] {
		switch text := arg.text; {
		case dashes:
			operands = append(operands, text)
		case text == "--":
			dashes = true
		case len(text) > 1 && text[0] == '-':
			if text == "-h" || text == "--help" {
				return nil
			}
			options = append(options, text)
		default:
			operands = append(operands, text)
		}
	}
	has := func(long string, short byte, valued string) bool {
		for _, option := range options {
			if long != "" && longOption(option, long) || short != 0 && shortOption(option, short, valued) {
				return true
			}
		}
		return false
	}
	var forms []string
	switch sub {
	case "reset":
		if has("--hard", 0, "") {
			forms = append(forms, shared.GitResetHard)
		}
	case "checkout":
		// A new branch's name and start point are its operands (-b, -B, --orphan); otherwise two operands are always
		// <tree-ish> <pathspec>..., which overwrite the worktree.
		creates := has("", 'b', "t") || has("", 'B', "t") || has("--orphan", 0, "")
		whole := slices.ContainsFunc(operands, func(operand string) bool {
			return operand == "." || operand == "./" || operand == ":/"
		})
		if dashes || whole || len(operands) >= 2 && !creates || has("--force", 'f', "bBt") ||
			has("--pathspec-from-file", 0, "") || has("--ours", '2', "bBt") || has("--theirs", '3', "bBt") {
			forms = append(forms, shared.GitDiscard)
		}
	case "restore":
		if !has("--staged", 'S', "s") || has("--worktree", 'W', "s") {
			forms = append(forms, shared.GitDiscard)
		}
	case "switch":
		if has("--force", 'f', "cC") || has("--discard-changes", 0, "") {
			forms = append(forms, shared.GitDiscard)
		}
	case "clean":
		if has("--force", 'f', "e") && !has("--dry-run", 'n', "e") {
			forms = append(forms, shared.GitClean)
		}
	case "stash":
		if len(operands) > 0 && (operands[0] == "drop" || operands[0] == "clear") {
			forms = append(forms, shared.GitStashDrop)
		}
	case "branch":
		if has("", 'D', "u") || has("--delete", 'd', "u") && has("--force", 'f', "u") {
			forms = append(forms, shared.GitBranchDelete)
		}
	case "push":
		force := has("--force", 'f', "o") || has("--force-with-lease", 0, "") || has("--mirror", 0, "")
		for _, operand := range operands {
			force = force || strings.HasPrefix(operand, "+")
		}
		if force {
			forms = append(forms, shared.GitForcePush)
		}
	}
	return forms
}

// longOption is whether option is long, as git's parse-options reads one: its name (before `=`), at least `--` and one
// letter, a prefix of long (an ambiguous prefix git refuses counts too: refusing it costs nothing).
func longOption(option, long string) bool {
	name, _, _ := strings.Cut(option, "=")
	return strings.HasPrefix(name, "--") && len(name) >= 3 && strings.HasPrefix(long, name)
}

// shortOption is whether option is a short cluster holding letter before any of the valued letters (whose value is
// the cluster's rest).
func shortOption(option string, letter byte, valued string) bool {
	if len(option) < 2 || option[0] != '-' || option[1] == '-' {
		return false
	}
	for i := 1; i < len(option); i++ {
		if option[i] == letter {
			return true
		}
		if strings.IndexByte(valued, option[i]) >= 0 {
			return false
		}
	}
	return false
}

// LaneReason is the lane check's deny reason for command in the lane env marks, "" to allow it: a backgrounding `&`,
// nesting too deep to read, or a destructive git form the lane's record does not grant.
func LaneReason(command string, env shared.Env) string {
	forms, background, deep := LaneForms(command)
	switch {
	case background:
		return LaneBackgroundReason
	case deep:
		return "In a lane, this command nests too deeply for the lane guard to read; write it flat."
	case len(forms) == 0:
		return ""
	}
	name := shared.LaneVarValue("", env)
	granted, problem := laneGrant(name, env)
	var missing, words []string
	for _, form := range forms {
		if !slices.Contains(granted, form) {
			missing = append(missing, form)
			words = append(words, gitFormWords[form])
		}
	}
	if len(missing) == 0 {
		return ""
	}
	if name == "" {
		name = "(unnamed)"
	}
	if problem == "" {
		problem = "its record grants " + orNone(granted)
	}
	return fmt.Sprintf("Lane %s: %s is destructive git, refused in a lane unless its coordinator granted it (%s; "+
		"needed: %s). A lane cannot grant itself: do without it, or ask your coordinator for the grant in your result "+
		"file or a question checkpoint.", name, strings.Join(words, " and "), problem, strings.Join(missing, ", "))
}

func orNone(items []string) string {
	if len(items) == 0 {
		return "none"
	}
	return strings.Join(items, ", ")
}

// laneGrant is the forms the lane's record grants, and why it grants none when it cannot be read: no lane name, no
// record, a record whose generation is not LOOMATIC_LANE_GENERATION (either missing included), no grant list (a lane
// briefed before #478) or a malformed one.
func laneGrant(name string, env shared.Env) ([]string, string) {
	if name == "" || !shared.LaneDirName.MatchString(name) {
		return nil, "no lane name to read its record by"
	}
	record := shared.ReadJSON(shared.LaneFile(name, ".lane", env))
	if record == nil {
		return nil, "no readable lane record"
	}
	// Both sides must name the same generation: a record or an environment without one binds nothing.
	generation := shared.LaneVarValue("_GENERATION", env)
	if recorded, ok := record.Value("generation").(string); !ok || recorded == "" || recorded != generation {
		return nil, "the lane record is not this lane's generation"
	}
	value, ok := record.Get(shared.GitGrantKey)
	if !ok {
		return nil, "its record has no grant"
	}
	items, ok := value.([]any)
	if !ok {
		return nil, "its record's grant is malformed"
	}
	var granted []string
	for _, item := range items {
		text, ok := item.(string)
		if !ok {
			return nil, "its record's grant is malformed"
		}
		granted = append(granted, text)
	}
	return granted, ""
}
