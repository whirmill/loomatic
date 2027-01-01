package lane

// #651, second round: cleanup's intent pass reports an intent it could not remove as kept (never advice that
// assumes it went, never an exit 0 for an explicit drop), takes only a readable record naming its pane and checkout
// for the live lane's, and every writer of a lane's pointer waits for the records lock.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// lockIntents makes lane's intent directory here unwritable (its files stay readable): removing an intent fails.
func lockIntents(t *testing.T, lane string) {
	t.Helper()
	directory := filepath.Join(IntentDir(), safeName(lane))
	if err := os.Chmod(directory, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(directory, 0o755) })
}

// An intent cleanup resolves (the live lane's checkout, or a checkout provably not there) but cannot remove is
// reported as such and kept: never followed by advice to remove the live lane's worktree, never by "nothing tells
// where its checkout is".
func TestCleanupKeepsAndReportsAnIntentItCouldNotRemove(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes a file from any directory")
	}
	const id = "0123456789abcdef"
	t.Run("the live lane's checkout", func(t *testing.T) {
		stateDirFixture(t)
		tree := t.TempDir() + "/wt-l"
		os.MkdirAll(tree, 0o755)
		noteIntent("wr-l", id, intentUnknown, jsonvalue.NewObject("branch", "feat/l", "repo", "/r", "path", tree))
		record := StatePath("wr-l", ".lane")
		os.MkdirAll(filepath.Dir(record), 0o755)
		os.WriteFile(record, []byte(`{"cwd": "`+tree+`", "pane_id": "w1:p1"}`), 0o644)
		lockIntents(t, "wr-l")
		left, out := reconciled(t, "wr-l")
		if left != 1 || !exists(intentPath("wr-l", id)) || !isDir(tree) || strings.Contains(out, "wt remove") ||
			strings.Contains(out, "resolved") || !strings.Contains(out, "the checkout is the live lane wr-l's (pane "+
			"w1:p1), but the intent could not be removed (") || !strings.Contains(out, "--drop-intent "+id+" once it can be; kept") {
			t.Fatal(left, out)
		}
	})
	t.Run("a checkout not there", func(t *testing.T) {
		stateDirFixture(t)
		gone := t.TempDir() + "/wt-gone"
		noteIntent("wr-a", id, intentUnknown, jsonvalue.NewObject("branch", "feat/a", "repo", "/r", "path", gone))
		lockIntents(t, "wr-a")
		left, out := reconciled(t, "wr-a")
		if left != 1 || !exists(intentPath("wr-a", id)) || strings.Contains(out, "nothing tells where") ||
			strings.Contains(out, "resolved") || !strings.Contains(out, "no checkout of it is there, but the intent "+
			"could not be removed (") || !strings.Contains(out, "--drop-intent "+id+" once it can be; kept") {
			t.Fatal(left, out)
		}
	})
}

// A start record that names no checkout (empty, unreadable, or without its cwd or pane) never proves an intent's
// checkout the live lane's, even when cleanup runs inside that checkout (realpath("") is the caller's directory).
func TestCleanupTakesOnlyAReadableStartRecordForTheLiveLanesCheckout(t *testing.T) {
	const id = "0123456789abcdef"
	for name, text := range map[string]string{
		"empty":          "",
		"unreadable":     "{not json",
		"without a cwd":  `{"pane_id": "w1:p1"}`,
		"without a pane": `{"cwd": "TREE"}`,
	} {
		t.Run(name, func(t *testing.T) {
			stateDirFixture(t)
			tree := t.TempDir() + "/wt-c"
			os.MkdirAll(tree, 0o755)
			noteIntent("wr-c", id, intentUnknown, jsonvalue.NewObject("branch", "feat/c", "repo", "/r", "path", tree))
			record := StatePath("wr-c", ".lane")
			os.MkdirAll(filepath.Dir(record), 0o755)
			os.WriteFile(record, []byte(strings.ReplaceAll(text, "TREE", tree)), 0o644)
			t.Chdir(tree)
			left, out := reconciled(t, "wr-c")
			if left != 1 || !exists(intentPath("wr-c", id)) || strings.Contains(out, "resolved") ||
				!strings.Contains(out, "its worktree "+tree+" is there") {
				t.Fatal(left, out)
			}
		})
	}
}

// `lane cleanup <lane> --drop-intent ID` fails when the intent it names cannot be removed: the intent is kept.
func TestCleanupDropIntentFailsWhenTheIntentCannotBeRemoved(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes a file from any directory")
	}
	stateDirFixture(t)
	const id = "0123456789abcdef"
	noteIntent("wr-d", id, intentUnknown, jsonvalue.NewObject("branch", "feat/d", "repo", "/r", "path", "/r/wt"))
	lockIntents(t, "wr-d")
	var out strings.Builder
	kept := stdout
	stdout = &out
	defer func() { stdout = kept }()
	code, err := Cleanup(CleanupArgs{Lane: "wr-d", DropIntent: id})
	if err == nil || !strings.Contains(errText(err), "wr-d: its checkout intent "+id+" could not be removed (") ||
		!exists(intentPath("wr-d", id)) || !strings.Contains(out.String(), "could not be removed (") {
		t.Fatal(code, err, out.String())
	}
}

// Every writer of a lane's pointer here (WritePointer, DropPointer, KeepBrief, as KeepBriefBound) waits for the records
// lock: while another holder reads and writes the pointer under it, the pointer does not change under that holder.
func TestEveryPointerWriterWaitsForTheRecordsLock(t *testing.T) {
	osTest(t, "goroutines contend for the records lock on the real clock")
	const lane = "fix-w"
	const before = `{"machine": "box2", "pane_id": "w1:p1", "generation": "g1"}`
	writers := map[string]func(){
		"WritePointer": func() {
			WritePointer(lane, Target{Label: "box3"}, jsonvalue.NewObject("pane_id", "w1:p9", "generation", "g2"), "")
		},
		"DropPointer": func() { DropPointer(lane, nil) },
		"KeepBrief":   func() { KeepBrief(lane, jsonvalue.NewObject("brief", "/b.md")) },
	}
	for name, write := range writers {
		t.Run(name, func(t *testing.T) {
			stateDirFixture(t)
			path := PointerPath(lane)
			os.MkdirAll(filepath.Dir(path), 0o755)
			os.WriteFile(path, []byte(before), 0o644)
			done := make(chan struct{})
			err := RecordsLocked(nil, true, func() error {
				go func() { write(); close(done) }()
				select {
				case <-done:
					t.Errorf("%s wrote the pointer while the records lock was held", name)
				case <-time.After(300 * time.Millisecond):
				}
				if text := fileText(path); text != before {
					t.Errorf("the pointer changed under the lock's holder: %q", text)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatalf("%s never ended once the lock was free", name)
			}
			if fileText(path) == before {
				t.Errorf("%s left the pointer as it was once the lock was free", name)
			}
		})
	}
}
