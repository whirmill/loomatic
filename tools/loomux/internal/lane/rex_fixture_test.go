package lane

// The fixture of tools/mux/tests/lane/test_lane_rex.py (LaneRexTestCase): a fake rex (fakecli, its JSON state file;
// `window new` really starts the lane runner, which starts the fake agent once the start record is there), the fake
// harnesses and shell, and `lane` (this test binary) on Rex.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/loomux/internal/fakecli"
)

const (
	rexSession = "session:01-test"
	rexCaller  = "block:00-caller"
)

type rexFixture struct {
	t                                            *testing.T
	tmp, bin, heavy, stateHome, lanes, home, cwd string
	state, log, laneBin                          string
	constants                                    map[string]any
	fixed, dropped                               []string // a suite's own settings; variable prefixes it drops
	workdir                                      string   // lane's working directory ("": tmp)
}

func newRexFixture(t *testing.T) *rexFixture {
	t.Helper()
	inOSLayer(t)
	tmp, err := os.MkdirTemp("/tmp", "lane-rex-") // short: Unix socket paths
	if err != nil {
		t.Fatal(err)
	}
	tmp, _ = filepath.EvalSymlinks(tmp)
	f := &rexFixture{t: t, tmp: tmp, bin: filepath.Join(tmp, "bin"), heavy: filepath.Join(tmp, "heavy-status"),
		stateHome: filepath.Join(tmp, "state"), home: filepath.Join(tmp, "home"), cwd: filepath.Join(tmp, "project"),
		state: filepath.Join(tmp, "rex-state.json"), log: filepath.Join(tmp, "rex-calls.jsonl")}
	f.lanes = filepath.Join(f.stateHome, "lane")
	t.Cleanup(func() {
		f.killSpawned()
		os.RemoveAll(tmp)
	})
	for _, directory := range []string{f.home, f.cwd} {
		os.MkdirAll(directory, 0o755)
	}
	if err := fakecli.Install(f.bin, "rex"); err != nil {
		t.Fatal(err)
	}
	if err := installFakeAgents(f.bin, "claude", "codex", "pi", "agy"); err != nil {
		t.Fatal(err)
	}
	f.laneBin = installLane(t, f.bin)
	os.WriteFile(f.heavy, []byte("#!/bin/sh\necho '{\"load\": [0.1], \"cores\": 8, \"lane_budget\": 6, \"slots\": [], "+
		"\"max\": 2}'\n"), 0o755)
	os.WriteFile(f.log, nil, 0o644)
	f.writeJSON(f.state, map[string]any{"session": rexSession, "serial": 0, "windows": []any{}, "pids": []any{},
		"dir": tmp, "log": f.log, "blocks": map[string]any{rexCaller: map[string]any{"window_id": "window:00",
			"session": rexSession, "label": "coordinator"}}})
	// AGY_BANNER_S: the fake screens name no agy model, so one read says so; modelline_test.go tests the real bound
	f.constants = map[string]any{"mux_lane.starting.AGY_BANNER_S": 0.0, "mux_lane.backend_rex.QUIET_READY_S": 0.5,
		"mux_lane.backend_rex.PASTE_SETTLE_S": 0.05, "mux_lane.api.HEAVY_BIN": f.heavy}
	return f
}

