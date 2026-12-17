#!/usr/bin/env python3
"""The Codex coordinator wake on the wait engine (stage 13 B8, D18, #234), in process against the in-memory fake
provider, for each backend in turn (test_lane_generic.py's Engine).

A wait or watch with a Codex thread (--thread, CODEX_THREAD_ID) judges by the assignment record like any other and
gives its outcome to `codex queue --thread <id> --message <outcome>`, bounded by the module constant
CODEX_QUEUE_TIMEOUT_S. Only an exit 0 of the queue writes the record's `delivered` and the caller's cursor. When it
fails, a multiplexer notification tells the user instead: a result it told is recorded `announced` only, still unread,
so the next wait returns it; a notification that was not shown records nothing.
"""
from __future__ import annotations

import hashlib
import json
import shutil
import time
from collections.abc import Iterator
from pathlib import Path

import pytest

import fake_rex_hygiene as hygiene
import mux_shared
from test_lane_core import no_auto_prune
from test_lane_generic import Engine

RESULT = "findings\nRESULT: done\n"


@pytest.fixture(scope="module", autouse=True)
def _hygiene() -> Iterator[None]:
    hygiene.install()
    with no_auto_prune():
        yield


@pytest.fixture(params=mux_shared.BACKEND_NAMES)
def engine(request: pytest.FixtureRequest, monkeypatch: pytest.MonkeyPatch) -> Iterator[Engine]:
    """The lane engine in process on one backend name, the fake provider standing in for it (test_lane_generic)."""
    base = hygiene.mkdtemp("lane codex wake ")
    try:
        yield Engine(request.param, base, monkeypatch)
    finally:
        shutil.rmtree(base, ignore_errors=True)


def fake_codex(engine: Engine, body: str) -> Path:
    """`codex` on the engine's PATH running `body` (sh) after logging its arguments, one call a line: the log."""
    calls = engine.base / "codex-calls.log"
    script = engine.base / "bin" / "codex"
    script.write_text(f'#!/bin/sh\nprintf "%s\\n" "$*" >> "{calls}"\n{body}\n')
    script.chmod(0o755)
    return calls


def digest(path: Path) -> str:
    return hashlib.sha256(path.read_bytes()).hexdigest()


def finished_pane(engine: Engine) -> tuple[str, Path]:
    """A bare agent sent a task with a new result file (`send <name> --new-result`: a pane ID cannot take one), which
    it then wrote and went idle: (pane, result file)."""
    pane = engine.fake.add_pane("editor", agent="idle", agent_name="bare-a")
    assert engine.run("send", "bare-a", "task", "--no-wait", "--new-result")[0] == 0
    record, _ = record_and_cursor(engine, pane)
    path = Path(record["result_path"])
    engine.fake.table[pane].agent = "idle"
    path.write_text(RESULT)
    return pane, path


def record_and_cursor(engine: Engine, pane: str) -> tuple[dict, dict]:
    """The pane's assignment record and the coordinator's (the caller's) cursor for its send."""
    store = engine.modules["assignments"]
    where = store.instance_of(engine.fake, pane)
    assert where is not None
    directory = store.pane_meta(where)
    record = store.current(directory, where)
    assert record is not None
    return record, store.read_cursor(directory, engine.fake.own, record["send_id"])


def usage_rows(engine: Engine, ev: str) -> list[dict]:
    path = engine.modules["usage"].path()
    rows = [json.loads(line) for line in path.read_text().splitlines()] if path.exists() else []
    return [row for row in rows if row["ev"] == ev]


