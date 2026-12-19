package provider

// The Herdr provider (the Python's mux_herdr.provider): a pane is a Herdr pane (w1:p2). OpenPane creates a tab
// labeled label (its pane labeled the same) without focus and types the command into the tab's shell, which execs
// it: the shell's PID is then the program's, and the pane's identity (Herdr reuses pane IDs; a moved pane gets a new
// one, so Locate follows a pane by its label and shell PID both).

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// The Herdr provider's bounds.
const (
	NotifyMax         = 400
	TitleMax          = 160
	HerdrCallS        = 30.0
	HerdrStatusS      = 5.0
	HerdrHostsCommand = "herdr machine list"
	DefaultSocket     = ".config/herdr/herdr.sock"
)

var (
	herdrHostsArgs = []string{"machine", "list", "--json"}
	unusableChars  = regexp.MustCompile("[\\s\x00-\x1f\x7f]")
)

// UsableTarget is target when ssh can take it as its destination; "" otherwise.
func UsableTarget(target any) string {
	text, ok := target.(string)
	if !ok {
		return ""
	}
	text = strings.TrimSpace(text)
	if text == "" || strings.HasPrefix(text, "-") || unusableChars.MatchString(text) {
		return ""
	}
	return text
}

// HerdrHostsOf is the saved machines of `herdr machine list --json`'s output; ok false when it is not that shape.
func HerdrHostsOf(data any) ([]shared.Host, bool) {
	rows, ok := data.([]any)
	if !ok {
		return nil, false
	}
	hosts := []shared.Host{}
	for _, item := range rows {
		row, ok := item.(*jsonvalue.Object)
		if !ok || !row.Truthy("target") {
			continue
		}
		name := row.Value("label")
		if !jsonvalue.Truthy(name) {
			name = row.Value("id")
		}
		if !jsonvalue.Truthy(name) {
			name = row.Value("target")
		}
		host := shared.Host{Backend: "herdr", Name: jsonvalue.Str(name), Enabled: true}
		if id, present := row.Get("id"); present && id != nil {
			host.ID = shared.Ptr(jsonvalue.Str(id))
		}
		if enabled, present := row.Get("enabled"); present {
			host.Enabled = jsonvalue.Truthy(enabled)
		}
		if target := UsableTarget(row.Value("target")); target != "" {
			host.SSHTarget = shared.Ptr(target)
		} else {
			host.Unusable = shared.Ptr("its SSH target is not usable")
		}
		hosts = append(hosts, host)
	}
	return hosts, true
}

// HerdrStream is Herdr's event bus about some panes, as Events; Prefix starts its failures' messages.
type HerdrStream struct {
	events *Subscription
	Prefix string
}

// NewHerdrStream subscribes on socket ("" for none: the stream's error) with prefix ("herdr events: ").
func NewHerdrStream(panes []string, socket, prefix string) (*HerdrStream, error) {
	if socket == "" {
		return nil, Coded(prefix+"no Herdr socket for this session", EventsUnavailable)
	}
	var subscriptions []*jsonvalue.Object
	for _, pane := range panes {
		subscriptions = append(subscriptions, jsonvalue.NewObject("type", "pane.agent_status_changed", "pane_id", pane))
	}
	subscriptions = append(subscriptions, jsonvalue.NewObject("type", "pane.exited"),
		jsonvalue.NewObject("type", "pane.closed"), jsonvalue.NewObject("type", "pane.moved"))
	events, err := Subscribe(subscriptions, socket, 5)
	if err != nil {
		return nil, Coded(prefix+err.Error(), EventsUnavailable)
	}
	return &HerdrStream{events, prefix}, nil
}

func (s *HerdrStream) WakeOn(waker *Waker)  { s.events.WakeOn(waker) }
func (s *HerdrStream) Follow([]string) bool { return false }
func (s *HerdrStream) Close()               { s.events.Close() }

