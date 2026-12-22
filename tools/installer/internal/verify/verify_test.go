package verify

// test_verify.py: `sync.py verify`: which installed-runtime probes a change calls for, how a missing runtime is
// skipped (never passing), the retry of a failed probe, the changed paths and the probes' environment; the live probes
// need an explicit local opt-in (fake runtime commands only, no real probe runs). Python's patches of changed_paths
// and run are the changedPaths and runProbe variables here, its patch of shutil.which a PATH of stubs, of
// pinned_claude and missing_rex_cli Deps' PinnedClaude and MissingRexCLI. N/A for Go: the wheel import of verify
// without installer/checks (the probes are in the binary: syncmain's TestTheRuntimeProbesAreInTheBinary) and the
// Codex adapters' forwarding (the Codex diagnostics are Go probes since the #311 cutover: checks' codex_test.go).

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/engramcfg"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

// verifyRun is one runner on a temporary home with a PATH of stubs for the named commands.
type verifyRun struct {
	t    *testing.T
	home string
	bin  string
	out  bytes.Buffer
	ran  [][]string
	deps Deps
}

func newVerifyRun(t *testing.T, root string, commands ...string) *verifyRun {
	t.Helper()
	base := gokit.Home(t)
	v := &verifyRun{t: t, home: filepath.Join(base, "home"), bin: filepath.Join(base, "bin")}
	for _, dir := range []string{v.home, v.bin} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	v.which(commands...)
	v.deps = Deps{Root: root, Self: "/fake/loomatic-sync", Home: v.home, Environ: []string{"PATH=" + v.bin},
		Stdout: &v.out, Stderr: &v.out,
		PinnedClaude:  func() (bool, string) { t.Error("pinned_claude was asked"); return false, "" },
		MissingRexCLI: func() string { return "" }}
	saved := runProbe
	t.Cleanup(func() { runProbe = saved })
	runProbe = func(_ *runner, command []string, _ bool) error { v.ran = append(v.ran, command); return nil }
	return v
}

// which puts stubs for commands on the run's PATH.
func (v *verifyRun) which(commands ...string) {
	for _, name := range commands {
		if err := os.WriteFile(filepath.Join(v.bin, name), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			v.t.Fatal(err)
		}
	}
}

func (v *verifyRun) env(extra ...string) {
	v.deps.Environ = append([]string{"PATH=" + v.bin}, extra...)
}

func (v *verifyRun) record(record *py.Object) {
	path := filepath.Join(v.home, ".local/state/loomatic/installed.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		v.t.Fatal(err)
	}
	full := py.NewObject("format", int64(1)).Update(record)
	if err := os.WriteFile(path, []byte(py.MustDumps(full, py.DumpOptions{})), 0o644); err != nil {
		v.t.Fatal(err)
	}
}

func components(names ...string) *py.Object {
	list := []any{}
	for _, name := range names {
		list = append(list, name)
	}
	return py.NewObject("components", list)
}

// changes makes changedPaths answer paths and diff.
func changes(t *testing.T, paths []string, diff string) {
	saved := changedPaths
	t.Cleanup(func() { changedPaths = saved })
	changedPaths = func(string, string) (*Changes, error) { return &Changes{paths, diff}, nil }
}

func (v *verifyRun) checks(ref string, live bool) ([]string, []string) {
	v.t.Helper()
	r := &runner{deps: v.deps, env: ProbeEnvironment(v.deps.Environ), out: &v.out, err: &v.out}
	passed, skipped, err := r.RuntimeChecks(ref, live)
	if err != nil {
		v.t.Fatal(err)
	}
	return passed, skipped
}

// scripts is the probes' labels (the Python suite's Path(command[1]).name).
func (v *verifyRun) scripts() []string {
	var out []string
	for _, command := range v.ran {
		out = append(out, CheckName(command))
	}
	return out
}

// argv is a probe's command from its script on (the Python suite's command[1:]): without its interpreter, or this
// binary's `check` for a Go probe.
func argv(command []string) []string {
	for index, arg := range command {
		if strings.HasSuffix(arg, ".py") || strings.HasSuffix(arg, ".mjs") {
			return command[index:]
		}
	}
	return command
}

