package service

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// Entry is one command running this core over its provider (loomux-service on Rex, the herdr-service entry on Herdr,
// which loomux-service runs in-process there, #334): its name, help, record directory and format, the command its
// runner is, and its option help. Presentation and layout only.
type Entry struct {
	Prog                 string   // loomux-service (#334: the Herdr entry's was herdr-service until v0.3.0)
	Doc                  string   // the help: its first paragraph the description, the rest the epilog
	Runner               []string // what the pane runs before `run <name> --token T -- <command>`
	StateParts           []string // the record directory under XDG_STATE_HOME
	Pretty               bool     // records indented and sorted (Rex) or on one line (Herdr)
	StartWorkspaceHelp   string
	RestartWorkspaceHelp string
	MachineHelp          string
	RemoteBackend        bool // --machine runs the remote command with LOOMUX_BACKEND=<provider> (both entries, #334)
}

// Core is loomux-service over one provider: the whole lifecycle, the same on every provider.
type Core struct {
	Provider      provider.Provider
	Entry         Entry
	Prog          string
	Store         *Store
	paneKey       string
	workspaceKey  string
	workspaceNoun string
	machine       string
	viaMachine    string
	Stdout        io.Writer
	Stderr        io.Writer
	// Exec replaces this process with the login shell after the command (nil: syscall.Exec).
	Exec func(path string, argv, env []string) error
	// SSH runs the whole command on a saved machine (nil: shared.SSHRun).
	SSH func(target string, command []string, call shared.SSHCall) (shared.SSHResult, error)
	// Sleep waits between polls (nil: time.Sleep).
	Sleep func(time.Duration)
}

// New is the core of entry over p.
func New(p provider.Provider, entry Entry) *Core {
	keys := p.IDKeys()
	c := &Core{Provider: p, Entry: entry, Prog: entry.Prog, Store: NewStore(entry.Pretty, entry.StateParts...),
		paneKey: keys[0], workspaceKey: keys[len(keys)-1], workspaceNoun: strings.ToLower(p.WorkspaceMetavar()),
		Stdout: os.Stdout, Stderr: os.Stderr}
	c.machine = os.Getenv("LOOMUX_SERVICE_MACHINE")
	if c.machine != "" {
		c.viaMachine = " --machine " + c.machine
	}
	return c
}

func (c *Core) say(format string, args ...any) { fmt.Fprintf(c.Stdout, format+"\n", args...) }

func (c *Core) sleep(duration time.Duration) {
	if c.Sleep != nil {
		c.Sleep(duration)
		return
	}
	time.Sleep(duration)
}

// RecordBackstop is the longest a record wait sleeps on its watch without a change (a runner that died without a
// word leaves its record as it was).
const RecordBackstop = time.Second

// recordWait wakes on a change of one record (atomic replaces) by the native file watch; without one (the stat poll),
// or once it broke, it polls the record every 100 ms.
type recordWait struct {
	core    *Core
	watcher *shared.FileWatcher
}

// watchRecord watches name's record; drop it after the wait.
func (c *Core) watchRecord(name string) *recordWait {
	wait := &recordWait{core: c, watcher: shared.NewFileWatcher([]string{c.Store.Path(name)}, false)}
	if wait.watcher.Mode() == "poll" {
		wait.drop()
	}
	return wait
}

func (w *recordWait) drop() {
	if w.watcher != nil {
		w.watcher.Close()
		w.watcher = nil
	}
}

// next waits until the record changes, at most left (and RecordBackstop); polling, 100 ms at most. A watch that
// broke returns at once, without the poll's sleep: the caller reads the record and its time left again, then polls.
func (w *recordWait) next(left time.Duration) {
	left = max(0, left)
	if w.watcher != nil {
		if w.watcher.Next(min(left, RecordBackstop).Seconds()) == shared.WatchBroken {
			w.drop()
		}
		return
	}
	w.core.sleep(min(100*time.Millisecond, left))
}

// Knobs ---------------------------------------------------------------------------------------------------------

// Knob is LOOMUX_SERVICE_<name> as a number, else its default; a value that is no number panics with an *Error (the
// command line says it).
func Knob(name string) float64 {
	for _, knob := range knobs {
		if knob.name != name {
			continue
		}
		if value := os.Getenv("LOOMUX_SERVICE_" + name); value != "" {
			number, err := shared.PyFloat(value)
			if err != nil {
				panic(fail("LOOMUX_SERVICE_%s=%s is not a number", name, jsonvalue.Quote(value)))
			}
			return number
		}
		return knob.value
	}
	panic("no knob " + name)
}

// KnobsSet are the knobs this environment sets, in their order.
func KnobsSet() []string {
	var set []string
	for _, knob := range knobs {
		if os.Getenv("LOOMUX_SERVICE_"+knob.name) != "" {
			set = append(set, knob.name)
		}
	}
	return set
}

// Records --------------------------------------------------------------------------------------------------------

// Stopping is whether a `stop` marked this service within its grace period (a stop that died leaves a stale mark).
func (c *Core) Stopping(data Record) bool {
	at, ok := number(data.Value("stopping_at"))
	return ok && Now()-at < Knob("STOP_S")+30
}

// ActiveToken is whether data is this run's record, neither stopped, gone nor being stopped.
func (c *Core) ActiveToken(data Record, token string) bool {
	return data != nil && jsonvalue.Eq(data.Value("token"), token) && !data.Truthy("stopped_at") &&
		!data.Truthy("gone_at") && !c.Stopping(data)
}

func listOf(value any) []any {
	items, _ := jsonvalue.List(value)
	return items
}

func intOf(value any) int64 {
	if !jsonvalue.Truthy(value) {
		return 0
	}
	if integer, ok := jsonvalue.Int(value); ok {
		return integer
	}
	number, _ := jsonvalue.Float(value)
	return int64(number)
}

func floatOf(value any) float64 {
	number, _ := jsonvalue.Float(value)
	return number
}

