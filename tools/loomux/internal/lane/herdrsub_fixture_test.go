package lane

// HerdrSubTestCase of tools/mux/tests/lane/test_lane_sub_coordinator_tree.py: the lifecycle fixture with each
// pane's root process from FAKE_PANE_PIDS (herdr_pane_pid_wrapper), a command run from inside a pane
// (IN_HERDR_PANE_RUNNER), the coordinator route table, and another root's pane.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/loomux/internal/fakecli"
)

const (
	otherHerdrPane    = "w1:p99"
	otherHerdrSession = "other-session"
	otherRexBlock     = "block:99-root2"
)

// herdrPidsMain is the herdr wrapper: `pane process-info --pane P` answers P's pid from FAKE_PANE_PIDS (an error
// for a null one); every other call goes to herdr-real beside it.
func herdrPidsMain() int {
	args := os.Args[1:]
	rest := args
	for len(rest) >= 2 && (rest[0] == "--session" || rest[0] == "--machine") {
		rest = rest[2:]
	}
	if len(rest) >= 2 && rest[0] == "pane" && rest[1] == "process-info" {
		pane := ""
		if at := indexOf(rest, "--pane"); at >= 0 && at+1 < len(rest) {
			pane = rest[at+1]
		}
		pids := map[string]any{}
		if data, err := os.ReadFile(os.Getenv("FAKE_PANE_PIDS")); err == nil {
			json.Unmarshal(data, &pids)
		}
		if pid, ok := pids[pane]; ok && pane != "" {
			if number, isNumber := pid.(float64); isNumber {
				fmt.Printf("{\"result\": {\"process_info\": {\"shell_pid\": %d}}}\n", int(number))
				return 0
			}
			fmt.Fprintln(os.Stderr, `{"error": {"code": "pane_not_found"}}`)
			return 1
		}
	}
	real, err := exec.LookPath("herdr-real") // beside the wrapper, on PATH (os.Args[0] is this test binary)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 127
	}
	os.Unsetenv(laneFakeEnv)
	err = syscall.Exec(real, append([]string{real}, args...), os.Environ())
	fmt.Fprintln(os.Stderr, err)
	return 127
}

// swapPanePid sets pane's pid in the JSON at path to pid (nil drops it) under its lock, only when it is expect
// (nil: always): the pid before.
func swapPanePid(path, pane string, pid, expect any) any {
	lock, err := os.OpenFile(strings.TrimSuffix(path, filepath.Ext(path))+".lock", os.O_WRONLY|os.O_CREATE|os.O_APPEND|syscall.O_CLOEXEC,
		0o644)
	if err != nil {
		panic(err)
	}
	defer lock.Close()
	syscall.Flock(int(lock.Fd()), syscall.LOCK_EX)
	data := map[string]any{}
	if raw, err := os.ReadFile(path); err == nil {
		json.Unmarshal(raw, &data)
	}
	old := data[pane]
	if expect != nil && fmt.Sprint(old) != fmt.Sprint(expect) {
		return old
	}
	if pid == nil {
		delete(data, pane)
	} else {
		data[pane] = pid
	}
	raw, _ := json.Marshal(data)
	scratch := fmt.Sprintf("%s.%d.tmp", path, os.Getpid())
	os.WriteFile(scratch, raw, 0o644)
	os.Rename(scratch, path)
	return old
}

// inPaneMain runs `argv[3:]` as a child of this process while this process is pane argv[2]'s root (argv[1]: the
// pid file), the prior pid put back after it.
func inPaneMain() int {
	path, pane, command := os.Args[1], os.Args[2], os.Args[3:]
	me := float64(os.Getpid())
	prior := swapPanePid(path, pane, me, nil)
	defer swapPanePid(path, pane, prior, me)
	os.Unsetenv(laneFakeEnv)
	child := exec.Command(command[0], command[1:]...)
	child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := child.Run(); err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			return exit.ExitCode()
		}
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// setPanePid sets pane's root process in the pid file (nil: a gone pane's null).
func setPanePid(t *testing.T, path, pane string, pid any) {
	data := map[string]any{}
	if raw, err := os.ReadFile(path); err == nil {
		json.Unmarshal(raw, &data)
	}
	data[pane] = pid
	raw, _ := json.Marshal(data)
	scratch := fmt.Sprintf("%s.%d.tmp", path, os.Getpid())
	os.WriteFile(scratch, raw, 0o644)
	if err := os.Rename(scratch, path); err != nil {
		t.Fatal(err)
	}
}

type herdrSub struct {
	*lifecycle
	panePids, configHome, lanesDir, task, payload string
}

