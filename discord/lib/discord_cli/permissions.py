"""Permission names and channel overwrites."""
from __future__ import annotations

import re
from collections.abc import Iterable, Mapping
from typing import Any

from .errors import UsageError

PERMISSIONS = {
    "create_instant_invite": 0, "kick_members": 1, "ban_members": 2, "administrator": 3,
    "manage_channels": 4, "manage_guild": 5, "add_reactions": 6, "view_audit_log": 7,
    "priority_speaker": 8, "stream": 9, "view_channel": 10, "send_messages": 11,
    "send_tts_messages": 12, "manage_messages": 13, "embed_links": 14, "attach_files": 15,
    "read_message_history": 16, "mention_everyone": 17, "use_external_emojis": 18,
    "view_guild_insights": 19, "connect": 20, "speak": 21, "mute_members": 22,
    "deafen_members": 23, "move_members": 24, "use_vad": 25, "change_nickname": 26,
    "manage_nicknames": 27, "manage_roles": 28, "manage_webhooks": 29,
    "manage_guild_expressions": 30, "use_application_commands": 31, "request_to_speak": 32,
    "manage_events": 33, "manage_threads": 34, "create_public_threads": 35,
    "create_private_threads": 36, "use_external_stickers": 37, "send_messages_in_threads": 38,
    "use_embedded_activities": 39, "moderate_members": 40,
}


def parse_permissions(text: str | None) -> int:
    if not text:
        return 0
    bits = 0
    for item in re.split(r"[,\s]+", text.strip()):
        if not item:
            continue
        if item.isdigit():
            bits |= int(item)
        elif item.lower() in PERMISSIONS:
            bits |= 1 << PERMISSIONS[item.lower()]
        else:
            raise UsageError(f"unknown permission {item!r}; known: {', '.join(sorted(PERMISSIONS))}")
    return bits


def permission_names(bits: int) -> str:
    names = [name for name, bit in sorted(PERMISSIONS.items(), key=lambda kv: kv[1]) if bits & (1 << bit)]
    return ", ".join(names) or "none"


def overwrite_set(overwrites: Iterable[dict[str, Any]] | None) -> frozenset[tuple[str, int, int, int]]:
    return frozenset((o["id"], int(o.get("type", 0)), int(o.get("allow", 0)), int(o.get("deny", 0)))
                     for o in overwrites or [])


def perms_synced(channel: dict[str, Any], parent: dict[str, Any] | None) -> bool | None:
    """Whether a channel's overwrites equal its category's (None at the top, where nothing is inherited)."""
    if parent is None:
        return None
    return overwrite_set(channel.get("permission_overwrites")) == overwrite_set(parent.get("permission_overwrites"))


def overwrite_diff(before: Iterable[dict[str, Any]] | None, after: Iterable[dict[str, Any]] | None,
                   names: Mapping[str, str]) -> str:
    """What replacing overwrites `before` with `after` changes, per role or member; 'no change' when equal."""
    old = {o["id"]: o for o in before or []}
    new = {o["id"]: o for o in after or []}

    def rules(o: dict[str, Any] | None) -> str:
        if not o:
            return "nothing"
        parts = [f"{verb} {permission_names(int(o.get(verb, 0)))}" for verb in ("allow", "deny") if int(o.get(verb, 0))]
        return "; ".join(parts) or "nothing"
    changes = []
    for oid in sorted(old.keys() | new.keys()):
        if overwrite_set([old[oid]] if oid in old else []) == overwrite_set([new[oid]] if oid in new else []):
            continue
        kind = int((old.get(oid) or new.get(oid) or {}).get("type", 0))
        who = names.get(oid, f"{'member' if kind else 'role'} {oid}")
        changes.append(f"{who}: {rules(old.get(oid))} -> {rules(new.get(oid))}")
    return " | ".join(changes) or "no change"
