// Package hconfig holds the helpers shared by the harness installers (Claude Code, Antigravity, Engram, Worktrunk,
// orchestration, Pi): the Python's harness_config.py. A planned file write and the filter keeping the pending ones,
// the JSON object reader, writer and hook-group merge, the one JSON hook-file step, the contract and skills a harness
// installs as exact files, the interpreter every managed hook runs on (HookPython), the earlier forms of a managed
// hook's cleanup (DropHookMatching) and safe target checks.
package hconfig

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/whirmill/loomatic/tools/installer/internal/contracts"
	"github.com/whirmill/loomatic/tools/installer/internal/harness"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/skills"
)

const (
	// Loomux is the loomux binary (mux component, tools/loomux/cmd/loomux): its entries run the lane session hook
	// (`--as=lane-session`) and the root notifier (`--as=loomux-notify`). The lane session hook records a Codex or agy
	// lane's own session, for `lane start --resume` by hand; its hook commands return at once outside a lane or when
	// it is not installed. Until the binary is built (a home of the Python era without the pinned Go), the same
	// command runs the former Python hook (LaneSession) when that file is there, else nothing: never a missing file.
	Loomux      = ".local/bin/loomux"
	LaneSession = ".local/lib/mux/lane_session.py"
	// AgyPass is Antigravity's neutral PreToolUse answer: `ask` hands the call to the normal permission flow.
	AgyPass = `{"decision":"ask"}`
	// LaneSet is the one lane marker every managed hook command tests (shell): non-empty inside a lane.
	LaneSet = "${LOOMATIC_LANE:-}"
	// HookPython is the Python every managed hook command and extension runs on: a link each install points at a
	// verified interpreter (the pinned CPython, else a Python 3.11+ found by the installer).
	HookPython = ".local/lib/loomatic/python3"
	// PythonPinFile is the repository's one pin (`3.<minor>`), PinnedPythonDir where each install puts it.
	PythonPinFile   = ".python-version"
	PinnedPythonDir = ".local/share/loomatic/python"
	// MaxShebang: Linux before 5.1 reads only the first 128 bytes of a script for its #! line.
	MaxShebang = 127
	// Notifier is the former Python root notifier (mux component, docs/notify.md), run until the loomux binary is
	// built; NotifyConfig the gate on notify.toml: the loomux one, else for one release the former ~/.config/mux one.
	Notifier     = ".local/lib/mux/mux_notify.py"
	NotifyOn     = `^[[:space:]]*enabled[[:space:]]*=[[:space:]]*true`
	NotifyConfig = `{ c="${XDG_CONFIG_HOME:-$HOME/.config}/loomux/notify.toml"; [ -f "$c" ] || ` +
		`c="${XDG_CONFIG_HOME:-$HOME/.config}/mux/notify.toml"; grep -qE '` + NotifyOn + `' "$c"; }`
)

// MinPython is the oldest Python the hooks run on (tomllib).
var MinPython = [2]int{3, 11}

// EnvPythonShebang is the first line of a repository launcher that runs on python3 from PATH.
var EnvPythonShebang = []byte("#!/usr/bin/env python3\n")

// Write is a planned file write.
type Write struct {
	Path    string
	Content []byte
	Mode    os.FileMode
}

// LauncherShebang is the first line (with its newline) an installed Python launcher gets: #!<home>/HookPython; nil
// when that path cannot be one (a relative home, a whitespace or control byte in it, or longer than MaxShebang).
func LauncherShebang(home string) []byte {
	if !filepath.IsAbs(home) {
		return nil
	}
	line := []byte("#!" + filepath.Join(home, HookPython))
	if len(line) > MaxShebang {
		return nil
	}
	for _, b := range line {
		if b <= 0x20 || b == 0x7f {
			return nil
		}
	}
	return append(line, '\n')
}

