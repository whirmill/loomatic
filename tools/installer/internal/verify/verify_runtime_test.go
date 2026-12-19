package verify

// test_verify.py (its runtime_checks, run and changed_paths cases): the probes a change selects, skipped runtimes,
// the live probes' selection and their terminal guard, the retry, and the changed paths from git.

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
)

func expectChecks(t *testing.T, v *verifyRun, ref string, live bool, passed, skipped []string) {
	t.Helper()
	gotPassed, gotSkipped := v.checks(ref, live)
	if !slices.Equal(gotPassed, passed) || !slices.Equal(gotSkipped, skipped) {
		t.Errorf("passed %v skipped %v, want %v %v", gotPassed, gotSkipped, passed, skipped)
	}
}

func contains(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(text, part) {
			t.Errorf("missing %q in:\n%s", part, text)
		}
	}
}

func TestASkippedRuntimeIsNeverPassing(t *testing.T) {
	changes(t, []string{"dotfiles/rex/init.lua", "dotfiles/worktrunk/x"}, "")
	v := newVerifyRun(t, "/repo", "wt")
	expectChecks(t, v, "main", false, []string{"worktrunk"}, []string{"rex"})
	if got := v.scripts(); !slices.Equal(got, []string{"check_worktrunk_runtime.py"}) {
		t.Errorf("ran %v", got)
	}
	contains(t, v.out.String(), "rex runtime check: rex is not installed")
}

// VL-1: the offline Herdr drift check may retain the component's ordinary coverage, but the provider smoke contacts a
// server: it and all account/Codex probes are behind --live.
func TestBareVerifyNeverDispatchesAProviderOrHarnessLiveProbe(t *testing.T) {
	changes(t, []string{"dotfiles/herdr/x"}, "")
	v := newVerifyRun(t, "/repo", "herdr")
	v.checks("main", false)
	for _, script := range v.scripts() {
		if slices.Contains([]string{"check_provider_smoke.py", "check_codex_agents.py", "check_codex_plugins.py",
			"check_codex_skills.py", "check_claude_auth.py", "check_pi_credentials.py"}, script) {
			t.Errorf("bare verify ran %s", script)
		}
	}
}

// guardRun is a run on the fixture repository whose provider terminal guard is check_provider_smoke.py's on the first
// python3 3.11+ (it stays Python): skipped without one.
func guardRun(t *testing.T, commands ...string) (*verifyRun, string) {
	t.Helper()
	python := hconfig.BootstrapPython(os.Getenv("PATH"))
	if python == "" {
		t.Skip("no python3 3.11+: check_provider_smoke.py's terminal guard stays Python")
	}
	repo, err := fixture.FixtureRepo()
	if err != nil {
		t.Fatal(err)
	}
	v := newVerifyRun(t, repo, commands...)
	v.deps.Python = python
	return v, repo
}

func smoke(repo, provider string) [][]string {
	return [][]string{{filepath.Join(repo, "installer/checks/check_provider_smoke.py"), "--provider", provider, "--write"}}
}

// VL-1: --write is deliberate and runs only against the already-selected provider.
func TestLiveRunsTheProviderWriteSmokeForTheRecordedBackendOnly(t *testing.T) {
	v, repo := guardRun(t, "rex", "herdr")
	v.record(components("rex", "mux"))
	v.env("REX_BLOCK=block:01")
	v.deps.PinnedClaude = func() (bool, string) { return false, "absent" }
	v.checks("", true)
	if got := v.probes("check_provider_smoke.py"); !reflect.DeepEqual(got, smoke(repo, "rex")) {
		t.Errorf("provider %v", got)
	}
}

// VL-1: a development home can record both providers, but --write must not dispatch to the other terminal.
func TestLiveRunsOnlyTheRexWriteSmokeWhenBothAreInstalledInARexTerminal(t *testing.T) {
	v, repo := guardRun(t, "rex", "herdr")
	v.record(components("herdr", "mux", "rex"))
	v.env("REX_BLOCK=block:01")
	v.deps.PinnedClaude = func() (bool, string) { return false, "absent" }
	passed, skipped := v.checks("", true)
	if got := v.probes("check_provider_smoke.py"); !reflect.DeepEqual(got, smoke(repo, "rex")) {
		t.Errorf("provider %v", got)
	}
	if !slices.Contains(passed, "rex live") || !slices.Contains(skipped, "herdr live") {
		t.Errorf("passed %v skipped %v", passed, skipped)
	}
	contains(t, v.out.String(), "Skipped herdr live check: not in a Herdr pane")
}

