package lane

// tools/mux/tests/lane/test_lane_core.py's LaneTests, part 2: stops, replacements, flags and wakes.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tools/loomux/internal/pyjson"
)

func TestAnAgentGetStoppedByAReplacementIsTheWaitStopped(t *testing.T) {
	f := newHerdrCLIFixture(t)
	os.Rename(f.bin+"/herdr", f.bin+"/herdr-real")
	writeScript(t, f.bin+"/herdr", "#!/bin/sh\nif [ \"$1 $2\" = \"agent get\" ] && [ -n \"$FAKE_GET_STOP\" ]; then\n"+
		"  n=$(($(cat \"$FAKE_GET_STOP.count\" 2>/dev/null || echo 0) + 1)); echo $n > \"$FAKE_GET_STOP.count\"\n"+
		"  if [ $n -ge 2 ]; then printf '{\"pid\": %s, \"by\": \"lane wait\"}' \"$PPID\" > \"$FAKE_GET_STOP\"; kill -TERM $$; fi\nfi\n"+
		"if [ -n \"$FAKE_STDIN_PROBE\" ]; then cat >> \"$FAKE_STDIN_PROBE\"; fi\n"+
		"exec \""+f.bin+"/herdr-real\" \"$@\"\n")
	f.newTask("lane-g", "")
	record := f.recordPath("lane-g")
	done := f.lane([]string{"wait", "lane-g", "--foreground"}, "FAKE_GET_STOP="+filepath.Join(filepath.Dir(record),
		"wait-w9:p9.replaced"))
	if done.code != 5 || !strings.Contains(done.stdout, "replaced by a newer `lane wait`") ||
		!strings.Contains(f.log("lane-g"), "stopped by SIGTERM") {
		t.Fatalf("%s\n%s", done, f.log("lane-g"))
	}
	probe := f.base + "/stdin-probe"
	f.laneInput("the coordinator's stdin\n", []string{"wait", "lane-p", "--foreground", "--timeout-min", "0.01"},
		"FAKE_STDIN_PROBE="+probe)
	if !exists(probe) || fileText(probe) != "" {
		t.Errorf("probe %q (exists %v)", fileText(probe), exists(probe))
	}
}

func TestAHerdrCallKilledOnItsOwnIsTheWaitFailing(t *testing.T) {
	f := newHerdrCLIFixture(t)
	for _, mode := range []string{"alone", "other"} {
		lane := "lane-" + mode
		done := f.lane([]string{"wait", lane, "--foreground"}, "FAKE_STOP="+mode, "FAKE_SHELL_PID=")
		if done.code != 0 || !strings.Contains(done.stdout, "Herdr lane "+lane+": the wait failed (exit -15)") ||
			strings.Contains(done.stdout+f.log(lane), "stopped") {
			t.Errorf("%s: %s\n%s", mode, done, f.log(lane))
		}
	}
}

func TestASecondStopSignalDuringTheStopIsTheSameStop(t *testing.T) {
	f := newHerdrCLIFixture(t)
	release := f.base + "/release"
	wait := f.spawn([]string{"wait", "lane-n", "--foreground"}, "FAKE_HOLD="+release, "FAKE_STOP=replaced", "FAKE_SHELL_PID=")
	waitFor15(func() bool {
		for _, line := range f.lines() {
			if strings.HasSuffix(line, "--timeout 3600000") {
				return true
			}
		}
		return false
	})
	if !exists(f.state + "/lane/lane-n/.meta/pid") {
		t.Fatal("not armed")
	}
	holder := holdLock(t, f.state+"/lane")
	writeScript(t, release, "")
	waitFor15(func() bool { return strings.Contains(f.log("lane-n"), "replaced by a newer") })
	wait.command.Process.Signal(syscall.SIGTERM)
	holder.release()
	done := wait.wait(t, 30*time.Second)
	log := f.log("lane-n")
	if done.code != 5 || !strings.Contains(done.stdout, "replaced by a newer `lane wait`") ||
		strings.Contains(log, "this wait was stopped") || strings.Count(log, "stopped by") != 1 {
		t.Errorf("%s\n%s", done, log)
	}
}

