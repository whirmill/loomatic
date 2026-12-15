"""Channels, layout and permissions."""
from __future__ import annotations

import json
from pathlib import Path
from typing import Any

from .base import AppBase
from .client import Plan
from .config import CATEGORY_LIMIT, CHANNEL_TYPES, CREATE_TYPES, PLACEABLE_TYPES
from .errors import DiscordError, UsageError
from .format import channel_label, user_label
from .layout import current_layout, layout_change
from .permissions import overwrite_diff, parse_permissions, permission_names, perms_synced


class Channels(AppBase):
    # Admin
    def cmd_channel_create(self) -> None:
        guild = self.client.scoped_guild(self.args.guild)
        body: dict[str, Any] = {"name": self.args.name, "type": CREATE_TYPES[self.args.type]}
        if self.args.topic:
            body["topic"] = self.args.topic
        if self.args.category:
            categories = [c for c in self.client.channels(guild["id"]) if c.get("type") == 4
                          and (c["id"] == self.args.category or c["name"].casefold() == self.args.category.casefold())]
            if len(categories) != 1:
                raise UsageError(f"category {self.args.category!r} matches {len(categories)} categories in {guild['name']}")
            body["parent_id"] = categories[0]["id"]
        plan = Plan(f"create {self.args.type} channel #{self.args.name} in {guild['name']}", "POST",
                    f"/guilds/{guild['id']}/channels", body)
        self.done(plan, self.apply(plan))

    def cmd_channel_rename(self) -> None:
        channel = self.client.channel(self.args.channel, self.args.guild)
        plan = Plan(f"rename {channel_label(channel)} to #{self.args.name}", "PATCH", f"/channels/{channel['id']}",
                    {"name": self.args.name})
        self.done(plan, self.apply(plan))

    def placeable(self, ref: str, guild_id: str | None, types: set[int] = PLACEABLE_TYPES) -> dict[str, Any]:
        try:
            channel = self.client.channel(ref, guild_id, types, threads=False)
        except UsageError as error:
            if types == {4} and str(error).startswith("no channel"):
                raise UsageError(str(error).replace("no channel", "no category", 1)) from None
            raise
        if channel.get("type") not in types:
            what = "a category" if types == {4} else "a channel or category (not a thread)"
            kind = CHANNEL_TYPES.get(channel.get("type"), f"type {channel.get('type')}")
            raise UsageError(f"{channel_label(channel)} is a {kind}, not {what}")
        if guild_id and channel.get("guild_id") != guild_id:
            raise UsageError(f"{channel_label(channel)} is in another server")
        return channel

    def cmd_channel_move(self) -> None:
        a = self.args
        channel = self.placeable(a.channel, a.guild and self.client.guild(a.guild)["id"])
        guild_id, cid = channel["guild_id"], channel["id"]
        channels = self.client.channels(guild_id)
        by_id = {c["id"]: c for c in channels}
        categories, children = current_layout(channels)
        parent_of = {c: parent for parent, ids in children.items() for c in ids}
        anchor = self.placeable(a.before or a.after, guild_id) if (a.before or a.after) else None
        if anchor and anchor["id"] == cid:
            raise UsageError("a channel cannot go before or after itself")
        if channel.get("type") == 4:
            if a.category or a.top or a.sync_perms:
                raise UsageError("a category moves only among categories: use --before/--after another category, "
                                 "--first or --last")
            order = [c for c in categories if c != cid]
            if anchor:
                if anchor.get("type") != 4:
                    raise UsageError(f"{channel_label(anchor)} is not a category")
                index = order.index(anchor["id"]) + bool(a.after)
            elif a.first or a.last:
                index = 0 if a.first else len(order)
            else:
                raise UsageError("say where: --before/--after another category, --first or --last")
            order.insert(index, cid)
            change = layout_change(channels, order, {}, set())
            description = f"move category {channel.get('name')} to place {index + 1} of {len(order)} in the server"
        else:
            here = parent_of.get(cid)
            if anchor and anchor.get("type") == 4:
                raise UsageError(f"{channel_label(anchor)} is a category; to put a channel in it use --category")
            if a.category:
                target: str | None = self.placeable(a.category, guild_id, {4})["id"]
            elif a.top:
                target = None
            else:
                target = parent_of.get(anchor["id"]) if anchor else here
            where = by_id[target].get("name") if target else "the top (no category)"
            if anchor and parent_of.get(anchor["id"]) != target:
                raise UsageError(f"{channel_label(anchor)} is not in {where}")
            if a.sync_perms and target is None:
                raise UsageError("--sync-perms needs a category: channels at the top inherit nothing")
            siblings = [c for c in children.get(target, []) if c != cid]
            if target and target != here and len(siblings) + 1 > CATEGORY_LIMIT:
                raise UsageError(f"{where} already has {len(siblings)} channels; Discord allows {CATEGORY_LIMIT}")
            if anchor:
                index = siblings.index(anchor["id"]) + bool(a.after)
            elif a.first:
                index = 0
            elif a.last or target != here:
                index = len(siblings)
            elif a.sync_perms:
                index = children[here].index(cid)
            else:
                raise UsageError("nothing to change: give --category, --top, --before, --after, --first, --last "
                                 "or --sync-perms")
            siblings.insert(index, cid)
            wanted: dict[str | None, list[str]] = {target: siblings}
            if target != here:
                wanted[here] = [c for c in children[here] if c != cid]
            change = layout_change(channels, categories, wanted, {target} if a.sync_perms and target else set(), {cid})
            moving = target != here or siblings != children[here]
            description = (f"move {channel_label(channel)}"
                           + (f" from {by_id[here].get('name') if here else 'the top'}" if target != here else "")
                           + f" to {where}, place {index + 1} of {len(siblings)}" if moving
                           else f"sync the permissions of {channel_label(channel)} with {where}")
            if a.sync_perms:
                names = self.role_names(guild_id)
                diff = overwrite_diff(channel.get("permission_overwrites"), by_id[target].get("permission_overwrites"), names)
                description += f"; permissions become the category's: {diff}" if moving else f": {diff}"
        plans = self.change_plans(guild_id, change)
        if not plans:
            self.emit({"ok": True, "changed": False, "description": description},
                      f"nothing to change: {channel_label(channel)} is already there")
            return
        for plan in plans:
            plan.destructive = bool(a.sync_perms)
        if self.apply_all(description, plans, change.lines) is not None:
            self.emit({"ok": True, "changed": True, "description": description, "changes": change.lines},
                      f"ok: {description}")

    def cmd_layout(self) -> None:
        """The guild's layout as JSON: the file layout-apply reads (edit the order, then apply it)."""
        guild = self.client.scoped_guild(self.args.guild)
        channels = self.client.channels(guild["id"])
        by_id = {c["id"]: c for c in channels}
        categories, children = current_layout(channels)

        def item(cid: str, parent: str | None) -> dict[str, Any]:
            channel = by_id[cid]
            return {"id": cid, "name": channel.get("name"), "type": CHANNEL_TYPES.get(channel.get("type"), channel.get("type")),
                    "synced": perms_synced(channel, by_id[parent] if parent else None)}
        layout = {"guild": {"id": guild["id"], "name": guild["name"]},
                  "top": [item(c, None) for c in children[None]],
                  "categories": [{"id": p, "name": by_id[p].get("name"), "sync_permissions": False,
                                  "channels": [item(c, p) for c in children[p]]} for p in categories]}
        print(json.dumps(layout, indent=2, ensure_ascii=False), file=self.out)

    def cmd_layout_apply(self) -> None:
        a = self.args
        try:
            text = self.stdin.read() if a.file == "-" else Path(a.file).expanduser().read_text(encoding="utf-8")
            layout = json.loads(text)
        except (OSError, ValueError) as error:
            raise UsageError(f"cannot read the layout {a.file}: {error}") from None
        if not isinstance(layout, dict) or not isinstance(layout.get("categories"), list) \
                or not isinstance(layout.get("top", []), list):
            raise UsageError("a layout is an object with a 'categories' list (and an optional 'top' list); "
                             "start from: discord-bot layout --guild <server> > layout.json")
        file_guild = str((layout.get("guild") or {}).get("id") or "")
        guild = self.client.guild(a.guild) if a.guild else self.client.guild(file_guild) if file_guild else \
            self.client.scoped_guild(None)
        if file_guild and file_guild != guild["id"]:
            raise UsageError(f"the layout is for server {file_guild}, not {guild['name']} ({guild['id']})")
        channels = self.client.channels(guild["id"])
        by_id = {c["id"]: c for c in channels}
        seen: set[str] = set()

        def resolve(ref: Any, category: bool) -> str:
            types = {4} if category else PLACEABLE_TYPES - {4}
            if isinstance(ref, dict) and ref.get("id"):
                cid = str(ref["id"])
                if cid not in by_id:
                    raise UsageError(f"{ref.get('name') or cid} ({cid}) is not a channel of {guild['name']}")
                if by_id[cid].get("type") not in types:
                    raise UsageError(f"{channel_label(by_id[cid])} is listed as a {'category' if category else 'channel'}"
                                     f" but is a {CHANNEL_TYPES.get(by_id[cid].get('type'), 'thread')}")
            elif isinstance(ref, (str, dict)) and (ref if isinstance(ref, str) else ref.get("name")):
                cid = self.placeable(ref if isinstance(ref, str) else "#" + ref["name"], guild["id"], types)["id"]
            else:
                raise UsageError(f"a layout entry needs an id or a name: {json.dumps(ref, ensure_ascii=False)[:80]}")
            if cid in seen:
                raise UsageError(f"{channel_label(by_id[cid])} is listed twice")
            seen.add(cid)
            return cid

        top = [resolve(r, False) for r in layout.get("top", [])]
        categories, children, sync = [], {None: top}, set()
        for entry in layout["categories"]:
            if not isinstance(entry, (dict, str)):
                raise UsageError(f"a category entry is an object or a name: {json.dumps(entry)[:80]}")
            cat = resolve(entry, True)
            categories.append(cat)
            listed = entry.get("channels", []) if isinstance(entry, dict) else []
            if not isinstance(listed, list):
                raise UsageError(f"the channels of {by_id[cat].get('name')} must be a list")
            children[cat] = [resolve(r, False) for r in listed]
            if isinstance(entry, dict) and entry.get("sync_permissions") is True:
                sync.add(cat)
        now_categories, now_children = current_layout(channels)
        kept = [c for c in now_categories if c not in seen]
        categories += kept
        for parent, ids in now_children.items():
            rest = [c for c in ids if c not in seen]
            if rest:
                children.setdefault(parent, []).extend(rest)
                kept += rest
        full = [p for p, ids in children.items() if p and len(ids) > CATEGORY_LIMIT]
        if full:
            raise UsageError("over Discord's limit of 50 channels per category: "
                             + ", ".join(f"{by_id[p].get('name')} ({len(children[p])})" for p in full))
        change = layout_change(channels, categories, children, sync, names=self.role_names(guild["id"]) if sync else None)
        if kept:
            change.lines.append("not in the file, kept after the listed ones: "
                                + ", ".join(by_id[c].get("name", c) for c in kept))
        plans = self.change_plans(guild["id"], change)
        description = f"rearrange the channels of {guild['name']} as in {a.file}"
        if not plans:
            self.emit({"ok": True, "changed": False, "changes": change.lines},
                      [f"nothing to change: {guild['name']} already matches {a.file}"] + [f"  {l}" for l in change.lines])
            return
        if self.apply_all(description, plans, change.lines) is not None:
            self.emit({"ok": True, "changed": True, "description": description, "changes": change.lines},
                      [f"ok: {description}"] + [f"  {line}" for line in change.lines])

    def cmd_channel_delete(self) -> None:
        channel = self.client.channel(self.args.channel, self.args.guild)
        plan = Plan(f"DELETE channel {channel_label(channel)} and all its messages", "DELETE",
                    f"/channels/{channel['id']}", destructive=True)
        self.done(plan, self.apply(plan))

    def show_perms(self) -> None:
        """Read-only: a channel's or category's overwrites, per role or member, and whether it is synced."""
        a = self.args
        if a.target or a.allow or a.deny or a.inherit or a.clear:
            raise UsageError("--show only reads: drop the target and --allow/--deny/--inherit/--clear")
        channel = self.placeable(a.channel, a.guild and self.client.guild(a.guild)["id"])
        guild_id = channel["guild_id"]
        roles = self.role_names(guild_id)
        parent = next((c for c in self.client.channels(guild_id) if c["id"] == channel.get("parent_id")), None)
        synced = perms_synced(channel, parent)
        rows = []
        for o in sorted(channel.get("permission_overwrites", []), key=lambda o: (o["id"] != guild_id, int(o.get("type", 0)), o["id"])):
            if int(o.get("type", 0)) == 0:
                kind, name = "role", roles.get(o["id"], f"role {o['id']}")
            else:
                kind = "member"
                try:
                    member = self.client.request("GET", f"/guilds/{guild_id}/members/{o['id']}")
                    name = f"member {user_label(member['user'])}"
                except DiscordError:
                    name = f"member {o['id']} (not in the server)"
            allow, deny = int(o.get("allow", 0)), int(o.get("deny", 0))
            rows.append({"id": o["id"], "type": kind, "name": name, "allow": permission_names(allow),
                         "deny": permission_names(deny), "allow_bits": str(allow), "deny_bits": str(deny)})
        where = (f"in {parent.get('name')}, " + ("synced with it" if synced else "own permissions (differ from the category)")
                 if parent else "at the top (nothing inherited)")
        self.emit({"channel": {"id": channel["id"], "name": channel.get("name"),
                               "type": CHANNEL_TYPES.get(channel.get("type"), channel.get("type"))},
                   "category": {"id": parent["id"], "name": parent.get("name")} if parent else None,
                   "synced": synced, "overwrites": rows},
                  [f"{channel_label(channel)} {where}"]
                  + [f"  {r['name']}: allow {r['allow']} | deny {r['deny']}" for r in rows]
                  + ([] if rows else ["  no overwrites: the server's role permissions apply"]))

    def cmd_channel_perms(self) -> None:
        if self.args.show:
            self.show_perms()
            return
        if not self.args.target:
            raise UsageError("name the role, member or @everyone to change, or use --show to read")
        channel = self.client.channel(self.args.channel, self.args.guild)
        guild_id = channel["guild_id"]
        target_ref = self.args.target
        if target_ref.casefold() in ("@everyone", "everyone"):
            target, kind, label = {"id": guild_id}, 0, "@everyone"
        else:
            try:
                target, kind = self.client.role(guild_id, target_ref), 0
                label = f"role {target['name']}"
            except UsageError as error:
                if not str(error).startswith("no role"):
                    raise  # an ambiguous role name stays an error, never a member guess
                member = self.client.member(guild_id, target_ref)
                target, kind, label = member["user"], 1, f"member {user_label(member['user'])}"
        existing = next((o for o in channel.get("permission_overwrites", []) if o["id"] == target["id"]), None)
        allow = int(existing["allow"]) if existing else 0
        deny = int(existing["deny"]) if existing else 0
        if self.args.clear:
            plan = Plan(f"remove the permission overwrite for {label} on {channel_label(channel)} "
                        f"(was allow: {permission_names(allow)}; deny: {permission_names(deny)})",
                        "DELETE", f"/channels/{channel['id']}/permissions/{target['id']}", destructive=True)
            self.done(plan, self.apply(plan))
            return
        add_allow, add_deny = parse_permissions(self.args.allow), parse_permissions(self.args.deny)
        inherit = parse_permissions(self.args.inherit)
        if not (add_allow or add_deny or inherit):
            raise UsageError("give --allow, --deny, --inherit or --clear")
        new_allow = (allow | add_allow) & ~add_deny & ~inherit
        new_deny = (deny | add_deny) & ~add_allow & ~inherit
        plan = Plan(f"set permissions for {label} on {channel_label(channel)}: "
                    f"allow {permission_names(allow)} -> {permission_names(new_allow)}; "
                    f"deny {permission_names(deny)} -> {permission_names(new_deny)}",
                    "PUT", f"/channels/{channel['id']}/permissions/{target['id']}",
                    {"type": kind, "allow": str(new_allow), "deny": str(new_deny)}, destructive=True)
        self.done(plan, self.apply(plan))
