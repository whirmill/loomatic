package lane

// Remote lanes by forwarding (forwarding.py): a command about a lane on another machine runs there, in that
// machine's own `lane` (forwarded.go is the target's side). This file: the target, the pointer, cursors and the call.

import (
	"bufio"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/whirmill/loomatic/internal/jsonout"
	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

const (
	pointerKind  = ".forward"
	pendingKind  = ".forward-pending"
	hostsTimeout = 30.0
	waitSlackS   = 120.0
	textMax      = 2_000_000
)

// ShortS is a forwarded command other than a wait: LANE_FORWARD_TIMEOUT_S (300).
func ShortS() float64 {
	value, err := shared.LaneEnvFloat("FORWARD_TIMEOUT_S", 300.0)
	if err != nil {
		return 300.0
	}
	return value
}

// forwardPaneEnv are the pane variables (and what its Pi told this command) that never cross SSH, and a local child gets
// none.
var forwardPaneEnv = append([]string{"REX_BLOCK", "HERDR_PANE_ID", "HERDR_ENV", "HERDR_SOCKET_PATH", piListener,
	shared.LaneVar}, shared.LaneMarkers...)

// Target is a machine a command is forwarded to.
type Target struct {
	Label     string
	Backend   string
	SSHTarget string
	Local     bool
}

// Answer is a forwarded command's end.
type Answer struct {
	Code    int
	Stdout  string
	Trailer *jsonvalue.Object
	Stderr  string
}

// Refused is the trailer's error ("" for none).
func (a *Answer) Refused() string {
	if a.Trailer != nil && a.Trailer.Truthy("error") {
		return jsonvalue.Str(a.Trailer.Value("error"))
	}
	return ""
}

// ThisMachine is this machine as a target names it in its records and messages.
func ThisMachine() string {
	if label := shared.ConstantString("mux_lane.forwarding.MACHINE_LABEL", ""); label != "" {
		return label
	}
	host, _ := os.Hostname()
	return orDefault(strings.SplitN(host, ".", 2)[0], "coordinator")
}

// Resolve is the saved machine of `loomux hosts`: the launcher's backend's listing first, then the other's.
func Resolve(machine string) (Target, error) {
	var order []string
	if contains(shared.BackendNames, LauncherBackend) {
		order = append(order, LauncherBackend)
	}
	for _, name := range shared.BackendNames {
		if !contains(order, name) {
			order = append(order, name)
		}
	}
	var problems []string
	for _, backend := range order {
		listing := provider.New(backend, "lane").ListHosts(hostsTimeout, shared.ProcessEnv())
		if listing.Status != "listed" {
			problems = append(problems, fmt.Sprintf("%s: %s", listing.Command, derefOr(listing.Error, "None")))
			continue
		}
		var found *shared.Host
		for index := range listing.Hosts {
			if strings.EqualFold(listing.Hosts[index].Name, machine) {
				found = &listing.Hosts[index]
				break
			}
		}
		kind := shared.HostKinds[backend]
		if found == nil {
			problems = append([]string{fmt.Sprintf("no %s %s (%s)", kind, jsonvalue.Quote(machine), listing.Command)},
				problems...)
			continue
		}
		if !found.Enabled {
			return Target{}, Fail("the %s %s is disabled there (%s): enabling it is the user's", kind, found.Name,
				listing.Command)
		}
		if found.SSHTarget == nil || *found.SSHTarget == "" {
			return Target{}, Fail("the %s %s cannot be driven over SSH: %s", kind, found.Name, derefOr(found.Unusable,
				"None"))
		}
		return Target{found.Name, backend, *found.SSHTarget, false}, nil
	}
	what := strings.Join(problems, "; ")
	if what == "" {
		what = "no saved machine " + jsonvalue.Quote(machine)
	}
	return Target{}, Fail("%s (loomux hosts): saving one is the user's: rex server install --label %s ssh://USER@HOST, "+
		"or herdr machine add", what, machine)
}

func derefOr(value *string, fallback string) string {
	if value == nil {
		return fallback
	}
	return *value
}

// PointerPath is the lane's pointer file here.
func PointerPath(lane string) string { return StatePath(lane, pointerKind) }

// Pointer is the lane's pointer here: it runs on another machine; nil for any other name.
func Pointer(lane string) *jsonvalue.Object {
	if !LaneName.MatchString(lane) {
		return nil
	}
	data := readJSON(PointerPath(lane))
	if data != nil && data.Truthy("machine") && data.Truthy("pane_id") {
		return data
	}
	return nil
}

// Pointers is every pointer here, by lane name.
func Pointers() []LaneRecordPair {
	var out []LaneRecordPair
	for _, found := range shared.LaneRecords(pointerKind, nil) {
		if data := Pointer(found.Lane); data != nil {
			out = append(out, LaneRecordPair{found.Lane, data})
		}
	}
	return out
}

// TargetOf is the target a pointer names.
func TargetOf(record *jsonvalue.Object) Target {
	return Target{jsonvalue.Str(record.Value("machine")), record.Str("backend"), record.Str("target"), false}
}

// Expected is the instance a pointer binds: its block and start identity there.
func Expected(record *jsonvalue.Object) *jsonvalue.Object {
	out := jsonvalue.NewObject()
	for _, key := range []string{"pane_id", "generation", "started"} {
		if value, ok := record.Get(key); ok {
			out.Set(key, value)
		}
	}
	return out
}

// WritePointer writes the lane's pointer here, under the records lock: every writer of a pointer (this one,
// DropPointer, KeepBrief, KeepBriefBound) reads and writes it under that lock (#651).
func WritePointer(lane string, target Target, identity *jsonvalue.Object, coordinator string) error {
	data := merge(identity, jsonvalue.NewObject("machine", target.Label, "backend", strOrNone(target.Backend),
		"target", strOrNone(target.SSHTarget), "coordinator", strOrNone(coordinator), "forwarded",
		jsonvalue.Round(now(), 3)))
	path := PointerPath(lane)
	return RecordsLocked(nil, true, func() error {
		if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
			return err
		}
		return writeJSON(path, data)
	})
}

