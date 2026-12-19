package nightlyrerun

// The Python suite's tests (tests/repo/test_nightly_rerun.py), one to one. The job shapes are those of run
// 49833261073 (2026-12-16). Hermetic: a fake gh, no network.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/helpers/internal/pyjson"
)

const runMain = "NIGHTLY_RERUN_TEST_RUN_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(runMain) == "1" {
		os.Exit(Main(os.Args[1:], Deps{}))
	}
	os.Exit(gokit.Main(m))
}

const (
	repo = "owner/name"
	run  = 49833261073
)

var notAcquired = []any{
	map[string]any{"annotation_level": "failure", "title": "",
		"message": "The job was not acquired by Runner of type hosted even after multiple attempts"},
	map[string]any{"annotation_level": "notice", "title": "",
		"message": "Due to capacity constraints, jobs targeting macOS arm64 runners may experience longer queue times."},
}

func job(number int, name, conclusion string, started bool) map[string]any {
	steps := []any{map[string]any{"name": "Set up job", "conclusion": "success"},
		map[string]any{"name": "Tests", "conclusion": conclusion}}
	runner := "GitHub Actions 1000"
	if !started {
		steps, runner = []any{}, ""
	}
	return map[string]any{"id": number, "name": name, "status": "completed", "conclusion": conclusion,
		"runner_name": runner, "steps": steps}
}

var (
	passedJobs = []any{job(1, "mux-lane-a (ubuntu-latest) / pytest", "success", true),
		job(2, "ruff (ubuntu-latest)", "success", true), job(3, "skipped", "skipped", true)}
	unacquired = []any{job(10, "verify (macos-latest)", "cancelled", false),
		job(11, "python-units (macos-latest) / pytest", "cancelled", false)}
	testFailure = job(20, "mux-lane-b (macos-latest) / pytest", "failure", true)
)