func (s *HerdrStream) Next(timeout float64) (*Event, error) {
	event, err := s.events.Next(timeout)
	if err != nil {
		return nil, Coded(s.Prefix+err.Error(), EventsUnavailable)
	}
	if event == nil {
		return nil, nil
	}
	name := strings.ReplaceAll(jsonvalue.Str(event.Value("event")), ".", "_")
	data := event.Value("data")
	pane := PaneOf(event)
	var panes []string
	if pane != "" {
		panes = append(panes, pane)
	}
	if name == "pane_exited" || name == "pane_closed" || name == "pane_moved" {
		if previous := jsonvalue.Get(data, "previous_pane_id"); previous != nil && jsonvalue.Str(previous) != pane {
			panes = append(panes, jsonvalue.Str(previous))
		}
		return &Event{Kind: "changed", Panes: panes, Moved: name == "pane_moved"}, nil
	}
	state := jsonvalue.Get(data, "agent_status")
	stateText, _ := state.(string)
	return &Event{Kind: "state", Panes: panes, State: stateText, HasState: state != nil}, nil
}

// HerdrProvider is Provider over the herdr CLI, for one tool's seam; ArgvHook, when set, builds a call's argv (the
// lane engine's: a lane's route).
type HerdrProvider struct {
	Tool     string
	CLINames []string
	ArgvHook func(args []string) ([]string, error)
	Running  Running
}

// NewHerdr is the Herdr provider for tool's seam (a tool without one takes Herdr's own HERDR_BIN_PATH).
func NewHerdr(tool string) *HerdrProvider {
	names := []string{"HERDR_BIN_PATH"}
	if seams, ok := shared.Seams[tool]; ok {
		names = seams["herdr"].CLIEnv
	}
	return &HerdrProvider{Tool: tool, CLINames: names}
}

func (p *HerdrProvider) Name() string                      { return "herdr" }
func (p *HerdrProvider) Label() string                     { return "Herdr" }
func (p *HerdrProvider) Place() string                     { return "tab" }
func (p *HerdrProvider) WorkspaceMetavar() string          { return "WORKSPACE" }
func (p *HerdrProvider) PaneEnv() string                   { return "HERDR_PANE_ID" }
func (p *HerdrProvider) Capabilities() []shared.Capability { return shared.Capabilities["herdr"] }
func (p *HerdrProvider) PaneNoun() string                  { return "pane" }
func (p *HerdrProvider) IDKeys() []string                  { return []string{"pane_id", "tab_id", "workspace_id"} }

// Binary is the first of the seam's variables that is set, else herdr on PATH.
func (p *HerdrProvider) Binary() (string, error) {
	for _, name := range p.CLINames {
		if value := os.Getenv(name); value != "" {
			return value, nil
		}
	}
	if found := shared.LookPath("herdr"); found != "" {
		return found, nil
	}
	hint := "put herdr on PATH"
	if len(p.CLINames) > 0 {
		hint = "set " + p.CLINames[0] + " to its CLI"
	}
	return "", Fail("herdr not found: install Herdr, or %s", hint)
}

// Argv is the argv of one herdr call.
func (p *HerdrProvider) Argv(args []string) ([]string, error) {
	if p.ArgvHook != nil {
		return p.ArgvHook(args)
	}
	binary, err := p.Binary()
	if err != nil {
		return nil, err
	}
	return append([]string{binary}, args...), nil
}

// Herdr is one herdr call: its result, or the error with Herdr's error code as the message's tail.
func (p *HerdrProvider) Herdr(timeout float64, args ...string) (*jsonvalue.Object, error) {
	argv, err := p.Argv(args)
	if err != nil {
		return nil, err
	}
	done, err := BoundedCall(argv, nil, timeout, p.Running)
	if err != nil {
		text := shared.OSErrorText(err)
		if timedOut, ok := err.(*ErrCallTimeout); ok {
			text = timedOut.Error()
		}
		return nil, Fail("herdr %s: %s", CallName(args), text)
	}
	raw := done.Stdout
	if raw == "" {
		raw = done.Stderr
	}
	if raw == "" {
		raw = "{}"
	}
	payload := jsonvalue.DecodeObject(raw)
	if payload == nil {
		payload = jsonvalue.NewObject()
	}
	if done.Code == 0 {
		if result, ok := payload.Value("result").(*jsonvalue.Object); ok {
			return result, nil
		}
		return jsonvalue.NewObject(), nil
	}
	detail, _ := payload.Value("error").(*jsonvalue.Object)
	code := detail.Value("code")
	if !jsonvalue.Truthy(code) {
		lines := shared.SplitLines(strings.TrimSpace(done.Stderr))
		if len(lines) > 0 {
			code = lines[0]
		} else {
			code = fmt.Sprintf("exit %d", done.Code)
		}
	}
	text := jsonvalue.Str(code)
	return nil, Coded(fmt.Sprintf("herdr %s failed (%s)", CallName(args), text), text)
}