func (v *verifyRun) probes(script string) [][]string {
	var out [][]string
	for _, command := range v.ran {
		if CheckName(command) == script {
			out = append(out, argv(command))
		}
	}
	return out
}

func lines(text string) []string { return strings.Split(strings.TrimRight(text, "\n"), "\n") }

// The installer spells the environment itself; it must stay the one the source checks get (the test kits'
// source_environment, gokit.SourceSettings).
func TestTheProbesRunInTheTestKitsSourceEnvironment(t *testing.T) {
	caller := []string{"PATH=/bin", "HOME=/home/x", "GIT_CONFIG_GLOBAL=/home/x/.gitconfig"}
	want := map[string]string{"PATH": "/bin", "HOME": "/home/x"}
	for key, value := range gokit.SourceSettings {
		want[key] = value
	}
	if got := environMap(ProbeEnvironment(caller)); !reflect.DeepEqual(got, want) {
		t.Errorf("environment %v, want %v", got, want)
	}
}

// `sync.py verify` alone: every probe, no change listing.
func TestWithoutChangedEveryProbeRuns(t *testing.T) {
	v := newVerifyRun(t, "/repo")
	saved := changedPaths
	t.Cleanup(func() { changedPaths = saved })
	changedPaths = func(string, string) (*Changes, error) {
		t.Error("no change listing without --changed")
		return nil, nil
	}
	v.deps.PinnedClaude = func() (bool, string) { return false, "claude is not installed" }
	passed, skipped := v.checks("", false)
	var every []string
	for _, entry := range Runtime {
		every = append(every, entry.Name)
	}
	if len(passed) != 0 || !slices.Equal(skipped, every) {
		t.Errorf("passed %v skipped %v", passed, skipped)
	}
	all := lines(v.out.String())
	if last := all[len(all)-1]; last != "[verify] Runtime checks: none ran; skipped (not passing): pi, claude, worktrunk, herdr, antigravity, rex" {
		t.Errorf("last line %q", last)
	}
}

// main runs Main with deps and argv, its output in out.
func runMain(deps Deps, argv ...string) (int, string) {
	var out bytes.Buffer
	deps.Stdout, deps.Stderr = &out, &out
	return Main(argv, "sync.py verify", deps), out.String()
}

// check_all.py --runtime-only's closing line, without its note on the pytest suite (verify runs none).
func TestTheClosingLines(t *testing.T) {
	if got := Summary([]string{"rex"}, []string{"pi"}, true, ""); got != "[verify] passed (runtime checks passed: rex; skipped (not passing): pi)" {
		t.Errorf("summary %q", got)
	}
	if got := Summary(nil, nil, true, ""); got != "[verify] passed (no runtime check selected)" {
		t.Errorf("summary %q", got)
	}
	if got := Summary(nil, nil, false, "check_rex_runtime.py"); !strings.HasPrefix(got, "[verify] FAILED at check_rex_runtime.py") {
		t.Errorf("summary %q", got)
	}
	if got := FlakySummary([]string{"a.py", "a.py"}); !slices.Equal(got, []string{Flaky + "a.py" + FlakyEnd}) {
		t.Errorf("flaky %q", got)
	}
	// --changed alone is origin/main; without it, no change listing.
	for argv, want := range map[string]string{"--changed": "origin/main", "": ""} {
		var asked []string
		saved := changedPaths
		changedPaths = func(_ string, ref string) (*Changes, error) { asked = append(asked, ref); return &Changes{}, nil }
		args := []string{}
		if argv != "" {
			args = append(args, argv)
		}
		v := newVerifyRun(t, "/repo")
		v.deps.PinnedClaude = func() (bool, string) { return false, "absent" }
		runMain(v.deps, args...)
		changedPaths = saved
		if (want == "" && len(asked) != 0) || (want != "" && !slices.Equal(asked, []string{want})) {
			t.Errorf("%q: asked %v", argv, asked)
		}
	}
}

