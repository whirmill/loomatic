"""The test kit's seam for module constants (loomatic_testkit.constants): the overrides go into one JSON variable with
the plugin's marker, and a later set merges over an earlier one instead of replacing it."""
from __future__ import annotations

import json

from loomatic_testkit import plugin
from loomatic_testkit.constants import TEST_CONSTANTS, TEST_MARKER, constants, merged


def test_constants_carry_the_overrides_and_the_runs_marker() -> None:
    env = constants({"mux_lane.config.JOB_MIN_S": 0})
    assert json.loads(env[TEST_CONSTANTS]) == {"mux_lane.config.JOB_MIN_S": 0}
    assert TEST_MARKER == plugin.TEST_HOME
    assert env[TEST_MARKER]  # the plugin's marker for this run, so an environment built from scratch gets it too


def test_later_constants_merge_over_earlier_ones() -> None:
    base = {"PATH": "/bin", **constants({"a.A": 1, "a.B": 2})}
    assert json.loads(constants({"a.B": 3}, base)[TEST_CONSTANTS]) == {"a.A": 1, "a.B": 3}
    both = merged(base, {"HOME": "/h", **constants({"a.C": 4})})
    assert (both["PATH"], both["HOME"]) == ("/bin", "/h")
    assert json.loads(both[TEST_CONSTANTS]) == {"a.A": 1, "a.B": 2, "a.C": 4}
    assert merged(base, {"HOME": "/h"})[TEST_CONSTANTS] == base[TEST_CONSTANTS]


def test_a_marker_extra_sets_wins_over_the_runs() -> None:
    # A negative case sets the marker empty beside its constants: merging keeps it empty (the seam stays off).
    base = {"PATH": "/bin", **constants({"a.A": 1})}
    off = merged(base, {**constants({"a.B": 2}), TEST_MARKER: ""})
    assert off[TEST_MARKER] == ""
    assert json.loads(off[TEST_CONSTANTS]) == {"a.A": 1, "a.B": 2}
    assert merged(base, {**constants({"a.B": 2}), TEST_MARKER: "/other"})[TEST_MARKER] == "/other"
    assert merged(base, constants({"a.B": 2}))[TEST_MARKER] == base[TEST_MARKER]  # none in extra: the run's
