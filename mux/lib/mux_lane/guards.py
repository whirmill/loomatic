"""The mode of a gated guard: off (silent), warn (proceed, say so once, record it) or enforce (refuse).

One reader for every gated guard (lane_ownership, lane_admission, ...): `MUX_GUARD_<KEY>` for one call, else
`[guards] <key>` in this machine's ${XDG_CONFIG_HOME:-~/.config}/mux/config.toml, else warn.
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
    """The guard's mode; an invalid value (or an unreadable config.toml) warns once on stderr and reads as warn."""
    env = os.environ if environ is None else environ
    name = f"MUX_GUARD_{key.upper()}"
    if raw := env.get(name, "").strip():
        if raw in MODES:
            return raw
        print(f"warning: {name}={raw!r} is not one of {', '.join(MODES)}; using {DEFAULT_MODE}", file=sys.stderr)
        return DEFAULT_MODE
    path = Path(env.get("XDG_CONFIG_HOME") or Path(env.get("HOME") or Path.home()) / ".config") / "mux" / "config.toml"
    try:
        value = tomllib.loads(path.read_text()).get("guards", {}).get(key)
    except FileNotFoundError:
        return DEFAULT_MODE
    except (OSError, UnicodeDecodeError, tomllib.TOMLDecodeError, AttributeError) as error:
        print(f"warning: cannot read [guards] {key} in {path} ({error}); using {DEFAULT_MODE}", file=sys.stderr)
        return DEFAULT_MODE
    if value is None:
        return DEFAULT_MODE
    if value not in MODES:
        print(f"warning: {path}: [guards] {key} = {value!r} is not one of {', '.join(MODES)}; using {DEFAULT_MODE}",
              file=sys.stderr)
        return DEFAULT_MODE
    return value
