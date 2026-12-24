// Package nightlyrerun reruns an on-demand CI run's failed jobs once when no runner acquired them (stage 17,
// #240; on-demand-rerun.yml, after on-demand.yml, the scheduled nightly until #459), the port of .github/scripts/nightly_rerun.py: `gh run rerun <id> --failed` only on the run's
// first attempt and only when every failed job is one no runner acquired (ended cancelled or failed with no steps, no
// runner and GitHub's "was not acquired by Runner" annotation); never for a job that started, never more than once
// per run.
package nightlyrerun

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/whirmill/loomatic/internal/cli"
	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/helpers/internal/py"
)

// Description is the command's help description.
const Description = "Rerun an on-demand CI run's failed jobs once when no runner acquired them (stage 17, #240; " +
	"on-demand-rerun.yml)."

// NotAcquired is GitHub's annotation text on a job no runner acquired.
const NotAcquired = "was not acquired by Runner"

// Page is the API page size.
const Page = 100

var passed = map[string]bool{"success": true, "skipped": true, "neutral": true}

// Decision is whether to rerun, why, and the jobs it names.
type Decision struct {
	Rerun  bool
	Reason string
	Jobs   []string
}

// GhError is gh exiting non-zero (subprocess.CalledProcessError).
type GhError struct {
	Args   []string
	Stderr string
}

func (e *GhError) Error() string { return "gh " + strings.Join(e.Args, " ") + " failed" }

// Gh runs gh with args and returns its stdout.
type Gh func(args []string) (string, error)

// conclusion is a job's conclusion, hashable as the Python's set lookup needs.
func conclusion(job any) any {
	value := py.Get(job, "conclusion")
	switch value.(type) {
	case []any, *jsonvalue.Object:
		py.Raise("TypeError", "unhashable type: '%s'", py.TypeName(value))
	}
	return value
}

func isPassed(job any) bool {
	text, ok := conclusion(job).(string)
	return ok && passed[text]
}

// neverStarted: no step ran and no runner took the job.
func neverStarted(job any) bool {
	return !py.Truthy(py.Get(job, "steps")) && !py.Truthy(py.Get(job, "runner_name"))
}

// iterate is a JSON value iterated as Python would iterate it (a list's items; an empty str or dict nothing).
func iterate(value any) []any {
	switch v := value.(type) {
	case []any:
		return v
	case string:
		if v == "" {
			return nil
		}
		py.Raise("AttributeError", "'str' object has no attribute 'get'")
	case *jsonvalue.Object:
		if v.Len() == 0 {
			return nil
		}
		py.Raise("AttributeError", "'str' object has no attribute 'get'")
	}
	py.Raise("TypeError", "'%s' object is not iterable", py.TypeName(value))
	return nil
}

// notAcquiredJob: ended cancelled or failed without starting, with GitHub's annotation saying no runner acquired it.
func notAcquiredJob(job any, annotations []any) bool {
	text, _ := conclusion(job).(string)
	if (text != "cancelled" && text != "failure") || !neverStarted(job) {
		return false
	}
	for _, note := range annotations {
		if py.Get(note, "annotation_level") == "failure" &&
			strings.Contains(py.Str(py.Or(py.Get(note, "message"), "")), NotAcquired) {
			return true
		}
	}
	return false
}

// key is a job id as a dict key.
func key(id any) string { return py.Repr(id) }

// item is value[name] (a KeyError when missing).
func item(value any, name string) any {
	found, ok := py.Dict(value).Get(name)
	if !ok {
		py.Raise("KeyError", "%s", py.Repr(name))
	}
	return found
}

// Decide is whether to rerun the run's failed jobs: its first attempt, and every failed job one no runner acquired.
func Decide(attempt int64, jobs []any, annotations map[string][]any) Decision {
	if attempt != 1 {
		return Decision{Reason: fmt.Sprintf("attempt %d: a run's failed jobs are rerun at most once, after its first attempt",
			attempt)}
	}
	var failed []any
	for _, job := range jobs {
		if !isPassed(job) {
			failed = append(failed, job)
		}
	}
	if len(failed) == 0 {
		return Decision{Reason: "no failed job"}
	}
	var started []string
	for _, job := range failed {
		if !notAcquiredJob(job, annotations[key(item(job, "id"))]) {
			started = append(started, py.Str(py.Get(job, "name")))
		}
	}
	if len(started) > 0 {
		return Decision{Reason: "not rerun: these failed jobs were not runner acquisition failures (a test, setup or " +
			"timeout failure, or a cancellation): " + strings.Join(started, ", "), Jobs: started}
	}
	names := make([]string, len(failed))
	for index, job := range failed {
		names[index] = py.Str(py.Get(job, "name"))
	}
	return Decision{Rerun: true, Reason: "every failed job was not acquired by a runner", Jobs: names}
}

