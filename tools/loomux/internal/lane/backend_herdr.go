package lane

// The Herdr backend: bounded calls to the Herdr CLI and what they say about panes and agents (backend_herdr.py).

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// laneMarkKeys is the lane marker a new tab's shell gets when it is created.
var laneMarkKeys = []string{"LOOMATIC_LANE"}

// herdrArgv is this machine's herdr.
func herdrArgv(args []string) []string { return append([]string{"herdr"}, args...) }

// callBound is how long a herdr call may take: its own --timeout (ms) plus CallS.
func callBound(args []string) float64 {
	for index, arg := range args {
		if arg == "--timeout" && index+1 < len(args) {
			if value, err := strconv.Atoi(args[index+1]); err == nil {
				return float64(value)/1000 + CallS
			}
			return CallS
		}
	}
	return CallS
}

// callResult is one finished call: its exit code and output.
type callResult struct {
	Code           int
	Stdout, Stderr string
}

// errCallTimedOut is a call killed past its bound.
var errCallTimedOut = errors.New("timed out")

// runBound runs argv (stdin closed) bounded by timeout seconds, in Current (a stop ends it with this process), and
// through finishedCall.
func runBound(argv []string, timeout float64, env []string) (callResult, error) {
	return boundedRun(argv, env, timeout, true)
}

// boundedRun is Popen.communicate(timeout=...) then, past the bound, kill and wait (not communicate: a child of the
// call may still hold its pipes): the call's output until its pipes close or the bound, whichever comes first;
// errCallTimedOut past it, the call killed and reaped. tracked: in Current while it runs, and through finishedCall.
func boundedRun(argv, env []string, timeout float64, tracked bool) (callResult, error) {
	return boundedRunUntil(argv, env, timeout, tracked, nil)
}

// callTimer is the bound of a call of argv just started: it fires timeout later (a seam: a test's hung fake times out
// only once it ran, however late a loaded machine first runs a new script, #600).
var callTimer = func(argv []string, timeout time.Duration) <-chan time.Time { return time.After(timeout) }

// errCallEnded is a call killed as its caller wanted no more of it.
var errCallEnded = errors.New("stopped")

// boundedRunUntil is boundedRun that also kills and reaps the call once end is closed: errCallEnded.
func boundedRunUntil(argv, env []string, timeout float64, tracked bool, end <-chan struct{}) (callResult, error) {
	command := exec.Command(argv[0], argv[1:]...)
	command.Env = env
	outRead, outWrite, err := os.Pipe()
	if err != nil {
		return callResult{}, err
	}
	errRead, errWrite, err := os.Pipe()
	if err != nil {
		outRead.Close()
		outWrite.Close()
		return callResult{}, err
	}
	command.Stdout, command.Stderr = outWrite, errWrite
	err = command.Start()
	outWrite.Close()
	errWrite.Close()
	if err != nil {
		outRead.Close()
		errRead.Close()
		return callResult{}, err
	}
	if tracked {
		Current.Add(command)
		defer Current.Remove(command)
	}
	var out, errOut bytes.Buffer
	copied := make(chan struct{}, 2)
	go func() { out.ReadFrom(outRead); copied <- struct{}{} }()
	go func() { errOut.ReadFrom(errRead); copied <- struct{}{} }()
	exited := make(chan *os.ProcessState, 1)
	go func() {
		state, _ := command.Process.Wait()
		exited <- state
	}()
	var timer <-chan time.Time
	if timeout > 0 {
		timer = callTimer(argv, seconds(timeout))
	}
	var state *os.ProcessState
	finished := 0
	killed := func(why error) (callResult, error) {
		command.Process.Kill()
		if state == nil {
			<-exited
		}
		outRead.Close()
		errRead.Close()
		return callResult{}, why
	}
	for state == nil || finished < 2 {
		select {
		case state = <-exited:
		case <-copied:
			finished++
		case <-timer:
			return killed(errCallTimedOut)
		case <-end:
			return killed(errCallEnded)
		}
	}
	outRead.Close()
	errRead.Close()
	code := provider.ExitCode(state)
	if tracked {
		finishedCall(code)
	}
	return callResult{code, out.String(), errOut.String()}, nil
}

// finishedCall is what a finished call goes through: stoppedWith (a seam: the Python tests mock stopped_with).
var finishedCall = func(code int) { stoppedWith(code) }