// PaneInfo is `herdr pane get`'s pane, or nil when there is no such pane.
func (p *HerdrProvider) PaneInfo(pane string) (*jsonvalue.Object, error) {
	result, err := p.Herdr(HerdrCallS, "pane", "get", pane)
	if err != nil {
		if code, _ := CodeOf(err); code == "pane_not_found" {
			return nil, nil
		}
		return nil, err
	}
	if info, ok := result.Value("pane").(*jsonvalue.Object); ok && info.Len() > 0 {
		return info, nil
	}
	return jsonvalue.NewObject(), nil
}

func positivePID(value any) (int64, bool) {
	pid, ok := jsonvalue.Int(value)
	return pid, ok && pid > 0
}

// PanePID is the pane's shell PID (its identity); 0 when Herdr cannot say.
func (p *HerdrProvider) PanePID(pane string) int64 {
	result, err := p.Herdr(HerdrCallS, "pane", "process-info", "--pane", pane)
	if err != nil {
		return 0
	}
	pid, _ := positivePID(jsonvalue.Get(result.Value("process_info"), "shell_pid"))
	return pid
}

// owned is whether pane is the recorded one: labeled label and its shell the recorded one.
func (p *HerdrProvider) owned(ids IDs, pane string, foundLabel any, label string) (bool, error) {
	pid, ok := positivePID(ids.Value("pane_pid"))
	if !ok || foundLabel != label {
		return false, nil
	}
	shell := p.PanePID(pane)
	if shell == 0 {
		info, err := p.PaneInfo(pane)
		if err != nil {
			return false, err
		}
		if info != nil {
			return false, Fail("cannot verify shell identity for %s; inspect it before retrying", pane)
		}
	}
	return shell == pid, nil
}

func (p *HerdrProvider) OwnIDs() IDs {
	if pane := OwnWorkspaceTerminal("herdr", nil); pane != "" {
		return jsonvalue.NewObject("pane_id", pane, "pane_pid", int64(os.Getpid()))
	}
	return jsonvalue.NewObject()
}

func (p *HerdrProvider) OwnWorkspace() (string, error) {
	pane := OwnWorkspaceTerminal("herdr", nil)
	if pane == "" {
		return "", Fail("not in a Herdr pane (HERDR_PANE_ID is unset): pass --workspace (an ID or a label)")
	}
	result, err := p.Herdr(HerdrCallS, "pane", "get", pane)
	if err != nil {
		return "", Fail("cannot tell your Herdr workspace (%v); pass --workspace ID", err)
	}
	workspace := jsonvalue.Get(result.Value("pane"), "workspace_id")
	if !jsonvalue.Truthy(workspace) {
		return "", Fail("cannot tell your Herdr workspace (herdr pane get names none); pass --workspace ID")
	}
	return jsonvalue.Str(workspace), nil
}

func (p *HerdrProvider) ResolveWorkspace(target string) (string, error) {
	listing, err := p.Herdr(HerdrCallS, "workspace", "list")
	if err != nil {
		return "", err
	}
	return PickWorkspace(listing.Value("workspaces"), target, "workspace_id", "Herdr workspace",
		"herdr workspace list")
}

func (p *HerdrProvider) Workspaces() ([]Workspace, error) {
	listing, err := p.Herdr(HerdrCallS, "workspace", "list")
	if err != nil {
		return nil, err
	}
	rows, _ := jsonvalue.List(listing.Value("workspaces"))
	var out []Workspace
	for _, item := range rows {
		if row, ok := item.(*jsonvalue.Object); ok && row.Truthy("workspace_id") {
			out = append(out, Workspace{row.Str("workspace_id"), row.Str("label")})
		}
	}
	return out, nil
}

