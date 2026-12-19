// Package bootstrap is the installer's command line over the install app (the Python's bootstrap.py): install,
// doctor, preview and list.
package bootstrap

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/whirmill/loomatic/internal/cli"
	"github.com/whirmill/loomatic/tools/installer/internal/app"
	"github.com/whirmill/loomatic/tools/installer/internal/manifest"
	"github.com/whirmill/loomatic/tools/installer/internal/paths"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/runner"
	"github.com/whirmill/loomatic/tools/installer/internal/skills"
	"github.com/whirmill/loomatic/tools/installer/internal/tui"
)

// SelectionAborted is the selector left without applying.
type SelectionAborted struct{ Message string }

func (e *SelectionAborted) Error() string { return e.Message }

// Deps is what a run reads from its process.
type Deps struct {
	App   app.Deps
	Root  string // the checkout it installs from
	Prog  string // the program name in usage lines
	Stdin io.Reader
	// Selector runs the interactive selector (nil: the terminal one when stdin and stdout are terminals).
	Selector func(model *tui.Model) ([]string, error)
	// Interactive reports a terminal on both ends (nil: tui.ShouldLaunch's check).
	Interactive func() bool
}

func (d Deps) lookup(name string) (string, bool) {
	if d.App.Environ == nil {
		return os.LookupEnv(name)
	}
	prefix := name + "="
	for index := len(d.App.Environ) - 1; index >= 0; index-- {
		if strings.HasPrefix(d.App.Environ[index], prefix) {
			return d.App.Environ[index][len(prefix):], true
		}
	}
	return "", false
}

func (d Deps) stdout() io.Writer {
	if d.App.Stdout != nil {
		return d.App.Stdout
	}
	return os.Stdout
}

func (d Deps) stderr() io.Writer {
	if d.App.Stderr != nil {
		return d.App.Stderr
	}
	return os.Stderr
}

// Args is the parsed command line.
type Args struct {
	Command                         string
	Home                            string
	HomeGiven                       bool
	Packages, Dependencies          *string
	SkipDependencyInstall, DryRun   bool
	Yes, PinSelection, UnpinSelect  bool
	Profile, Overlay, OverlayMachin *string
	MuxBackend                      string
	BinarySource                    string
	Format, Kind                    string
}

func optional(target **string) *string {
	value := new(string)
	*target = value
	return value
}

