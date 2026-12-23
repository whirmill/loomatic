// Package heavy is lane-heavy (mux_heavy.py): run a heavy local command only when one of a few machine-wide slots is
// free; `status` and `doctor`. Its slots (/tmp/lane-heavy-<uid>) are shared by Rex and Herdr lanes and by the Python
// lane-heavy while both run: the slot locks, records and waiting markers are the Python's, byte for byte.
package heavy

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
	"golang.org/x/sys/unix"
)

const (
	exUsage     = 2
	exTempfail  = 75
	sandboxHint = "; a sandboxed command may not reach it: set LANE_HEAVY_DIR to a directory every session can " +
		"write, the same for all"
	envPrefix        = "LANE_HEAVY_"
	laneBudgetSource = envPrefix + "LANE_BUDGET"
	// SlotEnv and ThreadsEnv are what a command run in a slot gets.
	SlotEnv    = "LANE_HEAVY_SLOT"
	ThreadsEnv = "LANE_HEAVY_THREADS"
)

// The module constants (shared.Constant*: only the test kit's seam changes them, read when used).
const (
	waitMin     = 30.0
	pollS       = 2.0  // the wait's tries without a working watch of the slot records
	backstopS   = 5.0  // with one: a holder killed by SIGKILL frees its lock with no file event
	retryS      = 0.05 // after a wake: a release removes its record just before it unlocks, so a try may come first
	niceness    = 10
	defaultRoot = "/tmp"
	cpuSampleS  = 1.0
)

var systemVolumes = []string{"/", "/System/Volumes/Data"}

// crashSignals end a command with a crash report: lane-heavy exits 128 + the signal instead of dying of it too.
var crashSignals = map[syscall.Signal]bool{syscall.SIGABRT: true, syscall.SIGSEGV: true, syscall.SIGBUS: true,
	syscall.SIGILL: true, syscall.SIGFPE: true, syscall.SIGTRAP: true, syscall.SIGSYS: true, syscall.SIGQUIT: true}

// Error is said as `lane-heavy: <message>`, exit 2.
type Error struct{ Message string }

func (e *Error) Error() string { return e.Message }

func fail(format string, args ...any) error { return &Error{fmt.Sprintf(format, args...)} }

// heavyEnv is (name, value) of LANE_HEAVY_<suffix> when set to a non-blank value.
func heavyEnv(suffix string) (string, string, bool) {
	name := envPrefix + suffix
	value := strings.TrimSpace(os.Getenv(name))
	return name, value, value != ""
}

// stateDir is the slot directory and where it comes from; TMPDIR deliberately plays no part.
func stateDir() (string, string) {
	if name, value, ok := heavyEnv("DIR"); ok {
		return expandUser(value), name
	}
	root := shared.ConstantString("mux_heavy.DEFAULT_ROOT", defaultRoot)
	return filepath.Join(root, fmt.Sprintf("lane-heavy-%d", os.Getuid())), "default"
}

func expandUser(path string) string {
	if path == "~" || strings.HasPrefix(path, "~/") {
		return shared.Home() + path[1:]
	}
	return path
}

// slotDir is the checked slot directory: a real directory of this user (created 0700 when asked).
func slotDir(create bool) (string, error) {
	directory, source := stateDir()
	return slotDirAt(directory, source, create)
}

