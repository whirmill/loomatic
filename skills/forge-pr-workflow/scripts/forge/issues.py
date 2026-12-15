"""Issues and the draft PR that links them."""
from __future__ import annotations

import argparse
import os
import re
import tempfile
from typing import Any

from .core import CONFIG, Repo, Stop, gh_json, git, poll, run
from .project import add_item, item_status, linked_project, set_status, status_option


# find_or_create reads at most this many open issues to reuse one by exact title.
OPEN_ISSUES_LIMIT = int(os.environ.get("FORGE_TASK_OPEN_ISSUES_LIMIT") or 1000)


def view_issue(repo: Repo, number: int) -> dict[str, Any]:
    return gh_json("issue", "view", str(number), "-R", repo.slug, "--json", "id,number,title,url,state,body,milestone")


def find_or_create(repo: Repo, args: argparse.Namespace, *create: str) -> tuple[dict[str, Any], str]:
    """Issue N, or the open issue with exactly this title, or a new one; a reused body is left as it is."""
    if args.issue:
        issue = view_issue(repo, args.issue)
        if issue["state"] != "OPEN":
            raise Stop(f"issue #{args.issue} is {issue['state'].lower()}; reopen it deliberately or create a new one")
        return issue, "reused"
    if not (args.title and args.body_file):
        raise Stop("a new issue needs --title and --body-file")
    # Every open issue, compared exactly: a search query would read the title as search syntax
    # (a Conventional Commit scope, quotes, qualifiers) and miss the issue.
    found = gh_json("issue", "list", "-R", repo.slug, "--state", "open", "--json", "number,title",
                    "--limit", str(OPEN_ISSUES_LIMIT))
    match = next((i for i in found if i["title"] == args.title), None)
    if not match and len(found) >= OPEN_ISSUES_LIMIT:
        raise Stop(f"{repo.slug} has at least {OPEN_ISSUES_LIMIT} open issues, so an open issue with this title "
                   "cannot be ruled out; pass --issue N, or close stale issues")
    if match:
        return view_issue(repo, match["number"]), "reused (same title)"
    url = run("gh", "issue", "create", "-R", repo.slug, "--title", args.title,
              "--body-file", str(args.body_file), *create).stdout.strip().splitlines()[-1]
    return view_issue(repo, int(url.rstrip("/").rsplit("/", 1)[-1])), "created"


def start(repo: Repo, args: argparse.Namespace) -> list[str]:
    issue, how = find_or_create(repo, args)
    project = linked_project(repo)
    status = set_status(project, issue["id"], repo.status["start"]) if project else "no linked Project"
    return [f"Issue    #{issue['number']} {how}: {issue['url']}", f"Project  {status}"]


def open_milestone(repo: Repo, title: str) -> str:
    titles = run("gh", "api", "--paginate", f"repos/{repo.slug}/milestones?state=open&per_page=100",
                 "--jq", ".[].title").stdout.splitlines()
    if title not in titles:
        raise Stop(f"{repo.slug} has no open milestone {title!r} (open: {', '.join(titles) or 'none'}); "
                   "milestones are never created here")
    return title


def track(repo: Repo, args: argparse.Namespace) -> list[str]:
    # Everything that can stop is checked before an issue is created.
    milestone = open_milestone(repo, args.milestone) if args.milestone else None
    planned = repo.status.get("planned")
    project = linked_project(repo)
    if project and planned:
        status_option(project, planned)
    issue, how = find_or_create(repo, args, *(("--milestone", milestone) if milestone else ()))
    number = issue["number"]
    lines = [f"Issue    #{number} {how}: {issue['url']}"]
    if milestone:
        current = (issue.get("milestone") or {}).get("title")
        if how == "created" or current == milestone:
            lines.append(f"Issue    #{number} in milestone {milestone}")
        else:
            run("gh", "issue", "edit", str(number), "-R", repo.slug, "--milestone", milestone)
            lines.append(f"Issue    #{number} moved to milestone {milestone} (was {current or 'none'})")
    if not project:
        return lines + ["Project  no linked Project"]
    in_project, current = item_status(repo, project, number)
    if current:
        same = planned is not None and current.casefold() == planned.casefold()
        lines.append(f"Project  {project['title']}: already {current}"
                     + ("" if same else "; track never moves an issue that has a Status (use status)"))
    elif planned:
        lines.append(f"Project  {set_status(project, issue['id'], planned)}")
    else:
        if not in_project:
            add_item(project, issue["id"])
        lines.append(f"Project  {project['title']}: {'added' if not in_project else 'already in it'} without a "
                     f"Status (no `planned` status in {CONFIG})")
    return lines


