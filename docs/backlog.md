# Backlog: initiatives to evaluate

Ideas with evidence, not decisions. Pick one up as a normal issue and PR when it
becomes worth it. The deferred Codex storage move has its own note:
[codex-storage-portability-todo.md](codex-storage-portability-todo.md).

## Worktree dependencies for worktrees made by hand

`wt-hydrate` (worktrunk component, `~/.local/bin`) already hydrates a worktree
explicitly: it copies the gitignored files a source worktree's
`.worktreeinclude` selects (`wt step copy-ignored --require-include`, never
secrets or virtual environments), then runs the locked install of the lockfiles
at the worktree root (`pnpm install --frozen-lockfile`, `npm ci`, `yarn install
--immutable`, `uv sync --locked`), in one heavy slot. `lane start --wt-branch`
makes the worktree with `wt switch --no-hooks` and never hydrates it, since many
lanes starting at once would all install at once: the lane runs `lane-heavy
wt-hydrate` when its task needs the dependencies
([orchestration](orchestration.md#hydrating-dependencies)).

Left to evaluate: a user-level `pre-start` or `post-start` hook in the managed
`~/.config/worktrunk/config.toml` that runs `wt-hydrate` for worktrees created by
hand or by Codex Desktop, which start without dependencies (about half of one pnpm
project's worktrees had no `node_modules`, so its husky `pre-push` failed until an
install ran), scoped to every repository or to `[projects."github.com/<owner>/<repo>"]`
entries.

## Re-measuring harness context

The 2026-10-24 measurement of what each harness loads per session is applied:
Pi's web tools load on request (`dotfiles/pi/.pi/agent/web-search.json`), Claude Code's
claude.ai skills are user-invocable only and its connectors off per launch
([lean context](claude-code.md#lean-context)), Codex runs with plugins and apps
off (`features.plugins = false`, `features.apps = false`,
[Codex](codex.md)), the four root contracts are rendered from `contracts/`
under 6,400 bytes each (`contractBudget` in `tests/repo/root_contracts_test.go`), and the
skill descriptions every session loads have a budget per harness in
`tests/repo/skill_sizes_test.go`. Hooks are cheap (Worktrunk and Herdr hooks about
50 ms per event; the Engram recall about 200 ms once per session, about 4 KB).

To re-measure, compare instruction file sizes, the description sums
(`go test -v -run TestTheDescriptionSumsPerHarness ./tests/repo` logs them), Pi extension tool definitions
(loaded through the Pi SDK as `installer/checks/check_pi_runtime.mjs` does) and
`codex plugin list`.

## Herdr upstream request: program status for non-agent panes

Drafted for Herdr, not filed (filing is the user's); it would close the `program-status` row of
[loomux.md's capability table](loomux.md#capability-differences):

> **Program status for non-agent panes and child tasks.** Herdr shows lifecycle state only for panes it
> knows as agents (`pane.report_agent` accepts only the integration agent IDs; an unknown `agent` is
> ignored). Background jobs and services run in ordinary panes, so their state (running, done, failed)
> appears nowhere in the sidebar, and an agent's own background work (a test run, a wait on another
> agent) has no place either. Please consider (1) a `pane.report_status` method (or OSC sequence) any
> program can call with `state` (`working`, `done`, `error`, `idle`, `blocked`), an `app` label and a
> short message, shown in the sidebar and the tab like an agent's state, with notifications on
> `done`/`error` following the agent rules; and (2) child records keyed by `id` (title, state) under a
> pane, for an agent's background tasks. Today we approximate (1) with the tab label, a pane metadata
> title and `notification show`, and (2) with one `$token` line in the agent row.
