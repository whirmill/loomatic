package app

import (
	"os"
	"path/filepath"
	"testing"
)

// PinPathRefused fails closed when the home cannot be resolved (a symlink loop, a permission error), as the Python's
// Path.resolve() raising refuses: a target whose spelling cannot be checked against the resolved home is not run.
func TestPinPathRefusedFailsClosedOnAnUnresolvableHome(t *testing.T) {
	base := tempHome(t)
	home := filepath.Join(base, "loop")
	if err := os.Symlink(home, home); err != nil {
		t.Fatal(err)
	}
	a := newTestApp(t, fixtureRepo(t), home, false, nil)
	target := filepath.Join(base, "elsewhere/cpython/bin/python3")
	if !a.PinPathRefused(target) {
		t.Errorf("PinPathRefused(%s) on a home that does not resolve (a symlink loop) = false, want true", target)
	}
	// A home that does not exist yet still resolves as far as it can (no refusal for that alone).
	a = newTestApp(t, fixtureRepo(t), filepath.Join(base, "missing"), false, nil)
	if a.PinPathRefused(target) {
		t.Errorf("PinPathRefused(%s) on a missing home = true, want false", target)
	}
}
