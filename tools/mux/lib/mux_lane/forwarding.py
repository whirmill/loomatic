"""Remote lanes by forwarding (D16): a command about a lane on another machine runs there, in that machine's own
`lane` (forwarded.py is the target's side).

- The target is a saved machine of `mux hosts` (the providers' list_hosts: a Rex host or a Herdr machine; the
  launcher's backend's first), reached through the shared SSH runner's policy (mux_shared.ssh_argv) as
  `lane forwarded --interface N`, its envelope one JSON line on stdin: argv never passes through a shell
  unquoted, and a local file argument (`brief --task`, `send --file`, `put`'s source) travels in it.
- `start --machine M` resolves the role here (routing.plan, the quota markers, the route chain) and forwards
  the route it took with its label; the target checks billing and login there (its own settings), never resolves a
  role, and records the coordinator from the envelope (this machine and its pane), never from a pane variable. A
  started lane leaves a pointer here (`<lane>.forward`: its machine and its block's identity); every later command
  on that name is forwarded with the instance it expects, and the target refuses another one (the name reused).
- Interface 2 (stage 13 B7): the lane's assignment record lives on its machine, the caller's cursor here. A forwarded
  wait or watch carries the caller's name (`--as`) and its cursor of each lane (kept here, beside the pointer:
  <lane>/.meta/cursor-<caller>); the target judges by its own record and that cursor, writes the record's `delivered`
  and `failure` once it handed the outcome over, and sends the new cursor back, written here only once the outcome
  was delivered here (delivery.keep_cursors). A connection lost in between costs a duplicate, never a loss.
- The legacy delivery records (`.sent` and the event log's tail; a lane with no assignment record there, the ledger)
  stay here as before: each forwarded command carries them, the target runs against a scratch copy, and the
  trailer's records are applied here only once the outcome was delivered (forwarded waits never advance the target's
  `.sent` or `.seen`).
- One interface integer (config.FORWARD_INTERFACE) travels with every command: a target with another number
  refuses before doing anything, and the message names the machine to sync.
"""
from __future__ import annotations

import argparse
import base64
import contextlib
import json
import os
import secrets
import shlex
import shutil
import socket
import subprocess
import sys
import threading
import time
from collections.abc import Callable
from dataclasses import dataclass, field
from pathlib import Path
from queue import Queue

import mux_provider
import mux_shared

from . import ctx, delivery
from .config import CHECKPOINT_EXIT, FORWARD_INTERFACE, LANE_NAME, PUT_MAX
from .ctx import CURRENT, stopped_with
from .errors import LaneError, Unreachable
from .forwarded import FILE_MARK, SEEN_DIGEST, TRAILER
from .ledger import coordinator_pane, last_seq
from .processes import any_wait
from .quota import marker_path
from .state import records_locked, state_dir

POINTER = ".forward"  # <lane>.forward: the lane's machine and the identity of its block there
HOSTS_TIMEOUT_S = 30.0  # one `mux hosts` listing per backend
# A forwarded command other than a wait: start (a worktree, the login checks) included (LANE_FORWARD_TIMEOUT_S).
SHORT_S = mux_shared.lane_env_float("FORWARD_TIMEOUT_S", 300.0)
WAIT_SLACK_S = 120.0  # a forwarded wait ends at its own --timeout-min; this covers SSH and the delivery
EVENTS_TAIL = 64  # the event log lines a cursor carries (the last seq, the last start or close)
TEXT_MAX = 2_000_000  # bytes of a file argument other than put's source
# Module constants only the test kit sets (mux_shared.constant), read at each call: this machine's label ("" for its
# short hostname) and the words that run the lane engine on a target ("" for its `lane`; a checkout under test).
MACHINE_LABEL = ""
REMOTE_TOOL = ""
# Who drives a lane on another machine from here: the pane variables never cross SSH, and a local child gets none.
PANE_ENV = ("REX_BLOCK", "HERDR_PANE_ID", "HERDR_ENV", "HERDR_SOCKET_PATH", mux_shared.LANE_VAR,
            *mux_shared.LANE_MARKERS)


@dataclass(frozen=True)
class Target:
    """A machine a command is forwarded to: its label (`mux hosts`' name), the backend that saved it (its lanes run
    on that multiplexer there) and its SSH target; `local`: this machine's own lane (a watch's group here)."""

    label: str
    backend: str | None
    ssh_target: str | None
    local: bool = False


@dataclass
class Answer:
    """A forwarded command's end: its exit code, its stdout without the trailer, and the trailer (None when the
    target sent none: it never ran the command, or it was stopped)."""

    code: int
    stdout: str
    trailer: dict | None
    stderr: str = ""

    @property
    def refused(self) -> str | None:
        return str(self.trailer.get("error")) if self.trailer and self.trailer.get("error") else None


def this_machine() -> str:
    """This machine as a target names it in its records and messages."""
    return (mux_shared.constant("mux_lane.forwarding.MACHINE_LABEL", MACHINE_LABEL)
            or socket.gethostname().split(".")[0] or "coordinator")


