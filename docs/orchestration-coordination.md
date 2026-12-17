# Coordination procedure and limits

The mechanics behind the coordination rules of [the orchestration runbook](orchestration.md#coordination-procedure-and-limits):
how `lane` starts, feeds, waits on and closes lanes. They are the lane engine's, shared by both backends; where a
detail names Herdr (panes, tabs, `herdr agent` calls, notifications), [lane on Rex](mux.md#lane-on-rex) lists its
Rex counterpart. Routing by role, cross-vendor review, quota and failure rules: [orchestration-routing.md](orchestration-routing.md).
`lane <command> --help` and `lane help <topic>` carry each command's syntax and next steps.

## Start, close, status and read

`lane start` places and starts a lane in one command: it checks the target CLI's own login status (Pi with
`--model` and `--no-refresh`), creates a task-owned tab in the caller's workspace (found by agent session, not by
the inheritable `HERDR_PANE_ID`) named after the lane's branch slug, with `--no-focus`, starts the root with the flags
below and prints the model line from its screen. Every root inside Herdr also names its own tab and pane
([naming](orchestration.md#naming-every-root-session)).

- **Unique names.** `start` refuses a name with a start record on the coordinator's machine (pick another, or `close`
  a finished lane) or a live agent of that name on the target server, and creates the record exclusively
  (`O_EXCL`); a failed start removes only what it created. A remote lane's name is unique on the coordinator's
  machine too (its pointer, `<lane>/.meta/forward.json`, holds it) and on its own machine.
- **Lane marker.** Before the root starts, `start` types `export LOOMATIC_LANE=<name> LOOMATIC_LANE_GENERATION=<id>`
  into the lane's shell, on local and remote lanes (a Rex lane's runner gets them with its window); the hooks,
  `mux-job` and `mux-service` key on it ([lane authority](orchestration.md#lane-authority)).
- **No lane starts from a lane** but a coordinator lane's: see
  [Promoting a lane](orchestration.md#promoting-a-lane-to-coordinator).
- **Lane cap.** Before creating anything, `start` prints the target machine's cap line (its lanes, starts in flight
  included, against its lane budget) and refuses at the cap unless `--force`, which lifts only the cap
  ([admission](orchestration.md#heavy-commands-and-machine-load)). A refusal lists the idle or done lanes there.
- **Bounded calls.** Every herdr call is bounded (its own `--timeout` plus `LANE_CALL_S`, default 60 s, then
  `herdr_unresponsive`), and so is every forwarded command (a wait or watch at its timeout plus 120 s, any other
  `LANE_FORWARD_TIMEOUT_S`, 300 s): a wedged server ends a
  wait with the re-arm text instead of holding it.
- **Identity.** A harness restarted in the lane's recorded pane loses its agent name (Herdr clears it on exit);
  `send`, `wait` and `watch` give an unnamed agent in that pane the lane's name back; `close` checks without renaming.
  A wait follows a moved pane on `pane.moved`, `pane.exited` or `pane.closed` (the payload names the new ID as
  `data.pane.pane_id` and the old one as `data.previous_pane_id`).
- **Pid files and state.** A wait stopped by a signal logs it and removes its pid file; a pid file counts only while
  it names a lane wait on that lane. A normal close logs and removes the lane's checkpoints; `start` and `close`
  remove files of released lanes untouched for `LANE_PRUNE_DAYS` (default 14), never a lane directory
  ([lane directories](orchestration-machines.md#lane-directories-prune)).
- **Full access.** Delegated roots start in full access, directly in their task worktree, so they never stop for a
  person: Claude `--permission-mode bypassPermissions` (bypass warning pre-accepted by the managed settings) plus
  `--no-chrome` and, exported after the lane marker, `ENABLE_CLAUDEAI_MCP_SERVERS=false
  CLAUDE_CODE_DISABLE_ARTIFACT=1 CLAUDE_CODE_SEND_FEEDBACK=0` ([lean context](claude-code.md#lean-context),
  [lean tools](claude-code.md#lean-tools)), and on an Opus `--model` `--autocompact 600k` unless its role is
  `coordinator` (issue #142: a coordinator keeps the full 1M window; the record keeps `autocompact`); Codex
  `--dangerously-bypass-approvals-and-sandbox
  --dangerously-bypass-hook-trust` (embedded mode, plus the folder trust below); agy `--dangerously-skip-permissions
  --settings '{"agentMode":""}'` ([Antigravity](antigravity.md#lanes)); Pi as configured (its one-time Radius intro
  is marked shown by the managed Pi settings, [Pi harness](pi-harness.md)). Scope still comes from the assignment:
  no paid smoke prompts, login automation or fallback route beyond a role's declared chain
  ([routing](orchestration-routing.md)), and no trust automation beyond the rule below.

`lane close` closes only panes `start` recorded (`<lane>/.meta/lane.json`), never the tab; it refuses a working lane (`--wait`
waits up to 10 min for it to stop), one whose state is `unknown` (no report and nothing read off its screen: it may still
work; `--wait` waits for idle, done or blocked; a harness that reports nothing and whose screen ends on its own error
line, `config.ERROR_LINE`, is a FAILED lane, read as idle, and closes without `--force`, on Rex and Herdr). Its running
`mux-job`s are no reason to refuse: the close lists those this lane started, each with its `mux-job stop` command, and
leaves them running.
`--force` closes a working or `unknown` lane too: closing its pane stops its harness, the release is a normal close's,
its history event says `forced`; with `--cascade` it applies to the lanes closed first, and with `--wait` it closes
once the wait times out; a remote lane's close (and `--force`) is forwarded to its machine. A close leaves the lane's jobs to `mux-job` ([mux-job](mux.md#mux-job)).
Close local lanes from their original Herdr session.

`lane status` first names the caller's own pane (`own pane: <id>  tab ..  workspace ..  label ..`: on Herdr from its
agent session, else `HERDR_PANE_ID`; on Rex from `REX_BLOCK`; `own pane: unknown (<why>)` when it cannot tell, never a refusal; with
`--json` on stderr, stdout the rows' JSON alone; `lane whoami` until #234). It lists the caller's lanes (those whose
recorded coordinator is the caller's pane) plus the orphans of its
workspace, marked `orphaned (coordinator pane gone)` (`--all` lists every record, `--json`): pane, task branch
(`branch:`), Herdr state, armed wait, the last line of the result file the last `--until-file` named, the last
outcome told (`told:`) and what was not told yet (`not told yet:`) and the last logged event. It marks the lanes that
need the coordinator, local and remote alike, with a `warning:` line under each and a count at the end (`--json`:
`marks`, `warnings`):

| Mark | Meaning |
| --- | --- |
| `[WAITING FOR INPUT]` | a `blocked` lane (a dialog or question) |
| `[NO WAIT ARMED]` | a `working` or `blocked` lane with no `lane wait` on it: nothing wakes the coordinator when it ends or asks |
| `[IDLE, NO RESULT]` | idle or done since its last `send`, with no fresh `RESULT:` line and no wait |
| `[RESULT UNACKED]` | a delivered result nobody acknowledged ([below](#delivered-is-not-handled-results-need-an-acknowledgement)) |

Inside a lane the marks stay and the warnings do not. `status` also shows the situation (JSON `situation`: `idle
(quiet)`, `idle, own job …`). The laneguard plugin covers what `status` cannot while the coordinator works
([lanes nobody waits on](#lanes-nobody-waits-on)).

`lane read <lane> [--lines N]` prints the lane's recent screen (`herdr agent read <lane> --source recent-unwrapped`)
where the lane runs: a remote lane's `read` is forwarded to its machine's `lane` over SSH in a login zsh (plain
`herdr agent read` on the coordinator's machine answers `agent_not_found` for it). A lane whose agent lost its name is read by its
recorded pane. It is read-only and also runs inside a lane.

**Never background a lane command with `&`** ([why](orchestration.md#background-jobs-foreground-mux-job-mux-service)).
A foreground `send`, `wait` or `watch` run as `… &` inside a compound command refuses (exit 1, nothing sent); `start` only
warns on stderr; a refusal also logs and shows a Herdr notification. Detection: a non-interactive bash, zsh or dash
starts an asynchronous list with SIGINT and SIGQUIT ignored (POSIX) and Python keeps that inherited `SIG_IGN`; a plain
command and Claude Code's `run_in_background` keep both at their defaults. Limits: a job of an interactive shell with
job control gets its own process group and is not detected; `nohup`, `setsid` or a wrapper that resets the signals
hides it; a harness that starts every command with both ignored is refused on every wait: `LANE_ASYNC_OK=1` skips the
check for it. A detached Codex wait (`--thread`) wakes its thread itself and is not checked.

**zsh: pass optional flags as an array.** `${m:+--machine $m}` expands to one word in zsh, which `lane start`
rejects. Build the arguments as an array:

```zsh
args=(start fix-x --kind claude --cwd "$worktree")
[[ -n $machine ]] && args+=(--machine "$machine")
lane "${args[@]}"
```

## Startup steps

- **Fresh main.** Before the root starts, `start` runs `git-ff-default <cwd>` on the lane's machine when that command
  exists: it fast-forwards the primary checkout of the lane's repository, only on its default branch and only with
  `merge --ff-only`. Its line is printed (`fresh main: …`, or `fresh main skipped (git-ff-default not installed)`);
  it is bounded at 60 s, never fatal, and printed even when the start then exits 3. A checkout in use is left alone
  (`skipped (in use by lane X, service Y, pane Z)`): a live lane or service record, another Herdr pane or a Rex block
  on that machine is in it (a Rex that does not answer is only a note). The caller never counts, so a coordinator
  standing in the primary checkout still gets fresh main; `git-ff-default --force <path>` updates anyway when you
  know nobody reads it. `git-ff-default` is installed by the `git` component; `forge-task finish` runs it on each saved
  machine after a merge ([clones](orchestration-machines.md#clones-worktrees-authority-and-memory)) and interactive
  shells run it on entering a primary checkout (README, shell notes), so checkouts stay current without a timer.
- **Read-only review worktrees.** A read-only review never reads a primary checkout (it moves with fresh main): it gets
  its own worktree at the pinned commit (`wt switch --create review/<slug> --base <sha> --no-cd`), which nothing moves.
  A branch someone else wrote (a colleague's or external PR, a third-party repository) is the exception: the
  review worktree sits at the default branch's commit and reads that branch as data (`git fetch`, `git diff
  <base>...<sha>`, `git show <sha>:<path>`, `git grep <pattern> <sha>`); its code runs only when the brief says so.
  Checking it out would load its project hooks, MCP servers, instructions and skills into a full-access harness, and
  Claude Code shows no trust dialog in a worktree. Your own and your lanes' branches keep the pinned worktree.
- **Workspace trust (one rule for Claude, agy and Codex).** A harness's folder-trust dialog is answered, or
  pre-empted for the session, only when the coordinator's machine trusts a checkout (Claude: a `projects` key with
  `.git` and `hasTrustDialogAccepted` in `~/.claude.json` or `$CLAUDE_CONFIG_DIR/.claude.json`) whose origin, normalized
  like Engram's (`host/owner/repo`), equals the origin of the lane's `--cwd` read where the lane runs. Only the
  `projects` keys and their flags are read. Any other dialog, no network origin or no matching trusted checkout:
  exit 3, the dialog untouched, with the reason. Claude keys trust by the repository's main checkout, so the
  coordinator's own worktree lanes never prompt; a lane on another machine or in an untrusted clone does.
  - **Claude:** when `agent start` reports `agent_not_ready`, `start` reads the screen; if it is the trust dialog
    ("Is this a project you created or one you trust?") and the rule holds, it moves the cursor to `Yes, I trust this
    folder`, confirms only once the cursor is seen there, waits for readiness and prints `workspace trust accepted: …`.
    Accepting writes the trust into the lane machine's Claude config, as answering by hand would.
  - **agy:** the lane's directory goes into the launch's session-only `--settings` as `trustedWorkspaces` when the rule
    holds (`agy workspace trusted for this session only: …`), so the dialog never comes and nothing is saved; if it
    comes anyway it is answered under the same rule, else exit 3. What agy saves on that answer stays: `close` never
    edits agy's settings (#159).
  - **Codex:** Codex shows its folder-trust dialog even under the bypass flags in a checkout its `~/.codex/config.toml`
    does not trust. When the rule holds, `start` adds `-c 'projects={"<cwd>"={trust_level="trusted"}}'` (the whole
    table: a dotted key splits on the path's dots and is ignored) and prints `Codex folder trusted for this session
    only: …`; if the dialog comes anyway it is answered under the rule (`1. Trust and continue`), else exit 3. When the
    dialog was answered, Codex saves `[projects."<repository root>"] trust_level = "trusted"`, which stays: `close`
    never edits Codex's config (#159).

## Sending and waiting

Herdr never pushes a lane's completion to the coordinator, so every input to a lane (prompt, dialog answer, relayed
reply, stalled submission) is followed by one bounded wait on its lifecycle state (idle, done or blocked; never a
screen condition), kept running across turns: no turn ends with a working lane and no armed wait. A timeout does not
mean a prompt was never delivered: inspect before resubmitting. `done` means readiness, not acceptance.

- `send <lane> <text>` submits with `herdr agent prompt --wait --until working --until blocked`, then waits; `wait
  <lane>` only waits. `send <lane> --file PATH` submits a file's text (trailing whitespace trimmed; read on the
  coordinator's machine, also for a remote lane, whose text travels inline in the forwarded command's envelope,
  never through a remote shell). Pi's `lane_wait` passes `prompt` as an argument. A stalled submission is reported
  ("may still have been delivered") and still waited on; a lane already at a dialog gets nothing and no wait.
  `send --no-wait` submits only and leaves the armed wait running.
- A new wait (or a send that waits) of the same caller on the same target replaces the running one; the replaced wait
  exits 5 with one line naming its replacement: not an event, no re-arm (Pi's `lane_wait` stays silent on exit 5).
  The caller is the terminal the wait runs in (`REX_BLOCK`, or `HERDR_PANE_ID` in a Herdr pane), else `--as NAME`,
  else `default`; each caller's wait keeps its pid beside the target's assignment record (`.meta/wait-<caller>.pid`;
  without a record, and for a lane on another machine, `.meta/pid` here), so another caller's wait never replaces it.
- Two phases: `herdr agent wait` matches the current state at once, so the wait first allows up to 20 s for the lane to
  resume (`--until working`), then the bounded settled wait; without the first phase a wait armed right after
  answering a dialog would end at once on the stale `blocked`. The first phase is skipped when the send's submission was
  confirmed (the send record's `submitted`: `working`, `blocked` or `exited`) and no dialog is known since; an
  `unconfirmed` submission or an older record keeps it.
- Files in the lane's directory `~/.local/state/lane/<lane>/.meta/` (its start record `lane.json`, `log`, `pid`,
  `checkpoints`, its assignment record, each caller's cursor and wait marker) and, flat until they move there,
  `~/.local/state/lane/<lane>.{sent,events}`. Every record except the append-only logs and checkpoints is replaced
  atomically (temporary file, then `os.replace`), so
  laneguard, `forge-task` and `git-ff-default` read the old record or the new, never part of one; updates and
  `close`'s removal take a lock on that directory.
- A missing result after the wait means reading the pane; a timeout is inspected and re-armed or reported.
- Each harness keeps the wait running with its own waker, which starts a turn without typing into the coordinator's
  terminal:
  - Claude Code: `lane send|wait …` as a background command (`run_in_background`); `--foreground` is implied when
    `CLAUDE_CODE_SESSION_ID` is set and no Codex thread is (`--thread`, `CODEX_THREAD_ID`). It prints the outcome and
    the harness re-invokes the session when it exits.
  - Codex: `lane send|wait …` as is. It detaches in a new session, then wakes the thread in `CODEX_THREAD_ID` with
    `codex queue` (bounded at 30 s; on a failure it logs it and shows a multiplexer notification instead: Herdr's, or
    Rex's terminal notice, which records a result `announced`, not `delivered`: still unread, the next wait returns
    it). `codex queue` writes only through the shared
    app-server, so a coordinator started in embedded mode (`-c`, `--profile`, `--dangerously-bypass-hook-trust`) is not reached.
  - Pi: the `lane_wait` tool of the local `loomatic-core` package (`prompt` to send, `brief` for `send --brief`,
    `new_result` with `prompt` for `send --new-result`) runs `lane … --foreground` and wakes
    Pi with its output as a follow-up message. A replaced or shut-down wait stays silent; any other end wakes Pi.
  - Antigravity: `lane send|wait|watch … --foreground` in an async `run_command` with a short `WaitMsBeforeAsync`
    (500 ms): agy moves it to the background and wakes the session with its output when it ends.
  Never `herdr agent prompt` on the coordinator's own pane (the text merges with a half-written user draft and is
  submitted). Codex states come from screen detection, so an `unknown` Codex lane runs the wait to its timeout. The
  official Herdr integrations (`herdr integration install …`, once per machine) give Claude Code, Codex and
  Antigravity session identity only, their states stay screen-detected; Pi's extension reports lifecycle state, and
  the `loomatic-core` `blocked.ts` bridge forwards Pi's prompt events as `herdr:blocked`, so a Pi lane at any dialog
  reads `blocked`.

### Result files

A Claude lane that waits on its own background job (a shell or Monitor) reads idle or done to Herdr, so the settled wait
alone would end while the lane has not finished. Every result therefore goes to a task-owned file whose last line is
`RESULT: done` or `RESULT: BLOCKED <reason>`, and such a lane gets one `lane wait <lane> --until-file <absolute
path>` (Pi: `lane_wait` with `result_file`, which also replaces an armed plain wait): after the resume phase it ends at
that line, at `blocked` or at the timeout, never at idle or done.

- The line counts only when the file changed after the target's last `send` (its assignment record's `sent`; without
  a record, `<lane>.sent`, whose content digest at that `send` counts too), so an answered `RESULT: BLOCKED` or a
  reused lane's previous result never ends the next wait. A closing code fence and Markdown emphasis, heading or quote marks around it are tolerated.
- `send` takes `--until-file` too; without it, it keeps the one of the wait it replaces (a correction keeps it), else
  waits on the lane's recorded result file and says so, so a relayed answer never falls back to the plain settled wait.
- Each `send` writes its target's assignment record on the target's machine (a lane's `.meta/assignment.json`, or a
  bare pane's under `.pane/`; keyed to the pane instance, so a pane ID given out again starts blank) before the prompt
  goes in: its send ID, result path and time. `--new-result`, `--brief` or an `--until-file` other than the current
  one starts a new assignment (both result digests and every caller's cursor cleared) and, once the target has a
  record (`--brief`: always), is refused (exit 2) when that file is already there (used before); `--brief` goes once
  per assignment; plain contact and an addendum (no path, or the current one) keep it. A forwarded send is judged
  there and its refusal exits 2 here too. A prompt that was not sent puts the previous record back; a submission that
  failed once the prompt may have gone in, and an unconfirmed one, keep the new one, marked `unconfirmed`, and are
  never resent. `lane start` asks the pane's server and instance once and keeps
  them in the start record (`server`, `instance`), so a lane's send asks the multiplexer nothing for its key; a bare
  pane's send (and one to a lane started before) asks it each time. Where the multiplexer cannot tell, the send goes
  on without a record (its log says so), and its waits judge by `<lane>.sent` as before.
- A wait judges by that record (stage 13, #234): without `--until-file` it waits on the current assignment's result
  path (a re-armed `lane wait <lane>` keeps it and never allocates one), and each caller has its own cursor beside the
  record (`cursor-<caller>`: the result digest, checkpoint counts and once-per-send outcomes it was given, for the
  record's last send: an addendum makes it stale, so a rewrite of the same content after it is news), so two callers
  each get every outcome once. The shared `default` caller (no terminal, no `--as`: anyone may be it) keeps no cursor:
  each of its waits replays the send's result and checkpoints rather than one `default` waiter taking them from
  another. A result is news to a caller until its cursor holds its digest: a result only announced (laneguard's
  notice, or the notice of a Codex wake that failed) is returned by the next wait, and one delivered before (to another
  caller, to `default`, or before an addendum) is given again, marked "already delivered before": a duplicate at worst,
  never a loss. A cursor is written only while the record still holds the pane instance, send and send time the wait
  judged, so an older wait ending late never overwrites a newer send's.
  A re-armed wait of the same caller stays silent on a late idle or done of a result it was given. Only once the
  outcome was printed (Codex: `codex queue` exited 0) does the wait write the record's `delivered` digest, its `failure` (a failed
  outcome's line and quota detail, which `lane reroute` reads; every send and any later outcome clear it) and the
  caller's cursor. A wait or watch forwarded from another machine judges by the record here and its caller's cursor
  from that machine: it writes `delivered` and `failure` here, the cursor on the caller's machine
  ([machines](orchestration-machines.md#how-it-works)).
- A lane writes its `RESULT:` line before its turn ends, so once the line is there the wait gives the lane up to 5 min
  to reach idle, done or blocked and reports that state (still working after that: stop it or `close --wait`).
  `--close-on-done` closes a recorded lane whose line is `RESULT: done` and whose state is idle or done, never after BLOCKED
  and never on an `unknown` state: it waits up to 5 min more for idle, done or blocked, else leaves the lane open and
  says so (inspect it, then `lane close --wait` or `--force`).
- Screen tails may be incomplete: read the complete result file (`lane result <lane>`: the file from the lane's machine
  with a complete / stale / in progress / missing header, bounded to 200 lines) rather than clipped output.
- Delegated roots return BLOCKED with evidence and choices. The coordinator reads the actual question and answers
  within scope or asks the user ([questions](../skills/orchestration/SKILL.md)).

### Checkpoints

A wait that ends only on settle, timeout or a final `RESULT:` line cannot hand a decision over mid-task. A lane runs
`lane checkpoint "<text>"` (or `--file PATH`) in its own pane at each decision point; it finds its lane from its pane
(the agent name `start` gave it, else its start record on the machine it runs on) and refuses with exit 1
in a pane that is no lane. It appends a timestamped JSON line to `<lane>/.meta/checkpoints` in the state directory of the
machine it runs on and shows the Herdr notification `Lane <lane>: checkpoint` there; on a lane machine the
coordinator's forwarded wait or watch reads that log there, so a remote lane's checkpoint wakes a `wait` or `watch`
like a local one.

- An armed `send` or `wait` ends on a checkpoint recorded after the last send (a count taken before the prompt goes
  in, kept in `<lane>.sent`, so a re-armed wait never reports the same one twice) and prints `Herdr lane <lane>:
  CHECKPOINT <text> (still <state>); re-arm: lane wait <lane> [...]` (on Rex `Rex lane <lane>: …`: every message
  names the lane's multiplexer) with exit 4, used for nothing else. The lane keeps working; the coordinator acts and
  re-arms with the printed command.
- Kinds (`--kind`): `summary` (default) is news a watch may batch; `question` (the lane needs an answer) and `alert`
  (something broke or is at risk) wake the coordinator at once ([batching](orchestration.md#coordination-procedure-and-limits)).
- Removed in #138: `--checkpoint-file`, `--checkpoint-pattern` and `--no-checkpoints` (a lane records a checkpoint
  with `lane checkpoint`).
- A final `RESULT:` line wins over a checkpoint (its outcome lists the checkpoints recorded since the send).
- Checkpoints are read with the result file, on each lane state change and at the backstop, at most 15 s while they are
  watched; a wait without `--until-file` uses the same event-bus watch.

## Herdr's event bus

Herdr streams events on its API socket (`events.subscribe`; `tools/mux/lib/herdr_events.py`, installed as
`~/.local/lib/mux/herdr_events.py`, is a small stdlib client): `pane.agent_status_changed` on every agent state change,
`pane.updated`, `pane.exited`/`pane.closed`/`pane.moved`, and `pane.output_matched` once on the first match. Each helper
subscribes, checks the current state once, then acts on events only. Without the module or the socket (an older
server, a shell outside Herdr) the helpers fall back to polling and say so in the lane log.

- `lane --until-file` re-reads the file when the lane's state changes (a lane ends its turn after writing its result),
  ends at once on `blocked` or when the lane's pane exits or closes, and follows a moved pane through its agent
  name. A 60 s `stat` of the file (`LANE_FILE_BACKSTOP_S`) covers a transition screen detection misses.
- Idle or done without the line does not end the wait (a lane may wait on its own background job), with two
  exceptions. A lane that settles with a harness error marker on one of its last 6 screen lines (a line that starts
  with Codex's `■`, Claude's `API Error`, its usage-limit, login or selected-model banner; never bare words such as
  `forbidden`, `quota` or `Error:`) ends the wait at once quoting that line ("read the pane first; re-arm if it only
  waits"). When that line is its harness's quota or credit error, the outcome also sets the route's marker and
  names `lane reroute <name>`, the one command that restarts it on its role's next route
  ([recovery](orchestration-routing.md#route-chain-and-quota-markers)); nothing restarts it by itself. One that stays idle without the line and without a state change for `LANE_IDLE_GRACE_S` (300 s) ends it
  quoting its last screen line, so the coordinator reads the pane and re-arms only for a real background job.
- The grace does not run out while the lane's own background job runs: a shell (`sh`, `bash`, `zsh`, `dash`, `ksh`,
  `fish`) below the lane's harness, a descendant of the pane's shell (`herdr pane process-info` `shell_pid`) but not its
  direct child, started at least 60 s after its harness and running for at least
  30 s; MCP servers and helpers start with the harness and stay excluded. The wait logs it once (pid and command
  names, never arguments), keeps waiting and counts the grace from the last time it saw the job; `--timeout-min`
  (default 60) still bounds it. A wait with no send marker, or a pane Herdr gives no process info for, keeps the plain grace.
- `herdr-service` (mux-service's one core, `mux_service`) subscribes to no event: its runner, which the pane's shell
  execs, records each run and exit in the service's record. `stop` sends Ctrl-C and waits on that record (a 1 s
  `pane process-info` probe, of the pane where it is now, only for a pane whose runner never recorded itself);
  `start --ready` waits for the runner to mark the service up (the regex on the service's own output after the run's
  marker, a bounded tail of 200 lines per poll) and reports at once a service that exits or whose pane closes. An
  older pane's typed line still runs `herdr-service exited` after its command; laneguard hooks
  `pane.closed`/`pane.exited` for recorded service panes (`mux-service closed` with `MUX_BACKEND=herdr`, below).
- `lane-heavy` keeps its 2 s flock check but shows a queued command in the sidebar (`pane report-metadata`), cleared
  when it gets a slot or gives up.

## Many lanes, local or remote

All of these work the same for local and remote lanes.

- `start --cwd <repo> --wt-branch <type>/<slug> [--base origin/main]` makes the lane's Worktrunk worktree on the lane's
  machine after fresh main (`wt -C <repo> switch [--create] … --no-cd --no-hooks --format json`; an existing branch or
  worktree is reused; a branch only origin has is fetched and tracked, and a `--base` other than `origin/<branch>` is
  then refused; `--base` without `--wt-branch` is silently ignored) and starts the lane there; the worktree line names the base and upstream. A second live lane in that
  worktree, a running `mux-job` of any owner whose resolved cwd is it or lies inside it, or another start claiming it
  (one claim per resolved path, from the check until the record names it; a start forwarded there takes the same claim)
  is refused (`--share-cwd` for a read-only one); without `--wt-branch` a shared cwd only warns.
- `put <lane> <file>` copies a brief (at most 1 MB) into the lane's directory on its machine and prints the path;
  `send --new-result` allocates `result-<timestamp>-<n>.md` there (its name reserved in the lane's `.meta/reserved`,
  never one already reserved or there, so two in one second differ; the file stays missing until the lane writes
  it), names it in the prompt (in English, with the `RESULT:` rule) and waits on it, so a reused lane
  never meets the previous task's line.
- `brief <lane> --task <file>` writes the whole assignment: the coordinator's objective and acceptance, the lane's fields
  (cwd, branch, ownership, authority, skills, checks, services) and the standing rules (`STANDING_RULES` in
  `lane`: a lane never loads the skill, and a coordinator rewriting them could drop one), with a new result file;
  `send --brief` submits the kickoff prompt and waits on that file. It refuses a task with no Objective or Acceptance
  section and a writer with no branch. A delegated root loads its own instructions, not the coordinator's conversation:
  whatever it must do or avoid has to be in the assignment, including the forge line (a delegated root's own contract
  grants issue, push and draft-PR authority, so the assignment states what it may do: for a writer usually "commit
  locally only"). The assignment names shared or rate-limited services and how lanes use them, and asks for minimal,
  masked reads where data holds secrets, since a transcript keeps whatever a lane prints.
- `watch <a> <b> …` is one wait across lanes, ending at the first fresh unseen result, checkpoint, blocked lane, gone
  agent or settled/quiet lane (once per send); closed lanes are dropped. It never replaces a lane's wait and counts as
  armed for `status` and laneguard while it runs (each caller's `.meta/watch-<caller>.pid` beside the lane's record,
  the caller as for `wait`, `--as NAME` included; a watch over a lane on another machine, `.meta/watch` here). Its own
  caller's covering watch replaces it (exit 5); another caller's keeps running beside it. A watch over lanes here and on
  other machines runs this machine's lanes in a local child, whose deliveries the watch writes to their records and
  this caller's cursors once printed; its one `Re-arm:` line names every lane without an ending outcome once every
  group that reported names its lanes (each group's own line stays when an older lane there names none), and none
  follows a refused or failed watch.
- Language: coordinator-lane traffic (assignment, prompts, addenda, questions, result files and summaries) is in the
  profile's lane language, and a coordinator or root the user talks to alone answers in the profile's user language;
  the user's language appears in lane output only as quoted copy. Both come from `~/.config/loomatic/profile.toml`
  (`[language]`, default English for both; `contracts/profile.example.toml`); the root contracts carry the rule, so a lane
  follows it without the skill.

## One engine, an event-driven watch and the job notice

`mux_lane/engine.py` decides a lane's situation for `wait` (event and polling paths), `watch`, the remote `watch`,
`poll` and `lanes` ops and `status`: `judge` maps one observation to exactly one outcome by precedence result >
checkpoint > blocked > gone > failed (harness error) > idle-on-job > settled (no result file) > quiet (idle past the
grace, no own job) > idle, plus working and error (unseen); a `Tracker` follows one lane across events, backstops or
polls and keeps its idle clock, the last sighting of its own job and the outcomes it reported. The result file with the
target's assignment record and the caller's cursor ([result files](#result-files)) stays the truth, the agent state a
hint; nothing touches the lane.

- A follower subscribes, then reads every lane again (a change before the subscription is never lost); a stream that
  drops mid-wait is subscribed again (up to 3 times, then polled) and every lane is read again the same way. A settled
  state its multiplexer stamped before the send's snapshot (Rex's `updated_at`, of a stream report or of the report a
  look read; Herdr keeps no time) is the idle before the prompt went in and never ends the wait. A lane that wrote its
  result, then exited, is given its result, never `gone`, wherever the wait learns of the exit (a reconnect, the
  resume phase, a polling round). A bare pane's wait runs the engine with or without a result file.
- Its own job is a background shell below the lane's harness, or a running mux-job it owns (`mux-job status`: its
  owner lane and, when both recorded one, the lane's start generation; a bare pane's: its owner pane): an idle lane on
  either is not settled.

- `watch` follows this machine's lanes with one event-bus subscription for all their panes (moves and exits followed as
  `wait` does), file and checkpoint backstops of at most 15 s and state backstops of 60 s, and without the bus a 5 s poll,
  logged once. Each other machine gets one forwarded `watch` of its lanes there (held: it runs as long as the watch,
  with this machine's cursors); the first outcome on any machine ends the others. It writes the lane's `.meta/remote-pid` there,
  which laneguard there counts as waited on ([forwarding](orchestration-machines.md#how-it-works)). Its one `Re-arm:`
  line names every lane without an outcome that ends its work, on every machine: those stopped by the first outcome
  elsewhere (still working, or holding a result nobody read) included, so it never says "nothing left to watch" while one
  is left.
- Failed (harness error), settled, quiet and the job notice are reported once per send in `wait` and `watch` alike (the
  caller's cursor, else the send marker's `reported`) and forgotten when the lane is seen working, so a re-armed wait on the same idle lane waits
  for its next change instead of repeating the outcome. Both count the idle grace from their own first idle sighting.
  `watch` lists a result's checkpoints in the result line.
- **Batching.** Lanes that finish together: a wake that ends a watch of several lanes takes the events of the next
  second (`COALESCE_S`) and every one already queued, then reads every other lane again, so two lanes that write their
  `RESULT:` in the same second are reported together; a lane whose result arrives later is reported by the re-armed
  watch at once. Checkpoint batching and its window: [orchestration.md](orchestration.md#coordination-procedure-and-limits).
- **Job notice.** An idle lane whose own background job still runs and that has no `RESULT:` line is reported after
  `LANE_JOB_NOTICE_S` (1200 s) once per send, naming the job (pid, shell and command names) and its age, as a
  non-settling event: exit 4 like a checkpoint (Codex wake ": job notice"), the lane left as it is; the coordinator
  reads the pane and re-arms, or answers. A lane machine's engine gives it only when the coordinator asks (`notice` in
  the marker or spec).
- With Rex lanes the watch keeps one `rex events` stream across its rounds and checks records and send markers by their
  stats every 10 s; another machine's rows wake it at once through an `os.pipe()`. With Herdr lanes
  the pipe cannot wake the stream, so the watch keeps a 1-2 s tick for another machine's news.

## Delivery records and an event log per lane

What a coordinator was told about a lane, and what is still owed, lives on the coordinator's machine:

- `<lane>.sent` is the delivery record. Besides the send marker the lane's machine judges by (`time`, `file`, `sha256`),
  the checkpoint cursor (`checkpoints`) and the once-per-send outcomes told (`reported`), each `send` writes `v: 2`,
  `send` (its event) and `by` (its pane), then `submitted` once the prompt went in (`working`, `blocked`, `exited` or
  `unconfirmed`); a wait, watch or `result` that tells the coordinator something adds `delivered` (the result told for
  this send: event, `via`, pid, `RESULT:` line, digest) and `last` (the last outcome told). A new send replaces it all.
- `<lane>.events` is the append-only history, one JSON line per event, numbered (`seq`) under the state directory's
  lock. Events: `start`, `send`, `send-failed`, `armed`, the outcomes told (`result`, `checkpoint`, `blocked`, `gone`,
  `failed`, `settled`, `quiet`, `job`, with the wait or watch and its pid), `read` (`result` showed it), `ack`, `ended`
  (timeout, replaced, stopped, coordinator_gone, unreachable, herdr_unresponsive, error, not_delivered) and `close`.
  It is per lane, not per coordinator: the lane is the unit of start,
  close and prune. Lines keep `RESULT:` lines, capped checkpoint texts, states, digests, pids, panes and times, never a
  result body, a brief or a prompt. `start` begins a lane's history; `lane history <lane>` prints it (`--all`, `--json`,
  `--lines N`), also inside a lane.
- A wait or watch stages what it tells and writes it once the coordinator has it: after printing (foreground), or once
  `codex queue` took it; a failed wake logs `ended not_delivered` and leaves the outcome owed, so the next wait tells it
  again. The reported outcome and the checkpoint cursor move with the event, in one lock.
- `status` derives `result unread` only when no wait, watch or `result` told this send's result, plus the `told:` and
  `not told yet:` lines (`--json` `told`, `owed`).
- The lane's machine writes none of it: a forwarded command runs there on a scratch copy of these records (the
  caller's cursors) and sends its changes back. Unchanged: `.seen` (on the result file's machine, written by laneguard
  too), checkpoint counts, pid files and `.replaced`, `.checkpoints`, the `.log` prose, the start records.

### Delivered is not handled: results need an acknowledgement

Printing a result is not handling it: two lanes that end within the coalescing second print in one watch, and a
coordinator can read only one event line. So `<lane>.sent` separates `delivered` (a wait or watch printed it) from
`acked` (acknowledged, `via` `result`, `close` or `send`, with an `ack` event in `.events`).

- `lane result <lane>` acknowledges what it shows; `close` and a new `send` acknowledge too; `--close-on-done`
  acknowledges the result it closes on (removed in #138: `lane ack`, use `lane result`).
- Before arming, and before replacing the coordinator's running watch, `watch` and `wait` (not `send`) read the delivery
  records: a lane named holding a delivered, unacknowledged result makes them exit 2 at once, not armed ("not a lane
  result"), printing each result line with its `lane result` command and the pruned `lane watch` (or `lane wait`)
  command; the running watch is left untouched. When every lane named settled with an acknowledged result (nothing can
  end the watch), they exit 2 at once too, naming them. A local result file rewritten since (a new digest) is news; a
  lane on another machine never counts as settled here (its file is not read: no SSH). The exit wakes every harness,
  foreground runners included (Pi's `lane_wait` wakes on every exit but 5).
- Only what is proven blocks: a lane counts as settled with its result only while its result file still holds a
  delivered or acknowledged digest (a file deleted, unreadable or never digested arms the wait). `wait --until-file`
  judges the file it names; a delivery records its file, so `lane result` works for an agent `start` never recorded
  (Pi's `lane_wait` without `start`); a `wait` ignores the delivery record a closed lane left behind; `lane result` of a
  rewritten result acknowledges the new digest. A `delivered` without `ack` (an older record) reads as acknowledged.
- A watch's output ends with a block: `Summary (N events):` one line per event, `Pending unacked:` (the coordinator's
  other open lanes holding an unacknowledged result) and `Re-arm:`, pruned of the lanes that settled with their result or
  are gone. Each lane's own event line goes to its own `.log`.
- Every check reads local records only: no multiplexer call, no SSH, no remote op or protocol change.

## Lanes nobody waits on

A lane that turns `blocked` while a `lane wait` is armed wakes its coordinator. One that turns `blocked` after the wait
ended (a timeout not yet re-armed, a coordinator that forgot or went away) would sit at its dialog unseen. The herdr
component installs a second plugin, `loomatic.laneguard` (`tools/mux/herdr-plugins/laneguard`, linked like autoname): a thin
Herdr hook that passes each event to the lane guard, the lane engine's generic handler (`mux_lane/guard.py`, over the
Herdr provider; without the installed lane library it does nothing), which notifies through the provider's `notify`. On
each `pane.agent_status_changed` it looks for a lane recorded on its machine: by the pane in a start record (lanes started
here, or [forwarded here from another machine](orchestration-machines.md#how-it-works)), else by the pane's label.
When no wait is armed on it (its `.meta/pid`, or a forwarded wait's `.meta/remote-pid`, names a live lane wait on that
lane) it notifies:

- `blocked`: the lane, the command to read the dialog (`herdr --machine <label>` for a lane started elsewhere) and the
  re-arm command;
- `idle` or `done` with a fresh final `RESULT:` line in the lane's current result file (its assignment record's result
  path, else the start record's; written after the last send): "a result nobody is waiting for", once per result and
  never for one a wait delivered (the record's `delivered` digest; a lane forwarded here from another machine is left
  to its coordinator, whose delivery record is there). Both digests are the current assignment's: a new one (`--brief`,
  `--new-result`, a named follow-up) clears them, so its result is news even with the same text. The notice records
  its digest as the record's `announced`, never `delivered`: the notification reaches the user, not the coordinator,
  so the next wait still returns it. It decides and writes under the record's lock in one step, so two overlapping
  events (`idle` then `done`) tell the user once and a wait that delivers the result meanwhile keeps it silent. A lane with no assignment record (its multiplexer could not tell the pane's
  instance, or a send from before records) is judged by the legacy markers until they retire: `<lane>.seen` (a wait
  delivered it, counted only when newer than the last send) and `<lane>.announced`.

When the pane that turns `idle` or `done` is the recorded coordinator of lanes, it checks them, since a coordinator wakes
only when its own wait or watch exits: a lane with no armed wait (its `.meta/pid`, `.meta/watch`, `.meta/remote-pid`,
a caller's `.meta/wait-<caller>.pid` or `.meta/watch-<caller>.pid`) that is `working` or
`blocked`, or settled with a fresh `RESULT:` line no wait delivered (listed as "result unread": one only announced to
the user is unread too), needs a wait nothing will arm. A lane started from
this coordinator on another machine is asked nothing, its state lives there: unless a wait delivered its result since the
last send it is named as "state not known here". Mirror records are skipped. Because a Claude Code coordinator arms its
watch right before its turn ends, laneguard re-checks after a short settle (`LANE_GUARD_SETTLE_S`, default 3 s, at most 5)
and stays silent if the coordinator works again meanwhile; then it notifies once, naming the coordinator pane, the lanes
and `lane watch <lanes…>`. One idle spell notifies once (`.laneguard-idle-<pane>` in the state directory, created
atomically; it goes when the coordinator turns any other state, its pane goes away, or a check finds nothing to tell).

On `pane.exited` and `pane.closed` of a pane that is the recorded coordinator of open lanes it notifies once with their
names; `lane status` in the next coordinator lists them as orphaned. An armed wait handles states itself, so laneguard
stays silent then. It is a safety net, not a waker: it cannot start a coordinator's turn, and toasts are in-app only.
Rex has no counterpart ([mux](mux.md#lane-guard-on-rex)): there the armed waits are the only safety net.

The same plugin covers herdr-service panes: on `pane.exited` and `pane.closed` of a pane a running service's record
names, the handler runs `mux-service closed <pane>` with `MUX_BACKEND=herdr` (found on the
server's PATH or in `~/.local/bin`), that is `herdr-service closed`, which stays quiet for a deliberate `stop` or an exit
already reported, tells once when both events fire, and otherwise notifies with `herdr-service restart <name>`
([Persistent services](herdr.md#persistent-services)). On Rex `mux-service closed` exits 69 naming the gap.
