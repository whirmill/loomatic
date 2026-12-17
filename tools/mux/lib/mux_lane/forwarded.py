"""`lane forwarded`: the target's side of a forwarded command (D16; the caller's side is forwarding.py).

The caller runs `lane forwarded --interface N` here over SSH (or as a child of its own `watch`) and writes one JSON
line on stdin, the envelope: the command's words, this machine's backend for it, who forwards it (its machine, its
coordinator pane and session label, the lane it runs in), the contents of its local files, its cursors (each named
lane's delivery record and the tail of its event log, and the caller's name and its cursor of the lane's assignment
record), the instance each named lane must be and, for a start, the route it resolved and its trust decision. A target speaking another interface refuses before reading anything.

The command then runs here as typed here, with four differences: the coordinator is the envelope's (never a pane
variable: an SSH session has none), the named lanes must be the instances the caller's pointers bind, the legacy
delivery records (state.OVERLAY_SUFFIXES) and quota markers live in a scratch directory seeded with the caller's
cursors, so a forwarded wait never advances this machine's `.sent` or `.seen`, and (interface 2) a wait or watch on a
lane with an assignment record here judges by that record and the caller's cursor from the envelope (its `--as`
name): it writes the record's `delivered` and `failure` here once it printed the outcome, never a cursor
(delivery.commit). The last line of stdout is the trailer (TRAILER + JSON): the scratch records and the new events and
the caller's new cursors (`deliveries`), which the caller applies only once it delivered the outcome, and the identity
of each named lane's record here; it echoes the envelope's nonce, so the caller never takes a trailer-like line the
command printed (a pane's text, a file's). A held command (a wait, a watch, a send that waits) stops when its stdin
closes: the caller went away.
"""
from __future__ import annotations

import base64
import binascii
import contextlib
import json
import os
import re
import shutil
import signal
import sys
import tempfile
import threading
import types
from collections.abc import Callable
from dataclasses import dataclass, field
from pathlib import Path

from mux_shared import read_json

from . import ctx
from .config import FORWARD_INTERFACE, LANE_NAME
from .ledger import events, last_seq
from .routing import table_path
from .state import same_identity, start_record, state_dir, state_path

TRAILER = "\x1elane-forwarded "  # the trailer's prefix: a record separator no command prints
FILE_MARK = "\x00file:"  # an argv word standing for the envelope's file N (no real argument holds a NUL)
ENVELOPE_MAX = 8 << 20  # bytes of one envelope line: a brief, a prompt file or a `put` source (PUT_MAX) and cursors
# The commands a caller forwards here (forwarding.FORWARDED_COMMANDS).
COMMANDS = frozenset({"start", "brief", "send", "wait", "watch", "read", "result", "close", "status", "put",
                      "history"})
NONCE = re.compile(r"[0-9a-f]{32}")  # an envelope's per-call token (forwarding.call: secrets.token_hex(16))
SEEN_DIGEST = re.compile(r"[0-9a-f]{64}")  # a `.seen` marker: the delivered result file's sha256
REFUSED_EXIT = 2  # an envelope refused before the command ran (interface, stale instance, invalid envelope)


@dataclass
class Envelope:
    """A forwarded command's envelope (forwarding.envelope builds it)."""

    argv: list[str]
    backend: str | None
    caller: dict
    files: list[dict] = field(default_factory=list)
    cursors: dict = field(default_factory=dict)
    expect: dict = field(default_factory=dict)
    start: dict = field(default_factory=dict)
    held: bool = False
    nonce: str | None = None  # the caller's per-call token, echoed in the trailer (forwarding.call)
    local: bool = False  # a watch's group of this machine's own lanes (forwarding.fan_out_watch): judged by their records

    @property
    def machine(self) -> str:
        """The caller's machine, as this target names it in messages."""
        return str(self.caller.get("machine") or "the coordinator's machine")

    @property
    def coordinator(self) -> str | None:
        pane = self.caller.get("pane")
        return pane if isinstance(pane, str) and pane else None


def forwarded() -> Envelope | None:
    """This process's envelope: it runs a command another machine forwarded here."""
    return ctx.FORWARDED if isinstance(ctx.FORWARDED, Envelope) else None


def trailer(data: dict) -> None:
    """The trailer line, with the envelope's nonce once one was read: the caller takes only the trailer that echoes
    its own (a line the command printed that looks like one, from a pane or a file, never counts)."""
    if (envelope := forwarded()) is not None and envelope.nonce:
        data = {**data, "nonce": envelope.nonce}
    print(TRAILER + json.dumps(data, ensure_ascii=False, separators=(",", ":")), flush=True)


def refuse(error: str, message: str, **fields: object) -> int:
    print(f"lane forwarded: {message}", file=sys.stderr, flush=True)
    trailer({"interface": FORWARD_INTERFACE, "error": error, "message": message, **fields})
    return REFUSED_EXIT


