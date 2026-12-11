#!/usr/bin/env python3
"""Herdr plugin hook: tell the user when a lane needs its coordinator and nobody waits on it,
or when a herdr-service pane goes away without `herdr-service stop`.

Runs with the event in HERDR_PLUGIN_EVENT_JSON. A lane is a pane that `herdr-lane start`
recorded on this machine: its start record (a lane started here) or its mirror record (a lane
started from another machine, which then names that machine's label for it) names the pane,
or, failing that, the pane carries the lane's name as label. Start records of lanes on other
machines are skipped: their pane IDs belong to another server.

On `pane.agent_status_changed`, when no herdr-lane wait is armed on the lane (its `.pid` or
`.watch` here, or the remote watch's `.remote-pid`, names a live herdr-lane wait on that lane):
- `blocked` (an approval or question dialog): a notification naming the lane and the commands
  to read and re-arm it (with `herdr --machine <label>` for a lane started elsewhere);
- `idle` or `done` with a fresh final RESULT: line in the lane's recorded result file (written
  after the last send): "a result nobody is waiting for", once per result (`<lane>.announced` keeps
  its digest; never `<lane>.seen`, which says a wait or watch delivered it to the coordinator: a
  notification reaches the user, not the coordinator, so the next watch still reports it).
An armed wait handles both itself. Events fire on transitions, so one blocked spell notifies once.

When the pane that changed is the recorded coordinator of lanes (start records here, those of
lanes on other machines included; a mirror's coordinator lives on another server) and turns
`idle` or `done`, it looks at those lanes: one with no armed wait that is `working` or `blocked`,
or settled with a fresh RESULT: line no wait or watch delivered (announced or not), needs a wait
that nothing will arm, since the coordinator wakes only when its own wait or watch exits. A lane on
another machine is asked nothing (its state lives there): unless a wait delivered its result since
the last send (its local copy `<lane>.result.md` is newer), it is named as "state not known here". To spare a
coordinator that arms its watch as the turn's last action, it re-checks after a short settle
(HERDR_LANEGUARD_SETTLE_S, default 3 s, at most 5), stays silent if the coordinator works again
meanwhile, and then notifies once with the lanes and `herdr-lane watch <lanes...>`. One idle
spell notifies once: `.laneguard-idle-<pane>` here records it, removed when the coordinator
works again (any other state) or a check finds nothing to tell.

On `pane.exited` and `pane.closed` it hands a herdr-service pane to `herdr-service closed`
(which stays quiet for a deliberate stop or an exit it already reported, and otherwise
notifies with the restart command), and when the pane was the coordinator of recorded lanes,
it notifies once with their names (both events fire for one pane). Silent on any failure.

The multiplexer calls (an agent's state, a pane's label, the notification, the read command and the
command name in hints) go through MUX, Herdr here, so the decisions below stay apart from the multiplexer (the
retired Rex lane guard ran them on Rex with its own MUX; Rex has no server hook on a block's state, so on Rex the
armed waits and watches cover these notices: docs/mux.md, capability table).

Lane state (the state directory, start and mirror records, the lane-name pattern) and atomic writes come from
the lane engine (mux_lane) and mux_shared, the mux component's library that the installed herdr-lane runs
(~/.local/lib/mux). Without them (laneguard is
installed on its own path, ~/.local/share/herdr/plugins) the FALLBACK_* mirrors below keep lane notices
working, a recorded wait counts as armed and no result is announced.
"""
from __future__ import annotations

import sys

# On a Python older than 3.11 (macOS's /usr/bin/python3 is 3.9) run again on the one the Loomatic bootstrap
# recorded, or stop with one line naming the fix. So this file must keep parsing there (no `match` statement).
if sys.version_info < (3, 11):
    import os
    _RECORDED = os.path.expanduser("~/.local/lib/loomatic/python3")
    _USABLE = os.path.isfile(_RECORDED) and os.access(_RECORDED, os.X_OK)
    if _USABLE and "LOOMATIC_PYTHON_REEXEC" not in os.environ:
        os.environ["LOOMATIC_PYTHON_REEXEC"] = "1"  # once: a 3.11+ clears it below, an old one (any pid) stops here
        os.execv(_RECORDED, [_RECORDED, os.path.abspath(__file__), *sys.argv[1:]])
    sys.exit(f"{os.path.basename(__file__)}: needs Python 3.11+, not {sys.version.split()[0]} ({sys.executable}), "
             + (f"and the one recorded at {_RECORDED} is not 3.11+ either" if _USABLE
                else f"and none is recorded at {_RECORDED}") + ": rerun the Loomatic bootstrap with Python 3.11+")
