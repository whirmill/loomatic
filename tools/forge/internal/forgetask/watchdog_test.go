package forgetask

// The Go watchdog (watchdog.go) on fakes: RemoteSupervisorTests' cases (supervisor_test.go runs them on the legacy
// Python watchdog), one to one on its seams (a fake monotonic clock, ps, killpg, anchor and command), with its input
// checks, its command line and protocol, and finish's side of it: the command line it sends, the legacy fallback on
// exit 127 or 2, a dropped connection and protocol-unsupported.

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

const (
	ownRow    = "10 10 Ss\n"
	liveRow   = "30 20 S\n"
	zombieRow = "30 20 Z+\n"
)

type fakeProc struct {
	pid   int
	calls []string
	wait  func(timeout float64) (int, error)
}

func (p *fakeProc) Pid() int    { return p.pid }
func (p *fakeProc) Poll()       { p.calls = append(p.calls, "poll") }
func (p *fakeProc) Kill() error { p.calls = append(p.calls, "kill"); return nil }
func (p *fakeProc) CloseStdin() { p.calls = append(p.calls, "close") }
func (p *fakeProc) Wait(timeout float64) (int, error) {
	p.calls = append(p.calls, "wait")
	if p.wait == nil {
		return 0, nil
	}
	return p.wait(timeout)
}

type signalled struct {
	pgid int
	sig  syscall.Signal
}

// watchdogCase is a watchdog on fakes: the clock advances only through sleep and the fakes; each ps call takes
// 0.25 s and answers the next snapshot (an error: ps failed).
type watchdogCase struct {
	t         *testing.T
	w         *watchdog
	clock     float64
	anchor    *fakeProc
	child     *fakeProc
	started   []string // "anchor", "child <path> <pgid>"
	snapshots []any    // string or error
	psCalls   int
	signals   []signalled
	sha       string
}

func newWatchdogCase(t *testing.T) *watchdogCase {
	c := &watchdogCase{t: t, anchor: &fakeProc{pid: 20}, child: &fakeProc{pid: 30}, sha: strings.Repeat("a", 40)}
	home := t.TempDir()
	c.w = &watchdog{
		now: func() float64 { return c.clock },
		sleep: func(delay float64) {
			if delay < 0 {
				t.Fatalf("sleep(%v)", delay)
			}
			c.clock += delay
		},
		run: c.run,
		killpg: func(pgid int, sig syscall.Signal) error {
			// The group stays pinned: the anchor is never waited for, polled or killed before the last signal.
			equal(t, pgid, c.anchor.pid)
			equal(t, c.anchor.calls, []string(nil))
			c.signals = append(c.signals, signalled{pgid, sig})
			return nil
		},
		anchor: func() (watchdogProc, error) { c.started = append(c.started, "anchor"); return c.anchor, nil },
		child: func(path, command string, pgid int, out logFile) (watchdogProc, error) {
			c.started = append(c.started, fmt.Sprintf("child %s %d", path, pgid))
			return c.child, nil
		},
		open: func(path string) (logFile, error) { return os.OpenFile(path, os.O_WRONLY|os.O_CREATE, 0o600) },
		home: func() (string, error) { return home, nil },
		pid:  func() int { return 10 },
		pgrp: func() int { return 10 },
	}
	return c
}

func (c *watchdogCase) run(argv []string, timeout float64) ([]byte, int, error) {
	if argv[0] == "git" {
		return []byte(c.sha + "\n"), 0, nil
	}
	equal(c.t, argv, []string{"ps", "-A", "-o", "pid=", "-o", "pgid=", "-o", "state="})
	equal(c.t, timeout, 1.0)
	c.clock += 0.25
	c.psCalls++
	if len(c.snapshots) == 0 {
		c.t.Fatal("ps called once more than expected")
	}
	snapshot := c.snapshots[0]
	c.snapshots = c.snapshots[1:]
	if err, isErr := snapshot.(error); isErr {
		return nil, 0, err
	}
	return []byte(snapshot.(string)), 0, nil
}

func (c *watchdogCase) observe(snapshots ...any) { c.snapshots = snapshots }

