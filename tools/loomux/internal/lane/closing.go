package lane

// `lane close` (closing.py) and a coordinator lane's lanes (scope.py).

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/job"
)

// IsChild is whether a start record is a lane of coordinator lane subName (whose pane is subPane) of this machine.
func IsChild(subName string, subPane any, record *jsonvalue.Object) bool {
	return subName != "" && jsonvalue.Eq(record.Value("parent"), subName) &&
		jsonvalue.Eq(record.Value("coordinator"), subPane) && !record.Truthy("parent_machine")
}

// Children is the lanes coordinator lane subName started and still owns: here, then its pointers.
func Children(subName string, subPane any) []LaneRecordPair {
	var out []LaneRecordPair
	for _, row := range LaneRecords(".lane") {
		if IsChild(subName, subPane, row.Record) {
			out = append(out, row)
		}
	}
	for _, row := range Pointers() {
		if subName != "" && jsonvalue.Eq(row.Record.Value("parent"), subName) &&
			jsonvalue.Eq(row.Record.Value("coordinator"), subPane) {
			out = append(out, row)
		}
	}
	return out
}

// closeResult is (closed, message).
type closeResult struct {
	Closed  bool
	Message string
}

// recordChanged checks the pinned start record (under the lock); nil when it is unchanged.
func recordChanged(name string, snapshot *jsonvalue.Object) *closeResult {
	current := StartRecord(name)
	if current == nil {
		return &closeResult{true, name + ": its start record is already gone; no further release performed"}
	}
	if !SameIdentity(current, snapshot) {
		return &closeResult{false, name + ": its start record changed; the replacement was left alone"}
	}
	return nil
}

// lockedChange is recordChanged under records_locked.
func lockedChange(name string, snapshot *jsonvalue.Object) (*closeResult, error) {
	var changed *closeResult
	err := RecordsLocked(nil, true, func() error {
		changed = recordChanged(name, snapshot)
		return nil
	})
	return changed, err
}

// closeTarget reads the named agent, or the recorded pane's, without renaming: (pane, state).
func closeTarget(name, recorded string, followMoves bool) (string, string, error) {
	seen, err := LaneLook(name, false, nil)
	if err != nil {
		return "", "", err
	}
	found, status, failure := seen.Pane, seen.State, seen.Error
	if found != "" && found != recorded && !followMoves {
		return "", "", Fail("the peer does not verify moved panes; agent is in %s, not recorded pane %s", found, recorded)
	}
	if failure == "agent_not_found" {
		again, err := LaneLook(recorded, false, nil)
		if err != nil {
			return "", "", err
		}
		status, failure = again.State, again.Error
	}
	if failure != "" && failure != "agent_not_found" {
		return "", "", Fail("cannot check its agent (%s)", failure)
	}
	return found, status, nil
}

// unsettled is a live harness a close without --force refuses.
func unsettled(status string) bool { return status != "" && !contains(KnownSettled, status) }

// waitToClose is --wait: until a working lane settles and an `unknown` one reaches a known settled state.
func waitToClose(name, recorded string, timeoutMS int, force bool) error {
	if timeoutMS == 0 {
		return nil
	}
	deadline := time.Now().Add(time.Duration(timeoutMS) * time.Millisecond)
	found, status, err := closeTarget(name, recorded, true)
	if err != nil {
		return err
	}
	target := recorded
	if found != "" {
		target = name
	}
	minutes := jsonvalue.FormatG(float64(timeoutMS) / 60_000)
	if status == "working" {
		state, failure, err := WaitState(target, SettledUntil, timeoutMS)
		if err != nil {
			return err
		}
		status = state
		if failure == "timeout" {
			if force {
				return nil
			}
			return Fail("still working after %s min; stop it before closing, or close it with %s close %s --force",
				minutes, Tool, name)
		}
	}
	if status == "unknown" {
		left := int(jsonvalue.RoundInt(float64(time.Until(deadline)) / float64(time.Millisecond)))
		failure := "timeout"
		if left > 0 {
			var err error
			if _, failure, err = WaitState(target, KnownSettled, left); err != nil {
				return err
			}
		}
		if failure == "timeout" && !force {
			return Fail("its state is still unknown after %s min (its harness reports none): inspect it (%s read "+
				"%s), then close it with %s close %s --force", minutes, Tool, name, Tool, name)
		}
	}
	return nil
}

