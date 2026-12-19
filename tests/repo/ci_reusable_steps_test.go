package repo

// The port of test_ci_reusable_steps.py (#312): the reusable unit workflows' multi-unit steps (stage 17, #240): the
// macOS nightly runs several units in one job. _python-unit.yml's Tests step runs one pytest invocation per line of
// `pytest-paths`; _node-unit.yml's Manifest, Node tests and Python tests steps take one package per line of `package`,
// with its own `node-tests`/`python-tests` words. Every line runs even when an earlier one failed, and the step fails
// if any did. Each step's `run:` script is run as GitHub runs it (`bash --noprofile --norc -eo pipefail`) against fake
// uv, node and npm that log their arguments and fail for a path named `broken`.

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

const fakeStepTool = `#!/bin/sh
echo "$(basename "$0") $*" >> "$FAKE_LOG"
case "$*" in *broken*) exit 3 ;; esac
exit 0
`

// stepScript is the `run:` script (a `|` block or one line) of the step named step of a reusable workflow.
func stepScript(t *testing.T, file, step string) string {
	t.Helper()
	lines := strings.Split(workflow(t, file), "\n")
	start := slices.Index(lines, "      - name: "+step)
	if start < 0 {
		t.Fatalf("%s: no step %s", file, step)
	}
	run := -1
	for index := start + 1; index < len(lines); index++ {
		if strings.HasPrefix(lines[index], "        run: ") {
			run = index
			break
		}
		if strings.HasPrefix(lines[index], "      - ") {
			break
		}
	}
	if run < 0 {
		t.Fatalf("%s: %s has no run", file, step)
	}
	if lines[run] != "        run: |" {
		return strings.TrimPrefix(lines[run], "        run: ") + "\n"
	}
	var block []string
	for _, line := range lines[run+1:] {
		if strings.TrimSpace(line) != "" && !strings.HasPrefix(line, "          ") {
			break
		}
		block = append(block, strings.TrimPrefix(line, "          "))
	}
	return strings.TrimRight(strings.Join(block, "\n"), "\n") + "\n"
}