// InstalledLauncher is a launcher's bytes as installed into <home>/.local/bin: LauncherShebang for
// EnvPythonShebang; any other file as it is.
func InstalledLauncher(content []byte, home string) []byte {
	shebang := LauncherShebang(home)
	if shebang == nil || !bytes.HasPrefix(content, EnvPythonShebang) {
		return content
	}
	return append(shebang, content[len(EnvPythonShebang):]...)
}

// HookPythonMissing is the one line a hook prints when the recorded interpreter is unusable.
func HookPythonMissing(home string) string {
	version := fmt.Sprintf("%d.%d+", MinPython[0], MinPython[1])
	link := filepath.Join(home, HookPython)
	return fmt.Sprintf("Loomatic: no Python %s recorded at %s (the interpreter of the managed hooks): rerun "+
		"python3 installer/sync.py install --yes --skip-dependency-install from the Loomatic checkout with "+
		"Python %s to record it, or restore the link alone: mkdir -p %s && ln -sfn "+
		"<absolute path of a Python %s> %s", version, link, version, filepath.Dir(link), version, link)
}

// LookPath is shutil.which over a PATH value.
func LookPath(name, path string) string {
	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			dir = "."
		}
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate
		}
	}
	return ""
}

// BootstrapPython is the interpreter the hooks run on when no pinned one was verified (the Python's own
// interpreter there; the Go installer has none): the first python3 in an absolute directory of pathEnv (the run's
// PATH; empty and relative entries are skipped, as UVExecutable's), when it is Python 3.11+, else "". A deliberate
// difference of the Go port: the Python recorded itself.
var BootstrapPython = func(pathEnv string) string {
	for _, dir := range filepath.SplitList(pathEnv) {
		if dir == "" || !filepath.IsAbs(dir) {
			continue
		}
		candidate := filepath.Join(dir, "python3")
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			if !PythonAtLeast(candidate, MinPython) {
				return ""
			}
			return candidate
		}
	}
	return ""
}

// PythonAtLeast reports python runs and is at least version.
func PythonAtLeast(python string, version [2]int) bool {
	output, err := exec.Command(python, "-I", "-c", "import sys; print(*sys.version_info[:2])").Output()
	if err != nil {
		return false
	}
	fields := strings.Fields(string(output))
	if len(fields) != 2 {
		return false
	}
	major, err1 := strconv.Atoi(fields[0])
	minor, err2 := strconv.Atoi(fields[1])
	return err1 == nil && err2 == nil && (major > version[0] || (major == version[0] && minor >= version[1]))
}

func isLink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

func lexists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// parts is the components of path below home.
func parts(path, home string) []string {
	relative, err := filepath.Rel(home, path)
	if err != nil || relative == "." {
		return nil
	}
	return strings.Split(relative, string(filepath.Separator))
}

// HookPythonProblem is why RecordHookPython(home, python) would refuse, read-only (the install's preflight); ""
// when it would succeed.
func HookPythonProblem(home, python string) string {
	target := python
	if target == "" {
		target = BootstrapPython(os.Getenv("PATH")) // these take no environment: this process's
		if target == "" {
			return fmt.Sprintf("Python %d.%d+ is required to record the hooks' interpreter", MinPython[0], MinPython[1])
		}
	}
	info, err := os.Stat(target)
	if !filepath.IsAbs(target) || err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		return fmt.Sprintf("Cannot record the hooks' interpreter: %s is not an absolute executable file", target)
	}
	return HookLinkProblem(home)
}

// HookLinkProblem is HookPythonProblem's checks of the link's place in the home (a linked or non-directory parent, a
// file or directory at the link); "" when it can be written.
func HookLinkProblem(home string) string {
	link := filepath.Join(home, HookPython)
	current := home
	for _, part := range parts(filepath.Dir(link), home) {
		current = filepath.Join(current, part)
		if isLink(current) || (exists(current) && !isDir(current)) {
			return "Hook Python parent must be a real directory; reconcile manually: " + current
		}
	}
	if lexists(link) && !isLink(link) {
		return "Hook Python path is not a link (a file or directory); reconcile manually: " + link
	}
	return ""
}

