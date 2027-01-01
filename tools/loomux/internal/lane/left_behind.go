package lane

// Left-behind records (#407): a lane on another machine that closes (or reroutes, which closes first) leaves its
// worktree and branch there; this machine keeps a record of them (origin, branch, machine, path, commit), so a branch
// keeps one holder across machines, `lane fetch` can still bring it back and `lane prune` lists it. A start forwarded
// there that failed and kept its worktree (its checkout intent retained or unknown) leaves one too (#679). Nothing
// here removes a worktree or a branch.

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// LeftBehindDir holds this machine's left-behind records, one JSON file each.
func LeftBehindDir() string { return filepath.Join(StateDir(), ".left-behind") }

// leftBehindPath is the record of branch in path on machine: one per machine, repository and branch, so a record of
// another machine or clone is never replaced.
func leftBehindPath(machine, origin, path, branch string) string {
	where := origin
	if where == "" {
		where = "path:" + filepath.Clean(path)
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{machine, where, branch}, "\x00")))
	return filepath.Join(LeftBehindDir(), hex.EncodeToString(sum[:])[:24]+".json")
}

// leftBehindFile is one record and its file.
type leftBehindFile struct {
	path   string
	record *jsonvalue.Object
}

// leftBehindFiles is every left-behind record here with its file, oldest first.
func leftBehindFiles() []leftBehindFile {
	found, _ := filepath.Glob(filepath.Join(globEscape(LeftBehindDir()), "*.json"))
	var out []leftBehindFile
	for _, path := range found {
		record := readJSON(path)
		if record != nil && record.Truthy("machine") && record.Truthy("branch") && record.Truthy("path") {
			out = append(out, leftBehindFile{path, record})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return floatOf(out[i].record.Value("left")) < floatOf(out[j].record.Value("left"))
	})
	return out
}

// leftNothing is whether no left-behind record here is of lane.
func leftNothing(lane string) bool {
	return !slices.ContainsFunc(leftBehindFiles(), func(file leftBehindFile) bool { return file.record.Str("lane") == lane })
}

// unreadRecord is the first file that may say where lane runs or what it left and cannot be read as such: its start
// record, its pointer or pending pointer, or, while no left-behind record is known to be its, any left-behind record. ""
// for none.
func unreadRecord(lane string) string {
	for _, kind := range []struct {
		path string
		read bool
	}{{StatePath(lane, ".lane"), StartRecord(lane).Len() > 0}, {PointerPath(lane), Pointer(lane) != nil},
		{PendingPath(lane), PendingPointer(lane) != nil}} {
		if !kind.read && lexists(kind.path) {
			return kind.path
		}
	}
	if !leftNothing(lane) {
		return ""
	}
	found, _ := filepath.Glob(filepath.Join(globEscape(LeftBehindDir()), "*.json"))
	files := leftBehindFiles()
	for _, path := range found {
		if !slices.ContainsFunc(files, func(file leftBehindFile) bool { return file.path == path }) {
			return path
		}
	}
	return ""
}

// closedHere is whether a lane of that name ran on this machine and was closed: its archive holds its start record (a
// lane on another machine leaves none here; prune removes old ones).
func closedHere(lane string) bool {
	start := filepath.Join(Meta, filepath.Base(StatePath(lane, ".lane")))
	return slices.ContainsFunc(Archived(lane), func(directory string) bool {
		record := readJSON(filepath.Join(directory, start))
		return record.Len() > 0 && !record.Truthy("machine")
	})
}

// LeftBehind is every left-behind record here, oldest first.
func LeftBehind() []*jsonvalue.Object {
	var out []*jsonvalue.Object
	for _, file := range leftBehindFiles() {
		out = append(out, file.record)
	}
	return out
}

// WriteLeftBehind writes a left-behind record (replacing the one of the same machine, repository and branch).
func WriteLeftBehind(record *jsonvalue.Object) error {
	path := leftBehindPath(record.Str("machine"), record.Str("origin"), record.Str("path"), record.Str("branch"))
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return err
	}
	return writeJSON(path, record)
}

// validOrigin is whether origin is a normalized network origin (host/owner/repo) as this machine writes one.
func validOrigin(origin string) bool { return origin != "" && shared.NormalizeRemote(origin) == origin }

