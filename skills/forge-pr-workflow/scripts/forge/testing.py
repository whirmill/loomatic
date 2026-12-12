"""[tests]: a PR's "## Test authoring" record and what git can prove of it, checked at ready and before finish
merges. Only a repository whose policy has [tests] (policy = "required") is checked.

What is checked: the record's shape (a Mode with its author, vendor pair and kill-check, or one closed
Exemption with its proof fields); the PR's changed files against the record (a Mode: at least one file is a
test path; docs-only: every file is a doc path; test-only: every file is a test path; pure-refactor: no file is a
test path); and that no commit of the PR changes both test paths and other files (a merge commit: the files its
own resolution changes against git's automatic re-merge). The files come from the local git diff of
the PR head against its merge base with the PR's own base branch (never the API's capped file list). Who wrote
which commit is not provable here (one git identity for every lane): that stays the coordinator's diff check.
"""
from __future__ import annotations

import re
from dataclasses import dataclass
from typing import Any

from .core import CONFIG, Repo, Stop, git, run

POLICIES = ("required",)
MODES = ("independent", "post-impl")
MODE_FIELDS = ("author", "vendor", "kill-check")
# Each closed exemption and the proof fields its record needs (besides what the file list proves).
EXEMPTIONS: dict[str, tuple[str, ...]] = {
    "docs-only": (),
    "test-only": (),
    "pure-refactor": ("tests",),
    "config-or-pin": ("reason",),
    "emergency": ("reason", "follow-up"),
    "lone-root": ("kill-check", "review"),
}
VENDORS = ("anthropic", "google", "openai")
SAME_VENDOR = "same-vendor-approval"
KNOWN_FIELDS = frozenset(("mode", "exemption", SAME_VENDOR, "note", *MODE_FIELDS,
                          *(field for fields in EXEMPTIONS.values() for field in fields)))
HEADING = re.compile(r"^##[ \t]+test authoring[ \t]*$", re.I)
FIELD = re.compile(r"^[ \t]*(?:[-*][ \t]+)?([A-Za-z][A-Za-z-]*):[ \t]*(.*?)[ \t]*$")
PAIR = re.compile(rf"^({'|'.join(VENDORS)})[ \t]*->[ \t]*({'|'.join(VENDORS)})\b", re.I)
# A value still to be filled in: empty, pending/TBD/TODO..., n/a, none, dashes (ASCII or Unicode), or holding
# a <placeholder>; checked after unwrapping backticks and blanks.
PLACEHOLDER = re.compile(r"^(?:(?:pending|tbd|todo)\b.*|n/?a|none|[-\u2010-\u2015\u2212]+|)\.?$|<[a-z][^<>]*>", re.I)
FOLLOW_UP = re.compile(r"#\d+\b")
SHOWN = 10  # files or commits a refusal lists


@dataclass(frozen=True)
class TestPolicy:
    policy: str
    test_paths: tuple[str, ...]
    doc_paths: tuple[str, ...]


def glob_regex(pattern: str) -> re.Pattern[str]:
    """A repository-relative path pattern: `*` and `?` stay within one directory, `**` spans directories
    (`**/` also matches none), anything else is literal; the pattern matches the whole path."""
    out, index = [], 0
    while index < len(pattern):
        if pattern.startswith("**/", index):
            out.append("(?:.*/)?")
            index += 3
        elif pattern.startswith("**", index):
            out.append(".*")
            index += 2
        elif pattern[index] == "*":
            out.append("[^/]*")
            index += 1
        elif pattern[index] == "?":
            out.append("[^/]")
            index += 1
        else:
            out.append(re.escape(pattern[index]))
            index += 1
    return re.compile("".join(out))


def matches(path: str, patterns: tuple[str, ...]) -> bool:
    return any(glob_regex(pattern).fullmatch(path) for pattern in patterns)


def parse_policy(data: Any) -> TestPolicy | None:
    """[tests] of the policy file; None when absent. Anything malformed stops (never a silent default)."""
    if data is None:
        return None
    where = f"{CONFIG}: [tests]"
    if not isinstance(data, dict):
        raise Stop(f"{where} must be a table")
    unknown = sorted(set(data) - {"policy", "test_paths", "doc_paths"})
    if unknown:
        raise Stop(f"{where}: unknown key(s) {', '.join(unknown)} (known: policy, test_paths, doc_paths)")
    policy = data.get("policy")
    if policy not in POLICIES:
        raise Stop(f"{where}: policy must be {' or '.join(repr(p) for p in POLICIES)} (got {policy!r}); remove "
                   "[tests] to turn the check off")

    def paths(key: str, required: bool) -> tuple[str, ...]:
        value = data.get(key, [] if not required else None)
        if not (isinstance(value, list) and (value or not required)
                and all(isinstance(item, str) and item.strip() and not item.startswith("/") for item in value)):
            raise Stop(f"{where}: {key} must be a {'non-empty ' if required else ''}list of repository-relative "
                       "path patterns (`*` within a directory, `**` across directories)")
        return tuple(value)
    return TestPolicy(policy, paths("test_paths", True), paths("doc_paths", False))


