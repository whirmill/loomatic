"""mux-layout's shared core, the same on Rex and Herdr: the tree planner and the commands' lifecycle (docs/mux.md,
mux-layout).

A tab's layout is a binary tree: a leaf is a pane ID (a Herdr pane, a Rex block), a Split divides its area
`direction` "right" (side by side) or "down" (stacked), its first child taking `ratio` of it. plan() builds the
target tree of main-left, main-top or grid around the main pane; placements() lists the moves that grow it from
its first leaf.

The commands (run: apply for a template or offload, collect, gather) are here too, over a LayoutBackend: what each
does, in which order, and what it answers. The LayoutBackend is the provider's (mux_provider.Provider.layout: the Rex
provider's RexLayout in mux_rex/layout.py, the Herdr provider's HerdrLayout in mux_herdr/layout.py): a thin adapter
that reads a tab's tree from its multiplexer, carries the moves out, says how a target is resolved there and opens a
preset's panes. The pickers are each multiplexer's own interface (a Rex action fed by `mux-layout --choices`, a
popup in herdr-layout), in its command.
Pure and standard library only (no multiplexer call of its own); installed as ~/.local/lib/mux/mux_layout_plan.py
(mux component), which herdr-layout puts on sys.path.
"""
from __future__ import annotations

import math
from dataclasses import dataclass
from collections.abc import Mapping, Sequence
from typing import Any, Protocol, Union

MIN_ROWS = 20  # shortest useful agent pane in a stacked column
MIN_COLS = 80  # narrowest useful agent pane in a row
MAIN_SHARE = 0.5  # main pane share beside a single column or row
MAIN_SHARE_GRID = 0.4  # main pane share beside several columns or rows
FALLBACK_LABEL = "lane"  # offloaded pane with neither label nor title
LABEL_CHARS = 32
TEMPLATES = ("main-left", "main-top", "grid", "offload")
COMMANDS = (*TEMPLATES, "collect", "gather")


class TargetError(ValueError):
    """A collect or gather target that names nothing, or more than one thing (resolve)."""


def resolve(kind: str, value: str, candidates: Mapping[str, str]) -> str:
    """A full ID, a unique ID suffix or a unique label, among candidates (ID -> label): collect's tabs and gather's
    destination on both backends."""
    if value in candidates:
        return value
    by_suffix = [cid for cid in candidates if cid.endswith(value)]
    if len(by_suffix) == 1:
        return by_suffix[0]
    by_label = [cid for cid, label in candidates.items() if label == value]
    if len(by_label) == 1:
        return by_label[0]
    if len(by_suffix) + len(by_label) > 1:
        raise TargetError(f"{value!r} matches more than one {kind}: use its full ID")
    raise TargetError(f"{value!r} is not {kind}")


@dataclass(frozen=True)
class Area:
    width: int
    height: int


@dataclass(frozen=True)
class Split:
    direction: str  # "right" or "down"; ratio is the first child's share
    ratio: float
    first: Node
    second: Node


Node = Union[str, Split]  # a pane ID or a split


def leaves(node: Node | None) -> list[str]:
    if node is None:
        return []
    if isinstance(node, str):
        return [node]
    return leaves(node.first) + leaves(node.second)


def shape(node: Node | None) -> Any:
    """The tree without ratios, to tell a rebalance from a rebuild."""
    if node is None or isinstance(node, str):
        return node
    return (node.direction, shape(node.first), shape(node.second))


def chain(panes: Sequence[Node], direction: str) -> Node:
    """Equal-sized panes one after another along direction."""
    if len(panes) == 1:
        return panes[0]
    return Split(direction, 1 / len(panes), panes[0], chain(panes[1:], direction))


def chunks(panes: list[str], size: int) -> list[list[str]]:
    return [panes[index:index + size] for index in range(0, len(panes), size)]


def beside(main: str, others: list[str], fit: int, outer: str, inner: str) -> Node:
    """Main first, then the others in lines of at most `fit` panes."""
    if not others:
        return main
    lines = math.ceil(len(others) / max(1, fit))
    per_line = math.ceil(len(others) / lines)
    rest = chain([chain(line, inner) for line in chunks(others, per_line)], outer)
    return Split(outer, MAIN_SHARE if lines == 1 else MAIN_SHARE_GRID, main, rest)


