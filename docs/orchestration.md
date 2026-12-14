# Root-only orchestration: Worktrunk + Rex or Herdr + native CLIs

This repository configures **root-only** delegation for Pi, Claude Code, Codex and Antigravity (`agy`). Execute
coherent work directly; every delegated lane, including same-harness work, is a
separate root CLI session through the terminal multiplexer, Rex or Herdr (peers: the session
decides, else the machine's [backend choice](mux.md#backend-choice)), with the same `lane` commands ([mux](mux.md)). No native subagents, agent teams, custom
scheduler or API bridge. A root session is a scoped assignment, not permission
to start an independent user backlog.

This runbook holds the rules; four topic documents hold the mechanics behind them:

| Document | What it covers |
| --- | --- |
| This file | Owners, the skill, the [coordination rules](#coordination-procedure-and-limits) and the [merge train](#gating-pull-requests-and-the-merge-train), [test authoring](#independent-test-authoring), [steering](#steering-a-busy-harness), [background jobs](#background-jobs-foreground-mux-job-mux-service), [heavy commands](#heavy-commands-and-machine-load), [Worktrunk](#worktrunk), [naming](#naming-every-root-session), [sub-coordinators](#sub-coordinators-coordinator-lanes), [promoting a lane](#promoting-a-lane-to-coordinator) and [lane ownership](#lane-ownership), the [saved machine list](#the-saved-machine-list-rex-hosts-and-herdr-machines) |
| [orchestration-coordination.md](orchestration-coordination.md) | `lane start`/`send`/`wait`/`watch`/`close`/`status` in full: startup steps and workspace trust, result files, checkpoints, the event bus, many lanes, the lane engine, delivery records and acknowledgements, laneguard |
| [orchestration-authority.md](orchestration-authority.md) | The lane authority guard: capabilities, records and their binding, the text guard and its parser, the exec-time guard, accepted gaps |
| [orchestration-machines.md](orchestration-machines.md) | Lanes on other machines: setup, how remote lanes work, the remote call budget, mixed versions, lane directories, clones and memory |
| [orchestration-routing.md](orchestration-routing.md) | Routing by role, cross-vendor review, quota and failure rules |

The coordinator's step-by-step procedure is the `orchestration` skill (`mux/skills/orchestration/SKILL.md`); `lane
--help` and `lane help <topic>` give each command's syntax. Each fact has one home: the skill points here, this
runbook points at the topic documents.

## Three distinct owners

- **Worktrunk** creates/selects task branches/worktrees and performs scoped
  cleanup, the same way in every harness (see [Worktrunk](#worktrunk)). No raw
  git branch/switch/worktree. Concurrent writers need separate worktrees; shared
  refs/services still need coordination.
- **The multiplexer** (Rex or Herdr) coordinates terminal layout, CLI sessions,
  readiness and restore.
  It does not select model/provider/account, forward typed question RPCs, grant
  permissions or certify results. Preserve focus and unrelated sessions.
  `lane` runs the same lanes on either: in Herdr tabs or Rex windows, and a
  lane's start record names its backend, so every command on it goes there
  ([lane on Rex](mux.md#lane-on-rex)).
- **Native CLI root** owns authentication, tools, instructions, memory, compaction
  and interactive permissions. It does not inherit the coordinator's conversation
  or typed subagent profile. The coordinator owns authority, questions, verification
  and integration. Delegated roots never recursively delegate.

## The skill and the root-only settings

The canonical skill source is `mux/skills/orchestration/SKILL.md`. The `orchestration` bootstrap component (default)
installs identical real files at `~/.agents/skills/orchestration/SKILL.md` (Pi and Codex),
`~/.claude/skills/orchestration/SKILL.md` (Claude Code) and, copied by the `antigravity` component itself,
`~/.gemini/config/skills/orchestration/SKILL.md`; no duplicate per harness directory, and each global contract names
the skill. A partial sync of pi/claude/codex needs `orchestration` added explicitly. Bootstrap never launches a
delegated root or incurs inference; tab and pane naming is the herdr component's ([naming](#naming-every-root-session)).

```sh
python3 scripts/bootstrap.py install --yes --packages orchestration --skip-dependency-install
python3 scripts/test_orchestration.py
```

Source tests verify the materialization and the root-only settings; installed Pi discovery is checked offline by
`check_pi_runtime.mjs`; interactive skill invocation in Claude Code remains a user check. Existing sessions must reload
or restart to adopt a new configuration (bootstrap never interrupts them; `/reload` Pi roots after owned children
stopped). Root-only per harness (user configuration is not an admin boundary: higher-priority settings and CLI flags
can alter it):

- **Claude Code:** `Agent` in `permissions.deny` (local deny/allow rules kept); native Task aliases and agent teams are
  forbidden by policy.
- **Codex:** `multi_agent=false` and `multi_agent_v2=false`; managed rendering keeps them off even if a stale
  `config.local.toml` says true (the local file is preserved); unmanaged configs stay user-owned.
- **Antigravity:** native subagents cannot be switched off, so its managed `loomatic-root-only` PreToolUse hook denies
  its subagent tools (`invoke_subagent`, `define_subagent`, `manage_subagents`, `send_message`) and the native
  swarm's (`swarm`, `post_message`, `read_board`, `swarm_wait`); the contract excludes `/swarm` too
  ([Antigravity](antigravity.md#root-only)).
- **Pi:** no subagent package.

## Coordination procedure and limits

The mechanics behind each rule are in [orchestration-coordination.md](orchestration-coordination.md); routing by role
and the cross-vendor review, quota and failure rules in [orchestration-routing.md](orchestration-routing.md). The rules:

- Read the installed skill and the multiplexer's own (`rex` skill, `herdr --skill`) before control, and require
  `REX_BLOCK` or `HERDR_ENV=1`. Discover actual returned IDs and current CLI help. `lane` works the same on both
  backends; [lane on Rex](mux.md#lane-on-rex) lists what differs on Rex.
- Each lane gets its own task-owned tab (a window on Rex) in the coordinator's workspace, named after its branch slug,
  with explicit workspace, cwd and no focus; never type into a user's live session. `lane start` does the placement
  and the start in one command and starts the root in full access, directly in its task worktree, so it never stops
  for a person ([start](orchestration-coordination.md#start-close-status-and-read)). Scope still comes from the
  assignment: no paid smoke prompts, login automation, fallback route beyond a role's declared one
  ([routing](orchestration-routing.md)) or trust automation beyond the workspace trust rule.
- Lanes cannot collide or act outside their role: unique names, no orchestration from a lane
  ([promoting](#promoting-a-lane-to-coordinator)), a load and lane-budget check before each start, every multiplexer
  and remote call bounded.
- Assignments carry outcome, cwd/worktree/branch, allowed files and systems, ownership, carried authority, native
  skills, checks and the result file, including the forge line: what the lane may do on the forge (for a writer
  usually "commit locally only"; [`lane brief`](orchestration-coordination.md#many-lanes-local-or-remote)).
- Every input to a lane (prompt, dialog answer, relayed reply, stalled submission) is followed by one bounded wait on
  its lifecycle state, kept running across turns: no turn ends with a working lane and no armed wait. Complete reads,
  not duplicate writers or a second watch or poll loop on the same thing. **Never background a lane command with
  `&`**: such a wait wakes nobody, and `send` and `wait` refuse it.
- Every result goes to a task-owned file whose last line is `RESULT: done` or `RESULT: BLOCKED <reason>`; a wait
  with `--until-file` ends at that line, at `blocked` or at its timeout, never at idle. A lane hands a mid-task
  decision over with `lane checkpoint "<text>"`, which wakes the armed wait (exit 4) while the lane keeps
  working. A checkpoint has a kind (`--kind`): `summary` (the default) is news a watch may batch,
  `question` (the lane needs an answer) and `alert` (something broke or is at risk) wake it at once.
- A `lane watch` batches: summary checkpoints are held up to N s from the first and reported together in one
  wake (`Summary (N events):`), bounded by `--timeout-min`. N defaults to 30 s on a watch of two or more lanes
  and 1 s on one; `--coalesce-s N` or `LANE_WATCH_COALESCE_S` overrides it (`--coalesce-s` wins, 0 disables).
  A question or alert, a result, a blocked, failed, gone, settled or quiet lane and a job notice end the hold
  at once (within the 1 s wake), with everything held. The lane's ledger records the window (`coalesce_s` on
  `armed`) and, on each `checkpoint`, its `kinds`, the earliest lane-side time (`checkpoint_t`) and `held_s`
  when a hold delayed it. `lane wait` (Pi's `lane_wait` too) never batches.
- A lane nobody waits on is a safety-net case, not a plan: on Herdr the laneguard plugin notifies a blocked lane
  with no armed wait, a result nobody was told about and a coordinator that stopped with such lanes
  ([lanes nobody waits on](orchestration-coordination.md#lanes-nobody-waits-on)); Rex has no such hook
  ([mux](mux.md#lane-guard-on-rex)), so the armed waits are the only safety there.

### Gating pull requests and the merge train

Each part of the gate runs once, where it can:

- A lane runs the focused tests of the area it changed (the brief names them;
  `uv run pytest scripts/test_<area>.py`), never the full suite (`check_all.py`
  without `--runtime-only`, or `pytest` over every file): CI runs it.
- CI (`.github/workflows/ci.yml`) has three tiers. `pr-gate` (Ubuntu, the
  required check) is the gate on each ready pull request's head commit: ruff
  and `check_all.py --impacted origin/<base>`, the test files the changed paths
  select through `scripts/impacted_tests.toml` plus an always-on fast core
  (contract render and budgets, skill sizes and frontmatter, manifest, the
  script-check shim). It fails closed: a path the map does not cover, or an
  infrastructure path (`pyproject.toml`, `uv.lock`, `.github/`,
  `scripts/conftest.py`, `scripts/check_all.py`, `scripts/gate_python.py`,
  `config/`, the map itself), runs the full suite; it prints what it selected
  and why. `main-gate` runs the full suite on Ubuntu on every push to main;
  `full-gate` runs it on macOS and Ubuntu nightly and on demand
  (`workflow_dispatch`). A test the selection missed fails on main: add its
  path to the map.
- The coordinator runs only the local part on each pull request, on its
  branch: `python3 scripts/check_all.py --changed --runtime-only` (under
  `lane-heavy`; from Rex the Herdr check uses the running Herdr server, or the
  CLI help only when none runs, and says which). It runs the runtime checks
  the diff since origin/main needs and no pytest suite (CI is its gate); it
  ends with `[check_all] RUNTIME-ONLY passed (...)` or `[check_all]
  RUNTIME-ONLY FAILED at <check>`, after any `[check_all] FLAKY` line. It
  refuses `--jobs`, `--machine-jobs`, `--machine` and pytest arguments.
- The full gate, with the whole suite and the saved machines' suites, runs on
  the default branch after each batch of merges; the machine report
  (`python3 scripts/check_machines.py`, warnings only) is a separate ops tool,
  run after the post-merge installs.

The merge train:

1. Per pull request: CI's `pr-gate` green on its head commit (pending, skipped
   or failed is not passing) and `--changed --runtime-only` passed on its
   branch.
2. Merge a batch of pull requests gated that way.
3. On the default branch after each batch (or nightly), before the next batch:
   the full gate, `python3 scripts/check_all.py --changed --machine <label>`.
   It catches what a per-PR run cannot, such as two pull requests that break
   only together. A failure there stops the train until it is fixed.

CI (generic GitHub-hosted runners, no saved machines) runs the whole suite,
`uv run --locked python3 scripts/check_all.py` (pytest-xdist, one worker per
CPU).

## Independent test authoring

The tests of a behavioral code change are written by a `test-author` lane of another model vendor, never by
the implementer ([principle 13](principles.md#13-independent-test-authoring)). This holds for a coordinator's
own small direct fix too: it is the one deliberate exception to "execute coherent work directly".

- **Routing.** Test first, before the implementer lane exists: `lane start tests-<slug> --role test-author
  --implementer-role writer` takes the implementer's vendor from the routing table's `[roles.writer]`; post-impl,
  once the implementer lane exists, `--implementer <slug>`; `--implementer-vendor <vendor>` for a direct fix. It
  picks the first candidate of another vendor and prints the pair `VENDORS:`
  ([test-author routing](orchestration-routing.md#test-author-routing-relative-to-the-implementers-vendor)).
  A same-vendor test author needs the owner's approval (`--same-vendor-approved`), recorded in the PR. The
  implementer started later on that `--wt-branch` is refused when its route (a fallback included) is of the
  recorded test author's vendor, unless `--same-vendor-approved` there too.
- **One worktree, one writer at a time.** The test author and the implementer share the task worktree in turn,
  each started with `lane start --cwd <repo> --wt-branch <branch>`: with `--wt-branch`, a lane still open in
  that worktree refuses the start (a bare `--cwd` only warns, by design for read-only lanes). The default order
  is test author first: failing tests from the spec, committed, lane closed; then the implementer.
- **Black-box brief.** The test author gets the issue, its acceptance criteria, the public interfaces (CLI
  `--help`, signatures, documented config) and the test conventions; never the implementer's diff, transcript
  or result file. Its `--writes` names test files only.
- **Net-new interfaces.** When no interface exists to test yet, declare `post-impl`: the implementer first,
  then the test author, which may read the code and must kill-check with a targeted mutation (revert a hunk,
  flip a condition; never committed). Alternatively test-first, with the coordinator running that mutation
  check at the end.
- **Kill-check.** Each new or changed test fails on the base (or the mutation) by assertion and passes on the
  head; an import or collection error (pytest exit 2 or 4, not 1) does not count. The test author records the
  commands and outcomes in its result; the PR's `Kill-check:` line carries them.
- **The implementer** writes no tests: only declared mechanical re-pins (digests, verbatim markers) or edits a
  spec change forces, in test-only commits. It never weakens, skips or deletes a test; a disagreement goes to the
  coordinator, who decides.
- **A test bug found mid-way:** the implementer commits its work and closes; the test author (a new lane on the
  same route) fixes the test and closes; the implementer resumes (`lane start --resume`, or a new lane).
- **Acceptance.** Lanes share one git identity, so who wrote a commit is the coordinator's check: the
  implementer's commits touch no test paths beyond their declared re-pins, the test author's only test paths,
  and the kill-check reruns once. Then the PR's `## Test authoring` record (forge-pr-workflow): a mode, author,
  vendor pair and kill-check, or a declared exemption (docs-only, test-only, config-or-pin, pure-refactor,
  emergency with a follow-up issue, lone-root with an independent review before ready). A lone root is a root
  session that cannot start a lane (no `REX_BLOCK`, no `HERDR_ENV=1`), never a coordinator that could delegate.
- **Enforcement.** A repository whose `.agents/forge.toml` has `[tests]` (`forge-task finish --help`) gets the
  record and what git can prove checked at `ready` and before `finish` merges: the record's shape, an
  exemption against the changed files, and no commit mixing test paths and other files. GitLab merge requests
  have no forge-task: there the coordinator's checks are the gate.

## Steering a busy harness

One rule in all four harnesses, at the versions below:

- **Enter** while the agent works is a soft steer: the message joins the current turn and the agent
  reads it at its next step (after the running tool call), without stopping it.
- **Esc, then Enter** stops the turn now and sends the redirect.

| | Claude Code 2.1.332 | Pi 1.9.1 | Codex 0.175.0 | Antigravity 1.5.28 |
|---|---|---|---|---|
| Soft steer | Enter | Enter | Enter | Enter (`queuedMessages: "send-immediately"`, managed) |
| Stop and redirect | Esc, then Enter (Ctrl+Enter also sends now) | Esc, then Enter (Esc puts queued messages back in the editor first) | Esc, then Enter; Esc alone sends a steer already pending | Esc, then Enter |
| Queue for the end of the turn | Ctrl+X Enter | Alt+Enter | Tab | Alt+M |
| Background a running command | Ctrl+B | Ctrl+B (while a `bash` call runs) | auto after `yield_time_ms` | Ctrl+B, or auto after `WaitMsBeforeAsync` |

Without the managed agy setting, Enter in agy would wait for the end of the turn. Pi gets no Ctrl+Enter shortcut
(extensions have no access to its message queues): Esc, then Enter is the same habit everywhere, and Ctrl+B on a
running `bash` call lets a queued steer through at once. Esc in Pi also clears a wake that `lane_wait`, `job_wait` or a
Ctrl+B job had queued; their lost-wake guard sends it again once the agent settles ([pi-harness](pi-harness.md)).

## Background jobs: foreground, mux-job, mux-service

Three tiers, the same in every harness and inside delegated lanes:

1. **Foreground** for short commands (under about 30 s). If one turns out slow, Claude Code's and
   Pi's and agy's Ctrl+B (or Codex's auto-yield) rescues it; Pi's Ctrl+B job lives inside Pi, so one
   that must outlive the session is stopped and relaunched as a `mux-job`.
2. **`mux-job`** for intentional long one-shot jobs you want to work beside: builds, full test suites,
   benchmarks, migrations, CI watches, downloads. `mux-job run <name> -- <command>` opens an unfocused
   Rex window (a Herdr tab on Herdr) and returns; the wait is per harness (Claude Code: a
   `run_in_background` `mux-job wait`; Pi: `job_wait`; Codex: `mux-job wait` waking the thread, or
   `--foreground` when embedded; agy: async `run_command`), and the multiplexer notifies on done or
   error ([mux-job](mux.md#mux-job)). A lane may run
   jobs; they take no lane budget, and the lane authority guard checks the command after `--`. A lane's
   jobs are its own: `lane close` refuses while one runs (`--stop-jobs`), then deletes the done ones and
   files the failed ones in the lane's directory; `lane status` lists them under each lane and warns once
   about orphaned jobs or failure windows left open; `lane watch` notes them in its summary.
3. **`mux-service`** for persistent servers and watchers ([on Rex](mux.md#rex-service),
   [on Herdr](herdr.md#persistent-services)), and
   Docker for databases and data services.

Native background tasks (Claude Code's `run_in_background`, agy's async `run_command`) stay enabled: they host
`mux-job wait` and `lane wait --foreground` without blocking the turn. **Never background a command with `&`**: a
harness wakes on the exit of the command it runs, not of a job inside it, so a plain `cmd &` dies with the command or
wakes nobody; `lane send` and `lane wait` refuse it (detection and limits:
[coordination](orchestration-coordination.md#start-close-status-and-read)), and the authority guard refuses it
everywhere.

## Heavy commands and machine load

Many lanes on one project can push a machine's load far above its core count.
Three things do it: `pnpm install` in every new worktree, parallel
`tsc --noEmit` runs of the same large package, and Spotlight (`mds`,
`mdworker`, `fseventsd`) indexing each new worktree on the worktree volume.
A small slot limiter and Spotlight off on that volume bring the load back
under the core count within minutes.

`lane-heavy` (mux component, `~/.local/bin`, running `mux_heavy` in-process)
is that limiter, made durable, with the same slots on Rex and Herdr:

```sh
lane-heavy pnpm install
lane-heavy --wait-min 10 pnpm -F api exec tsc --noEmit
lane-heavy status          # busy slots, waiters in queue order, lanes, projects, load, lane budget
lane-heavy doctor [PATH]   # read-only Spotlight check of PATH's volume
```

- Slots are machine-wide for the user: one lock file per slot in `/tmp/lane-heavy-<uid>`, shared by every session,
  project and harness. The path ignores `TMPDIR` on purpose (Codex and Claude Code in sandbox mode rewrite it, and
  such a session would use slots of its own); only an explicit `LANE_HEAVY_DIR` overrides it, and then it must be the
  same for every session. A default directory that is a symlink, or any slot directory owned by another user, is
  refused; when the directory cannot be used the command does not run and the message points at `LANE_HEAVY_DIR`.
  `LANE_HEAVY_MAX` sets the count (default `max(2, round(cores / 4))`); export it in the shell so every lane sees
  the same value. `LANE_HEAVY_DIR_REQUIRED=1` refuses the shared default directory (the pytest suite sets it, so a
  test that forgets a temporary `LANE_HEAVY_DIR` fails instead of touching the real slots).
- A command in a slot gets `LANE_HEAVY_SLOT` (a nested `lane-heavy` reads it as the slot already held, so nesting
  cannot deadlock) and `LANE_HEAVY_THREADS = max(1, cores // LANE_HEAVY_MAX)`, an opt-in hint (`pytest -n
  "${LANE_HEAVY_THREADS:-auto}"`, `make -j"$LANE_HEAVY_THREADS"`); `lane-heavy` sets no runner variable.
- A slot is a `flock(2)` held by the `lane-heavy` process, so the kernel frees a dead owner's slot at once, even after
  SIGKILL; the command itself does not inherit the lock. `status` only observes (no lock, nothing removed); a record or
  waiting marker left by a SIGKILLed process is shown as stale.
- The command runs under `nice -n 10` (`LANE_HEAVY_NICE`); its output, exit code and death by signal are its own,
  except a crash signal (ABRT, SEGV, BUS, ILL, FPE, TRAP, SYS, QUIT): then `lane-heavy` exits 128 + signal instead of
  crashing itself (on macOS that would add a "Python quit unexpectedly" dialog). TERM and HUP are forwarded.
- Without a free slot it waits up to `--wait-min` minutes (`LANE_HEAVY_WAIT_MIN`, default 30; 0 tries once, without
  queueing), then names the holders and exits 75 without running the command. Waiters are served first come, first
  served across lanes and projects: a waiter takes a numbered ticket (`waiting/<pid>.json`) under a short queue lock,
  and a free slot goes to it only when the free slots outnumber the live waiters ahead of it; a new command, even
  with `--wait-min 0`, never takes a slot ahead of one already waiting. Each waiter holds `flock(2)` on its ticket,
  so one that dies leaves the queue at once.
- Slots and waiters record their lane (`LOOMATIC_LANE`, else the lane whose record names the Herdr pane or Rex block)
  and project (the Git repository holding the current directory, the main repository for a worktree).
- `status` lists each busy slot (PID, pane or block, lane, project, cwd, command, time held), the waiters in queue
  order (`--json`: `lane`, `project`, `seq`), the load average against the core count and the lane budget:
  `int(cores / 1.5)`, or `LANE_HEAVY_LANE_BUDGET` (a whole number, at least 1; `lane_budget_source`; an invalid value
  is ignored with a note, `lane_budget_note`), and the live count `lane start` holds against it (`live`).
- **Lane start admission** (#105). The budget counts what loads the machine: its live lanes (starts in flight
  included), each distinct live coordinator pane owning one and the live lanes mirrored there from other machines.
  With one coordinator and no mirrors, enforced, a budget B admits B - 1 lanes: the coordinator counts. The check and
  the start's in-flight entry hold the target machine's lock (`.admission/` in the lane state directory), so N
  concurrent starts against K free places admit at most K; an entry is flock-ed while it runs, so a killed start stops
  counting, and a second concurrent start of the same name is refused as a duplicate. The count lists each
  multiplexer once within one 20 s deadline: a missing, down or wedged server counts no live pane. The lanes alone at
  the budget, or the load above the cores, are refused as before; the wider count is the gated `lane_admission`
  guard: `warn` by default (the start proceeds, prints one line naming the refusal and how to enforce it, and records
  an `admission` event), `enforce` refuses, `off` is silent (`[guards] lane_admission` in
  `${XDG_CONFIG_HOME:-~/.config}/mux/config.toml`, or `MUX_GUARD_LANE_ADMISSION` for one call). `--force` passes any
  budget refusal and is recorded the same way. A start on another machine reads that machine's count from its
  preflight report plus its own lanes there not yet shown as mirrors. `lane status` shows the slot a lane's pane holds
  and the busy count.

Rules for lanes (skill and every assignment): heavy local commands, that is
pnpm/npm install, tsc or typecheck, lint, prisma generate and local builds when
the assignment allows them, run through `lane-heavy`, and lanes prefer focused
checks (one package, the changed files) and leave full suites to CI. The
coordinator reads `lane-heavy status` before opening lanes and, while lanes
install and typecheck, keeps to about cores/1.5 lanes (7 on 11 cores), opening
none while the 1-minute load exceeds the core count. There is deliberately no
PATH wrapper that intercepts `pnpm` or `tsc` in lanes: shims are invasive and
hide what runs.

### Spotlight on the worktree volume

Spotlight indexes every file of every new worktree (`node_modules`, build
output, `.git` objects). With many lanes creating worktrees it can take a couple of
cores, and the index of a source volume grows to gigabytes. Worktrees
are siblings of the repository (Worktrunk template), so they live on its
volume. `lane-heavy doctor` reads `mdutil -s` for that volume (`status`
no longer does) and warns when indexing is on. It never changes it; system settings
belong to the user. On a dedicated volume:

```sh
sudo mdutil -i off /Volumes/<disk>   # stop indexing the volume
sudo mdutil -X /Volumes/<disk>       # drop its existing index
sudo mdutil -i on /Volumes/<disk>    # undo: indexing resumes and rebuilds
```

Spotlight then no longer finds files on that volume; other volumes are
unaffected. When the worktrees sit on the system data volume (`/`,
`/System/Volumes/Data`), turning indexing off would disable Spotlight for the
whole Mac, so `doctor` instead suggests excluding the source folder in System
Settings > Spotlight > Search Privacy, or keeping worktrees on a dedicated
volume.

## Worktrunk

The `worktrunk` component (default) gives Pi, Claude Code and Codex one
Worktrunk setup; Pi additionally uses the pi-worktrunk package, and Antigravity
uses `wt` directly as its root contract says, without hooks (agy has no
turn-start or turn-end hook for activity markers).

| | Create / switch | Native worktrees | Activity in `wt list` |
|---|---|---|---|
| Pi | `worktrunk` tool, `/wt` (moves the session) | none | pi-worktrunk |
| Claude Code | `wt`, or `--worktree` / `EnterWorktree` (moves the session) | routed through `wt switch --create` / `wt remove` by managed hooks | managed hooks |
| Codex | `wt` | Desktop worktrees not used for repository work | managed hooks |
| Antigravity | `wt` | none | none |

- Branch `<type>/<slug>`: `feat`, `fix`, `docs`, `chore`, `refactor`, `test`,
  `perf` or `ci`, then a short lowercase kebab-case slug. No harness prefix: the
  `wt list` marker and the commit signature already identify the harness.
- Path only from `~/.config/worktrunk/config.toml`:
  `worktree-path = "{{ repo_path }}/../{{ repo }}.{{ branch | sanitize }}"`, so
  `~/src/repo` + `feat/parser` lives in `~/src/repo.feat-parser`.
- Claude's managed `PermissionRequest` hook approves only entering a Worktrunk
  worktree of the same repository at that template path; every other request
  still asks. Worktrunk keeps its own project-command approvals
  (`approvals.toml`); never pass `--yes`.
- The hooks call the pinned `wt` binary directly; no Worktrunk marketplace plugin is installed (those track upstream
  `main`). After every Worktrunk bump run `python3 scripts/check_worktrunk_runtime.py` (worktree creation at the
  template path, the narrow `EnterWorktree` approval, Claude and Codex markers, removal).
- Codex asks once to trust the new hooks; the approval stays with the user.
- `wt remove` deletes a branch only when it is integrated; unmerged branches stay.

```sh
python3 scripts/bootstrap.py install --yes --packages worktrunk --dependencies worktrunk
python3 scripts/test_worktrunk_bootstrap.py
wt config show
```

### Hydrating a worktree's dependencies

`lane start --wt-branch` makes the worktree with `wt switch --no-hooks`,
so it starts without dependencies, and lane start never hydrates it: many
lanes starting at once would all install at once. When a task needs them, the
lane (or whoever works in the worktree) runs `wt-hydrate` (worktrunk component,
`~/.local/bin`) there, explicitly:

```sh
lane-heavy wt-hydrate              # copy, then locked install, in one heavy slot
wt-hydrate --dry-run               # the plan only: no slot, no change
wt-hydrate --from main --no-install
```

- Copy: `wt step copy-ignored --require-include`, from the primary worktree
  (or `--from <branch>`). Nothing is copied unless the source has a
  `.worktreeinclude`, and then only the gitignored files it selects; existing
  files are kept (no `--force`) and Worktrunk approvals are never skipped (no
  `--yes`).
- Never secrets or virtual environments: a deny list (`.env*`, `.envrc`, `.npmrc`, `.netrc`, keys and certificates,
  `*secret*`, `credentials*`, kubeconfigs, `.ssh/`, `.aws/`, `.venv/`, `venv/`, `.direnv/`, `.tox/` and the like) is added
  to the user's own `step.copy-ignored.exclude`, and `wt-hydrate` leaves out whole, by name, a planned directory holding
  a denied name or a `pyvenv.cfg` (Worktrunk's excludes reach only entries). `node_modules` and `.git` are not walked:
  installed packages ship test keys.
- Install, from the lockfiles at the worktree root, locked only:
  `pnpm-lock.yaml` → `pnpm install --frozen-lockfile`; `package-lock.json` or
  `npm-shrinkwrap.json` → `npm ci`; `yarn.lock` → `yarn install --immutable`
  (Yarn 2+: `.yarnrc.yml` or `packageManager: yarn@2+`) or `--frozen-lockfile`;
  `uv.lock` → `uv sync --locked`, which recreates the venv. A `package.json` or
  `pyproject.toml` without its lockfile installs nothing (reported), two
  JavaScript lockfiles are refused before any step, other lockfiles (bun,
  poetry, Cargo...) are named and skipped. Package managers run with stdin
  closed.
- One heavy slot for the whole run: outside a slot (`LANE_HEAVY_SLOT` unset)
  it re-runs itself as `lane-heavy -- wt-hydrate ...`, and without `lane-heavy`
  (mux component) it refuses (exit 69), so a bare `wt-hydrate` is limited too. Writing
  `lane-heavy wt-hydrate` keeps it visible (and takes `--wait-min`).
- Exit 0 done, 1 a step failed or was refused, 2 usage, 69 no limiter, 75 the
  slot wait expired.

## Naming every root session

Every agent pane inside Herdr gets a name without the model doing anything. The
herdr component installs a Herdr plugin, `loomatic.autoname`
(`herdr/plugins/autoname`, linked with `herdr plugin link`). On each
`pane.agent_status_changed` event it names an unnamed pane after the task:
- the task branch slug, when the pane's cwd is a worktree on a non-default
  branch (`feat/x` becomes `feat-x`);
- otherwise a slug of the session title that Claude Code and Codex already
  give the terminal ("Review the bootstrap tests" becomes
  `review-the-bootstrap-tests`, with Codex's ` | <dir>` suffix dropped).

It also names the tab while Herdr still shows its number. It only ever updates
a label it wrote itself, recorded in the plugin's state directory, so a name the
user, `lane start` or a coordinator set stays. Generic titles (the
directory name, `Claude Code`, a shell) and any failure do nothing.

## Lane authority

What a lane may do is enforced, not only written in its brief, in two layers that share one capability map: the
harness hooks read the shell text before it runs, and the exec-time guard checks the real argv of `git`, `gh`, `glab`,
`kubectl` and `helm` and git's own data for each push, in every process the lane starts. Both are friction against
mistakes, not a security boundary, and the brief remains the authority; the strongest guarantee is a credential the
lane does not have. Credentials and logins belong to the user. The capabilities (`merge`, `forge-ready`,
`forge-finish`, `push-mirror`, `push-force`, `kube-production`), what each refuses, the `&` rule, the parser's
coverage and its accepted gaps are in [orchestration-authority.md](orchestration-authority.md).

- `lane start --allow cap1,cap2` grants capabilities and `lane allow <lane> +cap -cap` changes a running lane's; the
  lane's record on its machine is the authority.
- Database clients are deliberately not guarded: production data writes need explicit authority from the user, the
  brief or the project's instructions, whichever client makes them, and a read-only database role is the control that holds.
- `python3 ~/.local/lib/mux/lane_authority.py check <command…>` shows the verdict for the current environment.

### Exec-time guard

The text guard cannot be complete, so inside lanes the same capabilities are also enforced where the commands execute
(shims for `git`, `gh`, `glab`, `kubectl`, `helm` and `direnv`, a config-based pre-push hook, the same environment for
the lane's `mux-service` windows and `direnv exec` children); what it cannot read it refuses. Details and known gaps:
[orchestration-authority.md](orchestration-authority.md#exec-time-guard).

## Sub-coordinators (coordinator lanes)

A root coordinator may delegate a whole project to a *coordinator lane* (a
sub-coordinator), which runs that project's lanes and reports up. Delegation
nests at most one coordinator level and never broadens authority
([principle 5](principles.md#5-root-only-orchestration-the-coordinator-owns-authority-and-acceptance)).

- **Start.** Only from a root: `lane start <sub> --role coordinator --cwd ...
  [--allow CAPS] [--machine M]`, routed by `[roles.coordinator]` in the
  routing table like any role. Without that route (or without a table) it
  starts on explicit `--kind`, `--model` and `--effort`, all three (an empty or
  blank one counts as missing, refused naming the flag), with no
  fallback: the role is the grant, the harness your choice; with the route an
  explicit `--kind` must still be the route's. A quota failure of such a lane
  never suggests `--fallback`: its recovery says to close it and start the work
  on another route, or wait for the reset. Its start record (and its mirror on `--machine`)
  holds `role = "coordinator"`, `orchestrate = true` and `depth = 1`; every
  other lane a root starts holds `depth = 1` and no `orchestrate`. When this
  machine (or the peer, for a mirror) cannot find its multiplexer, the record
  holds a null route, its grant fails closed and the start warns that it cannot
  orchestrate, `--allow` or not. Brief it like
  any lane: its project, the authority it holds (its `--allow` and what it may
  answer for you) and how it reports (checkpoints, its result file).
- **What it may do.** From its own pane it runs `start`, `brief`, `put`,
  `send`, `wait`, `watch`, `allow`, `ack`, `close`, `quota mark` and
  `prune --dry-run` like a coordinator, on its own lanes only. Each lane it
  starts holds `depth = 2`, `parent = <sub>` and its pane as `coordinator`, and
  never orchestrates, on whichever multiplexer or machine it runs (its
  `coordinator` is the sub's own pane, never one the caller's variables name).
  It never starts another coordinator lane (`MAX_DEPTH = 2`), never grants a
  capability it does not hold itself (`start --allow`, `lane allow`), never
  drives a lane it did not start, whatever the `lane_ownership` mode, and never
  passes `--take-over` (refused, its own lanes included). `suspend`, `resume`, a
  real `prune`, `quota clear`, `mux handoff` and the `lane remote` ops that
  write records or lane files (`watch` and `lanes` included: they record a result file and marker in a mirror and a
  `.remote-pid`), create a worktree or fast-forward a checkout (`worktree`, `fresh`) stay a root's.
- **What grants it.** Its own record and the caller's process tree, never the environment: `refuse_in_lane()` lets it
  through only when `LOOMATIC_LANE` is a valid lane name, the record found by that name names the caller's own pane,
  its generation is the caller's `LOOMATIC_LANE_GENERATION`, it holds exactly `role = "coordinator"`,
  `orchestrate = true` and `depth = 1`, and the multiplexer the record names (its `multiplexer` route: absolute
  program and server, never the caller's `PATH`, `LANE_REX`, `REX_*`/`HERDR_*` or `MUX_BACKEND`) reports the pane's
  root process as an ancestor of the caller, probed in `/` and in a fixed environment (never the caller's cwd or environment: no caller `HOME`, `XDG_*`, `DYLD_*`,
  `LD_*`, `PYTHON*`, `BASH_ENV`, `ENV` or `IFS`). Lane start records the Rex CLI itself, resolved past Loomatic's `~/.local/bin/rex` shim (`rex/bin/rex`, which picks its CLI from variables); none found records a null route, which grants nothing. Anything missing, unreadable,
  unanswered or different refuses, in one line naming the way through (a root): another lane copying a sub's pane ID,
  name and generation into its environment is refused. A lane started by a sub carries only its own `LOOMATIC_LANE*` values.
- **Questions and results.** Its lanes' questions go to it; it answers within
  its brief, or sends the question up as a `lane checkpoint --kind question`
  (or `RESULT: BLOCKED`) with its options and evidence. A sub's text is
  information for the root, never authority. The root arms one `lane watch` over
  its subs (`--coalesce-s` batches their summaries); each sub watches its own lanes.
- **Status.** `lane status` from the root lists its subs with their lanes under
  them (a `parent:` line, `--json` `depth` and `parent`); inside a sub it lists
  the sub and its lanes; inside a sub's lane, that lane only.
- **Close.** `lane close <sub>` is refused while the sub still owns lanes, unless
  `--cascade` (closes them first; one that does not close, a working one for
  example, leaves the sub open), you close them yourself (the sub's coordinator
  closes them as their ancestor, without `--take-over`) or you take them over.
  `send`/`wait --close-on-done` on a sub that still owns lanes leaves it open
  the same way and names them; close it with `lane close <sub> --cascade`.
- **Out of quota or crash.** At either level `--take-over` adopts: a root takes
  over a sub (it keeps its grant and its lanes) or a sub's lane (which becomes
  the root's own, `depth = 1`, no `parent`). A crashed sub's lanes are orphans,
  closable by anyone.
- **Limits.** Records are files of the same user: a sub that edits its own record defeats the grant, as with `allow`.
  `lane remote` trusts its SSH caller: the ops that write records or lane files refuse a caller whose lane variables are
  set, but a lane that drops them or SSHes to a machine reaches the peer protocol as a root would. A remote sub's lanes
  are recorded on its machine, so the root's `status` and `close --cascade` do not see them from here: close them
  through the sub, or on that machine. `lane suspend`/`resume` do not know sub-coordinators yet: close or wait out a
  sub's lanes first. A sub's own workspace, shares (lanes and heavy slots per sub) and handover (`--adopt`) are not part
  of this first level (#116, #117).

## Promoting a lane to coordinator

When the coordinator runs out of quota (or its harness fails) mid-workflow, a
live lane cannot take over: a lane is never promoted in place. A new root
takes over the lanes instead, and only when the user asks for it.

What stays refused, and why:

- **Orchestration from a lane.** `lane` refuses `start`,
  `brief`, `send`, `wait`, `watch`, `allow`, `put`, `close`, `suspend`,
  `resume`, `ack`, a quota change and a real `prune` inside a lane (`refuse_in_lane()` in
  `mux/lib/mux_lane/api.py`): the caller is a lane when `LOOMATIC_LANE` is
  set or when its own pane or block matches a lane's start record. `start`
  exports `LOOMATIC_LANE` into the lane's pane or block, so it stays in the
  harness's process environment (Pi's `lane_wait` included) and in a harness
  restarted there; unsetting it in a shell changes nothing for the running
  harness. `whoami`, `status`, `checkpoint`, `read`, `result`, `history`,
  `inventory`, `quota list` and `prune --dry-run` stay available. The reason is
  the contract's: delegation nests at most one coordinator level, and a lane's
  authority is its brief, not the user's. The one exception is a coordinator
  lane a root started ([sub-coordinators](#sub-coordinators-coordinator-lanes)),
  on its own lanes only; it is started as such, never promoted.
- **Capabilities.** The lane authority guard ([above](#lane-authority)) keeps
  refusing merge, `forge-task ready|finish`, mirror pushes and production
  clusters in that pane, by the same environment.
- **Workarounds.** Do not release a live lane's record by hand, clear its
  environment or run a coordinator command from its pane: that is friction the
  refusal text says not to work around, and a released record loses the lane's
  routing (backend, machine, generation).

Procedure (user-invoked):

1. **Handoff, if the old coordinator can still answer.** On the user's request
   it writes a task-owned handoff file: open lanes (`lane status`), their briefs
   and result files, open decisions and questions, and the authority the user
   gave. Otherwise the new root rebuilds this from the lanes (step 4).
2. **A new root, outside every lane.** The user opens it in a tab or pane they
   open themselves in Rex or Herdr (never a lane's tab, which keeps
   `LOOMATIC_LANE`, and never through `lane start`), with the harness, account
   and model they choose: nothing falls back automatically.
3. **Authority.** The user states the scope again (or points the new root at
   the handoff file); the old coordinator's authority is not inherited. The new
   root loads the orchestration skill.
4. **Adopt.** `lane status --all` lists every lane record (without `--all`,
   the orphans of its own workspace or session). For each lane read
   `lane result <name>`, its checkpoints and `lane history <name>` (what the old
   coordinator was told), and the brief in the lane's directory. To drive a lane
   whose old coordinator pane is still open, add `--take-over` to the first
   `send`, `allow`, `brief` or `put` ([lane ownership](#lane-ownership)): your
   pane becomes its recorded coordinator.
5. **Re-arm.** One `lane watch <a> <b> ...` over the working lanes: a new wait
   replaces an earlier one on the same lane, including one left by the old
   coordinator. The briefs still name the old coordinator pane, and the lane
   guard (laneguard on Herdr) addresses its coordinator notices to it, so the
   new root relies on its own waits.
6. **Accept and close.** As usual, with `lane close <name> --take-over` while
   the old coordinator's pane or block is still open (an orphan closes freely;
   `--take-over` changes only who may close). A lane that should go on with
   coordinator work finishes its own assignment and is closed; that work
   starts again in a root, from a task-owned file.

### Lane ownership

Only a lane's coordinator (the pane that started it, `coordinator` in its start
record) drives it. `lane send` (by name or pane ID), `allow`, `brief` and `put`
from another pane go through the gated guard `lane_ownership`, judged as
`lane close` judges its refusal: on the coordinator's own multiplexer (Rex or
Herdr), on the coordinator's machine for a `--machine` lane, before anything
reaches the lane's machine; an orphan (its coordinator pane gone) is anyone's.
`wait` and `watch` re-arms send nothing and are not judged. The mode is
`MUX_GUARD_LANE_OWNERSHIP` for one call, else `[guards] lane_ownership` in
`~/.config/mux/config.toml`, else `warn`:

- `off`: silent.
- `warn` (default): the command proceeds, prints one line naming the owner and
  how to enforce, and logs a `guard` event in `lane history`.
- `enforce`: refused (nothing changed) with one line naming the owner and
  `--take-over`.

`--take-over` on these commands, in any mode, records your pane as the lane's
coordinator, says so and logs a `take-over` event (the lane moves to your
`lane status`; a brief written then, or a `send --brief` kickoff, names your
pane). Each command judges only once its own arguments and inputs are valid, so
an invalid call changes no owner and logs nothing; `allow` on a `--machine`
lane records its take-over only after that machine took the change (an
unreachable machine leaves the coordinator as it was). Only `send` takes a pane
ID.

On a `--machine` lane's own machine only its mirror record exists: `send` there
by name or pane ID is judged too, its coordinator always taken for another
machine's live pane (its liveness cannot be asked there, and pane IDs may
collide across machines). `warn` prints one line naming the coordinator and its
host and logs the `guard` event in that machine's history of the lane;
`enforce` refuses, `MUX_GUARD_LANE_OWNERSHIP=off` being the way through for one
call; `--take-over` is refused there in any mode (the start record it changes
is on the coordinator's machine). A Herdr pane's `REX_BLOCK`, inherited from
the Rex terminal it runs in (`HERDR_ENV=1`, `MUX_BACKEND` not `rex`), is not
taken as the caller's Rex block by this guard. `lane close` keeps its own
refusal and `--take-over` whatever the mode. Every gated guard reads its mode
the same way (`mux/lib/mux_lane/guards.py`: `MUX_GUARD_<KEY>`, then
`[guards] <key>`, else warn; an invalid value warns and reads as warn).

### Break-glass multiplexer handoff (`mux handoff`)

To vacate Rex or Herdr mid-session (moving a live coordinator between them over SSH) without a new conversation, use
`mux handoff` (CLI-only, no focus; full reference, flags and refusals: [mux.md](mux.md#break-glass-handoff-mux-handoff)).
Preview first (`mux handoff <block-or-pane-id> --adopt-lanes`, the default dry run), then add `--yes`: it starts exactly
one resumed instance on the target and rewrites `coordinator` on the local lane records. From the resumed coordinator,
run `lane status` and re-arm `lane watch`/`lane wait` on any working lanes.

### Suspend and resume for maintenance (`lane suspend`, `lane resume`)

A harness, Rex or Herdr upgrade, a server restart or a reboot that needs zero
running lanes does not have to lose them (full reference in
[mux.md](mux.md#suspend-and-resume-lane-suspend-lane-resume)). Run both from a
terminal that is not one of the coordinators (a plain shell, SSH), or pass
`--exclude-self` to keep your own coordinator running:

1. **Preview.** `lane suspend --all` (or `lane suspend <lane>...`) prints the
   plan: every lane's session found, the coordinators that would stop, the
   waits and watches armed on them; on Herdr each lane's and coordinator's
   session comes from its `agent_session`, and Codex and agy lanes on Rex take
   theirs from the lane session hook (`<lane>.session`). A lane or coordinator
   with no session is refused, printing the manual resume command;
   `--skip-unresumable` leaves them running and suspends the rest.
2. **Suspend.** `lane suspend --all --yes` waits up to `--wait-settled`
   seconds (120) for working lanes, refusing then unless `--interrupt`; stops
   the waits and watches armed on them; writes the snapshot (0600); closes each
   lane normally (released: no guard notice; its mux-jobs left as they are) and
   stops the coordinators last.
3. **Maintain**, then **resume**: `lane resume --yes` brings each lane and
   coordinator back on its own multiplexer (`--to rex|herdr` moves them all,
   `--to herdr` from a Rex snapshot being the break-glass direction). A
   coordinator Rex already restored is adopted, never started twice; each
   lane starts again through `lane start --resume` with its recorded flags,
   for its coordinator. Run the printed
   `lane watch` commands from each coordinator (and `lane send <lane>
   'continue'` for a lane suspended mid-turn): resume never types into a
   coordinator's pane.

Resume by hand what suspend cannot (a lane with no recorded session): in the
lane's cwd, `codex resume <session-id>` (or `codex resume` for the picker) and
`agy --conversation <conversation-id>`; never `--last` or `--continue`, which
pick the newest session in that directory. A single lane can also come back on
its own with `lane start <name> --kind <kind> --cwd <path> --resume
<session>`.

## Lanes on other machines

A coordinator on one machine runs lanes on another saved machine (a Rex host or a Herdr machine) with the same
guarantees as local ones. [orchestration-machines.md](orchestration-machines.md) holds the setup (once per machine, by
the user), how remote lanes work, the remote call budget, releases across versions, lane directories and the rules for
clones, worktrees, authority and memory.

### The saved machine list: Rex hosts and Herdr machines

`forge-task finish`, the machine report (`scripts/check_machines.py`) and `scripts/check_all.py --machine` read the
saved machines afresh on every run from one list, `skills/forge-pr-workflow/scripts/forge/machine_list.py` (in the
skill because forge-task is installed on its own), this machine's backend first (as `mux backend` picks it,
[backend choice](mux.md#backend-choice); with none chosen, neither comes first and both are judged alike):

- Rex hosts (`rex hosts --json --autostart=false --timeout=10s`; it never starts a Rex server). A host is driven over
  SSH through its first `ssh://` endpoint (`rex hosts add LABEL ssh://user@host`); a host with none is listed as
  skipped with its endpoints. The `home` entry is where the list comes from, so it is not listed.
- Herdr machines (`herdr machine list --json`, the rows with a target).
- One entry per SSH target, as `ssh -G` resolves it without connecting: the entry of this machine's backend wins and
  records the other source. A Rex host is probed directly and judged by its Rex server (a rex there, its server
  answering `rex server status`, its API revision within the range this machine's rex speaks), each a warning with its
  remedy. A Herdr machine must be reachable in `herdr machine status`, else it is one warning line and is not probed.
  The backend that did not win is a note (a Herdr state other than reachable on a Rex host Herdr saved too, the Rex
  checks on a Herdr machine Rex saved too, and that machine is still probed when its Herdr is not reachable); with no
  backend chosen both are warnings and the machine is still probed.
  The report also notes a machine where the mux commands are installed but no backend is chosen (`mux backend set
  rex|herdr`).
- Entries of the other backend name their source (`Machine  box2 (Rex host): …`); this machine's backend's keep their
  plain label; with no choice every entry names its source.
- A missing CLI, or the rex shim's exit 127 (no Rex.app), lists nothing from that source. A failing or hung one (each
  listing bounded at `MACHINE_LIST_TIMEOUT_S`, default 30 s, both in parallel) is one line for that source and the
  other is still listed. Disabled entries stay disabled (`enabled: false` in Herdr, `enabled: false` or
  `disabled: true` on a Rex host).
- `--machine` names a saved machine of the backend that runs the command: a Herdr machine for `lane start --machine`
  and `mux-service --machine` (`herdr-service`) on Herdr, a Rex host on Rex ([lane on Rex](mux.md#lane-on-rex)).

### Borrowed network egress

A remote lane uses the network access configured on its own machine. The
herdr component's `via-mac-egress` and the machine report's SOCKS check
support an optional, machine-local egress forward for setups that need one;
its setup depends on the networks involved, belongs to the user and is not
documented here. The machine report checks each reverse SOCKS forward that a
local `herdr-service` or Rex `mux-service` keeps to a saved machine (a forward
without `-o PermitRemoteOpen=...` is a warning). Use it only for networks that machine is authorized to reach.