func newHerdrSub(t *testing.T) *herdrSub {
	l := newLifecycle(t)
	s := &herdrSub{lifecycle: l, panePids: l.base + "/pane-pids.json", configHome: l.base + "/config", lanesDir: l.lanes(),
		task: l.base + "/task.md", payload: l.base + "/note.txt"}
	os.WriteFile(s.panePids, []byte("{}"), 0o644)
	os.Rename(l.bin+"/herdr", l.bin+"/herdr-real")
	writeScript(t, l.bin+"/herdr", fakeWrapper("herdr-pids"))
	l.dropped = []string{"LOOMATIC_LANE", "DOTFILES_LANE", "GIT_CONFIG_", "LANE_MAX_DEPTH"}
	l.fixed = []string{"FAKE_PANE_PIDS=" + s.panePids, "XDG_CONFIG_HOME=" + s.configHome}
	os.MkdirAll(s.configHome+"/loomux", 0o755)
	os.WriteFile(s.configHome+"/loomux/routing.toml", []byte(coordinatorRoutes), 0o644)
	state := map[string]any{}
	json.Unmarshal([]byte(fileText(l.state)), &state)
	state["panes"] = append(anyList(state["panes"]), map[string]any{"pane_id": otherHerdrPane, "tab_id": "w1:t99",
		"workspace_id": "w1", "label": "other-root", "agent_session": map[string]any{"value": otherHerdrSession}})
	writeJSONFile(t, l.state, state)
	os.WriteFile(s.task, []byte("## Objective\nDo work.\n\n## Acceptance\nTests pass.\n"), 0o644)
	os.WriteFile(s.payload, []byte("payload\n"), 0o644)
	return s
}

// laneEnv is the environment of a command run from inside lane name's own Herdr pane.
func laneEnv(name string, record map[string]any, extra ...string) []string {
	env := []string{"CLAUDE_CODE_SESSION_ID=", "HERDR_PANE_ID=" + fmt.Sprint(record["pane_id"]), "LOOMATIC_LANE=" + name,
		"LOOMATIC_LANE_GENERATION=" + pyText(record["generation"])}
	if depth, ok := record["depth"]; ok {
		env = append(env, "LOOMATIC_LANE_DEPTH="+pyText(depth))
	}
	if parent, ok := record["parent"].(string); ok && parent != "" {
		env = append(env, "LOOMATIC_LANE_PARENT="+parent)
	}
	return append(env, extra...)
}

// pyText is str(value) of a JSON value ("" for none; an integral number without a point).
func pyText(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case float64:
		if v == float64(int64(v)) {
			return fmt.Sprint(int64(v))
		}
	}
	return fmt.Sprint(value)
}

// startSub starts coordinator lane name, its pane bound to this process: its record and environment.
func (s *herdrSub) startSub(name string, extra []string, env ...string) (map[string]any, []string) {
	s.t.Helper()
	done := s.start(name, append([]string{"--role", "coordinator", "--cwd", s.cwd, "--force"}, extra...), env...)
	if done.code != 0 {
		s.t.Fatalf("start sub %s failed:\n%s", name, done)
	}
	record := s.record(name)
	setPanePid(s.t, s.panePids, record["pane_id"].(string), os.Getpid())
	return record, laneEnv(name, record)
}

// startChild starts lane name from inside a coordinator lane (subEnv): its record and environment.
func (s *herdrSub) startChild(subEnv []string, name string, extra []string, env ...string) (map[string]any, []string) {
	s.t.Helper()
	done := s.start(name, append([]string{"--kind", "claude", "--cwd", s.cwd, "--force"}, extra...), append(subEnv, env...)...)
	if done.code != 0 {
		s.t.Fatalf("start child %s failed:\n%s", name, done)
	}
	record := s.record(name)
	return record, laneEnv(name, record)
}

// runInPane runs `lane args` from inside pane (its root process while it runs).
func (s *herdrSub) runInPane(pane string, args []string, env ...string) laneRun {
	self, _ := os.Executable()
	return runProgram(s.t, self, append([]string{s.panePids, pane, s.laneBin}, args...),
		gokit.With(s.env(env...), laneFakeEnv+"=in-herdr-pane"))
}

// spawnDummyPid is a sleeping process stopped after the test: its pid.
func spawnDummyPid(t *testing.T) int {
	sleeper := exec.Command("sleep", "60")
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sleeper.Process.Kill(); sleeper.Wait() })
	return sleeper.Process.Pid
}

