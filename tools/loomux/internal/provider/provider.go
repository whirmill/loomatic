// Package provider is what the generic mux tools ask of a terminal multiplexer (the Python's mux_provider,
// docs/loomux.md, Providers): Rex and Herdr are two providers of one interface, Provider, thin adapters over their CLIs
// (rex.go, herdr.go). The generic logic of loomux-job, loomux-service, lane-heavy's sidebar status, the notifier and the
// lane guard calls only its members; the lane engine adds its own (its LaneProvider) on top of these.
//
// Every failure a member returns is an *Error with the multiplexer's code where it has one (CodeOf); the members
// documented as silent (Describe, Notify, SidebarStatus, PrepareNotify, AgentReadHint, ListHosts' failures) never
// fail. Native differences are declared capabilities (shared.Capability), never emulations.
package provider

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// The provider names and labels (shared.BackendNames, shared.BackendLabels).
var (
	Names  = shared.BackendNames
	Labels = shared.BackendLabels
)

// Error codes the interface documents.
const (
	WorkspaceGone     = "workspace_not_found" // open_pane's workspace no longer exists
	EventsUnavailable = "events_unavailable"  // an event stream cannot be used, or it ended
)

// Error is a provider call that failed: its message, the multiplexer's code (a Herdr error code, a rex exit status
// as text; HasCode false when the call did not run or timed out), and rex's exit status where there is one.
type Error struct {
	Message string
	Code    string
	HasCode bool
	Status  int // rex's exit status; -1 for none
}

func (e *Error) Error() string { return e.Message }

// Fail is an *Error without a code.
func Fail(format string, args ...any) *Error {
	return &Error{Message: fmt.Sprintf(format, args...), Status: -1}
}

// Coded is an *Error with the multiplexer's code.
func Coded(message, code string) *Error {
	return &Error{Message: message, Code: code, HasCode: true, Status: -1}
}

// CodeOf is the multiplexer's code of a provider error ("" and false for none).
func CodeOf(err error) (string, bool) {
	var failure *Error
	if errors.As(err, &failure) && failure.HasCode {
		return failure.Code, true
	}
	return "", false
}

// StatusOf is rex's exit status of a provider error (-1 for none).
func StatusOf(err error) int {
	var failure *Error
	if errors.As(err, &failure) {
		return failure.Status
	}
	return -1
}

// IDs is a pane's recorded IDs (the provider's id keys, Herdr's pane_pid), a record's fields.
type IDs = *jsonvalue.Object

// Pane is one row of ListPanes: the pane, its label, its window or tab and workspace ("" for none; Label nil for a
// pane without one).
type Pane struct {
	PaneID      string
	Label       *string
	WindowID    string
	WorkspaceID string
}

// LabelIs is whether the pane is labeled label.
func (p Pane) LabelIs(label string) bool { return p.Label != nil && *p.Label == label }

// Event is one event about some panes: kind "state" (the agent in Panes reports State; Note a harness error or
// dialog text where the provider has one) or "changed" (they exited, closed or moved: ask again).
type Event struct {
	Kind         string
	Panes        []string
	State        string
	HasState     bool
	Note         string
	Moved        bool
	Closed       bool
	UpdatedAt    *Stamp
	Destroyed    string
	HasDestroyed bool
}

// Waker is what wakes a caller blocked on an event stream: Set wakes it (a set waker stays set until it is taken).
type Waker struct{ ch chan struct{} }

// NewWaker is an unset waker.
func NewWaker() *Waker { return &Waker{ch: make(chan struct{}, 1)} }

// Set wakes the stream's next Next (a set waker stays set).
func (w *Waker) Set() {
	select {
	case w.ch <- struct{}{}:
	default:
	}
}

// C is readable once the waker is set; receiving from it clears it.
func (w *Waker) C() <-chan struct{} { return w.ch }

// Clear takes a set wake.
func (w *Waker) Clear() {
	select {
	case <-w.ch:
	default:
	}
}

// EventStream is a provider's event stream about some panes. Next waits up to timeout seconds for one event about the
// panes: nil when none came in time or its waker was set; an *Error with code EventsUnavailable when the stream
// ended or failed. WakeOn lets a Waker end a Next at once; Follow changes the panes it is about (false where it
// cannot: Herdr's).
type EventStream interface {
	Next(timeout float64) (*Event, error)
	WakeOn(waker *Waker)
	Follow(panes []string) bool
	Close()
}

