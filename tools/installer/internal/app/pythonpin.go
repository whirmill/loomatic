package app

// The hooks' and launchers' CPython, pinned and installed with uv (the Python's bootstrap_app/python_pin.py, issue
// #96). The Go installer runs on no Python: where the Python checked its own interpreter in process, the Go port runs
// the same verification as a subprocess, and its fallback is the first python3 3.11+ on PATH (hconfig.BootstrapPython).

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/whirmill/loomatic/tools/installer/internal/contracts"
	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/skills"
)

// UVInstallTimeout bounds `uv python install` (a variable: the tests shorten it, as Python's patched
// UV_INSTALL_TIMEOUT_S).
var UVInstallTimeout = 600 * time.Second

const VerifyTimeout = 10 * time.Second

// RequiredModules is what the hooks and launchers import from the standard library beyond the builtins.
var RequiredModules = []string{"dataclasses", "json", "pathlib", "re", "shlex", "shutil", "signal", "sqlite3", "ssl",
	"subprocess", "tomllib", "urllib.parse"}

var pinPattern = regexp.MustCompile(`^3\.\d+$`)

// ReadPin is the repository's pin, 3.<minor>.
func ReadPin(repo string) (string, error) {
	data, err := os.ReadFile(filepath.Join(repo, hconfig.PythonPinFile))
	if err != nil {
		return "", fmt.Errorf("cannot read %s: %s", hconfig.PythonPinFile, py.OSErrorText(err))
	}
	if !utf8.Valid(data) {
		return "", fmt.Errorf("cannot read %s: 'utf-8' codec can't decode the file", hconfig.PythonPinFile)
	}
	text := string(data)
	pin := strings.TrimSpace(text)
	if len(contracts.SplitLines(text)) != 1 || !pinPattern.MatchString(pin) {
		return "", fmt.Errorf("%s must hold one `3.<minor>` line, not %s", hconfig.PythonPinFile, py.ReprString(text))
	}
	return pin, nil
}

// UnsafeSegment is the first segment of path below home (path included) that is a link or not a directory; "".
func UnsafeSegment(path, home string) string {
	relative, err := filepath.Rel(home, path)
	if err != nil || relative == "." {
		return ""
	}
	current := home
	for _, part := range strings.Split(relative, "/") {
		current = filepath.Join(current, part)
		if isLink(current) || (lexists(current) && !isDir(current)) {
			return current
		}
	}
	return ""
}

// Candidates is the pinned minor's interpreters uv installed in installDir: the minor-version directory first, then
// patch releases, newest first, each group by name.
func Candidates(installDir, pin string) ([]string, error) {
	if !isDir(installDir) {
		return nil, nil
	}
	root, err := filepath.EvalSymlinks(installDir)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(installDir)
	if err != nil {
		return nil, err
	}
	pattern := regexp.MustCompile(`^cpython-` + regexp.QuoteMeta(pin) + `(?:\.(\d+))?-.+$`)
	type found struct {
		patch int
		name  string
		path  string
	}
	var all []found
	for _, entry := range entries {
		match := pattern.FindStringSubmatch(entry.Name())
		if match == nil {
			continue
		}
		python := filepath.Join(installDir, entry.Name(), "bin", "python"+pin)
		resolved, err := filepath.EvalSymlinks(python)
		if err != nil || !IsRelativeTo(resolved, root) || !isFile(python) || !executable(python) {
			continue
		}
		patch := -1
		if match[1] != "" {
			patch, _ = strconv.Atoi(match[1])
		}
		all = append(all, found{patch, entry.Name(), python})
	}
	sort.Slice(all, func(i, j int) bool {
		left, right := all[i], all[j]
		if (left.patch != -1) != (right.patch != -1) {
			return left.patch == -1
		}
		if left.patch != right.patch {
			return left.patch > right.patch
		}
		return left.name < right.name
	})
	var out []string
	for _, item := range all {
		out = append(out, item.path)
	}
	return out, nil
}

