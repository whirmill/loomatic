package provider

// The Rex provider (the Python's mux_rex.provider): a pane is a Rex block (block:<id>); OpenPane opens a window
// labeled label with one block running the command (`rex window new --interactive`, never focused). Rex has no
// notification call: Notify writes an OSC 9 notification, SidebarStatus an OSC 7501 program status report.

import (
	"bufio"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
	"golang.org/x/sys/unix"
)

// The Rex provider's bounds and texts.
const (
	DescribeS       = 3.0
	StatusMax       = 400
	RexHostsCommand = "rex hosts"
	StreamReprobeS  = 0.3
)

var (
	rexHostsArgs = []string{"hosts", "--json", "--autostart=false", "--timeout=10s"}
	control      = regexp.MustCompile("[\x00-\x1f\u007f-\u009f]")
)

// StreamReadyS is how long a new Rex event stream waits for its first line (a module constant).
func StreamReadyS() float64 { return shared.ConstantFloat("mux_rex.provider.STREAM_READY_S", 3.0) }

// RexHostsOf is the saved hosts of `rex hosts --json`'s output; ok false when it is not that shape.
func RexHostsOf(data any) ([]shared.Host, bool) {
	object, ok := data.(*jsonvalue.Object)
	if !ok {
		return nil, false
	}
	rows, present := object.Get("hosts")
	if !present || rows == nil {
		return []shared.Host{}, true
	}
	items, ok := jsonvalue.List(rows)
	if !ok {
		return nil, false
	}
	hosts := []shared.Host{}
	for _, item := range items {
		outer, ok := item.(*jsonvalue.Object)
		if !ok {
			continue
		}
		row := outer
		if nested := outer.Object("host"); nested != nil {
			row = nested
		}
		if outer.Value("this_machine") == true || row.Value("this_machine") == true || !row.Truthy("label") {
			continue
		}
		var endpoints []string
		if list, ok := jsonvalue.List(row.Value("endpoints")); ok {
			for _, endpoint := range list {
				if text, ok := endpoint.(string); ok {
					endpoints = append(endpoints, text)
				}
			}
		}
		host := shared.Host{Backend: "rex", Name: jsonvalue.Str(row.Value("label"))}
		for _, endpoint := range endpoints {
			if target := SSHTarget(endpoint); target != "" {
				host.SSHTarget = shared.Ptr(target)
				break
			}
		}
		if host.SSHTarget == nil {
			shown := strings.Join(endpoints, ", ")
			if runes := []rune(shown); len(runes) > 200 {
				shown = string(runes[:200])
			}
			if shown == "" {
				shown = "none"
			}
			host.Unusable = shared.Ptr(fmt.Sprintf("no ssh:// endpoint to drive it over SSH (endpoints: %s)", shown))
		}
		if id, present := row.Get("id"); present && id != nil {
			host.ID = shared.Ptr(jsonvalue.Str(id))
		}
		enabled, present := row.Get("enabled")
		if !present {
			disabled, has := row.Get("disabled")
			enabled = !(has && jsonvalue.Truthy(disabled))
		}
		host.Enabled = jsonvalue.Truthy(enabled)
		hosts = append(hosts, host)
	}
	return hosts, true
}

// ProgramStatus is an OSC 7501 report: the root record, or the child record (base64 msg, one line).
func ProgramStatus(state, msg, app, record string) string {
	pairs := []string{"state=" + state}
	if state != "clear" {
		pairs = append(pairs, "app="+app)
	}
	if record != "" {
		pairs = append(pairs, "id="+record)
	}
	if state != "clear" {
		text := strings.TrimSpace(control.ReplaceAllString(msg, " "))
		if text != "" {
			if runes := []rune(text); len(runes) > StatusMax {
				text = string(runes[:StatusMax-3]) + "..."
			}
			pairs = append(pairs, "msg="+base64.StdEncoding.EncodeToString([]byte(text)))
		}
	}
	return "\x1b]7501;" + strings.Join(pairs, ":") + "\x1b\\"
}

// WriteTerminal writes an escape sequence to the caller's block's terminal; silent on any failure.
func WriteTerminal(sequence string) {
	fd := shared.OpenTerminal(shared.NoticeTerminal())
	if fd < 0 {
		return
	}
	defer unix.Close(fd)
	shared.WriteAll(fd, []byte(sequence))
}

// Stamp is a status record's updated_at, truncated to the microsecond as datetime.fromisoformat reads it.
type Stamp struct{ time.Time }

