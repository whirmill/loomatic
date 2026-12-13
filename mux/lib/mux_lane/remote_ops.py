"""`lane remote`: what a coordinator runs on a lane's machine."""
from __future__ import annotations

import argparse
import base64
import contextlib
import json
import os
import select
import shutil
import signal
import subprocess
import sys
import time
from collections.abc import Iterator
from pathlib import Path

from lane_auth.grants import GRANT_ID, timestamp

from . import autoprune, ctx, lane_jobs
from .api import (
    heavy_report, herdr_json, herdr_session, lane_agent, mirror_route, pinned_herdr, screen_text, shell_pid,
)
from .api import panes as pane_rows
from .backend import lane_backend, pane_backend, record_backend, using
from .checkouts import fresh_main, git_origin, make_worktree
from .checkpoints import checkpoint_news
from .closing import close_pane, wait_to_close
from .config import LANE_NAME, PUT_MAX, REMOTE_PROTOCOL, RESERVED_NAMES
from .errors import LaneError, LoginFailed
from .guard_route import ROUTE_KEY, guard_route
from .jobs import job_in, own_job
from .results import result_line, result_text
from .sessions import hook_session_of
from .starting import preflight
from .state import (
    digest, identity_fields, lane_claim, lane_dir, lane_records, mark_seen, prune_state, put_local, read_json,
    records_locked, same_identity, set_record_allow, start_record, state_dir, state_path, update_record,
    write_json,
)
from .trust import SAVED_TRUST, trust_release, untrusted
from .waiting import file_wait
from .watching import follow_here, lane_row, poll_lanes, spec_tracker


# A Rex mirror's route, never a Herdr session name (":" is not allowed in one): mirrors of the two
# multiplexers never compare equal.
REX_ROUTE = "rex:"


def remote_main(args: argparse.Namespace) -> int:
    """The lane's-machine side of `remote()`: one JSON line on stdout, always exit 0.

    Each op about a lane runs on that lane's multiplexer, by its record here (a mirror of a lane a coordinator
    started on this machine), else the coordinator's `--backend`, which is the launcher's backend here: this
    machine's own `mux backend` choice plays no part."""
    if args.protocol != REMOTE_PROTOCOL:
        print(json.dumps({"error": "protocol", "protocol": REMOTE_PROTOCOL}))
        return 0
    if args.backend:
        ctx.LAUNCHER_BACKEND = args.backend
    try:
        backend = (lane_backend(args.lane) if args.lane and LANE_NAME.fullmatch(args.lane)
                   else pane_backend(args.pane) if args.pane else None)
        with using(backend), op_route(args):
            answer = remote_op(args)
    except LaneError as error:  # the mirror's recorded session is invalid, or no backend is known for the lane
        answer = {"ok": False, "error": str(error)}
    print(json.dumps(answer), flush=True)
    return 0


# The ops that write a lane's records or files here (its mirror, its capabilities, its directory, its delivery):
# a root coordinator's over SSH (which forwards no lane variable), refused from inside a lane by its variables
# (cli: api.refuse_in_lane), so no lane writes a mirror through `lane`, its own (a self-granted coordinator role
# or capability) or another's. Friction, as editing its own record is: a lane that drops its variables or reaches
# this machine over SSH is not seen.
REMOTE_WRITE_OPS = frozenset({"record", "allow", "release", "close-mirror", "put", "dir", "seen"})


# The ops about one lane's pane that run on its multiplexer as a whole (each other op routes itself: a
# mirror's own ops by on_route, `poll`, `lanes` and `status-batch` per lane).
ROUTED_OPS = frozenset({"watch", "read", "job"})


def op_route(args: argparse.Namespace) -> contextlib.AbstractContextManager:
    """A lane's op on the Herdr session its mirror names (start pinned it there; a plain `herdr` call or the
    default socket reaches another over SSH). `job` names only the pane: the mirror recording that pane."""
    if args.op not in ROUTED_OPS:
        return contextlib.nullcontext()
    if args.lane and LANE_NAME.fullmatch(args.lane):
        return mirror_route(read_json(state_path(args.lane, ".mirror")))
    return mirror_route(pane_mirror(args.pane))


