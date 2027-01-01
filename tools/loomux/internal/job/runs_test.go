package job

// tools/mux/tests/tools/test_mux_job_generic.py, end to end: the CLI in this process (Core.Main) over the running
// fake (internal/fakes: state in one file), whose panes run the runner (this test binary in its "runner" mode: loomux-job
// over the same fake) in their own session, as a multiplexer runs a window's command.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
	"golang.org/x/sys/unix"
)

const (
	runningDoc = "loomux-job over the running fake.\n\nIts tests."
	fakeShell  = "#!/bin/sh\necho 'fake shell idle'\nexec sleep 600\n"
	fakeCodex  = "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$FAKE_CODEX_OUT.tmp\" && mv \"$FAKE_CODEX_OUT.tmp\" \"$FAKE_CODEX_OUT\"\n"
	hour       = 3600.0
)

type done struct {
	code           int
	stdout, stderr string
}

type runs struct {
	t        *testing.T
	home     string
	cwd      string
	bin      string
	provider *fakes.Provider
	caller   string
	jobs     *Core
	dir      string
	self     string
}

func newRuns(t *testing.T, capabilities ...shared.Capability) *runs {
	root := home(t)
	r := &runs{t: t, home: root, cwd: filepath.Join(root, "project dir"), bin: filepath.Join(root, "bin")}
	os.Mkdir(r.cwd, 0o755)
	os.Mkdir(r.bin, 0o755)
	os.WriteFile(filepath.Join(r.bin, "fake-shell"), []byte(fakeShell), 0o755)
	os.WriteFile(filepath.Join(r.bin, "codex"), []byte(fakeCodex), 0o755)
	os.Unsetenv("LOOMUX_JOB_STOP_RECORD_S")
	os.Unsetenv("LOOMUX_JOB_AUTO_PRUNE")
	t.Setenv("LOOMUX_JOB_POLL_S", "0.05")
	t.Setenv("LOOMUX_JOB_STOP_S", "0.5")
	t.Setenv("SHELL", filepath.Join(r.bin, "fake-shell"))
	t.Setenv("PATH", r.bin+":"+os.Getenv("PATH"))
	t.Setenv("FAKE_CODEX_OUT", filepath.Join(root, "codex.out"))
	state := filepath.Join(root, "fake/provider.json")
	t.Setenv("FAKE_RUNNING_STATE", state)
	t.Setenv(childMode, "")
	os.Mkdir(filepath.Join(root, "fake"), 0o755)
	r.provider = fakes.Running(state, "", true, capabilities...)
	r.provider.Refresh()
	r.provider.AddWorkspace("ws2", "other")
	r.provider.Refresh()
	r.caller = r.provider.AddPane("caller", "")
	r.provider.Own = r.caller
	t.Setenv("FAKE_PANE_ID", r.caller)
	self, _ := os.Executable()
	r.self = self
	r.jobs = New(r.provider, runningDoc, []string{self})
	r.dir = filepath.Join(root, "state/loomux-job/fake")
	// The panes run this binary as the runner (childMode=runner), with the environment the test set.
	t.Setenv(childMode, "runner")
	t.Cleanup(r.cleanup)
	return r
}

// cli is loomux-job in this process (env: what the call adds; "" unsets).
func (r *runs) cli(args []string, env ...string) done {
	restore := map[string]*string{}
	for _, pair := range env {
		key, value, _ := strings.Cut(pair, "=")
		if old, ok := os.LookupEnv(key); ok {
			restore[key] = &old
		} else {
			restore[key] = nil
		}
		if value == "" {
			os.Unsetenv(key)
		} else {
			os.Setenv(key, value)
		}
	}
	defer func() {
		for key, value := range restore {
			if value == nil {
				os.Unsetenv(key)
			} else {
				os.Setenv(key, *value)
			}
		}
	}()
	saved := r.provider.Own
	r.provider.Own = os.Getenv("FAKE_PANE_ID")
	defer func() { r.provider.Own = saved }()
	var out, errs bytes.Buffer
	r.jobs.Stdout, r.jobs.Stderr = &out, &errs
	code := r.jobs.Main(args)
	return done{code, out.String(), errs.String()}
}

// process is loomux-job as its own process (this binary in its runner mode).
func (r *runs) process(args []string, timeout time.Duration, env ...string) done {
	command := exec.Command(r.self, args...)
	command.Env = gokit.With(os.Environ(), env...)
	var out, errs bytes.Buffer
	command.Stdout, command.Stderr = &out, &errs
	command.Start()
	finished := make(chan struct{})
	go func() { command.Wait(); close(finished) }()
	select {
	case <-finished:
	case <-time.After(timeout):
		command.Process.Kill()
		<-finished
	}
	return done{command.ProcessState.ExitCode(), out.String(), errs.String()}
}

func (r *runs) runJob(name string, command []string, extra []string, env ...string) done {
	r.t.Helper()
	args := append(append([]string{"run", name, "--cwd", r.cwd}, extra...), "--")
	result := r.cli(append(args, command...), env...)
	if result.code != 0 {
		r.t.Fatalf("run %s: %d %s%s", name, result.code, result.stdout, result.stderr)
	}
	return result
}

func (r *runs) wait(names ...string) string { return r.jobs.WaitFor(names, 1) + "\n" }

func (r *runs) files(name, suffix string) string { return filepath.Join(r.dir, name+suffix) }

func (r *runs) record(name string) *jsonvalue.Object { return shared.ReadJSON(r.files(name, ".json")) }

func (r *runs) read(name, suffix string) string {
	data, _ := os.ReadFile(r.files(name, suffix))
	return string(data)
}

func (r *runs) names() []string { return r.jobs.Store.AllNames() }

func (r *runs) calls(name string) [][]any { return r.provider.Refresh().CallsNamed(name) }

func (r *runs) output(pane string) string { return string(r.provider.Output(pane)) }

func (r *runs) isOpen(pane string) bool { return r.provider.Has(pane) }

func (r *runs) waitFor(what string, check func() bool) {
	r.t.Helper()
	if !fakes.WaitFor(10*time.Second, check) {
		r.t.Fatalf("timed out waiting for %s", what)
	}
}

func (r *runs) started(name string) int {
	r.t.Helper()
	pgid := 0
	r.waitFor(name+"'s process group", func() bool {
		value, ok := jsonvalue.Int(r.record(name).Value("job_pgid"))
		pgid = int(value)
		return ok && value > 0
	})
	return pgid
}

func (r *runs) states(pane string) []string {
	var out []string
	for _, row := range r.provider.Refresh().Sidebar {
		if row.Pane == pane {
			out = append(out, row.State)
		}
	}
	return out
}

func (r *runs) openLane(lane, generation string) string {
	directory := filepath.Join(r.home, "state/lane", lane, ".meta")
	os.MkdirAll(directory, 0o755)
	path := filepath.Join(directory, "lane.json")
	os.WriteFile(path, []byte(fmt.Sprintf(`{"lane": %q, "generation": %q, "pane_id": "ws1:lane"}`, lane,
		generation)), 0o644)
	return path
}

// fabricate writes a finished job's record (and a log of logBytes) by hand, age seconds after its end.
func (r *runs) fabricate(name, state string, age float64, fields ...any) *jsonvalue.Object {
	os.MkdirAll(r.dir, 0o700)
	ended := Now() - age
	exit := int64(1)
	if state == "done" {
		exit = 0
	}
	data := jsonvalue.NewObject("backend", "fake", "name", name, "token", "t-"+name, "state", state, "summary", "sh",
		"created_at", ended-5, "started_at", ended-5, "ended_at", ended, "exit_code", exit, "cwd", r.cwd,
		"command", []any{"true"}, "keep_open", false, "notify", false)
	apply(data, fields...)
	logBytes := int64(10)
	if value, ok := jsonvalue.Int(data.Pop("log_bytes")); ok {
		logBytes = value
	}
	os.WriteFile(r.files(name, ".json"), []byte(jsonvalue.Dump(data)), 0o644)
	os.WriteFile(r.files(name, ".log"), bytes.Repeat([]byte("x"), int(logBytes)), 0o644)
	return data
}

// cleanup ends every process the test started before its temporary directory is removed: the panes first (a runner
// writes the fake's state and the records), then the job groups the records, now settled, name.
func (r *runs) cleanup() {
	left := r.provider.Cleanup()
	var groups []int
	for _, name := range r.names() {
		if pgid, ok := jsonvalue.Int(r.record(name).Value("job_pgid")); ok && pgid > 0 {
			groups = append(groups, int(pgid))
		}
	}
	if left = append(left, fakes.KillGroups(groups...)...); len(left) > 0 {
		r.t.Errorf("process groups still running after the cleanup: %v", left)
	}
}

func alive(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	out, _ := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	state := strings.TrimSpace(string(out))
	return state != "" && !strings.HasPrefix(state, "Z")
}

func childrenOf(pid int) []int {
	out, _ := exec.Command("ps", "-A", "-o", "pid=", "-o", "ppid=").Output()
	var found []int
	for _, row := range strings.Split(string(out), "\n") {
		fields := strings.Fields(row)
		if len(fields) == 2 {
			child, _ := strconv.Atoi(fields[0])
			parent, _ := strconv.Atoi(fields[1])
			if parent == pid {
				found = append(found, child)
			}
		}
	}
	return found
}

// stubbornGroup is a process ignoring SIGTERM and SIGHUP in its own process group: its PID.
func stubbornGroup(t *testing.T) int {
	command := exec.Command("sh", "-c", `trap "" TERM HUP; exec sleep 600`)
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	go command.Wait()
	time.Sleep(500 * time.Millisecond)
	return command.Process.Pid
}

