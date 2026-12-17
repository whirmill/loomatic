#!/usr/bin/env python3
"""Herdr plugin hook: pass each pane-state event of this Herdr server to the lane guard, the lane engine's generic
handler (mux_lane.guard), over the Herdr provider (mux_herdr.provider).

Runs with the event in HERDR_PLUGIN_EVENT_JSON (`event` and `data`; HERDR_PLUGIN_EVENT names the event when set) on
`pane.agent_status_changed`, `pane.exited` and `pane.closed`. The handler decides what is news (a blocked lane or a
fresh result nobody waits for, a coordinator pane idle or gone with lanes that need a wait, a gone service pane for
`mux-service closed`) and notifies through the provider: docs/mux.md, Capability differences (pane-state hook).

The library is the one the installed `lane` runs (the mux component's ~/.local/lib/mux, beside ~/.local/bin; the test
kit's LAUNCHER constant comes first), or the repository's beside this file; without it the hook does nothing. Silent
on any failure.
"""
from __future__ import annotations

import sys

# On a Python older than 3.11 (macOS's /usr/bin/python3 is 3.9) run again on the one the Loomatic bootstrap
# recorded, or stop with one line naming the fix. So this file must keep parsing there (no `match` statement).
if sys.version_info < (3, 11):
    import os
    _RECORDED = os.path.expanduser("~/.local/lib/loomatic/python3")
    _USABLE = os.path.isfile(_RECORDED) and os.access(_RECORDED, os.X_OK)
    if _USABLE and "LOOMATIC_PYTHON_REEXEC" not in os.environ:
        os.environ["LOOMATIC_PYTHON_REEXEC"] = "1"  # once: a 3.11+ clears it below, an old one (any pid) stops here
        os.execv(_RECORDED, [_RECORDED, os.path.abspath(__file__), *sys.argv[1:]])
    sys.exit(f"{os.path.basename(__file__)}: needs Python 3.11+, not {sys.version.split()[0]} ({sys.executable}), "
             + (f"and the one recorded at {_RECORDED} is not 3.11+ either" if _USABLE
                else f"and none is recorded at {_RECORDED}") + ": rerun the Loomatic bootstrap with Python 3.11+")
else:  # a launcher this one execs (mux -> herdr-*) checks its own interpreter again
    import os
    os.environ.pop("LOOMATIC_PYTHON_REEXEC", None)

import contextlib
import importlib.util
import json
import os
import shutil
from pathlib import Path


# The `lane` whose library comes first, "" for none: a module constant only the test kit sets, through the seam of
# mux_shared.constant (read here by hand: mux_shared is not importable before lib_dir runs).
LAUNCHER = ""


def launcher() -> str:
    """LAUNCHER, or the test kit's override ("laneguard.LAUNCHER" in LOOMATIC_TEST_CONSTANTS while its marker,
    LOOMATIC_TEST_HOME, is set)."""
    raw = os.environ.get("LOOMATIC_TEST_CONSTANTS")
    if not raw or not os.environ.get("LOOMATIC_TEST_HOME"):
        return LAUNCHER
    return str(json.loads(raw).get("laneguard.LAUNCHER", LAUNCHER))


def lib_dir() -> str | None:
    """The directory holding the lane engine (mux_lane), mux_provider and mux_shared, put on sys.path: where it is
    importable already, else the library the installed `lane` runs (launcher, lane on PATH, ~/.local/bin/lane:
    lib/mux or lib beside its bin), else the repository's beside this plugin; None without one."""
    with contextlib.suppress(ImportError, ValueError):
        spec = importlib.util.find_spec("mux_lane")
        if spec is not None and spec.submodule_search_locations:
            return str(Path(list(spec.submodule_search_locations)[0]).parent)
    roots = [Path(candidate).resolve().parent.parent
             for candidate in (launcher(), shutil.which("lane"), str(Path.home() / ".local/bin/lane"))
             if candidate and Path(candidate).is_file()]
    for lib in [path for root in roots for path in (root / "lib/mux", root / "lib")] + [
            Path(__file__).resolve().parent.parent.parent / "lib"]:
        if (lib / "mux_lane").is_dir() and (lib / "mux_provider.py").is_file():
            sys.dont_write_bytecode = True  # no __pycache__ in the repository or the installed copy
            sys.path.insert(0, str(lib))
            return str(lib)
    return None


def main() -> int:
    try:
        event = json.loads(os.environ.get("HERDR_PLUGIN_EVENT_JSON") or "{}")
        data = event.get("data") or {}
        kind = os.environ.get("HERDR_PLUGIN_EVENT") or event.get("event") or ""
        if not lib_dir():
            return 0
        import mux_provider
        from mux_lane import guard

        return guard.hook(mux_provider.provider("herdr", "laneguard"), kind, data.get("pane_id"),
                          data.get("agent_status"))
    except Exception:  # noqa: BLE001 - a hook never fails loudly
        return 0


if __name__ == "__main__":
    raise SystemExit(main())
