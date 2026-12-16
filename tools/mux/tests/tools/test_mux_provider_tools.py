"""lane-heavy's sidebar status and the notifier's terminal names in process, against the in-memory fake provider.

lane-heavy shows a queued wait beside every terminal it runs in (mux_provider.terminals: a Rex block outside a nested
Herdr pane, a live Herdr pane) through the provider's sidebar_status, as a child record with the queued badge, and
clears it; the notifier names the root's terminal through the provider's describe. Each provider's own rendering
(OSC 7501, pane metadata, `block inspect`, `pane get`) is the contract suite's (test_mux_provider_contract.py) and
the tools' subprocess suites' (test_lane_heavy, test_mux_notify).
"""
from __future__ import annotations

import os

import pytest

import mux_heavy
import mux_notify
import mux_provider
from fake_provider import FakeProvider


@pytest.mark.parametrize(("env", "expected"), [
    ({"REX_BLOCK": "block:01"}, [("rex", {"block_id": "block:01"})]),
    ({"REX_BLOCK": "block:01", "HERDR_ENV": "1", "HERDR_PANE_ID": "w1:p2", "HERDR_SOCKET_PATH": "/s"},
     [("herdr", {"pane_id": "w1:p2"})]),
    ({"REX_BLOCK": "block:01", "HERDR_PANE_ID": "w1:p2", "HERDR_SOCKET_PATH": "/s"},
     [("rex", {"block_id": "block:01"}), ("herdr", {"pane_id": "w1:p2"})]),
    ({"HERDR_PANE_ID": "w1:p2"}, []),  # no server socket: not a live Herdr pane
    ({}, []),
])
def test_terminals_are_the_providers_this_process_runs_in(env: dict[str, str], expected: list) -> None:
    assert mux_provider.terminals(env) == expected


def test_a_queued_wait_is_a_child_status_beside_each_terminal_and_clears(monkeypatch: pytest.MonkeyPatch) -> None:
    fakes: dict[str, FakeProvider] = {}

    def build(name: str, tool: str = "mux-job", error: object = None) -> FakeProvider:
        assert tool == "lane-heavy"
        return fakes.setdefault(name, FakeProvider())

    monkeypatch.setattr(mux_provider, "provider", build)
    monkeypatch.setattr(mux_provider, "terminals", lambda env: [("rex", {"block_id": "block:01"}),
                                                                 ("herdr", {"pane_id": "w1:p2"})])
    mux_heavy.show_queued("heavy: queued (2 slots busy)")
    mux_heavy.show_queued(None)
    record = f"lane-heavy-{os.getpid()}"
    for name, ids in (("rex", {"block_id": "block:01"}), ("herdr", {"pane_id": "w1:p2"})):
        rows = [(row["ids"], row["state"], row["text"], row["record"], row["badge"], row["source"])
                for row in fakes[name].sidebar]
        assert rows == [(ids, "working", "heavy: queued (2 slots busy)", record, "heavy: queued", "lane-heavy"),
                        (ids, "clear", "", record, "heavy: queued", "lane-heavy")]


def test_a_provider_failure_never_fails_lane_heavy(monkeypatch: pytest.MonkeyPatch) -> None:
    def broken(*_: object, **__: object) -> FakeProvider:
        raise RuntimeError("no multiplexer")

    monkeypatch.setattr(mux_provider, "provider", broken)
    monkeypatch.setattr(mux_provider, "terminals", lambda env: [("rex", {"block_id": "block:01"})])
    mux_heavy.show_queued("heavy: queued (1 slots busy)")  # display only: nothing raised


def test_the_notifier_names_the_terminal_through_describe(monkeypatch: pytest.MonkeyPatch) -> None:
    fake = FakeProvider(workspaces={"ws1": "loomatic"})
    pane = fake.add_pane("coord")
    asked: list[tuple[str, str]] = []

    def build(name: str, tool: str = "mux-job", error: object = None) -> FakeProvider:
        asked.append((name, tool))
        return fake

    monkeypatch.setattr(mux_provider, "provider", build)
    message = mux_notify.compose("Claude Code", "repo", "Why?", herdr_pane=pane)
    assert message.body.startswith("Herdr loomatic / coord on ")
    message = mux_notify.compose("Claude Code", "repo", "Why?", block=pane)
    assert message.body.startswith("Rex loomatic / coord on ")
    assert asked == [("herdr", "mux-notify"), ("rex", "mux-notify")]
    fake.vanish(pane)
    assert mux_notify.compose("Codex", "repo", "", block=pane).body.startswith(f"Rex {pane} on ")