func mode(path string) os.FileMode {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Mode().Perm()
}

func match(t *testing.T, pattern, text string) {
	t.Helper()
	if !regexp.MustCompile(pattern).MatchString(text) {
		t.Fatalf("%q does not match %q", text, pattern)
	}
}

func quote(path string) string { return shared.Quote(path) }

// test_a_job_records_its_result_and_its_runner_closes_its_pane
func TestAJobRecordsItsResultAndItsRunnerClosesItsPane(t *testing.T) {
	r := newRuns(t)
	started := r.runJob("build", []string{"sh", "-c", "echo compiling; echo 'secret=hunter2' >&2; echo ok"}, nil)
	log, result := r.files("build", ".log"), r.files("build", ".result")
	record := r.record("build")
	pane, token := record.Str("pane_id"), record.Str("token")
	contains(t, started.stdout, fmt.Sprintf("started job build: sh in pane job-build (%s, workspace ws1)", pane))
	contains(t, started.stdout, fmt.Sprintf("log: %s\nresult: %s\n", log, result))
	launched := r.provider.Refresh().Launched
	want(t, len(launched), 1)
	want(t, launched[0].Argv, []string{r.self, "runner", "build", "--token", token})
	want(t, []string{launched[0].Env["XDG_STATE_HOME"], launched[0].Env["LOOMUX_JOB_POLL_S"],
		launched[0].Env["LOOMUX_JOB_CLOSE_DELAY_S"]}, []string{filepath.Join(r.home, "state"), "0.05", "0"})
	encoded, _ := json.Marshal(launched[0])
	if strings.Contains(string(encoded), "hunter2") {
		t.Fatal("the command reached the launch")
	}
	want(t, jsonvalue.Strings(record.Value("command")), []string{"sh", "-c",
		"echo compiling; echo 'secret=hunter2' >&2; echo ok"})
	waited := r.wait("build")
	text := r.read("build", ".result")
	want(t, strings.TrimRight(waited, "\n"), strings.TrimRight(text, "\n"))
	match(t, `^loomux-job build: exit 0 after \d+\.\d s \(sh\)\n`, text)
	contains(t, text, "last 3 lines of output:\n  compiling\n  secret=hunter2\n  ok\nRESULT: done\n")
	want(t, r.read("build", ".log"), "compiling\nsecret=hunter2\nok\n")
	want(t, mode(r.dir), os.FileMode(0o700))
	for _, path := range []string{log, result, r.files("build", ".json")} {
		want(t, mode(path), os.FileMode(0o600))
	}
	record = r.record("build")
	want(t, []any{record.Value("state"), fmt.Sprint(record.Value("exit_code")), record.Value("pane_id")}, []any{"done", "0", pane})
	r.waitFor("the pane to close", func() bool { return !r.isOpen(pane) })
	closes := r.calls("close_pane")
	want(t, len(closes), 1)
	want(t, closes[0][1], pane)
	var sidebar []fakes.Report
	for _, row := range r.provider.Sidebar {
		if row.Pane == pane {
			sidebar = append(sidebar, row)
		}
	}
	want(t, []string{sidebar[0].State, sidebar[1].State}, []string{"working", "done"})
	if !strings.HasPrefix(sidebar[0].Title, "job-build: sh running since") ||
		!strings.HasPrefix(sidebar[1].Title, "job-build: sh finished at") {
		t.Fatalf("titles %+v", sidebar)
	}
	for _, row := range sidebar {
		if strings.Contains(row.Text+row.Title, "hunter2") || !strings.HasPrefix(row.Text, "build: sh ") {
			t.Fatalf("report %+v", row)
		}
	}
	want(t, len(r.calls("events")), 0)
	listing := r.cli([]string{"status"})
	match(t, `^build\tdone \(exit 0, \d+\.\d s\)\tsh\tpane closed\towner `+regexp.QuoteMeta(r.caller)+
		`\tlog: loomux-job log build\n$`, listing.stdout)
	want(t, []any{record.Value("owner_pane"), record.Has("owner_lane")}, []any{r.caller, false})
	var rows struct{ Jobs []map[string]any }
	json.Unmarshal([]byte(r.cli([]string{"status", "build", "--json"}).stdout), &rows)
	want(t, []any{rows.Jobs[0]["state"], rows.Jobs[0]["window_open"], rows.Jobs[0]["result"], rows.Jobs[0]["pane_id"]},
		[]any{"done", false, result, pane})
}

// test_a_failed_job_reports_then_closes_its_pane
func TestAFailedJobReportsThenClosesItsPane(t *testing.T) {
	for _, status := range []bool{true, false} {
		t.Run(map[bool]string{true: "program-status", false: "without"}[status], func(t *testing.T) {
			var capabilities []shared.Capability
			var extra []string
			if status {
				capabilities, extra = []shared.Capability{shared.ProgramStatus}, []string{"--notify"}
			}
			r := newRuns(t, capabilities...)
			r.runJob("tests", []string{"sh", "-c", "echo 'FAILED 2 tests'; exit 3"}, extra)
			pane := r.record("tests").Str("pane_id")
			waited := r.wait("tests")
			contains(t, waited, "loomux-job tests: exit 3 after")
			if !strings.HasSuffix(waited, "  FAILED 2 tests\nRESULT: BLOCKED exit 3\n") {
				t.Fatal(waited)
			}
			r.waitFor("the failed job's pane to close", func() bool { return !r.isOpen(pane) })
			calls := r.provider.Refresh().Calls
			index := func(items ...any) int {
				for at, call := range calls {
					if fmt.Sprintf("%v", call) == fmt.Sprintf("%v", items) {
						return at
					}
				}
				return -1
			}
			closed := index("close_pane", pane)
			if closed < 0 || index("sidebar_status", "error") > closed || index("notify", "Job tests failed") > closed ||
				index("notify", "Job tests failed") < 0 {
				t.Fatalf("order: %v", calls)
			}
			want(t, r.states(pane), []string{"working", "error"})
			want(t, len(r.provider.Notices), 1)
			notice := r.provider.Notices[0]
			want(t, []string{notice.Title, notice.Sound}, []string{"Job tests failed", "request"})
			out := r.output(pane)
			contains(t, out, "closing this pane (the log and result stay: loomux-job log tests)")
			if strings.Contains(out, "fake shell idle") {
				t.Fatal("a shell ran")
			}
			match(t, `^tests\tfailed \(exit 3, .*\)\tsh\tpane closed\t`, r.cli([]string{"status", "tests"}).stdout)
			cleaned := r.cli([]string{"clean"})
			want(t, cleaned.code, 0)
			want(t, cleaned.stdout, "tests: failed; no pane; removed tests.log, tests.result, tests.json\n")
			want(t, r.cli([]string{"status"}).stdout, "")
		})
	}
}

// test_keep_open_keeps_a_failed_pane_until_clean
func TestKeepOpenKeepsAFailedPaneUntilClean(t *testing.T) {
	r := newRuns(t)
	r.runJob("tests", []string{"sh", "-c", "exit 3"}, []string{"--keep-open"})
	pane := r.record("tests").Str("pane_id")
	contains(t, r.wait("tests"), "RESULT: BLOCKED exit 3")
	r.waitFor("the login shell", func() bool { return strings.Contains(r.output(pane), "fake shell idle") })
	if !r.isOpen(pane) || len(r.calls("close_pane")) != 0 {
		t.Fatal("the pane closed")
	}
	contains(t, r.output(pane), "this pane stays open (--keep-open; close it: loomux-job clean tests)")
	match(t, `^tests\tfailed \(exit 3, .*\)\tsh\tpane open\t`, r.cli([]string{"status", "tests"}).stdout)
	want(t, r.cli([]string{"clean", "tests"}).stdout,
		"tests: failed; pane closed; removed tests.log, tests.result, tests.json\n")
	if r.isOpen(pane) {
		t.Fatal("still open")
	}
}

// test_keep_open_and_clean_keep_files
func TestKeepOpenAndCleanKeepFiles(t *testing.T) {
	r := newRuns(t)
	r.runJob("docs", []string{"true"}, []string{"--keep-open"})
	pane := r.record("docs").Str("pane_id")
	r.wait("docs")
	r.waitFor("the login shell", func() bool { return strings.Contains(r.output(pane), "fake shell idle") })
	want(t, r.cli([]string{"clean", "docs", "--keep-files"}).stdout, "docs: done; pane closed; files kept\n")
	if _, err := os.Stat(r.files("docs", ".result")); err != nil {
		t.Fatal(err)
	}
}

// test_a_running_job_is_refused_and_a_finished_one_replaced
func TestARunningJobIsRefusedAndAFinishedOneReplaced(t *testing.T) {
	r := newRuns(t)
	gate := filepath.Join(r.home, "gate")
	r.runJob("api", []string{"sh", "-c", fmt.Sprintf("until [ -e %s ]; do sleep 0.05; done; exit 1", quote(gate))},
		[]string{"--keep-open"})
	first := r.record("api").Str("pane_id")
	again := r.cli([]string{"run", "api", "--", "true"})
	want(t, again.code, 1)
	contains(t, again.stderr, "api is still")
	contains(t, again.stderr, "loomux-job stop api")
	os.WriteFile(gate, nil, 0o644)
	r.wait("api")
	r.waitFor("the login shell", func() bool { return strings.Contains(r.output(first), "fake shell idle") })
	replaced := r.runJob("api", []string{"sh", "-c", "echo second"}, nil)
	contains(t, replaced.stdout, "(closed the pane of its previous run, failed)")
	if r.isOpen(first) {
		t.Fatal("the previous pane is open")
	}
	contains(t, r.wait("api"), "  second\nRESULT: done")
}