def read_line(fd: int, bound: int) -> bytes:
    """The envelope line from `fd`, read without a buffer of its own (the caller writes nothing after it: what
    follows is the held stdin the stop watch reads with os.read)."""
    data = bytearray()
    while len(data) <= bound and not data.endswith(b"\n"):
        chunk = os.read(fd, 1 << 16)
        if not chunk:
            break
        data += chunk
    return bytes(data)


def read_envelope(raw: bytes) -> Envelope:
    """The envelope line; ValueError naming what is wrong with it."""
    if not raw or len(raw) > ENVELOPE_MAX or not raw.endswith(b"\n"):
        raise ValueError("no complete envelope line on stdin (or one above the bound)")
    data = json.loads(raw)
    if not isinstance(data, dict):
        raise ValueError("the envelope is not an object")
    argv = data.get("argv")
    if not (isinstance(argv, list) and argv and all(isinstance(word, str) for word in argv)):
        raise ValueError("the envelope names no command")
    if argv[0] not in COMMANDS:
        raise ValueError(f"{argv[0]!r} is not a forwarded command")
    backend = data.get("backend")
    if backend not in (None, "rex", "herdr"):
        raise ValueError(f"unknown backend {backend!r}")
    parts = {name: data.get(name) or {} for name in ("caller", "cursors", "expect", "start")}
    if not all(isinstance(value, dict) for value in parts.values()):
        raise ValueError("caller, cursors, expect and start must be objects")
    files = data.get("files") or []
    if not (isinstance(files, list) and all(isinstance(item, dict) for item in files)):
        raise ValueError("files must be a list of objects")
    bad = [lane for lane in [*parts["cursors"], *parts["expect"]] if not LANE_NAME.fullmatch(lane)]
    if bad:
        raise ValueError(f"not lane names: {', '.join(bad)}")
    nonce = data.get("nonce")
    if not (isinstance(nonce, str) and NONCE.fullmatch(nonce)):
        raise ValueError("the envelope carries no valid nonce")
    return Envelope(argv, backend, parts["caller"], files, parts["cursors"], parts["expect"], parts["start"],
                    bool(data.get("held")), nonce, local=data.get("local") is True)


def materialize(envelope: Envelope, scratch: Path) -> list[str]:
    """The command's words with each file mark replaced by a scratch file holding the caller's file."""
    paths: list[str] = []
    for index, item in enumerate(envelope.files):
        name = Path(str(item.get("name") or "")).name
        if name in ("", ".", ".."):  # a file name, never a directory's
            name = f"file{index}"
        directory = scratch / f"file{index}"
        directory.mkdir(mode=0o700)
        path = directory / name
        if isinstance(item.get("b64"), str):
            try:
                path.write_bytes(base64.b64decode(item["b64"], validate=True))
            except binascii.Error as error:
                raise ValueError(f"file {index}: {error}") from None
        elif isinstance(item.get("text"), str):
            path.write_text(item["text"], encoding="utf-8")
        else:
            raise ValueError(f"file {index} has no content")
        paths.append(str(path))
    words = []
    for word in envelope.argv:
        if word.startswith(FILE_MARK):
            index = int(word[len(FILE_MARK):])
            if not 0 <= index < len(paths):
                raise ValueError(f"argv names file {index}, the envelope has {len(paths)}")
            word = paths[index]
        words.append(word)
    return words


def seed(envelope: Envelope) -> dict[str, int]:
    """The caller's cursors in the scratch directory: each lane's `.sent` and its event log's tail. The last seq
    seeded per lane: the events above it are the ones this command adds."""
    seeded = {}
    for lane, cursor in envelope.cursors.items():
        if not isinstance(cursor, dict):
            continue
        if isinstance(cursor.get("sent"), dict):
            state_path(lane, ".sent").write_text(json.dumps(cursor["sent"]))
        events = [line for line in cursor.get("events") or [] if isinstance(line, str) and "\n" not in line]
        if events:
            state_path(lane, ".events").write_text("".join(line + "\n" for line in events))
        seeded[lane] = last_seq(state_path(lane, ".events"))
    return seeded


def stale(envelope: Envelope) -> list[str]:
    """The named lanes whose record here is not the instance the caller's pointer binds."""
    found = []
    for lane, expected in envelope.expect.items():
        record = start_record(lane)
        if not isinstance(expected, dict) or not same_identity(record, expected):
            there = (f"pane {record.get('pane_id')}" if record else "no lane of that name")
            found.append(f"{lane} (your pointer: pane {expected.get('pane_id') if isinstance(expected, dict) else '?'}; "
                         f"here: {there})")
    return found


