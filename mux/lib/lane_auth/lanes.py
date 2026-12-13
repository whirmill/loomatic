"""The lane a command runs in: its capabilities from the lane's records (recorded_allow, the text guard) and the
record bound to the caller's process tree through its multiplexer (exec_lane, the exec-time guard).
"""
from __future__ import annotations

import json
import os
import pwd
import re
import shutil
import subprocess
from pathlib import Path

from .grants import lane_state, record_allow, record_scope

# A lane's capabilities on one record and where they hold: (allow, the record's grant scope: None without a grant,
# else its repository or "*"; lane_auth/scope.py).
Held = tuple[set[str], str | None]


class Capabilities(set):
    """A lane's capabilities (a set, equal to any set of the same names) with where a delegated grant lets them
    hold: `scope`, the repository of each bound record's grant ("*" for any), None when no record names a grant
    (lane_auth/scope.py). What exec_lane returns, so its callers keep one binding pass."""

    scope: tuple[str, ...] | None = None

    @classmethod
    def held(cls, names: set[str], scope: tuple[str, ...] | None) -> Capabilities:
        found = cls(names)
        found.scope = scope
        return found


UNNAMED_LANE = "(unnamed)"
LANE_VAR = "LOOMATIC_LANE"  # every lane variable: LOOMATIC_LANE<suffix> (mux_shared.LANE_VAR)
# What a lane started before the rename to Loomatic carries instead (mux_shared.FORMER_LANE_VAR): never read for a
# lane's name, capabilities or Python, only counted as the mark of a lane whose name is gone, which holds no
# capability, so such a lane is refused, never served as a root (fail closed).
FORMER_LANE_VAR = "DOTFILES_LANE"


def lane_name(environ: dict[str, str]) -> str:
    """The lane LOOMATIC_LANE names, "" outside a named lane."""
    return environ.get(LANE_VAR) or ""


def former_lane(environ: dict[str, str]) -> bool:
    """Whether a variable of a lane started before the rename (FORMER_LANE_VAR, FORMER_LANE_VAR_*) is set."""
    return any(value for key, value in environ.items()
               if key == FORMER_LANE_VAR or key.startswith(FORMER_LANE_VAR + "_"))


def lane_start_env(environ: dict[str, str]) -> bool:
    """Whether lane start's own variables mark a lane: LOOMATIC_LANE names one, or a lane started before the rename
    left its former variables. What `lane-env` sets the exec-time guard up for (the shims' variable alone is its own
    output, not a start)."""
    return bool(lane_name(environ)) or former_lane(environ)


def in_lane(environ: dict[str, str]) -> bool:
    """Whether the caller is in a lane: LOOMATIC_LANE names one, or the lane's shims are named (LOOMATIC_LANE_SHIMS,
    which only lane start and a lane's service or job set: its LOOMATIC_LANE unset), or a lane started before the
    rename left its former variables (an unnamed lane: no capability), as forge-task and caller_lane count one
    (system review carbon-b F13)."""
    return lane_start_env(environ) or bool(environ.get(LANE_VAR + "_SHIMS"))


def lane_python(environ: dict[str, str]) -> list[str]:
    """The lane's Python as lane_exec_env pinned it (LOOMATIC_LANE_PYTHON), when set."""
    return [value] if (value := environ.get(LANE_VAR + "_PYTHON") or "") else []


def env_allow(environ: dict[str, str]) -> set[str]:
    """The capabilities the environment says (only without a lane record): LOOMATIC_LANE_ALLOW, none in a service
    window (LOOMATIC_LANE_SERVICE set)."""
    if environ.get(LANE_VAR + "_SERVICE"):
        return set()
    return {item.strip() for item in (environ.get(LANE_VAR + "_ALLOW") or "").split(",") if item.strip()}


def lane_records(lane: str, environ: dict[str, str]) -> tuple[list[set[str]], list[set[str]]]:
    """The allow lists of the lane's records on this machine, as (by pane, by name): the records naming the
    caller's pane (HERDR_PANE_ID, or REX_BLOCK for a Rex lane), and the lane's own record by name (its stem is the
    lane), a record that is both being in both; the start record of a local lane or the mirror of a lane started
    elsewhere, never a remote lane's start record. Each allow list as its delegated grant and expiry leave it
    (grants.record_allow: nothing once either stops standing)."""
    by_pane, by_name = lane_held(lane, environ)
    return [allow for allow, _ in by_pane], [allow for allow, _ in by_name]


