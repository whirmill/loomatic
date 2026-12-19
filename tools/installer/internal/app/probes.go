package app

// What is installed: doctor (the Python's bootstrap_app/probes.py).

import (
	"path/filepath"

	"github.com/whirmill/loomatic/tools/installer/internal/codexcfg"
	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
	"github.com/whirmill/loomatic/tools/installer/internal/manifest"
	"github.com/whirmill/loomatic/tools/installer/internal/platforms"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

func stringsToAny(items []string) []any {
	out := []any{}
	for _, item := range items {
		out = append(out, item)
	}
	return out
}

// Doctor is the preflight report: the manifest and package lists, the hooks' interpreter link, and each selected
// component's sources (and a custom kind's plan). components nil: every component. Its "python" is the version of
// the fallback interpreter (hconfig.BootstrapPython, the first Python 3.11+ on PATH; the Python installer reported
// its own: a deliberate difference), "" without one. It never runs ~/.local/lib/loomatic/python3's target: the
// preflight comes before the pin's checks, and that target may lie through an unsafe pin path (#102).
func (a *App) Doctor(components []string, probeInstallers bool) *py.Object {
	selected := map[string]bool{}
	if components == nil {
		components = a.Components().Keys()
	}
	for _, name := range components {
		selected[name] = true
	}
	var issues []string
	installers := []any{}
	if probeInstallers {
		installers = stringsToAny(availableInstallers(a.Platform))
	}
	checks := py.NewObject()
	checks.Set("python", hconfig.PythonVersion(hconfig.BootstrapPython(a.Getenv("PATH"))))
	checks.Set("platform", a.Platform.Key)
	checks.Set("available_installers", installers)
	componentChecks := py.NewObject()
	checks.Set("components", componentChecks)
	manifestIssues := manifest.Validate(a.Manifest)
	if !a.SkipDependencyInstall {
		manifestIssues = append(manifestIssues, a.PackageListProblems(components)...)
	}
	checks.Set("supply_chain", py.NewObject().Set("ok", len(manifestIssues) == 0).Set("issues",
		stringsToAny(manifestIssues)))
	issues = append(issues, manifestIssues...)
	if len(selected) > 0 {
		// The interpreter is checked when it is recorded (after the pinned CPython's install); its place here.
		if problem := hconfig.HookLinkProblem(a.Home); problem != "" {
			issues = append(issues, problem)
		}
	}
	for _, name := range a.Components().Keys() {
		if !selected[name] {
			continue
		}
		config := a.Component(name)
		kind := config.Value("kind")
		ok := true
		missing := []any{}
		entry := py.NewObject().Set("kind", kind)
		switch kindText, _ := kind.(string); {
		case kindText == "sync":
			for _, root := range a.SyncRootsForPlatform(config) {
				source := filepath.Join(a.RepoRoot, py.Str(root.Value("source")))
				goFiles, _ := filepath.Glob(filepath.Join(source, "*.go"))
				if !exists(source) || (py.Equal(root.Value("type"), "go") && len(goFiles) == 0) {
					ok = false
					missing = append(missing, source)
				}
			}
		default:
			if CustomKinds[kindText] != nil {
				if problems := a.CustomComponentProblems(CustomKinds[kindText], name); len(problems) > 0 {
					ok = false
					missing = append(missing, stringsToAny(problems)...)
				}
			}
			// The go sync roots another kind declares (a dependencies or custom component's Go commands).
			for _, root := range a.GoSyncRoots(config) {
				source := filepath.Join(a.RepoRoot, py.Str(root.Value("source")))
				if goFiles, _ := filepath.Glob(filepath.Join(source, "*.go")); len(goFiles) == 0 {
					ok = false
					missing = append(missing, source)
				}
			}
		}
		entry.Set("ok", ok)
		entry.Set("missing", missing)
		if py.Equal(kind, "sync_codex") {
			state, err := a.CodexDaemonState()
			if err != nil {
				py.Raise("KeyError", "%s", err.Error())
			}
			if state == nil {
				entry.Set("daemon", nil)
			} else {
				daemon := py.NewObject().Set("package", state.Package)
				daemon.Set("release", noneIfEmpty(state.Release))
				daemon.Set("version", noneIfEmpty(state.Version))
				daemon.Set("follows_latest", state.FollowsLatest)
				daemon.Set("exact", state.Exact)
				entry.Set("daemon", daemon)
			}
		}
		componentChecks.Set(name, entry)
		if !ok {
			for _, item := range missing {
				issues = append(issues, item.(string))
			}
		}
	}
	checks.Set("billing", stringsToAny(a.BillingReport(selected)))
	checks.Set("issues", stringsToAny(issues))
	checks.Set("ok", len(issues) == 0)
	return checks
}

func noneIfEmpty(text string) any {
	if text == "" {
		return nil
	}
	return text
}

// DoctorIssues is the report's issues.
func DoctorIssues(report *py.Object) []string {
	names, _ := py.StringList(report.Value("issues"))
	return names
}

// BillingReport is the harness billing defaults this home overrides, for the selected harness components.
func (a *App) BillingReport(selected map[string]bool) []string {
	notes := []string{}
	for _, name := range a.Components().Keys() {
		if !selected[name] {
			continue
		}
		custom := CustomKinds[py.Text(a.Component(name).Value("kind"))]
		if custom == nil {
			continue
		}
		var found []string
		var err error
		switch {
		case custom.Style == "codex":
			found, err = codexcfg.BillingNotes(a.RepoRoot, a.Home)
		case custom.notes != nil:
			found, err = custom.notes(a.RepoRoot, a.Home)
		}
		if err == nil {
			notes = append(notes, found...)
		}
	}
	return notes
}

// availableInstallers is the platform's package managers on PATH (a variable: the suites count its calls).
var availableInstallers = func(platform platforms.Platform) []string { return platform.AvailableInstallers() }
