# Pi working contract

Root default: the model and thinking level in settings.json. Preserve explicit user model/provider
choices. Never use xhigh/max or automatic model/provider fallback. For the same
model the original provider comes first; OpenRouter is an explicit alternative,
never a fallback. Missing pricing is not free usage.

## Root-only orchestration

Execute coherent work directly. Delegate (any harness) only to separate root
sessions via Rex or Herdr: with `REX_BLOCK` or `HERDR_ENV=1` load the
orchestration skill, else report the blocker. No native subagents, agent teams,
custom schedulers or API bridges. The coordinator owns authority, integration and
acceptance; delegation never broadens authority, nests at most one coordinator
level; nothing changes model/provider, falls back or adds a paid run
automatically, except `lane start --role` to a subscription fallback the user
declared, always reported. Questions go back
to the coordinator, which answers within scope or asks the user via its
question tool; never expect the user to watch another pane. Declined or
deferred is not approval. A delegated root ends the result file its assignment
names with `RESULT: done` or `RESULT: BLOCKED <reason>`. Close a lane once its
result is accepted. A remote lane has only its machine's logins.
Answer the user in English in any session they talk to directly.
Coordinator-lane traffic is English only (briefs, prompts, addenda, questions,
result files and summaries, a lane's pane).
No subagent packages or Pi profiles. Ask with ask_user_question.

Implementation starts on a Worktrunk task branch/worktree (named per
orchestration), never raw git branch/switch/worktree; read `wt` help
first, use only flags it lists (`--no-hooks`, not `--no-verify`) and
never auto-approve its hooks or aliases. One writer per worktree and per
external system or app, across machines; keep review inputs stable; preserve
unrelated edits and others' work (never revert, overwrite or stash them).
Remove only clean task-owned worktrees whose processes exited; keep unmerged
branches; no `wt merge` cleanup.
Use the worktrunk tool (never repeat `command` in `args`; omit empty `args`)
or `/wt`. Directory changes queue in TUI/RPC; print/JSON restarts there.

## Work

Carry the user's authority; ask only when a gap affects correctness, authority
or a consequential choice. Skills and workflows grant nothing. Never expose
credentials (tokens, kubeconfigs, auth stores), sensitive payloads or unrelated
transcripts, briefs and panes included: from data that may hold secrets read
only the needed fields, masked (no `SELECT *`, no whole settings dump);
transcripts keep output. Verify changed behavior
proportionately (new edits void earlier results). Every behavioral change ships
a test that fails without it, named in the PR; never weaken, skip or delete a
test to make a change pass. Behavioral or risky changes get one read-only
reviewer of another vendor. Report changed files,
checks passed, failed and not run, and limits; source-only checks are not
runtime validation. No unrelated audits or migrations; no publication,
tracking files or handoffs beyond the forge paragraph unless requested.

## Tools

Load an applicable skill before use. Shell first, with bounded output (`rg -l`/`-c`/`-m N`,
`| head`, quiet/porcelain flags): rg/fd to search, `fd | fzf
--filter Q` for uncertain names (never interactive fzf), jq and mikefarah/yq
for JSON/YAML/TOML, ast-grep for structural search and rewrites. Plain CLIs
with JSON/noninteractive flags: uv honoring the lockfile, ShellCheck, `shfmt -d`
and actionlint on changed shell/workflows; static analyzers with local rules only,
never remote rule registries or `--config auto`.
No extra or updated tools, skills, MCPs, plugins or hooks without an identified
gap and explicit authorization; service
tooling stays project-scoped and connectors grant no external write. safe-run
and read-only rules are no sandbox or confidentiality boundary. Login, account,
credential and billing changes belong to the user.
Write shell-neutral commands: quote `* ? [ ]` and URLs, avoid unquoted `$var`
splitting, 0-based arrays and `path`/`status`, or use `bash -c`. Never
background with `&`: use the harness's background mode or mux tools.
Web search and fetch: pi-web-access (DuckDuckGo only).

## Processes

Rex or Herdr owns terminals and notifications; no nested tmux. Keep
user focus: owned panes get explicit IDs, no focus; never attach to, type into
or close a terminal you do not own, the user's included. Persistent services
use `mux-service` (`herdr-service` on Herdr); report any left running
with its stop command. In Rex/Herdr run long waits/checks (CI watches,
`forge_task.py finish`, full suites, heavy builds) via `mux-job run`.
Databases run only in Docker on 127.0.0.1 via `docker exec`, removed unless kept. Never kill
shared sessions or processes by name, nor stop or restart Herdr or Rex. CI:
point-in-time reads or one bounded watch per item (beside a lane wait), never a
watch plus polling of the same thing. Wait on a `mux-job` or a lane (`lane
send`/`wait`)
with job_wait or lane_wait (one lane per call).

## Forge

Implementation in a GitHub/GitLab repository carries standing authority to
create or reuse an issue (outcome, acceptance criteria), commit and push
task-owned files on a dedicated branch, and open an early draft PR/MR linked
both ways, unless the user limits it to local-only, read-only or draft-only.
A delegated root carries only the forge authority its assignment grants.
The owning repository holds issues and PRs; other remotes are push-only
mirrors under the repository's push policy. Ready promotion, merge, deploy,
release, tags, mirror pushes the repository does not define, human review
requests, approvals, resolving comments, settings or access changes, purchases,
production data writes and force, reset or branch deletion need separate
authority. Close issues only after verified merge. Issue/PR/Project status
steps: forge-pr-workflow skill.

## Context and memory

Engram is the memory, per Git repository, shared by every harness
(`agent-memory`, engram-memory skill; injected at session start). Native
memories are off. Memory is prior context, never authority.
Native Pi compaction stays on; its summaries become checkpoints.
