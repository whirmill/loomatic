package heavy

// The fixture of tools/mux/tests/lane/test_lane_heavy.py's HeavyTests: lane-heavy as a process (this test binary run
// again with heavyTool set), a temporary slot directory, fake mdutil and df on PATH, one slot.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

const heavyTool = "LOOMUX_HEAVY_TEST_TOOL"

// realDefault is the machine's real slot directory, which no test may use (tests/heavy_guard.py's GUARD).
func realDefault() string { return filepath.Join("/tmp", fmt.Sprintf("lane-heavy-%d", os.Getuid())) }

// refuseRealDefault is the guard every test and every lane-heavy a test runs has: the real slot directory (by its
// path or its resolved path) fails before it is read, created or locked.
func refuseRealDefault(directory string) error {
	real, _ := filepath.EvalSymlinks("/tmp")
	for _, path := range []string{realDefault(), filepath.Join(real, filepath.Base(realDefault()))} {
		if filepath.Clean(directory) == path || filepath.Clean(realpath(directory)) == path {
			return fail("the test touched the machine's real lane-heavy slot directory %s; set LANE_HEAVY_DIR or "+
				"the mux_heavy.DEFAULT_ROOT constant", directory)
		}
	}
	return nil
}

func TestMain(m *testing.M) {
	guard = refuseRealDefault
	if os.Getenv(heavyTool) != "" { // kept for a nested lane-heavy (this binary again) a command runs
		os.Exit(Main(os.Args[1:], Deps{}))
	}
	os.Exit(gokit.Main(m))
}

const fakeMdutil = "#!/bin/sh\necho \"mdutil $*\" >> \"$FAKE_LOG\"\necho \"$2:\"\nprintf '\\t%s\\n' \"$FAKE_SPOTLIGHT\"\n"
const fakeDf = "#!/bin/sh\necho \"df $*\" >> \"$FAKE_LOG\"\necho \"Filesystem 512-blocks Used Available Capacity Mounted on\"\n" +
	"echo \"/dev/disk7s1 100 50 50 50% $FAKE_MOUNT\"\n"

type heavyCase struct {
	t       *testing.T
	base    string
	dir     string
	log     string
	env     []string
	holders []*exec.Cmd
	cwd     string // the directory lane-heavy runs in (empty: base)
}

func defaultDir() string { return fmt.Sprintf("/tmp/lane-heavy-%d", os.Getuid()) }

func newHeavy(t *testing.T) *heavyCase {
	base, _ := filepath.EvalSymlinks(t.TempDir())
	h := &heavyCase{t: t, base: base, dir: filepath.Join(base, "tmp", "lane-heavy"), log: filepath.Join(base, "calls.log")}
	bin := filepath.Join(base, "bin")
	os.Mkdir(bin, 0o755)
	os.WriteFile(filepath.Join(bin, "mdutil"), []byte(fakeMdutil), 0o755)
	os.WriteFile(filepath.Join(bin, "df"), []byte(fakeDf), 0o755)
	os.Mkdir(filepath.Join(base, "tmp"), 0o755)
	var caller []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if !strings.HasPrefix(key, "LANE_HEAVY_") && key != "HERDR_SOCKET_PATH" && key != "HERDR_BIN_PATH" {
			caller = append(caller, entry)
		}
	}
	env := gokit.With(caller, "LANE_HEAVY_DIR="+h.dir, "PATH="+bin+":"+os.Getenv("PATH"), "FAKE_LOG="+h.log,
		"FAKE_MOUNT=/Volumes/Example Disk", "FAKE_SPOTLIGHT=Indexing disabled.", "LANE_HEAVY_MAX=1",
		"HERDR_PANE_ID=w1:p7")
	env, err := gokit.Constants(env, map[string]any{"mux_heavy.POLL_S": 0.05, "mux_heavy.CPU_SAMPLE_S": 0})
	if err != nil {
		t.Fatal(err)
	}
	h.env = env
	if h.dir == defaultDir() {
		t.Fatal("the real slot directory")
	}
	t.Cleanup(h.cleanup)
	return h
}

func (h *heavyCase) cleanup() {
	os.WriteFile(filepath.Join(h.base, "release"), nil, 0o644)
	for _, holder := range h.holders {
		done := make(chan struct{})
		go func() { holder.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			holder.Process.Kill()
			<-done
		}
	}
}

// command is lane-heavy with args in the fixture's environment plus env ("KEY=" unsets KEY).
func (h *heavyCase) command(args []string, env ...string) *exec.Cmd {
	self, _ := os.Executable()
	command := exec.Command(self, args...)
	command.Env = gokit.With(gokit.With(h.env, heavyTool+"=1"), env...)
	command.Dir = h.base
	if h.cwd != "" {
		command.Dir = h.cwd
	}
	return command
}

type result struct {
	code           int
	signal         syscall.Signal
	stdout, stderr string
}