func (c *watchdogCase) supervise(timeout, grace float64) string {
	c.t.Helper()
	status, err := c.w.superviseCommand(".", "command", timeout, grace, nil)
	must(c.t, err)
	return status
}

func (c *watchdogCase) payload() string {
	return fmt.Sprintf(`[%q, ["."], "command", 900, 60]`, c.sha)
}

var termThenKill = []signalled{{20, syscall.SIGTERM}, {20, syscall.SIGKILL}}

func TestWatchdogCommandReturningAtDeadlineKeepsItsExitStatus(t *testing.T) {
	c := newWatchdogCase(t)
	c.child.wait = func(timeout float64) (int, error) { c.clock += timeout; return 17, nil }
	c.observe(ownRow + "20 20 S\n" + zombieRow) // the anchor itself and a zombie are not live members
	equal(t, c.supervise(900, 60), "exit 17")
	equal(t, c.clock, 900.25)
	equal(t, c.psCalls, 1)
	equal(t, len(c.signals), 0)
}

func TestWatchdogLiveDescendantAtDeadlineIsSignalledWithAnchorPinned(t *testing.T) {
	c := newWatchdogCase(t)
	c.child.wait = func(timeout float64) (int, error) { c.clock += timeout; return 0, nil }
	live := ownRow + liveRow
	c.observe(live, live, ownRow+zombieRow)
	equal(t, c.supervise(900, 0.25), "timeout-kill")
	equal(t, c.signals, termThenKill)
	equal(t, c.started, []string{"anchor", "child . 20"}) // the command runs in the anchor's group
	equal(t, c.anchor.calls, []string{"close", "kill", "wait"})
	equal(t, c.child.calls, []string{"wait", "poll"})
}

func TestWatchdogObserverLostAfterChildExitDoesNotPollUntilDeadline(t *testing.T) {
	c := newWatchdogCase(t)
	c.observe(errors.New("private ps diagnostics"))
	equal(t, c.supervise(900, 60), "observation-lost")
	equal(t, c.clock, 60.25)
	equal(t, c.psCalls, 1)
	equal(t, c.signals, termThenKill)
}

func TestWatchdogObserverLostDuringTermGraceDoesNotConfirmStop(t *testing.T) {
	c := newWatchdogCase(t)
	c.child.wait = func(timeout float64) (int, error) { c.clock += timeout; return 0, errTimedOut }
	c.observe("incomplete snapshot\n")
	equal(t, c.supervise(900, 60), "timeout-observation-lost")
	equal(t, c.clock, 960.0)
	equal(t, c.psCalls, 1)
	equal(t, c.signals, termThenKill)
}

func TestWatchdogNotDrainedByTheKillGraceIsUnconfirmed(t *testing.T) {
	c := newWatchdogCase(t)
	c.child.wait = func(timeout float64) (int, error) { c.clock += timeout; return 0, errTimedOut }
	live := ownRow + liveRow
	c.observe(live, live)
	equal(t, c.supervise(900, 0.25), "timeout-unconfirmed")
	equal(t, c.signals, termThenKill)
}

func TestWatchdogPreflightRejectsFailedOrInvalidPSWithoutLaunching(t *testing.T) {
	for _, invalid := range []any{errors.New("ps: not found"), errTimedOut, "", liveRow, ownRow + "30 20 INVALID\n",
		ownRow + "\n", ownRow + "x 10 S\n"} {
		c := newWatchdogCase(t)
		c.observe(invalid)
		equal(t, c.w.main(c.payload()), "observation-unavailable", invalid)
		equal(t, c.started, []string(nil), invalid)
		equal(t, len(c.signals), 0, invalid)
	}
}

type failingLog struct {
	bytes.Buffer
	failWrite, failClose bool
}

func (l *failingLog) Write(data []byte) (int, error) {
	if l.failWrite {
		return 0, errors.New("private log diagnostics")
	}
	return l.Buffer.Write(data)
}

func (l *failingLog) Close() error {
	if l.failClose {
		return errors.New("private log diagnostics")
	}
	return nil
}

