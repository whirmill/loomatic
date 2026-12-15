"""finish's opt-in expected-jobs check: the path-filtered jobs a PR's changes call for passed on its head.

GitHub's merge button does not wait for a path-filtered check that failed or never ran, and a required check skipped
by its paths stays pending, so a repository that filters its workflows by path lists them in [[expected_jobs]]:
finish computes the changed paths itself, matches them against each entry's `paths` and reads the head's runs."""
from __future__ import annotations

import json
import re
from typing import Any

from .core import CONFIG, ExpectedJobs, Repo, Stop, run

ENTRY_KEYS = {"workflow", "jobs", "paths"}
# A character class lists letters and digits, or ranges within a-z, A-Z or 0-9 (GitHub's filter pattern syntax).
CLASS = re.compile(r"(?:[a-z]-[a-z]|[A-Z]-[A-Z]|[0-9]-[0-9]|[A-Za-z0-9])+")


def compile_pattern(pattern: str) -> re.Pattern[str]:
    """One GitHub `paths` pattern (without its leading `!`) as a regular expression over a whole path.

    `*` matches within one path segment, `**` across segments (`**/` also matches no directory), `?` and `+` make the
    preceding character (or class) optional or repeated, `[...]` is a class, `\\` escapes. Forms GitHub does not
    document (a quantifier after a wildcard or at the start, braces, `***`, an open class) raise ValueError, so a
    policy never silently matches differently from GitHub."""
    out: list[str] = []
    quantifiable = False
    index = 0
    while index < len(pattern):
        char = pattern[index]
        if char == "*":
            stars = len(pattern) - index - len(pattern[index:].lstrip("*"))
            if stars > 2:
                raise ValueError("more than two consecutive `*`")
            if stars == 2:
                at_segment = index == 0 or pattern[index - 1] == "/"
                if at_segment and pattern[index + 2:index + 3] == "/":
                    out.append("(?:.*/)?")
                    index += 3
                else:
                    out.append(".*")
                    index += 2
            else:
                out.append("[^/]*")
                index += 1
            quantifiable = False
            continue
        if char in "?+":
            if not quantifiable:
                raise ValueError(f"`{char}` must follow a character or a class")
            out.append(char)
            quantifiable = False
        elif char == "[":
            end = pattern.find("]", index + 1)
            body = pattern[index + 1:end] if end > 0 else ""
            if not CLASS.fullmatch(body):
                raise ValueError("a class lists letters, digits and ranges within a-z, A-Z or 0-9, and closes with ]")
            out.append(f"[{body}]")
            index = end
            quantifiable = True
        elif char == "\\":
            if index + 1 == len(pattern):
                raise ValueError("a trailing `\\`")
            index += 1
            out.append(re.escape(pattern[index]))
            quantifiable = True
        elif char in "{}":
            raise ValueError("braces are not GitHub filter syntax")
        else:
            out.append(re.escape(char))
            quantifiable = True
        index += 1
    return re.compile("".join(out))


def matcher(patterns: tuple[str, ...]) -> list[tuple[bool, re.Pattern[str]]]:
    """(negated, regex) per pattern, in order."""
    return [(p.startswith("!"), compile_pattern(p[1:] if p.startswith("!") else p)) for p in patterns]


def matches(compiled: list[tuple[bool, re.Pattern[str]]], path: str) -> bool:
    """GitHub's ordered rule: the last pattern that matches decides; a negated one excludes the path."""
    included = False
    for negated, regex in compiled:
        if regex.fullmatch(path):
            included = not negated
    return included


