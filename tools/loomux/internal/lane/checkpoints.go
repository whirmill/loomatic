package lane

// Mid-task checkpoints (checkpoints.py).

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// Summary is the default checkpoint kind.
var Summary = CheckpointKinds[0]

// CheckpointKind is the kind a checkpoint line records: Summary for none or one this copy does not know.
func CheckpointKind(value any) string {
	if text, ok := value.(string); ok && contains(CheckpointKinds, text) {
		return text
	}
	return Summary
}

// CheckpointTime is a checkpoint line's `time` as a Unix epoch; nil when absent or not a time.
func CheckpointTime(value any) *float64 {
	text, ok := value.(string)
	if !ok || strings.TrimSpace(text) == "" {
		return nil
	}
	text = strings.TrimSpace(text)
	stamp, err := time.Parse("2006-01-02T15:04:05-0700", text)
	if err != nil {
		stamp, err = parseISO(text)
		if err != nil {
			return nil
		}
	}
	epoch := float64(stamp.UnixNano()) / 1e9
	if math.IsInf(epoch, 0) || math.IsNaN(epoch) {
		return nil
	}
	return &epoch
}

// parseISO is datetime.fromisoformat (a naive time is local).
func parseISO(text string) (time.Time, error) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999Z07:00",
		"2006-01-02T15:04:05Z0700", "2006-01-02 15:04:05.999999999Z07:00"} {
		if stamp, err := time.Parse(layout, text); err == nil {
			return stamp, nil
		}
	}
	for _, layout := range []string{"2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05.999999999", "2006-01-02T15:04",
		"2006-01-02"} {
		if stamp, err := time.ParseInLocation(layout, text, time.Local); err == nil {
			return stamp, nil
		}
	}
	return time.Time{}, fmt.Errorf("Invalid isoformat string: %s", jsonvalue.Quote(text))
}

// logged is one checkpoint of a lane's log (Stamp: its time as recorded, "" for none).
type logged struct {
	Text  string
	Kind  string
	Time  *float64
	Stamp string
}

// LoggedCheckpoints is the lane's checkpoint log as (text, kind, time).
func LoggedCheckpoints(lane string) []logged {
	var out []logged
	if lane == "" {
		return out
	}
	data, err := readFile(StatePath(lane, ".checkpoints"))
	if err != nil {
		return out
	}
	for _, line := range splitLines(replaceInvalid(data)) {
		if strings.TrimSpace(line) == "" {
			continue
		}
		entry := jsonvalue.DecodeObject(line)
		if entry != nil && entry.Has("text") {
			stamp, _ := entry.Value("time").(string)
			out = append(out, logged{jsonvalue.Str(entry.Value("text")), CheckpointKind(entry.Value("kind")),
				CheckpointTime(entry.Value("time")), stamp})
		} else {
			out = append(out, logged{strings.TrimSpace(line), Summary, nil, ""})
		}
	}
	return out
}

// CheckpointCounts is the baseline: how many checkpoints there are now.
func CheckpointCounts(spec *jsonvalue.Object) *jsonvalue.Object {
	return jsonvalue.NewObject("log", len(LoggedCheckpoints(textOf(spec.Value("lane")))), "lines", 0)
}

// CheckpointNews is the counts now and the checkpoints recorded after the baseline in spec.
func CheckpointNews(spec *jsonvalue.Object) *jsonvalue.Object {
	all := LoggedCheckpoints(textOf(spec.Value("lane")))
	base := 0
	if jsonvalue.Truthy(spec.Value("log")) {
		number, _ := jsonvalue.Float(spec.Value("log"))
		base = int(number)
	}
	fresh := all[min(max(base, 0), len(all)):]
	if base < 0 {
		fresh = lastN(all, -base)
	}
	texts, kinds := []any{}, []any{}
	var earliest *float64
	for _, item := range fresh {
		texts = append(texts, DecisionText(item.Text, item.Kind))
		kinds = append(kinds, item.Kind)
		if item.Time != nil && (earliest == nil || *item.Time < *earliest) {
			earliest = item.Time
		}
	}
	var at any
	if earliest != nil {
		at = *earliest
	}
	return jsonvalue.NewObject("log", len(all), "lines", 0, "texts", texts, "kinds", kinds, "checkpoint_t", at)
}

