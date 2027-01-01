// Package fakes holds the test doubles of the mux suites (the Python's tests/fakes): the in-memory fake provider
// (Provider: workspaces, panes, notices and sidebar reports in memory, every call recorded), and its running form
// (state in one JSON file shared by the processes of a scenario, panes that really run their command). Tests only:
// no command imports it.
package fakes

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
	"golang.org/x/sys/unix"
)

// Pane is one fake pane.
type Pane struct {
	PaneID    string            `json:"pane_id"`
	Label     string            `json:"label"`
	Workspace string            `json:"workspace"`
	Argv      []string          `json:"argv"`
	Env       map[string]string `json:"env"`
	EnvOrder  []string          `json:"env_order"`
	Cwd       string            `json:"cwd"`
	Typed     string            `json:"typed"`
	Keys      []string          `json:"keys"`
	Screen    string            `json:"screen"`
	Agent     *string           `json:"agent"`
	Note      *string           `json:"note"`
	AgentName *string           `json:"agent_name"`
	Kind      *string           `json:"kind"`
	Steps     []string          `json:"steps"`
	Prompts   []string          `json:"prompts"`
	PID       int               `json:"pid"`
	Busy      bool              `json:"busy"`
	Instance  int               `json:"instance"`
	Stamp     *float64          `json:"stamp"`
	Anchor    string            `json:"anchor"` // the pane it was split from, in whose tab it is ("": a tab of its own)
	Side      string            `json:"side"`   // the side of Anchor it opened on: "right" or "below"
}

// Notice is one notification: title, body, sound, here, whole.
type Notice struct {
	Title, Body, Sound string
	Here, Whole        bool
}

// Report is one sidebar report.
type Report struct {
	Pane   any            `json:"pane"`
	IDs    map[string]any `json:"ids"`
	Label  string         `json:"label"`
	Source string         `json:"source"`
	State  string         `json:"state"`
	Text   string         `json:"text"`
	Record string         `json:"record"`
	Badge  string         `json:"badge"`
	Title  string         `json:"title"`
}

// Proc is a running pane's process and its output file.
type Proc struct {
	PID int    `json:"pid"`
	Out string `json:"out"`
}

// Launch is one pane opened by the running fake: its ID, argv and the env OpenPane gave it.
type Launch struct {
	Pane string            `json:"pane"`
	Argv []string          `json:"argv"`
	Env  map[string]string `json:"env"`
}

// State is what the fake keeps (the running fake shares it in a file).
type State struct {
	CapabilityFlags []string           `json:"capabilities"`
	WorkspaceList   [][2]string        `json:"workspaces"` // ID, label, in order
	Order           []string           `json:"order"`      // the panes' IDs in order
	Panes           map[string]*Pane   `json:"panes"`
	Procs           map[string]Proc    `json:"procs"`
	Launched        []Launch           `json:"launched"`
	Calls           [][]any            `json:"calls"`
	Notices         []Notice           `json:"notices"`
	Sidebar         []Report           `json:"sidebar"`
	Prepared        int                `json:"prepared"`
	Serial          int                `json:"serial"`
	Extra           map[string]float64 `json:"extra"`
}

// Provider is provider.Provider in memory (named "fake", id keys pane_id and workspace_id).
type Provider struct {
	State
	Own        string // this process's pane ID, "" outside one
	Hosts      []shared.Host
	Pending    []*provider.Event
	Streams    bool
	Drops      int
	OnDrop     func()
	Server     string
	PaneFormat string // its pane IDs: "{workspace}:p{serial}"

	statePath string // the running fake's shared file ("" in memory)
	depth     int
}

// New is a fake provider with these capabilities, its workspace ws1 labeled work.
func New(capabilities ...shared.Capability) *Provider {
	fake := &Provider{Streams: true, Server: "fake:server-1", PaneFormat: "{workspace}:p{serial}"}
	fake.WorkspaceList = [][2]string{{"ws1", "work"}}
	fake.Panes = map[string]*Pane{}
	fake.Procs = map[string]Proc{}
	fake.Serial = 1
	for _, capability := range capabilities {
		fake.CapabilityFlags = append(fake.CapabilityFlags, capability.Flag)
	}
	return fake
}

func (f *Provider) call(items ...any) { f.Calls = append(f.Calls, items) }

// Called is whether the fake recorded this call.
func (f *Provider) Called(items ...any) bool {
	f.Refresh()
	for _, call := range f.Calls {
		if fmt.Sprintf("%v", call) == fmt.Sprintf("%v", items) {
			return true
		}
	}
	return false
}

