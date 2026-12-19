package shared

// The ps halves of test_mux_service_generic.py's test_a_zombie_runner_counts_as_dead and
// test_a_ps_failure_conservatively_counts_as_alive: PidIdentity over a stand-in ps.

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestMain(m *testing.M) {
	if report := os.Getenv(detachChild); report != "" { // state_test.go's detached child, not a test run
		os.Exit(detachedChild(report))
	}
	os.Exit(gokit.Main(m))
}

// fakePS puts a ps running script first on PATH.
func fakePS(t *testing.T, script string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ps"), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
}

func TestPidIdentityOfAZombie(t *testing.T) {
	fakePS(t, `echo "Z+   Mon Dec  7 02:00:10 2026"`)
	alive, started := PidIdentity(os.Getpid())
	if alive || started != "" {
		t.Fatalf("a zombie: %v %q", alive, started)
	}
}

func TestPidIdentityWhenPsFails(t *testing.T) {
	t.Run("oserror", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir()) // no ps
		alive, started := PidIdentity(os.Getpid())
		if !alive || started != "" {
			t.Fatalf("ps missing: %v %q", alive, started)
		}
	})
	t.Run("timeout", func(t *testing.T) {
		fakePS(t, "exec sleep 5")
		saved := psTimeout
		psTimeout = 200 * time.Millisecond
		t.Cleanup(func() { psTimeout = saved })
		alive, started := PidIdentity(os.Getpid())
		if !alive || started != "" {
			t.Fatalf("ps timed out: %v %q", alive, started)
		}
	})
}
