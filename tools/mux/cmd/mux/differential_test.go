package main

// A black-box differential check: the Python launchers (tools/mux/bin/<name>, on the repository's Python) and this
// binary (linked under the same names) run the same command lines, each in a fresh temporary home; exit code, stdout
// and stderr must be the same once each home's path reads HOME. It skips where no Python 3.11+ runs the launchers
// (MUX_TEST_PYTHON names one; else the repository's uv environment, else python3 on PATH). Every case starts from an
// empty store with no fake CLI: the parity of populated stores and of the fakes' calls is the ported unit tests'.

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

type diffCase struct {
	tool string
	args []string
	env  []string
}

func diffCases() []diffCase {
	rex, herdr := []string{"MUX_BACKEND=rex"}, []string{"MUX_BACKEND=herdr"}
	cases := []diffCase{
		{"mux", nil, nil}, {"mux", []string{"--help"}, nil}, {"mux", []string{"bogus"}, nil},
		{"mux", []string{"backend"}, nil}, {"mux", []string{"backend", "--json"}, nil},
		{"mux", []string{"backend", "set", "bogus"}, nil}, {"mux", []string{"backend", "set", "rex"}, nil},
		{"mux", []string{"backend", "--json"}, rex}, {"mux", []string{"backend"}, []string{"MUX_BACKEND=nonsense"}},
		{"mux", []string{"backend"}, []string{"REX_BLOCK=block:1"}}, {"mux", []string{"backend"}, []string{"HERDR_ENV=1"}},
		{"mux", []string{"hosts"}, nil}, {"mux", []string{"hosts", "--json"}, nil}, {"mux", []string{"hosts", "--bogus"}, nil},
		{"mux", []string{"notify"}, nil}, {"mux", []string{"notify", "--help"}, nil},
		{"mux", []string{"notify", "status"}, nil}, {"mux", []string{"notify", "status", "--json"}, nil},
		{"mux", []string{"notify", "on"}, nil}, {"mux", []string{"notify", "off"}, nil}, {"mux", []string{"notify", "test"}, nil},
		{"mux", []string{"notify", "on", "--server", "https://ntfy.example.org/", "--topic", "t1", "--priority", "2"}, nil},
		{"mux", []string{"notify", "on", "--server", "http://ntfy.example.org", "--topic", "bad topic"}, nil},
		{"mux", []string{"notify", "status"}, []string{"LOOMATIC_LANE=lane-x"}},
		{"mux", []string{"notify", "off"}, []string{"LOOMATIC_LANE=lane-x"}},
		{"lane-heavy", []string{"--help"}, nil}, {"lane-heavy", []string{"status", "--bogus"}, nil},
		{"lane-heavy", []string{"--wait-min", "x", "true"}, nil}, {"lane-heavy", []string{"true"}, nil},
		{"lane-heavy", []string{"sh", "-c", "echo out; echo err >&2; exit 3"}, nil},
		{"lane-heavy", []string{"--", "status"}, nil}, {"lane-heavy", []string{"no-such-command-x"}, nil},
		{"git-ff-default", []string{"--help"}, nil}, {"git-ff-default", []string{"--timeout", "0"}, nil},
		{"git-ff-default", []string{"--timeout", "x"}, nil}, {"git-ff-default", []string{"--bogus"}, nil},
		{"git-ff-default", []string{"/nonexistent-x"}, nil}, {"git-ff-default", []string{"/"}, nil},
	}
	// lane through the launcher: its backend choice, help, usage errors and the no-backend refusals (the engine's own
	// differential, tools/mux/internal/lane, covers the rest).
	for _, env := range [][]string{nil, rex, herdr, {"REX_BLOCK=block:1"}, {"HERDR_ENV=1"}} {
		cases = append(cases, diffCase{"lane", nil, env}, diffCase{"lane", []string{"--help"}, env},
			diffCase{"lane", []string{"bogus"}, env}, diffCase{"lane", []string{"status", "--json"}, env},
			diffCase{"lane", []string{"read", "lane-none"}, env}, diffCase{"lane", []string{"guard"}, env})
	}
	cases = append(cases, diffCase{"lane", []string{"help", "all"}, nil}, diffCase{"lane", []string{"start", "--help"}, rex},
		diffCase{"lane", []string{"start", "x", "--kind", "claude", "--cwd", "/"}, nil},
		diffCase{"lane", []string{"reroute", "x"}, nil}, diffCase{"lane", []string{"route"}, nil},
		diffCase{"lane", []string{"quota"}, nil}, diffCase{"lane", []string{"status"}, []string{"MUX_BACKEND=rex"}},
		diffCase{"lane", []string{"remote", "--help"}, nil}, diffCase{"lane", []string{"prune", "--days", "x"}, nil})
	for _, tool := range []string{"mux-job", "mux-service"} {
		cases = append(cases, diffCase{tool, nil, nil}, diffCase{tool, []string{"--help"}, nil},
			diffCase{tool, []string{"status"}, nil})
		for _, env := range [][]string{rex, herdr} {
			cases = append(cases, diffCase{tool, nil, env}, diffCase{tool, []string{"--help"}, env},
				diffCase{tool, []string{"bogus"}, env})
		}
	}
	for _, env := range [][]string{rex, herdr} {
		cases = append(cases, diffCase{"mux-job", []string{"status"}, env}, diffCase{"mux-job", []string{"status", "--json"}, env},
			diffCase{"mux-job", []string{"wait"}, env}, diffCase{"mux-job", []string{"log", "x"}, env},
			diffCase{"mux-job", []string{"stop", "x"}, env}, diffCase{"mux-job", []string{"clean", "x"}, env},
			diffCase{"mux-job", []string{"prune"}, env}, diffCase{"mux-job", []string{"run", "build"}, env},
			diffCase{"mux-job", []string{"wait", "x", "--timeout-min", "x"}, env},
			diffCase{"mux-service", []string{"list"}, env}, diffCase{"mux-service", []string{"stop", "x"}, env},
			diffCase{"mux-service", []string{"start", "web"}, env}, diffCase{"mux-service", []string{"restart", "x"}, env},
			diffCase{"mux-service", []string{"start", "web", "--cwd", ".", "--timeout-s", "x", "--", "true"}, env})
	}
	for _, tool := range []string{"herdr-job", "herdr-service"} {
		cases = append(cases, diffCase{tool, nil, nil}, diffCase{tool, []string{"--help"}, nil},
			diffCase{tool, []string{"bogus"}, nil})
	}
	return cases
}

