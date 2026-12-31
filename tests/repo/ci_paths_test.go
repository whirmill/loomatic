package repo

// The port of test_ci_paths.py (#312): the per-unit CI's path filters (stage 7f, #174): each unit workflow runs exactly
// when a change reaches its closure.
//
// A unit is a Go unit (tools/<unit>/unit.toml) or a Node package (pi-packages/<name>); Loomatic has no Python unit
// since #312 (a pyproject.toml at the root or in a tools/ directory fails the check). A unit's closure comes from the
// manifests: its own directory; the `reads` of its declaration (a Node package's "loomatic", a Go unit's unit.toml);
// the runtime code of every unit it uses (its `uses`, each with its own `uses` in turn); the files its workflow
// installs from (package.json, package-lock.json; a Go unit's go.mod, go.sum, internal/ and tests/gokit) and the
// workflow files, without a pattern another one covers. A Node unit whose `uses` reach a Go unit gets go.mod, go.sum
// and internal/ and the `go` input. Each unit workflow's on.pull_request.paths (read by a narrow reader of the one
// canonical block form, failing on any other), that closure and the unit's [[expected_jobs]] entry of
// .agents/forge.toml must be equal. The workflows run every test of their unit, pr-gate always runs Go and Node only
// (the Go repository tests included: tests/repo, tests/dotfiles and tests/pi-testkit in its Go step), a change to a doc
// no unit reads runs no unit, no pull request workflow names macOS, and on-demand.yml's scope=full runs every unit on
// Ubuntu and macOS (go-core: the shared packages, the Go test kit and the Go repository tests, on both); no workflow
// runs Python. on-demand.yml's triggers, inputs, runners and macOS subset: ci_on_demand_test.go.

import (
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var (
	ciNodeFiles = []string{"package.json", "package-lock.json"}
	ciGoFiles   = []string{"go.mod", "go.sum", "internal", "tests/gokit"} // the module, its shared packages, the kit
	// What a Node unit running a Go unit's command builds it from: the module and its shared packages.
	ciGoBuildFiles = []string{"go.mod", "go.sum", "internal"}
	// on-demand's job for the shared packages, the Go test kit, the staged-homes comparison and the Go repository tests,
	// on each runner.
	goCoreJobs     = map[string]string{"ubuntu-latest": "go-core", "macos-latest": "go-core-macos"}
	goCorePackages = []string{"./internal/...", "./tests/gokit/...", "./tests/stagedhomes/...", "./tests/repo/...",
		"./tests/dotfiles/...", "./tests/pi-testkit/..."}
	ciReusable = map[string]string{"node": "_node-unit.yml", "go": "_go-unit.yml"}
	// ciPythonTools are the Python toolchain's words no workflow step runs any more (#312): Loomatic runs no Python.
	ciPythonTools = regexp.MustCompile(`(?i)\b(?:python3?|pytest|ruff|uv|uvx)\b|setup-uv|setup-python`)
)

// pythonSteps is the lines of a workflow outside its comments and its paths items (a user tool's file, such as
// installer/uv-tools.toml, may be one) that name the Python toolchain.
func pythonSteps(text string) []string {
	var found []string
	for _, line := range strings.Split(text, "\n") {
		code, _, _ := strings.Cut(line, " #") // a trailing comment is no step
		if !strings.HasPrefix(strings.TrimLeft(code, " \t"), "#") && !ciPathItem.MatchString(code) && ciPythonTools.MatchString(code) {
			found = append(found, strings.TrimSpace(code))
		}
	}
	return found
}

type ciUnit struct {
	name, kind, directory string
	tests                 []string
	deps, reads           []string
}

// ciRepo is one repository root the closures are computed on (the checkout, or a synthetic one).
type ciRepo struct {
	t    *testing.T
	root string
}

func (r ciRepo) toml(relative string) map[string]any {
	return tomlText(r.t, readFile(r.t, filepath.Join(r.root, relative)), relative)
}

func (r ciRepo) relative(path string) string { return rel(r.t, r.root, path) }

// goUnits is the Go units by short name: each tools/<unit> directory with a unit.toml.
func (r ciRepo) goUnits() map[string]string {
	found := map[string]string{}
	for _, path := range glob(r.t, r.root, "tools/*/unit.toml") {
		found[filepath.Base(filepath.Dir(path))] = filepath.Dir(path)
	}
	return found
}

// members is every member a unit may use: the Go units (a Node package uses Go units only).
func (r ciRepo) members() map[string]string { return r.goUnits() }

// declaration is a Go unit's unit.toml.
func (r ciRepo) declaration(path string) map[string]any {
	return r.toml(r.relative(filepath.Join(path, "unit.toml")))
}

func (r ciRepo) units() (map[string]ciUnit, error) {
	found := map[string]ciUnit{}
	for short, path := range r.goUnits() {
		declared := r.toml(r.relative(filepath.Join(path, "unit.toml")))
		for key := range declared {
			if key != "uses" && key != "reads" {
				return nil, fmt.Errorf("%s: only uses and reads", filepath.Join(path, "unit.toml"))
			}
		}
		relative := r.relative(path)
		found[short] = ciUnit{short, "go", relative, []string{relative}, stringList(r.t, declared["uses"]),
			stringList(r.t, declared["reads"])}
	}
	for _, manifest := range glob(r.t, r.root, "pi-packages/*/package.json") {
		var data struct {
			Loomatic struct {
				Uses  []string `json:"uses"`
				Reads []string `json:"reads"`
			} `json:"loomatic"`
		}
		if err := json.Unmarshal([]byte(readFile(r.t, manifest)), &data); err != nil {
			r.t.Fatal(err)
		}
		relative := r.relative(filepath.Dir(manifest))
		name := filepath.Base(filepath.Dir(manifest))
		found[name] = ciUnit{name, "node", relative, []string{relative}, data.Loomatic.Uses, data.Loomatic.Reads}
	}
	return found, nil
}

func (r ciRepo) mustUnits() map[string]ciUnit {
	r.t.Helper()
	found, err := r.units()
	if err != nil {
		r.t.Fatal(err)
	}
	return found
}

// pattern is a repository path as a GitHub `paths` pattern: a directory with everything under it, a file as itself.
func (r ciRepo) pattern(relative string) string {
	path := filepath.Join(r.root, relative)
	if !exists(path) {
		r.t.Fatalf("a declared path does not exist: %s", relative)
	}
	if isDir(path) {
		return relative + "/**"
	}
	return relative
}

// runtime is a member's directory and, through its `uses`, those of the CLIs it runs.
func (r ciRepo) runtime(short string, members map[string]string, seen map[string]bool) map[string]bool {
	path, ok := members[short]
	if !ok {
		r.t.Fatalf("unknown member %q", short)
	}
	if seen[short] {
		return map[string]bool{}
	}
	found := map[string]bool{r.relative(path): true}
	next := maps.Clone(seen)
	next[short] = true
	for _, used := range stringList(r.t, r.declaration(path)["uses"]) {
		maps.Copy(found, r.runtime(used, members, next))
	}
	return found
}

func (r ciRepo) reaches(unit ciUnit, directories map[string]string) bool {
	members := r.members()
	targets := map[string]bool{}
	for _, path := range directories {
		targets[r.relative(path)] = true
	}
	for _, dep := range unit.deps {
		for directory := range r.runtime(dep, members, map[string]bool{}) {
			if targets[directory] {
				return true
			}
		}
	}
	return false
}

// reachesGo is whether a unit's `uses` (and theirs, in turn) reach a Go unit: it runs a Go command.
func (r ciRepo) reachesGo(unit ciUnit) bool { return r.reaches(unit, r.goUnits()) }

// goInputProblems: a Node unit whose `uses` reach a Go unit needs `go: true` on every job of its workflow.
func (r ciRepo) goInputProblems(unit ciUnit, called []ciJob) []string {
	if unit.kind == "go" || !r.reachesGo(unit) {
		return nil
	}
	var found []string
	for _, job := range called {
		if job.inputs["go"] != "true" {
			found = append(found, fmt.Sprintf("%s %s: its uses reach a Go unit, so it needs `go: true`", unit.name, job.id))
		}
	}
	return found
}

func (r ciRepo) hasFiles(unit ciUnit, keep func(path string) bool) bool {
	for _, path := range walkFiles(r.t, filepath.Join(r.root, unit.directory), nil) {
		if !slices.Contains(strings.Split(r.relative(path), "/"), "node_modules") && keep(path) {
			return true
		}
	}
	return false
}

func (r ciRepo) hasNodeTests(unit ciUnit) bool {
	return r.hasFiles(unit, func(path string) bool {
		base := filepath.Base(path)
		return strings.HasPrefix(base, "test_") && strings.HasSuffix(base, ".mjs")
	})
}

func (r ciRepo) closure(unit ciUnit) []string {
	members := r.members()
	paths := map[string]bool{r.pattern(unit.directory): true}
	for _, read := range unit.reads {
		paths[r.pattern(read)] = true
	}
	for _, dep := range unit.deps {
		for directory := range r.runtime(dep, members, map[string]bool{}) {
			paths[r.pattern(directory)] = true
		}
	}
	if unit.kind != "go" && r.reachesGo(unit) {
		for _, item := range ciGoBuildFiles {
			paths[r.pattern(item)] = true
		}
	}
	switch unit.kind {
	case "go":
		for _, item := range ciGoFiles {
			paths[r.pattern(item)] = true
		}
		paths[".github/workflows/_go-unit.yml"] = true
	default:
		for _, item := range ciNodeFiles {
			paths[item] = true
		}
		paths[".github/workflows/_node-unit.yml"] = true
	}
	paths[".github/workflows/unit-"+unit.name+".yml"] = true
	var found []string
	for path := range paths {
		covered := false
		for other := range paths {
			if other != path && strings.HasSuffix(other, "/**") && strings.HasPrefix(path, strings.TrimSuffix(other, "**")) {
				covered = true
			}
		}
		if !covered {
			found = append(found, path)
		}
	}
	slices.Sort(found)
	return found
}

var (
	nodeDocRead = regexp.MustCompile(`(?:join|resolve)\(\s*root\s*,\s*["'](docs(?:/[^"']*)?)["']`)
	goDocRead   = regexp.MustCompile(`(?:RepoPath\(\s*\w+\s*,\s*|Join\(\s*(?:\w*[Rr]oot|[A-Z][A-Z0-9_]*)\s*,\s*|ReadFile\(\s*)"(docs(?:/[^"]*)?)"`)
)

// docReads is the repository docs a unit's code and suites read in place (every .mjs and .go under its directory;
// the GPU kits' remote Python runs on a rented machine and reads no repository doc).
func (r ciRepo) docReads(unit ciUnit) map[string]bool {
	found := map[string]bool{}
	for _, path := range walkFiles(r.t, filepath.Join(r.root, unit.directory), nil) {
		if slices.Contains(strings.Split(r.relative(path), "/"), "node_modules") {
			continue
		}
		var pattern *regexp.Regexp
		group := 1
		switch filepath.Ext(path) {
		case ".mjs":
			pattern = nodeDocRead
		case ".go":
			pattern = goDocRead
		default:
			continue
		}
		for _, match := range pattern.FindAllStringSubmatch(readFile(r.t, path), -1) {
			found[strings.TrimRight(match[group], "/")] = true
		}
	}
	return found
}

var ciPathItem = regexp.MustCompile(`^      - "([^"\s]+)"$`)

// pullRequestPaths is the items of `on:` / `  pull_request:` / `    paths:`, each `      - "<pattern>"` on its own line.
func pullRequestPaths(text, name string) ([]string, error) {
	lines := strings.Split(text, "\n")
	start := slices.Index(lines, "on:")
	request, header := -1, -1
	if start >= 0 {
		if index := slices.Index(lines[start:], "  pull_request:"); index >= 0 {
			request = start + index
			if index := slices.Index(lines[request:], "    paths:"); index >= 0 {
				header = request + index
			}
		}
	}
	if header < 0 {
		return nil, fmt.Errorf("%s: no `on:` / `  pull_request:` / `    paths:` block in the canonical form", name)
	}
	for _, line := range lines[request+1 : header] {
		if !strings.HasPrefix(line, "    ") {
			return nil, fmt.Errorf("%s: paths outside pull_request", name)
		}
	}
	var items []string
	for _, line := range lines[header+1:] {
		trimmed := strings.TrimSpace(line)
		comment := strings.HasPrefix(strings.TrimLeft(line, " \t"), "#")
		if !strings.HasPrefix(line, "      ") && !comment && trimmed != "" {
			break
		}
		if trimmed == "" || comment {
			continue
		}
		match := ciPathItem.FindStringSubmatch(line)
		if match == nil {
			return nil, fmt.Errorf("%s: a paths item not in the canonical form `      - \"<pattern>\"`: %q", name, line)
		}
		items = append(items, match[1])
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("%s: an empty paths block", name)
	}
	if slices.ContainsFunc(items, func(item string) bool { return strings.HasPrefix(item, "!") }) {
		return nil, fmt.Errorf("%s: negations are not part of the closure form", name)
	}
	return items, nil
}

type ciJob struct {
	id, name, uses, condition, runsOn, matrixOS, matrixShard, timeout string
	inputs                                                            map[string]string
}

var (
	ciJobHeader = regexp.MustCompile(`^  ([\w-]+):$`)
	ciJobField  = regexp.MustCompile(`^    (name|uses|if|runs-on|timeout-minutes): (.+)$`)
	ciMatrixOS  = regexp.MustCompile(`^        os: (.+)$`)
	// ciMatrixShard is the lane package's os-layer shards (#505): a matrix's shard list.
	ciMatrixShard = regexp.MustCompile(`^        shard: (.+)$`)
	ciJobInput    = regexp.MustCompile(`^      ([\w-]+): (.+)$`)
)

// ciJobs is the jobs of a workflow: `  <id>:` with its name, uses, if, runs-on, its matrix's os and shard and its `with:`
// inputs, a value on its line or a block scalar (`>-` folded: its lines joined by spaces; `|` literal: by newlines)
// on the more indented lines.
func ciJobs(t testing.TB, text, name string) []ciJob {
	t.Helper()
	lines := strings.Split(text, "\n")
	start := slices.Index(lines, "jobs:")
	if start < 0 {
		t.Fatalf("%s: no jobs", name)
	}
	var found []ciJob
	within := false
	rest := lines[start+1:]
	for index := 0; index < len(rest); index++ {
		line := rest[index]
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimLeft(line, " \t"), "#") {
			continue
		}
		if match := ciJobHeader.FindStringSubmatch(line); match != nil {
			found = append(found, ciJob{id: match[1], inputs: map[string]string{}})
			within = false
		} else if match := ciJobField.FindStringSubmatch(line); match != nil {
			value := strings.Trim(strings.TrimSpace(match[2]), `"`)
			job := &found[len(found)-1]
			switch match[1] {
			case "name":
				job.name = value
			case "uses":
				job.uses = value
			case "if":
				job.condition = value
			case "runs-on":
				job.runsOn = value
			case "timeout-minutes":
				job.timeout = value
			}
			within = false
		} else if match := ciMatrixOS.FindStringSubmatch(line); match != nil {
			found[len(found)-1].matrixOS = strings.TrimSpace(match[1])
		} else if match := ciMatrixShard.FindStringSubmatch(line); match != nil {
			found[len(found)-1].matrixShard = strings.TrimSpace(match[1])
		} else if line == "    with:" {
			within = true
		} else if match := ciJobInput.FindStringSubmatch(line); within && match != nil {
			value := strings.TrimSpace(match[2])
			if value == ">-" || value == "|" {
				var block []string
				for index+1 < len(rest) && (strings.HasPrefix(rest[index+1], "        ") || strings.TrimSpace(rest[index+1]) == "") {
					index++
					if item := strings.TrimSpace(rest[index]); item != "" {
						block = append(block, item)
					}
				}
				separator := " "
				if value == "|" {
					separator = "\n"
				}
				value = strings.Join(block, separator)
			}
			found[len(found)-1].inputs[match[1]] = strings.Trim(value, `"`)
		} else if !strings.HasPrefix(line, "     ") {
			within = false
		}
	}
	return found
}