func TestAStoppedForegroundWaitSaysSoAndEndsItsHerdrCall(t *testing.T) {
	f := newHerdrCLIFixture(t)
	child := f.spawn([]string{"wait", "lane-k", "--foreground"}, "FAKE_DELAY=30")
	waitFor15(func() bool {
		for _, line := range f.lines() {
			if strings.HasSuffix(line, "--timeout 3600000") {
				return true
			}
		}
		return false
	})
	child.command.Process.Signal(syscall.SIGTERM)
	done := child.wait(t, 10*time.Second)
	sleeping, _ := exec.Command("pgrep", "-f", f.bin+"/herdr agent wait lane-k").Output()
	if done.code != 0 || !strings.Contains(done.stdout, "this wait was stopped. Not a lane result: re-arm with lane wait lane-k") ||
		strings.TrimSpace(string(sleeping)) != "" ||
		!strings.Contains(f.log("lane-k"), "stopped by SIGTERM: Herdr lane lane-k: this wait was stopped") || len(f.waitPids()) != 0 {
		t.Errorf("%s pgrep %q\n%s", done, sleeping, f.log("lane-k"))
	}
}

func TestAStalePidFileIsNoArmedWaitAndIsRemoved(t *testing.T) {
	f := newHerdrCLIFixture(t)
	sleeper := exec.Command("/bin/sh", "-c", "sleep 60", "lane", "wait", "lane-p2")
	sleeper.Start()
	defer func() { sleeper.Process.Kill(); sleeper.Wait() }()
	pidFile := f.state + "/lane/lane-p/.meta/pid"
	os.MkdirAll(filepath.Dir(pidFile), 0o755)
	writeJSONFile(t, pidFile, map[string]any{"pid": sleeper.Process.Pid, "until_file": nil})
	done := f.lane([]string{"wait", "lane-p", "--foreground", "--timeout-min", "0.02"}, "FAKE_SHELL_PID=")
	if done.code != 0 || !processAlive(sleeper.Process.Pid) || strings.Contains(f.log("lane-p"), "replaced the earlier wait") ||
		exists(pidFile) {
		t.Errorf("%s\n%s", done, f.log("lane-p"))
	}
}

func TestASendReplacesAWaitAndKeepsItsResultFile(t *testing.T) {
	f := newHerdrCLIFixture(t)
	result := f.newTask("lane-q", "")
	first := f.spawn([]string{"wait", "lane-q", "--foreground"})
	waitFor15(func() bool { return strings.Contains(strings.Join(f.lines(), "\n"), "--until blocked") })
	second := f.lane([]string{"send", "lane-q", "also fix the docs", "--foreground"}, "FAKE_RESULT_FILE="+result,
		"FAKE_RESULT_TEXT=RESULT: done")
	done := first.wait(t, 10*time.Second)
	if done.code != 5 || !strings.Contains(done.stdout, "replaced by a newer `lane send`, which carries on") ||
		!strings.Contains(done.stdout, "not an event, ignore it") ||
		!strings.Contains(second.stdout, result+" ends with 'RESULT: done'. The lane is done.") {
		t.Errorf("%s\n%s", done, second)
	}
}

func TestClaudeCodeWaitsInTheForegroundWithoutFlags(t *testing.T) {
	f := newHerdrCLIFixture(t)
	done := f.lane([]string{"wait", "lane-l"}, "CLAUDE_CODE_SESSION_ID=session")
	if done.code != 0 || !strings.Contains(done.stdout, "Herdr lane lane-l settled: done.") {
		t.Fatal(done)
	}
	for _, line := range f.lines() {
		if strings.HasPrefix(line, "codex") {
			t.Fatalf("%q", f.lines())
		}
	}
	f.lane([]string{"wait", "lane-l", "--no-detach"}, "CLAUDE_CODE_SESSION_ID=session", "CODEX_THREAD_ID=t")
	if lines := f.lines(); !strings.HasPrefix(lines[len(lines)-1], "codex queue --thread t") {
		t.Errorf("%q", lines)
	}
}

func TestSendFileSubmitsTheFileTextSoQuotingNeverBreaks(t *testing.T) {
	f := newHerdrCLIFixture(t)
	prompt := f.base + "/prompt.md"
	os.WriteFile(prompt, []byte("Don't stop: it's \"quoted\", $HOME and `ticks`.\n\n"), 0o644)
	done := f.lane([]string{"send", "lane-q", "--file", prompt, "--foreground"})
	lines := f.lines()
	if done.code != 0 || strings.Join(lines[:2], "|") != strings.Join(identityCalls("lane-q"), "|") ||
		lines[2] != "herdr agent prompt lane-q Don't stop: it's \"quoted\", $HOME and `ticks`. --wait --until working "+
			"--until blocked --timeout 60000" || !strings.Contains(done.stdout, "settled: done") {
		t.Errorf("%s\n%q", done, lines)
	}
}