func TestWatchdogLogFooterFailurePreservesStatusAndUsesAFixedWarning(t *testing.T) {
	want := map[string]string{"exit 3": "failed (exit 3)", "timeout-term": "was stopped (SIGTERM)"}
	for _, status := range []string{"exit 3", "timeout-term"} {
		for _, failWrite := range []bool{true, false} { // the footer's write, or the close
			c := newWatchdogCase(t)
			c.observe(ownRow)
			c.w.open = func(string) (logFile, error) { return &failingLog{failWrite: failWrite, failClose: !failWrite}, nil }
			c.w.supervise = func(string, string, float64, float64, logFile) (string, error) { return status, nil }
			got := c.w.main(c.payload())
			equal(t, got, status+" log-warning")
			a := newApp(Deps{Environ: []string{"HOME=/nonexistent"}})
			a.settings()
			a.sshHook = func(string, string, float64) (*result, error) {
				return &result{0, "private login output\nforge-task-post-merge " + got + "\n", "private transport output"}, nil
			}
			summary := a.machinePostMerge("fake", []string{"."}, c.sha, PostMerge{"command", 900})
			contains(t, summary, want[status])
			truth(t, strings.HasSuffix(summary, " (status footer may be incomplete)"), summary)
			notContains(t, summary, "private")
		}
	}
}

func TestWatchdogLogIsWrittenWithTheFooter(t *testing.T) {
	c := newWatchdogCase(t)
	c.observe(ownRow)
	c.w.supervise = func(_, _ string, _, _ float64, out logFile) (string, error) {
		_, err := out.Write([]byte("output\n"))
		return "exit 0", err
	}
	equal(t, c.w.main(c.payload()), "exit 0")
	home, _ := c.w.home()
	data, err := os.ReadFile(filepath.Join(home, ".cache/forge-task/post-merge-"+c.sha[:12]+".log"))
	must(t, err)
	equal(t, string(data), "output\n\n[forge-task] exit 0\n")
	// A supervisor that fails leaves its status to the footer: supervisor-error.
	c = newWatchdogCase(t)
	c.observe(ownRow)
	c.w.supervise = func(string, string, float64, float64, logFile) (string, error) {
		return "", errors.New("private start error")
	}
	equal(t, c.w.main(c.payload()), "supervisor-error")
	// No log, no command.
	c = newWatchdogCase(t)
	c.observe(ownRow)
	c.w.open = func(string) (logFile, error) { return nil, errors.New("private open error") }
	equal(t, c.w.main(c.payload()), "log")
	equal(t, c.started, []string(nil))
}

func TestWatchdogTakesTheFirstCheckoutAtTheMergeWithinTenSeconds(t *testing.T) {
	c := newWatchdogCase(t)
	var probed []string
	other := strings.Repeat("b", 40)
	c.w.run = func(argv []string, timeout float64) ([]byte, int, error) {
		if argv[0] == "ps" {
			return c.run(argv, timeout)
		}
		equal(t, argv[:2], []string{"git", "-C"})
		equal(t, argv[3:], []string{"rev-parse", "--verify", "HEAD"})
		probed = append(probed, argv[2])
		switch argv[2] {
		case "gone":
			return nil, 128, nil
		case "other":
			return []byte(other + "\n"), 0, nil
		}
		return []byte(" " + c.sha + "\r\n"), 0, nil
	}
	c.observe(ownRow)
	c.w.supervise = func(path, _ string, _, _ float64, _ logFile) (string, error) {
		equal(t, path, "here")
		return "exit 0", nil
	}
	equal(t, c.w.main(fmt.Sprintf(`[%q, ["gone", "other", "here", "later"], "command", 900, 60]`, c.sha)), "exit 0")
	equal(t, probed, []string{"gone", "other", "here"})
	// None at the merge: no-checkout, nothing launched; a probe that cannot run or times out, or the 10 s spent:
	// checkout-probe.
	c = newWatchdogCase(t)
	c.sha = other
	c.w.run = func(argv []string, timeout float64) ([]byte, int, error) {
		return []byte(strings.Repeat("c", 40)), 0, nil
	}
	equal(t, c.w.main(c.payload()), "no-checkout")
	equal(t, c.w.main(fmt.Sprintf(`[%q, [], "command", 900, 60]`, c.sha)), "no-checkout")
	for _, err := range []error{errTimedOut, errors.New("git: not found")} {
		c.w.run = func([]string, float64) ([]byte, int, error) { return nil, 0, err }
		equal(t, c.w.main(c.payload()), "checkout-probe")
	}
	var timeouts []float64
	c.w.run = func(argv []string, timeout float64) ([]byte, int, error) {
		timeouts = append(timeouts, timeout)
		c.clock += 6
		return nil, 128, nil
	}
	equal(t, c.w.main(fmt.Sprintf(`[%q, ["a", "b", "c"], "command", 900, 60]`, c.sha)), "checkout-probe")
	equal(t, timeouts, []float64{10, 4})
	equal(t, c.started, []string(nil))
}

