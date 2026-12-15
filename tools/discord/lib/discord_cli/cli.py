"""The command line."""
from __future__ import annotations

import argparse
import os
import sys
import time
from collections.abc import Callable, Mapping
from typing import NoReturn, TextIO

from .attachments import Attachments
from .channels import Channels
from .client import Client
from .config import (
    ARCHIVE_MINUTES, CREATE_TYPES, DEFAULT_MAX_BYTES, EXIT_CONFIRM, EXIT_ERROR, EXIT_TIMEOUT, EXIT_USAGE,
    MAX_ATTACHMENTS, SECRETS_FILE, TOKEN_ENV, VERSION,
)
from .errors import ConfirmationRequired, DiscordError, UsageError, WaitTimeout
from .format import parse_size
from .messages import Messages
from .moderation import Moderation
from .reading import Reading
from .roles import Roles
from .transport import Fetch, Transport, token_from_secrets, urllib_fetch, urllib_transport


class App(Reading, Attachments, Messages, Channels, Roles, Moderation):
    """The commands of one run."""


def build_parser() -> argparse.ArgumentParser:
    def common(top: bool) -> argparse.ArgumentParser:
        # Global flags work before or after the subcommand; a subcommand never resets them.
        parser = argparse.ArgumentParser(add_help=False)
        default = (lambda value: value) if top else (lambda value: argparse.SUPPRESS)
        parser.add_argument("--json", action="store_true", default=default(False), help="JSON output (for agents)")
        parser.add_argument("--dry-run", action="store_true", default=default(False),
                            help="print the change and send nothing")
        parser.add_argument("--yes", action="store_true", default=default(False),
                            help="confirm a destructive change")
        parser.add_argument("--guild", default=default(None), metavar="NAME|ID",
                            help="server to resolve names in (required when a name is ambiguous)")
        parser.add_argument("--reason", default=default(None), help="audit-log reason (X-Audit-Log-Reason)")
        return parser

    parser = argparse.ArgumentParser(prog="discord-bot", parents=[common(True)],
                                     description="Drive the Discord bot through the REST API v10 (token: $DISCORD_BOT_TOKEN).",
                                     epilog="Destructive commands need --yes; --dry-run sends no change. "
                                            "Exit codes: 1 error, 2 usage/token, 3 wait timeout, 4 needs --yes.")
    parser.add_argument("--version", action="version", version=f"discord-bot {VERSION}")
    sub = parser.add_subparsers(dest="command", required=True, metavar="COMMAND")
    shared = [common(False)]

    def add(name: str, help_text: str) -> argparse.ArgumentParser:
        return sub.add_parser(name, parents=shared, help=help_text, description=help_text)

    def text_args(p: argparse.ArgumentParser) -> None:
        p.add_argument("text", nargs="*", help="message text")
        p.add_argument("--file", help="read the message text (not an attachment) from a file (- for stdin)")

    add("guilds", "list the servers the bot is in")
    add("channels", "list channels (all servers, or --guild)")
    p = add("threads", "list active threads (of a channel, of --guild, or of every server)")
    p.add_argument("channel", nargs="?", help="parent channel #name or id")
    p.add_argument("--archived", action="store_true", help="the channel's archived public threads instead")
    p = add("read", "print recent messages, oldest first")
    p.add_argument("channel", help="#name, channel id or thread id")
    p.add_argument("--limit", type=int, default=20, choices=range(1, 101), metavar="1-100")
    group = p.add_mutually_exclusive_group()
    group.add_argument("--after", metavar="MSG_ID")
    group.add_argument("--before", metavar="MSG_ID")
    p.add_argument("--show-url", action="store_true", help="keep attachment URLs in --json (signed: secrets)")
    p = add("wait", "wait for a message after MSG_ID (polls with backoff; first match or timeout)")
    p.add_argument("channel")
    p.add_argument("--after", required=True, metavar="MSG_ID")
    p.add_argument("--from", dest="from_user", metavar="USER", help="only this author (id, username or display name)")
    p.add_argument("--timeout", default="10m", help="e.g. 90s, 10m, 1h (default 10m)")
    p.add_argument("--show-url", action="store_true", help="keep attachment URLs in --json (signed: secrets)")
    p = add("members", "list server members (needs the Server Members intent)")
    p.add_argument("--limit", type=int, default=100)
    add("roles", "list server roles")
    p = add("webhooks", "list webhooks of a channel, or of the --guild (URLs hidden)")
    p.add_argument("channel", nargs="?", help="#name or id (default: every webhook of --guild)")
    p.add_argument("--show-url", action="store_true", help="print the webhook URLs (secrets: only when asked)")
    p = add("attachments", "download messages' attachments from Discord's CDN into a new or empty --out directory")
    p.add_argument("channel", help="#name, channel id or thread id")
    p.add_argument("messages", nargs="+", metavar="MSG_ID")
    p.add_argument("--out", required=True, metavar="DIR", help="created with mode 700 when missing; must be empty")
    p.add_argument("--max-bytes", type=parse_size, default=DEFAULT_MAX_BYTES, metavar="N",
                   help="largest file to save, e.g. 500k, 8m (default 25m)")
    p.add_argument("--type", action="append", metavar="PATTERN", help="only these content types, e.g. image/* (repeatable)")
    p.add_argument("--show-url", action="store_true", help="also print the signed CDN URLs (secrets)")

    p = add("send", "send a message, optionally with files (only on the user's explicit request)")
    p.add_argument("channel")
    text_args(p)
    p.add_argument("--reply-to", metavar="MSG_ID")
    p.add_argument("--attach", action="append", metavar="FILE",
                   help=f"attach this file (repeatable, at most {MAX_ATTACHMENTS}; the text is then optional). "
                        "Not --file, which reads the message text")
    p.add_argument("--max-bytes", type=parse_size, metavar="N",
                   help="largest --attach file, e.g. 8m, 50m (default: the server's limit by boost tier, "
                        "20 MiB without boosts, 50 MiB at tier 2, 100 MiB at tier 3)")
    p.add_argument("--show-url", action="store_true", help="keep attachment URLs in --json (signed: secrets)")
    p = add("thread-create", "start a thread on a message (--message) or a public thread in a channel")
    p.add_argument("channel", help="parent channel #name or id")
    p.add_argument("name")
    p.add_argument("--message", metavar="MSG_ID", help="start the thread on this message")
    p.add_argument("--auto-archive", type=int, choices=ARCHIVE_MINUTES, metavar="MINUTES",
                   help="archive after this many idle minutes: 60, 1440, 4320 or 10080")
    p.add_argument("--private", action="store_true", help="a private thread (without --message only)")
    p = add("edit", "edit one of the bot's messages")
    p.add_argument("channel")
    p.add_argument("message", metavar="MSG_ID")
    text_args(p)
    for name, help_text in (("react", "add the bot's reaction (unicode emoji or name:id)"),
                            ("unreact", "remove the bot's own reaction (unicode emoji or name:id)")):
        p = add(name, help_text)
        p.add_argument("channel")
        p.add_argument("message", metavar="MSG_ID")
        p.add_argument("emoji")
    p = add("typing", "show the bot as typing in a channel or thread (Discord shows it about 10 s; "
                      "--for keeps it up until the bot posts there)")
    p.add_argument("channel")
    p.add_argument("--for", dest="duration", metavar="DURATION",
                   help="keep typing up to this long, e.g. 90s, 5m (at most 15m); ends when the bot posts in the "
                        "channel (run it in the background, then send)")
    for name in ("pin", "unpin"):
        p = add(name, f"{name} a message")
        p.add_argument("channel")
        p.add_argument("message", metavar="MSG_ID")

    p = add("channel-create", "create a channel")
    p.add_argument("name")
    p.add_argument("--type", choices=sorted(CREATE_TYPES), default="text")
    p.add_argument("--category", metavar="NAME|ID")
    p.add_argument("--topic")
    p = add("channel-rename", "rename a channel")
    p.add_argument("channel")
    p.add_argument("name")
    p = add("channel-move", "move a channel into a category or reorder it, or reorder a category "
                            "(needs --yes with --sync-perms)")
    p.add_argument("channel", help="#name or id of a channel or category (not a thread)")
    group = p.add_mutually_exclusive_group()
    group.add_argument("--category", metavar="NAME|ID", help="move it into this category")
    group.add_argument("--top", action="store_true", help="move it out of its category, to the top")
    group = p.add_mutually_exclusive_group()
    group.add_argument("--before", metavar="CHANNEL", help="put it right before this sibling (its category by default)")
    group.add_argument("--after", metavar="CHANNEL", help="put it right after this sibling (its category by default)")
    group.add_argument("--first", action="store_true", help="first in its new place")
    group.add_argument("--last", action="store_true", help="last in its new place (the default when it changes category)")
    p.add_argument("--sync-perms", action="store_true",
                   help="replace its permission overwrites with its category's (needs --yes)")
    add("layout", "print the --guild's layout as JSON: categories in order with their channels (layout-apply's input)")
    p = add("layout-apply", "rearrange categories and channels as a layout file says (needs --yes)")
    p.add_argument("file", help="JSON from 'discord-bot layout' with the order changed (- for stdin)")
    p = add("channel-delete", "delete a channel (needs --yes)")
    p.add_argument("channel")
    p = add("channel-perms", "show a channel's permission overwrites (--show), or set a role's or member's "
                             "(needs --yes)")
    p.add_argument("channel", help="#name or id (with --show also a category or forum)")
    p.add_argument("target", nargs="?", help="role, member or @everyone (not with --show)")
    p.add_argument("--show", action="store_true", help="print every overwrite and whether the channel is synced")
    p.add_argument("--allow", help="permissions to allow, e.g. view_channel,send_messages")
    p.add_argument("--deny", help="permissions to deny")
    p.add_argument("--inherit", help="permissions to reset to inherited")
    p.add_argument("--clear", action="store_true", help="remove the whole overwrite")
    p = add("role-create", "create a role (needs --yes when it grants permissions)")
    p.add_argument("name")
    p.add_argument("--permissions", help="e.g. manage_messages,kick_members")
    p.add_argument("--color", help="hex, e.g. #5865f2")
    p.add_argument("--hoist", action="store_true")
    p.add_argument("--mentionable", action="store_true")
    p = add("role-edit", "change a role's name, color, permissions, flags or place "
                         "(needs --yes for permissions or a move)")
    p.add_argument("role")
    p.add_argument("--name")
    p.add_argument("--color", help="hex, e.g. #5865f2")
    p.add_argument("--permissions", help="replace the whole permission set (empty string for none)")
    p.add_argument("--grant", help="permissions to add, e.g. manage_messages")
    p.add_argument("--revoke", help="permissions to remove")
    p.add_argument("--hoist", action=argparse.BooleanOptionalAction, default=None, help="show separately in the member list")
    p.add_argument("--mentionable", action=argparse.BooleanOptionalAction, default=None)
    group = p.add_mutually_exclusive_group()
    group.add_argument("--position", type=int, help="move the role to this position (1 = just above @everyone)")
    group.add_argument("--above", metavar="ROLE", help="move the role right above this one")
    group.add_argument("--below", metavar="ROLE", help="move the role right below this one")
    p = add("role-delete", "delete a role (needs --yes)")
    p.add_argument("role")
    for name, verb in (("role-add", "give a member a role"), ("role-remove", "take a role from a member")):
        p = add(name, f"{verb} (needs --yes)")
        p.add_argument("member")
        p.add_argument("role")
    p = add("timeout", "time a member out (needs --yes)")
    p.add_argument("member")
    p.add_argument("--duration", default="10m", help="up to 28d (default 10m)")
    p.add_argument("--clear", action="store_true", help="end the timeout")
    p = add("kick", "kick a member (needs --yes)")
    p.add_argument("member")
    p = add("ban", "ban a member (needs --yes)")
    p.add_argument("member")
    p.add_argument("--delete-messages", metavar="DURATION", help="also delete their messages of the last DURATION (max 7d)")
    p = add("unban", "lift a ban")
    p.add_argument("user", metavar="USER_ID")
    p = add("message-delete", "delete one message, or 2-100 in bulk (needs --yes)")
    p.add_argument("channel")
    p.add_argument("messages", nargs="+", metavar="MSG_ID")
    p = add("webhook-create", "create an incoming webhook in a channel (URL hidden unless --show-url)")
    p.add_argument("channel")
    p.add_argument("name")
    p.add_argument("--show-url", action="store_true", help="print the new webhook's URL (a secret)")
    p = add("webhook-delete", "delete a webhook by id or exact name (needs --yes)")
    p.add_argument("webhook", metavar="WEBHOOK", help="id, or name within --guild")
    p = add("invite", "create an invite to a channel")
    p.add_argument("channel")
    p.add_argument("--max-age", default="1d", help="expiry, 0 for never (default 1d)")
    p.add_argument("--max-uses", type=int, default=0)
    p.add_argument("--temporary", action="store_true")
    return parser


