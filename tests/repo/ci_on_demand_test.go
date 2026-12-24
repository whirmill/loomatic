package repo

// on-demand.yml (#459): CI beyond the pull request workflows runs only when dispatched, never on a schedule, and macOS
// only on the standard (free) runner. Its triggers and inputs, the jobs each scope runs, every workflow's runner labels,
// no input inside a script, the macOS jobs' timeouts, and the macOS subset (go-darwin), which covers every package
// directory with darwin code, computed from the tree, and runs the lane package's os test layer only (#468). The units' coverage of scope=full: ci_paths_test.go.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// codeLines is a workflow's lines without its comments.
func codeLines(text string) []string {
	var found []string
	for _, line := range strings.Split(text, "\n") {
		code, _, _ := strings.Cut(line, " #")
		if trimmed := strings.TrimSpace(code); trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			found = append(found, strings.TrimRight(code, " \t"))
		}
	}
	return found
}

// onBlock is the code of a workflow's `on:` block, one trigger per `  <event>:`; any other form fails.
func onBlock(t testing.TB, text, name string) []string {
	t.Helper()
	lines := codeLines(text)
	start := slices.Index(lines, "on:")
	if start < 0 {
		t.Fatalf("%s: no `on:` block in the canonical form", name)
	}
	end := start + 1
	for end < len(lines) && strings.HasPrefix(lines[end], " ") {
		end++
	}
	return lines[start+1 : end]
}

var ciTrigger = regexp.MustCompile(`^  ([\w-]+):`)

func triggers(t testing.TB, text, name string) []string {
	t.Helper()
	var found []string
	for _, line := range onBlock(t, text, name) {
		if match := ciTrigger.FindStringSubmatch(line); match != nil {
			found = append(found, match[1])
		} else if !strings.HasPrefix(line, "    ") {
			t.Errorf("%s: a trigger not in the canonical form: %q", name, line)
		}
	}
	return found
}

func workflowFiles(t testing.TB) []string {
	t.Helper()
	var found []string
	for _, file := range glob(t, repoRoot(t), ".github/workflows/*") {
		found = append(found, filepath.Base(file))
	}
	if len(found) == 0 {
		t.Fatal("no workflow")
	}
	return found
}

func TestNoWorkflowIsScheduled(t *testing.T) {
	for _, file := range workflowFiles(t) {
		if slices.Contains(triggers(t, workflow(t, file), file), "schedule") {
			t.Errorf("%s has a schedule", file)
		}
	}
}

func TestOnDemandRunsOnlyWhenDispatchedWithItsTwoInputs(t *testing.T) {
	text := workflow(t, "on-demand.yml")
	if name := workflowName(t, text); name != "on-demand" {
		t.Errorf("name %s", name)
	}
	if found := triggers(t, text, "on-demand.yml"); !slices.Equal(found, []string{"workflow_dispatch"}) {
		t.Errorf("triggers: %v", found)
	}
	header, field := regexp.MustCompile(`^      ([\w-]+):$`), regexp.MustCompile(`^        ([\w-]+): (.+)$`)
	inputs := map[string]map[string]string{}
	current := ""
	for _, line := range onBlock(t, text, "on-demand.yml") {
		if match := header.FindStringSubmatch(line); match != nil {
			current = match[1]
			inputs[current] = map[string]string{}
		} else if match := field.FindStringSubmatch(line); match != nil && current != "" {
			if match[1] != "description" {
				inputs[current][match[1]] = match[2]
			}
		} else if line != "  workflow_dispatch:" && line != "    inputs:" {
			t.Errorf("an input not in the canonical form: %q", line)
		}
	}
	// No runner input (#459, owner: no paid runner), no free-form string.
	want := map[string]map[string]string{
		"scope": {"required": "false", "type": "choice", "options": "[" + strings.Join(ciScopes, ", ") + "]", "default": "macos"},
		"lane":  {"required": "false", "type": "boolean", "default": "false"},
	}
	if !maps.EqualFunc(inputs, want, maps.Equal) {
		t.Errorf("inputs: %v", inputs)
	}
}