// ciShardExpression is how a job's name, and its lane-shard input, read its matrix's shard.
const ciShardExpression = "${{ matrix.shard }}"

// matrixShards is a job's matrix shard values (a flow list, each quoted or not); none without a shard matrix.
func matrixShards(job ciJob) []string {
	if job.matrixShard == "" {
		return nil
	}
	var found []string
	for _, item := range strings.Split(strings.Trim(job.matrixShard, "[]"), ",") {
		found = append(found, strings.Trim(strings.TrimSpace(item), `"'`))
	}
	return found
}

// ciJobNames is a job's names as the runs' jobs API gives them: one per matrix shard (its name's shard expression
// replaced by the value), else its name.
func ciJobNames(job ciJob) []string {
	shards := matrixShards(job)
	if len(shards) == 0 {
		return []string{job.name}
	}
	var names []string
	for _, shard := range shards {
		names = append(names, strings.ReplaceAll(job.name, ciShardExpression, shard))
	}
	return names
}

// laneShardCount is the shard count of the lane package's os-layer shard list (#505; its "shards <n>" line).
func laneShardCount(t *testing.T) int {
	t.Helper()
	match := regexp.MustCompile(`(?m)^shards (\d+)$`).FindStringSubmatch(readRepo(t, lanePackage+"/testdata/os_shards.txt"))
	if match == nil {
		t.Fatalf("%s/testdata/os_shards.txt: no \"shards <n>\" line", lanePackage)
	}
	count, err := strconv.Atoi(match[1])
	if err != nil || count < 1 || strconv.Itoa(count) != match[1] {
		t.Fatalf("%s/testdata/os_shards.txt: shards %q, want a count of at least 1", lanePackage, match[1])
	}
	return count
}

