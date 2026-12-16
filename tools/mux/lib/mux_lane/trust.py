"""The workspace-trust dialogs of Claude Code, Antigravity (`agy`) and Codex, and the session trust of agy and Codex.

One rule answers them all (the same-origin trust rule): this machine's Claude trusts a checkout whose normalized
origin is the lane's. An agy or Codex lane gets that trust for its session only (agy's `--settings`, Codex's
`-c projects=...`, never saved), so its dialog does not come; when it comes anyway, it is answered under the
same rule. A trust agy or Codex saves on that answer stays saved: `close` never edits a harness's settings (#159).
"""
from __future__ import annotations

import contextlib
import json
import os
import time
from dataclasses import dataclass
from pathlib import Path

from mux_shared import normalize_remote

from .api import lane_agent, lane_screen, send_keys, wait_state
from .checkouts import git_origin
from .config import AGY_SESSION, AGY_TRUST, CLAUDE_TRUST, CODEX_TRUST, TRUST_READY_MS, TrustDialog
from .errors import LaneError
from .state import log, state_path
from .texts import DIALOG_RULE


@dataclass(frozen=True)
class Harness:
    name: str  # as messages say it
    dialog: TrustDialog
    yes: str = "Yes, I trust this folder"  # the option that trusts, as messages say it


HARNESSES = {"claude": Harness("Claude", CLAUDE_TRUST), "agy": Harness("Antigravity", AGY_TRUST),
             "codex": Harness("Codex", CODEX_TRUST, "1. Trust and continue")}


def claude_trusted_checkout(origin: str) -> str | None:
    """A checkout this machine's Claude trusts whose normalized origin is `origin`, or None.

    Reads only the projects' keys and their hasTrustDialogAccepted flags; nothing else of
    the config is used or printed. A key counts only as a checkout's top level (it has .git).
    """
    home = os.environ.get("CLAUDE_CONFIG_DIR")
    config = Path(home).expanduser() / ".claude.json" if home else Path.home() / ".claude.json"
    try:
        projects = json.loads(config.read_text()).get("projects")
    except (OSError, ValueError, AttributeError):
        return None
    if not isinstance(projects, dict):
        return None
    for key, project in projects.items():
        if not (isinstance(project, dict) and project.get("hasTrustDialogAccepted") is True):
            continue
        with contextlib.suppress(OSError, ValueError):
            if (Path(key) / ".git").exists() and normalize_remote(git_origin(key)) == origin:
                return key
    return None


def trusted_origins() -> dict[str, str]:
    """The coordinator's same-origin trust decision for a lane it forwards to another machine (D16): each normalized
    origin this machine's Claude trusts, with the checkout that carries it. Reads only the projects' keys and their
    hasTrustDialogAccepted flags, as claude_trusted_checkout."""
    home = os.environ.get("CLAUDE_CONFIG_DIR")
    config = Path(home).expanduser() / ".claude.json" if home else Path.home() / ".claude.json"
    try:
        projects = json.loads(config.read_text()).get("projects")
    except (OSError, ValueError, AttributeError):
        return {}
    found: dict[str, str] = {}
    for key, project in (projects.items() if isinstance(projects, dict) else []):
        if not (isinstance(project, dict) and project.get("hasTrustDialogAccepted") is True):
            continue
        with contextlib.suppress(OSError, ValueError):
            if (Path(key) / ".git").exists() and (origin := normalize_remote(git_origin(key))):
                found.setdefault(origin, key)
    return found


def forwarded_trust() -> tuple[dict[str, str], str] | None:
    """A forwarded start's trust decision (the coordinator's trusted origins) and the coordinator's machine; None
    for a start typed here."""
    from .forwarded import forwarded
    envelope = forwarded()
    if envelope is None:
        return None
    origins = envelope.start.get("trust")
    return ({str(key): str(value) for key, value in origins.items()} if isinstance(origins, dict) else {},
            envelope.machine)


def trust_rule(cwd: str) -> tuple[str | None, str | None, str, list[str]]:
    """(normalized origin, the trusted checkout, why not, the lane's paths) under the same-origin trust rule.

    The origin is read here, where the lane runs; the trusted checkout is the coordinator's: this machine's Claude
    config's, or for a forwarded start the decision the coordinator forwarded (its trusted origins: this machine's own
    Claude config plays no part). The lane's paths are `cwd` as given and as resolved here (lane_paths)."""
    raw, paths = git_origin(cwd), lane_paths(cwd)
    origin = normalize_remote(raw)
    decided = forwarded_trust()
    if decided is not None:
        origins, machine = decided
        trusted = origins.get(origin) if origin else None
        config = f"the coordinator's Claude config (on {machine})"
    else:
        trusted = claude_trusted_checkout(origin) if origin else None
        config = "this machine's Claude config"
    why = ("" if trusted else f"no checkout with origin {origin} is trusted in {config}" if origin
           else f"{cwd} on this machine has no network origin remote")
    return origin, trusted, why, paths


def trusting() -> str:
    """Who trusts the checkout, in messages: this machine's Claude, or the forwarding coordinator's."""
    decided = forwarded_trust()
    return f"the coordinator's Claude (on {decided[1]})" if decided else "this machine's Claude"


def trust_dialog(lines: list[str], kind: str = "claude") -> tuple[int, int] | None:
    """`kind`'s workspace-trust dialog on screen: (cursor row, "Yes" row) among its lines, else None."""
    spec = HARNESSES[kind].dialog
    headers = [index for index, line in enumerate(lines) if spec.header.match(line)]
    if not headers:
        return None
    footer = next((index for index in range(headers[-1], len(lines)) if spec.footer.match(lines[index])), None)
    if footer is None:
        return None
    dialog = lines[headers[-1]:footer]
    cursors = [index for index, line in enumerate(dialog) if line.startswith(spec.cursor)]
    yes = [index for index, line in enumerate(dialog) if spec.yes.match(line)]
    if not any(spec.question.search(line) for line in dialog) or len(cursors) != 1 or len(yes) != 1:
        return None
    return cursors[0], yes[0]


