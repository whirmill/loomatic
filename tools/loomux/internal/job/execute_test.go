package job

// tools/mux/tests/tools/test_mux_job_generic.py: the runner's terminal (execute) in a process of its own, as the
// window runs it: all of a quick job's output kept, the window's size taken and followed, stdin detached from the
// window, a fast leftover writer that does not hang it. The child modes of this test binary (TestMain) stand in for
// the Python's helper scripts.

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
	"github.com/whirmill/loomatic/tools/loomux/internal/pty"
	"golang.org/x/sys/unix"
)

const childMode = "LOOMUX_JOB_TEST_CHILD"

var isBSD = runtime.GOOS == "darwin" || strings.HasSuffix(runtime.GOOS, "bsd")

// child runs this test binary as a helper: "execute LOG PGIDFILE COMMAND..." (the runner's execute over records that
// go nowhere), "quick DIR N" (N quick jobs on a loaded machine), "runner ARGS..." (loomux-job over the running fake),
// "tree DIR" (a job's tree as `lane-heavy go test` grows one, its processes' PIDs written in DIR: treeChild).
func child(mode string, args []string) int {
	switch mode {
	case "tree", "regrouped", "detached":
		return treeChild(mode, args[0])
	case "execute":
		pgidFile := args[1]
		runner := &Runner{core: &Core{Stdout: os.Stdout}, name: "job", token: "token", command: args[2:]}
		runner.update = func(changes ...any) Record {
			for index := 0; index+1 < len(changes); index += 2 {
				if changes[index] == "job_pgid" && pgidFile != "" {
					os.WriteFile(pgidFile, []byte(fmt.Sprint(changes[index+1])), 0o644)
				}
			}
			return nil
		}
		log, err := OpenLog(args[0], 8192)
		if err != nil {
			return 99
		}
		code := runner.execute(log)
		log.Close()
		return code
	case "quick":
		count, _ := strconv.Atoi(args[1])
		var lost []string
		for run := range count {
			beforeRead = func() { time.Sleep(200 * time.Millisecond) }
			path := filepath.Join(args[0], fmt.Sprintf("%d.log", run))
			log, _ := OpenLog(path, 1e6)
			runner := &Runner{core: &Core{Stdout: os.Stdout}, name: "quick", token: "token",
				command: []string{"sh", "-c", "echo one; echo two >&2; echo three"}}
			runner.update = func(...any) Record { return nil }
			code := runner.execute(log)
			log.Close()
			text, _ := os.ReadFile(path)
			if code != 0 || string(text) != "one\ntwo\nthree\n" {
				lost = append(lost, fmt.Sprintf("%d %d %q", run, code, text))
			}
		}
		fmt.Printf("lost: %d %s\n", len(lost), strings.Join(lost, "; "))
		return 0
	case "runner":
		fake := fakes.Running(os.Getenv("FAKE_RUNNING_STATE"), os.Getenv("FAKE_PANE_ID"), false)
		self, _ := os.Executable()
		jobs := New(fake, runningDoc, []string{self})
		return jobs.Main(args)
	}
	return 98
}

// treeChild is one process of a job's tree that sleeps once it wrote its PID to DIR/<mode>.pid: "tree" (`go test`, in
// the job's group) starts "regrouped" (its test binary, which takes a process group of its own as a foreground wait's
// ownGroup does), which starts "detached" (that test's fixture in a session of its own, ignoring SIGTERM).
func treeChild(mode, dir string) int {
	next, attributes := map[string]string{"tree": "regrouped", "regrouped": "detached"}[mode], (*syscall.SysProcAttr)(nil)
	switch mode {
	case "regrouped":
		if syscall.Setpgid(0, 0) != nil {
			return 1
		}
		attributes = &syscall.SysProcAttr{Setsid: true}
	case "detached":
		signal.Ignore(syscall.SIGTERM)
	}
	if next != "" {
		self, _ := os.Executable()
		command := exec.Command(self, dir)
		command.Env = gokit.With(os.Environ(), childMode+"="+next)
		command.SysProcAttr = attributes
		if command.Start() != nil {
			return 1
		}
	}
	path := filepath.Join(dir, mode+".pid")
	if os.WriteFile(path+".tmp", []byte(strconv.Itoa(os.Getpid())), 0o644) != nil || os.Rename(path+".tmp", path) != nil {
		return 1
	}
	time.Sleep(10 * time.Minute) // sleep fake: a process of the job's tree until the stop ends it
	return 0
}

func helper(t *testing.T, mode string, args ...string) *exec.Cmd {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(self, args...)
	command.Env = gokit.With(os.Environ(), childMode+"="+mode)
	return command
}