func TestLiveRunsOnlyTheHerdrWriteSmokeWhenBothAreInstalledInAHerdrPane(t *testing.T) {
	for name, terminal := range map[string][]string{"herdr-pane": {"HERDR_PANE_ID=w1:p1"},
		"herdr-pane-with-inherited-rex": {"HERDR_PANE_ID=w1:p1", "REX_BLOCK=block:01"}} {
		t.Run(name, func(t *testing.T) {
			v, repo := guardRun(t, "rex", "herdr")
			v.record(components("herdr", "mux", "rex"))
			v.env(terminal...)
			v.deps.PinnedClaude = func() (bool, string) { return false, "absent" }
			passed, skipped := v.checks("", true)
			if got := v.probes("check_provider_smoke.py"); !reflect.DeepEqual(got, smoke(repo, "herdr")) {
				t.Errorf("provider %v", got)
			}
			if !slices.Contains(passed, "herdr live") || !slices.Contains(skipped, "rex live") {
				t.Errorf("passed %v skipped %v", passed, skipped)
			}
			contains(t, v.out.String(), "Skipped rex live check: not in a Rex terminal")
		})
	}
}

func TestLiveTreatsHerdrEnvWithoutAPaneIdAsNotInAHerdrPane(t *testing.T) {
	v, repo := guardRun(t, "rex", "herdr")
	v.record(components("herdr", "mux", "rex"))
	v.env("HERDR_ENV=1", "REX_BLOCK=block:01")
	v.deps.PinnedClaude = func() (bool, string) { return false, "absent" }
	passed, skipped := v.checks("", true)
	if got := v.probes("check_provider_smoke.py"); !reflect.DeepEqual(got, smoke(repo, "rex")) {
		t.Errorf("provider %v", got)
	}
	if !slices.Contains(passed, "rex live") || !slices.Contains(skipped, "herdr live") {
		t.Errorf("passed %v skipped %v", passed, skipped)
	}
	contains(t, v.out.String(), "Skipped herdr live check: not in a Herdr pane (HERDR_PANE_ID is unset)")
}

func TestLiveSkipsBothProviderWriteSmokesWithoutABackendTerminal(t *testing.T) {
	v, _ := guardRun(t, "rex", "herdr")
	v.record(components("herdr", "mux", "rex"))
	v.deps.PinnedClaude = func() (bool, string) { return false, "absent" }
	passed, skipped := v.checks("", true)
	if got := v.probes("check_provider_smoke.py"); len(got) != 0 {
		t.Errorf("provider %v", got)
	}
	if !superset(skipped, "herdr live", "rex live") || slices.Contains(passed, "herdr live") || slices.Contains(passed, "rex live") {
		t.Errorf("passed %v skipped %v", passed, skipped)
	}
	contains(t, v.out.String(), "Skipped herdr live check: not in a Herdr pane", "Skipped rex live check: not in a Rex terminal")
}

// VL-2: an absent local CLI/credential is an explicit skip, not a passing live check and never a login attempt.
func TestLiveSkipsAnInstalledComponentWhenItsLivePrerequisiteIsMissing(t *testing.T) {
	v := newVerifyRun(t, "/repo")
	v.record(components("codex"))
	v.deps.PinnedClaude = func() (bool, string) { return false, "absent" }
	passed, skipped := v.checks("", true)
	if slices.Contains(passed, "codex") || !slices.Contains(skipped, "codex") || len(v.ran) != 0 {
		t.Errorf("passed %v skipped %v ran %v", passed, skipped, v.ran)
	}
	contains(t, v.out.String(), "Skipped codex live check")
}