// startErrorText is how Python's Popen says argv[0] could not start.
func startErrorText(err error, program string) string { return shared.StartError(err, program) }

// herdrState is herdr(*args): one herdr call: (agent state, "") or ("", error code).
func herdrState(args ...string) (string, string) {
	done, err := runBound(herdrArgv(args), callBound(args), nil)
	if errors.Is(err, errCallTimedOut) {
		return "", "herdr_unresponsive"
	}
	if err != nil {
		return "", startErrorText(err, "herdr")
	}
	raw := done.Stdout
	if raw == "" {
		raw = done.Stderr
	}
	payload := jsonvalue.DecodeObject(raw)
	state := jsonvalue.Get(jsonvalue.Get(payload.Value("result"), "agent"), "agent_status")
	if jsonvalue.Truthy(state) {
		return jsonvalue.Str(state), ""
	}
	code := jsonvalue.Get(payload.Value("error"), "code")
	if jsonvalue.Truthy(code) {
		return "", jsonvalue.Str(code)
	}
	return "", fmt.Sprintf("exit %d", done.Code)
}

// HerdrJSON is herdr_json: a herdr call's `result`, or a LaneError with its error code (timeout: a tighter bound).
func HerdrJSON(timeout *float64, args ...string) (*jsonvalue.Object, error) {
	bound := callBound(args)
	if timeout != nil && *timeout != 0 {
		bound = *timeout
	}
	name := strings.Join(args[:min(2, len(args))], " ")
	done, err := runBound(herdrArgv(args), bound, nil)
	if errors.Is(err, errCallTimedOut) {
		return nil, &LaneError{Message: fmt.Sprintf("herdr %s failed (herdr_unresponsive)", name), Code: 1,
			MuxCode: "herdr_unresponsive", HasMux: true}
	}
	if err != nil {
		return nil, Fail("herdr %s: %s", name, startErrorText(err, "herdr"))
	}
	raw := done.Stdout
	if raw == "" {
		raw = done.Stderr
	}
	payload := jsonvalue.DecodeObject(raw)
	if done.Code == 0 {
		if result, ok := payload.Value("result").(*jsonvalue.Object); ok {
			return result, nil
		}
	}
	code := jsonvalue.Get(payload.Value("error"), "code")
	text := fmt.Sprintf("exit %d", done.Code)
	if jsonvalue.Truthy(code) {
		text = jsonvalue.Str(code)
	}
	return nil, &LaneError{Message: fmt.Sprintf("herdr %s failed (%s)", name, text), Code: 1, MuxCode: text,
		HasMux: true}
}

// herdrErrorCode is the error code of a herdr call's JSON answer ("" when it has none).
func herdrErrorCode(output string) string {
	code, _ := jsonvalue.Get(jsonvalue.DecodeObject(output).Value("error"), "code").(string)
	return code
}

// PaneRun types a command into the pane's shell, retrying herdr's pane_send_failed (its shell not up yet).
func PaneRun(pane, command string) error {
	deadline := time.Now().Add(StartReadyS * time.Second)
	pause := 0.25
	for {
		done, err := runBound(herdrArgv([]string{"pane", "run", pane, command}), CallS, nil)
		if errors.Is(err, errCallTimedOut) {
			return Fail("herdr pane run %s: Command '%s' timed out after %s seconds", pane,
				jsonvalue.Repr(herdrArgv([]string{"pane", "run", pane, command})), jsonvalue.FloatRepr(CallS))
		}
		if err != nil {
			return Fail("herdr pane run %s: %s", pane, startErrorText(err, "herdr"))
		}
		if done.Code == 0 {
			return nil
		}
		output := done.Stderr
		if output == "" {
			output = done.Stdout
		}
		code := herdrErrorCode(output)
		if code == "pane_send_failed" && time.Now().Add(seconds(pause)).Before(deadline) {
			time.Sleep(seconds(pause))
			pause = min(pause*2, 2.0)
			continue
		}
		detail := ""
		if code != "" {
			detail = code + ": "
		}
		detail += tail(collapseSpaces(output), 200)
		return Fail("herdr pane run %s failed (exit %d: %s)", pane, done.Code, detail)
	}
}

