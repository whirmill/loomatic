package job

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/tools/mux/internal/provider"
	"github.com/whirmill/loomatic/tools/mux/internal/pty"
	"github.com/whirmill/loomatic/tools/mux/internal/pyjson"
	"github.com/whirmill/loomatic/tools/mux/internal/shared"
	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// NoPager keeps git, gh and the like from paging a job's output on its terminal.
var NoPager = []string{"PAGER=cat", "GIT_PAGER=cat"}

// pending tells whether fd has output to read now.
func pending(fd int) bool {
	fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	n, err := unix.Poll(fds, 0)
	return err == nil && n > 0 && fds[0].Revents&unix.POLLIN != 0
}

// beforeRead runs before the runner reads the job's terminal (a test's loaded machine).
var beforeRead func()

// Runner runs the job inside its window or tab.
type Runner struct {
	core    *Core
	name    string
	token   string
	command []string
	ids     Record
	child   *exec.Cmd
	pgid    atomic.Int64
	hungUp  atomic.Bool
	summary string
	// Exec replaces this process with the login shell (--keep-open); nil: syscall.Exec.
	Exec func(path string, argv, env []string) error
	// update records the job's changes (nil: the store's update of this run's record).
	update func(changes ...any) Record
}

func (r *Runner) record(changes ...any) Record {
	if r.update != nil {
		return r.update(changes...)
	}
	data, _ := r.core.Store.Update(r.name, r.token, changes...)
	return data
}

// NewRunner is the runner of job name's run token.
func (c *Core) NewRunner(name, token string, command []string) *Runner {
	return &Runner{core: c, name: name, token: token, command: command, ids: pyjson.NewObject(),
		summary: Summarize(command)}
}

func (r *Runner) say(text string) { fmt.Fprintf(r.core.Stdout, "%s %s: %s\n", Prog, r.name, text) }

func (r *Runner) report(state, msg string) {
	title := ""
	if msg != "" {
		head := strings.SplitN(msg, ". Log:", 2)[0]
		title = LabelOf(r.name) + head[min(len(head), len(r.name)):]
	}
	r.core.Provider.SidebarStatus(r.ids, LabelOf(r.name), Source, state, msg, provider.StatusOptions{Title: title})
}

func (r *Runner) alert(state, msg string, asked bool) {
	if !asked && provider.Has(r.core.Provider, shared.ProgramStatus) {
		return
	}
	title := fmt.Sprintf("Job %s failed", r.name)
	sound := "request"
	if state == "done" {
		title, sound = fmt.Sprintf("Job %s done", r.name), "done"
	}
	r.core.Provider.Notify(title, msg, sound, true, false)
}

func (r *Runner) closeOwn(data Record) {
	target := data.Copy().Update(r.core.Provider.OwnIDs())
	found, err := r.core.Provider.Locate(target, LabelOf(r.name))
	if err == nil && found != nil {
		r.core.Provider.ClosePane(found.Str(r.core.Provider.IDKeys()[0]))
	}
}

func (r *Runner) signalJob(signum syscall.Signal) {
	if pgid := r.pgid.Load(); pgid > 0 {
		syscall.Kill(-int(pgid), signum)
	}
}

