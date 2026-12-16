"""finish: after the merge, here."""
from __future__ import annotations

import argparse
import json
import os
import shutil
import subprocess
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

from .core import Repo, Stop, gh_json, git, remote_sha, require_clean, run, worktrees
from .issues import close_issues
from .jobs import expected_jobs_verdict
from .machines import post_merge_here, skip_reason, sync_machines
from .packages import Synced, package_notice
from .policy import announce, head_config
from .pulls import checks_verdict, merge, view_pr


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


# mux-job's backends and its finished states (tools/mux/lib/mux_job/core.py FINAL): forge never imports mux.
JOB_BACKENDS = ("rex", "herdr")
JOB_FINAL = ("done", "failed", "stopped", "gone")
JOB_STATUS_S = 60.0
MISSING = 127  # the mux launcher's exit when a backend's tool is not installed (no job of it can run here)


def job_holding(path: Path) -> str | None:
    """A running mux-job, of any owner, whose resolved cwd is path or lies inside it: its description, else None.
    Asks `mux-job status --json` on each backend when mux-job is installed (nothing to ask otherwise); Stop when one
    cannot answer, since a worktree in use must not be removed."""
    tool = shutil.which("mux-job")
    if not tool:
        return None
    tree = Path(os.path.realpath(path))
    for backend in JOB_BACKENDS:
        try:
            done = subprocess.run([tool, "status", "--json"], capture_output=True, text=True, timeout=JOB_STATUS_S,
                                  stdin=subprocess.DEVNULL, env={**os.environ, "MUX_BACKEND": backend}, check=False)
        except (OSError, subprocess.SubprocessError) as error:
            raise Stop(f"cannot tell whether a mux-job uses {path} (mux-job status, {backend}: {error}); "
                       "the worktree was kept: rerun finish once mux-job status answers") from None
        if done.returncode == MISSING:
            continue
        try:
            rows = json.loads(done.stdout).get("jobs") if done.returncode == 0 else None
        except (ValueError, AttributeError):
            rows = None
        if not isinstance(rows, list) or not all(isinstance(row, dict) for row in rows):  # garbage: no answer
            detail = " ".join((done.stderr or done.stdout).split())[-200:] or f"exit {done.returncode}"
            raise Stop(f"cannot tell whether a mux-job uses {path} (mux-job status, {backend}: {detail}); "
                       "the worktree was kept: rerun finish once mux-job status answers")
        for row in rows:
            cwd = row.get("cwd")
            if row.get("state") in JOB_FINAL or not isinstance(cwd, str) or not cwd:
                continue
            if Path(os.path.realpath(cwd)).is_relative_to(tree):
                return (f"mux-job {row.get('name')} ({backend}, {row.get('state')} in {cwd}; stop it with "
                        f"MUX_BACKEND={backend} mux-job stop {row.get('name')}, or wait for it)")
    return None


def remove_worktree(repo: Repo, branch: str, head: str, path: Path | None, default_path: Path,
                    delete: bool) -> list[str]:
    lines = []
    if path:
        require_clean(path, "feature")
        if holder := job_holding(path):
            raise Stop(f"the worktree {path} is in use by {holder}; it was kept: rerun finish once the job ended")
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


def after_develop_merge(repo: Repo, develop: str, default: str, path: Path | None, default_path: Path,
                        merged_sha: str) -> list[str]:
    """After a merge into the develop branch: no issue is closed, no machine fast-forwarded and no post_merge
    run (main has not changed); only this machine's develop is brought to the merge."""
    if path:
        local = fast_forward(repo, develop, path, merged_sha)
        where = f"{develop} == {repo.remote}/{develop} == {local[:12]} in {path}"
    else:
        git("fetch", repo.remote, f"+refs/heads/{develop}:refs/remotes/{repo.remote}/{develop}", cwd=default_path)
        where = f"{repo.remote}/{develop} fetched at {git('rev-parse', f'{repo.remote}/{develop}', cwd=default_path)[:12]}"
    return [f"Develop  {where}",
            f"Issue    none closed, no machine fast-forwarded and no post_merge run: {default} has not changed",
            f"Promote  the change reaches {default} with the stage's promotion PR ({develop} -> {default})"]


