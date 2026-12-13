"""`lane grant`: delegated authority grants (#103 phase 1, #116), and the ceiling they put on what a coordinator lane
passes on to its own lanes.

A grant is the record, never a relayed message or a memory, that one of a root's coordinator lanes may hold some
capabilities (and answer some of the owner's question classes) for a while: written by the depth-0 root that is that
sub's recorded coordinator, right after the owner's explicit answer to the question tool (quoted verbatim), as
<state dir>/grants/<id>.json on the root's machine (never in a repository; lane_auth/grants.py describes the record
and how the guards read it). Its expiry is mandatory: 14 days by default, at most 90.

`grant add` sets the sub's capabilities to the grant's and stamps `grant` and `expires` on its record (its mirror
first, for a sub on another machine): the latest grant replaces the sub's capabilities, while an earlier one stays
active for the lanes already carrying it (each lane record names one grant and is cut to it) until it expires or is
revoked. A grant bound to a repository path is never written for a sub on another machine (`--repo '*'` there).
Only the depth-0 root that owns the sub writes or revokes one: the caller's process must run inside that root's
pane (the multiplexer asked through a recorded route, in a fixed environment), and a process inside any recorded
lane's pane is that lane, whatever its environment says (caller_identity). From then on `allow <= sub.allow <= grant`: the sub passes on only what its
record and its active grant both hold (start --allow, `allow`), its lanes' records carry the same `grant` and
`expires`, a root widens the sub only within the grant, and the never-grantable set (lane_auth.grants: push-force,
kube-production, unknown capabilities; credentials, logins, billing, paid usage, unmerged deletions, production data,
funds, settings or access and principle changes) and the repository's own `[authority] never_delegate` and
`owner_only_classes` (read from its owning default branch) are never granted nor passed on. `grant revoke` (and
`close` of the sub) marks it revoked, kept for audit, and strips the capabilities of every lane record carrying it,
their mirrors on other machines included (an unreachable one is reported and holds until its own expiry).
"""
from __future__ import annotations

import argparse
import datetime as dt
import json
import math
import os
import re
import secrets
import subprocess
import sys
import time
from pathlib import Path

from lane_auth.grants import (
    ANSWER_CLASS, DEFAULT_EXPIRY_DAYS, GRANTS_DIR, MAX_EXPIRY_DAYS, NEVER_GRANTABLE_CAPABILITIES, grant_caps,
    grant_file, grant_problem, never_class, read_grant, timestamp,
)
from lane_auth.exec_env import real_program
from lane_auth.guard_git import GitRules, PolicyError
from lane_auth.lanes import MUX_ROUTE_KEY, pane_root, process_chain
from mux_shared import write_json

from . import ctx
from .api import caller_lane, coordinator_grant, grant_record, refuse_in_lane
from .backend import LocalPanes, pane_backend, record_backend
from .config import CAPABILITIES, ORCHESTRATING_DEPTH
from .errors import LaneError
from .guard_route import guard_route
from .ownership import caller_pane
from .remote import remote
from .state import lane_records, log, set_machine, set_record_allow, start_record, state_dir, state_path

DAY_S = 86_400


# ---------------------------------------------------------------- records

def grants_dir() -> Path:
    return state_dir() / GRANTS_DIR


def all_grants() -> list[dict]:
    """Every readable grant record here, oldest first."""
    rows = []
    for path in sorted(grants_dir().glob("*.json")):
        grant, _ = read_grant(state_dir(), path.stem)
        if grant is not None:
            rows.append(grant)
    return sorted(rows, key=lambda grant: timestamp(grant.get("issued_at")) or 0.0)


def status_of(grant: dict, now: float | None = None) -> str:
    return grant_problem(grant, now) or "active"


def write_grant(grant: dict) -> Path:
    path = grant_file(state_dir(), grant.get("id"))
    if path is None:
        raise LaneError(f"invalid grant ID {grant.get('id')!r}")
    path.parent.mkdir(parents=True, exist_ok=True)
    os.chmod(path.parent, 0o700)
    write_json(path, grant)
    return path


