#!/usr/bin/env python3
"""Herdr plugin hook: name an agent's unnamed pane (and numbered tab) after its task.

Runs on `pane.agent_status_changed` with the event in HERDR_PLUGIN_EVENT_JSON. The
name is the task branch slug when the pane's cwd is a worktree on a branch other
than the default one, else a slug of the session title the agent sets (Claude
Code and Codex title the terminal after the task). A name someone else set (the
user, `herdr-lane start`, a coordinator) is never touched: only a label this
plugin wrote itself, recorded in HERDR_PLUGIN_STATE_DIR, may be updated.
Silent on any failure.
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

import json
import os
import re
import subprocess
import unicodedata
from pathlib import Path

MAX = 32  # Herdr agent-name limit, also used for labels
# Titles that name only the harness (the four Loomatic harnesses, Antigravity under its CLI names too) or a shell.
GENERIC = {"claude", "claude code", "codex", "pi", "agy", "antigravity", "antigravity-cli", "antigravity_cli",
           "antigravity cli", "zsh", "bash", "sh", "fish", "shell"}
DEFAULT_BRANCHES = {"main", "master", "trunk", "develop"}


def herdr(*args: str) -> dict:
    """A Herdr call's result; the same as laneguard's herdr() (each plugin is installed on its own, without the
    Herdr library), kept equal by scripts/test_herdr_laneguard.py."""
    binary = os.environ.get("HERDR_BIN_PATH") or "herdr"
    result = subprocess.run([binary, *args], capture_output=True, text=True, timeout=10)
    value = json.loads(result.stdout) if result.returncode == 0 and result.stdout.strip() else {}
    found = value.get("result") if isinstance(value, dict) else None
    return found if isinstance(found, dict) else {}


def slug(text: str) -> str:
    flat = unicodedata.normalize("NFKD", text).encode("ascii", "ignore").decode().lower()
    words = re.findall(r"[a-z0-9]+", flat)
    name = ""
    for word in words:
        candidate = f"{name}-{word}" if name else word
        if len(candidate) > MAX:
            break
        name = candidate
    if len(words) > name.count("-") + 1:  # cut short: drop a dangling short word
        name = re.sub(r"(-[a-z0-9]{1,2})+$", "", name)
    return name if re.fullmatch(r"[a-z][a-z0-9-]*", name or "") else ""


def branch_name(cwd: str) -> str:
    try:
        branch = subprocess.run(["git", "-C", cwd, "symbolic-ref", "--quiet", "--short", "HEAD"],
                                capture_output=True, text=True, timeout=5).stdout.strip()
    except (OSError, subprocess.TimeoutExpired):
        return ""
    return "" if not branch or branch in DEFAULT_BRANCHES else slug(branch.replace("/", " "))


def title_name(title: str, cwd: str) -> str:
    title = title.split(" | ")[0].strip()  # Codex appends " | <directory>"
    if title.lower() in GENERIC | {Path(cwd).name.lower()}:
        return ""
    return slug(title)


def recorded(state: Path, name: str) -> str | None:
    """The label this plugin recorded for a pane or tab (name)."""
    record = state / name
    return record.read_text() if record.is_file() else None


def main() -> int:
    try:
        event = json.loads(os.environ.get("HERDR_PLUGIN_EVENT_JSON") or "{}")
        pane_id = (event.get("data") or {}).get("pane_id")
        state = Path(os.environ["HERDR_PLUGIN_STATE_DIR"])
        if not pane_id:
            return 0
        pane = herdr("pane", "get", pane_id).get("pane") or {}
        if not pane.get("agent"):
            return 0
        record = state / ("pane-" + re.sub(r"[^A-Za-z0-9_-]", "_", pane_id))
        ours = recorded(state, record.name)
        label = pane.get("label")
        if label and label != ours:
            return 0  # named by someone else
        cwd = pane.get("foreground_cwd") or pane.get("cwd") or ""
        name = branch_name(cwd) or title_name(pane.get("terminal_title_stripped") or "", cwd)
        if not name or name == label:
            return 0
        state.mkdir(parents=True, exist_ok=True)
        herdr("pane", "rename", pane_id, name)
        record.write_text(name)
        tab_id = pane.get("tab_id")
        tab = next((t for t in herdr("tab", "list").get("tabs") or [] if t.get("tab_id") == tab_id), {})
        tab_record = state / ("tab-" + re.sub(r"[^A-Za-z0-9_-]", "_", str(tab_id)))
        tab_ours = recorded(state, tab_record.name)
        # Herdr numbers unnamed tabs; any other label is a name someone chose.
        if tab and (re.fullmatch(r"\d*", str(tab.get("label") or "")) or tab.get("label") == tab_ours):
            herdr("tab", "rename", tab_id, name)
            tab_record.write_text(name)
    except (OSError, ValueError, KeyError, subprocess.TimeoutExpired):
        return 0
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
