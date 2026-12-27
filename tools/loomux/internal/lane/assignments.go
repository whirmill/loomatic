package lane

// The assignment record store: what a target was last sent to do, and each caller's cursor (assignments.py).

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

const (
	RecordV        = 1
	RecordName     = "assignment.json"
	Meta           = ".meta"
	Reserved       = "reserved"
	Panes          = ".pane"
	CursorPrefix   = "cursor-"
	DefaultCaller  = "default"
	ServerHashLen  = 12
	WaitPrefix     = "wait-"
	WatchPrefix    = "watch-"
	callerPattern  = "[A-Za-z0-9][A-Za-z0-9:_.-]{0,127}"
	recordFieldSet = "v target provider server pane instance send_id result_path sent submitted at_send checkpoints " +
		"announced delivered failure updated"
)

var callerName = regexp.MustCompile(`^` + callerPattern + `$`)

var recordFields = map[string]bool{}

var retiredFields = map[string]bool{"prior_result": true}

func init() {
	for _, field := range regexp.MustCompile(`\S+`).FindAllString(recordFieldSet, -1) {
		recordFields[field] = true
	}
}

// Identifies is what the store asks of a provider: its name, server and pane instances.
type Identifies interface {
	Name() string
	ServerID() (string, error)
	PaneInstance(pane string) (string, error) // "" once the pane is gone
}

// Instance is one pane for its whole life.
type Instance struct {
	Provider, Server, Pane, Instance string
}

// Matches is whether record was written for this pane (same provider, server and instance).
func (i Instance) Matches(record *jsonvalue.Object) bool {
	return jsonvalue.Eq(record.Value("provider"), i.Provider) && jsonvalue.Eq(record.Value("server"), i.Server) &&
		jsonvalue.Eq(record.Value("instance"), i.Instance)
}

// InstanceOf is the pane holding the ID pane now (nil once it is gone); the provider's error when it cannot tell.
func InstanceOf(p Identifies, pane string) (*Instance, error) {
	instance, err := p.PaneInstance(pane)
	if err != nil {
		return nil, err
	}
	if instance == "" {
		return nil, nil
	}
	server, err := p.ServerID()
	if err != nil {
		return nil, err
	}
	return &Instance{p.Name(), server, pane, instance}, nil
}

// LaneMeta is a lane's metadata directory: <state>/<lane>/.meta.
func LaneMeta(lane string) (string, error) {
	if !LaneName.MatchString(lane) {
		return "", Fail("%s is no lane name", jsonvalue.Quote(lane))
	}
	return filepath.Join(LaneDir(lane), Meta), nil
}

// ReservedDir is where a lane's allocated result file names are reserved.
func ReservedDir(lane string) (string, error) {
	meta, err := LaneMeta(lane)
	if err != nil {
		return "", err
	}
	return filepath.Join(meta, Reserved), nil
}

// PaneMeta is a bare pane's metadata directory: <state>/.pane/<provider>-<server hash>-<pane>.
func PaneMeta(where Instance) string {
	sum := sha256.Sum256([]byte(where.Server))
	return filepath.Join(StateDir(), Panes, fmt.Sprintf("%s-%s-%s", safeName(where.Provider),
		hex.EncodeToString(sum[:])[:ServerHashLen], safeName(where.Pane)))
}

// ReadAssignment is the record in directory as written (nil: none, unreadable, or not this version's).
func ReadAssignment(directory string) *jsonvalue.Object {
	record := readJSON(filepath.Join(directory, RecordName))
	if record == nil {
		return nil
	}
	if !jsonvalue.Eq(record.Value("v"), RecordV) {
		return nil
	}
	return record
}

// Stale is whether record belongs to another pane than where.
func Stale(record *jsonvalue.Object, where Instance) bool { return !where.Matches(record) }

// CurrentAssignment is the record in directory when it is where's; nil when there is none or it is stale.
func CurrentAssignment(directory string, where Instance) *jsonvalue.Object {
	record := ReadAssignment(directory)
	if record != nil && !Stale(record, where) {
		return record
	}
	return nil
}

// now is time.time().
func now() float64 { return float64(time.Now().UnixNano()) / 1e9 }

