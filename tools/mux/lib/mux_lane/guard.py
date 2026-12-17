"""The lane guard: the generic handler of a multiplexer's pane-state hook (docs/mux.md, Capability differences).

A provider with the pane-state hook (Herdr: the laneguard plugin, tools/mux/herdr-plugins/laneguard) parses its
server's event and passes it to hook(): an agent's state changed (`pane.agent_status_changed`), or the pane exited or
closed (`pane.exited`, `pane.closed`). The handler decides what is news and says it through the provider's notify
(mux_provider.Provider), the unattended notifications nobody's wait reports:

- a lane with no armed wait (its `.meta/pid` or `.meta/watch` here, or a forwarded wait's `.meta/remote-pid`, names a live lane wait on
  that lane) that turns `blocked` (an approval or question dialog): the lane and the commands to read and re-arm it;
  or (a lane started here) that settles (`idle`, `done`) with a fresh final RESULT: line in its current result file
  (the assignment record's result path, else the start record's; written after the last send; a lane forwarded here
  is the coordinator's to judge: its delivery record is there): "a result nobody is waiting for", once per result
  (the record's `announced` keeps its digest, never `delivered`, which says a wait or watch delivered it to the
  coordinator: a notification reaches the user, not the coordinator, so the next wait still returns it). Both only
  after a settle re-check (LANE_GUARD_SETTLE_S, default 3 s, at most 5): a quick lane may settle before its send armed
  the wait;
- a coordinator pane (the recorded coordinator of start records here, and of the pointers of lanes it forwarded to
  other machines) that turns `idle` or `done` while lanes it started need a wait nothing will arm: one with no armed
  wait that is `working` or `blocked`, or settled with a fresh RESULT: line no wait or watch delivered (the record's
  `delivered` is not its digest: announced only, it is still unread); a lane on another machine is asked nothing (its
  state lives there) and is named as "state not known here" unless a wait delivered its result since the last send
  (its delivery record here). After the settle, silent when the coordinator works again; then once per idle spell
  (`.laneguard-idle-<pane>` records it, removed when the pane works again or a check finds nothing to tell);
- a coordinator pane that is gone with open lanes: their names, once (`.coordinator-gone-<pane>`: both events fire
  for one pane).

A gone pane that a service record of this provider names (mux-service's records, mux_shared.SEAMS) goes to
`mux-service closed` with MUX_BACKEND naming the provider, which stays quiet for a deliberate stop or an exit it
already reported; a stopped or already gone record is not passed on. On Rex, which runs no server hook on a block's
state, the armed waits and watches cover these notices, and `mux-service closed` exits 69 naming the gap.

A lane is a pane `lane start` recorded on this machine (a lane started here, or forwarded here by another machine:
its coordinator, `coordinator_machine`, is there and never judged here), by the record's pane first, else by the
pane's label. The lane-state reads follow the current engine (mux_lane.state, assignments, results, processes): start
records and pointers, the lane's assignment record (assignments.py: keyed to the pane instance its start recorded, else
the one the provider names now; the result path, the send's time, `announced` and `delivered`), the armed waits' pid
files. A lane with no record (the provider cannot tell its pane instance; a send from before records) is judged by its
legacy markers until they retire: `.sent` (the send's time), `.seen` (delivered) and `.announced`.

The multiplexer calls go through the provider only: agent_state and named_agent_state (an agent's state, by its name
first: a moved pane keeps it), describe (a pane's label), agent_read_hint (the read command in hints) and notify. A
provider error with the multiplexer's code is that multiplexer's "no" (no state, no label); one without a code (the
call did not run or timed out) ends the run. hook() never fails loudly.
"""
from __future__ import annotations

import contextlib
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import time
from collections.abc import Callable
from dataclasses import dataclass
from pathlib import Path
from typing import TYPE_CHECKING

import mux_shared

from . import assignments, ctx, results, state
from .assignments import Instance
from .config import LANE_NAME

if TYPE_CHECKING:
    from mux_provider import Provider

SETTLED = ("idle", "done")
GONE = ("pane_exited", "pane_closed")
SETTLE_DEFAULT_S = 3.0
SETTLE_MAX_S = 5.0
SERVICE_BIN = ""  # the mux-service to run, a module constant only the test kit sets; else on PATH, else ~/.local/bin
SERVICE_TIMEOUT_S = 20


