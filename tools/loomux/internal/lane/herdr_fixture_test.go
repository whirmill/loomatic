package lane

// The fixture of tools/mux/tests/lane/test_lane_core.py's LaneTests: the fake herdr CLI (FAKE_HERDR_CLI, its calls in
// FAKE_LOG) and codex (FAKE_CODEX) on PATH, `lane` (this test binary) on Herdr, polling (no event bus).

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
	inOSLayer(t)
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
	return spawnProgram(f.t, f.laneBin, args, f.env(extra...))
}

// spawnProgram starts program in the background in a session of its own (setsid), ended with the test (stop); its
// environment carries this run's mark (runMark) for that end, unless it names a test home of its own.
func spawnProgram(t *testing.T, program string, args, environ []string) *spawned {
	t.Helper()
	s := &spawned{done: make(chan error, 1)}
	s.command = exec.Command(program, args...)
	s.command.Env = environ
	if _, named := gokit.Lookup(environ, gokit.TestHome); !named && runMark() != "" {
		s.command.Env = append(slices.Clip(environ), runMark())
	}
	s.command.Stdout, s.command.Stderr = &s.out, &s.errOut
	s.command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := s.command.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { s.done <- s.command.Wait() }()
	t.Cleanup(func() { s.stop(t) })
	return s
}

// stop ends the spawned run and everything of its session (end) before the test's temporary directories are removed:
// a lane still writing its state there made that removal fail ("directory not empty", #425).
func (s *spawned) stop(t *testing.T) {
	t.Helper()
	if err := s.end(10 * time.Second); err != nil {
		t.Errorf("spawned %v: %v", s.command.Args, err)
	}
}

// end kills the run's session and reaps the run, then waits for the rest of its session that is this binary's to end
// (processesOf), up to timeout. While the run is unreaped its pid is its own, so the whole session goes first: a child
// that moved to a group of its own and holds the run's output pipes would keep its reap waiting. A run reaped before
// (one that ended during the test) is not trusted by its pid any more: only this run's processes (ownProcess).
func (s *spawned) end(timeout time.Duration) error {
	pid := s.command.Process.Pid
	deadline := time.Now().Add(timeout)
	for s.running() {
		s.command.Process.Kill() // by its handle: never another process once reaped
		members, err := processesOf(pid, true, true)
		if err != nil {
			return err
		}
		if !s.running() { // reaped meanwhile: listed again by the mark only
			break
		}
		for _, member := range members {
			syscall.Kill(member, syscall.SIGKILL)
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("pid %d not reaped %v after its kill", pid, timeout)
		}
		select {
		case err := <-s.done:
			s.done <- err
		case <-time.After(20 * time.Millisecond):
		}
	}
	return endProcesses(pid, true, false, max(time.Until(deadline), time.Second))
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
