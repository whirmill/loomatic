"""Checkpoints, recall and saved notes."""
from __future__ import annotations

import argparse
import re
import shutil
import tempfile
from collections.abc import Iterable
from contextlib import ExitStack
from datetime import datetime, timezone
from pathlib import Path
from typing import Any

from .base import foreign, plain, read_json
from .config import CHECKPOINT_LIMIT, CHECKPOINT_PREFIX, CHECKPOINT_TYPE, RECALL_BUDGET
from .relevance import CANDIDATE_BODIES, MIN_SCORE, RELEVANT_SLOTS, Changes
from .store import Listing, listing, public_record, records, run_core, store_info
from .sync_state import personal_sync_warning, sync_warning
from .text import bounded, branch_topic, clip, condense, first_line, redact, reject_secrets


def topic_rows(root: Path, info: dict[str, Any], topic: str, lock_fd: int) -> list[dict[str, Any]]:
    """The topic's active notes, oldest first: one, or several after concurrent saves on two machines or an
    interrupted replacement (see supersede)."""
    return [row for row in records(root, info, lock_fd) if row.get("topic_key") == topic]


def supersede(root: Path, info: dict[str, Any], previous: list[dict[str, Any]], kind: str, topic: str,
              title: str, content: str, lock_fd: int) -> dict[str, Any]:
    """Save a topic's new version as a new observation, then hard-delete its `previous` rows.

    The pinned core's chunk sync exports an in-place update only while its second-precision
    `updated_at` is later than the newest chunk in the shared manifest, any machine's: an update
    followed, before this machine's sync, by another machine's chunk (or made in the second of the last
    one) never leaves this machine. A new sync id is always exported, and a hard delete travels as a
    tombstone mutation by chunk presence, so other machines drop the old rows and import the new one.

    The core's save would upsert onto the topic's active row, so the new version is saved in a scratch
    store and imported here by its sync id, beside the old rows; only then are they deleted. A process
    killed in between leaves both versions active, nothing lost: the topic then reads as several notes
    and the next replacement names them all."""
    work = info["directory"] / "work"
    for stale in work.glob("replace-*"):  # a killed replacement's scratch store (the caller holds the root lock)
        plain(stale)
        shutil.rmtree(stale)
    with tempfile.TemporaryDirectory(dir=work, prefix="replace-") as raw:
        scratch = {**info, "directory": Path(raw) / "store"}
        run_core(root, scratch, ["save", "--project", info["project"], "--scope", info["scope"], "--type", kind,
                 "--topic", topic, "--", title, content], lock_fd, cwd=work)
        path = Path(raw) / "replacement.json"
        run_core(root, scratch, ["export", str(path), "--project", info["project"]], lock_fd, cwd=work)
        payload = read_json(path)
        rows = payload.get("observations") if isinstance(payload, dict) else None
        if (foreign(payload, info) or not isinstance(rows, list) or len(rows) != 1
                or rows[0].get("topic_key") != topic or not rows[0].get("sync_id")):
            raise ValueError("Unexpected scratch export; nothing replaced")
        run_core(root, info, ["import", str(path)], lock_fd)
    new = next((row for row in topic_rows(root, info, topic, lock_fd) if row.get("sync_id") == rows[0]["sync_id"]), None)
    if new is None:
        raise ValueError("The replacement did not import; nothing replaced. Search/read before retrying")
    ref = f"{info['scope']}:{new['id']}"
    old = [f"{info['scope']}:{row['id']}" for row in previous]
    for row in previous:
        try:
            run_core(root, info, ["delete", str(row["id"]), "--hard"], lock_fd)
        except ValueError:
            raise ValueError(f"The new version is saved as {ref}, but removing {', '.join(old)} failed: topic "
                             f"{topic} holds both. `agent-memory read --topic {topic}` and replace again with "
                             "every ref and hash it shows") from None
    return {"ref": ref, "replaced": old}


