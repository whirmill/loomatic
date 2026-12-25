package lane

// tools/mux/tests/lane/test_lane_rex_calls.py: backend_rex's own rex calls (RexRun, RexJSON and the `rex events`
// stream): the exact argv, the environment (REX_BLOCK/REX_SESSION stripped on an explicit block target), the stdio, the
// tracking in Current, the bound and the error each failure maps to. A recording fake rex stands in.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
)

// isNull is whether fd is /dev/null.
func isNull(fd int) bool {
	var mine, null syscall.Stat_t
	if syscall.Fstat(fd, &mine) != nil || syscall.Stat(os.DevNull, &null) != nil {
		return false
	}
	return mine.Dev == null.Dev && mine.Ino == null.Ino
}

// termBlocked is whether SIGTERM is blocked in process pid (ps's signal mask column).
func termBlocked(pid int) bool {
	column := "sigmask"
	if runtime.GOOS == "linux" {
		column = "blocked"
	}
	out, err := exec.Command("ps", "-o", column+"=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return false
	}
	mask, err := strconv.ParseUint(strings.TrimPrefix(strings.TrimSpace(string(out)), "0x"), 16, 64)
	return err == nil && mask&(1<<(uint(syscall.SIGTERM)-1)) != 0
}

// rexRecorderMain is the recording fake rex: one JSON line per call in FAKE_REX_LOG, then what FAKE_REX_MODE says.
func rexRecorderMain(argv []string) int {
	row := map[string]any{"argv": argv, "pid": os.Getpid(), "REX_BLOCK": nil, "REX_SESSION": nil,
		"stdin_null": isNull(0), "stderr_null": isNull(2), "term_blocked": termBlocked(os.Getpid())}
	for _, key := range []string{"REX_BLOCK", "REX_SESSION"} {
		if value, ok := os.LookupEnv(key); ok {
			row[key] = value
		}
	}
	data, _ := json.Marshal(row)
	appendLine(os.Getenv("FAKE_REX_LOG"), string(data))
	mode := os.Getenv("FAKE_REX_MODE")
	if contains(argv, "events") {
		fmt.Println(`{"type": "hello"}`)
		parent, deadline := os.Getppid(), time.Now().Add(30*time.Second)
		for os.Getppid() == parent && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond) // sleep poll: the fake rex's events stream runs while its parent does
		}
		return 0
	}
	switch {
	case mode == "hang":
		time.Sleep(30 * time.Second) // sleep fake: the fake rex hangs
	case mode == "term":
		syscall.Kill(os.Getpid(), syscall.SIGTERM)
		time.Sleep(5 * time.Second) // sleep fake: the fake rex lingers after its own SIGTERM
	case strings.HasPrefix(mode, "exit:"):
		parts := strings.SplitN(mode, ":", 3)
		os.Stderr.WriteString(parts[2])
		code, _ := strconv.Atoi(parts[1])
		return code
	}
	out, ok := os.LookupEnv("FAKE_REX_OUT")
	if !ok {
		out = "{}"
	}
	os.Stdout.WriteString(out)
	return 0
}

type rexCalls struct {
	t             *testing.T
	tmp, rex, log string
}

func newRexCalls(t *testing.T) *rexCalls {
	c := &rexCalls{t: t, tmp: t.TempDir()}
	c.rex, c.log = c.tmp+"/rex", c.tmp+"/calls.jsonl"
	self, _ := os.Executable()
	writeScript(t, c.rex, "#!/bin/sh\n"+laneFakeEnv+"=rex-recorder exec '"+self+"' \"$@\"\n")
	t.Setenv("LANE_REX", c.rex)
	t.Setenv("FAKE_REX_LOG", c.log)
	t.Setenv("REX_BLOCK", "block:01-caller")
	t.Setenv("REX_SESSION", "session:01")
	for _, key := range []string{"FAKE_REX_MODE", "FAKE_REX_OUT", "LOOMUX_SERVICE_REX"} {
		t.Setenv(key, "")
		os.Unsetenv(key)
	}
	resetCtx()
	if err := loadConfig(); err != nil {
		t.Fatal(err)
	}
	if running := c.running(); len(running) != 0 {
		t.Fatalf("running %v", running)
	}
	return c
}