var isoLayouts = []string{"2006-01-02T15:04:05.999999999Z07:00", "2006-01-02T15:04:05.999999999",
	"2006-01-02 15:04:05.999999999Z07:00", "2006-01-02 15:04:05.999999999", "2006-01-02T15:04Z07:00",
	"2006-01-02T15:04", "2006-01-02"}

// ParseStamp is a status record's updated_at (ISO 8601) as an aware time; nil when absent or unreadable.
func ParseStamp(value any) *Stamp {
	text, ok := value.(string)
	if !ok || text == "" {
		return nil
	}
	for _, layout := range isoLayouts {
		at, err := time.Parse(layout, text)
		if err == nil {
			return &Stamp{at.Truncate(time.Microsecond)}
		}
	}
	return nil
}

func stampLess(a, b *jsonvalue.Object) bool {
	x, y := ParseStamp(a.Value("updated_at")), ParseStamp(b.Value("updated_at"))
	switch {
	case x == nil && y == nil:
		return a.Str("updated_at") < b.Str("updated_at")
	case x == nil:
		return true
	case y == nil:
		return false
	}
	return x.Before(y.Time)
}

// RootStatus is the block's root status record (no id) of a program_status answer, the latest by its time; nil
// without one.
func RootStatus(answer *jsonvalue.Object) *jsonvalue.Object {
	records, _ := jsonvalue.List(answer.Value("records"))
	var latest *jsonvalue.Object
	for _, item := range records {
		record, ok := item.(*jsonvalue.Object)
		if !ok || record.Truthy("id") {
			continue
		}
		if latest == nil || stampLess(latest, record) {
			latest = record
		}
	}
	return latest
}

var (
	lookedMu sync.Mutex
	looked   = map[string]time.Time{}
)

// Looked remembers the root record's time a look read for block (never moving back).
func Looked(block string, record *jsonvalue.Object) {
	stamp := ParseStamp(record.Value("updated_at"))
	if stamp == nil {
		return
	}
	lookedMu.Lock()
	defer lookedMu.Unlock()
	if seen, ok := looked[block]; !ok || stamp.After(seen) {
		looked[block] = stamp.Time
	}
}

// ForgetLooked drops every block's remembered look (a test's fresh start: backend_rex.LOOKED.clear()).
func ForgetLooked() {
	lookedMu.Lock()
	defer lookedMu.Unlock()
	looked = map[string]time.Time{}
}

// LookedAt is the time the last look of block read; false for none.
func LookedAt(block string) (time.Time, bool) {
	lookedMu.Lock()
	defer lookedMu.Unlock()
	at, ok := looked[block]
	return at, ok
}

func stale(event *Event) bool {
	if event.Kind != "state" || event.UpdatedAt == nil || len(event.Panes) != 1 {
		return false
	}
	seen, ok := LookedAt(event.Panes[0])
	return ok && event.UpdatedAt.Before(seen)
}

// StatusNote is what a blocked or error record says: its kind and message ("" for none).
func StatusNote(record *jsonvalue.Object) string {
	message := strings.TrimSpace(control.ReplaceAllString(record.Str("msg"), " "))
	kind := strings.TrimSpace(record.Str("kind"))
	switch record.Value("state") {
	case "error":
		if message == "" {
			return "error (no message)"
		}
		return message
	case "blocked":
		if kind != "" && message != "" {
			return kind + ": " + message
		}
		if message != "" {
			return message
		}
		return kind
	}
	return ""
}

// Mapped is (state, note) of a status record as an agent state: error is a settled agent with its failure.
func Mapped(record *jsonvalue.Object) (string, string) {
	switch state := record.Value("state"); state {
	case "error":
		return "idle", StatusNote(record)
	case "blocked":
		return "blocked", StatusNote(record)
	case "working", "idle", "done":
		return state.(string), ""
	}
	return "", ""
}

// RexStream is `rex events --all --json` about some blocks, as Events. Every line is queued as it comes; the stream
// rules decide which lines are events (see Normalize). Its failures are coded EventsUnavailable.
type RexStream struct {
	mu      sync.Mutex
	blocks  map[string]bool
	lines   []string
	ended   bool
	notify  chan struct{}
	waker   *Waker
	command *exec.Cmd
	running Running
	closed  bool
	pending []string
	pipe    *os.File      // the read end of its stdout
	alive   *os.File      // the write end of its lifeline (lifelineScript)
	reading chan struct{} // closed when its reader ends
}

// ScriptedRexStream is a stream about blocks with lines already queued and no `rex events` process behind it (a
// test's stand-in, as the Python tests build a RexStream with its queue filled); Push queues another line.
func ScriptedRexStream(blocks []string, lines ...string) *RexStream {
	stream := &RexStream{notify: make(chan struct{}, 1)}
	stream.Follow(blocks)
	stream.lines = append(stream.lines, lines...)
	return stream
}

