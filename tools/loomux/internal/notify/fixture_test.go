package notify

// The fixture of test_mux_notify.py: a fake ntfy server on 127.0.0.1, a temporary home and state, a rex that knows
// no block (never the machine's own), and this test binary re-run as the mux binary (`loomux notify ...`, `mux
// --as=loomux-notify hook|send ...`) in a hermetic environment.

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tests/gokit"
)

// childMarker makes this test binary the mux binary: `notify ARGS` is `loomux notify ARGS`, `--as=loomux-notify ARGS` the
// notifier's entry (the hooks and the detached sender re-run it so).
const childMarker = "LOOMUX_NOTIFY_TEST_CHILD"

func TestMain(m *testing.M) {
	if os.Getenv(childMarker) == "1" {
		args := os.Args[1:]
		switch {
		case len(args) > 0 && args[0] == "--as="+Entry:
			os.Exit(Main(args[1:], Deps{}))
		case len(args) > 0 && args[0] == "notify":
			os.Exit(Command(args[1:], Deps{}))
		}
		os.Stderr.WriteString("notify test child: unknown arguments\n")
		os.Exit(2)
	}
	os.Exit(gokit.Main(m))
}

const testToken = "tk_test_secret_value" // gitleaks:allow (synthetic test value)

// published is one request the fake ntfy server received.
type published struct {
	path    string
	headers http.Header
	body    map[string]any
}

// fakeNtfy records each publish; status and delay shape the answer.
type fakeNtfy struct {
	mu       sync.Mutex
	requests []published
	status   int
	delay    time.Duration
	server   *httptest.Server
	url      string
}

func newFakeNtfy(t *testing.T) *fakeNtfy {
	f := &fakeNtfy{status: 200}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		delay, status := f.delay, f.status
		f.mu.Unlock()
		time.Sleep(delay)
		body := map[string]any{}
		if len(data) > 0 {
			json.Unmarshal(data, &body)
		}
		f.mu.Lock()
		f.requests = append(f.requests, published{r.URL.Path, r.Header.Clone(), body})
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		w.Write([]byte(`{"id":"x"}`))
	}))
	t.Cleanup(f.server.Close)
	f.url = f.server.URL
	return f
}

func (f *fakeNtfy) set(status int, delay time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status, f.delay = status, delay
}

func (f *fakeNtfy) all() []published {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]published(nil), f.requests...)
}

func (f *fakeNtfy) count() int { return len(f.all()) }

func (f *fakeNtfy) last(t *testing.T) published {
	t.Helper()
	all := f.all()
	if len(all) == 0 {
		t.Fatal("no request reached the fake ntfy server")
	}
	return all[len(all)-1]
}

func (f *fakeNtfy) wait(count int, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for f.count() < count && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
}

type fixture struct {
	t                     *testing.T
	tmp, home, state, bin string
	ntfy                  *fakeNtfy
}

func newFixture(t *testing.T) *fixture {
	tmp := gokit.Home(t)
	f := &fixture{t: t, tmp: tmp, home: filepath.Join(tmp, "home"), state: filepath.Join(tmp, "state"),
		bin: filepath.Join(tmp, "bin"), ntfy: newFakeNtfy(t)}
	for _, dir := range []string{f.home, f.bin} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f.script("rex", "#!/bin/sh\nexit 1\n")
	return f
}

func (f *fixture) script(name, text string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.bin, name), []byte(text), 0o755); err != nil {
		f.t.Fatal(err)
	}
}

// env is the child's environment; an empty value drops the variable (LOOMUX_NOTIFY_SYNC="" detaches the sender).
func (f *fixture) env(extra ...string) []string {
	entries := append([]string{"HOME=" + f.home, "PATH=" + gokit.SystemPath(f.bin), "XDG_STATE_HOME=" + f.state,
		"LANG=C.UTF-8", "LOOMUX_NOTIFY_SYNC=1", "LOOMUX_BACKEND=rex", childMarker + "=1"}, extra...)
	var kept []string
	for _, entry := range gokit.Env(f.t, entries...) {
		if !strings.HasSuffix(entry, "=") {
			kept = append(kept, entry)
		}
	}
	return kept
}

type result struct {
	code           int
	stdout, stderr string
}

func (f *fixture) run(args []string, stdin string, extra ...string) result {
	f.t.Helper()
	self, err := os.Executable()
	if err != nil {
		f.t.Fatal(err)
	}
	command := exec.Command(self, args...)
	command.Env = f.env(extra...)
	command.Dir = f.tmp
	command.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err = command.Run()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		f.t.Fatal(err)
	}
	return result{code, stdout.String(), stderr.String()}
}

// mux is `loomux notify ARGS`.
func (f *fixture) mux(args []string, extra ...string) result {
	return f.run(append([]string{"notify"}, args...), "", extra...)
}

// hook is what a harness hook runs: `mux --as=loomux-notify hook HARNESS`, the payload on stdin.
func (f *fixture) hook(harness string, payload any, extra ...string) result {
	data, _ := json.Marshal(payload)
	return f.run([]string{"--as=" + Entry, "hook", harness}, string(data), extra...)
}

// codexNotify is Codex's notify program: the payload as the argument.
func (f *fixture) codexNotify(payload any, extra ...string) result {
	data, _ := json.Marshal(payload)
	return f.run([]string{"--as=" + Entry, "hook", "codex", string(data)}, "", extra...)
}

func (f *fixture) switchOn(extra ...string) {
	f.t.Helper()
	done := f.mux([]string{"on", "--server", f.ntfy.url, "--topic", "loomatic-test"}, extra...)
	if done.code != 0 {
		f.t.Fatalf("on: %d %s", done.code, done.stderr)
	}
}

func (f *fixture) configFile() string { return filepath.Join(f.home, ".config/loomux/notify.toml") }

func (f *fixture) read(path string) string {
	f.t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		f.t.Fatal(err)
	}
	return string(data)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

type obj = map[string]any

// ask is the question tool arguments every harness case asks (descriptions and previews must stay out).
func askArgs() obj {
	return obj{"questions": []any{obj{"question": "Deploy to staging now?", "header": "Deploy",
		"options": []any{obj{"label": "Yes", "description": "SECRET-DESCRIPTION", "preview": "SECRET-PREVIEW"},
			obj{"label": "No", "description": "wait"}}}}}
}