// WriteAssignment writes record (its known fields only, stamped with the version and the time) atomically, private.
func WriteAssignment(directory string, record *jsonvalue.Object) (*jsonvalue.Object, error) {
	var unknown []string
	for _, key := range record.Keys() {
		if !recordFields[key] && !retiredFields[key] {
			unknown = append(unknown, key)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return nil, fmt.Errorf("unknown assignment record fields: [%s]", jsonvalue.JoinRepr(unknown))
	}
	data := jsonvalue.NewObject()
	for _, key := range record.Keys() {
		if !retiredFields[key] {
			data.Set(key, record.Value(key))
		}
	}
	data.Set("v", RecordV).Set("updated", now())
	if err := os.MkdirAll(directory, 0o777); err != nil {
		return nil, err
	}
	if err := shared.WritePrivate(filepath.Join(directory, RecordName), []byte(jsonvalue.Dump(jsonvalue.SortKeys(data))),
		true); err != nil {
		return nil, err
	}
	return data, nil
}

func keyed(where Instance) *jsonvalue.Object {
	return jsonvalue.NewObject("provider", where.Provider, "server", where.Server, "pane", where.Pane,
		"instance", where.Instance)
}

// merge is {**a, **b}.
func merge(objects ...*jsonvalue.Object) *jsonvalue.Object {
	out := jsonvalue.NewObject()
	for _, object := range objects {
		if object != nil {
			out.Update(object)
		}
	}
	return out
}

// blank is a record with no assignment yet.
func blank(where Instance, target string) *jsonvalue.Object {
	if target == "" {
		target = where.Pane
	}
	return merge(jsonvalue.NewObject("target", target), keyed(where), jsonvalue.NewObject("send_id", nil,
		"result_path", nil, "sent", nil, "submitted", nil, "at_send", nil, "checkpoints", nil, "announced", nil,
		"delivered", nil, "failure", nil))
}

// UpdateAssignment reads, changes and writes where's record under the lock; a stale or missing one starts empty.
func UpdateAssignment(directory string, where Instance, change func(*jsonvalue.Object), target string) (*jsonvalue.Object,
	error) {
	var written *jsonvalue.Object
	timeout := lockTimeout()
	err := RecordsLocked(&timeout, true, func() error {
		record := CurrentAssignment(directory, where)
		if record == nil {
			record = blank(where, target)
		}
		change(record)
		var err error
		written, err = WriteAssignment(directory, merge(record, keyed(where)))
		return err
	})
	return written, err
}

// tokenHex is secrets.token_hex(n).
func tokenHex(n int) string {
	buffer := make([]byte, n)
	rand.Read(buffer)
	return hex.EncodeToString(buffer)
}

// NewSendID is a send's ID: the time it was made and a random tail.
func NewSendID() string { return time.Now().UTC().Format("20060102T150405") + "-" + tokenHex(6) }

// Rotate is a new assignment for target: a new send_id and result path, every cursor dropped.
func Rotate(directory string, where Instance, target string, resultPath any, sendID string) (*jsonvalue.Object, error) {
	var written *jsonvalue.Object
	timeout := lockTimeout()
	err := RecordsLocked(&timeout, true, func() error {
		if sendID == "" {
			sendID = NewSendID()
		}
		record := merge(blank(where, target), jsonvalue.NewObject("send_id", sendID, "result_path", resultPath))
		DropCursors(directory, "")
		var err error
		written, err = WriteAssignment(directory, record)
		return err
	})
	return written, err
}

// Begin is a send's snapshot, written before its submission: (the current record before it, or nil; the snapshot).
func Begin(directory string, where Instance, target string, rotating bool, resultPath any,
	checkpoints *jsonvalue.Object, sent *float64) (*jsonvalue.Object, *jsonvalue.Object, error) {
	var prior, written *jsonvalue.Object
	timeout := lockTimeout()
	err := RecordsLocked(&timeout, true, func() error {
		prior = CurrentAssignment(directory, where)
		var record *jsonvalue.Object
		if rotating || prior == nil {
			record = merge(blank(where, target), jsonvalue.NewObject("send_id", NewSendID(), "result_path", resultPath))
		} else {
			record = merge(prior, keyed(where))
		}
		var digest any
		if path, ok := record.Value("result_path").(string); ok && path != "" {
			if found := Digest(path); found != "" {
				digest = found
			}
		}
		when := now()
		if sent != nil {
			when = *sent
		}
		var spec any
		if checkpoints.Len() > 0 {
			spec = checkpoints.Copy()
		}
		record.Set("sent", when).Set("submitted", nil).Set("failure", nil).Set("checkpoints", spec).
			Set("at_send", jsonvalue.NewObject("send_id", record.Value("send_id"), "digest", digest))
		var err error
		written, err = WriteAssignment(directory, record)
		return err
	})
	return prior, written, err
}

// AtSendDigest is the result file's digest as the record's last send found it; "" for none.
func AtSendDigest(record *jsonvalue.Object) string {
	at := record.Object("at_send")
	if at == nil || !jsonvalue.Eq(at.Value("send_id"), record.Value("send_id")) {
		return ""
	}
	found, _ := at.Value("digest").(string)
	return found
}

// Ours is whether record is still snapshot.
func Ours(record, snapshot *jsonvalue.Object) bool {
	return record != nil && jsonvalue.Eq(record.Value("send_id"), snapshot.Value("send_id")) &&
		jsonvalue.Eq(record.Value("sent"), snapshot.Value("sent"))
}

// SubmittedRecord notes the submission of snapshot's prompt: the record written; nil when a later send replaced it.
func SubmittedRecord(directory string, where Instance, snapshot *jsonvalue.Object, shown any, rotated bool) (
	*jsonvalue.Object, error) {
	var written *jsonvalue.Object
	timeout := lockTimeout()
	err := RecordsLocked(&timeout, true, func() error {
		record := CurrentAssignment(directory, where)
		if record != nil && Ours(record, snapshot) {
			var err error
			written, err = WriteAssignment(directory, merge(record, jsonvalue.NewObject("submitted", shown)))
			if err != nil {
				return err
			}
		}
		if rotated && (record != nil || ReadAssignment(directory) == nil) {
			source := record
			if source == nil {
				source = snapshot
			}
			keep, _ := source.Value("send_id").(string)
			DropCursors(directory, keep)
		}
		return nil
	})
	return written, err
}

// RestoreAssignment puts the record back as it was before snapshot (prior nil: removed); whether it did.
func RestoreAssignment(directory string, where Instance, prior, snapshot *jsonvalue.Object) (bool, error) {
	done := false
	timeout := lockTimeout()
	err := RecordsLocked(&timeout, true, func() error {
		if !Ours(CurrentAssignment(directory, where), snapshot) {
			return nil
		}
		done = true
		if prior == nil {
			if err := os.Remove(filepath.Join(directory, RecordName)); err != nil && !os.IsNotExist(err) {
				return err
			}
			return nil
		}
		_, err := WriteAssignment(directory, prior)
		return err
	})
	return done, err
}

// CallerName is assignments.caller: who reads a target's outcomes (env nil: the process's; asName nil: no --as).
func CallerName(env shared.Env, asName *string) (string, error) {
	if env == nil && asName == nil {
		if err := codexOwn.unknown(); err != nil {
			return "", err
		}
	}
	rex, herdr := env.Get("REX_BLOCK"), env.Get("HERDR_PANE_ID")
	terminal := rex
	if env.Get("HERDR_ENV") == "1" && herdr != "" {
		terminal = herdr
	} else if terminal == "" {
		terminal = herdr
	}
	found := terminal
	if found == "" {
		found = DefaultCaller
		if asName != nil {
			found = *asName
		}
	}
	if !callerName.MatchString(found) {
		return "", Fail("caller %s must match %s", jsonvalue.Quote(found), callerPattern)
	}
	return found, nil
}

// CursorPath is who's cursor file in directory.
func CursorPath(directory, who string) (string, error) {
	if !callerName.MatchString(who) {
		return "", Fail("caller %s must match %s", jsonvalue.Quote(who), callerPattern)
	}
	return filepath.Join(directory, CursorPrefix+who), nil
}

// ReadCursor is who's cursor for the send sendID; {} when it has none, or one for another send.
func ReadCursor(directory, who string, sendID any) (*jsonvalue.Object, error) {
	path, err := CursorPath(directory, who)
	if err != nil {
		return nil, err
	}
	data := readJSON(path)
	if data != nil && sendID != nil && jsonvalue.Eq(data.Value("send_id"), sendID) {
		return data, nil
	}
	return jsonvalue.NewObject(), nil
}

// WriteCursor sets who's cursor for the send sendID to fields (atomic, private): what it wrote.
func WriteCursor(directory, who string, sendID any, fields *jsonvalue.Object) (*jsonvalue.Object, error) {
	data := merge(fields, jsonvalue.NewObject("caller", who, "send_id", sendID, "updated", now()))
	if err := os.MkdirAll(directory, 0o777); err != nil {
		return nil, err
	}
	path, err := CursorPath(directory, who)
	if err != nil {
		return nil, err
	}
	return data, shared.WritePrivate(path, []byte(jsonvalue.Dump(jsonvalue.SortKeys(data))), true)
}

// DropCursors removes every caller's cursor in directory (but those for the send keep, when not ""): how many.
func DropCursors(directory, keep string) int {
	found, _ := filepath.Glob(filepath.Join(globEscape(directory), CursorPrefix+"*"))
	dropped := 0
	for _, path := range found {
		if keep != "" && jsonvalue.Eq(jsonvalue.Get(readJSON(path), "send_id"), keep) {
			continue
		}
		if removeCursor(path) == nil {
			dropped++
		}
	}
	return dropped
}

// removeCursor is os.Remove (a seam: the Python test patches Path.unlink).
var removeCursor = os.Remove

// globEscape quotes glob metacharacters of a directory.
func globEscape(path string) string {
	return regexp.MustCompile(`([*?\[\\])`).ReplaceAllString(path, `\$1`)
}

// Deliver applies change (delivered, failure) to where's record when it still holds the send sendID (and sent).
func Deliver(directory string, where Instance, sendID string, change *jsonvalue.Object, sent any) (*jsonvalue.Object,
	error) {
	for _, key := range change.Keys() {
		if key != "delivered" && key != "failure" {
			return nil, fmt.Errorf("a delivery changes only delivered and failure, not [%s]",
				jsonvalue.JoinRepr(change.Keys()))
		}
	}
	var written *jsonvalue.Object
	timeout := lockTimeout()
	err := RecordsLocked(&timeout, true, func() error {
		record := CurrentAssignment(directory, where)
		if record == nil || !jsonvalue.Eq(record.Value("send_id"), sendID) ||
			(sent != nil && !jsonvalue.Eq(record.Value("sent"), sent)) {
			return nil
		}
		var err error
		written, err = WriteAssignment(directory, merge(record, change))
		return err
	})
	return written, err
}

// Announce claims the notice of the result digest of the send sendID: the record written, else nil.
func Announce(directory string, where Instance, sendID, digest string, sent any) (*jsonvalue.Object, error) {
	var written *jsonvalue.Object
	timeout := lockTimeout()
	err := RecordsLocked(&timeout, true, func() error {
		record := CurrentAssignment(directory, where)
		if record == nil || !jsonvalue.Eq(record.Value("send_id"), sendID) ||
			(sent != nil && !jsonvalue.Eq(record.Value("sent"), sent)) {
			return nil
		}
		if jsonvalue.Eq(record.Value("announced"), digest) || jsonvalue.Eq(record.Value("delivered"), digest) {
			return nil
		}
		var err error
		written, err = WriteAssignment(directory, merge(record, jsonvalue.NewObject("announced", digest)))
		return err
	})
	return written, err
}

// WaitMarker is where who's armed wait on this target keeps its pid.
func WaitMarker(directory, who string) (string, error) {
	if !callerName.MatchString(who) {
		return "", Fail("caller %s must match %s", jsonvalue.Quote(who), callerPattern)
	}
	return filepath.Join(directory, WaitPrefix+who+".pid"), nil
}

// WaitMarkers is every caller's wait marker in directory (prefix WatchPrefix: watch markers), sorted.
func WaitMarkers(directory, prefix string) []string {
	found, _ := filepath.Glob(filepath.Join(globEscape(directory), prefix+"*.pid"))
	slices.Sort(found)
	return found
}

// WatchMarker is where who's armed watch keeps its pid for a lane it watches.
func WatchMarker(directory, who string) (string, error) {
	if !callerName.MatchString(who) {
		return "", Fail("caller %s must match %s", jsonvalue.Quote(who), callerPattern)
	}
	return filepath.Join(directory, WatchPrefix+who+".pid"), nil
}
