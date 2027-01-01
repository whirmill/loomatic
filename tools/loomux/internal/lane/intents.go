package lane

// Retained-checkout intents (#651). A start with --wt-branch may leave its worktree behind when it fails after making
// or reusing it (a startup quota error, a pane that never opened) or when its process is killed. Before the start
// mutates anything it writes an intent here, one per (lane, start id), naming the repository and the branch; once
// its worktree is made the intent names its path too. The start then resolves it: a lane that runs supersedes it (the
// file goes: the checkout is the live lane's), a failure after the worktree marks it retained, a failure that
// touched no checkout and found no earlier intent drops it. An interrupted start leaves it unknown. The state is
// monotonic across the attempts of one start (its route walk shares the start id): retained or unknown is never
// downgraded by a later attempt that touched nothing; only a live lane supersedes it. `lane cleanup <lane>` reports
// what is left and resolves what it can prove: an intent whose checkout is the live lane's or is not there.

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// The intent's states: written before any checkout (or interrupted), and a checkout kept by a failed start.
const (
	intentUnknown  = "unknown"
	intentRetained = "retained"
	intentLive     = "live" // never kept: a lane that runs supersedes the intent (only said in the start's output)
)

var intentID = regexp.MustCompile(`^[0-9a-f]{8,64}$`)

// IntentDir is this machine's retained-checkout intents, one directory per lane.
func IntentDir() string { return filepath.Join(StateDir(), ".checkouts") }

// intentPath is the intent of lane's start id.
func intentPath(lane, id string) string {
	return filepath.Join(IntentDir(), safeName(lane), id+".json")
}

// startIDOf is a start's intent id: a forwarded start's nonce (every attempt of its caller's walk reuses it), else a
// new one for this `lane start`.
func startIDOf(args *StartArgs) string {
	if Forwarded != nil {
		if nonce, ok := Forwarded.Start.Value("nonce").(string); ok && intentID.MatchString(nonce) {
			return nonce
		}
	}
	return randomHex(8)
}

// intent is one intent file and what it holds.
type intent struct {
	path   string
	record *jsonvalue.Object
}

// noteIntent moves lane's intent id to state under the records lock, monotonic: unknown keeps a retained or unknown
// intent as it is (an attempt again: its count goes up), retained marks it so, live removes it. fields are set
// where given (a path once known). It returns the record as it now stands (nil once removed) and whether the file was
// there before.
func noteIntent(lane, id, state string, fields *jsonvalue.Object) (*jsonvalue.Object, bool, error) {
	if !intentID.MatchString(id) {
		return nil, false, Fail("%s: its start id %s is no intent id", lane, jsonvalue.Quote(id))
	}
	path := intentPath(lane, id)
	var written *jsonvalue.Object
	existed := false
	err := RecordsLocked(nil, true, func() error {
		current := readJSON(path)
		_, statErr := os.Lstat(path)
		existed = statErr == nil
		if existed && current == nil {
			return Fail("%s: its retained-checkout intent %s cannot be read: look at it first", lane, path)
		}
		if state == intentLive {
			if existed {
				if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return err
				}
			}
			return nil
		}
		stamp := jsonvalue.Round(now(), 3)
		if current == nil {
			current = jsonvalue.NewObject("v", 1, "lane", lane, "start_id", id, "machine", ThisMachine(), "state",
				intentUnknown, "created", stamp, "attempts", 0)
		}
		switch state {
		case intentUnknown:
			attempts, _ := exactInt(current.Value("attempts"))
			current.Set("attempts", attempts+1)
		case "": // fields only (its worktree's path, once made)
		default:
			current.Set("state", state) // retained: from unknown or retained, never back
		}
		for _, key := range fields.Keys() {
			if value := fields.Value(key); value != nil {
				current.Set(key, value)
			}
		}
		current.Set("updated", stamp)
		if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
			return err
		}
		if err := writeJSON(path, current); err != nil {
			return err
		}
		written = current
		return nil
	})
	return written, existed, err
}

// dropUntouched removes an intent this attempt wrote fresh and then made no checkout under (verified: nothing to
// retain), unless an attempt since marked it or gave it a path.
func dropUntouched(lane, id string) {
	path := intentPath(lane, id)
	RecordsLocked(nil, true, func() error {
		if current := readJSON(path); current != nil && current.Str("state") == intentUnknown &&
			!current.Truthy("path") {
			os.Remove(path)
		}
		return nil
	})
}

