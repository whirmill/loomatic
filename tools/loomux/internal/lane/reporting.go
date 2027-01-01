package lane

// `lane status` (reporting.py).

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// treeRow is one start record status may list: (name, record, mirror, coordinator, orphaned).
type treeRow struct {
	name        string
	record      *jsonvalue.Object
	mirror      bool
	coordinator any
	orphaned    bool
}

// ShownSituations are the situations status adds to the state.
var ShownSituations = []string{"result", "checkpoint", "failed", "settled", "quiet"}

// exactInt is a value Python's `type(value) is int` accepts, as an int.
func exactInt(value any) (int64, bool) {
	switch number := value.(type) {
	case jsonvalue.Number:
		if number.IsInt() {
			return number.Int64()
		}
	case int:
		return int64(number), true
	case int64:
		return number, true
	}
	return 0, false
}

// Status is `lane status`: one row per lane `start` recorded: where it is, what its multiplexer says, its result and
// last event. By default the caller's own lanes and the orphans of its workspace; --all lists every record; inside a
// lane, only that lane and the lanes under it.
func Status(all, asJSON bool) int {
	here := NewLocalPanes(nil)
	var own *jsonvalue.Object
	if LauncherBackend != "" {
		own = here.Own(LauncherBackend)
		here.Live(LauncherBackend)
	}
	mine := CallerLane(here)
	var sub *SubLane
	if mine != "" {
		sub, _ = CoordinatorLane(mine)
	}
	// An advisor lane reads its coordinator's state (#470): its status lists what its coordinator's would (the lanes
	// whose coordinator is the pane its record names, forwarded ones and those under coordinator lanes included; --all:
	// every lane), as that coordinator was told them, read-only: no pending start resolved, no warning, nothing written.
	reader, readFor := false, ""
	if advisor, record := CallerAdvisor(here); advisor != "" {
		mine, sub, reader, readFor = "", nil, true, textOf(record.Value("coordinator"))
	}
	var records []treeRow
	for _, pair := range LaneRecords(".lane") {
		records = append(records, treeRow{name: pair.Lane, record: pair.Record})
	}
	if mine != "" {
		var below []treeRow
		if sub != nil {
			below = descendants([]treeRow{{name: sub.Name, record: jsonvalue.NewObject("pane_id", sub.Pane)}}, records)
		}
		var kept []treeRow
		for _, row := range records {
			if row.name == mine && !row.record.Truthy("machine") {
				kept = append(kept, row)
			}
		}
		records = append(kept, below...)
	}
	filtered := !(all || mine != "" || own == nil) || reader && !all
	var shown []treeRow
	for _, row := range records {
		record := row.record
		UseRecord(record)
		coordinator := record.Value("coordinator")
		orphaned := false
		if jsonvalue.Truthy(coordinator) && !row.mirror && !record.Truthy("coordinator_machine") {
			alive := here.Alive(coordinator)
			orphaned = alive != nil && !*alive
		}
		if filtered {
			workspace := record.Value("coordinator_workspace")
			if !jsonvalue.Truthy(workspace) {
				workspace = nil
				if !record.Truthy("machine") {
					workspace = record.Value("workspace_id")
				}
			}
			ours := jsonvalue.Truthy(coordinator) && jsonvalue.Eq(here.Own(PaneBackend(coordinator)).Value("pane_id"),
				coordinator)
			if reader {
				ours = readFor != "" && jsonvalue.Eq(coordinator, readFor) && !record.Truthy("coordinator_machine")
			}
			if !ours && (reader || !((orphaned || !jsonvalue.Truthy(coordinator)) &&
				jsonvalue.Eq(workspace, own.Value("workspace_id")))) {
				continue
			}
		}
		shown = append(shown, treeRow{row.name, record, row.mirror, coordinator, orphaned})
	}
	if filtered { // the tree: the lanes under the caller's coordinator lanes too
		var tops []treeRow
		names := map[string]bool{}
		for _, row := range shown {
			names[row.name] = true
			if !row.record.Truthy("machine") {
				tops = append(tops, row)
			}
		}
		var unshown []treeRow
		for _, pair := range LaneRecords(".lane") {
			if !names[pair.Lane] {
				unshown = append(unshown, treeRow{name: pair.Lane, record: pair.Record})
			}
		}
		for _, row := range descendants(tops, unshown) {
			coordinator := row.record.Value("coordinator")
			alive := here.Alive(coordinator)
			shown = append(shown, treeRow{row.name, row.record, false, coordinator, alive != nil && !*alive})
		}
	}
	shown = treeOrder(shown)
	var ownerLanes, ownerPanes map[string]bool // told to their own coordinator, not to a root (#470)
	if mine == "" && !reader {
		ownerLanes, ownerPanes = ownerFacingTree()
	}
	listing := &ProcessListing{}
	who := DeliveryCaller(nil)
	if shipped := ShippedCaller(); shipped != "" { // a status forwarded here: the caller its cursors name (#495)
		who = shipped
	}
	if reader && callerName.MatchString(readFor) {
		who = readFor // what its coordinator was told
	}
	type paneKey struct{ label, backend string }
	panes := map[paneKey]map[string]bool{}
	panesRead := map[paneKey]bool{}
	heavyReports := map[string]*jsonvalue.Object{}
	heavyRead := map[string]bool{}
	listeners := &statusListeners{} // whether each lane's coordinator here has a listener alive (#551)
	rows := []any{}
	var rowObjects []*jsonvalue.Object
	for _, row := range shown {
		name, record := row.name, row.record
		UseRecord(record)
		label := ""
		if record.Truthy("machine") {
			label = jsonvalue.Str(record.Value("machine"))
		}
		backend, _ := CurrentName()
		key := paneKey{label, backend}
		if !panesRead[key] {
			panesRead[key] = true
			if label == "" {
				panes[key] = here.Live(backend)
			}
		}
		if !heavyRead[label] {
			heavyRead[label] = true
			if label == "" {
				heavyReports[label] = HeavyReport(false)
			}
		}
		pane := record.Value("pane_id")
		var state, agentState, agentError, note string
		if panes[key] == nil {
			if label != "" {
				state = fmt.Sprintf("unknown: started on %s before forwarding (#220): close it there by hand", label)
			} else {
				state = fmt.Sprintf("unknown: %s not reachable (%s)", MuxLabel(), ServerStatusCommand(""))
			}
		} else {
			look, err := LaneLook(name, true, nil)
			if err != nil {
				panic(err)
			}
			if look.Pane != "" {
				pane = look.Pane
			}
			state, agentError, note = look.State, look.Error, look.Note
			agentState = state
			if state == "" {
				text, _ := pane.(string)
				if panes[key][text] {
					state = "no agent"
				} else {
					state = "gone (close it to release the record)"
				}
			}
		}
		assigned := ViewOf(name, who, record, false)
		resultFile := assigned.ResultPath()
		var result any
		fresh, sha := false, ""
		marker := assigned.Marker()
		if resultFile != "" {
			var line string
			line, sha = ReadResult(resultFile)
			fresh = line != "" && !BeforeSend(marker, sha)
			switch {
			case fresh:
				result = line
			case line != "":
				result = line + " (from before the last send)"
			case sha != "":
				result = "no final RESULT: line"
			default:
				result = "missing"
			}
		}
		var situation *Verdict
		if panes[key] != nil {
			freshResult := ""
			if fresh {
				freshResult, _ = result.(string)
			}
			text, _ := pane.(string)
			found := LaneSituation(name, text, agentState, agentError, resultFile, freshResult,
				fresh && CallerDelivered(marker, sha), marker, note, listing)
			situation = &found
		}
		armed := AnyWait(name) != nil
		var job *Job
		if situation != nil {
			job = situation.Job
		}
		toldResult, owed := deliveryOwed(assigned.Record.Value("delivered"), fresh, sha, situation, marker)
		untold := 0
		if AdviseRecord(record) && LaneName.MatchString(name) { // its own count, sent to or not (#470)
			owed, untold = adviceOwed(owed, name, who)
		}
		marks := []string{}
		if row.orphaned {
			marks = append(marks, fmt.Sprintf("orphaned (coordinator pane %s gone)", jsonvalue.Str(row.coordinator)))
		}
		if OwnerFacing(record) { // it owes the root that started it nothing (#470)
			owed = nil
		} else if fresh && !armed && !toldResult {
			marks = append(marks, "result unread (no wait armed)")
		}
		// an advisor lane owing no consultation's result waits for the owner, not stuck (#533)
		awaited := !(AdviseRecord(record) && LaneName.MatchString(name)) || PendingConsultation(name, resultFile)
		woken := rewoken(name)
		flags, warnings := LaneFlags(name, state, armed, fresh, awaited, woken, assigned.Sent())
		if line, _ := result.(string); fresh && CallerDelivered(marker, sha) && DoneLine.MatchString(line) &&
			job == nil && !LaneWaitArmed(name) && !AdviseRecord(record) && !contains(owed, "checkpoint") {
			doneFlags, doneWarnings := DoneNotClosedFlags(name, state)
			flags, warnings = append(flags, doneFlags...), append(warnings, doneWarnings...)
		}
		if OwnerFacing(record) {
			flags, warnings = ownerFacingFlags(state), []string{}
		}
		marks = append(marks, flags...)
		if adviceMarks, adviceWarnings := adviceFlags(name, untold, untold > 0 && CallerWait(name, who) != nil, woken); !OwnerFacing(record) {
			marks, warnings = append(marks, adviceMarks...), append(warnings, adviceWarnings...)
		}
		if mine != "" && (sub == nil || name == mine) || reader || ownerLanes[name] {
			warnings = []string{} // a lane never re-arms, nor waits on itself: the marks are enough for it
		}
		if legacy := LegacyClass(record); legacy != "" { // reporting only: its class stays null (#649)
			warnings = append(warnings, legacy)
		}
		heavyRows := []any{}
		for _, slot := range busySlots(heavyReports[label]) {
			if jsonvalue.Truthy(pane) && jsonvalue.Eq(slot.Value("pane"), pane) {
				kept := jsonvalue.NewObject()
				for _, field := range []string{"slot", "pid", "command", "elapsed_s"} {
					kept.Set(field, slot.Value(field))
				}
				heavyRows = append(heavyRows, kept)
			}
		}
		depth, ok := exactInt(record.Value("depth"))
		if !ok {
			depth = 1
		}
		var ownJob, kind any
		if job != nil {
			ownJob = job.String()
		}
		if situation != nil {
			kind = string(situation.Kind)
		}
		var listener any
		if !record.Truthy("coordinator_machine") {
			listener = listeners.of(textOf(row.coordinator))
		}
		object := jsonvalue.NewObject("lane", name, "machine", strOrNone(label), "pane_id", pane,
			"kind", record.Value("kind"), "model", record.Value("model"), "effort", record.Value("effort"),
			"branch", record.Value("branch"), "role", record.Value("role"), "class", strOrNone(RecordClass(record)),
			"route", nilObject(RouteOf(record)), panelSeatKey, nilObject(PanelSeatOf(record)), "depth", depth, "parent", record.Value("parent"), "state", state,
			"coordinator", row.coordinator, "orphaned", row.orphaned, "own_job", ownJob, "situation", kind,
			"marks", stringsAny(marks), "warnings", stringsAny(warnings), "wait_armed", armed, "listener", listener,
			"listened", listeners.follow(name, textOf(row.coordinator)),
			"result_file", strOrNone(resultFile), "result", result, "failure", assigned.Record.Value("failure"),
			"owed", stringsAny(owed), "last_event", cut(LastLine(StatePath(name, ".log")), 200), "heavy", heavyRows)
		rows = append(rows, object)
		rowObjects = append(rowObjects, object)
	}
	UseRecord(jsonvalue.NewObject())
	if !heavyRead[""] {
		heavyRead[""] = true
		heavyReports[""] = HeavyReport(false)
	}
	var forwardedWarnings []string
	if Forwarded == nil && !(mine != "" && sub == nil) {
		var coordinators map[string]bool // every pointer: --all, or no caller pane
		if mine != "" || (own != nil && !all) || (reader && !all) {
			coordinators = map[string]bool{}
			if sub != nil {
				coordinators[sub.Pane] = true
			} else if reader {
				coordinators[readFor] = true
			} else {
				coordinators[jsonvalue.Str(own.Value("pane_id"))] = true
			}
			for _, row := range shown {
				if row.record.Truthy("pane_id") && !row.record.Truthy("machine") {
					coordinators[jsonvalue.Str(row.record.Value("pane_id"))] = true
				}
			}
		}
		var found []*jsonvalue.Object
		var warnings []string
		if reader { // read-only: no pending start resolved (no write, no SSH for it), no warning for the coordinator
			found, warnings = pointerRows(coordinators, nil, who)
			for _, object := range found {
				object.Set("warnings", []any{})
			}
		} else {
			found, warnings = StatusRows(coordinators, ownerPanes, who)
		}
		for _, object := range found { // their coordinator is a pane here, and so is its listener
			lane := textOf(object.Value("lane"))
			pane := textOf(Pointer(lane).Value("coordinator"))
			object.Set("listener", listeners.of(pane)).Set("listened", listeners.follow(lane, pane))
			rows = append(rows, object)
			rowObjects = append(rowObjects, object)
		}
		forwardedWarnings = warnings
	}
	if flat := FlatRecordNote(""); flat != "" {
		forwardedWarnings = append(forwardedWarnings, flat)
	}
	note, mineLine := "", ""
	if Forwarded == nil {
		note = StatusNote()
		if held := HeldNote(); held != "" { // starts held here for missing secret files (#407)
			note = strings.TrimPrefix(note+"\n"+held, "\n")
		}
		mineLine = ownPaneLine(here)
	}
	if asJSON {
		fmt.Fprintln(stdout, jsonvalue.DumpIndent(rows, 2, false))
		if mineLine != "" {
			fmt.Fprintln(stderr, mineLine)
		}
		for _, warning := range forwardedWarnings {
			fmt.Fprintln(stderr, "warning: "+warning)
		}
		if note != "" {
			fmt.Fprintln(stderr, note)
		}
		return 0
	}
	printStatus(rowObjects, own, all, mineLine, note, listeners.lines(), heavyReports, forwardedWarnings)
	return 0
}