func TestWatchdogRejectsInvalidInputWithoutRunningAnything(t *testing.T) {
	sha := strings.Repeat("a", 40)
	for _, payload := range []string{
		"", "not json", "{}", `"` + sha + `"`, fmt.Sprintf(`[%q, ["."], "command", 900]`, sha),
		fmt.Sprintf(`[%q, ["."], "command", 900, 60, 1]`, sha),
		fmt.Sprintf(`[%q, ["."], "command", 900, 60]`, strings.Repeat("A", 40)),
		fmt.Sprintf(`[%q, ["."], "command", 900, 60]`, sha[:39]),
		fmt.Sprintf(`[%q, ["."], "command", 900, 60]`, strings.Repeat("a", 50)),
		fmt.Sprintf(`[%q, ".", "command", 900, 60]`, sha),
		fmt.Sprintf(`[%q, [""], "command", 900, 60]`, sha),
		fmt.Sprintf(`[%q, ["a\u0000b"], "command", 900, 60]`, sha),
		fmt.Sprintf(`[%q, [1], "command", 900, 60]`, sha),
		fmt.Sprintf(`[%q, ["."], " \t\n", 900, 60]`, sha),
		fmt.Sprintf(`[%q, ["."], "a\u0000b", 900, 60]`, sha),
		fmt.Sprintf(`[%q, ["."], 7, 900, 60]`, sha),
		fmt.Sprintf(`[%q, ["."], "command", 0, 60]`, sha),
		fmt.Sprintf(`[%q, ["."], "command", 3600.5, 60]`, sha),
		fmt.Sprintf(`[%q, ["."], "command", true, 60]`, sha),
		fmt.Sprintf(`[%q, ["."], "command", "900", 60]`, sha),
		fmt.Sprintf(`[%q, ["."], "command", 900, 0]`, sha),
		fmt.Sprintf(`[%q, ["."], "command", 900, -1]`, sha),
		fmt.Sprintf(`[%q, ["."], "command", 900, 1e999]`, sha),
		fmt.Sprintf(`[%q, ["."], %q, 900, 60]`, sha, strings.Repeat("x", watchdogPayloadMax)),
	} {
		c := newWatchdogCase(t)
		c.w.run = func(argv []string, _ float64) ([]byte, int, error) {
			t.Fatalf("%s ran for %q", argv[0], payload)
			return nil, 0, nil
		}
		equal(t, c.w.main(payload), "invalid", payload)
	}
	// The bounds themselves, a 64-hex merge commit and floats pass.
	for _, payload := range []string{fmt.Sprintf(`[%q, ["."], "command", 3600, 0.5]`, sha),
		fmt.Sprintf(`[%q, ["."], "command", 0.25, 3600.0]`, strings.Repeat("f", 64))} {
		c := newWatchdogCase(t)
		c.sha = strings.Repeat("0", 40) // no checkout at it: the input passed
		equal(t, c.w.main(payload), "no-checkout", payload)
	}
}

func watchdogCLI(args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := Main(append([]string{watchdogCommand}, args...), Deps{Stdout: &stdout, Stderr: &stderr})
	return code, stdout.String(), stderr.String()
}

