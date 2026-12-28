package job

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/internal/cli"
	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// Core is loomux-job over one provider: an entry runs Core{Provider, Doc, RunnerArgv}.Main(argv).
type Core struct {
	Provider provider.Provider
	Doc      string
	// RunnerArgv starts the job's runner (the entry run again: `<RunnerArgv> runner <name> --token T`).
	RunnerArgv []string
	Store      *Store
	Stdout     io.Writer
	Stderr     io.Writer
	// Detach detaches a wait (nil: shared.Detach, which runs this program again in a session of its own).
	Detach func() (bool, error)
}

// New is the core over p.
func New(p provider.Provider, doc string, runnerArgv []string) *Core {
	return &Core{Provider: p, Doc: doc, RunnerArgv: runnerArgv, Store: &Store{Backend: p.Name()}, Stdout: os.Stdout,
		Stderr: os.Stderr}
}

func (c *Core) say(format string, args ...any) { fmt.Fprintf(c.Stdout, format+"\n", args...) }

// Handle is the ID of the job's terminal (Rex block, Herdr pane).
func (c *Core) Handle(data Record) string { return data.Str(c.Provider.IDKeys()[0]) }

// Locate is the job's window or tab where it is now (a moved one followed and its new IDs recorded); nil when gone.
func (c *Core) Locate(data Record) (provider.IDs, error) { return c.locate(data, false) }

// locate is Locate; held: the caller is inside Store.Locked, so a move is recorded without taking the lock again.
func (c *Core) locate(data Record, held bool) (provider.IDs, error) {
	if c.Handle(data) == "" {
		return nil, nil
	}
	found, err := c.Provider.Locate(data, LabelOf(data.Value("name")))
	if err != nil || found == nil {
		return nil, err
	}
	var moved []any
	for _, key := range c.Provider.IDKeys() {
		if !jsonvalue.Eq(found.Value(key), data.Value(key)) {
			moved = append(moved, key, found.Value(key))
		}
	}
	if len(moved) > 0 {
		if data.Truthy("token") && held {
			c.Store.UpdateHeld(data.Str("name"), data.Str("token"), moved...)
		} else if data.Truthy("token") {
			c.Store.Update(data.Str("name"), data.Str("token"), moved...)
		}
		for index := 0; index < len(moved); index += 2 {
			data.Set(moved[index].(string), moved[index+1])
		}
	}
	return found, nil
}

// Close closes the job's window or tab when open; never fails the caller.
func (c *Core) Close(data Record) { c.close(data, false) }

// close is Close; held as in locate.
func (c *Core) close(data Record, held bool) {
	found, err := c.locate(data, held)
	if err == nil && found != nil {
		c.Provider.ClosePane(found.Str(c.Provider.IDKeys()[0]))
	}
}

// liveCopy is the first of records still running (not final, its window not gone), nil for none.
func (c *Core) liveCopy(records []Record) Record {
	for _, data := range records {
		if !Final[StateOf(data, true)] && !c.WindowGone(data) {
			return data
		}
	}
	return nil
}

// closeCopies closes the open panes of records (a job's former copies): the first still open after, nil for none;
// an error when one cannot be told open or closed (the caller keeps the job, as for its own record).
func (c *Core) closeCopies(records []Record) (Record, error) {
	for _, data := range records {
		open, err := c.IsOpen(data)
		if err != nil {
			return nil, err
		}
		if !open {
			continue
		}
		c.Close(data)
		if open, err = c.IsOpen(data); err != nil {
			return nil, err
		}
		if open {
			return data, nil
		}
	}
	return nil, nil
}

// Where is the job's pane in words.
func (c *Core) Where(data Record) string { return c.Provider.Where(LabelOf(data.Value("name")), data) }

// Stray is a refusal when something labeled job-<name> is open that no record owns, in any workspace.
func (c *Core) Stray(workspace, name string) (string, error) {
	label := LabelOf(name)
	rows, err := c.Provider.ListPanes(nil)
	if err != nil {
		return "", err
	}
	for _, row := range rows {
		if row.LabelIs(label) {
			subject, reading := c.Provider.ReadHint(row, workspace)
			return fmt.Sprintf("%s is labeled %s but %s has no record of it (left over or started by hand); "+
				"read it (%s) and close it yourself, then run again", subject, label, Prog, reading), nil
		}
	}
	return "", nil
}

// IsOpen is whether the job's pane is open.
func (c *Core) IsOpen(data Record) (bool, error) { return c.isOpen(data, false) }

// isOpen is IsOpen; held as in locate.
func (c *Core) isOpen(data Record, held bool) (bool, error) {
	found, err := c.locate(data, held)
	return found != nil, err
}

// WindowGone is a job that never got a runner and whose window or tab closed.
func (c *Core) WindowGone(data Record) bool { return c.windowGone(data, false) }

// windowGone is WindowGone; held as in locate.
func (c *Core) windowGone(data Record, held bool) bool {
	if data.Truthy("runner_pid") || c.Handle(data) == "" {
		return false
	}
	open, err := c.isOpen(data, held)
	return err == nil && !open
}

func callerLane() string {
	if lane := shared.LaneVarValue("", nil); lane != "" {
		return lane
	}
	if shared.InLaneEnv(nil) {
		return shared.UnnamedLane
	}
	return ""
}