func decode(text string) any {
	value, err := jsonvalue.Decode([]byte(text))
	if err != nil {
		py.Raise("JSONDecodeError", "%v", err)
	}
	return value
}

// pyInt is int() of a JSON value.
func pyInt(value any) int64 {
	switch v := value.(type) {
	case bool:
		if v {
			return 1
		}
		return 0
	case jsonvalue.Number:
		if number, ok := v.Int64(); ok {
			return number
		}
		if f := v.Float64(); math.IsInf(f, 0) || math.IsNaN(f) {
			py.Raise("ValueError", "cannot convert float %s to integer", py.Str(v))
		}
	case string:
		if number, err := strconv.ParseInt(py.Strip(v), 10, 64); err == nil {
			return number
		}
		py.Raise("ValueError", "invalid literal for int() with base 10: %s", py.Repr(v))
	}
	py.Raise("TypeError", "int() argument must be a string, a bytes-like object or a real number, not '%s'",
		py.TypeName(value))
	return 0
}

func currentAttempt(gh Gh, repo string, runID int) (int64, error) {
	text, err := gh([]string{"api", fmt.Sprintf("repos/%s/actions/runs/%d", repo, runID)})
	if err != nil {
		return 0, err
	}
	return pyInt(item(decode(text), "run_attempt")), nil
}

func attemptJobs(gh Gh, repo string, runID int, attempt int) ([]any, error) {
	var jobs []any
	for page := 1; ; page++ {
		text, err := gh([]string{"api", fmt.Sprintf("repos/%s/actions/runs/%d/attempts/%d/jobs?per_page=%d&page=%d",
			repo, runID, attempt, Page, page)})
		if err != nil {
			return nil, err
		}
		data := decode(text)
		batch := iterate(py.GetOr(data, "jobs", []any{}))
		jobs = append(jobs, batch...)
		if len(batch) < Page || int64(len(jobs)) >= pyInt(py.GetOr(data, "total_count", jsonvalue.Number("0"))) {
			return jobs, nil
		}
	}
}

// jobAnnotations are the annotations of the failed jobs that never started (a job's id is its check run's).
func jobAnnotations(gh Gh, repo string, jobs []any) (map[string][]any, error) {
	annotations := map[string][]any{}
	for _, job := range jobs {
		if isPassed(job) || !neverStarted(job) {
			continue
		}
		id := item(job, "id")
		text, err := gh([]string{"api", fmt.Sprintf("repos/%s/check-runs/%s/annotations?per_page=%d", repo, py.Str(id),
			Page)})
		if err != nil {
			return nil, err
		}
		annotations[key(id)] = iterate(decode(text))
	}
	return annotations, nil
}

// Deps are the command's seams; the zero value is the real process.
type Deps struct {
	Prog           string // argparse's prog: the name the command was run by
	Environ        []string
	Stdout, Stderr io.Writer
	Gh             Gh
}

func (d *Deps) fill() {
	if d.Prog == "" {
		d.Prog = filepath.Base(os.Args[0])
	}
	if d.Environ == nil {
		d.Environ = os.Environ()
	}
	if d.Stdout == nil {
		d.Stdout = os.Stdout
	}
	if d.Stderr == nil {
		d.Stderr = os.Stderr
	}
	if d.Gh == nil {
		environ := d.Environ
		d.Gh = func(args []string) (string, error) { return runGh(environ, args) }
	}
}

// runGh runs the gh on PATH (it reads GH_TOKEN), capturing its output.
func runGh(environ, args []string) (string, error) {
	found := py.Which("gh", environ)
	if found == "" {
		py.Raise("FileNotFoundError", "[Errno 2] No such file or directory: 'gh'")
	}
	command := exec.Command(found, args...)
	command.Args[0] = "gh"
	command.Env = environ
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return "", &GhError{Args: args, Stderr: py.Newlines(py.DecodeReplace(stderr.Bytes()))}
	}
	if err != nil {
		py.Raise("OSError", "%s", py.Strerror(err))
	}
	return py.Newlines(py.DecodeReplace(stdout.Bytes())), nil
}

