package lane

// `lane forwarded`: the target's side of a forwarded command (forwarded.py).

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/whirmill/loomatic/internal/jsonout"
	"github.com/whirmill/loomatic/internal/jsonvalue"
)

const (
	Trailer     = "\x1elane-forwarded "
	FileMark    = "\x00file:"
	EnvelopeMax = 8 << 20
	RefusedExit = 2
)

// forwardedCommands are the commands a caller forwards here.
var forwardedCommands = map[string]bool{"start": true, "brief": true, "send": true, "wait": true, "watch": true,
	"read": true, "result": true, "close": true, "status": true, "put": true, "fetch": true, "locate": true,
	"clone": true, "env-files": true, "cleanup": true, "checkpoints": true, SubscribeCommand: true}

var noncePattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// Envelope is a forwarded command's envelope.
type Envelope struct {
	Argv    []string
	Backend string
	Caller  *jsonvalue.Object
	Files   []*jsonvalue.Object
	Cursors *jsonvalue.Object
	Expect  *jsonvalue.Object
	Start   *jsonvalue.Object
	Held    bool
	Nonce   string
	Local   bool
	Fetch   *jsonvalue.Object // a fetch's path, branch and the caller's commits (#407)
	Paths   []string          // the files' scratch copies here, once materialized (a start's base bundle names one by index)
	// Interface is the forwarding interface the caller sent it at (`lane forwarded --interface N`).
	Interface int
	// Payload is a command's own data object (env-files: wt-env's request), never materialized as a file nor read
	// as words; nil without one.
	Payload *jsonvalue.Object
	// HoldSends is a --mine watch's per-machine watch's (Command.HoldSends, #444).
	HoldSends bool
}

// Machine is the caller's machine, as this target names it in messages.
func (e *Envelope) Machine() string {
	return orDefault(e.Caller.Str("machine"), "the coordinator's machine")
}

// Coordinator is the envelope's coordinator pane ("" for none).
func (e *Envelope) Coordinator() string { return textOf(e.Caller.Value("pane")) }

// CoordinatorPane is the pane this lane process runs for: a forwarded command's envelope's, else the launcher's own
// multiplexer's pane variable first.
func CoordinatorPane() string {
	if Forwarded != nil {
		return Forwarded.Coordinator()
	}
	names := []string{"REX_BLOCK", "HERDR_PANE_ID"}
	if LauncherBackend == "herdr" {
		names = []string{"HERDR_PANE_ID", "REX_BLOCK"}
	}
	for _, name := range names {
		if value := os.Getenv(name); value != "" {
			return value
		}
	}
	return ""
}

// writeTrailer prints the trailer line, with the envelope's nonce once one was read.
func writeTrailer(data *jsonvalue.Object) {
	if Forwarded != nil && Forwarded.Nonce != "" {
		data = merge(data, jsonvalue.NewObject("nonce", Forwarded.Nonce))
	}
	text, err := jsonvalue.Dumps(data, jsonout.Options{Compact: true, UTF8: true})
	if err != nil {
		panic(err)
	}
	fmt.Fprintln(stdout, Trailer+text)
}

func refuse(code, message string, fields ...any) int {
	fmt.Fprintf(stderr, "lane forwarded: %s\n", message)
	// created: false: nothing was made here (a caller may start elsewhere; #407)
	writeTrailer(merge(jsonvalue.NewObject("interface", ForwardInterface(), "error", code, "message", message, "created",
		false), jsonvalue.NewObject(fields...)))
	return RefusedExit
}

// refuseTerminal is a validation refusal (#650): a forged or malformed envelope that no caller of this version or an
// older one sends. It never says `created: false`, so no caller, an older one included, moves the start to another
// machine on it, and `terminal: true` says so to a current one.
func refuseTerminal(message string) int {
	fmt.Fprintf(stderr, "lane forwarded: %s\n", message)
	writeTrailer(jsonvalue.NewObject("interface", ForwardInterface(), "error", "envelope", "message", message,
		"terminal", true))
	return RefusedExit
}

// readLine is the envelope line from fd, read without a buffer of its own.
func readLine(fd int, bound int) []byte {
	var data []byte
	chunk := make([]byte, 1<<16)
	for len(data) <= bound && (len(data) == 0 || data[len(data)-1] != '\n') {
		count, err := syscall.Read(fd, chunk)
		if count <= 0 || err != nil {
			if err == syscall.EINTR {
				continue
			}
			break
		}
		data = append(data, chunk[:count]...)
	}
	return data
}

