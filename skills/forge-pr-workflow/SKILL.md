---
name: forge-pr-workflow
description: Track implementation through an issue and a draft PR on GitHub (gh) or merge request on GitLab (glab), and inspect, summarize or review PRs/MRs, checks, pipelines and CI. Use for any GitHub or GitLab issue/PR/MR/Project work.
---

# GitHub and GitLab work

Authority is the global GitHub/GitLab paragraph; this skill adds judgement.
Reads and reviews authorize no posting. "PR" includes a GitLab MR.

## Start or resume

- The owning remote holds issues and PRs; other remotes are push-only mirrors
  whose policy is the repository's instructions, else push only on request. Target the owner explicitly (`-R`).
- Read open issues and PRs first and reuse matching work; a card status is not
  a lock. Questions and analysis need no artifacts.
- Use a Project/board only when the repository links or names it; never search,
  create or change owner/org Projects.

## Lifecycle (GitHub)

`forge-task` is a command on PATH (the git component's); `forge-task <command>
--help` has the mechanics, stop conditions and config. The policy is
`.agents/forge.toml` on the owning remote's default branch, from any worktree
(its `Config` line).
With `.agents/forge.toml` or a linked Project, issues are created only by
`forge-task start`/`track` and closed only by a merge or forge-task, never
plain `gh issue create`/`close`; `open` marks the start, `finish` into the
default branch stops on Project drift (`forge-task audit`).

1. Issue first: outcome, acceptance criteria as checkboxes, known blockers.
   When work begins, `forge-task start --title T --body-file F` (or
   `--issue N`) sets the `start` status. An issue for later (a finding for a
   future milestone) uses `track` instead: `planned` status, optional
   `--milestone`, never in progress. `forge-task status <issue> <step>` moves
   an issue between configured steps (never `done`, the release's).
2. Work on a dedicated branch; push with `git-publish-workflow`.
3. At the first coherent commit, `forge-task open --issue N --title T
   --body-file F`; `--closes` only when the merge completes the issue (a
   stacked PR's issue closes by hand after checking the integration). Its
   base is the `develop` branch when the policy sets one (`--base` overrides).
4. Keep the PR text current (keep others' text); comment decisions, scope
   changes, blockers and verification on the PR and issue. The PR body has
   one `Test:` line naming the test that fails without the change, or
   `Test: none (<reason>)` for docs-only, config or a pure deletion; replaced
   or merged tests of a kept behavior add one recorded mutation per behavior
   (the mutation, the command, the failing assertion).
5. When complete and locally green, report readiness and stop. Only on
   explicit user request run `forge-task ready <pr>`: it marks the PR ready
   and moves its issues to the review status (costly CI may start).
6. Then read checks and reviews on the head: pending, failed, skipped, canceled
   and not-run are not passing. Exception: when `.agents/forge.toml` lists
   `required_checks`, those must pass and other skipped checks (path-filtered
   CI) do not block. A repository whose path-filtered workflows must not be
   skipped by GitHub's merge button lists them as `[[expected_jobs]]`
   (`workflow`, `jobs`, `paths`): `finish` then computes the changed paths
   and requires each affected entry's jobs to have passed on the head's own
   runs (`config --help`). Fix in-scope failures, refresh evidence.

Merge, mirror pushes, approvals, review requests or dismissal and thread
resolution need separate authority; `finish-pr` grants it for one PR, using
`forge-task finish` (it also fast-forwards the default branch's checkouts on the saved machines, Rex hosts and
Herdr machines (this machine's backend first), and runs the repository's `[post_merge]` command there (through
that machine's own forge-task) and here, never fatal; with `[post_merge.packages]` it prints, when the merge
changes a listed package path, the install command to run on each machine it synced; with `[post_merge.skip]` it
skips a machine whose own record names a listed value, with that reason; `--help` lists every step).
A repository may set `develop` in its policy: feature PRs then merge into that
branch (`finish` requires no check but stops on a pending or failed one, closes
no issue, syncs no machine) and each batch or stage reaches the default branch
with one promotion PR, opened by hand (`gh pr create --base <default> --head
develop`) and finished as any PR into the default branch, keeping develop's
worktree and branch (`--delete-branches` or `deleteBranchOnMerge` stops it).
After that merge `finish` fast-forwards develop (remote, then its clean
worktree) to the merge commit, never rewriting or recreating it; when its
`Develop` line prints a manual step, do it before the next promotion PR.
`forge-task` drops gh's agent hint (`gh event listen`) from the gh output it passes through. In a delegated lane
(`LOOMATIC_LANE`), `ready` and `finish` refuse unless the lane was granted
`forge-ready`/`forge-finish`; ask the coordinator instead of working around it.

## GitLab

No script: `glab issue create --title --description-file --yes`, `glab mr
create --draft --title --description-file --source-branch --target-branch
--yes` (never `--fill`), `glab mr update <iid> --ready`, `glab mr merge <iid>
--sha <sha> --auto-merge=false`, closing links from `glab api
projects/:id/merge_requests/<iid>/closes_issues`. Use the remote's host,
`glab auth status` (never `--show-token` or login), `--output json`.

## Reviews and CI triage

`gh pr view/checks`, `gh pr diff --name-only` (then `gh pr diff` piped to a
bounded read of the paths you need), `gh run view --log-failed | tail -n 200`,
`gh api` with `--jq`; `glab mr view/diff`, `glab ci get`, `glab ci trace | tail
-n 200`. Bound every log and diff. Wait with one bounded watch, never
watch plus polling: inside Rex or Herdr launch it via `loomux-job run` (e.g.
`loomux-job run ci-pr-<n> -- timeout 30m gh pr checks <n> --watch --fail-fast`)
and wait on it as your root contract's Processes paragraph says; outside
Rex/Herdr run `timeout 30m gh pr checks <n> --watch --fail-fast`.
Independent review: a fresh read-only delegated root (Rex or Herdr); post only when asked.
An access error proves neither absence nor a plan limit; never bypass controls
or buy anything.