func reusableJobName(t *testing.T, file string) string {
	jobs := ciJobs(t, workflow(t, file), file)
	if len(jobs) != 1 {
		t.Fatalf("%s: %d jobs", file, len(jobs))
	}
	return jobs[0].name
}

func workflowName(t *testing.T, text string) string {
	match := regexp.MustCompile(`(?m)^name: (\S+)$`).FindStringSubmatch(text)
	if match == nil {
		t.Fatal("a workflow without a one-word name")
	}
	return match[1]
}

type expectedJob struct {
	workflow    string
	jobs, paths []string
	keys        []string
}

func expectedJobs(t *testing.T) map[string]expectedJob {
	entries, _ := tomlMap(t, ".agents/forge.toml")["expected_jobs"].([]map[string]any)
	found := map[string]expectedJob{}
	for _, entry := range entries {
		workflow, _ := entry["workflow"].(string)
		found[workflow] = expectedJob{workflow, stringList(t, entry["jobs"]), stringList(t, entry["paths"]),
			slices.Sorted(maps.Keys(entry))}
	}
	if len(found) != len(entries) {
		t.Fatal("a workflow listed twice in [[expected_jobs]]")
	}
	return found
}

func ciMatches(path string, patterns []string) bool {
	return slices.ContainsFunc(patterns, func(item string) bool {
		if strings.HasSuffix(item, "/**") {
			return strings.HasPrefix(path, strings.TrimSuffix(item, "**"))
		}
		return path == item
	})
}

func checkoutCI(t *testing.T) ciRepo { return ciRepo{t, repoRoot(t)} }

func TestTheTwelveUnitsAndEighteenWorkflowFiles(t *testing.T) {
	r := checkoutCI(t)
	// The dotfiles' configuration tests (tests/dotfiles) are Go since #312, no unit of their own: pr-gate's Go step
	// runs them on every pull request, on-demand's go-core jobs on Ubuntu and macOS (goCorePackages).
	if !slices.Contains(goCorePackages, "./tests/dotfiles/...") {
		t.Error("the dotfiles' configuration tests are not in go-core")
	}
	units := slices.Sorted(maps.Keys(r.mustUnits()))
	want := []string{"discord", "engram", "forge", "gpu", "helpers", "installer", "loomux",
		"pi-agy-acp", "pi-engram-memory", "pi-gpu", "pi-loomatic-core", "pi-render"}
	if !slices.Equal(units, want) {
		t.Errorf("units: %v", units)
	}
	files := names(t, filepath.Join(r.root, ".github/workflows"))
	// No _python-unit.yml since #312: no unit runs Python. release.yml (#330) runs on pushes to main only, no pull request
	// check: no [[expected_jobs]] entry.
	expected := []string{"_node-unit.yml", "_go-unit.yml", "pr-gate.yml", "on-demand.yml", "on-demand-rerun.yml", "release.yml"}
	for _, name := range want {
		expected = append(expected, "unit-"+name+".yml")
	}
	slices.Sort(expected)
	if !slices.Equal(files, expected) || len(files) != 18 {
		t.Errorf("workflow files: %v", files)
	}
}

// zshTightening is the line every apt install of zsh runs next: the Ubuntu image leaves some zsh function directories
// group-writable, and compinit refuses them ("insecure directories"), so tests/dotfiles' TestSingleCompinit fails.
const zshTightening = `zsh -c 'autoload -Uz compaudit; compaudit' 2>/dev/null | xargs -r sudo chmod g-w,o-w`

// aptZsh is an apt install whose packages include zsh itself.
var aptZsh = regexp.MustCompile(`\bapt(?:-get)?\s+install\b[^\n]*\szsh(?:\s|$)`)

// zshInstallSteps is a workflow's steps (as their code: comments dropped) that apt-install zsh, each with whether it
// runs zshTightening.
func zshInstallSteps(text string) map[string]bool {
	found := map[string]bool{}
	var steps []string
	var current []string
	for _, line := range strings.Split(text, "\n") {
		code, _, _ := strings.Cut(line, " #")
		if strings.HasPrefix(strings.TrimLeft(code, " \t"), "#") {
			continue
		}
		if strings.HasPrefix(strings.TrimLeft(code, " "), "- ") && strings.HasPrefix(code, "      - ") {
			steps = append(steps, strings.Join(current, "\n"))
			current = nil
		}
		current = append(current, code)
	}
	steps = append(steps, strings.Join(current, "\n"))
	for _, step := range steps[1:] {
		if aptZsh.MatchString(step) {
			name, _, _ := strings.Cut(strings.TrimSpace(step), "\n")
			found[name] = strings.Contains(step, zshTightening)
		}
	}
	return found
}

func TestEveryZshInstallTightensWhatCompauditLists(t *testing.T) {
	installs := 0
	for _, file := range names(t, filepath.Join(repoRoot(t), ".github/workflows")) {
		for step, tightened := range zshInstallSteps(workflow(t, file)) {
			installs++
			if !tightened {
				t.Errorf("%s: %s installs zsh without tightening compaudit's directories", file, step)
			}
		}
	}
	if installs < 2 { // pr-gate's and _go-unit's
		t.Errorf("found %d zsh installs", installs)
	}
}