// Push queues line on the stream, as its reader does.
func (s *RexStream) Push(line string) {
	s.mu.Lock()
	s.lines = append(s.lines, line)
	s.mu.Unlock()
	s.signal()
}

// lifelineScript becomes the command it is given, under its own pid, once it left a watcher beside it that ends that
// command when fd 3 closes with no line on it: once this process died, however. `rex events` reads no stdin and learns of its
// closed stdout only when it next writes, on an idle server perhaps never; macOS has no parent-death signal. A line
// (disarm) ends the watcher alone.
const lifelineScript = `(read -r _ <&3 || kill $$) >/dev/null 2>&1 & exec "$@" 3<&-`

// NewRexStream opens the stream with binary (route before the command); probe is a rex call that shows on the
// stream, made until it carries a first line within StreamReadyS.
func NewRexStream(blocks []string, binary string, route []string, running Running, probe func()) (*RexStream,
	error) {
	stream := &RexStream{notify: make(chan struct{}, 1), running: running}
	stream.Follow(blocks)
	found, err := exec.LookPath(binary)
	if err != nil {
		return nil, Coded("rex events: "+shared.OSErrorText(err), EventsUnavailable)
	}
	command := exec.Command("/bin/sh", append([]string{"-c", lifelineScript, "sh", found},
		RexCommand(binary, []string{"events", "--all", "--json"}, route)[1:]...)...)
	command.Env = ScopeEnv([]string{"events", "--all", "--json"}, false)
	command.Stdin = nil
	// Its own pipe, not StdoutPipe: Close reaps the process alone, then closes the pipe and waits for the reader
	// (Wait closing a StdoutPipe under a reader is os/exec's documented misuse).
	pipe, write, err := os.Pipe()
	if err != nil {
		return nil, Coded("rex events: "+shared.OSErrorText(err), EventsUnavailable)
	}
	watched, alive, err := os.Pipe()
	if err != nil {
		pipe.Close()
		write.Close()
		return nil, Coded("rex events: "+shared.OSErrorText(err), EventsUnavailable)
	}
	command.Stdout, command.ExtraFiles = write, []*os.File{watched}
	err = command.Start()
	write.Close()
	watched.Close()
	if err != nil {
		pipe.Close()
		alive.Close()
		return nil, Coded("rex events: "+shared.OSErrorText(err), EventsUnavailable)
	}
	stream.command, stream.pipe, stream.alive, stream.reading = command, pipe, alive, make(chan struct{})
	if running != nil {
		running.Add(command)
	}
	go func() { defer close(stream.reading); stream.read(bufio.NewReader(pipe)) }()
	ready := StreamReadyS()
	deadline := time.Now().Add(seconds(ready))
	for _, wait := range []float64{StreamReprobeS, ready} {
		if probe != nil {
			probe()
		}
		until := time.Now().Add(seconds(wait))
		if until.After(deadline) {
			until = deadline
		}
		line, ok, ended := stream.take(time.Until(until), nil)
		if ended {
			stream.Close()
			return nil, Coded("rex events ended at once (no server?)", EventsUnavailable)
		}
		if ok {
			stream.pending = append(stream.pending, line)
			break
		}
	}
	if len(stream.pending) == 0 {
		stream.Close()
		return nil, Coded(fmt.Sprintf("rex events carried nothing within %s s", jsonvalue.FormatG(ready)),
			EventsUnavailable)
	}
	return stream, nil
}

func seconds(value float64) time.Duration { return time.Duration(value * float64(time.Second)) }

func (s *RexStream) read(reader *bufio.Reader) {
	for {
		line, err := reader.ReadString('\n')
		if line != "" {
			s.mu.Lock()
			s.lines = append(s.lines, line)
			s.mu.Unlock()
			s.signal()
		}
		if err != nil {
			break
		}
	}
	s.mu.Lock()
	s.ended = true
	s.mu.Unlock()
	s.signal()
}