func untilArgs(until []string) []string {
	var out []string
	for _, state := range until {
		out = append(out, "--until", state)
	}
	return out
}

// HerdrBackend is the lane engine's Herdr provider: HerdrProvider's primitives on the lane's route, and a lane's
// agent through Herdr's own agent calls.
type HerdrBackend struct {
	*provider.HerdrProvider
}

// NewHerdrBackend is the Herdr backend for the tool "lane".
func NewHerdrBackend() *HerdrBackend {
	inner := provider.NewHerdr("lane")
	inner.Running = Current
	inner.ArgvHook = func(args []string) ([]string, error) { return herdrArgv(args), nil }
	return &HerdrBackend{inner}
}

// HerdrBackendOf is this process's Herdr backend (Named("herdr")) as one, for its own extras.
func HerdrBackendOf() *HerdrBackend {
	if backend, ok := Named("herdr").(*HerdrBackend); ok {
		return backend
	}
	return NewHerdrBackend()
}

// HerdrJSON is the backend's herdr_json.
func (h *HerdrBackend) HerdrJSON(timeout *float64, args ...string) (*jsonvalue.Object, error) {
	return HerdrJSON(timeout, args...)
}

func (h *HerdrBackend) Unresponsive() string   { return "herdr_unresponsive" }
func (h *HerdrBackend) RestoresIdentity() bool { return true }

// WorkspaceLabel is the label of this machine's Herdr workspace ("" when it has none or is not listed).
func (h *HerdrBackend) WorkspaceLabel(workspace string) string {
	if workspace == "" {
		return ""
	}
	result, err := HerdrJSON(nil, "workspace", "list")
	if err != nil {
		return ""
	}
	rows, _ := jsonvalue.List(result.Value("workspaces"))
	for _, item := range rows {
		row, _ := item.(*jsonvalue.Object)
		if jsonvalue.Eq(row.Value("workspace_id"), workspace) && row.Truthy("label") {
			return jsonvalue.Str(row.Value("label"))
		}
	}
	return ""
}

func objects(value any) []*jsonvalue.Object {
	items, _ := jsonvalue.List(value)
	var out []*jsonvalue.Object
	for _, item := range items {
		if row, ok := item.(*jsonvalue.Object); ok {
			out = append(out, row)
		}
	}
	return out
}

// objectList is whether value is a JSON list of objects only.
func objectList(value any) bool {
	items, ok := jsonvalue.List(value)
	if !ok {
		return false
	}
	for _, item := range items {
		if _, ok := item.(*jsonvalue.Object); !ok {
			return false
		}
	}
	return true
}

// OwnPane is the caller's Herdr pane: the one carrying its agent session, else HERDR_PANE_ID's; that one alone for a
// Codex on the shared app-server, whose pane it names by now (callerPane).
func (h *HerdrBackend) OwnPane() (*jsonvalue.Object, error) {
	result, err := HerdrJSON(nil, "pane", "list")
	if err != nil {
		return nil, err
	}
	panes := objects(result.Value("panes"))
	sessions := map[string]bool{}
	for _, key := range []string{"CODEX_THREAD_ID", "CLAUDE_CODE_SESSION_ID", "ANTIGRAVITY_CONVERSATION_ID"} {
		if value := os.Getenv(key); value != "" && !codexOwn.shared {
			sessions[value] = true
		}
	}
	var own []*jsonvalue.Object
	for _, pane := range panes {
		if value, ok := jsonvalue.Get(pane.Value("agent_session"), "value").(string); ok && sessions[value] {
			own = append(own, pane)
		}
	}
	if len(own) != 1 {
		own = nil
		for _, pane := range panes {
			if jsonvalue.Eq(pane.Value("pane_id"), os.Getenv("HERDR_PANE_ID")) {
				own = append(own, pane)
			}
		}
	}
	if len(own) != 1 {
		return nil, Fail("cannot find your own Herdr pane: no pane carries your agent session (Herdr learns it from "+
			"its harness hook; Codex runs hooks only once they are trusted) and HERDR_PANE_ID=%s is not a live pane "+
			"(a shared Codex app-server inherits it from another pane). Pass --workspace <id> from `herdr workspace "+
			"list`.", orDefault(os.Getenv("HERDR_PANE_ID"), "(unset)"))
	}
	return own[0], nil
}

