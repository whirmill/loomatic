package lane

// The fixture of tools/mux/tests/lane/test_lane_core.py's LaneTests: the fake herdr CLI (FAKE_HERDR_CLI, its calls in
// FAKE_LOG) and codex (FAKE_CODEX) on PATH, `lane` (this test binary) on Herdr, polling (no event bus).

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

type herdrCLIFixture struct {
	t                       *testing.T
	base, bin, calls, state string
	laneBin                 string
	extra                   []string
}

func newHerdrCLIFixture(t *testing.T) *herdrCLIFixture {
	base := gokit.Home(t)
	f := &herdrCLIFixture{t: t, base: base, bin: base + "/bin", calls: base + "/calls.log", state: base + "/state"}
	os.MkdirAll(f.bin, 0o755)
	writeScript(t, f.bin+"/herdr", fakeHerdrCLI)
	writeScript(t, f.bin+"/codex", fakeCodex)
	f.laneBin = installLane(t, f.bin)
	return f
}

func (f *herdrCLIFixture) env(extra ...string) []string {
	base := []string{"LOOMUX_BACKEND=herdr", "PATH=" + gokit.SystemPath(f.bin), "FAKE_LOG=" + f.calls, "XDG_STATE_HOME=" + f.state,
		"FAKE_WAIT=done", "CODEX_HOME=" + f.base + "/codex-home", "HERDR_SOCKET_PATH=" + f.base + "/no-herdr.sock",
		"HERDR_PANE_ID=w9:p9", fmt.Sprintf("FAKE_SHELL_PID=%d", shellStandIn()), fmt.Sprintf("FAKE_REX_OWNER=%d", os.Getpid()),
		testChildEnv + "=1"}
	return gokit.With(withoutKeys(gokit.Env(f.t), "CODEX_THREAD_ID", "CLAUDE_CODE_SESSION_ID", "LOOMATIC_LANE"),
		append(append(base, f.extra...), extra...)...)
}

// withoutKeys is environ without the variables named (the Python fixtures' env.pop of the caller's harness ones).
func withoutKeys(environ []string, keys ...string) []string {
	var kept []string
	for _, entry := range environ {
		key, _, _ := strings.Cut(entry, "=")
		if !contains(keys, key) {
			kept = append(kept, entry)
		}
	}
	return kept
}

// lane runs `lane <args>` on Herdr (bounded by 30 s, as the Python's).
func (f *herdrCLIFixture) lane(args []string, extra ...string) laneRun {
	f.t.Helper()
	return runProgram(f.t, f.laneBin, args, f.env(extra...))
}

func (f *herdrCLIFixture) lines() []string {
	text := strings.TrimRight(fileText(f.calls), "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

func (f *herdrCLIFixture) log(lane string) string {
	return fileText(f.state + "/lane/" + lane + "/.meta/log")
}

// recordPath is where target's assignment record is ("" for none).
func (f *herdrCLIFixture) recordPath(target string) string {
	var found []string
	filepath.Walk(f.state+"/lane", func(path string, info os.FileInfo, err error) error {
		if err == nil && info.Name() == "assignment.json" {
			found = append(found, path)
		}
		return nil
	})
	sort.Strings(found)
	for _, path := range found {
		record := map[string]any{}
		json.Unmarshal([]byte(fileText(path)), &record)
		if record["target"] == target {
			return path
		}
	}
	return ""
}

func (f *herdrCLIFixture) record(target string) map[string]any {
	record := map[string]any{}
	if path := f.recordPath(target); path != "" {
		json.Unmarshal([]byte(fileText(path)), &record)
	}
	return record
}

// newTask is `send <lane> <text> --new-result --no-wait`: the result file the record names now; the calls log
// starts afresh after it.
func (f *herdrCLIFixture) newTask(lane, text string, extra ...string) string {
	f.t.Helper()
	if text == "" {
		text = "task"
	}
	if sent := f.lane([]string{"send", lane, text, "--no-wait", "--new-result"}, extra...); sent.code != 0 {
		f.t.Fatal(sent)
	}
	os.Remove(f.calls)
	return f.record(lane)["result_path"].(string)
}

func (f *herdrCLIFixture) waitPids() []string {
	var found []string
	filepath.Walk(f.state+"/lane", func(path string, info os.FileInfo, err error) error {
		if err == nil && strings.HasPrefix(info.Name(), "wait-") && strings.HasSuffix(info.Name(), ".pid") {
			found = append(found, path)
		}
		return nil
	})
	sort.Strings(found)
	return found
}

// identityCalls are the herdr calls a send to a bare agent makes first, for its assignment record's key.
func identityCalls(agent string) []string {
	return []string{"herdr agent get " + agent, "herdr pane process-info --pane w1:p1"}
}

func waitFor15(condition func() bool) { waitUntil(15*time.Second, condition) }

// spawn starts `lane <args>` in the background (killed with the test).
func (f *herdrCLIFixture) spawn(args []string, extra ...string) *spawned {
	f.t.Helper()
	return spawnProgram(f.t, f.laneBin, args, f.env(extra...), false)
}

// spawnProgram starts program in the background (in a session of its own with setsid), killed with the test.
func spawnProgram(t *testing.T, program string, args, environ []string, setsid bool) *spawned {
	t.Helper()
	s := &spawned{done: make(chan error, 1)}
	s.command = exec.Command(program, args...)
	s.command.Env = environ
	s.command.Stdout, s.command.Stderr = &s.out, &s.errOut
	if setsid {
		s.command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	}
	if err := s.command.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { s.done <- s.command.Wait() }()
	t.Cleanup(func() { s.stop(t, setsid) })
	return s
}

// stop kills the spawned run and everything it started (in its session when it ran setsid, else in the group it may
// have made its own) and reaps it, before the test's temporary directories are removed: a lane still writing its
// state there made that removal fail ("directory not empty", #425).
func (s *spawned) stop(t *testing.T, setsid bool) {
	t.Helper()
	pid := s.command.Process.Pid
	if setsid {
		syscall.Kill(-pid, syscall.SIGKILL)
	}
	s.command.Process.Kill()
	select {
	case err := <-s.done:
		s.done <- err
	case <-time.After(10 * time.Second):
		t.Errorf("spawned %v (pid %d) not reaped 10 s after its kill", s.command.Args, pid)
	}
	stopProcesses(t, pid, setsid, 10*time.Second)
}

// laneInput runs `lane <args>` with input on its stdin.
func (f *herdrCLIFixture) laneInput(input string, args []string, extra ...string) laneRun {
	f.t.Helper()
	command := exec.Command(f.laneBin, args...)
	command.Env = f.env(extra...)
	command.Stdin = strings.NewReader(input)
	var out, errOut strings.Builder
	command.Stdout, command.Stderr = &out, &errOut
	err := command.Run()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	}
	return laneRun{code, out.String(), errOut.String()}
}