// Run is the runner: it records its PID, runs the command and records the end.
func (r *Runner) Run() int {
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(signals)
	go func() {
		for received := range signals {
			switch received {
			case syscall.SIGHUP:
				r.hungUp.Store(true)
				r.signalJob(syscall.SIGHUP)
			case syscall.SIGTERM:
				r.signalJob(syscall.SIGTERM)
			}
		}
	}()
	ids := r.core.Provider.OwnIDs()
	began := Now()
	var data Record
	r.core.Store.Locked(func() error {
		data = r.core.Store.ReadRecord(r.name)
		if data != nil && data.Value("token") == r.token && !data.Truthy("stopping_at") {
			apply(data, "runner_pid", int64(os.Getpid()), "runner_started", PidStarted(int64(os.Getpid())),
				"started_at", began, "state", "running")
			data.Update(ids)
			return r.core.Store.WriteRecord(r.name, data)
		}
		return nil
	})
	if data == nil || data.Value("token") != r.token {
		r.say("no record of this run (a newer run replaced it, or it was cleaned); not running it")
		return 1
	}
	r.ids = data.Copy().Update(ids)
	if len(r.command) == 0 {
		r.command = pyjson.Strings(data.Value("command"))
		r.summary = Summarize(r.command)
	}
	if data.Truthy("stopping_at") {
		r.say(fmt.Sprintf("stopped by %s stop before it started; not running it", Prog))
		r.report("clear", "")
		r.closeOwn(data.Copy().Update(ids))
		return 143
	}
	if len(r.command) == 0 {
		r.say("its record holds no command; not running it")
		return 2
	}
	log, err := OpenLog(r.core.Store.PathOf(r.name, ".log"), knob("LOG_MAX_BYTES"))
	if err != nil {
		r.say(fmt.Sprintf("cannot open its log: %s", shared.OSErrorText(err)))
		return 1
	}
	if lane := data.Value("owner_lane"); pyjson.Truthy(lane) {
		for key, value := range shared.ServiceLaneEnv(pyjson.NewObject("name", pyjson.Str(lane))) {
			os.Setenv(key, value)
		}
	}
	r.report("working", fmt.Sprintf("%s: %s running since %s", r.name, r.summary, HHMMSS(began)))
	r.say(fmt.Sprintf("running %s since %s; log %s", r.summary, HHMMSS(began), r.core.Store.PathOf(r.name, ".log")))
	code := r.execute(log)
	log.Close()
	return r.finish(code, began)
}

// giveTerminal makes pgid the terminal's foreground group (Ctrl-C typed in the window reaches the job).
func giveTerminal(pgid int) bool {
	if !term.IsTerminal(0) {
		return false
	}
	signal.Ignore(syscall.SIGTTOU)
	defer signal.Reset(syscall.SIGTTOU)
	return unix.IoctlSetPointerInt(0, unix.TIOCSPGRP, pgid) == nil
}

func (r *Runner) output(data []byte) {
	r.core.Stdout.Write(data)
}