else:  # a launcher this one execs (mux -> herdr-*) checks its own interpreter again
    import os
    os.environ.pop("LOOMATIC_PYTHON_REEXEC", None)

import contextlib
import functools
import hashlib
import importlib
import importlib.util
import json
import os
import re
import shutil
import subprocess
import tempfile
import time
from pathlib import Path

SETTLED = ("idle", "done")
# Mirrors of mux_lane.config.LANE_NAME, mux_lane.state.state_dir and lane_records, used only without the
# package; scripts/test_herdr_laneguard.py keeps them equal to their source.
FALLBACK_LANE_NAME = re.compile(r"[a-z][a-z0-9_-]{0,31}")


def fallback_state_dir() -> Path:
    return Path(os.environ.get("XDG_STATE_HOME") or Path.home() / ".local/state") / "herdr-lane"


def fallback_lane_records(suffix: str) -> list[tuple[str, dict]]:
    rows = []
    for path in sorted(fallback_state_dir().glob(f"*{suffix}")):
        with contextlib.suppress(OSError, ValueError):
            data = json.loads(path.read_text())
            if isinstance(data, dict):
                rows.append((path.name.removesuffix(suffix), data))
    return rows


def herdr(*args: str) -> dict:
    """A Herdr call's result; autoname's herdr() is the same (it runs without the Herdr library)."""
    binary = os.environ.get("HERDR_BIN_PATH") or "herdr"
    result = subprocess.run([binary, *args], capture_output=True, text=True, timeout=10)
    value = json.loads(result.stdout) if result.returncode == 0 and result.stdout.strip() else {}
    found = value.get("result") if isinstance(value, dict) else None
    return found if isinstance(found, dict) else {}


class HerdrMux:
    """The Herdr calls laneguard makes (a multiplexer seam: the decisions never call Herdr directly)."""

    tool = "herdr-lane"  # the command in hints

    def status(self, name: str) -> str | None:
        """The agent state of a lane (by name) or pane (by ID), None when Herdr does not know it."""
        agent = herdr("agent", "get", name).get("agent")
        return agent.get("agent_status") if isinstance(agent, dict) else None

    def lane_status(self, lane: str, record: dict) -> str | None:
        """A lane's agent state: by its name, else by its recorded pane."""
        return self.status(lane) or (self.status(record["pane_id"]) if record.get("pane_id") else None)

    def label(self, pane_id: str) -> str | None:
        return (herdr("pane", "get", pane_id).get("pane") or {}).get("label")

    def notify(self, title: str, body: str) -> None:
        subprocess.run([os.environ.get("HERDR_BIN_PATH") or "herdr", "notification", "show", title,
                        "--body", body, "--sound", "request"], capture_output=True, timeout=10)

    def read_command(self, lane: str, label: str | None) -> str:
        """The command that reads a lane's pane (`label`: the machine of a lane started elsewhere)."""
        on = f" --machine {label}" if label else ""
        return f"herdr{on} agent read {lane} --source recent-unwrapped"


MUX = HerdrMux()


def notify(title: str, body: str) -> None:
    MUX.notify(title, body)


@functools.cache
def herdr_lib_dir() -> str | None:
    """The directory holding the lane engine (mux_lane) and mux_shared: where it is importable already (a caller
    put it on sys.path), else the library the installed herdr-lane runs (HERDR_LANE_BIN
    overrides): ~/.local/lib/mux beside ~/.local/bin, or mux/lib beside the repository's herdr/bin; put on
    sys.path; None when it is not installed."""
    with contextlib.suppress(ImportError, ValueError):
        spec = importlib.util.find_spec("mux_lane")
        if spec is not None and spec.submodule_search_locations:
            lib = str(Path(list(spec.submodule_search_locations)[0]).parent)
            if lib not in sys.path:
                sys.path.insert(0, lib)
            return lib
    for candidate in (os.environ.get("HERDR_LANE_BIN"), shutil.which("herdr-lane"),
                      str(Path.home() / ".local/bin/herdr-lane")):
        if not candidate or not Path(candidate).is_file():
            continue
        root = Path(candidate).resolve().parent.parent
        for lib in (root / "lib/mux", root.parent / "mux/lib"):
            if (lib / "mux_lane").is_dir():
                sys.dont_write_bytecode = True  # no __pycache__ in the repository or the installed copy
                if str(lib) not in sys.path:
                    sys.path.insert(0, str(lib))
                return str(lib)
    return None


def herdr_lib(module: str):
    """A module of that directory (`mux_shared`, `mux_lane.state`...), or None without it."""
    return importlib.import_module(module) if herdr_lib_dir() else None


