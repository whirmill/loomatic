"""Rex backend of mux-layout: arrange the panes of one Rex tab around its main pane, on demand.

Same commands and semantics as herdr-layout (docs/herdr.md), in Rex terms: a session is the
workspace, a window is a tab, a block is a pane. The main pane is $REX_BLOCK (the calling pane, or
the focused one when the mux_layout action of docs/mux.md runs it) and never moves; the other
panes keep their order:

  main-left  main full height on the left, the others in a column on its right,
             wrapping into more columns when rows would get too short
  main-top   main full width on top, the others side by side below it
  grid       every pane in an even grid, main first
  offload    main alone in its tab, every other pane in its own new tab named
             after the pane's label (else its terminal title)
  collect    bring every pane of the named tabs of this session beside the main
             pane (the reverse of offload), as main-left around it
  gather     bring every pane of this tab beside a destination pane of another
             tab of this session, as main-left around it, and focus it
  menu       the pickers are Rex actions (docs/mux.md); `--choices` prints the
             items they show, for menu, collect and gather alike
  review [FILE], ops
             open a preset's panes (mux_layout_presets) in a new tab; none
             takes the focus

Rebuilding a tab detaches its other panes (session.detach_block keeps them running), then places
each one with session.move_block at its split ratio, so block IDs, processes and focus survive.
Re-applying the current template only resizes. It talks to Rex through the `rex` CLI. RexLayout is the Rex
provider's layout (mux_provider.Provider.layout); the commands are mux_layout_plan's, over it.
"""
from __future__ import annotations

import json
import os
import subprocess
import sys
from collections.abc import Mapping
from dataclasses import dataclass
from typing import Any

import mux_layout_plan
import mux_provider
from mux_layout_plan import (
    COMMANDS, FALLBACK_LABEL, LABEL_CHARS, TEMPLATES, Area, Node, Split, leaves, placements, plan, shape, splits,
)
from mux_layout_presets import FIRST_SHARE, PRESETS, Pane, Preset, PresetError, build, opened
from mux_rex import client

GENERIC_LABELS = frozenset({"", "shell"})  # Rex's own block labels, not the user's
SHELL_FLAVOR = "com.superlogical.terminal.shell"
PLACEHOLDER = ["/bin/sleep", "600"]  # holds a new tab open until the offloaded pane arrives
CALL_TIMEOUT_S = 30
DESCRIPTIONS = {
    "main-left": "Main pane on the left, the others in columns on its right",
    "main-top": "Main pane on top, the others in rows below it",
    "grid": "Every pane in an even grid, main first",
    "offload": "Main pane alone, every other pane in its own tab",
    "collect": "Bring the panes of other tabs beside the main pane",
    "gather": "Bring this tab's panes beside a pane of another tab",
}
USAGE = """usage: mux-layout {main-left,main-top,grid,offload}
       mux-layout collect WINDOW... | mux-layout gather BLOCK
       mux-layout {menu,collect,gather} --choices
       mux-layout ops | mux-layout review [FILE]

Rex backend (docs/mux.md): run it in a Rex terminal; the main pane is $REX_BLOCK. A WINDOW is a
tab of this session, a BLOCK a pane of another tab, each by full ID, unique ID suffix or unique
label. --choices prints the rex.ui.pick items of the picker actions as JSON. The presets open
panes without focus, in a new tab."""

EX_USAGE = 2
EX_FAILED = 1


class LayoutError(Exception):
    def __init__(self, message: str, status: int = EX_FAILED) -> None:
        super().__init__(message)
        self.status = status


REX_DIRECTIONS = {"right": "horizontal", "down": "vertical"}


@dataclass
class Window:
    window_id: str
    label: str
    root: Node | None  # the tiled layout; floating layers are left alone
    blocks: dict[str, dict[str, Any]]  # tiled block ID -> its view entry
    rects: dict[str, list[float]]  # tiled block ID -> [x, y, width, height], fractions of the window
    zoomed: str | None  # the zoomed block, which fills the window
    focused: str | None