func (s *RexStream) signal() {
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

// take is the next queued line within wait: (line, true, false); (_, false, true) once the stream ended and its
// lines are taken; (_, false, false) at the timeout or when waker is set (woken: the waker cleared).
func (s *RexStream) take(wait time.Duration, waker *Waker) (string, bool, bool) {
	timer := time.NewTimer(max(0, wait))
	defer timer.Stop()
	for {
		s.mu.Lock()
		if len(s.lines) > 0 {
			line := s.lines[0]
			s.lines = s.lines[1:]
			s.mu.Unlock()
			return line, true, false
		}
		ended := s.ended
		s.mu.Unlock()
		if ended {
			return "", false, true
		}
		var woken <-chan struct{}
		if waker != nil {
			woken = waker.C()
		}
		select {
		case <-s.notify:
		case <-woken:
			return "", false, false
		case <-timer.C:
			return "", false, false
		}
	}
}

// Follow makes the stream about these blocks from now on (the lines still queued included).
func (s *RexStream) Follow(blocks []string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.blocks = map[string]bool{}
	for _, block := range blocks {
		s.blocks[block] = true
	}
	return true
}

// WakeOn lets waker end a Next at once (with no event).
func (s *RexStream) WakeOn(waker *Waker) { s.waker = waker }

// disarm ends the lifeline's watcher, which then signals nothing: once this process reaps the command itself, its pid may be
// another process's.
func (s *RexStream) disarm() {
	s.alive.Write([]byte("\n"))
	s.alive.Close()
}

// Close ends the stream: SIGTERM, then SIGKILL after 5 s; once reaped, its pipe closed and its reader ended. Only
// the first of concurrent Closes stops it; the others return at once.
func (s *RexStream) Close() {
	s.mu.Lock()
	closed := s.closed
	s.closed = true
	s.mu.Unlock()
	if closed || s.command == nil {
		return
	}
	defer func() {
		s.pipe.Close() // ends the read a child of it would keep open
		<-s.reading
	}()
	process := s.command.Process
	s.disarm()
	process.Signal(unix.SIGTERM)
	done := make(chan struct{})
	go func() { s.command.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		process.Kill()
		<-done
	}
	if s.running != nil {
		s.running.Remove(s.command)
	}
}

// Next is the next event about the blocks, or nil at the timeout or when its waker is set; the stream's error
// (EventsUnavailable) when the stream ends.
func (s *RexStream) Next(timeout float64) (*Event, error) {
	deadline := time.Now().Add(seconds(max(0, timeout)))
	for {
		var line string
		if len(s.pending) > 0 {
			line, s.pending = s.pending[0], s.pending[1:]
		} else {
			got, ok, ended := s.take(time.Until(deadline), s.waker)
			if ended {
				return nil, Coded("rex events ended (the server went away?)", EventsUnavailable)
			}
			if !ok {
				return nil, nil
			}
			line = got
		}
		event := s.Normalize(line)
		if event != nil && !stale(event) {
			return event, nil
		}
		s.mu.Lock()
		empty := len(s.lines) == 0
		s.mu.Unlock()
		if !time.Now().Before(deadline) && len(s.pending) == 0 && empty {
			return nil, nil
		}
	}
}

func (s *RexStream) followed() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for block := range s.blocks {
		out = append(out, block)
	}
	sort.Strings(out)
	return out
}

// Normalize is one line of the stream as an event about the followed blocks, else nil (the stream rules).
func (s *RexStream) Normalize(line string) *Event {
	value, err := jsonvalue.DecodeString(line)
	if err != nil {
		return nil
	}
	message, ok := value.(*jsonvalue.Object)
	if ok && message.Value("type") == "session_destroyed" {
		payload, _ := message.Value("payload").(*jsonvalue.Object)
		session := payload.Str("session_id")
		return &Event{Kind: "changed", Panes: s.followed(), Destroyed: session, HasDestroyed: true}
	}
	if !ok {
		return nil
	}
	payload, ok := message.Value("payload").(*jsonvalue.Object)
	if !ok {
		return nil
	}
	event, present := payload.Get("event")
	if !present {
		return nil
	}
	body, ok := event.(*jsonvalue.Object)
	if !ok {
		return nil
	}
	kind := body.Value("type")
	data := body.Value("payload")
	if !jsonvalue.Truthy(data) {
		data = jsonvalue.NewObject()
	}
	inner, ok := data.(*jsonvalue.Object)
	if !ok {
		return nil
	}
	block, ok := inner.Value("block_id").(string)
	if !ok {
		return nil
	}
	s.mu.Lock()
	followed := s.blocks[block]
	s.mu.Unlock()
	if !followed {
		return nil
	}
	if kind == "block_closed" {
		return &Event{Kind: "changed", Panes: []string{block}, Closed: true}
	}
	if kind != "block_event" {
		return nil
	}
	name := inner.Value("name")
	details, _ := inner.Value("payload").(*jsonvalue.Object)
	if details == nil {
		details = jsonvalue.NewObject()
	}
	switch name {
	case "program_status_changed":
		record, isRecord := details.Value("record").(*jsonvalue.Object)
		if details.Truthy("id") || (isRecord && record.Truthy("id")) {
			return nil
		}
		if isRecord {
			if state, note := Mapped(record); state != "" {
				return &Event{Kind: "state", Panes: []string{block}, State: state, HasState: true, Note: note,
					UpdatedAt: ParseStamp(record.Value("updated_at"))}
			}
		}
		return &Event{Kind: "changed", Panes: []string{block}}
	case "program_status_removed":
		if ids, ok := jsonvalue.List(details.Value("ids")); ok && len(ids) > 0 {
			all := true
			for _, id := range ids {
				if text, ok := id.(string); !ok || text == "" {
					all = false
				}
			}
			if all {
				return nil
			}
		}
		return &Event{Kind: "changed", Panes: []string{block}}
	case "process_changed", "child_exited":
		return &Event{Kind: "changed", Panes: []string{block}}
	}
	return nil
}

