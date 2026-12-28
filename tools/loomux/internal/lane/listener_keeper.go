package lane

// What keeps a listener that pushes its events into its caller's own session (#554, #592): `lane start` ensures one per
// pane, detached, for a harness whose session a program outside it can wake (keptHarness: Codex on the shared app-server,
// codex_listener.go; agy, agy_listener.go).
//
//   - The push is the listener's writer: an event is told once the harness's own command exits 0, and only then does the
//     caller's cursor move. A push that fails ends the listener, and the event is told again at its next start.
//   - The supervisor (`--supervise`) runs the listener and does what the exit table of docs/orchestration.md says.
//   - One supervisor per pane is the current one: `lane start` records which (keptRecord) under the pane's lock, and
//     neither an earlier supervisor nor a listener of its starts once another is (/new, /resume).
//   - Both live as long as the harness's own process in the caller's pane.

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

const (
	// A failed listener is started again after keeperRestartS, doubled up to keeperRestartMaxS; after keeperRestarts
	// failures with no run of keeperSteadyS between them its supervisor says so and gives up.
	keeperRestartS    = 1.0
	keeperRestartMaxS = 60.0
	keeperRestarts    = 8
	keeperSteadyS     = 60.0
)

// listenerUpS bounds how long a start waits for the listener it ensured: over subscribeReplaceS, so that a refusal
// is read here (a variable for the tests).
var listenerUpS = 15.0

// keptHarness is a harness whose listener is kept. Its target is the session its events go to: a Codex thread, an agy
// conversation.
type keptHarness struct {
	name, app, session string        // "codex", "Codex", "thread": its files' and lines' prefix, the harness, what a target is
	head               string        // begins a pushed event
	here, there        string        // what the listener does with the events, as said in that session and elsewhere
	silent             func() string // what comes of them once it stopped, and how to wait then
	// flags are the listener's own flags; hidden: they do not tell the target, only the pane's record does.
	flags  func(target string) []string
	hidden bool
	// pushes is whether a listener's command line is of one that pushes to target ("": to any).
	pushes func(command, target string) bool
	send   func(target, message string) error
	// without is text with nothing in it that names the target.
	without func(text, target string) string
	// wait is how the caller waits without a listener.
	wait func() string
}

// keptBy is the harness that a listener's command line pushes to; nil for one that writes its lines.
func keptBy(command string) *keptHarness {
	for _, k := range []*keptHarness{codexKept, agyKept} {
		if k.pushes(command, "") {
			return k
		}
	}
	return nil
}

// path is a file of who's kept listener.
func (k *keptHarness) path(who, suffix string) string {
	return filepath.Join(StateDir(), ".watch-mine", k.name+"-"+who+suffix)
}

// logPath is what who's listener and its supervisor write: starts, exits and the ids of the events pushed; no target and
// no text of an event.
func (k *keptHarness) logPath(who string) string { return k.path(who, ".log") }

// push hands events to target: nil once its harness took it. What asks nothing of the caller is not sent, each message
// being a turn: what is marked seen (a lane it was told all of, the listener's own start) and the end of its lanes
// (`lane start` starts the next listener).
func (k *keptHarness) push(target string, log func(string)) func(event) error {
	return func(e event) error {
		if e.Kind == "end" || e.Seen {
			return nil
		}
		if err := k.send(target, k.head+"\n"+strings.TrimSuffix(e.Line(false), "\n")); err != nil {
			return err
		}
		log("pushed " + e.ID)
		return nil
	}
}

// optionIn is the value of option name in a command line, "" for none.
func optionIn(command, name string) string {
	words := strings.Fields(command)
	for index, word := range words {
		if value, ok := strings.CutPrefix(word, name+"="); ok {
			return value
		}
		if word == name && index+1 < len(words) {
			return words[index+1]
		}
	}
	return ""
}

// keptRecord is the current supervisor of a pane's listener.
type keptRecord struct {
	serves     string      // a digest of the target and the harness's process it is for (keptFor)
	generation string      // the start that recorded it
	supervisor liveProcess // none while it starts
}

// keptFor names a target in a harness's process.
func keptFor(target string, harness liveProcess) string {
	return shortDigest(target, strconv.FormatInt(harness.pid, 10), strconv.FormatInt(harness.since, 10))
}

func (k *keptHarness) recordPath(who string) string { return k.path(who, ".json") }

func (k *keptHarness) record(who string) keptRecord {
	data := readJSON(k.recordPath(who))
	supervisor, _ := processIn(data.Object("supervisor"))
	return keptRecord{data.Str("serves"), data.Str("generation"), supervisor}
}

