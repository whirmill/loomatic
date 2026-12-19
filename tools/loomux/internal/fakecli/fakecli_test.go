package fakecli

// test_fake_rex_hygiene.py: the guard of a long-lived fake (`rex events`: registered, gone with its state file, its
// parent, its owner, or on EPIPE) and the strict session scoping of the fake rex. Every process here is started by
// the test and ended by it. The janitor and the orphan check (a registry sweep after a SIGKILLed suite, retired with
// the Python test kit, #312) are not ported: a Go fake ends with its parent, which the guard cases test.

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestMain(m *testing.M) {
	Dispatch()
	os.Exit(gokit.Main(m))
}

const (
	session = "session:01-test"
	other   = "session:02-other"
	caller  = "block:00-caller"
)

type hygiene struct {
	t                    *testing.T
	tmp, state, registry string
	fake                 string
}

func newHygiene(t *testing.T) *hygiene {
	tmp := gokit.Home(t)
	h := &hygiene{t: t, tmp: tmp, state: filepath.Join(tmp, "rex-state.json"), registry: filepath.Join(tmp, "registry")}
	h.write(map[string]any{"session": session, "blocks": map[string]any{}})
	os.WriteFile(h.registry, nil, 0o644)
	if err := Install(filepath.Join(tmp, "bin"), "rex"); err != nil {
		t.Fatal(err)
	}
	h.fake = filepath.Join(tmp, "bin/rex")
	return h
}

func (h *hygiene) write(state map[string]any) {
	data, _ := json.Marshal(state)
	if err := os.WriteFile(h.state, data, 0o644); err != nil {
		h.t.Fatal(err)
	}
}

func (h *hygiene) env(extra ...string) []string {
	return gokit.Env(h.t, append([]string{"FAKE_REX_STATE=" + h.state, "FAKE_REX_REGISTRY=" + h.registry}, extra...)...)
}

func alive(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	out, _ := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	state := strings.TrimSpace(string(out))
	return state != "" && !strings.HasPrefix(state, "Z")
}

func until(t *testing.T, check func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// follower starts `rex events` (the long-lived fake) in its own session; its stdout is read line by line.
func (h *hygiene) follower(extra ...string) (*exec.Cmd, *bufio.Reader) {
	command := exec.Command(h.fake, "events")
	command.Env = h.env(extra...)
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	out, err := command.StdoutPipe()
	if err != nil {
		h.t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { syscall.Kill(-command.Process.Pid, syscall.SIGKILL); command.Wait() })
	reader := bufio.NewReader(out)
	if line, err := reader.ReadString('\n'); err != nil || !strings.Contains(line, "client_connected") {
		h.t.Fatalf("first event %q %v", line, err)
	}
	return command, reader
}

func exited(command *exec.Cmd) func() bool {
	done := make(chan struct{})
	go func() { command.Wait(); close(done) }()
	return func() bool {
		select {
		case <-done:
			return true
		default:
			return false
		}
	}
}

// test_the_fake_registers_its_pid_and_ends_with_its_state_file
func TestTheFakeRegistersItsPidAndEndsWithItsStateFile(t *testing.T) {
	h := newHygiene(t)
	command, _ := h.follower()
	data, _ := os.ReadFile(h.registry)
	if !slices.Contains(strings.Split(string(data), "\n"), "pid "+strconv.Itoa(command.Process.Pid)) {
		t.Fatalf("registry %q", data)
	}
	os.Remove(h.state)
	until(t, exited(command), "the fake to end without its state file")
}

// test_the_fake_ends_when_its_parent_dies
func TestTheFakeEndsWhenItsParentDies(t *testing.T) {
	h := newHygiene(t)
	parent := exec.Command("sh", "-c", `"$0" events >/dev/null & echo $!; sleep 120`, h.fake)
	parent.Env = h.env()
	parent.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	out, _ := parent.StdoutPipe()
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Kill(-parent.Process.Pid, syscall.SIGKILL) })
	line, _ := bufio.NewReader(out).ReadString('\n')
	child, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatalf("child pid %q", line)
	}
	until(t, func() bool {
		data, _ := os.ReadFile(h.registry)
		return strings.Contains(string(data), "pid "+strconv.Itoa(child))
	}, "the fake to register")
	syscall.Kill(parent.Process.Pid, syscall.SIGKILL) // the parent only: the fake is reparented
	parent.Wait()
	until(t, func() bool { return !alive(child) }, "the reparented fake to end")
}

// test_the_fake_ends_when_its_owner_dies
func TestTheFakeEndsWhenItsOwnerDies(t *testing.T) {
	h := newHygiene(t)
	owner := exec.Command("sleep", "120")
	owner.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := owner.Start(); err != nil {
		t.Fatal(err)
	}
	command, _ := h.follower("FAKE_REX_OWNER=" + strconv.Itoa(owner.Process.Pid))
	done := exited(command)
	time.Sleep(500 * time.Millisecond)
	if done() {
		t.Fatal("the fake ended while its owner runs")
	}
	owner.Process.Kill()
	owner.Wait()
	until(t, done, "the fake to end with its owner")
}

// test_the_fake_ends_on_epipe: its reader gone before its first line, the write is EPIPE and SIGPIPE ends it.
func TestTheFakeEndsOnEpipe(t *testing.T) {
	h := newHygiene(t)
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	reader.Close()
	command := exec.Command(h.fake, "events")
	command.Env = h.env()
	command.Stdout = writer
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	writer.Close()
	t.Cleanup(func() { command.Process.Kill() })
	until(t, exited(command), "the fake to end on EPIPE")
	status, ok := command.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGPIPE {
		t.Fatalf("ended %v", command.ProcessState)
	}
}

