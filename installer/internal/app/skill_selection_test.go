package app

// test_skill_selection.py: optional shared skills follow their component in every harness (skills/selection.toml):
// adopted dependencies, renamed components, retirement of exact copies (Codex included), skipped dependency installs
// and same-run delivery.

import (
	"bytes"
	"github.com/whirmill/loomatic/installer/internal/fixture"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/installer/internal/manifest"
	"github.com/whirmill/loomatic/installer/internal/paths"
	"github.com/whirmill/loomatic/installer/internal/py"
	"github.com/whirmill/loomatic/installer/internal/skills"
)

var (
	skillHarnesses = []string{"claude", "codex", "pi", "antigravity"}
	skillDirs      = map[string]string{"claude": ".claude/skills", "codex": ".codex/skills", "pi": ".pi/agent/skills",
		"antigravity": ".gemini/config/skills"}
	boundSkills = map[string]string{"browser-debug": "browser-debug", "semgrep": "semgrep", "api-probes": "posting",
		"discord": "discord"}
)

func writeRecord(t *testing.T, home string, components, dependencies []string) {
	toAny := func(items []string) []any {
		out := []any{}
		for _, item := range items {
			out = append(out, item)
		}
		return out
	}
	writeFile(t, filepath.Join(home, paths.InstallRecord), dumps(py.NewObject("format", int64(1), "commit",
		strings.Repeat("0", 40), "components", toAny(components), "dependencies", toAny(dependencies))), 0o644)
}

func installSkills(t *testing.T, home string, skip bool, components ...string) *testApp {
	t.Helper()
	a := newTestApp(t, fixtureRepo(t), home, false, nil)
	if err := a.ApplyInstall(components, skip); err != nil {
		t.Fatalf("%v\n%s", err, a.out)
	}
	return a
}

func set(items ...string) map[string]bool {
	out := map[string]bool{}
	for _, item := range items {
		out[item] = true
	}
	return out
}

func TestEachToolSkillIsBoundToItsComponent(t *testing.T) {
	repo := fixtureRepo(t)
	selection, err := skills.Load(repo)
	if err != nil {
		t.Fatal(err)
	}
	bound := map[string]string{}
	for _, skill := range selection.Optional {
		bound[skill.Name] = skill.Component
	}
	if !reflect.DeepEqual(bound, boundSkills) {
		t.Fatalf("bound %v", bound)
	}
	manifestData := loadManifest(t, repo)
	components := py.Dict(manifestData.Value("components"))
	for _, component := range boundSkills {
		if !components.Has(component) {
			t.Fatalf("no component %s", component)
		}
	}
	packages := map[string]*py.Object{
		"semgrep": py.NewObject("brew", []any{"mise"}, "distro", []any{"mise"}, "mise", []any{"aqua:astral-sh/uv"},
			"uv", []any{"semgrep"}),
		"browser-debug": py.NewObject("brew", []any{"mise"}, "distro", []any{"mise"}, "mise",
			[]any{"node", "npm:@playwright/cli"})}
	retired := py.Dict(py.Dict(manifestData.Value("retired")).Value("dependencies"))
	for _, name := range []string{"browser-debug", "semgrep"} {
		config := py.Dict(components.Value(name))
		adopted := "playwright-cli"
		if name == "semgrep" {
			adopted = "semgrep"
		}
		if !py.Equal(config.Value("kind"), "dependencies") || !py.Equal(config.Value("packages"), packages[name]) ||
			!py.Equal(config.Value("adopts_dependencies"), []any{adopted}) || !py.Equal(retired.Value(adopted), []any{name}) {
			t.Fatalf("%s: %s", name, py.Repr(config))
		}
	}
	if py.Dict(manifestData.Value("defaults")).Has("dependencies") {
		t.Fatal("a default dependency is left")
	}
	full, _ := py.StringList(retired.Value("full"))
	if !slices.Contains(full, "browser-debug") {
		t.Fatal("retired full does not map to browser-debug")
	}
}

