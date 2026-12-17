#!/usr/bin/env python3
from __future__ import annotations

import argparse
import json
import re
from datetime import date, datetime, time
import sys
from pathlib import Path
import tomllib

import billing_config
from harness.registry import CODEX
from bootstrap_sync import atomic_write_bytes

MANAGED_MARKER = "# Managed by loomatic bootstrap. Edit ~/.codex/config.local.toml for local overrides."
# Desktop owns these bridge transports; only its current config is authoritative.
# Plugin transports belong in plugin manifests, never in a copied root MCP table.
APP_BRIDGE_SERVERS = frozenset({"node_repl", "computer-use"})
APP_PLUGIN_SERVERS = frozenset({"cua_repl", "codex_app", "code-review"})
APP_MARKETPLACES = frozenset({"openai-bundled", "openai-primary-runtime"})

def parse_args() -> argparse.Namespace:
    parser = argparse.ArgumentParser(
        description="Render ~/.codex/config.toml from the repo baseline and optional local overrides."
    )
    parser.add_argument(
        "--repo-root",
        default=Path(__file__).resolve().parents[3],
        type=Path,
        help="Path to the Loomatic checkout root.",
    )
    parser.add_argument(
        "--home",
        default=Path.home(),
        type=Path,
        help="Home directory to render into.",
    )
    parser.add_argument(
        "--preserve-unmanaged",
        action="store_true",
        help="Skip writing when ~/.codex/config.toml exists without the managed marker.",
    )
    parser.add_argument(
        "--dry-run",
        action="store_true",
        help="Render and report the intended action without writing ~/.codex/config.toml.",
    )
    return parser.parse_args()


def load_toml(path: Path) -> dict:
    with path.open("rb") as handle:
        return tomllib.load(handle)


def merge(base: dict, overlay: dict) -> dict:
    merged = dict(base)
    for key, value in overlay.items():
        current = merged.get(key)
        if isinstance(current, dict) and isinstance(value, dict):
            merged[key] = merge(current, value)
        else:
            merged[key] = value
    return merged


def quote_key(key: str) -> str:
    if re.fullmatch(r"[A-Za-z0-9_-]+", key):
        return key
    return json.dumps(key, ensure_ascii=False)


def format_value(value) -> str:
    if isinstance(value, bool):
        return "true" if value else "false"
    if isinstance(value, int):
        return str(value)
    if isinstance(value, float):
        return repr(value)
    if isinstance(value, str):
        return json.dumps(value, ensure_ascii=False)
    if isinstance(value, (date, datetime, time)):
        return value.isoformat()
    if isinstance(value, dict):
        return "{ " + ", ".join(f"{quote_key(k)} = {format_value(v)}" for k, v in value.items()) + " }"
    if isinstance(value, list):
        return "[" + ", ".join(format_value(item) for item in value) + "]"
    raise TypeError(f"Unsupported TOML value type: {type(value)!r}")


def render_section(data: dict, path: tuple[str, ...] = ()) -> list[str]:
    lines: list[str] = []
    scalar_items = []
    table_items = []

    for key, value in data.items():
        if isinstance(value, dict):
            table_items.append((key, value))
        else:
            scalar_items.append((key, value))

    if path:
        lines.append("[" + ".".join(quote_key(part) for part in path) + "]")

    for key, value in scalar_items:
        lines.append(f"{quote_key(key)} = {format_value(value)}")

    for key, value in table_items:
        if lines:
            lines.append("")
        lines.extend(render_section(value, path + (key,)))

    return lines


def is_managed(path: Path) -> bool:
    try:
        with path.open("r", encoding="utf-8") as handle:
            first = handle.readline()
            return MANAGED_MARKER in first
    except FileNotFoundError:
        return False


def managed_project_trust(path: Path) -> dict:
    if not path.exists() or not is_managed(path):
        return {}

    try:
        existing = load_toml(path)
    except (OSError, tomllib.TOMLDecodeError):
        return {}

    projects = existing.get("projects")
    if not isinstance(projects, dict):
        return {}
    return {"projects": projects}


def remove_empty_table(config: dict, key: str) -> None:
    value = config.get(key)
    if isinstance(value, dict) and not value:
        del config[key]


