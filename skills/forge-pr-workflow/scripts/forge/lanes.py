"""What a delegated lane may run."""
from __future__ import annotations

import json
import math
import os
import re
import shutil
import subprocess
import time
import tomllib
from pathlib import Path

LANE_STEPS = {"ready": "forge-ready", "finish": "forge-finish"}


UNNAMED_LANE = "(unnamed)"  # a lane whose name is gone (mux/lib/lane_authority.py)
LANE_VAR = "LOOMATIC_LANE"  # every lane variable: LOOMATIC_LANE<suffix> (mux/lib/lane_auth/lanes.py LANE_VAR)
# What a lane started before the rename to Loomatic carries instead: never read for its name or capabilities, only
# counted as a lane whose name is gone, which holds no capability (fail closed; lane_auth.lanes.FORMER_LANE_VAR).
FORMER_LANE_VAR = "DOTFILES_LANE"


def former_lane(environ: dict[str, str]) -> bool:
    """Whether a variable of a lane started before the rename (FORMER_LANE_VAR, FORMER_LANE_VAR_*) is set."""
    return any(value for key, value in environ.items()
               if key == FORMER_LANE_VAR or key.startswith(FORMER_LANE_VAR + "_"))


def env_allow(environ: dict[str, str]) -> set[str]:
    """The capabilities the environment says, as the lane authority guard reads them (lane_auth.lanes.env_allow):
    LOOMATIC_LANE_ALLOW."""
    return {item.strip() for item in (environ.get(LANE_VAR + "_ALLOW") or "").split(",") if item.strip()}


def lane_refusal(command: str, environ: dict[str, str], *, cwd: str | None = None,
                 repo: str | None = None) -> str | None:
    """Why a delegated lane may not run this command, or None (outside a lane, or granted). A lane is LOOMATIC_LANE,
    else LOOMATIC_LANE_SHIMS (the lane's exec-time guard, which only lane start sets) or the former variables of a
    lane started before the rename: one whose name is gone holds no capability. A service window a lane started
    (LOOMATIC_LANE_SERVICE) holds none either. A capability held through a delegated grant holds only where that
    grant and the repository allow it (out_of_scope: `cwd`, the directory forge-task runs in, else this process's;
    `repo`, its -R value)."""
    name, capability = environ.get(LANE_VAR) or "", LANE_STEPS.get(command)
    lane = name or (UNNAMED_LANE if environ.get(LANE_VAR + "_SHIMS") or former_lane(environ) else None)
    if not lane or not capability:
        return None
    if environ.get(LANE_VAR + "_SERVICE"):
        return (f"lane {lane} cannot run forge-task {command} from a service window, which holds no capability; ask "
                f"the coordinator, who runs it itself")
    # A lane whose name is gone holds nothing; a named one, its records here, else the environment's list.
    recorded = recorded_lane_allow(name, environ) if name else set()
    if capability in (env_allow(environ) if recorded is None else recorded):
        scope = recorded_lane_scope(name, environ) if recorded is not None else None
        why = out_of_scope(capability, scope, cwd or os.getcwd(), repo, environ) if scope is not None else None
        if why is None:
            return None
        return (f"lane {lane} holds the {capability} capability through a delegated grant, but not here: {why}; ask "
                f"the coordinator, who runs forge-task {command} itself")
    return (f"lane {lane} lacks the {capability} capability; ask the coordinator, who runs forge-task "
            f"{command} itself or grants it with lane allow {lane} +{capability}")


GRANTS_DIR = "grants"  # lane_auth.grants.GRANTS_DIR
GRANT_ID = re.compile(r"G-[A-Za-z0-9][A-Za-z0-9-]{0,63}")  # lane_auth.grants.GRANT_ID


def timestamp(value: object) -> float | None:
    """A record's Unix time: a finite int or float, never a bool or a string (lane_auth.grants.timestamp)."""
    if type(value) not in (int, float):
        return None
    number = float(value)  # type: ignore[arg-type]
    return number if math.isfinite(number) else None