func TestNoSharedTextNamesAnOptionalToolConditionally(t *testing.T) {
	repo := fixtureRepo(t)
	var texts []string
	_ = filepath.WalkDir(filepath.Join(repo, "contracts"), func(path string, entry fs.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(path, ".md") {
			texts = append(texts, path)
		}
		return nil
	})
	selection, _ := skills.Load(repo)
	for _, skill := range selection.Skills {
		texts = append(texts, filepath.Join(repo, "skills", skill.Name, "SKILL.md"))
	}
	for _, path := range texts {
		lowered := strings.ToLower(string(readFile(t, path)))
		for _, word := range []string{"semgrep", "playwright", "posting request", "browser-debug", "if installed"} {
			if strings.Contains(lowered, word) {
				t.Fatalf("%s mentions %s", path, word)
			}
		}
	}
}

func TestAdoptsDependenciesValidation(t *testing.T) {
	original := loadManifest(t, fixtureRepo(t))
	if issues := manifest.Validate(original); len(issues) > 0 {
		t.Fatalf("issues %q", issues)
	}
	mentions := func(issues []string, text string) bool {
		return slices.ContainsFunc(issues, func(issue string) bool { return strings.Contains(issue, text) })
	}
	for _, adopts := range []any{[]any{}, []any{"missing"}, "playwright-cli", []any{"semgrep"}} {
		copied := py.DeepCopy(original).(*py.Object)
		py.Dict(py.Dict(copied.Value("components")).Value("browser-debug")).Set("adopts_dependencies", adopts)
		if !mentions(manifest.Validate(copied), "browser-debug.adopts_dependencies") {
			t.Fatalf("%s accepted", py.Repr(adopts))
		}
	}
	copied := py.DeepCopy(original).(*py.Object)
	py.Dict(py.Dict(copied.Value("components")).Value("zsh")).Set("adopts_dependencies", []any{"antigen"})
	if !mentions(manifest.Validate(copied), "zsh.adopts_dependencies") {
		t.Fatal("a default component adopts")
	}
}

func TestARecordWithTheDependencyHasTheComponentEverywhere(t *testing.T) {
	repo := fixtureRepo(t)
	home := tempHome(t)
	manifestData := loadManifest(t, repo)
	writeRecord(t, home, nil, []string{"playwright-cli", "semgrep", "nvm"})
	recorded := manifest.RecordedComponents(manifestData, readJSON(t, filepath.Join(home, paths.InstallRecord)))
	got := map[string]bool{}
	for _, component := range boundSkills {
		if recorded[component] {
			got[component] = true
		}
	}
	if !reflect.DeepEqual(got, set("browser-debug", "semgrep")) {
		t.Fatalf("recorded %v", got)
	}
	if enabled, err := skills.EnabledOptional(repo, home, nil, nil); err != nil || !reflect.DeepEqual(enabled, set("browser-debug", "semgrep")) {
		t.Fatalf("enabled %v %v", enabled, err)
	}
	optIn, _ := newTestApp(t, repo, home, false, nil).InstalledOptInComponents(nil)
	if !slices.Contains(optIn, "browser-debug") || !slices.Contains(optIn, "semgrep") {
		t.Fatalf("opt-in %v", optIn)
	}
	writeRecord(t, home, nil, []string{"nvm"})
	if enabled, _ := skills.EnabledOptional(repo, home, nil, nil); len(enabled) > 0 {
		t.Fatalf("enabled %v", enabled)
	}
	optIn, _ = newTestApp(t, repo, home, false, nil).InstalledOptInComponents(nil)
	if slices.Contains(optIn, "browser-debug") || slices.Contains(optIn, "semgrep") {
		t.Fatalf("opt-in %v", optIn)
	}
}

func TestARenamedComponentKeepsItsSkill(t *testing.T) {
	known := py.NewObject("components", py.NewObject("new-name", py.NewObject("renamed_from", []any{"old-name"})))
	home := tempHome(t)
	if skills.ComponentInstalled(home, "new-name", known) {
		t.Fatal("installed with no record")
	}
	writeRecord(t, home, []string{"old-name"}, nil)
	if !skills.ComponentInstalled(home, "new-name", known) {
		t.Fatal("the former name's record does not count")
	}
	os.Remove(filepath.Join(home, paths.InstallRecord))
	writeFile(t, filepath.Join(home, ".local/state/loomatic/old-name.installed"), []byte("x\n"), 0o644)
	if !skills.ComponentInstalled(home, "new-name", known) {
		t.Fatal("the former name's marker does not count")
	}
	if skills.ComponentInstalled(home, "new-name", nil) {
		t.Fatal("without the manifest: own name only")
	}
}