def settle_s(value: str | None = None) -> float:
    """The re-check delay before a lane or coordinator notice: the value in seconds (default: LANE_GUARD_SETTLE_S,
    else 3), at most 5."""
    if value is None:
        value = os.environ.get("LANE_GUARD_SETTLE_S")
    try:
        return min(max(float(value or SETTLE_DEFAULT_S), 0.0), SETTLE_MAX_S)
    except ValueError:
        return SETTLE_DEFAULT_S


def safe_name(pane_id: str) -> str:
    return re.sub(r"[^A-Za-z0-9_.-]", "_", pane_id)


def spell_file(pane_id: str) -> Path:
    """The record that this coordinator pane's current idle spell was told."""
    return state.state_dir() / f".laneguard-idle-{safe_name(pane_id)}"


def gone_file(pane_id: str) -> Path:
    """The record that this gone coordinator pane's open lanes were told."""
    return state.state_dir() / f".coordinator-gone-{safe_name(pane_id)}"


def records() -> list[tuple[str, dict, bool]]:
    """(lane, record, its coordinator is on another machine) for every lane whose pane lives on this machine's
    server (a start record of a lane mirrored elsewhere before #220 names that machine: skipped)."""
    return [(lane, data, bool(data.get("coordinator_machine"))) for lane, data in state.lane_records(".lane")
            if not data.get("machine")]


def lane_for(pane_id: str, label: str | None) -> tuple[str, dict, bool] | None:
    """The recorded lane this pane belongs to: by its record's pane first, then by the pane's label."""
    rows = records()
    for row in rows:
        if row[1].get("pane_id") == pane_id:
            return row
    if label and LANE_NAME.fullmatch(label):
        return next((row for row in rows if row[0] == label), None)
    return None


def wait_armed(lane: str) -> bool:
    """A pid file here (a caller's wait, beside the lane's assignment record or in its legacy place, `lane watch`, or
    a wait another machine forwarded here) names a live wait on this lane."""
    from .assignments import WATCH_PREFIX, lane_meta, wait_markers  # the wait machinery, only once a lane is in question
    from .processes import waits_on

    paths = [state.state_path(lane, suffix) for suffix in (".pid", ".watch", ".remote-pid")]
    for path in paths + wait_markers(lane_meta(lane)) + wait_markers(lane_meta(lane), WATCH_PREFIX):
        try:
            record = json.loads(path.read_text())
        except (OSError, ValueError):
            continue
        pid = record.get("pid") if isinstance(record, dict) else record
        if not isinstance(pid, int):
            continue
        command = subprocess.run(["ps", "-ww", "-o", "command=", "-p", str(pid)], capture_output=True, text=True,
                                 timeout=10).stdout
        if waits_on(command, lane):
            return True
    return False


@dataclass(frozen=True)
class Assigned:
    """A lane's current assignment record (assignments.py), where it lives and the pane instance it is keyed to."""

    directory: Path
    where: Instance
    record: dict


def assigned(provider: Provider, lane: str, start: dict) -> Assigned | None:
    """`lane`'s current assignment record: keyed to the pane instance its start recorded (no multiplexer call), else
    to the one the provider names for its recorded pane now (a start from before identities). None when it has none,
    a stale one (another pane instance's) or the provider cannot tell: then its legacy markers judge it (LEGACY)."""
    pane = start.get("pane_id")
    if not isinstance(pane, str) or not pane:
        return None
    server, instance = start.get("server"), start.get("instance")
    try:
        if isinstance(server, str) and server and isinstance(instance, str) and instance:
            # the multiplexer the start record names, as `lane send` keyed the record (assignment.send_target)
            where: Instance | None = Instance(str(start.get("backend") or "herdr"), server, pane, instance)
        else:
            where = assignments.instance_of(provider, pane)
        if where is None:
            return None
        directory = assignments.lane_meta(lane)
        record = assignments.current(directory, where)
    except Exception:  # a provider that cannot tell, an unreadable directory: no record to judge by
        return None
    return Assigned(directory, where, record) if record is not None else None


# The told digests a fresh result is judged against: the record's field, and the legacy marker beside a lane with no
# record (until the legacy markers retire, stage 13 B5).
DELIVERED, ANNOUNCED = "delivered", "announced"
LEGACY = {DELIVERED: ".seen", ANNOUNCED: ".announced"}


