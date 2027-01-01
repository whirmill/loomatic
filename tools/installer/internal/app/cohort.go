package app

// The loomux cohort (#649): the loomux binary (`lane`), the Pi packages that call it and the machine's routing table
// change together. A lane reads the table when it starts and refuses one it does not know, so the table an install
// leaves in effect is loaded by the very loomux that install places, before any configuration is written: the staged
// build, or the verified release's binary, whichever component brings it (mux, herdr, git); the installed lane where
// the run brings none. The effective table is the overlay's routing.toml, else the one already at the path the machine's
// lane reads (unmanaged, XDG_CONFIG_HOME included).
//
// Every refusal comes before anything of the run changes: the renamed GPU kits' directories, the package lists, the
// release's receipt and the configuration all wait for it. One narrow exception, on an explicit install that has no loomux
// to check with yet: it first fetches what one comes from, and only that (fetchLoomux: the pinned Go and the modules, or
// the verified release), into mise's and Go's own directories, and mise itself with Homebrew on a Mac without it; the
// refusal names what was fetched.
//
// The order: loomux, then Pi's files, then the other components, the overlay's table last. A run that should bring
// loomux and cannot (no pinned Go, a module missing from the cache) is refused whole where it would change the Pi
// packages or the table beside the installed lane; where the home has no lane nothing reads the table yet, so only the
// table is held back. A run that leaves the machine's lane as it is (no component of it installs loomux, or lane is a
// file of its own that only mux replaces) has that lane check the overlay's table, and changes the Pi packages only
// beside a lane that is this checkout's loomux. After the sync the lane and the Pi packages on disk are compared with
// what this checkout installs (reportCohort).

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
	"github.com/whirmill/loomatic/tools/installer/internal/gpukit"
	"github.com/whirmill/loomatic/tools/installer/internal/manifest"
	"github.com/whirmill/loomatic/tools/installer/internal/picfg"
	"github.com/whirmill/loomatic/tools/installer/internal/pkglists"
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
	// InstalledLoomux is the machine's loomux, relative to the home.
	InstalledLoomux = ".local/bin/loomux"
	// RoutingCheckTimeout bounds a lane's check of a routing table.
	RoutingCheckTimeout = 30 * time.Second
)

// cohortState is a run's loomux cohort.
type cohortState struct {
	carriers []string // the run's components that install loomux
	stands   bool     // the machine's lane is, or becomes, a file of its own that none of them replaces
	staging  string   // the scratch directory of this run's loomux
	loomux   string   // this checkout's loomux ("" when the run has none)
	origin   string   // where it comes from, for the lines
	fetched  []string // what this run fetched to have it, before the check
	brewed   bool     // mise itself came first, with Homebrew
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

// laneStands reports the machine's lane stays another binary though carriers install loomux: none of them links lane (mux
// does; git and herdr place only the binary), and it is no link to that binary, or one the install turns into a copy.
func (a *App) laneStands(carriers []string) bool {
	lane := filepath.Join(a.Home, InstalledLane)
	if _, err := os.Stat(lane); len(carriers) == 0 || errors.Is(err, os.ErrNotExist) {
		return false // no lane, or a link to nothing: the loomux this run brings is the only one that could read the table
	}
	for _, name := range carriers {
		for _, root := range a.GoSyncRoots(a.Component(name)) {
			if py.Equal(root.Value("source"), LoomuxPackage) && slices.Contains(manifest.GoLinks(root), "~/"+InstalledLane) {
				return false
			}
		}
	}
	// A ~/.local/bin linked into the checkout becomes a real directory before loomux is placed, its own links copied as
	// the files they lead to (MaterializeRepoBackedTargetPath): lane is then the old binary, whatever it linked to. The
	// install lock refuses a link above it.
	if bin := filepath.Dir(lane); isLink(bin) && a.PathResolvesWithinRepo(bin) {
		return true
	}
	// Followed link by link: the run replaces the loomux file itself, so where that one leads does not matter.
	place := func(path string) string {
		return filepath.Join(skills.Resolve(filepath.Dir(path)), filepath.Base(path))
	}
	loomux := place(filepath.Join(a.Home, InstalledLoomux))
	for range 40 {
		if lane = place(lane); lane == loomux {
			return false
		}
		target, err := os.Readlink(lane)
		if err != nil {
			return true
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(lane), target)
		}
		lane = target
	}
	return true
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

// checkWithInstalledLane has the machine's installed lane load the overlay's table: the run does not replace that lane,
// so it stays the one in effect (#415). Without one nothing reads the table; a lane that cannot be told present (any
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
		"run does not replace that lane: a table with roles, classes or keys it does not know needs the "+
		"newer binary, which an install that includes the mux component brings first and checks the table with (%s "+
		"--components mux; docs/orchestration.md, Roles and classes)", table.source, RoutingConfig, lane, why,
		ExplicitInstall)
}

