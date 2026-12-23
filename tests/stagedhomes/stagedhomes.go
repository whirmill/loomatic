// Package stagedhomes is compare-staged-homes (tests/stagedhomes/cmd/compare-staged-homes), the developer check that
// a restructuring leaves every installed home unchanged: the Go port of tests/repo/compare_staged_homes.py (#312),
// which it replaced. It lives under tests/ beside the Go test kit because it is a test tool, never installed (no
// component names it) and run from a checkout with `go run`; its tests run in pr-gate's Go step and on-demand's go-core.
//
// Each revision (default origin/main, then HEAD) in turn is exported with `git archive` (committed files only) into one
// temporary source directory and installed with `installer/sync install --yes --skip-dependency-install --home <one
// temporary home>` in the Go test kit's hermetic environment (gokit.Scrub: no Rex or Herdr agent setup, no global Git
// config, no lane markers, no credential), the home also its HOME. installer/sync gets the pinned Go of
// installer/mise.toml (the go on PATH, else mise's install under the caller's home), first on PATH and linked into a
// mise data directory of the run (MISE_DATA_DIR), with the caller's module and build caches: both revisions build the
// installer and the Go commands from those caches, offline. Then both are moved aside, so both revisions install from
// and into the same paths (an installed file that names or hashes its path compares equal). The two homes are compared
// path by path: the kind (file, link, directory), the executable bit and the content, a link's target, with the source
// and home paths read as placeholders. The install record (installed.json, which names the run), the per-run backups,
// installer/sync's build cache (its binary is keyed by its sources) and the go command's telemetry counters are left
// out. A revision before the Go installer (#311: installer/sync.py or scripts/bootstrap.py) needs the retired Python
// and is refused (exit 2).
package stagedhomes

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/whirmill/loomatic/internal/cli"
	"github.com/whirmill/loomatic/tests/gokit"
)

// Ignored are the run-specific paths (prefixes of a home-relative path), never compared: the install record names
// the run; backups are per run; installer/sync's build cache (and its lock) is keyed by the installer's sources; the
// go command's local telemetry counts its runs (Go's user configuration directory: macOS's, else XDG's default).
var Ignored = []string{".local/state/loomatic/installed.json", ".local/state/loomatic/backups", ".cache/loomatic/installer",
	"Library/Application Support/go/telemetry", ".config/go/telemetry"}

// The placeholders a side's own source and home paths read as.
const (
	SourcePlaceholder = "<SRC>"
	HomePlaceholder   = "<HOME>"
)

// Entry is one path of a snapshot: Kind "dir", "link" (Target), "file" (Exec "x" or "-", Digest: the sha256 of the
// content with the placeholders) or "special".
type Entry struct {
	Kind, Target, Exec, Digest string
}

// Describe is the entry as a difference line shows it.
func (e Entry) Describe() string {
	switch e.Kind {
	case "file":
		return "file " + e.Exec + " " + e.Digest[:12]
	case "link":
		return "link " + e.Target
	}
	return e.Kind
}

func ignored(relative string) bool {
	return slices.ContainsFunc(Ignored, func(prefix string) bool { return strings.HasPrefix(relative, prefix) })
}

func normalized(data []byte, source, home string) []byte {
	data = bytes.ReplaceAll(data, []byte(home), []byte(HomePlaceholder))
	return bytes.ReplaceAll(data, []byte(source), []byte(SourcePlaceholder))
}

// Snapshot is every path under home but Ignored (slash-separated, relative to home) and its entry, with source and
// home read as placeholders. A link, to a directory too, is never followed.
func Snapshot(home, source string) (map[string]Entry, error) {
	found := map[string]Entry{}
	err := filepath.WalkDir(home, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == home {
			return nil
		}
		relative, err := filepath.Rel(home, path)
		if err != nil {
			return err
		}
		relative = filepath.ToSlash(relative)
		if ignored(relative) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		switch mode := entry.Type(); {
		case mode&fs.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			found[relative] = Entry{Kind: "link", Target: string(normalized([]byte(target), source, home))}
		case entry.IsDir():
			found[relative] = Entry{Kind: "dir"}
		case !mode.IsRegular():
			found[relative] = Entry{Kind: "special"}
		default:
			info, err := entry.Info()
			if err != nil {
				return err
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(normalized(data, source, home))
			executable := "-"
			if info.Mode()&0o111 != 0 {
				executable = "x"
			}
			found[relative] = Entry{Kind: "file", Exec: executable, Digest: hex.EncodeToString(sum[:])}
		}
		return nil
	})
	return found, err
}

