"""Channel order and layout changes."""
from __future__ import annotations

from collections.abc import Iterable, Mapping
from dataclasses import dataclass
from typing import Any

from .config import THREAD_TYPES, VOICE_TYPES
from .format import normalized
from .permissions import overwrite_diff, perms_synced


# Layout: categories in order, each with its channels in order --------------------
def position_key(channel: dict[str, Any]) -> tuple[int, int]:
    return channel.get("position", 0), int(channel["id"])


def display_order(channels: Iterable[dict[str, Any]]) -> list[dict[str, Any]]:
    """Siblings as Discord shows them: text-like channels first, then voice and stage, each by position."""
    return sorted(channels, key=lambda c: (c.get("type") in VOICE_TYPES, *position_key(c)))


def current_layout(channels: list[dict[str, Any]]) -> tuple[list[str], dict[str | None, list[str]]]:
    """(category ids in order, {parent id or None for the top: child ids in display order}); threads excluded."""
    categories = sorted((c for c in channels if c.get("type") == 4), key=position_key)
    children: dict[str | None, list[str]] = {None: [], **{c["id"]: [] for c in categories}}
    for channel in display_order(c for c in channels if c.get("type") not in THREAD_TYPES and c.get("type") != 4):
        parent = channel.get("parent_id")
        children[parent if parent in children else None].append(channel["id"])
    return [c["id"] for c in categories], children


@dataclass
class LayoutChange:
    """The requests that turn the current layout into the wanted one, and what they do."""
    positions: list[dict[str, Any]]  # entries for PATCH /guilds/{id}/channels (change_plans splits them)
    syncs: list[tuple[dict[str, Any], dict[str, Any]]]  # (channel, category) whose overwrites get the category's
    lines: list[str]
    names: dict[str | None, str]  # id -> channel or category name; None -> the top


def layout_change(channels: list[dict[str, Any]], categories: list[str], children: dict[str | None, list[str]],
                  sync: set[str], only: set[str] | None = None, names: Mapping[str, str] | None = None) -> LayoutChange:
    """Diff a wanted layout against the guild's channels.

    Every container (the top, or a category) whose order or members change gets all its members renumbered
    0..n-1, so ties never decide the order. A channel that changes category carries parent_id, and
    lock_permissions when its new category is in `sync`; a channel that stays in a `sync` category with
    different overwrites gets the category's overwrites with its own request. `only` limits syncing to
    those channel ids.
    """
    by_id = {c["id"]: c for c in channels}
    kinds = {c["id"]: c.get("type", 0) for c in channels}
    now_categories, now_children = current_layout(channels)
    parent_now = {cid: parent for parent, ids in now_children.items() for cid in ids}
    label = {None: "(top)", **{cid: by_id[cid].get("name", cid) for cid in now_categories}}
    entries: dict[str, dict[str, Any]] = {}
    lines: list[str] = []
    if categories != now_categories:
        for index, cid in enumerate(categories):
            entries[cid] = {"id": cid, "position": index}
        lines.append("categories: " + " > ".join(label[c] for c in categories))
    for parent, wanted in children.items():
        wanted = normalized(wanted, kinds)
        moved_in = [cid for cid in wanted if parent_now.get(cid) != parent]
        if wanted == now_children.get(parent, []) and not moved_in:
            continue
        for index, cid in enumerate(wanted):
            entry = entries.setdefault(cid, {"id": cid})
            entry["position"] = index
            if cid in moved_in:
                entry["parent_id"] = parent
                if parent in sync and (only is None or cid in only):
                    entry["lock_permissions"] = True
        lines.append(f"{label[parent]}: " + ", ".join(
            f"#{by_id[c].get('name')}" + (f" (from {label[parent_now.get(c)]}"
                                           + (", permissions synced" if entries[c].get("lock_permissions") else "")
                                           + ")" if c in moved_in else "") for c in wanted))
    syncs = [(by_id[cid], by_id[parent]) for parent, ids in children.items() if parent in sync for cid in ids
             if (only is None or cid in only) and parent_now.get(cid) == parent
             and not perms_synced(by_id[cid], by_id[parent])]
    moved_synced = [(by_id[e["id"]], by_id[e["parent_id"]]) for e in entries.values() if e.get("lock_permissions")]
    lines += [f"permissions of #{c.get('name')} become {p.get('name')}'s: "
              + overwrite_diff(c.get("permission_overwrites"), p.get("permission_overwrites"), names or {})
              for c, p in moved_synced + syncs]
    names = {None: "the top", **{c["id"]: c.get("name", c["id"]) for c in channels}}
    return LayoutChange(list(entries.values()), syncs, lines, names)
