package app

// test_package_lists.py (RetiredDependencyNameTests): [retired.dependencies]: a former dependency name or alias in an
// overlay's [selection] dependencies selects the components that carry its packages now, with one deprecation line
// each; an unknown name still fails closed.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/installer/internal/manifest"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

var formerDependencies = []string{"full", "pandoc", "act", "psql", "redis-cli", "hadolint", "ty", "bash", "1password-cli", "dive"}

func realManifest(t *testing.T) *py.Object {
	t.Helper()
	data, err := LoadManifest(filepath.Join(fixtureRepo(t), "installer/manifest.toml"))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func jsonList(names []string) string {
	data, _ := json.Marshal(names)
	return strings.ReplaceAll(string(data), ",", ", ")
}

// retiredOverlay is an overlay under root whose [selection] dependencies are dependencies.
func retiredOverlay(t *testing.T, root string, dependencies []string) string {
	t.Helper()
	overlay := filepath.Join(root, "overlay")
	writeFile(t, filepath.Join(overlay, OverlayManifest), []byte("format = 1\n[selection]\ndependencies = "+jsonList(dependencies)+"\n"), 0o644)
	return overlay
}

// quoted is the names between the first pair of single quotes of each line.
func quoted(lines []string) []string {
	var out []string
	for _, line := range lines {
		out = append(out, strings.Split(line, "'")[1])
	}
	return out
}

func loadRetired(t *testing.T, overlay, home string, data *py.Object) *OverlayPlan {
	t.Helper()
	plan, err := LoadOverlay(overlay, home, "", noEnv, CatalogOf(data))
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestAnOverlayNamingFormerDependenciesLoadsAndSelectsTheirComponents(t *testing.T) {
	data, root := realManifest(t), tempHome(t)
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	overlay := retiredOverlay(t, root, formerDependencies)
	plan := loadRetired(t, overlay, home, data)
	// full, no alias any more, selects the agent toolbelt, browser-debug, git, herdr, nvim, the toolkit and zsh; each
	// opt-in tool its own component (kept apart from the components the overlay lists, none here).
	retired := append([]string{"agent-shell", "browser-debug", "git", "herdr", "nvim", "toolkit", "zsh"}, formerDependencies[1:]...)
	if len(plan.Selection.Components) != 0 || !slices.Equal(plan.Selection.RetiredComponents, retired) {
		t.Errorf("selection %v %v", plan.Selection.Components, plan.Selection.RetiredComponents)
	}
	var out, errs bytes.Buffer
	a, err := New(fixtureRepo(t), home, data, true, Deps{Stdout: &out, Stderr: &errs, Environ: []string{"HOME=" + home}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.SetOverlay(overlay, ""); err != nil {
		t.Fatal(err)
	}
	components := a.AddOverlaySelection([]string{"git"}, false, false)
	if want := append([]string{"git", "agent-shell", "browser-debug", "herdr", "nvim", "toolkit", "zsh"}, formerDependencies[1:]...); !slices.Equal(components, want) {
		t.Errorf("components %v", components)
	}
	// One deprecation line per former name, on stderr, naming the new spelling.
	notices := strings.Split(strings.TrimRight(errs.String(), "\n"), "\n")
	if !slices.Equal(quoted(notices), formerDependencies) {
		t.Fatalf("notices %q", notices)
	}
	// full is no alias any more: the line names its carriers and says to drop it.
	if notices[0] != "[bootstrap] Deprecated: overlay: [selection] dependencies: 'full' is no longer a dependency: the package lists install "+
		"it with the components agent-shell, browser-debug, git, herdr, nvim, toolkit, zsh (docs/package-sources.md, \"Package sources\"), "+
		"selected instead; name agent-shell, browser-debug, git, herdr, nvim, toolkit, zsh in [selection] components and drop 'full'" ||
		!strings.Contains(notices[1], "name pandoc in [selection] components and drop 'pandoc'") {
		t.Errorf("notices %q", notices[:2])
	}
}

// An owner's overlay written before the move: the former aliases, single tools and semgrep still load, each with one
// deprecation line, and select their carriers.
func TestAnOverlayNamingTheFormerToolbeltLoadsAndSelectsAgentShell(t *testing.T) {
	data, root := realManifest(t), tempHome(t)
	former := []string{"full", "agent-checks", "agent-search", "uv", "gh", "semgrep", "pandoc"}
	plan := loadRetired(t, retiredOverlay(t, root, former), root, data)
	deprecations := plan.Selection.Deprecations()
	if len(plan.Selection.Components) != 0 || !slices.Equal(plan.Selection.RetiredComponents, []string{"agent-shell", "browser-debug", "git",
		"herdr", "nvim", "toolkit", "zsh", "semgrep", "pandoc"}) || !slices.Equal(quoted(deprecations), former) ||
		!strings.Contains(deprecations[3], "'uv' is no longer a dependency: the package lists install it with the component agent-shell") {
		t.Errorf("selection %v: %q", plan.Selection.RetiredComponents, deprecations)
	}
}

// Node moved to mise (#171, 8a; F7): nvm, curl, pi-coding-agent and playwright-cli still load, one line each.
func TestAnOverlayNamingNvmAndTheNpmClisSelectsTheirCarriers(t *testing.T) {
	data, root := realManifest(t), tempHome(t)
	former := []string{"nvm", "curl", "pi-coding-agent", "playwright-cli"}
	plan := loadRetired(t, retiredOverlay(t, root, former), root, data)
	deprecations := plan.Selection.Deprecations()
	if len(plan.Selection.Components) != 0 || !slices.Equal(plan.Selection.RetiredComponents, []string{"pi", "nvim", "browser-debug"}) ||
		!slices.Equal(quoted(deprecations), former) || !strings.Contains(deprecations[3], "'playwright-cli' is no longer a dependency: the "+
		"package lists install it with the component browser-debug") {
		t.Errorf("selection %v: %q", plan.Selection.RetiredComponents, deprecations)
	}
}

// A full overlay selection (#171): many components and former dependency names, full among them.
func TestAFullOverlaySelectionWithRetiredNamesStillLoads(t *testing.T) {
	data, root := realManifest(t), tempHome(t)
	components := []string{"herdr-app", "colab-llm", "vast-llm", "azure-llm", "discord", "kubernetes-azure", "posting", "lazydocker", "harlequin",
		"browser-debug", "semgrep", "nvim", "ssh"}
	dependencies := []string{"full", "semgrep", "lsp-go", "lsp-rust", "lsp-terraform", "lsp-sql", "lsp-tailwind", "pandoc", "act", "psql",
		"redis-cli", "hadolint", "ty", "bash", "tfswitch", "1password-cli", "dive"}
	overlay := filepath.Join(root, "overlay")
	writeFile(t, filepath.Join(overlay, OverlayManifest), []byte("format = 1\n[selection]\ncomponents = "+jsonList(components)+
		"\ndependencies = "+jsonList(dependencies)+"\n"), 0o644)
	plan := loadRetired(t, overlay, root, data)
	retired := plan.Selection.RetiredComponents
	if !slices.Equal(plan.Selection.Components, components) || !slices.Contains(retired, "browser-debug") || !slices.Contains(retired, "git") ||
		!slices.Contains(retired, "zsh") || len(plan.Selection.Deprecations()) != len(dependencies) {
		t.Errorf("selection %v %v", plan.Selection.Components, retired)
	}
}

func TestAnUnknownOrRemovedNameStillFailsClosed(t *testing.T) {
	data := realManifest(t)
	for name, expected := range map[string]string{"no-such-tool": "unknown 'no-such-tool'", "chafa": "'chafa' was removed from Loomatic"} {
		root := tempHome(t)
		_, err := LoadOverlay(retiredOverlay(t, root, []string{"dive", name}), root, "", noEnv, CatalogOf(data))
		if err == nil || !strings.Contains(err.Error(), expected) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The runtime policy (#255): the tfswitch component is gone. An overlay's former dependency name tfswitch still loads,
// selecting nothing, with one line saying to drop it; the component name fails closed, naming its "Retired" section.
func TestTfswitchIsRetiredItsDependencyNameSelectsNothingAndItsComponentNameFailsClosed(t *testing.T) {
	data, root := realManifest(t), tempHome(t)
	plan := loadRetired(t, retiredOverlay(t, root, []string{"dive", "tfswitch"}), root, data)
	deprecations := plan.Selection.Deprecations()
	if len(plan.Selection.Components) != 0 || !slices.Equal(plan.Selection.RetiredComponents, []string{"dive"}) || len(deprecations) != 2 ||
		deprecations[1] != "overlay: [selection] dependencies: 'tfswitch' is no longer a dependency: it is a documented manual step now "+
			"(docs/package-sources.md, \"Package sources\"), so nothing is selected for it; drop it" {
		t.Errorf("selection %v: %q", plan.Selection.RetiredComponents, deprecations)
	}
	writeFile(t, filepath.Join(root, "overlay", OverlayManifest), []byte("format = 1\n[selection]\ncomponents = [\"dive\", \"tfswitch\"]\n"), 0o644)
	_, err := LoadOverlay(filepath.Join(root, "overlay"), root, "", noEnv, CatalogOf(data))
	if err == nil || !strings.Contains(err.Error(), "[selection] components: 'tfswitch' was removed from Loomatic (docs/cleanup.md, "+
		"\"Retired: tfswitch\"); drop it from the overlay selection") {
		t.Errorf("component refusal %v", err)
	}
}

func TestAHomeThatInstalledTheFormerDependenciesHasTheirComponent(t *testing.T) {
	data := realManifest(t)
	toolkit := []string{"bat", "btop", "watch", "direnv", "tree", "pv", "gitleaks", "lazygit"}
	toolbelt := []string{"uv", "yq", "shellcheck", "shfmt", "actionlint", "ast-grep", "glab", "ripgrep", "fd", "fzf", "jq", "gh", "timeout", "yamllint"}
	for _, item := range []struct{ dependencies, expected []string }{
		{append(slices.Clone(toolkit), "dive", "git"), []string{"toolkit", "dive"}},
		// The former agent toolbelt and semgrep, as every harness install recorded them.
		{append(slices.Clone(toolbelt), "semgrep", "git"), []string{"agent-shell", "semgrep"}},
		// lazygit alone (nvim's) is not the toolkit.
		{[]string{"lazygit", "git"}, nil},
	} {
		home := tempHome(t)
		writeFile(t, filepath.Join(home, ".local/state/loomatic/installed.json"), []byte(`{"format": 1, "components": ["git"], "dependencies": `+
			jsonList(item.dependencies)+"}"), 0o644)
		a, err := New(fixtureRepo(t), home, data, true, Deps{Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}, Environ: []string{"HOME=" + home}})
		if err != nil {
			t.Fatal(err)
		}
		if got, err := a.InstalledOptInComponents(nil); err != nil || !slices.Equal(got, item.expected) {
			t.Errorf("%v: %v %v", item.dependencies, got, err)
		}
	}
}

// A current dependency or alias under a retired name cannot happen any more: the tables are refused whole (#239).
func TestTheManifestRefusesAnInconsistentRetiredEntry(t *testing.T) {
	data := realManifest(t)
	py.Dict(py.Get(data.Value("retired"), "dependencies")).Set("gone", []any{"no-such-component"})
	if !slices.ContainsFunc(manifest.Validate(data), func(issue string) bool { return strings.HasPrefix(issue, "retired.dependencies.gone") }) {
		t.Errorf("issues %v", manifest.Validate(data))
	}
	data = realManifest(t)
	py.Dict(py.Get(data.Value("retired"), "dependencies")).Delete("dive") // dive adopts a name nothing maps to it
	if !slices.ContainsFunc(manifest.Validate(data), func(issue string) bool { return strings.HasPrefix(issue, "components.dive.adopts_dependencies") }) {
		t.Errorf("issues %v", manifest.Validate(data))
	}
}