def accept_trust(name: str, pane: str, cwd: str, kind: str = "claude") -> str:
    """Answer the harness's trust dialog "yes" when the coordinator trusts the same repository; return why.

    LaneError (exit 3, the usual startup-dialog refusal plus the reason) when the dialog is
    another one, or this machine trusts no checkout of the lane's repository.
    """
    from .starting import read_command  # starting imports this module
    harness, yes_label = HARNESSES[kind].name, HARNESSES[kind].yes
    refusal = f"{name} ({pane}) stopped on a dialog at startup: read it in full with {read_command(name)}"
    where = "this machine"
    screen = lane_screen(name) or []
    if not trust_dialog(screen, kind):
        raise LaneError(f"{refusal}, then {DIALOG_RULE}", 3)
    try:
        origin, trusted, why, _ = trust_rule(cwd)
    except LaneError as error:
        raise LaneError(f"{refusal}. It is {harness}'s workspace-trust dialog, left unanswered: the origin of "
                        f"{cwd} on {where} could not be read ({error})", 3) from None
    if not trusted:
        raise LaneError(f"{refusal}. It is {harness}'s workspace-trust dialog, left unanswered: {why}", 3)
    # Select "Yes" (Codex: "1. Trust and continue") by its label: move the cursor to its row once, see it there,
    # then confirm.
    cursor, yes = trust_dialog(screen, kind)
    if cursor != yes:
        send_keys(name, *(["down" if yes > cursor else "up"] * abs(yes - cursor)))
        deadline = time.monotonic() + 5
        while time.monotonic() < deadline:
            time.sleep(0.3)
            spot = trust_dialog(lane_screen(name) or [], kind)
            if spot and spot[0] == spot[1]:
                cursor = yes
                break
    if cursor != yes:
        raise LaneError(f"{refusal}. It is {harness}'s workspace-trust dialog; the cursor did not reach "
                        f"\"{yes_label}\", nothing was confirmed: answer it there", 3)
    send_keys(name, "enter")
    reason = (f"workspace trust accepted: {trusting()} trusts {trusted}, a checkout of the same "
              f"repository ({origin}) as {cwd} on {where}")
    log(state_path(name, ".log"), reason)
    state, error = wait_state(name, ("idle", "done"), TRUST_READY_MS)
    if state:
        return reason
    _, state, _ = lane_agent(name)
    if state == "blocked":
        raise LaneError(f"{reason}; then {refusal} (another one)", 3)
    raise LaneError(f"{reason}; then it was not ready within {TRUST_READY_MS // 1000} s ({error}): read it with "
                    f"{read_command(name)}")


# Session trust: agy's --settings and Codex's -c, never saved ------------------------------------------


def lane_paths(cwd: str) -> list[str]:
    """The lane's directory as agy may key it: as given, and resolved (agy records /tmp as /private/tmp)."""
    paths = [cwd]
    with contextlib.suppress(OSError):
        if (real := os.path.realpath(cwd)) != cwd:
            paths.append(real)
    return paths


def agy_session_settings(trusted_paths: list[str] | None) -> str:
    """agy's --settings for a lane: Default agent mode (no `auto`), and session-only trust when granted."""
    return json.dumps({**AGY_SESSION, **({"trustedWorkspaces": trusted_paths} if trusted_paths else {})},
                      separators=(",", ":"))


def session_trust(kind: str, cwd: str) -> tuple[list[str] | None, str]:
    """(the paths to trust for the session, what start prints) for an agy or Codex lane in `cwd`, under the same-origin trust rule.

    The origin unreadable or no trusted checkout: no trust, and the dialog (if it comes) exits 3 at start.
    On a peer, its path as given and as the peer resolved it (an older peer reports only the first)."""
    where = "this machine"
    what = "agy workspace" if kind == "agy" else "Codex folder"
    try:
        origin, trusted, why, paths = trust_rule(cwd)
    except LaneError as error:
        return None, f"{what} trust not granted: the origin of {cwd} on {where} could not be read ({error})"
    if not trusted:
        return None, f"{what} trust not granted: {why}"
    return paths, (f"{what} trusted for this session only: {trusting()} trusts {trusted}, a "
                   f"checkout of the same repository ({origin}) as {cwd} on {where}")


def agy_seed(cwd: str) -> tuple[list[str] | None, str]:
    """session_trust for an agy lane."""
    return session_trust("agy", cwd)


def codex_session_override(paths: list[str]) -> str:
    """Codex's `-c` value trusting `paths` for this session only: the whole [projects] table as one inline table.

    A dotted `projects."<path>".trust_level` does not work: Codex splits the key on every dot, the path's
    included (live, 0.174.0). The session's table replaces the saved one, which only says where else Codex may
    start trusted; nothing is written to config.toml."""
    # JSON escapes quotes, backslashes and C0 controls the TOML way; TOML also forbids a raw DEL (U+007F).
    delete = "\\u007f"  # hoisted: a backslash inside an f-string expression is a SyntaxError before Python 3.12
    entries = ",".join(f'{json.dumps(path, ensure_ascii=False).replace(chr(0x7F), delete)}={{trust_level="trusted"}}'
                       for path in paths)
    return f"projects={{{entries}}}"


SESSION_TRUST = ("agy", "codex")  # the harnesses a lane trusts for its session (session_trust)
