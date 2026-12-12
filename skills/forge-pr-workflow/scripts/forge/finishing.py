"""finish: after the merge, here."""
from __future__ import annotations

import argparse
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

from .core import Repo, Stop, gh_json, git, remote_sha, require_clean, run, worktrees
from .issues import close_issues
from .machines import fast_forward_machines, post_merge_here
from .policy import announce, head_config
from .pulls import checks_verdict, merge, view_pr
from .testing import check_test_authoring


def fast_forward(repo: Repo, default: str, path: Path, merged_sha: str) -> str:
    git("fetch", repo.remote, default, cwd=path)
    upstream = f"refs/remotes/{repo.remote}/{default}"
    if run("git", "merge-base", "--is-ancestor", "HEAD", upstream, cwd=path, check=False).returncode != 0:
        raise Stop(f"local {default} in {path} has diverged from {repo.remote}/{default}; not forcing or rebasing")
    git("merge", "--ff-only", upstream, cwd=path)
    local, remote = git("rev-parse", "HEAD", cwd=path), remote_sha(repo.remote, default, path)
    if local != remote or run("git", "merge-base", "--is-ancestor", merged_sha, "HEAD", cwd=path, check=False).returncode:
        raise Stop(f"{default} at {local[:12]} does not equal {repo.remote}/{default} ({(remote or 'missing')[:12]}) "
                   "or lacks the merge")
    return local


def remove_worktree(repo: Repo, branch: str, head: str, path: Path | None, default_path: Path,
                    delete: bool) -> list[str]:
    lines = []
    if path:
        require_clean(path, "feature")
        run("wt", "-C", str(default_path), "remove", "--foreground", *(() if delete else ("--no-delete-branch",)), branch)
        if branch in worktrees(default_path):
            raise Stop(f"the worktree {path} is still listed after wt remove")
        lines.append(f"Worktree {path} removed; you may need to cd {default_path}")
    else:
        lines.append("Worktree none for the branch")
    if not delete:
        return lines + [f"Branch   {branch} kept, local and remote"]
    def has_local() -> bool:
        return run("git", "show-ref", "--verify", "--quiet", f"refs/heads/{branch}", cwd=default_path,
                   check=False).returncode == 0
    if path is None and has_local():
        run("git", "branch", "-d", branch, cwd=default_path, check=False)
    local_kept = has_local()
    # One push that deletes the remote branch only while it is still at --head (the lease); a push
    # landing on it in the meantime keeps it. The lease guards this deletion alone; nothing is forced.
    ref = f"refs/heads/{branch}"
    pushed = run("git", "push", f"--force-with-lease={ref}:{head}", repo.remote, f":{ref}",
                 cwd=default_path, check=False)
    remote = remote_sha(repo.remote, branch, default_path)
    if remote == head:
        raise Stop(f"deleting {repo.remote}/{branch} at --head failed:\n{(pushed.stderr or pushed.stdout).strip()}")
    lines.append(f"Branch   local {'kept (not merged)' if local_kept else 'deleted'}; remote "
                 f"{'deleted or absent' if remote is None else 'kept (moved past --head)'}")
    return lines


def finish(repo: Repo, args: argparse.Namespace) -> list[str]:
    settings = gh_json("repo", "view", repo.slug, "--json",
                       "defaultBranchRef,deleteBranchOnMerge,mergeCommitAllowed,squashMergeAllowed,rebaseMergeAllowed")
    default = settings["defaultBranchRef"]["name"]
    pr = view_pr(repo, args.pr)
    branch = pr["headRefName"]
    if pr["baseRefName"] != default:
        raise Stop(f"PR #{args.pr} targets {pr['baseRefName']}, not the default branch {default}; ask the user")
    if len(args.head) >= 7 and pr["headRefOid"].startswith(args.head.lower()):
        args.head = pr["headRefOid"]
    if pr["headRefOid"] != args.head:
        raise Stop(f"PR head is {pr['headRefOid'][:12]}, not the reviewed --head {args.head[:12]}; verify again")
    if pr["state"] == "CLOSED":
        raise Stop(f"PR #{args.pr} is closed without merge")
    if args.config_from_head:
        if pr["state"] == "MERGED":
            repo.source += " (--config-from-head unused: the PR is merged, the default branch holds its config)"
        else:
            repo = head_config(repo, pr, args.head, args.repo)
        announce(repo, args.command)
    trees = worktrees()
    default_path = trees.get(default)
    if not default_path:
        raise Stop(f"no worktree has {default} checked out")
    require_clean(default_path, "default")
    feature_path = trees.get(branch)
    if feature_path:
        require_clean(feature_path, "feature")
    local = run("git", "rev-parse", "--verify", "--quiet", f"refs/heads/{branch}", check=False).stdout.strip()
    if local and local != args.head and pr["state"] != "MERGED":
        raise Stop(f"local {branch} is at {local[:12]}, not --head; unpushed or diverged work")
    lines = [f"PR       {pr['url']}"]
    if pr["state"] == "MERGED":
        merged = f"{pr['mergeCommit']['oid']} (already merged)"
        lines.append("Checks   not re-read (already merged)")
    else:
        if settings["deleteBranchOnMerge"] and not args.delete_branches:
            raise Stop(f"{repo.slug} deletes head branches on merge and --delete-branches was not given; "
                       "ask the user (this script never changes repository settings)")
        if pr["reviewDecision"] in ("CHANGES_REQUESTED", "REVIEW_REQUIRED"):
            raise Stop(f"review decision is {pr['reviewDecision']}")
        if pr["mergeable"] == "CONFLICTING":
            raise Stop("the PR conflicts with its base")
        # [tests] of the policy in force (--config-from-head: the head's); an already merged PR resumes without it
        tests = check_test_authoring(repo, pr)
        if tests:
            lines.append(tests)
        if pr["isDraft"]:
            run("gh", "pr", "ready", str(args.pr), "-R", repo.slug)
            lines.append("Ready    marked ready for review")
        lines.append(f"Checks   {checks_verdict(repo, args.pr, args.allow_no_checks)}")
        merged = merge(repo, pr, settings, args.head)
    lines.append(f"Merged   {merged}")
    lines += close_issues(repo, pr, merged)
    local_default = fast_forward(repo, default, default_path, merged.split()[0])
    lines.append(f"Default  {default} == {repo.remote}/{default} == {local_default[:12]} in {default_path}")
    with ThreadPoolExecutor(max_workers=1) as pool:
        here = pool.submit(post_merge_here, repo, default_path, local_default) if repo.post_merge else None
        lines += fast_forward_machines(repo, default_path, local_default)
        if here:
            lines.append(here.result())
    lines += remove_worktree(repo, branch, args.head, feature_path, default_path, args.delete_branches)
    return lines
