package lane

// tests/fakes/fake_provider.py's lane half (mux_provider.LaneProvider) over the in-memory fakes.Provider, and
// test_lane_generic.py's Engine: the lane engine in process on one backend name with the fake standing in for it.

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// fakeLane is the fake provider as a lane backend named name.
type fakeLane struct {
	ownSession string                       // the agent session its own pane carries ("" for none, as on Rex)
	sessions   map[string]*jsonvalue.Object // the agent sessions other panes carry, by pane
	AskS       float64                      // how long ShellPID takes to answer (past a caller's timeout: unresponsive, once that is over)
	byVariable bool                         // its own pane is the one the caller's variable names, as Rex tells it (else always Own)
	*fakes.Provider
	name, label, paneEnv string
	ListingS             float64 // how long Panes takes to list (past a caller's timeout: unresponsive)

	// A test's stand-ins for one member (mock.patch.object): each nil for the fake's own; each runs outside mu, so it
	// may call the fake (opened, a field setter of a new pane, runs under it).
	onLook         func(lane string, restore bool, record *jsonvalue.Object) Look
	onSubmit       func(lane, text string) (*string, string, string)
	onServerID     func() (string, error)
	onPaneInstance func(pane string) (string, error)
	onNotice       func(title, body string) string // why a notice was not shown ("" when it was)
	opened         func(*fakes.Pane)               // fields every pane OpenLane adds gets
	onWaitState    func(target string, until []string, timeoutMS int) (string, string)
	onPanes        func() []*jsonvalue.Object // Panes' rows, as a test writes them (malformed ones included)
	onEvents       func(panes []string) (provider.EventStream, error)
	splitFails     bool // SplitLane fails
	virtual        bool // on a virtual engine: its streams' Next waits on the bubble's clock (waitingStream)

	// onStartAgent: the harness as it starts (outside the lock), e.g. what Pi writes before it is ready (#644)
	onStartAgent func(name string, env [][2]string)

	// mu is the fake's one lock (#517, #519): a background run reads and writes the fake's state (its panes, their
	// order, its workspaces, calls, notices, sidebar reports and pending events) while the test's goroutine changes it
	// beside the run. Every member of fakeLane that touches that state holds it (a Lock statement of its own body,
	// released on every path), and under it calls only the embedded Provider's members and fakeLane's unlocked
	// helpers, never another member that takes it (a sync.Mutex does not re-enter); a stand-in it runs is read under
	// it and run after it. Tests go through these members (paneView, setPane, callList, noticeList...).
	// TestTheLaneFakeHoldsOneLock checks all of it on the type-checked source.
	mu sync.Mutex
}

// Events is the fake's event stream (its Next under the lock), or the test's stand-in.
func (f *fakeLane) Events(panes []string) (provider.EventStream, error) {
	f.mu.Lock()
	if onEvents := f.onEvents; onEvents != nil {
		f.record("events", strings.Join(panes, ","))
		f.mu.Unlock()
		return onEvents(panes)
	}
	stream, err := f.Provider.Events(panes)
	virtual := f.virtual
	f.mu.Unlock()
	if err != nil {
		return stream, err
	}
	locked := &lockedStream{Stream: stream.(*fakes.Stream), fake: f}
	if virtual {
		return &waitingStream{locked}, nil
	}
	return locked, nil
}

// lockedStream is the fake's event stream under the fake's lock: Next takes a pending event, or a dropped
// connection, holding it, and runs the drop's OnDrop (a test's, which may change panes) after it lets it go.
type lockedStream struct {
	*fakes.Stream
	fake *fakeLane
}

func (s *lockedStream) Follow(panes []string) bool {
	s.fake.mu.Lock()
	defer s.fake.mu.Unlock()
	return s.Stream.Follow(panes)
}

func (s *lockedStream) Next(timeout float64) (*provider.Event, error) {
	s.fake.mu.Lock()
	onDrop, dropping := s.fake.OnDrop, s.fake.Drops > 0
	if dropping {
		s.fake.OnDrop = nil
	}
	event, err := s.Stream.Next(timeout)
	if dropping {
		s.fake.OnDrop = onDrop
	}
	s.fake.mu.Unlock()
	if dropping && onDrop != nil {
		onDrop()
	}
	return event, err
}

func (f *fakeLane) ServerID() (string, error) {
	f.mu.Lock()
	if onServerID := f.onServerID; onServerID != nil {
		f.record("server_id")
		f.mu.Unlock()
		return onServerID()
	}
	defer f.mu.Unlock()
	return f.Provider.ServerID()
}

func (f *fakeLane) PaneInstance(pane string) (string, error) {
	f.mu.Lock()
	if onPaneInstance := f.onPaneInstance; onPaneInstance != nil {
		f.record("pane_instance", pane)
		f.mu.Unlock()
		return onPaneInstance(pane)
	}
	defer f.mu.Unlock()
	return f.Provider.PaneInstance(pane)
}

func (f *fakeLane) Name() string    { return f.name }
func (f *fakeLane) Label() string   { return f.label }
func (f *fakeLane) PaneEnv() string { return f.paneEnv }

// record adds a call to the fake's calls; its callers hold mu.
func (f *fakeLane) record(items ...any) { f.Calls = append(f.Calls, items) }