// cleanPath is whether path is an absolute, clean path with no control characters: the only path a record or a
// pointer keeps of another machine.
func cleanPath(path string) bool {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false
	}
	for _, r := range path {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// originOf is what a pointer or a machine's report says of a repository's network origin: (origin, known). A known
// origin may be "" (no network origin there); an unknown one (an older pointer, an invalid report) is never taken
// for "another repository".
func originOf(info *jsonvalue.Object) (string, bool) {
	value, ok := info.Get("origin")
	if !ok {
		return "", false
	}
	if value == nil {
		return "", true
	}
	if origin, isText := value.(string); isText && validOrigin(origin) {
		return origin, true
	}
	return "", false
}

// LeaveBehind records what a lane of pointer, closed on its machine, left there: nothing for a lane without its own
// branch. reported is what that machine said of it at its close (branch, commit, origin); an older machine says
// nothing, and the record keeps the pointer's path and origin with no commit. Only a valid commit id and a
// normalized origin are taken from it; the path is always the pointer's. A record is not written over a lane of the
// same machine, branch and path started since, under another name or restarted under this one (another instance:
// pane and generation, SameIdentity); its pointer holds them, its own close writes the record. A pointer whose
// instance cannot be told (no pane, or a malformed pane, generation or start: SameIdentity fails on itself) is taken
// for the one closing (a record is written: a holder too many only refuses).
func LeaveBehind(lane string, pointer *jsonvalue.Object, reported any) error {
	_, err := leaveBehind(lane, pointer, reported, nil, nil)
	return err
}

// leaveBehind is LeaveBehind with extra fields for the record; it returns the record written (nil for none). holds (nil:
// none) is whether a pointer here holds the checkout too: read under the lock that writes the record, as every pointer
// is written under it, so none lands between the two (#695).
func leaveBehind(lane string, pointer *jsonvalue.Object, reported any, extra *jsonvalue.Object,
	holds func(row LaneRecordPair) bool) (*jsonvalue.Object, error) {
	branch, path := pointer.Str("branch"), pointer.Str("cwd")
	if branch == "" || path == "" {
		return nil, nil
	}
	info, _ := reported.(*jsonvalue.Object)
	if info != nil && info.Str("branch") != branch {
		info = nil // another branch than the pointer's: never trusted
	}
	commit := info.Str("commit")
	if !commitID.MatchString(commit) {
		commit = ""
	}
	origin, known := originOf(info)
	if info == nil || !known {
		origin, known = originOf(pointer)
	}
	record := jsonvalue.NewObject("lane", lane, "machine", pointer.Value("machine"), "backend", pointer.Value("backend"),
		"target", pointer.Value("target"), "origin", strOrNone(origin), "origin_known", known, "branch", branch, "path",
		path, "commit", strOrNone(commit), "pane_id", pointer.Value("pane_id"), "generation", pointer.Value("generation"),
		"left", jsonvalue.Round(now(), 3))
	record.Update(extra)
	expected := Expected(pointer)
	identifiable := SameIdentity(pointer, expected)
	var written *jsonvalue.Object
	err := RecordsLocked(nil, true, func() error {
		for _, row := range Pointers() {
			if holds != nil && holds(row) {
				return nil
			}
			newer := row.Lane != lane || (identifiable && !SameIdentity(row.Record, expected))
			if newer && jsonvalue.Eq(row.Record.Value("machine"), pointer.Value("machine")) &&
				row.Record.Str("branch") == branch && filepath.Clean(row.Record.Str("cwd")) == filepath.Clean(path) {
				return nil // a lane started there since holds them (#407)
			}
		}
		if err := WriteLeftBehind(record); err != nil {
			return err
		}
		written = record
		return nil
	})
	return written, err
}

// keptIntent is the checkout a forwarded start of branch says its failure kept there (its trailer's checkout_intent,
// retained or unknown: #651); nil for none (the lane runs, or nothing was left), and for another branch's.
func keptIntent(answer *Answer, branch string) *jsonvalue.Object {
	intent, _ := answer.Trailer.Value("checkout_intent").(*jsonvalue.Object)
	if state := intent.Str("state"); branch == "" || intent.Str("branch") != branch ||
		(state != intentRetained && state != intentUnknown) {
		return nil
	}
	return intent
}

// intentPlaced is whether a reported intent places its checkout: an absolute clean path, with the branch's commit and
// the repository's origin looked up there (each may be null). A target older than #679 looks up neither: not placed.
func intentPlaced(intent *jsonvalue.Object) bool {
	return cleanPath(intent.Str("path")) && intent.Has("commit") && intent.Has("origin")
}

// laterIntent is the kept checkout of a start's walk once an attempt reported next (nil: nothing): the last one, but a
// placed one is never replaced by one that names no worktree, unless that says a lane there holds it (#679).
func laterIntent(kept, next *jsonvalue.Object) *jsonvalue.Object {
	if next == nil || (kept != nil && intentPlaced(kept) && !intentPlaced(next) && !next.Truthy("held_by")) {
		return kept
	}
	return next
}

// unrecordedText is a kept intent this machine writes no record of, and what to do.
func unrecordedText(lane, label string, intent *jsonvalue.Object) string {
	why := "a lane with a pointer here works in its worktree"
	if held := intent.Str("held_by"); held != "" {
		why = "its worktree is held by " + held + " there"
	} else if !intentPlaced(intent) {
		why = "no worktree of it was found there, or that machine's lane is older"
	}
	return fmt.Sprintf("a checkout intent (%s) on %s with no left-behind record here (%s): run %s cleanup %s on %s",
		intent.Str("state"), label, why, Tool, lane, label)
}

// LeaveIntent writes the left-behind record of the checkout a failed start forwarded there kept (#679): pending is
// that start's pending pointer, intent what its target reported (keptIntent). The record written; nil when there is
// none to write: the target names no worktree (intentPlaced), or a lane with a pointer here works in it, whatever
// branch its pointer names.
func LeaveIntent(lane string, pending, intent *jsonvalue.Object) (*jsonvalue.Object, error) {
	if !intentPlaced(intent) {
		return nil, nil
	}
	pointer := jsonvalue.NewObject("machine", pending.Value("machine"), "backend", pending.Value("backend"), "target",
		pending.Value("target"), "branch", pending.Value("branch"), "cwd", intent.Value("path"))
	if pending.Truthy("origin") { // a placed start's, for a target whose origin is none this takes
		pointer.Set("origin", pending.Value("origin"))
	}
	extra := jsonvalue.NewObject("intent_state", intent.Value("state"))
	if id := intent.Str("start_id"); intentID.MatchString(id) {
		extra.Set("intent", id)
	}
	return leaveBehind(lane, pointer, intent, extra, func(row LaneRecordPair) bool {
		cwd := row.Record.Str("cwd")
		_, inside := relativeTo(cwd, intent.Str("path"))
		return inside && cwd != "" && row.Lane != lane && jsonvalue.Eq(row.Record.Value("machine"), pending.Value("machine"))
	})
}

// leftByStart is the left-behind record of the checkout the start of pending kept there (LeaveIntent); nil for none. When
// pending notes its intent, only that intent's record is: an older start of the lane may have left one of the same branch
// there (#695).
func leftByStart(lane string, pending *jsonvalue.Object) *jsonvalue.Object {
	intent, _ := pending.Value("checkout_intent").(*jsonvalue.Object)
	id := intent.Str("start_id")
	for _, record := range LeftBehind() {
		if intentID.MatchString(id) && record.Str("intent") != id {
			continue
		}
		if record.Str("lane") == lane && record.Truthy("intent_state") && record.Str("branch") == pending.Str("branch") &&
			jsonvalue.Eq(record.Value("machine"), pending.Value("machine")) {
			return record
		}
	}
	return nil
}

// Supersede drops the left-behind records of branch in path on machine: a lane of that machine runs there again (its
// pointer holds them now; its close writes a new record).
func Supersede(machine, branch, path string) {
	if branch == "" || path == "" {
		return
	}
	RecordsLocked(nil, true, func() error {
		for _, file := range leftBehindFiles() {
			record := file.record
			if jsonvalue.Eq(record.Value("machine"), machine) && record.Str("branch") == branch &&
				filepath.Clean(record.Str("path")) == filepath.Clean(path) {
				os.Remove(file.path)
			}
		}
		return nil
	})
}

// leftBehindOf is what this machine reports of a lane it closes for its coordinator: the worktree and branch it leaves
// here (path, branch, commit, origin); nil for a lane without its own branch.
func leftBehindOf(record *jsonvalue.Object) *jsonvalue.Object {
	branch, path := record.Str("branch"), record.Str("cwd")
	if branch == "" || path == "" {
		return nil
	}
	return jsonvalue.NewObject("path", path, "branch", branch, "commit", strOrNone(commitOf(path, "refs/heads/"+branch)),
		"origin", strOrNone(shared.NormalizeRemote(GitOrigin(path))))
}

// reportLeftBehind adds what a lane closed here for a forwarded command leaves here (leftBehindOf) to the command's
// trailer (left_behind), for its coordinator's record (#407): a close, and a wait or send --close-on-done.
func reportLeftBehind(lane string, snapshot *jsonvalue.Object) {
	if Forwarded == nil || ForwardResult == nil {
		return
	}
	left := leftBehindOf(snapshot)
	if left == nil {
		return
	}
	reported, _ := ForwardResult.Value("left_behind").(*jsonvalue.Object)
	if reported == nil {
		reported = jsonvalue.NewObject()
		ForwardResult.Set("left_behind", reported)
	}
	reported.Set(lane, left)
}

// leftBehindText is one record as a line.
func leftBehindText(record *jsonvalue.Object) string {
	commit := "an unknown commit"
	if record.Truthy("commit") {
		commit = cut(record.Str("commit"), 12)
	}
	origin := "origin unknown"
	if theirs, known := recordOrigin(record); theirs != "" {
		origin = "origin " + theirs
	} else if known {
		origin = "no network origin"
	}
	kept := ""
	if state := record.Str("intent_state"); state != "" { // no lane closed there: a failed start kept it (#679)
		kept = fmt.Sprintf(" by a start that failed (checkout intent %s, %s)", orDefault(record.Str("intent"), "?"), state)
	}
	return fmt.Sprintf("%s: %s at %s on %s in %s (%s), left %s%s", record.Str("lane"), record.Str("branch"), commit,
		record.Str("machine"), record.Str("path"), origin,
		time.Unix(0, int64(floatOf(record.Value("left"))*1e9)).Format("2006-01-02 15:04"), kept)
}

// recordOrigin is a left-behind record's origin: (origin, known). A record written before its origin was known to be
// known (no origin_known) is unknown unless it names one.
func recordOrigin(record *jsonvalue.Object) (string, bool) {
	origin, known := originOf(record)
	if origin == "" && !record.Truthy("origin_known") {
		return "", false
	}
	return origin, known
}

// Holder kinds: what holds a branch on a machine (#407).
const (
	holderRecord  = "record"  // a left-behind record: a closed lane's worktree and branch there
	holderLane    = "lane"    // a lane running there (a pointer here), or here
	holderPending = "pending" // a start forwarded there, not confirmed yet (its pending pointer)
	holderFlight  = "flight"  // a start in flight from here
)

// holder is one holder of branch as a forwarded start carries it: its kind, lane, machine, path and origin (origin
// null and origin_known false when this machine cannot tell its repository).
func holder(kind, lane string, machine any, branch, path, origin string, known bool) *jsonvalue.Object {
	return jsonvalue.NewObject("kind", kind, "lane", lane, "machine", machine, "branch", branch, "path", path,
		"origin", strOrNone(origin), "origin_known", known)
}

// localOrigin is this machine's repository at path: its normalized network origin, known (a path here).
func localOrigin(path string) (string, bool) { return shared.NormalizeRemote(GitOrigin(path)), true }

// recordedOrigin is the normalized origin an entry records (a placed start's flight or pending pointer), known; none
// recorded (an explicit --machine start's), null or malformed is unknown: it may be any repository (fail closed).
func recordedOrigin(entry *jsonvalue.Object) (string, bool) {
	if origin, valid := originOf(entry); valid && origin != "" {
		return origin, true
	}
	return "", false
}

// flightOrigin is the repository of a start in flight here: the normalized origin its entry records (a placement's
// reservation), else its absolute checkout's origin, else unknown; never the origin of whatever directory this
// process is in (a relative cwd is unknown).
func flightOrigin(entry *jsonvalue.Object) (string, bool) {
	if origin, known := recordedOrigin(entry); known {
		return origin, true
	}
	if cwd := entry.Str("cwd"); cwd != "" && filepath.IsAbs(cwd) {
		return localOrigin(cwd)
	}
	return "", false
}

// branchHolders is every holder of branch this machine knows of, but lane's own start: its left-behind records, the
// lanes it runs on other machines (pointers), its unconfirmed starts there (pending pointers), its starts in flight
// and its own lanes with that branch. Each start's reservation (its flight entry, then its pending pointer, then its
// pointer, then its record) is written before the start reads them, so of two starts of one branch at least the later
// one sees the other (#407).
func branchHolders(branch, lane string) []*jsonvalue.Object {
	var out []*jsonvalue.Object
	if branch == "" {
		return out
	}
	self := ThisMachine()
	for _, record := range LeftBehind() {
		if record.Str("branch") == branch {
			origin, known := recordOrigin(record)
			found := record.Copy()
			found.Set("kind", holderRecord).Set("origin", strOrNone(origin)).Set("origin_known", known)
			out = append(out, found)
		}
	}
	for _, row := range Pointers() {
		if row.Lane != lane && row.Record.Str("branch") == branch {
			origin, known := originOf(row.Record)
			out = append(out, holder(holderLane, row.Lane, row.Record.Value("machine"), branch, row.Record.Str("cwd"),
				origin, known))
		}
	}
	for _, row := range PendingPointers() {
		if row.Lane != lane && row.Record.Str("branch") == branch {
			origin, known := recordedOrigin(row.Record) // a placed start's; an explicit --machine one's is unknown
			out = append(out, holder(holderPending, row.Lane, row.Record.Value("machine"), branch,
				row.Record.Str("cwd"), origin, known))
		}
	}
	for _, row := range FlightEntries(false) {
		if row.Lane == lane || row.Entry.Str("branch") != branch {
			continue
		}
		if row.Entry.Truthy("machine") {
			origin, known := recordedOrigin(row.Entry) // a placed start's; an explicit --machine one's is unknown
			out = append(out, holder(holderFlight, row.Lane, row.Entry.Value("machine"), branch, row.Entry.Str("cwd"),
				origin, known))
		} else {
			origin, known := flightOrigin(row.Entry)
			out = append(out, holder(holderFlight, row.Lane, self, branch, row.Entry.Str("cwd"), origin, known))
		}
	}
	for _, row := range LaneRecords(".lane") {
		if row.Lane != lane && !row.Record.Truthy("machine") && row.Record.Str("branch") == branch &&
			row.Record.Truthy("cwd") {
			origin, known := localOrigin(row.Record.Str("cwd"))
			out = append(out, holder(holderLane, row.Lane, self, branch, row.Record.Str("cwd"), origin, known))
		}
	}
	return out
}

// holderText is how a refusal names a holder.
func holderText(found *jsonvalue.Object) string {
	machine, lane := jsonvalue.Str(found.Value("machine")), found.Str("lane")
	switch found.Str("kind") {
	case holderRecord:
		return fmt.Sprintf("is left on %s by lane %s (%s)", machine, lane, leftBehindText(found))
	case holderPending:
		return fmt.Sprintf("is held on %s by the unconfirmed start of %s (its pending pointer; %s status resolves it)",
			machine, lane, Tool)
	case holderFlight:
		return fmt.Sprintf("is held on %s by the start of %s in flight", machine, lane)
	}
	return fmt.Sprintf("is held on %s by lane %s (in %s)", machine, lane, found.Str("path"))
}

// LeftBehindHolder refuses a start of branch in the repository at cwd when another machine holds the same branch of
// the same repository (its network origin): a left-behind record, a lane running there, a start there not confirmed
// or in flight. One holder per branch across machines (#407); a holder whose repository this machine cannot tell
// (origin unknown) refuses too. Here, what this machine knows (branchHolders, lane's own start excluded); on a
// forwarded start's target, the holders its coordinator sent (envelope start.holders), of every machine but this one
// as the coordinator names it. A repository with no network origin cannot be named on another machine: no refusal.
func LeftBehindHolder(lane, cwd, branch string, envelope *Envelope) error {
	if branch == "" {
		return nil
	}
	var holders []*jsonvalue.Object
	self := ThisMachine()
	if envelope != nil {
		items, _ := jsonvalue.List(envelope.Start.Value("holders"))
		for _, item := range items {
			if found, ok := item.(*jsonvalue.Object); ok {
				holders = append(holders, found)
			}
		}
		self = envelope.Caller.Str("target")
	} else {
		holders = branchHolders(branch, lane)
	}
	if len(holders) == 0 {
		return nil
	}
	origin := shared.NormalizeRemote(GitOrigin(cwd))
	if origin == "" {
		return nil // no network origin: a holder cannot name this repository on another machine
	}
	for _, found := range holders {
		if found.Str("branch") != branch || jsonvalue.Eq(found.Value("machine"), self) {
			continue
		}
		theirs, valid := originOf(found)
		known := valid && found.Truthy("origin_known")
		if known && theirs != origin {
			continue
		}
		machine := jsonvalue.Str(found.Value("machine"))
		unknown := ""
		if !known {
			unknown = " (its repository's origin is unknown there, so it may be this one)"
		}
		then := fmt.Sprintf("start it there (--machine %s)", machine)
		if envelope != nil {
			then = fmt.Sprintf("start it on %s (--machine %s)", machine, machine)
		}
		if found.Str("kind") == holderRecord {
			then += fmt.Sprintf("; %s fetch %s copies its commits here, the record keeps holding the branch", Tool,
				found.Str("lane"))
		}
		return Fail("--wt-branch %s of %s %s%s: one holder per branch across machines; %s; nothing was created",
			branch, origin, holderText(found), unknown, then)
	}
	return nil
}

// leftBehindFor is the holders a forwarded start of branch carries to its target (LeftBehindHolder there).
func leftBehindFor(branch, lane string) []any {
	out := []any{}
	for _, found := range branchHolders(branch, lane) {
		out = append(out, found)
	}
	return out
}