// Parse is parse_args: the four subcommands, an empty command line being install.
func Parse(argv []string, deps Deps) (*Args, int, bool) {
	prog := deps.Prog
	if prog == "" {
		prog = "sync"
	}
	args := &Args{Format: "text", Kind: "all"}
	isPreview := (len(argv) > 0 && argv[0] == "preview") || (len(argv) > 1 && argv[0] == "--" && argv[1] == "preview")
	homeDefault := ""
	if !isPreview {
		homeDefault = userHome(deps)
	}
	parser := cli.New(prog, "Loomatic bootstrap.")
	parser.Stdout, parser.Stderr = deps.stdout(), deps.stderr()
	var packages, dependencies, profile, overlay, overlayMachine, components, previewHome string
	install := parser.Command("install", "Install the selected components' packages and sync their files.")
	var installHome, doctorHome string
	homeInstall := install.String(&installHome, "Target home directory.", "--home")
	packagesInstall := install.String(&packages, "Space or comma separated component names.", "--packages",
		"--components")
	dependenciesInstall := install.String(&dependencies, "Retired dependency names only ([retired.dependencies]; "+
		"the dependency engine is retired): each selects the components carrying it now, with a deprecation line; "+
		"none selects nothing.", "--dependencies")
	install.Flag(&args.SkipDependencyInstall, "Configuration only: sync the files of the machine's selection "+
		"(without --components, the pinned selection or the defaults, every installed opt-in component and the "+
		"remembered overlay's selection) and run no package effect (no package list or npm ci); "+
		"each skipped one is named with the explicit command that runs it.", "--skip-dependency-install")
	profileOption := install.String(&profile, "The install profile (installer/profiles/NAME.toml), recorded in the "+
		"install record so later installs without --profile reapply it (default: the recorded one, else full). "+
		"full: every component, the platform defaults. access-only: a home-only host without root, the zsh "+
		"configuration started from ~/.bash_profile and nothing else (no package step, fetch or root command); "+
		"zsh, antidote, Rex and Herdr are manual steps (docs/bootstrap.md).", "--profile").Metavar("NAME")
	install.Flag(&args.DryRun, "Log planned actions; planning still reads local files and can run commands. Use "+
		"preview for a metadata-only view.", "--dry-run")
	install.Flag(&args.Yes, "Accept defaults without interactive TUI.", "--yes")
	overlayOption := install.String(&overlay, "Install the machine-local files listed in "+
		"PATH/loomatic-overlay.toml (a directory of your own, outside this repository) over the managed baseline, "+
		"add its [selection] of optional components (and those its retired dependency names carry) to the "+
		"defaults (unless --components/--dependencies give the list), and remember PATH in the install record so "+
		"later installs, configuration-only ones included, reapply it; `none` forgets it. See docs/bootstrap.md, "+
		"Overlay.", "--overlay").Metavar("PATH")
	machineOption := install.String(&overlayMachine, "Also apply the overlay's [machines.LABEL.files] and "+
		"[machines.LABEL.selection] sections (remembered with the overlay).", "--overlay-machine").Metavar("LABEL")
	pin := install.Flag(&args.PinSelection, "Record the --components list as this machine's pinned selection in "+
		"the install record: later installs without --components select it instead of the platform defaults (an "+
		"overlay's selection still adds to it).", "--pin-selection")
	unpin := install.Flag(&args.UnpinSelect, "Forget the pinned selection: this install and later ones select the "+
		"platform defaults.", "--unpin-selection")
	install.Exclusive(pin, unpin)
	install.String(&args.MuxBackend, "Write backend = rex|herdr to ${XDG_CONFIG_HOME:-~/.config}/loomux/config.toml: "+
		"this machine's multiplexer outside a Rex or Herdr session (inside one, the session decides), and the "+
		"backend component its default selection installs (one backend per machine; the other is opt-in, and a "+
		"backend the home has stays). Without it, the remembered overlay's mux config, else the existing file, "+
		"says which; with none, the interactive selector asks, and --yes installs no backend and says how to "+
		"choose. On Linux, Herdr is the local terminal UI and Rex a server. Same file as `loomux backend set` "+
		"(docs/loomux.md, Backend choice).", "--mux-backend").Choices(app.MuxBackends...)
	install.String(&args.BinarySource, "Where Loomatic's Go commands come from, recorded in the install record so "+
		"later installs, the configuration-only sync included, reapply it (default: the recorded one, else source). "+
		"source: built from this checkout with the pinned Go. release: the release whose tag is exactly this "+
		"checkout's commit, installed with mise (github:whirmill/loomatic) and checked against its SHA256SUMS and "+
		"provenance attestation; on any other commit they build with the pinned Go where it is, else the install "+
		"stops (exit 69). See docs/bootstrap.md, Binary source.", "--binary-source").Choices(app.BinarySources...)

	doctor := parser.Command("doctor", "Validate manifest and platform state.")
	homeDoctor := doctor.String(&doctorHome, "Target home directory.", "--home")
	componentsDoctor := doctor.String(&components, "Space or comma separated component names; use none to skip "+
		"component checks.", "--components")
	dependenciesDoctor := doctor.String(&dependencies, "Retired dependency names only: their deprecation line "+
		"(doctor checks no component for them); none is accepted.", "--dependencies")
	doctor.String(&args.Format, "", "--format").Choices("text", "json")

	preview := parser.Command("preview", "Describe a selection from metadata without inspecting the target home.")
	homePreview := preview.String(&previewHome, "Target home for displaying paths (not inspected; defaults to "+
		"$HOME).", "--home")
	packagesPreview := preview.String(&packages, "Space or comma separated component names.", "--packages",
		"--components")
	dependenciesPreview := preview.String(&dependencies, "Retired dependency names only ([retired.dependencies]; "+
		"the dependency engine is retired): each selects the components carrying it now, with a deprecation line; "+
		"none selects nothing.", "--dependencies")
	preview.String(&args.Format, "", "--format").Choices("text", "json")

	list := parser.Command("list", "List manifest items.")
	list.String(&args.Kind, "", "--kind").Choices("components", "all")
	list.String(&args.Format, "", "--format").Choices("text", "json")

	onlyDashes := true
	for _, arg := range argv {
		if arg != "--" {
			onlyDashes = false
		}
	}
	if onlyDashes {
		argv = append([]string{"install"}, argv...)
	}
	if code, ok := parser.Run(argv); !ok {
		return nil, code, false
	}
	chosen := parser.Chosen()
	args.Command = chosen.Name()
	take := func(option *cli.Option, value string) *string {
		if option.Given() {
			return &value
		}
		return nil
	}
	switch args.Command {
	case "install":
		args.Packages, args.Dependencies = take(packagesInstall, packages), take(dependenciesInstall, dependencies)
		args.Profile, args.Overlay = take(profileOption, profile), take(overlayOption, overlay)
		args.OverlayMachin = take(machineOption, overlayMachine)
		args.Home, args.HomeGiven = homeDefault, homeInstall.Given()
		if homeInstall.Given() {
			args.Home = installHome
		}
	case "doctor":
		args.Packages, args.Dependencies = take(componentsDoctor, components), take(dependenciesDoctor, dependencies)
		args.Home, args.HomeGiven = homeDefault, homeDoctor.Given()
		if homeDoctor.Given() {
			args.Home = doctorHome
		}
	case "preview":
		args.Packages, args.Dependencies = take(packagesPreview, packages), take(dependenciesPreview, dependencies)
		home, _ := deps.lookup("HOME")
		if homePreview.Given() {
			home = previewHome
		}
		if home == "" && !homePreview.Given() {
			preview.PrintError("--home is required when HOME is unset")
			return nil, cli.ExitUsage, false
		}
		args.Home, args.HomeGiven = home, true
	}
	if args.Command != "list" {
		// An absolute home, never resolved (its spelling stays the user's).
		args.Home = absolute(args.Home)
	}
	return args, 0, true
}