// runStep runs a step's script under bash as GitHub does, in dir with the fakes first on PATH: its exit code, the
// fakes' calls and its output.
func runStep(t *testing.T, dir, file, step string, env ...string) (int, []string, string) {
	t.Helper()
	bin := filepath.Join(dir, "bin")
	for _, name := range []string{"uv", "node", "npm"} {
		writeFile(t, filepath.Join(bin, name), fakeStepTool)
		if err := os.Chmod(filepath.Join(bin, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	log := filepath.Join(dir, "calls.log")
	writeFile(t, log, "")
	script := filepath.Join(dir, "step.sh")
	writeFile(t, script, stepScript(t, file, step))
	if err := os.MkdirAll(filepath.Join(dir, "runner-temp"), 0o755); err != nil {
		t.Fatal(err)
	}
	command := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", script)
	command.Dir = dir
	command.Env = append([]string{"PATH=" + gokit.SystemPath(bin), "HOME=" + dir, "FAKE_LOG=" + log,
		"RUNNER_TEMP=" + filepath.Join(dir, "runner-temp")}, env...)
	output, err := command.CombinedOutput()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	var calls []string
	if text := strings.TrimSuffix(readFile(t, log), "\n"); text != "" {
		calls = strings.Split(text, "\n")
	}
	return code, calls, string(output)
}

func TestPythonTestsRunOneInvocationPerLineAndFailIfAnyDid(t *testing.T) {
	lines := "tools/engram\ntools/broken\n\ntests/repo tests/testkit tests/pi-testkit\n"
	code, calls, output := runStep(t, t.TempDir(), "_python-unit.yml", "Tests", "PYTEST_PATHS="+lines)
	flags := "-n auto --dist=worksteal -ra"
	want := []string{"uv run --locked pytest tools/engram " + flags, "uv run --locked pytest tools/broken " + flags,
		"uv run --locked pytest tests/repo tests/testkit tests/pi-testkit " + flags}
	if !slices.Equal(calls, want) || code != 1 || !strings.Contains(output, "::error title=pytest failed (exit 3)::tools/broken") {
		t.Errorf("exit %d, calls %q: %s", code, calls, output)
	}
}

func TestPythonTestsKeepAOneLineValueOneInvocation(t *testing.T) {
	// The pull request workflows' values and a folded (>-) shard list: one line, one invocation.
	paths := "tools/mux/tests/lane/test_lane_close.py tools/mux/tests/lane/test_lane_watch.py"
	code, calls, output := runStep(t, t.TempDir(), "_python-unit.yml", "Tests", "PYTEST_PATHS="+paths)
	if code != 0 || !slices.Equal(calls, []string{"uv run --locked pytest " + paths + " -n auto --dist=worksteal -ra"}) {
		t.Errorf("exit %d, calls %q: %s", code, calls, output)
	}
}

const stepPackages = "pi-packages/broken node-tests\npi-packages/plain\npi-packages/kit python-tests\ntests/kit node-tests\n"

func stepPackageTree(t *testing.T) string {
	dir := t.TempDir()
	for _, file := range []string{"pi-packages/broken/test_a.mjs", "pi-packages/plain/test_b.mjs", "tests/kit/test_c.mjs",
		"pi-packages/kit/test/test_d.py"} {
		writeFile(t, filepath.Join(dir, file), "")
	}
	return dir
}

func TestNodeTestsRunEachPackageItsLineNamesAndFailIfAnyDid(t *testing.T) {
	code, calls, output := runStep(t, stepPackageTree(t), "_node-unit.yml", "Node tests", "PACKAGES="+stepPackages, "NODE_TESTS=false")
	// pi-packages/plain has tests but no node-tests word, pi-packages/kit only python-tests.
	if !slices.Equal(calls, []string{"node --test pi-packages/broken/test_a.mjs", "node --test tests/kit/test_c.mjs"}) || code != 1 {
		t.Errorf("exit %d, calls %q: %s", code, calls, output)
	}
	// xargs reports the command's failure with its own status (GNU: 123).
	if !regexp.MustCompile(`(?m)^::error title=node tests failed \(exit \d+\)::pi-packages/broken$`).MatchString(output) {
		t.Errorf("no error annotation: %s", output)
	}
}

func TestNodeTestsFailOnANamedPackageWithoutTests(t *testing.T) {
	// No empty node --test: the job-wide flag names every package, and pi-packages/kit has no test_*.mjs.
	code, calls, output := runStep(t, stepPackageTree(t), "_node-unit.yml", "Node tests",
		"PACKAGES=pi-packages/kit\npi-packages/plain\n", "NODE_TESTS=true")
	if !slices.Equal(calls, []string{"node --test pi-packages/plain/test_b.mjs"}) || code != 1 ||
		!strings.Contains(output, "no test_*.mjs under pi-packages/kit") {
		t.Errorf("exit %d, calls %q: %s", code, calls, output)
	}
}

func TestPythonTestsAndManifestsRunPerPackageLine(t *testing.T) {
	dir := stepPackageTree(t)
	code, calls, output := runStep(t, dir, "_node-unit.yml", "Python tests", "PACKAGES="+stepPackages, "PYTHON_TESTS=false")
	if code != 0 || !slices.Equal(calls, []string{"uv run --locked pytest pi-packages/kit -n auto -ra"}) {
		t.Errorf("exit %d, calls %q: %s", code, calls, output)
	}
	// A failing package does not stop the next one, and the step fails.
	code, calls, output = runStep(t, dir, "_node-unit.yml", "Python tests",
		"PACKAGES=pi-packages/broken python-tests\n"+stepPackages, "PYTHON_TESTS=false")
	want := []string{"uv run --locked pytest pi-packages/broken -n auto -ra", "uv run --locked pytest pi-packages/kit -n auto -ra"}
	if !slices.Equal(calls, want) || code != 1 || !strings.Contains(output, "::error title=python tests failed (exit 3)::pi-packages/broken") {
		t.Errorf("exit %d, calls %q: %s", code, calls, output)
	}
	code, calls, output = runStep(t, dir, "_node-unit.yml", "Manifest", "PACKAGES="+stepPackages)
	want = []string{"npm pack --dry-run --workspace pi-packages/broken", "npm pack --dry-run --workspace pi-packages/plain",
		"npm pack --dry-run --workspace pi-packages/kit"}
	if !slices.Equal(calls, want) || code != 1 {
		t.Errorf("exit %d, calls %q: %s", code, calls, output)
	}
}

type workflowStep struct{ line, id, condition string }

// workflowSteps is a reusable workflow's steps: each one's first line, `id` and `if` (empty when it has none).
func workflowSteps(t *testing.T, file string) []workflowStep {
	var found []workflowStep
	for _, line := range strings.Split(workflow(t, file), "\n") {
		if strings.HasPrefix(line, "      - ") {
			found = append(found, workflowStep{line: strings.TrimSpace(line)})
		} else if len(found) > 0 && (strings.HasPrefix(line, "        id: ") || strings.HasPrefix(line, "        if: ")) {
			key, value, _ := strings.Cut(strings.TrimSpace(line), ": ")
			if key == "id" {
				found[len(found)-1].id = value
			} else {
				found[len(found)-1].condition = value
			}
		}
	}
	return found
}

func TestAStepThatRunsAfterAFailureStillNeedsTheSetup(t *testing.T) {
	// `!cancelled()` replaces the implicit success(), so such a step also runs after a setup step failed: it must
	// require the workspace step's success or that of a step which does, as Node tests and Python tests do.
	var reusable []string
	for _, path := range glob(t, repoRoot(t), ".github/workflows/_*.yml") {
		reusable = append(reusable, filepath.Base(path))
	}
	if !slices.Contains(reusable, "_node-unit.yml") {
		t.Fatal("no _node-unit.yml")
	}
	needs := regexp.MustCompile(`steps\.([\w-]+)\.outcome == 'success'`)
	checked := false
	for _, file := range reusable {
		gated := map[string]bool{}
		if file == "_node-unit.yml" {
			gated["workspace"] = true
		}
		for _, step := range workflowSteps(t, file) {
			if !strings.Contains(step.condition, "!cancelled()") {
				continue
			}
			ok := false
			for _, match := range needs.FindAllStringSubmatch(step.condition, -1) {
				ok = ok || gated[match[1]]
			}
			if !ok {
				t.Errorf("%s: %s runs without its setup: %s", file, step.line, step.condition)
			}
			if file == "_node-unit.yml" && step.line == "- name: Install the dev group" {
				checked = true
			}
			if step.id != "" {
				gated[step.id] = true
			}
		}
	}
	if !checked {
		t.Error("_node-unit.yml's Install the dev group is not checked")
	}
}
