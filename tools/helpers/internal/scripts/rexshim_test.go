package scripts

// tools/helpers/tests/test_rex_shim.py, one to one: the rex shim runs the CLI matching the server: $REX_BIN_DIR,
// $REX_APP, the server copy, then the app bundles.

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

var bin, _ = filepath.Abs("../../bin")

const (
	bundled = "Contents/Helpers/Rex Server.rex/Contents/MacOS/rex"
	// Where Rex.app installs the server it runs (and REX_BIN_DIR points), under HOME.
	serverCopy = "Library/Application Support/com.superlogical.rex/RexServer/Versions/Current/Rex Server.app/Contents/MacOS/rex"
)

// fakeCLI is an executable that prints its name and arguments, one per line.
func fakeCLI(t *testing.T, path, name string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho "+name+"\nfor a in \"$@\"; do echo \"$a\"; done\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

type shim struct {
	t                       *testing.T
	tmp, home, system, path string
}

func newShim(t *testing.T) *shim {
	tmp := filepath.Join(gokit.Home(t), "rex shim")
	s := &shim{t: t, tmp: tmp, home: filepath.Join(tmp, "home"), path: filepath.Join(tmp, "bin/rex"),
		// A copy whose system location is inside the test, so the real /Applications/Rex.app never answers.
		system: filepath.Join(tmp, "System Applications/Rex.app")}
	os.MkdirAll(s.home, 0o755)
	os.MkdirAll(filepath.Dir(s.path), 0o755)
	data, err := os.ReadFile(filepath.Join(bin, "rex"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if strings.Count(text, `"/Applications/Rex.app/`) != 1 {
		t.Fatalf("the shim names /Applications/Rex.app %d times", strings.Count(text, `"/Applications/Rex.app/`))
	}
	text = strings.Replace(text, `"/Applications/Rex.app/`, `"`+s.system+`/`, 1)
	if err := os.WriteFile(s.path, []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *shim) run(args []string, env ...string) (int, string, string) {
	command := exec.Command(s.path, args...)
	command.Env = append([]string{"PATH=" + gokit.SystemPath(), "HOME=" + s.home}, env...)
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), stdout.String(), stderr.String()
	} else if err != nil {
		s.t.Fatal(err)
	}
	return 0, stdout.String(), stderr.String()
}

func (s *shim) lines(args []string, env ...string) []string {
	s.t.Helper()
	code, stdout, stderr := s.run(args, env...)
	if code != 0 {
		s.t.Fatalf("exit %d: %s", code, stderr)
	}
	return strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
}

func (s *shim) expect(got []string, want ...string) {
	s.t.Helper()
	if !reflect.DeepEqual(got, want) {
		s.t.Errorf("got %q, want %q", got, want)
	}
}

func TestRexBinDirWinsAndPassesArgumentsVerbatim(t *testing.T) {
	s := newShim(t)
	fakeCLI(t, filepath.Join(s.system, bundled), "system")
	fakeCLI(t, filepath.Join(s.tmp, "rex bin/rex"), "server")
	s.expect(s.lines([]string{"capture", "--trim", "a b", ""}, "REX_BIN_DIR="+filepath.Join(s.tmp, "rex bin")),
		"server", "capture", "--trim", "a b", "")
}

func TestOrderRexAppThenServerCopyThenUserThenSystem(t *testing.T) {
	s := newShim(t)
	fakeCLI(t, filepath.Join(s.system, bundled), "system")
	s.expect(s.lines([]string{"ls"}), "system", "ls")
	fakeCLI(t, filepath.Join(s.home, "Applications/Rex.app", bundled), "user")
	s.expect(s.lines([]string{"ls"}), "user", "ls")
	fakeCLI(t, filepath.Join(s.home, serverCopy), "server")
	s.expect(s.lines([]string{"ls"}), "server", "ls")
	fakeCLI(t, filepath.Join(s.tmp, "Custom Rex.app", bundled), "custom")
	s.expect(s.lines([]string{"ls"}, "REX_APP="+filepath.Join(s.tmp, "Custom Rex.app")), "custom", "ls")
	// A REX_BIN_DIR without a CLI (a stale variable) falls through.
	s.expect(s.lines([]string{"ls"}, "REX_BIN_DIR="+filepath.Join(s.tmp, "missing")), "server", "ls")
}

func TestNeverRunsItselfAgain(t *testing.T) {
	s := newShim(t)
	fakeCLI(t, filepath.Join(s.system, bundled), "system")
	s.expect(s.lines([]string{"ls"}, "REX_BIN_DIR="+filepath.Dir(s.path)), "system", "ls")
	link := filepath.Join(s.tmp, "linked/rex")
	os.MkdirAll(filepath.Dir(link), 0o755)
	if err := os.Symlink(s.path, link); err != nil {
		t.Fatal(err)
	}
	s.expect(s.lines([]string{"ls"}, "REX_BIN_DIR="+filepath.Dir(link)), "system", "ls")
}

func TestMissingRexAppFailsClearly(t *testing.T) {
	s := newShim(t)
	code, stdout, stderr := s.run([]string{"ls"})
	if code != 127 || stdout != "" || !strings.Contains(stderr, "no Rex CLI found") {
		t.Errorf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}
