package lane

// tools/mux/tests/lane/test_lane_forwarding.py, part 9 (ForwardedRexTests): a Rex host forwards as a Herdr machine
// does: the lane runs on the host's own Rex server, its pointer here.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	cutSSH = "#!/bin/sh\nuncut=\"$(dirname \"$0\")/ssh-uncut\"\nif [ -n \"$FAKE_SSH_CUT\" ]; then \"$uncut\" \"$@\" > /dev/null; " +
		"echo \"Connection to box2 closed by remote host.\" >&2; exit 255; fi\nexec \"$uncut\" \"$@\"\n"
	leakyZsh = "#!/bin/sh\nif [ -n \"$FAKE_PEER_REX_BLOCK\" ]; then export REX_BLOCK=\"$FAKE_PEER_REX_BLOCK\"; fi\nexec \"$(dirname \"$0\")/zsh-unleaked\" \"$@\"\n"
)

func newForwardedRex(t *testing.T) *remoteRex {
	inOSLayer(t)
	r := newRemoteRex(t)
	r.constants["mux_lane.forwarding.MACHINE_LABEL"] = "mac"
	return r
}

func (r *remoteRex) startThere(name string) {
	r.t.Helper()
	if started := r.lane([]string{"start", name, "--kind", "claude", "--machine", "box2", "--cwd", r.cwd}); started.code != 0 {
		r.t.Fatal(started)
	}
}

func (r *remoteRex) keptCursor(lane string) map[string]any {
	r.t.Helper()
	path := r.lanes + "/" + lane + "/.meta/cursor-" + rexCaller
	if !exists(path) {
		r.t.Fatal("no cursor of this caller kept here", path)
	}
	return readMap(r.t, path)
}

func (r *remoteRex) sentResult(name string) string {
	r.startThere(name)
	result := r.nameResult(name, r.tmp+"/"+name+"-result.md")
	if sent := r.lane([]string{"send", name, "go", "--no-wait"}); sent.code != 0 {
		r.t.Fatal(sent)
	}
	time.Sleep(1100 * time.Millisecond) // sleep mtime: a later mtime than the send's
	os.WriteFile(result, []byte("findings\nRESULT: done\n"), 0o644)
	return result
}

func cursorFilesIn(meta string) []string {
	found, _ := filepath.Glob(globEscape(meta) + "/cursor-*")
	return found
}

func TestARexHostLaneIsStartedPutListedReadAndClosedThere(t *testing.T) {
	r := newForwardedRex(t)
	started := r.lane([]string{"start", "fwd-r", "--kind", "claude", "--machine", "box2", "--cwd", r.cwd})
	if started.code != 0 || !strings.Contains(started.stdout, "forwarded to box2 (Rex)") {
		t.Fatal(started)
	}
	record := readMap(t, r.peerLanes+"/fwd-r/.meta/lane.json")
	pointer := readMap(t, r.lanes+"/fwd-r/.meta/forward.json")
	if record["backend"] != "rex" || record["coordinator_machine"] != "mac" || pointer["backend"] != "rex" || pointer["pane_id"] != record["pane_id"] {
		t.Fatal(record, pointer)
	}
	os.WriteFile(r.tmp+"/notes.txt", []byte("for the lane\n"), 0o644)
	if put := r.lane([]string{"put", "fwd-r", r.tmp + "/notes.txt"}); put.code != 0 || fileText(r.peerLanes+"/fwd-r/notes.txt") != "for the lane\n" {
		t.Fatal(put)
	}
	status := r.lane([]string{"status", "--json"})
	if row := rowsByLane(t, status.stdout)["fwd-r"]; status.code != 0 || row["machine"] != "box2" || row["pane_id"] != record["pane_id"] {
		t.Fatal(status)
	}
	if read := r.lane([]string{"read", "fwd-r"}); read.code != 0 {
		t.Fatal(read)
	}
	if closed := r.lane([]string{"close", "fwd-r"}); closed.code != 0 || exists(r.peerLanes+"/fwd-r/.meta/lane.json") || exists(r.lanes+"/fwd-r/.meta/forward.json") {
		t.Error(closed)
	}
}