// test_the_runner_takes_its_command_from_the_record
func TestTheRunnerTakesItsCommandFromTheRecord(t *testing.T) {
	r := newRuns(t)
	r.runJob("argv", []string{"sh", "-c", `printf '%s|' "$@"`, "argv0", "a b", "$HOME", "*"}, nil)
	r.wait("argv")
	want(t, r.read("argv", ".log"), "a b|$HOME|*|")
}

// test_wait_on_several_reports_the_first_and_the_rest
func TestWaitOnSeveralReportsTheFirstAndTheRest(t *testing.T) {
	r := newRuns(t)
	gate := filepath.Join(r.home, "gate")
	r.runJob("fast", []string{"sh", "-c", "echo quick"}, nil)
	r.runJob("slow", []string{"sh", "-c", fmt.Sprintf("until [ -e %s ]; do sleep 0.05; done", quote(gate))}, nil)
	waited := r.wait("fast", "slow")
	contains(t, waited, "loomux-job fast: exit 0")
	if !strings.HasSuffix(waited, "Still running: slow; wait on them: loomux-job wait slow\n") {
		t.Fatal(waited)
	}
	contains(t, r.jobs.WaitFor([]string{"slow"}, 0.005), "loomux-job wait: slow still running after 0.005 min.")
	os.WriteFile(gate, nil, 0o644)
	contains(t, r.wait("slow"), "loomux-job slow: exit 0")
}

// test_a_wait_watches_the_records_with_no_child_and_wakes_at_once
func TestAWaitWatchesTheRecordsWithNoChildAndWakesAtOnce(t *testing.T) {
	for _, poll := range []string{"native", "stat-poll"} {
		t.Run(poll, func(t *testing.T) {
			r := newRuns(t)
			gate := filepath.Join(r.home, "gate")
			r.runJob("ev", []string{"sh", "-c", fmt.Sprintf("until [ -e %s ]; do sleep 0.05; done", quote(gate))},
				[]string{"--keep-open"})
			extra := []string{"LOOMUX_JOB_POLL_S=30"}
			if poll == "stat-poll" {
				extra = append(extra, "LOOMUX_JOB_WAIT_STAT_POLL=1")
			}
			for _, round := range []string{"the end", "a rewrite"} {
				waiter := exec.Command(r.self, "wait", "ev", "--foreground")
				waiter.Env = gokit.With(os.Environ(), extra...)
				var out, errs bytes.Buffer
				waiter.Stdout, waiter.Stderr = &out, &errs
				waiter.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
				waiter.Start()
				time.Sleep(800 * time.Millisecond)
				if kids := childrenOf(waiter.Process.Pid); len(kids) > 0 {
					syscall.Kill(-waiter.Process.Pid, syscall.SIGKILL)
					t.Fatalf("loomux-job wait spawned %v", kids)
				}
				began := time.Now()
				if round == "the end" {
					os.WriteFile(gate, nil, 0o644)
				} else {
					data, _ := os.ReadFile(r.files("ev", ".json"))
					os.WriteFile(r.files("ev", ".json"), data, 0o600)
				}
				finished := make(chan error, 1)
				go func() { finished <- waiter.Wait() }()
				select {
				case err := <-finished:
					if err != nil {
						t.Fatalf("%v: %s", err, errs.String())
					}
				case <-time.After(20 * time.Second):
					syscall.Kill(-waiter.Process.Pid, syscall.SIGKILL)
					t.Fatal("the wait did not end")
				}
				if time.Since(began) >= 3*time.Second {
					t.Fatalf("%s: woken by the backstop", round)
				}
				contains(t, out.String(), "loomux-job ev: exit 0")
			}
			want(t, len(r.calls("events")), 0)
		})
	}
}

// test_wait_modes_the_async_refusal_and_a_codex_thread
func TestWaitModesTheAsyncRefusalAndACodexThread(t *testing.T) {
	r := newRuns(t)
	r.runJob("unit", []string{"true"}, nil)
	r.wait("unit")
	missing := r.process([]string{"wait", "unit"}, time.Minute, "CLAUDE_CODE_SESSION_ID=", "CODEX_THREAD_ID=")
	want(t, missing.code, 2)
	contains(t, missing.stderr, "no Codex thread")
	implied := r.process([]string{"wait", "unit", "--timeout-min", "1"}, time.Minute, "CLAUDE_CODE_SESSION_ID=s1")
	want(t, implied.code, 0)
	contains(t, implied.stdout, "RESULT: done")
	for _, test := range []struct {
		env     []string
		skipped bool
	}{{nil, false}, {[]string{"LANE_ASYNC_OK=1"}, true}, {[]string{"LANE_ASYNC_OK=0"}, false}} {
		command := exec.Command("sh", "-c", quote(r.self)+" wait unit --foreground & wait")
		command.Env = gokit.With(os.Environ(), test.env...)
		var out, errs bytes.Buffer
		command.Stdout, command.Stderr = &out, &errs
		command.Run()
		if test.skipped {
			contains(t, out.String(), "RESULT: done")
			if strings.Contains(errs.String(), "refused") {
				t.Fatal(errs.String())
			}
		} else {
			contains(t, errs.String(), "refused: this runs as `... &`")
			contains(t, errs.String(), "LANE_ASYNC_OK=1 skips this check")
			if strings.Contains(out.String(), "RESULT") {
				t.Fatal(out.String())
			}
		}
	}
	unknown := r.process([]string{"wait", "nope", "--foreground"}, time.Minute)
	want(t, unknown.code, 1)
	contains(t, unknown.stderr, "no job named nope")
	armed := r.process([]string{"wait", "unit", "--thread", "thread-9"}, time.Minute)
	want(t, armed.code, 0)
	contains(t, armed.stdout, "armed: loomux-job wait unit wakes Codex thread thread-9")
	out := filepath.Join(r.home, "codex.out")
	r.waitFor("codex queue", func() bool { _, err := os.Stat(out); return err == nil })
	data, _ := os.ReadFile(out)
	want(t, strings.Split(string(data), "\n")[:4], []string{"queue", "--thread", "thread-9", "--message"})
	contains(t, string(data), "RESULT: done")
}

// test_a_foreground_wait_ends_cleanly_on_a_signal_and_leaves_the_job
func TestAForegroundWaitEndsCleanlyOnASignalAndLeavesTheJob(t *testing.T) {
	for _, signum := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP} {
		t.Run(signalNames[signum], func(t *testing.T) {
			r := newRuns(t)
			r.runJob("long", []string{"sleep", "600"}, nil)
			r.started("long")
			waiter := exec.Command(r.self, "wait", "long", "--foreground")
			waiter.Env = gokit.With(os.Environ(), "LOOMUX_JOB_POLL_S=30")
			var out, errs bytes.Buffer
			waiter.Stdout, waiter.Stderr = &out, &errs
			waiter.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			waiter.Start()
			// Its handlers are set before it waits: a status line would come first otherwise.
			time.Sleep(time.Second)
			syscall.Kill(waiter.Process.Pid, signum)
			finished := make(chan error, 1)
			go func() { finished <- waiter.Wait() }()
			select {
			case err := <-finished:
				if err != nil {
					t.Fatalf("%v: %s", err, errs.String())
				}
			case <-time.After(20 * time.Second):
				syscall.Kill(-waiter.Process.Pid, syscall.SIGKILL)
				t.Fatal("the wait did not end")
			}
			contains(t, out.String(), fmt.Sprintf("stopped by %s; the jobs were not touched", signalNames[signum]))
			want(t, r.record("long").Value("state"), "running")
			want(t, len(r.calls("events")), 0)
		})
	}
}

// test_with_program_status_notify_tells_the_end_and_a_stop_stays_quiet
func TestWithProgramStatusNotifyTellsTheEndAndAStopStaysQuiet(t *testing.T) {
	r := newRuns(t, shared.ProgramStatus)
	r.runJob("oknote", []string{"sh", "-c", "echo 'secret=hunter2'; echo done"}, []string{"--notify"})
	ok := r.record("oknote").Str("pane_id")
	r.wait("oknote")
	r.waitFor("oknote's pane to close", func() bool { return !r.isOpen(ok) })
	want(t, r.states(ok), []string{"working", "done"})
	r.runJob("failnote", []string{"sh", "-c", "echo 'secret=hunter2'; exit 4"}, []string{"--notify"})
	failing := r.record("failnote").Str("pane_id")
	r.wait("failnote")
	r.waitFor("failnote's pane to close", func() bool { return !r.isOpen(failing) })
	want(t, r.states(failing), []string{"working", "error"})
	notices := r.provider.Refresh().Notices
	want(t, len(notices), 2)
	want(t, []string{notices[0].Title, notices[1].Title}, []string{"Job oknote done", "Job failnote failed"})
	contains(t, notices[0].Body, "oknote: sh finished at")
	contains(t, notices[1].Body, "failnote: sh failed at")
	contains(t, notices[1].Body, "exit 4")
	if strings.Contains(notices[0].Body+notices[1].Body, "hunter2") {
		t.Fatal("a secret in a notice")
	}
	if _, err := os.Stat(filepath.Join(r.home, "state/lane/notices.jsonl")); err == nil {
		t.Fatal("spooled")
	}
	r.runJob("stopnote", []string{"sleep", "600"}, []string{"--notify"})
	stopped := r.record("stopnote").Str("pane_id")
	r.started("stopnote")
	want(t, r.cli([]string{"stop", "stopnote"}).code, 0)
	want(t, r.states(stopped), []string{"working", "clear"})
	want(t, len(r.provider.Refresh().Notices), 2)
}