func strPtr(text string) *string { return &text }

func deref(text *string) string {
	if text == nil {
		return ""
	}
	return *text
}

// AddLane is a pane whose agent is lane, already started: its pane ID.
func (f *fakeLane) AddLane(lane, agent, workspace string, fields ...func(*fakes.Pane)) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Provider.AddPane(lane, workspace, append([]func(*fakes.Pane){func(pane *fakes.Pane) {
		pane.Agent, pane.AgentName = strPtr(agent), strPtr(lane)
	}}, fields...)...)
}

func (f *fakeLane) Unresponsive() string   { return "fake_unresponsive" }
func (f *fakeLane) RestoresIdentity() bool { return false }

func (f *fakeLane) OwnPane() (*jsonvalue.Object, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("own_pane")
	id := f.Own
	if f.byVariable {
		id = os.Getenv(f.paneEnv)
	}
	pane, ok := f.Provider.Panes[id]
	if !ok {
		return nil, provider.Fail("cannot find your own fake pane: pass --workspace")
	}
	own := jsonvalue.NewObject("pane_id", pane.PaneID, "tab_id", nil, "workspace_id", pane.Workspace, "label", pane.Label)
	if f.ownSession != "" {
		own.Set("agent_session", jsonvalue.NewObject("value", f.ownSession))
	}
	return own, nil
}

func (f *fakeLane) Panes(timeout *float64) ([]*jsonvalue.Object, error) {
	f.mu.Lock()
	if timeout == nil {
		f.record("panes", false, nil)
	} else {
		f.record("panes", false, *timeout)
	}
	if timeout != nil && f.ListingS > *timeout {
		f.mu.Unlock()
		return nil, provider.Coded("fake pane list failed (fake_unresponsive)", "fake_unresponsive")
	}
	if onPanes := f.onPanes; onPanes != nil {
		f.mu.Unlock()
		return onPanes(), nil
	}
	defer f.mu.Unlock()
	var out []*jsonvalue.Object
	for _, id := range f.Order {
		row := jsonvalue.NewObject("pane_id", id, "label", f.Provider.Panes[id].Label, "workspace_id",
			f.Provider.Panes[id].Workspace)
		if id == f.Own && f.ownSession != "" {
			row.Set("agent_session", jsonvalue.NewObject("value", f.ownSession))
		}
		if session := f.sessions[id]; session != nil {
			row.Set("agent_session", session)
		}
		out = append(out, row)
	}
	return out, nil
}

func (f *fakeLane) Look(lane string, restore bool, record *jsonvalue.Object) Look {
	if f.onLook != nil {
		return f.onLook(lane, restore, record)
	}
	return f.look(lane, restore, record)
}

func (f *fakeLane) look(lane string, restore bool, record *jsonvalue.Object) Look {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("look", lane)
	pane := f.Provider.LanePane(lane, record)
	if pane == nil {
		return Look{Error: "agent_not_found"}
	}
	state := deref(pane.Agent)
	if state == "" {
		state = "unknown"
	}
	return Look{Pane: pane.PaneID, State: state, Note: deref(pane.Note)}
}

func (f *fakeLane) LookTime(pane string) *float64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	if found, ok := f.Provider.Panes[pane]; ok {
		return found.Stamp
	}
	return nil
}

func (f *fakeLane) RestoreIdentity(string, *jsonvalue.Object) bool { return false }

func (f *fakeLane) AgentName(pane string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	found, ok := f.Provider.Panes[pane]
	if !ok {
		return "", provider.Coded("no fake pane "+pane, "pane_not_found")
	}
	return deref(found.AgentName), nil
}

func (f *fakeLane) NamedAgent(name string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, id := range f.Order {
		if pane := f.Provider.Panes[id]; pane.AgentName != nil && *pane.AgentName == name {
			return id
		}
	}
	return ""
}

func (f *fakeLane) WaitState(target string, until []string, timeoutMS int) (string, string) {
	if f.onWaitState != nil {
		return f.onWaitState(target, until, timeoutMS)
	}
	return f.waitState(target, until, timeoutMS)
}

func (f *fakeLane) waitState(target string, until []string, timeoutMS int) (string, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if until == nil {
		f.record("wait_state", target, nil)
	} else {
		f.record("wait_state", target, strings.Join(until, ","))
	}
	pane := f.Provider.LanePane(target, nil)
	if pane == nil {
		return "", "pane_gone"
	}
	wanted := until
	if wanted == nil {
		wanted = []string{"idle", "done"}
	}
	for {
		state := deref(pane.Agent)
		if contains(wanted, state) || (state == "blocked" && contains(wanted, "working")) {
			if state == "blocked" {
				return state, deref(pane.Note)
			}
			if until == nil && deref(pane.Note) != "" {
				return "failed", deref(pane.Note)
			}
			return state, ""
		}
		if len(pane.Steps) == 0 {
			return "", "timeout"
		}
		pane.Agent, pane.Steps = strPtr(pane.Steps[0]), pane.Steps[1:]
	}
}

func (f *fakeLane) Submit(lane, text string) (*string, string, string) {
	if f.onSubmit != nil {
		return f.onSubmit(lane, text)
	}
	return f.submit(lane, text)
}

