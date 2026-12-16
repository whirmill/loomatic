#!/usr/bin/env python3
"""discord-bot CLI (tools/discord/bin/discord-bot) against a fake Discord: no network, no real sleeps.

Covers token masking and the secrets.zsh fallback (fake HOME), --yes gating, --dry-run,
ambiguous and emoji-prefixed channel names, 429 retries and rate-limit buckets, wait (timeout
with backoff, first match, own messages ignored), webhooks (URL hidden unless --show-url, delete
gated), attachments (fake CDN: hosts, no token, size limits, filenames, signed URLs hidden), reactions
and typing (react/unreact, typing once and with --for), uploads (send --attach: multipart shape, checks
before any request, per-file limit by boost tier, dry run, URLs hidden, 413) and layouts (channels tree, channel-move, layout and layout-apply with their gates).
"""
from __future__ import annotations

import contextlib
import email.parser
import email.policy
import http.server
import importlib
import io
import json
import os
import re
import stat
import shutil
import subprocess
import sys
import tempfile
import threading
import unittest
import urllib.parse
import urllib.request
from pathlib import Path
from typing import Any, Callable
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[3]
CLI = ROOT / "tools/discord/bin/discord-bot"
TOKEN = "MTIz.fake-token.SECRET-value-42"


def load_module(name: str) -> Any:
    """A module of the discord_cli package, without writing bytecode into the sources."""
    written, sys.dont_write_bytecode = sys.dont_write_bytecode, True
    try:
        return importlib.import_module(f"discord_cli.{name}")
    finally:
        sys.dont_write_bytecode = written


cli, text_module, transport_module, config_module = (load_module(name) for name in ("cli", "format", "transport", "config"))

ALPHA, BETA, GAMMA = "100000000000000001", "100000000000000002", "100000000000000003"
OPS, GENERAL_A, GENERAL_B, RANDOM = "200000000000000001", "200000000000000002", "200000000000000003", "200000000000000004"
BOT, USER = "300000000000000001", "300000000000000002"
GUILDS = [{"id": ALPHA, "name": "Alpha"}, {"id": BETA, "name": "Beta"}, {"id": GAMMA, "name": "Gamma"}]
CHANNELS = {
    ALPHA: [{"id": OPS, "name": "ops", "type": 0, "guild_id": ALPHA, "permission_overwrites": []},
            {"id": GENERAL_A, "name": "general", "type": 0, "guild_id": ALPHA, "permission_overwrites": []}],
    BETA: [{"id": GENERAL_B, "name": "general", "type": 0, "guild_id": BETA, "permission_overwrites": []}],
    GAMMA: [{"id": RANDOM, "name": "random", "type": 0, "guild_id": GAMMA, "permission_overwrites": []}],
}
Response = tuple[int, dict[str, str], Any]


def multipart_parts(content_type: str, data: bytes) -> list[Any]:
    """The parts of a multipart/form-data body, parsed by the standard library's MIME parser."""
    parsed = email.parser.BytesParser(policy=email.policy.HTTP).parsebytes(
        f"Content-Type: {content_type}\r\n\r\n".encode() + data)
    if not parsed.is_multipart() or parsed.defects:
        raise AssertionError(f"not a clean multipart body: {parsed.defects}")
    return list(parsed.iter_parts())


class FakeDiscord:
    """Routes (METHOD, /path) to responses; a list is consumed in order, its last item repeats."""

    def __init__(self) -> None:
        self.calls: list[dict[str, Any]] = []
        self.routes: dict[tuple[str, str], list[Response] | Callable[[dict[str, Any]], Response]] = {
            ("GET", "/users/@me"): [(200, {}, {"id": BOT, "username": "bot", "bot": True})],
            ("GET", "/users/@me/guilds"): [(200, {}, GUILDS)],
        }
        for guild_id, channels in CHANNELS.items():
            self.routes[("GET", f"/guilds/{guild_id}/channels")] = [(200, {}, channels)]
            for channel in channels:
                self.routes[("GET", f"/channels/{channel['id']}")] = [(200, {}, channel)]
        self.routes[("GET", f"/guilds/{ALPHA}/members/search")] = [(200, {}, [
            {"user": {"id": USER, "username": "mallory", "global_name": "Mallory"}, "roles": []}])]

    def __call__(self, method: str, url: str, headers: dict[str, str], data: bytes | None) -> tuple[int, dict[str, str], bytes]:
        parsed = urllib.parse.urlsplit(url)
        path = parsed.path.removeprefix("/api/v10")
        call = {"method": method, "path": path, "query": dict(urllib.parse.parse_qsl(parsed.query)),
                "headers": headers, "body": None, "parts": None}
        if headers.get("Content-Type", "").startswith("multipart/form-data"):
            call["parts"] = multipart_parts(headers["Content-Type"], data or b"")
            call["body"] = json.loads(call["parts"][0].get_content())
        elif data:
            call["body"] = json.loads(data)
        self.calls.append(call)
        route = self.routes.get((method, path))
        if route is None:
            status, response_headers, payload = 200, {}, {"id": "900000000000000001"} if method != "DELETE" else None
        elif (method == "PATCH" and re.fullmatch(r"/guilds/\d+/channels", path)
              and sum("parent_id" in entry for entry in call["body"] or []) > 1):
            status, response_headers, payload = 400, {}, {
                "message": "Only one channel can have a parent_id modified at a time", "code": 40009}
        elif callable(route):
            status, response_headers, payload = route(call)
        else:
            status, response_headers, payload = route.pop(0) if len(route) > 1 else route[0]
        raw = payload if isinstance(payload, bytes) else (b"" if payload is None else json.dumps(payload).encode())
        return status, response_headers, raw

    def mutations(self) -> list[tuple[str, str]]:
        return [(c["method"], c["path"]) for c in self.calls if c["method"] != "GET"]


class FakeCdn:
    """CDN downloads by URL: (status, headers, chunks); a list is consumed in order, its last item repeats."""

    def __init__(self) -> None:
        self.calls: list[dict[str, Any]] = []
        self.routes: dict[str, list[tuple[int, dict[str, str], list[bytes]]]] = {}

    def __call__(self, url: str, headers: dict[str, str]) -> tuple[int, dict[str, str], list[bytes]]:
        self.calls.append({"url": url, "headers": dict(headers)})
        route = self.routes.get(url, [(404, {}, [])])
        return route.pop(0) if len(route) > 1 else route[0]


class Clock:
    def __init__(self) -> None:
        self.now = 0.0
        self.sleeps: list[float] = []

    def sleep(self, seconds: float) -> None:
        self.sleeps.append(round(seconds, 3))
        self.now += seconds

    def time(self) -> float:
        return self.now


