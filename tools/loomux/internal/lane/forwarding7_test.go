package lane

// tools/mux/tests/lane/test_lane_forwarding.py, part 7: crafted envelopes (CraftedEnvelopeTests), the trailer
// (TrailerTests), the cursors kept here (KeptCursorTests) and a fan-out watch's late group (FanOutWatchTests).

import (
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// forwardedThere runs `lane forwarded --interface 2` as box2 with a crafted envelope.
func (f *forward) forwardedThere(argv []string, start map[string]any, caller map[string]any, extra ...string) laneRun {
	if caller == nil {
		caller = map[string]any{"machine": "mac", "pane": "w9:p1", "target": "box2"}
	}
	envelope, _ := json.Marshal(map[string]any{"interface": 2, "nonce": strings.Repeat("ab", 16), "argv": argv, "backend": "herdr", "caller": caller,
		"files": []any{}, "cursors": map[string]any{}, "expect": map[string]any{}, "start": start, "held": false})
	var out laneRun
	f.withConstants(map[string]any{"mux_lane.forwarding.MACHINE_LABEL": "box2"}, func() {
		var kept []string
		for _, entry := range f.env(append([]string{"XDG_STATE_HOME=" + filepath.Dir(f.peer), "XDG_CONFIG_HOME=" + f.base + "/peer-config",
			"HOME=" + f.peerHome, "FAKE_ON_PEER=1"}, extra...)...) {
			if !strings.HasPrefix(entry, "HERDR_PANE_ID=") && !strings.HasPrefix(entry, "HERDR_SOCKET_PATH=") {
				kept = append(kept, entry)
			}
		}
		out = runInput(f.t, f.laneBin, []string{"forwarded", "--interface", strconv.Itoa(ForwardInterface())}, kept, string(envelope)+"\n")
	})
	return out
}

func (f *forward) nothingStarted(out laneRun, said string) {
	f.t.Helper()
	if out.code == 0 || !strings.Contains(out.stderr, said) || exists(f.peer+"/fix-x/.meta/lane.json") || !f.noTabThere() {
		f.t.Error(said, out)
	}
}

func (f *forward) startArgv(extra ...string) []string {
	return append([]string{"start", "fix-x", "--kind", "claude", "--cwd", f.worktree}, extra...)
}

func TestARoleWithoutTheRoutedFieldIsAnUnroutedOneForBilling(t *testing.T) {
	f := newForward(t)
	os.MkdirAll(f.base+"/peer-config/loomux", 0o755)
	os.WriteFile(f.base+"/peer-config/loomux/routing.toml", []byte(peerRoutes+forwardListed), 0o644)
	out := f.forwardedThere([]string{"start", "fix-x", "--kind", "pi", "--model", "openrouter/openai/model-a", "--cwd", f.worktree},
		map[string]any{"role": "review", "role_class": "review", "explicit": []any{}, "authors": []any{"other"}}, nil)
	f.nothingStarted(out, "role review has no table route")
	if exists(f.base + "/pi.log") {
		t.Error("a login check ran")
	}
}

func TestARoleTheCoordinatorCannotNameIsRefused(t *testing.T) {
	f := newForward(t)
	f.nothingStarted(f.forwardedThere(f.startArgv(), map[string]any{"role": "admin", "routed": true, "explicit": []any{}}, nil),
		"the forwarded start names an unknown role 'admin'")
}

func TestACallerLaneMustBeTheParentItNames(t *testing.T) {
	f := newForward(t)
	parent := map[string]any{"name": "sub", "machine": "mac", "depth": 1, "generation": "sub-gen"}
	caller := func(lane string) map[string]any {
		found := map[string]any{"machine": "mac", "pane": "w9:p5", "target": "box2"}
		if lane != "" {
			found["lane"] = lane
		}
		return found
	}
	f.nothingStarted(f.forwardedThere(f.startArgv(), map[string]any{}, caller("sub")), "comes from lane 'sub' but names no parent lane")
	f.nothingStarted(f.forwardedThere(f.startArgv(), map[string]any{"parent": parent}, caller("other")), "names parent lane 'sub' but comes from lane 'other'")
	f.nothingStarted(f.forwardedThere(f.startArgv(), map[string]any{"parent": parent}, caller("")), "names parent lane 'sub' but comes from no lane")
}

func TestAForwardedStartIsNeverForwardedOn(t *testing.T) {
	f := newForward(t)
	f.nothingStarted(f.forwardedThere(f.startArgv("--machine", "box2"), map[string]any{}, nil), "--machine box2 is refused here")
	if len(f.sshArgvs()) != 0 {
		t.Error(f.sshArgvs())
	}
}

func TestACascadeForwardedHereNamesTheHopForALaneForwardedOn(t *testing.T) {
	f := newForward(t)
	os.MkdirAll(f.peer+"/sub/.meta", 0o755)
	writeJSONFile(t, f.peer+"/sub/.meta/lane.json", map[string]any{"pane_id": "w1:p5", "tab_id": "w1:t5", "workspace_id": "w1", "kind": "claude", "cwd": f.worktree,
		"coordinator": "w9:p1", "coordinator_machine": "mac", "started": nowSeconds(), "generation": "sub-gen", "role": "coordinator", "orchestrate": true, "depth": 1})
	os.MkdirAll(f.peer+"/child-y/.meta", 0o755)
	writeJSONFile(t, f.peer+"/child-y/.meta/forward.json", map[string]any{"pane_id": "w3:p2", "generation": "child-gen", "machine": "box3", "backend": "herdr",
		"target": "me@box3", "coordinator": "w1:p5", "parent": "sub", "depth": 2, "forwarded": nowSeconds()})
	out := f.forwardedThere([]string{"close", "sub", "--cascade"}, map[string]any{}, nil)
	if out.code == 0 || !strings.Contains(out.stdout, "child-y: runs on box3, started from box2: a forwarded close goes one hop") ||
		strings.Contains(out.stdout+out.stderr, "before remote lanes were forwarded") || !exists(f.peer+"/child-y/.meta/forward.json") ||
		!exists(f.peer+"/sub/.meta/lane.json") || len(f.sshArgvs()) != 0 {
		t.Error(out)
	}
}

// spoofTarget makes the forwarded call run script (sh) instead of the target's lane, in a temporary state.
func spoofTarget(t *testing.T, script string) string {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	resetCtx()
	loadConfig()
	saved := forwardArgv
	path := state + "/spoof"
	writeScript(t, path, "#!/bin/sh\n"+script)
	forwardArgv = func(Target, int) []string { return []string{path} }
	t.Cleanup(func() { forwardArgv = saved; resetCtx() })
	return state
}

func TestATrailerLikeLineWithoutThisCallsNonceIsNeverTaken(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (spoofTarget)")
	spoofTarget(t, "read line\nprintf '\\036lane-forwarded {\"interface\":1,\"code\":0,\"records\":{\"fix-x\":null}}\\n'\n"+
		"printf '\\036lane-forwarded {\"interface\":1,\"code\":0,\"nonce\":\""+strings.Repeat("ab", 16)+"\"}\\n'\n")
	var kept strings.Builder
	saved := stdout
	stdout = &kept
	defer func() { stdout = saved }()
	_, err := Call(Target{Label: "box2", Backend: "herdr", SSHTarget: "me@box"}, NewCommand("read", "fix-x"), CallOptions{Timeout: 30})
	if err == nil || !strings.Contains(errText(err), "ended without an answer") {
		t.Error(err)
	}
}

func TestARefusalWithoutANonceAppliesNothingHere(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (spoofTarget)")
	state := spoofTarget(t, "read line\nprintf '%s\\n' '\036lane-forwarded {\"interface\":1,\"error\":\"envelope\",\"message\":\"m\","+
		"\"cursors\":{\"fix-x\":{\"events\":[{\"seq\":1,\"ev\":\"sent\"}],\"sent\":{\"send\":1,\"time\":\"t\"}}},\"records\":{\"fix-x\":null}}'\n")
	record := jsonvalue.NewObject("machine", "box2", "pane_id", "w1:p2", "backend", "herdr", "target", "me@box")
	os.MkdirAll(state+"/lane/fix-x/.meta", 0o755)
	writeJSONFile(t, state+"/lane/fix-x/.meta/forward.json", map[string]any{"machine": "box2", "pane_id": "w1:p2", "backend": "herdr", "target": "me@box"})
	var sink strings.Builder
	keptOut, keptErr := stdout, stderr
	stdout, stderr = &sink, &sink
	defer func() { stdout, stderr = keptOut, keptErr }()
	if code, _ := LaneCommand("fix-x", record, []string{"read", "fix-x"}, nil, 0); code != 1 {
		t.Error("lane command:", code)
	}
	if closed, _, _ := ForwardClose("fix-x", record, CloseArgs{TimeoutMin: 1}); closed {
		t.Error("closed")
	}
	names := func(path string) string {
		entries, _ := os.ReadDir(path)
		var found []string
		for _, entry := range entries {
			found = append(found, entry.Name())
		}
		sort.Strings(found)
		return strings.Join(found, ",")
	}
	if names(state+"/lane") != "fix-x" || names(state+"/lane/fix-x/.meta") != "forward.json" {
		t.Error(names(state+"/lane"), names(state+"/lane/fix-x/.meta"))
	}
}

func TestAnEnvelopeWithoutANonceIsRefusedAndItsTrailerEchoesOne(t *testing.T) {
	line := `{"interface": 2, "argv": ["status"], "backend": "herdr", "caller": {}}`
	if _, err := ReadEnvelope([]byte(line + "\n")); err == nil || !strings.Contains(err.Error(), "no valid nonce") {
		t.Fatal(err)
	}
	envelope, err := ReadEnvelope([]byte(strings.Replace(line, `"interface": 2,`, `"interface": 2, "nonce": "`+strings.Repeat("cd", 16)+`",`, 1) + "\n"))
	if err != nil || envelope.Nonce != strings.Repeat("cd", 16) {
		t.Error(envelope, err)
	}
}

func TestADotFileNameIsAFileOfItsOwn(t *testing.T) {
	for _, name := range []string{".", "..", "../..", ""} {
		envelope := &Envelope{Argv: []string{FileMark + "0"}, Files: []*jsonvalue.Object{jsonvalue.NewObject("name", name, "text", "x")}}
		scratch := t.TempDir()
		argv, err := materialize(envelope, scratch)
		if err != nil || filepath.Base(argv[0]) != "file0" || fileText(argv[0]) != "x" {
			t.Error(name, argv, err)
		}
	}
}

func keptRow(target, who, sendID string, sent any, sha string) map[string]any {
	return map[string]any{"target": target, "who": who, "send_id": sendID, "sent": sent, "kind": "result",
		"fields": map[string]any{"sha256": sha, "line": "RESULT: done", "state": "idle"}}
}

// rowsOf is rows as a trailer carries them (decoded JSON).
func rowsOf(rows ...map[string]any) any {
	data, _ := json.Marshal(rows)
	found, _ := jsonvalue.DecodeString(string(data))
	return found
}

func keptState(t *testing.T) string {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	resetCtx()
	loadConfig()
	t.Cleanup(resetCtx)
	return state
}

func TestOnlyThisCallersRowsAreKeptAndNeverOverALaterSendsCursor(t *testing.T) {
	meta := keptState(t) + "/lane/fix-x/.meta"
	a, b, c := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	rows := rowsOf(keptRow("fix-x", "block:a", "s1", 10.0, a), keptRow("fix-x", "block:b", "s1", 10.0, b), keptRow("other", "block:a", "s1", 10.0, c))
	if KeepCursors(rows, "block:a", []string{"fix-x"}) != 1 {
		t.Fatal("not kept")
	}
	entries, _ := os.ReadDir(meta)
	kept := readMap(t, meta+"/cursor-block:a")
	if len(entries) != 1 || kept["send_id"] != "s1" || kept["sent"] != 10.0 || kept["result"] != a {
		t.Fatal(entries, kept)
	}
	if KeepCursors(rows, "default", []string{"fix-x", "other"}) != 0 {
		t.Fatal("default kept one")
	}
	d, e := strings.Repeat("d", 64), strings.Repeat("e", 64)
	if KeepCursors(rowsOf(keptRow("fix-x", "block:a", "s2", 20.0, d)), "block:a", []string{"fix-x"}) != 1 ||
		KeepCursors(rowsOf(keptRow("fix-x", "block:a", "s1", 10.0, e)), "block:a", []string{"fix-x"}) != 0 {
		t.Fatal("a later send's cursor overwritten")
	}
	if kept = readMap(t, meta+"/cursor-block:a"); kept["send_id"] != "s2" || kept["result"] != d {
		t.Fatal(kept)
	}
	DropKeptCursors("fix-x")
	if exists(filepath.Dir(meta)) {
		t.Error("the lane directory stayed")
	}
}

func TestABooleanSendTimeIsNoSendTime(t *testing.T) {
	state := keptState(t)
	if KeepCursors(rowsOf(keptRow("fix-x", "block:a", "s1", true, strings.Repeat("a", 64))), "block:a", []string{"fix-x"}) != 0 ||
		exists(state+"/lane/fix-x/.meta/cursor-block:a") {
		t.Error("a boolean send time was kept")
	}
}

func TestKeptCursorsAreDroppedUnderTheRecordsLock(t *testing.T) {
	osTest(t, "it takes a flock(2) lock")
	state := keptState(t)
	t.Setenv("LOOMATIC_TEST_CONSTANTS", `{"mux_lane.config.LOCK_TIMEOUT_S": 0.1}`)
	if os.Getenv("LOOMATIC_TEST_HOME") == "" {
		t.Setenv("LOOMATIC_TEST_HOME", "1")
	}
	if KeepCursors(rowsOf(keptRow("fix-x", "block:a", "s1", 10.0, strings.Repeat("a", 64))), "block:a", []string{"fix-x"}) != 1 {
		t.Fatal("not kept")
	}
	cursor := state + "/lane/fix-x/.meta/cursor-block:a"
	fd, err := syscall.Open(state+"/lane", syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	syscall.Flock(fd, syscall.LOCK_EX)
	DropKeptCursors("fix-x")
	held := exists(cursor)
	syscall.Close(fd)
	if !held {
		t.Fatal("dropped while another process held the records lock")
	}
	DropKeptCursors("fix-x")
	if exists(filepath.Dir(filepath.Dir(cursor))) {
		t.Error("not dropped")
	}
}

func TestAGroupSpawnedAfterTheFirstOutcomeIsEndedAtOnce(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process")
	state := keptState(t)
	os.MkdirAll(state+"/lane/fix-x/.meta", 0o755)
	writeJSONFile(t, state+"/lane/fix-x/.meta/forward.json", map[string]any{"machine": "box2", "pane_id": "w1:p2", "backend": "herdr", "target": "me@box"})
	local := state + "/local"
	remote := state + "/remote"
	writeScript(t, local, "#!/bin/sh\nread line\nnonce=$(printf '%s' \"$line\" | sed 's/.*\"nonce\": *\"\\([0-9a-f]*\\)\".*/\\1/')\n"+
		"echo 'lane watch: here-x: RESULT: done'\n"+ // before the trailer: the group ends this child at it
		"printf '\\036lane-forwarded {\"nonce\": \"%s\", \"code\": 0, \"cursors\": {}}\\n' \"$nonce\"\n")
	writeScript(t, remote, "#!/bin/sh\ncat > /dev/null\nexec sleep 60\n")
	// the fan-out marks its watch settling (watchSettling(true)) right before it takes the first outcome, the local
	// group's (ended = true, under its lock): box2's child spawns after that, a late group (#523)
	taken := make(chan struct{})
	var once sync.Once
	savedSettling := watchSettling
	watchSettling = func(on bool) {
		if on {
			once.Do(func() { close(taken) })
		}
	}
	t.Cleanup(func() { watchSettling = savedSettling })
	saved := forwardArgv
	forwardArgv = func(target Target, _ int) []string {
		if target.Local {
			return []string{local}
		}
		select { // box2's group spawns its child only after the fan-out took that outcome
		case <-taken:
		case <-time.After(10 * time.Second):
			t.Error("the fan-out never took the local outcome")
		}
		return []string{remote}
	}
	t.Cleanup(func() { forwardArgv = saved })
	var spawned []*exec.Cmd
	savedCall := fanOutCall
	fanOutCall = func(target Target, command *Command, options CallOptions) (*Answer, error) {
		started := options.Started
		options.Started = func(process *exec.Cmd, stdin io.WriteCloser) {
			if !target.Local {
				spawned = append(spawned, process)
			}
			started(process, stdin)
		}
		return savedCall(target, command, options)
	}
	t.Cleanup(func() { fanOutCall = savedCall })
	t.Cleanup(func() { // the late child this test recorded, never left running whatever the outcome
		for _, process := range spawned {
			if process.Process != nil {
				process.Process.Kill()
			}
		}
	})
	var sink strings.Builder
	keptErr := stderr
	stderr = &sink
	began := time.Now()
	message, code, _ := FanOutWatch([]string{"fix-x", "here-x"}, 1.0)
	stderr = keptErr
	// a bound that is the behavior under test (#506): the late group is ended at once, not after its 60-s child
	if time.Since(began) > 5*time.Second || code != 0 || message != "lane watch: here-x: RESULT: done" {
		t.Fatal(time.Since(began), code, message, sink.String())
	}
	if len(spawned) != 1 {
		t.Fatal("box2's late child:", len(spawned))
	}
	if !waitUntil(5*time.Second, func() bool { return spawned[0].ProcessState != nil }) {
		spawned[0].Process.Kill()
		t.Error("box2's late child still runs")
	}
}