func (c *rexCalls) calls() []map[string]any {
	var rows []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(fileText(c.log)), "\n") {
		if line != "" {
			row := map[string]any{}
			json.Unmarshal([]byte(line), &row)
			rows = append(rows, row)
		}
	}
	return rows
}

func (c *rexCalls) running() [][]string {
	Current.mu.Lock()
	defer Current.mu.Unlock()
	var argvs [][]string
	for _, command := range Current.calls {
		argvs = append(argvs, command.Args)
	}
	return argvs
}

func TestACallNamingItsBlockRunsWithoutTheCallersScope(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newRexCalls)")
	c := newRexCalls(t)
	if got, err := RexJSON(0, false, "block", "inspect", "block:02-lane", "--json"); err != nil || got.Len() != 0 {
		t.Fatal(got, err)
	}
	calls := c.calls()
	if len(calls) != 1 || !reflect.DeepEqual(calls[0]["argv"], []any{"--autostart=false", "block", "inspect", "block:02-lane",
		"--json"}) || calls[0]["REX_BLOCK"] != nil || calls[0]["REX_SESSION"] != nil || calls[0]["stdin_null"] != true ||
		calls[0]["stderr_null"] != false || len(c.running()) != 0 {
		t.Errorf("calls %v", calls)
	}
}

func TestACallAboutTheCallerKeepsItsScope(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newRexCalls)")
	c := newRexCalls(t)
	RexRun([]string{"block", "inspect", "block:01-caller", "--json"}, 0, true, "", nil)
	RexRun([]string{"whoami", "--json"}, 0, true, "", nil)
	RexRun([]string{"ls", "--json"}, 0, false, "", nil)
	var got []string
	for _, call := range c.calls() {
		got = append(got, fmt.Sprintf("%v %v %v", call["argv"], call["REX_BLOCK"], call["REX_SESSION"]))
	}
	want := []string{"[--autostart=false block inspect block:01-caller --json] block:01-caller session:01",
		"[--autostart=false whoami --json] block:01-caller session:01",
		"[--autostart=false ls --json] block:01-caller session:01"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%q", got)
	}
}

func rexFailure(err error) string {
	var failure *LaneError
	if !errors.As(err, &failure) || !failure.HasMux {
		return fmt.Sprintf("not a RexError: %v", err)
	}
	return fmt.Sprintf("%s|%d|%s", failure.Error(), failure.Status, failure.MuxCode)
}

func TestRexJSONReadsAnObjectAndNamesOutputThatIsNotJSON(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newRexCalls)")
	newRexCalls(t)
	for out, want := range map[string]string{`{"a": 1}`: `{"a": 1}`, "": "{}", "[1]": "{}"} {
		t.Setenv("FAKE_REX_OUT", out)
		if got, err := RexJSON(0, false, "ls", "--json"); err != nil || jsonvalue.Dump(got) != want {
			t.Errorf("%q: %v %v", out, got, err)
		}
	}
	t.Setenv("FAKE_REX_OUT", "not json")
	_, err := RexJSON(0, false, "block", "ls", "--json")
	if got := rexFailure(err); got != "rex block ls: output is not JSON|1|bad_json" {
		t.Error(got)
	}
}

