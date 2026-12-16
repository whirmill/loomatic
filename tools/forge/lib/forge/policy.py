"""The repository's forge policy (.agents/forge.toml)."""
from __future__ import annotations

import re
import sys
import tomllib
from pathlib import Path
from typing import Any

from .core import CONFIG, DEFAULT_STATUS, METHODS, Repo, Stop, git, run
from .jobs import parse_expected_jobs
from .machines import parse_skip
from .packages import parse_packages


def parse_config(text: str, where: str) -> dict[str, Any]:
    try:
        return tomllib.loads(text)
    except tomllib.TOMLDecodeError as error:
        raise Stop(f"{CONFIG} on {where} is not valid TOML: {error}") from error


def config_at(commit: str) -> dict[str, Any] | None:
    """The config in a commit, or None when the commit has no such file."""
    if run("git", "cat-file", "-e", f"{commit}:{CONFIG}", check=False).returncode != 0:
        return None
    return parse_config(git("show", f"{commit}:{CONFIG}"), commit[:12])


def default_config(remote: str) -> tuple[str, str, str, dict[str, Any] | None]:
    """Fetch the remote's default branch: (branch, ref, sha, config or None)."""
    head = run("git", "ls-remote", "--symref", remote, "HEAD", check=False)
    match = re.search(r"^ref: refs/heads/(\S+)\tHEAD$", head.stdout, re.MULTILINE)
    if head.returncode != 0 or not match:
        raise Stop(f"cannot read the default branch of {remote}, where the repository policy lives "
                   f"({(head.stderr or 'no HEAD').strip()}); the worktree's {CONFIG} is never used instead")
    branch = match.group(1)
    ref = f"refs/remotes/{remote}/{branch}"
    git("fetch", "--quiet", remote, f"+refs/heads/{branch}:{ref}")
    sha = git("rev-parse", ref)
    return branch, ref, sha, config_at(sha)


def changed_keys(a: dict[str, Any], b: dict[str, Any]) -> list[str]:
    keys = []
    for key in sorted(set(a) | set(b)):
        x, y = a.get(key), b.get(key)
        if isinstance(x, dict) and isinstance(y, dict | None) or isinstance(y, dict) and x is None:
            x, y = x or {}, y or {}
            keys += [f"{key}.{k}" for k in sorted(set(x) | set(y)) if x.get(k) != y.get(k)]
        elif x != y:
            keys.append(key)
    return keys


def make_repo(data: dict[str, Any], slug: str | None, top: Path, base_ref: str, source: str) -> Repo:
    remote = data.get("remote", "origin")
    if not slug:
        slug = data.get("repo")
    if not slug:
        url = git("remote", "get-url", remote)
        match = re.search(r"github\.com[:/]([^/]+/[^/]+?)(?:\.git)?/?$", url)
        if not match:
            raise Stop(f"cannot tell the GitHub repository from remote {remote} ({url}); pass --repo")
        slug = match.group(1)
    if "mirror" in data:
        raise Stop(f"{CONFIG}: [[mirror]] is no longer supported (forge-task pushes no mirror); remove it")
    status = {**DEFAULT_STATUS, **data.get("status", {})}
    bad = sorted(k for k, v in status.items() if not (isinstance(v, str) and v))
    if bad:
        raise Stop(f"{CONFIG}: [status] values must be Project Status names ({', '.join(bad)})")
    required = data.get("required_checks", [])
    if "required_checks" in data and not (
            isinstance(required, list) and required and all(isinstance(n, str) and n for n in required)):
        raise Stop(f"{CONFIG}: required_checks must be a non-empty list of check names")
    post_merge, packages, machine_skip = data.get("post_merge"), None, None
    if post_merge is not None:
        command, timeout = (post_merge.get("command"), post_merge.get("timeout", 900)) if isinstance(post_merge, dict) else (None, None)
        if not (isinstance(command, str) and command.strip() and isinstance(timeout, int | float)
                and not isinstance(timeout, bool) and 0 < timeout <= 3600):
            raise Stop(f"{CONFIG}: [post_merge] needs a command and a timeout of at most 3600 s")
        packages = parse_packages(post_merge)
        machine_skip = parse_skip(post_merge)
        post_merge = (command, float(timeout))
    merge_method, project = data.get("merge_method"), data.get("project")
    if merge_method is not None and merge_method not in METHODS:
        raise Stop(f"{CONFIG}: merge_method must be one of {', '.join(METHODS)} (got {merge_method!r})")
    if project is not None and not (isinstance(project, str) and project):
        raise Stop(f"{CONFIG}: project must be a Project title (got {project!r})")
    merge_author = data.get("merge_author")
    if merge_author not in (None, "git"):
        raise Stop(f"{CONFIG}: merge_author must be \"git\" (got {merge_author!r})")
    develop = data.get("develop")
    default = base_ref.removeprefix(f"refs/remotes/{remote}/")
    if develop is not None and not (isinstance(develop, str) and develop and develop != default
                                    and not develop.startswith("-") and not any(c.isspace() for c in develop)):
        raise Stop(f"{CONFIG}: develop must be a branch name other than the default branch {default} "
                   f"(no whitespace, no leading -; got {develop!r})")
    # [tests] (independent test authoring) was retired: an old table is ignored, with a warning to remove it
    retired = f"{CONFIG} on {source}: [tests] is retired and ignored; remove it" if "tests" in data else None
    return Repo(slug, remote, top, merge_method, project, status,
                bool(data.get("merge_queue", False)), required, post_merge, base_ref, source,
                warning=retired, merge_author=merge_author, develop=develop,
                expected_jobs=parse_expected_jobs(data), packages=packages,
                machine_skip=machine_skip)


