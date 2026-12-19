package service

// loomux-service's runner, inside the service's pane, the same on every provider (mux_service/runner.py): it records its
// PID and pane, then runs the command until it ends for good (a header before each run, one line after each exit, the
// --ready line watched on every run, the respawn backoff, a Ctrl-C by hand that stops it for good); then it execs your
// login shell (with a lane's markers for a lane's service), ends quietly on a deliberate stop, or records gone_at and
// tells when its pane closes (SIGHUP). How it tells the user is the program-status capability (Notices).

import (
	"fmt"
	"math"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// Source is who reports a service's status (Rex's program status app); its former mux name is kept: a runner of
// either release reports and clears the same status.
const Source = "loomatic:mux-service"

// HangupGraceS is how long the runner waits for its own SIGHUP after the command died of one.
const HangupGraceS = 1.0

// LegacyProto is the newest protocol of an older pane's typed line (`exited ... --proto 2`).
const LegacyProto = 2

// out serializes the runner's own lines and its status reports.
var out sync.Mutex

// CompileReady compiles a --ready pattern (Go's RE2 syntax: Python's lookarounds and backreferences are refused as
// invalid).
func CompileReady(pattern string) (*regexp.Regexp, error) { return regexp.Compile(pattern) }

// Notices is what the runner tells the user about one service, by the provider's program-status capability.
type Notices struct {
	core     *Core
	name     string
	provider provider.Provider
	status   bool
}

// NewNotices is name's notices.
func NewNotices(core *Core, name string) *Notices {
	return &Notices{core: core, name: name, provider: core.Provider,
		status: provider.Has(core.Provider, shared.ProgramStatus)}
}

// reportHook sees every report, shown or not (a test's spy).
var reportHook func(state string)

func (n *Notices) report(state, msg string) {
	if reportHook != nil {
		reportHook(state)
	}
	if n.status {
		out.Lock()
		defer out.Unlock()
		n.provider.SidebarStatus(jsonvalue.NewObject(), "", Source, state, msg, provider.StatusOptions{})
	}
}

func (n *Notices) alert(msg string) {
	out.Lock()
	defer out.Unlock()
	n.provider.Notify("Service "+n.name, msg, "request", true, false)
}

func (n *Notices) tell(title, body string) {
	if !n.status {
		n.provider.Notify(title, body, "request", false, true)
	}
}

// Hints are the stop and restart commands of this service.
func (n *Notices) Hints(data Record) (string, string) {
	via := n.core.Via(data)
	return fmt.Sprintf("%s stop %s%s", n.core.Prog, n.name, via), fmt.Sprintf("%s restart %s%s", n.core.Prog, n.name,
		via)
}

func (n *Notices) starting() { n.report("working", n.name+" is starting") }

// Up tells the service up: the first time where the provider shows a status, and back up after down.
func (n *Notices) Up(was any, data Record) {
	stop, _ := n.Hints(data)
	since, hasSince := number(data.Value("down_at"))
	if was == "down" {
		if n.status {
			shown := ""
			if hasSince {
				shown = ", down since " + HHMMSS(since)
			}
			n.report("done", fmt.Sprintf("%s is back up at %s%s. Stop it: %s", n.name, HHMMSS(math.NaN()), shown, stop))
		} else {
			shown := ""
			if hasSince {
				shown = ", down since " + Clock(since)
			}
			n.tell(fmt.Sprintf("Service %s is back up", n.name), fmt.Sprintf("Up again at %s%s. Stop it: %s",
				HHMMSS(math.NaN()), shown, stop))
		}
		return
	}
	n.report("idle", fmt.Sprintf("%s is up since %s. Stop it: %s", n.name, HHMMSS(math.NaN()), stop))
}

// Exited tells a transition: up (or starting) to down.
func (n *Notices) Exited(data Record, code int, now float64, interrupted, again bool, delay float64, said string,
	pane any) {
	stop, restart := n.Hints(data)
	when := HHMMSS(now)
	if n.status {
		if said != "" {
			said = fmt.Sprintf(" Last output: %s.", strings.TrimRight(said, "."))
		}
		switch {
		case interrupted:
			n.report("idle", fmt.Sprintf("%s interrupted by hand at %s (exit code %d); not restarted.%s Restart: %s",
				n.name, when, code, said, restart))
		case again:
			msg := fmt.Sprintf("%s is down: exit code %d at %s (exit %s); restarting in %s s.%s Stop it: %s", n.name,
				code, when, jsonvalue.Str(data.Value("exits")), jsonvalue.FormatG(delay), said, stop)
			n.report("error", msg)
			n.alert(msg)
		default:
			msg := fmt.Sprintf("%s exited with code %d at %s.%s Restart: %s", n.name, code, when, said, restart)
			state := "error"
			if code == 0 {
				state = "done"
			}
			n.report(state, msg)
			if code != 0 {
				n.alert(msg)
			}
		}
		return
	}
	if said != "" {
		said = " Last output: " + said
	}
	switch {
	case interrupted:
		n.tell(fmt.Sprintf("Service %s interrupted by hand", n.name), fmt.Sprintf("Ctrl-C at %s (exit code %d); not "+
			"restarted.%s Restart: %s", when, code, said, restart))
	case again:
		n.tell(fmt.Sprintf("Service %s is down; restarting in %s s", n.name, jsonvalue.FormatG(delay)),
			fmt.Sprintf("Exit code %d at %s (exit %s).%s It keeps respawning (backoff up to %s s) and tells once it is "+
				"back up. Stop it: %s", code, when, jsonvalue.Str(data.Value("exits")), said,
				jsonvalue.FormatG(n.core.BackoffCap(data)), stop))
	default:
		n.tell(fmt.Sprintf("Service %s exited", n.name), fmt.Sprintf("Exit code %d at %s; %s %s is idle.%s Restart: %s",
			code, when, n.provider.PaneNoun(), jsonvalue.Str(pane), said, restart))
	}
}

func (n *Notices) interruptedWaiting(data Record) {
	_, restart := n.Hints(data)
	n.report("idle", fmt.Sprintf("%s interrupted by hand while waiting to respawn; not restarted. Restart: %s", n.name,
		restart))
}

// Gone tells that its pane closed while the service ran.
func (n *Notices) Gone(data Record, pane any, at float64) {
	_, restart := n.Hints(data)
	if n.status {
		msg := fmt.Sprintf("%s terminated unexpectedly (%s closed by hand at %s). Restart: %s", n.name,
			n.provider.Place(), HHMMSS(at), restart)
		n.report("error", msg)
		n.alert(msg)
		return
	}
	n.tell(fmt.Sprintf("Service %s: its pane closed", n.name), fmt.Sprintf("Pane %s closed while the service ran "+
		"(closed by hand, or its shell ended). Restart: %s", jsonvalue.Str(pane), restart))
}

func (n *Notices) stopped() { n.report("clear", "") }

// event is a one-shot flag a goroutine waits on (threading.Event).
type event struct {
	once sync.Once
	ch   chan struct{}
}

func newEvent() *event { return &event{ch: make(chan struct{})} }

func (e *event) set() { e.once.Do(func() { close(e.ch) }) }

// wait is true once set (already set: true at any timeout), false after timeout seconds.
func (e *event) wait(timeout float64) bool {
	select {
	case <-e.ch:
		return true
	default:
	}
	select {
	case <-e.ch:
		return true
	case <-time.After(time.Duration(timeout * float64(time.Second))):
		return false
	}
}

// watchUp marks the service up: its --ready line on this run (after the marker), or, without one, FAST_S alive.
func watchUp(core *Core, name, runToken string, output func(int) string, data Record, marker string, done *event) {
	var pattern *regexp.Regexp
	if marker != "" && data.Truthy("ready") {
		pattern, _ = CompileReady(jsonvalue.Str(data.Value("ready")))
	}
	if pattern == nil || marker == "" {
		if !done.wait(Knob("FAST_S")) {
			markUp(core, name, runToken)
		}
		return
	}
	timeout := 60.0
	if data.Truthy("timeout_s") {
		timeout = floatOf(data.Value("timeout_s"))
	}
	deadline := time.Now().Add(time.Duration(timeout * float64(time.Second)))
	poll := Knob("POLL_S")
	seen := false
	for !done.wait(poll) && time.Now().Before(deadline) {
		if !core.ActiveToken(core.Store.Read(name), runToken) {
			return
		}
		text := output(ReadyLines)
		if text == "" {
			continue
		}
		var ready bool
		seen, ready = ReadyAfter(shared.SplitLines(text), marker, seen, pattern, runToken)
		if ready {
			markUp(core, name, runToken)
			return
		}
	}
}

func markUp(core *Core, name, runToken string) {
	if was, data, ok := core.MarkUp(name, func(data Record) bool { return core.ActiveToken(data, runToken) }); ok {
		NewNotices(core, name).Up(was, data)
	}
}

// laneShell is the pane's login shell once the command is over; for a service started from a lane, with the lane's
// markers.
func (c *Core) laneShell(lane Record, say func(string)) int {
	if lane != nil {
		for key, value := range shared.ServiceLaneEnv(lane) {
			os.Setenv(key, value)
		}
	}
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/zsh"
	}
	run := c.Exec
	if run == nil {
		run = syscall.Exec
	}
	if err := run(shell, []string{"-" + filepath.Base(shell)}, os.Environ()); err != nil {
		text := fmt.Sprintf("cannot start your shell %s: %s", shell, shared.OSErrorText(&os.PathError{Op: "exec",
			Path: shell, Err: err}))
		if say != nil {
			say(text)
		} else {
			fmt.Fprintln(c.Stdout, text)
		}
	}
	return 127
}

