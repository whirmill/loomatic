// Package hconfig holds the helpers shared by the harness installers (Claude Code, Antigravity, Engram, Worktrunk,
// orchestration, Pi): the Python's harness_config.py. A planned file write and the filter keeping the pending ones,
// the JSON object reader, writer and hook-group merge, the one JSON hook-file step, the contract and skills a harness
// installs as exact files, the interpreter link of earlier installs (HookPython), the earlier forms of a managed
// hook's cleanup (DropHookMatching) and safe target checks.
package hconfig

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/whirmill/loomatic/tools/installer/internal/contracts"
	"github.com/whirmill/loomatic/tools/installer/internal/harness"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/skills"
)

const (
	// Loomux is the loomux binary (mux component, tools/loomux/cmd/loomux): its entries run the lane session hook
	// (`--as=lane-session`) and the root notifier (`--as=loomux-notify`). The lane session hook records a Codex or agy
	// lane's own session, for `lane start --resume` by hand; its hook commands return at once outside a lane or when
	// it is not installed (nothing runs: never a missing file, never the former Python hook, #311 cutover).
	// LaneSession is that former Python hook, named only to recognize an earlier sync's hook lines (replaced).
	Loomux      = ".local/bin/loomux"
	LaneSession = ".local/lib/mux/lane_session.py"
	// AgyPass is Antigravity's neutral PreToolUse answer: `ask` hands the call to the normal permission flow.
	AgyPass = `{"decision":"ask"}`
	// LaneSet is the one lane marker every managed hook command tests (shell): non-empty inside a lane.
	LaneSet = "${LOOMATIC_LANE:-}"
	// LaneReportsTo is whom a lane answers to (shell): "user" only in an owner-facing coordinator lane (#490).
	LaneReportsTo = "${LOOMATIC_LANE_REPORTS_TO:-}"
	// LaneNotify is whom a lane's questions go to (shell): "owner" only in an advisor lane (#545), which answers to
	// its coordinator yet talks to the owner in its own pane.
	LaneNotify = "${LOOMATIC_LANE_NOTIFY:-}"
	// HookPython is the interpreter link earlier installs recorded for the managed hooks (the managed CPython, retired
	// in #311: no install records it, and no hook runs it since the cutover; a home keeps the one it has,
	// docs/cleanup.md). Named only to recognize an earlier sync's hook lines.
	HookPython = ".local/lib/loomatic/python3"
	// Notifier is the former Python root notifier, named only to recognize an earlier sync's hook lines (no hook runs
	// it since the #311 cutover); NotifyConfig the gate on loomux's notify.toml (the former ~/.config/mux one, read
	// until v0.2.0, #310's compatibility release, is not).
	Notifier     = ".local/lib/mux/mux_notify.py"
	NotifyOn     = `^[[:space:]]*enabled[[:space:]]*=[[:space:]]*true`
	NotifyConfig = `{ c="${XDG_CONFIG_HOME:-$HOME/.config}/loomux/notify.toml"; grep -qE '` + NotifyOn + `' "$c"; }`
)

// MinPython is the oldest Python the hooks of earlier installs ran on (tomllib; the frozen HookPythonMissing line).
var MinPython = [2]int{3, 11}

// Write is a planned file write.
type Write struct {
	Path    string
	Content []byte
	Mode    os.FileMode
}

// HookPythonMissing is the one line the hooks of earlier installs printed when the recorded interpreter was unusable
// (frozen: the earlier forms a sync replaces, DropHookMatching; no current hook prints it).
func HookPythonMissing(home string) string {
	version := fmt.Sprintf("%d.%d+", MinPython[0], MinPython[1])
	link := filepath.Join(home, HookPython)
	return fmt.Sprintf("Loomatic: no Python %s recorded at %s (the interpreter of the managed hooks): rerun "+
		"python3 installer/sync.py install --yes --skip-dependency-install from the Loomatic checkout with "+
		"Python %s to record it, or restore the link alone: mkdir -p %s && ln -sfn "+
		"<absolute path of a Python %s> %s", version, link, version, filepath.Dir(link), version, link)
}

// LookPath is shutil.which over a PATH value.
func LookPath(name, path string) string {
	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			dir = "."
		}
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate
		}
	}
	return ""
}

func isLink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

func lexists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// parts is the components of path below home.
func parts(path, home string) []string {
	relative, err := filepath.Rel(home, path)
	if err != nil || relative == "." {
		return nil
	}
	return strings.Split(relative, string(filepath.Separator))
}

// HookPythonRefusal is the shell answer of a hook without its interpreter: HookPythonMissing on stderr, exit 2.
func HookPythonRefusal(home string) string {
	return "printf '%s\\n' '" + HookPythonMissing(home) + "' >&2; exit 2"
}

// HookPythonUsable is the shell test that <home>/HookPython is an executable file.
func HookPythonUsable(home string) string {
	link := filepath.Join(home, HookPython)
	return "[ -f '" + link + "' ] && [ -x '" + link + "' ]"
}

// HookPythonCheck is shell: when <home>/HookPython is not usable, run onMissing.
func HookPythonCheck(home, onMissing string) string {
	return HookPythonUsable(home) + " || { " + onMissing + "; }"
}