// loomuxReady reports this run can stage its loomux now, with nothing to fetch.
func (a *App) loomuxReady() bool {
	if a.BinarySource() == SourceRelease {
		if !a.SkipDependencyInstall && !a.release.decided {
			return false // an explicit install decides the release by fetching it (PrepareRelease)
		}
		if a.ReleaseBin() != "" {
			return true
		}
	}
	goPath, err := a.MiseGo()
	if err != nil || !executable(goPath) {
		return false
	}
	state := a.goState()
	if state.downloaded {
		return true
	}
	if state.cached == nil {
		cached := gobuild.ModulesCached(goPath, a.RepoRoot, a.env())
		state.cached = &cached
	}
	return *state.cached
}

// fetchLoomux is the part of an explicit install's package step that a loomux comes from, before anything else of it:
// the verified release, else the pinned Go and the modules go.sum pins, and mise itself where the selection's Homebrew
// provides it. It stays in mise's and Go's own directories: no link into ~/.local/bin, no release receipt
// (RecordRelease). The package step then finds it there.
func (a *App) fetchLoomux(components []string) error {
	if a.stubs != nil && a.stubs.PackageLists != nil {
		return nil // the suite's package step is the whole of it
	}
	goPath, err := a.MiseGo()
	if err != nil {
		return err
	}
	release := a.usesRelease(components)
	if (release || !executable(goPath)) && a.LocalCommand("mise") == "" {
		selected := a.PackageSelection(components)
		only := func(source string) []string {
			if slices.Contains(selected[source], "mise") {
				return []string{"mise"}
			}
			return nil
		}
		if err := a.BrewBundle(only("brew")); err != nil {
			return err
		}
		a.cohort.brewed = a.LocalCommand("mise") != ""
		if err := a.CheckDistroPackages(only("distro")); err != nil {
			return err
		}
	}
	pending := slices.Contains(a.PendingPackages, "mise")
	if release && !pending {
		if err := a.PrepareRelease(components); err != nil {
			return err
		}
		if a.release.bin != "" {
			a.cohort.fetched = []string{"the release " + a.release.tag}
			return nil
		}
	}
	if !executable(goPath) && !pending && (!release || a.namesGoKey(components)) {
		if err := a.installMiseKeys([]string{pkglists.Go}, nil); err != nil {
			return err
		}
		a.cohort.fetched = append(a.cohort.fetched, "the pinned Go")
	}
	if err := a.PrefetchGoModules(); err != nil {
		return err
	}
	if a.goState().downloaded {
		a.cohort.fetched = append(a.cohort.fetched, "the Go modules")
	}
	return nil
}

// fetchedNote is what a refusal says this run did fetch, "" when it fetched nothing.
func (a *App) fetchedNote() string {
	var did []string
	if a.cohort.brewed {
		did = append(did, "installed mise with Homebrew")
	}
	if len(a.cohort.fetched) > 0 {
		did = append(did, "fetched "+strings.Join(a.cohort.fetched, " and ")+" to check with, into mise's and Go's own "+
			"directories")
	}
	if len(did) == 0 {
		return ""
	}
	return " (it only " + strings.Join(did, ", then ") + ")"
}

// carriersReady reports a run without a loomux at hand can build or take one after all, saying why not: GoReady's
// line or error, or mise pending (the package step has not said so yet).
func (a *App) carriersReady() (bool, error) {
	goPath, err := a.MiseGo()
	if err != nil {
		return false, err
	}
	if slices.Contains(a.PendingPackages, "mise") && !executable(goPath) && a.ReleaseBin() == "" {
		a.Runner.Log("loomux cannot be built now: mise, which installs the pinned Go, is a distro package this machine " +
			"lacks (installer/linux-packages.txt)")
		return false, nil
	}
	ready := false
	for _, name := range a.cohort.carriers {
		able, err := a.GoReady(name)
		if err != nil {
			return false, err
		}
		ready = ready || able
	}
	return ready, nil
}

