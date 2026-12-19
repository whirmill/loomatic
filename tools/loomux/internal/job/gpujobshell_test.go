package job

// pi-packages/pi-gpu/test/test_gpu_job_shell.py's "mux-job runner" case (its pipe cases: gpujobpipe_test.go): the GPU kits'
// job shell (pi-gpu's gpu-job.ts SCRIPT, as Pi passes it to `bash -c`) under this runner's terminal (execute: a
// pseudo-terminal, its output to the window and to the plain log), as loomux-job runs a kit's job. The window shows
// the launcher's output live, the kit log keeps it with one exit marker, nothing of the environment snapshot shows,
// and the job ends with the launcher although a child of it still holds its output. The Python ran mux_job.core's
// Runner until the loomux switchover (#310). No network, Rex, Herdr or real launcher: the launcher is a fake.

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

// printScript prints gpu-job.ts's exported SCRIPT (node strips its types).
const printScript = `import { pathToFileURL } from "node:url";
const { SCRIPT } = await import(pathToFileURL(process.argv[2]).href);
process.stdout.write(SCRIPT);
`

// liveLauncher prints, waits (10 s at most) until the window has shown that line, prints to stdout and stderr, then
// exits 3 leaving a child that holds its stdout and stderr for a minute (as the SSH proxy holds the log).
const liveLauncher = `#!/bin/sh
echo "first line $*"
i=0; while [ ! -e "$GO" ] && [ "$i" -lt 100 ]; do sleep 0.1; i=$((i + 1)); done
[ -e "$GO" ] || { echo "the window never showed the first line"; exit 9; }
echo "second line"; echo "error line" >&2
sleep 60 & echo $! >"$HOLDER"
exit 3
`

const snapshotSecret = "unrelated-secret-value-4711"

func TestTheGPUJobShellRunsLiveUnderTheRunnerAndEndsWithItsLauncher(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		// CI sets node up for this test (_go-unit.yml's node input): never a silent skip there.
		if os.Getenv("CI") != "" || os.Getenv("GITHUB_ACTIONS") != "" {
			t.Fatal("no node on PATH in CI: the unit's _go-unit.yml call needs node: true")
		}
		t.Skip("node reads the job's shell from pi-gpu's runner")
	}
	root := t.TempDir()
	printer := filepath.Join(root, "print.mjs")
	if err := os.WriteFile(printer, []byte(printScript), 0o644); err != nil {
		t.Fatal(err)
	}
	script, err := exec.Command(node, printer, gokit.RepoPath(t, "pi-packages/pi-gpu/gpu-job.ts")).Output()
	if err != nil || len(script) == 0 {
		t.Fatalf("gpu-job.ts SCRIPT: %v", err)
	}
	launcher := filepath.Join(root, "fake-launcher")
	if err := os.WriteFile(launcher, []byte(liveLauncher), 0o755); err != nil {
		t.Fatal(err)
	}
	// Every bash a job may get: the one on PATH and macOS's /bin/bash 3.2.
	var bashes []string
	for _, candidate := range []string{"bash", "/bin/bash"} {
		if found, err := exec.LookPath(candidate); err == nil && !slices.Contains(bashes, found) {
			bashes = append(bashes, found)
		}
	}
	if len(bashes) == 0 {
		t.Fatal("no bash")
	}
	for index, bash := range bashes {
		t.Run(strconv.Itoa(index), func(t *testing.T) {
			runGPUJobShell(t, filepath.Join(root, "case"+strconv.Itoa(index)), bash, string(script), launcher)
		})
	}
}

func runGPUJobShell(t *testing.T, dir, bash, script, launcher string) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	holder, snapshot, kitLog, runnerLog := filepath.Join(dir, "holder.pid"), filepath.Join(dir, "env-snapshot"),
		filepath.Join(dir, "job.log"), filepath.Join(dir, "runner.log")
	gate := filepath.Join(dir, "go")
	os.WriteFile(snapshot, []byte("export GO="+gate+"\nexport HOLDER="+holder+"\nexport SNAPSHOT_SECRET='"+
		snapshotSecret+"'\n"), 0o644)
	os.WriteFile(kitLog, []byte("a previous run\n"), 0o644)
	command := helper(t, "execute", runnerLog, "", bash, "-c", script, "gpu colab-job", snapshot, kitLog, "colab-llm",
		launcher, "start", "T4")
	command.Env = []string{"PATH=" + gokit.SystemPath(), childMode + "=execute"}
	command.Dir = dir
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	out, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	command.Stderr = command.Stdout
	started := time.Now()
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		endGroup(command)
		if data, err := os.ReadFile(holder); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
				syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	}()
	var window []string
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		scanner := bufio.NewScanner(out)
		for scanner.Scan() {
			line := strings.TrimRight(scanner.Text(), "\r")
			window = append(window, line)
			if strings.HasPrefix(line, "first line") {
				os.WriteFile(gate, nil, 0o644)
			}
		}
	}()
	select {
	case <-closed:
	case <-time.After(20 * time.Second):
		t.Fatal("the window's output stayed open: the job did not end with its launcher")
	}
	elapsed := time.Since(started)
	err = command.Wait()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	// The launcher saw its first line in the window before going on (live, not at the end) and its exit code is the
	// job's; the window closed although its child still held the launcher's output.
	if code != 3 || elapsed > 15*time.Second {
		t.Fatalf("exit %d after %v: %q", code, elapsed, window)
	}
	if _, err := os.Stat(holder); err != nil {
		t.Fatalf("the launcher's child never started: %q", window)
	}
	plain, _ := os.ReadFile(runnerLog)
	for name, lines := range map[string][]string{"window": window, "runner log": strings.Split(strings.TrimRight(
		string(plain), "\n"), "\n")} {
		head := "[colab-llm] fake-launcher start: output below and in " + kitLog + " (Pi: /gpu colab log)"
		if len(lines) != 5 || lines[0] != head || lines[4] != "[colab-llm] exit 3" {
			t.Fatalf("%s: %q", name, lines)
		}
		middle := slices.Sorted(slices.Values(lines[1:4]))
		if !slices.Equal(middle, []string{"error line", "first line start T4", "second line"}) {
			t.Fatalf("%s: %q", name, lines)
		}
	}
	// The kit log has the whole output and one exit marker, last; nothing of the snapshot is anywhere.
	data, _ := os.ReadFile(kitLog)
	text := string(data)
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if !slices.Equal(slices.Sorted(slices.Values(lines[:len(lines)-1])), []string{"error line", "first line start T4",
		"second line"}) || !strings.HasSuffix(text, "\n[colab-llm] exit 3\n") || strings.Count(text, "exit 3") != 1 {
		t.Fatalf("kit log %q", text)
	}
	if strings.Contains(strings.Join(window, "\n")+string(plain)+text, snapshotSecret) {
		t.Fatal("the snapshot's secret showed")
	}
	if _, err := os.Stat(snapshot); err == nil {
		t.Fatal("the snapshot was kept")
	}
}
