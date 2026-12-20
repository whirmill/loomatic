package dispatch

// tools/mux/tests/tools/test_mux_launchers.py: the launchers as processes (this test binary run again as the launcher
// named by LOOMUX_LAUNCHER_TEST_TOOL). Its Rex job and service print their arguments (the Python test's rex_tree); its
// Herdr job and service, which run in this process since #334 (no herdr-job or herdr-service on PATH), print what the
// former fake Herdr tools on PATH printed: their name, arguments, the call settings they see, stdin on request, and
// exit with FAKE_STATUS; lane and lane-heavy print theirs (the lane engine's and mux_heavy's own launcher cases are
// ported with them, in cmd/loomux).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tests/gokit"
)

const launcherTool = "LOOMUX_LAUNCHER_TEST_TOOL"

var callSettings = regexp.MustCompile(`^(HERDR|LOOMUX|MUX)_(LANE|HEAVY|SERVICE|JOB|CALL)_`)

// herdrEntry is a Herdr entry run in this process: the former fake Herdr tool's output and exit status.
func herdrEntry(name string) func([]string) int {
	return func(args []string) int {
		fmt.Printf("tool=%s\n", name)
		for _, arg := range args {
			fmt.Printf("arg=%s\n", arg)
		}
		var settings []string
		for _, entry := range os.Environ() {
			if callSettings.MatchString(entry) {
				settings = append(settings, entry)
			}
		}
		sort.Strings(settings)
		for _, entry := range settings {
			fmt.Printf("env=%s\n", entry)
		}
		if os.Getenv("FAKE_STDIN") != "" {
			data, _ := io.ReadAll(os.Stdin)
			fmt.Printf("stdin=%s\n", strings.TrimRight(string(data), "\n"))
		}
		status, _ := strconv.Atoi(os.Getenv("FAKE_STATUS"))
		return status
	}
}

// launcher runs dispatch.Main as the named launcher.
func launcher(tool string, argv []string) int {
	printer := func(name string) func([]string) int {
		return func(args []string) int {
			fmt.Printf("%s %s\n", name, jsonvalue.Repr(anys(args)))
			return 0
		}
	}
	return Main(tool, argv, Deps{RexJob: printer("rex job"), RexService: printer("rex service"),
		HerdrJob: herdrEntry("herdr-job"), HerdrService: herdrEntry("herdr-service"), Heavy: printer("lane-heavy"),
		Notify: printer("notify"),
		Lane: func(args []string, backend string) int {
			fmt.Printf("lane %s backend=%s\n", jsonvalue.Repr(anys(args)), backend)
			return 0
		}})
}

func anys(values []string) []any {
	out := make([]any, len(values))
	for index, value := range values {
		out[index] = value
	}
	return out
}

type launchers struct {
	t    *testing.T
	tmp  string
	home string
}

func newLaunchers(t *testing.T) *launchers {
	tmp, _ := filepath.EvalSymlinks(t.TempDir())
	l := &launchers{t: t, tmp: tmp, home: filepath.Join(tmp, "home")}
	os.Mkdir(l.home, 0o755)
	return l
}

type ran struct {
	code           int
	stdout, stderr string
}

// run is the launcher `tool` as a process, with the system PATH only (no Herdr tool on it).
func (l *launchers) run(tool string, args []string, stdin string, env ...string) ran {
	self, _ := os.Executable()
	command := exec.Command(self, args...)
	command.Env = append([]string{launcherTool + "=" + tool, "PATH=" + gokit.SystemPath(), "HOME=" + l.home}, env...)
	var out, errs bytes.Buffer
	command.Stdout, command.Stderr = &out, &errs
	command.Stdin = strings.NewReader(stdin)
	command.Run()
	return ran{command.ProcessState.ExitCode(), out.String(), errs.String()}
}

func (l *launchers) backend(env ...string) map[string]any {
	l.t.Helper()
	done := l.run("loomux", []string{"backend", "--json"}, "", env...)
	if done.code != 0 {
		l.t.Fatal(done.stderr)
	}
	var out map[string]any
	json.Unmarshal([]byte(done.stdout), &out)
	return out
}

func (l *launchers) config() string { return filepath.Join(l.home, ".config/loomux/config.toml") }

func (l *launchers) record(parts ...string) {
	directory := filepath.Join(append([]string{l.home, ".local/state"}, parts[:len(parts)-1]...)...)
	os.MkdirAll(directory, 0o755)
	os.WriteFile(filepath.Join(directory, parts[len(parts)-1]+".json"), []byte("{}\n"), 0o644)
}

func lines(text string) []string { return strings.Split(strings.TrimRight(text, "\n"), "\n") }

// test_selection_order
func TestSelectionOrder(t *testing.T) {
	l := newLaunchers(t)
	config := l.config()
	want(t, l.backend(), obj{"backend": nil, "reason": nil, "config": config})
	want(t, l.backend("REX_BLOCK=block:1")["backend"], "rex")
	want(t, l.backend("REX_BLOCK=block:1", "HERDR_ENV=1")["backend"], "herdr")
	want(t, l.backend("REX_BLOCK=block:1", "HERDR_ENV=1", "LOOMUX_BACKEND=rex")["reason"], "LOOMUX_BACKEND")
	os.MkdirAll(filepath.Dir(config), 0o755)
	os.WriteFile(config, []byte("backend = \"rex\"\n"), 0o644)
	want(t, l.backend(), obj{"backend": "rex", "reason": config, "config": config})
	want(t, l.backend("HERDR_ENV=1")["backend"], "herdr")
	xdg := filepath.Join(l.tmp, "xdg")
	os.MkdirAll(filepath.Join(xdg, "loomux"), 0o755)
	os.WriteFile(filepath.Join(xdg, "loomux/config.toml"), []byte("backend = \"herdr\"\n"), 0o644)
	want(t, l.backend("XDG_CONFIG_HOME=" + xdg)["reason"], filepath.Join(xdg, "loomux/config.toml"))
	want(t, l.run("loomux", []string{"backend"}, "").stdout, fmt.Sprintf("rex (%s)\n", config))
}