func (f *fakeLane) submit(lane, text string) (*string, string, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("submit", lane)
	pane := f.Provider.LanePane(lane, nil)
	if pane == nil {
		return strPtr(fmt.Sprintf("%s lane %s: the prompt failed (agent_not_found). Inspect the lane and its pane.", f.label,
			lane)), "", ""
	}
	if deref(pane.Agent) == "blocked" {
		return strPtr(fmt.Sprintf("%s lane %s is waiting on a dialog, nothing was sent. Read the dialog in full.", f.label,
			lane)), "", ""
	}
	pane.Prompts = append(pane.Prompts, text)
	pane.Typed += text
	if len(pane.Steps) > 0 {
		pane.Agent, pane.Steps = strPtr(pane.Steps[0]), pane.Steps[1:]
	} else {
		pane.Agent = strPtr("working")
	}
	if *pane.Agent == "blocked" {
		return nil, "", "blocked"
	}
	return nil, "", "working"
}

func (f *fakeLane) ScreenText(lane string, lines int) (*string, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	pane := f.Provider.LanePane(lane, nil)
	if pane == nil {
		return nil, "agent_not_found"
	}
	text := strings.TrimRight(pane.Screen, "\n")
	if lines > 0 {
		all := shared.SplitLines(text)
		return strPtr(strings.Join(all[max(0, len(all)-lines):], "\n") + "\n"), ""
	}
	return strPtr(text + "\n"), ""
}

func (f *fakeLane) ScreenLines(name string) []string {
	text, _ := f.ScreenText(name, 0)
	if text == nil {
		return nil
	}
	out := []string{}
	for _, line := range shared.SplitLines(*text) {
		if strings.TrimSpace(line) != "" {
			out = append(out, strings.Join(strings.Fields(line), " "))
		}
	}
	return out
}

func (f *fakeLane) LaneSendKeys(target string, keys ...string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Provider.SendKeys(target, keys...)
}

func (f *fakeLane) ShellPID(pane string, timeout *float64) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.AskS > 0 {
		f.record("shell_pid", pane)
		if timeout != nil && f.AskS > *timeout {
			time.Sleep(seconds(*timeout)) // sleep virtual: a multiplexer that hangs
			return 0, provider.Coded("fake process failed (fake_unresponsive)", "fake_unresponsive")
		}
		time.Sleep(seconds(f.AskS)) // sleep virtual: a slow one
	}
	found, ok := f.Provider.Panes[pane]
	if !ok {
		return 0, provider.Coded("no fake pane "+pane, "pane_not_found")
	}
	return found.PID, nil
}

func (f *fakeLane) OpenLane(name, workspace, cwd string, created *jsonvalue.Object, movedCwd bool, env [][2]string,
	argv []string, generation string) (*jsonvalue.Object, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("open_lane", name, workspace)
	var pane string
	if created.Len() > 0 {
		root, _ := created.Value("root_pane").(*jsonvalue.Object)
		pane, _ = root.Value("pane_id").(string)
		if found, ok := f.Provider.Panes[pane]; ok {
			found.Label = name
		} else {
			return nil, provider.Coded("no fake pane "+pane, "pane_not_found")
		}
	} else {
		known := false
		for _, row := range f.WorkspaceList {
			known = known || row[0] == workspace
		}
		if !known {
			return nil, provider.Coded("no fake workspace "+workspace, "workspace_not_found")
		}
		pane = f.Provider.AddPane(name, workspace, func(found *fakes.Pane) {
			if f.opened != nil {
				f.opened(found)
			}
			found.Argv, found.Cwd = append([]string{}, argv...), cwd
			for _, pair := range env {
				found.Env[pair[0]] = pair[1]
			}
		})
	}
	return jsonvalue.NewObject("tab", jsonvalue.NewObject("tab_id", "tab-"+pane), "root_pane", jsonvalue.NewObject("pane_id", pane)), nil
}

// SplitLane is the lane's pane on side of anchor, in anchor's tab.
func (f *fakeLane) SplitLane(name, anchor, side, workspace, cwd string, env [][2]string, argv []string,
	generation string) (*jsonvalue.Object, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("split_lane", name, side, anchor)
	if f.splitFails {
		return nil, provider.Coded("fake split failed (injected_failure)", "injected_failure")
	}
	beside, ok := f.Provider.Panes[anchor]
	if !ok || beside.Workspace != workspace {
		return nil, provider.Coded("no fake pane "+anchor+" in "+workspace, "pane_not_found")
	}
	pane := f.Provider.AddPane(name, workspace, func(found *fakes.Pane) {
		if f.opened != nil {
			f.opened(found)
		}
		found.Argv, found.Cwd, found.Anchor, found.Side = append([]string{}, argv...), cwd, anchor, side
		for _, pair := range env {
			found.Env[pair[0]] = pair[1]
		}
	})
	return jsonvalue.NewObject("tab", jsonvalue.NewObject("tab_id", f.tabOf(pane)), "root_pane",
		jsonvalue.NewObject("pane_id", pane)), nil
}

// tabOf is the tab holding pane: its own, or that of the pane it was split from; its callers hold mu.
func (f *fakeLane) tabOf(pane string) string {
	for found := f.Provider.Panes[pane]; found != nil && found.Anchor != ""; found = f.Provider.Panes[pane] {
		pane = found.Anchor
	}
	return "tab-" + pane
}

