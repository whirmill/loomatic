---
name: forge-pr-workflow
description: Track implementation through an issue and a draft PR on GitHub (gh) or merge request on GitLab (glab), and inspect, summarize or review PRs/MRs, checks, pipelines and CI. Use for any GitHub or GitLab issue/PR/MR work.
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

`FT=<skill-dir>/scripts/forge_task.py`; `python3 $FT <command> --help` has the
mechanics, stop conditions and config. The policy is `.agents/forge.toml` on
the owning remote's default branch, from any worktree (its `Config` line).

1. Issue first: outcome, acceptance criteria as checkboxes, known blockers.
   When work begins, `python3 $FT start --title T --body-file F` (or
   `--issue N`) sets the `start` status. An issue for later (a finding for a
   future milestone) uses `track` instead: `planned` status, optional
   `--milestone`, never in progress. `python3 $FT status <issue> <step>` moves
   an issue between configured steps (never `done`, the release's).
2. Work on a dedicated branch; push with `git-publish-workflow`.
3. At the first coherent commit, `python3 $FT open --issue N --title T
   --body-file F`; `--closes` only when the merge completes the issue (a
   stacked PR's issue closes by hand after checking the integration).
4. Keep the PR text current (keep others' text); comment decisions, scope
   changes, blockers and verification on the PR and issue. A behavioral change
   keeps a `## Test authoring` section: `Mode: independent` (test author first)
   or `post-impl` (net-new interfaces) with `Author:` (lane, harness/model),
   `Vendor: <implementer> -> <author>` and `Kill-check:`; or one declared
   `Exemption:` (docs-only, test-only, config-or-pin, pure-refactor,
   emergency with a follow-up issue, lone-root with an independent review;
   a lone root is a root session that cannot start a lane, with no
   `REX_BLOCK` and no `HERDR_ENV=1`, never a coordinator that could delegate).
   Where `.agents/forge.toml` has `[tests]`, `ready` and `finish` check it
   against the PR's commits (`python3 $FT finish --help`, config).
5. When complete and locally green, report readiness and stop. Only on
   explicit user request run `python3 $FT ready <pr>`: it marks the PR ready
   and moves its issues to the review status (costly CI may start).
6. Then read checks and reviews on the head: pending, failed, skipped, canceled
   and not-run are not passing. Exception: when `.agents/forge.toml` lists
   `required_checks`, those must pass and other skipped checks (path-filtered
   CI) do not block. Fix in-scope failures, refresh evidence.

Merge, mirror pushes, approvals, review requests or dismissal and thread
resolution need separate authority; `finish-pr` grants it for one PR, using
`python3 $FT finish` (it also fast-forwards the default branch's checkouts on
the saved machines, Rex hosts and Herdr machines (this machine's backend first), and runs the repository's
`[post_merge]` command there and here, never fatal; `--help` lists every step). `$FT` drops gh's agent
hint (`gh event listen`) from the gh output it passes through. In a delegated lane
(`LOOMATIC_LANE`), `ready` and `finish` refuse unless the lane was granted
`forge-ready`/`forge-finish` (under a delegated grant, only while it stands);
ask the coordinator instead of working around it. Deleting a merged branch
needs `delete-merged`; any other deletion, `push-force`.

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
watch plus polling: inside Rex or Herdr launch it via `mux-job run` (e.g.
`mux-job run ci-pr-<n> -- timeout 30m gh pr checks <n> --watch --fail-fast`)
and wait on it as your root contract's Processes paragraph says; outside
Rex/Herdr run `timeout 30m gh pr checks <n> --watch --fail-fast`.
Independent review: a fresh read-only delegated root (Rex or Herdr); post only when asked.
An access error proves neither absence nor a plan limit; never bypass controls
or buy anything.