// CallsNamed is the calls of one member.
func (f *Provider) CallsNamed(name string) [][]any {
	var out [][]any
	for _, call := range f.Calls {
		if len(call) > 0 && call[0] == name {
			out = append(out, call)
		}
	}
	return out
}

func (f *Provider) pane(id string) (*Pane, error) {
	if found, ok := f.Panes[id]; ok {
		return found, nil
	}
	return nil, provider.Coded("no fake pane "+id, "pane_not_found")
}

func (f *Provider) next() int {
	serial := f.Serial
	f.Serial++
	return serial
}

func (f *Provider) format(workspace string, serial int) string {
	text := strings.ReplaceAll(f.PaneFormat, "{workspace}", workspace)
	text = strings.ReplaceAll(text, "{serial:02d}", fmt.Sprintf("%02d", serial))
	return strings.ReplaceAll(text, "{serial}", fmt.Sprint(serial))
}

// AddPane adds a pane labeled label in workspace ("" for ws1): its ID.
func (f *Provider) AddPane(label, workspace string, fields ...func(*Pane)) string {
	var id string
	f.synced(func() {
		if workspace == "" {
			workspace = "ws1"
		}
		serial := f.next()
		id = f.format(workspace, serial)
		pane := &Pane{PaneID: id, Label: label, Workspace: workspace, Instance: serial, PID: 9004242, Env: map[string]string{}}
		for _, field := range fields {
			field(pane)
		}
		f.Panes[id] = pane
		f.Order = append(f.Order, id)
	})
	return id
}

// Reuse gives the ID pane to a new pane (another instance), as Herdr reuses pane IDs.
func (f *Provider) Reuse(id, label, workspace string) string {
	if workspace == "" {
		workspace = "ws1"
	}
	if _, ok := f.Panes[id]; !ok {
		f.Order = append(f.Order, id)
	}
	f.Panes[id] = &Pane{PaneID: id, Label: label, Workspace: workspace, Instance: f.next(), PID: 9004242,
		Env: map[string]string{}}
	return id
}

// Move gives the pane a new ID (a Herdr pane moved to another tab).
func (f *Provider) Move(id string) string {
	var moved string
	f.synced(func() {
		pane := f.Panes[id]
		moved = f.format(pane.Workspace, f.next())
		delete(f.Panes, id)
		pane.PaneID = moved
		f.Panes[moved] = pane
		for index, item := range f.Order {
			if item == id {
				f.Order[index] = moved
			}
		}
		if proc, ok := f.Procs[id]; ok {
			delete(f.Procs, id)
			f.Procs[moved] = proc
		}
	})
	return moved
}

// Vanish closes the pane behind the provider's back.
func (f *Provider) Vanish(id string) {
	f.synced(func() { f.remove(id) })
}

func (f *Provider) remove(id string) {
	if _, ok := f.Panes[id]; !ok {
		return
	}
	delete(f.Panes, id)
	for index, item := range f.Order {
		if item == id {
			f.Order = append(f.Order[:index], f.Order[index+1:]...)
			break
		}
	}
}

// Has is whether the pane is there.
func (f *Provider) Has(id string) bool {
	f.Refresh()
	_, ok := f.Panes[id]
	return ok
}

// ByLabel is the first pane labeled label.
func (f *Provider) ByLabel(label string) *Pane {
	f.Refresh()
	for _, id := range f.Order {
		if f.Panes[id].Label == label {
			return f.Panes[id]
		}
	}
	return nil
}

func (f *Provider) Name() string             { return "fake" }
func (f *Provider) Label() string            { return "Fake" }
func (f *Provider) Place() string            { return "pane" }
func (f *Provider) WorkspaceMetavar() string { return "WORKSPACE" }
func (f *Provider) PaneEnv() string          { return "FAKE_PANE_ID" }
func (f *Provider) PaneNoun() string         { return "pane" }
func (f *Provider) IDKeys() []string         { return []string{"pane_id", "workspace_id"} }

func (f *Provider) Capabilities() []shared.Capability {
	var out []shared.Capability
	for _, flag := range f.CapabilityFlags {
		for _, capability := range shared.AllCapabilities {
			if capability.Flag == flag {
				out = append(out, capability)
			}
		}
	}
	return out
}

func (f *Provider) workspaceLabel(id string) (string, bool) {
	for _, row := range f.WorkspaceList {
		if row[0] == id {
			return row[1], true
		}
	}
	return "", false
}

