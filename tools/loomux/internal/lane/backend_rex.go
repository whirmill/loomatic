package lane

// The Rex backend of a lane (backend_rex.py): a Rex session is the workspace, a window the tab, a block the pane.
// A lane's identity is the block ID its start record holds; its agent's state is what the harness reports with the
// program status protocol (OSC 7501), read with the block's `program_status` method and followed on `rex events`.
// The harness runs under the lane runner (runner.go), started by `rex window new`.

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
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

const (
	rexNotFound     = provider.RexNotFound
	submitBackstopS = 5.0
)

// The Rex backend's test constants (loadBackendConfig reads them).
var (
	PasteSettleS  float64
	QuietReadyS   float64
	SubmitS       float64
	NoEventsPollS float64
	readyS        = float64(TrustReadyMS) / 1000
)

func loadBackendConfig() {
	PasteSettleS = shared.ConstantFloat("mux_lane.backend_rex.PASTE_SETTLE_S", 0.3)
	QuietReadyS = shared.ConstantFloat("mux_lane.backend_rex.QUIET_READY_S", 3.0)
	SubmitS = shared.ConstantFloat("mux_lane.backend_rex.SUBMIT_S", float64(SubmitMS)/1000)
	NoEventsPollS = shared.ConstantFloat("mux_lane.backend_rex.NO_EVENTS_POLL_S", 1.0)
}

// lookTimes is the report time of each block's last look (LookTime).
var lookTimes = map[string]float64{}

// codexDialogs are Codex's own startup dialogs' headings.
var codexDialogs = []*regexp.Regexp{
	regexp.MustCompile(`^Trust this folder\?`),
	regexp.MustCompile(`(?i)Do you trust the (?:contents|files) of this (?:directory|folder)\??`),
	regexp.MustCompile(`(?i)\bHooks? need(?:s)? review\b`),
	regexp.MustCompile(`(?i)allow Codex to work in this folder`),
}

var agySigningIn = regexp.MustCompile(`\bSigning in\.\.\.`)

// RexBin is LANE_REX, else LOOMUX_SERVICE_REX, else rex on PATH, else the one inside Rex.app.
func RexBin() (string, error) {
	if found := provider.FindRex([]string{"LANE_REX", "LOOMUX_SERVICE_REX"}, nil, true, false); found != "" {
		return found, nil
	}
	return "", Fail("rex not found: install Rex, or set LANE_REX to its CLI")
}

// RexRun is one bounded rex call to this machine's server: its stdout, or a RexError (status 3: not found;
// rex_unresponsive past the bound).
func RexRun(args []string, timeout float64, keepScope bool, binary string, extra []string) (string, error) {
	return rexRunCall(args, timeout, keepScope, binary, extra)
}

// rexRunCall, rexJSONCall, rexLaneRecords and rexStreamOf are RexRun's and RexJSON's calls, BlockOf's record listing and
// the lane's event stream (seams: the Python tests patch backend_rex.rex_run, rex_json, lane_records and RexStream).
var (
	rexRunCall     = rexRun
	rexJSONCall    = rexJSON
	rexLaneRecords = LaneRecords
	rexStreamOf    = newRexStream
	rexNow         = time.Now   // WaitState's, awaitSubmitted's and StartAgent's clock (the Python tests patch backend_rex.time)
	rexSleep       = time.Sleep // and their sleep
)

func rexRun(args []string, timeout float64, keepScope bool, binary string, extra []string) (string, error) {
	if binary == "" {
		var err error
		if binary, err = RexBin(); err != nil {
			return "", err
		}
	}
	if timeout == 0 {
		timeout = CallS
	}
	name := provider.CallName(args)
	done, err := runBound(provider.RexCommand(binary, args, extra), timeout, provider.ScopeEnv(args, keepScope))
	if errors.Is(err, errCallTimedOut) {
		return "", rexError(fmt.Sprintf("rex %s failed (rex_unresponsive)", name), 1, "rex_unresponsive")
	}
	if err != nil {
		text := startErrorText(err, binary)
		return "", rexError(fmt.Sprintf("rex %s: %s", name, text), 1, text)
	}
	if done.Code != 0 {
		detail := cut(provider.FirstLine(done.Stderr, done.Code), 200)
		code := detail
		if done.Code == rexNotFound {
			code = "agent_not_found"
		}
		return "", rexError(fmt.Sprintf("rex %s failed (%s)", name, code), done.Code, code)
	}
	return done.Stdout, nil
}

// RexJSON is one rex call's JSON object.
func RexJSON(timeout float64, keepScope bool, args ...string) (*jsonvalue.Object, error) {
	return rexJSONCall(timeout, keepScope, args...)
}

func rexJSON(timeout float64, keepScope bool, args ...string) (*jsonvalue.Object, error) {
	text, err := RexRun(args, timeout, keepScope, "", nil)
	if err != nil {
		return nil, err
	}
	return provider.ParseObject(text, func() error {
		return rexError(fmt.Sprintf("rex %s: output is not JSON", provider.CallName(args)), 1, "bad_json")
	})
}

