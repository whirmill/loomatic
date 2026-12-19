// Command loomux is the loomux unit's one binary (Go port, #310; the multiplexer layer, named mux until #310's
// rename): installed once as ~/.local/bin/loomux and linked under each command name, it runs the command its name
// says (loomux, loomux-job, loomux-service, lane, lane-heavy, herdr-job, herdr-service, git-ff-default; for one
// release also the former names mux, mux-job and mux-service, which run their loomux command). An internal entry comes
// as a first argument --as=<entry>: the runners (rex-job, herdr-job, rex-service, herdr-service), which is how a runner
// re-runs this binary, and the hooks (loomux-notify, formerly mux-notify: the notifier's harness hooks and its detached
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
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
	"github.com/whirmill/loomatic/tools/loomux/internal/smoke"
)

func main() {
	shared.AdoptLegacyEnv()
	os.Exit(run(os.Args))
}

// Former names, for one release (#310): each runs its loomux command (docs/cleanup.md drops them after it).
var formerNames = map[string]string{"mux": "loomux", "mux-job": "loomux-job", "mux-service": "loomux-service",
	"mux-notify": notify.Entry}

func run(args []string) int {
	name, argv := filepath.Base(args[0]), args[1:]
	if len(argv) > 0 && strings.HasPrefix(argv[0], "--as=") {
		name, argv = strings.TrimPrefix(argv[0], "--as="), argv[1:]
	}
	if current, former := formerNames[name]; former {
		name = current
	}
	deps := dispatch.Deps{
		Here:       launcherDir(args[0]),
		Lane:       lane.Main,
		Heavy:      func(argv []string) int { return heavy.Main(argv, heavy.Deps{Live: lane.HeavyLive}) },
		Notify:     func(argv []string) int { return notify.Command(argv, notify.Deps{}) },
		RexJob:     func(argv []string) int { return entries.Job("rex").Main(argv) },
		RexService: func(argv []string) int { return entries.Service("rex").Main(argv) },
	}
	switch name {
	case "lane", "lane-heavy", "loomux", "loomux-job", "loomux-service":
		return dispatch.Main(name, argv, deps)
	case "git-ff-default":
		return gitff.Main(argv, gitff.Deps{})
	case entries.RexJob:
		return entries.Job("rex").Main(argv)
	case entries.HerdrJob:
		return entries.Job("herdr").Main(argv)
	case entries.RexService:
		return entries.Service("rex").Main(argv)
	case entries.HerdrService:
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
		"lane-heavy, herdr-job, herdr-service or git-ff-default)\n", name)
	return 2
}

// launcherDir is the directory this launcher was installed under (the Python's Path(__file__).absolute().parent,
// not resolved): from argv[0] when it names a path; for a bare name (run through PATH, as execvp does), the PATH entry
// holding this same executable, else the executable's resolved directory. Never the working directory: a bare
// argv[0]'s filepath.Dir is ".", which would make a herdr-job or herdr-service there run as the Herdr tool.
func launcherDir(arg0 string) string {
	if strings.ContainsRune(arg0, os.PathSeparator) {
		if abs, err := filepath.Abs(filepath.Dir(arg0)); err == nil {
			return abs
		}
		return ""
	}
	self, err := os.Executable()
	if err != nil {
		return ""
	}
	if found := shared.LookPath(arg0); found != "" && filepath.IsAbs(found) && sameFile(found, self) {
		return filepath.Dir(found)
	}
	if resolved, err := filepath.EvalSymlinks(self); err == nil {
		self = resolved
	}
	if !filepath.IsAbs(self) {
		return ""
	}
	return filepath.Dir(self)
}

func sameFile(a, b string) bool {
	first, err := os.Stat(a)
	if err != nil {
		return false
	}
	second, err := os.Stat(b)
	return err == nil && os.SameFile(first, second)
}