def record_allow(data: dict, *, mirror: bool, state: Path, now: float | None = None) -> set[str]:
    """What a lane record's `allow` grants now, as the lane authority guard reads it (mirror of record_allow in
    mux/lib/lane_auth/grants.py): nothing when its `expires` is not a number in the future, or when the grant it
    names has no record here that stands (present, readable, not revoked, not expired; a mirror's grant with no
    record here holds until the mirror's own `expires`); with an active grant, only what the grant carries too."""
    now = time.time() if now is None else now
    allowed = {str(item) for item in data.get("allow") or []}
    if "expires" in data:
        expires = timestamp(data.get("expires"))
        if expires is None or expires <= now:
            return set()
    if "grant" not in data:
        return allowed
    grant_id = data.get("grant")
    if not isinstance(grant_id, str) or not GRANT_ID.fullmatch(grant_id):
        return set()
    try:
        grant = json.loads((state / GRANTS_DIR / f"{grant_id}.json").read_text())
    except FileNotFoundError:
        return allowed if mirror and "expires" in data else set()
    except (OSError, UnicodeError, ValueError):
        return set()
    if not isinstance(grant, dict) or grant.get("id") not in (None, grant_id) or grant.get("revoked_at") is not None:
        return set()
    expires = timestamp(grant.get("expires_at"))
    caps = grant.get("capabilities")
    if expires is None or expires <= now or not isinstance(caps, list) or not all(isinstance(cap, str) for cap in caps):
        return set()
    return allowed & set(caps)


def record_scope(data: dict, *, mirror: bool, state: Path) -> str | None:
    """Where a record's grant-derived capabilities hold (mirror of record_scope in mux/lib/lane_auth/grants.py):
    None without a grant; its grant's `repo` ("*" or a path); "*" for a mirror whose grant record is not here; ""
    when the grant record is unreadable."""
    if "grant" not in data:
        return None
    grant_id = data.get("grant")
    if not isinstance(grant_id, str) or not GRANT_ID.fullmatch(grant_id):
        return ""
    try:
        grant = json.loads((state / GRANTS_DIR / f"{grant_id}.json").read_text())
    except FileNotFoundError:
        return "*" if mirror else ""
    except (OSError, UnicodeError, ValueError):
        return ""
    repo = grant.get("repo", "*") if isinstance(grant, dict) else None
    return repo if isinstance(repo, str) else ""


def lane_records(lane: str, environ: dict[str, str]) -> tuple[list[set[str]], list[set[str]]]:
    """The allow lists of the lane's records on this machine, as (by pane, by name): the records naming the
    caller's HERDR_PANE_ID or REX_BLOCK, and the lane's own record by name, a record that is both being in both
    (a local start record or the mirror of a lane started elsewhere, never a remote lane's start record).

    Mirror of lane_records in mux/lib/lane_auth/lanes.py (this package is installed on its own, under each
    harness's skills); scripts/test_lane_authority.py keeps the two equal."""
    by_pane, by_name = lane_held(lane, environ)
    return [allow for allow, _ in by_pane], [allow for allow, _ in by_name]


def lane_held(lane: str, environ: dict[str, str]) -> tuple[list[tuple[set[str], str | None]],
                                                           list[tuple[set[str], str | None]]]:
    """lane_records with each record's grant scope (record_scope); mirror of lane_held in lane_auth/lanes.py."""
    panes = {environ.get("HERDR_PANE_ID"), environ.get("REX_BLOCK")} - {None, ""}
    state = Path(environ.get("XDG_STATE_HOME") or Path(environ.get("HOME") or Path.home()) / ".local/state") / "lane"
    wanted = re.sub(r"[^A-Za-z0-9_.-]", "_", lane)
    try:
        paths = sorted(state.glob("*.lane")) + sorted(state.glob("*.mirror"))
    except OSError:
        paths = []
    by_pane: list[tuple[set[str], str | None]] = []
    by_name: list[tuple[set[str], str | None]] = []
    for path in paths:
        if not panes and path.stem != wanted:
            continue
        try:
            data = json.loads(path.read_text())
        except (OSError, ValueError):
            continue
        if not isinstance(data, dict) or not isinstance(data.get("allow"), list) or (
                path.suffix == ".lane" and data.get("machine")):
            continue  # unreadable, or a remote lane's start record (its pane lives on another machine)
        mirror = path.suffix == ".mirror"
        allowed = record_allow(data, mirror=mirror, state=state)  # its grant and expiry
        scope = record_scope(data, mirror=mirror, state=state)
        if data.get("pane_id") in panes:
            by_pane.append((allowed, scope))
        if path.stem == wanted:
            by_name.append((set(allowed), scope))
    return by_pane, by_name


def recorded_lane_allow(lane: str, environ: dict[str, str]) -> set[str] | None:
    """The lane's capabilities from its records on this machine, like the lane authority guard: the records
    naming the caller's pane, else the lane's own record by name (lane_records); authoritative whether or not
    `lane allow` changed them, several give what all allow. None without a record: only then does the
    environment's list (env_allow) hold. Mirror of recorded_allow in mux/lib/lane_auth/lanes.py."""
    by_pane, by_name = lane_records(lane, environ)
    found = by_pane or by_name
    return set.intersection(*found) if found else None