// values are Go fixtures as json.loads returns them (pyjson).
func values(t *testing.T, fixture any) any {
	t.Helper()
	data, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	value, err := pyjson.Decode(data)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func jobsOf(t *testing.T, jobs ...[]any) []any {
	var all []any
	for _, group := range jobs {
		all = append(all, group...)
	}
	return values(t, all).([]any)
}

func annotationsOf(t *testing.T, notes map[int][]any) map[string][]any {
	out := map[string][]any{}
	for id, list := range notes {
		out[key(pyjson.Number(fmt.Sprint(id)))] = values(t, list).([]any)
	}
	return out
}

func TestARunWhoseFailedJobsNoRunnerAcquiredIsRerun(t *testing.T) {
	decision := Decide(1, jobsOf(t, passedJobs, unacquired), annotationsOf(t, map[int][]any{10: notAcquired, 11: notAcquired}))
	if !decision.Rerun || !reflect.DeepEqual(decision.Jobs, []string{"verify (macos-latest)",
		"python-units (macos-latest) / pytest"}) {
		t.Errorf("%+v", decision)
	}
}

func TestNoRerunForAStartedJobASecondAttemptOrAGreenRun(t *testing.T) {
	both := map[int][]any{10: notAcquired, 11: notAcquired}
	cases := []struct {
		attempt     int64
		jobs        []any
		annotations map[int][]any
		reason      string
	}{
		// A test failure: the job started (steps, a runner).
		{1, append(slices.Clone(passedJobs), testFailure), nil, "not runner acquisition failures"},
		// One test failure among unacquired jobs: --failed would rerun it too.
		{1, append(append(slices.Clone(passedJobs), unacquired...), testFailure), both, "mux-lane-b (macos-latest)"},
		// A job cancelled before it started carries no "not acquired" annotation.
		{1, append(slices.Clone(passedJobs), unacquired[0]), map[int][]any{10: notAcquired[1:]}, "verify (macos-latest)"},
		{1, append(slices.Clone(passedJobs), unacquired[0]), nil, "verify (macos-latest)"},
		// A started job that timed out or was cancelled.
		{1, append(slices.Clone(passedJobs), job(21, "installer (ubuntu-latest) / pytest", "cancelled", true)), nil, "installer"},
		{1, append(slices.Clone(passedJobs), job(22, "gpu (ubuntu-latest) / pytest", "timed_out", true)), nil, "gpu"},
		// Never more than once per run: the rerun's own attempt is left as it is.
		{2, append(slices.Clone(passedJobs), unacquired...), both, "at most once"},
		{1, passedJobs, nil, "no failed job"},
	}
	for index, c := range cases {
		decision := Decide(c.attempt, jobsOf(t, c.jobs), annotationsOf(t, c.annotations))
		if decision.Rerun || !strings.Contains(decision.Reason, c.reason) {
			t.Errorf("case %d: %+v, want no rerun and %q", index, decision, c.reason)
		}
	}
}

// fakeGh answers `gh api` over a run (its current attempt), its jobs (paged) and annotations, and `gh run rerun`,
// recording every call.
type fakeGh struct {
	jobs        []any
	annotations map[int][]any
	current     int
	calls       [][]string
}

func (f *fakeGh) call(args []string) (string, error) {
	f.calls = append(f.calls, args)
	page := func(from, to int) string {
		to = min(to, len(f.jobs))
		from = min(from, to)
		data, _ := json.Marshal(map[string]any{"total_count": len(f.jobs), "jobs": append([]any{}, f.jobs[from:to]...)})
		return string(data)
	}
	jobsPath := fmt.Sprintf("repos/%s/actions/runs/%d/attempts/1/jobs?per_page=100&page=", repo, run)
	switch {
	case reflect.DeepEqual(args, []string{"api", fmt.Sprintf("repos/%s/actions/runs/%d", repo, run)}):
		data, _ := json.Marshal(map[string]any{"id": run, "run_attempt": f.current, "status": "completed"})
		return string(data), nil
	case args[0] == "api" && args[1] == jobsPath+"1":
		return page(0, 100), nil
	case args[0] == "api" && args[1] == jobsPath+"2":
		return page(100, 200), nil
	case args[0] == "api" && strings.Contains(args[1], "/check-runs/"):
		var id int
		parts := strings.Split(args[1], "/")
		fmt.Sscanf(parts[len(parts)-2], "%d", &id)
		data, _ := json.Marshal(append([]any{}, f.annotations[id]...))
		return string(data), nil
	case args[0] == "run" && args[1] == "rerun":
		return "", nil
	}
	panic(fmt.Sprintf("unexpected gh call %q", args))
}

func (f *fakeGh) reruns() [][]string {
	var found [][]string
	for _, call := range f.calls {
		if call[0] == "run" && call[1] == "rerun" {
			found = append(found, call)
		}
	}
	return found
}

// runMainWith runs Main with environ (never this process's: a GitHub Actions runner's GITHUB_STEP_SUMMARY is the
// live job's summary) against gh.
func runMainWith(gh *fakeGh, environ []string, args ...string) (int, string, string) {
	if environ == nil {
		environ = []string{}
	}
	var stdout, stderr bytes.Buffer
	code := Main(args, Deps{Prog: "nightly-rerun", Environ: environ, Stdout: &stdout, Stderr: &stderr, Gh: gh.call})
	return code, stdout.String(), stderr.String()
}

func TestMainRerunsTheFailedJobsOnceThroughGh(t *testing.T) {
	summary := filepath.Join(t.TempDir(), "summary.md")
	var many []any
	for n := range 120 { // two pages of jobs: the unacquired ones on the second
		many = append(many, job(100+n, fmt.Sprintf("job %d", n), "success", true))
	}
	gh := &fakeGh{jobs: append(many, unacquired...), annotations: map[int][]any{10: notAcquired, 11: notAcquired}, current: 1}
	code, stdout, _ := runMainWith(gh, []string{"GITHUB_STEP_SUMMARY=" + summary}, "--repo", repo, "--run-id",
		fmt.Sprint(run), "--attempt", "1")
	if code != 0 || !reflect.DeepEqual(gh.reruns(), [][]string{{"run", "rerun", fmt.Sprint(run), "--failed", "--repo", repo}}) {
		t.Fatalf("exit %d, reruns %q\n%s", code, gh.reruns(), stdout)
	}
	// Only the failed jobs that never started are asked for their annotations.
	var asked []string
	for _, call := range gh.calls {
		if strings.Contains(call[1], "/check-runs/") {
			asked = append(asked, call[1])
		}
	}
	slices.Sort(asked)
	if want := []string{"repos/" + repo + "/check-runs/10/annotations?per_page=100",
		"repos/" + repo + "/check-runs/11/annotations?per_page=100"}; !reflect.DeepEqual(asked, want) {
		t.Errorf("annotations asked %q", asked)
	}
	notice := fmt.Sprintf("::notice title=nightly-rerun::rerun requested (gh run rerun %d --failed) for 2 job(s) no "+
		"runner acquired: verify (macos-latest), python-units (macos-latest) / pytest; run %d attempt 2 shows whether "+
		"GitHub reran them", run, run)
	if !slices.Contains(strings.Split(stdout, "\n"), notice) {
		t.Errorf("stdout lacks the notice:\n%s", stdout)
	}
	text, _ := os.ReadFile(summary)
	if !strings.Contains(string(text), "rerun requested") ||
		!strings.Contains(string(text), "- verify (macos-latest)\n- python-units (macos-latest) / pytest\n") {
		t.Errorf("summary %q", text)
	}
}

// outsideSummary is a step summary in this process's environment, as a GitHub Actions runner sets it: a test must
// leave it alone.
func outsideSummary(t *testing.T) {
	summary := filepath.Join(t.TempDir(), "runner-summary.md")
	t.Setenv("GITHUB_STEP_SUMMARY", summary)
	t.Cleanup(func() {
		if data, err := os.ReadFile(summary); err == nil {
			t.Errorf("the test wrote the runner's step summary: %q", data)
		}
	})
}

func TestMainRequestsNoRerunForATestFailureOrASecondAttempt(t *testing.T) {
	outsideSummary(t)
	for _, c := range []struct {
		attempt string
		jobs    []any
		calls   int
	}{
		{"1", append(append(slices.Clone(passedJobs), unacquired...), testFailure), 4}, // run, jobs, two annotations
		{"2", append(slices.Clone(passedJobs), unacquired...), 0},                      // no API call at all
	} {
		gh := &fakeGh{jobs: c.jobs, annotations: map[int][]any{10: notAcquired, 11: notAcquired}, current: 1}
		code, _, _ := runMainWith(gh, nil, "--repo", repo, "--run-id", fmt.Sprint(run), "--attempt", c.attempt)
		if code != 0 || gh.reruns() != nil || len(gh.calls) != c.calls {
			t.Errorf("attempt %s: exit %d, calls %q", c.attempt, code, gh.calls)
		}
	}
}

func TestMainReadsTheRunsCurrentAttemptAndActsOnNothingAfterARerun(t *testing.T) {
	outsideSummary(t)
	// A rerun of nightly-rerun's own first run: its event still says attempt 1, the nightly run is at attempt 2.
	gh := &fakeGh{jobs: append(slices.Clone(passedJobs), unacquired...),
		annotations: map[int][]any{10: notAcquired, 11: notAcquired}, current: 2}
	code, stdout, _ := runMainWith(gh, nil, "--repo", repo, "--run-id", fmt.Sprint(run), "--attempt", "1")
	if code != 0 || gh.reruns() != nil || len(gh.calls) != 1 || !strings.Contains(stdout, "the run is at attempt 2 already") {
		t.Errorf("exit %d, calls %q, stdout %q", code, gh.calls, stdout)
	}
}

// The command line the workflow runs, against a fake gh executable: a failing gh fails the step.
func TestTheCommandRunsGhFromPathAndFailsWhenGhFails(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "gh.log")
	bin := filepath.Join(dir, "bin")
	os.MkdirAll(bin, 0o755)
	jobs, _ := json.Marshal(map[string]any{"total_count": 1, "jobs": unacquired[:1]})
	notes, _ := json.Marshal(notAcquired)
	fake := "#!/bin/sh\necho \"$*\" >> \"$GH_LOG\"\ncase \"$*\" in\n" +
		fmt.Sprintf("  'api repos/%s/actions/runs/%d') printf '%%s' '{\"run_attempt\": 1}' ;;\n", repo, run) +
		"  *attempts/1/jobs*) printf '%s' '" + string(jobs) + "' ;;\n" +
		"  *check-runs/10/*) printf '%s' '" + string(notes) + "' ;;\n" +
		"  'run rerun'*) if [ -n \"$GH_FAIL\" ]; then echo 'HTTP 403' >&2; exit 1; fi ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	self, _ := os.Executable()
	start := func(extra ...string) (int, string) {
		command := exec.Command(self, "--repo", repo, "--run-id", fmt.Sprint(run), "--attempt", "1")
		command.Env = append([]string{"PATH=" + gokit.SystemPath(bin), "HOME=" + dir, "GH_LOG=" + log, runMain + "=1"}, extra...)
		var stderr bytes.Buffer
		command.Stderr = &stderr
		err := command.Run()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return exit.ExitCode(), stderr.String()
		} else if err != nil {
			t.Fatal(err)
		}
		return 0, stderr.String()
	}
	if code, stderr := start(); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	logged, _ := os.ReadFile(log)
	if !slices.Contains(strings.Split(string(logged), "\n"), fmt.Sprintf("run rerun %d --failed --repo %s", run, repo)) {
		t.Errorf("gh calls %q", logged)
	}
	if code, stderr := start("GH_FAIL=1"); code != 1 || !strings.Contains(stderr, "HTTP 403") ||
		!strings.HasPrefix(stderr, "nightly-rerun: gh run rerun ") {
		t.Errorf("failing gh: exit %d, %q", code, stderr)
	}
}