func (f *rexFixture) writeJSON(path string, value any) {
	data, err := json.Marshal(value)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// killSpawned ends the windows' sessions (stopRexPanes).
func (f *rexFixture) killSpawned() { stopRexPanes(f.t, f.state) }

// stopRexPanes ends the sessions of the panes a fake Rex state recorded: the fake runs each pane's command in a session
// of its own (a lane runner, the harness it starts in its own group), all of which ends before the temporary
// directories go. Its harnesses' pids are never killed by number: a harness ended early, reaped by its runner, may
// have left its pid to another's process; the session's stop reaches every harness still running (processesOf).
func stopRexPanes(t *testing.T, state string) {
	t.Helper()
	recorded := map[string]any{}
	json.Unmarshal([]byte(fileText(state)), &recorded)
	for _, item := range anyList(recorded["pids"]) {
		if number, ok := item.(float64); ok && number > 1 {
			stopProcesses(t, int(number), true, 10*time.Second)
		}
	}
}

func (f *rexFixture) env(extra ...string) []string {
	environ := gokit.Env(f.t, "PATH="+gokit.SystemPath(f.bin), "HOME="+f.home, "XDG_STATE_HOME="+f.stateHome,
		"FAKE_REX_STATE="+f.state, "REX_BLOCK="+rexCaller, "LANE_REX="+filepath.Join(f.bin, "rex"),
		"SHELL="+filepath.Join(f.bin, "ksh"), "CLAUDE_CODE_SESSION_ID=coordinator-session", "LANG=C.UTF-8",
		"LC_ALL=C.UTF-8", fmt.Sprintf("FAKE_REX_OWNER=%d", os.Getpid()), testChildEnv+"=1")
	environ = gokit.With(withoutKeys(environ, "CODEX_THREAD_ID"), f.fixed...)
	environ, err := gokit.Constants(environ, f.constants)
	if err != nil {
		f.t.Fatal(err)
	}
	var kept []string
	for _, entry := range environ {
		key, _, _ := strings.Cut(entry, "=")
		drop := false
		for _, prefix := range f.dropped {
			drop = drop || strings.HasPrefix(key, prefix)
		}
		if !drop {
			kept = append(kept, entry)
		}
	}
	return gokit.With(kept, extra...)
}

// laneRun is one `lane` run: its exit code and output.
type laneRun struct {
	code           int
	stdout, stderr string
}

func (r laneRun) String() string {
	return fmt.Sprintf("exit %d\nstdout:\n%s\nstderr:\n%s", r.code, r.stdout, r.stderr)
}

// lane runs `lane <args>` on Rex with extra environment entries (KEY=VALUE), bounded by 90 s.
func (f *rexFixture) lane(args []string, extra ...string) laneRun {
	f.t.Helper()
	command := exec.Command(f.laneBin, args...)
	command.Env, command.Dir = f.env(extra...), orDefault(f.workdir, f.tmp)
	var out, errOut bytes.Buffer
	command.Stdout, command.Stderr = &out, &errOut
	if err := command.Start(); err != nil {
		f.t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	var err error
	select {
	case err = <-done:
	case <-time.After(90 * time.Second):
		command.Process.Kill()
		f.t.Fatalf("lane %v timed out:\n%s\n%s", args, out.String(), errOut.String())
	}
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		f.t.Fatal(err)
	}
	return laneRun{code, out.String(), errOut.String()}
}

func (f *rexFixture) rexState() map[string]any {
	data, err := os.ReadFile(f.state)
	state := map[string]any{}
	if err == nil {
		json.Unmarshal(data, &state)
	}
	return state
}

func (f *rexFixture) calls() [][]string {
	data, _ := os.ReadFile(f.log)
	var rows [][]string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var words []string
		json.Unmarshal([]byte(line), &words)
		var kept []string
		for _, word := range words {
			if word != "--autostart=false" {
				kept = append(kept, word)
			}
		}
		rows = append(rows, kept)
	}
	return rows
}

func (f *rexFixture) record(name string) map[string]any {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.lanes, name, ".meta", "lane.json"))
	if err != nil {
		f.t.Fatal(err)
	}
	record := map[string]any{}
	json.Unmarshal(data, &record)
	return record
}

// start starts lane name of kind in mode and returns its record.
func (f *rexFixture) start(name, kind, mode string, extra ...string) map[string]any {
	f.t.Helper()
	done := f.lane([]string{"start", name, "--kind", kind, "--cwd", f.cwd}, append([]string{"FAKE_AGENT_MODE=" + mode},
		extra...)...)
	if done.code != 0 {
		f.t.Fatalf("%s%s", done, f.startEvidence(name))
	}
	return f.record(name)
}

