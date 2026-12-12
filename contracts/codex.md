# Global AGENTS

Model and effort defaults live in config.toml; preserve explicit user
model/account choices. Never use xhigh/max effort or a model/provider/API-billing
fallback without an explicit user decision.

## Root-only orchestration

{{common/orchestration.md}}
Native multi_agent and multi_agent_v2 are off: never fall back to spawn_agent,
followup_task or forked delegation.

{{common/worktrees.md}}
Use `wt`, never Codex Desktop worktrees.

{{common/work.md}}
Plan mode is read-only; native Goals only on request. review_model does not
prove the effective effort: check the client. Claim no cost or latency savings
without paired quality and retry evidence.

{{common/tools.md}}

{{common/processes.md}}
as is: it detaches and wakes the thread with `codex queue` (embedded
Codex: `mux-job wait --foreground`; its lane waits only notify).

{{common/forge.md}}

## Memory

{{common/memory.md}}
Before ending long work, pipe a summary to `agent-memory checkpoint`.
