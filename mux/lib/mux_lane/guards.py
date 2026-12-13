"""Gated guards: a new restriction's mode, `off`, `warn` (the default) or `enforce`.

A guard named `key` reads the per-call variable MUX_GUARD_<KEY_UPPER> first, then `[guards] <key>` in this
machine's ${XDG_CONFIG_HOME:-~/.config}/mux/config.toml, else `warn`. An invalid value in either place is one
warning on stderr and `warn`. `warn` proceeds, prints one line naming what would have been refused and how to
enforce it and records it in the lane history; `enforce` refuses with the explicit way through; `off` is silent.
"""
from __future__ import annotations

import os
import sys
import tomllib
from collections.abc import Mapping
from pathlib import Path

MODES = ("off", "warn", "enforce")
DEFAULT_MODE = "warn"


def guard_mode(key: str, environ: Mapping[str, str] | None = None) -> str:
    """The mode of guard `key`: MUX_GUARD_<KEY_UPPER>, else `[guards] <key>` in mux's config.toml, else warn."""
    env = os.environ if environ is None else environ
    variable = f"MUX_GUARD_{key.upper()}"
    raw = env.get(variable)
    where = variable
    if not raw:
        base = env.get("XDG_CONFIG_HOME") or str(Path(env.get("HOME") or Path.home()) / ".config")
        path = Path(base) / "mux" / "config.toml"
        where = f"[guards] {key} in {path}"
        try:
            with path.open("rb") as handle:
                guards = tomllib.load(handle).get("guards")
        except FileNotFoundError:
            return DEFAULT_MODE
        except (OSError, tomllib.TOMLDecodeError) as error:
            print(f"warning: cannot read {path} ({error}); guard {key} stays {DEFAULT_MODE}", file=sys.stderr)
            return DEFAULT_MODE
        raw = guards.get(key) if isinstance(guards, dict) else None
        if raw is None:
            return DEFAULT_MODE
    if raw not in MODES:
        print(f"warning: {where} = {raw!r} is not one of {', '.join(MODES)}; guard {key} stays {DEFAULT_MODE}",
              file=sys.stderr)
        return DEFAULT_MODE
    return str(raw)
