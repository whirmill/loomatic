"""Pull request state: checks, ready, merge."""
from __future__ import annotations

import argparse
import json
import re
import subprocess
from typing import Any

from .core import CONFIG, METHODS, Repo, Stop, gh_json, graphql, poll, run
from .issues import closing_numbers, view_issue
from .project import linked_project, set_status

QUEUE_QUERY = """query($owner:String!,$name:String!,$number:Int!){repository(owner:$owner,name:$name){
pullRequest(number:$number){mergeQueueEntry{state position}}}}"""


def checks_verdict(repo: Repo, number: int, allow_none: bool, develop: bool = False) -> str:
    """The checks on a PR's head, or Stop. A PR into the develop branch needs none (no CI runs there) and ignores
    required_checks (the promotion PR's), but any check that is pending, failed or canceled still stops."""
    result = run("gh", "pr", "checks", str(number), "-R", repo.slug, "--json", "name,state,bucket", check=False)
    none = "no checks reported" in result.stderr + result.stdout
    if none and develop:
        return "none reported (none required into the develop branch)"
    if none and not repo.required_checks:
        if not allow_none:
            raise Stop("the PR has no checks at all; the user decides (rerun with --allow-no-checks once accepted)")
        return "none reported (accepted with --allow-no-checks)"
    try:
        checks = [] if none else json.loads(result.stdout)
    except json.JSONDecodeError as error:
        raise Stop(f"cannot read checks: {(result.stderr or result.stdout).strip()}") from error
    if develop:
        failing = [f"{c['name']}: {c['bucket']}" for c in checks if c["bucket"] not in ("pass", "skipping")]
        if failing:
            raise Stop("checks pending, failed or canceled (into the develop branch none is required, but none "
                       "may fail):\n  " + "\n  ".join(failing))
        skipped = sum(c["bucket"] == "skipping" for c in checks)
        return f"none required into the develop branch; {len(checks) - skipped} passed, {skipped} skipped"
    if not repo.required_checks:
        blocking = [f"{c['name']}: {c['bucket']}" for c in checks if c["bucket"] != "pass"]
        if blocking:
            raise Stop("checks are not all passing (pending, failed, canceled and skipped block):\n  "
                       + "\n  ".join(blocking))
        return f"{len(checks)} passed"
    # Path-filtered CI skips jobs on purpose and lets the required checks decide.
    required = set(repo.required_checks)
    names = {c["name"] for c in checks}
    not_green = [f"{n}: missing" for n in repo.required_checks if n not in names]
    not_green += [f"{c['name']}: {c['bucket']}" for c in checks if c["name"] in required and c["bucket"] != "pass"]
    others = [c for c in checks if c["name"] not in required]
    failing = [f"{c['name']}: {c['bucket']}" for c in others if c["bucket"] not in ("pass", "skipping")]
    problems = []
    if not_green:
        problems.append(f"required checks (required_checks in {CONFIG}) missing or not passing:\n  "
                        + "\n  ".join(not_green))
    if failing:
        problems.append("non-required checks pending, failed or canceled (only skipped ones may be left):\n  "
                        + "\n  ".join(failing))
    if problems:
        raise Stop("\n".join(problems))
    skipped = sum(c["bucket"] == "skipping" for c in others)
    return (f"required {', '.join(repo.required_checks)} passed; other checks: {len(others) - skipped} passed, "
            f"{skipped} skipped")


def queued(repo: Repo, number: int) -> bool:
    owner, name = repo.slug.split("/", 1)
    data = graphql(QUEUE_QUERY, owner=owner, name=name, number=number)
    return bool(data["repository"]["pullRequest"]["mergeQueueEntry"])


def author_args(repo: Repo) -> list[str]:
    """`--author-email` for the merge commit when the policy says merge_author = "git": this checkout's
    user.email (e.g. a per-repository identity from an includeIf), so GitHub does not stamp the account's
    primary email. A merge or squash commit only; the account's profile name stays the author name."""
    if repo.merge_author != "git":
        return []
    email = subprocess.run(["git", "-C", str(repo.top), "config", "user.email"], capture_output=True, text=True,
                           check=False).stdout.strip()
    if not email:
        raise Stop(f"{CONFIG}: merge_author = \"git\" but this checkout has no user.email")
    return ["--author-email", email]


def merge(repo: Repo, pr: dict[str, Any], settings: dict[str, Any], head: str, queue: bool = True) -> str:
    """Merge at head; through the merge queue only when the policy has one and the PR targets the default
    branch (queue)."""
    if repo.merge_queue and queue:
        # The queue picks the strategy and merges after its own checks.
        if not queued(repo, pr["number"]):
            run("gh", "pr", "merge", str(pr["number"]), "-R", repo.slug, "--match-head-commit", head)
        after = poll(lambda: view_pr(repo, pr["number"]), lambda p: p["state"] == "MERGED")
        if after["state"] == "MERGED":
            return f"{after['mergeCommit']['oid']} (merge queue)"
        where = "is in the merge queue" if queued(repo, pr["number"]) else f"reads back {after['state']}, not queued"
        raise Stop(f"queued: PR #{pr['number']} {where}; nothing after the merge was done. Rerun "
                   f"`forge-task finish {pr['number']} --head {head}` once the queue has merged it")
    allowed = [m for m in METHODS if settings[f"{m}CommitAllowed" if m == "merge" else f"{m}MergeAllowed"]]
    method = repo.merge_method or (allowed[0] if allowed else None)
    if method not in allowed:
        raise Stop(f"merge method {method!r} is not allowed by {repo.slug} (allowed: {', '.join(allowed) or 'none'})")
    run("gh", "pr", "merge", str(pr["number"]), "-R", repo.slug, f"--{method}", "--match-head-commit", head,
        *author_args(repo))
    after = poll(lambda: view_pr(repo, pr["number"]), lambda p: p["state"] == "MERGED")
    if after["state"] != "MERGED":
        raise Stop(f"PR #{pr['number']} reads back {after['state']}, not MERGED (merge queue or auto-merge?); "
                   "nothing after the merge was done")
    return f"{after['mergeCommit']['oid']} ({method})"


def view_pr(repo: Repo, number: int) -> dict[str, Any]:
    return gh_json("pr", "view", str(number), "-R", repo.slug, "--json",
                   "number,url,state,isDraft,headRefOid,headRefName,baseRefName,mergeCommit,"
                   "closingIssuesReferences,reviewDecision,mergeable,body")


def ready(repo: Repo, args: argparse.Namespace) -> list[str]:
    pr = view_pr(repo, args.pr)
    if pr["state"] != "OPEN":
        raise Stop(f"PR #{args.pr} is {pr['state'].lower()}")
    lines = [f"PR       {pr['url']}"]
    if pr["isDraft"]:
        run("gh", "pr", "ready", str(args.pr), "-R", repo.slug)
        lines.append("Ready    marked ready for review")
    else:
        lines.append("Ready    already ready for review")
    numbers = list(dict.fromkeys(closing_numbers(repo, pr) + [int(n) for n in re.findall(r"\bRefs\s+#(\d+)", pr.get("body") or "")]))
    status = repo.status.get("ready")
    project = linked_project(repo) if status else None
    for number in numbers:
        issue = view_issue(repo, number)
        moved = set_status(project, issue["id"], status) if project else ("no `ready` status configured" if not status else "no linked Project")
        run("gh", "issue", "comment", str(number), "-R", repo.slug, "--body", f"Ready for review: {pr['url']}")
        lines.append(f"Issue    #{number} commented; {moved}")
    if not numbers:
        lines.append("Issue    the PR closes or refers to no issue")
    return lines