class DiscordCliTests(unittest.TestCase):
    def setUp(self) -> None:
        self.fake = FakeDiscord()
        self.cdn = FakeCdn()
        self.clock = Clock()
        # A fake HOME: the token fallback must never read the real ~/.config/zsh/secrets.zsh.
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.home = Path(temp.name)

    def run_cli(self, *argv: str, token: str | None = TOKEN, stdin: str = "") -> tuple[int, str, str]:
        out, err = io.StringIO(), io.StringIO()
        environ = {"HOME": str(self.home)} | ({} if token is None else {"DISCORD_BOT_TOKEN": token})
        code = cli.main(list(argv), environ=environ, transport=self.fake, fetch=self.cdn, sleep=self.clock.sleep,
                        clock=self.clock.time, stdout=out, stderr=err, stdin=io.StringIO(stdin))
        return code, out.getvalue(), err.getvalue()

    def write_secrets(self, text: str) -> None:
        path = self.home / ".config/zsh/secrets.zsh"
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text)

    # Token handling ----------------------------------------------------------------
    def test_missing_token_exits_with_a_hint_and_sends_nothing(self) -> None:
        code, out, err = self.run_cli("guilds", token=None)
        self.assertEqual(code, 2)
        self.assertIn("DISCORD_BOT_TOKEN is not set", err)
        self.assertIn("~/.config/zsh/secrets.zsh", err)
        self.assertIn("ZSH_SECRETS_CONFIG_LOADED", err)  # both remedies: add the line, or open a new shell
        self.assertIn("open a new shell", err)
        self.assertEqual(self.fake.calls, [])
        with contextlib.redirect_stdout(io.StringIO()) as help_text:
            self.assertEqual(self.run_cli("--help", token=None)[0], 0)  # help needs no token
        self.assertIn("--dry-run", help_text.getvalue())

    def test_token_is_sent_only_in_the_header_and_masked_in_every_error(self) -> None:
        code, out, _ = self.run_cli("guilds")
        self.assertEqual(code, 0)
        call = self.fake.calls[0]
        self.assertEqual(call["headers"]["Authorization"], f"Bot {TOKEN}")
        self.assertRegex(call["headers"]["User-Agent"], r"^DiscordBot \(https://[^ ,]+, \d+\.\d+\.\d+\)$")
        self.assertNotIn(TOKEN, out)
        # An API error that echoes the token, and a transport failure carrying it.
        self.fake.routes[("GET", "/users/@me/guilds")] = [(401, {}, {"message": f"bad token {TOKEN}", "code": 0})]
        code, out, err = self.run_cli("guilds")
        self.assertEqual(code, 1)
        self.assertNotIn(TOKEN, out + err)
        self.assertIn("***", err)
        self.assertIn("token invalid or revoked", err)

        def boom(call: dict[str, Any]) -> Response:
            raise RuntimeError(f"socket closed while sending Authorization: Bot {TOKEN}")
        self.fake.routes[("GET", "/users/@me/guilds")] = boom
        code, out, err = self.run_cli("guilds")
        self.assertEqual(code, 1)
        self.assertNotIn(TOKEN, out + err)
        self.assertNotIn("Traceback", err)
        self.assertIn("unexpected RuntimeError", err)

    def test_token_falls_back_to_a_literal_line_of_secrets_zsh(self) -> None:
        file_token = "MTIz.from-the-file.SECRET-99"
        self.write_secrets(f"[[ -n \"${{ZSH_SECRETS_CONFIG_LOADED:-}}\" ]] && return\n"
                           f"export DISCORD_BOT_TOKEN=\"\"\nexport OTHER='x'\n  export DISCORD_BOT_TOKEN='{file_token}'  # bot\n")
        code, out, err = self.run_cli("guilds", token=None)
        self.assertEqual(code, 0, err)
        self.assertEqual(self.fake.calls[0]["headers"]["Authorization"], f"Bot {file_token}")
        self.assertNotIn(file_token, out + err)
        # The environment wins over the file.
        self.fake.calls.clear()
        self.assertEqual(self.run_cli("guilds")[0], 0)
        self.assertEqual(self.fake.calls[0]["headers"]["Authorization"], f"Bot {TOKEN}")
        # A token read from the file is masked like one from the environment.
        self.fake.routes[("GET", "/users/@me/guilds")] = [(401, {}, {"message": f"bad token {file_token}", "code": 0})]
        code, out, err = self.run_cli("guilds", token=None)
        self.assertEqual(code, 1)
        self.assertNotIn(file_token, out + err)
        self.assertIn("***", err)
        # Non-literal values are never used (nor run); the last export line decides, as in the shell.
        for value in ('"$(cat ~/.token)"', '"${DISCORD_TOKEN}"', "'$(pass discord)'", '"`cat t`"', "$TOKEN",
                      f"'{file_token}'\nexport DISCORD_BOT_TOKEN=\"$(security find-generic-password)\""):
            with self.subTest(value=value):
                self.write_secrets(f"export DISCORD_BOT_TOKEN={value}\n")
                self.fake.calls.clear()
                code, _, err = self.run_cli("guilds", token=None)
                self.assertEqual(code, 2)
                self.assertIn("is not set", err)
                self.assertEqual(self.fake.calls, [])
        self.write_secrets(f'export DISCORD_BOT_TOKEN="{file_token}"\n')
        self.fake.routes[("GET", "/users/@me/guilds")] = [(200, {}, GUILDS)]
        self.assertEqual(self.run_cli("guilds", token=None)[0], 0)

    # Confirmation and dry run ----------------------------------------------------------
    def test_destructive_commands_refuse_without_yes_and_print_the_change(self) -> None:
        for argv in (("channel-delete", "#ops"), ("kick", "mallory", "--guild", "Alpha"),
                     ("ban", "mallory", "--guild", "Alpha"), ("message-delete", "#ops", "400000000000000001", "400000000000000002"),
                     ("channel-perms", "#ops", "@everyone", "--deny", "send_messages"),
                     ("timeout", "mallory", "--guild", "Alpha", "--duration", "1h")):
            with self.subTest(argv=argv):
                self.fake.calls.clear()
                code, out, _ = self.run_cli(*argv)
                self.assertEqual(code, 4, out)
                self.assertIn("refused: this would", out)
                self.assertIn("re-run with --yes", out)
                self.assertEqual(self.fake.mutations(), [])
        code, out, _ = self.run_cli("channel-delete", "#ops")
        self.assertIn(f"DELETE channel #ops ({OPS})", out)
        code, out, _ = self.run_cli("channel-perms", "#ops", "@everyone", "--deny", "send_messages")
        self.assertIn("deny none -> send_messages", out)
        # With --yes the change happens, with its audit-log reason.
        self.fake.calls.clear()
        code, out, _ = self.run_cli("channel-delete", "#ops", "--yes", "--reason", "cleanup après test")
        self.assertEqual(code, 0, out)
        self.assertEqual(self.fake.mutations(), [("DELETE", f"/channels/{OPS}")])
        self.assertEqual(urllib.parse.unquote(self.fake.calls[-1]["headers"]["X-Audit-Log-Reason"]), "cleanup après test")
        self.fake.calls.clear()
        self.assertEqual(self.run_cli("--yes", "kick", "mallory", "--guild", "Alpha")[0], 0)  # global flag before the command
        self.assertEqual(self.fake.mutations(), [("DELETE", f"/guilds/{ALPHA}/members/{USER}")])

    def test_dry_run_sends_no_change(self) -> None:
        code, out, _ = self.run_cli("send", "#ops", "hello", "there", "--dry-run")
        self.assertEqual(code, 0)
        self.assertIn(f"dry run: would send a message to #ops ({OPS})", out)
        self.assertIn('"content": "hello there"', out)
        code, out, _ = self.run_cli("--dry-run", "--json", "channel-delete", "#ops")  # no --yes needed to preview
        self.assertEqual(code, 0)
        self.assertEqual(json.loads(out)["method"], "DELETE")
        self.assertTrue(json.loads(out)["dry_run"])
        self.assertEqual(self.fake.mutations(), [])
        self.assertNotIn(TOKEN, out)

    def test_send_replies_and_refuses_oversized_messages(self) -> None:
        code, out, _ = self.run_cli("send", "#ops", "--file", "-", "--reply-to", "400000000000000009", stdin="from stdin\n")
        self.assertEqual(code, 0, out)
        body = self.fake.calls[-1]["body"]
        self.assertEqual(body["content"], "from stdin")
        self.assertEqual(body["message_reference"]["message_id"], "400000000000000009")
        self.assertNotIn("everyone", body["allowed_mentions"]["parse"])
        self.fake.calls.clear()
        code, _, err = self.run_cli("send", "#ops", "x" * 2001)
        self.assertEqual(code, 2)
        self.assertIn("Discord allows 2000", err)
        self.assertEqual(self.fake.mutations(), [])
        # --file still reads the text from a file; a binary file there points to --attach.
        notes = self.home / "notes.md"
        notes.write_text("from a file\n")
        self.assertEqual(self.run_cli("send", "#ops", "--file", str(notes))[0], 0)
        self.assertEqual((self.fake.calls[-1]["body"]["content"], self.fake.calls[-1]["parts"]), ("from a file", None))
        (self.home / "doc.pdf").write_bytes(b"%PDF-1.7\xff\xfe\x00")
        code, _, err = self.run_cli("send", "#ops", "--file", str(self.home / "doc.pdf"))
        self.assertEqual(code, 2)
        self.assertIn("is not UTF-8 text: --file reads the message text; to attach a file use --attach", err)
        self.assertEqual(self.run_cli("send", "#ops", "--file", str(self.home / "missing.md"))[0], 2)
        code, _, err = self.run_cli("send", "#ops")
        self.assertEqual(code, 2)
        self.assertIn("or --attach FILE", err)

    # Reactions and typing --------------------------------------------------------------
    def test_react_and_unreact_touch_only_the_bots_own_reaction(self) -> None:
        msg = "400000000000000009"
        path = f"/channels/{OPS}/messages/{msg}/reactions/%F0%9F%91%80/@me"
        code, out, _ = self.run_cli("react", "#ops", msg, "👀")
        self.assertEqual((code, self.fake.mutations()), (0, [("PUT", path)]))
        self.assertIn(f"ok: react 👀 to {msg} in #ops ({OPS})", out)
        code, out, _ = self.run_cli("unreact", "#ops", msg, "👀")
        self.assertEqual((code, self.fake.mutations()[-1]), (0, ("DELETE", path)))
        self.assertIn(f"ok: remove the bot's 👀 from {msg} in #ops ({OPS})", out)
        self.assertEqual(self.run_cli("unreact", "#ops", msg, "<:party:123456789012345678>")[0], 0)
        self.assertEqual(self.fake.mutations()[-1],
                         ("DELETE", f"/channels/{OPS}/messages/{msg}/reactions/party:123456789012345678/@me"))
        self.fake.calls.clear()
        code, out, _ = self.run_cli("--dry-run", "unreact", "#ops", msg, "👀")
        self.assertEqual((code, self.fake.mutations()), (0, []))
        self.assertIn(f"  DELETE {path}", out)

    def test_typing_once_and_dry_run(self) -> None:
        code, out, _ = self.run_cli("typing", "#ops")
        self.assertEqual(code, 0)
        self.assertEqual(self.fake.mutations(), [("POST", f"/channels/{OPS}/typing")])
        self.assertIn(f"typing in #ops ({OPS})", out)
        self.assertEqual(self.clock.sleeps, [])
        self.fake.calls.clear()
        code, out, _ = self.run_cli("--dry-run", "typing", "#ops", "--for", "5m")
        self.assertEqual((code, self.fake.mutations()), (0, []))
        self.assertIn(f"dry run: would show the bot typing in #ops ({OPS}) for up to 300 s", out)
        self.fake.calls.clear()
        code, _, err = self.run_cli("typing", "#ops", "--for", "16m")
        self.assertEqual(code, 2)
        self.assertIn("--for is at most 15m", err)
        self.assertEqual(self.fake.calls, [], "a bad duration is refused before any request")

    def test_typing_for_refreshes_until_the_duration_ends(self) -> None:
        self.fake.routes[("GET", f"/channels/{OPS}")] = [(200, {}, {**CHANNELS[ALPHA][0], "last_message_id": "400000000000000001"})]
        other = {"id": "400000000000000002", "author": {"id": USER, "username": "mallory"}}
        self.fake.routes[("GET", f"/channels/{OPS}/messages")] = [(200, {}, [other]), (200, {}, [])]
        code, out, _ = self.run_cli("--json", "typing", OPS, "--for", "30s")
        self.assertEqual(code, 0, out)
        self.assertEqual(json.loads(out), {"channel_id": OPS, "seconds": 30, "ended": "timeout", "message_id": None})
        self.assertEqual(self.clock.sleeps, [8.0, 8.0, 8.0, 6.0])
        self.assertEqual(self.fake.mutations(), [("POST", f"/channels/{OPS}/typing")] * 4)  # none at the deadline
        polls = [c["query"]["after"] for c in self.fake.calls if c["path"] == f"/channels/{OPS}/messages"]
        self.assertEqual(polls, ["400000000000000001"] + ["400000000000000002"] * 3)  # others' messages move on

    def test_typing_for_stops_when_the_bot_posts(self) -> None:
        self.fake.routes[("GET", f"/channels/{OPS}")] = [(200, {}, {**CHANNELS[ALPHA][0], "last_message_id": "400000000000000001"})]
        mine = {"id": "400000000000000003", "author": {"id": BOT, "username": "bot"}}
        self.fake.routes[("GET", f"/channels/{OPS}/messages")] = [(200, {}, []), (200, {}, [mine])]
        code, out, _ = self.run_cli("typing", OPS, "--for", "10m")
        self.assertEqual(code, 0, out)
        self.assertIn(f"stopped typing in #ops ({OPS}) after 16 s: the bot posted 400000000000000003", out)
        self.assertEqual(self.fake.mutations(), [("POST", f"/channels/{OPS}/typing")] * 2)

    # Uploads (send --attach) -----------------------------------------------------------
    def files(self, **contents: bytes) -> list[str]:
        """Files in the fake HOME, named by keyword (report_pdf -> report.pdf); returns their paths."""
        paths = []
        for key, data in contents.items():
            path = self.home / key.replace("_", ".")
            path.write_bytes(data)
            paths.append(str(path))
        return paths

    def test_multipart_body_has_payload_json_then_each_file(self) -> None:
        uploads = [transport_module.Upload.of("report.pdf", b"%PDF-1.7 binary \x00\xff"),
                   transport_module.Upload.of("Notes Q3.docx", b"PK\x03\x04"),
                   transport_module.Upload.of('odd"name\r\n.bin', b""),
                   transport_module.Upload.of("blob.unknownext", b"x")]
        content_type, body = transport_module.multipart_body({"content": "here"}, uploads)
        boundary = re.fullmatch(r"multipart/form-data; boundary=(discord-cli-[0-9a-f]{32})", content_type).group(1)
        self.assertTrue(body.startswith(f"--{boundary}\r\n".encode()))
        self.assertTrue(body.endswith(f"\r\n--{boundary}--\r\n".encode()))
        self.assertEqual(body.count(f"--{boundary}\r\n".encode()), 5)  # payload_json + 4 files
        self.assertIn(b'name="files[2]"; filename="odd%22name%0D%0A.bin"\r\n', body)
        parts = multipart_parts(content_type, body)
        self.assertEqual([p.get_param("name", header="content-disposition") for p in parts],
                         ["payload_json", "files[0]", "files[1]", "files[2]", "files[3]"])
        self.assertEqual(json.loads(parts[0].get_content()), {"content": "here", "attachments": [
            {"id": 0, "filename": "report.pdf"}, {"id": 1, "filename": "Notes Q3.docx"},
            {"id": 2, "filename": 'odd"name\r\n.bin'}, {"id": 3, "filename": "blob.unknownext"}]})
        self.assertEqual(parts[0].get_content_type(), "application/json")
        self.assertEqual([(p.get_filename(), p.get_content_type(), p.get_payload(decode=True)) for p in parts[1:3]], [
            ("report.pdf", "application/pdf", b"%PDF-1.7 binary \x00\xff"),
            ("Notes Q3.docx", "application/vnd.openxmlformats-officedocument.wordprocessingml.document", b"PK\x03\x04")])
        self.assertEqual([u.content_type for u in uploads[2:]], ["application/octet-stream"] * 2)
        self.assertEqual(uploads[0].describe(), {"filename": "report.pdf", "size": 18, "content_type": "application/pdf"})

    def test_send_attaches_files_in_one_multipart_message(self) -> None:
        pdf, docx = self.files(report_pdf=b"%PDF-1.7\n\x00\x01", notes_docx=b"PK\x03\x04docx")
        sent = {"id": "400000000000000050", "content": "here", "attachments": [
            self.attachment(1, "report.pdf", 11, "application/pdf"), self.attachment(2, "notes.docx", 8, "application/zip")]}
        self.fake.routes[("POST", f"/channels/{OPS}/messages")] = [(200, {}, sent)]
        code, out, err = self.run_cli("send", "#ops", "here", "--attach", pdf, "--attach", docx,
                                      "--reply-to", "400000000000000009")
        self.assertEqual(code, 0, err)
        self.assertEqual(out.strip(), f"sent 400000000000000050 to #ops ({OPS}) with report.pdf (11 bytes), notes.docx (8 bytes)")
        self.assertEqual(self.fake.mutations(), [("POST", f"/channels/{OPS}/messages")])
        call = self.fake.calls[-1]
        self.assertEqual(call["headers"]["Authorization"], f"Bot {TOKEN}")
        self.assertEqual(call["body"], {
            "content": "here", "allowed_mentions": {"parse": ["users", "roles"], "replied_user": True},
            "message_reference": {"message_id": "400000000000000009", "fail_if_not_exists": False},
            "attachments": [{"id": 0, "filename": "report.pdf"}, {"id": 1, "filename": "notes.docx"}]})
        self.assertEqual([(p.get_param("name", header="content-disposition"), p.get_filename(), p.get_content_type(),
                           p.get_payload(decode=True)) for p in call["parts"][1:]], [
            ("files[0]", "report.pdf", "application/pdf", b"%PDF-1.7\n\x00\x01"),
            ("files[1]", "notes.docx", "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
             b"PK\x03\x04docx")])
        # --json: the message id and each file's name and size, never the signed URLs unless --show-url.
        code, out, _ = self.run_cli("--json", "send", "#ops", "--attach", pdf)
        self.assertEqual(code, 0)
        self.assertNotIn("SIGNED", out)
        result = json.loads(out)
        self.assertEqual((result["id"], [(a["filename"], a["size"]) for a in result["attachments"]]),
                         ("400000000000000050", [("report.pdf", 11), ("notes.docx", 8)]))
        self.assertNotIn("content", self.fake.calls[-1]["body"])  # no text: the files alone
        self.assertIn("SIGNED1", self.run_cli("--json", "send", "#ops", "--attach", pdf, "--show-url")[1])
        # A thread id is a target as for text; a 403 names the thread permissions, Attach Files included.
        thread = {"id": "700000000000000001", "name": "daily", "type": 11, "parent_id": OPS, "guild_id": ALPHA}
        self.fake.routes[("GET", f"/channels/{thread['id']}")] = [(200, {}, thread)]
        self.assertEqual(self.run_cli("send", thread["id"], "--attach", pdf)[0], 0)
        self.assertEqual(self.fake.mutations()[-1], ("POST", f"/channels/{thread['id']}/messages"))
        self.fake.routes[("POST", f"/channels/{thread['id']}/messages")] = [(403, {}, {"message": "Missing Permissions", "code": 50013})]
        code, _, err = self.run_cli("send", thread["id"], "--attach", pdf)
        self.assertEqual(code, 1)
        self.assertIn("Send Messages in Threads and Attach Files", err)
        self.assertNotIn(TOKEN, err)

    def test_attachments_are_checked_before_any_request(self) -> None:
        pdf, big = self.files(report_pdf=b"x" * 600, big_bin=b"y" * 1200)
        (self.home / "dir").mkdir()
        cases = [
            (["--attach", str(self.home / "missing.pdf")], "missing.pdf: no such file"),
            (["--attach", str(self.home / "dir")], "dir: not a regular file"),
            (["--attach", pdf] * 11, "11 attachments; Discord allows 10 per message"),
            (["--attach", pdf, "--attach", big, "--max-bytes", "1k"], "big.bin: 1200 bytes, over --max-bytes 1024"),
            (["--attach", pdf, "", "--attach", pdf], None),  # an empty text with files is no text, not an error
        ]
        if os.geteuid() != 0:  # root reads anything
            locked = Path(self.files(locked_txt=b"secret")[0])
            locked.chmod(0)
            self.addCleanup(locked.chmod, 0o600)
            cases.append((["--attach", str(locked)], "locked.txt: not readable"))
        for extra, message in cases:
            with self.subTest(extra=extra[:4]):
                self.fake.calls.clear()
                code, _, err = self.run_cli("send", "#ops", *extra, "--dry-run")
                if message is None:
                    self.assertEqual(code, 0, err)
                    continue
                self.assertEqual(code, 2, err)
                self.assertIn(message, err)
                self.assertEqual(self.fake.calls, [], "nothing is requested, not even the channel lookup")
        # The limit is per file (two files may exceed it together) ...
        self.assertEqual(self.run_cli("send", "#ops", "--attach", pdf, "--attach", pdf, "--max-bytes", "1k",
                                      "--dry-run")[0], 0)
        # ... and by default the server's, from its boost tier: 20 MiB without boosts, 50 MiB at tier 2.
        # A sparse file uses no disk space; only GET lookups run before the refusal.
        mib = 1024 * 1024
        with open(big, "r+b") as handle:
            handle.truncate(20 * mib + 1)
        self.fake.routes[("GET", f"/guilds/{ALPHA}")] = [(200, {}, {"id": ALPHA, "name": "Alpha", "premium_tier": 0})]
        code, _, err = self.run_cli("send", "#ops", "--attach", big)
        self.assertEqual(code, 2)
        self.assertIn(f"big.bin: {20 * mib + 1} bytes, over 20 MiB, the per-file upload limit of Alpha (boost tier 0;", err)
        self.assertEqual(self.fake.calls[-1]["path"], f"/guilds/{ALPHA}")
        self.fake.routes[("GET", f"/guilds/{ALPHA}")] = [(200, {}, {"id": ALPHA, "name": "Alpha", "premium_tier": 2})]
        self.assertEqual(self.run_cli("send", "#ops", "--attach", big, "--dry-run")[0], 0)
        with open(big, "r+b") as handle:
            handle.truncate(50 * mib + 1)
        self.assertIn("over 50 MiB, the per-file upload limit of Alpha (boost tier 2;", self.run_cli("send", "#ops", "--attach", big)[2])
        self.assertEqual(self.run_cli("send", "#ops", "--attach", big, "--max-bytes", "60m", "--dry-run")[0], 0)
        with contextlib.redirect_stderr(io.StringIO()):  # argparse prints its usage error there
            self.assertEqual(self.run_cli("send", "#ops", "--attach", big, "--max-bytes", "lots")[0], 2)
        self.assertEqual(self.fake.mutations(), [])

    def test_send_attach_dry_run_lists_each_file_and_sends_nothing(self) -> None:
        pdf, blob = self.files(report_pdf=b"%PDF" * 3, data_xyz=b"\x00" * 5)
        code, out, _ = self.run_cli("--dry-run", "send", "#ops", "see attached", "--attach", pdf, "--attach", blob)
        self.assertEqual(code, 0)
        self.assertIn(f"dry run: would send a message with 2 attachments to #ops ({OPS})", out)
        self.assertIn('"content": "see attached"', out)
        self.assertIn("  attach: report.pdf  12 bytes  application/pdf", out)
        self.assertIn("  attach: data.xyz  5 bytes  application/octet-stream", out)
        code, out, _ = self.run_cli("--dry-run", "--json", "send", "#ops", "--attach", pdf)
        plan = json.loads(out)
        self.assertEqual(plan["attachments"], [{"filename": "report.pdf", "size": 12, "content_type": "application/pdf"}])
        self.assertNotIn("content", plan["body"])
        self.assertEqual(self.fake.mutations(), [])
        self.assertNotIn(TOKEN, out)

    def test_too_large_uploads_get_a_readable_error(self) -> None:
        pdf, = self.files(report_pdf=b"%PDF")
        for response in [(413, {}, b"<html>413 Request Entity Too Large</html>"),
                         (400, {}, {"message": "Request entity too large", "code": 40005})]:
            with self.subTest(status=response[0]):
                self.fake.routes[("POST", f"/channels/{OPS}/messages")] = [response]
                code, _, err = self.run_cli("send", "#ops", "--attach", pdf)
                self.assertEqual(code, 1)
                self.assertIn(f"HTTP {response[0]}: an attachment is over Discord's upload limit for this server", err)

    # Name resolution ---------------------------------------------------------------
    def test_an_ambiguous_channel_name_needs_guild_and_is_never_guessed(self) -> None:
        code, _, err = self.run_cli("read", "#general")
        self.assertEqual(code, 2)
        self.assertIn("matches 2 channels; pass --guild", err)
        self.assertIn(f"in Alpha ({GENERAL_A})", err)
        self.assertIn(f"in Beta ({GENERAL_B})", err)
        self.assertFalse(any("/messages" in c["path"] for c in self.fake.calls))
        self.fake.routes[("GET", f"/channels/{GENERAL_B}/messages")] = [(200, {}, [])]
        code, out, _ = self.run_cli("read", "#general", "--guild", "beta")
        self.assertEqual(code, 0)
        self.assertEqual(self.fake.calls[-1]["path"], f"/channels/{GENERAL_B}/messages")
        # An id or <#id> needs no name lookup; an unknown name is an error.
        self.fake.routes[("GET", f"/channels/{RANDOM}/messages")] = [(200, {}, [])]
        self.assertEqual(self.run_cli("read", f"<#{RANDOM}>")[0], 0)
        code, _, err = self.run_cli("read", "#nope")
        self.assertEqual(code, 2)
        self.assertIn("no channel #nope", err)
        self.assertIn("similar: #general in Alpha", self.run_cli("read", "#gen")[2])  # a part of a name: suggested only
        # A guild-scoped command with 3 servers needs --guild.
        code, _, err = self.run_cli("roles")
        self.assertEqual(code, 2)
        self.assertIn("pass --guild", err)

    def test_an_emoji_prefixed_name_resolves_only_when_it_is_the_single_match(self) -> None:
        chat, chat_thread = "200000000000000005", "700000000000000009"
        CHANNELS[GAMMA].append({"id": chat, "name": "💬chat", "type": 0, "guild_id": GAMMA})
        CHANNELS[ALPHA].append({"id": "200000000000000006", "name": "📣 news", "type": 0, "guild_id": ALPHA})
        self.addCleanup(CHANNELS[ALPHA].pop)
        self.addCleanup(CHANNELS[GAMMA].pop)
        self.fake = FakeDiscord()
        for guild in (ALPHA, BETA, GAMMA):
            self.fake.routes[("GET", f"/guilds/{guild}/threads/active")] = [(200, {}, {"threads": []})]
        self.fake.routes[("GET", f"/channels/{chat}/messages")] = [(200, {}, [])]
        code, _, err = self.run_cli("read", "#chat")
        self.assertEqual(code, 0, err)
        self.assertIn(f"resolved #chat to #💬chat ({chat}) in Gamma", err)
        self.assertEqual(self.fake.calls[-1]["path"], f"/channels/{chat}/messages")
        # An exact name wins without a note; an emoji-prefixed name typed in full matches too.
        self.fake.routes[("GET", f"/channels/{OPS}/messages")] = [(200, {}, [])]
        code, _, err = self.run_cli("read", "#ops")
        self.assertEqual((code, err), (0, ""))
        self.assertEqual(self.run_cli("read", "#💬chat")[0], 0)
        # Several stripped matches (here a channel and an active thread) are an error listing them, never a pick.
        self.fake.routes[("GET", f"/guilds/{ALPHA}/threads/active")] = [(200, {}, {"threads": [
            {"id": chat_thread, "name": "🧵chat", "type": 11, "parent_id": OPS, "guild_id": ALPHA}]})]
        self.fake.calls.clear()
        code, _, err = self.run_cli("send", "#chat", "hi")
        self.assertEqual(code, 2)
        self.assertIn("matches 2 names once emoji and symbols are ignored", err)
        self.assertIn(f"#💬chat in Gamma ({chat})", err)
        self.assertIn(f"#🧵chat in Alpha ({chat_thread})", err)
        self.assertEqual(self.fake.mutations(), [])
        # --guild narrows it to one; the thread fallback resolves the same way.
        self.fake.routes[("GET", f"/channels/{chat_thread}/messages")] = [(200, {}, [])]
        code, _, err = self.run_cli("read", "#chat", "--guild", "Alpha")
        self.assertEqual(code, 0, err)
        self.assertIn(f"resolved #chat to #🧵chat ({chat_thread}) in Alpha", err)
        self.fake.routes[("GET", "/channels/200000000000000006/messages")] = [(200, {}, [])]
        self.assertEqual(self.run_cli("read", "#news")[0], 0)  # "📣 news": symbols and spaces stripped

    # Rate limits -------------------------------------------------------------------
    def test_429_is_retried_after_retry_after_and_gives_up_when_bounded(self) -> None:
        self.fake.routes[("GET", "/users/@me/guilds")] = [(429, {}, {"retry_after": 1.5, "global": False}), (200, {}, GUILDS)]
        code, out, _ = self.run_cli("guilds")
        self.assertEqual(code, 0, out)
        self.assertEqual(self.clock.sleeps, [1.5])
        self.assertIn("Alpha", out)
        self.fake.routes[("GET", "/users/@me/guilds")] = [(429, {"retry-after": "2"}, b"")]
        self.clock.sleeps.clear()
        code, _, err = self.run_cli("guilds")
        self.assertEqual(code, 1)
        self.assertIn("rate limited", err)
        self.assertEqual(self.clock.sleeps, [2.0] * config_module.MAX_RATE_LIMIT_RETRIES)
        self.fake.routes[("GET", "/users/@me/guilds")] = [(429, {}, {"retry_after": 3600})]
        self.clock.sleeps.clear()
        code, _, err = self.run_cli("guilds")
        self.assertEqual(code, 1)
        self.assertEqual(self.clock.sleeps, [])  # never sleeps an hour

    def test_an_exhausted_bucket_waits_for_its_reset_before_the_next_request(self) -> None:
        exhausted = {"x-ratelimit-bucket": "abc", "x-ratelimit-remaining": "0", "x-ratelimit-reset-after": "2.5"}
        self.fake.routes[("GET", f"/channels/{OPS}/messages")] = [(200, exhausted, [])]
        code, _, _ = self.run_cli("--json", "wait", "#ops", "--after", "400000000000000001", "--timeout", "3s")
        self.assertEqual(code, 3)
        # Backoff sleeps 2 s, then the next poll waits the bucket out to its reset at 2.5 s.
        self.assertEqual(self.clock.sleeps[:2], [2.0, 0.5])

    # wait --------------------------------------------------------------------------
    def test_wait_backs_off_and_times_out(self) -> None:
        self.fake.routes[("GET", f"/channels/{OPS}/messages")] = [(200, {}, [])]
        code, out, err = self.run_cli("wait", "#ops", "--after", "400000000000000001", "--timeout", "20s")
        self.assertEqual(code, 3)
        self.assertIn("no matching message", err)
        self.assertEqual(out, "")
        self.assertEqual(self.clock.sleeps, [2.0, 3.0, 4.5, 6.75, 3.75])
        self.assertLessEqual(self.clock.now, 20.0)
        polls = [c for c in self.fake.calls if c["path"] == f"/channels/{OPS}/messages"]
        self.assertEqual(len(polls), 6)
        self.assertTrue(all(p["query"]["after"] == "400000000000000001" for p in polls))

    def test_wait_skips_its_own_and_other_authors_and_ends_at_the_first_match(self) -> None:
        own = {"id": "400000000000000002", "author": {"id": BOT, "username": "bot"}, "content": "question?"}
        other = {"id": "400000000000000003", "author": {"id": "300000000000000009", "username": "bob"}, "content": "not me"}
        reply = {"id": "400000000000000004", "author": {"id": USER, "username": "mallory", "global_name": "Mallory"},
                 "content": "the answer", "timestamp": "2026-11-27T10:00:00+00:00"}
        self.fake.routes[("GET", f"/channels/{OPS}/messages")] = [(200, {}, [own]), (200, {}, [other]), (200, {}, [reply])]
        code, out, _ = self.run_cli("wait", "#ops", "--after", "400000000000000001", "--from", "Mallory")
        self.assertEqual(code, 0, out)
        self.assertIn("the answer", out)
        self.assertNotIn("not me", out)
        polls = [c["query"]["after"] for c in self.fake.calls if c["path"] == f"/channels/{OPS}/messages"]
        self.assertEqual(polls, ["400000000000000001", "400000000000000002", "400000000000000003"])  # the cursor advances

    def test_webhooks_hide_their_url_unless_asked_and_delete_needs_yes(self) -> None:
        hook_token = "WEBHOOK-SECRET-token-77"
        hook = {"id": "500000000000000001", "type": 1, "name": "ci", "channel_id": OPS, "guild_id": ALPHA,
                "token": hook_token, "url": f"https://discord.com/api/webhooks/500000000000000001/{hook_token}",
                "user": {"id": BOT, "username": "bot"}}
        self.fake.routes[("GET", f"/guilds/{ALPHA}/webhooks")] = [(200, {}, [hook])]
        self.fake.routes[("GET", f"/channels/{OPS}/webhooks")] = [(200, {}, [hook])]
        self.fake.routes[("GET", "/webhooks/500000000000000001")] = [(200, {}, hook)]
        self.fake.routes[("POST", f"/channels/{OPS}/webhooks")] = [(200, {}, hook)]
        for argv in (("webhooks", "--guild", "Alpha"), ("--json", "webhooks", "#ops"), ("webhook-create", "#ops", "ci"),
                     ("--json", "webhook-create", "#ops", "ci")):
            with self.subTest(argv=argv):
                code, out, err = self.run_cli(*argv)
                self.assertEqual(code, 0, err)
                self.assertNotIn(hook_token, out + err)
                self.assertIn("500000000000000001", out)
        code, out, _ = self.run_cli("webhooks", "#ops", "--show-url")
        self.assertIn(f"url: https://discord.com/api/webhooks/500000000000000001/{hook_token}", out)
        code, out, _ = self.run_cli("webhook-create", "#ops", "ci", "--show-url")
        self.assertIn(hook_token, out)
        # Create sends only the name; a reserved name is refused before any request.
        self.assertEqual([c["body"] for c in self.fake.calls if c["method"] == "POST"][-1], {"name": "ci"})
        self.fake.calls.clear()
        code, _, err = self.run_cli("webhook-create", "#ops", "my discord hook")
        self.assertEqual(code, 2)
        self.assertEqual(self.fake.mutations(), [])
        self.assertEqual(self.run_cli("--dry-run", "webhook-create", "#ops", "ci")[0], 0)
        self.assertEqual(self.fake.mutations(), [])
        # Delete by name within --guild, refused without --yes.
        code, out, _ = self.run_cli("webhook-delete", "ci", "--guild", "Alpha")
        self.assertEqual(code, 4)
        self.assertIn("DELETE webhook 'ci' (500000000000000001)", out)
        self.assertNotIn(hook_token, out)
        self.assertEqual(self.fake.mutations(), [])
        self.assertEqual(self.run_cli("webhook-delete", "500000000000000001", "--yes")[0], 0)
        self.assertEqual(self.fake.mutations(), [("DELETE", "/webhooks/500000000000000001")])

    def test_roles_are_created_edited_assigned_and_deleted_with_their_gates(self) -> None:
        role = {"id": "600000000000000001", "name": "mods", "permissions": str(1 << 13), "color": 0,
                "hoist": False, "mentionable": False, "position": 3}
        self.fake.routes[("GET", f"/guilds/{ALPHA}/roles")] = [(200, {}, [role])]
        # A role without permissions is created at once; granting permissions needs --yes.
        self.assertEqual(self.run_cli("role-create", "helpers", "--guild", "Alpha")[0], 0)
        self.assertEqual(self.fake.mutations(), [("POST", f"/guilds/{ALPHA}/roles")])
        self.fake.calls.clear()
        self.assertEqual(self.run_cli("role-create", "admins", "--guild", "Alpha", "--permissions", "administrator")[0], 4)
        self.assertEqual(self.fake.mutations(), [])
        # Cosmetic edits apply directly; a permission change shows before -> after and needs --yes.
        self.assertEqual(self.run_cli("role-edit", "mods", "--guild", "Alpha", "--name", "moderators", "--hoist")[0], 0)
        self.assertEqual(self.fake.calls[-1]["body"], {"name": "moderators", "hoist": True})
        self.fake.calls.clear()
        code, out, _ = self.run_cli("role-edit", "mods", "--guild", "Alpha", "--grant", "kick_members",
                                    "--revoke", "manage_messages")
        self.assertEqual(code, 4)
        self.assertIn("permissions manage_messages -> kick_members", out)
        self.assertEqual(self.fake.mutations(), [])
        self.assertEqual(self.run_cli("role-edit", "mods", "--guild", "Alpha", "--grant", "kick_members", "--yes")[0], 0)
        self.assertEqual(self.fake.calls[-1]["body"], {"permissions": str((1 << 13) | (1 << 1))})
        self.assertEqual(self.run_cli("role-edit", "mods", "--guild", "Alpha", "--position", "5", "--name", "x")[0], 2)
        self.assertEqual(self.run_cli("role-edit", "mods", "--guild", "Alpha")[0], 2)  # nothing to change
        # A move renumbers every role whose place changes (a lone entry lets Discord's ties decide).
        stack = [{"id": ALPHA, "name": "@everyone", "position": 0, "permissions": "0"},
                 {"id": "600000000000000005", "name": "neutral", "position": 1, "permissions": "0"},
                 {"id": "600000000000000004", "name": "late", "position": 2, "permissions": "0"},
                 {"id": "600000000000000003", "name": "pax", "position": 3, "permissions": "0"},
                 {**role, "position": 4}]
        self.fake.routes[("GET", f"/guilds/{ALPHA}/roles")] = [(200, {}, stack)]
        self.fake.calls.clear()
        code, out, _ = self.run_cli("role-edit", "neutral", "--guild", "Alpha", "--above", "late")
        self.assertEqual(code, 4)
        self.assertIn("from position 1 to 2, above late and below pax (2 roles renumbered)", out)
        self.assertEqual(self.run_cli("role-edit", "neutral", "--guild", "Alpha", "--above", "late", "--yes")[0], 0)
        self.assertEqual(self.fake.calls[-1]["body"], [{"id": "600000000000000004", "position": 1},
                                                       {"id": "600000000000000005", "position": 2}])
        self.assertEqual(self.run_cli("role-edit", "neutral", "--guild", "Alpha", "--position", "9", "--yes")[0], 0)
        self.assertEqual(self.fake.calls[-1]["body"], [{"id": "600000000000000004", "position": 1},
                                                       {"id": "600000000000000003", "position": 2},
                                                       {"id": "600000000000000001", "position": 3},
                                                       {"id": "600000000000000005", "position": 4}])
        self.fake.calls.clear()
        code, out, _ = self.run_cli("role-edit", "pax", "--guild", "Alpha", "--below", "mods", "--yes")
        self.assertEqual((code, self.fake.mutations()), (0, []))
        self.assertIn("already there", out)
        code, _, err = self.run_cli("role-edit", "pax", "--above", "pax", "--guild", "Alpha", "--yes")
        self.assertEqual(code, 2)
        self.assertIn("above or below itself", err)
        with contextlib.redirect_stderr(io.StringIO()):  # argparse: --above and --position exclude each other
            self.assertEqual(self.run_cli("role-edit", "pax", "--above", "late", "--position", "2", "--guild", "Alpha")[0], 2)
        self.fake.routes[("GET", f"/guilds/{ALPHA}/roles")] = [(200, {}, [role])]
        # Assigning, removing and deleting need --yes.
        self.fake.calls.clear()
        for argv in (("role-add", "mallory", "mods"), ("role-remove", "mallory", "mods"), ("role-delete", "mods")):
            self.assertEqual(self.run_cli(*argv, "--guild", "Alpha")[0], 4, argv)
        self.assertEqual(self.fake.mutations(), [])
        self.assertEqual(self.run_cli("role-add", "mallory", "mods", "--guild", "Alpha", "--yes")[0], 0)
        self.assertEqual(self.fake.mutations(), [("PUT", f"/guilds/{ALPHA}/members/{USER}/roles/600000000000000001")])

    def test_threads_are_listed_created_and_usable_as_targets(self) -> None:
        thread = {"id": "700000000000000001", "name": "daily-standup", "type": 11, "parent_id": OPS, "guild_id": ALPHA,
                  "message_count": 4, "thread_metadata": {"archived": False}}
        other = {**thread, "id": "700000000000000002", "name": "elsewhere", "parent_id": GENERAL_A}
        self.fake.routes[("GET", f"/guilds/{ALPHA}/threads/active")] = [(200, {}, {"threads": [thread, other], "members": []})]
        for guild in (BETA, GAMMA):
            self.fake.routes[("GET", f"/guilds/{guild}/threads/active")] = [(200, {}, {"threads": [], "members": []})]
        self.fake.routes[("GET", f"/channels/{thread['id']}")] = [(200, {}, thread)]
        # threads of one channel: only its own, with the parent's name.
        code, out, _ = self.run_cli("--json", "threads", "#ops")
        self.assertEqual(code, 0, out)
        self.assertEqual([(t["id"], t["parent"]) for t in json.loads(out)], [(thread["id"], "ops")])
        code, out, _ = self.run_cli("threads")
        self.assertIn("700000000000000001  daily-standup  in #ops  public thread  4 msgs", out)
        self.assertIn("elsewhere", out)
        # Started on a message, and as a public thread in a channel; --dry-run sends nothing.
        self.fake.routes[("POST", f"/channels/{OPS}/messages/400000000000000001/threads")] = [(201, {}, thread)]
        code, out, _ = self.run_cli("thread-create", "#ops", "daily-standup", "--message", "400000000000000001",
                                    "--auto-archive", "1440")
        self.assertEqual(code, 0, out)
        self.assertIn("created thread 700000000000000001", out)
        self.assertEqual(self.fake.calls[-1]["body"], {"name": "daily-standup", "auto_archive_duration": 1440})
        self.fake.routes[("POST", f"/channels/{OPS}/threads")] = [(201, {}, thread)]
        code, out, _ = self.run_cli("--json", "thread-create", "#ops", "notes")
        self.assertEqual(json.loads(out)["id"], thread["id"])
        self.assertEqual(self.fake.calls[-1]["body"], {"name": "notes", "type": 11})
        self.fake.calls.clear()
        self.assertEqual(self.run_cli("--dry-run", "thread-create", "#ops", "notes", "--message", "400000000000000001")[0], 0)
        self.assertEqual(self.run_cli("thread-create", "#ops", "x", "--private", "--message", "400000000000000001")[0], 2)
        self.assertEqual(self.fake.mutations(), [])
        # A thread id, or an active thread's name, is a target like a channel.
        self.fake.routes[("GET", f"/channels/{thread['id']}/messages")] = [(200, {}, [])]
        self.assertEqual(self.run_cli("send", thread["id"], "in the thread")[0], 0)
        self.assertEqual(self.fake.mutations(), [("POST", f"/channels/{thread['id']}/messages")])
        self.assertEqual(self.run_cli("read", "#daily-standup")[0], 0)
        self.assertEqual(self.fake.calls[-1]["path"], f"/channels/{thread['id']}/messages")
        self.assertEqual(self.run_cli("thread-create", thread["id"], "nested")[0], 2)  # a thread in a thread
        # A 403 names the thread permission.
        self.fake.routes[("POST", f"/channels/{thread['id']}/messages")] = [(403, {}, {"message": "Missing Permissions", "code": 50013})]
        code, _, err = self.run_cli("send", thread["id"], "again")
        self.assertEqual(code, 1)
        self.assertIn("Send Messages in Threads", err)

    def test_system_messages_are_labelled(self) -> None:
        pin = {"id": "400000000000000005", "type": 6, "content": "", "author": {"id": BOT, "username": "bot"},
               "message_reference": {"message_id": "400000000000000004"}}
        self.assertIn("bot: (pinned a message) [reply to 400000000000000004]", text_module.format_message(pin))
        self.assertIn("(system message type 99)", text_module.format_message({**pin, "type": 99}))
        self.assertIn("(thread starter message)", text_module.format_message({**pin, "type": 21}))

    # Attachments -------------------------------------------------------------------
    def attachment(self, n: int, filename: str, size: int, content_type: str = "image/png",
                   host: str = "cdn.discordapp.com") -> dict[str, Any]:
        url = f"https://{host}/attachments/{OPS}/80000000000000000{n}/x?ex=1&is=2&hm=SIGNED{n}"
        return {"id": f"80000000000000000{n}", "filename": filename, "size": size, "content_type": content_type,
                "url": url, "proxy_url": url.replace("cdn.discordapp.com", "media.discordapp.net")}

    def test_attachments_are_downloaded_from_the_cdn_without_the_token(self) -> None:
        png, dup, evil = (self.attachment(1, "shot.png", 6), self.attachment(2, "../../shot.png", 5),
                          self.attachment(3, "..\\.bashrc", 3, "text/plain"))
        message = {"id": "400000000000000001", "attachments": [png, dup, evil]}
        self.fake.routes[("GET", f"/channels/{OPS}/messages/400000000000000001")] = [(200, {}, message)]
        self.cdn.routes[png["url"]] = [(503, {}, []), (200, {"content-length": "6"}, [b"PNG", b"abc"])]
        self.cdn.routes[dup["url"]] = [(429, {"retry-after": "2"}, []), (200, {}, [b"12345"])]
        self.cdn.routes[evil["url"]] = [(200, {}, [b"rc!"])]
        out_dir = self.home / "downloads/discord"
        code, out, err = self.run_cli("--json", "attachments", "#ops", "400000000000000001", "--out", str(out_dir))
        self.assertEqual(code, 0, err)
        result = json.loads(out)
        self.assertEqual([(Path(a["path"]).name, a["size"], a["status"]) for a in result["attachments"]],
                         [("shot.png", 6, "saved"), ("shot (2).png", 5, "saved"), ("bashrc", 3, "saved")])
        self.assertEqual(sorted(p.name for p in out_dir.iterdir()), ["bashrc", "shot (2).png", "shot.png"])
        self.assertEqual((out_dir / "shot.png").read_bytes(), b"PNGabc")
        self.assertEqual(stat.S_IMODE(out_dir.stat().st_mode), 0o700)
        self.assertEqual(self.clock.sleeps, [2.0, 2.0])  # one 5xx backoff, one Retry-After
        for call in self.cdn.calls:
            self.assertNotIn("Authorization", call["headers"])
            self.assertNotIn(TOKEN, json.dumps(call["headers"]))
            self.assertEqual(call["headers"]["User-Agent"], config_module.USER_AGENT)
        self.assertNotIn("SIGNED", out + err)  # signed URLs only with --show-url
        # A non-empty directory is refused before any request; a file is not a directory.
        self.fake.calls.clear()
        code, _, err = self.run_cli("attachments", "#ops", "400000000000000001", "--out", str(out_dir))
        self.assertEqual(code, 2)
        self.assertIn("is not empty", err)
        self.assertEqual(self.fake.calls, [])
        self.assertEqual(self.run_cli("attachments", "#ops", "400000000000000001", "--out", str(out_dir / "shot.png"))[0], 2)
        # --show-url prints the signed URLs, in human output too.
        code, out, _ = self.run_cli("attachments", "#ops", "400000000000000001", "--out", str(self.home / "b"), "--show-url")
        self.assertEqual(code, 0)
        self.assertIn(f"url: {png['url']}", out)
        self.assertIn("proxy_url: https://media.discordapp.net/", out)

    def test_attachments_refuse_other_hosts_and_oversized_files_and_filter_types(self) -> None:
        big, foreign, text, ok, liar = (self.attachment(1, "big.zip", 50, "application/zip"),
                                        self.attachment(2, "x.png", 3, host="evil.example"),
                                        self.attachment(3, "notes.txt", 3, "text/plain; charset=utf-8"),
                                        self.attachment(4, "ok.png", 3), self.attachment(5, "liar.png", 2))
        foreign["proxy_url"] = "http://media.discordapp.net/x.png"  # not https either
        self.fake.routes[("GET", f"/channels/{OPS}/messages/400000000000000001")] = [
            (200, {}, {"id": "400000000000000001", "attachments": [big, foreign, text]})]
        self.fake.routes[("GET", f"/channels/{OPS}/messages/400000000000000002")] = [
            (200, {}, {"id": "400000000000000002", "attachments": [ok, liar]})]
        self.cdn.routes[ok["url"]] = [(200, {}, [b"abc"])]
        self.cdn.routes[liar["url"]] = [(200, {}, [b"0123456789", b"0123456789"])]  # says 2 bytes, streams 20
        out_dir = self.home / "a"
        code, out, err = self.run_cli("--json", "attachments", "#ops", "400000000000000001", "400000000000000002",
                                      "--out", str(out_dir), "--max-bytes", "10", "--type", "image/*")
        self.assertEqual(code, 1)  # something was not saved
        status = {a["filename"]: a["status"] for a in json.loads(out)["attachments"]}
        self.assertEqual(status, {"big.zip": "skipped", "x.png": "refused", "notes.txt": "skipped",
                                  "ok.png": "saved", "liar.png": "failed"})
        self.assertIn("2 attachment(s) not saved", err)
        self.assertIn("past --max-bytes 10", err)
        self.assertEqual(sorted(p.name for p in out_dir.iterdir()), ["ok.png"])  # no partial or temp file left
        self.assertEqual([c["url"] for c in self.cdn.calls], [ok["url"], liar["url"]])  # never the foreign host
        # Without --type, the size limit refuses from the metadata before downloading; text/plain matches its type.
        self.cdn.calls.clear()
        code, out, _ = self.run_cli("attachments", "#ops", "400000000000000001", "--out", str(self.home / "c"),
                                    "--max-bytes", "10", "--type", "text/plain")
        self.assertIn("skipped big.zip", out)
        self.assertEqual(code, 1)  # x.png is filtered out, but notes.txt has no CDN route (404)
        self.assertIn("CDN HTTP 404", out)
        code, out, _ = self.run_cli("attachments", "#ops", "400000000000000001", "--out", str(self.home / "d"), "--max-bytes", "10")
        self.assertIn("refused big.zip  50 bytes", out)
        self.assertNotIn("big.zip", [c["url"].rsplit("/", 1)[-1] for c in self.cdn.calls])
        # --dry-run lists what would be saved, downloads nothing, creates no directory; no --yes needed.
        self.cdn.calls.clear()
        dry = self.home / "dry"
        code, out, _ = self.run_cli("--dry-run", "attachments", "#ops", "400000000000000002", "--out", str(dry))
        self.assertEqual(code, 0, out)
        self.assertIn(f"would save {dry / 'ok.png'}  3 bytes  image/png  message 400000000000000002", out)
        self.assertEqual(self.cdn.calls, [])
        self.assertFalse(dry.exists())
        self.assertEqual(self.run_cli("attachments", "#ops", "not-an-id", "--out", str(dry))[0], 2)

    def test_safe_filenames(self) -> None:
        self.assertEqual(text_module.safe_filename("a/b\\c.txt", "f"), "c.txt")
        self.assertEqual(text_module.safe_filename(". .hidden", "f"), "hidden")
        self.assertEqual(text_module.safe_filename("..", "attachment-1"), "attachment-1")
        self.assertEqual(text_module.safe_filename("bad\x00name\n.png", "f"), "badname.png")
        long = text_module.safe_filename("x" * 300 + ".jpeg", "f")
        self.assertEqual((len(long), long[-5:]), (config_module.MAX_FILENAME, ".jpeg"))
        taken: set[str] = set()
        self.assertEqual([text_module.unique_filename(n, taken) for n in ("a.png", "A.png", "a.png", "README")],
                         ["a.png", "A (2).png", "a (3).png", "README"])

    def test_read_hides_signed_attachment_urls_unless_asked(self) -> None:
        reply = {"id": "400000000000000001", "author": {"id": USER, "username": "mallory"}, "content": "see",
                 "attachments": [self.attachment(1, "a.png", 3)]}
        message = {**reply, "id": "400000000000000002", "referenced_message": reply}
        self.fake.routes[("GET", f"/channels/{OPS}/messages")] = [(200, {}, [message])]
        code, out, _ = self.run_cli("--json", "read", "#ops")
        self.assertEqual(code, 0)
        self.assertNotIn("SIGNED", out)
        read = json.loads(out)[0]
        self.assertEqual(read["attachments"][0]["filename"], "a.png")  # metadata stays
        self.assertNotIn("url", read["referenced_message"]["attachments"][0])
        self.assertIn("SIGNED1", self.run_cli("--json", "read", "#ops", "--show-url")[1])
        code, out, _ = self.run_cli("--json", "wait", "#ops", "--after", "400000000000000000")
        self.assertEqual(code, 0)
        self.assertNotIn("SIGNED", out)

    def test_cdn_url_allowlist(self) -> None:
        for url in ("https://cdn.discordapp.com/a", "https://media.discordapp.net:443/a"):
            self.assertTrue(transport_module.cdn_url_allowed(url), url)
        for url in ("http://cdn.discordapp.com/a", "https://cdn.discordapp.com.evil.example/a",
                    "https://user@cdn.discordapp.com/a", "https://cdn.discordapp.com:8443/a",
                    "https://discord.com/api/v10/x", "", None, "https://[::1/a"):
            self.assertFalse(transport_module.cdn_url_allowed(url), url)

    # Layout: channels tree, channel-move, layout, layout-apply -----------------------------------
    def layout_guild(self, extra_archive: int = 0) -> dict[str, str]:
        """Gamma becomes: #random at the top; Info (welcome synced, rules own perms); Ops (alerts, digest,
        voice room); Archive (old synced, older own perms, plus extra_archive filler channels)."""
        ids = {name: f"5000000000000000{n:02d}" for n, name in enumerate(
            ("info", "ops", "archive", "welcome", "rules", "alerts", "digest", "room", "old", "older"), start=10)}
        read_only = [{"id": GAMMA, "type": 0, "allow": "0", "deny": "2048"}]

        def ch(name: str, kind: int, position: int, parent: str | None, overwrites: list[dict[str, Any]]) -> dict[str, Any]:
            return {"id": ids.get(name, name), "name": name, "type": kind, "position": position, "guild_id": GAMMA,
                    "parent_id": ids[parent] if parent else None, "permission_overwrites": overwrites}
        channels = [
            {**CHANNELS[GAMMA][0], "position": 0, "parent_id": None},
            ch("info", 4, 0, None, read_only), ch("ops", 4, 1, None, []), ch("archive", 4, 2, None, read_only),
            ch("welcome", 0, 0, "info", read_only), ch("rules", 0, 1, "info", []),
            ch("alerts", 0, 0, "ops", []), ch("digest", 0, 1, "ops", []), ch("room", 2, 0, "ops", []),
            ch("old", 0, 0, "archive", read_only), ch("older", 0, 1, "archive", []),
        ]
        for n in range(extra_archive):
            filler = ch(f"6000000000000000{n:02d}", 0, 2 + n, "archive", read_only)
            filler["name"] = f"filler-{n}"
            channels.append(filler)
        self.fake.routes[("GET", f"/guilds/{GAMMA}/channels")] = [(200, {}, channels)]
        for channel in channels:
            self.fake.routes[("GET", f"/channels/{channel['id']}")] = [(200, {}, channel)]
        self.fake.routes[("GET", f"/guilds/{GAMMA}/roles")] = [(200, {}, [{"id": GAMMA, "name": "@everyone"}])]
        return ids

    def bulk_body(self) -> dict[str, dict[str, Any]]:
        """Every bulk channel request merged by id (a parent change goes alone, then one request places all)."""
        bodies = [c["body"] for c in self.fake.calls if (c["method"], c["path"]) == ("PATCH", f"/guilds/{GAMMA}/channels")]
        self.assertTrue(bodies)
        for body in bodies:  # Discord refuses more than one parent change per request (the fake answers 400)
            self.assertLessEqual(sum("parent_id" in entry for entry in body), 1, body)
        merged: dict[str, dict[str, Any]] = {}
        for body in bodies:
            for entry in body:
                merged.setdefault(entry["id"], {}).update(entry)
        return merged

    def test_channels_prints_the_tree_and_marks_channels_with_their_own_permissions(self) -> None:
        ids = self.layout_guild()
        code, out, _ = self.run_cli("channels", "--guild", "Gamma")
        self.assertEqual(code, 0, out)
        lines = [line.strip() for line in out.splitlines()]
        names = [line.split()[0] for line in lines[1:]]
        self.assertEqual(names, ["#random", "info", "#welcome", "#rules", "ops", "#alerts", "#digest", "#room",
                                 "archive", "#old", "#older"])
        self.assertIn("(own permissions)", next(line for line in lines if line.startswith("#rules")))
        self.assertNotIn("own permissions", next(line for line in lines if line.startswith("#welcome")))
        self.assertNotIn("own permissions", next(line for line in lines if line.startswith("#random")))
        data = {c["name"]: c for c in json.loads(self.run_cli("--json", "channels", "--guild", "Gamma")[1])}
        self.assertEqual((data["rules"]["parent_id"], data["rules"]["synced"]), (ids["info"], False))
        self.assertEqual((data["random"]["synced"], data["info"]["type"]), (None, "category"))

    def test_channel_perms_show_reads_overwrites_and_sync_state(self) -> None:
        ids = self.layout_guild()
        older = {**next(c for c in self.fake.routes[("GET", f"/guilds/{GAMMA}/channels")][0][2] if c["name"] == "older"),
                 "permission_overwrites": [{"id": USER, "type": 1, "allow": str(1 << 10), "deny": "0"},
                                           {"id": GAMMA, "type": 0, "allow": "0", "deny": str(1 << 11)}]}
        self.fake.routes[("GET", f"/channels/{ids['older']}")] = [(200, {}, older)]
        self.fake.routes[("GET", f"/guilds/{GAMMA}/members/{USER}")] = [(200, {}, {"user": {"id": USER, "username": "mallory"}})]
        code, out, _ = self.run_cli("channel-perms", ids["older"], "--show")
        self.assertEqual(code, 0, out)
        self.assertIn("#older", out)
        self.assertIn("in archive, own permissions (differ from the category)", out)  # the member rule is extra
        self.assertIn("in archive, synced with it", self.run_cli("channel-perms", ids["old"], "--show")[1])
        self.assertLess(out.index("@everyone: allow none | deny send_messages"), out.index("member mallory: allow view_channel"))
        code, out, _ = self.run_cli("--json", "channel-perms", "#rules", "--guild", "Gamma", "--show")
        data = json.loads(out)
        self.assertEqual((data["synced"], data["category"]["name"], data["overwrites"]), (False, "info", []))
        code, out, _ = self.run_cli("channel-perms", "archive", "--guild", "Gamma", "--show")  # a category by name
        self.assertIn("at the top (nothing inherited)", out)
        self.assertIn("@everyone: allow none | deny send_messages", out)
        for argv, message in ((("#rules", "@everyone", "--show"), "--show only reads"), (("#rules",), "or use --show")):
            code, _, err = self.run_cli("channel-perms", *argv, "--guild", "Gamma")
            self.assertEqual(code, 2, argv)
            self.assertIn(message, err)
        self.assertEqual(self.fake.mutations(), [])

    def test_channel_move_changes_category_and_place_and_syncs_permissions_only_with_yes(self) -> None:
        ids = self.layout_guild()
        code, out, _ = self.run_cli("channel-move", "#digest", "--category", "archive")
        self.assertEqual(code, 0, out)  # a move without --sync-perms keeps the channel's permissions: no --yes
        body = self.bulk_body()
        self.assertEqual(body[ids["digest"]], {"id": ids["digest"], "position": 2, "parent_id": ids["archive"]})
        self.assertEqual([body[ids[n]]["position"] for n in ("old", "older", "alerts", "room")], [0, 1, 0, 1])
        self.assertNotIn(ids["welcome"], body)  # untouched categories are not renumbered
        self.assertEqual(len(self.fake.mutations()), 2)  # the parent change alone, then the places

        self.fake.calls.clear()
        code, out, _ = self.run_cli("channel-move", "#rules", "--category", "archive", "--first", "--sync-perms")
        self.assertEqual(code, 4, out)
        self.assertIn("refused: this would move #rules", out)
        self.assertIn("permissions become the category's: @everyone: nothing -> deny send_messages", out)
        self.assertEqual(self.fake.mutations(), [])
        code, out, _ = self.run_cli("--yes", "channel-move", "#rules", "--category", "archive", "--first", "--sync-perms")
        self.assertEqual(code, 0, out)
        body = self.bulk_body()
        self.assertEqual(body[ids["rules"]], {"id": ids["rules"], "position": 0, "parent_id": ids["archive"],
                                              "lock_permissions": True})
        self.assertNotIn("lock_permissions", body[ids["older"]])  # only the moved channel is synced
        self.assertEqual(self.fake.mutations(), [("PATCH", f"/guilds/{GAMMA}/channels")] * 2)

        # Syncing in place uses the channel's own request; moving to the top clears the parent.
        self.fake.calls.clear()
        code, out, _ = self.run_cli("channel-move", "#older", "--sync-perms")
        self.assertIn("sync the permissions of #older", out)
        self.assertIn(": @everyone: nothing -> deny send_messages", out)
        self.assertEqual(self.run_cli("--yes", "channel-move", "#older", "--sync-perms")[0], 0)
        self.assertEqual(self.fake.mutations(), [("PATCH", f"/channels/{ids['older']}")])
        self.assertEqual(self.fake.calls[-1]["body"]["permission_overwrites"][0]["deny"], "2048")
        self.fake.calls.clear()
        self.assertEqual(self.run_cli("channel-move", "#alerts", "--top", "--first")[0], 0)
        self.assertEqual(self.bulk_body()[ids["alerts"]], {"id": ids["alerts"], "position": 0, "parent_id": None})

    def test_channel_move_orders_siblings_and_categories(self) -> None:
        ids = self.layout_guild()
        self.assertEqual(self.run_cli("channel-move", "#alerts", "--after", "#digest")[0], 0)
        body = self.bulk_body()
        self.assertEqual([body[ids[n]]["position"] for n in ("digest", "alerts", "room")], [0, 1, 2])
        self.assertNotIn("parent_id", body[ids["alerts"]])
        self.fake.calls.clear()
        # --before another category's channel moves it there.
        self.assertEqual(self.run_cli("channel-move", "#welcome", "--before", "#old")[0], 0)
        self.assertEqual(self.bulk_body()[ids["welcome"]], {"id": ids["welcome"], "position": 0, "parent_id": ids["archive"]})
        self.fake.calls.clear()
        code, out, _ = self.run_cli("--json", "channel-move", "archive", "--first")
        self.assertEqual(code, 0, out)
        body = self.bulk_body()
        self.assertEqual([body[ids[n]]["position"] for n in ("archive", "info", "ops")], [0, 1, 2])
        self.fake.calls.clear()
        # Voice channels always sort after text ones: putting the voice room first changes nothing.
        code, out, _ = self.run_cli("channel-move", "#room", "--first")
        self.assertEqual(code, 0, out)
        self.assertIn("nothing to change", out)
        self.assertEqual(self.fake.mutations(), [])

    def test_channel_move_refuses_unclear_or_impossible_moves(self) -> None:
        self.layout_guild(extra_archive=48)  # Archive: old, older and 48 fillers = 50
        for argv, message in ((("archive", "--category", "info"), "a category moves only among categories"),
                              (("#digest", "--category", "info", "--after", "#old"), "is not in info"),
                              (("#digest", "--top", "--sync-perms"), "--sync-perms needs a category"),
                              (("#digest",), "nothing to change"),
                              (("#digest", "--after", "#digest"), "before or after itself"),
                              (("#digest", "--before", "info"), "is a category"),
                              (("#digest", "--category", "#alerts"), "no category #alerts"),
                              (("#digest", "--category", "500000000000000015"), "is a text, not a category"),
                              (("#digest", "--category", "archive"), "Discord allows 50")):
            with self.subTest(argv=argv):
                code, _, err = self.run_cli("channel-move", *argv, "--guild", "Gamma")
                self.assertEqual(code, 2, err)
                self.assertIn(message, err)
        self.assertEqual(self.fake.mutations(), [])

    def test_layout_round_trips_and_layout_apply_rearranges_with_one_confirmation(self) -> None:
        ids = self.layout_guild()
        code, out, _ = self.run_cli("layout", "--guild", "Gamma")
        self.assertEqual(code, 0, out)
        layout = json.loads(out)
        self.assertEqual([c["name"] for c in layout["categories"]], ["info", "ops", "archive"])
        self.assertEqual([c["name"] for c in layout["categories"][1]["channels"]], ["alerts", "digest", "room"])
        path = self.home / "layout.json"
        path.write_text(json.dumps(layout))
        code, out, _ = self.run_cli("layout-apply", str(path))  # the guild comes from the file
        self.assertEqual(code, 0, out)
        self.assertIn("nothing to change", out)
        self.assertEqual(self.fake.mutations(), [])

        # Archive first and synced; rules moves into it; #random and the Ops channels are left out (kept).
        info, ops, archive = layout["categories"]
        welcome, rules = info.pop("channels")
        archive.update(sync_permissions=True, channels=[rules, welcome, *archive["channels"]])
        layout["categories"] = [archive, info, {"name": "ops"}]
        layout["top"] = []
        path.write_text(json.dumps(layout))
        code, out, _ = self.run_cli("layout-apply", str(path))
        self.assertEqual(code, 4, out)
        self.assertIn("refused: this would rearrange the channels of Gamma", out)
        self.assertIn("categories: archive > info > ops", out)
        self.assertIn("archive: #rules (from info, permissions synced), #welcome (from info, permissions synced), "
                      "#old, #older", out)
        self.assertIn("permissions of #welcome become archive's: no change", out)
        self.assertIn("permissions of #older become archive's: @everyone: nothing -> deny send_messages", out)
        self.assertIn("permissions of #rules become archive's: @everyone: nothing -> deny send_messages", out)
        self.assertIn("not in the file, kept after the listed ones: random, alerts, digest, room", out)
        self.assertEqual(self.fake.mutations(), [])
        code, out, _ = self.run_cli("--dry-run", "layout-apply", str(path))
        self.assertEqual(code, 0, out)
        self.assertIn("requests (4):", out)
        self.assertIn("move #rules into archive with its permissions synced", out)
        self.assertIn("set the place of", out)
        self.assertEqual(self.fake.mutations(), [])

        code, out, _ = self.run_cli("--yes", "--reason", "reorg", "layout-apply", str(path))
        self.assertEqual(code, 0, out)
        # Discord changes one parent per request: each move alone, then one request places everything.
        self.assertEqual(self.fake.mutations(), [("PATCH", f"/guilds/{GAMMA}/channels")] * 3
                         + [("PATCH", f"/channels/{ids['older']}")])
        body = self.bulk_body()
        self.assertEqual([body[ids[n]]["position"] for n in ("archive", "info", "ops")], [0, 1, 2])
        self.assertEqual(body[ids["rules"]], {"id": ids["rules"], "position": 0, "parent_id": ids["archive"],
                                              "lock_permissions": True})
        self.assertNotIn(ids["alerts"], body)  # Ops did not change
        self.assertTrue(all(c["headers"].get("X-Audit-Log-Reason") == "reorg" for c in self.fake.calls if c["method"] == "PATCH"))

        # A failure after the first request says what was already applied.
        self.fake.calls.clear()
        self.fake.routes[("PATCH", f"/channels/{ids['older']}")] = [(403, {}, {"message": "Missing Permissions", "code": 50013})]
        code, _, err = self.run_cli("--yes", "layout-apply", str(path))
        self.assertEqual(code, 1)
        self.assertIn("3 of 4 requests were already applied", err)

    def test_layout_apply_refuses_bad_files(self) -> None:
        ids = self.layout_guild()
        layout = json.loads(self.run_cli("layout", "--guild", "Gamma")[1])
        path = self.home / "bad.json"
        cases = [
            ({**layout, "guild": {"id": ALPHA}}, "--guild", "Gamma", "the layout is for server"),
            ({"categories": [{"id": ids["info"], "channels": [{"id": ids["rules"]}, {"id": ids["rules"]}]}]}, "listed twice"),
            ({"categories": [{"id": ids["rules"]}]}, "listed as a category"),
            ({"categories": [{"id": ids["info"], "channels": [{"id": OPS}]}]}, "is not a channel of Gamma"),
            ({"categories": [{"id": ids["info"], "channels": [{"type": "text"}]}]}, "needs an id or a name"),
            ({"top": "x", "categories": []}, "a layout is an object"),
        ]
        for case in cases:
            data, *flags, message = case
            with self.subTest(message=message):
                path.write_text(json.dumps(data))
                code, _, err = self.run_cli("layout-apply", str(path), *(flags or ["--guild", "Gamma"]))
                self.assertEqual(code, 2, err)
                self.assertIn(message, err)
        path.write_text("{not json")
        self.assertEqual(self.run_cli("layout-apply", str(path), "--guild", "Gamma")[0], 2)
        self.assertEqual(self.fake.mutations(), [])

    def test_json_output_is_machine_readable(self) -> None:
        code, out, _ = self.run_cli("guilds", "--json")
        self.assertEqual(code, 0)
        self.assertEqual([g["name"] for g in json.loads(out)], ["Alpha", "Beta", "Gamma"])
        self.assertTrue(re.search(r"Managed by loomatic", CLI.read_text()))
        self.assertTrue(CLI.stat().st_mode & 0o111, "the CLI must be executable")


