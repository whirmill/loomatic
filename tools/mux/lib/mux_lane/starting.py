"""`lane start`."""
from __future__ import annotations

import argparse
import contextlib
import json
import os
import re
import secrets
import subprocess
import sys
import time
from collections.abc import Callable
from dataclasses import dataclass, field
from pathlib import Path

import mux_heavy
import mux_shared

from . import admission, ctx, ledger, quota
from .api import close_pane_id, heavy_report, lane_agent, lane_screen, named_agent, own_pane, project_workspace
from .backend import current, record_backend, using
from .checkouts import cwd_taken, lane_fresh_main, make_worktree
from .config import ACCESS, LANE_ARGS, LANE_ENV, max_depth
from . import forwarding
from .errors import LaneError, LoginFailed, StartupError, StartupQuota
from .forwarded import forwarded, parent_fields
from .ledger import coordinator_pane
from .guards import guard_mode
from .results import lane_result
from .routing import Route, check_billing, take
from .sessions import resume_argv
from .state import (
    cwd_claim, identity_fields, lane_claim, log, prune_state, recorded_result_file, records_locked,
    same_identity, sent_marker, start_record, state_path, update_record, write_json,
)
from .texts import DIALOG_RULE
from .trust import (
    SESSION_TRUST, accept_trust, agy_session_settings, codex_session_override, session_trust, trusted_origins,
)


def read_command(name: str) -> str:
    """How to read a lane's screen in full: Herdr's own read, or the lane tool's on another backend."""
    if current().name != "herdr":
        return f"{ctx.TOOL} read {name}"
    return f"herdr agent read {name} --source recent-unwrapped"


def agent_args(kind: str, model: str | None, effort: str | None, trusted: list[str] | None = None,
               window: str | None = None) -> list[str]:
    """The harness's arguments: full access, the kind's lane arguments, model and effort; agy's session settings
    with `trusted`, Codex's session-only trust of `trusted`; Claude's `--autocompact window` (autocompact())."""
    args = list(ACCESS[kind]) + LANE_ARGS.get(kind, [])
    if kind == "agy":
        args += ["--settings", agy_session_settings(trusted)]
    if kind == "codex":
        args += (["-c", codex_session_override(trusted)] if trusted else [])
        args += (["-m", model] if model else []) + (["-c", f"model_reasoning_effort={effort}"] if effort else [])
    elif kind in ("claude", "agy"):
        args += (["--autocompact", window] if window and kind == "claude" else [])
        args += (["--model", model] if model else []) + (["--effort", effort] if effort else [])
    else:
        args += (["--model", model] if model else []) + (["--thinking", effort] if effort else [])
    return args


# Issue #142: a Claude lane on an Opus model compacts its context at 600K tokens unless it is a coordinator, which
# keeps the full 1M window to hold its lanes' state; other models and harnesses keep their own default.
AUTOCOMPACT = "600k"


def autocompact(kind: str, model: str | None, role: str | None) -> str | None:
    """The lane's `--autocompact` window: AUTOCOMPACT for a non-coordinator Claude lane on Opus, else None."""
    if kind == "claude" and model and "opus" in model.lower() and role != "coordinator":
        return AUTOCOMPACT
    return None


# Over SSH a Linux agy signed in only from its desktop session reaches no keyring and reports itself signed out.
AGY_HEADLESS_SIGNIN = ('on Linux over SSH agy reads no desktop keyring: sign in once for headless use, see '
                       'docs/antigravity.md, "Linux: sign in for headless use"')


def login_remedy(kind: str, over_ssh: bool, platform: str = sys.platform) -> str:
    """What a failed login check adds: the headless sign-in pointer for agy checked over SSH on Linux, else nothing."""
    return f" ({AGY_HEADLESS_SIGNIN})" if kind == "agy" and over_ssh and platform.startswith("linux") else ""


def json_answer(stdout: str) -> dict | None:
    """A login check's JSON object: its whole stdout, else its last line (Pi writes one line); else None."""
    lines = stdout.strip().splitlines()
    for text in (stdout.strip(), lines[-1] if lines else ""):
        with contextlib.suppress(ValueError):
            data = json.loads(text)
            if isinstance(data, dict):
                return data
    return None


def logged_out(kind: str, code: int, stdout: str, text: str) -> bool:
    """Whether a login check's answer is a positive "logged out", the one failure a role's chain walk skips.
    Pi 1.9.1: exit 1 with its JSON status not_ready; claude: "loggedIn": false or "Not logged in"; codex: "Not
    logged in"; agy: "You are not logged into Antigravity", or no model at all. Only exit 0 or 1 (a usage error,
    a signal, a shim that found no program are never one), and never a crash, a network error or an older CLI."""
    if code not in (0, 1):
        return False
    if kind == "pi":
        answer = json_answer(stdout)
        return code == 1 and answer is not None and (answer.get("status") == "not_ready"
                                                     or answer.get("loggedIn") is False)
    if kind == "claude":
        answer = json_answer(stdout)
        return (answer is not None and answer.get("loggedIn") is False) or "Not logged in" in text
    if kind == "codex":
        return "not logged in" in text.lower()
    return "not logged into antigravity" in text.lower() or not text  # agy


