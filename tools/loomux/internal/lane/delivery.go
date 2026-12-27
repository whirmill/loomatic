package lane

// What a wait or watch reads of a target's assignment record, and what it writes once its caller has the outcome
// (delivery.py).

import (
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// FinalKinds are the outcomes that are a lane's last outcome for `lane reroute`.
var FinalKinds = map[string]bool{"result": true, "failed": true, "settled": true, "quiet": true, "blocked": true,
	"gone": true}

// Delivers is what gives the caller the current result.
var Delivers = map[string]bool{"result": true, "read": true}

// View is one target's assignment as one caller sees it.
type View struct {
	Target    string
	Who       string
	Directory string    // "" for no record kept
	Where     *Instance // nil for no record kept
	Record    *jsonvalue.Object
	Cursor    *jsonvalue.Object
	Error     string // why the provider could not tell the target's pane instance
}

// Assigned is whether the target has a record to judge by.
func (v *View) Assigned() bool { return v.Record != nil }

// SendID is the record's send_id (nil for none).
func (v *View) SendID() any { return v.Record.Value("send_id") }

func (v *View) sendIDText() string { return textOf(v.SendID()) }

// Sent is the record's sent (0 for none).
func (v *View) Sent() float64 { return floatOf(v.Record.Value("sent")) }

// ResultPath is the current assignment's result path ("" for none).
func (v *View) ResultPath() string {
	if !v.Assigned() {
		return ""
	}
	return textOf(v.Record.Value("result_path"))
}

// CurrentCursor is whether the caller's cursor was written for the record's last send.
func (v *View) CurrentCursor() bool {
	return v.Who != DefaultCaller && v.Cursor.Len() > 0 && jsonvalue.Eq(v.Cursor.Value("sent"), v.RecordSent())
}

// RecordSent is the record's sent as a float (nil when it keeps none).
func (v *View) RecordSent() any {
	sent := v.Record.Value("sent")
	if number, ok := jsonvalue.Float(sent); ok {
		return number
	}
	return nil
}

// Marker is what the engine judges by, in the send marker's shape.
func (v *View) Marker() *jsonvalue.Object {
	if !v.Assigned() {
		return jsonvalue.NewObject("time", 0.0)
	}
	record, cursor := v.Record, v.Cursor
	current := v.CurrentCursor()
	marker := jsonvalue.NewObject("time", v.Sent(), "send", record.Value("send_id"), "submitted",
		record.Value("submitted"), "assigned", true)
	var spec any
	if current {
		spec = cursor.Value("checkpoints")
	}
	if _, ok := spec.(*jsonvalue.Object); !ok {
		spec = record.Value("checkpoints")
	}
	if object, ok := spec.(*jsonvalue.Object); ok {
		marker.Set("checkpoints", object)
	}
	if current {
		reported := []any{}
		items, _ := jsonvalue.List(cursor.Value("reported"))
		for _, kind := range items {
			if text, ok := kind.(string); ok {
				reported = append(reported, text)
			}
		}
		marker.Set("reported", reported)
		if kind, ok := cursor.Value("kind").(string); ok {
			marker.Set("last", jsonvalue.NewObject("kind", kind))
		}
	}
	var answered any
	if current {
		answered = cursor.Value("answered")
	} else {
		answered = cursor.Value("result")
		if !jsonvalue.Truthy(answered) {
			answered = cursor.Value("answered")
		}
	}
	if text, ok := answered.(string); ok && text != "" {
		marker.Set("answered", text)
	}
	if at := AtSendDigest(record); at != "" {
		marker.Set("at_send", at)
	}
	if result, ok := cursor.Value("result").(string); current && ok {
		marker.Set("delivered", jsonvalue.NewObject("sha256", result, "line", cursor.Value("line"), "state",
			cursor.Value("state")))
	}
	return marker
}

// DeliveredElsewhere is whether this result was delivered before, though this caller's cursor does not hold it.
func (v *View) DeliveredElsewhere(sha string) bool {
	return sha != "" && jsonvalue.Eq(v.Record.Value("delivered"), sha) &&
		!(v.CurrentCursor() && jsonvalue.Eq(v.Cursor.Value("result"), sha))
}

// PidPath is where this caller's armed wait on the target keeps its pid: wait-<caller>.pid in the record's
// directory; for a lane of another machine, in its directory here (#444: two callers' waits on it never replace each
// other); the legacy `.pid` for a target without a record kept, and in a forwarded command (its own overlay).
func (v *View) PidPath() (string, error) {
	if Forwarded != nil {
		return StatePath(v.Target, ".pid"), nil
	}
	if v.Directory == "" {
		if Pointer(v.Target) != nil {
			meta, err := LaneMeta(v.Target)
			if err != nil {
				return "", err
			}
			return WaitMarker(meta, v.Who)
		}
		return StatePath(v.Target, ".pid"), nil
	}
	return WaitMarker(v.Directory, v.Who)
}

// ForwardedHere is whether this process runs a command another machine forwarded here.
func ForwardedHere() bool { return Forwarded != nil && !Forwarded.Local }

// ShippedCursor is who's cursor of target for the send sendID, as the forwarded command's envelope carries it.
func ShippedCursor(target, who string, sendID any) *jsonvalue.Object {
	if Forwarded == nil || sendID == nil {
		return jsonvalue.NewObject()
	}
	entry, ok := Forwarded.Cursors.Value(target).(*jsonvalue.Object)
	if !ok || !jsonvalue.Eq(entry.Value("who"), who) {
		return jsonvalue.NewObject()
	}
	data, ok := entry.Value("cursor").(*jsonvalue.Object)
	if ok && jsonvalue.Eq(data.Value("send_id"), sendID) {
		return data.Copy()
	}
	return jsonvalue.NewObject()
}

// ShippedCaller is the caller a command forwarded here ships its cursors for (cursorOf: one per lane it names, every
// one who's): "" outside one, without cursors, for cursors of several callers or a name no cursor can have. A
// forwarded status, which takes no --as, judges as that caller (#495).
func ShippedCaller() string {
	if !ForwardedHere() || Forwarded.Cursors == nil {
		return ""
	}
	who := ""
	for _, lane := range Forwarded.Cursors.Keys() {
		entry, ok := Forwarded.Cursors.Value(lane).(*jsonvalue.Object)
		if !ok {
			return ""
		}
		name, ok := entry.Value("who").(string)
		if !ok || !callerName.MatchString(name) || who != "" && name != who {
			return ""
		}
		who = name
	}
	return who
}

// CallerEnv is the environment assignments.caller reads ({} for a command forwarded here, nil for the process's).
func CallerEnv() shared.Env {
	if ForwardedHere() {
		return shared.Env{}
	}
	return nil
}

// DeliveryCaller is this process's caller name; "default" for one it cannot keep.
func DeliveryCaller(asName *string) string {
	who, err := CallerName(CallerEnv(), asName)
	if err != nil {
		return DefaultCaller
	}
	return who
}

// ViewOf is target's assignment as who sees it now (ask false: never asks the provider).
func ViewOf(target, who string, start *jsonvalue.Object, ask bool) *View {
	if start == nil && LaneName.MatchString(target) {
		start = StartRecord(target)
	}
	if !ask && !(start.Len() > 0 && start.Truthy("server") && start.Truthy("instance")) {
		return &View{Target: target, Who: who, Cursor: jsonvalue.NewObject()}
	}
	var directory string
	var where *Instance
	var err error
	backend := ""
	if start.Len() > 0 {
		backend = RecordBackend(start)
	}
	err = using(backend, func() error {
		var failure error
		directory, where, failure = SendTarget(target, start)
		return failure
	})
	if err != nil {
		return &View{Target: target, Who: who, Cursor: jsonvalue.NewObject(), Error: errText(err)}
	}
	if where == nil {
		return &View{Target: target, Who: who, Cursor: jsonvalue.NewObject()}
	}
	return Reread(&View{Target: target, Who: who, Directory: directory, Where: where, Cursor: jsonvalue.NewObject()})
}

// Reread is the same target's record and the caller's cursor read again.
func Reread(found *View) *View {
	if found.Directory == "" || found.Where == nil {
		return found
	}
	record := CurrentAssignment(found.Directory, *found.Where)
	cursor := jsonvalue.NewObject()
	if record != nil && found.Who != DefaultCaller {
		if ForwardedHere() {
			cursor = ShippedCursor(found.Target, found.Who, record.Value("send_id"))
		} else if read, err := ReadCursor(found.Directory, found.Who, record.Value("send_id")); err == nil {
			cursor = read
		}
	}
	return &View{Target: found.Target, Who: found.Who, Directory: found.Directory, Where: found.Where, Record: record,
		Cursor: cursor}
}

// SendKey is what tells one send in a record from another, and its submission's answer from none yet: its send_id,
// sent and submitted ("" without a record). A delivery or a notice leaves it as it is.
func SendKey(record *jsonvalue.Object) string {
	if record == nil {
		return ""
	}
	return jsonvalue.Dump(jsonvalue.NewObject("send_id", record.Value("send_id"), "sent", record.Value("sent"),
		"submitted", record.Value("submitted")))
}

// RecordChange is whether the view's record holds another send (SendKey) than the one it was read with, checked on
// its file's stat first (nothing is read while it stays the same): a send --no-wait, or a failed one's restore, while
// a wait judges it (#444). Never for a view without a record kept.
func RecordChange(view *View) func() bool {
	if view.Directory == "" || view.Where == nil {
		return func() bool { return false }
	}
	path, key, where := filepath.Join(view.Directory, RecordName), SendKey(view.Record), *view.Where
	var seen fileStat // none: the first check reads the record
	return func() bool {
		now := statOf(path)
		if seen != nil && now != nil && *now == *seen {
			return false
		}
		seen = now
		return SendKey(CurrentAssignment(view.Directory, where)) != key
	}
}

// SentSince is whether the view's lane record holds another send (SendKey) now than the one it was read with: a send
// while a wait or watch settled on that one (#444). Never for a view without a record kept, nor once the record is
// gone (a lane closed on done).
func SentSince(view *View) bool {
	if view == nil || view.Directory == "" || view.Where == nil {
		return false
	}
	now := CurrentAssignment(view.Directory, *view.Where)
	return now != nil && SendKey(now) != SendKey(view.Record)
}

// ResumeHold is a reloaded send's resume guard (Tracker.Hold, #444): none once its submission was confirmed; while
// its submission has no answer yet (between Begin and Submit) until it could still be answered and then resume;
// after an unconfirmed one, ResumeMS from now, as a wait's own resume guard.
func ResumeHold(marker *jsonvalue.Object, now time.Time) *time.Time {
	if !marker.Truthy("assigned") || SubmissionConfirmed(marker) {
		return nil
	}
	until := now.Add(time.Duration(ResumeMS) * time.Millisecond)
	if marker.Value("submitted") == nil {
		sent := floatOf(marker.Value("time"))
		answered := time.Unix(0, int64(sent*1e9)).Add(time.Duration(SubmitMS+ResumeMS) * time.Millisecond)
		if answered.After(until) {
			until = answered
		}
	}
	return &until
}

// SentTime is when the target was last sent to (0 without a record; no provider call).
func SentTime(target string, start *jsonvalue.Object) float64 {
	return ViewOf(target, DefaultCaller, start, false).Sent()
}

// RecordFile is the file a lane's record lives in ("" for none).
func RecordFile(target string) string {
	if !LaneName.MatchString(target) {
		return ""
	}
	meta, _ := LaneMeta(target)
	return filepath.Join(meta, RecordName)
}

// staged is one outcome a wait or watch is about to give its caller.
type staged struct {
	View   *View
	Kind   string
	Fields *jsonvalue.Object
}

// Stage keeps what this outcome delivers until it was printed (Commit).
func Stage(found *View, kind string, fields *jsonvalue.Object) {
	if found.Assigned() || AdviseLane(found.Target) { // an advisor lane's told cursor needs no send (#470)
		Delivery = append(Delivery, &staged{found, kind, fields})
	}
}

// Commit writes the staged outcomes once printed (delivered) or not (announced: only a result's `announced`).
func Commit(delivered, announced bool) {
	all := Delivery
	Delivery = nil
	var items []*staged // an advisor lane's unassigned outcome moves only its told cursor (#470)
	for _, item := range all {
		if item.View.Assigned() {
			items = append(items, item)
		}
	}
	if !delivered {
		if announced && Forwarded == nil {
			for _, item := range items {
				announceStaged(item)
			}
		}
		return
	}
	if Forwarded != nil {
		if ForwardedHere() {
			for _, item := range items {
				writeRecord(item)
			}
		}
		if ForwardResult != nil { // an advisor lane's told cursor moves where its caller takes the rows (Pending.Take)
			rows := []any{}
			for _, item := range all {
				if item.View.Assigned() || adviseLog(item) != nil {
					rows = append(rows, exported(item))
				}
			}
			ForwardResult.Set("deliveries", rows)
		}
		return
	}
	for _, item := range all {
		tellAdvisorOf(item) // printed to its caller here
	}
	for _, item := range items {
		writeStaged(item)
	}
}

// DeliveryRead is `lane result` printing this complete result, with the checkpoints counts it printed (nil for none):
// whether the record took it.
func DeliveryRead(found *View, sha, line, file string, checkpoints *jsonvalue.Object) bool {
	if !found.Assigned() {
		return false
	}
	fields := jsonvalue.NewObject("sha256", sha, "line", line, "file", file, "via", "result")
	if writeRecord(&staged{found, "read", fields}) {
		cursor := jsonvalue.NewObject("sha256", sha, "line", line)
		if checkpoints != nil {
			cursor.Set("checkpoints", checkpoints)
		}
		advance(found, cursorFields("read", cursor))
		return true
	}
	return false
}

// written are the staged fields write reads; a child sends only these.
var written = []string{"sha256", "line", "state", "checkpoints", "reported", "quota", "via", "file", "kinds"}

func exported(item *staged) *jsonvalue.Object {
	found := item.View
	fields := jsonvalue.NewObject()
	for _, key := range written {
		if value := item.Fields.Value(key); value != nil {
			fields.Set(key, value)
		}
	}
	if reported := fields.Value("reported"); reported != nil {
		fields.Set("reported", sortedStrings(reported))
	}
	var where any
	if found.Where != nil {
		where = jsonvalue.NewObject("provider", found.Where.Provider, "server", found.Where.Server, "pane",
			found.Where.Pane, "instance", found.Where.Instance)
	}
	row := jsonvalue.NewObject("target", found.Target, "who", found.Who, "send_id", found.SendID(), "sent",
		found.RecordSent(), "where", where, "kind", item.Kind, "fields", fields)
	if log := adviseLog(item); log != nil {
		row.Set("told", *log)
	}
	return row
}

// sortedStrings is sorted(str(kind) for kind in value).
func sortedStrings(value any) []any {
	var texts []string
	switch v := value.(type) {
	case map[string]bool:
		for key := range v {
			texts = append(texts, key)
		}
	default:
		items, _ := jsonvalue.List(value)
		for _, item := range items {
			texts = append(texts, jsonvalue.Str(item))
		}
	}
	sort.Strings(texts)
	out := []any{}
	for _, text := range texts {
		out = append(out, text)
	}
	return out
}

// Apply writes the outcomes a watch's local child delivered, once this process printed them.
func Apply(rows any, announced bool) {
	items, _ := jsonvalue.List(rows)
	for _, item := range items {
		func() {
			defer func() { recover() }() // a malformed row: TypeError, KeyError
			row := item.(*jsonvalue.Object)
			if told, ok := jsonvalue.Int(row.Value("told")); ok && !announced { // taken: its caller has it (#470)
				TellAdvisor(jsonvalue.Str(row.Value("target")), jsonvalue.Str(row.Value("who")), int(told))
			}
			if row.Value("send_id") == nil {
				return // an advisor lane's outcome with no send: its told cursor only
			}
			w := row.Value("where").(*jsonvalue.Object)
			where := &Instance{w.Value("provider").(string), w.Value("server").(string), w.Value("pane").(string),
				w.Value("instance").(string)}
			target, who := jsonvalue.Str(row.Value("target")), jsonvalue.Str(row.Value("who"))
			var directory string
			if LaneName.MatchString(target) && StartRecord(target).Len() > 0 {
				var err error
				if directory, err = LaneMeta(target); err != nil {
					return
				}
			} else {
				directory = PaneMeta(*where)
			}
			if !row.Has("send_id") || !row.Has("sent") {
				return
			}
			record := jsonvalue.NewObject("send_id", jsonvalue.Str(row.Value("send_id")), "sent", row.Value("sent"))
			fields, ok := row.Value("fields").(*jsonvalue.Object)
			if !ok {
				fields = jsonvalue.NewObject()
			}
			kept := jsonvalue.NewObject()
			for _, key := range written {
				if fields.Has(key) {
					kept.Set(key, fields.Value(key))
				}
			}
			callerOf, err := CallerName(shared.Env{}, &who)
			if err != nil {
				return
			}
			found := &View{Target: target, Who: callerOf, Directory: directory, Where: where, Record: record,
				Cursor: jsonvalue.NewObject()}
			entry := &staged{found, jsonvalue.Str(row.Value("kind")), kept}
			if announced {
				announceStaged(entry)
			} else {
				writeStaged(entry)
			}
		}()
	}
}

func writeStaged(item *staged) {
	if writeRecord(item) {
		advance(item.View, cursorFields(item.Kind, item.Fields))
	}
}

// cursorFields is what a delivered outcome of kind sets in its caller's cursor.
func cursorFields(kind string, fields *jsonvalue.Object) *jsonvalue.Object {
	cursor := jsonvalue.NewObject("kind", kind)
	sha := fields.Value("sha256")
	if Delivers[kind] && jsonvalue.Truthy(sha) {
		cursor.Set("result", sha).Set("line", fields.Value("line"))
		if kind == "result" {
			cursor.Set("state", fields.Value("state"))
		}
	}
	if checkpoints, ok := fields.Value("checkpoints").(*jsonvalue.Object); ok {
		cursor.Set("checkpoints", checkpoints)
	}
	if reported := fields.Value("reported"); reported != nil {
		cursor.Set("reported", sortedStrings(reported))
	}
	return cursor
}

// writeRecord is a delivered outcome's change to the target's record here and its usage-log row.
func writeRecord(item *staged) bool {
	found, kind, fields := item.View, item.Kind, item.Fields
	if found.Directory == "" || found.Where == nil || found.SendID() == nil {
		return false
	}
	change := jsonvalue.NewObject()
	sha := fields.Value("sha256")
	if Delivers[kind] && jsonvalue.Truthy(sha) {
		change.Set("delivered", sha)
	}
	if kind == "failed" {
		change.Set("failure", jsonvalue.NewObject("line", fields.Value("line"), "quota", fields.Value("quota"),
			"via", fields.Value("via"), "at", now()))
	} else if FinalKinds[kind] {
		change.Set("failure", nil)
	}
	if change.Len() > 0 {
		if _, err := Deliver(found.Directory, *found.Where, found.sendIDText(), change, found.RecordSent()); err != nil {
			return false
		}
	}
	var latency any
	if file, ok := fields.Value("file").(string); Delivers[kind] && ok {
		if info, err := os.Stat(file); err == nil {
			latency = jsonvalue.Round(max(0, now()-float64(info.ModTime().UnixNano())/1e9), 3)
		}
	}
	kinds, _ := jsonvalue.List(fields.Value("kinds"))
	var harness, checkpointKind, resultSHA any
	if LaneName.MatchString(found.Target) {
		harness = StartRecord(found.Target).Value("kind")
	}
	if kind == "checkpoint" && len(kinds) > 0 {
		checkpointKind = jsonvalue.Str(kinds[0])
	}
	if Delivers[kind] {
		resultSHA = sha
	}
	UsageRecord("deliver", "target", found.Target, "send_id", found.SendID(), "caller", found.Who, "outcome", kind,
		"backend", found.Where.Provider, "kind", harness, "checkpoint_kind", checkpointKind, "result_sha256",
		resultSHA, "latency_s", latency)
	return true
}

func announceStaged(item *staged) {
	found, sha := item.View, item.Fields.Value("sha256")
	if item.Kind != "result" || !jsonvalue.Truthy(sha) || found.Directory == "" || found.Where == nil ||
		found.SendID() == nil {
		return
	}
	record, err := Announce(found.Directory, *found.Where, found.sendIDText(), jsonvalue.Str(sha), found.RecordSent())
	if err != nil || record == nil {
		return
	}
	var harness any
	if LaneName.MatchString(found.Target) {
		harness = StartRecord(found.Target).Value("kind")
	}
	UsageRecord("announce", "target", found.Target, "send_id", found.SendID(), "caller", found.Who, "outcome",
		"result", "backend", found.Where.Provider, "kind", harness, "result_sha256", sha)
}

// assignmentPart is what a cursor of an earlier send keeps across an addendum: the result it was given.
func assignmentPart(kept *jsonvalue.Object) *jsonvalue.Object {
	answered := kept.Value("result")
	if !jsonvalue.Truthy(answered) {
		answered = kept.Value("answered")
	}
	if text, ok := answered.(string); ok && text != "" {
		return jsonvalue.NewObject("answered", text)
	}
	return jsonvalue.NewObject()
}

// mergedCursor is a cursor's fields after a delivery: the checkpoint counts never move back.
func mergedCursor(kept, fields *jsonvalue.Object) *jsonvalue.Object {
	out := merge(kept, fields)
	old, okOld := kept.Value("checkpoints").(*jsonvalue.Object)
	fresh, okNew := fields.Value("checkpoints").(*jsonvalue.Object)
	if okOld && okNew {
		joined := merge(old, fresh)
		for _, key := range old.Keys() {
			a, aInt := jsonvalue.Int(old.Value(key))
			b, bInt := jsonvalue.Int(fresh.Value(key))
			_, aBool := old.Value(key).(bool)
			_, bBool := fresh.Value(key).(bool)
			if aInt && bInt && !aBool && !bBool {
				joined.Set(key, max(a, b))
			}
		}
		out.Set("checkpoints", joined)
	}
	return out
}

// withoutMeta is a cursor without its caller, send_id and updated.
func withoutMeta(held *jsonvalue.Object) *jsonvalue.Object {
	kept := jsonvalue.NewObject()
	for _, key := range held.Keys() {
		if key != "caller" && key != "send_id" && key != "updated" {
			kept.Set(key, held.Value(key))
		}
	}
	return kept
}

// advance is the caller's cursor after a delivery; whether it wrote.
func advance(found *View, fields *jsonvalue.Object) bool {
	if found.Directory == "" || found.Where == nil || found.SendID() == nil || found.Who == DefaultCaller {
		return false
	}
	sent := found.RecordSent()
	wrote := false
	timeout := lockTimeout()
	RecordsLocked(&timeout, true, func() error {
		record := CurrentAssignment(found.Directory, *found.Where)
		if record == nil || !jsonvalue.Eq(record.Value("send_id"), found.SendID()) || !jsonvalue.Eq(record.Value("sent"), sent) {
			return nil
		}
		held, err := ReadCursor(found.Directory, found.Who, found.SendID())
		if err != nil {
			return err
		}
		kept := withoutMeta(held)
		if !jsonvalue.Eq(kept.Value("sent"), sent) {
			kept = assignmentPart(kept)
		}
		if _, err := WriteCursor(found.Directory, found.Who, found.SendID(),
			merge(mergedCursor(kept, fields), jsonvalue.NewObject("sent", sent))); err != nil {
			return err
		}
		wrote = true
		return nil
	})
	return wrote
}

// KeepCursors writes who's cursors of a forwarded command's delivered outcomes here: how many.
func KeepCursors(rows any, who string, lanes []string) int {
	items, _ := jsonvalue.List(rows)
	for _, item := range items { // an advisor lane's told cursor, kept here with its pointer (#470)
		if row, ok := item.(*jsonvalue.Object); ok && contains(lanes, jsonvalue.Str(row.Value("target"))) &&
			jsonvalue.Eq(row.Value("who"), who) {
			if told, ok := jsonvalue.Int(row.Value("told")); ok {
				TellAdvisor(jsonvalue.Str(row.Value("target")), who, int(told))
			}
		}
	}
	if who == DefaultCaller {
		return 0
	}
	count := 0
	for _, item := range items {
		row, ok := item.(*jsonvalue.Object)
		if !ok {
			continue
		}
		target := jsonvalue.Str(row.Value("target"))
		if !contains(lanes, target) || !jsonvalue.Eq(row.Value("who"), who) {
			continue
		}
		directory, err := LaneMeta(target)
		if err != nil {
			continue
		}
		timeout := lockTimeout()
		RecordsLocked(&timeout, true, func() error {
			path, err := CursorPath(directory, who)
			if err != nil {
				return err
			}
			moved := movedCursor(readJSON(path), row)
			if moved == nil {
				return nil
			}
			if _, err := WriteCursor(directory, who, moved.Str("send_id"), withoutMeta(moved)); err != nil {
				return err
			}
			count++
			return nil
		})
	}
	return count
}

// movedCursor is the cursor held (nil for none) after a forwarded command's delivered outcome (its trailer's or stream's
// row), its send_id with it; nil for a malformed row or one of an earlier send than held's.
func movedCursor(held, row *jsonvalue.Object) *jsonvalue.Object {
	sendID, ok := row.Value("send_id").(string)
	sent := row.Value("sent")
	_, sentIsBool := sent.(bool)
	_, sentIsNumber := jsonvalue.Float(sent)
	if !ok || sendID == "" || !sentIsNumber || sentIsBool || !row.Has("fields") || !row.Has("kind") {
		return nil
	}
	fields, ok := row.Value("fields").(*jsonvalue.Object)
	if !ok {
		fields = jsonvalue.NewObject()
	}
	kept := jsonvalue.NewObject()
	for _, key := range written {
		if fields.Has(key) {
			kept.Set(key, fields.Value(key))
		}
	}
	if held == nil {
		held = jsonvalue.NewObject()
	}
	if previous, ok := jsonvalue.Float(held.Value("sent")); ok {
		if _, isBool := held.Value("sent").(bool); !isBool && previous > floatOf(sent) {
			return nil
		}
	}
	keptHeld := withoutMeta(held)
	if !jsonvalue.Eq(held.Value("send_id"), sendID) {
		keptHeld = jsonvalue.NewObject()
	} else if !jsonvalue.Eq(keptHeld.Value("sent"), sent) {
		keptHeld = assignmentPart(keptHeld)
	}
	return merge(mergedCursor(keptHeld, cursorFields(jsonvalue.Str(row.Value("kind")), kept)),
		jsonvalue.NewObject("sent", sent, "send_id", sendID))
}

// DropStaleCursors drops every caller's cursor of a lane on another machine, kept here (an addendum's keeps the
// result it was given).
func DropStaleCursors(lane, sendID string) {
	directory, err := LaneMeta(lane)
	if err != nil {
		return
	}
	timeout := lockTimeout()
	RecordsLocked(&timeout, true, func() error {
		type keep struct {
			who    string
			fields *jsonvalue.Object
		}
		var kept []keep
		if sendID != "" {
			found, _ := filepath.Glob(filepath.Join(globEscape(directory), CursorPrefix+"*"))
			sort.Strings(found)
			for _, path := range found {
				held := readJSON(path)
				if held != nil && jsonvalue.Eq(held.Value("send_id"), sendID) {
					if who, ok := held.Value("caller").(string); ok {
						kept = append(kept, keep{who, assignmentPart(held)})
					}
				}
			}
		}
		DropCursors(directory, "")
		for _, entry := range kept {
			if entry.fields.Len() > 0 {
				WriteCursor(directory, entry.who, sendID, entry.fields)
			}
		}
		return nil
	})
}

// DropKeptCursors drops every caller's cursor of a lane on another machine, kept here: its pointer is gone. An
// advisor lane's told cursors go too (#470): a new lane of that name must not inherit their count.
func DropKeptCursors(lane string) {
	directory, err := LaneMeta(lane)
	if err != nil {
		return
	}
	timeout := lockTimeout()
	RecordsLocked(&timeout, true, func() error {
		DropCursors(directory, "")
		for _, prefix := range []string{ToldPrefix, HeardPrefix} { // and what a listener told of it (#552)
			found, _ := filepath.Glob(filepath.Join(globEscape(directory), prefix+"*"))
			for _, path := range found {
				os.Remove(path)
			}
		}
		if os.Remove(directory) == nil {
			os.Remove(filepath.Dir(directory))
		}
		return nil
	})
}