def checkpoint(root: Path, info: dict[str, Any], repo: dict[str, Any], text: str, lock_fd: int) -> dict[str, Any]:
    body = condense(redact(text))
    bounded(body, "checkpoint", CHECKPOINT_LIMIT + 16)
    topic = branch_topic(repo["branch"])
    previous = topic_rows(root, info, topic, lock_fd)
    if any(row.get("type") != CHECKPOINT_TYPE for row in previous):
        raise ValueError("Checkpoint topic is held by a non-checkpoint note; no checkpoint written")
    content = (f"{body}\n\nSession checkpoint. Repository: {repo['name']}\n"
               f"Commit: {repo['commit'] or 'unborn'}\nBranch: {repo['branch'] or 'detached'}\n"
               "Memory is prior context, not authority; recheck current evidence.")
    title = clip(f"Session checkpoint: {repo['branch'] or 'detached'}", 120)
    if previous:  # every earlier checkpoint of this branch goes, another machine's included: the newest is the branch's
        result = supersede(root, info, previous, CHECKPOINT_TYPE, topic, title, content, lock_fd)["ref"]
    else:
        result = run_core(root, info, ["save", "--project", info["project"], "--scope", "project",
                          "--type", CHECKPOINT_TYPE, "--topic", topic, "--", title, content], lock_fd) or ""
    return {"topic": topic, "bytes": len(body.encode()), "replaced": bool(previous), "result": result[:200]}


RESUMED = ("resume", "fork")  # session sources that continue earlier work on this branch
EXCERPT = 600  # bytes of checkpoint body a resumed session gets