def pane_mirror(pane: str | None) -> dict | None:
    """The one mirror record here naming this pane, None with none or several."""
    found = [record for _, record in lane_records(".mirror") if pane and record.get("pane_id") == pane]
    return found[0] if len(found) == 1 else None


def remote_op(args: argparse.Namespace) -> dict:
    path = Path(args.file).expanduser() if args.file else None
    marker = json.loads(args.marker) if args.marker else {"time": 0.0}
    try:
        if args.op == "version":
            answer = version_fields()
        elif args.op == "preflight":
            cwd = Path(args.cwd).expanduser()
            if not cwd.is_dir():
                raise LaneError(f"{args.cwd} is not a directory on this machine")
            # The version and the lane-heavy report ride along: a start makes no `version` or `heavy`
            # call of its own to this copy. herdr: the absolute path the coordinator's direct Herdr calls run
            # here without a login shell.
            herdr_path = shutil.which("herdr")
            answer = {"ok": True, "login": preflight(args.kind, args.model, over_ssh=True), "cwd": str(cwd.resolve()),
                      "rex": rex_paths(args.kind), **version_fields(), "heavy": heavy_report(live=True) or {},
                      "herdr": os.path.abspath(herdr_path) if herdr_path else None, "guard": guard_paths()}
        elif args.op == "status-batch":  # every lane of one coordinator's `status` on this machine
            answer = status_batch(json.loads(args.data or "[]"))
        elif args.op == "stat":
            answer = {"now": time.time(), "file": str(path), "sha256": digest(path),
                      "final": result_line(path, {"time": 0.0})}
        elif args.op == "result":
            answer = {"file": str(path), "exists": path.exists(), "line": result_line(path, marker),
                      "final": result_line(path, {"time": 0.0}), "text": result_text(path) if args.text else None}
        elif args.op == "seen":  # `result` or `watch` delivered this result
            mark_seen(args.lane, path)
            answer = {"ok": True}
        elif args.op == "dir":
            if not LANE_NAME.fullmatch(args.lane or "") or args.lane in RESERVED_NAMES:
                raise LaneError("dir needs --lane <name>")
            lane_dir(args.lane).mkdir(parents=True, exist_ok=True)
            answer = {"dir": str(lane_dir(args.lane))}
        elif args.op == "put":  # the file's bytes come base64-encoded on stdin
            payload = sys.stdin.read(PUT_MAX * 2)
            target, replaced = put_local(args.lane or "", args.data or "", base64.b64decode(payload, validate=True))
            answer = {"file": str(target), "replaced": replaced}
        elif args.op == "allow":  # the mirror's capabilities, for the lane authority guard here
            # --marker: the delegated grant fields the mirror carries from now on ({grant, expires}; an older
            # coordinator sends none).
            answer = {"ok": True, "changed": set_record_allow(state_path(args.lane, ".mirror"), args.pane,
                                                              json.loads(args.data or "[]"), grant_fields(marker))}
        elif args.op == "worktree":
            spec = json.loads(args.data or "{}")
            answer = make_worktree(str(Path(args.cwd).expanduser()), spec.get("branch") or "", spec.get("base"))
        elif args.op == "job":
            job = own_job(args.pane or "", float(args.data or 0))
            answer = {"job": str(job) if job else None, "age_s": job.age_s if job else None}
        elif args.op == "poll":
            answer = {"lanes": poll_lanes(json.loads(args.data or "[]"))}
        elif args.op == "watch":
            answer = remote_watch(args.lane, path, marker, args.timeout_ms)
        elif args.op == "lanes":  # a coordinator's `watch` on this machine's lanes
            answer = remote_lanes(json.loads(args.data or "[]"), args.timeout_ms)
        elif args.op in ("record", "release", "close-mirror"):
            try:
                if args.op == "record":  # the mirror record laneguard reads on this machine
                    answer = publish_mirror(args.lane, args.data)
                elif args.op == "release":
                    answer = release_mirror(args.lane, args.pane, args.data)
                else:
                    answer = close_mirror(args.lane, args.pane, args.data, args.timeout_ms)
                    if answer.get("released") is True:
                        autoprune.trigger()  # this machine's directories: at most once a day, detached
            except OSError as error:
                raise LaneError(str(error)) from None
        elif args.op == "checkpoints":  # the baseline (counts) and, past a baseline, the new texts
            answer = checkpoint_news(marker)
        elif args.op == "heavy":
            answer = heavy_report(live=True) or {}
        elif args.op == "read":  # this machine's Herdr: the lane runs here
            text, error = screen_text(args.lane or "", args.lines)
            answer = {"text": text} if text is not None else {"ok": False, "error": error}
        elif args.op == "origin":
            # real: the path as this machine resolves it, which agy and Codex may key their trust by
            answer = {"origin": git_origin(Path(args.cwd).expanduser()),
                      "real": os.path.realpath(Path(args.cwd).expanduser())}
        elif args.op == "session":  # a Codex or agy mirror's session, which its hook wrote here (lane suspend)
            if not LANE_NAME.fullmatch(args.lane or ""):
                raise LaneError("session needs --lane <name>")
            mirror = read_json(state_path(args.lane, ".mirror"))
            answer = {"session": hook_session_of(read_json(state_path(args.lane, ".session")), mirror)
                      if mirror else None}
        elif args.op == "fresh":
            answer = {"line": fresh_main(str(Path(args.cwd).expanduser()), json.loads(args.data or "[]"), args.pane)}
        else:
            answer = {"ok": False, "error": f"unknown op {args.op}"}
    except LaneError as error:
        # reason "login": the harness's login check answered no (a role's fallback may follow); never for a
        # missing cwd, a missing CLI or a timeout. A coordinator that predates it ignores the field.
        answer = {"ok": False, "error": str(error), **({"reason": "login"} if isinstance(error, LoginFailed) else {})}
    return answer


