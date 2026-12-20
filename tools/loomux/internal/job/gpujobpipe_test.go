package job

// The port of pi-gpu's test_gpu_job_shell.py pipe cases and test_gpu_job_backend.py, which it replaced (#312): the GPU
// kits' job shell (gpu-job.ts's SCRIPT) under each bash with a fake launcher, its output on a pipe (the window), and
// the runner's muxBackend() asking loomux for the backend. The same shell under this runner's terminal is
// gpujobshell_test.go's. No network, Azure, Vast, Colab, Rex, Herdr, real loomux or real launcher: fakes only.

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

// gpuJobNode is node, or a skip outside CI (CI sets node up for this unit: never a silent skip there).
func gpuJobNode(t *testing.T) string {
	node, err := exec.LookPath("node")
	if err != nil {
		if os.Getenv("CI") != "" || os.Getenv("GITHUB_ACTIONS") != "" {
			t.Fatal("no node on PATH in CI: the unit's _go-unit.yml call needs node: true")
		}
		t.Skip("node reads pi-gpu's runner")
	}
	return node
}

// gpuJobScript is gpu-job.ts's SCRIPT, the job's shell as Pi passes it to `bash -c`.
func gpuJobScript(t *testing.T, root string) string {
	printer := filepath.Join(root, "print.mjs")
	if err := os.WriteFile(printer, []byte(printScript), 0o644); err != nil {
		t.Fatal(err)
	}
	script, err := exec.Command(gpuJobNode(t), printer, gokit.RepoPath(t, "pi-packages/pi-gpu/gpu-job.ts")).Output()
	if err != nil || len(script) == 0 {
		t.Fatalf("gpu-job.ts SCRIPT: %v", err)
	}
	return string(script)
}

// jobBashes is every bash a job may get: the one on PATH and macOS's /bin/bash 3.2.
func jobBashes(t *testing.T) []string {
	var bashes []string
	for _, candidate := range []string{"bash", "/bin/bash"} {
		if found, err := exec.LookPath(candidate); err == nil && !slices.Contains(bashes, found) {
			bashes = append(bashes, found)
		}
	}
	if len(bashes) == 0 {
		t.Fatal("no bash")
	}
	return bashes
}

func killHolder(holder string) {
	if data, err := os.ReadFile(holder); err == nil {
		if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
			syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

// runPipeJob runs the job's shell with its output on a pipe (the window); it creates $GO once the window shows the
// launcher's first line: the exit code, the window and how long until the pipe closed.
func runPipeJob(t *testing.T, bash, script, launcher, dir, snapshot, kitLog string) (int, string, time.Duration) {
	command := exec.Command(bash, "-c", script, "gpu colab-job", snapshot, kitLog, "colab-llm", launcher, "start", "T4")
	command.Env = []string{"PATH=" + gokit.SystemPath()}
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
		// The job's process group (the shell, its follower) and the launcher's leftover child.
		syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
		killHolder(filepath.Join(dir, "holder.pid"))
	}()
	var window strings.Builder
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		reader := bufio.NewReader(out)
		for {
			line, err := reader.ReadString('\n')
			window.WriteString(line)
			if strings.HasPrefix(line, "first line") {
				os.WriteFile(filepath.Join(dir, "go"), nil, 0o644)
			}
			if err != nil {
				return
			}
		}
	}()
	select {
	case <-closed:
	case <-time.After(20 * time.Second):
		t.Fatal("the window's pipe stayed open: the job did not end with its launcher")
	}
	elapsed := time.Since(started)
	err = command.Wait()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return code, window.String(), elapsed
}