// packageStubs stub the Pi pinned-extension and package-list steps.
var packageStubs = &Stubs{PiExtensions: func(*App) error { return nil },
	PackageLists: func(*App, []string) error { return nil }}

func TestARecordedAdoptedDependencyKeepsItsSkillOnTheNextInstall(t *testing.T) {
	repo := fixtureRepo(t)
	home := filepath.Join(tempHome(t), "home")
	writeRecord(t, home, skillHarnesses, []string{"playwright-cli", "semgrep"})
	// agent-shell's, worktrunk's and browser-debug's Go commands (#308).
	if _, err := fixture.ProvideFakeGo(home, repo); err != nil {
		t.Fatal(err)
	}
	optIn, _ := newTestApp(t, repo, home, false, nil).InstalledOptInComponents(nil)
	if !slices.Contains(optIn, "browser-debug") || !slices.Contains(optIn, "semgrep") {
		t.Fatalf("opt-in %v", optIn)
	}
	// Hermetic: no Pi binary here or on CI, so its pinned-extension step is stubbed, and so are the package lists.
	a := newTestApp(t, fixtureRepo(t), home, false, nil)
	a.stubs = packageStubs
	if err := a.ApplyInstall(append(slices.Clone(skillHarnesses), "browser-debug", "semgrep"), false); err != nil {
		t.Fatalf("%v\n%s", err, a.out)
	}
	for harness, directory := range skillDirs {
		for _, name := range []string{"browser-debug", "semgrep"} {
			if !bytes.Equal(readFile(t, filepath.Join(home, directory, name, "SKILL.md")),
				readFile(t, filepath.Join(repo, "skills", name, "SKILL.md"))) {
				t.Fatalf("%s %s", harness, name)
			}
		}
		if fileExists(filepath.Join(home, directory, "api-probes")) {
			t.Fatalf("%s has api-probes", harness)
		}
	}
	for _, name := range []string{"browser-debug", "semgrep"} {
		if !fileExists(filepath.Join(home, ".local/state/loomatic", name+".installed")) {
			t.Fatalf("no %s marker", name)
		}
	}
	recorded, _ := py.StringList(py.Dict(readJSON(t, filepath.Join(home, paths.InstallRecord))).Value("components"))
	if !slices.Contains(recorded, "browser-debug") || !slices.Contains(recorded, "semgrep") {
		t.Fatalf("recorded %v", recorded)
	}
}

func TestUnselectedOptionalSkillRetiresExactCopiesAndKeepsEditedOnesInEveryHarness(t *testing.T) {
	repo := fixtureRepo(t)
	source := readFile(t, filepath.Join(repo, "skills/semgrep/SKILL.md"))
	for _, edited := range []bool{false, true} {
		home := tempHome(t)
		writeRecord(t, home, nil, []string{"semgrep"}) // adopted: every harness gets the skill
		installSkills(t, home, true, skillHarnesses...)
		for _, directory := range skillDirs {
			if !bytes.Equal(readFile(t, filepath.Join(home, directory, "semgrep/SKILL.md")), source) {
				t.Fatalf("%s has no semgrep skill", directory)
			}
		}
		receipt := filepath.Join(home, ".codex/skills/.loomatic-managed.json")
		claimed := func() bool {
			names, _ := py.StringList(py.Dict(readJSON(t, receipt)).Value("managed_skill_dirs"))
			return slices.Contains(names, "semgrep")
		}
		if !claimed() {
			t.Fatal("the receipt does not claim semgrep")
		}
		if edited {
			for _, directory := range skillDirs {
				writeFile(t, filepath.Join(home, directory, "semgrep/SKILL.md"), append(slices.Clone(source),
					[]byte("local note\n")...), 0o644)
			}
		}
		writeRecord(t, home, nil, nil)
		a := installSkills(t, home, true, skillHarnesses...)
		for harness, directory := range skillDirs {
			if fileExists(filepath.Join(home, directory, "semgrep/SKILL.md")) != edited ||
				fileExists(filepath.Join(a.BackupDir, directory, "semgrep/SKILL.md")) == edited ||
				!fileExists(filepath.Join(home, directory, "implementation/SKILL.md")) {
				t.Fatalf("edited %v, %s", edited, harness)
			}
		}
		// An edited Codex copy stays claimed by the receipt, so each later sync reports it again.
		if claimed() != edited || strings.Contains(a.out.String(), "Preserving modified optional skill") != edited {
			t.Fatalf("edited %v: receipt or log", edited)
		}
	}
}