// laneIntents are lane's intents here, oldest first; unreadable files are returned with a nil record.
func laneIntents(lane string) []intent {
	found, _ := filepath.Glob(filepath.Join(globEscape(filepath.Join(IntentDir(), safeName(lane))), "*.json"))
	var out []intent
	for _, path := range found {
		out = append(out, intent{path, readJSON(path)})
	}
	sort.Slice(out, func(a, b int) bool {
		return floatOf(out[a].record.Value("created")) < floatOf(out[b].record.Value("created"))
	})
	return out
}

// intentText is an intent as a line names it.
func intentText(record *jsonvalue.Object) string {
	where := "its worktree path not known yet"
	if record.Truthy("path") {
		where = "worktree " + jsonvalue.Str(record.Value("path"))
	}
	return fmt.Sprintf("checkout intent %s of %s: %s, branch %s in %s, %s", record.Str("start_id"),
		record.Str("lane"), orDefault(record.Str("state"), "?"), orDefault(record.Str("branch"), "?"),
		orDefault(record.Str("repo"), "?"), where)
}

// branchWorktree is the worktree of repo that has branch checked out ("" for none) and whether git could tell.
func branchWorktree(repo, branch string) (string, bool) {
	code, out, _, err := runText([]string{"git", "-C", repo, "worktree", "list", "--porcelain"}, 30*time.Second, nil)
	if err != nil || code != 0 {
		return "", false
	}
	path := ""
	for _, line := range strings.Split(out, "\n") {
		if rest, ok := strings.CutPrefix(line, "worktree "); ok {
			path = rest
		} else if line == "branch refs/heads/"+branch {
			return path, true
		}
	}
	return "", true
}

// reportedIntent is a kept intent as a forwarded start's trailer carries it (#679): with its worktree, symlinks
// resolved (its path, else made, the one this start made, else the one its repository lists for its branch), the
// branch's commit and the repository's normalized origin, for its caller's left-behind record. No path for the primary
// checkout, or one no primary checkout can be told of (`lane cleanup` never removes either), and for a worktree another
// lane here works in, or may (held_by says which): that is no checkout this start left.
func reportedIntent(record *jsonvalue.Object, made string) *jsonvalue.Object {
	out := record.Copy()
	repo, branch := record.Str("repo"), record.Str("branch")
	path := orDefault(record.Str("path"), made)
	if path == "" && repo != "" && branch != "" {
		path, _ = branchWorktree(repo, branch)
	}
	where := repo
	if path != "" {
		path = realpath(path)
		where = path
		if primary := PrimaryCheckout(path); primary == "" || primary == path {
			path = ""
		}
	}
	if path != "" {
		holder, err := laneIn(path, record.Str("lane"))
		if err != nil {
			holder = "a lane whose state cannot be told"
		}
		if holder != "" {
			out.Set("held_by", holder)
			path = ""
		}
	}
	if path != "" && record.Str("path") != path { // so a cleanup forwarded here matches the intent by its path
		noteIntent(record.Str("lane"), record.Str("start_id"), "", jsonvalue.NewObject("path", path))
	}
	return out.Set("path", strOrNone(path)).Set("commit", strOrNone(commitOf(where, "refs/heads/"+branch))).
		Set("origin", strOrNone(shared.NormalizeRemote(GitOrigin(where))))
}

// dropRemoved drops lane's intents here of branch in path, once a forwarded cleanup removed that worktree (#679) and
// it is provably gone; any other intent (another path's, one naming none, one whose record names another lane) stays
// for `lane cleanup` here.
func dropRemoved(lane, path, branch string) {
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		return
	}
	for _, item := range laneIntents(lane) {
		theirs := item.record.Str("path")
		if theirs == "" || realpath(theirs) != realpath(path) || item.record.Str("branch") != branch ||
			item.record.Str("lane") != lane {
			continue
		}
		if removeIntent(item) == "" {
			fmt.Fprintf(stdout, "%s: resolved: its worktree is gone; dropped\n", intentText(item.record))
		}
	}
}

