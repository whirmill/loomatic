"""Text for people: labels, messages, names, sizes."""
from __future__ import annotations

import argparse
import re
from pathlib import Path
from typing import Any, TextIO

from .config import MAX_FILENAME, MESSAGE_LIMIT, SYSTEM_MESSAGES, VOICE_TYPES
from .errors import UsageError


# Formatting ---------------------------------------------------------------------
def user_label(user: dict[str, Any]) -> str:
    name = user.get("global_name") or user.get("username") or "?"
    return f"{name} (@{user.get('username')})" if user.get("global_name") and user.get("username") else name


def channel_label(channel: dict[str, Any]) -> str:
    return f"#{channel.get('name', '?')} ({channel['id']})"


def format_message(message: dict[str, Any]) -> str:
    stamp = (message.get("timestamp") or "")[:16].replace("T", " ")
    extra = []
    if message.get("attachments"):
        extra.append(f"+{len(message['attachments'])} attachment(s)")
    if message.get("embeds"):
        extra.append(f"+{len(message['embeds'])} embed(s)")
    reply = (message.get("message_reference") or {}).get("message_id")
    if reply:
        extra.append(f"reply to {reply}")
    suffix = f" [{'; '.join(extra)}]" if extra else ""
    content = message.get("content", "")
    kind = message.get("type", 0)
    if kind not in (0, 19) and not content:  # a system message (pin, join, thread...) has no text
        content = f"({SYSTEM_MESSAGES.get(kind, f'system message type {kind}')})"
    return f"{message['id']}  {stamp}  {user_label(message.get('author') or {})}: {content}{suffix}"


def hide_webhook_secret(hook: dict[str, Any], show: bool) -> dict[str, Any]:
    """A webhook's token (and the URL that embeds it) lets anyone post: hidden unless asked."""
    if show:
        if hook.get("token") and not hook.get("url"):
            hook = {**hook, "url": f"https://discord.com/api/webhooks/{hook['id']}/{hook['token']}"}
        return hook
    hidden = {k: v for k, v in hook.items() if k not in ("token", "url")}
    if hook.get("token") or hook.get("url"):
        hidden["token"] = "(hidden; --show-url)"
    return hidden


def webhook_line(hook: dict[str, Any], channel_names: dict[str, str]) -> str:
    kind = {1: "incoming", 2: "follower", 3: "application"}.get(hook.get("type", 1), str(hook.get("type")))
    where = channel_names.get(hook.get("channel_id") or "", hook.get("channel_id"))
    by = (hook.get("user") or {}).get("username")
    line = f"{hook['id']}  {hook.get('name')}  #{where}  {kind}" + (f"  by {by}" if by else "")
    return line + (f"\n  url: {hook['url']}" if hook.get("url") else "")


def bare_name(name: str) -> str:
    """A channel name without its leading emoji or symbols (#💬general -> general)."""
    return re.sub(r"^[^\w]+", "", name.casefold())


def hide_attachment_urls(messages: list[dict[str, Any]], show: bool) -> list[dict[str, Any]]:
    """Attachment URLs are signed (anyone holding one can fetch the file): dropped unless --show-url.

    Covers each message's attachments and those of a replied-to message.
    """
    if show:
        return messages

    def strip(message: dict[str, Any]) -> dict[str, Any]:
        message = {**message}
        if message.get("attachments"):
            message["attachments"] = [{k: v for k, v in a.items() if k not in ("url", "proxy_url")}
                                      for a in message["attachments"]]
        if isinstance(message.get("referenced_message"), dict):
            message["referenced_message"] = strip(message["referenced_message"])
        return message
    return [strip(m) for m in messages]


def safe_filename(name: str, fallback: str) -> str:
    """A basename only: no path separators, control characters or leading dots; at most MAX_FILENAME characters."""
    name = re.split(r"[/\\]", name or "")[-1]
    name = re.sub(r"^[\s.]+", "", re.sub(r"[\x00-\x1f\x7f]", "", name)).rstrip()
    if not name:
        name = fallback
    if len(name) > MAX_FILENAME:
        stem, dot, suffix = name.rpartition(".")
        suffix = suffix[:16] if dot and stem else ""
        name = name[:MAX_FILENAME - len(suffix) - 1].rstrip() + "." + suffix if suffix else name[:MAX_FILENAME]
    return name


def unique_filename(name: str, taken: set[str]) -> str:
    """name, or 'stem (2).ext', 'stem (3).ext'... when taken (compared case-insensitively)."""
    stem, dot, suffix = name.rpartition(".")
    if not (dot and stem):
        stem, suffix = name, ""
    candidate, n = name, 1
    while candidate.casefold() in taken:
        n += 1
        candidate = f"{stem} ({n}).{suffix}" if suffix else f"{stem} ({n})"
    taken.add(candidate.casefold())
    return candidate


def parse_size(text: str) -> int:
    match = re.fullmatch(r"\s*(\d+)\s*([kmg]?)i?b?\s*", text.lower())
    if not match or int(match.group(1)) <= 0:
        raise argparse.ArgumentTypeError(f"bad size {text!r}; use bytes or e.g. 500k, 25m")
    return int(match.group(1)) * {"": 1, "k": 1024, "m": 1024 ** 2, "g": 1024 ** 3}[match.group(2)]


def parse_duration(text: str) -> float:
    match = re.fullmatch(r"\s*(\d+(?:\.\d+)?)\s*([smhd]?)\s*", text)
    if not match:
        raise UsageError(f"bad duration {text!r}; use e.g. 90, 30s, 10m, 2h, 1d")
    return float(match.group(1)) * {"": 1, "s": 1, "m": 60, "h": 3600, "d": 86400}[match.group(2)]


def normalized(order: list[str], kinds: dict[str, int]) -> list[str]:
    """A wanted order as Discord will show it: voice and stage always after the text-like channels."""
    return sorted(order, key=lambda cid: (kinds.get(cid) in VOICE_TYPES, order.index(cid)))


def message_text(args: argparse.Namespace, stdin: TextIO, required: bool = True) -> str:
    """The text from the arguments or --file; "" when none is given and it is not required (attachments only)."""
    if getattr(args, "file", None):
        try:
            text = stdin.read() if args.file == "-" else Path(args.file).read_text(encoding="utf-8")
        except UnicodeDecodeError:
            raise UsageError(f"--file {args.file} is not UTF-8 text: --file reads the message text"
                             + ("; to attach a file use --attach" if hasattr(args, "attach") else "")) from None
        except OSError as error:
            raise UsageError(f"--file {args.file}: {error.strerror or error}") from None
    elif getattr(args, "text", None):
        text = " ".join(args.text)
    elif not required:
        return ""
    else:
        raise UsageError("give the message text or --file PATH (- for stdin)"
                         + (" or --attach FILE" if hasattr(args, "attach") else ""))
    text = text.rstrip("\n")
    if not text.strip():
        if not required:
            return ""
        raise UsageError("the message is empty")
    if len(text) > MESSAGE_LIMIT:
        raise UsageError(f"the message is {len(text)} characters; Discord allows {MESSAGE_LIMIT}")
    return text