// Runner runs the command until it ends for good: respawns, watches readiness, reports its state.
type Runner struct {
	core       *Core
	name       string
	token      string
	command    []string
	notices    *Notices
	ids        provider.IDs
	mu         sync.Mutex
	interrupts []float64
	hungUp     atomic.Bool
	child      atomic.Pointer[exec.Cmd]
	lane       Record
}

// NewRunner is the runner of this run of name.
func (c *Core) NewRunner(name, runToken string, command []string) *Runner {
	return &Runner{core: c, name: name, token: runToken, command: command, notices: NewNotices(c, name),
		ids: c.Provider.OwnIDs()}
}

func (r *Runner) say(text string) {
	out.Lock()
	defer out.Unlock()
	fmt.Fprintf(r.core.Stdout, "%s %s (%s): %s\n", r.core.Prog, r.name, r.token, text)
}

func (r *Runner) pane() any {
	data := r.core.Store.Read(r.name)
	if data != nil && data.Truthy(r.core.paneKey) {
		return jsonvalue.Str(data.Value(r.core.paneKey))
	}
	if r.ids != nil && r.ids.Truthy(r.core.paneKey) {
		return jsonvalue.Str(r.ids.Value(r.core.paneKey))
	}
	return nil
}

// output is the service's last output lines, from its pane where the provider finds it now; empty when it cannot.
func (r *Runner) output(lines int) string {
	data := r.core.Store.Read(r.name)
	if data == nil {
		data = jsonvalue.NewObject()
	}
	found, err := r.core.WhereNow(r.name, data)
	if err != nil || found == nil {
		return ""
	}
	return r.core.Tail(jsonvalue.Str(found.Value(r.core.paneKey)), lines)
}

