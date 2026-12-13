"""The lane's repository: origin, fresh main, worktrees."""
from __future__ import annotations

import contextlib
import json
import os
import shutil
import signal
import subprocess
from pathlib import Path

from . import ctx
from .api import live_lanes
from .backend import LocalPanes
from .config import BRANCH_NAME, FRESH_MAIN_S
from .errors import LaneError
from .remote import remote
from .state import lane_records


def git_origin(path: str | Path) -> str | None:
    """The raw remote.origin.url of the repository at path, or None."""
    try:
        result = subprocess.run(["git", "-C", str(path), "config", "--get", "remote.origin.url"],
                                capture_output=True, text=True, timeout=10, stdin=subprocess.DEVNULL)
    except (OSError, subprocess.SubprocessError):
        return None
    return (result.stdout.strip() or None) if result.returncode == 0 else None


def primary_checkout(path: str | Path) -> Path | None:
    """The primary checkout (main worktree) of the repository at path, or None."""
    try:
        result = subprocess.run(["git", "-C", str(path), "rev-parse", "--path-format=absolute", "--git-common-dir"],
                                capture_output=True, text=True, timeout=10, stdin=subprocess.DEVNULL)
    except (OSError, subprocess.SubprocessError):
        return None
    common = Path(result.stdout.strip()) if result.returncode == 0 and result.stdout.strip() else None
    return common.parent.resolve() if common and common.name == ".git" else None


def fresh_main(cwd: str, busy: list | None = None, own_pane: str | None = None) -> str:
    """Fast-forward the primary checkout of cwd's repository with git-ff-default: its line, never fatal.

    Skipped when a recorded lane on this machine works in that primary checkout itself
    (`busy`: the lanes' cwds): a reader there would see its tree move. own_pane is the
    lane's own new pane (a project workspace's root, created in cwd): git-ff-default
    treats it as the caller, so it never blocks its own lane's fresh main.
    """
    tool = shutil.which("git-ff-default")
    if not tool:
        return "fresh main skipped (git-ff-default not installed)"
    primary = primary_checkout(cwd) if busy else None
    for entry in busy or []:
        with contextlib.suppress(OSError, TypeError, ValueError):
            if primary and Path(entry["cwd"]).resolve() == primary:
                return f"fresh main skipped ({primary} is in use by lane {entry['lane']})"
    try:
        with subprocess.Popen([tool, cwd], stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                              text=True, start_new_session=True,
                              env={**os.environ, "GIT_TERMINAL_PROMPT": "0",
                                   **({"HERDR_PANE_ID": own_pane} if own_pane else {})}) as call:
            try:
                stdout, stderr = call.communicate(timeout=FRESH_MAIN_S)
            except subprocess.TimeoutExpired:
                with contextlib.suppress(OSError):
                    os.killpg(call.pid, signal.SIGKILL)  # git fetch and its ssh too
                call.communicate()
                return f"fresh main: git-ff-default timed out after {FRESH_MAIN_S:g} s"
    except OSError as error:
        return f"fresh main: git-ff-default failed ({error})"
    text = "; ".join(line.strip() for line in stdout.splitlines() if line.strip())[:300]
    if call.returncode == 0:
        return f"fresh main: {text or '(no output)'}"
    detail = text or " ".join(stderr.split())[-300:] or "no output"
    return f"fresh main: git-ff-default exit {call.returncode}: {detail}"


def lane_fresh_main(cwd: str, exclude: str, own_pane: str | None = None) -> str:
    """fresh_main where the lane runs, skipped when a recorded lane there works in the primary checkout."""
    label = ctx.MACHINE["label"] if ctx.MACHINE else None
    busy = [{"lane": name, "cwd": record.get("cwd")} for name, record in lane_records()
            if name != exclude and record.get("machine") == label and record.get("cwd")]
    if not ctx.MACHINE:
        return fresh_main(cwd, busy, own_pane)
    try:
        line = remote("fresh", "--cwd", cwd, "--data", json.dumps(busy), *(["--pane", own_pane] if own_pane else []),
                      timeout=FRESH_MAIN_S + 30).get("line")
    except LaneError as error:
        return f"fresh main skipped on {ctx.MACHINE['label']} ({error})"
    return f"{line or 'fresh main: no answer'} (on {ctx.MACHINE['label']})"


ORIGIN_FETCH_S = 60.0  # one branch's fetch from origin, before a new branch is made