// runsText is what a status row says its start resolved (#498): its model and effort (the harness's default for one
// it was not given) and its role with its class; "" for a start that resolved none of them (a bare --kind).
func runsText(row *jsonvalue.Object) string {
	if !row.Truthy("model") && !row.Truthy("effort") && !row.Truthy("role") {
		return ""
	}
	shown := func(key string) string {
		if row.Truthy(key) {
			return jsonvalue.Str(row.Value(key))
		}
		return "harness default"
	}
	text := fmt.Sprintf("model %s, effort %s", shown("model"), shown("effort"))
	if row.Truthy("role") {
		text += "; role " + jsonvalue.Str(row.Value("role"))
		if row.Truthy("class") {
			text += ", class " + jsonvalue.Str(row.Value("class"))
		}
	}
	return text
}

// busySlots are a lane-heavy report's busy slots.
func busySlots(report *jsonvalue.Object) []*jsonvalue.Object {
	var busy []*jsonvalue.Object
	items, _ := jsonvalue.List(report.Value("slots"))
	for _, item := range items {
		if slot, ok := item.(*jsonvalue.Object); ok && slot.Truthy("busy") {
			busy = append(busy, slot)
		}
	}
	return busy
}

// printStatus is status's text output.
func printStatus(rows []*jsonvalue.Object, own *jsonvalue.Object, all bool, mineLine, note string, listeners []string,
	heavyReports map[string]*jsonvalue.Object, warnings []string) {
	if mineLine != "" {
		fmt.Fprintln(stdout, mineLine)
	}
	if note != "" {
		fmt.Fprintln(stdout, note)
	}
	if len(rows) == 0 {
		suffix := ""
		if !all && own != nil {
			suffix = fmt.Sprintf(" for pane %s (--all: every lane)", jsonvalue.Str(own.Value("pane_id")))
		}
		fmt.Fprintln(stdout, "no lanes recorded"+suffix)
	}
	for _, row := range rows {
		where := ""
		if row.Truthy("machine") {
			where = "  on " + jsonvalue.Str(row.Value("machine"))
		}
		shown := ""
		if situation, ok := row.Value("situation").(string); ok && contains(ShownSituations, situation) {
			shown = " (" + situation + ")"
		}
		line := fmt.Sprintf("%s  %s%s  %s  %s%s", jsonvalue.Str(row.Value("lane")), jsonvalue.Str(row.Value("pane_id")), where,
			jsonvalue.Str(row.Value("kind")), jsonvalue.Str(row.Value("state")), shown)
		if row.Truthy("own_job") {
			line += ", own job " + jsonvalue.Str(row.Value("own_job"))
		}
		if row.Truthy("wait_armed") {
			line += "  wait armed"
		} else {
			line += "  wait none"
		}
		for _, mark := range jsonvalue.Strings(row.Value("marks")) {
			line += "  [" + mark + "]"
		}
		fmt.Fprintln(stdout, line)
		if row.Truthy("coordinator") && !jsonvalue.Eq(row.Value("coordinator"), own.Value("pane_id")) {
			fmt.Fprintln(stdout, "  coordinator: "+jsonvalue.Str(row.Value("coordinator")))
		}
		if row.Truthy("parent") {
			fmt.Fprintf(stdout, "  parent: %s (depth %s)\n", jsonvalue.Str(row.Value("parent")), jsonvalue.Str(row.Value("depth")))
		}
		if row.Truthy("branch") {
			fmt.Fprintln(stdout, "  branch: "+jsonvalue.Str(row.Value("branch")))
		}
		if runs := runsText(row); runs != "" {
			fmt.Fprintln(stdout, "  runs: "+runs)
		}
		if route, ok := row.Value("route").(*jsonvalue.Object); ok {
			fmt.Fprintln(stdout, "  route: "+RecordedRouteText(row.Value("role"), route, PanelSeatOf(row)))
		}
		if sameVendorSeat(PanelSeatOf(row)) {
			fmt.Fprintln(stdout, "  NOTE: "+sameVendorSeatNote)
		}
		if row.Truthy("result_file") {
			fmt.Fprintf(stdout, "  result: %s: %s\n", jsonvalue.Str(row.Value("result_file")), jsonvalue.Str(row.Value("result")))
		}
		if row.Truthy("owed") {
			suffix := " (no wait armed)"
			if row.Truthy("wait_armed") {
				suffix = ""
			}
			fmt.Fprintf(stdout, "  not told yet: %s%s\n", strings.Join(jsonvalue.Strings(row.Value("owed")), ", "), suffix)
		}
		last := "(no log)"
		if row.Truthy("last_event") {
			last = jsonvalue.Str(row.Value("last_event"))
		}
		fmt.Fprintln(stdout, "  last: "+last)
		items, _ := jsonvalue.List(row.Value("heavy"))
		for _, item := range items {
			slot, _ := item.(*jsonvalue.Object)
			fmt.Fprintf(stdout, "  heavy: slot %s  pid %s  %ss  %s\n", jsonvalue.Str(slot.Value("slot")),
				jsonvalue.Str(slot.Value("pid")), jsonvalue.Str(slot.Value("elapsed_s")), jsonvalue.Str(slot.Value("command")))
		}
		for _, warning := range jsonvalue.Strings(row.Value("warnings")) {
			fmt.Fprintln(stdout, "  warning: "+warning)
		}
	}
	for _, line := range listeners {
		fmt.Fprintln(stdout, line)
	}
	labels := make([]string, 0, len(heavyReports))
	for label := range heavyReports {
		labels = append(labels, label)
	}
	sort.Strings(labels)
	for _, label := range labels {
		report := heavyReports[label]
		if report.Len() == 0 {
			continue
		}
		on := ""
		if label != "" {
			on = " on " + label
		}
		loads, _ := jsonvalue.List(report.Value("load"))
		if len(loads) == 0 {
			panic("lane-heavy report without a load")
		}
		load, _ := jsonvalue.Float(loads[0])
		fmt.Fprintf(stdout, "lane-heavy%s: %d/%s slots busy, load %s on %s cores (lane-heavy status)\n", on,
			len(busySlots(report)), jsonvalue.Str(report.Value("max")), jsonvalue.FormatF(load, 1), jsonvalue.Str(report.Value("cores")))
	}
	for _, warning := range warnings {
		fmt.Fprintln(stdout, "warning: "+warning)
	}
	var flagged []string
	for _, row := range rows {
		if row.Truthy("warnings") {
			flagged = append(flagged, jsonvalue.Str(row.Value("lane")))
		}
	}
	if len(flagged) > 0 {
		fmt.Fprintf(stdout, "warning: %d lane(s) need you: %s (see each warning above)\n", len(flagged),
			strings.Join(flagged, ", "))
	}
}