def fresh_result(lane: str, start: dict, found: Assigned | None,
                 told: tuple[str, ...] = (DELIVERED,)) -> tuple[str, str, Path] | None:
    """(RESULT: line, file digest, result file) when the lane's current result file ends with a fresh RESULT: line
    (written after the last send) whose digest none of `told` holds: `delivered`, a wait or watch delivered it;
    `announced`, this handler told the user. By the lane's assignment record (`found`): its result path (else the
    start record's) and send time, its digests; without one, by the legacy markers (LEGACY, `.sent`)."""
    current = found.record if found is not None else None
    named = (current or {}).get("result_path")
    result_file = named if isinstance(named, str) and named else start.get("result_file")
    if not result_file:
        return None
    path = Path(result_file).expanduser()
    if current is not None:
        marker: dict = {"time": float(current.get("sent") or 0)}
    else:
        legacy = state.sent_marker(lane)
        marker = legacy if isinstance(legacy, dict) else {"time": 0.0}
    line = results.result_line(path, marker)
    if not line:
        return None
    digest = hashlib.sha256(path.read_bytes()).hexdigest()
    if current is not None:
        # The record's digests are this assignment's: a new one (rotate) clears both, so an earlier assignment's
        # identical result (a bare "RESULT: done") is not this one.
        return None if digest in {current.get(field) for field in told} else (line, digest, path)
    # Legacy: `.seen`, the digest of the last result a wait or watch delivered (the lane engine writes it, so a wait
    # that ended a moment before this handler looked is no "unread" result); `.announced`, this handler's own. Both
    # count only when marked after the last send.
    sent = float(marker.get("time") or 0)
    for field in told:
        with contextlib.suppress(OSError):
            held = state.state_dir() / f"{lane}{LEGACY[field]}"
            if held.read_text().strip() == digest and held.stat().st_mtime >= sent:
                return None
    return line, digest, path


def claim_spell(pane_id: str, lanes: list[str]) -> bool:
    """Record this idle spell atomically; False when another run of the handler already did."""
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


def service_tool() -> str | None:
    """The mux-service to hand a gone service pane to: SERVICE_BIN (the test kit's), else mux-service on PATH, else
    ~/.local/bin/mux-service (the server's PATH may lack ~/.local/bin)."""
    for candidate in (mux_shared.constant("mux_lane.guard.SERVICE_BIN", SERVICE_BIN), shutil.which("mux-service"),
                      str(Path.home() / ".local/bin/mux-service")):
        if candidate and Path(candidate).is_file():
            return candidate
    return None