// LaneSessionCommand is the lane session hook's command (codex: SessionStart, agy: PreInvocation).
func LaneSessionCommand(home, kind string) (string, error) {
	paths, err := quotedPaths(home, Loomux)
	if err != nil {
		return "", err
	}
	loomux := paths[0]
	goHook := executable(loomux)
	lane := `[ -n "` + LaneSet + `" ]`
	if kind == "agy" {
		return "if " + lane + " && " + goHook + "; then '" + loomux + "' --as=lane-session agy 2>/dev/null || " +
			"printf '%s\\n' '{}'; else printf '%s\\n' '{}'; fi", nil
	}
	return lane + " || exit 0; if " + goHook + "; then '" + loomux + "' --as=lane-session " + kind +
		"; fi >/dev/null 2>&1; exit 0", nil
}

// executable is the shell test that path (single-quoted) is an executable file.
func executable(path string) string { return "[ -f '" + path + "' ] && [ -x '" + path + "' ]" }

// quotedPaths is the absolute paths under home a hook command single-quotes; an error when one cannot be quoted.
func quotedPaths(home string, relative ...string) ([]string, error) {
	var out []string
	for _, item := range relative {
		path := filepath.Join(home, item)
		if strings.Contains(path, "'") {
			return nil, errors.New("Home path cannot be quoted safely for the hook command")
		}
		out = append(out, path)
	}
	return out, nil
}

// Hooks is managed hook groups: event -> one matcher group (an *Object with hooks) or a list of them ([]any of
// *Object, several matchers on one event), in order. A managed group is known by its first hook's command.
type Hooks = *py.Object

// Groups is the matcher groups of one managed event (Hooks' value).
func Groups(value any) []*py.Object {
	if group, ok := value.(*py.Object); ok {
		return []*py.Object{group}
	}
	var out []*py.Object
	for _, item := range py.Iter(value) {
		out = append(out, item.(*py.Object))
	}
	return out
}

func hook(command string) *py.Object {
	return py.NewObject("type", "command", "command", command, "timeout", int64(10))
}

// LaneSessionHooks is Codex's lane session group: SessionStart, no matcher.
func LaneSessionHooks(home string) (Hooks, error) {
	command, err := LaneSessionCommand(home, "codex")
	if err != nil {
		return nil, err
	}
	return py.NewObject("SessionStart", py.NewObject("hooks", []any{hook(command)})), nil
}

// CodexLaneHooks is Codex's lane groups: the lane session hook (SessionStart, LaneSessionHooks) and the lane guard
// (PreToolUse, LaneGuardCommand, #478), with no matcher: loomux judges only a shell tool's command, by its tool_name,
// so a Codex that names its shell tool otherwise is still guarded. Outside a lane it returns at once.
func CodexLaneHooks(home string) (Hooks, error) {
	session, err := LaneSessionHooks(home)
	if err != nil {
		return nil, err
	}
	guard, err := LaneGuardCommand(home, "codex")
	if err != nil {
		return nil, err
	}
	return py.NewObject("SessionStart", session.Value("SessionStart"),
		"PreToolUse", py.NewObject("hooks", []any{hook(guard)})), nil
}

// NotifyGate is the shell test a notify hook passes before it runs the notifier: a root session, an owner-facing lane
// (#490) or an advisor lane (#545; the notifier checks the lane's record), the loomux binary installed, on.
func NotifyGate(loomux string) string {
	return `{ [ -z "` + LaneSet + `" ] || [ "` + LaneReportsTo + `" = user ] || [ "` + LaneNotify + `" = owner ]; } && ` +
		executable(loomux) + ` && ` + NotifyConfig + " 2>/dev/null"
}

// NotifyCommand is the root notifier's hook command for one harness: the loomux binary's notifier, else nothing.
func NotifyCommand(home, kind string) (string, error) {
	paths, err := quotedPaths(home, Loomux)
	if err != nil {
		return "", err
	}
	loomux := paths[0]
	run := "'" + loomux + "' --as=loomux-notify hook " + kind + " >/dev/null 2>&1"
	if kind == "agy" {
		return "if " + NotifyGate(loomux) + "; then " + run + "; fi; printf '%s\\n' '" + AgyPass + "'", nil
	}
	return NotifyGate(loomux) + " || exit 0; " + run + "; exit 0", nil
}

// NotifyHooks is Claude Code's root notifier groups: PreToolUse on AskUserQuestion and Notification on
// permission_prompt, each a group of its own.
func NotifyHooks(home string) (Hooks, error) {
	command, err := NotifyCommand(home, "claude")
	if err != nil {
		return nil, err
	}
	return py.NewObject(
		"PreToolUse", py.NewObject("matcher", "^AskUserQuestion$", "hooks", []any{hook(command)}),
		"Notification", py.NewObject("matcher", "permission_prompt", "hooks", []any{hook(command)})), nil
}

// guardHarnesses are the harness names whose mention as a word makes the guard's prefilter spawn loomux for a
// foreground call too (#370): after a character that is no letter, digit, `_`, `.` or `-` (or after a JSON `\n` or
// `\t`), and before a blank, a quote, a backslash (a JSON escape) or a redirection; so a `.claude/` path, a word ending
// in the name (`my-api`, `typescript-claude`) or `claude-tools` spawns nothing.
var guardHarnesses = []string{"codex", "claude", "agy", "pi"}

// guardBefore and guardAfter are the prefilter's word boundaries around a harness name (sh case pattern classes).
const guardBefore, guardAfter = `[!a-zA-Z0-9_.-]`, `[\ \"\'\\\<\>]`