// ownPaneLine is the caller's own pane on the launcher's multiplexer, or `own pane: unknown (<why>)`.
func ownPaneLine(here *LocalPanes) string {
	if LauncherBackend == "" {
		return fmt.Sprintf("own pane: unknown (%s)", NoChoice())
	}
	pane := here.Own(LauncherBackend)
	if pane == nil {
		return fmt.Sprintf("own pane: unknown (%s)", orDefault(here.OwnError(LauncherBackend), "no pane found"))
	}
	line := "own pane: " + jsonvalue.Str(pane.Value("pane_id"))
	for _, pair := range [][2]string{{"tab", "tab_id"}, {"workspace", "workspace_id"}, {"label", "label"}} {
		if pane.Truthy(pair[1]) {
			line += fmt.Sprintf("  %s %s", pair[0], jsonvalue.Str(pane.Value(pair[1])))
		}
	}
	return line
}

// descendants are the rows under the coordinator lanes tops, down the tree, each once; a local coordinator lane's
// lanes only.
func descendants(tops, rows []treeRow) []treeRow {
	var found []treeRow
	seen := map[string]bool{}
	for _, top := range tops {
		seen[top.name] = true
	}
	level := tops
	for len(level) > 0 {
		var next []treeRow
		for _, row := range rows {
			if seen[row.name] {
				continue
			}
			for _, top := range level {
				if IsChild(top.name, top.record.Value("pane_id"), row.record) {
					next = append(next, row)
					break
				}
			}
		}
		for _, row := range next {
			seen[row.name] = true
		}
		found = append(found, next...)
		level = nil
		for _, row := range next {
			if !row.record.Truthy("machine") {
				level = append(level, row)
			}
		}
	}
	return found
}

