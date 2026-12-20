package job

// tools/mux/tests/tools/test_mux_job_generic.py, the in-process half: loomux-job's generic logic against the in-memory
// fake provider (internal/fakes), the runner's log text and titles, the record watcher, the knobs.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
	"golang.org/x/sys/unix"
)

func TestMain(m *testing.M) {
	if mode := os.Getenv(childMode); mode != "" {
		os.Exit(child(mode, os.Args[1:]))
	}
	os.Exit(gokit.Main(m))
}

// home is the in-process fixture: a state home, no lane or job setting of the caller, no close delay or prune.
func home(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "state"))
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		for _, prefix := range []string{"LOOMATIC_LANE", "DOTFILES_LANE", "LOOMUX_JOB_", "CODEX_", "CLAUDE_CODE_"} {
			if strings.HasPrefix(key, prefix) {
				t.Setenv(key, "")
				os.Unsetenv(key)
			}
		}
	}
	t.Setenv("LOOMUX_JOB_CLOSE_DELAY_S", "0")
	t.Setenv("LOOMUX_JOB_AUTO_PRUNE", "0")
	t.Setenv("LOOMUX_JOB_STOP_RECORD_S", "0.2")
	os.Mkdir(filepath.Join(root, "project"), 0o755)
	return root
}

func newFake(capabilities ...shared.Capability) *fakes.Provider {
	fake := fakes.New(capabilities...)
	fake.Own = fake.AddPane("caller", "")
	return fake
}

type output struct{ out, err bytes.Buffer }

func newCore(fake provider.Provider, runner ...string) (*Core, *output) {
	captured := &output{}
	if len(runner) == 0 {
		runner = []string{"/runner"}
	}
	core := New(fake, "doc\n\nmore", runner)
	core.Stdout, core.Stderr = &captured.out, &captured.err
	return core, captured
}

func runJob(core *Core, root, name string, command []string, keepOpen, notify bool, workspace string) error {
	return core.Run(RunArgs{Name: name, Cwd: filepath.Join(root, "project"), Command: command, KeepOpen: keepOpen,
		Notify: notify, Workspace: workspace})
}

func runRunner(core *Core, fake *fakes.Provider, name string) int {
	data := core.Store.ReadRecord(name)
	fake.Own = data.Str("pane_id")
	runner := core.NewRunner(name, data.Str("token"), nil)
	return runner.Run()
}

func want(t *testing.T, got, expected any) {
	t.Helper()
	if fmt.Sprintf("%#v", got) != fmt.Sprintf("%#v", expected) {
		t.Fatalf("got %#v\nwant %#v", got, expected)
	}
}

func contains(t *testing.T, text, part string) {
	t.Helper()
	if !strings.Contains(text, part) {
		t.Fatalf("%q not in\n%s", part, text)
	}
}

func refused(t *testing.T, err error, pattern string) {
	t.Helper()
	var failure error = err
	if err == nil || !regexp.MustCompile(pattern).MatchString(failure.Error()) {
		t.Fatalf("error %v does not match %q", err, pattern)
	}
}

// test_run_opens_a_labeled_pane_with_only_the_runner_and_records_its_ids
func TestRunOpensALabeledPaneWithOnlyTheRunnerAndRecordsItsIDs(t *testing.T) {
	root := home(t)
	fake := newFake()
	jobs, captured := newCore(fake)
	if err := runJob(jobs, root, "build", []string{"sh", "-c", "echo secret=hunter2"}, false, false, ""); err != nil {
		t.Fatal(err)
	}
	pane := fake.ByLabel("job-build")
	record := jobs.Store.ReadRecord("build")
	token := record.Str("token")
	want(t, pane.Argv[len(pane.Argv)-5:], []string{"/runner", "runner", "build", "--token", token})
	want(t, []string{pane.Env["FAKE_CLI"], pane.Env["XDG_STATE_HOME"]}, []string{"/fake/cli",
		filepath.Join(root, "state")})
	want(t, []any{record.Value("backend"), record.Value("pane_id"), record.Value("workspace_id")},
		[]any{"fake", pane.PaneID, "ws1"})
	want(t, jsonvalue.Strings(record.Value("command")), []string{"sh", "-c", "echo secret=hunter2"})
	if record.Has("owner_pane") {
		t.Fatal("owner_pane recorded without FAKE_PANE_ID")
	}
	contains(t, captured.out.String(), fmt.Sprintf("started job build: sh in pane job-build (%s, workspace ws1)",
		pane.PaneID))
}

