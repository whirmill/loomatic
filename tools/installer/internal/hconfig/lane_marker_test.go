package hconfig_test

// test_harness_lane_marker.py: the managed harness hooks read the lane marker, LOOMATIC_LANE, never the former
// DOTFILES_LANE (the lane session hook records in a lane only, the root notifier runs for a root session only). Run
// end to end through sh, with a loomux spy as the binary and, to show that no hook runs it (#311 cutover), the former
// Python hooks beside a python3 spy as the recorded interpreter and the python3 on PATH.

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
	base, home, spyDir, pythonLog, loomuxLog, loomux string
}

func write(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}

func newLaneFixture(t *testing.T) *laneFixture {
	base, _ := filepath.EvalSymlinks(t.TempDir())
	f := &laneFixture{base: base, home: filepath.Join(base, "home"), spyDir: filepath.Join(base, "spy-bin"),
		pythonLog: filepath.Join(base, "python-spy.log"), loomuxLog: filepath.Join(base, "loomux.log")}
	spy := filepath.Join(f.spyDir, "python3")
	write(t, spy, "#!/bin/sh\necho \"$*\" >> '"+f.pythonLog+"'\nprintf '{}\\n'\n", 0o755)
	link := filepath.Join(f.home, hconfig.HookPython)
	if err := os.MkdirAll(filepath.Dir(link), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(spy, link); err != nil {
		t.Fatal(err)
	}
	for _, relative := range []string{hconfig.LaneSession, hconfig.Notifier} { // the former Python hooks of a home
		write(t, filepath.Join(f.home, relative), "import sys\nsys.stdin.read()\nprint('{}')\n", 0o644)
	}
	f.loomux = filepath.Join(f.home, hconfig.Loomux)
	write(t, f.loomux, "#!/bin/sh\necho \"$*\" >> '"+f.loomuxLog+"'\ncat >/dev/null\nprintf '{}\\n'\n", 0o755)
	write(t, filepath.Join(base, "config/loomux/notify.toml"), "enabled = true\n", 0o644)
	return f
}

// run is (stdout, whether python3 ran, the loomux spy's arguments) of a hook command run as its harness runs it.
func (f *laneFixture) run(t *testing.T, argv []string, names []string) (string, bool, string) {
	t.Helper()
	_ = os.Remove(f.pythonLog)
	_ = os.Remove(f.loomuxLog)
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
	_, err := os.Stat(f.pythonLog)
	loomux, _ := os.ReadFile(f.loomuxLog)
	return stdout.String(), err == nil, strings.TrimSpace(string(loomux))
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

// notifyCommands is each harness's root notifier command line: Codex's from the fixture's config.toml (with a turn as
// its argument), Claude Code's and Antigravity's the managed hook lines.
func notifyCommands(t *testing.T, home string) map[string][]string {
	t.Helper()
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
		command, err := hconfig.NotifyCommand(home, harness)
		if err != nil {
			t.Fatal(err)
		}
		commands[harness] = []string{"sh", "-c", command}
	}
	return commands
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
				stdout, python, loomux := f.run(t, []string{"sh", "-c", command}, names)
				want := ""
				if _, lane := lanes[label]; lane {
					want = "--as=lane-session " + harness
				}
				if python || loomux != want {
					t.Fatalf("loomux ran %q (want %q), python3 %v", loomux, want, python)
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
	for harness, command := range notifyCommands(t, f.home) {
		for label, names := range cases() {
			t.Run(harness+"/"+label, func(t *testing.T) {
				_, python, loomux := f.run(t, command, names)
				want := ""
				if _, root := roots[label]; root {
					want = "--as=loomux-notify hook " + harness
					if harness == "codex" {
						want += ` {"type": "agent-turn-complete"}`
					}
				}
				if python || loomux != want {
					t.Fatalf("the notifier runs loomux in a root session only: ran %q (want %q), python3 %v", loomux,
						want, python)
				}
			})
		}
	}
}

// An owner-facing lane (#490) passes each notify gate as a root does: its marker is exactly "user"; with any other value
// the lane stays silent before loomux runs. Without a lane's name the marker changes nothing.
func TestTheRootNotifierRunsForAnOwnerFacingLane(t *testing.T) {
	f := newLaneFixture(t)
	for harness, command := range notifyCommands(t, f.home) {
		for _, c := range []struct {
			reportsTo string
			runs      bool
		}{{"user", true}, {"", false}, {"block:01", false}, {"user ", false}, {"users", false}} {
			t.Run(harness+"/"+c.reportsTo, func(t *testing.T) {
				stdout, python, loomux := f.run(t, command, []string{"LOOMATIC_LANE=own-a",
					"LOOMATIC_LANE_REPORTS_TO=" + c.reportsTo})
				want := ""
				if c.runs {
					want = "--as=loomux-notify hook " + harness
					if harness == "codex" {
						want += ` {"type": "agent-turn-complete"}`
					}
				}
				if python || loomux != want {
					t.Fatalf("ran %q (want %q), python3 %v", loomux, want, python)
				}
				if harness == "agy" && strings.TrimSpace(stdout) != hconfig.AgyPass {
					t.Fatalf("stdout %q", stdout)
				}
			})
		}
	}
}

// An advisor lane (#545) passes each notify gate as a root does: its marker is exactly "owner"; with any other value the
// lane stays silent before loomux runs, and "owner" as a reports_to opens nothing.
func TestTheRootNotifierRunsForAnAdvisorLane(t *testing.T) {
	f := newLaneFixture(t)
	for harness, command := range notifyCommands(t, f.home) {
		for _, c := range []struct {
			label string
			names []string
			runs  bool
		}{
			{"owner", []string{"LOOMATIC_LANE=adv-a", "LOOMATIC_LANE_NOTIFY=owner"}, true},
			{"empty", []string{"LOOMATIC_LANE=adv-a", "LOOMATIC_LANE_NOTIFY="}, false},
			{"owner ", []string{"LOOMATIC_LANE=adv-a", "LOOMATIC_LANE_NOTIFY=owner "}, false},
			{"user", []string{"LOOMATIC_LANE=adv-a", "LOOMATIC_LANE_NOTIFY=user"}, false},
			{"owners", []string{"LOOMATIC_LANE=adv-a", "LOOMATIC_LANE_NOTIFY=owners"}, false},
			{"reports to owner", []string{"LOOMATIC_LANE=adv-a", "LOOMATIC_LANE_REPORTS_TO=owner"}, false},
		} {
			t.Run(harness+"/"+c.label, func(t *testing.T) {
				stdout, python, loomux := f.run(t, command, c.names)
				want := ""
				if c.runs {
					want = "--as=loomux-notify hook " + harness
					if harness == "codex" {
						want += ` {"type": "agent-turn-complete"}`
					}
				}
				if python || loomux != want {
					t.Fatalf("ran %q (want %q), python3 %v", loomux, want, python)
				}
				if harness == "agy" && strings.TrimSpace(stdout) != hconfig.AgyPass {
					t.Fatalf("stdout %q", stdout)
				}
			})
		}
	}
}

// Only the loomux notify.toml switches the notifier on: the former ~/.config/mux one, read until v0.2.0 (#310's
// compatibility release), is not; without an executable loomux binary no hook runs anything, never the former Python
// hooks on the recorded interpreter or on a python3 on PATH (#311 cutover), and Antigravity's hooks still answer.
func TestTheHooksNeverRunTheFormerPython(t *testing.T) {
	f := newLaneFixture(t)
	commands := notifyCommands(t, f.home)
	config := filepath.Join(f.base, "config/loomux/notify.toml")
	if err := os.Remove(config); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(f.base, "config/mux/notify.toml"), "enabled = true\n", 0o644)
	for harness, command := range commands {
		if _, python, loomux := f.run(t, command, nil); python || loomux != "" {
			t.Errorf("%s: the former notify.toml switched the notifier on", harness)
		}
	}
	write(t, config, "enabled = true\n", 0o644)
	for _, state := range []string{"not executable", "missing"} {
		if state == "missing" {
			if err := os.Remove(f.loomux); err != nil {
				t.Fatal(err)
			}
		} else if err := os.Chmod(f.loomux, 0o644); err != nil {
			t.Fatal(err)
		}
		for harness, command := range commands {
			stdout, python, loomux := f.run(t, command, nil)
			if python || loomux != "" {
				t.Errorf("%s, loomux %s: the notifier ran %q, python3 %v", harness, state, loomux, python)
			}
			if harness == "agy" && strings.TrimSpace(stdout) != hconfig.AgyPass {
				t.Errorf("agy, loomux %s: stdout %q", state, stdout)
			}
		}
		for _, harness := range []string{"codex", "agy"} {
			command, err := hconfig.LaneSessionCommand(f.home, harness)
			if err != nil {
				t.Fatal(err)
			}
			stdout, python, loomux := f.run(t, []string{"sh", "-c", command}, lanes["LOOMATIC_LANE"])
			if python || loomux != "" || (harness == "agy" && strings.TrimSpace(stdout) != "{}") {
				t.Errorf("%s, loomux %s: the lane session hook ran %q, python3 %v, stdout %q", harness, state, loomux,
					python, stdout)
			}
		}
	}
}