// RespawnDelay is --respawn SECONDS after a run that lasted FAST_S, else doubling per fast exit in a row up to the
// cap.
func (c *Core) RespawnDelay(data Record, fast bool) float64 {
	base := floatOf(data.Value("respawn"))
	if !fast {
		return base
	}
	exits := data.Value("fast_exits")
	if !jsonvalue.Truthy(exits) {
		exits = int64(1)
	}
	return math.Min(math.Max(Knob("BACKOFF_MAX_S"), base), base*math.Pow(2, float64(max(0, intOf(exits)-1))))
}

// BackoffCap is the longest respawn delay of data.
func (c *Core) BackoffCap(data Record) float64 {
	return math.Max(Knob("BACKOFF_MAX_S"), floatOf(data.Value("respawn")))
}

// RecordExit counts this exit into data (fast exits, health, down_at, the next run); with respawn and a --respawn
// record not interrupted it runs again, after the backoff delay (backoff) or the fixed --respawn.
func (c *Core) RecordExit(data Record, code int, now float64, interrupted, respawn, backoff bool) Exit {
	runStart := now
	if data.Truthy("run_started_at") {
		runStart = floatOf(data.Value("run_started_at"))
	}
	fast := now-runStart < Knob("FAST_S")
	if fast {
		data.Set("fast_exits", intOf(data.Value("fast_exits"))+1)
	} else {
		data.Set("fast_exits", int64(0))
	}
	data.Set("exits", intOf(data.Value("exits"))+1)
	data.Set("exit", jsonvalue.NewObject("code", int64(code), "at", now))
	was := "up" // a record from before health was kept
	if data.Truthy("health") {
		was = jsonvalue.Str(data.Value("health"))
	}
	if was == "down" && !fast {
		was = "up" // it ran a while, even if its --ready line was not seen again: this exit is news
	}
	health := "down"
	if interrupted {
		health = "interrupted"
	}
	data.Set("health", health)
	if health != was {
		data.Set("down_at", now)
	}
	again := respawn && data.Truthy("respawn") && !interrupted
	delay := 0.0
	if again {
		if backoff {
			delay = c.RespawnDelay(data, fast)
		} else {
			delay = floatOf(data.Value("respawn"))
		}
		data.Set("run_started_at", now+delay)
		if backoff {
			data.Set("next_run_at", now+delay)
			data.Set("delay", delay)
		}
	}
	return Exit{Was: was, Again: again, Delay: delay, Fast: fast}
}

// SetStopping marks the service as being stopped, or clears the mark; with a token, only on that run's record.
func (c *Core) SetStopping(name string, on bool, token any) (Record, error) {
	var data Record
	err := c.Store.Locked(func() error {
		current := c.Store.Read(name)
		if current == nil || (token != nil && !jsonvalue.Eq(current.Value("token"), token)) {
			return nil
		}
		if on {
			current.Set("stopping_at", Now())
		} else {
			current.Pop("stopping_at")
		}
		data = current
		return c.Store.Write(name, current)
	})
	return data, err
}

// MarkStopped keeps the stopped record (its launch specification) of this run, unless a newer start replaced it.
func (c *Core) MarkStopped(name string, data Record) error {
	return c.Store.Locked(func() error {
		current := c.Store.Read(name)
		if current == nil || jsonvalue.Eq(current.Value("token"), data.Value("token")) {
			if current == nil {
				current = data
			}
			return c.Store.Write(name, StoppedRecord(current))
		}
		return nil
	})
}

// MarkUp records the service up when accept takes its record and it is not up already: its health before (nil for
// none) and the record, else ok false.
func (c *Core) MarkUp(name string, accept func(Record) bool) (was any, data Record, ok bool) {
	c.Store.Locked(func() error {
		current := c.Store.Read(name)
		if current == nil || !accept(current) || current.Value("health") == "up" {
			return nil
		}
		was, data, ok = current.Value("health"), current, true
		current.Set("health", "up")
		current.Set("up_at", Now())
		return c.Store.Write(name, current)
	})
	return was, data, ok
}

// Header is what the runner prints before each run of the command.
func (c *Core) Header(data Record, run int64, at float64, stop, restart string) []string {
	var policy string
	if data.Truthy("respawn") {
		policy = fmt.Sprintf("respawns %s s after each exit (doubling up to %s s while it exits within %s s); a "+
			"Ctrl-C by hand ends it", jsonvalue.FormatG(floatOf(data.Value("respawn"))), jsonvalue.FormatG(c.BackoffCap(data)),
			jsonvalue.FormatG(Knob("FAST_S")))
	} else {
		policy = fmt.Sprintf("runs once, no respawn (start it again: %s)", restart)
	}
	cwd := jsonvalue.Str(data.Value("cwd"))
	if !data.Truthy("cwd") {
		cwd, _ = os.Getwd()
	}
	var words []string
	for _, word := range listOf(data.Value("command")) {
		words = append(words, jsonvalue.Str(word))
	}
	return []string{fmt.Sprintf("started %s (run %d) in %s", Clock(at), run, cwd),
		"command: " + shared.Join(words), "restart policy: " + policy, "stop: " + stop}
}

// Via is what hints append for a service started with --machine.
func (c *Core) Via(data Record) string {
	if data.Truthy("machine") {
		return " --machine " + jsonvalue.Str(data.Value("machine"))
	}
	return ""
}

// Its pane, through the provider ------------------------------------------------------------------------------

// Label is the service's pane label.
func Label(name string) string { return "svc-" + name }

// IDsOf is the pane's recorded IDs (the provider's keys, Herdr's pane_pid; a Herdr record from before the generic
// runner keeps its shell as pane_shell [pid, start]).
func (c *Core) IDsOf(data Record) provider.IDs {
	ids := jsonvalue.NewObject()
	for _, key := range c.Provider.IDKeys() {
		if data.Truthy(key) {
			ids.Set(key, data.Value(key))
		}
	}
	pid := data.Value("pane_pid")
	if pid == nil {
		if shell, ok := jsonvalue.List(data.Value("pane_shell")); ok && len(shell) > 0 {
			if _, isInt := jsonvalue.Int(shell[0]); isInt {
				pid = shell[0]
			}
		}
	}
	if pid != nil {
		ids.Set("pane_pid", pid)
	}
	return ids
}

