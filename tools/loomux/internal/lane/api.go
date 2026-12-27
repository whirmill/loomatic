package lane

// The lane's multiplexer calls, through its backend (api.py): each asks the backend of the lane being worked on.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/heavy"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// UnnamedLane is a lane whose name is gone.
const UnnamedLane = shared.UnnamedLane

func current() LaneBackend {
	backend, err := CurrentBackend()
	if err != nil {
		panic(err) // callers that may have no backend ask CurrentBackend themselves
	}
	return backend
}

// Submit submits text to the lane (LaneBackend.Submit).
func Submit(lane, text string) (*string, string, string, error) {
	backend, err := CurrentBackend()
	if err != nil {
		return nil, "", "", err
	}
	refusal, note, shown := backend.Submit(lane, text)
	return refusal, note, shown, nil
}

// LaneLook is (pane, state, error, note) of the lane's agent now.
func LaneLook(lane string, restore bool, record *jsonvalue.Object) (Look, error) {
	backend, err := CurrentBackend()
	if err != nil {
		return Look{}, err
	}
	return backend.Look(lane, restore, record), nil
}

// LookTime is when the report the pane's last look read was made; nil without one.
func LookTime(pane string) *float64 {
	if pane == "" {
		return nil
	}
	backend, err := CurrentBackend()
	if err != nil {
		return nil
	}
	return backend.LookTime(pane)
}

// OwnPane is the caller's own pane: {pane_id, tab_id, workspace_id, label}, or a LaneError with the recovery.
func OwnPane() (*jsonvalue.Object, error) {
	backend, err := CurrentBackend()
	if err != nil {
		return nil, err
	}
	return ownPaneOn(backend)
}

// OwnPaneEnv is the caller's pane ID from its environment ("" for none).
func OwnPaneEnv() string {
	backend, err := CurrentBackend()
	if err != nil {
		return ""
	}
	return os.Getenv(backend.PaneEnv())
}

// LivePanes is the live pane IDs of the lane's server.
func LivePanes() (map[string]bool, error) {
	backend, err := CurrentBackend()
	if err != nil {
		return nil, err
	}
	rows, err := backend.Panes(nil)
	if err != nil {
		return nil, err
	}
	return PaneIDs(rows), nil
}

// LiveLanes is the start records here of the other live lanes of this machine.
func LiveLanes(skip string, here *LocalPanes) []LaneRecordPair {
	if here == nil {
		here = NewLocalPanes(nil)
	}
	var out []LaneRecordPair
	for _, row := range LaneRecords(".lane") {
		if row.Lane == skip || row.Record.Truthy("machine") {
			continue
		}
		name := RecordBackend(row.Record)
		if name == "" {
			name = "herdr"
		}
		live := here.Live(name)
		if pane, ok := row.Record.Value("pane_id").(string); ok && live[pane] {
			out = append(out, row)
		}
	}
	return out
}

// WaitState waits until the lane's agent is in one of until (nil: settled).
func WaitState(target string, until []string, timeoutMS int) (string, string, error) {
	backend, err := CurrentBackend()
	if err != nil {
		return "", "", err
	}
	state, failure := backend.WaitState(target, until, timeoutMS)
	return state, failure, nil
}

// SendKeys presses keys in the lane's agent.
func SendKeys(target string, keys ...string) error {
	backend, err := CurrentBackend()
	if err != nil {
		return err
	}
	return backend.LaneSendKeys(target, keys...)
}

// ShellPID is the PID the lane's harness runs under.
func ShellPID(pane string) (int, error) {
	backend, err := CurrentBackend()
	if err != nil {
		return 0, err
	}
	return backend.ShellPID(pane, nil)
}

// ClosePaneID closes a lane's pane.
func ClosePaneID(pane string) error {
	backend, err := CurrentBackend()
	if err != nil {
		return err
	}
	return backend.CloseLane(pane)
}

// NotifyFailure is a notification on this machine's multiplexer: "" when shown, else why not.
func NotifyFailure(title, body string, sound bool, timeout *float64) string {
	backend, err := CurrentBackend()
	if err != nil {
		return errText(err)
	}
	failed, err := backend.Notice(title, body, sound, timeout)
	if err != nil {
		return errText(err)
	}
	return failed
}

// noticeOrError is NotifyFailure with the notice's own failure to run apart: ("", nil) shown, (why, nil) not shown,
// ("", err) when it could not run.
func noticeOrError(title, body string, sound bool, timeout *float64) (string, error) {
	backend, err := CurrentBackend()
	if err != nil {
		return errText(err), nil
	}
	return backend.Notice(title, body, sound, timeout)
}

// MuxLabel is "Herdr" or "Rex": the lane's multiplexer, in messages.
func MuxLabel() string {
	backend, err := CurrentBackend()
	if err != nil {
		return LauncherLabel()
	}
	return backend.Label()
}

