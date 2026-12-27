package lane

// Whether a lane's events reach the Claude Code that runs this command by themselves (#588): the installer's managed hooks
// (hconfig.RewakeCommand) run `lane rewake --claude` when it starts, after a lane start or send of its turn and when the
// turn ends, and that wakes it. Then the next-step lines ask for no wait: one armed by hand would be a second waiter.

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// rewakeHook is what the managed hooks' commands hold (tools/installer writes it, its tests pin the same words).
const rewakeHook = "--as=lane rewake --claude"

// rewokenSend is what a printed send command adds for a lane whose events reach the caller by themselves.
const rewokenSend = " --no-wait (its events reach you by themselves: arm no wait)"

// rewokenCaller is the field of a forwarded command's caller that says rewakeHooked of it. A machine of an older version
// ignores it, and prints the lines that ask for a wait.
const rewokenCaller = "rewoken"

// rewakeHooked is whether the caller is a Claude Code that the managed hook wakes: a command of its own (CLAUDECODE, and no
// other harness's session below it) inside Rex or Herdr, as the hook's gate asks, with the hook installed. In a command
// another machine forwarded here, what that machine says of its caller.
func rewakeHooked() bool {
	if Forwarded != nil {
		return Forwarded.Caller.Value(rewokenCaller) == true
	}
	if os.Getenv("CLAUDECODE") != "1" || os.Getenv("CODEX_THREAD_ID") != "" || os.Getenv("ANTIGRAVITY_CONVERSATION_ID") != "" ||
		os.Getenv("REX_BLOCK") == "" && os.Getenv("HERDR_ENV") != "1" {
		return false
	}
	return rewakeInstalled()
}

// rewakeInstalled is whether this user's Claude Code settings hold the managed hook at turn end. The entry itself is read,
// never a record of the install: the one a user removed wakes nobody.
func rewakeInstalled() bool {
	config := os.Getenv("CLAUDE_CONFIG_DIR")
	if config == "" {
		config = filepath.Join(shared.Home(), ".claude")
	}
	settings := shared.ReadJSON(filepath.Join(config, "settings.json"))
	if settings.Truthy("disableAllHooks") {
		return false
	}
	groups, _ := jsonvalue.List(settings.Object("hooks").Value("Stop"))
	return slices.ContainsFunc(groups, func(item any) bool {
		group, _ := item.(*jsonvalue.Object)
		hooks, _ := jsonvalue.List(group.Value("hooks"))
		return slices.ContainsFunc(hooks, func(item any) bool {
			hook, _ := item.(*jsonvalue.Object)
			command, _ := hook.Value("command").(string)
			return hook.Value("asyncRewake") == true && strings.Contains(command, rewakeHook)
		})
	})
}

// rewoken is whether the events of every one of lanes reach the caller by themselves: its hook is there, and each is an
// open lane of its own, the only ones that hook follows. False for no lane.
func rewoken(lanes ...string) bool {
	return len(lanes) > 0 && rewakeHooked() && !slices.ContainsFunc(lanes, func(lane string) bool { return !callersOwn(lane, true) })
}

// rewokenOnceUp is rewoken for a lane that the caller has just started: its harness may still wait at a dialog.
func rewokenOnceUp(lane string) bool { return rewakeHooked() && callersOwn(lane, false) }

// callersOwn is whether lane is an open lane of the caller's, as `lane rewake` counts them (MineLanes), here or, in a
// command another machine forwarded, on this machine for that caller; up: its harness must be up.
func callersOwn(lane string, up bool) bool {
	if !LaneName.MatchString(lane) {
		return false
	}
	who := DeliveryCaller(nil)
	if pointer := Pointer(lane); pointer != nil {
		return Forwarded == nil && mineOf(pointer, []string{who})
	}
	record := StartRecord(lane)
	if record == nil {
		return false
	}
	record = record.Copy()
	if Forwarded != nil {
		if record.Str("coordinator_machine") != Forwarded.Machine() {
			return false
		}
		who = Forwarded.Coordinator()
		record.Delete("coordinator_machine")
	}
	if !up {
		record.Delete("starting")
	}
	return mineHere(record, []string{who})
}

// claudeWaits is how a notice for a pane whose harness it does not know tells a Claude Code there to wait: by hand, or only
// once its hook said that it cannot.
func claudeWaits() string {
	if rewakeInstalled() {
		return fmt.Sprintf("(Claude Code: its rewake hook starts a wait when a turn ends; by hand, as one background command, "+
			"only if %s rewake reports that it cannot arm)", Tool)
	}
	return "(Claude Code: as one background command)"
}

// rewokenNoWait is what such a caller is told in place of arming a wait.
func rewokenNoWait() string {
	return fmt.Sprintf("arm no wait (%s watch --mine only if %s rewake reports that it cannot arm)", Tool, Tool)
}
