package heavy

// test_lane_heavy.py, CpuSampleTests and HermeticGuardTests.

import (
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

const procStatBefore = "cpu  1000 100 500 8000 400 0 50 0 0 0\ncpu0 500 50 250 4000 200 0 25 0 0 0\nintr 12345\n"
const procStatAfter = "cpu  1400 100 700 8200 500 0 100 0 50 0\ncpu0 700 50 350 4100 250 0 50 0 25 0\n"
const iostatText = "      cpu    load average\n us sy id   1m   5m   15m\n  6  5 89  2.09 2.46 2.43\n" +
	" 96  3  1  2.09 2.46 2.43\n"

// cpuReport is the in-process report with the injected sampler, the constants given set.
func cpuReport(t *testing.T, sampler func(float64) (*float64, string), constants string) *jsonvalue.Object {
	inProcess(t, filepath.Join(t.TempDir(), "heavy"), constants)
	os.Unsetenv("LANE_HEAVY_MAX")
	report, err := Deps{Sampler: sampler}.statusReport(false, true)
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func sample(value float64) *float64 { return &value }

// test_proc_stat_busy_is_the_total_minus_idle_and_iowait
func TestProcStatBusyIsTheTotalMinusIdleAndIowait(t *testing.T) {
	busy := procStatBusy(procStatBefore, procStatAfter)
	if busy == nil || math.Abs(*busy-100.0*650/950) > 1e-7 {
		t.Fatal(busy)
	}
	if procStatBusy("intr 1\n", procStatAfter) != nil || procStatBusy(procStatAfter, procStatAfter) != nil {
		t.Fatal("a value without a cpu line or elapsed time")
	}
}

// test_iostat_busy_reads_the_window_row_not_the_since_boot_row
func TestIostatBusyReadsTheWindowRowNotTheSinceBootRow(t *testing.T) {
	if busy := iostatBusy(iostatText); busy == nil || *busy != 99.0 {
		t.Fatal(busy)
	}
	oneRow := strings.Join(strings.Split(iostatText, "\n")[:3], "\n")
	for _, text := range []string{oneRow, "iostat: no such option\n",
		strings.Replace(iostatText, " 96  3  1 ", " 96  3  x ", 1)} {
		if iostatBusy(text) != nil {
			t.Fatalf("a value from %q", text)
		}
	}
}

// test_status_report_carries_the_injected_sample
func TestStatusReportCarriesTheInjectedSample(t *testing.T) {
	var windows []float64
	report := cpuReport(t, func(window float64) (*float64, string) {
		windows = append(windows, window)
		return sample(42.04), ""
	}, "{}")
	want(t, windows, []float64{1.0})
	want(t, jsonvalue.Dump(report.Value("cpu_busy_pct")), "42.0")
	if report.Has("cpu_note") || len(report.Value("load").([]any)) != 3 {
		t.Fatal(jsonvalue.Dump(report))
	}
	tuned := cpuReport(t, func(window float64) (*float64, string) {
		windows = append(windows, window)
		return sample(5), ""
	}, `{"mux_heavy.CPU_SAMPLE_S": 2}`)
	want(t, []any{windows[len(windows)-1], jsonvalue.Dump(tuned.Value("cpu_sample_s"))}, []any{2.0, "2.0"})
}

// test_a_failed_or_disabled_sample_reports_none_with_a_note
func TestAFailedOrDisabledSampleReportsNoneWithANote(t *testing.T) {
	failed := cpuReport(t, func(float64) (*float64, string) { return nil, "sampling failed: boom" }, "{}")
	want(t, []any{failed.Value("cpu_busy_pct"), failed.Value("cpu_note")}, []any{nil, "sampling failed: boom"})
	var called []float64
	off := cpuReport(t, func(window float64) (*float64, string) {
		called = append(called, window)
		return sample(1), ""
	}, `{"mux_heavy.CPU_SAMPLE_S": 0}`)
	want(t, []any{len(called), off.Value("cpu_busy_pct"), off.Value("cpu_note")}, []any{0, nil, "sampling off"})
}

// test_status_text_and_json_report_the_cpu_as_information_only
func TestStatusTextAndJSONReportTheCPUAsInformationOnly(t *testing.T) {
	h := newHeavy(t)
	report := h.status()
	for _, key := range []string{"cpu_busy_pct", "load"} {
		if _, ok := report[key]; !ok {
			t.Fatal(key)
		}
	}
	has(t, h.run([]string{"status"}).stdout,
		"cpu: not sampled (sampling off) (shown only: lane start does not read the load or the CPU)")
	inProcess(t, h.dir, "{}")
	var out strings.Builder
	d := Deps{Stdout: &out, Sampler: func(float64) (*float64, string) { return sample(95), "" }}
	if err := d.status(false); err != nil {
		t.Fatal(err)
	}
	window := "1"
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("no sampler window here")
	}
	has(t, out.String(), "cpu: 95% busy ("+window+" s sample) (shown only: lane start does not read the load or the CPU)")
	lacks(t, out.String(), "open no new lane")
	has(t, out.String(), "live: not counted")
}

// test_the_gate_runs_every_test_with_its_own_slot_directory: gokit.Main gives every Go test package a slot directory
// in the run's temporary home (and gokit's own tests check it drops a caller's LANE_HEAVY_*).
func TestTheGateRunsEveryTestWithItsOwnSlotDirectory(t *testing.T) {
	home := os.Getenv("LOOMATIC_TEST_HOME")
	if home == "" || os.Getenv("LANE_HEAVY_DIR") != filepath.Join(home, "lane-heavy") {
		t.Fatalf("LANE_HEAVY_DIR=%q, LOOMATIC_TEST_HOME=%q", os.Getenv("LANE_HEAVY_DIR"), home)
	}
	if os.Getenv(SlotEnv) != "" || os.Getenv(ThreadsEnv) != "" {
		t.Fatal("a caller's slot leaked in")
	}
}

// test_every_test_that_runs_the_real_tool_sets_a_directory: every Go test file that runs lane-heavy as a process
// (heavyTool) builds its environment on a fixture that sets LANE_HEAVY_DIR.
func TestEveryTestThatRunsTheRealToolSetsADirectory(t *testing.T) {
	files, _ := filepath.Glob("*_test.go")
	var users []string
	for _, file := range files {
		data, _ := os.ReadFile(file)
		if strings.Contains(string(data), "heavyTool"+"+") {
			users = append(users, file)
			if !strings.Contains(string(data), `"LANE_HEAVY_DIR="+h.dir`) {
				t.Errorf("%s runs lane-heavy without its own LANE_HEAVY_DIR", file)
			}
		}
	}
	want(t, users, []string{"fixture_test.go"})
	labels, _ := os.ReadFile("labels_test.go")
	has(t, string(labels), `"LANE_HEAVY_DIR="+l.dir`)
}
