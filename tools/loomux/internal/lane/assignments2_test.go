package lane

// tools/mux/tests/lane/test_lane_assignments.py, part 2: announcements, the caller, cursors and the usage log.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

func TestAnAnnouncementIsClaimedOnceForItsOwnSendAndNeverForADeliveredResult(t *testing.T) {
	stateHome(t)
	fake := fakes.New()
	pane := fake.AddPane("editor", "")
	where := instanceOn(t, fake, pane)
	directory, _ := LaneMeta("lane-a")
	sent := 100.0
	_, snapshot, _ := Begin(directory, where, "lane-a", true, "/r1.md", nil, &sent)
	send := snapshot.Value("send_id").(string)
	if written, _ := Announce(directory, where, "another-send", "d1", nil); written != nil {
		t.Fatal("another send's")
	}
	if written, _ := Announce(directory, where, send, "d1", 99.0); written != nil {
		t.Fatal("an addendum since")
	}
	fake.Reuse(pane, "editor", "")
	other := instanceOn(t, fake, pane)
	if written, _ := Announce(directory, other, send, "d1", nil); other.Instance == where.Instance || written != nil {
		t.Fatal("another instance's")
	}
	if ReadAssignment(directory).Value("announced") != nil {
		t.Fatal("written")
	}
	written, _ := Announce(directory, where, send, "d1", 100.0)
	if written == nil || written.Value("announced") != "d1" || written.Value("delivered") != nil {
		t.Fatal(written)
	}
	if again, _ := Announce(directory, where, send, "d1", 100.0); again != nil {
		t.Fatal("told twice")
	}
	if delivered, _ := Deliver(directory, where, send, jsonvalue.NewObject("delivered", "d2"), nil); delivered == nil {
		t.Fatal("not delivered")
	}
	if told, _ := Announce(directory, where, send, "d2", nil); told != nil || ReadAssignment(directory).Value("announced") != "d1" {
		t.Fatal("a delivered result announced")
	}
	again, _ := Announce(directory, where, send, "d3", nil)
	if again == nil || again.Value("announced") != "d3" || again.Value("delivered") != "d2" {
		t.Error(again)
	}
}

func TestConcurrentAnnouncementsOfOneResultClaimItOnce(t *testing.T) {
	stateHome(t)
	fake := fakes.New()
	where := instanceOn(t, fake, fake.AddPane("editor", ""))
	directory, _ := LaneMeta("lane-a")
	_, snapshot, _ := Begin(directory, where, "lane-a", true, "/r1.md", nil, nil)
	var group, ready sync.WaitGroup
	var mutex sync.Mutex
	start := make(chan struct{})
	var claims []*jsonvalue.Object
	for range 8 {
		group.Add(1)
		ready.Add(1)
		go func() {
			defer group.Done()
			ready.Done()
			<-start
			claim, _ := Announce(directory, where, snapshot.Value("send_id").(string), "d1", snapshot.Value("sent"))
			mutex.Lock()
			claims = append(claims, claim)
			mutex.Unlock()
		}()
	}
	ready.Wait()
	close(start)
	group.Wait()
	won := 0
	for _, claim := range claims {
		if claim != nil {
			won++
		}
	}
	if len(claims) != 8 || won != 1 {
		t.Errorf("%d claims, %d won", len(claims), won)
	}
}