func TestTheWatchdogCommandLineAndProtocol(t *testing.T) {
	code, stdout, _ := watchdogCLI("--protocol", "2", "[]")
	equal(t, [2]any{code, stdout}, [2]any{69, "\nforge-task-post-merge protocol-unsupported\n"})
	code, stdout, _ = watchdogCLI("--protocol", "2", "--some-later-flag")
	equal(t, [2]any{code, stdout}, [2]any{69, "\nforge-task-post-merge protocol-unsupported\n"})
	code, stdout, _ = watchdogCLI("--protocol", "1")
	equal(t, [2]any{code, stdout}, [2]any{0, "\nforge-task-post-merge invalid\n"})
	code, stdout, _ = watchdogCLI("--daemon", "--protocol", "1", "not json")
	equal(t, [2]any{code, stdout}, [2]any{0, "forge-task-post-merge invalid\n"})
	for _, args := range [][]string{{}, {"--help"}, {"1"}, {"--anchor", "x"}, {"--daemon"}} {
		code, stdout, stderr := watchdogCLI(args...)
		equal(t, code, 64, args)
		equal(t, stdout, "", args)
		contains(t, stderr, "not for direct use")
	}
	// Hidden: the help names the six commands only.
	var stdout2 bytes.Buffer
	equal(t, Main([]string{"--help"}, Deps{Stdout: &stdout2, Stderr: &stdout2}), 0)
	notContains(t, stdout2.String(), watchdogCommand)
}

func TestTheLauncherNeverExitsWithTheCodesThatMeanNoWatchdog(t *testing.T) {
	// finish reads exit 127 (no forge-task) and 2 (a forge-task without the subcommand, or a Go panic) as a target
	// without the watchdog and falls back to the legacy one, which would run the command a second time.
	for code, want := range map[int]int{0: 0, 1: 1, 2: 70, 127: 70, 69: 69, -9: 247, -15: 241} {
		equal(t, launcherCode(code), want, code)
	}
}

// postMergeCalls is machinePostMerge with sshHook answering answers in turn: the line and the scripts sent.
func postMergeCalls(t *testing.T, command string, answers ...any) (string, []string) {
	t.Helper()
	a := newApp(Deps{Environ: []string{"HOME=/nonexistent"}})
	a.settings()
	var scripts []string
	a.sshHook = func(_, script string, _ float64) (*result, error) {
		scripts = append(scripts, script)
		if len(answers) == 0 {
			t.Fatalf("ssh call %d: %s", len(scripts), script)
		}
		answer := answers[0]
		answers = answers[1:]
		if err, isErr := answer.(error); isErr {
			return nil, err
		}
		return answer.(*result), nil
	}
	line := a.machinePostMerge("user@m1", []string{"/src/o/r"}, strings.Repeat("a", 40), PostMerge{command, 900})
	return line, scripts
}

func TestFinishSendsOnlyTheWatchdogCommandLineAndABoundedPayload(t *testing.T) {
	sha := strings.Repeat("a", 40)
	line, scripts := postMergeCalls(t, "installer/sync install --yes", &result{0, "motd\nforge-task-post-merge exit 0\n", ""})
	equal(t, line, "post-merge ok; log ~/.cache/forge-task/post-merge-aaaaaaaaaaaa.log")
	equal(t, scripts, []string{"command -v forge-task >/dev/null || exit 127; exec forge-task __post-merge-watchdog " +
		"--protocol 1 '[\"" + sha + "\", [\"/src/o/r\"], \"installer/sync install --yes\", 900.0, 60.0]'"})
	// Over the bound: nothing is sent.
	line, scripts = postMergeCalls(t, strings.Repeat("x", watchdogPayloadMax))
	equal(t, line, "post-merge skipped (supervisor input over 65536 bytes)")
	equal(t, len(scripts), 0)
}