def lane_held(lane: str, environ: dict[str, str]) -> tuple[list[Held], list[Held]]:
    """lane_records with each record's grant scope (grants.record_scope)."""
    panes = {environ.get("HERDR_PANE_ID"), environ.get("REX_BLOCK")} - {None, ""}  # a Herdr pane, a Rex block
    state = lane_state(environ)
    wanted = re.sub(r"[^A-Za-z0-9_.-]", "_", lane)
    try:
        paths = sorted(state.glob("*.lane")) + sorted(state.glob("*.mirror"))
    except OSError:
        paths = []
    by_pane: list[Held] = []
    by_name: list[Held] = []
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


def held_scope(held: list[Held]) -> tuple[str, ...] | None:
    """The scope of what several records give together: the repository of each one carrying a grant; None when
    none does."""
    scopes = tuple(scope for _, scope in held if scope is not None)
    return scopes or None


def recorded_allow(lane: str, environ: dict[str, str]) -> set[str] | None:
    """The lane's capabilities from its records on this machine, found as exec_lane() finds them, without the
    multiplexer binding (the text guard is friction): the records naming the caller's pane, else the lane's own
    record by name (lane_records). A record is authoritative whether or not `lane allow` changed it, and
    several give what all of them allow. None without a record: only then does the environment's allow list
    (env_allow) hold."""
    by_pane, by_name = lane_records(lane, environ)
    found = by_pane or by_name
    return set.intersection(*found) if found else None


def lane_grants(environ: dict[str, str]) -> tuple[str | None, set[str], tuple[str, ...] | None]:
    """lane_allows with the scope of the records it read (held_scope; None when the environment decides)."""
    name, allowed = lane_allows(environ)
    if not lane_name(environ):
        return name, allowed, None
    by_pane, by_name = lane_held(lane_name(environ), environ)
    return name, allowed, held_scope(by_pane or by_name)


def lane_allows(environ: dict[str, str]) -> tuple[str | None, set[str]]:
    """The text guard's lane and capabilities: the lane's records here (recorded_allow) over the environment's
    allow list (env_allow). A service window (LOOMATIC_LANE_SERVICE) holds none, and so does a lane started before
    the rename, which only its former variables mark (UNNAMED_LANE)."""
    name = lane_name(environ)
    if not name:
        return (UNNAMED_LANE if former_lane(environ) else None), set()
    allowed = env_allow(environ)
    if (recorded := recorded_allow(name, environ)) is not None:
        allowed = recorded
    if environ.get(LANE_VAR + "_SERVICE"):
        allowed = set()
    return name, allowed


REX_APP_BIN = ("Library/Application Support/com.superlogical.rex/RexServer/Versions/Current/Rex Server.app"
               "/Contents/MacOS/rex")  # Rex's bundled CLI on macOS (mux_shared.REX_APP_BIN)
MUX_TIMEOUT = 10


def process_ancestors() -> set[int]:
    """This process and its ancestors (pids): /proc on Linux, else one `ps` listing (macOS). What a process cannot
    change: an unprivileged process can leave its ancestry (setsid, a double fork) but never join another's."""
    return set(process_chain())


def process_chain() -> list[int]:
    """This process and its ancestors, nearest first (process_ancestors in order)."""
    chain: list[int] = []
    pid = os.getpid()
    if os.path.exists(f"/proc/{pid}/stat"):
        while pid > 1 and pid not in chain:
            chain.append(pid)
            try:
                pid = int(Path(f"/proc/{pid}/stat").read_text().rsplit(")", 1)[1].split()[1])
            except (OSError, ValueError, IndexError):
                break
        return chain
    parents: dict[int, int] = {}
    try:
        listing = subprocess.run(["/bin/ps", "-A", "-o", "pid=,ppid="], capture_output=True, text=True,
                                 timeout=MUX_TIMEOUT, check=False, env={"PATH": "/usr/bin:/bin", "LC_ALL": "C"}).stdout
    except (OSError, subprocess.SubprocessError):
        listing = ""
    for line in listing.splitlines():
        fields = line.split()
        if len(fields) == 2 and fields[0].isdigit() and fields[1].isdigit():
            parents[int(fields[0])] = int(fields[1])
    while pid > 1 and pid not in chain:
        chain.append(pid)
        pid = parents.get(pid, 0)
    return chain