COMMANDS = {
    "guilds": App.cmd_guilds, "channels": App.cmd_channels, "read": App.cmd_read, "wait": App.cmd_wait,
    "members": App.cmd_members, "roles": App.cmd_roles, "send": App.cmd_send, "edit": App.cmd_edit,
    "react": App.cmd_react, "unreact": App.cmd_react, "typing": App.cmd_typing, "pin": App.cmd_pin, "unpin": App.cmd_pin,
    "channel-create": App.cmd_channel_create, "channel-rename": App.cmd_channel_rename,
    "channel-delete": App.cmd_channel_delete, "channel-perms": App.cmd_channel_perms,
    "channel-move": App.cmd_channel_move, "layout": App.cmd_layout, "layout-apply": App.cmd_layout_apply,
    "role-create": App.cmd_role_create, "role-edit": App.cmd_role_edit, "role-delete": App.cmd_role_delete,
    "role-add": App.cmd_role_assign, "role-remove": App.cmd_role_assign, "timeout": App.cmd_timeout,
    "kick": App.cmd_kick, "ban": App.cmd_ban, "unban": App.cmd_unban,
    "message-delete": App.cmd_message_delete, "invite": App.cmd_invite, "webhooks": App.cmd_webhooks,
    "threads": App.cmd_threads, "thread-create": App.cmd_thread_create, "attachments": App.cmd_attachments,
    "webhook-create": App.cmd_webhook_create, "webhook-delete": App.cmd_webhook_delete,
}


