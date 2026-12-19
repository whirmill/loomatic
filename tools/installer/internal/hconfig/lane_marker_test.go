package hconfig_test

// test_harness_lane_marker.py: the managed harness hooks read the lane marker, LOOMATIC_LANE, never the former
// DOTFILES_LANE (the lane session hook records in a lane only, the root notifier runs for a root session only). Run
// end to end through sh, with a python3 spy as the recorded interpreter and the python3 on PATH.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

var (
	lanes = map[string][]string{"LOOMATIC_LANE": {"LOOMATIC_LANE=lane-x"},
		"beside a former name":        {"LOOMATIC_LANE=lane-x", "DOTFILES_LANE=lane-x"},
		"beside an empty former name": {"LOOMATIC_LANE=lane-x", "DOTFILES_LANE="}}
	roots = map[string][]string{"no name": nil, "empty": {"LOOMATIC_LANE="},
		"the former name only": {"LOOMATIC_LANE=", "DOTFILES_LANE=lane-x"}}
)

type laneFixture struct {
	base, home, spyDir, log string
}

func newLaneFixture(t *testing.T) *laneFixture {
	python := hconfig.BootstrapPython(os.Getenv("PATH"))
	if python == "" {
		t.Skip("the hooks run Python: no python3 3.11+ on PATH")
	}
	base, _ := filepath.EvalSymlinks(t.TempDir())
	f := &laneFixture{base, filepath.Join(base, "home"), filepath.Join(base, "spy-bin"), filepath.Join(base, "python-spy.log")}
	for _, directory := range []string{f.home, f.spyDir} {
		if err := os.MkdirAll(directory, 0o777); err != nil {
			t.Fatal(err)
		}
	}
	spy := filepath.Join(f.spyDir, "python3")
	write := func(path, text string, mode os.FileMode) {
		if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(spy, "#!/bin/sh\necho \"$*\" >> '"+f.log+"'\nexec '"+python+"' \"$@\"\n", 0o755)
	link := filepath.Join(f.home, hconfig.HookPython)
	if err := os.MkdirAll(filepath.Dir(link), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(spy, link); err != nil {
		t.Fatal(err)
	}
	for _, relative := range []string{hconfig.LaneSession, hconfig.Notifier} { // stubs: they only show they ran
		write(filepath.Join(f.home, relative), "import sys\nsys.stdin.read()\nprint('{}')\n", 0o644)
	}
	write(filepath.Join(base, "config/mux/notify.toml"), "enabled = true\n", 0o644)
	return f
}

// run is (stdout, whether python3 ran) of a hook command run as its harness runs it.
func (f *laneFixture) run(t *testing.T, argv []string, names []string) (string, bool) {
	_ = os.Remove(f.log)
	var env []string
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		skip := false
		for _, prefix := range []string{"LOOMATIC_LANE", "DOTFILES_LANE", "GIT_", "HERDR_PANE_ID", "XDG_STATE_HOME",
			"REX_BLOCK"} {
			skip = skip || strings.HasPrefix(name, prefix)
		}
		if !skip {
			env = append(env, entry)
		}
	}
	env = gokit.With(env, append([]string{"HOME=" + f.home, "XDG_CONFIG_HOME=" + filepath.Join(f.base, "config"),
		"XDG_STATE_HOME=" + filepath.Join(f.base, "state"), "PATH=" + gokit.SystemPath(f.spyDir)}, names...)...)
	command := exec.Command(argv[0], argv[1:]...)
	command.Env, command.Dir, command.Stdin = env, f.base, strings.NewReader("{}")
	var stdout, stderr strings.Builder
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		t.Fatalf("%v: %s", err, stderr.String())
	}
	_, err := os.Stat(f.log)
	return stdout.String(), err == nil
}

func cases() map[string][]string {
	all := map[string][]string{}
	for label, names := range lanes {
		all[label] = names
	}
	for label, names := range roots {
		all[label] = names
	}
	return all
}

func TestTheLaneSessionHookRecordsInALaneOnly(t *testing.T) {
	f := newLaneFixture(t)
	for _, harness := range []string{"codex", "agy"} {
		command, err := hconfig.LaneSessionCommand(f.home, harness)
		if err != nil {
			t.Fatal(err)
		}
		for label, names := range cases() {
			t.Run(harness+"/"+label, func(t *testing.T) {
				stdout, ran := f.run(t, []string{"sh", "-c", command}, names)
				if _, lane := lanes[label]; ran != lane {
					t.Fatalf("python3 ran: %v, want %v", ran, lane)
				}
				if harness == "agy" && strings.TrimSpace(stdout) != "{}" {
					t.Fatalf("stdout %q", stdout)
				}
			})
		}
	}
}