// test_invalid_choices_fail
func TestInvalidChoicesFail(t *testing.T) {
	l := newLaunchers(t)
	done := l.run("lane", []string{"status"}, "", "LOOMUX_BACKEND=tmux")
	want(t, []any{done.code, done.stdout}, []any{2, ""})
	has(t, done.stderr, "LOOMUX_BACKEND='tmux' is not one of rex, herdr")
	os.MkdirAll(filepath.Dir(l.config()), 0o755)
	for text, message := range map[string]string{"backend = \"zellij\"\n": "is not one of",
		"backend = \n": "cannot read"} {
		os.WriteFile(l.config(), []byte(text), 0o644)
		done := l.run("loomux", []string{"backend"}, "")
		want(t, done.code, 2)
		has(t, done.stderr, message)
	}
	want(t, l.run("loomux", []string{"frontend"}, "").code, 2)
	want(t, l.run("loomux", []string{"--help"}, "").code, 0)
}

// test_backend_set_writes_this_machines_choice
func TestBackendSetWritesThisMachinesChoice(t *testing.T) {
	l := newLaunchers(t)
	config := l.config()
	read := func() string { data, _ := os.ReadFile(config); return string(data) }
	mode := func() os.FileMode { info, _ := os.Stat(config); return info.Mode().Perm() }
	done := l.run("loomux", []string{"backend", "set", "herdr"}, "")
	want(t, []any{done.code, done.stderr, done.stdout}, []any{0, "", fmt.Sprintf("backend = \"herdr\" written to %s\n",
		config)})
	want(t, []any{read(), mode()}, []any{"backend = \"herdr\"\n", os.FileMode(0o644)})
	want(t, l.backend(), obj{"backend": "herdr", "reason": config, "config": config})
	os.WriteFile(config, []byte("# mine\nfoo = 1 # kept\nbackend = \"herdr\"\n\n[table]\nbackend = \"other\"\n"), 0o644)
	os.Chmod(config, 0o600)
	want(t, l.run("loomux", []string{"backend", "set", "rex"}, "").code, 0)
	want(t, read(), "# mine\nfoo = 1 # kept\nbackend = \"rex\"\n\n[table]\nbackend = \"other\"\n")
	want(t, mode(), os.FileMode(0o600))
	os.WriteFile(config, []byte("foo = \"bar\"\n[table]\nx = 1"), 0o644)
	want(t, l.run("loomux", []string{"backend", "set", "herdr"}, "").code, 0)
	want(t, read(), "foo = \"bar\"\nbackend = \"herdr\"\n[table]\nx = 1\n")
	want(t, l.run("loomux", []string{"backend", "set", "herdr"}, "").stdout,
		fmt.Sprintf("backend = \"herdr\" already in %s\n", config))
	entries, _ := os.ReadDir(filepath.Dir(config))
	want(t, len(entries), 1)
	xdg := filepath.Join(l.tmp, "xdg")
	done = l.run("loomux", []string{"backend", "set", "rex"}, "", "XDG_CONFIG_HOME="+xdg, "HERDR_ENV=1")
	want(t, done.code, 0)
	data, _ := os.ReadFile(filepath.Join(xdg, "loomux/config.toml"))
	want(t, string(data), "backend = \"rex\"\n")
	has(t, done.stdout, "here herdr still wins (inside a Herdr pane (HERDR_ENV=1))")
}

// test_backend_set_refuses_without_writing
func TestBackendSetRefusesWithoutWriting(t *testing.T) {
	l := newLaunchers(t)
	config := l.config()
	for _, args := range [][]string{{"set", "tmux"}, {"set"}, {"set", "rex", "herdr"}} {
		want(t, l.run("loomux", append([]string{"backend"}, args...), "").code, 2)
		if _, err := os.Stat(config); err == nil {
			t.Fatal("written")
		}
	}
	has(t, l.run("loomux", []string{"backend", "set", "tmux"}, "").stderr,
		"backend 'tmux' is not one of rex, herdr (usage: loomux backend set rex|herdr)")
	os.MkdirAll(filepath.Dir(config), 0o755)
	for _, test := range [][2]string{{"backend = \n", "cannot read"}, {"x = [\n[1],\n]\n", "cannot set backend in"},
		{"\"backend\" = \"rex\"\n", "cannot set backend in"}} {
		os.WriteFile(config, []byte(test[0]), 0o644)
		done := l.run("loomux", []string{"backend", "set", "herdr"}, "")
		want(t, done.code, 2)
		has(t, done.stderr, test[1])
		data, _ := os.ReadFile(config)
		want(t, string(data), test[0])
	}
	os.Remove(config)
	target := filepath.Join(l.tmp, "elsewhere.toml")
	os.WriteFile(target, []byte("backend = \"rex\"\n"), 0o644)
	os.Symlink(target, config)
	done := l.run("loomux", []string{"backend", "set", "herdr"}, "")
	want(t, done.code, 2)
	has(t, done.stderr, "is a symlink")
	data, _ := os.ReadFile(target)
	want(t, string(data), "backend = \"rex\"\n")
}