// test_stop_reads_the_record_first_with_no_provider_call_when_already_finished
func TestStopReadsTheRecordFirstWithNoProviderCallWhenAlreadyFinished(t *testing.T) {
	r := newRuns(t)
	os.MkdirAll(r.dir, 0o700)
	for _, test := range []struct {
		name  string
		extra []any
	}{
		{"already-done", []any{"state", "done", "exit_code", int64(0), "pane_id", "ws1:p91"}},
		{"already-stopped", []any{"state", "stopped", "exit_code", int64(143), "stopped_at", Now() - 5,
			"pane_id", "ws1:p92"}},
		{"stopped-at-mark", []any{"state", "running", "stopped_at", Now() - 5, "pane_id", "ws1:p93"}},
		{"dead-runner", []any{"state", "running", "runner_pid", int64(9999999), "pane_id", "ws1:p94"}},
	} {
		record := jsonvalue.NewObject("backend", "fake", "name", test.name, "token", "deadbeef", "workspace_id", "ws1",
			"cwd", r.cwd, "command", []any{"true"}, "summary", "true", "keep_open", false, "created_at", Now()-10)
		apply(record, test.extra...)
		if test.name == "stopped-at-mark" {
			record.Set("runner_pid", nil)
		}
		os.WriteFile(r.files(test.name, ".json"), []byte(jsonvalue.Dump(record)), 0o600)
		before := len(r.provider.Refresh().Calls)
		result := r.cli([]string{"stop", test.name})
		want(t, result.code, 0)
		contains(t, result.stdout, "already ")
		if after := len(r.provider.Refresh().Calls); after != before {
			t.Fatalf("stop %s called the provider", test.name)
		}
	}
}

// test_stop_kills_the_process_group_and_closes_the_pane
func TestStopKillsTheProcessGroupAndClosesThePane(t *testing.T) {
	r := newRuns(t)
	marker := filepath.Join(r.home, "child.pid")
	r.runJob("server", []string{"sh", "-c", fmt.Sprintf("sleep 600 & echo $! > %s; exec sleep 600", quote(marker))}, nil)
	pane := r.record("server").Str("pane_id")
	r.waitFor("the job to start", func() bool { data, _ := os.ReadFile(marker); return strings.TrimSpace(string(data)) != "" })
	r.started("server")
	data, _ := os.ReadFile(marker)
	grandchild, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	match(t, `^server\trunning \(.*\)\tsh\tpane open\towner `+regexp.QuoteMeta(r.caller)+`\twait: `,
		r.cli([]string{"status", "server"}).stdout)
	stopped := r.cli([]string{"stop", "server"})
	want(t, stopped.code, 0)
	match(t, `^server: stopped \(exit 143\); pane closed; log `, stopped.stdout)
	record := r.record("server")
	want(t, []string{record.Str("state"), fmt.Sprint(record.Value("exit_code"))}, []string{"stopped", "143"})
	if !strings.HasSuffix(r.read("server", ".result"), "RESULT: BLOCKED exit 143\n") {
		t.Fatal(r.read("server", ".result"))
	}
	r.waitFor("the background child to die with its group", func() bool { return !alive(grandchild) })
	if r.isOpen(pane) {
		t.Fatal("still open")
	}
	want(t, r.states(pane), []string{"working", "clear"})
	want(t, len(r.provider.Notices), 0)
	contains(t, r.cli([]string{"stop", "server"}).stdout, "already stopped")
}

// test_a_job_that_ends_on_its_own_during_a_stop_keeps_its_own_exit_code
func TestAJobThatEndsOnItsOwnDuringAStopKeepsItsOwnExitCode(t *testing.T) {
	r := newRuns(t)
	marker := filepath.Join(r.home, "child.pid")
	r.runJob("server", []string{"sh", "-c", fmt.Sprintf("sleep 600 & echo $! > %s; wait", quote(marker))}, nil)
	r.waitFor("the job to start", func() bool { data, _ := os.ReadFile(marker); return strings.TrimSpace(string(data)) != "" })
	pgid := r.started("server")
	runner, _ := jsonvalue.Int(r.record("server").Value("runner_pid"))
	syscall.Kill(int(runner), syscall.SIGSTOP)
	resumed := make(chan bool, 1)
	data, _ := os.ReadFile(marker)
	background, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	syscall.Kill(background, syscall.SIGKILL)
	r.waitFor("the job's own command to exit", func() bool { return !alive(pgid) })
	go func() {
		defer syscall.Kill(int(runner), syscall.SIGCONT)
		deadline := time.Now().Add(time.Minute)
		for time.Now().Before(deadline) && !r.record("server").Truthy("stopping_at") {
			time.Sleep(50 * time.Millisecond)
		}
		resumed <- true
	}()
	stopped := r.cli([]string{"stop", "server"})
	syscall.Kill(int(runner), syscall.SIGCONT)
	if !<-resumed {
		t.Fatal("not resumed")
	}
	want(t, stopped.code, 0)
	match(t, `^server: stopped \(exit 0\); pane closed; log `, stopped.stdout)
	record := r.record("server")
	want(t, []string{record.Str("state"), fmt.Sprint(record.Value("exit_code"))}, []string{"stopped", "0"})
	if !strings.HasSuffix(r.read("server", ".result"), "RESULT: BLOCKED stopped (exit 0)\n") {
		t.Fatal(r.read("server", ".result"))
	}
}

// test_stop_kills_a_grandchild_that_ignores_sigterm
func TestStopKillsAGrandchildThatIgnoresSIGTERM(t *testing.T) {
	r := newRuns(t)
	marker := filepath.Join(r.home, "gc.pid")
	r.runJob("stubborn", []string{"sh", "-c", fmt.Sprintf(`(trap "" TERM; exec sleep 600) >/dev/null 2>&1 & `+
		`echo $! > %s; wait`, quote(marker))}, nil)
	r.waitFor("the grandchild", func() bool { data, _ := os.ReadFile(marker); return strings.TrimSpace(string(data)) != "" })
	pgid := r.started("stubborn")
	data, _ := os.ReadFile(marker)
	grandchild, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	if group, _ := syscall.Getpgid(grandchild); group != pgid {
		t.Fatalf("grandchild group %d, job group %d", group, pgid)
	}
	time.Sleep(300 * time.Millisecond)
	want(t, r.cli([]string{"stop", "stubborn"}, "LOOMUX_JOB_STOP_S=0.3").code, 0)
	if !fakes.WaitFor(5*time.Second, func() bool { return !alive(grandchild) }) {
		t.Fatal("SIGKILL did not reach the grandchild")
	}
	want(t, r.record("stubborn").Value("state"), "stopped")
}

// #599: a stop ends the job's whole tree, as `lane-heavy go test` grows one: `go test` in the job's group, its test
// binary in a group of its own (a foreground wait's ownGroup), that test's fixture in a session of its own ignoring
// SIGTERM. A signal to the job's group alone left the last two running after "stopped".
func TestStopEndsTheJobsWholeTreeAGroupOrSessionOfItsOwnIncluded(t *testing.T) {
	r := newRuns(t)
	dir := filepath.Join(r.home, "tree")
	os.Mkdir(dir, 0o755)
	r.runJob("tests", []string{"env", childMode + "=tree", r.self, dir}, nil)
	modes := []string{"tree", "regrouped", "detached"}
	pids := map[string]int{}
	r.waitFor("the job's tree", func() bool {
		for _, mode := range modes {
			data, _ := os.ReadFile(filepath.Join(dir, mode+".pid"))
			pid, err := strconv.Atoi(string(data))
			if err != nil {
				return false
			}
			pids[mode] = pid
		}
		return true
	})
	for _, mode := range modes { // ends what this test started and the stop left, never a reused PID
		started := shared.PidStarted(pids[mode])
		t.Cleanup(func() {
			if started != "" && shared.PidStarted(pids[mode]) == started {
				syscall.Kill(pids[mode], syscall.SIGKILL)
			}
		})
	}
	pgid := r.started("tests")
	want(t, pids["tree"], pgid)
	if group, _ := syscall.Getpgid(pids["regrouped"]); group != pids["regrouped"] {
		t.Fatalf("the test binary's group is %d, not its own (%d)", group, pids["regrouped"])
	}
	if session, _ := unix.Getsid(pids["detached"]); session != pids["detached"] {
		t.Fatalf("the fixture's session is %d, not its own (%d)", session, pids["detached"])
	}
	stopped := r.cli([]string{"stop", "tests"})
	want(t, stopped.code, 0)
	match(t, `^tests: stopped \(exit 143\); pane closed; log `, stopped.stdout)
	for _, mode := range modes {
		if !fakes.WaitFor(5*time.Second, func() bool { return !alive(pids[mode]) }) {
			t.Errorf("%s (pid %d) still runs after the stop said %q", mode, pids[mode], stopped.stdout)
		}
	}
	want(t, r.record("tests").Value("state"), "stopped")
}

// test_a_caught_stop_or_hangup_is_never_result_done
func TestACaughtStopOrHangupIsNeverResultDone(t *testing.T) {
	r := newRuns(t)
	r.runJob("graceful", []string{"sh", "-c", "trap 'exit 0' TERM; echo up; while :; do sleep 0.05; done"}, nil)
	graceful := r.record("graceful").Str("pane_id")
	r.waitFor("the job to start", func() bool { return strings.Contains(r.read("graceful", ".log"), "up") })
	want(t, r.cli([]string{"stop", "graceful"}).code, 0)
	record := r.record("graceful")
	want(t, []string{record.Str("state"), fmt.Sprint(record.Value("exit_code"))}, []string{"stopped", "0"})
	if !strings.HasSuffix(r.read("graceful", ".result"), "RESULT: BLOCKED stopped (exit 0)\n") {
		t.Fatal(r.read("graceful", ".result"))
	}
	want(t, r.states(graceful), []string{"working", "clear"})
	r.runJob("hup", []string{"sh", "-c", "trap 'exit 0' HUP; echo up; while :; do sleep 0.05; done"}, nil)
	hup := r.record("hup").Str("pane_id")
	r.waitFor("the job to start", func() bool { return strings.Contains(r.read("hup", ".log"), "up") })
	r.provider.HangUp(hup)
	waited := r.wait("hup")
	if !strings.HasSuffix(waited, "RESULT: BLOCKED gone (exit 0)\n") {
		t.Fatal(waited)
	}
	want(t, r.record("hup").Value("state"), "gone")
	for _, state := range r.states(hup) {
		if state == "done" {
			t.Fatal("reported done")
		}
	}
	for _, notice := range r.provider.Refresh().Notices {
		if notice.Title == "Job hup done" {
			t.Fatal("notified done")
		}
	}
}