def identity(lane: str) -> dict | None:
    """What the caller's pointer keeps of this machine's record of `lane`; None without one."""
    record = start_record(lane)
    if not record or not record.get("pane_id"):
        return None
    keys = ("pane_id", "generation", "started", "kind", "cwd", "role", "depth", "parent", "orchestrate",
            "workspace_id", "backend", "model", "effort", "coordinator", "branch",
            # what `lane reroute` reads there (rerouting.py): the chain entry taken, the brief and its result file
            "route", "brief", "brief_result", "brief_writer")
    return {key: record[key] for key in keys if key in record}


def collect(envelope: Envelope, seeded: dict[str, int], lanes: list[str]) -> dict:
    """The trailer's cursors (each lane's scratch `.sent`, None when the command removed it, and its new events), the
    named lanes' records and the quota markers the command set."""
    cursors = {}
    for lane in dict.fromkeys([*envelope.cursors, *lanes]):
        if not LANE_NAME.fullmatch(lane):
            continue
        floor = seeded.get(lane, 0)
        cursors[lane] = {"sent": read_json(state_path(lane, ".sent")),
                         "events": [row for row in events(lane) if isinstance(row.get("seq"), int)
                                    and row["seq"] > floor]}
        with contextlib.suppress(OSError):  # the result the command delivered (a watch's local group: forwarding.apply)
            if SEEN_DIGEST.fullmatch(seen := state_path(lane, ".seen").read_text().strip()):
                cursors[lane]["seen"] = seen
    quota = []
    directory = (ctx.OVERLAY or Path("/nonexistent")) / ".quota"
    with contextlib.suppress(OSError):
        for path in sorted(directory.glob("*.json")):
            if isinstance(marker := read_json(path), dict):
                quota.append(marker)
    return {"cursors": cursors, "records": {lane: identity(lane) for lane in lanes}, "quota": quota}


def named_lanes(envelope: Envelope) -> list[str]:
    """The lanes the command names: those whose instance the caller expects, else a start's new lane."""
    if envelope.expect:
        return list(envelope.expect)
    if envelope.argv[0] == "start" and len(envelope.argv) > 1 and LANE_NAME.fullmatch(envelope.argv[1]):
        return [envelope.argv[1]]
    return []


def watch_stdin() -> None:
    """A held command: stop this process (its own stop path) once the caller's end of stdin closes."""
    def follow() -> None:
        with contextlib.suppress(OSError):
            while os.read(0, 4096):  # unbuffered: a daemon thread never holds stdin's lock at shutdown
                pass
        os.kill(os.getpid(), signal.SIGTERM)
    threading.Thread(target=follow, daemon=True, name="forwarded-stdin").start()


def forwarded_main(interface: int, run: Callable[[list[str]], int]) -> int:
    """`lane forwarded --interface N`: the forwarded command's exit code; its trailer last on stdout."""
    if interface != FORWARD_INTERFACE:
        return refuse("interface", f"this machine's lane speaks forwarding interface {FORWARD_INTERFACE}, the caller "
                      f"{interface}: sync the mux component on the machine with the lower number (installer/sync.py "
                      "install --yes --skip-dependency-install there); nothing was done here",
                      theirs=FORWARD_INTERFACE)
    try:
        envelope = read_envelope(read_line(0, ENVELOPE_MAX))
    except ValueError as error:
        return refuse("envelope", f"invalid envelope: {error}; nothing was done here")
    ctx.FORWARDED = envelope
    if envelope.backend:
        ctx.LAUNCHER_BACKEND = envelope.backend
    base = state_dir() / ".forwarded"
    base.mkdir(parents=True, exist_ok=True)
    scratch = Path(tempfile.mkdtemp(prefix="cmd-", dir=base))
    overlay = scratch / "state"
    overlay.mkdir(mode=0o700)
    try:
        if found := stale(envelope):
            return refuse("stale", f"not the lane your pointer binds: {'; '.join(found)}. The name was closed or "
                          "reused there: nothing was done here (lane close drops your stale pointer)",
                          lanes=[item.split(" ", 1)[0] for item in found])
        try:
            argv = materialize(envelope, scratch)
        except (ValueError, OSError) as error:
            return refuse("envelope", f"invalid envelope: {error}; nothing was done here")
        ctx.OVERLAY = overlay
        seeded = seed(envelope)
        lanes = named_lanes(envelope)
        if envelope.held:
            ctx.AT_STOP.append(lambda: cleanup(scratch, lanes))  # a stopped wait exits without the finally below
            for signum in (signal.SIGTERM, signal.SIGHUP, signal.SIGINT):  # until the wait installs its own
                signal.signal(signum, stopped_early)
            # Where the lane guard and `status` here see the wait (the forwarded one's own `.pid` is a scratch one).
            for lane in lanes:
                with contextlib.suppress(OSError):
                    marker = state_path(lane, ".remote-pid")
                    marker.parent.mkdir(parents=True, exist_ok=True)
                    marker.write_text(json.dumps({"pid": os.getpid(), "lane": lane}))
            watch_stdin()
        code = 1
        ctx.FORWARD_RESULT = {}
        try:
            code = run(argv)
        finally:
            trailer({"interface": FORWARD_INTERFACE, "code": code, **ctx.FORWARD_RESULT,
                     **collect(envelope, seeded, lanes)})
        return code
    finally:
        ctx.OVERLAY = None
        cleanup(scratch, named_lanes(envelope) if envelope.held else [])