func TestASkippedDependencyInstallNeitherEnablesNorRecordsADependenciesComponent(t *testing.T) {
	home := tempHome(t)
	installSkills(t, home, true, "claude", "browser-debug")
	recorded, _ := py.StringList(py.Dict(readJSON(t, filepath.Join(home, paths.InstallRecord))).Value("components"))
	if fileExists(filepath.Join(home, ".claude/skills/browser-debug")) ||
		fileExists(filepath.Join(home, ".local/state/loomatic/browser-debug.installed")) || slices.Contains(recorded, "browser-debug") {
		t.Fatal("a skipped dependency install enabled browser-debug")
	}
	// A plain sync component (posting) syncs without dependencies: its optional skill comes with it.
	installSkills(t, home, true, "claude", "posting")
	if !fileExists(filepath.Join(home, ".claude/skills/api-probes/SKILL.md")) {
		t.Fatal("no api-probes skill")
	}
}

// A component with a go sync root (discord) the configuration-only sync stops (no pinned Go, GoReady) and that the
// home did not have brings nothing: no command, no marker, no record entry, no optional skill, and no installed
// harness is pulled into the sync for it (SkillDependents).
func TestAComponentItsGoCannotBuildNeitherEnablesNorRecordsItself(t *testing.T) {
	home := tempHome(t)
	marker, binary := filepath.Join(home, ".local/state/loomatic/discord.installed"), filepath.Join(home, ".local/bin/discord-bot")
	recorded := func() []string {
		names, _ := py.StringList(py.Dict(readJSON(t, filepath.Join(home, paths.InstallRecord))).Value("components"))
		return names
	}
	dependents := func() []string {
		got, err := newTestApp(t, fixtureRepo(t), home, false, nil).SkillDependents([]string{"discord"}, true)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	installSkills(t, home, true, "claude")
	if got := dependents(); len(got) != 0 {
		t.Fatalf("dependents %v", got)
	}
	a := installSkills(t, home, true, "claude", "discord")
	if !reflect.DeepEqual(a.StoppedComponents, map[string]bool{"discord": true}) || fileExists(filepath.Join(home, ".claude/skills/discord")) ||
		fileExists(binary) || fileExists(marker) || slices.Contains(recorded(), "discord") {
		t.Fatalf("stopped %v: discord brought something", a.StoppedComponents)
	}
	// With the pinned Go there, the same sync builds its command and brings its skill.
	if _, err := fixture.ProvideFakeGo(home, fixtureRepo(t)); err != nil {
		t.Fatal(err)
	}
	if got := dependents(); !slices.Equal(got, []string{"claude"}) {
		t.Fatalf("dependents %v", got)
	}
	a = installSkills(t, home, true, "claude", "discord")
	if len(a.StoppedComponents) != 0 || !isFile(binary) || !isFile(marker) || !slices.Contains(recorded(), "discord") {
		t.Fatalf("stopped %v: discord was not synced", a.StoppedComponents)
	}
}

func TestSelectingASkillComponentAloneSyncsTheInstalledHarnesses(t *testing.T) {
	repo := fixtureRepo(t)
	home := tempHome(t)
	dependents := func(a *App, components []string, skip bool) []string {
		t.Helper()
		got, err := a.SkillDependents(components, skip)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := dependents(newTestApp(t, repo, home, false, nil).App, []string{"browser-debug"}, false); len(got) > 0 {
		t.Fatalf("no harness installed: %v", got)
	}
	installSkills(t, home, true, "claude", "pi")
	a := newTestApp(t, repo, home, false, nil).App
	for _, item := range []struct {
		components []string
		skip       bool
		want       []string
	}{{[]string{"browser-debug"}, false, []string{"claude", "pi"}}, {[]string{"browser-debug"}, true, nil},
		{[]string{"claude", "posting"}, false, []string{"pi"}}, {[]string{"lazydocker"}, false, nil}} {
		if got := dependents(a, item.components, item.skip); !reflect.DeepEqual(got, item.want) && (len(got) > 0 || len(item.want) > 0) {
			t.Fatalf("%v %v: %v", item.components, item.skip, got)
		}
	}
	// A component a selected one implies counts too: here lazydocker implies browser-debug.
	implying := py.DeepCopy(loadManifest(t, repo)).(*py.Object)
	py.Dict(py.Dict(implying.Value("components")).Value("lazydocker")).Set("implies", []any{"browser-debug"})
	if got := dependents(manifestApp(t, repo, home, implying).App, []string{"lazydocker"}, false); !reflect.DeepEqual(got,
		[]string{"claude", "pi"}) {
		t.Fatalf("implied %v", got)
	}
	writeRecord(t, home, nil, []string{"playwright-cli"})
	if got := dependents(newTestApp(t, repo, home, false, nil).App, []string{"browser-debug"}, false); len(got) > 0 {
		t.Fatalf("already enabled: %v", got)
	}
}

func relativeFiles(t *testing.T, root string) []string {
	var out []string
	_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Type().IsRegular() {
			relative, _ := filepath.Rel(root, path)
			out = append(out, relative)
		}
		return nil
	})
	sort.Strings(out)
	return out
}