def preflight(kind: str, model: str | None, *, over_ssh: bool = False) -> str:
    """The target's own login status command; never auth files, never a refresh. over_ssh: a start another machine
    forwarded here. LoginFailed only when the check answered "logged out" (logged_out);
    any other failure (missing CLI, timeout, signal, usage error, crash, Pi's invalid model) is a LaneError."""
    # agy has no status command: listing the account's models needs a signed-in session.
    command = {"agy": ["agy", "models"], "claude": ["claude", "auth", "status"], "codex": ["codex", "login", "status"],
               "pi": ["pi", "auth", "check", "--model", model or "", "--json", "--no-refresh"]}[kind]
    if kind == "pi" and not model:
        return "login not checked: Pi needs --model for `pi auth check`"
    try:
        result = subprocess.run(command, capture_output=True, text=True, timeout=30)
    except (OSError, subprocess.TimeoutExpired) as error:
        raise LaneError(f"{kind}: login check failed ({error})") from None
    text = (result.stdout + result.stderr).strip()
    if logged_out(kind, result.returncode, result.stdout, text):
        raise LoginFailed(f"{kind} is not logged in: {text[:300]}{login_remedy(kind, over_ssh)}. Login belongs to "
                          "the user.")
    if result.returncode != 0:
        raise LaneError(f"{kind}: login check failed (exit {result.returncode}, no logged-out answer): "
                        f"{text[:300] or 'no output'}")
    return f"login ok ({kind})"


def login_check(args: argparse.Namespace) -> dict:
    """The login check of the start's route, here where the lane runs: {"login", "cwd", "billing"}. LoginFailed
    only for a login answer. First the route's billing (routing.check_billing), once per attempted route: a refused
    one never reaches a login, and nothing is created; "billing" is the line an allowed metered route prints
    (routed_check's announce prints it once the lane runs, after its FALLBACK: line). A start forwarded here runs
    both here, under this machine's settings."""
    line = check_billing(args)
    cwd = Path(args.cwd).expanduser()
    if not cwd.is_dir():  # before anything is checked or created, on Herdr as the Rex runner checks it
        raise LaneError(f"{args.cwd} is not a directory on this machine")
    return {"login": preflight(args.kind, args.model, over_ssh=forwarded() is not None), "cwd": str(cwd.resolve()),
            "billing": line}


def marker_text(marker: dict) -> str:
    """Why a quota marker skips a route, as FALLBACK: lines and refusals say it."""
    return (f"quota marker {marker['key']} until {quota.until_text(marker['until'])} "
            f"({ctx.TOOL} quota clear {marker['key']} lifts it)")


def skipped_text(skipped: list[tuple[Route, str]]) -> str:
    return "; ".join(f"{route.shown()} ({why})" for route, why in skipped)


def taken_record(plan, index: int, skipped: list[tuple[Route, str]]) -> dict | None:
    """The record's `route` (start record, start event, status, history, result): the entry taken (1-based), the
    chain's length and every entry skipped with its reason, or how it was pinned; None for entry 1 unskipped."""
    if index == 0 and not skipped:
        return None
    return {"index": index + 1, "of": len(plan.routes),
            "skipped": [{"route": route.fields(), "reason": " ".join(why.split())[:300]} for route, why in skipped],
            **({"by": plan.off_reason} if plan.mode == "pinned" else {})}


def announce(plan, index: int, skipped: list[tuple[Route, str]], answer: dict) -> None:
    """What a start on `index` prints once it runs (routed_check): one FALLBACK: line naming every skip and the
    route taken (any entry but 1), the billing: line of a metered route, then the route line."""
    if index:
        why = f"skipped {skipped_text(skipped)}" if skipped else str(plan.off_reason)
        print(f"FALLBACK: role {plan.role}: {plan.primary.shown()} -> route {index + 1}/{len(plan.routes)} "
              f"{plan.routes[index].shown()}: {why}", flush=True)
    if answer.get("billing"):
        print(answer["billing"], flush=True)
    print(plan.line(index), flush=True)