func TestTheCallerIsTheTerminalElseItsAsNameElseDefault(t *testing.T) {
	name := func(env shared.Env, as *string) (string, error) { return CallerName(env, as) }
	coord, empty := "coord", ""
	for _, test := range []struct {
		env  shared.Env
		as   *string
		want string
	}{
		{shared.Env{"REX_BLOCK": "block:01a"}, &coord, "block:01a"}, {shared.Env{"HERDR_PANE_ID": "w1:p2"}, nil, "w1:p2"},
		{shared.Env{"REX_BLOCK": "block:01a", "HERDR_PANE_ID": "w1:p2", "HERDR_ENV": "1"}, nil, "w1:p2"},
		{shared.Env{"REX_BLOCK": "block:01a", "HERDR_PANE_ID": "w1:p2"}, nil, "block:01a"}, {shared.Env{}, &coord, "coord"},
		{shared.Env{}, nil, "default"},
	} {
		if got, err := name(test.env, test.as); err != nil || got != test.want {
			t.Errorf("%v: %q %v", test.env, got, err)
		}
	}
	for _, bad := range []string{"../x", "a b", "-x", ""} {
		bad := bad
		if _, err := name(shared.Env{}, &bad); err == nil || !strings.Contains(err.Error(), "must match") {
			t.Errorf("--as %q: %v", bad, err)
		}
	}
	_ = empty
	for _, bad := range []string{"../x", "a b", "-x", "w1/../../p"} {
		for _, env := range []shared.Env{{"REX_BLOCK": bad}, {"HERDR_PANE_ID": bad}, {"HERDR_PANE_ID": bad, "HERDR_ENV": "1"},
			{"REX_BLOCK": "block:01a", "HERDR_PANE_ID": bad, "HERDR_ENV": "1"}} {
			if _, err := name(env, &coord); err == nil || !strings.Contains(err.Error(), "must match") {
				t.Errorf("%v: %v", env, err)
			}
		}
		if _, err := CursorPath("/state/lane-a/.meta", bad); err == nil || !strings.Contains(err.Error(), "must match") {
			t.Errorf("cursor %q: %v", bad, err)
		}
	}
}

func TestDroppingCursorsGoesOnPastOneThatCannotBeRemoved(t *testing.T) {
	stateHome(t)
	directory, _ := LaneMeta("lane-a")
	for _, who := range []string{"block:01", "block:02", "default"} {
		WriteCursor(directory, who, "s1", jsonvalue.NewObject("checkpoint", 1))
	}
	var failed []string
	saved := removeCursor
	t.Cleanup(func() { removeCursor = saved })
	removeCursor = func(path string) error {
		if len(failed) == 0 {
			failed = append(failed, filepath.Base(path))
			return &os.PathError{Op: "unlink", Path: path, Err: syscall.EPERM}
		}
		return saved(path)
	}
	if dropped := DropCursors(directory, ""); dropped != 2 || strings.Join(cursorNames(directory), ",") != strings.Join(failed, ",") {
		t.Errorf("%d %v %v", dropped, cursorNames(directory), failed)
	}
}

// usageWriters runs count writer processes of rows rows each at once (maxBytes > 0: the log's bound).
func usageWriters(t *testing.T, home string, count, rows int, maxBytes int64) {
	self, _ := os.Executable()
	var commands []*exec.Cmd
	for index := range count {
		args := []string{fmt.Sprintf("w%d", index), fmt.Sprint(rows)}
		if maxBytes > 0 {
			args = append(args, fmt.Sprint(maxBytes))
		}
		command := exec.Command(self, args...)
		command.Env = append(os.Environ(), "XDG_STATE_HOME="+filepath.Dir(home), laneFakeEnv+"=usage-writer")
		command.Stderr = os.Stderr
		if err := command.Start(); err != nil {
			t.Fatal(err)
		}
		commands = append(commands, command)
	}
	for _, command := range commands {
		if err := command.Wait(); err != nil {
			t.Fatal(err)
		}
	}
}

func usageLines(t *testing.T, path string) []map[string]any {
	text := strings.TrimSpace(fileText(path))
	if text == "" {
		return nil
	}
	return jsonRows(t, "["+strings.Join(strings.Split(text, "\n"), ",")+"]")
}

func TestTheUsageLogAppendsOneLinePerEventUnderConcurrency(t *testing.T) {
	osTest(t, "it starts a real child process (usageWriters)")
	home := stateHome(t)
	usageWriters(t, home, 8, 150, 0)
	log := home + "/events.jsonl"
	found := usageLines(t, log)
	var ids, want []string
	for _, row := range found {
		ids = append(ids, row["send_id"].(string))
		if row["ev"] != "deliver" || row["machine"] != "box1" || row["v"] != 1.0 || row["armed"] != true ||
			!strings.HasSuffix(row["ts"].(string), "Z") {
			t.Fatalf("%v", row)
		}
	}
	for w := range 8 {
		for n := range 150 {
			want = append(want, fmt.Sprintf("w%d-%d", w, n))
		}
	}
	sort.Strings(ids)
	sort.Strings(want)
	info, _ := os.Stat(log)
	if len(found) != 8*150 || strings.Join(ids, ",") != strings.Join(want, ",") || info.Mode().Perm() != 0o600 {
		t.Errorf("%d rows, mode %v", len(found), info.Mode())
	}
}