def tree_from_layout(node: Mapping[str, Any], rects: dict[str, list[float]]) -> Node:
    if "block_id" in node:
        rects[node["block_id"]] = list(node.get("rect") or [0, 0, 1, 1])
        return node["block_id"]
    split = node["split"]
    direction = "right" if split["direction"] == "horizontal" else "down"
    return Split(direction, float(split.get("ratio", 0.5)), tree_from_layout(split["before"], rects),
                 tree_from_layout(split["after"], rects))


def parse_view(view: Mapping[str, Any]) -> list[Window]:
    """The session's windows in tab order, each with its tiled layout."""
    windows = []
    for entry in view.get("windows") or []:
        root: Node | None = None
        blocks: dict[str, dict[str, Any]] = {}
        rects: dict[str, list[float]] = {}
        for layer in entry.get("layers") or []:
            if layer.get("kind") != "tiled":
                continue
            if layer.get("layout"):
                root = tree_from_layout(layer["layout"], rects)
            blocks = {block["block_id"]: block for block in layer.get("blocks") or []}
        zoomed = entry.get("tiled_zoomed_block_id") or entry.get("zoomed_block_id") or None
        windows.append(Window(entry["window_id"], entry.get("label") or "", root, blocks, rects, zoomed,
                              entry.get("focused_block_id")))
    return windows


def rex_binary(env: Mapping[str, str]) -> str:
    """rex on PATH, else the one inside Rex.app (Rex terminals have it on PATH, other shells may not)."""
    found = client.find_rex((), env, executable=True)
    if found:
        return found
    raise LayoutError("rex not found on PATH or in Rex.app: install Rex or put rex on PATH", EX_USAGE)


class Rex:
    """The Rex control API through `rex api call`, attached to one session."""

    def __init__(self, binary: str, session: str) -> None:
        self.binary = binary
        self.session = session  # a session ID, or a block ID until the first view names the session

    def call(self, api_method: str, **params: Any) -> dict[str, Any]:
        method = api_method
        args = {key: value for key, value in params.items() if value is not None}
        command = client.command(self.binary, "api", "call", "-s", self.session, method, json.dumps(args))
        try:
            done = subprocess.run(command, capture_output=True, text=True, timeout=CALL_TIMEOUT_S, check=False)
        except (OSError, subprocess.TimeoutExpired) as exc:
            raise LayoutError(f"{method}: {exc}") from exc
        if done.returncode != 0:
            detail = done.stderr.strip() or done.stdout.strip() or f"exit status {done.returncode}"
            raise LayoutError(f"{method}: {detail}")
        text = done.stdout.strip()
        try:
            result = json.loads(text) if text else {}
        except json.JSONDecodeError as exc:
            raise LayoutError(f"{method}: unreadable reply: {text[:200]}") from exc
        return result if isinstance(result, dict) else {"result": result}

    def view(self) -> list[Window]:
        view = self.call("session.view")
        self.session = view.get("session_id") or self.session
        return parse_view(view)


def find_window(windows: list[Window], block: str) -> Window:
    for window in windows:
        if block in window.blocks or block in leaves(window.root):
            return window
    raise LayoutError(f"{block} is not a pane of a tab's tiled layout in this session")


def area_of(rex: Rex, window: Window, main: str) -> Area:
    """The tab's size in cells, from a terminal pane's size and its share of the tab.

    Only a size some app is driving counts: a terminal no app shows keeps a stale or default size.
    """
    for block in [main, *[pane for pane in leaves(window.root) if pane != main]]:
        rect = [0, 0, 1, 1] if block == window.zoomed else window.rects.get(block)
        if not rect or rect[2] <= 0 or rect[3] <= 0:
            continue
        try:
            size = rex.call("block.method", block_id=block, method="size")
        except LayoutError:
            continue
        if size.get("desired") == []:
            continue
        if size.get("columns") and size.get("rows"):
            return Area(round(size["columns"] / rect[2]), round(size["rows"] / rect[3]))
    return Area(10**6, 10**6)  # size unknown: no wrapping


def unzoom(rex: Rex, window: Window) -> None:
    if window.zoomed:
        # By window, not block: zooming a block focuses it.
        rex.call("session.zoom_block", window_id=window.window_id, zoom=False)


