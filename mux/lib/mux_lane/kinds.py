"""The closed sets of lane states the engine and the delivery ledger branch on, as enums.

A function that branches on one of them is an exhaustive `match` ending in `assert_never`, which
scripts/check_lane_types.py (basedpyright) proves covers every member: a new member is a type error at
each such branch, not a silent fall-through. The string enums are StrEnum: each member equals, hashes
and serializes (JSON, f-strings, sorted sets) as its value, so the records, events and rows that carry
them stay the same plain strings.
"""
from __future__ import annotations

from enum import Enum, StrEnum


class Outcome(StrEnum):
    """A lane's situation, one per observation (engine.judge), most important first (engine.OUTCOMES)."""

    RESULT = "result"
    CHECKPOINT = "checkpoint"
    BLOCKED = "blocked"
    GONE = "gone"
    FAILED = "failed"
    SETTLED = "settled"
    QUIET = "quiet"
    IDLE_ON_JOB = "idle-on-job"
    IDLE = "idle"
    WORKING = "working"
    ERROR = "error"

    @classmethod
    def of(cls, value: object) -> Outcome | None:
        """The member named by a value read from a record or a remote row; None for anything else."""
        try:
            return cls(value) if isinstance(value, str) else None
        except ValueError:
            return None


class Submitted(StrEnum):
    """What the submission of a prompt showed (a send marker's `submitted`): the harness reported
    work, stopped on a dialog or exited on it; or nothing showed within the submit bound."""

    WORKING = "working"
    BLOCKED = "blocked"
    EXITED = "exited"
    UNCONFIRMED = "unconfirmed"

    @classmethod
    def of(cls, value: object) -> Submitted | None:
        """The member a send marker records; None when it records none (it predates `submitted`) or another."""
        try:
            return cls(value) if isinstance(value, str) else None
        except ValueError:
            return None


class Delivery(Enum):
    """Where this send's result stands with the coordinator (the send marker's `delivered` and `acked`)."""

    NONE = "none"  # no result delivered for this send
    PREDATES_ACK = "predates-ack"  # delivered before acknowledgements existed: counts as acknowledged
    UNACKED = "unacked"  # delivered, not acknowledged yet: owed
    ACKED = "acked"  # delivered and acknowledged (that event, or a delivery of the same digest)