// treeOrder is rows in order, each coordinator lane's own lanes right after it, down the tree.
func treeOrder(shown []treeRow) []treeRow {
	placed := map[string]bool{}
	var ordered []treeRow
	var place func(row treeRow)
	place = func(row treeRow) {
		ordered = append(ordered, row)
		placed[row.name] = true
		for _, child := range shown {
			if !placed[child.name] && IsChild(row.name, row.record.Value("pane_id"), child.record) {
				place(child)
			}
		}
	}
	for _, row := range shown {
		if placed[row.name] {
			continue
		}
		child := false
		for _, other := range shown {
			if IsChild(other.name, other.record.Value("pane_id"), row.record) {
				child = true
				break
			}
		}
		if !child {
			place(row)
		}
	}
	for _, row := range shown {
		if !placed[row.name] {
			ordered = append(ordered, row)
		}
	}
	return ordered
}

// deliveryOwed is (whether this send's fresh result was given to a caller, what was not given yet).
func deliveryOwed(delivered any, fresh bool, sha string, situation *Verdict, marker *jsonvalue.Object) (bool, []string) {
	given, isText := delivered.(string)
	toldResult := fresh && sha != "" && isText && sha == given
	owed := []string{}
	if fresh && !toldResult {
		owed = append(owed, "result")
	}
	if situation != nil {
		kind := string(situation.Kind)
		if kind == "checkpoint" {
			owed = append(owed, "checkpoint")
		} else if (kind == "failed" || kind == "settled" || kind == "quiet") && !ReportedOf(marker)[kind] {
			owed = append(owed, kind)
		}
	}
	return toldResult, owed
}