def app_plugin_servers(config: dict) -> set[str]:
    """Read current app catalogs, not old cache versions or a network/CLI refresh.

    Known bundled names remain reserved when the app/catalog is absent. Unknown
    names require a valid local manifest; unavailable metadata never authorizes
    deleting a custom MCP. No plugin code is executed.
    """
    names = set(APP_PLUGIN_SERVERS)
    marketplaces = config.get("marketplaces", {})
    if not isinstance(marketplaces, dict):
        return names
    for name in APP_MARKETPLACES:
        entry = marketplaces.get(name, {})
        if not isinstance(entry, dict) or entry.get("source_type") != "local":
            continue
        source = entry.get("source")
        if not isinstance(source, str) or not Path(source).is_absolute():
            continue
        root = Path(source)
        try:
            catalog = json.loads((root / ".agents/plugins/marketplace.json").read_text())
            if not isinstance(catalog, dict) or catalog.get("name") != name:
                continue
            plugins = catalog.get("plugins", [])
            if not isinstance(plugins, list):
                continue
            for plugin in plugins:
                if not isinstance(plugin, dict):
                    continue
                location = plugin.get("source", {})
                if not isinstance(location, dict) or location.get("source") != "local":
                    continue
                relative = location.get("path")
                if not isinstance(relative, str):
                    continue
                folder = (root / relative).resolve()
                if not folder.is_relative_to(root.resolve()):
                    continue
                try:
                    manifest = json.loads((folder / ".codex-plugin/plugin.json").read_text())
                    if not isinstance(manifest, dict):
                        continue
                    definitions = manifest.get("mcpServers", {})
                    if isinstance(definitions, str):
                        path = (folder / definitions).resolve()
                        if not path.is_relative_to(folder):
                            continue
                        definitions = json.loads(path.read_text())
                    if isinstance(definitions, dict):
                        servers = definitions.get("mcpServers", definitions)
                        if isinstance(servers, dict):
                            names.update(k for k, v in servers.items() if isinstance(v, dict))
                except (OSError, ValueError):
                    continue
        except (OSError, ValueError):
            # Partial catalogs during app updates must not break headless bootstrap.
            continue
    return names


def remove_mcp_servers(config: dict, names: set[str] | frozenset[str]) -> bool:
    servers = config.get("mcp_servers")
    if not isinstance(servers, dict):
        return False
    removed = names.intersection(servers)
    for name in removed:
        del servers[name]
    remove_empty_table(config, "mcp_servers")
    return bool(removed)


def skill_selector(entry: dict) -> tuple[str, str]:
    """A [[skills.config]] entry's selector: its path or its name (Codex takes one of them); any other entry is
    keyed by its whole value, so it is kept as is."""
    for field in ("path", "name"):
        if isinstance(entry.get(field), str):
            return field, entry[field]
    return "entry", json.dumps(entry, sort_keys=True, default=str)


def merge_skill_configs(*configs: dict) -> dict:
    """Skill arrays are keyed by selector (path or name), a later config winning per selector: retain unrelated
    local/app choices."""
    entries: dict[tuple[str, str], dict] = {}
    for config in configs:
        skills = config.get("skills", {})
        listed = skills.get("config", []) if isinstance(skills, dict) else []
        for entry in listed if isinstance(listed, list) else []:
            if isinstance(entry, dict):
                entries[skill_selector(entry)] = entry
    return {"skills": {"config": list(entries.values())}} if entries else {}


def restrict_project_skills(config: dict, home: Path) -> bool:
    """Disable only ambient copies; retain their vendor sources and local settings."""
    paths = [home / ".agents/skills/use-railway/SKILL.md",
             home / ".codex/skills/use-railway/SKILL.md",
             home / ".codex/skills/azure-devops-pipeline-triage/SKILL.md"]
    # Discovery canonicalizes symlinks. Include both spellings so a later
    # vendor reinstall at the ordinary path remains disabled too.
    disabled = {str(path) for path in paths} | {str(path.resolve()) for path in paths}
    entries = config.setdefault("skills", {}).setdefault("config", [])
    before = [dict(entry) for entry in entries]
    entries[:] = [entry for entry in entries if entry.get("path") not in disabled]
    entries.extend({"path": path, "enabled": False} for path in sorted(disabled))
    return before != entries


def preserve_runtime_state(rendered: dict, existing: dict) -> None:
    """Keep state Codex writes into config.toml at runtime across managed renders.

    Hook trust and TUI/notice acknowledgements live in the rendered file itself.
    Managed baseline/overlay values still win.
    """
    for table in ("tui", "notice"):
        current = existing.get(table)
        if isinstance(current, dict):
            rendered[table] = merge(current, rendered.get(table, {}))
    hooks = existing.get("hooks")
    state = hooks.get("state") if isinstance(hooks, dict) else None
    if isinstance(state, dict) and state:
        target = rendered.setdefault("hooks", {})
        target["state"] = merge(state, target.get("state", {}))


