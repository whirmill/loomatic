# Root-only orchestration

Pi, Claude Code, Codex and Antigravity (`agy`) delegate only to **root** sessions: every lane, same-harness work
included, is a separate root CLI session in its own tab of the terminal multiplexer, Rex or Herdr (peers: the session
decides, else the machine's [backend choice](loomux.md#backend-choice)), driven by the same `lane` commands. No native
subagents, agent teams, custom scheduler or API bridge. Why: [principle 3](principles.md#3-root-sessions-only-rex-and-herdr-are-peers).

This is the one orchestration document. The `orchestration` skill (`skills/orchestration/SKILL.md`) is the
coordinator's procedure and points here; `lane --help`, `lane <command> --help` and `lane help <topic>` give the
syntax; [loomux.md](loomux.md) is the reference of the multiplexer tools (backends, capabilities, machine registry, `loomux-job`,
`loomux-service`).

## 1. The model

- **Three owners.** *Worktrunk* creates task branches and worktrees and does scoped cleanup ([Worktrunk](#worktrunk));
  no raw git branch/switch/worktree. *The multiplexer* owns layout, sessions, readiness and restore; it never selects a
  model or account, forwards question RPCs, grants permissions or certifies results. *The native CLI root* owns its
  authentication, tools, instructions, memory and permissions, and inherits neither the coordinator's conversation nor a
  subagent profile.
- **The coordinator** owns authority, questions, verification and integration. A root session is a scoped assignment,
  not permission to start a backlog. Lanes never delegate, except a [coordinator lane](#8-coordinators).
- **An advisor** ([advisors](#advisors)) thinks with the user and advises the coordinator: read-only, no authority,
  and its read is no review.
- **Delegation is a lane** ([#370](https://github.com/whirmill/loomatic/issues/370)). A root delegates or reviews only
  by `lane start --role`: running another harness non-interactively (`codex exec|e|review`, `claude -p|--print|--bg`,
  `agy -p|--print|--prompt`, `pi -p|--print|--mode json|rpc`), directly or as a `loomux-job`, skips the role's route,
  the brief, the result file and the model-line check, and has put reviews on models unfit for review. A project
  command that says otherwise (a `.claude/commands/*.md` running `codex exec`) changes nothing; a run the user asks for
  is no delegation. Inside Rex or Herdr Claude Code's `bg-guard` hook denies such a command, naming `lane start <name>
  --role review` ([background launches](loomux.md#background-launches)).
- **Authority is the brief.** The contract, the coordinator's review and the server's rules (rulesets, required checks)
  are the controls; the strongest guarantee is a credential the lane does not have (logins and credentials are the
  user's). Production data writes need explicit authority from the user, the brief or the project, and a read-only
  database role is the control that holds ([principle 6](principles.md#6-fail-closed-where-a-mistake-is-expensive)).
  Code keeps two role checks: only a root and a coordinator lane start lanes, and an [advisor lane](#advisors) runs
  only lane's read commands and `checkpoint`.
- **The skill.** The `orchestration` component (default) installs it as real files in `~/.agents/skills/orchestration/`
  (Pi, Codex, agy) and `~/.claude/skills/orchestration/`; a partial sync of pi/claude/codex needs `orchestration`
  added. Bootstrap never launches a root or incurs inference. A running session adopts a new configuration after a
  reload or restart (`/reload` a Pi root once its owned children stopped).
- **Root-only per harness** (user configuration, not an admin boundary): Claude Code denies `Agent`; Codex keeps
  `agents.enabled` and `features.multi_agent_v2` false and drops the deprecated `features.multi_agent`, whatever a
  stale `config.local.toml` says; agy's managed
  `loomatic-root-only` hook denies its subagent and swarm tools ([Antigravity](antigravity.md#root-only)); Pi has no
  subagent package.

## 2. Starting a lane

Read the installed skill and the multiplexer's own (`rex` skill, `herdr --skill`) first, and require `REX_BLOCK` or
`HERDR_ENV=1`. `lane start <name> --role <role> --cwd <repo> --wt-branch <type>/<slug>` places and starts a
lane in one command (the role is [routed](#7-routing-and-spend); without one, `--kind agy|claude|codex|pi`, `--model`,
`--effort`):

- **Placement.** A task-owned tab (a window on Rex) in the coordinator's workspace, named after the branch slug, without
  focus; an [advisor](#advisors) opens beside the coordinator's pane instead. Never type into a user's session; arrange panes only when the user asks.
- **Unique names.** A name with a start record, or a live agent of that name, is refused; the record is created
  exclusively and a failed start removes only what it created. A remote lane's name is unique on both machines.
- **Lane marker.** `LOOMATIC_LANE` and `LOOMATIC_LANE_GENERATION` go into the lane's environment; hooks, `loomux-job`,
  `loomux-service` and `lane-heavy` key on them, and a harness restarted there is still the lane. An owner-facing lane
  also gets `LOOMATIC_LANE_REPORTS_TO=user`, and an advisor lane `LOOMATIC_LANE_NOTIFY=owner` (#545): each lets the
  lane's questions through to the [root notifier](notify.md), which then checks its start record.
- **Full access,** in the task worktree, so a lane never stops for a person: Claude `--permission-mode
  bypassPermissions --no-chrome` with the [lean context](claude-code.md#lean-context) variables and, on Opus,
  `--autocompact 600k` unless its role is of class `coordinate`; Codex `--dangerously-bypass-approvals-and-sandbox
  --dangerously-bypass-hook-trust`; agy `--dangerously-skip-permissions` ([Antigravity](antigravity.md#lanes)); Pi as
  configured, with `--no-mcp` and [a lane's tools](pi-harness.md#the-tools-of-a-lane) only. Scope still comes from the
  assignment: no paid smoke prompts, login automation, fallback beyond a declared chain or trust beyond
  [workspace trust](#workspace-trust).
- **Startup.** `start` checks the target CLI's login, runs [fresh main](#fresh-main), and prints the model line from the
  lane's screen: check it before briefing. agy shows its model's display name ("Gemini Carbon (High)"), not the ID: the
  start looks for the name `agy models` gives the ID, for up to 10 s while agy draws its banner. Exit 3 is a startup
  dialog or sign-in, left untouched: read it in full and handle it as a question.
- **Advisors** ([advisors](#advisors)). `--role advisor` starts an advisor lane, placed elsewhere only with
  `--machine`. `--role coordinator --owner-facing` (from a root, on this machine only) starts a coordinator lane that
  answers to the user in its own pane.
- **Bounded calls.** Every multiplexer call (`LANE_CALL_S`) and forwarded command is bounded, so a wedged server ends a
  wait with the re-arm text.
- In zsh pass optional flags as an array (`${m:+--machine $m}` is one word): `args=(start x --kind claude --cwd "$wt");
  [[ -n $m ]] && args+=(--machine "$m"); lane "${args[@]}"`.

### The worktree

`--wt-branch <type>/<slug> [--base <ref>]` makes the lane's worktree on its machine (`wt switch --no-cd --no-hooks`) and
names its base and upstream. An existing branch or worktree is reused; a branch only origin has is tracked (another
`--base` is refused); `--base` alone is ignored. Where pull requests target a develop branch, a writer starts with
`--base origin/develop`. A worktree another live lane, a start or a running `loomux-job` (any owner, its cwd inside) holds
is refused (`--share-cwd` for a read-only lane; without `--wt-branch` a shared cwd only warns), and so is a
`--wt-branch` start when `loomux-job status` cannot answer.

**Read-only review worktrees.** A review gets a worktree at the pinned commit (`--wt-branch review/<slug> --base
<sha>`), never a primary checkout, which fresh main moves. A branch someone else wrote (a colleague's or external PR, a
third-party repository) is read as data from a default-branch worktree (`git fetch`, `git diff <base>...<sha>`, `git
show`, `git grep <pattern> <sha>`) and runs only when the brief says so: checking it out would load its hooks, MCP
servers, instructions and skills into a full-access harness, and Claude shows no trust dialog in a worktree.

### Fresh main

Before the root starts, `start` runs `git-ff-default <cwd>` on the lane's machine (git component): a `--ff-only`
fast-forward of the repository's primary checkout on its default branch, bounded at 60 s, never fatal, its line printed.
A checkout in use by a live lane, a service, another Herdr pane or a Rex block is skipped (the caller never counts;
`git-ff-default --force <path>` updates anyway). `forge-task finish` runs it on the saved machines after a merge and
interactive shells on entering a primary checkout, so checkouts stay current without a timer.

### Workspace trust

A folder-trust dialog is answered, or pre-empted for the session, only when the coordinator's machine trusts a checkout
(Claude: a `projects` key with `.git` and `hasTrustDialogAccepted` in `~/.claude.json`; only those keys are read) whose
normalized origin (`host/owner/repo`, as Engram's) equals that of the lane's `--cwd`. Otherwise, and for any other
dialog: exit 3, untouched. Claude keys trust by the main checkout, so local worktree lanes never prompt. Claude: `start`
selects `Yes, I trust this folder` once the cursor is seen there (`workspace trust accepted: …`). agy: the directory
goes into the launch's session-only `trustedWorkspaces`. Codex (which asks even under the bypass flags): `-c
'projects={"<cwd>"={trust_level="trusted"}}'` (the whole table: a dotted key splits on the path's dots). A dialog that
comes anyway is answered under the rule; what a harness saves then stays (`close` never edits its settings).

### Admission: the lane cap

A machine admits lanes up to its **lane budget** (`int(cores / 1.5)`, or `LANE_HEAVY_LANE_BUDGET`). `start` prints the
target's cap line and refuses at the cap, listing its idle or done lanes. The count is that machine's live lanes on both
multiplexers (asked through the provider interface; a forwarded lane counts once) plus its starts in flight, under the
machine's admission lock, so N concurrent starts on K free places admit K; no coordinator pane, load or CPU counts. A
multiplexer not answering within 20 s is named (`not asked: rex (timed out, …)`) and the start refused when its lanes
could reach the cap. `--force` lifts only the cap (logged `forced`). A start elsewhere is admitted there.

### Worktrunk

The `worktrunk` component (default) gives Pi, Claude Code and Codex one setup; agy uses `wt` directly, without hooks.

| | Create / switch | Native worktrees | Activity in `wt list` |
|---|---|---|---|
| Pi | `worktrunk` tool (off in [lanes](pi-harness.md#the-tools-of-a-lane)), `/wt` (moves the session) | none | pi-worktrunk |
| Claude Code | `wt`, or `--worktree` / `EnterWorktree` (moves the session) | routed through `wt switch --create` / `wt remove` by managed hooks | managed hooks |
| Codex | `wt` | Desktop worktrees not used for repository work | managed hooks |
| Antigravity | `wt` | none | none |

- Branch `<type>/<slug>` (`feat`, `fix`, `docs`, `chore`, `refactor`, `test`, `perf`, `ci`; a lowercase kebab-case slug,
  no harness prefix); the lane is named after the slug. The path comes only from `~/.config/worktrunk/config.toml`:
  `{{ repo_path }}/../{{ repo }}.{{ branch | sanitize }}`.
- Claude's managed hook approves only entering a Worktrunk worktree of the same repository at that path. Never pass
  `--yes` to Worktrunk. After a Worktrunk bump run `installer/sync check check_worktrunk_runtime.py`. `wt remove` deletes
  only integrated branches.

### Hydrating dependencies

`lane start` never installs dependencies (many lanes would install at once). When a task needs them, run
`lane-heavy wt-hydrate` in the worktree (`--dry-run` plans only, `--from <branch>`, `--no-install`): it copies the
gitignored files a `.worktreeinclude` selects (never secrets or virtual environments: a deny list joins
`step.copy-ignored.exclude`, and a directory holding a denied name or `pyvenv.cfg` is left out), then installs locked
only from the root lockfiles (`pnpm install --frozen-lockfile`, `npm ci`, `yarn install --immutable` or
`--frozen-lockfile`, `uv sync --locked`; no lockfile, nothing; two JavaScript lockfiles, refused). It always runs in one
heavy slot (without `lane-heavy`: exit 69). Exit 1 a step failed, 2 usage, 75 the slot wait expired. Here: no
`.worktreeinclude`; it runs `npm ci`.

### Development .env files

`wt-hydrate` never copies secrets, and `lane start` never hydrates them either. When a lane's task needs the project's
development `.env` files, the coordinator runs `wt-env hydrate` in the lane's worktree (`--dry-run` plans only, #411):
it copies the primary checkout's gitignored, untracked `.env`, `.env.*` and `*.env` files byte for byte at mode 0600,
never over an existing file, never a template (`.example`, `.sample`, `.template`, `.tpl`, `.dist`) or a staging or
production file, and only where the worktree's Git ignores the path. A worktree may then change them: `wt-env check`
lists by key name what it added or changed and the template keys it lacks (exit 3 when it holds keys the primary
checkout does not), `wt-env archive` keeps its diverged files in
`~/.local/state/loomatic/env-pending/<org>/<repo>/<branch>/<path>` (each of `<org>`, `<repo>` and `<branch>` one
directory, `/` written `%2F`: `feat%2Fx`, a GitLab `group%2Fsub`; an earlier archive kept as
`<path>.replaced-<time>`, then `-1`, `-2`, never overwritten), and `wt-env pending` lists them for the owner to apply
by hand. `forge-task finish` refuses to remove a worktree whose diverged `.env` files are not archived, or cannot be
read, before merging and again under the wt-env lock right before the removal: rerun it with `--archive-env` or
`--discard-env`. No read or write goes through a symbolic link. Values are never printed, logged or recorded in state
metadata (snapshots, records: key names and per-machine keyed digests); only the archived copies in `env-pending`
hold them (0600).

Between machines (delivery 2 of #411), this machine's primary checkout is the reference and nothing is ever pulled:
`wt-env push --machine <label> [--overwrite] [<origin>...]` sends the files `hydrate` would copy (never a template, a
staging or a production file) to the primary checkout of the same normalized origin on that saved machine (found
there by the clone locator, [SSH, clones and memory](#ssh-clones-and-memory)); `<origin>` defaults to the current
repository and may be a remote URL, `host/owner/repo` (this machine's one clone of it under `$SOURCES_ROOT`) or a
checkout's path. It runs `lane env-files --machine <label>` (unlisted) with the request on its stdin, and lane sends it
as the envelope's payload over the forwarding channel ([Forwarding](#forwarding)): the files travel on stdin only,
never on a command line nor in a file there. The target checks every path itself (the selection by name, its own
clone's ignore rules, an existing real directory, never a Git directory, a nested repository or a symbolic link) and
writes byte for byte at mode 0600 inside that clone only; a file that differs there is kept (exit 1, its key names listed) unless
`--overwrite`, which first keeps its earlier bytes there in
`~/.local/state/loomatic/wt-env/backups/<origin>/<time>/<path>` (`<origin>` one directory, `/` written `%2F`; 0600;
`<time>-1`, `-2`, ... never over an earlier backup), never beside the file, where it would itself look like an env
file. Only a root or a coordinator lane pushes; never automatically, never from `lane start`.
`wt-env status --machine <label> [<origin>...]` says per file `same`, `differs` (keys only here, only there, changed),
`missing there` or `missing here` (its key names there), exit 3 when anything is not the same: it sends each file's and
each value's HMAC-SHA256 with a one-time random key, the target compares and answers with states and key names only,
so neither a value nor a digest comes back; the target reads only a file a push would write there (the same checks),
any other is `refused`. `--json` prints either outcome as JSON alone on stdout (the files left out on stderr).

## 3. Assignment, result file and checkpoints

A delegated root loads its own instructions, not the coordinator's conversation: whatever it must do or avoid is in its
assignment. `lane brief <lane> --task <file>` writes it: the task's Objective and Acceptance (required), the lane's
fields (`--writes` or `--read-only`, `--forge`, `--skill`, `--check`, `--service`), the standing rules (a plain lane
never loads the skill; a coordinator lane does) and a new result file; a writer needs a branch. `lane send <lane>
--brief` submits it once and waits.

- **Forge line.** A root's own contract grants issue, push and draft-PR authority, so the brief limits it: without
  `--forge` a writer commits locally only and a reader does nothing.
- **Advisor and owner-facing briefs.** An advisor lane's brief is `--read-only` (`--writes` is refused), its
  ownership line `advisor: read-only`, with its own standing rules in place of the usual ones. Its brief opens it, and
  its kickoff says so: the advisor writes the brief's result file only if the brief asks it something, and a question
  that expects an answer comes as a consultation with its own file (#533). An owner-facing
  coordinator lane's brief says `Started by`, tells it to ask and answer to the user, and sends nothing up.
- **Services and secrets.** Name shared or rate-limited services and how to use them; ask for minimal, masked reads
  where data holds secrets (a transcript keeps what a lane prints).
- **Files.** `lane put <lane> <file>` copies a file (1 MB at most) into the lane's directory; `send --file PATH` sends a
  file's text (inline in the envelope for a remote lane, never through a remote shell).
- **Language.** Lane traffic is in the profile's lane language, the user is answered in its user language
  (`~/.config/loomatic/profile.toml` `[language]`, default English); the root contracts carry the rule.
- A new task on a kept lane gets a new brief or `send --new-result`; a correction is a plain `send`. While a lane owns a
  worktree or an external system, nobody else writes to it.

### Result files

Idle never ends a wait (a lane may wait on its own job): every result goes to a task-owned file whose last line is
`RESULT: done` or `RESULT: BLOCKED <reason>`. `send --new-result` allocates one (a reserved, never reused
`result-<timestamp>-<n>.md`; Pi: `lane_wait` with `prompt` and `new_result`) and names it in the prompt; `--brief`
uses the brief's. The lane's **assignment record** (`.meta/assignment.json` on its machine; a bare pane's in `.pane/`)
keeps it, so every wait, a re-armed `lane wait <lane>` included, waits on it.

- **Fresh by digest.** Each assignment has a new file, and each send records the file's digest as found (`at_send`): a
  `RESULT:` line in an unchanged file is no result of that send, for any caller. Markdown marks and a closing fence
  around the line are tolerated.
- **The record** is written before the prompt goes in (send ID, result path, time, keyed to the pane instance).
  `--new-result` or `--brief` starts a new assignment; contact and addenda keep it. A prompt not sent restores the
  previous record; one maybe sent is kept `unconfirmed` and never resent. A send whose pane instance the multiplexer
  cannot tell is refused before typing (exit 1).
- **Ending.** A wait ends at the line, at `blocked` or at its timeout; then it allows the lane 5 min to settle.
  `--close-on-done` closes a lane at `RESULT: done` once idle or done, never after BLOCKED or on `unknown`; on a
  `RESULT: done` of this send already told to the caller (a listener tells a result written before the lane's turn
  ends: `RESULT: done (lane working)`), `lane wait <lane> --close-on-done` waits for the lane to settle and closes it
  without telling the result again. Each of its other ends says why it left the lane open.
- **Reading.** `lane result <lane>` prints the file from the lane's machine with a complete / in progress / missing
  header (200 lines at most): read it, not a clipped screen.

### Checkpoints

A lane hands a mid-task decision over with `lane checkpoint "<text>"` (or `--file PATH`) in its own pane and keeps
working (refused, exit 1, in a pane that is no lane). It appends to `<lane>/.meta/checkpoints` on its machine and
notifies there. A checkpoint has a kind (`--kind`): `summary` (the default), `question` (the lane needs an answer),
`alert` (something broke or is at risk), `decision` ([an advisor's](#advisors): the user's words, quoted, then what
they change) or `message` (an advisor's, only on the user's explicit request: their request, quoted, then the message;
no decision, no authority, #504); every kind wakes the wait at once. An advisor lane records only `decision`,
`message` or `alert`, and no other lane records `decision` or `message`. The command says whether a wait is armed on
the lane (read before it writes the row, which may end that wait at once: #500; in an advisor lane only a wait or
watch that tells its coordinator counts, not another caller's nor one settling on an outcome it already judged, and
for a coordinator on another machine only its forwarded one) and,
in an advisor lane with none armed, how many of its checkpoints its coordinator was not told yet (#507; a coordinator
on another machine is named, its count kept there). `lane checkpoints <lane> [--kind K]
[--json]` prints the lane's log, read on its machine, and delivers nothing. An armed `send`, `wait` or `watch`, a remote
lane's included, ends on one recorded since the last send with `<Herdr|Rex> lane <lane>: CHECKPOINT <text> (still
<state>); re-arm: lane wait <lane> …` and exit 4 (shared only with a job notice; neither settles the lane), each once
per caller. An advisor lane's checkpoints are told each in full, one per line; another lane's are cut at 500 characters
each and 1500 in all, a cut named (`[cut: N of M checkpoint(s) …; lane checkpoints <lane> prints them in full]`). A final `RESULT:` line
wins and lists the checkpoints since the send. An advisor lane's are counted by a cursor per caller instead, so one
recorded before any send, or after a delivered result, still reaches the caller once.

## 4. Sending, waiting and watching

The multiplexer never pushes a lane's completion, so **every input to a lane (prompt, dialog answer, relayed reply,
stalled submission) is followed by one bounded wait on its lifecycle state, kept running across turns**, or falls to the
coordinator's own event listener where its harness has one (the table below): no turn ends
with a working lane and neither of them on it. Waits are complete reads: no duplicate writer, second watch or polling loop on
the same thing. A timeout does not prove a prompt was lost (inspect before resubmitting); `done` is readiness, not
acceptance.

- `send <lane> <text>` submits, then waits; `wait` only waits; `send --no-wait` only submits. A stalled submission is
  reported ("may still have been delivered") and waited on; a lane at a dialog gets nothing.
- **Replacement.** A new wait of the same caller on the same target replaces the running one, which exits 5: not an
  event, no re-arm. The caller is the wait's terminal (`REX_BLOCK`, `HERDR_PANE_ID`), else `--as NAME`, else `default`;
  another caller's wait is never replaced, and one already delivering an outcome (settling) is replaced as any other.
- **A send to a waited lane** (#444). `send --no-wait` keeps the caller's running wait or watch on the lane: both
  follow the lane's assignment record, so from the send on they judge it (its result file, baseline and resume phase)
  and never end on an outcome of the send before; a failed send's restored record is judged again as it was. The send
  says which of the caller's waits carries on, or, when that wait is settling (already delivering an earlier outcome;
  a watch over lanes here and on other machines from its first outcome), that it will wake the caller with that
  outcome: do not arm one then (it would replace it), re-arm once it wakes you. Its outcome says so: a wait whose
  lane's record holds a newer send adds `re-arm with lane wait <lane>`, a watch's `Re-arm:` line names every lane
  whose record moved while it settled. The caller's `lane watch --mine` covers every lane of its pane, on any
  machine, even before it saw the lane. Between the send's start and its submission's answer, the lane's settled screen is still the send before's turn,
  even if it was seen working: a wait or watch following the send holds it back until the submission answers, or at
  most its submit and resume time. A wait on another machine's lane keeps a marker per caller here, so two callers'
  waits never replace each other. Without the event bus, a wait with no result file sees the send only once its
  settle wait ends.
- **Resume phase.** A wait first allows up to 20 s for the lane to start working, unless the send's submission was
  confirmed, so a wait armed right after answering a dialog never ends on the stale `blocked`.
- **Never background a lane command with `&`**: a harness wakes on the exit of the command it runs, so such a wait
  wakes nobody. `send`, `wait` and `watch` run as `… &` in a compound command refuse (exit 1, nothing sent); `start`
  warns. The check (signals ignored by an asynchronous list) misses `nohup`, `setsid` and interactive job control; a
  harness that ignores both signals on every command sets `LANE_ASYNC_OK=1`.
- Never send to the coordinator's own pane: the text merges with the user's draft.

Per harness, who waits for a coordinator's lanes and who arms the wait again. The lane CLI owns this table (#597): a
`lane start` prints its caller's own line, `<harness> listener: <state>` (Claude Code `hook` or `none`, Pi `extension`
or `none follows <lane>`, Codex `started`, `alive` or `none`, an embedded Codex's included, agy `started`, `alive` or
`none`) with the wait to arm when nothing tells it the events (outside Rex and Herdr, where `--mine` has no pane and
exits 2, that wait names the lanes), and `lane help wakers` is the table in short; the root contracts say only that
lane events reach you as `lane start` says. Pi is told by its process too: its extension exports no variable where it
does not listen.

| Harness | Waits with | Wakes by | Re-arms |
|---|---|---|---|
| Claude Code (2.1.358 or later) | nothing: a [managed hook](#the-claude-code-hook), `lane rewake --claude`, waits from each turn's end, or from a `lane start` or `lane send`; send with `--no-wait` | the hook's exit 2, its events as a system reminder: a turn when idle, between tool calls when busy | nobody: the next turn's end, or a resumed session's start, arms it again |
| Claude Code (where the hook says it cannot wait) | one `lane watch --mine` as a `run_in_background` command (`--foreground` implied) | the command's exit | nobody: the next turn's end arms the hook, which says so if it still cannot wait |
| Claude Code (without the hook: an older one) | one `lane watch --mine` for all its lanes ([the pattern](#watching-several-lanes)) as a `run_in_background` command (`--foreground` implied) | the command's exit | the model, after each event; the [turn-end guard](#the-turn-end-guard) reminds it once |
| Codex (shared app-server) | nothing: `lane start` ensures a listener that queues every event of its lanes in the thread ([below](#the-codex-listener)); send with `--no-wait` | `codex queue` on `CODEX_THREAD_ID`, one message per event | nobody: a supervisor restarts the listener, and the next `lane start` ensures it |
| Codex (embedded, or where a start says `codex listener: none`) | `lane send\|wait\|watch …` as is: it detaches | `codex queue` on `CODEX_THREAD_ID` (shared app-server only: an embedded Codex is not reached); a failure is a notification, recorded `announced`, so the next wait returns it | the model, one wait per event |
| Pi | a coordinator's own [event listener](#watching-several-lanes), which its extension runs: no wait to arm; the `lane_wait` tool (`prompt`, `brief`, `new_result`) sends, and waits where no listener follows the lane | a message per event: a steer while it works, a turn when idle; a wait's follow-up message (a replaced one stays silent) | nobody: the extension restarts the listener, and runs it again after a `lane start`; the model only a `lane_wait` that says it armed |
| Antigravity | nothing: `lane start` ensures a listener that sends every event of its lanes to the conversation ([below](#the-agy-listener)); send with `--no-wait` | `agy agentapi send-message`, one message per event | nobody: a supervisor restarts the listener, and the next `lane start` ensures it |
| Antigravity (where a start says `agy listener: none`) | `lane watch --mine --foreground` in an async `run_command`, `WaitMsBeforeAsync` 500 | agy's background completion | the model, after each event; the [turn-end guard](#the-turn-end-guard) reminds it once |

**Proven live by hand.** The tests run these adapters against fakes, so a real coordinator session of each harness checks
its own: [the live tests](live-tests/README.md), all four at every harness pin bump. On 2026-12-27 Pi's, Codex's and agy's
passed, agy's with the listener its model started itself. Still to run, each on an installed build:

- agy's listener as `lane start` ensures it (#592): only a stand-in sender was seen live (agy 1.6.1), started by a plain
  `run_command` and detached. It outlived the turn and delivered to an idle session, 34 minutes later too, and to a busy one.
- Claude Code's hook (#587, #588): only a stand-in command was seen live (2.1.358), waking an idle session after 66 minutes,
  delivering to a busy one between tool calls, and started again on `--resume`.

Codex states are screen-detected on Herdr, so an `unknown` Codex lane runs its wait to the timeout; Pi reports its own
state and dialogs (`blocked.ts`).

### Outcomes

One judge (`tools/loomux/internal/lane/engine.go`'s `Judge`) decides for `wait`, `watch` and `status` by precedence: result > checkpoint > blocked >
gone > failed > idle on its own job > settled (no result file) > quiet > idle. The result file, the record and the
caller's cursor are the truth, the agent state a hint; nothing touches the lane.

- `blocked` ends a wait at once; a lane that wrote its result and exited is given its result, never `gone`; a settled
  state stamped before the send never ends a wait.
- **Failed:** a lane that settles with its harness's error line on its last 6 screen lines (Codex `■`, Claude `API
  Error` and its limit, login, model or safeguard banners; never bare words) ends the wait quoting it; a quota error
  also sets the route's [marker](#route-chain-and-quota-markers) and names `lane reroute <name>`. Claude's "safeguards
  flagged this message" is a content refusal: a failure without a marker or a chain walk.
- **Quiet:** idle without the line or a change for `LANE_IDLE_GRACE_S` ends the wait quoting the last screen line;
  re-arm only for a real background job. The grace waits while the lane's own job runs (a shell below its harness,
  started 60 s after it and running 30 s, or a `loomux-job` it owns). A shell wrapping `git fsmonitor--daemon` is
  none: Claude Code keeps one for itself as long as it runs (`own job pid N (sh, git)` before #533).
- **Advisor lanes** ([advisors](#advisors)) are idle by design while the user thinks: unless a consultation is
  pending (its current result file is not its brief's and has no `RESULT:` line yet: `PendingConsultation` in
  `advise.go`), an idle advisor lane is no outcome (no failed, job notice, settled or quiet) and `status` gives it no
  `[IDLE, NO RESULT]` (#533). A `RESULT:` line, a checkpoint, a dialog or its end still ends a wait or watch.
- **Job notice:** an idle lane on its own job without a result is reported after `LANE_JOB_NOTICE_S` (exit 4, the lane
  untouched).
- Failed, settled, quiet and the job notice come once per send per caller, so a re-armed wait waits for the next change.
  The result file and the checkpoints are judged on each state change, at once when either file changes (a file event,
  below), and every `LANE_FILE_BACKSTOP_S`; a dropped stream is resubscribed, then polled.
- **File events:** on the event bus a wait or watch also watches each lane's result file and checkpoints (a watch also
  each lane's start and assignment records and its directory; `--mine` also the state directory and every lane
  directory's start record and pointer) with `shared.FileWatcher` (kqueue on macOS, inotify on Linux; a watched
  directory changes with its entries), the same on Rex and Herdr: a checkpoint, a result written mid-work, a send to or
  close of a watched lane, or a lane of the caller's started is seen at once (a lane writing continuously wakes it at
  most about every 0.1 s). File events only accelerate: the ticks stay as backstops, unchanged (checkpoints every
  15 s, a watch's records every 10 s, the result file every `LANE_FILE_BACKSTOP_S`, `--mine`'s look for lanes every
  30 s), for a file in a directory not yet made, a rewrite that leaves the file's size and time as they were, or a
  watcher that is only the stat poll or breaks.

### Watching several lanes

`lane watch <a> <b> …` is one wait across lanes (a harness with [its own listener](#4-sending-waiting-and-watching) needs none). It ends at the first outcome of any of
them, at once; every other lane is judged once more first, so lanes that finished together come in one output, and
nothing is held back to batch it. It counts as armed for `status` and laneguard, never replaces a lane's `wait`, and is
replaced by the same caller's covering watch (exit 5). Other machines' lanes get one forwarded watch each; the first
outcome anywhere ends the rest. Output ends with `Summary (N events):` and one `Re-arm:` line naming every lane, on
every machine, still without an ending outcome.

**One watch per coordinator** (#444): `lane watch --mine` names no lane. It follows every open lane whose coordinator
is the caller's pane (as `lane status` counts its own: no orphan, no lane of a coordinator lane below it), here and on
other machines, and looks for lanes started, forwarded or closed since on a file event (the state directory and each
lane directory's start record and pointer, #549), with a look every 30 s as the backstop (every 10 s, the watch's
tick, with no native file watch): a
lane started while it runs joins it once its start is done (not while its record is still `starting`: a bare pane or a startup dialog is no outcome;
before its first send it owes nothing, so it never fires on a fresh lane) and its outcome comes from the same watch; a
start forwarded here by another machine's coordinator is never the caller's, whatever its pane id. On another machine
the watch of that machine starts again with its new lanes (the forwarded watch it was; a
stopped one delivered nothing, its outcome comes from the next, reported once per machine). Each machine's watch,
this machine's included, carries the optional envelope field `hold_sends` (the interface is unchanged: a target that
does not know it watches as before): its first look at a send made within its submit and resume time whose submission has no answer
yet, or no confirmation, holds the lane as the watch that saw the send would, so a machine's watch started again never
takes the screen before the prompt for the send's outcome. A machine whose watch fails (not a refusal) is reported (exit 1) and its lanes stay in the `Re-arm:`
line. A closed lane is dropped (noted `closed: dropped`; a lane its machine no longer records is never named again, though
its pointer here stays); once none is left it exits 0 with `none of your lanes is open any more`, and armed with none
it exits 0 at once. Ending with no outcome (none left, or its timeout), it removes its markers before its machines'
watches end, so a send then says no wait is armed. Its `Re-arm:` line is `lane watch --mine` again. The pattern in a Claude Code
without the [hook](#the-claude-code-hook), so a background wait is never replaced:

1. start the lanes (foreground), then arm one background `lane watch --mine`;
2. every later start, and every send to one of your lanes with `--no-wait`, runs in the foreground: the send says
   `Your watch (pid N) carries on`, and the running watch follows the new lane and the send;
3. re-arm only when the watch ends: read its outcomes, act, then `lane watch --mine` again.

Another `lane watch --mine` of the caller replaces it (exit 5), settling or not; so does an explicit `lane watch <a> <b>
…` naming every lane it follows, while one naming fewer is refused (it would drop the others): the watch writes its
own marker before a joined lane's, and every lane marker it keeps names every lane it follows. A lane sent to while it
delivered its outcome is named in its `Re-arm:` line (`still to report: <lanes>`), local or on another machine (this
machine notes the last send it forwarded to each lane there, before the send reads the watch's markers), and so is a
lane started after its last look. A `send --no-wait` to another machine's lane names the caller's wait on it here, or
its `--mine` watch here, carrying on or settling, instead of that machine's `No wait is armed`; that wait, when this
machine forwarded the lane a send while it ran other than the one whose outcome it brings back, adds `re-arm with lane
wait <lane>`. A fan-out's local child stopped (started again with its new lanes) clears the settling
marks it made on its parent's markers. An explicit watch stays the form for
lanes that are not yours (adopted, orphaned) and exit 5 the fallback of explicit re-arms. A coordinator with
the event listener below (Pi, Codex on the shared app-server, agy) or the [Claude Code hook](#the-claude-code-hook) arms
none. The listener has no timeout, and no
event for a lane stuck `working` or one whose state stays `unknown` (Codex on Herdr): on Pi `lane_wait`'s `timeout_minutes`
bounds that silence, with one message that names `lane read <lane>`; on Codex, agy and Claude Code nothing does, so read such a lane yourself.

#### The turn-end guard

Claude Code (#556) and agy (#557): a managed `Stop` hook runs `lane stop-guard --claude` or `--agy` when a root's or a coordinator lane's
turn ends (never in a worker or advisor lane, nor outside Rex and Herdr). If the pane owns an open lane, as `watch
--mine` counts them, that nothing armed covers, the stop is blocked once with the lanes and the command to run: `lane
watch --mine --timeout-min 240` as its own background command, or on agy `lane watch --mine --foreground` in an async
`run_command`, for the lanes [its listener](#the-agy-listener) does not tell it of. It waits for nothing and decides from local files and
pids, with no multiplexer call and no SSH, the same on Rex and Herdr.

Where Claude Code has [its hook](#the-claude-code-hook), sync installs no guard: the hook waits instead (#588). The rest of
this section holds for a Claude Code without the hook and for agy.

- **Covered:** the caller's live `--mine` watch follows the lane, its own `wait` or `watch` runs on it, the session
  has one still running in its background tasks (Claude Code only: agy does not name them), or the caller's event listener is really alive (below). For a lane on
  another machine the local process that forwards the wait, or the listener's stream to that machine while it serves the
  lane, is what counts. A settling one counts: its end wakes the session. An agy is told whether its listener is down, or
  runs while its stream to a machine does not serve a lane there.
- **Not asked for:** a lane whose current result this caller itself was given (another pane's read does not count; an
  ended wait prints no gap line then either), an owner-facing lane, one still starting. A lane not sent to yet is asked
  for, as `lane start` says, and so is an advisor lane, always.
- **Never a trap:** a stop that a hook already continued passes (so does, on agy, any that is not the model ending its own
  turn: the owner's interrupt, an error, a limit), and the same uncovered lanes are not told again for 10
  minutes (`.stop-guard-<pane>` in the state directory) unless a turn ended with every lane covered in between. Any
  error lets the stop through, a `ps` that fails or takes over 2 s included.

**Advisor and owner-facing lanes** ([advisors](#advisors)). `watch --mine` keeps following an open advisor lane, one
that owes nothing too: it ends on its decision, message or alert (exit 4, a decision headed `OWNER DECISION`, a
message `ADVISOR MESSAGE (at the owner's request; no decision, no authority)`), handing over every checkpoint of the
lane not told yet whatever kind woke it, or on a
consultation's result while one is owed; the pane settling after the user's turns is no outcome, nor is its quiet
while no consultation is pending (`send --new-result`, no `RESULT:` line yet; the brief's own result file is none,
#533).
An explicit `wait` or `watch` on it judges it the same way. `watch --mine` never follows an owner-facing coordinator
lane.

**The event listener (hidden, internal: #550, #551, #552).** `lane subscribe --mine` is the core the harness adapters
build on: Pi's ([pi-harness](pi-harness.md), #553), [Codex's](#the-codex-listener) (#554), [agy's](#the-agy-listener) (#555)
and [Claude Code's hook](#the-claude-code-hook) (`lane rewake --claude`, #587). `lane --help`
does not list it, and nobody arms it by hand: in a harness without an adapter the wait is `lane watch --mine`. It is that watch's follow, not ending at the first outcome: it keeps its event stream
and file watch open, joins and drops the caller's lanes in place, and writes one line per event, with one write of at
most 480 bytes (`--json`: one JSON object per line):

```text
lane-event result id=<lane>.<generation>.result.<digest> lane=<lane> machine=local text="RESULT: done (lane idle)" next: lane result <lane>
```

- Kinds: `result`, `blocked`, `gone`, `notice`, `checkpoint`, `question`, `alert`, `decision`, `message`, `resync`,
  `ready`, `end`. The five from `checkpoint` to `message` are what a lane or an advisor recorded; an outcome the engine judged
  with no kind of its own (failed, quiet, settled, a job notice) is a `notice` whose text begins with its name. The text
  is data, quoted on one line; one that does not fit ends with `[cut]`, and the `next:` command prints it in full.
- An event keeps its id when it is told again: a checkpoint's is its number in the log, a result's its content's
  digest under its assignment, a state's its number among the states told and a digest of its words and send.
- The caller's cursor moves after the line is written: a listener killed in between tells the event again at its next
  start, under the same id. What that cursor cannot keep (it starts over with each send) is a second per-caller cursor,
  the lane's `.meta/heard-<caller>`, beside an advisor lane's `.meta/told-<caller>`: the checkpoints told, the number of
  states told and the dialog or ended agent still standing, so a checkpoint recorded with no listener running is told
  even when a send came after it. It is written last, so a kill leaves it behind the others, never ahead, and goes to
  the archive with the lane. An open dialog or an ended agent is told once, and again after the lane was seen out of it
  or sent to.
- A lane its own caller is closing yields no `gone` (#581): `lane close` leaves a mark in the lane's `.meta`
  (`closing.json`: its caller, that caller's machine and its own process) from just before the pane goes until the lane is
  in the archive. A close that fails takes it back and one that was killed no longer counts, so the ended agent is then
  told; so is the end of a lane that another caller closes, if it is seen before that close is over. A listener that
  starts meanwhile says `being closed by you` in that lane's `resync`, marked `seen`.
- The same holds for every state the listener tells, not only `gone` (#604): a dialog, a failure, a quiet lane, a job
  notice or `settled`, judged while its caller's close runs or told after the lane was closed (or started again), is
  dropped, and told after all if that close fails; its files' events (a checkpoint, the result) are not. What a harness already holds stays: Codex queues what it
  is pushed until its turn ends, so a notice pushed just before a close in that turn comes after it. So the `settled`
  notice of a lane whose result the caller was told names `lane status`, which never fails on a closed lane, not `lane
  read`: that lane is the caller's to close once it accepts the result.
- Known limit, a listener used together with waits: a checkpoint recorded with no listener running, then a send whose
  own wait or watch tells an outcome (its cursor counts from that send), then a listener's start: that checkpoint is
  not told as an event (`lane checkpoints <lane>` has it).
- Each start first writes one `resync` line per open lane, from its state now: marked `seen` when the caller was told
  all of it, no outcome is due and nothing waits for the caller. A resync's id is that start's own.
  A start with no lane of the caller's on this machine writes one `ready` line instead (`seen`, no lane), before any
  other machine answers: it runs, and covers a lane started here from then on.
- It ends with an `end` line and exit 0 once none of the caller's lanes is open; with exit 0 and no such line when its
  reader closes its output or a process it lives by ends (below); with exit 5 and one line on stderr when a newer one
  replaces it; stopped by a signal, with 128 plus its number. What an adapter does then:

  | Exit | Meaning | The adapter |
  |---|---|---|
  | 0 after an `end` line | no lane of the caller's is open | starts one after the session's next `lane start` |
  | 0 without one | its reader or a process it lives by is gone | does nothing |
  | 5 | another listener owns the pane (stderr names its pid) | never restarts it: two would replace each other for ever |
  | 1 with `refused:` | it could not serve the pane as asked | no immediate restart; reports it once |
  | a signal, any other | it was killed or failed | restarts it with a backoff and a cap |

- One per caller pane (a lock beside the `--mine` watch's marker, freed by the kernel when it dies): a second one takes
  its place. It stops the first (SIGTERM to that process alone, checked by pid, start time and command, never its
  group), waits up to 10 s for its lock, else is refused, and starts as any other: what the first had not committed is
  past the caller's cursor, so it is told again under the same id, never lost. The caller is the pane its multiplexer
  says it is in: an `--as` or a pane variable naming another one is refused (a shared Codex app-server's
  variables are [settled first](#which-pane-a-shared-codex-is-in)). An advisor lane runs none.

**Lanes on other machines (#552).** The listener follows them over one stream per machine: one held SSH call whose `lane
forwarded` runs the same listener there for the caller's lanes on it. Its events are ordinary lines, with that machine's
name in `machine=`, and ids that do not change with the stream, the machine or the start.

- **Commit after write, end to end:** the listener acknowledges an event once its line is written here. Only then does
  the other machine's record take it (`delivered`) and send back the caller's cursor and place, which are kept here with
  the lane's pointer (`cursor-<caller>`, `heard-<caller>`), as a forwarded wait's cursor is. Whatever breaks in between,
  the event is told again under the same id: a duplicate, never a loss.
- **A drop:** the far end exits on the end of its input. The listener starts the stream again after 1 s, doubling to
  60 s while it fails, sends the caller's cursors with it, and gets a `resync` line per lane and then what is past them.
  Both sides ping every 15 s and end a stream silent for 60 s, so a connection that dies without a word is a drop too.
- **A machine that cannot be reached** is one `notice` per outage (no lane, `machine=` its name), and retried for as long
  as the listener runs; the other lanes go on. So is one whose `lane` is too old to stream: sync the mux component
  there, and `lane watch --mine` meanwhile. The outage is over once a stream served for 60 s.
- **Lanes join and leave** the running stream as they are started and closed. The stream ends when none is left on that
  machine. A lane that machine no longer records (closed there, or its name reused) while its pointer stays here is told
  once, 30 s later, as a `notice` whose `next:` closes it.
- A line's `next:` is always one of the listener's own commands about that lane, never text the other machine chose.
- No machine holds up the others: what goes to one is queued, and a machine that reads no more (a line stuck for 15 s, or
  64 waiting) has its stream ended and started again. So does one that sends a line above 256 KiB or an event no
  listener writes; nothing it said after that counts.
- What a stream says of a lane is checked against the lane's pointer as it is on disk then: a late result of a lane
  closed or started again since is neither told nor kept.

**When a listener counts as armed (#551).** A running listener keeps a marker beside its lock, `subscribe-<pane>.pid`,
naming four processes, each by pid and start time: itself; its *consumer*, the process that reads its lines or gets its
pushes (its parent, or `--consumer-pid PID` from an adapter that starts it detached); the program its multiplexer
started in the caller's pane (the pane's instance); and the harness there: the process that program started above the
consumer or, for a consumer outside the pane (a shared app-server), the pane's foreground program (a live process of its
group once the leader ended). A shell or the lane runner is never taken for that harness, since it stays for the next
one: with nothing else in the foreground the listener is refused, and the adapter starts it again once the harness runs
or names the harness's own process with `--consumer-pid`. It is alive only while all four are the same live processes
and the first is a `lane subscribe` or a `lane rewake`; a dead consumer, a reused pid or a `ps` that does not answer is no armed wait.

- The rule is one function (`LiveListener` in `subscribe_live.go`: the marker and one `ps`, no multiplexer, no SSH; with
  `streamOn` for a lane on another machine), read
  by `lane checkpoint`, `lane status`, the coverage line of a `send --no-wait` (`Your listener (pid N) carries on`), the
  Rex gap line of a start, wait or watch, laneguard and the turn-end guard.
- One listener is counted before it runs, and only by the gap line of a start (#581): Pi's, whose extension starts it once
  the `lane start` command ends. While a `bash` call that it takes for a lane start runs, and only then, the extension
  exports `LOOMATIC_PI_LISTENER` (`<pid>:<start time>` of Pi's process), and the line is left out only for a start below that
  very process, of a lane of the caller's. The line stays for a start in a script (`exec lane start` too), in a `job_run`
  job, by another tool or by the user's own `!`, and while the last listener was refused, replaced, missing or kept
  failing. Known limit: a command that Pi starts beside such a call, at the same moment, gets the variable as well; the
  listener that follows that call covers its lane too.
- It covers the open lanes of its caller on this machine, as `watch --mine` counts them, and one on another machine only
  while the stream to that machine serves it: the listener keeps a marker per stream, `stream-<pane>-<digest>.pid`, with
  the SSH process and itself (pid and start time) and the lanes served, each by the instance its pointer binds. It goes
  with the stream, so a stream that is down or being started again covers nothing, and no check asks the other machine.
- On that other machine the far end is the armed wait its `lane checkpoint` and `lane status` see
  (`.meta/stream-<digest>.pid`), until its input ends.
- `lane status` prints `listener of <pane>: alive (pid N, read by pid M)` for each coordinator pane it lists that has a
  live one, with the lanes on other machines it follows now, and nothing for the others; `--json` has `listener` in each row (`pid`, `consumer_pid`, or `null`): that pane has
  one; and `listened`: it follows this lane now (`listenerOn`: not an owner-facing lane, nor one on a machine whose stream
  does not serve it).
- The listener ends once its consumer, the pane's program or the harness does, on the OS's own event (a pidfd on Linux,
  kqueue on macOS; a look every 5 s only where the OS gives none), and removes its marker on every end but a kill. It is
  refused, before it stops an earlier one, when it cannot name those processes, and once more if one of them ended (or
  `ps` does not answer) by the time it watches them.

#### The Claude Code hook

A Claude Code coordinator is told of its lanes by a managed hook and arms nothing (#587, #588, #589). The hook runs `lane
rewake --claude`, hidden, with `asyncRewake`: Claude Code goes on while it waits, and its exit 2 wakes the session with what
it wrote on stderr. The command is the listener above ending at its first batch: the same lock, marker, cursors and streams
(`tools/loomux/internal/lane/rewake.go`).

- **Installed by** the claude component's sync (`hconfig.LoomuxHooks`), each entry with a timeout of 14700 s, above the
  command's own bound, when Claude Code is 2.1.358 or later and the installed loomux runs the command. Otherwise the
  [turn-end guard](#the-turn-end-guard) stays, and the wait is a background `lane watch --mine`. Like the guard, the hook
  does nothing outside Rex and Herdr or in a worker or advisor lane.
- **Armed by** each turn's end (`Stop`), a session's start (`SessionStart`: a wait dies with its session, so `--resume` arms
  a new one) and, within a long turn, a shell call whose hook payload, the call or its output, names `lane start` or `lane
  send` (`PostToolUse` on `^Bash$`; the hook's shell drops every other call).
- **It ends silently (exit 0)** when it has nothing to wait for or another wait serves: no open lane has an outcome to come,
  the pane's listener already runs for the same Claude Code, or a `lane watch --mine` runs below that Claude Code. So does a
  stopped one, and any error but the one under the fallback.
- **It wakes with (exit 2)** at most 16 events, under a heading that says a program wrote them and that they are lane data,
  not the user's words; the next wait tells the rest. An idle session starts a turn; a busy one, if a wait is armed, reads
  them once the running tool ends, uninterrupted. An event of a turn with none armed comes right after that turn. After 240
  minutes without an event it wakes the session with one line that asks nothing, and that turn's end arms it again.
- **The model** sends with `--no-wait` and ends its turn. It runs no `lane watch --mine` unasked: beside a wait already armed
  both would tell the same event.
- **The fallback:** when it cannot wait and nothing else follows the lanes, it wakes the session with the reason and the
  command to run, `lane watch --mine` as its own background command. The model runs that once and does nothing more: the
  hook stays silent while the watch runs, the watch ends at its event, and the next turn's end arms the hook. The same
  reason is not told again for 10 minutes. That time ends early when the watch starts, the hook arms, another wait covers
  the lanes or none is due, so a hook that still cannot wait after the watch says so again.
- **A resume in another pane** (#601): lanes stay bound to the pane they were started from, so a session resumed elsewhere
  (`claude --resume` after its terminal closed) would follow none of them. Its `SessionStart` hook, in a pane that owns no
  lane, tells it once (exit 2, at most 16 lines of at most 480 bytes) of the lanes this session started from a pane that is
  now gone: their names and the commands that work by name (`lane result`, `lane read`, `lane close`). It adopts none.
  The same session is the same Claude Code session id: `lane start` records a digest of `CLAUDE_CODE_SESSION_ID` (never
  the id) as the start record's `coordinator_session`, and the hook compares the `session_id` of its `SessionStart`
  payload with source `resume` (`--fork-session` makes another session). Only this machine's lanes whose coordinator pane
  the multiplexer no longer lists count: a pane that lives, or one it cannot tell, is left alone, as is a start still
  under way or an owner-facing lane; a lane started before this (no `coordinator_session`), or by another harness's
  session below a Claude Code (`CODEX_THREAD_ID` or `ANTIGRAVITY_CONVERSATION_ID` set), is never reported. Once per lane: what was told is kept in `.rewake-resumed-<session>` in
  the state directory.
- **Known limits:** like Pi's listener, it has no event for a lane stuck `working`. Interrupting a turn runs no `Stop` hook;
  a wait already armed goes on. A waiter that is killed wakes nobody, and its 240-minute bound ends with it: until the
  next turn's end, `lane start` or `lane send`, or session start arms another, an idle session is not told of its lanes
  (Herdr's laneguard notifies the user, Rex nothing). No event is lost meanwhile.

#### The Codex listener

A Codex coordinator on the shared app-server is told of its lanes by a listener it never starts itself (#554). `lane start`
(here or on another machine) ensures one, detached, and says so: `codex listener: started (pid N) … kill M`, `alive (pid
N)`, or `none started (<why>)`, in which case the one-shot waits above still wake the thread. The parts, in
`tools/loomux/internal/lane/codex_listener.go` and, for what it shares with agy's, `listener_keeper.go`:

- **The listener** is `lane subscribe --mine --codex-thread <thread> --consumer-pid <pid>`: it runs `codex queue --thread`
  where another writes a line, so an event counts as told, and its cursor moves, only once that command exits 0. A push
  that fails (or takes over 30 s) ends it with exit 1, and the event is told again, under the same id, at its next start:
  a duplicate is possible, a loss is not. Each message begins by saying that a program queued it and that its text is
  data. A line marked `seen` and the `end` line are not queued: they ask for nothing and each message is a turn.
- **Its supervisor** (the same command with `--supervise`, in a session of its own) does what the exit table above says:
  nothing after exit 0 or 5; after `refused:` no restart, said once (by the start that waits for it, or, at a restart, in
  the thread); else a restart after 1 s, doubling to 60 s, given up after 8 failures in a row with no run of 60 s between
  them and said once in the thread, or as a notification when the thread takes no message. It never replaces a listener
  that took over meanwhile. `kill M` (its pid; also in `lane status`) stops both. Log: `<state
  dir>/.watch-mine/codex-<pane>.log`, event ids and exits only.
- **Its consumer** is Codex's own process in the caller's pane, also when a script started it there: the app-server serves
  every thread and outlives them. When that Codex exits, so do the listener and its supervisor.
- **Ensured, not restarted:** a live listener that already pushes to the thread is left alone. Any other of the pane is
  replaced by the next `lane start`: one that pushes to another thread of the same Codex (`/new`, `/resume`), or one that
  writes its lines. The new listener tells the thread whose listener it replaced, once: one message, queued as an event is
  and saying that a program wrote it. The events go to another thread now, and `lane wait <lane>` still follows one lane
  from there. It is sent once the new listener is up and only while the pane is still its own, also after `/new` and
  `/resume`. No start and no event waits for it, and a listener that ends stops it after 2 s. Best effort: a failure is
  logged, and a thread whose listener was not running just then (killed, about to be started again) is not told.
- **One per pane:** `<state dir>/.watch-mine/codex-<pane>.json` records the current supervisor, with a digest of its thread
  and Codex and the generation its start gave it (`--generation`). A supervisor checks it before every run of the listener,
  and the listener before it takes the pane: a thread left behind never takes the pane back, also when its supervisor was
  waiting to restart. A start holds the pane's lock (`codex-<pane>.lock`) from its look to its record, a listener from its
  look until it is up. So of several starts at once one starts the supervisor, and the others wait up to 15 s for the same
  listener; when that supervisor ends without one, one start tries once more in its place and the others stop there. Only
  the listener the record names counts as the pane's: a thread that comes back (T1, T2, T1) records itself anew, also while
  its earlier listener still runs. A supervisor or listener that is no longer the recorded one writes nothing to the log and
  reports nothing.
- **Embedded Codex** (`--no-daemon`, the flags in [codex.md](codex.md), every lane) gets none, silently: `codex queue` does
  not reach it. A command of an embedded Codex runs below its pane's program; one of the app-server does not.
- **Which pane:** the one every `lane` command of that Codex acts for ([below](#which-pane-a-shared-codex-is-in)). When
  it cannot be told, no listener starts. Known limits: a Codex started later leaves a running listener as it is. As with
  Pi's, a lane stuck `working`, or one whose state stays `unknown` (Codex on Herdr), makes no event: read it with `lane
  read <lane>`.

##### Which pane a shared Codex is in

The app-server runs the commands of every thread with the pane variables of whichever pane started it: one closed since, or
another Codex's. So `lane` never believes `REX_BLOCK` or `HERDR_PANE_ID` in a command of the shared app-server (#580,
`tools/loomux/internal/lane/codex_pane.go`). As the command begins it finds the pane from the process tree and names it in
its own environment, so that `start` (here or on another machine), `send`, `wait`, `watch --mine`, `status`, the listener
and the turn-end guard all act for that one:

1. on Herdr, the pane whose agent session is the thread, if a Codex on the shared app-server runs in it;
2. else the pane with the only such Codex on this machine's terminals, unless Herdr says that another thread is there.

**Declared limit:** the second is not a proof. Where the multiplexer does not say which thread a pane runs (Rex always, Herdr
while Codex's hooks are not trusted), a thread of another client of the same app-server, such as a desktop app or an IDE, is
taken for the terminal Codex: its lanes are recorded as that pane's, and the pane's listener moves to it. The harm stays
between the same user's clients (a lane attributed to the wrong one, a wake lost), and it is not silent: the thread that
loses the listener [is told](#the-codex-listener).

An embedded Codex does not count, nor is it asked about: its commands run below it and carry their own pane, as those of
every other harness do. The same goes for an app-server that a program in the pane runs for itself, on its stdin.

When the pane cannot be told, no variable is used in its place. `start`, `send`, `wait`, `watch`, `subscribe`, `reroute` and
`checkpoint` are refused before they do anything (`cannot tell which Rex pane this Codex is in: …`), `lane status` says
`own pane: unknown (…)` and the turn-end guard lets the stop through. The refusal names the fix:

| Why | Fix |
|---|---|
| another Codex that is not embedded runs on a terminal of this machine (Rex; Herdr while Codex's hooks are not trusted) | end the others or run them with `codex --no-daemon`; on Herdr, trust its hook in Codex (`/hooks`) |
| no such Codex runs in a pane of this multiplexer | run it in one |
| Herdr says that the Codex in the only such pane is in another thread | run this thread's Codex in a Herdr pane, its hook trusted |
| `ps` or the multiplexer does not answer | run the command again |

The multiplexer itself is still chosen by the inherited variables (`HERDR_ENV=1`, else `REX_BLOCK`), before any of this. So
on a machine that runs both, set `LOOMUX_BACKEND=rex|herdr` for a shared Codex: in the other multiplexer's panes no Codex is
found, and the command is refused. An inherited `REX_SESSION` is dropped with the pane variables. The turn-end guard asks the
multiplexer within its own budget (4 s) and lets the stop through past it.

Without the pane, `lane start --workspace ID` still opens a lane, with no coordinator pane and so no listener, and `--as
NAME` names the caller of a `send`, `wait` or `watch <lane>`.

When a wait returns, read all of it and do what it prints: `lane result <name>`, else `lane read <lane> [--lines N]`
(read-only, also forwarded). Only a lane idle on its own job is re-armed as is.

#### The agy listener

An agy coordinator is told of its lanes by a listener it never starts itself (#555, #592). `lane start` (here or on another
machine), run by agy, ensures one, detached, and says so: `agy listener: started (pid N) … kill M`, `alive (pid N)`, `none
started (<why>)` or `none (<why>; log …)`; after the last two agy waits with `lane watch --mine --foreground`. It is
[Codex's](#the-codex-listener) but for the push: the same supervisor, restarts and bound, record, lock and generation, one
per pane (`listener_keeper.go`), its files in `<state dir>/.watch-mine/` named `agy-<pane>`. What is its own, in
`tools/loomux/internal/lane/agy_listener.go`:

- **The push:** each event is one `agy agentapi send-message` to the conversation that ran `lane start`
  (`ANTIGRAVITY_CONVERSATION_ID`). It wakes an idle session and is read at the next tool boundary by a busy one. It arrives
  as a system message, never as the user (no `--as-user`), and begins by saying that a program sent it and that its text is
  data. The caller's cursor moves only once agentapi exits 0; one that fails, or takes over 30 s, ends the listener, and the
  event is told again, under the same id, at its next start.
- **agy's variables** (`ANTIGRAVITY_*`: conversation, address, token): the detached processes inherit them from the command
  that ran `lane start`, and agentapi reads them there. They are written nowhere: no file, no log, no output, no command line
  but agentapi's, whose recipient argument is the conversation. What agentapi or the listener says of a failure is quoted
  without them (short flags such as `ANTIGRAVITY_AGENT=1`, under 8 characters, apart). So the listener's command line,
  `lane subscribe --mine --agy --consumer-pid <pid> --as <pane> --generation <id>`, does not tell its conversation: the
  pane's record does, by a digest of it and of agy's process, and a running listener counts as this conversation's only by
  that record.
- **Its consumer** is the nearest `agy` process above the command that ran `lane start`: `lane status` names it, the listener
  counts as armed only while that agy runs, and it and its supervisor end with it. No listener starts, and the pane's record
  is left alone, when no agy is above the command or that agy does not run in the pane its environment names (an inherited
  `REX_BLOCK` or `HERDR_PANE_ID`): that pane's listener is another session's. A Claude Code, Codex or Pi between the two
  gets none, silently: it has its own waits.
- **Another conversation** of the same agy (`/new`, `/resume`) takes the pane at its first `lane start`: its listener replaces
  the running one. The conversation left behind is not told, unlike a Codex thread: the new listener does not know it. Until
  that start the events still go to the conversation that started the listener, and the turn-end guard takes the lanes for
  covered.
- **`lane subscribe --mine --agy`** with nothing more, which agy's contract named before #592, ensures the same listener, says
  the same line and ends (exit 1 when none runs).
- **Known limits:** like Pi's, it has no event for a lane stuck `working`. A session whose listener is down is told so once by
  the [turn-end guard](#the-turn-end-guard).

### Steering a busy harness

In all four harnesses **Enter** while the agent works is a soft steer (read after the running tool call) and **Esc,
then Enter** stops the turn and redirects (agy needs its managed `queuedMessages: "send-immediately"`). Queue for the end
of the turn: Claude Code Ctrl+X Enter, Pi Alt+Enter, Codex Tab, agy Alt+M. Background a running command: Ctrl+B
(Codex auto-yields); in Pi (under Kitty/modifyOtherKeys terminals such as Rex and Herdr) Ctrl+Enter also sends typed
text and backgrounds running bash, and in Claude Code Ctrl+Enter (`chat:sendNow`) sends queued messages and moves
running tools to the background. Esc in Pi also clears a queued wake; its lost-wake guard resends it ([pi-harness](pi-harness.md)).

## 5. Acceptance and cleanup

- **Accept.** Read the full result, check the actual diff and rerun proportionate checks; the coordinator decides, not a
  vote. Writers commit locally; the coordinator merges and publishes, and saves durable findings.
- **Close** once accepted: `lane close <name>` closes only panes `start` recorded, never a tab. It refuses a working lane
  (`--wait` waits up to 10 min; a background command allowed to a Claude Code coordinator is `lane wait <name>
  --close-on-done` instead, which the refusal names) and an `unknown` one (it may work; `--wait` waits for it to settle); a harness whose
  screen ends on its own error line is FAILED and closes as idle. `--force` closes either (logged `forced`; with
  `--cascade`, also for the lanes closed first). A remote lane's close runs on its machine.
- **Advisor lanes** stay open between consultations: `--close-on-done` is refused for one and `lane close` ends it.
  No lane becomes an advisor in place: start a new one and hand it the files.
- **Jobs** are not tied to a lane: `close` lists the running `loomux-job`s it started, with their stop commands, and leaves
  them; a running job keeps its worktree from another writer and from `forge-task finish` ([loomux-job](loomux.md#loomux-job)).
- **Status.** `lane status` names the caller's own pane, then its lanes and its workspace's orphans (`--all` every
  record, `--json`): pane, kind, branch, state, armed wait, what its start resolved (`runs:` model and effort, the
  harness's default for one not given, role and class; `--json` `model`, `effort`, `role`, `class`: a `--role` start
  without `--route` too, whose `route` is null, and a lane on another machine, from its pointer when that machine does
  not answer), the result's last line, `not told yet:` and the last event. A lane on another machine is judged by the
  caller's own cursors, which its forwarded status carries: a checkpoint after a result it was told is still owed.
  Marks, with a `warning:` line each and a count (inside a lane, marks only): `[WAITING FOR INPUT]` (blocked), `[NO WAIT
  ARMED]` (working or blocked, nothing waiting), `[IDLE, NO RESULT]` (settled, no fresh result, no wait; an advisor
  lane only with a consultation pending, #533), `[DONE, NOT CLOSED]` (idle or done, the caller told its `RESULT: done`
  of the last send, no wait, no own job, no checkpoint owed; never an advisor or owner-facing lane: close it once
  accepted; a follow-up send clears it; an `unknown` lane is not marked). A wait armed on this machine on a lane of
  another machine drops that lane's mark.
  An advisor lane's `not told yet:` counts its decisions, messages and alerts; with any and no wait or watch armed on it, it is
  marked `[ADVICE NOT TOLD]` (a wait on another lane does not follow it, and reading its checkpoints tells nothing,
  #507). An owner-facing coordinator lane owes the root
  nothing: it is marked only `[WAITING FOR INPUT]`, and neither it nor the lanes under it draw a warning.
- Keep a lane open only for a follow-up needing its context that turn; deferred work goes in a task-owned file. Never
  close a user pane, a tab, a shared workspace, the session or a multiplexer server.

### Lane directories and prune

A lane's directory, `<state dir>/<lane>/` on its machine, holds put files, briefs, result files and `.meta/` (start
record `lane.json`, `log`, `checkpoints`, `session`, pid markers, a forwarded lane's `forward.json`, the assignment
record, cursors, `reserved/`); records are replaced atomically under the directory's lock. `close` moves it to
`.archive/<lane>-<generation>/` (`lane result` of a closed lane names the archived file; if the move fails, the lane is
still released), then removes at most 20 archives older than `LANE_PRUNE_DAYS`, within 2 s. `lane prune [--days N]
[--dry-run] [--json]` removes every older archive at once. Prune claims an archive (lock and rename) before removing
it, so prunes never collide; it never touches a live lane's directory, the usage log or the machine-wide dot entries. It
also lists the worktrees and branches closed lanes left on other machines ([left-behind
records](#results-back-and-left-behind-records)) and removes none of them (`lane cleanup` removes one's worktree). In
the current directory's clone (or `--repo PATH`, which must be one) it removes the private refs a start killed by a
signal left, `refs/loomatic/bundles/<token>` and `refs/loomatic/tmp/<token>` (a hex token; a nested or other ref
there is kept and named), that no running start holds (`--dry-run` lists them; `--json`: `private_refs`, with `error`
when they could not be listed).

### Maintenance and session resume

For a harness or multiplexer upgrade, a restart or a reboot (zero running lanes):

1. Let lanes settle and note each one's session ID **before** closing it: Herdr's `agent_session`, Rex's
   `program_resume_records` (`rex block call -b <block> program_resume_records`), `<lane>/.meta/session` (Codex, agy;
   written by the lane session hook, `loomux --as=lane-session`, for the lane's own harness), or the harness's picker in the lane's cwd. Never
   `--last` or `--continue`. Herdr alone: `herdr update --handoff` keeps the PTYs.
2. `lane close` every lane.
3. `lane start <name> --kind <kind> --cwd <path> --resume <session>` with its other flags (the harness resumes that
   session; access, model and effort come from the start; the ID is never printed), then `lane send` to continue.

## 6. Tests, review and the develop flow

### Tests and review

Every behavioral change ships a test that fails without it ([principle 8](principles.md#8-tested-changes-and-cross-vendor-review)).

- **The implementer writes the tests,** runs the new one on the base (it fails by assertion, not an import or collection
  error) and the head, and names it in the PR's `Test:` line (`Test: none (<reason>)` for docs, config or a pure
  deletion).
- **Removing a retired feature** needs a check that no kept behavior lost its test, not an absence test.
- **Replaced or merged tests of a kept behavior:** one mutation per behavior (never committed), recorded with the
  command and the failing assertion in the PR; the reviewer or coordinator audits it.
- **Never weakened:** no test is weakened, skipped or deleted to make a change pass; disputes go to the coordinator.
- **Cross-vendor review:** a behavioral or risky change gets one read-only reviewer of another vendor, started by
  `lane start --role review`, never with a harness or model chosen by hand. It runs `--read-only` in its own
  [pinned worktree](#the-worktree), reading the diff, tests and acceptance criteria, never the writer's transcript.
  Pure deletions and mechanical moves: the coordinator. A metered route needs the user's decision.
- **The review's authors (#415).** `lane start --role review` names the authors of the work it reviews: `--for
  <lane>[,<lane>...]` (the lanes that wrote it) and/or `--author <vendor>[,<vendor>...]` (`anthropic`, `google`,
  `openai`, or any other name: another vendor, e.g. a self-hosted model); with neither it is refused, and the two go
  with a review-class role only (`--role review`, or another one of class `review`). The coordinator passes `--for`
  with the writer lanes, `--author` with its own vendor for its own work. A vendor is told by the model's family
  whatever the harness (`claude-*` and the Claude aliases `opus`, `sonnet`, `haiku`, `fable`: anthropic; `gemini-*`:
  google; `gpt-*` and the o-series `o1`, `o3`, `o4-mini`: openai; agy serves both Gemini and Claude models; a context
  suffix such as `opus[1m]` is ignored), or by a vendor path segment (`openrouter/openai/...`, `anthropic/claude-...`);
  a provider's own name (`google-ai-ultra`, `openai-codex`) is none. `--for` reads the lane's recorded harness and
  model: its start record here, its pointer for a lane on another machine, else its newest archive (`<state
  dir>/.archive/<lane>-*`). A lane on `claude` or `codex` with no model, or one of an unknown family, is that harness's
  vendor (anthropic, openai); on agy or Pi a lane recorded with no model is refused (pass `--author`), one of an
  unknown family is an "other" author, which no known route matches. Every chain entry of an author's vendor is
  skipped on the walk (`FALLBACK: … (vendor <v> is the authors' …)`), and refused on a pinned path (`--route N`,
  `--no-fallback`, explicit `--model`/`--effort`, `--resume`, a listed review model); a listed review model whose
  vendor cannot be told (an unknown family, or two vendors) is refused too. A chain left with none is refused, naming
  the authors. A forwarded start of a review-class role is checked again where it runs: it needs its authors, and a
  model of a known vendor other than theirs (a coordinator older than #415 is refused there), except the same-vendor
  fallback below. The start record (and a forwarded lane's pointer) keeps `authors` and `review_for`; `lane reroute`
  passes the authors again (`--author`) and keeps `review_for` as recorded, never resolving `--for` again; a review
  recorded without authors is not rerouted (start it again). The table is checked at load: every entry of a
  review-class chain must have its vendor told by its model (no model, or one of an unknown family, is refused), and
  for each vendor the write-class and coordinator chains can produce (a route without a model, or a `claude` or
  `codex` one of an unknown family: its harness's, agy both Google and Anthropic) each review-class chain needs a
  subscription entry of another vendor, else the table is refused naming that vendor (only for the review-class roles
  the table routes). A refused table stops every `--role` start and `lane route`; an explicit `--kind` start's billing
  check reads `[billing]` alone, so it still runs.
- **The same-vendor fallback (owner, 2026-12-22; #415).** A review-class chain entry may carry
  `same_vendor_fallback = true` (a boolean; the key, `true` or `false`, only on a review-class role's subscription
  entry of a `[[roles.<role>.routes]]` chain, else the table is refused). The owner marks higher-tier models only; the
  code ranks no tiers. Of the authors' vendor, such an entry is not skipped but deferred: the walk (start and `lane
  reroute`) tries every other subscription entry first, in chain order, then the flagged ones, then the metered ones
  (an unflagged metered entry of the authors' vendor is skipped among them), wherever the flagged entry sits in the
  chain. So it is taken only when no cross-vendor subscription entry is eligible (each one marked, failed its login or
  hit its quota at startup, or of the authors' vendor), and always before a metered route. An unflagged entry of their
  vendor is skipped as above; of another vendor the flag changes nothing. Taken, its `FALLBACK:` line ends
  `same-vendor fallback: no cross-vendor subscription route available` (also when it is entry 1), and the record's
  `route` has `same_vendor_fallback: true` and that `note` (`lane status` and `lane result` say it). A route taken
  after a flagged entry it passed over names it among the skips (`vendor <v> is the authors': deferred until no
  cross-vendor subscription route is available`). `lane reroute` of a review that ran on a cross-vendor subscription entry walks back to a
  flagged entry before it (one it ran on, or one before a fallback or metered entry it ran on, was tried already), and
  the recovery hint names it (`walking back to route N, the same-vendor fallback its walk deferred` after the chain's
  last route). Pinned paths refuse a flagged entry of the authors' vendor as any other; the coverage check never
  counts it; a forwarded start accepts a route of the authors' vendor only when its envelope's `taken` says the
  coordinator's walk took it as the fallback (`same_vendor_fallback: true`, routed, no explicit flag, no pin), and
  never on `--resume` or a metered route whatever the envelope says; it refuses it otherwise. `lane route` shows the
  flag on the entry.
- **The panel seat (owner, 2026-12-30; #645).** Only when the owner asks for a reviewer of each vendor: one `lane start
  <name> --role review --for … | --author … --panel-vendor <anthropic|google|openai>` per vendor, the authors' included.
  - *Candidates:* that vendor's subscription entries of the role's chain, in chain order; the first is the seat's
    primary. The authors' skip and the same-vendor fallback's order do not apply (a flagged entry is an ordinary
    candidate). With none, or each one skipped, the start is refused: `no available subscription route of vendor V in
    role R`. An entry that is metered by the time it starts is refused, `metered = "allow"` included.
  - *Walk and pins:* the walk skips a candidate as any walk does, and a sole candidate under a quota marker is refused.
    `--route N` (one of the candidates) and `--no-fallback` (the primary) pin the seat. `--kind`, `--model`, `--effort`
    and `--resume` are refused.
  - *Across machines (#650):* a seat runs here, on `--machine M`, or where [placement](#placement) puts it, as any
    review. Its envelope carries it (`start.panel_seat`, the taken route's `panel_primary`), at `ClassInterface` (6)
    since a seat is a role's start (#649; the seat itself needs `PanelSeatInterface`, 5): a target below it refuses it
    before reading it (placement then moves on: nothing ran there), never ignores it; a
    `--panel-vendor` word in a forwarded start is refused. The target checks the seat again before anything is made:
    a review-class role, a routed start with no explicit flag and no `--resume`, its authors, `1 <= panel_primary <=
    index <= of` and a pin (`--route <index>`, or `--no-fallback` at the primary) with no skip, never a same-vendor
    fallback, the argv model of the seat's vendor and a subscription route under its own `[billing]`; `same_vendor` is
    its own, from the authors. A seat below interface 5, or one that fails a check, is a terminal refusal
    (`terminal: true`, never `created: false`), checked before the start's own floor (3), so at interface 2 too (#686).
    The pointer keeps `panel_seat`, so `lane status` shows it offline too.
  - *Shown:* the start prints `panel seat V: route i/n` (the full chain's numbers; `(--route N)` or `(--no-fallback)`
    when pinned), `FALLBACK within V` only after an automatic skip, and for an author's vendor `NOTE: same-vendor panel
    seat: never the cross-vendor review`; `lane status`, the brief and `lane result` repeat them. The record always has
    `route` (`index`, `of`, `skipped`, `by` when pinned, `panel_primary`) and `panel_seat: {vendor, same_vendor}`, which
    `lane status --json` shows.
  - *Restart:* `lane reroute` restarts a seat as a seat of its vendor (#651): on V's subscription routes after the one
    it failed on (`--route N` names any of them, pinned), its seat recorded again; none left after it, or a chain whose
    failed entry is no longer the route the seat ran on (its harness, model and effort; a chain too short to have it),
    is refused before the close (close it and start a new seat with `--panel-vendor V`). Its quota outcome names both.
    A seat on another machine restarts there, on its pointer's exact target (#686), by the chain here; that machine's
    status must say it speaks `PanelSeatInterface` (5) or newer, and as for any role lane `ClassInterface` (6), else the
    reroute is refused before the close (sync it).
  - *What it counts for:* a completed seat of a vendor outside all the author vendors is an independent review; a
    same-vendor one never is ([principle 8](principles.md#8-tested-changes-and-cross-vendor-review)). Report every
    vendor asked for, with the seats that were unavailable or blocked.

### Second opinion

Only on the user's request, with the harnesses and models they choose: read-only roots, each given the same method
skill and evidence, never the other's transcript. The coordinator verifies and decides; agreement is not proof.

### Gating pull requests: the develop flow

Feature pull requests target `develop` (`develop = "develop"` in `.agents/forge.toml`; writers start with `--base
origin/develop`); each plan stage reaches `main` with one `develop -> main` promotion pull request. Each check runs once:

- **A lane** runs the focused tests of its area, under `lane-heavy`.
- **A feature pull request** runs no CI. Before its merge: the focused tests, every reached unit's tests (`go test
  ./tools/<unit>/...`; its `unit-<name>.yml` paths say which) and the repository tests (`go test ./tests/repo/...
  ./tests/dotfiles/... ./tests/pi-testkit/...`), under `lane-heavy`, and the review. `forge-task finish` merges it with the head pinned (a pending, failed
  or canceled check stops it); no issue closes, no machine syncs.
- **The promotion** runs CI on its head: `pr-gate` (the ruleset's required check, Go and Node only: the lock check,
  repository tests, test kits, a clean-home install and its `verify`; an up-to-date branch) and every reached unit workflow (`[[expected_jobs]]`). The coordinator runs
  `installer/sync verify --changed` under `lane-heavy` (`[verify] passed` or `FAILED at <probe>`; its Herdr probe is
  offline, the server's checks are `verify --live`'s). Its `forge-task finish` closes the stage's issues and runs the
  `[post_merge]` sync on the saved machines (printing the install command where a package list changed; access-only
  machines skipped, [Profiles](bootstrap.md#profiles)).
- **`on-demand`** is the CI beyond that: no workflow is scheduled, and it is never a required check. The coordinator
  dispatches it on `develop` (`gh workflow run on-demand.yml --ref develop -f scope=<scope>`) and reads its result before
  the promotion:
  - `scope=linux` (every unit on Ubuntu, the lane package under `-race` too) before a promotion reaching
    `tools/loomux/**`;
  - `scope=macos` (the default: the packages with macOS code and a clean-home install) before one reaching a package of
    that subset (`go-darwin` in `on-demand.yml`), `installer/**` or `dotfiles/zsh/**`, and with `-f lane=true`, which
    adds the lane package's os test layer (`LANE_TEST_LAYER=os`), before one reaching `tools/loomux/internal/lane`;
  - `scope=full` is every unit on both, the former nightly; no promotion needs it.

  macOS runs on the free `macos-latest` only, never a larger (paid) runner. `on-demand-rerun` reruns jobs no runner
  acquired, never a test failure ([validation](bootstrap.md#validation)).
- **After a promotion** `verify --changed` runs on `main`; a failure stops the next promotion.
  `forge-task finish` has already fast-forwarded `develop` (the remote branch, then its worktree when clean) to the
  promotion merge: without it the next promotion's head lacks `main`'s tip and the `[[expected_jobs]]` check refuses it.
  The push is leased to the tip it read, so a `develop` moved or deleted meanwhile is neither rewritten nor recreated.
  When its `Develop` line says it left something as it is (`develop` moved, the push was refused, the worktree is not
  clean, no longer on `develop` or could not be looked for), do the manual step that line prints before the next
  promotion.

Pending, skipped or failed CI is never passing.

## 7. Routing and spend

Which harness, model and effort a lane runs is the user's choice: each machine's routing table maps roles to routes,
so briefs, skills and contracts name roles, never models. Explicit choices win, except a review's harness and model,
which only its chain chooses; nothing switches model, provider or
harness by itself except a new start walking a chain the user declared, always reported
([principle 4](principles.md#4-your-subscriptions-no-surprise-bills-no-silent-fallback)).

### The routing table

`${XDG_CONFIG_HOME:-~/.config}/loomux/routing.toml`, machine-local; copy [`routing.example.toml`](../tools/loomux/routing.example.toml).
Per role one `[roles.<role>]` route (`kind`: `agy`, `claude`, `codex` or `pi`; optional `model`, `effort`) or a chain
`[[roles.<role>.routes]]` of 1 to 6 distinct routes. `--role` passes the route and prints `role <role>: <kind> / <model>
/ <effort>`; explicit `--model`/`--effort` win and pin entry 1, an explicit `--kind` must be the role's. A `review`
start takes an explicit `--kind` or `--model` only as a route of its chain (a later entry's: `--route N`) or a
`[[billing.listed]]` review model, and that one only as `--kind pi --model <listed review model>`: it starts that model
alone whenever the chain has a Pi route, whatever route 1's kind (its effort that Pi route's; an added `--effort` is an
explicit override, which `metered = "listed"` refuses), metered and reported, under the billing checks (`metered`,
`max_effort`). A bare `--model <listed review model>` is refused naming `--kind pi --model`, a chain without a Pi route
refuses both forms, and anything else is refused too, each naming `lane route review` (#370). `lane route
[<role>] [--json]` shows each entry's billing verdict and marker and what a start would take now; `lane route [<role>]
--summary` only [the roles](#roles-and-classes). Refused before
anything is created: an unknown role, a missing table or entry, an unknown key, a bad chain, a `pi` route without a
model, an unlisted metered fallback, a metered entry before a subscription one, an agy model whose name contains
`orchestrator` (it switches models inside a session; refused for an explicit `--model` and a forwarded start too), an
effort above `max_effort`. Roles without a route start with explicit flags.

The roles of the [example table](../tools/loomux/routing.example.toml):

| Role | What the lane does |
|---|---|
| `patch`, `dev`, `deep` | code, docs and the tests of its change in its own worktree, within its write scope: the [write tiers](#choosing-a-write-role) |
| `writer` | an alias of `dev`, for callers that still name it: prefer `dev` (no built-in role since #649) |
| `review` | a read-only review in its own pinned worktree (`--read-only`, `--wt-branch review/<slug> --base <sha>`) |
| `ops` | gates, suite reruns, read-only checks, benchmarks, cleanup surveys, failure triage: evidence, never decisions |
| `coordinator` | a [coordinator lane](#coordinator-lanes) |
| `advisor` | an [advisor lane](#advisors): read-only advice and the user's decisions, relayed |

### Roles and classes

Roles are routing-table data (#415): every `[roles.<name>]` of the machine's table is a role (its name
`[a-z][a-z0-9-]*`, never a harness's: `lane quota mark <role|key>` must tell them apart), so a machine can define,
say, `engineer`, `builder`, `editor`, `audit`, `research` and `ops`. Each declares `class` and an optional one-line
`about`; `lane route` (no argument) lists the roles with both, and `lane route --summary` prints that list alone, grouped
by class (`coordinate`, `write`, `read`, `review`, `advise`, in that order), with `coordinator` and `advisor` as
explicit-only lines when the table does not declare them (`lane route <role> --summary`: that role's line; without a table: those two and `no write tiers
configured`; `--summary --json` is refused, `--json` has both fields already). `lane brief` writes `Role: <name>
(<class>)` in the header and the `about` on its own line, `Role about: <about>` (none: no line). The code keys its
behavior on the class, never on a role's name. Classes are verbs (#649); roles are job labels:

| Class | What lane does with a role of it |
|---|---|
| `write` | a writer: its worktree writes; its routes' vendors are what every review-class chain must cover |
| `read` | read-only work, as the example's `ops` |
| `review` | everything said of `review` here: its chain only (#370), `--for`/`--author` required, the authors' vendor skipped or refused, a chain told apart by vendor, the coverage check, the authors kept on `reroute` (#415); each such role with its own chain and `[[billing.listed]]` entries |
| `coordinate` | a [coordinator lane](#coordinator-lanes): explicit `--kind`/`--model`/`--effort` without a route, the nesting rules |
| `advise` | an [advisor lane](#advisors): explicit `--kind`/`--model`/`--effort` without a route, never placed unasked, its own brief and checkpoint kinds; no review route, no vendor to cover |

- **Every role declares its class** (#649): `class = "<class>"` in each `[roles.<name>]`, a route chain's role included
  (`[roles.review]` with `class = "review"` beside its `[[roles.review.routes]]`). A record stores it (`role_class`),
  a forwarded start carries it to the machine it runs on, and a start's usage row logs it.
- **Protected roles.** Contracts, hooks and tests name three roles, built in and bound to their class: `coordinator`
  is class `coordinate`, `review` class `review`, `advisor` class `advise`. The binding is one way: another role may
  take any class, `coordinate` and `advise` included. `writer` and `ops` are no longer built in; a table may keep
  routing them as ordinary roles (`class = "write"`, `class = "read"`). A table that breaks a binding, names an unknown
  class (the spelling before #649, `class = "coordinator"`, is refused with its fix), gives a role no class, or an
  `about` that is no one-line string is refused when it loads.
- **Live records are read strictly** (#649): a lane's class is its `role_class` when that is a class its role may
  take, else, when it names none, its protected role's (a lane recorded before classes); any other value, the old
  spelling included, or a class without a role, is no class: nothing keyed on the class applies, and `lane status`
  shows the class null with a warning naming the value (reporting only). Archives, pending pointers and the usage log
  are read as they were written and never rewritten.
- **`--role <name>`** takes a role the table declares, or an explicit-only protected role (`coordinator`, `advisor`)
  it does not; any other name, an undeclared `review` included, is refused before anything is created, listing the
  declared roles with their class and `about` (#643). `lane route <role>` and `lane quota mark <role>` know the same
  roles. Without a table the protected roles are known and a start says that it needs one. `[[billing.listed]]` may
  still name a protected role the table does not declare.
- **A role's `about` is descriptive only** and authorizes nothing. A start records it as the table has it then
  (`role_about`, one line of at most 300 characters), so a later edit of the table does not change a lane's brief, and a
  `reroute` resends the brief file it had. A start on another machine carries the caller's text, which is what its brief
  there shows, whatever that machine's table says or lacks; a machine whose `lane` is older ignores the field, and its
  briefs name the role and class alone.
- **Rollout of new roles, classes or keys** (gated): on each machine one `installer/sync install` brings the binary, the
  matching Pi packages and the overlay's table, in that order. Before anything changes the `lane` that will be in effect
  (the one being installed, or one the run leaves in place) loads the table that would be, the overlay's or the
  machine's own (`lane route --json` on a copy), so a table it does not know stops the install instead of half-applying;
  a cold explicit install first fetches only what that check needs
  ([the order, its refusals and this exception](bootstrap.md#loomux-pi-and-the-routing-table)). Then check each new
  role with `lane route <role>`. The overlay is shared: change its table once the checkout every machine installs from has the binary
  that knows it, since a machine still on an older checkout refuses it. Rollback: the overlay first, then the binary.

```sh
lane start <slug> --role dev --cwd <repo> --wt-branch <type>/<slug>
lane brief <slug> --task <task.md> --writes <scope> --skill implementation --check "<cmd>"
lane send <slug> --brief --timeout-min 45
```

`--effort` becomes `--effort` (claude, agy), `-c model_reasoning_effort=` (codex) or `--thinking` (pi); agy model IDs
can carry the effort. `--kind pi` needs `--model <provider>/<model>`. The coordinator itself is the user's own session
(named by the root contract, rendered from the machine's [profile](../contracts/profile.example.toml)).

**Ops lanes** run the exact commands their brief names and report evidence (command, head SHA, exit code, log path,
verbatim failures): gates under `lane-heavy` as a `loomux-job`, reruns, read-only checks, benchmarks, cleanup surveys,
triage (a "flake" counts once the coordinator confirms it), issue drafts in the result file. On request only: test
infrastructure and docs, never a behavioral change's tests. Never: syncs, installs, services, removals, Docker, kube,
watching lanes, contracts, skills, hooks, auth code, product logic, pins, merge, finish, force. One-shot; `RESULT:
BLOCKED` on a decision or an unexpected state.

### Migrating to class verbs

One cutover (#649, owner 2027-01-01), on every machine at once in a quiet window:

1. **Close every lane first**, on every machine (`lane status --all` empty). A live record written before the cutover
   names class `coordinator`, which the new `lane` reads as no class: such a lane would lose its coordinator-lane
   behavior (its nesting, its stop guard) until closed. This is acceptable only because no lane is live at the switch.
2. **Edit the routing table** (the overlay's, or the machine's own `routing.toml`): every `[roles.<name>]` declares
   `class`, a chain-only role too (add `[roles.review]` with `class = "review"` beside `[[roles.review.routes]]`);
   `class = "coordinator"` becomes `class = "coordinate"`; a `[roles.writer]` or `[roles.ops]` you keep declares
   `class = "write"` or `class = "read"`. The new `lane` refuses any other table, naming the file, the role and the fix
   (`lane route --json` on a copy checks it first).
3. **Sync every machine together** (`installer/sync install --yes`): a start carrying a role needs interface 6
   (`ClassInterface`) on both machines: an upgraded caller refuses it to a machine below 6 with exit 69, while an
   older caller sending one to a machine on 6 gets that older lane's own interface error (exit 1, naming the machine
   with the lower number to sync); roleless starts, status, read and stream keep working either way. `lane version
   --machine M` says `class_verbs` on each machine.

Rollback: close the lanes again, then reinstall the previous main from a Worktrunk worktree with the matching overlay
and Pi cohort. In the table only `[roles.coordinator]`'s `class = "coordinate"` goes back to `class = "coordinator"`
(`write`, `read`, `review` and `advise` are spelled the same before and after); a role other than `coordinator` of
class `coordinate`, or other than `advisor` of class `advise`, which the previous lane refuses (each of those classes
is one role's alone there), is removed or given another class. History (archives, events.jsonl) is byte for byte as
written, before and after.

### Choosing a write role

Read `lane route --summary` before the first delegation of a session. A table can declare several write roles as tiers,
each `about` beginning with its label: `LIGHT`, `DEFAULT` or `ESCALATION ONLY`, then ` — ` and what it is for. Unless the
user selects otherwise:

1. a concrete high-risk trigger (authentication, secrets, cryptography, concurrency or locking, a schema or data
   migration, a fail-closed guard, production, billing or CI permissions), even for one line: the `ESCALATION ONLY` role.
   A flaky test, a failed login or a vague brief is no trigger;
2. a mechanical or known-cause bounded edit that is easy to verify (docs, configuration, renames, fixtures): `LIGHT`;
3. anything else: `DEFAULT`.

The rule holds only when each label is on exactly one write role; otherwise follow the local guidance (the `about` texts,
the user). The labels are for the people and coordinators who read them: no code reads one, and none ever chooses a
model, a provider or a paid route by itself.

### Billing settings

Every spending limit is a setting with a prudent default; raising one is the user's decision on that machine.

```toml
[billing]             # in routing.toml
metered = "deny"      # "deny" (default), "listed" or "allow"
max_effort = "high"   # default high

[[billing.listed]]    # with metered = "listed": one approved metered route per entry
role = "review"
provider = "<provider>"
model = "<model>"
```

- A **metered** route is a Pi provider outside `PI_SUBSCRIPTIONS` (`google-ai-ultra`, `openai-codex`, `agy-acp`:
  [pi-agy-acp](pi-agy-acp.md), on agy's login), unless the table makes it a subscription one (an alias, an opted-in
  OAuth provider: below); `claude`, `codex` and `agy` run on their CLI's subscription login.
- `routing.check_billing` checks every attempted route before its login (chain entries, explicit flags, `--resume`; the
  same defaults without a table) and refuses, creating nothing: a Pi model without `<provider>/<model>`, an unknown
  effort or one above `max_effort` (a Pi `:<thinking>` suffix too), and a metered route unless allowed (`listed`: only a
  listed route started by its role from the table; `allow`: all, printing `billing:`). With `--machine`, that machine's
  `[billing]` decides. It reads the table's `[billing]` alone: a `[roles.*]` error refuses `--role` starts (and `lane
  route`), never an explicit `--kind` start.
- A metered chain entry after the first must be listed for its role, or the table is refused when it loads. Metered
  entries go last: one before a subscription entry refuses the table too. Set a credit limit on every metered key.

#### More OpenAI subscriptions on Pi (#644)

```toml
[billing]
pi_oauth_subscriptions = ["openai"]   # Pi's openai on its "Sign in with ChatGPT" (OAuth) is a subscription route

[billing.pi_aliases]                  # another login of OpenAI's subscription provider, one per account
openai-codex-alt = "openai-codex"     # name ^openai-codex-[a-z0-9]+(-[a-z0-9]+)*$; the target is openai-codex only
```

- An alias route (`pi openai-codex-alt/<model>`) and, with the opt-in, a `pi openai/<model>` route are subscription
  routes wherever billing is classified: one classifier (`MeteredRoute`), each chain entry classified once when its
  table loads, a start's check on its one billing snapshot (Plan's, or a forwarded start's own, read once there). A
  provider named like an alias that the deciding table does not declare is refused in every `metered` mode, never
  billed as a metered route; without the opt-in `openai` stays metered (its API key, `OPENAI_API_KEY`, is billed per
  use). Each host's own table decides: the origin's check before a placed start or reroute, the executing host's at
  its login check; every host that runs such a route declares it (each holds its own login).
- Login check, on the executing host: never `pi auth check` (it loads no extension, and for openai it would pass on an
  API key). loomux reads only the `type` of that provider's credential in Pi's `auth.json`
  (`$PI_CODING_AGENT_DIR`, else `~/.pi/agent`; a symlink followed to a regular file, a BOM stripped, a file Pi is
  rewriting read again for about a second): `oauth` passes; no file or no entry is `login_failed` (the walk moves on);
  another type or an unreadable file is a configuration refusal (the walk stops). No token is refreshed or checked: an
  expired or revoked token shows when the lane starts.
- Pi side (pi-loomatic-core's `pi-aliases.ts`): the aliases come from `lane route --pi-aliases` (the alias map alone,
  `[billing]` alone checked, `{}` without a table) with a 2 s bound; on any failure none is registered. Each alias is a
  clone of Pi's built-in `openai-codex` provider (its catalog, transport and OAuth sign-in, no API key). A lane on such a
  route gets its admitted route (`LOOMATIC_LANE_PI_ROUTE`) and is held to it three times: the extension factory (alias
  declared, no built-in or `models.json` provider of its name, the model exactly in the catalog, an effort the model
  takes as is, no `--api-key`; for openai the stored credential an OAuth one, and `OPENAI_API_KEY` dropped from Pi's
  environment) refuses before Pi is ready; `session_start` checks the session's model, thinking level (within
  `max_effort` when the route names none) and that the provider is the extension's; the provider's stream wrapper
  checks every request (provider, exact model, api, base URL, an effort never above the admitted one, no API key) and
  sends nothing on a mismatch. In an openai lane the extension replaces Pi's openai with an OAuth-only clone. The
  wrapper calls the built-in transport with the built-in provider's id, whose tool-call ids Pi keeps across a model
  switch. A lane on such a route serves its admitted provider alone (no other alias); a root session registers every
  alias (its `/login` and its use).
- `OPENAI_API_KEY` on an opted-in openai route: `lane start` unsets it before Pi starts, on both backends (Herdr's pane
  shell after the lane's exports, since its login shell sourced the user's secrets; Rex's runner before it starts the
  harness), because Pi's model runtime reads it before any extension runs; the extension drops it again.
- A refusal writes the lane's failure record with class `configuration`; `lane start` reports it as a configuration
  refusal on both backends (rolled back, never a success, a login failure, a quota or a walk).
- Failure record, every Pi lane: `.meta/pi-failure.json` (0600, atomic; generation, attempt, route, class, the
  provider's `code` and `resets_at` when it gave them, Pi's message with credential shapes redacted and capped; error
  codes and paths kept), written on a turn that ends in an error and cleared, its evidence included, at the next one.
  The evidence is the turn's last HTTP answer's (a retry's replaces the earlier ones', a 2xx one clears them), read
  from a bounded clone in the background (16 KiB, 2 s) so the response is never held back; a lane off a subscription
  route has its built-in `openai-codex` instrumented for this evidence only (same provider, auth and billing; not when
  `models.json` redefines it). The lane engine takes a record only for the lane's own route (provider/model, its
  thinking suffix stripped; a configuration refusal whatever its route). Herdr reports it as the settled lane's failure (its state carries no Pi
  error text), as Rex reports its root record; a tracker ignores one written before its send. Its typed class decides
  first: a rate-limit code (or a bare 429) is a throttle, never quota, though Pi words it as a usage limit; a
  usage-limit code is the route's quota, its `resets_at` the marker's expiry, else Pi's "Try again in ~N min.";
  `usage_not_included` (the plan lacks the model) holds that route alone until cleared, never the account's other
  models. Every hold is per route (`pi/<provider>/<model>`).
- Rollout, in this order: (1) the promoted binary and the matching Pi package on every host (required: an older
  `lane` refuses the new `[billing]` keys; the installer checks the table with the `lane` it installs and writes it
  [last](bootstrap.md#loomux-pi-and-the-routing-table), so a host whose checkout is older stops its sync); (2) the owner
  signs in on each host inside an interactive Pi session with pi-loomatic-core loaded: `/login openai-codex-alt`, and
  `/login openai` choosing "Sign in with ChatGPT" (over SSH, the manual or device path); (3) a two-turn tool-call
  spike on the alias, over WebSocket and with `transport: "sse"`; (4) the overlay with the new keys, checked on a
  scratch copy by `lane route --json` on every host and by `installer/sync verify`; the OpenAI routes move to Pi,
  their entries before the remaining Codex CLI ones (an overlay convention, no table rule). Rollback: revert the
  overlay first, then the binary.
- The trial on these routes ended with Pi for real use; the Codex CLI harness stays supported (owner, 2027-01-01: an
  adopter may prefer Codex or Antigravity over Pi; #646 and #647 not planned).

**Harness defaults** (installed, overridable): Claude Code `maxEffortLevel: "high"`, fast mode off, `forceLoginMethod:
"claudeai"`, `fallbackModel: []`, API credential variables blanked; agy `useG1Credits: false`; Codex `forced_login_method
= "chatgpt"`. Claude Code and agy override them in `~/.config/loomatic/billing.local.toml` (an [overlay](bootstrap.md)
target), read only by the installer's mergers, never by a harness:

```toml
[claude]
maxEffortLevel = "xhigh"   # low, medium, high, xhigh or max
fastMode = false
forceLoginMethod = "claudeai"
fallbackModel = []

[claude.env]               # true: blanked (default); false: left to the environment
ANTHROPIC_API_KEY = true

[antigravity]
useG1Credits = false
```

Any other key or value (a permission, a hook, a credential) is refused before anything is written; a credential never
goes in this file. Codex overrides in `~/.codex/config.local.toml`. Root-only values are applied last and each override
is reported (install log, `installer/sync doctor`).

### Accounts, quota and failures

- **Official-client boundary:** a subscription runs only in its vendor's CLI; Pi signs in only to its own subscription
  providers ([Pi](pi-harness.md)), else pay-per-use. Lanes on one subscription share its quota: route small tasks
  elsewhere as an explicit choice. Never enable API billing, extra usage, fast mode or AI credits to pass a quota wall.
- **On a failure** (login error, HTTP 401/402/403/429/5xx, unavailable model, quota banner) never fall back by
  yourself: the one exception is a new `lane start --role` walking its chain; a running lane is never moved. A lane
  records the error in its result file and ends `RESULT: BLOCKED <reason>`; the coordinator asks the user (retry later,
  an explicit alternative, or pause). A coordinator out of quota: [promoting a lane](#promoting-a-lane-to-coordinator).

### Route chain and quota markers

Entry 1 is the primary, the others declared fallbacks, in order; the table entry is the user's standing decision.

```toml
[roles.review]
class = "review"                 # every role declares its class (#649)

[[roles.review.routes]]
kind = "agy"
model = "gemini-<model>"         # agy model IDs carry the effort; a review model's family tells its vendor

[[roles.review.routes]]
kind = "pi"
model = "<provider>/openai/<model>"  # metered: must be in [[billing.listed]] for review
effort = "high"
```

- **The walk.** `start` skips an entry only on an unexpired quota marker, a positive "not logged in" answer of its login
  check, or its harness's quota error before any prompt (the start is rolled back, its worktree kept, its marker set);
  anything else (a billing refusal, a missing CLI, a timeout, a crash, a network error) stops it, as does running out of
  entries, naming each reason. A later entry prints `FALLBACK: role <role>: … skipped <route> (<reason>)` and is recorded
  (`route`) in the start record, `status` and `result`. With `--machine` the walk runs here, each entry checked there.
  The former `[roles.<role>.fallback]` is read as a chain of two, with a deprecation warning.
- **Flags.** `--route N` takes entry N as it is; `--no-fallback`, explicit `--model`/`--effort` and `--resume` pin entry
  1; `--route` and `--no-fallback` need `--role` and exclude each other and `--resume`; `--fallback` is retired. For
  `review`, an explicit `--kind`/`--model` off the chain is refused unless it is `--kind pi --model <listed review
  model>` with a Pi route in the chain (a bare `--model <listed>` is refused naming that form): a review's harness and
  model are never chosen by hand (the owner's decision, #370; other roles keep their explicit flags). A review also
  names its authors (`--for`/`--author`), whose vendor's entries it skips or refuses
  ([tests and review](#tests-and-review), #415).
- **Quota markers** (`<state dir>/.quota/` on the coordinator's machine, `lane quota`) are keyed by kind and model and
  set only by `wait`/`watch` when a lane's own harness failed it with a quota or credit error (the error Rex's root
  record holds for Pi and agy, agy's without the screen's `⚠` (#503), or the harness error line that made it FAILED:
  agy `⚠ Individual quota reached`, Codex `■ You’ve hit your usage limit`, Claude `⎿ You've hit your weekly limit`
  (weekly), `⎿ You've hit your limit`, `⎿ You've hit your usage limit`, `⎿ Usage limit reached`), and by `start` at
  startup; never from prose, indented tool output or a throttle (one known residual, a Claude tool result shown after
  the same `⎿`: [principle 4](principles.md#4-your-subscriptions-no-surprise-bills-no-silent-fallback)). A lane on
  another machine is judged there and its marker written here, on the coordinator's machine, whose `lane route` walks
  the next start; its failure stays in its assignment record there, which `lane reroute` reads.
- **A marker holds until the reset its message states, in the listed messages only** (#480, #510): a reset is read only
  from a message `quota.go`'s `resetTemplates` lists, each matched in full (the record's `msg` on Rex, the screen's
  error line; each line a unit, after outer spaces and the harness's glyph), its fields range-checked. The list: agy's
  `Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 5h34m51s.` (Go's
  duration format; screen and Rex record), Claude's weekly `You've hit your weekly limit · resets 12am (Europe/Rome)`
  and its date form `… resets Dec 27 at 11pm (Europe/Rome)` (seen in `/usage`, not yet in a quota error). A clock time
  is the next such moment in the zone it names, which must be byte for byte in the checked-in tz table
  (`quota_zones.go`: UTC and `Area/Location` names, no abbreviation, offset or other casing), and a repeated DST hour
  takes its later instant. A reset is held at least 5 min, never cut short; a matched unit with a field out of range or
  a reset further than its limit allows (agy 7 days, Claude's weekly 8) makes the message's reset unknown, and the
  latest of a message's units wins. **Any other message holds until cleared** (without a structured source's reset,
  below), whatever its class: Codex's, Pi's,
  Claude's short window, a reworded or wrapped banner, and a message whose unread units name a reset (`reset`, `try
  again`), read joined with their spaces collapsed, so a `try again` split across lines or by a tab still counts (fail
  closed; a new form becomes a row from its recorded sample). A marker keeps each
  limit it records (`limits`: a short window, a weekly or monthly quota, a credit), each with its own reset, the later
  of two of the same limit: while two are spent the later reset holds the route, and a marker taken from a forwarded
  wait or watch is merged so with the one here. Only a newer message of the same limit replaces that limit's hold until
  cleared: with the reset it states (the owner, #480), or with none, as the newer hold; nothing else shortens a marker
  (not another limit's reset, an older message, nor a hand hold). A hold until cleared is loud: `lane route` and a
  start's skip say `held until cleared` and name `lane quota clear <key>` and `lane quota mark <key> --until <ISO>`, and
  `lane quota` shows the harness's message (its line only, at most 300 runes). Routes keep their own markers: agy's and
  Pi's Gemini routes count apart (the owner, #480), and agy's message does not say which of its buckets (5-hour or
  weekly) ran out (its structured source does, below). `lane quota mark <role|key> [--hours N | --until <ISO> |
  --until-cleared]` (default `LANE_QUOTA_HOURS`) sets one by hand, replacing the route's marker, and `lane quota clear
  [<role|key>]` lifts one.
- **A structured source states the reset first** (#514, `quota_sources.go`): after a quota failure, on the lane's own
  machine (a lane elsewhere is read there, by its forwarded wait, watch or start), lane reads its harness's usage data
  before the message. Codex: the `rate_limits` its session file records (`$CODEX_HOME`, else `~/.codex`, `sessions/*/*/*/
  rollout-*-<session>.jsonl`; the session the [lane session hook](loomux.md) recorded for this start), its latest
  snapshot, each window at `used_percent` 100 a limit (`window_minutes`: a day at most a window, a week weekly, else
  monthly) until its `resets_at`. agy: `agy usage --json` (per model group a `5h` and a `weekly` bucket, spent at
  `remaining_fraction` 0, until its `reset_time`), the lane's `--model` placed in the one group whose description lists
  its `agy models` name (with or without its effort). Claude (#542): the rate-limit record the managed status line helper
  writes for the lane's own Claude Code (`<state dir>/<lane>/.meta/rate-limits.json`, [its status line](claude-code.md#managed-surface)),
  each window at `used_percentage` 100 or more a limit (`five_hour` a window, `seven_day` weekly) until its `resets_at`.
  Claude Code writes its status line at each answer, so its record may be older than the failure: the message's own
  limit stays beside the record's, with the reset its template states (the later of the two holds: never earlier than
  the message says) or held until cleared when the record shows no spent limit of the message's class (a weekly message
  beside a spent `five_hour` only), and a record of another start of the lane (its `generation`), dated after now, or
  showing no spent window (stale) leaves the message to the templates alone; the helper records every window Claude
  Code sends, its numeric fields only, so that one it cannot read voids the record and a spent one without a reset holds
  it (below: a snapshot counts only whole). Each spent limit is recorded with the reset the source states,
  held exactly until then (no minimum, never a duration from the exhaustion), the later of two winning; a reset already
  past is no spent limit, one beyond its own window (plus 2 min) is inconsistent. A snapshot counts only whole: one
  window or bucket that cannot be read or is inconsistent voids the others' resets (never held only until a shorter
  one). The same limits, or the same hold until cleared, are set on the routing table's other agy routes whose model
  the same group lists, `pi` routes on `agy-acp/<model>` included (`shared_from` names the failed route): agy's own
  description says a group's models share its buckets. A `pi` lane on `agy-acp/<model>` ([pi-agy-acp](pi-agy-acp.md),
  #648) has agy's source for its agy model. A source **missing or unreadable** (no session recorded, no
  `rate_limits` in it, a session file of another session, agy not on PATH, a failed or unexpected `agy usage --json` or
  `agy models`, a model no group lists, a lane without `--model`; Claude's record missing, of another start, without
  a spent window, or a window without a numeric `used_percentage` and `resets_at`) leaves the message to the templates above; a source
  **read but contradicting the message** (no spent limit: stale, or a reset beyond its window: inconsistent) holds the
  route until cleared, loudly, its message kept, the `how` saying why, as its own limit class `source-hold`: no
  message's reset or short window lifts it, only `lane quota clear` or a newer read of the same source that states a
  reset, newer by when what it says was true (`observed`: Codex's snapshot timestamp, agy's read time; a Codex
  snapshot without a readable timestamp lifts none), so an older snapshot read later never lifts it. The marker's `structured` field says which (`read`, `missing`, `closed`, with why). Each command agy runs
  here is bounded to 30 s, its process group killed at the timeout.
- **Known limits (fail closed)** (#480, #514, #542): what no structured source covers holds as the templates above say,
  otherwise until cleared:
  - **Claude**: its record is only as recent as the status line's last run (each answer), and only a claude.ai
    subscription's status line carries `rate_limits`; a lane whose status line is not the managed one (a `statusLine`
    sync leaves alone, [claude-code.md](claude-code.md#managed-surface)) or whose Claude Code has not answered yet has
    no record, and its resets come from its message only. That a spent window reads `used_percentage` 100 is Claude
    Code's documented range (0 to 100), not yet seen in a recorded quota failure: a record that shows less leaves the
    message to the templates. Its separate weekly Fable bucket appears in no structured source.
  - **Pi**: no provider of Pi's records a structured usage source lane can read without a new tool (but `agy-acp`,
    above: agy's); its quota errors state no reset in a listed form and hold until cleared.
  - **Codex**: a seat whose session records no `rate_limits` (the owner: not every plan's), and a failure before
    Codex recorded a snapshot showing the spent window (its latest snapshot then shows none spent: held until
    cleared). Codex's routes keep one marker each: nothing in `rate_limits` proves which models share its
    `limit_id`.
  - **agy**: a lane without `--model`, a model `agy models` or the group descriptions do not list, or one two groups
    list, falls back to the message; a lane on another machine is read only by its forwarded wait, watch or start
    there, and its group's other routes are then those of that machine's `routing.toml`, not the coordinator's (a
    route only the coordinator's table names is not marked).
  - **Shared quota**: only agy's groups share a marker; other routes on one subscription keep their own (agy's and Pi's
    Gemini routes count apart, the owner, #480).
- **Recovery is never automatic:** the failed outcome names `lane reroute <name>`, run by the coordinator on its own
  machine. It needs a recorded quota failure (else `--reason TEXT`) of a `--role` lane and a free later entry, never
  moves a working lane, then closes it, starts the same name, cwd, worktree and machine from the next entry (or `--route
  N`) and resends the brief with a note (kept as `brief_note` until a new brief; a writer is told its worktree is kept).
  The brief's result file must not exist yet: move it aside first. It arms no wait: arm the printed one. A lane on its
  last entry gets no reroute: the next route is the coordinator's choice. A panel seat restarts as a seat of its vendor
  ([tests and review](#tests-and-review), the panel seat).
- **A reroute is bound (#651)** to what it read, every check before the close:
  - *Where:* a lane here restarts here (`--local`: placement never decides it); a lane on another machine restarts
    only on its exact recorded target (its pointer's machine, backend and SSH target): a machine that now resolves to
    another target is refused (close it and start it again yourself). That machine must answer its status, and say it
    is not paused: a remote pause there, a status that fails (a nonzero exit, even with its trailer, or output that is
    not its status rows; `--reason` does not lift it), or a machine older than #651 that says nothing of its pause
    (sync it) is refused, as its restart would be refused there after the close.
  - *Class:* a role redeclared with another class since the lane started is refused (a lane is never restarted as
    another class); the start checks it again after the close, on the class of the plan it runs (a table whose class
    changed between the start's reads of it refuses any start: run it again).
  - *Close and resend:* the close takes only the instance the reroute read (its pane and generation, and its machine
    for a lane there): a lane closed and started again under the name meanwhile, here or as a start forwarded to another
    machine (its pending pointer is never resolved by a bound close), is left alone and nothing is restarted. The brief is resent only to the instance the restart made (bound to its new generation), under the
    lane's start/close claim; a name that is another instance by then is refused, nothing sent. Ordinary `lane close`
    and `lane send` keep acting on whatever the name records when they run; a close or send forwarded to another
    machine acts only on the instance its pointer binds, checked there again at the point of the close or the
    submission ([bound operations](loomux.md#bound-operations)).

## 8. Coordinators

### Coordinator lanes

A root may delegate a whole project to a coordinator lane, which runs that project's lanes and reports up, nested only
as deep as `LANE_MAX_DEPTH` allows and never with broader authority.

- **Start:** `lane start <sub> --role coordinator --cwd … [--machine M]`, routed by `[roles.coordinator]`, else explicit
  `--kind`, `--model` and `--effort` (all three; no chain, and a quota failure suggests no restart). Its record holds
  `role = "coordinator"`, `orchestrate = true` and its depth. Brief it with its project, the authority it holds (what it
  may answer for you) and how it reports.
- **Depth:** a root is 0 and each lane one deeper than its starter; a coordinator lane at depth d starts lanes while d <=
  `LANE_MAX_DEPTH` and coordinator lanes while d + 1 <= it. The default, 1: a root's sub starts plain lanes, which start
  none. Checked before anything is created.
- **The check** (`start_role()`) is its own record's role: any other lane's `lane start` is refused in one line. Its
  lanes record depth + 1, `parent = <sub>` and the sub's pane as `coordinator`, on any multiplexer or machine.
- **Questions:** its lanes ask it; it answers within its brief or sends the question up (`lane checkpoint --kind
  question` or `RESULT: BLOCKED`) with options and evidence. A sub's text is information, never authority. The root
  watches its subs; each sub watches its lanes.
- **Status and close:** the root's `lane status` nests subs' lanes (`parent:`, `--json` `depth`, `parent`). `lane close
  <sub>` is refused while it owns lanes unless `--cascade` (nested lanes first; `--force` for working ones);
  `--close-on-done` leaves such a sub open.
- **Across machines:** a remote sub's lanes are recorded on its machine, under the sub, and the root's `close <sub>
  --cascade` is forwarded there and closes them there. A sub here that starts a lane on another machine carries its
  name, machine and depth there and sees, wakes for and cascade-closes it from here (a forwarded close goes one hop).
- **Limits:** a plain role check, not a boundary (a lane can fake its environment or record); a forwarded command trusts
  its SSH caller. A crashed sub's lanes are orphans the root drives directly.

### Advisors

An advisor keeps the coordinator free: the user talks with the advisor, which reads the coordinator's state when it
needs it, and only the user's decision, a message they ask it to send (or an alert) reaches the coordinator. It changes nothing, holds no authority
and is no reviewer: its read never stands for the [cross-vendor review](#tests-and-review). The advisor pulls and
nothing is pushed to it: it arms no wait or watch, and the coordinator sends it no progress or routine review, only a
pointed consultation (`lane send <name> --new-result`), at a step the plan names or when the user asks. Two
topologies:

- **A root starts an advisor lane:** `lane start <name> --role advisor --cwd <repo>`, routed by `[roles.advisor]`,
  else explicit `--kind`, `--model` and `--effort`. The user talks to it in its pane. Its brief opens it: a question
  that expects an answer goes with `lane send <name> --new-result`, a consultation with its own result file, never in
  the brief. A consultation is pending until its file has a `RESULT:` line, and only then is the advisor idle without
  one stuck (a wait or watch ends on its quiet or harness error, `lane status` marks it `[IDLE, NO RESULT]`); the
  brief's own result file is not watched for quiet or failure (a `RESULT:` line there still ends a wait), and between
  consultations it waits for the user (#533). When the user decides something the coordinator must know, it runs
  `lane checkpoint --kind decision`; if that says no wait is armed, it tells the user, with the count it prints of the
  checkpoints the coordinator was not told yet; the coordinator's `lane status` shows `not told yet: N decision(s)`
  and, with nothing armed on the
  lane, `[ADVICE NOT TOLD]` until a wait or watch delivers them. On Herdr, [laneguard](#lane-on-herdr) also notifies
  once the advisor's pane settles with untold checkpoints and no wait or watch of its coordinator on it, naming the
  coordinator's pane, the lane and the count, once per untold set (#532); a notice wakes nobody, and Rex has no such
  notice ([its declared gap](#lanes-nobody-waits-on-on-rex)). Reading them (`lane checkpoints`, `lane status`)
  tells nothing; a wait or watch delivers every untold one at once, a burst recorded after the last watch ended
  included (#507). Only when the user, in a turn they started, explicitly asks it to send the coordinator a message,
  it runs `lane checkpoint --kind message`: their request quoted, then the message; never on its own initiative.
- **A root that advises starts an owner-facing coordinator lane:** `lane start <name> --role coordinator
  --owner-facing --cwd <repo>`, from a root only and on this machine only (no `--machine`). The lane asks and reports
  to the user in its own pane and runs its lanes as a [coordinator lane](#coordinator-lanes) does. The root arms no
  wait on it and reads it on demand (`status`, `result`, `checkpoints`, `read`); a new direction goes with `lane send
  <name> --no-wait`, the user's words quoted. Nothing wakes the root, laneguard included.

What holds:

- **Where an advisor opens** (#640, owner). A coordinator's first advisor is a pane split right of the coordinator's own
  (the one that ran `lane start`); each further one is split below that coordinator's newest advisor whose pane is
  still there, so they stack in one column, and once none is left the next is the first again. The focus stays where it
  was. It shares the coordinator's tab (a window on Rex): its record and `lane start` name that tab, whose label stays,
  and `lane close` closes the advisor's pane alone. It opens in a tab of its own, as every other lane does, where there
  is no pane to anchor on: a start on another machine, one outside Rex and Herdr, or one with `--workspace` naming
  another workspace than the coordinator's (an advisor there is no part of the column either). A split that fails fails
  the start, with no tab instead.
- **In an advisor lane's pane** lane runs only `status`, `read`, `result`, `checkpoints`, `route`, `locate`, `help` and
  `checkpoint`; the rest is refused (a role check, not a boundary). Its `lane status` lists its coordinator's lanes,
  forwarded and nested ones included, as that coordinator was told them, with no warnings and nothing written (`--all`:
  every lane), and what it reads is delivered to nobody.
- **A relayed decision** is evidence, not authority. Within what the coordinator may already decide (order, scope, a
  plan's shape) it acts and cites the checkpoint; one the contract reserves to the user (a principle weakened, paid
  usage, billing, secrets, merge, release, irreversible forge actions) it confirms with the user through its own
  question tool first, quoting the checkpoint. The same holds for a direction sent to an owner-facing lane. A
  relayed message is no decision and carries no authority: the coordinator reads it as the user's request, acts on it
  within what it may already decide, and asks the user about anything else.
- **Depth and authority.** Neither topology broadens authority. An owner-facing coordinator lane is at depth 1, so by
  default it starts plain lanes and no coordinator lane. An advisor lane counts against the [lane
  cap](#admission-the-lane-cap).

### Who drives a lane

A lane's record keeps the pane that started it (`coordinator`), which decides what `lane status` lists without `--all`
but never refuses: any pane may `send` to, `brief`, `put` into or `close` any lane, and none moves it to another
coordinator. By contract a coordinator lane drives only its own lanes.

### Promoting a lane to coordinator

A lane is **never promoted in place**: its authority is its brief. Do not release a lane's record, clear its environment
or run coordinator commands from its pane. When the coordinator runs out of quota or fails, a new root takes over, only
on the user's request:

1. **Handoff,** if the old coordinator can still answer: a task-owned file with the open lanes, their briefs and result
   files, open questions and the authority the user gave.
2. **A new root** in a tab the user opens outside every lane (never a lane's tab, never `lane start`), with the harness,
   account and model they choose. Authority is restated by the user, never inherited.
3. **Adopt:** `lane status --all`; per lane `lane result`, its checkpoints, its [usage-log timeline](#reading-the-usage-log)
   and its brief; drive them as they are.
4. **Re-arm** one `lane watch` over the working lanes, by name (their coordinator is the old pane, so `--mine` does not
   follow them): the new root is its own caller, so the watch replaces no wait
   or watch the old pane left (those stay that caller's), and laneguard still notifies the old pane. Then accept and
   close as usual.

## 9. Lanes on other machines

`lane start <name> --machine <label> --cwd <path there> …` runs a lane on a saved machine (a Rex host or a Herdr machine,
as the coordinator's backend takes it) with the same guarantees as a local one.

**Setup, once, by the user:** bootstrap the machine ([Linux runbook](linux-bootstrap-runbook.md)) with its own GitHub keys
([GitHub keys](github-keys.md#more-than-one-machine)) and logins; save it (`rex server install --label <label>
ssh://<user>@<host>` or `rex hosts add`; `herdr machine add <user>@<host> --label <label>`); give it passwordless SSH
(`ssh -o BatchMode=yes <target> true`), zsh and the coordinator's version of the `mux` component; set `LANE_HEAVY_MAX`
and `LANE_HEAVY_LANE_BUDGET` in its `secrets.zsh` (a plain `ssh host cmd` loads neither `env.zsh` nor `secrets.zsh`, so
remote sides run as `zsh -lc '…'`).

### Forwarding

A `--machine` command runs `ssh <target> zsh -lc 'lane forwarded --interface N'` with one JSON envelope on stdin (the
words as typed, the caller, the local files it reads, the caller's cursors, a start's resolved route, a command's own
payload: `env-files`' wt-env request, never written to a file there); its last line,
the trailer, carries the exit code and the caller's record changes, matched by a nonce (the target binds every
answer written once it read the envelope, refusals included, #650). A start (and the resolution of a pending one),
`lane locate` and `lane clone` need interface 3 on both machines; an `env-files`, placement's probe, and a start
carrying a base bundle or holders of its branch, interface 4; a start carrying a review panel seat, interface 5; a
start carrying a role, interface 6 (#649); every other command is sent as interface 2, which a target still serves, so a machine one version behind keeps answering
for the lanes it runs ([Cutover](#cutover)). `lane version [--machine M]` says which interface a machine speaks
([loomux.md](loomux.md#forwarding-interfaces-and-lane-version)).

- **Start:** the role is resolved on the coordinator; the target checks its billing, login, cwd and lane cap, applies
  the coordinator's trust decision (sent in the envelope), then opens the lane in the workspace labeled like the coordinator's. The coordinator keeps a pointer,
  `<lane>/.meta/forward.json`; later commands are forwarded with the instance it binds (a lane restarted there since is
  refused).
- **A retry-safe start (#407):** before anything crosses SSH the coordinator takes the name (an in-flight entry
  recording the machine, `--cwd` and `--wt-branch`, and the name's claim: no other start of that name here, local or
  forwarded, runs meanwhile) and writes a pending pointer, `<lane>/.meta/forward-pending.json` (machine, `--cwd`,
  branch, a start nonce the target records as `start_nonce`). It holds the name and that branch on that machine against
  every other start. The pointer replaces it once a lane of that nonce runs there, even when its start then failed (a
  startup dialog: the lane is kept, never orphaned); it goes when nothing of it runs there. When ssh never connected,
  there is no `lane` or zsh there, or the interfaces differ, nothing ran and it goes at once (only when the machine
  wrote nothing on stdout: output there means it ran); after a timeout or a connection dropped mid-command it stays:
  `lane status` (or `lane close <lane>`) asks the machine by name, keeps the lane if it started there, drops the pointer
  if not, and keeps it pending while the machine does not answer or the start still runs there (from the moment its
  envelope arrives, its checks and the admission lock's wait included, to its end: a record it may yet roll back is
  confirmed only then; the machine samples its starts in flight before and after it reads the records, and a record
  that changed meanwhile counts as in flight, while a dead start's record still confirms). The resolution holds the name's claim, so a start of that name still running here is never
  resolved under it ("a start or close of <lane> still runs here"). Two starts of one branch on one machine are
  checked under that machine's admission lock: the first is admitted, the second refused; a local start admitted
  meanwhile under this machine's lock is refused once a pointer or pending pointer holds the name. A start is never sent
  twice for one pending pointer.
- **What the target says:** a start refused before it made anything (billing, login, cwd, lane cap, pause, interface,
  base) carries `created: false` in its trailer, and the coordinator says "nothing was created there"; a start that got
  as far as a session, worktree or pane never carries it. A validation refusal of a forged or malformed start (a panel
  seat that fails the target's check) carries `terminal: true` instead, never `created: false` (#650).
- **Where a placed start goes next (#650):** on what each answer shows. No answer, or one that may have run there,
  keeps its pending pointer and never moves. An answer showing it touched that machine (its lane runs, its
  retained-checkout intent is kept or unknown, its harness came up on its quota, or it failed without `created: false`)
  keeps every later attempt of the walk there. A target that never ran it (no SSH session, no `lane`, an older
  interface) moves it to the next machine of the order. A terminal refusal (`terminal: true`, an `envelope` or any
  other refusal of the forwarding itself) stops it there, whatever `created` says. A typed refusal before anything was
  made (`created: false`) moves it, only while no attempt of its walk touched that machine; a panel seat's failed login
  first walks its vendor's other routes there, and moves once they all failed with nothing made. The next machine
  starts the walk from its first route, pins kept.
- **Bases:** with `--wt-branch`, every `--base` check runs there before anything is made (so each refusal carries
  `created: false`). `--base origin/<ref>` is fetched first, the branch's own `origin/<branch>` too (the clone's origin
  refs may lag the coordinator's; a failed fetch with an older `origin/<ref>` there warns and uses it; a ref origin no
  longer has refuses, even with a stale `origin/<ref>` left in the clone). A new branch that origin already has takes no
  other `--base` (two candidate bases); a new branch's `--base` must name a commit there. A branch that already exists
  there at another commit than `--base`'s is refused, never moved and never silently kept (drop `--base` to reuse it as
  it is); a local start still says `--base ignored`. When `--wt-branch` is the branch the primary checkout has, fresh
  main is skipped, so it stays at the commit `--base` named.
- **Unpushed bases travel by `git bundle` (#407):** when `--base` (not `origin/<ref>`) names a commit in the clone of
  `lane start`'s working directory (a placed writer's: its `--cwd` clone, [Placement](#placement)) that no `origin/*`
  ref there contains, the coordinator sends the commits origin lacks as a bundle in the start's envelope and the
  target gets `--base <commit id>`. The bundle comes only from the start's own repository: that clone's origin must
  be a network remote, and before the bundle leaves, `lane locate --start-cwd
  <--cwd>` on the target names the repository `--cwd` is in by its normalized origin (`host/owner/repo`, the clone
  locator's), with `--cwd` resolved as the start resolves it there (`~`, then the target's working directory, links
  followed) however it is spelled, never read as an origin, and without walking the sources root; another origin there, a `--cwd` that is no checkout there, or a target on an interface below 4 refuses the start, and
  only that path went out, no commit (run `lane start` from a checkout of the start's repository). The bundle is read
  from `git bundle create -`'s output, never a file, and never past its 5 MB bound. There the bundle must come from a
  clone of the same origin, arrive at interface 4, carry that one commit and need at least one commit the clone has;
  a `--wt-branch` already there at another commit, or a new one origin already has (two candidate bases), is refused
  before the bundle is unpacked. `git bundle verify` checks
  it, after one `git fetch origin` when the clone lacks a commit it needs (asked of the object store, never of git's
  wording; a failed fetch is named in the refusal); `git fetch <bundle>` (no submodule recursion) puts it in
  `refs/loomatic/bundles/<start nonce>`, and that ref goes as soon as the worktree is made, or when the start fails.
  Each refusal there comes before anything is made (`created: false`); a refused bundle leaves no ref. Nothing is
  pushed, no remote is added and no push or receive hook runs. Refused here, before the start is sent: a shallow clone,
  unpushed submodule or Git LFS changes, a commit no origin commit precedes, a bundle above 5 MB, an origin that is no
  network remote; push the base to origin or start the lane locally. A base origin already has (or one the working
  directory's clone does not know) goes as typed, as before. The coordinator needs Git 2.40 or later (`git check-attr
  --source`). A start killed by a signal (no stop handler runs in a forwarded start) can leave a short-lived
  `refs/loomatic/tmp/*` ref in the coordinator's clone or `refs/loomatic/bundles/<nonce>` in the clone there (a retry
  of the same start removes its own); they hold no work. Each start holds a lock of its ref (a flock-ed file per ref
  under `<state dir>/.admission/refs/`) from before it makes the ref to after it removes it, so `lane prune` run in
  that clone removes only the refs no running start holds, each at the commit it listed.
- **Records:** the assignment record stays there, the caller's cursor here. A forwarded wait judges there, writes
  `delivered` and `failure` there, and sends the cursor and quota markers back, written here once delivered; a lost
  connection replays the result (a duplicate, never a loss). Its `.meta/remote-pid` counts the lane as armed there.
- **Held waits:** a forwarded wait or watch lasts as long as its SSH session (it ends on EOF or about a minute after a
  dropped network) and never past its timeout plus 120 s; other forwarded commands end at `LANE_FORWARD_TIMEOUT_S`.
  Wakers stay on the coordinator's machine.
- **Failures** are named: exit 255 not reachable over SSH, 127 no `lane` on its PATH (sync it), zsh missing (umbrelOS:
  `sudo apt-get install -y zsh` after every update). An unreachable machine ends a wait with the re-arm command. A
  different `--interface` is refused, naming the machine to sync.
- `loomux-service … --machine <label>` runs the whole command there ([loomux-service](loomux.md#rex-service)).

### Results back and left-behind records

A lane on another machine works in its own worktree there; its commits come back only when the coordinator asks, and
nothing it made there is lost when it closes or reroutes (#407).

- **`lane fetch <lane> [--branch B] [--machine M] [--path P] [--repo PATH]`** brings the lane's branch into this
  machine's clone (the current directory's, or `--repo`) as `refs/heads/<branch>`, fast-forward only: from its pointer
  while the lane runs, from its left-behind record once it closed. Of the records of that lane name, only those of this
  clone's repository (its normalized origin; a record whose origin is unknown or none stays a candidate) are taken;
  several left are refused, each named, until `--branch`, `--machine` or `--path` (the worktree there) picks one. The
  pointer's or record's branch and path are checked here (a branch name this accepts, an absolute clean path) before
  anything is sent. The lane's machine checks first (a forwarded `fetch`, which changes nothing there): the worktree has
  no uncommitted or untracked changes (`--untracked-files=normal`, whatever its status configuration says), no other
  lane (for a closed lane's record, a running lane of the same name counts too), no running `loomux-job` and no
  `loomux-service` that is not stopped, gone or exited works in it (a service whose state cannot be told refuses), and
  the branch has not diverged from this machine's. Here a branch checked out in a worktree is refused, and the clone's
  normalized origin must be the repository's there (`--repo` names the clone when that repository has no network
  origin). When this clone has the commit already (a branch made from its `HEAD`), `git fetch . <commit>:refs/heads/<b>`
  creates or moves it with nothing over SSH. Otherwise the commits travel as a `git bundle` of the branch, made there
  and streamed back over the same SSH channel into a `0600` file of a private scratch directory, at most 256 MiB (over
  that it is refused and removed), excluding the commits this machine has (only those this machine sent: a commit list
  the other machine made up is dropped), then `git fetch <bundle> refs/heads/<b>:refs/heads/<b>`: no push, no added
  remote, no hook, no `update-ref`, no background maintenance. A branch that moved between the check and the bundle is
  refused (run it again). Uncommitted and ignored files never travel. A machine one version behind refuses the command
  (sync it).
- **Left-behind records.** `lane close` of a lane on another machine (and so `lane reroute`, which closes first, and
  `wait`/`send --close-on-done`, which close it there at `RESULT: done`) removes no worktree or branch there. When the
  lane had its own branch, this machine writes a record, under `<state dir>/.left-behind/`, before it drops the
  pointer: lane, machine, origin (and whether it is known), branch, path, commit. The path is always the pointer's; the
  target reports the commit and origin at the close, taken only when they are a full commit id and a normalized origin;
  otherwise, and for a stale pointer (the lane already gone there, or a forwarded wait or watch that finds it gone),
  the record keeps the pointer's origin and no commit. A pointer written before its machine reported its origin leaves
  a record whose origin is unknown. A record that cannot be written keeps the pointer (a wait says so: `lane close`
  writes it). A close that ends after a new start of the same branch and path there writes no record over that lane's
  pointer. A start forwarded there that failed and kept its worktree leaves a record too, with its intent's id and state
  (#679, retained-checkout intents below).
- **One holder per branch across machines.** A branch of a repository (its normalized origin) has one holder: a
  left-behind record, a lane running on another machine (its pointer, which keeps the origin its machine reported), a
  start there not confirmed (its pending pointer) or in flight, or a lane of this machine. A start of that branch here
  is refused while another machine holds it, and so is a start forwarded to another machine (the coordinator sends
  every holder of that branch in the start's envelope, `start.holders`, read after its own reservation; the target
  compares its own clone's origin and refuses with `created: false`). Of two starts of one branch to two machines at
  once, at least the later one sees the other's reservation and is refused. Each holder's repository is read from its
  own record (a placed start's pending pointer or flight keeps its origin; a start in flight here, its absolute
  checkout); a holder whose repository this machine cannot tell (an explicit `--machine` start pending or in flight
  there, an older pointer or record) refuses as if it were the same one. A
  start on the holder's own machine is the target's to judge (one writer per worktree); once it runs there, its
  pointer replaces the record of that branch and path. A repository without a network origin is never matched across
  machines. A target's start record is taken only for the branch it was asked for, an absolute clean path and a
  normalized origin; otherwise its pointer is not written and the pending one stays.
- **`lane prune`** lists the records (`--json`: `left_behind`) and never removes them.
- **`lane cleanup <lane> [--branch B] [--machine M] [--path P] [--repo PATH] [--archive-env | --discard-env]`**
  removes the worktree a closed lane left on another machine (its record, picked as `lane fetch` picks one; a lane
  still running there is refused: close it first), only when nothing would be lost. Its machine checks first (a
  forwarded `cleanup`, which changes nothing there): the path is no link and is the root of a linked worktree its
  repository lists (never the primary checkout, nor a locked one) with the record's branch checked out, in a clone of
  this clone's origin; no uncommitted change and no untracked file (`--untracked-files=normal`); no start of that
  branch or in it in flight, no lane recorded in it or below it whose pane is live, no running `loomux-job` or
  `loomux-service` that is not stopped, gone or exited in it (one whose state cannot be told refuses: a lane whose
  multiplexer cannot list its panes, answers without a pane list or whose record names none, a lane record that cannot
  be read or names no working directory, too); and its
  development `.env` files do not differ from the primary checkout's unless archived (#411: `--archive-env` archives
  them there first, as `wt-env archive` does, and staging or production files still refuse; `--discard-env` drops them
  with the worktree, and says so; only paths and key names are ever named). Here every commit of the branch must be on a
  branch or an `origin/*` ref of this clone (the current directory's, or `--repo`; `lane fetch` brings them), or on an
  `origin/*` ref there; the clone's normalized origin must be the repository's there. Then its machine checks it all
  again under its start admission lock (whether the path is a link or gone is judged under it too), with the branch at the commit judged here (a branch that moved meanwhile is
  refused: run it again), holds the worktree's `wt-env` lock, and removes it with `wt remove --foreground
  --no-delete-branch --no-hooks <path>`, then checks it is no longer listed and the branch is still at that commit.
  The branch is never deleted, nothing is pushed. The record goes only after the removal succeeded (kept, and said so,
  if it changed meanwhile); a removal that failed keeps it. An answer of the wrong path or branch, or with a field of
  the wrong type, is refused. A worktree removed by hand: its machine finds the clone of the repository's origin
  under its sources root, and the record goes once that clone still has the branch (checked out in no other worktree,
  one added with `--force` included; the gone worktree not locked with `git worktree lock`, as one on a volume not
  mounted is), no start of it in flight and no lane, `loomux-job` or `loomux-service` recorded in that path (checked
  as above), and its commits are here or on origin there, as above; otherwise (no network origin, no or several
  clones, the branch gone too) the record stays. A pending start of that lane refuses it (`lane status` resolves it).
  A lane that ran on this machine and was closed (its start record is in the archive here) left nothing: it says so and
  exits 0. A name with neither (a typo, a remote lane cleaned up already, a local one whose archive was pruned), a filter
  that matches none and a lane still running here exit 1, and so does a record of the lane, or a left-behind record, that
  cannot be read: the refusal names the file.
  Refused inside a worker lane. A machine without `lane cleanup` refuses it (sync it).
- **Retained-checkout intents (#651).** A start with `--wt-branch` writes, before it makes anything, an intent under
  `<state dir>/.checkouts/<lane>/<start id>.json` (lane, start id, machine, repository, branch; the worktree's path
  once made). The start id is one per `lane start` (its route walk's attempts share it), a forwarded start's nonce on
  the target. The start prints `checkout intent <id>: written before its worktree is made` and resolves it: a lane
  that runs (or whose record stays, its start not over) supersedes it and the file goes; a failure after the worktree
  was made marks it `retained` (the worktree is kept, and the start says so); a failure before any checkout drops an
  intent the same attempt wrote. A start cut short (killed, an unwritable update) leaves it `unknown`. The state only
  moves forward: a later attempt that touches nothing never downgrades a `retained` or `unknown` intent. A forwarded
  start's trailer carries it (`checkout_intent`). `lane cleanup <lane>` reconciles this machine's intents of the lane
  first: one whose checkout (its path, or its branch's worktree git finds) is the live lane's, or is provably not there
  (its path gone, or no worktree of its branch in its repository; a path that cannot be looked at, for a permission or
  I/O error, is no proof), is dropped; the others are reported, with the worktree found, and kept until `lane cleanup
  <lane> --drop-intent <id>` after you checked it (the worktree itself is never touched). With no
  left-behind record of the lane it stops there, exit 0.
- **A forwarded start's kept checkout (#679).** When a start on another machine fails with its intent `retained` or
  `unknown`, its trailer's `checkout_intent` also carries where the checkout is: its worktree, symlinks resolved (the
  intent's path, else the one its repository there lists for the branch; never the primary checkout), the branch's
  commit and the repository's origin. A worktree another lane there works in, or may (its state cannot be told), is no
  checkout this start left: the answer names no path but who holds it (`held_by`), and a lane with a pointer here in
  that worktree, on whatever branch, holds it too (its pointer is looked for under the lock that writes the record, so
  one written meanwhile counts: #695). This machine writes a left-behind record of it before it drops the pending
  pointer, and says so:
  the branch stays held on that machine, `lane prune` lists it with the intent's id and state, and `lane cleanup <lane>`
  here removes the worktree with a left-behind record's checks; the cleanup also drops, there, that lane's intent of
  that branch and path once the worktree is gone (no other intent). An intent an earlier attempt of the start's walk
  left counts, and a start that then runs there leaves no record. With no worktree found there, one held by a lane, or
  an answer from a machine older than #679 (no commit and origin in it), no record is written: the start says why and
  names the `lane cleanup <lane>` to run on that machine. When a later attempt is not confirmed, or the record cannot
  be written, the pending pointer stays and notes the intent, with no record meanwhile: `lane status` writes the record
  once no lane of that start is there, then drops the pointer; a lane that runs there leaves none. The line `lane status`
  or `lane close` prints then is of that start's own intent, as its resolution read it, never of a record an older start
  of the same lane and branch left there (#695).

### Cutover

A protocol change reaches every machine at once: (1) `lane remote pause "<reason>"` on every coordinator and target
machine (a `.remote-pause/pause.json` marker, no expiry, shown by `lane status` and `lane remote status`; new remote
starts from or to it are refused before any SSH or pane; an unreadable marker is a pause too); (2) drain or close remote
lanes (existing lanes and local starts are never refused); (3) sync every machine and check each succeeded; (4) `lane
remote resume` on each; (5) run the change's live check (one that must run paused uses its own `XDG_STATE_HOME`).

**Interface 3 (#407, the retry-safe start).** Until both machines run it: a start from an updated
coordinator to a machine still on interface 2 is refused there before anything is read ("box2 speaks forwarding
interface 2, this machine 4: sync the mux component on box2"), and its pending pointer goes; a start from a coordinator still on 2 to an
updated machine is refused the same way, naming the coordinator to sync. Neither half-starts: no session, worktree,
pane or record is made. Every other command (status, send, wait, watch, read, result, brief, put, close) keeps working
in both directions, so lanes already running across the cutover stay reachable; a pending pointer is resolved only by
an updated machine. Sync every machine (`forge-task finish` runs the post-merge sync on each saved one), then start.

**Interface 4 (#407, one holder per branch).** A start's target refuses a branch another machine holds (the holders
its coordinator sends, `start.holders`: left-behind records, pointers, pending starts and starts in flight) and reports
its repository's origin. A target on interface 3 would ignore the holders and admit a second writer, so a start that
carries any is sent at 4 and refused by a target on 3 before it is read ("box2 speaks forwarding interface 3, this
machine 4: sync the mux component on box2"); a start whose holders are none is sent at 3 (a target on 3 reports no
origin, so that lane's pointer, and its record once closed, hold the branch with the repository unknown: a start of
the branch on another machine is refused, never admitted). `lane fetch` needs the updated target; every other command
keeps working in both directions.

**Interface 5 (#650, a panel seat).** Only a start carrying a review panel seat is sent at 5; every other message
keeps its own interface, so machines on 4 and 5 keep starting and driving each other's lanes. A seat sent to a machine
on 4 is refused there before it is read ("box2 speaks forwarding interface 4, this machine 5: sync the mux component
on box2"; a placed seat moves on to the next machine; a seat's reroute asks first and is refused before its close,
#686), and a machine on 5 refuses a seat sent at 4 or below as forged. Check
each machine with `lane version --machine M` before relying on seats there.

**Interface 6 (#649, role classes as verbs).** Every start carrying a role (and so every seat) is sent at 6, its
class a verb (`coordinate`, `write`, `read`, `review`, `advise`); a start without a role stays at 3, and every other
command at its own floor, so status, read and stream keep working across the cutover. A role start to a machine
below 6 is refused with exit 69 ("box2 speaks forwarding interface 5, and a start with a role (class write) needs 6
on both machines (role classes as verbs, #649): sync the mux component on box2"; a placed start moves on, nothing
having run there), never sent again at an older interface with an older class; a machine on 6 reads the envelope of a role start
sent at 5 or below and refuses it before anything is done, as an interface gap that names the machine to sync (the
older caller's own interface error, exit 1, not 69). A start carrying a class without a role is refused as forged at
any interface, before anything is done. A role lane's reroute asks
first and is refused before its close by a machine below 6 (exit 69). [Migrating to class verbs](#migrating-to-class-verbs)
is the cutover.

**Interface 4 (#407, a base's bundle).** A start carrying no base bundle and no holders is still sent at interface 3,
so machines on 3 and 4 start lanes on each other as before. A start whose base travels in a bundle needs 4 on both machines: the
coordinator asks the target first (`lane locate`) and refuses before the bundle leaves when it speaks 3 ("box2 speaks
forwarding interface 3, and a start with a base bundle needs 4 on both machines: sync the mux component on box2");
a target on 3 refuses a start sent at 4 before reading it, and a target on 4 refuses a bundle sent at 3, so no
machine ever ignores a bundle and starts from another commit. A machine on `main` before `lane locate` existed is
named for the sync the same way.


### Placement

Lane placement across saved machines (#407) is configured per machine in the `[placement]` table of
`${XDG_CONFIG_HOME:-~/.config}/loomux/config.toml`, never in `routing.toml`, which travels between machines. Neutral
example:

```toml
[placement]
policy = "balanced"            # "off" when the table is absent

[placement.machines.local]     # reserved name: this machine
weight = 1
arch = "arm64"

[placement.machines.<label>]   # a label of `loomux hosts`
weight = 2
arch = "amd64"

[placement.brake]              # optional; these are the defaults
min_mem_available_pct = 15
max_load_per_core = 1.5
```

One parser (the root `internal/placement`) serves `lane` and the overlay's `mux-config` check. It refuses an unknown
key, policy or arch, a weight that is not a positive number, two labels that differ only in case, a spelling of `local`
other than `local`, and a balanced policy without `[placement.machines.local]`; `policy` is required once the table
exists. With the table on, a saved machine of `loomux hosts` labeled `local` in any case is refused too (it would be
this machine and that one at once; the listings are local, no SSH). Every start and reroute here (not a start forwarded in) reads the table first and refuses an invalid one before
anything is made or closed, naming the file and the key. `lane start --local` keeps a lane on this machine whatever
placement decides (use it when the work needs this machine's services, data or files); `--local` with `--machine` is a
usage error (exit 2); an explicit `--machine` always wins.

**Placing starts (#407: review, ops and writer lanes).** With `policy = "balanced"`, a start of a review-class,
read-class (ops) or write-class role with `--wt-branch` goes to the machine of the table with the lowest open lanes
per weight (counted here: this machine's lanes and starts in flight; a saved machine's pointers, pending pointers and
starts in flight; a tie goes to this machine, then to configuration order), so with weights 1:2 the first lane runs
here and five lanes split 2+3. Placement only chooses the machine: the route walk, model, harness and billing are the
start's, and this machine's `[billing]` is checked before anything is forwarded.

- **Stays here, with no SSH call:** policy off, `--local`, a coordinator role or none, no `--wt-branch`, `--resume`,
  an explicit `--workspace`, `lane remote pause` here, no network origin, a branch that exists here and no other
  machine holds (asked under the placement lock, after the holders: a branch `lane fetch` brought here still follows
  its left-behind record; a start here that made it meanwhile keeps it here), a review or ops lane's `--base` whose
  commit is on no `origin` branch known here, and a writer's such `--base` that cannot travel in a bundle (below). A `--base` on origin travels as its commit id; `origin/<ref>` as given (fetched there).
- **A writer's base origin lacks travels in a bundle:** placement makes it once, from the `--cwd` clone here (never
  the clone of `lane start`'s own working directory, for any placed start), right before the first saved machine is
  asked (none when this machine takes the start first or the start is refused under the lock), with every rule of
  [unpushed bases](#forwarding) (a shallow clone, submodule or Git LFS changes, no origin commit before it, above 5 MB, no
  network origin: the start stays here, no saved machine is asked, and `PLACEMENT:` says why, never a refusal, and
  lists no machine as skipped; the holder, `--arch`, cap and `--force` rules still apply: this machine skipped at its
  cap refuses it with no `PLACEMENT:` record); the chosen machine gets `--base
  <commit id>` and the bundle after its `lane locate --start-cwd` answer. A machine that cannot take the bundle (another
  origin at that clone, an interface below 4, no answer) created nothing: the next machine of the order is tried.
- **A placed writer** works in its worktree on that machine; its commits come back only with `lane fetch <lane>`
  (fast-forward only, [results back](#results-back-and-left-behind-records)); its close leaves a left-behind record
  that holds the branch there. `lane reroute` restarts it on its own machine's exact recorded target (no placement and
  no probe; a machine that now resolves to another target, or is paused there, is refused before the close, #651),
  in its kept worktree and branch, whose pointer replaces the close's record and keeps its `PLACEMENT:` record and
  origin. This machine's `[billing]` decides its routes as at its placed start: the route the restart takes first,
  refused here, is refused before the close, and each route forwarded is checked here first, whatever that machine's
  `[billing]` allows (any placed lane's reroute, review and ops too); a restart that machine refuses fails
  after the close and names the kept worktree and branch, and `lane fetch` still brings it here. A pointer whose
  `placement` is anything but a non-empty record (any type, `null` included) is refused, nothing done (fail closed).
- **A taken name** (a record, pointer or pending pointer here, or another start of it in flight; for a start staying
  here, a live agent of that name too) is refused before any probe, reservation or `PLACEMENT:` record; of two starts
  of one name at once, one goes on and the other is refused.
- **The branch's holder** (the one rule of [one holder per branch across machines](#results-back-and-left-behind-records):
  a left-behind record, a pointer or pending pointer, a lane here, or a start in flight, of the same origin or of one
  this machine cannot tell) decides the machine: a holder on a saved machine sends the start there (the start there
  then refuses a second holder), one here keeps it here. When that machine creates nothing, cannot be asked or cannot
  be compared with, the start is refused: one holder per branch, never a second one elsewhere. **Another start of that
  branch in flight** (placed, or staying here with placement on) refuses it outright, before any probe or record: its
  machine is not settled; a settled holder's refusal names its machine (`--machine`). Every move of a reservation
  checks the branch and the name again under the placement lock, and keeps the old reservation until the new one is
  made.
- **A placement error fails closed:** when the `.env` files of the primary checkout here cannot be listed (or there is
  none), no saved machine is compared with (`not compared` in the line), and the holder, `--arch`, cap and `--force`
  rules decide before the start stays here.
- **This machine first and healthy:** it starts here and no other machine is asked. Else each saved machine in turn is
  probed once (`lane locate --json --probe` over the forwarding channel, bounded by 20 s): its one clone of the origin
  (none or several: skipped), its architecture, cores, 1-minute load and memory, and the names of its clone's
  development `.env` files.
- **The brake** skips a machine in distress: macOS memory pressure at warning or above, Linux `MemAvailable` below
  `min_mem_available_pct` of `MemTotal`, or a 1-minute load above `max_load_per_core` per core. When every eligible
  machine is in distress, the weighted order decides and the line says so. This machine at its lane cap is skipped
  (`--force` lifts the cap of the first choice only, here or there: never a later machine's); when no other machine
  takes the start, that cap refuses it with no `PLACEMENT:` record. A saved machine's cap is its own (learned from its
  refusal, never probed).
- **`--arch amd64|arm64`** (`x86_64`, `aarch64` accepted) keeps only machines of that architecture (the table's `arch`,
  else the probe's; native, never emulated). None available, `--local` here on another architecture, or `--machine`
  that the table gives another architecture: refused, nothing started. A start forwarded with `--arch` is refused by
  a target of another architecture.
- **Missing secrets:** a machine whose clone lacks a development `.env` file the primary checkout here has (gitignored,
  untracked `.env`, `.env.*`, `*.env`; no template, staging or production file; compared by path, never by content) is
  skipped; the start stays here and its record says `held: missing-secrets`. `lane status` counts these per repository
  and role from the usage log. Placement never copies a `.env` file: provide them with `wt-env` (#411).
- **Created nothing there:** a forwarded attempt refused there before anything was made (`created: false`: login,
  pause, cap, architecture) or a transport that never ran it goes on with the next eligible machine of the order
  (this one in its turn; one in distress after the healthy ones), from that route on, so a later route there is never
  taken over an earlier one elsewhere; with none left it starts here (`reason` `fallback`). A timeout or a dropped connection keeps the pending
  pointer and never starts it twice.
- **`PLACEMENT:`** One line per decision, `PLACEMENT: <lane> on <machine> (<why>); skipped <machine> (<why>), ...`,
  printed before the start and kept as the `placement` object of the lane's record (here) or its pointer (there), and
  as a `place` row of the usage log (`events.jsonl`: `machine`, `here`, `reason` = `stays-here`, `balanced`,
  `all-in-distress`, `holder` or `fallback`, `skipped`, `origin`, `role`, `class`, `held`). Count the starts held for
  secrets with `jq -c 'select(.ev == "place" and .placement.held == "missing-secrets") | [.placement.origin,
  .placement.role]' ~/.local/state/lane/events.jsonl | sort | uniq -c`.

### SSH, clones and memory

- Forwarded commands and `loomux-service --machine` use their own SSH connection (`ControlMaster=no`); other short calls
  of `shared.SSHArgv` share a master (`ControlPersist=60`, sockets in `~/.local/state/loomux-ssh` or
  `/tmp/loomux-ssh-<uid>`); `ssh -O check|exit` inspects or ends one.
- Clones live in `$SOURCES_ROOT/<owner>/<repo>`, a GitLab subgroup's in `$SOURCES_ROOT/<group>/<subgroup>/.../<repo>`
  (#443; `~/Sources` unless the machine sets it), expanded on the target, never
  from the coordinator's value; `--wt-branch` makes the worktree there. Briefs and results live there under
  `~/.local/state/lane/<lane>/`. Default branches catch up by fresh main and `forge-task finish`
  ([saved machines](loomux.md#forge-task-and-the-saved-machines)).
- **The clone locator (#407):** `lane locate <origin> [--machine M] [--json [--probe]]` finds a repository's clone by its
  normalized origin (`host/owner/repo`, or `host/group/subgroup/.../repo`, lowercase: an https, ssh, git or scp-like
  URL, with or without user, port or `.git`, matches the same clone), never by a directory's name: the primary
  checkouts (not worktrees) under that machine's own `$SOURCES_ROOT` at the origin's depth (`*/*` for
  `host/owner/repo`, `*/*/*` for `host/group/subgroup/repo`, at most 22 levels; the walk never enters a checkout, a
  hidden directory or a symbolic link, and finds no clone of a subgroup's origin at another depth), over the
  forwarding channel (interface 3, like a start; a target without the
  command is named for the sync). `<origin>` is a URL, `host/owner/repo` or the path of a checkout here. Exit 0 with the
  one clone, 1 with none or several (all printed). Its Go API is `lane.LocateClone`, over the root `internal/clones`.
  `--json --probe` adds the machine's health and its one clone's development `.env` file names (names only), as
  placement asks.
- **`lane clone <origin> --machine M`** makes the clone a saved machine lacks, at `$SOURCES_ROOT/<owner>/<repo>` there
  (a GitLab subgroup's at `$SOURCES_ROOT/<group>/<subgroup>/.../<repo>`, #443, where the locator finds it; a hidden
  name, or a symbolic link, a file or another checkout on the way, is refused). The clone URL and the
  remotes come from this machine's clone of the origin (else give the URL; a URL given with credentials or a scheme
  Git does not read as written, such as `HTTPS://`, is refused, never replaced by that clone's); only forge remotes
  travel, network URLs on the origin's host, never a local path, a file URL or another host such as one of the user's
  machines. It never
  overwrites or moves an existing directory, even an empty one; an existing clone of the origin there is reported
  (`created: false`), not cloned again. It verifies the clone's origin, then runs `git lfs pull` when a tracked
  `.gitattributes` uses the LFS filter and `git submodule update --init --recursive` when `.gitmodules` exists; Git
  never prompts (`GIT_TERMINAL_PROMPT=0`, SSH in batch mode). A failed clone leaves nothing; a later failure (a remote,
  LFS, submodules) keeps the clone and says so (exit 1). Nothing untracked or ignored travels. `--timeout-min`
  (default 30) bounds it; an interrupted or timed-out clone stops its Git processes and removes the directory it made (or
  names it when it cannot); interrupted before the clone is claimed as kept, nothing is kept, and a stop that comes
  first makes nothing. Only a root or a coordinator lane runs it; `lane start` never clones.
- **`wt-env push|status --machine M` (#411):** a repository's development `.env` files sent to, or compared with, the
  clone the locator finds there, through `lane env-files` (interface 4 on both machines; a target without the command is
  named for the sync): [Development .env files](#development-env-files).
- A remote lane has only its machine's logins, keys and identity; secrets never travel in a brief or a pane. One writer
  per worktree and external system holds across machines; a remote lane never delegates, except a coordinator lane
  within `LANE_MAX_DEPTH`.
- Engram memory is one per repository across machines ([Engram](pi-engram-memory.md#across-machines)): lanes read it,
  the coordinator saves findings.

### Borrowed network egress

A remote lane uses its own machine's network access. The herdr component's `via-egress` supports an optional,
machine-local egress forward; its setup belongs to the user and is not documented here. Use it only for networks that
machine is authorized to reach. Its settings are `VIA_EGRESS_PORT` and `VIA_EGRESS_SERVICE`.

**Limits.** Validated with a macOS coordinator and Linux lanes (Manjaro). A machine that sleeps or drops off ends a wait
(re-arm once it is back); a laptop lane needs its suspend targets masked. A Herdr machine's non-default saved session is
not carried.

## 10. Heavy commands and background work

Many lanes push a machine past its cores: `pnpm install` per worktree, parallel `tsc` runs, Spotlight indexing new
worktrees. `lane-heavy` (mux component, one set of slots for Rex and Herdr) limits heavy commands:

```sh
lane-heavy pnpm install
lane-heavy --wait-min 10 pnpm -F api exec tsc --noEmit
lane-heavy status          # busy slots, waiters, lanes, projects, load, CPU, lane budget
lane-heavy doctor [PATH]   # read-only Spotlight check of PATH's volume
```

- **Slots** are machine-wide `flock`s in `/tmp/lane-heavy-<uid>` (not `TMPDIR`, which sandboxes rewrite; only
  `LANE_HEAVY_DIR` moves them, the same for every session; a symlink or another user's directory is refused), freed by
  the kernel when a holder dies. The command runs under `nice -n 10` with `LANE_HEAVY_SLOT` (a nested `lane-heavy`
  reuses it) and `LANE_HEAVY_THREADS = max(1, cores // LANE_HEAVY_MAX)`, an opt-in hint (`pytest -n
  "${LANE_HEAVY_THREADS:-auto}"`); its output and exit code are its own.
- **Waiting:** up to `--wait-min` minutes (default 30; 0 tries once), then it names the holders and exits 75. Waiters
  are not queued; they show in `status` and beside their pane ("heavy: queued"), a holder its slot ("heavy: slot N/M").
- **`status`** only observes: slots (PID, pane, lane, project, command, time), waiters, load, CPU and the lane budget
  with the live count. Load and CPU inform the coordinator; [admission](#admission-the-lane-cap) reads neither.
- **Rules:** installs, typechecks, lint, codegen and builds run under `lane-heavy`, and lanes prefer focused checks. The
  coordinator reads `lane-heavy status` before opening lanes and opens fewer when the machine is saturated.

**Spotlight.** Worktrees sit beside the repository, on its volume, and Spotlight indexes each. `lane-heavy doctor` warns
and never changes it (system settings are the user's): on a dedicated volume `sudo mdutil -i off /Volumes/<disk>` then
`sudo mdutil -X /Volumes/<disk>` (`-i on` undoes it); on the system volume, exclude the source folder in System Settings
> Spotlight > Search Privacy instead.

### Background jobs: foreground, loomux-job, loomux-service

Three tiers, in every harness and lane: (1) **foreground** for short commands (under about 30 s; Ctrl+B or Codex's
auto-yield rescues a slow one); (2) **`loomux-job`** for long one-shot jobs (builds, full suites, benchmarks, CI watches,
downloads): `loomux-job run <name> -- <command>` returns at once, waited on per harness like a lane ([loomux-job](loomux.md#loomux-job)),
taking no lane budget; (3) **`loomux-service`** for servers and watchers ([loomux-service](loomux.md#rex-service),
[on Herdr](herdr.md#persistent-services)), Docker for databases. Native background tasks host only these waits: inside Rex or
Herdr Claude Code's `bg-guard` hook denies any other background launch, and a harness run non-interactively in the
foreground or background alike ([background launches](loomux.md#background-launches)). **Never background a command with `&`.**

## 11. Settings and state

### Lane settings

A lane setting is `LANE_<X>`, one name on both backends, read by the lane tools themselves whichever launcher runs
(`lane`, `loomux-job` on either backend). There are ten:

| Setting | Default | What it bounds |
|---|---|---|
| `LANE_MAX_DEPTH` | 1 | how deep coordinator lanes nest ([depth](#coordinator-lanes)) |
| `LANE_CALL_S` (then `LOOMUX_CALL_S`) | 60 s | one multiplexer call; the first name set wins |
| `LANE_IDLE_GRACE_S` | 300 s | an idle lane without its result line before a wait reports it quiet |
| `LANE_FILE_BACKSTOP_S` | 60 s | a wait's re-read of the result file and the lane's state without an event |
| `LANE_JOB_NOTICE_S` | 1200 s | an idle lane on its own background job before the job notice |
| `LANE_GUARD_SETTLE_S` | 3 s (at most 5) | laneguard's re-check before a notice |
| `LANE_ASYNC_OK` | unset | `1` skips the `... &` refusal for a harness that ignores SIGINT and SIGQUIT itself |
| `LANE_PRUNE_DAYS` | 14 | the retention of closed lanes' archived directories (`lane prune`, `close`) |
| `LANE_QUOTA_HOURS` | 5 | `lane quota mark`'s hold without `--hours`, `--until` or `--until-cleared` (a message's marker never takes it) |
| `LANE_FORWARD_TIMEOUT_S` | 300 s | a forwarded command other than a wait |

`lane-heavy` reads its own three: `LANE_HEAVY_DIR` (the slot directory), `LANE_HEAVY_MAX` (slots, default `max(2,
round(cores / 4))`) and `LANE_HEAVY_LANE_BUDGET` (the lane budget, a whole number >= 1, default `int(cores / 1.5)`);
empty means the default. `LANE_HEAVY_SLOT` and `LANE_HEAVY_THREADS` are what it sets for its child, not settings.
`LANE_REX` locates the `rex` CLI (default `LOOMUX_SERVICE_REX`, then PATH, then Rex.app). Every other bound is a module
constant. `lane help state` names the same settings.

### State

`${XDG_STATE_HOME:-~/.local/state}/lane/` on each machine holds the [lane directories](#lane-directories-and-prune),
`.archive/`, bare panes' records (`.pane/`), claims, the admission lock, quota markers, the remote pause and the usage
log. The assignment record holds `delivered` (the last result a wait, watch or `lane result` gave a caller),
`announced` (the last one laneguard told the user, still returned by the next wait) and `failure` (what `reroute`
reads). Each caller's cursor (`.meta/cursor-<caller>`, kept on the caller's machine for a remote lane) holds what it was
given of the current send, so each caller gets each outcome once; the shared `default` caller keeps none and replays. A
wait writes these only once the caller has the outcome (printed, or taken by `codex queue`); a result given to another
caller comes again marked "already delivered before". There is no acknowledgement step. `status` derives `result
unread` and `not told yet:` from them.

### Reading the usage log

`events.jsonl` in each machine's lane state directory (rotated once to `events.jsonl.1`) has one JSON line per start,
send, armed wait or watch, delivered outcome and close of a lane there (time, target, send ID, caller, outcome, result
digest, checkpoint kind, delivery latency, `forced`; a start's `role`, none without `--role`, and `generation`, the
lane's start identity, #643; its `role_class`, #649, absent from the rows written before), never a body, brief or
prompt: evidence, not authority. Run this on the lane's machine
(`ssh <machine>` for a `--machine` lane); times are UTC.

```sh
usage_log() ( # this machine's usage log, its rotation first
  dir="${XDG_STATE_HOME:-$HOME/.local/state}/lane"
  cat "$dir/events.jsonl.1" "$dir/events.jsonl" 2>/dev/null || true # no rotation yet: no error
)
# A lane's timeline: its rows since its last start (every lane of that name: drop the line with rindex).
lane_timeline() {
  usage_log | jq -nRr --arg lane "$1" '
    [inputs | fromjson? | objects | select(.target == $lane)]
    | .[(map(.ev) | rindex("start")) // 0:]
    | .[] | [(.ts, .ev | tostring), (del(.v, .ts, .machine, .ev, .target) | to_entries
      | map("\(.key)=\(.value)") | join(" "))]
    | @tsv'
}
# A day's starts (YYYY-MM-DD, today by default): time, lane, harness, backend, caller and `forced` (over the cap).
lane_starts() {
  usage_log | jq -nRr --arg day "${1:-$(date -u +%F)}" '
    inputs | fromjson? | objects | select(.ev == "start" and (.ts | strings // "" | startswith($day)))
    | [(.ts, .target, .kind, .backend, .caller | . // "" | tostring), if .forced then "forced" else "" end] | @tsv'
}
# Starts per role: cohort, role, count, the cohort's total. Then what the log cannot say, and the time it covers.
lane_tally() {
  usage_log | jq -nRr '
    def tally($cohort; role): map(role | tostring) | length as $all | group_by(.)[] | [$cohort, .[0], length, $all];
    def decision: .ev == "place" and (.placement | type) == "object";
    def again: any(.placement.skipped[]?; .why | strings | startswith("created nothing"));
    [inputs] as $lines | [$lines[] | fromjson? | objects] as $rows
    | [$rows[] | select(decision)] as $placed
    | [$rows[] | select(.ev == "start")] as $started
    | (reduce ($rows[] | select(decision or .ev == "start")) as $row ({open: {}, lost: 0};
        ($row.target | tostring) as $lane
        | if $row.ev == "place" and .open[$lane] then .lost += 1 else . end
        | .open[$lane] = ($row.ev == "place" and $row.placement.here? == true))
      | .lost + ([.open[] | select(.)] | length)) as $lost
    | ($placed | map(select(again | not)) | tally("placement"; .placement.role // "(no role)")),
      ($started | tally("execution"; if .generation then .role // "(no role)" else "(not recorded)" end)),
      ["missing", "placed here, no start row after it", $lost],
      ["missing", "unreadable lines", ($lines | length) - ($rows | length)],
      ["covers", ([$rows[].ts | strings] | min // "nothing", max // "")]
    | @tsv'
}
```

`lane_timeline <lane>` prints time, event (`start`, `send`, `arm`, `outcome`, `deliver`, `announce`, `close`) and the
other fields as `key=value`; `lane_starts 2026-12-17` a day's starts, `lane_starts | wc -l` today's count.

`lane_tally` counts the starts per role in two cohorts, each with its own total:

- **`placement`**: the decisions of [placement](#placement), logged on the machine that made them, wherever the
  lane went. A start whose first machine created nothing is decided again (another `place` row) and counted once.
- **`execution`**: the lanes started on this machine, whoever asked, logged once the pane is open and before the harness
  starts; a `reroute` is another start. `(not recorded)` are rows from before `role` and `generation` were logged.

A placed start is in both, so never add them up or divide one by the other: over several machines, run it on each and sum
the placements with the placements, the executions with the executions. A start with no `[placement]` table, or
forwarded with `--machine`, has no `place` row. `missing` counts a lane placed here with no `start` row after it (its
start was refused or failed before its pane, or the row was lost) and the lines that are no JSON object; `covers` is the
first and last time in the log and its one rotation: older rows are gone, so compare machines only over a time all of them
cover. The counts say how often a role is chosen, not whether that was right or cheaper: no efficiency claim without the
lanes' outcomes, retries and review results.

## 12. Backends

`lane` is one engine (`tools/loomux/internal/lane`) on both multiplexers, through its `LaneBackend`: the same commands,
records, waits and usage log. A lane's start record names its backend and every command on it goes there, whichever
launcher runs (`lane read` on Herdr reads a Rex lane); a new lane uses the launcher's backend. Messages name it ("Rex
lane <lane>"). What differs is a declared capability ([loomux.md](loomux.md#capability-differences)).

### lane on Rex

A Rex session is the workspace, a window the tab, a block the pane. The lane's window gets its environment from `rex
window new --env` (an [advisor's](#advisors) block from `rex split --env`) and runs the lane runner (`loomux --as=lane-runner`), which waits for the start record, runs the harness in the
foreground and then execs the login shell, so the block stays. Harnesses report their state (OSC 7501; Claude `blocked`
with the dialog's kind and text, Pi `error` with the provider's message), followed on `rex events`; only root records
decide, and without a report the screen and processes do (`gone`, `blocked` on a known startup dialog, else `unknown`).
A prompt is pasted as one input; agy's sign-in is reported as blocked kind `auth` (exit 3, `login_required`). Rex has no notification call: notices are OSC 9 on the
caller's Rex terminal plus a stderr line, and Program Activity shows each lane's state. Rex runs no hook on a block's
state, so there is no lane guard: the armed waits are the only safety net (an [advisor's](#advisors) decision or message reaches
a coordinator only through its armed watch, else at its next wait or watch; status only counts it). Where that net opens, `lane` says so
([lanes nobody waits on, on Rex](#lanes-nobody-waits-on-on-rex)). On a Rex host (`--machine`, an `ssh://`
endpoint) the host's `lane` opens the window in its session named like yours. Every rex call uses `--autostart=false`.

#### Lanes nobody waits on, on Rex

Decided 2026-12-24 (#479): a declared gap, no Rex-side notifier. The armed `lane wait` or `watch` is the net: Rex runs no
server hook on a block's state (capability `pane-state-hook`, [loomux.md](loomux.md#capability-differences)), and an
emulating supervisor was retired. A Rex-side notifier is reopened only if Rex ships a server hook on a block's state.
Until then `lane` prints the gap where it opens, keyed on the caller's machine backend lacking `pane-state-hook` (on
Herdr [laneguard](#lane-on-herdr) is the net and nothing is printed): one line, `Rex runs no hook on a lane's state ...`,
naming `lane watch --mine`, at most once per command (a Claude Code with [its hook](#the-claude-code-hook) is told instead that
the hook brings the event and to arm no wait):

- after a `lane start` (not an owner-facing one) and after a `reroute` (once, after its brief's send when it resends one);
- after a `send --no-wait` that no wait or watch of the caller's covers;
- when a wait ends with its lane still working: a timeout, a checkpoint, a job notice, a server or machine that did not
  answer, a send made while it delivered the outcome before;
- when a watch ends with a `Re-arm: lane watch ...` line (its lanes still to watch: working, or blocked, failed or quiet
  ones to act on and watch again; the line goes just before that `Re-arm:` line, which stays last), or times out, or a
  machine it forwarded to did not answer.

A `--mine` watch of the caller's that follows the lane (and is not settling) silences it for a start, a send and an
ended wait. For a lane on another machine only the caller's machine prints it: a forwarded wait or watch reports
`left_working` in its trailer. It is a notice: no command exits 69 for it.

### lane on Herdr

Waits subscribe to Herdr's event socket (`internal/provider/herdr_events.go`: agent state changes, pane exits, closes and moves, followed
through the agent name), else poll and log it. A harness restarted in a lane's pane gets the lane's name back on the
next `send`, `wait` or `watch`. The [autoname plugin](herdr.md#naming-every-root-session) names every agent pane.

**Lanes nobody waits on.** The herdr component's `laneguard` plugin passes pane events to the lane guard
(`internal/lane/guard.go`), a safety net that notifies and never wakes a coordinator:

- a lane with no armed wait that turns `blocked` (with the command to read it and to re-arm), or settles with a fresh
  `RESULT:` line no wait delivered ("a result nobody is waiting for", once; recorded `announced`);
- an [advisor lane](#advisors) that settles with checkpoints its coordinator was not told (the count `lane status`
  marks `[ADVICE NOT TOLD]`) and no wait or watch of that coordinator on it, another caller's or a settling one not
  counting (#532): one notice naming the coordinator's pane, the lane, the untold count by kind and `lane watch --mine`,
  once per untold set (claimed by `<lane>/.meta/advice-notice-<coordinator>-<log>`, the log's checkpoint count); a
  checkpoint added untold, after a delivery too, makes a new set. Not for a coordinator on another machine, which keeps
  the told cursor, nor an owner-facing lane;
- a coordinator pane idle, after `LANE_GUARD_SETTLE_S`, with lanes no wait covers: once per idle spell, naming them and
  `lane watch <lanes…>` (a remote lane is "state not known here");
- a coordinator pane that exits with open lanes, which the next coordinator's `lane status` lists as orphans;
- a service pane that closes: `loomux-service closed` with `LOOMUX_BACKEND=herdr` notifies with the restart command unless it
  was stopped ([persistent services](herdr.md#persistent-services)).