// RexProvider is Provider over the rex CLI, for one tool's seam. RunHook and BinaryHook, when set, replace how a rex
// call runs and which rex it is (the lane engine's: a lane's route).
type RexProvider struct {
	Tool       string
	CLINames   []string
	Client     *RexClient
	RunHook    func(args []string, timeout float64, keepScope bool, route []string) (string, error)
	BinaryHook func() (string, error)
	Running    Running
}

// NewRex is the Rex provider for tool's seam.
func NewRex(tool string) *RexProvider {
	var names []string
	if seams, ok := shared.Seams[tool]; ok {
		names = seams["rex"].CLIEnv
	}
	hint := "put rex on PATH"
	if len(names) > 0 {
		hint = "set " + names[0] + " to its CLI"
	}
	return &RexProvider{Tool: tool, CLINames: names, Client: &RexClient{names, "rex not found: install Rex, or " + hint}}
}

func (p *RexProvider) Name() string                      { return "rex" }
func (p *RexProvider) Label() string                     { return "Rex" }
func (p *RexProvider) Place() string                     { return "window" }
func (p *RexProvider) WorkspaceMetavar() string          { return "SESSION" }
func (p *RexProvider) PaneEnv() string                   { return "REX_BLOCK" }
func (p *RexProvider) Capabilities() []shared.Capability { return shared.Capabilities["rex"] }
func (p *RexProvider) PaneNoun() string                  { return "block" }
func (p *RexProvider) IDKeys() []string                  { return []string{"block_id", "window_id", "session_id"} }

// Rex is one rex call: its stdout.
func (p *RexProvider) Rex(args []string, timeout float64, keepScope bool, route []string) (string, error) {
	if p.RunHook != nil {
		return p.RunHook(args, timeout, keepScope, route)
	}
	return p.Client.Run(args, timeout, keepScope, route)
}

// RexJSON is one rex call's JSON object.
func (p *RexProvider) RexJSON(keepScope bool, args ...string) (*jsonvalue.Object, error) {
	text, err := p.Rex(args, DefaultTimeoutS, keepScope, nil)
	if err != nil {
		return nil, err
	}
	return ParseObject(text, func() error {
		return RexError(fmt.Sprintf("rex %s: output is not JSON", CallName(args)), -1)
	})
}

// Binary is the rex this provider runs.
func (p *RexProvider) Binary() (string, error) {
	if p.BinaryHook != nil {
		return p.BinaryHook()
	}
	return p.Client.Binary()
}

// BlockWindow is the window holding block ("?" when Rex names none), or "" when the block is gone.
func (p *RexProvider) BlockWindow(block string) (string, error) {
	if block == "" {
		return "", nil
	}
	info, err := p.RexJSON(false, "block", "inspect", block, "--json")
	if err != nil {
		if StatusOf(err) == RexNotFound {
			return "", nil
		}
		return "", err
	}
	window := jsonvalue.Get(info.Value("block"), "window_id")
	if !jsonvalue.Truthy(window) {
		return "?", nil
	}
	return jsonvalue.Str(window), nil
}

// BlockOpen is whether Rex still finds the block.
func (p *RexProvider) BlockOpen(block string) (bool, error) {
	window, err := p.BlockWindow(block)
	return window != "", err
}

func (p *RexProvider) OwnIDs() IDs {
	if block := OwnWorkspaceTerminal("rex", nil); block != "" {
		return jsonvalue.NewObject("block_id", block)
	}
	return jsonvalue.NewObject()
}

func (p *RexProvider) OwnWorkspace() (string, error) {
	if OwnWorkspaceTerminal("rex", nil) == "" {
		return "", Fail("not in a Rex terminal (REX_BLOCK is unset): pass --workspace SESSION")
	}
	info, err := p.RexJSON(true, "whoami", "--json")
	if err != nil {
		return "", Fail("cannot tell your Rex session (%v); pass --workspace SESSION", err)
	}
	if !info.Truthy("session_id") {
		return "", Fail("cannot tell your Rex session (rex whoami names none); pass --workspace SESSION")
	}
	return info.Str("session_id"), nil
}