func TestTheZshInstallFinderReadsCodeOnly(t *testing.T) {
	text := "steps:\n      # sudo apt-get install -y -q zsh: a comment\n      - name: A\n        run: sudo apt-get install -y -q git zsh\n" +
		"          # " + zshTightening + "\n      - name: B\n        run: |\n          sudo apt install -yq zsh\n          " +
		zshTightening + "\n      - name: C\n        run: sudo apt-get install -y zsh-autosuggestions # not zsh\n" +
		"      - uses: x/y@z\n        with:\n          zsh: true\n"
	want := map[string]bool{"- name: A": false, "- name: B": true}
	if got := zshInstallSteps(text); !maps.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestNoWorkflowRunsPython(t *testing.T) {
	// #312: Loomatic runs no Python; its CI sets up none and runs no pytest, ruff or uv (the GPU kits' remote scripts
	// run on the rented machine; Semgrep's Python rules read them as text).
	for _, file := range names(t, filepath.Join(repoRoot(t), ".github/workflows")) {
		if steps := pythonSteps(workflow(t, file)); len(steps) > 0 {
			t.Errorf("%s runs Python: %q", file, steps)
		}
	}
}

func TestThePythonStepFinderSeesTheToolchain(t *testing.T) {
	text := "# uv run --locked pytest: a comment\n      - \"installer/uv-tools.toml\"\n      - uses: astral-sh/setup-uv@x\n" +
		"        run: uv sync --locked\n        run: uv run --locked ruff check\n        run: python3 --version\n" +
		"        run: node --test\n        run: go test ./... # replaces pytest\n        python-tests: true\n"
	want := []string{"- uses: astral-sh/setup-uv@x", "run: uv sync --locked", "run: uv run --locked ruff check",
		"run: python3 --version", "python-tests: true"}
	if got := pythonSteps(text); !slices.Equal(got, want) {
		t.Errorf("got %q", got)
	}
}

func TestTheUnitWorkflowPathsTheClosureAndTheExpectedJobsAreEqual(t *testing.T) {
	r := checkoutCI(t)
	expected := expectedJobs(t)
	for name, unit := range r.mustUnits() {
		file := "unit-" + name + ".yml"
		text := workflow(t, file)
		paths, err := pullRequestPaths(text, file)
		if err != nil {
			t.Error(err)
			continue
		}
		if !slices.IsSorted(paths) {
			t.Errorf("%s: paths not sorted", file)
		}
		if closure := r.closure(unit); !slices.Equal(paths, closure) {
			t.Errorf("%s: paths %v, closure %v", file, paths, closure)
		}
		entry, ok := expected[".github/workflows/"+file]
		if !ok {
			t.Errorf(".agents/forge.toml has no [[expected_jobs]] entry for .github/workflows/%s", file)
			continue
		}
		if !slices.Equal(entry.paths, paths) {
			t.Errorf("%s: expected_jobs paths %v", file, entry.paths)
		}
		if got := workflowName(t, text); got != "unit-"+name {
			t.Errorf("%s: name %s", file, got)
		}
		called := reusableJobName(t, ciReusable[unit.kind])
		var jobs []string
		for _, job := range ciJobs(t, text, file) {
			for _, name := range ciJobNames(job) {
				jobs = append(jobs, name+" / "+called)
			}
		}
		if !slices.Equal(entry.jobs, jobs) {
			t.Errorf("%s: expected_jobs jobs %v, the workflow's %v", file, entry.jobs, jobs)
		}
	}
}

func TestEveryExpectedJobsEntryIsAUnitWorkflow(t *testing.T) {
	// forge-task's jobs: exactly workflow (the file under .github/workflows/), jobs and paths.
	var workflows, want []string
	for workflow, entry := range expectedJobs(t) {
		if !slices.Equal(entry.keys, []string{"jobs", "paths", "workflow"}) {
			t.Errorf("%s: keys %v", workflow, entry.keys)
		}
		workflows = append(workflows, workflow)
	}
	for name := range checkoutCI(t).mustUnits() {
		want = append(want, ".github/workflows/unit-"+name+".yml")
	}
	slices.Sort(workflows)
	slices.Sort(want)
	if !slices.Equal(workflows, want) {
		t.Errorf("expected_jobs workflows %v", workflows)
	}
}

func TestTheUnitWorkflowRunsEveryTestOfItsUnitOnUbuntuForReadyPullRequests(t *testing.T) {
	r := checkoutCI(t)
	for name, unit := range r.mustUnits() {
		file := "unit-" + name + ".yml"
		text := workflow(t, file)
		if strings.Contains(strings.ToLower(text), "macos") {
			t.Errorf("%s: a pull request workflow runs on Ubuntu only", file)
		}
		if !strings.Contains(text, "    types: [opened, synchronize, reopened, ready_for_review]") || !strings.Contains(text, "    branches: [main]") {
			t.Errorf("%s: not on ready pull requests into main", file)
		}
		called := ciJobs(t, text, file)
		if len(called) == 0 {
			t.Errorf("%s: no job", file)
			continue
		}
		for _, job := range called {
			if job.uses != "./.github/workflows/"+ciReusable[unit.kind] {
				t.Errorf("%s %s: uses %s", file, job.id, job.uses)
			}
			if job.condition != "${{ github.event.pull_request.draft == false }}" {
				t.Errorf("%s %s: drafts run nothing", file, job.id)
			}
		}
		if problems := r.goInputProblems(unit, called); len(problems) > 0 {
			t.Errorf("%s: %v", file, problems)
		}
		switch unit.kind {
		case "go":
			var shards [][]string
			var all []string
			for _, job := range called {
				shards = append(shards, strings.Fields(job.inputs["packages"]))
				all = append(all, strings.Fields(job.inputs["packages"])...)
			}
			if missed := r.goPackagesMissed(unit, all); len(missed) > 0 {
				t.Errorf("%s runs no package pattern over %v", file, missed)
			}
			if twice := r.goPackagesTwice(unit, shards); len(twice) > 0 {
				t.Errorf("%s: these packages run in two of its jobs: %v", file, twice)
			}
		default:
			if len(called) != 1 {
				t.Errorf("%s: %d jobs", file, len(called))
				continue
			}
			job := called[0]
			if job.inputs["package"] != unit.directory {
				t.Errorf("%s: package %s", file, job.inputs["package"])
			}
			if (job.inputs["node-tests"] == "true") != r.hasNodeTests(unit) {
				t.Errorf("%s: node-tests does not follow the package", file)
			}
		}
	}
}

// goPackageDirs is a unit's Go package directories (holding .go files, testdata aside).
func (r ciRepo) goPackageDirs(unit ciUnit) []string {
	var found []string
	for _, path := range walkFiles(r.t, filepath.Join(r.root, unit.directory), func(path string) bool { return strings.HasSuffix(path, ".go") }) {
		if !slices.Contains(strings.Split(r.relative(path), "/"), "testdata") {
			found = append(found, filepath.Dir(path))
		}
	}
	slices.Sort(found)
	return slices.Compact(found)
}

func within(path, base string) bool { return path == base || strings.HasPrefix(path, base+"/") }

func (r ciRepo) patternBase(item string) string {
	return filepath.Clean(filepath.Join(r.root, strings.TrimSuffix(item, "/...")))
}

// goPackagesMissed is the Go packages of a unit no pattern (./dir/... or ./dir) reaches, any pattern outside the
// unit (its workflow runs its own packages) and any pattern that reaches none of its packages (a package moved or
// deleted, which go test would fail on).
func (r ciRepo) goPackagesMissed(unit ciUnit, packages []string) []string {
	directories := r.goPackageDirs(unit)
	if len(directories) == 0 {
		r.t.Fatalf("%s: a Go unit without Go files", unit.name)
	}
	unitDir := filepath.Join(r.root, unit.directory)
	var found []string
	for _, item := range packages {
		base := r.patternBase(item)
		if !within(base, unitDir) || !slices.ContainsFunc(directories, func(directory string) bool {
			return directory == base || (strings.HasSuffix(item, "/...") && within(directory, base))
		}) {
			found = append(found, item)
		}
	}
	for _, directory := range directories {
		if !slices.ContainsFunc(packages, func(item string) bool {
			base := r.patternBase(item)
			return directory == base || (strings.HasSuffix(item, "/...") && within(directory, base))
		}) {
			found = append(found, r.relative(directory))
		}
	}
	return found
}

// goPackagesTwice is the Go packages of a unit more than one shard (a job's package patterns) reaches.
func (r ciRepo) goPackagesTwice(unit ciUnit, shards [][]string) []string {
	var found []string
	for _, directory := range r.goPackageDirs(unit) {
		count := 0
		for _, shard := range shards {
			if slices.ContainsFunc(shard, func(item string) bool {
				base := r.patternBase(item)
				return directory == base || (strings.HasSuffix(item, "/...") && within(directory, base))
			}) {
				count++
			}
		}
		if count > 1 {
			found = append(found, r.relative(directory))
		}
	}
	return found
}

func TestPRGateAlwaysRunsOnReadyPullRequestsIntoMain(t *testing.T) {
	text := workflow(t, "pr-gate.yml")
	if workflowName(t, text) != "pr-gate" {
		t.Error("pr-gate's name")
	}
	if strings.Contains(text, "    paths:") || strings.Contains(text, "paths-ignore") || strings.Contains(strings.ToLower(text), "macos") {
		t.Error("pr-gate has a path filter or names macOS")
	}
	jobs := ciJobs(t, text, "pr-gate.yml")
	// The job name the main ruleset and .agents/forge.toml's required_checks require.
	if len(jobs) != 1 || jobs[0].id != "pr-gate" || jobs[0].name != "pr-gate" {
		t.Errorf("jobs: %v", jobs)
	}
	if checks := stringList(t, tomlMap(t, ".agents/forge.toml")["required_checks"]); !slices.Equal(checks, []string{"pr-gate"}) {
		t.Errorf("required_checks: %v", checks)
	}
	// Go and Node only (#312): no Python step (TestNoWorkflowRunsPython).
	for _, step := range []string{"npm ci --dry-run", "node --test tests/pi-testkit/test_*.mjs",
		// The Go step: the modules go.sum pins downloaded and verified, then the whole module and the Go repository
		// tests (zsh for tests/dotfiles').
		"GOTOOLCHAIN: local", "GOFLAGS: -mod=readonly", `GOWORK: "off"`, `CGO_ENABLED: "0"`,
		"go mod download", "go mod verify", "gofmt -l", "go build ./...", "go vet ./...",
		"go test -count=1 " + strings.Join(goCorePackages, " "), "sudo apt-get install -y -q zsh",
		// The darwin-only code vets on every promotion: no workflow is scheduled (#459).
		"          GOOS: darwin\n          GOARCH: arm64\n        run: go vet ./...\n"} {
		if !strings.Contains(text, step) {
			t.Errorf("pr-gate lacks %q", step)
		}
	}
	// The modules are not vendored (#304): nothing writes vendor/.
	var steps []string
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(strings.TrimLeft(line, " \t"), "#") {
			steps = append(steps, line)
		}
	}
	if joined := strings.Join(steps, "\n"); strings.Contains(joined, "go mod vendor") || strings.Contains(joined, "-mod=vendor") {
		t.Error("pr-gate vendors the modules")
	}
}

func jobOSes(t *testing.T, job ciJob) []string {
	if job.matrixOS != "" {
		if job.inputs["os"] != "${{ matrix.os }}" && job.runsOn != "${{ matrix.os }}" {
			t.Fatalf("%s: a matrix without its os", job.id)
		}
		var found []string
		for _, item := range strings.Split(strings.Trim(job.matrixOS, "[]"), ",") {
			found = append(found, strings.TrimSpace(item))
		}
		return found
	}
	if os := job.inputs["os"]; os != "" {
		return []string{os}
	}
	return []string{job.runsOn}
}

func reusableTimeout(t *testing.T, file string) int {
	match := regexp.MustCompile(`(?m)^      timeout-minutes:\n(?:        .+\n)*?        default: (\d+)$`).FindStringSubmatch(workflow(t, file))
	if match == nil {
		t.Fatalf("%s: no timeout-minutes input with a default", file)
	}
	minutes, _ := strconv.Atoi(match[1])
	return minutes
}

func onDemandJobs(t *testing.T) map[string]ciJob {
	found := map[string]ciJob{}
	for _, job := range ciJobs(t, workflow(t, "on-demand.yml"), "on-demand.yml") {
		found[job.id] = job
	}
	return found
}

// ciScopes are on-demand.yml's scopes, the default first.
var ciScopes = []string{"macos", "linux", "full"}

var scopeCondition = regexp.MustCompile(`^inputs\.scope (==|!=) '([a-z]+)'$`)

