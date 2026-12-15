#!/usr/bin/env python3
from __future__ import annotations

import argparse
import json
import re
import shutil
import subprocess
import sys
from pathlib import Path

import tomllib

# The installer's engine (installer/lib/loomatic_installer, #174) holds skill_selection and codex_source_inventory:
# reachable whether or not this interpreter is the workspace's.
sys.path.append(str(Path(__file__).resolve().parents[2] / "installer/lib/loomatic_installer"))

from codex_source_inventory import selected_skill_dirs
from codex_prompt_skills import available_skill_names


DISABLED_PLUGINS = {"template-creator@openai-primary-runtime"}


PLUGIN_OWNED_SOURCE_NAMES = {
    "gh-address-comments",
    "gh-fix-ci",
    "github",
    "yeet",
}


def repo_root() -> Path:
    return Path(__file__).resolve().parents[2]


def fail(message: str) -> None:
    print(f"[check_codex_plugins] {message}", file=sys.stderr)
    raise SystemExit(1)


def log(message: str) -> None:
    print(f"[check_codex_plugins] {message}")


def load_toml(path: Path) -> dict:
    with path.open("rb") as handle:
        return tomllib.load(handle)


def exposed_skill_name(skill_file: Path) -> str:
    text = skill_file.read_text(encoding="utf-8", errors="replace")
    if text.startswith("---\n"):
        end = text.find("\n---\n", 4)
        if end != -1:
            match = re.search(
                r'^name:\s*["\']?(.+?)["\']?\s*$', text[4:end], re.MULTILINE
            )
            if match:
                return match.group(1).strip()
    return skill_file.parent.name


def configured_plugins(root: Path) -> set[str]:
    """The plugin choices a machine gets once its overlay turns features.plugins back on; the portable baseline
    keeps plugins and apps off (their prompt sections cost every session)."""
    config = load_toml(root / "dotfiles/codex/.codex/config.toml")
    features = config.get("features", {})
    for feature in ("plugins", "apps"):
        if not isinstance(features, dict) or features.get(feature) is not False:
            fail(f"Portable baseline must keep features.{feature} = false (re-enable per machine in config.local.toml)")
    # No global MCP server: a server belongs to an authorized connector or a project's own config (docs/codex.md).
    servers = config.get("mcp_servers", {})
    if not isinstance(servers, dict) or servers:
        fail("Portable baseline must not launch global MCP servers ([mcp_servers] must be empty)")
    plugins = config.get("plugins", {})
    if not isinstance(plugins, dict):
        fail("Portable baseline [plugins] must be a table")
    for plugin_id, settings in plugins.items():
        if isinstance(settings, dict) and "mcp_servers" in settings:
            fail(f"{plugin_id}: plugin-provided MCP policy must be reviewed before adding baseline mcp_servers overrides")
    enabled = {
        name
        for name, settings in plugins.items()
        if isinstance(name, str)
        and isinstance(settings, dict)
        and settings.get("enabled") is True
    }
    if enabled != {"github@openai-curated-remote", "code-review@openai-bundled"}:
        fail(f"Portable baseline plugin set drifted: {sorted(enabled)}")
    for plugin_id in ("sites@openai-curated-remote", "work-pets@openai-curated-remote"):
        if plugin_id in plugins:
            fail(f"Stock plugin has a portable override: {plugin_id}")
    for plugin_id in DISABLED_PLUGINS:
        if plugins.get(plugin_id, {}).get("enabled") is not False:
            fail(f"Persistent disabled-plugin policy missing: {plugin_id}")
    return enabled


def validate_source_ownership(root: Path) -> None:
    """Runtime skills (the shared skills/ tree) must not shadow each other or a plugin-owned name."""
    owners: dict[str, list[str]] = {}
    for source_dir in selected_skill_dirs(root):
        name = exposed_skill_name(source_dir / "SKILL.md")
        owners.setdefault(name, []).append(source_dir.name)
    collisions = {name: paths for name, paths in owners.items() if len(paths) > 1}
    if collisions:
        fail(f"Repository exposed-name collisions: {collisions}")
    plugin_owned = sorted(PLUGIN_OWNED_SOURCE_NAMES & set(owners))
    if plugin_owned:
        fail("Runtime skills reuse GitHub plugin-owned names: " + ", ".join(plugin_owned))