def record_fields(body: str) -> dict[str, str]:
    """The `Key: value` lines of the PR body's one "## Test authoring" section, keys lowercased."""
    lines = (body or "").replace("\r\n", "\n").split("\n")
    starts = [index for index, line in enumerate(lines) if HEADING.match(line.strip())]
    if not starts:
        raise Stop("the PR body has no \"## Test authoring\" section (this repository's [tests] policy). " + TEMPLATE)
    if len(starts) > 1:
        raise Stop("the PR body has more than one \"## Test authoring\" section: keep one")
    fields: dict[str, str] = {}
    for line in lines[starts[0] + 1:]:
        if re.match(r"^#{1,2}[ \t]", line):
            break
        found = FIELD.match(line)
        if not found:
            continue
        key = found.group(1).lower()
        if key not in KNOWN_FIELDS:
            continue  # prose that happens to hold a colon
        if key in fields:
            raise Stop(f"the \"## Test authoring\" section names {found.group(1)}: twice")
        fields[key] = unwrap(found.group(2))
    return fields


def unwrap(value: str) -> str:
    """A field value without surrounding blanks and code backticks (`` ` ` `` is as empty as nothing)."""
    return value.strip().strip("`").strip()


def filled(fields: dict[str, str], key: str) -> bool:
    value = unwrap(fields.get(key, ""))
    return bool(value) and not PLACEHOLDER.search(value)


TEMPLATE = ("Add it, for example:\n  ## Test authoring\n  Mode: independent | post-impl\n  Author: <test-author lane> "
            "(<harness>/<model>)\n  Vendor: <implementer vendor> -> <author vendor>   (anthropic, google, openai)\n"
            "  Kill-check: <command>: fails on the base by assertion, passes on the head (post-impl: the mutation)\n"
            "or one exemption with its proof:\n  Exemption: docs-only | test-only | pure-refactor (Tests: <command, "
            "tests unchanged>) | config-or-pin (Reason:) | emergency (Reason:, Follow-up: #N) | lone-root "
            "(Kill-check:, Review: <cross-model or human review>)")


def check_record(fields: dict[str, str]) -> tuple[str, str]:
    """(kind, value) of a valid record: ("mode", m) or ("exemption", e)."""
    mode, exemption = fields.get("mode", "").lower(), fields.get("exemption", "").lower()
    if bool(mode) == bool(exemption):
        raise Stop("the \"## Test authoring\" section needs exactly one of Mode: or Exemption:. " + TEMPLATE)
    if mode:
        if mode not in MODES:
            raise Stop(f"Test authoring Mode: {mode} is not one of {', '.join(MODES)}")
        missing = [key for key in MODE_FIELDS if not filled(fields, key)]
        if missing:
            raise Stop(f"Test authoring Mode: {mode} needs {', '.join(k.capitalize() + ':' for k in missing)} filled "
                       "in (no placeholder). " + TEMPLATE)
        pair = PAIR.match(fields["vendor"])
        if not pair:
            raise Stop(f"Test authoring Vendor: {fields['vendor']!r} must start with "
                       "`<implementer vendor> -> <author vendor>`, each one of " + ", ".join(VENDORS))
        if pair.group(1).lower() == pair.group(2).lower() and not filled(fields, SAME_VENDOR):
            raise Stop(f"Test authoring Vendor: the author's vendor is the implementer's ({pair.group(1).lower()}): "
                       "only with the owner's approval, recorded as Same-vendor-approval: <who, when>")
        return "mode", mode
    if exemption not in EXEMPTIONS:
        raise Stop(f"Test authoring Exemption: {exemption} is not one of {', '.join(EXEMPTIONS)}")
    missing = [key for key in EXEMPTIONS[exemption] if not filled(fields, key)]
    if missing:
        raise Stop(f"Test authoring Exemption: {exemption} needs "
                   f"{', '.join(k.capitalize() + ':' for k in missing)} filled in (no placeholder)")
    if exemption == "emergency" and not FOLLOW_UP.search(fields["follow-up"]):
        raise Stop("Test authoring Exemption: emergency needs Follow-up: #N, the issue of the independent tests")
    return "exemption", exemption


def have(commit: str) -> bool:
    return run("git", "cat-file", "-e", f"{commit}^{{commit}}", check=False).returncode == 0


