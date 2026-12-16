"""Quota markers: a route whose provider said its quota is spent, so `lane start --role` skips it in the role's
route chain until the marker expires (every entry: routing.py, starting.routed_check).

A marker lives on the coordinator's machine, in state_dir()/.quota/ (a dot directory: never a lane directory,
never listed or removed by prune), one JSON file per route keyed by kind and model
(`pi/google-ai-ultra/gemini-4-neon`, or the kind alone for a route without a model; a Pi lane that
recorded no model sets none), and holds for every machine a lane starts on from this coordinator. Only `wait` and
`watch` write one, on this machine, when a lane fails and the very error that failed it is a quota error of its
harness (DETECTORS, `classify`), and `start`, when its harness comes up on one before any prompt (on_startup: the
start rolls back, and a role's walk goes on to the chain's next entry, #221). Two sources, never anything else:

- structured: Pi's own error message, which Rex receives as the program status `error` (OSC 7501
  `state=error`, engine.Look.failure), for a Pi lane on Rex;
- screen: the harness error line (config.ERROR_LINE) on one of the last ERROR_TAIL lines of its screen that made
  the lane FAILED (engine.harness_error), matched against that harness's own banner, which must start with its
  glyph (agy's `⚠`, Codex's `■`, Claude's `⎿`): the lane's prose and the indented lines of its tools' output carry
  none, so never a marker. A known limit: Claude Code shows a tool result's first line after the same `⎿`, so a
  tool whose first output line starts with Claude's banner text, on the last lines of a settled screen, would
  match.

`status` never writes one; `lane quota mark` sets one by hand (Herdr's Pi reports no structured error).

A detector's class says how long its marker holds: `window` (a usage window: 5 h unless LANE_QUOTA_HOURS says
otherwise), `monthly` (24 h: probed again daily, not every few hours), `credit` (a pay-per-use key out of credits:
held until `lane quota clear`, topping up being the owner's act), `throttle` (a per-minute or per-second limit
the harness retries: never a marker). A reset time the message gives ("Resets in 34h46m5s", "(resets in 12d
4h)", "Try again in ~42 min") wins over the class default, held exactly within MIN_S..MAX_S.
"""
from __future__ import annotations

import argparse
import contextlib
import hashlib
import json
import math
import os
import re
import shlex
import time
from dataclasses import dataclass
from datetime import datetime
from pathlib import Path

from mux_shared import lane_env_float, read_json, write_json

from . import ctx
from .config import ACCESS, ERROR_LINE, ROLES
from .errors import LaneError
from .routing import EXPLICIT_ROLES, load_table, table_path
from .state import start_record, state_dir

MIN_S = 300.0  # 5 min
MAX_S = 35 * 86_400.0  # 35 days: the longest real wall (a monthly allowance), a sanity cap on a parsed reset
WINDOW, MONTHLY, CREDIT, THROTTLE = "window", "monthly", "credit", "throttle"
STRUCTURED, SCREEN = "structured", "screen"
# A class's hold without a reset time in the message; None: until cleared. WINDOW's is LANE_QUOTA_HOURS when set.
CLASS_S: dict[str, float | None] = {WINDOW: 5 * 3_600.0, MONTHLY: 24 * 3_600.0, CREDIT: None}


@dataclass(frozen=True)
class Detector:
    """One harness's quota text: its kind, where it is read (STRUCTURED or SCREEN), its class and what it is."""
    kind: str
    source: str
    cls: str
    label: str
    pattern: re.Pattern[str]


def _row(kind: str, source: str, cls: str, label: str, pattern: str, flags: int = re.I) -> Detector:
    return Detector(kind, source, cls, label, re.compile(pattern, flags))


