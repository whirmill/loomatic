# Coordination procedure and limits

The mechanics behind the coordination rules of [the orchestration runbook](orchestration.md#coordination-procedure-and-limits):
how `lane` (`herdr-lane`) starts, feeds, waits on and closes lanes, and why.

Read the installed skill and the multiplexer's own (`rex` skill, `herdr --skill`)
before control, and require `REX_BLOCK` or `HERDR_ENV=1`. The mechanics below
are the lane engine's, shared by both backends; where a detail names Herdr
(panes, tabs, `herdr agent` calls, notifications), [lane on Rex](mux.md#lane-on-rex)
lists its Rex counterpart. `herdr-lane` is the same tool as `lane`. For routing by role (`lane start --role`, the machine's
routing table) and the cross-vendor review, quota and failure rules, see
[orchestration-routing.md](orchestration-routing.md).
Discover actual returned IDs and current CLI help. Each lane gets its own
task-owned tab in the coordinator's workspace, named after its branch slug, with
explicit workspace, cwd and --no-focus; never type into a user's live session.
Every root inside Herdr also names its own tab and pane
([naming](orchestration.md#naming-every-root-session)). Start the
chosen installed/authenticated harness natively and submit one bounded assignment.
`lane start` does the placement and start in one command: it checks the
target CLI's own login status (Pi with `--model` and `--no-refresh`), creates the
tab in the caller's workspace (found by agent session, not by the inheritable
`HERDR_PANE_ID`) with `--no-focus`, names the pane, starts the root with the
flags below and prints the model line from its screen. `lane close`
closes only panes that `start` recorded (`<lane>.lane`), refuses a working lane
(`--wait` first waits for it to stop, 10 min by default) and never closes
that tab. It also refuses a lane that still owns a running `mux-job`, naming
it (`--stop-jobs` stops it first), deletes the lane's done jobs and moves its
failed, stopped and gone ones whole into the lane's directory
(`<lane>/jobs/<name>/`, 0700) before the release, on the lane's machine
([mux.md](mux.md#mux-job)). It follows the agent name through layout moves when it can verify
the identity. Close local lanes from their original Herdr session: local
records do not pin a session.
`lane status` lists the caller's lanes, those whose recorded coordinator
is the caller's pane, plus the orphans of its workspace, marked `orphaned
(coordinator pane gone)` (`--all` lists every record, `--json`): pane, the
task branch a `--wt-branch` start recorded (`branch:`, JSON `branch`, read
from the record), Herdr state, armed wait, the last line of the
result file their last `--until-file` named (`result unread` when it is
fresh, no wait is armed and nothing told
it to the coordinator since the last send), the last outcome told (`told:`)
and what it was not told yet (`not told yet:`), both from the lane's delivery
record (below), and the last
logged event, which stands in for "idle since" because Herdr keeps no
state-change time. `close` likewise refuses a lane whose
coordinator pane is another live pane unless `--take-over`.

`status` flags the lanes that need the coordinator, local and remote alike
(added after a lane sat waiting unnoticed with `wait none`): a mark on
the row, a `warning:` line under it with the command to run, and a count at
the end (`--json`: `marks` and `warnings`). `[WAITING FOR INPUT]` is a
`blocked` lane (a dialog or question); `[NO WAIT ARMED]` is a `working` or
`blocked` lane with no `lane wait` on it, so nothing wakes the
coordinator when it ends or asks; `[IDLE, NO RESULT]` is a lane idle or done
since its last `send` with no fresh `RESULT:` line and no wait (it may ask in
prose, or wait on its own job). Inside a lane the marks stay and the warnings
do not. The laneguard plugin already notifies a `blocked` lane with no armed
wait and a fresh result nobody waits for; it does not notify a `working` lane
without a wait on the lane's own transitions, because every `send` is such a
lane for a moment between the prompt and the wait it arms: `status`, and the
refusal below, cover that case while the coordinator works, and laneguard tells
once when the coordinator stops with such lanes (below).

`lane read <lane> [--lines N]` prints the lane's recent screen (`herdr
agent read <lane> --source recent-unwrapped`) read where the lane runs: a remote
lane is read through `herdr-lane remote read` over SSH in a login zsh (plain
`herdr agent read` on the coordinator's machine answers `agent_not_found` for
it, and a login shell loads the remote's `env.zsh` and `secrets.zsh`); against an older
herdr-lane there it falls back to `herdr --machine <label> agent read`. A lane
whose agent lost its name is read by its recorded pane. It is read-only and
also runs inside a lane.

**Never background a lane command with `&`.** In Claude Code each `send` or
`wait` is its own background command (`run_in_background`), one per lane. A
foreground `send` or `wait` (Claude Code, Pi, Antigravity) run as `… &` inside
a compound shell command (`lane send a … & lane send b … & wait`)
refuses, exit 1, nothing sent: the harness wakes on the exit of the command it
runs, not of a job inside it, so such a wait wakes nobody when its lane ends,
or nobody at all once the shell is gone (three kickoffs sent that
way once left a lane waiting with no wait). `start` arms no wait and only warns on
stderr. Detection: a non-interactive bash, zsh or dash starts an asynchronous
list with SIGINT and SIGQUIT ignored (POSIX), and Python keeps that inherited
`SIG_IGN`; a plain command and Claude Code's `run_in_background` keep both at
their defaults (checked live on 2026-11-27). Limits: a job of an interactive
shell with job control (typed by hand) gets its own process group instead and
is not detected; `nohup`, `setsid` or a wrapper that resets the signals hides
it; a harness that starts every command with both ignored would be refused on
every wait, and `HERDR_LANE_ASYNC_OK=1` skips the check for it. A detached
Codex wait (`--thread`) wakes its thread itself and is not checked.

**zsh: pass optional flags as an array.** `${a:+--allow $a}` expands to one
word, `--allow merge`, in zsh (no word splitting of parameters), which
`lane start` rejects as an unknown argument. Build the arguments as an
array instead:

```zsh
args=(start fix-x --kind claude --cwd "$worktree")
[[ -n $allow ]] && args+=(--allow "$allow")
herdr-lane "${args[@]}"
```

Lanes cannot collide or act outside their role:

- **Unique names.** `start` refuses a name with a start record on the
  coordinator's machine (pick another, or `close` a finished lane first) or a
  live agent of that name on the target server, creates the record exclusively
  (`O_EXCL`), and a failed start removes only what it created. Records stay
  keyed by name: a remote lane's name is unique on the coordinator's machine
  too, so no machine prefix is needed.
- **Lane marker.** Before the root starts, `start` types
  `export LOOMATIC_LANE=<name> LOOMATIC_LANE_ALLOW=<caps>` into the lane's
  shell (`herdr pane run`), on local and remote lanes, so the harness and its
  hooks inherit it. `--allow cap1,cap2` takes `merge`, `forge-ready`,
  `forge-finish`, `push-mirror`, `push-force` and `kube-production` (unknown
  ones are refused) and the record keeps them; the hooks and the exec-time guard
  enforce them ([lane authority](orchestration.md#lane-authority)). The next line typed
  there sets up that guard (`lane_authority.py lane-env`, run by the guard on
  the lane's machine); a Rex lane's runner does the same before it runs the
  harness. Either refuses to start the harness when the guard cannot be set up
  (fail closed): the Herdr line exits the pane's shell, so the start fails with
  the pane gone and the cause named (the guard's error is in the lane's log on
  its machine), and the Rex runner exits 1 and logs why. The Herdr line evals
  only `lane-env`'s own `export` lines and requires the lane's shims after
  them, and a `--machine` peer whose preflight reports no guard, or a guard
  without `lane_env_checked` (a Herdr peer's older `lane-env`) or a runner
  without `guard_checked` (a Rex host's older lane runner), is refused before
  anything is created there (sync that machine first).
- **No orchestration from a lane.** `start`, `brief`, `send`, `wait`, `watch`,
  `allow`, `put`, `close`, `suspend`, `resume`, `ack`, a quota change and a
  real `prune` refuse when `LOOMATIC_LANE` is set or the caller's own pane is a
  recorded lane (labeled like it); `whoami`, `status` (its own lane only),
  `checkpoint`, `read`, `result`, `history`, `inventory`, `quota list` and
  `prune --dry-run` stay available. Friction against mistakes, not a security boundary.
- **Load.** Before creating anything, `start` prints the target machine's
  herdr-heavy line (here, or `herdr-lane remote heavy` there) and refuses when
  the 1-minute load is above the cores or the coordinator machine's live lanes
  there reach herdr-heavy's lane budget, unless `--force`. The budget is
  `int(cores / 1.5)` unless that machine sets `LANE_HEAVY_LANE_BUDGET` or `HERDR_HEAVY_LANE_BUDGET`; the load
  line says `budget N from <that variable>` when the override applies.
- **Bounded calls.** Every herdr call is bounded (its own `--timeout` plus
  `HERDR_LANE_CALL_S`, default 60 s, then `herdr_unresponsive`), and so is every
  remote op (the remote watch at its timeout plus 90 s): a wedged server ends a
  wait with the re-arm text instead of holding it, and its pid, forever.
- **Identity.** A harness restarted in the lane's recorded pane loses its agent
  name (Herdr clears it on exit); `send`, `wait` and the waits give an unnamed
  agent in that pane the lane's name back. Close checks without renaming.
  A wait follows a moved pane on
  any `pane.moved`, `pane.exited` or `pane.closed` event: the live payload
  (herdr 0.9.5) names the pane by its new ID (`data.pane.pane_id`) and the old
  one as `data.previous_pane_id`; within a workspace the ID stays.
- **Pid files and state.** A wait stopped by a signal (a replacement, Claude
  Code's TaskStop, SIGHUP, SIGINT) logs it and removes its pid file; a pid file
  counts only while it names a lane wait on that lane (a reused pid does
  not), and a stale one is removed. A normal close logs and removes the lane's
  checkpoints; `start` and `close` remove files of released lanes untouched for
  `HERDR_LANE_PRUNE_DAYS` (default 14), never a lane directory (`herdr-lane
  inventory` and `prune`, [lane directories](orchestration-machines.md#lane-directories-inventory-and-prune)). Delegated roots start in full access, directly in their task
worktree, so they never stop for a person: Claude `--permission-mode bypassPermissions` (bypass
warning pre-accepted by the managed settings), plus `--no-chrome` and, exported in the pane after
the lane marker, `ENABLE_CLAUDEAI_MCP_SERVERS=false CLAUDE_CODE_DISABLE_ARTIFACT=1
CLAUDE_CODE_SEND_FEEDBACK=0`, so a Claude lane never loads the Chrome integration, the claude.ai
connectors, the Artifact tool or Claude-drafted feedback whatever the user's defaults
([lean context](claude-code.md#lean-context), [lean tools](claude-code.md#lean-tools)), Codex
`--dangerously-bypass-approvals-and-sandbox --dangerously-bypass-hook-trust`
(embedded mode, plus the session's folder trust below), agy `--dangerously-skip-permissions
--settings '{"agentMode":""}'` ([Antigravity](antigravity.md#lanes)), Pi as configured (Pi 1.9.1's one-time Radius
intro, an overlay that reports idle and takes the prompt's Enter as a sign-in, is marked shown by the
managed Pi settings, see [Pi harness](pi-harness.md)). Scope still comes from the assignment. No paid smoke prompts, login
automation or fallback route beyond a role's declared one ([routing](orchestration-routing.md)), and no
trust automation beyond the rule below.

Two startup steps keep lanes from tripping on known cases:

- **Fresh main.** Before the root starts, `start` runs `git-ff-default <cwd>` on
  the lane's machine when that command exists: it fast-forwards the primary
  checkout of the lane's repository, only on its default branch and only with
  `merge --ff-only`, so the lane sees current `main` there. Its one line is printed (`fresh main: …`), or `fresh main
  skipped (git-ff-default not installed)`; it is bounded at 60 s (git-ff-default
  spends at most 45 s of it, so its own line names a slow step) and never
  fatal, and it is printed even when the start then exits 3. A checkout in use
  is left alone: `skipped (in use by lane X, service Y, pane Z)`
  when a live lane or service record, another Herdr pane or a Rex block
  (`rex ls --json`, then `rex block ls -s <session> --json` per session and each
  block's `pwd`; a Rex that does not answer is only a
  note) on that machine is in it. The caller never counts (its cwd and its own pane), so a coordinator
  standing in the primary checkout still gets fresh main when it starts a
  lane; `git-ff-default --force <path>` updates
  anyway when you know nobody reads it. So a read-only review never reads a
  primary checkout: it gets its own worktree at the pinned commit (`wt switch
  --create review/<slug> --base <sha> --no-cd`), which nothing moves. A branch
  someone else wrote (a colleague's or external PR, a third-party repository)
  is the exception: the review worktree sits at the default branch's commit and
  reads that branch as data (`git fetch`, `git diff <base>...<sha>`, `git show
  <sha>:<path>`, `git grep <pattern> <sha>`), and its code runs only when the
  brief says so. Checking it out would load its project hooks, MCP servers,
  instructions and skills into a full-access harness, and Claude Code shows no
  trust dialog in a worktree; a content check of the harness configuration was
  weighed and not adopted (instructions, skills and tests stay outside it). Your
  own and your lanes' branches keep the pinned worktree. `git-ff-default`
  is installed by the `git` component; `forge-task finish` runs it on each
  saved Rex host and Herdr machine after a merge ([clones](orchestration-machines.md#clones-worktrees-authority-and-memory)), and interactive shells run it on
  entering a primary checkout (README, shell notes), so checkouts stay current
  without a timer.
- **Claude workspace trust follows the coordinator**. Claude
  keys trust by the repository's main checkout, not the worktree (Claude Code
  2.1.332: `projectPathForConfig` resolves the canonical git root, and the trust
  check reads `projects[<that path>].hasTrustDialogAccepted`), so the
  coordinator's own worktree lanes never prompt; a lane on another machine, or
  in an untrusted clone, does. When `agent start` reports `agent_not_ready` for a
  Claude lane, `start` reads its screen. Only if it is the trust dialog
  ("Accessing workspace: … Is this a project you created or one you trust?",
  options `No, exit` then `Yes, I trust this folder`) and the coordinator's
  machine trusts a checkout (a `projects` key with `.git`, in `~/.claude.json`
  or `$CLAUDE_CONFIG_DIR/.claude.json`) whose origin, normalized like Engram's
  (`host/owner/repo`), equals the origin of the lane's `--cwd` read where the
  lane runs, it moves the cursor to the `Yes` row, confirms only once the
  cursor is seen there, waits for readiness and prints `workspace trust
  accepted: …` naming the trusted checkout. Only the `projects` keys and their
  `hasTrustDialogAccepted` flags are read. Any other dialog, no network origin,
  or no matching trusted checkout: exit 3, the dialog untouched, with the
  reason. Accepting writes the trust into the lane machine's Claude config,
  exactly as answering the dialog there by hand would.
- **Antigravity lanes: the same trust rule, full access, nothing left behind**.
  An `agy` lane starts with `--dangerously-skip-permissions
  --settings '{"agentMode":""}'`: every tool call approved in agy's Default
  agent mode, the counterpart of Claude's `bypassPermissions` (agy has no
  bypass mode; without the setting it would start in `auto`, sandboxed with a
  reviewer agent). Before the launch `start` applies the rule above to the
  lane's `--cwd`: when it holds, the lane's directory goes into the same
  session-only `--settings` as `trustedWorkspaces`, so agy's dialog ("Accessing
  workspace: … Do you trust the contents of this project?", `> Yes, I trust
  this folder` then `No, exit`) never comes and nothing is saved; `start` prints
  `agy workspace trusted for this session only: …` or why not. If the dialog
  comes anyway it is answered under the same rule, as Claude's is; otherwise
  exit 3. `start` also records the lane's paths agy did not trust yet (on the
  machine the lane runs on: the peer notes them in its mirror record) and
  whether the start stopped on a dialog. Only then (the lane's dialog,
  answered by the lane or by hand) does `close`, after the pane is gone,
  remove those from agy's `trustedWorkspaces` if agy saved them meanwhile;
  after a start the session's trust took through, agy saved nothing for the
  lane, so a trust added meanwhile (by hand, to a main checkout the lane
  shares) stays. It keeps every other entry and key (atomic write, mode kept)
  and says `agy no longer trusts …`
  ([Antigravity](antigravity.md#lanes)). That cleanup is best effort:
  closers on one machine take turns on agy's settings, a failure never undoes
  the close (it prints `agy trust cleanup skipped (…)` and the path to remove),
  and settings unreadable at the start record nothing to remove.
- **Codex lanes: the same trust rule, nothing left behind**. Codex
  0.174.0 shows its folder-trust dialog ("Folder access … Trust this folder?",
  `› 1. Trust and continue` then `2. Back to Agent Command Center`; Rex reports
  it blocked, record id `startup/trust`) even under
  `--dangerously-bypass-approvals-and-sandbox --dangerously-bypass-hook-trust`
  in a checkout its `~/.codex/config.toml` does not trust (live probe in a
  throwaway clone and worktree, 2026-12-07). When the rule above holds, `start`
  adds `-c 'projects={"<cwd>"={trust_level="trusted"}}'` (the lane's path as
  given and resolved): the dialog does not come and nothing is saved, and
  `start` prints `Codex folder trusted for this session only: …` or why not.
  The whole table is passed because a dotted `-c projects."<path>".trust_level`
  splits on the path's own dots and is ignored. If the dialog comes anyway it
  is answered under the rule ("1. Trust and continue" is selected first);
  otherwise exit 3. Answered (by the lane or by hand after an exit 3), Codex
  saves `[projects."<repository root>"] trust_level = "trusted"`, for a
  worktree its main checkout. `start` records the paths that had no
  `[projects]` entry yet (the lane's directory and that root, on the lane's
  machine) and whether the start stopped on a dialog. Only then (the lane's
  dialog, answered by the lane or by hand) does `close` remove those tables if
  Codex added them meanwhile; after a start the session's trust took through,
  Codex saved nothing for the lane, so a trust added meanwhile (by hand, to the
  shared main checkout) stays. It removes only a table of its own holding
  exactly `trust_level` (never an empty one), every other line of
  `config.toml` kept (checked by parsing: the result must equal the config
  without those entries; atomic write, mode kept), saying `Codex no longer
  trusts …`. Best effort as for agy: `Codex trust cleanup skipped (…)` names
  what to remove by hand (also an inline or dotted entry beside a table it
  removed), and a config unreadable at the start records nothing.

Assignments carry outcome, cwd/worktree/branch, allowed files/systems, ownership,
carried authority, native skills, checks and the result file (the no-revert,
secrets and language rules come from the lane's own root contract), including the forge line: a delegated root's own contract grants issue,
push and draft-PR authority, so the assignment states what it may do (for a
writer usually "commit locally only"). Herdr never pushes a lane's completion to
the coordinator, so every input to a lane (prompt, dialog answer, relayed reply,
stalled submission) is followed by one bounded wait on its lifecycle state (idle,
done or blocked; never a screen condition), kept running across
turns, and no turn ends with a working lane and no armed wait. `herdr agent wait`
matches the current state at once, so the wait has two phases: up to 20 s for
the lane to resume (`--until working`), then the bounded settled wait. Without
the first phase, a wait armed right after answering a dialog ends at once on the
stale `blocked`, and the lane then finishes unwatched. The first
phase is skipped when the send's submission was confirmed (the send record's
`submitted`: `working`, `blocked` or `exited`) and no dialog is known since
(`submitted` is `blocked`, or the last outcome told was `blocked`): such a
wait, re-armed on a lane that already went idle, watches it at once instead of
20 s later; an `unconfirmed` submission or an older record keeps it.

`herdr-lane` (herdr component: a launcher in `~/.local/bin` over the lane
engine, the mux component's `mux_lane` package in `~/.local/lib/mux` (formerly
`~/.local/lib/herdr/herdr_lane`), one module per concern;
laneguard imports its wait and result rules) is that procedure as one command,
so the skill names it instead of spelling it out. `send <lane>
<text>` submits with `herdr agent prompt --wait --until working --until blocked`
and then waits; `wait <lane>` only waits. `send <lane> --file PATH` submits a
file's text instead (trailing whitespace trimmed), so an apostrophe or other
quoting in a prompt never breaks a shell command; the file is read on the
coordinator's machine, also for a remote lane, whose text then travels as one
argument of `herdr --machine … agent prompt`, never through a remote shell.
Pi's `lane_wait` passes `prompt` as an argument already. A stalled submission is reported
("may still have been delivered") and still waited on; a lane already at a
dialog gets nothing and no wait. A new wait on the same lane replaces the
running one (`<lane>.pid`). Log, pid, delivery record (the send marker), event
log, start record and checkpoints:
`~/.local/state/herdr-lane/<lane>.{log,pid,sent,events,lane,checkpoints}`. Every
record there except the append-only logs and checkpoints is replaced
atomically (a temporary file in the same directory, then `os.replace`), so
the guard, laneguard, `forge-task` and `git-ff-default` read the old record or
the new, never part of one; updates of a record (`brief`, `allow`, `send`) and
`close`'s removal take a lock on that directory, so none loses another's
change. A
missing result after the wait means reading the pane; a timeout is inspected and
re-armed or reported. Complete reads, not duplicate writers or a second
watch/poll loop on the same thing.

A Claude lane that waits on its own background job (a shell or Monitor) reads
idle or done to Herdr, again at each Monitor event, so the settled wait ends
while the lane has not finished. Every result therefore goes to a
task-owned file whose last line is `RESULT: done` or `RESULT: BLOCKED <reason>`,
and such a lane gets one `lane wait <lane> --until-file <absolute path>`
(Pi: `lane_wait` with `result_file`, which also replaces an armed plain wait):
after the resume phase it ends at that line, at `blocked` or at the timeout,
never at idle or done. The line counts only when the file changed after the
lane's last `send` (recorded in `<lane>.sent`) and its content differs from
the content at that `send` (a digest of the file the send named or the lane
last waited on), so an answered `RESULT: BLOCKED` or a reused lane's previous
result does not end the next wait, even when the lane touches the file; a
closing code fence and Markdown emphasis, heading or quote marks around it are
tolerated. `send` takes `--until-file` too; without it, it keeps the one of the
wait it replaces, so a correction keeps it, and otherwise waits on the lane's
recorded result file (the last `--until-file` named) and says so, so a relayed
answer never falls back to the plain settled wait. Rejected: detecting background jobs from the Claude footer
("1 shell still running"), screen text that changes between versions and covers
only Claude; and a coordinator-side poll loop, which the skill forbids. A `send`
to a working lane replaces its wait; in Claude Code the replaced wait prints
the command that replaced it, which is not a lane result and needs no re-arm,
and a wait stopped by anything else prints its re-arm command.

A lane writes its `RESULT:` line before its turn ends, so a `close` right after
the wait met a working lane and was refused, and finished lanes stayed open.
Once the line is there, the wait now gives the lane up to 5 min
to reach idle, done or blocked and reports that state (still working after
that: stop it or `close --wait`); `--close-on-done` then closes a recorded lane
whose line is `RESULT: done` and whose state is idle or done, never after
BLOCKED. Settling is the default rather than an `--and-idle` flag, because a
flag that every result wait needs is one more thing to forget. Rejected: a
nonce echoed in the result line for reused lanes, since the send-time marker and
digest already reject the previous result without changing what a lane writes.

A wait that ends only on settle, timeout or a final `RESULT:` line cannot hand
a decision over mid-task: a lane that wrote `CHECKPOINT … night lanes may be
released` to its progress file and kept working woke nobody, and dependent
lanes idled for about 15 minutes. A lane now runs
`lane checkpoint "<text>"` (or `--file PATH`) in its own pane at each
decision point. It finds its lane from its pane, by the agent name `start`
gave it, a local start record, or the mirror record `start` writes on a lane
machine, where no start record lives (Rex names no agents, and a Herdr agent can
lose its name), and refuses with exit 1 in a pane that is no lane.
On a lane machine the coordinator's remote watch and the `remote checkpoints`
op read that machine's log, so a remote lane's checkpoint wakes the
coordinator's `wait` or `watch` like a local one, with no protocol change. It appends a
timestamped JSON line to `<lane>.checkpoints` in the state directory of the
machine it runs on and shows the Herdr notification `Lane <lane>: checkpoint`
there. An armed `send` or `wait` ends on a checkpoint recorded after the last
send (a count taken before the prompt goes in, kept in `<lane>.sent`, so a
re-armed wait never reports the same one twice) and prints
`Herdr lane <lane>: CHECKPOINT <text> (still <state>); re-arm: herdr-lane wait <lane> [...]`
(on Rex `Rex lane <lane>: ... re-arm: lane wait <lane> [...]`: every message names the lane's
multiplexer and every hint the command that runs, [lane on Rex](mux.md#lane-on-rex)) with exit 4, used for nothing else (Claude Code reads the background command's
output, Pi's `lane_wait` wakes with it, Codex gets it through `codex queue`).
The lane keeps working; the coordinator acts and re-arms with the printed
command. `--checkpoint-file PATH [--checkpoint-pattern REGEX]` (default
`^CHECKPOINT`) does the same for a matching line appended to a progress file
the brief already has the lane write; a wait that names another file or pattern
than its send counts from when it arms. A final `RESULT:` line wins over a
checkpoint (its outcome lists the checkpoints recorded since the send, which a
lane that finishes within one backstop would otherwise hide; seen live), and `--no-checkpoints` restores the wait without them. Checkpoints
are read with the result file, on each lane state change and at the backstop,
which is at most 15 s while they are watched (`HERDR_LANE_CHECKPOINT_BACKSTOP_S`),
since a checkpoint changes no lane state; a wait without `--until-file` now
uses the same event-bus watch (idle, done or blocked still end it) and, without
the event bus, only the settle. Rejected: a signal or FIFO from the lane to the
waiting process, more machinery for at most one backstop of latency, and a new
poll loop.

## Herdr's event bus instead of polling

Herdr streams events on its API socket (`events.subscribe`; the CLI has no
events command, so `mux/lib/herdr_events.py`, installed as
`~/.local/lib/mux/herdr_events.py` (mux component), is a small stdlib client). Verified on
herdr 0.9.5: `pane.agent_status_changed` (per pane) fires on every agent state
change, `pane.updated` when a pane's foreground process changes,
`pane.exited`/`pane.closed`/`pane.moved` as named, and `pane.output_matched`
once, on the first match (existing output included, the typed command line
too). Each helper subscribes, checks the current state once (it may have
changed before the subscription started), then acts on events only:

- `herdr-lane --until-file` used to run `herdr agent wait --until blocked
  --timeout 5000` in a loop and re-read the file between calls, about 720
  processes an hour per lane. It now re-reads the file when the lane's state
  changes (a lane ends its turn after writing its result, so the change to idle
  or done is the moment to look), ends at once on `blocked` or when the lane's
  pane exits or closes, and follows a moved pane through its agent name. A
  60 s `stat` of the file (`HERDR_LANE_FILE_BACKSTOP_S`) covers a transition
  that screen detection misses; it runs no process. Idle or done without the
  line still does not end the wait (a lane may wait on its own background
  job), with two exceptions found live: a Codex lane whose model the account
  does not offer went idle on `■ The '<model>' model is not supported …` and
  the wait sat to its timeout. Now a lane that settles with a harness error
  marker on one of its last 6 screen lines (a line that starts with Codex's `■`,
  Claude's `API Error`, its usage-limit, login or selected-model banner; never
  bare words such as `forbidden`, `quota` or `Error:`, which a
  lane's own text or tool output carries) ends the wait at once quoting that
  line, with "read the pane first; re-arm if it only waits", and one
  that stays idle without the line and without a state change for
  `HERDR_LANE_IDLE_GRACE_S` (300 s) ends it quoting its last screen line, so
  the coordinator reads the pane and re-arms only for a real background job.
  The grace does not run out while the lane's own background
  job runs, so 4-5 lanes idling on their own bounded CI watches no longer wake
  the coordinator every few minutes: a shell (`sh`, `bash`, `zsh`, `dash`,
  `ksh`, `fish`) below the lane's harness, that is a descendant of the pane's
  shell (`herdr pane process-info` `shell_pid`) but not its direct child,
  started at least `HERDR_LANE_HARNESS_GRACE_S` (60 s) after its harness and
  running for `HERDR_LANE_JOB_MIN_S` (30 s). It need not start after the last `send` (requiring that missed a
  watch a lane started just before an addendum: Claude Code's "N shells"
  footer, live 2026-11-28); MCP servers
  and helpers start with the harness and stay excluded.
  The wait logs it once (pid and command names, never arguments), keeps
  waiting, and counts the grace from the last time it saw the job, checked once
  per grace period; `--timeout-min` (default 60) still bounds it. It is the
  default rather than an option: idling on its own job is the common case,
  while MCP servers and the harness itself start before the send and status
  lines and hooks finish within seconds, so the rule rarely holds a wait that
  should wake. A wait with no send marker, a pane Herdr gives no process info
  for, or a lane machine whose herdr-lane predates it keeps the plain grace.
- `herdr-service stop` subscribes before Ctrl-C and checks the foreground only
  when the pane changes, instead of every 0.5 s; `start --ready` waits for the
  first match on the same subscription, reports at once a service whose shell
  is back in the foreground (or whose pane exited) before it got ready, and
  names a pattern that matched the typed command line instead of the output.
- A herdr-service exit needs no event at all: the pane's shell runs
  `herdr-service exited` after the command. Verified on herdr
  0.9.5: a pane closed by `pane close` or by hand emits only `pane.closed`, a
  pane whose shell ends emits only `pane.exited` (and is gone), both with
  `data.pane_id`; laneguard hooks both for recorded service panes.
- `herdr-heavy` keeps its 2 s flock check (local, cheap, outside Herdr) but
  shows a queued command in the sidebar (`pane report-metadata`, title and a
  `working` state label), cleared when it gets a slot or gives up.

Without the module or the socket (an older server, a shell outside Herdr) the
helpers fall back to their earlier polling and say so in the lane log. The
plain settled wait already was one server-side `herdr agent wait`, not a
loop.

Coordinator-lane traffic is in the profile's lane language (assignment,
prompts, addenda, questions, result files and summaries), and the coordinator,
or a root the user talks to alone, answers the user in the profile's user
language; when the two differ it translates, and the user's language appears in
lane output only as quoted copy for its readers. Both come from
`~/.config/loomatic/profile.toml` (`[language]`, default English for both;
`config/profile.example.toml`). The root contracts carry this rule, rendered
with that profile at install time, so a lane follows it without the skill.

Lanes close once their result is accepted, unless a follow-up that uses their
context is assigned in the same turn; deferred work goes in a file a new lane
can start from, not an open lane. There is one writer per worktree and per
external system or app, and the coordinator does not write where a lane is the
writer. The assignment names shared or rate-limited services and how lanes use
them, and asks for minimal, masked reads where data holds secrets, since a
transcript keeps whatever a lane prints; the root contract carries the secrets
rule, the one-writer rule and the `RESULT:` line too, because a lane loads its
contract but not this skill.

Size limits: root contracts 6,400 bytes each (always loaded), this skill
10 KiB, and one shared 10 KiB tripwire over every managed skill
(`scripts/test_skill_sizes.py`) instead of per-skill caps. The 6 KiB skill cap
had forced cuts of the wording that disambiguates; the rules are now protected
by marker tests, and mechanics move into `lane <command> --help` or
`lane help <topic>` before a limit is raised (`--help` alone is
a short index; the outcome of a start, wait, watch or refused close prints its
next step, so the skill keeps only what must be known beforehand). A timeout does not mean a prompt was never
delivered; inspect before resubmission. `done` means readiness, not acceptance.

Each harness keeps the wait running with its own waker, chosen by experiment
so that it starts a turn without typing into the coordinator's
terminal:

- Claude Code: `lane send|wait …` as a background command
  (`run_in_background`); `--foreground` is implied when `CLAUDE_CODE_SESSION_ID`
  is set and no Codex thread is (`--thread`, `CODEX_THREAD_ID`). It prints the
  outcome, and the harness re-invokes the session when it exits. A replaced
  wait names its replacement.
- Codex: `lane send|wait …` as is. It detaches in a new session (Codex
  kills a plain `nohup … &` when the command ends), then wakes the thread in
  `CODEX_THREAD_ID` with `codex queue`; if that fails, or a binary is missing, it
  logs it and shows a Herdr notification. `codex queue` refuses `--no-daemon`
  and writes only through the shared app-server, so the coordinator must run on
  it: one started in embedded mode (for example with `-c`, `--profile` or
  `--dangerously-bypass-hook-trust`) is not reached.
- Pi: the `lane_wait` tool of the local `loomatic-core` package (`prompt` to
  send) runs `lane … --foreground` and wakes Pi with its output as a
  follow-up message (`pi.sendMessage` with `triggerTurn`). A replaced or
  shut-down wait stays silent; any other end, including a signal, wakes Pi.
- Antigravity: `lane send|wait|watch … --foreground` in an async
  `run_command` with a short `WaitMsBeforeAsync` (500 ms): agy moves it to the
  background and wakes the session with its output when it ends.

Rejected: `herdr agent prompt` on the coordinator's own pane, because the text
merges with a half-written user draft and is submitted; and a Codex `Stop` hook
that holds the turn, because the user's messages then wait until it returns.
Lane states differ too: Codex states come from screen detection, so an
`unknown` Codex lane runs the wait to its timeout.

The official integrations (`herdr integration install claude|codex|pi|
antigravity-cli`, once per machine, see each harness runbook) were evaluated
for state accuracy. Claude Code, Codex and Antigravity report only
session identity (native restore, and the agent session `herdr-lane` uses to
find the coordinator's pane); their states stay screen-detected, so installing
them changes no wait. Pi's extension reports lifecycle state with full
authority, so Herdr skips the screen for Pi, but it reports `blocked` only when
another Pi extension emits `herdr:blocked`, and none of the installed packages
did, so a Pi lane at a dialog read `idle`. The question package announces its
own `rpiv:ask-user:blocked` and Pi itself fires `ui_prompt_start` /
`ui_prompt_end` around every blocking extension prompt (select, confirm, input,
editor, custom): the gap was a missing link, not missing behavior. The
`loomatic-core` package's `blocked.ts` bridge forwards Pi's prompt events as
`herdr:blocked` (one active per open prompt, one inactive per close), so a Pi
lane at any dialog reads `blocked`, wakes its wait and triggers laneguard.
Rejected: forking the 6.5k-line question package to rename an
event, which would cover only its own dialogs.

`herdr --skill` stays the syntax authority, but its defaults (a sibling pane in
the current tab, plain `--wait`, no result file in the first prompt) contradict
this procedure; the skill says that this procedure wins.

Delegated roots return BLOCKED with evidence and choices. The coordinator reads
the actual question, answers within scope or asks the user in its own session,
then relays the explicit decision. For a native dialog in a delegated pane the
coordinator reads it in full, answers in-scope permission/trust/hook dialogs
itself, and takes login, credential, billing, account or out-of-scope dialogs to
the user, then selects the user's explicit choice in the pane and re-arms the
wait. The user never has
to go to a delegated pane. Herdr has no typed
cross-harness ask_parent RPC or guaranteed automatic dialog forwarding. Account
for all unresolved owned decisions before finishing.

Screen tails may be incomplete; obtain a complete task-owned temporary result
file rather than accepting clipped output or reading unrelated histories.
Verify the actual diff and proportionate checks against stable inputs. Confirm
owned writers/processes stopped, then close only owned agents/panes/services and
verify release. Preserve shared workspaces/user sessions and unmerged branches;
never wt merge as cleanup. Report leftover IDs/purpose and exact stop commands.

No heterogeneous root session or paid delegation is launched by the hermetic
checks. Actual cross-harness execution after user login and screen/dialog behavior
remain runtime validation boundaries, not claimed passing from source tests.

## Many lanes, local or remote

Gaps a coordinator driving about nine lanes on two machines hit on 2026-11-28,
each closed in the lane engine so no `ssh <machine> ...` or hand-written watcher is
needed. All of them work the same for local and remote lanes.

- `start --cwd <repo> --wt-branch <type>/<slug> [--base origin/main]` makes the
  lane's Worktrunk worktree on the lane's machine after fresh main (`wt -C
  <repo> switch [--create] ... --no-cd --no-hooks --format json`; an existing
  branch or worktree is reused; a branch only origin has is fetched and
  tracked, and `--base` other than `origin/<branch>` is then refused)
  and starts the lane there; the worktree line names the base and the
  upstream. A second live lane
  in that worktree is refused (`--share-cwd` for a read-only one); without
  `--wt-branch` a shared cwd only warns, as before.
- `put <lane> <file>` copies a brief (at most 1 MB) into the lane's directory
  on its machine and prints the path; `send --new-result` allocates
  `result-<timestamp>.md` there, names it in the prompt (in English, with the
  RESULT: rule) and waits on it, so a reused lane never meets the previous
  task's line. A send whose file already ends with RESULT: says so.
- `brief <lane> --task <file>` writes the whole assignment there:
  the coordinator's objective and acceptance, the lane's fields (cwd, branch,
  ownership, authority, capabilities, skills, checks, services) and the standing
  rules, with a new result file; `send --brief` submits the kickoff prompt and
  waits on that file. The rules live in `herdr-lane` (`STANDING_RULES`), since a
  lane never loads the skill and a coordinator rewriting them could drop one. It
  refuses a task with no Objective or Acceptance section and a writer with no
  branch.
- `result <lane>` prints the result file from the lane's machine with a
  complete / stale / in progress / missing header (bounded to 200 lines).
- `watch <a> <b> ...` is one wait across lanes, ending at the first fresh unseen
  result, checkpoint, blocked lane, gone agent, or settled/quiet lane (once per
  send); closed lanes are dropped. It never replaces a lane's wait and counts as
  armed for `status` and laneguard while it runs (`<lane>.watch`). It is
  event-driven (below).
- `send --no-wait` submits only and leaves the armed wait running. A
  foreground send, wait or watch refused under `... &` now also logs and shows
  a Herdr notification.
- A wait replaced by a newer send or wait exits 5 with one line: not an event.
  Pi's lane_wait stays silent on exit 5.
- `allow <lane> +cap -cap` changes a running lane's capabilities (see Lane
  authority).
- A wait without `--until-file` no longer returns `settled: done` while the
  idle lane runs its own background job; `status` shows `idle, own job ...`.
- A start refused by the lane budget lists the idle or done lanes there.
- Lane language: the root contract says a delegated root's pane uses the lane language too.

Not done: `--since` for reused lanes (the send marker already ignores an
unchanged earlier RESULT:, and `--new-result` removes the collision); a
detached `send` by default (it would wake no Claude Code or Pi coordinator);
`put` outside the lane's directory.

## One engine, an event-driven watch and the job notice

`wait` was event-driven, `watch` (the usual case with several lanes) polled every
5 s per lane (a `herdr agent get`, a stat and, idle, a `ps -A`) and every 30 s
per machine over SSH, and each re-implemented the lane state machine with
differences. Now `mux_lane/engine.py` decides a lane's situation for `wait`
(event and polling paths), `watch`, the remote `watch`, `poll` and `lanes` ops
and `status`: `judge` maps one observation to exactly one outcome, by
precedence result > checkpoint > blocked > gone > failed (harness error) >
idle-on-job > settled (no result file) > quiet (idle past the grace, no own
job) > idle, plus working and error (unseen); a `Tracker` follows one lane
across events, backstops or polls and keeps its idle clock, the last sighting
of its own job and the outcomes it reported. The result file with its marker
stays the truth, the agent state a hint; nothing touches the lane.

- `watch` follows this machine's lanes with one event-bus subscription for all
  their panes (moves and exits followed as `wait` does), the same backstops
  (files and checkpoints at most every 15 s, states every 60 s) and, without
  the bus, the 5 s poll, logged once. Each other machine gets one held
  `herdr-lane remote lanes --lane a,b --data ...` call that follows its lanes
  there the same way and returns every lane's row (verdict, clocks, reported
  outcomes, checkpoint counts) at the first outcome or the timeout; it writes
  `<lane>.remote-pid` there, which `waits_on` recognizes, so laneguard there
  counts the lanes as waited on. A herdr-lane there that predates the op
  refuses it, and the watch polls that machine as before with a note; rows of
  an older `poll` (no verdict) are judged here as before. No protocol bump.
- Unified on purpose (user-visible): `watch` now reports a harness error
  ("failed"); failed, settled, quiet and the job notice are reported once per
  send in `wait` and `watch` alike (the send marker's `reported`; an older
  watch's `idle_reported` counts), forgotten when the lane is seen working (the
  wait's resume phase included), so a re-armed wait on the same idle lane waits
  for its next change instead of repeating the outcome every grace; a plain
  wait (no `--until-file`) reports a harness error too; the polling wait (no
  bus) judges the lane at every round, so it notices failed and quiet; both
  count the idle grace from their own first idle sighting (Herdr keeps no
  state-change time; a remote row carries the clock on to the next call);
  `watch` lists a result's checkpoints in the result line instead of a separate
  checkpoint line; `status` shows the situation (JSON `situation`, the row
  `idle (quiet)` and the like, an idle lane counted as past its grace).
- Lanes that finish together: a wake that ends a watch of several
  lanes takes the events of the next second (`COALESCE_S`) and every one already
  queued, then reads every other lane again, so two lanes that write their
  `RESULT:` in the same second are reported together, on Herdr as on Rex. The
  whole second is waited for: a watch that polls (no event stream)
  waits it too after the poll that found the first lane, and a wake within it
  (a machine's news) or a stream that ends does not cut it short. A lane
  whose result arrives after that is not lost: it was not delivered, so the
  re-armed watch reports it at once.
- Job notice: an idle lane whose own background job still runs and that has
  no `RESULT:` line used to hold a wait to its timeout (a watcher or dev
  server it left running). After `HERDR_LANE_JOB_NOTICE_S` (1200 s) idle with
  such a job, `wait` and `watch` report it once per send, naming the job (pid,
  shell and command names) and its age, as a non-settling event: exit 4 like a
  checkpoint (Codex wake ": job notice"), the lane left as it is; the
  coordinator reads the pane and re-arms, or answers. A lane machine's
  herdr-lane gives it only when the coordinator asks (`notice` in the marker
  or spec), so an older coordinator never sees an outcome it does not know.
  `own_job` now returns the job with its age; its decision (`job_in`) is tested
  on synthetic `ps` listings.

## Fewer rex calls in start, send and watch

Measured with spy counts in `scripts/test_lane_rex.py`:

- `start` on Rex: each round asks `program_status` and, while nothing reports, one `process` and one
  `capture` (it asked up to three of each): running, exited and the runner up come from the one process
  answer, the runner's exit line, a startup dialog and the stillness from the one screen.
- `send` on Rex: no look before the send (the Herdr-only `lane_agent` preamble gives a restarted harness
  its name back; Rex has none to give), one `program_status` reused by the look when the harness reports
  nothing, the session from the start record; the stream's `whoami` readiness probe stays.
- `watch`: one event stream held across its rounds and the sends to its lanes (`following.Held`; Rex
  follows the new set of blocks on the same `rex events`), none at all once it polls; the 1-2 s tick is
  10 s (`HERDR_LANE_WATCH_TICK_S`) and checks the lanes' records and send markers by their stats (read
  only when changed); a lane is judged (result file, checkpoints) when what is seen of it changes, at its
  grace or job notice, at the file backstop, and at any event about it once the stats of those files
  changed, so an idle watch of three working lanes reads nothing between its 15 s backstops. Another machine's rows wake the watch at once through an `os.pipe()`
  (`events.Waker`), not at the tick. A Herdr stream cannot be woken by the pipe: with Herdr lanes the
  watch keeps its old 1-2 s tick for another machine's news (its checks are only stats now).
- Behaviour kept: a checkpoint or a result written while a lane keeps working is read at the next event
  about the lane (its file's stat changed), as before; a new send restarts the watch's round at the event
  of the lane taking it, or within the tick.
- Coordinators: prefer one `lane watch <a> <b> ...` over a wait per lane (`send --no-wait` to each, then
  the watch): one process and one stream for all of them. Wire and flags unchanged (no `REMOTE_PROTOCOL`
  bump); no Pi workaround added to shared code.

## One delivery record and an event log per lane

"What was this coordinator told about this lane, and what is still owed" was
spread over the send marker, `.seen`, the `.result.md` mtime and the log's
prose. It now has one place, on the coordinator's machine:

- `<lane>.sent` stays the record (no new file: readers that predate it ignore
  the new keys, and their read-modify-writes keep them). Next to the send
  marker the lane's machine judges by (`time`, `file`, `sha256`), the
  checkpoint cursor (`checkpoints`) and the once-per-send outcomes told
  (`reported`), each `send` writes `v: 2`, `send` (its event) and `by` (its
  pane), then `submitted` once the prompt went in (`working`, `blocked`,
  `exited` or `unconfirmed`); a wait, watch or `result` that tells the coordinator something adds
  `delivered` (the result told for this send: event, `via`, pid, `RESULT:`
  line, digest) and `last` (the last outcome told). A new send replaces it all.
- `<lane>.events` is the append-only history: one JSON line per event,
  numbered (`seq`) under the state directory's lock (now re-entrant within a
  thread). Events: `start`, `send`, `send-failed`, `armed`, the outcomes told
  (`result`, `checkpoint`, `blocked`, `gone`, `failed`, `settled`, `quiet`,
  `job`, with the wait or watch and its pid), `read` (`result` showed it),
  `ended` (timeout, replaced, stopped, coordinator_gone, unreachable,
  herdr_unresponsive, error, not_delivered) and `close`. Per lane, not per
  coordinator: a lane changes coordinator on `--take-over`, pane IDs are
  reused, and the lane is the unit of start, close and prune. Lines keep
  `RESULT:` lines, capped checkpoint texts, states, digests, pids, panes and
  times, never a result body, a brief or a prompt.
- A wait or watch stages what it tells and writes it once the coordinator has
  it: after printing (foreground), or once `codex queue` took it (`wake` now
  says so); a failed wake logs `ended not_delivered` and leaves the outcome
  owed, so the next wait tells it again. The reported outcome and the
  checkpoint cursor move with the event, in one lock.
- `start` begins a lane's history (and drops a stale send marker of an earlier
  lane of that name); `lane history <lane>` prints the events since it
  (`--all`, `--json`, `--lines N`), also inside a lane.
- `status` derives from the record: `result unread` now only when no wait,
  watch or `result` told this send's result (before, a result a wait had
  delivered stayed "unread" until the next send once that wait exited), plus
  the `told:` and `not told yet:` lines (`--json` `told`, `owed`).
- Kept as they were, on purpose: the lane's machine writes none of it, so no
  remote op and no protocol change; `.seen` (on the result file's machine,
  written by laneguard too), the checkpoint counts (offsets into the lane
  machine's files), the pid files and `.replaced` (liveness, checked against
  the process table), `.checkpoints`, `.result.md`, the `.log` prose beside
  the events, the start and mirror records, and laneguard, untouched.

## Delivered is not handled: results need an acknowledgement

A lane result was once missed for 3.5 hours: two lanes ended
within the coalescing second, one watch printed both, the coordinator read one
event line (`tail -3 | head -1`), and the result counted as told once printed;
the re-arm command kept the finished lane, and 26 silent re-arms followed. Now:

- `<lane>.sent` separates `delivered` (a wait or watch printed it; new deliveries
  carry `ack`) from `acked` (the delivered event and digest acknowledged, `via`
  `result`, `ack`, `close` or `send`, with its `ack` event in `.events`).
  `lane result <lane>` acknowledges what it shows; `lane ack <lane>...`
  acknowledges without printing; `close` and a new `send` acknowledge too
  (`lane suspend`'s own close does not: `lane resume` makes it owed again,
  docs/mux.md).
- Before arming, and before replacing the coordinator's running watch, `watch`
  and `wait` (not `send`) read the delivery records here: a lane named holding a
  delivered, unacknowledged result makes them exit 2 at once, not armed ("not a
  lane result"), printing each result line with its `lane result` command and
  the pruned `lane watch` (or `lane wait`) command; the running watch is left
  untouched. When every lane named settled with an acknowledged result (nothing
  can end the watch), they exit 2 at once too, naming them; a local result file
  rewritten since (a new digest) is news, and a lane on another machine never
  counts as settled here (its file is not read: no SSH). The exit wakes every
  harness, foreground runners included (Claude Code's background command, Pi's
  `lane_wait`, which wakes on every exit but 5, and Antigravity).
- A watch's output ends with a block: `Summary (N events):` one line per
  event, `Pending unacked:` (the coordinator's other open lanes holding an
  unacknowledged result) and `Re-arm:`, pruned of the lanes that settled with
  their result or are gone (and of finished lanes). Each lane's own event line
  goes to its own `.log`, not the first event's.
- `lane status` marks such a lane `[RESULT UNACKED]` with a warning counted in
  "N lane(s) need you".
- Upgrade: a `delivered` without `ack` predates this and reads as acknowledged,
  so a sync blocks no coordinator. Every check reads local records only: no
  multiplexer call, no SSH, no remote op or protocol change (the `ack` key rides
  along in the marker a remote watch already receives, and older peers ignore
  it). A watch or wait started before the sync still writes deliveries without
  `ack`: re-arm active watches and waits after the post-merge sync.
- Only what is proven blocks: a lane counts as settled with its result only
  while its result file still holds a delivered or acknowledged digest (a file
  deleted, unreadable or never digested, legacy records included, arms the
  wait). `wait --until-file` judges the file it names; a delivery records its
  file, so `lane result` works for an agent `start` never recorded (Pi's
  `lane_wait` without `start`); a `wait` ignores the delivery record a closed
  lane left behind; `--close-on-done` acknowledges the result it closes on;
  `lane result` of a rewritten result acknowledges the new digest; `lane ack`
  is refused inside a lane, waits a bounded time for the state lock and fails
  loudly (exit 1) instead of reporting nothing owed.
- Rejected on purpose: re-emitting delivered results on every watch (wake
  loops); a reminder printed before waiting (invisible to foreground runners
  until another event exits); a mandatory `lane status` before every re-arm
  (load); contract text (the 6,400-byte cap).

## Lanes nobody waits on

A lane that turns `blocked` while a `lane wait` is armed wakes its
coordinator. One that turns `blocked` after the wait ended (a timeout not yet
re-armed, a coordinator that forgot or went away) would sit at its dialog
unseen. The herdr component installs a second plugin, `loomatic.laneguard`
(`herdr/plugins/laneguard`, linked like autoname). On each
`pane.agent_status_changed` it looks for a lane recorded on its machine: by the
pane in a start record (lanes started here; records of lanes on other machines
are skipped, their pane IDs belong to another server) or in a mirror record
([lanes started from another machine](orchestration-machines.md)), else by the pane's label. When no
wait is armed on it (its `<lane>.pid`, or a remote watch's `<lane>.remote-pid`,
names a live lane wait on that lane) it notifies:

- `blocked`: the lane, the command to read the dialog (`herdr --machine <label>`
  for a lane started elsewhere) and the re-arm command;
- `idle` or `done` with a fresh final `RESULT:` line in the lane's recorded
  result file (written after the last send, by herdr-lane's own rules): "a
  result nobody is waiting for", once per result and never for one a wait
  delivered (the wait, or the remote watch, records its digest in `<lane>.seen`,
  so a wait that ended a moment before the hook looked does not count). Delivery
  is per send: a `.seen` older than the last send does not hide that send's
  result, even with the same text (a bare `RESULT: done`). Its own record is
  `<lane>.announced` (it used to write `<lane>.seen`, which a
  re-armed watch took for a delivery and stayed silent on): the notification
  reaches the user, not the coordinator, so the next watch still reports it.

When the pane that turns `idle` or `done` is the recorded coordinator of lanes,
it checks them, since a coordinator wakes only when its own wait
or watch exits: a lane with no armed wait (`.pid`, `.watch`, `.remote-pid`)
that is `working` or `blocked`, or settled with a fresh `RESULT:` line nobody
was told about, needs a wait that nothing will arm. A lane started from this
coordinator on another machine (its start record is here) is asked nothing, its
state lives there: unless a wait delivered its result since the last send (the
local copy `<lane>.result.md` is newer than `<lane>.sent`) it is named as
"state not known here". Mirror records are skipped: their coordinator pane is on
another server. Because a Claude Code coordinator arms its watch as a background
command right before its turn ends, laneguard re-checks after a short settle
(`HERDR_LANEGUARD_SETTLE_S`, default 3 s, at most 5) and stays silent if the
coordinator works again meanwhile; then it notifies once, naming the coordinator
pane, the lanes and `lane watch <lanes...>`. One idle spell notifies once:
`.laneguard-idle-<pane>` in the state directory records it (created atomically,
so an `idle` and a `done` event racing in the same spell tell once) and goes
when the coordinator turns any other state, its pane goes away, or a check
finds nothing left to tell.

On `pane.exited` and `pane.closed` of a pane that is the recorded coordinator of
open lanes it notifies once with their names; `lane status` in the next
coordinator lists them as orphaned. An armed wait handles states itself, so
laneguard stays silent then; events fire on transitions, so a blocked spell
notifies once. It is a safety net, not a waker: it cannot start a coordinator's
turn, and toasts are in-app only. Rex has no counterpart: its former `lane
guard` supervisor is retired ([mux](mux.md#lane-guard-on-rex)), so on Rex the
armed waits are the only safety net.

The same plugin covers herdr-service panes. On `pane.exited` and
`pane.closed` it looks for a herdr-service record naming that pane and runs
`herdr-service closed <pane>`, which stays quiet for a deliberate `stop` (the
record is marked stopping before Ctrl-C) or an exit it already reported, tells
once when both events fire, and otherwise notifies with
`herdr-service restart <name>`. It finds herdr-service through
`HERDR_SERVICE_BIN`, the server's PATH or `~/.local/bin`. The service's own exit
is reported by the hook `start` types after the command, not by the plugin
(see [Persistent services](herdr.md#persistent-services)).
