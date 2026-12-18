# @whirmill/pi-engram-memory

Local Engram memory for Pi: a small tool-less extension over the shared Engram CLI
(`agent-memory`, alias `pi-memory`) and skill that Loomatic's `engram-memory` component
installs (`~/.local/share/agent-memory`, `~/.pi/agent/skills/engram-memory`).
The commands below are that CLI's ([Engram memory](../../docs/pi-engram-memory.md)). Requires Python 3.11+, Git and macOS/Linux arm64/x64.
**No MCP, background server, cloud or model calls**; the only network use is the
optional Git sync below. Canonical docs/AGENTS/current
evidence remain authoritative; memory is prior context, never authority.

## Install

```sh
python3 installer/sync.py install --yes --components pi,engram-memory   # Loomatic: extension, CLI, skill
agent-memory install       # pinned Engram core, once per machine (only network operation)
agent-memory status
```

Loomatic's bootstrap loads `./packages/pi-engram-memory` relative to the Pi agent directory and
copies an explicit list of source files (no node_modules or caches). `private: true`
blocks npm publication. Standalone: `pi install /absolute/path/to/pi-engram-memory`.
The extension runs `~/.local/share/agent-memory/engram_memory.py` on `~/.local/lib/loomatic/python3`, not
through PATH; without that CLI it stays silent.
Edit sources in the Loomatic checkout, run configuration-only bootstrap, then `/reload` Pi.
If Python.org Python lacks a CA bundle on macOS, use `SSL_CERT_FILE=/etc/ssl/cert.pem`
for `install`; never disable certificate checks.

## Scope

- **On in every Git repository** once the core is installed; nothing happens
  outside Git. `agent-memory disable --confirm` turns a repository off (e.g. client
  or confidential code) without deleting data; `enable --confirm` turns it back on.
  The user registry stores only these per-repository choices; a repository's own
  `.pi`/`.engram` files cannot change them.
- **Project archive** per repository identity: its normalized `origin` remote
  (`github.com/owner/repo`, the same on every machine and clone), else its Git
  common directory (a repository without a network origin; moving it changes its
  identity). Linked worktrees share it; other projects are never searched or
  exported. A store created before origin identities stays in use until
  `migrate --confirm` copies it (backup first, every note checked) to the origin key.
  A renamed or moved repository (a new origin) keeps its notes with
  `rekey --from <origin> --to <origin> --confirm` (see Rekey below).
