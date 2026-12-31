package app

// The loomux cohort (#649): the loomux binary (`lane`), the Pi packages that call it and the machine's routing table
// change together. A lane reads the table when it starts and refuses one it does not know, so the table an install
// leaves in effect is loaded by the very loomux that install places, before any configuration is written: the staged
// build, or the verified release's binary, whichever component brings it (mux, herdr, git); the installed lane where
// the run brings none. The effective table is the overlay's routing.toml, else the one already at the path the machine's
// lane reads (unmanaged, XDG_CONFIG_HOME included).
//
// The order: loomux, then Pi's files, then the other components, the overlay's table last. A run that should bring
// loomux and cannot (no pinned Go, a module missing from the cache) is refused whole where it would change the Pi
// packages or the table beside the installed lane; where the home has no lane nothing reads the table yet, so only the
// table is held back. After the sync the lane and the Pi packages on disk are compared with what this checkout installs
// (reportCohort).

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/whirmill/loomatic/tools/installer/internal/gobuild"
	"github.com/whirmill/loomatic/tools/installer/internal/picfg"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/runner"
	"github.com/whirmill/loomatic/tools/installer/internal/skills"
)

const (
	// LoomuxPackage is the command package of loomux, whose `lane` name reads the routing table.
	LoomuxPackage = "tools/loomux/cmd/loomux"
	// RoutingConfig is the overlay target of the routing table.
	RoutingConfig = "~/.config/loomux/routing.toml"
	// InstalledLane is the machine's `lane` (the mux component's link to loomux), relative to the home.
	InstalledLane = ".local/bin/lane"
	// RoutingCheckTimeout bounds a lane's check of a routing table.
	RoutingCheckTimeout = 30 * time.Second
)

// cohortState is a run's loomux cohort.
type cohortState struct {
	carriers []string // the run's components that install loomux
	staging  string   // the scratch directory of this run's loomux
	loomux   string   // the loomux this run installs ("" when it brings none)
	origin   string   // where it comes from, for the lines
	checked  bool     // the gate has decided
	withheld bool     // the overlay's table waits for a loomux to check it
}

// routingTable is the routing table an install leaves in effect.
type routingTable struct {
	source  string // the overlay's file, or the table itself
	content []byte
	overlay bool
	changes bool // this run would write it
}

// loomuxCarriers is those of components that install loomux on this platform, one stopped for want of its Go (mux:
// GoOnly) included: the run should bring loomux and cannot.
func (a *App) loomuxCarriers(components []string) []string {
	var out []string
	for _, name := range components {
		config, ok := a.Components().Value(name).(*py.Object)
		if !ok {
			continue
		}
		if slices.ContainsFunc(a.GoSyncRoots(config), func(root *py.Object) bool {
			return py.Equal(root.Value("source"), LoomuxPackage)
		}) {
			out = append(out, name)
		}
	}
	return out
}

// unmanagedRouting is the path the machine's lane reads its table at (loomux's ConfigFile). An XDG_CONFIG_HOME outside
// a --home that is not this user's own belongs to another home: that home's ~/.config is read.
func (a *App) unmanagedRouting() (string, error) {
	fallback := filepath.Join(a.Home, RoutingConfig[2:])
	base := a.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		return fallback, nil
	}
	if !filepath.IsAbs(base) {
		return "", runner.Errorf("routing table: XDG_CONFIG_HOME must be absolute (it is %s), so the table lane reads "+
			"cannot be told; nothing was changed", filepath.Clean(base))
	}
	target := filepath.Join(base, "loomux/routing.toml")
	if !a.IsOwnHome() && !IsRelativeTo(skills.Resolve(target), skills.Resolve(a.Home)) {
		return fallback, nil
	}
	return target, nil
}

// effectiveRouting is the table this install leaves in effect: the overlay's, else the machine's own; nil without one.
func (a *App) effectiveRouting() (*routingTable, error) {
	if item := a.overlayRouting(); item != nil {
		current, ok := CurrentBytes(item.Target)
		return &routingTable{item.Source, item.Content, true, !ok || !bytes.Equal(current, item.Content)}, nil
	}
	path, err := a.unmanagedRouting()
	if err != nil {
		return nil, err
	}
	content, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, runner.Errorf("routing table: %s cannot be read (%s), so it cannot be checked; nothing was changed",
			path, py.OSErrorText(err))
	}
	return &routingTable{source: path, content: content}, nil
}