func envelopeError(format string, args ...any) error { return fmt.Errorf(format, args...) }

// ReadEnvelope is the envelope line; an error naming what is wrong with it.
func ReadEnvelope(raw []byte) (*Envelope, error) {
	if len(raw) == 0 || len(raw) > EnvelopeMax || raw[len(raw)-1] != '\n' {
		return nil, envelopeError("no complete envelope line on stdin (or one above the bound)")
	}
	value, err := jsonvalue.DecodeString(string(raw))
	if err != nil {
		return nil, envelopeError("%s", jsonErrorText(err))
	}
	data, ok := value.(*jsonvalue.Object)
	if !ok {
		return nil, envelopeError("the envelope is not an object")
	}
	items, ok := data.Value("argv").([]any)
	var argv []string
	for _, item := range items {
		text, isText := item.(string)
		if !isText {
			ok = false
		}
		argv = append(argv, text)
	}
	if !ok || len(argv) == 0 {
		return nil, envelopeError("the envelope names no command")
	}
	if !forwardedCommands[argv[0]] {
		return nil, envelopeError("%s is not a forwarded command", jsonvalue.Quote(argv[0]))
	}
	backend := data.Value("backend")
	if backend != nil && backend != "rex" && backend != "herdr" {
		return nil, envelopeError("unknown backend %s", jsonvalue.Repr(backend))
	}
	parts := map[string]*jsonvalue.Object{}
	for _, name := range []string{"caller", "cursors", "expect", "start", "fetch"} {
		value := data.Value(name)
		if !jsonvalue.Truthy(value) {
			parts[name] = jsonvalue.NewObject()
			continue
		}
		object, isObject := value.(*jsonvalue.Object)
		if !isObject {
			return nil, envelopeError("caller, cursors, expect, start and fetch must be objects")
		}
		parts[name] = object
	}
	var files []*jsonvalue.Object
	if raw := data.Value("files"); jsonvalue.Truthy(raw) {
		list, isList := raw.([]any)
		if !isList {
			return nil, envelopeError("files must be a list of objects")
		}
		for _, item := range list {
			object, isObject := item.(*jsonvalue.Object)
			if !isObject {
				return nil, envelopeError("files must be a list of objects")
			}
			files = append(files, object)
		}
	}
	var bad []string
	for _, lane := range append(parts["cursors"].Keys(), parts["expect"].Keys()...) {
		if !LaneName.MatchString(lane) {
			bad = append(bad, lane)
		}
	}
	if len(bad) > 0 {
		return nil, envelopeError("not lane names: %s", strings.Join(bad, ", "))
	}
	nonce, _ := data.Value("nonce").(string)
	if !noncePattern.MatchString(nonce) {
		return nil, envelopeError("the envelope carries no valid nonce")
	}
	var payload *jsonvalue.Object
	if raw, has := data.Get("payload"); has && raw != nil {
		object, isObject := raw.(*jsonvalue.Object)
		if !isObject {
			return nil, envelopeError("payload must be an object")
		}
		payload = object
	}
	return &Envelope{Payload: payload, Argv: argv, Backend: textOf(backend), Caller: parts["caller"], Files: files,
		Cursors: parts["cursors"], Expect: parts["expect"], Start: parts["start"], Held: jsonvalue.Truthy(data.Value("held")),
		Nonce: nonce, Local: data.Value("local") == true, Fetch: parts["fetch"],
		HoldSends: data.Value("hold_sends") == true}, nil
}

// jsonErrorText is a JSON decoding error as Python's json.JSONDecodeError says it (in short).
func jsonErrorText(err error) string { return "Expecting value: " + err.Error() }

