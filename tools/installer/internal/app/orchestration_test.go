package app

// test_orchestration.py: root-only routing, canonical native skill sync and the Codex lane hooks; no CLI runs.

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/codexcfg"
	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

var orchestrationTargets = []string{".agents/skills/orchestration/SKILL.md", ".claude/skills/orchestration/SKILL.md"}

func installComponents(t *testing.T, a *testApp, components ...string) {
	t.Helper()
	if err := a.ApplyInstall(components, true); err != nil {
		t.Fatalf("%v\n%s%s", err, a.out, a.err)
	}
}

func readJSON(t *testing.T, path string) any {
	t.Helper()
	value, err := py.Loads(string(readFile(t, path)))
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func sessionGroup(t *testing.T, home string) *py.Object {
	command, err := hconfig.LaneSessionCommand(home, "codex")
	if err != nil {
		t.Fatal(err)
	}
	return py.NewObject("hooks", []any{py.NewObject("type", "command", "timeout", int64(10), "command", command)})
}

// guardGroup is Codex's lane guard group (#478): PreToolUse, no matcher.
func guardGroup(t *testing.T, home string) *py.Object {
	command, err := hconfig.LaneGuardCommand(home, "codex")
	if err != nil {
		t.Fatal(err)
	}
	return py.NewObject("hooks", []any{py.NewObject("type", "command", "timeout", int64(10), "command", command)})
}

func TestOneCanonicalSkillNativeRealFileTargets(t *testing.T) {
	repo := fixtureRepo(t)
	manifestData := loadManifest(t, repo)
	if !py.Equal(py.Dict(py.Dict(manifestData.Value("components")).Value("orchestration")).Value("kind"),
		"sync_orchestration") {
		t.Fatal("the orchestration component's kind")
	}
	defaults := py.Dict(py.Dict(manifestData.Value("defaults")).Value("components"))
	for _, platform := range []string{"darwin", "linux", "default"} {
		names, _ := py.StringList(defaults.Value(platform))
		if !slices.Contains(names, "orchestration") {
			t.Fatalf("%s defaults lack orchestration", platform)
		}
	}
	home := tempHome(t)
	local := filepath.Join(home, ".claude/skills/orchestration/local-note")
	writeFile(t, local, []byte("local extra"), 0o644)
	claude := `{"hooks": {"UserPromptSubmit": [{"hooks": [{"type": "command", "command": "other-hook"}]}]}}`
	writeFile(t, filepath.Join(home, ".claude/settings.json"), []byte(claude), 0o644)
	mine := py.NewObject("matcher", "^Read$", "hooks", []any{py.NewObject("type", "command", "command", "echo mine")})
	writeFile(t, filepath.Join(home, ".codex/hooks.json"), []byte(py.MustDumps(py.NewObject("hooks",
		py.NewObject("PreToolUse", []any{mine}), "keep", int64(1)), py.DumpOptions{})), 0o644)
	a := newTestApp(t, repo, home, false, nil)
	skill := readFile(t, filepath.Join(repo, "skills/orchestration/SKILL.md"))
	for range 2 {
		installComponents(t, a, "orchestration")
		for _, name := range orchestrationTargets {
			target := filepath.Join(home, name)
			if info, err := os.Lstat(target); err != nil || info.Mode()&os.ModeSymlink != 0 {
				t.Fatalf("%s is a link or missing", name)
			}
			if !bytes.Equal(readFile(t, target), skill) {
				t.Fatalf("%s differs from the skill", name)
			}
		}
	}
	if string(readFile(t, local)) != "local extra" {
		t.Fatal("the local note changed")
	}
	// Claude Code's settings belong to the claude component: this one leaves them as they were.
	if string(readFile(t, filepath.Join(home, ".claude/settings.json"))) != claude {
		t.Fatal("the claude settings changed")
	}
	// Codex keeps its other keys and gains the lane session hook and the lane guard.
	want := py.NewObject("hooks", py.NewObject("PreToolUse", []any{mine, guardGroup(t, home)}, "SessionStart",
		[]any{sessionGroup(t, home)}), "keep", int64(1))
	if got := readJSON(t, filepath.Join(home, ".codex/hooks.json")); !py.Equal(got, want) {
		t.Fatalf("hooks.json %s", py.Repr(got))
	}
	for _, relative := range []string{".pi/agent/skills/orchestration", ".codex/skills/orchestration"} {
		if fileExists(filepath.Join(home, relative)) {
			t.Fatalf("%s exists", relative)
		}
	}
}

func TestMuxSyncsBeforeTheComponentsWhoseHooksRunItsScripts(t *testing.T) {
	if got := SyncOrder([]string{"pi", "claude", "herdr", "orchestration", "mux", "codex"}, nil); got[0] != "mux" {
		t.Fatalf("got %v", got)
	}
	if got := SyncOrder([]string{"pi", "claude"}, nil); !reflect.DeepEqual(got, []string{"pi", "claude"}) {
		t.Fatalf("got %v", got)
	}
	defaults := py.Dict(py.Dict(loadManifest(t, fixtureRepo(t)).Value("defaults")).Value("components"))
	for _, platform := range defaults.Keys() {
		names, _ := py.StringList(defaults.Value(platform))
		for _, hooked := range []string{"codex", "pi", "claude", "orchestration"} {
			if slices.Index(names, "mux") >= slices.Index(names, hooked) {
				t.Fatalf("%s: mux is not before %s", platform, hooked)
			}
		}
	}
}

func TestSharedSyncDryRunWritesNothing(t *testing.T) {
	home := filepath.Join(tempHome(t), "home")
	installComponents(t, newTestApp(t, fixtureRepo(t), home, true, nil), "orchestration")
	if fileExists(home) {
		t.Fatal("a dry run created the home")
	}
}

func TestCodexGetsTheLaneSessionHookOnceBesideOtherSessionStartHooks(t *testing.T) {
	home := tempHome(t)
	herdr := py.NewObject("hooks", []any{py.NewObject("type", "command", "command", "bash herdr-agent-state.sh session")})
	hooks := filepath.Join(home, ".codex/hooks.json")
	writeFile(t, hooks, []byte(py.MustDumps(py.NewObject("hooks", py.NewObject("SessionStart", []any{herdr})),
		py.DumpOptions{})), 0o644)
	a := newTestApp(t, fixtureRepo(t), home, false, nil)
	for range 2 {
		installComponents(t, a, "orchestration")
		groups := py.Dict(py.Dict(readJSON(t, hooks)).Value("hooks")).Value("SessionStart")
		if !py.Equal(groups, []any{herdr, sessionGroup(t, home)}) {
			t.Fatalf("SessionStart %s", py.Repr(groups))
		}
	}
	command, _ := hconfig.LaneSessionCommand(home, "codex")
	if !strings.HasPrefix(command, `[ -n "${LOOMATIC_LANE:-}" ]`) {
		t.Fatal("outside a lane: no python3 starts")
	}
	if !strings.HasSuffix(command, "exit 0") {
		t.Fatal("it records only: never a refusal")
	}
}

func TestStaleCodexOverlayCannotReenableNativeAgents(t *testing.T) {
	home := tempHome(t)
	config := filepath.Join(home, ".codex/config.toml")
	writeFile(t, config, []byte(codexcfg.ManagedMarker+"\n[features]\nmulti_agent=true\nmulti_agent_v2=true\n"), 0o644)
	overlay := filepath.Join(home, ".codex/config.local.toml")
	original := "[features]\nmulti_agent=true\ncollab=true\nmulti_agent_v2=true\n[agents]\nenabled=true\n[env]\nLOCAL_VALUE=\"keep\"\n"
	writeFile(t, overlay, []byte(original), 0o644)
	if _, err := codexcfg.Render(fixtureRepo(t), home, true, false); err != nil {
		t.Fatal(err)
	}
	rendered, err := py.LoadsTOML(string(readFile(t, config)))
	if err != nil {
		t.Fatal(err)
	}
	// #626: agents.enabled and multi_agent_v2 written false, the deprecated multi_agent dropped (never true).
	features, agents := py.Dict(rendered.Value("features")), py.Dict(rendered.Value("agents"))
	if features.Has("multi_agent") || features.Has("collab") || features.Value("multi_agent_v2") != false ||
		agents.Value("enabled") != false {
		t.Fatalf("features %s, agents %s", py.Repr(features), py.Repr(agents))
	}
	if !py.Equal(py.Dict(rendered.Value("env")).Value("LOCAL_VALUE"), "keep") {
		t.Fatal("the overlay's env was lost")
	}
	if string(readFile(t, overlay)) != original {
		t.Fatal("the overlay changed")
	}
}

func TestHarnessBaselinesAreRootOnly(t *testing.T) {
	repo := fixtureRepo(t)
	pi := py.Dict(readJSON(t, filepath.Join(repo, "dotfiles/pi/.pi/agent/settings.json")))
	for _, item := range py.Iter(pi.Value("packages")) {
		if strings.Contains(py.Str(item), "subagent") {
			t.Fatalf("a Pi subagent package: %s", py.Str(item))
		}
	}
	claude := py.Dict(readJSON(t, filepath.Join(repo, "dotfiles/claude/.claude/settings.json")))
	deny, _ := py.StringList(py.Dict(claude.Value("permissions")).Value("deny"))
	if !slices.Contains(deny, "Agent") {
		t.Fatal("Claude Code's Agent tool is not denied")
	}
	codex, err := py.LoadsTOML(string(readFile(t, filepath.Join(repo, "dotfiles/codex/.codex/config.toml"))))
	if err != nil {
		t.Fatal(err)
	}
	features, agents := py.Dict(codex.Value("features")), py.Dict(codex.Value("agents"))
	if agents.Value("enabled") != false || features.Value("multi_agent_v2") != false {
		t.Fatal("Codex's native agents are not off")
	}
	if features.Has("multi_agent") {
		t.Fatal("Codex's baseline sets the deprecated features.multi_agent (#626: Codex warns at every start)")
	}
}