// overlayRouting is the overlay's routing table, nil without one.
func (a *App) overlayRouting() *OverlayFile {
	if a.Overlay != nil {
		for index := range a.Overlay.Files {
			if a.Overlay.Files[index].TargetName == RoutingConfig {
				return &a.Overlay.Files[index]
			}
		}
	}
	return nil
}

// refusedBy has lane load content (`lane route --json` on a copy in a temporary configuration directory, read-only):
// why it refuses it, "" when it loads. The check runs with the installer's PATH.
func (a *App) refusedBy(lane, source string, content []byte) (string, error) {
	scratch, err := os.MkdirTemp("", "loomatic-routing-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(scratch)
	config, state := filepath.Join(scratch, "config"), filepath.Join(scratch, "state")
	table := filepath.Join(config, "loomux", "routing.toml")
	for _, directory := range []string{filepath.Dir(table), state} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			return "", err
		}
	}
	if err := os.WriteFile(table, content, 0o600); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(a.ctx, RoutingCheckTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, lane, "route", "--json")
	cmd.Env = []string{"HOME=" + a.Home, "PATH=" + a.Getenv("PATH"), "XDG_CONFIG_HOME=" + config,
		"XDG_STATE_HOME=" + state, "TMPDIR=" + scratch}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err = cmd.Run()
	if err == nil {
		return "", nil
	}
	why := strings.TrimSpace(strings.ReplaceAll(stderr.String(), table, source))
	if why == "" {
		why = err.Error()
	}
	if len(why) > 800 {
		why = why[:800] + "..."
	}
	return why, nil
}

// checkWithInstalledLane has the machine's installed lane load the overlay's table: the run brings no loomux, so that
// lane stays the one in effect (#415). Without one nothing reads the table; a lane that cannot be told present (any
// other stat error) or is no file is refused, never skipping the check.
func (a *App) checkWithInstalledLane(table *routingTable) error {
	lane := filepath.Join(a.Home, InstalledLane)
	info, err := os.Stat(lane)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !info.Mode().IsRegular() {
		why := "it is no file"
		if err != nil {
			why = err.Error()
		}
		return runner.Errorf("overlay: %s (for %s) cannot be checked by this machine's lane (%s): %s; nothing was "+
			"written", table.source, RoutingConfig, lane, why)
	}
	why, err := a.refusedBy(lane, table.source, table.content)
	if err != nil || why == "" {
		return err
	}
	return runner.Errorf("overlay: %s (for %s) is refused by this machine's lane (%s): %s; nothing was written. This "+
		"run does not install loomux, so that lane stays: a table with roles, classes or keys it does not know needs the "+
		"newer binary, which an install that includes the mux component brings first and checks the table with (%s "+
		"--components mux; docs/orchestration.md, Roles and classes)", table.source, RoutingConfig, lane, why,
		ExplicitInstall)
}

// loomuxBuildable reports this run can stage its loomux already, deciding and logging nothing: false leaves it to the
// gate after the package step.
func (a *App) loomuxBuildable() bool {
	if a.BinarySource() == SourceRelease {
		return a.SkipDependencyInstall && a.ReleaseBin() != "" // an explicit install's package step decides the release
	}
	goPath, err := a.MiseGo()
	if err != nil || !executable(goPath) {
		return false
	}
	state := a.goState()
	if state.cached == nil {
		cached := gobuild.ModulesCached(goPath, a.RepoRoot, a.env())
		state.cached = &cached
	}
	return *state.cached
}

// stageLoomux builds this run's loomux in a scratch directory, or takes the verified release's: the file the
// components then place (installGoBinary).
func (a *App) stageLoomux() error {
	staging, err := os.MkdirTemp("", "bootstrap-loomux-")
	if err != nil {
		return err
	}
	a.cohort.staging = staging
	if bin := a.ReleaseBin(); bin != "" {
		a.cohort.origin = "from the release " + a.release.tag
		a.cohort.loomux, err = a.releaseCommand(bin, LoomuxPackage)
	} else {
		a.cohort.origin = "built from ./" + LoomuxPackage
		a.cohort.loomux, err = a.buildGoBinary(LoomuxPackage, filepath.Join(staging, "loomux"))
	}
	if err != nil {
		return err
	}
	return os.Symlink(a.cohort.loomux, filepath.Join(staging, "lane")) // loomux runs the command its name says
}