func endGroup(command *exec.Cmd) {
	if command.Process != nil {
		syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
		done := make(chan struct{})
		go func() { command.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	}
}

// test_a_job_that_writes_and_exits_at_once_keeps_all_its_output
func TestAJobThatWritesAndExitsAtOnceKeepsAllItsOutput(t *testing.T) {
	command := helper(t, "quick", t.TempDir(), "10")
	command.Stdin = nil
	out, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if last := lines[len(lines)-1]; last != "lost: 0" {
		t.Fatalf("output lost: %s", last)
	}
}

// test_the_jobs_terminal_takes_the_windows_size_and_follows_it
func TestTheJobsTerminalTakesTheWindowsSizeAndFollowsIt(t *testing.T) {
	window, runnerSide, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer window.Close()
	pty.SetSize(int(runnerSide.Fd()), &unix.Winsize{Row: 40, Col: 120})
	log := filepath.Join(t.TempDir(), "size.log")
	job := `exec 3>&1; sz() { stty size <&3; }; first=$(sz); set -- $first; echo "tty size $2 $1"; i=0; ` +
		`while [ $i -lt 200 ]; do sleep 0.05; now=$(sz); if [ "$now" != "$first" ]; then set -- $now; ` +
		`echo "resized $2 $1"; exit 0; fi; i=$((i+1)); done; exit 3`
	command := helper(t, "execute", log, "", "sh", "-c", job)
	command.Stdout = runnerSide
	var stderr bytes.Buffer
	command.Stderr = &stderr
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	defer endGroup(command)
	runnerSide.Close()
	seen := make(chan []byte, 64)
	go func() {
		buffer := make([]byte, 4096)
		for {
			n, err := window.Read(buffer)
			if n > 0 {
				seen <- append([]byte{}, buffer[:n]...)
			}
			if err != nil {
				close(seen)
				return
			}
		}
	}()
	var all []byte
	readUntil := func(text string) {
		deadline := time.After(10 * time.Second)
		for !bytes.Contains(all, []byte(text)) {
			select {
			case chunk, ok := <-seen:
				if !ok {
					t.Fatalf("%q never came: %q", text, all)
				}
				all = append(all, chunk...)
			case <-deadline:
				t.Fatalf("%q never came: %q", text, all)
			}
		}
	}
	readUntil("tty size 120 40")
	pty.SetSize(int(window.Fd()), &unix.Winsize{Row: 50, Col: 132})
	readUntil("resized 132 50")
	if err := command.Wait(); err != nil {
		t.Fatalf("%v: %s", err, stderr.String())
	}
	text, _ := os.ReadFile(log)
	want(t, string(text), "tty size 120 40\nresized 132 50\n")
}

// test_runner_detaches_job_stdin_from_outer_pty
func TestRunnerDetachesJobStdinFromOuterPTY(t *testing.T) {
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	log := filepath.Join(t.TempDir(), "stdin.log")
	job := `if [ -t 0 ]; then i=True; else i=False; fi; if [ -t 1 ]; then o=True; else o=False; fi; ` +
		`if [ -t 2 ]; then e=True; else e=False; fi; rest=$(cat); if [ -z "$rest" ]; then eof=True; ` +
		`else eof=False; fi; echo "stdin_tty $i stdout_tty $o stderr_tty $e eof $eof"`
	command := helper(t, "execute", log, "", "sh", "-c", job)
	command.Stdin, command.Stdout, command.Stderr = slave, slave, slave
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	slave.Close()
	go func() {
		buffer := make([]byte, 4096)
		for {
			if _, err := master.Read(buffer); err != nil {
				return
			}
		}
	}()
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		endGroup(command)
		t.Fatal("the runner did not end")
	}
	text, _ := os.ReadFile(log)
	want(t, strings.TrimSpace(string(text)), "stdin_tty False stdout_tty True stderr_tty True eof True")
}

// test_a_fast_leftover_writer_does_not_hang_the_runner
func TestAFastLeftoverWriterDoesNotHangTheRunner(t *testing.T) {
	window, runnerSide, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	log, pgidFile := filepath.Join(directory, "flood.log"), filepath.Join(directory, "job.pgid")
	command := helper(t, "execute", log, pgidFile, "sh", "-c", "yes & sleep 0.1; exit 0")
	command.Stdout = runnerSide
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	runnerSide.Close()
	go func() {
		buffer := make([]byte, 65536)
		for {
			if _, err := window.Read(buffer); err != nil {
				return
			}
		}
	}()
	defer func() {
		window.Close()
		endGroup(command)
		if data, err := os.ReadFile(pgidFile); err == nil {
			if pgid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
				syscall.Kill(-pgid, syscall.SIGKILL)
			}
		}
	}()
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("loomux-job runner hung draining a fast leftover writer (yes &)")
	}
	data, err := os.ReadFile(pgidFile)
	if err != nil {
		t.Fatal("runner never recorded job_pgid")
	}
	pgid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	if !fakes.WaitFor(5*time.Second, func() bool { return !GroupAlive(pgid) }) {
		t.Fatal("leftover fast writer's process group was not hung up")
	}
}
