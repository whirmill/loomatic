package checks

// check_antigravity_runtime.py: offline and read-only.

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/whirmill/loomatic/tools/installer/internal/antigravitycfg"
	"github.com/whirmill/loomatic/tools/installer/internal/harness"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

const (
	antigravityKey  = "http:antigravity-cli"
	antigravitySync = "python3 installer/sync.py install --yes --packages antigravity --skip-dependency-install"
)

// ManagedAgy is where mise installs agy at the pin.
func ManagedAgy(home, pinned string, getenv func(string) (string, bool)) string {
	data, _ := getenv("MISE_DATA_DIR")
	if data == "" {
		base, _ := getenv("XDG_DATA_HOME")
		if base == "" {
			base = filepath.Join(home, ".local/share")
		}
		data = filepath.Join(base, "mise")
	}
	return filepath.Join(data, "installs", regexp.MustCompile(`[:/]`).ReplaceAllString(antigravityKey, "-"), pinned, "agy")
}

func resolvePath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return filepath.Clean(path)
}

// AgyProblems is why the agy on PATH is not the managed, pinned copy.
func AgyProblems(home, pinned, found, versionOutput string, getenv func(string) (string, bool)) []string {
	expected := ManagedAgy(home, pinned, getenv)
	if found == "" {
		return []string{"agy is not on PATH"}
	}
	var problems []string
	if info, err := os.Stat(expected); resolvePath(found) != resolvePath(expected) || err != nil || !info.Mode().IsRegular() {
		problems = append(problems, fmt.Sprintf("agy on PATH (%s) is not the managed copy %s", found, expected))
	}
	if match := versionRegex.FindStringSubmatch(versionOutput); match == nil || match[1] != pinned {
		problems = append(problems, fmt.Sprintf("agy --version reports %s, not the pinned %s",
			py.ReprString(truncate(strings.TrimSpace(versionOutput), 40)), pinned))
	}
	return problems
}

// HookProblems is the managed hook groups missing or different (order not checked).
func HookProblems(home string, installed *py.Object) ([]string, error) {
	managed, err := antigravitycfg.ManagedHooks(home)
	if err != nil {
		return nil, err
	}
	var problems []string
	for _, name := range managed.Keys() {
		if !installed.Has(name) {
			problems = append(problems, "hook group "+name+" is missing")
		}
	}
	for _, name := range managed.Keys() {
		if installed.Has(name) && !py.Equal(installed.Value(name), managed.Value(name)) {
			problems = append(problems, "hook group "+name+" differs from the managed one")
		}
	}
	return problems, nil
}

// SkillProblems is (problems, selected skill names, unmanaged installed skill names).
func SkillProblems(repo, home string) ([]string, []string, []string, error) {
	root := filepath.Join(home, harness.Antigravity.Skills)
	pairs, err := antigravitycfg.SourceFiles(repo, home, nil)
	if err != nil {
		return nil, nil, nil, err
	}
	var problems []string
	selected := map[string]bool{}
	for _, pair := range pairs {
		relative, err := filepath.Rel(root, pair.Target)
		if err != nil || relative == ".." || strings.HasPrefix(relative, "../") {
			continue
		}
		selected[strings.Split(relative, "/")[0]] = true
		target, _ := filepath.Rel(home, pair.Target)
		source, _ := filepath.Rel(repo, pair.Source)
		info, lerr := os.Lstat(pair.Target)
		if lerr != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			problems = append(problems, target+" is missing or symlinked")
			continue
		}
		installed, _ := os.ReadFile(pair.Target)
		expected, _ := os.ReadFile(pair.Source)
		if !bytes.Equal(installed, expected) {
			problems = append(problems, target+" differs from "+source)
		}
	}
	var names, unmanaged []string
	for name := range selected {
		names = append(names, name)
	}
	sort.Strings(names)
	entries, _ := os.ReadDir(root)
	var installed []string
	for _, entry := range entries {
		if info, err := os.Stat(filepath.Join(root, entry.Name())); err == nil && info.IsDir() {
			installed = append(installed, entry.Name())
		}
	}
	sort.Strings(installed)
	for _, name := range installed {
		if !selected[name] {
			unmanaged = append(unmanaged, name)
		}
	}
	return problems, names, unmanaged, nil
}

func noneIfEmpty(items []string) string {
	if len(items) == 0 {
		return "none"
	}
	return strings.Join(items, ", ")
}

// AntigravityRuntime is check_antigravity_runtime.py.
func AntigravityRuntime(_ []string, deps Deps) int {
	home := deps.home()
	pinned, err := misePin(deps.Root, antigravityKey)
	if err != nil {
		fmt.Fprintln(deps.Stderr, err)
		return 1
	}
	found := deps.which("agy")
	if found == "" {
		fmt.Fprintln(deps.Stderr, "agy is not on PATH; install the antigravity component's CLI first (an explicit "+
			"install, installer/mise.toml)")
		return 1
	}
	done := run([]string{found, "--version"}, append(deps.environ(), "AGY_CLI_DISABLE_AUTO_UPDATE=true"), "",
		30*time.Second)
	if done.TimedOut || done.Err != nil {
		detail := "timed out after 30 seconds"
		if done.Err != nil {
			detail = done.Err.Error()
		}
		fmt.Fprintf(deps.Stderr, "agy --version failed (%s)\n", detail)
		return 1
	}
	problems := AgyProblems(home, pinned, found, done.Stdout, deps.getenv)
	hooksPath := filepath.Join(home, antigravitycfg.Hooks)
	var installed *py.Object
	data, err := os.ReadFile(hooksPath)
	var value any
	if err == nil {
		value, err = py.Loads(string(data))
	}
	if err != nil {
		problems = append(problems, fmt.Sprintf("cannot read %s (%s)", hooksPath, py.OSErrorText(err)))
	} else if object, ok := value.(*py.Object); !ok {
		problems = append(problems, hooksPath+" is not a JSON object")
	} else {
		installed = object
		hookIssues, err := HookProblems(home, installed)
		if err != nil {
			fmt.Fprintln(deps.Stderr, err)
			return 1
		}
		problems = append(problems, hookIssues...)
	}
	skillIssues, selected, unmanaged, err := SkillProblems(deps.Root, home)
	if err != nil {
		fmt.Fprintln(deps.Stderr, err)
		return 1
	}
	problems = append(problems, skillIssues...)
	if len(problems) > 0 {
		for _, problem := range problems {
			fmt.Fprintf(deps.Stderr, "[check_antigravity_runtime] %s\n", problem)
		}
		fmt.Fprintf(deps.Stderr, "[check_antigravity_runtime] Remedy: `%s` (configuration) or install the pinned "+
			"antigravity CLI with an explicit install (docs/antigravity.md)\n", antigravitySync)
		return 1
	}
	managedHooks, _ := antigravitycfg.ManagedHooks(home)
	managed := managedHooks.Keys()
	var others, order []string
	for _, name := range installed.Keys() {
		if managedHooks.Has(name) {
			order = append(order, name)
		} else {
			others = append(others, name)
		}
	}
	note := ""
	if strings.Join(order, "\x00") != strings.Join(managed, "\x00") {
		note = ", installed order " + strings.Join(order, ", ") + " (no runtime effect)"
	}
	fmt.Fprintf(deps.Stdout, "[check_antigravity_runtime] PASS: agy %s (managed copy); hook groups %s match%s (others "+
		"kept: %s); %d selected skills synced (unmanaged: %s)\n", pinned, strings.Join(managed, ", "), note,
		noneIfEmpty(others), len(selected), noneIfEmpty(unmanaged))
	return 0
}