// OwnerFields is who starts a job, from the environment only: the lane, its generation and the caller's terminal.
func (c *Core) OwnerFields() []any {
	lane := callerLane()
	var fields []any
	if lane != "" {
		fields = append(fields, "owner_lane", lane)
		if generation := shared.LaneVarValue("_GENERATION", nil); generation != "" {
			fields = append(fields, "owner_generation", generation)
		}
	}
	if env := c.Provider.PaneEnv(); env != "" {
		if pane := os.Getenv(env); pane != "" {
			fields = append(fields, "owner_pane", pane)
		}
	}
	return fields
}

// OwnerOf is the owner to show and its tag: closed, pane gone, live, or "" (none recorded, or it cannot tell).
func (c *Core) OwnerOf(data Record, panes map[string]*bool) (string, string) {
	lane, pane := data.Value("owner_lane"), data.Value("owner_pane")
	label := "-"
	if jsonvalue.Truthy(lane) {
		label = jsonvalue.Str(lane)
	} else if jsonvalue.Truthy(pane) {
		label = jsonvalue.Str(pane)
	}
	if !jsonvalue.Truthy(lane) && !jsonvalue.Truthy(pane) {
		return label, ""
	}
	if jsonvalue.Truthy(lane) && !LaneLive(jsonvalue.Str(lane)) {
		return label, "closed"
	}
	if jsonvalue.Truthy(pane) {
		key := jsonvalue.Str(pane)
		if _, ok := panes[key]; !ok {
			alive, err := c.Provider.PaneAlive(key)
			if err != nil {
				panes[key] = nil
			} else {
				panes[key] = &alive
			}
		}
		if panes[key] == nil {
			return label, ""
		}
		if !*panes[key] {
			return label, "pane gone"
		}
	}
	return label, "live"
}

func tokenHex(n int) string {
	buffer := make([]byte, n)
	rand.Read(buffer)
	return hex.EncodeToString(buffer)
}

// FreeName is a name like name with no record, for a refusal to suggest.
func (c *Core) FreeName(name string) string {
	for number := 2; number < 100; number++ {
		suffix := fmt.Sprintf("-%d", number)
		candidate := strings.TrimRight(name[:min(len(name), 28-len(suffix))], "-") + suffix
		if Name.MatchString(candidate) && c.Store.ReadRecord(candidate) == nil {
			return candidate
		}
	}
	return strings.TrimRight(name[:min(len(name), 20)], "-") + "-" + tokenHex(3)
}

// Argv is the runner's command line; without command it runs the one its record holds.
func (c *Core) Argv(name, token string, command []string) []string {
	argv := append(append([]string{}, c.RunnerArgv...), "runner", name, "--token", token)
	if len(command) > 0 {
		argv = append(append(argv, "--"), command...)
	}
	return argv
}

// RunArgs are `run`'s arguments.
type RunArgs struct {
	Name, Cwd, Workspace string
	Command              []string
	KeepOpen, Notify     bool
}