def pr_range(repo: Repo, pr: dict[str, Any]) -> tuple[str, str]:
    """(merge base, head) of the PR in this clone: its base branch fetched from the owning remote, its head
    fetched when missing (the branch, else pull/<n>/head)."""
    base = pr["baseRefName"]
    ref = f"refs/remotes/{repo.remote}/{base}"
    git("fetch", "--quiet", repo.remote, f"+refs/heads/{base}:{ref}")
    head = pr["headRefOid"]
    for source in (f"refs/heads/{pr['headRefName']}", f"refs/pull/{pr['number']}/head"):
        if have(head):
            break
        run("git", "fetch", "--quiet", repo.remote, source, check=False)
    if not have(head):
        raise Stop(f"cannot read the PR head {head[:12]} from {repo.remote} to check its test authoring")
    return git("merge-base", ref, head), head


def names(command: str, *args: str) -> list[str]:
    """Paths a git command lists, NUL-separated (-z), so no name is quoted or split."""
    output = run("git", "-c", "core.quotePath=false", command, "-z", *args).stdout
    return [name for name in output.split("\0") if name]


def check_files(policy: TestPolicy, exemption: str | None, changed: list[str], mode: str | None = None) -> None:
    """The changed files against the record: a Mode (independent or post-impl) changes at least one test path;
    an exemption's file claim holds."""
    def refuse(what: str, files: list[str], fix: str) -> None:
        shown = "\n  ".join(files[:SHOWN]) + (f"\n  ... and {len(files) - SHOWN} more" if len(files) > SHOWN else "")
        raise Stop(f"Test authoring Exemption: {exemption}, but {what}:\n  {shown}\n{fix}")
    if mode and not any(matches(path, policy.test_paths) for path in changed):
        raise Stop(f"Test authoring Mode: {mode}, but none of the {len(changed)} changed files is a test_paths file "
                   "(the test-author lane's tests): add them to the PR, or declare the exemption that holds")
    if exemption == "docs-only":
        other = [path for path in changed if not matches(path, policy.doc_paths)]
        if other:
            refuse("these changed files are no doc_paths", other,
                   f"Declare another exemption or a Mode, or (only if they are docs) add them to doc_paths in {CONFIG}")
    elif exemption == "test-only":
        other = [path for path in changed if not matches(path, policy.test_paths)]
        if other:
            refuse("these changed files are no test_paths", other, "Declare a Mode (the tests of a behavioral change "
                   "come from a test-author lane) or another exemption")
    elif exemption == "pure-refactor":
        tests = [path for path in changed if matches(path, policy.test_paths)]
        if tests:
            refuse("a pure refactor keeps its tests unchanged and these test files changed", tests,
                   "Declare a Mode with a test-author lane instead")


def mixed_commits(policy: TestPolicy, base: str, head: str) -> list[str]:
    """The PR's commits that change both test paths and other files. A merge commit counts with the files its
    own resolution changes: where it differs from git's automatic re-merge of its parents (--remerge-diff:
    conflict resolutions and any edit made in the merge), never what it brings in or merges cleanly."""
    mixed = []
    for line in git("rev-list", "--parents", f"{base}..{head}").splitlines():
        commit, *parents = line.split()
        files = (names("show", "--remerge-diff", "--format=", "--name-only", "--no-renames", commit)
                 if len(parents) > 1 else
                 names("diff-tree", "--no-commit-id", "--name-only", "-r", "--no-renames", commit))
        tests = sum(matches(path, policy.test_paths) for path in files)
        if 0 < tests < len(files):
            mixed.append(f"{commit[:12]} {git('log', '-1', '--format=%s', commit)}")
    return mixed


def check_test_authoring(repo: Repo, pr: dict[str, Any]) -> str | None:
    """The `Tests` line for a repository with [tests], after every check passed; None without [tests]. Stops
    with the fix on an invalid record, an exemption the files contradict or a commit mixing test and other paths."""
    policy = repo.tests
    if policy is None:
        return None
    kind, value = check_record(record_fields(pr.get("body") or ""))
    base, head = pr_range(repo, pr)
    changed = names("diff", "--name-only", "--no-renames", base, head)
    check_files(policy, value if kind == "exemption" else None, changed, value if kind == "mode" else None)
    mixed = mixed_commits(policy, base, head)
    if mixed:
        shown = "\n  ".join(mixed[:SHOWN]) + (f"\n  ... and {len(mixed) - SHOWN} more" if len(mixed) > SHOWN else "")
        raise Stop(f"these commits change both test_paths and other files (tests and code are committed apart, "
                   f"so the coordinator can tell who changed which):\n  {shown}\nSplit them (a new branch or "
                   "commits that redo the change in two), never by force-pushing over a reviewed head without "
                   "the user")
    return (f"Tests    {kind} {value}: record valid; {len(changed)} changed files against {pr['baseRefName']}; "
            "no commit mixes test and other paths")