// scopeJobs is the jobs of on-demand.yml a scope runs, by runner; every job is conditioned on the scope alone.
func scopeJobs(t *testing.T, scope string) map[string][]ciJob {
	t.Helper()
	on := map[string][]ciJob{"ubuntu-latest": nil, "macos-latest": nil}
	for _, job := range ciJobs(t, workflow(t, "on-demand.yml"), "on-demand.yml") {
		match := scopeCondition.FindStringSubmatch(job.condition)
		if match == nil || !slices.Contains(ciScopes, match[2]) {
			t.Fatalf("on-demand.yml %s: its condition %q is not on the scope", job.id, job.condition)
		}
		if (match[1] == "==") != (match[2] == scope) {
			continue
		}
		for _, runner := range jobOSes(t, job) {
			if _, ok := on[runner]; !ok {
				t.Errorf("on-demand.yml %s: runner %s", job.id, runner)
			}
			on[runner] = append(on[runner], job)
		}
	}
	return on
}

// jobMinutes is a job's timeout: its own, or that of the reusable workflow it calls (its input, else the default).
func jobMinutes(t *testing.T, job ciJob) int {
	t.Helper()
	value := job.timeout
	if job.uses != "" {
		if value = job.inputs["timeout-minutes"]; value == "" {
			return reusableTimeout(t, filepath.Base(job.uses))
		}
	}
	minutes, err := strconv.Atoi(value)
	if err != nil {
		t.Errorf("%s: no timeout-minutes (%q)", job.id, value)
	}
	return minutes
}

// ciLongestJob is the longest timeout of an on-demand macOS or race job, in minutes (#459).
const ciLongestJob = 60

func TestLoomuxRunsShardedByGoPackageTheSameOnDemandWithARaceJob(t *testing.T) {
	called := ciJobs(t, workflow(t, "unit-loomux.yml"), "unit-loomux.yml")
	shards := map[string][]string{}
	for _, job := range called {
		shards[job.id] = strings.Fields(job.inputs["packages"])
	}
	if ids := slices.Sorted(maps.Keys(shards)); !slices.Equal(ids, []string{"loomux-lane", "loomux-tools"}) {
		t.Fatalf("loomux shards: %v", ids)
	}
	if !slices.Equal(shards["loomux-lane"], []string{"./tools/loomux/internal/lane"}) {
		t.Errorf("loomux-lane: %v", shards["loomux-lane"])
	}
	if slices.ContainsFunc(shards["loomux-tools"], func(item string) bool { return strings.HasSuffix(item, "/...") }) {
		t.Error("loomux-tools lists its packages")
	}
	onDemand := onDemandJobs(t)
	for _, job := range called {
		twin, ok := onDemand["go-"+job.id]
		if !ok || !slices.Equal(strings.Fields(twin.inputs["packages"]), shards[job.id]) || twin.inputs["test-timeout"] != job.inputs["test-timeout"] {
			t.Errorf("on-demand.yml: go-%s", job.id)
		}
	}
	race := onDemand["go-loomux-lane-race"]
	if !slices.Equal(strings.Fields(race.inputs["packages"]), shards["loomux-lane"]) || race.inputs["race"] != "true" ||
		!slices.Equal(jobOSes(t, race), []string{"ubuntu-latest"}) {
		t.Error("go-loomux-lane-race")
	}
	// The lane package's os layer in shards (#505): loomux-lane and its on-demand twin run one job per shard of the
	// list's count, 1/n to n/n, each named by its shard and passing it as lane-shard; no other job takes a shard.
	count := laneShardCount(t)
	var want []string
	for index := 1; index <= count; index++ {
		want = append(want, fmt.Sprintf("%d/%d", index, count))
	}
	sharded := map[string]bool{"unit-loomux.yml loomux-lane": true, "on-demand.yml go-loomux-lane": true}
	for _, file := range workflowFiles(t) {
		for _, job := range ciJobs(t, workflow(t, file), file) {
			where := file + " " + job.id
			_, set := job.inputs["lane-shard"]
			if !sharded[where] {
				if set || job.matrixShard != "" {
					t.Errorf("%s takes an os-layer shard of the lane package", where)
				}
				continue
			}
			delete(sharded, where)
			if got := matrixShards(job); !slices.Equal(got, want) {
				t.Errorf("%s: shards %q, want %q (the shard list's %d)", where, got, want, count)
			}
			if job.inputs["lane-shard"] != ciShardExpression || !strings.Contains(job.name, ciShardExpression) {
				t.Errorf("%s: lane-shard %q, name %q: want both reading %s", where, job.inputs["lane-shard"], job.name,
					ciShardExpression)
			}
			if names := ciJobNames(job); len(slices.Compact(slices.Sorted(slices.Values(names)))) != count {
				t.Errorf("%s: names %q, one per shard", where, names)
			}
		}
	}
	if len(sharded) > 0 {
		t.Errorf("no job %v", slices.Sorted(maps.Keys(sharded)))
	}
	timeout, _ := strconv.Atoi(race.inputs["timeout-minutes"])
	if timeout <= reusableTimeout(t, "_go-unit.yml") || timeout > ciLongestJob {
		t.Errorf("the race job's timeout is not longer than the default, or longer than %d minutes", ciLongestJob)
	}
	raceMinutes, _ := strconv.Atoi(strings.TrimSuffix(race.inputs["test-timeout"], "m"))
	laneMinutes, _ := strconv.Atoi(strings.TrimSuffix(onDemand["go-loomux-lane"].inputs["test-timeout"], "m"))
	if raceMinutes <= laneMinutes || raceMinutes >= timeout {
		t.Error("the race job's go test timeout is not between the lane job's and its own")
	}
	if !strings.Contains(workflow(t, "_go-unit.yml"), `CGO_ENABLED=1 go test -race -count=1 -timeout "$TEST_TIMEOUT"`) {
		t.Error("-race needs cgo on Linux")
	}
}

// nodeChecks is a Node job's packages, each with the checks it runs: its line's words and the job-wide flags.
func nodeChecks(t *testing.T, job ciJob) map[string][]string {
	var wide []string
	if job.inputs["node-tests"] == "true" {
		wide = append(wide, "node-tests")
	}
	found := map[string][]string{}
	for _, line := range strings.Split(job.inputs["package"], "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		checks := slices.Clone(wide)
		for _, word := range fields[1:] {
			if word != "node-tests" {
				t.Fatalf("%s: %q", job.id, line)
			}
			checks = append(checks, word)
		}
		slices.Sort(checks)
		found[fields[0]] = slices.Compact(checks)
	}
	return found
}

var spawnsPythonPattern = regexp.MustCompile(`\b(?:execFileSync|execFile|spawnSync|spawn)\(\s*["']python3["']`)

// spawnsPython is whether a Node package's tests run python3 themselves: none may (#312), no workflow sets one up.
func spawnsPython(t *testing.T, pkg string) bool {
	for _, path := range walkFiles(t, filepath.Join(repoRoot(t), pkg), nil) {
		base := filepath.Base(path)
		if strings.HasPrefix(base, "test_") && strings.HasSuffix(base, ".mjs") && !strings.Contains(path, "/node_modules/") &&
			spawnsPythonPattern.MatchString(readFile(t, path)) {
			return true
		}
	}
	return false
}

func TestTheFullScopeRunsEveryUnitOnUbuntuOneJobEachAndOnMacOSInFourJobs(t *testing.T) {
	r := checkoutCI(t)
	units := r.mustUnits()
	text := workflow(t, "on-demand.yml")
	on := scopeJobs(t, "full")
	// macOS runners are scarce (stage 17, #240): verify as its own job, the Node packages in one, the Go units in one
	// and go-core.
	goUnits := map[string]ciUnit{}
	for name, unit := range units {
		if unit.kind == "go" {
			goUnits[name] = unit
		}
	}
	var macos []string
	for _, job := range on["macos-latest"] {
		macos = append(macos, job.id)
	}
	slices.Sort(macos)
	want := []string{"verify-macos", "node-units-macos", goCoreJobs["macos-latest"]}
	if len(goUnits) > 0 {
		want = append(want, "go-units-macos")
	}
	slices.Sort(want)
	if !slices.Equal(macos, want) {
		t.Errorf("macOS jobs: %v", macos)
	}
	if problems := r.goJobsFollowTheDesign(goUnits, on); len(problems) > 0 {
		t.Errorf("%v", problems)
	}
	for runner, runs := range on {
		packages := map[string]bool{}
		for _, job := range runs {
			if _, ok := job.inputs["package"]; ok {
				for pkg := range nodeChecks(t, job) {
					packages[pkg] = true
				}
			}
		}
		for _, unit := range units {
			if unit.kind == "node" && !packages[unit.directory] {
				t.Errorf("%s: %s runs nowhere", runner, unit.directory)
			}
		}
		if !packages["tests/pi-testkit"] {
			t.Errorf("%s: tests/pi-testkit runs nowhere", runner)
		}
		for _, job := range runs {
			if job.inputs["package"] == "" {
				continue
			}
			for pkg := range nodeChecks(t, job) {
				if spawnsPython(t, pkg) {
					t.Errorf("%s: %s runs python3, which no workflow sets up (#312)", job.id, pkg)
				}
			}
		}
	}
	// Ubuntu: one job per unit, as the pull request workflows run them.
	ubuntuChecks := map[string][]string{}
	for _, job := range on["ubuntu-latest"] {
		if _, ok := job.inputs["package"]; ok {
			checks := nodeChecks(t, job)
			if len(checks) != 1 {
				t.Errorf("%s: more than one package", job.id)
			}
			maps.Copy(ubuntuChecks, checks)
		}
	}
	// macOS: the same checks per package as its Ubuntu job, and the job's timeout the sum of its parts', at most
	// ciLongestJob.
	var nodeGroup ciJob
	for _, job := range on["macos-latest"] {
		if job.id == "node-units-macos" {
			nodeGroup = job
		}
	}
	nodeGroupChecks := nodeChecks(t, nodeGroup)
	if !maps.EqualFunc(nodeGroupChecks, ubuntuChecks, slices.Equal) {
		t.Errorf("node-units-macos checks %v, Ubuntu's %v", nodeGroupChecks, ubuntuChecks)
	}
	if minutes, _ := strconv.Atoi(nodeGroup.inputs["timeout-minutes"]); minutes != min(len(nodeGroupChecks)*reusableTimeout(t, "_node-unit.yml"), ciLongestJob) {
		t.Errorf("node-units-macos: its timeout is not the sum of its parts', at most %d", ciLongestJob)
	}
	// tests/dotfiles' configuration tests are Go since #312 (go-core, with zsh).
	if goCore := slices.IndexFunc(on["macos-latest"], func(job ciJob) bool { return job.id == goCoreJobs["macos-latest"] }); goCore < 0 ||
		on["macos-latest"][goCore].inputs["zsh"] != "true" {
		t.Error("go-core on macOS lacks zsh")
	}
	var steps []string
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(strings.TrimLeft(line, " \t"), "#") {
			steps = append(steps, line)
		}
	}
	joined := strings.Join(steps, "\n")
	// No ruff job since #312 (Loomatic lints no Python of its own; TestNoWorkflowRunsPython).
	if !strings.Contains(joined, "installer/sync verify") || strings.Contains(joined, "sync.py") {
		t.Error("on-demand does not verify")
	}
}