// ResolveWorkspace is `--workspace`: the ID of the Herdr workspace with that ID or label.
func (h *HerdrBackend) ResolveWorkspace(target string) (string, error) {
	result, err := HerdrJSON(nil, "workspace", "list")
	if err != nil {
		return "", err
	}
	return PickWorkspace(result.Value("workspaces"), target, "workspace_id", "Herdr workspace", "herdr workspace list")
}

// Panes is the live panes; timeout: a tighter bound than CallS on its one call.
func (h *HerdrBackend) Panes(timeout *float64) ([]*jsonvalue.Object, error) {
	return h.panes(timeout, false)
}

// StrictPanes is Panes, with an answer that has no pane list an error (a check that fails closed: lane cleanup).
func (h *HerdrBackend) StrictPanes() ([]*jsonvalue.Object, error) {
	return h.panes(nil, true)
}

// panes is Panes; strict: an answer without a list of pane objects is an error, not no pane.
func (h *HerdrBackend) panes(timeout *float64, strict bool) ([]*jsonvalue.Object, error) {
	var bound *float64
	if timeout != nil {
		value := min(callBound([]string{"pane", "list"}), *timeout)
		if value <= 0.05 {
			return nil, &LaneError{Message: "herdr pane list failed (herdr_unresponsive)", Code: 1,
				MuxCode: "herdr_unresponsive", HasMux: true}
		}
		bound = &value
	}
	result, err := HerdrJSON(bound, "pane", "list")
	if err != nil {
		return nil, err
	}
	if strict && !objectList(result.Value("panes")) {
		return nil, &LaneError{Message: "herdr pane list answered without a pane list", Code: 1}
	}
	return objects(result.Value("panes")), nil
}

var trailingCode = regexp.MustCompile(`\(([^()]*)\)$`)

// codeOfMessage is the code at the end of an error's message, else the message.
func codeOfMessage(message string) string {
	if match := trailingCode.FindStringSubmatch(message); match != nil {
		return match[1]
	}
	return message
}

// Look is (pane, state, error, note) of the lane's agent now.
func (h *HerdrBackend) Look(lane string, restore bool, record *jsonvalue.Object) Look {
	result, err := HerdrJSON(nil, "agent", "get", lane)
	if err != nil {
		code := codeOfMessage(errText(err))
		if code != "agent_not_found" || !restore || !h.RestoreIdentity(lane, record) {
			return Look{Error: code}
		}
		if result, err = HerdrJSON(nil, "agent", "get", lane); err != nil {
			return Look{Error: code}
		}
	}
	agent := result.Object("agent")
	pane, state := textOf(agent.Value("pane_id")), textOf(agent.Value("agent_status"))
	setHerdrLookTime(pane, nil)
	if note, at := piFailureNote(lane); note != "" && contains([]string{"idle", "done", "unknown"}, state) {
		setHerdrLookTime(pane, at) // a tracker ignores a failure written before its send (#644)
		return Look{Pane: pane, State: "idle", Note: note}
	}
	if state == "unknown" && pane != "" {
		if failure := HarnessError(h.ScreenLines(pane)); failure != "" {
			return Look{Pane: pane, State: "idle", Note: failure}
		}
	}
	return Look{Pane: pane, State: state}
}

// LookTime is when the Pi failure record the pane's last look reported was written; nil for any other look (#644).
func (h *HerdrBackend) LookTime(pane string) *float64 { return herdrLookTime(pane) }

// RestoreIdentity gives the lane's name back to the unnamed agent in its recorded pane; whether it is back.
func (h *HerdrBackend) RestoreIdentity(lane string, record *jsonvalue.Object) bool {
	if !LaneName.MatchString(lane) {
		return false
	}
	if record == nil {
		record = LaneRecord(lane)
	}
	if !record.Truthy("pane_id") {
		return false
	}
	pane := jsonvalue.Str(record.Value("pane_id"))
	result, err := HerdrJSON(nil, "agent", "get", pane)
	agent, ok := result.Value("agent").(*jsonvalue.Object)
	if err != nil || !ok || agent.Truthy("name") {
		return false
	}
	if _, err := HerdrJSON(nil, "agent", "rename", pane, lane); err != nil {
		return false
	}
	Log(StatePath(lane, ".log"), fmt.Sprintf("restored the agent name %s in pane %s (its harness restarted)", lane,
		pane))
	return true
}