// ServerSocket is the socket of the Herdr session this provider's calls reach.
func (p *HerdrProvider) ServerSocket() string { return SocketPath() }

func (p *HerdrProvider) ServerID() (string, error) {
	socket := p.ServerSocket()
	if socket == "" {
		return "", Fail("cannot tell the Herdr server: no session socket (HERDR_SOCKET_PATH is unset and there is"+
			" no ~/%s)", DefaultSocket)
	}
	if socket == "~" || strings.HasPrefix(socket, "~/") { // expanduser(): ~user is not this home
		socket = filepath.Join(shared.Home(), strings.TrimPrefix(socket, "~"))
	}
	return resolvePath(socket), nil
}

// resolvePath is Path.resolve(): absolute, symlinks resolved as far as the path exists.
func resolvePath(path string) string {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	if resolved, err := filepath.EvalSymlinks(absolute); err == nil {
		return resolved
	}
	parent, base := filepath.Split(absolute)
	if parent == absolute || parent == "" {
		return absolute
	}
	return filepath.Join(resolvePath(filepath.Clean(parent)), base)
}

func (p *HerdrProvider) PaneInstance(pane string) (string, error) {
	result, err := p.Herdr(HerdrCallS, "pane", "process-info", "--pane", pane)
	if err != nil {
		if code, _ := CodeOf(err); code == "pane_not_found" {
			return "", nil
		}
		return "", err
	}
	pid, ok := positivePID(jsonvalue.Get(result.Value("process_info"), "shell_pid"))
	if !ok {
		return "", Fail("cannot tell the instance of %s: Herdr names no shell PID for it", pane)
	}
	alive, started := shared.PidIdentity(pid)
	if !alive {
		return "", nil
	}
	epoch, ok := shared.ParseLstart(started)
	if !ok {
		return "", Fail("cannot tell the instance of %s: no start time for its shell %d (ps)", pane, pid)
	}
	return fmt.Sprintf("%d@%d", pid, epoch), nil
}

// TypedLine is the line typed into the tab's shell: exec env K=V ... argv.
func TypedLine(argv []string, env []KV) string {
	var words []string
	for _, kv := range env {
		words = append(words, shared.Quote(kv.Key+"="+kv.Value))
	}
	return "exec env " + strings.Join(words, " ") + " " + shared.Join(argv)
}

func (p *HerdrProvider) OpenPane(workspace, label, cwd string, argv []string, env []KV) (IDs, error) {
	line := TypedLine(argv, env)
	created, err := p.Herdr(HerdrCallS, "tab", "create", "--workspace", workspace, "--label", label, "--cwd", cwd,
		"--no-focus")
	if err != nil {
		return nil, err
	}
	pane := jsonvalue.Str(orNil(jsonvalue.Get(created.Value("root_pane"), "pane_id")))
	tab := jsonvalue.Str(orNil(jsonvalue.Get(created.Value("tab"), "tab_id")))
	if pane == "" {
		return nil, Fail("herdr tab create returned no pane")
	}
	var pid int64
	err = func() error {
		if _, err := p.Herdr(HerdrCallS, "pane", "rename", pane, label); err != nil {
			return err
		}
		if pid = p.PanePID(pane); pid == 0 {
			return Fail("herdr pane process-info names no shell for %s", pane)
		}
		_, err := p.Herdr(HerdrCallS, "pane", "run", pane, line)
		return err
	}()
	if err != nil {
		p.Herdr(HerdrCallS, "pane", "close", pane)
		return nil, err
	}
	return jsonvalue.NewObject("workspace_id", workspace, "tab_id", tab, "pane_id", pane, "pane_pid", pid), nil
}

// orNil is `value or ""`.
func orNil(value any) any {
	if !jsonvalue.Truthy(value) {
		return ""
	}
	return value
}