// scope is strictScope over the suite's blocks, the caller's REX_BLOCK set unless env clears it.
func scope(t *testing.T, argv []string, env map[string]string) ([]string, int) {
	t.Setenv("REX_BLOCK", caller)
	t.Setenv("REX_SESSION", "")
	t.Setenv("FAKE_REX_STRICT_SESSION", "")
	for key, value := range env {
		t.Setenv(key, value)
	}
	stderr := os.Stderr
	os.Stderr, _ = os.Open(os.DevNull)
	defer func() { os.Stderr.Close(); os.Stderr = stderr }()
	blocks := map[string]any{caller: map[string]any{"session": session}, "block:01": map[string]any{"session": session},
		"block:09": map[string]any{"session": other}}
	return strictScope(argv, blocks, session)
}

func split(text string) []string { return strings.Fields(text) }

// test_strict_scoping_is_on_by_default_and_can_be_disabled
func TestStrictScopingIsOnByDefaultAndCanBeDisabled(t *testing.T) {
	if _, code := scope(t, split("block inspect block:09"), nil); code != 3 {
		t.Fatalf("default: %d", code)
	}
	for _, argv := range []string{"block inspect block:09", "-s block:09 block inspect block:09"} {
		if rest, code := scope(t, split(argv), map[string]string{"FAKE_REX_STRICT_SESSION": "0"}); code != -1 ||
			!slices.Equal(rest, split(argv)) {
			t.Fatalf("%s: %v %d", argv, rest, code)
		}
	}
}

// test_strict_scoping_refuses_another_session_without_s
func TestStrictScopingRefusesAnotherSessionWithoutS(t *testing.T) {
	on := map[string]string{"FAKE_REX_STRICT_SESSION": "1"}
	with := func(extra map[string]string) map[string]string {
		merged := map[string]string{"FAKE_REX_STRICT_SESSION": "1"}
		for key, value := range extra {
			merged[key] = value
		}
		return merged
	}
	event, _ := json.Marshal(map[string]string{"block_id": "block:09"})
	for _, c := range []struct {
		argv []string
		env  map[string]string
		rest string // "" with code 3
	}{
		{split("block inspect block:09"), on, ""},
		{split("block inspect --json block:09"), on, ""},
		{split("-s block:09 block inspect --json block:09"), on, "block inspect --json block:09"},
		{split("block call -b block:09 process"), on, ""},
		{split("capture -b block:09"), on, ""},
		{[]string{"api", "call", "block.event", string(event)}, on, ""},
		{split("block inspect block:01"), on, "block inspect block:01"},
		// -s <block> or -s <session>, before the command or in it, scopes the call (and is dropped).
		{split("-s block:09 block inspect block:09"), on, "block inspect block:09"},
		{split("block close -s " + other + " block:09"), on, "block close block:09"},
		{split("-s block:01 block inspect block:09"), on, ""},
		{split("-s block:77 block inspect block:09"), on, ""},
		// REX_SESSION also scopes when REX_BLOCK is unset; stripping both lets explicit targets resolve.
		{split("block inspect block:09"), with(map[string]string{"REX_BLOCK": "", "REX_SESSION": session}), ""},
		{split("block inspect block:09"), with(map[string]string{"REX_BLOCK": "", "REX_SESSION": other}),
			"block inspect block:09"},
		// Not a block command, or no REX_BLOCK/REX_SESSION to scope by: as is.
		{split("window ls -s " + other), on, "window ls -s " + other},
		{split("block inspect block:09"), with(map[string]string{"REX_BLOCK": "", "REX_SESSION": ""}),
			"block inspect block:09"},
	} {
		rest, code := scope(t, c.argv, c.env)
		if c.rest == "" && code != 3 || c.rest != "" && (code != -1 || strings.Join(rest, " ") != c.rest) {
			t.Errorf("%v %v: %v %d", c.argv, c.env, rest, code)
		}
	}
}

// test_the_fake_rex_scopes_strictly_by_default
func TestTheFakeRexScopesStrictlyByDefault(t *testing.T) {
	h := newHygiene(t)
	log := filepath.Join(h.tmp, "calls.jsonl")
	os.WriteFile(log, nil, 0o644)
	h.write(map[string]any{"session": session, "serial": 0, "windows": []any{}, "pids": []any{}, "dir": h.tmp,
		"log": log, "blocks": map[string]any{"block:09": map[string]any{"window_id": "window:09", "session": other,
			"label": "x"}}})
	inspect := func(argv string, extra ...string) int {
		command := exec.Command(h.fake, split(argv)...)
		command.Env = h.env(append([]string{"REX_BLOCK=" + caller}, extra...)...)
		err := command.Run()
		if exit, ok := err.(*exec.ExitError); ok {
			return exit.ExitCode()
		}
		return 0
	}
	if code := inspect("block inspect block:09"); code != 3 {
		t.Fatalf("default: %d", code)
	}
	if code := inspect("block inspect block:09", "FAKE_REX_STRICT_SESSION=0"); code != 0 {
		t.Fatalf("disabled: %d", code)
	}
	if code := inspect("-s block:09 block inspect block:09"); code != 0 {
		t.Fatalf("-s: %d", code)
	}
	if code := inspect("block inspect block:09", "REX_BLOCK=", "REX_SESSION="); code != 0 {
		t.Fatalf("unscoped: %d", code)
	}
}
