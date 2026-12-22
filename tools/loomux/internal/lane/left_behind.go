package lane

// Left-behind records (#407): a lane on another machine that closes (or reroutes, which closes first) leaves its
// worktree and branch there; this machine keeps a record of them (origin, branch, machine, path, commit), so a branch
// keeps one holder across machines, `lane fetch` can still bring it back and `lane prune` lists it. Nothing here
// removes a worktree or a branch.

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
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

// LeaveBehind records what a lane of pointer, closed on its machine, left there: nothing for a lane without its own
// branch. reported is what that machine said of it at its close (path, branch, commit, origin); an older machine says
// nothing, and the record keeps the pointer's path with no commit.
func LeaveBehind(lane string, pointer *jsonvalue.Object, reported any) error {
	branch := pointer.Str("branch")
	if branch == "" || !pointer.Truthy("cwd") {
		return nil
	}
	info, _ := reported.(*jsonvalue.Object)
	if info.Truthy("branch") && info.Str("branch") != branch {
		info = nil // another branch than the pointer's: never trusted
	}
	path := orDefault(info.Str("path"), pointer.Str("cwd"))
	record := jsonvalue.NewObject("lane", lane, "machine", pointer.Value("machine"), "backend", pointer.Value("backend"),
		"target", pointer.Value("target"), "origin", strOrNone(info.Str("origin")), "branch", branch, "path", path,
		"commit", strOrNone(info.Str("commit")), "pane_id", pointer.Value("pane_id"), "generation",
		pointer.Value("generation"), "left", jsonvalue.Round(now(), 3))
	return WriteLeftBehind(record)
}

// Supersede drops the left-behind records of branch in path on machine: a lane of that machine runs there again (its
// pointer holds them now; its close writes a new record).
func Supersede(machine, branch, path string) {
	if branch == "" || path == "" {
		return
	}
	for _, file := range leftBehindFiles() {
		record := file.record
		if jsonvalue.Eq(record.Value("machine"), machine) && record.Str("branch") == branch &&
			filepath.Clean(record.Str("path")) == filepath.Clean(path) {
			os.Remove(file.path)
		}
	}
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

// leftBehindText is one record as a line.
func leftBehindText(record *jsonvalue.Object) string {
	commit := "an unknown commit"
	if record.Truthy("commit") {
		commit = cut(record.Str("commit"), 12)
	}
	origin := "no network origin"
	if record.Truthy("origin") {
		origin = "origin " + record.Str("origin")
	}
	return fmt.Sprintf("%s: %s at %s on %s in %s (%s), left %s", record.Str("lane"), record.Str("branch"), commit,
		record.Str("machine"), record.Str("path"), origin, time.Unix(0, int64(floatOf(record.Value("left"))*1e9)).Format("2006-01-02 15:04"))
}

// LeftBehindHolder refuses a start of branch in the repository at cwd when a left-behind record of the same
// repository (its network origin) holds that branch on another machine: one holder per branch across machines. Here,
// this machine's records; on a forwarded start's target, the records its coordinator sent (envelope), of every
// machine but this one as the coordinator names it.
func LeftBehindHolder(cwd, branch string, envelope *Envelope) error {
	if branch == "" {
		return nil
	}
	var records []*jsonvalue.Object
	self := ThisMachine()
	if envelope != nil {
		items, _ := jsonvalue.List(envelope.Start.Value("left_behind"))
		for _, item := range items {
			if record, ok := item.(*jsonvalue.Object); ok {
				records = append(records, record)
			}
		}
		self = envelope.Caller.Str("target")
	} else {
		records = LeftBehind()
	}
	if len(records) == 0 {
		return nil
	}
	origin := shared.NormalizeRemote(GitOrigin(cwd))
	if origin == "" {
		return nil // no network origin: a record cannot name this repository on another machine
	}
	for _, record := range records {
		if record.Str("branch") != branch || record.Str("origin") != origin || jsonvalue.Eq(record.Value("machine"), self) {
			continue
		}
		then := fmt.Sprintf("start it there (--machine %s)", record.Str("machine"))
		if envelope != nil {
			then = fmt.Sprintf("start it on %s (--machine %s)", record.Str("machine"), record.Str("machine"))
		}
		return Fail("--wt-branch %s of %s is left on %s by lane %s (%s): one holder per branch across machines; %s, or "+
			"bring it back with %s fetch %s first; nothing was created", branch, origin, record.Str("machine"),
			record.Str("lane"), leftBehindText(record), then, Tool, record.Str("lane"))
	}
	return nil
}

// leftBehindFor is the records a forwarded start of branch carries to its target (LeftBehindHolder there).
func leftBehindFor(branch string) []any {
	out := []any{}
	if branch == "" {
		return out
	}
	for _, record := range LeftBehind() {
		if record.Str("branch") == branch {
			out = append(out, record)
		}
	}
	return out
}
