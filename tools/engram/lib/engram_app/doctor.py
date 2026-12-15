"""A strictly read-only report on a repository's notes: dead cited paths, cited commits this
repository lacks (after a rekey, the history may differ), stale topics, near-duplicate titles.

It reads each store through `listing` without a lock: the metadata and bodies straight
from the SQLite file opened read-only. It never takes the root lock (that opens
`operation.lock` with O_CREAT), never initializes, never runs the core and never makes
a temporary export; a store it cannot read that way is an error, not a fallback. The commit
check is one read-only `git cat-file --batch-check` in the checkout."""
from __future__ import annotations

import os
import re
import subprocess
from collections import defaultdict
from contextlib import ExitStack
from datetime import datetime, timezone
from difflib import SequenceMatcher
from pathlib import Path, PurePosixPath
from typing import Any

from .base import enabled
from .config import CHECKPOINT_PREFIX
from .relevance import cited_paths
from .store import Listing, listing, store_info

STALE_DAYS = 90  # a topic not updated for this long is reported as stale
SIMILAR = 0.85  # title similarity (difflib ratio) reported as a near duplicate
COMMON_WORD = 50  # a title word shared by more titles than this pairs none of them
TEXT_LIMIT = 40  # findings of each kind the text report lists
EXTENSION = re.compile(r"\.[a-z0-9]{1,8}")  # a cited file's extension, as opposed to `module.attribute`
# A cited commit: a full SHA-1 anywhere, or 7-40 hex digits, a digit and a letter among them (not a word
# such as "defaced", nor a number or date such as 20261207), after "commit" on the same line (save's
# "Commit: <sha>" line), optionally in Markdown backticks, not followed by a word character or "-"
# (20261207-114238).
COMMIT = re.compile(r"(?<![0-9a-z_])([0-9a-f]{40})(?![0-9a-z_])"
                    r"|\bcommits?:?[ \t]+`?(?=[a-f]*[0-9])(?=[0-9]*[a-f])([0-9a-f]{7,40})`?(?![0-9a-z_-])", re.I)
GIT_TIMEOUT = 10  # seconds for the one commit check

Note = tuple[str, Listing, dict[str, Any]]


def doctor(root: Path, repo: dict[str, Any] | None, scope: str = "both", stale_days: int = STALE_DAYS,
           now: datetime | None = None) -> dict[str, Any]:
    if stale_days < 1:
        raise ValueError("--stale-days must be at least 1")
    if repo is None:
        return {"enabled": False, "reason": "not in a Git repository"}
    if not root.exists():
        return {"enabled": False, "reason": "no memory home yet; nothing to check"}
    if not enabled(root, repo):
        return {"enabled": False, "reason": "memory is disabled for this repository"}
    counts: dict[str, int] = {}
    notes: list[Note] = []
    with ExitStack() as stack:
        for selected in ("project", "personal") if scope == "both" else (scope,):
            info = store_info(root, repo, selected)
            rows = stack.enter_context(listing(root, info, None)) if info["directory"].exists() else Listing([])
            counts[selected] = len(rows.rows)
            notes += [(selected, rows, row) for row in rows.rows]
        dead = dead_paths(notes, Path(repo["worktree"]))
        commits = unknown_commits(notes, Path(repo["worktree"]))
    return {"enabled": True, "read_only": True, "repository": repo["name"], "worktree": repo["worktree"],
            "notes": counts, "stale_days": stale_days, "dead_paths": dead, "unknown_commits": commits,
            "stale_topics": stale_topics(notes, stale_days, now or datetime.now(timezone.utc)),
            "near_duplicates": near_duplicates(notes)}


def ref(note: Note) -> str:
    return f"{note[0]}:{note[2]['id']}"


def checkpoint(note: Note) -> bool:
    return str(note[2].get("topic_key") or "").startswith(CHECKPOINT_PREFIX)


def dead_paths(notes: list[Note], worktree: Path) -> list[dict[str, Any]]:
    """Paths notes cite that this checkout does not have. A cited path counts only when it
    looks like one of this repository's files: relative, no `..`, its first part a
    directory at the worktree root, and a file extension (lowercase letters or digits, so
    not `module.attribute`) or a trailing slash. Checkpoints describe other branches' work
    and are skipped."""
    found = []
    for note in notes:
        if checkpoint(note):
            continue
        for path, directory in cited_paths(note[1].content(note[2])).items():
            parts = PurePosixPath(path).parts
            if (len(parts) < 2 or ".." in parts or not (directory or EXTENSION.fullmatch(PurePosixPath(path).suffix))
                    or not (worktree / parts[0]).is_dir() or os.path.lexists(worktree / path)):
                continue
            found.append({"ref": ref(note), "title": note[2].get("title"), "path": path})
    return found


def cited_commits(body: str) -> list[str]:
    """The commits a note body cites, lowercase, in order, once."""
    return list(dict.fromkeys((full or short).lower() for full, short in COMMIT.findall(body)))


