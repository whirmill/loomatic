package codexcfg_test

// test_codex_config_render.py: the Codex config renderer keeps runtime state, app bridges and project trust, resets
// managed drift, and honours the local overlay.

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
	"github.com/whirmill/loomatic/tools/installer/internal/codexcfg"
	"github.com/whirmill/loomatic/tools/installer/internal/fixture"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

var systemSkills = []string{"imagegen", "openai-docs", "skill-creator", "skill-installer"}

func repoRoot(t *testing.T) string {
	root, err := fixture.FixtureRepo()
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func home(t *testing.T) string {
	raw, _ := os.MkdirTemp("", "c")
	t.Cleanup(func() { os.RemoveAll(raw) })
	return raw
}

func write(t *testing.T, path, text string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o777)
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func writeManaged(t *testing.T, home, body string) {
	write(t, filepath.Join(home, ".codex/config.toml"), codexcfg.ManagedMarker+"\n\n"+body)
}

func render(t *testing.T, home string, preserve, dryRun bool) string {
	t.Helper()
	message, err := codexcfg.Render(repoRoot(t), home, preserve, dryRun)
	if err != nil {
		t.Fatal(err)
	}
	return message
}

func load(t *testing.T, path string) *py.Object {
	t.Helper()
	config, err := py.LoadsTOML(read(t, path))
	if err != nil {
		t.Fatal(err)
	}
	return config
}

func config(t *testing.T, home string) *py.Object {
	return load(t, filepath.Join(home, ".codex/config.toml"))
}

func get(value any, keys ...string) any {
	for _, key := range keys {
		object, ok := value.(*py.Object)
		if !ok {
			return nil
		}
		value = object.Value(key)
	}
	return value
}

func ensure(t *testing.T, condition bool, message string) {
	t.Helper()
	if !condition {
		t.Fatal(message)
	}
}

func disabledSkillNames(config *py.Object) map[string]bool {
	out := map[string]bool{}
	for _, entry := range py.Iter(get(config, "skills", "config")) {
		object := py.Dict(entry)
		if object.Has("name") && object.Value("enabled") == false {
			out[py.Str(object.Value("name"))] = true
		}
	}
	return out
}

func TestRuntimeOwnedStateSurvivesManagedRender(t *testing.T) {
	h := home(t)
	hook := `"/home/fixture/.codex/hooks.json:session_start:0:0"`
	writeManaged(t, h, strings.Join([]string{`model = "local-drift"`, "[tui]", `theme = "local-theme"`,
		"screen_reader_detection_done = true", "[tui.model_availability_nux]", `"gpt-6.2-sol" = 2`, "[notice]",
		"hide_rate_limit_model_nudge = true", "[hooks.state." + hook + "]", `trusted_hash = "sha256:fixture"`}, "\n")+"\n")
	render(t, h, false, false)
	c := config(t, h)
	baseline := load(t, filepath.Join(repoRoot(t), "dotfiles/codex/.codex/config.toml"))
	ensure(t, py.Equal(c.Value("model"), baseline.Value("model")), "Managed drift survived render")
	ensure(t, py.Equal(get(c, "tui", "theme"), get(baseline, "tui", "theme")), "Live value overrode a managed TUI setting")
	ensure(t, get(c, "tui", "screen_reader_detection_done") == true, "Render dropped a runtime TUI flag")
	ensure(t, py.Equal(get(c, "tui", "model_availability_nux", "gpt-6.2-sol"), int64(2)), "Render dropped a runtime notice counter")
	ensure(t, get(c, "notice", "hide_rate_limit_model_nudge") == true, "Render dropped a runtime notice flag")
	ensure(t, py.Equal(get(c, "hooks", "state", "/home/fixture/.codex/hooks.json:session_start:0:0", "trusted_hash"), "sha256:fixture"),
		"Render revoked runtime hook trust")
	first := read(t, filepath.Join(h, ".codex/config.toml"))
	render(t, h, false, false)
	ensure(t, first == read(t, filepath.Join(h, ".codex/config.toml")), "Runtime state preservation is not idempotent")
}

func TestAppBridgesUseCurrentState(t *testing.T) {
	h := home(t)
	writeManaged(t, h, strings.Join([]string{"[mcp_servers.node_repl]", `command = "/current/node_repl"`, `args = ["current"]`,
		"[mcp_servers.node_repl.env]", `PIPE = "current"`, "[mcp_servers.computer-use]", `command = "/current/computer"`,
		"enabled = false"}, "\n"))
	overlay := filepath.Join(h, ".codex/config.local.toml")
	write(t, overlay, strings.Join([]string{"[mcp_servers.node_repl]", `command = "/obsolete/node_repl"`, "enabled = false",
		"[mcp_servers.node_repl.env]", `STALE = "obsolete"`, "[mcp_servers.cua_repl]", `command = "/obsolete/app"`, "enabled = false",
		"[mcp_servers.codex_app]", `command = "/obsolete/tools"`, "[mcp_servers.code-review]", `command = "/obsolete/review"`,
		"[mcp_servers.custom]", `command = "custom"`, `env_vars = ["TOKEN_NAME"]`,
		`[plugins."unified-computer-use@openai-bundled"]`, "enabled = true",
		`[plugins."unified-computer-use@openai-bundled".mcp_servers.cua_repl]`, `disabled_tools = ["turn_ended"]`}, "\n")+"\n")
	before := py.Dict(config(t, h).Value("mcp_servers")).Copy()
	render(t, h, false, false)
	c := config(t, h)
	ensure(t, py.Equal(c.Value("mcp_servers"), before.Set("custom", py.NewObject("command", "custom", "env_vars", []any{"TOKEN_NAME"}))),
		"App bridge snapshot was replaced, merged with stale fields, or plugin shadow restored")
	local := load(t, overlay)
	ensure(t, reflect.DeepEqual(py.Dict(local.Value("mcp_servers")).Keys(), []string{"custom"}), "Overlay retained app transport snapshots")
	ensure(t, py.Equal(get(c, "plugins", "unified-computer-use@openai-bundled"), get(local, "plugins", "unified-computer-use@openai-bundled")),
		"User plugin enablement or namespaced tool policy changed")
	first := read(t, filepath.Join(h, ".codex/config.toml")) + read(t, overlay)
	render(t, h, false, false)
	ensure(t, first == read(t, filepath.Join(h, ".codex/config.toml"))+read(t, overlay), "App transport handling is not idempotent")
}

func TestRemovedBridgeIsNotResurrected(t *testing.T) {
	h := home(t)
	writeManaged(t, h, "[mcp_servers.custom]\ncommand = \"custom\"\n")
	write(t, filepath.Join(h, ".codex/config.local.toml"), "[mcp_servers.node_repl]\ncommand = \"old\"\n")
	render(t, h, false, false)
	ensure(t, get(config(t, h), "mcp_servers", "node_repl") == nil, "Removed bridge resurrected from overlay")
}

func TestAppTransportDryRunAndUnmanaged(t *testing.T) {
	h := home(t)
	output, overlay := filepath.Join(h, ".codex/config.toml"), filepath.Join(h, ".codex/config.local.toml")
	write(t, output, "model = \"keep\"\n[mcp_servers.node_repl]\ncommand = \"current\"\n[mcp_servers.cua_repl]\ncommand = \"old\"\nenabled = false\n")
	write(t, overlay, "[mcp_servers.node_repl]\ncommand = \"old\"\n")
	before := read(t, output) + read(t, overlay)
	render(t, h, true, true)
	ensure(t, before == read(t, output)+read(t, overlay), "Dry run changed app transports")
	render(t, h, true, false)
	c := config(t, h)
	c.Delete("skills")
	ensure(t, py.Equal(c, py.NewObject("model", "keep", "mcp_servers", py.NewObject("node_repl", py.NewObject("command", "current")))),
		"Unmanaged repair changed unrelated state or retained plugin shadow")
}

func TestAppCatalogDiscoversOtherPlugins(t *testing.T) {
	h := home(t)
	catalog := filepath.Join(h, "app-marketplace")
	metadata := filepath.Join(catalog, ".agents/plugins/marketplace.json")
	var entries []any
	for _, item := range []struct {
		name       string
		definition any
	}{{"broken", "missing.json"}, {"new-plugin", ".mcp.json"},
		{"inline-plugin", py.NewObject("inline_server", py.NewObject("command", "app"))}} {
		plugin := filepath.Join(catalog, "plugins", item.name)
		write(t, filepath.Join(plugin, ".codex-plugin/plugin.json"), py.MustDumps(py.NewObject("mcpServers", item.definition), py.DumpOptions{}))
		entries = append(entries, py.NewObject("name", item.name, "source", py.NewObject("source", "local", "path", "./plugins/"+item.name)))
		if item.name == "new-plugin" {
			write(t, filepath.Join(plugin, ".mcp.json"), `{"mcpServers": {"new_server": {"command": "app"}}}`)
		}
	}
	write(t, metadata, py.MustDumps(py.NewObject("name", "openai-bundled", "plugins", entries), py.DumpOptions{}))
	overlay := filepath.Join(h, ".codex/config.local.toml")
	body := strings.Join([]string{"[marketplaces.openai-bundled]", `source_type = "local"`, "source = " + py.MustDumps(catalog, py.DumpOptions{}),
		"[mcp_servers.new_server]", `command = "old"`, "[mcp_servers.inline_server]", `command = "old"`, "[mcp_servers.custom]",
		`command = "keep"`}, "\n") + "\n"
	write(t, overlay, body)
	render(t, h, false, false)
	ensure(t, py.Equal(config(t, h).Value("mcp_servers"), py.NewObject("custom", py.NewObject("command", "keep"))),
		"Additional app plugins were shadowed")
	// Missing or malformed catalogs are not grounds for deleting unknown custom MCPs.
	for _, contents := range []string{"invalid json", "[]", `{"name":"wrong","plugins":[]}`, `{"name":"openai-bundled","plugins":42}`} {
		write(t, metadata, contents)
		write(t, overlay, body)
		render(t, h, false, false)
		ensure(t, get(config(t, h), "mcp_servers", "new_server") != nil, "Invalid catalog deleted unknown MCP: "+contents)
	}
	os.Remove(metadata)
	write(t, overlay, body)
	render(t, h, false, false)
	ensure(t, get(config(t, h), "mcp_servers", "new_server") != nil, "Absent catalog deleted unknown MCP")
}

func TestCatalogBoundariesAndCurrentPrecedence(t *testing.T) {
	h := home(t)
	current, stale, outside := filepath.Join(h, "current"), filepath.Join(h, "stale"), filepath.Join(h, "outside")
	write(t, filepath.Join(outside, ".codex-plugin/plugin.json"), `{"mcpServers": {"custom": {"command": "keep"}}}`)
	write(t, filepath.Join(current, ".agents/plugins/marketplace.json"), `{"name": "openai-bundled", "plugins": [`+
		`{"source": {"source": "local", "path": "../outside"}}, {"source": {"source": "local", "path": "."}}]}`)
	write(t, filepath.Join(current, ".codex-plugin/plugin.json"), `{"mcpServers": "../outside/mcp.json"}`)
	write(t, filepath.Join(outside, "mcp.json"), `{"custom": {"command": "keep"}}`)
	names := codexcfg.AppPluginServerNames(py.NewObject("marketplaces", py.NewObject("openai-bundled",
		py.NewObject("source_type", "local", "source", current))))
	ensure(t, !names["custom"], "Escaping manifest path claimed a custom MCP")
	// A stale overlay catalog must not overrule a current app catalog.
	write(t, filepath.Join(stale, ".agents/plugins/marketplace.json"), `{"name": "openai-bundled", "plugins": [{"source": {"source": "local", "path": "."}}]}`)
	write(t, filepath.Join(stale, ".codex-plugin/plugin.json"), `{"mcpServers": {"custom": {"command": "old"}}}`)
	quoted := func(path string) string { return py.MustDumps(path, py.DumpOptions{}) }
	writeManaged(t, h, "[marketplaces.openai-bundled]\nsource_type = \"local\"\nsource = "+quoted(current)+"\n")
	write(t, filepath.Join(h, ".codex/config.local.toml"), "[marketplaces.openai-bundled]\nsource_type = \"local\"\nsource = "+
		quoted(stale)+"\n[mcp_servers.custom]\ncommand = \"keep\"\n")
	render(t, h, false, false)
	ensure(t, py.Equal(get(config(t, h), "mcp_servers", "custom", "command"), "keep"), "Stale overlay catalog established ownership")
	ensure(t, py.Equal(get(config(t, h), "marketplaces", "openai-bundled", "source"), current), "Old app catalog restored")
	render(t, h, false, false)
	ensure(t, py.Equal(get(config(t, h), "mcp_servers", "custom", "command"), "keep"), "Second render used stale catalog")
}

func TestManagedProjectTrustSurvivesRender(t *testing.T) {
	h := home(t)
	writeManaged(t, h, "model = \"local-drift\"\n\n[projects.\"/tmp/codex-trusted-workspace\"]\ntrust_level = \"trusted\"\n")
	message := render(t, h, true, false)
	c := config(t, h)
	ensure(t, strings.HasPrefix(message, "Rendered "), "Unexpected render message")
	ensure(t, !py.Equal(c.Value("model"), "local-drift"), "Renderer preserved non-project drift from managed config")
	ensure(t, py.Equal(get(c, "projects", "/tmp/codex-trusted-workspace", "trust_level"), "trusted"), "Renderer did not preserve managed project trust")
}

func TestManagedCodexRuntimeDriftIsReset(t *testing.T) {
	h := home(t)
	writeManaged(t, h, `approvals_reviewer = "guardian_subagent"
approval_policy = "on-request"
personality = "friendly"
sandbox_mode = "workspace-write"
network_access = "disabled"

[features]
enable_fanout = true
child_agents_md = false
tool_search_always_defer_mcp_tools = true
use_agent_identity = true
multi_agent = true
multi_agent_v2 = true
plugins = true
apps = true
goals = false
memories = true
statsig_gates = true

[agents]
enabled = true
max_depth = 9
max_threads = 99
max_concurrent_threads_per_session = 99

[projects."/tmp/codex-trusted-workspace"]
trust_level = "trusted"
`)
	render(t, h, true, false)
	c := config(t, h)
	for _, item := range []struct {
		keys  []string
		value any
		what  string
	}{{[]string{"approvals_reviewer"}, "user", "approval reviewer"}, {[]string{"approval_policy"}, "never", "approval policy"},
		{[]string{"sandbox_mode"}, "danger-full-access", "sandbox mode"}, {[]string{"forced_login_method"}, "chatgpt", "login pin"},
		{[]string{"model"}, "gpt-6.1-terra", "model"}, {[]string{"model_reasoning_effort"}, "high", "effort"},
		{[]string{"plan_mode_reasoning_effort"}, "high", "plan effort"}, {[]string{"review_model"}, "gpt-6.1-terra", "review model"},
		{[]string{"personality"}, "none", "personality"}, {[]string{"features", "plugins"}, false, "plugins"},
		{[]string{"features", "apps"}, false, "apps"}, {[]string{"agents", "enabled"}, false, "agents.enabled"},
		{[]string{"features", "goals"}, true, "goals"}, {[]string{"features", "multi_agent_v2"}, false, "multi_agent_v2"},
		{[]string{"features", "memories"}, false, "memories"}, {[]string{"features", "external_agent_memory_import"}, false, "external_agent_memory_import"},
		{[]string{"features", "statsig_gates"}, false, "statsig_gates"},
		{[]string{"memories", "generate_memories"}, false, "generate_memories"},
		{[]string{"memories", "use_memories"}, false, "use_memories"}, {[]string{"agents", "max_depth"}, int64(1), "max_depth"},
		{[]string{"agents", "max_concurrent_threads_per_session"}, int64(9), "thread budget"},
		{[]string{"projects", "/tmp/codex-trusted-workspace", "trust_level"}, "trusted", "project trust"}} {
		ensure(t, py.Equal(get(c, item.keys...), item.value), "Renderer lost "+item.what+": "+py.Repr(get(c, item.keys...)))
	}
	features, agents := py.Dict(c.Value("features")), py.Dict(c.Value("agents"))
	for _, key := range []string{"network_access", "shell_environment_policy", "profiles"} {
		ensure(t, !c.Has(key), "Renderer kept "+key)
	}
	// features.multi_agent too (#626): deprecated, agents.enabled = false covers it and Codex warns while it is set.
	for _, key := range []string{"enable_fanout", "use_agent_identity", "child_agents_md", "plugin_hooks", "rmcp_client",
		"tool_search_always_defer_mcp_tools", "multi_agent"} {
		ensure(t, !features.Has(key), "Renderer kept features."+key)
	}
	for _, key := range []string{"default_subagent_model", "default_subagent_reasoning_effort", "max_threads"} {
		ensure(t, !agents.Has(key), "Renderer kept agents."+key)
	}
}

func TestManagedGlobalMCPIsResetByRender(t *testing.T) {
	h := home(t)
	writeManaged(t, h, "[mcp_servers.railway]\ncommand = \"railway\"\nargs = [\"mcp\"]\n")
	render(t, h, true, false)
	ensure(t, !py.Truthy(config(t, h).Value("mcp_servers")), "Renderer preserved operational global MCP drift")
}

func TestMachineLocalRailwayEnvVarsSurviveRender(t *testing.T) {
	h := home(t)
	overlay := filepath.Join(h, ".codex/config.local.toml")
	write(t, overlay, "[mcp_servers.railway]\ncommand = \"railway\"\nargs = [\"mcp\"]\nenv_vars = [\"RAILWAY_API_TOKEN\"]\n")
	before := read(t, overlay)
	render(t, h, true, false)
	server := get(config(t, h), "mcp_servers", "railway")
	ensure(t, py.Equal(get(server, "command"), "railway") && py.Equal(get(server, "args"), []any{"mcp"}), "Renderer changed the Railway proxy command")
	ensure(t, py.Equal(get(server, "env_vars"), []any{"RAILWAY_API_TOKEN"}), "Renderer dropped the Railway token variable passthrough")
	ensure(t, read(t, overlay) == before, "Renderer rewrote the local Railway overlay")
}

func TestLocalOverlayWinsOverPreservedProjectTrust(t *testing.T) {
	h := home(t)
	writeManaged(t, h, "[projects.\"/tmp/codex-trusted-workspace\"]\ntrust_level = \"trusted\"\n")
	write(t, filepath.Join(h, ".codex/config.local.toml"), "model = \"gpt-6-luna\"\nmodel_reasoning_effort = \"high\"\n\n"+
		"[projects.\"/tmp/codex-trusted-workspace\"]\ntrust_level = \"untrusted\"\n\n[projects.\"/tmp/codex-overlay-workspace\"]\ntrust_level = \"trusted\"\n")
	render(t, h, true, false)
	c := config(t, h)
	ensure(t, py.Equal(c.Value("model"), "gpt-6-luna") && py.Equal(c.Value("model_reasoning_effort"), "high"), "Local overlay model")
	ensure(t, py.Equal(get(c, "projects", "/tmp/codex-trusted-workspace", "trust_level"), "untrusted"), "Local overlay did not override preserved project trust")
	ensure(t, py.Equal(get(c, "projects", "/tmp/codex-overlay-workspace", "trust_level"), "trusted"), "Local overlay project trust was not rendered")
}

func TestUnmanagedConfigPreservesSettings(t *testing.T) {
	h := home(t)
	path := filepath.Join(h, ".codex/config.toml")
	write(t, path, "model = \"local\"\n")
	render(t, h, true, false)
	ensure(t, py.Equal(config(t, h).Value("model"), "local"), "Unmanaged model changed")
	before := read(t, path)
	render(t, h, true, false)
	ensure(t, read(t, path) == before, "Unmanaged skill policy is not idempotent")
}

func TestDisabledPluginPolicySurvivesStaleLocalOverlay(t *testing.T) {
	h := home(t)
	overlay := filepath.Join(h, ".codex/config.local.toml")
	write(t, overlay, "[plugins.\"template-creator@openai-primary-runtime\"]\nenabled = true\n[plugins.\"documents@openai-primary-runtime\"]\nenabled = true\n")
	render(t, h, false, false)
	c := config(t, h)
	ensure(t, get(c, "plugins", "template-creator@openai-primary-runtime", "enabled") == false, "Stale local overrides re-enabled policy-disabled plugins")
	ensure(t, get(c, "plugins", "documents@openai-primary-runtime", "enabled") == true, "Disabled-plugin policy changed unrelated document plugin")
	ensure(t, get(load(t, overlay), "plugins", "template-creator@openai-primary-runtime", "enabled") == true, "Renderer silently rewrote user-owned overlay")
}

func TestSystemSkillsStayDisabledByName(t *testing.T) {
	h := home(t)
	writeManaged(t, h, "[[skills.config]]\npath = \"/live/custom/SKILL.md\"\nenabled = false\n[[skills.config]]\nname = \"imagegen\"\nenabled = true\n")
	write(t, filepath.Join(h, ".codex/config.local.toml"), "[[skills.config]]\npath = \"/overlay/other/SKILL.md\"\nenabled = false\n")
	render(t, h, false, false)
	c := config(t, h)
	want := map[string]bool{}
	for _, name := range systemSkills {
		want[name] = true
	}
	ensure(t, reflect.DeepEqual(disabledSkillNames(c), want), "Render lost a disabled .system skill or kept a live re-enable")
	paths := map[string]bool{}
	for _, entry := range py.Iter(get(c, "skills", "config")) {
		paths[py.Str(py.GetOr(py.Dict(entry), "path", ""))] = true
	}
	ensure(t, paths["/live/custom/SKILL.md"] && paths["/overlay/other/SKILL.md"], "Render dropped a live or overlay skill entry")
	first := read(t, filepath.Join(h, ".codex/config.toml"))
	render(t, h, false, false)
	ensure(t, first == read(t, filepath.Join(h, ".codex/config.toml")), "Skill selector merge is not idempotent")
}

func TestOverlayCanTurnPluginsAppsAndASystemSkillBackOn(t *testing.T) {
	h := home(t)
	write(t, filepath.Join(h, ".codex/config.local.toml"), "[features]\nplugins = true\napps = true\n\n[[skills.config]]\nname = \"imagegen\"\nenabled = true\n")
	render(t, h, false, false)
	c := config(t, h)
	ensure(t, get(c, "features", "plugins") == true && get(c, "features", "apps") == true, "The local overlay could not turn plugins and apps back on")
	ensure(t, get(c, "plugins", "github@openai-curated-remote", "enabled") == true, "The baseline plugin choices are missing")
	want := map[string]bool{}
	for _, name := range systemSkills[1:] {
		want[name] = true
	}
	ensure(t, reflect.DeepEqual(disabledSkillNames(c), want), "The local overlay could not turn a .system skill back on")
	ensure(t, !py.Dict(c.Value("features")).Has("multi_agent") && get(c, "agents", "enabled") == false &&
		get(c, "features", "multi_agent_v2") == false, "Overlay feature merge re-enabled native agents")
}

func TestRailwayCopiesAreDisabledWithoutVendorDeletion(t *testing.T) {
	raw, _ := os.MkdirTemp("", "codex-railway-scope-")
	t.Cleanup(func() { os.RemoveAll(raw) })
	h, _ := filepath.EvalSymlinks(raw)
	vendor := filepath.Join(h, "vendor/railway")
	source := filepath.Join(vendor, "SKILL.md")
	write(t, source, "vendor fixture\n")
	canonical := filepath.Join(h, ".agents/skills/use-railway")
	os.MkdirAll(filepath.Dir(canonical), 0o777)
	os.Symlink(vendor, canonical)
	duplicate := filepath.Join(h, ".codex/skills/use-railway")
	write(t, filepath.Join(duplicate, "SKILL.md"), "modified legacy vendor\n")
	c := py.NewObject("skills", py.NewObject("config", []any{py.NewObject("path", "/custom/SKILL.md", "enabled", true)}))
	ensure(t, codexcfg.RestrictProjectSkills(c, h), "No suppression")
	ensure(t, !codexcfg.RestrictProjectSkills(c, h), "Repeated suppression changed entries")
	entries := map[string]any{}
	for _, entry := range py.Iter(get(c, "skills", "config")) {
		entries[py.Str(py.Dict(entry).Value("path"))] = py.Dict(entry).Value("enabled")
	}
	ensure(t, entries[source] == false, "Canonical vendor path stayed enabled")
	ensure(t, entries[filepath.Join(canonical, "SKILL.md")] == false && entries[filepath.Join(duplicate, "SKILL.md")] == false, "a copy stayed enabled")
	ensure(t, entries["/custom/SKILL.md"] == true, "a custom skill was disabled")
	ensure(t, read(t, source) == "vendor fixture\n" && read(t, filepath.Join(duplicate, "SKILL.md")) == "modified legacy vendor\n", "a vendor file changed")
	info, err := os.Lstat(canonical)
	ensure(t, err == nil && info.Mode()&os.ModeSymlink != 0, "the canonical link changed")
}
