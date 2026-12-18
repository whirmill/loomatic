package checks

// check_rex_runtime.py: Rex, read-only and offline; it never starts a Rex server.

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/whirmill/loomatic/installer/internal/py"
)

const (
	rexInit       = ".config/rex/init.lua"
	rexShim       = ".local/bin/rex"
	rexRecord     = ".local/state/loomatic/installed.json"
	rexMuxLib     = ".local/lib/mux"
	rexSync       = "python3 installer/sync.py install --yes --skip-dependency-install"
	rexInstallApp = "python3 installer/sync.py install --yes --components rex"
	rexTimeout    = 30 * time.Second
)

var (
	rexOwn          = []string{"mux_rex", "mux_job", "mux_provider.py"}
	rexOtherBackend = []string{"mux_herdr"}
	rexAgents       = []string{"claude", "codex", "pi"}
	// RexCLI is command -> the flags the mux helpers pass; each must stay in its --help.
	RexCLI = []struct {
		Command []string
		Flags   []string
	}{
		{[]string{"ls"}, []string{"--json", "--short"}},
		{[]string{"new"}, []string{"--window", "-c", "--env", "--interactive", "--keep-open", "--json"}},
		{[]string{"window", "new"}, []string{"-s", "-c", "--env", "--focus", "--interactive", "--keep-open", "--json"}},
		{[]string{"window", "ls"}, []string{"-s", "--json", "--short"}},
		{[]string{"block", "ls"}, []string{"-s", "--json", "--short"}},
		{[]string{"block", "inspect"}, []string{"--json"}},
		{[]string{"block", "call"}, []string{"-b"}},
		{[]string{"block", "close"}, nil},
		{[]string{"block", "rename"}, nil},
		{[]string{"capture"}, []string{"-b", "--trim", "--unwrap"}},
		{[]string{"send-key"}, []string{"-b"}},
		{[]string{"api", "call"}, []string{"-s"}},
		{[]string{"whoami"}, []string{"--json"}},
		{[]string{"hosts"}, []string{"--json"}},
		{[]string{"focus"}, nil},
		{[]string{"events"}, []string{"--all", "--json"}},
		{[]string{"skill", "setup"}, []string{"--agent", "--session-naming", "--json", "--dry-run"}},
	}
)

type checkError struct{ message string }

func (e *checkError) Error() string { return e.message }

func checkErrorf(format string, args ...any) error { return &checkError{fmt.Sprintf(format, args...)} }

func rexCall(binary string, deps Deps, args ...string) (result, error) {
	var env []string
	for _, entry := range deps.environ() {
		name, _, _ := strings.Cut(entry, "=")
		if name != "CLAUDE_CONFIG_DIR" && name != "CODEX_HOME" {
			env = append(env, entry)
		}
	}
	done := run(append([]string{binary, "--autostart=false"}, args...), env, "", rexTimeout)
	if done.TimedOut {
		return done, checkErrorf("rex %s did not answer within %d s", strings.Join(args, " "), int(rexTimeout.Seconds()))
	}
	if done.Err != nil {
		return done, done.Err
	}
	return done, nil
}

func parseObject(done result, what string) (*py.Object, error) {
	value, err := py.Loads(done.Stdout)
	if err != nil {
		detail := done.Stderr
		if detail == "" {
			detail = done.Stdout
		}
		return nil, checkErrorf("%s printed no JSON (exit %d): %s", what, done.Code, truncate(strings.TrimSpace(detail), 200))
	}
	object, ok := value.(*py.Object)
	if !ok {
		return nil, checkErrorf("%s printed %s, not an object", what, py.TypeName(value))
	}
	return object, nil
}

// MissingRexCLI is why the rex on PATH runs no Rex CLI (the shim's 127), else "".
func MissingRexCLI(binary string, deps Deps) string {
	if binary == "" {
		binary = deps.which("rex")
	}
	if binary == "" {
		return "rex is not installed"
	}
	done, err := rexCall(binary, deps, "version", "--json")
	if err != nil || done.Code != 127 {
		return ""
	}
	return fmt.Sprintf("the rex on PATH (%s) finds no Rex CLI: Rex.app is not installed (%s)", binary, rexInstallApp)
}