// test_a_workspace_is_resolved_by_the_provider_and_outside_a_pane_one_is_needed
func TestAWorkspaceIsResolvedByTheProviderAndOutsideAPaneOneIsNeeded(t *testing.T) {
	root := home(t)
	fake := newFake()
	fake.AddWorkspace("ws2", "other")
	jobs, _ := newCore(fake)
	if err := runJob(jobs, root, "lint", []string{"true"}, false, false, "other"); err != nil {
		t.Fatal(err)
	}
	want(t, jobs.Store.ReadRecord("lint").Value("workspace_id"), "ws2")
	fake.Own = ""
	refused(t, runJob(jobs, root, "docs", []string{"true"}, false, false, ""), "pass --workspace")
}

// test_a_stray_labeled_pane_is_refused_with_the_providers_read_hint
func TestAStrayLabeledPaneIsRefusedWithTheProvidersReadHint(t *testing.T) {
	root := home(t)
	fake := newFake()
	stray := fake.AddPane("job-api", "")
	jobs, _ := newCore(fake)
	err := runJob(jobs, root, "api", []string{"true"}, false, false, "")
	want(t, fmt.Sprint(err), fmt.Sprintf("pane %s is labeled job-api but loomux-job has no record of it (left over or "+
		"started by hand); read it (fake read %s) and close it yourself, then run again", stray, stray))
	if jobs.Store.ReadRecord("api") != nil || len(fake.CallsNamed("open_pane")) > 0 {
		t.Fatal("a record or a pane was made")
	}
}

// test_a_stray_labeled_pane_in_another_workspace_is_refused_too
func TestAStrayLabeledPaneInAnotherWorkspaceIsRefusedToo(t *testing.T) {
	root := home(t)
	fake := newFake()
	fake.AddWorkspace("ws2", "other")
	stray := fake.AddPane("job-api", "ws2")
	jobs, _ := newCore(fake)
	refused(t, runJob(jobs, root, "api", []string{"true"}, false, false, ""),
		"pane "+stray+" is labeled job-api but loomux-job has no record of it")
	if !fake.Called("list_panes", nil) || jobs.Store.ReadRecord("api") != nil {
		t.Fatal("every workspace was not listed, or a record was made")
	}
}

// test_a_running_job_is_refused_and_a_finished_one_closes_its_previous_pane
func TestARunningJobIsRefusedAndAFinishedOneClosesItsPreviousPane(t *testing.T) {
	root := home(t)
	fake := newFake()
	jobs, captured := newCore(fake)
	runJob(jobs, root, "api", []string{"sleep", "9"}, false, false, "")
	first := jobs.Store.ReadRecord("api").Str("pane_id")
	token := jobs.Store.ReadRecord("api").Str("token")
	jobs.Store.Update("api", token, "runner_pid", int64(os.Getpid()), "runner_started",
		PidStarted(int64(os.Getpid())), "state", "running")
	refused(t, runJob(jobs, root, "api", []string{"true"}, false, false, ""), `api is still running \(pane job-api`)
	jobs.Store.Update("api", token, "state", "done", "exit_code", int64(0), "runner_pid", nil)
	captured.out.Reset()
	if err := runJob(jobs, root, "api", []string{"true"}, false, false, ""); err != nil {
		t.Fatal(err)
	}
	if fake.Has(first) || !fake.Called("close_pane", first) {
		t.Fatal("the previous pane was not closed")
	}
	contains(t, captured.out.String(), "(closed the pane of its previous run, done)")
}