// PendingPath is the lane's pending pointer here: a start forwarded to another machine that has not confirmed yet.
func PendingPath(lane string) string { return StatePath(lane, pendingKind) }

// PendingPointer is the lane's pending pointer here (machine, target, nonce, branch, cwd); nil for none.
func PendingPointer(lane string) *jsonvalue.Object {
	if !LaneName.MatchString(lane) {
		return nil
	}
	data := readJSON(PendingPath(lane))
	if data != nil && data.Truthy("machine") && data.Truthy("nonce") {
		return data
	}
	return nil
}

// PendingPointers is every pending pointer here, by lane name.
func PendingPointers() []LaneRecordPair {
	var out []LaneRecordPair
	for _, found := range shared.LaneRecords(pendingKind, nil) {
		if data := PendingPointer(found.Lane); data != nil {
			out = append(out, LaneRecordPair{found.Lane, data})
		}
	}
	return out
}

// WritePending writes the lane's pending pointer before its start is forwarded: until a status there confirms the
// lane or its absence, it holds the name and the branch here.
// extra: fields kept with it (a placed start's origin and PLACEMENT record).
func WritePending(lane string, target Target, nonce, branch, cwd, coordinator string, extra ...*jsonvalue.Object) error {
	data := jsonvalue.NewObject("machine", target.Label, "backend", strOrNone(target.Backend), "target",
		strOrNone(target.SSHTarget), "nonce", nonce, "branch", strOrNone(branch), "cwd", cwd, "coordinator",
		strOrNone(coordinator), "pending", jsonvalue.Round(now(), 3))
	for _, fields := range extra {
		data = merge(fields, data)
	}
	path := PendingPath(lane)
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return err
	}
	return writeJSON(path, data)
}

// KeepPendingIntent notes in the lane's pending pointer (of the start nonce) the checkout that start kept there, while
// its left-behind record cannot be written, or the start is not confirmed: ResolvePending writes the record before the
// pointer goes, once no lane of it is there (#679).
func KeepPendingIntent(lane, nonce string, intent *jsonvalue.Object) error {
	current := PendingPointer(lane)
	if current == nil || !jsonvalue.Eq(current.Value("nonce"), nonce) {
		return Fail("its pending pointer is gone")
	}
	return writeJSON(PendingPath(lane), current.Set("checkout_intent", intent))
}

// DropPending removes the lane's pending pointer (only the start nonce names).
func DropPending(lane, nonce string) {
	if current := PendingPointer(lane); current != nil && jsonvalue.Eq(current.Value("nonce"), nonce) {
		os.Remove(PendingPath(lane))
	}
}