func TestFinishFallsBackToTheLegacyWatchdogOnlyWithoutTheSubcommand(t *testing.T) {
	log := "log ~/.cache/forge-task/post-merge-aaaaaaaaaaaa.log"
	ok := &result{0, "\nforge-task-post-merge exit 0\n", ""}
	for _, entry := range []struct {
		code int
		why  string
	}{{127, "forge-task not installed there"}, {2, "forge-task there has no watchdog"}} {
		line, scripts := postMergeCalls(t, "true", &result{entry.code, "", "zsh: private"}, ok)
		equal(t, line, "post-merge via the legacy Python watchdog ("+entry.why+"); post-merge ok; "+log)
		equal(t, len(scripts), 2)
		contains(t, scripts[1], remotePostMergeLauncher[1:40])
		contains(t, scripts[1], `py="$HOME/.local/lib/loomatic/python3"`)
		// The legacy run's own answers, its connection included.
		line, _ = postMergeCalls(t, "true", &result{entry.code, "", ""}, &result{0, "forge-task-post-merge python\n", ""})
		equal(t, line, "post-merge via the legacy Python watchdog ("+entry.why+"); post-merge skipped (target needs "+
			"Python 3.11+)")
		truth(t, postMergeSkipped(line))
		line, _ = postMergeCalls(t, "true", &result{entry.code, "", ""}, stopf("private transport diagnostics"))
		equal(t, line, "post-merge via the legacy Python watchdog ("+entry.why+"); post-merge unconfirmed (SSH failed "+
			"or timed out; "+log+")")
		truth(t, !postMergeSkipped(line))
	}
	// Any other answer is the watchdog's: no second run of the command.
	for _, answer := range []any{&result{1, "", ""}, &result{70, "", ""}, &result{126, "", ""}, &result{255, "", ""},
		stopf("private transport diagnostics"), &result{2, "\nforge-task-post-merge exit 2\n", ""},
		&result{127, "\nforge-task-post-merge exit 127\n", ""}} {
		_, scripts := postMergeCalls(t, "true", answer)
		equal(t, len(scripts), 1, answer)
	}
	line, _ := postMergeCalls(t, "true", stopf("private transport diagnostics"))
	equal(t, line, "post-merge unconfirmed (SSH failed or timed out; "+log+")")
	line, _ = postMergeCalls(t, "true", &result{2, "\nforge-task-post-merge exit 2\n", ""})
	equal(t, line, "post-merge unconfirmed (no supervisor status; "+log+")")
}

func TestFinishReportsAWatchdogProtocolTheTargetDoesNotSpeak(t *testing.T) {
	for _, code := range []int{69, 0} {
		line, scripts := postMergeCalls(t, "true", &result{code, "\nforge-task-post-merge protocol-unsupported\n", ""})
		equal(t, line, "post-merge skipped (target forge-task does not speak watchdog protocol 1; update Loomatic there)")
		equal(t, len(scripts), 1)
		truth(t, postMergeSkipped(line))
	}
}

func TestALegacySkippedPostMergeKeepsItsReason(t *testing.T) {
	line := "~/Sources/o/r: main is current; " + legacyWatchdog + "forge-task not installed there); post-merge skipped " +
		"(no checkout there is at the merge)"
	equal(t, skipReason(line), "the post-merge command was skipped: no checkout there is at the merge")
	truth(t, postMergeSkipped(legacyWatchdog+"forge-task there has no watchdog); post-merge skipped (log)"))
	truth(t, !postMergeSkipped(legacyWatchdog+"forge-task there has no watchdog); post-merge ok; log x"))
	truth(t, postMergeSkipped("post-merge skipped (x)"))
}

func TestAFinishOnALegacyMachineSaysSoAndStillSyncs(t *testing.T) {
	needPython(t)
	f := newFixture(t)
	base := f.machines([]machineSpec{{"m1", "Sources/o/r", true}}, nil)
	f.withoutForgeTask()
	f.postMerge(`pwd >> "$HOME/post-merge-ran"`, 60)
	result := f.finish()
	code(t, result, 0)
	merged := f.mergedOID()
	contains(t, result.stdout, "Machine  m1: ~/Sources/o/r: main fast-forwarded 3 commits (origin/main); "+legacyWatchdog+
		"forge-task not installed there); post-merge ok; log ~/.cache/forge-task/post-merge-"+merged[:12]+".log\n")
	equal(t, strings.Fields(f.read(filepath.Join(base, "home-m1/post-merge-ran"))),
		[]string{filepath.Join(base, "home-m1/Sources/o/r")})
}