// test_the_end_notifies_with_notify_or_always_without_program_status
func TestTheEndNotifiesWithNotifyOrAlwaysWithoutProgramStatus(t *testing.T) {
	for _, test := range []struct {
		status, notify, notified bool
	}{{false, false, true}, {false, true, true}, {true, false, false}, {true, true, true}} {
		t.Run(fmt.Sprint(test), func(t *testing.T) {
			root := home(t)
			var capabilities []shared.Capability
			if test.status {
				capabilities = append(capabilities, shared.ProgramStatus)
			}
			fake := newFake(capabilities...)
			jobs, _ := newCore(fake)
			runJob(jobs, root, "build", []string{"sh", "-c", "echo ok"}, false, test.notify, "")
			pane := jobs.Store.ReadRecord("build").Str("pane_id")
			want(t, runRunner(jobs, fake, "build"), 0)
			var states []string
			for _, row := range fake.Sidebar {
				states = append(states, row.State)
				want(t, row.Source, "loomatic:mux-job")
			}
			want(t, states, []string{"working", "done"})
			last := fake.Sidebar[len(fake.Sidebar)-1]
			if !strings.HasPrefix(last.Text, "build: sh finished at") ||
				!strings.HasPrefix(last.Title, "job-build: sh finished at") {
				t.Fatalf("report %+v", last)
			}
			if test.notified {
				want(t, len(fake.Notices), 1)
				notice := fake.Notices[0]
				want(t, []any{notice.Title, notice.Sound, notice.Here, notice.Whole}, []any{"Job build done", "done",
					true, false})
				if !strings.HasPrefix(notice.Body, "build: sh finished at") {
					t.Fatal(notice.Body)
				}
			} else if len(fake.Notices) != 0 {
				t.Fatalf("notices %v", fake.Notices)
			}
			if fake.Has(pane) {
				t.Fatal("it did not close its own pane")
			}
			want(t, jobs.Store.ReadRecord("build").Value("state"), "done")
			result, _ := os.ReadFile(filepath.Join(root, "state/loomux-job/fake/build.result"))
			if !strings.HasSuffix(string(result), "RESULT: done\n") {
				t.Fatal(string(result))
			}
		})
	}
}

// test_a_failure_reports_the_error_with_the_log_hint_only_in_the_notification
func TestAFailureReportsTheErrorWithTheLogHintOnlyInTheNotification(t *testing.T) {
	root := home(t)
	fake := newFake()
	jobs, _ := newCore(fake)
	runJob(jobs, root, "tests", []string{"sh", "-c", "exit 3"}, false, false, "")
	want(t, runRunner(jobs, fake, "tests"), 3)
	report := fake.Sidebar[len(fake.Sidebar)-1]
	want(t, report.State, "error")
	if !strings.HasSuffix(report.Text, ". Log: loomux-job log tests") ||
		!strings.HasPrefix(report.Title, "job-tests: sh failed at") || strings.Contains(report.Title, "Log:") {
		t.Fatalf("report %+v", report)
	}
	want(t, len(fake.Notices), 1)
	notice := fake.Notices[0]
	want(t, []string{notice.Title, notice.Sound}, []string{"Job tests failed", "request"})
	if !strings.Contains(notice.Body, "exit 3") || !strings.HasSuffix(notice.Body, "Log: loomux-job log tests") {
		t.Fatal(notice.Body)
	}
	result, _ := os.ReadFile(filepath.Join(root, "state/loomux-job/fake/tests.result"))
	contains(t, string(result), "RESULT: BLOCKED exit 3")
}

// test_a_moved_pane_is_followed_recorded_and_closed_where_it_is
func TestAMovedPaneIsFollowedRecordedAndClosedWhereItIs(t *testing.T) {
	root := home(t)
	fake := newFake()
	jobs, captured := newCore(fake)
	runJob(jobs, root, "roam", []string{"sleep", "9"}, true, false, "")
	token := jobs.Store.ReadRecord("roam").Str("token")
	jobs.Store.Update("roam", token, "state", "done", "exit_code", int64(0))
	moved := fake.Move(jobs.Store.ReadRecord("roam").Str("pane_id"))
	captured.out.Reset()
	code, err := jobs.Status([]string{"roam"}, true)
	want(t, []any{code, err}, []any{0, nil})
	var listing struct {
		Jobs []map[string]any `json:"jobs"`
	}
	json.Unmarshal(captured.out.Bytes(), &listing)
	want(t, listing.Jobs[0]["window_open"], true)
	want(t, jobs.Store.ReadRecord("roam").Value("pane_id"), moved)
	code, err = jobs.Clean([]string{"roam"}, false)
	want(t, []any{code, err}, []any{0, nil})
	if fake.Has(moved) || !fake.Called("close_pane", moved) {
		t.Fatal("the moved pane was not closed")
	}
}