func TestEachScopeRunsItsJobs(t *testing.T) {
	ids := func(jobs []ciJob) []string {
		var found []string
		for _, job := range jobs {
			found = append(found, job.id)
		}
		slices.Sort(found)
		return found
	}
	macos, linux, full := scopeJobs(t, "macos"), scopeJobs(t, "linux"), scopeJobs(t, "full")
	if len(macos["ubuntu-latest"]) > 0 || !slices.Equal(ids(macos["macos-latest"]), []string{"go-darwin", "release-smoke-macos", "verify-macos"}) {
		t.Errorf("scope=macos runs %v on Ubuntu, %v on macOS", ids(macos["ubuntu-latest"]), ids(macos["macos-latest"]))
	}
	if len(linux["macos-latest"]) > 0 || len(linux["ubuntu-latest"]) == 0 {
		t.Errorf("scope=linux runs %v on macOS, %v on Ubuntu", ids(linux["macos-latest"]), ids(linux["ubuntu-latest"]))
	}
	if !slices.Equal(ids(full["ubuntu-latest"]), ids(linux["ubuntu-latest"])) {
		t.Errorf("scope=full's Ubuntu jobs %v are not scope=linux's", ids(full["ubuntu-latest"]))
	}
}

var (
	ciRunnerLabel    = regexp.MustCompile(`(?i)\b(?:macos|ubuntu|windows)-[\w.-]+`)
	ciStandardRunner = regexp.MustCompile(`^(?:macos-(?:latest|\d+)|ubuntu-(?:latest|\d+\.\d+)(?:-arm)?)$`)
	ciRunnerValue    = regexp.MustCompile(`^\$\{\{ (?:matrix\.os|matrix\.runner|inputs\.os) \}\}$`)
	ciKey            = regexp.MustCompile(`^(\s*(?:- )?)["']?([\w-]+)["']?:(?: (.+))?$`)
	// ciFlowRunner is a runner key inside a flow mapping (`include: [{os: x}]`), a form no workflow uses.
	ciFlowRunner = regexp.MustCompile(`[{,]\s*["']?(?:runs-on|os|runner)["']?\s*:`)
)

// nonStandardRunners is what a workflow's code runs on besides GitHub's standard runners: a label of another form (a
// larger runner's -large, -xlarge or -4-cores), and a runs-on, os or runner value that is neither a standard label (or a
// flow list of them) nor the matrix's or the os input's. It fails closed on the forms it does not read: a key without a
// value on its line (a block list, a runner group), a flow mapping, a matrix computed by an expression. The one bare key
// allowed is a reusable workflow's input (on.workflow_call.inputs), whose default must then be a standard label.
func nonStandardRunners(text string) []string {
	var found []string
	add := func(value string) {
		if !slices.Contains(found, value) {
			found = append(found, value)
		}
	}
	type key struct {
		name   string
		indent int
	}
	var path []key
	inputDefault := map[string]string{} // a runner input of the reusable workflow: its default
	for _, line := range codeLines(text) {
		for _, label := range ciRunnerLabel.FindAllString(line, -1) {
			if !ciStandardRunner.MatchString(label) {
				add(label)
			}
		}
		if ciFlowRunner.MatchString(line) {
			add(strings.TrimSpace(line))
		}
		match := ciKey.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		indent, name, value := len(match[1]), match[2], match[3]
		for len(path) > 0 && path[len(path)-1].indent >= indent {
			path = path[:len(path)-1]
		}
		path = append(path, key{name, indent})
		var names []string
		for _, item := range path {
			names = append(names, item.name)
		}
		input, inInputs := strings.CutPrefix(strings.Join(names, "."), "on.workflow_call.inputs.")
		switch {
		case inInputs && (input == "os" || input == "runner") && value == "":
			inputDefault[input] = ""
		case inInputs && (input == "os.default" || input == "runner.default"):
			inputDefault[strings.TrimSuffix(input, ".default")] = strings.Trim(value, `"'`)
		case name == "matrix" && value != "":
			add(value)
		case name == "runs-on" || name == "os" || name == "runner":
			if ciRunnerValue.MatchString(value) {
				continue
			}
			for _, item := range strings.Split(strings.Trim(value, "[]"), ",") {
				if label := strings.Trim(strings.TrimSpace(item), `"'`); !ciStandardRunner.MatchString(label) {
					add(label)
				}
			}
		}
	}
	for _, input := range slices.Sorted(maps.Keys(inputDefault)) {
		if value := inputDefault[input]; !ciStandardRunner.MatchString(value) {
			add("inputs." + input + " default: " + value)
		}
	}
	return found
}

func TestEveryWorkflowRunsOnStandardRunnersOnly(t *testing.T) {
	// A larger runner is billed, for a public repository too (#459, owner: never).
	for _, file := range workflowFiles(t) {
		if found := nonStandardRunners(workflow(t, file)); len(found) > 0 {
			t.Errorf("%s: runners that are not GitHub's standard ones: %q", file, found)
		}
	}
	// The reusable workflows run where their os input says: its default is a standard runner's label.
	for _, file := range ciReusable {
		if !regexp.MustCompile(`(?m)^      os:\n(?:        .+\n)*?        default: ubuntu-latest$`).MatchString(workflow(t, file)) {
			t.Errorf("%s: its os input does not default to ubuntu-latest", file)
		}
	}
	for _, line := range codeLines(workflow(t, "on-demand.yml")) {
		for _, label := range ciRunnerLabel.FindAllString(line, -1) {
			if label != "macos-latest" && label != "ubuntu-latest" {
				t.Errorf("on-demand.yml: runner %s", label)
			}
		}
	}
}

