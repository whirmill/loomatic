"""The lane guard (mux_lane.guard), the generic handler of a pane-state hook, in process against the in-memory fake
provider: the unattended notices of a lane with no armed wait (blocked, or a fresh result nobody waits for), of a
coordinator pane idle or gone with lanes that need a wait, and a gone service pane passed to `mux-service closed`
for the provider. The Herdr hook plugin that passes Herdr's events here is tested in test_mux_herdr_provider.py."""
from __future__ import annotations

import hashlib
import json
import subprocess
import sys
import threading
import time
from collections.abc import Iterator
from pathlib import Path

import pytest

from fake_provider import FakePane, FakeProvider
from mux_herdr.provider import HerdrProvider
from mux_lane import assignments, guard
from mux_provider import ProviderError
from mux_rex.provider import RexProvider


# Where a lane's files are in its lane directory's .meta (mux_shared.LANE_FILES), spelled out here.
LANE_FILES = {".lane": "lane.json", ".forward": "forward.json", ".pid": "pid", ".watch": "watch",
              ".remote-pid": "remote-pid"}

class Scene:
    """A state directory with lane fix-auth in pane w1:p4, a service record, and a fake provider."""

    def __init__(self, base: Path, monkeypatch: pytest.MonkeyPatch) -> None:
        self.base = base
        self.state = base / "state"
        self.lanes = self.state / "lane"
        self.lanes.mkdir(parents=True)
        self.services = self.state / "herdr-service"
        self.services.mkdir()
        monkeypatch.setenv("XDG_STATE_HOME", str(self.state))
        monkeypatch.setenv("LANE_GUARD_SETTLE_S", "0")
        self.log = base / "service.log"
        self.service_bin = base / "mux-service"
        self.service_bin.write_text(
            'import os, sys\nopen(os.environ["FAKE_LOG"], "a").write(" ".join(sys.argv[1:]) + " MUX_BACKEND="'
            ' + os.environ.get("MUX_BACKEND", "") + " PATH=" + os.environ["PATH"].split(os.pathsep)[0] + "\\n")\n')
        monkeypatch.setattr(guard, "SERVICE_BIN", str(self.service_bin))
        monkeypatch.setenv("FAKE_LOG", str(self.log))
        self.provider = FakeProvider()
        self.pane("w1:p4", "fix-auth")
        self.record("fix-auth", pane_id="w1:p4", kind="codex")
        (self.services / "tunnel.json").write_text(json.dumps({"pane_id": "w1:p6", "command": ["ssh", "-N", "box"]}))
        self.sleepers: list[subprocess.Popen[bytes]] = []

    def pane(self, pane: str, label: str, agent: str | None = None, name: str | None = None) -> FakePane:
        self.provider.table[pane] = FakePane(pane, label, "ws1", agent=agent, agent_name=name)
        return self.provider.table[pane]

    def file(self, name: str, suffix: str) -> Path:
        """The lane's file of this kind in its lane directory (#234, 13d): <lanes>/<name>/.meta/<file>."""
        path = self.lanes / name / ".meta" / LANE_FILES[suffix]
        path.parent.mkdir(parents=True, exist_ok=True)
        return path

    def record(self, name: str, suffix: str = ".lane", **record: object) -> None:
        self.file(name, suffix).write_text(json.dumps(record))

    def assign(self, lane: str, result: Path, *, sent: float | None = None, rotating: bool = True,
               identity: bool = True) -> None:
        """`lane send`'s snapshot of a send to `lane` (assignments.begin; `rotating`: a new assignment, both digests
        cleared, else an addendum to the current one): its assignment record, keyed to the pane instance its start
        record names (`identity`: written into it, as `lane start` does) or, without, to the one the provider names
        for its recorded pane now; `result` its result path, `sent` its time (default now)."""
        path = self.lanes / f"{lane}/.meta/lane.json"
        start = json.loads(path.read_text())
        where = assignments.instance_of(self.provider, start["pane_id"])
        assert where is not None
        if identity:
            start.update(server=where.server, instance=where.instance, backend=where.provider)
            path.write_text(json.dumps(start))
        assignments.begin(assignments.lane_meta(lane), where, lane, rotating=rotating, result_path=str(result),
                          sent=sent)

    def told(self, lane: str) -> tuple[str | None, str | None]:
        """The lane's assignment record's (announced, delivered) digests."""
        record = assignments.read(assignments.lane_meta(lane)) or {}
        return record.get("announced"), record.get("delivered")

    def deliver(self, lane: str, path: Path) -> None:
        """A wait or watch delivered the result in `path` (delivery.write: the record's `delivered`)."""
        directory = assignments.lane_meta(lane)
        record = assignments.read(directory)
        assert record is not None
        where = assignments.Instance(record["provider"], record["server"], record["pane"], record["instance"])
        assert assignments.deliver(directory, where, record["send_id"], {"delivered": digest(path)}) is not None

    def sleeper(self, *argv: str) -> int:
        process = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(60)", *argv])
        self.sleepers.append(process)
        return process.pid

    def arm(self, lane: str, suffix: str = ".pid", *argv: str) -> None:
        self.file(lane, suffix).write_text(json.dumps({"pid": self.sleeper(*(argv or ("lane", "wait", lane))),
                                                       "lane": lane}))

    def fire(self, pane: str, status: str = "", kind: str = "pane.agent_status_changed") -> list[tuple[str, str]]:
        """The notices one event gave: (title, body). Each asked for its body uncut (`whole`): it ends with the command
        to type."""
        self.provider.notices.clear()
        assert guard.hook(self.provider, kind, pane, status) == 0
        assert [whole for *_, whole in self.provider.notices] == [True] * len(self.provider.notices)
        return [(title, body) for title, body, *_ in self.provider.notices]

    def services_called(self) -> list[str]:
        return self.log.read_text().splitlines() if self.log.exists() else []

    def coordinate(self, states: dict[str, str], **lanes: dict) -> None:
        """Lanes started by coordinator pane w1:p1 (it is idle); `states`: an agent's state by its name (its pane is
        recorded) or by a pane ID."""
        self.pane("w1:p1", "coord", "idle")
        for lane, record in lanes.items():
            self.record(lane, coordinator="w1:p1", **record)
        for name, state in states.items():
            if name in self.provider.table:
                self.provider.table[name].agent = state
            else:
                pane = (lanes.get(name) or {}).get("pane_id") or f"w1:x-{name}"
                self.pane(str(pane), name, state, name)