func TestSendTakesTheTextOrAFileNeverBothOrNeither(t *testing.T) {
	f := newHerdrCLIFixture(t)
	prompt, empty := f.base+"/prompt.md", f.base+"/empty.md"
	os.WriteFile(prompt, []byte("go"), 0o644)
	os.WriteFile(empty, []byte("\n  \n"), 0o644)
	for _, test := range []struct {
		args    []string
		message string
	}{{[]string{"lane-q", "text", "--file", prompt}, "exactly one"}, {[]string{"lane-q"}, "exactly one"},
		{[]string{"lane-q", "--file", empty}, "is empty"}, {[]string{"lane-q", "--file", f.base + "/missing.md"}, "No such file"}} {
		done := f.lane(append(append([]string{"send"}, test.args...), "--foreground"))
		if done.code != 2 || !strings.Contains(done.stderr, test.message) {
			t.Errorf("%v: %s", test.args, done)
		}
	}
	if len(f.lines()) != 0 {
		t.Errorf("%q", f.lines())
	}
}

func TestCloseOnDoneNeedsAResultFile(t *testing.T) {
	f := newHerdrCLIFixture(t)
	if done := f.lane([]string{"wait", "lane-o", "--foreground", "--close-on-done"}); done.code != 2 ||
		!strings.Contains(done.stderr, "--close-on-done needs a result file") {
		t.Error(done)
	}
}

func TestFailedWakeFallsBackToAHerdrNotification(t *testing.T) {
	f := newHerdrCLIFixture(t)
	f.lane([]string{"wait", "lane-c", "--thread", "t", "--no-detach"}, "FAKE_CODEX_EXIT=1")
	lines := f.lines()
	if !strings.HasPrefix(lines[len(lines)-1], "herdr notification show Lane lane-c needs its coordinator") {
		t.Fatalf("%q", lines)
	}
	f.lane([]string{"wait", "lane-c", "--thread", "t", "--no-detach"})
	lines = f.lines()
	if !strings.HasPrefix(lines[len(lines)-1], "codex queue --thread t --message Herdr lane lane-c settled") {
		t.Errorf("%q", lines[len(lines)-1])
	}
}

func TestWithoutThreadOrForegroundPointsToTheWakers(t *testing.T) {
	f := newHerdrCLIFixture(t)
	if done := f.lane([]string{"wait", "lane-d"}); done.code != 2 || !strings.Contains(done.stderr, "--foreground") ||
		len(f.lines()) != 0 {
		t.Error(done)
	}
}

func TestDetachedWaitOutlivesTheCaller(t *testing.T) {
	f := newHerdrCLIFixture(t)
	release := f.base + "/release"
	done := f.lane([]string{"send", "lane-e", "go", "--thread", "t"}, "FAKE_HOLD="+release)
	if done.code != 0 || !strings.Contains(done.stdout, "armed: lane send lane-e") {
		writeScript(t, release, "")
		t.Fatal(done)
	}
	waitFor15(func() bool { return len(f.waitPids()) > 0 })
	waits := map[int64]bool{}
	for _, path := range f.waitPids() {
		pid, _ := pyjson.Int(pyjson.ReadObject(path).Value("pid"))
		waits[pid] = true
	}
	holding := len(waits) > 0
	for pid := range waits {
		holding = holding && processAlive(int(pid))
	}
	codexEarly := false
	for _, line := range f.lines() {
		codexEarly = codexEarly || strings.HasPrefix(line, "codex")
	}
	writeScript(t, release, "")
	if !holding || codexEarly {
		t.Fatalf("holding %v codex %v", holding, codexEarly)
	}
	queued := func() bool {
		for _, line := range f.lines() {
			if strings.HasPrefix(line, "codex queue --thread t") {
				return true
			}
		}
		return false
	}
	waitFor15(queued)
	waitFor15(func() bool {
		for pid := range waits {
			if processAlive(int(pid)) {
				return false
			}
		}
		return true
	})
	if !queued() {
		t.Errorf("%q", f.lines())
	}
	for pid := range waits {
		if processAlive(int(pid)) {
			t.Errorf("%d still runs", pid)
		}
	}
}
