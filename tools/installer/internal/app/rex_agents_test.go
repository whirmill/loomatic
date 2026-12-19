package app

// test_rex_agent_setup.py: the rex component's `rex skill setup` step and Antigravity's Rex stub. A fake rex (this
// test binary, re-executed by a script in REX_BIN_DIR) records each call (its arguments and the environment it saw)
// and, like Rex, writes its stub and appends its SessionStart group to the hooks it finds, keeping the rest. The
// real Rex CLI never runs.

import (
	"fmt"
	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/whirmill/loomatic/tools/installer/internal/antigravitycfg"
	"github.com/whirmill/loomatic/tools/installer/internal/engramcfg"
	"github.com/whirmill/loomatic/tools/installer/internal/platforms"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
	"github.com/whirmill/loomatic/tools/installer/internal/rexagents"
	"github.com/whirmill/loomatic/tools/installer/internal/worktrunkcfg"
)

const rexStub = `---
name: rex
description: Use the rex CLI to manage Rex sessions.
metadata:
  rex-stub: "2"
---
<!-- Installed by "rex skill setup". Remove it with "rex skill remove". -->

Run ` + "`rex __internal skill --feature-session-naming=false`" + ` and follow the guide it prints.
`

// rexMerges are the components whose hook merge shares Claude Code's or Codex's hook files.
var rexMerges = []string{"claude", "engram-memory", "worktrunk", "orchestration"}

func rexCommand(agent string) string {
	return "/bin/sh -c 'rex __internal session-start --agent " + agent + " 2>/dev/null || true'"
}

// fakeRexMain is the fake rex.
func fakeRexMain(args []string) int {
	home := os.Getenv("HOME")
	var leaked []any
	for _, name := range []string{"CLAUDE_CONFIG_DIR", "CODEX_HOME"} {
		if _, ok := os.LookupEnv(name); ok {
			leaked = append(leaked, name)
		}
	}
	argv := make([]any, len(args))
	for index, arg := range args {
		argv[index] = arg
	}
	log, _ := os.OpenFile(os.Getenv("FAKE_REX_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	log.WriteString(py.MustDumps(py.NewObject("argv", argv, "home", home, "leaked", append([]any{}, leaked...)),
		py.DumpOptions{}) + "\n")
	log.Close()
	if value := os.Getenv("FAKE_REX_SLEEP"); value != "" {
		seconds, _ := strconv.ParseFloat(value, 64)
		time.Sleep(time.Duration(seconds * float64(time.Second)))
	}
	if value := os.Getenv("FAKE_REX_EXIT"); value != "" {
		fmt.Fprintln(os.Stderr, "rex: boom")
		code, _ := strconv.Atoi(value)
		return code
	}
	if os.Getenv("FAKE_REX_GARBAGE") != "" {
		fmt.Println("not json")
		return 0
	}
	dry := slices.Contains(args, "--dry-run")
	var steps []any
	for _, entry := range []struct {
		relative  string
		harnesses []any
	}{{".claude/skills/rex/SKILL.md", []any{"claude"}}, {".agents/skills/rex/SKILL.md", []any{"codex", "pi"}}} {
		path := filepath.Join(home, entry.relative)
		change := "created"
		if _, err := os.Stat(path); err == nil {
			change = "unchanged"
		}
		if !dry {
			os.MkdirAll(filepath.Dir(path), 0o777)
			os.WriteFile(path, []byte(rexStub), 0o644)
		}
		steps = append(steps, py.NewObject("harnesses", entry.harnesses, "kind", "skill", "path", filepath.Dir(path),
			"change", change))
	}
	for _, entry := range []struct{ relative, agent string }{{".claude/settings.json", "claude"}, {".codex/hooks.json", "codex"}} {
		path := filepath.Join(home, entry.relative)
		data := py.NewObject()
		if text, err := os.ReadFile(path); err == nil {
			value, _ := py.Loads(string(text))
			data = py.Dict(value)
		}
		command := rexCommand(entry.agent)
		if !data.Has("hooks") {
			data.Set("hooks", py.NewObject())
		}
		hooks := py.Dict(data.Value("hooks"))
		if !hooks.Has("SessionStart") {
			hooks.Set("SessionStart", []any{})
		}
		groups := py.Iter(hooks.Value("SessionStart"))
		present := false
		for _, group := range groups {
			for _, hook := range py.Iter(py.GetOr(py.Dict(group), "hooks", []any{})) {
				present = present || py.Equal(py.Dict(hook).Value("command"), command)
			}
		}
		if !present {
			hooks.Set("SessionStart", append(groups, py.NewObject("hooks", []any{py.NewObject("type", "command",
				"command", command, "timeout", int64(5))})))
		}
		if !dry && !present {
			os.MkdirAll(filepath.Dir(path), 0o777)
			os.WriteFile(path, []byte(py.MustDumps(data, py.DumpOptions{Indent: 2})), 0o644)
		}
		change := "created"
		if present {
			change = "unchanged"
		}
		steps = append(steps, py.NewObject("harnesses", []any{entry.agent}, "kind", "hook", "path", path, "change", change))
	}
	steps = append(steps, py.NewObject("harnesses", []any{"pi"}, "kind", "hook", "change", "skipped", "reason",
		"Pi has no command hooks"))
	fmt.Println(py.MustDumps(py.NewObject("dry_run", dry, "action", "install", "scope", "user", "steps", steps),
		py.DumpOptions{}))
	return 0
}