// AgentName is the name of the agent in a pane.
func (h *HerdrBackend) AgentName(pane string) (string, error) {
	result, err := HerdrJSON(nil, "agent", "get", pane)
	if err != nil {
		return "", err
	}
	agent, ok := result.Value("agent").(*jsonvalue.Object)
	if !ok {
		return "", fmt.Errorf("KeyError: 'agent'")
	}
	return textOf(agent.Value("name")), nil
}

// NamedAgent is the pane of a live agent called name ("" when there is none).
func (h *HerdrBackend) NamedAgent(name string) string {
	result, err := HerdrJSON(nil, "agent", "get", name)
	if err != nil {
		return ""
	}
	return textOf(result.Object("agent").Value("pane_id"))
}

func (h *HerdrBackend) failedUnknown(target string) string {
	look := h.Look(target, false, nil)
	if look.State == "idle" && look.Error == "" {
		return look.Note
	}
	return ""
}

// WaitState is `herdr agent wait` until one of until (nil: settled).
func (h *HerdrBackend) WaitState(target string, until []string, timeoutMS int) (string, string) {
	settled := until == nil
	asked := until
	if asked == nil {
		asked = KnownSettled
	}
	blind := contains(asked, "idle") && !contains(asked, "unknown")
	deadline := time.Now().Add(time.Duration(timeoutMS) * time.Millisecond)
	first := until
	if blind {
		first = append(append([]string{}, asked...), "unknown")
	}
	args := append(append([]string{"agent", "wait", target}, untilArgs(first)...), "--timeout", fmt.Sprint(timeoutMS))
	state, failure := herdrState(args...)
	if state == "unknown" && contains(asked, "idle") {
		if line := h.failedUnknown(target); line != "" {
			if settled {
				return "failed", line
			}
			return "idle", ""
		}
		if blind {
			left := int(jsonvalue.RoundInt(float64(time.Until(deadline).Milliseconds())))
			if left <= 0 {
				return "", "timeout"
			}
			args = append(append([]string{"agent", "wait", target}, untilArgs(until)...), "--timeout", fmt.Sprint(left))
			state, failure = herdrState(args...)
		}
	}
	if failure == "agent_not_found" {
		return "", "pane_gone"
	}
	if settled && (state == "idle" || state == "done") {
		if note, _ := piFailureNote(target); note != "" {
			return "failed", note // Pi's failure record: Herdr's state has no Pi error text (#644)
		}
		if line := HarnessError(h.ScreenLines(target)); line != "" {
			return "failed", line
		}
	}
	return state, failure
}

// Submit prompts the lane's agent and waits for it to show work.
// submitState is the submission's herdr call (herdrState; a seam: the Python tests replace backend_herdr.herdr).
var submitState = herdrState

func (h *HerdrBackend) Submit(lane, text string) (*string, string, string) {
	state, failure := submitState("agent", "prompt", lane, text, "--wait", "--until", "working", "--until", "blocked",
		"--timeout", fmt.Sprint(SubmitMS))
	if state != "" {
		if state == "blocked" {
			return nil, "", "blocked"
		}
		return nil, "", "working"
	}
	refuse := func(format string, args ...any) *string {
		message := fmt.Sprintf(format, args...)
		return &message
	}
	switch failure {
	case "agent_prompt_stalled", "timeout":
		return nil, fmt.Sprintf(" The submission showed no activity (%s); it may still have been delivered: inspect "+
			"before resending.", failure), "unconfirmed"
	case "agent_blocked":
		return refuse("Herdr lane %s is waiting on a dialog, nothing was sent. Read the dialog in full.", lane), "", ""
	case "herdr_unresponsive":
		return refuse("Herdr lane %s: the prompt failed (%s) with no answer from Herdr; it may still have been "+
			"delivered: inspect the lane before resending.", lane, failure), "", "unconfirmed"
	}
	return refuse("Herdr lane %s: the prompt failed (%s). Inspect the lane and its pane.", lane, failure), "", ""
}

// ScreenLines is the lane's screen, lines with runs of spaces collapsed; nil if unreadable.
func (h *HerdrBackend) ScreenLines(name string) []string {
	text, _ := h.ScreenText(name, 0)
	if text == nil {
		return nil
	}
	return collapse(*text)
}