// DropPointer removes the lane's pointer (only the instance record names, when given) and the cursors kept here. The
// pointer is read and removed under the records lock (#651), so a pointer written meanwhile is never removed unread.
func DropPointer(lane string, record *jsonvalue.Object) bool {
	dropped := false
	RecordsLocked(nil, true, func() error {
		current := Pointer(lane)
		if current == nil || (record != nil && !jsonvalue.Eq(Expected(current), Expected(record))) {
			return nil
		}
		os.Remove(PointerPath(lane))
		dropped = true
		return nil
	})
	if !dropped {
		return false
	}
	if meta, err := LaneMeta(lane); err == nil { // the last send it forwarded there (#444): no lane to re-arm now
		os.Remove(filepath.Join(meta, forwardedSendName))
	}
	DropKeptCursors(lane)
	return true
}

// cursorOf is who's cursor of lane kept here, as a forwarded command carries it.
func cursorOf(lane, who string) *jsonvalue.Object {
	data := jsonvalue.NewObject("who", who)
	if path := toldPath(lane, who); path != "" { // an advisor lane's told cursor (#470), kept here
		if told := readJSON(path); told != nil {
			data.Set("told", told.Value("log"))
		}
	}
	if who != DefaultCaller {
		if meta, err := LaneMeta(lane); err == nil {
			if path, err := CursorPath(meta, who); err == nil {
				if kept := readJSON(path); kept != nil {
					data.Set("cursor", kept)
				}
			}
		}
	}
	return data
}

// applyAnswer takes a command's records here: the quota markers it set there.
func applyAnswer(answer *Answer) { applyQuota(answer.Trailer) }

// applyQuota keeps here the quota markers a forwarded command set there, each merged with the limits of the route's
// marker here not yet reset (MergeMarker: never shorter than either, #480).
func applyQuota(trailer *jsonvalue.Object) {
	items, _ := jsonvalue.List(trailer.Value("quota"))
	for _, item := range items {
		marker, ok := item.(*jsonvalue.Object)
		if !ok {
			continue
		}
		key, ok := marker.Value("key").(string)
		if !ok {
			continue
		}
		path := MarkerPath(key)
		if os.MkdirAll(filepath.Dir(path), 0o700) == nil {
			at := now()
			if existing := readJSON(path); existing.Len() > 0 && jsonvalue.Eq(existing.Value("key"), key) &&
				validUntil(existing) && !expiredMarker(existing, at) {
				marker = MergeMarker(existing, marker, at)
			}
			writeJSON(path, marker)
		}
	}
}

// Command is one command to forward.
type Command struct {
	Argv    []string
	Files   []any
	Lanes   []string
	Expect  *jsonvalue.Object
	Cursors *jsonvalue.Object
	Start   *jsonvalue.Object
	Held    bool
	Caller  *jsonvalue.Object
	Who     string
	// Interface is the forwarding interface the command needs (0: its default, commandInterface).
	Interface int
	// Fetch is a fetch's path, branch and this machine's commits (#407); nil for any other command.
	Fetch *jsonvalue.Object
	// Payload is the command's own data object in the envelope (env-files), on stdin only: never a word, never a file
	// there.
	Payload *jsonvalue.Object
	// HoldSends asks a forwarded watch to hold, on its first look, a lane whose recent send has no answered or
	// confirmed submission (recentHold): a --mine watch's per-machine watch, started again as its lanes change (#444).
	// An optional envelope field: a target that does not know it watches as before.
	HoldSends bool
}

// commandInterface is the interface a command is sent with: what it asks for, else StartInterfaceFloor for a start
// and the floor for any other command, so a target one version behind still answers for the lanes it runs.
func commandInterface(command *Command) int {
	if command.Interface != 0 {
		return command.Interface
	}
	if len(command.Argv) > 0 && command.Argv[0] == "start" {
		return startInterface() // a start with a base bundle asks for BundleInterface (ForwardStart)
	}
	return min(ForwardInterface(), ForwardInterfaceFloor)
}

// classBearing is whether command is a start carrying a role (and its class): one sent at ClassInterface (#649).
func classBearing(command *Command) bool {
	return len(command.Argv) > 0 && command.Argv[0] == "start" && command.Start.Value("role") != nil
}

// NewCommand is Command(argv) with its defaults.
func NewCommand(argv ...string) *Command {
	return &Command{Argv: argv, Files: []any{}, Expect: jsonvalue.NewObject(), Cursors: jsonvalue.NewObject(),
		Start: jsonvalue.NewObject(), Caller: jsonvalue.NewObject(), Who: DefaultCaller}
}