// startEvidence is what a failed start leaves behind: the newest block's screen and the lane log.
func (f *rexFixture) startEvidence(name string) string {
	serial, _ := f.rexState()["serial"].(float64)
	screen, _ := os.ReadFile(filepath.Join(f.tmp, fmt.Sprintf("block:%02d.out", int(serial))))
	log, _ := os.ReadFile(filepath.Join(f.lanes, name, ".meta", "log"))
	return fmt.Sprintf("\n--- block screen ---\n%s\n--- lane log ---\n%s", screen, log)
}

// agentEnv is what the fake agent of block saw of its environment.
func (f *rexFixture) agentEnv(block string) map[string]any {
	f.t.Helper()
	path := filepath.Join(f.tmp, block+".env")
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond) // sleep poll: until the path exists
	}
	data, err := os.ReadFile(path)
	if err != nil {
		f.t.Fatal(err)
	}
	seen := map[string]any{}
	json.Unmarshal(data, &seen)
	return seen
}

func (f *rexFixture) screen(block string) string {
	data, _ := os.ReadFile(filepath.Join(f.tmp, block+".out"))
	return string(data)
}

// nameResult makes path lane name's result file, as a send --new-result or --brief before leaves it: a new
// assignment, every caller's cursor dropped.
func (f *rexFixture) nameResult(name, path string) string {
	f.t.Helper()
	cursors, _ := filepath.Glob(filepath.Join(f.lanes, name, ".meta", "cursor-*"))
	for _, cursor := range cursors {
		os.Remove(cursor)
	}
	assign(f.t, f.lanes, name, float64(time.Now().UnixNano())/1e9, path, fmt.Sprintf("send-%s-%d", name,
		time.Now().UnixNano()), nil)
	return path
}

// assignment is the lane's assignment record.
func (f *rexFixture) assignment(name string) map[string]any {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.lanes, name, ".meta", "assignment.json"))
	if err != nil {
		f.t.Fatal(err)
	}
	record := map[string]any{}
	json.Unmarshal(data, &record)
	return record
}

// spawned is a `lane` run in the background, in a session of its own.
type spawned struct {
	command     *exec.Cmd
	out, errOut bytes.Buffer
	done        chan error
	code        int
}

// spawn starts `lane <args>` in the background (its process group ended with the test).
func (f *rexFixture) spawn(args []string, extra ...string) *spawned {
	f.t.Helper()
	s := &spawned{done: make(chan error, 1)}
	s.command = exec.Command(f.laneBin, args...)
	s.command.Env, s.command.Dir = f.env(extra...), f.tmp
	s.command.Stdout, s.command.Stderr = &s.out, &s.errOut
	s.command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := s.command.Start(); err != nil {
		f.t.Fatal(err)
	}
	go func() { s.done <- s.command.Wait() }()
	f.t.Cleanup(func() { s.stop(f.t) })
	return s
}

// running is whether it still runs.
func (s *spawned) running() bool {
	select {
	case err := <-s.done:
		s.done <- err
		return false
	default:
		return true
	}
}

// wait waits up to timeout for its end: (exit code, stdout, stderr).
func (s *spawned) wait(t *testing.T, timeout time.Duration) laneRun {
	t.Helper()
	select {
	case err := <-s.done:
		s.done <- err
		code := 0
		if exit, ok := err.(*exec.ExitError); ok {
			code = exit.ExitCode()
		}
		return laneRun{code, s.out.String(), s.errOut.String()}
	case <-time.After(timeout):
		t.Fatalf("still running after %v:\n%s\n%s", timeout, s.out.String(), s.errOut.String())
	}
	return laneRun{}
}

// waitUntil polls predicate for up to timeout.
func waitUntil(timeout time.Duration, predicate func() bool) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if predicate() {
			return true
		}
		time.Sleep(20 * time.Millisecond) // sleep poll: until the predicate holds
	}
	return predicate()
}

func fileText(path string) string {
	data, _ := os.ReadFile(path)
	return string(data)
}

// editState changes the fake rex state file under the fake's lock and replaces it atomically, as the fake does.
func (f *rexFixture) editState(change func(state map[string]any)) {
	lock, err := os.OpenFile(strings.TrimSuffix(f.state, ".json")+".lock", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		f.t.Fatal(err)
	}
	defer lock.Close()
	syscall.Flock(int(lock.Fd()), syscall.LOCK_EX)
	state := f.rexState()
	change(state)
	f.writeJSON(f.state+".tmp", state)
	os.Rename(f.state+".tmp", f.state)
}

