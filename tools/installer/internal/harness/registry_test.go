package harness_test

// test_harness_registry.py: the one harness registry's facts, and the installer tables that are its projections.

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/app"
	"github.com/whirmill/loomatic/tools/installer/internal/billing"
	"github.com/whirmill/loomatic/tools/installer/internal/contracts"
	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
	"github.com/whirmill/loomatic/tools/installer/internal/harness"
	"github.com/whirmill/loomatic/tools/installer/internal/rexagents"
	"github.com/whirmill/loomatic/tools/installer/internal/skills"
)

func equal(t *testing.T, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v\nwant %#v", got, want)
	}
}

func TestEveryHarnessOnceInTheInstallerOrder(t *testing.T) {
	var keys []string
	lanes, targets := map[string]bool{}, map[string]bool{}
	for _, h := range harness.Harnesses {
		keys = append(keys, h.Key)
		lanes[h.LaneKind], targets[h.HerdrTarget] = true, true
		if got, ok := harness.ByKey(h.Key); !ok || got.Key != h.Key {
			t.Fatalf("ByKey(%q) = %v, %v", h.Key, got.Key, ok)
		}
	}
	equal(t, keys, []string{"claude", "codex", "pi", "antigravity"})
	equal(t, len(lanes), len(harness.Harnesses))
	equal(t, len(targets), len(harness.Harnesses))
}

func TestAntigravityKeepsItsThreeNames(t *testing.T) {
	// Owner decision HR-4: the installer key, Herdr's target and the command (mux's lane kind) stay distinct.
	antigravity, _ := harness.ByKey("antigravity")
	equal(t, []string{antigravity.Key, antigravity.HerdrTarget, antigravity.LaneKind},
		[]string{"antigravity", "antigravity-cli", "agy"})
}

func TestEachHarnessHasItsContractAndBaseline(t *testing.T) {
	root, err := fixture.FixtureRepo()
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range harness.Harnesses {
		t.Run(h.Key, func(t *testing.T) {
			for _, path := range []string{"contracts/" + h.Key + ".md", h.Contract, h.SettingsSource} {
				if info, err := os.Stat(filepath.Join(root, path)); err != nil || !info.Mode().IsRegular() {
					t.Fatalf("%s is not a file", path)
				}
			}
			equal(t, filepath.Base(h.Settings), filepath.Base(h.SettingsSource))
		})
	}
}

func TestTheHarnessPackageImportsNoInstallerModule(t *testing.T) {
	// Every harness installer imports it: an installer import here would be a cycle. The Go port's value layer
	// (installer/internal/py, Python's dict and list semantics) is the one allowed: it imports no installer package.
	const installer = "github.com/whirmill/loomatic/installer/"
	for _, directory := range []string{".", "../py"} {
		paths, _ := filepath.Glob(filepath.Join(directory, "*.go"))
		for _, path := range paths {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
			if err != nil {
				t.Fatal(err)
			}
			for _, spec := range file.Imports {
				name, _ := strconv.Unquote(spec.Path.Value)
				if strings.HasPrefix(name, installer) && !(directory == "." && name == installer+"internal/py") {
					t.Fatalf("%s imports %s: no installer package", path, name)
				}
			}
		}
	}
}

func TestContractTables(t *testing.T) {
	committed, installed := map[string]string{}, map[string]string{}
	for _, target := range contracts.Targets() {
		committed[target[0]] = target[1]
	}
	for _, h := range harness.Harnesses {
		installed[h.Key] = h.InstalledContract
	}
	equal(t, committed, map[string]string{"claude": "dotfiles/claude/.claude/CLAUDE.md",
		"codex": "dotfiles/codex/.codex/AGENTS.md", "pi": "dotfiles/pi/.pi/agent/AGENTS.md",
		"antigravity": "dotfiles/antigravity/.gemini/GEMINI.md"})
	equal(t, installed, map[string]string{"claude": ".claude/CLAUDE.md", "codex": ".codex/AGENTS.md",
		"pi": ".pi/agent/AGENTS.md", "antigravity": ".gemini/GEMINI.md"})
}

func TestSkillRoots(t *testing.T) {
	// Codex mirrors whole directories under a receipt: no exact-copy root.
	roots := map[string]string{}
	for _, h := range harness.Harnesses {
		if target := skills.Target(h.Key); target != "" {
			roots[h.Key] = target
		}
	}
	equal(t, roots, map[string]string{"claude": ".claude/skills", "pi": ".pi/agent/skills",
		"antigravity": ".gemini/config/skills"})
}

func TestBillingTables(t *testing.T) {
	equal(t, billing.Harnesses(), []string{"claude", "antigravity"})
	var dependents, codex [][2]string
	for _, target := range app.AllowedTargets {
		switch target.Name {
		case "~/" + billing.Local:
			dependents = target.Dependents
		case "~/.codex/config.local.toml":
			codex = target.Dependents
		}
	}
	equal(t, dependents, [][2]string{{"claude", ".claude/settings.json"},
		{"antigravity", ".gemini/antigravity-cli/settings.json"}})
	equal(t, codex, [][2]string{{"codex", ".codex/config.toml"}})
}

func TestRexAndHerdrTables(t *testing.T) {
	equal(t, rexagents.Agents(), []string{"claude", "codex", "pi"})
	equal(t, rexagents.AntigravityStub, ".gemini/config/skills/rex/SKILL.md")
	equal(t, rexagents.Targets, []string{".claude/skills/rex/SKILL.md", ".claude/settings.json", ".codex/hooks.json",
		".agents/skills/rex/SKILL.md"})
	homes, writes := map[string]string{}, map[string][]string{}
	for _, h := range harness.Harnesses {
		homes[h.HerdrTarget] = h.HerdrHome
		writes[h.HerdrTarget] = h.HerdrWrites
	}
	equal(t, homes, map[string]string{"claude": ".claude", "codex": ".codex", "pi": ".pi/agent",
		"antigravity-cli": ".gemini/config"})
	equal(t, writes, map[string][]string{
		"claude":          {".claude/hooks/herdr-agent-state.sh", ".claude/settings.json"},
		"codex":           {".codex/herdr-agent-state.sh", ".codex/hooks.json", ".codex/config.toml"},
		"pi":              {".pi/agent/extensions/herdr-agent-state.ts"},
		"antigravity-cli": {".gemini/config/hooks/herdr-agent-state.sh", ".gemini/config/hooks.json"},
	})
}

func TestSettingsAndHookFiles(t *testing.T) {
	got := map[string][2]string{}
	for _, h := range harness.Harnesses {
		got[h.Key] = [2]string{h.Settings, h.Hooks}
	}
	equal(t, got, map[string][2]string{"claude": {".claude/settings.json", ".claude/settings.json"},
		"codex": {".codex/config.toml", ".codex/hooks.json"}, "pi": {".pi/agent/settings.json", ""},
		"antigravity": {".gemini/antigravity-cli/settings.json", ".gemini/config/hooks.json"}})
}