// Differences is one line per path only on one side or different, sorted by path.
func Differences(base, head map[string]Entry) []string {
	var paths []string
	for path := range base {
		paths = append(paths, path)
	}
	for path := range head {
		if _, ok := base[path]; !ok {
			paths = append(paths, path)
		}
	}
	slices.Sort(paths)
	var lines []string
	for _, path := range paths {
		before, inBase := base[path]
		after, inHead := head[path]
		switch {
		case !inHead:
			lines = append(lines, "only in base: "+path)
		case !inBase:
			lines = append(lines, "only in head: "+path)
		case before != after:
			lines = append(lines, fmt.Sprintf("differs: %s (%s -> %s)", path, before.Describe(), after.Describe()))
		}
	}
	return lines
}

// Toolchain is the pinned Go and its caches.
type Toolchain struct {
	Go, GOROOT, ModuleCache, BuildCache string
}

// GoPin is installer/mise.toml's go under root.
func GoPin(root string) (string, error) {
	var mise struct {
		Tools map[string]any `toml:"tools"`
	}
	if _, err := toml.DecodeFile(filepath.Join(root, "installer/mise.toml"), &mise); err != nil {
		return "", err
	}
	pin, ok := mise.Tools["go"].(string)
	if !ok || pin == "" {
		return "", errors.New("installer/mise.toml pins no go")
	}
	return pin, nil
}

// PinnedGo finds the Go of pin with environ's caches: the go on environ's PATH, else mise's install under its HOME.
func PinnedGo(pin string, environ []string) (Toolchain, error) {
	var candidates []string
	path, _ := gokit.Lookup(environ, "PATH")
	for _, directory := range filepath.SplitList(path) {
		// The first executable go on PATH only, as a shell finds it.
		if info, err := os.Stat(filepath.Join(directory, "go")); directory != "" && err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			candidates = append(candidates, filepath.Join(directory, "go"))
			break
		}
	}
	if home, ok := gokit.Lookup(environ, "HOME"); ok && home != "" {
		candidates = append(candidates, filepath.Join(home, ".local/share/mise/installs/go", pin, "bin/go"))
	}
	for _, goCommand := range candidates {
		command := exec.Command(goCommand, "env", "GOROOT", "GOVERSION", "GOMODCACHE", "GOCACHE")
		command.Env = gokit.With(environ, "GOTOOLCHAIN=local")
		output, err := command.Output()
		lines := strings.Split(strings.TrimSpace(string(output)), "\n")
		if err == nil && len(lines) == 4 && lines[1] == "go"+pin {
			return Toolchain{Go: goCommand, GOROOT: lines[0], ModuleCache: lines[2], BuildCache: lines[3]}, nil
		}
	}
	return Toolchain{}, fmt.Errorf("no Go %s (installer/mise.toml) on PATH or in the user's mise installs: installer/sync "+
		"cannot build the installer", pin)
}

// WrapperEnv is environ for installer/sync: no GO* or CGO_* setting of the caller, the pinned Go first on PATH and in
// the mise data directory mise (its installs/go/<pin> links to the GOROOT), and the toolchain's caches.
func WrapperEnv(environ []string, toolchain Toolchain, mise string) []string {
	var kept []string
	for _, entry := range environ {
		if key, _, _ := strings.Cut(entry, "="); !strings.HasPrefix(key, "GO") && !strings.HasPrefix(key, "CGO_") {
			kept = append(kept, entry)
		}
	}
	path, _ := gokit.Lookup(kept, "PATH")
	return gokit.With(kept, "PATH="+filepath.Dir(toolchain.Go)+string(os.PathListSeparator)+path,
		"GOMODCACHE="+toolchain.ModuleCache, "GOCACHE="+toolchain.BuildCache, "MISE_DATA_DIR="+mise)
}