// adviceOwed is an advisor lane's owed list: its untold checkpoints counted by kind (AdviseKinds' order, then any other
// kind, so that the count names every one the mark counts), in place of "checkpoint"; and how many there are.
func adviceOwed(owed []string, lane, who string) ([]string, int) {
	untold := UntoldAdvice(lane, who)
	kept := []string{}
	for _, item := range owed {
		if item != "checkpoint" {
			kept = append(kept, item)
		}
	}
	return append(kept, untold.Counted()...), untold.Total
}

// AdviceNotTold is the status mark of an advisor lane whose untold checkpoints nothing armed on it for the caller
// follows (#507): a wait on another lane, another caller's or a settling one does not, and reading them tells nothing.
const AdviceNotTold = "ADVICE NOT TOLD"

// adviceFlags are the status mark and warning of an advisor lane with untold checkpoints and nothing armed on it; woken:
// the caller's rewake hook hands them over (rewoken).
func adviceFlags(lane string, untold int, armed, woken bool) ([]string, []string) {
	if untold == 0 || armed {
		return nil, nil
	}
	if woken {
		return []string{AdviceNotTold}, []string{fmt.Sprintf("%s has %d checkpoint(s) you were not told%s now: your rewake "+
			"hook hands them over when this turn ends: %s; %s checkpoints %s only shows them", lane, untold,
			adviceUnfollowed, rewokenNoWait(), Tool, lane)}
	}
	return []string{AdviceNotTold}, []string{fmt.Sprintf("%s has %d checkpoint(s) you were not told%s (a wait on "+
		"another lane, another caller's or one settling on an earlier outcome does not): arm %s watch --mine or %s wait %s as its own background command; %s checkpoints %s "+
		"only shows them", lane, untold, adviceUnfollowed, Tool, Tool, lane, Tool, lane)}
}

