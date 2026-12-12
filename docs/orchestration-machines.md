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
   `lane` and `mux-service` reach the machine's own helpers over plain SSH
   (their short calls over a shared master connection; nothing to set up).
4. Run its bootstrap so the `mux` component (`lane`, `lane-heavy`,
   `mux-service`, `mux-job`, the lane engine and the guard), the `herdr`
   component (`herdr-lane`, `herdr-service`, `herdr-heavy`, the event client and
   both plugins) and, on a Linux Rex host, the pinned `rex` binary match the
   coordinator's checkout; the bootstrap links the Herdr plugins when the remote
   server runs. `python3 scripts/check_machines.py`
   (the machine report, an ops tool outside the gate) reports every saved
   machine against origin/main: reachability, every pin for its platform and
   arch and Pi's Node, the installed commit, whether the files origin/main's own
   manifest installs on its platform match origin/main (sync roots, helpers,
   agent-memory, skills and contracts; an opt-in component's files and signing
   key, such as `~/.gemini/GEMINI.md`, only where its install record lists it;
   a machine with a pinned selection, `bootstrap.py install --pin-selection` in
   docs/bootstrap.md, against that selection and its record only: no default
   it did not select, no pin of a tool its record does not list, no login or
   signing key of a harness it did not select, and it is never another
   machine's peer for the pinned tools comparison),
   the managed part of `~/.claude/settings.json` (names and states only;
   docs/claude-code.md), names-only secrets and keys (the names
   `secrets.zsh` exports against `zsh/.config/zsh/secrets.zsh.example` plus that
   machine's optional, untracked `~/.config/zsh/secrets.names.local`: one NAME
   per line, `#` comments, never a value, for names only that machine needs,
   such as a project's database URI), old
   bootstrap backups left in the home root (`~/.dotfiles-prestow-*`,
   `~/.dotfiles-backups`, by name), and its herdr-heavy slots and lane budget. A missing,
   offline or stale machine is a warning with its remedy, never a failure.
5. Per-machine load: `export LANE_HEAVY_MAX=<n>` and
   `LANE_HEAVY_LANE_BUDGET=<n>` (or their `HERDR_HEAVY_*` names) in that machine's
   `~/.config/zsh/secrets.zsh` (machine-local, sourced by every shell, Herdr
   panes and the login zsh of `herdr-lane remote` included; an empty value means
   the default). herdr-heavy slots and the lane budget are per machine by design.

A plain SSH command (`ssh host cmd`) gets `~/.local/bin` on its PATH from
`zsh/.zshenv`, but loads neither `env.zsh` nor `secrets.zsh` (Homebrew, nvm,
uv, `SOURCES_ROOT`, the heavy-command settings): the helpers run their remote
side as `zsh -lc '…'`.

## How it works

- `lane start <name> --machine <label> --kind … --cwd <path there>`
  checks the CLI's login and the cwd on that machine (`herdr-lane remote
  preflight` over SSH), opens the lane without focus in the workspace there
  labeled like the coordinator's own (created when missing, so a project's lanes
  group together; its first tab hosts the lane), and records the machine, SSH
  target and Herdr session in the lane's record on the coordinator's machine.
  A startup dialog
  exits 3 with the `herdr --machine` command to read it. Fresh main runs there
  (`herdr-lane remote fresh`), and the lane repository's origin for the Claude
  trust rule (Claude's dialog, agy's session trust) is read there (`herdr-lane
  remote origin`); the trust check itself uses the coordinator's Claude config.
  An agy lane's saved trust is forgotten there, by the guarded close. An older herdr-lane there, without those
  ops, gives "fresh main skipped on <machine>" and an unanswered trust dialog
  (exit 3) until the herdr component is synced there.
- Direct Herdr calls for `send`, `wait`, `status` and pane reads use
  `herdr --machine <label>` (Herdr's own API forwarding); peer-side ops run
  over SSH. Unlike ordinary observation, start and close pin the SSH target and
  explicit Herdr session for pane actions. Nothing runs `ps` on a remote PID:
  the only local processes are the coordinator's waits.
- The wait stays on the coordinator's machine, so its wakers are unchanged: a
  Claude Code background command's exit, Pi's tool, Codex's `codex queue` or a
  Herdr notification, all on the coordinator's machine.
- Result files live on the lane's machine. `send` takes its marker (time and
  digest) from that machine's clock and file (`herdr-lane remote stat`), so clock
  skew never counts an old result. `--until-file` runs one bounded watch there
  (`herdr-lane remote watch` over one SSH session, on that server's event bus,
  with the same error and idle rules); the coordinator's side only waits for it.
  When the line is there, the file is copied to
  `~/.local/state/herdr-lane/<lane>.result.md` and the message names the copy.
  The SSH session keeps the remote watch's stdin open: when the waiting
  coordinator goes away (a replaced wait), the remote side sees EOF within 10 s
  and stops.
- `herdr-lane remote` speaks a versioned protocol (`REMOTE_PROTOCOL`); a
  mismatch is refused, naming the machine
  whose herdr component to sync, before anything is done there. After an
  upgrade that bumps it, sync every machine before starting or reading remote
  lanes again.

## Remote call budget

Each SSH call to the lane's machine costs a connection plus, in a login shell,
its startup (`zsh -lc`). The short calls share one master
connection per machine (`ControlMaster=auto` on `%C`, `ControlPersist` 60 s),
so a run of them pays one handshake: a start's 10 calls cost one connection
(about half the start's time on a local network), and a later call within 60 s
none. The held streams (`remote watch`, `remote
lanes`, `herdr-service --machine`) keep a connection of their own
(`ControlMaster=no`, `ControlPath=none`): a master's end never cuts a wait,
and a wait never takes one of its sessions. Closing the coordinator's side
still ends the remote watcher. Policy, socket directory and limits:
[docs/mux.md](mux.md#ssh-to-a-lanes-machine-controlmaster). The budget
(calls; handshakes are one per machine per 60 s):

- `start`: 10 SSH calls (15 before): `preflight` (it also answers the
  `version` fields, herdr-heavy's report and the machine's herdr path), the
  existing-agent check, the workspace list, `fresh`, the tab, its pane name,
  the mirror `record`, one pane run (the lane marker and the harness defaults
  in one `export`), the agent start and the model line. A `--wt-branch` start
  adds `worktree`, a trust dialog its screen reads and key presses; when other lanes of this
  coordinator are recorded on that machine, the load and one-writer checks
  each add a pane list (none without them).
- `status`: one `status-batch` per lane machine (herdr-heavy's report and each
  shown lane's result, checkpoints and own job), instead of `heavy` plus a
  `result`, `checkpoints` and `job` call per lane. Herdr's own reads (`herdr
  --machine`: pane list, agent state, screen) are unchanged.
- A wait that finds the result already there reads it twice (its line, then
  its text for the local copy); a wait ended by the remote watch reads it once.

Which calls skip the login shell: only the direct Herdr CLI calls on the
pinned route of `start` (and a legacy close's pane actions), run by the
absolute herdr path the machine's `preflight` reported; the Herdr CLI needs
neither the login PATH (`~/.local/bin`) nor `~/.config/zsh/secrets.zsh`.
Every `herdr-lane remote` op keeps `zsh -lc`: `preflight` (the harness login
check), `fresh` and `worktree` (git fetch credentials), `record` and
`close-mirror` (harness trust files, Herdr on PATH), `status-batch` and
`heavy` (`HERDR_HEAVY_LANE_BUDGET` lives in secrets.zsh) and the rest
(herdr-lane itself and the Herdr it calls are on the login PATH only). A
machine whose preflight reports no herdr path (an older copy) gets every call
in a login shell, and its `version` and `heavy` asked on their own; a copy
that refuses `status-batch` gets the per-lane calls, with the same rows.

Every saved machine therefore needs zsh; nothing falls back to another shell,
since the login PATH and `secrets.zsh` come from it. On a machine where SSH
works but zsh is missing (umbrelOS drops it on every OS update), the login
shell's exit 127 triggers one plain `sh -c 'command -v zsh'` probe, and
`herdr-lane`/`lane --machine`, `mux-service`/`herdr-service --machine`,
`check_all.py --machine` and the machine report say "zsh is not installed"
with the fix (install zsh there; on umbrelOS after every OS update: `sudo
apt-get install -y zsh`) instead of a generic exit 127; an SSH failure (255)
stays "not reachable over SSH".
- `start` also writes `<lane>.mirror` on the lane's machine with the pane,
  generation, session and coordinator metadata. On a current peer, `close`
  matches that mirror and holds a peer name claim before it waits for or
  closes the pane. It then removes the matching mirror and peer checkpoints.
  Remote watches write `<lane>.remote-pid` there and keep the result file and
  send marker in the mirror for laneguard.
- Checkpoints live on the lane's machine too: `send` counts them there
  (`herdr-lane remote checkpoints`) before the prompt goes in, and the remote
  watch reads them, now also for a wait without `--until-file`. A herdr-lane
  there that predates the `checkpoints` op (it refuses it, like `origin` and
  `fresh`) is waited on without checkpoints, and the outcome says to sync it.
- Questions and blockers reach the coordinator like local ones: a dialog wakes
  the wait as `blocked`, a `RESULT: BLOCKED` question ends it with the copy, and
  the laneguard plugin on the lane's machine notifies a blocked lane, or a fresh
  result, nobody waits on (through the mirror record). Herdr forwards a saved machine's notifications, agent states and
  workspaces to the coordinator's TUI even in the background (verified live), so
  the user never has to watch a remote pane; selecting the machine's workspace
  shows the lanes' tabs.
- An unreachable machine during a wait ends it with the SSH error and the
  re-arm command; the lane itself is not touched and may still work. `status`
  lists such a lane as unknown, `send` refuses before submitting anything.
- `mux-service start|restart|stop|list --machine <label>` (on Herdr,
  `herdr-service`) runs the whole command on that machine's herdr-service over SSH
  (on Rex, the Rex host's `mux-service`, [Rex service](mux.md#rex-service)): the tab is owned there,
  records live there, the waits use that server's events, `start` defaults to
  the project workspace there (its first idle shell is closed once the service
  runs). Exit and closed-pane notifications show on that machine's Herdr
  server, which forwards them, and name `restart <name> --machine <label>`.

## Remote release, mixed versions and recovery

- Close lanes before upgrading and sync both machines before starting more.
  The protocol stays at 2; `remote version` advertises guarded close and its
  explicit-session form. A current coordinator can close by recorded pane and
  ask for a separate release on a pre-guarded peer, but cannot follow a moved
  pane there or get generation proof. A current coordinator refuses new
  starts on a guarded peer that cannot verify the session. For a legacy
  coordinator record without a session, automatic close requires the same
  saved SSH target and explicit `default` session; a different or missing
  route is refused. `--take-over` changes only who can request close.
- A lane's mux-jobs live on its machine: a peer whose `remote
  version` says `lane_jobs` refuses the close there while one runs (or stops
  them with `--stop-jobs`) and files them before releasing the mirror; with a
  peer that predates it the close goes on as before and says the jobs there
  were left as they are. An additive capability, like `rex_mirror`: no
  protocol bump.
- A successful current close can write `<lane>.released` on the coordinator
  for a completed, generation-stamped start (remote: requires a matching
  guarded reply for that generation and pinned session). An older peer's
  `released: true`, a legacy timestamp-only close, and an absence check are
  not this evidence. A guarded close (`close-mirror`) that closes the pane
  and releases a generation-stamped mirror writes the same marker on the
  lane's machine (`machine: null`, `mirror: true`), where the lane's
  directory is, only when the coordinator attests the start was confirmed
  (`"confirmed": true` in its payload). Treat the marker only as evidence for its exact lane
  generation: `lane prune` uses it, with its own checks, to remove that
  lane's directory in the state directory, and it is no authorization to
  remove a worktree, a result outside the state directory or any other
  resource. Never create or update a marker by hand.
- If SSH loses the reply, retry `lane close <name>` on the coordinator.
  For a generation-stamped record with a pinned session, a missing mirror
  triggers **read-only** checks on that session under the peer name claim:
  no agent by that name, no recorded pane and no pane bearing the lane label.
  If those checks succeed, close removes only the matching coordinator start
  record, exits nonzero, and logs `released: false`; it did not witness the
  close or mirror removal and writes no marker. A foreign or unreadable
  mirror, live or ambiguous pane, or failed query leaves the record in place.
- An old coordinator may close a legacy pane and discard its `.lane` even
  though its pane-only release was refused by the new peer. A mirror with
  `started` must match that timestamp; one with `generation` is never
  released by a timestamp or pane ID alone. An unstamped mirror cannot tell
  the peer which session hosted it, so reuse of that name fails closed.
  For operator recovery, pause operations for that name on both hosts. On
  the peer, identify the exact `<lane>.mirror` (lane, coordinator host and
  pane ID) under `${XDG_STATE_HOME:-$HOME/.local/state}/herdr-lane`; verify it
  is the legacy mirror (numeric `started`, no `generation` or `session`) and
  the original coordinator no longer has its start record. Establish the
  original session from independent start-time evidence, not today's machine
  mapping. On the peer, `herdr --session <original> agent get <name>` must
  return `agent_not_found`, and `herdr --session <original> pane list` must
  succeed with neither the pane ID nor the lane label present. If you cannot
  rule out a moved or relabeled surviving pane, leave the mirror and use a
  different name. Recheck the mirror has not changed before acting.
  Only if the route is known to have been `default`, use the exact legacy
  identity on the peer (replace the name, pane ID and timestamp):

  ```sh
  herdr-lane remote release --protocol 2 --lane fix-example --pane w1:p2 \
    --data '{"started": 1773520000.25, "session": "default"}'
  ```

  Require `released: true`. This removes the matching legacy mirror and its
  checkpoints, not a pane. For a verified non-default route there is no safe
  legacy RPC: an authorized operator with writers paused may move just that
  stale `.mirror` to a uniquely named backup outside the state directory,
  leaving the other files alone. If the route or identity is uncertain, do
  not release, rename or edit the mirror and do not synthesize a marker.

## Lane directories: inventory and prune

A lane's directory, `<state dir>/<lane>/` (put files, briefs, `--new-result`
files), outlives its lane, so released ones pile up (gigabytes and hundreds of
directories on a busy coordinator). Cleanup is per machine: explicit with
`lane prune`, and automatic at most once a day (below);
`start` and `close` never scan a directory themselves.

- `lane inventory [--days N] [--json]` lists every directory with its
  size and state: `active` (a `.lane` or `.mirror` record exists, an empty
  start reservation included: existence, not JSON), `released` (positive
  release evidence), `legacy` (no evidence: listed, never removed),
  `symlink` (never followed) and `quarantine` (left by an interrupted prune),
  and why `prune` would or would not remove it. Read-only: it writes nothing
  and only lstats inside a directory.
- `lane prune [--days N] [--dry-run] [--json]` removes a directory only
  when all hold: `<lane>.released` is a regular file for this lane naming
  this machine (`machine: null`; a remote lane's marker on its coordinator
  names the lane's machine, where its directory is); no `.lane` or `.mirror`
  of that name; no live wait armed on it (`.pid`, `.watch`, `.remote-pid`);
  no start or mirror record, delivery record or live wait of another lane
  names a path inside it (a writer's cwd, a `--until-file`, a
  `--checkpoint-file`, a brief); the name was not started again after the
  release (its event log here); and no file or directory in it is newer than
  `--days` (default `HERDR_LANE_PRUNE_DAYS`, 14) or was written after the
  release (the scan stops at the first one). `--dry-run` lists the verdicts
  without removing anything. `--days` must be finite and not negative. Only
  `inventory` sizes every directory and prints a total; `prune` sizes only
  what it removes (or would), so its summary and JSON carry no total.
- A marker counts only when it is a regular file (not a link) holding
  `v: 1` (an integer), this lane's name, a non-empty generation, a finite
  `released_at` not in the future and an explicit `machine: null`; anything
  else leaves the directory legacy. A later start of the name counts when it
  names another generation (its event time decides only for a start without
  one).
- Seen references differ per machine. On a coordinator prune reads every
  lane's start record, delivery record (`.sent`: `--until-file`,
  `--checkpoint-file`) and the lanes' briefs. On a lane's machine there is no
  `.sent` and no brief record: prune sees the mirror records (a lane's cwd,
  the result file of a running wait) and the pid files of live remote waits, not
  another remote lane's `--checkpoint-file` or a brief path that no wait
  names yet. Such cross-lane paths inside another lane's directory are
  unusual (a lane's own files are in its own, active directory); keep them
  out of released directories, or prune on that machine with `--dry-run`
  first.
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
- Release evidence: `close` writes `<lane>.released` on the coordinator for a
  completed, generation-stamped local lane. The lane's machine writes it only
  in a guarded `close-mirror` that closed the pane itself and released a
  generation-stamped mirror, and only when the coordinator's payload says
  `"confirmed": true` (a confirmed start). `remote release` (a start's
  rollback, or an older coordinator that closed the pane itself) never writes
  it, and a missing field means no evidence. `start` and `close` keep a marker
  while its lane directory exists (their flat prune skips it). Directories
  from before the marker existed stay legacy: inventory shows them; remove one
  by hand only after checking it, or leave it.
- Mixed versions. An older coordinator with a newer lane machine: the older
  coordinator never sends `"confirmed"` (and one that predates `close-mirror`
  uses `remote release`), so the lane machine writes no marker and the
  directory there stays legacy. A newer coordinator with an older lane
  machine: the older machine ignores `"confirmed"` and writes no marker, so
  its directories stay legacy too; the coordinator's own marker names that
  machine and never makes a same-named local directory prunable. Neither
  mix can produce false evidence; both reclaim nothing until both sides run
  this version.
- Automatic prune. After `close` released a lane (a
  close-on-done too) and, on a lane's machine, after a guarded `close-mirror`
  released its mirror, herdr-lane reads `HERDR_LANE_AUTO_PRUNE` and the mtime
  of `<state dir>/.auto-prune/stamp`; when no run happened in the last 24
  hours (or the stamp is dated more than an hour ahead), it starts one in the
  background, detached through a `/bin/sh` that exits at once (its own
  session, no descriptor of the caller: an SSH channel returns), and goes on.
  The run takes a nonblocking lock (`.auto-prune/lock`; a second run exits),
  checks the stamp again and touches it (an attempt counts: a failing run is
  not retried on every close), then removes exactly what `lane prune`
  would: the same survey, scan, recheck, quarantine and rescan, with the
  cutoff `HERDR_LANE_PRUNE_DAYS` (default 14; a value that is not a finite
  number of at least one day skips the run). Legacy directories (no release
  evidence) stay inventory-only. Each run appends one line to
  `.auto-prune/log` (the last 200 kept): what it removed with sizes, what it
  kept by state, any directory left in quarantine. `HERDR_LANE_AUTO_PRUNE=0`
  (or `false`, `no`, `off`) turns it off; the explicit commands stay.
- Why this trigger: a release is when a directory can become prunable, and a
  machine with no closes accumulates nothing new to reclaim; the hot paths
  pay one `stat` (40 to 70 µs measured), never a scan; once a day bounds the
  cost however many lanes close. Measured on Linux (16 cores) before enabling,
  on a synthetic state of 200 released directories (9 files each) and 100
  legacy ones: the run removed the 200 and kept the 100 legacy in 0.7 s on
  tmpfs (14 MB, `AutoPruneTests` prints it), 1.2 s on ext4 (15.6 MB) and
  1.1 s on ext4 with a 1 MB file in each (216 MB); a full `inventory` of the
  same state took under 0.1 s. A busy coordinator's real state has about
  as many entries; size changes the cost little
  (unlink, not read).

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
  files live on that machine under `~/.local/state/herdr-lane/<lane>/`
  (written there, for example through the same SSH), never in its home or a
  checkout.
- Their default branches catch up without a timer: `herdr-lane
  start` fast-forwards the lane's checkout ([fresh main](orchestration-coordination.md)); `forge-task
  finish`, after its own fast-forward, reads the saved machines
  afresh ([the saved machine list](orchestration.md#the-saved-machine-list-rex-hosts-and-herdr-machines);
  none is normal and prints nothing) and,
  in parallel, asks each enabled saved machine over SSH (`ssh -o
  BatchMode=yes -o ConnectTimeout=5 <target> zsh -lc …`, bounded) for its
  checkouts whose normalized origin is the repository's, under that machine's
  own `$SOURCES_ROOT/*/*` and at the coordinator checkout's path if it exists there
  (paths are never mapped between machines). It runs `git-ff-default` on them
  (a checkout in use there, by a lane, a service, a Herdr pane or a Rex block, is skipped
  per [fresh main](orchestration-coordination.md)) and prints one `Machine  <label>: …` line each, skipped with the reason when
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
its suspend targets masked. A wait's remote side stops within 10 s of losing
its coordinator, never later than its own timeout.
