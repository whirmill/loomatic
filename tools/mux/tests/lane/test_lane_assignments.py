"""The assignment record store, collision-free result files and the per-machine usage log (stage 13 B2, #234), in
process over a temporary state directory and the in-memory FakeProvider.

mux_lane.assignments and mux_lane.usage are imported inside each test that needs them (importlib), so a run without
them fails those tests, never the collection of the others.
"""
from __future__ import annotations

import importlib
import json
import os
import subprocess
import sys
import threading
import time
from pathlib import Path
from types import ModuleType

import pytest

from fake_provider import FakeProvider
from loomatic_testkit.constants import constants
from mux_lane import assignment, pruning, results
from mux_lane.config import PUT_NAME
from mux_lane.errors import LaneError

LIB = Path(__file__).resolve().parents[2] / "lib"


@pytest.fixture
def state_home(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> Path:
    """A temporary XDG_STATE_HOME; the lane state directory (<state>) under it."""
    monkeypatch.setenv("XDG_STATE_HOME", str(tmp_path))
    for name, value in constants({"mux_lane.forwarding.MACHINE_LABEL": "box1"}, os.environ).items():
        monkeypatch.setenv(name, value)
    for name in ("REX_BLOCK", "HERDR_PANE_ID", "HERDR_ENV"):
        monkeypatch.delenv(name, raising=False)
    return tmp_path / "lane"


def store() -> ModuleType:
    return importlib.import_module("mux_lane.assignments")


def usage() -> ModuleType:
    return importlib.import_module("mux_lane.usage")


# result files ------------------------------------------------------------------------------------------------------

def test_two_result_files_allocated_in_one_second_differ(state_home: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    """result-<time>-<seq>.md: the same second gives the next sequence number, and a name already reserved, or a file
    already there under it, is skipped."""
    monkeypatch.setattr(assignment.time, "strftime", lambda fmt, *args: "20261217-070506")
    first = assignment.new_result_file("lane-a")
    second = assignment.new_result_file("lane-a")
    assert first != second
    assert (first.name, second.name) == ("result-20261217-070506-1.md", "result-20261217-070506-2.md")
    assert first.parent == second.parent == state_home / "lane-a"
    (state_home / "lane-a" / "result-20261217-070506-3.md").write_text("taken\n")
    (state_home / "lane-a" / ".meta" / "reserved" / "result-20261217-070506-4.md").touch()
    assert assignment.new_result_file("lane-a").name == "result-20261217-070506-5.md"
    assert (state_home / "lane-a" / "result-20261217-070506-3.md").read_text() == "taken\n"
    with pytest.raises(LaneError, match="needs the lane's name"):
        assignment.new_result_file("w1:p2")


def test_an_allocated_result_path_does_not_exist_until_the_lane_writes_it(state_home: Path) -> None:
    """Allocation reserves the name with O_EXCL under the lane's .meta/reserved and never creates the result file:
    `lane result` and `status` say "missing" until the lane writes it, and a harness whose writer refuses to
    overwrite a file it has not read writes it the first time."""
    path = assignment.new_result_file("lane-a")
    assert not os.path.lexists(path)
    assert (state_home / "lane-a" / ".meta" / "reserved" / path.name).is_file()
    assert results.lane_result(path, {"time": 0.0})["exists"] is False


# the assignment record ---------------------------------------------------------------------------------------------

def test_a_record_of_another_pane_instance_is_stale(state_home: Path) -> None:
    """A bare pane's record is found again by the pane that holds its ID, but speaks only for the instance it was
    written for: once the ID is given to another pane (Herdr reusing it), the record is stale and a new assignment
    starts blank; a pane moved to a new ID keeps its instance and so its record."""
    assignments = store()
    fake = FakeProvider()
    pane = fake.add_pane("editor")
    where = assignments.instance_of(fake, pane)
    assert where is not None and where.provider == "fake" and where.server == "fake:server-1"
    directory = assignments.pane_meta(where)
    written = assignments.rotate(directory, where, pane, "/tmp/result.md", send_id="s1")
    assert assignments.current(directory, where) == written
    assert written["send_id"] == "s1" and written["result_path"] == "/tmp/result.md"
    moved = fake.move(pane)
    there = assignments.instance_of(fake, moved)
    assert there is not None and assignments.current(directory, there) == written  # same instance, new ID
    fake.reuse(pane, "editor")
    again = assignments.instance_of(fake, pane)
    assert again is not None and again.instance != where.instance
    assert assignments.pane_meta(again) == directory  # the same place: found, and judged
    assert assignments.stale(written, again) is True
    assert assignments.current(directory, again) is None
    other_server = assignments.Instance("fake", "fake:server-2", pane, where.instance)
    assert assignments.current(directory, other_server) is None
    updated = assignments.update(directory, again, lambda record: record.update(announced="abc"))
    assert (updated["instance"], updated["send_id"], updated["announced"]) == (again.instance, None, "abc")
    assert updated["target"] == pane
    fake.vanish(pane)
    assert assignments.instance_of(fake, pane) is None


def test_a_lane_and_a_bare_pane_keep_their_records_in_dot_directories(state_home: Path) -> None:
    """<state>/<lane>/.meta/assignment.json and <state>/.pane/<provider>-<server hash>-<pane>/assignment.json: dot
    names, which `lane put` cannot write and the state directory's survey skips. A record is this user's only."""
    assignments = store()
    assert assignments.lane_meta("lane-a") == state_home / "lane-a" / ".meta"
    with pytest.raises(assignments.LaneError, match="no lane name"):
        assignments.lane_meta("w1:p2")
    fake = FakeProvider()
    fake.pane_format = "block:{serial:02d}"
    pane = fake.add_pane("editor")
    where = assignments.instance_of(fake, pane)
    assert where is not None
    directory = assignments.pane_meta(where)
    assert directory.parent == state_home / ".pane"
    assert directory.name.startswith("fake-") and directory.name.endswith("-block_01")
    assert len(directory.name.split("-")[1]) == assignments.SERVER_HASH_LEN
    for name in (".meta", ".pane"):
        assert not PUT_NAME.fullmatch(name)
    lane = assignments.rotate(assignments.lane_meta("lane-a"), where, "lane-a", str(state_home / "lane-a/r.md"))
    assert lane["target"] == "lane-a"
    fresh = assignments.update(assignments.lane_meta("lane-b"), where, lambda record: None, target="lane-b")
    assert (fresh["target"], fresh["send_id"]) == ("lane-b", None)
    path = state_home / "lane-a" / ".meta" / "assignment.json"
    assert json.loads(path.read_text())["send_id"] == lane["send_id"]
    assert path.stat().st_mode & 0o777 == 0o600
    with pytest.raises(ValueError, match="unknown assignment record fields"):
        assignments.write(directory, {"prompt": "the whole brief"})


def test_a_new_assignment_clears_both_digests_and_drops_every_cursor(state_home: Path) -> None:
    """rotate: a new send_id and path, announced, delivered and failure cleared, every caller's cursor gone; a cursor
    is read only for its own send."""
    assignments = store()
    fake = FakeProvider()
    pane = fake.add_pane("editor")
    where = assignments.instance_of(fake, pane)
    assert where is not None
    directory = assignments.lane_meta("lane-a")
    first = assignments.rotate(directory, where, "lane-a", "/r1.md")
    assignments.update(directory, where, lambda record: record.update(
        announced="a1", delivered="d1", failure={"quota": True}))
    assignments.write_cursor(directory, "block:01", first["send_id"], checkpoint=3)
    assignments.write_cursor(directory, "default", first["send_id"], checkpoint=1)
    assert assignments.read_cursor(directory, "block:01", first["send_id"])["checkpoint"] == 3
    assert assignments.read_cursor(directory, "block:01", "another-send") == {}
    second = assignments.rotate(directory, where, "lane-a", "/r2.md")
    assert second["send_id"] != first["send_id"] and second["result_path"] == "/r2.md"
    assert (second["announced"], second["delivered"], second["failure"]) == (None, None, None)
    assert sorted(path.name for path in directory.glob("cursor-*")) == []
    assert assignments.read_cursor(directory, "block:01", first["send_id"]) == {}


def test_a_late_submission_never_drops_a_newer_sends_cursors(state_home: Path) -> None:
    """#234 B3 review: a rotating send whose submission returns after a newer send replaced its snapshot (and a caller
    wrote a cursor for it) drops only cursors older than the record now there: the newer send's cursor stays, as its
    record does."""
    assignments = store()
    fake = FakeProvider()
    pane = fake.add_pane("editor")
    where = assignments.instance_of(fake, pane)
    assert where is not None
    directory = assignments.lane_meta("lane-a")
    old = assignments.rotate(directory, where, "lane-a", "/r0.md")
    assignments.write_cursor(directory, "block:00", old["send_id"], checkpoint=1)
    _, first = assignments.begin(directory, where, "lane-a", rotating=True, result_path="/r1.md")
    _, second = assignments.begin(directory, where, "lane-a", rotating=True, result_path="/r2.md")
    assert assignments.submitted(directory, where, second, "working", rotated=True) is not None
    assignments.write_cursor(directory, "block:01", second["send_id"], checkpoint=2)
    assert assignments.submitted(directory, where, first, "working", rotated=True) is None  # replaced meanwhile
    assert assignments.read_cursor(directory, "block:01", second["send_id"]).get("checkpoint") == 2
    assert [path.name for path in directory.glob("cursor-*")] == ["cursor-block:01"]
    assert assignments.read(directory)["send_id"] == second["send_id"]


def test_a_late_submission_of_a_replaced_pane_instance_keeps_the_new_instances_cursors(state_home: Path) -> None:
    """#234 B3 re-review: a bare pane's directory is its ID's, shared by the panes that hold the ID in turn. A rotating
    send to the first instance whose submission returns after the ID went to a new pane (which sent and wrote a cursor
    meanwhile) finds no record of its own there and drops nothing: the new instance's cursor stays."""
    assignments = store()
    fake = FakeProvider()
    pane = fake.add_pane("editor")
    first = assignments.instance_of(fake, pane)
    assert first is not None
    directory = assignments.pane_meta(first)
    _, hanging = assignments.begin(directory, first, pane, rotating=True, result_path="/r1.md")
    fake.reuse(pane, "editor")  # closed while its submission hangs; the ID goes to a new pane
    second = assignments.instance_of(fake, pane)
    assert second is not None and second != first and assignments.pane_meta(second) == directory
    _, theirs = assignments.begin(directory, second, pane, rotating=True, result_path="/r2.md")
    assert assignments.submitted(directory, second, theirs, "working", rotated=True) is not None
    assignments.write_cursor(directory, "block:02", theirs["send_id"], checkpoint=3)
    assert assignments.submitted(directory, first, hanging, "working", rotated=True) is None
    assert assignments.read_cursor(directory, "block:02", theirs["send_id"]).get("checkpoint") == 3
    assert assignments.read(directory)["send_id"] == theirs["send_id"]


def test_an_announcement_is_claimed_once_for_its_own_send_and_never_for_a_delivered_result(state_home: Path) -> None:
    """#234 B6 review: announce decides and writes in one step under the lock. It writes `announced` (never
    `delivered`) only for the record of its own send (send_id and, given, send time) and pane instance, and only while
    neither digest holds the result: a result already announced is told once, one a wait delivered is no news; another
    result of the same send is announced in turn."""
    assignments = store()
    fake = FakeProvider()
    pane = fake.add_pane("editor")
    where = assignments.instance_of(fake, pane)
    assert where is not None
    directory = assignments.lane_meta("lane-a")
    _, snapshot = assignments.begin(directory, where, "lane-a", rotating=True, result_path="/r1.md", sent=100.0)
    send = snapshot["send_id"]
    assert assignments.announce(directory, where, "another-send", "d1") is None  # a later send's record
    assert assignments.announce(directory, where, send, "d1", sent=99.0) is None  # an addendum since
    fake.reuse(pane, "editor")
    other = assignments.instance_of(fake, pane)
    assert other is not None and other.instance != where.instance
    assert assignments.announce(directory, other, send, "d1") is None  # another pane instance's
    assert (assignments.read(directory) or {}).get("announced") is None  # none of them wrote
    written = assignments.announce(directory, where, send, "d1", sent=100.0)
    assert written is not None and (written["announced"], written["delivered"]) == ("d1", None)
    assert assignments.announce(directory, where, send, "d1", sent=100.0) is None  # told once
    assert assignments.deliver(directory, where, send, {"delivered": "d2"}) is not None
    assert assignments.announce(directory, where, send, "d2") is None  # a wait delivered it
    assert (assignments.read(directory) or {}).get("announced") == "d1"
    again = assignments.announce(directory, where, send, "d3")  # another result of the same send
    assert again is not None and (again["announced"], again["delivered"]) == ("d3", "d2")


def test_concurrent_announcements_of_one_result_claim_it_once(state_home: Path) -> None:
    """#234 B6 review: overlapping lane guard runs (an idle then a done event, each past its settle) announce the same
    result at once: exactly one claims it, so the user is told once."""
    assignments = store()
    fake = FakeProvider()
    where = assignments.instance_of(fake, fake.add_pane("editor"))
    assert where is not None
    directory = assignments.lane_meta("lane-a")
    _, snapshot = assignments.begin(directory, where, "lane-a", rotating=True, result_path="/r1.md")
    start, claims = threading.Barrier(8), []

    def run() -> None:
        start.wait()
        claims.append(assignments.announce(directory, where, snapshot["send_id"], "d1", sent=snapshot["sent"]))

    threads = [threading.Thread(target=run) for _ in range(8)]
    for thread in threads:
        thread.start()
    for thread in threads:
        thread.join()
    assert len(claims) == 8 and len([claim for claim in claims if claim is not None]) == 1


def test_the_caller_is_the_terminal_else_its_as_name_else_default() -> None:
    assignments = store()
    assert assignments.caller({"REX_BLOCK": "block:01a"}, "coord") == "block:01a"
    assert assignments.caller({"HERDR_PANE_ID": "w1:p2"}) == "w1:p2"
    assert assignments.caller({"REX_BLOCK": "block:01a", "HERDR_PANE_ID": "w1:p2", "HERDR_ENV": "1"}) == "w1:p2"
    assert assignments.caller({"REX_BLOCK": "block:01a", "HERDR_PANE_ID": "w1:p2"}) == "block:01a"
    assert assignments.caller({}, "coord") == "coord"
    assert assignments.caller({}) == "default"
    for bad in ("../x", "a b", "-x", ""):  # an empty --as is refused, never taken for no --as
        with pytest.raises(assignments.LaneError, match="must match"):
            assignments.caller({}, bad)
    for bad in ("../x", "a b", "-x", "w1/../../p"):  # a terminal's variable is held to the same rule
        for env in ({"REX_BLOCK": bad}, {"HERDR_PANE_ID": bad}, {"HERDR_PANE_ID": bad, "HERDR_ENV": "1"},
                    {"REX_BLOCK": "block:01a", "HERDR_PANE_ID": bad, "HERDR_ENV": "1"}):
            with pytest.raises(assignments.LaneError, match="must match"):
                assignments.caller(env, "coord")
        with pytest.raises(assignments.LaneError, match="must match"):
            assignments.cursor_path(Path("/state/lane-a/.meta"), bad)


def test_dropping_cursors_goes_on_past_one_that_cannot_be_removed(state_home: Path,
                                                                  monkeypatch: pytest.MonkeyPatch) -> None:
    """drop_cursors removes every cursor it can: one unlink failing (not a missing file) leaves only that one."""
    assignments = store()
    directory = assignments.lane_meta("lane-a")
    for who in ("block:01", "block:02", "default"):
        assignments.write_cursor(directory, who, "s1", checkpoint=1)
    unlink, failed = Path.unlink, []

    def refuse_first(path: Path, missing_ok: bool = False) -> None:
        if not failed:
            failed.append(path.name)
            raise PermissionError(1, "Operation not permitted", str(path))
        unlink(path, missing_ok)

    monkeypatch.setattr(Path, "unlink", refuse_first)
    assert assignments.drop_cursors(directory) == 2
    assert [path.name for path in directory.glob("cursor-*")] == failed


# the usage log -----------------------------------------------------------------------------------------------------

WRITER = """
import sys
sys.path.insert(0, sys.argv[1])
from mux_lane import usage
if len(sys.argv) > 4:
    usage.MAX_BYTES = int(sys.argv[4])
for n in range(int(sys.argv[3])):
    assert usage.record("deliver", send_id=f"{sys.argv[2]}-{n}", caller="block:01", outcome="result",
                        armed=True, latency_s=0.5)
"""


def writers(state_home: Path, count: int, rows: int, max_bytes: int | None = None) -> None:
    env = {**os.environ, "XDG_STATE_HOME": str(state_home.parent)}  # the fixture's machine label (box1) included
    extra = [str(max_bytes)] if max_bytes else []
    procs = [subprocess.Popen([sys.executable, "-c", WRITER, str(LIB), f"w{index}", str(rows), *extra], env=env)
             for index in range(count)]
    assert [proc.wait(timeout=120) for proc in procs] == [0] * count


def lines(path: Path) -> list[dict]:
    return [json.loads(line) for line in path.read_text().splitlines()] if path.exists() else []


def test_the_usage_log_appends_one_line_per_event_under_concurrency(state_home: Path) -> None:
    """Eight writers at once, 150 rows each: every row is one whole line of the log, none lost or interleaved."""
    usage_log = usage()
    writers(state_home, 8, 150)
    log = state_home / "events.jsonl"
    found = lines(log)
    assert len(found) == 8 * 150
    assert sorted(row["send_id"] for row in found) == sorted(f"w{w}-{n}" for w in range(8) for n in range(150))
    assert {(row["ev"], row["machine"], row["v"], row["armed"]) for row in found} == {("deliver", "box1", 1, True)}
    assert all(row["ts"].endswith("Z") for row in found)
    assert log.stat().st_mode & 0o777 == 0o600
    assert usage_log.rows(log) == found


def test_the_usage_log_rotates_once_at_its_bound(state_home: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    """Past MAX_BYTES the next row moves the log to events.jsonl.1 (one rotation: the next replaces it); concurrent
    writers across a rotation still leave whole lines only."""
    usage_log = usage()
    monkeypatch.setattr(usage_log, "MAX_BYTES", 1000)
    log, rotated = state_home / "events.jsonl", state_home / "events.jsonl.1"
    count = 0
    while not rotated.exists():
        assert usage_log.record("send", send_id=f"s{count}", caller="default")
        count += 1
    assert lines(rotated)[0]["send_id"] == "s0" and len(lines(log)) == 1
    assert len(lines(rotated)) + len(lines(log)) == count
    while lines(rotated)[0]["send_id"] == "s0":
        assert usage_log.record("send", send_id=f"s{count}", caller="default")
        count += 1
    assert not log.with_name("events.jsonl.2").exists()
    assert log.stat().st_size < 1000 + 300
    assert (state_home / ".events.jsonl.lock").stat().st_mode & 0o777 == 0o600
    writers(state_home, 6, 100, max_bytes=4000)
    assert all(isinstance(row, dict) for row in lines(log) + lines(rotated))


def test_a_usage_row_names_its_fields_and_never_a_body(state_home: Path) -> None:
    usage_log = usage()
    with pytest.raises(ValueError, match="unknown usage fields"):
        usage_log.record("send", send_id="s1", prompt="the whole brief")
    with pytest.raises(ValueError, match="unknown usage event"):
        usage_log.record("typed", send_id="s1")
    assert usage_log.record("outcome", send_id="s1", outcome="result", result_sha256="ab", checkpoint_kind=None)
    [row] = lines(state_home / "events.jsonl")
    assert set(row) == {"v", "ts", "machine", "ev", "send_id", "outcome", "result_sha256"}


def test_an_unwritable_usage_log_is_no_error(state_home: Path) -> None:
    """A usage log that cannot be written (here a directory in its place: refused even to root) never fails the
    command: record returns False, raises nothing, and rows reads what there is."""
    usage_log = usage()
    (state_home / "events.jsonl").mkdir(parents=True)
    assert usage_log.record("send", send_id="s1", caller="default") is False
    assert usage_log.rows() == []


def test_the_prune_keeps_the_usage_log(state_home: Path) -> None:
    """The prune (lane prune, and close's) removes an old archive, never the usage log, its rotation or the lock its
    rotation takes (an empty file: its mtime never moves)."""
    state_home.mkdir(parents=True)
    old = time.time() - 400 * 86_400
    (state_home / ".archive/gone-g1").mkdir(parents=True)
    for name in ("events.jsonl", "events.jsonl.1", ".events.jsonl.lock"):
        (state_home / name).write_text("{}\n")
    for name in ("events.jsonl", "events.jsonl.1", ".events.jsonl.lock", ".archive/gone-g1"):
        os.utime(state_home / name, (old, old))
    done = pruning.prune(1)
    assert [entry.name for entry in done.removed] == ["gone-g1"]
    assert sorted(path.name for path in state_home.iterdir()) == [".archive", ".events.jsonl.lock", "events.jsonl",
                                                                   "events.jsonl.1"]