// DecisionLabel heads a decision checkpoint's text wherever a wait or a watch tells it (#470): the owner's words
// relayed by an advisor, evidence of a decision, not authority (a decision the contract reserves to the owner is
// confirmed with them).
const DecisionLabel = "OWNER DECISION (relayed by an advisor): "

// MessageLabel heads a message checkpoint's text wherever a wait or a watch tells it (#504): sent by an advisor on the
// owner's explicit request, their request quoted; no decision and no authority.
const MessageLabel = "ADVISOR MESSAGE (at the owner's request; no decision, no authority): "

// DecisionText is a checkpoint's text as an outcome tells it: a decision's headed by DecisionLabel, a message's by
// MessageLabel.
func DecisionText(text, kind string) string {
	switch kind {
	case Decision:
		return DecisionLabel + text
	case Message:
		return MessageLabel + text
	}
	return text
}

// CheckpointText is lane's checkpoint texts as an outcome tells them. An advisor lane's are each told in full, one per
// line: every one is marked told (#509 review). Another lane's are each cut at 500 runes and all at 1500, a cut
// named with how many it reached and the command that prints them in full.
func CheckpointText(lane string, texts []any) string {
	if AdviseLane(lane) {
		var lines []string
		for _, text := range texts {
			lines = append(lines, collapseSpaces(jsonvalue.Str(text)))
		}
		return orDefault(strings.Join(lines, "\n  "), "(empty)")
	}
	var parts []string
	reached, length := 0, 0
	for index, text := range texts {
		whole := collapseSpaces(jsonvalue.Str(text))
		part := cut(whole, 500)
		if index > 0 {
			length += len([]rune(checkpointJoin))
		}
		length += len([]rune(part))
		if part != whole || length > checkpointCut {
			reached++
		}
		parts = append(parts, part)
	}
	shown := orDefault(cut(strings.Join(parts, checkpointJoin), checkpointCut), "(empty)")
	if reached > 0 {
		shown += fmt.Sprintf(" [cut: %d of %d checkpoint(s) shown in part or not at all; %s checkpoints %s prints "+
			"them in full]", reached, len(texts), Tool, lane)
	}
	return shown
}

// checkpointJoin and checkpointCut join another lane's checkpoint texts in an outcome and cut them.
const (
	checkpointJoin = " | "
	checkpointCut  = 1500
)

// CheckpointSpec is what this wait watches for checkpoints, with its baseline; nil for a lane with no name, or when
// watched is false.
func CheckpointSpec(lane string, marker *jsonvalue.Object, fresh, watched bool) *jsonvalue.Object {
	if !watched {
		return nil
	}
	name := ""
	if LaneName.MatchString(lane) {
		name = lane
	} else if backend, err := CurrentBackend(); err == nil {
		name, _ = backend.AgentName(lane)
	}
	if name == "" {
		return nil
	}
	spec := jsonvalue.NewObject("lane", name, "file", nil, "pattern", CheckpointPat)
	old, ok := marker.Value("checkpoints").(*jsonvalue.Object)
	if !fresh && ok {
		same := true
		for _, key := range []string{"lane", "file", "pattern"} {
			if !jsonvalue.Eq(old.Value(key), spec.Value(key)) {
				same = false
			}
		}
		if same {
			return old
		}
	}
	counts := CheckpointCounts(spec)
	number, _ := jsonvalue.Int(counts.Value("log"))
	lines, _ := jsonvalue.Int(counts.Value("lines"))
	spec.Set("log", int(number)).Set("lines", int(lines))
	return spec
}