// forward tells the running child signum (child.poll() is None: os.Process.Signal refuses a reaped child itself;
// its ProcessState is Wait's, never read here).
func (r *Runner) forward(signum syscall.Signal) {
	if child := r.child.Load(); child != nil && child.Process != nil {
		child.Process.Signal(signum)
	}
}

func (r *Runner) interruptedSince(at float64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, when := range r.interrupts {
		if when >= at-1 {
			return true
		}
	}
	return false
}

func (r *Runner) awaitHangup() {
	deadline := time.Now().Add(time.Duration(HangupGraceS * float64(time.Second)))
	for !r.hungUp.Load() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
}

// signals handles SIGINT (noted: the command decides how to end), SIGTERM (forwarded) and SIGHUP (its pane closed:
// noted and forwarded) until stop is called.
func (r *Runner) signals() (stop func()) {
	ch := make(chan os.Signal, 8)
	signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	quit := make(chan struct{})
	go func() {
		for {
			select {
			case got := <-ch:
				switch got {
				case syscall.SIGINT:
					r.mu.Lock()
					r.interrupts = append(r.interrupts, Now())
					r.mu.Unlock()
				case syscall.SIGTERM:
					r.forward(syscall.SIGTERM)
				case syscall.SIGHUP:
					r.hungUp.Store(true)
					r.forward(syscall.SIGHUP)
				}
			case <-quit:
				return
			}
		}
	}()
	return func() {
		signal.Stop(ch)
		close(quit)
	}
}