class InstalledLayoutTests(unittest.TestCase):
    """The launcher finds the package next to it, in the repository layout and the installed one."""

    def test_the_launcher_finds_its_package_or_names_the_remedy(self) -> None:
        with tempfile.TemporaryDirectory() as raw:
            home = Path(raw)
            tool = home / ".local/bin/discord-bot"
            tool.parent.mkdir(parents=True)
            tool.write_bytes(CLI.read_bytes())
            run = lambda: subprocess.run([sys.executable, str(tool), "--version"], capture_output=True, text=True, timeout=30)  # noqa: E731
            missing = run()
            self.assertEqual(missing.returncode, 1)
            self.assertIn("sync the discord component", missing.stderr)
            package = home / ".local/lib/discord/discord_cli"
            shutil.copytree(ROOT / "tools/discord/lib/discord_cli", package, ignore=shutil.ignore_patterns("__pycache__"))
            found = run()
            self.assertEqual(found.returncode, 0, found.stderr)
            # The installed command names itself discord-bot (installer/tests/test_discord_bot_command.py until #228).
            self.assertTrue(found.stdout.startswith("discord-bot "), found.stdout)
            self.assertFalse((package / "__pycache__").exists())


class LoopbackServer(http.server.ThreadingHTTPServer):
    """127.0.0.1 only: /redirect answers 302 to /landed on the same server, anything else 200; requests are recorded."""

    def __init__(self) -> None:
        self.requests: list[tuple[str, str | None]] = []
        super().__init__(("127.0.0.1", 0), LoopbackHandler)

    def url(self, path: str) -> str:
        return f"http://127.0.0.1:{self.server_address[1]}{path}"