// materialize is the command's words with each file mark replaced by a scratch file holding the caller's file.
func materialize(envelope *Envelope, scratch string) ([]string, error) {
	var paths []string
	for index, item := range envelope.Files {
		name := filepath.Base(jsonvalue.Str(orNil(item.Value("name"))))
		if name == "" || name == "." || name == ".." || name == "/" || !item.Truthy("name") {
			name = fmt.Sprintf("file%d", index)
		}
		directory := filepath.Join(scratch, fmt.Sprintf("file%d", index))
		if err := os.Mkdir(directory, 0o700); err != nil {
			return nil, err
		}
		path := filepath.Join(directory, name)
		switch {
		case isString(item.Value("b64")):
			data, err := base64.StdEncoding.Strict().DecodeString(item.Value("b64").(string))
			if err != nil {
				return nil, envelopeError("file %d: %s", index, err)
			}
			if err := os.WriteFile(path, data, 0o666); err != nil {
				return nil, err
			}
		case isString(item.Value("text")):
			if err := os.WriteFile(path, []byte(item.Value("text").(string)), 0o666); err != nil {
				return nil, err
			}
		default:
			return nil, envelopeError("file %d has no content", index)
		}
		paths = append(paths, path)
	}
	envelope.Paths = paths
	var words []string
	for _, word := range envelope.Argv {
		if strings.HasPrefix(word, FileMark) {
			index, err := strconv.Atoi(word[len(FileMark):])
			if err != nil {
				return nil, envelopeError("invalid literal for int() with base 10: %s", jsonvalue.Quote(word[len(FileMark):]))
			}
			if index < 0 || index >= len(paths) {
				return nil, envelopeError("argv names file %d, the envelope has %d", index, len(paths))
			}
			word = paths[index]
		}
		words = append(words, word)
	}
	return words, nil
}

func isString(value any) bool { _, ok := value.(string); return ok }

func orNil(value any) any {
	if value == nil {
		return ""
	}
	return value
}

// staleLanes is the named lanes whose record here is not the instance the caller's pointer binds.
func staleLanes(envelope *Envelope) []string {
	var found []string
	for _, lane := range envelope.Expect.Keys() {
		expected, ok := envelope.Expect.Value(lane).(*jsonvalue.Object)
		record := StartRecord(lane)
		if ok && SameIdentity(record, expected) {
			continue
		}
		there := "no lane of that name"
		if record.Len() > 0 {
			there = "pane " + jsonvalue.Str(record.Value("pane_id"))
		}
		theirs := "?"
		if ok {
			theirs = jsonvalue.Str(expected.Value("pane_id"))
		}
		found = append(found, fmt.Sprintf("%s (your pointer: pane %s; here: %s)", lane, theirs, there))
	}
	return found
}

// identityFields are what the caller's pointer keeps of this machine's record of a lane.
var identityFields = []string{"pane_id", "generation", "started", "kind", "cwd", "role", "role_class", "depth",
	"parent", "orchestrate", "workspace_id", "backend", "model", "effort", "coordinator", "branch", "route", "brief",
	"brief_result", "brief_writer", "authors", "review_for", "start_nonce", "origin", panelSeatKey}

// recordIdentity is what the caller's pointer keeps of this machine's record of lane; nil without one.
func recordIdentity(lane string) any {
	record := StartRecord(lane)
	if record.Len() == 0 || !record.Truthy("pane_id") {
		return nil
	}
	out := jsonvalue.NewObject()
	for _, key := range identityFields {
		if value, ok := record.Get(key); ok {
			out.Set(key, value)
		}
	}
	return out
}

// collect is the trailer's records, send IDs and quota markers.
func collect(lanes []string, sent any) *jsonvalue.Object {
	sends := jsonvalue.NewObject()
	sentMap, _ := sent.(*jsonvalue.Object)
	for _, lane := range lanes {
		sendID := ViewOf(lane, DefaultCaller, nil, false).SendID()
		if sendID == nil {
			if text, ok := sentMap.Value(lane).(string); ok && text != "" {
				sendID = text
			}
		}
		if sendID != nil {
			sends.Set(lane, sendID)
		}
	}
	quota := []any{}
	overlay := Overlay
	if overlay == "" {
		overlay = "/nonexistent"
	}
	found, _ := filepath.Glob(filepath.Join(globEscape(filepath.Join(overlay, ".quota")), "*.json"))
	sort.Strings(found)
	for _, path := range found {
		if marker := readJSON(path); marker != nil {
			quota = append(quota, marker)
		}
	}
	records := jsonvalue.NewObject()
	for _, lane := range lanes {
		records.Set(lane, recordIdentity(lane))
	}
	return jsonvalue.NewObject("records", records, "send_ids", sends, "quota", quota)
}

// namedLanes is the lanes the command names.
func namedLanes(envelope *Envelope) []string {
	if envelope.Expect.Len() > 0 {
		return envelope.Expect.Keys()
	}
	if envelope.Argv[0] == "status" { // a pending start's resolution: its records and starts in flight here
		return envelope.Cursors.Keys()
	}
	if envelope.Argv[0] == "start" && len(envelope.Argv) > 1 && LaneName.MatchString(envelope.Argv[1]) {
		return []string{envelope.Argv[1]}
	}
	return nil
}

