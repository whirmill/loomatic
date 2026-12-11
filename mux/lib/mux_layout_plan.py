"""mux-layout's tree planner, the same on Rex and Herdr: the target split tree of a template and the moves that
grow it (docs/mux.md, mux-layout).

A tab's layout is a binary tree: a leaf is a pane ID (a Herdr pane, a Rex block), a Split divides its area
`direction` "right" (side by side) or "down" (stacked), its first child taking `ratio` of it. plan() builds the
target tree of main-left, main-top or grid around the main pane; placements() lists the moves that grow it from
its first leaf. The backends (herdr/bin/herdr-layout, mux_rex/layout.py) read the current tree from their
multiplexer and carry the moves out. Pure and standard library only; installed as ~/.local/lib/mux/mux_layout_plan.py
(mux component), which herdr-layout puts on sys.path.
"""
from __future__ import annotations

import math
from dataclasses import dataclass
from collections.abc import Mapping
from typing import Any, Union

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


def chain(panes: list[Node], direction: str) -> Node:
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