def routed_check(args: argparse.Namespace, check=login_check,
                 run: Callable[[dict], None] | None = None) -> dict:
    """With --role (args.route_plan, routing.plan): walk the role's chain (an auto plan) from entry 1 (from
    plan.first for `lane reroute`, the entries before it recorded as skipped), skipping an entry an unexpired quota
    marker names, whose login check answers "logged out" (LoginFailed), or whose harness came up on its quota or
    credit error before any prompt (StartupQuota: that start rolled back, its marker set); any other error, a billing
    refusal among them, stops the start (fail closed). A pinned or off plan starts its one entry, a marker only warned
    about, and a StartupQuota stops it. Print the route taken once it runs (announce: after `check` for a forwarded
    attempt, which ran it there; from start_reserved once its harness runs for a start here, so a rolled-back entry
    prints no FALLBACK: or billing: line), every switch on one FALLBACK: line, and keep it in args.route_taken for
    the records. `check`: login_check here; a forwarded start's whole attempt on its machine (forward_start). `run`:
    the start itself on the entry whose check passed (start)."""
    plan = getattr(args, "route_plan", None)

    def go(answer: dict, say: Callable[[], None]) -> None:
        if run is None:  # `check` ran it (a forwarded attempt): it runs there
            say()
            return
        args.announce = say  # start_reserved says it once the harness runs (exit 3 included), never on a rollback
        try:
            run(answer)
        finally:
            args.announce = None

    if plan is None:
        answer = check(args)
        go(answer, lambda: print(answer["billing"], flush=True) if answer.get("billing") else None)
        return answer
    if plan.mode != "auto":
        index = plan.pinned
        route = plan.routes[index]
        if marker := quota.active(route.kind, route.model):
            print(f"warning: quota marker {marker['key']} until {quota.until_text(marker['until'])} names this "
                  f"route; starting it anyway ({plan.off_reason})", flush=True)
        take(args, route)
        args.route_taken = taken_record(plan, index, [])
        answer = check(args)
        go(answer, lambda: announce(plan, index, [], answer))  # a StartupQuota stops it: rolled back, no walk
        return answer
    skipped: list[tuple[Route, str]] = [(plan.routes[index], why) for index, why in enumerate(plan.first_whys)]
    for index, route in enumerate(plan.routes):
        if index < plan.first:
            continue
        if marker := quota.active(route.kind, route.model):
            skipped.append((route, marker_text(marker)))
            continue
        take(args, route)
        args.route_taken = taken_record(plan, index, skipped)
        try:
            answer = check(args)
        except StartupQuota as error:  # a forwarded attempt rolled back there (its output relayed)
            skipped.append((route, error.reason))
            continue
        except LoginFailed as error:
            skipped.append((route, f"login check failed: {' '.join(str(error).split())}"))
            continue
        except LaneError as error:
            if not skipped:
                raise
            raise LaneError(f"role {plan.role}: skipped {skipped_text(skipped)}, and route {index + 1}/"
                            f"{len(plan.routes)} {route.shown()} fails: {error}", error.code) from None
        try:
            go(answer, lambda shown=list(skipped), at=index: announce(plan, at, shown, answer))
        except StartupQuota as error:  # rolled back before any prompt: never a running lane moved
            print(f"{error}; the walk goes on", flush=True)
            skipped.append((route, error.reason))
            continue
        return answer
    args.route_taken = None
    raise LaneError(f"role {plan.role}: every route of its chain is skipped: {skipped_text(skipped)}; nothing was "
                    "started")


def model_line(name: str, model: str | None, settle_s: float = 0) -> str:
    """The model line from the lane's screen; settle_s re-reads a screen still being drawn."""
    # "claude-fable-5-2" is shown as "Fable 5.2": compare without the prefix and separators.
    wanted = re.sub(r"^claude|[-_. ]", "", (model or "").lower().split("/")[-1])
    deadline = time.monotonic() + settle_s
    while True:
        lines = lane_screen(name)
        if lines is None:
            return "model: screen not readable"
        for line in lines:
            flat = re.sub(r"[-_. ]", "", line.lower())
            if (wanted and wanted in flat) or (not wanted and re.search(
                    r"opus|sonnet|haiku|fable|gemini|gpt-|glm|claude max| high| medium", line, re.I)):
                return f"model: {line[:160]}"
        if time.monotonic() >= deadline:
            return "model: no model line on screen; check it before prompting"
        time.sleep(0.5)


def existing_lane(name: str) -> str | None:
    """Why `name` cannot be started again: its start record here, or a live agent of that name there."""
    record = start_record(name) or forwarding.pointer(name)
    if record is not None:
        where = f" on {record['machine']}" if record.get("machine") else ""
        return (f"a lane named {name} is already recorded (pane {record.get('pane_id') or '?'}{where}, coordinator "
                f"{record.get('coordinator') or '?'}): pick another name ({name}-2, or a -<kind> suffix), or release "
                f"it first with {ctx.TOOL} close {name} when it is done")
    pane = named_agent(name)
    if pane is None:
        return None
    return (f"an agent named {name} already runs (pane {pane}; another coordinator's lane?): "
            "pick another name")


@dataclass
class Admission:
    """A start's admission: the load line to print, the lane_admission warning (mode warn) and the event its
    lane history records (a warning, or a refusal passed with --force); `refused`: why it is refused (refusal()
    raises it, outside the admission lock), with the live lanes there its hint looks at."""
    line: str
    warning: str | None = None
    event: dict | None = None
    refused: str | None = None
    live: list[tuple[str, dict]] = field(default_factory=list)
    down: frozenset[str] = frozenset()  # the multiplexers the count could not ask (admission.Panes.down)