// slotDirAt checks directory, which comes from source.
func slotDirAt(directory, source string, create bool) (string, error) {
	if guard != nil {
		if err := guard(directory); err != nil {
			return "", err
		}
	}
	if create {
		os.MkdirAll(directory, 0o700) // a non-directory is reported below
	}
	link, err := os.Lstat(directory)
	if errors.Is(err, os.ErrNotExist) {
		return directory, nil // status before any slot was taken
	}
	var real os.FileInfo
	if err == nil {
		if link.Mode()&os.ModeSymlink != 0 && source == "default" {
			return "", fail("the slot directory %s is a symlink; refusing it (remove it, or set LANE_HEAVY_DIR)",
				directory)
		}
		real, err = os.Stat(directory)
		if errors.Is(err, os.ErrNotExist) {
			return directory, nil
		}
	}
	if err != nil {
		return "", fail("cannot use the slot directory %s (%s): %s%s", directory, source, strerror(err), sandboxHint)
	}
	if !real.IsDir() {
		return "", fail("the slot directory %s (%s) is not a directory", directory, source)
	}
	if stat, ok := real.Sys().(*syscall.Stat_t); ok && int(stat.Uid) != os.Getuid() {
		return "", fail("the slot directory %s (%s) belongs to another user; refusing it", directory, source)
	}
	return directory, nil
}

// strerror is an OSError's strerror.
func strerror(err error) string {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return shared.Strerror(errno)
	}
	return err.Error()
}

// Cores is os.process_cpu_count().
func Cores() int { return max(1, runtime.NumCPU()) }

// envNumber is the number in LANE_HEAVY_<suffix>, else fallback.
func envNumber(suffix string, fallback float64, minimum float64, integer bool) (float64, error) {
	name, raw, ok := heavyEnv(suffix)
	if !ok {
		return fallback, nil
	}
	var value float64
	if integer {
		number, err := shared.PyInt(raw)
		if err != nil {
			return 0, fail("%s=%s is not a whole number", name, jsonvalue.Quote(raw))
		}
		value = float64(number)
	} else {
		number, err := shared.PyFloat(raw)
		if err != nil {
			return 0, fail("%s=%s is not a number", name, jsonvalue.Quote(raw))
		}
		value = number
	}
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, fail("%s=%s is not a finite number", name, jsonvalue.Quote(raw))
	}
	if value < minimum {
		return 0, fail("%s=%s must be at least %s", name, jsonvalue.Quote(raw), jsonvalue.FormatG(minimum))
	}
	return value, nil
}

// MaxSlots is LANE_HEAVY_MAX, else max(2, round(cores / 4)).
func MaxSlots() (int, error) {
	value, err := envNumber("MAX", math.Max(2, math.RoundToEven(float64(Cores())/4)), 1, true)
	return int(value), err
}

// LaneBudgetInfo is (lane budget, its source, a note): LANE_HEAVY_LANE_BUDGET when set and valid, else
// int(cores / 1.5); an invalid value falls back to the default with a note, never an error.
func LaneBudgetInfo() (int, string, string) {
	fallback := max(1, int(float64(Cores())/1.5))
	value, err := envNumber("LANE_BUDGET", 0, 1, true)
	if err != nil {
		return fallback, "default", err.Error() + "; using the default"
	}
	if name, _, ok := heavyEnv("LANE_BUDGET"); ok && value != 0 {
		return int(value), name, ""
	}
	return fallback, "default", ""
}

// holderPane is the terminal a slot's holder runs in: the Herdr pane, else the Rex block.
func holderPane() any {
	for _, name := range []string{"HERDR_PANE_ID", "REX_BLOCK"} {
		if value := os.Getenv(name); value != "" {
			return value
		}
	}
	return nil
}

