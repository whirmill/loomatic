"""Errors, the repository record and bounded git and gh calls."""
from __future__ import annotations

import json
import os
import re
import subprocess
import time
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

CONFIG = Path(".agents/forge.toml")
DEFAULT_STATUS = {"start": "In progress", "merged": "Done"}
METHODS = ("merge", "squash", "rebase")
POLL_SECONDS = float(os.environ.get("FORGE_TASK_POLL_SECONDS", "2"))
POLL_TRIES = 6
# gh's agent hint ("use gh event listen instead of polling"): dropped from all gh output.
GH_HINT_START = "hint: if you need to wait for"
GH_HINT_END = "Event subscriptions are in preview"


class Stop(Exception):
    """A condition that needs a human; nothing after it was done."""


@dataclass(frozen=True)
class ExpectedJobs:
    """One [[expected_jobs]] entry: when a changed path matches paths, each job must have passed on the head."""
    workflow: str            # the workflow file, e.g. .github/workflows/unit.yml (a run's `path`)
    jobs: tuple[str, ...]    # job names as the run's jobs listing names them (each matrix instance its own)
    paths: tuple[str, ...]   # GitHub `paths` filter patterns, in order; a leading ! negates


@dataclass(frozen=True)
class PackageNotice:
    """[post_merge.packages]: when the merged diff touches paths, finish prints command for each synced machine."""
    paths: tuple[str, ...]   # GitHub `paths` filter patterns, in order; a leading ! negates
    command: str             # the explicit install command to run in each synced machine's checkout


@dataclass(frozen=True)
class MachineSkip:
    """[post_merge.skip]: the post-merge loop skips a machine whose file (a JSON object under its home) has key set to
    one of values, with that reason (Loomatic: an install record naming the access-only profile)."""
    file: str                  # ~/-relative path on the machine
    key: str                   # the JSON object's key
    values: tuple[str, ...]    # the values that skip the machine


@dataclass
class Repo:
    slug: str
    remote: str
    top: Path
    merge_method: str | None = None
    project: str | None = None
    status: dict[str, str] = field(default_factory=dict)
    merge_queue: bool = False
    required_checks: list[str] = field(default_factory=list)
    post_merge: tuple[str, float] | None = None  # (command, timeout s) run after the fast-forwards
    base_ref: str = ""            # refs/remotes/<remote>/<default branch>, as fetched
    source: str = "defaults"      # the Config line: where the policy was read
    warning: str | None = None
    merge_author: str | None = None  # "git": the merge commit's author email is this checkout's user.email
    develop: str | None = None    # the long-lived branch feature PRs target (opt-in); main gets it by promotion
    expected_jobs: list[ExpectedJobs] = field(default_factory=list)  # opt-in: path-filtered jobs finish verifies
    packages: PackageNotice | None = None  # opt-in: the package-command notice after the post-merge loop
    machine_skip: MachineSkip | None = None  # opt-in: machines the post-merge loop skips by their own record


def strip_gh_hint(text: str) -> str:
    """text without gh's agent hint block: from its `hint: if you need to wait for` line through the
    `Event subscriptions are in preview` line (or the end of the hint's indented lines)."""
    if GH_HINT_START not in text:
        return text
    kept: list[str] = []
    lines = text.splitlines(keepends=True)
    index = 0
    while index < len(lines):
        if not lines[index].startswith(GH_HINT_START):
            kept.append(lines[index])
            index += 1
            continue
        index += 1
        while index < len(lines) and lines[index][:1] in (" ", "\t"):
            index += 1
            if GH_HINT_END in lines[index - 1]:
                break
    return "".join(kept)


def run(*args: str, cwd: Path | None = None, check: bool = True,
        env: dict[str, str] | None = None) -> subprocess.CompletedProcess[str]:
    try:
        result = subprocess.run(args, cwd=cwd, capture_output=True, text=True,
                                env=None if env is None else {**os.environ, **env})
    except OSError as error:
        raise Stop(f"{args[0]} is not available: {error}") from error
    if args[0] == "gh":
        result.stdout, result.stderr = strip_gh_hint(result.stdout), strip_gh_hint(result.stderr)
    if check and result.returncode != 0:
        raise Stop(f"`{' '.join(args[:4])}` failed: {(result.stderr or result.stdout).strip()}")
    return result


def git(*args: str, cwd: Path | None = None) -> str:
    return run("git", *args, cwd=cwd).stdout.strip()


def gh_json(*args: str) -> Any:
    return json.loads(run("gh", *args).stdout)


def graphql(query: str, **variables: str | int) -> Any:
    args = ["gh", "api", "graphql", "-f", f"query={query}"]
    for key, value in variables.items():
        args += ["-F" if isinstance(value, int) else "-f", f"{key}={value}"]
    return json.loads(run(*args).stdout)["data"]


def worktrees(cwd: Path | None = None) -> dict[str, Path]:
    """Branch name -> worktree path."""
    result: dict[str, Path] = {}
    path: Path | None = None
    for line in git("worktree", "list", "--porcelain", cwd=cwd).splitlines():
        if line.startswith("worktree "):
            path = Path(line[9:])
        elif line.startswith("branch refs/heads/") and path:
            result[line[18:]] = path
    return result


def require_clean(path: Path, what: str) -> None:
    dirty = git("status", "--porcelain", "--untracked-files=all", cwd=path)
    if dirty:
        raise Stop(f"the {what} worktree {path} is not clean:\n{dirty}")


def remote_sha(remote: str, branch: str, cwd: Path) -> str | None:
    out = run("git", "ls-remote", remote, f"refs/heads/{branch}", cwd=cwd).stdout.split()
    return out[0] if out else None


def poll(read, done) -> Any:
    value = read()
    for _ in range(POLL_TRIES - 1):
        if done(value):
            break
        time.sleep(POLL_SECONDS)
        value = read()
    return value


def normalize_remote(url: str | None) -> str | None:
    """`host/owner/repo`, lowercase, for a network remote; None for a local path or file URL.

    The same as engram_memory.normalize_remote and the lane engine's, mirrored because this
    script is installed on its own; a test keeps them equal.
    """
    if not url or url.startswith(("file:", "/", ".")):
        return None
    match = re.fullmatch(r"(?:[a-z][a-z0-9+.-]*://)?(?:[^@/\s]+@)?([^/:\s]+)(?::\d+)?[:/](.+?)(?:\.git)?/*", url.strip(), re.I)
    if not match:
        return None
    name = f"{match[1]}/{match[2]}".lower()
    return name if re.fullmatch(r"[a-z0-9._-]+(/[a-z0-9._-]+)+", name) and ".." not in name else None