// reconcileIntents is `lane cleanup <lane>`'s pass over its intents here (#651): each one whose checkout is the live
// lane's, or is provably not there, is dropped; the others are reported and kept until dropID names one (after its
// worktree was checked: the worktree itself is never touched here). It prints a line per intent and returns how many
// are left.
func reconcileIntents(lane, dropID string) (int, error) {
	intents := laneIntents(lane)
	if dropID != "" && !intentID.MatchString(dropID) {
		return 0, Fail("--drop-intent %s is no intent id; nothing removed", jsonvalue.Quote(dropID))
	}
	live := StartRecord(lane)
	left, dropped, dropFailed := 0, false, ""
	for _, item := range intents {
		record := item.record
		if record == nil {
			fmt.Fprintf(stdout, "%s: its checkout intent %s cannot be read: look at it; kept\n", lane, item.path)
			left++
			continue
		}
		id := record.Str("start_id")
		say := func(format string, args ...any) {
			fmt.Fprintf(stdout, "%s: %s\n", intentText(record), fmt.Sprintf(format, args...))
		}
		if id == dropID {
			dropped = true
			if why := removeIntent(item); why != "" {
				say("could not be removed (%s); kept", why)
				left++
				dropFailed = why
				continue
			}
			say("dropped as asked; its worktree, if any, is left as it is")
			continue
		}
		if claimed, release, err := LaneClaim(lane); err != nil {
			return left, err
		} else if !claimed {
			say("a start or close of %s is running: kept", lane)
			left++
			continue
		} else {
			release()
		}
		path, branch, repo := record.Str("path"), record.Str("branch"), record.Str("repo")
		there := false
		if path == "" && repo != "" && branch != "" {
			if found, known := branchWorktree(repo, branch); !known {
				say("git cannot list the worktrees of %s: kept", repo)
				left++
				continue
			} else if found != "" {
				there, path = true, found
			}
		}
		// Only a readable record naming its pane and its checkout proves the live lane's: an empty or unreadable one
		// names no checkout (and realpath("") would be the caller's own directory).
		if liveCwd, _ := live.Value("cwd").(string); path != "" && liveCwd != "" && live.Truthy("pane_id") &&
			realpath(liveCwd) == realpath(path) { // its path recorded or found
			pane := jsonvalue.Str(live.Value("pane_id"))
			if why := removeIntent(item); why != "" {
				say("the checkout is the live lane %s's (pane %s), but the intent could not be removed (%s): leave the "+
					"worktree as it is; %s cleanup %s --drop-intent %s once it can be; kept", lane, pane, why, Tool, lane, id)
				left++
				continue
			}
			say("resolved: the checkout is the live lane %s's (pane %s); dropped", lane, pane)
			continue
		}
		if path != "" && !there {
			// Only a proven absence drops it: a path that cannot be looked at (permission, I/O) may still hold work.
			info, err := os.Stat(path)
			switch {
			case err == nil && info.IsDir():
				there = true
			case err == nil:
				say("%s is there but is no directory: check it, then %s cleanup %s --drop-intent %s; kept", path, Tool,
					lane, id)
				left++
				continue
			case !errors.Is(err, fs.ErrNotExist):
				say("%s cannot be looked at (%s): check it, then %s cleanup %s --drop-intent %s; kept", path,
					osErrorText(err), Tool, lane, id)
				left++
				continue
			}
		}
		if !there && (path != "" || (repo != "" && branch != "")) {
			if why := removeIntent(item); why != "" {
				say("no checkout of it is there, but the intent could not be removed (%s): %s cleanup %s --drop-intent %s "+
					"once it can be; kept", why, Tool, lane, id)
				left++
				continue
			}
			say("resolved: no checkout of it is there; dropped")
			continue
		}
		if there {
			say("its worktree %s is there: check it (git -C %s status), keep or remove it yourself (wt remove), then "+
				"%s cleanup %s --drop-intent %s", path, path, Tool, lane, id)
		} else {
			say("nothing tells where its checkout is: check %s, then %s cleanup %s --drop-intent %s",
				orDefault(repo, "its repository"), Tool, lane, id)
		}
		left++
	}
	if dropID != "" && !dropped {
		return left, Fail("%s has no checkout intent %s here; nothing removed", lane, dropID)
	}
	if dropFailed != "" { // an explicit drop that did not happen fails the command (the intent is kept)
		return left, Fail("%s: its checkout intent %s could not be removed (%s); kept", lane, dropID, dropFailed)
	}
	return left, nil
}

// removeIntent removes an intent file unless it changed since it was read: "" when it is gone, else why not.
func removeIntent(item intent) string {
	why := ""
	err := RecordsLocked(nil, true, func() error {
		if _, err := os.Lstat(item.path); errors.Is(err, fs.ErrNotExist) {
			return nil
		} else if err != nil {
			why = osErrorText(err)
			return nil
		}
		now := readJSON(item.path)
		if now == nil {
			why = "it cannot be read now"
			return nil
		}
		if jsonvalue.Dump(now) != jsonvalue.Dump(item.record) {
			why = "it changed meanwhile"
			return nil
		}
		if err := os.Remove(item.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			why = osErrorText(err)
		}
		return nil
	})
	if err != nil && why == "" {
		why = errText(err)
	}
	return why
}