func realpath(path string) string {
	if !filepath.IsAbs(path) {
		here, _ := os.Getwd()
		path = filepath.Join(here, path)
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return filepath.Clean(path)
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// gitProject is the name of the Git repository holding start, read from the files (no git process); nil outside one.
func gitProject(start string) any {
	ceilings := map[string]bool{}
	for _, entry := range strings.Split(os.Getenv("GIT_CEILING_DIRECTORIES"), ":") {
		if entry != "" && filepath.IsAbs(entry) {
			ceilings[realpath(entry)] = true
		}
	}
	name := func(text string) any {
		if text == "" || text == "/" {
			return nil
		}
		return text
	}
	current := realpath(start)
	for {
		dotGit := filepath.Join(current, ".git")
		if isDir(dotGit) {
			return name(filepath.Base(current))
		}
		if isFile(dotGit) {
			if data, err := os.ReadFile(dotGit); err == nil {
				text := strings.TrimSpace(string(data))
				if strings.HasPrefix(text, "gitdir:") {
					gitdir := strings.TrimSpace(strings.TrimPrefix(text, "gitdir:"))
					if !filepath.IsAbs(gitdir) {
						gitdir = filepath.Join(current, gitdir)
					}
					gitdir = realpath(gitdir)
					common := gitdir
					if data, err := os.ReadFile(filepath.Join(gitdir, "commondir")); err == nil {
						relative := strings.TrimSpace(string(data))
						if !filepath.IsAbs(relative) {
							relative = filepath.Join(gitdir, relative)
						}
						common = realpath(relative)
					}
					if filepath.Base(common) == ".git" {
						return name(filepath.Base(filepath.Dir(common)))
					}
					return name(strings.TrimSuffix(filepath.Base(common), ".git"))
				}
			}
		}
		if isFile(filepath.Join(current, "HEAD")) && isDir(filepath.Join(current, "objects")) &&
			isDir(filepath.Join(current, "refs")) {
			if filepath.Base(current) == ".git" {
				return name(filepath.Base(filepath.Dir(current)))
			}
			return name(strings.TrimSuffix(filepath.Base(current), ".git"))
		}
		parent := filepath.Dir(current)
		if parent == current || ceilings[parent] {
			return nil
		}
		current = parent
	}
}

// describe is a holder's or a waiter's record.
func describe(command []string) *jsonvalue.Object {
	cwd, _ := os.Getwd()
	var lane any
	if name, ok := shared.LaneCaller(nil); ok && name != "" {
		lane = name
	}
	return jsonvalue.NewObject("pid", int64(os.Getpid()), "pane", holderPane(), "lane", lane, "project", gitProject(cwd),
		"cwd", cwd, "command", shared.Join(command), "started", now())
}

// tryLock is an fd holding the exclusive lock on path, or -1 when another process holds it.
func tryLock(path string) (int, error) {
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_CREAT|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return -1, fail("cannot open the slot lock %s: %s%s", path, strerror(err), sandboxHint)
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		unix.Close(fd)
		return -1, nil
	}
	return fd, nil
}

func elapsed(info *jsonvalue.Object) any {
	started, ok := jsonvalue.Float(info.Value("started"))
	if !ok {
		return nil
	}
	return jsonvalue.RoundInt(now() - started)
}

func alive(pid any) bool { return shared.PidAlive(pid) }

// slots is every slot up to the configured count plus any recorded above it; observational (no lock, no removal).
func slots(directory string) ([]*jsonvalue.Object, error) {
	records := map[int]*jsonvalue.Object{}
	matches, _ := filepath.Glob(filepath.Join(directory, "slot-*.json"))
	for _, path := range matches {
		number, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), "slot-"), ".json"))
		if err != nil {
			continue
		}
		if info := shared.ReadJSON(path); info != nil && info.Len() > 0 {
			records[number] = info
		}
	}
	total, err := MaxSlots()
	if err != nil {
		return nil, err
	}
	numbers := map[int]bool{}
	for slot := 1; slot <= total; slot++ {
		numbers[slot] = true
	}
	for slot := range records {
		numbers[slot] = true
	}
	var order []int
	for slot := range numbers {
		order = append(order, slot)
	}
	sort.Ints(order)
	var rows []*jsonvalue.Object
	for _, slot := range order {
		info, ok := records[slot]
		if !ok {
			rows = append(rows, jsonvalue.NewObject("slot", int64(slot), "busy", false))
			continue
		}
		row := info.Copy()
		busy := alive(info.Value("pid"))
		row.Set("slot", int64(slot))
		row.Set("busy", busy)
		row.Set("elapsed_s", elapsed(info))
		if !busy {
			row.Set("stale", true)
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func startedAt(info *jsonvalue.Object) float64 {
	started, ok := jsonvalue.Float(info.Value("started"))
	if !ok {
		return 0
	}
	return started
}

// waiters are (live waiters, stale markers), oldest first: read only.
func waiters(directory string) ([]*jsonvalue.Object, []*jsonvalue.Object) {
	var infos []*jsonvalue.Object
	matches, _ := filepath.Glob(filepath.Join(directory, "waiting", "*.json"))
	for _, path := range matches {
		if info := shared.ReadJSON(path); info != nil {
			infos = append(infos, info)
		}
	}
	sort.SliceStable(infos, func(a, b int) bool { return startedAt(infos[a]) < startedAt(infos[b]) })
	live, stale := []*jsonvalue.Object{}, []*jsonvalue.Object{}
	for _, info := range infos {
		row := info.Copy()
		row.Set("elapsed_s", elapsed(info))
		if alive(info.Value("pid")) {
			live = append(live, row)
		} else {
			stale = append(stale, row)
		}
	}
	return live, stale
}

// pruneWaiting removes the markers of waiters that died without their cleanup.
func pruneWaiting(waiting string) {
	matches, _ := filepath.Glob(filepath.Join(waiting, "*.json"))
	for _, path := range matches {
		info := shared.ReadJSON(path)
		if info == nil || jsonvalue.Eq(info.Value("pid"), int64(os.Getpid())) || alive(info.Value("pid")) {
			continue
		}
		os.Remove(path)
	}
}

// takeSlot is the first free slot and its locked fd (slot 0 for none), and the busy slots tried before it.
func takeSlot(directory string, total int) (int, int, int, error) {
	busy := 0
	for slot := 1; slot <= total; slot++ {
		fd, err := tryLock(filepath.Join(directory, fmt.Sprintf("slot-%d.lock", slot)))
		if err != nil {
			return 0, -1, busy, err
		}
		if fd >= 0 {
			return slot, fd, busy, nil
		}
		busy++
	}
	return 0, -1, busy, nil
}

func duration(seconds any) string {
	value, ok := jsonvalue.Float(seconds)
	if !ok {
		return "?"
	}
	total := int64(value)
	hours, rest := total/3600, total%3600
	if hours > 0 {
		return fmt.Sprintf("%dh%02dm", hours, rest/60)
	}
	return fmt.Sprintf("%dm%02ds", rest/60, rest%60)
}

func holderLine(row *jsonvalue.Object) string {
	command := "?"
	if row.Truthy("command") {
		command = jsonvalue.Str(row.Value("command"))
	}
	if runes := []rune(command); len(runes) > 80 {
		command = string(runes[:77]) + "..."
	}
	labels := ""
	for _, name := range []string{"lane", "project"} {
		if value, ok := row.Value(name).(string); ok && value != "" {
			labels += fmt.Sprintf("%s %s  ", name, value)
		}
	}
	pid := "?"
	if row.Has("pid") {
		pid = jsonvalue.Str(row.Value("pid"))
	}
	pane, cwd := "-", "?"
	if row.Truthy("pane") {
		pane = jsonvalue.Str(row.Value("pane"))
	}
	if row.Truthy("cwd") {
		cwd = jsonvalue.Str(row.Value("cwd"))
	}
	return fmt.Sprintf("pid %s  %s  %s  %s%s  %s", pid, duration(row.Value("elapsed_s")), pane, labels, cwd, command)
}

// writeJSON writes a slot record or a waiting marker (a test records its calls).
var writeJSON = shared.WriteJSON

// guard, set only by this package's tests, refuses a slot directory before any access to it (nil: none).
var guard func(directory string) error

// LoadAverage is this machine's 1, 5 and 15-minute load averages (zeros when unknown).
func LoadAverage() [3]float64 { return loadAverage() }