def realize(rex: Rex, target: Node, current: Node | None) -> None:
    """Make the tab whose layout is `current` hold `target`; its first leaf stays where it is.

    The tab's other panes are detached (still running) and placed back, with any panes of other
    tabs that `target` brings in (session.move_block takes them from their tab directly). If
    a call fails, panes still detached go back beside the anchor, so none is left out of sight.
    """
    anchor = leaves(target)[0]
    if shape(current) == shape(target):
        for split in splits(target):
            rex.call("session.resize_pane", direction=REX_DIRECTIONS[split.direction],
                     before_block_id=leaves(split.first)[0], after_block_id=leaves(split.second)[0],
                     ratio=split.ratio)
        return
    detached: list[str] = []
    try:
        for block in leaves(current):
            if block != anchor:
                rex.call("session.detach_block", block_id=block)
                detached.append(block)
        for block, direction, beside_block, ratio in placements(target):
            rex.call("session.move_block", block_id=block, anchor_block_id=beside_block,
                     direction=REX_DIRECTIONS[direction], side="after", ratio=ratio)
            if block in detached:
                detached.remove(block)
    except LayoutError:
        for block in detached:
            try:
                rex.call("session.move_block", block_id=block, anchor_block_id=anchor, direction="horizontal",
                         side="after")
            except LayoutError:
                pass
        raise


class RexLayout:
    """The Rex adapter of mux_layout_plan's commands (LayoutBackend): a tab is a Window of one session view, and
    the calls after a view act on that view (one `session.view` per command, as before the core held them)."""

    scope = "session"

    def __init__(self, rex: Rex) -> None:
        self.rex = rex
        self.windows: list[Window] = []
        self.tabs: dict[str, Window] = {}
        self.home: Window | None = None

    def fail(self, message: str) -> Exception:
        return LayoutError(message)

    def tab_of(self, main: str) -> Window:
        self.windows = self.rex.view()
        return find_window(self.windows, main)

    def tab_leaves(self, tab: Window) -> list[str]:
        return leaves(tab.root)

    def area(self, tab: Window, main: str) -> Area:
        return area_of(self.rex, tab, main)

    def arrange(self, tab: Window, main: str, target: Node) -> None:
        unzoom(self.rex, tab)
        realize(self.rex, target, tab.root)
        if tab.focused in [block for block in leaves(tab.root) if block != main]:
            # Detaching the focused pane moved focus to another one: give it back.
            self.rex.call("session.focus_block", block_id=tab.focused)

    def offload(self, tab: Window, others: list[str]) -> None:
        unzoom(self.rex, tab)
        for block in others:
            offload(self.rex, block, tab_label(self.rex, tab.blocks.get(block, {}), block))

    def other_tabs(self, main: str) -> dict[str, str]:
        self.windows = self.rex.view()
        self.tabs = {window.window_id: window for window in other_windows(self.windows, main)}
        return {wid: window.label for wid, window in self.tabs.items()}

    def tab_panes(self, tab_id: str) -> list[str]:
        return leaves(self.tabs[tab_id].root)

    def bring(self, main: str, incoming: list[str]) -> None:
        bring(self.rex, self.windows, main, incoming)

    def gather_destination(self, source: str, target: str) -> str:
        self.windows = self.rex.view()
        home = self.home = find_window(self.windows, source)
        try:
            mate = resolve("", target, {block: home.blocks.get(block, {}).get("label", "")
                                        for block in leaves(home.root)})
        except LayoutError:
            mate = None
        if mate is not None:
            raise LayoutError(f"gather: {mate} is already in this tab")
        labels = {block: window.blocks.get(block, {}).get("label", "")
                  for window in other_windows(self.windows, source) for block in leaves(window.root)}
        return resolve("a pane of another tab of this session", target, labels)

    def source_panes(self, source: str) -> list[str]:
        assert self.home is not None  # gather_destination read it
        return leaves(self.home.root)

    def focus(self, pane: str) -> None:
        self.rex.call("session.focus_block", block_id=pane)

    def open_preset(self, preset: Preset, main: str) -> str:
        return open_preset(self.rex, preset, main)


def apply(rex: Rex, template: str, main: str) -> str:
    """A template around main, or offload (mux_layout_plan.apply)."""
    return mux_layout_plan.apply(RexLayout(rex), template, main)