// Stage 15 VL-1/VL-4: no live operation is implicit, and --changed keeps its ordinary selection semantics.
func TestLiveIsAnExplicitOptionAndComposesWithChanged(t *testing.T) {
	code, out := runMain(Deps{Environ: []string{}}, "--help")
	if code != 0 || !strings.Contains(out, "--live") {
		t.Errorf("help: %d %s", code, out)
	}
	v := newVerifyRun(t, "/repo")
	var asked []string
	saved := changedPaths
	t.Cleanup(func() { changedPaths = saved })
	changedPaths = func(_ string, ref string) (*Changes, error) { asked = append(asked, ref); return &Changes{}, nil }
	code, out = runMain(v.deps, "--live", "--changed", "origin/develop")
	if code != 0 || !slices.Equal(asked, []string{"origin/develop"}) {
		t.Errorf("exit %d, asked %v: %s", code, asked, out)
	}
}

// VL-3: CI is a hard boundary, so it cannot even begin a retryable live probe (including an empty CI).
func TestLiveRefusesInCIBeforeAnyProbe(t *testing.T) {
	for _, entry := range []string{"CI=", "CI=false", "CI=0", "GITHUB_ACTIONS=true"} {
		v := newVerifyRun(t, "/repo")
		runProbe = func(*runner, []string, bool) error { t.Errorf("%s: a CI live probe ran", entry); return nil }
		saved := changedPaths
		changedPaths = func(string, string) (*Changes, error) {
			t.Errorf("%s: a CI live run listed changes", entry)
			return nil, nil
		}
		v.env(entry)
		code, out := runMain(v.deps, "--live")
		changedPaths = saved
		if code != CIRefusal || CIRefusal != 3 || !strings.Contains(out, "CI") || !strings.Contains(out, "--live") {
			t.Errorf("%s: exit %d: %s", entry, code, out)
		}
	}
}

// VL-1: live checks have the same one-retry and final FAILED semantics as ordinary checks.
func TestLiveFailureKeepsTheRetryAndClosingStatusRules(t *testing.T) {
	v := newVerifyRun(t, "/repo", "rex")
	v.record(components("rex", "mux"))
	v.env("REX_BLOCK=block:01")
	v.deps.ProviderTerminalCheck = func(string) string { return "" }
	v.deps.PinnedClaude = func() (bool, string) { return false, "absent" }
	runProbe = func(r *runner, command []string, _ bool) error {
		if CheckName(command) != "check_provider_smoke.py" {
			return nil
		}
		if r.retries == nil || !r.retries.Enabled {
			t.Error("the live probe runs without its retry")
		}
		return &ProbeFailed{Command: command, Code: 9}
	}
	code, out := runMain(v.deps, "--live")
	if code != 1 || !strings.Contains(out, "[verify] FAILED at check_provider_smoke.py") {
		t.Errorf("exit %d: %s", code, out)
	}
}

func selected(paths []string, diff string) []string {
	return Selected(&Changes{paths, diff}, Runtime)
}

func superset(got []string, want ...string) bool {
	for _, name := range want {
		if !slices.Contains(got, name) {
			return false
		}
	}
	return true
}

func TestRuntimeSelection(t *testing.T) {
	for _, item := range []struct {
		paths []string
		diff  string
		want  []string
	}{
		{[]string{"dotfiles/rex/init.lua", "docs/x.md"}, "", []string{"rex"}},
		{[]string{"skills/a/SKILL.md"}, "", []string{"pi", "claude", "antigravity"}},
		{nil, "+version = 'worktrunk 1'\n--- a/config\n", []string{"worktrunk"}},
		{[]string{"scripts/test_x.py"}, "", nil},
	} {
		if got := selected(item.paths, item.diff); !slices.Equal(got, item.want) {
			t.Errorf("%v %q: %v, want %v", item.paths, item.diff, got, item.want)
		}
	}
	// A loomux package or its binary's entry calls for both backends' checks, a backend's own provider for its own.
	for _, shared := range []string{"tools/loomux/internal/dispatch/dispatch.go",
		"tools/loomux/internal/provider/provider.go", "tools/loomux/internal/notify/notify.go",
		"tools/loomux/cmd/loomux/main.go", "tools/loomux/internal/lane/state.go"} {
		if !superset(selected([]string{shared}, ""), "herdr", "rex") {
			t.Errorf("%s", shared)
		}
	}
	if !slices.Contains(selected([]string{"tools/loomux/internal/provider/herdr.go"}, ""), "herdr") ||
		!slices.Contains(selected([]string{"tools/loomux/internal/provider/rex.go"}, ""), "rex") {
		t.Error("a backend's own package")
	}
	if got := RuntimeSummary("main", nil, nil); got != "[verify] No runtime checks selected for paths changed since main" {
		t.Errorf("summary %q", got)
	}
	if got := RuntimeSummary("main", []string{"rex"}, []string{"pi"}); !strings.HasSuffix(got, "passed: rex; skipped (not passing): pi") {
		t.Errorf("summary %q", got)
	}
}