def grant_fields(marker: object) -> dict:
    """The delegated grant fields an `allow` op carries (--marker): a grant ID and a numeric expiry, else none.
    LaneError for malformed ones (the mirror is left as it is)."""
    if not isinstance(marker, dict):
        return {}
    fields = {key: marker[key] for key in ("grant", "expires") if key in marker}
    if "grant" in fields and not (isinstance(fields["grant"], str) and GRANT_ID.fullmatch(fields["grant"])):
        raise LaneError("allow: invalid grant ID")
    if "expires" in fields and timestamp(fields["expires"]) is None:
        raise LaneError("allow: invalid expiry")
    return fields


def version_fields() -> dict:
    """What `version` answers; a preflight carries the same fields.

    rex_mirror: this copy keeps Rex mirrors (their block on this machine's Rex server) and closes them there.
    lane_jobs: its close-mirror handles the lane's mux-jobs here (`jobs` in its payload), and its
    status-batch rows and poll rows carry them.
    hook_session: its `session` op answers a Codex or agy mirror's session from its lane session hook here."""
    return {"protocol": REMOTE_PROTOCOL, "guarded_close": True, "guarded_close_session": True, "rex_mirror": True,
            "lane_jobs": True, "hook_session": True}


def status_batch(specs: object) -> dict:
    """One `status` round for this machine's lanes: lane-heavy's report, then per lane what the per-lane ops
    answer (`result`, `checkpoints`, `job`), each only when its spec asks for it.

    A spec: {"lane", "file"?, "marker"?, "checkpoints"?, "pane"?, "since"?}; one with no valid lane name is
    skipped. A lane whose reads fail answers {"error"} (the coordinator then reports it as the failed per-lane
    op), the other lanes still answer. One `ps` listing serves every lane's job. Each row also lists the lane's
    mux-jobs here (`jobs`), and `job_warnings` this machine's orphaned jobs and long-open failure windows
    (lane_jobs); an older coordinator ignores both."""
    if not isinstance(specs, list):
        raise LaneError("status-batch needs a JSON list of lane specs")
    listing: list[str] = []

    def job_of(pane: str, since: float) -> dict:
        if not since or not pane:
            return {"job": None, "age_s": None}
        try:
            root = shell_pid(pane)
            if not listing:
                listing.append(subprocess.run(["ps", "-A", "-o", "pid=,ppid=,etime=,comm="], capture_output=True,
                                              text=True, timeout=10, stdin=subprocess.DEVNULL).stdout)
        except (LaneError, KeyError, TypeError, ValueError, OSError, subprocess.SubprocessError):
            return {"job": None, "age_s": None}
        job = job_in(listing[0], root)
        return {"job": str(job) if job else None, "age_s": job.age_s if job else None}

    lanes: dict[str, dict] = {}
    for spec in specs:
        lane = spec.get("lane") if isinstance(spec, dict) else None
        if not isinstance(lane, str) or not LANE_NAME.fullmatch(lane):
            continue
        row: dict = {}
        try:
            if isinstance(spec.get("file"), str) and spec["file"]:
                path = Path(spec["file"]).expanduser()
                marker = spec.get("marker") if isinstance(spec.get("marker"), dict) else {"time": 0.0}
                row["result"] = {"file": str(path), "exists": path.exists(), "line": result_line(path, marker),
                                 "final": result_line(path, {"time": 0.0}), "text": None}
            if isinstance(spec.get("checkpoints"), dict):
                row["checkpoints"] = checkpoint_news(spec["checkpoints"])
            if isinstance(spec.get("pane"), str) and spec["pane"]:
                # as `job` picks it: by the pane's ID form, on the lane's mirror's session
                with using(pane_backend(spec["pane"])), mirror_route(read_json(state_path(lane, ".mirror"))):
                    row["job"] = job_of(spec["pane"], float(spec.get("since") or 0))
        except (LaneError, OSError, ValueError, TypeError) as error:
            row["error"] = str(error)
        with contextlib.suppress(OSError):
            row["jobs"] = lane_jobs.lane_rows(lane)
        lanes[lane] = row
    warnings: list[str] = []
    with contextlib.suppress(LaneError, OSError):
        warnings = lane_jobs.footer()
    return {"ok": True, "heavy": heavy_report() or {}, "lanes": lanes, "job_warnings": warnings}