func TestTheRootNotifierRunsForARootSessionOnly(t *testing.T) {
	f := newLaneFixture(t)
	repo, err := fixture.FixtureRepo()
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(repo, "dotfiles/codex/.codex/config.toml"))
	table, err := py.LoadsTOML(string(data))
	if err != nil {
		t.Fatal(err)
	}
	notify, _ := py.StringList(table.Value("notify"))
	commands := map[string][]string{"codex": append(notify, `{"type": "agent-turn-complete"}`)}
	for _, harness := range []string{"claude", "agy"} {
		command, err := hconfig.NotifyCommand(f.home, harness)
		if err != nil {
			t.Fatal(err)
		}
		commands[harness] = []string{"sh", "-c", command}
	}
	for harness, command := range commands {
		for label, names := range cases() {
			t.Run(harness+"/"+label, func(t *testing.T) {
				_, ran := f.run(t, command, names)
				if _, root := roots[label]; ran != root {
					t.Fatalf("the notifier runs in a root session only: ran %v", ran)
				}
			})
		}
	}
}

// With the loomux binary installed (#310) the hooks run it (its notifier and lane session entries) and never the former
// Python; the loomux notify.toml wins over the former one; a loomux that is no executable file falls back to the Python
// (test_harness_lane_marker.py's test_the_loomux_binary_runs_the_hooks_before_the_former_python).
func TestTheLoomuxBinaryRunsTheHooksBeforeTheFormerPython(t *testing.T) {
	f := newLaneFixture(t)
	repo, err := fixture.FixtureRepo()
	if err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(f.base, "loomux.log")
	binary := filepath.Join(f.home, hconfig.Loomux)
	if err := os.MkdirAll(filepath.Dir(binary), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binary, []byte("#!/bin/sh\necho \"$*\" >> '"+logPath+"'\ncat >/dev/null\nprintf '{}\\n'\n"),
		0o755); err != nil {
		t.Fatal(err)
	}
	ran := func() []string {
		data, _ := os.ReadFile(logPath)
		_ = os.Remove(logPath)
		return strings.Fields(strings.ReplaceAll(strings.TrimSpace(string(data)), "\n", " | "))
	}
	data, _ := os.ReadFile(filepath.Join(repo, "dotfiles/codex/.codex/config.toml"))
	table, err := py.LoadsTOML(string(data))
	if err != nil {
		t.Fatal(err)
	}
	notify, _ := py.StringList(table.Value("notify"))
	commands := map[string][]string{"codex": append(notify, `{"type": "agent-turn-complete"}`)}
	for _, harness := range []string{"claude", "agy"} {
		command, err := hconfig.NotifyCommand(f.home, harness)
		if err != nil {
			t.Fatal(err)
		}
		commands[harness] = []string{"sh", "-c", command}
	}
	for harness, command := range commands {
		if _, python := f.run(t, command, nil); python || strings.Join(ran(), " ") != "--as=loomux-notify hook "+harness+
			map[bool]string{true: ` {"type": "agent-turn-complete"}`, false: ""}[harness == "codex"] {
			t.Errorf("%s: the notifier did not run loomux alone (python3 %v)", harness, python)
		}
		if _, python := f.run(t, command, lanes["LOOMATIC_LANE"]); python || len(ran()) != 0 {
			t.Errorf("%s: a notifier ran in a lane", harness)
		}
	}
	for _, harness := range []string{"codex", "agy"} {
		command, err := hconfig.LaneSessionCommand(f.home, harness)
		if err != nil {
			t.Fatal(err)
		}
		stdout, python := f.run(t, []string{"sh", "-c", command}, lanes["LOOMATIC_LANE"])
		if got := strings.Join(ran(), " "); python || got != "--as=lane-session "+harness ||
			(harness == "agy" && strings.TrimSpace(stdout) != "{}") {
			t.Errorf("%s: the lane session hook ran %q, python3 %v, stdout %q", harness, got, python, stdout)
		}
	}
	// The loomux notify.toml, once there, decides: off here, though the former one says on.
	config := filepath.Join(f.base, "config/loomux/notify.toml")
	if err := os.MkdirAll(filepath.Dir(config), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte("enabled = false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for harness, command := range commands {
		if _, python := f.run(t, command, nil); python || len(ran()) != 0 {
			t.Errorf("%s: the former notify.toml decided beside the loomux one", harness)
		}
	}
	if err := os.Remove(config); err != nil {
		t.Fatal(err)
	}
	// A loomux that is no executable file: the former Python runs.
	if err := os.Chmod(binary, 0o644); err != nil {
		t.Fatal(err)
	}
	for harness, command := range commands {
		if _, python := f.run(t, command, nil); !python || len(ran()) != 0 {
			t.Errorf("%s: without an executable loomux the former notifier did not run", harness)
		}
	}
}