@pytest.fixture
def scene(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> Iterator[Scene]:
    made = Scene(tmp_path, monkeypatch)
    try:
        yield made
    finally:
        for sleeper in made.sleepers:
            sleeper.kill()
            sleeper.wait()


def digest(path: Path) -> str:
    return hashlib.sha256(path.read_bytes()).hexdigest()


# a lane with no armed wait ---------------------------------------------------------------------------------------

def test_a_blocked_lane_without_a_wait_notifies_once_per_event(scene: Scene) -> None:
    [(title, body)] = scene.fire("w1:p4", "blocked")
    assert title == "Lane fix-auth is blocked"
    assert body.startswith("No lane wait is armed on fix-auth. Read the dialog in full: fake read fix-auth;")
    assert body.endswith("then re-arm: lane wait fix-auth.")
    # the provider's request sound, the caller's terminal, the body uncut
    assert scene.provider.notices[-1][2:] == ("request", False, True)


def test_a_moved_lane_is_found_by_its_label(scene: Scene) -> None:
    scene.pane("w2:p9", "fix-auth")
    assert len(scene.fire("w2:p9", "blocked")) == 1


def test_an_armed_wait_other_states_and_other_panes_stay_silent(scene: Scene) -> None:
    scene.arm("fix-auth")
    assert scene.fire("w1:p4", "blocked") == []
    (scene.lanes / "fix-auth/.meta").mkdir(parents=True, exist_ok=True)
    (scene.lanes / "fix-auth/.meta/pid").write_text(json.dumps({"pid": 999999, "until_file": None}))
    assert len(scene.fire("w1:p4", "blocked")) == 1  # a dead wait does not count
    for status in ("idle", "working", "done", "unknown"):  # no result file recorded
        assert scene.fire("w1:p4", status) == []
    assert scene.fire("w1:p7", "blocked") == []  # not a recorded lane


def test_a_pid_file_counts_only_for_a_wait_on_that_lane(scene: Scene) -> None:
    # A reused pid of another lane's wait, or of any lane command, is no armed wait.
    scene.arm("fix-auth", ".pid", "lane", "wait", "fix-auth-2")
    assert len(scene.fire("w1:p4", "blocked")) == 1
    scene.arm("fix-auth", ".pid", "lane", "status")
    assert len(scene.fire("w1:p4", "blocked")) == 1
    scene.arm("fix-auth", ".pid", "lane", "send", "fix-auth", "x")
    assert scene.fire("w1:p4", "blocked") == []


def test_a_lane_forwarded_from_another_machine_is_found_by_its_start_record(scene: Scene) -> None:
    # Started here by another machine's coordinator (forwarded, #220): its start record names that machine.
    scene.record("fix-db", lane="fix-db", pane_id="w3:p2", machine_label="box2", coordinator="w9:p1",
                 coordinator_machine="mac")
    [(title, body)] = scene.fire("w3:p2", "blocked")
    assert title == "Lane fix-db is blocked on box2 (coordinator: mac)"
    assert "fake read fix-db on box2" in body and "lane wait fix-db" in body
    scene.arm("fix-db", ".remote-pid", "lane", "status")
    assert len(scene.fire("w3:p2", "blocked")) == 1  # a pid that is no forwarded command does not arm it
    scene.arm("fix-db", ".remote-pid", "lane", "forwarded", "--interface", "1")
    assert scene.fire("w3:p2", "blocked") == []  # the coordinator's wait, forwarded here, arms it
    # Its assignment record is here, on the lane's machine (#234 B7), and a wait forwarded here writes its `delivered`
    # here: a fresh result nobody was given is told here, naming the coordinator's machine; once a forwarded wait
    # delivered it, the lane is silent.
    for suffix in (".remote-pid",):
        scene.file("fix-db", suffix).unlink()
    result = scene.base / "fix-db-result.md"
    scene.record("fix-db", lane="fix-db", pane_id="w3:p2", machine_label="box2", coordinator="w9:p1",
                 coordinator_machine="mac", result_file=str(result))
    scene.pane("w3:p2", "fix-db")
    scene.assign("fix-db", result, sent=time.time() - 60)
    result.write_text("RESULT: done\n")
    notices = scene.fire("w3:p2", "idle")
    assert len(notices) == 1, notices
    [(title, body)] = notices
    assert title == "Lane fix-db has a result nobody is waiting for"
    assert body.startswith(f"{result} on box2 (coordinator: mac) ends with 'RESULT: done'"), body
    assert scene.told("fix-db") == (digest(result), None)
    result.write_text("RESULT: done, again\n")
    scene.deliver("fix-db", result)  # a wait forwarded here delivered it
    assert scene.fire("w3:p2", "idle") == []


def test_a_start_record_of_a_lane_on_another_machine_never_matches_a_pane_here(scene: Scene) -> None:
    scene.record("far", pane_id="w1:p9", machine="box2", target="me@box")
    scene.pane("w1:p9", "far")
    assert scene.fire("w1:p9", "blocked") == []


def test_the_record_pane_wins_over_a_label(scene: Scene) -> None:
    scene.record("other", pane_id="w1:p8")
    scene.pane("w1:p8", "fix-auth")
    [(title, _)] = scene.fire("w1:p8", "blocked")
    assert title == "Lane other is blocked"


def test_a_fresh_result_nobody_waits_for_notifies_once(scene: Scene) -> None:
    """Announced versus delivered (1): told to the user is the assignment record's `announced`, never `delivered`; a
    result a wait delivered keeps a late idle event silent. The current result file is the record's result path."""
    result = scene.base / "result.md"
    scene.record("fix-auth", pane_id="w1:p4", kind="codex", result_file=str(scene.base / "start-result.md"))
    scene.assign("fix-auth", result, sent=time.time() - 60)
    assert scene.fire("w1:p4", "idle") == []  # no file yet
    result.write_text("findings\nRESULT: done\n")
    [(title, body)] = scene.fire("w1:p4", "idle")
    assert title == "Lane fix-auth has a result nobody is waiting for"
    assert f"{result} ends with 'RESULT: done' and no lane wait is armed" in body
    assert "lane close fix-auth" in body and "Pane: fake read fix-auth." in body
    assert scene.told("fix-auth") == (digest(result), None)  # told to the user, not delivered to the coordinator
    assert not [path for suffix in (".announced", ".seen") if (path := scene.lanes / f"fix-auth{suffix}").exists()]
    assert scene.fire("w1:p4", "done") == []  # the same result: told once
    result.write_text("findings\nRESULT: BLOCKED which port?\n")
    assert len(scene.fire("w1:p4", "idle")) == 1
    result.write_text("findings\nRESULT: done, delivered\n")
    scene.deliver("fix-auth", result)
    assert scene.fire("w1:p4", "idle") == []  # a wait delivered it a moment ago
    scene.assign("fix-auth", result, sent=time.time() + 60, rotating=False)  # a later send (an addendum)
    # The result a wait delivered before it is no news (#234 B9: judged by its digest, never by the file's time).
    assert scene.fire("w1:p4", "idle") == []


def test_the_result_file_as_an_addendum_found_it_is_never_announced(scene: Scene) -> None:
    """#234 B9 review: a result the lane wrote just before an addendum, which nobody was given or told of, is no result
    of the addendum (the record's `at_send`): the guard neither announces it nor counts it unread for the coordinator;
    the lane's rewrite is news."""
    result = scene.base / "result.md"
    scene.coordinate({"fix-auth": "idle"}, **{"fix-auth": {"pane_id": "w1:p4", "kind": "codex"}})
    scene.assign("fix-auth", result, sent=time.time() - 60)
    result.write_text("first pass\nRESULT: done\n")
    scene.assign("fix-auth", result, rotating=False)  # the addendum, over that file
    assert scene.fire("w1:p4", "idle") == []
    assert scene.told("fix-auth") == (None, None)
    assert guard.Guard(scene.provider).unwaited_lanes("w1:p1") == []
    result.write_text("second pass\nRESULT: done\n")
    [(title, _)] = scene.fire("w1:p4", "idle")
    assert title == "Lane fix-auth has a result nobody is waiting for"


def test_a_later_send_with_the_same_result_text_is_announced_again(scene: Scene) -> None:
    """Delivery is per assignment: the `delivered` and `announced` digests of an earlier assignment's "RESULT: done"
    do not hide the next one's, written with the same text (a new assignment clears both). Its start recorded no pane
    identity (a start from before identities): the record is keyed to the instance the provider names now."""
    result, second = scene.base / "result.md", scene.base / "result-2.md"
    scene.record("fix-auth", pane_id="w1:p4", result_file=str(result))
    scene.assign("fix-auth", result, sent=time.time() - 120, identity=False)
    result.write_text("RESULT: done\n")
    scene.deliver("fix-auth", result)  # a wait delivered the first send's
    assert scene.fire("w1:p4", "idle") == []
    scene.assign("fix-auth", second, sent=time.time() - 30, identity=False)  # a second send, after that delivery
    second.write_text("RESULT: done\n")
    [(title, body)] = scene.fire("w1:p4", "idle")
    assert title == "Lane fix-auth has a result nobody is waiting for" and body.startswith(f"{second} ends with")
    assert scene.told("fix-auth") == (digest(second), None)
    assert scene.fire("w1:p4", "done") == []  # told once for this send


def test_a_result_the_record_moved_past_before_its_announcement_stays_silent(scene: Scene,
                                                                               monkeypatch: pytest.MonkeyPatch) -> None:
    """#234 B6 review: the handler reads the record, then claims the notice under the lock (assignments.announce):
    whatever happened between the two keeps it silent. A wait delivered the result, another run of the handler (an
    idle then a done event) announced it first, or a later send rotated the record: no notice, and `announced` stays
    what the record holds."""
    result = scene.base / "result.md"
    scene.record("fix-auth", pane_id="w1:p4", result_file=str(result))
    start = json.loads((scene.lanes / "fix-auth/.meta/lane.json").read_text())
    handler, judge = guard.Guard(scene.provider), guard.fresh_result
    between: list = []

    def meanwhile(*args: object, **kwargs: object) -> object:
        found = judge(*args, **kwargs)  # type: ignore[arg-type]
        while between:
            between.pop(0)()
        return found

    monkeypatch.setattr(guard, "fresh_result", meanwhile)

    def run() -> list[str]:
        scene.provider.notices.clear()
        handler.unread_result("fix-auth", start, False)
        return [title for title, *_ in scene.provider.notices]

    scene.assign("fix-auth", result, sent=time.time() - 60)
    result.write_text("RESULT: done\n")
    between.append(lambda: scene.deliver("fix-auth", result))  # a wait delivered it meanwhile
    assert run() == []
    assert scene.told("fix-auth") == (None, digest(result))
    scene.assign("fix-auth", result, sent=time.time() - 30)
    result.write_text("RESULT: done, again\n")
    between.append(lambda: handler.unread_result("fix-auth", start, False))  # another run, overlapping this one
    assert run() == ["Lane fix-auth has a result nobody is waiting for"]  # the other run's notice: told once
    assert scene.told("fix-auth") == (digest(result), None)
    scene.assign("fix-auth", result, sent=time.time() - 20)
    result.write_text("RESULT: done, a third\n")
    between.append(lambda: scene.assign("fix-auth", result, sent=time.time() - 10))  # a later send meanwhile
    assert run() == []
    assert scene.told("fix-auth") == (None, None)


def test_a_lane_with_no_assignment_record_is_never_announced(scene: Scene) -> None:
    """A lane with no assignment record (never sent to since records exist) has no send to judge a result by: its
    result file, whatever it ends with, is no "result nobody is waiting for" (#234 B5: the legacy markers that judged
    it, `.sent`, `.seen` and `.announced`, are retired); nothing is written for it."""
    result = scene.base / "result.md"
    scene.record("fix-auth", pane_id="w1:p4", kind="codex", result_file=str(result))
    (scene.lanes / "fix-auth.sent").write_text(json.dumps({"time": time.time() - 120}))  # a marker left from before
    result.write_text("findings\nRESULT: done\n")
    assert scene.fire("w1:p4", "idle") == []
    assert scene.fire("w1:p4", "done") == []
    assert not [path for suffix in (".announced", ".seen") if (path := scene.lanes / f"fix-auth{suffix}").exists()]
    assert not (scene.lanes / "fix-auth" / assignments.META / assignments.RECORD).exists()  # no record written for it


def test_a_lane_whose_wait_is_armed_or_that_works_again_during_the_settle_stays_silent(
        scene: Scene, monkeypatch: pytest.MonkeyPatch) -> None:
    """A blocked or settled lane is told only after the settle re-check: a quick lane that settles before its send
    armed the wait (.pid written meanwhile) is no false alarm."""
    monkeypatch.setenv("LANE_GUARD_SETTLE_S", "1.5")
    pid = scene.sleeper("lane", "wait", "fix-auth")
    timer = threading.Timer(0.3, lambda: (scene.lanes / "fix-auth/.meta/pid").write_text(json.dumps({"pid": pid})))
    timer.start()
    assert scene.fire("w1:p4", "blocked") == []
    timer.join()
    (scene.lanes / "fix-auth/.meta/pid").unlink()
    scene.provider.table["w1:p4"].agent_name = "fix-auth"
    timer = threading.Timer(0.3, lambda: setattr(scene.provider.table["w1:p4"], "agent", "working"))
    timer.start()
    assert scene.fire("w1:p4", "blocked") == []
    timer.join()
    scene.provider.table["w1:p4"].agent = "blocked"
    monkeypatch.setenv("LANE_GUARD_SETTLE_S", "0.2")
    assert len(scene.fire("w1:p4", "blocked")) == 1


def test_a_lane_state_is_asked_by_its_agent_name_first_then_by_its_recorded_pane(scene: Scene) -> None:
    """A moved lane keeps its agent's name: that state wins over whatever the recorded pane now runs; without an agent
    of that name, the recorded pane's."""
    scene.pane("w1:p4", "fix-auth", "working")  # the recorded pane: working
    assert scene.fire("w1:p4", "blocked") == []  # it left `blocked` during the settle
    scene.pane("w2:p9", "fix-auth", "blocked", "fix-auth")  # the agent called fix-auth, moved: blocked
    assert len(scene.fire("w1:p4", "blocked")) == 1
    assert ("named_agent_state", "fix-auth") in scene.provider.calls


def test_a_providers_refusal_with_a_code_is_no_state_and_one_without_ends_the_run_silently(
        scene: Scene, monkeypatch: pytest.MonkeyPatch) -> None:
    refusal = ProviderError("no such agent", "agent_not_found")
    monkeypatch.setattr(scene.provider, "named_agent_state", lambda name: (_ for _ in ()).throw(refusal))
    assert len(scene.fire("w1:p4", "blocked")) == 1  # the multiplexer's "no": the recorded pane's state (none)
    failed = ProviderError("herdr agent: timed out", None)
    monkeypatch.setattr(scene.provider, "named_agent_state", lambda name: (_ for _ in ()).throw(failed))
    assert scene.fire("w1:p4", "blocked") == []  # the call did not run: nothing is told, nothing raised


# a coordinator pane ----------------------------------------------------------------------------------------------

def test_a_gone_coordinator_pane_names_its_open_lanes_once(scene: Scene) -> None:
    """Duplicate close: pane.exited and pane.closed both fire for one pane."""
    scene.record("fix-auth", pane_id="w1:p4", coordinator="w1:p1")
    scene.record("far", pane_id="w2:p2", coordinator="w1:p1", machine="box2")
    scene.record("theirs", pane_id="w1:p5", coordinator="w1:p2")
    [(title, body)] = scene.fire("w1:p1", kind="pane.exited")
    assert title == "Coordinator pane w1:p1 is gone with 2 open lane(s)"
    assert "Lanes it started: far (on box2), fix-auth." in body and "theirs" not in body
    assert scene.fire("w1:p1", kind="pane.closed") == []
    assert (scene.lanes / ".coordinator-gone-w1_p1").read_text() == "far (on box2) fix-auth"


def test_an_idle_coordinator_with_lanes_nobody_waits_on_notifies_once_per_spell(scene: Scene) -> None:
    result = scene.base / "result.md"
    scene.coordinate({"fix-db": "working", "fix-ui": "blocked", "fix-old": "idle", "fix-new": "done"},
                     **{"fix-db": {"pane_id": "w1:p5"}, "fix-ui": {"pane_id": "w1:p6"},
                        "fix-old": {"pane_id": "w1:p7"}, "fix-new": {"pane_id": "w1:p8", "result_file": str(result)}})
    scene.assign("fix-new", result, sent=time.time() - 60)
    result.write_text("RESULT: done\n")
    scene.record("theirs", pane_id="w1:p9", coordinator="w1:p2")
    scene.pane("w1:p9", "theirs", "working", "theirs")
    [(title, body)] = scene.fire("w1:p1", "idle")
    assert title == "Coordinator pane w1:p1 stopped with 3 lane(s) nobody waits on"
    assert body.startswith("Lanes: fix-db (working), fix-new (done, result unread), fix-ui (blocked).")
    assert "lane watch fix-db fix-new fix-ui " in body
    assert "fix-old" not in body and "theirs" not in body  # settled with nothing unread; another coordinator's
    assert scene.fire("w1:p1", "done") == []  # the same idle spell
    assert scene.fire("w1:p1", "idle") == []
    assert scene.fire("w1:p1", "working") == []  # it works again: the spell ends
    assert len(scene.fire("w1:p1", "done")) == 1
    # Never types into, focuses or closes a pane.
    assert not [call for call in scene.provider.calls if call[0] in ("send_text", "send_keys", "close_pane")]


def test_a_result_announced_to_the_user_is_still_unread_for_its_coordinator(scene: Scene) -> None:
    """Announced versus delivered (2): the user notice (the record's `announced`) is no delivery; only a wait or
    watch (its `delivered`) is."""
    result = scene.base / "result.md"
    scene.coordinate({"fix-new": "done"}, **{"fix-new": {"pane_id": "w1:p8", "result_file": str(result)}})
    scene.assign("fix-new", result, sent=time.time() - 60)
    result.write_text("RESULT: done\n")
    [(told, _)] = scene.fire("w1:p8", "done")
    assert told == "Lane fix-new has a result nobody is waiting for"
    assert scene.told("fix-new") == (digest(result), None)
    [(_, body)] = scene.fire("w1:p1", "idle")
    assert body.startswith("Lanes: fix-new (done, result unread).")
    assert scene.fire("w1:p1", "working") == []  # a new idle spell
    scene.deliver("fix-new", result)  # a watch told it
    assert scene.fire("w1:p1", "idle") == []


def test_armed_lanes_settled_lanes_and_other_panes_stay_silent(scene: Scene) -> None:
    """A settled lane whose result a wait delivered (its record's `delivered`) needs no wait."""
    result = scene.base / "result-old.md"
    scene.coordinate({"fix-db": "working", "fix-ui": "blocked", "fix-old": "idle"},
                     **{"fix-db": {"pane_id": "w1:p5"}, "fix-ui": {"pane_id": "w1:p6"}, "fix-old": {"pane_id": "w1:p7"},
                        "fix-gone": {"pane_id": "w1:p8"}})
    scene.assign("fix-old", result, sent=time.time() - 60)
    result.write_text("RESULT: done\n")
    scene.deliver("fix-old", result)
    scene.arm("fix-db")
    scene.arm("fix-ui", ".watch", "lane", "watch", "fix-db", "fix-ui", "--foreground")
    assert scene.fire("w1:p1", "idle") == []  # every open lane has a live wait or watch
    assert not list(scene.lanes.glob(".laneguard-idle-*"))
    (scene.lanes / "fix-db/.meta/pid").unlink()
    scene.provider.table["w1:p5"].agent = "idle"
    assert scene.fire("w1:p1", "done") == []  # no open lane needs a wait
    assert scene.fire("w1:p3", "idle") == []  # a pane that started no lane


def test_a_wait_armed_or_work_resumed_during_the_settle_stays_silent(
        scene: Scene, monkeypatch: pytest.MonkeyPatch) -> None:
    scene.coordinate({"fix-db": "working"}, **{"fix-db": {"pane_id": "w1:p5"}})
    monkeypatch.setenv("LANE_GUARD_SETTLE_S", "1.5")
    pid = scene.sleeper("lane", "wait", "fix-db")
    timer = threading.Timer(0.3, lambda: (scene.lanes / "fix-db/.meta/pid").write_text(json.dumps({"pid": pid})))
    timer.start()
    assert scene.fire("w1:p1", "idle") == []
    timer.join()
    (scene.lanes / "fix-db/.meta/pid").unlink()
    timer = threading.Timer(0.3, lambda: setattr(scene.provider.table["w1:p1"], "agent", "working"))
    timer.start()
    assert scene.fire("w1:p1", "idle") == []
    timer.join()
    scene.provider.table["w1:p1"].agent = "idle"
    monkeypatch.setenv("LANE_GUARD_SETTLE_S", "0")
    assert len(scene.fire("w1:p1", "idle")) == 1


def test_the_settle_is_lane_guard_settle_s_bounded_at_five_seconds(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.delenv("LANE_GUARD_SETTLE_S", raising=False)
    monkeypatch.setenv("HERDR_LANEGUARD_SETTLE_S", "0.5")  # the retired name is ignored
    assert guard.settle_s() == 3.0
    for value, settle in (("1.5", 1.5), ("60", 5.0), ("-1", 0.0), ("soon", 3.0), ("", 3.0)):
        monkeypatch.setenv("LANE_GUARD_SETTLE_S", value)
        assert guard.settle_s() == settle, value


def test_a_lane_on_another_machine_is_named_as_far_as_local_records_allow(scene: Scene) -> None:
    scene.coordinate({})
    # A lane w1:p1 forwarded to box2 (its pointer here) and one another machine's w1:p1 forwarded here.
    scene.record("far", ".forward", pane_id="w1:p5", machine="box2", coordinator="w1:p1")
    scene.record("fix-db", pane_id="w3:p2", coordinator="w1:p1", coordinator_machine="mac")
    scene.pane("w3:p2", "fix-db", "working", "fix-db")
    [(_, body)] = scene.fire("w1:p1", "idle")
    assert body.startswith("Lanes: far (on box2, state not known here).")
    assert "lane watch far " in body and "fix-db" not in body
    assert ("named_agent_state", "far") not in scene.provider.calls  # its state is not asked of this server
    scene.fire("w1:p1", "working")
    # A wait delivered its result since the last send: this coordinator's cursor kept here (#234 B5: was `.sent`).
    cursor = scene.lanes / "far" / assignments.META / "cursor-w1:p1"
    cursor.parent.mkdir(parents=True, exist_ok=True)
    cursor.write_text(json.dumps({"caller": "w1:p1", "send_id": "s1", "sent": time.time() - 60, "result": "abc"}))
    assert scene.fire("w1:p1", "idle") == []
    scene.fire("w1:p1", "working")
    cursor.unlink()  # sent again: a send there drops the cursor kept here
    assert len(scene.fire("w1:p1", "idle")) == 1
    scene.fire("w1:p1", "working")
    scene.arm("far", ".watch", "lane", "watch", "far")
    assert scene.fire("w1:p1", "idle") == []  # its watch here arms it


def test_internal_errors_in_the_coordinator_check_are_silent(scene: Scene, monkeypatch: pytest.MonkeyPatch) -> None:
    scene.coordinate({"fix-db": "working"}, **{"fix-db": {"pane_id": "w1:p5"}})
    with monkeypatch.context() as patched:
        patched.setattr(scene.provider, "agent_state",
                        lambda pane: (_ for _ in ()).throw(ProviderError("herdr: not found", None)))
        assert scene.fire("w1:p1", "idle") == []
    scene.lanes.chmod(0o555)  # the spell cannot be recorded
    try:
        assert scene.fire("w1:p1", "idle") == []
    finally:
        scene.lanes.chmod(0o755)
    (scene.lanes / "broken/.meta").mkdir(parents=True, exist_ok=True)
    (scene.lanes / "broken/.meta/lane.json").write_text("not json")
    assert len(scene.fire("w1:p1", "idle")) == 1


# a gone service pane ---------------------------------------------------------------------------------------------

@pytest.mark.parametrize("name", ["herdr", "rex"])
def test_a_gone_service_pane_goes_to_mux_service_closed_for_the_provider(
        scene: Scene, monkeypatch: pytest.MonkeyPatch, name: str) -> None:
    """Each provider's own service records, the pane under the provider's own key (id_keys' first: Herdr's pane_id,
    Rex's block_id); `mux-service closed` with MUX_BACKEND naming the provider, its CLI first on PATH (the service tool
    calls it from there). On Rex that command exits 69 naming the gap (mux-service's suite)."""
    provider = {"herdr": HerdrProvider, "rex": RexProvider}[name]
    monkeypatch.setattr(scene.provider, "name", name)
    monkeypatch.setattr(scene.provider, "id_keys", provider.id_keys)
    monkeypatch.setattr(scene.provider, "child_env", lambda: {"CLI": str(scene.base / "cli-bin/mux-cli")})
    records = scene.services if name == "herdr" else scene.state / "mux-service/rex"
    records.mkdir(parents=True, exist_ok=True)
    (records / "tunnel.json").write_text(json.dumps({provider.id_keys[0]: "w1:p6", "token": "generation"}))
    if name == "rex":
        (scene.services / "tunnel.json").unlink()  # Herdr's records are not Rex's
        (records / "other.json").write_text(json.dumps({"pane_id": "w1:p6", "token": "not-rex"}))  # not Rex's key
    called = f"closed w1:p6 --name tunnel --token generation MUX_BACKEND={name} PATH={scene.base / 'cli-bin'}"
    for kind in ("pane.exited", "pane.closed", "pane_closed"):
        scene.log.unlink(missing_ok=True)
        assert scene.fire("w1:p6", kind=kind) == []
        assert scene.services_called() == [called]


def test_a_deliberately_stopped_or_gone_service_and_other_panes_are_not_passed_on(
        scene: Scene, monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setattr(scene.provider, "name", "herdr")
    record = scene.services / "tunnel.json"
    scene.fire("w1:p6", kind="pane.closed")
    assert scene.services_called() == ["closed w1:p6 MUX_BACKEND=herdr PATH=/fake"]  # no token: no name either
    for stopped in ({"stopped_at": 1}, {"gone_at": 1}):
        scene.log.unlink(missing_ok=True)
        record.write_text(json.dumps({"pane_id": "w1:p6", "token": "generation", **stopped}))
        scene.fire("w1:p6", kind="pane.exited")
        assert scene.services_called() == []
    record.write_text(json.dumps({"pane_id": "w1:p6"}))  # a live service again: only its pane's end reaches it
    scene.fire("w1:p4", kind="pane.closed")  # a lane, not a service, beside a live service record
    assert scene.services_called() == []
    for status in ("blocked", "idle", "done", "working"):
        scene.fire("w1:p6", status)
    assert scene.services_called() == []
    monkeypatch.setattr(guard, "SERVICE_BIN", "/nonexistent")
    monkeypatch.setenv("HOME", str(scene.base))
    monkeypatch.setenv("PATH", "/nonexistent")
    scene.fire("w1:p6", kind="pane.closed")  # no mux-service: nothing to pass it to
    assert scene.services_called() == []


def test_a_provider_without_service_records_still_tells_a_gone_coordinator(scene: Scene) -> None:
    scene.record("fix-auth", pane_id="w1:p4", coordinator="w1:p6")  # the fake provider has no mux-service seam
    [(title, _)] = scene.fire("w1:p6", kind="pane.closed")
    assert title == "Coordinator pane w1:p6 is gone with 1 open lane(s)"
    assert scene.services_called() == []