# Each harness's own quota texts, first match wins. How each text was verified is named beside it: agy's banner,
# OpenRouter's 402 and Pi's Google AI Ultra monthly allowance on a captured live sample, Pi's other texts from its
# installed source, Codex's and Claude's only from the strings in their installed binaries (no live screen of
# theirs was captured: the glyph before each is the one ERROR_LINE anchors that harness's errors to, not observed
# on these banners). Add a row for a new provider text, with its sample
# and how it was verified, in tools/mux/tests/lane/test_lane_quota.py.
DETECTORS: tuple[Detector, ...] = (
    # Pi 1.9.1's structured errors, from its installed source (pi-ai utils/retry.ts NON_RETRYABLE_PROVIDER_LIMIT_ERROR_PATTERN,
    # api/google-interactions-errors.ts, api/openai-codex-responses.ts), on Rex only.
    # Captured live: "Error: 429 You've reached your monthly Google AI Ultra allowance in third-party apps. ..."
    _row("pi", STRUCTURED, MONTHLY, "Google AI Ultra allowance",
         r"reached your monthly .*?(?:allowance|limit)|Monthly Google AI Ultra allowance reached"),
    _row("pi", STRUCTURED, WINDOW, "Google AI Ultra allowance", r"reached today's .*?(?:allowance|limit)"),
    _row("pi", STRUCTURED, WINDOW, "ChatGPT subscription usage limit",
         r"You have hit your ChatGPT usage limit|subscription_sharing_(?:workplace_individual_)?usage_limit_exceeded"),
    _row("pi", STRUCTURED, MONTHLY, "OpenCode usage limit", r"Monthly usage limit reached"),
    _row("pi", STRUCTURED, WINDOW, "OpenCode usage limit", r"GoUsageLimitError|FreeUsageLimitError"),
    _row("pi", STRUCTURED, WINDOW, "Z.ai plan usage limit (1308)", r'"code"\s*:\s*"?1308(?![0-9])', 0),
    # OpenRouter's 402, captured live: 'Error: 402: {"message":"This request requires more credits, or fewer max_tokens. ...',
    # and its "Insufficient credits" text.
    _row("pi", STRUCTURED, CREDIT, "out of credits (402)",
         r"requires more credits|insufficient credits|^(?:Error:?\s*)?402\b|\b402 Payment Required\b"),
    _row("pi", STRUCTURED, WINDOW, "insufficient_quota", r"insufficient_quota"),
    _row("pi", STRUCTURED, WINDOW, "quota exceeded", r"quota exceeded"),
    # Screen banners, on the error line that failed the lane (anchored to the harness's glyph, as ERROR_LINE).
    # agy, captured live: "⚠ Individual quota reached. Please upgrade your subscription to increase your limits. Resets in ..."
    _row("agy", SCREEN, WINDOW, "Antigravity individual quota", r"^⚠\ufe0f?\s*Individual quota reached\b"),
    # Claude Code 2.1.341's texts, from the strings in its binary only: "You've hit your limit", "You've hit your
    # usage limit", "Usage limit reached"; only after its glyph (⎿), never the lane's prose or the indented lines of
    # its tools' output (the known residual: a tool result's first line, shown after the same ⎿; module docstring).
    _row("claude", SCREEN, WINDOW, "Claude usage limit",
         r"^⎿\s*(?:You've hit your (?:usage )?limit|Usage limit reached)\b"),
    # Codex 0.177.1's, from the strings in its binary only (a typographic apostrophe): "You’ve hit your usage
    # limit. Upgrade to ...", on its error line (■).
    _row("codex", SCREEN, WINDOW, "Codex usage limit", r"^■\s*You[’']ve hit your usage limit\b"),
)
# A per-minute or per-second limit is a throttle that passes in seconds, never hours of fallback.
PER_MINUTE = re.compile(r"per.?(?:minute|second)|Per(?:Minute|Second)", re.I)
# "Resets in 5h 18m", "(resets in 12d 4h)", "resets in 45s", agy's compact "Resets in 34h46m5s" (a boundary only
# after the last unit); openai-codex's "Try again in ~42 min".
RESET = re.compile(r"\bresets? in ((?:\d+\s*[dhms]\s*)*\d+\s*[dhms])\b", re.I)
TRY_AGAIN = re.compile(r"\bTry again in ~?\s*(\d+)\s*min\b", re.I)
UNIT_S = {"d": 86_400, "h": 3_600, "m": 60, "s": 1}


@dataclass(frozen=True)
class Match:
    """What a failed lane's error is: its class, what it is, where it was read."""
    cls: str
    label: str
    source: str


def source_of(record: dict, detail: str) -> str | None:
    """Where a failed lane's detail comes from: SCREEN for a harness error line (engine.harness_error returns only
    lines ERROR_LINE matches), STRUCTURED for any other detail of a Pi lane on Rex (the multiplexer's reported
    error, OSC 7501), else None (nothing a marker may come from)."""
    if ERROR_LINE.match(detail):
        return SCREEN
    if record.get("kind") == "pi" and record.get("backend") == "rex":
        return STRUCTURED
    return None


