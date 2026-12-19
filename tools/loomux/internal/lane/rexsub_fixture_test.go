package lane

// RexSubTestCase of tools/mux/tests/lane/test_lane_sub_coordinator_tree.py: the Rex fixture with the local-route
// wrapper, the coordinator route table, a command run from inside a block (IN_REX_BLOCK_RUNNER) and a stateful fake
// Herdr server beside Rex.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

// swapBlockPid sets block's pid in the fake rex state at path (nil drops it) under its lock, only when it is expect
// (nil: always): the pid before.
func swapBlockPid(path, block string, pid, expect any) any {
	lock, err := os.OpenFile(strings.TrimSuffix(path, filepath.Ext(path))+".lock", os.O_WRONLY|os.O_CREATE|os.O_APPEND|syscall.O_CLOEXEC,
		0o644)
	if err != nil {
		panic(err)
	}
	defer lock.Close()
	syscall.Flock(int(lock.Fd()), syscall.LOCK_EX)
	state := map[string]any{}
	raw, _ := os.ReadFile(path)
	json.Unmarshal(raw, &state)
	blocks, _ := state["blocks"].(map[string]any)
	row, _ := blocks[block].(map[string]any)
	if row == nil {
		return nil
	}
	old := row["pid"]
	if expect != nil && fmt.Sprint(old) != fmt.Sprint(expect) {
		return old
	}
	if pid == nil {
		delete(row, "pid")
	} else {
		row["pid"] = pid
	}
	raw, _ = json.Marshal(state)
	scratch := fmt.Sprintf("%s.%d.tmp", path, os.Getpid())
	os.WriteFile(scratch, raw, 0o644)
	os.Rename(scratch, path)
	return old
}

// inBlockMain runs argv[3:] as a child of this process while this process is block argv[2]'s pid in the rex state
// argv[1], the prior pid put back after it.
func inBlockMain() int {
	path, block, command := os.Args[1], os.Args[2], os.Args[3:]
	me := float64(os.Getpid())
	prior := swapBlockPid(path, block, me, nil)
	defer swapBlockPid(path, block, prior, me)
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

type rexSub struct {
	*rexFixture
	configHome, task, payload string
}

func newRexSub(t *testing.T) *rexSub {
	f := newRexFixture(t)
	s := &rexSub{rexFixture: f, configHome: f.tmp + "/config", task: f.tmp + "/task.md", payload: f.tmp + "/note.txt"}
	self, _ := os.Executable()
	writeScript(t, f.bin+"/rex", "#!/bin/sh\n"+laneFakeEnv+"=rex-route REX_ROUTE_STATE='"+f.state+"' exec '"+self+"' \"$@\"\n")
	os.MkdirAll(s.configHome+"/loomux", 0o755)
	os.WriteFile(s.configHome+"/loomux/routing.toml", []byte(coordinatorRoutes), 0o644)
	os.WriteFile(s.task, []byte("## Objective\nDo work.\n\n## Acceptance\nTests pass.\n"), 0o644)
	os.WriteFile(s.payload, []byte("payload\n"), 0o644)
	f.fixed = []string{"XDG_CONFIG_HOME=" + s.configHome}
	f.dropped = []string{"LOOMATIC_LANE", "DOTFILES_LANE", "GIT_CONFIG_"}
	return s
}

// inBlock runs `lane args` from inside block (its pid in the rex state while it runs).
func (s *rexSub) inBlock(block string, args []string, extra ...string) laneRun {
	self, _ := os.Executable()
	return runProgram(s.t, self, append([]string{s.state, block, s.laneBin}, args...),
		append(s.env(extra...), laneFakeEnv+"=in-rex-block"))
}

// subEnv is the environment of a command run from inside lane name's own Rex block.
func rexSubEnv(name string, record map[string]any, extra ...string) []string {
	env := []string{"REX_BLOCK=" + fmt.Sprint(record["pane_id"]), "LOOMATIC_LANE=" + name,
		"LOOMATIC_LANE_GENERATION=" + pyText(record["generation"])}
	if depth, ok := record["depth"]; ok {
		env = append(env, "LOOMATIC_LANE_DEPTH="+pyText(depth))
	}
	if parent, ok := record["parent"].(string); ok && parent != "" {
		env = append(env, "LOOMATIC_LANE_PARENT="+parent)
	}
	return append(env, extra...)
}

// herdrBesideRex is a stateful fake Herdr server beside Rex: the environment that reaches it.
func (s *rexSub) herdrBesideRex() []string {
	herdrBin, panePids, herdrState := s.tmp+"/herdr-srv-bin", s.tmp+"/herdr-srv-pids.json", s.tmp+"/herdr-srv-state.json"
	os.MkdirAll(herdrBin, 0o755)
	writeScript(s.t, herdrBin+"/herdr-real", fakeWrapper("herdr-server"))
	writeScript(s.t, herdrBin+"/herdr", fakeWrapper("herdr-pids"))
	os.WriteFile(panePids, []byte("{}"), 0o644)
	writeJSONFile(s.t, herdrState, map[string]any{"panes": []any{map[string]any{"pane_id": "w1:p1", "tab_id": "w1:t1",
		"workspace_id": "w1", "label": "coordinator", "agent_session": map[string]any{"value": "own-session"}}}})
	return []string{"PATH=" + gokit.SystemPath(herdrBin, s.bin), "FAKE_STATE=" + herdrState, "FAKE_LOG=" + s.tmp + "/herdr-srv-calls.log",
		"FAKE_PANE_PIDS=" + panePids, "HERDR_SOCKET_PATH=" + s.tmp + "/no-herdr.sock", fmt.Sprintf("FAKE_SHELL_PID=%d", shellStandIn())}
}

// blockCloses are the blocks the fake rex closed, in order.
func (s *rexSub) blockCloses() []string {
	var closed []string
	for _, call := range s.calls() {
		if len(call) > 2 && call[0] == "block" && call[1] == "close" {
			closed = append(closed, call[2])
		}
	}
	return closed
}
