"""`lane start`."""
from __future__ import annotations

import argparse
import contextlib
import json
import os
import re
import secrets
import socket
import subprocess
import sys
import time
from dataclasses import dataclass, field
from pathlib import Path

import mux_shared

from . import admission, ctx, ledger, quota
from .api import (
    close_pane_id, heavy_report, herdr_json, herdr_session, lane_agent, lane_screen, live_lanes, named_agent, own_pane,
    pinned_herdr, project_workspace,
)
from .backend import current, record_backend, using
from .backend_herdr import guard_refusal
from .checkouts import cwd_taken, lane_fresh_main, make_worktree
from .config import ACCESS, CANDIDATE_ROLES, LANE_ARGS, LANE_ENV, MAX_DEPTH, ORCHESTRATING_DEPTH
from .errors import LaneError, LoginFailed
from .guard_route import ROUTE_KEY, guard_route
from .guards import guard_mode
from .remote import close_capabilities, machine, remote
from .results import lane_result
from .routing import Route, RoutePlan, take, vendor
from .sessions import resume_argv
from .state import (
    identity_fields, lane_claim, lane_records, log, prune_state, recorded_result_file, records_locked,
    same_identity, sent_marker, start_record, state_dir, state_path, update_record, write_json,
)
from .texts import DIALOG_RULE, engine
from .trust import SAVED_TRUST, accept_trust, agy_session_settings, codex_session_override, session_trust, untrusted


def read_command(name: str) -> str:
    """How to read a lane's screen in full: Herdr's own read, or the lane tool's on another backend."""
    if current().name != "herdr":
        return f"{ctx.TOOL} read {name}"
    on = f" --machine {ctx.MACHINE['label']}" if ctx.MACHINE else ""
    return f"herdr{on} agent read {name} --source recent-unwrapped"


def agent_args(kind: str, model: str | None, effort: str | None, trusted: list[str] | None = None) -> list[str]:
    """The harness's arguments: full access, the kind's lane arguments, model and effort; agy's session settings
    with `trusted`, Codex's session-only trust of `trusted`."""
    args = list(ACCESS[kind]) + LANE_ARGS.get(kind, [])
    if kind == "agy":
        args += ["--settings", agy_session_settings(trusted)]
    if kind == "codex":
        args += (["-c", codex_session_override(trusted)] if trusted else [])
        args += (["-m", model] if model else []) + (["-c", f"model_reasoning_effort={effort}"] if effort else [])
    elif kind in ("claude", "agy"):
        args += (["--model", model] if model else []) + (["--effort", effort] if effort else [])
    else:
        args += (["--model", model] if model else []) + (["--thinking", effort] if effort else [])
    return args


# A Rex host whose preflight's `rex` record lacks guard_checked (remote_ops.rex_paths): its lane runner predates the
# fail-closed exec-time guard and would start the harness without it (no git shim, no pre-push guard).
RUNNER_UNCHECKED = ("{label}: its lane runner predates the fail-closed exec-time guard (its preflight reported no "
                    "guard_checked: it would start the harness without the lane's shims), so a lane cannot start there "
                    "(fail closed): sync that machine (python3 scripts/bootstrap.py install --yes "
                    "--skip-dependency-install from its Loomatic checkout, mux component), then start the lane again")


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
    """Whether a login check's answer is a positive "logged out", the one failure a role's fallback may follow.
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
    """The target's own login status command; never auth files, never a refresh. over_ssh: a coordinator's
    `remote preflight` on this machine. LoginFailed only when the check answered "logged out" (logged_out);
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
    """The login check of the start's route where the lane runs: {"login", "cwd"}, a remote peer's whole
    preflight answer (its version fields, lane-heavy report and paths). LoginFailed only for a login answer."""
    if not ctx.MACHINE:
        cwd = Path(args.cwd).expanduser()
        if not cwd.is_dir():  # before anything is checked or created, on Herdr as the Rex runner checks it
            raise LaneError(f"{args.cwd} is not a directory on this machine")
        return {"login": preflight(args.kind, args.model), "cwd": str(cwd.resolve())}
    answer = remote("preflight", "--kind", args.kind, *(["--model", args.model] if args.model else []),
                    "--cwd", args.cwd)
    if not answer.get("ok"):
        error = f"{ctx.MACHINE['label']}: {answer.get('error')}"
        # Only a peer that names the reason may lead to a fallback (an older one, a missing cwd: never).
        raise LoginFailed(error) if answer.get("reason") == "login" else LaneError(error)
    return {**answer, "login": f"{answer['login']} on {ctx.MACHINE['label']}"}