// AddWorkspace adds a workspace.
func (f *Provider) AddWorkspace(id, label string) {
	f.synced(func() { f.WorkspaceList = append(f.WorkspaceList, [2]string{id, label}) })
}

func (f *Provider) OwnIDs() provider.IDs {
	if f.Own != "" {
		return jsonvalue.NewObject("pane_id", f.Own)
	}
	return jsonvalue.NewObject()
}

func (f *Provider) OwnWorkspace() (workspace string, err error) {
	f.synced(func() {
		f.call("own_workspace")
		if f.Own == "" {
			err = provider.Fail("not in a fake pane: pass --workspace")
			return
		}
		if pane, ok := f.Panes[f.Own]; ok {
			workspace = pane.Workspace
		} else {
			workspace = f.WorkspaceList[0][0]
		}
	})
	return
}

func (f *Provider) ResolveWorkspace(target string) (workspace string, err error) {
	f.synced(func() {
		f.call("resolve_workspace", target)
		var rows []any
		for _, row := range f.WorkspaceList {
			rows = append(rows, jsonvalue.NewObject("workspace_id", row[0], "label", row[1]))
		}
		workspace, err = provider.PickWorkspace(rows, target, "workspace_id", "fake workspace", "fake workspaces")
	})
	return
}

func (f *Provider) Workspaces() (out []provider.Workspace, err error) {
	f.synced(func() {
		f.call("workspaces")
		for _, row := range f.WorkspaceList {
			out = append(out, provider.Workspace{ID: row[0], Label: row[1]})
		}
	})
	return
}

func (f *Provider) ServerID() (string, error) {
	f.call("server_id")
	return f.Server, nil
}

func (f *Provider) PaneInstance(id string) (string, error) {
	f.call("pane_instance", id)
	if pane, ok := f.Panes[id]; ok {
		return fmt.Sprintf("fake-%d", pane.Instance), nil
	}
	return "", nil
}

func (f *Provider) OpenPane(workspace, label, cwd string, argv []string, env []provider.KV) (ids provider.IDs,
	err error) {
	f.synced(func() {
		f.call("open_pane", workspace, label)
		if _, ok := f.workspaceLabel(workspace); !ok {
			err = provider.Coded("no fake workspace "+workspace, provider.WorkspaceGone)
			return
		}
		id := f.addOpened(label, workspace, cwd, argv, env)
		ids = jsonvalue.NewObject("pane_id", id, "workspace_id", workspace)
		if f.statePath != "" {
			err = f.launch(id, cwd, argv, env)
		}
	})
	return
}

func (f *Provider) addOpened(label, workspace, cwd string, argv []string, env []provider.KV) string {
	return f.AddPane(label, workspace, func(pane *Pane) {
		pane.Argv, pane.Cwd = append([]string{}, argv...), cwd
		for _, kv := range env {
			pane.Env[kv.Key] = kv.Value
			pane.EnvOrder = append(pane.EnvOrder, kv.Key)
		}
	})
}

func (f *Provider) OpenWorkspace(workspaceLabel, label, cwd string, argv []string, env []provider.KV) (ids provider.IDs,
	err error) {
	f.synced(func() {
		f.call("open_workspace", workspaceLabel, label)
		workspace := fmt.Sprintf("ws%d", len(f.WorkspaceList)+1)
		for {
			if _, taken := f.workspaceLabel(workspace); !taken {
				break
			}
			workspace += "x"
		}
		f.AddWorkspace(workspace, workspaceLabel)
		id := f.addOpened(label, workspace, cwd, argv, env)
		ids = jsonvalue.NewObject("pane_id", id, "workspace_id", workspace)
		if f.statePath != "" {
			err = f.launch(id, cwd, argv, env)
		}
	})
	return
}

func (f *Provider) Locate(ids provider.IDs, label string) (found provider.IDs, err error) {
	f.synced(func() {
		id := jsonvalue.Str(ids.Value("pane_id"))
		f.call("locate", ids.Value("pane_id"), label)
		if pane, ok := f.Panes[id]; ok && pane.Label == label {
			found = ids.Copy()
			return
		}
		for _, other := range f.Order {
			pane := f.Panes[other]
			if pane.Label == label && other != id && label != "" {
				found = ids.Copy()
				found.Set("pane_id", other)
				found.Set("workspace_id", pane.Workspace)
				return
			}
		}
	})
	return
}