// PythonProblem is why python cannot be the hooks' interpreter; "" when it can. Run isolated (-I -B).
func PythonProblem(python, pin, cwd string) string {
	nonceBytes := make([]byte, 8)
	_, _ = rand.Read(nonceBytes)
	nonce := hex.EncodeToString(nonceBytes)
	code := "import sys\nimport " + strings.Join(RequiredModules, ", ") + "\nprint(" + py.ReprString(nonce) +
		", sys.implementation.name, '%d.%d' % tuple(sys.version_info[:2]))\n"
	ctx, cancel := context.WithTimeout(context.Background(), VerifyTimeout)
	defer cancel()
	command := exec.CommandContext(ctx, python, "-I", "-B", "-c", code)
	command.Dir = cwd
	var stdout, stderr strings.Builder
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return fmt.Sprintf("%s did not answer within %ds", python, int(VerifyTimeout.Seconds()))
	}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		var pathError *os.PathError
		detail := err.Error()
		if errors.As(err, &pathError) {
			detail = osErrorDetail(pathError)
		}
		return fmt.Sprintf("%s does not run (%s)", python, detail)
	}
	if exit != nil {
		lines := contracts.SplitLines(strings.TrimSpace(stderr.String()))
		last := "no output"
		if len(lines) > 0 {
			last = lines[len(lines)-1]
		}
		return fmt.Sprintf("%s exits %d (%s)", python, exit.ExitCode(), last)
	}
	match := regexp.MustCompile(`^` + nonce + ` (\S+) (\d+)\.(\d+)\n$`).FindStringSubmatch(stdout.String())
	if match == nil {
		return python + " did not answer as a Python interpreter (unexpected output)"
	}
	if match[1] != "cpython" {
		return fmt.Sprintf("%s is %s, not CPython", python, match[1])
	}
	major, _ := strconv.Atoi(match[2])
	minor, _ := strconv.Atoi(match[3])
	if pin != "" && fmt.Sprintf("%d.%d", major, minor) != pin {
		return fmt.Sprintf("%s is Python %d.%d, not the pinned %s", python, major, minor, pin)
	}
	if major < hconfig.MinPython[0] || (major == hconfig.MinPython[0] && minor < hconfig.MinPython[1]) {
		return fmt.Sprintf("%s is Python %d.%d, older than %d.%d", python, major, minor, hconfig.MinPython[0],
			hconfig.MinPython[1])
	}
	return ""
}

// CreatedBy is the topmost directory of path (itself included) that does not exist yet below home; "".
func CreatedBy(path, home string) string {
	relative, err := filepath.Rel(home, path)
	if err != nil || relative == "." || strings.HasPrefix(relative, "..") {
		return ""
	}
	current := home
	for _, part := range strings.Split(relative, "/") {
		current = filepath.Join(current, part)
		if !lexists(current) {
			return current
		}
	}
	return ""
}

func removePath(path string) {
	if isDir(path) && !isLink(path) {
		_ = os.RemoveAll(path)
	} else {
		_ = os.Remove(path)
	}
}

// UVEnvironment is this environment without any UV_* variable.
func (a *App) UVEnvironment() []string {
	var out []string
	for _, entry := range a.env() {
		if !strings.HasPrefix(entry, "UV_") {
			out = append(out, entry)
		}
	}
	return out
}

// UVExecutable is the bootstrap-managed ~/.local/bin/uv, else the first uv on PATH's absolute entries; "".
func (a *App) UVExecutable() string {
	managed := filepath.Join(a.Home, ".local/bin/uv")
	env := py.NewObject()
	if a.IsOwnHome() {
		for _, entry := range a.env() {
			if name, value, ok := cut(entry); ok {
				env.Set(name, value)
			}
		}
	}
	if isLink(managed) && LiesUnder(managed, a.MiseInstalls(env)) && isFile(managed) && executable(managed) {
		return managed
	}
	for _, entry := range filepath.SplitList(a.Getenv("PATH")) {
		if entry == "" || !filepath.IsAbs(entry) {
			continue
		}
		candidate := filepath.Join(entry, "uv")
		if isFile(candidate) && executable(candidate) {
			return candidate
		}
	}
	return ""
}

// HooksPythonFallback is the interpreter the link keeps without the pin: its current target while that is usable and
// was not just rejected, else the fallback interpreter.
func (a *App) HooksPythonFallback(rejected []string) string {
	link := filepath.Join(a.Home, hconfig.HookPython)
	if current, err := os.Readlink(link); err == nil {
		refused := map[string]bool{}
		for _, path := range rejected {
			refused[path] = true
			refused[realpath(path)] = true
		}
		if filepath.IsAbs(current) && !refused[current] && !refused[realpath(current)] && !a.PinPathRefused(current) &&
			isFile(current) && executable(current) && PythonProblem(current, "", a.Home) == "" {
			return current
		}
	}
	return hconfig.BootstrapPython(a.Getenv("PATH"))
}