func diffPython(t *testing.T) string {
	interpreter := os.Getenv("MUX_TEST_PYTHON")
	if interpreter == "" {
		if venv := gokit.RepoPath(t, ".venv/bin/python"); fileExists(venv) {
			interpreter = venv
		} else if found, err := exec.LookPath("python3"); err == nil {
			interpreter = found
		}
	}
	if interpreter == "" {
		return ""
	}
	if exec.Command(interpreter, "-c", "import sys; sys.exit(sys.version_info < (3, 11))").Run() != nil {
		return ""
	}
	return interpreter
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestDifferentialAgainstPython(t *testing.T) {
	python := diffPython(t)
	if python == "" {
		t.Skip("no Python 3.11+ for the launchers: no differential check")
	}
	bin := gokit.RepoPath(t, "tools/mux/bin")
	if !fileExists(filepath.Join(bin, "mux")) {
		t.Skip("the Python launchers are absent: no differential check")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	links := filepath.Join(gokit.Home(t), "launchers")
	os.MkdirAll(links, 0o755)
	for _, name := range []string{"mux", "mux-job", "mux-service", "herdr-job", "herdr-service", "lane-heavy",
		"git-ff-default", "lane"} {
		if err := os.Symlink(self, filepath.Join(links, name)); err != nil {
			t.Fatal(err)
		}
	}
	// The python3 a Python launcher finds on PATH, alone: the interpreter's own directory may hold the real rex and
	// herdr (Homebrew's /opt/homebrew/bin), which no test may run.
	pythonOnly := filepath.Join(gokit.Home(t), "python-only")
	os.MkdirAll(pythonOnly, 0o755)
	if err := os.WriteFile(filepath.Join(pythonOnly, "python3"), []byte("#!/bin/sh\nexec '"+python+"' \"$@\"\n"),
		0o755); err != nil {
		t.Fatal(err)
	}
	same := 0
	cases := diffCases()
	for _, c := range cases {
		run := func(side string) (int, string, string) {
			home := gokit.Home(t)
			argv := append([]string{filepath.Join(links, c.tool)}, c.args...)
			if side == "python" {
				argv = append([]string{python, "-B", filepath.Join(bin, c.tool)}, c.args...)
			}
			command := exec.Command(argv[0], argv[1:]...)
			command.Dir = home
			path := gokit.SystemPath()
			if side == "python" { // a launcher execs herdr-job and herdr-service on the python3 first on PATH
				path = gokit.SystemPath(pythonOnly)
			}
			command.Env = gokit.Env(t, append([]string{"HOME=" + home, "PATH=" + path, "COLUMNS=80",
				"LANE_HEAVY_DIR=" + filepath.Join(home, "heavy"), "PYTHONDONTWRITEBYTECODE=1", childMarker + "=1"},
				c.env...)...)
			var stdout, stderr bytes.Buffer
			command.Stdout, command.Stderr = &stdout, &stderr
			err := command.Run()
			code := 0
			if exit, ok := err.(*exec.ExitError); ok {
				code = exit.ExitCode()
			} else if err != nil {
				t.Fatalf("%s %v: %v", side, c.args, err)
			}
			clean := func(text string) string {
				return strings.ReplaceAll(strings.ReplaceAll(text, home, "HOME"), filepath.Join(bin, c.tool), "TOOL")
			}
			return code, clean(stdout.String()), clean(stderr.String())
		}
		pyCode, pyOut, pyErr := run("python")
		goCode, goOut, goErr := run("go")
		if pyCode != goCode || pyOut != goOut || pyErr != goErr {
			t.Errorf("%s %q %v differs\npython exit %d\nstdout %q\nstderr %q\ngo     exit %d\nstdout %q\nstderr %q",
				c.tool, c.args, c.env, pyCode, pyOut, pyErr, goCode, goOut, goErr)
			continue
		}
		same++
	}
	t.Logf("%d of %d invocations identical", same, len(cases))
}