// addBlock adds another live block of the session (another coordinator's).
func (f *rexFixture) addBlock(block, label string) {
	f.editState(func(state map[string]any) {
		state["blocks"].(map[string]any)[block] = map[string]any{"window_id": "window:77", "session": rexSession,
			"label": label}
	})
}

const herdrCoordinator = "w1:p1"

// withHerdr is a running Herdr beside Rex (FAKE_HERDR_JSON): its coordinator pane (when alive) and an idle agent per
// lane name; the environment that puts it on PATH.
func (f *rexFixture) withHerdr(coordinatorAlive bool, lanes ...string) []string {
	herdrBin := f.tmp + "/herdr-bin"
	self, _ := os.Executable()
	os.MkdirAll(herdrBin, 0o755)
	writeScript(f.t, herdrBin+"/herdr", "#!/bin/sh\n"+laneFakeEnv+"=herdr-json exec '"+self+"' \"$@\"\n")
	panes, agents := []any{}, []any{}
	if coordinatorAlive {
		panes = append(panes, map[string]any{"pane_id": herdrCoordinator, "label": "coordinator", "workspace_id": "w1",
			"tab_id": "w1:t1", "agent_session": map[string]any{"value": "herdr-coordinator-session"}})
	}
	for number, name := range lanes {
		pane := fmt.Sprintf("w1:p%d", number+2)
		panes = append(panes, map[string]any{"pane_id": pane, "label": name, "workspace_id": "w1",
			"tab_id": fmt.Sprintf("w1:t%d", number+2)})
		agents = append(agents, map[string]any{"pane_id": pane, "name": name, "agent_status": "idle"})
	}
	f.writeJSON(f.tmp+"/herdr-state.json", map[string]any{"panes": panes, "agents": agents,
		"log": f.tmp + "/herdr-calls.jsonl"})
	return []string{"PATH=" + gokit.SystemPath(herdrBin, f.bin), "FAKE_HERDR_STATE=" + f.tmp + "/herdr-state.json"}
}

// herdrCalls are the fake herdr's calls.
func (f *rexFixture) herdrCalls() [][]string {
	var rows [][]string
	for _, line := range strings.Split(strings.TrimSpace(fileText(f.tmp+"/herdr-calls.jsonl")), "\n") {
		var words []string
		if json.Unmarshal([]byte(line), &words) == nil {
			rows = append(rows, words)
		}
	}
	return rows
}

// herdrLaneRecord writes a Herdr lane's start record (no backend: every record before Rex), as `lane start` does.
func (f *rexFixture) herdrLaneRecord(name, pane, coordinator string) map[string]any {
	record := map[string]any{"pane_id": pane, "tab_id": "w1:t2", "workspace_id": "w1", "kind": "claude", "cwd": f.cwd,
		"coordinator": coordinator, "coordinator_workspace": "w1", "allow": []any{},
		"started": float64(time.Now().UnixNano()) / 1e9, "generation": "gen-" + name}
	os.MkdirAll(filepath.Join(f.lanes, name, ".meta"), 0o755)
	f.writeJSON(filepath.Join(f.lanes, name, ".meta", "lane.json"), record)
	return record
}

func (f *rexFixture) hasBlock(block string) bool {
	_, ok := f.rexState()["blocks"].(map[string]any)[block]
	return ok
}

// allEventStreams are the fake rex's events streams still running, whatever their parent (the fake rex is this test
// binary; the package's tests run one at a time).
func (f *rexFixture) allEventStreams() []string {
	out, _ := exec.Command("ps", "-A", "-ww", "-o", "pid=,command=").Output()
	var found []string
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, "events --all --json") && strings.Contains(line, os.Args[0]) {
			found = append(found, line)
		}
	}
	return found
}

func systemPathWith(directories ...string) string { return gokit.SystemPath(directories...) }

func filepathGlob(pattern string) ([]string, error) { return filepath.Glob(pattern) }