# The target ----------------------------------------------------------------------------------------------


def resolve(machine: str) -> Target:
    """The saved machine `machine` of `mux hosts`: the launcher's backend's listing first, then the other's. A
    disabled host, one without an SSH target or one listed by neither is refused, naming the listings."""
    order = [ctx.LAUNCHER_BACKEND] if ctx.LAUNCHER_BACKEND in mux_shared.BACKEND_NAMES else []
    order += [name for name in mux_shared.BACKEND_NAMES if name not in order]
    problems = []
    for backend in order:
        listing = mux_provider.provider(backend, "lane", error=lambda message, code=1: LaneError(message, code)) \
            .list_hosts(HOSTS_TIMEOUT_S, os.environ)
        if listing.status != "listed":
            problems.append(f"{listing.command}: {listing.error}")
            continue
        found = [host for host in listing.hosts if host.name.lower() == machine.lower()]
        if not found:
            problems.insert(0, f"no {mux_shared.HOST_KINDS[backend]} {machine!r} ({listing.command})")
            continue
        host = found[0]
        kind = mux_shared.HOST_KINDS[backend]
        if not host.enabled:
            raise LaneError(f"the {kind} {host.name} is disabled there ({listing.command}): enabling it is the user's")
        if not host.ssh_target:
            raise LaneError(f"the {kind} {host.name} cannot be driven over SSH: {host.unusable}")
        return Target(host.name, backend, host.ssh_target)
    raise LaneError(f"{'; '.join(problems) or f'no saved machine {machine!r}'} (mux hosts): saving one is the "
                    f"user's: rex server install --label {machine} ssh://USER@HOST, or herdr machine add")


# The pointer ---------------------------------------------------------------------------------------------


def pointer_path(lane: str) -> Path:
    return state_dir() / f"{lane}{POINTER}"


def pointer(lane: str) -> dict | None:
    """The lane's pointer here: it runs on another machine (forwarded); None for any other name."""
    if not LANE_NAME.fullmatch(lane or ""):
        return None
    data = mux_shared.read_json(pointer_path(lane))
    return data if isinstance(data, dict) and data.get("machine") and data.get("pane_id") else None


def pointers() -> list[tuple[str, dict]]:
    """Every pointer here, by lane name."""
    rows = []
    with contextlib.suppress(OSError):
        for path in sorted(state_dir().glob(f"*{POINTER}")):
            lane = path.name[: -len(POINTER)]
            if (data := pointer(lane)) is not None:
                rows.append((lane, data))
    return rows


def target_of(record: dict) -> Target:
    return Target(str(record["machine"]), record.get("backend") or None, record.get("target") or None)


def expected(record: dict) -> dict:
    """The instance a pointer binds: its block and start identity there."""
    return {key: record[key] for key in ("pane_id", "generation", "started") if key in record}


def write_pointer(lane: str, target: Target, identity: dict, coordinator: str | None) -> None:
    data = {**identity, "machine": target.label, "backend": target.backend, "target": target.ssh_target,
            "coordinator": coordinator, "forwarded": round(time.time(), 3)}
    mux_shared.write_json(pointer_path(lane), data)


def drop_pointer(lane: str, record: dict | None = None) -> bool:
    """Remove the lane's pointer (only the instance `record` names, when given) and the callers' cursors of it kept
    here."""
    current = pointer(lane)
    if current is None or (record is not None and expected(current) != expected(record)):
        return False
    with contextlib.suppress(FileNotFoundError):
        pointer_path(lane).unlink()
    delivery.drop_kept_cursors(lane)
    return True


# Cursors -------------------------------------------------------------------------------------------------


def cursor(lane: str, who: str = delivery.assignments.DEFAULT_CALLER) -> dict:
    """This machine's delivery record of `lane` and its event log's tail, and `who`'s cursor of it kept here (its
    assignment record is the lane's machine's), as a forwarded command carries them."""
    sent = mux_shared.read_json(state_dir() / f"{lane}.sent")
    lines = mux_shared.tail_lines(state_dir() / f"{lane}.events", EVENTS_TAIL)
    data = {"sent": sent, "events": [line for line in lines if line.strip()], "who": who}
    if who != delivery.assignments.DEFAULT_CALLER:
        with contextlib.suppress(LaneError, OSError):
            kept = mux_shared.read_json(delivery.assignments.cursor_path(delivery.assignments.lane_meta(lane), who))
            if isinstance(kept, dict):
                data["cursor"] = kept
    return data


SEQ_KEYS = (("send",), ("delivered", "event"), ("last", "event"), ("acked", "event"), ("acked", "seq"))


def renumbered(value: object, mapping: dict[int, int], keys=SEQ_KEYS) -> object:
    """A copy of a record with each event number it names mapped (an event seq the target numbered)."""
    if not isinstance(value, dict) or not mapping:
        return value
    data = json.loads(json.dumps(value))
    for path in keys:
        holder = data
        for key in path[:-1]:
            holder = holder.get(key) if isinstance(holder, dict) else None
        if isinstance(holder, dict) and isinstance(holder.get(path[-1]), int):
            holder[path[-1]] = mapping.get(holder[path[-1]], holder[path[-1]])
    return data


