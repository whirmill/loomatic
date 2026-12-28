// Command loomux is the loomux unit's one binary (Go port, #310; the multiplexer layer, named mux until #310's
// rename): installed once as ~/.local/bin/loomux and linked under each command name, it runs the command its name
// says (loomux, loomux-job, loomux-service, lane, lane-heavy, git-ff-default). The former names (mux, mux-job,
// mux-service, herdr-job, herdr-service: #310, #334) are refused as any unknown name since their compatibility
// releases (docs/cleanup.md, "Former command names"). loomux-job and
// loomux-service run either backend's entry in this process. An internal entry comes as a first argument
// --as=<entry>: the runners (rex-job, herdr-job, rex-service, herdr-service), which is how a runner re-runs this
// binary, and the hooks (loomux-notify: the notifier's harness hooks and its detached
// sender; lane-session: the lane session hook; claude-status-line: the managed Claude Code status line helper (#542);
// bg-guard: Claude Code's background-launch guard; herdr-autoname: the
// autoname Herdr plugin; lane-runner: the Rex lane runner; herdr_laneguard: the laneguard Herdr plugin;
// provider-smoke: the runtime probe's read-only provider calls).
// One binary keeps the launchers, runners and hooks one install, one version.
//
// Managed by loomatic (mux component); local edits are overwritten on sync.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"

	"github.com/whirmill/loomatic/tools/loomux/internal/autoname"
	"github.com/whirmill/loomatic/tools/loomux/internal/bgguard"
	"github.com/whirmill/loomatic/tools/loomux/internal/claudestatus"
	"github.com/whirmill/loomatic/tools/loomux/internal/dispatch"
	"github.com/whirmill/loomatic/tools/loomux/internal/entries"
	"github.com/whirmill/loomatic/tools/loomux/internal/gitff"
	"github.com/whirmill/loomatic/tools/loomux/internal/heavy"
	"github.com/whirmill/loomatic/tools/loomux/internal/lane"
	"github.com/whirmill/loomatic/tools/loomux/internal/lanesession"
	"github.com/whirmill/loomatic/tools/loomux/internal/notify"
	"github.com/whirmill/loomatic/tools/loomux/internal/smoke"
)

func main() { os.Exit(run(os.Args)) }

// formerNames are the Herdr entries' former command names (#334): their entries run only as `--as=<entry>` (a
// runner's own line), never as a command name (docs/cleanup.md, "Former command names").
var formerNames = map[string]bool{entries.HerdrJob: true, entries.HerdrService: true}

func run(args []string) int {
	name, argv := filepath.Base(args[0]), args[1:]
	if len(argv) > 0 && strings.HasPrefix(argv[0], "--as=") {
		name, argv = strings.TrimPrefix(argv[0], "--as="), argv[1:]
	} else if formerNames[name] {
		return unknown(name)
	}
	deps := dispatch.Deps{
		Lane:         lane.Main,
		Heavy:        func(argv []string) int { return heavy.Main(argv, heavy.Deps{Live: lane.HeavyLive}) },
		Notify:       func(argv []string) int { return notify.Command(argv, notify.Deps{}) },
		RexJob:       func(argv []string) int { return entries.Job("rex").Main(argv) },
		RexService:   func(argv []string) int { return entries.Service("rex").Main(argv) },
		HerdrJob:     func(argv []string) int { return entries.Job("herdr").Main(argv) },
		HerdrService: func(argv []string) int { return entries.Service("herdr").Main(argv) },
	}
	switch name {
	case "lane", "lane-heavy", "loomux", "loomux-job", "loomux-service":
		if name == "lane" && len(argv) > 0 && argv[0] == lane.RewakeCommand {
			return rewake(argv, deps)
		}
		return dispatch.Main(name, argv, deps)
	case "git-ff-default":
		return gitff.Main(argv, gitff.Deps{})
	case entries.RexJob:
		return entries.Job("rex").Main(argv)
	case entries.HerdrJob: // a runner's --as=herdr-job
		return entries.Job("herdr").Main(argv)
	case entries.RexService:
		return entries.Service("rex").Main(argv)
	case entries.HerdrService: // a runner's --as=herdr-service
		return entries.Service("herdr").Main(argv)
	case notify.Entry: // the harness hooks and the detached sender (mux_notify.py's own main)
		return notify.Main(argv, notify.Deps{})
	case lanesession.Entry: // the lane session hook (lane_session.py)
		return lanesession.Main(argv, lanesession.Deps{})
	case claudestatus.Entry: // the managed Claude Code status line helper (#542)
		return claudestatus.Main(argv, claudestatus.Deps{})
	case bgguard.Entry: // Claude Code's background-launch guard (PreToolUse on Bash)
		return bgguard.Main(argv, bgguard.Deps{})
	case autoname.Entry: // the autoname Herdr plugin's hook
		return autoname.Main(autoname.Deps{})
	case lane.RunnerEntry: // the Rex lane runner a lane's window starts (mux_rex/lane_runner.py)
		return lane.RunnerMain(argv)
	case lane.LaneguardEntry: // the laneguard Herdr plugin's hook
		return lane.LaneguardMain()
	case smoke.Entry: // the provider smoke's read-only half (installer/checks/check_provider_smoke.py)
		return smoke.Main(argv, smoke.Deps{Stdout: os.Stdout, Stderr: os.Stderr})
	}
	return unknown(name)
}

// rewake runs `lane rewake` (#587), a hook whose exit 2 wakes the session that runs it: 2 only as lane says it, never for
// a backend that could not be chosen, nor as Go's own exit after a panic on any goroutine (SIGABRT instead).
func rewake(argv []string, deps dispatch.Deps) int {
	debug.SetTraceback("crash")
	code := 0
	deps.Lane = func(argv []string, backend string) int {
		code = lane.Main(argv, backend)
		return code
	}
	dispatch.Main("lane", argv, deps)
	return code
}

// unknown refuses a command name this binary does not run: exit 2.
func unknown(name string) int {
	fmt.Fprintf(os.Stderr, "loomux: unknown command name %q (expected loomux, loomux-job, loomux-service, lane, "+
		"lane-heavy or git-ff-default)\n", name)
	return 2
}