// WhereNow is where the recorded pane is now (nil once it is gone or no longer the service's). A pane the provider
// found at new IDs is recorded there, while the record is still this run's; data follows.
func (c *Core) WhereNow(name string, data Record) (provider.IDs, error) {
	if !data.Truthy(c.paneKey) {
		return nil, nil
	}
	found, err := c.Provider.Locate(c.IDsOf(data), Label(name))
	if err != nil || found == nil {
		return nil, err
	}
	holds, err := c.legacyShellHolds(data, jsonvalue.Str(found.Value(c.paneKey)))
	if err != nil || !holds {
		return nil, err
	}
	var moved []any
	for _, key := range c.Provider.IDKeys() {
		if found.Truthy(key) && !jsonvalue.Eq(found.Value(key), data.Value(key)) {
			moved = append(moved, key, found.Value(key))
		}
	}
	if len(moved) > 0 {
		err := c.Store.Locked(func() error {
			current := c.Store.Read(name)
			if current != nil && jsonvalue.Eq(current.Value("token"), data.Value("token")) {
				apply(current, moved...)
				return c.Store.Write(name, current)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		apply(data, moved...)
	}
	return found, nil
}

// legacyShellHolds is whether a pane an older herdr-service started is still the service's: its shell the one
// recorded, by PID and start time; a record without it is the provider's to judge.
func (c *Core) legacyShellHolds(data Record, pane string) (bool, error) {
	shell, ok := jsonvalue.List(data.Value("pane_shell"))
	if !ok || len(shell) != 2 {
		return true, nil
	}
	pid, ok := jsonvalue.Int(shell[0])
	if !ok {
		return true, nil
	}
	ps := exec.Command("ps", "-p", fmt.Sprint(pid), "-o", "lstart=")
	ps.Env = append(os.Environ(), "LC_ALL=C", "TZ=UTC")
	out, err := runTimed(ps, 5*time.Second)
	if err != nil && !isExit(err) {
		return false, fail("cannot verify shell identity for %s: %s", pane, errorText(err))
	}
	started := strings.TrimSpace(out)
	if _, parsed := shared.ParseLstart(started); err != nil || !parsed {
		alive, aliveErr := c.Provider.PaneAlive(pane)
		if aliveErr != nil {
			return false, aliveErr
		}
		if !alive {
			return false, nil
		}
		return false, fail("cannot verify shell identity for %s; inspect it before retrying", pane)
	}
	return jsonvalue.Eq(started, shell[1]), nil
}

func isExit(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit)
}

func errorText(err error) string {
	if errors.Is(err, errTimeout) {
		return err.Error()
	}
	return shared.OSErrorText(err)
}

var errTimeout = errors.New("timed out")

// runTimed runs command for its stdout, killed after limit.
func runTimed(command *exec.Cmd, limit time.Duration) (string, error) {
	var out strings.Builder
	command.Stdout = &out
	if err := command.Start(); err != nil {
		return "", err
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	select {
	case err := <-done:
		return out.String(), err
	case <-time.After(limit):
		command.Process.Kill()
		<-done
		return "", fmt.Errorf("Command %s timed out after %s seconds: %w", jsonvalue.Repr(command.Args),
			jsonvalue.FloatRepr(limit.Seconds()), errTimeout)
	}
}

// Tail is the pane's last non-blank output lines; empty when it cannot be read.
func (c *Core) Tail(pane string, lines int) string {
	text, err := c.TailStrict(pane, lines)
	if err != nil {
		return ""
	}
	return text
}

// TailStrict is Tail, the provider's error when the pane cannot be read.
func (c *Core) TailStrict(pane string, lines int) (string, error) {
	if pane == "" {
		return "", nil
	}
	text, err := c.Provider.Capture(pane, lines)
	if err != nil {
		return "", err
	}
	var kept []string
	for _, line := range shared.SplitLines(text) {
		if pyStrip(line) != "" {
			kept = append(kept, strings.TrimRightFunc(line, isPySpace))
		}
	}
	if len(kept) > lines {
		kept = kept[len(kept)-lines:]
	}
	return strings.Join(kept, "\n"), nil
}

// Busy is whether the runner (and so the service, or its respawn wait) holds the pane: the record first, the
// provider only without a recorded runner.
func (c *Core) Busy(pane string, data Record) (bool, error) {
	if data.Truthy("shell_pid") || data.Truthy("stopped_at") || data.Truthy("gone_at") {
		return false, nil
	}
	if data.Truthy("runner_pid") {
		return RunnerAlive(data), nil
	}
	return c.Provider.PaneBusy(pane)
}

// StateOf is this record's state from its own pane, and whether the pane is open. A knob that is not a number (Knob's
// *Error panic, a ServiceError the Python's state_of raises) is its error, as the provider's are.
func (c *Core) StateOf(name string, data Record) (state string, open bool, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			failure, ok := recovered.(*Error)
			if !ok {
				panic(recovered)
			}
			state, open, err = "", false, failure
		}
	}()
	if data.Truthy("stopped_at") {
		return "stopped", false, nil
	}
	found, err := c.WhereNow(name, data)
	if err != nil {
		return "", false, err
	}
	if found == nil {
		if gone := GoneState(data); gone != "gone" {
			return gone, false, nil
		}
		if RunnerAlive(data) {
			return fmt.Sprintf("%s (%s no longer finds %s %s; runner pid %s still runs)", Detached,
				c.Provider.Label(), c.Provider.PaneNoun(), jsonvalue.Str(data.Value(c.paneKey)),
				jsonvalue.Str(data.Value("runner_pid"))), false, nil
		}
		return "gone", false, nil
	}
	if c.Stopping(data) {
		return "stopping", true, nil
	}
	busy, err := c.Busy(jsonvalue.Str(found.Value(c.paneKey)), data)
	if err != nil {
		return "", false, err
	}
	if busy {
		return BusyState(data, true), true, nil
	}
	return IdleState(data), true, nil
}

func optionalText(value any) *string {
	if text, ok := value.(string); ok && text != "" {
		return &text
	}
	if value != nil && jsonvalue.Truthy(value) {
		text := jsonvalue.Str(value)
		return &text
	}
	return nil
}

// readCommand is the command that reads the service's pane, for a refusal.
func (c *Core) readCommand(data Record) string {
	keys := c.Provider.IDKeys()
	pane := provider.Pane{PaneID: jsonvalue.Str(data.Value(c.paneKey))}
	if len(keys) > 2 {
		if window := optionalText(data.Value(keys[1])); window != nil {
			pane.WindowID = *window
		}
	}
	if workspace := optionalText(data.Value(c.workspaceKey)); workspace != nil {
		pane.WorkspaceID = *workspace
	}
	workspace := ""
	if data.Truthy(c.workspaceKey) {
		workspace = jsonvalue.Str(data.Value(c.workspaceKey))
	}
	_, read := c.Provider.ReadHint(pane, workspace)
	return read
}

// --machine ------------------------------------------------------------------------------------------------------

var endpoints = regexp.MustCompile(`\(endpoints: (.*)\)$`)

// machineRoute is --machine LABEL: the SSH target of the provider's saved machine and the variables the remote
// command runs with.
func (c *Core) machineRoute(label string) (string, []string, error) {
	listing := c.Provider.ListHosts(30, nil)
	kind, ok := shared.HostKinds[c.Provider.Name()]
	if !ok {
		kind = "saved machine"
	}
	if listing.Status != "listed" {
		if listing.Error != nil && *listing.Error != "" {
			return "", nil, fail("%s", *listing.Error)
		}
		return "", nil, fail("cannot list the saved %ss (%s)", kind, listing.Command)
	}
	var host *shared.Host
	for index := range listing.Hosts {
		candidate := &listing.Hosts[index]
		if candidate.Name == label || (candidate.ID != nil && *candidate.ID == label) {
			host = candidate
			break
		}
	}
	if host == nil {
		for index := range listing.Hosts {
			if strings.EqualFold(listing.Hosts[index].Name, label) &&
				strings.ToLower(listing.Hosts[index].Name) == strings.ToLower(label) {
				host = &listing.Hosts[index]
				break
			}
		}
	}
	if host == nil {
		if hint, ok := hostHints[c.Provider.Name()]; ok {
			return "", nil, fail(hint, jsonvalue.Quote(label), label)
		}
		return "", nil, fail("no saved machine %s (%s)", jsonvalue.Quote(label), listing.Command)
	}
	if !host.Enabled {
		return "", nil, fail("the %s %s is disabled (%s; enabling it is the user's)", kind, host.Name, listing.Command)
	}
	if host.SSHTarget == nil || *host.SSHTarget == "" {
		unusable := ""
		if host.Unusable != nil {
			unusable = *host.Unusable
		}
		var detail string
		if match := endpoints.FindStringSubmatch(unusable); match != nil {
			detail = fmt.Sprintf("has no usable ssh:// endpoint (%s)", match[1])
		} else {
			why := unusable
			if why == "" {
				why = "no SSH target"
			}
			detail = fmt.Sprintf("is not usable (%s)", why)
		}
		return "", nil, fail("the %s %s %s: %s --machine runs over SSH", kind, host.Name, detail, c.Prog)
	}
	// The loomux names only (v0.2.0, #310's compatibility release, reads them too), which win over a LOOMUX_* the
	// machine's login shell exports.
	var env []string
	if c.Entry.RemoteBackend {
		env = append(env, shared.EnvPrefix+"BACKEND="+c.Provider.Name())
	}
	env = append(env, shared.EnvPrefix+"SERVICE_MACHINE="+host.Name)
	return *host.SSHTarget, env, nil
}

// onMachine runs this command on machine label's own loomux-service over SSH.
func (c *Core) onMachine(label string, argv []string) (int, error) {
	target, env, err := c.machineRoute(label)
	if err != nil {
		return 0, err
	}
	lane, inLane := shared.LaneCaller(nil)
	remote := append(append(append([]string{"env"}, env...), c.Prog), RemoteArgs(argv, lane, inLane)...)
	run := c.SSH
	if run == nil {
		run = shared.SSHRun
	}
	result, err := run(target, remote, shared.SSHCall{Label: label, Login: true, Held: true})
	if err != nil {
		return 0, fail("%s", err.Error())
	}
	return result.Code, nil
}

// Restart and stop -------------------------------------------------------------------------------------------------

// Restart restarts a recorded service under its operation lock: stopped when it runs, then started again where
// restartTarget says, for the caller's lane, else given, else the recorded one.
func (c *Core) Restart(name string, workspace *string, given Record) (int, error) {
	var code int
	err := c.Store.Operation(name, func() error {
		data := c.Store.Read(name)
		if data == nil {
			return fail("%s was not started by %s; start it with %s start", name, c.Prog, c.Prog)
		}
		spec := LaunchSpecOf(data)
		var pinned *string
		if spec.Truthy(c.workspaceKey) {
			text := jsonvalue.Str(spec.Value(c.workspaceKey))
			pinned = &text
		}
		target, err := c.restartTarget(name, workspace, pinned, spec.Truthy("workspace_override"))
		if err != nil {
			return err
		}
		found, err := c.WhereNow(name, data)
		if err != nil {
			return err
		}
		if (found != nil || RunnerAlive(data)) && c.stopOne(name) != 0 {
			return fail("%s did not stop, so it was not restarted", name)
		}
		args := LaunchArgs{Name: name, Cwd: jsonvalue.Str(spec.Value("cwd")), Ready: optionalText(spec.Value("ready")),
			TimeoutS: spec.Value("timeout_s"), Respawn: spec.Value("respawn"),
			Command: jsonvalue.Strings(spec.Value("command")), Lane: given}
		if !jsonvalue.Truthy(args.TimeoutS) {
			args.TimeoutS = int64(60)
		}
		if args.Lane == nil {
			args.Lane = spec.Object("lane")
		}
		if target != nil {
			args.Workspace = &target[0]
		}
		code, err = c.launch(args)
		return err
	})
	return code, err
}

// Stop stops each service under its operation lock; one that cannot be is said on stdout and the rest go on.
func (c *Core) Stop(names []string) int {
	failed := 0
	for _, name := range names {
		err := c.Store.Operation(name, func() error {
			failed |= c.stopOne(name)
			return nil
		})
		if err != nil {
			c.say("%s", err.Error())
			failed = 1
		}
	}
	return failed
}

// Starting -------------------------------------------------------------------------------------------------------

// LaunchArgs is one start: the name, the directory, --ready, --timeout-s (an int 60 by default, as argparse leaves
// a default, else a float), --respawn (nil or a float), the workspace, the command and the lane given.
type LaunchArgs struct {
	Name      string
	Cwd       string
	Ready     *string
	TimeoutS  any
	Respawn   any
	Workspace *string
	Command   []string
	Lane      Record
}

// checkLaunch checks a start's --ready (a valid regex) and --cwd (a directory) before anything is created: the
// resolved cwd.
func checkLaunch(ready *string, cwd string) (string, error) {
	if ready != nil && *ready != "" {
		if _, err := CompileReady(*ready); err != nil {
			return "", fail("--ready %s is not a valid regex: %s", jsonvalue.Quote(*ready), err.Error())
		}
	}
	path := resolvePath(cwd)
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		return "", fail("--cwd %s is not a directory", path)
	}
	return path, nil
}

