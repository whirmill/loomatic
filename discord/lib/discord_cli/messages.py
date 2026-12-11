"""Messages and threads."""
from __future__ import annotations

import os
import stat
import time
import urllib.request
from pathlib import Path
from typing import Any

from .base import AppBase
from .client import Plan
from .config import (
    DISCORD_EPOCH_MS, MAX_ATTACHMENTS, SNOWFLAKE, THREAD_TYPES, TYPING_MAX_S, TYPING_REFRESH_S, UPLOAD_LIMITS,
)
from .errors import UsageError
from .format import channel_label, hide_attachment_urls, message_text, parse_duration
from .transport import Upload


def check_attachments(paths: list[str], max_bytes: int | None) -> list[tuple[Path, int]]:
    """--attach files, checked before any request: at most MAX_ATTACHMENTS, each a regular readable file
    within an explicit --max-bytes. Returns (path, size) pairs."""
    if len(paths) > MAX_ATTACHMENTS:
        raise UsageError(f"{len(paths)} attachments; Discord allows {MAX_ATTACHMENTS} per message")
    found: list[tuple[Path, int]] = []
    for text in paths:
        path = Path(text).expanduser()
        try:
            info = path.stat()
        except FileNotFoundError:
            raise UsageError(f"--attach {text}: no such file") from None
        except OSError as error:
            raise UsageError(f"--attach {text}: {error.strerror or error}") from None
        if not stat.S_ISREG(info.st_mode):
            raise UsageError(f"--attach {text}: not a regular file")
        if not os.access(path, os.R_OK):
            raise UsageError(f"--attach {text}: not readable")
        if max_bytes is not None and info.st_size > max_bytes:
            raise UsageError(f"--attach {text}: {info.st_size} bytes, over --max-bytes {max_bytes}")
        found.append((path, info.st_size))
    return found


def read_uploads(found: list[tuple[Path, int]], limit: int, source: str) -> list[Upload]:
    """The checked files, each read once and within `limit` bytes (`source` says whose limit); the name
    Discord shows is the basename."""
    uploads = []
    for path, size in found:
        try:
            with path.open("rb") as handle:
                data = handle.read(limit + 1)  # a file that grew since stat() still cannot pass the limit
        except OSError as error:
            raise UsageError(f"--attach {path}: {error.strerror or error}") from None
        if max(size, len(data)) > limit:
            raise UsageError(f"--attach {path}: {max(size, len(data))} bytes, over {source}")
        uploads.append(Upload.of(path.name, data))
    return uploads


