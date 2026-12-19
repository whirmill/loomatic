# Shared Engram memory (Pi, Codex, Claude Code, Antigravity)

Engram is the only memory of all four harnesses. Native Codex memories
(`features.memories`, `memories.*`) and Claude auto memory (`autoMemoryEnabled`)
are off; the managed Codex render keeps them off even against a stale local
overlay. Every harness uses the same CLI and archive
(`~/.local/share/pi-engram-memory`), so a note saved by one session is recalled by
the others in the same repository.

Engram is active in every Git repository (opt-out per repository with
`loomem disable --confirm`). Each project has its own archive, shared by its
linked worktrees; personal notes require an explicit user choice. Native
compaction manages active context; Engram keeps what should outlive a session.

| Harness | Recall | Compaction checkpoint | Skill |
|---|---|---|---|
| Pi | package extension, start and after compaction | automatic (Pi summary) | `~/.pi/agent/skills/engram-memory` |
| Claude Code | SessionStart hook (startup, resume, clear, compact) | automatic (`PostCompact.compact_summary`) | `~/.claude/skills/engram-memory` |
| Codex | SessionStart hook | model-driven: `loomem checkpoint` before ending long work (Codex `PostCompact` carries no summary) | `~/.codex/skills/engram-memory` |
| Antigravity | SessionStart hook (the `loomatic-engram` group in `~/.gemini/config/hooks.json`, [Antigravity](antigravity.md#engram)) | model-driven: `loomem checkpoint` | `~/.gemini/config/skills/engram-memory` |

Recall is bounded (~2 KB): the memory protocol, the branch checkpoint by
reference (age, first line, `loomem read <ref>`) and the newest durable
notes. On a branch with changes (against the default branch, plus uncommitted and
untracked files), up to two of those lines go first to older notes whose topic or
cited paths match the changed files; without changes or outside Git the digest is
plain newest-first. `loomem doctor [--json]` is a read-only report of dead
cited paths, cited commits the repository lacks, stale topics and near-duplicate titles (package README for its rules
and limits). The start's source picks the checkpoint view: Claude Code and Codex send
it (startup, resume, clear, compact, fork), Pi's extension maps its
`session_start` reason and compaction, Antigravity sends none (a fresh start's
view). A resume or fork adds a few lines of its body, a compaction not even its
first line, since the summary is already in context. Proactive project-scope saves of decisions, root causes,
discoveries and conventions follow the skill. The hook is silent outside Git,
before `loomem install`, in disabled repositories or on any failure.

## Components

- `pi`: the thin Engram package (`pi-engram-memory`: the extension only). It runs the CLI the `engram-memory`
  component installs and is silent without it.
- `engram-memory`: `~/.local/bin/loomem`, one Go binary the component's go sync root builds from
  `tools/engram/cmd/loomem` with the pinned Go on every sync (#306, one binary since #334): the memory CLI and its
  hook (`loomem hook <harness>`), its former names `agent-memory`, `pi-memory` and `agent-memory-hook` linked to it
  for one release ([former command names](cleanup.md#former-command-names)); copies of the one `engram-memory` skill
  for Pi, Codex and Claude (Antigravity gets one too), and idempotent hook entries in `~/.claude/settings.json` and
  `~/.codex/hooks.json` that keep unrelated hooks (e.g. Herdr). Codex asks once to trust the new hook; that approval
  stays with the user and survives later Codex renders. The hooks and the Pi extension run the installed command
  themselves, with no interpreter; the hook re-runs its own binary as the memory CLI (`--as=loomem`, 20 s per run).
  A hook command whose `loomem` is not an executable file (a sync that could not build it: no pinned Go or modules)
  prints one line naming `installer/sync install --yes --components engram-memory` and exits 2 (Antigravity: that
  line as an injected message, exit 0), never running a missing file. Sync replaces every earlier hook form (the
  `agent-memory-hook` lines of #306, the Python hook on the recorded interpreter, the former bare-`python3` groups),
  so Codex asks once more; `installer/sync verify` reports any hook file still running `agent-memory-hook`, and groups
  on the former link are removed by hand (docs/cleanup.md). Without the pinned Go, a configuration-only sync builds
  and links nothing, so the former commands stay (`agent-memory`, `pi-memory`: the #306 Go builds, or Python launchers
  that still run the former CLI left under `~/.local/share/agent-memory`), until an explicit install builds `loomem`.
  The component builds `loomem` before it writes its hook lines, so a failed build leaves them as they were. The
  Claude, Codex and Antigravity hook lines are the guarded `loomem hook` line on every sync once `loomem` is built, a
  home with the former hooks included (#311: never kept); while it is not built, a home of the previous release whose
  `~/.local/bin/agent-memory-hook` is still an executable file keeps that hook's lines (no regression without the
  pinned Go; Antigravity's switch on the first sync after `loomem` is built), and any other home gets the `loomem hook`
  line, failing closed with one line naming the explicit install until `loomem` is built.

Package, commands, storage and safety: [package README](../pi-packages/pi-engram-memory/README.md).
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
A delegated lane syncs like any session, its push included (#167: the lane's git guard that refused it is
retired). A state an older sync wrote inside a lane, `push: deferred (lane)`, still reads as healthy but not
pushed until the next sync.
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
stable handle (`loomem read --topic area/subject`; search matches topic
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
repository's session or `loomem sync` syncs it, a repository without a
network origin included; a machine that never had personal notes creates the store
on the first import, and an unused one creates nothing. A personal failure is
recorded in `sync-state/personal.json`, named by recall,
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
session, or `loomem sync` in it). Repositories without a network origin
keep a local, path-keyed store.

Once per machine, after `loomem install`:

```sh
loomem sync --setup git@github.com:example-user/memory.git --confirm
loomem migrate            # in each repository with an older store: the plan
loomem migrate --confirm  # backup, copy every note to the origin key, keep the old store aside
loomem sync               # first exchange, personal memory included; later ones run by themselves
loomem status             # identity, sync remote, last result (sync.personal: the personal store's)
```

On a machine with many older stores, migrate every checkout that has one (the
plan first, then `--confirm`; each gets its own backup and count check):

```sh
for git in $(fd -H -t d -d 4 '^\.git$' ~/Sources); do (cd "${git%/.git}" && loomem migrate); done
```

Repositories without an origin stay path-keyed, and a store whose checkout no
longer exists is left as it is.

A renamed or moved repository gets a new origin key, so its notes stay under the
old one until copied:

```sh
loomem sync                       # on every machine, from a checkout of the old origin
loomem rekey --from github.com/owner/old --to github.com/owner/new            # the plan
loomem rekey --from github.com/owner/old --to github.com/owner/new --confirm  # copy, then sync the copy
git remote set-url origin git@github.com:owner/new.git && loomem sync          # each other machine
loomem doctor                     # cited paths and commits to review in the new checkout
```

The old key's store stays as it was (the archive); a second rekey is a no-op.
A failed import leaves the new key's store as it was; a failed sync of the copy
exits 2, and rerunning the `--confirm` command pushes it before other machines switch.
Details in the package README (Rekey).

## Setup on a new host

```sh
installer/sync install --yes --packages pi,engram-memory,codex,claude,antigravity
loomem install   # pinned Engram core, once per machine
loomem status
```

## Verification

```sh
go test ./tools/engram/...
go test ./tools/installer/internal/app -run Engram   # the component's install (Go env: AGENTS.md)
go test -count=1 -run 'TestEngramComponentIsDefaultAndSourcesExist|TestOneEngramSkillSourceForEveryHarness' ./tests/repo
node --test pi-packages/pi-engram-memory/test/test_*.mjs
node installer/checks/check_pi_engram_extension.mjs
node installer/checks/check_pi_packages.mjs
```

These verify wiring and hook behavior, not recall quality or model behavior.

To time the real installed startup recall, use a checkout whose Engram store is
enabled, run it once, then take a small median sample:

```sh
cd /path/to/checkout
cli="$HOME/.local/bin/loomem"
"$cli" recall --source startup >/dev/null
for _ in 1 2 3 4 5 6 7 8 9; do /usr/bin/time -p "$cli" recall --source startup 2>&1 >/dev/null | awk '/^real/ {print $2}'; done | sort -n | sed -n 5p
```

For an isolated sample, point `PI_ENGRAM_HOME` at a temporary copy of an
enabled store before this loop. Hermetic regression coverage is permanent:
`tools/engram/internal/memory/perf_test.go` and `perf2_test.go` pin the Git-call budget and the recall output;
`package4_test.go` pins 5,000-note bounded reads and metadata-versus-export parity. When the pinned
`core_version` changes, verify the real-Go-core export still matches the
metadata path whenever `metadata_supported` is true.