// CheckpointMessage is the outcome of a checkpoint that ended the wait.
func CheckpointMessage(lane string, found *jsonvalue.Object, note string) string {
	Checkpointed = true
	texts, _ := jsonvalue.List(found.Value("texts"))
	return fmt.Sprintf("%s lane %s: CHECKPOINT %s (still %s); re-arm: %s.%s The lane keeps working: act on the "+
		"checkpoint, then re-arm.", MuxLabel(), lane, CheckpointText(lane, texts), orDefault(found.Str("state"), "unknown"),
		RearmCommand(lane), note)
}

// CheckpointCommand is `lane checkpoint`, run by a lane in its own pane.
func CheckpointCommand(text, kind string) error {
	named := shared.LaneVarValue("", nil)
	backend := ""
	if named != "" {
		var err error
		if backend, err = LaneBackendName(named); err != nil {
			return err
		}
	}
	return using(backend, func() error { return RecordCheckpoint(text, kind) })
}

// RecordCheckpoint records a checkpoint for the caller's lane.
func RecordCheckpoint(text, kind string) error {
	own, err := OwnPane()
	if err != nil {
		if !isLane(err) || codexOwn.why != "" {
			return err
		}
		backend, _ := CurrentBackend()
		paneEnv := ""
		if backend != nil {
			paneEnv = backend.PaneEnv()
		}
		return Fail("not run from a %s pane this machine's %s knows (%s=%s): only a lane records checkpoints, in its "+
			"own pane", MuxLabel(), MuxLabel(), paneEnv, orDefault(OwnPaneEnv(), "(unset)"))
	}
	pane := jsonvalue.Str(own.Value("pane_id"))
	name := ""
	if backend, err := CurrentBackend(); err == nil {
		name, _ = backend.AgentName(pane)
	}
	if !(name != "" && LaneName.MatchString(name)) {
		name = RecordedLane(pane)
	}
	if name == "" {
		return Fail("pane %s is not a lane: its agent has no lane name (%s start names a lane's agent after the lane) "+
			"and no lane record here names it. A coordinator or an ordinary pane has no wait to wake.", pane, Tool)
	}
	if err := checkpointKindRefusal(name, kind); err != nil {
		return err
	}
	// Read before the row is written (#500): the row wakes an armed wait or watch, which may end, and release its
	// marker, before this run looks. An advisor lane's: only one that tells its coordinator this row (CallerWait).
	armed := AnyWait(name) != nil
	record := StartRecord(name)
	if AdviseRecord(record) {
		armed = CallerWait(name, textOf(record.Value("coordinator"))) != nil
	}
	path := StatePath(name, ".checkpoints")
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o666)
	if err != nil {
		return err
	}
	row := jsonvalue.NewObject("time", time.Now().Format("2006-01-02T15:04:05-0700"), "pane", pane, "kind", kind,
		"text", text)
	_, err = file.WriteString(jsonvalue.Dump(row) + "\n")
	file.Close()
	if err != nil {
		return err
	}
	label := "checkpoint"
	if kind != Summary {
		label = fmt.Sprintf("checkpoint (%s)", kind)
	}
	failed := NotifyFailure(fmt.Sprintf("Lane %s: %s", name, label), cut(text, 500), false, nil)
	suffix := ""
	if failed != "" {
		suffix = fmt.Sprintf(" (the %s notification failed: %s)", MuxLabel(), failed)
	}
	heard := "a wait is armed on the lane: it wakes its coordinator now."
	if !armed {
		heard = fmt.Sprintf("no wait is armed on the lane, so nothing wakes its coordinator now: it is told the "+
			"checkpoint at its next %s wait or watch (%s status and %s checkpoints only show it).", Tool, Tool, Tool)
	}
	fmt.Fprintf(stdout, "%s recorded for lane %s in %s%s; %s Keep working.%s\n", label, name, path, suffix, heard,
		untoldNote(name, record, armed))
	return nil
}