// expectSelected checks each path alone selects want.
func expectSelected(t *testing.T, want []string, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if got := selected([]string{path}, ""); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", path, got, want)
		}
	}
}

var harnessChecks = []string{"pi", "claude", "antigravity"}

// The helper commands left their components' directories for tools/helpers (#174); each still calls for the check its
// former directory did: the shell ones in bin/, the Go ones (#308) by their command and logic packages.
func TestAMovedHelperCallsForTheRuntimeCheckOfItsComponent(t *testing.T) {
	expectSelected(t, []string{"rex"}, "tools/helpers/bin/rex", "tools/helpers/cmd/rex-app-settings/main.go",
		"tools/helpers/internal/rexappsettings/rexappsettings.go")
	expectSelected(t, []string{"worktrunk"}, "tools/helpers/cmd/wt-hydrate/main.go",
		"tools/helpers/internal/wthydrate/wthydrate.go")
	expectSelected(t, []string{"worktrunk"}, "tools/helpers/cmd/wt-env/main.go",
		"tools/helpers/internal/wtenv/wtenv.go", "internal/envfiles/envfiles.go")
	expectSelected(t, []string{"pi"}, "tools/helpers/bin/safe-run")
	expectSelected(t, []string{"herdr"}, "tools/helpers/cmd/via-egress/main.go",
		"tools/helpers/internal/viaegress/viaegress.go")
	expectSelected(t, nil, "tools/helpers/bin/agent-aware-ssh-sign")
}

// forge-task left the forge-pr-workflow skill's scripts (tools/forge/lib, #174) for the git component's go sync root
// (#307), which has no runtime probe, as agent-aware-ssh-sign; the skill itself still calls for the checks of the
// harnesses that install it.
func TestForgeTaskIsTheGitComponentsCommandAndCallsForNoHarnessCheck(t *testing.T) {
	expectSelected(t, nil, "tools/forge/cmd/forge-task/main.go", "tools/forge/internal/forgetask/watchdog.go")
	expectSelected(t, harnessChecks, "skills/forge-pr-workflow/SKILL.md")
}

// The memory CLI and its hook left engram/ for tools/engram (#174), then became Go commands (#306): their commands and
// packages (one command, loomem, since #334) call for the checks the Python CLI, launchers and hook did; the skill for
// the harnesses' that copy it; the fake core of the tests and the bench for none.
func TestAMovedEngramSourceCallsForTheRuntimeChecksThatCoverIt(t *testing.T) {
	expectSelected(t, []string{"pi"}, "tools/engram/cmd/loomem/main.go",
		"tools/engram/internal/memory/store.go", "tools/engram/internal/hook/hook.go")
	expectSelected(t, harnessChecks, "skills/engram-memory/SKILL.md")
	expectSelected(t, nil, "tools/engram/internal/fakecore/fakecore.go", "tools/engram/unit.toml",
		"tools/engram/bench/measure_engram_recall.py")
}

// The Pi packages left pi/.pi/agent/packages for pi-packages/ (#174): a change to one still calls for the Pi checks.
func TestAMovedPiPackageCallsForThePiRuntimeChecks(t *testing.T) {
	expectSelected(t, []string{"pi"}, "pi-packages/pi-render/index.ts", "pi-packages/pi-gpu/gpu-job.ts",
		"pi-packages/pi-gpu/index.ts", "pi-packages/pi-loomatic-core/rex-status.ts",
		"pi-packages/pi-engram-memory/extensions/engram.ts")
}