def admission_check(name: str, force: bool, report: dict | None = None) -> Admission:
    """The target machine's lane-heavy budget, under admission.locked() when it starts a lane: refused over it
    unless --force (Admission.refused; refusal() raises it once the lock is released).

    Over budget (always refused): the load rule of lane-heavy's report (mux_heavy.load_verdict: measured CPU busy at
    or above LANE_HEAVY_MAX_CPU_PCT, or a 1-minute load above the cores and rising; the load average alone when the
    CPU was not sampled), or this machine's live lanes there (in-flight starts included) at lane-heavy's lane budget
    (about cores/1.5). Gated by the `lane_admission` guard
    (guards.guard_mode; warn by default, enforce refuses, off is silent): the live count there, its lanes, their
    distinct live coordinators (admission.Live), at that budget. `report`: this machine's lane-heavy report, asked
    before the admission lock. A start forwarded here is admitted here, as one typed here.
    """
    where = "this machine"
    if report is None:
        try:
            report = heavy_report(cpu=True)
        except LaneError as error:
            return Admission(f"load on {where}: not checked ({error})")
    if not report or not report.get("load") or not report.get("cores"):
        return Admission(f"load on {where}: not checked (lane-heavy status unavailable there)")
    cores = int(report["cores"])
    load_text, load_over, fallback = mux_heavy.load_verdict(report)
    budget = int(report.get("lane_budget") or max(1, round(cores / 1.5)))
    panes = admission.Panes()
    counted: admission.Live | None
    counted, live = admission.count(name, panes)
    lanes = counted.lanes
    origin = report.get("lane_budget_source")
    source = f" from {origin}" if origin == "LANE_HEAVY_LANE_BUDGET" else ""
    line = (f"load on {where}: {load_text}, {lanes} live lane(s) of this machine there "
            f"(budget {budget}{source}); lane-heavy slots "
            f"{sum(1 for slot in report.get('slots') or [] if slot.get('busy'))}/{report.get('max')} busy; "
            + f"live there: {counted.text()}"
            + (f"; {fallback}" if fallback else ""))
    over = load_over + ([f"{lanes} lanes reach the budget of {budget}"] if lanes >= budget else [])
    mode = None
    gated = f"{counted.text()} reach the budget of {budget}" if counted and counted.total >= budget else None
    if gated and lanes < budget:  # the lanes alone at the budget: refused above, whatever the mode
        mode = guard_mode(admission.GUARD)
        if mode == "enforce":
            over.append(f"{gated} ({admission.GUARD} = enforce)")
    if over and not force:
        return Admission(line, refused=f"{where} is busy: {'; '.join(over)} ({line})",
                         live=live if lanes >= budget else [], down=frozenset(panes.down))
    warning = None
    if mode == "warn":
        warning = (f"warning: {admission.GUARD} would have refused this start on {where}: {gated}; started anyway "
                   f"(mode warn). Enforce it with [guards] {admission.GUARD} = \"enforce\" in "
                   f"${{XDG_CONFIG_HOME:-~/.config}}/mux/config.toml or {admission.GUARD_ENV}=enforce for one call")
    event = None
    if mode in ("warn", "enforce") or over:
        event = {"budget": budget, "over": over + ([gated] if mode == "warn" else []),
                 **({"live": counted.fields()} if counted else {}),
                 **({"guard": admission.GUARD, "mode": mode} if mode in ("warn", "enforce") else {}),
                 **({"forced": "--force"} if over else {})}
    return Admission(line + (f"; over budget ({'; '.join(over)}), started with --force" if over else ""), warning,
                     event, down=frozenset(panes.down))


def refusal(verdict: Admission) -> LaneError:
    """A refused admission's error, with the idle or done lanes there to close (multiplexer and result calls:
    asked after the admission lock is released, never while other starts wait on it)."""
    closable = []
    for lane, record in verdict.live:
        with using(record_backend(record)):  # each on its own multiplexer
            _, state, _ = lane_agent(lane)
        if state in ("idle", "done"):
            result = ""
            with contextlib.suppress(LaneError):
                file = recorded_result_file(lane)
                found = lane_result(file, sent_marker(lane))["line"] if file else None
                result = f", {found[:60]!r}" if found else ", no fresh RESULT: line"
            closable.append(f"{lane} ({state}{result})")
    hint = (f" Idle or done lanes there: {'; '.join(closable)}; close the accepted ones with "
            f"{ctx.TOOL} close <name>..." if closable else "")
    return LaneError(f"{verdict.refused}. Wait for lanes to finish, pick another machine, or start anyway with "
                     f"--force.{hint}")


def load_check(name: str, force: bool, report: dict | None = None) -> str:
    """admission_check's lines to print (the load line, and the lane_admission warning in mode warn); its
    refusal's LaneError."""
    verdict = admission_check(name, force, report)
    if verdict.refused:
        raise refusal(verdict)
    return "\n".join(text for text in (verdict.line, verdict.warning) if text)


def lane_depth(role: str | None) -> dict:
    """The new lane's depth fields: one deeper than its coordinator, a coordinator lane (ctx.SUB, its `parent`) or a
    root (depth 0); `orchestrate` (the role api.coordinator_lane reads) only with role coordinator."""
    parent = {"depth": ctx.SUB.depth + 1, "parent": ctx.SUB.name} if ctx.SUB is not None else {"depth": 1}
    return {**parent, **({"orchestrate": True} if role == "coordinator" else {})}


def depth_refusal(name: str, role: str | None) -> str | None:
    """Why this start goes deeper than LANE_MAX_DEPTH allows, or None: the caller (a root, depth 0, or the
    coordinator lane ctx.SUB at its depth d) starts lanes when d <= LANE_MAX_DEPTH and a coordinator lane only
    when d + 1 <= LANE_MAX_DEPTH. Checked before anything is created (cli)."""
    limit = max_depth()
    if limit is None:
        return (f"{name}: LANE_MAX_DEPTH is not a whole number >= 0; nothing was started (unset it for the default, "
                f"one level below the root)")
    depth = ctx.SUB.depth if ctx.SUB is not None else 0
    who = f"coordinator lane {ctx.SUB.name}" if ctx.SUB is not None else "a root"
    if depth > limit:
        return (f"{name}: {who} is at depth {depth}, beyond LANE_MAX_DEPTH={limit}, so it starts no lanes; "
                f"start {name} from a root coordinator or a coordinator lane above it")
    if role == "coordinator" and depth + 1 > limit:
        where = "from a root coordinator, or " if ctx.SUB is not None else ""
        return (f"{name}: a coordinator lane started by {who} would be at depth {depth + 1}, beyond "
                f"LANE_MAX_DEPTH={limit}; start {name} {where}without --role coordinator")
    return None


