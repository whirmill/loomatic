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

// logged is one checkpoint of a lane's log.
type logged struct {
	Text string
	Kind string
	Time *float64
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
			out = append(out, logged{jsonvalue.Str(entry.Value("text")), CheckpointKind(entry.Value("kind")),
				CheckpointTime(entry.Value("time"))})
		} else {
			out = append(out, logged{strings.TrimSpace(line), Summary, nil})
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
		texts = append(texts, item.Text)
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

// CheckpointText is the texts joined for an outcome.
func CheckpointText(texts []any) string {
	var parts []string
	for _, text := range texts {
		parts = append(parts, cut(collapseSpaces(jsonvalue.Str(text)), 500))
	}
	return orDefault(cut(strings.Join(parts, " | "), 1500), "(empty)")
}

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
		"checkpoint, then re-arm.", MuxLabel(), lane, CheckpointText(texts), orDefault(found.Str("state"), "unknown"),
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
		if !isLane(err) {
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
	fmt.Fprintf(stdout, "%s recorded for lane %s in %s%s; a wait armed on the lane wakes its coordinator. Keep "+
		"working.\n", label, name, path, suffix)
	return nil
}