// File adds a file to the envelope: the word that stands for it.
func (c *Command) File(item *jsonvalue.Object) string {
	c.Files = append(c.Files, item)
	return fmt.Sprintf("%s%d", FileMark, len(c.Files)-1)
}

// TextFile is a local text file argument for the envelope.
func TextFile(path string) (*jsonvalue.Object, error) {
	data, err := os.ReadFile(expandUser(path))
	if err != nil {
		return nil, Fail("%s: %s", path, osErrorText(err))
	}
	if len(data) > textMax {
		return nil, Fail("%s: %d bytes is above the %d-byte bound of a forwarded file", path, len(data), textMax)
	}
	text := strings.TrimPrefix(string(data), "\uFEFF")
	if !utf8Valid(text) {
		return nil, Fail("%s: 'utf-8' codec can't decode bytes: invalid start byte", path)
	}
	return jsonvalue.NewObject("name", filepath.Base(path), "text", text), nil
}

// BinaryFile is put's source for the envelope.
func BinaryFile(path, name string) (*jsonvalue.Object, error) {
	data, err := os.ReadFile(expandUser(path))
	if err != nil {
		return nil, Fail("put: %s: %s", path, osErrorText(err))
	}
	if len(data) > PutMax {
		return nil, Fail("put: %d bytes is above the %d-byte bound", len(data), PutMax)
	}
	return jsonvalue.NewObject("name", name, "b64", base64.StdEncoding.EncodeToString(data)), nil
}

// callerObject is who forwards: this machine, the coordinator pane, the lane it runs in, and whether its rewake hook tells
// it its lanes' events (rewakeHooked).
func callerObject() *jsonvalue.Object {
	pane := CoordinatorPane()
	if Sub != nil {
		pane = Sub.Pane
	}
	data := jsonvalue.NewObject("machine", ThisMachine(), "pane", strOrNone(pane))
	if Sub != nil {
		data.Set("lane", Sub.Name)
	}
	if rewakeHooked() {
		data.Set(rewokenCaller, true)
	}
	return data
}

func envelopeOf(command *Command, target Target, nonce string) *jsonvalue.Object {
	data := jsonvalue.NewObject("interface", commandInterface(command), "nonce", nonce, "argv", command.Argv, "backend",
		strOrNone(target.Backend), "caller", merge(callerObject(), jsonvalue.NewObject("target", target.Label),
			command.Caller), "files", command.Files, "cursors", command.Cursors, "expect", command.Expect,
		"start", command.Start, "held", command.Held)
	if target.Local {
		data.Set("local", true)
	}
	if command.HoldSends {
		data.Set("hold_sends", true)
	}
	if command.Fetch != nil {
		data.Set("fetch", command.Fetch)
	}
	if command.Payload != nil {
		data.Set("payload", command.Payload)
	}
	return data
}

// LauncherArgv is this machine's `lane`, for a watch's local group: this program run as `lane`.
func LauncherArgv() []string { return []string{Self()} }

// forwardArgv is forwardArgvOf (a seam: the Python tests patch forwarding.forward_argv).
var forwardArgv = forwardArgvOf

// forwardArgvOf is the command that runs `lane forwarded --interface iface` on the target: over SSH, or here.
func forwardArgvOf(target Target, iface int) []string {
	words := []string{"forwarded", "--interface", fmt.Sprint(iface)}
	if target.Local {
		return append(LauncherArgv(), words...)
	}
	tool := []string{"lane"}
	if raw := shared.ConstantString("mux_lane.forwarding.REMOTE_TOOL", ""); raw != "" {
		if split, err := shared.Split(raw, false); err == nil {
			tool = split
		}
	}
	return shared.SSHArgv(target.SSHTarget, append(tool, words...), true, true)
}

// childEnv is a local child's environment: no pane variable.
func childEnv() []string {
	var out []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if !contains(forwardPaneEnv, key) {
			out = append(out, entry)
		}
	}
	return out
}

// newPipe is os.Pipe (a seam: a test makes one fail).
var newPipe = os.Pipe

// ReaderJoinS is how long a forwarded call still reads its output once its process ended (reader.join(timeout=5)).
const ReaderJoinS = 5

// CallOptions are Call's keyword arguments.
type CallOptions struct {
	Timeout float64
	Relay   bool
	Started func(*exec.Cmd, io.WriteCloser)
}