// userHome is Path.home(): $HOME, else the password database's.
func userHome(deps Deps) string {
	if home, ok := deps.lookup("HOME"); ok {
		return home
	}
	if deps.App.UserHome != "" {
		return deps.App.UserHome
	}
	return app.PasswdHome()
}

// absolute is os.path.abspath (Path("") is ".").
func absolute(path string) string {
	if path == "" {
		path = "."
	}
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	cwd, _ := os.Getwd()
	return filepath.Join(cwd, path)
}

// PrintList prints the manifest's components.
func PrintList(out io.Writer, a *app.App, format string) {
	components := py.NewObject()
	for _, name := range a.Components().Keys() {
		config := a.Component(name)
		components.Set(name, py.NewObject().Set("group", config.Value("group")).Set("kind", config.Value("kind")).
			Set("description", config.Value("description")))
	}
	payload := py.NewObject().Set("components", components)
	if format == "json" {
		fmt.Fprintln(out, py.MustDumps(payload, py.DumpOptions{Indent: 2, SortKeys: true}))
		return
	}
	fmt.Fprintln(out, "Components")
	for _, name := range components.Keys() {
		fmt.Fprintf(out, "  %s: %s\n", name, py.Str(py.Dict(components.Value(name)).Value("description")))
	}
}

// PrintDoctor prints the doctor report as text or JSON.
func PrintDoctor(out io.Writer, report *py.Object, format string) {
	if format == "json" {
		fmt.Fprintln(out, py.MustDumps(report, py.DumpOptions{Indent: 2, SortKeys: true}))
		return
	}
	fmt.Fprintf(out, "Platform: %s\n", py.Str(report.Value("platform")))
	installers, _ := py.StringList(report.Value("available_installers"))
	shown := strings.Join(installers, ", ")
	if shown == "" {
		shown = "(none)"
	}
	fmt.Fprintf(out, "Available installers: %s\n", shown)
	if codex, ok := py.AsDict(py.Dict(report.Value("components")).Value("codex")); ok {
		if daemon, ok := py.AsDict(codex.Value("daemon")); ok && daemon.Len() > 0 {
			channel := ""
			if py.Truthy(daemon.Value("follows_latest")) {
				channel = ", latest channel"
			}
			state := "not pinned; the codex component pins it"
			if py.Truthy(daemon.Value("exact")) {
				state = "ok"
			}
			version := "unreadable"
			if py.Truthy(daemon.Value("version")) {
				version = py.Str(daemon.Value("version"))
			}
			where := daemon.Value("release")
			if !py.Truthy(where) {
				where = daemon.Value("package")
			}
			fmt.Fprintf(out, "Codex app-server daemon package: %s%s at %s (%s)\n", version, channel, py.Str(where), state)
		}
	}
	issues := app.DoctorIssues(report)
	if len(issues) == 0 {
		fmt.Fprintln(out, "Issues: none")
		return
	}
	fmt.Fprintln(out, "Issues:")
	for _, issue := range issues {
		fmt.Fprintf(out, "  - %s\n", issue)
	}
}