func (f *fakeLane) StartAgent(name, kind, pane string, env [][2]string, argv []string) error {
	if f.onStartAgent != nil {
		f.onStartAgent(name, env)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("start_agent", name, kind, pane)
	found, ok := f.Provider.Panes[pane]
	if !ok {
		return provider.Coded("no fake pane "+pane, "pane_not_found")
	}
	found.AgentName, found.Kind, found.Argv = strPtr(name), strPtr(kind), append([]string{}, argv...)
	for _, pair := range env {
		found.Env[pair[0]] = pair[1]
	}
	if deref(found.Agent) == "" {
		found.Agent = strPtr("idle")
	}
	if *found.Agent == "blocked" {
		note := deref(found.Note)
		if note == "" {
			note = "blocked"
		}
		return provider.Coded(fmt.Sprintf("%s stopped on a dialog (%s) (agent_not_ready)", name, note), "agent_not_ready")
	}
	return nil
}

func (f *fakeLane) CloseLane(pane string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("close_lane", pane)
	if _, ok := f.Provider.Panes[pane]; !ok {
		return provider.Coded("fake pane close failed (pane_not_found)", "pane_not_found")
	}
	f.Provider.Vanish(pane)
	return nil
}

func (f *fakeLane) Notice(title, body string, sound bool, timeout *float64) (string, error) {
	if f.onNotice != nil {
		return f.onNotice(title, body), nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("notice", title)
	tone := ""
	if sound {
		tone = "request"
	}
	f.Notices = append(f.Notices, fakes.Notice{Title: title, Body: body, Sound: tone})
	return "", nil
}

func (f *fakeLane) EventsUnavailableReason() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Streams {
		return ""
	}
	return "no fake event stream here"
}

func (f *fakeLane) CheckEvents() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.Streams {
		return provider.Coded("no fake event stream here", provider.EventsUnavailable)
	}
	return nil
}

func (f *fakeLane) WorkspaceLabel(workspace string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, row := range f.WorkspaceList {
		if row[0] == workspace {
			return row[1]
		}
	}
	return ""
}

// The embedded Provider's members that read or write its state, each under mu (#519): the engine's provider calls
// and a test's pane changes (AddPane, Reuse, Move, Vanish...) beside a background run. Its state-free members (Place,
// IDKeys, Capabilities, Where, ChildEnv...: statelessProviderMembers) stay promoted.

func (f *fakeLane) OwnIDs() provider.IDs {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Provider.OwnIDs()
}

func (f *fakeLane) OwnWorkspace() (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Provider.OwnWorkspace()
}

func (f *fakeLane) ResolveWorkspace(target string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Provider.ResolveWorkspace(target)
}

func (f *fakeLane) Workspaces() ([]provider.Workspace, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Provider.Workspaces()
}

func (f *fakeLane) OpenPane(workspace, label, cwd string, argv []string, env []provider.KV) (provider.IDs, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Provider.OpenPane(workspace, label, cwd, argv, env)
}

func (f *fakeLane) OpenWorkspace(workspaceLabel, label, cwd string, argv []string, env []provider.KV) (provider.IDs,
	error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Provider.OpenWorkspace(workspaceLabel, label, cwd, argv, env)
}

func (f *fakeLane) Locate(ids provider.IDs, label string) (provider.IDs, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Provider.Locate(ids, label)
}

func (f *fakeLane) PaneAlive(pane string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Provider.PaneAlive(pane)
}

func (f *fakeLane) PaneBusy(pane string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Provider.PaneBusy(pane)
}

func (f *fakeLane) ListPanes(workspace *string) ([]provider.Pane, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Provider.ListPanes(workspace)
}

func (f *fakeLane) ClosePane(pane string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Provider.ClosePane(pane)
}

func (f *fakeLane) Describe(pane string) (string, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Provider.Describe(pane)
}

func (f *fakeLane) SendText(pane, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Provider.SendText(pane, text)
}

func (f *fakeLane) SendKeys(pane string, keys ...string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Provider.SendKeys(pane, keys...)
}

func (f *fakeLane) Capture(pane string, lines int) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Provider.Capture(pane, lines)
}

func (f *fakeLane) AgentState(pane string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Provider.AgentState(pane)
}

func (f *fakeLane) NamedAgentState(name string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Provider.NamedAgentState(name)
}

func (f *fakeLane) Notify(title, body, sound string, here, whole bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Provider.Notify(title, body, sound, here, whole)
}

func (f *fakeLane) SidebarStatus(ids provider.IDs, label, source, state, text string, opts provider.StatusOptions) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Provider.SidebarStatus(ids, label, source, state, text, opts)
}

func (f *fakeLane) PrepareNotify() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Provider.PrepareNotify()
}

func (f *fakeLane) ListHosts(timeout float64, env shared.Env) shared.HostListing {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Provider.ListHosts(timeout, env)
}

func (f *fakeLane) AddPane(label, workspace string, fields ...func(*fakes.Pane)) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Provider.AddPane(label, workspace, fields...)
}

func (f *fakeLane) Reuse(pane, label, workspace string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Provider.Reuse(pane, label, workspace)
}

