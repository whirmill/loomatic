"""An environment without the lane markers the lane exec-time guard recognises.

A delegated lane exports LOOMATIC_LANE and its siblings (LOOMATIC_LANE_SHIMS alone marks an unnamed lane), puts its
shim directory on PATH and injects `hook.loomatic-lane-guard.*` pairs through GIT_CONFIG_KEY_n/VALUE_n. The guard
also counts the former DOTFILES_LANE* variables and `hook.dotfiles-lane-guard.*` pairs of a lane started before the
rename to Loomatic as marks of a lane (an unnamed one: mux_shared.FORMER_LANE_VAR). A check that builds its own fake
environment must behave the same inside and outside a lane, so it drops all of them; the lane itself, and every
command it runs outside such a check, stays guarded. check_all.hermetic_env (the source checks)
and the runtime checks that build a fake environment share this; lane_markers.mjs is the Node twin
(test_lane_markers.mjs keeps them equal).
"""
from __future__ import annotations

import os
from collections.abc import Mapping
from pathlib import Path

SHIM_MARKER = "lane-shim.sh"
GUARD_HOOKS = ("hook.loomatic-lane-guard.", "hook.dotfiles-lane-guard.")
LANE_PREFIXES = ("LOOMATIC_LANE", "DOTFILES_LANE")


def is_lane_variable(key: str) -> bool:
    """LOOMATIC_LANE and every LOOMATIC_LANE_* variable, and the former DOTFILES_LANE ones."""
    return key in LANE_PREFIXES or key.startswith(tuple(prefix + "_" for prefix in LANE_PREFIXES))


def without_lane_markers(environ: Mapping[str, str]) -> dict[str, str]:
    """A copy of ENVIRON without lane variables, shim PATH entries and the guard's Git config pairs."""
    env = {key: value for key, value in environ.items() if not is_lane_variable(key)}
    # Match the marker file, not a particular installation path: the worktree and installed shims can differ, and
    # PATH can contain the same shim directory more than once.
    path = env.get("PATH")
    if path is not None:
        env["PATH"] = os.pathsep.join(
            entry for entry in path.split(os.pathsep)
            if not (entry and (Path(entry) / SHIM_MARKER).is_file())
        )

    # Remove only the injected hook pairs. Preserve unrelated Git config environment pairs and compact their
    # indexes so Git still reads them.
    count_text = env.get("GIT_CONFIG_COUNT", "")
    count = int(count_text) if count_text.isascii() and count_text.isdecimal() else -1
    if 0 <= count <= 1000:
        pairs = []
        for index in range(count):
            key = env.get(f"GIT_CONFIG_KEY_{index}")
            value = env.get(f"GIT_CONFIG_VALUE_{index}")
            if key is not None and key.startswith(GUARD_HOOKS):
                continue
            pairs.append((key, value))
        for key in tuple(env):
            if key.startswith(("GIT_CONFIG_KEY_", "GIT_CONFIG_VALUE_")) and key.rsplit("_", 1)[-1].isdigit():
                env.pop(key)
        if pairs:
            env["GIT_CONFIG_COUNT"] = str(len(pairs))
            for index, (key, value) in enumerate(pairs):
                if key is not None:
                    env[f"GIT_CONFIG_KEY_{index}"] = key
                if value is not None:
                    env[f"GIT_CONFIG_VALUE_{index}"] = value
        else:
            env.pop("GIT_CONFIG_COUNT", None)
    return env