func given(raw *string) bool { return raw != nil && len(app.SplitSelector(*raw)) > 0 }

func or(raw *string, knob string, deps Deps) *string {
	if raw != nil && *raw != "" {
		return raw
	}
	if value := paths.KnobValue(knob, deps.lookup); value != "" {
		return &value
	}
	return raw
}

// selectOverlay loads the overlay this install applies: --overlay PATH, else the remembered one; none forgets it.
func selectOverlay(a *app.App, args *Args) error {
	machine := ""
	if args.OverlayMachin != nil {
		machine = *args.OverlayMachin
	}
	if args.Overlay != nil && *args.Overlay == "none" {
		if machine != "" {
			return runner.Errorf("--overlay-machine needs an overlay, not --overlay none")
		}
		if py.Truthy(a.ReadInstallRecord().Value("overlay")) {
			a.Runner.Log("Overlay: forgetting the remembered overlay (its installed files stay as they are)")
		}
		a.OverlayRecord = py.NewObject()
		return nil
	}
	var root string
	if args.Overlay != nil && *args.Overlay != "" {
		root = skills.Resolve(absolute(app.ExpandUserPath(*args.Overlay, userHomeOf(a))))
	} else {
		remembered, ok := py.AsDict(a.ReadInstallRecord().Value("overlay"))
		if !ok || !py.Truthy(remembered.Value("path")) {
			if machine != "" {
				return runner.Errorf("--overlay-machine needs --overlay PATH (no overlay is remembered)")
			}
			return nil
		}
		root = py.Str(remembered.Value("path"))
		if machine == "" && py.Truthy(remembered.Value("machine")) {
			machine = py.Str(remembered.Value("machine"))
		}
		if info, err := os.Stat(root); err != nil || !info.IsDir() {
			return runner.Errorf("the remembered overlay %s is gone: pass --overlay PATH where it is now, or "+
				"--overlay none to stop applying it", root)
		}
		a.Runner.Logf("Overlay: reapplying the remembered %s", root)
	}
	if app.IsRelativeTo(root, skills.Resolve(a.RepoRoot)) {
		return runner.Errorf("overlay: %s is inside this repository; keep the overlay in a directory of your own", root)
	}
	plan, err := a.SetOverlay(root, machine)
	if err != nil {
		return err
	}
	record := py.NewObject().Set("path", plan.Root)
	if machine != "" {
		record.Set("machine", machine)
	}
	a.OverlayRecord = record
	return nil
}