def start(args: argparse.Namespace) -> int:
    """`lane start` here: typed here, or forwarded from another machine (forwarded.py; `--machine` there): then the
    coordinator is the one the envelope names (its pane on its machine, never a pane variable here) and, without
    --workspace, the lane opens in this machine's session or workspace labeled like the coordinator's (created
    without focus when missing)."""
    record = state_path(args.name, ".lane")
    record.parent.mkdir(parents=True, exist_ok=True)
    if reason := existing_lane(args.name) if start_record(args.name) is not None else None:
        raise LaneError(reason)  # before anything is checked or created
    envelope = forwarded()
    own = None
    if envelope is None:
        with contextlib.suppress(LaneError):
            own = own_pane()
    if args.workspace:  # an ID or a label: the record keeps the ID, which every later call needs
        args.workspace = current().resolve_workspace(args.workspace)

    def run(answer: dict) -> None:  # on each entry whose check passed, until one starts (routed_check)
        nonlocal own
        login, cwd = answer["login"], answer["cwd"]
        if envelope is not None:
            coordinator, coordinator_workspace = envelope.coordinator, None
        else:
            if not args.workspace:
                own = own or own_pane()  # its error explains the recovery (--workspace)
                args.workspace = own["workspace_id"]
            coordinator = own["pane_id"] if own else None
            coordinator_workspace = args.workspace
        if ctx.SUB is not None:
            # A coordinator lane's lane: its coordinator is the sub's own pane (its record names it), on
            # whichever multiplexer the lane runs, never a pane the caller's variables name on the other one.
            coordinator = ctx.SUB.pane
            coordinator_workspace = ctx.SUB.workspace or args.workspace
        start_on_route(args, record, cwd, login, coordinator, coordinator_workspace)

    routed_check(args, run=run)
    return 0


def start_on_route(args: argparse.Namespace, record: Path, cwd: str, login: str,
                   coordinator: str | None, coordinator_workspace: str | None) -> int:
    if reason := existing_lane(args.name):
        raise LaneError(reason)
    unchecked = heavy = None
    try:  # asked before the admission lock: a start holds it only to count and reserve
        heavy = heavy_report(cpu=True) or {}
    except LaneError as error:
        unchecked = f"load on this machine: not checked ({error})"
    # Atomic admission: the count (this machine's starts in flight included) and this start's in-flight entry
    # under this machine's lock, so concurrent starts against K free places admit at most K.
    label = None
    with admission.locked(label):
        if admission.duplicate(args.name):  # its own attempt holds the name: lane_claim would refuse it as well
            raise LaneError(f"another {ctx.TOOL} start or close of {args.name} is running or already recorded "
                            "it: pick another name")
        verdict = (admission_check(args.name, args.force, heavy) if unchecked is None
                   else Admission(unchecked))
        # A forwarded start's coordinator is on the caller's machine: no coordinator of this one.
        flight = (None if verdict.refused
                  else admission.reserve(args.name, None if ctx.FORWARDED else coordinator, label))
    if flight is None:
        raise refusal(verdict)
    try:
        print(verdict.line, flush=True)
        if verdict.warning:
            print(verdict.warning, flush=True)
        args.admission_event = verdict.event
        args.admission_down = verdict.down
        with lane_claim(args.name) as claimed:
            try:
                if not claimed:
                    raise FileExistsError
                with records_locked():  # keep the intentional empty exclusive reservation
                    reservation = os.open(record, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o644)
            except FileExistsError:
                raise LaneError(f"another {ctx.TOOL} start or close of {args.name} is running or already recorded "
                                "it: pick another name") from None
            try:
                return start_reserved(args, record, reservation, cwd, login, coordinator, coordinator_workspace)
            finally:
                os.close(reservation)
    finally:
        admission.release(flight)


def is_reservation(path: Path, fd: int) -> bool:
    """The empty inode *this* start reserved; keeping fd open prevents reuse of its inode number."""
    try:
        current = path.lstat()
    except FileNotFoundError:
        return False
    return current.st_size == 0 and os.path.samestat(current, os.fstat(fd))