// watchStdin stops this process (its own stop path) once the caller's end of stdin closes.
func watchStdin() {
	go func() {
		buffer := make([]byte, 4096)
		for {
			count, err := syscall.Read(0, buffer)
			if err == syscall.EINTR {
				continue
			}
			if count <= 0 || err != nil {
				break
			}
		}
		syscall.Kill(os.Getpid(), syscall.SIGTERM)
	}()
}

// ForwardedMain is `lane forwarded --interface N`: the forwarded command's exit code; its trailer last on stdout.
func ForwardedMain(iface int, run func([]string) int) int {
	interfaceRefusal := func(needs string) int {
		return refuse("interface", fmt.Sprintf("this machine's lane speaks forwarding interface %d, the caller %d%s: "+
			"sync the mux component on the machine with the lower number (installer/sync install --yes "+
			"--skip-dependency-install there); nothing was done here", ForwardInterface(), iface, needs), "theirs",
			ForwardInterface())
	}
	// An older caller's commands are still served (ForwardInterfaceFloor), but a start only from StartInterfaceFloor
	// and an env-files only from EnvFilesInterface (wt-env's, #411): each content is checked against its own floor
	// where it is read (a base bundle at BundleInterface, ReceiveBaseBundle; holders, never sent below 4, are honored
	// however they come, LeftBehindHolder; a panel seat at PanelSeatInterface, checkedSeatEnvelope; a role at
	// ClassInterface, below). A newer caller's never.
	older := iface >= ForwardInterfaceFloor && iface < ForwardInterface()
	if iface != ForwardInterface() && !older {
		return interfaceRefusal("")
	}
	envelope, err := ReadEnvelope(readLine(0, EnvelopeMax))
	if err != nil {
		return refuse("envelope", fmt.Sprintf("invalid envelope: %s; nothing was done here", err))
	}
	envelope.Interface = iface
	// The transport nonce, right after the envelope is read (#650): every refusal from here on carries it, so its
	// caller binds it to its own request, never to a line any other program printed.
	Forwarded = envelope
	// Before any marker, scratch, bundle or worktree, and before the commands' own floors: a seat below its interface is
	// forged, a terminal refusal, never the floor's `created: false`, which moves a placed start (#686).
	if reason := checkedSeatEnvelope(envelope); reason != "" {
		return refuseTerminal(reason)
	}
	// A class without a role (#649), at any interface: no caller sends one (a roleless start's class is null), so it is
	// forged, a terminal refusal before anything is done here, never a roleless start that drops its class.
	if envelope.Argv[0] == "start" && envelope.Start.Value("role") == nil && envelope.Start.Value("role_class") != nil {
		return refuseTerminal(classWithoutRole(envelope.Start.Value("role_class")))
	}
	// A role below ClassInterface (#649): its caller's class is the spelling before the verbs, or none; refused as an
	// interface gap before anything is done here, so that caller names the machine to sync.
	if envelope.Argv[0] == "start" && envelope.Start.Value("role") != nil && iface < ClassInterface {
		return interfaceRefusal(fmt.Sprintf(" (a start with a role needs %d on both machines: role classes as verbs, "+
			"#649)", ClassInterface))
	}
	if envelope.Argv[0] == "start" && iface < StartInterfaceFloor {
		return interfaceRefusal(fmt.Sprintf(" (a start needs %d on both machines)", StartInterfaceFloor))
	}
	if envelope.Argv[0] == "env-files" && iface < EnvFilesInterface {
		return interfaceRefusal(fmt.Sprintf(" (an env-files needs %d on both machines)", EnvFilesInterface))
	}
	if envelope.Argv[0] == "start" && len(envelope.Argv) > 1 && LaneName.MatchString(envelope.Argv[1]) {
		// In flight from here to its end, its checks and the admission lock's wait included (#407).
		release, err := markStarting(envelope.Argv[1])
		if err != nil {
			return refuse("envelope", fmt.Sprintf("cannot mark the start of %s in flight here: %s; nothing was done here",
				envelope.Argv[1], osErrorText(err)))
		}
		defer release()
	}
	if envelope.Backend != "" {
		LauncherBackend = envelope.Backend
	}
	base := filepath.Join(StateDir(), ".forwarded")
	if err := os.MkdirAll(base, 0o777); err != nil {
		return refuse("envelope", fmt.Sprintf("invalid envelope: %s; nothing was done here", osErrorText(err)))
	}
	scratch, err := os.MkdirTemp(base, "cmd-")
	if err != nil {
		return refuse("envelope", fmt.Sprintf("invalid envelope: %s; nothing was done here", osErrorText(err)))
	}
	overlay := filepath.Join(scratch, "state")
	os.Mkdir(overlay, 0o700)
	defer func() {
		Overlay = ""
		var lanes []string
		if envelope.Held {
			lanes = namedLanes(envelope)
		}
		forwardedCleanup(scratch, lanes)
	}()
	if found := staleLanes(envelope); len(found) > 0 {
		names := []any{}
		for _, item := range found {
			names = append(names, strings.SplitN(item, " ", 2)[0])
		}
		return refuse("stale", fmt.Sprintf("not the lane your pointer binds: %s. The name was closed or reused there: "+
			"nothing was done here (lane close drops your stale pointer)", strings.Join(found, "; ")), "lanes", names)
	}
	argv, err := materialize(envelope, scratch)
	if err != nil {
		return refuse("envelope", fmt.Sprintf("invalid envelope: %s; nothing was done here", errText(err)))
	}
	Overlay = overlay
	lanes := namedLanes(envelope)
	if envelope.Held {
		atStop(func() { forwardedCleanup(scratch, lanes) })
		installStop(func(sig os.Signal) {
			runAtStop()
			os.Exit(128 + int(sig.(syscall.Signal)))
		})
		for _, lane := range lanes {
			markRemote(lane, envelope.Argv[0])
		}
		if envelope.Argv[0] != SubscribeCommand { // a stream reads its caller's lines there, and ends with them
			watchStdin()
		}
	}
	code := 1
	ForwardResult = jsonvalue.NewObject()
	defer func() {
		if envelope.Argv[0] != "status" {
			writeTrailer(merge(jsonvalue.NewObject("interface", ForwardInterface(), "code", code), ForwardResult,
				collect(lanes, ForwardResult.Value("send_ids"))))
			return
		}
		collected, inFlight := statusCollect(lanes, ForwardResult.Value("send_ids"))
		trailer := merge(jsonvalue.NewObject("interface", ForwardInterface(), "code", code), ForwardResult, collected)
		trailer.Set("in_flight", stringsAny(inFlight))
		// This machine's remote pause, always (null: not paused): a reroute of a lane here reads it before its close,
		// as the restart forwarded here would be refused after it (#651).
		var paused any
		if marker := Paused(); marker != nil {
			paused = marker
		}
		trailer.Set("paused", paused)
		writeTrailer(trailer)
	}()
	code = run(argv)
	return code
}

