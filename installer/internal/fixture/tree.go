package fixture

// The fixture repository the installer suites install from (#228): installer/ itself without its tests, the runtime
// code the engine loads from the members its manifest uses, the minimal trees under installer/tests/fixtures/tree and,
// for every other source the manifest names, a stub of its type. FixtureRepo is one shared, read-only tree per test
// binary; CopyFixtureRepo a writable one. With LOOMATIC_INSTALLER_TREES=checkout, FixtureRepo is the checkout itself.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/whirmill/loomatic/installer/internal/bsync"
	"github.com/whirmill/loomatic/installer/internal/contracts"
	"github.com/whirmill/loomatic/installer/internal/engramcfg"
	"github.com/whirmill/loomatic/installer/internal/manifest"
	"github.com/whirmill/loomatic/installer/internal/orchestrationcfg"
	"github.com/whirmill/loomatic/installer/internal/picfg"
	"github.com/whirmill/loomatic/installer/internal/py"
	"github.com/whirmill/loomatic/installer/internal/skills"
	"github.com/whirmill/loomatic/installer/internal/worktrunkcfg"
)

const (
	// Trees is the switch to the checkout's own trees.
	Trees = "LOOMATIC_INSTALLER_TREES"
	Stub  = "# A fixture stub (installer/tests/fixture_tree.py): the installer copies it, nothing runs it.\n"
	// ExecutableStub keeps an interpreter line, as every real executable has (#244).
	ExecutableStub = "#!/bin/sh\n" + Stub + "echo \"fixture stub $0: nothing runs it\" >&2\nexit 1\n"
	GoStub         = "// A fixture stub (installer/tests/fixture_tree.py): the installer builds it, nothing runs it.\n" +
		"package main\n\nimport \"os\"\n\nfunc main() {\n\tos.Stderr.WriteString(\"fixture stub: nothing runs it\\n\")\n" +
		"\tos.Exit(1)\n}\n"
	GoModStub = "module github.com/whirmill/loomatic\n\ngo 1.21\n"
)

var (
	// Uses is the members' runtime code the engine loads.
	Uses = []string{"tools/gpu", "tools/mux/bin", "tools/mux/lib", "tools/mux/herdr-plugins"}
	// Closure is the rest of what the engine reads: the Python pin, and the test kit's lane markers.
	Closure = []string{".python-version", "tests/testkit/src"}
	// What the copies leave out: installer/'s own (its tests and caches), the members' (also node_modules).
	installerIgnore = map[string]bool{"tests": true, "__pycache__": true, ".pytest_cache": true}
	membersIgnore   = map[string]bool{"tests": true, "__pycache__": true, ".pytest_cache": true, "node_modules": true}
)

// Source is a source the installer reads: a file, a directory or a Go command package.
type Source struct {
	Path       string
	Kind       string // file, dir, go
	Executable bool
}

// Sources is every source the installer reads from repo: the manifest's sync roots and the files the engine's own
// tables name.
func Sources(repo string) ([]Source, error) {
	data, err := os.ReadFile(filepath.Join(repo, "installer/manifest.toml"))
	if err != nil {
		return nil, err
	}
	table, err := py.LoadsTOML(string(data))
	if err != nil {
		return nil, err
	}
	var found []Source
	components := manifest.Components(table)
	for _, name := range components.Keys() {
		for _, item := range py.Iter(py.Dict(components.Value(name)).Value("sync_roots")) {
			root := py.Dict(item)
			found = append(found, Source{filepath.Join(repo, py.Str(root.Value("source"))),
				py.Str(py.GetOr(root, "type", "file")), strings.HasPrefix(py.Str(root.Value("target")), "~/.local/bin/")})
		}
	}
	selection, err := skills.Load(repo)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, skill := range selection.Optional {
		names = append(names, skill.Name)
	}
	optional := skills.Optional(names)
	roots, err := picfg.SourceRoots(repo, filepath.Join(repo, "home"), &optional)
	if err != nil {
		return nil, err
	}
	for _, root := range roots {
		found = append(found, Source{root.Source, "file", filepath.Base(filepath.Dir(root.Target)) == "bin"})
	}
	for _, file := range engramcfg.Files {
		found = append(found, Source{filepath.Join(repo, file.Source), "file", file.Mode&0o111 != 0})
	}
	return append(found, Source{filepath.Join(repo, worktrunkcfg.HydrateSource), "file", true},
		Source{filepath.Join(repo, orchestrationcfg.Skill), "file", false},
		Source{filepath.Join(repo, engramcfg.SkillSource), "file", false}), nil
}

// copyTree is shutil.copytree with symlinks kept, ignoring the test and cache trees.
func copyTree(source, destination string, ignored map[string]bool) error {
	return filepath.Walk(source, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		relative, _ := filepath.Rel(source, path)
		name := info.Name()
		if relative != "." && ignored != nil && (ignored[name] || strings.HasSuffix(name, ".pyc")) {
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		target := filepath.Join(destination, relative)
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			_ = os.Remove(target)
			return os.Symlink(link, target)
		case info.IsDir():
			return os.MkdirAll(target, info.Mode().Perm()|0o700)
		default:
			return bsync.Copy2(path, target)
		}
	})
}