def finish(repo: Repo, args: argparse.Namespace) -> list[str]:
    settings = gh_json("repo", "view", repo.slug, "--json",
                       "defaultBranchRef,deleteBranchOnMerge,mergeCommitAllowed,squashMergeAllowed,rebaseMergeAllowed")
    default = settings["defaultBranchRef"]["name"]
    pr = view_pr(repo, args.pr)
    branch = pr["headRefName"]
    if len(args.head) >= 7 and pr["headRefOid"].startswith(args.head.lower()):
        args.head = pr["headRefOid"]
    if pr["headRefOid"] != args.head:
        raise Stop(f"PR head is {pr['headRefOid'][:12]}, not the reviewed --head {args.head[:12]}; verify again")
    if pr["state"] == "CLOSED":
        raise Stop(f"PR #{args.pr} is closed without merge")
    if args.config_from_head:
        # A PR merged into the default branch put its config there; one merged into develop did not, so its
        # head is read again on a resume.
        if pr["state"] == "MERGED" and pr["baseRefName"] == default:
            repo.source += " (--config-from-head unused: the PR is merged, the default branch holds its config)"
        else:
            repo = head_config(repo, pr, args.head, args.repo)
        announce(repo, args.command)
    # A PR into the configured develop branch merges there only: main gets it with the stage's promotion PR.
    develop = repo.develop if repo.develop and pr["baseRefName"] == repo.develop else None
    if pr["baseRefName"] != default and not develop:
        also = f" or the develop branch {repo.develop}" if repo.develop else ""
        raise Stop(f"PR #{args.pr} targets {pr['baseRefName']}, not the default branch {default}{also}; ask the user")
    # The promotion PR (develop -> default branch): the long-lived develop branch and its worktree outlive it.
    promotion = bool(repo.develop) and branch == repo.develop and not develop
    if promotion and args.delete_branches:
        raise Stop(f"PR #{args.pr} is the promotion PR of the long-lived {branch} branch, which is never deleted; "
                   "rerun without --delete-branches")
    trees = worktrees()
    default_path = trees.get(default)
    if not default_path:
        raise Stop(f"no worktree has {default} checked out")
    require_clean(default_path, "default")
    develop_path = trees.get(develop) if develop else None
    if develop_path:
        require_clean(develop_path, "develop")
    feature_path = trees.get(branch)
    if feature_path:
        require_clean(feature_path, "develop" if promotion else "feature")
    local = run("git", "rev-parse", "--verify", "--quiet", f"refs/heads/{branch}", check=False).stdout.strip()
    if local and local != args.head and pr["state"] != "MERGED":
        raise Stop(f"local {branch} is at {local[:12]}, not --head; unpushed or diverged work")
    lines = [f"PR       {pr['url']}"]
    if pr["state"] == "MERGED":
        merged = f"{pr['mergeCommit']['oid']} (already merged)"
        lines.append("Checks   not re-read (already merged)")
    else:
        if settings["deleteBranchOnMerge"] and promotion:
            raise Stop(f"{repo.slug} deletes head branches on merge, so merging this promotion PR would delete the "
                       f"long-lived {branch} branch; ask the user to turn that setting off "
                       "(this script never changes repository settings)")
        if settings["deleteBranchOnMerge"] and not args.delete_branches:
            raise Stop(f"{repo.slug} deletes head branches on merge and --delete-branches was not given; "
                       "ask the user (this script never changes repository settings)")
        if pr["reviewDecision"] in ("CHANGES_REQUESTED", "REVIEW_REQUIRED"):
            raise Stop(f"review decision is {pr['reviewDecision']}")
        if pr["mergeable"] == "CONFLICTING":
            raise Stop("the PR conflicts with its base")
        if pr["isDraft"]:
            run("gh", "pr", "ready", str(args.pr), "-R", repo.slug)
            lines.append("Ready    marked ready for review")
        lines.append(f"Checks   {checks_verdict(repo, args.pr, args.allow_no_checks, develop=bool(develop))}")
        if repo.expected_jobs and not develop:
            # Opt-in: the path-filtered jobs the PR's changes call for passed on the head (none run into develop).
            lines += expected_jobs_verdict(repo, pr, args.head)
        merged = merge(repo, pr, settings, args.head, queue=not develop)
    lines.append(f"Merged   {merged}")
    if develop:
        return lines + after_develop_merge(repo, develop, default, develop_path, default_path, merged.split()[0]) + \
            remove_worktree(repo, branch, args.head, feature_path, default_path, args.delete_branches)
    lines += close_issues(repo, pr, merged)
    local_default = fast_forward(repo, default, default_path, merged.split()[0])
    lines.append(f"Default  {default} == {repo.remote}/{default} == {local_default[:12]} in {default_path}")
    with ThreadPoolExecutor(max_workers=1) as pool:
        here = pool.submit(post_merge_here, repo, default_path, local_default) if repo.post_merge else None
        machine_lines, synced = sync_machines(repo, default_path, local_default)
        lines += machine_lines
        if here:
            here_line = here.result()
            lines.append(here_line)
            ran = here_line.removeprefix("PostMerge here: ")
            synced.insert(0, Synced("here", (), skip_reason(ran)) if ran.startswith("skipped (")
                          else Synced("here", (str(default_path),)))
    # Opt-in, after the post-merge loop: the explicit install command when the merge touched a package list.
    lines += package_notice(repo.packages, default_path, merged.split()[0], synced)
    if promotion:
        # Reported as observed, not assumed: a promotion merged elsewhere (a resume) may have lost the remote branch
        # to GitHub's head-branch deletion.
        remote_tip = run("git", "ls-remote", repo.remote, f"refs/heads/{branch}", cwd=default_path,
                         check=False).stdout.split()
        has_local = run("git", "rev-parse", "--verify", "--quiet", f"refs/heads/{branch}", cwd=default_path,
                        check=False).stdout.strip()
        where = ", ".join(name for name, there in (("local", has_local), ("remote", remote_tip)) if there)
        branch_line = f"Branch   {branch} kept, {where.replace(', ', ' and ')}" if where else ""
        if not remote_tip:
            branch_line = (f"Branch   {branch} MISSING on {repo.remote}"
                           f"{' (kept locally)' if has_local else ''}: restore it with `git push {repo.remote} "
                           f"{args.head}:refs/heads/{branch}` and check that the repository does not delete head "
                           "branches on merge")
        return lines + [f"Worktree {feature_path or 'none'} kept: {branch} is the long-lived develop branch",
                        branch_line]
    lines += remove_worktree(repo, branch, args.head, feature_path, default_path, args.delete_branches)
    return lines