def classify(kind: str, source: str, detail: str) -> Match | None:
    """The quota error this detail is for a lane of this kind read from this source (DETECTORS), else None; a
    per-minute or per-second one is THROTTLE (never a marker)."""
    found = next((row for row in DETECTORS if (row.kind, row.source) == (kind, source) and row.pattern.search(detail)),
                 None)
    if found is None:
        return None
    if PER_MINUTE.search(detail):
        return Match(THROTTLE, f"{found.label} (per-minute or per-second: a throttle)", source)
    return Match(found.cls, found.label, source)


def window_s() -> float:
    """The window class's hold: LANE_QUOTA_HOURS in seconds, clamped to MIN_S..MAX_S as any marker; default
    5 h, and a bad value (not a number, not positive) is the default."""
    default = CLASS_S[WINDOW]
    assert default is not None
    try:
        hours = lane_env_float("QUOTA_HOURS", default / 3_600)
    except ValueError:
        return default
    return min(max(hours * 3_600, MIN_S), MAX_S) if math.isfinite(hours) and hours > 0 else default


def default_s(cls: str = WINDOW) -> float | None:
    """A class's hold without a reset time; None: until cleared."""
    return window_s() if cls == WINDOW else CLASS_S[cls]


def quota_dir() -> Path:
    """The markers' directory; a forwarded command's scratch one (ctx.OVERLAY): its markers go back to the caller."""
    return (ctx.OVERLAY if ctx.OVERLAY is not None else state_dir()) / ".quota"


def route_key(kind: str, model: str | None) -> str:
    return f"{kind}/{model}" if model else kind


def split_key(key: str) -> tuple[str, str | None]:
    """A key's (kind, model); LaneError for a kind that is not a harness."""
    kind, _, model = key.partition("/")
    if kind not in ACCESS:
        raise LaneError(f"{key!r} is neither a role ({', '.join(ROLES)}) nor a route key <kind>[/<model>] "
                        f"(kinds: {', '.join(sorted(ACCESS))})")
    return kind, model or None


def marker_path(key: str) -> Path:
    """One flat file per key: the key made safe, plus a digest so two keys never share a file."""
    safe = re.sub(r"[^A-Za-z0-9_.-]", "_", key)[:80]
    return quota_dir() / f"{safe}-{hashlib.sha256(key.encode()).hexdigest()[:8]}.json"


def valid_until(data: dict) -> bool:
    """A marker's `until`: a time, or None (held until cleared)."""
    until = data.get("until", False)
    return until is None or (isinstance(until, (int, float)) and not isinstance(until, bool) and math.isfinite(until))


def expired(data: dict, now: float) -> bool:
    return data["until"] is not None and data["until"] <= now


def markers() -> list[dict]:
    """Every marker here, expired or not, by key (a file that is not a marker is skipped)."""
    rows = []
    with contextlib.suppress(OSError):
        for path in sorted(quota_dir().glob("*.json")):
            data = read_json(path)
            if data and isinstance(data.get("key"), str) and valid_until(data):
                rows.append({**data, "path": str(path)})
    return sorted(rows, key=lambda row: row["key"])


def active(kind: str, model: str | None, now: float | None = None) -> dict | None:
    """The unexpired marker of this route, else None (read only: an expired marker stays until cleared)."""
    data = read_json(marker_path(route_key(kind, model)))
    now = time.time() if now is None else now
    if data and data.get("key") == route_key(kind, model) and valid_until(data) and not expired(data, now):
        return data
    return None


def write_marker(kind: str, model: str | None, until: float | None, **fields: object) -> dict:
    """Set (or replace) the marker of this route, atomically, in a private directory; `until` None: held until
    cleared."""
    quota_dir().mkdir(mode=0o700, parents=True, exist_ok=True)
    os.chmod(quota_dir(), 0o700)  # one made earlier with a looser mode too
    key = route_key(kind, model)
    data = {"key": key, "kind": kind, "model": model, "until": None if until is None else round(until, 3),
            "set": round(time.time(), 3), **{name: value for name, value in fields.items() if value is not None}}
    write_json(marker_path(key), data)
    return data


def reset_s(detail: str) -> float | None:
    """The reset time the message gives, in seconds ("Resets in 5h 18m", "resets in 12d 4h", "34h46m5s", "45s",
    "Try again in ~42 min"), else None. A given 0 stays 0 (expiry clamps it to MIN_S): the reset is due, not
    unknown."""
    found = RESET.search(detail)
    if found:
        return float(sum(int(number) * UNIT_S[unit.lower()]
                         for number, unit in re.findall(r"(\d+)\s*([dhms])", found[1], re.I)))
    found = TRY_AGAIN.search(detail)
    return float(int(found[1]) * 60) if found else None