// resolvePath is Path(cwd).expanduser().resolve().
func resolvePath(cwd string) string {
	if cwd == "~" || strings.HasPrefix(cwd, "~/") {
		cwd = shared.Home() + cwd[1:]
	}
	if !filepath.IsAbs(cwd) {
		here, _ := os.Getwd()
		cwd = filepath.Join(here, cwd)
	}
	return resolveExisting(filepath.Clean(cwd))
}

// resolveExisting resolves the symlinks of path as far as it exists (resolve(strict=False)): a missing tail keeps
// its names under its resolved parent.
func resolveExisting(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	parent, base := filepath.Split(path)
	parent = filepath.Clean(parent)
	if parent == path {
		return path
	}
	return filepath.Join(resolveExisting(parent), base)
}

func (c *Core) findWorkspace(target string) (string, *string, error) {
	rows, err := c.Provider.Workspaces()
	if err != nil {
		return "", nil, err
	}
	for _, row := range rows {
		if row.ID != "" && row.ID == target {
			if row.Label != "" {
				label := row.Label
				return row.ID, &label, nil
			}
			return row.ID, nil, nil
		}
	}
	for _, row := range rows {
		if row.ID != "" && row.Label != "" && row.Label == target {
			label := row.Label
			return row.ID, &label, nil
		}
	}
	return "", nil, nil
}

