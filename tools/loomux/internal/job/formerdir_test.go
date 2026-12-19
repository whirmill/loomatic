package job

// The loomux rename's state directories (#310): a job recorded under the former mux-job/<provider> (started before the
// switch) stays listed, waitable and stoppable after new jobs are recorded under loomux-job/<provider>; its record is
// updated where it is, a new run is always written under loomux-job, and a name recorded under both is loomux-job's.

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/fakes"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"golang.org/x/sys/unix"
)

func TestAJobOfTheFormerStateDirectoryStaysListedWaitableAndStoppableBesideNewOnes(t *testing.T) {
	r := newRuns(t)
	former := filepath.Join(r.home, "state/mux-job/fake")
	r.runJob("before", []string{"sh", "-c", "sleep 600"}, nil)
	r.started("before")
	r.runJob("ended", []string{"sh", "-c", "echo old output"}, nil)
	contains(t, r.wait("ended"), "  old output\nRESULT: done")
	// what the release before the switch left: its records under mux-job, none under loomux-job
	os.MkdirAll(filepath.Dir(former), 0o755)
	if err := os.Rename(r.dir, former); err != nil {
		t.Fatal(err)
	}
	r.runJob("after", []string{"sh", "-c", "echo new output"}, nil)
	contains(t, r.wait("after"), "  new output\nRESULT: done")
	if _, err := os.Stat(filepath.Join(r.dir, "after.json")); err != nil {
		t.Fatalf("a new job is written under loomux-job: %v", err)
	}
	if _, err := os.Stat(filepath.Join(former, "after.json")); err == nil {
		t.Fatal("a new job is never written under the former directory")
	}
	want(t, r.names(), []string{"after", "before", "ended"})
	status := r.cli([]string{"status"})
	want(t, status.code, 0)
	for _, name := range []string{"after", "before", "ended"} {
		contains(t, status.stdout, name)
	}
	contains(t, r.cli([]string{"log", "ended"}).stdout, "old output")
	contains(t, r.wait("ended"), "  old output\nRESULT: done")
	stopped := r.cli([]string{"stop", "before"})
	want(t, stopped.code, 0)
	if state := jsonvalue.Str(readRecordAt(former, "before").Value("state")); state != "stopped" {
		t.Fatalf("the former record is updated where it is: %q", state)
	}
	if _, err := os.Stat(filepath.Join(r.dir, "before.json")); err == nil {
		t.Fatal("a stop never copies a former record under loomux-job")
	}
	contains(t, r.wait("before"), "stopped")
	// a finished former job's name run again: the new run under loomux-job, the former files gone
	r.runJob("ended", []string{"sh", "-c", "echo again"}, nil)
	contains(t, r.wait("ended"), "  again\nRESULT: done")
	if _, err := os.Stat(filepath.Join(r.dir, "ended.json")); err != nil {
		t.Fatalf("the new run is under loomux-job: %v", err)
	}
	for _, suffix := range []string{".json", ".log", ".result"} {
		if _, err := os.Stat(filepath.Join(former, "ended"+suffix)); err == nil {
			t.Fatalf("the replaced former run's %s is left", suffix)
		}
	}
	// a name under both: loomux-job's record, listed once
	r.fabricate("both", "done", 5, "summary", "loomux record")
	os.MkdirAll(former, 0o700)
	os.WriteFile(filepath.Join(former, "both.json"), []byte(`{"backend": "fake", "name": "both", "state": "failed", `+
		`"summary": "former record"}`), 0o600)
	want(t, r.names(), []string{"after", "before", "both", "ended"})
	want(t, r.jobs.Store.ReadRecord("both").Str("summary"), "loomux record")
	cleaned := r.cli([]string{"clean"})
	want(t, cleaned.code, 0)
	if !strings.Contains(cleaned.stdout, "before") {
		t.Fatalf("clean reaches the former directory's finished jobs: %s", cleaned.stdout)
	}
	if _, err := os.Stat(filepath.Join(former, "before.json")); err == nil {
		t.Fatal("clean left the former record")
	}
}

