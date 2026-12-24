package repo

// The port of test_go_module.py (#312): the Go module of the port (#303, stage 0 #304): one pinned Go everywhere, the
// approved dependencies, offline builds. The Go of installer/mise.toml is the one CI sets up (actions/setup-go, pinned
// by commit SHA, in _go-unit.yml, pr-gate.yml, on-demand.yml, on-demand-rerun.yml, release.yml (aliased in its
// reproduce job; no cache: a release builds from freshly downloaded modules only) and, behind its `go` input,
// _node-unit.yml); go.mod's `go` directive is the pin's language version; it requires directly
// only the dependencies the owner approved, go.sum pins every one, no Loomatic Go file imports another module, none is
// vendored, every Go command of the workflows runs offline, and every Go test package runs under the Go test kit.

import (
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var (
	setupGo        = regexp.MustCompile(`(?m)^\s+(?:- )?uses: actions/setup-go@([0-9a-f]{40}) # (v\d+\.\d+\.\d+)$`)
	setupGoVersion = regexp.MustCompile(`(?m)^\s+go-version: "([^"]+)" # installer/mise\.toml go$`)
	goEnvSettings  = []string{"GOTOOLCHAIN: local", "GOFLAGS: -mod=readonly", `GOWORK: "off"`, `CGO_ENABLED: "0"`}
	setupGoFiles   = []string{"_go-unit.yml", "pr-gate.yml", "on-demand.yml", "_node-unit.yml", "on-demand-rerun.yml", "release.yml"}
	// approvedModules are the owner's approved dependencies (principle 2): a new one is a new owner decision.
	approvedModules = []string{"github.com/BurntSushi/toml", "golang.org/x/sys", "golang.org/x/term", "modernc.org/sqlite"}
)

const loomaticModule = "github.com/whirmill/loomatic"

func pinnedGo(t *testing.T) string {
	t.Helper()
	pin, _ := table(tomlMap(t, "installer/mise.toml"), "tools")["go"].(string)
	return pin
}

func workflow(t *testing.T, name string) string {
	t.Helper()
	return readRepo(t, ".github/workflows/"+name)
}

// goRequirements is go.mod's requirements (a `require` line or block): module -> version; indirect: "" every one,
// "yes" only those marked `// indirect`, "no" only the others.
func goRequirements(text, indirect string) map[string]string {
	found := map[string]string{}
	block := false
	for _, raw := range strings.Split(text, "\n") {
		line, comment, hasComment := strings.Cut(raw, "//")
		line = strings.TrimSpace(line)
		if indirect != "" && line != "" && line != "require (" && line != ")" {
			marked := hasComment && strings.TrimSpace(comment) == "indirect"
			if marked != (indirect == "yes") {
				continue
			}
		}
		switch {
		case line == "require (":
			block = true
		case block && line == ")":
			block = false
		case block && line != "":
			fields := strings.Fields(line)
			found[fields[0]] = fields[1]
		case strings.HasPrefix(line, "require "):
			fields := strings.Fields(strings.TrimPrefix(line, "require "))
			found[fields[0]] = fields[1]
		}
	}
	return found
}

func TestThePinnedGoIsAnExactVersion(t *testing.T) {
	if !regexp.MustCompile(`^1\.\d+\.\d+$`).MatchString(pinnedGo(t)) {
		t.Errorf("installer/mise.toml's go %q is no exact version", pinnedGo(t))
	}
}

func TestCISetsUpThePinnedGoByCommitSHA(t *testing.T) {
	for _, file := range setupGoFiles {
		text := workflow(t, file)
		if len(setupGo.FindAllString(text, -1)) != 1 {
			t.Errorf("%s: actions/setup-go once, pinned by commit SHA with its tag", file)
		}
		if versions := setupGoVersion.FindAllStringSubmatch(text, -1); len(versions) != 1 || versions[0][1] != pinnedGo(t) {
			t.Errorf("%s: setup-go's go-version is installer/mise.toml's go", file)
		}
		if file == "release.yml" {
			// A release restores no module or build cache: it builds from what go.sum pins, downloaded and verified.
			if !strings.Contains(text, "          cache: false\n") || strings.Contains(text, "cache: true") {
				t.Errorf("%s: a release builds without a cache", file)
			}
		} else if !strings.Contains(text, "          cache: true\n          cache-dependency-path: go.sum\n") {
			// The module and build caches keyed on go.sum (the modules are downloaded, not committed).
			t.Errorf("%s: no cache keyed on go.sum", file)
		}
		for _, banned := range []string{"GOPROXY", "GOSUMDB", "-mod=vendor"} {
			if strings.Contains(text, banned) {
				t.Errorf("%s names %s", file, banned)
			}
		}
	}
}

func TestTheWorkflowsPinTheSameSetupGo(t *testing.T) {
	pins := map[string]bool{}
	for _, file := range setupGoFiles {
		if match := setupGo.FindStringSubmatch(workflow(t, file)); match != nil {
			pins[match[1]+" "+match[2]] = true
		}
	}
	if len(pins) != 1 {
		t.Errorf("setup-go pins: %v", slices.Collect(maps.Keys(pins)))
	}
}

func TestTheNodeUnitSetsUpGoBehindItsGoInput(t *testing.T) {
	// Its suites that build or run a Go command ask for it (`go: true`); the others install no Go.
	input := regexp.MustCompile(`(?m)^      go:\n        description: .+\n        required: false\n        type: boolean\n        default: false$`)
	step := regexp.MustCompile(`(?m)^      - if: \$\{\{ inputs\.go \}\}\n        uses: actions/setup-go@`)
	for _, file := range []string{"_node-unit.yml"} {
		text := workflow(t, file)
		if !input.MatchString(text) || !step.MatchString(text) {
			t.Errorf("%s: no setup-go behind its go input", file)
		}
	}
}

func TestTheFixtureHomeInstallsExposeThePinnedGoWhereTheInstallerResolvesIt(t *testing.T) {
	// pr-gate's steps (Ubuntu) and on-demand's verify-macos job. The configuration-only sync into the fixture home builds
	// a default component's go sync roots: the installer resolves the pinned Go at
	// <MISE_DATA_DIR>/installs/go/<version>/bin/go (the wrapper installer/sync, to build itself, and the installer's mise
	// Go for the sync roots), offline from the runner's caches.
	for file, header := range map[string]string{"pr-gate.yml": "\n  pr-gate:\n", "on-demand.yml": "\n  verify-macos:\n"} {
		text := workflow(t, file)
		start := strings.Index(text, header)
		if start < 0 {
			t.Errorf("%s has no job %s", file, strings.TrimSpace(header))
			continue
		}
		verify := text[start:]
		if versions := setupGoVersion.FindAllStringSubmatch(verify, -1); !setupGo.MatchString(verify) || len(versions) != 1 || versions[0][1] != pinnedGo(t) {
			t.Errorf("%s: the verify job does not set up the pinned Go", file)
		}
		home := `"$RUNNER_TEMP/fixture-home/.local/share/mise/installs/go"`
		for _, part := range []string{"installs=" + home,
			`ln -s "$(go env GOROOT)" "$installs/` + pinnedGo(t) + `" # installer/mise.toml go`,
			`echo "GOMODCACHE=$(go env GOMODCACHE)" >> "$GITHUB_ENV"`, `echo "GOCACHE=$(go env GOCACHE)" >> "$GITHUB_ENV"`,
			`MISE_DATA_DIR="$home/.local/share/mise" installer/sync install --yes`} {
			if !strings.Contains(verify, part) {
				t.Errorf("%s: the verify job lacks %s", file, part)
			}
		}
		download, expose := strings.Index(verify, "go mod download\n"), strings.Index(verify, "- name: Expose the pinned Go")
		install, probes := strings.Index(verify, "- name: Install into a fixture home"), strings.Index(verify, "- name: Verify the fixture home")
		if download < 0 || expose < 0 || install < max(download, expose) || probes < install {
			t.Errorf("%s: not the modules and the pinned Go, then the install, then its verify", file)
		}
		if script := stepScript(t, file, "Verify the fixture home"); !strings.HasSuffix(script, " installer/sync verify\n") {
			t.Errorf("%s: the verify step runs %q", file, script)
		}
	}
}

func TestTheGoCommandsOfCIRunOffline(t *testing.T) {
	for _, file := range []string{"_go-unit.yml", "pr-gate.yml", "on-demand-rerun.yml", "release.yml"} {
		text := workflow(t, file)
		for _, setting := range goEnvSettings {
			if !strings.Contains(text, setting) {
				t.Errorf("%s: %s", file, setting)
			}
		}
	}
}

func TestGoModNamesTheRepositoryAndThePinsLanguageVersion(t *testing.T) {
	text := readRepo(t, "go.mod")
	if !regexp.MustCompile(`(?m)^module github\.com/whirmill/loomatic$`).MatchString(text) {
		t.Error("go.mod's module is not the repository's")
	}
	match := regexp.MustCompile(`(?m)^go (\d+\.\d+)(?:\.(\d+))?$`).FindStringSubmatch(text)
	if match == nil {
		t.Fatal("go.mod has no go directive")
	}
	parts := strings.Split(pinnedGo(t), ".")
	if majorMinor := parts[0] + "." + parts[1]; match[1] != majorMinor {
		t.Errorf("go.mod's go %s is not the pin's language version %s", match[1], majorMinor)
	}
	patch, _ := strconv.Atoi(match[2])
	if pinPatch, _ := strconv.Atoi(parts[2]); patch > pinPatch {
		t.Error("go.mod needs a newer Go than the pin")
	}
	if regexp.MustCompile(`(?m)^toolchain `).MatchString(text) {
		t.Error("no toolchain line: GOTOOLCHAIN=local is the pin's")
	}
}

func TestGoModRequiresOnlyTheApprovedDependenciesAndGoSumPinsEach(t *testing.T) {
	text := readRepo(t, "go.mod")
	if direct := slices.Sorted(maps.Keys(goRequirements(text, "no"))); !slices.Equal(direct, approvedModules) {
		t.Errorf("a new Go dependency needs the owner's decision (principle 2): %v", direct)
	}
	sums := readRepo(t, "go.sum")
	for module, version := range goRequirements(text, "") {
		if !strings.Contains(sums, module+" "+version+" h1:") || !strings.Contains(sums, module+" "+version+"/go.mod h1:") {
			t.Errorf("go.sum does not pin %s %s", module, version)
		}
	}
}

func TestNoModuleIsVendored(t *testing.T) {
	// Downloaded into the module cache, never committed (#304, owner): vendor/ is ignored and never tracked.
	if !strings.Contains(readRepo(t, ".gitignore"), "\n/vendor/\n") {
		t.Error(".gitignore does not ignore /vendor/")
	}
	checkoutOnly(t)
	if tracked := gitOutput(t, "-C", repoRoot(t), "ls-files", "--", "vendor"); tracked != "" {
		t.Errorf("tracked under vendor/: %s", tracked)
	}
}

func TestAMergeChangingTheGoModulePrintsTheExplicitInstall(t *testing.T) {
	// The configuration-only post-merge builds offline from the module cache; only an explicit install downloads.
	packages := table(tomlMap(t, ".agents/forge.toml"), "post_merge", "packages")
	paths := stringList(t, packages["paths"])
	if !slices.Contains(paths, "go.mod") || !slices.Contains(paths, "go.sum") {
		t.Errorf("[post_merge.packages] paths: %v", paths)
	}
	if command, _ := packages["command"].(string); command != "installer/sync install --yes" {
		t.Errorf("[post_merge.packages] command: %q", command)
	}
}

// loomaticGoFiles is Loomatic's own Go files (testdata/ aside, and an untracked vendor/ of a local experiment), as
// repository-relative paths.
func loomaticGoFiles(t *testing.T) []string {
	root := repoRoot(t)
	var found []string
	for _, path := range walkFiles(t, root, func(path string) bool { return strings.HasSuffix(path, ".go") }) {
		relative := rel(t, root, path)
		parts := strings.Split(relative, "/")
		if !slices.ContainsFunc(parts, func(part string) bool {
			return part == "vendor" || part == "testdata" || part == "node_modules" || part == ".git"
		}) {
			found = append(found, relative)
		}
	}
	return found
}

// goImports is the import paths of a Go source (both forms, read by Go's parser).
func goImports(t *testing.T, source string) []string {
	file, err := parser.ParseFile(token.NewFileSet(), "", source, parser.ImportsOnly)
	if err != nil {
		t.Fatalf("parse imports: %v", err)
	}
	var found []string
	for _, spec := range file.Imports {
		path, _ := strconv.Unquote(spec.Path.Value)
		found = append(found, path)
	}
	slices.Sort(found)
	return found
}

func TestLoomaticGoImportsOnlyTheStandardLibraryItselfAndTheApprovedModules(t *testing.T) {
	files := loomaticGoFiles(t)
	if !slices.Contains(files, "tests/gokit/gokit.go") {
		t.Fatal("tests/gokit/gokit.go is not found")
	}
	for _, file := range files {
		for _, name := range goImports(t, readRepo(t, file)) {
			if !strings.Contains(strings.Split(name, "/")[0], ".") || strings.HasPrefix(name, loomaticModule) {
				continue
			}
			if !slices.ContainsFunc(approvedModules, func(module string) bool {
				return name == module || strings.HasPrefix(name, module+"/")
			}) {
				t.Errorf("%s imports %s", file, name)
			}
		}
	}
}

func TestEveryGoTestPackageRunsUnderTheTestKit(t *testing.T) {
	// Go has no plugin loaded for every package: each test package's TestMain calls gokit.Main (or its tests build
	// their processes' environment with gokit.Env); the kit's own calls Main.
	packages := map[string][]string{}
	for _, file := range loomaticGoFiles(t) {
		if strings.HasSuffix(file, "_test.go") {
			packages[filepath.Dir(file)] = append(packages[filepath.Dir(file)], file)
		}
	}
	for _, required := range []string{"tests/gokit", "internal/cli", "tests/repo"} {
		if _, ok := packages[required]; !ok {
			t.Errorf("no Go test package %s", required)
		}
	}
	uses := regexp.MustCompile(`\bgokit\.(Main|Env)\(`)
	own := regexp.MustCompile(`os\.Exit\(Main\(m\)\)`)
	for directory, tests := range packages {
		pattern := uses
		if directory == "tests/gokit" {
			pattern = own
		}
		if !slices.ContainsFunc(tests, func(file string) bool { return pattern.MatchString(readRepo(t, file)) }) {
			t.Errorf("%s does not use tests/gokit", directory)
		}
	}
}

func TestTheImportReaderReadsBothForms(t *testing.T) {
	text := "package x\nimport \"os\"\nimport (\n\t\"fmt\"\n\t_ \"modernc.org/sqlite\"\n\tx \"golang.org/x/term\"\n)\n"
	if got := goImports(t, text); !slices.Equal(got, []string{"fmt", "golang.org/x/term", "modernc.org/sqlite", "os"}) {
		t.Errorf("got %v", got)
	}
}

func TestTheRequirementsReaderReadsBothForms(t *testing.T) {
	block := "require (\n\ta v1 // indirect\n\tb v2\n)\n"
	for _, check := range []struct {
		text, indirect string
		want           map[string]string
	}{
		{"require a v1\n", "", map[string]string{"a": "v1"}},
		{block, "", map[string]string{"a": "v1", "b": "v2"}},
		{block, "yes", map[string]string{"a": "v1"}},
		{block, "no", map[string]string{"b": "v2"}},
	} {
		if got := goRequirements(check.text, check.indirect); !maps.Equal(got, check.want) {
			t.Errorf("%q (%s): %v", check.text, check.indirect, got)
		}
	}
}

// goUnitPython is the Python a Go unit may still track: the scripts the GPU kits push to a rented GPU machine and
// run there (owner, #309); nothing of a Go unit runs Python on Loomatic's machines.
var goUnitPython = []string{
	"tools/gpu/providers/azure/remote/azure_guard.py",
	"tools/gpu/providers/vast/remote/guard.py",
	"tools/gpu/remote/fetch.py",
	"tools/gpu/remote/watch.py",
}

func TestAGoUnitTracksNoPythonButTheGPUKitsRemoteScripts(t *testing.T) {
	root := repoRoot(t)
	var units []string
	for _, path := range glob(t, root, "tools/*/unit.toml") {
		units = append(units, rel(t, root, filepath.Dir(path)))
	}
	if !slices.Contains(units, "tools/gpu") {
		t.Fatalf("units: %v", units)
	}
	var python []string
	for _, name := range gitFiles(t, units...) {
		if _, err := os.Stat(filepath.Join(root, name)); err == nil && strings.HasSuffix(name, ".py") {
			python = append(python, name)
		}
	}
	if !slices.Equal(python, goUnitPython) {
		t.Errorf("a Go unit's Python: %v", python)
	}
}