def expiry(detail: str, now: float, cls: str = WINDOW) -> tuple[float | None, str]:
    """(until, how): the parsed reset held exactly within MIN_S..MAX_S, else the class's default (None: until
    cleared)."""
    parsed = reset_s(detail)
    if parsed is None:
        held = default_s(cls)
        if held is None:
            return None, f"no reset time given: {cls}, held until cleared"
        return now + held, f"no reset time given: {cls} default {held / 3600:g} h"
    clamped = min(max(parsed, MIN_S), MAX_S)
    return now + clamped, ("reset time given" if clamped == parsed else
                           f"reset time given ({parsed / 3600:g} h), clamped to {clamped / 3600:g} h")


def until_text(until: float | None, now: float | None = None) -> str:
    """When a marker ends, for a line that reads "until <this>"."""
    if until is None:
        return "cleared"
    now = time.time() if now is None else now
    left = max(0, round((until - now) / 60))
    return f"{time.strftime('%Y-%m-%d %H:%M', time.localtime(until))} (in {left // 60}h {left % 60:02d}m)"


def chain_length(role: str) -> int | str:
    """How many routes the role's chain in the routing table holds (0: no [roles.<role>]); why not, when the table
    cannot be read here (missing, or refused by routing.read_table)."""
    try:
        chain = load_table(table_path()).get(role)
    except LaneError as error:
        return str(error)
    return len(chain or ())


def unrouted(role: str) -> bool:
    """An EXPLICIT_ROLES role with no route here: no routing table, or one without [roles.<role>] (its lanes start on
    explicit --kind, --model and --effort, routing.explicit_plan). False for a table that cannot be read."""
    if role not in EXPLICIT_ROLES:
        return False
    path = table_path()
    if not path.is_file():
        return True
    try:
        return role not in load_table(path)
    except LaneError:
        return False


def recovery(lane: str, record: dict) -> str:
    """The one command that restarts a failed lane on its role's chain after the route it ran on (`lane reroute`,
    rerouting.py), with what it does; nothing runs it automatically. When the lane ran on its chain's last entry (no
    further route; the record tells it when the table cannot be read here), its role declares one route only, has no
    route at all (a coordinator started on explicit flags) or lost its [roles.<role>] since the start, it says so
    instead; an unreadable table is named, with its error, before the command."""
    from .results import route_of
    tool = ctx.TOOL
    role = record.get("role")
    manual = ("Never restarted automatically: close it and start the work on another route yourself, or wait for "
              "the reset.")
    if not role:
        return f" {lane} was started without --role: no route chain applies to it. {manual}"
    if unrouted(str(role)):
        return (f" Role {role} has no route ([roles.{role}]) in {table_path()}: {lane} was started on explicit "
                f"--kind, --model and --effort, so no route chain applies to it. {manual}")
    length = chain_length(str(role))
    taken = route_of(record)
    index = taken["index"] if taken is not None and type(taken.get("index")) is int else 1
    if length == 0:  # [roles.<role>] removed since the lane started: a restart by --role would be refused
        return (f" Role {role} has no route ([roles.{role}]) in {table_path()} any more, so no chain can restart "
                f"{lane}: close it and start the work again on explicit --kind, --model and --effort, or once "
                f"[[roles.{role}.routes]] is back in the table; or wait for the reset. Never restarted automatically.")
    if length == 1:
        return (f" Role {role} declares one route in {table_path()} (no fallback in [[roles.{role}.routes]]). "
                f"{manual}")
    # Unreadable here: the record still tells whether the lane ran on its chain's last entry when it started.
    of = length if isinstance(length, int) else taken.get("of") if taken is not None else None
    if type(of) is int and index >= of:
        when = "" if isinstance(length, int) else " when it started (the routing table cannot be read here)"
        return (f" {lane} ran on route {index}/{of}, the last of role {role}'s chain{when}: there is no further "
                f"one. {manual}")
    unreadable = ("" if isinstance(length, int) else
                  f" The routing table cannot be read here, so a restart by --role would be refused until it is "
                  f"fixed ({length}); {ctx.TOOL} route {role} checks it.")
    start = [tool, "start", lane, "--role", str(role), "--cwd", str(record.get("cwd") or "<cwd>")]
    if record.get("branch"):  # the same branch's worktree, and the branch kept in the new record
        start += ["--wt-branch", str(record["branch"])]
    if machine := record.get("machine") or (record.get("machine_label") if record.get("coordinator_machine") else None):
        start += ["--machine", str(machine)]
    if record.get("brief") and record.get("brief_result"):
        send = f"resends its existing brief ({record['brief']}, result {record['brief_result']})"
    else:
        send = f"has no brief to resend (none from {tool} brief): send its prompt again yourself"
    return (f"{unreadable} Recovery, never automatic: {tool} reroute {lane} (it closes {lane}, runs "
            f"{shlex.join(start)} walking the chain from route {index + 1} on, and {send}).")