func TestANameUnderBothDirectoriesIsCleanedPrunedAndRunAgainWithEveryCopy(t *testing.T) {
	r := newRuns(t)
	former := filepath.Join(r.home, "state/mux-job/fake")
	duplicate := func(name, state string, age float64) {
		r.fabricate(name, state, age, "summary", "loomux record")
		os.MkdirAll(former, 0o700)
		os.WriteFile(filepath.Join(former, name+".json"), []byte(`{"backend": "fake", "name": "`+name+`", `+
			`"state": "failed", "token": "t-former", "summary": "former record"}`), 0o600)
		os.WriteFile(filepath.Join(former, name+".log"), []byte("former output\n"), 0o600)
	}
	gone := func(name string) {
		t.Helper()
		for _, directory := range []string{r.dir, former} {
			for _, suffix := range []string{".json", ".log", ".result"} {
				if _, err := os.Lstat(filepath.Join(directory, name+suffix)); err == nil {
					t.Fatalf("%s%s is left under %s", name, suffix, directory)
				}
			}
		}
	}
	// clean removes every copy: the former one never comes back as the job
	duplicate("cleaned", "done", 5)
	cleaned := r.cli([]string{"clean", "cleaned"})
	want(t, cleaned.code, 0)
	contains(t, cleaned.stdout, "cleaned: done; no pane; removed cleaned.log, cleaned.json")
	gone("cleaned")
	want(t, len(r.names()), 0)
	// prune too
	duplicate("pruned", "done", 3*86400)
	want(t, r.cli([]string{"prune"}).code, 0)
	gone("pruned")
	want(t, len(r.names()), 0)
	// a finished name run again: the new run under loomux-job only, no copy left under the former directory
	duplicate("again", "done", 5)
	r.runJob("again", []string{"sh", "-c", "echo fresh"}, nil)
	contains(t, r.wait("again"), "  fresh\nRESULT: done")
	for _, suffix := range []string{".json", ".log", ".result"} {
		if _, err := os.Stat(filepath.Join(r.dir, "again"+suffix)); err != nil {
			t.Fatalf("the new run's %s is under loomux-job: %v", suffix, err)
		}
		if _, err := os.Lstat(filepath.Join(former, "again"+suffix)); err == nil {
			t.Fatalf("the former directory holds again%s after a new run", suffix)
		}
	}
	want(t, r.names(), []string{"again"})
}

func TestARunningCopyUnderTheFormerDirectoryIsStoppedAndNeverReplacedOrCleanedAway(t *testing.T) {
	r := newRuns(t)
	former := filepath.Join(r.home, "state/mux-job/fake")
	r.runJob("dup", []string{"sh", "-c", "sleep 600"}, nil)
	r.started("dup")
	os.MkdirAll(filepath.Dir(former), 0o755)
	if err := os.Rename(r.dir, former); err != nil {
		t.Fatal(err)
	}
	// a finished loomux record of the same name hides the running former one
	r.fabricate("dup", "done", 5, "summary", "loomux record")
	refused := r.cli([]string{"run", "dup", "--cwd", r.cwd, "--", "sh", "-c", "echo new"})
	if refused.code == 0 {
		t.Fatalf("a run replaced a running former copy: %s", refused.stdout)
	}
	contains(t, refused.stderr, "dup is still running")
	if state := jsonvalue.Str(readRecordAt(former, "dup").Value("state")); state != "running" {
		t.Fatalf("the running former record is kept: %q", state)
	}
	kept := r.cli([]string{"clean", "dup"})
	want(t, kept.code, 1)
	contains(t, kept.stdout, "dup: still running; stop it first")
	if _, err := os.Stat(filepath.Join(former, "dup.json")); err != nil {
		t.Fatalf("clean removed a running former copy: %v", err)
	}
	stopped := r.cli([]string{"stop", "dup"})
	want(t, stopped.code, 0)
	contains(t, stopped.stdout, "dup: stopped (exit 143); pane closed")
	// this runner records under loomux-job, so the former record ends as its runner's death leaves it
	stoppedCopy := readRecordAt(former, "dup")
	pgid, _ := jsonvalue.Int(stoppedCopy.Value("job_pgid"))
	if state := StateOf(stoppedCopy, true); !Final[state] || pgid == 0 || GroupAlive(int(pgid)) {
		t.Fatalf("stop reaches the running former copy: %q, group %d", state, pgid)
	}
	want(t, r.cli([]string{"clean", "dup"}).code, 0)
	if _, err := os.Lstat(filepath.Join(former, "dup.json")); err == nil {
		t.Fatal("clean left the stopped former copy")
	}
	want(t, len(r.names()), 0)
}

func TestARunRefusedByAFormerCopyClosesNoPaneOfAnyCopyFirst(t *testing.T) {
	r := newRuns(t)
	former := filepath.Join(r.home, "state/mux-job/fake")
	r.runJob("dup", []string{"sh", "-c", "sleep 600"}, nil)
	r.started("dup")
	os.MkdirAll(filepath.Dir(former), 0o755)
	if err := os.Rename(r.dir, former); err != nil {
		t.Fatal(err)
	}
	// the job's own record (checked first): a finished --keep-open run whose pane is still open
	kept := r.provider.AddPane(LabelOf("dup"), "")
	r.fabricate("dup", "failed", 5, "keep_open", true, "pane_id", kept, "workspace_id", "ws1")
	refused := r.cli([]string{"run", "dup", "--cwd", r.cwd, "--", "sh", "-c", "echo new"})
	if refused.code == 0 {
		t.Fatalf("a run replaced a running former copy: %s", refused.stdout)
	}
	contains(t, refused.stderr, "dup is still running")
	if !r.isOpen(kept) || len(r.calls("close_pane")) != 0 {
		t.Fatal("a refused run closed the finished copy's pane before the running copy refused it")
	}
	want(t, r.jobs.Store.ReadRecord("dup").Str("state"), "failed")
	// cleanup: the running former copy's group (its pane once closed, the fake finds the other job-dup pane by label)
	r.cli([]string{"stop", "dup"})
}

