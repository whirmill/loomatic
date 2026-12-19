package app

// What to install: components, the retired dependency names that select them, and the install record (the
// machine's selection). The Python's bootstrap_app/selection.py.

import (
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/whirmill/loomatic/tools/installer/internal/bsync"
	"github.com/whirmill/loomatic/tools/installer/internal/contracts"
	"github.com/whirmill/loomatic/tools/installer/internal/harness"
	"github.com/whirmill/loomatic/tools/installer/internal/manifest"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/runner"
	"github.com/whirmill/loomatic/tools/installer/internal/skills"
)

// EnsureDirectory creates path (a dry run only logs it).
func (a *App) EnsureDirectory(path string) error {
	if a.Runner.DryRun {
		a.Runner.Log("Would create directory " + path)
		return nil
	}
	return os.MkdirAll(path, 0o777)
}

// Components is the manifest's [components].
func (a *App) Components() *py.Object { return manifest.Components(a.Manifest) }

// Component is one component's config ({} when absent).
func (a *App) Component(name string) *py.Object { return py.Dict(a.Components().Value(name)) }

// Kind is a component's kind.
func (a *App) Kind(name string) string { return py.Text(a.Component(name).Value("kind")) }

// DefaultComponents is the platform defaults of manifestData (nil: the loaded one), with the component of the
// multiplexer backend this machine is told.
func (a *App) DefaultComponents(manifestData *py.Object) []string {
	if manifestData == nil {
		manifestData = a.Manifest
	}
	defaults := py.Dict(py.GetOr(py.Dict(py.GetOr(manifestData, "defaults", nil)), "components", nil))
	var names []string
	listed, ok := defaults.Get(a.Platform.Key)
	if !ok {
		listed = py.GetOr(defaults, "default", []any{})
	}
	for _, item := range py.Iter(listed) {
		names = append(names, py.Str(item))
	}
	if backend := a.MachineMuxBackend(a.ToldMuxBackend); backend != "" &&
		manifest.Components(manifestData).Has(backend) && !slices.Contains(names, backend) {
		names = append(names, backend)
	}
	return names
}

// KeptMuxBackends is the backend components this home has that components lacks (none with a pinned selection).
func (a *App) KeptMuxBackends(components []string) ([]string, error) {
	pinned, err := a.PinnedSelection()
	if err != nil || pinned != nil {
		return nil, err
	}
	var out []string
	for _, name := range MuxBackends {
		if a.Components().Has(name) && !slices.Contains(components, name) && a.HasComponent(name) {
			out = append(out, name)
		}
	}
	return out, nil
}

// PinnedSelection is this machine's pinned selection (nil: it follows the platform defaults): this run's new pin,
// else the install record's. A recorded name the manifest does not have stops the install.
func (a *App) PinnedSelection() ([]string, error) {
	if a.PinnedRecord != nil {
		if len(*a.PinnedRecord) == 0 {
			return nil, nil
		}
		return *a.PinnedRecord, nil
	}
	pinned, ok := manifest.PinnedComponents(a.ReadInstallRecord())
	if !ok {
		return nil, nil
	}
	renamed := RenamedComponents(a.Manifest)
	var names []string
	for _, name := range pinned {
		if current, ok := renamed[name]; ok {
			name = current
		}
		names = append(names, name)
	}
	names = Dedupe(names)
	var unknown []string
	for _, name := range names {
		if !a.Components().Has(name) {
			unknown = append(unknown, name)
		}
	}
	if len(unknown) > 0 || len(names) == 0 {
		var what []string
		for _, name := range unknown {
			if removed := RemovedNames("components", []string{name}); removed != "" {
				what = append(what, removed)
			} else {
				what = append(what, "unknown component "+py.ReprString(name))
			}
		}
		described := strings.Join(what, "; ")
		if described == "" {
			described = "no component"
		}
		return nil, runner.Errorf("the pinned selection in %s (%s) names %s; pin a valid one (install --yes "+
			"--components LIST --pin-selection) or return to the defaults (install --yes --unpin-selection)",
			a.InstallRecordPath(), manifest.PinnedKey, described)
	}
	return names, nil
}