// execute runs the job with its output on a pseudo-terminal (a pipe when none is left), copied to the window
// unchanged and to the log as plain lines; its process group is its own and the terminal's foreground; its stdin is
// /dev/null.
func (r *Runner) execute(log *Log) int {
	if r.hungUp.Load() {
		return 129
	}
	var reader, writer *os.File
	isPTY := true
	master, slave, err := pty.Open()
	if err == nil {
		reader, writer = master, slave
	} else {
		isPTY = false
		if reader, writer, err = os.Pipe(); err != nil {
			return 127
		}
	}
	outer := -1
	for _, fd := range []int{1, 0, 2} {
		if term.IsTerminal(fd) {
			outer = fd
			break
		}
	}
	var size *unix.Winsize
	if outer >= 0 {
		size = pty.Size(outer)
	}
	if isPTY {
		if size != nil {
			pty.SetSize(int(writer.Fd()), size)
		} else {
			pty.SetSize(int(writer.Fd()), pty.Default())
		}
	}
	null, _ := os.Open(os.DevNull)
	child := exec.Command(r.command[0], r.command[1:]...)
	if filepath.Base(r.command[0]) == r.command[0] && !strings.Contains(r.command[0], "/") {
		if found, err := exec.LookPath(r.command[0]); err == nil {
			child.Path = found
		}
	}
	child.Args = r.command
	child.Stdin, child.Stdout, child.Stderr = null, writer, writer
	child.Env = append(os.Environ(), NoPager...)
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := child.Start(); err != nil {
		null.Close()
		reader.Close()
		writer.Close()
		text := []byte(fmt.Sprintf("%s: cannot run %s: %s\n", Prog, r.summary, startError(err, r.command[0])))
		log.Write(text)
		r.output(text)
		return 127
	}
	null.Close()
	r.child = child
	pid := child.Process.Pid
	r.pgid.Store(int64(pid))
	recorded := r.record("job_pgid", int64(pid))
	if r.hungUp.Load() {
		r.signalJob(syscall.SIGHUP)
	} else if recorded != nil && recorded.Truthy("stopping_at") {
		r.signalJob(syscall.SIGTERM)
	}
	owned := giveTerminal(pid)
	if owned {
		syscall.Kill(-pid, syscall.SIGCONT)
	}
	plain := NewLogText()
	take := func(chunk []byte) {
		if text := plain.Feed(chunk, -1); len(text) > 0 {
			log.Write(text)
		}
		r.output(chunk)
	}
	exited := make(chan int, 1)
	go func() {
		child.Wait()
		exited <- provider.ExitCode(child.ProcessState)
	}()
	readerFD := int(reader.Fd())
	chunks := make(chan []byte, 64)
	go func() {
		if beforeRead != nil {
			beforeRead()
		}
		buffer := make([]byte, 65536)
		for {
			n, err := reader.Read(buffer)
			if n > 0 {
				chunks <- append([]byte{}, buffer[:n]...)
			}
			if err != nil {
				close(chunks)
				return
			}
		}
	}()
	// The runner keeps its own writer open until the job has exited and its output is read: macOS drops a terminal's
	// unread output when its last writer closes.
	mine := writer
	code := 0
	finished := false
	var exitedAt time.Time
	held := false
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
loop:
	for {
		select {
		case chunk, ok := <-chunks:
			if !ok {
				break loop
			}
			take(chunk)
		case code = <-exited:
			finished = true
			exitedAt = time.Now()
		case <-ticker.C:
			if text := plain.Tick(-1, false); len(text) > 0 {
				log.Write(text)
			}
		}
		if isPTY && outer >= 0 {
			if now := pty.Size(outer); now != nil && (size == nil || *now != *size) {
				size = now
				pty.SetSize(int(reader.Fd()), size)
			}
		}
		if !finished {
			continue
		}
		if mine != nil {
		drained:
			for time.Since(exitedAt) <= time.Second {
				select {
				case chunk, ok := <-chunks:
					if !ok {
						break drained
					}
					take(chunk)
				case <-time.After(20 * time.Millisecond):
					// Unread output (the reader is late on a loaded machine) keeps the drain going, as the Python's
					// select on the terminal does.
					if !pending(readerFD) {
						break drained
					}
				}
			}
			mine.Close()
			mine = nil
		}
		if time.Since(exitedAt) > time.Second {
			held = true
			break
		}
	}
	if !finished {
		code = <-exited
	}
	if held && isPTY {
		syscall.Kill(-pid, syscall.SIGHUP)
	}
	if text := plain.Close(); len(text) > 0 {
		log.Write(text)
	}
	if mine != nil {
		mine.Close()
	}
	reader.Close()
	if owned {
		giveTerminal(syscall.Getpgrp())
	}
	if code < 0 {
		return 128 - code
	}
	return code
}

func startError(err error, program string) string {
	var execErr *exec.Error
	if errors.As(err, &execErr) {
		return fmt.Sprintf("[Errno 2] No such file or directory: %s", shared.Quote1(program))
	}
	return shared.OSErrorText(err)
}