// test_stop_escalates_on_a_group_the_runner_names_after_the_stop_read_the_record
func TestStopEscalatesOnAGroupTheRunnerNamesAfterTheStopReadTheRecord(t *testing.T) {
	r := newRuns(t)
	os.MkdirAll(r.dir, 0o700)
	path := r.files("race", ".json")
	os.WriteFile(path, []byte(jsonvalue.Dump(jsonvalue.NewObject("backend", "fake", "name", "race", "token", "abad1dea",
		"cwd", r.cwd, "command", []any{"sh"}, "summary", "sh", "keep_open", false, "state", "running",
		"created_at", Now()-2, "started_at", Now()-1, "runner_pid", int64(os.Getpid())))), 0o600)
	pid := stubbornGroup(t)
	defer syscall.Kill(-pid, syscall.SIGKILL)
	named := make(chan bool, 1)
	go func() {
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			data := shared.ReadJSON(path)
			if data != nil && data.Truthy("stopping_at") {
				data.Set("job_pgid", int64(pid))
				os.WriteFile(path+".tmp", []byte(jsonvalue.Dump(data)), 0o600)
				os.Rename(path+".tmp", path)
				named <- true
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		named <- false
	}()
	stopped := r.cli([]string{"stop", "race"}, "LOOMUX_JOB_STOP_S=0.3")
	if !<-named {
		t.Fatal("never named")
	}
	want(t, stopped.code, 0)
	if !fakes.WaitFor(5*time.Second, func() bool { return !alive(pid) }) {
		t.Fatal("SIGKILL did not reach the late-named group")
	}
	want(t, r.record("race").Value("state"), "stopped")
}

// test_a_stop_before_the_runner_starts_runs_nothing_and_a_late_runner_honors_it
func TestAStopBeforeTheRunnerStartsRunsNothingAndALateRunnerHonorsIt(t *testing.T) {
	r := newRuns(t)
	token := "feedc0de"
	os.MkdirAll(r.dir, 0o700)
	marker := filepath.Join(r.home, "ran")
	record := jsonvalue.NewObject("backend", "fake", "name", "early", "token", token, "cwd", r.cwd,
		"command", []any{"sh", "-c", "touch " + quote(marker)}, "summary", "sh", "keep_open", false,
		"created_at", Now()-2, "state", "starting")
	os.WriteFile(r.files("early", ".json"), []byte(jsonvalue.Dump(record)), 0o600)
	stopped := r.cli([]string{"stop", "early"})
	want(t, stopped.code, 0)
	contains(t, stopped.stdout, "early: stopped (exit 143)")
	var rows struct{ Jobs []map[string]any }
	json.Unmarshal([]byte(r.cli([]string{"status", "early", "--json"}).stdout), &rows)
	want(t, []any{rows.Jobs[0]["state"], rows.Jobs[0]["exit_code"]}, []any{"stopped", float64(143)})
	if rows.Jobs[0]["duration_s"].(float64) < 1.0 {
		t.Fatal(rows.Jobs[0]["duration_s"])
	}
	match(t, `^early\tstopped \(exit 143, \d+\.\d s\)`, r.cli([]string{"status", "early"}).stdout)
	late := r.process([]string{"runner", "early", "--token", token}, time.Minute, "FAKE_PANE_ID=")
	want(t, late.code, 143)
	contains(t, late.stdout, "stopped by loomux-job stop before it started; not running it")
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("it ran")
	}
	after := r.record("early")
	want(t, []string{after.Str("state"), fmt.Sprint(after.Value("exit_code"))}, []string{"stopped", "143"})
	if after.Value("runner_pid") != nil {
		t.Fatal("runner recorded")
	}
	if !strings.HasSuffix(r.read("early", ".result"), "RESULT: BLOCKED exit 143\n") {
		t.Fatal(r.read("early", ".result"))
	}
}

// test_the_job_writes_to_a_terminal_colors_in_the_pane_plain_lines_in_the_log
//
// The script ends in `exec sleep 600`: a shell left waiting on a bare `sleep 600` (macOS's bash 3.2 forks the last
// command; Linux's bash 5 execs it) can outlive its child's SIGTERM by the stop (macOS's killpg signals the newest
// member first) and print "Terminated: 15 sleep 600" after the expected last lines.
func TestTheJobWritesToATerminalColorsInThePanePlainLinesInTheLog(t *testing.T) {
	r := newRuns(t)
	script := `if [ -t 1 ] && [ -t 2 ]; then printf '\033[1;32mgreen\033[0m\n'; else echo 'no tty'; fi; ` +
		`exec 3>&1; set -- $(stty size <&3); echo "size $2 $1"; echo "NO_COLOR=${NO_COLOR:-(unset)}"; ` +
		`echo "pagers $PAGER $GIT_PAGER"; printf 'progress 10%%\rprogress 100%%\n'; echo 'on stderr' >&2; ` +
		`exec sleep 600`
	r.runJob("tty", []string{"sh", "-c", script}, nil, "NO_COLOR=1", "PAGER=less", "GIT_PAGER=less")
	pane := r.record("tty").Str("pane_id")
	r.waitFor("the job's output in its pane", func() bool { return strings.Contains(r.output(pane), "on stderr") })
	raw := r.provider.Output(pane)
	if !bytes.Contains(raw, []byte("\x1b[1;32mgreen\x1b[0m\r\n")) ||
		!bytes.Contains(raw, []byte("progress 10%\rprogress 100%\r\n")) {
		t.Fatalf("raw %q", raw)
	}
	expected := "green\nsize 80 24\nNO_COLOR=1\npagers cat cat\nprogress 100%\non stderr\n"
	r.waitFor("the plain log", func() bool { return r.read("tty", ".log") == expected })
	want(t, r.cli([]string{"log", "tty", "--lines", "2"}).stdout, "progress 100%\non stderr\n")
	want(t, r.cli([]string{"stop", "tty"}).code, 0)
	want(t, r.record("tty").Value("state"), "stopped")
	contains(t, r.read("tty", ".result"), "  progress 100%\n  on stderr\nRESULT: BLOCKED exit 143")
}

// test_a_grandchild_writing_to_stdout_does_not_hold_the_runner
func TestAGrandchildWritingToStdoutDoesNotHoldTheRunner(t *testing.T) {
	r := newRuns(t)
	r.runJob("chatty", []string{"sh", "-c", "(while :; do echo tick; sleep 0.05; done) & echo started; exit 0"}, nil)
	began := time.Now()
	waited := r.wait("chatty")
	if time.Since(began) >= 10*time.Second || !strings.HasSuffix(waited, "RESULT: done\n") {
		t.Fatal(waited)
	}
	pgid, _ := jsonvalue.Int(r.record("chatty").Value("job_pgid"))
	r.waitFor("the grandchild's hangup", func() bool { return !GroupAlive(int(pgid)) })
	want(t, r.record("chatty").Value("state"), "done")
}

// test_a_reused_runner_pid_is_gone_and_stop_never_signals_an_unrelated_group
func TestAReusedRunnerPIDIsGoneAndStopNeverSignalsAnUnrelatedGroup(t *testing.T) {
	r := newRuns(t)
	r.runJob("stale", []string{"sleep", "600"}, nil)
	oldGroup := r.started("stale")
	record := r.record("stale")
	oldRunner, _ := jsonvalue.Int(record.Value("runner_pid"))
	if r.cli([]string{"run", "stale", "--cwd", r.cwd, "--", "true"}).code == 0 {
		t.Fatal("a running job was replaced")
	}
	syscall.Kill(-oldGroup, syscall.SIGKILL)
	syscall.Kill(-int(oldRunner), syscall.SIGKILL)
	syscall.Kill(int(oldRunner), syscall.SIGKILL)
	r.waitFor("old job exit", func() bool { return !alive(int(oldRunner)) && !GroupAlive(oldGroup) })
	unrelated := exec.Command("sleep", "600")
	unrelated.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	unrelated.Start()
	exited := make(chan struct{})
	go func() { unrelated.Wait(); close(exited) }()
	defer syscall.Kill(-unrelated.Process.Pid, syscall.SIGKILL)
	running := func() bool {
		select {
		case <-exited:
			return false
		default:
			return true
		}
	}
	old := Now() - 10*86400
	lstart := regexp.MustCompile(`^[A-Z][a-z]{2} [A-Z][a-z]{2} [ 0-9]\d \d\d:\d\d:\d\d \d{4}$`)
	for _, key := range record.Keys() {
		if text, ok := record.Value(key).(string); ok && lstart.MatchString(strings.TrimSpace(text)) {
			record.Set(key, "Thu Jan  1 00:00:00 1970")
		}
	}
	apply(record, "runner_pid", int64(unrelated.Process.Pid), "job_pgid", int64(unrelated.Process.Pid),
		"started_at", old, "created_at", old, "state", "running")
	os.WriteFile(r.files("stale", ".json"), []byte(jsonvalue.Dump(record)), 0o600)
	status := r.cli([]string{"status", "--json"})
	want(t, status.code, 0)
	var rows struct{ Jobs []map[string]any }
	json.Unmarshal([]byte(status.stdout), &rows)
	want(t, rows.Jobs[0]["state"], "gone")
	want(t, r.cli([]string{"stop", "stale"}).code, 0)
	if !running() {
		t.Fatal("loomux-job stop killed an unrelated process group via a reused PID")
	}
	pruned := r.cli([]string{"prune", "--dry-run"})
	contains(t, pruned.stdout, "stale: gone")
	r.provider.Vanish(record.Str("pane_id"))
	want(t, r.cli([]string{"run", "stale", "--cwd", r.cwd, "--", "true"}).code, 0)
	r.wait("stale")
	if !running() {
		t.Fatal("the unrelated process group died")
	}
}