// ServerStatusCommand is how the user checks the lane's multiplexer server.
func ServerStatusCommand(label string) string {
	if name, _ := CurrentName(); name == "herdr" || name == "" {
		if label != "" {
			return "herdr machine status " + label
		}
		return "herdr status"
	}
	if label != "" {
		return "rex -S " + label + " whoami"
	}
	return "rex whoami"
}

// PaneEnvs are, per local multiplexer, the variables it exports in its terminals.
var PaneEnvs = [][2]any{{"rex", []string{"REX_BLOCK"}}, {"herdr", []string{"HERDR_PANE_ID", "HERDR_ENV"}}}

// CallerLane is the lane the caller runs in; "" for a coordinator.
func CallerLane(here *LocalPanes) string {
	if named := shared.LaneVarValue("", nil); named != "" {
		return named
	}
	if shared.InLaneEnv(nil) || shared.LaneVarValue("_SHIMS", nil) != "" {
		return UnnamedLane
	}
	var local []LaneRecordPair
	for _, row := range LaneRecords(".lane") {
		if !row.Record.Truthy("machine") {
			local = append(local, row)
		}
	}
	return ownLaneAmong(here, local)
}

// ownLaneAmong is the lane of rows (this machine's start records) whose pane is the caller's own on one of the
// multiplexers its environment names (the chosen one first), matched by pane ID and label; "" for none.
func ownLaneAmong(here *LocalPanes, local []LaneRecordPair) string {
	if len(local) == 0 {
		return ""
	}
	if here == nil {
		here = NewLocalPanes(nil)
	}
	first := ChosenName()
	var order []string
	if first != "" {
		order = append(order, first)
	}
	for _, entry := range PaneEnvs {
		name, keys := entry[0].(string), entry[1].([]string)
		if name == first {
			continue
		}
		for _, key := range keys {
			if os.Getenv(key) != "" {
				order = append(order, name)
				break
			}
		}
	}
	for _, backend := range order {
		own := here.Own(backend)
		if own == nil {
			continue
		}
		for _, row := range local {
			if jsonvalue.Eq(row.Record.Value("pane_id"), own.Value("pane_id")) && jsonvalue.Eq(own.Value("label"), row.Lane) {
				return row.Lane
			}
		}
	}
	return ""
}

// CallerAdvisor is the advisor lane the caller runs in (class advise, #470): (its name, its start record), or ("",
// nil). By LOOMATIC_LANE when it names an advisor lane here; otherwise (unset, its name gone, invalid or another
// lane's), by the caller's own pane among this machine's advisor records, so a pane that lost or changed the variable
// is still told apart. No multiplexer call unless this machine records an advisor lane.
func CallerAdvisor(here *LocalPanes) (string, *jsonvalue.Object) {
	if named := shared.LaneVarValue("", nil); LaneName.MatchString(named) {
		if record, _, _ := RoleRecord(named); AdviseRecord(record) {
			return named, record
		}
	} // else (unset, gone, invalid, or another lane's name): the caller's own pane decides
	var advisors []LaneRecordPair
	for _, row := range LaneRecords(".lane") {
		if !row.Record.Truthy("machine") && AdviseRecord(row.Record) {
			advisors = append(advisors, row)
		}
	}
	if len(advisors) == 0 {
		return "", nil
	}
	lane := ownLaneAmong(here, advisors)
	if lane == "" {
		return "", nil
	}
	record, _, _ := RoleRecord(lane)
	if !AdviseRecord(record) {
		return "", nil
	}
	return lane, record
}

// SubLane is a coordinator lane the caller runs in, as its own record names it.
type SubLane struct {
	Name      string
	Pane      string
	Remote    bool
	Workspace string
	Depth     int
}

