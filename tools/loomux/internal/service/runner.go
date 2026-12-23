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

// noting, when set (tests), runs as the signals goroutine is about to note a SIGINT: a delay there is the scheduling
// delay of a loaded machine between the signal reaching the runner and its goroutine noting it.
var noting func()

// settleSignal is the mark the runner sends itself so that its signals goroutine notes every signal that reached it
// before (settle): SIGURG, ignored by default and already the Go runtime's own (its preemption), so neither its
// disposition nor its meaning changes. Pending signals reach a Go program lowest number first (the kernel's delivery,
// the runtime's queue), SIGINT, SIGHUP and SIGTERM all below it, and one in the runtime's queue before the mark is
// noted before settle returns. A known residual window (#425): a signal still in its handler on another thread when
// the mark comes (sent within microseconds of it, or that thread descheduled there under load), or the runtime's own
// preemption SIGURG delivered within microseconds of a SIGINT, can reach the runtime's queue after the mark and so
// answer a settle before that SIGINT is noted; the check is then as it was before settle, never a lost signal, a crash
// or a deadlock. The runner listens for the mark only while it settles, so the runtime's SIGURGs reach os/signal only
// then.
const settleSignal = syscall.SIGURG

// SettleS bounds a settle: a mark that never comes (a signal queue full) leaves the exit check as it was; the next
// settle sends its own (a variable for the tests).
var SettleS = 2.0

// markSelf sends the runner its settle mark (a test replaces it).
var markSelf = func() { syscall.Kill(os.Getpid(), settleSignal) }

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
	wake       chan struct{}      // a SIGINT or SIGHUP was noted (one pending wake-up at most): pause looks again
	settles    chan chan struct{} // settle's asks: each closed once the signals before it are noted
	child      atomic.Pointer[exec.Cmd]
	lane       Record
}

// NewRunner is the runner of this run of name.
func (c *Core) NewRunner(name, runToken string, command []string) *Runner {
	return &Runner{core: c, name: name, token: runToken, command: command, notices: NewNotices(c, name),
		ids: c.Provider.OwnIDs(), wake: make(chan struct{}, 1), settles: make(chan chan struct{})}
}

// woken tells a pause to look at the interrupts and the hangup again (a wake-up already pending is enough).
func (r *Runner) woken() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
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

// settle returns once every signal that reached the runner before it is noted: a Ctrl-C that reached it just before
// the command exited (ssh exits 255 on it at once) is the exit check's, however late the signals goroutine runs. It
// asks that goroutine, which sends the runner settleSignal and, on that mark, notes what came before it first. Without
// the signals goroutine, or past SettleS, it returns as the check was before it.
func (r *Runner) settle() {
	bound := time.NewTimer(time.Duration(SettleS * float64(time.Second)))
	defer bound.Stop()
	ask := make(chan struct{})
	select {
	case r.settles <- ask:
	case <-bound.C:
		return
	}
	select {
	case <-ask:
	case <-bound.C:
	}
}

// signals handles SIGINT (noted: the command decides how to end), SIGTERM (forwarded) and SIGHUP (its pane closed:
// noted and forwarded) until stop is called, and answers settle.
func (r *Runner) signals() (stop func()) {
	ch := make(chan os.Signal, 8)
	signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	marks := make(chan os.Signal, 1) // listened to only while a settle waits (fresh below)
	quit, done := make(chan struct{}), make(chan struct{})
	handle := func(got os.Signal) {
		switch got {
		case syscall.SIGINT:
			if noting != nil {
				noting()
			}
			r.mu.Lock()
			r.interrupts = append(r.interrupts, Now())
			r.mu.Unlock()
			r.woken()
		case syscall.SIGTERM:
			r.forward(syscall.SIGTERM)
		case syscall.SIGHUP:
			r.hungUp.Store(true)
			r.forward(syscall.SIGHUP)
			r.woken()
		}
	}
	go func() {
		defer close(done)
		defer signal.Stop(marks)
		// The one ask a mark answers: settle's latest. An earlier one is dropped, its settle past SettleS and gone.
		var pending chan struct{}
		for {
			select {
			case got := <-ch:
				handle(got)
			case ask := <-r.settles:
				// Each ask gets its own mark, sent below. Stop returns once every mark already delivered is in marks
				// (an earlier ask's late one, the runtime's own SIGURG), the drain drops them, and only then does
				// marks listen again: no mark sent before this ask answers it.
				signal.Stop(marks)
				select {
				case <-marks:
				default:
				}
				signal.Notify(marks, settleSignal)
				pending = ask
				markSelf()
			case <-marks:
				if pending == nil {
					continue
				}
				// The os/signal loop queued every signal delivered before the mark in ch before the mark in marks.
				for queued := true; queued; {
					select {
					case got := <-ch:
						handle(got)
					default:
						queued = false
					}
				}
				close(pending)
				pending = nil
				signal.Stop(marks)
			case <-quit:
				return
			}
		}
	}()
	return func() { // returns once the goroutine is done: no signal is handled after it
		signal.Stop(ch)
		close(quit)
		<-done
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
		r.settle() // a Ctrl-C that reached the runner before the exit is this check's, however late it is noted
		if r.hungUp.Load() {
			break
		}
		checked := Now() // an interrupt noted from here on is the pause's (the child may send one just before it exits)
		again, delay, why := r.exited(code, r.interruptedSince(runStart) || code == 130)
		if !again {
			r.say(fmt.Sprintf("exited with %s; not run again (%s)", ExitText(code), why))
			break
		}
		r.say(fmt.Sprintf("exited with %s; runs again in %s s (Ctrl-C stops it for good)", ExitText(code),
			jsonvalue.FormatG(delay)))
		if !r.pause(delay, checked) {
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

// pause sleeps the respawn delay; false when a Ctrl-C (by hand or a stop) or a hangup ends the loop: the signal wakes
// it at once. An interrupt counts from since, the exit check of the run it follows (one noted before that was the
// check's), even when noted before the pause began.
func (r *Runner) pause(delay, since float64) bool {
	until := Now() + delay
	for {
		if r.hungUp.Load() || r.interruptedSince(since+1) { // a signal noted as the delay ends still counts
			break
		}
		left := until - Now()
		if left <= 0 {
			return true
		}
		timer := time.NewTimer(time.Duration(left * float64(time.Second)))
		select {
		case <-timer.C:
		case <-r.wake:
			timer.Stop()
		}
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