// LaneMarked is the shell test that the hook runs in a delegated lane for the lane guard (#478): any lane variable
// lane start sets (LOOMATIC_LANE, LOOMATIC_LANE_GENERATION); loomux reads them again.
const LaneMarked = `[ -n "${LOOMATIC_LANE:-}${LOOMATIC_LANE_GENERATION:-}" ]`

// laneCandidates are the payloads the lane guard judges in a lane: one naming git or holding an `&` (raw, or as the
// \u0026 escape some JSON encoders write); any other payload runs no form it refuses.
var laneCandidates = []string{`*git*`, `*'&'*`, `*'\u0026'*`}

// laneGuardFault is the lane guard's refusal when its binary is not installed, or ran without answering (it fails
// closed in a lane): why names which.
func laneGuardFault(loomux, why string) string {
	return "In a lane, the lane guard (" + loomux + ") " + why + " and refuses this call: run " +
		"`installer/sync install --yes --components mux` on this machine, or ask your coordinator."
}

// laneDeny is the harness's deny answer for reason, single-quoted for sh: Claude Code's and Codex's PreToolUse JSON,
// or Antigravity's decision.
func laneDeny(kind, reason string) string {
	answer := py.NewObject("hookSpecificOutput", py.NewObject("hookEventName", "PreToolUse",
		"permissionDecision", "deny", "permissionDecisionReason", reason))
	if kind == "agy" {
		answer = py.NewObject("decision", "deny", "reason", reason)
	}
	text, _ := py.Dumps(answer, py.DumpOptions{Compact: true}) // strings only: it cannot fail
	return ShlexQuote(text)
}

// laneGuardPart is the hook command's lane branch for one harness (#478): it reads the payload, returns at once
// (Antigravity: its neutral answer) unless the payload is a lane candidate or matches extra (the root guard's own
// patterns, judged in a lane too), then hands it to `loomux --as=bg-guard [<harness>]` and prints its answer. It fails
// closed: without the binary, or when loomux exits non-zero (it never does on its own: a crash, a signal, a binary
// that cannot run), it denies; for Antigravity, whose hook must always answer, an empty answer is denied too (for
// Claude Code and Codex an empty answer with exit 0 is loomux's allow). It always exits 0 and stays silent on stderr
// when loomux is killed: dash and ash print a job notice ("Killed") on their own stderr for a pipeline killed by a
// signal, so the pipeline runs with the shell's stderr on /dev/null and loomux's own stderr on the original one
// (fd 3); its stdout, the answer, is untouched.
func laneGuardPart(loomux, kind string, extra []string) string {
	pass, argument, answered := "", "", ""
	if kind == "agy" {
		pass = "printf '%s\\n' '" + AgyPass + "'; "
		answered = ` && [ -n "$o" ]`
	}
	if kind != "claude" {
		argument = " " + kind
	}
	return `i=$(cat); case $i in ` + strings.Join(append(append([]string{}, laneCandidates...), extra...), "|") +
		`) ;; *) ` + pass + `exit 0;; esac; if ` + executable(loomux) + `; then o=$({ printf '%s\n' "$i" | '` + loomux +
		`' --as=bg-guard` + argument + ` 2>&3 3>&-; } 3>&2 2>/dev/null)` + answered +
		` && { [ -z "$o" ] || printf '%s\n' "$o"; exit 0; }; ` +
		`printf '%s\n' ` + laneDeny(kind, laneGuardFault(loomux, "gave no answer")) + `; exit 0; fi; ` +
		`printf '%s\n' ` + laneDeny(kind, laneGuardFault(loomux, "is not installed")) + `; exit 0`
}

// LaneGuardCommand is the lane guard's hook command for Codex (PreToolUse) or Antigravity (PreToolUse on
// run_command), #478: outside a lane, or with LOOMUX_BG_GUARD=0, it returns at once (Antigravity: its neutral answer)
// and spawns nothing; in a lane it is laneGuardPart.
func LaneGuardCommand(home, kind string) (string, error) {
	paths, err := quotedPaths(home, Loomux)
	if err != nil {
		return "", err
	}
	if kind != "codex" && kind != "agy" {
		return "", fmt.Errorf("no lane guard hook for %s", kind)
	}
	pass := "exit 0"
	if kind == "agy" {
		pass = "{ printf '%s\\n' '" + AgyPass + "'; exit 0; }"
	}
	return `[ "${LOOMUX_BG_GUARD:-}" != 0 ] && ` + LaneMarked + ` || ` + pass + `; ` + laneGuardPart(paths[0], kind, nil),
		nil
}

// BgGuardCommand is Claude Code's background-launch guard (PreToolUse on Bash, #332, #370): a POSIX sh prefilter
// returns at once, spawning nothing, when LOOMUX_BG_GUARD=0, outside Rex or Herdr (no REX_BLOCK, HERDR_ENV not 1),
// without the loomux binary, or when the payload neither asks for a background run nor names a harness as a word;
// otherwise `loomux --as=bg-guard` judges it on the payload and prints a denial. It always exits 0: a failing guard
// never blocks a call outside a lane. In a lane (LaneMarked) the lane guard's branch runs first (#478,
// laneGuardPart): the payload goes to loomux when it is a lane candidate or one of those, and without the binary
// such a call is denied.
func BgGuardCommand(home string) (string, error) {
	paths, err := quotedPaths(home, Loomux)
	if err != nil {
		return "", err
	}
	loomux := paths[0]
	patterns := []string{`*'"run_in_background"'*true*`}
	for _, name := range guardHarnesses {
		patterns = append(patterns, `*`+guardBefore+name+guardAfter+`*`, `*\\[nt]`+name+guardAfter+`*`)
	}
	return `[ "${LOOMUX_BG_GUARD:-}" != 0 ] || exit 0; if ` + LaneMarked + `; then ` +
		laneGuardPart(loomux, "claude", patterns) + `; fi; ` +
		`{ [ -n "${REX_BLOCK:-}" ] || [ "${HERDR_ENV:-}" = 1 ]; } && ` +
		executable(loomux) + ` || exit 0; i=$(cat); case $i in ` + strings.Join(patterns, "|") +
		`) ;; *) exit 0;; esac; printf '%s\n' "$i" | '` + loomux + `' --as=bg-guard; exit 0`, nil
}

