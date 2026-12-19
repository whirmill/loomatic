package heavy

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
	"golang.org/x/sys/unix"
)

// Deps are lane-heavy's outside world.
type Deps struct {
	Stdout, Stderr io.Writer
	// Live is this machine's live lane count for status ({"lanes": N}; nil result: cannot count); nil: the lane
	// engine is not here.
	Live func() *jsonvalue.Object
	// Sampler stands in for the CPU sample (busy percentage or nil, why not).
	Sampler func(window float64) (*float64, string)
	// Provider is the provider a queued notice goes through (nil: provider.New).
	Provider func(name string) provider.Provider
}

// procStatBusy is the busy percentage between two reads of /proc/stat (Linux).
func procStatBusy(before, after string) *float64 {
	ticks := func(text string) (int64, int64, bool) {
		for _, line := range strings.Split(text, "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 5 && fields[0] == "cpu" {
				var values []int64
				for _, field := range fields[1:min(len(fields), 9)] {
					value, err := strconv.ParseInt(field, 10, 64)
					if err != nil {
						return 0, 0, false
					}
					values = append(values, value)
				}
				var total int64
				for _, value := range values {
					total += value
				}
				idle := values[3]
				if len(values) > 4 {
					idle += values[4]
				}
				return total, idle, true
			}
		}
		return 0, 0, false
	}
	totalA, idleA, okA := ticks(before)
	totalB, idleB, okB := ticks(after)
	if !okA || !okB {
		return nil
	}
	total, idle := totalB-totalA, idleB-idleA
	if total <= 0 || idle < 0 {
		return nil
	}
	busy := math.Max(0, math.Min(100, 100*float64(total-idle)/float64(total)))
	return &busy
}

// iostatBusy is 100 - id of the last row of `iostat -n 0 -c 2 -w N` (macOS).
func iostatBusy(text string) *float64 {
	var rows [][]string
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) != "" {
			rows = append(rows, strings.Fields(line))
		}
	}
	for index, header := range rows {
		column, us := -1, false
		for at, name := range header {
			if name == "id" && column < 0 {
				column = at
			}
			us = us || name == "us"
		}
		if column < 0 || !us {
			continue
		}
		var data [][]string
		for _, row := range rows[index+1:] {
			if len(row) == len(header) {
				data = append(data, row)
			}
		}
		if len(data) < 2 {
			return nil
		}
		idle, err := shared.PyFloat(data[len(data)-1][column])
		if err != nil {
			return nil
		}
		busy := math.Max(0, math.Min(100, 100-idle))
		return &busy
	}
	return nil
}

// cpuSample is the busy percentage over window seconds and why it is nil; never fails.
func cpuSample(window float64) (*float64, string) {
	switch runtime.GOOS {
	case "linux":
		before, err := os.ReadFile("/proc/stat")
		if err != nil {
			return nil, "sampling failed: " + shared.OSErrorText(err)
		}
		time.Sleep(time.Duration(window * float64(time.Second)))
		after, err := os.ReadFile("/proc/stat")
		if err != nil {
			return nil, "sampling failed: " + shared.OSErrorText(err)
		}
		if busy := procStatBusy(string(before), string(after)); busy != nil {
			return busy, ""
		}
		return nil, "/proc/stat had no usable cpu line"
	case "darwin":
		seconds := max(1, int(math.RoundToEven(window)))
		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(seconds+10)*time.Second)
		defer cancel()
		var out bytes.Buffer
		command := exec.CommandContext(ctx, "iostat", "-n", "0", "-c", "2", "-w", strconv.Itoa(seconds))
		command.Stdout = &out
		err := command.Run()
		code := 0
		if command.ProcessState != nil {
			code = command.ProcessState.ExitCode()
		} else if err != nil {
			return nil, "sampling failed: " + shared.OSErrorText(err)
		}
		var busy *float64
		if code == 0 {
			busy = iostatBusy(out.String())
		}
		if busy != nil {
			return busy, ""
		}
		return nil, fmt.Sprintf("iostat gave no CPU row (exit %d)", code)
	}
	return nil, "no CPU sampler on " + runtime.GOOS
}

func (d Deps) cpuFields(report *jsonvalue.Object) {
	window := math.Max(0, shared.ConstantFloat("mux_heavy.CPU_SAMPLE_S", cpuSampleS))
	var busy *float64
	why := "sampling off"
	if window != 0 {
		sampler := d.Sampler
		if sampler == nil {
			sampler = cpuSample
		}
		busy, why = sampler(window)
	}
	if runtime.GOOS == "darwin" && window != 0 {
		window = float64(max(1, int(math.RoundToEven(window))))
	}
	if busy == nil {
		report.Set("cpu_busy_pct", nil)
	} else {
		report.Set("cpu_busy_pct", jsonvalue.Round(*busy, 1))
	}
	report.Set("cpu_sample_s", window)
	if why != "" {
		report.Set("cpu_note", why)
	}
}

func percent(value float64) string {
	return strings.TrimRight(strings.TrimRight(jsonvalue.FormatF(value, 1), "0"), ".")
}