def on_startup(lane: str, kind: str, model: str | None, backend: str | None, detail: str,
               machine: str | None = None) -> str | None:
    """A start's harness came up on `detail` before any prompt (errors.StartupError): when that very error is a quota
    or credit error of its harness (source_of, classify; never a throttle), set its route's marker (source `start`)
    and return the skip a chain walk records ("startup quota error: ..."); None for any other error. A start forwarded
    here writes it to its scratch directory (quota_dir), so it goes back to the coordinator in the trailer."""
    source = source_of({"kind": kind, **({"backend": backend} if backend else {})}, detail)
    found = classify(kind, source, detail) if source else None
    if found is None or found.cls == THROTTLE:
        return None
    line = " ".join(detail.split())[:200]
    if kind == "pi" and not model:
        return f"startup quota error: {kind} reports {found.label} ({line}); no marker set: no --model recorded"
    now = time.time()
    until, how = expiry(detail, now, found.cls)
    key = route_key(kind, model)
    try:
        write_marker(kind, model, until, source="start", origin=found.source, cls=found.cls, lane=lane,
                     machine=machine, how=how, line=detail[:1000])
    except OSError as error:
        return (f"startup quota error: {key} reports {found.label} ({line}); its marker could not be written "
                f"({error}): set it with {ctx.TOOL} quota mark {key}")
    return (f"startup quota error: {key} reports {found.label} ({line}); marker set until {until_text(until, now)} "
            f"({how}; {ctx.TOOL} quota clear {key} lifts it)")


def on_failure(lane: str, detail: object, via: str) -> tuple[str, dict]:
    """A wait or watch on this machine told that `lane` failed with `detail`: when that very error is a quota
    error of its harness (source_of, classify), set the route's marker. (text added to the outcome, fields for
    its event)"""
    record = start_record(lane) or {}
    if not isinstance(detail, str):
        return "", {}
    source = source_of(record, detail)
    found = classify(str(record.get("kind")), source, detail) if source else None
    if found is None or found.cls == THROTTLE:
        return "", {}
    what = found.label
    kind, model = str(record.get("kind")), record.get("model")
    if kind == "pi" and not model:
        # No route key to mark: a Pi route always names its model (a model-less one matches no role's route and
        # `quota clear pi` is refused).
        return (f" QUOTA: {kind} reports {what}; no marker set: the lane recorded no --model, so no route of a "
                f"role names it ({ctx.TOOL} quota mark <role|key> sets one by hand)."
                + recovery(lane, record)), {"quota": {"key": None, "error": "no model recorded"}}
    now = time.time()
    until, how = expiry(detail, now, found.cls)
    key = route_key(kind, model)
    try:
        write_marker(kind, model, until, source=via, origin=found.source, cls=found.cls, lane=lane,
                     machine=record.get("machine"), how=how, line=detail[:1000])
    except OSError as error:
        return (f" QUOTA: {key} reports {what}, but its marker could not be written ({error}): set it with "
                f"{ctx.TOOL} quota mark {key}." + recovery(lane, record)), {"quota": {"key": key, "error": str(error)}}
    then = "until it is cleared" if until is None else "until then"
    return (f" QUOTA: {key} reports {what}; marker set until {until_text(until, now)} ({how}, from its "
            f"{found.source} error): a {ctx.TOOL} start --role skips that route in its role's chain {then} "
            f"({ctx.TOOL} quota clear {key} lifts it)." + recovery(lane, record)), \
        {"quota": {"key": key, "until": None if until is None else round(until, 3), "how": how, "class": found.cls,
                   "origin": found.source}}


def target_key(target: str) -> tuple[str, str | None]:
    """`quota mark|clear <role|key>`: a role's primary route (entry 1 of its chain), else a route key."""
    if target in ROLES:
        path = table_path()
        chain = load_table(path).get(target)
        if not chain:
            raise LaneError(f"{path} has no [roles.{target}]")
        return chain[0].kind, chain[0].model
    kind, model = split_key(target)
    if kind == "pi" and not model:
        raise LaneError("a pi key names its model: pi/<provider>/<model>")
    return kind, model