// test_a_stop_before_the_runner_started_records_it_and_closes_the_pane
func TestAStopBeforeTheRunnerStartedRecordsItAndClosesThePane(t *testing.T) {
	root := home(t)
	fake := newFake()
	jobs, captured := newCore(fake)
	runJob(jobs, root, "early", []string{"sleep", "9"}, false, false, "")
	pane := jobs.Store.ReadRecord("early").Str("pane_id")
	captured.out.Reset()
	code, err := jobs.Stop([]string{"early"})
	want(t, []any{code, err}, []any{0, nil})
	if fake.Has(pane) {
		t.Fatal("pane still open")
	}
	record := jobs.Store.ReadRecord("early")
	want(t, []string{record.Str("state"), fmt.Sprint(record.Value("exit_code"))}, []string{"stopped", "143"})
	contains(t, captured.out.String(), "early: stopped (exit 143); pane closed")
}

// test_a_pane_closed_before_its_runner_wrote_is_gone
func TestAPaneClosedBeforeItsRunnerWroteIsGone(t *testing.T) {
	root := home(t)
	fake := newFake()
	jobs, _ := newCore(fake)
	runJob(jobs, root, "lost", []string{"true"}, false, false, "")
	fake.Vanish(jobs.Store.ReadRecord("lost").Str("pane_id"))
	text := jobs.WaitFor([]string{"lost"}, 0.05)
	contains(t, text, "its pane closed or its runner died before it finished")
	if !strings.HasSuffix(text, "RESULT: BLOCKED gone") {
		t.Fatal(text)
	}
}

// test_an_owner_pane_that_is_gone_is_tagged
func TestAnOwnerPaneThatIsGoneIsTagged(t *testing.T) {
	root := home(t)
	fake := newFake()
	jobs, captured := newCore(fake)
	t.Setenv("FAKE_PANE_ID", fake.Own)
	runJob(jobs, root, "own", []string{"true"}, false, false, "")
	token := jobs.Store.ReadRecord("own").Str("token")
	jobs.Store.Update("own", token, "state", "done", "exit_code", int64(0))
	fake.Vanish(fake.Own)
	captured.out.Reset()
	jobs.Status([]string{"own"}, false)
	contains(t, captured.out.String(), fmt.Sprintf("owner %s (pane gone)", fake.Own))
}

// test_a_detaching_wait_prepares_its_notices_and_a_failed_wake_notifies
func TestADetachingWaitPreparesItsNoticesAndAFailedWakeNotifies(t *testing.T) {
	root := home(t)
	fake := newFake()
	jobs, captured := newCore(fake)
	runJob(jobs, root, "quick", []string{"true"}, false, false, "")
	jobs.Detach = func() (bool, error) { return false, nil }
	want(t, jobs.Main([]string{"wait", "quick", "--thread", "thread-1"}), 0)
	want(t, fake.Prepared, 1)
	contains(t, captured.out.String(), "armed: loomux-job wait quick wakes Codex thread thread-1")
	t.Setenv("PATH", filepath.Join(root, "empty"))
	jobs.WakeCodex("thread-1", "outcome line")
	want(t, fake.Notices, []fakes.Notice{{Title: "loomux-job wait could not wake Codex thread thread-1",
		Body: "outcome line", Sound: "request"}})
}

// test_titles_carry_the_program_and_one_allowlisted_subcommand
func TestTitlesCarryTheProgramAndOneAllowlistedSubcommand(t *testing.T) {
	cases := map[string]string{
		"pnpm test -- --token=abc":                                  "pnpm test",
		"env TOKEN=s3cret lane-heavy --wait-min 3 pnpm -F api test": "pnpm",
		"lane-heavy cargo build --release":                          "cargo build",
		"curl -H Authorization:x https://example.com/?key=1":        "curl",
		"sh -c echo":                            "sh",
		"./scripts/deploy.sh prod --password x": "deploy.sh",
		"git push origin":                       "git push",
		"gh --token x":                          "gh",
		"docker Run":                            "docker",
		"API_KEY=x":                             "command",
		"timeout 30 make check":                 "make check",
		"https://evil/x":                        "command",
		"nice -n 5 python3 bench.py":            "python3",
		"env -u":                                "command",
		"nice -n":                               "command",
		"timeout -s":                            "command",
		"lane-heavy --wait-min":                 "command",
		"env -u -- git push":                    "git push",
		"env -- git push":                       "git push",
		"env A=1 pnpm test -- --token=x":        "pnpm test",
		"loomem search secret-terms":            "loomem search", // #334: the memory CLI's subcommand, never its query
	}
	for command, expected := range cases {
		if got := Summarize(strings.Fields(command)); got != expected {
			t.Errorf("%q: %q, want %q", command, got, expected)
		}
	}
	if got := Summarize([]string{"curl", "-H", "Authorization: x", "https://example.com/?key=1"}); got != "curl" {
		t.Error(got)
	}
	if got := Summarize([]string{"sh", "-c", "echo hunter2"}); got != "sh" {
		t.Error(got)
	}
}