def origin_branch(repo: str, branch: str) -> tuple[bool, str | None]:
    """Whether origin has `branch`, after fetching it into origin/<branch>: (found, note).

    No origin: not found. A fetch that fails for another reason than a missing ref (offline, auth)
    falls back to the origin/<branch> already there, and the note says so.
    """
    if not git_origin(repo):
        return False, None
    ref = f"refs/remotes/origin/{branch}"
    argv = ["git", "-C", repo, "fetch", "--quiet", "--no-tags", "origin", f"+refs/heads/{branch}:{ref}"]
    try:
        with subprocess.Popen(argv, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE,
                              text=True, start_new_session=True,
                              # C locale: its stderr is matched below (a Rex shell carries LANG=it_IT.UTF-8)
                              env={**os.environ, "GIT_TERMINAL_PROMPT": "0", "LC_ALL": "C"}) as call:
            try:
                stderr = call.communicate(timeout=ORIGIN_FETCH_S)[1]
                returncode = call.returncode
            except subprocess.TimeoutExpired:
                with contextlib.suppress(OSError):
                    os.killpg(call.pid, signal.SIGKILL)  # git and its ssh too
                call.communicate()
                stderr, returncode = f"timed out after {ORIGIN_FETCH_S:g} s", -1
    except OSError as error:
        stderr, returncode = str(error), -1
    if returncode == 0:
        return True, None
    if "couldn't find remote ref" in stderr:
        return False, None  # gone from origin: a stale origin/<branch> is no base
    try:
        known = subprocess.run(["git", "-C", repo, "show-ref", "--verify", "--quiet", ref], capture_output=True,
                               timeout=30, stdin=subprocess.DEVNULL).returncode == 0
    except (OSError, subprocess.SubprocessError):
        known = False
    detail = " ".join(stderr.split())[-200:] or f"exit {returncode}"
    fallback = f"using the origin/{branch} already fetched" if known else f"no origin/{branch} known"
    return known, f"fetch of origin/{branch} failed ({detail}); {fallback}"


def upstream_of(repo: str, branch: str) -> str:
    """The upstream (short name) of the local `branch`, or "" when it has none."""
    try:
        result = subprocess.run(["git", "-C", repo, "for-each-ref", "--format=%(upstream:short)",
                                 f"refs/heads/{branch}"],
                                capture_output=True, text=True, timeout=30, stdin=subprocess.DEVNULL)
    except (OSError, subprocess.SubprocessError):
        return ""
    return result.stdout.strip() if result.returncode == 0 else ""


def make_worktree(repo: str, branch: str, base: str | None) -> dict:
    """The Worktrunk worktree of `branch` in the repository at `repo`, on this machine: reused, created
    tracking origin/<branch> when only origin has it (`wt switch`), else created as a new
    branch (`wt switch --create`, from `base` or wt's default branch); never with hooks."""
    if not BRANCH_NAME.fullmatch(branch) or ".." in branch:
        raise LaneError(f"--wt-branch {branch!r} is no branch name this accepts ({BRANCH_NAME.pattern})")
    if base is not None and (not BRANCH_NAME.fullmatch(base) or ".." in base):
        raise LaneError(f"--base {base!r} is no ref this accepts ({BRANCH_NAME.pattern})")
    tool = shutil.which("wt")
    if not tool:
        raise LaneError("wt (Worktrunk) is not installed on the lane's machine")
    try:
        exists = subprocess.run(["git", "-C", repo, "show-ref", "--verify", "--quiet", f"refs/heads/{branch}"],
                                capture_output=True, timeout=30, stdin=subprocess.DEVNULL).returncode == 0
    except (OSError, subprocess.SubprocessError) as error:
        raise LaneError(f"git show-ref {branch} in {repo}: {error}") from None
    tracked, note = (False, None) if exists else origin_branch(repo, branch)
    if tracked and base is not None and base != f"origin/{branch}":
        raise LaneError(f"--wt-branch {branch} exists on origin (origin/{branch}) and --base {base} names another "
                        f"base: two candidate bases. Drop --base to track origin/{branch}, or pick another branch name")
    create = not exists and not tracked  # a remote-only branch: plain `wt switch` makes the local tracking branch
    try:
        result = subprocess.run([tool, "-C", repo, "switch", *(["--create"] if create else []), branch,
                                 *(["--base", base] if base and create else []),
                                 "--no-cd", "--no-hooks", "--format", "json"],
                                capture_output=True, text=True, timeout=180, stdin=subprocess.DEVNULL)
    except (OSError, subprocess.SubprocessError) as error:
        raise LaneError(f"wt switch {branch} in {repo}: {error}") from None
    try:
        payload = json.loads(result.stdout or "{}")
    except ValueError:
        payload = {}
    if not isinstance(payload, dict) or not payload.get("path"):
        detail = " ".join((result.stderr or result.stdout).split())[-300:]
        raise LaneError(f"wt switch {branch} in {repo} failed (exit {result.returncode}): {detail or 'no result'}")
    return {"path": payload["path"], "action": payload.get("action") or ("existing" if exists else "created"),
            "branch": payload.get("branch") or branch,
            "base": (payload.get("base_branch") or payload.get("from_remote")
                     or (f"origin/{branch}" if tracked else None)),
            "base_ignored": bool(base and exists), "upstream": upstream_of(repo, branch),
            **({"note": note} if note else {})}


def cwd_taken(name: str, cwd: str, here: LocalPanes | None = None) -> str | None:
    """Another live lane recorded here in the same cwd on the same machine (one writer per worktree); `here`: this
    machine's panes as the caller already listed them."""
    label = ctx.MACHINE["label"] if ctx.MACHINE else None
    # Compare resolved paths locally: macOS /var and /tmp are links to /private/..., and an older record or
    # a hand-written path may hold the unresolved form. A remote cwd is compared as recorded.
    def same(recorded: object) -> bool:
        if not isinstance(recorded, str):
            return False
        if recorded == cwd:
            return True
        return not ctx.MACHINE and os.path.realpath(recorded) == os.path.realpath(cwd)
    return next((lane for lane, record in live_lanes(label, name, here) if same(record.get("cwd"))), None)