def feature_enabled(codex_bin: str, name: str) -> bool:
    """The effective state of a Codex feature flag (`codex features list`: name, stage, true/false per line)."""
    result = subprocess.run([codex_bin, "features", "list"], text=True, capture_output=True, check=False)
    if result.returncode != 0:
        fail(f"codex features list failed: {result.stderr.strip() or result.stdout.strip()}")
    for line in result.stdout.splitlines():
        fields = line.split()
        if len(fields) >= 2 and fields[0] == name and fields[-1] in ("true", "false"):
            return fields[-1] == "true"
    fail(f"codex features list does not report the {name} feature")
    raise AssertionError("unreachable")


def installed_plugins(codex_bin: str) -> list[dict]:
    result = subprocess.run(
        [codex_bin, "plugin", "list", "--json"],
        text=True,
        capture_output=True,
        check=False,
    )
    if result.returncode != 0:
        fail(f"codex plugin list --json failed: {result.stderr.strip() or result.stdout.strip()}")
    try:
        payload = json.loads(result.stdout)
    except json.JSONDecodeError:
        fail("codex plugin list --json returned invalid JSON")
    installed = payload.get("installed", []) if isinstance(payload, dict) else []
    if not isinstance(installed, list):
        fail("codex plugin list --json has no installed plugin list")
    return [item for item in installed if isinstance(item, dict)]


def marketplace_names(codex_bin: str) -> set[str]:
    result = subprocess.run(
        [codex_bin, "plugin", "marketplace", "list", "--json"],
        text=True,
        capture_output=True,
        check=False,
    )
    if result.returncode != 0:
        fail(
            "codex plugin marketplace list --json failed: "
            + (result.stderr.strip() or result.stdout.strip())
        )
    try:
        payload = json.loads(result.stdout)
    except json.JSONDecodeError:
        fail("codex plugin marketplace list --json returned invalid JSON")
    marketplaces = payload.get("marketplaces", []) if isinstance(payload, dict) else []
    if not isinstance(marketplaces, list):
        fail("codex plugin marketplace list --json has no marketplace list")
    return {
        str(item.get("name"))
        for item in marketplaces
        if isinstance(item, dict) and isinstance(item.get("name"), str)
    }


def plugin_skill_files(plugin: dict) -> list[Path] | None:
    source = plugin.get("source")
    plugin_id = plugin.get("pluginId")
    if not isinstance(source, dict):
        fail(f"{plugin_id}: plugin source must be an object")
    source_type = source.get("source")
    if source_type == "remote":
        if not isinstance(source.get("id"), str) or not source["id"]:
            fail(f"{plugin_id}: remote plugin source requires a nonempty id")
        return None
    if source_type != "local" or not isinstance(source.get("path"), str) or not source["path"]:
        fail(f"{plugin_id}: local plugin source requires a nonempty path")
    source_path = Path(source["path"])
    manifest_path = source_path / ".codex-plugin/plugin.json"
    if not manifest_path.is_file():
        fail(f"{plugin.get('pluginId')}: missing plugin manifest at {manifest_path}")
    try:
        manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
    except (json.JSONDecodeError, OSError) as exc:
        fail(f"{plugin.get('pluginId')}: invalid plugin manifest: {exc}")
    interface = manifest.get("interface", {})
    if interface and not isinstance(interface, dict):
        fail(f"{plugin.get('pluginId')}: interface must be an object")
    prompts = interface.get("defaultPrompt", []) if isinstance(interface, dict) else []
    if not isinstance(prompts, list) or not all(isinstance(item, str) for item in prompts):
        fail(f"{plugin.get('pluginId')}: interface.defaultPrompt must be a string list")
    if len(prompts) > 3 or any(len(item) > 128 for item in prompts):
        fail(f"{plugin.get('pluginId')}: defaultPrompt exceeds 3 entries or 128 characters")
    skills_value = manifest.get("skills")
    if not isinstance(skills_value, str):
        return []
    skills_root = (source_path / skills_value).resolve()
    if not skills_root.is_dir():
        fail(f"{plugin.get('pluginId')}: manifest skills path is missing: {skills_root}")
    return sorted(skills_root.glob("*/SKILL.md"))