// ResolvePath is Path(path).expanduser().resolve().
func ResolvePath(path string) string {
	if path == "~" || strings.HasPrefix(path, "~/") {
		path = filepath.Join(shared.Home(), strings.TrimPrefix(path, "~"))
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	return resolve(absolute)
}

func resolve(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	parent, base := filepath.Split(path)
	parent = filepath.Clean(parent)
	if parent == path {
		return path
	}
	return filepath.Join(resolve(parent), base)
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// Run starts a job in pane job-<name> and returns.
func (c *Core) Run(args RunArgs) error {
	name := args.Name
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	if args.Cwd != "" {
		cwd = ResolvePath(args.Cwd)
	}
	if !isDir(cwd) {
		return fail("--cwd %s is not a directory", cwd)
	}
	var workspace string
	if args.Workspace != "" {
		workspace, err = c.Provider.ResolveWorkspace(args.Workspace)
	} else {
		workspace, err = c.Provider.OwnWorkspace()
	}
	if err != nil {
		return err
	}
	token := tokenHex(4)
	summary := Summarize(args.Command)
	replaced := ""
	c.AutoPrune()
	var data Record
	err = c.Store.Locked(func() error {
		// every copy of the name: the job's record, then a former one hidden behind it (#310)
		var olds []Record
		if old := c.Store.ReadRecord(name); old != nil {
			olds = append(olds, old)
		}
		// every copy is checked before any pane closes, so a refused run changes nothing; this lock is held, so the
		// provider calls record a moved pane without taking it again (a second flock blocks this process)
		copies := append(olds, c.Store.Shadowed(name)...)
		opens := make([]bool, len(copies))
		for index, old := range copies {
			state := StateOf(old, true)
			if !Final[state] && !c.windowGone(old, true) {
				return fail("%s is still %s (%s); wait for it (%s wait %s) or stop it (%s stop %s)", name, state,
					c.Where(old), Prog, name, Prog, name)
			}
			if owner := OtherLiveLane(old); owner != "" {
				shown := state
				if !Final[state] {
					shown = "gone"
				}
				return fail("%s is a finished job (%s) of lane %s, which is still open: its log and result are that "+
					"lane's evidence, so this run does not replace them. Use a different name, for example %s", name,
					shown, owner, c.FreeName(name))
			}
			open, err := c.isOpen(old, true)
			if err != nil {
				return err
			}
			opens[index] = open
		}
		for index, old := range copies {
			if opens[index] {
				c.close(old, true)
				if replaced == "" {
					replaced = fmt.Sprintf(" (closed the %s of its previous run, %s)", c.Provider.Place(),
						StateOf(old, true))
				}
			}
		}
		c.Store.RemoveFiles(name)
		refusal, err := c.Stray(workspace, name)
		if err != nil {
			return err
		}
		if refusal != "" {
			return fail("%s", refusal)
		}
		command := make([]any, len(args.Command))
		for index, word := range args.Command {
			command[index] = word
		}
		data = jsonvalue.NewObject("backend", c.Provider.Name(), "name", name, "token", token, "cwd", cwd,
			"command", command, "summary", summary, "keep_open", args.KeepOpen, "notify", args.Notify,
			"created_at", Now(), "state", "starting", "log", c.Store.NewPath(name, ".log"),
			"result", c.Store.NewPath(name, ".result"))
		apply(data, c.OwnerFields()...)
		if err := c.Store.WriteNewRecord(name, data); err != nil {
			return err
		}
		log, err := OpenLog(c.Store.NewPath(name, ".log"), knob("LOG_MAX_BYTES"))
		if err != nil {
			return err
		}
		log.Close()
		return nil
	})
	if err != nil {
		return err
	}
	env, err := c.Provider.ChildEnv()
	if err == nil {
		for _, pair := range RunnerEnv() {
			env = setKV(env, pair.key, pair.value)
		}
	}
	var ids provider.IDs
	if err == nil {
		ids, err = c.Provider.OpenPane(workspace, LabelOf(name), cwd, c.Argv(name, token, nil), env)
	}
	if err != nil {
		c.Store.Locked(func() error {
			if current := c.Store.ReadRecord(name); current != nil && current.Value("token") == token {
				c.Store.RemoveFiles(name)
			}
			return nil
		})
		return err
	}
	var changes []any
	for _, key := range ids.Keys() {
		changes = append(changes, key, ids.Value(key))
	}
	updated, _ := c.Store.Update(name, token, changes...)
	if updated == nil {
		updated = data.Copy()
		apply(updated, changes...)
	}
	c.say("started job %s: %s in %s%s\nlog: %s\nresult: %s\nwait: %s wait %s (--foreground in a shell; Pi: "+
		"job_wait); status: %s status %s; stop: %s stop %s", name, summary, c.Where(updated), replaced,
		c.Store.PathOf(name, ".log"), c.Store.PathOf(name, ".result"), Prog, name, Prog, name, Prog, name)
	return nil
}

// setKV is {**env, key: value}: a key already there keeps its place.
func setKV(env []provider.KV, key, value string) []provider.KV {
	for index := range env {
		if env[index].Key == key {
			env[index].Value = value
			return env
		}
	}
	return append(env, provider.KV{Key: key, Value: value})
}

// FinishedNow is the jobs among names that finished (a missing record is gone).
func (c *Core) FinishedNow(names []string) map[string]Record {
	found := map[string]Record{}
	for _, name := range names {
		data := c.Store.ReadRecord(name)
		if data == nil {
			found[name] = jsonvalue.NewObject("state", "gone", "missing", true)
			continue
		}
		state := StateOf(data, false)
		if Final[state] || c.WindowGone(data) {
			copy := data.Copy()
			if !Final[state] {
				state = "gone"
			}
			copy.Set("state", state)
			found[name] = copy
		}
	}
	return found
}

// OutcomeText is a finished job's outcome: its result, or why it left none.
func (c *Core) OutcomeText(name string, data Record) string {
	if data.Truthy("missing") {
		return fmt.Sprintf("%s %s: its record is gone (cleaned, or replaced by a new run).", Prog, name)
	}
	result := c.Store.PathOf(name, ".result")
	_, statErr := os.Stat(result)
	if data.Value("state") != "gone" || statErr == nil {
		if text, err := os.ReadFile(result); err == nil {
			return strings.TrimRight(string(text), "\n")
		}
	}
	return fmt.Sprintf("%s %s: its %s closed or its runner died before it finished, so it left no result (state "+
		"gone). Log: %s (%s log %s); run it again if needed.\nRESULT: BLOCKED gone", Prog, name, c.Provider.Place(),
		c.Store.PathOf(name, ".log"), Prog, name)
}

func sleep(seconds float64) {
	if seconds > 0 {
		time.Sleep(time.Duration(seconds * float64(time.Second)))
	}
}

// WaitFor waits for the first of names to finish, or minutes: the outcome text.
func (c *Core) WaitFor(names []string, minutes float64) string {
	deadline := Monotonic() + minutes*60
	poll := knob("POLL_S")
	var watcher *shared.FileWatcher
	if _, err := c.Store.PrivateDir(); err == nil {
		var paths []string
		for _, name := range names {
			paths = append(paths, c.Store.PathOf(name, ".json")) // a job started before the switch: its former record
		}
		watcher = shared.NewFileWatcher(paths, os.Getenv(WaitStatPollEnv) == "1")
	}
	defer func() {
		if watcher != nil {
			watcher.Close()
		}
	}()
	for {
		found := c.FinishedNow(names)
		if len(found) > 0 {
			if len(found) < len(names) {
				sleep(min(CoalesceS, max(0, deadline-Monotonic())))
				found = c.FinishedNow(names)
			}
			var parts, rest []string
			for _, name := range names {
				if data, ok := found[name]; ok {
					parts = append(parts, c.OutcomeText(name, data))
				} else {
					rest = append(rest, name)
				}
			}
			if len(rest) > 0 {
				parts = append(parts, fmt.Sprintf("Still running: %s; wait on them: %s wait %s",
					strings.Join(rest, ", "), Prog, strings.Join(rest, " ")))
			}
			return strings.Join(parts, "\n\n")
		}
		left := deadline - Monotonic()
		if left <= 0 {
			return fmt.Sprintf("%s wait: %s still running after %s min. Inspect (%s status; %s log <name>), then "+
				"wait again (%s wait %s) or stop (%s stop <name>); never drop it.", Prog, strings.Join(names, ", "),
				jsonvalue.FormatG(minutes), Prog, Prog, Prog, strings.Join(names, " "), Prog)
		}
		if watcher != nil {
			if watcher.Next(min(left, EventBackstopS)) == shared.WatchBroken {
				watcher.Close()
				watcher = nil
			}
		} else {
			sleep(min(left, poll))
		}
	}
}

// WakeCodex queues the outcome on a Codex thread; when that fails, tells the user (notify) and logs it.
func (c *Core) WakeCodex(thread, message string) {
	note := ""
	command := exec.Command("codex", "queue", "--thread", thread, "--message", message)
	done, err := provider.BoundedCall(command.Args, nil, 120, nil)
	if err == nil {
		if done.Code == 0 {
			return
		}
		note = strings.TrimSpace(done.Stderr)
		if note == "" {
			note = strings.TrimSpace(done.Stdout)
		}
		if runes := []rune(note); len(runes) > 300 {
			note = string(runes[:300])
		}
		if note == "" {
			note = fmt.Sprintf("exit %d", done.Code)
		}
	} else {
		note = errorText(err)
	}
	title := fmt.Sprintf("%s wait could not wake Codex thread %s", Prog, thread)
	c.Provider.Notify(title, message, "request", false, false)
	if directory, err := c.Store.PrivateDir(); err == nil {
		if handle, err := os.OpenFile(filepath.Join(directory, "wait.log"), os.O_WRONLY|os.O_CREATE|os.O_APPEND,
			0o600); err == nil {
			fmt.Fprintf(handle, "%s codex queue --thread %s failed (%s); message:\n%s\n", Clock(Now()), thread, note,
				message)
			handle.Close()
		}
	}
}

func errorText(err error) string {
	var timedOut *provider.ErrCallTimeout
	if errors.As(err, &timedOut) {
		return timedOut.Error()
	}
	return shared.OSErrorText(err)
}

// WaitArgs are `wait`'s arguments.
type WaitArgs struct {
	Names       []string
	TimeoutMin  float64
	Foreground  bool
	Thread      string
	ThreadGiven bool
	parser      *cli.Parser
}

var signalNames = map[syscall.Signal]string{syscall.SIGTERM: "SIGTERM", syscall.SIGHUP: "SIGHUP",
	syscall.SIGINT: "SIGINT"}

// Wait waits for the first of the jobs to finish (foreground) or detaches and wakes a Codex thread.
func (c *Core) Wait(args WaitArgs) (int, error) {
	if args.TimeoutMin <= 0 {
		args.parser.PrintError("--timeout-min must be positive")
		return cli.ExitUsage, nil
	}
	if !args.Foreground && args.Thread == "" {
		args.Thread = os.Getenv("CODEX_THREAD_ID")
		args.Foreground = args.Thread == "" && os.Getenv("CLAUDE_CODE_SESSION_ID") != ""
	}
	if !args.Foreground && args.Thread == "" {
		args.parser.PrintError("no Codex thread: run it from a Codex shell command or pass --thread; Claude Code " +
			"(CLAUDE_CODE_SESSION_ID), Pi (the job_wait tool), Antigravity and a shell wait with --foreground")
		return cli.ExitUsage, nil
	}
	var names []string
	seen := map[string]bool{}
	for _, name := range args.Names {
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	var unknown []string
	for _, name := range names {
		if c.Store.ReadRecord(name) == nil {
			unknown = append(unknown, name)
		}
	}
	if len(unknown) > 0 {
		return 0, fail("no job named %s (%s status lists them)", strings.Join(unknown, ", "), Prog)
	}
	joined := strings.Join(names, " ")
	if args.Foreground && shared.AsyncList() {
		fmt.Fprintf(c.Stderr, "%s wait %s: %s\n", Prog, joined, AsyncRefusal)
		return 1, nil
	}
	// stopped ends the wait on a signal (Python's EventStream.OPEN closes event children first: the Go watcher has
	// none, and the exit releases its descriptors, so it is never closed under a Next). Its release, deferred, stops
	// the goroutine and the signals once the wait returns.
	stopped := func(signals chan os.Signal) func() {
		quit := make(chan struct{})
		go func() {
			select {
			case received := <-signals:
				fmt.Fprintf(c.Stdout, "%s wait %s: stopped by %s; the jobs were not touched (%s status).\n", Prog,
					joined, signalNames[received.(syscall.Signal)], Prog)
				os.Exit(0)
			case <-quit:
			}
		}()
		return func() {
			signal.Stop(signals)
			close(quit)
		}
	}
	if args.Foreground {
		syscall.Setpgid(0, 0)
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGINT)
		defer stopped(signals)()
		fmt.Fprintln(c.Stdout, c.WaitFor(names, args.TimeoutMin))
		return 0, nil
	}
	c.Provider.PrepareNotify()
	detach := c.Detach
	if detach == nil {
		detach = func() (bool, error) { return shared.Detach(false) }
	}
	detached, err := detach()
	if err != nil {
		return 0, err
	}
	if !detached {
		c.say("armed: %s wait %s wakes Codex thread %s within %s min (codex queue: a Codex on the shared "+
			"app-server only; in embedded Codex use --foreground)", Prog, joined, args.Thread,
			jsonvalue.FormatG(args.TimeoutMin))
		return 0, nil
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM)
	defer stopped(signals)()
	c.WakeCodex(args.Thread, c.WaitFor(names, args.TimeoutMin))
	return 0, nil
}

// Describe is a job's status row.
func (c *Core) Describe(name string, data Record, panes map[string]*bool) Record {
	state := StateOf(data, true)
	if !Final[state] && c.WindowGone(data) {
		state = "gone"
	}
	var window any
	if open, err := c.IsOpen(data); err == nil {
		window = open
	}
	now := Now()
	started := data.Value("started_at")
	if !jsonvalue.Truthy(started) {
		started = data.Value("created_at")
	}
	if !jsonvalue.Truthy(started) {
		started = now
	}
	var duration any = data.Value("duration_s")
	if !Final[state] {
		begun, _ := jsonvalue.Float(started)
		duration = jsonvalue.Round(now-begun, 3)
	}
	row := jsonvalue.NewObject("name", name, "state", state, "summary", data.Value("summary"),
		"exit_code", data.Value("exit_code"), "started_at", started, "ended_at", data.Value("ended_at"),
		"duration_s", duration, "window_open", window)
	for _, key := range c.Provider.IDKeys() {
		row.Set(key, data.Value(key))
	}
	row.Set("cwd", data.Value("cwd"))
	row.Set("keep_open", data.Value("keep_open"))
	row.Set("log", c.Store.PathOf(name, ".log"))
	if _, err := os.Stat(c.Store.PathOf(name, ".result")); err == nil {
		row.Set("result", c.Store.PathOf(name, ".result"))
	} else {
		row.Set("result", nil)
	}
	owner, tag := c.OwnerOf(data, panes)
	var tagValue any
	if tag != "" {
		tagValue = tag
	}
	row.Set("owner", owner)
	row.Set("owner_state", tagValue)
	row.Set("owner_lane", data.Value("owner_lane"))
	row.Set("owner_generation", data.Value("owner_generation"))
	row.Set("owner_pane", data.Value("owner_pane"))
	return row
}

// Status lists the jobs.
func (c *Core) Status(names []string, asJSON bool) (int, error) {
	chosen := names
	if len(chosen) == 0 {
		chosen = c.Store.AllNames()
	}
	var rows []any
	panes := map[string]*bool{}
	for _, name := range chosen {
		data := c.Store.ReadRecord(name)
		if data == nil {
			return 0, fail("no job named %s (%s status lists them)", name, Prog)
		}
		rows = append(rows, c.Describe(name, data, panes))
	}
	if asJSON {
		if rows == nil {
			rows = []any{}
		}
		fmt.Fprintln(c.Stdout, jsonvalue.DumpIndent(jsonvalue.NewObject("jobs", rows), 2, false))
		return 0, nil
	}
	for _, item := range rows {
		row := item.(Record)
		detail := ""
		if row.Value("exit_code") != nil {
			detail = fmt.Sprintf("exit %s, ", jsonvalue.Str(row.Value("exit_code")))
		}
		duration, _ := jsonvalue.Float(row.Value("duration_s"))
		detail += Seconds(duration)
		place := c.Provider.Place()
		window := place + " unknown"
		if open, ok := row.Value("window_open").(bool); ok {
			if open {
				window = place + " open"
			} else {
				window = place + " closed"
			}
		}
		state := row.Str("state")
		hint := fmt.Sprintf("log: %s log %s", Prog, row.Str("name"))
		if !Final[state] {
			hint = fmt.Sprintf("wait: %s wait %s", Prog, row.Str("name"))
		}
		owner := "owner " + jsonvalue.Str(row.Value("owner"))
		if tag := row.Value("owner_state"); tag == "closed" || tag == "pane gone" {
			owner += " (" + tag.(string) + ")"
		}
		fmt.Fprintf(c.Stdout, "%s\t%s (%s)\t%s\t%s\t%s\t%s\n", row.Str("name"), state, detail,
			jsonvalue.Str(row.Value("summary")), window, owner, hint)
	}
	return 0, nil
}

// ShowLog prints the end of a job's log.
func (c *Core) ShowLog(name string, lines int) error {
	if c.Store.ReadRecord(name) == nil {
		return fail("no job named %s (%s status lists them)", name, Prog)
	}
	for _, line := range c.Store.LogTail(name, lines) {
		fmt.Fprintln(c.Stdout, line)
	}
	return nil
}

// EndGroup SIGTERMs the job's process group and the rest of its tree (tree: every process descended from it, those in a
// group or session of their own included), then SIGKILLs what is left; it waits for the record's end and for all of
// them to be gone. It returns the PIDs still running after the SIGKILL's wait, and false when ps could not tell (those
// are then the processes it knew of, unconfirmed). It fails closed: a table it cannot read never counts as an empty
// one, the snapshot taken before the SIGTERM gets it, and a group seen empty is never signalled again (#599).
func (c *Core) EndGroup(name string, pgid, runner int) ([]int, bool) {
	processes := newTree(pgid, runner)
	live, listed := processes.refresh() // before any signal: a process the TERM orphans stays known
	for round, signum := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
		signalled := map[int]bool{}
		send := func(pids []int) {
			for _, pid := range pids {
				if !signalled[pid] {
					signalled[pid] = true
					signalProcess(pid, signum)
				}
			}
		}
		if processes.group() {
			signalProcess(-pgid, signum)
		}
		if round > 0 {
			live, listed = processes.refresh()
		}
		if listed {
			send(live)
		}
		wait := knob("STOP_S")
		if signum == syscall.SIGKILL {
			wait = knob("KILL_S")
		}
		deadline := Monotonic() + wait
		for Monotonic() < deadline {
			data := c.Store.ReadRecord(name)
			if data == nil {
				data = jsonvalue.NewObject()
			}
			live, listed = processes.refresh()
			if listed {
				send(live) // a process started since: the same signal
			}
			if listed && Final[StateOf(data, true)] && !processes.group() && len(live) == 0 {
				return nil, true
			}
			sleep(0.1)
		}
	}
	if live, listed = processes.refresh(); !listed {
		return processes.knownPIDs(), false
	}
	return live, true
}

func orEmpty(data Record) Record {
	if data == nil {
		return jsonvalue.NewObject()
	}
	return data
}

// Stop kills the jobs' process groups and closes their panes: every copy of a name still running, the job's (the
// loomux record) and a former one hidden behind it (#310).
func (c *Core) Stop(names []string) (int, error) {
	failed := 0
	for _, name := range names {
		copies := c.Store.Copies(name)
		code, err := c.stopOne(name)
		if err != nil {
			return failed, err
		}
		failed = max(failed, code)
		for index := 1; index < len(copies); index++ {
			if data := copies[index].ReadRecord(name); data == nil || Final[StateOf(data, true)] {
				continue
			}
			view := *c
			view.Store = copies[index]
			code, err := view.stopOne(name)
			if err != nil {
				return failed, err
			}
			failed = max(failed, code)
		}
	}
	return failed, nil
}

// stopOne stops name's job of c.Store: 1 when it is not there or its pane stays open.
func (c *Core) stopOne(name string) (int, error) {
	var data Record
	err := c.Store.Locked(func() error {
		data = c.Store.ReadRecord(name)
		if data != nil && !Final[StateOf(data, true)] {
			data.Set("stopping_at", Now())
			return c.Store.WriteRecord(name, data)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	if data == nil {
		c.say("%s: no such job", name)
		return 1, nil
	}
	state := StateOf(data, true)
	if Final[state] {
		c.say("%s: already %s; nothing to stop (%s clean %s closes its %s)", name, state, Prog, name,
			c.Provider.Place())
		return 0, nil
	}
	pgid, named := jsonvalue.Int(data.Value("job_pgid"))
	runner, _ := jsonvalue.Int(data.Value("runner_pid"))
	var left []int
	confirmed := true
	if named && signallable(int(pgid)) {
		left, confirmed = c.EndGroup(name, int(pgid), int(runner))
	}
	target := data.Copy().Update(orEmpty(c.Store.ReadRecord(name)))
	if c.Handle(target) != "" {
		c.Close(target)
	}
	deadline := Monotonic() + knob("STOP_RECORD_S")
	for Monotonic() < deadline {
		current := orEmpty(c.Store.ReadRecord(name))
		if Final[StateOf(current, true)] || !current.Truthy("runner_pid") {
			break
		}
		sleep(0.1)
	}
	now := orEmpty(c.Store.ReadRecord(name))
	late, lateNamed := jsonvalue.Int(now.Value("job_pgid"))
	if !named && lateNamed && signallable(int(late)) && jsonvalue.Eq(now.Value("token"), data.Value("token")) &&
		GroupAlive(int(late)) {
		lateRunner, _ := jsonvalue.Int(now.Value("runner_pid"))
		left, confirmed = c.EndGroup(name, int(late), int(lateRunner))
	}
	err = c.Store.Locked(func() error {
		latest := c.Store.ReadRecord(name)
		if latest == nil || !jsonvalue.Eq(latest.Value("token"), data.Value("token")) ||
			Final[StateOf(latest, true)] {
			return nil
		}
		ended := Now()
		started := latest.Value("started_at")
		if !jsonvalue.Truthy(started) {
			started = latest.Value("created_at")
		}
		begun, ok := jsonvalue.Float(started)
		if !jsonvalue.Truthy(started) || !ok {
			begun = ended
		}
		apply(latest, "state", "stopped", "exit_code", int64(143), "ended_at", ended, "stopped_at", ended,
			"duration_s", jsonvalue.Round(ended-begun, 3), "runner_pid", nil)
		if err := c.Store.WriteRecord(name, latest); err != nil {
			return err
		}
		return c.Store.WritePrivate(c.Store.PathOf(name, ".result"), fmt.Sprintf("%s %s: stopped by %s stop "+
			"before it recorded an end (%s)\nRESULT: BLOCKED exit 143\n", Prog, name, Prog,
			jsonvalue.Str(latest.Value("summary"))))
	})
	if err != nil {
		return 0, err
	}
	latest := orEmpty(c.Store.ReadRecord(name))
	still := false
	if c.Handle(target) != "" {
		open, err := c.IsOpen(target)
		if err != nil {
			return 0, err
		}
		still = open
	}
	code := "143"
	if value := latest.Value("exit_code"); value != nil {
		code = jsonvalue.Str(value)
	}
	where := "closed"
	if still {
		where = "still open: " + c.Handle(target)
	}
	c.say("%s: stopped (exit %s); %s %s; log %s", name, code, c.Provider.Place(), where,
		c.Store.PathOf(name, ".log"))
	pids := make([]string, len(left))
	for index, pid := range left {
		pids[index] = strconv.Itoa(pid)
	}
	switch {
	case !confirmed && len(left) == 0:
		c.say("%s: ps could not list its processes: only its process group was signalled, the rest is unconfirmed",
			name)
		return 1, nil
	case !confirmed:
		c.say("%s: ps could not confirm its processes %s gone after SIGKILL (ps -o pid,stat,command -p %s)", name,
			strings.Join(pids, ", "), strings.Join(pids, ","))
		return 1, nil
	case len(left) > 0:
		c.say("%s: its processes %s still run after SIGKILL (ps -o pid,stat,command -p %s)", name,
			strings.Join(pids, ", "), strings.Join(pids, ","))
		return 1, nil
	}
	if still {
		return 1, nil
	}
	return 0, nil
}

// Clean closes finished jobs' panes and removes their files (inside a lane a bare clean: only its own).
func (c *Core) Clean(names []string, keepFiles bool) (int, error) {
	c.AutoPrune()
	chosen := names
	if len(chosen) == 0 {
		chosen = c.Store.AllNames()
	}
	lane := callerLane()
	var others []string
	if len(names) == 0 && lane != "" {
		var mine []string
		for _, name := range chosen {
			if orEmpty(c.Store.ReadRecord(name)).Value("owner_lane") == lane {
				mine = append(mine, name)
			} else {
				others = append(others, name)
			}
		}
		chosen = mine
	}
	failed := 0
	for _, name := range chosen {
		data := c.Store.ReadRecord(name)
		if data == nil {
			c.say("%s: no such job", name)
			failed = 1
			continue
		}
		state := StateOf(data, true)
		shadowed := c.Store.Shadowed(name)
		if live := c.liveCopy(append([]Record{data}, shadowed...)); live != nil {
			if len(names) > 0 {
				c.say("%s: still %s; stop it first (%s stop %s)", name, StateOf(live, true), Prog, name)
				failed = 1
			}
			continue
		}
		wasOpen, err := c.IsOpen(data)
		if err != nil {
			return failed, err
		}
		if wasOpen {
			c.Close(data)
		}
		open, err := c.IsOpen(data)
		if err != nil {
			return failed, err
		}
		if open {
			c.say("%s: %s is still open", name, c.Where(data))
			failed = 1
			continue
		}
		still, err := c.closeCopies(shadowed)
		if err != nil {
			return failed, err
		}
		if still != nil {
			c.say("%s: %s is still open", name, c.Where(still))
			failed = 1
			continue
		}
		var removed []string
		if !keepFiles {
			c.Store.Locked(func() error {
				if current := c.Store.ReadRecord(name); current != nil &&
					jsonvalue.Eq(current.Value("token"), data.Value("token")) {
					removed = c.Store.RemoveFiles(name)
				}
				return nil
			})
		}
		what := "no " + c.Provider.Place()
		if wasOpen {
			what = c.Provider.Place() + " closed"
		}
		files := "; files kept"
		if len(removed) > 0 {
			files = "; removed " + strings.Join(removed, ", ")
		}
		c.say("%s: %s; %s%s", name, state, what, files)
	}
	if len(others) > 0 {
		plural := "s"
		if len(others) == 1 {
			plural = ""
		}
		c.say("left %d job%s of other owners alone (inside lane %s a bare clean touches only its own; %s status "+
			"lists them)", len(others), plural, lane, Prog)
	}
	return failed, nil
}

type pruneRow struct {
	name  string
	data  Record
	state string
	ended float64
	bytes int64
}

// Prune removes expired jobs (and, past the caps, the oldest finished, done first).
func (c *Core) Prune(dryRun, auto bool) error {
	now := Now()
	doneLimit := knob("PRUNE_DONE_H") * 3600
	otherLimit := knob("PRUNE_FAILED_D") * 86400
	maxJobs, maxBytes := knob("PRUNE_MAX_JOBS"), knob("PRUNE_MAX_BYTES")
	var rows []pruneRow
	var count, size float64
	for _, name := range c.Store.AllNames() {
		data := c.Store.ReadRecord(name)
		if data == nil {
			continue
		}
		files := c.Store.JobBytes(name)
		count, size = count+1, size+float64(files)
		state := StateOf(data, true)
		if !Final[state] {
			if !c.WindowGone(data) {
				continue
			}
			state = "gone"
		}
		if c.liveCopy(c.Store.Shadowed(name)) != nil {
			continue
		}
		endedValue := data.Value("ended_at")
		if !jsonvalue.Truthy(endedValue) {
			endedValue = data.Value("created_at")
		}
		ended, ok := jsonvalue.Float(endedValue)
		if !ok {
			if info, err := os.Stat(c.Store.PathOf(name, ".json")); err == nil {
				ended, ok = float64(info.ModTime().UnixNano())/1e9, true
			}
		}
		if !ok || ended == 0 {
			ended = now
		}
		rows = append(rows, pruneRow{name, data, state, ended, files})
	}
	limit := func(state string) float64 {
		if state == "done" {
			return doneLimit
		}
		return otherLimit
	}
	var expired, rest []pruneRow
	for _, row := range rows {
		if now-row.ended > limit(row.state) {
			expired = append(expired, row)
		} else {
			rest = append(rest, row)
		}
	}
	sort.SliceStable(rest, func(i, j int) bool {
		a, b := rest[i].state != "done", rest[j].state != "done"
		if a != b {
			return !a
		}
		return rest[i].ended < rest[j].ended
	})
	type choice struct {
		row     pruneRow
		why     string
		wasOpen bool
	}
	var chosen []choice
	candidates := append([]choice{}, func() []choice {
		var out []choice
		for _, row := range expired {
			out = append(out, choice{row, "expired", false})
		}
		for _, row := range rest {
			out = append(out, choice{row, "over the cap", false})
		}
		return out
	}()...)
	for _, candidate := range candidates {
		if candidate.why != "expired" && count <= maxJobs && size <= maxBytes {
			break
		}
		wasOpen, err := c.IsOpen(candidate.row.data)
		if err != nil {
			continue
		}
		if wasOpen && candidate.row.data.Truthy("keep_open") {
			continue
		}
		candidate.wasOpen = wasOpen
		chosen = append(chosen, candidate)
		count, size = count-1, size-float64(candidate.row.bytes)
	}
	var pruned []string
	for _, item := range chosen {
		what := fmt.Sprintf("%s: %s, ended %s ago (%s)", item.row.name, item.row.state, Ago(item.row.ended, now),
			item.why)
		if dryRun {
			extra := ""
			if item.wasOpen {
				extra = " and close its " + c.Provider.Place()
			}
			c.say("%s; would remove%s", what, extra)
			continue
		}
		if item.wasOpen {
			c.Close(item.row.data)
			open, err := c.IsOpen(item.row.data)
			if err != nil {
				continue // not told closed: its files stay, as for a copy that cannot be located
			}
			if open {
				if !auto {
					c.say("%s; %s is still open: kept", what, c.Where(item.row.data))
				}
				continue
			}
		}
		still, err := c.closeCopies(c.Store.Shadowed(item.row.name))
		if err != nil {
			continue
		}
		if still != nil {
			if !auto {
				c.say("%s; %s is still open: kept", what, c.Where(still))
			}
			continue
		}
		var removed []string
		c.Store.Locked(func() error {
			if current := c.Store.ReadRecord(item.row.name); current != nil &&
				jsonvalue.Eq(current.Value("token"), item.row.data.Value("token")) {
				removed = c.Store.RemoveFiles(item.row.name)
			}
			return nil
		})
		if len(removed) > 0 {
			pruned = append(pruned, item.row.name)
			if !auto {
				c.say("%s; removed %s", what, strings.Join(removed, ", "))
			}
		}
	}
	if auto {
		if len(pruned) > 0 {
			plural := "s"
			if len(pruned) == 1 {
				plural = ""
			}
			fmt.Fprintf(c.Stderr, "%s: pruned %d expired job%s (%s; %s prune --dry-run shows what is next)\n", Prog,
				len(pruned), plural, strings.Join(pruned, ", "), Prog)
		}
	} else if len(chosen) == 0 {
		c.say("nothing to prune (done jobs go after %s h, failed, stopped or gone ones after %s days, the oldest "+
			"finished past %s jobs or %s MiB)", jsonvalue.FormatG(knob("PRUNE_DONE_H")),
			jsonvalue.FormatG(knob("PRUNE_FAILED_D")), jsonvalue.FormatG(maxJobs), jsonvalue.FormatG(maxBytes/(1024*1024)))
	}
	return nil
}

// AutoPrune is run's and clean's prune: at most every PruneEveryS, off with LOOMUX_JOB_AUTO_PRUNE=0; never fails.
func (c *Core) AutoPrune() {
	if Switch("AUTO_PRUNE") == "0" {
		return
	}
	defer func() { recover() }()
	directory, err := c.Store.PrivateDir()
	if err != nil {
		return
	}
	stamp := filepath.Join(directory, ".pruned")
	skip := false
	err = c.Store.Locked(func() error {
		if info, err := os.Stat(stamp); err == nil {
			if age := Now() - float64(info.ModTime().UnixNano())/1e9; age >= 0 && age < PruneEveryS {
				skip = true
				return nil
			}
		}
		handle, err := os.OpenFile(stamp, os.O_WRONLY|os.O_CREATE, 0o666)
		if err != nil {
			return err
		}
		handle.Close()
		now := time.Now()
		return os.Chtimes(stamp, now, now)
	})
	if err != nil || skip {
		return
	}
	c.Prune(false, true)
}