// tools/mux became the Go unit tools/loomux (#310): the binary's entry and the packages lane and loomux-job import call
// for Pi's check too, the other packages for both backends', the Herdr plugins for Herdr's; git-ff-default's package,
// the provider fakes, the example routing table and the unit's documentation for none
// (test_verify.py::test_a_loomux_source_calls_for_the_runtime_checks_that_cover_it).
func TestALoomuxSourceCallsForTheRuntimeChecksThatCoverIt(t *testing.T) {
	expectSelected(t, []string{"pi", "herdr", "rex"}, "tools/loomux/cmd/loomux/main.go",
		"tools/loomux/internal/lane/state.go", "tools/loomux/internal/job/core.go",
		"tools/loomux/internal/dispatch/dispatch.go", "tools/loomux/internal/entries/herdr_job.go",
		"tools/loomux/internal/shared/rename.go")
	expectSelected(t, []string{"herdr", "rex"}, "tools/loomux/internal/notify/notify.go",
		"tools/loomux/internal/smoke/smoke.go", "tools/loomux/internal/autoname/autoname.go")
	expectSelected(t, []string{"herdr"}, "tools/loomux/herdr-plugins/laneguard/herdr-plugin.toml",
		"tools/loomux/herdr-plugins/autoname/herdr-plugin.toml")
	expectSelected(t, []string{"pi", "claude", "herdr", "antigravity", "rex"}, "skills/orchestration/SKILL.md")
	expectSelected(t, nil, "tools/loomux/internal/gitff/users.go", "tools/loomux/internal/fakes/provider.go",
		"tools/loomux/internal/fakecli/main.go", "tools/loomux/routing.example.toml", "tools/loomux/README.md",
		"tools/loomux/unit.toml")
}

// loomux's and engram's pyjson copies became the shared package internal/jsonvalue: a change to it calls for the
// checks a change to either copy did (Pi's for both, both backends' for loomux's).
func TestTheSharedJSONValuesPackageCallsForTheChecksOfTheCopiesItReplaced(t *testing.T) {
	expectSelected(t, []string{"pi", "herdr", "rex"}, "internal/jsonvalue/jsonvalue.go", "internal/jsonvalue/ops.go",
		"internal/jsonvalue/loads.go")
}

// The configuration trees left claude/, worktrunk/, herdr/, antigravity/ and rex/ for dotfiles/<tool> (#174); each
// still calls for the check its former path did, the trees no check covers and the moved tests for none.
func TestAMovedDotfilesTreeCallsForTheRuntimeChecksThatCoverIt(t *testing.T) {
	expectSelected(t, []string{"claude"}, "dotfiles/claude/.claude/settings.json")
	expectSelected(t, []string{"worktrunk"}, "dotfiles/worktrunk/.config/worktrunk/config.toml")
	expectSelected(t, []string{"herdr"}, "dotfiles/herdr/.config/herdr/config.toml")
	expectSelected(t, []string{"antigravity"}, "dotfiles/antigravity/.gemini/antigravity-cli/settings.json")
	expectSelected(t, []string{"rex"}, "dotfiles/rex/.config/rex/init.lua")
	expectSelected(t, nil, "dotfiles/zsh/.zshrc", "dotfiles/codex/.codex/config.toml", "dotfiles/nvim/.config/nvim/init.lua",
		"tests/dotfiles/zsh_startup_test.go")
}

// The Pi configuration left pi/ for dotfiles/pi, its provenance and project resources for skills/ (#174); each still
// calls for the Pi checks its former path did.
func TestTheMovedPiConfigurationCallsForThePiRuntimeChecks(t *testing.T) {
	expectSelected(t, []string{"pi"}, "dotfiles/pi/.pi/agent/settings.json", "dotfiles/pi/.pi/agent/models.json",
		"dotfiles/pi/.config/rpiv-ask-user-question/config.json")
	for _, path := range []string{"skills/PROVENANCE.md", "skills/project-resources/README.md"} {
		if !slices.Contains(selected([]string{path}, ""), "pi") {
			t.Errorf("%s", path)
		}
	}
}

