"""`lane remote pause|resume|status`: stop any new remote lane from being allocated while the machines are synced
for a protocol change (a cutover, docs/orchestration.md, "Cutover").

The pause is one marker on this machine, state_dir()/.remote-pause/pause.json (a dot directory, as .quota/: never a
lane directory, never listed or removed by prune), holding the reason, who paused (this machine and the coordinator
pane or lane) and the time. It has no expiry: it holds until `lane remote resume` here removes it. While it holds:

- `lane start --machine M` here is refused before anything is resolved or asked over SSH;
- a start another machine forwards here is refused here (the target side) before any login check, worktree or pane.

Nothing else is refused: every command on a lane that exists (read, result, send, wait, watch, close, status) still
runs, so a coordinator drains its remote lanes during the pause, and a local start runs as always. `lane status`
shows a one-line note while it holds. Only a missing marker is no pause: one that is there but cannot be read counts
as a pause (fail closed).

The name `remote` was the retired wire command of mirrored lanes (#220, protocol 6; cli.RETIRED_PROTOCOL): its
calls always named one of its own ops (none of them pause, resume or status) and `--protocol`, so cli tells them
apart and still answers those with protocol 7.
"""
from __future__ import annotations

import argparse
import datetime
import json
import os
import stat
from pathlib import Path

from . import ctx
from .errors import LaneError
from .state import lock_timeout, records_locked, state_dir, write_json


def marker_path() -> Path:
    return state_dir() / ".remote-pause" / "pause.json"


def unreadable(path: Path, problem: str) -> dict:
    """A marker that is there but cannot be read, as a pause (fail closed): its reason names the problem and the fix."""
    return {"reason": f"an unreadable pause marker {path} ({problem}): make it readable, or remove it with "
                      f"`{ctx.TOOL} remote resume` (by hand if that cannot)", "unreadable": problem}


def paused() -> dict | None:
    """The pause marker here, or None when remote starts are not paused. Only a missing marker is no pause: anything
    else that is not a marker `pause` writes (an error reading it or its directory, a dangling link, JSON that is not
    an object with its time) is a pause all the same (unreadable). One read, never an existence check before it: a
    marker removed in between is no pause, never an unreadable one."""
    path = marker_path()
    for _ in range(3):
        try:
            raw = path.read_bytes()
        except FileNotFoundError:
            try:
                found = os.lstat(path)
            except FileNotFoundError:
                return None  # missing (the marker, its directory or the state directory)
            except OSError as error:
                return unreadable(path, error.strerror or type(error).__name__)
            if stat.S_ISLNK(found.st_mode):
                return unreadable(path, "a dangling link")
            continue  # written since the read (a pause just now): read it again
        except OSError as error:  # PermissionError, NotADirectoryError, IsADirectoryError, a link loop (ELOOP)
            return unreadable(path, error.strerror or type(error).__name__)
        try:
            marker = json.loads(raw)
        except ValueError:
            return unreadable(path, "empty" if not raw.strip() else "not JSON")
        if not isinstance(marker, dict) or not isinstance(marker.get("time"), str) or not marker["time"]:
            return unreadable(path, "not a pause marker: no time")
        return marker
    return unreadable(path, "it kept appearing and vanishing")


def who(marker: dict) -> str:
    """Who paused, as the marker records it: the machine and the coordinator lane or pane."""
    parts = []
    if marker.get("lane"):
        parts.append(f"by lane {marker['lane']}")
    elif marker.get("pane"):
        parts.append(f"by pane {marker['pane']}")
    if marker.get("machine"):
        parts.append(f"on {marker['machine']}")
    return " ".join(parts) or "by an unknown caller"


def describe(marker: dict) -> str:
    """One line: since when, by whom and why remote starts are paused."""
    reason = marker.get("reason") or "no reason given"
    since = f" since {marker['time']}" if marker.get("time") else ""
    return f"remote starts paused{since} {who(marker)}: {reason}"