type rexFixture struct {
	repo, home, fakeDir, log string
}

func newRexFixture(t *testing.T) *rexFixture {
	root := tempHome(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f := &rexFixture{fixtureRepo(t), filepath.Join(root, "home"), filepath.Join(root, "fake-bin"), filepath.Join(root, "calls.jsonl")}
	os.Mkdir(f.home, 0o777)
	writeFile(t, filepath.Join(f.fakeDir, "rex"), []byte("#!/bin/sh\n"+childVariable+"=fakerex exec '"+self+"' \"$@\"\n"), 0o755)
	// The caller's harness directories must not leak into Rex; CLAUDE_CONFIG_DIR names the home's own ~/.claude
	// because the claude component refuses any other.
	t.Setenv("REX_BIN_DIR", f.fakeDir)
	t.Setenv("FAKE_REX_LOG", f.log)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(f.home, ".claude"))
	t.Setenv("CODEX_HOME", filepath.Join(root, "elsewhere"))
	t.Setenv("LOOMATIC_PROBE_TIMEOUT", "20")
	for _, name := range []string{"FAKE_REX_EXIT", "FAKE_REX_GARBAGE", "FAKE_REX_SLEEP", "REX_APP", rexagents.Switch} {
		unsetenv(t, name)
	}
	return f
}

func (f *rexFixture) app(t *testing.T, dryRun bool) *testApp {
	return newTestApp(t, f.repo, f.home, dryRun, nil)
}

func (f *rexFixture) install(t *testing.T, dryRun bool, components ...string) string {
	t.Helper()
	if !dryRun { // rex-app-settings is a Go command (#308): the pinned Go, stood in for
		if _, err := fixture.ProvideFakeGo(f.home, f.repo); err != nil {
			t.Fatal(err)
		}
	}
	a := f.app(t, dryRun)
	installComponents(t, a, components...)
	return a.out.String()
}

func (f *rexFixture) setup(t *testing.T) string {
	a := f.app(t, false)
	if err := a.SetupRexAgents(); err != nil {
		t.Fatal(err)
	}
	return a.out.String()
}

type rexCall struct {
	Argv   []string
	Home   string
	Leaked []string
}

func (f *rexFixture) calls(t *testing.T) []rexCall {
	data, err := os.ReadFile(f.log)
	if err != nil {
		return nil
	}
	var out []rexCall
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		value, err := py.Loads(line)
		if err != nil {
			t.Fatal(err)
		}
		call := py.Dict(value)
		argv, _ := py.StringList(call.Value("argv"))
		leaked, _ := py.StringList(call.Value("leaked"))
		out = append(out, rexCall{argv, py.Str(call.Value("home")), leaked})
	}
	return out
}

func setupLines(output string) []string {
	var out []string
	for _, line := range strings.Split(output, "\n") {
		if !strings.HasPrefix(line, "[bootstrap] $") && (strings.Contains(line, "Rex agent setup") ||
			strings.Contains(line, "rex skill setup")) {
			out = append(out, line)
		}
	}
	return out
}

func fileCommands(t *testing.T, path, event string) []string {
	return hookCommands(py.Dict(py.Dict(readJSON(t, path)).Value("hooks")), event)
}

func count(items []string, item string) int {
	n := 0
	for _, value := range items {
		if value == item {
			n++
		}
	}
	return n
}