def load_repo(slug: str | None) -> Repo:
    """The policy on the owning remote's default branch; the worktree's copy is only compared."""
    top = Path(git("rev-parse", "--show-toplevel"))
    remote = "origin"
    for _ in range(2):
        branch, ref, sha, data = default_config(remote)
        named = (data or {}).get("remote", "origin")
        if named == remote:
            break
        remote = named
    else:
        raise Stop(f"{CONFIG} on the default branches of origin and {remote} name different owning remotes")
    where = f"{remote}/{branch}@{sha[:12]}"
    repo = make_repo(data or {}, slug, top, ref, where if data is not None else f"defaults (no {CONFIG} on {where})")
    path = top / CONFIG
    try:
        local = tomllib.loads(path.read_text()) if path.is_file() else {}
        changed = changed_keys(local, data or {})
    except tomllib.TOMLDecodeError:
        changed = ["(unreadable)"]
    if changed:
        differs = (f"this worktree's {CONFIG} differs from {remote}/{branch} in {', '.join(changed)}; "
                   f"using {remote}/{branch}")
        repo.warning = f"{repo.warning}; {differs}" if repo.warning else differs
    return repo


def head_config(repo: Repo, pr: dict[str, Any], head: str, slug: str | None) -> Repo:
    """The policy of a PR that changes it, read from its verified head (bootstrap only)."""
    def have() -> bool:
        return run("git", "cat-file", "-e", f"{head}^{{commit}}", check=False).returncode == 0
    if not have():
        run("git", "fetch", "--quiet", repo.remote, f"refs/heads/{pr['headRefName']}", check=False)
    if not have():
        raise Stop(f"cannot read the head {head[:12]} from {repo.remote} to take its {CONFIG}")
    base = git("merge-base", repo.base_ref, head)
    diff = run("git", "diff", "--quiet", base, head, "--", str(CONFIG), check=False).returncode
    if diff == 0:
        raise Stop(f"--config-from-head: PR #{pr['number']} does not change {CONFIG}, so it is finished with "
                   f"the default branch's policy ({repo.source}); rerun without the flag")
    if diff != 1:
        raise Stop(f"cannot compare {CONFIG} between {base[:12]} and {head[:12]}")
    data = config_at(head)
    source = (f"{pr['headRefName']}@{head[:12]} (PR head, --config-from-head)" if data is not None
              else f"defaults (the PR head {head[:12]} removes {CONFIG}; --config-from-head)")
    new = make_repo(data or {}, slug, repo.top, repo.base_ref, source)
    if (new.slug, new.remote) != (repo.slug, repo.remote):
        raise Stop(f"--config-from-head: the PR head names {new.slug} via {new.remote}, not {repo.slug} via "
                   f"{repo.remote}; finish it with the default branch's policy")
    return new


def announce(repo: Repo, command: str) -> None:
    if repo.warning:
        print(f"forge-task {command}: warning: {repo.warning}", file=sys.stderr, flush=True)
    print(f"Config   {repo.source}", flush=True)
