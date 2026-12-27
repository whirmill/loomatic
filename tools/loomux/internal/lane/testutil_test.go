package lane

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// mustObject is a JSON object literal.
func mustObject(text string) *jsonvalue.Object {
	object := jsonvalue.DecodeObject(text)
	if object == nil {
		panic("not a JSON object: " + text)
	}
	return object
}

var _ = testing.Verbose

// runProgram runs program with args in environ: its exit code and output (bounded by 60 s).
func runProgram(t *testing.T, program string, args []string, environ []string) laneRun {
	t.Helper()
	return runProgramIn(t, "", program, args, environ)
}

// runProgramIn is runProgram in the working directory dir ("": this process's).
func runProgramIn(t *testing.T, dir, program string, args []string, environ []string) laneRun {
	t.Helper()
	command := exec.Command(program, args...)
	command.Env, command.Dir = environ, dir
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

// jsonRows is a JSON list of objects (status --json).
func jsonRows(t *testing.T, text string) []map[string]any {
	t.Helper()
	var rows []map[string]any
	if err := json.Unmarshal([]byte(text), &rows); err != nil {
		t.Fatalf("%v: %q", err, text)
	}
	return rows
}

// writeScript writes an executable file.
func writeScript(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
}

// assign writes a lane's assignment record as a send's, keyed to the pane identity its start record names (a server
// and an instance are added to the start record when it has none). sent: the send's time.
func assign(t *testing.T, directory, lane string, sent float64, resultFile, sendID string, fields map[string]any) map[string]any {
	t.Helper()
	startPath := filepath.Join(directory, lane, ".meta", "lane.json")
	start := map[string]any{}
	data, err := os.ReadFile(startPath)
	if err != nil {
		t.Fatal(err)
	}
	json.Unmarshal(data, &start)
	if _, ok := start["server"]; !ok {
		start["server"] = "fake-server"
	}
	if _, ok := start["instance"]; !ok {
		start["instance"] = "fake-instance-" + lane
	}
	data, _ = json.Marshal(start)
	replaceRecord(t, startPath, data)
	provider := "herdr"
	if backend, ok := start["backend"].(string); ok && backend != "" {
		provider = backend
	}
	if sendID == "" {
		sendID = "send-" + lane
	}
	var result any
	if resultFile != "" {
		result = resultFile
	}
	record := map[string]any{"v": 1, "target": lane, "provider": provider, "server": start["server"],
		"pane": start["pane_id"], "instance": start["instance"], "send_id": sendID, "result_path": result, "sent": sent,
		"submitted": nil, "checkpoints": nil, "announced": nil, "delivered": nil, "failure": nil,
		"updated": float64(time.Now().UnixNano()) / 1e9}
	for key, value := range fields {
		record[key] = value
	}
	data, _ = json.Marshal(record)
	os.MkdirAll(filepath.Dir(startPath), 0o755)
	replaceRecord(t, filepath.Join(directory, lane, ".meta", "assignment.json"), data)
	return record
}

// replaceRecord writes a lane's record as lane does (shared.ReplaceFile: a rename). A watch may follow the lane already,
// woken by the write itself: os.WriteFile's empty file, before its data, read as a lane with no start record, which a
// --mine watch dropped as gone for good (#584).
func replaceRecord(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := shared.ReplaceFile(path, data, false, 0o644); err != nil {
		t.Fatal(err)
	}
}

// detachedSleep is a process in its own group whose parent exits at once (a running loomux-job's runner and job group);
// it is killed with the test.
func detachedSleep(t *testing.T) int {
	t.Helper()
	out, err := exec.Command("/bin/sh", "-c", "set -m; sleep 120 </dev/null >/dev/null 2>&1 & echo $!").Output()
	if err != nil {
		t.Fatal(err)
	}
	var pid int
	fmt.Sscan(string(out), &pid)
	t.Cleanup(func() {
		syscall.Kill(-pid, syscall.SIGKILL)
		syscall.Kill(pid, syscall.SIGKILL)
	})
	return pid
}

// writeJob writes a loomux-job record (mux_job's layout) owned by lane ("" for none), with its log and, when finished,
// its result.
func writeJob(t *testing.T, root, name, lane, state, backend string, pid int, log string, endedAgo float64,
	extra map[string]any) string {
	t.Helper()
	directory := filepath.Join(root, "loomux-job", backend)
	os.MkdirAll(filepath.Join(directory, name, ".meta"), 0o700)
	now := float64(time.Now().UnixNano()) / 1e9
	record := map[string]any{"name": name, "token": "tok-" + name, "state": state, "summary": "pytest",
		"backend": backend, "started_at": now - endedAgo - 30, "created_at": now - endedAgo - 31, "cwd": "/tmp"}
	if lane != "" {
		record["owner_lane"] = lane
	}
	if state == "running" {
		record["runner_pid"], record["job_pgid"] = pid, pid
	} else {
		code, outcome := 1, "BLOCKED exit 1"
		if state == "done" {
			code, outcome = 0, "done"
		}
		record["ended_at"], record["duration_s"], record["exit_code"] = now-endedAgo, 30.0, code
		os.WriteFile(filepath.Join(directory, name+".result"), []byte("loomux-job "+name+"\nRESULT: "+outcome+"\n"), 0o644)
	}
	for key, value := range extra {
		record[key] = value
	}
	data, _ := json.Marshal(record)
	os.WriteFile(filepath.Join(directory, name+".json"), data, 0o644)
	os.WriteFile(filepath.Join(directory, name, ".meta", "log"), []byte(log), 0o644)
	return directory
}

func processAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

// stopProcesses ends what leader started that is still this test binary's, in leader's session (session: it ran
// setsid) or else its process group, and waits up to timeout for their end: the leader and what it started, one that
// moved to a group of its own included (a foreground wait's ownGroup: the peer side of a forwarded wait, a `lane
// forwarded` run under the fake ssh, survives a kill of its caller's group, sees the caller's stdin close and writes
// its stop under the test's directories; on macOS still at their removal, "directory not empty", #425). It fails the
// test when one is left, leader is refused or the processes cannot be listed (processesOf).
func stopProcesses(t *testing.T, leader int, session bool, timeout time.Duration) {
	t.Helper()
	if err := endProcesses(leader, session, false, timeout); err != nil {
		t.Error(err)
	}
}

// endProcesses kills the processes of leader's session or group that are this binary's (processesOf; held: leader is
// this test's unreaped child) until none is left, an error past timeout.
func endProcesses(leader int, session, held bool, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		members, err := processesOf(leader, session, held)
		if err != nil || len(members) == 0 {
			return err
		}
		for _, pid := range members {
			syscall.Kill(pid, syscall.SIGKILL)
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("processes %v of %d still run %v after their kill", members, leader, timeout)
		}
		time.Sleep(20 * time.Millisecond) // sleep poll: until the processes ended
	}
}

