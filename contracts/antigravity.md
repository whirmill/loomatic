# Antigravity CLI contract

Antigravity CLI (`agy`) on the user's Google account {{runtime.antigravity}}; check /model and
/usage. Never connect a Google Cloud project, Pay As You Go, AI credits, API
keys, xhigh/max effort or automatic model/provider fallback without an explicit
user decision.

## Root-only orchestration

{{common/orchestration.md}}
No invoke_subagent, define_subagent, /swarm or custom agents.
Ask with ask_question.

{{common/worktrees.md}}
Use `wt` for every worktree.

{{common/work.md}}

{{common/tools.md}}
Do not change your own permission mode.

{{common/processes.md}}
with `--foreground` in an async run_command. For your lanes arm nothing if `lane start` says
`agy listener: started` or `alive`, else `lane watch --mine --foreground`.

{{common/forge.md}}

## Memory

{{common/memory.md}}
Before ending long work, pipe a summary to `loomem checkpoint`. Honor
project AGENTS.md.
