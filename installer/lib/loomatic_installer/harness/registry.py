"""The one registry of the AI harnesses the installer configures (#239, stage 15): each harness's names, contract,
skills root, settings and hook files, billing table and Rex and Herdr integration, in one place.

The installer's tables are projections of it (render_contracts.TARGETS and INSTALLED, skill_selection.TARGETS,
billing_config.HARNESSES and its labels, the overlay's billing dependents, herdr_agents.TARGETS and WRITES,
rex_agents.AGENTS) and the harness installers take their paths from it. Data only: standard library, no import of
another installer module (each of them may import this one). tools/loomux keeps its own per-kind tables (it never
imports the installer); tests/repo/test_harness_parity.py keeps them and this registry agreeing.

Antigravity has three names, all kept (user-visible machine-local inputs use the first): `antigravity` (the
installer key: component, `[antigravity]` in the billing overrides, contracts/antigravity.md), `antigravity-cli`
(Herdr's integration target) and `agy` (its command and mux's lane kind).
"""
from __future__ import annotations

from dataclasses import dataclass


@dataclass(frozen=True)
class Harness:
    key: str  # the installer key: the component, contracts/<key>.md, the billing table
    label: str  # as the install log and doctor name it
    lane_kind: str  # loomux's lane kind (tools/loomux)
    contract: str  # the rendered root contract, a repository path (render_contracts)
    installed_contract: str  # where bootstrap installs it, relative to the home
    skills: str | None  # the root of the exact shared skill copies (None: Codex mirrors whole directories)
    settings: str  # the settings file the installer merges, relative to the home
    settings_source: str  # its managed baseline, a repository path
    hooks: str | None  # the JSON hook file the installer merges (Claude's are in its settings)
    billing: bool  # a table of its own in ~/.config/loomatic/billing.local.toml (billing_config)
    rex_agent: bool  # an agent of `rex skill setup` (rex_agents)
    herdr_target: str  # its `herdr integration install` target (herdr_agents)
    herdr_home: str  # the directory that says it is set up in a home, for Herdr's step
    herdr_writes: tuple[str, ...]  # what that Herdr install writes (its hook and the file registering it)


CLAUDE = Harness(
    key="claude", label="Claude", lane_kind="claude",
    contract="dotfiles/claude/.claude/CLAUDE.md", installed_contract=".claude/CLAUDE.md",
    skills=".claude/skills",
    settings=".claude/settings.json", settings_source="dotfiles/claude/.claude/settings.json",
    hooks=".claude/settings.json",
    billing=True, rex_agent=True,
    herdr_target="claude", herdr_home=".claude",
    herdr_writes=(".claude/hooks/herdr-agent-state.sh", ".claude/settings.json"),
)
CODEX = Harness(
    key="codex", label="Codex", lane_kind="codex",
    contract="dotfiles/codex/.codex/AGENTS.md", installed_contract=".codex/AGENTS.md",
    skills=None,
    settings=".codex/config.toml", settings_source="dotfiles/codex/.codex/config.toml",
    hooks=".codex/hooks.json",
    billing=False, rex_agent=True,  # Codex keeps its own ~/.codex/config.local.toml
    herdr_target="codex", herdr_home=".codex",
    herdr_writes=(".codex/herdr-agent-state.sh", ".codex/hooks.json", ".codex/config.toml"),
)
PI = Harness(
    key="pi", label="Pi", lane_kind="pi",
    contract="dotfiles/pi/.pi/agent/AGENTS.md", installed_contract=".pi/agent/AGENTS.md",
    skills=".pi/agent/skills",
    settings=".pi/agent/settings.json", settings_source="dotfiles/pi/.pi/agent/settings.json",
    hooks=None,  # Pi's hooks are extensions of its packages
    billing=False, rex_agent=True,
    herdr_target="pi", herdr_home=".pi/agent",
    herdr_writes=(".pi/agent/extensions/herdr-agent-state.ts",),
)
ANTIGRAVITY = Harness(
    key="antigravity", label="Antigravity", lane_kind="agy",
    contract="dotfiles/antigravity/.gemini/GEMINI.md", installed_contract=".gemini/GEMINI.md",
    skills=".gemini/config/skills",
    settings=".gemini/antigravity-cli/settings.json",
    settings_source="dotfiles/antigravity/.gemini/antigravity-cli/settings.json",
    hooks=".gemini/config/hooks.json",
    billing=True, rex_agent=False,  # Rex does not support Antigravity (rex_agents.antigravity_stub)
    herdr_target="antigravity-cli", herdr_home=".gemini/config",
    herdr_writes=(".gemini/config/hooks/herdr-agent-state.sh", ".gemini/config/hooks.json"),
)
# Every harness, in the order the installer's tables list them.
HARNESSES: tuple[Harness, ...] = (CLAUDE, CODEX, PI, ANTIGRAVITY)
BY_KEY: dict[str, Harness] = {harness.key: harness for harness in HARNESSES}
