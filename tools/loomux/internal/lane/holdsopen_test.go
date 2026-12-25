package lane

import (
	"os"
	"path/filepath"
	"testing"
)

// holdsOpen (holdsopen_{darwin,linux}_test.go) tells a file a process holds open from one it does not, and fails
// loudly, never a silent "not held", when it cannot tell (#523).
func TestHoldsOpenTellsHeldFromNotHeldAndFailsWhenItCannotTell(t *testing.T) {
	osTest(t, "it lists this process's open files (lsof on macOS, /proc on Linux)")
	held := filepath.Join(t.TempDir(), "held")
	file, err := os.Create(held)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := holdsOpen(os.Getpid(), held); !ok || err != nil {
		t.Errorf("an open file: %v %v", ok, err)
	}
	file.Close()
	if ok, err := holdsOpen(os.Getpid(), held); ok || err != nil {
		t.Errorf("a closed file: %v %v", ok, err)
	}
	if ok, err := holdsOpen(os.Getpid(), filepath.Join(t.TempDir(), "missing")); ok || err == nil {
		t.Errorf("a missing path: %v %v", ok, err)
	}
}