def offload(rex: Rex, block: str, label: str) -> None:
    """Move block into a new background tab named label.

    Rex makes a tab only with new panes, so a placeholder opens it, the block moves beside it and
    the placeholder closes.
    """
    created = rex.call("session.new_window", focus=False, window_label=label,
                       layout={"block": {"flavor": SHELL_FLAVOR, "label": "mux-layout",
                                         "options": {"command": PLACEHOLDER}}})
    placeholder = (created.get("block_ids") or [None])[0]
    if not placeholder:
        raise LayoutError("session.new_window: no block in the reply")
    try:
        rex.call("session.move_block", block_id=block, anchor_block_id=placeholder, direction="horizontal",
                 side="after")
    finally:
        rex.call("block.close", block_id=placeholder)


def tab_label(rex: Rex, block: Mapping[str, Any], block_id: str) -> str:
    """A pane's own label, else its terminal title, as the name of its tab."""
    name = block.get("label") or ""
    if name in GENERIC_LABELS:
        try:
            title = str(rex.call("block.method", block_id=block_id, method="title").get("title") or "")
        except LayoutError:
            title = ""
        name = strip_status(title)
    return (name.strip() or FALLBACK_LABEL)[:LABEL_CHARS]


def strip_status(title: str) -> str:
    """The title without the status glyphs and spaces agents put in front of it (a spinner, ✳)."""
    start = 0
    while start < len(title) and (title[start].isspace() or not title[start].isascii()):
        start += 1
    return title[start:]


def resolve(kind: str, value: str, candidates: Mapping[str, str]) -> str:
    """A full ID, a unique ID suffix or a unique label, among candidates (ID -> label): mux_layout_plan.resolve."""
    try:
        return mux_layout_plan.resolve(kind, value, candidates)
    except mux_layout_plan.TargetError as error:
        raise LayoutError(str(error)) from None


def other_windows(windows: list[Window], main: str) -> list[Window]:
    home = find_window(windows, main)
    return [window for window in windows if window.window_id != home.window_id and window.root is not None]


def bring(rex: Rex, windows: list[Window], main: str, incoming: list[str]) -> None:
    """Move blocks of other tabs after main's tab mates, main-left around main."""
    window = find_window(windows, main)
    others = [block for block in leaves(window.root) if block != main] + incoming
    area = area_of(rex, window, main)
    unzoom(rex, window)
    realize(rex, plan("main-left", main, others, area), window.root)
    # A block that had focus in its own tab takes focus along with it: give it back.
    rex.call("session.focus_block", block_id=window.focused or main)


def collect(rex: Rex, main: str, targets: list[str]) -> str:
    """Move every pane of the named tabs beside main, main-left (mux_layout_plan.collect)."""
    return mux_layout_plan.collect(RexLayout(rex), main, targets)


def gather(rex: Rex, source: str, target: str) -> str:
    """Move every pane of source's tab beside the destination pane, main-left, and focus it
    (mux_layout_plan.gather)."""
    return mux_layout_plan.gather(RexLayout(rex), source, target)


def menu_items() -> list[dict[str, str]]:
    return [{"id": name, "title": name, "subtitle": DESCRIPTIONS[name]} for name in COMMANDS]


def choices(rex: Rex, command: str, main: str) -> list[dict[str, str]]:
    """The rex.ui.pick items of the collect (other tabs) or gather (their panes) picker."""
    windows = rex.view()
    others = other_windows(windows, main)
    if command == "collect":
        return [{"id": window.window_id, "title": window.label or window.window_id,
                 "subtitle": f"{len(leaves(window.root))} pane(s)", "icon": "terminal"} for window in others]
    items = []
    for window in others:
        for block in leaves(window.root):
            entry = window.blocks.get(block, {})
            items.append({"id": block, "title": f"{window.label} · {entry.get('label') or block[-8:]}",
                          "subtitle": block, "icon": "terminal"})
    return items


def block_node(pane: Pane) -> dict[str, Any]:
    """A shell block that types the pane's line once its shell starts."""
    return {"block": {"flavor": SHELL_FLAVOR, "label": pane.label,
                      "options": {"cwd": pane.cwd, "initial_input": pane.line + "\n"}}}