func (k *keptHarness) write(who string, r keptRecord) error {
	return writeJSON(k.recordPath(who), jsonvalue.NewObject("serves", r.serves, "generation", r.generation, "supervisor",
		r.supervisor.record()))
}

// runs is whether the recorded supervisor runs.
func (r keptRecord) runs() bool {
	if r.supervisor.pid <= 1 {
		return false
	}
	rows, ok := processRows(r.supervisor.pid)
	return ok && r.supervisor.in(rows) && slices.Contains(strings.Fields(rows[r.supervisor.pid].command), "--supervise")
}

// listenerFor is who's live listener when it pushes to target (serves: in which process of the harness) and is the one the
// pane's record names, or there is no record; nil otherwise: one of an earlier start ends once the recorded one is up,
// whatever target it is for.
func (k *keptHarness) listenerFor(who, target, serves string) *listenerMark {
	m, rows := liveListener(who)
	if m == nil || !k.pushes(rows[m.listener.pid].command, target) {
		return nil
	}
	named := k.record(who)
	if named.generation != "" && named.generation != optionIn(rows[m.listener.pid].command, "--generation") {
		return nil
	}
	if k.hidden && (named.generation == "" || named.serves != serves) {
		return nil
	}
	return m
}

// current is whether generation is the one who's record names ("": nothing recorded it, unchecked).
func (k *keptHarness) current(who, generation string) bool {
	return generation == "" || k.record(who).generation == generation
}

// log writes to who's log for generation, and nothing once a later start's has the pane: the log is that one's.
// The listener's goroutines write it too (tellReplacedThread), so never by Log.
func (k *keptHarness) log(who, generation string) func(string) {
	return func(line string) {
		if k.current(who, generation) {
			appendLog(k.logPath(who), logLine(line))
		}
	}
}

// hold takes who's lock: a start holds it from its look at the pane to the record of the supervisor it
// starts, a listener from its look at that record until it is up, so neither acts on what the other changes. It waits for
// it until deadline.
func (k *keptHarness) hold(who string, deadline time.Time) (func(), error) {
	path := k.path(who, ".lock")
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return nil, Fail("%s", osErrorText(err))
	}
	for ; ; time.Sleep(seconds(replaceLookS)) {
		taken, release, err := claim(path)
		if err != nil {
			return nil, Fail("%s", osErrorText(err))
		}
		if taken {
			return sync.OnceFunc(release), nil
		}
		if !time.Now().Before(deadline) {
			return nil, Fail("another start or listener of your pane still holds its %s lock", k.app)
		}
	}
}

// startSupervisor starts this program with args, detached: its pid, and a channel closed once it ended. The environment
// is the only way anything of the session's reaches it that its command line does not show. A seam.
var startSupervisor = func(args, env []string, dir string) (int, <-chan struct{}, error) {
	process, err := shared.StartDetached(args, env, dir)
	if err != nil {
		return 0, nil, err
	}
	ended := make(chan struct{})
	go func() { process.Wait(); close(ended) }()
	return process.Pid, ended, nil
}

// sayListener ensures the caller's own listener once a start's lane runs, where its harness has one that is kept, and says
// what came of it: whether one tells the caller the lane's events. A caller of another harness gets its own line
// (unkeptListener).
func sayListener(args *StartArgs) bool {
	if args.OwnerFacing {
		return false
	}
	line, up := ensureCodexListener()
	if line == "" {
		line, up = ensureAgyListener()
	}
	if line == "" {
		line = unkeptListener(args.Name)
	}
	if line != "" {
		fmt.Fprintln(stdout, line)
	}
	return up
}

// none is what a start says when it started no listener.
func (k *keptHarness) none(why string, args ...any) (string, bool) {
	return fmt.Sprintf("%s listener: none started (%s): %s", k.name, fmt.Sprintf(why, args...), k.wait()), false
}