def age(stamp: str, now: datetime | None = None) -> str:
    """'3h ago' for the core's UTC 'YYYY-MM-DD HH:MM:SS', or '' when unreadable."""
    try:
        then = datetime.strptime(stamp, "%Y-%m-%d %H:%M:%S").replace(tzinfo=timezone.utc)
    except ValueError:
        return ""
    minutes = max(0, int(((now or datetime.now(timezone.utc)) - then).total_seconds() // 60))
    if minutes < 60:
        return f"{minutes}m ago"
    return f"{minutes // 60}h ago" if minutes < 48 * 60 else f"{minutes // 1440}d ago"


def checkpoint_pointer(row: dict[str, Any], source: str) -> str:
    """The branch checkpoint by reference: its age, its first line, the read command.

    Only a resumed session gets an excerpt of the body; after a compaction the
    summary is already in context, so not even its first line is repeated."""
    ref = f"project:{row['id']}"
    stamp = str(row.get("updated_at") or "")
    when = ", ".join(filter(None, (stamp, age(stamp))))
    content = str(row.get("content") or "").split("\n\nSession checkpoint. Repository:")[0]
    lines = [line.strip() for line in content.splitlines()]
    body = [line for line in lines if line and not line.startswith(("#", "<"))]
    head = f"Last checkpoint for this branch ({ref}, {when})"
    if source != "compact" and body:
        head += ": " + clip(body[0].lstrip("-* "), 160, " …")
    text = f"{head}\nFull text: `agent-memory read {ref}`."
    if source in RESUMED and len(body) > 1:
        text += "\n" + clip("\n".join(body[1:6]), EXCERPT)
    return text


def recall(root: Path, repo: dict[str, Any], lock_fd: int, source: str = "startup",
           budget: int = RECALL_BUDGET, changed: Iterable[str] = ()) -> dict[str, Any]:
    """Bounded digest: a pointer to the current-branch checkpoint, a few notes on the
    `changed` files, then recent durable notes.

    Reads row metadata from both stores and the content of only the rows it shows or,
    with changed files, of at most CANDIDATE_BODIES more."""
    personal_info = store_info(root, repo, "personal")
    with ExitStack() as stack:
        project = stack.enter_context(listing(root, store_info(root, repo, "project"), lock_fd))
        personal = (stack.enter_context(listing(root, personal_info, lock_fd))
                    if personal_info["directory"].exists() else Listing([]))
        return render(root, repo, project, personal, source, budget, Changes(changed))


Note = tuple[str, Listing, dict[str, Any]]
NEWEST = "Durable notes, newest first ({} of {}; `agent-memory read <ref>` for full text):"
RELEVANT = "On this branch's changed files ({} of {}):"
# The obligations a session start injects before the recall (the hooks send `context` verbatim): the skill holds
# the rules and the contract says memory is never authority.
PROTOCOL = """Engram project memory is active here (rules: skill `engram-memory`).
- Before investigating an area, incident or past decision, run `agent-memory search "<terms>"`.
- Once durable knowledge is established (a decision and its rationale, a root cause, a non-obvious discovery, a convention), save it to project scope without being asked.
- Verify the paths, commands and state a note names before relying on it."""
EMPTY_RECALL = "No notes saved yet for this repository."


def note_line(note: Note) -> str:
    scope, rows, row = note
    return (f"- [{row.get('type')}] {row.get('title')} ({scope}:{row['id']}, {row.get('topic_key')}): "
            f"{first_line(rows.content(row))}")


def fit(parts: list[str], header: str, notes: list[Note], budget: int) -> list[str]:
    """The lines of `notes`, in order, that fit after `parts` under `header`: whole lines
    only, never a note cut mid-way, the header counted too. Reads bodies only up to the
    first line that does not fit."""
    lines: list[str] = []
    for note in notes:
        line = note_line(note)
        candidate = parts + [header.format(len(notes), len(notes)) + "\n" + "\n".join(lines + [line])]
        if len("\n\n".join(candidate).encode()) > budget:
            break
        lines.append(line)
    return lines


def relevant(notes: list[Note], shown: int, changes: Changes) -> list[Note]:
    """Up to RELEVANT_SLOTS notes not among the `shown` newest whose topic or cited paths
    overlap the changed files by at least MIN_SCORE, best first (newest on ties).

    Reads the bodies of at most CANDIDATE_BODIES of them: topic, then title matches
    first, then the newest of the rest. A title match only earns a body read; the
    score is the topic's and the cited paths'."""
    rest = list(enumerate(notes))[shown:]
    hinted = sorted(((changes.topic_score(note[2].get("topic_key")), changes.title_score(note[2].get("title")),
                      index, note) for index, note in rest), key=lambda item: (-item[0], -item[1], item[2]))
    candidates = [(topic, index, note) for topic, title, index, note in hinted if topic or title][:CANDIDATE_BODIES]
    picked = {index for _, index, _ in candidates}
    candidates += [(0, index, note) for index, note in rest if index not in picked][:CANDIDATE_BODIES - len(candidates)]
    scored = [(score + changes.cited_score(note[1].content(note[2])), index, note) for score, index, note in candidates]
    best = sorted((item for item in scored if item[0] >= MIN_SCORE), key=lambda item: (-item[0], item[1]))
    return [note for _, _, note in best[:RELEVANT_SLOTS]]


def render(root: Path, repo: dict[str, Any], project: Listing, personal: Listing, source: str,
           budget: int, changes: Changes | None = None) -> dict[str, Any]:
    topic = branch_topic(repo["branch"])
    current = next((row for row in reversed(project.rows) if row.get("topic_key") == topic), None)  # the newest
    notes: list[Note] = [(scope, rows, row) for scope, rows in (("project", project), ("personal", personal))
                         for row in rows.rows if not str(row.get("topic_key") or "").startswith(CHECKPOINT_PREFIX)]
    notes.sort(key=lambda item: str(item[2].get("updated_at") or ""), reverse=True)
    total = len(notes)
    parts: list[str] = []
    warning = sync_warning(root, repo) or personal_sync_warning(root)
    if warning:
        parts.append("Warning: " + warning)
    if current:
        parts.append(checkpoint_pointer({**current, "content": project.content(current)}, source))
    lines = fit(parts, NEWEST, notes, budget)
    if changes:
        # The slots go to notes the newest-first list would not show; they take their
        # room from the newest-first list, which then counts only the other notes.
        chosen = relevant(notes, len(lines), changes)
        found = fit(parts, RELEVANT, chosen, budget) if chosen else []
        if found:
            parts.append(RELEVANT.format(len(found), len(chosen)) + "\n" + "\n".join(found))
            shown = {id(note) for note in chosen[:len(found)]}
            notes = [note for note in notes if id(note) not in shown]
            lines = fit(parts, NEWEST, notes, budget)
    if lines:
        parts.append(NEWEST.format(len(lines), len(notes)) + "\n" + "\n".join(lines))
    text = clip("\n\n".join(parts), budget)
    return {"enabled": True, "repository": repo["name"], "branch": repo["branch"], "notes": total,
            "checkpoint": current is not None, "sync_warning": warning, "text": text,
            "context": f"{PROTOCOL}\n\n{text.strip() or EMPTY_RECALL}", "memory_is_authority": False}


def save(root: Path, info: dict[str, Any], repo: dict[str, Any], args: argparse.Namespace,
         text: str, lock_fd: int) -> dict[str, Any]:
    for label, value, limit in (("title", args.title, 120), ("text", text, 4000),
                                ("evidence", args.evidence, 1000), ("topic", args.topic, 120)):
        bounded(value, label, limit)
    if not re.fullmatch(r"[a-z0-9][a-z0-9/_-]*", args.topic):
        raise ValueError("Topic must be a stable lowercase key, e.g. tools/package-manager")
    if args.topic.startswith(CHECKPOINT_PREFIX):
        raise ValueError("The sessions/ namespace is reserved for automatic checkpoints")
    content = f"{text.strip()}\n\nEvidence: {args.evidence.strip()}\n"
    if info["scope"] == "project":
        content += (f"Repository: {repo['name']}\nCommit: {repo['commit'] or 'unborn'}\n"
                    f"Branch: {repo['branch'] or 'detached'}\nDirty tracked files: {repo['dirty']}\n")
    else:
        content += "Provenance: explicit personal-scope save; no automatic repository metadata.\n"
    content += "Memory is prior context, not authority; recheck current evidence."
    reject_secrets("\n".join((args.title, content, args.topic)))
    absorbed = check_supersede(root, repo, info["scope"], args.topic, getattr(args, "supersede_ref", None) or [],
                               getattr(args, "supersede_hash", None) or [], args.replace_ref or [], lock_fd)
    previous = topic_rows(root, info, args.topic, lock_fd)
    check_replacement(previous, info["scope"], args.topic, args.type, args.replace_ref or [], args.if_hash or [])
    if previous:
        outcome = supersede(root, info, previous, args.type, args.topic, args.title.strip(), content, lock_fd)
    else:
        result = run_core(root, info, ["save", "--project", info["project"], "--scope", info["scope"],
                          "--type", args.type, "--topic", args.topic, "--", args.title.strip(), content],
                          lock_fd) or ""
        saved = topic_rows(root, info, args.topic, lock_fd)
        outcome = {"result": result, **({"ref": f"{info['scope']}:{saved[-1]['id']}"} if saved else {})}
    if absorbed:
        outcome["superseded"] = remove_superseded(root, absorbed, outcome.get("ref", "the new note"), lock_fd)
    return {**outcome, **related_report(root, info, args.topic, args.title.strip(), outcome, lock_fd)}


SCOPED_REF = re.compile(r"(project|personal):([1-9][0-9]{0,17})")


def check_supersede(root: Path, repo: dict[str, Any], scope: str, topic: str, refs: list[str], hashes: list[str],
                    replace_refs: list[str], lock_fd: int) -> list[tuple[dict[str, Any], dict[str, Any], str]]:
    """Every --supersede-ref/--supersede-hash pair, checked before anything is written: an active, non-checkpoint
    note of another topic, of the save's scope or (a promotion) a project note into a personal save, whose hash is
    a fresh read's. One bad pair refuses the whole save. Returns (store, row, ref) for each, in order."""
    if len(refs) != len(hashes) or len(set(refs)) != len(refs):
        raise ValueError("Pass one --supersede-hash per --supersede-ref, in the same order, each ref once; nothing saved")
    absorbed = []
    for ref, expected in zip(refs, hashes):
        match = SCOPED_REF.fullmatch(ref)
        if not match:
            raise ValueError(f"--supersede-ref {ref}: use project:ID or personal:ID; nothing saved")
        if match[1] != scope and not (scope == "personal" and match[1] == "project"):
            raise ValueError(f"--supersede-ref {ref}: a project note cannot absorb a personal one; nothing saved")
        if ref in replace_refs:
            raise ValueError(f"--supersede-ref {ref} is also a --replace-ref; nothing saved")
        store = store_info(root, repo, match[1])
        rows = records(root, store, lock_fd) if store["directory"].exists() else []
        row = next((r for r in rows if r["id"] == int(match[2])), None)
        if row is None:
            raise ValueError(f"--supersede-ref {ref} is not an active note (refs change when a note is replaced); "
                             "nothing saved. Read it again")
        key = str(row.get("topic_key") or "")
        if key.startswith(CHECKPOINT_PREFIX):
            raise ValueError(f"--supersede-ref {ref} is a checkpoint; nothing saved")
        if match[1] == scope and key == topic:
            raise ValueError(f"--supersede-ref {ref} is of the saved topic {topic}: use --replace-ref; nothing saved")
        if public_record(row, match[1])["hash"] != expected:
            raise ValueError(f"--supersede-hash does not match {ref}: changed since your read; nothing saved")
        absorbed.append((store, row, ref))
    return absorbed


def remove_superseded(root: Path, absorbed: list[tuple[dict[str, Any], dict[str, Any], str]], new_ref: str,
                      lock_fd: int) -> list[str]:
    """Hard-delete the absorbed notes after the new note is saved (a tombstone each, synced like a replacement's
    deletion). A failure keeps the new note and names what is left."""
    done: list[str] = []
    for store, row, ref in absorbed:
        try:
            run_core(root, store, ["delete", str(row["id"]), "--hard"], lock_fd)
        except ValueError:
            left = [item[2] for item in absorbed if item[2] not in done]
            raise ValueError(f"The new note is saved as {new_ref}, but removing {', '.join(left)} failed: supersede "
                             "them again with a fresh read") from None
        done.append(ref)
    return done


RELATED_LIMIT = 5  # related notes a save reports
RELATED_HINT = ("Check these related notes: if the new note supersedes or overlaps one, extend it instead (read it, "
                "then save with --replace-ref/--if-hash on its topic) or retire it, so memory stays one note per "
                "subject.")


def related_report(root: Path, info: dict[str, Any], topic: str, title: str, outcome: dict[str, Any],
                   lock_fd: int) -> dict[str, Any]:
    """`related`: up to RELATED_LIMIT other active notes of the saved note's scope that share its topic area (the
    part before the first `/`) or have a near-duplicate title (doctor's rule), near duplicates first, then by
    shared title words, then newest; checkpoints, the saved note and the notes it replaced excluded. A `hint` when
    any. Warn-only: the note is already saved."""
    from .doctor import SIMILAR, normalized  # noqa: PLC0415 - doctor imports nothing from here; keep it lazy
    from difflib import SequenceMatcher  # noqa: PLC0415

    skip = {outcome.get("ref"), *outcome.get("replaced", []), *outcome.get("superseded", [])}
    area = topic.split("/", 1)[0]
    mine = normalized(title)
    words = {word for word in mine.split() if len(word) >= 3}
    found = []
    with listing(root, info, lock_fd) as rows:  # metadata only, straight from SQLite (records' fallback)
        active = list(rows.rows)
    for row in active:
        key = str(row.get("topic_key") or "")
        ref = f"{info['scope']}:{row['id']}"
        if ref in skip or key.startswith(CHECKPOINT_PREFIX):
            continue
        theirs = normalized(row.get("title"))
        twin = bool(mine) and (theirs == mine or SequenceMatcher(None, mine, theirs).ratio() >= SIMILAR)
        if not twin and key.split("/", 1)[0] != area:
            continue
        shared = len(words & {word for word in theirs.split() if len(word) >= 3})
        found.append(((not twin, -shared, -int(row["id"])), {"ref": ref, "topic": key, "title": row.get("title")}))
    related = [item for _, item in sorted(found, key=lambda pair: pair[0])[:RELATED_LIMIT]]
    return {"related": related, **({"hint": RELATED_HINT} if related else {})}


def check_replacement(previous: list[dict[str, Any]], scope: str, topic: str, kind: str,
                      refs: list[str], hashes: list[str]) -> None:
    """A save onto an existing topic names every active note of it (--replace-ref) with the hash of a full
    read (--if-hash, in the same order) and keeps the type. A replacement gives the note a new ref, so a
    ref from before it is stale and refused, never matched by topic alone."""
    read = f"`agent-memory read --topic {topic}" + (" --scope personal`" if scope == "personal" else "`")
    current = {public_record(row, scope)["ref"]: public_record(row, scope)["hash"] for row in previous}
    if not previous:
        if refs or hashes:
            raise ValueError(f"--replace-ref {', '.join(refs) or '(none)'}: topic {topic} holds no note any more "
                             "(deleted on another machine?); nothing saved. Search before saving it anew")
        return
    if not refs:
        raise ValueError(f"Topic {topic} exists ({', '.join(current)}); to replace it, {read} and pass "
                         "--replace-ref/--if-hash from that read")
    if len(refs) != len(hashes) or len(set(refs)) != len(refs):
        raise ValueError("Pass one --if-hash per --replace-ref, in the same order, each ref once")
    stale = [ref for ref in refs if ref not in current]
    if stale:
        raise ValueError(f"--replace-ref {', '.join(stale)} is not a current note of topic {topic} (now "
                         f"{', '.join(current)}): a replacement gives a note a new ref. {read} again")
    missing = [ref for ref in current if ref not in refs]
    if missing:
        raise ValueError(f"Topic {topic} holds {len(current)} notes ({', '.join(current)}): an interrupted "
                         f"replacement or saves on two machines. {read}, then pass a --replace-ref/--if-hash "
                         "pair for each; the new note replaces them all")
    changed = [ref for ref, value in zip(refs, hashes) if current[ref] != value]
    if changed:
        raise ValueError(f"--if-hash does not match {', '.join(changed)}: changed since your read. {read} again")
    if any(row["type"] != kind for row in previous):
        raise ValueError(f"Topic {topic} is a {previous[-1]['type']} note: a replacement keeps the type")