func (f *fakeLane) Move(pane string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Provider.Move(pane)
}

func (f *fakeLane) Vanish(pane string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Provider.Vanish(pane)
}

func (f *fakeLane) AddWorkspace(id, label string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Provider.AddWorkspace(id, label)
}

func (f *fakeLane) Has(pane string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Provider.Has(pane)
}

func (f *fakeLane) ByLabel(label string) *fakes.Pane {
	f.mu.Lock()
	defer f.mu.Unlock()
	return copyPane(f.Provider.ByLabel(label))
}

func (f *fakeLane) LanePane(target string, record *jsonvalue.Object) *fakes.Pane {
	f.mu.Lock()
	defer f.mu.Unlock()
	return copyPane(f.Provider.LanePane(target, record))
}

func (f *fakeLane) Called(items ...any) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Provider.Called(items...)
}

func (f *fakeLane) CallsNamed(name string) [][]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Provider.CallsNamed(name)
}

func (f *fakeLane) Synced(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Provider.Synced(fn)
}

func (f *fakeLane) Refresh() *fakes.Provider {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Provider.Refresh()
}

func (f *fakeLane) Output(pane string) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Provider.Output(pane)
}

func (f *fakeLane) PIDs() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Provider.PIDs()
}

func (f *fakeLane) Cleanup() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Provider.Cleanup()
}

func (f *fakeLane) HangUp(pane string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Provider.HangUp(pane)
}

// The test's own access to the fake's panes and calls, each under mu: a copy to read, a change made holding it.

// copyPane is a copy of pane (nil for nil) that shares nothing the fake changes later.
func copyPane(pane *fakes.Pane) *fakes.Pane {
	if pane == nil {
		return nil
	}
	copied := *pane
	copied.Argv = append([]string(nil), pane.Argv...)
	copied.EnvOrder = append([]string(nil), pane.EnvOrder...)
	copied.Keys = append([]string(nil), pane.Keys...)
	copied.Steps = append([]string(nil), pane.Steps...)
	copied.Prompts = append([]string(nil), pane.Prompts...)
	if pane.Env != nil {
		copied.Env = make(map[string]string, len(pane.Env))
		for key, value := range pane.Env {
			copied.Env[key] = value
		}
	}
	return &copied
}

// paneView is a copy of the pane by ID (nil once it is gone).
func (f *fakeLane) paneView(pane string) *fakes.Pane {
	f.mu.Lock()
	defer f.mu.Unlock()
	return copyPane(f.Provider.Panes[pane])
}

// setPane runs change on the pane by ID holding the lock (change must not call the fake): whether the pane is there.
func (f *fakeLane) setPane(pane string, change func(*fakes.Pane)) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	found, ok := f.Provider.Panes[pane]
	if ok {
		change(found)
	}
	return ok
}

// paneCount is how many panes the fake has.
func (f *fakeLane) paneCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.Provider.Panes)
}

// callList is a copy of the fake's calls so far.
func (f *fakeLane) callList() [][]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]any(nil), f.Calls...)
}

// resetCalls forgets the fake's calls so far.
func (f *fakeLane) resetCalls() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls = nil
}

// noticeList is a copy of the notices the fake showed so far (Notice and Notify add them during a run).
func (f *fakeLane) noticeList() []fakes.Notice {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakes.Notice(nil), f.Notices...)
}

// resetNotices forgets the fake's notices so far.
func (f *fakeLane) resetNotices() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Notices = nil
}

// sidebarList is a copy of the sidebar reports the fake got so far (SidebarStatus adds them during a run).
func (f *fakeLane) sidebarList() []fakes.Report {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakes.Report(nil), f.Sidebar...)
}

var _ LaneBackend = (*fakeLane)(nil)

// paneEnvOf is each backend's own variable for the caller's pane.
var paneEnvOf = map[string]string{"rex": "REX_BLOCK", "herdr": "HERDR_PANE_ID"}

// engine is the lane engine on one backend name with the fake as that backend (test_lane_generic.Engine).
type engine struct {
	t    *testing.T
	name string
	base string
	fake *fakeLane
	ps   *fakeProcesses // what a listener's liveness is judged by
	// virtual: the engine runs in a synctest bubble (eachBackendVirtual), on its fake clock; watchers: the file
	// watchers its runs opened there (virtual_test.go)
	virtual  bool
	watchers *wakes
	// running: its background runs still going (e.run refuses to run beside one: Main's state is the process's)
	running atomic.Int32
	// unblocks: what frees its runs, run before a background run is joined (unblock)
	mu       sync.Mutex
	unblocks []func()
	// onRefuse: what a refused run does instead of failing the test (refuse)
	onRefuse func(why string)
}

// newFakeProvider is the in-memory fake of backend name.
func newFakeProvider(name string) *fakeLane {
	return &fakeLane{Provider: fakes.New(shared.Capabilities[name]...), name: name, label: shared.BackendLabels[name],
		paneEnv: paneEnvOf[name]}
}