// StopGuardCommand is the turn-end guard (Stop, #556) of a Claude Code without the rewake hooks (LoomuxHooks): a POSIX sh
// gate returns at once, spawning nothing of loomux, outside Rex or Herdr (no REX_BLOCK, HERDR_ENV not 1), without the
// loomux binary, and in a worker or advisor lane (LOOMATIC_LANE set, and its start record not a coordinator lane's:
// `"orchestrate": true`, as `lane start` writes it; loomux checks the record again); otherwise `lane stop-guard
// --claude` reads the payload and blocks the stop once when an open lane of the pane has no wait or watch armed. It always
// exits 0, silent on stderr: a guard that fails, or that Claude Code cancels at the hook's timeout, lets the stop through.
func StopGuardCommand(home string) (string, error) {
	paths, err := quotedPaths(home, Loomux)
	if err != nil {
		return "", err
	}
	return stopGuardGate(paths[0]) + ` || exit 0; '` + paths[0] + `' --as=lane stop-guard --claude 2>/dev/null; exit 0`, nil
}

// RewakeTimeout is the asyncRewake hooks' timeout in seconds: above the 240 min after which `lane rewake` ends by itself,
// so that it, not Claude Code's silent kill, ends the wait.
const RewakeTimeout = 14700

// RewakeCommand is Claude Code's asyncRewake hook (Stop and SessionStart, #588): behind the turn-end guard's gate, `lane
// rewake --claude` waits in the background for the events of the pane's lanes, and its exit 2 wakes the session with what
// it wrote on stderr. The shell becomes loomux (exec): Claude Code kills only the hook's own process at the timeout, and a
// shell above would leave the wait orphaned. Its stderr is the message, so it is never redirected.
func RewakeCommand(home string) (string, error) {
	paths, err := quotedPaths(home, Loomux)
	if err != nil {
		return "", err
	}
	return stopGuardGate(paths[0]) + ` || exit 0; exec '` + paths[0] + `' ` + RewakeArgs, nil
}

// RewakeArgs is how the hooks run it; loomux finds its installed hook by these words (lane's rewakeHook).
const RewakeArgs = "--as=lane rewake --claude"

// RewakeAfterLaneCommand is RewakeCommand for PostToolUse on the shell tool (#589): the wait starts within the turn that
// started or sent to a lane, which may go on for long. The hook sees every shell call, so sh itself drops the others: the
// payload names neither command, and no loomux starts. (In loomux that filter would cost a process per call.) A payload
// that only quotes one starts a wait that ends at once, or that the turn's end would start. The payload is read by then,
// so `lane rewake` gets an empty stdin: what it reads there, the background tasks, only a Stop payload has.
func RewakeAfterLaneCommand(home string) (string, error) {
	paths, err := quotedPaths(home, Loomux)
	if err != nil {
		return "", err
	}
	return stopGuardGate(paths[0]) + ` || exit 0; i=$(cat); case $i in *'lane start'*|*'lane send'*) ;; *) exit 0;; esac; ` +
		`exec '` + paths[0] + `' ` + RewakeArgs + ` </dev/null`, nil
}

// rewakeHooks is Claude Code's asyncRewake groups: a wait at each turn's end, at each session's start (a wait dies with its
// session: a resumed one, or a new one in the pane, starts its own; whatever the source, one that already waits keeps its
// wait) and after a lane start or send.
func rewakeHooks(home string) (Hooks, error) {
	wait, err := RewakeCommand(home)
	if err != nil {
		return nil, err
	}
	after, err := RewakeAfterLaneCommand(home)
	if err != nil {
		return nil, err
	}
	rewake := func(command string) []any {
		return []any{py.NewObject("type", "command", "command", command, "asyncRewake", true, "timeout", int64(RewakeTimeout))}
	}
	return py.NewObject("Stop", py.NewObject("hooks", rewake(wait)), "SessionStart", py.NewObject("hooks", rewake(wait)),
		"PostToolUse", py.NewObject("matcher", "^Bash$", "hooks", rewake(after))), nil
}

// HoldsRewake is whether a Claude Code settings object holds the current Stop entry of rewakeHooks.
func HoldsRewake(settings *py.Object, home string) (bool, error) {
	waits, err := rewakeHooks(home)
	if err != nil {
		return false, err
	}
	groups, _ := py.Get(asDictOrNil(settings.Value("hooks")), "Stop").([]any)
	return slices.ContainsFunc(groups, func(group any) bool { return py.Equal(group, waits.Value("Stop")) }), nil
}