// closePane closes a settled pane under its caller's name claim, checking identity before acting.
func closePane(name, recorded string, check func() error, force bool) (string, error) {
	found, status, err := closeTarget(name, recorded, true)
	if err != nil {
		return "", err
	}
	if status == "working" && !force {
		return "", Fail("still working; stop it, or close it with %s close %s --wait, or with --force to stop it "+
			"now; a harness writes its result before its turn ends: once you accept its RESULT: done, %s wait %s "+
			"--close-on-done closes it when it settles (as its own background command; Claude Code: run_in_background)",
			Tool, name, Tool, name)
	}
	if unsettled(status) && !force {
		return "", Fail("its state is %s (not idle, done or blocked: it may still work): inspect it (%s read %s), "+
			"then close it with %s close %s --wait (until a known idle, done or blocked state) or --force (stops it "+
			"now)", status, Tool, name, Tool, name)
	}
	pane := orDefault(found, recorded)
	backend, err := CurrentBackend()
	if err != nil {
		return "", err
	}
	rows, err := backend.Panes(nil)
	if err != nil {
		return "", err
	}
	panes := PaneIDs(rows)
	if err := check(); err != nil {
		return "", err
	}
	if found == "" && !panes[pane] {
		var labeled []string
		for _, row := range rows {
			if jsonvalue.Eq(row.Value("label"), name) {
				labeled = append(labeled, jsonvalue.Str(row.Value("pane_id")))
			}
		}
		if len(labeled) > 0 {
			closer := "herdr pane close <id>"
			if name, _ := CurrentName(); name == "rex" {
				closer = "rex block close <id>"
			}
			return "", Fail("its recorded pane %s is gone and no agent is named %s, but pane(s) %s carry its label: "+
				"if one is the lane, close it yourself (%s); the record stays until the lane's pane is gone", recorded,
				name, strings.Join(labeled, ", "), closer)
		}
	}
	if panes[pane] {
		if err := ClosePaneID(pane); err != nil {
			if !isLane(err) || !strings.HasSuffix(errText(err), "(pane_not_found)") {
				return "", err
			}
		}
		if rows, err = backend.Panes(nil); err != nil {
			return "", err
		}
		panes = PaneIDs(rows)
	}
	if err := check(); err != nil {
		return "", err
	}
	if panes[pane] {
		return "", Fail("pane %s is still open", pane)
	}
	moved, err := LaneLook(name, false, nil)
	if err != nil {
		return "", err
	}
	if moved.Pane != "" {
		return "", Fail("its named agent is still open in pane %s; the record stays", moved.Pane)
	}
	if moved.Error != "agent_not_found" {
		return "", Fail("cannot verify its agent is gone (%s)", orDefault(moved.Error, "no pane ID"))
	}
	return pane, check()
}

// closingName is, in a lane's .meta directory, the mark of a close that is taking the lane's pane down: who closes it and
// its process. It goes to the archive with the lane.
const closingName = "closing.json"

// closer is who a close runs for, and the machine it was forwarded from ("" for this one: pane ids repeat).
func closer() (string, string) {
	if Forwarded != nil {
		return Forwarded.Coordinator(), Forwarded.Machine()
	}
	return DeliveryCaller(nil), ""
}

// markClosing marks lane as being closed by this process; the function returned takes the mark back, for a close that
// left the lane open. No mark (ps does not answer) only means that the caller's listener may tell the pane's end.
func markClosing(lane string) func() {
	own := int64(os.Getpid())
	rows, ok := processRows(own)
	meta, err := LaneMeta(lane)
	if err != nil || !ok || rows[own].since <= 0 {
		return func() {}
	}
	path := filepath.Join(meta, closingName)
	who, machine := closer()
	if writeJSON(path, liveProcess{own, rows[own].since}.record().Set("who", who).Set("machine", machine)) != nil {
		return func() {}
	}
	return func() { os.Remove(path) }
}