func logText(chunks [][]byte) []byte {
	text := NewLogText()
	var out []byte
	for _, chunk := range chunks {
		out = append(out, text.Feed(chunk, 0)...)
	}
	return append(out, text.Close()...)
}

// test_the_log_escapes_line_ends_and_carriage_returns
func TestTheLogEscapesLineEndsAndCarriageReturns(t *testing.T) {
	for name, test := range map[string]struct {
		chunks   []string
		expected string
	}{
		"colors and CRLF":                        {[]string{"\x1b[1;32mgreen\x1b[0m done\r\n"}, "green done\n"},
		"an escape cut between chunks":           {[]string{"a\x1b", "[3", "1mb\x1b[0", "m\n"}, "ab\n"},
		"a title (OSC, BEL or ST)":               {[]string{"\x1b]0;ti", "tle\x07x\x1b]2;t\x1b", "\\y\n"}, "xy\n"},
		"CR and LF in two chunks":                {[]string{"one\r", "\ntwo\r\r\n"}, "one\ntwo\n"},
		"a progress bar keeps its last state":    {[]string{"10%\r50%", "\r100%\x1b[K\r\n"}, "100%\n"},
		"other control characters go, tabs stay": {[]string{"a\tb\x07\x08c\x00\n"}, "a\tbc\n"},
		"an unfinished line at the end":          {[]string{"x\ntail"}, "x\ntail"},
		"an unfinished escape at the end":        {[]string{"x\n\x1b[3"}, "x\n"},
	} {
		var chunks [][]byte
		for _, chunk := range test.chunks {
			chunks = append(chunks, []byte(chunk))
		}
		if got := string(logText(chunks)); got != test.expected {
			t.Errorf("%s: %q, want %q", name, got, test.expected)
		}
	}
}

// test_an_unfinished_line_reaches_the_log_after_partial_s
func TestAnUnfinishedLineReachesTheLogAfterPartialS(t *testing.T) {
	text := NewLogText()
	check := func(got []byte, expected string) {
		t.Helper()
		if string(got) != expected {
			t.Fatalf("%q, want %q", got, expected)
		}
	}
	check(text.Feed([]byte("Password: "), 0), "")
	check(text.Tick(0.5, false), "")
	check(text.Tick(1.2, false), "Password: ")
	check(text.Feed([]byte("ok\n"), 2.0), "ok\n")
	check(append(text.Feed([]byte("1%"), 3.0), text.Tick(4.1, false)...), "1%")
	check(append(text.Feed([]byte("\r5%\r9%"), 4.5), text.Tick(4.6, false)...), "")
	check(text.Tick(5.6, false), "\n9%")
	check(text.Feed([]byte("\r100%\n"), 6.0), "\n100%\n")
}

// test_the_state_file_watcher_wakes_on_an_atomic_replace_natively_and_by_a_forced_poll
func TestTheStateFileWatcherWakesOnAnAtomicReplaceNativelyAndByAForcedPoll(t *testing.T) {
	root := home(t)
	directory := filepath.Join(root, "state/loomux-job/fake")
	os.MkdirAll(directory, 0o700)
	record := filepath.Join(directory, "atomic.json")
	os.WriteFile(record, []byte(`{"state": "running"}`+"\n"), 0o600)
	native := "poll"
	if isBSD {
		native = "kqueue"
	} else if runtime.GOOS == "linux" {
		native = "inotify"
	}
	for _, test := range []struct {
		force bool
		mode  string
	}{{false, native}, {true, "poll"}} {
		watcher := shared.NewFileWatcher([]string{record}, test.force)
		want(t, watcher.Mode(), test.mode)
		go func() {
			time.Sleep(100 * time.Millisecond)
			temp := filepath.Join(directory, ".atomic.json.tmp")
			os.WriteFile(temp, []byte(fmt.Sprintf(`{"state": "done", "ts": %d}`+"\n", time.Now().UnixNano())), 0o600)
			os.Rename(temp, record)
		}()
		began := time.Now()
		woke := watcher.Next(5.0)
		elapsed := time.Since(began)
		watcher.Close()
		if woke != shared.WatchChanged {
			t.Fatalf("%s: an atomic replace did not wake the watcher (%v)", test.mode, woke)
		}
		bound := 800 * time.Millisecond
		if test.mode == "poll" {
			bound = 1200 * time.Millisecond
		}
		if elapsed >= bound {
			t.Fatalf("%s woke in %v", test.mode, elapsed)
		}
	}
}