def parse_expected_jobs(data: dict[str, Any]) -> list[ExpectedJobs]:
    """The [[expected_jobs]] entries of a policy; none when the key is absent."""
    if "expected_jobs" not in data:
        return []
    entries = data["expected_jobs"]
    where = f"{CONFIG}: [[expected_jobs]]"
    if not (isinstance(entries, list) and entries):
        raise Stop(f"{where} must be one or more tables with workflow, jobs and paths")
    parsed: list[ExpectedJobs] = []
    for number, entry in enumerate(entries, 1):
        if not isinstance(entry, dict) or set(entry) != ENTRY_KEYS:
            keys = ", ".join(sorted(entry)) if isinstance(entry, dict) else type(entry).__name__
            raise Stop(f"{where} entry {number} needs exactly workflow, jobs and paths (got {keys})")
        workflow, jobs, paths = entry["workflow"], entry["jobs"], entry["paths"]
        if not (isinstance(workflow, str) and workflow.startswith(".github/workflows/")):
            raise Stop(f"{where} entry {number}: workflow must be a file under .github/workflows/ (got {workflow!r})")
        for key, value in (("jobs", jobs), ("paths", paths)):
            if not (isinstance(value, list) and value and all(isinstance(v, str) and v for v in value)
                    and len(set(value)) == len(value)):
                raise Stop(f"{where} {workflow}: {key} must be a non-empty list of distinct names")
        if all(p.startswith("!") for p in paths):
            raise Stop(f"{where} {workflow}: paths needs a pattern without ! (a negation only excludes)")
        for pattern in paths:
            try:
                compile_pattern(pattern.removeprefix("!"))
            except ValueError as error:
                raise Stop(f"{where} {workflow}: unsupported path pattern {pattern!r}: {error}") from error
        if any(e.workflow == workflow for e in parsed):
            raise Stop(f"{where}: {workflow} is listed twice")
        parsed.append(ExpectedJobs(workflow, tuple(jobs), tuple(paths)))
    return parsed


def undeterminable(why: str) -> Stop:
    return Stop(f"expected jobs (expected_jobs in {CONFIG}): the affected set is undeterminable: {why}; "
                "nothing was merged")


def changed_paths(repo: Repo, pr: dict[str, Any], head: str) -> tuple[str, list[str]]:
    """(merge base, paths changed between it and head), after checking that head contains the current base tip."""
    base = pr["baseRefName"]
    ref = f"refs/remotes/{repo.remote}/{base}"
    fetched = run("git", "fetch", "--quiet", repo.remote, f"+refs/heads/{base}:{ref}", check=False)
    if fetched.returncode != 0:
        raise undeterminable(f"cannot fetch {repo.remote}/{base}: {fetched.stderr.strip()}")
    def have() -> bool:
        return run("git", "cat-file", "-e", f"{head}^{{commit}}", check=False).returncode == 0
    if not have():
        run("git", "fetch", "--quiet", repo.remote, f"refs/heads/{pr['headRefName']}", check=False)
    if not have():
        raise undeterminable(f"cannot read the head {head[:12]} from {repo.remote}")
    tip = run("git", "rev-parse", "--verify", "--quiet", f"{ref}^{{commit}}", check=False).stdout.strip()
    if not tip:
        raise undeterminable(f"cannot read {repo.remote}/{base}")
    contained = run("git", "merge-base", "--is-ancestor", tip, head, check=False).returncode
    if contained == 1:
        raise Stop(f"the head {head[:12]} does not contain the current {base} tip {tip[:12]}: its runs did not test "
                   f"what the merge would produce; update the branch, let its checks run and verify the new head")
    merge_base = run("git", "merge-base", tip, head, check=False)
    if contained != 0 or merge_base.returncode != 0:
        raise undeterminable(f"cannot relate the head {head[:12]} to {base} at {tip[:12]}")
    point = merge_base.stdout.strip()
    diff = run("git", "diff", "--name-only", "--no-renames", "-z", point, head, check=False)
    if diff.returncode != 0:
        raise undeterminable(f"git diff {point[:12]} {head[:12]} failed: {diff.stderr.strip()}")
    return point, [p for p in diff.stdout.split("\0") if p]