class Guard:
    """The handler, over one provider (the one whose hook passed the event)."""

    def __init__(self, provider: Provider) -> None:
        self.provider = provider

    # what the provider says, a refusal with a code being its "no" -------------------------------------------

    def answer(self, call: Callable[[str], str | None], target: str) -> str | None:
        """The provider call's answer about `target`; None when the multiplexer answered with an error code (no such
        agent or pane); a call that did not run (no code) raises on."""
        try:
            return call(target)
        except Exception as error:
            if getattr(error, "code", None) is None:
                raise
            return None

    def status(self, target: str) -> str | None:
        """The agent state of a pane (by ID), None when the multiplexer does not know it."""
        return self.answer(self.provider.agent_state, target)

    def lane_status(self, lane: str, record: dict) -> str | None:
        """A lane's agent state: by its name (a moved pane keeps it), else by its recorded pane."""
        return (self.answer(self.provider.named_agent_state, lane)
                or (self.status(record["pane_id"]) if record.get("pane_id") else None))

    def label(self, pane_id: str) -> str | None:
        return self.provider.describe(pane_id)[1] or None

    def notify(self, title: str, body: str) -> None:
        """Uncut (`whole`): each notice ends with the command to type, as the Herdr plugin's always did."""
        self.provider.notify(title, body, whole=True)

    def commands(self, lane: str, record: dict, mirror: bool) -> tuple[str, str]:
        """(where it runs, the read command) as the coordinator types them."""
        label = record.get("machine_label") if mirror else None
        where = f" on {label or 'this machine'} (coordinator: {record.get('coordinator_machine')})" if mirror else ""
        return where, self.provider.agent_read_hint(lane, label)

    # the notices --------------------------------------------------------------------------------------------

    def unread_result(self, lane: str, record: dict, mirror: bool) -> None:
        """A settled lane whose result file ends with a fresh RESULT: line nobody waits for: tell the user once.
        Recorded as announced, not delivered: the coordinator was told nothing, so its next wait returns it."""
        held = assigned(self.provider, lane, record)
        found = fresh_result(lane, record, held, (DELIVERED, ANNOUNCED))
        if not found:
            return
        line, digest, result_file = found
        if held is None:
            mux_shared.replace_file(state.state_dir() / f"{lane}{LEGACY[ANNOUNCED]}", digest)
        elif assignments.announce(held.directory, held.where, str(held.record.get("send_id")), digest,
                                  sent=held.record.get("sent")) is None:
            # the record moved on since it was read: a later send (or another pane instance) holds it, a wait
            # delivered this result, or another run of this handler announced it; no news, or told once
            return
        where, read = self.commands(lane, record, mirror)
        tool = ctx.TOOL
        self.notify(f"Lane {lane} has a result nobody is waiting for",
                    f"{result_file}{where} ends with {line[:160]!r} and no {tool} wait is armed. Read it, then "
                    f"{tool} status on the coordinator's machine; send a follow-up or {tool} close {lane}. "
                    f"Pane: {read}.")

    def lane_changed(self, pane_id: str, status: str) -> None:
        """A lane's agent turned blocked, idle or done with no wait armed: tell what needs its coordinator, after the
        settle re-check (a send arms its wait only once the submission showed, so a quick lane may settle first): not
        when a wait was armed meanwhile or the pane left that state."""
        found = lane_for(pane_id, None) or lane_for(pane_id, self.label(pane_id))  # a moved pane: its label
        if not found or wait_armed(found[0]):
            return
        time.sleep(settle_s())
        lane, record, mirror = found
        if wait_armed(lane):
            return
        now = self.lane_status(lane, record)
        if now is not None and (now != "blocked" if status == "blocked" else now not in SETTLED):
            return
        if status != "blocked":
            if not mirror:  # forwarded here: its delivery record (and so what is unread) is its coordinator's
                self.unread_result(lane, record, mirror)
            return
        where, read = self.commands(lane, record, mirror)
        tool = ctx.TOOL
        self.notify(f"Lane {lane} is blocked{where}",
                    f"No {tool} wait is armed on {lane}. Read the dialog in full: {read}; answer through the "
                    f"coordinator, then re-arm: {tool} wait {lane}.")

    def unwaited_lanes(self, pane_id: str) -> list[tuple[str, str]]:
        """(lane, why) for each lane this coordinator pane started that needs a wait and has none armed."""
        found = []
        for lane, record in [*state.lane_records(".lane"), *state.lane_records(".forward")]:
            if (record.get("coordinator") != pane_id or record.get("coordinator_machine")
                    or not LANE_NAME.fullmatch(lane) or wait_armed(lane)):
                continue
            if record.get("machine"):  # a pointer: its agent and result file live on that machine
                if isinstance(state.sent_marker(lane).get("delivered"), dict):
                    continue  # a wait delivered its result since the last send
                found.append((lane, f"on {record['machine']}, state not known here"))
                continue
            now = self.lane_status(lane, record)
            if now in ("working", "blocked"):
                found.append((lane, now))
            elif now in SETTLED and fresh_result(lane, record, assigned(self.provider, lane, record)):
                found.append((lane, f"{now}, result unread"))
        return found

    def idle_check(self, pane_id: str) -> bool:
        """Whether a settled coordinator pane has lanes to tell about (re-checked after the settle: idle_notify). A
        spell told already ends here once nothing is left to tell."""
        spell = spell_file(pane_id)
        if spell.exists():
            if not self.unwaited_lanes(pane_id):
                spell.unlink(missing_ok=True)
            return False
        return bool(self.unwaited_lanes(pane_id))

    def idle_notify(self, pane_id: str) -> None:
        """After the settle: tell about the coordinator's lanes nobody waits on, unless it works again."""
        if self.status(pane_id) not in (*SETTLED, None):
            return  # it works again: its turn may still arm the wait
        lanes = self.unwaited_lanes(pane_id)
        if not lanes or not claim_spell(pane_id, [lane for lane, _ in lanes]):
            return
        names = " ".join(lane for lane, _ in lanes)
        tool = ctx.TOOL
        self.notify(f"Coordinator pane {pane_id} stopped with {len(lanes)} lane(s) nobody waits on",
                    f"Lanes: {', '.join(f'{lane} ({why})' for lane, why in lanes)}. No {tool} wait or watch is "
                    "armed on them, so nothing wakes the coordinator when they end or ask. In that pane re-arm: "
                    f"{tool} watch {names} (Claude Code: as one background command); {tool} status shows them.")

    def coordinator_idle(self, pane_id: str) -> None:
        """A coordinator pane settled while lanes it started need a wait nobody armed: tell once per idle spell."""
        if self.idle_check(pane_id):
            time.sleep(settle_s())
            self.idle_notify(pane_id)

    def coordinator_gone(self, pane_id: str) -> None:
        """The pane that started recorded lanes went away: name its open lanes, once."""
        lanes = [f"{name} (on {data['machine']})" if data.get("machine") else name
                 for name, data in [*state.lane_records(".lane"), *state.lane_records(".forward")]
                 if data.get("coordinator") == pane_id and not data.get("coordinator_machine")]
        if not lanes:
            return
        seen = gone_file(pane_id)
        if seen.exists():
            return  # pane.exited and pane.closed both fire for one pane
        mux_shared.replace_file(seen, " ".join(lanes))
        tool = ctx.TOOL
        self.notify(f"Coordinator pane {pane_id} is gone with {len(lanes)} open lane(s)",
                    f"Lanes it started: {', '.join(lanes)}. They keep working and their results stay in their "
                    f"result files. From a new coordinator: {tool} status (it lists these as orphaned), then re-arm "
                    f"({tool} wait <lane> --until-file <file>) or close each.")

    def service_gone(self, pane_id: str) -> None:
        """A pane one of this provider's service records names exited or closed: let `mux-service closed` decide
        whether that is news (it is quiet for a deliberate stop). A stopped or gone record is not passed on."""
        seam = mux_shared.SEAMS["mux-service"].get(self.provider.name)
        if seam is None or not seam.records:
            return  # a provider with no services
        directory = mux_shared.state_home().joinpath(*seam.records)
        key = self.provider.id_keys[0]  # the provider's own key for a pane (Herdr's pane_id, Rex's block_id)
        for path in sorted(directory.glob("*.json")):
            data = mux_shared.read_json(path)
            if (isinstance(data, dict) and data.get(key) == pane_id
                    and not (data.get("stopped_at") or data.get("gone_at"))):
                break
        else:
            return
        tool = service_tool()
        if not tool:
            return
        env = {**os.environ, mux_shared.SELECT_ENV: self.provider.name}
        # The service tool calls the multiplexer's CLI from PATH: the one this provider calls comes first.
        with contextlib.suppress(Exception):
            first = [str(Path(cli).parent) for cli in self.provider.child_env().values() if cli]
            env["PATH"] = os.pathsep.join([*first, *([env["PATH"]] if env.get("PATH") else [])])
        args = [sys.executable, tool, "closed", pane_id]
        if token := data.get("token"):
            args += ["--name", path.stem, "--token", str(token)]
        subprocess.run(args, stdin=subprocess.DEVNULL, capture_output=True, timeout=SERVICE_TIMEOUT_S, env=env)

    # the event ----------------------------------------------------------------------------------------------

    def handle(self, kind: str, pane_id: str | None, status: str | None) -> None:
        """One event: `kind` (`pane_agent_status_changed`, `pane_exited`, `pane_closed`; dots or underscores),
        the pane and, for a state change, the agent's new state."""
        kind = kind.replace(".", "_")
        if pane_id and kind in GONE:
            self.service_gone(pane_id)
            self.coordinator_gone(pane_id)
            spell_file(pane_id).unlink(missing_ok=True)
            return
        if not pane_id or not isinstance(status, str) or not status:
            return
        if status not in SETTLED:  # a coordinator that works again ends its idle spell
            spell_file(pane_id).unlink(missing_ok=True)
        if status in ("blocked", *SETTLED):
            with contextlib.suppress(Exception):
                self.lane_changed(pane_id, status)
        if status in SETTLED:
            self.coordinator_idle(pane_id)


def handle(provider: Provider, kind: str, pane_id: str | None, status: str | None) -> None:
    """One pane-state event through the handler (Guard.handle); raises what a step raised."""
    Guard(provider).handle(kind, pane_id, status)


def hook(provider: Provider, kind: str, pane_id: object, status: object) -> int:
    """A pane-state hook's run (the provider's plugin parsed its event): handle(), 0 always, silent on any failure (a
    hook never fails loudly)."""
    with contextlib.suppress(Exception):
        handle(provider, str(kind or ""), pane_id if isinstance(pane_id, str) else None,
               status if isinstance(status, str) else None)
    return 0