// Main runs nightly-rerun with argv (without the program name).
func Main(argv []string, deps Deps) (code int) {
	deps.fill()
	defer func() {
		if recovered := recover(); recovered != nil {
			unexpected, ok := recovered.(*py.Unexpected)
			if !ok {
				panic(recovered)
			}
			fmt.Fprintf(deps.Stderr, "nightly-rerun: unexpected %s\n", unexpected)
			code = 1
		}
	}()
	parser := cli.New(deps.Prog, Description)
	parser.Stdout, parser.Stderr = deps.Stdout, deps.Stderr
	repo, _ := py.Getenv(deps.Environ, "GITHUB_REPOSITORY")
	var runID, attempt int
	var dryRun bool
	parser.String(&repo, "owner/name", "--repo")
	parser.Int(&runID, "", "--run-id").Required()
	parser.Int(&attempt, "the run's attempt that completed", "--attempt").Required()
	parser.Flag(&dryRun, "decide and report, rerun nothing", "--dry-run")
	if status, ok := parser.Run(argv); !ok {
		return status
	}
	if repo == "" {
		parser.PrintError("--repo (or GITHUB_REPOSITORY) is required")
		return cli.ExitUsage
	}
	decision, err := func() (Decision, error) {
		latest := int64(attempt)
		if attempt == 1 {
			found, err := currentAttempt(deps.Gh, repo, runID)
			if err != nil {
				return Decision{}, err
			}
			latest = found
		}
		var decision Decision
		switch {
		case latest != int64(attempt):
			decision = Decision{Reason: fmt.Sprintf("the run is at attempt %d already: a run's failed jobs are rerun "+
				"at most once, after its first attempt", latest)}
		case attempt == 1:
			jobs, err := attemptJobs(deps.Gh, repo, runID, attempt)
			if err != nil {
				return Decision{}, err
			}
			annotations, err := jobAnnotations(deps.Gh, repo, jobs)
			if err != nil {
				return Decision{}, err
			}
			decision = Decide(int64(attempt), jobs, annotations)
		default:
			decision = Decide(int64(attempt), nil, nil)
		}
		fmt.Fprintf(deps.Stdout, "run %d attempt %d: %s\n", runID, attempt, decision.Reason)
		for _, name := range decision.Jobs {
			fmt.Fprintln(deps.Stdout, "  "+name)
		}
		if decision.Rerun && !dryRun {
			if _, err := deps.Gh([]string{"run", "rerun", strconv.Itoa(runID), "--failed", "--repo", repo}); err != nil {
				return Decision{}, err
			}
			fmt.Fprintf(deps.Stdout, "::notice title=nightly-rerun::rerun requested (gh run rerun %d --failed) for "+
				"%d job(s) no runner acquired: %s; run %d attempt %d shows whether GitHub reran them\n", runID,
				len(decision.Jobs), strings.Join(decision.Jobs, ", "), runID, attempt+1)
		}
		return decision, nil
	}()
	var ghError *GhError
	if errors.As(err, &ghError) {
		fmt.Fprintf(deps.Stderr, "nightly-rerun: gh %s failed: %s\n", strings.Join(ghError.Args, " "),
			py.Strip(ghError.Stderr))
		return 1
	}
	if err != nil {
		panic(err)
	}
	if summary, _ := py.Getenv(deps.Environ, "GITHUB_STEP_SUMMARY"); summary != "" {
		handle, err := os.OpenFile(summary, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o666)
		if err != nil {
			py.Raise("OSError", "%s", py.OSError(err, summary))
		}
		rerun := "no rerun"
		if decision.Rerun && !dryRun {
			rerun = "rerun requested"
		}
		var text strings.Builder
		fmt.Fprintf(&text, "run %d attempt %d: %s; %s\n", runID, attempt, rerun, decision.Reason)
		for _, name := range decision.Jobs {
			fmt.Fprintf(&text, "- %s\n", name)
		}
		_, err = handle.WriteString(text.String())
		if closed := handle.Close(); err == nil {
			err = closed
		}
		if err != nil { // the Python's buffered write fails at its close: an OSError without the file name
			if errno, ok := py.Errno(err); ok {
				py.Raise("OSError", "[Errno %d] %s", int(errno), py.Strerror(err))
			}
			py.Raise("OSError", "%s", err)
		}
	}
	return 0
}