// goJobsFollowTheDesign is what breaks the Go design of on-demand's scope=full: on Ubuntu the _go-unit.yml jobs of each Go unit (go-<unit>
// or go-<unit>-<shard>) run exactly its packages, each in one job, beside its -race jobs (inside the unit); on macOS
// one go-units-macos job runs every Go unit's packages, its timeout the sum of its units', at most ciLongestJob; on
// each, its go-core job (goCoreJobs) runs goCorePackages; no other job calls _go-unit.yml.
func (r ciRepo) goJobsFollowTheDesign(goUnits map[string]ciUnit, on map[string][]ciJob) []string {
	var problems []string
	called := "./.github/workflows/_go-unit.yml"
	for _, runner := range []string{"ubuntu-latest", "macos-latest"} {
		var core [][]string
		for _, job := range on[runner] {
			if job.id == goCoreJobs[runner] && job.uses == called {
				core = append(core, strings.Fields(job.inputs["packages"]))
			}
		}
		if len(core) != 1 || !slices.Equal(core[0], goCorePackages) {
			problems = append(problems, fmt.Sprintf("%s: one job on %s running %s", goCoreJobs[runner], runner, strings.Join(goCorePackages, " ")))
		}
	}
	macos := map[string]ciJob{}
	for _, job := range on["macos-latest"] {
		if job.uses == called && job.id != goCoreJobs["macos-latest"] {
			macos[job.id] = job
		}
	}
	owned := map[string][]ciJob{}
	for _, job := range on["ubuntu-latest"] {
		if job.uses != called || job.id == goCoreJobs["ubuntu-latest"] {
			continue
		}
		var matched []string
		for name := range goUnits {
			if job.id == "go-"+name || strings.HasPrefix(job.id, "go-"+name+"-") {
				matched = append(matched, name)
			}
		}
		if len(matched) != 1 {
			problems = append(problems, "Ubuntu: "+job.id+" is no go-<unit> job")
			continue
		}
		owned[matched[0]] = append(owned[matched[0]], job)
	}
	for _, name := range slices.Sorted(maps.Keys(goUnits)) {
		unit := goUnits[name]
		var plain, race [][]string
		for _, job := range owned[name] {
			if job.inputs["race"] == "true" {
				race = append(race, strings.Fields(job.inputs["packages"]))
			} else {
				plain = append(plain, strings.Fields(job.inputs["packages"]))
			}
		}
		if len(plain) == 0 {
			problems = append(problems, "Ubuntu: no go-"+name+" job")
		} else if len(r.goPackagesMissed(unit, slices.Concat(plain...))) > 0 || len(r.goPackagesTwice(unit, plain)) > 0 {
			problems = append(problems, "go-"+name+": its packages are not exactly the unit's")
		}
		for _, shard := range race {
			if len(shard) == 0 || slices.ContainsFunc(shard, func(item string) bool {
				return !within(r.patternBase(item), filepath.Join(r.root, unit.directory))
			}) {
				problems = append(problems, "go-"+name+": a -race job runs packages outside the unit")
			}
		}
	}
	ids := slices.Sorted(maps.Keys(macos))
	want := []string{}
	if len(goUnits) > 0 {
		want = []string{"go-units-macos"}
	}
	if !slices.Equal(ids, want) && !(len(ids) == 0 && len(want) == 0) {
		problems = append(problems, fmt.Sprintf("macOS: every Go unit in one go-units-macos job, not %v", ids))
	} else if len(goUnits) > 0 {
		group := macos["go-units-macos"]
		patterns := strings.Fields(group.inputs["packages"])
		for _, name := range slices.Sorted(maps.Keys(goUnits)) {
			unit := goUnits[name]
			var inside []string
			for _, item := range patterns {
				if within(r.patternBase(item), filepath.Join(r.root, unit.directory)) {
					inside = append(inside, item)
				}
			}
			if len(inside) == 0 || len(r.goPackagesMissed(unit, inside)) > 0 {
				problems = append(problems, "go-units-macos: "+name+"'s packages are not all run")
			}
		}
		if minutes, _ := strconv.Atoi(group.inputs["timeout-minutes"]); minutes != min(len(goUnits)*reusableTimeout(r.t, "_go-unit.yml"), ciLongestJob) {
			problems = append(problems, fmt.Sprintf("go-units-macos: its timeout is not the sum of its units', at most %d", ciLongestJob))
		}
	}
	return problems
}

func TestOnDemandSetsUpWhatEachUnitWorkflowSetsUp(t *testing.T) {
	// on-demand runs each unit's suites as its pull request workflow does (#310): the pinned Go and its modules (`go`)
	// wherever that workflow's job has them; the pinned Node (`node`) wherever a Go unit's shard has it.
	onDemand := onDemandJobs(t)
	ubuntu := scopeJobs(t, "linux")["ubuntu-latest"]
	for name, unit := range checkoutCI(t).mustUnits() {
		for _, job := range ciJobs(t, workflow(t, "unit-"+name+".yml"), "unit-"+name+".yml") {
			if unit.kind == "go" {
				twin, ok := onDemand["go-"+job.id]
				if !ok || twin.inputs["node"] != job.inputs["node"] {
					t.Errorf("on-demand.yml go-%s: node", job.id)
				}
				for _, id := range []string{"go-units-macos", "go-darwin"} {
					if job.inputs["node"] == "true" && onDemand[id].inputs["node"] != "true" {
						t.Errorf("on-demand.yml %s: node (%s)", id, name)
					}
				}
				continue
			}
			key := "package"
			var twins []ciJob
			for _, other := range ubuntu {
				if value, ok := other.inputs[key]; ok && value == job.inputs[key] {
					twins = append(twins, other)
				}
			}
			if len(twins) == 0 {
				t.Errorf("on-demand.yml: no Ubuntu job runs %q", job.inputs[key])
			}
			for _, twin := range twins {
				if twin.inputs["go"] != job.inputs["go"] {
					t.Errorf("on-demand.yml %s: go as unit-%s.yml", twin.id, name)
				}
			}
		}
	}
}

// syntheticRepo is a repository with one Go unit (demo) using a Go unit (other) that uses a third Go unit (mux): the
// go kind's closure, through `uses` in turn.
func syntheticRepo(t *testing.T) ciRepo {
	root := t.TempDir()
	for relative, content := range map[string]string{
		"tools/mux/unit.toml":                   "uses = []\nreads = []\n",
		"tools/mux/cmd/mux/main.go":             "package main\n\nfunc main() {}\n",
		"tools/demo/unit.toml":                  "uses = [\"other\"]\nreads = [\"docs/demo.md\"]\n",
		"tools/demo/cmd/demo/main.go":           "package main\n\nfunc main() {}\n",
		"tools/demo/internal/core/core_test.go": "package core\n",
		"tools/other/unit.toml":                 "uses = [\"mux\"]\nreads = []\n",
		"tools/other/cmd/other/main.go":         "package main\n\nfunc main() {}\n",
		"docs/demo.md":                          "demo\n",
		"go.mod":                                "module example.com/x\n\ngo 1.27\n",
		"go.sum":                                "",
		"tests/gokit/gokit.go":                  "package gokit\n",
		"internal/cli/cli.go":                   "package cli\n",
	} {
		writeFile(t, filepath.Join(root, relative), content)
	}
	return ciRepo{t, root}
}