def guard_paths() -> dict | None:
    """What a Herdr lane's pane here runs for its exec-time guard (backend_herdr.lane_env_line): this Python, the
    lane_authority.py beside this engine and the directory its lane logs are in; None without the guard file.

    lane_env_checked: this copy's `lane-env` refuses a guard it cannot set up completely (lane_exec_setup: a
    missing shim, an older guard) instead of exporting it. A coordinator refuses a peer whose record lacks it
    (backend_herdr.valid_guard, GUARD_OUTDATED): an older `lane-env` exports the shims directory without checking
    each shim, so its lane could start with no git shim and no pre-push guard."""
    guard = Path(__file__).resolve().parents[1] / "lane_authority.py"
    if not guard.is_file():
        return None
    return {"python": sys.executable, "path": str(guard), "log_dir": str(state_dir()), "lane_env_checked": True}


def rex_paths(kind: str | None) -> dict | None:
    """What a Rex coordinator runs here: this Python, the lane runner and the harness on this machine's PATH, and
    the XDG_STATE_HOME this lane engine keeps its records in, when set (the runner there must find the mirror
    where this process writes it); None without the lane runner (no mux component).

    guard_checked: this copy's lane runner refuses to start the harness when the lane's exec-time guard cannot be
    set up completely (lane_runner.exec_guard_env, lane_exec_setup). A coordinator refuses a host whose record
    lacks it (starting.start, RUNNER_UNCHECKED): an older runner starts the harness without the guard."""
    from .backend_rex import runner_path  # only a Rex lane needs it
    try:
        runner = str(runner_path())
    except LaneError:
        return None
    return {"python": sys.executable, "runner": runner, "harness": shutil.which(kind) if kind else None,
            "state_home": os.environ.get("XDG_STATE_HOME") or None, "guard_checked": True}


