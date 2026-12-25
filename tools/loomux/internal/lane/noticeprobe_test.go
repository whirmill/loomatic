package lane

// PTY_PROBE of tools/mux/tests/lane/test_lane_rex_notice.py as this test binary's modes (LANE_TEST_PROBE): "outer"
// opens a pty and starts "block" with it as its controlling terminal, then prints what the terminal got, as hex.
// "block" (a Rex block's program, a harness) writes {"child": {"pid": <its pid>}} to PROBE_ANSWER unless there, then
// runs the command as its shell tool does: PROBE_TOOL "pipe", in a new session with no terminal; "pty", in a pty of
// its own (its bytes go to PROBE_DONE.tool). The command ("notice") sends the notice; with PROBE_REMEMBER=1 it is
// "detach": it remembers the terminal and hands it to "late", a grandchild in its own session, then exits; "late"
// sends the notice once its parent has exited (it was reparented) and prints "sent" or "not sent" to PROBE_DONE.

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/tools/loomux/internal/pty"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

const probeEnv = "LANE_TEST_PROBE"

// probeChild starts this binary in probe mode with its controlling terminal (tty, nil for none: a new session).
func probeChild(mode string, tty *os.File, stdout io.Writer) (*exec.Cmd, error) {
	self, _ := os.Executable()
	command := exec.Command(self)
	command.Env = append(os.Environ(), probeEnv+"="+mode)
	if tty != nil {
		command.Stdin, command.Stdout, command.Stderr = tty, tty, tty
		command.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	} else {
		null, _ := os.OpenFile(os.DevNull, os.O_RDWR, 0)
		command.Stdin, command.Stdout, command.Stderr = null, null, null
		if stdout != nil {
			command.Stdout, command.Stderr = stdout, stdout
		}
		command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	}
	return command, command.Start()
}

// drain reads master until the command exits (or 30 s).
func drain(master *os.File, command *exec.Cmd) []byte {
	var data bytes.Buffer
	read := make(chan struct{})
	go func() {
		buffer := make([]byte, 4096)
		for {
			n, err := master.Read(buffer)
			data.Write(buffer[:n])
			if err != nil {
				break
			}
		}
		close(read)
	}()
	done := make(chan struct{})
	go func() { command.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
	}
	select { // what is still buffered on the terminal
	case <-read:
	case <-time.After(300 * time.Millisecond):
	}
	return data.Bytes()
}

func noticeProbeMain(mode string) int {
	text, done := os.Getenv("PROBE_TEXT"), os.Getenv("PROBE_DONE")
	switch mode {
	case "outer":
		master, slave, err := pty.Open()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		command, err := probeChild("block", slave, nil)
		slave.Close()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Println(hex.EncodeToString(drain(master, command)))
		return 0
	case "block":
		answer := os.Getenv("PROBE_ANSWER")
		if !exists(answer) {
			os.WriteFile(answer, []byte(fmt.Sprintf(`{"child": {"pid": %d}}`, os.Getpid())), 0o644)
		}
		inner := "notice"
		if os.Getenv("PROBE_REMEMBER") == "1" {
			inner = "detach"
		}
		if os.Getenv("PROBE_TOOL") == "pty" {
			master, slave, err := pty.Open()
			if err != nil {
				return 1
			}
			command, err := probeChild(inner, slave, nil)
			slave.Close()
			if err != nil {
				return 1
			}
			os.WriteFile(done+".tool", []byte(hex.EncodeToString(drain(master, command))), 0o644)
		} else if command, err := probeChild(inner, nil, nil); err == nil {
			command.Wait()
		}
		deadline := time.Now().Add(20 * time.Second)
		for inner == "detach" && time.Now().Before(deadline) {
			if verdict := strings.TrimSpace(fileText(done)); verdict == "sent" || verdict == "not sent" {
				break
			}
			time.Sleep(50 * time.Millisecond) // sleep poll: until the late child's verdict
		}
		return 0
	case "notice":
		if shared.TerminalNotice(text) {
			return 0
		}
		return 3
	case "detach":
		shared.RememberTerminal()
		out, err := os.Create(done)
		if err != nil {
			return 1
		}
		os.Setenv("PROBE_PARENT", strconv.Itoa(os.Getpid())) // "late" waits for this process's exit
		probeChild("late", nil, out)
		return 0
	case "late":
		// the late child outlives its parent: it is reparented once "detach" has exited
		parent, _ := strconv.Atoi(os.Getenv("PROBE_PARENT"))
		for deadline := time.Now().Add(20 * time.Second); os.Getppid() == parent && time.Now().Before(deadline); {
			time.Sleep(10 * time.Millisecond) // sleep poll: until its parent's exit reparents it
		}
		if shared.TerminalNotice(text) {
			fmt.Println("sent")
		} else {
			fmt.Println("not sent")
		}
		return 0
	}
	return 2
}
