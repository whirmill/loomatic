package lane

// tools/mux/tests/lane/test_lane_state.py, BoundedLockTests: bounded records_locked/try_locked, a send refused on a
// busy lock, and a stop signal after the outcome is printed (Herdr backend).

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tests/gokit"
)

// docOf is the doc comment of the function name in state.go.
func docOf(t *testing.T, name string) string {
	file, err := parser.ParseFile(token.NewFileSet(), "state.go", nil, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	for _, declaration := range file.Decls {
		if function, ok := declaration.(*ast.FuncDecl); ok && function.Name.Name == name && function.Doc != nil {
			return function.Doc.Text()
		}
	}
	return ""
}

func TestRecordsLockedTimeoutTryLockedAndLockTrace(t *testing.T) {
	osTest(t, "it starts a real child process (holdLockElsewhere)")
	for _, name := range []string{"RecordsLocked", "TryLocked", "traceLock"} {
		if doc := docOf(t, name); !strings.Contains(doc, "LOCK_TRACE=<path>") || strings.Contains(doc, "LANE_LOCK_TRACE") {
			t.Errorf("%s: %q", name, doc)
		}
	}
	directory := stateDirFixture(t)
	trace := filepath.Dir(directory) + "/trace.jsonl"
	environ, _ := gokit.Constants(os.Environ(), map[string]any{"mux_lane.state.LOCK_TRACE": trace})
	constant, _ := gokit.Lookup(environ, gokit.TestConstants)
	t.Setenv(gokit.TestConstants, constant)
	holder := holdLockElsewhere(t, directory)
	TryLocked(true, func(locked bool) error {
		if locked {
			t.Error("locked while held")
		}
		return nil
	})
	began := time.Now()
	bound := 0.2
	err := RecordsLocked(&bound, true, func() error { t.Error("acquired lock while held"); return nil })
	if !isKind(err, lockBusyErr) || time.Since(began) < 150*time.Millisecond || !strings.Contains(err.Error(), "not a lane result") {
		t.Fatalf("%v %v", err, time.Since(began))
	}
	holder.release()
	TryLocked(true, func(locked bool) error {
		inner := false
		TryLocked(true, func(again bool) error { inner = again; return nil })
		zero := 0.0
		if !locked || !inner || RecordsLocked(&zero, true, func() error { return nil }) != nil {
			t.Error("not re-entrant")
		}
		return nil
	})
	rows := usageLines(t, trace)
	if len(rows) != 2 || rows[0]["timeout"] != true || rows[0]["wait_s"].(float64) < 0.15 {
		t.Fatalf("%v", rows)
	}
	var keys []string
	for key := range rows[1] {
		keys = append(keys, key)
	}
	if strings.Join(sortedCopy(keys), ",") != "at,hold_s,pid,thread,wait_s,where,who" {
		t.Error(keys)
	}
}

// otherHolder is the state lock held by another process (start_lock_holder) until release.
type otherHolder struct {
	t       *testing.T
	command *exec.Cmd
	stdin   interface{ Close() error }
}

// holdLockElsewhere holds the state directory's flock in a child process until release (or 30 s).
func holdLockElsewhere(t *testing.T, directory string) *otherHolder {
	self, _ := os.Executable()
	command := exec.Command(self, directory)
	command.Env = append(os.Environ(), laneFakeEnv+"=flock-holder")
	stdin, _ := command.StdinPipe()
	stdout, _ := command.StdoutPipe()
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	if line, _ := bufio.NewReader(stdout).ReadString('\n'); strings.TrimSpace(line) != "held" {
		t.Fatalf("holder said %q", line)
	}
	holder := &otherHolder{t, command, stdin}
	t.Cleanup(func() { command.Process.Kill(); command.Wait() })
	return holder
}

func (h *otherHolder) release() {
	h.stdin.Close()
	if err := h.command.Wait(); err != nil {
		h.t.Error(err)
	}
}

// flockHolderMain holds argv[1]'s flock until stdin closes (at most 30 s).
func flockHolderMain() int {
	os.MkdirAll(os.Args[1], 0o755)
	fd, err := syscall.Open(os.Args[1], syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return 1
	}
	syscall.Flock(fd, syscall.LOCK_EX)
	os.Stdout.WriteString("held\n")
	done := make(chan struct{})
	go func() { bufio.NewReader(os.Stdin).ReadString('\n'); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
	}
	syscall.Close(fd)
	return 0
}

func TestSendWithLockHeldErrorsCleanlyAndSubmitsNothing(t *testing.T) {
	f := newHerdrCLIFixture(t)
	lanes := f.state + "/lane"
	os.MkdirAll(lanes+"/lane-s/.meta", 0o755)
	writeJSONFile(t, lanes+"/lane-s/.meta/lane.json", map[string]any{"pane_id": "w1:p2", "kind": "claude"})
	holder := holdLockElsewhere(t, lanes)
	environ, _ := gokit.Constants(nil, map[string]any{"mux_lane.config.LOCK_TIMEOUT_S": 0.3})
	for _, extra := range []string{"--foreground", "--no-wait"} {
		began := time.Now()
		done := runProgram(t, f.laneBin, []string{"send", "lane-s", "hello", extra}, append(f.env("HERDR_PANE_ID=w1:p7"), environ...))
		if time.Since(began) > 5*time.Second || done.code != 1 || !strings.Contains(done.stderr, "state lock busy: nothing was sent") ||
			!strings.Contains(done.stderr, "not a lane result") {
			t.Fatalf("%s: %s", extra, done)
		}
	}
	if strings.Contains(fileText(f.calls), "agent prompt") || exists(lanes+"/lane-s/.meta/assignment.json") || exists(lanes+"/events.jsonl") {
		t.Error("something was sent or recorded")
	}
	holder.release()
}

func TestAStopSignalAfterTheOutcomeIsPrintedIsANoOpAndTheRecordIsWritten(t *testing.T) {
	f := newHerdrCLIFixture(t)
	lanes := f.state + "/lane"
	env := f.env("HERDR_PANE_ID=w1:p7")
	for _, target := range []string{"cli-between", "cli-mid", "watch-between", "watch-mid"} {
		lane := "lane-" + target
		os.MkdirAll(lanes+"/"+lane+"/.meta", 0o755)
		writeJSONFile(t, lanes+"/"+lane+"/.meta/lane.json", map[string]any{"pane_id": "w1:p2", "kind": "claude"})
		if sent := runProgram(t, f.laneBin, []string{"send", lane, "go", "--no-wait", "--new-result"}, env); sent.code != 0 {
			t.Fatal(sent)
		}
		keyed := jsonvalue.ReadObject(lanes + "/" + lane + "/.meta/assignment.json")
		result := keyed.Value("result_path").(string)
		start := map[string]any{}
		jsonUnmarshalFile(t, lanes+"/"+lane+"/.meta/lane.json", &start)
		start["server"], start["instance"] = keyed.Value("server"), keyed.Value("instance")
		writeJSONFile(t, lanes+"/"+lane+"/.meta/lane.json", start)
		os.WriteFile(result, []byte("RESULT: done\n"), 0o644)
		mode := "wait"
		if strings.HasPrefix(target, "watch") {
			mode = "watch"
		}
		var holder *stateLockHolder
		if strings.HasSuffix(target, "mid") {
			holder = holdLock(t, lanes)
		}
		command := exec.Command(f.laneBin, mode, lane, "--foreground")
		command.Env = env
		out, _ := command.StdoutPipe()
		var errOut strings.Builder
		command.Stderr = &errOut
		if err := command.Start(); err != nil {
			t.Fatal(err)
		}
		reader := bufio.NewReader(out)
		line, _ := reader.ReadString('\n')
		for line != "" && !strings.Contains(line, "RESULT: done") {
			line, _ = reader.ReadString('\n')
		}
		command.Process.Signal(syscall.SIGTERM)
		if holder != nil {
			// sleep unmarked: the SIGTERM reached the process blocked on the lock: its handling writes nothing while the
			// lock is held, so no record can say it ran (a production marker would)
			time.Sleep(100 * time.Millisecond)
			holder.release()
		}
		rest := new(strings.Builder)
		reader.WriteTo(rest)
		if err := command.Wait(); err != nil {
			t.Fatalf("%s: a stop signal after the outcome was printed stopped it: %v\n%s%s%s", target, err, line, rest, errOut.String())
		}
		data, _ := os.ReadFile(result)
		sum := sha256.Sum256(data)
		record := jsonvalue.ReadObject(lanes + "/" + lane + "/.meta/assignment.json")
		if record.Value("delivered") != hex.EncodeToString(sum[:]) || strings.Contains(fileText(lanes+"/"+lane+"/.meta/log"), "stopped by") {
			t.Errorf("%s: %v\n%s", target, record.Value("delivered"), fileText(lanes+"/"+lane+"/.meta/log"))
		}
	}
}

// jsonUnmarshalFile reads a JSON file into value.
func jsonUnmarshalFile(t *testing.T, path string, value any) {
	if err := jsonUnmarshalBytes([]byte(fileText(path)), value); err != nil {
		t.Fatal(err)
	}
}

func jsonUnmarshalBytes(data []byte, value any) error { return json.Unmarshal(data, value) }