func TestARexHostLaneIsSentToAndWaitedOnThereWithTheCursorHere(t *testing.T) {
	r := newForwardedRex(t)
	r.startThere("fwd-r")
	result := r.nameResult("fwd-r", r.tmp+"/rex-result.md")
	if sent := r.lane([]string{"send", "fwd-r", "go with spaces", "--no-wait"}); sent.code != 0 || !strings.Contains(fileText(r.peerLog), "go with spaces") {
		t.Fatal(sent)
	}
	if !exists(r.peerLanes+"/fwd-r/.meta/assignment.json") || exists(r.lanes+"/fwd-r/.meta/assignment.json") {
		t.Fatal("the record is not there only")
	}
	time.Sleep(1100 * time.Millisecond) // sleep mtime: a later mtime than the send's
	os.WriteFile(result, []byte("findings\nRESULT: done\n"), 0o644)
	waited := r.lane([]string{"wait", "fwd-r", "--foreground", "--timeout-min", "0.5"})
	sha := digestOf(t, result)
	if waited.code != 0 || !strings.Contains(waited.stdout, "RESULT: done") || assignmentOf(r.peerLanes, "fwd-r")["delivered"] != sha || r.keptCursor("fwd-r")["result"] != sha {
		t.Error(waited)
	}
}

func TestAWatchOverMachinesDeliversALaneHereByItsAssignmentRecord(t *testing.T) {
	r := newForwardedRex(t)
	r.startThere("fwd-r")
	if local := r.lane([]string{"start", "here-q", "--kind", "claude", "--cwd", r.cwd}); local.code != 0 {
		t.Fatal(local)
	}
	meta := r.lanes + "/here-q/.meta"
	result := r.nameResult("here-q", r.tmp+"/here.md")
	if sent := r.lane([]string{"send", "here-q", "work:1:" + result + ":RESULT: done", "--no-wait"}); sent.code != 0 {
		t.Fatal(sent)
	}
	watched := r.lane([]string{"watch", "fwd-r", "here-q", "--foreground", "--timeout-min", "0.5"})
	record := readMap(t, meta+"/assignment.json")
	cursor := readMap(t, meta+"/cursor-"+rexCaller)
	if watched.code != 0 || !strings.Contains(watched.stdout, "ends with 'RESULT: done'") || record["delivered"] != digestOf(t, result) ||
		cursor["send_id"] != record["send_id"] || cursor["result"] != record["delivered"] {
		t.Fatal(watched, record, cursor)
	}
	row, _ := json.Marshal(rowsByLane(t, r.lane([]string{"status", "--json"}).stdout)["here-q"])
	if strings.Contains(string(row), "result unread") {
		t.Fatal(string(row))
	}
	if failed := r.lane([]string{"send", "here-q", "error:the model is overloaded", "--no-wait"}); failed.code != 0 {
		t.Fatal(failed)
	}
	watched = r.lane([]string{"watch", "fwd-r", "here-q", "--foreground", "--timeout-min", "0.5"})
	failure, _ := readMap(t, meta+"/assignment.json")["failure"].(map[string]any)
	if !strings.Contains(watched.stdout, "here-q") || failure["line"] != "the model is overloaded" {
		t.Error(watched, failure)
	}
}