func TestEveryHarnessInstallsTheForgeScriptsFromToolsForgeLib(t *testing.T) {
	repo := fixtureRepo(t)
	lib := filepath.Join(repo, "tools/forge/lib")
	var tool []string
	for _, item := range relativeFiles(t, lib) {
		if !strings.Contains(item, "__pycache__") && !strings.HasSuffix(item, ".pyc") {
			tool = append(tool, item)
		}
	}
	if !slices.Contains(tool, "forge_task.py") || !slices.Contains(tool, "forge/__init__.py") {
		t.Fatalf("tool %v", tool)
	}
	selection, _ := skills.Load(repo)
	want := map[string]string{}
	for _, item := range tool {
		want["scripts/"+item] = "tools/forge/lib/" + item
	}
	if !reflect.DeepEqual(selection.Sources["forge-pr-workflow"], want) {
		t.Fatalf("sources %v", selection.Sources["forge-pr-workflow"])
	}
	home := tempHome(t)
	expected := []string{"SKILL.md"}
	for _, item := range tool {
		expected = append(expected, "scripts/"+item)
	}
	sort.Strings(expected)
	for range 2 {
		installSkills(t, home, true, skillHarnesses...)
		for harness, directory := range skillDirs {
			installed := filepath.Join(home, directory, "forge-pr-workflow")
			if got := relativeFiles(t, installed); !reflect.DeepEqual(got, expected) {
				t.Fatalf("%s: %v", harness, got)
			}
			for _, item := range tool {
				if !bytes.Equal(readFile(t, filepath.Join(installed, "scripts", item)), readFile(t, filepath.Join(lib, item))) {
					t.Fatalf("%s: %s", harness, item)
				}
			}
			if !bytes.Equal(readFile(t, filepath.Join(installed, "SKILL.md")),
				readFile(t, filepath.Join(repo, "skills/forge-pr-workflow/SKILL.md"))) {
				t.Fatalf("%s: SKILL.md", harness)
			}
		}
	}
}

// assemblyRepo is a repository whose skill demo has its own SKILL.md and agents/ metadata and maps files from tools/.
func assemblyRepo(t *testing.T, root, files string) string {
	repo := filepath.Join(root, "repo")
	for relative, text := range map[string]string{"skills/demo/SKILL.md": "---\nname: demo\n---\n",
		"skills/demo/agents/openai.yaml": "interface: {}\n", "tools/demo/lib/run.py": "print('run')\n",
		"tools/demo/lib/pkg/__init__.py": ""} {
		writeFile(t, filepath.Join(repo, relative), []byte(text), 0o644)
	}
	writeFile(t, filepath.Join(repo, "skills/selection.toml"), []byte("[skills]\ndemo = "+files+"\n"), 0o644)
	return repo
}