func (p *HerdrProvider) OpenWorkspace(workspaceLabel, label, cwd string, argv []string, env []KV) (IDs, error) {
	made, err := p.Herdr(HerdrCallS, "workspace", "create", "--label", workspaceLabel, "--cwd", cwd, "--no-focus")
	if err != nil {
		return nil, err
	}
	workspace := ""
	if found, ok := made.Value("workspace").(*jsonvalue.Object); ok {
		workspace = jsonvalue.Str(orNil(found.Value("workspace_id")))
	}
	idle := ""
	if root, ok := made.Value("root_pane").(*jsonvalue.Object); ok {
		idle = jsonvalue.Str(orNil(root.Value("pane_id")))
	}
	defer func() {
		if idle != "" {
			p.Herdr(HerdrCallS, "pane", "close", idle)
		}
	}()
	if workspace == "" {
		return nil, Fail("herdr workspace create returned no workspace_id")
	}
	return p.OpenPane(workspace, label, cwd, argv, env)
}

func (p *HerdrProvider) Locate(ids IDs, label string) (IDs, error) {
	pane := ids.Value("pane_id")
	if !jsonvalue.Truthy(pane) {
		return nil, nil
	}
	paneText := jsonvalue.Str(pane)
	info, err := p.PaneInfo(paneText)
	if err != nil {
		return nil, err
	}
	if info != nil {
		mine, err := p.owned(ids, paneText, info.Value("label"), label)
		if err != nil {
			return nil, err
		}
		if mine {
			row := jsonvalue.NewObject("pane_id", orDefault(info.Value("pane_id"), paneText)).Update(info)
			return moved(ids, row), nil
		}
	}
	rows, err := p.labeled(label)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		other := jsonvalue.Str(orNil(row.Value("pane_id")))
		if other == "" || other == paneText {
			continue
		}
		mine, err := p.owned(ids, other, row.Value("label"), label)
		if err != nil {
			return nil, err
		}
		if mine {
			return moved(ids, row), nil
		}
	}
	return nil, nil
}

func orDefault(value, fallback any) any {
	if jsonvalue.Truthy(value) {
		return value
	}
	return fallback
}

func moved(ids IDs, row *jsonvalue.Object) IDs {
	out := ids.Copy()
	out.Set("pane_id", jsonvalue.Str(row.Value("pane_id")))
	out.Set("tab_id", orDefault(row.Value("tab_id"), ids.Value("tab_id")))
	out.Set("workspace_id", orDefault(row.Value("workspace_id"), ids.Value("workspace_id")))
	return out
}

func (p *HerdrProvider) labeled(label string) ([]*jsonvalue.Object, error) {
	result, err := p.Herdr(HerdrCallS, "pane", "list")
	if err != nil {
		return nil, err
	}
	rows, _ := jsonvalue.List(result.Value("panes"))
	var out []*jsonvalue.Object
	for _, item := range rows {
		if row, ok := item.(*jsonvalue.Object); ok && row.Value("label") == label {
			out = append(out, row)
		}
	}
	return out, nil
}

func (p *HerdrProvider) PaneAlive(pane string) (bool, error) {
	info, err := p.PaneInfo(pane)
	return info != nil, err
}

func (p *HerdrProvider) PaneBusy(pane string) (bool, error) {
	result, err := p.Herdr(HerdrCallS, "pane", "process-info", "--pane", pane)
	if err != nil {
		if code, _ := CodeOf(err); code == "pane_not_found" {
			return false, nil
		}
		return false, err
	}
	info, _ := result.Value("process_info").(*jsonvalue.Object)
	shell := info.Value("shell_pid")
	rows, _ := jsonvalue.List(info.Value("foreground_processes"))
	for _, item := range rows {
		if row, ok := item.(*jsonvalue.Object); ok && !jsonvalue.Eq(row.Value("pid"), shell) {
			return true, nil
		}
	}
	return false, nil
}

func (p *HerdrProvider) ListPanes(workspace *string) ([]Pane, error) {
	result, err := p.Herdr(HerdrCallS, "pane", "list")
	if err != nil {
		return nil, err
	}
	rows, _ := jsonvalue.List(result.Value("panes"))
	var out []Pane
	for _, item := range rows {
		row, ok := item.(*jsonvalue.Object)
		if !ok || (workspace != nil && row.Value("workspace_id") != *workspace) {
			continue
		}
		pane := Pane{PaneID: jsonvalue.Str(orNil(row.Value("pane_id"))), WindowID: row.Text("tab_id"),
			WorkspaceID: row.Text("workspace_id")}
		if label, ok := row.Get("label"); ok && label != nil {
			text := jsonvalue.Str(label)
			pane.Label = &text
		}
		out = append(out, pane)
	}
	return out, nil
}