def iso(value: object) -> str:
    number = timestamp(value)
    if number is None:
        return "?"
    return dt.datetime.fromtimestamp(number, tz=dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def subject_lane(grant: dict) -> str | None:
    subject = grant.get("subject")
    lane = subject.get("lane") if isinstance(subject, dict) else None
    return lane if isinstance(lane, str) else None


def subject_field(grant: dict, key: str) -> object:
    subject = grant.get("subject")
    return subject.get(key) if isinstance(subject, dict) else None


def issuer_pane(grant: dict) -> object:
    issuer = grant.get("issuer")
    return issuer.get("pane_id") if isinstance(issuer, dict) else None


# ---------------------------------------------------------------- validation

def parse_expiry(text: str | None, now: float) -> float:
    """`--expires`: `<N>d` (1..MAX_EXPIRY_DAYS) or a date YYYY-MM-DD (00:00 UTC, ahead and at most MAX_EXPIRY_DAYS
    away); omitted: DEFAULT_EXPIRY_DAYS. Never unbounded."""
    if text is None:
        return now + DEFAULT_EXPIRY_DAYS * DAY_S
    value = text.strip()
    if found := re.fullmatch(r"(\d{1,4})d", value):
        days = int(found.group(1))
        if not 1 <= days <= MAX_EXPIRY_DAYS:
            raise LaneError(f"--expires {value}: between 1d and {MAX_EXPIRY_DAYS}d (a grant always expires)")
        return now + days * DAY_S
    try:
        day = dt.datetime.strptime(value, "%Y-%m-%d").replace(tzinfo=dt.timezone.utc)
    except ValueError:
        raise LaneError(f"--expires takes <N>d (1..{MAX_EXPIRY_DAYS}) or a date YYYY-MM-DD, not {value!r} (a grant "
                        "always expires)") from None
    expires = day.timestamp()
    if expires <= now:
        raise LaneError(f"--expires {value} is not in the future")
    if expires - now > MAX_EXPIRY_DAYS * DAY_S:
        raise LaneError(f"--expires {value} is more than {MAX_EXPIRY_DAYS} days away")
    return expires


# Where the git that judges a delegation is found: system directories only, never the caller's PATH (a lane could put
# a git of its own first), and run without any GIT_* variable of the caller's (GIT_DIR would name another repository
# than --cwd or --repo; PR #135 review F4).
TRUSTED_GIT_PATH = os.pathsep.join(("/usr/bin", "/bin", "/usr/local/bin", "/opt/homebrew/bin"))


def trusted_git() -> str:
    found = real_program("git", {"PATH": TRUSTED_GIT_PATH})
    if not found:
        raise LaneError(f"no git in {TRUSTED_GIT_PATH}: the repository cannot be read, so nothing is delegated")
    return found


def git_environ() -> dict[str, str]:
    """This process's environment without any GIT_* variable: a repository is read as its own directory says."""
    return {key: value for key, value in os.environ.items() if not key.startswith("GIT_")}


def git_dir(path: Path) -> str | None:
    """The repository's common git directory (shared by its worktrees), resolved; None outside a repository (or
    without a trusted git)."""
    try:
        done = subprocess.run([trusted_git(), "-C", str(path), "rev-parse", "--path-format=absolute",
                               "--git-common-dir"], capture_output=True, text=True, timeout=10, check=False,
                              stdin=subprocess.DEVNULL, env=git_environ())
    except (OSError, subprocess.SubprocessError, LaneError):
        return None
    out = done.stdout.strip()
    return os.path.realpath(out) if done.returncode == 0 and out else None


class PolicyReader(GitRules):
    """The guard's reading of a repository's authority policy (GitRules.authority_policy: .agents/forge.toml on the
    owning remote's default branch as last fetched, never the worktree's), without the rest of the guard: the trusted
    git, no GIT_* variable."""

    def __init__(self) -> None:
        self.environ = git_environ()
        self.git_program = trusted_git()
        self.repo_options: list[str] = []
        self.git_env: dict[str, str] = {}


def repo_authority(path: Path) -> tuple[set[str], set[str]]:
    """The repository's `[authority] never_delegate` (capabilities) and `owner_only_classes` (answer classes), from
    .agents/forge.toml on its owning remote's default branch as last fetched (GitRules.authority_policy: a worktree
    edit changes nothing). LaneError (fail closed: nothing is delegated there) outside a repository, when no such
    branch is fetched, or for invalid TOML or a malformed table."""

    if not path.is_dir():
        raise LaneError(f"{path} is not a directory on this machine")
    if git_dir(path) is None:
        raise LaneError(f"{path} is no repository: its [authority] cannot be read, so nothing is delegated there")
    try:
        config = PolicyReader().authority_policy(str(path))
    except PolicyError as error:
        raise LaneError(f"{path}: {error}: nothing is delegated there until it reads") from None
    except Exception as error:  # noqa: BLE001 - fail closed: a policy that cannot be read delegates nothing
        raise LaneError(f"{path}: its forge policy cannot be read ({error}): nothing is delegated there") from None
    if config is None:
        raise LaneError(f"{path}: its authority policy is not fetched (no refs/remotes/origin/HEAD or main, or the "
                        "owning remote's): nothing is delegated there until it is (git fetch)")
    authority = config.get("authority", {})
    if not isinstance(authority, dict):
        raise LaneError(f"{path}: [authority] in .agents/forge.toml is not a table: nothing is delegated there")
    lists = []
    for key in ("never_delegate", "owner_only_classes"):
        names = authority.get(key, [])
        if not isinstance(names, list) or not all(isinstance(name, str) for name in names):
            raise LaneError(f"{path}: [authority] {key} in .agents/forge.toml is not a list of names: nothing is "
                            "delegated there")
        lists.append({name.strip().lower() for name in names})
    return lists[0], lists[1]


def check_caps(caps: list[str], where: str) -> None:
    unknown = [cap for cap in caps if cap not in CAPABILITIES]
    if unknown:
        raise LaneError(f"{where}: unknown capability {', '.join(unknown)} (known: {', '.join(CAPABILITIES)})")
    never = [cap for cap in caps if cap in NEVER_GRANTABLE_CAPABILITIES]
    if never:
        raise LaneError(f"{where}: {', '.join(never)} is never delegated (never-grantable: "
                        f"{', '.join(NEVER_GRANTABLE_CAPABILITIES)}); the owner's root runs it itself")


def check_classes(classes: list[str]) -> list[str]:
    cleaned = []
    for name in classes:
        lowered = name.strip().lower()
        if not ANSWER_CLASS.fullmatch(lowered):
            raise LaneError(f"--answers {name!r}: a class name is lowercase words joined by '-'")
        if never_class(lowered):
            raise LaneError(f"--answers {lowered}: never delegated (credentials, logins, billing, paid usage, "
                            "unmerged deletions, production data, funds, settings or access and principle changes "
                            "stay the owner's)")
        cleaned.append(lowered)
    return sorted(set(cleaned))


def caller_root_pane(prefer: object) -> str | None:
    """The caller's own pane, a root's (refuse_in_lane already refused a lane), on the multiplexer of `prefer`
    first."""

    own = caller_pane(LocalPanes(), pane_backend(prefer) if isinstance(prefer, str) else None)
    pane = own.get("pane_id") if own else None
    return pane if isinstance(pane, str) and pane else None


def refuse_lane(command: str) -> None:
    refuse_in_lane(command)  # any lane, a coordinator lane included: a root's only
    if bound := process_lane():
        raise LaneError(f"refused inside lane {bound} (the caller runs in its pane, whatever its environment says): "
                        f"{command} is the owning root's only")


def lane_roots() -> dict[str, tuple[str, int | None]]:
    """Every lane pane on this machine: pane -> (its lane, its root process as the multiplexer running it reports it,
    asked through the record's own route: pane_root). Local start records and mirrors."""
    rows = [(name, record) for name, record in lane_records(".lane") if not record.get("machine")]
    rows += lane_records(".mirror")
    roots: dict[str, tuple[str, int | None]] = {}
    for name, record in rows:
        pane = record.get("pane_id")
        if isinstance(pane, str) and pane and pane not in roots:
            roots[pane] = (name, pane_root(record, dict(os.environ)))
    return roots


def process_lane(roots: dict[str, tuple[str, int | None]] | None = None) -> str | None:
    """The lane whose pane the caller's process runs in, whatever its environment says: the lane pane whose root
    process is its nearest ancestor (each record's own multiplexer route); None outside every lane's pane."""
    chain = process_chain()
    found = [(chain.index(root), name) for name, root in (roots or lane_roots()).values() if root in chain]
    return min(found)[1] if found else None


def root_routes(backend: str, subject: dict | None) -> list[dict]:
    """The recorded routes to the local multiplexer `backend` (the #115 binding's): the subject's start record's,
    then any other local lane's on that multiplexer; when none is recorded, the one this process resolves now."""
    routes: list[dict] = []
    rows = [subject] if subject else []
    rows += [record for _, record in lane_records(".lane")]
    for record in rows:
        route = record.get(MUX_ROUTE_KEY)
        if (not record.get("machine") and (record_backend(record) or "herdr") == backend and isinstance(route, dict)
                and route not in routes):
            routes.append(route)
    if not routes and (fresh := guard_route(backend)):
        routes.append(fresh)
    return routes


def in_root_pane(pane: str, subject: dict | None) -> bool:
    """Whether the caller's process runs inside root pane `pane`: the multiplexer running it, asked through a
    recorded route (root_routes) in the fixed probe environment, reports its root process as one of the caller's
    ancestors. A process can leave its pane's tree, never join another's."""
    backend = pane_backend(pane)
    chain = set(process_chain())
    for route in root_routes(backend, subject):
        probe = {"pane_id": pane, "backend": backend, MUX_ROUTE_KEY: route}
        if (root := pane_root(probe, dict(os.environ))) is not None and root in chain:
            return True
    return False


def caller_identity(command: str, owners: list[str], subject: dict | None) -> str:
    """The owning root's pane the caller runs in, for `grant add`/`grant revoke`: refused inside any lane (its
    environment, or its process inside a lane's pane: refuse_lane); the caller's own pane (its environment) one of
    `owners`, the first that matches, and the caller's process inside that pane (in_root_pane). LaneError
    otherwise."""
    refuse_lane(command)
    for owner in owners:
        caller = caller_root_pane(owner)
        if caller == owner:
            if not in_root_pane(owner, subject):
                raise LaneError(f"{command}: the caller does not run inside root pane {owner} (process tree, through "
                                "its recorded multiplexer): only the root that owns a coordinator lane grants or "
                                "revokes its authority")
            return owner
    caller = caller_root_pane(owners[0] if owners else None)
    raise LaneError(f"{command}: only the root that owns the coordinator lane ({', '.join(owners) or 'none'}) does "
                    f"this, not your pane ({caller or 'unknown'})")


# ---------------------------------------------------------------- the sub's record and its mirror

def stamp_record(lane: str, record: dict, caps: list[str], fields: dict) -> str | None:
    """Set a lane's capabilities and grant fields: its mirror first for a lane on another machine (its guard reads
    that one), then its start record here. Returns None, or why the mirror was not changed (then nothing was)."""

    pane = record.get("pane_id")
    set_machine(record)
    if ctx.MACHINE:
        try:
            answer = remote("allow", "--lane", lane, "--pane", str(pane), "--data", json.dumps(caps),
                            "--marker", json.dumps(fields), timeout=60)
        except LaneError as error:
            return f"{ctx.MACHINE['label']}: {error}"
        if not answer.get("changed"):
            return f"the mirror record of {lane} on {ctx.MACHINE['label']} is missing or names another pane"
    if not set_record_allow(state_path(lane, ".lane"), pane if isinstance(pane, str) else None, caps, fields):
        return f"{lane}: its start record could not be updated"
    return None


def strip_holders(grant_id: str, *, remote_too: bool | str = True) -> tuple[list[str], list[str]]:
    """Every lane record here carrying `grant_id`: its capabilities emptied (its mirror first, on another machine;
    remote_too False: this machine's records only, "only": the lanes on another machine only). Returns (lanes
    stripped, problems: the mirrors that could not be reached, named by machine)."""
    stripped: list[str] = []
    problems: list[str] = []
    try:
        for lane, record in lane_records(".lane"):
            if record.get("grant") != grant_id or (remote_too == "only" and not record.get("machine")):
                continue
            if record.get("machine") and remote_too:
                if why := stamp_record(lane, record, [], {}):  # its mirror first, then this machine's record
                    problems.append(f"{lane} ({why})")  # its mirror keeps them until its expiry; this copy not
                else:
                    stripped.append(lane)
                    log(state_path(lane, ".log"), f"grant {grant_id} revoked: capabilities -> none")
                    continue
            if set_record_allow(state_path(lane, ".lane"), None, []):
                stripped.append(lane)
            log(state_path(lane, ".log"), f"grant {grant_id} revoked: capabilities -> none")
        for lane, record in lane_records(".mirror"):
            if remote_too != "only" and record.get("grant") == grant_id and set_record_allow(
                    state_path(lane, ".mirror"), None, []):
                stripped.append(lane)
    finally:
        set_machine({})
    return stripped, problems


def revoke(grant: dict, reason: str) -> dict:
    """Mark a grant revoked (kept for audit); an already revoked one keeps its first revocation."""
    if grant.get("revoked_at") is None:
        grant = {**grant, "revoked_at": time.time(), "revoked_reason": reason}
        write_grant(grant)
    return grant


def revoke_subject(lane: str, generation: object, reason: str) -> list[str]:
    """`close` of a coordinator lane: revoke its active grants (bound to that start, its generation) and strip the
    records here still carrying them (this machine's: no remote call under the records lock; strip_remote_holders
    then reaches the lanes on other machines). Best-effort: a grant that cannot be written stays as it is and is
    reported."""
    notes = []
    for grant in all_grants():
        if subject_lane(grant) != lane or subject_field(grant, "generation") != generation:
            continue
        if grant.get("revoked_at") is not None:
            continue
        try:
            revoke(grant, reason)
            strip_holders(str(grant.get("id")), remote_too=False)
            notes.append(str(grant.get("id")))
        except OSError as error:
            notes.append(f"{grant.get('id')} (could not be revoked: {error})")
    return notes


def strip_remote_holders(grant_ids: list[str]) -> list[str]:
    """After close revoked them (revoke_subject, outside the records lock): the mirrors on other machines of the lanes
    still carrying these grants, stripped; the ones that could not be reached, named (they hold until their own
    expiry). ctx.MACHINE and ctx.BACKEND are kept as they were."""
    saved = ctx.MACHINE, ctx.BACKEND
    problems: list[str] = []
    try:
        for grant_id in grant_ids:
            problems += strip_holders(grant_id, remote_too="only")[1]
    finally:
        ctx.MACHINE, ctx.BACKEND = saved
    return problems


# ---------------------------------------------------------------- delegation by a coordinator lane

def sub_ceiling(sub) -> tuple[set[str], dict, dict | None]:
    """What coordinator lane `sub` may pass on to its lanes now: (capabilities, the fields its lanes' records carry,
    its grant or None). Its own record's capabilities, never a never-grantable one; with a record `expires`, nothing
    once past; with a `grant`, only what that grant (its record on this machine, active, bound to this sub's start)
    carries too, else nothing (fail closed)."""

    record, _, _ = grant_record(sub.name)
    ceiling = {cap for cap in sub.allow if cap in CAPABILITIES and cap not in NEVER_GRANTABLE_CAPABILITIES}
    fields: dict = {}
    if record is None:
        return set(), {}, None
    if "expires" in record:
        expires = timestamp(record.get("expires"))
        if expires is None or expires <= time.time():
            return set(), {}, None
        fields["expires"] = expires
    if "grant" not in record:
        return ceiling, fields, None
    grant, why = read_grant(state_dir(), record.get("grant"))
    if grant is None:
        raise LaneError(f"coordinator lane {sub.name}: its grant {record.get('grant')} cannot be verified on this "
                        f"machine ({why}): it passes on no granted capability (ask the root that wrote it)")
    problem = grant_problem(grant)
    if problem is None and (subject_lane(grant) != sub.name
                            or subject_field(grant, "generation") != record.get("generation")):
        problem = "it names another lane or start"
    if problem:
        raise LaneError(f"coordinator lane {sub.name}: its grant {grant.get('id')} is {problem}: it passes on no "
                        "granted capability")
    grant_expires = timestamp(grant.get("expires_at")) or 0.0
    fields = {"grant": grant.get("id"), "expires": min(fields.get("expires", math.inf), grant_expires)}
    return ceiling & grant_caps(grant), fields, grant


def check_delegation(sub, lane: str, caps: list[str], *, cwd: str | None, remote: bool) -> dict:
    """Refuse a coordinator lane's delegation of `caps` to its lane `lane` beyond what it may pass on (sub_ceiling)
    or than the lane's repository allows (`[authority] never_delegate`; a grant bound to one repository: that
    repository only, so never a lane on another machine). Returns the fields its record carries (none when it
    passes on nothing)."""
    if not caps:
        return {}
    ceiling, fields, grant = sub_ceiling(sub)
    beyond = [cap for cap in caps if cap not in ceiling]
    if beyond:
        held = ",".join(sorted(ceiling, key=CAPABILITIES.index)) or "none"
        raise LaneError(f"{lane}: {','.join(beyond)} is beyond what coordinator lane {sub.name} may pass on ({held}"
                        f"{'; its grant ' + str(grant.get('id')) if grant else ''}): delegation never broadens "
                        f"authority; a root grants it ({ctx.TOOL} grant add {sub.name} ... after the owner's answer)")
    where = Path(cwd).expanduser() if cwd else None
    if grant is not None and grant.get("repo") != "*":
        bound = grant.get("repo")
        if remote or where is None or not isinstance(bound, str) or git_dir(where) is None \
                or git_dir(where) != git_dir(Path(bound)):
            raise LaneError(f"{lane}: grant {grant.get('id')} holds only in the repository {bound}, and {cwd} "
                            f"{'is on another machine' if remote else 'is not that repository'}")
    # On another machine its guard judges the repository when the lane runs a command there. Here: under a grant,
    # a directory that is no repository (or none named) delegates nothing (fail closed; the guards would hold
    # nothing there either); without one, such a directory has no [authority] to read, as before.
    if not remote and (grant is not None or (where is not None and git_dir(where) is not None)):
        if where is None:
            raise LaneError(f"{lane}: no --cwd, so its repository's [authority] cannot be read: nothing is delegated")
        never, _ = repo_authority(where)
        if blocked := [cap for cap in caps if cap in never]:
            raise LaneError(f"{lane}: {','.join(blocked)} is never delegated in {cwd} ([authority] never_delegate "
                            "of its .agents/forge.toml)")
    return fields


def check_widening(lane: str, record: dict, added: list[str]) -> None:
    """A root widening a lane whose record carries a grant: only within that grant while it stands."""
    if not added or "grant" not in record:
        return
    grant, why = read_grant(state_dir(), record.get("grant"))
    problem = why if grant is None else grant_problem(grant)
    if problem:
        raise LaneError(f"{lane}: its grant {record.get('grant')} is {problem}: no capability is added under it (a "
                        f"new grant first: {ctx.TOOL} grant add)")
    assert grant is not None
    if beyond := [cap for cap in added if cap not in grant_caps(grant)]:
        raise LaneError(f"{lane}: {','.join(beyond)} is beyond its grant {grant.get('id')} "
                        f"({','.join(sorted(grant_caps(grant), key=CAPABILITIES.index)) or 'none'}): sub.allow stays "
                        "within the grant; a new grant needs the owner's answer")


# ---------------------------------------------------------------- the command

def grant_main(args: argparse.Namespace) -> int:
    if args.grant_command == "add":
        return grant_add(args)
    if args.grant_command == "revoke":
        return grant_revoke(args)
    if args.grant_command == "list":
        return grant_list(args)
    return grant_show(args)


def grant_add(args: argparse.Namespace) -> int:
    refuse_lane("grant add")
    now = time.time()
    quote = (args.quote or "").strip()
    if not quote:
        raise LaneError("--quote: the owner's verbatim answer to your question (question tool) is required")
    caps = sorted({cap.strip() for cap in args.cap or [] if cap.strip()}, key=lambda cap: (
        CAPABILITIES.index(cap) if cap in CAPABILITIES else len(CAPABILITIES), cap))
    check_caps(caps, "--cap")
    classes = check_classes(args.answers or [])
    if not caps and not classes:
        raise LaneError("a grant names at least one --cap or --answers class")
    expires = parse_expiry(args.expires, now)
    repo_text = (args.repo or "").strip()
    if not repo_text:
        raise LaneError("--repo PATH (the repository it holds in) or --repo '*' is required")
    repo = "*"
    sub = args.sub
    record = start_record(sub)
    if repo_text != "*" and record and record.get("machine"):
        raise LaneError(f"--repo {repo_text}: {sub} runs on {record.get('machine')}, and a grant bound to a repository "
                        "path holds only on this machine; use --repo '*' for a coordinator lane on another machine "
                        "(its repository's [authority] still holds there)")
    if repo_text != "*":
        path = Path(repo_text).expanduser()
        if not path.is_dir() or git_dir(path) is None:
            raise LaneError(f"--repo {repo_text}: not a repository on this machine")
        never, owner_only = repo_authority(path)
        if blocked := [cap for cap in caps if cap in never]:
            raise LaneError(f"--cap {','.join(blocked)}: never delegated in {repo_text} ([authority] never_delegate)")
        if blocked := [name for name in classes if name in owner_only]:
            raise LaneError(f"--answers {','.join(blocked)}: the owner's only in {repo_text} ([authority] "
                            "owner_only_classes)")
        repo = str(path.resolve())
    if not record:
        raise LaneError(f"{sub}: no start record here: a grant names a live coordinator lane this root started")
    if (record.get("role") != "coordinator" or record.get("orchestrate") is not True
            or record.get("depth") != ORCHESTRATING_DEPTH or record.get("parent")):
        raise LaneError(f"{sub}: not a coordinator lane (start --role coordinator, from a root): only one receives a "
                        "grant")
    if record.get("starting"):
        raise LaneError(f"{sub}: its start has not finished")
    pane, generation, coordinator = record.get("pane_id"), record.get("generation"), record.get("coordinator")
    if not all(isinstance(value, str) and value for value in (pane, generation, coordinator)):
        raise LaneError(f"{sub}: its record names no pane, generation or coordinator")
    caller = caller_identity("grant add", [coordinator], record)
    grant_id = f"G-{time.strftime('%Y%m%d', time.gmtime(now))}-{secrets.token_hex(4)}"
    grant = {
        "v": 1, "id": grant_id, "issued_at": now, "expires_at": expires, "capabilities": caps,
        "answer_classes": classes, "repo": repo, "quote": quote,
        "subject": {"lane": sub, "generation": generation, "pane_id": pane, "coordinator": coordinator,
                    "machine": record.get("machine")},
        "issuer": {"pane_id": caller, "backend": pane_backend(caller)},
        "revoked_at": None,
    }
    path = write_grant(grant)
    if why := stamp_record(sub, record, caps, {"grant": grant_id, "expires": expires}):
        path.unlink(missing_ok=True)
        raise LaneError(f"{why}: its guard would not see the grant; nothing was granted")
    set_machine({})
    log(state_path(sub, ".log"), f"grant {grant_id}: capabilities -> {','.join(caps) or 'none'}, answers "
                                 f"{','.join(classes) or 'none'}, repo {repo}, expires {iso(expires)}")
    print(f"{grant_id}: {sub} holds {','.join(caps) or 'no capability'}"
          f"{' and answers ' + ','.join(classes) if classes else ''} in {repo} until {iso(expires)} "
          f"({path}). Cite it when you answer: {ctx.TOOL} send {sub} '... (grant {grant_id})'; it verifies with "
          f"{ctx.TOOL} grant show {grant_id}")
    return 0


def grant_revoke(args: argparse.Namespace) -> int:
    refuse_lane("grant revoke")
    grant, why = read_grant(state_dir(), args.id)
    if grant is None:
        raise LaneError(f"{args.id}: no grant here ({why})")
    sub = subject_lane(grant)
    record = start_record(sub) if sub else None
    if record and subject_field(grant, "generation") != record.get("generation"):
        record = None  # another start of that lane: its coordinator does not own this grant
    owners: list[str] = []
    for owner in (record.get("coordinator") if record else None, issuer_pane(grant)):  # its owner first
        if isinstance(owner, str) and owner and owner not in owners:
            owners.append(owner)
    caller_identity("grant revoke", owners, record)
    grant = revoke(grant, "revoked")
    stripped, problems = strip_holders(str(grant["id"]))
    print(f"{grant['id']}: revoked at {iso(grant.get('revoked_at'))}; capabilities stripped from "
          f"{', '.join(stripped) or 'no lane record'}")
    if problems:
        print(f"{ctx.TOOL} grant revoke: unreachable mirror: {'; '.join(problems)}: those lanes keep their "
              "capabilities there until their record's expiry, or until the revocation reaches them (run it again)",
              file=sys.stderr)
        return 1
    return 0


def describe(grant: dict, now: float) -> list[str]:
    caps = ",".join(cap for cap in grant.get("capabilities") or [] if isinstance(cap, str)) or "none"
    classes = ",".join(name for name in grant.get("answer_classes") or [] if isinstance(name, str)) or "none"
    lines = [f"{grant.get('id')}  {status_of(grant, now)}",
             f"  subject: {subject_lane(grant)} (generation {subject_field(grant, 'generation')}, pane "
             f"{subject_field(grant, 'pane_id')}{', on ' + str(subject_field(grant, 'machine')) if subject_field(grant, 'machine') else ''})",
             f"  issuer: {issuer_pane(grant)}",
             f"  capabilities: {caps}",
             f"  answers: {classes}",
             f"  repo: {grant.get('repo')}",
             f"  issued: {iso(grant.get('issued_at'))}  expires: {iso(grant.get('expires_at'))}"]
    if grant.get("revoked_at") is not None:
        lines.append(f"  revoked: {iso(grant.get('revoked_at'))} ({grant.get('revoked_reason') or 'revoked'})")
    lines.append(f"  owner's answer: {grant.get('quote')}")
    return lines


def caller_sub():
    """(None, None) for a root; (Sub, its record) for a bound coordinator lane; LaneError for any other lane, and for
    a process inside a lane's pane whose environment names no lane or another one (process_lane)."""

    here = LocalPanes()
    lane = caller_lane(here)
    bound = process_lane()
    if bound and bound != lane:
        raise LaneError(f"refused inside lane {bound} (the caller runs in its pane, whatever its environment says): "
                        "grants are shown to their coordinator lane and the root that wrote them")
    if not lane:
        return None, None
    sub, why = coordinator_grant(lane, here)
    if sub is not None and nested_elsewhere(sub.pane):
        sub, why = None, "the caller runs in another lane's pane"
    if sub is None:
        raise LaneError(f"refused inside lane {lane} ({why}): grants are shown to their coordinator lane and the root "
                        "that wrote them")
    record, _, _ = grant_record(sub.name)
    return sub, record or {}


def nested_elsewhere(sub_pane: str) -> bool:
    """Whether the caller runs inside another lane's pane nested below coordinator lane `sub_pane`'s root, or cannot
    be placed in it at all: a process belongs to the pane whose root process is its nearest ancestor (each record's
    own multiplexer route, as exec_lane asks it). True (fail closed) when the sub's own root is not found among the
    caller's ancestors."""

    chain = process_chain()
    records = [record for _, record in lane_records(".lane") if not record.get("machine")]
    records += [record for _, record in lane_records(".mirror")]
    roots: dict[str, int | None] = {}
    for record in records:
        pane = record.get("pane_id")
        if isinstance(pane, str) and pane and pane not in roots:
            roots[pane] = pane_root(record, dict(os.environ))
    own = roots.get(sub_pane)
    if own is None or own not in chain:
        return True
    depth = chain.index(own)
    return any(root in chain and chain.index(root) < depth for pane, root in roots.items() if pane != sub_pane)


def verify_for_sub(grant: dict, sub, record: dict) -> str | None:
    """Why coordinator lane `sub` may not rely on `grant`, or None: active, its subject this sub's own start (lane,
    generation, pane) and its issuer the root that owned the sub when it was written (the subject's coordinator
    then; a root that took the sub over since keeps it standing until it expires or is revoked, as the guard and the
    sub's delegation do)."""
    if problem := grant_problem(grant):
        return problem
    if subject_lane(grant) != sub.name:
        return f"it names {subject_lane(grant)}, not {sub.name}"
    if subject_field(grant, "generation") != record.get("generation"):
        return "it names another start of this lane"
    if subject_field(grant, "pane_id") != sub.pane:
        return "it names another pane"
    if issuer_pane(grant) != subject_field(grant, "coordinator") or not issuer_pane(grant):
        return "its issuer is not the root that owned this lane when it was written"
    return None


def grant_show(args: argparse.Namespace) -> int:
    sub, record = caller_sub()
    grant, why = read_grant(state_dir(), args.id)
    if grant is None:
        raise LaneError(f"{args.id}: no grant here ({why})")
    if sub is not None:
        if problem := verify_for_sub(grant, sub, record):
            raise LaneError(f"{args.id}: does not hold for {sub.name} ({problem}): act on no answer citing it; ask "
                            "your coordinator")
    if args.json:
        print(json.dumps({**grant, "status": status_of(grant)}))
    else:
        print("\n".join(describe(grant, time.time())))
    return 0


def grant_list(args: argparse.Namespace) -> int:
    sub, record = caller_sub()
    now = time.time()
    sub_record = record or {}
    rows = [grant for grant in all_grants() if sub is None or (
        subject_lane(grant) == sub.name and subject_field(grant, "pane_id") == sub.pane
        and subject_field(grant, "generation") == sub_record.get("generation"))]
    if args.json:
        print(json.dumps([{**grant, "status": status_of(grant, now)} for grant in rows]))
        return 0
    if not rows:
        print("no grants" + (f" for {sub.name}" if sub else " here"))
    for grant in rows:
        caps = ",".join(cap for cap in grant.get("capabilities") or [] if isinstance(cap, str)) or "none"
        print(f"{grant.get('id')}  {status_of(grant, now):<8} {subject_lane(grant)}  caps={caps}  "
              f"repo={grant.get('repo')}  expires={iso(grant.get('expires_at'))}")
    return 0
