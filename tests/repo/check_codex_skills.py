#!/usr/bin/env python3
from __future__ import annotations

import argparse
import os
import json
import re
import subprocess
import sys
from pathlib import Path

import tomllib

# The installer's engine (installer/lib/loomatic_installer, #174) holds skill_selection and codex_source_inventory:
# reachable whether or not this interpreter is the workspace's.
sys.path.append(str(Path(__file__).resolve().parents[2] / "installer/lib/loomatic_installer"))

import skill_selection
from codex_prompt_skills import available_skill_entry_lines, available_skill_names, implicit_invocation_allowed
from codex_source_inventory import CodexSourceInventory, selected_skill_dirs


# Shared method skills (skills/) Codex must load at runtime, like Pi and Claude.
WORKFLOW_SKILLS = {
    "database-workflow",
    "exploration",
    "git-publish-workflow",
    "forge-pr-workflow",
    "implementation",
    "incident-triage",
    "review",
    "security-audit",
}


# Codex's bundled .system skills the baseline turns off by name ([[skills.config]] in dotfiles/codex/.codex/config.toml).
DISABLED_SYSTEM_SKILLS = ("imagegen", "openai-docs", "skill-creator", "skill-installer")


def disabled_skill_names(config: dict) -> set[str]:
    """Names a config's [[skills.config]] entries turn off by name selector (the last entry per name wins)."""
    state: dict[str, bool] = {}
    skills = config.get("skills", {})
    listed = skills.get("config", []) if isinstance(skills, dict) else []
    if not isinstance(listed, list):
        return set()
    for entry in listed:
        if (
            isinstance(entry, dict)
            and "path" not in entry
            and isinstance(entry.get("name"), str)
            and isinstance(entry.get("enabled"), bool)
        ):
            state[entry["name"]] = entry["enabled"]
    return {name for name, enabled in state.items() if not enabled}


# Sub-agent wording a workflow skill must not carry: delegation rules live in the root contract.
STALE_ORCHESTRATION_MARKERS = (
    "If you are already running as",
    "do not delegate again to",
    "fork_context",
    "ROUTING_MODE=GENERIC_CHILD",
)


MAX_EXPOSED_SKILLS = 40
MAX_SKILL_METADATA_CHARS = 15_000

def repo_root() -> Path:
    return Path(__file__).resolve().parents[2]


def fail(message: str) -> None:
    print(f"[check_codex_skills] {message}", file=sys.stderr)
    raise SystemExit(1)


def log(message: str) -> None:
    print(f"[check_codex_skills] {message}")


def exposed_skill_name(skill_file: Path, fallback_name: str) -> str:
    try:
        text = skill_file.read_text(encoding="utf-8", errors="replace")
    except OSError:
        return fallback_name

    if not text.startswith("---\n"):
        return fallback_name

    end = text.find("\n---\n", 4)
    if end == -1:
        return fallback_name

    frontmatter = text[4:end]
    match = re.search(r'^name:\s*["\']?(.+?)["\']?\s*$', frontmatter, re.MULTILINE)
    if not match:
        return fallback_name
    return match.group(1).strip() or fallback_name


def validate_synced_skill_tree(target_dir: Path, label: str) -> str:
    skill_file = target_dir / "SKILL.md"

    if not target_dir.is_dir():
        fail(f"Missing synced {label} directory: {target_dir}")
    if target_dir.is_symlink():
        fail(f"{label.capitalize()} directory is still a symlink: {target_dir}")
    if not skill_file.is_file():
        fail(f"Missing {label} SKILL.md: {skill_file}")
    if skill_file.is_symlink():
        fail(f"{label.capitalize()} SKILL.md is still a symlink: {skill_file}")
    if any(path.is_symlink() for path in target_dir.rglob("*")):
        fail(f"{label.capitalize()} contains nested symlinks instead of real synced files: {target_dir}")

    return exposed_skill_name(skill_file, target_dir.name)


def orchestrating_skill_problems(source_dir: Path) -> list[str]:
    skill_name = source_dir.name
    skill_file = source_dir / "SKILL.md"
    if not skill_file.is_file():
        return [f"Missing source SKILL.md for orchestrating skill: {skill_name}"]
    found: list[str] = []
    text = skill_file.read_text(encoding="utf-8", errors="replace")
    normalized = " ".join(text.split())
    exposed_name = exposed_skill_name(skill_file, skill_name)
    if exposed_name != skill_name:
        found.append(f"{skill_name}: frontmatter name must match directory name, got {exposed_name!r}")

    # Delegation invariants live in AGENTS.md and its dedicated contract check.
    # Skill entrypoints may refer to that contract without repeating boilerplate.
    present = [marker for marker in STALE_ORCHESTRATION_MARKERS if marker in normalized]
    if present:
        found.append(f"{skill_name}: stale sub-agent orchestration wording: {', '.join(present)}")
    return found


# Retired source paths that must not be recreated (path relative to the repository, what it was).
RETIRED_PATHS = (
    ("dotfiles/codex/.codex/generated", "Versioned generated Codex snapshots are no longer allowed"),
    ("dotfiles/codex/.codex/skills", "Vendored Codex skill catalog is retired and must not be recreated"),
    ("dotfiles/codex/.codex/fetched-skills.toml", "Fetched Codex skill manifest is retired and must not be recreated"),
)


def retired_path_problems(root: Path) -> list[str]:
    return [f"{message}: {root / relative}" for relative, message in RETIRED_PATHS if (root / relative).exists()]


