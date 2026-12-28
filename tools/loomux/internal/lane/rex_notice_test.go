package lane

// tools/mux/tests/lane/test_lane_rex_notice.py: a Rex lane notice is an OSC 9 notification on the caller's terminal,
// never an unread line in notices.jsonl. The notice helpers are shared's (mux_shared): tested here black-box (real
// ptys, a fake rex and ps on PATH), as shared has no mock seams.

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/loomux/internal/pty"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// testTerminal is a pty standing for the caller's Rex block: what its master got, and its terminal's path.
type testTerminal struct {
	path string
	mu   sync.Mutex
	got  bytes.Buffer
}

func newTerminal(t *testing.T) *testTerminal {
	t.Helper()
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	terminal := &testTerminal{path: slave.Name()}
	t.Cleanup(func() { master.Close(); slave.Close() })
	go func() {
		buffer := make([]byte, 4096)
		for {
			n, err := master.Read(buffer)
			terminal.mu.Lock()
			terminal.got.Write(buffer[:n])
			terminal.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	return terminal
}

// shown is what the terminal got within timeout (sooner once something came and stopped).
func (terminal *testTerminal) shown(timeout time.Duration) []byte {
	deadline, size := time.Now().Add(timeout), -1
	for time.Now().Before(deadline) {
		terminal.mu.Lock()
		now := terminal.got.Len()
		terminal.mu.Unlock()
		if now > 0 && now == size {
			break
		}
		size = now
		time.Sleep(100 * time.Millisecond) // sleep poll: until the terminal's output stops growing
	}
	terminal.mu.Lock()
	defer terminal.mu.Unlock()
	return append([]byte{}, terminal.got.Bytes()...)
}

// holdGuardLock is a leftover lock of the retired lane guard (its exclusive flock on lane-guard/lock).
func (f *rexFixture) holdGuardLock() {
	path := f.stateHome + "/lane-guard/lock"
	os.MkdirAll(f.stateHome+"/lane-guard", 0o755)
	handle, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o644)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { handle.Close() })
	if err := syscall.Flock(int(handle.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.t.Fatal(err)
	}
	data, _ := json.Marshal(map[string]any{"pid": os.Getpid(), "block": "block:99-guard", "started": nowSeconds()})
	handle.Write(data)
}

func TestACheckpointIsAnOsc9NotificationOnTheCallersTerminalAndIsNotSpooled(t *testing.T) {
	f := newRexFixture(t)
	block := f.start("lane-n", "claude", "idle")["pane_id"].(string)
	terminal := newTerminal(t)
	noted := f.lane([]string{"checkpoint", "need a decision"}, "REX_BLOCK="+block, "LOOMATIC_LANE=lane-n",
		"CLAUDE_CODE_SESSION_ID=lane-session", "LOOMUX_NOTICE_TTY="+terminal.path)
	if noted.code != 0 || !bytes.Contains(terminal.shown(5*time.Second), []byte("\x1b]9;Lane lane-n: checkpoint: need a decision\x07")) ||
		!strings.Contains(noted.stderr, "notice: Lane lane-n: checkpoint: need a decision") || exists(f.lanes+"/notices.jsonl") {
		t.Error(noted)
	}
}

func TestWithNoTerminalNothingIsSpooledEvenWithALeftoverGuardLock(t *testing.T) {
	f := newRexFixture(t)
	block := f.start("lane-g", "claude", "idle")["pane_id"].(string)
	env := []string{"REX_BLOCK=" + block, "LOOMATIC_LANE=lane-g", "CLAUDE_CODE_SESSION_ID=lane-session"}
	alone := f.lane([]string{"checkpoint", "nobody reads a spool"}, append(env, "LOOMUX_NOTICE_TTY=none")...)
	if alone.code != 0 || !strings.Contains(alone.stderr, "notice: Lane lane-g: checkpoint: nobody reads a spool") ||
		exists(f.lanes+"/notices.jsonl") {
		t.Error(alone)
	}
	gone := f.lane([]string{"checkpoint", "a vanished terminal"}, append(env, "LOOMUX_NOTICE_TTY="+f.tmp+"/no-such-tty")...)
	if gone.code != 0 || exists(f.lanes+"/notices.jsonl") {
		t.Error(gone)
	}
	f.holdGuardLock()
	held := f.lane([]string{"checkpoint", "no guard relays this"}, append(env, "LOOMUX_NOTICE_TTY=none")...)
	if held.code != 0 || !strings.Contains(held.stderr, "notice: Lane lane-g: checkpoint: no guard relays this") ||
		exists(f.lanes+"/notices.jsonl") {
		t.Error(held)
	}
}

func TestANoticeShownOnTheTerminalIsNotSpooledEvenWithALeftoverGuardLock(t *testing.T) {
	f := newRexFixture(t)
	block := f.start("lane-t", "claude", "idle")["pane_id"].(string)
	f.holdGuardLock()
	terminal := newTerminal(t)
	noted := f.lane([]string{"checkpoint", "once is enough"}, "REX_BLOCK="+block, "LOOMATIC_LANE=lane-t",
		"CLAUDE_CODE_SESSION_ID=lane-session", "LOOMUX_NOTICE_TTY="+terminal.path)
	if noted.code != 0 || !bytes.Contains(terminal.shown(5*time.Second), []byte("\x1b]9;Lane lane-t: checkpoint: once is enough\x07")) ||
		exists(f.lanes+"/notices.jsonl") {
		t.Error(noted)
	}
}

func TestACodexWakeThatFailsFallsBackToTheCallersTerminal(t *testing.T) {
	f := newRexFixture(t)
	f.start("lane-cq", "claude", "idle")
	terminal := newTerminal(t)
	path := f.tmp + "/cq.md"
	f.writeJSON(f.lanes+"/lane-cq.sent", map[string]any{"v": 2, "time": nowSeconds() - 5, "send": 1, "file": path})
	writeScript(t, path, "RESULT: done\n")
	failing := f.tmp + "/failing-codex-bin"
	os.MkdirAll(failing, 0o755)
	writeScript(t, failing+"/codex", "#!/bin/sh\necho 'no app-server' >&2\nexit 1\n")
	f.nameResult("lane-cq", path)
	done := f.lane([]string{"wait", "lane-cq", "--thread", "thread-cq", "--no-detach"},
		"PATH="+gokit.SystemPath(failing, f.bin), "CLAUDE_CODE_SESSION_ID=", "LOOMUX_NOTICE_TTY="+terminal.path)
	if done.code != 0 || !bytes.Contains(terminal.shown(5*time.Second), []byte("\x1b]9;Lane lane-cq needs its coordinator")) ||
		exists(f.lanes+"/notices.jsonl") || !strings.Contains(fileText(f.lanes+"/lane-cq/.meta/log"),
		"fell back to a Rex notification") {
		t.Error(done)
	}
}

func TestAnOsc9NoticeIsOneLineWithoutControlCharactersAndBounded(t *testing.T) {
	if got := shared.OSC9("a\x1b]0;evil\x07 b\n c"); got != "\x1b]9;a ]0;evil  b c\x07" {
		t.Errorf("%q", got)
	}
	if got := shared.OSC9(strings.Repeat("x", 1000)); len(got) != len("\x1b]9;\x07")+400 {
		t.Errorf("%d", len(got))
	}
}

func TestAnOsc9NoticeIsBoundedInBytesSoOneWriteTakesItWhole(t *testing.T) {
	for _, text := range []string{strings.Repeat("é", 1000), strings.Repeat("\U0001f600", 1000),
		strings.Repeat("x", 399) + strings.Repeat("é", 5)} {
		sequence := shared.OSC9(text)
		if len(sequence) > len("\x1b]9;\x07")+shared.NoticeMax || !strings.HasPrefix(sequence, "\x1b]9;") ||
			!strings.HasSuffix(sequence, "...\x07") || !utf8.ValidString(sequence) {
			t.Errorf("%q...: %d bytes", text[:5], len(sequence))
		}
	}
}

func TestABusyTerminalGetsTheRestOfTheSequenceNeverHalfOfIt(t *testing.T) {
	osTest(t, "a kernel pseudo-terminal (pty.Open) whose buffer it fills, drained on the real clock")
	// The Python mocks os.write (a short write, then EAGAIN); here the terminal's buffer is really full: the notice's
	// write is short or refused until the reader drains it, within NoticeWriteS.
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	defer slave.Close()
	filler, err := syscall.Open(slave.Name(), syscall.O_WRONLY|syscall.O_NONBLOCK|syscall.O_NOCTTY|syscall.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	for { // fill the terminal until it takes nothing more
		if _, err := syscall.Write(filler, bytes.Repeat([]byte("."), 256)); err != nil {
			break
		}
	}
	syscall.Close(filler)
	t.Setenv("LOOMUX_NOTICE_TTY", slave.Name())
	t.Setenv("LOOMUX_NOTICE_TTY_ANCHOR", "")
	os.Unsetenv("LOOMUX_NOTICE_TTY_ANCHOR")
	var got bytes.Buffer
	read := make(chan struct{})
	go func() {
		// sleep unmarked: the notice's first write finds the terminal full: a refused write (EAGAIN inside
		// shared.WriteAll) leaves no mark, and reading the pty to look would drain it
		time.Sleep(200 * time.Millisecond) // the notice's first write finds the terminal full
		buffer := make([]byte, 4096)
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) && !bytes.Contains(got.Bytes(), []byte("whole\x07")) {
			n, err := master.Read(buffer)
			got.Write(buffer[:n])
			if err != nil {
				break
			}
		}
		close(read)
	}()
	if !shared.TerminalNotice("split notice: whole") {
		t.Fatal("not written")
	}
	<-read
	if !bytes.Contains(got.Bytes(), []byte("\x1b]9;split notice: whole\x07")) {
		t.Errorf("%q", got.Bytes()[max(0, got.Len()-80):])
	}
}

func process(parent int, tty, started string) shared.Process {
	return shared.Process{Parent: parent, TTY: tty, Started: started}
}

// ancestorTerminal is ancestor_terminal (TerminalAnchor without a root, its path).
func ancestorTerminal(pid int, table map[int]shared.Process) any {
	if path, _, ok := shared.TerminalAnchor(pid, table, 0); ok {
		return path
	}
	return nil
}

func anchorOf(pid int, table map[int]shared.Process, root int) any {
	if path, anchor, ok := shared.TerminalAnchor(pid, table, root); ok {
		return [2]any{path, anchor}
	}
	return nil
}

func TestTheRexBlocksTerminalIsItsProgramsOrTheOutermostUpTheChain(t *testing.T) {
	start := "Mon Dec  7 16:53:11 2026"
	table := map[int]shared.Process{40: process(30, "??", start), 30: process(20, "?", start),
		20: process(10, "ttys006", start), 10: process(5, "ttys006", "Mon Dec  7 09:00:00 2026"), 5: process(1, "??", start),
		1: process(0, "??", start)}
	nested := map[int]shared.Process{7374: process(78211, "ttys010", start), 78211: process(77471, "ttys003", start),
		77471: process(80795, "ttys003", "Mon Dec  7 09:00:00 2026"), 80795: process(1, "??", start), 1: process(0, "??", start)}
	for _, test := range []struct {
		got, want any
	}{
		{ancestorTerminal(40, table), "/dev/ttys006"},
		{anchorOf(40, table, 0), [2]any{"/dev/ttys006", 10}},
		{anchorOf(40, table, 10), [2]any{"/dev/ttys006", 10}},
		{anchorOf(40, table, 20), [2]any{"/dev/ttys006", 20}},
		{anchorOf(7374, nested, 0), [2]any{"/dev/ttys003", 77471}},
		{anchorOf(7374, nested, 77471), [2]any{"/dev/ttys003", 77471}},
		{anchorOf(7374, nested, 80795), nil},
		{anchorOf(7374, nested, 9004242), nil},
		{anchorOf(40, table, 30), nil},
		{anchorOf(20, map[int]shared.Process{20: process(10, "pts/3", start)}, 0), [2]any{"/dev/pts/3", 20}},
		{ancestorTerminal(40, map[int]shared.Process{40: process(30, "??", ""), 30: process(1, "-", ""), 1: process(0, "?", "")}), nil},
		{ancestorTerminal(5, map[int]shared.Process{5: process(6, "?", ""), 6: process(5, "?", "")}), nil},
		{ancestorTerminal(5, map[int]shared.Process{5: process(6, "pts/1", ""), 6: process(5, "pts/1", "")}), "/dev/pts/1"},
		{ancestorTerminal(99, table), nil},
	} {
		if test.got != test.want {
			t.Errorf("%v, want %v", test.got, test.want)
		}
	}
}

func TestRexNamesTheBlocksProgramOrNothing(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process")
	tmp := t.TempDir()
	os.MkdirAll(tmp+"/bin", 0o755)
	writeScript(t, tmp+"/bin/rex", "#!/bin/sh\necho \"$*\" > \"$PROBE_REX_ARGS\"\nprintf %s \"$PROBE_REX_OUT\"\n"+
		"exit \"${PROBE_REX_EXIT:-0}\"\n")
	t.Setenv("PATH", gokit.SystemPath(tmp+"/bin"))
	t.Setenv("PROBE_REX_ARGS", tmp+"/rex-process.args")
	for _, test := range []struct {
		out, code string
		want      int
	}{
		{`{"child": {"pid": 55203, "name": "claude"}, "foreground": {"pid": 9}}`, "0", 55203},
		{`{"child": {"pid": 55203}}`, "3", 0}, {`{"child": null}`, "0", 0}, {"not json", "0", 0}, {`["child"]`, "0", 0},
		{`{"child": {"pid": true}}`, "0", 0}, {`{"child": {"pid": 1}}`, "0", 0}, {`{"child": {"pid": "55203"}}`, "0", 0},
	} {
		t.Setenv("PROBE_REX_OUT", test.out)
		t.Setenv("PROBE_REX_EXIT", test.code)
		if got := shared.RexBlockProgram("block:01-x"); got != test.want {
			t.Errorf("%s exit %s: %d", test.out, test.code, got)
		}
	}
	if args := strings.Fields(fileText(tmp + "/rex-process.args")); strings.Join(args, " ") !=
		"--autostart=false block call -b block:01-x process" {
		t.Errorf("args %v", args)
	}
	t.Setenv("PATH", tmp+"/empty-bin")
	t.Setenv("HOME", tmp)
	if got := shared.RexBlockProgram("block:01-x"); got != 0 {
		t.Errorf("no rex: %d", got)
	}
}

// noticeEnv clears the variables the notice reads and sets extra.
func noticeEnv(t *testing.T, extra map[string]string) {
	for _, key := range []string{"LOOMUX_NOTICE_TTY", "LOOMUX_NOTICE_TTY_ANCHOR", "REX_BLOCK", "HERDR_ENV", "HERDR_PANE_ID",
		"TMUX", "STY", "ZELLIJ", "TERM_PROGRAM", "SSH_TTY", "SSH_CONNECTION"} {
		t.Setenv(key, "")
		os.Unsetenv(key)
	}
	for key, value := range extra {
		t.Setenv(key, value)
	}
}

func TestOnlyARexTerminalCallerGetsATerminalNotice(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process")
	// The Python mocks process_table and rex_block_program; here a fake rex on PATH logs every call, and the cases
	// that must look for no terminal must not call it. The cases with a table go through BlockTerminal(table).
	tmp := t.TempDir()
	os.MkdirAll(tmp+"/bin", 0o755)
	writeScript(t, tmp+"/bin/rex", "#!/bin/sh\necho \"$*\" >> \"$PROBE_REX_ARGS\"\nprintf %s \"$PROBE_REX_OUT\"\n")
	t.Setenv("PATH", gokit.SystemPath(tmp+"/bin"))
	t.Setenv("PROBE_REX_ARGS", tmp+"/rex.args")
	rex := map[string]string{"REX_BLOCK": "block:01-x"}
	with := func(extra map[string]string) map[string]string {
		merged := map[string]string{}
		for _, part := range []map[string]string{rex, extra} {
			for key, value := range part {
				merged[key] = value
			}
		}
		return merged
	}
	for _, extra := range []map[string]string{{}, with(map[string]string{"HERDR_ENV": "1"}),
		with(map[string]string{"TMUX": "/t,1,0"}), with(map[string]string{"STY": "1.pts"}),
		{"HERDR_ENV": "1", "HERDR_PANE_ID": "p1"}, with(map[string]string{"HERDR_PANE_ID": "p1"}),
		with(map[string]string{"ZELLIJ": "0"}), with(map[string]string{"TERM_PROGRAM": "iTerm.app"}),
		with(map[string]string{"TERM_PROGRAM": "vscode"})} {
		if len(extra) == 0 {
			extra = map[string]string{}
		}
		noticeEnv(t, extra)
		if shared.NoticeTerminal() != "" || shared.TerminalNotice("never shown") {
			t.Errorf("%v: a terminal", extra)
		}
		shared.RememberTerminal()
		if os.Getenv("LOOMUX_NOTICE_TTY") != "none" || os.Getenv("LOOMUX_NOTICE_TTY_ANCHOR") != "" || exists(tmp+"/rex.args") {
			t.Errorf("%v: remembered %q %q, rex %q", extra, os.Getenv("LOOMUX_NOTICE_TTY"), os.Getenv("LOOMUX_NOTICE_TTY_ANCHOR"),
				fileText(tmp+"/rex.args"))
		}
	}
	me := os.Getpid()
	table := map[int]shared.Process{me: process(9000007, "ttys042", "Mon Dec  7 10:00:00 2026"),
		9000007: process(1, "ttys042", "Mon Dec  7 09:00:00 2026"), 1: process(0, "??", "Mon Dec  7 08:00:00 2026")}
	ssh := map[string]string{"SSH_TTY": "/dev/ttys042", "SSH_CONNECTION": "10.0.0.1 5 10.0.0.2 22"}
	for _, test := range []struct {
		extra   map[string]string
		program string
		want    string
	}{
		{with(map[string]string{"TERM_PROGRAM": "rex"}), `{"child": {"pid": 9000007}}`, "/dev/ttys042"},
		{rex, "", "/dev/ttys042"}, {with(ssh), "", ""}, {with(ssh), `{"child": {"pid": 9000007}}`, "/dev/ttys042"},
		{rex, `{"child": {"pid": 9004242}}`, ""},
	} {
		noticeEnv(t, test.extra)
		os.Remove(tmp + "/rex.args")
		t.Setenv("PROBE_REX_OUT", test.program)
		path, anchor, _ := shared.BlockTerminal(table)
		if path != test.want || !strings.Contains(fileText(tmp+"/rex.args"), "block call -b block:01-x process") {
			t.Errorf("%v %s: %q", test.extra, test.program, path)
		}
		if test.want != "" && anchor != 9000007 {
			t.Errorf("%v: anchor %d", test.extra, anchor)
		}
	}
}

func TestARememberedTerminalWhoseAnchorIsGoneOrElsewhereGetsNothing(t *testing.T) {
	osTest(t, "it starts a real child process (runProgram)")
	terminal := newTerminal(t)
	gone := runProgram(t, "/bin/sh", []string{"-c", "echo $$"}, os.Environ())
	mine := runProgram(t, "ps", []string{"-o", "lstart=", "-p", fmt.Sprint(os.Getpid())}, append(os.Environ(), "LC_ALL=C"))
	started := strings.TrimSpace(mine.stdout)
	for _, anchor := range []string{strings.TrimSpace(gone.stdout) + " " + started, fmt.Sprintf("%d %s", os.Getpid(), started),
		fmt.Sprintf("%d Mon Jan  1 00:00:00 2001", os.Getpid()), "garbage", fmt.Sprint(os.Getpid())} {
		t.Setenv("LOOMUX_NOTICE_TTY", terminal.path)
		t.Setenv("LOOMUX_NOTICE_TTY_ANCHOR", anchor)
		if shared.TerminalNotice("to a stranger") {
			t.Errorf("%q: shown", anchor)
		}
	}
	if shown := terminal.shown(500 * time.Millisecond); len(shown) != 0 {
		t.Errorf("%q", shown)
	}
}

func TestARememberedTerminalWhoseAnchorStartedAtAnotherTimeGetsNothing(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process")
	// The Python mocks subprocess.run for ps; here a fake ps on PATH answers the terminal and a start time.
	terminal := newTerminal(t)
	started := "Mon Dec  7 09:00:00 2026"
	fake := t.TempDir()
	writeScript(t, fake+"/ps", "#!/bin/sh\necho '"+strings.TrimPrefix(terminal.path, "/dev/")+" "+started+"'\n")
	t.Setenv("PATH", fake+":"+os.Getenv("PATH"))
	for _, anchor := range []string{"9004242 Mon Jan  1 00:00:00 2001", "9004242 Mon Dec  7 09:00:01 2026"} {
		t.Setenv("LOOMUX_NOTICE_TTY", terminal.path)
		t.Setenv("LOOMUX_NOTICE_TTY_ANCHOR", anchor)
		if shared.TerminalNotice("to a reused pid") {
			t.Errorf("%q: shown", anchor)
		}
	}
	if shown := terminal.shown(500 * time.Millisecond); len(shown) != 0 {
		t.Errorf("%q", shown)
	}
	t.Setenv("LOOMUX_NOTICE_TTY_ANCHOR", "9004242 "+started)
	if !shared.TerminalNotice("to the anchor's block") ||
		!bytes.Contains(terminal.shown(5*time.Second), []byte("\x1b]9;to the anchor's block\x07")) {
		t.Error("not shown to the anchor's block")
	}
}

func TestAWriteThatTakesNothingOrAFdPastSelectEndsOrNaps(t *testing.T) {
	// The Python mocks os.write (0 taken) and select (ValueError past FD_SETSIZE). Without a seam in shared, the Go
	// side is held to what a real fd shows: a write the fd refuses ends at once (no spin until NoticeWriteS).
	began := time.Now()
	if shared.WriteAll(99999, []byte("\x1b]9;x\x07")) || time.Since(began) > 500*time.Millisecond {
		t.Errorf("a closed fd: after %v", time.Since(began))
	}
}

func TestOnlyACharacterDeviceUnderDevIsOpened(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process")
	terminal := newTerminal(t)
	tmp := t.TempDir()
	plain := tmp + "/plain"
	writeScript(t, plain, "")
	fifo := tmp + "/fifo"
	syscall.Mkfifo(fifo, 0o644)
	link := tmp + "/link-to-tty"
	os.Symlink(terminal.path, link)
	os.Unsetenv("LOOMUX_NOTICE_TTY_ANCHOR")
	for _, path := range []string{plain, fifo, link, "/dev/stdin", "/dev/no-such-device", "relative", "/dev/null"} {
		t.Setenv("LOOMUX_NOTICE_TTY", path)
		done := make(chan bool, 1)
		go func() { done <- shared.TerminalNotice("not a terminal") }() // a FIFO opened for writing would block
		select {
		case shown := <-done:
			if shown {
				t.Errorf("%s: shown", path)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: opened (blocked on it)", path)
		}
	}
	if fileText(plain) != "" || len(terminal.shown(500*time.Millisecond)) != 0 {
		t.Error("written")
	}
}

func TestADetachingRexWaitRemembersTheTerminalBeforeItForks(t *testing.T) {
	saved := sharedDetach
	t.Cleanup(func() { sharedDetach = saved })
	t.Setenv(shared.DetachedEnv, "")
	os.Unsetenv(shared.DetachedEnv)
	for _, test := range []struct {
		backend  string
		remember bool
	}{{"rex", true}, {"herdr", false}} {
		resetCtx()
		LauncherBackend = test.backend
		var asked []bool
		sharedDetach = func(remember bool) (bool, error) {
			asked = append(asked, remember)
			return false, nil
		}
		Detach(nil)
		if len(asked) != 1 || asked[0] != test.remember {
			t.Errorf("%s: %v", test.backend, asked)
		}
	}
}

// runPtyProbe is the probe's block terminal bytes; rex: "block" (Rex names the block's program), "fails" or "other".
func runPtyProbe(t *testing.T, text string, remember bool, tool, rex string) ([]byte, string) {
	t.Helper()
	probe := t.TempDir()
	os.MkdirAll(probe+"/bin", 0o755)
	writeScript(t, probe+"/bin/rex", "#!/bin/sh\necho \"$*\" >> \"$PROBE_REX_ARGS\"\n[ -n \"$PROBE_REX_FAIL\" ] && exit 1\n"+
		"cat \"$PROBE_REX_ANSWER\"\n")
	answer := probe + "/answer.json"
	if rex == "other" {
		writeScript(t, answer, `{"child": {"pid": 9999999}}`)
	}
	var environ []string
	dropped := map[string]bool{"LOOMUX_NOTICE_TTY": true, "LOOMUX_NOTICE_TTY_ANCHOR": true, "HERDR_ENV": true,
		"HERDR_PANE_ID": true, "TMUX": true, "STY": true, "ZELLIJ": true, "SSH_TTY": true, "SSH_CONNECTION": true,
		"PROBE_REX_FAIL": true, testChildEnv: true}
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if !dropped[key] {
			environ = append(environ, entry)
		}
	}
	remembered := "0"
	if remember {
		remembered = "1"
	}
	done := probe + "/probe.done"
	environ = append(environ, "REX_BLOCK=block:01-probe", "TERM_PROGRAM=rex", "PATH="+probe+"/bin:"+os.Getenv("PATH"),
		"PROBE_REX_ARGS="+probe+"/rex.args", "PROBE_REX_ANSWER="+answer, "PROBE_TEXT="+text, "PROBE_REMEMBER="+remembered,
		"PROBE_DONE="+done, "PROBE_TOOL="+tool, probeEnv+"=outer")
	if rex == "fails" {
		environ = append(environ, "PROBE_REX_FAIL=1")
	}
	self, _ := os.Executable()
	ran := runDetachedProgram(t, self, environ)
	if ran.code != 0 || !strings.Contains(fileText(probe+"/rex.args"), "block call -b block:01-probe process") {
		t.Fatalf("%s\nrex: %s", ran, fileText(probe+"/rex.args"))
	}
	if tool == "pty" {
		shownInTool, _ := hex.DecodeString(strings.TrimSpace(fileText(done + ".tool")))
		if bytes.Contains(shownInTool, []byte("\x1b]9;")) {
			t.Errorf("a notice in the tool's pty: %q", shownInTool)
		}
	}
	shown, _ := hex.DecodeString(strings.TrimSpace(ran.stdout))
	return shown, strings.TrimSpace(fileText(done))
}

// runDetachedProgram runs program in a new session (no terminal: nothing above the test's ptys can be taken for the
// block's), bounded by 60 s.
func runDetachedProgram(t *testing.T, program string, environ []string) laneRun {
	t.Helper()
	command := exec.Command(program)
	command.Env = environ
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	var out, errOut bytes.Buffer
	command.Stdout, command.Stderr = &out, &errOut
	timer := time.AfterFunc(60*time.Second, func() { command.Process.Kill() })
	err := command.Run()
	timer.Stop()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return laneRun{code, out.String(), errOut.String()}
}

func TestACommandWithNoTerminalReachesItsRexBlocksTerminal(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (runPtyProbe)")
	for _, rex := range []string{"block", "fails"} {
		if shown, _ := runPtyProbe(t, "walk probe: from a shell tool", false, "pipe", rex); !bytes.Contains(shown,
			[]byte("\x1b]9;walk probe: from a shell tool\x07")) {
			t.Errorf("%s: %q", rex, shown)
		}
	}
}

func TestACommandInAToolsOwnPtyReachesTheRexBlocksTerminal(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (runPtyProbe)")
	for _, rex := range []string{"block", "fails"} {
		if shown, _ := runPtyProbe(t, "pty probe: from a tool pty", false, "pty", rex); !bytes.Contains(shown,
			[]byte("\x1b]9;pty probe: from a tool pty\x07")) {
			t.Errorf("%s: %q", rex, shown)
		}
	}
}

func TestADetachedProcessUsesTheTerminalRememberedBeforeItDetached(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (runPtyProbe)")
	for _, test := range [][2]string{{"pipe", "block"}, {"pty", "block"}, {"pty", "fails"}} {
		shown, verdict := runPtyProbe(t, "detached probe: a wait woke nobody", true, test[0], test[1])
		if verdict != "sent" || !bytes.Contains(shown, []byte("\x1b]9;detached probe: a wait woke nobody\x07")) {
			t.Errorf("%v: %s %q", test, verdict, shown)
		}
	}
}

func TestABlockWhoseProgramIsNotTheCallersAncestorGetsNothing(t *testing.T) {
	osTest(t, "a script it writes runs as a real child process (runPtyProbe)")
	for _, remember := range []bool{false, true} {
		shown, verdict := runPtyProbe(t, "stranger probe", remember, "pty", "other")
		if bytes.Contains(shown, []byte("\x1b]9;")) || (remember && verdict != "not sent") {
			t.Errorf("%v: %s %q", remember, verdict, shown)
		}
	}
}