// closedBy is whether a close of who's (of the machine this command was forwarded from, if it was) that still runs is
// taking lane's pane down.
func closedBy(lane, who string) bool {
	meta, err := LaneMeta(lane)
	if err != nil {
		return false
	}
	record := readJSON(filepath.Join(meta, closingName))
	machine := ""
	if Forwarded != nil {
		machine = Forwarded.Machine()
	}
	process, ok := processIn(record)
	if !ok || record.Str("who") != who || record.Str("machine") != machine {
		return false
	}
	rows, ok := processRows(process.pid)
	return ok && process.in(rows)
}

// CloseLane closes the lane using one snapshot: (closed, message).
func CloseLane(name string, snapshot *jsonvalue.Object, force bool) (bool, string, error) {
	return closeLaneWait(name, snapshot, 0, force)
}

func closeLaneWait(name string, snapshot *jsonvalue.Object, waitMin float64, force bool) (bool, string, error) {
	if snapshot == nil {
		return false, fmt.Sprintf("%s: not started by %s start; close it yourself only if your task created it", name,
			Tool), nil
	}
	if !SameIdentity(snapshot, snapshot) {
		return false, name + ": its start record is empty or unreadable; left untouched", nil
	}
	if snapshot.Truthy("machine") {
		return false, fmt.Sprintf("%s: started on %s before remote lanes were forwarded (#220): close it there by "+
			"hand, then remove its record here (%s)", name, jsonvalue.Str(snapshot.Value("machine")),
			StatePath(name, ".lane")), nil
	}
	if changed, err := lockedChange(name, snapshot); err != nil || changed != nil {
		if err != nil {
			return false, "", err
		}
		return changed.Closed, changed.Message, nil
	}
	UseRecord(snapshot)
	recorded := jsonvalue.Str(snapshot.Value("pane_id"))
	timeoutMS := int(jsonvalue.RoundInt(waitMin * 60_000))
	check := func() error {
		changed, err := lockedChange(name, snapshot)
		if err != nil {
			return err
		}
		if changed != nil {
			return Fail("%s", changed.Message)
		}
		return nil
	}
	closed, message, err := func() (bool, string, error) {
		if err := waitToClose(name, recorded, timeoutMS, force); err != nil {
			return false, "", err
		}
		var release func()
		var changed *closeResult
		owned := true
		err := RecordsLocked(nil, true, func() error {
			if changed = recordChanged(name, snapshot); changed != nil {
				return nil
			}
			var err error
			owned, release, err = LaneClaim(name)
			return err
		})
		if err != nil {
			return false, "", err
		}
		if changed != nil {
			return changed.Closed, changed.Message, nil
		}
		if !owned {
			return false, name + ": another start or close owns this lane; left untouched", nil
		}
		defer release()
		defer markClosing(name)() // after a close that succeeded it is in the archive
		pane, err := closePane(name, recorded, check, force)
		if err != nil {
			return false, "", err
		}
		return finishClose(name, snapshot, pane, true, true, false, "", jobsNote(name, snapshot), force)
	}()
	if err != nil && isLane(err) {
		if changed, lockErr := lockedChange(name, snapshot); lockErr == nil && changed != nil {
			return changed.Closed, changed.Message, nil
		}
	}
	return closed, message, err
}