// markRemote names this process in lane's .remote-pid marker: a wait or watch (command) another machine holds here.
func markRemote(lane, command string) {
	marker := StatePath(lane, ".remote-pid")
	unlessStopping(func() {
		if os.MkdirAll(filepath.Dir(marker), 0o777) == nil {
			os.WriteFile(marker, []byte(jsonvalue.Dump(jsonvalue.NewObject("pid", os.Getpid(), "lane", lane,
				"command", command))), 0o666)
		}
	})
}

// forwardedCleanup is a forwarded command's end: its scratch directory and the .remote-pid markers that name it.
func forwardedCleanup(scratch string, lanes []string) {
	os.RemoveAll(scratch)
	for _, lane := range lanes {
		marker := StatePath(lane, ".remote-pid")
		if record := readJSON(marker); record != nil {
			if pid, ok := jsonvalue.Int(record.Value("pid")); ok && pid == int64(os.Getpid()) {
				os.Remove(marker)
			}
		}
	}
}

// ForwardedParent is the coordinator lane a forwarded start runs for; nil for a root's start.
func ForwardedParent(envelope *Envelope) (*SubLane, error) {
	parent := envelope.Start.Value("parent")
	callerLane := envelope.Caller.Value("lane")
	if parent == nil {
		if callerLane != nil {
			return nil, Fail("the forwarded start comes from lane %s but names no parent lane; nothing was started "+
				"here", jsonvalue.Repr(callerLane))
		}
		return nil, nil
	}
	object, _ := parent.(*jsonvalue.Object)
	name, _ := object.Value("name").(string)
	depth, depthOK := jsonvalue.Int(object.Value("depth"))
	if _, isBool := object.Value("depth").(bool); isBool {
		depthOK = false
	}
	generation, _ := object.Value("generation").(string)
	if !LaneName.MatchString(name) || !depthOK || depth < 1 || generation == "" || envelope.Coordinator() == "" {
		return nil, Fail("the forwarded start names an invalid parent lane (%s); nothing was started here",
			jsonvalue.Repr(parent))
	}
	if !jsonvalue.Eq(callerLane, name) {
		from := "no lane"
		if callerLane != nil {
			from = "lane " + jsonvalue.Repr(callerLane)
		}
		return nil, Fail("the forwarded start names parent lane %s but comes from %s; nothing was started here",
			jsonvalue.Quote(name), from)
	}
	return &SubLane{Name: name, Pane: envelope.Coordinator(), Depth: int(depth)}, nil
}

