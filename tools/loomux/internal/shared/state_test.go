package shared

// test_mux_shared_foundations.py: the state library, the IO helpers and the detach.

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

// test_mux_job_waits_through_the_shared_watcher: loomux-job's wait builds shared.NewFileWatcher (job/core.go) over its
// records; the job package's TestTheStateFileWatcherWakesOnAnAtomicReplaceNativelyAndByAForcedPoll runs it.

// test_state_home_is_xdg_state_home_else_home_local_state
func TestStateHomeIsXdgStateHomeElseHomeLocalState(t *testing.T) {
	base := t.TempDir()
	want := func(got, expected string) {
		t.Helper()
		if got != expected {
			t.Fatalf("got %s, want %s", got, expected)
		}
	}
	want(StateHome(Env{"XDG_STATE_HOME": base + "/s", "HOME": base}), base+"/s")
	want(StateHome(Env{"XDG_STATE_HOME": "", "HOME": base}), base+"/.local/state")
	want(LaneStateDir(Env{"HOME": base}), base+"/.local/state/lane")
}

// test_write_private_replaces_atomically_readable_by_this_user_only
func TestWritePrivateReplacesAtomicallyReadableByThisUserOnly(t *testing.T) {
	base := t.TempDir()
	path := filepath.Join(base, "x.session")
	os.WriteFile(path, []byte("old"), 0o644)
	os.Chmod(path, 0o644)
	if err := WritePrivate(path, []byte(`{"v": 1}`), false); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	info, _ := os.Stat(path)
	entries, _ := os.ReadDir(base)
	if string(data) != `{"v": 1}` || info.Mode().Perm() != 0o600 || len(entries) != 1 {
		t.Fatalf("%q %v %d entries", data, info.Mode(), len(entries))
	}
	ReplaceFile(path, []byte("shared"), false, 0o644)
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o644 {
		t.Fatal("a plain record keeps 0644", info.Mode())
	}
}

// test_pid_alive_is_one_strict_copy_for_job_and_heavy (and test_mux_job_takes_a_bool_or_an_out_of_range_pid_for_no_
// process: job and heavy call shared.PidAlive)
func TestPidAliveIsOneStrictCopyForJobAndHeavy(t *testing.T) {
	if !PidAlive(int64(os.Getpid())) {
		t.Fatal("this process")
	}
	huge := json.Number("1000000000000000000000000000000")
	for _, value := range []any{true, int64(0), int64(-1), "1", nil, huge, int64(1) << 40} {
		if PidAlive(value) {
			t.Fatalf("%v alive", value)
		}
	}
	child := exec.Command("true")
	child.Run()
	if PidAlive(int64(child.Process.Pid)) {
		t.Fatal("a reaped child alive")
	}
}

// test_mux_job_takes_a_bool_or_an_out_of_range_pid_for_no_process
func TestMuxJobTakesABoolOrAnOutOfRangePidForNoProcess(t *testing.T) {
	if PidAlive(true) || PidAlive(float64(1e30)) {
		t.Fatal("a bool or an out-of-range pid alive")
	}
}

// test_lock_held_is_the_liveness_of_the_flock_holder
func TestLockHeldIsTheLivenessOfTheFlockHolder(t *testing.T) {
	ticket := filepath.Join(t.TempDir(), "ticket.json")
	if LockHeld(ticket) {
		t.Fatal("a missing file is held by nobody")
	}
	os.WriteFile(ticket, []byte("{}"), 0o644)
	if LockHeld(ticket) {
		t.Fatal("held without a holder")
	}
	// The holder is one process: `exec sleep` keeps fd 9 (and its flock) in the process the test kills; a plain
	// `sleep` child would inherit fd 9 and keep the lock alive after its shell died (seen on Ubuntu's dash).
	holder := exec.Command("/bin/sh", "-c", `exec 9<"$1"; flock -x 9 2>/dev/null || exit 3; echo held; exec sleep 60`,
		"sh", ticket)
	if _, err := exec.LookPath("flock"); err != nil {
		// macOS has no flock(1): hold it from perl.
		holder = exec.Command("perl", "-e", `use Fcntl qw(:flock); open(my $f, "<", $ARGV[0]) or die; `+
			`flock($f, LOCK_EX) or die; $|=1; print "held\n"; sleep 60`, ticket)
	}
	holder.Env = gokit.Env(t)
	out, _ := holder.StdoutPipe()
	holder.Start()
	defer func() { holder.Process.Kill(); holder.Wait() }()
	line := make([]byte, 5)
	io.ReadFull(out, line)
	if string(line) != "held\n" || !LockHeld(ticket) {
		t.Fatalf("not held: %q", line)
	}
	holder.Process.Signal(syscall.SIGKILL)
	holder.Wait()
	if LockHeld(ticket) {
		t.Fatal("a dead holder's flock")
	}
	fd, _ := syscall.Open(ticket, syscall.O_RDONLY, 0)
	defer syscall.Close(fd)
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal("the probe left a lock behind")
	}
}