def mirror_payload(lane: str, data: str | None) -> dict:
    try:
        spec = json.loads(data) if data is not None else {}
    except ValueError:
        spec = None
    if not LANE_NAME.fullmatch(lane or "") or not isinstance(spec, dict):
        raise LaneError("mirror operation needs --lane and optional JSON object --data")
    return spec


def require_no_local_lane(lane: str) -> None:
    # The peer's own lanes use the same pane namespace and checkpoint files as its mirror lanes.
    local = start_record(lane)
    if local is not None and not local.get("machine"):
        raise LaneError("this name is reserved by a local start record")


def mirror_session(record: dict) -> str:
    """The mirror's route: REX_ROUTE for a Rex mirror, else its Herdr session.

    Legacy protocol-2 mirrors can be released as default, not upgraded to another session by name."""
    if record_backend(record) == "rex":
        return REX_ROUTE
    return herdr_session(record.get("session", "default"))


def same_mirror(record: dict | None, expected: dict) -> bool:
    return record is not None and same_identity(record, expected) and mirror_session(record) == mirror_session(expected)


def route_fields(route: str) -> dict:
    """The route as the wire carries it: {"backend": "rex"} or {"session": <Herdr session>}."""
    return {"backend": "rex"} if route == REX_ROUTE else {"session": route}


@contextlib.contextmanager
def on_route(route: str) -> Iterator[None]:
    """Run the calls inside on the mirror's own multiplexer here: this machine's Rex server, or the pinned
    Herdr session."""
    if route == REX_ROUTE:
        with using("rex"):
            yield
    else:
        with pinned_herdr(route), using("herdr"):
            yield


def publish_mirror(lane: str, raw: str | None) -> dict:
    data = mirror_payload(lane, raw)
    session = mirror_session(data)
    if not same_identity(data, data):
        raise LaneError("record needs --data with a valid identity and pane_id")
    # The exec-time guard's route to this machine's multiplexer: resolved here, never taken from the wire.
    data[ROUTE_KEY] = guard_route("rex" if session == REX_ROUTE else "herdr",
                                  None if session == REX_ROUTE else session)
    mirror = state_path(lane, ".mirror")
    with lane_claim(lane) as claimed:
        if not claimed:
            raise LaneError("peer lane name is busy")
        with records_locked():
            require_no_local_lane(lane)
            prior = read_json(mirror)
            if prior is None and mirror.exists():
                raise LaneError("peer mirror is unreadable; left untouched")
        if prior is not None:
            if same_identity(prior, data):
                if mirror_session(prior) != session:
                    raise LaneError("cannot change the Herdr session of the same mirror identity")
            else:
                # Check the prior pane on the session that actually hosted it. A live pane also
                # protects a mirror whose agent has not started yet. Do not guess an unstamped route.
                prior_session = (REX_ROUTE if record_backend(prior) == "rex"
                                 else herdr_session(prior.get("session")))
                with on_route(prior_session):
                    found, _, error = lane_agent(lane, restore=False)
                    if found or error != "agent_not_found":
                        raise LaneError("the prior mirror's agent still exists or could not be checked")
                    rows = (pane_rows() if prior_session == REX_ROUTE
                            else herdr_json("pane", "list").get("panes") or [])
                if any(row.get("pane_id") == prior.get("pane_id") or row.get("label") == lane
                       and (session != prior_session or row.get("pane_id") != data["pane_id"]) for row in rows):
                    raise LaneError("the prior mirror may still have a pane; left untouched")
        # What this machine's agy or Codex did not trust before the lane's start: close forgets it if the
        # harness saved it by then. Noted here, before the runner or Herdr starts the harness; kept
        # when the same lane records again.
        for kind in SAVED_TRUST:
            data.pop(f"{kind}_untrusted", None)
        kind = data.get("kind")
        if kind in SAVED_TRUST and isinstance(data.get("cwd"), str):
            key = f"{kind}_untrusted"
            kept = prior.get(key) if prior is not None and same_identity(prior, data) else None
            unsaved = kept if isinstance(kept, list) else untrusted(kind, data["cwd"])
            if unsaved:
                data[key] = unsaved
        with records_locked():
            write_json(mirror, {**data, "lane": lane, "recorded": time.time()})
    prune_state()
    # guard_route: whether the exec-time guard can bind this mirror; a coordinator that does not know the
    # field ignores it.
    return {"ok": True, "file": str(mirror), **identity_fields(data), "guard_route": data[ROUTE_KEY] is not None}


