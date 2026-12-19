package heavy

// tools/mux/tests/tools/test_heavy_guard.py: the suite's guard on the machine's real slot directory. Go has no audit
// hook: the guard is the package's own (refuseRealDefault, installed by TestMain in the tests and in every lane-heavy
// they run), checked before any access.

import (
	"os"
	"path/filepath"
	"testing"
)

// test_the_guard_records_every_access_inside_its_directory_and_nothing_else
func TestTheGuardRefusesOnlyTheRealDirectory(t *testing.T) {
	base := t.TempDir()
	for _, path := range []string{filepath.Join(base, filepath.Base(realDefault())), base,
		realDefault() + "-not", filepath.Dir(realDefault())} {
		if err := refuseRealDefault(path); err != nil {
			t.Fatalf("%s refused: %v", path, err)
		}
	}
	for _, path := range []string{realDefault(), realDefault() + "/", "/tmp/./" + filepath.Base(realDefault())} {
		err := refuseRealDefault(path)
		if err == nil {
			t.Fatalf("%s allowed", path)
		}
		has(t, err.Error(), "LANE_HEAVY_DIR")
	}
}

// test_the_suite_guards_the_machines_default_directory
func TestTheSuiteGuardsTheMachinesDefaultDirectory(t *testing.T) {
	if guard == nil {
		t.Fatal("no guard installed")
	}
	if _, err := slotDirAt(realDefault(), "default", false); err == nil {
		t.Fatal("the real directory was let through")
	}
}

// test_a_test_that_touches_the_default_directory_fails
func TestATestThatTouchesTheDefaultDirectoryFails(t *testing.T) {
	h := onlyCase(t)
	h.env = withoutKey(withoutKey(h.env, "LANE_HEAVY_DIR"), "LOOMATIC_TEST_CONSTANTS")
	_, before := os.Lstat(realDefault())
	for _, args := range [][]string{{"status", "--json"}, {"--wait-min", "0", "true"}} {
		done := h.run(args)
		want(t, done.code, 2)
		has(t, done.stderr, "the test touched the machine's real lane-heavy slot directory")
	}
	_, after := os.Lstat(realDefault())
	want(t, os.IsNotExist(after), os.IsNotExist(before)) // not created by the refused runs
	own := h.run([]string{"status", "--json"}, "LANE_HEAVY_DIR="+h.dir)
	want(t, own.code, 0)
}