def recorded_lane_scope(lane: str, environ: dict[str, str]) -> tuple[str, ...] | None:
    """Where the capabilities of recorded_lane_allow hold: the repository of each of those records carrying a
    grant ("*" for any), None when none does (lane_auth/lanes.py held_scope)."""
    by_pane, by_name = lane_held(lane, environ)
    scopes = tuple(scope for _, scope in (by_pane or by_name) if scope is not None)
    return scopes or None


POLICY_FILE = ".agents/forge.toml"


def git_out(environ: dict[str, str], cwd: str, *args: str) -> str | None:
    """A git call's output in `cwd` (the caller's environment: the repository forge-task acts on), None on error."""
    program = shutil.which("git", path=environ.get("PATH"))
    if not program:
        return None
    try:
        done = subprocess.run([program, "-C", cwd, *args], capture_output=True, text=True, timeout=10, check=False,
                              stdin=subprocess.DEVNULL, env=environ)
    except (OSError, subprocess.SubprocessError):
        return None
    return done.stdout.strip() if done.returncode == 0 else None


def common_dir(environ: dict[str, str], path: str) -> str | None:
    out = git_out(environ, path, "rev-parse", "--path-format=absolute", "--git-common-dir")
    return os.path.realpath(out) if out else None


def ref_policy(environ: dict[str, str], cwd: str, remote: str) -> dict | None:
    """POLICY_FILE on refs/remotes/<remote>/HEAD, else <remote>/main, as last fetched ({} when absent there); None
    when neither ref is here. ValueError when it cannot be read or parsed."""
    for ref in (f"refs/remotes/{remote}/HEAD", f"refs/remotes/{remote}/main"):
        commit = git_out(environ, cwd, "rev-parse", "--verify", "-q", f"{ref}^{{commit}}")
        if not commit:
            continue
        if git_out(environ, cwd, "cat-file", "-e", f"{commit}:{POLICY_FILE}") is None:
            return {}
        text = git_out(environ, cwd, "show", f"{commit}:{POLICY_FILE}")
        if text is None:
            raise ValueError(f"cannot read {POLICY_FILE} on {ref}")
        try:
            return tomllib.loads(text)
        except tomllib.TOMLDecodeError as error:
            raise ValueError(f"{POLICY_FILE} on {ref} is not valid TOML") from error
    return None


def authority_policy(environ: dict[str, str], cwd: str) -> dict | None:
    """The repository's authority policy, as the lane authority guard reads it (GitRules.authority_policy): origin's
    default branch as fetched, then the owning remote's own when that names another; never the worktree's file."""
    config = ref_policy(environ, cwd, "origin")
    if config is None:
        return None
    owning = config.get("remote") if isinstance(config.get("remote"), str) and config.get("remote") else "origin"
    if owning != "origin":
        config = ref_policy(environ, cwd, owning)
        named = config.get("remote") if config is not None else None
        if config is None or named != owning:
            return None
    return config


def out_of_scope(capability: str, scope: tuple[str, ...], cwd: str, repo: str | None,
                 environ: dict[str, str]) -> str | None:
    """Why a capability held through a delegated grant does not hold for forge-task here (mirror of
    lane_auth/scope.py out_of_scope), or None."""
    if not os.path.isdir(cwd):
        return f"{cwd} is not a directory"
    common = common_dir(environ, cwd)
    if common is None:
        return f"{cwd} is no repository, where a delegated grant holds nothing"
    clean = {key: value for key, value in environ.items() if not key.startswith("GIT_")}
    for bound in scope:
        if bound != "*" and (not bound or common_dir(clean, bound) != common):
            return f"its delegated grant holds only in {bound or 'a repository it cannot read'}"
    try:
        policy = authority_policy(environ, cwd)
    except ValueError as error:
        return f"the repository's authority policy cannot be read ({error})"
    if policy is None:
        return "the repository's authority policy is not fetched (no refs/remotes/origin/HEAD or main)"
    authority = policy.get("authority", {})
    never = authority.get("never_delegate", []) if isinstance(authority, dict) else None
    if not isinstance(never, list) or not all(isinstance(name, str) for name in never) or capability in {
            name.strip().lower() for name in never}:
        return f"{capability} is never delegated in that repository ([authority] never_delegate)"
    if repo is not None:
        named = policy.get("repo")
        if not isinstance(named, str) or named.strip().lower() != repo.strip().lower():
            return f"-R {repo} names another repository than the one it runs in"
    return None