def apply(answer: Answer, shipped: dict[str, dict], *, skip_events: tuple[str, ...] = ()) -> None:
    """Take a delivered command's records here: each lane's new events (numbered after this machine's last), its
    delivery record (unless a newer one was written here meanwhile by something other than this command), and the
    quota markers it set. Only for an outcome the coordinator has (or a command that is its own delivery)."""
    trailer = answer.trailer or {}
    cursors = trailer.get("cursors") if isinstance(trailer.get("cursors"), dict) else {}
    with records_locked():
        for lane, data in cursors.items():
            if not LANE_NAME.fullmatch(lane) or not isinstance(data, dict):
                continue
            events_file = state_dir() / f"{lane}.events"
            floor = last_seq(events_file)
            mapping: dict[int, int] = {}
            rows = [row for row in data.get("events") or [] if isinstance(row, dict) and isinstance(row.get("seq"), int)]
            next_seq = floor
            lines = []
            rows = [row for row in rows if row.get("ev") not in skip_events]  # skipped before numbering: no gap
            for row in rows:
                next_seq += 1
                mapping[row["seq"]] = next_seq
            for row in rows:
                fixed = renumbered(row, mapping, (("seq",), ("send",), ("of",)))
                lines.append(json.dumps(fixed, ensure_ascii=False))
            if lines:
                events_file.parent.mkdir(parents=True, exist_ok=True)
                with events_file.open("a", encoding="utf-8") as handle:
                    handle.write("".join(line + "\n" for line in lines))
            before = (shipped.get(lane) or {}).get("sent")
            now = mux_shared.read_json(state_dir() / f"{lane}.sent")
            after = renumbered(data.get("sent"), mapping)
            newer_send = isinstance(after, dict) and (after.get("send") != (before or {}).get("send")
                                                      or after.get("time") != (before or {}).get("time"))
            if now != before and not newer_send:
                continue  # changed here meanwhile (another command on this lane): this machine's records win
            seen = data.get("seen")
            if (isinstance(seen, str) and SEEN_DIGEST.fullmatch(seen) and pointer(lane) is None
                    and (state_dir() / f"{lane}.lane").exists()):
                # A lane of this machine (a watch's local group): its delivered result is seen here, where laneguard
                # looks (state.mark_seen); after the guard above, so an older delivery never overwrites a newer
                # one's. A forwarded lane's stays with its machine's laneguard rules (guard.py).
                with contextlib.suppress(OSError):
                    mux_shared.replace_file(state_dir() / f"{lane}.seen", seen)
            path = state_dir() / f"{lane}.sent"
            if after is None:
                path.unlink(missing_ok=True)
            elif after != now:
                mux_shared.write_json(path, after)
    apply_quota(trailer)


def apply_quota(trailer: dict) -> None:
    """The quota markers a forwarded command set there (its trailer), kept here: they are this coordinator's."""
    for marker in trailer.get("quota") or []:
        if isinstance(marker, dict) and isinstance(marker.get("key"), str):
            with contextlib.suppress(OSError):
                path = marker_path(marker["key"])
                path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
                mux_shared.write_json(path, marker)


# The call ------------------------------------------------------------------------------------------------


@dataclass
class Command:
    """One command to forward: its words (a file argument as forwarded.FILE_MARK + its index), its files, the lanes
    whose cursors it carries and whose instance it expects, start's route and trust, and whether it is held (a
    wait: it stops there when this side goes away)."""

    argv: list[str]
    files: list[dict] = field(default_factory=list)
    lanes: list[str] = field(default_factory=list)
    expect: dict = field(default_factory=dict)
    cursors: dict = field(default_factory=dict)
    start: dict = field(default_factory=dict)
    held: bool = False
    caller: dict = field(default_factory=dict)  # beyond caller(): a start's session label
    who: str = delivery.assignments.DEFAULT_CALLER  # who reads its outcomes: the cursor it carries (forwarded --as)

    def file(self, item: dict) -> str:
        self.files.append(item)
        return f"{FILE_MARK}{len(self.files) - 1}"


def text_file(path: Path) -> dict:
    """A local text file argument for the envelope (read here: a path on this machine)."""
    try:
        data = path.expanduser().read_bytes()
    except OSError as error:
        raise LaneError(f"{path}: {error}") from None
    if len(data) > TEXT_MAX:
        raise LaneError(f"{path}: {len(data)} bytes is above the {TEXT_MAX}-byte bound of a forwarded file")
    try:
        return {"name": path.name, "text": data.decode("utf-8-sig")}
    except UnicodeDecodeError as error:
        raise LaneError(f"{path}: {error}") from None