// userHomeOf is the HOME expanduser reads.
func userHomeOf(a *app.App) string {
	if home, ok := a.Lookup("HOME"); ok {
		return home
	}
	return a.UserHome()
}

func selectPinning(a *app.App, args *Args, packages *string) error {
	if args.UnpinSelect {
		if _, pinned := manifest.PinnedComponents(a.ReadInstallRecord()); pinned {
			a.Runner.Log("Pinned selection: forgetting it; this install selects the platform defaults")
		}
		empty := []string{}
		a.PinnedRecord = &empty
		return nil
	}
	if args.PinSelection && !given(packages) {
		return runner.Errorf("--pin-selection needs --components LIST (the selection it pins)")
	}
	return nil
}

func installExit(a *app.App) int {
	if len(a.PendingPackages) > 0 {
		return app.PendingExit
	}
	return 0
}

func selectProfile(a *app.App, profileArg *string) (*app.Profile, error) {
	recorded, _ := a.ReadInstallRecord().Value(app.RecordKey).(string)
	name := recorded
	if profileArg != nil {
		name = *profileArg
	} else if name == "" {
		name = app.DefaultProfile
	}
	profile, err := app.LoadProfile(a.RepoRoot, name, a.Manifest)
	if err != nil {
		hint := ""
		if profileArg == nil {
			hint = fmt.Sprintf(" (recorded in %s; pass --profile NAME)", a.InstallRecordPath())
		}
		return nil, runner.Errorf("profile: %v%s", err, hint)
	}
	switch {
	case profileArg != nil && recorded != "" && recorded != name:
		a.Runner.Logf("Profile: %s (was %s)", name, recorded)
	case name != app.DefaultProfile:
		suffix := ""
		if profileArg == nil {
			suffix = " (the install record names it; --profile full leaves it)"
		}
		a.Runner.Logf("Profile: %s%s", name, suffix)
	}
	a.Profile = profile
	return profile, nil
}

func restrictedInstall(a *app.App, args *Args, profile *app.Profile, deps Deps) (int, error) {
	var refused []string
	for _, flag := range []struct {
		name  string
		given bool
	}{
		{"--dependencies", given(or(args.Dependencies, "DEPENDENCIES", deps))},
		{"--pin-selection", args.PinSelection}, {"--unpin-selection", args.UnpinSelect},
		{"--mux-backend", args.MuxBackend != ""},
		{"--binary-source", args.BinarySource != ""},
		{"--overlay", args.Overlay != nil && *args.Overlay != "" && *args.Overlay != "none"},
		{"--overlay-machine", args.OverlayMachin != nil && *args.OverlayMachin != ""},
	} {
		if flag.given {
			refused = append(refused, flag.name)
		}
	}
	listed := strings.Join(profile.Components, ", ")
	if len(refused) > 0 {
		return 0, runner.Errorf("the %s profile syncs only %s: %s is not available with it", profile.Name, listed,
			strings.Join(refused, ", "))
	}
	forget := args.Overlay != nil && *args.Overlay == "none"
	if py.Truthy(a.ReadInstallRecord().Value("overlay")) && !forget {
		return 0, runner.Errorf("the %s profile applies no overlay, and the install record remembers one: pass "+
			"--overlay none to forget it", profile.Name)
	}
	if forget {
		a.OverlayRecord = py.NewObject()
	}
	packages := or(args.Packages, "PACKAGES", deps)
	components := slices.Clone(profile.Components)
	if given(packages) {
		resolved, err := a.ResolveComponents(packages)
		if err != nil {
			return 0, err
		}
		components = resolved
		var outside []string
		for _, name := range components {
			if !slices.Contains(profile.Components, name) {
				outside = append(outside, name)
			}
		}
		if len(outside) > 0 {
			return 0, runner.Errorf("the %s profile syncs only %s, not %s", profile.Name, listed,
				strings.Join(outside, ", "))
		}
	}
	var outside []string
	for _, name := range a.ImpliedComponents(components) {
		if !slices.Contains(profile.Components, name) {
			outside = append(outside, name)
		}
	}
	if len(outside) > 0 {
		return 0, runner.Errorf("the %s profile's components imply %s, outside it", profile.Name,
			strings.Join(outside, ", "))
	}
	if err := a.ApplyInstall(components, args.SkipDependencyInstall || !profile.PackageSteps); err != nil {
		return 0, err
	}
	return installExit(a), nil
}