func (p *HerdrProvider) ClosePane(pane string) error {
	_, err := p.Herdr(HerdrCallS, "pane", "close", pane)
	if err != nil {
		if code, _ := CodeOf(err); code != "pane_not_found" {
			return err
		}
	}
	return nil
}

func (p *HerdrProvider) Describe(pane string) (string, string) {
	call := func(args ...string) *jsonvalue.Object {
		result, err := p.Herdr(DescribeS, args...)
		if err != nil {
			return jsonvalue.NewObject()
		}
		return result
	}
	info, _ := call("pane", "get", pane).Value("pane").(*jsonvalue.Object)
	label, workspace := info.Str("label"), info.Str("workspace_id")
	name := ""
	if workspace != "" {
		rows, _ := jsonvalue.List(call("workspace", "list").Value("workspaces"))
		for _, item := range rows {
			if row, ok := item.(*jsonvalue.Object); ok && row.Value("workspace_id") == workspace {
				name = row.Str("label")
				break
			}
		}
	}
	return name, label
}

func (p *HerdrProvider) SendText(pane, text string) error {
	_, err := p.Herdr(HerdrCallS, "pane", "send-text", pane, text)
	return err
}

func (p *HerdrProvider) SendKeys(pane string, keys ...string) error {
	_, err := p.Herdr(HerdrCallS, append([]string{"pane", "send-keys", pane}, keys...)...)
	return err
}

func (p *HerdrProvider) Capture(pane string, lines int) (string, error) {
	args := []string{"pane", "read", pane, "--source", "recent"}
	if lines > 0 {
		args = append(args, "--lines", fmt.Sprint(lines))
	}
	argv, err := p.Argv(args)
	if err != nil {
		return "", err
	}
	done, err := BoundedCall(argv, nil, HerdrCallS, p.Running)
	if err != nil {
		text := shared.OSErrorText(err)
		if timedOut, ok := err.(*ErrCallTimeout); ok {
			text = timedOut.Error()
		}
		return "", Fail("herdr pane read: %s", text)
	}
	if done.Code != 0 {
		raw := done.Stderr
		if raw == "" {
			raw = done.Stdout
		}
		if raw == "" {
			raw = "{}"
		}
		code := jsonvalue.Get(jsonvalue.Get(jsonvalue.DecodeObject(raw), "error"), "code")
		text := fmt.Sprintf("exit %d", done.Code)
		if jsonvalue.Truthy(code) {
			text = jsonvalue.Str(code)
		}
		return "", Coded(fmt.Sprintf("herdr pane read failed (%s)", text), text)
	}
	return strings.TrimRight(done.Stdout, "\n"), nil
}

func (p *HerdrProvider) AgentState(pane string) (string, error) {
	result, err := p.Herdr(HerdrCallS, "agent", "get", pane)
	if err != nil {
		if code, _ := CodeOf(err); code == "agent_not_found" || code == "pane_not_found" {
			return "", nil
		}
		return "", err
	}
	state := jsonvalue.Get(result.Value("agent"), "agent_status")
	if !jsonvalue.Truthy(state) {
		return "", nil
	}
	return jsonvalue.Str(state), nil
}

func (p *HerdrProvider) NamedAgentState(name string) (string, error) { return p.AgentState(name) }

func (p *HerdrProvider) Events(panes []string) (EventStream, error) {
	stream, err := NewHerdrStream(panes, SocketPath(), "herdr events: ")
	if err != nil {
		return nil, err
	}
	return stream, nil
}