// restartTarget is where a restart opens the service: the --workspace given, else the one it was pinned to, as (ID,
// label); nil for the default workspace. One that no longer exists is an error, before anything is stopped.
func (c *Core) restartTarget(name string, workspace, pinned *string, override bool) ([]string, error) {
	isDefault := workspace != nil && *workspace == DefaultWorkspace
	var target *string
	switch {
	case workspace != nil && !isDefault:
		target = workspace
	case override && !isDefault:
		target = pinned
	default:
		return nil, nil
	}
	found := ""
	var label *string
	if target != nil && *target != "" {
		var err error
		if found, label, err = c.findWorkspace(*target); err != nil {
			return nil, err
		}
	}
	if found == "" {
		shown := "None"
		if target != nil {
			shown = jsonvalue.Quote(*target)
		}
		return nil, fail("%s: %s %s no longer exists; pass --workspace with a current %s ID or label", name,
			c.workspaceNoun, shown, c.workspaceNoun)
	}
	labelText := ""
	if label != nil {
		labelText = *label
	}
	return []string{found, labelText}, nil
}

// RunnerArgv is what the pane runs: the entry's runner, `run NAME --token T -- COMMAND`.
func (c *Core) RunnerArgv(name, token string, command []string) []string {
	argv := append(append([]string{}, c.Entry.Runner...), "run", name, "--token", token, "--")
	return append(argv, command...)
}

// RunnerEnv is the runner's environment: the provider's CLI, where the records are, and the knobs set.
func (c *Core) RunnerEnv() ([]provider.KV, error) {
	env, err := c.Provider.ChildEnv()
	if err != nil {
		return nil, err
	}
	if state := os.Getenv("XDG_STATE_HOME"); state != "" {
		env = setKV(env, "XDG_STATE_HOME", state)
	}
	for _, name := range KnobsSet() {
		env = setKV(env, "LOOMUX_SERVICE_"+name, jsonvalue.FormatG(Knob(name)))
	}
	return env, nil
}

func setKV(env []provider.KV, key, value string) []provider.KV {
	for index := range env {
		if env[index].Key == key {
			env[index].Value = value
			return env
		}
	}
	return append(env, provider.KV{Key: key, Value: value})
}

// Start starts a service under its operation lock.
func (c *Core) Start(args LaunchArgs) (int, error) {
	var code int
	err := c.Store.Operation(args.Name, func() (err error) {
		code, err = c.launch(args)
		return err
	})
	return code, err
}

func token() string {
	var buffer [4]byte
	if _, err := rand.Read(buffer[:]); err != nil {
		panic(err)
	}
	return fmt.Sprintf("%x", buffer)
}