// test_the_knobs_are_the_neutral_mux_job_names
func TestTheKnobsAreTheNeutralMuxJobNames(t *testing.T) {
	home(t)
	t.Setenv("LOOMUX_JOB_STOP_S", "3")
	t.Setenv("LOOMUX_JOB_POLL_S", "9")
	want(t, []float64{knob("STOP_S"), knob("POLL_S")}, []float64{3, 9})
	t.Setenv("LOOMUX_JOB_CLOSE_DELAY_S", "")
	t.Setenv("LOOMUX_JOB_AUTO_PRUNE", "")
	t.Setenv("LOOMUX_JOB_STOP_RECORD_S", "")
	want(t, KnobEnv(), []kv{{"LOOMUX_JOB_STOP_S", "3"}, {"LOOMUX_JOB_POLL_S", "9"}})
}

type refusingProvider struct{ *fakes.Provider }

func (p refusingProvider) OpenPane(string, string, string, []string, []provider.KV) (provider.IDs, error) {
	return nil, provider.Coded("fake pane run failed (command_too_long)", "command_too_long")
}

// test_a_failed_open_drops_the_record
func TestAFailedOpenDropsTheRecord(t *testing.T) {
	root := home(t)
	fake := newFake()
	jobs, _ := newCore(refusingProvider{fake})
	refused(t, runJob(jobs, root, "bad", []string{"true"}, false, false, ""), "command_too_long")
	if jobs.Store.ReadRecord("bad") != nil {
		t.Fatal("record kept")
	}
	if _, err := os.Stat(filepath.Join(root, "state/loomux-job/fake/bad.log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("log kept")
	}
}

// test_an_unknown_workspace_opens_nothing
func TestAnUnknownWorkspaceOpensNothing(t *testing.T) {
	root := home(t)
	fake := newFake()
	jobs, _ := newCore(fake)
	refused(t, runJob(jobs, root, "y", []string{"true"}, false, false, "nowhere"), "no fake workspace 'nowhere'")
	if len(fake.CallsNamed("open_pane")) > 0 || jobs.Store.ReadRecord("y") != nil {
		t.Fatal("something was opened or recorded")
	}
}

// test_the_wait_log_is_private
func TestTheWaitLogIsPrivate(t *testing.T) {
	root := home(t)
	t.Setenv("PATH", "/nonexistent")
	old := unix.Umask(0o022)
	jobs, _ := newCore(newFake())
	jobs.WakeCodex("thread-1", "outcome")
	unix.Umask(old)
	path := filepath.Join(root, "state/loomux-job/fake/wait.log")
	text, _ := os.ReadFile(path)
	contains(t, string(text), "codex queue --thread thread-1 failed")
	info, _ := os.Stat(path)
	want(t, info.Mode().Perm(), os.FileMode(0o600))
}

// test_a_codex_wake_that_fails_is_a_notice_and_never_spooled
func TestACodexWakeThatFailsIsANoticeAndNeverSpooled(t *testing.T) {
	root := home(t)
	t.Setenv("PATH", "/nonexistent")
	fake := newFake()
	jobs, _ := newCore(fake)
	spool := filepath.Join(root, "state/lane/notices.jsonl")
	jobs.WakeCodex("thread-1", "outcome line")
	want(t, fake.Notices, []fakes.Notice{{Title: "loomux-job wait could not wake Codex thread thread-1",
		Body: "outcome line", Sound: "request"}})
	if _, err := os.Stat(spool); err == nil {
		t.Fatal("spooled")
	}
	lock := filepath.Join(root, "state/lane-guard/lock")
	os.MkdirAll(filepath.Dir(lock), 0o755)
	handle, _ := os.OpenFile(lock, os.O_CREATE|os.O_RDWR, 0o644)
	unix.Flock(int(handle.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	jobs.WakeCodex("thread-1", "outcome line")
	handle.Close()
	if _, err := os.Stat(spool); err == nil {
		t.Fatal("spooled under an older guard's lock")
	}
	text, _ := os.ReadFile(filepath.Join(root, "state/loomux-job/fake/wait.log"))
	want(t, strings.Count(string(text), "codex queue --thread thread-1 failed"), 2)
}