func TestTheWindowFollowsTheLauncherLiveAndTheJobEndsWithIt(t *testing.T) {
	root := t.TempDir()
	script := gpuJobScript(t, root)
	launcher := filepath.Join(root, "fake-launcher")
	if err := os.WriteFile(launcher, []byte(liveLauncher), 0o755); err != nil {
		t.Fatal(err)
	}
	for index, bash := range jobBashes(t) {
		dir := filepath.Join(root, "pipe"+strconv.Itoa(index))
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		holder, snapshot, kitLog := filepath.Join(dir, "holder.pid"), filepath.Join(dir, "env-snapshot"), filepath.Join(dir, "job.log")
		os.WriteFile(snapshot, []byte("export GO="+filepath.Join(dir, "go")+"\nexport HOLDER="+holder+
			"\nexport SNAPSHOT_SECRET='"+snapshotSecret+"'\n"), 0o644)
		os.WriteFile(kitLog, []byte("a previous run\n"), 0o644)
		code, window, closed := runPipeJob(t, bash, script, launcher, dir, snapshot, kitLog)
		// The launcher saw its first line in the window before going on (live, not at the end) and its exit code is
		// the job's; the window closed although its child still held the launcher's output.
		if _, err := os.Stat(holder); code != 3 || err != nil || closed > 15*time.Second {
			t.Fatalf("%s: exit %d after %v: %q", bash, code, closed, window)
		}
		lines := strings.Split(strings.TrimRight(window, "\n"), "\n")
		head := "[colab-llm] fake-launcher start: output below and in " + kitLog + " (Pi: /gpu colab log)"
		if len(lines) != 5 || lines[0] != head || lines[4] != "[colab-llm] exit 3" ||
			!slices.Equal(slices.Sorted(slices.Values(lines[1:4])), []string{"error line", "first line start T4", "second line"}) {
			t.Fatalf("%s: window %q", bash, lines)
		}
		// The kit log has the whole output and one exit marker, last; nothing of the snapshot is anywhere.
		data, _ := os.ReadFile(kitLog)
		text := string(data)
		logged := strings.Split(strings.TrimRight(text, "\n"), "\n")
		if !slices.Equal(slices.Sorted(slices.Values(logged[:len(logged)-1])), []string{"error line", "first line start T4", "second line"}) ||
			!strings.HasSuffix(text, "\n[colab-llm] exit 3\n") || strings.Count(text, "exit 3") != 1 {
			t.Fatalf("%s: kit log %q", bash, text)
		}
		if strings.Contains(window+text, snapshotSecret) {
			t.Fatalf("%s: the snapshot's secret showed", bash)
		}
		if _, err := os.Stat(snapshot); err == nil {
			t.Fatalf("%s: the snapshot was kept", bash)
		}
	}
}

func TestAMissingSnapshotRunsNothing(t *testing.T) {
	root := t.TempDir()
	script := gpuJobScript(t, root)
	launcher := filepath.Join(root, "fake-launcher")
	if err := os.WriteFile(launcher, []byte(liveLauncher), 0o755); err != nil {
		t.Fatal(err)
	}
	for index, bash := range jobBashes(t) {
		dir := filepath.Join(root, "missing"+strconv.Itoa(index))
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		kitLog := filepath.Join(dir, "job.log")
		os.WriteFile(kitLog, nil, 0o644)
		code, window, _ := runPipeJob(t, bash, script, launcher, dir, filepath.Join(dir, "absent"), kitLog)
		if code != 125 || window != "[colab-llm] its environment snapshot is missing; not running\n" {
			t.Errorf("%s: exit %d, %q", bash, code, window)
		}
		if data, _ := os.ReadFile(kitLog); len(data) > 0 {
			t.Errorf("%s: the kit log %q", bash, data)
		}
		if _, err := os.Stat(filepath.Join(dir, "go")); err == nil {
			t.Errorf("%s: the launcher ran", bash)
		}
	}
}

const lateLauncher = `#!/bin/sh
echo "ready: server up"
(
  i=0; while [ ! -e "$WRITE_LATE" ] && [ "$i" -lt 100 ]; do sleep 0.05; i=$((i + 1)); done
  echo "channel 3: open failed: connect failed" >&2
  : >"$LATE_DONE"
) &
echo $! >"$HOLDER"
exit 0
`

func TestALateWriterLeftByTheLauncherDoesNotOverwriteTheExitMarker(t *testing.T) {
	// A background child (such as the SSH master) that writes to its inherited launcher stdio after the launcher
	// exits appends rather than overwrites the `[marker] exit <rc>` line in the job log.
	root := t.TempDir()
	script := gpuJobScript(t, root)
	launcher := filepath.Join(root, "late-writer-launcher")
	if err := os.WriteFile(launcher, []byte(lateLauncher), 0o755); err != nil {
		t.Fatal(err)
	}
	marker := regexp.MustCompile(`(?m)^\[azure-llm\] exit 0$`)
	for index, bash := range jobBashes(t) {
		dir := filepath.Join(root, "late-writer"+strconv.Itoa(index))
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		holder, writeLate, lateDone := filepath.Join(dir, "holder.pid"), filepath.Join(dir, "write-late"), filepath.Join(dir, "late-done")
		snapshot, kitLog := filepath.Join(dir, "env-snapshot"), filepath.Join(dir, "job.log")
		os.WriteFile(snapshot, []byte("export HOLDER="+holder+"\nexport WRITE_LATE="+writeLate+"\nexport LATE_DONE="+lateDone+"\n"), 0o644)
		os.WriteFile(kitLog, nil, 0o644)
		func() {
			defer killHolder(holder)
			command := exec.Command(bash, "-c", script, "gpu azure-job", snapshot, kitLog, "azure-llm", launcher, "up")
			command.Env = []string{"PATH=" + gokit.SystemPath()}
			command.Dir = dir
			command.WaitDelay = 20 * time.Second
			output, err := command.CombinedOutput()
			if err != nil {
				t.Fatalf("%s: %v: %s", bash, err, output)
			}
			if data, _ := os.ReadFile(kitLog); !marker.Match(data) {
				t.Fatalf("%s: no exit marker: %q", bash, data)
			}
			os.WriteFile(writeLate, nil, 0o644)
			for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
				if _, err := os.Stat(lateDone); err == nil {
					break
				}
			}
			if _, err := os.Stat(lateDone); err != nil {
				t.Fatalf("%s: the late background writer did not finish", bash)
			}
		}()
		data, _ := os.ReadFile(kitLog)
		text := string(data)
		if !strings.Contains(text, "ready: server up") || !strings.Contains(text, "channel 3: open failed: connect failed") ||
			strings.Contains(text, "\x00") || !marker.MatchString(text) {
			t.Errorf("%s: the late writer overwrote the exit marker in the job log: %q", bash, text)
		}
	}
}