func newEngine(t *testing.T, name string) *engine {
	inEngineLayer(t)
	base := t.TempDir()
	fake := newFakeProvider(name)
	if name == "rex" {
		fake.PaneFormat = "block:{serial:02d}"
	}
	fake.Own = fake.AddPane("coordinator", "")
	for _, seam := range shared.Seams["lane"] {
		for _, variable := range seam.PaneEnv {
			unsetenv(t, variable)
		}
	}
	for _, variable := range []string{"REX_SESSION", "LOOMUX_BACKEND", "CODEX_THREAD_ID", "CLAUDE_CODE_SESSION_ID",
		"ANTIGRAVITY_CONVERSATION_ID", "LANE_SUB", "LOOMATIC_LANE", "LANE_MAX_DEPTH"} {
		unsetenv(t, variable)
	}
	os.MkdirAll(base+"/home", 0o755)
	os.MkdirAll(base+"/bin", 0o755)
	t.Setenv("LANE_HEAVY_DIR", base+"/home/lane-heavy")
	// A lane cap no engine test reaches: the default is the machine's cores / 1.5 (2 on CI's runner, #614).
	t.Setenv("LANE_HEAVY_LANE_BUDGET", "50")
	t.Setenv(paneEnvOf[name], fake.Own)
	t.Setenv("XDG_STATE_HOME", base+"/state")
	t.Setenv("XDG_CONFIG_HOME", base+"/config")
	t.Setenv("HOME", base+"/home")
	writeScript(t, base+"/bin/claude", "#!/bin/sh\necho '{\"loggedIn\": true, \"authMethod\": \"claude.ai\"}'\n")
	t.Setenv("PATH", gokit.SystemPath(base+"/bin"))
	before := newBackend
	newBackend = func(string) LaneBackend { return fake }
	dial := dialStream // no engine test reaches another machine: farBox answers as one
	dialStream = func(target Target, _ int) (*streamCall, error) { return nil, Fail("%s: no such machine", target.Label) }
	// Nor does it detach a copy of its program: that is this test binary, whose copy would run the tests again, and theirs
	// in turn. A test that means to detach sets its own.
	detach, supervise, listen, forward := sharedDetach, startSupervisor, runKeptListener, forwardArgv
	sharedDetach = func(bool) (bool, error) { return false, Fail("an engine test detaches nothing") }
	startSupervisor = func([]string, []string, string) (int, <-chan struct{}, error) {
		return 0, nil, Fail("an engine test starts no supervisor")
	}
	runKeptListener = func(string) keptRun {
		return keptRun{1, "lane subscribe: refused: an engine test runs no listener\n", 0}
	}
	forwardArgv = func(target Target, iface int) []string {
		if target.Local {
			return []string{"/bin/sh", "-c", "echo an engine test forwards to no copy of itself >&2; exit 2"}
		}
		return forward(target, iface)
	}
	t.Cleanup(func() {
		newBackend, dialStream, sharedDetach, startSupervisor = before, dial, detach, supervise
		runKeptListener, forwardArgv = listen, forward
		resetCtx()
	})
	return &engine{t: t, name: name, base: base, fake: fake, ps: liveProcesses(t)}
}

// fakeProcesses are the processes a listener's liveness is judged by (processRows), as a test sets them: this one, a
// listener whose parent is its consumer, and the fake panes' program (pid 9004242), the consumer below it.
//
// Its rows stand beside this process's own and its parent's, whose pids are the OS's: every other pid is above any real
// one (realPIDMax), or a run that got a fixture's pid would overwrite that row with its own (#621). setRow refuses one.
type fakeProcesses struct {
	refuse func(why string)
	mu     sync.Mutex
	rows   map[int64]processRow
	deaf   bool  // ps does not answer
	fail   int64 // nor when asked only of this pid
}

// realPIDMax is the highest pid an OS gives a process: Linux's PID_MAX_LIMIT (2^22; macOS stops at 99999).
const realPIDMax = 1 << 22

// couldBeReal is whether pid, one a fixture chose, could be that of a process of this machine: neither this process nor
// its parent, which are real on purpose, nor init, none or a pid above realPIDMax.
func couldBeReal(pid int64) bool {
	return pid > 1 && pid <= realPIDMax && pid != int64(os.Getpid()) && pid != int64(os.Getppid())
}

// liveProcesses stands the fake processes in for ps and for the OS's process events (none ends by itself).
func liveProcesses(t *testing.T) *fakeProcesses {
	own, parent := int64(os.Getpid()), int64(os.Getppid())
	f := &fakeProcesses{refuse: func(why string) { t.Error(why) }}
	f.rows = map[int64]processRow{own: {parent, 0, 0, 1000, "/x/bin/lane subscribe --mine --json"},
		parent: {9004242, 0, 0, 900, "harness"}, 9004242: {1, 0, 9004242, 800, "zsh"}}
	rows, exited := processRows, anyExited
	t.Cleanup(func() { processRows, anyExited = rows, exited })
	processRows, anyExited = f.rowsOf, func(...liveProcess) <-chan struct{} { return make(chan struct{}) }
	return f
}

func (f *fakeProcesses) rowsOf(pids ...int64) (map[int64]processRow, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	found := map[int64]processRow{}
	for pid, row := range f.rows {
		if len(pids) == 0 || slices.Contains(pids, pid) {
			found[pid] = row
		}
	}
	return found, !f.deaf && !(f.fail != 0 && slices.Equal(pids, []int64{f.fail}))
}

// failing makes ps not answer when asked only of pid (0: it answers again).
func (f *fakeProcesses) failing(pid int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail = pid
}

