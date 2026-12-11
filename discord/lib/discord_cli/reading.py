"""Commands that only look."""
from __future__ import annotations

import re
from typing import Any

from .base import AppBase
from .config import CHANNEL_TYPES
from .errors import UsageError, WaitTimeout
from .format import (
    channel_label, format_message, hide_attachment_urls, hide_webhook_secret, parse_duration, user_label,
    webhook_line,
)
from .layout import current_layout
from .permissions import permission_names, perms_synced


class Reading(AppBase):
    # Reads
    def cmd_guilds(self) -> None:
        guilds = self.client.guilds()
        self.emit([{"id": g["id"], "name": g["name"]} for g in guilds],
                  [f"{g['id']}  {g['name']}" for g in guilds] or ["the bot is in no server"])

    def cmd_channels(self) -> None:
        """Categories in order, each with its channels as Discord shows them; marks channels with their own permissions."""
        guilds = [self.client.guild(self.args.guild)] if self.args.guild else self.client.guilds()
        data, lines = [], []
        for guild in guilds:
            channels = self.client.channels(guild["id"])
            by_id = {c["id"]: c for c in channels}
            categories, children = current_layout(channels)
            lines.append(f"{guild['name']} ({guild['id']})")
            for parent in [None, *categories]:
                indent = "  "
                if parent:
                    category = by_id[parent]
                    data.append({"guild_id": guild["id"], "guild": guild["name"], "id": parent, "name": category.get("name"),
                                 "type": "category", "category": None, "parent_id": None,
                                 "position": category.get("position"), "synced": None})
                    lines.append(f"  {category.get('name')}  {parent}  category, {len(children[parent])} channels")
                    indent = "    "
                for cid in children[parent]:
                    channel = by_id[cid]
                    kind = CHANNEL_TYPES.get(channel.get("type"), str(channel.get("type")))
                    synced = perms_synced(channel, by_id[parent] if parent else None)
                    data.append({"guild_id": guild["id"], "guild": guild["name"], "id": cid, "name": channel.get("name"),
                                 "type": kind, "category": by_id[parent].get("name") if parent else None,
                                 "parent_id": parent, "position": channel.get("position"), "synced": synced})
                    lines.append(f"{indent}#{channel.get('name')}  {cid}  {kind}"
                                 + ("  (own permissions)" if synced is False else ""))
        self.emit(data, lines)

    def cmd_read(self) -> None:
        channel = self.client.channel(self.args.channel, self.args.guild)
        messages = self.client.request("GET", f"/channels/{channel['id']}/messages",
                                       query={"limit": self.args.limit, "after": self.args.after, "before": self.args.before})
        messages = hide_attachment_urls(sorted(messages, key=lambda m: int(m["id"])), self.args.show_url)
        self.emit(messages, [format_message(m) for m in messages] or [f"no messages in {channel_label(channel)}"])

    def cmd_wait(self) -> None:
        channel = self.client.channel(self.args.channel, self.args.guild)
        timeout = parse_duration(self.args.timeout)
        own_id = self.client.me()["id"]
        wanted = None
        if self.args.from_user:
            wanted = self.args.from_user.strip()
            mention = re.fullmatch(r"<@!?(\d+)>", wanted)
            wanted = (mention.group(1) if mention else wanted.removeprefix("@")).casefold()
        cursor = self.args.after
        deadline = self.client.clock() + timeout
        interval = 2.0
        while True:
            batch = self.client.request("GET", f"/channels/{channel['id']}/messages", query={"limit": 100, "after": cursor})
            batch = sorted(batch, key=lambda m: int(m["id"]))
            if batch:
                cursor = batch[-1]["id"]
            matches = [m for m in batch if (m.get("author") or {}).get("id") != own_id
                       and (wanted is None or wanted in {(m["author"].get("id") or "").casefold(),
                                                         (m["author"].get("username") or "").casefold(),
                                                         (m["author"].get("global_name") or "").casefold()})]
            if matches:
                matches = hide_attachment_urls(matches, self.args.show_url)
                self.emit(matches, [format_message(m) for m in matches])
                return
            remaining = deadline - self.client.clock()
            if remaining <= 0:
                raise WaitTimeout(f"no matching message in {channel_label(channel)} after {self.args.after} "
                                  f"within {self.args.timeout} (last seen {cursor})")
            self.client.sleep(min(interval, remaining))
            interval = min(interval * 1.5, 30.0)

    def cmd_members(self) -> None:
        guild = self.client.scoped_guild(self.args.guild)
        members: list[dict[str, Any]] = []
        after = "0"
        while len(members) < self.args.limit:
            page = self.client.request("GET", f"/guilds/{guild['id']}/members",
                                       query={"limit": min(1000, self.args.limit - len(members)), "after": after})
            if not page:
                break
            members.extend(page)
            after = page[-1]["user"]["id"]
            if len(page) < 1000:
                break
        roles = {r["id"]: r["name"] for r in self.client.request("GET", f"/guilds/{guild['id']}/roles")}
        self.emit(members, [f"{m['user']['id']}  {user_label(m['user'])}"
                            + (f"  nick {m['nick']}" if m.get("nick") else "")
                            + (f"  [{', '.join(roles.get(r, r) for r in m.get('roles', []))}]" if m.get("roles") else "")
                            + ("  bot" if m["user"].get("bot") else "") for m in members])

    def cmd_roles(self) -> None:
        guild = self.client.scoped_guild(self.args.guild)
        roles = sorted(self.client.request("GET", f"/guilds/{guild['id']}/roles"), key=lambda r: -r.get("position", 0))
        self.emit(roles, [f"{r['id']}  {r['name']}  pos {r.get('position')}  perms {permission_names(int(r.get('permissions', '0')))}"
                          for r in roles])

    def cmd_threads(self) -> None:
        if self.args.channel:
            parent = self.client.channel(self.args.channel, self.args.guild)
            guild_id = parent["guild_id"]
            if self.args.archived:
                threads = (self.client.request("GET", f"/channels/{parent['id']}/threads/archived/public",
                                               query={"limit": 100}) or {}).get("threads", [])
            else:
                threads = [t for t in self.client.active_threads(guild_id) if t.get("parent_id") == parent["id"]]
        else:
            if self.args.archived:
                raise UsageError("--archived lists one channel's threads; name the channel")
            guilds = [self.client.guild(self.args.guild)] if self.args.guild else self.client.guilds()
            threads = [t for g in guilds for t in self.client.active_threads(g["id"])]
        parents = {}
        for guild_id in {t.get("guild_id") for t in threads}:
            parents.update({c["id"]: c.get("name") for c in self.client.channels(guild_id)})
        data = [{"id": t["id"], "name": t.get("name"), "type": CHANNEL_TYPES.get(t.get("type"), t.get("type")),
                 "parent_id": t.get("parent_id"), "parent": parents.get(t.get("parent_id") or ""),
                 "guild_id": t.get("guild_id"), "archived": (t.get("thread_metadata") or {}).get("archived", False),
                 "message_count": t.get("message_count"), "owner_id": t.get("owner_id")} for t in threads]
        self.emit(data, [f"{d['id']}  {d['name']}  in #{d['parent'] or d['parent_id']}  {d['type']}"
                         + (f"  {d['message_count']} msgs" if d["message_count"] is not None else "")
                         + ("  archived" if d["archived"] else "") for d in data] or ["no threads"])

    def cmd_webhooks(self) -> None:
        if self.args.channel:
            channel = self.client.channel(self.args.channel, self.args.guild)
            hooks = self.client.request("GET", f"/channels/{channel['id']}/webhooks")
            names = {channel["id"]: channel.get("name", channel["id"])}
        else:
            guild = self.client.scoped_guild(self.args.guild)
            hooks = self.client.request("GET", f"/guilds/{guild['id']}/webhooks")
            names = {c["id"]: c.get("name", c["id"]) for c in self.client.channels(guild["id"])}
        hooks = [hide_webhook_secret(h, self.args.show_url) for h in hooks]
        self.emit(hooks, [webhook_line(h, names) for h in hooks] or ["no webhooks"])
