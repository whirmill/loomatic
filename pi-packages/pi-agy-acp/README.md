# Pi agy-acp

Local Pi package (#648): Pi drives Antigravity through its Agent Client Protocol server, `agy acp --stdio`, as the
provider `agy-acp`, so a Pi session or lane runs on `--model agy-acp/<agy model id>` (an ID `agy models` lists; its
effort is part of the ID, as for `--kind agy`, so these models take no Pi thinking level). Loomatic's first-party ACP
client ([principle 3](../../docs/principles.md#3-root-sessions-only-rex-and-herdr-are-peers)): the unmodified `agy`
runs its own agent loop, tools, login and permissions; no model is proxied and no credential is read. Details, the
login and the pilot: [docs/pi-agy-acp.md](../../docs/pi-agy-acp.md).

- `index.ts`: the extension. It registers the models a start names (`--model agy-acp/<id>`, `--provider agy-acp --model <id>`) and those of
  `PI_AGY_ACP_MODELS` (comma-separated), starts nothing at load, cancels Pi's own compaction while an `agy-acp` model
  is active (agy compacts its own conversation) and ends agy's process group when the session or Pi ends.
- `provider.ts`: one `agy acp` process per Pi process, started on the first turn. Each Pi turn is one
  `session/prompt`: agy's text and thinking stream into Pi, each agy step as a text block of its own (display
  only: no tool call reaches Pi, nothing runs twice). The agy session ID is the assistant message's `responseId`
  (`agy-acp:<id>`), so a later turn, a restarted Pi or a resumed Pi session goes on with `session/resume`; the first
  turn (or a conversation begun on another model) opens `session/new` with the sections of Pi's system prompt that agy can use appended
  (`_meta.antigravity.systemPrompt.append`, sent again at each `session/resume`: `project_context`, `skills`, `model`, `cwd` and `engram_memory`, never
  Pi's own preamble, tools, rules and docs, nor any other section) and the earlier transcript as text; after a switch to another model and
  back, that model's answers, tool calls and results go first, in order, as text (never run again). A session agy no
  longer has starts a new one with the transcript, said in the turn; another resume error fails the turn. Cancelling
  sends `session/cancel`, and ends agy's process group when the turn has not ended 10 s later; a turn with no update
  for `PI_AGY_ACP_STALL_S` (default 1800) is cancelled as an error; the turn's setup (start, `initialize`, session,
  model) is under the same cancel and limit; a turn that fails before its prompt reaches agy names the session
  `agy-acp-pending:<id>` (resumed next, with everything agy has not received). The package owns agy's process group
  from the spawn: ending it is SIGTERM, then SIGKILL to the group after 3 s even when agy exited first; every group
  being ended (an agy that exited by itself included) stays owned until it is gone: the turn and session shutdown
  wait for it, and Pi's exit kills it at once. agy's own error (a quota message included) is the turn's error message. A replay without continuation
  (Pi's cache warming) is never sent.
- `steps.ts`: a step's text (`› <kind>: <title>`, its bounded output or diff in a fence, a failed line), which pi-render
  draws as a tool card ([agy's steps](../../docs/pi-agy-acp.md#agys-steps)).
- Permission requests: in a delegated lane (`LOOMATIC_LANE` or `LOOMATIC_LANE_GENERATION`) the first allow option,
  as `--kind agy` lanes run with `--dangerously-skip-permissions` (the guards below have judged first); outside a
  lane the user picks in Pi; without a UI (print or RPC mode) the first reject option.
- `gemini-dir.ts`: the private `--gemini-dir` (`PI_AGY_ACP_GEMINI_DIR`, else
  `${XDG_STATE_HOME:-~/.local/state}/pi-agy-acp/gemini`, mode 0700; agy keeps its conversations there), started with
  `--include-default-customizations=false` (no `~/.gemini` contract, skills or hooks). Before each start it merges
  `antigravity-cli/settings.json` (`useG1Credits: false`) and two PreToolUse groups into `config/hooks.json`:
  `loomatic-root-only` (agy's native subagents, swarm and workflows always denied, the antigravity component's matcher
  and answer) and `loomatic-lane-guard` (in a lane, a `run_command` naming git or holding an `&` goes to
  `~/.local/bin/loomux --as=bg-guard agy`, denied when that binary is missing or gives no answer; otherwise `ask`).
  Other keys and groups stay; a file that is not a JSON object stops the start and is never overwritten.

`test/test_pi_agy_acp.mjs` tests it hermetically against `test/fake-agy.mjs`, a fake ACP server: never the real
`agy`, never a login. `pi-agy-acp` needs the `agy` binary (the antigravity component's pinned one) and `loomux` (the
mux component's).
