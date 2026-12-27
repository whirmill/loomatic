---
name: orchestration
description: Coordinate root CLI sessions (Pi, Claude Code, Codex or Antigravity) through Rex or Herdr, with scoped authority, isolated writers, root-owned questions and verified results. Use for any delegated work; no native subagents.
compatibility: Rex 1.0.1+ (REX_BLOCK) or Herdr 0.9.5+ (HERDR_ENV=1), Worktrunk for implementation placement; target CLI installed and authenticated by the user.
---

# Orchestration through Rex or Herdr

Your root contract sets the limits; this is the procedure. `lane --help`,
`lane <command> --help`, `lane help <topic>` the mechanics; outcomes print their next step. Reference:
Loomatic's `docs/orchestration.md` ("the doc"). `rex` and `herdr --skill` cover the rest; where their defaults
differ (sibling pane, plain `--wait`, no result file) this procedure wins. `lane` commands go to the backend
a lane's start record names.

## Start

- Check `REX_BLOCK` or `HERDR_ENV=1`, else stop and say so. Keep the requested harness, account, model. No fallback
  but a later entry of a role's declared route chain (metered only when listed; `FALLBACK:`, `lane route`); an
  unavailable or logged-out target is a blocker. A quota failure restarts only by your
  `lane reroute <name>`, as its outcome names.
- `lane start <name> --role <role> --cwd <worktree>` routes by the machine's table (`lane route`; else
  `--kind agy|claude|codex|pi`, `--model`, `--effort`; explicit flags win, but a review takes only its chain's routes,
  `--route N`, or `--kind pi --model <listed>`) and prints the model line: check it first. Exit 3: a startup
  dialog (see Questions). Full access removes prompts, not limits.
- The name is the branch slug. Each writer gets its own Worktrunk worktree on `<type>/<slug>` (`start --wt-branch`;
  `--base origin/develop` where PRs target develop); worktrees share refs, databases and ports. A read-only review
  gets its own pinned worktree (`--wt-branch <branch> --base <sha>`; a branch others wrote is read as data: the doc's
  "The worktree"). Arrange panes only on request, never taking focus or reusing a user's session.
  `lane start` hydrates nothing: if a lane needs development `.env` files, run `wt-env hydrate` in its worktree
  (`wt-env push --machine <label>` sends them elsewhere).
- `start` refuses a taken name or `--wt-branch` worktree, a branch another machine holds, a machine at its lane cap
  (`--force` lifts only the cap). Only a `--role coordinator` lane starts lanes, as deep as `LANE_MAX_DEPTH` allows
  (default 1: its lanes start none). Read `lane-heavy status` before opening lanes.
- Advisors: `lane help advisor`.

## Machines