func (f *rexFixture) assertHooksKept(t *testing.T) {
	t.Helper()
	settings, codex := filepath.Join(f.home, ".claude/settings.json"), filepath.Join(f.home, ".codex/hooks.json")
	claudeStart, codexStart := fileCommands(t, settings, "SessionStart"), fileCommands(t, codex, "SessionStart")
	engramClaude, _ := engramcfg.HookCommand(f.home, "claude")
	engramCodex, _ := engramcfg.HookCommand(f.home, "codex")
	if count(claudeStart, rexCommand("claude")) != 1 || count(codexStart, rexCommand("codex")) != 1 ||
		count(claudeStart, engramClaude) != 1 || count(codexStart, engramCodex) != 1 ||
		!slices.Contains(fileCommands(t, settings, "UserPromptSubmit"), worktrunkcfg.ClaudeMarker) ||
		!slices.Contains(fileCommands(t, codex, "UserPromptSubmit"), worktrunkcfg.CodexWorking) {
		t.Fatalf("claude %q\ncodex %q", claudeStart, codexStart)
	}
}

func TestInstallRunsSetupOnceWithACleanEnvironment(t *testing.T) {
	f := newRexFixture(t)
	output := f.install(t, false, "rex")
	calls := f.calls(t)
	if len(calls) != 1 || !reflect.DeepEqual(calls[0].Argv, []string{"skill", "setup", "--agent", "claude", "--agent",
		"codex", "--agent", "pi", "--session-naming=false", "--json", "--autostart=false"}) {
		t.Fatalf("calls %+v", calls)
	}
	if calls[0].Home != f.home || len(calls[0].Leaked) > 0 {
		t.Fatalf("call %+v", calls[0])
	}
	if got := setupLines(output); !reflect.DeepEqual(got, []string{"[bootstrap] Rex agent setup: skill claude created, " +
		"skill codex+pi created, hook claude created, hook codex created, hook pi skipped (Pi has no command hooks); " +
		"Codex asks once to review the new hook, and approving it is yours"}) {
		t.Fatalf("lines %q", got)
	}
	for _, relative := range []string{".claude/skills/rex/SKILL.md", ".agents/skills/rex/SKILL.md"} {
		if string(readFile(t, filepath.Join(f.home, relative))) != rexStub {
			t.Fatalf("%s is not the stub", relative)
		}
	}
	// Rerun: Rex reports nothing new and no review.
	if lines := setupLines(f.install(t, false, "rex")); !strings.HasSuffix(lines[0], "hook pi skipped (Pi has no command hooks)") {
		t.Fatalf("lines %q", lines)
	}
}

func TestOtherHookMergesKeepRexHooksInEitherOrder(t *testing.T) {
	f := newRexFixture(t)
	reversed := slices.Clone(rexMerges)
	slices.Reverse(reversed)
	for _, order := range [][]string{append([]string{"rex"}, rexMerges...), append(slices.Clone(rexMerges), "rex"),
		append(slices.Clone(reversed), "rex"), append([]string{"rex"}, reversed...)} {
		f.install(t, false, order...)
		f.assertHooksKept(t)
	}
	// Rex's group survives a sync of every merge alone, too.
	for _, name := range rexMerges {
		f.install(t, false, name)
		f.assertHooksKept(t)
	}
}

func TestAntigravityGetsTheStubOnlyWhenRexSetItselfUp(t *testing.T) {
	f := newRexFixture(t)
	stub := filepath.Join(f.home, rexagents.AntigravityStub)
	t.Setenv("REX_BIN_DIR", filepath.Join(f.home, "no-rex"))
	f.install(t, false, "antigravity")
	if fileExists(filepath.Dir(stub)) {
		t.Fatal("a stub without Rex")
	}
	// A rex skill Rex did not write (no marker) is not Rex's stub.
	own := filepath.Join(f.home, rexagents.SharedStub)
	writeFile(t, own, []byte("---\nname: rex\n---\nmy own\n"), 0o644)
	f.install(t, false, "antigravity")
	if fileExists(filepath.Dir(stub)) {
		t.Fatal("a stub from a skill Rex did not write")
	}
	os.Remove(own)
	t.Setenv("REX_BIN_DIR", f.fakeDir)
	f.install(t, false, "rex", "antigravity")
	if string(readFile(t, stub)) != rexStub || mode(t, stub) != 0o644 {
		t.Fatal("the stub is not Rex's")
	}
	if strings.Contains(string(readFile(t, filepath.Join(f.home, antigravitycfg.Hooks))), "rex") {
		t.Fatal("Rex in the Antigravity hooks")
	}
	if writes, err := antigravitycfg.Plan(f.repo, f.home, false, nil, false); err != nil || len(writes) > 0 {
		t.Fatalf("plans %v, %v", writes, err)
	}
}