func TestEachExitStatusMapsToItsError(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newRexCalls)")
	c := newRexCalls(t)
	failure := func(mode string, args ...string) string {
		t.Setenv("FAKE_REX_MODE", mode)
		_, err := RexRun(args, 0, false, "", nil)
		return rexFailure(err)
	}
	long := strings.Repeat("x", 300)
	for _, test := range []struct {
		mode string
		args []string
		want string
	}{
		{"exit:3:error: block not found\nmore\n", []string{"block", "inspect", "block:09", "--json"},
			"rex block inspect failed (agent_not_found)|3|agent_not_found"},
		{"exit:2:", []string{"block", "close", "block:09"}, "rex block close failed (exit 2)|2|exit 2"},
		{"exit:1:" + long + "\n", []string{"capture", "-b", "block:09"},
			"rex capture -b failed (" + long[:200] + ")|1|" + long[:200]},
		{"exit:4:error: connection refused\n", []string{"ls", "--json"},
			"rex ls --json failed (error: connection refused)|4|error: connection refused"},
	} {
		if got := failure(test.mode, test.args...); got != test.want {
			t.Errorf("%s: %s", test.mode, got)
		}
	}
	if len(c.running()) != 0 {
		t.Error("a call left in Current")
	}
}

func TestACallPastItsBoundIsKilledReapedAndUnresponsive(t *testing.T) {
	osTest(t, "it signals a real process")
	c := newRexCalls(t)
	t.Setenv("FAKE_REX_MODE", "hang")
	outcome := make(chan error, 1)
	began := time.Now()
	go func() {
		_, err := RexRun([]string{"block", "inspect", "block:09", "--json"}, 1.5, false, "", nil)
		outcome <- err
	}()
	waitUntil(10*time.Second, func() bool { return len(c.calls()) > 0 })
	seen := c.running()
	var err error
	select {
	case err = <-outcome:
	case <-time.After(20 * time.Second):
		t.Fatal("never returned")
	}
	if time.Since(began) > 10*time.Second || !reflect.DeepEqual(seen, [][]string{{c.rex, "--autostart=false", "block",
		"inspect", "block:09", "--json"}}) || len(c.running()) != 0 {
		t.Errorf("seen %v after %v", seen, time.Since(began))
	}
	if got := rexFailure(err); got != "rex block inspect failed (rex_unresponsive)|1|rex_unresponsive" {
		t.Error(got)
	}
	pid := int(c.calls()[0]["pid"].(float64))
	if syscall.Kill(pid, 0) != syscall.ESRCH {
		t.Errorf("%d is still there", pid)
	}
}

func TestACallThatCannotStartAndAMissingRex(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newRexCalls)")
	c := newRexCalls(t)
	t.Setenv("LANE_REX", c.tmp+"/absent")
	_, err := RexRun([]string{"ls", "--json"}, 0, false, "", nil)
	var failure *LaneError
	if !errors.As(err, &failure) || !failure.HasMux || failure.Status != 1 ||
		!strings.HasPrefix(failure.Error(), "rex ls --json: ") || failure.MuxCode == "" ||
		!strings.Contains(failure.Error(), failure.MuxCode) {
		t.Errorf("%v", err)
	}
	os.Unsetenv("LANE_REX")
	t.Setenv("PATH", c.tmp+"/empty")
	t.Setenv("HOME", c.tmp)
	_, err = RexRun([]string{"ls", "--json"}, 0, false, "", nil)
	if (errors.As(err, &failure) && failure.HasMux) || err == nil || err.Error() != "rex not found: install Rex, or set LANE_REX to its CLI" {
		t.Errorf("%v", err)
	}
}

func TestAFinishedCallGoesThroughStoppedWith(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newRexCalls)")
	newRexCalls(t)
	t.Setenv("FAKE_REX_MODE", "term")
	saved := finishedCall
	t.Cleanup(func() { finishedCall = saved })
	var codes []int
	finishedCall = func(code int) { codes = append(codes, code) }
	_, err := RexRun([]string{"ls", "--json"}, 0, false, "", nil)
	if got := rexFailure(err); got != "rex ls --json failed (exit -15)|-15|exit -15" ||
		!reflect.DeepEqual(codes, []int{-int(syscall.SIGTERM)}) {
		t.Errorf("%s %v", got, codes)
	}
}