def binary_file(path: Path, name: str) -> dict:
    try:
        data = path.expanduser().read_bytes()
    except OSError as error:
        raise LaneError(f"put: {path}: {error}") from None
    if len(data) > PUT_MAX:
        raise LaneError(f"put: {len(data)} bytes is above the {PUT_MAX}-byte bound")
    return {"name": name, "b64": base64.b64encode(data).decode()}


def caller() -> dict:
    """Who forwards: this machine, the coordinator pane (the lane's coordinator there) and its session's label."""
    # A coordinator lane's lanes have its own pane as their coordinator, on whichever multiplexer it runs (api.Sub).
    data: dict = {"machine": this_machine(), "pane": ctx.SUB.pane if ctx.SUB is not None else coordinator_pane()}
    if ctx.SUB is not None:
        data["lane"] = ctx.SUB.name
    return data


def envelope(command: Command, target: Target, nonce: str) -> dict:
    return {"interface": FORWARD_INTERFACE, "nonce": nonce, "argv": command.argv, "backend": target.backend,
            "caller": {**caller(), "target": target.label, **command.caller},
            "files": command.files, "cursors": command.cursors, "expect": command.expect, "start": command.start,
            "held": command.held, **({"local": True} if target.local else {})}


def launcher() -> list[str]:
    """This machine's `lane`, for a watch's local group: the launcher beside this package (repository or installed),
    else `lane` on PATH."""
    here = Path(__file__).resolve()
    for candidate in (here.parents[2] / "bin/lane", here.parents[3] / "bin/lane"):
        if candidate.is_file():
            return [sys.executable, str(candidate)]
    found = shutil.which("lane")
    if not found:
        raise LaneError("no lane launcher found here")
    return [found]


def forward_argv(target: Target) -> list[str]:
    """The command that runs `lane forwarded` on the target: over SSH (its login zsh, for its PATH), or here."""
    words = ["forwarded", "--interface", str(FORWARD_INTERFACE)]
    if target.local:
        return [*launcher(), *words]
    # REMOTE_TOOL: the words that run the lane engine there (a checkout under test); default its `lane`.
    tool = shlex.split(mux_shared.constant("mux_lane.forwarding.REMOTE_TOOL", REMOTE_TOOL) or "lane")
    assert target.ssh_target
    return mux_shared.ssh_argv(target.ssh_target, [*tool, *words], held=True)


def child_env() -> dict[str, str]:
    """A local child's environment: no pane variable (the envelope names the coordinator)."""
    return {key: value for key, value in os.environ.items() if key not in PANE_ENV}


def call(target: Target, command: Command, *, timeout: float, relay: bool,
         started: Callable[[subprocess.Popen], None] | None = None) -> Answer:
    """Run one forwarded command: its stdout relayed here as it comes (`relay`) or kept for the caller (a wait's
    outcome); stderr always relayed. Bounded by `timeout`; LaneError (Unreachable for SSH's own failure) when the
    target never ran it: unreachable, no zsh, no lane there, a lane that predates forwarding, another interface."""
    for lane in command.lanes:
        command.cursors.setdefault(lane, cursor(lane, command.who))
    nonce = secrets.token_hex(16)  # the trailer that echoes it is the target's own (forwarded.trailer)
    line = json.dumps(envelope(command, target, nonce), ensure_ascii=False) + "\n"
    argv = forward_argv(target)
    out: list[str] = []
    err: list[str] = []
    trailer: list[dict] = []

    def read_out(stream) -> None:
        for raw in stream:
            if raw.startswith(TRAILER):
                with contextlib.suppress(ValueError):
                    data = json.loads(raw[len(TRAILER):])
                    # This call's nonce; or none on a refusal sent before the envelope was read (another interface,
                    # an unreadable envelope): only its refusal is kept, so it applies nothing here.
                    if isinstance(data, dict) and data.get("nonce") == nonce:
                        trailer.append(data)
                    elif (isinstance(data, dict) and "nonce" not in data
                          and data.get("error") in ("interface", "envelope")):
                        trailer.append({key: data[key] for key in ("interface", "error", "theirs", "message")
                                        if key in data})
                continue
            out.append(raw)
            if relay:
                sys.stdout.write(raw)
                sys.stdout.flush()

    def read_err(stream) -> None:
        for raw in stream:
            err.append(raw)
            sys.stderr.write(raw)
            sys.stderr.flush()

    try:
        proc = subprocess.Popen(argv, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
                                env=child_env() if target.local else None, encoding="utf-8", errors="replace")
    except OSError as error:
        raise LaneError(f"cannot reach {target.label}: {error}") from None
    CURRENT.append(proc)
    readers = [threading.Thread(target=read_out, args=(proc.stdout,), daemon=True),
               threading.Thread(target=read_err, args=(proc.stderr,), daemon=True)]
    for reader in readers:
        reader.start()
    try:
        if started is not None:
            started(proc)
        assert proc.stdin is not None
        # ValueError: its stdin closed already (a watch group ended by another's outcome, in `started` or meanwhile)
        with contextlib.suppress(BrokenPipeError, OSError, ValueError):
            proc.stdin.write(line)
            proc.stdin.flush()
            if not command.held:
                proc.stdin.close()
        try:
            proc.wait(timeout=timeout)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait()
            raise LaneError(f"{ctx.TOOL} {command.argv[0]} on {target.label} did not finish within {timeout:g} s "
                            "(stopped here; it may have stopped there too)") from None
    finally:
        with contextlib.suppress(BrokenPipeError, OSError, ValueError):
            if proc.stdin and not proc.stdin.closed:
                proc.stdin.close()
        for reader in readers:
            reader.join(timeout=5)
        CURRENT.remove(proc)
    stopped_with(proc)
    answer = Answer(proc.returncode, "".join(out), trailer[-1] if trailer else None, "".join(err))
    if answer.trailer is None:
        raise reached_nothing(target, argv, answer)
    if answer.refused == "interface":
        theirs = answer.trailer.get("theirs")
        lower = target.label if isinstance(theirs, int) and theirs < FORWARD_INTERFACE else "this machine"
        raise LaneError(f"{target.label} speaks forwarding interface {theirs}, this machine {FORWARD_INTERFACE}: sync "
                        f"the mux component on {lower} (installer/sync.py install --yes --skip-dependency-install "
                        "there); nothing was done there")
    return answer