func checkRexVersion(binary string, deps Deps, warnings *[]string) (string, error) {
	pin, err := misePin(deps.Root, "http:rex")
	if err != nil {
		return "", err
	}
	done, err := rexCall(binary, deps, "version", "--json")
	if err != nil {
		return "", err
	}
	if done.Code == 127 {
		return "", checkErrorf("%s found no Rex CLI (exit 127): install Rex.app (%s); %s", binary, rexInstallApp,
			truncate(strings.TrimSpace(done.Stderr), 200))
	}
	if done.Code != 0 {
		return "", checkErrorf("rex version exited %d: %s", done.Code, truncate(strings.TrimSpace(done.Stderr), 200))
	}
	report, err := parseObject(done, "rex version --json")
	if err != nil {
		return "", err
	}
	version, _ := report.Value("rex_version").(string)
	if version == "" {
		return "", checkErrorf("rex version --json reported no rex_version: %s", truncate(strings.TrimSpace(done.Stdout), 200))
	}
	if version != pin {
		if deps.goos() == "linux" {
			return "", checkErrorf("rex %s is not the pinned rex %s: reinstall the pin (python3 installer/sync.py "+
				"install --yes --components rex)", version, pin)
		}
		*warnings = append(*warnings, fmt.Sprintf("Rex.app reports rex %s, the Linux pin is %s: move the pin with it "+
			"(docs/rex.md)", version, pin))
	}
	return version, nil
}

func checkRexCLI(binary string, deps Deps) (string, error) {
	for _, entry := range RexCLI {
		done, err := rexCall(binary, deps, append(append([]string{}, entry.Command...), "--help")...)
		if err != nil {
			return "", err
		}
		name := strings.Join(entry.Command, " ")
		if done.Code != 0 {
			detail := done.Stderr
			if detail == "" {
				detail = done.Stdout
			}
			return "", checkErrorf("rex %s --help exited %d: %s", name, done.Code, truncate(strings.TrimSpace(detail), 200))
		}
		var missing []string
		for _, flag := range entry.Flags {
			if !wholeFlag(done.Stdout+done.Stderr, flag) {
				missing = append(missing, flag)
			}
		}
		if len(missing) > 0 {
			return "", checkErrorf("rex %s lost %s", name, strings.Join(missing, ", "))
		}
	}
	return fmt.Sprintf("%d commands", len(RexCLI)), nil
}

func checkRexConfig(binary, home string, deps Deps, warnings *[]string) (string, error) {
	init := filepath.Join(home, rexInit)
	if info, err := os.Stat(init); err != nil || !info.Mode().IsRegular() {
		if deps.goos() == "darwin" {
			return "", checkErrorf("%s is missing: the rex component manages it on macOS (%s)", init, rexSync)
		}
		return "not managed here", nil
	}
	installed, err := os.ReadFile(init)
	if err != nil {
		return "", err
	}
	source, err := os.ReadFile(filepath.Join(deps.Root, "dotfiles/rex/.config/rex/init.lua"))
	if err != nil {
		return "", err
	}
	if !bytes.Equal(installed, source) {
		*warnings = append(*warnings, fmt.Sprintf("%s differs from dotfiles/rex/.config/rex/init.lua; sync it (%s)",
			init, rexSync))
	}
	done, err := rexCall(binary, deps, "config", "check", "--json", init)
	if err != nil {
		return "", err
	}
	report, err := parseObject(done, "rex config check --json")
	if err != nil {
		return "", err
	}
	var errors []any
	for _, item := range py.Iter(report.Value("diagnostics")) {
		object, ok := item.(*py.Object)
		if !ok {
			errors = append(errors, item)
		} else if !py.Equal(object.Value("severity"), "warning") {
			errors = append(errors, py.GetOr(object, "message", object))
		}
	}
	if done.Code != 0 || len(errors) > 0 || report.Value("exists") != true {
		detail := py.Str(errors)
		if len(errors) == 0 {
			detail = truncate(strings.TrimSpace(done.Stderr), 200)
		}
		return "", checkErrorf("rex config check %s failed (exit %d): %s", init, done.Code, detail)
	}
	for _, item := range py.Iter(report.Value("diagnostics")) {
		*warnings = append(*warnings, "rex config check: "+py.Str(py.Dict(item).Value("message")))
	}
	return fmt.Sprintf("%s bindings, %d actions", py.Str(py.GetOr(report, "bindings", int64(0))),
		len(py.Iter(report.Value("actions")))), nil
}