// PythonVersion is python's version (sys.version's first word), "" when it does not run.
func PythonVersion(python string) string {
	if python == "" {
		return ""
	}
	output, err := exec.Command(python, "-I", "-c", "import sys; print(sys.version.split()[0])").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(output))
}

// RecordHookPython points <home>/HookPython at python (default BootstrapPython), atomically (a staged link renamed
// over it); true when the link changed. It refuses what HookPythonProblem names, before writing.
func RecordHookPython(home, python string) (bool, error) {
	if problem := HookPythonProblem(home, python); problem != "" {
		return false, errors.New(problem)
	}
	target := python
	if target == "" {
		target = BootstrapPython(os.Getenv("PATH")) // these take no environment: this process's
	}
	link := filepath.Join(home, HookPython)
	if current, err := os.Readlink(link); err == nil && current == target {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(link), 0o777); err != nil {
		return false, err
	}
	staged := filepath.Join(filepath.Dir(link), fmt.Sprintf(".%s.%d", filepath.Base(link), os.Getpid()))
	_ = os.Remove(staged)
	if err := os.Symlink(target, staged); err != nil {
		return false, err
	}
	return true, os.Rename(staged, link)
}

// HookPythonRefusal is the shell answer of a hook without its interpreter: HookPythonMissing on stderr, exit 2.
func HookPythonRefusal(home string) string {
	return "printf '%s\\n' '" + HookPythonMissing(home) + "' >&2; exit 2"
}

// HookPythonUsable is the shell test that <home>/HookPython is an executable file.
func HookPythonUsable(home string) string {
	link := filepath.Join(home, HookPython)
	return "[ -f '" + link + "' ] && [ -x '" + link + "' ]"
}

// HookPythonCheck is shell: when <home>/HookPython is not usable, run onMissing.
func HookPythonCheck(home, onMissing string) string {
	return HookPythonUsable(home) + " || { " + onMissing + "; }"
}

// LaneSessionCommand is the lane session hook's command (codex: SessionStart, agy: PreInvocation).
func LaneSessionCommand(home, kind string) (string, error) {
	paths, err := quotedPaths(home, Loomux, LaneSession, HookPython)
	if err != nil {
		return "", err
	}
	loomux, former, python := paths[0], paths[1], paths[2]
	goHook := executable(loomux)
	pyHook := "[ -f '" + former + "' ] && " + HookPythonUsable(home)
	lane := `[ -n "` + LaneSet + `" ]`
	if kind == "agy" {
		return "if " + lane + " && " + goHook + "; then '" + loomux + "' --as=lane-session agy 2>/dev/null || " +
			"printf '%s\\n' '{}'; elif " + lane + " && " + pyHook + "; then '" + python + "' '" + former + "' agy " +
			"2>/dev/null || printf '%s\\n' '{}'; else printf '%s\\n' '{}'; fi", nil
	}
	return lane + " || exit 0; if " + goHook + "; then '" + loomux + "' --as=lane-session " + kind + "; elif " +
		pyHook + "; then '" + python + "' '" + former + "' " + kind + "; fi >/dev/null 2>&1; exit 0", nil
}

// executable is the shell test that path (single-quoted) is an executable file.
func executable(path string) string { return "[ -f '" + path + "' ] && [ -x '" + path + "' ]" }

// quotedPaths is the absolute paths under home a hook command single-quotes; an error when one cannot be quoted.
func quotedPaths(home string, relative ...string) ([]string, error) {
	var out []string
	for _, item := range relative {
		path := filepath.Join(home, item)
		if strings.Contains(path, "'") {
			return nil, errors.New("Home path cannot be quoted safely for the hook command")
		}
		out = append(out, path)
	}
	return out, nil
}

// Hooks is managed hook groups: event -> one matcher group (an *Object with hooks), in order.
type Hooks = *py.Object

func hook(command string) *py.Object {
	return py.NewObject("type", "command", "command", command, "timeout", int64(10))
}

