package heavy

// A command that crashes releases its slot once (review A8 of PR #323): the slot's descriptor is closed at one
// place, never again by the deferred release (its number may be another file's by then).

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestACrashedCommandClosesItsSlotOnce(t *testing.T) {
	h := newHeavy(t)
	env, err := gokit.Constants(h.env, map[string]any{"mux_heavy.NICE": 0}) // in this process: never renice it
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		t.Setenv(key, value)
	}
	os.Unsetenv(SlotEnv)
	closes := map[int]int{}
	original := closeSlot
	closeSlot = func(fd int) error { closes[fd]++; return original(fd) }
	t.Cleanup(func() { closeSlot = original })
	var stdout, stderr bytes.Buffer
	code := Main([]string{"--", "sh", "-c", "kill -SEGV $$"}, Deps{Stdout: &stdout, Stderr: &stderr})
	if code != 128+11 {
		t.Fatalf("code %d: %s", code, stderr.String())
	}
	if len(closes) != 1 {
		t.Fatalf("slot descriptors closed: %v", closes)
	}
	for fd, count := range closes {
		if count != 1 {
			t.Fatalf("slot descriptor %d closed %d times", fd, count)
		}
	}
	if h.busy() != 0 {
		t.Fatal("the slot is still held")
	}
}
