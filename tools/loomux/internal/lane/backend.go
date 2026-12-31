package lane

// The terminal multiplexer behind a lane: Herdr or Rex (backend.py). Every call about a lane's pane, agent, screen or
// events goes through the backend of that lane: its start record's (`backend`, herdr when absent), else the
// launcher's (LauncherBackend). With no backend chosen a call that needs the launcher's exits 2 (NoChoice).

import (
	"fmt"
	"os"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// Look is one look at a lane's agent: (pane, state, error, note); "" for None.
type Look struct {
	Pane, State, Error, Note string
}

// The sides of its anchor a split pane opens on (SplitLane).
const (
	SplitRight = "right"
	SplitBelow = "below"
)

// LaneBackend is what the lane engine asks of a lane's multiplexer (mux_provider.LaneProvider): every Provider
// primitive and a lane's agents. Every failure is a provider error or a LaneError, the multiplexer's code at the end
// of its message where it has one.
type LaneBackend interface {
	provider.Provider
	Unresponsive() string   // the error code of a call the multiplexer did not answer in time
	RestoresIdentity() bool // a look gives a restarted harness its lane name back
	OwnPane() (*jsonvalue.Object, error)
	Panes(timeout *float64) ([]*jsonvalue.Object, error)
	Look(lane string, restore bool, record *jsonvalue.Object) Look
	LookTime(pane string) *float64
	RestoreIdentity(lane string, record *jsonvalue.Object) bool
	AgentName(pane string) (string, error)
	NamedAgent(name string) string
	// WaitState is (state, "") or ("", error); a blocked state carries its dialog text in the second value, a settled
	// wait on a harness error ("failed", that line).
	WaitState(target string, until []string, timeoutMS int) (string, string)
	// Submit is (refusal or nil, a note for the outcome, what the submission showed; "" when nothing was sent).
	Submit(lane, text string) (*string, string, string)
	ScreenLines(name string) []string // nil when unreadable
	ScreenText(lane string, lines int) (*string, string)
	LaneSendKeys(target string, keys ...string) error
	ShellPID(pane string, timeout *float64) (int, error) // timeout: a tighter bound than its call's own
	OpenLane(name, workspace, cwd string, created *jsonvalue.Object, movedCwd bool, env [][2]string, argv []string,
		generation string) (*jsonvalue.Object, error)
	// SplitLane is OpenLane in a pane split from anchor, a pane of workspace, on side (SplitRight, SplitBelow): it shares
	// anchor's tab, which it neither renames nor focuses.
	SplitLane(name, anchor, side, workspace, cwd string, env [][2]string, argv []string, generation string) (
		*jsonvalue.Object, error)
	StartAgent(name, kind, pane string, env [][2]string, argv []string) error
	CloseLane(pane string) error
	Notice(title, body string, sound bool, timeout *float64) (string, error) // "" when shown
	EventsUnavailableReason() string
	CheckEvents() error
	WorkspaceLabel(workspace string) string
}

// LauncherLabels are each backend's label.
var LauncherLabels = shared.BackendLabels

// NoChoice is the refusal of a call that needs the launcher's backend when `lane` has none (exit 2).
func NoChoice() string {
	config := shared.ConfigFile(nil, "config.toml")
	return fmt.Sprintf("no backend chosen (not inside Rex or Herdr, no LOOMUX_BACKEND, no backend in %s) and no lane "+
		"record names one; there is no built-in one: run `loomux backend set rex|herdr` on this machine, or set "+
		"LOOMUX_BACKEND=rex|herdr", config)
}

// userHome is Path.home().
func userHome() string {
	if home := os.Getenv("HOME"); home != "" {
		return home
	}
	return shared.Home()
}

// PickWorkspace is `lane start --workspace value` as the ID of one of rows: an exact ID first, else the one row
// labeled value.
func PickWorkspace(rows any, value, key, what, listing string) (string, error) {
	items, _ := jsonvalue.List(rows)
	var found []*jsonvalue.Object
	for _, item := range items {
		if row, ok := item.(*jsonvalue.Object); ok {
			if id, ok := row.Value(key).(string); ok && id != "" {
				found = append(found, row)
			}
		}
	}
	var matches []*jsonvalue.Object
	for _, row := range found {
		if row.Value(key) == value {
			matches = append(matches, row)
		}
	}
	if len(matches) == 0 {
		for _, row := range found {
			if jsonvalue.Eq(row.Value("label"), value) {
				matches = append(matches, row)
			}
		}
	}
	if len(matches) == 0 {
		return "", Fail("--workspace %s: no %s has that ID or label: pick one from `%s`", value, what, listing)
	}
	if len(matches) > 1 {
		var ids []string
		for _, row := range matches[:min(5, len(matches))] {
			ids = append(ids, row.Value(key).(string))
		}
		return "", Fail("--workspace %s: %d %ss have that label (%s): pass the ID", value, len(matches), what,
			joinComma(ids))
	}
	return matches[0].Value(key).(string), nil
}

func joinComma(items []string) string {
	out := ""
	for index, item := range items {
		if index > 0 {
			out += ", "
		}
		out += item
	}
	return out
}

var instances = map[string]LaneBackend{}

// newBackend builds a backend by name (a test's in-memory fake stands in through it).
var newBackend = func(name string) LaneBackend {
	if name == "rex" {
		return NewRexBackend()
	}
	return NewHerdrBackend()
}

// RecordBackend is the backend a record names: its `backend`, else herdr; "" for no record.
func RecordBackend(record *jsonvalue.Object) string {
	if record.Len() == 0 {
		return ""
	}
	name, _ := record.Value("backend").(string)
	if contains(shared.BackendNames, name) {
		return name
	}
	return "herdr"
}

// PaneBackend is the multiplexer a pane ID belongs to: `block:<id>` is Rex's, every other ID Herdr's.
func PaneBackend(pane any) string {
	if text, ok := pane.(string); ok && len(text) >= 6 && text[:6] == "block:" {
		return "rex"
	}
	return "herdr"
}

// PaneIDs is the pane IDs of a provider's panes() rows.
func PaneIDs(rows []*jsonvalue.Object) map[string]bool {
	out := map[string]bool{}
	for _, row := range rows {
		if pane, ok := row.Value("pane_id").(string); ok && pane != "" {
			out[pane] = true
		}
	}
	return out
}

// LocalPanes is this machine's panes per multiplexer, each asked at most once.
type LocalPanes struct {
	live     map[string]map[string]bool // nil value: that multiplexer cannot be asked
	liveRead map[string]bool
	own      map[string]*jsonvalue.Object
	ownRead  map[string]bool
	ownError map[string]string
	lister   func(name string) map[string]bool // a Listing's own listing (admission.go), else nil
}

// NewLocalPanes is LocalPanes(seed).
func NewLocalPanes(seed map[string]map[string]bool) *LocalPanes {
	panes := &LocalPanes{live: map[string]map[string]bool{}, liveRead: map[string]bool{},
		own: map[string]*jsonvalue.Object{}, ownRead: map[string]bool{}, ownError: map[string]string{}}
	for name, live := range seed {
		panes.live[name], panes.liveRead[name] = live, true
	}
	return panes
}

// Live is the live pane IDs on that multiplexer, nil when it cannot be asked.
func (l *LocalPanes) Live(name string) map[string]bool {
	if !l.liveRead[name] && l.lister != nil {
		l.liveRead[name] = true
		l.live[name] = l.lister(name)
	}
	if !l.liveRead[name] {
		l.liveRead[name] = true
		rows, err := Named(name).Panes(nil)
		if err != nil {
			l.live[name] = nil
		} else {
			l.live[name] = PaneIDs(rows)
		}
	}
	return l.live[name]
}

// Own is the caller's own pane there (nil when that multiplexer cannot be asked, or it has none there).
func (l *LocalPanes) Own(name string) *jsonvalue.Object {
	if !l.ownRead[name] {
		l.ownRead[name] = true
		own, err := ownPaneOn(Named(name))
		if err != nil {
			l.own[name] = nil
			l.ownError[name] = errText(err)
		} else {
			l.own[name] = own
		}
	}
	return l.own[name]
}

// OwnError is why Own found no pane ("" before Own, or when it found one).
func (l *LocalPanes) OwnError(name string) string { return l.ownError[name] }

// Alive is whether a pane of this machine lives, on its own multiplexer; nil when that cannot be asked.
func (l *LocalPanes) Alive(pane any) *bool {
	panes := l.Live(PaneBackend(pane))
	if panes == nil {
		return nil
	}
	text, _ := pane.(string)
	alive := panes[text]
	return &alive
}

// CurrentName is the record's backend, else the launcher's; a LaneError (exit 2) when `lane` has none.
func CurrentName() (string, error) {
	if name := ChosenName(); name != "" {
		return name, nil
	}
	return "", FailCode(2, "%s", NoChoice())
}

// ChosenName is CurrentName without its refusal: "" when neither a record nor the launcher names a backend.
func ChosenName() string { return orDefault(Backend, LauncherBackend) }

// Named is the backend called name (one instance per process).
func Named(name string) LaneBackend {
	if found, ok := instances[name]; ok {
		return found
	}
	made := newBackend(name)
	instances[name] = made
	return made
}

// LauncherLabel is the launcher's multiplexer in messages, or "Rex or Herdr" with none chosen.
func LauncherLabel() string {
	if LauncherBackend == "" {
		return LauncherLabels["rex"] + " or " + LauncherLabels["herdr"]
	}
	if LauncherBackend == "rex" {
		return LauncherLabels["rex"]
	}
	return LauncherLabels["herdr"]
}

// CurrentBackend is the backend of the record being worked on, else the launcher's.
func CurrentBackend() (LaneBackend, error) {
	name, err := CurrentName()
	if err != nil {
		return nil, err
	}
	return Named(name), nil
}

// LaneBackendName is the backend of a lane by its start record here, else the current one.
func LaneBackendName(lane string) (string, error) {
	if name := RecordBackend(LaneRecord(lane)); name != "" {
		return name, nil
	}
	return CurrentName()
}

// Using runs body on backend name ("" leaves the current one).
func Using[T any](name string, body func() T) T {
	if name == "" {
		return body()
	}
	before := Backend
	Backend = name
	defer func() { Backend = before }()
	return body()
}

// using is Using for a body that only returns an error.
func using(name string, body func() error) error { return Using(name, body) }