// Run runs the command until it ends for good, then leaves the pane: the exit status.
func (r *Runner) Run() int {
	stop := r.signals()
	pid := int64(os.Getpid())
	changes := []any{"runner_pid", pid, "shell_pid", nil}
	if started := shared.PidStarted(pid); started != "" {
		changes = append(changes, "runner_started", started)
	}
	if r.ids != nil {
		for _, key := range r.ids.Keys() {
			if r.ids.Truthy(key) {
				changes = append(changes, key, r.ids.Value(key))
			}
		}
	}
	var data Record
	r.core.Store.Locked(func() error { // only a run still current: never a stopped or gone one that kept its token
		current := r.core.Store.Read(r.name)
		if current != nil && jsonvalue.Eq(current.Value("token"), r.token) && !current.Truthy("stopped_at") &&
			!current.Truthy("gone_at") {
			data, _ = r.core.Store.update(r.name, r.token, changes...)
		}
		return nil
	})
	if data == nil {
		stop()
		r.say("no record of this run (a newer start replaced it, or it was stopped); not running it")
		return 1
	}
	code := 0
	for {
		runStart := Now()
		data, _ = r.core.Store.Update(r.name, r.token, "run_started_at", runStart, "next_run_at", nil)
		if data == nil || r.core.Stopping(data) {
			break
		}
		code = r.runOnce(data, runStart)
		if code == 128+int(syscall.SIGHUP) {
			r.awaitHangup()
		}
		if r.hungUp.Load() {
			break
		}
		again, delay, why := r.exited(code, r.interruptedSince(runStart) || code == 130)
		if !again {
			r.say(fmt.Sprintf("exited with %s; not run again (%s)", ExitText(code), why))
			break
		}
		r.say(fmt.Sprintf("exited with %s; runs again in %s s (Ctrl-C stops it for good)", ExitText(code),
			jsonvalue.FormatG(delay)))
		if !r.pause(delay) {
			if !r.hungUp.Load() {
				latest := r.core.Store.Read(r.name)
				why := "interrupted while it waited to respawn"
				if latest != nil && r.core.Stopping(latest) {
					why = "stopped by " + r.core.Prog + " stop"
				}
				r.say("not run again (" + why + ")")
			}
			break
		}
	}
	stop()
	return r.finish(code)
}