def routed_check(args: argparse.Namespace) -> dict:
    """With --role (args.route_plan, routing.plan): take the primary, or its declared fallback when --fallback
    forces it, an unexpired quota marker names the primary or the primary's login check fails; print the route
    taken once, every switch as a FALLBACK: line, and keep the switch in args.fallback_from for the records; for a
    candidate role also its VENDORS: line, kept in args.vendor_pair. Then the login check of the route taken
    (login_check)."""
    plan = getattr(args, "route_plan", None)
    if plan is None:
        return login_check(args)
    primary, fallback = plan.primary, plan.fallback
    marker = quota.active(primary.kind, primary.model)
    reason = None
    if plan.mode == "forced":
        reason = "--fallback"
    elif marker and plan.mode == "auto":
        reason = (f"quota marker {marker['key']} until {quota.until_text(marker['until'])} "
                  f"({ctx.TOOL} quota clear {marker['key']} lifts it)")
    elif marker:
        print(f"warning: quota marker {marker['key']} until {quota.until_text(marker['until'])} names this route; "
              f"starting it anyway ({plan.off_reason})", flush=True)
    if reason is None:
        take(args, primary)
        try:
            answer = login_check(args)
        except LoginFailed as error:
            if plan.mode != "auto" or fallback is None:
                raise
            reason = f"login check failed: {' '.join(str(error).split())}"
        else:
            print(plan.line(primary), flush=True)
            routed_vendors(args, plan, primary)
            return answer
    assert fallback is not None  # routing.plan: forced or auto only with a declared fallback
    take(args, fallback)
    try:
        answer = login_check(args)
    except LaneError as error:
        raise LaneError(f"role {plan.role}: the primary {primary.shown()} was skipped ({reason}) and the fallback "
                        f"{fallback.shown()} fails too: {error}", error.code) from None
    # Announced once the fallback's own login check passed: a failed one is the error above, with both reasons.
    print(f"FALLBACK: role {plan.role}: {primary.shown()} -> {fallback.shown()}: {reason}", flush=True)
    print(plan.line(fallback), flush=True)
    routed_vendors(args, plan, fallback)
    args.fallback_from = {"primary": primary.fields(), "reason": " ".join(reason.split())[:300]}
    return answer


def branch_test_author(branch: str) -> tuple[str, str] | None:
    """(vendor, lane) of the latest test-author lane started here on `branch` (--wt-branch): its start record, else
    its start events (a closed lane's, until pruned); None when there is none."""
    found: tuple[float, str, str] | None = None

    def consider(lane: str, row: dict, when: object) -> None:
        nonlocal found
        vendors = row.get("vendors")
        if (row.get("role") in CANDIDATE_ROLES and row.get("branch") == branch and isinstance(vendors, dict)
                and isinstance(vendors.get("author"), str)):
            stamp = when if isinstance(when, (int, float)) else 0.0
            if found is None or stamp >= found[0]:
                found = (float(stamp), vendors["author"], lane)
    for lane, record in lane_records():
        consider(lane, record, record.get("started"))
    for path in sorted(state_dir().glob("*.events")):
        lane = path.name.removesuffix(".events")
        for row in ledger.events(lane):
            if row.get("ev") == "start":
                consider(lane, row, row.get("started", row.get("t")))
    return (found[1], found[2]) if found else None


