package syncmain

// A black-box differential check against the Python installer (installer/sync.py of the fixture repository): the same
// command lines, each side on a temporary home of its own, must give the same exit code, stdout and stderr, and the
// installs the same home (paths, kinds, modes, file digests, link targets), once the temporary roots are normalized
// and the deliberate differences masked (listed in maskDeliberate). It skips without a Python 3.11+
// (LOOMATIC_SYNC_PYTHON names one) or without the Python installer in the fixture tree, and reports how many
// invocations were identical.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/installer/internal/app"
	"github.com/whirmill/loomatic/installer/internal/hconfig"
	"github.com/whirmill/loomatic/installer/internal/py"
	"github.com/whirmill/loomatic/tests/gokit"
)

// diffPython is the interpreter the Python installer runs on, resolved, or "".
func diffPython() string {
	if named := os.Getenv("LOOMATIC_SYNC_PYTHON"); named != "" {
		return named
	}
	dirs := append(filepath.SplitList(os.Getenv("PATH")), "/opt/homebrew/bin", "/usr/local/bin", "/usr/bin")
	for _, dir := range dirs {
		if resolved, err := filepath.EvalSymlinks(filepath.Join(dir, "python3")); err == nil && filepath.IsAbs(dir) &&
			hconfig.PythonAtLeast(resolved, hconfig.MinPython) {
			return resolved
		}
	}
	return ""
}

type diffSide struct {
	root, home string
}

func newDiffSide(t *testing.T, name string) diffSide {
	t.Helper()
	raw, err := os.MkdirTemp("", "diff-"+name+"-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(raw) })
	root, _ := filepath.EvalSymlinks(raw)
	side := diffSide{root: root, home: filepath.Join(root, "home")}
	if err := os.MkdirAll(side.home, 0o755); err != nil {
		t.Fatal(err)
	}
	return side
}

func (s diffSide) env(python string) []string {
	return []string{"HOME=" + s.home, "PATH=" + gokit.SystemPath(filepath.Dir(python)), "LOOMATIC_REX_AGENT_SETUP=0",
		"LOOMATIC_HERDR_AGENT_SETUP=0", "PYTHONDONTWRITEBYTECODE=1", "LANG=C.UTF-8"}
}

func (s diffSide) args(args []string) []string {
	out := make([]string, len(args))
	for index, arg := range args {
		out[index] = strings.ReplaceAll(arg, "{home}", s.home)
	}
	return out
}

var (
	pythonVersionJSON = regexp.MustCompile(`"python": "[^"]*"`)
	timestamp         = regexp.MustCompile(`\d{8}-\d{6}(-\d+)?`)
	temporaryName     = regexp.MustCompile(`(/tmp/[a-z-]+-)[A-Za-z0-9_]+`)
	isoTime           = regexp.MustCompile(`"time": "\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d[^"]*"`)
)

// maskDeliberate masks the deliberate differences: the version doctor reports (the Python's own interpreter there,
// the first Python 3.11+ on PATH here) and the interpreter the hooks' link names (likewise).
func maskDeliberate(text string) string {
	text = pythonVersionJSON.ReplaceAllString(text, `"python": "<python>"`)
	text = isoTime.ReplaceAllString(text, `"time": "<time>"`)
	return timestamp.ReplaceAllString(text, "<timestamp>")
}

// normalize replaces the side's temporary root and the random part of a temporary name (tempfile's, os.MkdirTemp's).
func (s diffSide) normalize(text, python string) string {
	text = strings.ReplaceAll(text, s.root, "<ROOT>")
	text = temporaryName.ReplaceAllString(text, "${1}<tmp>")
	return maskDeliberate(text)
}

// tree is the home's entries: path, kind, mode, and a file's digest or a link's target.
func (s diffSide) tree(t *testing.T, python string) []string {
	t.Helper()
	var out []string
	_ = filepath.WalkDir(s.home, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || path == s.home {
			return nil
		}
		relative, _ := filepath.Rel(s.home, path)
		info, _ := os.Lstat(path)
		line := maskDeliberate(relative) + " " + info.Mode().String()
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			target, _ := os.Readlink(path)
			if relative == hconfig.HookPython {
				target = "<python>" // the deliberate difference: each side's interpreter
			}
			line += " -> " + s.normalize(target, python)
		case info.Mode().IsRegular():
			data, _ := os.ReadFile(path)
			if strings.HasSuffix(relative, ".json") || strings.HasSuffix(relative, ".toml") || bytes.HasPrefix(data, []byte("#!")) {
				data = []byte(s.normalize(string(data), python))
			}
			if filepath.Base(relative) == ".loomatic-managed.json" {
				data = []byte(s.checkedLauncherDigest(t, filepath.Dir(relative), string(data)))
			}
			if strings.HasSuffix(relative, ".json") && len(data) < 4096 {
				line += " " + strings.ReplaceAll(string(data), "\n", "\\n") // shown whole: a difference names its field
				break
			}
			sum := sha256.Sum256(data)
			line += " " + hex.EncodeToString(sum[:8])
		}
		out = append(out, line)
		return nil
	})
	sort.Strings(out)
	return out
}

var launcherDigest = regexp.MustCompile(`"launcher": "([0-9a-f]{64})"`)