func (r *Runner) finish(code int, began float64) int {
	ended := Now()
	var data Record
	r.core.Store.Locked(func() error {
		data = r.core.Store.ReadRecord(r.name)
		return nil
	})
	mine := data != nil && data.Value("token") == r.token
	stopped := mine && data.Truthy("stopping_at")
	state := "failed"
	switch {
	case stopped:
		state = "stopped"
	case r.hungUp.Load():
		state = "gone"
	case code == 0:
		state = "done"
	}
	lines := r.core.Store.LogTail(r.name, ResultLines)
	why := map[string]string{"stopped": "stopped by " + Prog + " stop",
		"gone": fmt.Sprintf("its %s was closed (hangup)", r.core.Provider.Place())}[state]
	cwd := ""
	if data != nil {
		cwd = pyjson.Str(data.Value("cwd"))
	} else {
		cwd, _ = os.Getwd()
	}
	head := fmt.Sprintf("%s %s: exit %d after %s (%s)", Prog, r.name, code, Seconds(ended-began), r.summary)
	if why != "" {
		head += "; " + why
	}
	text := []string{head, fmt.Sprintf("started %s, ended %s; cwd %s", Clock(began), Clock(ended), cwd),
		fmt.Sprintf("log: %s (%s log %s)", r.core.Store.PathOf(r.name, ".log"), Prog, r.name)}
	if len(lines) > 0 {
		text = append(text, fmt.Sprintf("last %d lines of output:", len(lines)))
		for _, line := range lines {
			text = append(text, "  "+strings.TrimRightFunc(control.ReplaceAllString(line, " "), isPySpace))
		}
	} else {
		text = append(text, "no output")
	}
	switch {
	case state == "done":
		text = append(text, "RESULT: done")
	case code != 0:
		text = append(text, fmt.Sprintf("RESULT: BLOCKED exit %d", code))
	default:
		text = append(text, fmt.Sprintf("RESULT: BLOCKED %s (exit 0)", state))
	}
	if stopped {
		r.report("clear", "")
	}
	if mine {
		r.core.Store.WritePrivate(r.core.Store.PathOf(r.name, ".result"), strings.Join(text, "\n")+"\n")
		changes := []any{"state", state, "exit_code", int64(code), "ended_at", ended,
			"duration_s", pyjson.Round(ended-began, 3), "runner_pid", nil}
		if state == "stopped" {
			changes = append(changes, "stopped_at", ended)
		}
		r.core.Store.Update(r.name, r.token, changes...)
	}
	notify := mine && data.Truthy("notify")
	when := HHMMSS(ended)
	if state == "done" {
		msg := fmt.Sprintf("%s: %s finished at %s (exit 0, %s)", r.name, r.summary, when, Seconds(ended-began))
		r.report("done", msg)
		r.alert("done", msg, notify)
	} else if !stopped {
		msg := fmt.Sprintf("%s: %s failed at %s (exit %d, %s). Log: %s log %s", r.name, r.summary, when, code,
			Seconds(ended-began), Prog, r.name)
		r.report("error", msg)
		r.alert("error", msg, notify)
	}
	if r.hungUp.Load() || stopped || !mine {
		return code
	}
	place := r.core.Provider.Place()
	if !data.Truthy("keep_open") {
		stays := "the log and result stay"
		if code != 0 {
			stays = fmt.Sprintf("the log and result stay: %s log %s", Prog, r.name)
		}
		r.say(fmt.Sprintf("exit %d after %s; closing this %s (%s)", code, Seconds(ended-began), place, stays))
		sleep(knob("CLOSE_DELAY_S"))
		r.closeOwn(data)
		return code
	}
	r.say(fmt.Sprintf("exit %d after %s; this %s stays open (--keep-open; close it: %s clean %s)", code,
		Seconds(ended-began), place, Prog, r.name))
	r.core.Store.Update(r.name, r.token, "shell_pid", int64(os.Getpid()))
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/zsh"
	}
	run := r.Exec
	if run == nil {
		run = syscall.Exec
	}
	if err := run(shell, []string{"-" + filepath.Base(shell)}, os.Environ()); err != nil {
		r.say(fmt.Sprintf("cannot start your shell %s: %s", shell, shared.OSErrorText(&os.PathError{Op: "exec",
			Path: shell, Err: err})))
	}
	return code
}

func isPySpace(r rune) bool {
	switch r {
	case ' ', '\t', '\n', '\v', '\f', '\r', 0x1c, 0x1d, 0x1e, 0x1f, 0x85:
		return true
	}
	return r > 0x7f && (r == 0xa0 || r == 0x1680 || (r >= 0x2000 && r <= 0x200a) || r == 0x2028 || r == 0x2029 ||
		r == 0x202f || r == 0x205f || r == 0x3000)
}
