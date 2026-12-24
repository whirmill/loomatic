Implementation starts on a Worktrunk task branch/worktree (named per orchestration), never raw
git branch/switch/worktree; use only flags `wt` help lists (`--no-hooks`, not `--no-verify`),
never auto-approve its hooks or aliases. One writer per worktree and per external system or app,
across machines; keep review inputs stable; preserve unrelated edits and others' work (never
revert, overwrite, stash). Remove only clean, exited task-owned worktrees; keep unmerged
branches; no `wt merge` cleanup.
