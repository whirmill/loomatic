# Lanes on other machines

The mechanics behind [lanes on other machines](orchestration.md#lanes-on-other-machines) in the orchestration
runbook. The saved machine list (Rex hosts and Herdr machines) and borrowed network egress stay in the runbook:
[the saved machine list](orchestration.md#the-saved-machine-list-rex-hosts-and-herdr-machines),
[borrowed network egress](orchestration.md#borrowed-network-egress).

A coordinator on one machine runs lanes on another saved machine (a Rex host or
a Herdr machine, as the coordinator's backend takes it) with the same guarantees
as local ones. The mechanics below are the shared ones and Herdr's; a Rex host's
differences (the lane's block lives on that host's Rex server, reached with
`rex -S HOST`) are in [lane on Rex](mux.md#lane-on-rex).

## Setup (once per machine, by the user)

1. Bootstrap the machine (see the [Linux runbook](linux-bootstrap-runbook.md)),
   with per-machine GitHub keys ([GitHub keys](github-keys.md#more-than-one-machine))
   and the harness logins done there; nothing is copied from another machine
   unless the user decides so.
2. From the coordinator's machine, save it for the backend you use there (or
   both): as a Rex host with `rex server install --label <label>
   ssh://<user>@<host>` (or `rex hosts add <label> ssh://<user>@<host>` for a
   server already set up; `rex hosts` lists them), or as a Herdr machine with
   `herdr machine add <user>@<host> --label <label>`, which prepares the remote
   Herdr server (session `default`) and saves the profile (`herdr machine
   status` checks it; `herdr machine reconnect` re-authenticates).
   Authentication and any replacement of an incompatible server are the user's.
3. Passwordless SSH from the coordinator (`ssh -o BatchMode=yes <target> true`):
   `lane` and `mux-service` reach the machine's own `lane` and helpers over
   plain SSH (nothing to set up).
4. Run its bootstrap so the `mux` component (`lane`, `lane-heavy`,
   `mux-service`, `mux-job`, the lane engine and the guard), the `herdr`
   component (`herdr-service`, `herdr-job` and
   both plugins) and, on a Linux Rex host, the pinned `rex` binary match the
   coordinator's checkout; the bootstrap links the Herdr plugins when the remote
   server runs.
5. Per-machine load: `export LANE_HEAVY_MAX=<n>` and
   `LANE_HEAVY_LANE_BUDGET=<n>` in that machine's
   `~/.config/zsh/secrets.zsh` (machine-local, sourced by every shell, Herdr
   panes and the login zsh of a forwarded `lane` included; an empty value means
   the default). lane-heavy slots and the lane budget are per machine by design.

A plain SSH command (`ssh host cmd`) gets `~/.local/bin` on its PATH from
`dotfiles/zsh/.zshenv`, but loads neither `env.zsh` nor `secrets.zsh` (Homebrew, mise
activation, uv, `SOURCES_ROOT`, the heavy-command settings): the helpers run their remote
side as `zsh -lc '…'`.

## How it works

A `--machine` command is forwarded at its entry to the target's own `lane` (#220): the coordinator's `lane` runs
`ssh <target> zsh -lc 'lane forwarded --interface 2'`
and writes one JSON line on its stdin, the envelope: the command's words as typed (spaces and shell
words never cross a shell), the launcher's backend, the caller (its machine label, its pane, its lane for a coordinator
lane, the target label), the local files the command reads (`--task`, `--file`, put's source) inline, the caller's
cursors (below) and, for `start`, the route resolved here. The command runs there as a local one and prints its output;
its last stdout line, the trailer, carries its exit code and what changed in the caller's records, and echoes the
envelope's per-call nonce: the caller takes no other trailer-like line (one the command printed from a pane or a file).

- `lane start <name> --machine <label> --kind … --cwd <path there>`: the role is resolved on the coordinator (its
  route chain and the quota markers, never re-resolved there) and the resolved tuple and role label
  travel in the envelope. There `lane` checks the billing settings of that machine's routing table, the harness login,
  the cwd, the lane cap (that machine's lanes, its starts in flight included, against its lane budget) and the same-origin
  trust (answered with the coordinator's decision, sent in the envelope), then opens the lane without focus in the
  workspace (Herdr) or session (Rex) there labeled like the coordinator's own (created when missing). A login refused
  there moves the role to the next entry of its route chain here, which is forwarded in turn (reported as
  `FALLBACK:`; a metered entry is billed there, under that machine's `[billing]`). Its record there names the coordinator's pane and machine (`coordinator`, `coordinator_machine`) and the
  label the coordinator gave the machine (`machine_label`); the coordinator keeps a pointer, `<lane>/.meta/forward.json` (the
  machine, the SSH target, the lane's pane and generation there), and the event log.
- Every later command on that name (`brief`, `send`, `wait`, `watch`, `read`, `result`, `put`, `close`) is forwarded
  with the instance the pointer binds (pane and generation): a name closed or started again there since is refused
  there ("not the lane your pointer binds") and `close` then drops the pointer here. `status` lists the pointers, one
  forwarded `status` per machine.
- The assignment record stays on the lane's machine, the caller's cursor on the caller's (interface 2, stage 13 B7): a
  forwarded wait or watch names its caller there (`--as`: its terminal here, else its own `--as`; never a pane
  variable of that machine) and carries that caller's cursor of the lane, kept here beside the pointer
  (`<lane>/.meta/cursor-<caller>`, removed with the pointer). There it judges by the lane's record and that cursor;
  once it handed the outcome over it writes the record's `delivered` and `failure` there (so `status` there reads
  them) and sends the new cursor back, which the coordinator writes here only after it delivered the outcome itself.
  `lane reroute` runs only on the coordinator's machine (there it is refused, naming that machine) and, for a lane on
  another machine, still reads the quota failure from the event log here, not that record, until the ledger retires. A
  connection lost in between leaves the cursor here as it was: the re-armed wait gives the result again, marked as
  delivered before (a duplicate, never a loss). The shared `default` caller keeps no cursor and replays.
- The legacy delivery records (`.sent`, `.events`, `.seen`, `.pid`, `.watch`; the only ones for a lane there with no
  assignment record) of a forwarded command live in a scratch directory seeded with the caller's (its send marker,
  the tail of its event log), so a forwarded wait or watch never advances that machine's own; the trailer sends back
  the changes, which the coordinator applies only after it delivered the outcome (an outcome not delivered leaves
  them as they were).
  A wait or watch there runs held: its SSH session's stdin stays open, and it ends when the coordinator's side goes
  (EOF, or ssh's keepalives about a minute after a dropped network). While it runs, the lane's `.meta/remote-pid` there names it,
  so that machine's laneguard and `status` count the lane as armed. A watch over lanes on several machines runs one
  forwarded watch per machine (and this machine's lanes in a local one); the first outcome ends the others.
- The coordinator's wakers stay on its machine: a Claude Code background command's exit, Pi's tool, Codex's `codex
  queue`, a Herdr notification. A forwarded wait's outcome wakes a Codex thread here, never there.
- Parentage: a coordinator lane's start carries its name, machine, depth and generation; the child's record there
  names its parent, and that machine's `LANE_MAX_DEPTH` applies. The parent sees the child in its `status`, wakes for
  its question or alert checkpoints, and `close --cascade` closes it on its machine.
- Interface number. `lane forwarded --interface N` refuses before anything when N is not its own, naming the machine to
  sync (interface 2 since stage 13 B7: a machine on 1 judged a forwarded wait by the caller's send marker alone and
  sends back no cursor, so either side refuses the other: the cutover below); an older `lane` there (no `forwarded`) is named as predating forwarding, and an older coordinator's `lane
  remote` call is answered with protocol 7, which it does not speak, so it stops naming the machine to sync. Sync every
  machine's mux component (`installer/sync.py install --yes --skip-dependency-install`) before starting or reading
  remote lanes again.
- Failures are told apart: an SSH failure (exit 255) is "not reachable over SSH", a login zsh without `lane` (exit 127)
  is "no lane on its PATH" (sync it), a missing zsh is "zsh is not installed" with the fix. Every forwarded command is
  bounded (`LANE_FORWARD_TIMEOUT_S`, default 300 s; a wait or watch at its own timeout plus 120 s). An unreachable
  machine during a wait ends that wait with the error and the re-arm command; the lane itself is not touched.
- Questions and blockers reach the coordinator like local ones: a dialog wakes the wait as `blocked`, a `RESULT:
  BLOCKED` question ends it, and the laneguard plugin on the lane's machine notifies a blocked lane nobody waits on (a
  fresh result is not its to announce: the delivery record is the coordinator's). Herdr forwards a saved machine's notifications, agent states and workspaces to the coordinator's TUI
  even in the background, so the user never has to watch a remote pane.
- Every saved machine needs zsh; nothing falls back to another shell. Where SSH works but zsh is missing (umbrelOS drops
  it on every OS update), the login shell's exit 127 triggers one plain `sh -c 'command -v zsh'` probe, and the call
  says "zsh is not installed" with the fix (install zsh there; on umbrelOS after every OS update: `sudo apt-get install
  -y zsh`).
- `mux-service start|restart|stop|list --machine <label>` (on Herdr, `herdr-service`) runs the whole command on that
  machine's herdr-service over SSH (on Rex, the Rex host's `mux-service`, [Rex service](mux.md#rex-service)): the tab is
  owned there, records live there, the waits use that server's events, `start` defaults to the project workspace there.
  Exit and closed-pane notifications show on that machine's server and name `restart <name> --machine <label>`.

## Cutover

A protocol change (a new forwarding interface, a changed record) reaches every machine at once, so no new remote lane
may be allocated while the machines are synced:

1. `lane remote pause "<reason>"` on every participating machine: every coordinator machine (one that starts remote
   lanes) and every remote target (one that only receives them). It writes a marker in that machine's lane state
   directory (`.remote-pause/pause.json`: the reason, who paused, the machine and the coordinator pane or lane, and the
   time). While it holds, `lane start --machine M` there is refused before any SSH, and a start another machine
   forwards there is refused there before any login, worktree or pane. A pause has no expiry; `lane status` shows a
   one-line note while it holds, `lane remote status [--json]` prints it. A marker that is there but cannot be read
   (its permissions, a broken link, a damaged file) is a pause too, naming the problem: only a missing one is not.
   On the first cutover from a version without the pause, a machine refuses on its own marker only once it runs this
   version: pause the coordinators first, they refuse before anything crosses SSH.
2. Drain or close the remote lanes: commands on lanes that already exist (`read`, `result`, `send`, `wait`, `watch`,
   `close`, `status`) are never refused, nor are local starts.
3. Sync every machine (`python3 installer/sync.py install --yes --skip-dependency-install`, or the post-merge
   `forge_task.py finish` runs on every saved Rex host and Herdr machine), and check that each one's sync succeeded
   (`forge_task.py finish` reports each machine) before resuming any.
4. `lane remote resume` on every machine you paused.
5. Run the cutover test: the change's own live check across the machines, now that remote starts are allowed again.
   A live check that must run while the machines are still paused uses its own state directory (`XDG_STATE_HOME`)
   on each machine, never the real one, where the pause refuses it.

`lane remote` was the retired wire command of mirrored lanes (protocol 6): a call of it always names one of its own
ops and `--protocol` (none of them pause, resume or status), so it is still answered with protocol 7.

### From mirrored lanes

Before #220 a remote lane's start record stayed on the coordinator (naming the machine) and the lane's machine kept a
mirror (`<lane>.mirror`). Close such lanes before syncing. A start record from before (it names a `machine`) is no
longer driven: `close`, `watch` and `status` name its machine and say to close it there by hand (its pane, then the
leftover `<lane>.mirror` there); its `<lane>.released` evidence on the coordinator stays legacy for `prune`.

## Lane directories: prune

A lane's directory, `<state dir>/<lane>/` (put files, briefs, `--new-result`
files, and in `.meta/` everything the engine keeps about the lane: its start record `lane.json`, its `log`,
`checkpoints` and `session`, its pid markers, a forwarded lane's pointer `forward.json`, its assignment record
`assignment.json` and its reserved result names `reserved/`; stage 13, #234), outlives its lane, so released ones pile up (gigabytes and
hundreds of directories on a busy coordinator). Cleanup is per machine: explicit with
`lane prune`, and automatic at most once a day (below);
`start` and `close` never scan a directory themselves. A bare pane's assignment record sits in
`<state dir>/.pane/` and the machine's usage log in `<state dir>/events.jsonl` (bounded: one rotation to
`events.jsonl.1`); prune never removes the usage log, its rotation or its rotation lock (stage 13, #234: `send`
writes the record, the wait engine moves onto it in a later step). A flat `<lane>.lane` or `<lane>.forward` of the
layout before one directory per lane is never read: `lane status` names it and `lane start` refuses its name; close
that lane with the previous version, or remove the file.

- `lane prune --dry-run [--days N] [--json]` lists every directory with its
  state: `active` (a `.meta/lane.json` record or a `.meta/forward.json` pointer exists, an empty
  start reservation included: existence, not JSON), `released` (positive
  release evidence), `legacy` (no evidence: listed, never removed),
  `symlink` (never followed) and `quarantine` (left by an interrupted prune),
  and why `prune` would or would not remove it (JSON: a `dirs` list with
  `state`, `prunable`, `reason`, `generation`). Read-only, also on a lane's
  machine: it writes nothing and only lstats inside a directory. Removed in
  #138: `lane inventory`.
- `lane prune [--days N] [--dry-run] [--json]` removes a directory only
  when all hold: `<lane>.released` is a regular file for this lane naming
  this machine (`machine: null`; a marker from before #220 on a coordinator
  names the lane's machine, where its directory is); no start record or pointer
  of that name; no live wait armed on it (a pid marker in its `.meta/`);
  no start record, pointer, delivery record or live wait of another lane
  names a path inside it (a writer's cwd, a `--until-file`, a
  progress file an older send recorded, a brief); the name was not started again after the
  release (its event log here); and no file or directory in it (outside its `.meta/`, which its close and later
  commands on the name still write) is newer than
  `--days` (default `LANE_PRUNE_DAYS`, 14) or was written after the
  release (the scan stops at the first one). `--dry-run` lists the verdicts
  without removing anything. `--days` must be finite and not negative. `prune`
  sizes only what it removes (or would), so its summary and JSON carry no total.
- A marker counts only when it is a regular file (not a link) holding
  `v: 1` (an integer), this lane's name, a non-empty generation, a finite
  `released_at` not in the future and an explicit `machine: null`; anything
  else leaves the directory legacy. A later start of the name counts when it
  names another generation (its event time decides only for a start without
  one).
- Seen references differ per machine. On a coordinator prune reads every
  lane's start record, pointer, delivery record (`.sent`: `--until-file`,
  an older send's progress file) and the lanes' briefs. On a lane's machine a forwarded lane's start record is there,
  its delivery record is the coordinator's: prune sees its record (a lane's cwd) and the pid files of live forwarded
  waits, not a result file only the coordinator's send marker names. Such cross-lane paths inside another lane's
  directory are unusual (a lane's own files are in its own, active directory); keep them out of released directories,
  or prune on that machine with `--dry-run` first.
- Concurrency: verdicts from flat state are collected under the records lock;
  the recursive scan and the delete run outside it. Before removing, prune
  rechecks the evidence (same generation and time), the records and the
  references under the lock and renames the directory to a hidden
  `.prune-<lane>-<token>` beside it, scans it again (a `put` that landed in
  between moves it back, or keeps it there when the name was recreated) and
  only then deletes it. A `put` after the rename creates a fresh directory,
  which the evidence no longer covers. Symlinks are removed, never followed;
  read-only files and directories are made writable inside the quarantined
  tree only. Refused inside a lane, except `--dry-run`.
- Release evidence: `close` writes `<lane>.released` where the lane ran, for a
  completed, generation-stamped lane: a forwarded `close` writes it on the lane's
  machine, where its directory is. A start's rollback never writes it. `start` and `close` keep a marker
  while its lane directory exists (their flat prune skips it). Directories
  from before the marker existed stay legacy: `prune --dry-run` lists them; remove one
  by hand only after checking it, or leave it.
- Automatic prune. After `close` released a lane (a
  close-on-done too, a forwarded close on the lane's machine), lane reads `LANE_AUTO_PRUNE` and the mtime
  of `<state dir>/.auto-prune/stamp`; when no run happened in the last 24
  hours (or the stamp is dated more than an hour ahead), it starts one in the
  background, detached through a `/bin/sh` that exits at once (its own
  session, no descriptor of the caller: an SSH channel returns), and goes on.
  The run takes a nonblocking lock (`.auto-prune/lock`; a second run exits),
  checks the stamp again and touches it (an attempt counts: a failing run is
  not retried on every close), then removes exactly what `lane prune`
  would: the same survey, scan, recheck, quarantine and rescan, with the
  cutoff `LANE_PRUNE_DAYS` (default 14; a value that is not a finite
  number of at least one day skips the run). Legacy directories (no release
  evidence) stay listed only. Each run appends one line to
  `.auto-prune/log` (the last 200 kept): what it removed with sizes, what it
  kept by state, any directory left in quarantine. `LANE_AUTO_PRUNE=0`
  (or `false`, `no`, `off`) turns it off; the explicit commands stay.
- Why this trigger: a release is when a directory can become prunable, and the hot paths pay one `stat`, never a
  scan; once a day bounds the cost however many lanes close.

## Clones, worktrees, authority and memory

- Clones live where each machine keeps sources, `$SOURCES_ROOT/<owner>/<repo>`
  with Worktrunk worktrees as siblings (`<repo>.<branch>`). Every zsh exports
  `SOURCES_ROOT` (`env.zsh`): `~/Sources` unless the machine's
  `~/.config/zsh/secrets.zsh` sets it (for example to a separate source
  volume). Expand it on the target, never from the
  coordinator's value. `lane start <name> --machine <label> --cwd <repo there>
  --wt-branch <type>/<slug>` creates the lane's worktree on that machine itself
  ([many lanes](orchestration-coordination.md#many-lanes-local-or-remote)); by hand, the coordinator runs
  `ssh <target> 'zsh -lc "cd \$SOURCES_ROOT/<owner>/<repo> && git fetch -q && wt switch --create <branch> --base origin/main --no-cd"'`
  (the `\$` keeps the target's login shell from expanding it before `env.zsh`
  has run), and the brief names the machine and that path. The brief and result
  files live on that machine under `~/.local/state/lane/<lane>/`
  (written there, for example through the same SSH), never in its home or a
  checkout.
- Their default branches catch up without a timer: `lane
  start` fast-forwards the lane's checkout ([fresh main](orchestration-coordination.md#startup-steps)); `forge-task
  finish`, after its own fast-forward, reads the saved machines
  afresh ([the saved machine list](orchestration.md#the-saved-machine-list-rex-hosts-and-herdr-machines);
  none is normal and prints nothing) and,
  in parallel, asks each enabled saved machine over SSH (`ssh -o
  BatchMode=yes -o ConnectTimeout=5 <target> zsh -lc …`, bounded) for its
  checkouts whose normalized origin is the repository's, under that machine's
  own `$SOURCES_ROOT/*/*` and at the coordinator checkout's path if it exists there
  (paths are never mapped between machines). It runs `git-ff-default` on them
  (a checkout in use there, by a lane, a service, a Herdr pane or a Rex block, is skipped
  per [fresh main](orchestration-coordination.md#startup-steps)) and prints one `Machine  <label>: …` line each, skipped with the reason when
  the machine is disabled, unreachable, has no checkout or no `git-ff-default`;
  it never fails the finish. Interactive shells on any machine fast-forward a
  primary checkout on entering it (README, shell notes).
- A remote lane has only what that machine has: its logins, keys, `gh` and Git
  identity. Secrets, kubeconfigs or tokens never travel in a brief or a pane.
- One writer per worktree and per external system or app holds across machines:
  two lanes on different machines never write the same branch, database or app.
- Delegation stays non-nested: a remote lane never delegates, and its machine's
  multiplexer is not a second coordinator.
- Engram project memory is one per repository across machines: keyed by its
  origin and synced through its configured remote
  ([Engram across machines](pi-engram-memory.md#across-machines)). A remote lane
  reads it; durable findings still go in its result file and the coordinator
  saves them, so one writer decides what is kept.

## Limits

Validated with a macOS coordinator and Linux lanes (Manjaro); other Linux
distributions are untested. A machine that sleeps or drops off the network
during a wait ends that wait (re-arm once it is back); a lane on a laptop needs
its suspend targets masked. A forwarded wait stops when its SSH session ends (at once on EOF, about a minute after a
dropped network), never later than its own timeout. A Herdr machine's non-default saved session is not carried by
forwarding: the lane opens on the target's own server.