// printBackend prints muxBackend()'s answer, or its error's message after "error: ".
const printBackend = `import { pathToFileURL } from "node:url";
const { muxBackend } = await import(pathToFileURL(process.argv[2]).href);
try { process.stdout.write(await muxBackend()); }
catch (error) { process.stdout.write(` + "`error: ${error.message}`" + `); }
`

// backendFixture is a home, a directory for fake mux commands and node linked by its real path into a directory of
// its own (its own directory may hold a real loomux or mux, ~/.local/bin): ask runs muxBackend() there and returns
// its answer and the commands' calls.
func backendFixture(t *testing.T) (bin string, ask func() (string, []string)) {
	node, err := filepath.EvalSymlinks(gpuJobNode(t))
	if err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	home, bin, nodeBin := filepath.Join(base, "home"), filepath.Join(base, "bin"), filepath.Join(base, "node-bin")
	for _, directory := range []string{filepath.Join(home, ".local/bin"), bin, nodeBin} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(node, filepath.Join(nodeBin, "node")); err != nil {
		t.Fatal(err)
	}
	printer := filepath.Join(base, "print-backend.mjs")
	os.WriteFile(printer, []byte(printBackend), 0o644)
	calls := filepath.Join(base, "calls")
	return bin, func() (string, []string) {
		command := exec.Command(filepath.Join(nodeBin, "node"), printer, gokit.RepoPath(t, "pi-packages/pi-gpu/gpu-job.ts"))
		command.Env = []string{"HOME=" + home, "PATH=" + gokit.SystemPath(bin, nodeBin), "CALLS=" + calls}
		output, err := command.Output()
		if err != nil {
			t.Fatalf("node: %v", err)
		}
		data, _ := os.ReadFile(calls)
		os.Remove(calls)
		var found []string
		for _, line := range strings.Split(strings.TrimRight(string(data), "\n"), "\n") {
			if line != "" {
				found = append(found, line)
			}
		}
		return string(output), found
	}
}

func fakeMuxCommand(t *testing.T, bin, name, backend string) {
	answer, _ := json.Marshal(map[string]string{"backend": backend})
	text := "#!/bin/sh\necho \"" + name + " $*\" >> \"$CALLS\"\nprintf '%s\\n' '" + string(answer) + "'\n"
	if err := os.WriteFile(filepath.Join(bin, name), []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestLoomuxAnswersBeforeItsFormerName(t *testing.T) {
	bin, ask := backendFixture(t)
	fakeMuxCommand(t, bin, "loomux", "herdr")
	fakeMuxCommand(t, bin, "mux", "rex")
	if answer, calls := ask(); answer != "herdr" || !slices.Equal(calls, []string{"loomux backend --json"}) {
		t.Errorf("%q, calls %q", answer, calls)
	}
}

// #310 after its compatibility release: the former mux is never asked, loomux missing is loomux missing.
func TestTheFormerMuxIsNotAskedWhereLoomuxIsNotInstalled(t *testing.T) {
	bin, ask := backendFixture(t)
	fakeMuxCommand(t, bin, "mux", "rex")
	if answer, calls := ask(); len(calls) > 0 || !strings.HasPrefix(answer, "error: loomux is not installed: sync the Loomatic mux component") {
		t.Errorf("%q, calls %q", answer, calls)
	}
}

func TestNeitherInstalledNamesTheMuxComponent(t *testing.T) {
	_, ask := backendFixture(t)
	if answer, calls := ask(); len(calls) > 0 || !strings.HasPrefix(answer, "error: loomux is not installed: sync the Loomatic mux component") {
		t.Errorf("%q, calls %q", answer, calls)
	}
}