def remove_mirror_claimed(lane: str, expected: dict, *, rollback: bool = False, evidence: bool = False) -> dict:
    """Compare and remove under the directory lock, while the caller still owns this name.

    With `evidence` (only close_mirror, after it closed the pane itself, for a start the coordinator
    attests was confirmed), releasing a generation-stamped mirror writes the same release evidence a local
    close writes, <lane>.released, here where the lane's directory is: machine null, since the lane ran on
    this machine (`lane prune` reads it). Never on a start's rollback."""
    refused = {"ok": True, "released": False}
    mirror = state_path(lane, ".mirror")
    try:
        with records_locked():
            require_no_local_lane(lane)
            record = read_json(mirror)
            if not same_mirror(record, expected):
                return refused
            if not rollback:
                state_path(lane, ".checkpoints").unlink(missing_ok=True)
            mirror.unlink()
            proof = {"generation": record["generation"]} if "generation" in record else {}
            answer = {"ok": True, "released": True, **proof}
            if evidence and not rollback and isinstance(record.get("generation"), str) and record["generation"]:
                try:
                    write_json(state_path(lane, ".released"), {
                        "v": 1, "lane": lane, "generation": record["generation"], "pane_id": record["pane_id"],
                        "machine": None, "mirror": True, "coordinator_host": record.get("coordinator_host"),
                        "released_at": time.time()})
                except OSError as error:  # the mirror is gone either way; its directory stays inventory-only
                    answer["evidence_error"] = str(error)
            return answer
    except FileNotFoundError:
        return refused
    except (LaneError, OSError) as error:
        return {"ok": False, "released": False, "error": str(error)}


def release_mirror(lane: str, pane: str | None, data: str | None) -> dict:
    spec = mirror_payload(lane, data)
    if not pane:
        raise LaneError("release needs --pane")
    with lane_claim(lane) as claimed:
        if not claimed:
            return {"ok": False, "released": False, "error": "peer lane name is busy"}
        expected = {"pane_id": pane, **identity_fields(spec), **route_fields(mirror_session(spec))}
        # No release evidence: this op never checks or closes the pane (an older coordinator closed it).
        return remove_mirror_claimed(lane, expected, rollback=bool(spec.get("rollback")))


def confirm_pane_absent(lane: str, pane: str, rex: bool = False) -> None:
    """Only read the multiplexer, on the caller's route (Herdr pinned, or this machine's Rex); a label alone
    is ambiguous."""
    found, _, error = lane_agent(lane, restore=False, record={"backend": "rex", "pane_id": pane} if rex else None)
    if found or error != "agent_not_found":
        raise LaneError("peer mirror is missing and its named agent still exists or could not be checked")
    rows = pane_rows() if rex else herdr_json("pane", "list").get("panes")
    if not isinstance(rows, list) or any(not isinstance(row, dict) or not isinstance(row.get("pane_id"), str)
                                         or not row["pane_id"] for row in rows):
        raise LaneError("peer mirror is missing and its pane list could not be checked")
    if any(row["pane_id"] == pane or row.get("label") == lane for row in rows):
        raise LaneError("peer mirror is missing but its recorded pane still exists or a pane carries its label")