func (f *Provider) PaneAlive(id string) (alive bool, err error) {
	f.synced(func() {
		f.call("pane_alive", id)
		_, alive = f.Panes[id]
	})
	return
}

func (f *Provider) PaneBusy(id string) (busy bool, err error) {
	f.synced(func() {
		f.call("pane_busy", id)
		if pane, ok := f.Panes[id]; ok {
			busy = pane.Busy
		}
	})
	return
}

func (f *Provider) ListPanes(workspace *string) (out []provider.Pane, err error) {
	f.synced(func() {
		if workspace == nil {
			f.call("list_panes", nil)
		} else {
			f.call("list_panes", *workspace)
		}
		for _, id := range f.Order {
			pane := f.Panes[id]
			if workspace == nil || pane.Workspace == *workspace {
				label := pane.Label
				out = append(out, provider.Pane{PaneID: id, Label: &label, WorkspaceID: pane.Workspace})
			}
		}
	})
	return
}

func (f *Provider) ClosePane(id string) error {
	var proc Proc
	var running bool
	f.synced(func() {
		f.call("close_pane", id)
		proc, running = f.Procs[id]
		delete(f.Procs, id)
		f.remove(id)
	})
	if running {
		unix.Kill(-proc.PID, unix.SIGHUP)
	}
	return nil
}

func (f *Provider) Describe(id string) (name, label string) {
	f.synced(func() {
		f.call("describe", id)
		if pane, ok := f.Panes[id]; ok {
			name, _ = f.workspaceLabel(pane.Workspace)
			label = pane.Label
		}
	})
	return
}

func (f *Provider) SendText(id, text string) (err error) {
	f.synced(func() {
		f.call("send_text", id, text)
		var pane *Pane
		if pane, err = f.pane(id); err == nil {
			pane.Typed += text
		}
	})
	return
}

func (f *Provider) SendKeys(id string, keys ...string) (err error) {
	f.synced(func() {
		f.call(append([]any{"send_keys", id}, anys(keys)...)...)
		found := f.LanePane(id, nil)
		if found == nil {
			err = provider.Coded("fake send-keys failed (pane_not_found): "+id, "pane_not_found")
			return
		}
		found.Keys = append(found.Keys, keys...)
	})
	return
}

func anys(items []string) []any {
	out := make([]any, len(items))
	for index, item := range items {
		out[index] = item
	}
	return out
}

func (f *Provider) Capture(id string, lines int) (string, error) {
	if lines == 0 {
		f.call("capture", id, nil)
	} else {
		f.call("capture", id, lines)
	}
	pane, err := f.pane(id)
	if err != nil {
		return "", err
	}
	text := strings.TrimRight(pane.Screen, "\n")
	if lines > 0 {
		all := shared.SplitLines(text)
		return strings.Join(all[max(0, len(all)-lines):], "\n"), nil
	}
	return text, nil
}

func (f *Provider) AgentState(id string) (string, error) {
	f.call("agent_state", id)
	if pane, ok := f.Panes[id]; ok && pane.Agent != nil {
		return *pane.Agent, nil
	}
	return "", nil
}

func (f *Provider) NamedAgentState(name string) (string, error) {
	f.call("named_agent_state", name)
	for _, id := range f.Order {
		pane := f.Panes[id]
		if name != "" && pane.AgentName != nil && *pane.AgentName == name && pane.Agent != nil {
			return *pane.Agent, nil
		}
	}
	return "", nil
}

// Stream is the provider's pending events about its panes, in order; Next never blocks.
type Stream struct {
	fake     *Provider
	followed map[string]bool
	Waker    *provider.Waker
}

func (s *Stream) WakeOn(waker *provider.Waker) { s.Waker = waker }
func (s *Stream) Follow(panes []string) bool {
	s.followed = map[string]bool{}
	for _, pane := range panes {
		s.followed[pane] = true
	}
	return true
}
func (s *Stream) Close() {}

func (s *Stream) Next(timeout float64) (*provider.Event, error) {
	if s.fake.Drops > 0 {
		s.fake.Drops--
		if s.fake.OnDrop != nil {
			s.fake.OnDrop()
		}
		return nil, provider.Coded("fake events: the connection dropped", provider.EventsUnavailable)
	}
	for len(s.fake.Pending) > 0 {
		event := s.fake.Pending[0]
		s.fake.Pending = s.fake.Pending[1:]
		for _, pane := range event.Panes {
			if s.followed[pane] {
				return event, nil
			}
		}
	}
	return nil, nil
}