def start_refusal(forwarded_from: str | None, *, fallback: bool = False) -> str | None:
    """Why a remote start is refused here now, or None. `forwarded_from`: the caller's machine of a start forwarded
    here (the target side); None for a `start --machine` on this machine (the coordinator side). `fallback`: asked
    again before a later entry of a role's chain is forwarded (a pause since the first attempt)."""
    if (marker := paused()) is None:
        return None
    if forwarded_from is None:
        done = ("The fallback route was not forwarded" if fallback
                else "Nothing was started or asked over SSH")
        return (f"{describe(marker)}. A pause has no expiry: it lasts until `{ctx.TOOL} remote resume` on this "
                f"machine; lanes that already exist still answer. {done}")
    return (f"this machine has {describe(marker)}. A pause has no expiry: it lasts until `{ctx.TOOL} remote "
            f"resume` on this machine; a start forwarded from {forwarded_from} is refused before anything is made")


def status_note() -> str | None:
    """`lane status`'s one-line note while a pause holds here."""
    if (marker := paused()) is None:
        return None
    return f"note: {describe(marker)}; no expiry: `{ctx.TOOL} remote resume` lifts it"


def build_parser() -> argparse.ArgumentParser:
    from .texts import COMMAND_HELP, tool_words
    parser = argparse.ArgumentParser(prog=f"{ctx.TOOL} remote",
                                     description="Pause or resume new remote lanes on this machine (a cutover).",
                                     epilog=tool_words(COMMAND_HELP["remote"]),
                                     formatter_class=argparse.RawDescriptionHelpFormatter)
    ops = parser.add_subparsers(dest="op", required=True, metavar="<op>")
    pause = ops.add_parser("pause", help="refuse every new remote start here until resumed (no expiry)")
    pause.add_argument("reason", nargs="*", help="why (recorded with who paused and when)")
    ops.add_parser("resume", help="lift this machine's pause")
    shown = ops.add_parser("status", help="print this machine's pause, if any")
    shown.add_argument("--json", action="store_true", help="print the marker as JSON (null: not paused)")
    return parser


def remote_main(argv: list[str]) -> int:
    """`lane remote pause [REASON...] | resume | status [--json]`. Pause and resume hold the state directory lock
    (records_locked) over their read and write, so a resume never removes a pause made after it read."""
    args = build_parser().parse_args(argv)
    if args.op == "status":
        marker = paused()
        if args.json:
            print(json.dumps(marker))
        else:
            print(describe(marker) if marker is not None else "remote starts are not paused on this machine")
        return 0
    from .api import start_role
    # Only a root or a coordinator lane pauses or resumes: a worker lane is refused, as for start.
    sub = start_role(action="pauses or resumes remote starts")
    path = marker_path()
    if args.op == "resume":
        try:
            with records_locked(lock_timeout(), create=False):
                marker = paused()
                if marker is not None:
                    try:
                        path.unlink()
                    except OSError as error:
                        raise LaneError(f"cannot remove the pause marker {path}: {error}; remove it by hand") from None
        except FileNotFoundError:
            if os.path.lexists(path.parent.parent):  # the state directory is there but unusable: never "not paused"
                raise LaneError(f"cannot read the lane state directory {path.parent.parent}; fix it by hand") from None
            marker = None  # no state directory here: nothing was paused
        except OSError as error:
            raise LaneError(f"cannot read the lane state directory {path.parent.parent}: {error}; "
                            "fix it by hand") from None
        print(f"resumed: {describe(marker)} (lifted)" if marker is not None
              else "remote starts were not paused on this machine")
        return 0
    from .forwarding import this_machine
    from .forwarded import coordinator_pane
    marker = {"reason": " ".join(args.reason).strip() or None, "machine": this_machine(), "pane": coordinator_pane(),
              "lane": sub.name if sub is not None else None,
              "time": datetime.datetime.now().astimezone().isoformat(timespec="seconds")}
    try:
        with records_locked(lock_timeout()):
            before = paused()
            path.parent.mkdir(parents=True, exist_ok=True)
            write_json(path, marker)
    except OSError as error:
        raise LaneError(f"cannot write the pause marker {path}: {error}") from None
    if before is not None:
        print(f"replaced: {describe(before)}")
    print(f"paused: {describe(marker)}. No expiry: `{ctx.TOOL} start --machine` here and starts forwarded here are "
          f"refused until `{ctx.TOOL} remote resume`; lanes that already exist still answer")
    return 0
