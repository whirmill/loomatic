package heavy

// test_lane_heavy.py, HeavyTests: atomic records, the in-process report, and status only observing.

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// inProcess sets the fixture's slot settings in this process's environment, a caller's LANE_HEAVY_* left out.
func inProcess(t *testing.T, dir string, constants string) {
	for _, entry := range os.Environ() {
		if key, _, _ := strings.Cut(entry, "="); strings.HasPrefix(key, "LANE_HEAVY_") {
			t.Setenv(key, "")
			os.Unsetenv(key)
		}
	}
	t.Setenv("LANE_HEAVY_DIR", dir)
	t.Setenv("LANE_HEAVY_MAX", "1")
	t.Setenv("LOOMATIC_TEST_CONSTANTS", constants)
}

// test_slot_json_writes_skip_fsync_but_stay_atomic
func TestSlotJSONWritesSkipFsyncButStayAtomic(t *testing.T) {
	h := newHeavy(t)
	inProcess(t, h.dir, `{"mux_heavy.NICE": 0, "mux_heavy.POLL_S": 0.02}`) // NICE 0: this test process stays as is
	var written []string
	saved := writeJSON
	t.Cleanup(func() { writeJSON = saved })
	writeJSON = func(path string, data any, fsync bool) error {
		if fsync {
			t.Errorf("mux_heavy must not fsync /tmp slot JSON: %s", path)
		}
		written = append(written, filepath.Base(path))
		return saved(path, data, fsync) // shared.ReplaceFile: a temporary file renamed over the record
	}
	d := Deps{Stdout: io.Discard, Stderr: io.Discard}
	if code, err := d.run([]string{"true"}); code != 0 || err != nil {
		t.Fatal(code, err)
	}
	fd, err := tryLock(filepath.Join(h.dir, "slot-1.lock"))
	if err != nil || fd < 0 {
		t.Fatal("no lock", err)
	}
	code, err := d.run([]string{"--wait-min", "0.001", "true"})
	closeFd(fd)
	if code != exTempfail || err != nil {
		t.Fatal(code, err)
	}
	has(t, strings.Join(written, " "), "slot-1.json")
	has(t, strings.Join(written, " "), fmt.Sprintf("%d.json", os.Getpid()))
}

// test_heavy_report_runs_in_process_unless_its_bin_constant_is_set (the heavy half: the in-process report; the
// HEAVY_BIN subprocess fallback is mux_lane.api's, ported with the lane engine)
func TestHeavyReportRunsInProcess(t *testing.T) {
	h := newHeavy(t)
	inProcess(t, h.dir, "{}")
	t.Setenv("LANE_HEAVY_MAX", "3")
	t.Setenv("LANE_HEAVY_LANE_BUDGET", "7")
	t.Setenv("PATH", "/nonexistent") // a spawned df, mdutil or iostat would fail the report's fields
	report, err := StatusReport(nil, false)
	if err != nil {
		t.Fatal(err)
	}
	want(t, []any{report.Value("dir"), report.Value("max"), report.Value("lane_budget"),
		report.Value("lane_budget_source"), report.Value("spotlight")},
		[]any{h.dir, 3, 7, "LANE_HEAVY_LANE_BUDGET", nil})
	if report.Has("live") || report.Has("cpu_busy_pct") {
		t.Fatal("live or cpu fields not asked for", jsonvalue.Dump(report))
	}
	counted, err := StatusReport(func() *jsonvalue.Object { return jsonvalue.NewObject("lanes", int64(2)) }, false)
	if err != nil {
		t.Fatal(err)
	}
	want(t, jsonvalue.Dump(counted.Value("live")), `{"lanes": 2}`)
}

