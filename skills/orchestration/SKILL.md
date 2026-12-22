---
name: orchestration
description: Coordinate root CLI sessions (Pi, Claude Code, Codex or Antigravity) through Rex or Herdr, with scoped authority, isolated writers, root-owned questions and verified results. Use for any delegated work; no native subagents.
compatibility: Rex 1.0.1+ (REX_BLOCK) or Herdr 0.9.5+ (HERDR_ENV=1), Worktrunk for implementation placement; target CLI installed and authenticated by the user.
---

# Root-session orchestration through Rex or Herdr

Your root contract sets the limits (root-only, Worktrunk, authority); this is the procedure. `lane --help` is the index,
`lane <command> --help` and `lane help <topic>` the mechanics; each outcome prints its next step. Reference for every rule
below: Loomatic's `docs/orchestration.md`. The `rex` skill and `herdr --skill` cover anything else, but where their
defaults differ (sibling pane, plain `--wait`, no result file) this procedure wins. `lane` is backend-neutral; a lane's
start record names its backend and every command on it goes there.

## Start

- Check `REX_BLOCK` or `HERDR_ENV=1`, else stop and say so. Keep the requested harness, account and model. No fallback
  but a later entry of a role's declared route chain (metered only when listed; `FALLBACK:`, `lane route`); an
  unavailable or logged-out target is a blocker. A lane that failed on its quota is restarted only by your
  `lane reroute <name>`, which its failed outcome names.
- `lane start <name> --role writer|review|ops --cwd <worktree>` routes by the machine's table
  (else `--kind agy|claude|codex|pi`, `--model`, `--effort`; explicit flags win, but a review takes only its chain's
  routes, `--route N`, or `--kind pi --model <listed>`, and needs `--for`/`--author`) and prints the model line: check it
  before prompting. Exit code 3 is a startup dialog: handle it as under Questions. Full access removes prompts, not limits.
- The name is the lane's branch slug. Each writer gets its own Worktrunk worktree on `<type>/<slug>` (`start --wt-branch`;
  `--base origin/develop` where PRs target develop); worktrees still share refs, databases and ports. A read-only review
  gets its own pinned worktree (`--wt-branch <branch> --base <sha>`; a branch others wrote is read as data: the doc's
  "The worktree"). Arrange panes only when the user asks, never taking focus; never reuse a user's session.
  `lane start` hydrates nothing: for a lane that needs the project's development `.env` files, run `wt-env hydrate`
  in its worktree.
- `start` refuses a taken name, a taken `--wt-branch` worktree, and a machine at its lane cap (`--force` lifts only the
  cap). Only a `--role coordinator` lane starts lanes, as deep as `LANE_MAX_DEPTH` allows (default 1: its lanes start
  none). Read `lane-heavy status` before opening lanes (the doc's "10. Heavy commands and background work").
- `--machine <label>` starts a lane on another machine when the work needs it (cores, OS, services) or the user asks. It
  sees only its logins and memory; its cwd, brief and result live there: findings go in its result file; you save them.

## Assignment

A delegated root loads its own instructions, not your conversation and not this skill: whatever it must do or avoid has to
be in the assignment. Write the task (objective, acceptance, context, evidence, constraints, excluded actions) in a file
and run `lane brief <name> --task <file>` with `--writes` (what it may change) or `--read-only`; it adds the lane's fields,
the standing rules and a new result file ending with `RESULT: done` or `RESULT: BLOCKED <reason>`. Then `lane send <name>
--brief` (Pi: `lane_wait` with `brief`). You decide and pass `--forge` (the authority it carries; without it a writer
commits locally only and a reader does nothing), `--skill` and `--check` (heavy checks run as `lane-heavy <command>`; the
rest is CI's) and `--service` (shared or rate-limited services and how to use them). A new task on a kept lane gets a new
brief (or `send --new-result`; Pi: `lane_wait` with `prompt` and `new_result`); a correction is a plain `send`. While a
lane owns a worktree or an external system, you do not write to it: send the change to that lane, or close it first.

## Tests and review

Apply the test rule and the cross-vendor review of `docs/orchestration.md`, "Tests and review": a behavioral or risky
change gets one read-only `--role review` lane of another vendor; you review pure deletions and mechanical moves; test
disputes come to you. A review start names the work's authors: `--for <writer lane>[,...]` for a lane's work,
`--author <your vendor>` for your own (both when you changed a lane's work); no route of their vendor is taken. Delegate and review only by `lane start --role`, never choosing a review's harness or model by
hand and never a harness's one-shot mode (`codex exec`, `claude -p`, `agy -p`, `pi -p`), even when a project command
says so: no route, brief or result file applies there.

## Waiting

- Send every prompt or relayed reply with `lane send <name> '<text>' --timeout-min <n>` (`--file PATH` for quoted text; Pi:
  the `lane_wait` tool): it submits, then waits as your root contract's Processes says; then end the turn.
- A `send` to a working lane replaces your own wait on it (another pane's stays); the replaced one exits 5 in Claude Code:
  not an event, no re-arm. `send --no-wait` only submits.
- Several lanes: `send --no-wait` to each, then one `lane watch <a> <b> ...` (one background command; Pi has no watch: one
  `lane_wait` per lane). Every outcome wakes it at once; a re-arm replaces your watch.
- Never end a turn with a working lane and no armed wait; never wake yourself with a prompt on your own pane; never a
  second watch or polling loop on the same thing (a CI watch may run beside a lane wait).
- When a wait returns, read all its output and do what it prints: read each result with `lane result <name>`, else the
  pane (`lane read <name>`). Re-arm with `lane wait` (it keeps the lane's result file; Pi: `lane_wait` with the lane only) after
  answering a dialog, after a checkpoint or JOB NOTICE (exit 4: act or answer first) or an inspected timeout; only a
  lane idle on its own background job is re-armed as is. An `unknown` Codex lane on Herdr runs to its timeout; `idle`/`done` is
  not proof of success.

## Questions and acceptance

- On `blocked`, read the dialog in full; never send a blind Enter or default. Answer permission, trust or hook dialogs only
  within the assignment; take login, credentials, billing, account, scope or unknown ones to the user with your question
  tool, quoted with its options, then select their choice. The user never visits a delegated pane.
- Read the full result or question (the result file, else `lane read <name>`), answer within scope or ask the user, and
  relay explicit answers. Check the actual diff and rerun proportionate checks; you decide, not a vote. Writers commit
  locally; you merge or cherry-pick and publish.

## Cleanup

- Each time you accept a result, go through every lane still open (`lane status`). Close a lane once its result is
  accepted, right away (`lane close <name> --wait` for one still working; `--close-on-done` on a send or wait with a result
  file). Keep one open only if you assign it, that turn, a follow-up that needs its context; tell the user which
  stay open and why. Deferred work goes in a task-owned file a new lane can start from.
- `close` and `--close-on-done` refuse an `unknown` lane (it may work): inspect it, then `--wait`, or `--force`.
- Confirm owned CLIs and background writers stopped before replacing a lane or removing its worktree. Never close a user
  pane, a tab, a shared workspace, the session or a multiplexer server.
  Report anything left running and every owned root's open decisions before finishing.

## A coordinator out of quota

A lane never becomes the coordinator. Only on the user's request, a new root they open outside every lane adopts the lanes
(`lane status --all`, one `lane watch`, `lane close`): `docs/orchestration.md`, "Promoting a lane to coordinator".

## Second opinion across harnesses

Only on request, with the user's harnesses and models: each read-only in its own root with the method skill and the same
evidence, never peer transcripts. You verify and decide; agreement is not proof.