def same_vendor_branch(args: argparse.Namespace) -> None:
    """An implementer lane on --wt-branch never shares the vendor of that branch's test author (its tests were
    written first, by another vendor), unless --same-vendor-approved records the owner's approval. Checked on the
    route taken (a fallback included), before anything is created; a route of no known vendor is refused too."""
    branch = getattr(args, "wt_branch", None)
    if not branch or getattr(args, "role", None) in CANDIDATE_ROLES or getattr(args, "same_vendor_approved", False):
        return
    recorded = branch_test_author(branch)
    if recorded is None:
        return
    author, lane = recorded
    own = vendor(args.kind, args.model)
    route = " / ".join(value for value in (args.kind, args.model) if value)
    if own is None:
        raise LaneError(f"{args.name}: branch {branch} has test author {lane} of vendor {author}, and the vendor of "
                        f"this lane's route {route} cannot be told: start it on a route of a known vendor, or pass "
                        "--same-vendor-approved once the owner approved it (record it in the PR)")
    if own == author:
        raise LaneError(f"{args.name}: branch {branch} has test author {lane} of vendor {author}, the vendor of this "
                        f"lane's route {route}: an implementer is of another vendor than its test author; pick "
                        "another route, or pass --same-vendor-approved once the owner approved it (record it in "
                        "the PR)")