def listing(endpoint: str, key: str) -> list[dict[str, Any]]:
    """Every item of a paginated GitHub list (`gh api --paginate` prints one JSON page after another); a failed call
    or a listing whose items do not add up to its total_count (truncated, or moving under the read) stops."""
    result = run("gh", "api", "--paginate", endpoint, check=False)
    if result.returncode != 0:
        raise undeterminable(f"`gh api {endpoint}` failed: {(result.stderr or result.stdout).strip()}")
    decoder, text, position = json.JSONDecoder(), result.stdout, 0
    items: list[dict[str, Any]] = []
    totals: set[int] = set()
    try:
        while text[position:].strip():
            position += len(text[position:]) - len(text[position:].lstrip())
            page, position = decoder.raw_decode(text, position)
            if not (isinstance(page, dict) and isinstance(page.get(key), list)
                    and isinstance(page.get("total_count"), int)):
                raise ValueError(f"a page without {key} and total_count")
            items += page[key]
            totals.add(page["total_count"])
    except ValueError as error:
        raise undeterminable(f"cannot read `gh api {endpoint}`: {error}") from error
    if totals != {len(items)}:
        raise undeterminable(f"`gh api {endpoint}` listed {len(items)} of {', '.join(map(str, sorted(totals))) or 'no'}"
                             f" {key} (a truncated listing)")
    return items


def job_state(found: list[dict[str, Any]], head: str) -> str | None:
    """None when every job of that name passed on head, else the reason."""
    if not found:
        return "missing"
    for job in found:
        if job.get("head_sha", head) != head:
            return f"stale (job for {str(job.get('head_sha'))[:12]})"
        if job.get("status") != "completed":
            return f"pending ({job.get('status')})"
        if job.get("conclusion") == "skipped":
            return "skipped"
        if job.get("conclusion") != "success":
            return str(job.get("conclusion"))
    return None


def expected_jobs_verdict(repo: Repo, pr: dict[str, Any], head: str) -> list[str]:
    """The `Jobs` lines of a PR whose policy has [[expected_jobs]], or Stop."""
    point, changed = changed_paths(repo, pr, head)
    affected = [e for e in repo.expected_jobs if any(matches(matcher(e.paths), p) for p in changed)]
    lines = [f"Jobs     {len(changed)} changed paths from {point[:12]} to the head {head[:12]}; {len(affected)} of "
             f"{len(repo.expected_jobs)} expected workflows affected"]
    if not affected:
        return lines
    runs = listing(f"repos/{repo.slug}/actions/runs?head_sha={head}&event=pull_request&per_page=100", "workflow_runs")
    stale = [f"run {r.get('id')} of {r.get('path')}: head {str(r.get('head_sha'))[:12]}" for r in runs
             if r.get("head_sha") != head]
    if stale:
        raise Stop(f"the head's workflow runs include runs of another head (not {head[:12]}):\n  " + "\n  ".join(stale))
    problems: list[str] = []
    for entry in affected:
        mine = [r for r in runs if str(r.get("path", "")).split("@", 1)[0] == entry.workflow
                and r.get("event") == "pull_request"]
        if not mine:
            problems += [f"{entry.workflow} / {job}: missing (no run)" for job in entry.jobs]
            continue
        if not all(isinstance(r.get("id"), int) for r in mine):
            raise undeterminable(f"a run of {entry.workflow} has no id")
        latest = max(mine, key=lambda r: r["id"])  # the newest run; its listing and jobs are its latest attempt
        jobs = listing(f"repos/{repo.slug}/actions/runs/{latest['id']}/jobs?filter=latest&per_page=100", "jobs")
        failing = [f"{entry.workflow} / {job}: {state}" for job in entry.jobs
                   if (state := job_state([j for j in jobs if j.get("name") == job], head))]
        problems += failing
        if not failing:
            lines.append(f"Jobs     {entry.workflow} run {latest['id']} attempt {latest.get('run_attempt', 1)}: "
                         f"{', '.join(entry.jobs)} passed")
    if problems:
        raise Stop(f"expected jobs (expected_jobs in {CONFIG}) missing or not passing on the head {head[:12]}:\n  "
                   + "\n  ".join(problems))
    return lines
