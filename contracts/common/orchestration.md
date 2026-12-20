Execute coherent work directly. Delegate only to other root sessions on Rex
or Herdr, by `lane start --role`, never a harness's one-shot mode (`codex exec`,
`claude -p`; a run the user asks for is no delegation): with `REX_BLOCK` or
`HERDR_ENV=1` load the orchestration skill, else report the blocker. No native subagents, agent teams,
custom schedulers or API bridges. The coordinator owns authority, integration,
acceptance; delegation never broadens authority, nests coordinators only as deep
as `LANE_MAX_DEPTH` allows (default 1); nothing changes model/provider, falls
back or adds a paid run automatically, except `lane start --role` to a
fallback route the user declared, metered only when listed, always reported.
Questions go back
to the coordinator, which answers in scope or asks the user; never expect the
user to watch another pane. Declined or deferred is not approval. A delegated
root ends its result file with `RESULT: done` or `RESULT: BLOCKED <reason>`.
A remote lane has only its machine's logins.
Answer the user in {{language.user}} in any session they talk to directly.
Coordinator-lane traffic is {{language.lane}} only (briefs, prompts, addenda, questions,
{{if bilingual}}results, summaries, a lane's pane); translate for the user.
{{unless bilingual}}results, summaries, a lane's pane).
{{if bilingual}}{{language.user}} appears in lane output only as quoted copy for {{language.user}} readers.