// Run is main: the parsed command against the checkout's manifest. Errors are the install's (BootstrapError,
// SelectionAborted, a refusal): the caller reports them.
func Run(args *Args, deps Deps) (int, error) {
	manifestData, err := app.LoadManifest(filepath.Join(deps.Root, "installer/manifest.toml"))
	if err != nil {
		return 0, err
	}
	out := deps.stdout()
	newApp := func(home string, dryRun bool) (*app.App, error) {
		return app.New(deps.Root, home, manifestData, dryRun, deps.App)
	}
	switch args.Command {
	case "preview":
		selection, err := newApp(args.Home, false)
		if err != nil {
			return 0, err
		}
		selection.Preview = true
		report, err := BuildPreview(selection, args.Home, or(args.Packages, "PACKAGES", deps),
			or(args.Dependencies, "DEPENDENCIES", deps))
		if err != nil {
			return 0, err
		}
		PrintPreview(out, report, args.Format)
		return 0, nil
	case "list":
		a, err := newApp(userHome(deps), false)
		if err != nil {
			return 0, err
		}
		PrintList(out, a, args.Format)
		return 0, nil
	case "doctor":
		a, err := newApp(args.Home, false)
		if err != nil {
			return 0, err
		}
		var components []string
		if args.Packages != nil {
			if components, err = a.ResolveComponents(args.Packages); err != nil {
				return 0, err
			}
		}
		if err := a.ResolveDependencies(args.Dependencies, "doctor checks no component for a --dependencies name"); err != nil {
			return 0, err
		}
		if args.Format == "json" {
			// Its probes' lines go to stderr: stdout is the JSON alone.
			a.Runner.Out = deps.stderr()
		}
		PrintDoctor(out, a.Doctor(components, true), args.Format)
		return 0, nil
	}
	return install(args, deps, newApp)
}