func (r *Runner) runOnce(data Record, runStart float64) int {
	stop, restart := r.notices.Hints(data)
	run := intOf(data.Value("exits")) + 1
	for _, line := range r.core.Header(data, run, runStart, stop, restart) {
		r.say(line)
	}
	health := data.Value("health")
	done := newEvent()
	if health == "starting" {
		r.notices.starting()
	}
	if health != "up" {
		marker := ""
		if data.Truthy("ready") {
			marker = fmt.Sprintf("%s.%d.%d", r.token, run, int64(runStart*1000))
			r.say(fmt.Sprintf("run %d (%s)", run, marker))
		}
		go watchUp(r.core, r.name, r.token, r.output, data.Copy(), marker, done)
	}
	if lane := data.Object("lane"); lane != nil { // started from a lane: the command runs with its markers
		r.lane = lane
		for key, value := range shared.ServiceLaneEnv(lane) { // the shell after it keeps them too
			os.Setenv(key, value)
		}
	}
	child := exec.Command(r.command[0], r.command[1:]...)
	child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := child.Start(); err != nil {
		done.set()
		r.say(fmt.Sprintf("cannot run %s: %s", r.command[0], shared.StartError(err, r.command[0])))
		return 127
	}
	r.child.Store(child)
	child.Wait()
	done.set()
	r.child.Store(nil)
	code := provider.ExitCode(child.ProcessState)
	if code < 0 {
		return 128 - code
	}
	return code
}

// exited records this exit and reports a transition: whether to run it again, after how long, and why not.
func (r *Runner) exited(code int, interrupted bool) (bool, float64, string) {
	now := Now()
	before := r.core.Store.Read(r.name)
	if before == nil {
		before = jsonvalue.NewObject()
	}
	was := "up"
	if before.Truthy("health") {
		was = jsonvalue.Str(before.Value("health"))
	}
	runStart := now
	if before.Truthy("run_started_at") {
		runStart = floatOf(before.Value("run_started_at"))
	}
	fast := now-runStart < Knob("FAST_S")
	news := (was != "down" && was != "interrupted") || (was == "down" && !fast)
	said := ""
	if news {
		said = LastLine(r.output(40), r.token)
	}
	var data Record
	var outcome Exit
	var quiet string
	r.core.Store.Locked(func() error {
		data = r.core.Store.Read(r.name)
		if data == nil || !jsonvalue.Eq(data.Value("token"), r.token) || r.core.Stopping(data) {
			quiet = "no longer its record"
			if data != nil && r.core.Stopping(data) {
				quiet = "stopped by " + r.core.Prog + " stop"
			}
			return nil
		}
		outcome = r.core.RecordExit(data, code, now, interrupted, true, true)
		return r.core.Store.Write(r.name, data)
	})
	if quiet != "" {
		return false, 0, quiet
	}
	if outcome.Was != "down" && outcome.Was != "interrupted" { // a transition: up (or starting) to down
		r.notices.Exited(data, code, now, interrupted, outcome.Again, outcome.Delay, said, r.pane())
	}
	_, restart := r.notices.Hints(data)
	why := "no --respawn; start it again: " + restart
	if interrupted {
		why = "interrupted by hand"
	}
	return outcome.Again, outcome.Delay, why
}

// pause sleeps the respawn delay; false when a Ctrl-C (by hand or a stop) or a hangup ends the loop.
func (r *Runner) pause(delay float64) bool {
	began := Now()
	until := began + delay
	for {
		left := until - Now()
		if left <= 0 {
			return true
		}
		if r.hungUp.Load() || r.interruptedSince(began+1) {
			break
		}
		time.Sleep(time.Duration(math.Min(left, 0.2) * float64(time.Second)))
	}
	r.core.Store.Locked(func() error {
		data := r.core.Store.Read(r.name)
		if data == nil || !jsonvalue.Eq(data.Value("token"), r.token) {
			return nil
		}
		data.Pop("next_run_at")
		quiet := r.core.Stopping(data) || r.hungUp.Load()
		if !quiet {
			data.Set("health", "interrupted")
		}
		err := r.core.Store.Write(r.name, data)
		if !quiet {
			r.notices.interruptedWaiting(data)
		}
		return err
	})
	return false
}