func TestTheUsageLogRotatesOnceAtItsBound(t *testing.T) {
	osTest(t, "it starts a real child process (usageWriters)")
	home := stateHome(t)
	saved := UsageMaxBytes
	UsageMaxBytes = 1000
	t.Cleanup(func() { UsageMaxBytes = saved })
	log, rotated := home+"/events.jsonl", home+"/events.jsonl.1"
	count := 0
	for !exists(rotated) {
		if !UsageRecord("send", "send_id", fmt.Sprintf("s%d", count), "caller", "default") {
			t.Fatal("not written")
		}
		count++
	}
	if usageLines(t, rotated)[0]["send_id"] != "s0" || len(usageLines(t, log)) != 1 ||
		len(usageLines(t, rotated))+len(usageLines(t, log)) != count {
		t.Fatal("the first rotation")
	}
	for usageLines(t, rotated)[0]["send_id"] == "s0" {
		UsageRecord("send", "send_id", fmt.Sprintf("s%d", count), "caller", "default")
		count++
	}
	info, _ := os.Stat(log)
	lock, _ := os.Stat(home + "/.events.jsonl.lock")
	if exists(home+"/events.jsonl.2") || info.Size() >= 1000+300 || lock.Mode().Perm() != 0o600 {
		t.Fatal(info.Size(), lock.Mode())
	}
	usageWriters(t, home, 6, 100, 4000)
	usageLines(t, log)
	usageLines(t, rotated)
}

func TestAUsageRowNamesItsFieldsAndNeverABody(t *testing.T) {
	home := stateHome(t)
	for _, test := range []struct {
		ev, words string
		fields    []any
	}{{"send", "unknown usage fields", []any{"send_id", "s1", "prompt", "the whole brief"}},
		{"typed", "unknown usage event", []any{"send_id", "s1"}}} {
		func() {
			defer func() {
				if failure := recover(); failure == nil || !strings.Contains(fmt.Sprint(failure), test.words) {
					t.Errorf("%s: %v", test.ev, failure)
				}
			}()
			UsageRecord(test.ev, test.fields...)
		}()
	}
	if !UsageRecord("outcome", "send_id", "s1", "outcome", "result", "result_sha256", "ab", "checkpoint_kind", nil) {
		t.Fatal("not written")
	}
	rows := usageLines(t, home+"/events.jsonl")
	var keys []string
	for key := range rows[0] {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if len(rows) != 1 || strings.Join(keys, ",") != "ev,machine,outcome,result_sha256,send_id,ts,v" {
		t.Error(keys)
	}
}

func TestAnUnwritableUsageLogIsNoError(t *testing.T) {
	home := stateHome(t)
	os.MkdirAll(home+"/events.jsonl", 0o755)
	if UsageRecord("send", "send_id", "s1", "caller", "default") {
		t.Error("written")
	}
}

func TestThePruneKeepsTheUsageLog(t *testing.T) {
	home := stateHome(t)
	old := time.Now().Add(-400 * 24 * time.Hour)
	os.MkdirAll(home+"/.archive/gone-g1", 0o755)
	for _, name := range []string{"events.jsonl", "events.jsonl.1", ".events.jsonl.lock"} {
		os.WriteFile(home+"/"+name, []byte("{}\n"), 0o644)
	}
	for _, name := range []string{"events.jsonl", "events.jsonl.1", ".events.jsonl.lock", ".archive/gone-g1"} {
		os.Chtimes(home+"/"+name, old, old)
	}
	done, err := Prune(1, nil, nil, false)
	if err != nil || len(done.Removed) != 1 || done.Removed[0].Name != "gone-g1" {
		t.Fatal(done, err)
	}
	entries, _ := os.ReadDir(home)
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	if strings.Join(names, ",") != ".archive,.events.jsonl.lock,events.jsonl,events.jsonl.1" {
		t.Error(names)
	}
}