func finished(command *exec.Cmd, out, errs *bytes.Buffer) result {
	status, _ := command.ProcessState.Sys().(syscall.WaitStatus)
	r := result{code: command.ProcessState.ExitCode(), stdout: out.String(), stderr: errs.String()}
	if status.Signaled() {
		r.signal = status.Signal()
	}
	return r
}

func (h *heavyCase) run(args []string, env ...string) result {
	h.t.Helper()
	command := h.command(args, env...)
	var out, errs bytes.Buffer
	command.Stdout, command.Stderr = &out, &errs
	command.Start()
	done := make(chan struct{})
	go func() { command.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		command.Process.Kill()
		<-done
		h.t.Fatal("lane-heavy timed out")
	}
	return finished(command, &out, &errs)
}

// holdCommand is a command that waits for the release file (at most 30 s).
func (h *heavyCase) holdCommand(release string) []string {
	if release == "" {
		release = filepath.Join(h.base, "release")
	}
	return []string{"sh", "-c", fmt.Sprintf(`n=0; while [ ! -e '%s' ] && [ $n -lt 600 ]; do sleep 0.05; n=$((n+1)); done`,
		release)}
}

// hold starts lane-heavy holding a slot until the release file exists (or for the given command).
func (h *heavyCase) hold(command []string, env ...string) *exec.Cmd {
	h.t.Helper()
	if len(command) == 0 {
		command = h.holdCommand("")
	}
	statusEnv := maxOf(env)
	before := h.busy(statusEnv...)
	holder := h.command(command, env...)
	if err := holder.Start(); err != nil {
		h.t.Fatal(err)
	}
	h.holders = append(h.holders, holder)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if h.busy(statusEnv...) > before {
			return holder
		}
		time.Sleep(50 * time.Millisecond)
	}
	h.t.Fatal("the holder never took a slot")
	return nil
}

func maxOf(env []string) []string {
	var out []string
	for _, entry := range env {
		if strings.HasPrefix(entry, "LANE_HEAVY_MAX=") {
			out = append(out, entry)
		}
	}
	return out
}

// start starts lane-heavy without waiting for it, its output captured.
func (h *heavyCase) start(args []string, env ...string) (*exec.Cmd, *bytes.Buffer, *bytes.Buffer) {
	command := h.command(args, env...)
	var out, errs bytes.Buffer
	command.Stdout, command.Stderr = &out, &errs
	if err := command.Start(); err != nil {
		h.t.Fatal(err)
	}
	h.holders = append(h.holders, command)
	return command, &out, &errs
}

func (h *heavyCase) busy(env ...string) int {
	count := 0
	for _, row := range h.status(env...)["slots"].([]any) {
		if row.(map[string]any)["busy"] == true {
			count++
		}
	}
	return count
}

func (h *heavyCase) status(env ...string) map[string]any {
	h.t.Helper()
	done := h.run([]string{"status", "--json"}, env...)
	if done.code != 0 {
		h.t.Fatalf("status: %s", done.stderr)
	}
	var report map[string]any
	if err := json.Unmarshal([]byte(done.stdout), &report); err != nil {
		h.t.Fatal(err, done.stdout)
	}
	return report
}

func waitDone(t *testing.T, command *exec.Cmd, limit time.Duration) {
	t.Helper()
	done := make(chan struct{})
	go func() { command.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(limit):
		command.Process.Kill()
		<-done
		t.Fatal("did not end")
	}
}

func waitFor(t *testing.T, what string, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !check() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

func deadPID() int {
	process := exec.Command("true")
	process.Run()
	return process.Process.Pid
}

func want(t *testing.T, got, expected any) {
	t.Helper()
	a, _ := json.Marshal(got)
	b, _ := json.Marshal(expected)
	if string(a) != string(b) {
		t.Fatalf("got  %s\nwant %s", a, b)
	}
}

func has(t *testing.T, text, part string) {
	t.Helper()
	if !strings.Contains(text, part) {
		t.Fatalf("%q not in %q", part, text)
	}
}

func lacks(t *testing.T, text, part string) {
	t.Helper()
	if strings.Contains(text, part) {
		t.Fatalf("%q in %q", part, text)
	}
}

func rows(report map[string]any, key string) []map[string]any {
	var out []map[string]any
	for _, row := range report[key].([]any) {
		out = append(out, row.(map[string]any))
	}
	return out
}

var gokitConstants = gokit.Constants

func jsonUnmarshal(data []byte, target any) { json.Unmarshal(data, target) }

// flockHeld is whether another process holds flock(2) on path.
func flockHeld(path string) bool {
	fd, err := syscall.Open(path, syscall.O_RDONLY, 0)
	if err != nil {
		return false
	}
	defer syscall.Close(fd)
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return true
	}
	return false
}

func closeFd(fd int) { syscall.Close(fd) }

// running is whether command's process has not ended: neither gone nor a zombie (ps; nothing is reaped here).
func running(command *exec.Cmd) bool {
	out, _ := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(command.Process.Pid)).Output()
	state := strings.TrimSpace(string(out))
	return state != "" && !strings.HasPrefix(state, "Z")
}
