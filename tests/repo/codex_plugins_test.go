package repo

// test_codex_plugins.py's twin for the source half of check_codex_plugins.py (configured_plugins and
// validate_source_ownership): the portable baseline keeps plugins and apps off, launches no global MCP server, keeps
// its plugin set and disabled-plugin policy, and the runtime skills shadow neither each other nor a plugin-owned
// name. Its runtime half (installed plugins, marketplaces, feature flags, plugin skill files) stays with the Python
// tool the installer's verify runs (tests/repo/check_codex_plugins.py), whose own tests keep it until it is ported.

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var (
	disabledPlugins        = []string{"template-creator@openai-primary-runtime"}
	pluginOwnedSourceNames = []string{"gh-address-comments", "gh-fix-ci", "github", "yeet"}
	baselinePlugins        = []string{"code-review@openai-bundled", "github@openai-curated-remote"}
)

// configuredPlugins is the plugin choices a machine gets once its overlay turns features.plugins back on (sorted),
// or the first rule the baseline breaks.
func configuredPlugins(t testing.TB, root string) ([]string, error) {
	t.Helper()
	config := tomlText(t, readFile(t, filepath.Join(root, codexDir, "config.toml")), "config.toml")
	features, isTable := config["features"].(map[string]any)
	for _, feature := range []string{"plugins", "apps"} {
		if value, ok := features[feature].(bool); !isTable || !ok || value {
			return nil, fmt.Errorf("Portable baseline must keep features.%s = false (re-enable per machine in config.local.toml)", feature)
		}
	}
	if servers, ok := config["mcp_servers"]; ok {
		if table, isTable := servers.(map[string]any); !isTable || len(table) > 0 {
			return nil, errors.New("Portable baseline must not launch global MCP servers ([mcp_servers] must be empty)")
		}
	}
	plugins := map[string]any{}
	if value, ok := config["plugins"]; ok {
		if plugins, ok = value.(map[string]any); !ok {
			return nil, errors.New("Portable baseline [plugins] must be a table")
		}
	}
	for _, id := range slices.Sorted(maps.Keys(plugins)) {
		if settings, ok := plugins[id].(map[string]any); ok {
			if _, has := settings["mcp_servers"]; has {
				return nil, fmt.Errorf("%s: plugin-provided MCP policy must be reviewed before adding baseline mcp_servers overrides", id)
			}
		}
	}
	var enabled []string
	for id, settings := range plugins {
		if table, ok := settings.(map[string]any); ok && table["enabled"] == true {
			enabled = append(enabled, id)
		}
	}
	slices.Sort(enabled)
	if !slices.Equal(enabled, baselinePlugins) {
		return nil, fmt.Errorf("Portable baseline plugin set drifted: %v", enabled)
	}
	for _, id := range []string{"sites@openai-curated-remote", "work-pets@openai-curated-remote"} {
		if _, ok := plugins[id]; ok {
			return nil, fmt.Errorf("Stock plugin has a portable override: %s", id)
		}
	}
	for _, id := range disabledPlugins {
		if table, _ := plugins[id].(map[string]any); table["enabled"] != false {
			return nil, fmt.Errorf("Persistent disabled-plugin policy missing: %s", id)
		}
	}
	return enabled, nil
}

// sourceOwnershipProblem is why the runtime skills of dirs shadow each other or a plugin-owned name, or "".
func sourceOwnershipProblem(dirs []string) string {
	owners := map[string][]string{}
	var order []string
	for _, dir := range dirs {
		name := exposedSkillName(filepath.Join(dir, "SKILL.md"), filepath.Base(dir))
		if _, seen := owners[name]; !seen {
			order = append(order, name)
		}
		owners[name] = append(owners[name], filepath.Base(dir))
	}
	var collisions []string
	for _, name := range order {
		if len(owners[name]) > 1 {
			collisions = append(collisions, fmt.Sprintf("'%s': ['%s']", name, strings.Join(owners[name], "', '")))
		}
	}
	if len(collisions) > 0 {
		return "Repository exposed-name collisions: {" + strings.Join(collisions, ", ") + "}"
	}
	var owned []string
	for _, name := range pluginOwnedSourceNames {
		if _, ok := owners[name]; ok {
			owned = append(owned, name)
		}
	}
	if len(owned) > 0 {
		return "Runtime skills reuse GitHub plugin-owned names: " + strings.Join(owned, ", ")
	}
	return ""
}

func TestBaselineLaunchesNoGlobalMCPServer(t *testing.T) {
	// The live invariant of the retired check_codex_mcp.py: an empty [mcp_servers] and no plugin overrides.
	baseline := readRepo(t, codexDir+"/config.toml")
	root := t.TempDir()
	config := filepath.Join(root, codexDir, "config.toml")
	writeFile(t, config, baseline)
	if _, err := configuredPlugins(t, root); err != nil {
		t.Fatal(err)
	}
	for _, check := range [][2]string{{"\n[mcp_servers.fixture]\ncommand = \"fixture\"\n", "global MCP servers"},
		{"\n[plugins.\"github@openai-curated-remote\".mcp_servers.fixture]\nenabled = true\n", "plugin-provided MCP policy"}} {
		writeFile(t, config, baseline+check[0])
		if _, err := configuredPlugins(t, root); err == nil || !strings.Contains(err.Error(), check[1]) {
			t.Errorf("%q: %v", check[0], err)
		}
	}
}

func TestBaselineKeepsPluginsAndAppsOff(t *testing.T) {
	root := t.TempDir()
	text := strings.ReplaceAll(readRepo(t, codexDir+"/config.toml"), "apps = false", "apps = true")
	writeFile(t, filepath.Join(root, codexDir, "config.toml"), text)
	if _, err := configuredPlugins(t, root); err == nil || !strings.Contains(err.Error(), "features.apps = false") {
		t.Errorf("apps on: %v", err)
	}
}

func TestRepositoryPluginBaseline(t *testing.T) {
	enabled, err := configuredPlugins(t, repoRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(enabled, baselinePlugins) {
		t.Errorf("enabled: %v", enabled)
	}
}

func TestRepositorySkillOwnership(t *testing.T) {
	if problem := sourceOwnershipProblem(selectedSkillDirs(t, repoRoot(t))); problem != "" {
		t.Error(problem)
	}
}

func TestSourceOwnershipRejectsCollisionsAndPluginOwnedNames(t *testing.T) {
	root := t.TempDir()
	var dirs []string
	for _, skill := range [][2]string{{"alpha", "alpha"}, {"beta", "alpha"}, {"yeet", "yeet"}} {
		if err := os.Mkdir(filepath.Join(root, skill[0]), 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(root, skill[0], "SKILL.md"), "---\nname: "+skill[1]+"\n---\n")
		dirs = append(dirs, filepath.Join(root, skill[0]))
	}
	if got := sourceOwnershipProblem(dirs[:2]); !strings.Contains(got, "exposed-name collisions: {'alpha': ['alpha', 'beta']}") {
		t.Errorf("collisions: %q", got)
	}
	if got := sourceOwnershipProblem(dirs[2:]); !strings.Contains(got, "plugin-owned names: yeet") {
		t.Errorf("plugin-owned: %q", got)
	}
}
