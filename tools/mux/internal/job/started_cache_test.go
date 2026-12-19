package job

// The runner start-time cache (review A6 of PR #323): safe for concurrent callers (run under -race), a failed read
// ("": ps could not tell) is read again, and a kept start time expires, so a long-lived caller sees a reused PID.

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestPidStartedIsSafeForConcurrentCallers(t *testing.T) {
	var callers sync.WaitGroup
	for range 8 {
		callers.Add(1)
		go func() {
			defer callers.Done()
			for range 5 {
				PidStarted(int64(os.Getpid()))
			}
		}()
	}
	callers.Wait()
}

func TestPidStartedKeepsNoFailedReadAndExpires(t *testing.T) {
	self := int64(os.Getpid())
	clear(startedCache)                                   // what an earlier test kept of this process
	t.Setenv("PATH", filepath.Join(t.TempDir(), "empty")) // no ps: the read fails
	if got := PidStarted(self); got != "" {
		t.Fatalf("without ps: %q", got)
	}
	t.Setenv("PATH", "/bin:/usr/bin")
	started := PidStarted(self)
	if started == "" {
		t.Fatal("a failed read was kept: ps answers now")
	}
	t.Setenv("PATH", filepath.Join(t.TempDir(), "empty"))
	if got := PidStarted(self); got != started {
		t.Fatalf("within the cache: %q, want %q", got, started)
	}
	time.Sleep(2100 * time.Millisecond) // past StartedCacheS (2 s)
	if got := PidStarted(self); got != "" {
		t.Fatalf("past the cache it reads again (no ps: \"\"), got the kept %q", got)
	}
}