// stopGuardGate is the shell test a turn-end hook (a guard, or the rewake) passes before it runs loomux: inside Rex or
// Herdr, the binary installed, and a root or a coordinator lane.
func stopGuardGate(loomux string) string {
	return `{ [ -n "${REX_BLOCK:-}" ] || [ "${HERDR_ENV:-}" = 1 ]; } && ` + executable(loomux) + ` && { [ -z "` + LaneSet +
		`" ] || grep -qE '"orchestrate":[[:space:]]*true' ` +
		`"${XDG_STATE_HOME:-$HOME/.local/state}/lane/$LOOMATIC_LANE/.meta/lane.json" 2>/dev/null; }`
}

// StatusLineArgs is how Claude Code's status line runs the managed status line helper (#542, loomux's claudestatus): it
// records a lane's rate-limit windows and, run alone, prints the rate-limit usage.
const StatusLineArgs = "--as=claude-status-line"

// statusLineGate is the shell test the chained form (a user's own status line, ChainedStatusLine) passes before it runs
// the helper with --tee: inside a lane (the helper records only for a lane's own Claude Code; elsewhere cat passes the
// input on) and the binary installed. The standalone form tests the binary only: its usage line shows in every session.
func statusLineGate(loomux string) string {
	return `[ -n "` + LaneSet + `" ] && ` + executable(loomux)
}

// StatusLineCommand is Claude Code's managed status line (#542) when the user has none of their own: the helper prints
// the rate-limit usage (`5h 42% · 7d 18%`, the owner's decision; nothing without rate_limits) and, in a lane, records
// the lane's rate-limit windows from its input; without loomux, or with an older one, nothing is printed. It always
// exits 0.
func StatusLineCommand(home string) (string, error) {
	paths, err := quotedPaths(home, Loomux)
	if err != nil {
		return "", err
	}
	return statusLineForms(paths[0])[0][0], nil
}

// ChainedStatusLine is (the prefix, the suffix) that chain the user's own status line command after the managed helper
// (#542): prefix + user + suffix. In a lane the helper (--tee) copies its input to the user's command byte for byte and
// then records; elsewhere, without loomux, or when it fails (an older loomux without the helper), cat does: either way
// the user's command reads Claude Code's input unchanged, and its output and exit status are the status line's. The
// user's command stays as written, between the prefix's line and the closing brace: a sync takes it back from there
// (SplitChainedStatusLine).
func ChainedStatusLine(home string) (string, string, error) {
	paths, err := quotedPaths(home, Loomux)
	if err != nil {
		return "", "", err
	}
	return statusLineForms(paths[0])[0][1], "\n}", nil
}

// managedLoomux is a single-quoted loomux path in a status line command: any home's (an earlier sync's in another home).
var managedLoomux = regexp.MustCompile(`'/[^'\r\n]*/\.local/bin/loomux'`)

// statusLineForms are (the standalone command, the chain's prefix) of every form a sync wrote, the current one first,
// for a loomux path already quoted: when a form changes, the earlier one stays listed here, so that a later sync takes
// it back (#609 review).
func statusLineForms(loomux string) [][2]string {
	chain := `{ ` + statusLineGate(loomux) + ` && '` + loomux + `' ` + StatusLineArgs + ` --tee 2>/dev/null || cat; } | {` +
		"\n"
	return [][2]string{
		{executable(loomux) + ` && '` + loomux + `' ` + StatusLineArgs + ` 2>/dev/null; exit 0`, chain},
		// before the usage line (#542, the owner's decision): the helper alone ran only in a lane
		{statusLineGate(loomux) + ` && '` + loomux + `' ` + StatusLineArgs + ` 2>/dev/null; exit 0`, chain},
	}
}

// anyHome is text with every loomux path in it made one: a form a sync wrote in another home reads as this home's.
func anyHome(text string) string {
	return managedLoomux.ReplaceAllString(text, "'/L/.local/bin/loomux'")
}

// ManagedStatusLine is whether command is the standalone status line helper a sync wrote, in any listed form and home.
func ManagedStatusLine(command string) bool {
	for _, form := range statusLineForms("/L/.local/bin/loomux") {
		if anyHome(command) == form[0] {
			return true
		}
	}
	return false
}

// SplitChainedStatusLine is the user's command inside a chain a sync wrote (ChainedStatusLine), in any listed form and
// home: that form's first line, the user's command, and the closing brace on its own line; ok false for any other
// command. An emptied chain (the first line, then `}`) gives "".
func SplitChainedStatusLine(command string) (string, bool) {
	first, rest, found := strings.Cut(command, "\n")
	if !found {
		return "", false
	}
	for _, form := range statusLineForms("/L/.local/bin/loomux") {
		if anyHome(first)+"\n" != form[1] {
			continue
		}
		if rest == "}" {
			return "", true
		}
		return strings.CutSuffix(rest, "\n}")
	}
	return "", false
}

// ChainableStatusLine is why the user's command cannot be chained ("" when it can): the brace group it goes in needs a
// command in it, so one that is only blank lines and comments would make the status line a syntax error, and one ending
// in an unescaped backslash would join the closing brace to its last line.
func ChainableStatusLine(command string) string {
	only := true
	for _, line := range strings.Split(command, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			only = false
		}
	}
	if only {
		return "it holds no command, only blank lines or comments"
	}
	if trailing := len(command) - len(strings.TrimRight(command, "\\")); trailing%2 == 1 {
		return "it ends in a backslash, which would join the chain's closing brace to it"
	}
	return ""
}

// AgyStopPass is Antigravity's Stop answer that lets the turn end: any decision but `continue` does.
const AgyStopPass = `{"decision":"allow"}`

