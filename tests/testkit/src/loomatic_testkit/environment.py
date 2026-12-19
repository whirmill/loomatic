"""The environment of the source checks: what the pytest plugin gives every test (and its processes).

source_environment() sets what a source check needs (no bytecode, no global Git config, no Rex or Herdr agent setup,
no terminal notice); hermetic_env() then drops what a caller would leak into it (lane markers, XDG base directories,
every lane-heavy variable, the caller's multiplexer session and harness homes, the test kit's constants). The plugin
then points lane-heavy at its temporary home (plugin.heavy_dir).
"""
from __future__ import annotations

from collections.abc import Mapping

from lane_markers import without_lane_markers


def source_environment(environ: Mapping[str, str]) -> dict[str, str]:
    """The environment of the source checks."""
    env = dict(environ)
    env["PYTHONDONTWRITEBYTECODE"] = "1"
    # Hermetic checks must not read the user's global Git config (~/.gitconfig and its local include).
    env["GIT_CONFIG_GLOBAL"] = "/dev/null"
    # Never the real Rex CLI: an install into a temporary home skips rex skill setup (rex_agents.py).
    env["LOOMATIC_REX_AGENT_SETUP"] = "0"
    # Nor the real Herdr CLI: it skips herdr integration install too (herdr_agents.py).
    env["LOOMATIC_HERDR_AGENT_SETUP"] = "0"
    # No Rex notice on the terminal the gate runs in (loomux's shared.NoticeTerminal): a test opts in with its own pty.
    # Both names: loomux reads LOOMUX_NOTICE_TTY, and its former name MUX_NOTICE_TTY for one release (#310).
    env["LOOMUX_NOTICE_TTY"] = "none"
    env["MUX_NOTICE_TTY"] = "none"
    return env


HEAVY_PREFIX = "LANE_HEAVY_"  # lane-heavy's variables (loomux's heavy package: its prefix, slot and threads)
# The caller's multiplexer session and harness homes, never inherited by the source checks.
CALLER_VARIABLES = ("HERDR_ENV", "HERDR_SOCKET_PATH", "HERDR_PANE_ID", "REX_BLOCK", "REX_SESSION", "REX_SERVER",
                    "REX_BIN_DIR", "REX_APP", "LOOMUX_BACKEND", "MUX_BACKEND", "CODEX_HOME", "CLAUDE_CONFIG_DIR",
                    "PI_CODING_AGENT_DIR", "PI_ENGRAM_HOME")


def hermetic_env(env: dict[str, str]) -> dict[str, str]:
    """The source checks' environment, without the caller's lane exec-time guard."""
    # A lane keeps its guard active in its own commands, but source checks must behave the same way inside and
    # outside that lane (lane_markers.py: its variables, shim PATH entries and Git hook pairs).
    env = without_lane_markers(env)

    # The tests give each fixture its own HOME; an XDG base directory set by the caller (CI runners set
    # XDG_CONFIG_HOME) would point readers back at the real home.
    for key in ("XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"):
        env.pop(key, None)

    # Every caller LANE_HEAVY_* goes: its LANE_HEAVY_DIR (the plugin sets the run's own, so no test touches the real
    # slots), its settings (LANE_HEAVY_MAX, LANE_HEAVY_LANE_BUDGET) and what an outer `lane-heavy uv run pytest` exports
    # (LANE_HEAVY_SLOT, LANE_HEAVY_THREADS), so a test's lane-heavy never believes it already holds a slot. The
    # caller's multiplexer pane and the harness homes go too: a test must not reach the caller's Rex or Herdr session
    # or real config. So does a caller's LOOMATIC_TEST_CONSTANTS (constants.TEST_CONSTANTS): the plugin sets the marker
    # that makes it live, so an inherited one would change module constants across the whole run; a test sets its own.
    dropped = ("LOOMATIC_TEST_CONSTANTS", *CALLER_VARIABLES)
    return {key: value for key, value in env.items() if key not in dropped and not key.startswith(HEAVY_PREFIX)}