// launch starts the service (under its operation lock): the record first, then its pane, then the wait for its
// runner.
func (c *Core) launch(args LaunchArgs) (int, error) {
	name, prog, noun := args.Name, c.Prog, c.Provider.PaneNoun()
	lane := shared.ServiceLane(args.Lane, nil)
	cwd, err := checkLaunch(args.Ready, args.Cwd)
	if err != nil {
		return 0, err
	}
	var explicit *string
	if args.Workspace != nil && *args.Workspace != DefaultWorkspace && *args.Workspace != "" {
		explicit = args.Workspace
	}
	runToken := token()
	label := Label(name)
	var data Record
	err = c.Store.Lock("." + c.workspaceNoun + ".lock")(func() error {
		old := c.Store.Read(name)
		if old != nil {
			state, open, err := c.StateOf(name, old)
			if err != nil {
				return err
			}
			if open || RunnerAlive(old) {
				detail := state
				if !open {
					detail = fmt.Sprintf("runner pid %s still alive", jsonvalue.Str(old.Value("runner_pid")))
				}
				return fail("%s already has %s %s (%s); restart it: %s restart %s%s, or stop it: %s stop %s%s", name,
					noun, jsonvalue.Str(old.Value(c.paneKey)), detail, prog, name, c.viaMachine, prog, name, c.viaMachine)
			}
		}
		var workspace any
		var workspaceLabel any
		if explicit != nil {
			id, label, err := c.findWorkspace(*explicit)
			if err != nil {
				return err
			}
			if id == "" {
				workspace, workspaceLabel = *explicit, nil
			} else {
				workspace = id
				if label != nil {
					workspaceLabel = *label
				}
			}
		} else {
			id, _, err := c.findWorkspace(DefaultWorkspace)
			if err != nil {
				return err
			}
			if id != "" {
				workspace = id
			}
			workspaceLabel = DefaultWorkspace
		}
		panes, err := c.Provider.ListPanes(nil)
		if err != nil {
			return err
		}
		for _, pane := range panes {
			if pane.LabelIs(label) {
				where := pane.WorkspaceID
				if where == "" && workspace != nil {
					where = jsonvalue.Str(workspace)
				}
				what, read := c.Provider.ReadHint(pane, where)
				return fail("%s is labeled %s but %s has no record of it (left over or started by hand); read it (%s) "+
					"and close it yourself, then start again", what, label, prog, read)
			}
		}
		now := Now()
		data = jsonvalue.NewObject("backend", c.Provider.Name())
		keys := c.Provider.IDKeys()
		for _, key := range keys[:len(keys)-1] {
			data.Set(key, nil)
		}
		var ready any
		if args.Ready != nil {
			ready = *args.Ready
		}
		data.Set(c.workspaceKey, workspace)
		data.Set("session_label", workspaceLabel)
		apply2(data, "cwd", cwd, "command", anyStrings(args.Command), "ready", ready, "timeout_s", args.TimeoutS,
			"respawn", args.Respawn, "token", runToken, "started_at", now, "run_started_at", now, "health", "starting")
		if explicit != nil {
			data.Set("workspace_override", true)
		}
		if lane != nil {
			data.Set("lane", lane)
		}
		if old != nil {
			previous := LaunchSpecOf(old)
			retry := jsonvalue.NewObject()
			for _, key := range launchSpec {
				if key != "token" && previous.Has(key) {
					retry.Set(key, previous.Value(key))
				}
			}
			data.Set("retry_spec", retry)
		}
		if c.machine != "" {
			data.Set("machine", c.machine)
		} else {
			data.Set("machine", nil)
		}
		if err := c.Store.Locked(func() error { return c.Store.WriteNew(name, data) }); err != nil {
			return err
		}
		argv := c.RunnerArgv(name, runToken, args.Command)
		env, err := c.RunnerEnv()
		var ids provider.IDs
		if err == nil {
			if workspace == nil {
				ids, err = c.Provider.OpenWorkspace(DefaultWorkspace, label, cwd, argv, env)
			} else {
				ids, err = c.Provider.OpenPane(jsonvalue.Str(workspace), label, cwd, argv, env)
				if code, _ := provider.CodeOf(err); err != nil && explicit == nil && code == provider.WorkspaceGone {
					ids, err = c.Provider.OpenWorkspace(DefaultWorkspace, label, cwd, argv, env)
				}
			}
		}
		if err != nil {
			c.Store.Locked(func() error {
				current := c.Store.Read(name)
				if current != nil && jsonvalue.Eq(current.Value("token"), runToken) {
					if old != nil {
						return c.Store.Write(name, old)
					}
					os.Remove(c.Store.Path(name))
				}
				return nil
			})
			return err
		}
		var changes []any
		for _, key := range ids.Keys() {
			if ids.Truthy(key) {
				changes = append(changes, key, ids.Value(key))
			}
		}
		if _, err := c.Store.Update(name, runToken, changes...); err != nil {
			return err
		}
		for _, key := range ids.Keys() {
			data.Set(key, ids.Value(key))
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	where := fmt.Sprintf("%s: %s; stop with: %s stop %s%s", name, c.placement(data), prog, name, c.viaMachine)
	if err := c.waitStarted(name, runToken, args, where); err != nil {
		return 0, err
	}
	c.Store.Locked(func() error { // started: its own spec is the one to start again
		current := c.Store.Read(name)
		if current != nil && jsonvalue.Eq(current.Value("token"), runToken) && current.Has("retry_spec") {
			current.Pop("retry_spec")
			return c.Store.Write(name, current)
		}
		return nil
	})
	respawn := ""
	if jsonvalue.Truthy(args.Respawn) {
		respawn = fmt.Sprintf("; respawns %s s after each exit", jsonvalue.FormatG(floatOf(args.Respawn)))
	}
	c.say("started %s%s", where, respawn)
	return 0, nil
}

func apply2(data Record, pairs ...any) {
	for index := 0; index+1 < len(pairs); index += 2 {
		data.Set(pairs[index].(string), pairs[index+1])
	}
}

func anyStrings(values []string) []any {
	out := make([]any, len(values))
	for index, value := range values {
		out[index] = value
	}
	return out
}

// placement is where the service's pane is, in words.
func (c *Core) placement(data Record) string {
	keys := c.Provider.IDKeys()
	parts := []string{fmt.Sprintf("%s %s", c.workspaceNoun, jsonvalue.Str(data.Value(c.workspaceKey)))}
	if len(keys) > 2 {
		parts = append(parts, fmt.Sprintf("%s %s", c.Provider.Place(), jsonvalue.Str(data.Value(keys[1]))))
	}
	parts = append(parts, fmt.Sprintf("%s %s", c.Provider.PaneNoun(), jsonvalue.Str(data.Value(c.paneKey))))
	return strings.Join(parts, ", ")
}

// waitStarted waits, with --ready, until the runner marks it up; without, until the runner begins. Exits and a closed
// pane end the wait at once.
func (c *Core) waitStarted(name, runToken string, args LaunchArgs, where string) error {
	timeout := floatOf(args.TimeoutS)
	ready := args.Ready != nil && *args.Ready != ""
	limit := args.TimeoutS
	if !ready && timeout > StartS {
		limit = StartS
	}
	limitS := floatOf(limit)
	deadline := time.Now().Add(time.Duration(limitS * float64(time.Second)))
	var nextCheck time.Time
	wait := c.watchRecord(name)
	defer wait.drop()
	for {
		data := c.Store.Read(name)
		if data == nil || !jsonvalue.Eq(data.Value("token"), runToken) {
			return fail("%s: its record was replaced or removed while it started", name)
		}
		pane := ""
		if data.Truthy(c.paneKey) {
			pane = jsonvalue.Str(data.Value(c.paneKey))
		}
		if ready && data.Value("health") == "up" {
			return nil
		}
		if !ready && data.Truthy("runner_pid") {
			return nil
		}
		if data.Truthy("exits") {
			var code any
			if last := data.Object("exit"); last != nil {
				code = last.Value("code")
			}
			return fail("%s exited before it was ready (exit code %s). %s\n%s", name, jsonvalue.Str(code), where,
				c.Tail(pane, 15))
		}
		now := time.Now()
		if !now.Before(nextCheck) {
			found, err := c.WhereNow(name, data)
			if err != nil {
				return err
			}
			if found == nil {
				return fail("%s: its %s closed before it was ready. %s", name, c.Provider.Place(), where)
			}
			nextCheck = now.Add(time.Second)
		}
		if !now.Before(deadline) {
			if !ready {
				return fail("%s: its runner did not begin within %s s. %s\n%s", name, jsonvalue.FormatG(limitS), where,
					c.Tail(pane, 15))
			}
			state := "it is not running"
			if found, _ := c.WhereNow(name, data); found != nil {
				if busy, _ := c.Busy(pane, data); busy {
					state = "it is still running"
				}
			}
			return fail("%s not ready after %s s; %s. %s\n%s", name, jsonvalue.FormatG(limitS), state, where,
				c.Tail(pane, 15))
		}
		wait.next(min(time.Until(deadline), time.Until(nextCheck)))
	}
}

// Stopping -------------------------------------------------------------------------------------------------------

// requireOwn is the record, while it is still this run's.
func (c *Core) requireOwn(name string, runToken any) (Record, error) {
	data := c.Store.Read(name)
	if data == nil {
		data = jsonvalue.NewObject()
	}
	if !jsonvalue.Eq(data.Value("token"), runToken) {
		return nil, fail("its record changed during stop (a newer start?); run %s list", c.Prog)
	}
	return data, nil
}

// waitUntilIdle is true once the runner ended within LOOMUX_SERVICE_STOP_S (the record first; a provider probe only
// when no runner_pid was ever recorded).
func (c *Core) waitUntilIdle(name string, runToken any) (bool, error) {
	deadline := time.Now().Add(time.Duration(Knob("STOP_S") * float64(time.Second)))
	var nextProbe time.Time
	wait := c.watchRecord(name)
	defer wait.drop()
	for {
		data, err := c.requireOwn(name, runToken)
		if err != nil {
			return false, err
		}
		if data.Truthy("stopped_at") || data.Truthy("gone_at") || data.Truthy("shell_pid") {
			return true, nil
		}
		probing := false
		if !RunnerAlive(data) {
			if data.Truthy("runner_pid") {
				return true, nil
			}
			if now := time.Now(); !now.Before(nextProbe) {
				found, err := c.WhereNow(name, data)
				if err != nil {
					return false, err
				}
				if found == nil {
					return true, nil
				}
				busy, err := c.Provider.PaneBusy(jsonvalue.Str(found.Value(c.paneKey)))
				if err != nil {
					return false, err
				}
				if !busy {
					return true, nil
				}
				nextProbe = now.Add(time.Second)
			}
			probing = true
		}
		left := time.Until(deadline)
		if left <= 0 {
			return false, nil
		}
		if probing { // the pane, not the record, tells: look again by the next probe
			left = min(left, time.Until(nextProbe))
		}
		wait.next(left)
	}
}

// stopOne stops one service (under its operation lock): 0 when it is stopped, 1 when not (said on stdout).
func (c *Core) stopOne(name string) int {
	noun := c.Provider.PaneNoun()
	data := c.Store.Read(name) // the record first, before any provider call
	if data == nil {
		c.say("%s: not started by %s", name, c.Prog)
		return 1
	}
	pane := ""
	if data.Truthy(c.paneKey) {
		pane = jsonvalue.Str(data.Value(c.paneKey))
	}
	alive := RunnerAlive(data)
	closed := ""
	if pane != "" {
		closed = fmt.Sprintf(", %s %s closed", noun, pane)
	}
	if data.Truthy("stopped_at") && pane == "" && !alive {
		c.say("%s: already stopped", name)
		return 0
	}
	if data.Truthy("gone_at") && !alive {
		c.MarkStopped(name, data)
		c.say("%s: stopped%s", name, closed)
		return 0
	}
	alreadyIdle := data.Truthy("shell_pid") || (data.Truthy("stopped_at") && !alive) ||
		(data.Truthy("runner_pid") && !alive)
	if !alreadyIdle {
		marked, err := c.SetStopping(name, true, nil) // marked first, so the runner stays quiet about this stop
		if err != nil || marked == nil {
			c.say("%s: not started by %s", name, c.Prog)
			return 1
		}
		data = marked
	}
	runToken := data.Value("token")
	clear := func() {
		if !alreadyIdle {
			c.SetStopping(name, false, runToken)
		}
	}
	failed := func(err error) int {
		clear()
		c.say("%s: %s; record kept", name, err.Error())
		return 1
	}
	found, err := c.WhereNow(name, data)
	if err != nil {
		return failed(err)
	}
	if found != nil {
		pane = jsonvalue.Str(found.Value(c.paneKey))
		closed = fmt.Sprintf(", %s %s closed", noun, pane)
		if !alreadyIdle {
			busy, err := c.Busy(pane, data)
			if err != nil {
				return failed(err)
			}
			if busy {
				if _, err := c.requireOwn(name, runToken); err != nil {
					return failed(err)
				}
				if err := c.Provider.SendKeys(pane, "ctrl+c"); err != nil {
					return failed(err)
				}
				idle, err := c.waitUntilIdle(name, runToken)
				if err != nil {
					return failed(err)
				}
				if !idle {
					c.SetStopping(name, false, runToken)
					c.say("%s: still running in %s after Ctrl-C; inspect it (%s)", name, pane, c.readCommand(data))
					return 1
				}
				// Where the wait found it last (WhereNow records a move): closed there.
				own, err := c.requireOwn(name, runToken)
				if err != nil {
					return failed(err)
				}
				if own.Truthy(c.paneKey) {
					pane = jsonvalue.Str(own.Value(c.paneKey))
				}
				closed = fmt.Sprintf(", %s %s closed", noun, pane)
			}
		}
		if _, err := c.requireOwn(name, runToken); err != nil {
			return failed(err)
		}
		c.Provider.ClosePane(pane) // its error is the check's below
		if _, err := c.requireOwn(name, runToken); err != nil {
			return failed(err)
		}
		current := c.Store.Read(name)
		if current == nil {
			current = data
		}
		still, err := c.WhereNow(name, current)
		if err != nil {
			return failed(err)
		}
		if still != nil {
			clear()
			c.say("%s: %s %s is still open", name, noun, pane)
			return 1
		}
	}
	latest := c.Store.Read(name)
	if latest == nil {
		latest = data
	}
	if RunnerAlive(latest) {
		clear()
		pid := jsonvalue.Str(latest.Value("runner_pid"))
		c.say("%s: runner pid %s is still alive and %s %s could not be verified gone; record kept (confirm/kill pid "+
			"%s if it is the runner, or remove %s)", name, pid, noun, pane, pid, c.Store.Path(name))
		return 1
	}
	c.MarkStopped(name, data) // this run's record only: a newer start's stays
	c.say("%s: stopped%s", name, closed)
	return 0
}

// The pane-state hook ----------------------------------------------------------------------------------------------

// Closed is the provider's pane-state hook: each active record of that pane whose pane is gone is recorded gone and
// told, unless a stop is under way or its exit was told already.
func (c *Core) Closed(pane, name, runToken string, tokenGiven bool) error {
	names := []string{name}
	if name == "" {
		names = c.Store.Names()
	}
	for _, each := range names {
		data := c.Store.Read(each)
		if data == nil || !jsonvalue.Eq(data.Value(c.paneKey), pane) || data.Truthy("stopped_at") ||
			data.Truthy("gone_at") {
			continue
		}
		if c.Stopping(data) || (tokenGiven && !jsonvalue.Eq(data.Value("token"), runToken)) {
			continue
		}
		found, err := c.WhereNow(each, data)
		if err != nil {
			return err
		}
		if found != nil { // still there (a stale event), or moved to new IDs
			continue
		}
		var current Record
		err = c.Store.Locked(func() error {
			latest := c.Store.Read(each)
			if latest == nil || !jsonvalue.Eq(latest.Value("token"), data.Value("token")) ||
				!jsonvalue.Eq(latest.Value(c.paneKey), pane) || latest.Truthy("gone_at") || latest.Truthy("stopped_at") ||
				c.Stopping(latest) {
				return nil
			}
			latest.Set("gone_at", Now())
			current = latest
			return c.Store.Write(each, latest)
		})
		if err != nil {
			return err
		}
		if current == nil {
			continue
		}
		// Closing an idle shell after an exit already reported is not news.
		told := current.Truthy("exit") && (!current.Truthy("respawn") || current.Value("health") == "interrupted")
		if !told {
			NewNotices(c, each).Gone(current, current.Value(c.paneKey), floatOf(current.Value("gone_at")))
		}
	}
	return nil
}

// list ---------------------------------------------------------------------------------------------------------------

// List prints each recorded service: its state, pane, command and the command to act on it.
func (c *Core) List() {
	prog, via := c.Prog, c.viaMachine
	for _, name := range c.Store.Names() {
		data := c.Store.Read(name)
		if data == nil {
			continue
		}
		state, _, err := c.StateOf(name, data)
		if err != nil {
			state = fmt.Sprintf("unknown (%s)", err.Error())
		}
		var hint string
		if strings.HasPrefix(state, Detached) { // stop keeps the record while the runner lives: end it first
			hint = fmt.Sprintf("stop: kill %s (its runner), then %s stop %s%s", jsonvalue.Str(data.Value("runner_pid")),
				prog, name, via)
		} else {
			hint = fmt.Sprintf("stop: %s stop %s%s", prog, name, via)
			if state == "stopped" {
				hint = fmt.Sprintf("restart: %s restart %s%s", prog, name, via)
			} else if !strings.HasPrefix(state, "running") && !strings.HasPrefix(state, "stopping") &&
				!strings.HasPrefix(state, "down") {
				hint = fmt.Sprintf("restart: %s restart %s%s; %s", prog, name, via, hint)
			}
		}
		pane := "-"
		if data.Truthy(c.paneKey) {
			pane = jsonvalue.Str(data.Value(c.paneKey))
		}
		c.say("%s\t%s\t%s\t%s\t%s", name, state, pane, shared.Join(jsonvalue.Strings(data.Value("command"))), hint)
	}
}
