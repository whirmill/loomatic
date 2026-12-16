#!/usr/bin/env python3
from __future__ import annotations

import sys
import json
import tempfile
from pathlib import Path
import tomllib
import unittest

from fixture_tree import fixture_repo
from render_codex_config import MANAGED_MARKER, render_codex_config, restrict_project_skills


def repo_root() -> Path:
    """The repository the renders read: the fixture repository (fixture_tree.py; never the checkout's, #228)."""
    return fixture_repo()


def fail(message: str) -> None:
    print(f"[test_codex_config_render] {message}", file=sys.stderr)
    raise SystemExit(1)


def ensure(condition: bool, message: str) -> None:
    if not condition:
        fail(message)


def load_config(home: Path) -> dict:
    with (home / ".codex/config.toml").open("rb") as handle:
        return tomllib.load(handle)


def write_managed_config(home: Path, body: str) -> None:
    config = home / ".codex/config.toml"
    config.parent.mkdir(parents=True, exist_ok=True)
    config.write_text(f"{MANAGED_MARKER}\n\n{body}", encoding="utf-8")


SYSTEM_SKILLS = ("imagegen", "openai-docs", "skill-creator", "skill-installer")


def disabled_skill_names(config: dict) -> set[str]:
    return {entry["name"] for entry in config.get("skills", {}).get("config", [])
            if "name" in entry and entry.get("enabled") is False}


