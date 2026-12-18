// Command mux is the mux unit's one binary (Go port, #310): installed once and linked under each launcher name, it
// runs the command its name says (lane, lane-heavy, mux, mux-job, mux-service, herdr-job, herdr-service); an internal
// entry comes as a first argument --as=<entry>: the runners (rex-job, herdr-job, rex-service, herdr-service), which
// is how a runner re-runs this binary, and the hooks (mux-notify: the notifier's harness hooks and its detached
// sender; lane-session: the lane session hook; herdr-autoname and herdr-laneguard: the Herdr plugins). One binary
// keeps the launchers, runners and hooks one install, one version.
//
// Managed by loomatic (mux component); local edits are overwritten on sync.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/whirmill/loomatic/tools/mux/internal/autoname"
	"github.com/whirmill/loomatic/tools/mux/internal/dispatch"
	"github.com/whirmill/loomatic/tools/mux/internal/entries"
	"github.com/whirmill/loomatic/tools/mux/internal/heavy"
	"github.com/whirmill/loomatic/tools/mux/internal/lanesession"
	"github.com/whirmill/loomatic/tools/mux/internal/notify"
)

func main() { os.Exit(run(os.Args)) }

func run(args []string) int {
	name, argv := filepath.Base(args[0]), args[1:]
	if len(argv) > 0 && strings.HasPrefix(argv[0], "--as=") {
		name, argv = strings.TrimPrefix(argv[0], "--as="), argv[1:]
	}
	here := filepath.Dir(args[0])
	if abs, err := filepath.Abs(here); err == nil {
		here = abs
	}
	deps := dispatch.Deps{
		Here:       here,
		Lane:       lane,
		Heavy:      func(argv []string) int { return heavy.Main(argv, heavy.Deps{}) },
		Notify:     func(argv []string) int { return notify.Command(argv, notify.Deps{}) },
		RexJob:     func(argv []string) int { return entries.Job("rex").Main(argv) },
		RexService: func(argv []string) int { return entries.Service("rex").Main(argv) },
	}
	switch name {
	case "lane", "lane-heavy", "mux", "mux-job", "mux-service":
		return dispatch.Main(name, argv, deps)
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
	case autoname.Entry: // the autoname Herdr plugin's hook
		return autoname.Main(autoname.Deps{})
	}
	fmt.Fprintf(os.Stderr, "mux: unknown command name %q (expected lane, lane-heavy, mux, mux-job, mux-service, "+
		"herdr-job or herdr-service)\n", name)
	return 2
}

// lane is the lane engine, ported by the engine lane (tools/mux/internal/lane): until it lands, this binary has none.
func lane(argv []string, backend string) int {
	fmt.Fprintln(os.Stderr, "lane: the lane engine is not in this build yet (Go port #310, the engine's stage); "+
		"nothing was changed")
	return 69
}