// LaneSessionHooks is Codex's lane session group: SessionStart, no matcher.
func LaneSessionHooks(home string) (Hooks, error) {
	command, err := LaneSessionCommand(home, "codex")
	if err != nil {
		return nil, err
	}
	return py.NewObject("SessionStart", py.NewObject("hooks", []any{hook(command)})), nil
}

// NotifyGate is the shell test a notify hook passes before it runs the notifier: a root session, the notifier
// installed (the loomux binary, or the former Python one), on.
func NotifyGate(loomux, former string) string {
	return `[ -z "` + LaneSet + `" ] && { ` + executable(loomux) + ` || [ -f '` + former + `' ]; } && ` + NotifyConfig +
		" 2>/dev/null"
}

// NotifyCommand is the root notifier's hook command for one harness: the loomux binary's notifier, else the former
// Python one on the recorded interpreter, else nothing.
func NotifyCommand(home, kind string) (string, error) {
	paths, err := quotedPaths(home, Loomux, Notifier, HookPython)
	if err != nil {
		return "", err
	}
	loomux, former, python := paths[0], paths[1], paths[2]
	run := "if " + executable(loomux) + "; then '" + loomux + "' --as=loomux-notify hook " + kind + "; elif " +
		HookPythonUsable(home) + "; then '" + python + "' '" + former + "' hook " + kind + "; fi >/dev/null 2>&1"
	if kind == "agy" {
		return "if " + NotifyGate(loomux, former) + "; then " + run + "; fi; printf '%s\\n' '" + AgyPass + "'", nil
	}
	return NotifyGate(loomux, former) + " || exit 0; " + run + "; exit 0", nil
}

// NotifyHooks is Claude Code's root notifier groups: PreToolUse on AskUserQuestion and Notification on
// permission_prompt, each a group of its own.
func NotifyHooks(home string) (Hooks, error) {
	command, err := NotifyCommand(home, "claude")
	if err != nil {
		return nil, err
	}
	return py.NewObject(
		"PreToolUse", py.NewObject("matcher", "^AskUserQuestion$", "hooks", []any{hook(command)}),
		"Notification", py.NewObject("matcher", "permission_prompt", "hooks", []any{hook(command)})), nil
}

// SafeTarget refuses symlinks on the way to path; allowedLink ("" for none) admits links resolving inside it.
func SafeTarget(path, home, label, allowedLink string) error {
	if label == "" {
		label = "Claude"
	}
	current := home
	for _, part := range parts(path, home) {
		current = filepath.Join(current, part)
		if isLink(current) {
			if allowedLink != "" && skills.IsRelativeTo(skills.Resolve(current), allowedLink) {
				return nil // a repository-backed legacy link: materialized by its component first
			}
			return fmt.Errorf("Preserving symlinked %s path; reconcile manually: %s", label, current)
		}
		if current != filepath.Clean(path) && exists(current) && !isDir(current) {
			return fmt.Errorf("%s parent must be a directory: %s", label, current)
		}
	}
	if info, err := os.Stat(path); err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("%s managed target must be a regular file: %s", label, path)
	}
	return nil
}