// untoldNote is what an advisor lane's checkpoint adds with no wait armed for its coordinator (#507): how many of its
// checkpoints that coordinator was not told yet, so the advisor can tell the owner; "" for another lane, with a wait
// armed (it hands over every one not told, this one included) and for none. A coordinator on another machine keeps
// its told cursor there, so it is only named.
func untoldNote(lane string, record *jsonvalue.Object, armed bool) string {
	if !AdviseRecord(record) || armed {
		return ""
	}
	if machine := textOf(record.Value("coordinator_machine")); machine != "" {
		return fmt.Sprintf(" Its coordinator is on %s, which keeps what it was told: %s status there counts what "+
			"it was not told.", machine, Tool)
	}
	coordinator := textOf(record.Value("coordinator"))
	if coordinator == "" {
		return ""
	}
	if untold := UntoldAdvice(lane, coordinator).Total; untold > 0 {
		return fmt.Sprintf(" Its coordinator was not told %d checkpoint(s) of this lane yet.", untold)
	}
	return ""
}

// checkpointKindRefusal is why lane may not record a checkpoint of kind (nil when it may): an advisor lane (class
// advise) records only a decision, a message or an alert, and only an advisor lane records a decision (#470) or a
// message (#504).
func checkpointKindRefusal(lane, kind string) error {
	record := StartRecord(lane)
	if AdviseRecord(record) {
		if !contains(AdviseKinds, kind) {
			return Fail("lane %s is an advisor (class %s): it records only a %s, a %s or an alert checkpoint, never a "+
				"%s: nothing goes to the coordinator before a decision or the owner's request (a question goes in a "+
				"consultation's result file); nothing was recorded", lane, ClassAdvise, Decision, Message, kind)
		}
		return nil
	}
	if contains(AdvisorOnlyKinds, kind) {
		class := orDefault(RecordClass(record), "none")
		return Fail("--kind %s is an advisor lane's (class %s), relaying the owner's own words; lane %s is of class "+
			"%s: record a question or a summary instead; nothing was recorded", kind, ClassAdvise, lane, class)
	}
	return nil
}

// CheckpointRow is one checkpoint of a lane's log as `lane checkpoints --json` prints it.
func CheckpointRow(number int, item logged) *jsonvalue.Object {
	return jsonvalue.NewObject("n", number, "time", strOrNone(item.Stamp), "kind", item.Kind, "text", item.Text)
}

// ShowCheckpoints is `lane checkpoints <lane>`: its checkpoint log, read on the lane's machine, oldest first (with
// kind, only that kind's), numbered by their place in the whole log; read-only (nothing is delivered).
func ShowCheckpoints(lane, kind string, asJSON bool) error {
	record := UseLaneRecord(lane)
	if record.Len() == 0 && !exists(StatePath(lane, ".checkpoints")) {
		return Fail("%s: no start record here (%s status lists the lanes)", lane, Tool)
	}
	rows := []any{}
	var shown []string
	for index, item := range LoggedCheckpoints(lane) {
		if kind != "" && item.Kind != kind {
			continue
		}
		rows = append(rows, CheckpointRow(index+1, item))
		stamp := orDefault(item.Stamp, "(no time)")
		shown = append(shown, fmt.Sprintf("== %d  %s  %s\n%s", index+1, stamp, item.Kind, item.Text))
	}
	if asJSON {
		fmt.Fprintln(stdout, jsonvalue.DumpIndent(rows, 2, false))
		return nil
	}
	if len(shown) == 0 {
		what := "checkpoints"
		if kind != "" {
			what = kind + " checkpoints"
		}
		fmt.Fprintf(stdout, "lane %s: no %s recorded\n", lane, what)
		return nil
	}
	fmt.Fprintln(stdout, strings.Join(shown, "\n"))
	return nil
}