// The installer is Go (tools/installer, #311) and its Go probes are in its checks package; each of its packages
// still calls for the checks its Python module did (the Python's test of the scripts/ -> installer/ move), the entry
// point, the forwarding stub and the installer's tests for none.
func TestAMovedInstallerSourceCallsForTheRuntimeChecksThatCoverIt(t *testing.T) {
	e := "tools/installer/internal/"
	expectSelected(t, []string{"claude"}, e+"claudecfg/claudecfg.go", e+"checks/claude.go")
	expectSelected(t, []string{"pi"}, e+"picfg/picfg.go", "installer/checks/check_pi_packages.mjs")
	expectSelected(t, []string{"worktrunk"}, e+"worktrunkcfg/worktrunkcfg.go", e+"checks/worktrunk.go")
	expectSelected(t, []string{"antigravity"}, e+"antigravitycfg/antigravitycfg.go", e+"checks/antigravity.go")
	expectSelected(t, []string{"rex"}, e+"rexagents/rexagents.go", e+"checks/rex.go")
	expectSelected(t, harnessChecks, e+"skills/skills.go")
	expectSelected(t, []string{"pi", "claude", "worktrunk", "herdr", "antigravity", "rex"}, e+"hconfig/hconfig.go")
	expectSelected(t, []string{"herdr"}, e+"checks/provider.go")
	expectSelected(t, nil, "installer/sync", "installer/sync.py", e+"app/app_test.go", "tools/installer/unit.toml")
}

// test_the_provider_smokes_checkout_loomux_calls_for_its_runtime_and_live_probes: the provider smoke and the checkout's
// loomux build (#310; checks/provider.go since #311): a change to it alone calls for the Herdr runtime probe and both
// backends' live smokes.
func TestTheProviderSmokesCheckoutLoomuxCallsForItsRuntimeAndLiveProbes(t *testing.T) {
	path := "tools/installer/internal/checks/provider.go"
	expectSelected(t, []string{"herdr"}, path)
	if got := Selected(&Changes{Paths: []string{path}}, LiveTable()); !slices.Equal(got, []string{"herdr", "rex"}) {
		t.Errorf("live: %v", got)
	}
}

// checks/live.go holds the Claude auth and the Pi credential probes: a change to it alone calls for both live probes
// (#331 review: the Python's installer/checks/check_pi_ prefix selected pi).
func TestTheLiveProbesFileCallsForClaudeAndPi(t *testing.T) {
	path := "tools/installer/internal/checks/live.go"
	if got := Selected(&Changes{Paths: []string{path}}, LiveTable()); !slices.Equal(got, []string{"pi", "claude"}) {
		t.Errorf("live: %v", got)
	}
}

// fable-b #14: substring matching must not select rex/herdr for unrelated words containing them.
func TestSelectedUsesWordBoundariesForManifestDiff(t *testing.T) {
	for diff, want := range map[string][]string{"+package = 'rexml'\n+description = 'superherdr'\n": nil,
		"+[dependencies.rex]\n": {"rex"}, "+version = 'worktrunk 1'\n": {"worktrunk"}} {
		if got := selected(nil, diff); !slices.Equal(got, want) {
			t.Errorf("%q: %v", diff, got)
		}
	}
}

// carbon-b F12: harness_config.py is imported by harness installers and must trigger runtime checks; the harness
// package (the registry, #239) is imported by every harness installer, as harness_config.py is.
func TestSelectedIncludesHarnessConfigAndRegistryRuntimeChecks(t *testing.T) {
	if got := selected([]string{"tools/installer/internal/hconfig/hconfig.go"}, ""); !superset(got, "claude", "antigravity", "worktrunk") {
		t.Errorf("harness_config: %v", got)
	}
	if got := selected([]string{"tools/installer/internal/harness/registry.go"}, ""); !superset(got,
		"pi", "claude", "worktrunk", "herdr", "antigravity", "rex") {
		t.Errorf("registry: %v", got)
	}
}