// ReadJSON is a JSON object file ({} when absent). Errors name label and the path, never the contents.
func ReadJSON(path, label, shape string) (*py.Object, error) {
	if shape == "" {
		shape = "a JSON object"
	}
	if !exists(path) {
		return py.NewObject(), nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var value any
	if !utf8.Valid(data) {
		err = errors.New("invalid UTF-8")
	} else {
		value, err = py.Loads(strings.ReplaceAll(strings.ReplaceAll(string(data), "\r\n", "\n"), "\r", "\n"))
	}
	if err != nil {
		return nil, fmt.Errorf("Invalid %s JSON; contents suppressed: %s", label, path)
	}
	object, ok := py.AsDict(value)
	if !ok {
		return nil, fmt.Errorf("%s must be %s", label, shape)
	}
	return object, nil
}

// ReadSettings is a Claude Code settings.json as an object ({} when absent).
func ReadSettings(path string) (*py.Object, error) {
	return ReadJSON(path, "Claude settings", "an object")
}

// DumpJSON is json.dumps(value, indent=2) + "\n".
func DumpJSON(value any) []byte { return []byte(py.MustDumps(value, py.DumpOptions{Indent: 2}) + "\n") }

// JSONWrite plans a JSON file's write: its bytes as they are when the value already matches (current == merged).
func JSONWrite(path string, current, merged *py.Object, mode os.FileMode) (Write, error) {
	if exists(path) && py.Equal(current, merged) {
		data, err := os.ReadFile(path)
		return Write{path, data, mode}, err
	}
	return Write{path, DumpJSON(merged), mode}, nil
}

// Pending is the planned writes whose target is missing, holds other bytes or has another mode.
func Pending(desired []Write) []Write {
	var out []Write
	for _, item := range desired {
		info, err := os.Stat(item.Path)
		if err != nil {
			out = append(out, item)
			continue
		}
		data, err := os.ReadFile(item.Path)
		if err != nil || !bytes.Equal(data, item.Content) || info.Mode().Perm() != item.Mode.Perm() {
			out = append(out, item)
		}
	}
	return out
}

// quotedPath is a single-quoted absolute path in a hook command, as every sync quoted the paths it wrote.
var quotedPath = regexp.MustCompile(`'(/[^'\s]*)'`)

// ScriptMention is how any command running path names it, however it spells the home: its last two parts.
func ScriptMention(path string) string {
	items := strings.Split(filepath.Clean(path), "/")
	if len(items) > 2 {
		items = items[len(items)-2:]
	}
	return strings.Join(items, "/")
}

// HookInvocation is whether command runs one of scripts: "managed", "edited" (it names one otherwise), or "" (it
// names none). The only interpreter a managed invocation names is home's own link (HookPython).
func HookInvocation(command string, scripts []string, home string) string {
	var named []string
	for _, path := range scripts {
		if strings.Contains(command, ScriptMention(path)) {
			named = append(named, path)
		}
	}
	if len(named) == 0 {
		return ""
	}
	allowed := map[string]bool{filepath.Join(home, HookPython): true}
	for _, path := range named {
		allowed[path] = true
	}
	quoted := quotedPath.FindAllStringSubmatch(command, -1)
	any, all := false, true
	for _, match := range quoted {
		if slices.Contains(named, match[1]) {
			any = true
		}
		if !allowed[match[1]] {
			all = false
		}
	}
	if any && all {
		return "managed"
	}
	return "edited"
}

// ManagedCommands is the commands of managed hook groups: DropHookMatching's keep.
func ManagedCommands(managed ...Hooks) map[string]bool {
	out := map[string]bool{}
	for _, groups := range managed {
		for _, event := range groups.Keys() {
			for _, item := range py.Iter(py.Get(groups.Value(event), "hooks")) {
				out[py.Text(py.Get(item, "command"))] = true
			}
		}
	}
	return out
}

// Warnings receives DropHookMatching's default reports ("warning: <text>"; nil: stderr).
var Warnings io.Writer

// ReportEditedHook is DropHookMatching's default report: one line on stderr.
func ReportEditedHook(text string) {
	out := Warnings
	if out == nil {
		out = os.Stderr
	}
	fmt.Fprintf(out, "warning: %s\n", text)
}

// DropHookMatching is settings (a hooks object: event -> matcher groups) without the managed invocations of scripts
// (absolute paths in home), every generation a sync wrote, except a command in keep. A hook that names a script
// otherwise is the user's edit: kept, and reported (label, the event and the script's name; never the command).
func DropHookMatching(settings any, scripts []string, home string, keep map[string]bool, label string,
	report func(string)) any {
	object, ok := py.AsDict(settings)
	if !ok {
		return settings
	}
	if label == "" {
		label = "hooks"
	}
	if report == nil {
		report = ReportEditedHook
	}
	result := py.DeepCopy(object).(*py.Object)
	for _, event := range result.Keys() {
		groups, ok := result.Value(event).([]any)
		if !ok {
			continue
		}
		var left []any
		for _, group := range groups {
			groupObject, isObject := py.AsDict(group)
			var hooks []any
			isList := false
			if isObject {
				hooks, isList = groupObject.Value("hooks").([]any)
			}
			if !isList {
				left = append(left, group)
				continue
			}
			var survivors []any
			for _, item := range hooks {
				command, isText := py.Get(asDictOrNil(item), "command").(string)
				verdict := ""
				if isText {
					verdict = HookInvocation(command, scripts, home)
				}
				if verdict == "managed" && !keep[command] {
					continue
				}
				if verdict == "edited" && !keep[command] {
					var names []string
					for _, path := range scripts {
						if strings.Contains(command, ScriptMention(path)) {
							names = append(names, filepath.Base(path))
						}
					}
					report(fmt.Sprintf("%s.%s runs %s in a form no sync wrote; left as it is: review it", label, event,
						strings.Join(names, ", ")))
				}
				survivors = append(survivors, item)
			}
			if len(survivors) == len(hooks) {
				left = append(left, group)
			} else if len(survivors) > 0 {
				left = append(left, groupObject.Copy().Set("hooks", survivors))
			}
		}
		if len(left) > 0 {
			result.Set(event, left)
		} else {
			result.Delete(event)
		}
	}
	return result
}

func asDictOrNil(value any) any {
	if object, ok := py.AsDict(value); ok {
		return object
	}
	return nil
}

// MergeHooks adds or updates only groups running the managed command; it keeps the rest.
func MergeHooks(current any, managed Hooks, label string) (*py.Object, error) {
	if current == nil {
		current = py.NewObject()
	}
	object, ok := py.AsDict(current)
	if !ok {
		return nil, fmt.Errorf("%s hooks must be an object", label)
	}
	result := py.DeepCopy(object).(*py.Object)
	for _, event := range managed.Keys() {
		group := managed.Value(event).(*py.Object)
		value := result.SetDefault(event, []any{})
		groups, isList := value.([]any)
		allObjects := isList
		for _, item := range groups {
			if _, ok := py.AsDict(item); !ok {
				allObjects = false
			}
		}
		if !allObjects {
			return nil, fmt.Errorf("%s hooks.%s must be an array of objects", label, event)
		}
		command := py.Get(py.Get(group, "hooks").([]any)[0], "command")
		var owned []int
		for index, item := range groups {
			hooks, ok := py.Get(item, "hooks").([]any)
			if !ok {
				continue
			}
			for _, entry := range hooks {
				if entryObject, ok := py.AsDict(entry); ok && py.Equal(entryObject.Value("command"), command) {
					owned = append(owned, index)
					break
				}
			}
		}
		if len(owned) > 0 {
			groups[owned[0]] = py.DeepCopy(group)
			for index := len(owned) - 1; index >= 1; index-- {
				groups = slices.Delete(groups, owned[index], owned[index]+1)
			}
		} else {
			groups = append(groups, py.DeepCopy(group))
		}
		result.Set(event, groups)
	}
	return result, nil
}

// hookFileLabels is a JSON hook file's labels by the harness whose hooks it holds: its reader's label and shape, and
// what DropHookMatching's report adds to ~/<file>.
var hookFileLabels = map[string][3]string{
	"Claude": {"Claude settings", "an object", " hooks"},
	"Codex":  {"Codex hooks.json", "a JSON object", ""},
}

// HookFileLabels is kind's hookFileLabels: its reader's label and shape, and what the report adds.
func HookFileLabels(kind string) [3]string { return hookFileLabels[kind] }

// WithHooks is settings with the managed hook groups merged into its hooks object (MergeHooks, kind naming it in an
// error), after dropping every earlier sync's form of scripts but the current one; every other key stays in place.
func WithHooks(settings *py.Object, managed Hooks, kind, home string, scripts []string, label string) (*py.Object, error) {
	hooks := settings.Value("hooks")
	if len(scripts) > 0 {
		hooks = DropHookMatching(hooks, scripts, home, ManagedCommands(managed), label, nil)
	}
	merged, err := MergeHooks(hooks, managed, kind)
	if err != nil {
		return nil, err
	}
	return settings.Copy().Set("hooks", merged), nil
}

// HookFileWrite is the one JSON hook-file step of the hook-registering components: read home/relative (the kind
// harness's JSON hook file, {} when absent), merge the managed groups and plan its write, mode 0600, keeping its
// bytes when nothing changes. The caller checks the target first (SafeTarget).
func HookFileWrite(home, relative string, managed Hooks, kind string, scripts []string) (Write, error) {
	labels := hookFileLabels[kind]
	path := filepath.Join(home, relative)
	current, err := ReadJSON(path, labels[0], labels[1])
	if err != nil {
		return Write{}, err
	}
	merged, err := WithHooks(current, managed, kind, home, scripts, "~/"+relative+labels[2])
	if err != nil {
		return Write{}, err
	}
	return JSONWrite(path, current, merged, 0o600)
}

// Pair is a source file and its target.
type Pair struct{ Source, Target string }

// Extra is an extra skill: its repository source (its SKILL.md) and name.
type Extra struct{ Source, Name string }

// HarnessFiles is (source, target) of the files a harness installs as exact copies: its root contract, the shared
// skills of the selection (optional: the enabled optional skills; nil: the ones this home has installed) under its
// skills root, and extra skills. A target named twice is refused.
func HarnessFiles(repo, home string, h harness.Harness, optional *skills.Optional, extra []Extra) ([]Pair, error) {
	if h.Skills == "" {
		return nil, fmt.Errorf("%s installs no exact skill copies", h.Label)
	}
	pairs := []Pair{{filepath.Join(repo, h.Contract), filepath.Join(home, h.InstalledContract)}}
	target := filepath.Join(home, h.Skills)
	entries, err := skills.Whitelist(repo, home, optional)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		pairs = append(pairs, Pair{entry.Source, filepath.Join(target, entry.Skill, entry.Relative)})
	}
	for _, item := range extra {
		pairs = append(pairs, Pair{filepath.Join(repo, item.Source), filepath.Join(target, item.Name, "SKILL.md")})
	}
	seen := map[string]bool{}
	for _, pair := range pairs {
		if seen[pair.Target] {
			return nil, fmt.Errorf("Duplicate %s source whitelist target", h.Label)
		}
		seen[pair.Target] = true
	}
	return pairs, nil
}