def column_node(panes: tuple[Pane, ...]) -> dict[str, Any]:
    """The panes stacked top to bottom, of equal heights."""
    if len(panes) == 1:
        return block_node(panes[0])
    return {"split": {"direction": "vertical", "ratio": 1 / len(panes), "before": block_node(panes[0]),
                      "after": column_node(panes[1:])}}


def open_preset(rex: Rex, preset: Preset, main: str) -> str:
    """Open the preset's panes without focus: beside main in its tab (a preset without a tab), else in a new tab.

    Once open (a pane of its labels in main's tab, or a tab of its label) it opens nothing again.
    """
    windows = rex.view()
    if preset.tab is None:
        window = find_window(windows, main)
        taken = sorted({entry.get("label") for entry in window.blocks.values()} & preset.labels())
        if taken:
            return f"{preset.name} is already open in this tab ({', '.join(taken)})"
        unzoom(rex, window)  # else the new panes would open hidden behind the zoomed one
        rex.call("session.new_split", anchor_id=main, direction="horizontal", side="after", ratio=FIRST_SHARE,
                 focus=False, layout=column_node(preset.column))
        return opened(preset)
    if any(window.label == preset.tab for window in windows):
        return f"{preset.name} is already open: tab {preset.tab} (close it to open it again)"
    assert preset.first is not None
    rex.call("session.new_window", focus=False, window_label=preset.tab,
             layout={"split": {"direction": "horizontal", "ratio": FIRST_SHARE, "before": block_node(preset.first),
                               "after": column_node(preset.column)}})
    return opened(preset)


def run(rex: Rex, command: str, main: str, targets: list[str]) -> str:
    return mux_layout_plan.run(RexLayout(rex), command, main, targets)


def parse(argv: list[str]) -> tuple[str, list[str], bool]:
    """(command, targets, choices) or a usage error."""
    if not argv or argv[0] not in (*COMMANDS, "menu", *PRESETS):
        raise LayoutError(USAGE, EX_USAGE)
    command, rest = argv[0], argv[1:]
    if command in PRESETS:
        if "--choices" in rest or len(rest) > (1 if command == "review" else 0):
            raise LayoutError(USAGE, EX_USAGE)
        return command, rest, False
    if rest == ["--choices"]:
        if command not in ("menu", "collect", "gather"):
            raise LayoutError(USAGE, EX_USAGE)
        return command, [], True
    if "--choices" in rest:
        raise LayoutError(USAGE, EX_USAGE)
    if command == "menu" or (command in ("collect", "gather") and not rest):
        raise LayoutError(f"{command} picks interactively only through the Rex action (docs/mux.md); "
                          f"name the target, or print its items with `mux-layout {command} --choices`", EX_USAGE)
    if (command == "gather" and len(rest) > 1) or (command in TEMPLATES and rest):
        raise LayoutError(USAGE, EX_USAGE)
    return command, rest, False


def main(argv: list[str]) -> int:
    if argv in (["-h"], ["--help"]):
        print(USAGE)
        return 0
    env = os.environ
    try:
        command, targets, want_choices = parse(argv)
        if want_choices and command == "menu":
            print(json.dumps(menu_items()))
            return 0
        main_block = env.get("REX_BLOCK", "").strip()
        if not main_block:
            raise LayoutError("run it in a Rex terminal (no REX_BLOCK)", EX_USAGE)
        preset = None
        if command in PRESETS:
            try:
                preset = build(command, targets, cwd=os.getcwd(), env=env, backend="rex")
            except PresetError as exc:
                raise LayoutError(str(exc)) from exc
        rex_binary(env)  # no rex at all is a usage error (EX_USAGE), before the provider is asked
        # The Rex provider's layout of main's tab (mux_provider.Provider.layout): the commands run on it.
        layout: RexLayout = mux_provider.provider("rex", "mux-layout", error=lambda message, code: LayoutError(
            message)).layout(main_block)
        if want_choices:
            print(json.dumps(choices(layout.rex, command, main_block)))
        elif preset is not None:
            print(layout.open_preset(preset, main_block))
        else:
            print(mux_layout_plan.run(layout, command, main_block, targets))
    except LayoutError as exc:
        message = str(exc)
        print(message if message.startswith("usage:") else f"mux-layout: {message}", file=sys.stderr)
        return exc.status
    return 0