def main(argv: list[str] | None = None, *, environ: Mapping[str, str] | None = None, transport: Transport | None = None,
         fetch: Fetch | None = None, sleep: Callable[[float], None] = time.sleep,
         clock: Callable[[], float] = time.monotonic, stdout: TextIO | None = None, stderr: TextIO | None = None,
         stdin: TextIO | None = None) -> int:
    out, err = stdout or sys.stdout, stderr or sys.stderr
    environ = os.environ if environ is None else environ
    token = (environ.get(TOKEN_ENV) or "").strip()  # redact() sees later assignments too

    def redact(text: str) -> str:
        return text.replace(token, "***") if token else text

    def fail(code: int, message: str) -> NoReturn:
        raise SystemExit((code, redact(message)))

    try:
        args = build_parser().parse_args(argv)
        if not token:  # a shell started before the token was added: read the file (never run it)
            token = token_from_secrets(environ.get("HOME"))
        if not token:
            fail(EXIT_USAGE, f"{TOKEN_ENV} is not set and ~/{SECRETS_FILE} has no literal export {TOKEN_ENV}='...' line; "
                             "add one there. If it is already there, this shell predates it (an inherited "
                             "ZSH_SECRETS_CONFIG_LOADED makes secrets.zsh return early): open a new shell (docs/discord.md)")
        client = Client(token, transport or urllib_transport, sleep, clock)
        client.on_note = lambda text: print(f"discord-bot: {redact(text)}", file=err)
        COMMANDS[args.command](App(args, client, out, stdin or sys.stdin, fetch or urllib_fetch))
        return 0
    except SystemExit as exit_:
        if isinstance(exit_.code, tuple):
            code, message = exit_.code
            print(f"discord-bot: {message}", file=err)
            return code
        return exit_.code if isinstance(exit_.code, int) else EXIT_USAGE  # argparse usage/help
    except UsageError as error:
        print(f"discord-bot: {redact(str(error))}", file=err)
        return EXIT_USAGE
    except ConfirmationRequired:
        return EXIT_CONFIRM
    except WaitTimeout as error:
        print(f"discord-bot: {redact(str(error))}", file=err)
        return EXIT_TIMEOUT
    except DiscordError as error:
        print(f"discord-bot: error: {redact(str(error))}", file=err)
        return EXIT_ERROR
    except KeyboardInterrupt:
        return 130
    except Exception as error:  # no traceback: it could carry request state
        print(f"discord-bot: unexpected {type(error).__name__}: {redact(str(error))}", file=err)
        return EXIT_ERROR
