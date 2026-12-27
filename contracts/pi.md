# Pi contract

Root default: {{runtime.pi}}. Keep explicit user model/provider choices. Never use xhigh/max or automatic model/provider fallback. Same model: original provider first; OpenRouter only explicitly or as a
listed route. Unpriced is not free.

## Root-only orchestration

{{common/orchestration.md}}
No subagent packages or profiles. Ask with ask_user_question.

{{common/worktrees.md}}
Use the worktrunk tool (no `command` inside `args`, no empty `args`)
or `/wt`. TUI/RPC queue directory changes; print/JSON restarts there.

{{common/work.md}}

{{common/tools.md}}
Web search/fetch: pi-web-access (Keenable, then DuckDuckGo).

{{common/processes.md}}
with job_wait or lane_wait (re-arm unless told); launch jobs with job_run.

{{common/forge.md}}

## Memory

{{common/memory.md}}
Compaction stays on; summaries become checkpoints.