class LoopbackHandler(http.server.BaseHTTPRequestHandler):
    server: LoopbackServer

    def do_GET(self) -> None:
        self.server.requests.append((self.path, self.headers.get("Authorization")))
        if self.path == "/redirect":
            self.send_response(302)
            self.send_header("Location", self.server.url("/landed"))
            self.send_header("Content-Length", "0")
            self.end_headers()
            return
        body = b'{"ok": true}'
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, format: str, *args: Any) -> None:
        pass


class RealTransportTests(unittest.TestCase):
    """The real urllib transports against a loopback http.server; no external network."""

    def setUp(self) -> None:
        # No proxy, from the environment or the system settings, may see these requests.
        proxies = {key: "" for key in os.environ if key.lower().endswith("_proxy")}
        environment = patch.dict(os.environ, {**proxies, "no_proxy": "*", "NO_PROXY": "*"})
        environment.start()
        self.addCleanup(environment.stop)
        self.server = LoopbackServer()
        thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(thread.join, 5)
        self.addCleanup(self.server.server_close)
        self.addCleanup(self.server.shutdown)

    def test_api_request_does_not_follow_a_redirect(self) -> None:
        headers = {"Authorization": f"Bot {TOKEN}"}
        with self.assertRaises(transport_module.DiscordError) as raised:
            transport_module.urllib_transport("GET", self.server.url("/redirect"), headers, None)
        self.assertEqual(str(raised.exception), "Discord API redirected to 127.0.0.1; not followed")
        self.assertEqual(self.server.requests, [("/redirect", f"Bot {TOKEN}")], "no second request, so no token")
        status, response_headers, body = transport_module.urllib_transport("GET", self.server.url("/plain"), headers, None)
        self.assertEqual((status, response_headers["content-type"], json.loads(body)), (200, "application/json", {"ok": True}))

    def test_cdn_fetch_keeps_its_allowlisted_redirects(self) -> None:
        with self.assertRaisesRegex(transport_module.DiscordError, r"the CDN redirected to a host that is not allowed \(127\.0\.0\.1\)"):
            transport_module.urllib_fetch(self.server.url("/redirect"), {})
        self.assertEqual(self.server.requests, [("/redirect", None)])
        handler = transport_module._CdnRedirects()
        request = urllib.request.Request("https://cdn.discordapp.com/a/1/x.png", method="GET")
        followed = handler.redirect_request(request, io.BytesIO(), 302, "Found", {}, "https://media.discordapp.net/a/1/x.png")
        self.assertEqual(followed.full_url, "https://media.discordapp.net/a/1/x.png")


if __name__ == "__main__":
    unittest.main()
