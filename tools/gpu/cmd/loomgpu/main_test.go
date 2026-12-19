package main

// The installed binary (#334): a copy of this test binary as ~/.local/bin/loomgpu (LOOMGPU_TEST_MAIN set: it runs
// main), with the former names linked to it as the kit components link them (relative symlinks in its directory). A
// launcher session started before the rename runs gpu-helper by bare name, and colab's ProxyCommand refuses SSH
// without it: through the link it runs loomgpu helper.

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

func TestTheFormerNamesRunTheirCommandsThroughTheirLinks(t *testing.T) {
	bin := installed(t, "gpu-provider", "gpu-helper", "gpu-bench", "gpu-eval", "vast-profiles", "azure-profiles",
		"colab-profiles")
	sessions := filepath.Join(bin, "sessions.json")
	if err := os.WriteFile(sessions, []byte(`{"llm": {}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// By bare name, as flow.sh and the former proxy.sh run it; and as loomgpu helper.
	for _, command := range [][]string{{"gpu-helper", "session-known", "llm", sessions},
		{"loomgpu", "helper", "session-known", "llm", sessions}} {
		if got := run(t, bin, "", command...); got.code != 0 {
			t.Errorf("%q: %+v", command, got)
		}
		absent := append(append([]string{}, command[:len(command)-2]...), "other", sessions)
		if got := run(t, bin, "", absent...); got.code != 1 {
			t.Errorf("%q: %+v", absent, got)
		}
	}
	for _, command := range [][]string{{"gpu-helper", "vast-listed", "5"}, {"loomgpu", "helper", "vast-listed", "5"}} {
		if got := run(t, bin, `[{"id": 5}]`, command...); got.code != 0 || got.stdout != "yes\n" {
			t.Errorf("%q: %+v", command, got)
		}
	}
	// The provider interface: no kit installed, no provider.
	for _, command := range [][]string{{"gpu-provider", "describe"}, {"loomgpu", "provider", "describe"}} {
		if got := run(t, bin, "", command...); got.code != 0 || !strings.Contains(got.stdout, `"providers": []`) {
			t.Errorf("%q: %+v", command, got)
		}
	}
	// The eval's task list under its former name and its new one, the same.
	former, current := run(t, bin, "", "gpu-eval", "--list-tasks"), run(t, bin, "", "loomgpu", "eval", "--list-tasks")
	if former.code != 0 || former.stdout == "" || former.stdout != current.stdout {
		t.Errorf("gpu-eval %+v, loomgpu eval %+v", former, current)
	}
	// Each profiles command answers as itself: a usage error names its own subcommands.
	for _, provider := range []string{"vast", "azure", "colab"} {
		former := run(t, bin, "", provider+"-profiles", "no-such-command")
		current := run(t, bin, "", "loomgpu", "profiles", provider, "no-such-command")
		if former.code == 0 || former.code != current.code || former.stderr != current.stderr {
			t.Errorf("%s: former %+v, current %+v", provider, former, current)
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

// PR #354 review: gpu-bench runs the bench through its link, as loomgpu bench does.
func TestGpuBenchRunsTheBenchThroughItsLink(t *testing.T) {
	bin := installed(t, "gpu-bench")
	former, current := run(t, bin, "", "gpu-bench", "--help"), run(t, bin, "", "loomgpu", "bench", "--help")
	if former.code != 0 || !strings.Contains(former.stdout, "--url") || former.stdout != current.stdout ||
		former.stderr != current.stderr {
		t.Errorf("gpu-bench %+v, loomgpu bench %+v", former, current)
	}
}

// Ctrl-C ends a bench run with exit 130 (the Python's KeyboardInterrupt), under its name and its former one: the run
// is waiting on an endpoint that never answers when the interrupt arrives.
func TestAnInterruptedBenchExits130(t *testing.T) {
	for _, command := range [][]string{{"loomgpu", "bench"}, {"gpu-bench"}} {
		t.Run(command[0], func(t *testing.T) {
			bin := installed(t, "gpu-bench")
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