// finish leaves the pane: quiet on a stop, gone_at recorded (and told) on a hangup, else the login shell.
func (r *Runner) finish(code int) int {
	var goneAt float64
	notifyGone, wasStopping := false, false
	var data Record
	r.core.Store.Locked(func() error {
		data = r.core.Store.Read(r.name)
		mine := data != nil && jsonvalue.Eq(data.Value("token"), r.token)
		wasStopping = mine && r.core.Stopping(data)
		if !mine || wasStopping {
			return nil
		}
		data.Pop("runner_pid")
		data.Pop("runner_started")
		if r.hungUp.Load() {
			goneAt = Now()
			data.Set("gone_at", goneAt)
			told := data.Truthy("exit") && (!data.Truthy("respawn") || data.Value("health") == "interrupted")
			notifyGone = !told
		} else {
			data.Set("shell_pid", int64(os.Getpid())) // the shell exec'd below keeps this pid
		}
		return r.core.Store.Write(r.name, data)
	})
	if r.hungUp.Load() {
		if notifyGone && data != nil {
			r.notices.Gone(data, data.Value(r.core.paneKey), goneAt)
		}
		return code
	}
	if wasStopping {
		// Flush `clear` before recording `stopped_at`, so `stop` does not close the pane ahead of it.
		r.notices.stopped()
		r.core.Store.Locked(func() error {
			current := r.core.Store.Read(r.name)
			if current != nil && jsonvalue.Eq(current.Value("token"), r.token) {
				current.Set("stopped_at", Now())
				current.Pop("runner_pid")
				current.Pop("runner_started")
				return r.core.Store.Write(r.name, current)
			}
			return nil
		})
		return code
	}
	lane := r.lane
	if data != nil && data.Value("lane") != nil {
		lane = data.Object("lane")
	}
	return r.core.laneShell(lane, r.say)
}

// The hooks of an older Herdr pane (its typed line) ----------------------------------------------------------------