def reached_nothing(target: Target, argv: list[str], answer: Answer) -> LaneError:
    """Why a forwarded command sent no trailer: SSH failed, zsh or the lane tool is missing there, its lane predates
    forwarding, or it was stopped (a signal, a crash)."""
    detail = " ".join(answer.stderr.split())[-300:]
    if target.local:
        return LaneError(f"{ctx.TOOL} here ended without an answer (exit {answer.code}): {detail or 'no output'}")
    if answer.code == 255:
        return Unreachable(f"{target.label} ({target.ssh_target}) is not reachable over SSH: {detail}; nothing was "
                           "done there")
    if mux_shared.zsh_missing(argv, answer.code):
        return LaneError(f"{mux_shared.zsh_missing_message(target.label, str(target.ssh_target))}; nothing was done "
                         "there")
    if answer.code == 127:
        return LaneError(f"no `lane` on {target.label}'s PATH (exit 127: {detail}): install the mux component there "
                         "(installer/sync.py install --yes); nothing was done there")
    if answer.code == 2 and "invalid choice" in detail and "forwarded" in detail:
        return LaneError(f"the lane on {target.label} predates forwarding: sync the mux component there (installer/"
                         "sync.py install --yes --skip-dependency-install); nothing was done there")
    return LaneError(f"{ctx.TOOL} on {target.label} ended without an answer (exit {answer.code}): "
                     f"{detail or 'no output'}")


# Commands ------------------------------------------------------------------------------------------------


def lane_command(lane: str, record: dict, argv: list[str], *, files: list[dict] | None = None,
                 timeout: float = SHORT_S) -> int:
    """A plain command on one forwarded lane (brief, read, result, put): its output relayed, its records taken (the
    command is its own delivery), its exit code."""
    command = Command(argv, files or [], [lane], {lane: expected(record)})
    answer = call(target_of(record), command, timeout=timeout, relay=True)
    if answer.refused:  # nothing was done there: nothing to take here
        return 1 if answer.refused == "stale" else answer.code or 1
    if answer.code == 0 or answer.trailer:
        apply(answer, command.cursors)
    if answer.code == 0 and argv[:1] == ["brief"]:  # the pointer keeps the brief there (`lane reroute` resends it)
        there = ((answer.trailer or {}).get("records") or {}).get(lane)
        if isinstance(there, dict) and there.get("pane_id") == record.get("pane_id"):
            keep_brief(lane, {key: there[key] for key in BRIEF_KEYS if key in there})
    return answer.code


BRIEF_KEYS = ("brief", "brief_result", "brief_writer")


def brief_fields(value: object) -> dict:
    """The brief fields (BRIEF_KEYS) a restart carries on (`lane reroute`), well formed: the brief and its result
    file (non-empty strings) and whether it writes (a bool, optional); {} for anything else."""
    if not isinstance(value, dict):
        return {}
    brief, result, writes = value.get("brief"), value.get("brief_result"), value.get("brief_writer")
    if not (isinstance(brief, str) and brief and isinstance(result, str) and result):
        return {}
    return {"brief": brief, "brief_result": result, **({"brief_writer": writes} if isinstance(writes, bool) else {})}


def keep_brief(lane: str, fields: dict) -> None:
    """Keep a forwarded lane's brief fields (BRIEF_KEYS) in its pointer here."""
    current = pointer(lane)
    if current is not None and fields:
        with contextlib.suppress(OSError):
            mux_shared.write_json(pointer_path(lane), {**current, **fields})