func (f *Provider) Events(panes []string) (provider.EventStream, error) {
	f.call("events", strings.Join(panes, ","))
	if !f.Streams {
		return nil, provider.Coded("fake events: no event stream here", provider.EventsUnavailable)
	}
	stream := &Stream{fake: f}
	stream.Follow(panes)
	return stream, nil
}

func (f *Provider) Notify(title, body, sound string, here, whole bool) {
	f.synced(func() {
		f.call("notify", title)
		f.Notices = append(f.Notices, Notice{title, body, sound, here, whole})
	})
}

func (f *Provider) SidebarStatus(ids provider.IDs, label, source, state, text string, opts provider.StatusOptions) {
	f.synced(func() {
		f.call("sidebar_status", state)
		plain := map[string]any{}
		for _, key := range ids.Keys() {
			plain[key] = ids.Value(key)
		}
		f.Sidebar = append(f.Sidebar, Report{ids.Value("pane_id"), plain, label, source, state, text, opts.Record,
			opts.Badge, opts.Title})
	})
}

func (f *Provider) PrepareNotify() { f.synced(func() { f.Prepared++ }) }

func (f *Provider) ListHosts(float64, shared.Env) shared.HostListing {
	return shared.HostListing{Backend: "fake", Command: "fake hosts", Status: "listed", Hosts: f.Hosts}
}

func (f *Provider) Where(label string, ids provider.IDs) string {
	return fmt.Sprintf("pane %s (%s, workspace %s)", label, jsonvalue.Str(ids.Value("pane_id")),
		jsonvalue.Str(ids.Value("workspace_id")))
}

func (f *Provider) ReadHint(pane provider.Pane, workspace string) (string, string) {
	return "pane " + pane.PaneID, "fake read " + pane.PaneID
}

func (f *Provider) AgentReadHint(name, machine string) string {
	if machine != "" {
		return "fake read " + name + " on " + machine
	}
	return "fake read " + name
}

func (f *Provider) ChildEnv() ([]provider.KV, error) {
	return []provider.KV{{Key: "FAKE_CLI", Value: "/fake/cli"}}, nil
}

// LanePane is the pane a lane name or pane ID stands for (the record's pane first), nil once it is gone.
func (f *Provider) LanePane(target string, record *jsonvalue.Object) *Pane {
	for _, candidate := range []any{record.Value("pane_id"), target} {
		if text, ok := candidate.(string); ok {
			if pane, found := f.Panes[text]; found {
				return pane
			}
		}
	}
	for _, id := range f.Order {
		if pane := f.Panes[id]; pane.AgentName != nil && *pane.AgentName == target {
			return pane
		}
	}
	return nil
}

// The running fake ----------------------------------------------------------------------------------------------

// Running is the fake over the shared state file path (create: a new one with these settings).
func Running(path, own string, create bool, capabilities ...shared.Capability) *Provider {
	fake := New(capabilities...)
	fake.statePath, fake.Own = path, own
	if create {
		fake.save()
	} else {
		fake.load()
	}
	return fake
}

func (f *Provider) load() {
	data, err := os.ReadFile(f.statePath)
	if err != nil {
		panic(err)
	}
	var state State
	if err := json.Unmarshal(data, &state); err != nil {
		panic(err)
	}
	if state.Panes == nil {
		state.Panes = map[string]*Pane{}
	}
	if state.Procs == nil {
		state.Procs = map[string]Proc{}
	}
	f.State = state
}

func (f *Provider) save() {
	data, err := json.Marshal(f.State)
	if err != nil {
		panic(err)
	}
	scratch := f.statePath + ".tmp"
	if err := os.WriteFile(scratch, data, 0o644); err != nil {
		panic(err)
	}
	if err := os.Rename(scratch, f.statePath); err != nil {
		panic(err)
	}
}

// synced runs fn with the state loaded under the file's lock and written back after it (in memory: fn alone).
func (f *Provider) synced(fn func()) {
	if f.statePath == "" || f.depth > 0 {
		f.depth++
		defer func() { f.depth-- }()
		fn()
		return
	}
	lock, err := os.OpenFile(strings.TrimSuffix(f.statePath, filepath.Ext(f.statePath))+".lock",
		os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		panic(err)
	}
	defer lock.Close()
	unix.Flock(int(lock.Fd()), unix.LOCK_EX)
	f.load()
	f.depth = 1
	defer func() {
		f.depth = 0
		f.save()
	}()
	fn()
}