- **Across machines** (optional): `sync --setup <git-url> --confirm` clones a
  private memory repository once per machine; `sync` then pulls, imports new
  Engram chunks, exports this project's new memories as an append-only chunk
  (`projects/<origin>/.engram/`), commits (unsigned: no signer prompts from
  background runs) and pushes. Concurrent manifests are unioned. Recall, save and
  checkpoint start it in the background at most once a minute per project
  (`sync-throttle/<origin>.stamp`; a repository whose memory stays local, the
  personal store's `personal.stamp`), so another project's sync never holds it
  back (`PI_ENGRAM_SYNC=manual`: only on request); it never blocks a session and an
  offline machine catches up later. One sync runs per machine: another waits up to
  30 s for it, then gives up and drops its stamp, so the next recall, save or
  checkpoint retries. Every outcome, failures included, is kept per
  project (`sync-state/<key>.json`, `<key>` the origin's store key); a rebase left by an interrupted sync is
  aborted before the next pull, and recall (so every session start) warns when
  this project's last sync failed or its last good one is over 24 h old. A machine
  without a Git identity commits its chunks as `agent-memory`. The same run syncs
  the personal store in its own folder (`personal/.engram/`), even from a
  repository whose project memory stays local: the core's `sync --project` skips
  personal-scope rows, so the isolated store exports with `sync --all` after a
  check that it holds only `pi-personal` rows, and every incoming personal chunk is
  checked the same way before import. A personal failure is kept apart
  (`sync-state/personal.json`, a recall warning) and never holds back the project's sync.
- **Personal archive** only through explicit `--scope personal`; readable from
  every active repository and, once sync is set up, on every machine, so it must
  hold no company-specific facts, repo names, paths or commits.
- Recalled text enters the context of the model in use. Storage is local; model
  use is not a confidentiality boundary.

## Automatic behavior

`extensions/engram.ts` (no tools) calls the installed CLI:

- **Recall**: before the first turn of a session, after `/tree` and after each
  compaction it runs `agent-memory recall --source <startup|resume|compact>` and places
  a bounded section (~2 KB) in the system prompt: the memory protocol, the branch
  checkpoint by reference (age, first line and the read command; a few lines of
  body on a resume or fork, none after a compaction) and the newest durable notes
  as one line each (title, ref, topic, first line). On a branch with changes, up to
  two of those lines first go to older notes about the changed files (see below).
- **Checkpoints**: on each native Pi compaction it pipes the summary to
  `agent-memory checkpoint`, which keeps Goal/Decisions/Constraints/Next steps/Progress
  (max 8 KB), redacts likely secrets and upserts the `session_summary` note
  `sessions/<branch>`. It only observes compaction; never cancels or edits it.
- **Proactive saves** are model behavior from the skill: durable project decisions,
  root causes, discoveries and conventions. `/memory` shows the injected recall.

## Commands

```sh
agent-memory search "package manager"           # project + personal; --scope project|personal
agent-memory read project:1                     # full note, ref and hash
agent-memory read --topic area/subject          # the same by topic key (stable across updates)
agent-memory context --scope project
agent-memory save --title "Use the locked package manager" --type decision \
  --topic tools/package-manager --evidence "Explicit user decision" --confirm <<'NOTE'
Use this repository's existing lockfile and package-manager contract.
NOTE
agent-memory recall [--source resume]           # what the extension injects
agent-memory doctor [--json] [--stale-days 90] [--scope project|personal|both]  # read-only report
agent-memory rekey --from github.com/owner/old --to github.com/owner/new [--confirm]  # copy a store to a new origin
agent-memory checkpoint < summary.md            # what the extension saves on compaction
```

Save bodies come from stdin or `--text-file PATH` (`-` for stdin), at most 4,000
bytes; `--evidence` names the source (at most 1,000 bytes), title and topic at most
120. An empty body fails with "Missing note text", before the `--confirm` check,
and size errors report the bytes received; `save --help` shows an example. Project
notes get commit/branch/dirty provenance, which certifies neither correctness nor
live state. Topics are stable keys; replacing one requires `--replace-ref` and
`--if-hash` from a fresh `read` and the same type (one pair per note when the topic
holds several). A replacement, and a branch's next checkpoint, is a new note: the
save prints its ref and the old ref no longer reads, so `read --topic KEY [--scope
personal]` is the stable way to read a note (docs/pi-engram-memory.md, Across
machines, for why and for an interrupted replacement). `sessions/` is reserved for
checkpoints. Search/context return JSON with labeled, truncated previews (12,000
character budget); `read` uses the core's scoped JSON export (16 MB limit).
Recall reads only row metadata, and the bodies of the notes it shows, from the
store's SQLite file opened read-only under the root lock: no core run and no
temporary export. It depends on the pinned core's `observations` schema, checks
it first, and falls back to the scoped export on any mismatch, SQLite error or a
WAL database without its `-wal`/`-shm` files (a read-only open would create them).

Recall's relevance slots: before taking the root lock, recall asks Git (read-only,
3 s in all, any failure means no changes) for the files the branch changes against
the default branch (origin's HEAD, else main/master) plus uncommitted and untracked
ones, at most 200. With none, or outside Git, the output is exactly the plain
newest-first digest. With some, up to `RELEVANT_SLOTS` (2) lines of the same budget
go to notes the newest-first list would not show whose topic names a changed
directory or file stem, or whose body cites a changed path (score at least 2; a
shared top-level directory alone is not enough), under "On this branch's changed
files"; the newest-first list then fills the rest. It scores topics and titles from
the metadata and reads at most 24 candidate bodies (topic or title matches first,
then the newest unshown notes), never every body, so an old note whose topic and
title do not hint at the changed files is not found by its body alone.

`doctor` is a strictly read-only report: paths notes cite that this checkout lacks
(relative, first part a top-level directory, with a file extension or a trailing
slash; checkpoints skipped), commits project notes cite that this repository lacks
(a full SHA-1, or 7-40 hex digits, with a digit and a letter, after "commit" on the
same line, optionally in backticks, e.g. a save's `Commit:` line; one
`git cat-file --batch-check` with `core.disambiguate=commit`: a short SHA several
commits share counts as present, a blob or tree as missing; checkpoints and
personal notes skipped; "not checked" when Git fails), topics not updated for `--stale-days` (90) days,
checkpoints included, and near-duplicate titles across the chosen scopes (identical
once normalized or a difflib ratio of at least 0.85). It reads every body of the
chosen stores, from the SQLite file opened `mode=ro`, without the root lock (whose
file it would create) and never through the core or a temporary export: a store it
cannot read that way (schema mismatch, SQLite error, a WAL database without its
`-wal`/`-shm` files) is an error, exit 1. Findings exit 0. Without a memory home,
outside Git or in a disabled repository it says so and creates nothing. Limits: a
reader of a live WAL database may still update its `-shm` index (rollback-journal
stores stay byte-identical), and dead paths and commits are checked against the
current checkout only, so a path another branch adds, or a commit not fetched here,
shows as missing.

## Rekey

`rekey --from <origin> --to <origin>` copies a project's store to another origin
key when the repository is renamed, transferred or moved (origins as a remote URL
or `host/owner/repo`; it runs from any directory). Without `--confirm` it is a plan
(notes, rows, rows to copy, whether the target exists, and `topic_collisions`:
topics active in both stores under different notes, which `--to` then holds twice,
so a save to such a topic is refused as ambiguous until one is gone). With it, the
`--from` store is only read (the core's scoped export) and keeps working for the
archive; its rows, soft-deleted ones included, are imported with their project
rewritten, keeping sync ids, revisions and topics, into a staged copy of the `--to`
store (`projects/.rekey-*`, beside the exports; an existing `--to` store is backed
up first and the copy starts from that backup). The staged store is checked
complete (every `--from` row present, no `--to` row lost or downgraded) and only
then promoted under the root lock: renamed into place, or, for an existing store,
its data directory swapped in. A failed, timed-out or partial import leaves
`--to` as it was, and the error names the backup; a rekey killed mid-way leaves a
workspace the next rekey removes (and data set aside between the two renames of a
promotion, in `data.replaced/`: every other command refuses that store until a
rekey naming it, a dry run included, puts the data back). The core's import upserts by sync id and skips a
revision that is not newer, so notes already under `--to` are merged, never
duplicated, and a second run is a no-op that writes nothing. The edit history of
earlier revisions (the core's `observation_versions`) stays with `--from`: neither
the export nor the chunk sync carries it. With sync set up the copy is synced at
once (`projects/<to>/.engram/`); another machine imports it at its first sync from
a checkout whose origin is `--to`. The push the copy owes is recorded with the promotion
(`rekey-pending/<key>.json`, `<key>` the `--to` store's key, with a random token) and cleared only by a sync that exported the store after
it, so an interrupted sync, or an older sync finishing late, never reads as pushed;
recall in a checkout of `--to` warns meanwhile. A failed sync exits 2 (`incomplete:
"sync"`): the copy is local to this machine, and `rekey --confirm` again there, once
the sync can run, only syncs it (a no-op once synced); push it before switching the
other machines. Order: sync every machine on the old origin,
rekey on one, then switch each checkout's remote and sync there (a rekey there
too finds nothing to copy). Then `doctor` in the new checkout lists cited paths
and commits to review.

Best-effort scanning rejects familiar credentials on save and redacts them in
checkpoints; it can miss secrets. Native save receives content in process argv;
session logs and future model requests are further disclosure surfaces. Errors are
suppressed. On failure or timeout search/read before retrying: writes may have
committed.

## Storage, locking and updates

```text
~/.local/share/pi-engram-memory/
  memory.json            application marker; no existing store is adopted
  repositories.json      per-repository enable/disable choices (user-owned)
  runtime/3.4.0/<plat>/  pinned executable and integrity receipt
  projects/<key>/        store.json, data/engram.db, isolated home/work (origin or Git-dir key)
  sync/, sync.json       optional memory repository clone and its URL
  sync-state/<key>.json  each project's last sync by its store key, failures included (sync-state.json: the machine's last)
  sync-state/personal.json  the personal store's last sync
  sync-throttle/         when each project's (and the personal store's) background sync last started
  rekey-pending/<key>.json  a rekey's copy into that store key not pushed yet (removed by the sync that pushes it)
  personal/              separate store
  backups/<scope-key>/   SQLite snapshots with receipts
```

`sync-state/` and `rekey-pending/` files are named by the origin's store key (the
`projects/<key>` digest), so distinct origins never share one. Older versions folded
every run outside `[a-z0-9._-]` into `_` (`github.com/acme/foo_bar` and
`github.com/acme_foo/bar` shared a name): such a file is still read when the origin
it records is this one, and is removed once the new name is written. Throttle stamps
keep the folded name: a collision only shares the one-minute start throttle.

`PI_ENGRAM_HOME` selects a fresh absolute directory for tests only; it must be
outside Git checkouts/metadata and contain no symlinks. Unrecognized roots/stores,
`~/.engram` and the former pilot directory are never adopted or modified. Core 3.4.0
archives are SHA-256 pinned for four platforms and the executable hash is checked;
store markers bind core version/scope/identity, so a mismatch blocks access rather
than upgrading. Update checks and cloud autosync are disabled; core runs with an
isolated HOME and no credentials.

A root-wide POSIX lock serializes registry/core/backup/export operations; callers
wait up to 10 s, then fail before dispatch. Never delete the lock to bypass it. Use
ordinary local filesystems.

## Backup, restore, Obsidian

```sh
agent-memory backup [--scope personal]
agent-memory restore <backup_id> --confirm      # EMPTY target only, never overwrites
agent-memory export-obsidian [--scope personal] # one-way mirror under private storage
```

## Verification and removal

`uv run pytest tools/engram/tests/test_pi_engram_memory.py` (fixture core, disposable repos),
`node --test pi-packages/pi-engram-memory/test/test_*.mjs` (the extension's wiring, fake CLI),
`node installer/checks/check_pi_engram_extension.mjs` (real Pi loader and pinned core,
disposable home) and `node installer/checks/check_pi_packages.mjs` run offline. They verify
wiring, not recall quality or model behavior. Uninstalling the package removes the
capability, not the memories; back up before any separately requested deletion.