// BaseComponents is what an install without --components starts from: the pinned selection, else the defaults.
func (a *App) BaseComponents(manifestData *py.Object) ([]string, error) {
	pinned, err := a.PinnedSelection()
	if err != nil {
		return nil, err
	}
	if pinned != nil {
		return pinned, nil
	}
	return a.DefaultComponents(manifestData), nil
}

// EffectiveComponents is the selected components a run actually installs: without dependency installation a
// dependencies-kind component the home does not have yet installs nothing.
func (a *App) EffectiveComponents(components []string, skipDependencyInstall bool) []string {
	if !skipDependencyInstall {
		return slices.Clone(components)
	}
	var out []string
	for _, name := range components {
		if a.Components().Has(name) && a.Kind(name) == "dependencies" && !a.HasComponent(name) {
			continue
		}
		out = append(out, name)
	}
	return out
}

// HasComponent reports the install record names the component or its installed_marker exists.
func (a *App) HasComponent(name string) bool {
	if manifest.RecordedComponents(a.Manifest, a.ReadInstallRecord())[name] {
		return true
	}
	marker := py.Text(a.Component(name).Value("installed_marker"))
	return marker != "" && lexists(ExpandMarker(marker, a.Home))
}

// IsOwnHome reports --home is this user's home (through a symlinked path too).
func (a *App) IsOwnHome() bool { return skills.Resolve(a.Home) == skills.Resolve(a.PathHome()) }

// PathHome is Python's Path.home(): $HOME of the run's environment, else the account's home (the password database's,
// which IsAccountHome compares).
func (a *App) PathHome() string {
	if home, ok := a.Lookup("HOME"); ok {
		return home
	}
	return a.userHome
}

// SkillDependents is the installed harnesses this run does not sync that an optional skill newly enabled by its
// components must reach. Configuration only, a component its Go cannot build (GoUnready) enables nothing: Go readiness
// is decided (once per run: GoReady) only for the components that bind a newly enabled optional skill, and only when
// an installed harness would be pulled in. It is asked inside the install lock (InstallSelection).
func (a *App) SkillDependents(components []string, skipDependencyInstall bool) ([]string, error) {
	return a.skillDependents(components, skipDependencyInstall, nil)
}