def brief(args: argparse.Namespace, record: dict) -> int:
    command = Command(["brief", args.lane])
    command.argv += ["--task", command.file(text_file(args.task))]
    for flag, values in (("--writes", args.writes), ("--skill", args.skill), ("--check", args.check),
                         ("--service", args.service)):
        for value in values or []:
            command.argv += [flag, value]
    if args.read_only:
        command.argv.append("--read-only")
    for flag, value in (("--branch", args.branch), ("--forge", args.forge),
                        ("--result", str(args.result) if args.result else None)):
        if value is not None:
            command.argv += [flag, value]
    return lane_command(args.lane, record, command.argv, files=command.files)


def put(lane: str, record: dict, source: Path, name: str | None) -> int:
    """`put`: the local file over stdin (in the envelope) into the lane's directory there; the expected block ID
    guards it."""
    command = Command(["put", lane])
    command.argv += [command.file(binary_file(source, name or source.name)), "--name", name or source.name]
    return lane_command(lane, record, command.argv, files=command.files)


def read(lane: str, record: dict, lines: int | None) -> int:
    return lane_command(lane, record, ["read", lane, *(["--lines", str(lines)] if lines else [])])


def result(lane: str, record: dict, path: Path | None, lines: int) -> int:
    return lane_command(lane, record, ["result", lane, *(["--file", str(path)] if path else []),
                                       "--lines", str(lines)])


def close(name: str, record: dict, args: argparse.Namespace) -> tuple[bool, str | None]:
    """`close` of one forwarded lane on its machine: (closed, why not). A stale pointer (the lane is gone there, or
    the name is another lane's now) is dropped here."""
    argv = ["close", name, "--timeout-min", f"{args.timeout_min:g}"]
    argv += [flag for flag, given in (("--wait", args.wait), ("--force", args.force), ("--cascade", args.cascade)) if given]
    command = Command(argv, lanes=[name], expect={name: expected(record)})
    timeout = SHORT_S + (args.timeout_min * 60 if args.wait else 0)
    answer = call(target_of(record), command, timeout=timeout, relay=True)
    if answer.refused == "stale":
        drop_pointer(name, record)
        return False, (f"{name}: its pointer here was stale (the lane is gone on {record['machine']}, or the name is "
                       "another lane's there): dropped, nothing was closed there")
    if answer.refused:  # nothing was done there (its reason relayed on stderr): nothing to take here
        return False, None
    apply(answer, command.cursors)
    records = (answer.trailer or {}).get("records") or {}
    if answer.code == 0 and records.get(name) is None:
        drop_pointer(name, record)
        return True, None
    return False, None


def status_rows(coordinators: set[str] | None) -> tuple[list[dict], list[str]]:
    """The forwarded lanes' rows, one `status --json` per machine (fan-out), each row marked with its machine;
    (rows, warnings for machines that did not answer). The pointers whose coordinator is one of `coordinators` (the
    caller's pane and the panes of the local lanes its status shows: a sub-coordinator's forwarded lanes too); every
    pointer here for None."""
    groups: dict[str, list[tuple[str, dict]]] = {}
    for lane, record in pointers():
        if coordinators is None or record.get("coordinator") in coordinators:
            groups.setdefault(str(record["machine"]), []).append((lane, record))
    rows: list[dict] = []
    warnings = []
    for label, lanes in sorted(groups.items()):
        command = Command(["status", "--json", "--all"], lanes=[lane for lane, _ in lanes])
        failed = False  # this machine's own answer, never an earlier machine's
        try:
            answer = call(target_of(lanes[0][1]), command, timeout=SHORT_S, relay=False)
            found = json.loads(answer.stdout or "[]")
        except (LaneError, ValueError) as error:
            warnings.append(f"on {label}: {error}")
            found, failed = [], True
        by_name = {row.get("lane"): row for row in found if isinstance(row, dict)}
        for lane, record in lanes:
            row = by_name.get(lane)
            if row is None or row.get("pane_id") != record.get("pane_id"):
                row = {"lane": lane, "pane_id": record.get("pane_id"), "kind": record.get("kind"),
                       "state": "unknown: not listed there (closed, or the name is another lane's: lane close drops "
                                "the pointer)" if not failed else f"unknown: {label} not answering",
                       "marks": [], "warnings": [], "result": None, "result_file": None, "owed": [], "told": None,
                       "jobs": None, "heavy": [], "depth": record.get("depth") or 1, "parent": record.get("parent"),
                       "role": record.get("role"), "route": None, "branch": record.get("branch"),
                       "coordinator": record.get("coordinator"), "orphaned": False, "own_job": None,
                       "situation": None, "last_event": ""}
            armed = any_wait(lane)
            rows.append({**row, "machine": label, "wait_armed": bool(armed or row.get("wait_armed"))})
    return rows, warnings


def checked_lane(lane: str) -> dict | None:
    """The pointer of a lane name; LaneError when a lane of that name also runs here (a conflict a user made), or
    its start record here is a lane mirrored to another machine before forwarding (#220: its route is retired, and
    its pane ID is that machine's, never one to drive here)."""
    record = pointer(lane)
    local = state_dir() / f"{lane}.lane"
    if record is not None and local.exists():
        raise LaneError(f"{lane}: both a lane here and a pointer to {record['machine']}: close one of them")
    if record is None and LANE_NAME.fullmatch(lane or "") and isinstance(
            mirrored := mux_shared.read_json(local), dict) and mirrored.get("machine"):
        raise LaneError(f"{lane}: started on {mirrored['machine']} before remote lanes were forwarded (#220): its "
                        f"route is retired; close it there by hand, then remove its record here ({local})")
    return record