// stageLoomux builds this checkout's loomux in a scratch directory, or takes the verified release's: the file the
// components then place (installGoBinary).
func (a *App) stageLoomux() error {
	staging, err := os.MkdirTemp("", "bootstrap-loomux-")
	if err != nil {
		return err
	}
	a.cohort.staging, a.cohort.origin = staging, a.loomuxOrigin()
	if bin := a.ReleaseBin(); bin != "" {
		a.cohort.loomux, err = a.releaseCommand(bin, LoomuxPackage)
	} else {
		a.cohort.loomux, err = a.buildGoBinary(LoomuxPackage, filepath.Join(staging, "loomux"))
	}
	if err != nil {
		return err
	}
	return os.Symlink(a.cohort.loomux, filepath.Join(staging, "lane")) // loomux runs the command its name says
}

// loomuxOrigin is where this run's loomux comes from.
func (a *App) loomuxOrigin() string {
	if a.ReleaseBin() != "" {
		return "from the release " + a.release.tag
	}
	return "built from ./" + LoomuxPackage
}

// cleanCohort removes the run's staged loomux.
func (a *App) cleanCohort() {
	if a.cohort.staging != "" {
		_ = os.RemoveAll(a.cohort.staging)
	}
}

// cohortPackage is one directory of a Pi package that calls loomux.
type cohortPackage struct {
	picfg.Package
	directory string
	kits      bool // where the GPU kits install it (pi-gpu, under PI_CODING_AGENT_DIR)
	pi        bool // where the pi component does
}

// cohortPackages is every place the home may have a Pi package that calls loomux.
func (a *App) cohortPackages(components []string) []cohortPackage {
	installed := filepath.Join(a.Home, picfg.InstalledPackages)
	kits := installed
	// PI_CODING_AGENT_DIR is the user's own: for another --home only a kit this run syncs goes there.
	if agent, err := gpukit.AgentDir(a.Home, a.Lookup); err == nil &&
		(a.IsOwnHome() || len(a.KitComponents(components)) > 0) {
		kits = filepath.Join(agent, "packages")
	}
	gpu := filepath.Base(picfg.GPUPackage)
	var out []cohortPackage
	for _, pkg := range picfg.PackageFiles {
		if !slices.Contains(picfg.LoomuxPackages, pkg.Name) {
			continue
		}
		out = append(out, cohortPackage{pkg, filepath.Join(installed, pkg.Name), pkg.Name == gpu && kits == installed, true})
		if pkg.Name == gpu && kits != installed {
			out = append(out, cohortPackage{pkg, filepath.Join(kits, pkg.Name), true, false})
		}
	}
	return out
}

// present reports any of the package's files is there: a leftover needs no package.json.
func (p cohortPackage) present() bool {
	return slices.ContainsFunc(p.Files, func(name string) bool { return lexists(filepath.Join(p.directory, name)) })
}

// stale reports a file of the package other than this checkout's (a missing one too).
func (a *App) stale(p cohortPackage) bool {
	return slices.ContainsFunc(p.Files, func(name string) bool {
		return !a.FilesMatch(filepath.Join(a.RepoRoot, picfg.PackagesSource, p.Name, name), filepath.Join(p.directory, name))
	})
}

// written reports a run of components installs the package at its directory.
func (a *App) written(p cohortPackage, components []string) bool {
	return p.pi && slices.Contains(components, "pi") || p.kits && len(a.KitComponents(components)) > 0
}

// PiCohortStale is the Pi packages calling loomux that are not this checkout's, by name: those a run of components
// installs, or (left) those it leaves in the home. A home with Pi's loomux client should have them all; any other only
// those it has (a GPU kit's pi-gpu, a leftover).
func (a *App) PiCohortStale(components []string, left bool) []string {
	full := exists(filepath.Join(a.Home, picfg.InstalledPackages, picfg.LoomuxPackages[0], "package.json"))
	var names []string
	for _, pkg := range a.cohortPackages(components) {
		if a.written(pkg, components) == left || (left && !pkg.present() && !(full && pkg.pi)) || !a.stale(pkg) {
			continue
		}
		names = append(names, pkg.Name)
	}
	return Dedupe(names)
}

// hasPiCohort reports the home has a Pi package that calls loomux, whichever.
func (a *App) hasPiCohort(components []string) bool {
	return slices.ContainsFunc(a.cohortPackages(components), cohortPackage.present)
}

// hasLoomux reports the home has a loomux, under its own name or lane's.
func (a *App) hasLoomux() bool {
	return lexists(filepath.Join(a.Home, InstalledLane)) || lexists(filepath.Join(a.Home, InstalledLoomux))
}