// skillDependents is SkillDependents; preflight (when not nil) runs before Go readiness is decided.
func (a *App) skillDependents(components []string, skipDependencyInstall bool, preflight func() error) ([]string, error) {
	selected := a.ImpliedComponents(components)
	var candidates []string
	for _, h := range harness.Harnesses {
		if a.Components().Has(h.Key) && !slices.Contains(selected, h.Key) &&
			isFile(filepath.Join(a.Home, h.InstalledContract)) {
			candidates = append(candidates, h.Key)
		}
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	run := a.EffectiveComponents(selected, skipDependencyInstall)
	binders, err := a.newlyEnabledBinders(run)
	if err != nil || len(binders) == 0 {
		return nil, err
	}
	if skipDependencyInstall {
		// No package step installs Go: readiness is known now. Only the binders' readiness matters here. The mode is
		// set first: the preflight of a configuration-only run validates no package list.
		a.SkipDependencyInstall = true
		if preflight != nil {
			if err := preflight(); err != nil {
				return nil, err
			}
		}
		unready, err := a.GoUnready(binders)
		if err != nil {
			return nil, err
		}
		if binders, err = a.newlyEnabledBinders(withoutUnready(run, unready)); err != nil || len(binders) == 0 {
			return nil, err
		}
	}
	return candidates, nil
}

// newlyEnabledBinders is the components of run that bind an optional skill run newly enables (the home has not got
// it enabled), in run's order.
func (a *App) newlyEnabledBinders(run []string) ([]string, error) {
	withRun, err := skills.EnabledOptional(a.RepoRoot, a.Home, run, nil)
	if err != nil {
		return nil, err
	}
	without, err := skills.EnabledOptional(a.RepoRoot, a.Home, nil, nil)
	if err != nil {
		return nil, err
	}
	selection, err := skills.Load(a.RepoRoot)
	if err != nil {
		return nil, err
	}
	var binders []string
	for _, name := range run {
		for _, skill := range selection.Optional {
			if skill.Component == name && withRun[skill.Name] && !without[skill.Name] && !slices.Contains(binders, name) {
				binders = append(binders, name)
			}
		}
	}
	return binders, nil
}

// OptionalSkills is the optional shared skills this run installs: their component is selected or already
// installed, never one whose Go commands this run cannot build on a home that did not have it (goUnready: the marker
// its sync writes before a later harness syncs does not count).
func (a *App) OptionalSkills() (*skills.Optional, error) {
	var without []string
	for name := range a.goUnready {
		without = append(without, name)
	}
	enabled, err := skills.EnabledOptional(a.RepoRoot, a.Home, a.runComponents, without)
	if err != nil {
		return nil, err
	}
	names := skills.Optional{}
	for name := range enabled {
		names = append(names, name)
	}
	sort.Strings(names)
	return &names, nil
}

// RenamedComponents is former component name -> current one, from each component's renamed_from.
func RenamedComponents(manifestData *py.Object) map[string]string {
	out := map[string]string{}
	components := manifest.Components(manifestData)
	for _, name := range components.Keys() {
		for _, former := range py.Iter(orEmpty(py.Get(components.Value(name), "renamed_from"))) {
			out[py.Str(former)] = name
		}
	}
	return out
}

func orEmpty(value any) any {
	if !py.Truthy(value) {
		return []any{}
	}
	return value
}

// InstalledOptInComponents is the opt-in components this home already has: their installed_marker exists, or the
// install record shows them.
func (a *App) InstalledOptInComponents(manifestData *py.Object) ([]string, error) {
	if manifestData == nil {
		manifestData = a.Manifest
	}
	pinned, err := a.PinnedSelection()
	if err != nil {
		return nil, err
	}
	base, err := a.BaseComponents(manifestData)
	if err != nil {
		return nil, err
	}
	recorded := manifest.RecordedComponents(manifestData, a.ReadInstallRecord())
	components := manifest.Components(manifestData)
	var out []string
	for _, name := range components.Keys() {
		if slices.Contains(base, name) {
			continue
		}
		if pinned != nil {
			// A pinned machine has what its selection and the record since the pin show.
			if recorded[name] {
				out = append(out, name)
			}
			continue
		}
		config := py.Dict(components.Value(name))
		var markers []string
		if marker := py.Text(config.Value("installed_marker")); py.Truthy(config.Value("installed_marker")) {
			markers = append(markers, marker)
		}
		for _, former := range py.Iter(orEmpty(config.Value("renamed_from"))) {
			markers = append(markers, manifest.InstalledMarker(py.Str(former)))
		}
		marked := slices.ContainsFunc(markers, func(marker string) bool {
			return lexists(ExpandMarker(marker, a.Home))
		})
		if recorded[name] || marked {
			out = append(out, name)
		}
	}
	return out, nil
}

// KeptFormerDefaults is the former default components this home already has (none with a pinned selection).
func (a *App) KeptFormerDefaults() ([]string, error) {
	pinned, err := a.PinnedSelection()
	if err != nil || pinned != nil {
		return nil, err
	}
	installed, err := a.InstalledOptInComponents(nil)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, name := range installed {
		if py.Truthy(a.Component(name).Value("former_default")) {
			out = append(out, name)
		}
	}
	return out, nil
}

// InstallRecordPath is where this install writes its record.
func (a *App) InstallRecordPath() string { return filepath.Join(a.Home, InstallRecord) }

// ReadInstallRecord is the last install's record, or {} when there is none (or it is unreadable).
func (a *App) ReadInstallRecord() *py.Object {
	text, err := contracts.ReadText(a.InstallRecordPath())
	if err != nil {
		return py.NewObject()
	}
	value, err := py.Loads(text)
	if err != nil {
		return py.NewObject()
	}
	record, ok := py.AsDict(value)
	if !ok || !py.Equal(record.Value("format"), int64(1)) {
		return py.NewObject()
	}
	return record
}

// WriteInstallRecord records what this install brought the home to: the machine's selection (components and
// opt-ins, the pinned selection, the remembered overlay, the profile, the binary source), read by later installs.
func (a *App) WriteInstallRecord(components []string) error {
	if a.Runner.DryRun {
		return nil
	}
	previous := a.ReadInstallRecord()
	onDisk := previous
	if a.PinnedRecord != nil && len(*a.PinnedRecord) > 0 {
		// A new pin starts the record afresh: it lists what the pinned selection brought.
		trimmed := py.NewObject()
		for _, key := range previous.Keys() {
			if key != "components" && key != "dependencies" {
				trimmed.Set(key, previous.Value(key))
			}
		}
		previous = trimmed
	}
	if a.Profile != nil && a.Profile.Components != nil {
		// A profile listing its components records what it syncs.
		recorded := manifest.RecordedComponents(a.Manifest, previous)
		var kept []string
		for name := range recorded {
			if slices.Contains(a.Profile.Components, name) {
				kept = append(kept, name)
			}
		}
		sort.Strings(kept)
		trimmed := py.NewObject()
		for _, key := range previous.Keys() {
			if key != "dependencies" {
				trimmed.Set(key, previous.Value(key))
			}
		}
		previous = trimmed.Set("components", py.Strings(kept))
	}
	names := map[string]bool{}
	for name := range manifest.RecordedComponents(a.Manifest, previous) {
		if a.Components().Has(name) {
			names[name] = true
		}
	}
	for _, name := range components {
		names[name] = true
	}
	var sorted []string
	for name := range names {
		sorted = append(sorted, name)
	}
	sort.Strings(sorted)
	record := py.NewObject(
		"format", int64(1),
		"time", a.now().Format("2006-01-02T15:04:05-07:00"),
		"repo", a.RepoRoot,
		"components", py.Strings(sorted),
	)
	overlay := previous.Value("overlay")
	if a.OverlayRecord != nil {
		overlay = a.OverlayRecord
	}
	if py.Truthy(overlay) {
		record.Set("overlay", overlay) // reapplied by later installs without --overlay
	}
	var profile any = previous.Value(RecordKey)
	if a.Profile != nil {
		profile = a.Profile.Name
	}
	if py.Truthy(profile) {
		record.Set(RecordKey, profile)
	}
	// The binary source (release.go): --binary-source, else the former record's; only release is written (source, the
	// default, is not), and never under a profile that lists its components (access-only builds nothing).
	var source any = previous.Value(BinarySourceKey)
	if a.ToldBinarySource != "" {
		source = a.ToldBinarySource
	}
	if py.Equal(source, SourceRelease) && (a.Profile == nil || !a.Profile.Restricted()) {
		record.Set(BinarySourceKey, source)
	}
	var pinned any = previous.Value(manifest.PinnedKey)
	if a.PinnedRecord != nil {
		pinned = py.Strings(*a.PinnedRecord)
	}
	if py.Truthy(pinned) {
		record.Set(manifest.PinnedKey, pinned)
	}
	if skipped := a.goSkippedRecord(names); len(skipped) > 0 {
		record.Set(skills.GoSkippedKey, py.Strings(skipped))
	}
	target := a.InstallRecordPath()
	if exists(target) && py.Equal(onDisk.Copy().Set("time", nil), record.Copy().Set("time", nil)) {
		return nil // unchanged: a repeat install leaves the home byte-identical
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o777); err != nil {
		return err
	}
	text := py.MustDumps(record, py.DumpOptions{Indent: 2, SortKeys: true}) + "\n"
	if err := bsync.AtomicWriteBytes(target, []byte(text), bsync.Mode(0o644)); err != nil {
		return err
	}
	a.Runner.Log("Install record: " + target)
	return nil
}

// goSkippedRecord is the record's go_skipped list: the components recorded without their Go commands on a home that
// did not have them (the record's former list and this run's goUnready), until a run builds them (GoReadyDecided):
// their optional skills stay off on every run until then (skills.EnabledOptional). An entry stays while the component
// is recorded (recorded) or its installed marker is still in the home: a repin or a component-listing profile can drop
// it from the record, and the skill selection trusts a marker (#311), so the entry keeps an unbuilt skill off. The
// Python installer keeps only the recorded ones.
func (a *App) goSkippedRecord(recorded map[string]bool) []string {
	candidates := skills.GoSkipped(a.Home)
	for name := range a.goUnready {
		candidates[name] = true
	}
	var skipped []string
	for name := range candidates {
		if a.GoReadyDecided[name] {
			continue
		}
		if recorded[name] || skills.HasMarker(a.Home, name, a.Manifest) {
			skipped = append(skipped, name)
		}
	}
	sort.Strings(skipped)
	return skipped
}

// ImpliedComponents is components followed by those they imply (transitively), each once.
func (a *App) ImpliedComponents(components []string) []string {
	selected := Dedupe(components)
	pending := slices.Clone(selected)
	for len(pending) > 0 {
		name := pending[0]
		pending = pending[1:]
		for _, item := range py.Iter(orEmpty(a.Component(name).Value("implies"))) {
			implied := py.Str(item)
			if !slices.Contains(selected, implied) {
				selected = append(selected, implied)
				pending = append(pending, implied)
			}
		}
	}
	return selected
}

// SyncRootsForPlatform is a component's sync roots on this platform.
func (a *App) SyncRootsForPlatform(config *py.Object) []*py.Object {
	return manifest.PlatformSyncRoots(config, a.Platform.Key)
}

// ResolveComponents resolves a --components selector (nil: the defaults).
func (a *App) ResolveComponents(raw *string) ([]string, error) {
	return resolveNamedSelection(raw, a.DefaultComponents(nil), a.Components().Keys(), "components")
}

// ResolveDependencies handles --dependencies, now only retired dependency names: each is accepted with a
// deprecation line and its carriers go to RetiredDependencyComponents; none selects nothing; any other name fails
// closed. noComponents: the mode adds no component (doctor), said in that phrase.
func (a *App) ResolveDependencies(raw *string, noComponents string) error {
	text := ""
	if raw != nil {
		text = *raw
	}
	tokens := SplitSelector(text)
	if slices.Contains(tokens, "none") {
		return nil
	}
	retired := manifest.RetiredDependencies(a.Manifest)
	carriers := func(name string) ([]string, bool) {
		for _, entry := range retired {
			if entry.Name == name {
				return entry.Carriers, true
			}
		}
		return nil, false
	}
	var moved []string
	for _, token := range tokens {
		if _, ok := carriers(token); ok && !slices.Contains(moved, token) {
			moved = append(moved, token)
		}
	}
	for _, token := range moved {
		names, _ := carriers(token)
		manifest.WarnDeprecated(a.stderr, manifest.RetiredDependencyNotice(token, names, "--dependencies",
			"--components", noComponents, ""))
		a.RetiredDependencyComponents = Dedupe(append(a.RetiredDependencyComponents, names...))
	}
	for _, token := range tokens {
		if _, ok := carriers(token); ok {
			continue
		}
		if removed := RemovedNames("dependencies", []string{token}); removed != "" {
			return runner.Errorf("%s; drop it from the dependencies selection", removed)
		}
		return runner.Errorf("Unknown selection item: %s", token)
	}
	return nil
}

// PlatformContext is the selector's banner: the OS and the first package manager found.
func (a *App) PlatformContext() map[string]string {
	installers := availableInstallers(a.Platform)
	manager := ""
	if len(installers) > 0 {
		manager = installers[0]
	}
	return map[string]string{"os": a.Platform.Key, "package_manager": manager}
}

func resolveNamedSelection(raw *string, defaults, names []string, kind string) ([]string, error) {
	if raw == nil {
		return Dedupe(defaults), nil
	}
	tokens := SplitSelector(*raw)
	if len(tokens) == 0 {
		return Dedupe(defaults), nil
	}
	if slices.Contains(tokens, "none") {
		return []string{}, nil
	}
	var expanded []string
	for _, token := range tokens {
		switch {
		case token == "default":
			expanded = append(expanded, defaults...)
		case token == "all":
			expanded = append(expanded, names...)
		case !slices.Contains(names, token):
			if removed := RemovedNames(kind, []string{token}); removed != "" {
				return nil, runner.Errorf("%s; drop it from the %s selection", removed, kind)
			}
			return nil, runner.Errorf("Unknown selection item: %s", token)
		default:
			expanded = append(expanded, token)
		}
	}
	return Dedupe(expanded), nil
}
