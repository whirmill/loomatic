package lane

// A black-box differential check: the Python engine (tools/mux/lib, mux_dispatch.core.run_lane) and this port run the
// same command lines in twin temporary homes with the same records; exit code, stdout and stderr must be the same
// (each home's path written <HOME>). It skips where python3 or the Python package is absent.

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/mux/internal/pyjson"
)

const laneDriver = `
import json, os, sys
sys.dont_write_bytecode = True
sys.path.insert(0, sys.argv[1])
from mux_dispatch.core import run_lane
sys.exit(run_lane(json.loads(os.environ["DIFF_ARGS"]), os.environ.get("DIFF_BACKEND") or None))
`

// The parts of an output that depend on the machine or the minute, written alike on both sides.
var (
	diffLoad = regexp.MustCompile(`load [0-9.]+ on`)
	diffIn   = regexp.MustCompile(`\(in [0-9]+h [0-9]+m\)`)
)

type laneDiffCase struct {
	name    string
	args    []string
	backend string
	setup   func(t *testing.T, home string)
	env     []string
}

// laneDiffOutcome is one run's exit code and output, the home written <HOME>.
type laneDiffOutcome struct {
	Code           int
	Stdout, Stderr string
}

func runDiff(t *testing.T, argv []string, environ []string, home string) laneDiffOutcome {
	t.Helper()
	command := exec.Command(argv[0], argv[1:]...)
	command.Env, command.Dir = environ, home
	var out, errOut bytes.Buffer
	command.Stdout, command.Stderr = &out, &errOut
	err := command.Run()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	clean := func(text string) string {
		text = strings.ReplaceAll(text, home, "<HOME>")
		text = diffLoad.ReplaceAllString(text, "load <LOAD> on")
		return diffIn.ReplaceAllString(text, "(in <LEFT>)")
	}
	return laneDiffOutcome{code, clean(out.String()), clean(errOut.String())}
}