// setRow makes pid the process row (nil: it ended).
func (f *fakeProcesses) setRow(pid int64, row *processRow) {
	named := []int64{pid}
	if row != nil {
		named = append(named, row.parent, row.group, row.front)
	}
	if at := slices.IndexFunc(named, couldBeReal); at >= 0 {
		f.refuse(fmt.Sprintf("the fake process %d names the pid %d, which a real process can have, this one too: take one above %d",
			pid, named[at], realPIDMax))
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if row == nil {
		delete(f.rows, pid)
		return
	}
	f.rows[pid] = *row
}

// #621: a fixture whose pid a real process can have fails on every run, not only on the one that gets that pid.
func TestAFakeProcessTakesNoPidARealProcessCanHave(t *testing.T) {
	f, own, parent := liveProcesses(t), int64(os.Getpid()), int64(os.Getppid())
	var why string
	f.refuse = func(told string) { why = told }
	free := int64(4242) // neither this process's nor its parent's
	for free == own || free == parent {
		free++
	}
	for _, item := range []struct {
		name    string
		pid     int64
		row     *processRow
		refused bool
	}{
		{"its pid", free, &processRow{1, 0, 0, 900, "zsh"}, true},
		{"the pid of one that ended", free, nil, true},
		{"its parent", own, &processRow{free, 0, 0, 900, "zsh"}, true},
		{"its group", own, &processRow{parent, free, 0, 900, "zsh"}, true},
		{"its terminal's foreground group", own, &processRow{parent, 0, free, 900, "zsh"}, true},
		{"the highest real pid", realPIDMax, nil, true},
		{"the first above it", realPIDMax + 1, &processRow{9004242, realPIDMax + 1, -1, 900, "zsh"}, false},
		{"this process below its parent", own, &processRow{parent, own, parent, 900, "zsh"}, false},
		{"init's child", parent, &processRow{1, 0, 0, 900, "zsh"}, false},
	} {
		why = ""
		if f.setRow(item.pid, item.row); (why != "") != item.refused {
			t.Errorf("%s: refused %q, want %v", item.name, why, item.refused)
		}
	}
}

// unsetenv drops a variable for the test, restored after it.
func unsetenv(t *testing.T, key string) {
	t.Setenv(key, "")
	os.Unsetenv(key)
}

// run is one `lane` command line in process: (exit status, stdout, stderr). Never beside a background run of the
// engine: Main swaps the package's stdout and stderr and sets its context, one per process.
func (e *engine) run(argv ...string) (int, string, string) {
	e.t.Helper()
	if beside := e.beside(argv); beside != "" {
		e.refuse(beside)
		return -1, "", beside
	}
	return e.main(argv...)
}

// refuse fails the test for why (onRefuse, when set, takes it instead: the guard's own test).
func (e *engine) refuse(why string) {
	e.t.Helper()
	if e.onRefuse != nil {
		e.onRefuse(why)
		return
	}
	e.t.Fatal(why)
}

// beside is why argv cannot run now: a background run of this engine still goes ("" when none does).
func (e *engine) beside(argv []string) string {
	if running := e.running.Load(); running > 0 {
		return fmt.Sprintf("lane %v run while %d background run(s) of this engine go: Main's state is one per process",
			argv, running)
	}
	return ""
}

// resetsCtx is whether helper, an engine helper that resets the package's context (resetCtx, loadConfig), may run now:
// never beside a background run of the engine, which reads that context on its own goroutine (a data race under
// -race, #533's go-loomux-lane-race run 51876844549); refused, it is false.
func (e *engine) resetsCtx(helper string) bool {
	e.t.Helper()
	if running := e.running.Load(); running > 0 {
		e.refuse(fmt.Sprintf("engine.%s run while %d background run(s) of this engine go: it resets the context they read",
			helper, running))
		return false
	}
	return true
}

// main is Main on argv with this engine's backend, its output captured (after a virtual engine's step).
func (e *engine) main(argv ...string) (int, string, string) {
	e.step()
	var out, errs bytes.Buffer
	keptOut, keptErr := stdout, stderr
	stdout, stderr = &out, &errs
	defer func() { stdout, stderr = keptOut, keptErr }()
	code := Main(argv, e.name)
	return code, out.String(), errs.String()
}

// lane is a started lane: its pane on the fake (its agent agent) and its start record, as start leaves them.
func (e *engine) lane(lane, agent string, fields ...func(*fakes.Pane)) string {
	pane := e.fake.AddLane(lane, agent, "", fields...)
	record := jsonvalue.NewObject("pane_id", pane, "tab_id", "tab-"+pane, "workspace_id", "ws1", "kind", "claude", "cwd", e.base,
		"coordinator", e.fake.Own, "started", float64(time.Now().UnixNano())/1e9, "generation", "gen-"+lane)
	if e.name != "herdr" {
		record.Set("backend", e.name)
	}
	path := e.statePath(lane, ".lane")
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := writeJSON(path, record); err != nil {
		e.t.Fatal(err)
	}
	return pane
}

// statePath is state.state_path with this engine's settings. Never beside a background run of the engine: it resets
// the context that run reads (take the path before the run starts).
func (e *engine) statePath(lane, suffix string) string {
	e.t.Helper()
	if !e.resetsCtx("statePath") {
		return ""
	}
	resetCtx()
	loadConfig()
	return StatePath(lane, suffix)
}

func (e *engine) result(lane string) string { return e.base + "/result-" + lane + ".md" }

// bare is a bare agent named name (a hand-opened pane, no start record): its pane.
func (e *engine) bare(name, agent string) string {
	return e.fake.AddPane("editor", "", func(pane *fakes.Pane) { pane.Agent, pane.AgentName = strPtr(agent), strPtr(name) })
}

// eachBackend runs body once per backend name.
func eachBackend(t *testing.T, body func(t *testing.T, e *engine)) {
	inEngineLayer(t)
	for _, name := range shared.BackendNames {
		t.Run(name, func(t *testing.T) { body(t, newEngine(t, name)) })
	}
}

// paneView is a copy of the fake's pane by ID, taken under its lock (nil once gone): a change to it changes nothing,
// setPane does.
func (e *engine) paneView(pane string) *fakes.Pane { return e.fake.paneView(pane) }

// setPane changes the fake's pane by ID under its lock (change must not call the fake); the test fails when it is gone.
func (e *engine) setPane(pane string, change func(*fakes.Pane)) {
	e.t.Helper()
	if !e.fake.setPane(pane, change) {
		e.t.Fatalf("no fake pane %s to change", pane)
	}
}

// calls is the fake's calls named one of names, each as its fmt text.
func (e *engine) calls(names ...string) []string {
	var out []string
	for _, call := range e.fake.callList() {
		if len(call) > 0 && contains(names, fmt.Sprint(call[0])) {
			out = append(out, callText(call...))
		}
	}
	return out
}

func (e *engine) called(items ...any) bool {
	return contains(e.calls(fmt.Sprint(items[0])), callText(items...))
}

// where is the pane's instance on the fake.
func (e *engine) where(pane string) Instance {
	where, err := InstanceOf(e.fake, pane)
	if err != nil || where == nil {
		e.t.Fatalf("no instance for %s: %v", pane, err)
	}
	return *where
}

// assignment is the current assignment record of pane (a bare pane's, or lane's) and its directory.
func (e *engine) assignment(pane, lane string) (*jsonvalue.Object, string) {
	e.t.Helper()
	if !e.resetsCtx("assignment") {
		return nil, ""
	}
	resetCtx()
	loadConfig()
	where := e.where(pane)
	directory := PaneMeta(where)
	if lane != "" {
		directory, _ = LaneMeta(lane)
	}
	return CurrentAssignment(directory, where), directory
}

// startRecord is the lane's start record (nil without one).
func (e *engine) startRecord(lane string) *jsonvalue.Object {
	e.t.Helper()
	if !e.resetsCtx("startRecord") {
		return nil
	}
	resetCtx()
	loadConfig()
	return StartRecord(lane)
}

// updateStart changes the lane's start record.
func (e *engine) updateStart(lane string, change func(*jsonvalue.Object)) {
	if _, err := UpdateRecord(e.statePath(lane, ".lane"), func(data *jsonvalue.Object) bool { change(data); return true }, false,
		nil); err != nil {
		e.t.Fatal(err)
	}
}

// assign is the lane's assignment record with path ("" for result-<lane>.md) as its result file, keyed to the pane its
// start record names: its result file.
func (e *engine) assign(lane, path string) string {
	where := e.where(e.fake.NamedAgent(lane))
	e.updateStart(lane, func(data *jsonvalue.Object) { data.Set("server", where.Server); data.Set("instance", where.Instance) })
	if path == "" {
		path = e.result(lane)
	}
	meta, _ := LaneMeta(lane)
	e.step() // a send's Begin, as e.run's
	if _, _, err := Begin(meta, where, lane, true, path, nil, nil); err != nil {
		e.t.Fatal(err)
	}
	return path
}

// callText is a call's items joined by spaces (fmt.Sprint's %v each; nil as None).
func callText(items ...any) string {
	words := make([]string, len(items))
	for index, item := range items {
		if item == nil {
			words[index] = "None"
		} else {
			words[index] = fmt.Sprint(item)
		}
	}
	return strings.Join(words, " ")
}

// constants sets module constants (the test kit's override) for the rest of the test.
func (e *engine) constants(overrides map[string]any) {
	environ, err := gokit.Constants(os.Environ(), overrides)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, key := range []string{gokit.TestConstants, gokit.TestHome} {
		if value, ok := gokit.Lookup(environ, key); ok {
			e.t.Setenv(key, value)
		}
	}
}

// usageWriterMain writes argv[2] usage rows with send IDs <argv[1]>-<n> (argv[3], when given: the log's bound).
func usageWriterMain() int {
	resetCtx()
	if err := loadConfig(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	var rows int
	fmt.Sscan(os.Args[2], &rows)
	if len(os.Args) > 3 {
		fmt.Sscan(os.Args[3], &UsageMaxBytes)
	}
	for n := range rows {
		if !UsageRecord("deliver", "send_id", fmt.Sprintf("%s-%d", os.Args[1], n), "caller", "block:01", "outcome", "result",
			"armed", true, "latency_s", 0.5) {
			return 1
		}
	}
	return 0
}