def start_reserved(args: argparse.Namespace, record: Path, reservation: int, cwd: str, login: str,
                   coordinator: str | None, coordinator_workspace: str | None) -> int:
    pane = None
    data = None
    started = False
    envelope = forwarded()
    claims = contextlib.ExitStack()  # the cwd claim (state.cwd_claim), from the one-writer check to the record

    def owns_record() -> bool:  # under records_locked
        return is_reservation(record, reservation) or (data is not None and same_identity(start_record(args.name), data))

    try:
        generation = secrets.token_hex(8)
        mux = current()
        if envelope is not None and not args.workspace:  # forwarded: the session labeled like the coordinator's
            label = envelope.caller.get("session") if isinstance(envelope.caller.get("session"), str) else None
            if mux.name == "rex":
                workspace, created = mux.host_session(label)
            else:
                workspace, created = project_workspace(label, cwd, args.name)
                if created:  # it exists from now on: a failed worktree, cwd or trust check below closes it again
                    pane = created["root_pane"]["pane_id"]
        else:
            workspace, created = args.workspace, None
        # Before the root reads its repository; shown even on exit 3. A just-created project workspace's root pane
        # (in cwd, about to host this lane) is the lane's own, never a user of the checkout.
        print(lane_fresh_main(cwd, args.name, (created or {}).get("root_pane", {}).get("pane_id")), flush=True)
        if args.wt_branch:  # after fresh main: a new branch starts from the default branch just fast-forwarded
            spec = {"branch": args.wt_branch, "base": args.base}
            tree = make_worktree(cwd, spec["branch"], spec["base"])
            if not tree.get("path"):
                raise LaneError(f"worktree for {args.wt_branch}: {tree.get('error') or 'no answer'}")
            cwd = tree["path"]
            print(f"worktree: {tree.get('action')} {tree.get('branch')} at {cwd}"
                  + (f" from {tree['base']}" if tree.get("base") else "")
                  + (" (the branch exists: --base ignored)" if tree.get("base_ignored") else "")
                  # An older peer reports no upstream: say nothing rather than "no upstream".
                  + ((f", tracking {tree['upstream']}" if tree["upstream"] else ", no upstream")
                     if "upstream" in tree else ""), flush=True)
            if tree.get("note"):
                print(f"warning: {tree['note']}", flush=True)
        if not args.share_cwd:
            # The worktree `start` made is the lane's own: refused. Any other cwd only warns (read-only lanes). The
            # claim on the canonical worktree, held until the record names it, keeps a concurrent start of another
            # name (local, or forwarded here) from passing the same check.
            try:
                other = (None if claims.enter_context(cwd_claim(cwd))
                         else f"another {ctx.TOOL} start in flight")
                # The start's own multiplexer is asked again even if it failed during admission: the start opens
                # its pane there next, so a server that recovered meanwhile has its live writers counted (one still
                # down costs one more failing call, and then fails the start anyway).
                down = frozenset(getattr(args, "admission_down", frozenset())) - {mux.name}
                other = other or cwd_taken(args.name, cwd, down)
                taken = f"{other} already works in {cwd}: one writer per worktree" if other else ""
            except LaneError as error:  # mux-job could not tell: no proof the worktree is free
                taken = f"cannot tell whether a mux-job works in {cwd} ({error}): one writer per worktree"
            if taken:
                if args.wt_branch:
                    raise LaneError(f"{taken}. Pick another --wt-branch, or pass --share-cwd for a read-only lane")
                print(f"warning: {taken} (a writer needs its own: --wt-branch)", flush=True)
        trust = None
        # The lane marker, inherited by the harness (hooks key on it; only a coordinator lane starts lanes); which
        # start of that name this is (mux-job records it as its owner's generation, on Herdr as on Rex); then the
        # lane's own harness defaults (a lean Claude lane).
        env = {**mux_shared.lane_marks({"": args.name, "_GENERATION": generation}),
               **LANE_ENV.get(args.kind, {})}
        seeded = None
        # agy, Codex: trust for the session under the same-origin trust rule
        if args.kind in SESSION_TRUST:
            seeded, note = session_trust(args.kind, cwd)
            print(note, flush=True)
        # `--resume`: the harness's own resume arguments first; every other flag from this start (never from a
        # reported command), so a resumed lane may do no more than a new one.
        resume = getattr(args, "resume", None)
        window = autocompact(args.kind, args.model, getattr(args, "role", None))
        argv = [args.kind, *(resume_argv(args.kind, resume) if resume else []),
                *agent_args(args.kind, args.model, args.effort, seeded, window)]
        created = mux.open_lane(args.name, workspace, cwd, created, moved_cwd=bool(args.wt_branch), env=env,
                                argv=argv, generation=generation)
        pane, tab = created["root_pane"]["pane_id"], created["tab"]["tab_id"]
        workspace = created.get("workspace_id") or workspace  # a session the start created on a Rex host
        data = {"pane_id": pane, "tab_id": tab, "workspace_id": workspace, "kind": args.kind, "cwd": cwd,
                "coordinator": coordinator, "coordinator_workspace": coordinator_workspace,
                "started": time.time(), "generation": generation,
                **({"branch": args.wt_branch} if args.wt_branch else {}),
                # The model and effort of the start, and the session it resumed (the only place that ID is kept:
                # never in the log, the ledger or the output).
                **({"model": args.model} if args.model else {}), **({"effort": args.effort} if args.effort else {}),
                **({"autocompact": window} if window else {}),
                **({"role": role} if (role := getattr(args, "role", None)) else {}),  # resolved already (routing.py)
                # Its place in the tree: depth (a root's lane 1, a coordinator lane's one deeper, `parent` named)
                # and, with role coordinator, the role to orchestrate (api.coordinator_lane reads these, the
                # status tree and close --cascade the `parent`; depth_refusal bounded the depth).
                **lane_depth(role),
                # The chain entry it took when not entry 1, with every skip and why (routed_check): shown by
                # status, history, result.
                **({"route": taken} if (taken := getattr(args, "route_taken", None)) else {}),
                # `lane reroute`'s restart (rerouting.py): the brief it carries on, so `send --brief` and a later
                # reroute find it here, on whichever machine it runs (forwarded: the start envelope's).
                **forwarding.brief_fields(getattr(args, "keep_brief", None)),
                **({"resume": resume} if resume else {}),
                # A start forwarded from another machine: its coordinator pane is on that machine (never judged here),
                # and so is its parent lane, when a coordinator lane started it (D3).
                **({"coordinator_machine": envelope.machine} if envelope is not None else {}),
                # ...and this machine as the coordinator names it (mux hosts' label), for the brief and messages.
                **({"machine_label": envelope.caller["target"]} if envelope is not None
                   and isinstance(envelope.caller.get("target"), str) else {}),
                **parent_fields(envelope),
                **({"backend": mux.name} if mux.name != "herdr" else {})}
        with records_locked():  # a reader sees either the empty reservation or the whole record
            if not is_reservation(record, reservation):
                raise LaneError(f"{args.name}: start reservation changed; stopped without replacing it")
            write_json(record, {**data, "starting": True})
        claims.close()  # the record names its cwd now: cwd_taken sees it
        with records_locked():  # a new lane: no send yet (a send marker of an earlier lane of that name is stale)
            if not same_identity(start_record(args.name), data):
                raise LaneError(f"{args.name}: start record changed; stopped without updating it")
            state_path(args.name, ".sent").unlink(missing_ok=True)
            ledger.append(args.name, "start", pane=pane, coordinator=coordinator, kind=args.kind, cwd=cwd,
                          model=args.model, by=coordinator,
                          role=getattr(args, "role", None), route=getattr(args, "route_taken", None),
                          **({"resumed": True} if resume else {}), **identity_fields(data))
            if event := getattr(args, "admission_event", None):  # a lane_admission warning, or --force over budget
                ledger.append(args.name, "admission", by=coordinator, **event)
        log(state_path(args.name, ".log"), f"started tab={tab} pane={pane} kind={args.kind}"
                                           + (f" for {envelope.machine}" if envelope is not None else "")
                                           + (" resumed its session" if resume else "")
                                           + (f" on route {taken['index']}/{taken['of']} of role {args.role}"
                                              + "".join(f", skipped {'/'.join(item['route'].values())}"
                                                        for item in taken["skipped"])
                                              if (taken := getattr(args, "route_taken", None)) else ""))
        try:
            mux.start_agent(args.name, args.kind, pane, env, argv)
            started = True
        except StartupError as failed:
            # Its harness came up on an error before any prompt: a quota or credit error of its own rolls this start
            # back (below: no pane, no record; a worktree stays) with its route's marker set; any other leaves the
            # lane running, as before (#221).
            label = envelope.caller.get("target") if envelope is not None else None
            reason = quota.on_startup(args.name, args.kind, args.model, mux.name if mux.name == "rex" else None,
                                      failed.detail, machine=label if isinstance(label, str) else None)
            if reason is None:
                started = True
            else:
                kept = f"; its worktree {cwd} is kept" if args.wt_branch else ""
                raise StartupQuota(f"{args.name}: {args.kind}{'/' + args.model if args.model else ''} came up on a "
                                   f"quota or credit error before any prompt: rolled back (no pane, no record{kept}): "
                                   f"{reason}", reason) from None
        except LaneError as error:
            if "login_required" in str(error):  # agy runs, signed out: the lane stays, signing in is the user's
                started = True
                raise LaneError(f"{error}: a login blocker for the user, who signs in to agy in that pane (read it "
                                f"with {read_command(args.name)}); never sign in for them", 3) from None
            if "agent_not_ready" not in str(error):
                raise
            started = True  # the root runs, on a dialog: the lane stays for the coordinator
            # agy, Codex: the trust dialog came despite the session's trust, or without it
            if args.kind in ("claude", "agy", "codex"):
                trust = accept_trust(args.name, pane, cwd, args.kind)  # or exit 3 as below
            else:
                raise LaneError(f"{args.name} ({pane}) stopped on a dialog at startup: read it in full with "
                                f"{read_command(args.name)}, then {DIALOG_RULE}", 3) from None
    except BaseException:
        if not started:  # nothing runs in what this call created: remove it rather than leak it
            with records_locked():
                owns_pane = owns_record()
            if pane and owns_pane:
                with contextlib.suppress(LaneError):
                    close_pane_id(pane)
            with records_locked():
                if owns_record():
                    record.unlink(missing_ok=True)
        raise
    finally:
        claims.close()
        if started and (say := getattr(args, "announce", None)) is not None:
            args.announce = None  # the route it runs on (routed_check), once: never for a start rolled back
            say()
        if started and data is not None:
            # If startup was interrupted before the root was confirmed, a later close may remove
            # its pane/record but cannot publish positive release evidence for that partial start.
            def confirmed(current: dict) -> bool:
                if not same_identity(current, data):
                    return False
                current.pop("starting", None)
                return True

            with contextlib.suppress(OSError):
                update_record(record, confirmed)
    prune_state()
    where = ""
    resumed = ", resuming its session" if getattr(args, "resume", None) else ""
    print(f"started {args.name}: tab {tab}, pane {pane}{where}, {args.kind} in {cwd}{resumed}; {login}; "
          f"{model_line(args.name, args.model, settle_s=10 if trust else 0)}")  # Claude redraws after the dialog
    if trust:
        print(trust)
    if resumed:  # it carries on its own conversation: no new brief
        print(f"next: check the model line above, then arm a wait or watch on it ({ctx.TOOL} watch {args.name})")
    else:
        print(f"next: check the model line above, then {ctx.TOOL} brief {args.name} (writes the assignment) and "
              f"{ctx.TOOL} send {args.name} --brief")
    return 0