// Call runs one forwarded command: its stdout relayed (Relay) or kept; stderr always relayed. A LaneError
// (Unreachable for SSH's own failure) when the target never ran it.
func Call(target Target, command *Command, options CallOptions) (*Answer, error) {
	for _, lane := range command.Lanes {
		if !command.Cursors.Has(lane) {
			command.Cursors.Set(lane, cursorOf(lane, command.Who))
		}
	}
	nonce := tokenHex(16)
	text, err := jsonvalue.Dumps(envelopeOf(command, target, nonce), jsonout.Options{UTF8: true})
	if err != nil {
		return nil, err
	}
	line := text + "\n"
	iface := commandInterface(command)
	argv := forwardArgv(target, iface)
	process := exec.Command(argv[0], argv[1:]...)
	if target.Local {
		process.Args[0] = "lane" // the multi-call program runs as `lane`
		process.Env = childEnv()
	}
	// Its own output pipes, not exec's: Wait reaps the process alone, and a child of it that still holds them (an SSH
	// control master, a detached helper) never holds this call (forwarding.py: proc.wait(), then the readers
	// joined for at most ReaderJoinS). Made before its stdin pipe, so a failed one leaves no descriptor open.
	stdoutPipe, stdoutWrite, err := newPipe()
	if err != nil {
		return nil, notRun(Fail("cannot reach %s: %s", target.Label, osErrorText(err)))
	}
	stderrPipe, stderrWrite, err := newPipe()
	if err != nil {
		stdoutPipe.Close()
		stdoutWrite.Close()
		return nil, notRun(Fail("cannot reach %s: %s", target.Label, osErrorText(err)))
	}
	defer stdoutPipe.Close()
	defer stderrPipe.Close()
	stdin, _ := process.StdinPipe()
	process.Stdout, process.Stderr = stdoutWrite, stderrWrite
	err = process.Start()
	stdoutWrite.Close()
	stderrWrite.Close()
	if err != nil {
		return nil, notRun(Fail("cannot reach %s: %s", target.Label, startErrorText(err, argv[0])))
	}
	Current.Add(process)
	var out, errOut strings.Builder
	var trailer *jsonvalue.Object
	var mu sync.Mutex
	var readers sync.WaitGroup
	readers.Add(2)
	go func() {
		defer readers.Done()
		reader := bufio.NewReader(stdoutPipe)
		for {
			raw, err := reader.ReadString('\n')
			if raw != "" {
				raw = replaceInvalid([]byte(raw))
				if strings.HasPrefix(raw, Trailer) {
					data := jsonvalue.DecodeObject(raw[len(Trailer):])
					mu.Lock()
					if data != nil && jsonvalue.Eq(data.Value("nonce"), nonce) {
						trailer = data
					} else if data != nil && !data.Has("nonce") && (data.Value("error") == "interface" ||
						data.Value("error") == "envelope") {
						kept := jsonvalue.NewObject()
						for _, key := range []string{"interface", "error", "theirs", "message", "created", "terminal"} {
							if value, ok := data.Get(key); ok {
								kept.Set(key, value)
							}
						}
						trailer = kept
					}
					mu.Unlock()
				} else {
					mu.Lock()
					out.WriteString(raw)
					mu.Unlock()
					if options.Relay {
						fmt.Fprint(stdout, raw)
					}
				}
			}
			if err != nil {
				return
			}
		}
	}()
	go func() {
		defer readers.Done()
		reader := bufio.NewReader(stderrPipe)
		for {
			raw, err := reader.ReadString('\n')
			if raw != "" {
				raw = replaceInvalid([]byte(raw))
				mu.Lock()
				errOut.WriteString(raw)
				mu.Unlock()
				fmt.Fprint(stderr, raw)
			}
			if err != nil {
				return
			}
		}
	}()
	if options.Started != nil {
		options.Started(process, stdin)
	}
	io.WriteString(stdin, line)
	if !command.Held {
		stdin.Close()
	}
	done := make(chan error, 1)
	go func() { done <- process.Wait() }()
	var timedOut bool
	select {
	case <-done:
	case <-time.After(time.Duration(options.Timeout * float64(time.Second))):
		process.Process.Kill()
		<-done
		timedOut = true
	}
	stdin.Close()
	readersDone := make(chan struct{})
	go func() { readers.Wait(); close(readersDone) }()
	select { // the output it wrote before it ended; a child of it may hold the pipes longer
	case <-readersDone:
	case <-time.After(ReaderJoinS * time.Second):
	}
	stdoutPipe.Close() // ends the reads a child of it keeps open
	stderrPipe.Close()
	<-readersDone
	Current.Remove(process)
	if timedOut {
		return nil, Fail("%s %s on %s did not finish within %s s (stopped here; it may have stopped there too)", Tool,
			command.Argv[0], target.Label, jsonvalue.FormatG(options.Timeout))
	}
	code := provider.ExitCode(process.ProcessState)
	stoppedWith(code)
	mu.Lock()
	answer := &Answer{code, out.String(), trailer, errOut.String()}
	mu.Unlock()
	if answer.Trailer == nil {
		return nil, reachedNothing(target, argv, answer)
	}
	if answer.Refused() == "interface" {
		theirs := answer.Trailer.Value("theirs")
		lower := "this machine"
		if number, ok := jsonvalue.Int(theirs); ok && number < int64(ForwardInterface()) {
			lower = target.Label
		}
		if number, ok := jsonvalue.Int(theirs); ok && number < ClassInterface && classBearing(command) {
			// A start with a role needs the class verbs there (#649): never sent again at an older interface.
			return nil, notRun(FailCode(shared.ExUnavailable, "%s speaks forwarding interface %s, and a start with a role "+
				"(class %s) needs %d on both machines (role classes as verbs, #649): sync the mux component on %s "+
				"(installer/sync install --yes --skip-dependency-install there), or start it without --role; nothing "+
				"was started there", target.Label, jsonvalue.Str(theirs), jsonvalue.Str(command.Start.Value("role_class")),
				ClassInterface, target.Label))
		}
		return nil, notRun(Fail("%s speaks forwarding interface %s, this machine %d: sync the mux component on %s "+
			"(installer/sync install --yes --skip-dependency-install there); nothing was done there", target.Label,
			jsonvalue.Str(theirs), ForwardInterface(), lower))
	}
	return answer, nil
}