func TestTheRunnerFinderSeesLargerRunners(t *testing.T) {
	text := "jobs:\n  a: # macos-latest-xlarge: a comment\n    runs-on: macos-latest-xlarge\n  b:\n    runs-on: my-fast-runner\n" +
		"  c:\n    runs-on:\n      group: big\n  d:\n    runs-on: ${{ inputs.runner }}\n  e:\n    strategy:\n      matrix:\n" +
		"        os: [ubuntu-latest, macos-15-large]\n    runs-on: ${{ matrix.os }}\n  f:\n    with:\n      os: macos-latest\n" +
		"  g:\n    with:\n      os: ${{ inputs.x && 'macos-26-xlarge' || 'macos-latest' }}\n"
	want := []string{"macos-latest-xlarge", "my-fast-runner", "", "${{ inputs.runner }}", "macos-15-large", "macos-26-xlarge",
		"${{ inputs.x && 'macos-26-xlarge' || 'macos-latest' }}"}
	if got := nonStandardRunners(text); !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	// Custom labels no prefix gives away, and the forms the finder does not read: it fails closed on them.
	job := func(matrix string) string {
		return "jobs:\n  a:\n    strategy:\n      matrix:\n" + matrix + "    runs-on: ${{ matrix.os }}\n"
	}
	input := "on:\n  workflow_call:\n    inputs:\n      os:\n        type: string\n"
	uses := "jobs:\n  a:\n    runs-on: ${{ inputs.os }}\n"
	for _, check := range []struct {
		name, text string
		want       []string
	}{
		{"a flow list", job("        os: [ubuntu-latest, self-hosted]\n"), []string{"self-hosted"}},
		{"a block list", job("        os:\n          - ubuntu-latest\n          - paid-mac-8core\n"), []string{""}},
		{"a block list of runner", job("        runner:\n          - self-hosted\n"), []string{""}},
		{"an include entry", job("        include:\n          - os: paid-mac-8core\n"), []string{"paid-mac-8core"}},
		{"a flow mapping", job("        include: [{os: self-hosted}]\n"), []string{"include: [{os: self-hosted}]"}},
		{"a computed matrix", "jobs:\n  a:\n    strategy:\n      matrix: ${{ fromJSON(inputs.m) }}\n    runs-on: ${{ matrix.os }}\n",
			[]string{"${{ fromJSON(inputs.m) }}"}},
		{"a dispatch input", "on:\n  workflow_dispatch:\n    inputs:\n      os:\n        default: ubuntu-latest\n" + uses, []string{""}},
		{"a reusable input", input + "        default: ubuntu-latest\n" + uses, nil},
		{"a reusable input's default", input + "        default: self-hosted\n" + uses, []string{"inputs.os default: self-hosted"}},
		{"a reusable input without a default", input + uses, []string{"inputs.os default: "}},
	} {
		if got := nonStandardRunners(check.text); !slices.Equal(got, check.want) {
			t.Errorf("%s: got %q, want %q", check.name, got, check.want)
		}
	}
}

var (
	ciRun = regexp.MustCompile(`^(\s*(?:- )?)run:(?: (.*))?$`)
	// ciExpression is an expression, over several lines too; a quoted string in it may hold braces.
	ciExpression = regexp.MustCompile(`\$\{\{(?:'[^']*'|[^'])*?\}\}`)
	ciInputs     = regexp.MustCompile(`\binputs\b`)
)

// inputsInScripts is the lines (joined, for an expression over several) of a workflow's `run:` scripts (their comments too: the expression is replaced there as
// well) with an expression that names the inputs.
func inputsInScripts(text string) []string {
	var found []string
	lines := strings.Split(text, "\n")
	for index := 0; index < len(lines); index++ {
		match := ciRun.FindStringSubmatch(lines[index])
		if match == nil {
			continue
		}
		script := []string{match[2]}
		for index+1 < len(lines) {
			next := lines[index+1]
			if strings.TrimSpace(next) != "" && len(next)-len(strings.TrimLeft(next, " ")) <= len(match[1]) {
				break
			}
			script = append(script, next)
			index++
		}
		code := strings.Join(script, "\n")
		for _, span := range ciExpression.FindAllStringIndex(code, -1) {
			if !ciInputs.MatchString(code[span[0]:span[1]]) {
				continue
			}
			start, end := strings.LastIndex(code[:span[0]], "\n")+1, len(code)
			if next := strings.Index(code[span[1]:], "\n"); next >= 0 {
				end = span[1] + next
			}
			found = append(found, strings.Join(strings.Fields(code[start:end]), " "))
		}
	}
	return found
}