def move_status(repo: Repo, args: argparse.Namespace) -> list[str]:
    if args.step.casefold() == "done":
        raise Stop("`done` belongs to the release; forge-task never sets it")
    if args.step not in repo.status:
        raise Stop(f"no `{args.step}` step in [status] of {CONFIG} (configured: {', '.join(repo.status)})")
    project = linked_project(repo)
    if not project:
        raise Stop(f"{repo.slug} links no Project, so there is no status to move "
                   "(owner and org Projects are never searched)")
    option = status_option(project, repo.status[args.step])
    issue = view_issue(repo, args.issue)
    in_project, current = item_status(repo, project, args.issue)
    lines = [f"Issue    #{issue['number']}: {issue['url']}"]
    if current and current.casefold() == option["name"].casefold():
        return lines + [f"Project  {project['title']}: already {current}; nothing done"
                        + (" (no comment)" if args.comment else "")]
    was = current or ("no Status" if in_project else "not in the Project")
    lines.append(f"Project  {set_status(project, issue['id'], option['name'])} (was {was})")
    if args.comment:
        run("gh", "issue", "comment", str(args.issue), "-R", repo.slug, "--body",
            f"Status {option['name']}: {args.comment}")
        lines.append(f"Issue    #{args.issue} commented")
    return lines


def open_pr(repo: Repo, args: argparse.Namespace) -> list[str]:
    branch = git("rev-parse", "--abbrev-ref", "HEAD")
    default = gh_json("repo", "view", repo.slug, "--json", "defaultBranchRef")["defaultBranchRef"]["name"]
    # The configured develop branch when the repository has one (a promotion PR into main is opened by hand).
    base = args.base or repo.develop or default
    if branch in ("HEAD", default, repo.develop, base):
        raise Stop(f"run open from the task branch, not {branch}")
    issue = view_issue(repo, args.issue)
    head = git("rev-parse", "HEAD")
    remote_head = run("git", "ls-remote", repo.remote, f"refs/heads/{branch}").stdout.split()
    if not remote_head or remote_head[0] != head:
        raise Stop(f"{repo.remote}/{branch} is not at HEAD {head[:12]}; push the branch first (git-publish-workflow)")
    existing = gh_json("pr", "list", "-R", repo.slug, "--head", branch, "--base", base, "--state", "open",
                       "--json", "number,url,isDraft")
    if existing:
        pr = existing[0]
        return [f"PR       #{pr['number']} reused ({'draft' if pr['isDraft'] else 'ready'}): {pr['url']}",
                f"Issue    #{args.issue} not commented again"]
    link = f"{'Closes' if args.closes else 'Refs'} #{args.issue}"
    body = args.body_file.read_text()
    if not re.search(rf"^{link}\b", body, re.MULTILINE):
        body = body.rstrip("\n") + f"\n\n{link}\n"
    with tempfile.NamedTemporaryFile("w", suffix=".md", delete=False) as handle:
        handle.write(body)
    try:
        url = run("gh", "pr", "create", "-R", repo.slug, "--draft", "--title", args.title, "--body-file", handle.name,
                  "--head", branch, "--base", base).stdout.strip().splitlines()[-1]
    finally:
        os.unlink(handle.name)
    run("gh", "issue", "comment", str(args.issue), "-R", repo.slug, "--body", f"Draft PR: {url}")
    return [f"PR       draft created into {base} with `{link}`: {url}", f"Issue    #{issue['number']} commented with the PR link"]


def closing_numbers(repo: Repo, pr: dict[str, Any]) -> list[int]:
    return [i["number"] for i in pr["closingIssuesReferences"]
            if f"{i['repository']['owner']['login']}/{i['repository']['name']}".lower() == repo.slug.lower()]


def close_issues(repo: Repo, pr: dict[str, Any], merged: str) -> list[str]:
    numbers = closing_numbers(repo, pr)
    if not numbers:
        return ["Issue    no closing issue on the PR"]
    project = linked_project(repo)
    lines = []
    for number in numbers:
        issue = poll(lambda: view_issue(repo, number), lambda i: i["state"] == "CLOSED")
        how = "closed by the merge"
        if issue["state"] != "CLOSED":
            boxes = re.findall(r"^\s*[-*] \[( |x|X)\]", issue["body"], re.MULTILINE)
            if not boxes or " " in boxes:
                raise Stop(f"issue #{number} is still open and {'has no checkboxes' if not boxes else 'has unchecked boxes'}; "
                           "verify its acceptance criteria and close it by hand, then rerun finish to continue")
            run("gh", "issue", "close", str(number), "-R", repo.slug, "--reason", "completed",
                "--comment", f"Completed by {pr['url']} (merge {merged.split()[0]}).")
            if view_issue(repo, number)["state"] != "CLOSED":
                raise Stop(f"issue #{number} does not read back closed")
            how = "closed (all boxes checked)"
        status = set_status(project, issue["id"], repo.status["merged"]) if project else "no linked Project"
        lines.append(f"Issue    #{number} {how}; {status}")
    return lines
