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
  another machine, reads the quota failure from that record there (one `status --json` there). A
  connection lost in between leaves the cursor here as it was: the re-armed wait gives the result again, marked as
  delivered before (a duplicate, never a loss). The shared `default` caller keeps no cursor and replays.
- A forwarded command keeps its wait markers (`pid`, `watch` and their `.replaced`) in a scratch directory, so a
  forwarded wait or watch never replaces that machine's own; its trailer sends back what it delivered (this caller's
  cursors), the lanes' identities and result paths and the quota markers it set, which the coordinator writes here only
  after it delivered the outcome itself (an outcome not delivered leaves them as they were).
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
  BLOCKED` question ends it, and the laneguard plugin on the lane's machine notifies a blocked lane nobody waits on and
  a fresh result nobody was given (the lane's assignment record is there), naming the coordinator's machine. Herdr forwards a saved machine's notifications, agent states and workspaces to the coordinator's TUI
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
leftover `<lane>.mirror` there).

## Lane directories: prune

A lane's directory, `<state dir>/<lane>/` (put files, briefs, `--new-result`
files, and in `.meta/` everything the engine keeps about the lane: its start record `lane.json`, its `log`,
`checkpoints` and `session`, its pid markers, a forwarded lane's pointer `forward.json`, its assignment record
`assignment.json` and its reserved result names `reserved/`; stage 13, #234) lives as long as its lane. A bare
pane's assignment record sits in `<state dir>/.pane/` and the machine's usage log in `<state dir>/events.jsonl`
(bounded: one rotation to `events.jsonl.1`). A flat `<lane>.lane` or `<lane>.forward` of the layout before one
directory per lane is never read: `lane status` names it and `lane start` refuses its name; close that lane with the
previous version, or remove the file.

- Archive: `close` moves the lane's directory, `.meta/` and its start record included, to
  `<state dir>/.archive/<lane>-<generation>/` (a time stamp for a record without a generation, `.2`, `.3` on a
  clash), under the records lock and the lane's claim (`.claims/<lane>.lock`, outside the directory, so the claim
  holds across the move). A later `start` of the name gets a fresh directory; the archive keeps the old one's files
  for reading: `lane result <lane>` of a closed lane names the archive and, when its result file was in the lane's
  directory, the archived file to pass to `--file`. A forwarded `close` archives on the lane's machine, where the
  directory is. If the move fails, close still releases the lane (its start record is removed) and says the
  directory stayed. A `wait --close-on-done` that closed the lane writes its outcome line (or its stop, when a
  signal ends it during close's prune) into the archive's log; nothing recreates the lane's directory after the
  move. A `wait` or `watch` whose lane another process closes meanwhile writes no more of that lane's log: its late
  lines go only into the directory it armed in while that is still the lane's, never into a recreated or reopened
  one. The archive must be a real directory: a link there (dangling or not) or a file is never followed nor
  replaced (close leaves the lane's directory in place and says so; prune refuses, exit 1).
- Bounded prune at close: after the release, the same `close` removes at most 20 archives older than
  `LANE_PRUNE_DAYS` (default 14; a value that is not a finite number of at least one day removes none), oldest
  first, and starts none after 2 seconds. Its message says how many it removed and which failed; nothing runs in
  the background.
- `lane prune [--days N] [--dry-run] [--json]` removes every archive older than `--days` (default
  `LANE_PRUNE_DAYS`) at once, with no count or time bound; `--dry-run` lists each archive and whether it would go
  (JSON: an `archives` list with `name`, `path`, `archived`, `prunable`, `reason`). `--days` must be finite and not
  negative. It works from any lane and never creates the state directory.
- An archive's age is its directory's mtime, which `close` sets just before it moves it to the archive. Before
  deleting one, prune locks it (a nonblocking `flock` on the directory, held until it is gone; the kernel drops it if
  that prune dies) and renames it to a hidden `.removing-<name>-<token>` in the archive (an atomic claim): two
  prunes never remove one twice, and another prune skips one being removed ("taken by another prune"). An
  interrupted removal (its lock gone) is finished by the next prune whatever its age. Symlinks are removed, never
  followed; read-only directories inside an archive are made writable first.
- Nothing else is removed: no lane's directory (live or left by an older version), the usage log, its rotation and
  lock, the machine-wide dot entries (`.claims/`, `.quota/`, `.remote-pause/`, `.pane/`) nor any other state file.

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
