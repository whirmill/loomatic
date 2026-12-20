package main

// The installed binary (#334): a copy of this test binary as ~/.local/bin/loomgpu (LOOMGPU_TEST_MAIN set: it runs
// main), and the former names linked to it as the kit components linked them until v0.3.0 (relative symlinks in its
// directory), which it refuses since v0.4.0.

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

const asMain = "LOOMGPU_TEST_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(asMain) == "1" {
		main()
	}
	os.Exit(gokit.Main(m))
}

// installed copies this test binary to <home>/.local/bin/loomgpu and links names to it there; the bin directory.
func installed(t *testing.T, names ...string) string {
	t.Helper()
	bin := filepath.Join(gokit.Home(t), ".local/bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.Open(self)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	target, err := os.OpenFile(filepath.Join(bin, "loomgpu"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(target, source); err != nil {
		t.Fatal(err)
	}
	if err := target.Close(); err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if err := os.Symlink("loomgpu", filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	return bin
}

type result struct {
	code           int
	stdout, stderr string
}

func run(t *testing.T, bin, stdin string, command ...string) result {
	t.Helper()
	// Run by bare name as a shell does: the file found in bin, argv[0] the name itself.
	cmd := exec.Command(filepath.Join(bin, command[0]), command[1:]...)
	cmd.Args[0] = command[0]
	cmd.Env = gokit.Env(t, asMain+"=1", "HOME="+filepath.Dir(filepath.Dir(bin)), "PATH="+bin+":"+gokit.SystemPath())
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return result{code, stdout.String(), stderr.String()}
}

// loomgpu runs each command: the helper (as the launchers' flow.sh and proxy.sh run it), the provider interface, the
// eval's task list, the bench and each profiles command.
func TestLoomgpuRunsItsCommands(t *testing.T) {
	bin := installed(t)
	sessions := filepath.Join(bin, "sessions.json")
	if err := os.WriteFile(sessions, []byte(`{"llm": {}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := run(t, bin, "", "loomgpu", "helper", "session-known", "llm", sessions); got.code != 0 {
		t.Errorf("session-known llm: %+v", got)
	}
	if got := run(t, bin, "", "loomgpu", "helper", "session-known", "other", sessions); got.code != 1 {
		t.Errorf("session-known other: %+v", got)
	}
	if got := run(t, bin, `[{"id": 5}]`, "loomgpu", "helper", "vast-listed", "5"); got.code != 0 || got.stdout != "yes\n" {
		t.Errorf("vast-listed: %+v", got)
	}
	// The provider interface: no kit installed, no provider.
	if got := run(t, bin, "", "loomgpu", "provider", "describe"); got.code != 0 ||
		!strings.Contains(got.stdout, `"providers": []`) {
		t.Errorf("provider describe: %+v", got)
	}
	if got := run(t, bin, "", "loomgpu", "eval", "--list-tasks"); got.code != 0 || got.stdout == "" {
		t.Errorf("eval --list-tasks: %+v", got)
	}
	if got := run(t, bin, "", "loomgpu", "bench", "--help"); got.code != 0 || !strings.Contains(got.stdout, "--url") {
		t.Errorf("bench --help: %+v", got)
	}
	// Each profiles command answers as itself: a usage error.
	for _, provider := range []string{"vast", "azure", "colab"} {
		if got := run(t, bin, "", "loomgpu", "profiles", provider, "no-such-command"); got.code == 0 || got.stderr == "" {
			t.Errorf("%s: %+v", provider, got)
		}
	}
}

// #334 (v0.4.0): a former name's link an earlier sync left (a launcher session started before the rename runs
// gpu-helper by bare name) is refused, exit 2, running nothing.
func TestTheFormerNamesAreRefusedThroughTheirLinks(t *testing.T) {
	names := []string{"gpu-provider", "gpu-helper", "gpu-bench", "gpu-eval", "vast-profiles", "azure-profiles",
		"colab-profiles"}
	bin := installed(t, names...)
	for _, name := range names {
		if got := run(t, bin, "", name, "--help"); got.code != 2 || got.stdout != "" ||
			got.stderr != "loomgpu: unknown command name \""+name+"\" (expected loomgpu)\n" {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

func TestLoomgpuWithoutACommandIsAUsageError(t *testing.T) {
	bin := installed(t)
	if got := run(t, bin, "", "loomgpu"); got.code != 2 || !strings.Contains(got.stderr, "usage: loomgpu provider|") {
		t.Errorf("%+v", got)
	}
	if got := run(t, bin, "", "loomgpu", "--help"); got.code != 0 || !strings.HasPrefix(got.stdout, "usage: loomgpu ") {
		t.Errorf("%+v", got)
	}
}

// Ctrl-C ends a bench run with exit 130 (the Python's KeyboardInterrupt): the run is waiting on an endpoint that never
// answers when the interrupt arrives.
func TestAnInterruptedBenchExits130(t *testing.T) {
	for _, command := range [][]string{{"loomgpu", "bench"}} {
		t.Run(command[0], func(t *testing.T) {
			bin := installed(t)
			reached := make(chan struct{}, 16)
			release := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reached <- struct{}{}
				select {
				case <-release:
				case <-r.Context().Done():
				}
			}))
			t.Cleanup(func() { close(release); server.Close() })
			args := append(append([]string{}, command[1:]...), "--url", server.URL+"/v1", "--model", "m", "--out",
				filepath.Join(bin, "out"))
			cmd := exec.Command(filepath.Join(bin, command[0]), args...)
			cmd.Args[0] = command[0]
			cmd.Env = gokit.Env(t, asMain+"=1", "HOME="+filepath.Dir(filepath.Dir(bin)),
				"PATH="+bin+":"+gokit.SystemPath())
			var stderr strings.Builder
			cmd.Stderr = &stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			select {
			case <-reached:
			case <-time.After(20 * time.Second):
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
				t.Fatalf("the bench never reached the endpoint: %s", stderr.String())
			}
			if err := cmd.Process.Signal(os.Interrupt); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			select {
			case err := <-done:
				exit, ok := err.(*exec.ExitError)
				if !ok || exit.ExitCode() != 130 {
					t.Errorf("exit %v, want 130: %s", err, stderr.String())
				}
			case <-time.After(20 * time.Second):
				_ = cmd.Process.Kill()
				<-done
				t.Fatal("the bench did not end on the interrupt")
			}
		})
	}
}