// VL-4: --changed must not turn an explicit live run into an every-component sweep.
func TestLiveChangedFiltersTheCodexAndProviderProbes(t *testing.T) {
	v, _ := guardRun(t, "claude", "pi", "codex", "herdr", "rex")
	v.record(components("claude", "pi", "codex", "herdr", "rex", "mux"))
	changes(t, []string{"dotfiles/codex/.codex/config.toml", "dotfiles/rex/init.lua"}, "")
	v.env("REX_BLOCK=block:01")
	v.checks("develop", true)
	if got := v.scripts(); !slices.Equal(got, []string{"check_rex_runtime.py", "check_codex_agents.py",
		"check_codex_plugins.py", "check_codex_skills.py", "check_provider_smoke.py"}) {
		t.Errorf("ran %v", got)
	}
}

// GF-1: these are adapters for the former repository CLIs, but only a recorded Codex component may dispatch them.
func TestLiveCodexKeepsTheThreeExistingRuntimeDiagnosticsComponentAware(t *testing.T) {
	v := newVerifyRun(t, "/repo", "codex")
	v.record(components("codex"))
	v.deps.PinnedClaude = func() (bool, string) { return false, "absent" }
	v.checks("", true)
	var codex [][]string
	for _, command := range v.ran {
		if strings.HasPrefix(CheckName(command), "check_codex_") {
			codex = append(codex, argv(command))
		}
	}
	if want := [][]string{{"/repo/installer/checks/check_codex_agents.py", "--runtime-models"},
		{"/repo/installer/checks/check_codex_plugins.py"}, {"/repo/installer/checks/check_codex_skills.py"}}; !reflect.DeepEqual(codex, want) {
		t.Errorf("codex %v", codex)
	}
}

// VL-2: Claude's status JSON and Pi's local credential-presence check are the complete approved scope: no prompt,
// refresh, login or model inference is permitted. Exact argv makes a broadened adapter fail this test.
func TestLiveHarnessAuthChecksUseOnlyTheApprovedNoninteractiveAdapters(t *testing.T) {
	v := newVerifyRun(t, "/repo", "claude", "node", "pi")
	v.record(components("claude", "pi"))
	v.deps.PinnedClaude = func() (bool, string) { return false, "a fake claude" }
	v.checks("", true)
	var auth [][]string
	for _, command := range v.ran {
		if name := CheckName(command); name == "check_claude_auth.py" || name == "check_pi_credentials.py" {
			auth = append(auth, argv(command))
		}
	}
	if want := [][]string{{"/repo/installer/checks/check_claude_auth.py"}, {"/repo/installer/checks/check_pi_credentials.py"}}; !reflect.DeepEqual(auth, want) {
		t.Errorf("auth %v", auth)
	}
}

// A Mac with the rex component's shim but no Rex.app (Herdr may be its backend): skipped, never failed.
func TestRexAsTheShimWithoutRexAppIsSkipped(t *testing.T) {
	changes(t, []string{"dotfiles/rex/init.lua"}, "")
	v := newVerifyRun(t, "/repo", "rex")
	v.deps.MissingRexCLI = func() string { return "the rex on PATH finds no Rex CLI" }
	expectChecks(t, v, "main", false, nil, []string{"rex"})
	if len(v.ran) != 0 {
		t.Errorf("ran %v", v.ran)
	}
	contains(t, v.out.String(), "Skipped check_rex_runtime.py: the rex on PATH finds no Rex CLI")
	// A usable Rex runs the check.
	v.deps.MissingRexCLI = func() string { return "" }
	expectChecks(t, v, "main", false, []string{"rex"}, nil)
	if got := v.scripts(); !slices.Equal(got, []string{"check_rex_runtime.py"}) {
		t.Errorf("ran %v", got)
	}
}