class Messages(AppBase):
    def webhook(self, ref: str) -> dict[str, Any]:
        """A webhook by id, or by exact name among the --guild's webhooks (never guessed)."""
        if SNOWFLAKE.fullmatch(ref.strip()):
            return self.client.request("GET", f"/webhooks/{ref.strip()}")
        guild = self.client.scoped_guild(self.args.guild)
        hooks = [h for h in self.client.request("GET", f"/guilds/{guild['id']}/webhooks")
                 if (h.get("name") or "").casefold() == ref.strip().casefold()]
        if len(hooks) != 1:
            raise UsageError(f"webhook {ref!r} matches {len(hooks)} webhooks in {guild['name']}"
                             + ("; use the id: " + ", ".join(f"{h['name']} ({h['id']})" for h in hooks) if hooks else ""))
        return hooks[0]

    def upload_limit(self, channel: dict[str, Any]) -> tuple[int, str]:
        """The largest file Discord takes in this channel's server (by its boost tier), and why."""
        if self.args.max_bytes is not None:
            return self.args.max_bytes, f"--max-bytes {self.args.max_bytes}"
        tier, name = 0, "a server without boosts"
        if channel.get("guild_id"):
            guild = self.client.request("GET", f"/guilds/{channel['guild_id']}") or {}
            tier, name = guild.get("premium_tier") or 0, guild.get("name") or channel["guild_id"]
        limit = UPLOAD_LIMITS.get(tier, max(UPLOAD_LIMITS.values()))
        return limit, f"{limit // 1024 ** 2} MiB, the per-file upload limit of {name} (boost tier {tier}; --max-bytes to override)"

    # Writes
    def cmd_send(self) -> None:
        # Text and files are checked before any request; the server's size limit right after its lookups.
        found = check_attachments(self.args.attach or [], self.args.max_bytes)
        text = message_text(self.args, self.stdin, required=not found)
        channel = self.client.channel(self.args.channel, self.args.guild)
        uploads = read_uploads(found, *self.upload_limit(channel)) if found else []
        body: dict[str, Any] = ({"content": text} if text else {}) | {
            "allowed_mentions": {"parse": ["users", "roles"], "replied_user": True}}
        if self.args.reply_to:
            body["message_reference"] = {"message_id": self.args.reply_to, "fail_if_not_exists": False}
        with_files = f" with {len(uploads)} attachment{'s' if len(uploads) > 1 else ''}" if uploads else ""
        plan = Plan(f"send a message{with_files} to {channel_label(channel)}"
                    + (f" in reply to {self.args.reply_to}" if self.args.reply_to else ""),
                    "POST", f"/channels/{channel['id']}/messages", body,
                    thread_hint="Send Messages in Threads" + (" and Attach Files" if uploads else "")
                    + " (an archived or locked thread also refuses)" if channel.get("type") in THREAD_TYPES else None,
                    files=uploads or None)
        result = self.apply(plan)
        if result is not None:
            # Signed attachment URLs (the new files', a replied-to message's) only with --show-url.
            result = hide_attachment_urls([result], self.args.show_url)[0]
            attached = [f"{a.get('filename')} ({a.get('size')} bytes)" for a in result.get("attachments") or []]
            self.emit(result, f"sent {result['id']} to {channel_label(channel)}"
                              + (f" with {', '.join(attached)}" if attached else ""))

    def cmd_thread_create(self) -> None:
        channel = self.client.channel(self.args.channel, self.args.guild)
        name = self.args.name.strip()
        if not 1 <= len(name) <= 100:
            raise UsageError("a thread name is 1-100 characters")
        if channel.get("type") in THREAD_TYPES:
            raise UsageError(f"{channel_label(channel)} is already a thread; name its parent channel")
        if self.args.private and self.args.message:
            raise UsageError("a thread started on a message is public; drop --private or --message")
        body: dict[str, Any] = {"name": name}
        if self.args.auto_archive:
            body["auto_archive_duration"] = self.args.auto_archive
        if self.args.message:
            plan = Plan(f"start thread {name!r} on message {self.args.message} in {channel_label(channel)}", "POST",
                        f"/channels/{channel['id']}/messages/{self.args.message}/threads", body,
                        thread_hint="Create Public Threads (and Read Message History) in that channel")
        else:
            if channel.get("type") in (15, 16):
                raise UsageError(f"{channel_label(channel)} is a forum: a post needs a first message; "
                                 "start the thread from a message (--message) in a text channel instead")
            body["type"] = 12 if self.args.private else 11
            plan = Plan(f"create {'private' if self.args.private else 'public'} thread {name!r} in {channel_label(channel)}",
                        "POST", f"/channels/{channel['id']}/threads", body,
                        thread_hint=("Create Private Threads" if self.args.private else "Create Public Threads")
                        + " in that channel")
        result = self.apply(plan)
        if result is not None:
            same = " (Discord gives a thread started on a message that message's id)" if self.args.message else ""
            self.emit(result, f"created thread {result['id']} {result.get('name')!r} in {channel_label(channel)}{same}; "
                              f"post with: discord send {result['id']} '...'")

    def cmd_edit(self) -> None:
        channel = self.client.channel(self.args.channel, self.args.guild)
        plan = Plan(f"edit message {self.args.message} in {channel_label(channel)}", "PATCH",
                    f"/channels/{channel['id']}/messages/{self.args.message}", {"content": message_text(self.args, self.stdin)})
        self.done(plan, self.apply(plan))

    def cmd_react(self) -> None:
        """react adds the bot's reaction, unreact removes it (only the bot's own)."""
        channel = self.client.channel(self.args.channel, self.args.guild)
        emoji = urllib.parse.quote(self.args.emoji.strip("<>:").removeprefix("a:"), safe=":")
        path = f"/channels/{channel['id']}/messages/{self.args.message}/reactions/{emoji}/@me"
        plan = (Plan(f"remove the bot's {self.args.emoji} from {self.args.message} in {channel_label(channel)}", "DELETE", path)
                if self.args.command == "unreact" else
                Plan(f"react {self.args.emoji} to {self.args.message} in {channel_label(channel)}", "PUT", path))
        self.done(plan, self.apply(plan))

    def cmd_typing(self) -> None:
        """Show the bot typing: once (Discord shows it about 10 s), or with --for refreshed every few seconds
        until the duration ends or the bot posts in the channel (then Discord has already cleared it)."""
        seconds = parse_duration(self.args.duration) if self.args.duration else 0.0
        if seconds > TYPING_MAX_S:
            raise UsageError(f"--for is at most {TYPING_MAX_S / 60:.0f}m")
        channel = self.client.channel(self.args.channel, self.args.guild)
        label = channel_label(channel)
        plan = Plan(f"show the bot typing in {label}" + (f" for up to {seconds:.0f} s" if seconds else ""),
                    "POST", f"/channels/{channel['id']}/typing",
                    thread_hint="Send Messages in Threads (an archived or locked thread also refuses)"
                    if channel.get("type") in THREAD_TYPES else None)
        self.apply(plan)  # a dry run only prints it
        if self.args.dry_run:
            return
        if not seconds:
            self.emit({"channel_id": channel["id"], "typing": True},
                      f"typing in {label} (Discord shows it about 10 s, or until the bot posts)")
            return
        own_id = self.client.me()["id"]
        # Messages after this cursor are new; an empty channel starts from now.
        cursor = channel.get("last_message_id") or str((int(time.time() * 1000) - DISCORD_EPOCH_MS) << 22)
        start = self.client.clock()
        deadline, posted = start + seconds, None
        while (pause := min(TYPING_REFRESH_S, deadline - self.client.clock())) > 0:
            self.client.sleep(pause)
            batch = self.client.request("GET", f"/channels/{channel['id']}/messages",
                                        query={"limit": 100, "after": cursor}) or []
            mine = sorted((m for m in batch if (m.get("author") or {}).get("id") == own_id), key=lambda m: int(m["id"]))
            if mine:
                posted = mine[0]["id"]
                break
            if batch:
                cursor = max(batch, key=lambda m: int(m["id"]))["id"]
            if self.client.clock() >= deadline:
                break
            self.apply(plan)
        elapsed = round(self.client.clock() - start)
        self.emit({"channel_id": channel["id"], "seconds": elapsed, "ended": "posted" if posted else "timeout",
                   "message_id": posted},
                  f"stopped typing in {label} after {elapsed} s: "
                  + (f"the bot posted {posted}" if posted else "--for ended"))

    def cmd_pin(self) -> None:
        channel = self.client.channel(self.args.channel, self.args.guild)
        verb = "pin" if self.args.command == "pin" else "unpin"
        plan = Plan(f"{verb} message {self.args.message} in {channel_label(channel)}",
                    "PUT" if verb == "pin" else "DELETE", f"/channels/{channel['id']}/messages/pins/{self.args.message}",
                    reason=self.args.reason)
        self.done(plan, self.apply(plan))

    def cmd_message_delete(self) -> None:
        channel = self.client.channel(self.args.channel, self.args.guild)
        ids = list(dict.fromkeys(self.args.messages))
        if len(ids) == 1:
            plan = Plan(f"DELETE message {ids[0]} in {channel_label(channel)}", "DELETE",
                        f"/channels/{channel['id']}/messages/{ids[0]}", destructive=True)
        else:
            if len(ids) > 100:
                raise UsageError("bulk delete takes at most 100 messages")
            plan = Plan(f"DELETE {len(ids)} messages in {channel_label(channel)}: {', '.join(ids)}", "POST",
                        f"/channels/{channel['id']}/messages/bulk-delete", {"messages": ids}, destructive=True)
        self.done(plan, self.apply(plan))