// jobsNote is the close message's tail: the running loomux-jobs of this lane instance here.
func jobsNote(name string, snapshot *jsonvalue.Object) string {
	rows, err := JobRows()
	if err != nil {
		return fmt.Sprintf("; its loomux-jobs could not be listed (%s): loomux-job status", errText(err))
	}
	generation := snapshot.Value("generation")
	var running []*jsonvalue.Object
	for _, row := range rows {
		state, _ := row.Value("state").(string)
		if !jsonvalue.Eq(row.Value("owner_lane"), name) || contains(jobFinal, state) {
			continue
		}
		if jsonvalue.Truthy(generation) && row.Truthy("owner_generation") &&
			!jsonvalue.Eq(row.Value("owner_generation"), generation) {
			continue
		}
		running = append(running, row)
	}
	if len(running) == 0 {
		return ""
	}
	var parts []string
	for _, row := range running {
		part := fmt.Sprintf("%s (%s %s", jsonvalue.Str(row.Value("name")), jsonvalue.Str(row.Value("state")),
			job.Seconds(floatOf(row.Value("duration_s"))))
		if row.Truthy("summary") {
			part += ", " + jsonvalue.Str(row.Value("summary"))
		}
		part += fmt.Sprintf("; stop: LOOMUX_BACKEND=%s loomux-job stop %s)", jsonvalue.Str(row.Value("backend")),
			jsonvalue.Str(row.Value("name")))
		parts = append(parts, part)
	}
	plural := "s"
	if len(running) == 1 {
		plural = ""
	}
	return fmt.Sprintf("; its loomux-job%s left running: %s", plural, strings.Join(parts, "; "))
}

// strerrorOf is OSError.strerror, else str(error).
func strerrorOf(err error) string {
	var linked *errNotDirectory
	if errors.As(err, &linked) {
		return notDirectoryReason
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		text := errno.Error()
		return strings.ToUpper(text[:1]) + text[1:]
	}
	return osErrorText(err)
}

