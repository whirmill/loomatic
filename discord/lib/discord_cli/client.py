"""The REST client: rate limits, retries and name lookups."""
from __future__ import annotations

import json
import re
import urllib.request
from collections.abc import Callable
from dataclasses import dataclass
from typing import Any

from .config import (
    API, MAX_RATE_LIMIT_RETRIES, MAX_RATE_LIMIT_WAIT_S, MAX_SERVER_RETRIES, MESSAGE_CHANNEL_TYPES,
    SNOWFLAKE, USER_AGENT,
)
from .errors import DiscordError, UsageError
from .format import bare_name, user_label
from .transport import Transport, Upload, multipart_body


def route_key(method: str, path: str) -> str:
    """Rate-limit route: ids are generic except the major parameter after channels/guilds/webhooks."""
    parts = path.split("?")[0].strip("/").split("/")
    out = [part if not part.isdigit() or (i and parts[i - 1] in ("channels", "guilds", "webhooks")) else ":id"
           for i, part in enumerate(parts)]
    return f"{method} /{'/'.join(out)}"


@dataclass
class Plan:
    """A change: what it does, and the request that does it."""
    description: str
    method: str
    path: str
    body: Any = None
    destructive: bool = False
    reason: str | None = None
    thread_hint: str | None = None  # the permission a 403 most likely means
    files: list[Upload] | None = None  # attachments: the body goes as payload_json of a multipart request

    def as_dict(self) -> dict[str, Any]:
        return {"description": self.description, "method": self.method, "path": self.path,
                "body": self.body, "destructive": self.destructive, "reason": self.reason} | (
            {"attachments": [f.describe() for f in self.files]} if self.files else {})


