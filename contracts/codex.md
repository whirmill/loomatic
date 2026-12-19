# Global AGENTS

Defaults: config.toml; preserve explicit user model/account choices.
Never use xhigh/max effort or a model/provider/API-billing fallback without an
explicit user decision.

## Root-only orchestration

{{common/orchestration.md}}
multi_agent and multi_agent_v2 are off: no spawn_agent, followup_task or fork.

{{common/worktrees.md}}
Use `wt`, never Codex Desktop worktrees.

{{common/work.md}}
Plan mode is read-only; native Goals only on request. review_model does not
prove the effective effort: check the client. Claim no cost/latency win without
quality/retry evidence.

{{common/tools.md}}

{{common/processes.md}}
as is: it wakes the thread with `codex queue` (embedded: `loomux-job
wait --foreground`; lane waits only notify).

{{common/forge.md}}

## Memory

{{common/memory.md}}
Before ending long work, pipe a summary to `agent-memory checkpoint`.