// collapse is screen lines with runs of spaces collapsed, blank ones dropped.
func collapse(text string) []string {
	out := []string{}
	for _, line := range splitLines(text) {
		if strings.TrimSpace(line) != "" {
			out = append(out, collapseSpaces(line))
		}
	}
	return out
}

// ScreenText is the lane's recent screen: (text, "") or (nil, error); by name first, then by its recorded pane.
func (h *HerdrBackend) ScreenText(lane string, lines int) (*string, string) {
	targets := []string{lane}
	if pane := LaneRecord(lane).Str("pane_id"); pane != "" && pane != lane {
		targets = append(targets, pane)
	}
	failure := ""
	for _, target := range targets {
		args := []string{"agent", "read", target, "--source", "recent-unwrapped"}
		if lines != 0 {
			args = append(args, "--lines", fmt.Sprint(lines))
		}
		done, err := runBound(herdrArgv(args), CallS, nil)
		if errors.Is(err, errCallTimedOut) {
			return nil, "herdr_unresponsive"
		}
		if err != nil {
			return nil, startErrorText(err, "herdr")
		}
		if done.Code == 0 {
			text := done.Stdout
			return &text, ""
		}
		raw := done.Stdout
		if raw == "" {
			raw = done.Stderr
		}
		failure, _ = jsonvalue.Get(jsonvalue.DecodeObject(raw).Value("error"), "code").(string)
		if failure == "" {
			other := done.Stderr
			if other == "" {
				other = done.Stdout
			}
			failure = tail(collapseSpaces(other), 200)
		}
		if failure == "" {
			failure = fmt.Sprintf("exit %d", done.Code)
		}
	}
	return nil, failure
}

// LaneSendKeys presses keys in the lane's agent.
func (h *HerdrBackend) LaneSendKeys(pane string, keys ...string) error {
	_, err := HerdrJSON(nil, append([]string{"agent", "send-keys", pane}, keys...)...)
	return err
}

// ShellPID is the pid of the pane's shell.
func (h *HerdrBackend) ShellPID(pane string, timeout *float64) (int, error) {
	result, err := HerdrJSON(timeout, "pane", "process-info", "--pane", pane)
	if err != nil {
		return 0, err
	}
	value := jsonvalue.Get(result.Value("process_info"), "shell_pid")
	number, ok := jsonvalue.Int(value)
	if !ok {
		if text, isText := value.(string); isText {
			parsed, err := strconv.Atoi(strings.TrimSpace(text))
			if err != nil {
				return 0, err
			}
			return parsed, nil
		}
		return 0, fmt.Errorf("no shell pid")
	}
	return int(number), nil
}

// markFlags is the lane marker as a new pane's --env flag (StartAgent exports the rest in its shell).
func markFlags(env [][2]string) []string {
	var flags []string
	for _, pair := range env {
		if pair[0] == laneMarkKeys[0] {
			flags = append(flags, "--env", pair[0]+"="+pair[1])
		}
	}
	return flags
}

// SplitLane is the lane's pane beside anchor, labeled after the lane; the tab keeps its label.
func (h *HerdrBackend) SplitLane(name, anchor, side, workspace, cwd string, env [][2]string, argv []string,
	generation string) (*jsonvalue.Object, error) {
	direction := map[string]string{SplitRight: "right", SplitBelow: "down"}[side]
	args := append([]string{"pane", "split", anchor, "--direction", direction, "--cwd", cwd}, markFlags(env)...)
	made, err := HerdrJSON(nil, append(args, "--no-focus")...)
	if err != nil {
		return nil, err
	}
	pane, _ := made.Object("pane").Value("pane_id").(string)
	if pane == "" {
		return nil, Fail("herdr pane split returned no pane")
	}
	if _, err := HerdrJSON(nil, "pane", "rename", pane, name); err != nil {
		h.CloseLane(pane)
		return nil, err
	}
	return jsonvalue.NewObject("tab", jsonvalue.NewObject("tab_id", made.Object("pane").Value("tab_id")), "root_pane",
		jsonvalue.NewObject("pane_id", pane)), nil
}