def lane_name() -> re.Pattern[str]:
    config = herdr_lib("mux_lane.config")
    return config.LANE_NAME if config else FALLBACK_LANE_NAME


def state_dir() -> Path:
    state = herdr_lib("mux_lane.state")
    return state.state_dir() if state else fallback_state_dir()


def lane_records(suffix: str = ".lane") -> list[tuple[str, dict]]:
    """Every start record here (or every mirror record, suffix ".mirror"): (lane, record)."""
    state = herdr_lib("mux_lane.state")
    return state.lane_records(suffix) if state else fallback_lane_records(suffix)


def write_marker(path: Path, text: str) -> None:
    """Write one of laneguard's state files: atomically with mux_shared, else a plain write."""
    shared = herdr_lib("mux_shared")
    if shared:
        shared.replace_file(path, text)
    else:
        path.write_text(text)


def records() -> list[tuple[str, dict, bool]]:
    """(lane, record, is_mirror) for every lane whose pane lives on this machine's server."""
    return [*((lane, data, False) for lane, data in lane_records(".lane")
              if not data.get("machine")),  # a start record of a lane on another machine
            *((lane, data, True) for lane, data in lane_records(".mirror"))]


def lane_for(pane_id: str, label: str | None) -> tuple[str, dict, bool] | None:
    """The recorded lane this pane belongs to: by its record's pane first, then by the pane's label."""
    rows = records()
    for row in rows:
        if row[1].get("pane_id") == pane_id:
            return row
    if label and lane_name().fullmatch(label):
        return next((row for row in rows if row[0] == label), None)
    return None


def wait_armed(lane: str) -> bool:
    """A pid file here (the coordinator's wait or `herdr-lane watch`, or a remote lane's watch) names a live
    wait on this lane."""
    processes = herdr_lib("mux_lane.processes")
    for suffix in (".pid", ".watch", ".remote-pid"):
        try:
            record = json.loads((state_dir() / f"{lane}{suffix}").read_text())
        except (OSError, ValueError):
            continue
        pid = record.get("pid") if isinstance(record, dict) else record
        if not isinstance(pid, int):
            continue
        command = subprocess.run(["ps", "-ww", "-o", "command=", "-p", str(pid)], capture_output=True, text=True,
                                 timeout=10).stdout
        if processes is None or processes.waits_on(command, lane):
            return True  # without herdr-lane's rules a recorded wait counts as armed
    return False


def commands(lane: str, record: dict, mirror: bool) -> tuple[str, str]:
    """(where it runs, the read command) as the coordinator types them."""
    label = record.get("machine") if mirror else None
    where = f" on {label} (coordinator: {record.get('coordinator_host') or 'another machine'})" if label else ""
    return where, MUX.read_command(lane, label)


def fresh_result(lane: str, record: dict, mirror: bool,
                 markers: tuple[str, ...] = (".seen",)) -> tuple[str, str] | None:
    """(RESULT: line, file digest) when the lane's result file ends with a fresh RESULT: line whose digest
    none of `markers` holds: `.seen`, a wait or watch delivered it; `.announced`, this hook told the user."""
    result_file = record.get("result_file")
    if not result_file:
        return None
    state, results = herdr_lib("mux_lane.state"), herdr_lib("mux_lane.results")
    if state is None or results is None:
        return None
    path = Path(result_file).expanduser()
    marker = record.get("marker") if mirror else state.sent_marker(lane)
    line = results.result_line(path, marker if isinstance(marker, dict) else {"time": 0.0})
    if not line:
        return None
    # `.seen`: the digest of the last result a wait or watch delivered (herdr-lane writes it, so a wait
    # that ended a moment before this hook looked is no "unread" result); `.announced`: this hook's own. Both
    # count only when marked after the last send: an earlier send's identical result (a bare "RESULT: done")
    # is not this one.
    digest = hashlib.sha256(path.read_bytes()).hexdigest()
    sent = float((marker if isinstance(marker, dict) else {}).get("time") or 0)
    for suffix in markers:
        with contextlib.suppress(OSError):
            held = state_dir() / f"{lane}{suffix}"
            if held.read_text().strip() == digest and held.stat().st_mtime >= sent:
                return None
    return line, digest


