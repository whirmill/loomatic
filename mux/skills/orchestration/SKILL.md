---
name: orchestration
description: Coordinate root CLI sessions (Pi, Claude Code, Codex or Antigravity) through Rex or Herdr, with scoped authority, isolated writers, root-owned questions and verified results. Use for any delegated work; no native subagents.
compatibility: Rex 1.0.1+ (REX_BLOCK) or Herdr 0.9.5+ (HERDR_ENV=1), Worktrunk for implementation placement; target CLI installed and authenticated by the user.
---

# Root-session orchestration through Rex or Herdr

Your root contract sets the limits (root-only, Worktrunk, authority); this is
the procedure. `lane --help` is the index, `lane <command> --help` and `lane
help <topic>` the mechanics; each outcome prints its next step. The `rex`
skill and `herdr --skill` cover anything else, but where their defaults differ
(sibling pane, plain `--wait`, no result file) this procedure wins.

## Backends

`lane`, `lane-heavy`, `mux-layout` and `mux-service` are the neutral commands;
`herdr-layout` and `herdr-service` are their Herdr names (`lane` and
`lane-heavy` have none); settings are `LANE_<X>` and `LANE_HEAVY_<X>`. A new lane goes to
`mux backend`'s choice (`MUX_BACKEND`, else a Herdr pane, else a Rex terminal,
else `~/.config/mux/config.toml`, else none). After that, a lane's start
record names its backend and every command on it goes there, from either
launcher.

## Start

- Check `REX_BLOCK` or `HERDR_ENV=1`, else stop and say so. Keep the requested
  harness, account and model. No fallback but a role's declared subscription
  route (`FALLBACK:`, `lane quota --help`); an unavailable or logged-out target
  is a blocker.
- `lane start <name> --role writer|review|ops|harness-verify|test-author --cwd <worktree>`
  routes by the machine's table (else `--kind agy|claude|codex|pi`, `--model`,
  `--effort`; explicit flags win) and prints the model line: check it before
  prompting. Exit code 3 is a startup dialog: handle it as under Questions.
  Full access removes prompts, not limits.