// PinPathRefused reports a target spelled under ~/PINNED_PYTHON_DIR that may not be kept or run.
func (a *App) PinPathRefused(target string) bool {
	text := target
	if strings.HasPrefix(text, "//") {
		text = "/" + strings.TrimLeft(text, "/")
	}
	var prefixes []string
	current := ""
	anchor := strings.HasPrefix(text, "/")
	if anchor {
		current = "/"
	}
	for _, part := range strings.Split(text, "/") {
		if part == "" {
			continue
		}
		if current == "" {
			current = filepath.Clean(part)
		} else {
			current = filepath.Clean(filepath.Join(current, part))
		}
		prefixes = append(prefixes, current)
	}
	homes := []string{a.Home}
	resolvedHome, err := filepath.EvalSymlinks(a.Home)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		resolvedHome = skills.Resolve(a.Home) // resolved as far as it exists, as Path.resolve()
	case err != nil:
		return true // a loop, a permission error: Path.resolve() raising refuses (fail closed)
	}
	if resolvedHome != a.Home {
		homes = append(homes, resolvedHome)
	}
	var touched []string
	for _, home := range homes {
		directory := filepath.Join(home, hconfig.PinnedPythonDir)
		for _, prefix := range prefixes {
			if IsRelativeTo(prefix, directory) {
				touched = append(touched, home)
				break
			}
		}
	}
	if len(touched) == 0 {
		return false
	}
	for _, home := range touched {
		if UnsafeSegment(filepath.Join(home, hconfig.PinnedPythonDir), home) != "" {
			return true
		}
	}
	resolved, err := filepath.EvalSymlinks(text)
	if err != nil {
		return true
	}
	for _, home := range touched {
		directory, err := filepath.EvalSymlinks(filepath.Join(home, hconfig.PinnedPythonDir))
		if err != nil || !IsRelativeTo(resolved, directory) {
			return true
		}
	}
	return false
}