// MiseData makes directory a mise data directory whose installs hold the pinned Go (a link to its GOROOT), as CI's
// fixture home does: an install builds with mise's pinned Go only (installer/sync).
func MiseData(directory, pin string, toolchain Toolchain) error {
	installs := filepath.Join(directory, "installs/go")
	if err := os.MkdirAll(installs, 0o755); err != nil {
		return err
	}
	return os.Symlink(toolchain.GOROOT, filepath.Join(installs, pin))
}

// Runner runs argv in dir with env, stdin empty, and returns its exit code and combined output.
type Runner func(argv []string, dir string, env []string) (int, string, error)

// Run is the Runner of a real process.
func Run(argv []string, dir string, env []string) (int, string, error) {
	command := exec.Command(argv[0], argv[1:]...)
	command.Dir, command.Env = dir, env
	output, err := command.CombinedOutput()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), string(output), nil
	}
	if err != nil {
		return 0, string(output), err
	}
	return 0, string(output), nil
}

// ErrPythonRevision refuses a revision whose installer is the retired Python one.
var ErrPythonRevision = errors.New("a revision before the Go installer (#311: installer/sync.py or scripts/bootstrap.py) " +
	"needs the retired Python: compare revisions from #311 on")

// Install runs source's installer/sync install into home (also its HOME, made here) with environ (already hermetic
// and with the pinned Go: WrapperEnv) through run; components, when set, replace the default ones.
func Install(source, home, components string, environ []string, run Runner) (int, string, error) {
	sync := filepath.Join(source, "installer/sync")
	if info, err := os.Stat(sync); err != nil || !info.Mode().IsRegular() || isFile(filepath.Join(source, "installer/sync.py")) {
		return 0, "", ErrPythonRevision
	}
	if err := os.MkdirAll(home, 0o755); err != nil {
		return 0, "", err
	}
	argv := []string{sync, "install", "--yes", "--skip-dependency-install", "--home", home}
	if components != "" {
		argv = append(argv, "--components", components)
	}
	return run(argv, source, gokit.With(environ, "HOME="+home))
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// Export extracts the committed tree of ref in the repository root (git archive) into destination, which it makes.
func Export(root, ref, destination string) error {
	command := exec.Command("git", "-C", root, "archive", "--format=tar", ref)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	archive, err := command.Output()
	if err != nil {
		return fmt.Errorf("git archive %s failed: %s", ref, strings.TrimSpace(stderr.String()))
	}
	if err := os.MkdirAll(destination, 0o755); err != nil {
		return err
	}
	reader := tar.NewReader(bytes.NewReader(archive))
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if header.Typeflag == tar.TypeXGlobalHeader {
			continue // git archive's commit id
		}
		name := filepath.FromSlash(strings.TrimSuffix(header.Name, "/"))
		if !filepath.IsLocal(name) {
			return fmt.Errorf("git archive %s: an entry outside the tree: %s", ref, header.Name)
		}
		target := filepath.Join(destination, name)
		switch header.Typeflag {
		case tar.TypeDir:
			err = os.MkdirAll(target, 0o755)
		case tar.TypeSymlink:
			if err = os.MkdirAll(filepath.Dir(target), 0o755); err == nil {
				err = os.Symlink(header.Linkname, target)
			}
		case tar.TypeReg:
			if err = os.MkdirAll(filepath.Dir(target), 0o755); err == nil {
				err = writeEntry(target, reader, fs.FileMode(header.Mode).Perm())
			}
		default:
			err = fmt.Errorf("git archive %s: an entry of an unexpected type: %s", ref, header.Name)
		}
		if err != nil {
			return err
		}
	}
}

func writeEntry(target string, reader io.Reader, mode fs.FileMode) error {
	file, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(file, reader)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	return err
}

// Description is the command's help text.
const Description = "Install two revisions into two temporary homes and compare what they install (stage 7, Common rules)."

const epilog = `Prints each difference (` + "`only in base`, `only in head`, `differs`" + `) and a summary line. Exit: 0 the homes
are equal, 1 they differ, 2 usage or an install failed (its log is printed). Run it from the checkout with the pinned
Go: go run ./tests/stagedhomes/cmd/compare-staged-homes [--base REF] [--head REF] [--components LIST] [--keep].`