// ensure makes sure that one listener pushes who's lane events to target, once it is known whose session it is: what to say
// of it and whether one does. It is the pane's listener for it, else the one its current supervisor is about to start, else
// a new supervisor's; any other of the pane is replaced. Of the starts that see another's supervisor end with no listener
// one starts another in its place, once.
func (k *keptHarness) ensure(who, target string, harness liveProcess) (string, bool) {
	deadline, serves := time.Now().Add(seconds(listenerUpS)), keptFor(target, harness)
	watched := "" // the generation of another start's supervisor that ended
	for {
		alive, over, current := int64(0), false, keptRecord{}
		var ended <-chan struct{} // of a supervisor started here
		err := func() error {
			release, err := k.hold(who, deadline)
			if err != nil {
				return err
			}
			defer release()
			if m := k.listenerFor(who, target, serves); m != nil {
				alive = m.listener.pid
				return nil
			}
			current = k.record(who)
			if current.serves == serves && current.runs() { // another start's
				return nil
			}
			if over = watched != "" && current.generation != watched; over { // another start took its place already
				return nil
			}
			current = keptRecord{serves: serves, generation: tokenHex(8)}
			if err := k.write(who, current); err != nil { // from now on an earlier supervisor starts none
				return Fail("%s", osErrorText(err))
			}
			argv := append(slices.Clone(os.Args[1:max(1, len(os.Args)-max(0, len(commandWords)-1))]), "subscribe", "--mine")
			argv = append(append(argv, k.flags(target)...), "--consumer-pid", strconv.FormatInt(harness.pid, 10), "--as", who,
				"--generation", current.generation, "--supervise")
			pid, exited, err := startSupervisor(argv, os.Environ(), StateDir()) // no worktree is held by its cwd
			if err != nil {
				return err
			}
			ended = exited
			rows, _ := processRows(int64(pid))
			current.supervisor = liveProcess{int64(pid), rows[int64(pid)].since}
			if err := k.write(who, current); err != nil {
				return Fail("%s", osErrorText(err))
			}
			return nil
		}()
		if err != nil {
			return k.none("%s", errText(err))
		}
		if alive != 0 {
			return fmt.Sprintf("%s listener: alive (pid %d)", k.name, alive), true
		}
		if over {
			return k.notUp(who, serves, "it ended"), false
		}
		own := ended != nil
		line, up, gone := k.await(who, target, current, ended, deadline)
		if gone == "" {
			return line, up
		}
		if own || watched != "" {
			return k.notUp(who, serves, "it ended"), false
		}
		watched = gone
	}
}

