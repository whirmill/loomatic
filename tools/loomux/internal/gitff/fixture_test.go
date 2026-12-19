package gitff

// test_git_ff_default.py's fixture: real temporary repositories with a local bare origin, a fake herdr (shell) and a
// fake rex 1.0.1 (this test binary in its child mode, FAKE_REX's port), the tool run as this test binary in its other
// child mode.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

const (
	toolMarker = "GITFF_TEST_TOOL"
	rexMarker  = "GITFF_TEST_FAKE_REX"
)

func TestMain(m *testing.M) {
	switch { // the fake rex first: the tool's own marker reaches the rex it runs
	case os.Getenv(rexMarker) == "1":
		os.Exit(fakeRex(os.Args[1:]))
	case os.Getenv(toolMarker) == "1":
		os.Exit(Main(os.Args[1:], Deps{}))
	}
	os.Exit(gokit.Main(m))
}

const fakeHerdrScript = `#!/bin/sh
[ "$*" = "pane list" ] || exit 2
if [ -n "$FAKE_HERDR_DOWN" ]; then
  echo '{"error": {"code": "timeout", "message": "no answer"}}'; exit 1
fi
if [ ! -f "$FAKE_PANES" ]; then
  echo '{"error": {"code": "server_not_running", "message": "no herdr server"}}'; exit 1
fi
printf '{"result": {"panes": %s}}\n' "$(cat "$FAKE_PANES")"
`

// fakeRex is a stand-in for rex 1.0.1: `--autostart=false ls --json` prints {"sessions": [...]}; `block ls -s S
// --json --short=false` prints {"blocks": [...]} (`block ls -A --json` exits 2, as the real one does); `block call -b
// B pwd` prints its pwd result, or {} before the shell reported one. $FAKE_REX is its state: {"exit": status for
// every call, "ls": raw stdout for block ls, "blocks": [...] (each may name its "session", default session:01),
// "sessions": [...], "pwd": {block: result or {"exit": N}}}; every call is logged to $FAKE_REX_LOG.
func fakeRex(argv []string) int {
	logged, _ := json.Marshal(argv)
	log, err := os.OpenFile(os.Getenv("FAKE_REX_LOG"), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return 98
	}
	log.Write(append(logged, '\n'))
	log.Close()
	if len(argv) == 0 || argv[0] != "--autostart=false" {
		return 99
	}
	var state map[string]any
	data, _ := os.ReadFile(os.Getenv("FAKE_REX"))
	if json.Unmarshal(data, &state) != nil {
		return 98
	}
	if code, ok := state["exit"].(float64); ok {
		fmt.Fprintln(os.Stderr, "Error: could not reach the Rex server")
		return int(code)
	}
	print := func(value any) {
		out, _ := json.Marshal(value)
		fmt.Println(string(out))
	}
	args := argv[1:]
	blocks, _ := state["blocks"].([]any)
	switch {
	case slices.Equal(args, []string{"ls", "--json"}):
		sessions := state["sessions"]
		if sessions == nil {
			sessions = []any{map[string]any{"session_id": "session:01", "label": "main"}}
		}
		print(map[string]any{"sessions": sessions})
		return 0
	case len(args) >= 2 && args[0] == "block" && args[1] == "ls" && slices.Contains(args, "-A") &&
		slices.Contains(args, "--json"):
		fmt.Fprintln(os.Stderr, "Error: rex block ls --json requires one session. Pass -s SESSION")
		return 2
	case len(args) == 6 && args[0] == "block" && args[1] == "ls" && args[2] == "-s" && args[4] == "--json" &&
		args[5] == "--short=false":
		if raw, ok := state["ls"].(string); ok {
			fmt.Println(raw)
			return 0
		}
		rows := []any{}
		for _, item := range blocks {
			row := item.(map[string]any)
			session, ok := row["session"].(string)
			if !ok {
				session = "session:01"
			}
			if session == args[3] {
				rows = append(rows, row)
			}
		}
		print(map[string]any{"blocks": rows})
		return 0
	case len(args) == 5 && args[0] == "block" && args[1] == "call" && args[2] == "-b" && args[4] == "pwd":
		known := false
		for _, item := range blocks {
			known = known || item.(map[string]any)["block_id"] == args[3]
		}
		if !known {
			fmt.Fprintf(os.Stderr, "Error: block target %q not found\n", args[3])
			return 3
		}
		pwds, _ := state["pwd"].(map[string]any)
		result, ok := pwds[args[3]].(map[string]any)
		if !ok {
			result = map[string]any{}
		}
		if code, ok := result["exit"].(float64); ok {
			return int(code)
		}
		print(result)
		return 0
	}
	return 2
}

type fixture struct {
	t                                          *testing.T
	base, home, panes, rexState, rexLog, state string
	origin, upstream, clone                    string
	env                                        []string
	pushed                                     int
}