def routed_vendors(args: argparse.Namespace, plan: RoutePlan, route: Route) -> None:
    """A candidate role's vendor pair (routing.Vendors), printed once and kept in args.vendor_pair."""
    if plan.vendors is None:
        return
    print(plan.vendors.line(plan.role, route), flush=True)
    args.vendor_pair = plan.vendors.record(route)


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
    record = start_record(name)
    if record is not None:
        where = f" on {record['machine']}" if record.get("machine") else ""
        return (f"a lane named {name} is already recorded (pane {record.get('pane_id') or '?'}{where}, coordinator "
                f"{record.get('coordinator') or '?'}): pick another name ({name}-2, or a -<kind> suffix), or release "
                f"it first with {ctx.TOOL} close {name} when it is done")
    pane = named_agent(name)
    if pane is None:
        return None
    where = f" on {ctx.MACHINE['label']}" if ctx.MACHINE else ""
    return (f"an agent named {name} already runs{where} (pane {pane}; another coordinator's lane?): "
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
    panes: admission.Panes | None = None  # this machine's panes as the count listed them (a local start)


def admission_check(name: str, force: bool, report: dict | None = None) -> Admission:
    """The target machine's lane-heavy budget, under admission.locked() when it starts a lane: refused over it
    unless --force (Admission.refused; refusal() raises it once the lock is released).

    Over budget (always refused): the 1-minute load above the cores, or this machine's live lanes there (in-flight
    starts included) at lane-heavy's lane budget (about cores/1.5). Gated by the `lane_admission` guard
    (guards.guard_mode; warn by default, enforce refuses, off is silent): the live count there, its lanes, their
    distinct live coordinators and the lanes mirrored there (admission.Live), at that budget. `report`: the lane
    machine's lane-heavy report its preflight already carried (no `heavy` call of its own); a peer's carries its
    live count (`live`).
    """
    where = ctx.MACHINE["label"] if ctx.MACHINE else "this machine"
    if report is None:
        try:
            report = (remote("heavy", timeout=60) or None) if ctx.MACHINE else heavy_report()
        except LaneError as error:
            return Admission(f"load on {where}: not checked ({error})")
    if not report or not report.get("load") or not report.get("cores"):
        return Admission(f"load on {where}: not checked (lane-heavy status unavailable there)")
    cores, load = int(report["cores"]), float(report["load"][0])
    budget = int(report.get("lane_budget") or max(1, round(cores / 1.5)))
    label = ctx.MACHINE["label"] if ctx.MACHINE else None
    counted: admission.Live | None
    panes = None
    if label:
        live = live_lanes(label, name)
        flights = admission.in_flight(label, name)
        lanes = len(live) + sum(1 for lane, _ in flights if lane not in {row[0] for row in live})
        counted = admission.Live.from_report(report)
        if counted is not None:
            # This machine's lanes there that the peer's snapshot (its preflight, before this lock) does not show
            # as mirrors: the starts still in flight, and those that finished since the snapshot.
            pending = sorted(({lane for lane, _ in live} | {lane for lane, _ in flights})
                             - set(counted.mirror_names))
            counted = admission.Live(counted.lanes, counted.coordinators, counted.mirrors + len(pending),
                                     counted.mirror_names + pending)
    else:
        panes = admission.Panes()
        counted, live = admission.count(name, panes)
        lanes = counted.lanes
    origin = report.get("lane_budget_source")
    source = f" from {origin}" if origin == "LANE_HEAVY_LANE_BUDGET" else ""
    line = (f"load on {where}: {load:.1f} on {cores} cores, {lanes} live lane(s) of this machine there "
            f"(budget {budget}{source}); lane-heavy slots "
            f"{sum(1 for slot in report.get('slots') or [] if slot.get('busy'))}/{report.get('max')} busy; "
            + (f"live there: {counted.text()}" if counted is not None
               else "its coordinators and mirrored lanes not counted (its lane engine predates it)"))
    over = [reason for reason, hit in ((f"load {load:.1f} is above {cores} cores", load > cores),
                                       (f"{lanes} lanes reach the budget of {budget}", lanes >= budget)) if hit]
    mode = None
    gated = f"{counted.text()} reach the budget of {budget}" if counted and counted.total >= budget else None
    if gated and lanes < budget:  # the lanes alone at the budget: refused above, whatever the mode
        mode = guard_mode(admission.GUARD)
        if mode == "enforce":
            over.append(f"{gated} ({admission.GUARD} = enforce)")
    if over and not force:
        return Admission(line, refused=f"{where} is busy: {'; '.join(over)} ({line})",
                         live=live if lanes >= budget else [], panes=panes)
    warning = None
    if mode == "warn":
        warning = (f"warning: {admission.GUARD} would have refused this start on {where}: {gated}; started anyway "
                   f"(mode warn). Enforce it with [guards] {admission.GUARD} = \"enforce\" in "
                   f"${{XDG_CONFIG_HOME:-~/.config}}/mux/config.toml or {admission.GUARD_ENV}=enforce for one call")
    event = None
    if mode in ("warn", "enforce") or over:
        event = {"budget": budget, "over": over + ([gated] if mode == "warn" else []),
                 **({"live": {key: value for key, value in counted.fields().items() if key != "mirror_names"}}
                    if counted else {}),
                 **({"guard": admission.GUARD, "mode": mode} if mode in ("warn", "enforce") else {}),
                 **({"forced": "--force"} if over else {})}
    return Admission(line + (f"; over budget ({'; '.join(over)}), started with --force" if over else ""), warning,
                     event, panes=panes)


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
    """The new lane's depth fields: its coordinator is a coordinator lane (ctx.SUB) or a root."""
    if ctx.SUB is not None:
        return {"depth": MAX_DEPTH, "parent": ctx.SUB.name}
    return {"depth": ORCHESTRATING_DEPTH, **({"orchestrate": True} if role == "coordinator" else {})}


def unrouted_grants(allow: list[str], orchestrates: bool) -> str | None:
    """What a lane's record without a route to its multiplexer loses at exec time (the start's warning), or None:
    its capabilities hold in the text guard only, and a coordinator lane's grant fails closed."""
    lost = [f"its capabilities ({','.join(allow)}) hold in the text guard only, not at exec time"] if allow else []
    if orchestrates:
        lost.append("its coordinator grant fails closed, so it cannot orchestrate")
    return "; ".join(lost) or None


def start(args: argparse.Namespace) -> int:
    record = state_path(args.name, ".lane")
    record.parent.mkdir(parents=True, exist_ok=True)
    if reason := existing_lane(args.name) if start_record(args.name) is not None else None:
        raise LaneError(reason)  # before anything is checked or created
    coordinator = coordinator_workspace = own = None
    with contextlib.suppress(LaneError):
        own = own_pane()
    rex = current().name == "rex"
    session = target = heavy = None
    if args.machine:
        # Login and cwd are checked where the lane runs; the coordinator stays here. On Rex the machine is a Rex
        # host (rex hosts) and the lane runs on its Rex server; the records and waits go over SSH either way.
        if rex:
            ctx.MACHINE = current().rex_host(args.machine)
        else:
            ctx.MACHINE = machine(args.machine)
            session = herdr_session(ctx.MACHINE.get("session"))
            target = ctx.MACHINE.get("target")
            if not isinstance(target, str) or not target:
                raise LaneError("missing or invalid Herdr SSH target")
        answer = routed_check(args)  # the route taken: its own preflight there, so its harness's peer paths
        same_vendor_branch(args)
        login, cwd = answer["login"], answer["cwd"]
        # A peer's preflight carries its version fields, lane-heavy's report and its herdr path.
        version = answer if "protocol" in answer else None
        if isinstance(answer.get("heavy"), dict):
            heavy = answer["heavy"]
        herdr_path = answer.get("herdr")
        if not rex and isinstance(herdr_path, str) and os.path.isabs(herdr_path):
            ctx.MACHINE["herdr_path"] = herdr_path  # its direct Herdr calls skip the login shell
        if not rex:
            # Never a python3 on the peer's PATH, nor an older lane-env that skips the shim check (lane_env_line).
            refusal = guard_refusal(answer.get("guard"), ctx.MACHINE["label"])
            if refusal:
                raise LaneError(refusal)
            ctx.MACHINE["guard"] = answer["guard"]  # the exec-time guard the lane's pane runs there
        if rex:
            # Only a peer that keeps Rex mirrors closes the lane's block there (an older one would use Herdr).
            if (version or remote("version", timeout=60)).get("rex_mirror") is not True:
                raise LaneError(f"{ctx.MACHINE['label']}: its {engine(its=True)} predates lanes on Rex hosts: sync the mux "
                                "component there (bootstrap.py install --yes --skip-dependency-install)")
            peer = answer.get("rex") or {}
            if not peer.get("runner"):
                raise LaneError(f"{ctx.MACHINE['label']}: no lane runner there: sync the mux component there")
            if not peer.get("harness"):
                raise LaneError(f"{ctx.MACHINE['label']}: no {args.kind} on its PATH there")
            if peer.get("guard_checked") is not True:  # an older runner starts the harness without its guard
                raise LaneError(RUNNER_UNCHECKED.format(label=ctx.MACHINE["label"]))
            ctx.MACHINE["peer"] = peer
        else:
            guarded, routed = close_capabilities(version)
            if guarded and not routed:
                raise LaneError(f"{ctx.MACHINE['label']}: peer cannot verify the Herdr session when publishing a mirror")
        if own:
            coordinator, coordinator_workspace = own["pane_id"], own["workspace_id"]
    else:
        answer = routed_check(args)
        same_vendor_branch(args)
        login, cwd = answer["login"], answer["cwd"]
        if not args.workspace:
            own = own or own_pane()  # its error explains the recovery (--workspace)
            args.workspace = own["workspace_id"]
        coordinator = own["pane_id"] if own else None
        coordinator_workspace = args.workspace
    if adopted := getattr(args, "for_coordinator", None):  # `lane resume`: the resumed coordinator, not the caller
        coordinator, coordinator_workspace = adopted
    if ctx.SUB is not None:
        # A coordinator lane's lane: its coordinator is the sub's own pane (its grant bound the caller to it), on
        # whichever multiplexer the lane runs, never a pane the caller's variables name on the other one.
        coordinator = ctx.SUB.pane
        coordinator_workspace = ctx.SUB.workspace or (None if args.machine else args.workspace)
    with pinned_herdr(session, target=target) if args.machine and not rex else contextlib.nullcontext():
        return start_on_route(args, record, cwd, login, coordinator, coordinator_workspace, heavy)


def start_on_route(args: argparse.Namespace, record: Path, cwd: str, login: str,
                   coordinator: str | None, coordinator_workspace: str | None, heavy: dict | None = None) -> int:
    if reason := existing_lane(args.name):
        raise LaneError(reason)
    where = ctx.MACHINE["label"] if ctx.MACHINE else "this machine"
    unchecked = None
    if heavy is None:  # asked before the admission lock: a start holds it only to count and reserve
        try:
            heavy = ((remote("heavy", timeout=60) or None) if ctx.MACHINE else heavy_report()) or {}
        except LaneError as error:
            unchecked = f"load on {where}: not checked ({error})"
    # Atomic admission: the count (this machine's starts in flight included) and this start's in-flight entry
    # under the target machine's lock, so concurrent starts against K free places admit at most K.
    label = ctx.MACHINE["label"] if ctx.MACHINE else None
    with admission.locked(label):
        if admission.duplicate(args.name):  # its own attempt holds the name: lane_claim would refuse it as well
            raise LaneError(f"another {ctx.TOOL} start or close of {args.name} is running or already recorded "
                            "it: pick another name")
        verdict = (admission_check(args.name, args.force, heavy) if unchecked is None
                   else Admission(unchecked))
        flight = None if verdict.refused else admission.reserve(args.name, coordinator, label)
    if flight is None:
        raise refusal(verdict)
    try:
        print(verdict.line, flush=True)
        if verdict.warning:
            print(verdict.warning, flush=True)
        args.admission_event = verdict.event
        args.admission_panes = verdict.panes
        with lane_claim(args.name) as claimed:
            try:
                if not claimed:
                    raise FileExistsError
                with records_locked():  # keep the intentional empty exclusive reservation
                    if not ctx.MACHINE and state_path(args.name, ".mirror").exists():
                        raise LaneError(f"{args.name}: a remote coordinator's mirror reserves this local lane name")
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
    mirrored = verified_mirror = started = dialog = False

    def owns_record() -> bool:  # under records_locked
        return is_reservation(record, reservation) or (data is not None and same_identity(start_record(args.name), data))

    try:
        generation = secrets.token_hex(8)
        mux = current()
        if ctx.MACHINE and mux.name == "rex":  # the host's session named like the coordinator's
            workspace, created = mux.host_session(args.workspace, coordinator_workspace)
        elif ctx.MACHINE:
            project = None
            if coordinator_workspace:
                with contextlib.suppress(LaneError):
                    project = next((row.get("label") for row in herdr_json("workspace", "list", local=True)
                                    .get("workspaces") or [] if row.get("workspace_id") == coordinator_workspace), None)
            workspace, created = (args.workspace, None) if args.workspace else project_workspace(project, cwd, args.name)
            if created:  # it exists from now on: a failed worktree, cwd or trust check below closes it again
                pane = created["root_pane"]["pane_id"]
        else:
            workspace, created = args.workspace, None
        # Before the root reads its repository; shown even on exit 3. A just-created project workspace's root pane
        # (in cwd, about to host this lane) is the lane's own, never a user of the checkout.
        print(lane_fresh_main(cwd, args.name, (created or {}).get("root_pane", {}).get("pane_id")), flush=True)
        if args.wt_branch:  # after fresh main: a new branch starts from the default branch just fast-forwarded
            spec = {"branch": args.wt_branch, "base": args.base}
            tree = (remote("worktree", "--cwd", cwd, "--data", json.dumps(spec), timeout=240) if ctx.MACHINE
                    else make_worktree(cwd, args.wt_branch, args.base))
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
        if not args.share_cwd and (other := cwd_taken(args.name, cwd, getattr(args, "admission_panes", None))):
            # The worktree `start` made is the lane's own: refused. Any other cwd only warns (read-only lanes).
            taken = f"lane {other} already works in {cwd}: one writer per worktree"
            if args.wt_branch:
                raise LaneError(f"{taken}. Pick another --wt-branch, or pass --share-cwd for a read-only lane")
            print(f"warning: {taken} (a writer needs its own: --wt-branch)", flush=True)
        trust = None
        # The lane marker, inherited by the harness: hooks key on it, and a lane cannot orchestrate; which start of
        # that name this is (mux-job records it as its owner's generation, on Herdr as on Rex); then the
        # lane's own harness defaults (a lean Claude lane).
        env = {**mux_shared.lane_marks({"": args.name, "_ALLOW": ",".join(args.allow), "_GENERATION": generation}),
               **LANE_ENV.get(args.kind, {})}
        seeded = unsaved = None
        # agy, Codex: trust for the session under the same-origin trust rule; what the harness had not saved before
        if args.kind in SAVED_TRUST:
            seeded, note = session_trust(args.kind, cwd)
            print(note, flush=True)
            unsaved = None if ctx.MACHINE else untrusted(args.kind, cwd)  # a peer notes its own when it records
        # `--resume`: the harness's own resume arguments first; every other flag from this start (never from a
        # reported command), so a resumed lane may do no more than a new one.
        resume = getattr(args, "resume", None)
        argv = [args.kind, *(resume_argv(args.kind, resume) if resume else []),
                *agent_args(args.kind, args.model, args.effort, seeded)]
        created = mux.open_lane(args.name, workspace, cwd, created, moved_cwd=bool(args.wt_branch), env=env,
                                argv=argv, generation=generation)
        pane, tab = created["root_pane"]["pane_id"], created["tab"]["tab_id"]
        workspace = created.get("workspace_id") or workspace  # a session the start created on a Rex host
        # The exec-time guard asks only this multiplexer about the lane's pane: a local lane's route as this
        # coordinator reaches it; a lane elsewhere gets the one its machine resolves when it records the mirror.
        route = None if ctx.MACHINE else guard_route(mux.name)
        # A coordinator lane's grant to orchestrate is process-bound like a capability: without the route it fails
        # closed, so the start warns about it too, --allow or not (issue #130).
        orchestrates = bool(lane_depth(getattr(args, "role", None)).get("orchestrate"))
        if not ctx.MACHINE and route is None and (lost := unrouted_grants(args.allow, orchestrates)):
            print(f"warning: cannot find this machine's {mux.name} for {args.name}'s record: {lost}", flush=True)
        data = {"pane_id": pane, "tab_id": tab, "workspace_id": workspace, "kind": args.kind, "cwd": cwd,
                "coordinator": coordinator, "coordinator_workspace": coordinator_workspace,
                "allow": args.allow, "started": time.time(), "generation": generation,
                # `lane resume` records the branch again without switching its worktree (recorded_branch).
                **({"branch": branch} if (branch := args.wt_branch or getattr(args, "recorded_branch", None)) else {}),
                # The start flags `lane resume` rebuilds the lane from, and the session it resumed (the only
                # place that ID is kept: never in the log, the ledger or the output).
                **({"model": args.model} if args.model else {}), **({"effort": args.effort} if args.effort else {}),
                **({"role": role} if (role := getattr(args, "role", None)) else {}),  # resolved already (routing.py)
                # Delegation nests at most one coordinator level: a root's lane is depth 1 (a coordinator lane's
                # grant to orchestrate, `orchestrate`, only with role coordinator), a coordinator lane's is depth 2,
                # its `parent` named, and never orchestrates (api.coordinator_grant reads these, scope.py too).
                **lane_depth(role),
                # The role's primary it switched from and why (routed_check): shown by status, history, result.
                **({"fallback": fallback} if (fallback := getattr(args, "fallback_from", None)) else {}),
                # A candidate role's vendor pair (routing.Vendors.record): `--implementer <this lane>` reads `kind`
                # and `model` above, a test-author lane's recovery its implementer vendor.
                **({"vendors": vendors} if (vendors := getattr(args, "vendor_pair", None)) else {}),
                **({"resume": resume} if resume else {}),
                **({f"{args.kind}_untrusted": unsaved} if unsaved else {}),
                **({"session": ctx.MACHINE["session"]} if ctx.MACHINE and mux.name == "herdr" else {}),
                **({"backend": mux.name} if mux.name != "herdr" else {}),
                **({} if ctx.MACHINE else {ROUTE_KEY: route})}
        with records_locked():  # a reader sees either the empty reservation or the whole record
            if not is_reservation(record, reservation):
                raise LaneError(f"{args.name}: start reservation changed; stopped without replacing it")
            write_json(record, {**data, "starting": True,
                                **({"machine": ctx.MACHINE["label"], "target": ctx.MACHINE["target"]}
                                           if ctx.MACHINE else {})})
        if ctx.MACHINE:  # laneguard there finds the lane by this mirror record
            try:
                answer = remote("record", "--lane", args.name, "--data", json.dumps(
                    {**data, "machine": ctx.MACHINE["label"], "coordinator_host": socket.gethostname()}), timeout=60)
                if answer.get("ok") is not True:
                    raise LaneError(answer.get("error") or "record not confirmed")
                mirrored = True
                verified_mirror = answer.get("generation") == generation
                # an older peer sends no such field
                if answer.get("guard_route") is False and (lost := unrouted_grants(args.allow, orchestrates)):
                    print(f"warning: {ctx.MACHINE['label']} cannot find its multiplexer for {args.name}'s mirror: "
                          f"{lost}", flush=True)
            except LaneError as error:
                # A guarded close may hold the name on the peer. Never launch without its publication.
                raise LaneError(f"{args.name}: cannot record its mirror on {ctx.MACHINE['label']}: {error}") from None
        with records_locked():  # a new lane: no send yet (a send marker of an earlier lane of that name is stale)
            if not same_identity(start_record(args.name), data):
                raise LaneError(f"{args.name}: start record changed; stopped without updating it")
            # `lane resume`: the result it still owes is owed again, in this lock on this record
            restore = getattr(args, "restore", None)
            if not (restore and restore()):
                state_path(args.name, ".sent").unlink(missing_ok=True)
            ledger.append(args.name, "start", pane=pane, coordinator=coordinator, kind=args.kind, cwd=cwd,
                          # the model: `--implementer <lane>` tells a closed lane's vendor from this event
                          model=args.model, machine=ctx.MACHINE["label"] if ctx.MACHINE else None, by=coordinator,
                          role=getattr(args, "role", None), fallback=getattr(args, "fallback_from", None),
                          vendors=getattr(args, "vendor_pair", None),
                          # the branch: a later implementer on it is checked against this test author's vendor
                          branch=args.wt_branch or getattr(args, "recorded_branch", None),
                          **({"resumed": True} if resume else {}), **identity_fields(data))
            if event := getattr(args, "admission_event", None):  # a lane_admission warning, or --force over budget
                ledger.append(args.name, "admission", by=coordinator, **event)
        log(state_path(args.name, ".log"), f"started tab={tab} pane={pane} kind={args.kind}"
                                           + (f" machine={ctx.MACHINE['label']}" if ctx.MACHINE else "")
                                           + (f" allow={','.join(args.allow)}" if args.allow else "")
                                           + (" resumed its session" if resume else "")
                                           + (f" fallback from {'/'.join(fallback['primary'].values())}"
                                              if (fallback := getattr(args, "fallback_from", None)) else ""))
        try:
            mux.start_agent(args.name, args.kind, pane, env, argv)
            started = True
        except LaneError as error:
            if "login_required" in str(error):  # agy runs, signed out: the lane stays, signing in is the user's
                started = True
                raise LaneError(f"{error}: a login blocker for the user, who signs in to agy in that pane (read it "
                                f"with {read_command(args.name)}); never sign in for them", 3) from None
            if "agent_not_ready" not in str(error):
                raise
            started = dialog = True  # the root runs, on a dialog: the lane stays for the coordinator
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
            if verified_mirror and data is not None:
                with contextlib.suppress(LaneError):
                    route = {"session": data["session"]} if "session" in data else {"backend": data["backend"]}
                    remote("release", "--lane", args.name, "--pane", pane, "--data",
                           json.dumps({**identity_fields(data), **route, "rollback": True}), timeout=60)
            elif mirrored:
                print("warning: the peer does not confirm generation support; leaving the failed start's mirror",
                      flush=True)
            with records_locked():
                if owns_record():
                    record.unlink(missing_ok=True)
        raise
    finally:
        if started and data is not None:
            # If startup was interrupted before the root was confirmed, a later close may remove
            # its pane/record but cannot publish positive release evidence for that partial start.
            def confirmed(current: dict) -> bool:
                if not same_identity(current, data):
                    return False
                current.pop("starting", None)
                if dialog:  # what its harness saved may be the lane's doing (the trust a close forgets)
                    current["startup_dialog"] = True
                return True

            with contextlib.suppress(OSError):
                update_record(record, confirmed)
    prune_state()
    where = f" on {ctx.MACHINE['label']}" if ctx.MACHINE else ""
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