// Synced runs fn on the current state under the state file's lock, and writes back what it changed.
func (f *Provider) Synced(fn func()) { f.synced(fn) }

// Refresh loads what the other processes did so far.
func (f *Provider) Refresh() *Provider {
	f.synced(func() {})
	return f
}

// Output is the pane's terminal output so far.
func (f *Provider) Output(id string) []byte {
	f.Refresh()
	out := f.Procs[id].Out
	if out == "" {
		out = filepath.Join(filepath.Dir(f.statePath), strings.ReplaceAll(id, ":", "_")+".out")
	}
	data, _ := os.ReadFile(out)
	return data
}

// PIDs is every pane process ever started.
func (f *Provider) PIDs() []int {
	data, _ := os.ReadFile(strings.TrimSuffix(f.statePath, filepath.Ext(f.statePath)) + ".pids")
	var out []int
	for _, field := range strings.Fields(string(data)) {
		var pid int
		if _, err := fmt.Sscan(field, &pid); err == nil && pid > 1 {
			out = append(out, pid)
		}
	}
	return out
}

// Cleanup kills every pane process's group and waits for its end, so that nothing writes in the state's directory once
// it returns: the groups still running after killWait.
func (f *Provider) Cleanup() []int { return KillGroups(f.PIDs()...) }

// killWait bounds KillGroups' wait for processes that got a SIGKILL (a loaded machine ends them late).
const killWait = 10 * time.Second

// KillGroups kills these process groups and waits until none of their processes runs: the groups still running after
// killWait. A SIGKILL is only sent when kill returns: its process may still end the system call it is in (#689). A
// group of 1 or less is dropped (kill(0) is the caller's own group, kill(-1) every process it may signal). On Linux an
// unreaped zombie still counts: the caller reaps its direct children in these groups (Provider.launch waits on each).
func KillGroups(groups ...int) []int {
	valid := groups[:0:0]
	for _, group := range groups {
		if group > 1 {
			valid = append(valid, group)
		}
	}
	groups = valid
	for _, group := range groups {
		unix.Kill(-group, unix.SIGKILL)
	}
	var left []int
	WaitFor(killWait, func() bool {
		left = nil
		for _, group := range groups {
			// An error is no group, or none of its processes ours to signal (macOS: only zombies left).
			if unix.Kill(-group, 0) == nil {
				left = append(left, group)
			}
		}
		return len(left) == 0
	})
	return left
}

// HangUp is the user closing the pane (not through the tool).
func (f *Provider) HangUp(id string) { f.ClosePane(id) }

// launch runs the pane's argv in its own session, its output in a file, as a multiplexer runs a window's command.
func (f *Provider) launch(id, cwd string, argv []string, env []provider.KV) error {
	out := filepath.Join(filepath.Dir(f.statePath), strings.ReplaceAll(id, ":", "_")+".out")
	handle, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer handle.Close()
	var inherited []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if os.Getenv("FAKE_FRESH_SHELL") != "" && (strings.HasPrefix(key, "LOOMATIC_LANE") ||
			strings.HasPrefix(key, "DOTFILES_LANE") || strings.HasPrefix(key, "GIT_CONFIG_")) {
			continue
		}
		inherited = append(inherited, entry)
	}
	for _, kv := range env {
		inherited = append(inherited, kv.Key+"="+kv.Value)
	}
	inherited = append(inherited, "FAKE_PANE_ID="+id, "FAKE_RUNNING_STATE="+f.statePath)
	null, _ := os.Open(os.DevNull)
	defer null.Close()
	command := exec.Command(argv[0], argv[1:]...)
	command.Dir, command.Env = cwd, inherited
	command.Stdin, command.Stdout, command.Stderr = null, handle, handle
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := command.Start(); err != nil {
		return err
	}
	go command.Wait()
	pid := command.Process.Pid
	f.Procs[id] = Proc{pid, out}
	launched := Launch{Pane: id, Argv: append([]string{}, argv...), Env: map[string]string{}}
	for _, kv := range env {
		launched.Env[kv.Key] = kv.Value
	}
	f.Launched = append(f.Launched, launched)
	f.Panes[id].PID = pid
	pids, err := os.OpenFile(strings.TrimSuffix(f.statePath, filepath.Ext(f.statePath))+".pids",
		os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err == nil {
		fmt.Fprintf(pids, "%d\n", pid)
		pids.Close()
	}
	return nil
}

// WaitFor polls until check is true or timeout passes: whether it became true.
func WaitFor(timeout time.Duration, check func() bool) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if check() {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return check()
}
