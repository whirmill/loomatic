"""Refusal messages: the text guard's entry point (refusal_reason), the coordinator's backgrounding `&` rule and
the message of each refusal.
"""
from __future__ import annotations

import os

from .base import (
    BACKGROUND, BACKGROUND_GUIDANCE, DEFAULT_BACKGROUND_GUIDANCE, MAX_DEPTH, NoRealGit, Refusal, TOO_COMPLEX,
    Uncheckable,
)
from .wrappers import SHELL_CANDIDATE_BUDGET
from .lanes import in_lane, lane_grants
from .guard import Guard


def refusal_reason(command: str, cwd: str | None, environ: dict[str, str] | None = None,
                   *, harness: str | None = None) -> str | None:
    environ = dict(os.environ if environ is None else environ)
    if not command.strip():
        return None
    if not in_lane(environ):  # LOOMATIC_LANE, or a lane started before the rename (lanes.former_lane)
        return coordinator_reason(command, cwd, environ, harness=harness)
    lane, allowed, scope = lane_grants(environ)
    try:
        refusal = Guard(cwd, environ, allowed=allowed, scope=scope).check(command)
    except (Uncheckable, NoRealGit) as error:
        refusal = Refusal(None, error.what)
    except Exception:  # noqa: BLE001 - fail closed: a command the guard cannot read is refused
        refusal = Refusal(None, "an internal error of the guard while reading it")
    if refusal is None:
        return None
    return explain(lane, allowed, refusal, harness=harness)


def guard_failure_reason(cause: str) -> str:
    """A lane's refusal when the guard itself could not decide (`cause`): fail closed, with the fix."""
    return (f"The lane authority guard could not check this command ({cause}), so this lane refuses it (fail "
            "closed). Retry it; if it persists, rerun python3 scripts/bootstrap.py install --yes "
            "--skip-dependency-install from the Loomatic checkout (mux component), or ask the coordinator to run the "
            "step. (Lane authority guard: friction against mistakes, not a security boundary.)")


COORDINATOR_LAYER = "Background `&` guard of the root contract"


def coordinator_reason(command: str, cwd: str | None, environ: dict[str, str], *,
                       harness: str | None = None) -> str | None:
    """A root session outside any lane (a coordinator): only backgrounding `&` is refused, with the harness's
    guidance (Guard background_only). No capability is checked, and text the guard cannot read, or an error while
    reading it, is allowed: a coordinator holds every capability, so nothing fails closed here."""
    try:
        refusal = Guard(cwd, environ, background_only=True).check(command)
    except Exception:  # noqa: BLE001 - unreadable text (Uncheckable) or a guard bug: a root session is not blocked
        return None
    if refusal is None or refusal.what != BACKGROUND:
        return None
    guidance = BACKGROUND_GUIDANCE.get(harness or "", DEFAULT_BACKGROUND_GUIDANCE)
    return (f"Root sessions do not background commands with `&` (untracked background jobs leak out of the shell "
            f"and lose exit status). {guidance} Do not work around this with `nohup ... &` or subshells. "
            f"({COORDINATOR_LAYER}: friction against mistakes, not a security boundary.)")


def explain(lane: str, allowed: set[str], refusal: Refusal, *, harness: str | None = None,
            layer: str = "Lane authority guard") -> str | None:
    """The refusal's message for lane (None when the lane holds its capability)."""
    note = f"({layer}: friction against mistakes, not a security boundary.)"
    if refusal.capability is None and refusal.what == TOO_COMPLEX:
        return (f"Lane {lane} cannot run this command: it nests more shell command lines than the guard checks "
                f"({SHELL_CANDIDATE_BUDGET} readings, {MAX_DEPTH} levels). Write it as a script file or split it; do not work "
                f"around this. {note}")
    if refusal.capability is None and refusal.what != BACKGROUND:
        return (f"Lane {lane} cannot run this command: the guard cannot read it with certainty ({refusal.what}), "
                "and what it cannot read it refuses. Write it as plainer shell or a script file, or ask the "
                f"coordinator; do not work around this. {note}")
    if refusal.capability is None:
        guidance = BACKGROUND_GUIDANCE.get(harness or "", DEFAULT_BACKGROUND_GUIDANCE)
        return (f"Lane {lane} cannot background commands with `&` (untracked background jobs leak out of "
                f"the shell and lose exit status). {guidance} Do not work around this with `nohup ... &` or "
                f"subshells. {note}")
    if refusal.capability in allowed and refusal.scope:
        return (f"Lane {lane} holds the {refusal.capability} capability through a delegated grant, but not for "
                f"{refusal.what} here: {refusal.scope}. Do not work around this: ask the coordinator, who runs the "
                f"step itself. {note}")
    if refusal.capability in allowed:
        return None
    granted = ", ".join(sorted(allowed)) or "none"
    return (f"Lane {lane} lacks the {refusal.capability} capability needed for {refusal.what} "
            f"(granted: {granted}). Do not work around this: ask the coordinator, who runs the step itself "
            f"or grants it with lane allow {lane} +{refusal.capability}. {note}")


EXEC_LAYER = "Lane authority guard, at exec time"