func TestASkillFileFromAnExternalSourceMustBeAFileUnderTools(t *testing.T) {
	for entry, message := range map[string]string{
		`{ path = "scripts/x.py", source = "../tools/x.py" }`:        "is not a file under tools/",
		`{ path = "scripts/x.py", source = "tools/../skills/x.py" }`: "is not a file under tools/",
		`{ path = "scripts/x.py", source = "tools/a/../../x.py" }`:   "is not a file under tools/",
		`{ path = "scripts/x.py", source = "/repo/tools/x.py" }`:     "is not a file under tools/",
		`{ path = "scripts/x.py", source = "scripts/x.py" }`:         "is not a file under tools/",
		`{ path = "scripts/x.py", source = "tools" }`:                "is not a file under tools/",
		`{ path = "scripts/x.py", source = "tools//x.py" }`:          "is not a file under tools/",
		`{ path = "scripts/x.py", source = 1 }`:                      "is not a file under tools/",
		`{ path = "scripts/x.py" }`:                                  "an external source is",
		`{ path = "scripts/x.py", source = "tools/x.py", mode = 1 }`: "an external source is",
		`{ path = "SKILL.md", source = "tools/x.py" }`:               "SKILL.md comes from the skill's directory",
		`{ path = "../x.py", source = "tools/x.py" }`:                "Invalid skill selection path",
		`{ path = "/x.py", source = "tools/x.py" }`:                  "Invalid skill selection path",
	} {
		repo := assemblyRepo(t, tempHome(t), `["SKILL.md", `+entry+`]`)
		if _, err := skills.Load(repo); err == nil || !strings.Contains(err.Error(), message) { // refused, never a crash
			t.Fatalf("%s: got %v", entry, err)
		}
	}
}

