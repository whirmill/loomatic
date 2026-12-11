Implementation starts on a Worktrunk task branch/worktree (named per
orchestration), never raw git branch/switch/worktree; read `wt` help
first, use only flags it lists (`--no-hooks`, not `--no-verify`) and
never auto-approve its hooks or aliases. One writer per worktree and per
external system or app, across machines; keep review inputs stable; preserve
unrelated edits and others' work (never revert, overwrite or stash them).
Remove only clean task-owned worktrees whose processes exited; keep unmerged
branches; no `wt merge` cleanup.