// installedFiles is a tools/mux/lib entry's files (a package's by relative path, a module's under ""); nil when
// missing.
func installedFiles(path string) map[string][]byte {
	info, err := os.Stat(path)
	if err != nil {
		return nil
	}
	files := map[string][]byte{}
	if !info.IsDir() {
		if !info.Mode().IsRegular() {
			return nil
		}
		data, _ := os.ReadFile(path)
		files[""] = data
		return files
	}
	_ = filepath.Walk(path, func(item string, info os.FileInfo, err error) error {
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		relative, _ := filepath.Rel(path, item)
		if strings.Contains("/"+relative+"/", "/__pycache__/") || filepath.Ext(item) == ".pyc" {
			return nil
		}
		data, _ := os.ReadFile(item)
		files[relative] = data
		return nil
	})
	return files
}

func staleNames(left, right map[string][]byte, whole string) []string {
	names := map[string]bool{}
	for name := range left {
		names[name] = true
	}
	for name := range right {
		names[name] = true
	}
	var stale []string
	for name := range names {
		a, inA := left[name]
		b, inB := right[name]
		if inA != inB || !bytes.Equal(a, b) {
			if name == "" {
				name = whole
			}
			stale = append(stale, name)
		}
	}
	sort.Strings(stale)
	return stale
}

func checkRexShared(home string, deps Deps, warnings *[]string) int {
	source := filepath.Join(deps.Root, "tools/mux/lib")
	entries, _ := os.ReadDir(source)
	matched := 0
	for _, entry := range entries {
		name := entry.Name()
		skip := name == "__pycache__"
		for _, other := range append(append([]string{}, rexOwn...), rexOtherBackend...) {
			skip = skip || name == other
		}
		if skip || !(entry.IsDir() || filepath.Ext(name) == ".py") {
			continue
		}
		target := filepath.Join(home, rexMuxLib, name)
		installed, expected := installedFiles(target), installedFiles(filepath.Join(source, name))
		switch {
		case installed == nil:
			*warnings = append(*warnings, fmt.Sprintf("%s is missing: install the mux component (%s)", target, rexSync))
		case len(staleNames(installed, expected, name)) > 0:
			*warnings = append(*warnings, fmt.Sprintf("%s differs from tools/mux/lib/%s in %s; sync it (%s)", target, name,
				strings.Join(staleNames(installed, expected, name), ", "), rexSync))
		default:
			matched++
		}
	}
	return matched
}

func muxComponentAbsent(home string) bool {
	data, err := os.ReadFile(filepath.Join(home, rexRecord))
	if err != nil {
		return false
	}
	value, err := py.Loads(string(data))
	record, ok := value.(*py.Object)
	if err != nil || !ok || !py.Equal(record.Value("format"), int64(1)) {
		return false
	}
	for _, name := range py.Iter(record.Value("components")) {
		if py.Equal(name, "mux") {
			return false
		}
	}
	return true
}

func checkMuxRex(home string, deps Deps, warnings *[]string) (string, error) {
	if muxComponentAbsent(home) {
		return "skipped: the install record (" + rexRecord + ") lists no mux component", nil
	}
	count := 0
	for _, pkg := range rexOwn {
		installed := filepath.Join(home, rexMuxLib, pkg)
		target := installedFiles(installed)
		if target == nil {
			return "", checkErrorf("%s is missing: install the mux component (%s)", installed, rexSync)
		}
		source := installedFiles(filepath.Join(deps.Root, "tools/mux/lib", pkg))
		if stale := staleNames(source, target, pkg); len(stale) > 0 {
			return "", checkErrorf("%s differs from tools/mux/lib/%s in %s; sync it (%s)", installed, pkg,
				strings.Join(stale, ", "), rexSync)
		}
		count += len(source)
	}
	return fmt.Sprintf("%d files match; %d shared tools/mux/lib entries match", count, checkRexShared(home, deps, warnings)), nil
}