// test_ctrl_c_reaches_the_job
func TestCtrlCReachesTheJob(t *testing.T) {
	r := newRuns(t)
	r.runJob("hold", []string{"sleep", "600"}, nil)
	syscall.Kill(-r.started("hold"), syscall.SIGINT)
	contains(t, r.wait("hold"), "RESULT: BLOCKED exit 130")
	want(t, r.record("hold").Value("state"), "failed")
}

// test_the_log_rotates_at_its_cap_and_its_tail_reads_the_last_lines
func TestTheLogRotatesAtItsCapAndItsTailReadsTheLastLines(t *testing.T) {
	r := newRuns(t)
	script := `i=0; while [ $i -lt 400 ]; do echo "line $i $(printf '%040d' 0)"; i=$((i+1)); done`
	r.runJob("big", []string{"sh", "-c", script}, nil, "LOOMUX_JOB_LOG_MAX_BYTES=8192")
	r.wait("big")
	log, older := r.files("big", ".log"), r.files("big", ".log.1")
	logInfo, err1 := os.Stat(log)
	olderInfo, err2 := os.Stat(older)
	if err1 != nil || err2 != nil || logInfo.Size()+olderInfo.Size() > 8192+200 {
		t.Fatal("not rotated within the cap")
	}
	want(t, []os.FileMode{mode(log), mode(older)}, []os.FileMode{0o600, 0o600})
	if !strings.HasPrefix(r.read("big", ".log"), "[loomux-job: earlier output is in big.log.1; older output was dropped]\n") {
		t.Fatal(r.read("big", ".log")[:80])
	}
	var numbers []string
	for _, line := range strings.Split(strings.TrimSpace(r.cli([]string{"log", "big", "--lines", "2"}).stdout), "\n") {
		numbers = append(numbers, strings.Fields(line)[1])
	}
	want(t, numbers, []string{"398", "399"})
	contains(t, r.read("big", ".result"), "RESULT: done")
}

// test_tails_reach_into_the_rotated_log
func TestTailsReachIntoTheRotatedLog(t *testing.T) {
	r := newRuns(t)
	// The 100 lines are exactly the log's part (4096 of LOG_MAX_BYTES 8192; line 000 is the longer one), so however
	// the output reaches the runner (one read or several, an unfinished line logged after PartialS), they all stay in
	// the first part and the first byte of the tails rotates it. The tails wait until the whole of line 099 is logged.
	script := `i=0; out=""; while [ $i -lt 100 ]; do w=30; [ $i -eq 0 ] && w=126; out="${out}$(printf "line %03d %0${w}d" $i 0)
"; i=$((i+1)); done; printf '%s' "$out"; last="line 099 $(printf '%030d' 0)"; n=0; ` +
		`until grep -qx "$last" "$1" 2>/dev/null; do sleep 0.01; n=$((n+1)); [ $n -gt 4000 ] && exit 3; done; ` +
		`printf 'tail %055d\ntail %055d\n' 1 2`
	r.runJob("rot", []string{"sh", "-c", script, "sh", r.files("rot", ".log")}, nil, "LOOMUX_JOB_LOG_MAX_BYTES=8192")
	r.wait("rot")
	log := strings.Split(strings.TrimRight(r.read("rot", ".log"), "\n"), "\n")
	want(t, len(log), 3)
	if !strings.HasPrefix(log[0], "[loomux-job: earlier output is in rot.log.1") {
		t.Fatal(log[0])
	}
	result := r.read("rot", ".result")
	contains(t, result, "last 20 lines of output:\n  line 083 ")
	contains(t, result, "  line 099 ")
	tail := strings.Split(strings.TrimRight(r.cli([]string{"log", "rot", "--lines", "5"}).stdout, "\n"), "\n")
	want(t, [][]string{strings.Fields(tail[0])[:2], strings.Fields(tail[1])[:2]},
		[][]string{{"line", "098"}, {"line", "099"}})
	want(t, len(tail), 5)
	want(t, len(strings.Split(strings.TrimRight(r.cli([]string{"log", "rot", "--lines", "0"}).stdout, "\n"), "\n")), 103)
}

// test_a_missing_program_fails_with_127
func TestAMissingProgramFailsWith127(t *testing.T) {
	r := newRuns(t)
	r.runJob("ghost", []string{"no-such-program-xyz"}, nil)
	contains(t, r.wait("ghost"), "RESULT: BLOCKED exit 127")
	contains(t, r.read("ghost", ".log"), "cannot run no-such-program-xyz")
}

// test_names_and_usage
func TestNamesAndUsage(t *testing.T) {
	r := newRuns(t)
	want(t, r.cli([]string{"run", "Bad_Name", "--", "true"}).code, 2)
	want(t, r.cli([]string{"run", "ok"}).code, 2)
	want(t, r.cli([]string{"status", "nope"}).code, 1)
	want(t, r.cli([]string{"log", "nope"}).code, 1)
	outside := r.cli([]string{"run", "x", "--", "true"}, "FAKE_PANE_ID=")
	want(t, outside.code, 1)
	contains(t, outside.stderr, "pass --workspace")
	explicit := r.cli([]string{"run", "x", "--cwd", r.cwd, "--workspace", "work", "--", "true"}, "FAKE_PANE_ID=")
	want(t, explicit.code, 0)
	want(t, r.record("x").Value("workspace_id"), "ws1")
	if r.record("x").Has("owner_pane") {
		t.Fatal("owner pane outside a pane")
	}
	r.wait("x")
}

// test_a_job_in_another_workspace_is_read_and_stopped_from_the_callers
func TestAJobInAnotherWorkspaceIsReadAndStoppedFromTheCallers(t *testing.T) {
	r := newRuns(t)
	r.runJob("cross", []string{"sh", "-c", "echo hello-cross-job"}, []string{"--workspace", "other", "--keep-open"})
	r.wait("cross")
	record := r.record("cross")
	pane := record.Str("pane_id")
	want(t, record.Value("workspace_id"), "ws2")
	r.waitFor("the login shell", func() bool { return strings.Contains(r.output(pane), "fake shell idle") })
	var rows struct{ Jobs []map[string]any }
	json.Unmarshal([]byte(r.cli([]string{"status", "cross", "--json"}).stdout), &rows)
	want(t, rows.Jobs[0]["window_open"], true)
	contains(t, r.output(pane), "hello-cross-job")
	r.runJob("crossrun", []string{"sleep", "600"}, []string{"--workspace", "other"})
	other := r.record("crossrun").Str("pane_id")
	r.started("crossrun")
	want(t, r.cli([]string{"stop", "crossrun"}).code, 0)
	if r.isOpen(other) {
		t.Fatal("still open")
	}
	cleaned := r.cli([]string{"clean", "cross"})
	if !strings.HasPrefix(cleaned.stdout, "cross: done; pane closed; removed") || r.isOpen(pane) {
		t.Fatal(cleaned.stdout)
	}
}

// test_the_runner_of_a_moved_pane_closes_it_where_it_is
func TestTheRunnerOfAMovedPaneClosesItWhereItIs(t *testing.T) {
	r := newRuns(t)
	gate := filepath.Join(r.home, "gate")
	r.runJob("roam", []string{"sh", "-c", fmt.Sprintf("until [ -e %s ]; do sleep 0.05; done", quote(gate))}, nil)
	old := r.record("roam").Str("pane_id")
	r.started("roam")
	moved := r.provider.Move(old)
	os.WriteFile(gate, nil, 0o644)
	contains(t, r.wait("roam"), "RESULT: done")
	r.waitFor("the moved pane to close itself", func() bool { return !r.isOpen(moved) })
	closes := r.calls("close_pane")
	want(t, len(closes), 1)
	want(t, closes[0][1], moved)
}

// a run again whose previous pane moved records the move inside its own lock, never waiting on that lock (flock is per
// open file: a second one blocks this process for ever); a separate process, killed after its timeout
func TestARunAgainOverAMovedPaneNeverWaitsOnItsOwnLock(t *testing.T) {
	r := newRuns(t)
	r.runJob("roam", []string{"sh", "-c", "exit 3"}, []string{"--keep-open"})
	pane := r.record("roam").Str("pane_id")
	contains(t, r.wait("roam"), "RESULT: BLOCKED exit 3")
	r.waitFor("the login shell", func() bool { return strings.Contains(r.output(pane), "fake shell idle") })
	moved := r.provider.Move(pane)
	again := r.process([]string{"run", "roam", "--cwd", r.cwd, "--", "sh", "-c", "echo second"}, 20*time.Second)
	if again.code != 0 {
		t.Fatalf("run again over a moved pane (-1: killed, still waiting after 20 s): %d %s%s", again.code,
			again.stdout, again.stderr)
	}
	contains(t, again.stdout, "(closed the pane of its previous run, failed)")
	if r.isOpen(moved) {
		t.Fatal("the moved previous pane is open")
	}
	contains(t, r.wait("roam"), "  second\nRESULT: done")
}

