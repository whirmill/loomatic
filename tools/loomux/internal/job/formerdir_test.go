package job

// The loomux rename's state directories (#310): a job recorded under the former mux-job/<provider> (started before the
// switch) stays listed, waitable and stoppable after new jobs are recorded under loomux-job/<provider>; its record is
// updated where it is, a new run is always written under loomux-job, and a name recorded under both is loomux-job's.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tools/loomux/internal/pyjson"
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
	if state := pyjson.Str(readRecordAt(former, "before").Value("state")); state != "stopped" {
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

func readRecordAt(directory, name string) *pyjson.Object {
	data, err := os.ReadFile(filepath.Join(directory, name+".json"))
	if err != nil {
		return pyjson.NewObject()
	}
	value, err := pyjson.Loads(string(data))
	if object, ok := value.(*pyjson.Object); err == nil && ok {
		return object
	}
	return pyjson.NewObject()
}