def stopped_early(signum: int, _frame: object) -> None:
    """A held command stopped before its wait or watch armed its own stop path: clean up and end. A second stop
    signal (the caller's and its group's arrive together) never interrupts the cleanup."""
    for other in (signal.SIGTERM, signal.SIGHUP, signal.SIGINT):
        signal.signal(other, signal.SIG_IGN)
    ctx.run_at_stop()
    os._exit(128 + signum)


def cleanup(scratch: Path, lanes: list[str]) -> None:
    """A forwarded command's end: its scratch directory, and the `.remote-pid` markers that still name it."""
    shutil.rmtree(scratch, ignore_errors=True)
    for lane in lanes:
        with contextlib.suppress(OSError, ValueError, AttributeError):
            marker = state_path(lane, ".remote-pid")
            if json.loads(marker.read_text()).get("pid") == os.getpid():
                marker.unlink()


def forwarded_route(args, envelope: Envelope) -> None:
    """A forwarded start's route as the coordinator resolved it: its role label and chain entry for the record, and what
    this machine's billing check needs (its own table, whether the role had a table route, the explicit flags)."""
    from .config import ROLES
    from .errors import LaneError
    route = envelope.start
    role = route.get("role")
    if role is not None and role not in ROLES:  # the coordinator's argparse knows only these
        raise LaneError(f"the forwarded start names an unknown role {role!r} (known: {', '.join(ROLES)}); nothing was "
                        "started here")
    args.role = role
    args.route_plan = None
    if (parent := forwarded_parent(envelope)) is not None:
        ctx.SUB = parent
    if isinstance(route.get("taken"), dict):  # the chain entry the coordinator took, for this record
        args.route_taken = route["taken"]
    elif isinstance(route.get("fallback_from"), dict):  # a coordinator from before the route chains (#221)
        from .results import route_of
        args.route_taken = route_of({"fallback": route["fallback_from"]})
    from .forwarding import brief_fields
    args.keep_brief = brief_fields(route.get("brief")) or None  # `lane reroute`'s brief, for the new record here
    if args.role is not None:
        explicit = tuple(str(item) for item in route.get("explicit") or [])
        # Fails closed: only a coordinator that says the role had a table route makes it a routed one (a listed
        # metered route needs it); a missing or malformed field is an unrouted role.
        args.billing_plan = types.SimpleNamespace(path=table_path(), routed=route.get("routed") is True,
                                                  explicit=explicit)


def forwarded_parent(envelope: Envelope):
    """The coordinator lane a forwarded start runs for (D3): the parent's identity its machine validated (its name,
    machine and start identity) and depth, as an api.Sub whose pane is the envelope's coordinator; None for a root's
    start. LaneError for a parent that is not whole: nothing is started for it."""
    from .api import Sub
    from .errors import LaneError
    parent = envelope.start.get("parent")
    caller_lane = envelope.caller.get("lane")
    if parent is None:
        if caller_lane is not None:  # a coordinator lane forwards its own lane as the parent: never one without it
            raise LaneError(f"the forwarded start comes from lane {caller_lane!r} but names no parent lane; nothing "
                            "was started here")
        return None
    name, depth = parent.get("name") if isinstance(parent, dict) else None, parent.get("depth") if isinstance(
        parent, dict) else None
    generation = parent.get("generation") if isinstance(parent, dict) else None
    if (not isinstance(name, str) or not LANE_NAME.fullmatch(name) or type(depth) is not int or depth < 1
            or not isinstance(generation, str) or not generation or envelope.coordinator is None):
        raise LaneError(f"the forwarded start names an invalid parent lane ({parent!r}); nothing was started here")
    if caller_lane != name:
        raise LaneError(f"the forwarded start names parent lane {name!r} but comes from "
                        f"{'lane ' + repr(caller_lane) if caller_lane is not None else 'no lane'}; nothing was started "
                        "here")
    return Sub(name, envelope.coordinator, False, None, depth)


def parent_fields(envelope: Envelope | None) -> dict:
    """A forwarded child's record fields beyond depth and parent: where its parent runs and which start of it."""
    parent = envelope.start.get("parent") if envelope is not None else None
    if not isinstance(parent, dict):
        return {}
    return {"parent_machine": envelope.machine, "parent_generation": parent.get("generation")}