func TestTheRexSwitchSkipsTheStep(t *testing.T) {
	f := newRexFixture(t)
	for _, value := range []string{"0", "no", ""} {
		t.Setenv(rexagents.Switch, value)
		if output := f.install(t, false, "rex"); !strings.Contains(output, "[bootstrap] Rex agent setup skipped: "+
			"LOOMATIC_REX_AGENT_SETUP="+value+"\n") {
			t.Fatalf("%q: %s", value, output)
		}
	}
	if len(f.calls(t)) > 0 || fileExists(filepath.Join(f.home, ".claude")) {
		t.Fatal("Rex ran or wrote")
	}
	t.Setenv(rexagents.Switch, "1")
	f.install(t, false, "rex")
	if len(f.calls(t)) != 1 {
		t.Fatalf("calls %+v", f.calls(t))
	}
}

func TestNoRexIsASkipWithReason(t *testing.T) {
	f := newRexFixture(t)
	unsetenv(t, "REX_BIN_DIR")
	if got := strings.TrimSpace(f.setup(t)); got != "[bootstrap] Rex agent setup skipped: no Rex CLI at "+
		filepath.Join(f.home, rexagents.Shim)+" or $REX_BIN_DIR/rex" {
		t.Fatalf("%q", got)
	}
	// The managed shim without Rex.app exits 127.
	writeFile(t, filepath.Join(f.home, rexagents.Shim), []byte("#!/bin/sh\necho 'rex: no Rex CLI found' >&2\nexit 127\n"), 0o755)
	if output := f.setup(t); !strings.Contains(output, "[bootstrap] Rex agent setup skipped: Rex is not installed: "+
		"rex: no Rex CLI found") {
		t.Fatal(output)
	}
	var names []string
	_ = filepath.Walk(f.home, func(path string, _ os.FileInfo, err error) error {
		if path != f.home {
			names = append(names, filepath.Base(path))
		}
		return nil
	})
	if slices.Sort(names); !reflect.DeepEqual(names, []string{".local", "bin", "rex"}) {
		t.Fatalf("home %v", names)
	}
}

func TestRexDryRunAsksRexAndWritesNothing(t *testing.T) {
	f := newRexFixture(t)
	output := f.install(t, true, "rex", "antigravity")
	if calls := f.calls(t); len(calls) == 0 || calls[0].Argv[len(calls[0].Argv)-1] != "--dry-run" {
		t.Fatalf("calls %+v", calls)
	}
	if !strings.Contains(output, "[bootstrap] Rex agent setup (dry run): skill claude created") {
		t.Fatal(output)
	}
	if entries, _ := os.ReadDir(f.home); len(entries) > 0 {
		t.Fatalf("home %v", entries)
	}
}

func TestRexErrorsAreWarnings(t *testing.T) {
	f := newRexFixture(t)
	t.Setenv("LOOMATIC_PROBE_TIMEOUT", "0.5")
	for _, item := range []struct{ variable, value, expected string }{
		{"FAKE_REX_EXIT", "3", "Warning: rex skill setup failed (exit 3): rex: boom; run it by hand"},
		{"FAKE_REX_GARBAGE", "1", "Warning: rex skill setup printed no JSON report"},
		{"FAKE_REX_SLEEP", "5", "Warning: rex skill setup timed out; run it by hand"},
	} {
		t.Setenv(item.variable, item.value)
		if output := f.install(t, false, "rex"); !strings.Contains(output, item.expected) { // the install itself succeeds
			t.Fatalf("%s: %s", item.variable, output)
		}
		unsetenv(t, item.variable)
	}
}

func TestARexThatCannotStartIsAWarning(t *testing.T) {
	f := newRexFixture(t)
	writeFile(t, filepath.Join(f.fakeDir, "rex"), []byte("\x00not a program"), 0o755) // executable, no interpreter: ENOEXEC
	// Run directly ($REX_BIN_DIR/rex, no shim yet): the exec itself fails.
	if output := f.setup(t); !strings.Contains(output, "Warning: rex skill setup could not start (") {
		t.Fatal(output)
	}
	// Through the managed shim (macOS) the shell reports it: an exit status, a warning as well.
	if output := f.install(t, false, "rex"); !strings.Contains(output, "Warning: rex skill setup ") {
		t.Fatal(output)
	}
	if fileExists(filepath.Join(f.home, ".claude")) {
		t.Fatal("wrote ~/.claude")
	}
}