def until_arg(text: str, now: float) -> float:
    """`--until <ISO time>`: that time (a time without an offset is local), MIN_S..MAX_S from now."""
    try:
        moment = datetime.fromisoformat(text)
    except ValueError:
        raise LaneError(f"--until {text!r} is no ISO time (2026-12-18T09:30, with an optional +01:00)") from None
    until = moment.timestamp()  # a naive time is local
    if not MIN_S <= round(until - now) <= MAX_S:
        raise LaneError(f"--until must be between {MIN_S / 60:g} min and {MAX_S / 86_400:g} days from now")
    return until


def mark_until(args: argparse.Namespace, now: float) -> tuple[float | None, str]:
    """`quota mark`'s (until, how): --hours, --until, --until-cleared (one at most), else the window default."""
    given = [flag for flag, value in (("--hours", args.hours), ("--until", args.until),
                                      ("--until-cleared", args.until_cleared or None)) if value is not None]
    if len(given) > 1:
        raise LaneError(f"quota mark takes one of --hours, --until and --until-cleared, not {' and '.join(given)}")
    if args.until_cleared:
        return None, "until cleared, by hand"
    if args.until is not None:
        until = until_arg(args.until, now)
        return until, f"until {time.strftime('%Y-%m-%d %H:%M', time.localtime(until))}, by hand"
    hours = window_s() / 3600 if args.hours is None else args.hours
    # To the second: the printed lower bound, 0.08333 h, is itself accepted.
    if not math.isfinite(hours) or not MIN_S <= round(hours * 3600) <= MAX_S:
        raise LaneError(f"--hours must be between {MIN_S / 3600:.4g} ({MIN_S / 60:g} min) and {MAX_S / 3600:g} "
                        f"({MAX_S / 86_400:g} days)")
    return now + hours * 3600, f"{hours:g} h by hand"


def quota_main(args: argparse.Namespace) -> int:
    """`lane quota [list|mark|clear]`: list the markers (read-only), set one by hand, or clear them."""
    action = args.action or "list"
    timed = [flag for flag, value in (("--hours", args.hours), ("--until", args.until),
                                      ("--until-cleared", args.until_cleared or None)) if value is not None]
    if action == "list":
        if args.target or timed:
            raise LaneError("quota list takes no key and no --hours, --until or --until-cleared")
        rows = markers()
        now = time.time()
        if args.json:
            print(json.dumps([{**row, "expired": expired(row, now)} for row in rows], indent=2))
            return 0
        if not rows:
            print(f"no quota markers ({quota_dir()})")
        for row in rows:
            state = "expired" if expired(row, now) else f"until {until_text(row['until'], now)}"
            origin = f"{row.get('source') or '?'}" + (f" on lane {row['lane']}" if row.get("lane") else "") \
                + (f" ({row['machine']})" if row.get("machine") else "") \
                + (f", from its {row['origin']} error" if row.get("origin") else "") \
                + (f" ({row['cls']})" if row.get("cls") else "")
            print(f"{row['key']}  {state}  set by {origin}" + (f": {row['how']}" if row.get("how") else ""))
            if row.get("line") or row.get("error"):  # error: a marker written before the line was kept whole
                print(f"  line: {row.get('line') or row.get('error')}")
        return 0
    if action == "mark":
        if not args.target:
            raise LaneError("quota mark needs a role or a route key")
        kind, model = target_key(args.target)
        now = time.time()
        until, how = mark_until(args, now)
        data = write_marker(kind, model, until, source="mark", how=how)
        then = "until it is cleared" if data["until"] is None else "until then"
        print(f"{data['key']}: marked out of quota until {until_text(data['until'], now)}: {ctx.TOOL} start --role "
              f"skips that route in its role's chain {then} ({ctx.TOOL} quota clear {data['key']})")
        return 0
    if timed:
        raise LaneError("quota clear takes no --hours, --until or --until-cleared")
    if args.target:
        key = route_key(*target_key(args.target))
        try:
            marker_path(key).unlink()
        except FileNotFoundError:
            raise LaneError(f"no quota marker for {key} ({ctx.TOOL} quota lists them)") from None
        print(f"{key}: quota marker cleared")
        return 0
    rows = markers()
    for row in rows:
        with contextlib.suppress(OSError):
            os.unlink(row["path"])
    print(f"cleared {len(rows)} quota marker(s)" if rows else "no quota markers to clear")
    return 0