func install(args *Args, deps Deps, newApp func(string, bool) (*app.App, error)) (int, error) {
	a, err := newApp(args.Home, args.DryRun)
	if err != nil {
		return 0, err
	}
	profile, err := selectProfile(a, args.Profile)
	if err != nil {
		return 0, err
	}
	if profile.Restricted() {
		return restrictedInstall(a, args, profile, deps)
	}
	if err := selectOverlay(a, args); err != nil {
		return 0, err
	}
	packages := or(args.Packages, "PACKAGES", deps)
	dependencies := or(args.Dependencies, "DEPENDENCIES", deps)
	if err := selectPinning(a, args, packages); err != nil {
		return 0, err
	}
	a.ToldMuxBackend = args.MuxBackend
	a.ToldBinarySource = args.BinarySource
	if source := a.BinarySource(); source != app.SourceBuild {
		why := "--binary-source"
		if args.BinarySource == "" {
			why = "the install record names it; --binary-source source leaves it"
		}
		a.Runner.Logf("Binary source: %s (%s)", source, why)
	}
	pinned, err := a.PinnedSelection()
	if err != nil {
		return 0, err
	}
	components, err := a.ResolveComponents(packages)
	if err != nil {
		return 0, err
	}
	if err := a.ResolveDependencies(dependencies, ""); err != nil {
		return 0, err
	}
	if given(dependencies) {
		joined := strings.Join(app.SplitSelector(*dependencies), ",")
		a.ExplicitDependencies = &joined
	}
	addMissing := func(extra []string, message string) {
		var added []string
		for _, name := range extra {
			if !slices.Contains(components, name) {
				added = append(added, name)
			}
		}
		if len(added) > 0 {
			a.Runner.Logf(message, strings.Join(added, ", "))
			components = append(components, added...)
		}
	}
	if pinned != nil && !given(packages) {
		a.Runner.Logf("Pinned selection: %s (instead of the defaults; --unpin-selection returns to them)",
			strings.Join(pinned, ", "))
		components = slices.Clone(pinned)
	} else if !given(packages) {
		kept, err := a.KeptFormerDefaults()
		if err != nil {
			return 0, err
		}
		addMissing(kept, "Former defaults this home has: also syncing %s")
		backends, err := a.KeptMuxBackends(components)
		if err != nil {
			return 0, err
		}
		if len(backends) > 0 {
			a.Runner.Logf("Multiplexer backends this home has: also syncing %s", strings.Join(backends, ", "))
			components = append(components, backends...)
		}
	}
	if args.SkipDependencyInstall && !given(packages) {
		installed, err := a.InstalledOptInComponents(a.Manifest)
		if err != nil {
			return 0, err
		}
		addMissing(installed, "Installed opt-in components: also syncing %s")
	}
	addMissing(a.RetiredDependencyComponents, "Retired dependency names: also installing %s")
	components = a.AddOverlaySelection(components, given(packages), given(dependencies))

	muxBackend := args.MuxBackend
	interactive := deps.Interactive
	if interactive == nil {
		interactive = func() bool { return tui.ShouldLaunch(false, false) }
	}
	listGiven := args.Packages != nil || args.Dependencies != nil || paths.KnobValue("PACKAGES", deps.lookup) != "" ||
		paths.KnobValue("DEPENDENCIES", deps.lookup) != ""
	if !args.Yes && !listGiven && interactive() {
		var items []tui.Item
		for _, item := range a.BuildSelectionItems() {
			items = append(items, tui.ItemFromObject(item))
		}
		model := tui.New(items, components, a.PlatformContext(), a.MachineMuxBackend(muxBackend) == "")
		selector := deps.Selector
		if selector == nil {
			selector = (*tui.Model).Run
		}
		chosen, err := selector(model)
		if errors.Is(err, tui.ErrAborted) {
			return 0, &SelectionAborted{tui.ErrAborted.Error()}
		}
		if err != nil {
			return 0, err
		}
		components = chosen
		if model.MuxBackend != "" && slices.Contains(components, "mux") {
			muxBackend = model.MuxBackend
		}
	}
	if !given(packages) && pinned == nil && !slices.ContainsFunc(components, func(name string) bool {
		return slices.Contains(app.MuxBackends, name)
	}) && a.MachineMuxBackend(muxBackend) == "" {
		a.Runner.Logf("Multiplexer backend: none installed, nothing chose one (there is no built-in one); choose it "+
			"with %s", app.MuxBackendChoice)
	}
	if args.PinSelection {
		if len(components) == 0 {
			return 0, runner.Errorf("--pin-selection needs at least one component")
		}
		record := app.Dedupe(components)
		a.PinnedRecord = &record
		a.Runner.Logf("Pinning the selection: %s", strings.Join(record, ", "))
	}
	if muxBackend != "" {
		if err := a.SetMuxBackend(muxBackend); err != nil {
			return 0, err
		}
	}
	if dependents := a.OverlayDependents(components); len(dependents) > 0 {
		a.Runner.Logf("Overlay changes files they render from: also syncing %s", strings.Join(dependents, ", "))
		components = append(components, dependents...)
	}
	// The installed harnesses an optional skill the selection newly enables must reach join it inside the install
	// lock (InstallSelection), Go readiness decided there after the doctor preflight: the Python decides both here.
	if err := a.InstallSelection(components, args.SkipDependencyInstall); err != nil {
		return 0, err
	}
	return installExit(a), nil
}