// reachedNothing is why a forwarded command sent no trailer.
func reachedNothing(target Target, argv []string, answer *Answer) error {
	detail := tail(collapseSpaces(answer.Stderr), 300)
	if target.Local {
		return Fail("%s here ended without an answer (exit %d): %s", Tool, answer.Code, orDefault(detail, "no output"))
	}
	// Output on stdout is the remote command's: it ran there, whatever ended the connection (#407).
	silent := answer.Stdout == ""
	if answer.Code == 255 {
		failure := Unreachable(fmt.Sprintf("%s (%s) is not reachable over SSH: %s; nothing was done there", target.Label,
			target.SSHTarget, detail))
		failure.NotRun = silent && SSHNeverConnected(answer.Stderr)
		return failure
	}
	ran := func(failure *LaneError) *LaneError {
		if silent {
			return notRun(failure)
		}
		return failure
	}
	if shared.ZshMissing(argv, answer.Code, shared.ZshProbeS, nil) {
		return ran(Fail("%s; nothing was done there", shared.ZshMissingMessage(target.Label, target.SSHTarget)))
	}
	if answer.Code == 127 {
		return ran(Fail("no `lane` on %s's PATH (exit 127: %s): install the mux component there (installer/sync "+
			"install --yes); nothing was done there", target.Label, detail))
	}
	if answer.Code == 2 && strings.Contains(detail, "invalid choice") && strings.Contains(detail, "forwarded") {
		return ran(Fail("the lane on %s predates forwarding: sync the mux component there (installer/sync install "+
			"--yes --skip-dependency-install); nothing was done there", target.Label))
	}
	return Fail("%s on %s ended without an answer (exit %d): %s", Tool, target.Label, answer.Code,
		orDefault(detail, "no output"))
}

// notRun marks a failure that proves the target never ran the command.
func notRun(failure *LaneError) *LaneError {
	failure.NotRun = true
	return failure
}

// sshBeforeSession are ssh's own messages of a connection that never reached a session: no remote command ran. A
// connection closed or reset later (a dropped network mid-command) is none of them. Each starts a line, as ssh writes
// it (`user@host: Permission denied (publickey).`, always a user@host), so a remote program's line that merely
// contains one (`tool: Permission denied (os error 13)`) is no proof.
var sshBeforeSession = regexp.MustCompile(`(?m)^(ssh: connect to host |ssh: Could not resolve hostname |[^\s:@]+@[^\s:]+: ` +
	`Permission denied \(|Host key verification failed|kex_exchange_identification: |Connection timed out during ` +
	`banner exchange)`)

// SSHNeverConnected is whether an ssh exit 255's stderr shows it failed before any session.
func SSHNeverConnected(stderrText string) bool { return sshBeforeSession.MatchString(stderrText) }