func TestNoScriptInterpolatesAnInput(t *testing.T) {
	// An input reaches a script through `env:`, never as code.
	for _, file := range workflowFiles(t) {
		if found := inputsInScripts(workflow(t, file)); len(found) > 0 {
			t.Errorf("%s: inputs inside a run: script: %q", file, found)
		}
	}
}

func TestTheScriptFinderSeesAnInputInEachForm(t *testing.T) {
	text := "    steps:\n      - run: echo ${{ inputs.a }}\n      - name: B\n        env:\n          B: ${{ inputs.b }}\n        run: |\n" +
		"          echo \"$B\"\n\n          echo ${{ github.event.inputs.c }}\n        if: ${{ inputs.d }}\n" +
		"      - if: ${{ inputs.e }}\n        run: >-\n          echo ${{ format('{0}', inputs.f) }}\n" +
		"      - run: |\n          echo ${{\n            inputs.g\n          }} end\n          echo ${{ github.sha }} inputs\n" +
		"      - run: echo ${{ format('}}', inputs.h) }}\n"
	want := []string{"echo ${{ inputs.a }}", "echo ${{ github.event.inputs.c }}", "echo ${{ format('{0}', inputs.f) }}",
		"echo ${{ inputs.g }} end", "echo ${{ format('}}', inputs.h) }}"}
	if got := inputsInScripts(text); !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestTheMacOSJobsEndWithinAnHour(t *testing.T) {
	jobs := 0
	for _, scope := range ciScopes {
		for _, job := range scopeJobs(t, scope)["macos-latest"] {
			jobs++
			if minutes := jobMinutes(t, job); minutes <= 0 || minutes > ciLongestJob {
				t.Errorf("%s: %d minutes", job.id, minutes)
			}
		}
	}
	if jobs == 0 {
		t.Error("no macOS job")
	}
}

var (
	darwinFile = regexp.MustCompile(`_darwin[^/]*\.go$`)
	darwinTag  = regexp.MustCompile(`(?m)^//go:build .*\bdarwin\b`)
)

// darwinCode is why a Go file has darwin code: its name, its build constraint or a reference to runtime.GOOS; "" for
// none.
func darwinCode(t testing.TB, name, source string) string {
	t.Helper()
	if darwinFile.MatchString(name) {
		return "its name"
	}
	if darwinTag.MatchString(source) {
		return "a darwin build tag"
	}
	file, err := parser.ParseFile(token.NewFileSet(), name, source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	runtimeName := ""
	for _, spec := range file.Imports {
		if value, _ := strconv.Unquote(spec.Path.Value); value == "runtime" {
			runtimeName = "runtime"
			if spec.Name != nil {
				runtimeName = spec.Name.Name
			}
		}
	}
	found := ""
	ast.Inspect(file, func(node ast.Node) bool {
		if selector, ok := node.(*ast.SelectorExpr); ok && selector.Sel.Name == "GOOS" {
			if base, ok := selector.X.(*ast.Ident); ok && runtimeName != "" && base.Name == runtimeName {
				found = "runtime.GOOS"
			}
		}
		return true
	})
	return found
}

func TestTheDarwinCodeFinderSeesEachForm(t *testing.T) {
	for _, check := range []struct{ name, source, want string }{
		{"a_darwin.go", "package a\n", "its name"},
		{"a_darwin_test.go", "package a\n", "its name"},
		{"a_darwin_arm64.go", "package a\n", "its name"},
		{"a.go", "//go:build freebsd || darwin\n\npackage a\n", "a darwin build tag"},
		{"a.go", "package a\n\nimport \"runtime\"\n\nvar os = runtime.GOOS\n", "runtime.GOOS"},
		{"a.go", "package a\n\nimport goruntime \"runtime\"\n\nvar os = goruntime.GOOS\n", "runtime.GOOS"},
		{"a.go", "package a\n\nimport \"runtime\"\n\n// runtime.GOOS is darwin here.\nvar os = \"runtime.GOOS\" + runtime.GOARCH\n", ""},
		{"a_linux.go", "//go:build linux\n\npackage a\n", ""},
	} {
		if got := darwinCode(t, check.name, check.source); got != check.want {
			t.Errorf("%s %q: %q, want %q", check.name, check.source, got, check.want)
		}
	}
}

// darwinSubsetExceptions are the package directories with darwin code go-darwin does not run by default, each with why.
// A new one is a decision: the package then runs on macOS only in scope=full.
var darwinSubsetExceptions = map[string]string{
	"tools/engram/internal/memory": "runtime.GOOS only picks the release archive from a table (binary.go)",
	"tools/loomux/internal/lane":   "most of the macOS time: the lane input adds it (its os test layer)",
}

// laneExpression is the end of go-darwin's packages: the lane package behind its input.
const laneExpression = "${{ inputs.lane && './tools/loomux/internal/lane' || '' }}"

func TestTheMacOSSubsetCoversEveryPackageWithDarwinCode(t *testing.T) {
	r := checkoutCI(t)
	job, ok := onDemandJobs(t)["go-darwin"]
	if !ok {
		t.Fatal("on-demand.yml has no go-darwin job")
	}
	literal, isLast := strings.CutSuffix(job.inputs["packages"], " "+laneExpression)
	if job.uses != "./.github/workflows/_go-unit.yml" || !isLast || strings.Contains(literal, "${{") {
		t.Fatalf("go-darwin: the packages, then the lane package behind its input: %q", job.inputs["packages"])
	}
	patterns := strings.Fields(literal)
	covers := func(item, directory string) bool {
		base, recursive := strings.CutSuffix(strings.TrimPrefix(item, "./"), "/...")
		return directory == base || recursive && within(directory, base)
	}
	covered := func(directory string) bool {
		return slices.ContainsFunc(patterns, func(item string) bool { return covers(item, directory) })
	}
	directories, darwin := map[string]bool{}, map[string]string{}
	for _, file := range loomaticGoFiles(t) {
		directory := path.Dir(file)
		directories[directory] = true
		if why := darwinCode(t, file, readFile(t, filepath.Join(r.root, file))); why != "" && darwin[directory] == "" {
			darwin[directory] = path.Base(file) + ": " + why
		}
	}
	for _, directory := range slices.Sorted(maps.Keys(darwin)) {
		if darwinSubsetExceptions[directory] == "" && !covered(directory) {
			t.Errorf("%s has darwin code (%s): add it to go-darwin, or to darwinSubsetExceptions with why", directory, darwin[directory])
		}
	}
	for directory := range darwinSubsetExceptions {
		if darwin[directory] == "" || covered(directory) {
			t.Errorf("darwinSubsetExceptions: %s has no darwin code or runs in go-darwin", directory)
		}
	}
	// A pattern of a moved or deleted package would fail go test on the runner only.
	for _, item := range patterns {
		if !slices.ContainsFunc(slices.Collect(maps.Keys(directories)), func(directory string) bool { return covers(item, directory) }) {
			t.Errorf("go-darwin: %s matches no package", item)
		}
	}
	// What the finder cannot see: go-core's packages, whole as in scope=full, and the package of the darwin-only
	// command rex-app-settings.
	for _, item := range append(slices.Clone(goCorePackages), "./tools/helpers/internal/rexappsettings") {
		if !slices.Contains(patterns, item) {
			t.Errorf("go-darwin does not run %s", item)
		}
	}
}

// lanePackage is the lane package's directory; goUnitWorkflow the one reusable workflow with a lane-layer input.
const (
	lanePackage    = "tools/loomux/internal/lane"
	goUnitWorkflow = "./.github/workflows/_go-unit.yml"
)

var (
	// ciPattern is a word of a `packages` input, also inside an expression's quotes, spaced or not.
	ciPattern = regexp.MustCompile(`[\w./-]+`)
	ciGoTest  = regexp.MustCompile(`\bgo\b[^\n|;&]*\btest\b`)
	// ciLaneLayerSet is LANE_TEST_LAYER as a key (an env: block or flow mapping) or assigned (a script, $GITHUB_ENV).
	ciLaneLayerSet = regexp.MustCompile(`\bLANE_TEST_LAYER["']?\s*[:=]`)
)

// matchesLanePackage is whether a go package pattern, relative or by import path, matches the lane package: as go does,
// `...` is any string, and a final `/...` also matches nothing.
func matchesLanePackage(item string) bool {
	item = strings.TrimPrefix(strings.TrimPrefix(item, "github.com/whirmill/loomatic/"), "./")
	expression := strings.ReplaceAll(regexp.QuoteMeta(item), `\.\.\.`, `.*`)
	if base, recursive := strings.CutSuffix(expression, `/.*`); recursive {
		expression = base + `(?:/.*)?`
	}
	return regexp.MustCompile(`^(?:` + expression + `)$`).MatchString(lanePackage)
}

// runsLanePackage is whether a job's go test patterns reach the lane package, behind an input's expression too.
func runsLanePackage(job ciJob) bool {
	return slices.ContainsFunc(ciPattern.FindAllString(job.inputs["packages"], -1), matchesLanePackage)
}

// jobCode is the code of a workflow's job, its header included.
func jobCode(text, id string) string {
	var found []string
	inside := false
	for _, line := range codeLines(text) {
		if match := ciJobHeader.FindStringSubmatch(line); match != nil {
			inside = match[1] == id
		}
		if inside {
			found = append(found, line)
		}
	}
	return strings.Join(found, "\n")
}

// macOSLayerProblem is why a scope=macos job may run the lane package outside the os layer ("" when it cannot). code is
// the job's, with that of the reusable workflow it calls: only _go-unit.yml takes a layer, so a job that runs go test or
// names the package in any other way fails.
func macOSLayerProblem(job ciJob, code string) string {
	layer := job.inputs["lane-layer"]
	switch {
	case job.uses != goUnitWorkflow:
		if runsLanePackage(job) || strings.Contains(code, lanePackage) || ciGoTest.MatchString(strings.ReplaceAll(code, "\\\n", " ")) {
			return "runs go test or names the lane package outside _go-unit.yml"
		}
	case !runsLanePackage(job):
	case strings.Contains(layer, "${{"):
		return "lane-layer is not a literal: " + strconv.Quote(layer)
	case layer != "os":
		return "runs the lane package without the os layer: lane-layer " + strconv.Quote(layer)
	}
	return ""
}

func TestTheMacOSScopeRunsTheLanePackagesOSLayerOnly(t *testing.T) {
	// #468: the logic layer (the in-process engine on virtual time) has no platform code to test on macOS.
	text, jobs := workflow(t, "on-demand.yml"), 0
	for _, job := range scopeJobs(t, "macos")["macos-latest"] {
		code := jobCode(text, job.id)
		if job.uses != "" {
			file, local := strings.CutPrefix(job.uses, "./.github/workflows/")
			if !local {
				t.Errorf("%s calls a workflow of another repository: %s", job.id, job.uses)
				continue
			}
			code += "\n" + strings.Join(codeLines(workflow(t, file)), "\n")
		}
		if problem := macOSLayerProblem(job, code); problem != "" {
			t.Errorf("%s: %s", job.id, problem)
		}
		if runsLanePackage(job) {
			jobs++
		}
	}
	if jobs == 0 {
		t.Error("no scope=macos job runs the lane package")
	}
	// Everywhere else the lane package runs whole: the pull request workflows, scope=linux and scope=full.
	others := map[string][]ciJob{}
	for _, file := range workflowFiles(t) {
		if strings.HasPrefix(file, "unit-") {
			others[file] = ciJobs(t, workflow(t, file), file)
		}
	}
	if len(others["unit-loomux.yml"]) == 0 {
		t.Error("unit-loomux.yml has no job")
	}
	for _, scope := range []string{"linux", "full"} {
		for _, on := range scopeJobs(t, scope) {
			others["scope="+scope] = append(others["scope="+scope], on...)
		}
	}
	for _, where := range slices.Sorted(maps.Keys(others)) {
		for _, job := range others[where] {
			if layer, set := job.inputs["lane-layer"]; set {
				t.Errorf("%s %s runs one layer of the lane package: lane-layer %q", where, job.id, layer)
			}
		}
	}
}

func TestTheMacOSLayerCheckSeesEachForm(t *testing.T) {
	const none, outside, whole = "", "runs go test or names the lane package outside _go-unit.yml",
		`runs the lane package without the os layer: lane-layer ""`
	unit := func(packages, more string) string {
		return "    uses: " + goUnitWorkflow + "\n    with:\n      packages: " + packages + "\n" + more
	}
	for _, check := range []struct{ name, job, want string }{
		{"the package", unit(`"./tools/loomux/internal/lane"`, ""), whole},
		{"every package", unit(`"./..."`, ""), whole},
		{"every package, bare", unit(`"..."`, ""), whole},
		{"a parent", unit("./internal/... ./tools/loomux/...", ""), whole},
		{"the package and below", unit("./tools/loomux/internal/lane/...", ""), whole},
		{"a wildcard inside", unit("./tools/.../lane", ""), whole},
		{"the import path", unit("github.com/whirmill/loomatic/tools/loomux/internal/lane", ""), whole},
		{"an expression", unit("./internal/... ${{ inputs.lane && './tools/loomux/internal/lane' || '' }}", ""), whole},
		{"an unspaced expression", unit("${{inputs.lane&&'./tools/loomux/internal/lane'||''}}", ""), whole},
		{"a package named alike", unit("./tools/loomux/internal/lanesession ./tools/helpers/...", ""), none},
		{"the os layer", unit("./...", "      lane-layer: os\n"), none},
		{"the logic layer", unit("./...", "      lane-layer: logic\n"), `runs the lane package without the os layer: lane-layer "logic"`},
		{"an unspaced layer expression", unit("./...", "      lane-layer: ${{inputs.layer}}\n"), `lane-layer is not a literal: "${{inputs.layer}}"`},
		{"an inline go test", "    runs-on: macos-latest\n    steps:\n      - run: go test ./...\n", outside},
		{"an inline go test with flags, over two lines", "    runs-on: macos-latest\n    steps:\n      - run: |\n          go -C . \\\n            test ./...\n", outside},
		{"an inline script naming the package", "    runs-on: macos-latest\n    steps:\n      - run: ./check tools/loomux/internal/lane\n", outside},
		{"another reusable workflow", "    uses: ./.github/workflows/_other.yml\n    with:\n      packages: ./...\n      lane-layer: os\n", outside},
		{"no go test", "    runs-on: macos-latest\n    steps:\n      - run: go env GOROOT\n      # go test ./...\n", none},
	} {
		text := "jobs:\n  a:\n" + check.job
		if got := macOSLayerProblem(ciJobs(t, text, check.name)[0], jobCode(text, "a")); got != check.want {
			t.Errorf("%s: %q, want %q", check.name, got, check.want)
		}
	}
}

// stepEnv is the `env:` of the step named step of a reusable workflow, a value on its line.
func stepEnv(t *testing.T, text, step string) map[string]string {
	t.Helper()
	lines := codeLines(text)
	start := slices.Index(lines, "      - name: "+step)
	if start < 0 {
		t.Fatalf("no step %s", step)
	}
	found, inside := map[string]string{}, false
	for _, line := range lines[start+1:] {
		if !strings.HasPrefix(line, "        ") {
			break
		}
		if !strings.HasPrefix(line, "          ") {
			inside = line == "        env:"
		} else if key, value, ok := strings.Cut(strings.TrimSpace(line), ": "); inside && ok {
			found[key] = value
		}
	}
	return found
}

func TestOnlyTheGoTestScriptSetsTheLaneTestLayer(t *testing.T) {
	// A workflow's, job's or step's env: would choose a layer for callers that ask for none.
	script := strings.Split(stepScript(t, "_go-unit.yml", "go test"), "\n")
	exports := 0
	for _, file := range workflowFiles(t) {
		for _, line := range codeLines(workflow(t, file)) {
			if !ciLaneLayerSet.MatchString(line) {
				continue
			}
			if file == "_go-unit.yml" && slices.Contains(script, strings.TrimPrefix(line, "          ")) {
				exports++
			} else {
				t.Errorf("%s sets LANE_TEST_LAYER outside _go-unit.yml's go test script: %q", file, strings.TrimSpace(line))
			}
		}
	}
	if exports != 1 {
		t.Errorf("_go-unit.yml's go test script sets LANE_TEST_LAYER on %d lines, want 1", exports)
	}
}

func TestTheGoTestStepExportsTheLaneLayerOnlyWhenGiven(t *testing.T) {
	text := workflow(t, "_go-unit.yml")
	if !regexp.MustCompile(`(?m)^      lane-layer:\n(?:        .+\n)*?        default: ""$`).MatchString(text) {
		t.Error("_go-unit.yml: its lane-layer input does not default to empty")
	}
	if value := stepEnv(t, text, "go test")["LANE_LAYER"]; value != "${{ inputs.lane-layer }}" {
		t.Errorf("_go-unit.yml: the go test step's own env: does not read lane-layer: LANE_LAYER %q", value)
	}
	for _, check := range []struct{ layer, race, stale, want string }{
		{"", "false", "", "unset: test -count=1 -timeout 10m ./a ./b"},
		{"os", "false", "", "os: test -count=1 -timeout 10m ./a ./b"},
		{"", "true", "", "unset: test -race -count=1 -timeout 10m ./a ./b"},
		{"os", "true", "", "os: test -race -count=1 -timeout 10m ./a ./b"},
		// A layer the runner's environment already holds (an earlier step's $GITHUB_ENV) never reaches go test.
		{"", "false", "logic", "unset: test -count=1 -timeout 10m ./a ./b"},
		{"os", "false", "logic", "os: test -count=1 -timeout 10m ./a ./b"},
	} {
		dir := t.TempDir()
		fake := filepath.Join(dir, "bin", "go")
		writeFile(t, fake, "#!/bin/sh\necho \"${LANE_TEST_LAYER-unset}: $*\" >> \"$FAKE_LOG\"\n")
		if err := os.Chmod(fake, 0o755); err != nil {
			t.Fatal(err)
		}
		env := []string{"PACKAGES=./a ./b", "TEST_TIMEOUT=10m", "RACE=" + check.race, "LANE_LAYER=" + check.layer}
		if check.stale != "" {
			env = append(env, "LANE_TEST_LAYER="+check.stale)
		}
		code, calls, output := runStep(t, dir, "_go-unit.yml", "go test", env...)
		if code != 0 || !slices.Equal(calls, []string{check.want}) {
			t.Errorf("lane-layer %q, race %s, stale layer %q: exit %d, calls %q, want %q: %s", check.layer, check.race, check.stale,
				code, calls, check.want, output)
		}
	}
}

// ciLaneShardSet is LANE_TEST_SHARD as a key (an env: block or flow mapping) or assigned (a script, $GITHUB_ENV).
var ciLaneShardSet = regexp.MustCompile(`\bLANE_TEST_SHARD["']?\s*[:=]`)

func TestOnlyTheGoTestScriptSetsTheLaneTestShard(t *testing.T) {
	// #505: a workflow's, job's or step's env: would shard the os layer of callers that ask for no shard.
	script := strings.Split(stepScript(t, "_go-unit.yml", "go test"), "\n")
	exports := 0
	for _, file := range workflowFiles(t) {
		for _, line := range codeLines(workflow(t, file)) {
			if !ciLaneShardSet.MatchString(line) {
				continue
			}
			if file == "_go-unit.yml" && slices.Contains(script, strings.TrimPrefix(line, "          ")) {
				exports++
			} else {
				t.Errorf("%s sets LANE_TEST_SHARD outside _go-unit.yml's go test script: %q", file, strings.TrimSpace(line))
			}
		}
	}
	if exports != 1 {
		t.Errorf("_go-unit.yml's go test script sets LANE_TEST_SHARD on %d lines, want 1", exports)
	}
}

func TestTheGoTestStepExportsTheLaneShardOnlyWhenGiven(t *testing.T) {
	text := workflow(t, "_go-unit.yml")
	if !regexp.MustCompile(`(?m)^      lane-shard:\n(?:        .+\n)*?        default: ""$`).MatchString(text) {
		t.Error("_go-unit.yml: its lane-shard input does not default to empty")
	}
	if value := stepEnv(t, text, "go test")["LANE_SHARD"]; value != "${{ inputs.lane-shard }}" {
		t.Errorf("_go-unit.yml: the go test step's own env: does not read lane-shard: LANE_SHARD %q", value)
	}
	for _, check := range []struct{ shard, layer, race, stale, want string }{
		{"", "", "false", "", "unset unset: test -count=1 -timeout 10m ./a"},
		{"2/3", "", "false", "", "2/3 unset: test -count=1 -timeout 10m ./a"},
		{"2/3", "os", "true", "", "2/3 os: test -race -count=1 -timeout 10m ./a"},
		// A shard the runner's environment already holds (an earlier step's $GITHUB_ENV) never reaches go test.
		{"", "", "false", "1/3", "unset unset: test -count=1 -timeout 10m ./a"},
		{"3/3", "", "false", "1/3", "3/3 unset: test -count=1 -timeout 10m ./a"},
	} {
		dir := t.TempDir()
		fake := filepath.Join(dir, "bin", "go")
		writeFile(t, fake, "#!/bin/sh\necho \"${LANE_TEST_SHARD-unset} ${LANE_TEST_LAYER-unset}: $*\" >> \"$FAKE_LOG\"\n")
		if err := os.Chmod(fake, 0o755); err != nil {
			t.Fatal(err)
		}
		env := []string{"PACKAGES=./a", "TEST_TIMEOUT=10m", "RACE=" + check.race, "LANE_LAYER=" + check.layer,
			"LANE_SHARD=" + check.shard}
		if check.stale != "" {
			env = append(env, "LANE_TEST_SHARD="+check.stale)
		}
		code, calls, output := runStep(t, dir, "_go-unit.yml", "go test", env...)
		if code != 0 || !slices.Equal(calls, []string{check.want}) {
			t.Errorf("lane-shard %q, lane-layer %q, race %s, stale shard %q: exit %d, calls %q, want %q: %s", check.shard,
				check.layer, check.race, check.stale, code, calls, check.want, output)
		}
	}
}
