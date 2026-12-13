"""Delegated authority grants (#103, #116): the record a depth-0 root writes for one of its coordinator lanes, right
after the owner's explicit answer, and how a lane record that carries one is read.

A grant is ${XDG_STATE_HOME:-~/.local/state}/lane/grants/<id>.json on the machine of the root that wrote it (never in
a repository): {id, issued_at, expires_at (Unix seconds), capabilities, answer_classes, repo, quote (the owner's
verbatim answer), subject {lane, generation, pane_id, coordinator, machine}, issuer {pane_id, backend},
revoked_at (null while active)}. `lane grant` writes, lists, shows and revokes them (mux_lane/grants.py).

A lane record (start record or mirror) that names a grant (`grant`) or an expiry (`expires`) holds its `allow` list
only while both stand (record_allow): its `expires` a number in the future, and its grant's record here present,
readable, not revoked and not expired, the record's capabilities then cut to the grant's. A mirror (a lane started
from another machine) whose grant record is not on this machine holds until its own `expires`; one present here
that is revoked or expired stops it at once. Anything unreadable holds nothing (fail closed): never None, so the
environment's LOOMATIC_LANE_ALLOW never stands in for a record that names a grant. A never-grantable capability
(push-force, kube-production) is never held through one. Where those capabilities hold, the grant's repository and the
repository's `[authority] never_delegate`, is checked when the command runs (record_scope, lane_auth/scope.py).

skills/forge-pr-workflow/scripts/forge/lanes.py mirrors record_allow (forge-task is installed on its own).
"""
from __future__ import annotations

import json
import math
import re
import time
from pathlib import Path


GRANTS_DIR = "grants"  # under the lane state directory; `grants` is no lane name (mux_lane.config.RESERVED_NAMES)
GRANT_ID = re.compile(r"G-[A-Za-z0-9][A-Za-z0-9-]{0,63}")
# Never grantable, fixed in code (#103): capabilities a grant never carries and a coordinator lane never passes on
# (anything not in mux_lane.config.CAPABILITIES is refused too: an allow-list), and the owner's answer classes a grant
# never delegates. A repository narrows further with `[authority] never_delegate` (capabilities) and
# `owner_only_classes` (answer classes) in .agents/forge.toml on its owning default branch.
NEVER_GRANTABLE_CAPABILITIES = ("push-force", "kube-production")
NEVER_GRANTABLE_CLASSES = (
    "credentials", "login", "billing", "paid-usage", "delete-unmerged", "production-data", "funds",
    "settings-access", "principle-change",
)
ANSWER_CLASS = re.compile(r"[a-z][a-z0-9-]{0,47}")
DEFAULT_EXPIRY_DAYS = 14
MAX_EXPIRY_DAYS = 90


def lane_state(environ: dict[str, str]) -> Path:
    """The lane state directory the guard reads: ${XDG_STATE_HOME:-$HOME/.local/state}/lane."""
    return Path(environ.get("XDG_STATE_HOME") or Path(environ.get("HOME") or Path.home()) / ".local/state") / "lane"


def timestamp(value: object) -> float | None:
    """A record's Unix time: a finite int or float, never a bool or a string; None for anything else."""
    if type(value) not in (int, float):
        return None
    number = float(value)  # type: ignore[arg-type]
    return number if math.isfinite(number) else None


def never_class(name: str) -> bool:
    """Whether an answer class is one a grant never delegates (NEVER_GRANTABLE_CLASSES, singular or plural)."""
    lowered = name.strip().lower()
    return any(lowered in (fixed, fixed.removesuffix("s"), fixed + "s") for fixed in NEVER_GRANTABLE_CLASSES)


def grant_file(state: Path, grant_id: object) -> Path | None:
    """The grant record's path, or None for an ID that is not one (GRANT_ID)."""
    if not isinstance(grant_id, str) or not GRANT_ID.fullmatch(grant_id):
        return None
    return state / GRANTS_DIR / f"{grant_id}.json"


def read_grant(state: Path, grant_id: object) -> tuple[dict | None, str]:
    """(the grant record, "") or (None, why): "missing" when no record has that ID here, else why it is unusable."""
    path = grant_file(state, grant_id)
    if path is None:
        return None, f"{grant_id!r} is not a grant ID"
    try:
        text = path.read_text()
    except FileNotFoundError:
        return None, "missing"
    except (OSError, UnicodeError):
        return None, "its record is unreadable"
    try:
        data = json.loads(text)
    except ValueError:
        return None, "its record is not JSON"
    if not isinstance(data, dict) or data.get("id") not in (None, grant_id):
        return None, "its record is malformed"
    return data, ""


def grant_problem(grant: dict, now: float | None = None) -> str | None:
    """Why a grant record does not stand now (revoked, expired, malformed), or None when it is active."""
    now = time.time() if now is None else now
    if grant.get("revoked_at") is not None:
        return "revoked"
    expires = timestamp(grant.get("expires_at"))
    if expires is None:
        return "its expiry is unreadable"
    if expires <= now:
        return "expired"
    caps = grant.get("capabilities")
    if not isinstance(caps, list) or not all(isinstance(cap, str) for cap in caps):
        return "its capabilities are unreadable"
    return None


def grant_caps(grant: dict) -> set[str]:
    caps = grant.get("capabilities")
    return {cap for cap in caps if isinstance(cap, str)} if isinstance(caps, list) else set()


def record_allow(data: dict, *, mirror: bool, state: Path, now: float | None = None) -> set[str]:
    """What a lane record's `allow` grants now (module docstring): its list, unless the record names an `expires`
    that is not a number in the future (nothing), or a `grant` whose record here does not stand (nothing; a mirror's
    grant with no record here holds until the mirror's own `expires`); with an active grant, only what the grant
    carries too."""
    now = time.time() if now is None else now
    allowed = {str(item) for item in data.get("allow") or []}
    if "expires" in data:
        expires = timestamp(data.get("expires"))
        if expires is None or expires <= now:
            return set()
    if "grant" not in data:
        return allowed
    never = set(NEVER_GRANTABLE_CAPABILITIES)  # never held through a grant, whatever a record says
    grant, why = read_grant(state, data.get("grant"))
    if grant is None:
        # The grant lives with the root that wrote it: a lane started from another machine holds by its mirror's
        # own expiry (checked above, and required here).
        return allowed - never if mirror and why == "missing" and "expires" in data else set()
    if grant_problem(grant, now) is not None:
        return set()
    return (allowed & grant_caps(grant)) - never


def record_scope(data: dict, *, mirror: bool, state: Path) -> str | None:
    """Where a lane record's grant-derived capabilities hold (lane_auth/scope.py): None for a record that names no
    grant; else its grant's `repo` ("*", or the path of the one repository); "*" for a mirror whose grant record is
    not on this machine (a grant bound to a path never reaches a lane on another machine: lane grant add and a
    coordinator lane's delegation refuse it); "" (no repository) for a grant record that is unreadable or names a
    repository that is no string."""
    if "grant" not in data:
        return None
    grant, why = read_grant(state, data.get("grant"))
    if grant is None:
        return "*" if mirror and why == "missing" else ""
    repo = grant.get("repo", "*")  # a grant naming no repository holds in any, as "*" (never_delegate still holds)
    return repo if isinstance(repo, str) else ""
