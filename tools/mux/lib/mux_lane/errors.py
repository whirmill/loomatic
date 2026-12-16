"""Errors shown to the user."""
from __future__ import annotations


class LaneError(Exception):
    """A step that needs the coordinator: message, exit code."""

    def __init__(self, message: str, code: int = 1) -> None:
        super().__init__(message)
        self.code = code


class Unreachable(LaneError):
    """The lane's machine does not answer over SSH (as opposed to an answer that is a refusal)."""


class StateLockBusy(LaneError):
    """The lane state directory lock remained held past its timeout (never a lane result)."""

    def __init__(self, message: str = "state lock busy (not a lane result)", code: int = 1) -> None:
        super().__init__(message, code)


class LoginFailed(LaneError):
    """The harness's own login check ran and reported no usable login (not a missing CLI, a timeout, an invalid
    model or a missing cwd): the one preflight failure a role's chain walk skips (and a quota marker)."""