func TestASendRefusedThereByItsAssignmentRecordExits2HereAsALocalOne(t *testing.T) {
	r := newForwardedRex(t)
	r.startThere("fwd-r")
	first, used := r.tmp+"/first.md", r.tmp+"/used.md"
	r.nameResult("fwd-r", first)
	if sent := r.lane([]string{"send", "fwd-r", "task one", "--no-wait"}); sent.code != 0 {
		t.Fatal(sent)
	}
	record := fileText(r.peerLanes + "/fwd-r/.meta/assignment.json")
	if assignmentOf(r.peerLanes, "fwd-r")["result_path"] != first {
		t.Fatal(record)
	}
	os.WriteFile(used, []byte("old\nRESULT: done\n"), 0o644)
	start := readMap(t, r.peerLanes+"/fwd-r/.meta/lane.json")
	start["brief"], start["brief_result"] = r.tmp+"/brief.md", used
	r.writeJSON(r.peerLanes+"/fwd-r/.meta/lane.json", start)
	for _, mode := range [][]string{{"--no-wait"}, {"--foreground", "--timeout-min", "0.2"}, {"--thread", "thread-1"}} {
		refused := r.lane(append([]string{"send", "fwd-r", "--brief"}, mode...))
		if refused.code != 2 || strings.Count(refused.stderr, used+" is already used") != 1 || !strings.Contains(refused.stderr, "send --new-result") ||
			strings.Contains(refused.stdout, "already used") || strings.Contains(fileText(r.peerLog), "delegated root") ||
			exists(r.lanes+"/fwd-r/.meta/assignment.json") || fileText(r.peerLanes+"/fwd-r/.meta/assignment.json") != record {
			t.Error(mode, refused)
		}
	}
}

func TestAForwardedWaitKeepsTheCursorOnTheCallersMachine(t *testing.T) {
	r := newForwardedRex(t)
	result := r.sentResult("fwd-r")
	waited := r.lane([]string{"wait", "fwd-r", "--foreground", "--timeout-min", "0.5"})
	digest := digestOf(t, result)
	record := assignmentOf(r.peerLanes, "fwd-r")
	cursor := r.keptCursor("fwd-r")
	if waited.code != 0 || !strings.Contains(waited.stdout, "RESULT: done") || record["delivered"] != digest || len(cursorFilesIn(r.peerLanes+"/fwd-r/.meta")) != 0 ||
		cursor["send_id"] != record["send_id"] || cursor["result"] != digest || cursor["sent"] != record["sent"] {
		t.Fatal(waited, record, cursor)
	}
	if closed := r.lane([]string{"close", "fwd-r"}); closed.code != 0 {
		t.Fatal(closed)
	}
	entries, _ := os.ReadDir(r.lanes + "/fwd-r/.meta")
	for _, entry := range entries {
		if entry.Name() != "log" {
			t.Error("the closed lane's", entry.Name(), "stays here")
		}
	}
}

func TestARearmedForwardedWaitIsJudgedByTheCursorKeptHere(t *testing.T) {
	r := newForwardedRex(t)
	r.startThere("fwd-r")
	r.nameResult("fwd-r", r.tmp+"/fwd-r-result.md")
	if sent := r.lane([]string{"send", "fwd-r", "go", "--no-wait"}); sent.code != 0 {
		t.Fatal(sent)
	}
	time.Sleep(1100 * time.Millisecond) // sleep mtime: a later mtime than the send's
	os.MkdirAll(r.peerLanes+"/fwd-r/.meta", 0o755)
	line, _ := json.Marshal(map[string]any{"time": time.Now().Format("2006-01-02T15:04:05-0700"), "pane": "p", "kind": "summary", "text": "halfway there"})
	appendLine(r.peerLanes+"/fwd-r/.meta/checkpoints", string(line))
	// the checkpoint is there before each wait starts, and a wait judges what is there before its deadline: the
	// shortest window rules out its second report
	wait := []string{"wait", "fwd-r", "--foreground", "--timeout-min", "0.02"}
	if first := r.lane(wait, "FAKE_AGENT_MODE=working"); first.code != 4 || !strings.Contains(first.stdout, "halfway there") || r.keptCursor("fwd-r")["kind"] != "checkpoint" {
		t.Fatal(first)
	}
	if again := r.lane(wait, "FAKE_AGENT_MODE=working"); strings.Contains(again.stdout, "halfway there") {
		t.Fatal(again)
	}
	other := r.lane(append(wait, "--as", "reviewer"), "REX_BLOCK=", "FAKE_AGENT_MODE=working")
	if other.code != 4 || !strings.Contains(other.stdout, "halfway there") || !exists(r.lanes+"/fwd-r/.meta/cursor-reviewer") {
		t.Error(other)
	}
}