func checkRexSkill(binary string, deps Deps, warnings *[]string) (*py.Object, error) {
	states := py.NewObject()
	done, err := rexCall(binary, deps, "skill", "status", "--json")
	if err != nil {
		return nil, err
	}
	if done.Code != 0 {
		*warnings = append(*warnings, fmt.Sprintf("rex skill status exited %d: %s", done.Code,
			truncate(strings.TrimSpace(done.Stderr), 200)))
		return states, nil
	}
	report, err := parseObject(done, "rex skill status --json")
	if err != nil {
		*warnings = append(*warnings, err.Error())
		return states, nil
	}
	for _, item := range py.Iter(report.Value("harnesses")) {
		harness := py.Dict(item)
		name, _ := harness.Value("id").(string)
		known := false
		for _, agent := range rexAgents {
			known = known || name == agent
		}
		if !known {
			continue
		}
		if !py.Truthy(harness.Value("detected")) {
			states.Set(name, "not detected")
			continue
		}
		items := map[string]string{}
		var kinds []string
		for _, entry := range py.Iter(harness.Value("items")) {
			object := py.Dict(entry)
			kind := py.Str(object.Value("kind"))
			if _, seen := items[kind]; !seen {
				kinds = append(kinds, kind)
			}
			items[kind] = py.Str(object.Value("state"))
		}
		sort.Strings(kinds)
		var parts []string
		for _, kind := range kinds {
			parts = append(parts, kind+" "+items[kind])
		}
		states.Set(name, strings.Join(parts, ", "))
		for _, kind := range []string{"skill", "hook"} {
			state, ok := items[kind]
			if !ok || (state != "current" && state != "unsupported") {
				shown := state
				if !ok || state == "" {
					shown = "not reported"
				}
				*warnings = append(*warnings, fmt.Sprintf("rex skill status: %s %s is %s; the rex component's sync runs "+
					"rex skill setup (Codex's hook trust is yours)", name, kind, shown))
			}
		}
	}
	return states, nil
}

// RexRuntime is check_rex_runtime.py.
func RexRuntime(_ []string, deps Deps) int {
	home := deps.home()
	binary := deps.which("rex")
	if binary == "" {
		fmt.Fprintln(deps.Stderr, "[check_rex_runtime] rex is not on PATH; install the rex component, its CLI shim and "+
			"Rex.app from the rex-app cask (python3 installer/sync.py install --yes --components rex)")
		return 1
	}
	var warnings []string
	shim := filepath.Join(home, rexShim)
	if deps.goos() == "darwin" {
		if installed, err := os.ReadFile(shim); err == nil {
			source, _ := os.ReadFile(filepath.Join(deps.Root, "tools/helpers/bin/rex"))
			if !bytes.Equal(installed, source) {
				warnings = append(warnings, fmt.Sprintf("%s differs from tools/helpers/bin/rex; sync it (%s)", shim, rexSync))
			}
		}
	}
	results := py.NewObject().Set("rex", binary)
	steps := []struct {
		name string
		run  func() (any, error)
	}{
		{"version", func() (any, error) { return checkRexVersion(binary, deps, &warnings) }},
		{"cli", func() (any, error) { return checkRexCLI(binary, deps) }},
		{"init.lua", func() (any, error) { return checkRexConfig(binary, home, deps, &warnings) }},
		{"mux_rex", func() (any, error) { return checkMuxRex(home, deps, &warnings) }},
		{"skill", func() (any, error) { return checkRexSkill(binary, deps, &warnings) }},
	}
	for _, step := range steps {
		value, err := step.run()
		if err != nil {
			fmt.Fprintf(deps.Stderr, "[check_rex_runtime] %v\n", err)
			return 1
		}
		results.Set(step.name, value)
	}
	for _, warning := range warnings {
		fmt.Fprintf(deps.Stderr, "[check_rex_runtime] warning: %s\n", warning)
	}
	report := py.NewObject().Set("status", "PASS").Set("warnings", len(warnings)).Set("checks", results)
	fmt.Fprintln(deps.Stdout, py.MustDumps(report, py.DumpOptions{Indent: 2}))
	return 0
}
