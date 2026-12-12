# Shared Engram memory (Pi, Codex, Claude Code, Antigravity)

Engram is the only memory of all four harnesses. Native Codex memories
(`features.memories`, `memories.*`) and Claude auto memory (`autoMemoryEnabled`)
are off; the managed Codex render keeps them off even against a stale local
overlay. Every harness uses the same CLI and archive
(`~/.local/share/pi-engram-memory`), so a note saved by one session is recalled by
the others in the same repository.

Engram is active in every Git repository (opt-out per repository with
`agent-memory disable --confirm`). Each project has its own archive, shared by its
linked worktrees; personal notes require an explicit user choice. Native
compaction manages active context; Engram keeps what should outlive a session.

| Harness | Recall | Compaction checkpoint | Skill |
|---|---|---|---|
| Pi | package extension, start and after compaction | automatic (Pi summary) | package `engram-memory` |
| Claude Code | SessionStart hook (startup, resume, clear, compact) | automatic (`PostCompact.compact_summary`) | `~/.claude/skills/engram-memory` |
| Codex | SessionStart hook | model-driven: `agent-memory checkpoint` before ending long work (Codex `PostCompact` carries no summary) | `~/.codex/skills/engram-memory` |
| Antigravity | SessionStart hook (the `loomatic-engram` group in `~/.gemini/config/hooks.json`, [Antigravity](antigravity.md#engram)) | model-driven: `agent-memory checkpoint` | `~/.gemini/config/skills/engram-memory` |

Recall is bounded (~2 KB): the memory protocol, the branch checkpoint by
reference (age, first line, `agent-memory read <ref>`) and the newest durable
notes. On a branch with changes (against the default branch, plus uncommitted and
untracked files), up to two of those lines go first to older notes whose topic or
cited paths match the changed files; without changes or outside Git the digest is
plain newest-first. `agent-memory doctor [--json]` is a read-only report of dead
cited paths, cited commits the repository lacks, stale topics and near-duplicate titles (package README for its rules
and limits). The start's source picks the checkpoint view: Claude Code and Codex send
it (startup, resume, clear, compact, fork), Pi's extension maps its
`session_start` reason and compaction, Antigravity sends none (a fresh start's
view). A resume or fork adds a few lines of its body, a compaction not even its
first line, since the summary is already in context. Proactive project-scope saves of decisions, root causes,
discoveries and conventions follow the skill. The hook is silent outside Git,
before `agent-memory install`, in disabled repositories or on any failure.

## Components

- `pi`: the Engram package (CLI, extension, skill) and the `pi-memory` launcher.
- `engram-memory`: the same CLI under `~/.local/share/agent-memory`, the
  `agent-memory` launcher, `agent-memory-hook`, copies of the package's one
  skill for Codex and Claude (Antigravity gets one too), and idempotent hook entries in `~/.claude/settings.json` and
  `~/.codex/hooks.json` that keep unrelated hooks (e.g. Herdr). Codex asks once
  to trust the new hook; that approval stays with the user and survives later
  Codex renders. The hooks, both launchers and the Pi extension run the CLI on
  the interpreter the bootstrap records, `~/.local/lib/loomatic/python3`.
  The hook commands name only that link, with no fallback, and fail with one
  line naming the fix without it, and so do the launchers and the extension.
  Sync replaces the former
  bare-`python3` hook groups and those on the former link, so Codex asks once
  more.

Package, commands, storage and safety: [package README](../pi/.pi/agent/packages/engram-memory/README.md).
Design: proactive use in every project, one memory shared across harnesses, native
memories off. Hand-written Claude project memories were
imported once with review; Codex's auto-generated `~/.codex/memories` archive is
left untouched and not imported. Old pilot data is never imported.

## Across machines

One repository's project memory is shared by every machine that works on it.
The store is keyed by the normalized `origin` remote, so a macOS checkout at
`/Volumes/<disk>/src/project` and a Linux one at `~/src/project` are one project. Engram's own chunk sync carries
the notes: append-only compressed chunks plus a manifest, in the private
repository (for example `example-user/memory`, `projects/<origin>/.engram/`), cloned at
`~/.local/share/pi-engram-memory/sync`. Recall, save and checkpoint start a
background sync at most once a minute per project (another project's sync
never holds it back; a busy sync lock is retried by the next trigger); it pulls, imports, exports, commits and
pushes, never holds the memory lock during network calls and never blocks a
session. Concurrent manifests are unioned on rebase.
Inside a delegated lane (`LOOMATIC_LANE`, or the lane's git shims on PATH) a
sync pulls, imports, exports and commits in the shared clone but does not push:
the lane's git guard refuses a push to the memory repository's `main` as a merge.
It records `push: deferred (lane)`, which recall and the machine report treat as
healthy; the next sync outside a lane pushes the commits it left. A deferred sync
does not advance `last_ok` and does not clear a rekey's pending push.
Other machines' repository paths never travel.

Updates travel as new notes, not revisions. Engram core 3.4.0's chunk export
picks a note whose sync id no chunk holds yet, but an edited one only while its
`updated_at` (whole seconds) is later than the newest chunk in the shared
manifest, whichever machine wrote it: an in-place update made before another
machine's sync, or in the second of the last chunk, never leaves this machine.
So `save --replace-ref` and a branch's next checkpoint save the new version as a
new note and then hard-delete the old one, whose deletion travels as a tombstone
by chunk presence; other machines import the new note and drop the old. Note
IDs (`project:N`) are therefore not stable across updates: the save prints the
new ref, an old ref no longer reads (`read` says so), and topic keys are the
stable handle (`agent-memory read --topic area/subject`; search matches topic
keys too). A replacement saves the new version first, in a scratch store whose
export is imported beside the old note, and deletes the old one only then: a run
killed in between leaves both versions (synced as two notes), never none, and
the topic then reads as several notes; the next `save` names every ref and hash
(`--replace-ref`/`--if-hash` once per note) and replaces them all. Core 3.7.2
compares each note against its own last export instead; adopting it is a
reviewed pin update (the archive hashes, every machine's stores and their
`core_version`), a separate decision.

Every successful save also reports `related`: up to five other active notes of the same scope that share
the saved topic's area (the part before the first `/`) or have a near-duplicate title (the rule `doctor`
uses), near duplicates first, then by shared title words, then newest; checkpoints and the notes a
replacement removed are left out. With any, a `hint` says to extend or retire them. It is warn-only (the
note is already saved) and reads the store's metadata only (issue #69): memory stays compact when it is
written, not by a later cleanup.

`save --supersede-ref REF --supersede-hash H` (repeatable, issue #83) lets the new note absorb notes of other
topics: of its own scope, or project notes into a personal save. Every pair is checked before anything is
written (an active non-checkpoint note of another topic, the hash of a fresh read, never also a
`--replace-ref`); one bad pair refuses the save. The new note is saved first, then each absorbed note is
hard-deleted like a replacement's old version, and the result lists them under `superseded`; a failed
deletion keeps the new note and names what is left. This replaces the one-line OBSOLETE notes.

`list` (read-only, issue #82) enumerates the active notes of one scope, newest first, without bodies: ref,
topic, type, title, `updated_at` and the hash `read` prints, filtered by `--topic-prefix`, `--type`,
`--title-contains` (case-insensitive) and, with `--include-checkpoints`, the `sessions/*` checkpoints. A store
that does not exist yet lists nothing and is not created.

`delete REF --if-hash H --confirm` permanently removes one note of either scope, only at the user's explicit
request (issue #79): it checks the ref is active and the hash is that of a fresh read, refuses otherwise and
deletes nothing, then hard-deletes through the pinned core, so the deletion travels to the other machines as a
replacement's does. Superseding a note stays a replacement (`save --replace-ref`).

Personal memory (store `personal`, project `pi-personal`) syncs through the same
repository and the same run, in its own folder `personal/.engram/`, so it never
mixes with a project's chunks. Engram core 3.4.0's
`sync --project` exports only project-scope rows, so the isolated personal store
exports with `sync --all`, after checking that it holds nothing but `pi-personal`
rows; incoming personal chunks are checked the same way before import. Any
repository's session or `agent-memory sync` syncs it, a repository without a
network origin included; a machine that never had personal notes creates the store
on the first import, and an unused one creates nothing. A personal failure is
recorded in `sync-state/personal.json`, named by recall and the machine report,
and never holds back the project's sync. Personal saves still need an explicit
user request.

Rejected: Engram's cloud backend (listed by core 3.4.0 but not runnable there; it
needs 3.7 and an always-on server), one SQLite file shared over the network
(corruption, offline laptops) and a direct machine-to-machine copy (works only
while both are up, from one side).

Every repository with a network origin syncs, whoever owns it: keep the memory
repository private, and check that this suits each project you work on. It holds
only memories that the save rules already keep free of credentials. A project's
notes reach a machine at the first sync run from a clone there (its first
session, or `agent-memory sync` in it). Repositories without a network origin
keep a local, path-keyed store.

Once per machine, after `agent-memory install`:

```sh
agent-memory sync --setup git@github.com:example-user/memory.git --confirm
agent-memory migrate            # in each repository with an older store: the plan
agent-memory migrate --confirm  # backup, copy every note to the origin key, keep the old store aside
agent-memory sync               # first exchange, personal memory included; later ones run by themselves
agent-memory status             # identity, sync remote, last result (sync.personal: the personal store's)
```

On a machine with many older stores, migrate every checkout that has one (the
plan first, then `--confirm`; each gets its own backup and count check):

```sh
for git in $(fd -H -t d -d 4 '^\.git$' ~/Sources); do (cd "${git%/.git}" && agent-memory migrate); done
```

Repositories without an origin stay path-keyed, and a store whose checkout no
longer exists is left as it is.

A renamed or moved repository gets a new origin key, so its notes stay under the
old one until copied:

```sh
agent-memory sync                       # on every machine, from a checkout of the old origin
agent-memory rekey --from github.com/owner/old --to github.com/owner/new            # the plan
agent-memory rekey --from github.com/owner/old --to github.com/owner/new --confirm  # copy, then sync the copy
git remote set-url origin git@github.com:owner/new.git && agent-memory sync          # each other machine
agent-memory doctor                     # cited paths and commits to review in the new checkout
```

The old key's store stays as it was (the archive); a second rekey is a no-op.
A failed import leaves the new key's store as it was; a failed sync of the copy
exits 2, and rerunning the `--confirm` command pushes it before other machines switch.
Details in the package README (Rekey).

## Setup on a new host

```sh
python3 scripts/bootstrap.py install --yes --packages pi,engram-memory,codex,claude,antigravity
agent-memory install   # pinned Engram core, once per machine
agent-memory status
```

## Verification

```sh
uv run pytest scripts/test_engram_bootstrap.py scripts/test_pi_engram_memory.py scripts/test_engram_sync.py
node scripts/check_pi_engram_extension.mjs
node scripts/check_pi_packages.mjs
```

These verify wiring and hook behavior, not recall quality or model behavior.

`python3 scripts/measure_engram_recall.py --compare` measures recall latency,
bytes read and root-lock hold time on synthetic stores (about 10, 100 and 5,000
notes) with a copy of the installed pinned core in a temporary home, and fails
unless recall's metadata read gives the same output as the scoped core export.