def forward_start(args: argparse.Namespace) -> int:
    """`start --machine M`: the role resolved here (routing.plan, the quota markers, the route chain:
    starting.routed_check), each attempted route forwarded with its role label and the coordinator's trust decision;
    the target checks its billing and login there and refuses before creating anything. A login refusal there, or a
    start rolled back there on its harness's quota error (its marker kept here), moves an auto plan to its next entry,
    as a local start's. The pointer is written once the lane runs there."""
    if (reason := existing_lane(args.name)) and (start_record(args.name) is not None or forwarding.pointer(args.name)):
        raise LaneError(reason)
    target = forwarding.resolve(args.machine)
    session = None
    if not args.workspace:
        with contextlib.suppress(LaneError):
            own = own_pane()
            session = current().workspace_label(own.get("workspace_id"))
    plan = getattr(args, "route_plan", None)
    origins: dict[str, str] | None = None  # the coordinator's trust decision, read once for a kind with a dialog
    started: dict = {}
    attempts = 0

    def attempt(_args: argparse.Namespace) -> dict:
        nonlocal origins, attempts
        attempts += 1
        if attempts > 1:
            # A later entry's attempt: this machine's remote pause asked again (cli asked it before the first), so
            # a pause made since never sends the next route over SSH.
            from .pausing import start_refusal
            if reason := start_refusal(None, fallback=True):
                raise LaneError(reason)
        # Per attempt: a later entry (Pi -> Claude) gets the trust decision its own kind needs, never entry 1's.
        trust: dict[str, str] = {}
        if args.kind in ("claude", "agy", "codex"):
            if origins is None:
                origins = trusted_origins()
            trust = origins
        argv = ["start", args.name, "--kind", args.kind, "--cwd", args.cwd]
        for flag, value in (("--model", args.model), ("--effort", args.effort), ("--workspace", args.workspace),
                            ("--wt-branch", args.wt_branch), ("--base", args.base), ("--resume", args.resume)):
            if value is not None:
                argv += [flag, value]
        argv += [flag for flag, given in (("--force", args.force), ("--share-cwd", args.share_cwd)) if given]
        route = {"role": getattr(args, "role", None), "trust": trust, **parent_route(),
                 "taken": getattr(args, "route_taken", None),
                 "routed": bool(plan.routed) if plan is not None else None,
                 "explicit": list(plan.explicit) if plan is not None else [],
                 # `lane reroute`'s brief, for the new record there (an older lane there ignores it: the pointer
                 # keeps it too, rerouting.py)
                 **({"brief": kept} if (kept := forwarding.brief_fields(getattr(args, "keep_brief", None))) else {})}
        command = forwarding.Command(argv, lanes=[args.name], start=route, caller={"session": session} if session else {})
        answer = forwarding.call(target, command, timeout=forwarding.SHORT_S, relay=True)
        if answer.trailer and answer.trailer.get("login_failed"):
            raise LoginFailed(f"{target.label}: {forwarding.last_error(answer)}")
        if answer.trailer and isinstance(reason := answer.trailer.get("startup_quota"), str):
            # Rolled back there on its harness's quota error: the marker it set there is this coordinator's.
            forwarding.apply_quota(answer.trailer)
            raise StartupQuota(f"{target.label}: {forwarding.last_error(answer)}", reason,
                               answer.code if answer.code in (1, 2, 3) else 1)
        if answer.code != 0:
            raise LaneError(f"start on {target.label} failed (exit {answer.code}): {forwarding.last_error(answer)}",
                            answer.code if answer.code in (1, 2, 3) else 1)
        started["answer"], started["command"] = answer, command
        return {"login": "", "cwd": args.cwd}

    routed_check(args, check=attempt)
    answer, command = started["answer"], started["command"]
    identity = ((answer.trailer or {}).get("records") or {}).get(args.name)
    forwarding.apply(answer, command.cursors)
    if not isinstance(identity, dict) or not identity.get("pane_id"):
        raise LaneError(f"{args.name}: {target.label} reported no record of the lane it started: read it there")
    forwarding.write_pointer(args.name, target, identity, identity.get("coordinator") or coordinator_pane())
    print(f"forwarded to {target.label} ({mux_shared.BACKEND_LABELS.get(target.backend or '', '?')}): {ctx.TOOL} "
          f"commands on {args.name} run there; this machine keeps its pointer and delivery record")
    return 0


def parent_route() -> dict:
    """A forwarded start's parent (D3): the coordinator lane it runs in (ctx.SUB, validated by api.start_role against
    its own record here), with its machine, start identity and depth; nothing for a root's start."""
    if ctx.SUB is None:
        return {}
    record = start_record(ctx.SUB.name) or {}
    return {"parent": {"name": ctx.SUB.name, "machine": forwarding.this_machine(), "depth": ctx.SUB.depth,
                       "generation": record.get("generation")}}
