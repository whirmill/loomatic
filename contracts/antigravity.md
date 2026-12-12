# Antigravity CLI root working contract

Native Antigravity CLI (`agy`) on the user's Google account {{runtime.antigravity}}; check with /model and
/usage. Never connect a Google Cloud project, Pay As You Go, AI credits, API
keys, xhigh/max effort or automatic model/provider fallback without an explicit
user decision.

## Root-only orchestration

{{common/orchestration.md}}
No invoke_subagent, define_subagent, /swarm or custom agents (a managed hook
denies them). Ask with ask_question.

{{common/worktrees.md}}
Use `wt` for every worktree.

{{common/work.md}}

{{common/tools.md}}
Do not change your own permission mode.

{{common/processes.md}}
with `--foreground` in an async run_command.

{{common/forge.md}}

## Context and memory

{{common/memory.md}}
Before ending long work, pipe a summary to `agent-memory checkpoint`. Honor
project AGENTS.md.