def source_problems(root: Path) -> list[str]:
    """The source-level problems of the selected skills and the baseline's skill policy (empty when they hold); the
    pytest suite test_codex_skills.py runs them directly, the CLI (without --source-only) adds the installed runtime."""
    found = retired_path_problems(root)
    source_skill_dirs = selected_skill_dirs(root)
    runtime_skill_names = {path.name for path in source_skill_dirs}
    missing_workflows = sorted(WORKFLOW_SKILLS - runtime_skill_names)
    if missing_workflows:
        found.append("Workflow skills are not installed as runtime skills: " + ", ".join(missing_workflows))
    for source_dir in source_skill_dirs:
        if source_dir.name in WORKFLOW_SKILLS:
            found.extend(orchestrating_skill_problems(source_dir))

    with (root / "dotfiles/codex/.codex/config.toml").open("rb") as handle:
        baseline_disabled = disabled_skill_names(tomllib.load(handle))
    if missing := sorted(set(DISABLED_SYSTEM_SKILLS) - baseline_disabled):
        found.append("Baseline [[skills.config]] does not turn off these .system skills by name: " + ", ".join(missing))
    return found


def main() -> int:
    parser = argparse.ArgumentParser(
        description="Validate the Codex runtime skills (shared skills/) and their runtime exposure."
    )
    parser.add_argument(
        "--source-only",
        action="store_true",
        help="Validate selected source skills and contracts without $CODEX_HOME or Codex runtime checks.",
    )
    args = parser.parse_args()
    root = repo_root()
    codex_home = Path(os.environ.get("CODEX_HOME", Path.home() / ".codex"))
    target_skills_base = codex_home / "skills"

    if problems := source_problems(root):
        for problem in problems[:-1]:
            print(f"[check_codex_skills] {problem}", file=sys.stderr)
        fail(problems[-1])
    if not args.source_only and not target_skills_base.is_dir():
        fail(f"Missing target skills directory: {target_skills_base}")
    source_skill_dirs = selected_skill_dirs(root)

    if args.source_only:
        log("Selected source skills and orchestration contracts passed")
        return 0

    installed_home = codex_home.parent if codex_home.name == ".codex" else Path.home()
    live_skill_dirs = CodexSourceInventory(root).selected_skill_dirs(
        skill_selection.enabled_optional(root, installed_home)
    )
    managed_skills = sorted(path.name for path in live_skill_dirs)
    if not managed_skills:
        fail("No managed custom runtime skills found")

    expected_names: dict[str, str] = {}
    for skill_name in managed_skills:
        expected_names[skill_name] = validate_synced_skill_tree(target_skills_base / skill_name, "skill")
        log(f"Layout ok for {skill_name}")

    result = subprocess.run(
        ["codex", "debug", "prompt-input", "codex skill smoke test"],
        text=True,
        capture_output=True,
        check=False,
    )
    if result.returncode != 0:
        fail(f"codex debug prompt-input failed: {result.stderr.strip() or result.stdout.strip()}")

    try:
        prompt_input_payload = json.loads(result.stdout)
    except json.JSONDecodeError:
        fail("codex debug prompt-input returned invalid JSON")

    discovered_names = available_skill_names(prompt_input_payload)
    if not discovered_names:
        fail("Could not extract the Available skills list from codex debug prompt-input")
    # The installed config (baseline plus overlay) decides; a name it turns off must not reach the prompt.
    installed_config = codex_home / "config.toml"
    if installed_config.is_file():
        with installed_config.open("rb") as handle:
            advertised = sorted(disabled_skill_names(tomllib.load(handle)) & set(discovered_names))
        if advertised:
            fail("Skills turned off by name are still advertised to the model: " + ", ".join(advertised))

    for skill_name, exposed_name in sorted(expected_names.items()):
        # A user-invoked skill (e.g. finish-pr) must stay out of the model prompt.
        if not implicit_invocation_allowed(target_skills_base / skill_name):
            if exposed_name in discovered_names:
                fail(f"Explicit-only skill is advertised to the model: {skill_name}")
            log(f"Explicit-only skill stays out of the prompt: {skill_name}")
            continue
        if exposed_name not in discovered_names:
            fail(
                f"Prompt input did not include discovered skill: {skill_name} "
                f"(exposed as {exposed_name})"
            )
        log(f"Prompt discovery ok for {skill_name} ({exposed_name})")

    source_names: dict[str, list[str]] = {}
    for source_dir in source_skill_dirs:
        name = exposed_skill_name(source_dir / "SKILL.md", source_dir.name)
        source_names.setdefault(name, []).append(source_dir.name)
    collisions = {
        name: dirs for name, dirs in source_names.items() if len(dirs) > 1
    }
    if collisions:
        fail(f"Source skill exposed-name collisions: {collisions}")

    entry_lines = available_skill_entry_lines(prompt_input_payload)
    metadata_chars = sum(len(line) + 1 for line in entry_lines)
    if len(entry_lines) > MAX_EXPOSED_SKILLS:
        fail(f"Prompt exposes {len(entry_lines)} skills; budget is {MAX_EXPOSED_SKILLS}")
    if metadata_chars > MAX_SKILL_METADATA_CHARS:
        fail(f"Prompt skill metadata is {metadata_chars} chars; budget is {MAX_SKILL_METADATA_CHARS}")
    if len(discovered_names) != len(entry_lines):
        fail("Prompt contains duplicate exposed skill names")
    log(f"Prompt budget ok: {len(entry_lines)} skills, {metadata_chars} metadata chars")

    log("All managed custom skills passed layout and prompt discovery checks")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