class CodexConfigRenderTests(unittest.TestCase):
    def setUp(self) -> None:
        raw_home = tempfile.TemporaryDirectory()
        self.addCleanup(raw_home.cleanup)
        self.home = Path(raw_home.name)

    def test_runtime_owned_state_survives_managed_render(self) -> None:
        home = self.home
        hook = '"/home/fixture/.codex/hooks.json:session_start:0:0"'
        write_managed_config(home, "\n".join([
            'model = "local-drift"',
            "[tui]", 'theme = "local-theme"', "screen_reader_detection_done = true",
            "[tui.model_availability_nux]", '"gpt-6.1-sol" = 2',
            "[notice]", "hide_rate_limit_model_nudge = true",
            f"[hooks.state.{hook}]", 'trusted_hash = "sha256:fixture"',
        ]) + "\n")
        render_codex_config(repo_root(), home)
        config = load_config(home)
        baseline = tomllib.loads((repo_root() / "dotfiles/codex/.codex/config.toml").read_text())
        ensure(config["model"] == baseline["model"], "Managed drift survived render")
        ensure(config["tui"]["theme"] == baseline["tui"]["theme"], "Live value overrode a managed TUI setting")
        ensure(config["tui"]["screen_reader_detection_done"] is True, "Render dropped a runtime TUI flag")
        ensure(config["tui"]["model_availability_nux"]["gpt-6.1-sol"] == 2, "Render dropped a runtime notice counter")
        ensure(config["notice"]["hide_rate_limit_model_nudge"] is True, "Render dropped a runtime notice flag")
        state = config["hooks"]["state"]
        ensure(state["/home/fixture/.codex/hooks.json:session_start:0:0"]["trusted_hash"] == "sha256:fixture",
               "Render revoked runtime hook trust")
        first = (home / ".codex/config.toml").read_bytes()
        render_codex_config(repo_root(), home)
        ensure(first == (home / ".codex/config.toml").read_bytes(), "Runtime state preservation is not idempotent")

    def test_app_bridges_use_current_state(self) -> None:
        home = self.home
        write_managed_config(home, '\n'.join([
            '[mcp_servers.node_repl]', 'command = "/current/node_repl"',
            'args = ["current"]', '[mcp_servers.node_repl.env]', 'PIPE = "current"',
            '[mcp_servers.computer-use]', 'command = "/current/computer"', 'enabled = false',
        ]))
        overlay = home / ".codex/config.local.toml"
        overlay.write_text('\n'.join([
            '[mcp_servers.node_repl]', 'command = "/obsolete/node_repl"',
            'enabled = false', '[mcp_servers.node_repl.env]', 'STALE = "obsolete"',
            '[mcp_servers.cua_repl]', 'command = "/obsolete/app"', 'enabled = false',
            '[mcp_servers.codex_app]', 'command = "/obsolete/tools"',
            '[mcp_servers.code-review]', 'command = "/obsolete/review"',
            '[mcp_servers.custom]', 'command = "custom"', 'env_vars = ["TOKEN_NAME"]',
            '[plugins."unified-computer-use@openai-bundled"]', 'enabled = true',
            '[plugins."unified-computer-use@openai-bundled".mcp_servers.cua_repl]',
            'disabled_tools = ["turn_ended"]',
        ]) + '\n')
        before = load_config(home)["mcp_servers"]
        render_codex_config(repo_root(), home)
        config = load_config(home)
        ensure(config["mcp_servers"] == before | {"custom": {"command": "custom", "env_vars": ["TOKEN_NAME"]}},
               "App bridge snapshot was replaced, merged with stale fields, or plugin shadow restored")
        local = tomllib.loads(overlay.read_text())
        ensure(set(local["mcp_servers"]) == {"custom"}, "Overlay retained app transport snapshots")
        ensure(config["plugins"]["unified-computer-use@openai-bundled"] == local["plugins"]["unified-computer-use@openai-bundled"],
               "User plugin enablement or namespaced tool policy changed")
        first = (home / ".codex/config.toml").read_bytes(), overlay.read_bytes()
        render_codex_config(repo_root(), home)
        ensure(first == ((home / ".codex/config.toml").read_bytes(), overlay.read_bytes()), "App transport handling is not idempotent")

    def test_removed_bridge_is_not_resurrected(self) -> None:
        home = self.home
        write_managed_config(home, '[mcp_servers.custom]\ncommand = "custom"\n')
        overlay = home / ".codex/config.local.toml"
        overlay.write_text('[mcp_servers.node_repl]\ncommand = "old"\n')
        render_codex_config(repo_root(), home)
        ensure("node_repl" not in load_config(home).get("mcp_servers", {}), "Removed bridge resurrected from overlay")

    def test_app_transport_dry_run_and_unmanaged(self) -> None:
        home = self.home
        folder = home / ".codex"
        folder.mkdir(parents=True)
        output, overlay = folder / "config.toml", folder / "config.local.toml"
        output.write_text('model = "keep"\n[mcp_servers.node_repl]\ncommand = "current"\n[mcp_servers.cua_repl]\ncommand = "old"\nenabled = false\n')
        overlay.write_text('[mcp_servers.node_repl]\ncommand = "old"\n')
        before = output.read_bytes(), overlay.read_bytes()
        render_codex_config(repo_root(), home, preserve_unmanaged=True, dry_run=True)
        ensure(before == (output.read_bytes(), overlay.read_bytes()), "Dry run changed app transports")
        render_codex_config(repo_root(), home, preserve_unmanaged=True)
        config = load_config(home)
        config.pop("skills")
        ensure(config == {"model": "keep", "mcp_servers": {"node_repl": {"command": "current"}}},
               "Unmanaged repair changed unrelated state or retained plugin shadow")

    def test_app_catalog_discovers_other_plugins(self) -> None:
        home = self.home
        folder = home / ".codex"
        folder.mkdir(parents=True)
        catalog_root = home / "app-marketplace"
        metadata = catalog_root / ".agents/plugins/marketplace.json"
        metadata.parent.mkdir(parents=True)
        entries = []
        for name, definition in (("broken", "missing.json"), ("new-plugin", ".mcp.json"), ("inline-plugin", {"inline_server": {"command": "app"}})):
            plugin = catalog_root / "plugins" / name
            (plugin / ".codex-plugin").mkdir(parents=True)
            (plugin / ".codex-plugin/plugin.json").write_text(json.dumps({"mcpServers": definition}))
            entries.append({"name": name, "source": {"source": "local", "path": f"./plugins/{name}"}})
            if name == "new-plugin":
                (plugin / ".mcp.json").write_text(json.dumps({"mcpServers": {"new_server": {"command": "app"}}}))
        metadata.write_text(json.dumps({"name": "openai-bundled", "plugins": entries}))
        overlay = folder / "config.local.toml"
        body = '\n'.join([
            '[marketplaces.openai-bundled]', 'source_type = "local"', f'source = {json.dumps(str(catalog_root))}',
            '[mcp_servers.new_server]', 'command = "old"',
            '[mcp_servers.inline_server]', 'command = "old"',
            '[mcp_servers.custom]', 'command = "keep"',
        ]) + '\n'
        overlay.write_text(body)
        render_codex_config(repo_root(), home)
        ensure(load_config(home)["mcp_servers"] == {"custom": {"command": "keep"}}, "Additional app plugins were shadowed")
        # Missing/malformed catalogs are not grounds for deleting unknown custom MCPs.
        for contents in ('invalid json', '[]', '{"name":"wrong","plugins":[]}', '{"name":"openai-bundled","plugins":42}'):
            metadata.write_text(contents)
            overlay.write_text(body)
            render_codex_config(repo_root(), home)
            ensure("new_server" in load_config(home)["mcp_servers"], "Invalid catalog deleted unknown MCP")
        metadata.unlink()
        overlay.write_text(body)
        render_codex_config(repo_root(), home)
        ensure("new_server" in load_config(home)["mcp_servers"], "Absent catalog deleted unknown MCP")

    def test_catalog_boundaries_and_current_precedence(self) -> None:
        home = self.home
        from render_codex_config import app_plugin_servers

        current = home / "current"
        stale = home / "stale"
        outside = home / "outside"
        for folder in (current, stale, outside):
            (folder / ".agents/plugins").mkdir(parents=True)
            (folder / ".codex-plugin").mkdir()
        (outside / ".codex-plugin/plugin.json").write_text(json.dumps({"mcpServers": {"custom": {"command": "keep"}}}))
        # Catalog and MCP paths outside their plugin roots never establish ownership.
        (current / ".agents/plugins/marketplace.json").write_text(json.dumps({
            "name": "openai-bundled", "plugins": [
                {"source": {"source": "local", "path": "../outside"}},
                {"source": {"source": "local", "path": "."}},
            ]}))
        (current / ".codex-plugin/plugin.json").write_text(json.dumps({"mcpServers": "../outside/mcp.json"}))
        (outside / "mcp.json").write_text(json.dumps({"custom": {"command": "keep"}}))
        config = {"marketplaces": {"openai-bundled": {"source_type": "local", "source": str(current)}}}
        ensure("custom" not in app_plugin_servers(config), "Escaping manifest path claimed a custom MCP")
        # A stale overlay catalog must not overrule a current app catalog.
        (stale / ".agents/plugins/marketplace.json").write_text(json.dumps({
            "name": "openai-bundled", "plugins": [{"source": {"source": "local", "path": "."}}]}))
        (stale / ".codex-plugin/plugin.json").write_text(json.dumps({"mcpServers": {"custom": {"command": "old"}}}))
        write_managed_config(home, f'[marketplaces.openai-bundled]\nsource_type = "local"\nsource = {json.dumps(str(current))}\n')
        overlay = home / ".codex/config.local.toml"
        overlay.write_text(f'[marketplaces.openai-bundled]\nsource_type = "local"\nsource = {json.dumps(str(stale))}\n[mcp_servers.custom]\ncommand = "keep"\n')
        render_codex_config(repo_root(), home)
        ensure(load_config(home)["mcp_servers"]["custom"]["command"] == "keep", "Stale overlay catalog established ownership")
        ensure(load_config(home)["marketplaces"]["openai-bundled"]["source"] == str(current), "Old app catalog restored")
        render_codex_config(repo_root(), home)
        ensure(load_config(home)["mcp_servers"]["custom"]["command"] == "keep", "Second render used stale catalog")

    def test_managed_project_trust_survives_render(self) -> None:
        home = self.home
        write_managed_config(
            home,
            '''
model = "local-drift"

[projects."/tmp/codex-trusted-workspace"]
trust_level = "trusted"
'''.strip()
            + "\n",
        )

        message = render_codex_config(repo_root(), home, preserve_unmanaged=True)
        config = load_config(home)

        ensure(message.startswith("Rendered "), "Unexpected render message")
        ensure(config["model"] != "local-drift", "Renderer preserved non-project drift from managed config")
        ensure(
            config["projects"]["/tmp/codex-trusted-workspace"]["trust_level"] == "trusted",
            "Renderer did not preserve managed project trust",
        )

    def test_managed_codex_runtime_drift_is_reset(self) -> None:
        home = self.home
        write_managed_config(
            home,
            '''
approvals_reviewer = "guardian_subagent"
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

[agents]
max_depth = 9
max_threads = 99
max_concurrent_threads_per_session = 99

[projects."/tmp/codex-trusted-workspace"]
trust_level = "trusted"
'''.strip()
            + "\n",
        )

        render_codex_config(repo_root(), home, preserve_unmanaged=True)
        config = load_config(home)

        ensure(config["approvals_reviewer"] == "user", "Renderer lost the approval reviewer baseline")
        ensure(config["approval_policy"] == "never", "Renderer lost repo approval policy")
        ensure(config["sandbox_mode"] == "danger-full-access", "Renderer lost repo sandbox mode")
        ensure(config.get("forced_login_method") == "chatgpt", "Renderer lost the subscription-only login pin")
        ensure(config["model"] == "gpt-5.6-terra", "Renderer lost Terra primary model")
        ensure(config["model_reasoning_effort"] == "high", "Renderer lost high primary effort")
        ensure(config["plan_mode_reasoning_effort"] == "high", "Renderer lost high plan-mode effort")
        ensure(config["review_model"] == "gpt-5.6-terra", "Renderer lost Terra review model")
        ensure("network_access" not in config, "Renderer preserved strict-config-blocked network_access")
        ensure(
            "shell_environment_policy" not in config,
            "Renderer introduced unvalidated shell_environment_policy hardening",
        )
        ensure(config["personality"] == "none", "Renderer kept a built-in personality over the baseline")
        ensure(config["features"]["plugins"] is False, "Renderer kept live plugins drift over the baseline")
        ensure(config["features"]["apps"] is False, "Renderer kept live apps drift over the baseline")
        ensure(config["features"]["multi_agent"] is False, "Renderer re-enabled native multi_agent")
        ensure("enable_fanout" not in config["features"], "Renderer preserved removed enable_fanout")
        ensure("use_agent_identity" not in config["features"], "Renderer enabled unsupported use_agent_identity")
        ensure("child_agents_md" not in config["features"], "Renderer preserved undocumented child_agents_md")
        ensure("plugin_hooks" not in config["features"], "Renderer preserved strict-config-blocked plugin_hooks")
        ensure("rmcp_client" not in config["features"], "Renderer preserved strict-config-blocked rmcp_client")
        ensure(
            "tool_search_always_defer_mcp_tools" not in config["features"],
            "Renderer preserved removed tool_search_always_defer_mcp_tools",
        )
        ensure(config["features"]["goals"] is True, "Renderer lost Codex goals support")
        ensure(config["features"]["multi_agent_v2"] is False, "Renderer re-enabled native multi_agent_v2")
        ensure(config["features"]["memories"] is False, "Renderer re-enabled native memories over Engram")
        ensure(config["memories"]["generate_memories"] is False, "Renderer re-enabled native memory generation")
        ensure(config["memories"]["use_memories"] is False, "Renderer re-enabled native memory recall")
        ensure(config["agents"]["max_depth"] == 1, "Renderer preserved stable max_depth drift")
        # Native multi-agent is off: no default subagent model or effort is managed.
        ensure("default_subagent_model" not in config["agents"], "Renderer kept a default subagent model")
        ensure("default_subagent_reasoning_effort" not in config["agents"], "Renderer kept a default subagent effort")
        ensure("max_threads" not in config["agents"], "Renderer preserved legacy agents.max_threads")
        ensure(
            config["agents"]["max_concurrent_threads_per_session"] == 9,
            "Renderer lost stable V2 thread budget",
        )
        ensure("profiles" not in config, "Renderer preserved legacy inline profiles table")
        ensure(
            config["projects"]["/tmp/codex-trusted-workspace"]["trust_level"] == "trusted",
            "Renderer did not preserve project trust while resetting runtime drift",
        )

    def test_managed_global_mcp_is_reset_by_render(self) -> None:
        home = self.home
        write_managed_config(
            home,
            '''
[mcp_servers.railway]
command = "railway"
args = ["mcp"]
'''.strip()
            + "\n",
        )

        render_codex_config(repo_root(), home, preserve_unmanaged=True)
        config = load_config(home)

        ensure(not config.get("mcp_servers", {}), "Renderer preserved operational global MCP drift")

    def test_machine_local_railway_env_vars_survive_render(self) -> None:
        home = self.home
        overlay = home / ".codex/config.local.toml"
        overlay.parent.mkdir(parents=True)
        overlay.write_text(
            '[mcp_servers.railway]\n'
        'command = "railway"\n'
        'args = ["mcp"]\n'
        'env_vars = ["RAILWAY_API_TOKEN"]\n',
            encoding="utf-8",
        )
        before = overlay.read_bytes()

        render_codex_config(repo_root(), home, preserve_unmanaged=True)
        server = load_config(home)["mcp_servers"]["railway"]

        ensure(server["command"] == "railway" and server["args"] == ["mcp"],
               "Renderer changed the machine-local Railway proxy command")
        ensure(server["env_vars"] == ["RAILWAY_API_TOKEN"],
               "Renderer dropped the Railway token variable passthrough")
        ensure(overlay.read_bytes() == before, "Renderer rewrote the local Railway overlay")

    def test_local_overlay_wins_over_preserved_project_trust(self) -> None:
        home = self.home
        write_managed_config(
            home,
            '''
[projects."/tmp/codex-trusted-workspace"]
trust_level = "trusted"
'''.strip()
            + "\n",
        )
        overlay = home / ".codex/config.local.toml"
        overlay.write_text(
            '''
model = "gpt-6-luna"
model_reasoning_effort = "high"

[projects."/tmp/codex-trusted-workspace"]
trust_level = "untrusted"

[projects."/tmp/codex-overlay-workspace"]
trust_level = "trusted"
'''.strip()
            + "\n",
            encoding="utf-8",
        )

        render_codex_config(repo_root(), home, preserve_unmanaged=True)
        config = load_config(home)

        ensure(config["model"] == "gpt-6-luna", "Local overlay did not override baseline model")
        ensure(
            config["model_reasoning_effort"] == "high",
            "Local overlay did not preserve deliberate reasoning effort",
        )

        ensure(
            config["projects"]["/tmp/codex-trusted-workspace"]["trust_level"] == "untrusted",
            "Local overlay did not override preserved project trust",
        )
        ensure(
            config["projects"]["/tmp/codex-overlay-workspace"]["trust_level"] == "trusted",
            "Local overlay project trust was not rendered",
        )

    def test_unmanaged_config_preserves_settings(self) -> None:
        home = self.home
        config_path = home / ".codex/config.toml"
        config_path.parent.mkdir(parents=True, exist_ok=True)
        config_path.write_text('model = "local"\n', encoding="utf-8")

        render_codex_config(repo_root(), home, preserve_unmanaged=True)

        ensure(load_config(home)["model"] == "local", "Unmanaged model changed")
        before = config_path.read_bytes()
        render_codex_config(repo_root(), home, preserve_unmanaged=True)
        ensure(config_path.read_bytes() == before, "Unmanaged skill policy is not idempotent")

    def test_disabled_plugin_policy_survives_stale_local_overlay(self) -> None:
        home = self.home
        overlay = home / ".codex/config.local.toml"
        overlay.parent.mkdir(parents=True)
        disabled = ("template-creator@openai-primary-runtime",)
        overlay.write_text("\n".join(f'[plugins."{name}"]\nenabled = true' for name in disabled)
                           + '\n[plugins."documents@openai-primary-runtime"]\nenabled = true\n')
        render_codex_config(repo_root(), home)
        config = load_config(home)
        ensure(all(config["plugins"][name]["enabled"] is False for name in disabled),
               "Stale local overrides re-enabled policy-disabled plugins")
        ensure(config["plugins"]["documents@openai-primary-runtime"]["enabled"] is True,
               "Disabled-plugin policy changed unrelated document plugin")
        ensure(all(tomllib.loads(overlay.read_text())["plugins"][name]["enabled"] is True for name in disabled),
               "Renderer silently rewrote user-owned overlay")

    def test_system_skills_stay_disabled_by_name(self) -> None:
        # Live skill toggles (path or name) and an overlay skill entry must not drop the baseline's name selectors.
        home = self.home
        write_managed_config(home, "\n".join([
            "[[skills.config]]", 'path = "/live/custom/SKILL.md"', "enabled = false",
            "[[skills.config]]", 'name = "imagegen"', "enabled = true",
        ]) + "\n")
        overlay = home / ".codex/config.local.toml"
        overlay.write_text("[[skills.config]]\npath = \"/overlay/other/SKILL.md\"\nenabled = false\n")
        render_codex_config(repo_root(), home)
        config = load_config(home)
        ensure(disabled_skill_names(config) == set(SYSTEM_SKILLS),
               "Render lost a disabled .system skill or kept a live re-enable over the baseline")
        paths = {entry.get("path") for entry in config["skills"]["config"]}
        ensure({"/live/custom/SKILL.md", "/overlay/other/SKILL.md"} <= paths, "Render dropped a live or overlay skill entry")
        first = (home / ".codex/config.toml").read_bytes()
        render_codex_config(repo_root(), home)
        ensure(first == (home / ".codex/config.toml").read_bytes(), "Skill selector merge is not idempotent")

    def test_overlay_can_turn_plugins_apps_and_a_system_skill_back_on(self) -> None:
        home = self.home
        overlay = home / ".codex/config.local.toml"
        overlay.parent.mkdir(parents=True)
        overlay.write_text('[features]\nplugins = true\napps = true\n\n[[skills.config]]\nname = "imagegen"\nenabled = true\n')
        render_codex_config(repo_root(), home)
        config = load_config(home)
        ensure(config["features"]["plugins"] is True and config["features"]["apps"] is True,
               "The local overlay could not turn plugins and apps back on")
        ensure(config["plugins"]["github@openai-curated-remote"]["enabled"] is True,
               "The baseline plugin choices are missing once plugins are back on")
        ensure(disabled_skill_names(config) == set(SYSTEM_SKILLS) - {"imagegen"},
               "The local overlay could not turn a .system skill back on")
        ensure(config["features"]["multi_agent"] is False, "Overlay feature merge re-enabled native multi_agent")

    def test_railway_copies_are_disabled_without_vendor_deletion(self) -> None:
        # Moved unchanged from test_codex_railway_skill_cleanup.py (stage 8c, #171): ambient Railway copies are
        # disabled on every render, their vendor sources never deleted.
        with tempfile.TemporaryDirectory(prefix="codex-railway-scope-") as raw:
            home = Path(raw).resolve()
            vendor = home / 'vendor/railway'
            vendor.mkdir(parents=True)
            source = vendor / 'SKILL.md'
            source.write_text('vendor fixture\n')
            canonical = home / '.agents/skills/use-railway'
            canonical.parent.mkdir(parents=True)
            canonical.symlink_to(vendor, target_is_directory=True)
            duplicate = home / '.codex/skills/use-railway'
            duplicate.mkdir(parents=True)
            (duplicate / 'SKILL.md').write_text('modified legacy vendor\n')
            config = {'skills': {'config': [{'path': '/custom/SKILL.md', 'enabled': True}]}}
            assert restrict_project_skills(config, home)
            assert not restrict_project_skills(config, home), 'Repeated suppression changed entries'
            entries = {item['path']: item['enabled'] for item in config['skills']['config']}
            assert entries[str(source)] is False, 'Canonical vendor path stayed enabled'
            assert entries[str(canonical / 'SKILL.md')] is False
            assert entries[str(duplicate / 'SKILL.md')] is False
            assert entries['/custom/SKILL.md'] is True
            assert source.read_text() == 'vendor fixture\n'
            assert (duplicate / 'SKILL.md').read_text() == 'modified legacy vendor\n'
            assert canonical.is_symlink()


if __name__ == "__main__":
    unittest.main()