func goJob(id, packages string, minutes int, os string) ciJob {
	inputs := map[string]string{"packages": packages, "os": os}
	if minutes > 0 {
		inputs["timeout-minutes"] = strconv.Itoa(minutes)
	}
	return ciJob{id: id, uses: "./.github/workflows/_go-unit.yml", inputs: inputs}
}

func expectProblems(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) && !(len(got) == 0 && len(want) == 0) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestTheFullScopesGoDesignOnASyntheticUnit(t *testing.T) {
	r := syntheticRepo(t)
	goUnits := map[string]ciUnit{}
	for name, unit := range r.mustUnits() {
		if unit.kind == "go" && name != "mux" { // the design on demo and other (mux: their used unit)
			goUnits[name] = unit
		}
	}
	timeout := reusableTimeout(t, "_go-unit.yml")
	core := strings.Join(goCorePackages, " ")
	ubuntu := []ciJob{goJob("go-demo", "./tools/demo/...", 0, "ubuntu-latest"), goJob("go-other", "./tools/other/...", 0, "ubuntu-latest"),
		goJob(goCoreJobs["ubuntu-latest"], core, 0, "ubuntu-latest")}
	macos := []ciJob{goJob("go-units-macos", "./tools/demo/... ./tools/other/...", 2*timeout, "macos-latest"),
		goJob(goCoreJobs["macos-latest"], core, 0, "macos-latest")}
	design := func(ubuntu, macos []ciJob) []string {
		return r.goJobsFollowTheDesign(goUnits, map[string][]ciJob{"ubuntu-latest": ubuntu, "macos-latest": macos})
	}
	expectProblems(t, design(ubuntu, macos))
	expectProblems(t, design(ubuntu, []ciJob{goJob("go-units-macos", "./tools/demo/... ./tools/other/...", timeout, "macos-latest"), macos[1]}),
		"go-units-macos: its timeout is not the sum of its units', at most 60")
	expectProblems(t, design(ubuntu, []ciJob{goJob("go-units-macos", "./tools/demo/...", 2*timeout, "macos-latest"), macos[1]}),
		"go-units-macos: other's packages are not all run")
	expectProblems(t, design([]ciJob{ubuntu[0], ubuntu[2]}, macos), "Ubuntu: no go-other job")
	// A sharded unit: its shards together run its packages, each once, beside a -race job of one package.
	writeFile(t, filepath.Join(r.root, "tools/demo/internal/extra/extra.go"), "package extra\n")
	shards := []ciJob{goJob("go-demo-core", "./tools/demo/internal/core", 0, "ubuntu-latest"),
		goJob("go-demo-rest", "./tools/demo/cmd/demo ./tools/demo/internal/extra", 0, "ubuntu-latest")}
	race := goJob("go-demo-core-race", "./tools/demo/internal/core", 0, "ubuntu-latest")
	race.inputs["race"] = "true"
	expectProblems(t, design(slices.Concat(shards, []ciJob{race}, ubuntu[1:]), macos))
	twice := []ciJob{shards[0], goJob("go-demo-rest", "./tools/demo/...", 0, "ubuntu-latest")}
	expectProblems(t, design(slices.Concat(twice, ubuntu[1:]), macos), "go-demo: its packages are not exactly the unit's")
	expectProblems(t, design(slices.Concat(shards[:1], ubuntu[1:]), macos), "go-demo: its packages are not exactly the unit's")
	outside := goJob("go-demo-race", "./tools/other/...", 0, "ubuntu-latest")
	outside.inputs["race"] = "true"
	expectProblems(t, design(slices.Concat(shards, []ciJob{outside}, ubuntu[1:]), macos), "go-demo: a -race job runs packages outside the unit")
}

func TestTheFullScopeRunsTheSharedGoPackagesTheTestKitAndTheRepositoryTestsOnUbuntuAndMacOS(t *testing.T) {
	// pr-gate runs them on Ubuntu only: on-demand's go-core jobs run them on both, with or without Go units.
	r := checkoutCI(t)
	on := scopeJobs(t, "full")
	var macosCore [][]string
	for _, job := range on["macos-latest"] {
		if job.id == goCoreJobs["macos-latest"] {
			macosCore = append(macosCore, strings.Fields(job.inputs["packages"]))
		}
	}
	if len(macosCore) != 1 || !slices.Equal(macosCore[0], goCorePackages) {
		t.Errorf("macOS go-core: %v", macosCore)
	}
	goUnits := map[string]ciUnit{}
	for name, unit := range r.mustUnits() {
		if unit.kind == "go" {
			goUnits[name] = unit
		}
	}
	expectProblems(t, r.goJobsFollowTheDesign(goUnits, on))
	synthetic := syntheticRepo(t)
	syntheticUnits := map[string]ciUnit{}
	for name, unit := range synthetic.mustUnits() {
		if unit.kind == "go" && name != "mux" { // demo and other (mux: their used unit)
			syntheticUnits[name] = unit
		}
	}
	timeout := reusableTimeout(t, "_go-unit.yml")
	ubuntu := []ciJob{goJob("go-demo", "./tools/demo/...", 0, ""), goJob("go-other", "./tools/other/...", 0, "")}
	macos := []ciJob{goJob("go-units-macos", "./tools/demo/... ./tools/other/...", 2*timeout, "")}
	core := strings.Join(goCorePackages, " ")
	missing := []string{"go-core: one job on ubuntu-latest running " + core, "go-core-macos: one job on macos-latest running " + core}
	expectProblems(t, synthetic.goJobsFollowTheDesign(syntheticUnits, map[string][]ciJob{"ubuntu-latest": ubuntu, "macos-latest": macos}), missing...)
	expectProblems(t, synthetic.goJobsFollowTheDesign(syntheticUnits, map[string][]ciJob{
		"ubuntu-latest": append(slices.Clone(ubuntu), goJob(goCoreJobs["ubuntu-latest"], "./internal/...", 0, "")), "macos-latest": append(slices.Clone(macos), goJob(goCoreJobs["macos-latest"], "./internal/...", 0, ""))}), missing...)
}

func TestTheDocReadFinderSeesAGoSuitesReads(t *testing.T) {
	r := syntheticRepo(t)
	writeFile(t, filepath.Join(r.root, "tools/demo/internal/core/core_test.go"),
		"package core\n\nvar a = filepath.Join(root, \"docs/mux.md\")\nvar b, _ = os.ReadFile(\"docs/orchestration.md\")\n"+
			"var c = filepath.Join(home, \".config\", \"docs\")\nvar d = filepath.Join(repo, \"docs/beta.md\")\n"+
			"var e = filepath.Join(repoRoot, \"docs/bootstrap.md\")\nvar f = filepath.Join(ROOT, \"docs/rex.md\")\n"+
			"var g = gokit.RepoPath(t, \"docs/lanes.md\")\nvar h = filepath.Join(REPO_ROOT, \"docs/github-keys.md\")\n"+
			"var i = gokit.RepoPath(t, \"docsx/x.md\")\n")
	got := slices.Sorted(maps.Keys(r.docReads(r.mustUnits()["demo"])))
	want := []string{"docs/bootstrap.md", "docs/github-keys.md", "docs/lanes.md", "docs/mux.md", "docs/orchestration.md", "docs/rex.md"}
	if !slices.Equal(got, want) {
		t.Errorf("got %v", got)
	}
}

func TestTheJobsReaderReadsBlockScalarInputs(t *testing.T) {
	text := "jobs:\n  a:\n    uses: x\n    with:\n      paths: >-\n        one\n        two\n      list: |\n" +
		"        p q\n\n        r\n      flag: true\n  b:\n    uses: y\n"
	jobs := ciJobs(t, text, "x.yml")
	if len(jobs) != 2 || !maps.Equal(jobs[0].inputs, map[string]string{"paths": "one two", "list": "p q\nr", "flag": "true"}) ||
		jobs[1].id != "b" || jobs[1].uses != "y" {
		t.Errorf("jobs: %+v", jobs)
	}
}

func TestADocsOnlyChangeRunsNoUnitWorkflowUnlessAUnitReadsTheDoc(t *testing.T) {
	r := checkoutCI(t)
	units := r.mustUnits()
	running := func(path string) []string {
		var found []string
		for name, unit := range units {
			if ciMatches(path, r.closure(unit)) {
				found = append(found, name)
			}
		}
		slices.Sort(found)
		return found
	}
	for _, path := range []string{"docs/bootstrap.md", "docs/rex.md", "README.md", "AGENTS.md", "CONTRIBUTING.md"} {
		if found := running(path); len(found) > 0 {
			t.Errorf("%s runs %v", path, found)
		}
	}
	for _, path := range []string{"docs/loomux.md", "docs/orchestration.md"} {
		if found := running(path); !slices.Equal(found, []string{"loomux"}) {
			t.Errorf("%s runs %v", path, found)
		}
	}
}