// cleanCohort removes the run's staged loomux.
func (a *App) cleanCohort() {
	if a.cohort.staging != "" {
		_ = os.RemoveAll(a.cohort.staging)
	}
}

// PiCohortStale is the Pi packages that call loomux with a file in the home other than this checkout's.
func (a *App) PiCohortStale() []string {
	var stale []string
	for _, pkg := range picfg.PackageFiles {
		if !slices.Contains(picfg.LoomuxPackages, pkg.Name) {
			continue
		}
		for _, name := range pkg.Files {
			if !a.FilesMatch(filepath.Join(a.RepoRoot, picfg.PackagesSource, pkg.Name, name),
				filepath.Join(a.Home, picfg.InstalledPackages, pkg.Name, name)) {
				stale = append(stale, pkg.Name)
				break
			}
		}
	}
	return stale
}

// hasPiCohort reports the home has Pi's loomux client.
func (a *App) hasPiCohort() bool {
	return exists(filepath.Join(a.Home, picfg.InstalledPackages, picfg.LoomuxPackages[0], "package.json"))
}

// hasLoomux reports the home has a loomux, under its own name or lane's.
func (a *App) hasLoomux() bool {
	return lexists(filepath.Join(a.Home, InstalledLane)) || lexists(filepath.Join(a.Home, ".local/bin/loomux"))
}

// cohortInstall is the explicit install that brings the whole cohort.
func (a *App) cohortInstall(components []string) string {
	names := "mux"
	if slices.Contains(components, "pi") || a.hasPiCohort() {
		names = "mux,pi"
	}
	return ExplicitInstall + " --components " + names
}

// gateCohort checks the routing table this install leaves in effect with the loomux it installs, before any
// configuration is written, and refuses a run that would change part of the cohort only. It runs twice, early (before
// the package step: true) and after it, and decides once: early whenever that loomux can be had already.
func (a *App) gateCohort(components []string, early bool) error {
	state := &a.cohort
	if state.checked {
		return nil
	}
	state.carriers = a.loomuxCarriers(components)
	if len(state.carriers) == 0 {
		state.checked = true
		if a.overlayRouting() == nil {
			return nil // this run changes neither the lane nor its table
		}
		table, err := a.effectiveRouting()
		if err != nil {
			return err
		}
		return a.checkWithInstalledLane(table)
	}
	table, err := a.effectiveRouting()
	if err != nil {
		return err
	}
	if a.Runner.DryRun {
		state.checked = true
		if table != nil {
			a.Runner.Logf("Would check the routing table %s with the loomux this install brings, before anything is "+
				"written (a dry run builds none)", table.source)
		}
		return nil
	}
	ready := false
	if early {
		if ready = a.loomuxBuildable(); !ready {
			return nil
		}
	} else {
		for _, name := range state.carriers {
			able, err := a.GoReady(name)
			if err != nil {
				return err
			}
			ready = ready || able
		}
	}
	state.checked = true
	if !ready {
		return a.withoutLoomux(components, table)
	}
	if err := a.stageLoomux(); err != nil {
		return err
	}
	if table == nil {
		return nil
	}
	why, err := a.refusedBy(filepath.Join(state.staging, "lane"), table.source, table.content)
	if err != nil {
		return err
	}
	if why != "" {
		return runner.Errorf("routing table: %s is refused by the lane this install brings (loomux %s): %s; no binary, Pi "+
			"file or configuration was changed. Fix the table, check it with `lane route` and rerun "+
			"(docs/orchestration.md, Roles and classes)", table.source, state.origin, why)
	}
	a.Runner.Logf("Routing table %s: accepted by the lane this install brings (loomux %s)", table.source, state.origin)
	if table.changes && !slices.Contains(components, "pi") && a.hasPiCohort() {
		if stale := a.PiCohortStale(); len(stale) > 0 {
			return runner.Errorf("routing table: this run would install loomux and the overlay's %s, but leave this home's "+
				"Pi packages %s as another checkout installed them (the pi component is not selected); nothing was changed. "+
				"Run %s", table.source, strings.Join(stale, ", "), a.cohortInstall(components))
		}
	}
	return nil
}

