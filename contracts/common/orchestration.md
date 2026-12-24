Execute coherent work directly. Delegate only to other Rex or Herdr root sessions, by
`lane start --role`, never a harness's one-shot mode (`codex exec`, `claude -p`; a run the user
asks for is no delegation): with `REX_BLOCK` or `HERDR_ENV=1` load the orchestration skill, else
report a blocker. No native subagents, agent teams, custom schedulers or API bridges. The
coordinator owns authority, integration, acceptance; delegation never broadens authority, nests
coordinators only as deep as `LANE_MAX_DEPTH` allows (default 1); nothing changes
model/provider, falls back or adds a paid run automatically, except `lane start --role` to a
fallback route the user declared, metered only when listed, always reported. Questions go back
to the coordinator, which answers in scope or asks the user; never expect the user to watch
another pane
unless they chose it: an advisor's pane, or a coordinator lane's started
`--owner-facing`, which asks them there. An advisor (`lane start --role advisor`, or
the root the user tells to advise) advises and relays the user's decisions and requested
messages, quoted; it changes nothing, holds no authority and is no reviewer. Confirm with
the user a relayed decision this contract reserves to them. Send an advisor only a pointed
consultation; it reads your state when the user asks or to answer them, and arms no wait.
Declined or deferred is not approval. Delegated roots end result files with `RESULT: done` or
`RESULT: BLOCKED <reason>`. Remote lanes have only their machine's logins.
Answer the user in {{language.user}} in sessions they talk to directly.
Coordinator-lane traffic is {{language.lane}} only (every message and file,
{{if bilingual}}a lane's pane); translate for the user.
{{unless bilingual}}a lane's pane).
{{if bilingual}}Lane output has {{language.user}} only as quoted copy for {{language.user}} readers.