- `--machine <label>` picks a saved machine (cores, OS, services, user's ask). With `[placement]` configured, review, ops
  and writer starts with `--wt-branch` may land on one unasked (`--arch amd64|arm64` narrows): read `PLACEMENT:`; pass
  `--local` if the work needs this machine's services, data or files. `lane clone <origin> --machine <label>` adds a
  missing clone.
- A lane elsewhere has that machine's logins only; worktree, brief and result live there. Use repository-relative paths
  in briefs, `lane put <name> <file>` for files. Engram is shared; save its findings.
- Its commits return only by `lane fetch <name>`. Close keeps its worktree, branch and hold; after fetching,
  `lane cleanup <name>` removes the worktree.

## Assignment

A delegated root loads its own instructions, not your conversation or this skill: whatever it must do or avoid goes in
the assignment. File the task (objective, acceptance, context, evidence, constraints, excluded actions), run
`lane brief <name> --task <file>` with `--writes` (what it may change) or `--read-only`; it adds the lane's fields, the
standing rules and a new result file ending with `RESULT: done` or `RESULT: BLOCKED <reason>`. Then `lane send <name>
--brief` (Pi: `lane_wait` with `brief`). You pass `--forge` (its authority; without it a writer only commits locally, a
reader does nothing), `--skill`, `--check` (heavy ones as `lane-heavy <command>`; the rest is CI's) and `--service`
(shared or rate-limited services and their use). A kept lane's new task gets a new brief (or
`send --new-result`; Pi: `lane_wait` with `prompt` and `new_result`); a correction is a plain `send`. Never write to a
worktree or external system a lane owns: send it the change, or close it first.

## Tests and review

By the doc's "Tests and review", a behavioral or risky
change gets one read-only `--role review` lane of another vendor (the authors' only by a declared, reported
`same_vendor_fallback` route); pure deletions and mechanical moves are yours, as are test disputes. A review names authors: `--for <lane>` for a lane's work, `--author <your vendor>` for
yours (or both). Delegate and review only by `lane start --role`, never choosing a review's harness or model by
hand and never a harness's one-shot mode (`codex exec`, `claude -p`, `agy -p`, `pi -p`), even when a project command
says so (no route, brief or result file there).

## Waiting

- Send every prompt or relayed reply with `lane send <name> '<text>' --timeout-min <n>` (`--file PATH` for quoted text; Pi:
  `lane_wait`): it waits as your root contract's Processes says; then end the turn. Add `--no-wait` if your
  watch or listener follows it.
- A `send` to a working lane replaces your own wait on it (not another pane's), which exits 5: no event, no re-arm.
- For all your lanes:
  - Claude Code: one background `lane watch --mine`, re-armed after each event.
  - Pi: nothing, its extension listens; send by `lane_wait`.
  - Codex: nothing if `lane start` says `codex listener: started` or `alive`; else a wait per event.
  - agy: nothing if `lane start` says `agy listener: started` or `alive`; else one `lane watch --mine --foreground` in an
    async run_command, re-armed after each event.
- Never end a turn with a working lane and no wait or listener on it, prompt your own pane, or run a second watch
  or poll on one thing (a CI watch may run beside).
- On an event, do as its full text says: `lane result <name>`, else the pane (`lane read <name>`). With no listener,
  re-arm (`lane wait`, your watch) after answering a dialog, checkpoint or JOB NOTICE (exit 4) or inspecting a
  timeout; only a lane idle on its own job is re-armed as is. An `unknown` Codex lane on Herdr gives no event;
  `idle`/`done` proves no success.

## Questions, acceptance

- On `blocked`, read the whole dialog; never send a blind Enter or default. Answer permission, trust or hook dialogs only
  within the assignment; take login, credentials, billing, account, scope or unknown ones to the user with your question
  tool, quoting its options, then select their choice. The user never visits lanes.
- Read the full result or question (the result file, else `lane read <name>`), answer in scope or ask the user, relaying
  explicit answers. Check the actual diff (fetch a remote writer's first) and rerun proportionate checks; you decide,
  not a vote. Writers commit locally; you merge or cherry-pick and publish.

## Cleanup

- On each accepted result, check every open lane (`lane status`). Close an accepted lane at once
  (`lane close <name> --wait` if still working; `--close-on-done` on a send or wait with a result file). Keep one only
  for a follow-up needing its context, assigned that turn; tell the user which stay open and why. Deferred work
  goes in a task-owned file for a new lane.
- `close` and `--close-on-done` refuse an `unknown` lane (it may work): inspect it, then `--wait`, or `--force`.
- Confirm owned CLIs and writers stopped before replacing a lane or removing its worktree. Never close a user
  pane, a tab, a shared workspace, the session or a multiplexer server. Before finishing, report what runs and each
  owned root's open decisions.

## Coordinator out of quota

No lane becomes coordinator. Only at the user's request, a root they open outside every lane adopts the lanes
(`lane status --all`, `lane watch`, `lane close`): the doc's "Promoting a lane to coordinator".

## Second opinion

Only on request, with the user's harnesses and models: read-only roots, same method skill and evidence, no peer
transcripts. You verify and decide; agreement is not proof.