// cohortInstall is the explicit install that brings the whole cohort: mux, pi where the run or the home has it, and the
// GPU kits that install pi-gpu, the run's or (with nothing but pi-gpu there) the home's.
func (a *App) cohortInstall(components []string) string {
	names, kits := []string{"mux"}, a.KitComponents(components)
	pi := slices.Contains(components, "pi")
	for _, pkg := range a.cohortPackages(components) {
		pi = pi || (pkg.Name != filepath.Base(picfg.GPUPackage) && pkg.present())
	}
	if !pi && len(kits) == 0 {
		kits = slices.DeleteFunc(a.KitComponents(a.Components().Keys()), func(name string) bool { return !a.HasComponent(name) })
	}
	if pi || len(kits) == 0 && a.hasPiCohort(components) {
		names = append(names, "pi")
	}
	return ExplicitInstall + " --components " + strings.Join(append(names, kits...), ",")
}

// gateCohort checks the routing table this install leaves in effect with the lane it leaves in effect, and refuses a run
// that would change part of the cohort only. It runs once, before anything of the run is changed (fetchLoomux: what it
// may fetch first).
func (a *App) gateCohort(components []string) error {
	state := &a.cohort
	state.carriers = a.loomuxCarriers(components)
	state.stands = a.laneStands(state.carriers)
	if len(state.carriers) == 0 || state.stands {
		return a.gateStandingLane(components)
	}
	table, err := a.effectiveRouting()
	if err != nil {
		return err
	}
	if a.Runner.DryRun {
		if table != nil {
			a.Runner.Logf("Would check the routing table %s with the loomux this install brings, before anything is "+
				"written (a dry run builds none)", table.source)
		}
		return nil
	}
	ready := a.loomuxReady()
	if ready || !a.SkipDependencyInstall {
		if err := a.leftBehind(components, table); err != nil {
			return err
		}
	}
	if !ready {
		if table == nil && (!a.hasLoomux() || len(a.PiCohortStale(withoutKits(a, components), false)) == 0) {
			return nil // nothing to check or to refuse: the package step brings loomux, or its component is skipped
		}
		if err := a.selectionPreflight(components)(); err != nil {
			return err
		}
		if !a.SkipDependencyInstall {
			if err := a.fetchLoomux(components); err != nil {
				return err
			}
		}
		if ready, err = a.carriersReady(); err != nil {
			return err
		}
	}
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
			"file or configuration was changed%s. Fix the table, check it with `lane route` and rerun "+
			"(docs/orchestration.md, Roles and classes)", table.source, state.origin, why, a.fetchedNote())
	}
	a.Runner.Logf("Routing table %s: accepted by the lane this install brings (loomux %s)", table.source, state.origin)
	return nil
}

// leftBehind refuses a run that would bring loomux and a new table beside Pi packages of another checkout it leaves as
// they are. It needs no loomux, so it comes before any is fetched.
func (a *App) leftBehind(components []string, table *routingTable) error {
	if table == nil || !table.changes {
		return nil
	}
	stale := a.PiCohortStale(components, true)
	if len(stale) == 0 {
		return nil
	}
	return runner.Errorf("routing table: this run would install loomux and the overlay's %s, but leave this home's "+
		"Pi packages %s as another checkout installed them (no selected component installs them); nothing was changed. "+
		"Run %s%s", table.source, strings.Join(stale, ", "), a.cohortInstall(components), a.leftoverNote(components, stale))
}

// leftoverNote is where the stale packages this run leaves are, for a machine that no longer uses them: nothing
// uninstalls them.
func (a *App) leftoverNote(components, stale []string) string {
	var directories []string
	for _, pkg := range a.cohortPackages(components) {
		if slices.Contains(stale, pkg.Name) && !a.written(pkg, components) && pkg.present() {
			directories = append(directories, pkg.directory)
		}
	}
	if len(directories) == 0 {
		return ""
	}
	return ", or remove " + strings.Join(directories, ", ") + " if this machine no longer uses them"
}