func laneDiffCases() []laneDiffCase {
	var cases []laneDiffCase
	add := func(name, backend string, args ...string) {
		cases = append(cases, laneDiffCase{name: name, args: args, backend: backend})
	}
	add("no-args", "herdr")
	add("help-flag", "herdr", "--help")
	add("help-flag-rex", "rex", "--help")
	add("help-flag-none", "", "--help")
	add("help", "herdr", "help")
	add("help-all", "herdr", "help", "all")
	add("help-all-rex", "rex", "help", "all")
	for _, topic := range TopicsOrder {
		add("help-"+topic, "herdr", "help", topic)
	}
	add("help-bogus", "herdr", "help", "bogus")
	for _, command := range append(append([]string{}, CommandHelpOrder...), "checkpoint", "help") {
		add(command+"-help", "herdr", command, "--help")
	}
	add("start-help-rex", "rex", "start", "--help")
	add("start-help-none", "", "start", "--help")
	add("guard", "rex", "guard")
	add("allow", "herdr", "allow")
	add("unknown", "herdr", "bogus")
	add("status-empty-none", "", "status")
	add("status-empty-json-none", "", "status", "--json")
	add("status-all-none", "", "status", "--all")
	add("quota-list", "", "quota")
	add("quota-list-json", "", "quota", "list", "--json")
	add("quota-bad", "", "quota", "mark")
	add("route-no-table", "", "route")
	add("route-bad-role", "", "route", "nobody")
	add("remote-status", "", "remote", "status")
	add("remote-status-json", "", "remote", "status", "--json")
	add("remote-retired", "", "remote", "version", "--protocol", "6")
	add("remote-bad-op", "", "remote", "bogus")
	add("prune-dry", "", "prune", "--dry-run")
	add("prune-dry-json", "", "prune", "--dry-run", "--json")
	add("prune-negative", "", "prune", "--days", "-1")
	add("prune-nan", "", "prune", "--days", "nan")
	add("start-no-backend", "", "start", "x", "--kind", "claude", "--cwd", "/tmp")
	add("reroute-no-backend", "", "reroute", "x")
	add("start-no-cwd", "herdr", "start", "x", "--kind", "claude")
	add("start-bad-kind", "herdr", "start", "x", "--kind", "gpt", "--cwd", "/tmp")
	add("start-route-and-no-fallback", "herdr", "start", "x", "--role", "writer", "--route", "2", "--no-fallback",
		"--cwd", "/tmp")
	add("close-missing", "", "close")
	add("close-bad-timeout", "", "close", "x", "--timeout-min", "0")
	add("close-unrecorded", "", "close", "nolane")
	add("watch-no-thread", "", "watch", "x")
	add("watch-bad-name", "", "watch", "Bad!", "--foreground")
	add("watch-bad-timeout", "", "watch", "x", "--timeout-min", "-2")
	add("watch-thread-and-foreground", "", "watch", "x", "--thread", "t", "--foreground")
	add("checkpoint-none", "", "checkpoint")
	add("checkpoint-both", "", "checkpoint", "hi", "--file", "/nonexistent")
	add("checkpoint-missing-file", "", "checkpoint", "--file", "/nonexistent/x")
	add("checkpoint-blank", "", "checkpoint", "   ")
	add("brief-no-role", "", "brief", "x", "--task", "/nonexistent")
	add("brief-no-task", "", "brief", "x", "--read-only")
	add("brief-both-roles", "", "brief", "x", "--task", "/t", "--read-only", "--writes", "a")
	add("brief-relative-result", "", "brief", "x", "--task", "/t", "--read-only", "--result", "r.md")
	add("read-bad-lines", "", "read", "x", "--lines", "0")
	add("result-bad-lines", "", "result", "x", "--lines", "-1")
	add("wait-bad-timeout", "", "wait", "x", "--timeout-min", "0")
	add("send-bad-timeout", "", "send", "x", "hi", "--timeout-min", "0")
	add("forwarded-no-interface", "", "forwarded")
	add("read-int", "", "read", "x", "--lines", "abc")
	return cases
}

func TestDifferentialAgainstThePythonEngine(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not on PATH")
	}
	lib := gokit.RepoPath(t, "tools/mux/lib/mux_lane/cli.py")
	lib = filepath.Dir(filepath.Dir(lib))
	if _, err := os.Stat(filepath.Join(lib, "mux_dispatch", "core.py")); err != nil {
		t.Skip("the Python mux package is absent")
	}
	identical := 0
	cases := append(laneDiffCases(), stateDiffCases()...)
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			args := pyjson.Dump(stringsAny(test.args))
			run := func(goSide bool) laneDiffOutcome {
				environ := gokit.Env(t, "PATH="+gokit.SystemPath(), "DIFF_ARGS="+args, "DIFF_BACKEND="+test.backend,
					testChildEnv+"=1", backendEnv+"="+test.backend, "COLUMNS=120")
				environ = append(environ, test.env...)
				home, _ := gokit.Lookup(environ, "HOME")
				if test.setup != nil {
					test.setup(t, home)
				}
				if goSide {
					return runDiff(t, append([]string{installLane(t, filepath.Join(home, "bin"))}, test.args...), environ, home)
				}
				return runDiff(t, []string{python, "-I", "-c", laneDriver, lib}, environ, home)
			}
			want, got := run(false), run(true)
			if want != got {
				t.Errorf("python:\n%+v\ngo:\n%+v", want, got)
				return
			}
			identical++
			if os.Getenv("LANE_DIFF_SHOW") != "" {
				t.Logf("%+v", got)
			}
		})
	}
	t.Logf("%d of %d invocations identical", identical, len(cases))
}

func mustTime(t *testing.T, text string) time.Time {
	t.Helper()
	stamp, err := time.Parse(time.RFC3339, text)
	if err != nil {
		t.Fatal(err)
	}
	return stamp
}