func TestARuntimeCheckIsRetriedOnce(t *testing.T) {
	base := gokit_home(t)
	counter, script := filepath.Join(base, "count"), filepath.Join(base, "check_flaky.py")
	text := "#!/bin/sh\nn=$(cat '" + counter + "' 2>/dev/null || echo 0); n=$((n + 1)); echo \"$n\" > '" + counter +
		"'\n[ \"$n\" -gt 1 ] && exit 0\nexit 3\n"
	if err := os.WriteFile(script, []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	state := &Retries{Enabled: true}
	r := &runner{deps: Deps{Root: base}, retries: state, out: &out, err: &out}
	if err := r.run([]string{"sh", script}, false); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(state.Flaky, []string{"check_flaky.py"}) {
		t.Errorf("flaky %v", state.Flaky)
	}
	if err := os.WriteFile(counter, []byte("-5"), 0o644); err != nil {
		t.Fatal(err)
	}
	r = &runner{deps: Deps{Root: base}, retries: &Retries{Enabled: true}, out: &out, err: &out}
	if err := r.run([]string{"sh", script}, false); err == nil {
		t.Error("a probe failing twice passed")
	}
	contains(t, out.String(), Failed+"check_flaky.py (exit 3)")
}

func gokit_home(t *testing.T) string {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return home
}

func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	command := exec.Command("git", args...)
	command.Dir = dir
	command.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=t",
		"GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid")
	out, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeText(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func changedSince(t *testing.T, repo, ref string) *Changes {
	t.Helper()
	found, err := ChangedPaths(repo, ref)
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// fable-b #14 + carbon-b F12: changed_paths must not split git paths on whitespace.
func TestChangedPathsPreservesPathsWithSpaces(t *testing.T) {
	repo := filepath.Join(gokit_home(t), "repo")
	writeText(t, filepath.Join(repo, "README.md"), "init\n")
	gitRun(t, repo, "init", "-q", "-b", "main")
	gitRun(t, repo, "add", "README.md")
	gitRun(t, repo, "commit", "-qm", "init")
	gitRun(t, repo, "checkout", "-qb", "feat/spaces")
	writeText(t, filepath.Join(repo, "docs/with space.md"), "tracked\n")
	gitRun(t, repo, "add", "docs/with space.md")
	gitRun(t, repo, "commit", "-qm", "add file with space")
	writeText(t, filepath.Join(repo, "docs/untracked space.md"), "untracked\n")
	if got := changedSince(t, repo, "main").Paths; !slices.Equal(got, []string{"docs/untracked space.md", "docs/with space.md"}) {
		t.Errorf("paths %q", got)
	}
}

// #171: the claude and antigravity CLIs' pins live in installer/mise.toml, so its diff names them; a bump there alone
// still calls for their probes.
func TestAHarnessCliPinBumpInMiseTomlCallsForItsProbe(t *testing.T) {
	repo := filepath.Join(gokit_home(t), "repo")
	toml := filepath.Join(repo, "installer/mise.toml")
	original := "[tools]\n\"aqua:anthropics/claude-code\" = \"2.1.341\"\n\"aqua:openai/codex\" = \"0.177.1\"\n\n" +
		"[tools.\"http:antigravity-cli\"]\nversion = \"1.5.28\"\nplatforms = { linux-x64 = { url = " +
		"\"https://storage.googleapis.com/antigravity-public/antigravity-cli/1.5.28-1/linux-x64/x.tar.gz\" } }\n"
	writeText(t, toml, original)
	gitRun(t, repo, "init", "-q", "-b", "main")
	gitRun(t, repo, "add", "installer/mise.toml")
	gitRun(t, repo, "commit", "-qm", "init")
	gitRun(t, repo, "checkout", "-qb", "feat/bump")
	writeText(t, toml, strings.NewReplacer("2.1.341", "2.1.342", "1.5.28", "1.5.29").Replace(original))
	found := changedSince(t, repo, "main")
	if !slices.Equal(found.Paths, []string{"installer/mise.toml"}) {
		t.Errorf("paths %v", found.Paths)
	}
	if got := Selected(found, Runtime); !slices.Equal(got, []string{"claude", "antigravity"}) {
		t.Errorf("selected %v: %s", got, found.Diff)
	}
	// Each line alone: Claude's key, and agy's version table (its url names antigravity-cli).
	for diff, want := range map[string][]string{"+\"aqua:anthropics/claude-code\" = \"2.1.342\"\n": {"claude"},
		"+url = \"https://x/antigravity-cli/1.5.29-1/linux-x64/x.tar.gz\"\n": {"antigravity"},
		// A Codex-only bump calls for no probe (Codex has none).
		"+\"aqua:openai/codex\" = \"0.177.2\"\n": nil} {
		if got := selected(nil, diff); !slices.Equal(got, want) {
			t.Errorf("%q: %v", diff, got)
		}
	}
}

// carbon-b F12: on main right after a merge (HEAD == origin/main, clean tree), --changed still selects the merge.
func TestChangedPathsOnMainAfterAMergeSelectsMergeChanges(t *testing.T) {
	base := gokit_home(t)
	origin, repo := filepath.Join(base, "origin.git"), filepath.Join(base, "repo")
	gitRun(t, base, "init", "-q", "--bare", "-b", "main", origin)
	gitRun(t, base, "clone", "-q", origin, repo)
	writeText(t, filepath.Join(repo, "README.md"), "init\n")
	gitRun(t, repo, "add", "README.md")
	gitRun(t, repo, "commit", "-qm", "init")
	gitRun(t, repo, "push", "-q", "origin", "main")
	gitRun(t, repo, "checkout", "-qb", "feat/rex")
	writeText(t, filepath.Join(repo, "dotfiles/rex/init.lua"), "-- rex\n")
	gitRun(t, repo, "add", "dotfiles/rex/init.lua")
	gitRun(t, repo, "commit", "-qm", "touch rex")
	gitRun(t, repo, "checkout", "-q", "main")
	gitRun(t, repo, "merge", "-q", "--no-ff", "feat/rex", "-m", "merge feat/rex")
	gitRun(t, repo, "push", "-q", "origin", "main")
	found := changedSince(t, repo, "origin/main")
	if !slices.Contains(found.Paths, "dotfiles/rex/init.lua") || !slices.Contains(Selected(found, Runtime), "rex") {
		t.Errorf("paths %v", found.Paths)
	}
}

// The herdr and rex pins live in installer/mise.toml (#171): bumping them there calls for their probes; the file's
// other keys call for none.
func TestAPinBumpInMiseTomlCallsForTheRuntimeCheckOfItsTool(t *testing.T) {
	repo := filepath.Join(gokit_home(t), "repo")
	mise := filepath.Join(repo, "installer/mise.toml")
	rexURL := "https://blob.superlogical.com/download/rex/stable/%s/rex-linux-amd64.tar.gz"
	oldURL, newURL := strings.Replace(rexURL, "%s", strings.Repeat("a", 40), 1), strings.Replace(rexURL, "%s", strings.Repeat("b", 40), 1)
	writeText(t, mise, "[tools]\n\"aqua:nektos/act\" = \"0.2.99\"\n\"github:herdrdev/herdr\" = \"0.9.5\"\n\n"+
		"[tools.\"http:rex\"]\nversion = \"1.0.1\"\nplatforms = { linux-x64 = { url = \""+oldURL+"\" } }\n")
	gitRun(t, repo, "init", "-q", "-b", "main")
	gitRun(t, repo, "add", "installer/mise.toml")
	gitRun(t, repo, "commit", "-qm", "init")
	gitRun(t, repo, "checkout", "-qb", "feat/bump")
	// Each bump on top of the previous ones: act's names no probe, herdr's its own, rex's (version and URL) rex's.
	for _, step := range []struct {
		edits  [][2]string
		probes []string
	}{
		{[][2]string{{`"aqua:nektos/act" = "0.2.99"`, `"aqua:nektos/act" = "0.3.0"`}}, nil},
		{[][2]string{{`herdr" = "0.9.5"`, `herdr" = "0.9.6"`}}, []string{"herdr"}},
		{[][2]string{{`version = "1.0.1"`, `version = "1.0.2"`}, {oldURL, newURL}}, []string{"herdr", "rex"}},
	} {
		data, _ := os.ReadFile(mise)
		text := string(data)
		for _, edit := range step.edits {
			text = strings.ReplaceAll(text, edit[0], edit[1])
		}
		writeText(t, mise, text)
		found := changedSince(t, repo, "main")
		if !slices.Equal(found.Paths, []string{"installer/mise.toml"}) {
			t.Errorf("paths %v", found.Paths)
		}
		// Only the pins' lines name a tool: the file's path alone calls for no probe.
		if got := Selected(found, Runtime); !slices.Equal(got, step.probes) {
			t.Errorf("%v: %v: %s", step.edits, got, found.Diff)
		}
	}
}

// One backend per machine (#239): a Rex machine with a herdr on PATH (a former copy) never probes Herdr.
func TestABackendTheInstallRecordDoesNotListIsSkippedNeverFailed(t *testing.T) {
	changes(t, []string{"dotfiles/herdr/x", "dotfiles/rex/init.lua"}, "")
	v := newVerifyRun(t, "/repo", "herdr", "rex")
	v.record(components("mux", "rex", "zsh"))
	expectChecks(t, v, "main", false, []string{"rex"}, []string{"herdr"})
	if got := v.scripts(); !slices.Equal(got, []string{"check_rex_runtime.py"}) {
		t.Errorf("ran %v", got)
	}
	contains(t, v.out.String(), "Skipped herdr runtime check: this home's install record has no herdr backend")
	// A development machine has both: both run.
	v.record(components("herdr", "mux", "rex", "zsh"))
	expectChecks(t, v, "main", false, []string{"herdr", "rex"}, nil)
	// A record with no backend (nothing chose one): neither runs.
	v.record(components("mux", "zsh"))
	expectChecks(t, v, "main", false, nil, []string{"herdr", "rex"})
}

// Its Rex is a manual step, no component: the profile's mux_backend names it, the PATH then decides.
func TestTheAccessOnlyProfileHasRexOnly(t *testing.T) {
	repo, err := fixture.FixtureRepo()
	if err != nil {
		t.Fatal(err)
	}
	changes(t, []string{"dotfiles/herdr/x", "dotfiles/rex/init.lua"}, "")
	v := newVerifyRun(t, repo, "herdr", "rex")
	v.record(components("bash-login", "zsh").Set("profile", "access-only"))
	expectChecks(t, v, "main", false, []string{"rex"}, []string{"herdr"})
	if got := HomeBackends(v.home, repo); !reflect.DeepEqual(got, map[string]bool{"rex": true}) {
		t.Errorf("backends %v", got)
	}
	// No record (no install here): the PATH decides, as before.
	if err := os.Remove(filepath.Join(v.home, ".local/state/loomatic/installed.json")); err != nil {
		t.Fatal(err)
	}
	if got := HomeBackends(v.home, repo); got != nil {
		t.Errorf("backends %v", got)
	}
}

// Stage 15: the herdr component keeps an ordinary probe, its offline part (no server contact).
func TestBareVerifyRunsTheOfflineHerdrCheck(t *testing.T) {
	changes(t, []string{"dotfiles/herdr/x"}, "")
	v := newVerifyRun(t, "/repo", "herdr")
	expectChecks(t, v, "main", false, []string{"herdr"}, nil)
	var got [][]string
	for _, command := range v.ran {
		got = append(got, argv(command))
	}
	if !reflect.DeepEqual(got, [][]string{{"/repo/installer/checks/check_herdr_runtime.py"}}) {
		t.Errorf("ran %v", got)
	}
}

// A harness on PATH that the install record does not select gets no live probe: skipped, named, not passing.
func TestLiveLabelsAndSkipsByRecordComponent(t *testing.T) {
	v := newVerifyRun(t, "/repo", "claude", "codex", "pi")
	v.record(components("claude"))
	v.deps.PinnedClaude = func() (bool, string) { return false, "a fake claude" }
	passed, skipped := v.checks("", true)
	if got := v.scripts(); !slices.Equal(got, []string{"check_claude_auth.py"}) {
		t.Errorf("ran %v", got)
	}
	if !slices.Contains(passed, "claude live") || !superset(skipped, "codex", "pi live") {
		t.Errorf("passed %v skipped %v", passed, skipped)
	}
	contains(t, v.out.String(), "Skipped codex live check: this home's install record does not select the codex component")
}

// Fail closed: without a record nothing says which component this home selected, including its mux backend.
func TestLiveWithoutAnInstallRecordRunsNoLiveProbe(t *testing.T) {
	v := newVerifyRun(t, "/repo", "claude", "codex", "pi", "herdr", "rex")
	v.deps.PinnedClaude = func() (bool, string) { return false, "a fake claude" }
	v.checks("", true)
	if got := v.scripts(); !slices.Equal(got, []string{"check_herdr_runtime.py", "check_rex_runtime.py"}) {
		t.Errorf("ran %v", got)
	}
	contains(t, v.out.String(), "Skipped claude live check: this home has no install record",
		"Skipped herdr live check: this home has no install record", "Skipped rex live check: this home has no install record")
}