// AgyStopGuardCommand is Antigravity's turn-end guard (Stop, #557): StopGuardCommand's gate, then `lane stop-guard
// --agy`. agy wants a JSON answer from every hook, so AgyStopPass stands in wherever the guard says nothing, is not run
// or fails; always exit 0, silent on stderr. A hook agy stops at its timeout lets the turn end too (Stop fails open).
func AgyStopGuardCommand(home string) (string, error) {
	paths, err := quotedPaths(home, Loomux)
	if err != nil {
		return "", err
	}
	return `if ` + stopGuardGate(paths[0]) + `; then o=$('` + paths[0] + `' --as=lane stop-guard --agy 2>/dev/null) && ` +
		`[ -n "$o" ] && { printf '%s\n' "$o"; exit 0; }; fi 2>/dev/null; printf '%s\n' '` + AgyStopPass + `'`, nil
}

// LoomuxHooks is Claude Code's loomux groups, owned together so that no sync of one drops the other (DropHookMatching
// keeps only the commands it is given): the root notifier's (NotifyHooks), the background-launch guard, PreToolUse on
// Bash, beside the notifier's PreToolUse group, and what follows the pane's lanes: with rewake (a Claude Code that has it,
// claudecfg.RewakeFloor) the asyncRewake groups (rewakeHooks), else the turn-end guard, Stop (StopGuardCommand), which they
// replace: it blocked a stop to ask for the wait that they start.
func LoomuxHooks(home string, rewake bool) (Hooks, error) {
	notify, err := NotifyHooks(home)
	if err != nil {
		return nil, err
	}
	guard, err := BgGuardCommand(home)
	if err != nil {
		return nil, err
	}
	hooks := py.NewObject(
		"PreToolUse", []any{notify.Value("PreToolUse"), py.NewObject("matcher", "^Bash$", "hooks", []any{hook(guard)})},
		"Notification", notify.Value("Notification"))
	if !rewake {
		stop, err := StopGuardCommand(home)
		if err != nil {
			return nil, err
		}
		return hooks.Set("Stop", py.NewObject("hooks", []any{hook(stop)})), nil
	}
	waits, err := rewakeHooks(home)
	if err != nil {
		return nil, err
	}
	for _, event := range waits.Keys() {
		hooks.Set(event, waits.Value(event))
	}
	return hooks, nil
}

// SafeTarget refuses symlinks on the way to path; allowedLink ("" for none) admits links resolving inside it.
func SafeTarget(path, home, label, allowedLink string) error {
	if label == "" {
		label = "Claude"
	}
	current := home
	for _, part := range parts(path, home) {
		current = filepath.Join(current, part)
		if isLink(current) {
			if allowedLink != "" && skills.IsRelativeTo(skills.Resolve(current), allowedLink) {
				return nil // a repository-backed legacy link: materialized by its component first
			}
			return fmt.Errorf("Preserving symlinked %s path; reconcile manually: %s", label, current)
		}
		if current != filepath.Clean(path) && exists(current) && !isDir(current) {
			return fmt.Errorf("%s parent must be a directory: %s", label, current)
		}
	}
	if info, err := os.Stat(path); err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("%s managed target must be a regular file: %s", label, path)
	}
	return nil
}