def test_a_codex_queue_timeout_notifies_and_leaves_the_result_unread(engine: Engine,
                                                                     monkeypatch: pytest.MonkeyPatch) -> None:
    """A `codex queue` that outlasts its bound is cut there; the notification shown instead records the result
    `announced`, not `delivered`, and moves no cursor: the caller's next wait returns the result, and only then is
    it delivered."""
    monkeypatch.setattr(engine.modules["processes"], "CODEX_QUEUE_TIMEOUT_S", 0.4)
    calls = fake_codex(engine, "exec sleep 10")
    pane, path = finished_pane(engine)
    started = time.monotonic()
    code, out, err = engine.run("wait", pane, "--thread", "t-1", "--no-detach", "--timeout-min", "0.05")
    elapsed = time.monotonic() - started
    assert code == 0, (out, err)
    assert elapsed < 5.0, f"codex queue was not cut at its bound ({elapsed:.2f} s)"
    assert calls.read_text().startswith("queue --thread t-1 --message "), calls.read_text()
    assert "RESULT: done" in calls.read_text()
    assert [title for title, *_ in engine.fake.notices] == [f"Lane {pane} needs its coordinator"]
    log = engine.state.state_path(pane, ".log").read_text()
    assert "codex queue timed out after 0.4 s" in log and "fell back to a" in log, log
    record, cursor = record_and_cursor(engine, pane)
    assert (record["announced"], record["delivered"]) == (digest(path), None)
    assert "result" not in cursor, cursor
    assert [(row["outcome"], row["result_sha256"]) for row in usage_rows(engine, "announce")] == [
        ("result", digest(path))]
    assert usage_rows(engine, "deliver") == []
    # Still unread: the next wait returns it at once and writes it delivered.
    code, out, err = engine.run("wait", pane, "--foreground", "--timeout-min", "0.02")
    assert code == 0 and f"{path} ends with 'RESULT: done'" in out, (out, err)
    record, cursor = record_and_cursor(engine, pane)
    assert (record["announced"], record["delivered"], cursor["result"]) == (digest(path),) * 3


def test_a_watch_whose_codex_wake_falls_back_leaves_the_result_unread(engine: Engine,
                                                                      monkeypatch: pytest.MonkeyPatch) -> None:
    """A detached watch's wake is the same: a failed `codex queue` and a notification shown record its lane's result
    `announced` only, and the next wait returns it."""
    calls = fake_codex(engine, "echo 'no app-server' >&2\nexit 1")
    monkeypatch.setattr(engine.modules["watching"], "detach", lambda: True)  # this process is the detached watch
    pane = engine.lane("lane-w")
    store = engine.modules["assignments"]
    where = store.instance_of(engine.fake, pane)
    assert where is not None
    # The pane's server and instance, as `lane start` records them: a watch finds the lane's record without asking.
    engine.state.update_record(engine.state.state_path("lane-w", ".lane"),
                               lambda data: data.update(server=where.server, instance=where.instance))
    assert engine.run("send", "lane-w", "task", "--no-wait", "--new-result")[0] == 0
    record = store.current(store.lane_meta("lane-w"), where)
    assert record is not None
    path = Path(record["result_path"])
    engine.fake.table[pane].agent = "idle"
    path.write_text(RESULT)
    code, out, err = engine.run("watch", "lane-w", "--thread", "t-2", "--timeout-min", "0.05")
    assert code == 0, (out, err)
    assert calls.read_text().startswith("queue --thread t-2 --message "), calls.read_text()
    assert [title for title, *_ in engine.fake.notices] == ["Lane lane-w: watch event"]
    after = store.current(store.lane_meta("lane-w"), where)
    assert after is not None and (after["announced"], after["delivered"]) == (digest(path), None)
    code, out, err = engine.run("wait", "lane-w", "--foreground", "--timeout-min", "0.02")
    assert code == 0 and f"{path} ends with 'RESULT: done'" in out, (out, err)
    after = store.current(store.lane_meta("lane-w"), where)
    assert after is not None and after["delivered"] == digest(path)


def queue_calls(calls: Path) -> list[str]:
    """The `codex queue` calls the fake logged (a message's further lines are not calls)."""
    return [line for line in calls.read_text().splitlines() if line.startswith("queue --thread ")]


