"""Shared vocabulary of the lane authority guard: the capabilities, a refusal, what the guard cannot read
(Uncheckable) and the limits and messages of its readings.
"""
from __future__ import annotations

from dataclasses import dataclass


CAPABILITIES = ("merge", "forge-ready", "forge-finish", "push-mirror", "delete-merged", "push-force",
                "kube-production")
PUSH_CAPABILITIES = ("push-mirror", "merge", "push-force")  # what the lane's pre-push check enforces
GIT_TIMEOUT = 5

BACKGROUND_GUIDANCE: dict[str, str] = {
    "claude": (
        "For long one-shot jobs, use `mux-job run <name> -- <cmd>` and wait with `mux-job wait <name>` "
        "in a Bash call with `run_in_background: true` (or use `run_in_background: true` directly for "
        "short command-scoped waits); for persistent services, use `mux-service start <name> -- <cmd>`."
    ),
    "codex": (
        "For long one-shot jobs, use `mux-job run <name> -- <cmd>` and wait with "
        "`mux-job wait <name> --foreground` (polled with `write_stdin` in embedded lanes); "
        "for persistent services, use `mux-service start <name> -- <cmd>`."
    ),
    "agy": (
        "For long one-shot jobs, use `mux-job run <name> -- <cmd>` and wait with `run_command` "
        "`mux-job wait <name> --foreground` using `WaitMsBeforeAsync`; "
        "for persistent services, use `mux-service start <name> -- <cmd>`."
    ),
    "pi": (
        "For long one-shot jobs, use `mux-job run <name> -- <cmd>` and call the `job_wait` tool "
        "(`{\"jobs\": [\"<name>\"]}`); for persistent services, use `mux-service start <name> -- <cmd>`."
    ),
}
DEFAULT_BACKGROUND_GUIDANCE = (
    "For long one-shot jobs, use `mux-job run <name> -- <cmd>` and wait with "
    "`mux-job wait <name> --foreground`; for persistent services, use `mux-service start <name> -- <cmd>`."
)


class Uncheckable(Exception):
    """Shell text or a command the guard cannot read with certainty: refused, never allowed."""

    def __init__(self, what: str) -> None:
        super().__init__(what)
        self.what = what


class NoRealGit(Exception):
    """No real git outside the lane's shims for a check the guard runs itself: the check is refused (fail closed),
    never skipped. Not an Uncheckable, so no reading that tolerates text it cannot read can swallow it."""

    def __init__(self, what: str) -> None:
        super().__init__(what)
        self.what = what


MAX_DEPTH = 8  # nested shell command lines (sh -c, eval, $(...)) the guard reads; deeper is refused
TOO_COMPLEX = "too many nested shell readings"
UNBALANCED = "unbalanced quotes or an unclosed substitution"
BACKGROUND = "backgrounding with &"


@dataclass
class Refusal:
    capability: str | None
    what: str
    # Why a capability the lane holds does not hold here (a delegated grant's repository, the repository's
    # `[authority] never_delegate`, a policy it cannot read: lane_auth/scope.py); None when that is not the reason.
    scope: str | None = None
