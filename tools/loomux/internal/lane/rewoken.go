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

// rewakeHooked is whether the caller is a Claude Code that the managed hook wakes: a command of its own (CLAUDECODE, and no
// other harness's session below it) inside Rex or Herdr, as the hook's gate asks, with the hook installed.
func rewakeHooked() bool {
	if Forwarded != nil || os.Getenv("CLAUDECODE") != "1" || os.Getenv("CODEX_THREAD_ID") != "" ||
		os.Getenv("ANTIGRAVITY_CONVERSATION_ID") != "" || os.Getenv("REX_BLOCK") == "" && os.Getenv("HERDR_ENV") != "1" {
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
	if len(lanes) == 0 || !rewakeHooked() {
		return false
	}
	who := []string{DeliveryCaller(nil)}
	return !slices.ContainsFunc(lanes, func(lane string) bool {
		if !LaneName.MatchString(lane) {
			return true
		}
		if pointer := Pointer(lane); pointer != nil {
			return !mineOf(pointer, who)
		}
		record := StartRecord(lane)
		return record == nil || !mineHere(record, who)
	})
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