// ReadJSON is a JSON object file ({} when absent). Errors name label and the path, never the contents.
func ReadJSON(path, label, shape string) (*py.Object, error) {
	if shape == "" {
		shape = "a JSON object"
	}
	if !exists(path) {
		return py.NewObject(), nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var value any
	if !utf8.Valid(data) {
		err = errors.New("invalid UTF-8")
	} else {
		value, err = py.Loads(strings.ReplaceAll(strings.ReplaceAll(string(data), "\r\n", "\n"), "\r", "\n"))
	}
	if err != nil {
		return nil, fmt.Errorf("Invalid %s JSON; contents suppressed: %s", label, path)
	}
	object, ok := py.AsDict(value)
	if !ok {
		return nil, fmt.Errorf("%s must be %s", label, shape)
	}
	return object, nil
}

// ReadSettings is a Claude Code settings.json as an object ({} when absent).
func ReadSettings(path string) (*py.Object, error) {
	return ReadJSON(path, "Claude settings", "an object")
}

// DumpJSON is json.dumps(value, indent=2) + "\n".
func DumpJSON(value any) []byte { return []byte(py.MustDumps(value, py.DumpOptions{Indent: 2}) + "\n") }

// JSONWrite plans a JSON file's write: its bytes as they are when the value already matches (current == merged).
func JSONWrite(path string, current, merged *py.Object, mode os.FileMode) (Write, error) {
	if exists(path) && py.Equal(current, merged) {
		data, err := os.ReadFile(path)
		return Write{path, data, mode}, err
	}
	return Write{path, DumpJSON(merged), mode}, nil
}

// Pending is the planned writes whose target is missing, holds other bytes or has another mode.
func Pending(desired []Write) []Write {
	var out []Write
	for _, item := range desired {
		info, err := os.Stat(item.Path)
		if err != nil {
			out = append(out, item)
			continue
		}
		data, err := os.ReadFile(item.Path)
		if err != nil || !bytes.Equal(data, item.Content) || info.Mode().Perm() != item.Mode.Perm() {
			out = append(out, item)
		}
	}
	return out
}

// quotedPath is a single-quoted absolute path in a hook command, as every sync quoted the paths it wrote (quotedPaths: a
// home may hold spaces).
var quotedPath = regexp.MustCompile(`'(/[^'\r\n]*)'`)

// ScriptMention is how any command running path names it, however it spells the home: its last two parts.
func ScriptMention(path string) string {
	items := strings.Split(filepath.Clean(path), "/")
	if len(items) > 2 {
		items = items[len(items)-2:]
	}
	return strings.Join(items, "/")
}

// HookInvocation is whether command runs one of scripts: "managed", "edited" (it names one otherwise), or "" (it
// names none). The only interpreter a managed invocation names is home's own link (HookPython).
func HookInvocation(command string, scripts []string, home string) string {
	var named []string
	for _, path := range scripts {
		if strings.Contains(command, ScriptMention(path)) {
			named = append(named, path)
		}
	}
	if len(named) == 0 {
		return ""
	}
	allowed := map[string]bool{filepath.Join(home, HookPython): true}
	for _, path := range named {
		allowed[path] = true
	}
	quoted := quotedPath.FindAllStringSubmatch(command, -1)
	any, all := false, true
	for _, match := range quoted {
		if slices.Contains(named, match[1]) {
			any = true
		}
		if !allowed[match[1]] {
			all = false
		}
	}
	if any && all {
		return "managed"
	}
	return "edited"
}

// ManagedCommands is the commands of managed hook groups: DropHookMatching's keep.
func ManagedCommands(managed ...Hooks) map[string]bool {
	out := map[string]bool{}
	for _, groups := range managed {
		for _, event := range groups.Keys() {
			for _, group := range Groups(groups.Value(event)) {
				for _, item := range py.Iter(py.Get(group, "hooks")) {
					out[py.Text(py.Get(item, "command"))] = true
				}
			}
		}
	}
	return out
}

// Warnings receives DropHookMatching's default reports ("warning: <text>"; nil: stderr).
var Warnings io.Writer

// ReportNote is a report of what a sync did that is no problem: one "note: " line on stderr (Warnings).
func ReportNote(text string) {
	out := Warnings
	if out == nil {
		out = os.Stderr
	}
	fmt.Fprintf(out, "note: %s\n", text)
}

// ReportEditedHook is DropHookMatching's default report: one line on stderr.
func ReportEditedHook(text string) {
	out := Warnings
	if out == nil {
		out = os.Stderr
	}
	fmt.Fprintf(out, "warning: %s\n", text)
}

// DropHookMatching is settings (a hooks object: event -> matcher groups) without the managed invocations of scripts
// (absolute paths in home), every generation a sync wrote, except a command in keep. A hook that names a script
// otherwise is the user's edit: kept, and reported (label, the event and the script's name; never the command).
func DropHookMatching(settings any, scripts []string, home string, keep map[string]bool, label string,
	report func(string)) any {
	object, ok := py.AsDict(settings)
	if !ok {
		return settings
	}
	if label == "" {
		label = "hooks"
	}
	if report == nil {
		report = ReportEditedHook
	}
	result := py.DeepCopy(object).(*py.Object)
	for _, event := range result.Keys() {
		groups, ok := result.Value(event).([]any)
		if !ok {
			continue
		}
		var left []any
		for _, group := range groups {
			groupObject, isObject := py.AsDict(group)
			var hooks []any
			isList := false
			if isObject {
				hooks, isList = groupObject.Value("hooks").([]any)
			}
			if !isList {
				left = append(left, group)
				continue
			}
			var survivors []any
			for _, item := range hooks {
				command, isText := py.Get(asDictOrNil(item), "command").(string)
				verdict := ""
				if isText {
					verdict = HookInvocation(command, scripts, home)
				}
				if verdict == "managed" && !keep[command] {
					continue
				}
				if verdict == "edited" && !keep[command] {
					var names []string
					for _, path := range scripts {
						if strings.Contains(command, ScriptMention(path)) {
							names = append(names, filepath.Base(path))
						}
					}
					report(fmt.Sprintf("%s.%s runs %s in a form no sync wrote; left as it is: review it", label, event,
						strings.Join(names, ", ")))
				}
				survivors = append(survivors, item)
			}
			if len(survivors) == len(hooks) {
				left = append(left, group)
			} else if len(survivors) > 0 {
				left = append(left, groupObject.Copy().Set("hooks", survivors))
			}
		}
		if len(left) > 0 {
			result.Set(event, left)
		} else {
			result.Delete(event)
		}
	}
	return result
}

func asDictOrNil(value any) any {
	if object, ok := py.AsDict(value); ok {
		return object
	}
	return nil
}

// MergeHooks adds or updates only groups running a managed command (each of an event's managed groups in turn, its
// first hook's command); it keeps the rest.
func MergeHooks(current any, managed Hooks, label string) (*py.Object, error) {
	if current == nil {
		current = py.NewObject()
	}
	object, ok := py.AsDict(current)
	if !ok {
		return nil, fmt.Errorf("%s hooks must be an object", label)
	}
	result := py.DeepCopy(object).(*py.Object)
	for _, event := range managed.Keys() {
		value := result.SetDefault(event, []any{})
		groups, isList := value.([]any)
		allObjects := isList
		for _, item := range groups {
			if _, ok := py.AsDict(item); !ok {
				allObjects = false
			}
		}
		if !allObjects {
			return nil, fmt.Errorf("%s hooks.%s must be an array of objects", label, event)
		}
		for _, group := range Groups(managed.Value(event)) {
			groups = mergeGroup(groups, group)
		}
		result.Set(event, groups)
	}
	return result, nil
}

// mergeGroup is groups with the managed group in place of the first one running its command (the later ones
// removed), else appended.
func mergeGroup(groups []any, group *py.Object) []any {
	command := py.Get(py.Get(group, "hooks").([]any)[0], "command")
	var owned []int
	for index, item := range groups {
		hooks, ok := py.Get(item, "hooks").([]any)
		if !ok {
			continue
		}
		for _, entry := range hooks {
			if entryObject, ok := py.AsDict(entry); ok && py.Equal(entryObject.Value("command"), command) {
				owned = append(owned, index)
				break
			}
		}
	}
	if len(owned) == 0 {
		return append(groups, py.DeepCopy(group))
	}
	groups[owned[0]] = py.DeepCopy(group)
	for index := len(owned) - 1; index >= 1; index-- {
		groups = slices.Delete(groups, owned[index], owned[index]+1)
	}
	return groups
}

// hookFileLabels is a JSON hook file's labels by the harness whose hooks it holds: its reader's label and shape, and
// what DropHookMatching's report adds to ~/<file>.
var hookFileLabels = map[string][3]string{
	"Claude": {"Claude settings", "an object", " hooks"},
	"Codex":  {"Codex hooks.json", "a JSON object", ""},
}

// HookFileLabels is kind's hookFileLabels: its reader's label and shape, and what the report adds.
func HookFileLabels(kind string) [3]string { return hookFileLabels[kind] }

// WithHooks is settings with the managed hook groups merged into its hooks object (MergeHooks, kind naming it in an
// error), after dropping every earlier sync's form of scripts but the current one; every other key stays in place.
func WithHooks(settings *py.Object, managed Hooks, kind, home string, scripts []string, label string) (*py.Object, error) {
	hooks := settings.Value("hooks")
	if len(scripts) > 0 {
		hooks = DropHookMatching(hooks, scripts, home, ManagedCommands(managed), label, nil)
	}
	merged, err := MergeHooks(hooks, managed, kind)
	if err != nil {
		return nil, err
	}
	return settings.Copy().Set("hooks", merged), nil
}

// HookFileWrite is the one JSON hook-file step of the hook-registering components: read home/relative (the kind
// harness's JSON hook file, {} when absent), merge the managed groups and plan its write, mode 0600, keeping its
// bytes when nothing changes. The caller checks the target first (SafeTarget).
func HookFileWrite(home, relative string, managed Hooks, kind string, scripts []string) (Write, error) {
	labels := hookFileLabels[kind]
	path := filepath.Join(home, relative)
	current, err := ReadJSON(path, labels[0], labels[1])
	if err != nil {
		return Write{}, err
	}
	merged, err := WithHooks(current, managed, kind, home, scripts, "~/"+relative+labels[2])
	if err != nil {
		return Write{}, err
	}
	return JSONWrite(path, current, merged, 0o600)
}

// Pair is a source file and its target.
type Pair struct{ Source, Target string }

// Extra is an extra skill: its repository source (its SKILL.md) and name.
type Extra struct{ Source, Name string }

// HarnessFiles is (source, target) of the files a harness installs as exact copies: its root contract, the shared
// skills of the selection (optional: the enabled optional skills; nil: the ones this home has installed) under its
// skills root, and extra skills. A target named twice is refused.
func HarnessFiles(repo, home string, h harness.Harness, optional *skills.Optional, extra []Extra) ([]Pair, error) {
	if h.Skills == "" {
		return nil, fmt.Errorf("%s installs no exact skill copies", h.Label)
	}
	pairs := []Pair{{filepath.Join(repo, h.Contract), filepath.Join(home, h.InstalledContract)}}
	target := filepath.Join(home, h.Skills)
	entries, err := skills.Whitelist(repo, home, optional)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		pairs = append(pairs, Pair{entry.Source, filepath.Join(target, entry.Skill, entry.Relative)})
	}
	for _, item := range extra {
		pairs = append(pairs, Pair{filepath.Join(repo, item.Source), filepath.Join(target, item.Name, "SKILL.md")})
	}
	seen := map[string]bool{}
	for _, pair := range pairs {
		if seen[pair.Target] {
			return nil, fmt.Errorf("Duplicate %s source whitelist target", h.Label)
		}
		seen[pair.Target] = true
	}
	return pairs, nil
}