// test_tail_lines_reads_the_last_lines_across_a_block_boundary
func TestTailLinesReadsTheLastLinesAcrossABlockBoundary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "job.log")
	var lines []string
	for number := range 1000 {
		lines = append(lines, fmt.Sprintf("line %d ", number)+strings.Repeat("x", 200))
	}
	os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
	if got := TailLines(path, 3); strings.Join(got, "|") != strings.Join(lines[997:], "|") {
		t.Fatal(got)
	}
	if got := TailLines(path, 0); len(got) != 1000 || got[0] != lines[0] {
		t.Fatal(len(got))
	}
	if got := TailLines(filepath.Join(t.TempDir(), "missing.log"), 5); len(got) != 0 {
		t.Fatal(got)
	}
}

// test_write_fully_writes_all_of_a_large_payload_to_a_pipe
func TestWriteFullyWritesAllOfALargePayloadToAPipe(t *testing.T) {
	reader, writer, _ := os.Pipe()
	// Closed here, not left to a finalizer: a later GC closing it would change the descriptor count the kqueue watch
	// tests take (#425).
	defer reader.Close()
	payload := make([]byte, 1<<20)
	for index := range payload {
		payload[index] = byte(index * 7)
	}
	received := make(chan []byte)
	go func() { data, _ := io.ReadAll(reader); received <- data }()
	if err := WriteFully(writer, payload); err != nil {
		t.Fatal(err)
	}
	writer.Close()
	if string(<-received) != string(payload) {
		t.Fatal("payload changed")
	}
}

// test_write_fully_goes_on_after_a_short_write: a reader taking 1000 bytes at a time makes the pipe take the payload
// in parts (Go's File.Write goes on after each short write; no os.write to patch)
func TestWriteFullyGoesOnAfterAShortWrite(t *testing.T) {
	reader, writer, _ := os.Pipe()
	// Closed here, not left to a finalizer: a later GC closing it would change the descriptor count the kqueue watch
	// tests take (#425).
	defer reader.Close()
	payload := make([]byte, 200_000) // past a pipe's buffer
	for index := range payload {
		payload[index] = byte(index)
	}
	received := make(chan []byte)
	go func() {
		var all []byte
		chunk := make([]byte, 1000)
		for {
			n, err := reader.Read(chunk)
			all = append(all, chunk[:n]...)
			if err != nil {
				received <- all
				return
			}
			time.Sleep(time.Microsecond)
		}
	}()
	if err := WriteFully(writer, payload); err != nil {
		t.Fatal(err)
	}
	writer.Close()
	if string(<-received) != string(payload) {
		t.Fatal("payload changed")
	}
}

const detachChild = "SHARED_TEST_DETACH_REPORT"

// detachedChild is this test binary run with detachChild: it detaches (remembering the terminal when asked), and the
// detached copy reports its extra /dev/null descriptors and its notice terminal.
func detachedChild(report string) int {
	detached, err := Detach(os.Getenv("SHARED_TEST_REMEMBER") == "1")
	if err != nil {
		return 1
	}
	if !detached {
		return 0
	}
	var null syscall.Stat_t
	syscall.Stat(os.DevNull, &null)
	extra := []int{}
	for fd := 3; fd < 1024; fd++ {
		var info syscall.Stat_t
		if syscall.Fstat(fd, &info) == nil && info.Mode&syscall.S_IFMT == syscall.S_IFCHR && info.Rdev == null.Rdev {
			extra = append(extra, fd)
		}
	}
	data, _ := json.Marshal(map[string]any{"extra": extra, "tty": os.Getenv(NoticeTTY)})
	os.WriteFile(report+".tmp", data, 0o644)
	os.Rename(report+".tmp", report)
	return 0
}

func detach(t *testing.T, remember bool) map[string]any {
	report := filepath.Join(t.TempDir(), "fds.json")
	self, _ := os.Executable()
	child := exec.Command(self)
	flag := "0"
	if remember {
		flag = "1"
	}
	child.Env = gokit.Env(t, detachChild+"="+report, "SHARED_TEST_REMEMBER="+flag, NoticeTTY+"=") // none chosen
	if out, err := child.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(report); err == nil {
			var found map[string]any
			json.Unmarshal(data, &found)
			return found
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("the detached copy never reported")
	return nil
}

// test_detach_remembers_the_terminal_before_it_forks_only_when_asked (outside a Rex terminal, remembering one is
// LOOMUX_NOTICE_TTY=none in the detached copy)
func TestDetachRemembersTheTerminalBeforeItForksOnlyWhenAsked(t *testing.T) {
	for _, remember := range []bool{true, false} {
		expected := ""
		if remember {
			expected = "none"
		}
		if got := detach(t, remember)["tty"]; got != expected {
			t.Fatalf("remember %v: LOOMUX_NOTICE_TTY %q in the detached copy", remember, got)
		}
	}
}

// test_the_detached_grandchild_keeps_no_extra_dev_null_descriptor
func TestTheDetachedGrandchildKeepsNoExtraDevNullDescriptor(t *testing.T) {
	if extra := detach(t, false)["extra"].([]any); len(extra) != 0 {
		t.Fatalf("the detached copy keeps extra /dev/null descriptors: %v", extra)
	}
}

// test_one_async_list_and_detach_for_lane_and_mux_job: Go's job and lane call shared.AsyncList and shared.Detach
// (one copy by construction: no module attribute to compare); the job package's tests run them.