def render_codex_config(
    repo_root: Path,
    home: Path,
    preserve_unmanaged: bool = False,
    *,
    dry_run: bool = False,
) -> str:
    repo_root = repo_root.resolve()
    home = home.resolve()

    baseline_path = repo_root / CODEX.settings_source
    overlay_path = home / ".codex/config.local.toml"
    output_path = home / CODEX.settings

    # Snapshot current app state before sanitizing the overlay. Do not recover
    # an absent bridge from the overlay: absence can be an intentional removal.
    existing = load_toml(output_path) if output_path.exists() else {}
    overlay = load_toml(overlay_path) if overlay_path.exists() else None
    # Prefer current catalog paths over stale overlay paths, with a first-install fallback.
    plugin_servers = app_plugin_servers(merge(overlay or {}, existing))
    if overlay is not None:
        overlay_changed = remove_mcp_servers(overlay, APP_BRIDGE_SERVERS | plugin_servers)
        # Catalog locations are app-generated too. Keeping an old location in
        # the overlay would undo discovery's current-state preference next run.
        local_marketplaces = overlay.get("marketplaces", {})
        if isinstance(local_marketplaces, dict):
            for name in APP_MARKETPLACES.intersection(local_marketplaces):
                del local_marketplaces[name]
                overlay_changed = True
            remove_empty_table(overlay, "marketplaces")
        if overlay_changed and not dry_run:
            overlay_body = "\n".join(render_section(overlay)).rstrip() + "\n"
            tomllib.loads(overlay_body)
            atomic_write_bytes(overlay_path, overlay_body.encode("utf-8"), mode=0o600)

    if preserve_unmanaged and output_path.exists() and not is_managed(output_path):
        changed = remove_mcp_servers(existing, plugin_servers)
        changed |= restrict_project_skills(existing, home)
        if changed:
            if dry_run:
                return f"Would remove obsolete Codex runtime state from unmanaged {output_path}"
            body = "\n".join(render_section(existing)).rstrip() + "\n"
            tomllib.loads(body)
            atomic_write_bytes(output_path, body.encode("utf-8"), mode=0o600)
            return f"Removed obsolete Codex runtime state from unmanaged {output_path}"
        return f"Keeping existing unmanaged {output_path}"

    rendered = load_toml(baseline_path)
    rendered = merge(rendered, managed_project_trust(output_path))
    # Live skill toggles stay, the baseline's own selectors win over them and the overlay wins over both.
    preserved_skills = merge_skill_configs(existing, rendered, overlay or {})
    if overlay is not None:
        rendered = merge(rendered, overlay)
    rendered = merge(rendered, preserved_skills)
    restrict_project_skills(rendered, home)
    current_marketplaces = existing.get("marketplaces", {})
    if isinstance(current_marketplaces, dict):
        for name in sorted(APP_MARKETPLACES.intersection(current_marketplaces)):
            rendered.setdefault("marketplaces", {})[name] = current_marketplaces[name]
    remove_mcp_servers(rendered, plugin_servers | APP_BRIDGE_SERVERS)
    live_servers = existing.get("mcp_servers", {})
    if isinstance(live_servers, dict):
        for name in sorted(APP_BRIDGE_SERVERS - plugin_servers):
            if name in live_servers:
                rendered.setdefault("mcp_servers", {})[name] = live_servers[name]

    preserve_runtime_state(rendered, existing)

    # Root-only orchestration is managed policy, not a stale overlay preference.
    # Keep local overlay bytes/other keys, but do not reactivate native children.
    for feature in ("multi_agent", "multi_agent_v2"):
        rendered.setdefault("features", {})[feature] = False
    # Engram is the shared memory: a stale overlay cannot re-enable native memories.
    rendered["features"]["memories"] = False
    memories = rendered.setdefault("memories", {})
    memories["generate_memories"] = False
    memories["use_memories"] = False

    # User-approved persistent policy wins over stale local plugin overrides.
    for plugin_id in ("template-creator@openai-primary-runtime",):
        rendered.setdefault("plugins", {}).setdefault(plugin_id, {})["enabled"] = False

    body = "\n".join(render_section(rendered)).rstrip() + "\n"
    if dry_run:
        return f"Would render {output_path}"

    atomic_write_bytes(output_path, f"{MANAGED_MARKER}\n\n{body}".encode("utf-8"), mode=0o600)
    return f"Rendered {output_path}"


def billing_notes(repo_root: Path, home: Path) -> list[str]:
    """The billing defaults ~/.codex/config.local.toml overrides and the root-only values it cannot change
    (billing_config.codex_notes): the install log and doctor report them."""
    overlay_path = home / ".codex/config.local.toml"
    overlay = load_toml(overlay_path) if overlay_path.exists() else None
    return billing_config.codex_notes(load_toml(repo_root / CODEX.settings_source), overlay)


def main() -> int:
    args = parse_args()
    print(
        render_codex_config(
            repo_root=args.repo_root,
            home=args.home,
            preserve_unmanaged=args.preserve_unmanaged,
            dry_run=args.dry_run,
        )
    )
    for note in billing_notes(args.repo_root, args.home):
        print(note)
    return 0


if __name__ == "__main__":
    sys.exit(main())