// RoleRecord is lane's start record on this machine: (record, its coordinator is on another machine, "") or (nil,
// false, why not).
func RoleRecord(lane string) (*jsonvalue.Object, bool, string) {
	data, err := os.ReadFile(StatePath(lane, ".lane"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, "it has no record here"
	}
	if err != nil {
		return nil, false, "its start record is unreadable"
	}
	value, err := jsonvalue.DecodeString(string(data))
	if err != nil {
		return nil, false, "its start record is unreadable"
	}
	start, ok := value.(*jsonvalue.Object)
	if !ok {
		if value == nil {
			return nil, false, "it has no record here"
		}
		return nil, false, "its start record is unreadable"
	}
	if start.Truthy("machine") {
		return nil, false, fmt.Sprintf("it runs on %s (mirrored there before #220)", jsonvalue.Str(start.Value("machine")))
	}
	return start, start.Truthy("coordinator_machine"), ""
}

// CoordinatorLane is whether lane (the caller's) is a coordinator lane: (sub, "") or (nil, the first condition that
// failed).
func CoordinatorLane(lane string) (*SubLane, string) {
	if lane == UnnamedLane {
		return nil, "its name is gone"
	}
	if !LaneName.MatchString(lane) {
		return nil, "LOOMATIC_LANE is not a valid lane name"
	}
	record, remote, why := RoleRecord(lane)
	if record == nil {
		return nil, why
	}
	depth := record.Value("depth")
	if RecordClass(record) != ClassCoordinator || record.Value("orchestrate") != true {
		return nil, "it is not a coordinator lane"
	}
	number, ok := jsonvalue.Int(depth)
	if !ok || number < 1 {
		return nil, fmt.Sprintf("its record has depth %s, not a whole number >= 1", jsonvalue.Repr(depth))
	}
	pane, _ := record.Value("pane_id").(string)
	if pane == "" {
		return nil, "its record names no pane"
	}
	workspace, _ := record.Value("workspace_id").(string)
	return &SubLane{lane, pane, remote, workspace, int(number)}, ""
}

// StartRole is who may start lanes: nil for a root, the caller's coordinator lane (also as Sub); any other lane is
// refused.
func StartRole(here *LocalPanes, action string) (*SubLane, error) {
	if action == "" {
		action = "starts lanes"
	}
	lane := CallerLane(here)
	if lane == "" {
		return nil, nil
	}
	sub, why := CoordinatorLane(lane)
	if sub != nil {
		Sub = sub
		return sub, nil
	}
	return nil, Fail("refused inside lane %s (%s): only a root coordinator, or a coordinator lane a root started "+
		"(%s start --role coordinator), %s; ask a root for it. Put what you need in your result file (RESULT: "+
		"BLOCKED <question>) or record it with %s checkpoint.", lane, why, Tool, action, Tool)
}

// LaneScreen is the lane's screen (on its machine), lines with runs of spaces collapsed; nil if unreadable.
func LaneScreen(name string) []string {
	backend, err := CurrentBackend()
	if err != nil {
		return nil
	}
	return backend.ScreenLines(name)
}

// ProjectWorkspace is the lane machine's workspace for the coordinator's project: its ID, and the created root
// pane (nil when it existed).
func ProjectWorkspace(label, cwd, lane string) (string, *jsonvalue.Object, error) {
	h := HerdrBackendOf()
	result, err := h.HerdrJSON(nil, "workspace", "list")
	if err != nil {
		return "", nil, err
	}
	rows, _ := jsonvalue.List(result.Value("workspaces"))
	if label != "" {
		for _, item := range rows {
			if row, ok := item.(*jsonvalue.Object); ok && jsonvalue.Eq(row.Value("label"), label) {
				return jsonvalue.Str(row.Value("workspace_id")), nil, nil
			}
		}
		args := []string{"workspace", "create", "--label", label, "--cwd", cwd}
		if lane != "" {
			args = append(args, "--env", "LOOMATIC_LANE="+lane)
		}
		created, err := h.HerdrJSON(nil, append(args, "--no-focus")...)
		if err != nil {
			return "", nil, err
		}
		return jsonvalue.Str(created.Object("workspace").Value("workspace_id")),
			jsonvalue.NewObject("tab", created.Value("tab"), "root_pane", created.Value("root_pane")), nil
	}
	if len(rows) == 0 {
		return "", nil, Fail("the Herdr server on this machine has no workspace; pass --workspace")
	}
	var best *jsonvalue.Object
	bestNumber := 0.0
	for _, item := range rows {
		row, _ := item.(*jsonvalue.Object)
		number, _ := jsonvalue.Float(row.Value("number"))
		if !row.Truthy("number") {
			number = 0
		}
		if best == nil || number < bestNumber {
			best, bestNumber = row, number
		}
	}
	return jsonvalue.Str(best.Value("workspace_id")), nil, nil
}

// HeavyBin is a lane-heavy whose `status --json` stands in for the in-process report (tests only).
const HeavyBin = ""

// HeavyReport is the slot, load and lane-budget report; nil when it fails. live adds this machine's live count.
func HeavyReport(live bool) *jsonvalue.Object {
	if override := shared.ConstantString("mux_lane.api.HEAVY_BIN", HeavyBin); override != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		output, err := exec.CommandContext(ctx, override, "status", "--json").Output()
		if err != nil {
			return nil
		}
		return jsonvalue.DecodeObject(string(output))
	}
	var counter func() *jsonvalue.Object
	if live {
		counter = ReportFields
	}
	var report *jsonvalue.Object
	func() {
		defer func() {
			if recover() != nil {
				report = nil
			}
		}()
		found, err := heavy.StatusReport(counter, false)
		if err == nil {
			report = found
		}
	}()
	return report
}

// ScreenText is the lane's recent screen from its multiplexer here: (text, "") or (nil, error).
func ScreenText(lane string, lines int) (*string, string, error) {
	backend, err := CurrentBackend()
	if err != nil {
		return nil, "", err
	}
	text, failure := backend.ScreenText(lane, lines)
	return text, failure, nil
}

// RecordedLane is the lane whose start record here names this pane.
func RecordedLane(pane string) string {
	for _, row := range LaneRecords(".lane") {
		if jsonvalue.Eq(row.Record.Value("pane_id"), pane) {
			return row.Lane
		}
	}
	return ""
}

var _ = json.Valid