// HarnessFileWrites is the planned writes of HarnessFiles' pairs: the root contract rendered with this home's
// profile, every other file as is; a Python file is executable.
func HarnessFileWrites(repo, home string, h harness.Harness, pairs []Pair) ([]Write, error) {
	var writes []Write
	for _, pair := range pairs {
		info, err := os.Lstat(pair.Source)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return nil, fmt.Errorf("Missing or symlinked %s source file: %s", h.Label, pair.Source)
		}
		var content []byte
		if pair.Target == filepath.Join(home, h.InstalledContract) {
			content, err = contracts.Installed(repo, home, h.Key)
		} else {
			content, err = os.ReadFile(pair.Source)
		}
		if err != nil {
			return nil, err
		}
		mode := os.FileMode(0o644)
		if filepath.Ext(pair.Source) == ".py" {
			mode = 0o755
		}
		writes = append(writes, Write{pair.Target, content, mode})
	}
	return writes, nil
}

var shellUnsafe = regexp.MustCompile(`[^A-Za-z0-9_@%+=:,./-]`)

// ShlexQuote is Python's shlex.quote.
func ShlexQuote(text string) string {
	if text == "" {
		return "''"
	}
	if !shellUnsafe.MatchString(text) {
		return text
	}
	return "'" + strings.ReplaceAll(text, "'", `'"'"'`) + "'"
}
