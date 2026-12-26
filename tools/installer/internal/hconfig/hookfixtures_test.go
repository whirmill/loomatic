package hconfig

// Test support (installer/tests/hook_fixtures.py): the managed hook commands as earlier syncs wrote them, frozen
// (never edit). Every form here is a generation a machine may still have installed; sync removes each one through
// the managed entries rule (DropHookMatching), which needs no list of them.

import (
	"path/filepath"
	"strings"

	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

const (
	pre8aRerun = "rerun python3 scripts/bootstrap.py install --yes --skip-dependency-install"
	rerun      = "rerun python3 installer/sync.py install --yes --skip-dependency-install"

	laneGuard               = ".local/lib/mux/lane_authority.py"
	lanePrefilterCase       = "*push*|*send-pack*|*merge*|*accept*|*forge*task*|*kubectl*|*helm*"
	laneBgPrefilterERE      = `(^|[^&><|;])&([^&>]|$)`
	agyUnescape             = `sed -e 's/\\u0026/\&/g' -e 's/\\u003c/</g' -e 's/\\u003e/>/g'`
	guardAbsent             = "is not installed"
	guardFailed             = "failed, timed out or gave no valid answer"
	payloadUnread           = "could not be handed the hook's payload (reading it failed)"
	guardFramed             = "--framed"
	guardDecided            = "loomatic-guard-decided"
	guardIsolated           = "-I"
	agyGuardAsk             = `{"decision": "ask"}`
	formerLanePrefilterCase = "*push*|*send-pack*|*merge*|*forge*task*|*kubectl*|*helm*"
	dualLaneSet             = "${LOOMATIC_LANE:-${DOTFILES_LANE:-}}"
	dualLaneScope           = `p=$(cat); lane=${LOOMATIC_LANE:-${DOTFILES_LANE:-}}; case "${lane:+L}:$p" in`
	formerLaneSet           = "${DOTFILES_LANE:-}"
	formerLaneScope         = `p=$(cat); case "${DOTFILES_LANE:+L}:$p" in`
	claudeDenyCheck         = `import json,sys;d=json.loads(sys.argv[1]);h=d.get("hookSpecificOutput") if type(d) is dict else None;` +
		`ok=type(h) is dict and list(d)==["hookSpecificOutput"] and sorted(h)==["hookEventName","permissionDecision",` +
		`"permissionDecisionReason"] and h["hookEventName"]=="PreToolUse" and h["permissionDecision"]=="deny" and ` +
		`type(h["permissionDecisionReason"]) is str and h["permissionDecisionReason"]!="";ok or sys.exit(1);` +
		`print(json.dumps(d))`
	agyDenyCheck = `import json,sys;d=json.loads(sys.argv[1]);ok=type(d) is dict and sorted(d)==["decision","reason"] and ` +
		`d["decision"]=="deny" and type(d["reason"]) is str and d["reason"]!="";ok or sys.exit(1);print(json.dumps(d))`
)

var laneScope = `p=$(cat); lane=` + LaneSet + `; case "${lane:+L}:$p" in`

func shlexQuote(text string) string { return ShlexQuote(text) }

func before8a(command string) string { return strings.ReplaceAll(command, rerun, pre8aRerun) }

func laneKeywords(prefilter string) string {
	var parts []string
	for _, pattern := range strings.Split(prefilter, "|") {
		parts = append(parts, "L:"+pattern)
	}
	return strings.Join(parts, "|")
}

func laneGuardProblem(home, cause string) string {
	return "Loomatic: the lane authority guard (" + filepath.Join(home, laneGuard) + ") " + cause + ", so this lane " +
		"refuses the command it would check (fail closed). Rerun python3 scripts/bootstrap.py install --yes " +
		"--skip-dependency-install from the Loomatic checkout to reinstall it (mux component), or ask the " +
		"coordinator to run the step."
}

func candidate(lane, skip string) string {
	return `s=$?; if [ "$s" -eq 0 ] || { [ "$s" -gt 1 ] && ` + lane + `; }; then g; else ` + skip + `; fi`
}

// laneGuardCommand is the guard's hook command as the last sync before its retirement wrote it.
func laneGuardCommand(home, kind string) string {
	target := filepath.Join(home, laneGuard)
	python := filepath.Join(home, HookPython)
	absent, failed, unread := laneGuardProblem(home, guardAbsent), laneGuardProblem(home, guardFailed),
		laneGuardProblem(home, payloadUnread)
	guardRun := `o=$(printf '%s' "$p" | '` + python + `' ` + guardIsolated + ` '` + target + `' ` + kind + ` ` +
		guardFramed + `); r=$?`
	decided := shlexQuote(guardDecided)
	lane := `[ -n "$lane" ]`
	grep := `LC_ALL=C grep -qE '` + laneBgPrefilterERE + `'`
	if kind == "agy" {
		ask := `printf '%s\n' '` + AgyPass + `'`
		deny := func(reason string) string {
			return `printf '%s\n' ` + shlexQuote(py.MustDumps(py.NewObject("decision", "deny", "reason", reason),
				py.DumpOptions{}))
		}
		check := `d=$('` + python + `' -I -c '` + agyDenyCheck + `' "${o%` + decided + `}" 2>/dev/null)`
		answer := `if [ -z "` + LaneSet + `" ]; then if [ "$r" -eq 0 ]; then printf '%s\n' "${o%` + decided + `}"; ` +
			`else ` + ask + `; fi; ` +
			`else case "$r:$o" in ` + shlexQuote("0:"+agyGuardAsk+guardDecided) + `) ` +
			`printf '%s\n' ` + shlexQuote(agyGuardAsk) + `;; ` +
			`'0:{'*'}'` + decided + `) if ` + check + `; then printf '%s\n' "$d"; else ` + deny(failed) + `; fi;; ` +
			`*) ` + deny(failed) + `;; esac; fi`
		run := `if [ ! -f '` + target + `' ]; then if [ -n "` + LaneSet + `" ]; then ` + deny(absent) + `; else ` + ask +
			`; fi; elif ` + HookPythonUsable(home) + `; then ` + guardRun + `; ` + answer + `; ` +
			`elif [ -n "` + LaneSet + `" ]; then ` + deny(HookPythonMissing(home)) + `; else ` + ask + `; fi`
		unescaped := `if u=$(printf '%s\n' "$p" | LC_ALL=C ` + agyUnescape + `); then printf '%s\n' "$u" | ` + grep +
			`; ` + candidate(lane, ask) + `; elif ` + lane + `; then g; else ` + ask + `; fi`
		return before8a(`g() { ` + run + `; }; lane=` + LaneSet + `; ` +
			`if p=$(cat); then :; elif ` + lane + `; then ` + deny(unread) + `; exit 0; else ` + ask + `; exit 0; fi; ` +
			`case "${lane:+L}:$p" in ` + laneKeywords(lanePrefilterCase) + `) g;; ` +
			`*\&*|*\\u0026*) ` + unescaped + `;; ` +
			`*) ` + ask + `;; esac`)
	}
	refuse := func(line string) string { return `printf '%s\n' ` + shlexQuote(line) + ` >&2; exit 2` }
	present := `[ -f '` + target + `' ] || { [ -n "` + LaneSet + `" ] || exit 0; ` + refuse(absent) + `; }`
	missing := `[ -n "` + LaneSet + `" ] || exit 0; ` + HookPythonRefusal(home)
	check := `o=$('` + python + `' -I -c '` + claudeDenyCheck + `' "${o%` + decided + `}" 2>/dev/null) || { ` +
		refuse(failed) + `; }`
	run := present + `; ` + HookPythonCheck(home, missing) + `; ` + guardRun + `; ` +
		`if [ -n "` + LaneSet + `" ]; then case "$r:$o" in '0:'` + decided + `) o=;; '0:{'*'}'` + decided + `) ` +
		check + `;; *) ` + refuse(failed) + `;; esac; else o=${o%` + decided + `}; fi; ` +
		`[ -z "$o" ] || printf '%s\n' "$o"; exit $r`
	return before8a(`g() { ` + run + `; }; lane=` + LaneSet + `; ` +
		`p=$(cat) || { ` + lane + ` || exit 0; ` + refuse(unread) + `; }; ` +
		`case "${lane:+L}:$p" in ` + laneKeywords(lanePrefilterCase) + `|L:*\\u0026*) g;; ` +
		`*\&*) printf '%s\n' "$p" | ` + grep + `; ` + candidate(lane, "exit 0") + `;; esac`)
}

// laneGuardHooks is PreToolUse on the shell tool; Codex runs it fail-closed (onFailure: block).
func laneGuardHooks(home, kind string) *py.Object {
	entry := py.NewObject("type", "command", "command", laneGuardCommand(home, kind), "timeout", int64(15))
	if kind == "codex" {
		entry.Set("onFailure", "block")
	}
	return py.NewObject("PreToolUse", py.NewObject("matcher", "^Bash$", "hooks", []any{entry}))
}

func dualLaneCommand(command string) string {
	return strings.ReplaceAll(beforeAccept(command), LaneSet, dualLaneSet)
}

func formerLaneCommand(command string) string {
	return strings.ReplaceAll(strings.ReplaceAll(command, dualLaneScope, formerLaneScope), dualLaneSet, formerLaneSet)
}

func beforeIsolated(command string) string {
	return strings.ReplaceAll(before8a(command), "/"+HookPython+"' "+guardIsolated+" '", "/"+HookPython+"' '")
}

func beforeAccept(command string) string {
	return strings.ReplaceAll(beforeIsolated(command), laneKeywords(lanePrefilterCase),
		laneKeywords(formerLanePrefilterCase))
}

func preFailClosedGuardCommand(home, kind string) string {
	target := filepath.Join(home, laneGuard)
	python := filepath.Join(home, HookPython)
	missing := `[ -n "` + LaneSet + `" ] || exit 0; ` + HookPythonRefusal(home)
	run := HookPythonCheck(home, missing) + `; printf '%s' "$p" | '` + python + `' '` + target + `' ` + kind
	return before8a(`[ -f '` + target + `' ] || exit 0; ` +
		laneScope + ` ` + laneKeywords(formerLanePrefilterCase) + `|L:*\\u0026*) ` + run + `;; ` +
		`*\&*) printf '%s\n' "$p" | grep -qE '` + laneBgPrefilterERE + `' || exit 0; ` + run + `;; esac`)
}

// The root notifier's and the lane session hook's commands as every sync before the loomux switchover (#310) wrote
// them: the Python notifier and session hook under ~/.local/lib/mux on the recorded interpreter, notify.toml under
// ~/.config/mux. Frozen: never edit.
const (
	preLoomuxNotifyConfig = `"${XDG_CONFIG_HOME:-$HOME/.config}/mux/notify.toml"`
	preLoomuxNotifyOn     = `^[[:space:]]*enabled[[:space:]]*=[[:space:]]*true`
)

func preLoomuxNotifyGate(target string) string {
	return `[ -z "` + LaneSet + `" ] && [ -f '` + target + `' ] && grep -qE '` + preLoomuxNotifyOn + `' ` +
		preLoomuxNotifyConfig + " 2>/dev/null"
}

func preLoomuxNotifyCommand(home, kind string) string {
	target := filepath.Join(home, Notifier)
	python := filepath.Join(home, HookPython)
	run := HookPythonUsable(home) + " && '" + python + "' '" + target + "' hook " + kind + " >/dev/null 2>&1"
	if kind == "agy" {
		return "if " + preLoomuxNotifyGate(target) + "; then " + run + "; fi; printf '%s\\n' '" + AgyPass + "'"
	}
	return preLoomuxNotifyGate(target) + " || exit 0; " + run + "; exit 0"
}

func preLoomuxLaneSessionCommand(home, kind string) string {
	target := filepath.Join(home, LaneSession)
	python := filepath.Join(home, HookPython)
	gate := `[ -n "` + LaneSet + `" ] && [ -f '` + target + `' ] && ` + HookPythonUsable(home)
	if kind == "agy" {
		return "if " + gate + "; then '" + python + "' '" + target + "' agy 2>/dev/null || printf '%s\\n' '{}'; " +
			"else printf '%s\\n' '{}'; fi"
	}
	return gate + " || exit 0; '" + python + "' '" + target + "' " + kind + " >/dev/null 2>&1; exit 0"
}

// beforeLoomux is a managed hook command of this home as a sync before the loomux switchover wrote it.
func beforeLoomux(home string) func(string) string {
	frozen := map[string]string{}
	for _, kind := range []string{"claude", "agy"} {
		notify, _ := NotifyCommand(home, kind)
		frozen[notify] = preLoomuxNotifyCommand(home, kind)
	}
	for _, kind := range []string{"codex", "agy"} {
		session, _ := LaneSessionCommand(home, kind)
		frozen[session] = preLoomuxLaneSessionCommand(home, kind)
	}
	return func(command string) string {
		if form, ok := frozen[command]; ok {
			return form
		}
		return command
	}
}

// preOwnerFacing is a managed hook command as a sync before the owner-facing lanes' notify gate (#490) wrote it.
// Frozen: never edit.
func preOwnerFacing(command string) string {
	return strings.ReplaceAll(command, `{ [ -z "${LOOMATIC_LANE:-}" ] || [ "${LOOMATIC_LANE_REPORTS_TO:-}" = user ]; } && `,
		`[ -z "${LOOMATIC_LANE:-}" ] && `)
}

// preAdvisorNotify is a managed hook command as a sync before the advisor lanes' notify gate (#545) wrote it (the #490
// form). Frozen: never edit.
func preAdvisorNotify(command string) string {
	return strings.ReplaceAll(command, `{ [ -z "${LOOMATIC_LANE:-}" ] || [ "${LOOMATIC_LANE_REPORTS_TO:-}" = user ] || `+
		`[ "${LOOMATIC_LANE_NOTIFY:-}" = owner ]; } && `,
		`{ [ -z "${LOOMATIC_LANE:-}" ] || [ "${LOOMATIC_LANE_REPORTS_TO:-}" = user ]; } && `)
}

func preFailClosedNotifyCommand(home, kind string) string {
	target := filepath.Join(home, Notifier)
	return preLoomuxNotifyGate(target) + ` || exit 0; python3 '` + target + `' hook ` + kind + ` >/dev/null 2>&1; exit 0`
}

func beforeFailClosed(home string) func(string) string {
	frozen := map[string]string{}
	for _, kind := range []string{"claude", "codex"} {
		frozen[laneGuardCommand(home, kind)] = preFailClosedGuardCommand(home, kind)
	}
	notify, _ := NotifyCommand(home, "claude")
	frozen[notify] = preFailClosedNotifyCommand(home, "claude")
	return func(command string) string {
		if form, ok := frozen[command]; ok {
			return form
		}
		return command
	}
}

func earlierForms(home string) []func(string) string {
	before := beforeFailClosed(home)
	dualBefore := func(command string) string { return dualLaneCommand(before(command)) }
	return []func(string) string{before8a, dualLaneCommand, dualBefore,
		func(command string) string { return formerLaneCommand(dualBefore(command)) }, beforeAccept, beforeIsolated,
		beforeLoomux(home)}
}

// earlierCommands is every earlier form of command that differs from it, once each.
func earlierCommands(home, command string) []string {
	var out []string
	seen := map[string]bool{}
	for _, form := range earlierForms(home) {
		if earlier := form(command); earlier != command && !seen[earlier] {
			seen[earlier] = true
			out = append(out, earlier)
		}
	}
	return out
}