func TestAForwardedWatchKeepsTheCursorHereAndTheRecordThere(t *testing.T) {
	r := newForwardedRex(t)
	result := r.sentResult("fwd-r")
	watched := r.lane([]string{"watch", "fwd-r", "--foreground", "--timeout-min", "0.5"})
	digest := digestOf(t, result)
	record := assignmentOf(r.peerLanes, "fwd-r")
	cursor := r.keptCursor("fwd-r")
	if watched.code != 0 || !strings.Contains(watched.stdout, "RESULT: done") || record["delivered"] != digest || len(cursorFilesIn(r.peerLanes+"/fwd-r/.meta")) != 0 ||
		cursor["send_id"] != record["send_id"] || cursor["result"] != digest {
		t.Error(watched, record, cursor)
	}
}

func TestAForwardedWaitWritesTheFailureInTheRecordThere(t *testing.T) {
	r := newForwardedRex(t)
	r.startThere("fwd-r")
	if failed := r.lane([]string{"send", "fwd-r", "error:the model is overloaded", "--no-wait"}); failed.code != 0 {
		t.Fatal(failed)
	}
	waited := r.lane([]string{"wait", "fwd-r", "--foreground", "--timeout-min", "0.5"})
	record := assignmentOf(r.peerLanes, "fwd-r")
	failure, _ := record["failure"].(map[string]any)
	if !strings.Contains(waited.stdout, "the model is overloaded") || failure["line"] != "the model is overloaded" || len(cursorFilesIn(r.peerLanes+"/fwd-r/.meta")) != 0 ||
		exists(r.lanes+"/fwd-r/.meta/assignment.json") || r.keptCursor("fwd-r")["send_id"] != record["send_id"] {
		t.Error(waited, record)
	}
}

func TestAForwardedWaitNamesItsCallerByAsNeverByAPaneVariableThere(t *testing.T) {
	r := newForwardedRex(t)
	r.sentResult("fwd-r")
	r.wrapExecutable("zsh", "zsh-unleaked", leakyZsh)
	waited := r.lane([]string{"wait", "fwd-r", "--foreground", "--timeout-min", "0.5"}, "FAKE_PEER_REX_BLOCK=block:99-there")
	if waited.code != 0 || !strings.Contains(waited.stdout, "RESULT: done") || r.keptCursor("fwd-r")["send_id"] != assignmentOf(r.peerLanes, "fwd-r")["send_id"] ||
		exists(r.lanes+"/fwd-r/.meta/cursor-block:99-there") {
		t.Error(waited)
	}
}

func TestARearmAfterAKilledSSHConnectionReturnsTheResult(t *testing.T) {
	r := newForwardedRex(t)
	result := r.sentResult("fwd-r")
	r.wrapExecutable("ssh", "ssh-uncut", cutSSH)
	cut := r.lane([]string{"wait", "fwd-r", "--foreground", "--timeout-min", "0.5"}, "FAKE_SSH_CUT=1")
	digest := digestOf(t, result)
	record := assignmentOf(r.peerLanes, "fwd-r")
	if cut.code != 1 || strings.Contains(cut.stdout, "RESULT: done") || !strings.Contains(cut.stdout+cut.stderr, "lane wait fwd-r on box2:") ||
		record["delivered"] != digest || len(cursorFilesIn(r.lanes+"/fwd-r/.meta")) != 0 {
		t.Fatal(cut, record)
	}
	again := r.lane([]string{"wait", "fwd-r", "--foreground", "--timeout-min", "0.5"})
	cursor := r.keptCursor("fwd-r")
	if again.code != 0 || !strings.Contains(again.stdout, "RESULT: done") || !strings.Contains(again.stdout, "already delivered before") ||
		cursor["send_id"] != record["send_id"] || cursor["result"] != digest {
		t.Fatal(again, cursor)
	}
	third := r.lane([]string{"wait", "fwd-r", "--foreground", "--timeout-min", "0.05"}, "FAKE_AGENT_MODE=working")
	if strings.Contains(third.stdout, "RESULT: done") || !strings.Contains(third.stdout, "timed out") {
		t.Error(third)
	}
}