func newFixture(t *testing.T) *fixture {
	base := gokit.Home(t)
	f := &fixture{t: t, base: base, home: filepath.Join(base, "home"), panes: filepath.Join(base, "panes.json"),
		rexState: filepath.Join(base, "rex.json"), rexLog: filepath.Join(base, "rex.log"),
		state: filepath.Join(base, "state"), origin: filepath.Join(base, "origin.git"),
		upstream: filepath.Join(base, "upstream")}
	f.clone = filepath.Join(f.home, "Sources/o/r")
	fakeBin := filepath.Join(base, "bin")
	for _, dir := range []string{f.home, fakeBin} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(fakeBin, "herdr"), []byte(fakeHerdrScript), 0o755); err != nil {
		t.Fatal(err)
	}
	f.env = gokit.Env(t, "PATH="+gokit.SystemPath(fakeBin), "HOME="+f.home, "GIT_CONFIG_NOSYSTEM=1",
		"FAKE_PANES="+f.panes, "XDG_STATE_HOME="+f.state, "FAKE_REX="+f.rexState, "FAKE_REX_LOG="+f.rexLog,
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t",
		"GIT_COMMITTER_EMAIL=t@example.invalid")
	f.gitIn(base, "init", "-q", "--bare", "-b", "main", f.origin)
	f.gitIn(base, "clone", "-q", f.origin, f.upstream)
	f.commit(f.upstream, "a.txt", "one\n")
	f.gitIn(f.upstream, "push", "-q", "origin", "main")
	f.gitIn(base, "clone", "-q", f.origin, f.clone)
	return f
}

func (f *fixture) gitIn(dir string, args ...string) string {
	f.t.Helper()
	command := exec.Command("git", args...)
	command.Dir, command.Env = dir, f.env
	out, err := command.Output()
	if err != nil {
		stderr := ""
		if exit, ok := err.(*exec.ExitError); ok {
			stderr = string(exit.Stderr)
		}
		f.t.Fatalf("git %v: %v %s", args, err, stderr)
	}
	return strings.TrimSpace(string(out))
}

func (f *fixture) git(args ...string) string { return f.gitIn(f.clone, args...) }

func (f *fixture) commit(where, name, text string) string {
	if err := os.WriteFile(filepath.Join(where, name), []byte(text), 0o644); err != nil {
		f.t.Fatal(err)
	}
	f.gitIn(where, "add", name)
	f.gitIn(where, "commit", "-qm", "edit "+name)
	return f.gitIn(where, "rev-parse", "HEAD")
}

func (f *fixture) advance(n int) string {
	head := ""
	for range n {
		f.pushed++
		head = f.commit(f.upstream, fmt.Sprintf("up%d.txt", f.pushed), fmt.Sprintf("%d\n", f.pushed))
	}
	f.gitIn(f.upstream, "push", "-q", "origin", "main")
	return head
}

// tool runs git-ff-default in dir (base when ""), with extra KEY=VALUE entries.
func (f *fixture) tool(dir string, args []string, extra ...string) result {
	f.t.Helper()
	self, err := os.Executable()
	if err != nil {
		f.t.Fatal(err)
	}
	if dir == "" {
		dir = f.base
	}
	command := exec.Command(self, args...)
	command.Dir = dir
	command.Env = gokit.With(f.env, append([]string{toolMarker + "=1"}, extra...)...)
	var stdout, stderr strings.Builder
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

func (f *fixture) run(args ...string) string { return f.tool("", args).stdout }

func (f *fixture) record(folder, name string, data map[string]any) {
	path := filepath.Join(f.state, folder, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatal(err)
	}
	raw, _ := json.Marshal(data)
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) writePanes(panes []map[string]any) {
	raw, _ := json.Marshal(panes)
	if err := os.WriteFile(f.panes, raw, 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// installRex puts a fake rex at where (default: the home's ~/.local/bin/rex shim), with this state.
func (f *fixture) installRex(where string, state map[string]any) string {
	if where == "" {
		where = filepath.Join(f.home, ".local/bin")
	}
	if err := os.MkdirAll(where, 0o755); err != nil {
		f.t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		f.t.Fatal(err)
	}
	path := filepath.Join(where, "rex")
	wrapper := "#!/bin/sh\n" + rexMarker + "=1 exec " + shared.Quote(self) + " \"$@\"\n"
	if err := os.WriteFile(path, []byte(wrapper), 0o755); err != nil {
		f.t.Fatal(err)
	}
	f.rex(state)
	return path
}

func (f *fixture) rex(state map[string]any) {
	full := map[string]any{"blocks": []any{}}
	for key, value := range state {
		full[key] = value
	}
	raw, _ := json.Marshal(full)
	if err := os.WriteFile(f.rexState, raw, 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// rexCalls is the calls logged since the last read (the log emptied).
func (f *fixture) rexCalls() [][]string {
	data, err := os.ReadFile(f.rexLog)
	os.Remove(f.rexLog)
	if err != nil {
		return nil
	}
	var calls [][]string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var call []string
		if json.Unmarshal([]byte(line), &call) == nil {
			calls = append(calls, call)
		}
	}
	return calls
}

func rexBlock(id, label, creator string) map[string]any {
	if creator == "" {
		creator = "com.superlogical.terminal"
	}
	return map[string]any{"block_id": id, "label": label, "creator_name": creator, "flavor": creator + ".shell",
		"host_id": "00000000-0000-4000-8000-000000000001", "placement": "placed", "window_id": "window:01"}
}

func want(t *testing.T, got, expected string) {
	t.Helper()
	if got != expected {
		t.Fatalf("got\n%q\nwant\n%q", got, expected)
	}
}

func contain(t *testing.T, got, part string) {
	t.Helper()
	if !strings.Contains(got, part) {
		t.Fatalf("%q does not contain %q", got, part)
	}
}