// finishClose releases the lane under the records lock: its directory goes to the archive.
func finishClose(name string, snapshot *jsonvalue.Object, pane string, closed, released, absent bool, failure,
	note string, forced bool) (bool, string, error) {
	var changed *closeResult
	err := RecordsLocked(nil, true, func() error {
		if changed = recordChanged(name, snapshot); changed != nil {
			return nil
		}
		if closed {
			line := "closed pane " + pane
			if failure != "" {
				line += "; " + failure
			}
			Log(StatePath(name, ".log"), line)
		} else if absent {
			Log(StatePath(name, ".log"), "removed only its matching start record; "+failure)
		}
		if closed || absent {
			if err := ArchiveLane(name, snapshot.Value("generation")); err != nil {
				note += fmt.Sprintf(" (its directory could not be archived: %s; it stays in %s)", strerrorOf(err),
					LaneDir(name))
			}
			if err := os.Remove(StatePath(name, ".lane")); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		outcome := "not released"
		if released {
			outcome = "released"
		}
		var forcedField any
		if forced {
			forcedField = true
		}
		UsageRecord("close", "target", name, "kind", snapshot.Value("kind"), "backend",
			orDefault(snapshot.Str("backend"), "herdr"), "outcome", outcome, "forced", forcedField)
		return nil
	})
	if err != nil {
		return false, "", err
	}
	if changed != nil {
		return changed.Closed, changed.Message, nil
	}
	if released {
		note += AfterClose()
	}
	if failure != "" {
		prefix := ""
		if closed {
			prefix = fmt.Sprintf("pane %s closed; ", pane)
		} else if absent {
			prefix = "removed only its matching start record; "
		}
		return false, fmt.Sprintf("%s: %s%s", name, prefix, failure), nil
	}
	forcedText := ""
	if forced {
		forcedText = " (--force)"
	}
	return true, fmt.Sprintf("%s: pane %s closed and released%s%s", name, pane, forcedText, note), nil
}

// CloseArgs are `lane close`'s arguments.
type CloseArgs struct {
	Names      []string
	Wait       bool
	TimeoutMin float64
	Force      bool
	Cascade    bool
	// Bound is, per name, the instance a reroute's close is bound to (#651: BoundIdentity); an ordinary close has none
	// and closes the lane the name records when it runs.
	Bound map[string]*jsonvalue.Object
}

// BoundIdentity is the instance an operation is bound to (#651): the record's pane and start identity (generation,
// else started), and the machine of a lane there (its pointer's).
func BoundIdentity(record *jsonvalue.Object) *jsonvalue.Object {
	out := Expected(record)
	if machine, ok := record.Value("machine").(string); ok && machine != "" {
		out.Set("machine", machine)
	}
	return out
}

// boundMatches is whether record (a start record here, or a pointer) is the instance bound names.
func boundMatches(record, bound *jsonvalue.Object) bool {
	if record == nil || !SameIdentity(record, bound) {
		return false
	}
	recorded, _ := record.Value("machine").(string)
	return strings.EqualFold(recorded, bound.Str("machine"))
}

// boundRefusal is why name's record (pointer: its pointer here, nil for a lane here) is not the instance an operation
// is bound to: the name was closed and started again since it was read ("" when it is that instance).
func boundRefusal(name, operation string, pointer, bound *jsonvalue.Object) string {
	current := pointer
	if bound.Str("machine") == "" {
		if pointer != nil {
			current = nil // bound to a lane here: a pointer is another lane
		} else {
			current = StartRecord(name)
		}
	}
	if boundMatches(current, bound) {
		return ""
	}
	where := ""
	if machine := bound.Str("machine"); machine != "" {
		where = " on " + machine
	}
	return fmt.Sprintf("%s: not the instance this %s is bound to (pane %s%s): the name was closed or started again "+
		"since it was read; left untouched", name, operation, jsonvalue.Str(bound.Value("pane_id")), where)
}

// expectedHere is the instance the caller's pointer binds for a command forwarded here (its envelope's expectation
// of name), nil for any other command: consumed at the point of mutation, not only before dispatch (#651).
func expectedHere(name string) *jsonvalue.Object {
	if Forwarded == nil {
		return nil
	}
	expected, _ := Forwarded.Expect.Value(name).(*jsonvalue.Object)
	return expected
}

// Cascade closes a coordinator lane's own lanes before it: nil when it has none; a result that stops its close.
func Cascade(name string, snapshot *jsonvalue.Object, cascade bool) (*closeResult, error) {
	return cascadeWith(name, snapshot, CloseArgs{Cascade: cascade}, map[string]bool{})
}

func cascadeWith(name string, snapshot *jsonvalue.Object, args CloseArgs, above map[string]bool) (*closeResult, error) {
	if snapshot.Len() == 0 || snapshot.Truthy("machine") {
		return nil, nil
	}
	lanes := Children(name, snapshot.Value("pane_id"))
	for _, row := range lanes {
		if above[row.Lane] || row.Lane == name {
			return &closeResult{false, fmt.Sprintf("%s: its records' parent links loop back to %s or above it; left "+
				"open", name, name)}, nil
		}
	}
	if len(lanes) == 0 {
		return nil, nil
	}
	var names []string
	for _, row := range lanes {
		names = append(names, row.Lane)
	}
	if !args.Cascade {
		return &closeResult{false, fmt.Sprintf("%s: coordinator lane with live lanes of its own (%s): pass --cascade "+
			"to close them first, or close them yourself; left open", name, strings.Join(names, ", "))}, nil
	}
	var failed []string
	nested := map[string]bool{name: true}
	for key := range above {
		nested[key] = true
	}
	for _, row := range lanes {
		lane, record := row.Lane, row.Record
		if record.Truthy("forwarded") && Forwarded != nil {
			fmt.Fprintf(stdout, "%s: runs on %s, started from %s: a forwarded close goes one hop: close it on %s (%s "+
				"close %s), then %s\n", lane, jsonvalue.Str(record.Value("machine")), ThisMachine(), ThisMachine(), Tool,
				lane, name)
			failed = append(failed, lane)
			continue
		}
		if record.Truthy("forwarded") {
			closed, why, err := ForwardClose(lane, record, args)
			if err != nil {
				closed, why = false, fmt.Sprintf("%s: %s", lane, errText(err))
			}
			if why != "" {
				fmt.Fprintln(stdout, why)
			}
			if !closed {
				failed = append(failed, lane)
			}
			continue
		}
		closed, message, err := closeOne(lane, record, args, nested)
		if err != nil {
			if asLane(err) == nil && !isOSError(err) {
				return nil, err
			}
			closed, message = false, fmt.Sprintf("%s: %s", lane, errText(err))
		}
		fmt.Fprintln(stdout, message)
		if !closed {
			failed = append(failed, lane)
		}
	}
	if len(failed) > 0 {
		return &closeResult{false, fmt.Sprintf("%s: left open: its lane(s) %s did not close", name,
			strings.Join(failed, ", "))}, nil
	}
	return nil, nil
}

// closeOne is `cascade(...) or close_lane(...)`.
func closeOne(name string, snapshot *jsonvalue.Object, args CloseArgs, above map[string]bool) (bool, string, error) {
	stopped, err := cascadeWith(name, snapshot, args, above)
	if err != nil {
		return false, "", err
	}
	if stopped != nil {
		return stopped.Closed, stopped.Message, nil
	}
	wait := 0.0
	if args.Wait {
		wait = args.TimeoutMin
	}
	return closeLaneWait(name, snapshot, wait, args.Force)
}

// isOSError is `except OSError` of a Go error: a filesystem or system call failure.
func isOSError(err error) bool {
	var path *os.PathError
	var link *os.LinkError
	var syscallErr *os.SyscallError
	var errno syscall.Errno
	return errors.As(err, &path) || errors.As(err, &link) || errors.As(err, &syscallErr) || errors.As(err, &errno)
}

// boundChecked runs after a bound close found its instance, before it reads anything else of the name (a test seam:
// the name replaced in between).
var boundChecked = func(string) {}

// Close is `lane close`: exit 1 when any lane did not close.
func Close(args CloseArgs) (int, error) {
	failed := 0
	for _, name := range args.Names {
		bound := args.Bound[name]
		closed, message, err := func() (bool, string, error) {
			if Forwarded == nil {
				record, err := CheckedLane(name)
				if err != nil {
					return false, "", err
				}
				if bound != nil {
					if refusal := boundRefusal(name, "close", record, bound); refusal != "" {
						return false, refusal, nil
					}
					boundChecked(name)
				}
				if pending := PendingPointer(name); record == nil && pending != nil && StartRecord(name) == nil {
					if bound != nil { // a start forwarded since the bound instance was read: never resolved nor closed
						return false, fmt.Sprintf("%s: not the instance this close is bound to (pane %s): a start of the "+
							"name forwarded to %s is pending since it was read; left untouched", name,
							jsonvalue.Str(bound.Value("pane_id")), jsonvalue.Str(pending.Value("machine"))), nil
					}
					outcome, err := ResolvePending(name, pending) // #407: close what the start made there, if anything
					if err != nil {
						return false, "", Fail("its start forwarded to %s is not confirmed and stays pending, nothing "+
							"was closed: %s", jsonvalue.Str(pending.Value("machine")), errText(err))
					}
					if outcome == pendingAbsent {
						return true, resolvedText(name, pending, outcome), nil
					}
					fmt.Fprintln(stdout, resolvedText(name, pending, outcome))
					record = Pointer(name)
				}
				if record != nil {
					closed, why, err := ForwardClose(name, record, args)
					if err != nil {
						return false, "", err
					}
					if why != "" {
						fmt.Fprintln(stdout, why)
					}
					return closed, "", errSkip
				}
			}
			snapshot := StartRecord(name)
			// A bound close, or one forwarded here, closes only the instance it names: the snapshot every later step
			// checks again under the records lock (closeLaneWait) is that instance or nothing.
			for _, expected := range []*jsonvalue.Object{bound, expectedHere(name)} {
				if expected != nil && snapshot != nil && !SameIdentity(snapshot, expected) {
					return false, fmt.Sprintf("%s: its start record is not the instance this close is bound to (pane %s): "+
						"the name was closed or started again; the replacement was left alone", name,
						jsonvalue.Str(expected.Value("pane_id"))), nil
				}
			}
			closed, message, err := closeOne(name, snapshot, args, map[string]bool{})
			if closed {
				reportLeftBehind(name, snapshot)
			}
			return closed, message, err
		}()
		if err == errSkip {
			if !closed {
				failed = 1
			}
			continue
		}
		if err != nil {
			if asLane(err) == nil && !isOSError(err) {
				return 0, err
			}
			closed, message = false, fmt.Sprintf("%s: %s", name, errText(err))
		}
		fmt.Fprintln(stdout, message)
		if !closed {
			failed = 1
		}
	}
	return failed, nil
}

// errSkip ends one iteration early (the message was printed already).
var errSkip = errors.New("skip")