// A step summary that cannot be written fails the step (the Python's OSError), here a file size limit of 0 blocks.
func TestAnUnwritableStepSummaryFailsTheCommand(t *testing.T) {
	dir := t.TempDir()
	summary := filepath.Join(dir, "summary.md")
	self, _ := os.Executable()
	// SIGXFSZ ignored: the write returns EFBIG instead of the signal ending the process.
	command := exec.Command("/bin/sh", "-c", `trap '' XFSZ; ulimit -f 0; exec "$0" "$@"`, self, "--repo", repo,
		"--run-id", fmt.Sprint(run), "--attempt", "2") // a second attempt: no gh call, the summary still written
	command.Env = []string{"PATH=" + gokit.SystemPath(), "HOME=" + dir, "GITHUB_STEP_SUMMARY=" + summary, runMain + "=1"}
	var stderr bytes.Buffer
	command.Stderr = &stderr
	err := command.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 ||
		!strings.Contains(stderr.String(), "unexpected OSError: [Errno 27] File too large") {
		t.Errorf("%v: %q", err, stderr.String())
	}
}

// nightly-rerun.yml runs after the nightly with the minimal token (the workflow is checked where it calls the rerun;
// the command line it runs keeps the three arguments, whichever implementation it names).
func TestTheWorkflowRunsAfterTheNightlyWithTheMinimalToken(t *testing.T) {
	data, err := os.ReadFile("../../../../.github/workflows/nightly-rerun.yml")
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	lines := strings.Split(text, "\n")
	for _, want := range []string{"\non:\n  workflow_run:\n    workflows: [nightly]\n    types: [completed]\n\n",
		"\npermissions:\n  actions: write\n  checks: read\n  contents: read\n\njobs:\n", "GH_TOKEN: ${{ github.token }}",
		"RUN_ATTEMPT: ${{ github.event.workflow_run.run_attempt }}"} {
		if !strings.Contains(text, want) {
			t.Errorf("the workflow lacks %q", want)
		}
	}
	if strings.Count(text, "permissions:") != 1 || strings.Contains(text, "secrets.") {
		t.Error("the workflow widens its token or reads a secret")
	}
	start := slices.Index(lines, "    if: >-") + 1
	end := start
	for end < len(lines) && strings.HasPrefix(lines[end], "      ") {
		end++
	}
	if got := strings.Join(strings.Fields(strings.Join(lines[start:end], " ")), " "); start == 0 || got !=
		"${{ github.event.workflow_run.conclusion == 'failure' && github.event.workflow_run.run_attempt == 1"+
			" && (github.event.workflow_run.event == 'schedule' || github.event.workflow_run.event == 'workflow_dispatch')"+
			" && github.event.workflow_run.head_repository.full_name == github.repository }}" {
		t.Errorf("the job's condition is %q", got)
	}
	if !regexp.MustCompile(`run: .*nightly[_-]rerun\S* --repo "\$GITHUB_REPOSITORY" --run-id "\$RUN_ID" --attempt "\$RUN_ATTEMPT"`).MatchString(text) {
		t.Error("the workflow does not run the rerun with the run's repository, id and attempt")
	}
}