MUX_ROUTE_KEY = "multiplexer"  # the record's route to its multiplexer (mux_lane/guard_route.py)
MUX_ENV_PREFIXES = ("REX_", "HERDR_")  # the caller's routing to a multiplexer: never followed for a recorded route
PROBE_PATH = "/usr/bin:/bin"  # the only PATH a recorded route's probe gets (as process_ancestors' ps)


def probe_env() -> dict[str, str]:
    """The fixed environment of a recorded route's probe: PATH and LC_ALL, and HOME from the password database
    (a record naming Loomatic's rex shim, as records written before rex_route resolved it do, finds Rex's
    bundled CLI under it), never one of the caller's variables: no HOME, XDG_*, PATH, REX_*/HERDR_*, dynamic
    linker (DYLD_*, LD_*), PYTHON*, BASH_ENV, ENV or IFS of the caller reaches the multiplexer CLI (security
    review R2-F1, R2-F2)."""
    env = {"PATH": PROBE_PATH, "LC_ALL": "C"}
    try:
        home = pwd.getpwuid(os.getuid()).pw_dir
    except (KeyError, OSError):
        home = ""
    if home and os.path.isabs(home) and "\0" not in home:
        env["HOME"] = home
    return env


def pane_argv(record: dict, environ: dict[str, str]) -> tuple[list[str], dict[str, str]] | None:
    """The call that asks the multiplexer running the record's pane for its root process, and its environment.

    A current record names that multiplexer (MUX_ROUTE_KEY: the absolute `program` and the `server` its
    writer reached, a Rex endpoint or a Herdr socket): only that program is run, at that server (`-S` for Rex,
    HERDR_SOCKET_PATH for Herdr, never `--session`, which a HOME of the caller's would resolve), in a fixed
    environment (probe_env), never the caller's; a null or malformed route binds nothing. A legacy record
    without the key (a lane still open across the upgrade, or a mirror an older peer wrote) keeps the former legacy
    route: rex/herdr on the caller's PATH (Rex's bundled CLI on macOS), with the caller's environment and the
    record's Herdr session."""
    pane = record.get("pane_id")
    rex = (record.get("backend") or ("rex" if isinstance(pane, str) and pane.startswith("block:") else "herdr")) == "rex"
    if MUX_ROUTE_KEY in record:
        route = record[MUX_ROUTE_KEY]
        program = route.get("program") if isinstance(route, dict) else None
        server = route.get("server") if isinstance(route, dict) else None
        if not (isinstance(program, str) and os.path.isabs(program) and isinstance(server, str) and server
                and "\0" not in program + server):
            return None
        env = probe_env()
        if rex:
            return [program, "--autostart=false", "-S", server, "block", "call", "-b", pane, "process"], env
        if not os.path.isabs(server):
            return None
        return [program, "pane", "process-info", "--pane", pane], {**env, "HERDR_SOCKET_PATH": server}
    if rex:  # legacy route (no MUX_ROUTE_KEY)
        program = shutil.which("rex", path=environ.get("PATH"))
        bundled = Path(environ.get("HOME") or Path.home()) / REX_APP_BIN
        if not program and bundled.is_file():
            program = str(bundled)
        return ([program, "--autostart=false", "block", "call", "-b", pane, "process"], environ) if program else None
    program = shutil.which("herdr", path=environ.get("PATH"))
    session = record.get("session")
    if session is not None and not (isinstance(session, str) and re.fullmatch(r"[A-Za-z0-9._-]+", session)
                                    and session not in (".", "..")):
        return None  # invalid route metadata never means the default session (final check R3-5)
    routed = ["--session", session] if session is not None else []
    return ([program, *routed, "pane", "process-info", "--pane", pane], environ) if program else None


def pane_root(record: dict, environ: dict[str, str]) -> int | None:
    """The root process of the record's own pane, as the multiplexer that runs it on this machine reports it now
    (pane_argv: the record's own route, else the legacy one): Rex `block call process` (child.pid: the lane runner,
    which later execs the lane's shell), Herdr `pane process-info` (shell_pid: the pane's shell, which runs the
    harness). None when it cannot say."""
    pane = record.get("pane_id")
    if not isinstance(pane, str) or not pane:
        return None
    call = pane_argv(record, environ)
    if call is None:
        return None
    argv, env = call
    try:
        done = subprocess.run(argv, capture_output=True, text=True, timeout=MUX_TIMEOUT, check=False,
                              stdin=subprocess.DEVNULL, env=env)
        payload = json.loads(done.stdout) if done.returncode == 0 else {}
    except (OSError, subprocess.SubprocessError, ValueError):
        return None
    if not isinstance(payload, dict):
        return None
    if argv[1] == "--autostart=false":
        child = payload.get("child")
        pid = child.get("pid") if isinstance(child, dict) else None
    else:
        result = payload.get("result")
        info = result.get("process_info") if isinstance(result, dict) else None
        pid = info.get("shell_pid") if isinstance(info, dict) else None
    return pid if isinstance(pid, int) and not isinstance(pid, bool) and pid > 1 else None


