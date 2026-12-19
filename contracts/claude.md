# Claude Code root working contract

Native Claude Code on the user's Claude subscription, {{runtime.claude}}; check with
/model and /status. Never enable API billing, fast mode, extra usage, xhigh/max
effort or automatic model/provider fallback without an explicit user decision.

## Root-only orchestration

{{common/orchestration.md}}
The managed baseline denies Agent; no custom subagent profiles or fork
delegation. Ask with AskUserQuestion.

{{common/worktrees.md}}
Use `wt`, or `--worktree`/`EnterWorktree` (hooks route them through `wt`), never
`.claude/worktrees`.

{{common/work.md}}

{{common/tools.md}}
Do not change your own permission mode.

{{common/processes.md}}
as its own `run_in_background` command (`--foreground` is implied); a hook denies
any other background launch.

{{common/forge.md}}

## Context and memory

{{common/memory.md}}
Native compaction stays on; its summaries become checkpoints. Honor project
CLAUDE.md and AGENTS.md.