func (p *HerdrProvider) Notify(title, body, sound string, here, whole bool) {
	var lines []string
	for _, line := range shared.SplitLines(body) {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	text := ""
	if len(lines) > 0 {
		if whole {
			text = strings.Join(lines, " ")
		} else if lines[0] == lines[len(lines)-1] {
			text = lines[0]
		} else {
			text = lines[0] + " … " + lines[len(lines)-1]
		}
	}
	text = strings.TrimSpace(control.ReplaceAllString(text, " "))
	if runes := []rune(text); len(runes) > NotifyMax && !whole {
		text = string(runes[:NotifyMax-3]) + "..."
	}
	p.Herdr(HerdrCallS, "notification", "show", title, "--body", text, "--sound", sound)
}

func (p *HerdrProvider) SidebarStatus(ids IDs, label, source, state, text string, opts StatusOptions) {
	var found IDs
	if label != "" {
		located, err := p.Locate(ids, label)
		if err != nil {
			return
		}
		found = located
	} else if ids.Truthy("pane_id") {
		found = ids.Copy()
	}
	if found == nil {
		return
	}
	pane := jsonvalue.Str(found.Value("pane_id"))
	var change []string
	if state == "clear" {
		change = []string{"--clear-title"}
		if opts.Record != "" || opts.Badge != "" {
			change = append(change, "--clear-state-labels")
		}
	} else {
		title := opts.Title
		if title == "" {
			title = text
		}
		title = strings.TrimSpace(control.ReplaceAllString(title, " "))
		if runes := []rune(title); len(runes) > TitleMax {
			title = string(runes[:TitleMax])
		}
		change = []string{"--title", title}
		if opts.Badge != "" {
			change = append(change, "--state-label", "working="+opts.Badge)
		}
	}
	p.Herdr(HerdrStatusS, append([]string{"pane", "report-metadata", pane, "--source", source}, change...)...)
}

func (p *HerdrProvider) PrepareNotify() {}

func (p *HerdrProvider) AgentReadHint(name, machine string) string {
	on := ""
	if machine != "" {
		on = " --machine " + machine
	}
	return fmt.Sprintf("herdr%s agent read %s --source recent-unwrapped", on, name)
}

func (p *HerdrProvider) ListHosts(timeout float64, env shared.Env) shared.HostListing {
	var names []string
	if _, ok := shared.Seams[p.Tool]; ok {
		names = p.CLINames
	}
	binary := ""
	for _, name := range names {
		if value := env.Get(name); value != "" {
			binary = value
			break
		}
	}
	if binary == "" {
		path, ok := env.Lookup("PATH")
		if !ok {
			path = shared.DefaultPath
		}
		binary = shared.LookPathIn("herdr", path)
	}
	if binary == "" {
		return shared.HostListing{Backend: "herdr", Command: HerdrHostsCommand, Status: "missing",
			Error: shared.Ptr("herdr not found on PATH")}
	}
	var entries []string
	if env == nil {
		entries = os.Environ()
	} else {
		entries = env.Entries()
	}
	data, failed := shared.HostListingJSON(append([]string{binary}, herdrHostsArgs...), "herdr", HerdrHostsCommand,
		timeout, entries, []any{}, -1)
	if failed != nil {
		return *failed
	}
	hosts, ok := HerdrHostsOf(data)
	if !ok {
		return shared.HostListing{Backend: "herdr", Command: HerdrHostsCommand, Status: "failed",
			Error: shared.Ptr(HerdrHostsCommand + " failed: unexpected JSON")}
	}
	return shared.HostListing{Backend: "herdr", Command: HerdrHostsCommand, Status: "listed", Hosts: hosts}
}

func (p *HerdrProvider) Where(label string, ids IDs) string {
	return fmt.Sprintf("tab %s (pane %s, tab %s, workspace %s)", label, jsonvalue.Str(ids.Value("pane_id")),
		jsonvalue.Str(ids.Value("tab_id")), jsonvalue.Str(ids.Value("workspace_id")))
}

func (p *HerdrProvider) ReadHint(pane Pane, workspace string) (string, string) {
	id := pane.PaneID
	if id == "" {
		id = "None"
	}
	return "pane " + id, fmt.Sprintf("herdr pane read %s --source recent", id)
}

func (p *HerdrProvider) ChildEnv() ([]KV, error) {
	if len(p.CLINames) == 0 {
		return nil, nil
	}
	binary, err := p.Binary()
	if err != nil {
		return nil, err
	}
	return []KV{{p.CLINames[0], binary}}, nil
}