func TestTheEventStreamRunsThroughTheClient(t *testing.T) {
	osTest(t, "it signals a real process")
	c := newRexCalls(t)
	stream, err := newRexStream([]string{"block:02-lane"}, "")
	if err != nil {
		t.Fatal(err)
	}
	inside := c.running()
	stream.Close()
	var events map[string]any
	for _, call := range c.calls() {
		if contains(stringsOf(call["argv"]), "events") {
			events = call
		}
	}
	if len(inside) != 1 || !contains(inside[0], "events") || events == nil ||
		!reflect.DeepEqual(events["argv"], []any{"--autostart=false", "events", "--all", "--json"}) ||
		events["REX_BLOCK"] != "block:01-caller" || events["REX_SESSION"] != "session:01" ||
		events["stdin_null"] != true || events["stderr_null"] != true || events["term_blocked"] != false ||
		len(c.running()) != 0 {
		t.Errorf("inside %v events %v", inside, events)
	}
	pid := int(events["pid"].(float64))
	if !waitUntil(5*time.Second, func() bool { return syscall.Kill(pid, 0) == syscall.ESRCH }) {
		t.Errorf("the stream %d still runs", pid)
	}
}

func openFDs() []string {
	entries, _ := os.ReadDir("/dev/fd")
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func TestAnEventStreamThatCannotStartIsUnavailable(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (newRexCalls)")
	c := newRexCalls(t)
	absent := c.tmp + "/absent"
	for _, test := range []struct {
		name string
		env  map[string]string
		drop string
	}{{"cannot start", map[string]string{"LANE_REX": absent}, ""},
		{"no rex", map[string]string{"PATH": c.tmp + "/empty", "HOME": c.tmp}, "LANE_REX"}} {
		for key, value := range test.env {
			t.Setenv(key, value)
		}
		if test.drop != "" {
			os.Unsetenv(test.drop)
		}
		before := openFDs()
		_, err := newRexStream([]string{"block:02-lane"}, "")
		if !eventsUnavailable(err) || !strings.HasPrefix(err.Error(), "rex events: ") {
			t.Fatalf("%s: %v", test.name, err)
		}
		if test.name == "cannot start" && !strings.Contains(err.Error(), absent) {
			t.Errorf("%s: %v", test.name, err)
		}
		if test.name == "no rex" && err.Error() != "rex events: rex not found: install Rex, or set LANE_REX to its CLI" {
			t.Errorf("%s: %v", test.name, err)
		}
		if after := openFDs(); !reflect.DeepEqual(after, before) || len(c.running()) != 0 || len(c.calls()) != 0 {
			t.Errorf("%s: fds %v -> %v, calls %v", test.name, before, after, c.calls())
		}
	}
}

func TestBoundedCall(t *testing.T) {
	osTest(t, "it signals a real process")
	fake := filepath.Join(t.TempDir(), "rex")
	writeScript(t, fake, "#!/bin/sh\necho \"$*\"; echo oops >&2; echo $$ > \"$0.pid\"\n"+
		"[ \"$2\" = hang ] && exec sleep 30; exit 5\n")
	call, err := provider.BoundedCall(provider.RexCommand(fake, []string{"x", "y"}, []string{"-S", "h"}), nil, 10, nil)
	if err != nil || call.Code != 5 || call.Stdout != "--autostart=false -S h x y\n" || call.Stderr != "oops\n" {
		t.Fatalf("%+v %v", call, err)
	}
	began := time.Now()
	_, err = provider.BoundedCall(provider.RexCommand(fake, []string{"hang"}, nil), nil, 0.5, nil)
	var timedOut *provider.ErrCallTimeout
	if !errors.As(err, &timedOut) || time.Since(began) > 10*time.Second {
		t.Errorf("%v after %v", err, time.Since(began))
	}
	var pid int
	fmt.Sscan(fileText(fake+".pid"), &pid)
	if syscall.Kill(pid, 0) != syscall.ESRCH {
		t.Errorf("%d is still there", pid)
	}
}