func (p *RexProvider) ResolveWorkspace(target string) (string, error) {
	listing, err := p.RexJSON(false, "ls", "--json")
	if err != nil {
		return "", err
	}
	return PickWorkspace(listing.Value("sessions"), target, "session_id", "Rex session", "rex ls")
}

func (p *RexProvider) Workspaces() ([]Workspace, error) {
	listing, err := p.RexJSON(false, "ls", "--json", "--short=false")
	if err != nil {
		return nil, err
	}
	rows, _ := jsonvalue.List(listing.Value("sessions"))
	var out []Workspace
	for _, item := range rows {
		if row, ok := item.(*jsonvalue.Object); ok && row.Truthy("session_id") {
			out = append(out, Workspace{row.Str("session_id"), row.Str("label")})
		}
	}
	return out, nil
}

func (p *RexProvider) ServerID() (string, error) {
	info, err := p.RexJSON(true, "whoami", "--json")
	if err != nil {
		code, has := CodeOf(err)
		failure := Fail("cannot tell the Rex server (%v)", err)
		failure.Code, failure.HasCode = code, has
		return "", failure
	}
	for _, key := range []string{"host_id", "instance_id"} {
		if text, ok := info.Value(key).(string); ok && text != "" {
			return key + ":" + text, nil
		}
	}
	return "", Fail("cannot tell the Rex server: rex whoami names no host_id or instance_id")
}

func (p *RexProvider) PaneInstance(pane string) (string, error) {
	open, err := p.BlockOpen(pane)
	if err != nil || !open {
		return "", err
	}
	return pane, nil
}

// EnvFlags is --env K=V for each variable, in order.
func EnvFlags(env []KV) []string {
	var flags []string
	for _, kv := range env {
		flags = append(flags, "--env", kv.Key+"="+kv.Value)
	}
	return flags
}

func (p *RexProvider) OpenPane(workspace, label, cwd string, argv []string, env []KV) (IDs, error) {
	args := append([]string{"window", "new", "-s", workspace, label, "-c", cwd, "--focus=false", "--interactive",
		"--json"}, EnvFlags(env)...)
	args = append(append(args, "--"), argv...)
	created, err := p.RexJSON(false, args...)
	if err != nil {
		text := strings.ToLower(err.Error())
		if StatusOf(err) == RexNotFound && strings.Contains(text, "session") && strings.Contains(text, "not found") {
			gone := Coded(err.Error(), WorkspaceGone)
			gone.Status = RexNotFound
			return nil, gone
		}
		return nil, err
	}
	block := firstOf(created.Value("block_ids"))
	if block == "" {
		return nil, Fail("rex window new returned no block")
	}
	return jsonvalue.NewObject("session_id", workspace, "block_id", block, "window_id", created.Str("window_id")), nil
}

// firstOf is str((value or [""])[0]).
func firstOf(value any) string {
	items, _ := jsonvalue.List(value)
	if !jsonvalue.Truthy(value) || len(items) == 0 {
		return ""
	}
	return jsonvalue.Str(items[0])
}

func (p *RexProvider) OpenWorkspace(workspaceLabel, label, cwd string, argv []string, env []KV) (IDs, error) {
	args := append([]string{"new", workspaceLabel, "--window", label, "-c", cwd, "--interactive", "--json"},
		EnvFlags(env)...)
	args = append(append(args, "--"), argv...)
	made, err := p.RexJSON(false, args...)
	if err != nil {
		return nil, err
	}
	session := made.Str("session_id")
	first := jsonvalue.NewObject()
	if windows, _ := jsonvalue.List(made.Value("initial_windows")); jsonvalue.Truthy(made.Value("initial_windows")) &&
		len(windows) > 0 {
		first, _ = windows[0].(*jsonvalue.Object)
	}
	block := firstOf(first.Value("block_ids"))
	if session == "" || block == "" {
		return nil, Fail("rex new returned no session or block")
	}
	return jsonvalue.NewObject("session_id", session, "block_id", block, "window_id", first.Str("window_id")), nil
}

func (p *RexProvider) Locate(ids IDs, label string) (IDs, error) {
	block := ids.Str("block_id")
	if block == "" {
		return nil, nil
	}
	open, err := p.BlockOpen(block)
	if err != nil || !open {
		return nil, err
	}
	return ids.Copy(), nil
}