// withoutLoomux is the gate of a run whose loomux cannot be had: refused where it would change the Pi packages or the
// table beside the installed lane; a home with no lane only has its table held back.
func (a *App) withoutLoomux(components []string, table *routingTable) error {
	changes := table != nil && table.changes
	if !a.hasLoomux() {
		if changes {
			a.cohort.withheld = true
			a.Runner.Logf("Overlay file %s held back: this run brings no loomux to check the routing table with, and the "+
				"home has none; %s installs both", table.source, a.cohortInstall(components))
		}
		return nil
	}
	var pieces []string
	if slices.Contains(components, "pi") {
		if stale := a.PiCohortStale(); len(stale) > 0 {
			pieces = append(pieces, "the Pi packages "+strings.Join(stale, ", "))
		}
	}
	if changes {
		pieces = append(pieces, "the routing table (from "+table.source+")")
	}
	if len(pieces) > 0 {
		return runner.Errorf("loomux cannot be installed by this run (the line above says why), and it would change %s "+
			"beside the installed lane: they change together or not at all, so nothing was changed. Run %s",
			strings.Join(pieces, " and "), a.cohortInstall(components))
	}
	if table != nil && table.overlay {
		return a.checkWithInstalledLane(table)
	}
	return nil
}

// cohortOrder is order with the cohort first: the first component that installs loomux, then Pi.
func (a *App) cohortOrder(order []string) []string {
	if len(a.cohort.carriers) == 0 || !slices.Contains(order, "pi") {
		return order
	}
	first := slices.IndexFunc(order, func(name string) bool { return slices.Contains(a.cohort.carriers, name) })
	if first < 0 {
		return order
	}
	out := []string{order[first], "pi"}
	for index, name := range order {
		if index != first && name != "pi" {
			out = append(out, name)
		}
	}
	return out
}

// ApplyRouting writes the overlay's routing table, last: loomux and Pi's files are in place.
func (a *App) ApplyRouting() error {
	item := a.overlayRouting()
	if item == nil || a.cohort.withheld {
		return nil
	}
	return a.applyOverlayFiles([]OverlayFile{*item})
}

// reportCohort compares the home's lane and Pi packages with this checkout's after a run that synced either: one line
// says they match or cannot be told. A mismatch is a line on an explicit install and an error on the configuration-only
// sync, whose caller (forge-task finish) would otherwise report success.
func (a *App) reportCohort(components []string) error {
	pi := slices.Contains(components, "pi")
	if a.Runner.DryRun || (len(a.cohort.carriers) == 0 && !pi) || !a.hasPiCohort() ||
		!lexists(filepath.Join(a.Home, InstalledLane)) {
		return nil
	}
	lane := filepath.Join(a.Home, InstalledLane)
	var wrong []string
	if a.cohort.loomux != "" {
		want, err := os.ReadFile(a.cohort.loomux)
		if err != nil {
			return err
		}
		if installed, err := os.ReadFile(lane); err != nil || !bytes.Equal(installed, want) {
			wrong = append(wrong, lane+" is not the loomux this run installed")
		}
	}
	if stale := a.PiCohortStale(); len(stale) > 0 {
		wrong = append(wrong, "the Pi packages "+strings.Join(stale, ", ")+" are not this checkout's")
	}
	switch {
	case len(wrong) > 0:
		message := fmt.Sprintf("lane and Pi packages do not match: %s; run %s", strings.Join(wrong, "; "),
			a.cohortInstall(components))
		if a.SkipDependencyInstall {
			a.configurationStarted = false // everything was synced: RecoveryNote has nothing to say
			return runner.Errorf("%s", message)
		}
		a.Runner.Log(message)
	case a.cohort.loomux == "":
		a.Runner.Logf("lane and Pi packages not verified as a pair: this run installed no loomux to compare %s with; "+
			"run %s", lane, a.cohortInstall(components))
	default:
		a.Runner.Logf("lane and Pi packages match: both are this checkout's (loomux %s)", a.cohort.origin)
	}
	return nil
}

// buildGoBinary builds pkg with the pinned Go into output.
func (a *App) buildGoBinary(pkg, output string) (string, error) {
	goPath, err := a.MiseGo()
	if err != nil {
		return "", err
	}
	built, err := gobuild.BuildBinary(goPath, a.RepoRoot, pkg, output, a.env(), a.Runner.Run)
	var buildError *gobuild.Error
	if err != nil && as(err, &buildError) {
		return "", runner.Errorf("%s", buildError.Message)
	}
	return built, err
}