func TestSymlinkedTargetsAreRefusedBeforeRexRuns(t *testing.T) {
	f := newRexFixture(t)
	outside := filepath.Join(filepath.Dir(f.home), "checkout-codex")
	os.Mkdir(outside, 0o777)
	if err := os.Symlink(outside, filepath.Join(f.home, ".codex")); err != nil {
		t.Fatal(err)
	}
	if output := f.setup(t); !strings.Contains(output, "Warning: rex skill setup not run: Preserving symlinked Rex "+
		"agent setup path; reconcile manually: "+filepath.Join(f.home, ".codex")) {
		t.Fatal(output)
	}
	if len(f.calls(t)) > 0 {
		t.Fatal("Rex ran")
	}
	if entries, _ := os.ReadDir(outside); len(entries) > 0 {
		t.Fatal("written through the link")
	}
}

func TestALinuxRexHostRunsTheSetupAndSyncsNoMacOSFile(t *testing.T) {
	f := newRexFixture(t)
	a := f.app(t, false)
	a.Platform = platforms.Linux
	a.ToldMuxBackend = "rex"
	if !slices.Contains(a.DefaultComponents(nil), "rex") {
		t.Fatal("rex is not a default")
	}
	if got := a.PackageSelection([]string{"rex"}); !sameSelection(got, map[string][]string{"brew": {},
		"distro": {"mise"}, "mise": {"http:rex"}, "uv": {}}) {
		t.Fatalf("selection %v", got)
	}
	if roots := a.SyncRootsForPlatform(a.Component("rex")); len(roots) > 0 {
		t.Fatalf("roots %v", roots)
	}
	installComponents(t, a, "rex")
	calls := f.calls(t)
	if len(calls) != 1 || !reflect.DeepEqual(calls[0].Argv[:2], []string{"skill", "setup"}) {
		t.Fatalf("calls %+v", calls)
	}
	if lines := setupLines(a.out.String()); !strings.HasPrefix(lines[0], "[bootstrap] Rex agent setup: skill claude created") {
		t.Fatalf("lines %q", lines)
	}
	for _, relative := range []string{".config/rex/init.lua", ".config/rex/app-settings.toml", ".local/bin/rex-app-settings",
		".local/bin/rex"} {
		if fileExists(filepath.Join(f.home, relative)) {
			t.Fatalf("%s synced on Linux", relative)
		}
	}
	mac := f.app(t, false)
	mac.Platform = platforms.MacOS
	mac.ToldMuxBackend = "rex"
	if !slices.Contains(mac.DefaultComponents(nil), "rex") {
		t.Fatal("rex is not a macOS default")
	}
	// With the go key (and mise) for rex-app-settings, a Go command since #308.
	if got := mac.PackageSelection([]string{"rex"}); !sameSelection(got, map[string][]string{"brew": {"rex-app", "mise"},
		"distro": {}, "mise": {"go"}, "uv": {}}) {
		t.Fatalf("selection %v", got)
	}
}

// sameSelection compares package selections key by key, a nil list equal to an empty one.
func sameSelection(got, want map[string][]string) bool {
	if len(got) != len(want) {
		return false
	}
	for key, value := range want {
		have, ok := got[key]
		if !ok || len(have) != len(value) || (len(value) > 0 && !reflect.DeepEqual(have, value)) {
			return false
		}
	}
	return true
}

func TestSummaryRejectsReportsWithoutSteps(t *testing.T) {
	for _, output := range []string{"", "[]", `{"steps": "x"}`, `{"steps": [1]}`} {
		if _, err := rexagents.Summary(output); err == nil {
			t.Fatalf("%q accepted", output)
		}
	}
	if got, err := rexagents.Summary(`{"steps": []}`); err != nil || got != "Rex agent setup: nothing to do" {
		t.Fatalf("%q %v", got, err)
	}
}

func TestManifestAndDocsDescribeTheRexStep(t *testing.T) {
	component := py.Dict(py.Dict(loadManifest(t, fixtureRepo(t)).Value("components")).Value("rex"))
	consequences, _ := py.StringList(component.Value("consequences"))
	if !strings.Contains(py.Str(component.Value("description")), "rex skill setup") ||
		!slices.ContainsFunc(consequences, func(line string) bool {
			return strings.Contains(line, "rex skill setup --agent claude --agent codex --agent pi --session-naming=false")
		}) || strings.Contains(strings.Join(consequences, " "), "does not run rex skill setup") {
		t.Fatal("the manifest does not describe the step")
	}
}