// legacyRun is `run` typed by an older herdr-service before the command: run it once, note a Ctrl-C, watch for up;
// a closed pane (SIGHUP) is recorded and told.
func (c *Core) legacyRun(name, runToken string, command []string) int {
	notices := NewNotices(c, name)
	now := Now()
	var data Record
	c.Store.Locked(func() error {
		current := c.Store.Read(name)
		if !c.ActiveToken(current, runToken) {
			return nil
		}
		current.Set("run_started_at", now)
		current.Pop("interrupted_at")
		current.Pop("next_run_at")
		data = current
		return c.Store.Write(name, current)
	})
	if data == nil {
		return 1
	}
	stop, restart := notices.Hints(data)
	run := intOf(data.Value("exits")) + 1
	for _, line := range c.Header(data, run, now, stop, restart) {
		// runToken is the service run's identity (stale runs are told apart by it), not a credential.
		// nosemgrep: secret-value-printed-go
		fmt.Fprintf(c.Stdout, "%s %s (%s): %s\n", c.Prog, name, runToken, line)
	}
	var mu sync.Mutex
	var interrupts []float64
	var hungUp atomic.Bool
	var child atomic.Pointer[exec.Cmd]
	ch := make(chan os.Signal, 8)
	signal.Notify(ch, syscall.SIGINT, syscall.SIGHUP, syscall.SIGTERM)
	quit := make(chan struct{})
	defer func() {
		signal.Stop(ch)
		close(quit)
	}()
	go func() {
		for {
			select {
			case got := <-ch:
				held := child.Load()
				switch got {
				case syscall.SIGINT:
					mu.Lock()
					interrupts = append(interrupts, Now())
					mu.Unlock()
				case syscall.SIGHUP:
					hungUp.Store(true)
					if held != nil {
						held.Process.Signal(got)
					}
				case syscall.SIGTERM:
					if held != nil {
						held.Process.Signal(got)
					} else {
						signal.Stop(ch)
						syscall.Kill(os.Getpid(), syscall.SIGTERM)
					}
				}
			case <-quit:
				return
			}
		}
	}()
	done := newEvent()
	health := data.Value("health")
	if health != "up" && !(health == "starting" && data.Truthy("ready")) {
		marker := ""
		if data.Truthy("ready") && health == "down" {
			marker = fmt.Sprintf("%s.%d", runToken, int64(now))
			fmt.Fprintf(c.Stdout, "%s: %s run %d (%s)\n", c.Prog, name, run, marker)
		}
		output := func(lines int) string {
			record := c.Store.Read(name)
			if record == nil {
				record = jsonvalue.NewObject()
			}
			found, err := c.WhereNow(name, record)
			if err != nil || found == nil {
				return ""
			}
			return c.Tail(jsonvalue.Str(found.Value(c.paneKey)), lines)
		}
		go watchUp(c, name, runToken, output, data.Copy(), marker, done)
	}
	process := exec.Command(command[0], command[1:]...)
	process.Stdin, process.Stdout, process.Stderr = os.Stdin, os.Stdout, os.Stderr
	if lane := data.Object("lane"); data.Value("lane") != nil {
		env := os.Environ()
		for key, value := range shared.ServiceLaneEnv(lane) {
			env = append(env, key+"="+value)
		}
		process.Env = env
	}
	if err := process.Start(); err != nil {
		done.set()
		fmt.Fprintf(c.Stderr, "%s %s: cannot run %s: %s\n", c.Prog, name, command[0], shared.StartError(err,
			command[0]))
		return 127
	}
	child.Store(process)
	process.Wait()
	done.set()
	code := provider.ExitCode(process.ProcessState)
	if code == -int(syscall.SIGHUP) { // a loaded machine may deliver the group's SIGHUP to the command first
		deadline := time.Now().Add(time.Duration(HangupGraceS * float64(time.Second)))
		for !hungUp.Load() && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
	}
	if hungUp.Load() {
		var gone Record
		c.Store.Locked(func() error {
			current := c.Store.Read(name)
			if !c.ActiveToken(current, runToken) {
				return nil
			}
			current.Set("gone_at", Now())
			gone = current
			return c.Store.Write(name, current)
		})
		if gone != nil { // told outside the lock, as the runner's finish does
			notices.Gone(gone, gone.Value(c.paneKey), floatOf(gone.Value("gone_at")))
		}
		return 128 + int(syscall.SIGHUP)
	}
	mu.Lock()
	first := interrupts
	mu.Unlock()
	if len(first) > 0 {
		c.Store.Locked(func() error {
			current := c.Store.Read(name)
			if !c.ActiveToken(current, runToken) {
				return nil
			}
			current.Set("interrupted_at", first[0])
			return c.Store.Write(name, current)
		})
	}
	if code < 0 {
		return 128 - code
	}
	return code
}