// adviceUnfollowed names the advice warning among a row's warnings.
const adviceUnfollowed = " and no wait or watch of yours follows it"

// pointerArmed is the forwarded status row of lane on another machine as the caller who sees it here (#509 review):
// wait_armed with any wait armed here on it, the advice mark and warning dropped when one here follows it for who.
func pointerArmed(lane, who string, row *jsonvalue.Object) *jsonvalue.Object {
	if LaneWaitArmed(lane) { // a wait here (a --close-on-done one may close it) follows the lane its machine saw with none
		row = withoutMark(row, DoneNotClosed, doneNotClosedWarning)
	}
	return forwardedArmed(row, AnyWait(lane) != nil, CallerWait(lane, who) != nil)
}

// forwardedArmed is a forwarded status row with wait_armed as this machine sees it: a wait armed here (local) or there.
// One armed here that follows the lane for the caller (follows: CallerWait, not another caller's nor a settling one)
// tells its untold checkpoints, so the advice mark and warning its machine gave go.
func forwardedArmed(row *jsonvalue.Object, local, follows bool) *jsonvalue.Object {
	if follows {
		row = withoutAdviceNotTold(row)
	}
	return row.Set("wait_armed", local || row.Truthy("wait_armed"))
}

// withoutAdviceNotTold is a forwarded status row without the advice mark and warning its machine gave (#509 review):
// a wait armed here on the lane, not yet seen there, follows it.
func withoutAdviceNotTold(row *jsonvalue.Object) *jsonvalue.Object {
	return withoutMark(row, AdviceNotTold, adviceUnfollowed)
}