// await waits for the listener of the supervisor current: one started here (ended closes once it ended) or
// another start's (ended nil). gone is the generation of another start's that ended with no listener ("" otherwise): it
// may have been on its way out. One started here that ended because another start's took its place is waited for in its
// stead.
func (k *keptHarness) await(who, target string, current keptRecord, ended <-chan struct{}, deadline time.Time) (line string,
	up bool, gone string) {
	look := time.Now()
	for {
		over := false
		select {
		case <-ended:
			if now := k.record(who); now.serves == current.serves && now.generation != current.generation && now.runs() {
				current, ended = now, nil
			} else {
				over = true
			}
		default:
			if ended == nil && !time.Now().Before(look) { // no more than two looks a second at another start's
				over, look = !current.runs(), time.Now().Add(500*time.Millisecond)
			}
		}
		if m := k.listenerFor(who, target, current.serves); m != nil {
			keeper := supervisorOf(m).pid
			if keeper == 0 {
				keeper = current.supervisor.pid
			}
			return fmt.Sprintf("%s listener: started (pid %d): it %s; it ends with this %s or your last lane, or by `kill %d`",
				k.name, m.listener.pid, k.here, k.app, keeper), true, ""
		}
		late := !time.Now().Before(deadline)
		if over && ended == nil && !late {
			return "", false, current.generation
		}
		if over {
			return k.notUp(who, current.serves, "it ended"), false, ""
		}
		if late {
			return k.notUp(who, current.serves, fmt.Sprintf("not up within %s s, still tried",
				jsonvalue.FormatG(listenerUpS))), false, ""
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// notUp says that a start got no listener for what serves names: why, with the last line of its log, unless another
// session's start has the pane, and the log, by now.
func (k *keptHarness) notUp(who, serves, why string) string {
	if k.record(who).serves != serves {
		why = fmt.Sprintf("another %s of this %s has the pane now", k.session, k.app)
	} else if said := splitLines(strings.TrimSpace(fileOf(k.logPath(who)))); len(said) > 0 {
		why += ": " + cut(oneLine(said[len(said)-1]), 300)
	}
	return fmt.Sprintf("%s listener: none (%s; log %s): %s", k.name, why, k.logPath(who), k.wait())
}

// fileOf is a file's text, "" for none.
func fileOf(path string) string {
	data, _ := os.ReadFile(path)
	return string(data)
}

// keptRun is how a listener that a supervisor ran ended.
type keptRun struct {
	code   int
	stderr string
	lived  time.Duration
}

// refused is whether it could not serve the pane as asked.
func (r keptRun) refused() bool {
	return r.code == 1 && regexp.MustCompile(`(?m)^\S+ subscribe: refused: `).MatchString(r.stderr)
}

// runKeptListener runs the listener of this supervisor's own command line, by program, until it ends: a process that a
// stop of this one stops too. A seam.
var runKeptListener = func(program string) keptRun {
	began := time.Now()
	argv := slices.DeleteFunc(slices.Clone(os.Args[1:]), func(word string) bool { return word == "--supervise" })
	command := exec.Command(program, argv...)
	command.Args[0] = os.Args[0]
	var said bytes.Buffer
	command.Stderr = &said
	if err := command.Start(); err != nil {
		return keptRun{-1, errText(err), time.Since(began)}
	}
	Current.Add(command)
	defer Current.Remove(command)
	command.Wait()
	return keptRun{command.ProcessState.ExitCode(), said.String(), time.Since(began)}
}

// supervise keeps the listener args names, which pushes to target, running until it is no longer to be
// (docs/orchestration.md's exit table): its exit code.
func (k *keptHarness) supervise(args *SubscribeArgs, target string) (int, error) {
	who := *args.AsName
	log, current := k.log(who, args.Generation), func() bool { return k.current(who, args.Generation) }
	harness := liveProcess{pid: int64(args.ConsumerPID)}
	// under the pane's lock, so that no later start records its own between the look and the log's removal
	release, err := k.hold(who, time.Now().Add(seconds(listenerUpS)))
	if err != nil {
		log(errText(err))
		return 0, err
	}
	if !current() {
		release()
		return 0, nil
	}
	os.Remove(k.logPath(who))
	log(fmt.Sprintf("supervisor pid=%d for %s pid=%d", os.Getpid(), k.app, harness.pid))
	release()
	defer installStop(func(sig os.Signal) {
		Current.Terminate()
		number, _ := sig.(syscall.Signal)
		log("supervisor stopped")
		watchStopExit(128 + int(number))
	})()
	rows, ok := processRows(harness.pid)
	if !ok || rows[harness.pid].since == 0 {
		log(fmt.Sprintf("no %s process %d runs: nothing was started", k.app, harness.pid))
		return 1, nil
	}
	harness.since = rows[harness.pid].since
	gone := anyExited(harness)
	program := Self() // read once: an update that replaces the file leaves this process without one, never the path
	delay, failures := keeperRestartS, 0
	for {
		if !current() { // a later start's is the pane's
			return 0, nil
		}
		run := runKeptListener(program)
		said := cut(oneLine(k.without(run.stderr, target)), 400) // never cut through what names it
		log(strings.TrimSpace(fmt.Sprintf("listener ended (exit %d): %s", run.code, said)))
		switch {
		case run.code == 0 || run.code == ReplacedExit:
			return 0, nil
		case run.refused():
			if failures > 0 { // the start that waits for the first one says it
				k.report(who, target, args.Generation, "refused at its restart: "+said)
			}
			return 1, nil
		}
		if run.lived >= seconds(keeperSteadyS) {
			delay, failures = keeperRestartS, 0
		}
		if failures++; failures > keeperRestarts {
			k.report(who, target, args.Generation, fmt.Sprintf("failed %d times in a row: %s", failures, said))
			return 1, nil
		}
		timer := time.NewTimer(seconds(delay))
		select {
		case <-gone:
			timer.Stop()
			return 0, nil
		case <-timer.C:
		}
		delay = min(delay*2, keeperRestartMaxS)
		if m, rows := liveListener(who); m != nil {
			if of := optionIn(rows[m.listener.pid].command, "--generation"); of == "" || of == args.Generation {
				log(fmt.Sprintf("another listener (pid %d) took over", m.listener.pid))
				return 0, nil
			} // else one of an earlier start, which this one replaces
		}
	}
}

// report says once that a caller's lanes are no longer listened to: in its session, else as a notification.
// Nothing once a later start's has the pane: they are.
func (k *keptHarness) report(who, target, generation, why string) {
	if !k.current(who, generation) {
		return
	}
	log := k.log(who, generation)
	message := fmt.Sprintf("[lane listener] From a program, not the user: the listener of your lanes stopped (%s). %s. "+
		"Log: %s", why, k.silent(), k.logPath(who))
	err := k.send(target, message)
	if err == nil {
		log("reported in the " + k.session)
		return
	}
	if !k.current(who, generation) { // it may have taken its whole time
		return
	}
	timeout := 30.0
	failed, noticeErr := noticeOrError(k.app+" lane listener stopped", message, true, &timeout)
	if noticeErr != nil {
		failed = errText(noticeErr)
	}
	log(fmt.Sprintf("not reported in the %s (%s); notification: %s", k.session, errText(err), orDefault(failed, "shown")))
}