func objects(rows []*jsonvalue.Object) []any {
	out := make([]any, len(rows))
	for index, row := range rows {
		out[index] = row
	}
	return out
}

// StatusReport is the in-process slot, waiter, load and lane-budget report; live adds the live count (nil: none), cpu
// the measured CPU use.
func StatusReport(live func() *jsonvalue.Object, cpu bool) (*jsonvalue.Object, error) {
	return Deps{Live: live}.statusReport(live != nil, cpu)
}

func (d Deps) statusReport(live, cpu bool) (*jsonvalue.Object, error) {
	directory, err := slotDir(false)
	if err != nil {
		return nil, err
	}
	_, source := stateDir()
	rows, err := slots(directory)
	if err != nil {
		return nil, err
	}
	queue, stale := waiters(directory)
	total, err := MaxSlots()
	if err != nil {
		return nil, err
	}
	load := loadAverage()
	budget, budgetSource, note := LaneBudgetInfo()
	report := jsonvalue.NewObject("dir", directory, "dir_source", source, "max", int64(total), "slots", objects(rows),
		"waiting", objects(queue), "stale_waiting", objects(stale),
		"load", []any{jsonvalue.Round(load[0], 2), jsonvalue.Round(load[1], 2), jsonvalue.Round(load[2], 2)},
		"cores", int64(Cores()), "lane_budget", int64(budget), "lane_budget_source", budgetSource)
	if note != "" {
		report.Set("lane_budget_note", note)
	}
	if cpu {
		d.cpuFields(report)
	}
	if live {
		var counted any
		if d.Live != nil {
			if fields := d.Live(); fields != nil {
				counted = fields
			}
		}
		report.Set("live", counted)
	}
	report.Set("spotlight", nil)
	return report, nil
}

func (d Deps) status(asJSON bool) error {
	report, err := d.statusReport(true, true)
	if err != nil {
		return err
	}
	if asJSON {
		fmt.Fprintln(d.Stdout, jsonvalue.DumpIndent(report, 2, false))
		return nil
	}
	say := func(format string, args ...any) { fmt.Fprintf(d.Stdout, format+"\n", args...) }
	rows, _ := jsonvalue.List(report.Value("slots"))
	queue, _ := jsonvalue.List(report.Value("waiting"))
	stale, _ := jsonvalue.List(report.Value("stale_waiting"))
	busy := 0
	for _, row := range rows {
		if row.(*jsonvalue.Object).Truthy("busy") {
			busy++
		}
	}
	say("slots: %d/%s busy", busy, jsonvalue.Str(report.Value("max")))
	source := report.Str("dir_source")
	where := "default; TMPDIR is ignored"
	if source != "default" {
		where = "from " + source
	}
	say("dir: %s (%s)", report.Str("dir"), where)
	for _, item := range rows {
		row := item.(*jsonvalue.Object)
		state := "free"
		if row.Truthy("busy") {
			state = holderLine(row)
		}
		if row.Truthy("stale") {
			pid := "?"
			if row.Has("pid") {
				pid = jsonvalue.Str(row.Value("pid"))
			}
			state = fmt.Sprintf("free (stale record of exited pid %s; its next holder replaces it)", pid)
		}
		say("  slot %s  %s", jsonvalue.Str(row.Value("slot")), state)
	}
	if len(queue) > 0 {
		say("waiting: %d", len(queue))
		for _, row := range queue {
			say("  %s", holderLine(row.(*jsonvalue.Object)))
		}
	}
	if len(stale) > 0 {
		say("stale: %d waiting marker(s) of exited processes (the next lane-heavy run removes them)", len(stale))
	}
	load, _ := jsonvalue.List(report.Value("load"))
	origin := "cores / 1.5"
	if report.Str("lane_budget_source") == laneBudgetSource {
		origin = "from " + laneBudgetSource
	}
	f := func(value any) string { number, _ := jsonvalue.Float(value); return jsonvalue.FormatF(number, 1) }
	say("load: %s %s %s (1/5/15 min) on %s cores; setup budget about %s lanes (%s)", f(load[0]), f(load[1]),
		f(load[2]), jsonvalue.Str(report.Value("cores")), jsonvalue.Str(report.Value("lane_budget")), origin)
	measured := fmt.Sprintf("not sampled (%s)", jsonvalue.Str(report.Value("cpu_note")))
	if value, ok := jsonvalue.Float(report.Value("cpu_busy_pct")); ok {
		window, _ := jsonvalue.Float(report.Value("cpu_sample_s"))
		measured = fmt.Sprintf("%s%% busy (%s s sample)", percent(value), jsonvalue.FormatG(window))
	}
	say("cpu: %s (shown only: lane start does not read the load or the CPU)", measured)
	if report.Has("lane_budget_note") {
		say("lane budget: %s", report.Str("lane_budget_note"))
	}
	if counted := report.Object("live"); counted != nil {
		say("live: %s lane(s), starts in flight included, against the lane budget %s (lane start's cap; --force "+
			"lifts it)", jsonvalue.Str(counted.Value("lanes")), jsonvalue.Str(report.Value("lane_budget")))
	} else {
		say("live: not counted (the lane engine is unavailable here; a multiplexer that cannot be asked counts no " +
			"live pane)")
	}
	return nil
}