def plan(template: str, main: str, others: list[str], area: Area) -> Node:
    if template == "main-left":
        return beside(main, others, area.height // MIN_ROWS, "right", "down")
    if template == "main-top":
        return beside(main, others, area.width // MIN_COLS, "down", "right")
    if template == "grid":
        panes = [main, *others]
        columns = math.ceil(math.sqrt(len(panes)))
        return chain([chain(row, "right") for row in chunks(panes, columns)], "down")
    raise ValueError(f"unknown template {template!r}")


def placements(node: Node) -> list[tuple[str, str, str, float]]:
    """Moves (pane, direction, anchor, ratio) that grow the tree from its first leaf.

    Moving a pane beside a leaf replaces that leaf with a split whose first child is the leaf, so placing each
    split's second subtree next to the first leaf of its first subtree, outermost split first, reproduces the
    tree; `ratio` is the split's, for a backend that sets it as it creates the split (Rex).
    """
    if isinstance(node, str):
        return []
    move = (leaves(node.second)[0], node.direction, leaves(node.first)[0], node.ratio)
    return [move, *placements(node.first), *placements(node.second)]


def splits(node: Node) -> list[Split]:
    """Every split, outermost first."""
    if isinstance(node, str):
        return []
    return [node, *splits(node.first), *splits(node.second)]


def ratios(node: Node, path: tuple[bool, ...] = ()) -> list[tuple[list[bool], float]]:
    """Every split's path (False first, True second) and ratio, outermost first."""
    if isinstance(node, str):
        return []
    return [(list(path), node.ratio), *ratios(node.first, (*path, False)),
            *ratios(node.second, (*path, True))]


# The commands' lifecycle, over a backend -----------------------------------------------------------------------

class LayoutBackend(Protocol):
    """What the layout commands ask of a multiplexer, about the tab of a main pane. `tab` is the backend's own
    handle of one tab as tab_of() read it (a Rex window of one session view, a Herdr layout snapshot): the calls
    that take it act on that reading, never on a newer one."""

    scope: str  # "session" (Rex) | "workspace" (Herdr): where collect and gather find the other tabs

    def fail(self, message: str) -> Exception:
        """The backend's error for a command that cannot be done (raised by the caller)."""
        ...

    def tab_of(self, main: str) -> Any:
        """Main's tab now (Herdr unzooms it as it reads it)."""
        ...

    def tab_leaves(self, tab: Any) -> list[str]:
        """The panes of `tab`, in layout order."""
        ...

    def area(self, tab: Any, main: str) -> Area:
        """The tab's size in cells (a huge one when unknown: no wrapping)."""
        ...

    def arrange(self, tab: Any, main: str, target: Node) -> None:
        """Make `tab` hold `target` (main, its first leaf, stays where it is), the focus kept."""
        ...

    def offload(self, tab: Any, others: list[str]) -> None:
        """Move each of `others` into a new background tab of its own, named after the pane."""
        ...

    def other_tabs(self, main: str) -> dict[str, str]:
        """The other tabs of main's session or workspace: ID -> label, in tab order."""
        ...

    def tab_panes(self, tab_id: str) -> list[str]:
        """The panes of one of other_tabs()."""
        ...

    def bring(self, main: str, incoming: list[str]) -> None:
        """Move `incoming` (panes of other tabs) after main's tab mates, main-left around main."""
        ...

    def gather_destination(self, source: str, target: str) -> str:
        """The pane `target` names in another tab of source's session or workspace (fail() otherwise)."""
        ...

    def source_panes(self, source: str) -> list[str]:
        """The panes of source's tab, as gather_destination read it."""
        ...

    def focus(self, pane: str) -> None:
        ...

    def open_preset(self, preset: Any, main: str) -> str:
        """Open a preset's panes (mux_layout_presets.Preset) without focus: beside main in its tab (a preset without
        a tab), else in a new tab; once open it opens nothing again. What it did, in words."""
        ...


def pick(backend: LayoutBackend, kind: str, value: str, candidates: Mapping[str, str]) -> str:
    """resolve(), its TargetError as the backend's error."""
    try:
        return resolve(kind, value, candidates)
    except TargetError as error:
        raise backend.fail(str(error)) from None


def apply(backend: LayoutBackend, template: str, main: str) -> str:
    """A template (main-left, main-top, grid) around main, or offload: every other pane to a tab of its own."""
    tab = backend.tab_of(main)
    others = [pane for pane in backend.tab_leaves(tab) if pane != main]
    if template == "offload":
        if not others:
            return "nothing to offload"
        backend.offload(tab, others)
        return f"moved {len(others)} pane(s) to their own tabs"
    area = backend.area(tab, main)
    backend.arrange(tab, main, plan(template, main, others, area))
    return f"{template}: {len(others) + 1} pane(s)"


def collect(backend: LayoutBackend, main: str, targets: list[str]) -> str:
    """Every pane of the named tabs (full ID, unique ID suffix or unique label) beside main, main-left."""
    tabs = backend.other_tabs(main)
    chosen = list(dict.fromkeys(pick(backend, f"another tab of this {backend.scope}", target, tabs)
                                for target in targets))
    incoming = [pane for tab in chosen for pane in backend.tab_panes(tab)]
    backend.bring(main, incoming)
    return f"collected {len(incoming)} pane(s) from {len(chosen)} tab(s) beside {main}"


def gather(backend: LayoutBackend, source: str, target: str) -> str:
    """Every pane of source's tab beside the destination pane `target` names, main-left, and the focus on it (the
    emptied source tab is gone: the focus follows the panes)."""
    destination = backend.gather_destination(source, target)
    incoming = backend.source_panes(source)
    backend.bring(destination, incoming)
    backend.focus(destination)
    return f"gathered {len(incoming)} pane(s) beside {destination}"


def run(backend: LayoutBackend, command: str, main: str, targets: list[str]) -> str:
    """One layout command with its targets named (a picker, where a backend has one, chose them before)."""
    if command == "collect":
        return collect(backend, main, targets)
    if command == "gather":
        return gather(backend, main, targets[0])
    return apply(backend, command, main)
