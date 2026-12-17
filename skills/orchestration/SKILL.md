---
name: orchestration
description: Coordinate root CLI sessions (Pi, Claude Code, Codex or Antigravity) through Rex or Herdr, with scoped authority, isolated writers, root-owned questions and verified results. Use for any delegated work; no native subagents.
compatibility: Rex 1.0.1+ (REX_BLOCK) or Herdr 0.9.5+ (HERDR_ENV=1), Worktrunk for implementation placement; target CLI installed and authenticated by the user.
---

# Root-session orchestration through Rex or Herdr

Your root contract sets the limits (root-only, Worktrunk, authority); this is the procedure. `lane --help` is the index,
`lane <command> --help` and `lane help <topic>` the mechanics; each outcome prints its next step. Reference for every rule
below: Loomatic's `docs/orchestration.md` and the topic documents it lists. The `rex` skill and `herdr --skill` cover
anything else, but where their defaults differ (sibling pane, plain `--wait`, no result file) this procedure wins.
`lane`, `lane-heavy` and `mux-service` are backend-neutral; a lane's start record names its backend and
every command on it goes there.

## Start

- Check `REX_BLOCK` or `HERDR_ENV=1`, else stop and say so. Keep the requested harness, account and model. No fallback
  but a later entry of a role's declared route chain (metered only when listed; `FALLBACK:`, `lane route`); an
  unavailable or logged-out target is a blocker. A lane that failed on its quota is restarted only by your
  `lane reroute <name>` (the failed outcome names it; it keeps the worktree and resends the brief).
- `lane start <name> --role writer|review|ops --cwd <worktree>` routes by the machine's table
  (else `--kind agy|claude|codex|pi`, `--model`, `--effort`; explicit flags win) and prints the model line: check it
  before prompting. Exit code 3 is a startup dialog: handle it as under Questions. Full access removes prompts, not limits.
- The name is the lane's branch slug. Each writer gets its own Worktrunk worktree on `<type>/<slug>` (`start --wt-branch`
  makes it; add `--base origin/develop` where the repository's PRs target a develop branch); worktrees still share refs, databases and ports. A read-only review gets its own pinned worktree
  (`--wt-branch <branch> --base <sha>`: `--base` alone is ignored; a branch others wrote: at the default branch, read with `git diff`/`show`, never
  run). Arrange panes only when the user asks, never taking focus; never reuse a user's session.
- `start` refuses a taken name, a taken `--wt-branch` worktree, and a machine at its lane cap (`--force` lifts only the cap). Only a
  `--role coordinator` lane starts lanes, on its own lanes, as deep as `LANE_MAX_DEPTH`
  allows (default 1: its lanes start none). `lane-heavy status` shows slots
  and load: keep to about cores/1.5 lanes while they install or typecheck. A Spotlight warning (`lane-heavy doctor`) is the user's.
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

A behavioral change ships a test that fails without it, written by its implementer and named in the PR's `Test:` line;
replaced or merged tests of a kept behavior carry one recorded mutation per behavior, which the reviewer or you audit.
No implementer weakens, skips or deletes a test to make a change pass; disputes come to you. A behavioral or risky
change gets one read-only `--role review` lane of another vendor; you review pure deletions and mechanical moves
yourself. Details: `docs/orchestration.md`, "Tests and review".

## Waiting

- Send every prompt or relayed reply with `lane send <name> '<text>' --timeout-min <n>` (`--file PATH` for quoted text; Pi:
  the `lane_wait` tool): it submits, then waits. Re-arm with `lane wait` after answering a dialog or an inspected timeout. Wait as your root contract's Processes says, then end the turn.
- A `send` to a working lane replaces your own wait on it (another pane's stays); the replaced one exits 5 in Claude Code:
  not an event, no re-arm. `send --no-wait` only submits.
- Several lanes: `send --no-wait` to each, then one `lane watch <a> <b> ...` (one background command; Pi has no watch: one
  `lane_wait` per lane). It batches summaries 30 s (`--coalesce-s N`, 0 off); a re-arm replaces your watch.
- Never end a turn with a working lane and no armed wait; never wake yourself with a prompt on your own pane; never a
  second watch or polling loop on the same thing (a CI watch may run beside a lane wait).
- When a wait returns, read all its output (a watch may hold several events) and do what it prints: read each result with
  `lane result <name>` (that acknowledges it; until then watch and wait exit 2 unarmed), else the pane (`lane read
  <name>`). Only a lane idle on its own background job is re-armed as is, with `lane wait <name>` (it keeps the lane's
  current result file; Pi: `lane_wait` with `result_file`). A checkpoint or a JOB NOTICE (exit 4) leaves the lane as is: act or answer,
  then re-arm. A timeout is re-armed or reported; an `unknown` Codex lane on Herdr runs to its timeout;
  `idle`/`done` is not proof of success.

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
- Confirm owned CLIs and background writers stopped before replacing a lane or removing its worktree. `lane close` closes
  only lanes `start` created; never close a user pane, a tab, a shared workspace, the session or a multiplexer server.
  Report anything left running and every owned root's open decisions before finishing.

## A coordinator out of quota

A lane never becomes the coordinator. Only on the user's request, a new root they open outside every lane adopts the lanes
(`lane status --all`, one `lane watch`, `lane close`): `docs/orchestration.md`, "Promoting a lane to coordinator".

## Second opinion across harnesses

Only on request, with the user's harnesses and models: each read-only in its own root with the method skill and the same
evidence, never peer transcripts. You verify and decide; agreement is not proof.