def close_mirror(lane: str, pane: str | None, data: str | None, timeout_ms: int) -> dict:
    """Fence the pane action and mirror removal against every peer-side name publisher/releaser."""
    spec = mirror_payload(lane, data)
    if not pane or timeout_ms < 0:
        raise LaneError("close-mirror needs --pane and a nonnegative timeout")
    session = REX_ROUTE if record_backend(spec) == "rex" else herdr_session(spec.get("session"))
    expected = {"pane_id": pane, **identity_fields(spec), **route_fields(session)}
    mirror = state_path(lane, ".mirror")
    mismatch = "peer mirror is missing or has a different identity or session; left untouched"

    def current_mirror() -> dict | None:
        with records_locked():
            require_no_local_lane(lane)
            try:
                mirror.lstat()
            except FileNotFoundError:
                return None
            record = read_json(mirror)
            if record is None:
                raise LaneError("peer mirror is unreadable; left untouched")
            return record

    def check() -> None:
        if not same_mirror(current_mirror(), expected):
            raise LaneError(mismatch)

    try:
        with lane_claim(lane) as claimed:
            if not claimed:
                raise LaneError("peer lane name is busy")
            record = current_mirror()
            if record is None:
                generation = expected.get("generation")
                if spec.get("recover_missing") is not True or not isinstance(generation, str) or not generation:
                    raise LaneError(mismatch)
                with on_route(session):
                    confirm_pane_absent(lane, pane, rex=session == REX_ROUTE)
                if current_mirror() is not None:
                    raise LaneError(mismatch)
                # This is a liveness observation, not confirmation of a close or mirror removal.
                return {"ok": True, "closed": False, "released": False, "absent": True, "pane": pane,
                        **route_fields(session), **identity_fields(expected)}
            if not same_mirror(record, expected):  # no pane resolution, wait, or close against a foreign mirror
                raise LaneError(mismatch)
            follow_moves = bool(identity_fields(spec))
            # The lane's mux-jobs, on this machine: "close" refuses while one runs, "stop" stops them;
            # no `jobs` (a suspend, or an older coordinator): left as they are.
            jobs = spec.get("jobs") if spec.get("jobs") in ("close", "stop") else None
            stopped: list[str] = []
            with on_route(session):
                wait_to_close(lane, pane, timeout_ms, follow_moves=follow_moves)
                check()
                try:
                    closed_pane = close_pane(lane, pane, check, follow_moves=follow_moves,
                                             before=(lambda: stopped.append(lane_jobs.close_gate(lane, jobs)))
                                             if jobs else None)
                except lane_jobs.JobsRunning as refusal:
                    return {"ok": False, "closed": False, "released": False, "error": str(refusal),
                            "jobs_running": True}
            # Before the release: the mirror still names the lane while its jobs move into its directory.
            archived = lane_jobs.archive(lane) if jobs else ""
            # A confirmed pane close and a successful mirror release are distinct. Echo the checked
            # identity and route in either case; the coordinator needs both to trust the pane close.
            # Evidence only when the coordinator affirmatively attests a confirmed start ("confirmed": true);
            # an older coordinator sends no such field, so its close leaves the directory legacy here.
            # Its agy or Codex is gone: forget the trust it saved while it ran. "agy" too for a
            # coordinator that reads only that key.
            # Only after a start that stopped on a dialog, which this coordinator's record attests.
            note = trust_release({**record, "startup_dialog": spec.get("startup_dialog") is True})
            return {**remove_mirror_claimed(lane, expected, evidence=spec.get("confirmed") is True),
                    **identity_fields(expected), "closed": True, "pane": closed_pane, **route_fields(session),
                    **({"trust": note} if note else {}),
                    **({"agy": note} if note and record.get("kind") == "agy" else {}),
                    **({"jobs_stopped": stopped[0]} if stopped and stopped[0] else {}),
                    **({"jobs": archived} if archived else {})}
    except (LaneError, OSError) as error:
        return {"ok": False, "closed": False, "released": False, "error": str(error)}