func relabel(r *runs, pane, label string) {
	r.provider.Synced(func() { r.provider.Panes[pane].Label = label })
}

// test_a_pane_that_is_no_longer_the_jobs_is_never_closed
func TestAPaneThatIsNoLongerTheJobsIsNeverClosed(t *testing.T) {
	r := newRuns(t)
	r.runJob("build", []string{"false"}, []string{"--keep-open"})
	pane := r.record("build").Str("pane_id")
	r.wait("build")
	r.waitFor("the login shell", func() bool { return strings.Contains(r.output(pane), "fake shell idle") })
	relabel(r, pane, "user-editor")
	want(t, strings.Split(r.cli([]string{"status", "build"}).stdout, "\t")[3], "pane closed")
	cleaned := r.cli([]string{"clean", "build"})
	want(t, cleaned.code, 0)
	want(t, cleaned.stdout, "build: failed; no pane; removed build.log, build.result, build.json\n")
	if !r.isOpen(pane) || len(r.calls("close_pane")) != 0 {
		t.Fatal("closed a pane no longer the job's")
	}
	r.runJob("api", []string{"false"}, []string{"--keep-open"})
	api := r.record("api").Str("pane_id")
	r.wait("api")
	r.waitFor("the login shell", func() bool { return strings.Contains(r.output(api), "fake shell idle") })
	relabel(r, api, "user-editor")
	replaced := r.runJob("api", []string{"true"}, nil)
	if strings.Contains(replaced.stdout, "closed the pane of its previous run") || !r.isOpen(api) {
		t.Fatal(replaced.stdout)
	}
	for _, call := range r.calls("close_pane") {
		if call[1] == api {
			t.Fatal("closed")
		}
	}
	r.wait("api")
}

func owners(r *runs) map[string]string {
	out := map[string]string{}
	for _, row := range strings.Split(strings.TrimRight(r.cli([]string{"status"}).stdout, "\n"), "\n") {
		fields := strings.Split(row, "\t")
		if len(fields) > 4 {
			out[fields[0]] = fields[4]
		}
	}
	return out
}

// test_the_owner_is_recorded_and_shown_tagged
func TestTheOwnerIsRecordedAndShownTagged(t *testing.T) {
	r := newRuns(t)
	lane := r.openLane("lane-a", "g1")
	r.runJob("inlane", []string{"true"}, nil, "LOOMATIC_LANE=lane-a", "LOOMATIC_LANE_GENERATION=g1")
	r.runJob("mine", []string{"true"}, nil)
	r.runJob("orphan", []string{"true"}, nil, "FAKE_PANE_ID=ws1:p99-gone", "LOOMATIC_LANE=")
	for _, name := range []string{"inlane", "mine", "orphan"} {
		r.wait(name)
	}
	record := r.record("inlane")
	want(t, []any{record.Value("owner_lane"), record.Value("owner_generation"), record.Value("owner_pane")},
		[]any{"lane-a", "g1", r.caller})
	mine := r.record("mine")
	want(t, []any{mine.Value("owner_pane"), mine.Has("owner_lane"), mine.Has("owner_generation")},
		[]any{r.caller, false, false})
	r.runJob("stray-gen", []string{"true"}, nil, "LOOMATIC_LANE_GENERATION=g9")
	if r.record("stray-gen").Has("owner_generation") {
		t.Fatal("a generation without a lane was recorded")
	}
	r.wait("stray-gen")
	r.fabricate("old", "done", 60)
	want(t, owners(r), map[string]string{"inlane": "owner lane-a", "mine": "owner " + r.caller, "old": "owner -",
		"orphan": "owner ws1:p99-gone (pane gone)", "stray-gen": "owner " + r.caller})
	var rows struct{ Jobs []map[string]any }
	json.Unmarshal([]byte(r.cli([]string{"status", "--json"}).stdout), &rows)
	byName := map[string]map[string]any{}
	for _, row := range rows.Jobs {
		byName[row["name"].(string)] = row
	}
	inlane := byName["inlane"]
	want(t, []any{inlane["owner"], inlane["owner_state"], inlane["owner_lane"], inlane["owner_generation"],
		inlane["owner_pane"]}, []any{"lane-a", "live", "lane-a", "g1", r.caller})
	want(t, []any{byName["old"]["owner"], byName["old"]["owner_state"], byName["old"]["owner_lane"]},
		[]any{"-", nil, nil})
	want(t, byName["orphan"]["owner_state"], "pane gone")
	count := func() int {
		total := 0
		for _, call := range r.calls("pane_alive") {
			if call[1] == r.caller {
				total++
			}
		}
		return total
	}
	before := count()
	r.cli([]string{"status"})
	want(t, count()-before, 1)
	os.Remove(lane)
	want(t, owners(r)["inlane"], "owner lane-a (closed)")
	r.openLane("lane-a", "g2")
	want(t, owners(r)["inlane"], "owner lane-a")
}

// test_a_bare_clean_inside_a_lane_touches_only_its_own_jobs
func TestABareCleanInsideALaneTouchesOnlyItsOwnJobs(t *testing.T) {
	r := newRuns(t)
	t.Setenv("LOOMUX_JOB_AUTO_PRUNE", "0")
	r.openLane("lane-a", "g1")
	r.openLane("lane-b", "g1")
	r.runJob("job-a", []string{"sh", "-c", "exit 2"}, nil, "LOOMATIC_LANE=lane-a")
	r.runJob("job-b", []string{"sh", "-c", "exit 2"}, nil, "LOOMATIC_LANE=lane-b")
	r.runJob("job-c", []string{"true"}, nil)
	for _, name := range []string{"job-a", "job-b", "job-c"} {
		r.wait(name) // a native watch wakes on the record, before the runner closes its pane: wait for that too
		pane := fmt.Sprint(r.record(name).Value("pane_id"))
		r.waitFor(name+"'s pane to close", func() bool { return !r.isOpen(pane) })
	}
	r.fabricate("job-old", "failed", 60)
	inLane := r.cli([]string{"clean"}, "LOOMATIC_LANE=lane-a")
	want(t, inLane.code, 0)
	want(t, strings.Split(strings.TrimRight(inLane.stdout, "\n"), "\n"), []string{
		"job-a: failed; no pane; removed job-a.log, job-a.result, job-a.json",
		"left 3 jobs of other owners alone (inside lane lane-a a bare clean touches only its own; loomux-job status " +
			"lists them)"})
	want(t, r.names(), []string{"job-b", "job-c", "job-old"})
	other := strings.Split(strings.TrimRight(r.cli([]string{"clean"}, "LOOMATIC_LANE=lane-z").stdout, "\n"), "\n")
	want(t, other[len(other)-1][:21], "left 3 jobs of other ")
	want(t, r.names(), []string{"job-b", "job-c", "job-old"})
	want(t, r.cli([]string{"clean", "job-old"}, "LOOMATIC_LANE=lane-a").stdout,
		"job-old: failed; no pane; removed job-old.log, job-old.json\n")
	var cleaned []string
	for _, line := range strings.Split(strings.TrimRight(r.cli([]string{"clean"}).stdout, "\n"), "\n") {
		cleaned = append(cleaned, strings.Split(line, ":")[0])
	}
	want(t, cleaned, []string{"job-b", "job-c"})
	want(t, len(r.names()), 0)
}

// test_run_refuses_to_replace_another_live_lanes_job_and_allows_its_owner
func TestRunRefusesToReplaceAnotherLiveLanesJobAndAllowsItsOwner(t *testing.T) {
	r := newRuns(t)
	laneB := r.openLane("lane-b", "g1")
	r.runJob("shared", []string{"sh", "-c", "echo evidence; exit 4"}, nil, "LOOMATIC_LANE=lane-b",
		"LOOMATIC_LANE_GENERATION=g1")
	r.wait("shared")
	r.fabricate("shared-2", "done", 60)
	for _, env := range [][]string{{"LOOMATIC_LANE=lane-a"}, {}} {
		result := r.cli([]string{"run", "shared", "--cwd", r.cwd, "--", "true"}, env...)
		want(t, result.code, 1)
		contains(t, result.stderr, "loomux-job run: shared is a finished job (failed) of lane lane-b, which is still "+
			"open: its log and result are that lane's evidence, so this run does not replace them. Use a different "+
			"name, for example shared-3")
		contains(t, r.read("shared", ".log"), "evidence")
		want(t, r.record("shared").Value("owner_lane"), "lane-b")
	}
	want(t, len(r.calls("open_pane")), 1)
	again := r.runJob("shared", []string{"true"}, nil, "LOOMATIC_LANE=lane-b", "LOOMATIC_LANE_GENERATION=g2")
	contains(t, again.stdout, "started job shared")
	r.wait("shared")
	want(t, r.record("shared").Value("owner_generation"), "g2")
	os.Remove(laneB)
	r.runJob("shared", []string{"true"}, nil, "LOOMATIC_LANE=lane-a")
	r.wait("shared")
	for _, env := range [][]string{{}, {}, {"LOOMATIC_LANE=lane-a"}} {
		r.runJob("coord", []string{"true"}, nil, env...)
		r.wait("coord")
	}
	r.fabricate("legacy", "failed", 60)
	r.runJob("legacy", []string{"true"}, nil, "LOOMATIC_LANE=lane-a")
	r.wait("legacy")
}