// checkedLauncherDigest checks a GPU kit's managed-files record names its launcher (~/.local/bin/<kit>, whose #! line
// names this side's home) by that file's digest, then masks it: the one digest that differs by the home.
func (s diffSide) checkedLauncherDigest(t *testing.T, kitDirectory, text string) string {
	t.Helper()
	match := launcherDigest.FindStringSubmatch(text)
	if match == nil {
		return text
	}
	data, err := os.ReadFile(filepath.Join(s.home, ".local/bin", filepath.Base(kitDirectory)))
	sum := sha256.Sum256(data)
	if err != nil || hex.EncodeToString(sum[:]) != match[1] {
		t.Errorf("%s: the launcher's recorded digest is not its file's (%v)", kitDirectory, err)
	}
	return launcherDigest.ReplaceAllString(text, `"launcher": "<digest>"`)
}

type diffRun struct {
	code           int
	stdout, stderr string
	tree           []string
}

func runPythonSync(t *testing.T, python, repo string, side diffSide, args []string) syncResult {
	t.Helper()
	command := exec.Command(python, append([]string{filepath.Join(repo, "installer/sync.py")}, side.args(args)...)...)
	command.Env, command.Dir = side.env(python), side.root
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return syncResult{code, stdout.String(), stderr.String()}
}

func TestDifferentialAgainstThePythonInstaller(t *testing.T) {
	if testing.Short() {
		t.Skip("the differential check runs 132 invocations on each side")
	}
	python := diffPython()
	if python == "" {
		t.Skip("no Python 3.11+ for the Python installer")
	}
	repo := fixtureRepo(t)
	if _, err := os.Stat(filepath.Join(repo, "installer/sync.py")); err != nil {
		t.Skip("the fixture tree has no Python installer")
	}
	cases := [][]string{
		{"--help"}, {}, {"nope"}, {"install", "--help"}, {"doctor", "--help"}, {"preview", "--help"}, {"list", "--help"},
		{"install", "--bogus"}, {"list"}, {"list", "--json"},
		{"preview", "--components", "git,zsh"}, {"preview", "--components", "nope"}, {"preview", "--json", "--components", "claude"},
		{"doctor", "--home", "{home}", "--components", "git", "--json"},
		{"install", "--yes", "--dry-run", "--home", "{home}", "--components", "ssh,git"},
		{"install", "--yes", "--skip-dependency-install", "--home", "{home}", "--components", "ssh,git,zsh"},
		{"install", "--yes", "--skip-dependency-install", "--home", "{home}", "--components", "claude"},
		{"install", "--yes", "--home", "{home}", "--components", "no-such-component"},
	}
	// Every component: its preview, its explicit install's plan, and its configuration-only install.
	data, err := app.LoadManifest(filepath.Join(repo, "installer/manifest.toml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range py.Dict(data.Value("components")).Keys() {
		cases = append(cases, []string{"preview", "--json", "--components", name},
			[]string{"install", "--yes", "--dry-run", "--home", "{home}", "--components", name},
			[]string{"install", "--yes", "--skip-dependency-install", "--home", "{home}", "--components", name})
	}
	identical := 0
	for _, args := range cases {
		pySide, goSide := newDiffSide(t, "py"), newDiffSide(t, "go")
		pyResult := runPythonSync(t, python, repo, pySide, args)
		goResult := runSync(t, repo, goSide.env(python), goSide.args(args)...)
		pyRun := diffRun{pyResult.code, pySide.normalize(pyResult.stdout, python), pySide.normalize(pyResult.stderr, python), pySide.tree(t, python)}
		goRun := diffRun{goResult.code, goSide.normalize(goResult.stdout, python), goSide.normalize(goResult.stderr, python), goSide.tree(t, python)}
		label := strings.Join(args, " ")
		same := true
		if pyRun.code != goRun.code {
			t.Errorf("%q: exit %d (Python) != %d (Go)", label, pyRun.code, goRun.code)
			same = false
		}
		for _, part := range []struct{ name, py, go_ string }{{"stdout", pyRun.stdout, goRun.stdout}, {"stderr", pyRun.stderr, goRun.stderr},
			{"home", strings.Join(pyRun.tree, "\n"), strings.Join(goRun.tree, "\n")}} {
			if part.py != part.go_ {
				t.Errorf("%q: %s differs:\n%s", label, part.name, firstDifference(part.py, part.go_))
				same = false
			}
		}
		if same {
			identical++
		}
	}
	t.Logf("%d of %d invocations identical", identical, len(cases))
}

// firstDifference is the first differing line of two texts, with its neighbours.
func firstDifference(a, b string) string {
	left, right := strings.Split(a, "\n"), strings.Split(b, "\n")
	for index := 0; index < max(len(left), len(right)); index++ {
		var l, r string
		if index < len(left) {
			l = left[index]
		}
		if index < len(right) {
			r = right[index]
		}
		if l != r {
			// A long line: from a little before its first differing character.
			at := 0
			for at < min(len(l), len(r)) && l[at] == r[at] {
				at++
			}
			from := max(0, at-80)
			return fmt.Sprintf("line %d, from byte %d\n  Python: %q\n  Go:     %q", index+1, from, l[min(from, len(l)):min(len(l), from+240)],
				r[min(from, len(r)):min(len(r), from+240)])
		}
	}
	return "(same lines)"
}