def remote_watch(lane: str, path: Path | None, marker: dict, timeout_ms: int) -> dict:
    """The lane's-machine side of a remote lane's wait.

    While it runs, <lane>.remote-pid names it, so laneguard here counts the wait as armed; the
    lane's mirror record keeps the result file and marker for laneguard's unread-result check.
    """
    pid_file = state_path(lane, ".remote-pid")
    mirror = state_path(lane, ".mirror")
    with contextlib.suppress(OSError):
        update_record(mirror, lambda data: data.update(marker={key: marker.get(key) for key in ("time", "file", "sha256")},
                                                       **({"result_file": str(path)} if path else {})))
    with contextlib.suppress(OSError):
        pid_file.parent.mkdir(parents=True, exist_ok=True)
        write_json(pid_file, {"pid": os.getpid(), "lane": lane})

    def stop(*_: object) -> None:  # sshd's SIGHUP or a kill: still drop the pid file below
        raise SystemExit(0)
    for signum in (signal.SIGTERM, signal.SIGHUP):
        signal.signal(signum, stop)
    try:
        state, error = file_wait(lane, path, marker, timeout_ms, alive=coordinator_alive)
    finally:
        with contextlib.suppress(OSError, ValueError):
            if json.loads(pid_file.read_text()).get("pid") == os.getpid():
                pid_file.unlink()
    return {"state": state, "error": error, **({"reported": ctx.REPORTED} if ctx.REPORTED is not None else {})}


def remote_lanes(specs: list, timeout_ms: int) -> dict:
    """The lane's-machine side of a coordinator's `watch`: this machine's lanes followed on its event bus
    (polled without it) until one ends or the timeout; every lane's row (watching.lane_row).

    Like a remote watch, each lane's <lane>.remote-pid names this process while it runs (laneguard here
    counts the lane as waited on) and its mirror record keeps the result file and marker.
    """
    specs = [spec for spec in specs if isinstance(spec, dict) and LANE_NAME.fullmatch(str(spec.get("lane") or ""))]
    trackers = [spec_tracker(spec) for spec in specs]
    pid_files = [state_path(spec["lane"], ".remote-pid") for spec in specs]
    for spec, pid_file in zip(specs, pid_files):
        marker = spec.get("marker") or {}
        with contextlib.suppress(OSError):
            update_record(state_path(spec["lane"], ".mirror"), lambda data, marker=marker, spec=spec: data.update(
                marker={key: marker.get(key) for key in ("time", "file", "sha256")},
                **({"result_file": spec["file"]} if spec.get("file") else {})))
        with contextlib.suppress(OSError):
            pid_file.parent.mkdir(parents=True, exist_ok=True)
            write_json(pid_file, {"pid": os.getpid(), "lane": spec["lane"]})

    def stop(*_: object) -> None:  # sshd's SIGHUP or a kill: still drop the pid files below
        raise SystemExit(0)
    for signum in (signal.SIGTERM, signal.SIGHUP):
        signal.signal(signum, stop)
    try:
        found, error, _ = follow_here(trackers, time.monotonic() + timeout_ms / 1000, alive=coordinator_alive)
        ended = {id(tracker): verdict for tracker, verdict in found}
        now = time.monotonic()
        rows = [lane_row(tracker, ended.get(id(tracker)) or tracker.judge(now), now) for tracker in trackers]
    finally:
        for pid_file in pid_files:
            with contextlib.suppress(OSError, ValueError):
                if json.loads(pid_file.read_text()).get("pid") == os.getpid():
                    pid_file.unlink()
    return {"lanes": rows, "error": None if found else error}


def coordinator_alive() -> bool:
    """False once the SSH session that runs this remote watch is gone (stdin at EOF)."""
    try:
        ready, _, _ = select.select([sys.stdin], [], [], 0)
        return not ready or bool(os.read(sys.stdin.fileno(), 1))
    except (OSError, ValueError):
        return True