def missing_commits(worktree: Path, commits: list[str]) -> set[str] | None:
    """The commits this repository does not have, from one read-only batch check; None when Git fails."""
    if not commits:
        return set()
    env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
    try:
        # core.disambiguate=commit: a short SHA that is a commit's and a blob's names the commit. A `^{commit}`
        # suffix would turn an ambiguous short SHA into "missing"; without it Git answers "ambiguous".
        result = subprocess.run(["git", "--no-optional-locks", "-c", "core.disambiguate=commit", "-C", str(worktree),
                                 "cat-file", "--batch-check"],
                                input="".join(f"{commit}\n" for commit in commits), env=env,
                                capture_output=True, text=True, timeout=GIT_TIMEOUT)
    except (OSError, subprocess.SubprocessError):
        return None
    answers = result.stdout.splitlines()
    if result.returncode or len(answers) != len(commits):
        return None
    # A found object answers "<sha> <type> <size>", an absent one "<input> missing", a short SHA several commits
    # share "<input> ambiguous" (it exists). Another object (a blob, a tree, a tag) is not the commit cited.
    return {commit for commit, answer in zip(commits, answers)
            if answer != f"{commit} ambiguous" and answer.split(" ")[1:2] != ["commit"]}


def unknown_commits(notes: list[Note], worktree: Path) -> list[dict[str, Any]] | None:
    """Project notes citing a commit this repository lacks, e.g. after a rekey to another history. Personal
    notes span repositories and checkpoints describe other branches' work: both are skipped. None when
    the check could not run."""
    cited = [(note, commit) for note in notes if note[0] == "project" and not checkpoint(note)
             for commit in cited_commits(note[1].content(note[2]))]
    missing = missing_commits(worktree, list(dict.fromkeys(commit for _, commit in cited)))
    if missing is None:
        return None
    return [{"ref": ref(note), "title": note[2].get("title"), "commit": commit}
            for note, commit in cited if commit in missing]


def stale_topics(notes: list[Note], days: int, now: datetime) -> list[dict[str, Any]]:
    """Notes, checkpoints included, not updated for `days` days, oldest first. A date the
    core did not write as UTC 'YYYY-MM-DD HH:MM:SS' is skipped."""
    found = []
    for note in notes:
        stamp = str(note[2].get("updated_at") or "")
        try:
            then = datetime.strptime(stamp, "%Y-%m-%d %H:%M:%S").replace(tzinfo=timezone.utc)
        except ValueError:
            continue
        age = (now - then).days
        if age >= days:
            found.append({"ref": ref(note), "title": note[2].get("title"), "topic": note[2].get("topic_key"),
                          "type": note[2].get("type"), "updated_at": stamp, "days": age})
    return sorted(found, key=lambda item: -item["days"])


def normalized(title: Any) -> str:
    return " ".join(re.findall(r"[a-z0-9]+", str(title or "").lower()))


def near_duplicates(notes: list[Note]) -> list[dict[str, Any]]:
    """Pairs of notes (both scopes, checkpoints excluded) whose titles are identical once
    normalized or at least SIMILAR alike. Only pairs sharing a title word are compared,
    and a word in more than COMMON_WORD titles pairs none."""
    durable = [note for note in notes if not checkpoint(note)]
    titles = [normalized(note[2].get("title")) for note in durable]
    index: dict[str, list[int]] = defaultdict(list)
    same: dict[str, list[int]] = defaultdict(list)
    for position, title in enumerate(titles):
        if title:
            same[title].append(position)
        for word in {word for word in title.split() if len(word) >= 3}:
            index[word].append(position)
    pairs = {(a, b) for group in same.values() for i, a in enumerate(group) for b in group[i + 1:]}
    for group in index.values():
        if len(group) <= COMMON_WORD:
            pairs |= {(a, b) for i, a in enumerate(group) for b in group[i + 1:]}
    found = []
    for a, b in sorted(pairs):
        ratio = 1.0 if titles[a] == titles[b] else SequenceMatcher(None, titles[a], titles[b]).ratio()
        if ratio >= SIMILAR:
            found.append({"refs": [ref(durable[a]), ref(durable[b])],
                          "titles": [durable[a][2].get("title"), durable[b][2].get("title")],
                          "similarity": round(ratio, 2)})
    return sorted(found, key=lambda item: -item["similarity"])


def report(result: dict[str, Any]) -> str:
    """The doctor's result as plain text."""
    if not result.get("enabled"):
        return f"Engram doctor: {result.get('reason')}."
    counts = ", ".join(f"{count} {scope}" for scope, count in result["notes"].items())
    lines = [f"Engram doctor (read-only) for {result['repository']}: {counts} notes."]
    sections = (
        ("dead_paths", "Cited paths missing from this checkout",
         lambda item: f"- {item['ref']} {item['title']}: {item['path']}"),
        ("unknown_commits", "Cited commits missing from this repository",
         lambda item: f"- {item['ref']} {item['title']}: {item['commit'][:12]}"),
        ("stale_topics", f"Topics not updated for {result['stale_days']} days or more",
         lambda item: f"- {item['ref']} {item['topic']} ({item['type']}): {item['updated_at']}, {item['days']}d"),
        ("near_duplicates", "Near-duplicate titles",
         lambda item: f"- {' ~ '.join(item['refs'])} ({item['similarity']}): "
                      + " | ".join(str(title) for title in item["titles"])),
    )
    for key, heading, line in sections:
        items = result[key]
        if items is None:
            lines.append(f"\n{heading}: not checked (Git failed).")
            continue
        lines.append(f"\n{heading} ({len(items)}):" if items else f"\n{heading}: none.")
        lines += [line(item) for item in items[:TEXT_LIMIT]]
        if len(items) > TEXT_LIMIT:
            lines.append(f"- … {len(items) - TEXT_LIMIT} more (--json lists all)")
    lines.append("\nA report only: nothing was changed. Dead paths and commits are checked against this checkout "
                 "only.")
    return "\n".join(lines)