func TestAnExternalSourceMustResolveToAFileInsideTools(t *testing.T) {
	for label, item := range map[string]struct{ source, link, to string }{
		"directory":           {"tools/demo/lib", "", ""},
		"missing":             {"tools/demo/lib/missing.py", "", ""},
		"symlinked directory": {"tools/outside-dir/secret.py", "tools/outside-dir", "outside"},
		"symlinked file":      {"tools/demo/lib/link.py", "tools/demo/lib/link.py", "outside/secret.py"},
	} {
		root := tempHome(t)
		repo := assemblyRepo(t, root, `["SKILL.md", { path = "scripts/x.py", source = "`+item.source+`" }]`)
		writeFile(t, filepath.Join(repo, "outside/secret.py"), []byte("secret\n"), 0o644)
		if item.link != "" {
			if err := os.Symlink(filepath.Join(repo, item.to), filepath.Join(repo, item.link)); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := skills.Whitelist(repo, filepath.Join(root, "home"), nil); err == nil ||
			!strings.Contains(err.Error(), "is not a file under tools/") {
			t.Fatalf("%s: got %v", label, err)
		}
	}
}

func TestAnExternalSourceIsInstalledAtItsPathInsideTheSkill(t *testing.T) {
	root := tempHome(t)
	repo := assemblyRepo(t, root, `["SKILL.md", { path = "scripts/run.py", source = "tools/demo/lib/run.py" },`+
		` { path = "scripts/pkg/__init__.py", source = "tools/demo/lib/pkg/__init__.py" }]`)
	home := filepath.Join(root, "home")
	selection, err := skills.Load(repo)
	if err != nil {
		t.Fatal(err)
	}
	if got := selection.Files("demo"); !reflect.DeepEqual(got, []string{"SKILL.md", "scripts/run.py", "scripts/pkg/__init__.py"}) {
		t.Fatalf("files %v", got)
	}
	whitelist, err := skills.Whitelist(repo, home, nil)
	if err != nil || !reflect.DeepEqual(whitelist, []skills.Entry{{Skill: "demo", Relative: "SKILL.md", Source: filepath.Join(repo, "skills/demo/SKILL.md")},
		{Skill: "demo", Relative: "scripts/run.py", Source: filepath.Join(repo, "tools/demo/lib/run.py")},
		{Skill: "demo", Relative: "scripts/pkg/__init__.py", Source: filepath.Join(repo, "tools/demo/lib/pkg/__init__.py")}}) {
		t.Fatalf("whitelist %v %v", whitelist, err)
	}
	assembled := func() map[string]string {
		pairs, err := skills.Assembled(repo, "demo")
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, pair := range pairs {
			out[pair[0]] = pair[1]
		}
		return out
	}
	if got := assembled(); !reflect.DeepEqual(got, map[string]string{"SKILL.md": filepath.Join(repo, "skills/demo/SKILL.md"),
		"agents/openai.yaml":      filepath.Join(repo, "skills/demo/agents/openai.yaml"),
		"scripts/pkg/__init__.py": filepath.Join(repo, "tools/demo/lib/pkg/__init__.py"),
		"scripts/run.py":          filepath.Join(repo, "tools/demo/lib/run.py")}) {
		t.Fatalf("assembled %v", got)
	}
	a := manifestApp(t, repo, home, loadManifest(t, fixtureRepo(t)))
	for range 2 { // a second sync keeps the assembled files (delete mirrors the assembled tree)
		if err := a.SyncCodexSkills(); err != nil {
			t.Fatal(err)
		}
	}
	installed := filepath.Join(home, ".codex/skills/demo")
	if got := relativeFiles(t, installed); !reflect.DeepEqual(got, []string{"SKILL.md", "agents/openai.yaml",
		"scripts/pkg/__init__.py", "scripts/run.py"}) {
		t.Fatalf("installed %v", got)
	}
	if string(readFile(t, filepath.Join(installed, "scripts/run.py"))) != "print('run')\n" ||
		!skills.ExactCopy(home, installed, assembled()) {
		t.Fatal("not an exact copy")
	}
	// A file both in the skill's directory and mapped from an external source is refused.
	writeFile(t, filepath.Join(repo, "skills/demo/scripts/run.py"), []byte("print('shadow')\n"), 0o644)
	if _, err := skills.Assembled(repo, "demo"); err == nil || !strings.Contains(err.Error(),
		"is both in skills/demo and mapped from tools/demo/lib/run.py") {
		t.Fatalf("got %v", err)
	}
}

// One App, two installs (#311): the second decides Go readiness again and starts with no stopped component, so a
// decision of the first (no pinned Go then) does not stop discord once the pinned Go is there.
func TestAReusedAppDecidesGoReadinessAgainForEachInstall(t *testing.T) {
	home := tempHome(t)
	binary := filepath.Join(home, ".local/bin/discord-bot")
	a := newTestApp(t, fixtureRepo(t), home, false, nil)
	if err := a.ApplyInstall([]string{"discord"}, true); err != nil {
		t.Fatalf("%v\n%s", err, a.out)
	}
	if !a.StoppedComponents["discord"] || fileExists(binary) {
		t.Fatalf("stopped %v: discord synced without the pinned Go", a.StoppedComponents)
	}
	if _, err := fixture.ProvideFakeGo(home, fixtureRepo(t)); err != nil {
		t.Fatal(err)
	}
	if err := a.ApplyInstall([]string{"discord"}, true); err != nil {
		t.Fatalf("%v\n%s", err, a.out)
	}
	if len(a.StoppedComponents) != 0 || !isFile(binary) {
		t.Errorf("stopped %v: the second install kept the first one's Go readiness", a.StoppedComponents)
	}
}

// The selection's preflight before Go readiness leaves its kits to their own after their migration (#311, PR #321's
// re-review): a selection of kits only checks no component, never the doctor's every component (a nil list).
func TestTheSelectionPreflightOfKitsOnlyChecksNoComponent(t *testing.T) {
	a := newTestApp(t, fixtureRepo(t), tempHome(t), false, nil)
	var asked [][]string
	a.stubs = &Stubs{Doctor: func(_ *App, components []string, _ bool) *py.Object {
		asked = append(asked, components)
		return py.NewObject("issues", []any{})
	}}
	if err := a.selectionPreflight([]string{"colab-llm"})(); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || asked[0] == nil || len(asked[0]) != 0 {
		t.Errorf("the doctor checked %#v, want one check of no component", asked)
	}
}