// Deps are Main's seams: the repository root, the caller's environment, the runner and the output.
type Deps struct {
	Root           string
	Environ        []string
	Run            Runner
	Stdout, Stderr io.Writer
}

// Main is the command: it returns the exit code.
func Main(argv []string, deps Deps) int {
	parser := cli.New("compare-staged-homes", Description)
	parser.Epilog, parser.RawDescription = epilog, true
	parser.Stdout, parser.Stderr = deps.Stdout, deps.Stderr
	base, head, components, keep := "origin/main", "HEAD", "", false
	parser.String(&base, "the revision to compare against (default origin/main)", "--base")
	parser.String(&head, "the revision under test (default HEAD; commit your work)", "--head")
	parser.String(&components, "install these components on both sides instead of the defaults", "--components")
	parser.Flag(&keep, "keep the temporary sources and homes (path printed)", "--keep")
	if code, ok := parser.Run(argv); !ok {
		return code
	}
	fail := func(format string, args ...any) int {
		fmt.Fprintf(deps.Stdout, "[compare_staged_homes] FAILED: "+format+"\n", args...)
		return 2
	}
	pin, err := GoPin(deps.Root)
	if err != nil {
		return fail("%v", err)
	}
	toolchain, err := PinnedGo(pin, deps.Environ)
	if err != nil {
		return fail("%v", err)
	}
	work, err := os.MkdirTemp("", "loomatic-staged-homes-")
	if err == nil {
		// Resolved (macOS's /var is a link): a path an install writes reads as its placeholder.
		work, err = filepath.EvalSymlinks(work)
	}
	if err != nil {
		return fail("%v", err)
	}
	defer func() {
		if keep {
			fmt.Fprintf(deps.Stdout, "[compare_staged_homes] kept %s\n", work)
		} else {
			_ = os.RemoveAll(work)
		}
	}()
	mise := filepath.Join(work, "mise")
	if err := MiseData(mise, pin, toolchain); err != nil {
		return fail("%v", err)
	}
	environ := WrapperEnv(gokit.Scrub(deps.Environ), toolchain, mise)
	// The same source and home paths for both revisions: each side's are moved aside after its snapshot.
	source, home := filepath.Join(work, "src"), filepath.Join(work, "home")
	var snapshots []map[string]Entry
	for _, side := range []struct{ name, ref string }{{"base", base}, {"head", head}} {
		if err := Export(deps.Root, side.ref, source); err != nil {
			return fail("%v", err)
		}
		fmt.Fprintf(deps.Stdout, "[compare_staged_homes] installing %s (%s) into %s\n", side.name, side.ref, home)
		code, output, err := Install(source, home, components, environ, deps.Run)
		if err != nil {
			return fail("the %s install (%s): %v", side.name, side.ref, err)
		}
		if code != 0 {
			fmt.Fprint(deps.Stdout, output)
			return fail("the %s install (%s) exited %d", side.name, side.ref, code)
		}
		snapshot, err := Snapshot(home, source)
		if err != nil {
			return fail("%v", err)
		}
		snapshots = append(snapshots, snapshot)
		for _, moved := range [][2]string{{source, side.name + "-src"}, {home, side.name + "-home"}} {
			if err := os.Rename(moved[0], filepath.Join(work, moved[1])); err != nil {
				return fail("%v", err)
			}
		}
	}
	lines := Differences(snapshots[0], snapshots[1])
	for _, line := range lines {
		fmt.Fprintln(deps.Stdout, line)
	}
	counts := fmt.Sprintf("%d base entries, %d head entries", len(snapshots[0]), len(snapshots[1]))
	if len(lines) > 0 {
		fmt.Fprintf(deps.Stdout, "[compare_staged_homes] DIFFERENT: %d path(s) differ (%s; %s -> %s)\n", len(lines), counts, base, head)
		return 1
	}
	fmt.Fprintf(deps.Stdout, "[compare_staged_homes] EQUAL: the installed homes match (%s; %s -> %s)\n", counts, base, head)
	return 0
}