def exec_lane(environ: dict[str, str], *, root_of=pane_root, ancestors=process_ancestors) -> tuple[str, set[str]]:
    """exec_lane_scope, its capabilities a Capabilities set carrying their scope."""
    lane, allowed, scope = exec_lane_scope(environ, root_of=root_of, ancestors=ancestors)
    return lane, Capabilities.held(allowed, scope)


def exec_lane_scope(environ: dict[str, str], *, root_of=pane_root, ancestors=process_ancestors
                    ) -> tuple[str, set[str], tuple[str, ...] | None]:
    """The lane and capabilities of the exec-time guard, which runs only where a lane put it (the shims
    first on PATH, the pre-push hook in GIT_CONFIG_COUNT): always a lane, whatever its environment now says.

    Only a lane record on this machine grants a capability (its `allow` list): the start record of a local lane
    or the mirror of a lane started elsewhere (${XDG_STATE_HOME:-~/.local/state}/lane). The caller's
    environment only picks which records to try (pane_id HERDR_PANE_ID or REX_BLOCK, or the name LOOMATIC_LANE);
    a record counts only when the multiplexer running its own pane, asked through the route the record names (its
    absolute program and server; pane_argv), reports that pane's root process (the Rex lane runner, the
    Herdr pane shell) as this process or one of its ancestors: a spoofed pane ID or lane name selects a sibling's
    record, never its authority, and a multiplexer on the caller's PATH or socket variables is never asked for a
    record that names its own. Several bound records give what all of them allow. No bound record
    (none found, a hidden state directory, a process outside its lane's process tree, no multiplexer answer):
    no capability, never LOOMATIC_LANE_ALLOW. With the scope of the bound records (held_scope)."""
    named = lane_name(environ)
    names = [named] if named else []
    panes = {environ.get("HERDR_PANE_ID"), environ.get("REX_BLOCK")} - {None, ""}
    state = lane_state(environ)
    stems = {re.sub(r"[^A-Za-z0-9_.-]", "_", name): name for name in names}
    try:
        paths = sorted(state.glob("*.lane")) + sorted(state.glob("*.mirror"))
    except OSError:
        paths = []
    candidates: list[tuple[str, dict, bool]] = []
    for path in paths:
        try:
            data = json.loads(path.read_text())
        except (OSError, ValueError):
            continue
        if not isinstance(data, dict) or not isinstance(data.get("allow"), list) or not all(
                isinstance(data.get(field), str) for field in ("pane_id", "session", "backend")
                if data.get(field) is not None):
            continue  # unreadable metadata: no record (final check R3-5)
        if path.suffix == ".lane" and data.get("machine"):
            continue  # a remote lane's start record: its pane lives on another machine
        if data.get("pane_id") in panes or path.stem in stems:
            candidates.append((path.stem, data, path.suffix == ".mirror"))
    bound: list[tuple[str, set[str], str | None]] = []
    lineage: set[int] | None = None
    roots: dict[object, int | None] = {}
    for stem, data, mirror in candidates:
        pane = (data.get("pane_id"), data.get("session"), data.get("backend"),
                json.dumps(data.get(MUX_ROUTE_KEY), sort_keys=True) if MUX_ROUTE_KEY in data else None)
        if pane not in roots:
            roots[pane] = root_of(data, environ)
        if roots[pane] is None:
            continue
        lineage = ancestors() if lineage is None else lineage
        if roots[pane] in lineage:  # its grant and expiry, and where that grant holds
            bound.append((stem, record_allow(data, mirror=mirror, state=state),
                          record_scope(data, mirror=mirror, state=state)))
    if not bound:
        return named or UNNAMED_LANE, set(), None
    lane = next((stems[stem] for stem, _, _ in bound if stem in stems), bound[0][0])
    return (lane, set.intersection(*(allow for _, allow, _ in bound)),
            held_scope([(allow, scope) for _, allow, scope in bound]))