// gateStandingLane is the gate of a run that leaves the machine's lane as it is. That lane checks the overlay's table.
// The Pi packages change only beside a lane that is this checkout's loomux, byte for byte (Go builds are
// reproducible), never on trust.
func (a *App) gateStandingLane(components []string) error {
	if a.overlayRouting() != nil {
		table, err := a.effectiveRouting()
		if err != nil {
			return err
		}
		if err := a.checkWithInstalledLane(table); err != nil {
			return err
		}
	}
	stale := a.PiCohortStale(components, false)
	if len(stale) == 0 || !a.hasLoomux() {
		return nil
	}
	lane := filepath.Join(a.Home, InstalledLane)
	if !lexists(lane) {
		lane = filepath.Join(a.Home, InstalledLoomux)
	}
	if a.Runner.DryRun {
		a.Runner.Logf("Would check that %s is this checkout's loomux before changing the Pi packages %s (a dry run builds "+
			"none)", lane, strings.Join(stale, ", "))
		return nil
	}
	ready := a.loomuxReady()
	if !ready && !a.SkipDependencyInstall && slices.ContainsFunc(components, func(name string) bool {
		return a.Components().Has(name) && len(a.GoSyncRoots(a.Component(name))) > 0
	}) {
		if err := a.selectionPreflight(components)(); err != nil {
			return err
		}
		if err := a.fetchLoomux(components); err != nil {
			return err
		}
		ready = a.loomuxReady()
	}
	why := "is not this checkout's loomux, and this run does not replace it"
	if ready {
		if err := a.stageLoomux(); err != nil {
			return err
		}
		same, err := sameContent(lane, a.cohort.loomux)
		if err != nil || same {
			return err
		}
	} else {
		// Without its Go a GPU kit is not synced either: only Pi's own files would change.
		if stale = a.PiCohortStale(withoutKits(a, components), false); len(stale) == 0 {
			return nil
		}
		why = "is not replaced by this run, which cannot build this checkout's loomux to compare it with (no pinned Go " +
			"with its modules, no verified release)"
	}
	return runner.Errorf("this run would change the Pi packages %s beside a lane of another checkout: %s %s. They change "+
		"together or not at all, so nothing was changed%s. Run %s", strings.Join(stale, ", "), lane, why, a.fetchedNote(),
		a.cohortInstall(components))
}

// withoutKits is components without the GPU kits.
func withoutKits(a *App, components []string) []string {
	kits := a.KitComponents(components)
	return slices.DeleteFunc(slices.Clone(components), func(name string) bool { return slices.Contains(kits, name) })
}

// sameContent reports the file installed (its links followed) holds what want does; one that cannot be read does not.
func sameContent(installed, want string) (bool, error) {
	wanted, err := os.ReadFile(want)
	if err != nil {
		return false, err
	}
	current, err := os.ReadFile(installed)
	return err == nil && bytes.Equal(current, wanted), nil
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
	if stale := a.PiCohortStale(withoutKits(a, components), false); len(stale) > 0 { // a kit needs the same Go
		pieces = append(pieces, "the Pi packages "+strings.Join(stale, ", "))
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
	lane := filepath.Join(a.Home, InstalledLane)
	writes := slices.ContainsFunc(a.cohortPackages(components), func(pkg cohortPackage) bool { return a.written(pkg, components) })
	if a.Runner.DryRun || (len(a.cohort.carriers) == 0 && !writes) || !a.hasPiCohort(components) || !lexists(lane) {
		return nil
	}
	if a.cohort.loomux == "" && a.goState().installed[filepath.Join(a.Home, InstalledLoomux)] == LoomuxPackage {
		a.cohort.loomux, a.cohort.origin = filepath.Join(a.Home, InstalledLoomux), a.loomuxOrigin()
	}
	var wrong []string
	if a.cohort.loomux != "" {
		same, err := sameContent(lane, a.cohort.loomux)
		if err != nil {
			return err
		}
		if !same {
			wrong = append(wrong, lane+" is not the loomux this run installed")
		}
	}
	left := a.PiCohortStale(components, true)
	if stale := Dedupe(append(a.PiCohortStale(components, false), left...)); len(stale) > 0 {
		wrong = append(wrong, "the Pi packages "+strings.Join(stale, ", ")+" are not this checkout's")
	}
	switch {
	case a.cohort.loomux == "":
		// Nothing says which checkout the lane is of, so a package other than this one's (a kit skipped with its Go
		// commands, a leftover) proves no mismatch.
		a.Runner.Logf("lane and Pi packages not verified as a pair: this run installed no loomux to compare %s with; "+
			"run %s", lane, a.cohortInstall(components))
	case len(wrong) > 0:
		message := fmt.Sprintf("lane and Pi packages do not match: %s; run %s%s", strings.Join(wrong, "; "),
			a.cohortInstall(components), a.leftoverNote(components, left))
		if a.SkipDependencyInstall {
			a.configurationStarted = false // everything was synced: RecoveryNote has nothing to say
			return runner.Errorf("%s", message)
		}
		a.Runner.Log(message)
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