// codexDialog is a Codex startup dialog on screen: its heading line, else "".
func codexDialog(lines []string) string {
	for _, line := range lines {
		for _, pattern := range codexDialogs {
			if pattern.MatchString(line) {
				return line
			}
		}
	}
	return ""
}

func signInRecord(record *jsonvalue.Object, kind string) bool {
	return kind == "agy" && jsonvalue.Eq(record.Value("state"), "blocked") && jsonvalue.Eq(record.Value("kind"), "auth")
}

func signingIn(lines []string) bool {
	var last string
	for _, line := range lines[max(0, len(lines)-ScreenTail):] {
		if strings.TrimSpace(line) != "" {
			last = line
		}
	}
	return last != "" && agySigningIn.MatchString(last)
}

func pidOf(object *jsonvalue.Object) any { return object.Value("pid") }

// goneIn is the runner's shell in front (its harness exited), or no process left and a last exit.
func goneIn(process *jsonvalue.Object) bool {
	child, front := process.Object("child"), process.Object("foreground")
	if !jsonvalue.Truthy(pidOf(child)) && process.Value("last_exit") != nil {
		return true
	}
	name, _ := front.Value("name").(string)
	return jsonvalue.Truthy(pidOf(child)) && jsonvalue.Eq(pidOf(child), pidOf(front)) && Shells[name]
}

// runnerIn is the block's child no longer a shell: Rex's login shell exec'd the runner.
func runnerIn(process *jsonvalue.Object) bool {
	child := process.Object("child")
	name, _ := child.Value("name").(string)
	return jsonvalue.Truthy(pidOf(child)) && !Shells[name]
}

// runningIn is something other than the runner holding the terminal: the harness.
func runningIn(process *jsonvalue.Object) bool {
	child, front := process.Object("child"), process.Object("foreground")
	return jsonvalue.Truthy(pidOf(front)) && !jsonvalue.Eq(pidOf(front), pidOf(child))
}

// runnerSaid is the runner's own line after its harness exited among lines.
func runnerSaid(lines []string, name string) bool {
	for _, line := range lines {
		if strings.HasPrefix(line, "lane "+name+": ") && strings.HasSuffix(strings.TrimRight(line, " \t\r\n"),
			"this is the lane's shell") {
			return true
		}
	}
	return false
}

// dialogIn is a startup dialog on these screen lines when nothing reports.
func dialogIn(lines []string, kind string) string {
	lines = lines[max(0, len(lines)-ScreenTail):]
	if len(lines) == 0 {
		return ""
	}
	if _, _, ok := ClaudeTrust.Find(lines); (kind == "" || kind == "claude") && ok {
		return "Claude Code's workspace-trust dialog"
	}
	if _, _, ok := AgyTrust.Find(lines); (kind == "" || kind == "agy") && ok {
		return "Antigravity's workspace-trust dialog"
	}
	if _, _, ok := CodexTrust.Find(lines); (kind == "" || kind == "codex") && ok {
		return "Codex's folder-trust dialog"
	}
	if kind == "" || kind == "codex" {
		return codexDialog(lines)
	}
	return ""
}

// RunnerEntry is the internal entry the lane runner runs as (`<program> --as=lane-runner ...`).
const RunnerEntry = "lane-runner"

