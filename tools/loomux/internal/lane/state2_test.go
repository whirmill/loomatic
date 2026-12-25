package lane

// tools/mux/tests/lane/test_lane_state.py, LockTests: the state directory's lock, re-entrant and traced on request.

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tests/gokit"
)

// lockHolderMain is the Python tests' holders: "reentrant" (the lock taken twice, a record change under each,
// `held` printed, 1 s, one more change) or "trace" (the lock held from `held` until stdin closes, then 0.3 s).
func lockHolderMain() int {
	resetCtx()
	loadConfig()
	appended := func(path, event string) {
		UpdateRecord(path, func(data *jsonvalue.Object) bool {
			events, _ := jsonvalue.List(data.Value("events"))
			data.Set("events", append(events, event))
			return true
		}, false, nil)
	}
	switch os.Getenv("LANE_TEST_HOLD") {
	case "reentrant":
		path := os.Args[1]
		RecordsLocked(nil, true, func() error {
			RecordsLocked(nil, true, func() error { appended(path, "send"); return nil })
			os.Stdout.WriteString("held\n")
			time.Sleep(time.Second) // sleep fake: the lock holder holds the lock a second
			appended(path, "close")
			return nil
		})
	case "trace":
		RecordsLocked(nil, true, func() error {
			os.Stdout.WriteString("held\n")
			bufio.NewReader(os.Stdin).ReadString('\n')
			time.Sleep(300 * time.Millisecond) // sleep fake: the lock holder holds the lock after its release is asked
			return nil
		})
	}
	return 0
}

func startHolder(t *testing.T, mode string, args []string, extra ...string) (*exec.Cmd, io.WriteCloser, *bufio.Reader) {
	self, _ := os.Executable()
	holder := exec.Command(self, args...)
	holder.Env = append(append(os.Environ(), laneFakeEnv+"=lock-holder", "LANE_TEST_HOLD="+mode), extra...)
	stdin, _ := holder.StdinPipe()
	stdout, _ := holder.StdoutPipe()
	holder.Stderr = os.Stderr
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { holder.Process.Kill(); holder.Wait() })
	reader := bufio.NewReader(stdout)
	if line, _ := reader.ReadString('\n'); strings.TrimSpace(line) != "held" {
		t.Fatalf("holder said %q", line)
	}
	return holder, stdin, reader
}

func TestTheLockIsReentrantAndStillExcludesOtherProcesses(t *testing.T) {
	osTest(t, "it starts a real child process (startHolder)")
	directory := stateDirFixture(t, "HERDR_PANE_ID=w1:p1")
	record := directory + "/lane-l.lane"
	writeJSON(record, jsonvalue.NewObject("events", []any{}))
	holder, _, _ := startHolder(t, "reentrant", []string{record})
	UpdateRecord(record, func(data *jsonvalue.Object) bool {
		events, _ := jsonvalue.List(data.Value("events"))
		data.Set("events", append(events, "start"))
		return true
	}, false, nil)
	if err := holder.Wait(); err != nil {
		t.Fatal(err)
	}
	if got := jsonvalue.Dump(jsonvalue.ReadObject(record).Value("events")); got != `["send", "close", "start"]` {
		t.Error(got)
	}
}

func TestTheLockTraceRecordsWaitsAndHoldsOnlyWhenAsked(t *testing.T) {
	osTest(t, "it starts a real child process (startHolder)")
	directory := stateDirFixture(t, "HERDR_PANE_ID=w1:p1")
	record := directory + "/lane-l.lane"
	trace := filepath.Dir(directory) + "/lock trace.jsonl"
	writeJSON(record, jsonvalue.NewObject("events", []any{}))
	start := func(data *jsonvalue.Object) bool {
		events, _ := jsonvalue.List(data.Value("events"))
		data.Set("events", append(events, "start"))
		return true
	}
	UpdateRecord(record, start, false, nil)
	if exists(trace) {
		t.Fatal("a trace without LOCK_TRACE")
	}
	environ, _ := gokit.Constants(os.Environ(), map[string]any{"mux_lane.state.LOCK_TRACE": trace})
	constant, _ := gokit.Lookup(environ, gokit.TestConstants)
	holder, stdin, _ := startHolder(t, "trace", []string{"send", "a secret prompt"}, gokit.TestConstants+"="+constant)
	t.Setenv(gokit.TestConstants, constant)
	saved := flock
	t.Cleanup(func() { flock = saved })
	var once sync.Once
	asked := false
	flock = func(fd, how int) error {
		once.Do(func() { asked = true; stdin.Close() })
		return saved(fd, how)
	}
	UpdateRecord(record, func(data *jsonvalue.Object) bool {
		events, _ := jsonvalue.List(data.Value("events"))
		data.Set("events", append(events, "send"))
		return true
	}, false, nil)
	if !asked {
		t.Fatal("update_record never asked for the lock")
	}
	if err := holder.Wait(); err != nil {
		t.Fatal(err)
	}
	rows := usageLines(t, trace)
	self, _ := os.Executable()
	if len(rows) != 2 {
		t.Fatalf("%v", rows)
	}
	heldRow, waited := rows[0], rows[1]
	var keys []string
	for key := range waited {
		keys = append(keys, key)
	}
	info, _ := os.Stat(trace)
	if int(heldRow["pid"].(float64)) != holder.Process.Pid || heldRow["who"] != filepath.Base(self)+" send" ||
		heldRow["hold_s"].(float64) < 0.3 || int(waited["pid"].(float64)) != os.Getpid() || waited["wait_s"].(float64) < 0.3 ||
		!strings.HasPrefix(waited["where"].(string), "state.UpdateRecord:") || strings.Join(sortedCopy(keys), ",") !=
		"at,hold_s,pid,thread,wait_s,where,who" || strings.Contains(fileText(trace), "secret") || info.Mode().Perm() != 0o600 {
		t.Errorf("held %v waited %v", heldRow, waited)
	}
}

func TestALockTraceRowIsWrittenBeforeTheLockIsReleased(t *testing.T) {
	osTest(t, "it takes a flock(2) lock")
	directory := stateDirFixture(t, "HERDR_PANE_ID=w1:p1")
	trace := filepath.Dir(directory) + "/trace.jsonl"
	environ, _ := gokit.Constants(os.Environ(), map[string]any{"mux_lane.state.LOCK_TRACE": trace})
	constant, _ := gokit.Lookup(environ, gokit.TestConstants)
	t.Setenv(gokit.TestConstants, constant)
	saved := traceLocked
	t.Cleanup(func() { traceLocked = saved })
	var held []bool
	traceLocked = func(path string, waited, heldS float64, where string, timedOut bool) {
		fd, _ := syscall.Open(directory, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
		held = append(held, syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB) != nil)
		syscall.Close(fd)
		saved(path, waited, heldS, where, timedOut)
	}
	RecordsLocked(nil, true, func() error { return nil })
	TryLocked(true, func(locked bool) error {
		if !locked {
			t.Error("not locked")
		}
		return nil
	})
	var wheres []string
	for _, row := range usageLines(t, trace) {
		wheres = append(wheres, strings.Split(row["where"].(string), ":")[0])
	}
	want := "state2_test.TestALockTraceRowIsWrittenBeforeTheLockIsReleased"
	if len(held) != 2 || !held[0] || !held[1] || strings.Join(wheres, "|") != want+"|"+want {
		t.Errorf("%v %v", held, wheres)
	}
}