// test_a_former_lane_variable_owns_nothing
func TestAFormerLaneVariableOwnsNothing(t *testing.T) {
	r := newRuns(t)
	t.Setenv("LOOMUX_JOB_AUTO_PRUNE", "0")
	r.openLane("lane-a", "g1")
	r.openLane("lane-b", "g1")
	r.runJob("beside", []string{"true"}, nil, "LOOMATIC_LANE=lane-a", "DOTFILES_LANE=lane-b",
		"LOOMATIC_LANE_GENERATION=g1")
	r.runJob("former", []string{"true"}, nil, "DOTFILES_LANE=lane-b", "DOTFILES_LANE_GENERATION=g1")
	r.runJob("job-b", []string{"sh", "-c", "echo evidence; exit 4"}, nil, "LOOMATIC_LANE=lane-b")
	for _, name := range []string{"beside", "former", "job-b"} {
		r.wait(name)
	}
	want(t, []any{r.record("beside").Value("owner_lane"), r.record("beside").Value("owner_generation")},
		[]any{"lane-a", "g1"})
	want(t, r.record("former").Value("owner_lane"), "(unnamed)")
	if r.record("former").Has("owner_generation") {
		t.Fatal("a former generation recorded")
	}
	for _, env := range [][]string{{"DOTFILES_LANE=lane-b"}, {"LOOMATIC_LANE=lane-a", "DOTFILES_LANE=lane-b"}} {
		result := r.cli([]string{"run", "job-b", "--cwd", r.cwd, "--", "true"}, env...)
		want(t, result.code, 1)
		contains(t, result.stderr, "of lane lane-b, which is still open")
		if strings.Contains(r.cli([]string{"clean"}, env...).stdout, "job-b:") {
			t.Fatal("cleaned another lane's job")
		}
		found := false
		for _, name := range r.names() {
			found = found || name == "job-b"
		}
		if !found {
			t.Fatal("job-b removed")
		}
	}
	r.runJob("job-b", []string{"true"}, nil, "LOOMATIC_LANE=lane-b")
	r.wait("job-b")
}

// test_a_lane_job_runs_with_the_lane_markers_in_a_fresh_shell
func TestALaneJobRunsWithTheLaneMarkersInAFreshShell(t *testing.T) {
	r := newRuns(t)
	t.Setenv("FAKE_FRESH_SHELL", "1")
	probe := `printf '%s|%s|%s' "${LOOMATIC_LANE-None}" "${LOOMATIC_LANE_SERVICE-None}" "${LOOMATIC_LANE_SHIMS-None}" > "$1"`
	laneOut := filepath.Join(r.home, "lane-env")
	r.runJob("marked", []string{"sh", "-c", probe, "sh", laneOut}, nil, "LOOMATIC_LANE=lane-a")
	r.wait("marked")
	seen, _ := os.ReadFile(laneOut)
	want(t, string(seen), "lane-a|1|None")
	coordOut := filepath.Join(r.home, "coord-env")
	r.runJob("coord", []string{"sh", "-c", probe, "sh", coordOut}, nil)
	r.wait("coord")
	seen, _ = os.ReadFile(coordOut)
	want(t, strings.Split(string(seen), "|")[0], "None")
}

type failingLocate struct{ *fakes.Provider }

func (p failingLocate) Locate(provider.IDs, string) (provider.IDs, error) {
	return nil, &Error{"fake: cannot tell"}
}

// test_prune_by_age_with_the_never_cases
func TestPruneByAgeWithTheNeverCases(t *testing.T) {
	r := newRuns(t)
	day := 24 * hour
	r.fabricate("done-old", "done", 25*hour)
	r.fabricate("done-new", "done", 23*hour)
	r.fabricate("failed-old", "failed", 8*day)
	r.fabricate("failed-new", "failed", 6*day)
	r.fabricate("stopped-old", "stopped", 8*day, "exit_code", int64(143))
	dead := exec.Command("true")
	dead.Run()
	r.fabricate("gone-old", "running", 8*day, "runner_pid", int64(dead.Process.Pid), "ended_at", nil)
	r.fabricate("running-old", "running", 30*day, "runner_pid", int64(os.Getpid()), "ended_at", nil)
	kept := r.provider.AddPane("job-keep-old", "")
	r.fabricate("keep-old", "done", 30*day, "keep_open", true, "pane_id", kept)
	left := r.provider.AddPane("job-left-open", "")
	r.fabricate("left-open", "failed", 8*day, "pane_id", left)
	listing := r.cli([]string{"prune", "--dry-run"})
	want(t, listing.code, 0)
	lines := strings.Split(strings.TrimRight(listing.stdout, "\n"), "\n")
	var names []string
	for _, line := range lines {
		names = append(names, strings.Split(line, ":")[0])
	}
	want(t, names, []string{"done-old", "failed-old", "gone-old", "left-open", "stopped-old"})
	match(t, `^done-old: done, ended 1\.0 d ago \(expired\); would remove$`, lines[0])
	if !strings.HasSuffix(lines[3], "(expired); would remove and close its pane") {
		t.Fatal(lines[3])
	}
	want(t, len(r.names()), 9)
	want(t, len(r.calls("close_pane")), 0)
	pruned := r.cli([]string{"prune"})
	want(t, pruned.code, 0)
	contains(t, pruned.stdout, "done-old: done, ended 1.0 d ago (expired); removed done-old.log, done-old.json")
	want(t, r.names(), []string{"done-new", "failed-new", "keep-old", "running-old"})
	if !r.isOpen(kept) {
		t.Fatal("the --keep-open pane closed")
	}
	closes := r.calls("close_pane")
	want(t, len(closes), 1)
	want(t, closes[0][1], left)
	if !strings.HasPrefix(r.cli([]string{"prune"}).stdout, "nothing to prune (done jobs go after 24 h, failed, "+
		"stopped or gone ones after 7 days, the oldest finished past 100 jobs or 1024 MiB)") {
		t.Fatal("no nothing-to-prune line")
	}
	unsure := r.provider.AddPane("job-unsure", "")
	r.fabricate("unsure", "done", 30*day, "pane_id", unsure)
	r.jobs.Provider = failingLocate{r.provider}
	r.cli([]string{"prune"})
	found := false
	for _, name := range r.names() {
		found = found || name == "unsure"
	}
	if !found {
		t.Fatal("pruned a job whose pane it cannot check")
	}
}

// test_prune_caps_count_and_size_done_first
func TestPruneCapsCountAndSizeDoneFirst(t *testing.T) {
	r := newRuns(t)
	r.fabricate("failed-oldest", "failed", 5*hour, "log_bytes", int64(100))
	r.fabricate("failed-old", "failed", 4*hour, "log_bytes", int64(100))
	r.fabricate("done-old", "done", 3*hour, "log_bytes", int64(100))
	r.fabricate("done-new", "done", 2*hour, "log_bytes", int64(100))
	r.fabricate("running", "running", 9*hour, "runner_pid", int64(os.Getpid()), "ended_at", nil,
		"log_bytes", int64(100))
	first := func(text string) []string {
		var out []string
		for _, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
			if line != "" {
				out = append(out, strings.Split(line, ":")[0])
			}
		}
		return out
	}
	capped := r.cli([]string{"prune", "--dry-run"}, "LOOMUX_JOB_PRUNE_MAX_JOBS=3")
	want(t, first(capped.stdout), []string{"done-old", "done-new"})
	contains(t, capped.stdout, "(over the cap); would remove")
	want(t, first(r.cli([]string{"prune", "--dry-run"}, "LOOMUX_JOB_PRUNE_MAX_JOBS=2").stdout),
		[]string{"done-old", "done-new", "failed-oldest"})
	sized := r.cli([]string{"prune"}, "LOOMUX_JOB_PRUNE_MAX_BYTES=1")
	want(t, first(sized.stdout), []string{"done-old", "done-new", "failed-oldest", "failed-old"})
	want(t, r.names(), []string{"running"})
}

// test_the_automatic_prune_is_throttled_and_can_be_turned_off
func TestTheAutomaticPruneIsThrottledAndCanBeTurnedOff(t *testing.T) {
	r := newRuns(t)
	stamp := filepath.Join(r.dir, ".pruned")
	exists := func(path string) bool { _, err := os.Stat(path); return err == nil }
	r.fabricate("expired", "done", 48*hour)
	r.cli([]string{"status"})
	r.cli([]string{"log", "expired"})
	want(t, r.names(), []string{"expired"})
	if exists(stamp) {
		t.Fatal("stamped by status or log")
	}
	r.runJob("first", []string{"true"}, nil, "LOOMUX_JOB_AUTO_PRUNE=0")
	r.wait("first")
	r.cli([]string{"clean", "first"}, "LOOMUX_JOB_AUTO_PRUNE=0")
	r.cli([]string{"clean", "nope"}, "LOOMUX_JOB_AUTO_PRUNE=0")
	want(t, r.names(), []string{"expired"})
	if exists(stamp) {
		t.Fatal("stamped with the prune off")
	}
	started := r.runJob("second", []string{"true"}, nil)
	contains(t, started.stderr, "loomux-job: pruned 1 expired job (expired; loomux-job prune --dry-run shows what is next)")
	want(t, r.names(), []string{"second"})
	if !exists(stamp) {
		t.Fatal("not stamped")
	}
	r.wait("second")
	r.fabricate("expired", "done", 48*hour)
	cleaned := r.cli([]string{"clean", "second"})
	want(t, cleaned.stderr, "")
	want(t, r.names(), []string{"expired"})
	old := time.Now().Add(-2 * time.Hour)
	os.Chtimes(stamp, old, old)
	cleaned = r.cli([]string{"clean"})
	contains(t, cleaned.stderr, "loomux-job: pruned 1 expired job")
	want(t, len(r.names()), 0)
	info, _ := os.Stat(stamp)
	if time.Since(info.ModTime()) > time.Minute {
		t.Fatal("stamp not refreshed")
	}
}