// CopyFixtureRepo builds a fixture repository at destination (created; its parent must exist).
func CopyFixtureRepo(destination string) (string, error) {
	checkout := Checkout()
	if err := os.Mkdir(destination, 0o777); err != nil {
		return "", err
	}
	if err := copyTree(filepath.Join(checkout, "installer"), filepath.Join(destination, "installer"), installerIgnore); err != nil {
		return "", err
	}
	for _, relative := range append(append([]string{}, Uses...), Closure...) {
		source := filepath.Join(checkout, relative)
		info, err := os.Stat(source)
		if err != nil {
			return "", err
		}
		target := filepath.Join(destination, relative)
		if err := os.MkdirAll(filepath.Dir(target), 0o777); err != nil {
			return "", err
		}
		if info.IsDir() {
			err = copyTree(source, target, membersIgnore)
		} else {
			err = bsync.Copy2(source, target)
		}
		if err != nil {
			return "", err
		}
	}
	if err := copyTree(filepath.Join(checkout, "installer/tests/fixtures/tree"), destination, nil); err != nil {
		return "", err
	}
	for _, target := range contracts.Targets() {
		text, err := contracts.Render(target[0], filepath.Join(destination, "contracts"), nil)
		if err != nil {
			return "", err
		}
		rendered := filepath.Join(destination, target[1])
		if err := os.MkdirAll(filepath.Dir(rendered), 0o777); err != nil {
			return "", err
		}
		if err := os.WriteFile(rendered, []byte(text), 0o644); err != nil {
			return "", err
		}
	}
	sources, err := Sources(destination)
	if err != nil {
		return "", err
	}
	for _, source := range sources {
		if err := WriteStub(destination, source); err != nil {
			return "", err
		}
	}
	git := []string{"-C", destination, "-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid", "-c",
		"commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}
	for _, command := range [][]string{{"init", "-q", "-b", "main"}, {"add", "-A"}, {"commit", "-q", "-m", "fixture"}} {
		process := exec.Command("git", append(append([]string{}, git...), command...)...)
		process.Env = gitEnv()
		if output, err := process.CombinedOutput(); err != nil {
			return "", fmt.Errorf("git %s: %v: %s", strings.Join(command, " "), err, output)
		}
	}
	return destination, nil
}

// gitEnv keeps the user's global and system Git config out of the fixture's commit.
func gitEnv() []string {
	return append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
}

// WriteStub writes a source's stub of its type unless something is there.
func WriteStub(repo string, source Source) error {
	if _, err := os.Lstat(source.Path); err == nil {
		return nil
	}
	switch source.Kind {
	case "dir":
		if err := os.MkdirAll(source.Path, 0o777); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(source.Path, "README"), []byte(Stub), 0o644)
	case "go":
		if err := os.MkdirAll(source.Path, 0o777); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(source.Path, "main.go"), []byte(GoStub), 0o644); err != nil {
			return err
		}
		if _, err := os.Stat(filepath.Join(repo, "go.mod")); err != nil {
			return os.WriteFile(filepath.Join(repo, "go.mod"), []byte(GoModStub), 0o644)
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(source.Path), 0o777); err != nil {
		return err
	}
	if source.Executable {
		return os.WriteFile(source.Path, []byte(ExecutableStub), 0o755)
	}
	return os.WriteFile(source.Path, []byte(Stub), 0o644)
}

var (
	shared     string
	sharedErr  error
	sharedOnce sync.Once
	holders    []string
)

// FixtureRepo is the shared fixture repository of this test binary, built once: never write into it. The checkout
// itself when LOOMATIC_INSTALLER_TREES is "checkout"; any other value of it is refused (fails closed).
func FixtureRepo() (string, error) {
	switch trees := os.Getenv(Trees); trees {
	case "checkout":
		return Checkout(), nil
	case "":
	default:
		return "", fmt.Errorf("%s=%s: unset it (the fixture repository) or set it to 'checkout'", Trees,
			py.ReprString(trees))
	}
	sharedOnce.Do(func() {
		// Inside the test kit's temporary home when there is one (gokit.Main removes it after the run).
		holder, err := os.MkdirTemp(os.Getenv("LOOMATIC_TEST_HOME"), "installer-fixture-repo-")
		if err != nil {
			sharedErr = err
			return
		}
		holder, _ = filepath.EvalSymlinks(holder)
		holders = append(holders, holder)
		shared, sharedErr = CopyFixtureRepo(filepath.Join(holder, "repo"))
	})
	return shared, sharedErr
}

// Cleanup removes the shared fixture repository (a TestMain calls it after the run).
func Cleanup() {
	for _, holder := range holders {
		_ = os.RemoveAll(holder)
	}
}
