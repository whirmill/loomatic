package lane

// The forwarded commands of forwarding.py: brief, put, read, result, close, status rows, send, wait and the
// fan-out watch.

import (
	"fmt"
	"io"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// LaneCommand is a plain command on one forwarded lane: its output relayed, its records taken, its exit code.
func LaneCommand(lane string, record *jsonvalue.Object, argv []string, files []any, timeout float64) (int, error) {
	command := NewCommand(argv...)
	if files != nil {
		command.Files = files
	}
	command.Lanes = []string{lane}
	command.Expect.Set(lane, Expected(record))
	if timeout == 0 {
		timeout = ShortS()
	}
	answer, err := Call(TargetOf(record), command, CallOptions{Timeout: timeout, Relay: true})
	if err != nil {
		return 0, err
	}
	if refused := answer.Refused(); refused != "" {
		if refused == "stale" || answer.Code == 0 {
			return 1, nil
		}
		return answer.Code, nil
	}
	if answer.Code == 0 || answer.Trailer != nil {
		applyAnswer(answer)
	}
	if answer.Code == 0 && len(argv) > 0 && argv[0] == "brief" {
		there, ok := answer.Trailer.Object("records").Value(lane).(*jsonvalue.Object)
		if ok && jsonvalue.Eq(there.Value("pane_id"), record.Value("pane_id")) {
			fields := jsonvalue.NewObject()
			for _, key := range BriefKeys {
				if value, has := there.Get(key); has {
					fields.Set(key, value)
				}
			}
			KeepBrief(lane, fields)
		}
	}
	return answer.Code, nil
}

// BriefKeys are the brief fields a restart carries on.
var BriefKeys = []string{"brief", "brief_result", "brief_writer", "brief_note"}

// BriefFields is the brief fields, well formed; {} for anything else.
func BriefFields(value any) *jsonvalue.Object {
	object, ok := value.(*jsonvalue.Object)
	if !ok {
		return jsonvalue.NewObject()
	}
	brief, _ := object.Value("brief").(string)
	result, _ := object.Value("brief_result").(string)
	if brief == "" || result == "" {
		return jsonvalue.NewObject()
	}
	out := jsonvalue.NewObject("brief", brief, "brief_result", result)
	if writes, ok := object.Value("brief_writer").(bool); ok {
		out.Set("brief_writer", writes)
	}
	if note, ok := object.Value("brief_note").(string); ok && note != "" {
		out.Set("brief_note", note)
	}
	return out
}

// KeepBrief keeps a forwarded lane's brief fields in its pointer here, read and written under the records lock like
// every other writer of the pointer (#651): a pointer dropped or replaced meanwhile is never written back stale.
func KeepBrief(lane string, fields *jsonvalue.Object) {
	if fields.Len() == 0 {
		return
	}
	RecordsLocked(nil, true, func() error {
		if current := Pointer(lane); current != nil {
			return writeJSON(PointerPath(lane), merge(current, fields))
		}
		return nil
	})
}

// KeepBriefBound is KeepBrief of the instance bound only, read and written under the records lock (#651): false, and
// nothing written, when the pointer here is no longer that instance.
func KeepBriefBound(lane string, fields, bound *jsonvalue.Object) (bool, error) {
	kept := false
	err := RecordsLocked(nil, true, func() error {
		current := Pointer(lane)
		if !boundMatches(current, bound) {
			return nil
		}
		kept = true
		if fields.Len() > 0 {
			return writeJSON(PointerPath(lane), merge(current, fields))
		}
		return nil
	})
	return kept, err
}

// ForwardBrief is `brief` of a forwarded lane.
func ForwardBrief(args BriefArgs, record *jsonvalue.Object) (int, error) {
	command := NewCommand("brief", args.Lane)
	task, err := TextFile(args.Task)
	if err != nil {
		return 0, err
	}
	command.Argv = append(command.Argv, "--task", command.File(task))
	for _, flag := range []struct {
		name   string
		values []string
	}{{"--writes", args.Writes}, {"--skill", args.Skill}, {"--check", args.Check}, {"--service", args.Service},
		{"--git-grant", args.GitGrant}} {
		for _, value := range flag.values {
			command.Argv = append(command.Argv, flag.name, value)
		}
	}
	if args.ReadOnly {
		command.Argv = append(command.Argv, "--read-only")
	}
	for _, flag := range [][2]string{{"--branch", args.Branch}, {"--forge", args.Forge}, {"--result", args.Result}} {
		if flag[1] != "" {
			command.Argv = append(command.Argv, flag[0], flag[1])
		}
	}
	return LaneCommand(args.Lane, record, command.Argv, command.Files, 0)
}

// ForwardPut is `put` of a forwarded lane.
func ForwardPut(lane string, record *jsonvalue.Object, source, name string) (int, error) {
	if name == "" {
		name = baseName(source)
	}
	command := NewCommand("put", lane)
	file, err := BinaryFile(source, name)
	if err != nil {
		return 0, err
	}
	command.Argv = append(command.Argv, command.File(file), "--name", name)
	return LaneCommand(lane, record, command.Argv, command.Files, 0)
}

// ForwardRead is `read` of a forwarded lane.
func ForwardRead(lane string, record *jsonvalue.Object, lines int) (int, error) {
	argv := []string{"read", lane}
	if lines != 0 {
		argv = append(argv, "--lines", fmt.Sprint(lines))
	}
	return LaneCommand(lane, record, argv, nil, 0)
}

// ForwardResult is `result` of a forwarded lane.
func ForwardResultCommand(lane string, record *jsonvalue.Object, path string, lines int, noDeliver bool) (int, error) {
	argv := []string{"result", lane}
	if path != "" {
		argv = append(argv, "--file", path)
	}
	if noDeliver { // a target before #470 refuses the flag: it never delivers an advisor's read
		argv = append(argv, "--no-deliver")
	}
	return LaneCommand(lane, record, append(argv, "--lines", fmt.Sprint(lines)), nil, 0)
}

// ForwardClose is `close` of one forwarded lane on its machine: (closed, why not).
func ForwardClose(name string, record *jsonvalue.Object, args CloseArgs) (bool, string, error) {
	argv := []string{"close", name, "--timeout-min", jsonvalue.FormatG(args.TimeoutMin)}
	for _, flag := range []struct {
		name  string
		given bool
	}{{"--wait", args.Wait}, {"--force", args.Force}, {"--cascade", args.Cascade}} {
		if flag.given {
			argv = append(argv, flag.name)
		}
	}
	command := NewCommand(argv...)
	command.Lanes = []string{name}
	command.Expect.Set(name, Expected(record))
	timeout := ShortS()
	if args.Wait {
		timeout += args.TimeoutMin * 60
	}
	answer, err := Call(TargetOf(record), command, CallOptions{Timeout: timeout, Relay: true})
	if err != nil {
		return false, "", err
	}
	if answer.Refused() == "stale" {
		if err := LeaveBehind(name, record, nil); err != nil { // its worktree and branch may still be there (#407)
			return false, "", Fail("its left-behind record could not be written (%s): its pointer stays", osErrorText(err))
		}
		DropPointer(name, record)
		return false, fmt.Sprintf("%s: its pointer here was stale (the lane is gone on %s, or the name is another "+
			"lane's there): dropped, nothing was closed there", name, jsonvalue.Str(record.Value("machine"))), nil
	}
	if answer.Refused() != "" {
		return false, "", nil
	}
	applyAnswer(answer)
	records := answer.Trailer.Object("records")
	if answer.Code == 0 && records.Value(name) == nil {
		// Its worktree and branch stay there: this machine records them before it drops the pointer (#407).
		if err := LeaveBehind(name, record, answer.Trailer.Object("left_behind").Value(name)); err != nil {
			return false, "", Fail("closed on %s, but its left-behind record could not be written (%s): its pointer "+
				"stays", jsonvalue.Str(record.Value("machine")), osErrorText(err))
		}
		DropPointer(name, record)
		return true, "", nil
	}
	return false, "", nil
}

// remoteRowDefaults is a forwarded lane's row when its machine did not list it.
func remoteRowDefaults(lane string, record *jsonvalue.Object, state string) *jsonvalue.Object {
	depth := record.Value("depth")
	if !jsonvalue.Truthy(depth) {
		depth = 1
	}
	return jsonvalue.NewObject("lane", lane, "pane_id", record.Value("pane_id"), "kind", record.Value("kind"),
		"state", state, "marks", []any{}, "warnings", []any{}, "result", nil, "result_file", nil, "owed", []any{},
		"jobs", nil, "heavy", []any{}, "depth", depth, "parent", record.Value("parent"), "role", record.Value("role"),
		"route", nil, panelSeatKey, nilObject(PanelSeatOf(record)), "branch", record.Value("branch"), "coordinator", record.Value("coordinator"), "orphaned", false,
		"own_job", nil, "situation", nil, "last_event", "")
}

// Pending starts' outcomes (ResolvePending).
const (
	pendingConfirmed = "confirmed"
	pendingAbsent    = "absent"
)

// resolution is how a pending start was resolved (pendingConfirmed or pendingAbsent), and its pending pointer as its
// resolution read it: under the lane's claim, so with what the start noted in it since the caller listed it (#695).
type resolution struct {
	outcome string
	pending *jsonvalue.Object
}

// ResolvePending asks a pending start's machine, by name, whether the lane of that start runs there (#407): its
// pointer replaces the pending one (pendingConfirmed), or nothing of it runs there and the pending pointer goes
// (pendingAbsent); an error, and it stays pending, when the machine does not answer or the start still runs, there
// or here. It holds the name's claim throughout, so a start of the name still running here (it holds the claim and
// its in-flight entry while it waits for the target) is never resolved under it.
func ResolvePending(lane string, pending *jsonvalue.Object) (resolution, error) {
	claimed, release, err := LaneClaim(lane)
	if err != nil {
		return resolution{}, err
	}
	defer release()
	if !claimed || Duplicate(lane) {
		return resolution{}, Fail("a start or close of %s still runs here", lane)
	}
	nonce := jsonvalue.Str(pending.Value("nonce"))
	current := PendingPointer(lane)
	if current == nil || !jsonvalue.Eq(current.Value("nonce"), nonce) {
		// The start that held the claim resolved it meanwhile: its pointer, or nothing (pending is all there is to tell).
		if pointer := Pointer(lane); pointer != nil && jsonvalue.Eq(pointer.Value("start_nonce"), nonce) {
			return resolution{pendingConfirmed, pending}, nil
		}
		if current == nil {
			return resolution{pendingAbsent, pending}, nil
		}
		return resolution{}, Fail("another start of %s replaced its pending pointer meanwhile", lane)
	}
	target := TargetOf(pending)
	command := NewCommand("status", "--json", "--all")
	command.Lanes = []string{lane}
	command.Interface = startInterface() // its starts in flight: a target that knows pending starts
	answer, err := Call(target, command, CallOptions{Timeout: ShortS()})
	if err != nil {
		return resolution{}, err
	}
	if answer.Refused() != "" || answer.Code != 0 {
		return resolution{}, Fail("status on %s failed (exit %d): %s", target.Label, answer.Code, LastError(answer))
	}
	running, ok := jsonvalue.List(answer.Trailer.Value("in_flight"))
	if !ok {
		return resolution{}, Fail("%s did not say which starts still run there", target.Label)
	}
	// A start still running there may yet roll back the record it wrote (`starting`): it is confirmed once it ended.
	for _, item := range running {
		if jsonvalue.Eq(item, lane) {
			return resolution{}, Fail("a start of %s still runs on %s", lane, target.Label)
		}
	}
	if identity := StartedHere(answer, lane, nonce); identity != nil {
		if err := ConfirmPending(lane, target, identity, pending.Str("branch")); err != nil {
			return resolution{}, err
		}
		return resolution{pendingConfirmed, current}, nil
	}
	if intent, ok := current.Value("checkout_intent").(*jsonvalue.Object); ok { // what its start kept there, not recorded yet (#679)
		if _, err := LeaveIntent(lane, current, intent); err != nil {
			return resolution{}, Fail("the left-behind record of the worktree its start kept on %s could not be written (%s)",
				target.Label, osErrorText(err))
		}
	}
	DropPending(lane, nonce) // no lane there, or another start's: this start made none
	return resolution{pendingAbsent, current}, nil
}

// resolvedText is a pending start's outcome, one line.
func resolvedText(lane string, found resolution) string {
	pending := found.pending
	machine := jsonvalue.Str(pending.Value("machine"))
	if found.outcome == pendingConfirmed {
		return fmt.Sprintf("%s: its start forwarded to %s is confirmed: it runs there, and its pointer is written", lane,
			machine)
	}
	if left := leftByStart(lane, pending); left != nil {
		return fmt.Sprintf("%s: its start forwarded to %s made no lane there but kept its worktree: its pending pointer is "+
			"dropped, its left-behind record holds the branch (%s); %s cleanup %s removes it there, losing nothing", lane,
			machine, leftBehindText(left), Tool, lane)
	}
	if intent, ok := pending.Value("checkout_intent").(*jsonvalue.Object); ok {
		return fmt.Sprintf("%s: its start forwarded to %s made no lane there: its pending pointer is dropped; it left %s",
			lane, machine, unrecordedText(lane, machine, intent))
	}
	return fmt.Sprintf("%s: its start forwarded to %s made no lane there: its pending pointer is dropped (the name and "+
		"the branch are free)", lane, machine)
}

// resolvePendings resolves the pending starts of coordinators (nil: every one) but those of the panes in quiet, whose
// own status resolves them: one line each.
func resolvePendings(coordinators, quiet map[string]bool) []string {
	var lines []string
	for _, row := range PendingPointers() {
		pane := textOf(row.Record.Value("coordinator"))
		if coordinators != nil && !coordinators[pane] || quiet[pane] {
			continue
		}
		found, err := ResolvePending(row.Lane, row.Record)
		if err != nil {
			lines = append(lines, fmt.Sprintf("%s; still pending: %s", PendingText(row.Lane, row.Record), errText(err)))
			continue
		}
		lines = append(lines, resolvedText(row.Lane, found))
	}
	return lines
}

// StatusRows is the forwarded lanes' rows as who was told them, one `status --json` per machine; (rows, warnings).
// Pending starts are resolved first (their lines lead the warnings). The lanes of the panes in quiet are listed with no
// warning.
func StatusRows(coordinators, quiet map[string]bool, who string) ([]*jsonvalue.Object, []string) {
	resolved := resolvePendings(coordinators, quiet)
	rows, warnings := pointerRows(coordinators, quiet, who)
	return rows, append(resolved, warnings...)
}

// pointerRows is the pointers' rows, one `status --json` per machine; (rows, warnings). Each carries who's cursors of
// its lanes (cursorOf, as a forwarded wait's), so the machine there judges them as who was told them (#495: a
// checkpoint after a delivered result is owed, one the result told is not). The lanes of the panes in quiet warn of
// nothing: not in their rows, nor of a machine that only they run on (their rows say it does not answer).
func pointerRows(coordinators, quiet map[string]bool, who string) ([]*jsonvalue.Object, []string) {
	groups := map[string][]LaneRecordPair{}
	for _, row := range Pointers() {
		if coordinators == nil || coordinators[textOf(row.Record.Value("coordinator"))] {
			label := jsonvalue.Str(row.Record.Value("machine"))
			groups[label] = append(groups[label], row)
		}
	}
	var labels []string
	for label := range groups {
		labels = append(labels, label)
	}
	sort.Strings(labels)
	var rows []*jsonvalue.Object
	var warnings []string
	for _, label := range labels {
		lanes := groups[label]
		command := NewCommand("status", "--json", "--all")
		command.Who = who
		for _, row := range lanes {
			command.Lanes = append(command.Lanes, row.Lane)
		}
		failed, warned := false, false
		for _, row := range lanes {
			warned = warned || !quiet[textOf(row.Record.Value("coordinator"))]
		}
		var found []any
		answer, err := Call(TargetOf(lanes[0].Record), command, CallOptions{Timeout: ShortS()})
		if err == nil {
			value, parseErr := jsonvalue.DecodeString(orDefault(answer.Stdout, "[]"))
			if parseErr != nil {
				err = Fail("%s", jsonErrorText(parseErr))
			} else {
				found, _ = value.([]any)
			}
		}
		if err != nil {
			if warned {
				warnings = append(warnings, fmt.Sprintf("on %s: %s", label, errText(err)))
			}
			found, failed = nil, true
		}
		byName := map[string]*jsonvalue.Object{}
		for _, item := range found {
			if row, ok := item.(*jsonvalue.Object); ok {
				byName[jsonvalue.Str(row.Value("lane"))] = row
			}
		}
		for _, pair := range lanes {
			row := byName[pair.Lane]
			if row == nil || !jsonvalue.Eq(row.Value("pane_id"), pair.Record.Value("pane_id")) {
				state := "unknown: not listed there (closed, or the name is another lane's: lane close drops the pointer)"
				if failed {
					state = fmt.Sprintf("unknown: %s not answering", label)
				}
				row = remoteRowDefaults(pair.Lane, pair.Record, state)
			}
			// A machine one version behind lists none of them (#498): the pointer's (its class as RecordClass reads it).
			fields := []string{"model", "effort", "class"}
			values := []any{pair.Record.Value("model"), pair.Record.Value("effort"), strOrNone(RecordClass(pair.Record))}
			for index, field := range fields {
				if !row.Has(field) {
					row.Set(field, values[index])
				}
			}
			if !row.Has(panelSeatKey) { // a machine older than the seat (#645): the pointer's, a seat forwarded there (#650)
				row.Set(panelSeatKey, nilObject(PanelSeatOf(pair.Record)))
			}
			row = merge(pointerArmed(pair.Lane, who, row), jsonvalue.NewObject("machine", label))
			if quiet[textOf(pair.Record.Value("coordinator"))] {
				row.Set("warnings", []any{})
			}
			rows = append(rows, row)
		}
	}
	return rows, warnings
}

// CheckedLane is the pointer of a lane name; a LaneError for a conflict or a mirrored record (#220).
func CheckedLane(lane string) (*jsonvalue.Object, error) {
	record := Pointer(lane)
	local := StatePath(lane, ".lane")
	if record != nil && exists(local) {
		return nil, Fail("%s: both a lane here and a pointer to %s: close one of them", lane,
			jsonvalue.Str(record.Value("machine")))
	}
	if record == nil && LaneName.MatchString(lane) {
		if mirrored := readJSON(local); mirrored != nil && mirrored.Truthy("machine") {
			return nil, Fail("%s: started on %s before remote lanes were forwarded (#220): its route is retired; close "+
				"it there by hand, then remove its record here (%s)", lane, jsonvalue.Str(mirrored.Value("machine")), local)
		}
	}
	return record, nil
}

// LastError is the target's last error line, without its `lane <command>: ` prefix.
func LastError(answer *Answer) string {
	var lines []string
	for _, line := range splitLines(answer.Stderr) {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	if len(lines) == 0 {
		return fmt.Sprintf("exit %d", answer.Code)
	}
	last := lines[len(lines)-1]
	words := strings.SplitN(last, " ", 3)
	shown := last
	if len(words) == 3 && (words[0] == Tool || words[0] == "lane") && strings.HasSuffix(words[1], ":") {
		shown = words[2]
	}
	return cut(shown, 400)
}

// ForwardSend is a forwarded send's submission (`send --no-wait` there).
func ForwardSend(lane, text string, brief, newResult bool, record *jsonvalue.Object) (*Answer, error) {
	command := NewCommand("send", lane)
	command.Lanes = []string{lane}
	command.Expect.Set(lane, Expected(record))
	if brief {
		command.Argv = append(command.Argv, "--brief")
	} else {
		command.Argv = append(command.Argv, "--file", command.File(jsonvalue.NewObject("name", "prompt.txt", "text",
			text)))
	}
	if newResult {
		command.Argv = append(command.Argv, "--new-result")
	}
	command.Argv = append(command.Argv, "--no-wait")
	answer, err := Call(TargetOf(record), command, CallOptions{Timeout: ShortS()})
	if err != nil {
		return nil, err
	}
	if answer.Code == 0 {
		applyAnswer(answer)
	}
	return answer, nil
}

// Pending is a delivered outcome's records, taken here once the coordinator has it.
type Pending struct {
	Answer *Answer
	Lanes  []string
	Record *jsonvalue.Object
	Local  bool
	Who    string
}

// Take writes the records of the delivered outcome here. A lane gone there (closed by --close-on-done, or by hand)
// leaves its left-behind record here before its pointer goes; a record that cannot be written keeps the pointer
// (#407).
func (p *Pending) Take() {
	applyAnswer(p.Answer)
	deliveries := p.Answer.Trailer.Value("deliveries")
	if p.Local {
		Apply(deliveries, false)
	} else {
		KeepCursors(deliveries, p.Who, p.Lanes)
	}
	records := p.Answer.Trailer.Object("records")
	for _, lane := range p.Lanes {
		if value, ok := records.Get(lane); ok && value == nil && p.Record != nil {
			if err := LeaveBehind(lane, p.Record, p.Answer.Trailer.Object("left_behind").Value(lane)); err != nil {
				fmt.Fprintf(stderr, "%s: its left-behind record could not be written (%s): its pointer stays; %s close "+
					"%s writes it\n", lane, osErrorText(err), Tool, lane)
				continue
			}
			DropPointer(lane, p.Record)
		}
	}
}

// Announce keeps a watch's local child's results `announced` here (the Codex wake fell back to a notification).
func (p *Pending) Announce() {
	if p.Local {
		Apply(p.Answer.Trailer.Value("deliveries"), true)
	}
}

// asCaller is the words that name the caller there.
func asCaller(who string) []string {
	if who == DefaultCaller {
		return nil
	}
	return []string{"--as", who}
}

// ForwardWait is a forwarded lane's wait: (its outcome message, its exit code, the records to take once delivered).
func ForwardWait(lane string, timeoutMin float64, closeOnDone bool, asName *string, record *jsonvalue.Object) (string,
	int, *Pending) {
	target := TargetOf(record)
	who := DeliveryCaller(asName)
	argv := []string{"wait", lane, "--foreground", "--no-detach", "--timeout-min", jsonvalue.FormatG(timeoutMin)}
	if closeOnDone {
		argv = append(argv, "--close-on-done")
	}
	command := NewCommand(append(argv, asCaller(who)...)...)
	command.Lanes, command.Held, command.Who = []string{lane}, true, who
	command.Expect.Set(lane, Expected(record))
	answer, err := Call(target, command, CallOptions{Timeout: timeoutMin*60 + waitSlackS})
	if err != nil {
		if !isLane(err) {
			panic(err)
		}
		LeftWorking = true // its machine did not answer: the lane may still work (#479)
		return fmt.Sprintf("%s wait %s on %s: %s. Not a lane result: check %s, then re-arm with %s wait %s.", Tool, lane,
			target.Label, errText(err), target.Label, Tool, lane), 1, nil
	}
	if answer.Refused() != "" {
		return fmt.Sprintf("%s wait %s: %s", Tool, lane, LastError(answer)), 1, nil
	}
	Checkpointed = answer.Code == CheckpointExit
	return strings.TrimRight(answer.Stdout, "\n"), answer.Code, &Pending{answer, []string{lane}, record, false, who}
}

// AnyForwarded is whether any of lanes runs on another machine (never inside a forwarded command).
func AnyForwarded(lanes []string) bool {
	if Forwarded != nil {
		return false
	}
	for _, lane := range lanes {
		if Pointer(lane) != nil {
			return true
		}
	}
	return false
}

type groupDone struct {
	label  string
	group  []string
	answer *Answer
	err    string
}

// fanOutPointer and fanOutCall are Pointer and Call as the fan-out calls them (seams: the Python test patches
// forwarding.pointer and forwarding.call).
var fanOutPointer, fanOutCall = Pointer, Call

// FanOutWatch is a watch over lanes on several machines: one `watch --foreground` per machine, this machine's own
// lanes in a local child; the first outcome ends the others.
func FanOutWatch(lanes []string, minutes float64) (string, int, []*Pending) {
	type group struct {
		target Target
		lanes  []string
		expect *jsonvalue.Object
	}
	var order []string
	groups := map[string]*group{}
	for _, lane := range lanes {
		record := fanOutPointer(lane)
		label := ""
		if record != nil {
			label = jsonvalue.Str(record.Value("machine"))
		}
		entry, ok := groups[label]
		if !ok {
			target := Target{Label: "this machine", Backend: LauncherBackend, Local: true}
			if record != nil {
				target = TargetOf(record)
			}
			entry = &group{target, nil, jsonvalue.NewObject()}
			groups[label] = entry
			order = append(order, label)
		}
		entry.lanes = append(entry.lanes, lane)
		if record != nil {
			entry.expect.Set(lane, Expected(record))
		}
	}
	done := make(chan groupDone, len(groups))
	var lock sync.Mutex
	running := map[string]*exec.Cmd{}
	stdins := map[string]io.WriteCloser{}
	ending, ended := "", false // the first group to finish (the local group's label is "")
	end := func(label string) {
		if stdin := stdins[label]; stdin != nil {
			stdin.Close()
		}
		if process := running[label]; process != nil && process.Process != nil {
			process.Process.Signal(sigterm)
		}
	}
	for _, label := range order {
		entry := groups[label]
		go func(label string, entry *group) {
			argv := append([]string{"watch"}, entry.lanes...)
			argv = append(argv, "--foreground", "--timeout-min", jsonvalue.FormatG(minutes))
			command := NewCommand(append(argv, asCaller(Caller)...)...)
			command.Lanes, command.Expect, command.Held, command.Who = entry.lanes, entry.expect, true, Caller
			started := func(process *exec.Cmd, stdin io.WriteCloser) {
				lock.Lock()
				running[label], stdins[label] = process, stdin
				late := ended && ending != label
				if late {
					end(label)
				}
				lock.Unlock()
			}
			answer, err := fanOutCall(entry.target, command, CallOptions{Timeout: minutes*60 + waitSlackS, Started: started})
			if err != nil {
				done <- groupDone{label, entry.lanes, nil, fmt.Sprintf("%s; its lanes (%s) are not watched", errText(err),
					strings.Join(entry.lanes, ", "))}
				return
			}
			done <- groupDone{label, entry.lanes, answer, ""}
		}(label, entry)
	}
	finished := []groupDone{<-done}
	if watchSettling != nil { // it delivers that outcome from now on: a send --no-wait reads it settling (#444)
		watchSettling(true)
	}
	lock.Lock()
	ending, ended = finished[0].label, true
	for label := range running {
		if label != ending {
			end(label)
		}
	}
	lock.Unlock()
	deadline := time.After(10 * time.Second)
collect:
	for len(finished) < len(groups) {
		select {
		case item := <-done:
			finished = append(finished, item)
		case <-deadline:
			break collect
		}
	}
	var messages []string
	var pending []*Pending
	code := -1
	rearm := map[string]bool{}
	for _, lane := range lanes {
		rearm[lane] = true
	}
	type reportingEntry struct {
		index int
		kept  any
	}
	var reporting []reportingEntry
	settled := map[string]string{} // the local group's settled outcomes: lane: the send it judged
	first := finished[0]
	isFirst := func(item groupDone) bool { return item.label == first.label }
	for _, item := range finished {
		where := orDefault(item.label, "this machine")
		if item.err != "" {
			LeftWorking = true // that machine's lanes are not watched and may still work (#479)
			if item.answer == nil && isFirst(item) {
				messages = append(messages, fmt.Sprintf("%s watch on %s: %s", Tool, where, item.err))
				if code == -1 {
					code = 1
				}
			}
			continue
		}
		answer := item.answer
		if answer == nil || answer.Trailer == nil || answer.Refused() != "" {
			if answer != nil && answer.Refused() != "" {
				for _, lane := range item.group {
					delete(rearm, lane)
				}
				if isFirst(item) {
					messages = append(messages, fmt.Sprintf("%s watch on %s: %s", Tool, where, LastError(answer)))
					if code == -1 {
						code = 1
					}
				}
			}
			continue
		}
		if answer.Code != 0 && answer.Code != 4 && !isFirst(item) {
			continue
		}
		kept := answer.Trailer.Value("rearm")
		if list, ok := kept.([]any); ok {
			keep := map[string]bool{}
			for _, lane := range list {
				keep[jsonvalue.Str(lane)] = true
			}
			for _, lane := range item.group {
				if !keep[lane] {
					delete(rearm, lane)
				}
			}
		}
		if delivered, ok := answer.Trailer.Value("settled").(*jsonvalue.Object); ok && item.label == "" {
			for _, lane := range delivered.Keys() { // this machine's lanes: the parent's markers a send reads (#444)
				if key, ok := delivered.Value(lane).(string); ok {
					settled[lane] = key
				}
			}
		}
		if answer.Trailer.Truthy(leftWorkingField) { // its machine's watch timed out: its lanes still work (#479)
			LeftWorking = true
		}
		reporting = append(reporting, reportingEntry{len(messages), kept})
		messages = append(messages, strings.TrimRight(answer.Stdout, "\n"))
		pending = append(pending, &Pending{answer, item.group, nil, item.label == "", Caller})
		if code == -1 || code == 0 {
			code = answer.Code
		}
	}
	allLists := len(reporting) > 0
	for _, entry := range reporting {
		if _, ok := entry.kept.([]any); !ok {
			allLists = false
		}
	}
	if allLists {
		for _, entry := range reporting {
			var kept []string
			for _, line := range splitLines(messages[entry.index]) {
				if !strings.HasPrefix(line, "Re-arm:") {
					kept = append(kept, line)
				}
			}
			messages[entry.index] = strings.Join(kept, "\n")
		}
		var names []string
		for _, lane := range lanes {
			if rearm[lane] {
				names = append(names, lane)
			}
		}
		closing = &watchClosing{rearm: names, line: true, settled: settled, minutes: minutes}
		if len(names) > 0 {
			messages = append(messages, fmt.Sprintf("Re-arm: %s watch %s --timeout-min %s", Tool,
				strings.Join(names, " "), jsonvalue.FormatG(minutes)))
		} else {
			messages = append(messages, fmt.Sprintf("Re-arm: nothing left to watch (every lane settled or is gone): "+
				"read the results, then close the accepted lanes (%s close <lane>).", Tool))
		}
	}
	if !allLists {
		closing = &watchClosing{settled: settled, minutes: minutes}
	}
	var shown []string
	for _, message := range messages {
		if message != "" {
			shown = append(shown, message)
		}
	}
	if code == -1 {
		code = 0
	}
	return strings.Join(shown, "\n"), code, pending
}