func (p *RexProvider) PaneAlive(pane string) (bool, error) { return p.BlockOpen(pane) }

func (p *RexProvider) PaneBusy(pane string) (bool, error) {
	info, err := p.RexJSON(false, "block", "call", "-b", pane, "process")
	if err != nil {
		if StatusOf(err) == RexNotFound {
			return false, nil
		}
		return false, err
	}
	return info.Truthy("foreground"), nil
}

func (p *RexProvider) ListPanes(workspace *string) ([]Pane, error) {
	if workspace != nil {
		return p.SessionPanes(*workspace)
	}
	listing, err := p.RexJSON(false, "ls", "--json")
	if err != nil {
		return nil, err
	}
	var rows []Pane
	sessions, _ := jsonvalue.List(listing.Value("sessions"))
	for _, item := range sessions {
		session, ok := item.(*jsonvalue.Object)
		if !ok || !session.Truthy("session_id") {
			continue
		}
		panes, err := p.SessionPanes(session.Str("session_id"))
		if err != nil {
			if StatusOf(err) != RexNotFound {
				return nil, err
			}
			continue
		}
		rows = append(rows, panes...)
	}
	return rows, nil
}

// SessionPanes is a session's windows, each as its first block, labeled as the window.
func (p *RexProvider) SessionPanes(workspace string) ([]Pane, error) {
	listing, err := p.RexJSON(false, "window", "ls", "-s", workspace, "--json", "--short=false")
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "no windows") {
			return nil, nil
		}
		return nil, err
	}
	windows, _ := jsonvalue.List(listing.Value("windows"))
	var rows []Pane
	for _, item := range windows {
		row, ok := item.(*jsonvalue.Object)
		if !ok {
			continue
		}
		var blocks []string
		list, _ := jsonvalue.List(row.Value("block_ids"))
		for _, block := range list {
			if jsonvalue.Truthy(block) {
				blocks = append(blocks, jsonvalue.Str(block))
			}
		}
		pane := Pane{WindowID: row.Str("window_id"), WorkspaceID: workspace}
		if len(blocks) > 0 {
			pane.PaneID = blocks[0]
		}
		if label, ok := row.Get("label"); ok && label != nil {
			text := jsonvalue.Str(label)
			pane.Label = &text
		}
		rows = append(rows, pane)
	}
	return rows, nil
}

func (p *RexProvider) ClosePane(pane string) error {
	_, err := p.Rex([]string{"block", "close", pane}, DefaultTimeoutS, false, nil)
	if err != nil && StatusOf(err) != RexNotFound {
		return err
	}
	return nil
}

func (p *RexProvider) Describe(pane string) (string, string) {
	call := func(args ...string) *jsonvalue.Object {
		text, err := p.Rex(args, DescribeS+1, false, []string{"--timeout=" + jsonvalue.FormatG(DescribeS) + "s"})
		if err != nil {
			return jsonvalue.NewObject()
		}
		object, err := ParseObject(text, func() error { return errors.New("not JSON") })
		if err != nil {
			return jsonvalue.NewObject()
		}
		return object
	}
	info := call("block", "inspect", pane, "--json")
	label := ""
	if block, ok := info.Value("block").(*jsonvalue.Object); ok {
		label = block.Str("label")
	}
	session := info.Str("session_id")
	name := ""
	if session != "" {
		rows, _ := jsonvalue.List(call("ls", "--json").Value("sessions"))
		for _, item := range rows {
			if row, ok := item.(*jsonvalue.Object); ok && row.Value("session_id") == session {
				name = row.Str("label")
				break
			}
		}
	}
	return name, label
}

func (p *RexProvider) SendText(pane, text string) error {
	info, err := p.RexJSON(false, "block", "inspect", pane, "--json")
	if err != nil {
		return err
	}
	session := info.Value("session_id")
	payload := jsonvalue.NewObject("session_id", session, "block_id", pane, "event",
		jsonvalue.NewObject("type", "paste", "payload", jsonvalue.NewObject("text", text)))
	_, err = p.Rex([]string{"api", "call", "block.event", jsonvalue.Dump(payload)}, DefaultTimeoutS, false, nil)
	if err == nil || StatusOf(err) != RexNotFound {
		return err
	}
	again, retryErr := p.RexJSON(false, "block", "inspect", pane, "--json")
	if retryErr != nil {
		return retryErr
	}
	fresh := again.Value("session_id")
	if !jsonvalue.Truthy(fresh) || jsonvalue.Eq(fresh, session) {
		return err
	}
	payload.Set("session_id", fresh)
	_, err = p.Rex([]string{"api", "call", "block.event", jsonvalue.Dump(payload)}, DefaultTimeoutS, false, nil)
	return err
}