def validate_runtime(
    root: Path,
    codex_bin: str,
    expected_plugins: set[str],
    *,
    strict_prompt_discovery: bool,
    plugins_enabled: bool = True,
) -> None:
    installed = installed_plugins(codex_bin)
    by_id = {item.get("pluginId"): item for item in installed}
    for plugin_id in sorted(DISABLED_PLUGINS):
        if by_id.get(plugin_id, {}).get("enabled") is True:
            fail(f"Native plugin remains enabled despite intended policy: {plugin_id}")
    if not plugins_enabled:
        # The baseline default: Codex loads no plugin, so none may report as enabled.
        loaded = sorted(str(item.get("pluginId")) for item in installed if item.get("enabled") is True)
        if loaded:
            fail("features.plugins is off but Codex reports enabled plugins: " + ", ".join(loaded))
        log("features.plugins is off: no plugin is loaded, the baseline plugin choices are dormant")
        return
    for plugin_id in sorted(expected_plugins):
        plugin = by_id.get(plugin_id)
        if not isinstance(plugin, dict) or plugin.get("installed") is not True:
            fail(f"Configured baseline plugin is not installed: {plugin_id}")
        if plugin.get("enabled") is not True:
            fail(f"Configured baseline plugin is not enabled: {plugin_id}")

    prompt = subprocess.run(
        [codex_bin, "debug", "prompt-input", "plugin discovery smoke"],
        text=True,
        capture_output=True,
        check=False,
    )
    if prompt.returncode != 0:
        message = f"codex debug prompt-input failed: {prompt.stderr.strip() or prompt.stdout.strip()}"
        if strict_prompt_discovery:
            fail(message)
        log(f"Contextual prompt discovery unavailable in this CLI surface: {message}")
        prompt_names: set[str] = set()
    else:
        try:
            prompt_names = available_skill_names(json.loads(prompt.stdout))
        except json.JSONDecodeError:
            fail("codex debug prompt-input returned invalid JSON")

    raw_owners: dict[str, list[str]] = {}
    enabled_plugins = [
        item for item in installed
        if item.get("installed") is True and item.get("enabled") is True
    ]
    remote_unverified: list[str] = []
    local_verified = 0
    for plugin in enabled_plugins:
        plugin_name = str(plugin.get("name", ""))
        skill_files = plugin_skill_files(plugin)
        if skill_files is None:
            remote_unverified.append(str(plugin.get("pluginId")))
            continue
        local_verified += 1
        for skill_file in skill_files:
            raw_name = exposed_skill_name(skill_file)
            raw_owners.setdefault(raw_name, []).append(str(plugin.get("pluginId")))
            qualified_name = f"{plugin_name}:{raw_name}"
            if qualified_name not in prompt_names:
                if strict_prompt_discovery:
                    fail(f"Enabled plugin skill is not discovered: {qualified_name}")
                log(
                    f"Contextual prompt discovery unavailable in this CLI surface: {qualified_name}"
                )
            agent_file = skill_file.parent / "agents/openai.yaml"
            if agent_file.is_file():
                text = agent_file.read_text(encoding="utf-8", errors="replace")
                if re.search(r"^\s*icon_(?:small|large):\s*[\"']?\.\./", text, re.MULTILINE):
                    log(
                        f"Upstream manifest warning attribution: {plugin.get('pluginId')}/"
                        f"{skill_file.parent.name} uses parent-relative icon metadata"
                    )

    for source_dir in selected_skill_dirs(root):
        raw_name = exposed_skill_name(source_dir / "SKILL.md")
        raw_owners.setdefault(raw_name, []).append(f"repo:{source_dir.name}")
    collisions = {name: owners for name, owners in raw_owners.items() if len(owners) > 1}
    if collisions:
        fail(f"Plugin/repository exposed-name collisions: {collisions}")
    if remote_unverified:
        message = (
            "Remote plugin manifests and skill inventories unverified (no local source path): "
            + ", ".join(sorted(remote_unverified))
        )
        if strict_prompt_discovery:
            fail(message + "; strict prompt discovery cannot establish complete remote skill inventory")
        log(message)
    log(f"Validated {local_verified} local enabled plugin manifests")


def parse_args() -> argparse.Namespace:
    parser = argparse.ArgumentParser(description="Validate Codex plugin ownership and discovery.")
    parser.add_argument("--source-only", action="store_true")
    parser.add_argument(
        "--strict-prompt-discovery",
        action="store_true",
        help="Fail when an enabled plugin skill is not exposed by codex debug prompt-input.",
    )
    parser.add_argument("--repo-root", type=Path, default=repo_root())
    parser.add_argument("--codex-bin", default=shutil.which("codex") or "codex")
    return parser.parse_args()


def main() -> int:
    args = parse_args()
    root = args.repo_root.resolve()
    expected = configured_plugins(root)
    validate_source_ownership(root)
    if not args.source_only:
        validate_runtime(
            root,
            args.codex_bin,
            expected,
            strict_prompt_discovery=args.strict_prompt_discovery,
            plugins_enabled=feature_enabled(args.codex_bin, "plugins"),
        )
    log("Codex plugin checks passed within reported source coverage")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
