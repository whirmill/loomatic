// Command loomux is the loomux unit's one binary (Go port, #310; the multiplexer layer, named mux until #310's
// rename): installed once as ~/.local/bin/loomux and linked under each command name, it runs the command its name
// says (loomux, loomux-job, loomux-service, lane, lane-heavy, git-ff-default; for one release also the former names
// mux-service, which runs loomux-service: the command a v0.2.0 coordinator's --machine call runs here, and herdr-job
// and herdr-service, which run the Herdr entries: the lines panes started before #334 type and an older release's
// --machine call). loomux-job and
// loomux-service run either backend's entry in this process. An internal entry comes as a first argument
// --as=<entry>: the runners (rex-job, herdr-job, rex-service, herdr-service), which is how a runner re-runs this
// binary, and the hooks (loomux-notify: the notifier's harness hooks and its detached
// sender; lane-session: the lane session hook; bg-guard: Claude Code's background-launch guard; herdr-autoname: the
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
	"strings"

	"github.com/whirmill/loomatic/tools/loomux/internal/autoname"
	"github.com/whirmill/loomatic/tools/loomux/internal/bgguard"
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

// Former names, each for one more release: it runs its loomux command (docs/cleanup.md, "Former command names").
// mux-service (#310) stays one release after mux and mux-job: a v0.2.0 coordinator's `loomux-service --machine` runs
// `env LOOMUX_...=... MUX_...=... mux-service ...` on the machine it reaches; the MUX_* names are not read.
var formerNames = map[string]string{"mux-service": "loomux-service"}

func run(args []string) int {
	name, argv := filepath.Base(args[0]), args[1:]
	if len(argv) > 0 && strings.HasPrefix(argv[0], "--as=") {
		name, argv = strings.TrimPrefix(argv[0], "--as="), argv[1:]
	}
	if current, former := formerNames[name]; former {
		name = current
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
		return dispatch.Main(name, argv, deps)
	case "git-ff-default":
		return gitff.Main(argv, gitff.Deps{})
	case entries.RexJob:
		return entries.Job("rex").Main(argv)
	case entries.HerdrJob: // a runner's --as=herdr-job, or the former herdr-job command (#334)
		return entries.Job("herdr").Main(argv)
	case entries.RexService:
		return entries.Service("rex").Main(argv)
	case entries.HerdrService: // a runner's --as=herdr-service, or the former herdr-service command (#334)
		return entries.Service("herdr").Main(argv)
	case notify.Entry: // the harness hooks and the detached sender (mux_notify.py's own main)
		return notify.Main(argv, notify.Deps{})
	case lanesession.Entry: // the lane session hook (lane_session.py)
		return lanesession.Main(argv, lanesession.Deps{})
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
	fmt.Fprintf(os.Stderr, "loomux: unknown command name %q (expected loomux, loomux-job, loomux-service, lane, "+
		"lane-heavy or git-ff-default)\n", name)
	return 2
}