// ParentFields is a forwarded child's record fields beyond depth and parent.
func ParentFields(envelope *Envelope) *jsonvalue.Object {
	if envelope == nil {
		return jsonvalue.NewObject()
	}
	parent, ok := envelope.Start.Value("parent").(*jsonvalue.Object)
	if !ok {
		return jsonvalue.NewObject()
	}
	return jsonvalue.NewObject("parent_machine", envelope.Machine(), "parent_generation", parent.Value("generation"))
}

// startsInFlight are the named lanes whose start is still running here: a forwarded start's marker, an in-flight
// entry, or a start record that names no pane yet (a pending start's caller keeps its pointer pending meanwhile).
func startsInFlight(lanes []string) []string {
	found := []string{}
	for _, lane := range lanes {
		record := StartRecord(lane)
		if startingHere(lane) || Duplicate(lane) || (record != nil && !record.Truthy("pane_id")) {
			found = append(found, lane)
		}
	}
	return found
}

// statusStage is a seam: the tests' starts that begin or end while a status trailer is collected ("sampled": after
// the first sample of the starts in flight, "collected": after the records' reading).
var statusStage = func(stage string) {}

// statusCollect is a status trailer's records, send IDs and quota markers, and the named lanes whose start is in
// flight here (#407): sampled before and after the records' reading, and a lane whose record changed meanwhile (a
// start that began, ended or rolled back then) counts as in flight, so a pending start's resolution never confirms
// a start that rolls back, nor drops one that just ran. A record of a start that died (its marker gone, its record
// still "starting") stays as read: the caller confirms the pane it opened.
func statusCollect(lanes []string, sent any) (*jsonvalue.Object, []string) {
	inFlight := startsInFlight(lanes)
	statusStage("sampled")
	collected := collect(lanes, sent)
	statusStage("collected")
	for _, lane := range startsInFlight(lanes) {
		if !contains(inFlight, lane) {
			inFlight = append(inFlight, lane)
		}
	}
	records, _ := collected.Value("records").(*jsonvalue.Object)
	for _, lane := range lanes {
		if !contains(inFlight, lane) && jsonvalue.Dump(records.Value(lane)) != jsonvalue.Dump(recordIdentity(lane)) {
			inFlight = append(inFlight, lane)
		}
	}
	return collected, inFlight
}

// startingMarks holds the markers of the forwarded starts running here, one flock-ed file each (#407), beside the
// in-flight entries (FlightEntries reads only the *.json there; .forwarded holds only running commands' scratch).
func startingMarks() string { return filepath.Join(FlightsDir(), "forwarded") }

// markStarting marks a forwarded start of lane as running here until release: from its envelope's arrival, so a
// pending start's resolution sees it before its admission entry exists (its checks, the admission lock's wait). The
// marker is flock-ed before it gets its name, so a named marker nobody holds is a dead start's.
func markStarting(lane string) (func(), error) {
	directory := startingMarks()
	if err := os.MkdirAll(directory, 0o777); err != nil {
		return nil, err
	}
	path := filepath.Join(directory, fmt.Sprintf("%s.%d.%s.lock", lane, os.Getpid(), tokenHex(4)))
	staged := path + ".tmp"
	fd, err := syscall.Open(staged, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_CLOEXEC, 0o644)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: staged, Err: err}
	}
	fail := func(err error) (func(), error) {
		syscall.Close(fd)
		os.Remove(staged)
		return nil, err
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX); err != nil {
		return fail(&os.PathError{Op: "flock", Path: staged, Err: err})
	}
	if err := os.Rename(staged, path); err != nil {
		return fail(err)
	}
	return func() {
		os.Remove(path)
		syscall.Close(fd)
	}, nil
}

// startingHere is whether a forwarded start of lane runs here (a marker its process holds); dead starts' markers go.
func startingHere(lane string) bool {
	paths, _ := filepath.Glob(filepath.Join(globEscape(startingMarks()), lane+".*.lock"))
	running := false
	for _, path := range paths {
		if flightHeld(path) {
			running = true
		} else {
			os.Remove(path)
		}
	}
	return running
}