// HarnessFileWrites is the planned writes of HarnessFiles' pairs: the root contract rendered with this home's
// profile, every other file as is; a Python file is executable.
func HarnessFileWrites(repo, home string, h harness.Harness, pairs []Pair) ([]Write, error) {
	var writes []Write
	for _, pair := range pairs {
		info, err := os.Lstat(pair.Source)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return nil, fmt.Errorf("Missing or symlinked %s source file: %s", h.Label, pair.Source)
		}
		var content []byte
		if pair.Target == filepath.Join(home, h.InstalledContract) {
			content, err = contracts.Installed(repo, home, h.Key)
		} else {
			content, err = os.ReadFile(pair.Source)
		}
		if err != nil {
			return nil, err
		}
		mode := os.FileMode(0o644)
		if filepath.Ext(pair.Source) == ".py" {
			mode = 0o755
		}
		writes = append(writes, Write{pair.Target, content, mode})
	}
	return writes, nil
}

var shellUnsafe = regexp.MustCompile(`[^A-Za-z0-9_@%+=:,./-]`)

// ShlexQuote is Python's shlex.quote.
func ShlexQuote(text string) string {
	if text == "" {
		return "''"
	}
	if !shellUnsafe.MatchString(text) {
		return text
	}
	return "'" + strings.ReplaceAll(text, "'", `'"'"'`) + "'"
}