def last_error(answer: Answer) -> str:
    """The target's last error line, without its `lane <command>: ` prefix."""
    lines = [line.strip() for line in answer.stderr.splitlines() if line.strip()]
    if not lines:
        return f"exit {answer.code}"
    words = lines[-1].split(" ", 2)
    shown = words[2] if len(words) == 3 and words[0] in (ctx.TOOL, "lane") and words[1].endswith(":") else lines[-1]
    return shown[:400]


def send(args: argparse.Namespace, record: dict) -> Answer:
    """A forwarded send's submission: `send --no-wait` there against this machine's cursor (its marker and its send
    event come back and are taken here at once: the prompt went in). The wait, if any, is forward_wait's."""
    command = Command(["send", args.lane], lanes=[args.lane], expect={args.lane: expected(record)})
    if args.brief:
        command.argv.append("--brief")
    else:
        command.argv += ["--file", command.file({"name": "prompt.txt", "text": args.text})]
    if args.until_file:
        command.argv += ["--until-file", str(args.until_file)]
    if args.new_result:
        command.argv.append("--new-result")
    command.argv.append("--no-wait")
    answer = call(target_of(record), command, timeout=SHORT_S, relay=False)
    if answer.code == 0:
        apply(answer, command.cursors)
    return answer


@dataclass
class Pending:
    """A delivered outcome's records, taken here once the coordinator has it (apply)."""

    answer: Answer
    shipped: dict
    lanes: list[str]
    record: dict | None = None
    local: bool = False  # a watch's group of this machine's own lanes (its child's `deliveries` are taken too)
    who: str = delivery.assignments.DEFAULT_CALLER  # the caller whose cursors the target sent back

    def take(self) -> None:
        apply(self.answer, self.shipped, skip_events=("armed",))
        deliveries = (self.answer.trailer or {}).get("deliveries")
        if self.local:  # this machine's own lanes, judged in a child: their records and cursors, written here now
            delivery.apply(deliveries)
        else:  # lanes of another machine: their records are written there, this caller's cursors here
            delivery.keep_cursors(deliveries, self.who, self.lanes)
        records = (self.answer.trailer or {}).get("records") or {}
        for lane in self.lanes:
            if lane in records and records[lane] is None and self.record is not None:
                drop_pointer(lane, self.record)  # closed there (close-on-done)

    def announce(self) -> None:
        """The outcome was not delivered: this process's Codex wake fell back to a notification. A watch's local
        child's results are kept `announced` here (delivery.apply), still unread; another machine's lanes keep theirs
        there, and this caller's cursors stay where they were."""
        if self.local:
            delivery.apply((self.answer.trailer or {}).get("deliveries"), announced=True)


def forward_wait(args: argparse.Namespace, record: dict) -> tuple[str, int, Pending | None]:
    """A forwarded lane's wait: `wait --foreground` there (held: it stops when this side goes away), against this
    machine's cursor and never advancing the target's; (its outcome message, its exit code, the records to take once
    delivered)."""
    target = target_of(record)
    who = delivery.caller(getattr(args, "as_name", None))
    argv = ["wait", args.lane, "--foreground", "--no-detach", "--timeout-min", f"{args.timeout_min:g}"]
    if args.until_file:
        argv += ["--until-file", str(args.until_file)]
    if args.close_on_done:
        argv.append("--close-on-done")
    argv += as_caller(who)
    command = Command(argv, lanes=[args.lane], expect={args.lane: expected(record)}, held=True, who=who)
    try:
        answer = call(target, command, timeout=args.timeout_min * 60 + WAIT_SLACK_S, relay=False)
    except LaneError as error:
        return (f"{ctx.TOOL} wait {args.lane} on {target.label}: {error}. Not a lane result: check {target.label}, then "
                f"re-arm with {ctx.TOOL} wait {args.lane}.", 1, None)
    if answer.refused:
        return f"{ctx.TOOL} wait {args.lane}: {last_error(answer)}", 1, None
    ctx.CHECKPOINTED = answer.code == CHECKPOINT_EXIT
    return answer.stdout.rstrip("\n"), answer.code, Pending(answer, command.cursors, [args.lane], record, who=who)


def as_caller(who: str) -> list[str]:
    """The words that name the caller there (no pane variable crosses SSH): its cursor, judged and sent back."""
    return [] if who == delivery.assignments.DEFAULT_CALLER else ["--as", who]


def any_forwarded(lanes: list[str]) -> bool:
    return ctx.FORWARDED is None and any(pointer(lane) is not None for lane in lanes)