// legacyExited is `exited`, run by an older pane's shell after its command: record, tell on transitions; with
// --respawn, 0 runs it again. Protocol 2 sleeps the respawn delay here; protocol 1 leaves it to the shell's `sleep`;
// another protocol is told and not respawned.
func (c *Core) legacyExited(name string, code int, respawn bool, runToken string, proto int) int {
	notices := NewNotices(c, name)
	now := Now()
	say := func(outcome string) {
		// runToken is the service run's identity (stale runs are told apart by it), not a credential.
		// nosemgrep: secret-value-printed-go
		fmt.Fprintf(c.Stdout, "%s %s (%s): exited with %s; %s\n", c.Prog, name, runToken, ExitText(code), outcome)
	}
	if proto != 1 && proto != LegacyProto {
		say(fmt.Sprintf("not run again (its pane runs an unknown hook protocol %d)", proto))
		var data Record
		c.Store.Locked(func() error {
			current := c.Store.Read(name)
			if !c.ActiveToken(current, runToken) {
				return nil
			}
			current.Set("exit", jsonvalue.NewObject("code", int64(code), "at", now))
			current.Set("health", "down")
			data = current
			return c.Store.Write(name, current)
		})
		if data == nil {
			return 1
		}
		if c.ActiveToken(c.Store.Read(name), runToken) {
			_, restart := notices.Hints(data)
			c.Provider.Notify(fmt.Sprintf("Service %s: its pane runs an unknown hook protocol %d", name, proto),
				fmt.Sprintf("Exit code %d; not respawned. Restart it to retype its line: %s", code, restart), "request",
				false, true)
		}
		return 1
	}
	var data Record
	var outcome Exit
	interrupted := false
	c.Store.Locked(func() error {
		current := c.Store.Read(name)
		if !c.ActiveToken(current, runToken) {
			return nil
		}
		runStart := now
		if current.Truthy("run_started_at") {
			runStart = floatOf(current.Value("run_started_at"))
		}
		at, ok := number(current.Value("interrupted_at"))
		interrupted = code == 130 || (ok && at >= runStart-1)
		outcome = c.RecordExit(current, code, now, interrupted, respawn, proto >= 2)
		current.Pop("gave_up")
		data = current
		return c.Store.Write(name, current)
	})
	if data == nil {
		say("not run again (stopped, or a newer start replaced this run)")
		return 1
	}
	_, restart := notices.Hints(data)
	if outcome.Was != "down" && outcome.Was != "interrupted" { // a transition: up (or starting) to down
		found, err := c.WhereNow(name, data)
		said := ""
		if err == nil && found != nil {
			said = LastLine(c.Tail(jsonvalue.Str(found.Value(c.paneKey)), 40), runToken)
		}
		if !c.ActiveToken(c.Store.Read(name), runToken) {
			return 1
		}
		notices.Exited(data, code, now, interrupted, outcome.Again, outcome.Delay, said, data.Value(c.paneKey))
	}
	if !outcome.Again {
		why := "no --respawn; start it again: " + restart
		if interrupted {
			why = "interrupted by hand"
		}
		say("not run again (" + why + ")")
		return 1
	}
	say(fmt.Sprintf("runs again in %s s (Ctrl-C stops it for good)", jsonvalue.FormatG(outcome.Delay)))
	if proto < 2 {
		if c.ActiveToken(c.Store.Read(name), runToken) {
			return 0
		}
		return 1
	}
	ch := make(chan os.Signal, 1) // Ctrl-C here (a stop, or by hand) ends the loop
	signal.Notify(ch, syscall.SIGINT)
	defer signal.Stop(ch)
	select {
	case <-time.After(time.Duration(math.Max(0, now+outcome.Delay-Now()) * float64(time.Second))):
	case <-ch:
		active := false
		c.Store.Locked(func() error {
			current := c.Store.Read(name)
			active = c.ActiveToken(current, runToken)
			if !active {
				return nil
			}
			current.Pop("next_run_at")
			current.Set("health", "interrupted")
			return c.Store.Write(name, current)
		})
		why := "stopped"
		if active {
			why = "interrupted while it waited to respawn"
		}
		// runToken is the service run's identity (stale runs are told apart by it), not a credential.
		// nosemgrep: secret-value-printed-go
		fmt.Fprintf(c.Stdout, "%s %s (%s): not run again (%s)\n", c.Prog, name, runToken, why)
		return 1
	}
	result := 1
	c.Store.Locked(func() error {
		current := c.Store.Read(name)
		if !c.ActiveToken(current, runToken) {
			return nil
		}
		current.Pop("next_run_at")
		result = 0
		return c.Store.Write(name, current)
	})
	return result
}

// legacy is whether a record is of a pane an older herdr-service started (its shell typed the hooks).
func legacy(data Record) bool { return data != nil && data.Truthy("pane_shell") }