// locateFails is the fake whose Locate fails for one pane (a provider that cannot tell it open or closed).
type locateFails struct {
	*fakes.Provider
	pane string
}

func (p locateFails) Locate(ids provider.IDs, label string) (provider.IDs, error) {
	if jsonvalue.Str(ids.Value("pane_id")) == p.pane {
		return nil, errors.New("fake locate failed")
	}
	return p.Provider.Locate(ids, label)
}

func TestAFormerCopyWhosePaneCannotBeLocatedIsKeptByCleanAndPrune(t *testing.T) {
	r := newRuns(t)
	former := filepath.Join(r.home, "state/mux-job/fake")
	pane := r.provider.AddPane(LabelOf("dup"), "")
	// the job's own record has no pane, so only the former copy asks the provider
	r.fabricate("dup", "done", 3*86400)
	os.MkdirAll(former, 0o700)
	os.WriteFile(filepath.Join(former, "dup.json"), []byte(`{"backend": "fake", "name": "dup", "state": "done", `+
		`"token": "t-former", "pane_id": "`+pane+`", "workspace_id": "ws1"}`), 0o600)
	r.jobs.Provider = locateFails{r.provider, pane}
	kept := func(what string) {
		t.Helper()
		for _, directory := range []string{r.dir, former} {
			if _, err := os.Stat(filepath.Join(directory, "dup.json")); err != nil {
				t.Fatalf("%s removed a job whose former pane may be open (%s): %v", what, directory, err)
			}
		}
	}
	cleaned := r.cli([]string{"clean", "dup"}, "LOOMUX_JOB_AUTO_PRUNE=0")
	want(t, cleaned.code, 1)
	contains(t, cleaned.stderr, "fake locate failed")
	kept("clean")
	want(t, r.cli([]string{"prune"}).code, 0)
	kept("prune")
	if !r.isOpen(pane) {
		t.Fatal("the former copy's pane closed")
	}
}

// locateFailsAfterClose is the fake whose Locate fails for a pane once it was asked to close it.
type locateFailsAfterClose struct {
	*fakes.Provider
	closed map[string]bool
}

func (p *locateFailsAfterClose) ClosePane(id string) error {
	p.closed[id] = true
	return p.Provider.ClosePane(id)
}

func (p *locateFailsAfterClose) Locate(ids provider.IDs, label string) (provider.IDs, error) {
	if p.closed[jsonvalue.Str(ids.Value("pane_id"))] {
		return nil, errors.New("fake locate failed")
	}
	return p.Provider.Locate(ids, label)
}

func TestPruneKeepsAJobWhosePaneCannotBeToldClosedAfterItsClose(t *testing.T) {
	r := newRuns(t)
	pane := r.provider.AddPane(LabelOf("old"), "")
	r.fabricate("old", "done", 3*86400, "pane_id", pane, "workspace_id", "ws1")
	r.jobs.Provider = &locateFailsAfterClose{r.provider, map[string]bool{}}
	want(t, r.cli([]string{"prune"}).code, 0)
	if len(r.calls("close_pane")) != 1 {
		t.Fatalf("prune never closed the expired job's pane: %v", r.calls("close_pane"))
	}
	for _, suffix := range []string{".json", ".log"} {
		if _, err := os.Stat(r.files("old", suffix)); err != nil {
			t.Fatalf("prune removed a job whose pane it could not tell closed (old%s): %v", suffix, err)
		}
	}
}

func TestEveryRecordChangeHoldsTheFormerDirectorysLockToo(t *testing.T) {
	home(t)
	store := &Store{Backend: "fake"}
	dirs := []string{filepath.Join(os.Getenv("XDG_STATE_HOME"), "loomux-job/fake"),
		filepath.Join(os.Getenv("XDG_STATE_HOME"), "mux-job/fake")}
	os.MkdirAll(dirs[0], 0o700)
	os.MkdirAll(dirs[1], 0o700)
	held := make(chan struct{})
	release := make(chan struct{})
	go func() {
		// a runner of the release before the switch: only the former directory's lock
		fd, _ := os.OpenFile(filepath.Join(dirs[1], ".lock"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
		defer fd.Close()
		unix.Flock(int(fd.Fd()), unix.LOCK_EX)
		close(held)
		<-release
	}()
	<-held
	entered := make(chan struct{})
	go func() {
		store.Locked(func() error { close(entered); return nil })
	}()
	select {
	case <-entered:
		t.Fatal("Locked ran while the former directory's lock was held")
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("Locked never ran once the former lock was released")
	}
}

func readRecordAt(directory, name string) *jsonvalue.Object {
	data, err := os.ReadFile(filepath.Join(directory, name+".json"))
	if err != nil {
		return jsonvalue.NewObject()
	}
	value, err := jsonvalue.DecodeString(string(data))
	if object, ok := value.(*jsonvalue.Object); err == nil && ok {
		return object
	}
	return jsonvalue.NewObject()
}
