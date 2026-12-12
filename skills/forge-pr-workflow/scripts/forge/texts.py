"""The help of every command."""
from __future__ import annotations


HELP = {
    "start": """\
start   Reuse issue N, or an open issue with exactly this title, or create it.
        Open issues are listed (at most 1000; more stops) and compared, never
        searched: search syntax in a title would miss it. If the repository
        links a Project (repository.projectsV2; owner and org Projects are
        never searched), add the issue and set its Status to the `start`
        status. A reused issue's body is left as it is. Use it when work
        on the issue begins; an issue planned for later uses track.""",
    "track": """\
track   Track an issue for later without declaring it in progress (a finding
        for a future milestone): reuse or create it as start does, with
        --milestone M (an open milestone; a reused issue is moved to it, its
        body left as it is), add it to the linked Project and set the
        `planned` status; without `planned` it is added without a Status. It
        never sets `start`, and an issue that already has a Status keeps it
        (move it with status). A missing Status option or milestone stops
        before anything is created.""",
    "status": """\
status  Move issue N to the Project status that [status].<step> maps, e.g.
        `status 12 planned` or `status 12 start`; comment on the issue only
        with --comment TEXT. An unconfigured step stops, and so does `done`,
        which belongs to the release. Already in that status: nothing is done
        (no comment either) and it says so. It needs a linked Project.""",
    "open": """\
open    Open a draft PR for the current branch, which must already be pushed
        to the owning remote, with a `Refs #N` (or `Closes #N`) line, and
        comment its link on the issue. An open PR for the branch is reused.
        PRs are not added to the Project.""",
    "ready": """\
ready   Run only after the user asked for review: mark the draft PR ready,
        move every issue it closes or refers to (`Refs #N`) to the `ready`
        status, and comment the PR link on them. With [tests] in the policy,
        first the test-authoring check (see config), which stops before
        anything changes.""",
    "finish": """\
finish  Run only after the user asked to finish this PR. In order, stopping at
        the first step that needs a human:
          1. the PR targets the default branch and its head equals --head; the
             default and feature worktrees are clean (untracked included);
             with --config-from-head, allowed only when the PR itself changes
             .agents/forge.toml (bootstrap of a new or changed policy), the
             policy is read from --head instead of the default branch (same
             repo and remote required; a head without [tests] keeps the
             default branch's [tests]); deleteBranchOnMerge stops unless
             --delete-branches; requested changes, a required review and
             conflicts stop; with [tests] in the policy in force, the
             test-authoring check (see config) stops too;
          2. mark the PR ready if it is a draft;
          3. checks on the head. Without `required_checks`: pending, failed,
             canceled or skipped stop; no checks at all stop unless
             --allow-no-checks records that the user accepted it. With
             `required_checks`: each listed check must be present and passing
             (missing, skipped or any other state stops, --allow-no-checks
             does not apply); any other check pending, failed or canceled
             stops; other skipped checks do not;
          4. merge with the configured or first allowed method (merge, squash,
             rebase) and --match-head-commit, then read back MERGED; with
             `merge_queue = true` it enqueues instead, and if the queue has not
             merged it yet it stops with "queued": rerun finish once it has;
          5. each closing issue must be closed: an open one is closed only when
             every checkbox in its body is checked; its Status -> `merged`;
          6. fast-forward the default worktree (never force or rebase) and
             verify it equals the remote;
          7. on each enabled saved machine (Rex hosts with an ssh://
             endpoint and Herdr machines, this machine's backend first, one
             per SSH target; `rex hosts` and `herdr machine list`, read every
             run; none is normal and
             prints nothing), in parallel over
             SSH (BatchMode, ConnectTimeout 5 s, bounded): find the checkouts
             of the same repository by normalized origin under that machine's
             $SOURCES_ROOT/*/* (default ~/Sources, see zsh env.zsh) and at
             this checkout's path if it exists there, and
             run `git-ff-default` on them (fast-forward only, on the default
             branch). One `Machine` line each, skipped with the reason when
             unreachable, disabled or without a checkout; never fatal. With a
             `[post_merge]` command, it then runs here (`PostMerge here` line)
             and on each machine (appended to its `Machine` line) in the
             first checkout at the merge. At timeout, the machine running the
             command sends SIGTERM to its process group, then SIGKILL if needed
             after 60 s of rollback grace. The remote watchdog requires `ps`
             and survives SSH disconnects, but not necessarily session-manager
             teardown. Explicitly detached descendants are outside its process
             group. Remote summaries show only status and the log path:
             ~/.cache/forge-task/post-merge-<sha12>.log; exit 75 reads as
             pending (steps left for an interactive run), a warning; never fatal;
          8. `wt remove --no-delete-branch <branch>` when the worktree is clean
             (with --delete-branches: `wt remove <branch>`, which deletes only a
             merged branch, and delete the remote branch in one push leased on
             --head, so a branch that moved past it is kept).
        An already merged PR with the same head resumes at step 5.""",
    "config": """\
Repository policy, optional: .agents/forge.toml on the owning remote's default
branch, read with `git show` after a fetch, whichever worktree runs the command
(`Config <remote>/<branch>@<sha12>`, or `Config defaults` when the file is not
there). A different copy in the worktree only prints a warning naming the keys
that change. The owning remote is `origin` unless that config names another,
whose default branch must agree. An unreachable remote stops; the worktree's
copy is never used instead, and a PR changes its own policy only with
finish --config-from-head.
  repo = "owner/name"      # default: parsed from the owning remote's URL
  remote = "origin"        # owning remote (issues, PRs, Project)
  merge_method = "merge"   # merge, squash or rebase, allowed by the repository
  merge_author = "git"     # merge commit author email = this checkout's user.email
                           # (not the account's primary email); unset: GitHub's
  project = "Title"        # only when the repository links several Projects
  merge_queue = false      # true when the default branch requires a merge queue
  required_checks = ["required-checks-pr"]
                           # check names finish requires on the head; then
                           # skipped checks not listed here do not block. Unset:
                           # every check must pass. Not read from the rulesets:
                           # keep it equal to the default branch's required
                           # status checks.
  [status]                 # Project Status option names per step
  planned = "Backlog"      # track; unset: track adds the issue without a Status
  start = "In progress"    # default; `ready` unset means no change at ready
  ready = "Review"
  merged = "Done"          # e.g. "Da rilasciare" when merge is not release
                           # further keys are steps for `status`; never `done`
  [post_merge]             # after finish's fast-forwards: run in the checkout
  command = "make sync"    # here and on each saved machine (zsh -lc
  timeout = 900            # there), seconds per machine, at most 3600
  [tests]                  # opt-in: independent test authoring (ready, finish)
  policy = "required"      # the only value; remove [tests] to turn it off
  test_paths = ["tests/**", "**/conftest.py"]
                           # test files, fixtures, fakes (required)
  doc_paths = ["docs/**", "README.md"]
                           # documentation (default none)
                           # Patterns match the whole repository-relative
                           # path: `*` and `?` within a directory, `**`
                           # across directories (`**/` also none).
With [tests], ready and finish (before merging; an already merged PR resumes
without it) refuse unless the PR body has one "## Test authoring" section:
either `Mode: independent` or `Mode: post-impl` with `Author:` (the test-author
lane and its harness/model), `Vendor: <implementer> -> <author>` (anthropic,
google, openai; the same vendor twice also needs `Same-vendor-approval:`) and
`Kill-check:` (the command: fails on the base by assertion, passes on the
head; post-impl: the mutation it kills), and at least one changed file
matches test_paths; or one `Exemption:` with its proof:
docs-only (every changed file matches doc_paths), test-only (every changed
file matches test_paths), pure-refactor (no changed file matches test_paths;
`Tests:` the unchanged suite run), config-or-pin (`Reason:`), emergency
(`Reason:`, `Follow-up: #N`) or lone-root (`Kill-check:`, `Review:` the
cross-model or human review; a lone root is a root session that cannot start
a lane, with no REX_BLOCK and no HERDR_ENV=1, never a coordinator that could
delegate). Placeholders (pending, TBD, <...>, dashes, blank or backtick-wrapped
blank values) do not count. In every case no commit of the PR may change both
test_paths and other files; a merge commit counts with the files its own
resolution changes (those differing from every parent). The files come from
`git diff` of the PR head against its merge
base with the PR's base branch, fetched from the owning remote (never the
API's capped list). Who wrote a commit is not checked: one git identity
serves every lane, so that stays the coordinator's diff check.""",
}
