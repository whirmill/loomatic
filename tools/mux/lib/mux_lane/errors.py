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


class StartupError(LaneError):
    """The harness came up on an error before any prompt: Rex reported its program status `error`, or its error line
    (config.ERROR_LINE) is on the last lines of its first screen (`detail`). The start judges it (starting.py): a
    quota or credit error of its harness rolls the start back; any other leaves the lane running, as before (#221)."""

    def __init__(self, name: str, detail: str) -> None:
        super().__init__(f"{name}: its harness shows an error at startup: {detail[:300]}")
        self.detail = detail


class StartupQuota(LaneError):
    """A start rolled back on its harness's quota or credit error before any prompt (its marker set): `reason` is the
    skip a role's chain walk records ("startup quota error: ..."). Forwarded back to the coordinator in the trailer
    (`startup_quota`), as LoginFailed's `login_failed`."""

    def __init__(self, message: str, reason: str, code: int = 1) -> None:
        super().__init__(message, code)
        self.reason = reason