class Client:
    def __init__(self, token: str, transport: Transport, sleep: Callable[[float], None],
                 clock: Callable[[], float]) -> None:
        self._token = token
        self.transport = transport
        self.sleep = sleep
        self.clock = clock
        self.route_bucket: dict[str, str] = {}
        self.blocked_until: dict[str, float] = {}
        self._guilds: list[dict[str, Any]] | None = None
        self._channels: dict[str, list[dict[str, Any]]] = {}
        self._me: dict[str, Any] | None = None
        self.on_note: Callable[[str], None] = lambda text: None  # stderr notes (main sets it)

    def request(self, method: str, path: str, *, query: dict[str, Any] | None = None, body: Any = None,
                reason: str | None = None, files: list[Upload] | None = None) -> Any:
        url = API + path
        if query:
            url += "?" + urllib.parse.urlencode({k: v for k, v in query.items() if v is not None})
        headers = {"Authorization": f"Bot {self._token}", "User-Agent": USER_AGENT}
        data = None
        if files:
            headers["Content-Type"], data = multipart_body(body or {}, files)
        elif body is not None:
            data = json.dumps(body).encode()
            headers["Content-Type"] = "application/json"
        if reason:
            headers["X-Audit-Log-Reason"] = urllib.parse.quote(reason[:512], safe=" ")
        route = route_key(method, path)
        limited = server = 0
        while True:
            bucket = self.route_bucket.get(route)
            if bucket and self.blocked_until.get(bucket, 0) > self.clock():
                self.sleep(self.blocked_until[bucket] - self.clock())
            status, response_headers, raw = self.transport(method, url, headers, data)
            self._record_bucket(route, response_headers)
            if status == 429:
                limited += 1
                retry = self._retry_after(response_headers, raw)
                if limited > MAX_RATE_LIMIT_RETRIES:
                    raise DiscordError(f"rate limited on {route} after {MAX_RATE_LIMIT_RETRIES} retries")
                if retry > MAX_RATE_LIMIT_WAIT_S:
                    raise DiscordError(f"rate limited on {route} for {retry:.0f} s (over {MAX_RATE_LIMIT_WAIT_S:.0f} s); try later")
                self.sleep(retry)
                continue
            if status >= 500 and server < MAX_SERVER_RETRIES:
                server += 1
                self.sleep(min(2.0 ** server, 8.0))
                continue
            if status >= 400:
                raise DiscordError(self._error_text(status, raw))
            if not raw:
                return None
            try:
                return json.loads(raw)
            except ValueError:
                raise DiscordError(f"HTTP {status}: response is not JSON") from None

    def _record_bucket(self, route: str, headers: dict[str, str]) -> None:
        bucket = headers.get("x-ratelimit-bucket")
        if not bucket:
            return
        self.route_bucket[route] = bucket
        if headers.get("x-ratelimit-remaining") == "0":
            try:
                reset_after = float(headers.get("x-ratelimit-reset-after", "0"))
            except ValueError:
                reset_after = 1.0
            self.blocked_until[bucket] = self.clock() + min(reset_after, MAX_RATE_LIMIT_WAIT_S)

    @staticmethod
    def _retry_after(headers: dict[str, str], raw: bytes) -> float:
        try:
            return float(json.loads(raw).get("retry_after"))
        except (ValueError, TypeError, AttributeError):
            pass
        try:
            return float(headers.get("retry-after", "1"))
        except ValueError:
            return 1.0

    @staticmethod
    def _error_text(status: int, raw: bytes) -> str:
        try:
            payload = json.loads(raw)
            detail = f"{payload.get('message', '')} (code {payload.get('code', '?')})"
            errors = payload.get("errors")
            if errors:
                detail += f": {json.dumps(errors)[:300]}"
        except (ValueError, AttributeError):
            payload, detail = None, raw[:200].decode(errors="replace")
        if status == 413 or (isinstance(payload, dict) and payload.get("code") == 40005):
            return (f"HTTP {status}: an attachment is over Discord's upload limit for this server (per file: "
                    "20 MiB without boosts, 50 MiB at boost tier 2, 100 MiB at tier 3); send smaller files")
        hint = {401: " (token invalid or revoked)", 403: " (the bot lacks a permission or a privileged intent)"}.get(status, "")
        return f"HTTP {status} {detail}{hint}"

    # Lookups ----------------------------------------------------------------
    def me(self) -> dict[str, Any]:
        if self._me is None:
            self._me = self.request("GET", "/users/@me")
        return self._me

    def guilds(self) -> list[dict[str, Any]]:
        if self._guilds is None:
            self._guilds = self.request("GET", "/users/@me/guilds")
        return self._guilds

    def channels(self, guild_id: str) -> list[dict[str, Any]]:
        if guild_id not in self._channels:
            self._channels[guild_id] = self.request("GET", f"/guilds/{guild_id}/channels")
        return self._channels[guild_id]

    def guild(self, ref: str) -> dict[str, Any]:
        ref = ref.strip()
        guilds = self.guilds()
        matches = [g for g in guilds if g["id"] == ref] or [g for g in guilds if g["name"].casefold() == ref.casefold()]
        if not matches:
            raise UsageError(f"no server {ref!r}; the bot is in: {', '.join(g['name'] for g in guilds) or 'none'}")
        if len(matches) > 1:
            raise UsageError(f"server name {ref!r} matches {len(matches)} servers; use its id: "
                             + ", ".join(f"{g['name']} ({g['id']})" for g in matches))
        return matches[0]

    def scoped_guild(self, ref: str | None) -> dict[str, Any]:
        """--guild, or the only server; with several servers the caller must name one."""
        if ref:
            return self.guild(ref)
        guilds = self.guilds()
        if len(guilds) == 1:
            return guilds[0]
        raise UsageError(f"the bot is in {len(guilds)} servers; pass --guild <name|id> ("
                         + ", ".join(g["name"] for g in guilds) + ")")

    def channel(self, ref: str, guild_ref: str | None, types: frozenset[int] | set[int] = MESSAGE_CHANNEL_TYPES,
                threads: bool = True) -> dict[str, Any]:
        """#name or id (or <#id>); a name matching channels in several servers needs --guild. Never guesses.

        Names match channels of `types` (default: those messages live in) and, with `threads`, active threads.
        """
        ref = ref.strip()
        mention = re.fullmatch(r"<#(\d+)>", ref)
        if mention:
            ref = mention.group(1)
        if SNOWFLAKE.fullmatch(ref):
            return self.request("GET", f"/channels/{ref}")
        name = ref.removeprefix("#").casefold()
        guilds = [self.guild(guild_ref)] if guild_ref else self.guilds()

        def find(kind: str, same: Callable[[str], bool]) -> list[dict[str, Any]]:
            found = []
            for guild in guilds:
                if kind == "thread" and not threads:
                    continue
                items = ([c for c in self.channels(guild["id"]) if c.get("type") in types]
                         if kind == "channel" else self.active_threads(guild["id"]))
                found += [{**c, "_guild_name": guild["name"]} for c in items if same(c.get("name") or "")]
            return found

        def listing(matches: list[dict[str, Any]]) -> str:
            return ", ".join(f"#{c['name']} in {c['_guild_name']} ({c['id']})" for c in matches)

        # 1. an exact (case-insensitive) channel name; 2. an active thread's exact name.
        matches = find("channel", lambda n: n.casefold() == name)
        if len(matches) > 1:
            raise UsageError(f"#{name} matches {len(matches)} channels; pass --guild <name|id>: {listing(matches)}")
        if not matches:
            matches = find("thread", lambda n: n.casefold() == name)
            if len(matches) > 1:
                raise UsageError(f"#{name} matches {len(matches)} threads; use the thread id: {listing(matches)}")
        # 3. names compared without leading emoji or symbols (#general -> #💬general): only a single match.
        if not matches and bare_name(name):
            matches = (find("channel", lambda n: bare_name(n) == bare_name(name))
                       + find("thread", lambda n: bare_name(n) == bare_name(name)))
            if len(matches) > 1:
                raise UsageError(f"#{name} matches {len(matches)} names once emoji and symbols are ignored; "
                                 f"use the id or the exact name: {listing(matches)}")
            if matches:
                self.on_note(f"resolved #{name} to #{matches[0]['name']} ({matches[0]['id']}) in {matches[0]['_guild_name']}")
        if not matches:
            where = f"server {guilds[0]['name']}" if guild_ref else f"{len(guilds)} servers"
            similar = [f"#{c['name']} in {g['name']} ({c['id']})" for g in guilds for c in self.channels(g["id"])
                       if c.get("type") in types and bare_name(name)
                       and bare_name(name) in bare_name(c.get("name") or "")]
            raise UsageError(f"no channel #{name} in {where}"
                             + (f"; similar: {', '.join(similar[:8])}" if similar else ""))
        return matches[0]

    def active_threads(self, guild_id: str) -> list[dict[str, Any]]:
        key = f"threads:{guild_id}"
        if key not in self._channels:
            self._channels[key] = (self.request("GET", f"/guilds/{guild_id}/threads/active") or {}).get("threads", [])
        return self._channels[key]

    def member(self, guild_id: str, ref: str) -> dict[str, Any]:
        """id, <@id> or a username / display name / nickname (exact, case-insensitive; never guesses)."""
        ref = ref.strip()
        mention = re.fullmatch(r"<@!?(\d+)>", ref)
        if mention:
            ref = mention.group(1)
        if SNOWFLAKE.fullmatch(ref):
            return self.request("GET", f"/guilds/{guild_id}/members/{ref}")
        wanted = ref.removeprefix("@").casefold()
        found = self.request("GET", f"/guilds/{guild_id}/members/search", query={"query": wanted, "limit": 25})
        matches = [m for m in found if wanted in {(m.get("nick") or "").casefold(),
                                                   (m["user"].get("username") or "").casefold(),
                                                   (m["user"].get("global_name") or "").casefold()}]
        if not matches:
            raise UsageError(f"no member {ref!r}")
        if len(matches) > 1:
            raise UsageError(f"{ref!r} matches {len(matches)} members; use the id: "
                             + ", ".join(f"{user_label(m['user'])} ({m['user']['id']})" for m in matches))
        return matches[0]

    def role(self, guild_id: str, ref: str) -> dict[str, Any]:
        ref = ref.strip()
        mention = re.fullmatch(r"<@&(\d+)>", ref)
        if mention:
            ref = mention.group(1)
        roles = self.request("GET", f"/guilds/{guild_id}/roles")
        matches = [r for r in roles if r["id"] == ref] or [r for r in roles if r["name"].casefold() == ref.removeprefix("@").casefold()]
        if not matches:
            raise UsageError(f"no role {ref!r}")
        if len(matches) > 1:
            raise UsageError(f"role {ref!r} matches {len(matches)} roles; use the id: "
                             + ", ".join(f"{r['name']} ({r['id']})" for r in matches))
        return matches[0]
