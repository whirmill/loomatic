package service

// The loomux rename's state directories (#310): a service recorded under the former mux-service/<backend> (started
// before the switch) stays listed and stoppable after new services are recorded under loomux-service/<backend>; its
// record is updated where it is, a new start writes under loomux-service, and a name under both is loomux-service's.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestAServiceOfTheFormerStateDirectoryStaysListedAndStoppableBesideNewOnes(t *testing.T) {
	root := home(t)
	entry := testEntry
	entry.StateParts = []string{"loomux-service", "fake"}
	svc, _, out := serviceOf(t, entry)
	current := filepath.Join(root, "state/loomux-service/fake")
	former := filepath.Join(root, "state/mux-service/fake")
	mustStart(t, svc, root, "web", []string{"sleep", "60"}, startOptions{})
	// what the release before the switch left: its records under mux-service, none under loomux-service
	os.MkdirAll(filepath.Dir(former), 0o755)
	if err := os.Rename(current, former); err != nil {
		t.Fatal(err)
	}
	mustStart(t, svc, root, "api", []string{"sleep", "60"}, startOptions{})
	if _, err := os.Stat(filepath.Join(current, "api.json")); err != nil {
		t.Fatalf("a new start is written under loomux-service: %v", err)
	}
	if _, err := os.Stat(filepath.Join(former, "api.json")); err == nil {
		t.Fatal("a new start is never written under the former directory")
	}
	want(t, svc.Store.Names(), []string{"api", "web"})
	out.take()
	svc.List()
	listed, _ := out.take()
	for _, name := range []string{"api\t", "web\t"} {
		if !strings.Contains(listed, name) {
			t.Fatalf("list misses %q: %s", name, listed)
		}
	}
	want(t, svc.Stop([]string{"web"}), 0)
	stopped := readRecordAt(t, former, "web")
	if !strings.Contains(stopped, `"stopped_at"`) {
		t.Fatalf("the former record is updated where it is: %s", stopped)
	}
	if _, err := os.Stat(filepath.Join(current, "web.json")); err == nil {
		t.Fatal("a stop never copies a former record under loomux-service")
	}
	// the stopped former service started again: its new record under loomux-service, the former one gone
	mustStart(t, svc, root, "web", []string{"sleep", "60"}, startOptions{})
	if _, err := os.Stat(filepath.Join(current, "web.json")); err != nil {
		t.Fatalf("the new start is under loomux-service: %v", err)
	}
	if _, err := os.Stat(filepath.Join(former, "web.json")); err == nil {
		t.Fatal("the replaced former record is left")
	}
	// a name under both: loomux-service's record, listed once
	os.WriteFile(filepath.Join(former, "api.json"), []byte(`{"backend": "fake", "command": ["former"]}`), 0o644)
	want(t, svc.Store.Names(), []string{"api", "web"})
	if command := svc.Store.Read("api").Value("command"); command == nil || strings.Contains(readRecordAt(t, current, "api"), "former") {
		t.Fatalf("the loomux record wins: %v", command)
	}
	want(t, svc.Stop([]string{"api", "web"}), 0)
}

func TestEveryServiceLockIsTheFormerDirectorysToo(t *testing.T) {
	root := home(t)
	store := NewStore(true, "loomux-service", "fake")
	former := filepath.Join(root, "state/mux-service/fake")
	os.MkdirAll(former, 0o755)
	os.MkdirAll(filepath.Join(root, "state/loomux-service/fake"), 0o755) // new records exist too
	for _, test := range []struct {
		file string
		take func(fn func() error) error
	}{
		{".lock", store.Locked},
		{".svc.lock", store.Lock(".svc.lock")},
	} {
		held := make(chan struct{})
		release := make(chan struct{})
		go func() {
			// a runner or command of the release before the switch: only the former directory's lock
			fd, _ := os.OpenFile(filepath.Join(former, test.file), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
			defer fd.Close()
			unix.Flock(int(fd.Fd()), unix.LOCK_EX)
			close(held)
			<-release
		}()
		<-held
		entered := make(chan struct{})
		go test.take(func() error { close(entered); return nil })
		select {
		case <-entered:
			t.Fatalf("%s: taken while the former directory's lock was held", test.file)
		case <-time.After(300 * time.Millisecond):
		}
		close(release)
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: never taken once the former lock was released", test.file)
		}
	}
	fd, _ := os.OpenFile(filepath.Join(former, ".web.operation.lock"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	defer fd.Close()
	unix.Flock(int(fd.Fd()), unix.LOCK_EX)
	err := store.Operation("web", func() error { return nil })
	if err == nil || !strings.Contains(err.Error(), "another start, stop or restart is in progress") {
		t.Fatalf("an operation of the release before the switch is in progress: %v", err)
	}
}

func readRecordAt(t *testing.T, directory, name string) string {
	t.Helper()
	data, _ := os.ReadFile(filepath.Join(directory, name+".json"))
	return string(data)
}