// runMark marks what this test binary started: the run's own temporary home (gokit.Main sets it, after the package's
// variables), which its fixtures' environments carry to every child; "" without one. Linux reads it in a process's
// environment (ownProcess); macOS cannot, and takes the processes that run this binary instead.
var runMark = sync.OnceValue(func() string {
	if home := os.Getenv(gokit.TestHome); home != "" {
		return gokit.TestHome + "=" + home
	}
	return ""
})

// processesOf are the processes of leader's session (or process group) that this test binary started, itself never.
// Only leader's descendants carry its pid as their session or group while one of them lives (no pid is reused while
// a session or group of that number exists), but once they all ended leader's pid may name another's: all of them are
// this binary's while leader is known to be (held: this test's unreaped child, or one of this run's: ownProcess), else
// only this run's. A leader of 1 or less, this process or its own session or group is refused: a
// kill of every process the user owns, or the test's own.
func processesOf(leader int, session, held bool) ([]int, error) {
	if leader <= 1 || leader == os.Getpid() || leader == syscall.Getpgrp() {
		return nil, fmt.Errorf("refused to end the processes of %d: not a run of this test's", leader)
	}
	if own, err := unix.Getsid(0); err != nil || leader == own {
		return nil, fmt.Errorf("refused to end the processes of %d: not a run of this test's", leader)
	}
	out, err := exec.Command("ps", "-A", "-o", "pid=").Output()
	if err != nil {
		return nil, fmt.Errorf("ps: %w", err)
	}
	all := held || ownProcess(leader)
	var members []int
	for _, field := range strings.Fields(string(out)) {
		pid, err := strconv.Atoi(field)
		if err != nil {
			return nil, fmt.Errorf("ps listed %q", field)
		}
		if pid <= 1 || pid == os.Getpid() {
			continue
		}
		var of int
		if session {
			of, err = unix.Getsid(pid)
		} else {
			of, err = unix.Getpgid(pid)
		}
		if err == nil && of == leader && (all || ownProcess(pid)) {
			members = append(members, pid)
		}
	}
	return members, nil
}