// withoutMark is a forwarded status row without mark and the warnings that hold phrase.
func withoutMark(row *jsonvalue.Object, mark, phrase string) *jsonvalue.Object {
	keep := func(field string, drop func(string) bool) {
		items, ok := jsonvalue.List(row.Value(field))
		if !ok {
			return
		}
		kept := []any{}
		for _, item := range items {
			if text, ok := item.(string); !ok || !drop(text) {
				kept = append(kept, item)
			}
		}
		row.Set(field, kept)
	}
	keep("marks", func(text string) bool { return text == mark })
	keep("warnings", func(text string) bool { return strings.Contains(text, phrase) })
	return row
}

// DoneNotClosed is the status mark of an idle lane whose RESULT: done of its last send the caller was told, with nothing
// armed on it: a harness writes its result before its turn ends, so a close then refused (still working) leaves it open
// unless retried. A follow-up send makes that result one from before the send, and the mark goes.
const DoneNotClosed = "DONE, NOT CLOSED"

// doneNotClosedWarning is the phrase of DoneNotClosed's warning (a forwarded row drops it with the mark).
const doneNotClosedWarning = "and you were told its RESULT: done"

// LaneWaitArmed is a live `lane wait` armed on this lane here (one that may carry --close-on-done), never a watch or a
// listener: those follow every open lane and close none, so they leave DoneNotClosed shown.
func LaneWaitArmed(lane string) bool {
	paths := []string{StatePath(lane, ".pid")}
	if remoteMarkerWaits(StatePath(lane, ".remote-pid")) {
		paths = append(paths, StatePath(lane, ".remote-pid"))
	}
	if LaneName.MatchString(lane) {
		meta, _ := LaneMeta(lane)
		paths = append(paths, WaitMarkers(meta, WaitPrefix)...)
	}
	for _, path := range paths {
		if RunningWait(path, lane) != nil {
			return true
		}
	}
	return false
}

// remoteMarkerWaits is whether the .remote-pid marker at path names a forwarded command that may be a wait: not a
// watch (watch --mine included); a marker that names none (an older version's) counts as one.
func remoteMarkerWaits(path string) bool {
	record := readJSON(path)
	if record == nil {
		return false
	}
	command, ok := record.Value("command").(string)
	return !ok || command == "wait"
}

// DoneNotClosedFlags are DoneNotClosed's mark and warning for a lane in state (none unless idle or done).
func DoneNotClosedFlags(lane, state string) ([]string, []string) {
	if state != "idle" && state != "done" {
		return nil, nil
	}
	return []string{DoneNotClosed}, []string{fmt.Sprintf("%s is %s %s: close it once you accept that result "+
		"(%s close %s); keep it only for a follow-up you send it now", lane, state, doneNotClosedWarning, Tool, lane)}
}

// LaneFlags are the status marks and warnings of a lane that waits for its coordinator or has nothing armed; awaited:
// a result is awaited of it when idle (false for an advisor lane owing no consultation's result, #533); woken: its events
// reach the caller by themselves (rewoken), so the marks stay and no warning asks for a wait.
func LaneFlags(lane, state string, armed, fresh, awaited, woken bool, sent float64) ([]string, []string) {
	rearm := Tool + " wait " + lane
	answered, unarmed := ", then re-arm with "+rearm, "so nothing wakes you when it ends or asks: arm "+rearm+
		" as its own background command (never `... &` in a compound command)"
	waits := ", or re-arm with " + rearm + " if it waits on its own job"
	if woken {
		answered, waits = "", "; its events reach you by themselves"
		unarmed = "but your rewake hook arms one when this turn ends: " + rewokenNoWait()
	}
	marks, warnings := []string{}, []string{}
	if state == "blocked" {
		marks = append(marks, "WAITING FOR INPUT")
		warnings = append(warnings, fmt.Sprintf("%s waits for input: read it in full (%s read %s), answer within "+
			"scope or ask the user%s", lane, Tool, lane, answered))
	}
	if (state == "working" || state == "blocked") && !armed {
		marks = append(marks, "NO WAIT ARMED")
		warnings = append(warnings, fmt.Sprintf("%s is %s and no wait is armed, %s", lane, state, unarmed))
	} else if (state == "idle" || state == "done") && !armed && !fresh && awaited && sent != 0 {
		marks = append(marks, "IDLE, NO RESULT")
		warnings = append(warnings, fmt.Sprintf("%s is %s since its last send with no fresh RESULT: line and no wait "+
			"armed: read it (%s read %s); answer a question%s", lane, state, Tool, lane, waits))
	}
	return marks, warnings
}