def test_only_a_queue_that_exits_0_delivers_and_an_unshown_notice_records_nothing(
        engine: Engine, monkeypatch: pytest.MonkeyPatch) -> None:
    """A failed `codex queue` whose notification was not shown either records neither digest (nobody was told); one
    that exits 0 writes `delivered` and the caller's cursor and shows no notification (one wake, never two), and a
    re-armed wait then stays silent on the result."""
    calls = fake_codex(engine, "exit 1")
    asked: list[str] = []

    def unshown(title: str, _body: str, **_kwargs: object) -> str:
        asked.append(title)
        return "no terminal took it"
    monkeypatch.setattr(engine.fake, "notice", unshown)
    pane, path = finished_pane(engine)
    code, out, err = engine.run("wait", pane, "--thread", "t-3", "--no-detach", "--timeout-min", "0.05")
    assert code == 0, (out, err)
    assert len(queue_calls(calls)) == 1 and asked == [f"Lane {pane} needs its coordinator"], (calls.read_text(), asked)
    record, cursor = record_and_cursor(engine, pane)
    assert (record["announced"], record["delivered"]) == (None, None)
    assert "result" not in cursor, cursor
    assert "notification not shown: no terminal took it" in engine.state.state_path(pane, ".log").read_text()
    # The wake that succeeds: a fresh call log and no notice asked for, so both below are this wait's alone.
    calls.unlink()
    asked.clear()
    calls = fake_codex(engine, "exit 0")
    code, out, err = engine.run("wait", pane, "--thread", "t-3", "--no-detach", "--timeout-min", "0.05")
    assert code == 0, (out, err)
    queued = queue_calls(calls)
    assert len(queued) == 1 and queued[0].startswith("queue --thread t-3 --message "), calls.read_text()
    assert "RESULT: done" in calls.read_text()
    assert asked == [] and engine.fake.notices == [], (asked, engine.fake.notices)
    record, cursor = record_and_cursor(engine, pane)
    assert (record["announced"], record["delivered"], cursor["result"]) == (None, digest(path), digest(path))
    code, out, err = engine.run("wait", pane, "--foreground", "--timeout-min", "0.005")
    assert code == 0 and "wait timed out" in out and "RESULT: done" not in out, (out, err)


def test_a_watch_over_machines_whose_codex_wake_falls_back_announces_its_local_results(
        engine: Engine, monkeypatch: pytest.MonkeyPatch) -> None:
    """A watch over lanes here and on another machine judges this machine's lanes in a child (fan_out_watch) that
    hands its deliveries back. When the Codex wake falls back to a notification, a local lane's result is recorded
    `announced` here, never `delivered`, and the caller's cursor stays put: its next wait returns the result."""
    calls = fake_codex(engine, "exit 1")
    watching, forwarding, delivery = (engine.modules[name] for name in ("watching", "forwarding", "delivery"))
    monkeypatch.setattr(watching, "detach", lambda: True)  # this process is the detached watch
    pane = engine.lane("lane-m")
    store = engine.modules["assignments"]
    where = store.instance_of(engine.fake, pane)
    assert where is not None
    engine.state.update_record(engine.state.state_path("lane-m", ".lane"),
                               lambda data: data.update(server=where.server, instance=where.instance))
    assert engine.run("send", "lane-m", "task", "--no-wait", "--new-result")[0] == 0
    record = store.current(store.lane_meta("lane-m"), where)
    assert record is not None
    path = Path(record["result_path"])
    engine.fake.table[pane].agent = "idle"
    path.write_text(RESULT)

    def fan_out(lanes: list[str], minutes: float) -> tuple[str, int, list]:
        """The local group's child: it judged lane-m's result and printed it to this process (delivery.exported)."""
        found = delivery.view("lane-m", engine.fake.own)
        row = delivery.exported(delivery.Staged(found, "result", {"sha256": digest(path), "line": "RESULT: done",
                                                                  "state": "idle", "file": str(path)}))
        answer = forwarding.Answer(0, f"Lane lane-m: {path} ends with 'RESULT: done'.\n", {"deliveries": [row]})
        return answer.stdout, 0, [forwarding.Pending(answer, ["lane-m"], local=True, who=engine.fake.own)]
    monkeypatch.setattr(watching, "any_forwarded", lambda lanes: True)
    monkeypatch.setattr(watching, "fan_out_watch", fan_out)
    code, out, err = engine.run("watch", "lane-m", "far-b", "--thread", "t-4", "--timeout-min", "0.05")
    assert code == 0, (out, err)
    assert len(queue_calls(calls)) == 1, calls.read_text()
    assert [title for title, *_ in engine.fake.notices] == ["Lane lane-m,far-b: watch event"]
    after = store.current(store.lane_meta("lane-m"), where)
    assert after is not None and (after["announced"], after["delivered"]) == (digest(path), None)
    assert "result" not in store.read_cursor(store.lane_meta("lane-m"), engine.fake.own, after["send_id"])
    code, out, err = engine.run("wait", "lane-m", "--foreground", "--timeout-min", "0.02")
    assert code == 0 and f"{path} ends with 'RESULT: done'" in out, (out, err)