func (p *RexProvider) SendKeys(pane string, keys ...string) error {
	for _, key := range keys {
		if _, err := p.Rex([]string{"send-key", "-b", pane, key}, DefaultTimeoutS, false, nil); err != nil {
			return err
		}
	}
	return nil
}

func (p *RexProvider) Capture(pane string, lines int) (string, error) {
	text, err := p.Rex([]string{"capture", "-b", pane, "--trim", "--unwrap"}, DefaultTimeoutS, false, nil)
	if err != nil {
		return "", err
	}
	if lines > 0 {
		all := shared.SplitLines(text)
		return strings.Join(all[max(0, len(all)-lines):], "\n"), nil
	}
	return strings.TrimRight(text, "\n"), nil
}

func (p *RexProvider) AgentState(pane string) (string, error) {
	answer, err := p.RexJSON(false, "block", "call", "-b", pane, "program_status")
	if err != nil {
		if StatusOf(err) == RexNotFound {
			return "", nil
		}
		return "", err
	}
	latest := RootStatus(answer)
	if latest == nil {
		return "", nil
	}
	return latest.Str("state"), nil
}

func (p *RexProvider) NamedAgentState(string) (string, error) { return "", nil }

func (p *RexProvider) Events(panes []string) (EventStream, error) {
	binary, err := p.Binary()
	if err != nil {
		return nil, err
	}
	stream, err := NewRexStream(panes, binary, nil, p.Running, func() {
		p.Rex([]string{"whoami", "--json"}, 10, false, nil)
	})
	if err != nil {
		return nil, err
	}
	return stream, nil
}

func (p *RexProvider) Notify(title, body, sound string, here, whole bool) {
	if here {
		fmt.Fprint(stdout, shared.OSC9(body))
		return
	}
	shared.TerminalNotice(title + ": " + body)
}

func (p *RexProvider) SidebarStatus(ids IDs, label, source, state, text string, opts StatusOptions) {
	app := source[strings.LastIndex(source, ":")+1:]
	sequence := ProgramStatus(state, text, app, opts.Record)
	if opts.Record == "" {
		fmt.Fprint(stdout, sequence)
		return
	}
	if os.Getenv("HERDR_ENV") == "1" || os.Getenv("REX_BLOCK") == "" {
		return
	}
	WriteTerminal(sequence)
}

func (p *RexProvider) PrepareNotify() { shared.RememberTerminal() }

func (p *RexProvider) ListHosts(timeout float64, env shared.Env) shared.HostListing {
	binary := FindRex(p.CLINames, env, true, true)
	if binary == "" {
		return shared.HostListing{Backend: "rex", Command: RexHostsCommand, Status: "missing",
			Error: shared.Ptr("rex not found (PATH, Rex.app)")}
	}
	var entries []string
	if env == nil {
		entries = os.Environ()
	} else {
		entries = env.Entries()
	}
	data, failed := shared.HostListingJSON(append([]string{binary}, rexHostsArgs...), "rex", RexHostsCommand, timeout,
		entries, jsonvalue.NewObject(), RexShimWithoutApp)
	if failed != nil {
		return *failed
	}
	hosts, ok := RexHostsOf(data)
	if !ok {
		return shared.HostListing{Backend: "rex", Command: RexHostsCommand, Status: "failed",
			Error: shared.Ptr(RexHostsCommand + " failed: unexpected JSON")}
	}
	return shared.HostListing{Backend: "rex", Command: RexHostsCommand, Status: "listed", Hosts: hosts}
}

func (p *RexProvider) Where(label string, ids IDs) string {
	return fmt.Sprintf("window %s (%s, block %s, session %s)", label, jsonvalue.Str(ids.Value("window_id")),
		jsonvalue.Str(ids.Value("block_id")), jsonvalue.Str(ids.Value("session_id")))
}

func (p *RexProvider) ReadHint(pane Pane, workspace string) (string, string) {
	session := pane.WorkspaceID
	if session == "" {
		session = workspace
	}
	window := pane.WindowID
	if window == "" {
		window = "None"
	}
	return "window " + window, fmt.Sprintf("rex capture -w %s -s %s", window, session)
}

func (p *RexProvider) AgentReadHint(name, machine string) string { return "lane read " + name }

func (p *RexProvider) ChildEnv() ([]KV, error) {
	if len(p.CLINames) == 0 {
		return nil, nil
	}
	binary, err := p.Binary()
	if err != nil {
		return nil, err
	}
	return []KV{{p.CLINames[0], binary}}, nil
}
