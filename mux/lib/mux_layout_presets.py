"""The pane layout presets of mux-layout (docs/mux.md, "Layout presets"): which panes each one opens.

Backend-neutral: the Rex backend (mux_rex.layout) and herdr-layout place the panes this module describes.

  review   a new tab: lazygit in the current Git worktree, glow on a result file
  ops      a new tab: btop, lnav on the mux-job logs, and `mux-service list` refreshed

Every pane is an interactive shell that the backend types one line into, so quitting the tool leaves a shell
in the pane. When a tool is not installed (or the pane has nothing to show) the line prints a note naming
the fix instead, so a preset opens all its panes and never fails on a missing opt-in tool.

A preset opens only when the user runs `mux-layout <preset>`; nothing here focuses a pane, and a backend opens
every pane without focus, so a running coordinator keeps its focus.
"""
from __future__ import annotations

import os
import shlex
import shutil
from collections.abc import Mapping
from dataclasses import dataclass
from pathlib import Path

PRESETS = ("review", "ops")
DESCRIPTIONS = {
    "review": "A new tab: lazygit in this worktree and glow on a result file",
    "ops": "A new tab: btop, lnav on the mux-job logs and mux-service list",
}
FIRST_SHARE = 0.5  # the first pane's share of the width (the main pane's for a preset opened beside it)
SERVICES_REFRESH_S = 10
LABEL_CHARS = 32


class PresetError(Exception):
    """A preset cannot open (nothing was opened)."""


@dataclass(frozen=True)
class Pane:
    label: str  # the pane's label: `<preset>:<tool>`
    line: str  # the shell line typed into the pane
    cwd: str
    note: bool = False  # True: the line prints a note instead of running the tool


@dataclass(frozen=True)
class Preset:
    name: str
    tab: str | None  # the new tab's label; None: beside the main pane, in its tab
    first: Pane | None  # the new tab's left pane; None: the main pane stays the left one
    column: tuple[Pane, ...]  # the right column, top to bottom, of equal heights

    @property
    def panes(self) -> tuple[Pane, ...]:
        return ((self.first,) if self.first else ()) + self.column

    def labels(self) -> set[str]:
        return {pane.label for pane in self.panes}


def note_line(text: str) -> str:
    """A line that clears the typed command away and prints text."""
    return f"clear; printf '%s\\n' {shlex.quote(text)}"


def tool(name: str, env: Mapping[str, str]) -> str | None:
    return shutil.which(name, path=env.get("PATH", os.defpath))


def state_home(env: Mapping[str, str]) -> Path:
    return Path(env.get("XDG_STATE_HOME") or Path(env.get("HOME") or Path.home()) / ".local/state")


def in_git_worktree(directory: Path) -> bool:
    return any((parent / ".git").exists() for parent in (directory, *directory.parents))


def component_note(name: str, component: str, doc: str) -> str:
    return (f"{name} is not installed: it is the opt-in {component} component ({doc}); install it with "
            f"python3 scripts/bootstrap.py install --yes --components {component} in the Loomatic checkout")


def pane(preset: str, name: str, line: str, cwd: str, note: str | None) -> Pane:
    """The pane running line, or printing note when note is set."""
    label = f"{preset}:{name}"[:LABEL_CHARS]
    if note is not None:
        return Pane(label, note_line(f"{preset}: {note}"), cwd, True)
    return Pane(label, line, cwd)


def review(cwd: str, env: Mapping[str, str], result: str | None) -> Preset:
    """lazygit in cwd's worktree, glow on result (else on the lane state directory's Markdown, else cwd's)."""
    if result is not None:
        path = Path(cwd, result).expanduser()
        if not path.is_file():
            raise PresetError(f"review: no such file: {result}")
        target = str(path.resolve())
    else:
        lanes = state_home(env) / "herdr-lane"
        target = str(lanes) if lanes.is_dir() else None
    if not tool("lazygit", env):
        git_note: str | None = "lazygit is not installed: it is a default component (Loomatic bootstrap)"
    elif not in_git_worktree(Path(cwd)):
        git_note = f"not a Git worktree: {cwd}: run mux-layout review from the worktree to review"
    else:
        git_note = None
    glow_note = None if tool("glow", env) else component_note("glow", "glow", "docs/glow.md")
    if result is not None:
        glow_line = shlex.join(["glow", "-p", target or ""])
    else:
        glow_line = shlex.join(["glow", target]) if target else "glow"
    name = Path(result).stem if result is not None else ""
    tab = f"review:{name}"[:LABEL_CHARS] if name else "review"
    return Preset("review", tab, pane("review", "lazygit", "lazygit", cwd, git_note),
                  (pane("review", "glow", glow_line, cwd, glow_note),))


def ops(cwd: str, env: Mapping[str, str], backend: str) -> Preset:
    """btop, lnav on this backend's mux-job logs (else lnav's default logs), the services every 10 s."""
    btop_note = None if tool("btop", env) else (
        "btop is not installed (no Loomatic component): install it with the system package manager "
        "(brew install btop, pacman -S btop, apt install btop)")
    jobs = state_home(env) / "mux-job" / backend
    lnav_line = shlex.join(["lnav", str(jobs)]) if any(jobs.glob("*.log")) else "lnav"
    lnav_note = None if tool("lnav", env) else component_note("lnav", "lnav-jless", "docs/lnav-jless.md")
    services_note = None
    if not tool("watch", env):
        services_note = "watch is not installed: it is a default component (Loomatic bootstrap)"
    elif not tool("mux-service", env):
        services_note = "mux-service is not on PATH: sync the mux component (Loomatic bootstrap)"
    services_line = f"watch -n {SERVICES_REFRESH_S} mux-service list"
    return Preset("ops", "ops", pane("ops", "btop", "btop", cwd, btop_note),
                  (pane("ops", "lnav", lnav_line, cwd, lnav_note),
                   pane("ops", "services", services_line, cwd, services_note)))


def build(name: str, args: list[str], *, cwd: str, env: Mapping[str, str], backend: str) -> Preset:
    """The preset `mux-layout <name> [args]` opens; PresetError when it cannot open."""
    if name == "review" and len(args) <= 1:
        return review(cwd, env, args[0] if args else None)
    if name == "ops" and not args:
        return ops(cwd, env, backend)
    if name not in PRESETS:
        raise PresetError(f"unknown preset: {name} (presets: {', '.join(PRESETS)})")
    raise PresetError(f"usage: mux-layout {'review [FILE]' if name == 'review' else name}")


def opened(preset: Preset) -> str:
    """The one-line report of an opened preset."""
    tools = ", ".join(pane.label.split(":", 1)[1] for pane in preset.panes)
    where = "beside the main pane" if preset.tab is None else f"in tab {preset.tab}"
    notes = [pane.label.split(":", 1)[1] for pane in preset.panes if pane.note]
    tail = f"; a note instead of: {', '.join(notes)}" if notes else ""
    return f"{preset.name}: opened {tools} {where}, focus unchanged{tail}"