def unread_result(lane: str, record: dict, mirror: bool) -> None:
    """A settled lane whose result file ends with a fresh RESULT: line nobody waits for: tell the user once.
    Recorded as announced, not delivered: the coordinator was told nothing, so its next watch reports it."""
    found = fresh_result(lane, record, mirror, (".seen", ".announced"))
    if not found:
        return
    line, digest = found
    result_file = record["result_file"]
    write_marker(state_dir() / f"{lane}.announced", digest)
    where, read = commands(lane, record, mirror)
    notify(f"Lane {lane} has a result nobody is waiting for",
           f"{result_file}{where} ends with {line[:160]!r} and no {MUX.tool} wait is armed. Read it, then "
           f"{MUX.tool} status on the coordinator's machine; send a follow-up or {MUX.tool} close {lane}. "
           f"Pane: {read}.")


def spell_file(pane_id: str) -> Path:
    """laneguard's record that it told about this coordinator pane's current idle spell."""
    return state_dir() / f".laneguard-idle-{re.sub(r'[^A-Za-z0-9_.-]', '_', pane_id)}"


def agent_status(name: str) -> str | None:
    """The agent state of a lane (by name) or pane (by ID), None when its multiplexer does not know it."""
    return MUX.status(name)


def unwaited_lanes(pane_id: str) -> list[tuple[str, str]]:
    """(lane, why) for each lane this coordinator pane started that needs a wait and has none armed."""
    found = []
    for lane, record in lane_records(".lane"):
        if record.get("coordinator") != pane_id or not lane_name().fullmatch(lane) or wait_armed(lane):
            continue
        if record.get("machine"):  # its agent and result file live on that machine
            copy, state = state_dir() / f"{lane}.result.md", herdr_lib("mux_lane.state")
            with contextlib.suppress(OSError):
                if copy.stat().st_mtime >= float((state.sent_marker(lane) if state else {}).get("time") or 0):
                    continue  # a wait delivered its result since the last send
            found.append((lane, f"on {record['machine']}, state not known here"))
            continue
        state = MUX.lane_status(lane, record)
        if state in ("working", "blocked"):
            found.append((lane, state))
        elif state in SETTLED and fresh_result(lane, record, False):
            found.append((lane, f"{state}, result unread"))
    return found


def claim_spell(pane_id: str, lanes: list[str]) -> bool:
    """Record this idle spell atomically; False when another run of this hook already did."""
    spell = spell_file(pane_id)
    with tempfile.NamedTemporaryFile("w", dir=spell.parent, prefix=".laneguard-tmp-", delete=False) as handle:
        handle.write(json.dumps({"time": time.time(), "lanes": lanes}))
    try:
        os.link(handle.name, spell)  # never replaces: the first run of the spell wins
        return True
    except FileExistsError:
        return False
    finally:
        os.unlink(handle.name)


def settle_s(value: str | None = None) -> float:
    """The re-check delay before a lane or coordinator notice: the value in seconds (default: LANE_GUARD_SETTLE_S,
    then HERDR_LANEGUARD_SETTLE_S, the neutral name first; else 3), at most 5."""
    if value is None:
        value = os.environ.get("LANE_GUARD_SETTLE_S") or os.environ.get("HERDR_LANEGUARD_SETTLE_S")
    try:
        return min(max(float(value or 3), 0.0), 5.0)
    except ValueError:
        return 3.0


def coordinator_idle(pane_id: str) -> None:
    """A coordinator pane settled while lanes it started need a wait nobody armed: tell once per idle spell."""
    if idle_check(pane_id):
        time.sleep(settle_s())
        idle_notify(pane_id)


def idle_check(pane_id: str) -> bool:
    """Whether a settled coordinator pane has lanes to tell about (re-check after the settle: idle_notify).
    A spell told already ends here once nothing is left to tell."""
    spell = spell_file(pane_id)
    if spell.exists():  # told already in this spell; it ends once nothing is left to tell
        if not unwaited_lanes(pane_id):
            spell.unlink(missing_ok=True)
        return False
    return bool(unwaited_lanes(pane_id))


def idle_notify(pane_id: str) -> None:
    """After the settle: tell about the coordinator's lanes nobody waits on, unless it works again."""
    if agent_status(pane_id) not in (*SETTLED, None):
        return  # it works again: its turn may still arm the wait
    lanes = unwaited_lanes(pane_id)
    if not lanes or not claim_spell(pane_id, [lane for lane, _ in lanes]):
        return
    names = " ".join(lane for lane, _ in lanes)
    notify(f"Coordinator pane {pane_id} stopped with {len(lanes)} lane(s) nobody waits on",
           f"Lanes: {', '.join(f'{lane} ({why})' for lane, why in lanes)}. No {MUX.tool} wait or watch is armed "
           "on them, so nothing wakes the coordinator when they end or ask. In that pane re-arm: "
           f"{MUX.tool} watch {names} (Claude Code: as one background command); {MUX.tool} status shows them.")