- The name is the lane's branch slug (a short task slug for a read-only lane,
  `-<kind>` only to avoid a collision). Each writer gets its own Worktrunk
  worktree on `<type>/<slug>` (a Conventional Commit type; a test author
  shares it, below), path from the
  shared template (`start --wt-branch` makes it); worktrees still share refs,
  databases and ports. A read-only review gets its own `wt` worktree (a primary
  checkout moves with fresh main) at the pinned commit (`--wt-branch <branch>
  --base <sha>`: `--base` alone is ignored); for a
  branch others wrote, at the default branch: read it with `git diff`/`show`,
  never run it. Never split, move or re-layout panes (`mux-layout` is the
  user's) or reuse a user's session.
- `start` refuses a taken name or a machine over its load (`--force`);
  `--allow <caps>` grants only what the brief grants (later: `lane allow`;
  `delete-merged` deletes only branches merged into the default branch).
  Only a `--role coordinator` lane orchestrates (its own; Loomatic's
  `docs/orchestration.md`); what the user lets it decide is a `lane grant add`
  record written right after the user's question-tool answer (quoted), cited in
  `lane send` and verified there with `lane grant show`. `lane-heavy status` shows slots and load: while lanes
  install or typecheck, keep to about cores/1.5 lanes. A Spotlight warning
  (`lane-heavy doctor`) goes to the user; never change system settings yourself.

## Other machines

`--machine <label>` starts a lane on another machine when the work needs it
(cores, OS, services) or the user asks: a Rex host (`rex hosts`) for a Rex
lane, a Herdr machine (`herdr machine list`) for a Herdr one; routing, waits and
close follow it. Its `wt` worktree goes in its `$SOURCES_ROOT`;
cwd, brief and result live there, files in `~/.local/state/lane/<lane>/`
(`put`, `result`: no ssh). It sees only its logins and
memory: findings go in its result file; you save them.

## Assignment

A delegated root loads its own instructions, not your conversation and not this
skill: whatever it must do or avoid has to be in the assignment. Write the task
(objective, acceptance, context, evidence to use, constraints, excluded actions)
in a file and run `lane brief <name> --task <file>` with `--writes` (what
it may change) or `--read-only`; it adds the lane's fields, the rules
its root contract lacks (`lane-heavy`, questions, checkpoints) and a new
result file ending with `RESULT: done` or `RESULT: BLOCKED <reason>`. Then
`lane send <name> --brief` (Pi: `lane_wait` with the `prompt` and `result_file`
that `lane brief` printed). You decide and pass:

- `--forge`: the authority it carries, forge included; without it a writer
  commits locally only and a reader does nothing;
- `--skill`, `--check`: skills to load and checks to run (heavy ones run as
  `lane-heavy <command>`; the rest is CI's);
- `--service`: shared or rate-limited services (a solver, a metered API), which
  lane may use each and how, e.g. "one request at a time, 30 s apart".

A new task on a kept lane gets a new brief (or `send --new-result`); a
correction is a plain `send`.

While a lane owns a worktree or an external system or app (an app on a server,
a database), you do not write to it either: send the change to that lane, or
close the lane first.

## Test authoring

A behavioral change's tests come from a `--role test-author` lane of another
vendor (`--implementer-role writer`; `--implementer <lane>` once it exists;
`--implementer-vendor`), never its implementer, even for your direct fix.
Same worktree, one writer at a time, each `lane start --cwd <repo>
--wt-branch <branch>`: the test author first (failing tests from the issue
and public interfaces, never the implementer's diff or result; commits,
closes), then the implementer. Net-new
interfaces: a declared post-impl order (implementer first; the test author
then kill-checks with a mutation). Kill-check: each test fails by assertion on
the base or the mutation (not by import or collection error), passes on the
head. The implementer never weakens, skips or deletes them; disputes come to
you (a test bug mid-way: Loomatic's `docs/orchestration.md`). Exemptions and
the PR record: forge-pr-workflow.

## Waiting

- Send every prompt or relayed reply with `lane send <name> '<text>'
  --timeout-min <n>` (`--file PATH` for quoted text; Pi: the `lane_wait` tool
  with `prompt`): it submits, then waits. Re-arm with `lane wait` after
  answering a dialog or after a timeout you inspected. Wait as your root
  contract's Processes paragraph says, then end the turn.
- A `send` to a working lane (a correction) replaces its wait; the replaced
  one exits 5 in Claude Code: not an event, it needs no re-arm. `send
  --no-wait` only submits.
- Several lanes: `send --no-wait` to each, then one `lane watch <a> <b> ...`
  (one background command; Pi has no watch: one `lane_wait` per lane), no
  wait per lane or watcher of your own. A re-arm replaces your own watch; on a
  partial overlap, run the printed union command.
- Never end a turn with a working lane and no armed wait; never wake yourself
  with a prompt (`herdr agent prompt`, `rex send`) on your own pane; never a second watch or polling
  loop on the same thing (a CI watch may run beside a lane wait).
- When a wait returns, read all its output (a watch may hold several events)
  and do what it prints: read each result with `lane result <name>` (that
  acknowledges it; until then watch and wait exit 2 unarmed), else the pane
  (`lane read <name>`).
  Only a lane idle on its own background job is re-armed as is, with one
  `lane wait <name> --until-file <result file>` (Pi: `lane_wait` with
  `result_file`). A checkpoint or a JOB NOTICE (exit 4: idle 20 min on its
  own job, no result) leaves the lane as is: act or answer, then re-arm.
- An `unknown` Codex lane on Herdr (screen detection) keeps the wait to its
  timeout. A timeout is re-armed or reported, never dropped. `idle`/`done` is
  not proof of success.

## Questions and acceptance

- On `blocked`, read the dialog in full; never send a blind Enter or default.
  Answer permission, trust or hook dialogs only within the assignment; take
  login, credentials, billing, account, scope or unknown ones to the user with
  your question tool, quoted with its options, then select their choice. The
  user never has to go to a delegated pane.
- The coordinator reads the full result/question (the result file, else
  `lane read <name>`), answers within scope or
  asks the user, and relays explicit answers. Check the actual diff and rerun proportionate checks; you decide,
  not a vote. Writers commit locally; you merge or cherry-pick and publish.

## Cleanup

- Each time you accept a result, go through every lane still open
  (`lane status`: state, wait, last `RESULT:` line, warnings). Close a lane
  once its result is accepted, right away (`lane close <name> --wait` for
  one still working). `--close-on-done` on a send or wait with a result file
  (not `watch`, not Pi's `lane_wait`) closes it after `RESULT: done` when no
  follow-up needs its context. Keep one open only if, in the same turn,
  you assign it a follow-up that needs what it has in context; "its context may
  be useful later" is not a reason. Tell the user which lanes stay open and why.
- Deferred work goes in a task-owned file (what is left, where, the evidence)
  that a new lane can start from, not in an idle lane kept open.
- Confirm owned CLIs and background writers stopped before replacing a lane or
  removing its worktree. `lane close <name>...` closes only lanes `start`
  created, refuses a working one or one with a running mux-job (`--stop-jobs`),
  moves its failed jobs into its directory, verifies release; never close a user
  pane, a tab, a shared workspace, the session, the Herdr server or the Rex
  server. Report anything left running. Before finishing, account for every
  owned root's open decisions.

## A coordinator out of quota

A lane never becomes the coordinator. Only on the user's request, a new root
they open outside every lane adopts the lanes (`lane status --all`, one
`lane watch`, `lane close --take-over`): "Promoting a lane to coordinator" in
Loomatic's `docs/orchestration.md`.

## Second opinion across harnesses

Only on request, with the user's harnesses and models: each read-only in its own
root with the method skill and the same evidence, never peer transcripts. You
verify and decide; agreement is not proof.
