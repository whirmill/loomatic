# Pi working contract

Root default: {{runtime.pi}}. Preserve explicit user model/provider
choices. Never use xhigh/max or automatic model/provider fallback. For the same
model the original provider comes first; OpenRouter only explicitly or as a
listed route. Missing pricing is not free usage.

## Root-only orchestration

{{common/orchestration.md}}
No subagent packages or Pi profiles. Ask with ask_user_question.

{{common/worktrees.md}}
Use the worktrunk tool (never repeat `command` in `args`; omit empty `args`)
or `/wt`. Directory changes queue in TUI/RPC; print/JSON restarts there.

{{common/work.md}}

{{common/tools.md}}
Web search and fetch: pi-web-access (Keenable, then DuckDuckGo).

{{common/processes.md}}
with job_wait or lane_wait (one lane per call); launch jobs with job_run.

{{common/forge.md}}

## Context and memory

{{common/memory.md}}
Native Pi compaction stays on; its summaries become checkpoints.