// Provider is what the generic mux tools ask of a multiplexer (see the package comment and docs/loomux.md).
type Provider interface {
	Name() string             // "rex" | "herdr"
	Label() string            // "Rex" | "Herdr"
	Place() string            // what OpenPane opens: "window" | "tab"
	WorkspaceMetavar() string // SESSION | WORKSPACE
	PaneEnv() string          // REX_BLOCK | HERDR_PANE_ID
	PaneNoun() string         // "block" | "pane"
	IDKeys() []string         // the pane's own first, its workspace's last
	Capabilities() []shared.Capability

	OwnIDs() IDs
	OwnWorkspace() (string, error)
	ResolveWorkspace(target string) (string, error)
	Workspaces() ([]Workspace, error)
	ServerID() (string, error)
	PaneInstance(pane string) (string, error) // "" once the pane is gone

	OpenPane(workspace, label, cwd string, argv []string, env []KV) (IDs, error)
	OpenWorkspace(workspaceLabel, label, cwd string, argv []string, env []KV) (IDs, error)
	Locate(ids IDs, label string) (IDs, error) // nil once it is gone
	PaneAlive(pane string) (bool, error)
	PaneBusy(pane string) (bool, error)
	ListPanes(workspace *string) ([]Pane, error)
	ClosePane(pane string) error
	Describe(pane string) (string, string)

	SendText(pane, text string) error
	SendKeys(pane string, keys ...string) error
	Capture(pane string, lines int) (string, error) // lines 0: all

	AgentState(pane string) (string, error) // "" for none
	NamedAgentState(name string) (string, error)
	Events(panes []string) (EventStream, error)

	Notify(title, body, sound string, here, whole bool)
	SidebarStatus(ids IDs, label, source, state, text string, opts StatusOptions)
	PrepareNotify()
	ListHosts(timeout float64, env shared.Env) shared.HostListing

	Where(label string, ids IDs) string
	ReadHint(pane Pane, workspace string) (string, string)
	AgentReadHint(name, machine string) string
	ChildEnv() ([]KV, error)
}

// StatusOptions are SidebarStatus's keyword arguments: Record (a child record; "" for the root's), Badge, Title.
type StatusOptions struct {
	Record string
	Badge  string
	Title  string
}

// Workspace is one workspace's ID and label ("" without one).
type Workspace struct {
	ID    string
	Label string
}

// KV is one variable of an environment that keeps its order (a dict's insertion order).
type KV struct{ Key, Value string }

// Has is whether p has capability.
func Has(p Provider, capability shared.Capability) bool {
	for _, held := range p.Capabilities() {
		if held == capability {
			return true
		}
	}
	return false
}

// Require returns nil when p has capability; else it prints the gap and returns the exit-69 error.
func Require(stderr io.Writer, p Provider, capability shared.Capability, command, prog string) error {
	if Has(p, capability) {
		return nil
	}
	return shared.RefuseCapability(stderr, p.Name(), capability, command, prog)
}

// OwnWorkspaceTerminal is the environment ID name's OwnWorkspace requires ("" for none).
func OwnWorkspaceTerminal(name string, env shared.Env) string {
	return env.Get(map[string]string{"herdr": "HERDR_PANE_ID", "rex": "REX_BLOCK"}[name])
}

// PickWorkspace is ResolveWorkspace's rule over a listing's rows: the row whose key is target, else the one row
// labeled target; an error naming what and listing for none or several.
func PickWorkspace(rows any, target, key, what, listing string) (string, error) {
	items, _ := jsonvalue.List(rows)
	var found []*jsonvalue.Object
	for _, item := range items {
		row, ok := item.(*jsonvalue.Object)
		if ok {
			if id, ok := row.Value(key).(string); ok && id != "" {
				found = append(found, row)
			}
		}
	}
	var matches []*jsonvalue.Object
	for _, row := range found {
		if row.Value(key) == target {
			matches = append(matches, row)
		}
	}
	if len(matches) == 0 {
		for _, row := range found {
			if label, ok := row.Value("label").(string); ok && label == target {
				matches = append(matches, row)
			}
		}
	}
	if len(matches) == 1 {
		return matches[0].Value(key).(string), nil
	}
	if len(matches) > 1 {
		var ids []string
		for _, row := range matches[:min(5, len(matches))] {
			ids = append(ids, row.Value(key).(string))
		}
		return "", Fail("--workspace %s labels more than one %s (%s): pass its ID", jsonvalue.Quote(target), what,
			strings.Join(ids, ", "))
	}
	return "", Fail("no %s %s (an ID or a label: %s)", what, jsonvalue.Quote(target), listing)
}

// Terminal is a provider whose terminal this process runs in, with that terminal's IDs.
type Terminal struct {
	Name string
	IDs  IDs
}

// Terminals is the providers whose terminal this process runs in: a Rex block (not from a Herdr pane nested in it)
// and a live Herdr pane (HERDR_PANE_ID with its socket).
func Terminals(env shared.Env) []Terminal {
	var found []Terminal
	if env.Get("REX_BLOCK") != "" && env.Get("HERDR_ENV") != "1" {
		found = append(found, Terminal{"rex", jsonvalue.NewObject("block_id", env.Get("REX_BLOCK"))})
	}
	if env.Get("HERDR_PANE_ID") != "" && env.Get("HERDR_SOCKET_PATH") != "" {
		found = append(found, Terminal{"herdr", jsonvalue.NewObject("pane_id", env.Get("HERDR_PANE_ID"))})
	}
	return found
}

// New is the provider called name for tool's seam (shared.Seams: the variables naming its CLI).
func New(name, tool string) Provider {
	switch name {
	case "rex":
		return NewRex(tool)
	case "herdr":
		return NewHerdr(tool)
	}
	panic(fmt.Sprintf("KeyError: %s", jsonvalue.Quote(name)))
}

// stdout is where a provider writes its own terminal's escape sequences (the runner's stdout).
var stdout io.Writer = os.Stdout

// SetStdout points the providers' own-terminal writes at w (a test's buffer).
func SetStdout(w io.Writer) { stdout = w }