def fan_out_watch(lanes: list[str], minutes: float, coalesce: str) -> tuple[str, int, list[Pending]]:
    """A watch over lanes on several machines (D16): one `watch --foreground` per machine, each against this
    machine's cursors and none advancing its target's, this machine's own lanes in a local child the same way. The
    first outcome ends the others (their stdin closes: each stops where it runs); every group that finished with an
    outcome by then is reported, and its records are taken once the message is delivered (the Pending list)."""
    groups: dict[str, tuple[Target, list[str], dict]] = {}
    for lane in lanes:
        record = pointer(lane)
        if record is None:
            target = Target("this machine", ctx.LAUNCHER_BACKEND, None, local=True)
            groups.setdefault("", (target, [], {}))[1].append(lane)
        else:
            entry = groups.setdefault(str(record["machine"]), (target_of(record), [], {}))
            entry[1].append(lane)
            entry[2][lane] = expected(record)
    done: Queue = Queue()
    running: dict[str, subprocess.Popen] = {}
    lock = threading.Lock()
    ending: list[str] = []  # the first group's label, once its outcome ends the others

    def end(proc: subprocess.Popen) -> None:
        with contextlib.suppress(OSError, ValueError):  # its call may be writing or closing that stdin meanwhile
            if proc.stdin and not proc.stdin.closed:
                proc.stdin.close()
        with contextlib.suppress(OSError):
            proc.terminate()

    def one(label: str, target: Target, group: list[str], expect: dict) -> None:
        # Neither the child here nor the target there has a pane variable: each judges by this caller's cursors.
        argv = ["watch", *group, "--foreground", "--timeout-min", f"{minutes:g}", *coalesce.split(),
                *as_caller(ctx.CALLER)]
        command = Command(argv, lanes=group, expect=expect, held=True, who=ctx.CALLER)

        def started(proc: subprocess.Popen) -> None:
            with lock:
                running[label] = proc
                late = bool(ending) and ending[0] != label
            if late:  # spawned after the first outcome: ended at once, never left to run out its timeout
                end(proc)
        try:
            answer = call(target, command, timeout=minutes * 60 + WAIT_SLACK_S, relay=False, started=started)
        except LaneError as error:
            done.put((label, group, None, f"{error}; its lanes ({', '.join(group)}) are not watched", command))
            return
        done.put((label, group, answer, None, command))

    for label, (target, group, expect) in groups.items():
        threading.Thread(target=one, args=(label, target, group, expect), daemon=True).start()
    finished = [done.get()]
    with lock:
        ending.append(finished[0][0])
        others = [proc for label, proc in running.items() if label != finished[0][0]]
    for proc in others:
        end(proc)
    deadline = time.monotonic() + 10
    while len(finished) < len(groups) and time.monotonic() < deadline:
        with contextlib.suppress(Exception):
            finished.append(done.get(timeout=max(0.1, deadline - time.monotonic())))
    messages, pending, code = [], [], None
    rearm: set[str] = set(lanes)  # every name without an outcome that ends its work: one re-arm line for them all
    reporting: list[tuple[int, object]] = []  # (its message's index, its `rearm`) per group that told an outcome
    for label, group, answer, error, command in finished:
        where = label or "this machine"
        if error is not None:
            if answer is None and (label, group) == finished[0][:2]:
                messages.append(f"{ctx.TOOL} watch on {where}: {error}")
                code = 1 if code is None else code
            continue
        if answer is None or answer.trailer is None or answer.refused:
            if answer is not None and answer.refused:
                rearm -= set(group)  # refused there (a stale pointer): never re-armed as it is
                if (label, group) == finished[0][:2]:
                    messages.append(f"{ctx.TOOL} watch on {where}: {last_error(answer)}")
                    code = 1 if code is None else code
            continue
        if answer.code not in (0, 4) and (label, group) != finished[0][:2]:
            continue  # stopped by the first outcome: nothing of it was told, every lane of it re-armed
        kept = answer.trailer.get("rearm")
        if isinstance(kept, list):
            rearm -= set(group) - {str(lane) for lane in kept}
        reporting.append((len(messages), kept))
        messages.append(answer.stdout.rstrip("\n"))
        pending.append(Pending(answer, command.cursors, group, local=not label, who=ctx.CALLER))
        code = answer.code if code is None or code == 0 else code
    # One re-arm line for every group, once each group that told an outcome named its lanes (`rearm`; an older lane
    # there names none: then each group's own line stays as it printed it); none when no group told one.
    if reporting and all(isinstance(kept, list) for _, kept in reporting):
        for index, _ in reporting:
            messages[index] = "\n".join(line for line in messages[index].splitlines() if not line.startswith("Re-arm:"))
        names = [lane for lane in lanes if lane in rearm]
        if names:
            messages.append(f"Re-arm: {ctx.TOOL} watch {' '.join(names)} --timeout-min {minutes:g}{coalesce}")
        else:
            messages.append(f"Re-arm: nothing left to watch (every lane settled or is gone): read the results, then "
                            f"close the accepted lanes ({ctx.TOOL} close <lane>).")
    return "\n".join(message for message in messages if message), code or 0, pending