// nonEmptyLines are the non-blank lines of stdout and stderr.
func nonEmptyLines(done laneRun) []string {
	var lines []string
	for _, line := range strings.Split(done.stdout+"\n"+done.stderr, "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

var rootWord = regexp.MustCompile(`(?i)\broot\b`)

// refusedOneLineRoot checks a refusal of one line naming the way through (start from a root): that line.
func refusedOneLineRoot(t *testing.T, done laneRun, context string) string {
	t.Helper()
	lines := nonEmptyLines(done)
	if done.code == 0 || len(lines) != 1 || !rootWord.MatchString(lines[0]) ||
		strings.Contains(strings.ToLower(lines[0]), "delegation never nests") {
		t.Errorf("%s: %s", context, done)
		if len(lines) == 0 {
			return ""
		}
	}
	return lines[0]
}

// refusedClean checks a refusal that printed something: stdout and stderr.
func refusedClean(t *testing.T, done laneRun, context string) string {
	t.Helper()
	if done.code == 0 || len(nonEmptyLines(done)) == 0 {
		t.Errorf("%s: %s", context, done)
	}
	return done.stdout + done.stderr
}

// rexRouteMain is rex_local_route_wrapper: the fake rex with the local endpoint's `-S unix:///fake/rex/server.sock`
// dropped (pane_argv passes it; the fake takes only `-S <host>`), its state REX_ROUTE_STATE unless FAKE_REX_STATE is
// set (a block of REX_ROUTE_PEER's state: that one).
func rexRouteMain() int {
	args := os.Args[1:]
	var cleaned []string
	for index := 0; index < len(args); index++ {
		if args[index] == "-S" && index+1 < len(args) && args[index+1] == "unix:///fake/rex/server.sock" {
			index++
			continue
		}
		cleaned = append(cleaned, args[index])
	}
	if os.Getenv("FAKE_REX_STATE") == "" {
		target, peer := os.Getenv("REX_ROUTE_STATE"), os.Getenv("REX_ROUTE_PEER")
		if at := indexOf(cleaned, "-b"); peer != "" && at >= 0 && at+1 < len(cleaned) {
			state := map[string]any{}
			if data, err := os.ReadFile(peer); err == nil {
				json.Unmarshal(data, &state)
			}
			if blocks, ok := state["blocks"].(map[string]any); ok && blocks[cleaned[at+1]] != nil {
				target = peer
			}
		}
		os.Setenv("FAKE_REX_STATE", target)
		if peer != "" && os.Getenv("FAKE_REX_PEER_STATE") == "" {
			os.Setenv("FAKE_REX_PEER_STATE", peer)
		}
	}
	os.Unsetenv(laneFakeEnv)
	return fakecli.Rex(cleaned)
}

// rexBesideHerdr is a fake Rex server beside Herdr: its state and the environment that reaches it.
func (s *herdrSub) rexBesideHerdr() (string, []string) {
	rexBin, rexDir, rexState, rexLog := s.base+"/rex-bin", s.base+"/rex-work", s.base+"/rex-state.json", s.base+"/rex-calls.jsonl"
	os.MkdirAll(rexDir, 0o755)
	os.MkdirAll(rexBin, 0o755)
	if err := installFakeAgents(rexBin, "claude"); err != nil {
		s.t.Fatal(err)
	}
	self, _ := os.Executable()
	writeScript(s.t, rexBin+"/rex", "#!/bin/sh\n"+laneFakeEnv+"=rex-route REX_ROUTE_STATE='"+rexState+"' exec '"+self+"' \"$@\"\n")
	os.WriteFile(rexLog, nil, 0o644)
	writeJSONFile(s.t, rexState, map[string]any{"session": rexSession, "serial": 0, "windows": []any{}, "pids": []any{},
		"dir": rexDir, "log": rexLog, "blocks": map[string]any{rexCaller: map[string]any{"window_id": "window:00",
			"session": rexSession, "label": "coordinator"}}})
	s.t.Cleanup(func() {
		state := map[string]any{}
		json.Unmarshal([]byte(fileText(rexState)), &state)
		var pids []int
		for _, item := range anyList(state["pids"]) {
			if number, ok := item.(float64); ok {
				pids = append(pids, int(number))
			}
		}
		for _, field := range strings.Fields(fileText(rexDir + "/harness.pids")) {
			var pid int
			fmt.Sscan(field, &pid)
			pids = append(pids, pid)
		}
		for _, pid := range pids {
			if pid > 0 {
				syscall.Kill(-pid, syscall.SIGKILL)
				syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	environ, err := gokit.Constants(nil, map[string]any{"mux_lane.backend_rex.QUIET_READY_S": 0.5,
		"mux_lane.backend_rex.PASTE_SETTLE_S": 0.05, "mux_lane.api.HEAVY_BIN": s.base + "/heavy-status"})
	if err != nil {
		s.t.Fatal(err)
	}
	return rexState, append([]string{"PATH=" + gokit.SystemPath(rexBin, s.bin), "LANE_REX=" + rexBin + "/rex",
		"FAKE_REX_STATE=" + rexState, "SHELL=" + rexBin + "/ksh", "FAKE_AGENT_MODE=idle"}, environ...)
}
