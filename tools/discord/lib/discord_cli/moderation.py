"""Members, webhooks and invites."""
from __future__ import annotations

import re
from datetime import datetime, timedelta, timezone

from .base import AppBase
from .client import Plan
from .config import SNOWFLAKE
from .errors import UsageError
from .format import channel_label, hide_webhook_secret, parse_duration, user_label


class Moderation(AppBase):
    def cmd_timeout(self) -> None:
        guild = self.client.scoped_guild(self.args.guild)
        member = self.client.member(guild["id"], self.args.member)
        if self.args.clear:
            until, what = None, "end the timeout of"
        else:
            seconds = parse_duration(self.args.duration)
            if seconds > 28 * 86400:
                raise UsageError("Discord allows a timeout of at most 28 days")
            until = (datetime.now(timezone.utc) + timedelta(seconds=seconds)).isoformat()
            what = f"time out for {self.args.duration} (until {until[:16]} UTC)"
        plan = Plan(f"{what} {user_label(member['user'])} in {guild['name']}", "PATCH",
                    f"/guilds/{guild['id']}/members/{member['user']['id']}",
                    {"communication_disabled_until": until}, destructive=True)
        self.done(plan, self.apply(plan))

    def cmd_kick(self) -> None:
        guild = self.client.scoped_guild(self.args.guild)
        member = self.client.member(guild["id"], self.args.member)
        plan = Plan(f"KICK {user_label(member['user'])} ({member['user']['id']}) from {guild['name']}", "DELETE",
                    f"/guilds/{guild['id']}/members/{member['user']['id']}", destructive=True)
        self.done(plan, self.apply(plan))

    def cmd_ban(self) -> None:
        guild = self.client.scoped_guild(self.args.guild)
        member = self.client.member(guild["id"], self.args.member)
        seconds = int(parse_duration(self.args.delete_messages)) if self.args.delete_messages else 0
        if seconds > 604800:
            raise UsageError("--delete-messages is at most 7d")
        plan = Plan(f"BAN {user_label(member['user'])} ({member['user']['id']}) from {guild['name']}"
                    + (f", deleting their last {self.args.delete_messages} of messages" if seconds else ""),
                    "PUT", f"/guilds/{guild['id']}/bans/{member['user']['id']}",
                    {"delete_message_seconds": seconds}, destructive=True)
        self.done(plan, self.apply(plan))

    def cmd_unban(self) -> None:
        guild = self.client.scoped_guild(self.args.guild)
        if not SNOWFLAKE.fullmatch(self.args.user):
            raise UsageError("unban takes the user id (a banned user is not a member)")
        plan = Plan(f"unban user {self.args.user} in {guild['name']}", "DELETE",
                    f"/guilds/{guild['id']}/bans/{self.args.user}")
        self.done(plan, self.apply(plan))

    def cmd_webhook_create(self) -> None:
        channel = self.client.channel(self.args.channel, self.args.guild)
        name = self.args.name.strip()
        if not 1 <= len(name) <= 80 or re.search(r"clyde|discord", name, re.IGNORECASE):
            raise UsageError("a webhook name is 1-80 characters and cannot contain 'clyde' or 'discord'")
        plan = Plan(f"create webhook {name!r} in {channel_label(channel)} (its URL is a secret: anyone with it can post there)",
                    "POST", f"/channels/{channel['id']}/webhooks", {"name": name})
        result = self.apply(plan)
        if result is not None:
            hook = hide_webhook_secret(result, self.args.show_url)
            self.emit(hook, [f"created webhook {hook['id']} {hook.get('name')!r} in {channel_label(channel)}"]
                      + ([f"url: {hook['url']}"] if hook.get("url") else ["url hidden; discord-bot webhooks --show-url prints it"]))

    def cmd_webhook_delete(self) -> None:
        hook = self.webhook(self.args.webhook)
        plan = Plan(f"DELETE webhook {hook.get('name')!r} ({hook['id']}) of channel {hook.get('channel_id')}; "
                    "anything posting through its URL stops working", "DELETE", f"/webhooks/{hook['id']}", destructive=True)
        self.done(plan, self.apply(plan))

    def cmd_invite(self) -> None:
        channel = self.client.channel(self.args.channel, self.args.guild)
        max_age = int(parse_duration(self.args.max_age))
        body = {"max_age": max_age, "max_uses": self.args.max_uses, "temporary": self.args.temporary, "unique": True}
        plan = Plan(f"create an invite to {channel_label(channel)} (expires in {self.args.max_age}, "
                    f"max uses {self.args.max_uses or 'unlimited'})", "POST", f"/channels/{channel['id']}/invites", body)
        result = self.apply(plan)
        if result is not None:
            self.emit(result, f"https://discord.gg/{result['code']}")