// ownerFacingTree is the lanes here under the owner-facing coordinator lanes, by name, and the panes that coordinate
// them and the lanes on other machines (the owner-facing lanes' own and their coordinator lanes'): their coordinator
// answers them, so a root's status shows their state and marks and warns of nothing.
func ownerFacingTree() (map[string]bool, map[string]bool) {
	var tops, rest []treeRow
	for _, pair := range LaneRecords(".lane") {
		row := treeRow{name: pair.Lane, record: pair.Record}
		if OwnerFacing(pair.Record) {
			tops = append(tops, row)
		} else {
			rest = append(rest, row)
		}
	}
	names, panes := map[string]bool{}, map[string]bool{}
	for _, row := range tops {
		panes[textOf(row.record.Value("pane_id"))] = true
	}
	for _, row := range descendants(tops, rest) {
		names[row.name] = true
		if !row.record.Truthy("machine") {
			panes[textOf(row.record.Value("pane_id"))] = true
		}
	}
	delete(panes, "")
	return names, panes
}

// ownerFacingFlags are the status marks of an owner-facing coordinator lane: the owner answers it in its pane and
// nobody waits on it, so only a dialog or question open there is marked, with no warning.
func ownerFacingFlags(state string) []string {
	if state == "blocked" {
		return []string{"WAITING FOR INPUT"}
	}
	return nil
}

// LaneSituation is the engine's verdict on the lane now, for `status`: a snapshot, so an idle lane counts as past its
// grace and nothing counts as reported. Its own job, checkpoints and screen are read here. delivered: the caller's
// cursor holds this result (CallerDelivered), so a checkpoint recorded after it is the situation, as in a wait (#476).
// An advisor lane is judged as a wait of it is, idle unless a consultation's result is pending (#533).
func LaneSituation(lane, pane, state, failure, resultFile, result string, delivered bool,
	marker *jsonvalue.Object, note string, listing *ProcessListing) Verdict {
	hasFile := resultFile != ""
	since := floatOf(marker.Value("time"))
	spec, _ := marker.Value("checkpoints").(*jsonvalue.Object)
	texts := []any{}
	if spec.Len() > 0 {
		func() {
			defer recoverLane()
			items, _ := jsonvalue.List(CheckpointNews(spec).Value("texts"))
			texts = orList(items)
		}()
	}
	var job *Job
	jobRead := false
	own := func() *Job {
		if !jobRead {
			jobRead = true
			if contains(SettledStates, state) && pane != "" {
				func() {
					defer recoverLane()
					job = OwnJob(pane, since, listing)
					if job == nil {
						job = OwnMuxJob(lane, pane, since)
					}
				}()
			}
		}
		return job
	}
	look := NewObservation(state)
	look.Error, look.HasFile, look.Checkpoints, look.Owed = failure, hasFile, texts, since != 0
	look.Listening = AdviseLane(lane)
	look.Pending = look.Listening && PendingConsultation(lane, resultFile)
	if hasFile {
		look.Result, look.Delivered = result, delivered && result != ""
	}
	quiet := math.Inf(1)
	look.QuietS = &quiet
	look.Screen = func() []string { return lastN(LaneScreen(lane), ScreenTail) }
	look.Job = own
	if contains(SettledStates, state) {
		look.Failure = note
	}
	if state == "blocked" {
		look.Dialog = note
	}
	verdict := Judge(look)
	if verdict.Job == nil && contains(SettledStates, state) {
		verdict.Job = own()
	}
	return verdict
}

// recoverLane is contextlib.suppress(LaneError) for a deferred call: a panicking LaneError is dropped.
func recoverLane() {
	if recovered := recover(); recovered != nil {
		if _, ok := recovered.(*LaneError); !ok {
			panic(recovered)
		}
	}
}