// HooksPythonTarget is the interpreter this install records at ~/HOOK_PYTHON: the pinned CPython, installed with uv
// when not there yet and verified; else, after one WARNING (or one line), the fallback.
func (a *App) HooksPythonTarget() string {
	installDir := filepath.Join(a.Home, hconfig.PinnedPythonDir)
	where := "~/" + hconfig.PinnedPythonDir
	pin, err := ReadPin(a.RepoRoot)
	if err != nil {
		return a.PinFallback(fmt.Sprintf("the repository has no usable Python pin (%v)", err), true, nil)
	}
	if unsafe := UnsafeSegment(installDir, a.Home); unsafe != "" {
		return a.PinFallback(unsafe+" is a link or not a directory, so "+where+" is neither used nor installed into",
			true, nil)
	}
	found, err := Candidates(installDir, pin)
	if err != nil {
		return a.PinFallback(fmt.Sprintf("cannot read %s (%s)", where, osErrorDetail(err)), true, nil)
	}
	var rejected []string
	for _, python := range found {
		if PythonProblem(python, pin, a.Home) == "" {
			if a.Runner.DryRun {
				a.Runner.Logf("[dry-run] CPython %s (%s) is installed in %s: %s", pin, hconfig.PythonPinFile, where,
					python)
			}
			return python
		}
		rejected = append(rejected, python)
	}
	if a.SkipDependencyInstall {
		how := "an explicit install puts it there: " + ExplicitInstall
		if a.Profile != nil && !a.Profile.PackageSteps {
			how = "the " + a.Profile.Name + " profile installs none"
		}
		prefix := ""
		if a.Runner.DryRun {
			prefix = "[dry-run] "
		}
		return a.PinFallback(fmt.Sprintf("%s%s CPython %s (%s) is not in %s and is not installed; %s", prefix,
			ConfigurationOnly, pin, hconfig.PythonPinFile, where, how), false, rejected)
	}
	uv := a.UVExecutable()
	program := uv
	if program == "" {
		program = "uv"
	}
	command := []string{program, "python", "install", pin, "--install-dir", installDir, "--no-bin", "--no-config",
		"--no-cache"}
	if len(rejected) > 0 {
		command = append(command, "--reinstall")
	}
	if a.Runner.DryRun {
		a.Runner.Logf("[dry-run] Would install CPython %s (%s) with uv into %s for the hooks and launchers: %s", pin,
			hconfig.PythonPinFile, where, strings.Join(command, " "))
		return a.HooksPythonFallback(rejected)
	}
	if strings.ToLower(strings.TrimSpace(a.Getenv("UV_PYTHON_DOWNLOADS"))) == "never" {
		return a.PinFallback(fmt.Sprintf("CPython %s is not in %s and uv may not download it (UV_PYTHON_DOWNLOADS=never)",
			pin, where), false, rejected)
	}
	if uv == "" {
		return a.PinFallback(fmt.Sprintf("no uv in ~/.local/bin (bootstrap-managed) or on PATH to install CPython %s "+
			"into %s", pin, where), true, rejected)
	}
	created := CreatedBy(installDir, a.Home)
	before := map[string]bool{}
	if created == "" {
		entries, err := os.ReadDir(installDir)
		if err != nil {
			return a.PinFallback(fmt.Sprintf("cannot read %s (%s)", where, osErrorDetail(err)), true, rejected)
		}
		for _, entry := range entries {
			before[entry.Name()] = true
		}
	}
	a.Runner.Logf("Installing CPython %s (%s) with uv into %s for the hooks and launchers", pin,
		hconfig.PythonPinFile, where)
	a.Runner.Log("$ " + strings.Join(command, " "))
	problem, verified := "", ""
	func() {
		defer func() {
			if verified == "" {
				a.RemovePinLeftovers(installDir, created, before)
			}
		}()
		ctx, cancel := context.WithTimeout(a.ctx, UVInstallTimeout)
		defer cancel()
		process := exec.CommandContext(ctx, command[0], command[1:]...)
		process.Dir = a.Home
		process.Env = a.UVEnvironment()
		var stderr strings.Builder
		process.Stderr = &stderr
		err := process.Run()
		var exit *exec.ExitError
		switch {
		case ctx.Err() == context.DeadlineExceeded:
			problem = fmt.Sprintf("uv did not finish within %ds", int(UVInstallTimeout.Seconds()))
		case errors.As(err, &exit):
			var lines []string
			for _, line := range contracts.SplitLines(strings.TrimSpace(stderr.String())) {
				if strings.TrimSpace(line) != "" {
					lines = append(lines, line)
				}
			}
			last := "no output"
			if len(lines) > 0 {
				last = strings.TrimSpace(lines[len(lines)-1])
			}
			problem = fmt.Sprintf("uv exits %d: %s", exit.ExitCode(), last)
		case err != nil:
			problem = fmt.Sprintf("uv does not run (%s)", osErrorDetail(err))
		}
		if problem != "" {
			return
		}
		if unsafe := UnsafeSegment(installDir, a.Home); unsafe != "" {
			problem = unsafe + " is a link or not a directory"
			return
		}
		found, err := Candidates(installDir, pin)
		if err != nil {
			problem = fmt.Sprintf("cannot read %s (%s)", where, osErrorDetail(err))
			return
		}
		for _, python := range found {
			problem = PythonProblem(python, pin, a.Home)
			if problem == "" {
				verified = python
				return
			}
			rejected = append(rejected, python)
		}
		if len(found) == 0 && problem == "" {
			problem = fmt.Sprintf("uv installed no python%s under %s", pin, where)
		}
	}()
	if verified != "" {
		return verified
	}
	return a.PinFallback(fmt.Sprintf("no verified CPython %s in %s (%s)", pin, where, problem), true, rejected)
}

// RemovePinLeftovers undoes a uv run that did not end with a verified interpreter, never through a link.
func (a *App) RemovePinLeftovers(installDir, created string, before map[string]bool) {
	if UnsafeSegment(installDir, a.Home) != "" {
		return
	}
	if created != "" {
		removePath(installDir)
		for current := filepath.Dir(installDir); current != a.Home && IsRelativeTo(current, created); current =
			filepath.Dir(current) {
			if UnsafeSegment(current, a.Home) != "" {
				return
			}
			if err := os.Remove(current); err != nil && !errors.Is(err, os.ErrNotExist) {
				return
			}
		}
		return
	}
	entries, err := os.ReadDir(installDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !before[entry.Name()] {
			removePath(filepath.Join(installDir, entry.Name()))
		}
	}
}

// PinFallback logs why the pin is not used and returns HooksPythonFallback.
func (a *App) PinFallback(reason string, warn bool, rejected []string) string {
	target := a.HooksPythonFallback(rejected)
	prefix := ""
	if warn {
		prefix = "WARNING: "
	}
	shown := target
	if shown == "" {
		shown = "(unknown)"
	}
	a.Runner.Logf("%s%s; the hooks and launchers run on %s", prefix, reason, shown)
	return target
}
