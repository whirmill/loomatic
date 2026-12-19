package heavy

// test_lane_heavy.py, HeavyTests: the budget, the slot count, the directory, doctor and status.

import (
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// test_lane_budget_override_and_its_fallbacks
func TestLaneBudgetOverrideAndItsFallbacks(t *testing.T) {
	h := newHeavy(t)
	fallback := max(1, int(float64(Cores())/1.5))
	report := h.status("LANE_HEAVY_LANE_BUDGET=9")
	want(t, []any{report["lane_budget"], report["lane_budget_source"]}, []any{9, "LANE_HEAVY_LANE_BUDGET"})
	if _, ok := report["lane_budget_note"]; ok {
		t.Fatal("a note")
	}
	has(t, h.run([]string{"status"}, "LANE_HEAVY_LANE_BUDGET=9").stdout,
		"setup budget about 9 lanes (from LANE_HEAVY_LANE_BUDGET)")
	for _, empty := range []string{"", "  "} {
		report := h.status("LANE_HEAVY_LANE_BUDGET=" + empty)
		want(t, []any{report["lane_budget"], report["lane_budget_source"]}, []any{fallback, "default"})
	}
	for _, bad := range []string{"0", "nine", "2.5"} {
		report := h.status("LANE_HEAVY_LANE_BUDGET=" + bad)
		want(t, []any{report["lane_budget"], report["lane_budget_source"]}, []any{fallback, "default"})
		has(t, report["lane_budget_note"].(string), "LANE_HEAVY_LANE_BUDGET")
	}
	has(t, h.run([]string{"status"}, "LANE_HEAVY_LANE_BUDGET=0").stdout,
		"lane budget: LANE_HEAVY_LANE_BUDGET='0' must be at least 1; using the default")
	want(t, h.run([]string{"true"}, "LANE_HEAVY_LANE_BUDGET=nine").code, 0)
}

// test_a_held_slot_runs_at_once_and_the_command_gets_lane_heavy_slot
func TestAHeldSlotRunsAtOnceAndTheCommandGetsLaneHeavySlot(t *testing.T) {
	h := newHeavy(t)
	show := []string{"sh", "-c", "echo ${LANE_HEAVY_SLOT-None}"}
	holder := h.hold(nil)
	done := h.run(append([]string{"--wait-min", "0"}, show...), "LANE_HEAVY_SLOT=5")
	want(t, []any{done.code, done.stdout}, []any{0, "5\n"})
	os.WriteFile(filepath.Join(h.base, "release"), nil, 0o644)
	waitDone(t, holder, 30*time.Second)
	done = h.run(show)
	want(t, []any{done.code, done.stdout}, []any{0, "1\n"})
}

// test_slot_count_default_and_validation
func TestSlotCountDefaultAndValidation(t *testing.T) {
	h := newHeavy(t)
	want(t, h.status("LANE_HEAVY_MAX=")["max"], math.Max(2, math.RoundToEven(float64(Cores())/4)))
	want(t, len(rows(h.status("LANE_HEAVY_MAX=3"), "slots")), 3)
	want(t, h.status("LANE_HEAVY_MAX=3")["lane_budget"], max(1, int(float64(Cores())/1.5)))
	for _, bad := range []string{"0", "two"} {
		done := h.run([]string{"true"}, "LANE_HEAVY_MAX="+bad)
		want(t, done.code, 2)
		has(t, done.stderr, "LANE_HEAVY_MAX")
	}
	want(t, h.run([]string{"--wait-min", "x", "true"}).code, 2)
	want(t, h.run(nil).code, 2)
	h.hold(nil, "LANE_HEAVY_MAX=2")
	h.hold(nil, "LANE_HEAVY_MAX=2")
	var slots [][]any
	for _, row := range rows(h.status(), "slots") {
		slots = append(slots, []any{row["slot"], row["busy"]})
	}
	want(t, slots, [][]any{{1, true}, {2, true}})
}

// test_the_slot_directory_ignores_tmpdir
func TestTheSlotDirectoryIgnoresTmpdir(t *testing.T) {
	h := newHeavy(t)
	for _, tmpdir := range []string{filepath.Join(h.base, "a"), filepath.Join(h.base, "b")} {
		t.Setenv("TMPDIR", tmpdir)
		t.Setenv("LANE_HEAVY_DIR", "")
		directory, source := stateDir()
		want(t, []string{directory, source}, []string{defaultDir(), "default"})
	}
	h.hold(nil, "TMPDIR="+filepath.Join(h.base, "a"))
	marker := filepath.Join(h.base, "ran")
	done := h.run([]string{"--wait-min", "0", "touch", marker}, "TMPDIR="+filepath.Join(h.base, "b"))
	want(t, done.code, 75)
	if exists(marker) {
		t.Fatal("it ran")
	}
}

// test_an_unusable_or_unsafe_directory_is_refused_without_running
func TestAnUnusableOrUnsafeDirectoryIsRefusedWithoutRunning(t *testing.T) {
	h := newHeavy(t)
	marker := filepath.Join(h.base, "ran")
	file := filepath.Join(h.base, "file")
	os.WriteFile(file, nil, 0o644)
	for path, message := range map[string]string{filepath.Join(file, "sub"): "cannot use the slot directory",
		file: "is not a directory"} {
		done := h.run([]string{"touch", marker}, "LANE_HEAVY_DIR="+path)
		want(t, done.code, 2)
		has(t, done.stderr, message)
		if exists(marker) {
			t.Fatal("it ran")
		}
	}
	has(t, h.run([]string{"true"}, "LANE_HEAVY_DIR="+filepath.Join(file, "sub")).stderr,
		"set LANE_HEAVY_DIR to a directory every session can write")
	link := filepath.Join(h.base, "link")
	os.Symlink(h.base, link)
	if _, err := slotDirAt(link, "default", true); err == nil || !strings.Contains(err.Error(), "is a symlink") {
		t.Fatalf("a symlinked default accepted: %v", err)
	}
	if got, err := slotDirAt(link, "LANE_HEAVY_DIR", true); err != nil || got != link {
		t.Fatalf("an explicit symlink refused: %v", err)
	}
}

// test_doctor_warns_about_spotlight_and_never_changes_it
func TestDoctorWarnsAboutSpotlightAndNeverChangesIt(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Spotlight is macOS only")
	}
	h := newHeavy(t)
	on := h.run([]string{"doctor", h.base}, "FAKE_SPOTLIGHT=Indexing enabled.")
	want(t, on.code, 1)
	for _, part := range []string{"warning: Spotlight indexes /Volumes/Example Disk",
		"sudo mdutil -i off '/Volumes/Example Disk'", "sudo mdutil -X '/Volumes/Example Disk'",
		"sudo mdutil -i on '/Volumes/Example Disk'", "never runs these"} {
		has(t, on.stdout, part)
	}
	off := h.run([]string{"doctor"}, "FAKE_SPOTLIGHT=Indexing and searching disabled.")
	want(t, []any{off.code, off.stdout}, []any{0, "ok: Spotlight indexing is off for /Volumes/Example Disk\n"})
	unknown := h.run([]string{"doctor"}, "FAKE_SPOTLIGHT=Error: unknown indexing state.")
	want(t, unknown.code, 0)
	has(t, unknown.stdout, "unknown: cannot tell")
	system := h.run([]string{"doctor"}, "FAKE_SPOTLIGHT=Indexing enabled.", "FAKE_MOUNT=/System/Volumes/Data")
	want(t, system.code, 1)
	has(t, system.stdout, "Search Privacy")
	lacks(t, system.stdout, "sudo mdutil")
	data, _ := os.ReadFile(h.log)
	var mdutil, df int
	for _, call := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		switch {
		case strings.HasPrefix(call, "mdutil "):
			mdutil++
			if !strings.HasPrefix(call, "mdutil -s ") {
				t.Fatal(call)
			}
		case strings.HasPrefix(call, "df "):
			df++
		}
	}
	if mdutil == 0 || df == 0 {
		t.Fatal(string(data))
	}
}

// test_status_and_run_spawn_no_df_or_mdutil
func TestStatusAndRunSpawnNoDfOrMdutil(t *testing.T) {
	h := newHeavy(t)
	os.WriteFile(h.log, nil, 0o644)
	report := h.status("FAKE_SPOTLIGHT=Indexing enabled.")
	want(t, report["spotlight"], nil)
	text := h.run([]string{"status"}, "FAKE_SPOTLIGHT=Indexing enabled.")
	want(t, text.code, 0)
	lacks(t, text.stdout, "spotlight:")
	want(t, h.run([]string{"true"}, "FAKE_SPOTLIGHT=Indexing enabled.").code, 0)
	data, _ := os.ReadFile(h.log)
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "df ") || strings.HasPrefix(line, "mdutil ") {
			t.Fatalf("status/run spawned %s", line)
		}
	}
}
