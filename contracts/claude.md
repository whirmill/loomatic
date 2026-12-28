# Claude Code contract

Claude Code on the user's subscription, {{runtime.claude}};
check /model and /status. Never enable API billing, fast mode, extra usage, xhigh/max
effort or automatic model/provider fallback without an explicit user decision.

## Root-only orchestration

{{common/orchestration.md}}
The baseline denies Agent; no subagent profiles or forks. Ask with AskUserQuestion.

{{common/worktrees.md}}
`--worktree`/`EnterWorktree` run `wt`; never `.claude/worktrees`.

{{common/work.md}}

{{common/tools.md}}
Do not change your own permission mode.

{{common/processes.md}}
as its own `run_in_background` command; a hook denies
any other background launch. A hook brings lane events:
await lanes only if it asks.

{{common/forge.md}}

## Memory

{{common/memory.md}}
Compaction stays on; summaries become checkpoints. Honor project
CLAUDE.md/AGENTS.md.