def coordinator_gone(pane_id: str) -> None:
    """The pane that started recorded lanes went away: name its open lanes, once."""
    lanes = [f"{name} (on {data['machine']})" if data.get("machine") else name
             for name, data in lane_records(".lane") if data.get("coordinator") == pane_id]
    if not lanes:
        return
    seen = state_dir() / f".coordinator-gone-{re.sub(r'[^A-Za-z0-9_.-]', '_', pane_id)}"
    if seen.exists():
        return  # pane.exited and pane.closed both fire for one pane
    write_marker(seen, " ".join(lanes))
    notify(f"Coordinator pane {pane_id} is gone with {len(lanes)} open lane(s)",
           f"Lanes it started: {', '.join(lanes)}. They keep working and their results stay in their result "
           f"files. From a new coordinator: {MUX.tool} status (it lists these as orphaned), then re-arm "
           f"({MUX.tool} wait <lane> --until-file <file>) or close each.")


def service_tool() -> str | None:
    """The installed herdr-service (HERDR_SERVICE_BIN overrides; the server's PATH may lack ~/.local/bin)."""
    for candidate in (os.environ.get("HERDR_SERVICE_BIN"), shutil.which("herdr-service"),
                      str(Path.home() / ".local/bin/herdr-service")):
        if candidate and Path(candidate).is_file():
            return candidate
    return None


def service_gone(pane_id: str) -> None:
    """A recorded herdr-service pane exited or closed: let herdr-service decide whether that is news."""
    state = Path(os.environ.get("XDG_STATE_HOME") or Path.home() / ".local/state") / "herdr-service"
    for record in state.glob("*.json"):
        try:
            data = json.loads(record.read_text())
            if data.get("pane_id") == pane_id and not (data.get("stopped_at") or data.get("gone_at")):
                break
        except (OSError, ValueError, AttributeError):
            continue
    else:
        return
    tool = service_tool()
    if not tool:
        return
    env = dict(os.environ)
    if os.environ.get("HERDR_BIN_PATH"):  # herdr-service calls `herdr` from PATH
        env["PATH"] = f"{Path(os.environ['HERDR_BIN_PATH']).parent}{os.pathsep}{env.get('PATH', '')}"
    args = [sys.executable, tool, "closed", pane_id]
    if token := data.get("token"):
        args += ["--name", record.stem, "--token", token]
    subprocess.run(args, capture_output=True, timeout=20, env=env)


def lane_changed(pane_id: str, status: str) -> None:
    """A lane's agent turned blocked, idle or done with no wait armed: tell what needs its coordinator, after the
    settle re-check (a send arms its wait only once the submission showed, so a quick lane may settle first): not when
    a wait was armed meanwhile or the pane left that state (as the coordinator check)."""
    found = lane_for(pane_id, None) or lane_for(pane_id, MUX.label(pane_id))  # a moved Herdr pane: its label
    if not found or wait_armed(found[0]):
        return
    time.sleep(settle_s())
    lane, record, mirror = found
    if wait_armed(lane):
        return
    now = MUX.lane_status(lane, record)  # by the lane's agent name, else its recorded pane
    if now is not None and (now != "blocked" if status == "blocked" else now not in SETTLED):
        return
    if status != "blocked":
        unread_result(lane, record, mirror)
        return
    where, read = commands(lane, record, mirror)
    notify(f"Lane {lane} is blocked{where}",
           f"No {MUX.tool} wait is armed on {lane}. Read the dialog in full: {read}; answer through the "
           f"coordinator, then re-arm: {MUX.tool} wait {lane}.")


def main() -> int:
    try:
        event = json.loads(os.environ.get("HERDR_PLUGIN_EVENT_JSON") or "{}")
        data = event.get("data") or {}
        pane_id = data.get("pane_id")
        kind = str(os.environ.get("HERDR_PLUGIN_EVENT") or event.get("event") or "").replace(".", "_")
        if pane_id and kind in ("pane_exited", "pane_closed"):
            service_gone(pane_id)
            coordinator_gone(pane_id)
            spell_file(pane_id).unlink(missing_ok=True)
            return 0
        status = data.get("agent_status")
        if not pane_id or not isinstance(status, str) or not status:
            return 0
        if status not in SETTLED:  # a coordinator that works again ends its idle spell
            spell_file(pane_id).unlink(missing_ok=True)
        if status in ("blocked", *SETTLED):
            with contextlib.suppress(Exception):
                lane_changed(pane_id, status)
        if status in SETTLED:
            coordinator_idle(pane_id)
    except Exception:  # a hook never fails loudly
        return 0
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