// Self is this program's file (the multi-call binary every command links to).
func Self() string {
	path, err := os.Executable()
	if err != nil {
		return os.Args[0]
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

// runnerArgv is the lane runner's argv before its own arguments: the RUNNER test constant (a program), else this
// program as the runner entry.
func runnerArgv() []string {
	if named := shared.ConstantString("mux_lane.backend_rex.RUNNER", ""); named != "" {
		return []string{named}
	}
	return []string{Self(), "--as=" + RunnerEntry}
}

// newRexStream is the Rex provider's `rex events` stream bound to the lane: rex_bin()'s rex, Current, a `whoami`
// as its probe; its failures are EventsUnavailable.
func newRexStream(blocks []string, binary string) (provider.EventStream, error) {
	rex := binary
	if rex == "" {
		found, err := RexBin()
		if err != nil {
			return nil, &eventsError{"rex events: " + errText(err)}
		}
		rex = found
	}
	stream, err := provider.NewRexStream(blocks, rex, nil, Current, func() {
		RexRun([]string{"whoami", "--json"}, 10, false, binary, nil)
	})
	if err != nil {
		return nil, err
	}
	return stream, nil
}

// RexBackend is the lane engine's Rex provider: RexProvider's primitives on the lane's transport (RexRun).
type RexBackend struct {
	*provider.RexProvider
}

// NewRexBackend is the Rex backend for the tool "lane".
func NewRexBackend() *RexBackend {
	inner := provider.NewRex("lane")
	inner.Running = Current
	inner.RunHook = func(args []string, timeout float64, keepScope bool, route []string) (string, error) {
		return RexRun(args, timeout, keepScope, "", route)
	}
	inner.BinaryHook = RexBin
	return &RexBackend{inner}
}

func (r *RexBackend) Unresponsive() string   { return "rex_unresponsive" }
func (r *RexBackend) RestoresIdentity() bool { return false }

// OwnPane is the caller's Rex block (REX_BLOCK).
func (r *RexBackend) OwnPane() (*jsonvalue.Object, error) {
	block := os.Getenv("REX_BLOCK")
	if block == "" {
		return nil, Fail("cannot find your own Rex block: REX_BLOCK is unset (not in a Rex terminal). Pass " +
			"--workspace <session> from `rex ls`.")
	}
	info, err := RexJSON(0, true, "block", "inspect", block, "--json")
	if err != nil {
		return nil, Fail("cannot find your own Rex block: REX_BLOCK=%s (%s). Pass --workspace <session> from `rex "+
			"ls`.", block, errText(err))
	}
	row := info.Object("block")
	pane := row.Value("block_id")
	if !jsonvalue.Truthy(pane) {
		pane = block
	}
	return jsonvalue.NewObject("pane_id", pane, "tab_id", row.Value("window_id"), "workspace_id",
		info.Value("session_id"), "label", row.Value("label")), nil
}

// ResolveWorkspace is `--workspace`: the ID of the Rex session with that ID or label.
func (r *RexBackend) ResolveWorkspace(target string) (string, error) {
	result, err := RexJSON(0, false, "ls", "--json")
	if err != nil {
		return "", err
	}
	return PickWorkspace(result.Value("sessions"), target, "session_id", "Rex session", "rex ls")
}

// Panes is every block of every session; timeout bounds the listing together.
func (r *RexBackend) Panes(timeout *float64) ([]*jsonvalue.Object, error) {
	return r.panes(timeout, false)
}

// StrictPanes is Panes, with an answer that has no session or block list an error (a check that fails closed: lane
// cleanup).
func (r *RexBackend) StrictPanes() ([]*jsonvalue.Object, error) {
	return r.panes(nil, true)
}

// panes is Panes; strict: an answer without a list of session or block objects is an error, not no pane.
func (r *RexBackend) panes(timeout *float64, strict bool) ([]*jsonvalue.Object, error) {
	var deadline time.Time
	if timeout != nil {
		deadline = time.Now().Add(seconds(*timeout))
	}
	bound := func(call string) (float64, error) {
		if timeout == nil {
			return 0, nil
		}
		left := time.Until(deadline).Seconds()
		if left <= 0.05 {
			return 0, rexError(fmt.Sprintf("rex %s failed (rex_unresponsive)", call), 1, "rex_unresponsive")
		}
		return min(CallS, left), nil
	}
	limit, err := bound("ls")
	if err != nil {
		return nil, err
	}
	sessions, err := RexJSON(limit, false, "ls", "--json")
	if err != nil {
		return nil, err
	}
	if strict && !objectList(sessions.Value("sessions")) {
		return nil, rexError("rex ls answered without a session list", 1, "")
	}
	rows := []*jsonvalue.Object{}
	items, _ := jsonvalue.List(sessions.Value("sessions"))
	for _, item := range items {
		session, ok := item.(*jsonvalue.Object)
		if !ok || !session.Truthy("session_id") {
			continue
		}
		limit, err := bound("block ls")
		if err != nil {
			return nil, err
		}
		found, err := RexJSON(limit, false, "block", "ls", "-s", jsonvalue.Str(session.Value("session_id")), "--json",
			"--short=false")
		if err != nil {
			if rexStatus(err) == rexNotFound {
				continue
			}
			return nil, err
		}
		if strict && !objectList(found.Value("blocks")) {
			return nil, rexError("rex block ls answered without a block list", 1, "")
		}
		for _, row := range objects(found.Value("blocks")) {
			rows = append(rows, jsonvalue.NewObject("pane_id", row.Value("block_id"), "label", row.Value("label"),
				"workspace_id", session.Value("session_id")))
		}
	}
	return rows, nil
}

// BlockOf is the block a lane name or block ID stands for, with the lane's record (empty when none).
func (r *RexBackend) BlockOf(target string, record *jsonvalue.Object) (string, *jsonvalue.Object) {
	if strings.HasPrefix(target, "block:") {
		if record != nil {
			return target, record
		}
		for _, row := range rexLaneRecords(".lane") {
			if jsonvalue.Eq(row.Record.Value("pane_id"), target) {
				return target, row.Record
			}
		}
		return target, jsonvalue.NewObject()
	}
	if record.Len() == 0 {
		record = LaneRecord(target)
	}
	if pane, ok := record.Value("pane_id").(string); ok && jsonvalue.Eq(record.Value("backend"), "rex") {
		return pane, record
	}
	return "", record
}

// Status is the block's root status record now (one program_status call).
func (r *RexBackend) Status(block string) (*jsonvalue.Object, error) {
	answer, err := RexJSON(0, false, "block", "call", "-b", block, "program_status")
	if err != nil {
		return nil, err
	}
	found := provider.RootStatus(answer)
	if found != nil {
		provider.Looked(block, found)
	}
	return found, nil
}

// Process is the block's processes: its child (the runner) and foreground job.
func (r *RexBackend) Process(block string) (*jsonvalue.Object, error) {
	return RexJSON(0, false, "block", "call", "-b", block, "process")
}

func (r *RexBackend) harnessGone(block string) (bool, error) {
	process, err := r.Process(block)
	if err != nil {
		return false, err
	}
	return goneIn(process), nil
}

// CaptureLines is the block's screen lines, collapsed; nil when unreadable.
func (r *RexBackend) CaptureLines(block string) []string {
	text, err := RexRun([]string{"capture", "-b", block, "--trim", "--unwrap"}, 0, false, "", nil)
	if err != nil {
		return nil
	}
	return collapse(text)
}

// look is Look with the block's root status record a caller has just read (found; read when !read).
func (r *RexBackend) look(lane string, record *jsonvalue.Object, found *jsonvalue.Object, read bool) Look {
	block, record := r.BlockOf(lane, record)
	if block == "" {
		return Look{Error: "agent_not_found"}
	}
	delete(lookTimes, block)
	var screen []string
	failed := func(err error) Look {
		code, _ := muxCode(err)
		return Look{Error: code}
	}
	if !read {
		var err error
		if found, err = r.Status(block); err != nil {
			return failed(err)
		}
	}
	if found != nil {
		if state, note := provider.Mapped(found); state != "" {
			if stamp := provider.ParseStamp(found.Value("updated_at")); stamp != nil {
				lookTimes[block] = float64(stamp.UnixNano()) / 1e9
			}
			return Look{Pane: block, State: state, Note: note}
		}
	}
	gone, err := r.harnessGone(block)
	if err != nil {
		return failed(err)
	}
	if gone {
		return Look{Error: "agent_not_found"}
	}
	text, err := RexRun([]string{"capture", "-b", block, "--trim", "--unwrap"}, 0, false, "", nil)
	if err == nil {
		screen = collapse(text)
	}
	kind, _ := record.Value("kind").(string)
	if dialog := dialogIn(screen, kind); dialog != "" {
		return Look{Pane: block, State: "blocked", Note: dialog}
	}
	if failure := HarnessError(screen); failure != "" {
		return Look{Pane: block, State: "idle", Note: failure}
	}
	return Look{Pane: block, State: "unknown"}
}

// Look is (block, state, error, note) of the lane's harness now.
func (r *RexBackend) Look(lane string, restore bool, record *jsonvalue.Object) Look {
	return r.look(lane, record, nil, false)
}

// LookTime is the updated_at of the root report the block's last look answered from.
func (r *RexBackend) LookTime(pane string) *float64 {
	if at, ok := lookTimes[pane]; ok {
		return &at
	}
	return nil
}

func (r *RexBackend) RestoreIdentity(string, *jsonvalue.Object) bool { return false }

// AgentName is the lane recorded in this block (Rex names no agents).
func (r *RexBackend) AgentName(pane string) (string, error) { return RecordedLane(pane), nil }

func (r *RexBackend) NamedAgent(string) string { return "" }

// WaitState waits until the harness is in one of until (nil: settled).
func (r *RexBackend) WaitState(target string, until []string, timeoutMS int) (string, string) {
	settled := until == nil
	if until == nil {
		until = SettledUntil
	}
	block, record := r.BlockOf(target, nil)
	if block == "" {
		return "", "pane_gone"
	}
	deadline := rexNow().Add(time.Duration(timeoutMS) * time.Millisecond)
	stream, err := rexStreamOf([]string{block}, "")
	if err != nil {
		stream = nil
	}
	defer func() {
		if stream != nil {
			stream.Close()
		}
	}()
	look, backstop := true, time.Time{}
	state, note := "", ""
	for {
		if look {
			seen := r.Look(block, true, record)
			if seen.Error != "" {
				if seen.Error == "agent_not_found" {
					return "", "pane_gone"
				}
				return "", seen.Error
			}
			state, note = seen.State, seen.Note
			look, backstop = false, rexNow().Add(seconds(FileBackstopS))
		}
		if contains(until, state) || (state == "blocked" && contains(until, "working")) {
			if state == "blocked" {
				return state, note
			}
			if settled && note != "" {
				return "failed", note
			}
			return state, ""
		}
		now := rexNow()
		left := deadline.Sub(now).Seconds()
		if left <= 0 {
			return "", "timeout"
		}
		if stream == nil {
			rexSleep(seconds(min(NoEventsPollS, left)))
			look = true
			continue
		}
		event, err := stream.Next(min(left, max(0, backstop.Sub(now).Seconds())))
		if err != nil {
			stream.Close()
			stream, look = nil, true
			continue
		}
		switch {
		case event == nil:
			look = !rexNow().Before(backstop)
		case event.Kind == "state" && event.State != "":
			state, note = event.State, event.Note
		default:
			look = true
		}
	}
}

// paste pastes text into block via `api call block.event`, retried once with its current session on NOT_FOUND.
// pasteRun and pasteJSON are the paste's rex calls (backend_rex.rex_run and rex_json, which the Python tests replace).
var (
	pasteRun  = RexRun
	pasteJSON = RexJSON
)

func (r *RexBackend) paste(block, text string, session any) error {
	payload := jsonvalue.NewObject("session_id", session, "block_id", block,
		"event", jsonvalue.NewObject("type", "paste", "payload", jsonvalue.NewObject("text", text)))
	_, err := pasteRun([]string{"api", "call", "block.event", jsonvalue.Dump(payload)}, 0, false, "", nil)
	if err == nil || rexStatus(err) != rexNotFound {
		return err
	}
	info, failure := pasteJSON(0, false, "block", "inspect", block, "--json")
	if failure != nil {
		return failure
	}
	fresh := info.Value("session_id")
	if !jsonvalue.Truthy(fresh) || jsonvalue.Eq(fresh, session) {
		return err
	}
	payload.Set("session_id", fresh)
	_, err = pasteRun([]string{"api", "call", "block.event", jsonvalue.Dump(payload)}, 0, false, "", nil)
	return err
}

// Submit pastes the prompt into the harness, presses Enter, and sees it start working.
func (r *RexBackend) Submit(lane, text string) (*string, string, string) {
	refuse := func(format string, args ...any) *string {
		message := fmt.Sprintf(format, args...)
		return &message
	}
	block, record := r.BlockOf(lane, nil)
	if block == "" {
		return refuse("Rex lane %s: the prompt failed (agent_not_found). Inspect the lane and its pane.", lane), "", ""
	}
	before, err := r.Status(block)
	if err != nil {
		code, _ := muxCode(err)
		return refuse("Rex lane %s: the prompt failed (%s). Inspect the lane and its pane.", lane, code), "", ""
	}
	state, note := "", ""
	if before != nil {
		state, note = provider.Mapped(before)
	}
	if state == "" {
		seen := r.look(block, record, before, true)
		if seen.Error != "" {
			return refuse("Rex lane %s: the prompt failed (%s). Inspect the lane and its pane.", lane, seen.Error),
				"", ""
		}
		state, note = seen.State, seen.Note
	}
	if state == "blocked" {
		message := fmt.Sprintf("Rex lane %s is waiting on a dialog, nothing was sent. Read the dialog in full.", lane)
		if note != "" {
			message += fmt.Sprintf(" It says: %s.", jsonvalue.Quote(cut(note, 300)))
		}
		return &message, "", ""
	}
	session := record.Value("workspace_id")
	if !jsonvalue.Truthy(session) {
		info, err := RexJSON(0, false, "block", "inspect", block, "--json")
		if err != nil {
			code, _ := muxCode(err)
			return refuse("Rex lane %s: the prompt failed (%s). Inspect the lane and its pane.", lane, code), "", ""
		}
		session = info.Value("session_id")
	}
	stream, err := rexStreamOf([]string{block}, "")
	if err != nil {
		stream = nil
	}
	shown, err := func() (string, error) {
		defer func() {
			if stream != nil {
				stream.Close()
			}
		}()
		if err := r.paste(block, text, session); err != nil {
			return "", err
		}
		time.Sleep(seconds(PasteSettleS))
		if _, err := RexRun([]string{"send-key", "-b", block, "enter"}, 0, false, "", nil); err != nil {
			return "", err
		}
		return r.awaitSubmitted(block, before, &stream)
	}()
	if err != nil {
		code, _ := muxCode(err)
		return refuse("Rex lane %s: the prompt failed (%s) once its text was going in; it may still have been "+
			"delivered: inspect the lane before resending.", lane, code), "", "unconfirmed"
	}
	if shown != "" {
		return nil, "", shown
	}
	return nil, " The submission showed no activity (timeout); it may still have been delivered: inspect before " +
		"resending.", "unconfirmed"
}

// awaitSubmitted is what the submission showed within SubmitS: working, blocked or exited; "" when nothing showed.
func (r *RexBackend) awaitSubmitted(block string, before *jsonvalue.Object, stream *provider.EventStream) (string,
	error) {
	deadline := rexNow().Add(seconds(SubmitS))
	stamp := before.Value("updated_at")
	parsed := provider.ParseStamp(stamp)
	look := *stream == nil
	for {
		if look {
			look = false
			found, err := r.Status(block)
			if err != nil {
				return "", err
			}
			if found != nil {
				mine := provider.ParseStamp(found.Value("updated_at"))
				var newer bool
				if mine != nil && parsed != nil {
					newer = mine.After(parsed.Time)
				} else {
					newer = !jsonvalue.Eq(found.Value("updated_at"), stamp)
				}
				if jsonvalue.Eq(found.Value("state"), "blocked") {
					return "blocked", nil
				}
				if jsonvalue.Eq(found.Value("state"), "working") || newer {
					return "working", nil
				}
			} else {
				gone, err := r.harnessGone(block)
				if err != nil {
					return "", err
				}
				if gone {
					return "exited", nil
				}
			}
		}
		left := deadline.Sub(rexNow()).Seconds()
		if left <= 0 {
			return "", nil
		}
		if *stream == nil {
			rexSleep(seconds(min(0.5, left)))
			look = true
			continue
		}
		event, err := (*stream).Next(min(left, submitBackstopS))
		if err != nil {
			(*stream).Close()
			*stream, look = nil, true
			continue
		}
		if event != nil && event.Kind == "state" && event.State != "" {
			if event.State == "working" || event.State == "blocked" {
				return event.State, nil
			}
			if event.UpdatedAt == nil || parsed == nil || event.UpdatedAt.After(parsed.Time) {
				return "working", nil
			}
			continue
		}
		look = true
	}
}

// ScreenLines is the lane's screen, collapsed; nil if unreadable.
func (r *RexBackend) ScreenLines(name string) []string {
	block, _ := r.BlockOf(name, nil)
	if block == "" {
		return nil
	}
	return r.CaptureLines(block)
}

// ScreenText is the lane's recent screen: (text, "") or (nil, error).
func (r *RexBackend) ScreenText(lane string, lines int) (*string, string) {
	block, _ := r.BlockOf(lane, nil)
	if block == "" {
		return nil, "agent_not_found"
	}
	text, err := RexRun([]string{"capture", "-b", block, "--trim", "--unwrap"}, 0, false, "", nil)
	if err != nil {
		code, _ := muxCode(err)
		return nil, code
	}
	if lines != 0 {
		rows := splitLines(text)
		text = strings.Join(rows[max(0, len(rows)-lines):], "\n") + "\n"
	}
	return &text, ""
}

// LaneSendKeys presses keys in the lane's block, one key per call.
func (r *RexBackend) LaneSendKeys(pane string, keys ...string) error {
	block, _ := r.BlockOf(pane, nil)
	if block == "" {
		return Fail("rex send-key failed (agent_not_found): no Rex block recorded for %s", pane)
	}
	for _, key := range keys {
		if _, err := RexRun([]string{"send-key", "-b", block, key}, 0, false, "", nil); err != nil {
			return err
		}
	}
	return nil
}

// ShellPID is the lane runner's pid (the block's child).
func (r *RexBackend) ShellPID(pane string, timeout *float64) (int, error) {
	bound := 0.0 // the call's own
	if timeout != nil {
		bound = *timeout
	}
	process, err := RexJSON(bound, false, "block", "call", "-b", pane, "process")
	if err != nil {
		return 0, err
	}
	pid, ok := jsonvalue.Int(process.Object("child").Value("pid"))
	if !ok {
		return 0, fmt.Errorf("KeyError: 'pid'")
	}
	return int(pid), nil
}

// WorkspaceLabel is the label of this machine's Rex session ("" when none).
func (r *RexBackend) WorkspaceLabel(session string) string {
	if session == "" {
		return ""
	}
	result, err := RexJSON(0, false, "ls", "--json")
	if err != nil {
		return ""
	}
	for _, row := range objects(result.Value("sessions")) {
		if jsonvalue.Eq(row.Value("session_id"), session) && row.Truthy("label") {
			return jsonvalue.Str(row.Value("label"))
		}
	}
	return ""
}

// HostSession is this machine's session for a forwarded start: (its ID, nil), or (its label, {"create_session"}).
func (r *RexBackend) HostSession(label string) (string, *jsonvalue.Object, error) {
	project := orDefault(label, "lanes")
	result, err := RexJSON(0, false, "ls", "--json")
	if err != nil {
		return "", nil, err
	}
	for _, row := range objects(result.Value("sessions")) {
		if jsonvalue.Eq(row.Value("label"), project) && row.Truthy("session_id") {
			return jsonvalue.Str(row.Value("session_id")), nil, nil
		}
	}
	return project, jsonvalue.NewObject("create_session", project), nil
}

// withPair is env with key set to value: replaced where it is (a dict's update), else appended.
func withPair(env [][2]string, key, value string) [][2]string {
	out := append([][2]string{}, env...)
	for index := range out {
		if out[index][0] == key {
			out[index][1] = value
			return out
		}
	}
	return append(out, [2]string{key, value})
}

// runnerCommand is the end of the rex call that opens a lane's block: its --env flags, then the lane runner's command.
func runnerCommand(name, cwd string, env [][2]string, argv []string, generation string) ([]string, error) {
	env = withPair(env, shared.LaneVar+"_GENERATION", generation) // {**env, ...}: once, in its place
	var forward [][2]string
	constants, marker := os.Getenv(shared.TestConstants), os.Getenv(shared.TestMarker)
	if constants != "" && marker != "" {
		forward = [][2]string{{shared.TestConstants, constants}, {shared.TestMarker, marker}}
	}
	if !isDir(cwd) {
		return nil, Fail("%s is not a directory (Rex would start the lane in your home directory)", cwd)
	}
	harness := argv[0]
	if found, err := exec.LookPath(argv[0]); err == nil {
		if absolute, err := filepath.Abs(found); err == nil {
			found = absolute
		}
		harness = found
	}
	argv = append([]string{harness}, argv[1:]...)
	forward = append([][2]string{{"XDG_STATE_HOME", os.Getenv("XDG_STATE_HOME")}}, forward...)
	var flags []string
	for _, pair := range env {
		flags = append(flags, "--env", pair[0]+"="+pair[1])
	}
	for _, pair := range forward {
		if pair[1] != "" {
			flags = append(flags, "--env", pair[0]+"="+pair[1])
		}
	}
	command := append(append(append(flags, "--"), runnerArgv()...), name, "--generation", generation, "--cwd", cwd, "--")
	return append(command, argv...), nil
}

// SplitLane is the lane's block beside anchor, labeled after the lane, running the lane runner. rex split names no window:
// the block's own is asked for.
func (r *RexBackend) SplitLane(name, anchor, side, workspace, cwd string, env [][2]string, argv []string,
	generation string) (*jsonvalue.Object, error) {
	command, err := runnerCommand(name, cwd, env, argv, generation)
	if err != nil {
		return nil, err
	}
	made, err := RexJSON(0, false, append([]string{"split", "-b", anchor, "--split", side, "-s", workspace, "--label", name,
		"-c", cwd, "--focus=false", "--interactive", "--json"}, command...)...)
	if err != nil {
		return nil, err
	}
	block := ""
	if ids, _ := jsonvalue.List(made.Value("block_ids")); len(ids) > 0 {
		block, _ = ids[0].(string)
	}
	if block == "" {
		return nil, Fail("rex split returned no block")
	}
	info, err := RexJSON(0, false, "block", "inspect", block, "--json")
	if err != nil {
		RexRun([]string{"block", "close", block}, 0, false, "", nil)
		return nil, err
	}
	return jsonvalue.NewObject("tab", jsonvalue.NewObject("tab_id", info.Object("block").Value("window_id")), "root_pane",
		jsonvalue.NewObject("pane_id", block)), nil
}

// OpenLane is the lane's window (labeled after the lane) running the lane runner.
func (r *RexBackend) OpenLane(name, workspace, cwd string, created *jsonvalue.Object, movedCwd bool, env [][2]string,
	argv []string, generation string) (*jsonvalue.Object, error) {
	command, err := runnerCommand(name, cwd, env, argv, generation)
	if err != nil {
		return nil, err
	}
	var opened *jsonvalue.Object
	if session := jsonvalue.Str(created.Value("create_session")); created.Truthy("create_session") {
		args := append([]string{"new", session, "--window", name, "-c", cwd, "--interactive", "--json"}, command...)
		made, err := RexJSON(0, false, args...)
		if err != nil {
			return nil, err
		}
		windows := objects(made.Value("initial_windows"))
		first := jsonvalue.NewObject()
		if len(windows) > 0 {
			first = windows[0]
		}
		opened = jsonvalue.NewObject("window_id", first.Value("window_id"), "block_ids", first.Value("block_ids"),
			"session_id", made.Value("session_id"))
	} else {
		args := append([]string{"window", "new", name, "-s", workspace, "-c", cwd, "--focus=false", "--interactive",
			"--json"}, command...)
		if opened, err = RexJSON(0, false, args...); err != nil {
			return nil, err
		}
	}
	block := ""
	if ids, _ := jsonvalue.List(opened.Value("block_ids")); len(ids) > 0 {
		block = jsonvalue.Str(ids[0])
	}
	if block == "" {
		return nil, Fail("rex window new returned no block")
	}
	result := jsonvalue.NewObject("tab", jsonvalue.NewObject("tab_id", opened.Value("window_id")),
		"root_pane", jsonvalue.NewObject("pane_id", block))
	if opened.Truthy("session_id") {
		result.Set("workspace_id", opened.Value("session_id"))
	}
	if _, err := RexRun([]string{"block", "rename", block, name}, 0, false, "", nil); err != nil {
		RexRun([]string{"block", "close", block}, 0, false, "", nil)
		return nil, err
	}
	return result, nil
}

// StartAgent waits until the runner's harness reports (or its screen is still): see backend_rex.py.
func (r *RexBackend) StartAgent(name, kind, pane string, env [][2]string, argv []string) error {
	deadline := rexNow().Add(seconds(StartReadyS + readyS))
	stream, err := rexStreamOf([]string{pane}, "")
	if err != nil {
		stream = nil
	}
	defer func() {
		if stream != nil {
			stream.Close()
		}
	}()
	seenHarness, runnerSeen := false, false
	var stillDigest string
	var stillAt time.Time
	still := false
	process := jsonvalue.NewObject()
	var screen []string
	exitedText := func() string {
		tailLine := "(empty screen)"
		if len(screen) > 0 {
			tailLine = screen[len(screen)-1]
		}
		return fmt.Sprintf("%s: its %s exited at startup; its screen ends with %s", name, kind,
			jsonvalue.Quote(cut(tailLine, 200)))
	}
	agentBlockedKind := provider.Has(r, shared.AgentBlockedKind)
	round := func() (bool, error) {
		signing := false
		found, err := r.Status(pane)
		if err != nil {
			return false, err
		}
		if found != nil && agentBlockedKind && signInRecord(found, kind) {
			if signingIn(r.CaptureLines(pane)) {
				signing = true
			} else {
				again, err := r.Status(pane)
				if err != nil {
					return false, err
				}
				if again != nil && signInRecord(again, kind) {
					if jsonvalue.Eq(again.Value("updated_at"), found.Value("updated_at")) {
						return false, Fail("%s: agy is not signed in (%s) (login_required)", name,
							provider.StatusNote(again))
					}
					signing = true
				}
				found = again
			}
		}
		if found != nil && !signing {
			state, note := provider.Mapped(found)
			if state == "blocked" {
				return false, Fail("%s stopped on a dialog (%s) (agent_not_ready)", name, orDefault(note, "blocked"))
			}
			if jsonvalue.Eq(found.Value("state"), "error") {
				return false, StartupError(name, orDefault(note, "error"))
			}
			if state != "" {
				return true, startupScreen(name, r.CaptureLines(pane))
			}
		}
		if process, err = r.Process(pane); err != nil {
			return false, err
		}
		screen = r.CaptureLines(pane)
		switch {
		case runningIn(process):
			seenHarness = true
		case goneIn(process) && (runnerSeen || seenHarness || runnerSaid(screen, name)):
			return false, Fail("%s", exitedText())
		case !runnerSeen:
			runnerSeen = runnerIn(process)
		}
		if dialogIn(screen, kind) != "" {
			return false, Fail("%s stopped on a startup dialog (agent_not_ready)", name)
		}
		if signing {
			still = false
		} else if seenHarness {
			sum := sha256.Sum256([]byte(strings.Join(screen, "\n")))
			digest := hex.EncodeToString(sum[:])
			now := rexNow()
			if len(screen) == 0 || !still || stillDigest != digest {
				still, stillDigest, stillAt = true, digest, now
			} else if now.Sub(stillAt).Seconds() >= QuietReadyS {
				return true, startupScreen(name, screen)
			}
		}
		if !rexNow().Before(deadline) {
			if goneIn(process) {
				return false, Fail("%s", exitedText())
			}
			if signing {
				return false, Fail("%s: agy was still signing in after %s s (timeout)", name, jsonvalue.FormatG(readyS))
			}
			return false, Fail("%s: not ready within %s s (timeout)", name, jsonvalue.FormatG(readyS))
		}
		return false, nil
	}
	for {
		done, err := round()
		if err != nil {
			if lane := asLane(err); lane != nil && lane.Status == rexNotFound {
				return Fail("%s: its block closed at startup (the runner found no start record, its working "+
					"directory was not the lane's, or the window was closed)", name)
			}
			return err
		}
		if done {
			return nil
		}
		left := deadline.Sub(rexNow()).Seconds()
		if stream != nil {
			if _, err := stream.Next(min(left, 0.5)); err == nil {
				continue
			}
			stream.Close()
			stream = nil
		}
		rexSleep(seconds(min(0.5, max(0, left))))
	}
}

// startupScreen is the StartupError of a screen a start called ready that ends on its harness's error line.
func startupScreen(name string, screen []string) error {
	if failure := HarnessError(screen); failure != "" {
		return StartupError(name, failure)
	}
	return nil
}

// CloseLane closes the lane's block, verified gone; "(pane_not_found)" for one already gone.
func (r *RexBackend) CloseLane(pane string) error {
	if _, err := RexJSON(0, false, "block", "inspect", pane, "--json"); err != nil {
		if rexStatus(err) == rexNotFound {
			return &LaneError{Message: "rex block close failed (pane_not_found)", Code: 1, MuxCode: "pane_not_found",
				HasMux: true}
		}
		return err
	}
	if _, err := RexRun([]string{"block", "close", pane}, 0, false, "", nil); err != nil {
		return err
	}
	if _, err := RexJSON(0, false, "block", "inspect", pane, "--json"); err != nil {
		if rexStatus(err) == rexNotFound {
			return nil
		}
		return err
	}
	return Fail("rex block close %s: the block is still open", pane)
}

// Notice is an OSC 9 notification on the caller's terminal, and a line on stderr.
func (r *RexBackend) Notice(title, body string, sound bool, timeout *float64) (string, error) {
	shown := shared.TerminalNotice(title + ": " + body)
	fmt.Fprintf(stderr, "notice: %s: %s\n", title, cut(collapseSpaces(body), 500))
	if shown {
		return "", nil
	}
	return "no Rex terminal took it (stderr only)", nil
}

// EventsUnavailableReason is why the stream cannot be used ("" when it may be).
func (r *RexBackend) EventsUnavailableReason() string {
	if _, err := RexBin(); err != nil {
		return errText(err)
	}
	return ""
}

func (r *RexBackend) CheckEvents() error {
	if reason := r.EventsUnavailableReason(); reason != "" {
		return &eventsError{reason}
	}
	return nil
}

// Events is the lane's `rex events` stream.
func (r *RexBackend) Events(panes []string) (provider.EventStream, error) {
	return rexStreamOf(panes, "")
}
