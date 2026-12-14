"""Quota markers: a route whose provider said its quota is spent, so `lane start --role` takes the role's
declared fallback until the marker expires.

A marker lives on the coordinator's machine, in state_dir()/.quota/ (a dot directory: never a lane directory,
never listed by inventory or removed by prune), one JSON file per route keyed by kind and model
(`pi/google-ai-ultra/gemini-4-neon`, or the kind alone for a route without a model; a Pi lane that
recorded no model sets none), and holds for every machine a lane starts on from this coordinator. Only `wait` and `watch` write one, on this machine, when a
lane fails and its harness's structured error is a quota error: Pi's own error message, which Rex receives
as the program status `error` (OSC 7501 `state=error`, engine.Look.failure). A lane's pane text never sets a
marker (a harness error line on its screen matches config.ERROR_LINE; that detail is never read as quota),
and `status` never writes one. Herdr has no such structured message: `lane quota mark` sets one by hand.

The patterns are QUOTA_ERRORS, Pi 1.9.1's own non-retryable usage-limit classification (pi-ai
utils/retry.ts NON_RETRYABLE_PROVIDER_LIMIT_ERROR_PATTERN, api/google-interactions-errors.ts and the
openai-codex usage-limit text of api/openai-codex-responses.ts), without
its pay-per-use billing words: a per-minute 429 that Pi retries is never a marker. A marker expires at the
reset time the message gives ("Resets in 5h 18m", "(resets in 12d 4h)", "Try again in ~42 min"), clamped to
MIN_S..MAX_S, else after LANE_QUOTA_HOURS (default 2) hours, clamped the same way.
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
from pathlib import Path

from mux_shared import lane_env_float, read_json, write_json

from . import ctx
from .assignment import kickoff
from .config import ACCESS, ERROR_LINE, ROLES
from .errors import LaneError
from .routing import EXPLICIT_ROLES, load_table, table_path
from .state import start_record, state_dir

MIN_S = 300.0  # 5 min
MAX_S = 86_400.0  # 24 h
# The provider's quota errors, as Pi reports them: (what it is, its pattern). Add a row for a new provider text.
QUOTA_ERRORS: tuple[tuple[str, re.Pattern[str]], ...] = (
    ("Google AI Ultra allowance", re.compile(r"reached (?:your monthly|today's) .*?(?:allowance|limit)", re.I)),
    ("Google AI Ultra allowance", re.compile(r"Monthly Google AI Ultra allowance reached", re.I)),
    # openai-codex (pi-ai api/openai-codex-responses.ts parseErrorResponse): the friendly text Pi throws.
    ("ChatGPT subscription usage limit", re.compile(r"You have hit your ChatGPT usage limit", re.I)),
    ("ChatGPT subscription usage limit",
     re.compile(r"subscription_sharing_(?:workplace_individual_)?usage_limit_exceeded", re.I)),
    ("OpenCode usage limit", re.compile(r"GoUsageLimitError|FreeUsageLimitError|Monthly usage limit reached", re.I)),
    ("Z.ai plan usage limit (1308)", re.compile(r'"code"\s*:\s*"?1308(?![0-9])')),
    ("insufficient_quota", re.compile(r"insufficient_quota", re.I)),
    ("quota exceeded", re.compile(r"quota exceeded", re.I)),
)
# A per-minute or per-second limit is a throttle that passes in seconds, never hours of fallback.
PER_MINUTE = re.compile(r"per.?(?:minute|second)|Per(?:Minute|Second)", re.I)
# "Resets in 5h 18m", "(resets in 12d 4h)", "resets in 45s"; openai-codex's "Try again in ~42 min".
RESET = re.compile(r"\bresets? in ((?:\d+\s*[dhms]\b\s*)+)", re.I)
TRY_AGAIN = re.compile(r"\bTry again in ~?\s*(\d+)\s*min\b", re.I)
UNIT_S = {"d": 86_400, "h": 3_600, "m": 60, "s": 1}


def default_s() -> float:
    """LANE_QUOTA_HOURS in seconds, clamped to MIN_S..MAX_S as any marker; default
    2 h, and a bad value (not a number, not positive) is the default."""
    try:
        hours = lane_env_float("QUOTA_HOURS", 2)
    except ValueError:
        hours = 2
    return min(max(hours * 3_600, MIN_S), MAX_S) if math.isfinite(hours) and hours > 0 else 7_200


def quota_dir() -> Path:
    return state_dir() / ".quota"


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


def markers() -> list[dict]:
    """Every marker here, expired or not, by key (a file that is not a marker is skipped)."""
    rows = []
    with contextlib.suppress(OSError):
        for path in sorted(quota_dir().glob("*.json")):
            data = read_json(path)
            if data and isinstance(data.get("key"), str) and isinstance(data.get("until"), (int, float)):
                rows.append({**data, "path": str(path)})
    return sorted(rows, key=lambda row: row["key"])


def active(kind: str, model: str | None, now: float | None = None) -> dict | None:
    """The unexpired marker of this route, else None (read only: an expired marker stays until cleared)."""
    data = read_json(marker_path(route_key(kind, model)))
    now = time.time() if now is None else now
    if data and data.get("key") == route_key(kind, model) and isinstance(data.get("until"), (int, float)) \
            and data["until"] > now:
        return data
    return None


def write_marker(kind: str, model: str | None, until: float, **fields: object) -> dict:
    """Set (or replace) the marker of this route, atomically, in a private directory."""
    quota_dir().mkdir(mode=0o700, parents=True, exist_ok=True)
    os.chmod(quota_dir(), 0o700)  # one made earlier with a looser mode too
    key = route_key(kind, model)
    data = {"key": key, "kind": kind, "model": model, "until": round(until, 3), "set": round(time.time(), 3),
            **{name: value for name, value in fields.items() if value is not None}}
    write_json(marker_path(key), data)
    return data


def quota_error(detail: str) -> str | None:
    """What quota error this message is (QUOTA_ERRORS), or None; never a per-minute limit."""
    if PER_MINUTE.search(detail):
        return None
    return next((name for name, pattern in QUOTA_ERRORS if pattern.search(detail)), None)


def reset_s(detail: str) -> float | None:
    """The reset time the message gives, in seconds ("Resets in 5h 18m", "resets in 12d 4h", "45s", "Try again
    in ~42 min"), else None. A given 0 stays 0 (expiry clamps it to MIN_S): the reset is due, not unknown."""
    found = RESET.search(detail)
    if found:
        return float(sum(int(number) * UNIT_S[unit.lower()]
                         for number, unit in re.findall(r"(\d+)\s*([dhms])", found[1], re.I)))
    found = TRY_AGAIN.search(detail)
    return float(int(found[1]) * 60) if found else None


def expiry(detail: str, now: float) -> tuple[float, str]:
    """(until, how): the parsed reset clamped to MIN_S..MAX_S, else the default."""
    parsed = reset_s(detail)
    if parsed is None:
        return now + default_s(), f"no reset time given: {default_s() / 3600:g} h default"
    clamped = min(max(parsed, MIN_S), MAX_S)
    return now + clamped, ("reset time given" if clamped == parsed else
                           f"reset time given ({parsed / 3600:g} h), clamped to {clamped / 3600:g} h")


def structured(record: dict, detail: str) -> bool:
    """Whether a failed lane's detail is its harness's structured error, not a line of its screen: a Pi lane on
    Rex (OSC 7501 `error`), and a detail that is no screen error line (engine.harness_error returns only lines
    ERROR_LINE matches, so any other detail is the multiplexer's reported failure)."""
    return record.get("kind") == "pi" and record.get("backend") == "rex" and not ERROR_LINE.match(detail)


def until_text(until: float, now: float | None = None) -> str:
    now = time.time() if now is None else now
    left = max(0, round((until - now) / 60))
    return f"{time.strftime('%Y-%m-%d %H:%M', time.localtime(until))} (in {left // 60}h {left % 60:02d}m)"


def declared_fallback(role: str, record: dict | None = None) -> bool | None:
    """Whether the routing table declares [roles.<role>.fallback] that applies (a candidate role: for the candidate
    the lane's record ran on, and not when that fallback is of the recorded implementer's vendor without the
    owner's approval, as routing.pick_candidate drops it); None when it cannot be read here."""
    try:
        route = load_table(table_path()).get(role)
    except LaneError:
        return None
    if isinstance(route, tuple):
        record = record or {}
        route = next((item for item in route if (item.kind, item.model) == (record.get("kind"), record.get("model"))),
                     None)
        vendors = record.get("vendors")
        if (route is not None and route.fallback is not None and isinstance(vendors, dict)
                and route.fallback.vendor() == vendors.get("implementer") and not vendors.get("same_vendor_approved")):
            return False
    return route is not None and route.fallback is not None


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
    """The exact steps that move a failed lane to its role's fallback; nothing runs them automatically. When
    it already ran on that fallback (there is no second one), its role declares none or has no route at all (a
    coordinator started on explicit flags), it says so instead."""
    tool = ctx.TOOL
    role = record.get("role")
    manual = ("Never restarted automatically: close it and start the work on another route yourself, or wait for "
              "the reset.")
    if not role:
        return f" {lane} was started without --role: no declared fallback applies to it. {manual}"
    if isinstance(record.get("fallback"), dict):
        return f" {lane} already ran on role {role}'s declared fallback: there is no second one. {manual}"
    if unrouted(str(role)):
        return (f" Role {role} has no route ([roles.{role}]) in {table_path()}: {lane} was started on explicit "
                f"--kind, --model and --effort, so no declared fallback applies to it. {manual}")
    if declared_fallback(str(role), record) is False:
        usable = (" usable here (a candidate's fallback of the implementer's vendor needs the owner's approval)"
                  if isinstance(record.get("vendors"), dict) else "")
        return f" Role {role} declares no [roles.{role}.fallback] in {table_path()}{usable}. {manual}"
    start = [tool, "start", lane, "--role", str(role), "--fallback", "--cwd", str(record.get("cwd") or "<cwd>")]
    if record.get("branch"):  # the same branch's worktree, and the branch kept in the new record
        start += ["--wt-branch", str(record["branch"])]
    vendors = record.get("vendors")
    if isinstance(vendors, dict) and vendors.get("implementer"):  # a candidate role: the same vendor decision
        start += ["--implementer-vendor", str(vendors["implementer"])]
        start += ["--same-vendor-approved"] if vendors.get("same_vendor_approved") else []
    if record.get("machine"):
        start += ["--machine", str(record["machine"])]
    if record.get("allow"):
        start += ["--allow", ",".join(record["allow"])]
    if record.get("brief") and record.get("brief_result"):
        send = (shlex.join([tool, "send", lane, "--until-file", str(record["brief_result"]), kickoff(record)])
                + " (its existing brief, resent as is)")
    else:
        send = f"{tool} send {lane} <its prompt again> (it had no brief from {tool} brief)"
    return f" Recovery, never automatic: 1. {tool} close {lane}; 2. {shlex.join(start)}; 3. {send}."


def on_failure(lane: str, detail: object, via: str) -> tuple[str, dict]:
    """A wait or watch on this machine told that `lane` failed with `detail`: when that is its harness's
    structured quota error, set the route's marker. (text added to the outcome, fields for its event)"""
    record = start_record(lane) or {}
    if not isinstance(detail, str) or not structured(record, detail):
        return "", {}
    what = quota_error(detail)
    if what is None:
        return "", {}
    kind, model = str(record.get("kind")), record.get("model")
    if kind == "pi" and not model:
        # No route key to mark: a Pi route always names its model (a model-less one matches no role's route and
        # `quota clear pi` is refused).
        return (f" QUOTA: {kind} reports {what}; no marker set: the lane recorded no --model, so no route of a "
                f"role names it ({ctx.TOOL} quota mark <role|key> sets one by hand)."
                + recovery(lane, record)), {"quota": {"key": None, "error": "no model recorded"}}
    now = time.time()
    until, how = expiry(detail, now)
    key = route_key(kind, model)
    try:
        write_marker(kind, model, until, source=via, lane=lane, machine=record.get("machine"), how=how,
                     error=" ".join(detail.split())[:300])
    except OSError as error:
        return (f" QUOTA: {key} reports {what}, but its marker could not be written ({error}): set it with "
                f"{ctx.TOOL} quota mark {key}." + recovery(lane, record)), {"quota": {"key": key, "error": str(error)}}
    return (f" QUOTA: {key} reports {what}; marker set until {until_text(until, now)} ({how}): a {ctx.TOOL} start "
            f"--role whose primary is that route takes its declared fallback until then ({ctx.TOOL} quota clear "
            f"{key} lifts it)." + recovery(lane, record)), {"quota": {"key": key, "until": round(until, 3), "how": how}}


def target_key(target: str) -> tuple[str, str | None]:
    """`quota mark|clear <role|key>`: a role's primary route (its routing table), else a route key."""
    if target in ROLES:
        path = table_path()
        route = load_table(path).get(target)
        if route is None:
            raise LaneError(f"{path} has no [roles.{target}]")
        if isinstance(route, tuple):
            raise LaneError(f"role {target} lists candidates in {path}, not one route: name the route key "
                            "<kind>[/<model>] of the candidate instead")
        return route.kind, route.model
    kind, model = split_key(target)
    if kind == "pi" and not model:
        raise LaneError("a pi key names its model: pi/<provider>/<model>")
    return kind, model


def quota_main(args: argparse.Namespace) -> int:
    """`lane quota [list|mark|clear]`: list the markers (read-only), set one by hand, or clear them."""
    action = args.action or "list"
    if action == "list":
        if args.target or args.hours is not None:
            raise LaneError("quota list takes no key and no --hours")
        rows = markers()
        now = time.time()
        if args.json:
            print(json.dumps([{**row, "expired": row["until"] <= now} for row in rows], indent=2))
            return 0
        if not rows:
            print(f"no quota markers ({quota_dir()})")
        for row in rows:
            state = "expired" if row["until"] <= now else f"until {until_text(row['until'], now)}"
            origin = f"{row.get('source') or '?'}" + (f" on lane {row['lane']}" if row.get("lane") else "") \
                + (f" ({row['machine']})" if row.get("machine") else "")
            print(f"{row['key']}  {state}  set by {origin}" + (f": {row['how']}" if row.get("how") else ""))
            if row.get("error"):
                print(f"  error: {row['error']}")
        return 0
    from .api import refuse_in_lane
    # A marker is a fact about a shared account: a coordinator lane may set one; clearing them is a root's.
    refuse_in_lane(f"quota {action}", coordinator_ok=action == "mark")
    if action == "mark":
        if not args.target:
            raise LaneError("quota mark needs a role or a route key")
        kind, model = target_key(args.target)
        hours = default_s() / 3600 if args.hours is None else args.hours
        # To the second: the printed lower bound, 0.08333 h, is itself accepted.
        if not math.isfinite(hours) or not MIN_S <= round(hours * 3600) <= MAX_S:
            raise LaneError(f"--hours must be between {MIN_S / 3600:.4g} ({MIN_S / 60:g} min) and {MAX_S / 3600:g}")
        now = time.time()
        data = write_marker(kind, model, now + hours * 3600, source="mark", how=f"{hours:g} h by hand")
        print(f"{data['key']}: marked out of quota until {until_text(data['until'], now)}: {ctx.TOOL} start --role "
              f"on that route takes its declared fallback until then ({ctx.TOOL} quota clear {data['key']})")
        return 0
    if args.hours is not None:
        raise LaneError("quota clear takes no --hours")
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