// mountPoint is the mount point of the volume holding path.
func mountPoint(path string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "df", "-P", path).Output(); err == nil {
		lines := strings.Split(string(out), "\n")
		if len(lines) > 1 {
			if fields := strings.SplitN(strings.Join(strings.Fields(lines[1]), " "), " ", 6); len(fields) == 6 {
				return fields[5]
			}
		}
	}
	path = realpath(path)
	for !isMount(path) && filepath.Dir(path) != path {
		path = filepath.Dir(path)
	}
	return path
}

func isMount(path string) bool {
	var here, parent unix.Stat_t
	if unix.Lstat(path, &here) != nil || unix.Lstat(filepath.Dir(path), &parent) != nil {
		return false
	}
	return here.Dev != parent.Dev || here.Ino == parent.Ino
}

func (d Deps) doctor(paths []string) int {
	if runtime.GOOS != "darwin" {
		fmt.Fprintln(d.Stdout, "lane-heavy doctor: not macOS; no Spotlight to check")
		return 0
	}
	if len(paths) == 0 {
		here, _ := os.Getwd()
		paths = []string{here}
	}
	warned := 0
	seen := map[string]bool{}
	for _, raw := range paths {
		volume := mountPoint(expandUser(raw))
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		out, err := exec.CommandContext(ctx, "mdutil", "-s", volume).CombinedOutput()
		cancel()
		text := strings.TrimSpace(string(out))
		if err != nil && len(out) == 0 {
			text = shared.OSErrorText(err)
		}
		lowered := strings.ToLower(text)
		indexing := "unknown"
		switch {
		case strings.Contains(lowered, "indexing enabled"):
			indexing = "on"
		case strings.Contains(lowered, "disabled"):
			indexing = "off"
		}
		detail := ""
		if text != "" {
			lines := strings.Split(text, "\n")
			detail = strings.TrimSpace(lines[len(lines)-1])
		}
		if seen[volume] {
			continue
		}
		seen[volume] = true
		quoted := shared.Quote(volume)
		switch {
		case indexing == "off":
			fmt.Fprintf(d.Stdout, "ok: Spotlight indexing is off for %s\n", volume)
		case indexing == "unknown":
			if detail == "" {
				detail = "no output"
			}
			fmt.Fprintf(d.Stdout, "unknown: cannot tell Spotlight indexing for %s (%s)\n", volume, detail)
		case volume == systemVolumes[0] || volume == systemVolumes[1]:
			warned = 1
			fmt.Fprintf(d.Stdout, "warning: Spotlight indexes %s, the system volume holding %s.\n"+
				"  Every new worktree is indexed in full (mds, mdworker, fseventsd: about 2-2.5 cores with\n"+
				"  14 lanes). Turning indexing off here disables Spotlight for the whole Mac, so instead add\n"+
				"  the source folder in System Settings > Spotlight > Search Privacy, or keep worktrees on a\n"+
				"  dedicated volume. lane-heavy changes nothing.\n", volume, raw)
		default:
			warned = 1
			fmt.Fprintf(d.Stdout, "warning: Spotlight indexes %s, the volume holding %s.\n"+
				"  Every new worktree is indexed in full (mds, mdworker, fseventsd: about 2-2.5 cores with\n"+
				"  14 lanes). To turn indexing off and drop the existing index, run yourself:\n"+
				"    sudo mdutil -i off %s\n    sudo mdutil -X %s\n"+
				"  Undo: sudo mdutil -i on %s (it reindexes). lane-heavy never runs these.\n", volume, raw, quoted,
				quoted, quoted)
		}
	}
	return warned
}

// Main is lane-heavy's command line: the exit status.
func Main(argv []string, d Deps) int {
	if d.Stdout == nil {
		d.Stdout = os.Stdout
	}
	if d.Stderr == nil {
		d.Stderr = os.Stderr
	}
	code, err := d.main(argv)
	if err != nil {
		fmt.Fprintf(d.Stderr, "lane-heavy: %s\n", err.Error())
		return exUsage
	}
	return code
}

func (d Deps) main(args []string) (int, error) {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintln(d.Stdout, strings.TrimSpace(Doc))
		if len(args) == 0 {
			return exUsage, nil
		}
		return 0, nil
	}
	switch args[0] {
	case "status":
		var extra []string
		seen := map[string]bool{}
		for _, arg := range args[1:] {
			if arg != "--json" && !seen[arg] {
				seen[arg] = true
				extra = append(extra, arg)
			}
		}
		if len(extra) > 0 {
			sort.Strings(extra)
			return 0, fail("status takes only --json, not %s", strings.Join(extra, " "))
		}
		asJSON := false
		for _, arg := range args[1:] {
			asJSON = asJSON || arg == "--json"
		}
		return 0, d.status(asJSON)
	case "doctor":
		return d.doctor(args[1:]), nil
	}
	return d.run(args)
}