func TestTheDocsAUnitReadsAreInItsClosure(t *testing.T) {
	// A doc its suites compare is a test input: a change to it alone runs the unit, through its manifest's reads.
	r := checkoutCI(t)
	for name, unit := range r.mustUnits() {
		patterns := r.closure(unit)
		for path := range r.docReads(unit) {
			if !ciMatches(path, patterns) && !slices.Contains(patterns, path+"/**") {
				t.Errorf("%s: declare %s in its manifest's reads", name, path)
			}
		}
	}
}

func TestTheDocReadFinderSeesTheLoomuxSuitesReads(t *testing.T) {
	r := checkoutCI(t)
	units := r.mustUnits()
	reads := r.docReads(units["loomux"])
	if !reads["docs/loomux.md"] || !reads["docs/orchestration.md"] {
		t.Errorf("loomux's doc reads: %v", reads)
	}
	var readers []string
	for name, unit := range units {
		if len(r.docReads(unit)) > 0 {
			readers = append(readers, name)
		}
	}
	if !slices.Equal(readers, []string{"loomux"}) {
		t.Errorf("units reading docs: %v", readers)
	}
}

func TestTheClosuresFollowTheDeclarations(t *testing.T) {
	r := checkoutCI(t)
	units := r.mustUnits()
	closures := map[string][]string{}
	for name, unit := range units {
		closures[name] = r.closure(unit)
		if unit.kind == "go" {
			for _, item := range []string{"go.mod", "go.sum", "internal/**", "tests/gokit/**"} {
				if !slices.Contains(closures[name], item) {
					t.Errorf("%s: no %s", name, item)
				}
			}
		}
	}
	has := func(name, item string) bool { return slices.Contains(closures[name], item) }
	if !has("forge", "tools/loomux/**") || !has("pi-gpu", "tools/loomux/**") {
		t.Error("pi-gpu or forge lost a closure path")
	}
	// loomux reads the installer manifest in place, not the engine.
	if !has("loomux", "installer/manifest.toml") || has("loomux", "installer/**") || has("discord", "installer/**") {
		t.Error("loomux or discord: the installer in the closure")
	}
	// The installer (a Go unit since #311) reads installer/ in place (its fixture repository copies it whole) and
	// installs from a fixture repository's trees (#228): its closure has installer/ and the members it runs (the GPU
	// kits' install spec and commands, loomux), and the trees it installs from are pr-gate's (tests/repo).
	// dotfiles/nvim: the setup-nvim tests compare its toolchain minimums with the health check's.
	if units["installer"].kind != "go" || !slices.Equal(units["installer"].reads, []string{"dotfiles/nvim", "installer"}) ||
		!has("installer", "tools/gpu/**") || !has("installer", "tools/loomux/**") {
		t.Errorf("the installer's closure: %s, reads %v", units["installer"].kind, units["installer"].reads)
	}
	for _, item := range []string{"skills/**", "dotfiles/**", "contracts/**", "tools/**", "pi-packages/**", ".agents/forge.toml", ".github/workflows/**"} {
		if has("installer", item) {
			t.Errorf("the installer's closure has %s", item)
		}
	}
	if has("pi-render", "tools/loomux/**") {
		t.Error("pi-render's closure has tools/loomux/**")
	}
}

func TestNoClosurePatternIsCoveredByAnother(t *testing.T) {
	r := checkoutCI(t)
	for name, unit := range r.mustUnits() {
		patterns := r.closure(unit)
		for _, path := range patterns {
			var others []string
			for _, other := range patterns {
				if other != path {
					others = append(others, other)
				}
			}
			if ciMatches(strings.TrimSuffix(path, "/**"), others) {
				t.Errorf("%s: %s is covered by another pattern", name, path)
			}
		}
	}
}

func TestThePathsReaderFailsOnAnyOtherForm(t *testing.T) {
	for _, check := range [][2]string{
		{"on:\n  pull_request:\n    paths: [\"a/**\"]\njobs:\n", "no `on:`"},
		{"on:\n  pull_request:\n    paths:\n      - a/**\njobs:\n", "canonical form"},
		{"on:\n  pull_request:\n    paths:\n      - \"a/**\"\n      - \"!b/**\"\njobs:\n", "negations"},
		{"on:\n  pull_request:\n    branches: [main]\njobs:\n", "no `on:`"},
	} {
		if _, err := pullRequestPaths(check[0], "x.yml"); err == nil || !strings.Contains(err.Error(), check[1]) {
			t.Errorf("%q: %v", check[0], err)
		}
	}
}

func TestAGoUnitDeclaresItsClosureInUnitToml(t *testing.T) {
	r := syntheticRepo(t)
	units := r.mustUnits()
	demo := units["demo"]
	if demo.kind != "go" || demo.directory != "tools/demo" || !slices.Equal(demo.deps, []string{"other"}) || !slices.Equal(demo.reads, []string{"docs/demo.md"}) {
		t.Errorf("demo: %+v", demo)
	}
	expectProblems(t, r.closure(demo), ".github/workflows/_go-unit.yml", ".github/workflows/unit-demo.yml", "docs/demo.md",
		"go.mod", "go.sum", "internal/**", "tests/gokit/**", "tools/demo/**", "tools/mux/**", "tools/other/**")
}

func TestANodeUnitUsingAGoUnitBuildsFromTheGoModule(t *testing.T) {
	// It runs the Go command, which is built from go.mod, go.sum and the shared packages: a change to them runs its
	// workflow, whose jobs set up the pinned Go and the modules (the `go` input); the used unit's directory, and those
	// it uses in turn, are in its closure.
	r := syntheticRepo(t)
	writeFile(t, filepath.Join(r.root, "pi-packages/pi-demo/package.json"), "{\"loomatic\": {\"uses\": [\"other\"]}}\n")
	writeFile(t, filepath.Join(r.root, "pi-packages/pi-plain/package.json"), "{\"loomatic\": {\"uses\": []}}\n")
	units := r.mustUnits()
	node, plain := units["pi-demo"], units["pi-plain"]
	expectProblems(t, r.closure(node), ".github/workflows/_node-unit.yml", ".github/workflows/unit-pi-demo.yml", "go.mod",
		"go.sum", "internal/**", "package-lock.json", "package.json", "pi-packages/pi-demo/**", "tools/mux/**", "tools/other/**")
	if !r.reachesGo(node) || r.reachesGo(plain) {
		t.Error("reachesGo")
	}
	called := "./.github/workflows/_node-unit.yml"
	expectProblems(t, r.goInputProblems(node, []ciJob{{id: "pi-demo", uses: called, inputs: map[string]string{"go": "true"}}}))
	expectProblems(t, r.goInputProblems(node, []ciJob{{id: "pi-demo", uses: called, inputs: map[string]string{}}}),
		"pi-demo pi-demo: its uses reach a Go unit, so it needs `go: true`")
	// A Node unit using no Go unit keeps the Node closure and needs no go input.
	expectProblems(t, r.closure(plain), ".github/workflows/_node-unit.yml", ".github/workflows/unit-pi-plain.yml",
		"package-lock.json", "package.json", "pi-packages/pi-plain/**")
	expectProblems(t, r.goInputProblems(plain, []ciJob{{id: "pi-plain", uses: called, inputs: map[string]string{}}}))
}

func TestAGoUnitDeclaresOnlyUsesAndReads(t *testing.T) {
	r := syntheticRepo(t)
	writeFile(t, filepath.Join(r.root, "tools/demo/unit.toml"), "uses = []\nreads = []\ntests = [\"x\"]\n")
	if _, err := r.units(); err == nil || !strings.Contains(err.Error(), "only uses and reads") {
		t.Errorf("got %v", err)
	}
}

func TestAGoUnitWorkflowRunsEveryPackageOfItsUnit(t *testing.T) {
	for _, check := range []struct{ packages, missed []string }{
		{[]string{"./tools/demo/..."}, nil},
		{[]string{"./tools/demo/cmd/demo", "./tools/demo/internal/..."}, nil},
		{[]string{"./tools/demo/cmd/..."}, []string{"tools/demo/internal/core"}},
		{[]string{"./tools/demo/...", "./tools/other/..."}, []string{"./tools/other/..."}},
		{[]string{"./tools/demo/...", "./tools/demo/internal/gone"}, []string{"./tools/demo/internal/gone"}},
		{[]string{"./tools/demo/...", "./tools/demo/internal/gone/..."}, []string{"./tools/demo/internal/gone/..."}},
	} {
		r := syntheticRepo(t)
		expectProblems(t, r.goPackagesMissed(r.mustUnits()["demo"], check.packages), check.missed...)
	}
}

// The repository's own on-demand/pr-gate go-core packages exist (a renamed directory would leave a pattern matching
// nothing).
func TestTheGoCorePackagesExist(t *testing.T) {
	for _, item := range goCorePackages {
		if !isDir(filepath.Join(repoRoot(t), strings.TrimSuffix(strings.TrimPrefix(item, "./"), "/..."))) {
			t.Errorf("%s matches no directory", item)
		}
	}
}