// OpenLane is the lane's tab and pane, labeled after the lane.
func (h *HerdrBackend) OpenLane(name, workspace, cwd string, created *jsonvalue.Object, movedCwd bool, env [][2]string,
	argv []string, generation string) (*jsonvalue.Object, error) {
	made := created == nil
	if created != nil {
		if _, err := HerdrJSON(nil, "tab", "rename", jsonvalue.Str(jsonvalue.Get(created.Value("tab"), "tab_id")),
			name); err != nil {
			return nil, err
		}
		if movedCwd {
			if err := PaneRun(jsonvalue.Str(jsonvalue.Get(created.Value("root_pane"), "pane_id")),
				" cd "+shared.Quote(cwd)); err != nil {
				return nil, err
			}
		}
	} else {
		args := append([]string{"tab", "create", "--workspace", workspace, "--label", name, "--cwd", cwd}, markFlags(env)...)
		var err error
		if created, err = HerdrJSON(nil, append(args, "--no-focus")...); err != nil {
			return nil, err
		}
	}
	pane := jsonvalue.Str(jsonvalue.Get(created.Value("root_pane"), "pane_id"))
	if _, err := HerdrJSON(nil, "pane", "rename", pane, name); err != nil {
		if made {
			h.CloseLane(pane)
		}
		return nil, err
	}
	return created, nil
}

// StartAgent starts the lane's harness in its pane, named after the lane.
func (h *HerdrBackend) StartAgent(name, kind, pane string, env [][2]string, argv []string) error {
	word := func(value string) string {
		if value == "" {
			return ""
		}
		return shared.Quote(value)
	}
	command := " export"
	for _, key := range laneMarkKeys {
		for _, pair := range env {
			if pair[0] == key {
				command += " " + key + "=" + word(pair[1])
			}
		}
	}
	for _, pair := range env {
		if !contains(laneMarkKeys, pair[0]) {
			command += " " + pair[0] + "=" + word(pair[1])
		}
	}
	if keys := piScrubbedKeys(envValue(env, PiRouteVar)); len(keys) > 0 {
		command += "; unset " + strings.Join(keys, " ") // an OAuth route's API key: the login shell sourced it (#644)
	}
	if err := PaneRun(pane, command); err != nil {
		return err
	}
	deadline := time.Now().Add(StartReadyS * time.Second)
	for {
		args := append([]string{"agent", "start", name, "--kind", kind, "--pane", pane, "--timeout", "90000", "--"},
			argv[1:]...)
		_, err := HerdrJSON(nil, args...)
		if err == nil {
			break
		}
		if strings.Contains(errText(err), "agent_pane_busy") && time.Now().Before(deadline) {
			time.Sleep(500 * time.Millisecond)
			continue
		}
		return err
	}
	if note, _ := piFailureNote(name); note != "" {
		return StartupError(name, note) // Pi's failure record of its first turn (#644)
	}
	if failure := HarnessError(h.ScreenLines(name)); failure != "" {
		return StartupError(name, failure)
	}
	return nil
}

// CloseLane closes a pane; a LaneError ending "(pane_not_found)" for one already gone.
func (h *HerdrBackend) CloseLane(pane string) error {
	_, err := HerdrJSON(nil, "pane", "close", pane)
	return err
}

// Notice is a Herdr notification on this machine: "" when shown, else why not.
func (h *HerdrBackend) Notice(title, body string, sound bool, timeout *float64) (string, error) {
	args := []string{"notification", "show", title, "--body", body}
	if sound {
		args = append(args, "--sound", "request")
	}
	bound := 0.0
	if timeout != nil {
		bound = *timeout
	}
	done, err := runBound(herdrArgv(args), bound, nil)
	if err != nil {
		return "", err
	}
	if done.Code == 0 {
		return "", nil
	}
	return fmt.Sprintf("exit %d", done.Code), nil
}

func (h *HerdrBackend) EventsUnavailableReason() string { return "" }

// CheckEvents fails (EventsUnavailable) without the Herdr socket.
func (h *HerdrBackend) CheckEvents() error {
	socket := provider.SocketPath()
	if socket == "" || !exists(socket) {
		path := socket
		if path == "" {
			path = "None"
		}
		return &eventsError{"no Herdr socket at " + path}
	}
	return nil
}

// Events is the event stream about these panes on the lane's session.
func (h *HerdrBackend) Events(panes []string) (provider.EventStream, error) {
	return provider.NewHerdrStream(panes, provider.SocketPath(), "")
}