// #334: verify reports the Engram hook lines still running agent-memory-hook (refused by loomem since v0.4.0) and the
// hook files it could not check; else, on a home that has the engram-memory component, that loomem is not built or
// that the lines are rewritten; on any other home nothing.
func TestVerifyReportsWhetherTheEngramHookLinesAreRewritten(t *testing.T) {
	v := newVerifyRun(t, "/repo")
	v.deps.PinnedClaude = func() (bool, string) { return false, "absent" }
	report := func() []string {
		_, out := runMain(v.deps)
		var found []string
		for _, line := range lines(out) {
			if strings.Contains(line, "Engram hook lines") {
				found = append(found, line)
			}
		}
		return found
	}
	if got := report(); len(got) != 0 {
		t.Fatalf("a home without the component: %q", got)
	}
	hook := filepath.Join(v.home, ".local/bin/agent-memory-hook")
	former := py.NewObject("hooks", py.NewObject("SessionStart", []any{py.NewObject("hooks", []any{py.NewObject(
		"type", "command", "command", "[ -x '"+hook+"' ] || exit 2; '"+hook+"' codex", "timeout", int64(30))})}))
	path := filepath.Join(v.home, ".codex/hooks.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(py.MustDumps(former, py.DumpOptions{})), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := report(); len(got) != 1 || !strings.HasPrefix(got[0],
		"[verify] Engram hook lines still running agent-memory-hook: Codex (") {
		t.Fatalf("a former line: %q", got)
	}
	command, err := engramcfg.HookCommand(v.home, "codex")
	if err != nil {
		t.Fatal(err)
	}
	current := py.NewObject("hooks", py.NewObject("SessionStart", []any{py.NewObject("hooks", []any{py.NewObject(
		"type", "command", "command", command, "timeout", int64(30))})}))
	if err := os.WriteFile(path, []byte(py.MustDumps(current, py.DumpOptions{})), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := report(); len(got) != 0 {
		t.Fatalf("rewritten, no record: %q", got)
	}
	v.record(components("engram-memory"))
	// Rewritten lines whose loomem is not built yet inject no recall: never reported rewritten.
	loomem := filepath.Join(v.home, ".local/bin/loomem")
	if got := report(); len(got) != 1 || !strings.HasPrefix(got[0], "[verify] Engram hook lines run `loomem hook "+
		"<harness>`, but "+loomem+" is not an executable file (") {
		t.Fatalf("without loomem: %q", got)
	}
	if err := os.MkdirAll(filepath.Dir(loomem), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(loomem, []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := report(); len(got) != 1 || !strings.Contains(got[0], "is not an executable file") {
		t.Fatalf("loomem without x: %q", got)
	}
	if err := os.Chmod(loomem, 0o755); err != nil {
		t.Fatal(err)
	}
	rewritten := []string{"[verify] Engram hook lines: rewritten, none runs agent-memory-hook (they run " +
		"`loomem hook <harness>`)"}
	if got := report(); !slices.Equal(got, rewritten) {
		t.Fatalf("rewritten: %q", got)
	}
	// A hook file it cannot parse or read is not checked: reported, never rewritten.
	claude := filepath.Join(v.home, ".claude/settings.json")
	if err := os.MkdirAll(filepath.Dir(claude), 0o755); err != nil {
		t.Fatal(err)
	}
	unchecked := "[verify] Engram hook lines not checked: Claude Code (unreadable or not valid JSON)"
	for _, body := range []string{`{"hooks": {"SessionStart": [],}}`, "\xff\xfe"} {
		if err := os.WriteFile(claude, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := report(); !slices.Equal(got, []string{unchecked}) {
			t.Fatalf("%q: %q", body, got)
		}
	}
	if err := os.Remove(claude); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(claude, 0o755); err != nil { // unreadable as a file
		t.Fatal(err)
	}
	if got := report(); !slices.Equal(got, []string{unchecked}) {
		t.Fatalf("a directory: %q", got)
	}
	// A former line and an unchecked file: both reported.
	if err := os.WriteFile(path, []byte(py.MustDumps(former, py.DumpOptions{})), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := report(); len(got) != 2 || !strings.Contains(got[0], "still running agent-memory-hook: Codex") ||
		got[1] != unchecked {
		t.Fatalf("former and unchecked: %q", got)
	}
}