// test_a_slot_record_with_an_out_of_range_pid_is_not_busy
func TestASlotRecordWithAnOutOfRangePidIsNotBusy(t *testing.T) {
	h := newHeavy(t)
	os.MkdirAll(h.dir, 0o700)
	os.WriteFile(filepath.Join(h.dir, "slot-1.json"),
		[]byte(`{"pid": 1000000000000000000000000000000, "command": "x", "started": 0}`), 0o644)
	big, _ := jsonvalue.DecodeString("1000000000000000000000000000000")
	if alive(big) {
		t.Fatal("alive")
	}
	inProcess(t, h.dir, "{}")
	report, err := StatusReport(nil, false)
	if err != nil {
		t.Fatal(err)
	}
	want(t, jsonvalue.Dump(report.Value("slots").([]any)[0].(*jsonvalue.Object).Value("busy")), "false")
	done := h.run([]string{"status", "--json"})
	want(t, done.code, 0)
	want(t, rows(h.status(), "slots")[0]["busy"], false)
}

func tree(t *testing.T, root string) []string {
	var names []string
	filepath.Walk(root, func(path string, _ os.FileInfo, _ error) error {
		if path != root {
			names = append(names, filepath.Base(path))
		}
		return nil
	})
	sort.Strings(names)
	return names
}

// test_status_only_observes
func TestStatusOnlyObserves(t *testing.T) {
	h := newHeavy(t)
	os.MkdirAll(filepath.Join(h.dir, "waiting"), 0o700)
	gone := deadPID()
	record := func(path string, pid int, command string, age float64) {
		os.WriteFile(path, []byte(fmt.Sprintf(`{"pid": %d, "command": %q, "started": %f}`, pid, command,
			now()-age)), 0o644)
	}
	staleSlot := filepath.Join(h.dir, "slot-1.json")
	record(staleSlot, gone, "killed", 5)
	record(filepath.Join(h.dir, "slot-3.json"), gone, "killed too", 0)
	staleMarker := filepath.Join(h.dir, "waiting", fmt.Sprintf("%d.json", gone))
	record(staleMarker, gone, "gave up", 0)
	liveMarker := filepath.Join(h.dir, "waiting", fmt.Sprintf("%d.json", os.Getpid()))
	record(liveMarker, os.Getpid(), "waits", 0)
	before := tree(t, h.dir)
	report := h.status()
	var slots [][]any
	for _, row := range rows(report, "slots") {
		stale, _ := row["stale"].(bool)
		slots = append(slots, []any{row["slot"], row["busy"], stale})
	}
	want(t, slots, [][]any{{1, false, true}, {3, false, true}})
	want(t, rows(report, "waiting")[0]["command"], "waits")
	want(t, len(rows(report, "waiting")), 1)
	want(t, rows(report, "stale_waiting")[0]["command"], "gave up")
	text := h.run([]string{"status"}).stdout
	has(t, text, "slots: 0/1 busy")
	has(t, text, fmt.Sprintf("slot 1  free (stale record of exited pid %d", gone))
	has(t, text, "stale: 1 waiting marker(s) of exited processes")
	want(t, tree(t, h.dir), before)
	// In-process: no lock, no removal, no CPU sample, whatever status finds.
	inProcess(t, h.dir, `{"mux_heavy.CPU_SAMPLE_S": 0}`)
	var out strings.Builder
	d := Deps{Stdout: &out, Stderr: io.Discard,
		Sampler: func(float64) (*float64, string) { t.Fatal("status sampled this machine's CPU"); return nil, "" }}
	if err := d.status(true); err != nil {
		t.Fatal(err)
	}
	has(t, out.String(), fmt.Sprintf(`"pid": %d`, gone))
	want(t, tree(t, h.dir), before)
	// The owners clean up.
	want(t, h.run([]string{"true"}).code, 0)
	if exists(staleSlot) {
		t.Fatal("the stale record stayed")
	}
	h.hold(nil)
	want(t, h.run([]string{"--wait-min", "0.005", "true"}).code, 75)
	if exists(staleMarker) || !exists(liveMarker) {
		t.Fatal("markers")
	}
}
