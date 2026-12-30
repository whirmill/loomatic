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

	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

const (
	rexInit       = ".config/rex/init.lua"
	rexShim       = ".local/bin/rex"
	rexRecord     = ".local/state/loomatic/installed.json"
	rexLoomux     = ".local/bin/loomux"
	rexSync       = "installer/sync install --yes --skip-dependency-install"
	rexInstallApp = "installer/sync install --yes --components rex"
	rexTimeout    = 30 * time.Second
)

var (
	// RexLoomuxLinks are the mux component's names of the loomux binary (installer/manifest.toml's links), each a link
	// to it (#310).
	RexLoomuxLinks = []string{"lane", "lane-heavy", "loomux-job", "loomux-service"}
	rexAgents      = []string{"claude", "codex", "pi"}
	// RexCLI is command -> the flags the loomux helpers and rex_agents pass; each must stay in its --help.
	RexCLI = []struct {
		Command []string
		Flags   []string
	}{
		{[]string{"ls"}, []string{"--json", "--short"}},
		{[]string{"new"}, []string{"--window", "-c", "--env", "--interactive", "--keep-open", "--json"}},
		{[]string{"window", "new"}, []string{"-s", "-c", "--env", "--focus", "--interactive", "--keep-open", "--json"}},
		{[]string{"split"}, []string{"-b", "--split", "-s", "--label", "-c", "--env", "--focus", "--interactive", "--json"}},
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
			return "", checkErrorf("rex %s is not the pinned rex %s: reinstall the pin (installer/sync "+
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

// checkLoomux is the loomux binary installed (an executable file) and the mux component's names of it linked to it.
func checkLoomux(home string) (string, error) {
	if muxComponentAbsent(home) {
		return "skipped: the install record (" + rexRecord + ") lists no mux component", nil
	}
	binary := filepath.Join(home, rexLoomux)
	info, err := os.Lstat(binary)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return "", checkErrorf("%s is missing or not an executable file: install the mux component (%s)", binary, rexSync)
	}
	for _, name := range RexLoomuxLinks {
		link := filepath.Join(filepath.Dir(binary), name)
		if target, err := os.Readlink(link); err != nil || target != filepath.Base(binary) {
			return "", checkErrorf("%s is not a link to %s: install the mux component (%s)", link, filepath.Base(binary),
				rexSync)
		}
	}
	return fmt.Sprintf("%s and its %d command names", binary, len(RexLoomuxLinks)), nil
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
			"Rex.app from the rex-app cask (installer/sync install --yes --components rex)")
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
		{"loomux", func() (any, error) { return checkLoomux(home) }},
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
