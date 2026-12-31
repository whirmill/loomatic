package forgetask

// The help texts (first generated from the retired Python forge-task's).

// usageDoc is forge_task.py's module docstring, the top of the help.
const usageDoc = `Mechanical GitHub task steps: issue and Project status, draft PR, verified finish.

  forge-task start  [--issue N | --title T --body-file F]
  forge-task track  [--issue N | --title T --body-file F] [--milestone M]
  forge-task status <issue> <step> [--comment TEXT]
  forge-task open   --issue N --title T --body-file F [--closes] [--base BRANCH]
  forge-task ready  <pr>
  forge-task audit  [--pr N]
  forge-task finish <pr> --head <sha> [--delete-branches] [--allow-no-checks] [--config-from-head]
                    [--archive-env | --discard-env]

Every command first prints ` + "`" + `Config <remote>/<branch>@<sha12>` + "`" + `: the policy read
from the owning remote's default branch, never from the current worktree.
Exit 0 when done; 1 with a "needs a human" message on stderr; 2 on bad usage.
It never forces, resets, rebases or changes repository settings.
`

// helpTexts is texts.HELP, in its order.
var helpTexts = []struct{ name, text string }{
	{`start`, `start   Reuse issue N, or an open issue with exactly this title, or create it.
        Open issues are listed (at most 1000; more stops) and compared, never
        searched: search syntax in a title would miss it. If the repository
        links a Project (repository.projectsV2; owner and org Projects are
        never searched), add the issue and set its Status to the ` + "`" + `start` + "`" + `
        status. A reused issue's body is left as it is. Use it when work
        on the issue begins; an issue planned for later uses track.`},
	{`track`, `track   Track an issue for later without declaring it in progress (a finding
        for a future milestone): reuse or create it as start does, with
        --milestone M (an open milestone; a reused issue is moved to it, its
        body left as it is), add it to the linked Project and set the
        ` + "`" + `planned` + "`" + ` status; without ` + "`" + `planned` + "`" + ` it is added without a Status. It
        never sets ` + "`" + `start` + "`" + `, and an issue that already has a Status keeps it
        (move it with status). A missing Status option or milestone stops
        before anything is created.`},
	{`status`, `status  Move issue N to the Project status that [status].<step> maps, e.g.
        ` + "`" + `status 12 planned` + "`" + ` or ` + "`" + `status 12 start` + "`" + `; comment on the issue only
        with --comment TEXT. An unconfigured step stops, and so does ` + "`" + `done` + "`" + `,
        which belongs to the release. Already in that status: nothing is done
        (no comment either) and it says so. It needs a linked Project.`},
	{`open`, `open    Open a draft PR for the current branch, which must already be pushed
        to the owning remote, and comment its link on the issue. The body's first
        line is ` + "`" + `Refs #N` + "`" + ` (or ` + "`" + `Closes #N` + "`" + `), then a blank line and --body-file;
        nothing is added when its first line is already exactly that. An open
        PR for the branch is reused.
        The base is --base, else the configured ` + "`" + `develop` + "`" + ` branch, else the
        default branch (a develop -> default promotion PR is opened by hand).
        PRs are not added to the Project; the issue is: when open creates or
        reuses the PR, it adds issue N to the linked Project if missing and
        sets the ` + "`" + `start` + "`" + ` status when N has no Status or the ` + "`" + `planned` + "`" + ` one
        (any other Status is kept; move it with status). The Status option is
        checked before the PR is created; a closed issue keeps its Status, and
        a failure to set it is reported in its line (rerun open).`},
	{`ready`, `ready   Run only after the user asked for review: mark the draft PR ready,
        move the issues it links to the ` + "`" + `ready` + "`" + ` status and comment the
        PR link on them. Into the configured ` + "`" + `develop` + "`" + ` branch the
        issues are those GitHub lists as closing and those the body's link
        lines name, read as finish reads them (see finish); into any other,
        those GitHub lists as closing and every ` + "`" + `Refs #N` + "`" + ` in the body.`},
	{`audit`, `audit   Read-only: the drift between the issues and the linked Project. Each
        open issue (at most 1000; more stops) must be on the Project with a
        Status; no closed issue may have the Status of ` + "`" + `planned` + "`" + `, ` + "`" + `start` + "`" + `,
        ` + "`" + `ready` + "`" + ` or ` + "`" + `integrated` + "`" + ` (before ` + "`" + `merged` + "`" + `,
        unless it is merged's own); with --pr N, each issue PR N closes (into
        the develop branch: each it links, as finish reads them) must be on
        the Project. Each drift is
        printed with its repair command (track or status) and exits 1; none
        prints one ` + "`" + `Audit` + "`" + ` line. All the Project's items are read (paginated).
        Without a linked Project there is nothing to audit. finish runs it
        first into the default branch: on every PR, or with a ` + "`" + `develop` + "`" + `
        policy on the promotion PR only.`},
	{`finish`, `finish  Run only after the user asked to finish this PR. In order, stopping at
        the first step that needs a human:
          1. the PR targets the default branch (or the configured ` + "`" + `develop` + "`" + `
             branch, see below) and its head equals --head; the
             default and feature worktrees are clean (untracked included);
             with --config-from-head, allowed only when the PR itself changes
             .agents/forge.toml (bootstrap of a new or changed policy), the
             policy is read from --head instead of the default branch (same
             repo and remote required); deleteBranchOnMerge stops unless
             --delete-branches; requested changes, a required review and
             conflicts stop; then audit --pr on the PR itself (without a
             linked Project, nothing): any drift stops before anything is
             changed (repair it, then rerun finish). With a ` + "`" + `develop` + "`" + ` policy
             only the promotion PR is audited (see below);
          2. mark the PR ready if it is a draft;
          3. checks on the head. Without ` + "`" + `required_checks` + "`" + `: pending, failed,
             canceled or skipped stop; no checks at all stop unless
             --allow-no-checks records that the user accepted it. With
             ` + "`" + `required_checks` + "`" + `: each listed check must be present and passing
             (missing, skipped or any other state stops, --allow-no-checks
             does not apply); any other check pending, failed or canceled
             stops; other skipped checks do not. With ` + "`" + `[[expected_jobs]]` + "`" + `
             (see config): the changed paths between the merge base and the
             head (git diff --no-renames, after a fetch of the base) select the
             entries whose ` + "`" + `paths` + "`" + ` match; each of their jobs must have
             succeeded in the newest pull_request run of their workflow on the
             head (gh api actions/runs and its jobs, paginated, latest
             attempt). A missing, skipped, pending or unsuccessful job, a run of
             another head, a head without the current base tip and an
             undeterminable affected set (a failed diff or API call, a
             truncated listing) stop; one ` + "`" + `Jobs` + "`" + ` line names the runs read;
          4. merge with the configured or first allowed method (merge, squash,
             rebase) and --match-head-commit, then read back MERGED; with
             ` + "`" + `merge_queue = true` + "`" + ` it enqueues instead, and if the queue has not
             merged it yet it stops with "queued": rerun finish once it has;
          5. each closing issue must be closed: an open one is closed only when
             every checkbox in its body is checked; its Status -> ` + "`" + `merged` + "`" + `;
          6. fast-forward the default worktree (never force or rebase) and
             verify it equals the remote;
          7. on each enabled saved machine (Rex hosts with an ssh://
             endpoint and Herdr machines, this machine's backend first, one
             per SSH target; ` + "`" + `rex hosts` + "`" + ` and ` + "`" + `herdr machine list` + "`" + `, read every
             run; none is normal and
             prints nothing), in parallel over
             SSH (BatchMode, ConnectTimeout 5 s, bounded): find the checkouts
             of the same repository by normalized origin under that machine's
             $SOURCES_ROOT at the origin's depth (default ~/Sources, see zsh
             env.zsh; */* for host/owner/repo, */*/* for a GitLab subgroup's
             host/group/subgroup/repo, never inside another checkout) and at
             this checkout's path if it exists there, and
             run ` + "`" + `git-ff-default` + "`" + ` on them (fast-forward only, on the default
             branch). One ` + "`" + `Machine` + "`" + ` line each, skipped with the reason when
             unreachable, disabled or without a checkout; never fatal. With a
             ` + "`" + `[post_merge]` + "`" + ` command, it then runs here (` + "`" + `PostMerge here` + "`" + ` line)
             and on each machine (appended to its ` + "`" + `Machine` + "`" + ` line) in the
             first checkout at the merge. At timeout, the machine running the
             command sends SIGTERM to its process group, then SIGKILL if needed
             after 60 s of cleanup grace. The remote watchdog (that machine's
             own forge-task) requires ` + "`" + `ps` + "`" + ` and survives SSH disconnects, but
             not necessarily session-manager teardown. Explicitly detached
             descendants are outside its process group. A machine whose
             forge-task is missing or lacks the watchdog is reported, not synced.
             Remote summaries show only status and the log path:
             ~/.cache/forge-task/post-merge-<sha12>.log; exit 75 reads as
             pending (steps left for an interactive run), a warning; never fatal.
             With ` + "`" + `[post_merge.packages]` + "`" + `, when the merge (its first parent to
             the merge commit, no rename detection) changes a listed path:
             ` + "`" + `Packages` + "`" + ` lines with the install command for here and each
             machine the loop synced (in its checkout; printed, never run), and
             ` + "`" + `none` + "`" + ` with the reason for each machine it skipped.
             With ` + "`" + `[post_merge.skip]` + "`" + `, a machine whose own record (a JSON file
             under its home, read with a plain sh first) names one of its
             values is skipped with that reason: no fast-forward, post-merge
             command or package command. A record over 64 KiB, not UTF-8 or
             not a JSON object never skips;
          8. ` + "`" + `wt remove --no-delete-branch <branch>` + "`" + ` when the worktree is clean
             (with --delete-branches: ` + "`" + `wt remove <branch>` + "`" + `, which deletes only a
             merged branch, and delete the remote branch in one push leased on
             --head, so a branch that moved past it is kept). A worktree whose
             gitignored .env files (wt-env's selection, staging and production
             included) differ from the primary checkout's and are not archived
             is kept: --archive-env archives them first (` + "`" + `wt-env archive` + "`" + `, to
             ~/.local/state/loomatic/env-pending; staging or production ones
             are never archived and still stop), --discard-env removes it
             anyway; key names only, never values. Step 1 already stops on
             them, before the merge.
        An already merged PR with the same head resumes at step 5.
        A PR into the configured ` + "`" + `develop` + "`" + ` branch: step 1 as above (a clean
        develop worktree too, when one exists); step 3 needs no check and
        ignores required_checks and expected_jobs, but any check pending,
        failed or canceled stops; step 4 merges directly (no merge queue); steps 5 to 7 are
        replaced by a fast-forward of the local develop worktree (or a fetch
        of <remote>/develop): no issue is closed and no machine or post_merge
        runs, since the default branch has not changed. With [status]
        ` + "`" + `integrated` + "`" + ` (see config), each open issue the PR links takes that
        Status: those GitHub lists as closing and those its link lines name
        (GitHub lists none on such a base). A link line is a whole line
        ` + "`" + `Refs #N` + "`" + ` or ` + "`" + `Closes #N` + "`" + ` (or close, closed, fix, fixes, fixed,
        resolve, resolves, resolved; any case), not indented, nothing else on
        it, read as the body's first line or in the run of such lines that ends
        it. That ending run is skipped when any line before it starts a fence
        or holds a comment or <pre> opener, closed or not. A link written
        anywhere else is not read: put it on the first line, or set that Status
        by hand. A failure is reported in its line, never fatal. The change
        reaches the default branch
        with the stage's promotion PR (develop -> default branch), finished
        as any PR into the default branch except that the long-lived develop
        branch survives it: --delete-branches and deleteBranchOnMerge stop
        before the merge, and step 8 keeps its worktree and branch. After
        step 6 it brings develop up to the promotion merge, so the next
        promotion's head contains the default branch's tip: a push
        only when it fast-forwards <remote>/develop, leased to the tip it
        read (never a rewrite; a develop moved or deleted since is refused),
        then a fast-forward of the local develop worktree when clean. A
        develop that moved, a refused push, or a worktree not clean or no
        longer on develop is left as it is, with the manual step in the
        Develop line, never fatal.`},
	{`config`, `Repository policy, optional: .agents/forge.toml on the owning remote's default
branch, read with ` + "`" + `git show` + "`" + ` after a fetch, whichever worktree runs the command
(` + "`" + `Config <remote>/<branch>@<sha12>` + "`" + `, or ` + "`" + `Config defaults` + "`" + ` when the file is not
there). A different copy in the worktree only prints a warning naming the keys
that change. The owning remote is ` + "`" + `origin` + "`" + ` unless that config names another,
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
  develop = "develop"      # opt-in: feature PRs target this long-lived branch
                           # (open's base; finish merges them with no check
                           # required, no issue closing and no machine sync)
                           # and reach the default branch with one promotion
                           # PR per batch, opened by hand
  required_checks = ["required-checks-pr"]
                           # check names finish requires on the head; then
                           # skipped checks not listed here do not block. Unset:
                           # every check must pass. Not read from the rulesets:
                           # keep it equal to the default branch's required
                           # status checks.
  [[expected_jobs]]        # opt-in, one table per path-filtered workflow
  workflow = ".github/workflows/unit.yml"
  jobs = ["test (1)", "test (2)"]
  paths = ["src/**", "!src/**.md"]
                           # GitHub's merge button does not wait for a
                           # path-filtered check that failed or never ran, so
                           # finish (into the default branch) verifies it: when
                           # a changed path matches ` + "`" + `paths` + "`" + `, every job (named as
                           # the run's jobs listing names it, one per matrix
                           # instance) must have passed on the head; an
                           # unaffected entry's absent jobs do not block.
                           # paths: GitHub ` + "`" + `paths` + "`" + ` syntax (*, **, ? and + after a
                           # character, [a-z0-9] classes, \ escapes, ordered !
                           # negations), kept equal to the workflow's
                           # on.pull_request.paths. Unset: finish reads no run.
  [status]                 # Project Status option names per step
  planned = "Backlog"      # track; unset: track adds the issue without a Status
  start = "In progress"    # default; ` + "`" + `ready` + "`" + ` unset means no change at ready
  ready = "Review"
  merged = "Done"          # an issue the merge into the default branch closes
  integrated = "Ready to release"
                           # finish into ` + "`" + `develop` + "`" + `: each open issue the PR closes
                           # or refers to; unset: no change
                           # further keys are steps for ` + "`" + `status` + "`" + `; never ` + "`" + `done` + "`" + `
  [post_merge]             # after finish's fast-forwards: run in the checkout
  command = "make sync"    # here and on each saved machine (zsh -lc
  timeout = 900            # there), seconds per machine, at most 3600
  [post_merge.packages]    # opt-in, for a sync that installs no packages
  paths = ["Brewfile", "pkgs/*/package-lock.json"]
  command = "make install" # printed, never run, for each machine the loop
                           # synced when the merge changes a listed path
                           # (GitHub ` + "`" + `paths` + "`" + ` syntax, as expected_jobs);
                           # unset: no notice
  [post_merge.skip]        # opt-in: machines the loop skips by their record
  file = "~/.local/state/app/record.json"  # a JSON object under the home
  key = "profile"          # skipped when file's key is one of values,
  values = ["access-only"] # with that reason; unset: none skipped`},
}
